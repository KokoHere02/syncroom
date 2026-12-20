package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
)

const discoverPageSize = 36

type WorkType string

const (
	WorkMovie WorkType = "movie"
	WorkTV    WorkType = "tv"
	WorkAnime WorkType = "anime"
)

type Work struct {
	ID            string  `json:"id"`
	Type          string  `json:"type"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title"`
	Overview      string  `json:"overview"`
	ReleaseYear   int     `json:"release_year"`
	PosterURL     string  `json:"poster_url"`
	BackdropURL   string  `json:"backdrop_url"`
	Popularity    float64 `json:"popularity"`
	Rating        float64 `json:"rating"`
	GenreNames    string  `json:"genre_names"`
	SourceURL     string  `json:"source_url"`
	Region        string  `json:"region"`
	AirStatus     string  `json:"air_status"`
	ReleaseDate   string  `json:"release_date"`
	EpisodeCount  int     `json:"episode_count"`
	AliasNames    string  `json:"alias_names"`
}

type WorkDetail struct {
	Work            Work                      `json:"work"`
	Seasons         []Season                  `json:"seasons"`
	Episodes        []Episode                 `json:"episodes"`
	Recommendations []Work                    `json:"recommendations"`
	Resources       []PlaybackResourceSummary `json:"playback_resources"`
}

type Season struct {
	ID           string `json:"id"`
	SeasonNumber int    `json:"season_number"`
	Title        string `json:"title"`
}

type Episode struct {
	ID            string                    `json:"id"`
	SeasonID      string                    `json:"season_id"`
	EpisodeNumber int                       `json:"episode_number"`
	Title         string                    `json:"title"`
	Overview      string                    `json:"overview"`
	DurationMS    int64                     `json:"duration_ms"`
	AirDate       string                    `json:"air_date"`
	StillURL      string                    `json:"still_url"`
	Resources     []PlaybackResourceSummary `json:"playback_resources,omitempty"`
}

type PlaybackResourceSummary struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Title         string `json:"title"`
	Description   string `json:"description,omitempty"`
	CoverURL      string `json:"cover_url,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
	Status        string `json:"status"`
	Visibility    string `json:"visibility"`
	RightsStatus  string `json:"rights_status"`
	LicenseCode   string `json:"license_code,omitempty"`
	LicenseURL    string `json:"license_url,omitempty"`
	Attribution   string `json:"attribution,omitempty"`
	SourcePageURL string `json:"source_page_url,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Delivery      string `json:"delivery,omitempty"`
	Revision      int64  `json:"revision"`
}

type DiscoverFilter struct {
	Type, Keyword, Genre, Region, Status, Sort string
	YearFrom, YearTo, Page                     int
}

type WorkPage struct {
	Items  []Work        `json:"items"`
	More   bool          `json:"more"`
	Facets CatalogFacets `json:"facets"`
}

type FacetOption struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

type CatalogFacets struct {
	Genres   []FacetOption `json:"genres"`
	Regions  []FacetOption `json:"regions"`
	Years    []FacetOption `json:"years"`
	Statuses []FacetOption `json:"statuses"`
	Total    int           `json:"total"`
}

type HomeSection struct {
	Key, Title, Subtitle string
	Items                []Work
}

type Home struct {
	Hero     Work          `json:"hero"`
	Sections []HomeSection `json:"sections"`
}

type CatalogSyncJob struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	WorkType      string `json:"work_type"`
	Status        string `json:"status"`
	PagesDone     int    `json:"pages_done"`
	WorksUpserted int    `json:"works_upserted"`
	ErrorMessage  string `json:"error_message"`
	StartedAtMS   int64  `json:"started_at_ms"`
	FinishedAtMS  int64  `json:"finished_at_ms"`
}

