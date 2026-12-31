package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	catalogImportMaxItems    = 50
	catalogImportMaxRawInput = catalogImportMaxItems * 2
	catalogImportConcurrency = 5
)

var errTMDBAnimation = errors.New("tmdb work is animation")

type CatalogImportInput struct {
	Provider    string   `json:"provider"`
	Type        WorkType `json:"type"`
	ExternalIDs []string `json:"external_ids"`
}

type CatalogImportFailure struct {
	ExternalID string `json:"external_id"`
	Title      string `json:"title,omitempty"`
	Message    string `json:"message"`
}

type CatalogImportResult struct {
	Requested   int                    `json:"requested"`
	Created     int                    `json:"created"`
	Updated     int                    `json:"updated"`
	ImportedIDs []string               `json:"imported_ids"`
	Failed      []CatalogImportFailure `json:"failed"`
}

type tmdbWorkDetail struct {
	ID                  int      `json:"id"`
	Title               string   `json:"title"`
	Name                string   `json:"name"`
	OriginalTitle       string   `json:"original_title"`
	OriginalName        string   `json:"original_name"`
	Overview            string   `json:"overview"`
	ReleaseDate         string   `json:"release_date"`
	FirstAirDate        string   `json:"first_air_date"`
	PosterPath          string   `json:"poster_path"`
	BackdropPath        string   `json:"backdrop_path"`
	Popularity          float64  `json:"popularity"`
	VoteAverage         float64  `json:"vote_average"`
	Status              string   `json:"status"`
	OriginCountry       []string `json:"origin_country"`
	ProductionCountries []struct {
		ISO3166_1 string `json:"iso_3166_1"`
	} `json:"production_countries"`
	OriginalLanguage string `json:"original_language"`
	NumberOfEpisodes int    `json:"number_of_episodes"`
	Genres           []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"genres"`
}

type selectedWorkFetch struct {
	id    string
	entry importedWork
	err   error
}

func normalizeCatalogImportInput(input CatalogImportInput) (CatalogImportInput, error) {
	input.Provider = strings.TrimSpace(input.Provider)
	if !validCatalogChannel(input.Provider, input.Type) {
		return CatalogImportInput{}, ErrInput
	}
	if len(input.ExternalIDs) == 0 || len(input.ExternalIDs) > catalogImportMaxRawInput {
		return CatalogImportInput{}, ErrInput
	}
	seen := make(map[string]struct{}, len(input.ExternalIDs))
	normalized := make([]string, 0, len(input.ExternalIDs))
	for _, raw := range input.ExternalIDs {
		id, err := normalizeCatalogExternalID(raw)
		if err != nil {
			return CatalogImportInput{}, ErrInput
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
	}
	if len(normalized) == 0 || len(normalized) > catalogImportMaxItems {
		return CatalogImportInput{}, ErrInput
	}
	input.ExternalIDs = normalized
	return input, nil
}

func normalizeCatalogExternalID(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || len(trimmed) > 18 {
		return "", ErrInput
	}
	for _, char := range trimmed {
		if char < '0' || char > '9' {
			return "", ErrInput
		}
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || parsed <= 0 {
		return "", ErrInput
	}
	return strconv.FormatInt(parsed, 10), nil
}

func (s *Service) ImportCatalogSelection(ctx context.Context, input CatalogImportInput) (CatalogImportResult, error) {
	normalized, err := normalizeCatalogImportInput(input)
	if err != nil {
		return CatalogImportResult{}, err
	}
	if normalized.Provider == "anilist" {
		s.ensureAniListPatches(ctx)
	}
	fetched := s.fetchSelectedWorks(ctx, normalized.Provider, normalized.Type, normalized.ExternalIDs)
	if err := ctx.Err(); err != nil {
		return CatalogImportResult{}, err
	}
	result := CatalogImportResult{
		Requested:   len(normalized.ExternalIDs),
		ImportedIDs: make([]string, 0, len(normalized.ExternalIDs)),
		Failed:      make([]CatalogImportFailure, 0),
	}
	for _, id := range normalized.ExternalIDs {
		if err := ctx.Err(); err != nil {
			return CatalogImportResult{}, err
		}
		item, ok := fetched[id]
		if !ok || item.err != nil {
			message := "读取作品详情失败"
			if ok && item.err != nil {
				message = importFailureMessage(normalized.Provider, item.err)
			}
			result.Failed = append(result.Failed, CatalogImportFailure{ExternalID: id, Message: message})
			continue
		}
		s.applyAniListPatch(&item.entry)
		outcome, err := s.importWork(ctx, item.entry)
		if err != nil {
			return CatalogImportResult{}, err
		}
		switch outcome {
		case importCreated:
			result.Created++
			result.ImportedIDs = append(result.ImportedIDs, id)
		case importUpdated:
			result.Updated++
			result.ImportedIDs = append(result.ImportedIDs, id)
		default:
			result.Failed = append(result.Failed, CatalogImportFailure{
				ExternalID: id, Title: item.entry.Title, Message: "缺少有效标题，已跳过",
			})
		}
	}
	return result, nil
}

func (s *Service) fetchSelectedWorks(ctx context.Context, provider string, workType WorkType, ids []string) map[string]selectedWorkFetch {
	jobs := make(chan string)
	results := make(chan selectedWorkFetch, len(ids))
	workerCount := min(catalogImportConcurrency, len(ids))
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				var entry importedWork
				var fetchErr error
				if provider == "anilist" {
					entry, fetchErr = s.importer.fetchAniListDetailWithRetry(ctx, id)
				} else {
					entry, fetchErr = s.importer.fetchTMDBDetailWithRetry(ctx, workType, id)
				}
				results <- selectedWorkFetch{id: id, entry: entry, err: fetchErr}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, id := range ids {
			select {
			case jobs <- id:
			case <-ctx.Done():
				return
			}
		}
	}()
	wg.Wait()
	close(results)
	fetched := make(map[string]selectedWorkFetch, len(ids))
	for item := range results {
		fetched[item.id] = item
	}
	return fetched
}

func (c importClient) fetchTMDBDetailWithRetry(ctx context.Context, workType WorkType, externalID string) (importedWork, error) {
	var entry importedWork
	if err := retryUpstream(ctx, func() error {
		var fetchErr error
		entry, fetchErr = c.fetchTMDBDetail(ctx, workType, externalID)
		return fetchErr
	}); err != nil {
		return importedWork{}, err
	}
	return entry, nil
}

func (c importClient) fetchTMDBDetail(ctx context.Context, workType WorkType, externalID string) (importedWork, error) {
	sourceType := string(workType)
	endpoint := "https://api.themoviedb.org/3/" + sourceType + "/" + externalID + "?language=zh-CN"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return importedWork{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.tmdb)
	var data tmdbWorkDetail
	if err := c.decode(request, &data); err != nil {
		return importedWork{}, err
	}
	if data.ID == 0 {
		parsed, parseErr := strconv.Atoi(externalID)
		if parseErr != nil {
			return importedWork{}, ErrInput
		}
		data.ID = parsed
	}
	genreIDs := make([]int, 0, len(data.Genres))
	for _, genre := range data.Genres {
		genreIDs = append(genreIDs, genre.ID)
	}
	if containsInt(genreIDs, 16) {
		return importedWork{}, errTMDBAnimation
	}
	countries := data.OriginCountry
	if len(countries) == 0 {
		for _, country := range data.ProductionCountries {
			countries = append(countries, country.ISO3166_1)
		}
	}
	return tmdbEntry(tmdbListItem{
		ID: data.ID, Title: data.Title, Name: data.Name,
		Original: data.OriginalTitle, OriginalName: data.OriginalName,
		Overview: data.Overview, Date: data.ReleaseDate, FirstDate: data.FirstAirDate,
		Poster: data.PosterPath, Backdrop: data.BackdropPath,
		Popularity: data.Popularity, Rating: data.VoteAverage,
		GenreIDs: genreIDs, Status: data.Status, OriginCountry: countries,
		OriginalLanguage: data.OriginalLanguage, EpisodeCount: data.NumberOfEpisodes,
	}, workType), nil
}

func importFailureMessage(provider string, err error) string {
	upstream := "TMDB"
	if provider == "anilist" {
		upstream = "AniList"
	}
	if errors.Is(err, errTMDBAnimation) {
		return "动画作品请切换到动漫分类，通过 AniList 导入"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "读取作品详情超时，请重试"
	}
	if errors.Is(err, context.Canceled) {
		return "读取已取消"
	}
	var statusErr upstreamHTTPError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusNotFound:
			return upstream + " 中未找到该作品"
		case http.StatusUnauthorized, http.StatusForbidden:
			return upstream + " 凭据无效，无法读取作品详情"
		case http.StatusTooManyRequests:
			return upstream + " 请求过于频繁，请稍后重试"
		default:
			return fmt.Sprintf("%s 返回异常（%d）", upstream, statusErr.StatusCode)
		}
	}
	return "读取 " + upstream + " 作品详情失败"
}
