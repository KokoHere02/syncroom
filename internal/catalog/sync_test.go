package catalog

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeCatalogSyncInput(t *testing.T) {
	discover, err := normalizeCatalogSyncInput(CatalogSyncInput{
		Provider: "anilist", Type: WorkAnime, Pages: 3,
	})
	if err != nil {
		t.Fatalf("normalize discover input: %v", err)
	}
	if discover.Mode != catalogSyncModeDiscover || discover.Sort != "popularity" || discover.Filters.Region != "" {
		t.Fatalf("unexpected normalized discover input: %#v", discover)
	}
	search, err := normalizeCatalogSyncInput(CatalogSyncInput{
		Provider: "tmdb", Type: WorkTV, Mode: catalogSyncModeSearch, Query: "  三体  ", Pages: 2,
	})
	if err != nil {
		t.Fatalf("normalize search input: %v", err)
	}
	if search.Query != "三体" || search.Sort != "" || search.Filters != (CatalogSyncFilters{}) {
		t.Fatalf("unexpected normalized search input: %#v", search)
	}

	invalidInputs := []CatalogSyncInput{
		{Provider: "tmdb", Type: WorkAnime, Mode: catalogSyncModeDiscover, Pages: 1},
		{Provider: "anilist", Type: WorkMovie, Mode: catalogSyncModeDiscover, Pages: 1},
		{Provider: "anilist", Type: WorkAnime, Mode: catalogSyncModeDiscover, Filters: CatalogSyncFilters{Region: "US"}, Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeSearch, Query: "", Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeSearch, Query: "三体", Sort: "rating", Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Query: "三体", Pages: 1},
		{Provider: "tmdb", Type: WorkAnime, Mode: catalogSyncModeDiscover, Filters: CatalogSyncFilters{Region: "JPN"}, Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Pages: 501},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Filters: CatalogSyncFilters{Genre: "animation"}, Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Filters: CatalogSyncFilters{Genre: "unknown"}, Pages: 1},
		{Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Filters: CatalogSyncFilters{YearFrom: 2026, YearTo: 2020}, Pages: 1},
	}
	for _, input := range invalidInputs {
		if _, err := normalizeCatalogSyncInput(input); err == nil {
			t.Fatalf("expected invalid input for %#v", input)
		}
	}
}

func TestNormalizeCatalogSearchInput(t *testing.T) {
	search, err := normalizeCatalogSearchInput(CatalogSearchInput{
		Provider: "tmdb", Type: WorkTV, Query: "  三体  ", Page: 2,
	})
	if err != nil {
		t.Fatalf("normalize search input: %v", err)
	}
	if search.Mode != catalogSyncModeSearch || search.Query != "三体" || search.Pages != 2 {
		t.Fatalf("unexpected normalized search input: %#v", search)
	}
	animeSearch, err := normalizeCatalogSearchInput(CatalogSearchInput{
		Provider: "anilist", Type: WorkAnime, Query: "進撃の巨人", Page: 1,
	})
	if err != nil || animeSearch.Provider != "anilist" || animeSearch.Type != WorkAnime {
		t.Fatalf("normalize anilist search: %#v %v", animeSearch, err)
	}

	invalidInputs := []CatalogSearchInput{
		{Provider: "", Type: WorkMovie, Query: "三体", Page: 1},
		{Provider: "tmdb", Type: WorkMovie, Query: "   ", Page: 1},
		{Provider: "tmdb", Type: WorkMovie, Query: strings.Repeat("幕", 101), Page: 1},
		{Provider: "tmdb", Type: WorkMovie, Query: "三体", Page: 0},
		{Provider: "tmdb", Type: WorkMovie, Query: "三体", Page: 501},
		{Provider: "tmdb", Type: WorkAnime, Query: "三体", Page: 1},
		{Provider: "anilist", Type: WorkTV, Query: "三体", Page: 1},
		{Provider: "tmdb", Type: WorkType("unknown"), Query: "三体", Page: 1},
	}
	for _, input := range invalidInputs {
		if _, err := normalizeCatalogSearchInput(input); err == nil {
			t.Fatalf("expected invalid search input for %#v", input)
		}
	}
}

func TestFetchTMDBDiscoverPageBuildsSortAndFilters(t *testing.T) {
	var requested *http.Request
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requested = request
			return tmdbResponse(`{"results":[{"id":550,"title":"搏击俱乐部","original_title":"Fight Club","release_date":"1999-10-15","genre_ids":[18]}]}`), nil
		})},
		tmdb: "test-token",
	}
	page, err := client.fetchTMDBDiscoverPage(context.Background(), CatalogSyncInput{
		Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Sort: "rating",
		Filters: CatalogSyncFilters{Region: "US", Genre: "action", YearFrom: 2020, YearTo: 2025},
	}, 2)
	if err != nil {
		t.Fatalf("fetch discover page: %v", err)
	}
	if requested.URL.Path != "/3/discover/movie" {
		t.Fatalf("unexpected endpoint: %s", requested.URL.Path)
	}
	query := requested.URL.Query()
	expected := map[string]string{
		"sort_by":                  "vote_average.desc",
		"vote_count.gte":           "200",
		"with_origin_country":      "US",
		"with_genres":              "28",
		"without_genres":           "16",
		"primary_release_date.gte": "2020-01-01",
		"primary_release_date.lte": "2025-12-31",
		"page":                     "2",
	}
	for key, want := range expected {
		if got := query.Get(key); got != want {
			t.Fatalf("query %s = %q, want %q", key, got, want)
		}
	}
	if page.RawCount != 1 || len(page.Entries) != 1 || page.Entries[0].WorkType != string(WorkMovie) {
		t.Fatalf("unexpected page: %#v", page)
	}
}