func (s *Service) Discover(ctx context.Context, f DiscoverFilter) (WorkPage, error) {
	if f.Page < 1 || f.Page > 100000 || utf8.RuneCountInString(f.Keyword) > 256 ||
		utf8.RuneCountInString(f.Genre) > 64 || utf8.RuneCountInString(f.Region) > 32 || utf8.RuneCountInString(f.Sort) > 24 {
		return WorkPage{}, ErrInput
	}
	switch f.Type {
	case "", string(WorkMovie), string(WorkTV), string(WorkAnime):
	default:
		return WorkPage{}, ErrInput
	}
	switch f.Status {
	case "", "airing", "ended", "upcoming":
	default:
		return WorkPage{}, ErrInput
	}
	if f.YearFrom != 0 && (f.YearFrom < 1800 || f.YearFrom > 2200) ||
		f.YearTo != 0 && (f.YearTo < 1800 || f.YearTo > 2200) ||
		f.YearFrom != 0 && f.YearTo != 0 && f.YearFrom > f.YearTo {
		return WorkPage{}, ErrInput
	}
	switch f.Sort {
	case "", "popularity", "rating", "release_year", "updated_at", "title":
	default:
		return WorkPage{}, ErrInput
	}
	typeFilter := strings.TrimSpace(f.Type)
	keywordFilter := strings.TrimSpace(f.Keyword)
	genreFilter := strings.TrimSpace(f.Genre)
	regionFilter := strings.TrimSpace(f.Region)
	statusFilter := strings.TrimSpace(f.Status)
	sortFilter := strings.TrimSpace(f.Sort)
	if sortFilter == "" {
		sortFilter = "popularity"
	}
	rows, err := s.q.ListCatalogWorks(ctx, catalogdb.ListCatalogWorksParams{
		Type: typeFilter, Keyword: keywordFilter, LowerKeyword: strings.ToLower(keywordFilter),
		Genre: genreFilter, Region: regionFilter, YearFrom: sqlInt32(f.YearFrom),
		YearTo: sqlInt32(f.YearTo), Status: statusFilter, Sort: sortFilter,
		Limit: discoverPageSize + 1, Offset: int32((f.Page - 1) * discoverPageSize),
	})
	if err != nil {
		return WorkPage{}, err
	}
	facets, err := s.catalogFacets(ctx, typeFilter)
	if err != nil {
		return WorkPage{}, err
	}
	page := WorkPage{
		Items:  make([]Work, 0, min(len(rows), discoverPageSize)),
		More:   len(rows) > discoverPageSize,
		Facets: facets,
	}
	for _, row := range rows[:min(len(rows), discoverPageSize)] {
		page.Items = append(page.Items, workFromRow(row))
	}
	return page, nil
}

func (s *Service) Home(ctx context.Context) (Home, error) {
	heroRows, err := s.q.ListCatalogWorks(ctx, catalogdb.ListCatalogWorksParams{
		Type: "", Keyword: "", LowerKeyword: "", Genre: "", Region: "",
		Status: "", Sort: "popularity",
		Limit: 1,
	})
	if err != nil {
		return Home{}, err
	}
	result := Home{Sections: make([]HomeSection, 0, 3)}
	if len(heroRows) > 0 {
		result.Hero = workFromRow(heroRows[0])
	}
	sections := []struct {
		key, title, subtitle, workType string
	}{
		{key: "popular_anime", title: "人气动漫", subtitle: "高分口碑番剧精选", workType: string(WorkAnime)},
		{key: "popular_tv", title: "热门剧集", subtitle: "正在讨论的系列作品", workType: string(WorkTV)},
		{key: "popular_movie", title: "热门电影", subtitle: "近期人气影片", workType: string(WorkMovie)},
	}
	for _, section := range sections {
		rows, err := s.q.ListCatalogWorks(ctx, catalogdb.ListCatalogWorksParams{
			Type: section.workType, Keyword: "", LowerKeyword: "", Genre: "", Region: "",
			Status: "", Sort: "popularity", Limit: 12,
		})
		if err != nil {
			return Home{}, err
		}
		items := make([]Work, 0, len(rows))
		for _, row := range rows {
			items = append(items, workFromRow(row))
		}
		result.Sections = append(result.Sections, HomeSection{
			Key: section.key, Title: section.title, Subtitle: section.subtitle, Items: items,
		})
	}
	return result, nil
}

type catalogFacetRow struct {
	genreNames  string
	region      string
	airStatus   string
	releaseYear int
}

var catalogRegionOrder = []string{"日本", "美国", "中国大陆", "韩国", "英国"}
var catalogStatusOrder = []string{"airing", "ended", "upcoming"}
var catalogGenreOrder = []string{
	"剧情", "动画", "喜剧", "动作", "冒险", "科幻", "奇幻", "悬疑", "犯罪",
	"爱情", "家庭", "儿童", "惊悚", "恐怖", "纪录片", "历史", "战争", "音乐", "西部",
}
var catalogYearBuckets = []struct {
	value    string
	from, to int
}{
	{value: "2026", from: 2026, to: 2026},
	{value: "2025", from: 2025, to: 2025},
	{value: "2024", from: 2024, to: 2024},
	{value: "2023", from: 2023, to: 2023},
	{value: "2022", from: 2022, to: 2022},
	{value: "2021", from: 2021, to: 2021},
	{value: "2020", from: 2020, to: 2020},
	{value: "2010年代", from: 2010, to: 2019},
	{value: "更早", from: 1800, to: 2009},
}

