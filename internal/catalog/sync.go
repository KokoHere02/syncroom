package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
)

const (
	catalogSyncModeDiscover = "discover"
	catalogSyncModeSearch   = "search"
	catalogSyncPageSize     = 20
	catalogSyncMaxPages     = 500
	catalogSyncMinVotes     = 200
)

var ErrUpstream = errors.New("catalog upstream unavailable")

type CatalogSyncFilters struct {
	Region   string `json:"region,omitempty"`
	Genre    string `json:"genre,omitempty"`
	YearFrom int    `json:"year_from,omitempty"`
	YearTo   int    `json:"year_to,omitempty"`
}

type CatalogSyncInput struct {
	Provider string             `json:"provider"`
	Type     WorkType           `json:"type"`
	Mode     string             `json:"mode"`
	Query    string             `json:"query,omitempty"`
	Sort     string             `json:"sort,omitempty"`
	Filters  CatalogSyncFilters `json:"filters,omitempty"`
	Pages    int                `json:"pages"`

	aniListIDs []int
}

type CatalogSyncAccepted struct {
	JobID  string `json:"job_id"`
	Status string `json:"status"`
}

type CatalogSyncJob struct {
	ID             string             `json:"id"`
	Provider       string             `json:"provider"`
	WorkType       string             `json:"work_type"`
	Mode           string             `json:"mode"`
	Query          string             `json:"query"`
	Sort           string             `json:"sort"`
	Filters        CatalogSyncFilters `json:"filters"`
	Status         string             `json:"status"`
	PagesRequested int                `json:"pages_requested"`
	PagesDone      int                `json:"pages_done"`
	ItemsScanned   int                `json:"items_scanned"`
	WorksUpserted  int                `json:"works_upserted"`
	WorksCreated   int                `json:"works_created"`
	WorksUpdated   int                `json:"works_updated"`
	ErrorMessage   string             `json:"error_message"`
	StartedAtMS    int64              `json:"started_at_ms"`
	FinishedAtMS   int64              `json:"finished_at_ms"`
}

type CatalogSearchInput struct {
	Provider string
	Type     WorkType
	Query    string
	Page     int
}

type CatalogSearchItem struct {
	ExternalID      string   `json:"external_id"`
	WorkType        string   `json:"work_type"`
	Format          string   `json:"format"`
	Title           string   `json:"title"`
	OriginalTitle   string   `json:"original_title"`
	Overview        string   `json:"overview"`
	ReleaseYear     int      `json:"release_year"`
	ReleaseDate     string   `json:"release_date"`
	PosterURL       string   `json:"poster_url"`
	BackdropURL     string   `json:"backdrop_url"`
	Popularity      float64  `json:"popularity"`
	Rating          float64  `json:"rating"`
	Genres          []string `json:"genres"`
	Region          string   `json:"region"`
	AirStatus       string   `json:"air_status"`
	EpisodeCount    int      `json:"episode_count"`
	SourceURL       string   `json:"source_url"`
	AlreadyImported bool     `json:"already_imported"`
	WorkID          string   `json:"work_id,omitempty"`
}

type CatalogSearchResult struct {
	Provider     string              `json:"provider"`
	WorkType     string              `json:"work_type"`
	Query        string              `json:"query"`
	Page         int                 `json:"page"`
	TotalPages   int                 `json:"total_pages"`
	TotalResults int                 `json:"total_results"`
	Items        []CatalogSearchItem `json:"items"`
}

type catalogSyncPage struct {
	Entries      []importedWork
	RawCount     int
	Page         int
	TotalPages   int
	TotalResults int
}

type catalogSyncStats struct {
	PagesDone     int
	ItemsScanned  int
	WorksUpserted int
	WorksCreated  int
	WorksUpdated  int
}