func TestFetchTMDBDiscoverPageExcludesAnimation(t *testing.T) {
	var requested *http.Request
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requested = request
			return tmdbResponse(`{"results":[{"id":100,"name":"国产动画","original_name":"国产动画","first_air_date":"2024-01-01","genre_ids":[16],"origin_country":["CN"],"original_language":"zh"},{"id":101,"name":"国产剧集","original_name":"国产剧集","first_air_date":"2024-01-01","genre_ids":[18],"origin_country":["CN"],"original_language":"zh"}]}`), nil
		})},
		tmdb: "test-token",
	}
	page, err := client.fetchTMDBDiscoverPage(context.Background(), CatalogSyncInput{
		Provider: "tmdb", Type: WorkTV, Mode: catalogSyncModeDiscover, Sort: "popularity",
		Filters: CatalogSyncFilters{Region: "CN"},
	}, 1)
	if err != nil {
		t.Fatalf("fetch discover page: %v", err)
	}
	if requested.URL.Path != "/3/discover/tv" {
		t.Fatalf("unexpected endpoint: %s", requested.URL.Path)
	}
	query := requested.URL.Query()
	if query.Get("without_genres") != "16" || query.Get("with_genres") != "" ||
		query.Get("with_origin_country") != "CN" {
		t.Fatalf("unexpected discover filters: %s", requested.URL.RawQuery)
	}
	if page.RawCount != 2 || len(page.Entries) != 1 || page.Entries[0].ExternalID != "101" ||
		page.Entries[0].Region != "中国大陆" {
		t.Fatalf("unexpected discover page: %#v", page)
	}

	if _, err := client.fetchTMDBDiscoverPage(context.Background(), CatalogSyncInput{
		Provider: "tmdb", Type: WorkTV, Mode: catalogSyncModeDiscover, Sort: "popularity",
	}, 1); err != nil {
		t.Fatalf("fetch discover page without region: %v", err)
	}
	if requested.URL.Query().Has("with_origin_country") {
		t.Fatalf("discover should omit region when unset: %s", requested.URL.RawQuery)
	}
}

func TestFetchTMDBSearchExcludesAnimationAndKeepsRawCount(t *testing.T) {
	var requestedURL *url.URL
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requestedURL = request.URL
			return tmdbResponse(`{"page":3,"total_pages":7,"total_results":123,"results":[{"id":1,"name":"日本动画","original_name":"アニメ","first_air_date":"2024-01-01","poster_path":"/one.jpg","genre_ids":[16,18],"origin_country":["JP"],"original_language":"ja"},{"id":2,"name":"普通剧集","original_name":"ドラマ","first_air_date":"2024-01-01","genre_ids":[18],"origin_country":["JP"],"original_language":"ja"},{"id":3,"name":"中国动画","original_name":"中国动画","first_air_date":"2024-01-01","genre_ids":[16,10759],"origin_country":["CN"],"original_language":"zh"}]}`), nil
		})},
		tmdb: "test-token",
	}
	page, err := client.fetchTMDBSearch(context.Background(), CatalogSyncInput{
		Provider: "tmdb", Type: WorkTV, Mode: catalogSyncModeSearch, Query: "剧",
	}, 3)
	if err != nil {
		t.Fatalf("fetch search page: %v", err)
	}
	if requestedURL.Path != "/3/search/tv" || requestedURL.Query().Get("query") != "剧" ||
		requestedURL.Query().Get("page") != "3" || requestedURL.Query().Has("sort_by") {
		t.Fatalf("unexpected search request URL: %s", requestedURL.String())
	}
	if page.RawCount != 3 || len(page.Entries) != 1 || page.Entries[0].WorkType != string(WorkTV) ||
		page.Entries[0].ExternalID != "2" || page.Entries[0].Region != "日本" {
		t.Fatalf("unexpected search page: %#v", page)
	}
	if page.Page != 3 || page.TotalPages != 7 || page.TotalResults != 123 {
		t.Fatalf("unexpected search page metadata: %#v", page)
	}
}

func TestFetchCatalogSyncPageRetriesRateLimit(t *testing.T) {
	attempts := 0
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			return tmdbResponse(`{"results":[]}`), nil
		})},
		tmdb: "test-token",
	}
	if _, err := client.fetchCatalogSyncPageWithRetry(context.Background(), CatalogSyncInput{
		Provider: "tmdb", Type: WorkMovie, Mode: catalogSyncModeDiscover, Sort: "popularity",
	}, 1); err != nil {
		t.Fatalf("retry rate-limited request: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("got %d attempts, want 2", attempts)
	}
}

func tmdbResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