func (s *Service) catalogFacets(ctx context.Context, workType string) (CatalogFacets, error) {
	rows, err := s.q.ListCatalogFacetRows(ctx, catalogdb.ListCatalogFacetRowsParams{Type: workType})
	if err != nil {
		return CatalogFacets{}, err
	}
	items := make([]catalogFacetRow, 0, len(rows))
	for _, row := range rows {
		releaseYear := 0
		if row.ReleaseYear.Valid {
			releaseYear = int(row.ReleaseYear.Int32)
		}
		items = append(items, catalogFacetRow{
			genreNames: row.GenreNames, region: row.Region, airStatus: row.AirStatus, releaseYear: releaseYear,
		})
	}
	return buildCatalogFacets(items), nil
}

func buildCatalogFacets(rows []catalogFacetRow) CatalogFacets {
	genreCounts := make(map[string]int)
	regionCounts := make(map[string]int)
	statusCounts := make(map[string]int)
	yearCounts := make(map[string]int)
	facets := CatalogFacets{
		Genres: make([]FacetOption, 0), Regions: make([]FacetOption, 0),
		Years: make([]FacetOption, 0), Statuses: make([]FacetOption, 0),
	}
	for _, row := range rows {
		facets.Total++
		for _, genre := range canonicalGenreNames(row.genreNames) {
			genreCounts[genre]++
		}
		if region := strings.TrimSpace(row.region); region != "" {
			regionCounts[region]++
		}
		if status := strings.TrimSpace(row.airStatus); status != "" {
			statusCounts[status]++
		}
		for _, bucket := range catalogYearBuckets {
			if row.releaseYear >= bucket.from && row.releaseYear <= bucket.to {
				yearCounts[bucket.value]++
				break
			}
		}
	}
	facets.Genres = sortedGenreOptions(genreCounts)
	facets.Regions = orderedFacetOptions(regionCounts, catalogRegionOrder)
	facets.Statuses = orderedFacetOptions(statusCounts, catalogStatusOrder)
	yearOrder := make([]string, 0, len(catalogYearBuckets))
	for _, bucket := range catalogYearBuckets {
		yearOrder = append(yearOrder, bucket.value)
	}
	facets.Years = orderedFacetOptions(yearCounts, yearOrder)
	return facets
}

func sortedGenreOptions(counts map[string]int) []FacetOption {
	ranks := make(map[string]int, len(catalogGenreOrder))
	for index, genre := range catalogGenreOrder {
		ranks[genre] = index
	}
	values := make([]string, 0, len(counts))
	for value, count := range counts {
		if count > 0 {
			values = append(values, value)
		}
	}
	sort.Slice(values, func(left, right int) bool {
		if counts[values[left]] != counts[values[right]] {
			return counts[values[left]] > counts[values[right]]
		}
		leftRank, leftKnown := ranks[values[left]]
		rightRank, rightKnown := ranks[values[right]]
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftKnown && leftRank != rightRank {
			return leftRank < rightRank
		}
		return values[left] < values[right]
	})
	return facetOptions(values, counts)
}

func orderedFacetOptions(counts map[string]int, order []string) []FacetOption {
	values := make([]string, 0, len(counts))
	seen := make(map[string]struct{}, len(order))
	for _, value := range order {
		seen[value] = struct{}{}
		if counts[value] > 0 {
			values = append(values, value)
		}
	}
	extras := make([]string, 0)
	for value, count := range counts {
		if count <= 0 {
			continue
		}
		if _, ok := seen[value]; !ok {
			extras = append(extras, value)
		}
	}
	sort.Slice(extras, func(left, right int) bool {
		if counts[extras[left]] != counts[extras[right]] {
			return counts[extras[left]] > counts[extras[right]]
		}
		return extras[left] < extras[right]
	})
	values = append(values, extras...)
	return facetOptions(values, counts)
}

func facetOptions(values []string, counts map[string]int) []FacetOption {
	options := make([]FacetOption, 0, len(values))
	for _, value := range values {
		options = append(options, FacetOption{Value: value, Count: counts[value]})
	}
	return options
}