func normalizeCatalogSyncInput(input CatalogSyncInput) (CatalogSyncInput, error) {
	input.Provider = strings.TrimSpace(input.Provider)
	input.Mode = strings.TrimSpace(input.Mode)
	input.Query = strings.TrimSpace(input.Query)
	input.Sort = strings.TrimSpace(input.Sort)
	input.Filters.Region = strings.ToUpper(strings.TrimSpace(input.Filters.Region))
	input.Filters.Genre = strings.TrimSpace(input.Filters.Genre)
	if !validCatalogChannel(input.Provider, input.Type) ||
		input.Pages < 1 || input.Pages > catalogSyncMaxPages {
		return CatalogSyncInput{}, ErrInput
	}
	if input.Mode == "" {
		input.Mode = catalogSyncModeDiscover
	}
	switch input.Mode {
	case catalogSyncModeDiscover:
		if input.Query != "" {
			return CatalogSyncInput{}, ErrInput
		}
		if input.Sort == "" {
			input.Sort = "popularity"
		}
		if input.Sort != "popularity" && input.Sort != "rating" && input.Sort != "latest" {
			return CatalogSyncInput{}, ErrInput
		}
		if input.Provider == "anilist" {
			if input.Filters != (CatalogSyncFilters{}) {
				return CatalogSyncInput{}, ErrInput
			}
		} else {
			if input.Filters.Region != "" && !validSyncRegion(input.Filters.Region) {
				return CatalogSyncInput{}, ErrInput
			}
			if input.Filters.Genre != "" && tmdbGenreID(input.Type, input.Filters.Genre) == "" {
				return CatalogSyncInput{}, ErrInput
			}
			if input.Filters.YearFrom != 0 && (input.Filters.YearFrom < 1800 || input.Filters.YearFrom > 2200) ||
				input.Filters.YearTo != 0 && (input.Filters.YearTo < 1800 || input.Filters.YearTo > 2200) ||
				input.Filters.YearFrom != 0 && input.Filters.YearTo != 0 && input.Filters.YearFrom > input.Filters.YearTo {
				return CatalogSyncInput{}, ErrInput
			}
		}
	case catalogSyncModeSearch:
		if utf8.RuneCountInString(input.Query) == 0 || utf8.RuneCountInString(input.Query) > 100 ||
			input.Sort != "" || input.Filters.Region != "" || input.Filters.Genre != "" ||
			input.Filters.YearFrom != 0 || input.Filters.YearTo != 0 {
			return CatalogSyncInput{}, ErrInput
		}
	default:
		return CatalogSyncInput{}, ErrInput
	}
	return input, nil
}

func normalizeCatalogSearchInput(input CatalogSearchInput) (CatalogSyncInput, error) {
	return normalizeCatalogSyncInput(CatalogSyncInput{
		Provider: input.Provider, Type: input.Type, Mode: catalogSyncModeSearch,
		Query: input.Query, Pages: input.Page,
	})
}

