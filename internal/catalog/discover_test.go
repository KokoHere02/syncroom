package catalog

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type discoverRoundTrip func(*http.Request) (*http.Response, error)

func (f discoverRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestFetchTMDBDiscoverMapsAnimeGenres(t *testing.T) {
	var requestedURL string
	var authorization string
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requestedURL = request.URL.String()
			authorization = request.Header.Get("Authorization")
			body := `{"results":[{"id":65733,"name":"哆啦A梦","original_name":"ドラえもん","overview":"简介","first_air_date":"2005-04-22","poster_path":"/poster.jpg","backdrop_path":"/backdrop.jpg","popularity":480.3,"vote_average":8.049,"genre_ids":[10759,16,35,10765,10762,10751],"origin_country":["JP"],"original_language":"ja"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})},
		tmdb: "test-token",
	}

	entries, err := client.fetchTMDBDiscover(context.Background(), WorkAnime, 2)
	if err != nil {
		t.Fatalf("fetch TMDB discover: %v", err)
	}
	if !strings.Contains(requestedURL, "/discover/tv") ||
		!strings.Contains(requestedURL, "page=2") ||
		!strings.Contains(requestedURL, "with_genres=16") ||
		!strings.Contains(requestedURL, "with_origin_country=JP") {
		t.Fatalf("unexpected request URL: %s", requestedURL)
	}
	if authorization != "Bearer test-token" {
		t.Fatalf("unexpected authorization header: %q", authorization)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	entry := entries[0]
	if entry.WorkType != string(WorkAnime) {
		t.Fatalf("got work type %q, want %q", entry.WorkType, WorkAnime)
	}
	if entry.GenreNames != "动作 冒险 动画 喜剧 科幻 奇幻 儿童 家庭" {
		t.Fatalf("got genre names %q", entry.GenreNames)
	}
}

func TestNormalizeGenreNamesExpandsLegacyCompoundsAndTranslatesAliases(t *testing.T) {
	if got := normalizeGenreNames("动作冒险 动作 科幻奇幻 动画"); got != "动作 冒险 科幻 奇幻 动画" {
		t.Fatalf("legacy compound genres were not normalized: %q", got)
	}
	if got := normalizeGenreValues([]string{"Sci-Fi", "Slice of Life", "Adventure"}); got != "科幻 日常 冒险" {
		t.Fatalf("source genre aliases were not translated: %q", got)
	}
	if got := tmdbGenreNames([]int{10759, 28, 12, 10765, 878, 14}); got != "动作 冒险 科幻 奇幻" {
		t.Fatalf("duplicate expanded genres were not removed: %q", got)
	}
}

func TestMergeGenreNamesKeepsExistingValue(t *testing.T) {
	if got := mergeGenreNames("", "动画 喜剧"); got != "动画 喜剧" {
		t.Fatalf("empty incoming genre names erased existing value: %q", got)
	}
	if got := mergeGenreNames("科幻 动作", "动画 喜剧"); got != "科幻 动作" {
		t.Fatalf("incoming genre names were not applied: %q", got)
	}
}

func TestBuildCatalogFacetsAggregatesCanonicalValues(t *testing.T) {
	facets := buildCatalogFacets([]catalogFacetRow{
		{genreNames: "动作冒险 动作 科幻奇幻", region: "日本", airStatus: "ended", releaseYear: 2005},
		{genreNames: "动作 喜剧", region: "日本", airStatus: "", releaseYear: 2024},
		{genreNames: "剧情", region: "美国", airStatus: "ended", releaseYear: 2026},
	})

	if facets.Total != 3 {
		t.Fatalf("got total %d, want 3", facets.Total)
	}
	wantGenres := []FacetOption{
		{Value: "动作", Count: 2},
		{Value: "剧情", Count: 1},
		{Value: "喜剧", Count: 1},
		{Value: "冒险", Count: 1},
		{Value: "科幻", Count: 1},
		{Value: "奇幻", Count: 1},
	}
	if len(facets.Genres) != len(wantGenres) {
		t.Fatalf("got genres %#v, want %#v", facets.Genres, wantGenres)
	}
	for index := range wantGenres {
		if facets.Genres[index] != wantGenres[index] {
			t.Fatalf("got genres %#v, want %#v", facets.Genres, wantGenres)
		}
	}
	if len(facets.Regions) != 2 || facets.Regions[0] != (FacetOption{Value: "日本", Count: 2}) ||
		facets.Regions[1] != (FacetOption{Value: "美国", Count: 1}) {
		t.Fatalf("unexpected regions: %#v", facets.Regions)
	}
	if len(facets.Years) != 3 || facets.Years[0].Value != "2026" ||
		facets.Years[1].Value != "2024" || facets.Years[2].Value != "更早" {
		t.Fatalf("unexpected years: %#v", facets.Years)
	}
	if len(facets.Statuses) != 1 || facets.Statuses[0] != (FacetOption{Value: "ended", Count: 2}) {
		t.Fatalf("unexpected statuses: %#v", facets.Statuses)
	}
}