func (s *Service) WorkDetail(ctx context.Context, id string) (WorkDetail, error) {
	if !validID(id) {
		return WorkDetail{}, sqlNoRows()
	}
	workRow, err := s.q.GetCatalogWork(ctx, id)
	if err != nil {
		return WorkDetail{}, err
	}
	seasonRows, err := s.q.ListCatalogSeasons(ctx, id)
	if err != nil {
		return WorkDetail{}, err
	}
	episodeRows, err := s.q.ListCatalogEpisodes(ctx, id)
	if err != nil {
		return WorkDetail{}, err
	}
	recommendRows, err := s.q.ListRecommendedCatalogWorks(ctx, catalogdb.ListRecommendedCatalogWorksParams{
		ID: id, WorkType: workRow.WorkType, Limit: 12,
	})
	if err != nil {
		return WorkDetail{}, err
	}
	detail := WorkDetail{
		Work: workFromRow(workRow), Seasons: make([]Season, 0, len(seasonRows)),
		Episodes: make([]Episode, 0, len(episodeRows)), Recommendations: make([]Work, 0, len(recommendRows)),
		Resources: make([]PlaybackResourceSummary, 0),
	}
	for _, row := range seasonRows {
		detail.Seasons = append(detail.Seasons, Season{ID: row.ID, SeasonNumber: int(row.SeasonNumber), Title: row.Title})
	}
	for _, row := range episodeRows {
		episode := Episode{
			ID: row.ID, SeasonID: row.SeasonID, EpisodeNumber: int(row.EpisodeNumber), Title: row.Title,
			Overview: row.Overview, DurationMS: row.DurationMs, AirDate: row.AirDate, StillURL: row.StillUrl,
		}
		resources, e := s.q.ListCatalogEpisodePlaybackResources(ctx, row.ID)
		if e != nil {
			return WorkDetail{}, e
		}
		for _, r := range resources {
			episode.Resources = append(episode.Resources, episodePlaybackSummary(r))
		}
		detail.Episodes = append(detail.Episodes, episode)
	}
	for _, row := range recommendRows {
		detail.Recommendations = append(detail.Recommendations, workFromRow(row))
	}
	workResources, err := s.q.ListCatalogWorkPlaybackResources(ctx, id)
	if err != nil {
		return WorkDetail{}, err
	}
	for _, r := range workResources {
		detail.Resources = append(detail.Resources, playbackSummary(r))
	}
	return detail, nil
}

func playbackSummary(r catalogdb.ListCatalogWorkPlaybackResourcesRow) PlaybackResourceSummary {
	return PlaybackResourceSummary{
		ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
		DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
		LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
		SourcePageURL: r.SourcePageUrl, Provider: r.Provider, Delivery: r.Delivery, Revision: r.Revision,
	}
}

func episodePlaybackSummary(r catalogdb.ListCatalogEpisodePlaybackResourcesRow) PlaybackResourceSummary {
	return PlaybackResourceSummary{
		ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
		DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
		LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
		SourcePageURL: r.SourcePageUrl, Provider: r.Provider, Delivery: r.Delivery, Revision: r.Revision,
	}
}

func (s *Service) CatalogSyncJobs(ctx context.Context) ([]CatalogSyncJob, error) {
	rows, err := s.q.ListCatalogSyncJobs(ctx)
	if err != nil {
		return nil, err
	}
	jobs := make([]CatalogSyncJob, 0, len(rows))
	for _, row := range rows {
		finishedAtMS := int64(0)
		if row.FinishedAtMs.Valid {
			finishedAtMS = row.FinishedAtMs.Int64
		}
		jobs = append(jobs, CatalogSyncJob{
			ID: row.ID, Provider: row.Provider, WorkType: row.WorkType, Status: row.Status,
			PagesDone: int(row.PagesDone), WorksUpserted: int(row.WorksUpserted),
			ErrorMessage: row.ErrorMessage, StartedAtMS: row.StartedAtMs, FinishedAtMS: finishedAtMS,
		})
	}
	return jobs, nil
}

type importClient struct {
	http *http.Client
	tmdb string
}

func newImportClient(tmdbToken string) importClient {
	return importClient{http: &http.Client{Timeout: 15 * time.Second}, tmdb: strings.TrimSpace(tmdbToken)}
}

func (s *Service) SyncTMDB(ctx context.Context, workType WorkType, maxPages int) error {
	if workType != WorkMovie && workType != WorkTV && workType != WorkAnime || maxPages < 1 || maxPages > 500 || s.importer.tmdb == "" {
		return ErrInput
	}
	jobID := newImportID()
	now := time.Now().UnixMilli()
	if err := s.q.CreateCatalogSyncJob(ctx, catalogdb.CreateCatalogSyncJobParams{
		ID: jobID, Provider: "tmdb", WorkType: string(workType), StartedAtMs: now,
	}); err != nil {
		return err
	}
	pageNo, upserted := 0, 0
	err := func() error {
		for pageNo < maxPages {
			pageNo++
			entries, err := s.importer.fetchTMDBDiscover(ctx, workType, pageNo)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := s.importWork(ctx, entry); err != nil {
					return err
				}
				upserted++
			}
			if len(entries) == 0 {
				break
			}
		}
		return nil
	}()
	return s.finishSyncJob(ctx, jobID, err, pageNo, upserted)
}