func (s *Service) SearchCatalogCandidates(ctx context.Context, input CatalogSearchInput) (CatalogSearchResult, error) {
	normalized, err := normalizeCatalogSearchInput(input)
	if err != nil {
		return CatalogSearchResult{}, err
	}
	if normalized.Provider == "anilist" {
		s.ensureAniListPatches(ctx)
		normalized.aniListIDs = s.matchAniListPatchIDs(normalized.Query)
	}
	page, err := s.importer.fetchCatalogSyncPageWithRetry(ctx, normalized, normalized.Pages)
	if err != nil {
		return CatalogSearchResult{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	items := make([]CatalogSearchItem, 0, len(page.Entries))
	for _, entry := range page.Entries {
		s.applyAniListPatch(&entry)
		item, err := s.catalogSearchItem(ctx, entry)
		if err != nil {
			return CatalogSearchResult{}, err
		}
		items = append(items, item)
	}
	pageNumber := page.Page
	if pageNumber <= 0 {
		pageNumber = normalized.Pages
	}
	return CatalogSearchResult{
		Provider: normalized.Provider, WorkType: string(normalized.Type), Query: normalized.Query,
		Page: pageNumber, TotalPages: page.TotalPages, TotalResults: page.TotalResults, Items: items,
	}, nil
}

func (s *Service) catalogSearchItem(ctx context.Context, entry importedWork) (CatalogSearchItem, error) {
	item := CatalogSearchItem{
		ExternalID: entry.ExternalID, WorkType: entry.WorkType, Format: entry.Format, Title: normalizeTitle(entry.Title),
		OriginalTitle: normalizeTitle(entry.OriginalTitle), Overview: strings.TrimSpace(entry.Overview),
		ReleaseYear: entry.ReleaseYear, ReleaseDate: entry.ReleaseDate,
		PosterURL: tmdbPreviewImage(trimURL(entry.PosterURL)), BackdropURL: trimURL(entry.BackdropURL),
		Popularity: entry.Popularity, Rating: entry.Rating, Genres: canonicalGenreNames(entry.GenreNames),
		Region: entry.Region, AirStatus: entry.AirStatus, EpisodeCount: entry.EpisodeCount,
		SourceURL: trimURL(entry.SourceURL),
	}
	existing, err := s.q.FindCatalogWorkByExternalID(ctx, catalogdb.FindCatalogWorkByExternalIDParams{
		Provider: entry.Provider, ExternalID: entry.ExternalID,
	})
	if err == nil {
		item.AlreadyImported = true
		item.WorkID = existing.ID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return CatalogSearchItem{}, err
	}
	return item, nil
}

func validSyncRegion(region string) bool {
	if len(region) != 2 {
		return false
	}
	for _, char := range region {
		if char < 'A' || char > 'Z' {
			return false
		}
	}
	return true
}

func (s *Service) SubmitCatalogSync(ctx context.Context, input CatalogSyncInput) (CatalogSyncAccepted, error) {
	normalized, err := normalizeCatalogSyncInput(input)
	if err != nil {
		return CatalogSyncAccepted{}, err
	}
	filtersJSON, err := json.Marshal(normalized.Filters)
	if err != nil {
		return CatalogSyncAccepted{}, err
	}
	jobID := newImportID()
	if err := s.q.CreateCatalogSyncJob(ctx, catalogdb.CreateCatalogSyncJobParams{
		ID: jobID, Provider: normalized.Provider, WorkType: string(normalized.Type),
		Mode: normalized.Mode, SearchQuery: normalized.Query, SortKey: normalized.Sort,
		FiltersJson: string(filtersJSON), PagesRequested: int32(normalized.Pages),
		StartedAtMs: time.Now().UnixMilli(),
	}); err != nil {
		return CatalogSyncAccepted{}, err
	}
	select {
	case s.syncJobs <- jobID:
	default:
	}
	return CatalogSyncAccepted{JobID: jobID, Status: "queued"}, nil
}

func (s *Service) CatalogSyncJobs(ctx context.Context) ([]CatalogSyncJob, error) {
	rows, err := s.q.ListCatalogSyncJobs(ctx)
	if err != nil {
		return nil, err
	}
	jobs := make([]CatalogSyncJob, 0, len(rows))
	for _, row := range rows {
		job, err := catalogSyncJobFromRow(row)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func catalogSyncJobFromRow(row catalogdb.CatalogSyncJob) (CatalogSyncJob, error) {
	filters := CatalogSyncFilters{}
	if strings.TrimSpace(row.FiltersJson) != "" {
		if err := json.Unmarshal([]byte(row.FiltersJson), &filters); err != nil {
			return CatalogSyncJob{}, fmt.Errorf("decode catalog sync filters: %w", err)
		}
	}
	finishedAtMS := int64(0)
	if row.FinishedAtMs.Valid {
		finishedAtMS = row.FinishedAtMs.Int64
	}
	return CatalogSyncJob{
		ID: row.ID, Provider: row.Provider, WorkType: row.WorkType, Mode: row.Mode,
		Query: row.SearchQuery, Sort: row.SortKey, Filters: filters, Status: row.Status,
		PagesRequested: int(row.PagesRequested), PagesDone: int(row.PagesDone),
		ItemsScanned: int(row.ItemsScanned), WorksUpserted: int(row.WorksUpserted),
		WorksCreated: int(row.WorksCreated), WorksUpdated: int(row.WorksUpdated),
		ErrorMessage: row.ErrorMessage, StartedAtMS: row.StartedAtMs, FinishedAtMS: finishedAtMS,
	}, nil
}

func (s *Service) RunCatalogSync(ctx context.Context) {
	patchCtx, stopPatches := context.WithCancel(ctx)
	var patchWorkers sync.WaitGroup
	patchWorkers.Add(1)
	go func() {
		defer patchWorkers.Done()
		s.runAniListPatchRefresh(patchCtx)
	}()
	defer func() {
		stopPatches()
		patchWorkers.Wait()
	}()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	if _, err := s.q.FailInterruptedCatalogSyncJobs(ctx, catalogdb.FailInterruptedCatalogSyncJobsParams{
		ErrorMessage: "服务重启时同步任务尚未完成", FinishedAtMs: sqlInt64(time.Now().UnixMilli()),
	}); err != nil {
		slog.Warn("recover interrupted catalog sync jobs", "error", err)
	}
	s.enqueueQueuedCatalogSyncJobs(ctx)
	for {
		select {
		case jobID := <-s.syncJobs:
			s.runCatalogSyncJob(ctx, jobID)
		case <-ticker.C:
			s.enqueueQueuedCatalogSyncJobs(ctx)
		case <-ctx.Done():
			return
		}
	}
}

func (s *Service) enqueueQueuedCatalogSyncJobs(ctx context.Context) {
	ids, err := s.q.ListQueuedCatalogSyncJobIDs(ctx, 32)
	if err != nil {
		slog.Warn("list queued catalog sync jobs", "error", err)
		return
	}
	for _, id := range ids {
		select {
		case s.syncJobs <- id:
		default:
			return
		}
	}
}

func (s *Service) runCatalogSyncJob(ctx context.Context, jobID string) {
	claimed, err := s.q.ClaimCatalogSyncJob(ctx, jobID)
	if err != nil {
		slog.Warn("claim catalog sync job", "job_id", jobID, "error", err)
		return
	}
	if claimed == 0 {
		return
	}
	row, err := s.q.GetCatalogSyncJob(ctx, jobID)
	if err != nil {
		s.finishCatalogSyncJob(jobID, err, catalogSyncStats{})
		return
	}
	job, err := catalogSyncJobFromRow(row)
	if err != nil {
		s.finishCatalogSyncJob(jobID, err, catalogSyncStats{})
		return
	}
	input := CatalogSyncInput{
		Provider: job.Provider, Type: WorkType(job.WorkType), Mode: job.Mode, Query: job.Query,
		Sort: job.Sort, Filters: job.Filters, Pages: job.PagesRequested,
	}
	stats, err := s.executeCatalogSyncJob(ctx, jobID, input)
	if finishErr := s.finishCatalogSyncJob(jobID, err, stats); finishErr != nil {
		slog.Error("finish catalog sync job", "job_id", jobID, "error", finishErr)
	}
}

func (s *Service) executeCatalogSyncJob(ctx context.Context, jobID string, input CatalogSyncInput) (catalogSyncStats, error) {
	stats := catalogSyncStats{}
	if input.Provider == "anilist" {
		s.ensureAniListPatches(ctx)
		if input.Mode == catalogSyncModeSearch {
			input.aniListIDs = s.matchAniListPatchIDs(input.Query)
		}
	}
	for pageNo := 1; pageNo <= input.Pages; pageNo++ {
		page, err := s.importer.fetchCatalogSyncPageWithRetry(ctx, input, pageNo)
		if err != nil {
			return stats, fmt.Errorf("fetch page %d: %w", pageNo, err)
		}
		stats.PagesDone++
		stats.ItemsScanned += page.RawCount
		for _, entry := range page.Entries {
			s.applyAniListPatch(&entry)
			outcome, err := s.importWork(ctx, entry)
			if err != nil {
				return stats, fmt.Errorf("import %s %s: %w", entry.Provider, entry.ExternalID, err)
			}
			switch outcome {
			case importCreated:
				stats.WorksCreated++
				stats.WorksUpserted++
			case importUpdated:
				stats.WorksUpdated++
				stats.WorksUpserted++
			}
		}
		if err := s.q.UpdateCatalogSyncJobProgress(ctx, catalogdb.UpdateCatalogSyncJobProgressParams{
			PagesDone: int32(stats.PagesDone), ItemsScanned: int32(stats.ItemsScanned),
			WorksUpserted: int32(stats.WorksUpserted), WorksCreated: int32(stats.WorksCreated),
			WorksUpdated: int32(stats.WorksUpdated), ID: jobID,
		}); err != nil {
			return stats, err
		}
		if page.RawCount < catalogSyncPageSize {
			break
		}
	}
	return stats, nil
}

func (s *Service) finishCatalogSyncJob(jobID string, cause error, stats catalogSyncStats) error {
	status, message := "success", ""
	if cause != nil {
		status, message = "failed", cause.Error()
		runes := []rune(message)
		if len(runes) > 500 {
			message = string(runes[:500])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.q.FinishCatalogSyncJob(ctx, catalogdb.FinishCatalogSyncJobParams{
		Status: status, PagesDone: int32(stats.PagesDone), ItemsScanned: int32(stats.ItemsScanned),
		WorksUpserted: int32(stats.WorksUpserted), WorksCreated: int32(stats.WorksCreated),
		WorksUpdated: int32(stats.WorksUpdated), ErrorMessage: message,
		FinishedAtMs: sqlInt64(time.Now().UnixMilli()), ID: jobID,
	})
}

func (c importClient) fetchCatalogSyncPageWithRetry(ctx context.Context, input CatalogSyncInput, pageNo int) (catalogSyncPage, error) {
	var page catalogSyncPage
	if err := retryUpstream(ctx, func() error {
		var fetchErr error
		page, fetchErr = c.fetchCatalogSyncPage(ctx, input, pageNo)
		return fetchErr
	}); err != nil {
		return catalogSyncPage{}, err
	}
	return page, nil
}

func retryUpstream(ctx context.Context, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		var statusErr upstreamHTTPError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusTooManyRequests &&
			statusErr.StatusCode < http.StatusInternalServerError || attempt == 2 {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 400 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (c importClient) fetchCatalogSyncPage(ctx context.Context, input CatalogSyncInput, pageNo int) (catalogSyncPage, error) {
	if input.Provider == "anilist" {
		return c.fetchAniListPage(ctx, input, pageNo)
	}
	if input.Mode == catalogSyncModeSearch {
		return c.fetchTMDBSearch(ctx, input, pageNo)
	}
	return c.fetchTMDBDiscoverPage(ctx, input, pageNo)
}

func (c importClient) fetchTMDBDiscoverPage(ctx context.Context, input CatalogSyncInput, pageNo int) (catalogSyncPage, error) {
	sourceType := string(input.Type)
	query := url.Values{
		"page":           {strconv.Itoa(pageNo)},
		"language":       {"zh-CN"},
		"sort_by":        {tmdbSortValue(input.Type, input.Sort)},
		"without_genres": {"16"},
	}
	if input.Sort == "rating" {
		query.Set("vote_count.gte", strconv.Itoa(catalogSyncMinVotes))
	}
	if input.Filters.Region != "" {
		query.Set("with_origin_country", input.Filters.Region)
	}
	if input.Filters.YearFrom != 0 || input.Filters.YearTo != 0 {
		prefix := "first_air_date"
		if input.Type == WorkMovie {
			prefix = "primary_release_date"
		}
		if input.Filters.YearFrom != 0 {
			query.Set(prefix+".gte", fmt.Sprintf("%04d-01-01", input.Filters.YearFrom))
		}
		if input.Filters.YearTo != 0 {
			query.Set(prefix+".lte", fmt.Sprintf("%04d-12-31", input.Filters.YearTo))
		}
	}
	genres := make([]string, 0, 1)
	if input.Filters.Genre != "" {
		genreID := tmdbGenreID(input.Type, input.Filters.Genre)
		if !containsString(genres, genreID) {
			genres = append(genres, genreID)
		}
	}
	if len(genres) > 0 {
		query.Set("with_genres", strings.Join(genres, ","))
	}
	endpoint := "https://api.themoviedb.org/3/discover/" + sourceType + "?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return catalogSyncPage{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.tmdb)
	var data tmdbListResponse
	if err := c.decode(request, &data); err != nil {
		return catalogSyncPage{}, err
	}
	rows := make([]tmdbListItem, 0, len(data.Results))
	for _, row := range data.Results {
		if !isTMDBAnimation(row) {
			rows = append(rows, row)
		}
	}
	return catalogSyncPage{
		Entries: tmdbEntries(rows, input.Type), RawCount: len(data.Results),
		Page: data.Page, TotalPages: data.TotalPages, TotalResults: data.TotalResults,
	}, nil
}

func (c importClient) fetchTMDBSearch(ctx context.Context, input CatalogSyncInput, pageNo int) (catalogSyncPage, error) {
	sourceType := string(input.Type)
	query := url.Values{
		"page":     {strconv.Itoa(pageNo)},
		"language": {"zh-CN"},
		"query":    {input.Query},
	}
	endpoint := "https://api.themoviedb.org/3/search/" + sourceType + "?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return catalogSyncPage{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.tmdb)
	var data tmdbListResponse
	if err := c.decode(request, &data); err != nil {
		return catalogSyncPage{}, err
	}
	filtered := make([]tmdbListItem, 0, len(data.Results))
	for _, row := range data.Results {
		if !isTMDBAnimation(row) {
			filtered = append(filtered, row)
		}
	}
	return catalogSyncPage{
		Entries: tmdbEntries(filtered, input.Type), RawCount: len(data.Results),
		Page: data.Page, TotalPages: data.TotalPages, TotalResults: data.TotalResults,
	}, nil
}

func tmdbSortValue(workType WorkType, sort string) string {
	switch sort {
	case "rating":
		return "vote_average.desc"
	case "latest":
		if workType == WorkMovie {
			return "primary_release_date.desc"
		}
		return "first_air_date.desc"
	default:
		return "popularity.desc"
	}
}

func tmdbGenreID(workType WorkType, genre string) string {
	if workType != WorkMovie && workType != WorkTV {
		return ""
	}
	ids := map[string]map[WorkType]string{
		"action":          {WorkMovie: "28", WorkTV: "10759"},
		"adventure":       {WorkMovie: "12", WorkTV: "10759"},
		"comedy":          {WorkMovie: "35", WorkTV: "35"},
		"crime":           {WorkMovie: "80", WorkTV: "80"},
		"documentary":     {WorkMovie: "99", WorkTV: "99"},
		"drama":           {WorkMovie: "18", WorkTV: "18"},
		"family":          {WorkMovie: "10751", WorkTV: "10751"},
		"fantasy":         {WorkMovie: "14", WorkTV: "10765"},
		"mystery":         {WorkMovie: "9648", WorkTV: "9648"},
		"science_fiction": {WorkMovie: "878", WorkTV: "10765"},
	}
	return ids[genre][workType]
}

func isTMDBAnimation(row tmdbListItem) bool {
	return containsInt(row.GenreIDs, 16)
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func containsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