func (s *Service) SyncAniList(ctx context.Context, maxPages int) error {
	if maxPages < 1 || maxPages > 500 {
		return ErrInput
	}
	jobID := newImportID()
	now := time.Now().UnixMilli()
	if err := s.q.CreateCatalogSyncJob(ctx, catalogdb.CreateCatalogSyncJobParams{
		ID: jobID, Provider: "anilist", WorkType: "anime", StartedAtMs: now,
	}); err != nil {
		return err
	}
	pageNo, upserted := 0, 0
	err := func() error {
		for pageNo < maxPages {
			pageNo++
			entries, err := s.importer.fetchAniListPage(ctx, pageNo)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := s.importWork(ctx, entry); err != nil {
					return err
				}
				upserted++
			}
			if len(entries) < 50 {
				break
			}
		}
		return nil
	}()
	return s.finishSyncJob(ctx, jobID, err, pageNo, upserted)
}

func (s *Service) importWork(ctx context.Context, entry importedWork) error {
	entry.Title = normalizeTitle(entry.Title)
	entry.OriginalTitle = normalizeTitle(entry.OriginalTitle)
	entry.Overview = strings.TrimSpace(entry.Overview)
	entry.PosterURL = trimURL(entry.PosterURL)
	entry.BackdropURL = trimURL(entry.BackdropURL)
	entry.SourceURL = trimURL(entry.SourceURL)
	entry.GenreNames = normalizeGenreNames(entry.GenreNames)
	if entry.Provider == "" || entry.ExternalID == "" || entry.Title == "" || utf8.RuneCountInString(entry.Title) > 200 {
		return nil
	}
	now := time.Now().UnixMilli()
	existing, err := s.q.FindCatalogWorkByExternalID(ctx, catalogdb.FindCatalogWorkByExternalIDParams{
		Provider: entry.Provider, ExternalID: entry.ExternalID,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	id := existing.ID
	if errors.Is(err, sql.ErrNoRows) {
		id = newImportID()
		if err = s.q.CreateCatalogWork(ctx, catalogdb.CreateCatalogWorkParams{
			ID: id, WorkType: string(entry.WorkType), Title: entry.Title, OriginalTitle: entry.OriginalTitle,
			Overview: entry.Overview, ReleaseYear: sqlInt32(entry.ReleaseYear), PosterUrl: entry.PosterURL,
			BackdropUrl: entry.BackdropURL, Popularity: entry.Popularity, Rating: entry.Rating,
			GenreNames: entry.GenreNames, SourceUrl: entry.SourceURL,
			Region: entry.Region, AirStatus: entry.AirStatus, ReleaseDate: sqlDate(entry.ReleaseDate),
			EpisodeCount: int32(entry.EpisodeCount), AliasNames: entry.AliasNames,
			UpdatedAtMs: now, CreatedAtMs: now,
		}); err != nil {
			return err
		}
	} else if err = s.q.UpdateCatalogWork(ctx, catalogdb.UpdateCatalogWorkParams{
		Title: entry.Title, OriginalTitle: entry.OriginalTitle, Overview: entry.Overview,
		ReleaseYear: sqlInt32(entry.ReleaseYear), PosterUrl: entry.PosterURL, BackdropUrl: entry.BackdropURL,
		Popularity: entry.Popularity, Rating: entry.Rating, GenreNames: mergeGenreNames(entry.GenreNames, existing.GenreNames),
		SourceUrl: entry.SourceURL, Region: entry.Region, AirStatus: entry.AirStatus,
		ReleaseDate: sqlDate(entry.ReleaseDate), EpisodeCount: int32(entry.EpisodeCount),
		AliasNames: entry.AliasNames, UpdatedAtMs: now, ID: id,
	}); err != nil {
		return err
	}
	return s.q.BindCatalogExternalID(ctx, catalogdb.BindCatalogExternalIDParams{
		WorkID: id, Provider: entry.Provider, ExternalID: entry.ExternalID, SourceUrl: entry.SourceURL,
	})
}

func (s *Service) finishSyncJob(ctx context.Context, jobID string, cause error, pages, works int) error {
	status, message := "success", ""
	if cause != nil {
		status, message = "failed", cause.Error()
		if len(message) > 500 {
			message = message[:500]
		}
	}
	return s.q.FinishCatalogSyncJob(ctx, catalogdb.FinishCatalogSyncJobParams{
		Status: status, PagesDone: int32(pages), WorksUpserted: int32(works), ErrorMessage: message,
		FinishedAtMs: sqlInt64(time.Now().UnixMilli()), ID: jobID,
	})
}

type importedWork struct {
	Provider, ExternalID, WorkType, Title, OriginalTitle, Overview string
	ReleaseYear                                                    int
	PosterURL, BackdropURL, GenreNames, SourceURL                  string
	Region, AirStatus, ReleaseDate, AliasNames                     string
	EpisodeCount                                                   int
	Popularity, Rating                                             float64
}

type tmdbListResponse struct {
	Results []struct {
		ID               int      `json:"id"`
		Title            string   `json:"title"`
		Name             string   `json:"name"`
		Original         string   `json:"original_title"`
		OriginalName     string   `json:"original_name"`
		Overview         string   `json:"overview"`
		Date             string   `json:"release_date"`
		FirstDate        string   `json:"first_air_date"`
		Poster           string   `json:"poster_path"`
		Backdrop         string   `json:"backdrop_path"`
		Popularity       float64  `json:"popularity"`
		Rating           float64  `json:"vote_average"`
		GenreIDs         []int    `json:"genre_ids"`
		Status           string   `json:"status"`
		OriginCountry    []string `json:"origin_country"`
		OriginalLanguage string   `json:"original_language"`
		EpisodeCount     int      `json:"number_of_episodes"`
	} `json:"results"`
}

func (c importClient) fetchTMDBDiscover(ctx context.Context, workType WorkType, pageNo int) ([]importedWork, error) {
	sourceType := string(workType)
	if workType == WorkAnime {
		sourceType = string(WorkTV)
	}
	endpoint := "https://api.themoviedb.org/3/discover/" + sourceType
	query := url.Values{"page": {strconv.Itoa(pageNo)}, "language": {"zh-CN"}, "sort_by": {"popularity.desc"}}
	if workType == WorkAnime {
		query.Set("with_genres", "16")
		query.Set("with_origin_country", "JP")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.tmdb)
	var data tmdbListResponse
	if err := c.decode(req, &data); err != nil {
		return nil, err
	}
	entries := make([]importedWork, 0, len(data.Results))
	for _, row := range data.Results {
		title, original, date := row.Title, row.Original, row.Date
		if workType == WorkTV || workType == WorkAnime {
			title, original, date = row.Name, row.OriginalName, row.FirstDate
		}
		region := regionName(row.OriginCountry)
		if region == "" {
			region = regionFromLanguage(row.OriginalLanguage)
		}
		airStatus := tmdbStatus(row.Status, date)
		if workType == WorkMovie && airStatus == "" {
			airStatus = tmdbReleaseStatus(date)
		}
		entries = append(entries, importedWork{
			Provider: "tmdb", ExternalID: strconv.Itoa(row.ID), WorkType: string(workType), Title: title,
			OriginalTitle: original, Overview: row.Overview, ReleaseYear: yearFromDate(date),
			PosterURL: tmdbImage(row.Poster), BackdropURL: tmdbImage(row.Backdrop), Popularity: row.Popularity,
			Rating: row.Rating, SourceURL: "https://www.themoviedb.org/" + sourceType + "/" + strconv.Itoa(row.ID),
			GenreNames: tmdbGenreNames(row.GenreIDs), Region: region, AirStatus: airStatus,
			ReleaseDate: date, EpisodeCount: row.EpisodeCount,
		})
	}
	return entries, nil
}

type anilistResponse struct {
	Data struct {
		Page struct {
			PageInfo struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
			Media []struct {
				ID    int `json:"id"`
				Title struct {
					Romaji  string `json:"romaji"`
					English string `json:"english"`
					Native  string `json:"native"`
				} `json:"title"`
				Description string `json:"description"`
				SeasonYear  int    `json:"seasonYear"`
				Cover       struct {
					ExtraLarge string `json:"extraLarge"`
				} `json:"coverImage"`
				BannerImage  string   `json:"bannerImage"`
				AverageScore float64  `json:"averageScore"`
				Popularity   int      `json:"popularity"`
				Genres       []string `json:"genres"`
				Status       string   `json:"status"`
				Episodes     int      `json:"episodes"`
				Country      string   `json:"countryOfOrigin"`
			} `json:"media"`
		} `json:"page"`
	} `json:"data"`
}

func (c importClient) fetchAniListPage(ctx context.Context, pageNo int) ([]importedWork, error) {
	query := `query($page:Int){Page(page:$page,perPage:50){pageInfo{hasNextPage}media(type:ANIME,sort:POPULARITY_DESC){id title{romaji english native}description seasonYear coverImage{extraLarge}bannerImage averageScore popularity genres status episodes countryOfOrigin}}}`
	body, err := json.Marshal(map[string]any{"query": query, "variables": map[string]any{"page": pageNo}})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://graphql.anilist.co", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	var data anilistResponse
	if err := c.decode(req, &data); err != nil {
		return nil, err
	}
	entries := make([]importedWork, 0, len(data.Data.Page.Media))
	for _, media := range data.Data.Page.Media {
		title := media.Title.English
		if title == "" {
			title = media.Title.Romaji
		}
		if title == "" {
			title = media.Title.Native
		}
		entries = append(entries, importedWork{
			Provider: "anilist", ExternalID: strconv.Itoa(media.ID), WorkType: "anime", Title: title,
			OriginalTitle: media.Title.Native, Overview: stripAniListMarkup(media.Description), ReleaseYear: media.SeasonYear,
			PosterURL: media.Cover.ExtraLarge, BackdropURL: media.BannerImage, Popularity: float64(media.Popularity),
			Rating: media.AverageScore / 10, GenreNames: normalizeGenreValues(media.Genres),
			SourceURL: "https://anilist.co/anime/" + strconv.Itoa(media.ID),
			Region:    regionName([]string{media.Country}), AirStatus: anilistStatus(media.Status),
			EpisodeCount: media.Episodes,
		})
	}
	return entries, nil
}

func (c importClient) decode(req *http.Request, dst any) error {
	response, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return fmt.Errorf("upstream returned status %d", response.StatusCode)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8<<20))
	return decoder.Decode(dst)
}

func workFromRow(row catalogdb.CatalogWork) Work {
	releaseYear := 0
	if row.ReleaseYear.Valid {
		releaseYear = int(row.ReleaseYear.Int32)
	}
	return Work{
		ID: row.ID, Type: row.WorkType, Title: row.Title, OriginalTitle: row.OriginalTitle,
		Overview: row.Overview, ReleaseYear: releaseYear, PosterURL: row.PosterUrl, BackdropURL: row.BackdropUrl,
		Popularity: row.Popularity, Rating: row.Rating, GenreNames: normalizeGenreNames(row.GenreNames), SourceURL: row.SourceUrl,
		Region: row.Region, AirStatus: row.AirStatus, ReleaseDate: releaseDate(row.ReleaseDate),
		EpisodeCount: int(row.EpisodeCount), AliasNames: row.AliasNames,
	}
}

func newImportID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func sqlInt32(value int) sql.NullInt32 {
	if value == 0 {
		return sql.NullInt32{}
	}
	return sql.NullInt32{Int32: int32(value), Valid: true}
}

func sqlInt64(value int64) sql.NullInt64 {
	return sql.NullInt64{Int64: value, Valid: true}
}

func sqlDate(value string) sql.NullTime {
	if len(value) < 10 {
		return sql.NullTime{}
	}
	parsed, err := time.Parse("2006-01-02", value[:10])
	if err != nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: parsed, Valid: true}
}

func sqlNoRows() error { return sql.ErrNoRows }

func sqlNoRowsError() error { return sql.ErrNoRows }

func validID(id string) bool {
	return len(id) == 36
}

func normalizeTitle(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func normalizeGenreNames(value string) string {
	return normalizeGenreValues(strings.Fields(value))
}

func canonicalGenreNames(value string) []string {
	return strings.Fields(normalizeGenreNames(value))
}

func normalizeGenreValues(values []string) string {
	names := make([]string, 0, min(len(values), 24))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		for _, name := range expandGenreLabel(value) {
			if len(names) >= 24 {
				return strings.Join(names, " ")
			}
			key := strings.ToLower(name)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			names = append(names, name)
		}
	}
	return strings.Join(names, " ")
}

func expandGenreLabel(value string) []string {
	trimmed := strings.TrimSpace(strings.Trim(value, ",，/|;；"))
	if trimmed == "" {
		return nil
	}
	if translated, ok := genreLabelAliases[strings.ToLower(trimmed)]; ok {
		trimmed = translated
	}
	if expanded, ok := compoundGenreAliases[trimmed]; ok {
		return expanded
	}
	fields := strings.Fields(trimmed)
	if len(fields) <= 1 {
		return []string{trimmed}
	}
	expanded := make([]string, 0, len(fields))
	for _, field := range fields {
		expanded = append(expanded, expandGenreLabel(field)...)
	}
	return expanded
}

func trimURL(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 512 || !strings.HasPrefix(value, "https://") {
		return ""
	}
	return value
}

func yearFromDate(value string) int {
	if len(value) < 4 {
		return 0
	}
	year, err := strconv.Atoi(value[:4])
	if err != nil {
		return 0
	}
	return year
}

func releaseDate(value sql.NullTime) string {
	if !value.Valid || value.Time.IsZero() {
		return ""
	}
	return value.Time.Format("2006-01-02")
}

func regionName(codes []string) string {
	if len(codes) == 0 {
		return ""
	}
	switch codes[0] {
	case "JP":
		return "日本"
	case "US":
		return "美国"
	case "CN", "HK", "TW":
		return "中国大陆"
	case "KR":
		return "韩国"
	case "GB":
		return "英国"
	default:
		return ""
	}
}

func tmdbStatus(value, date string) string {
	switch value {
	case "Returning Series":
		return "airing"
	case "Ended", "Released":
		return "ended"
	case "Upcoming", "Planned", "In Production":
		return "upcoming"
	default:
		if date == "" {
			return "upcoming"
		}
		return ""
	}
}

func anilistStatus(value string) string {
	switch value {
	case "RELEASING":
		return "airing"
	case "FINISHED":
		return "ended"
	case "NOT_YET_RELEASED":
		return "upcoming"
	default:
		return ""
	}
}

func tmdbImage(path string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/w780" + path
}

var tmdbGenreLabels = map[int]string{
	12: "冒险", 14: "奇幻", 16: "动画", 18: "剧情", 27: "恐怖", 28: "动作",
	35: "喜剧", 36: "历史", 37: "西部", 53: "惊悚", 80: "犯罪", 99: "纪录片",
	878: "科幻", 9648: "悬疑", 10402: "音乐", 10749: "爱情", 10751: "家庭",
	10752: "战争", 10759: "动作 冒险", 10762: "儿童", 10763: "新闻", 10764: "真人秀",
	10765: "科幻 奇幻", 10766: "肥皂剧", 10767: "脱口秀", 10768: "战争 政治", 10770: "电视电影",
}

func tmdbGenreNames(ids []int) string {
	names := make([]string, 0, min(len(ids), 6))
	for _, id := range ids {
		if name, ok := tmdbGenreLabels[id]; ok {
			names = append(names, name)
		}
	}
	return normalizeGenreValues(names)
}

var compoundGenreAliases = map[string][]string{
	"动作冒险": {"动作", "冒险"},
	"科幻奇幻": {"科幻", "奇幻"},
	"战争政治": {"战争", "政治"},
}

var genreLabelAliases = map[string]string{
	"action":          "动作",
	"adventure":       "冒险",
	"animation":       "动画",
	"comedy":          "喜剧",
	"crime":           "犯罪",
	"documentary":     "纪录片",
	"drama":           "剧情",
	"family":          "家庭",
	"fantasy":         "奇幻",
	"history":         "历史",
	"horror":          "恐怖",
	"music":           "音乐",
	"mystery":         "悬疑",
	"romance":         "爱情",
	"sci-fi":          "科幻",
	"science fiction": "科幻",
	"slice of life":   "日常",
	"sports":          "运动",
	"supernatural":    "超自然",
	"thriller":        "惊悚",
	"war":             "战争",
	"western":         "西部",
	"psychological":   "心理",
	"school":          "校园",
	"mecha":           "机甲",
	"magic":           "魔法",
	"military":        "军事",
}

func mergeGenreNames(incoming, existing string) string {
	if strings.TrimSpace(incoming) == "" {
		return existing
	}
	return incoming
}

func regionFromLanguage(language string) string {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "ja":
		return "日本"
	case "ko":
		return "韩国"
	case "zh":
		return "中国大陆"
	case "en":
		return "美国"
	default:
		return ""
	}
}

func tmdbReleaseStatus(date string) string {
	if len(date) < 10 {
		return ""
	}
	parsed, err := time.Parse("2006-01-02", date[:10])
	if err != nil {
		return ""
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if parsed.After(today) {
		return "upcoming"
	}
	return "ended"
}

func stripAniListMarkup(value string) string {
	replacer := strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n")
	value = replacer.Replace(value)
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.TrimSpace(value)
}
