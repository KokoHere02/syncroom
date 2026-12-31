package catalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestFetchAniListTMDBOverviewUsesPrimaryAliasAndYear(t *testing.T) {
	var requests []*http.Request
	client := importClient{
		tmdb: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requests = append(requests, request)
			return tmdbResponse(`{"results":[{"id":1429,"name":"进击的巨人","original_name":"進撃の巨人","overview":"人类为了对抗巨人而战。","first_air_date":"2013-04-07","popularity":100,"genre_ids":[16,18],"origin_country":["JP"],"original_language":"ja","number_of_episodes":25},{"id":999,"name":"进击的巨人","original_name":"進撃の巨人","overview":"错误的同名作品。","first_air_date":"2014-04-07","popularity":999,"genre_ids":[16,18],"origin_country":["JP"],"original_language":"ja","number_of_episodes":25}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "tv",
		Title: "进击的巨人", OriginalTitle: "進撃の巨人",
		LookupNames: []string{"进击的巨人", "巨人", "進撃の巨人", "Shingeki no Kyojin", "Attack on Titan"},
		ReleaseYear: 2013, EpisodeCount: 25, Region: "日本",
	}

	overview := client.fetchAniListTMDBOverview(context.Background(), entry)
	if overview != "人类为了对抗巨人而战。" {
		t.Fatalf("overview = %q", overview)
	}
	if len(requests) != 1 {
		t.Fatalf("request count = %d, want 1", len(requests))
	}
	request := requests[0]
	if request.URL.Path != "/3/search/tv" {
		t.Fatalf("request path = %q", request.URL.Path)
	}
	query := request.URL.Query()
	if query.Get("query") != "进击的巨人" || query.Get("language") != "zh-CN" ||
		query.Get("page") != "1" || query.Get("include_adult") != "false" {
		t.Fatalf("unexpected query: %s", request.URL.RawQuery)
	}
	if request.Header.Get("Authorization") != "Bearer test-token" {
		t.Fatalf("unexpected authorization header: %q", request.Header.Get("Authorization"))
	}
}

func TestFetchAniListTMDBOverviewTriesNextAlias(t *testing.T) {
	var queries []string
	client := importClient{
		tmdb: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			queries = append(queries, request.URL.Query().Get("query"))
			if request.URL.Query().Get("query") == "进击的巨人" {
				return tmdbResponse(`{"results":[]}`), nil
			}
			return tmdbResponse(`{"results":[{"id":1429,"title":"进击的巨人","original_title":"進撃の巨人","overview":"人类为了对抗巨人而战。","release_date":"2013-04-07","genre_ids":[16],"origin_country":["JP"],"original_language":"ja"}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "movie",
		Title: "进击的巨人", OriginalTitle: "進撃の巨人",
		LookupNames: []string{"进击的巨人", "進撃の巨人"}, ReleaseYear: 2013, Region: "日本",
	}

	if overview := client.fetchAniListTMDBOverview(context.Background(), entry); overview != "人类为了对抗巨人而战。" {
		t.Fatalf("overview = %q", overview)
	}
	if len(queries) != 2 || queries[0] != "进击的巨人" || queries[1] != "進撃の巨人" {
		t.Fatalf("queries = %#v", queries)
	}
}

func TestFetchAniListTMDBOverviewRejectsAmbiguousCandidatesAndCapsRequests(t *testing.T) {
	requests := 0
	client := importClient{
		tmdb: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			requests++
			return tmdbResponse(`{"results":[{"id":1,"name":"同名动画","original_name":"同名动画","overview":"候选一。","first_air_date":"2024-04-01","popularity":100,"genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":12},{"id":2,"name":"同名动画","original_name":"同名动画","overview":"候选二。","first_air_date":"2024-04-01","popularity":999,"genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":12}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "1", WorkType: string(WorkAnime), Format: "tv",
		Title: "同名动画", OriginalTitle: "同名动画",
		LookupNames: []string{"同名动画", "别名二", "别名三", "别名四", "别名五"},
		ReleaseYear: 2024, EpisodeCount: 12, Region: "日本",
	}

	if overview := client.fetchAniListTMDBOverview(context.Background(), entry); overview != "" {
		t.Fatalf("ambiguous overview = %q", overview)
	}
	if requests != tmdbOverviewMaxRequests {
		t.Fatalf("request count = %d, want %d", requests, tmdbOverviewMaxRequests)
	}
}

func TestTMDBOverviewRequestsSelectMediaTypes(t *testing.T) {
	aliases := []string{"作品一", "作品二", "作品三", "作品四"}
	cases := []struct {
		name         string
		format       string
		episodeCount int
		want         []WorkType
	}{
		{name: "movie", format: "movie", episodeCount: 1, want: []WorkType{WorkMovie, WorkMovie, WorkMovie, WorkMovie}},
		{name: "tv", format: "tv", episodeCount: 12, want: []WorkType{WorkTV, WorkTV, WorkTV, WorkTV}},
		{name: "single episode ova", format: "ova", episodeCount: 1, want: []WorkType{WorkMovie, WorkMovie, WorkTV, WorkTV}},
		{name: "multi episode ova", format: "ova", episodeCount: 4, want: []WorkType{WorkTV, WorkTV, WorkMovie, WorkMovie}},
		{name: "unknown format", format: "", episodeCount: 0, want: []WorkType{WorkTV, WorkTV, WorkMovie, WorkMovie}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requests := tmdbOverviewRequests(importedWork{
				Format: testCase.format, EpisodeCount: testCase.episodeCount,
			}, aliases)
			if len(requests) != len(testCase.want) {
				t.Fatalf("got %d requests, want %d", len(requests), len(testCase.want))
			}
			for index, want := range testCase.want {
				if requests[index].mediaType != want {
					t.Fatalf("request %d media type = %q, want %q", index, requests[index].mediaType, want)
				}
			}
		})
	}
}

func TestFetchAniListTMDBOverviewRejectsMissingChineseOverview(t *testing.T) {
	cases := []struct {
		name     string
		overview string
	}{
		{name: "empty", overview: ""},
		{name: "english only", overview: "An English overview."},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requests := 0
			body := `{"results":[{"id":1429,"name":"进击的巨人","original_name":"進撃の巨人","first_air_date":"2013-04-07","genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":25}]}`
			if testCase.overview != "" {
				body = `{"results":[{"id":1429,"name":"进击的巨人","original_name":"進撃の巨人","overview":"` + testCase.overview + `","first_air_date":"2013-04-07","genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":25}]}`
			}
			client := importClient{
				tmdb: "test-token",
				http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
					requests++
					return tmdbResponse(body), nil
				})},
			}
			entry := importedWork{
				Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "tv",
				Title: "进击的巨人", OriginalTitle: "進撃の巨人", ReleaseYear: 2013,
				EpisodeCount: 25, Region: "日本",
			}
			if overview := client.fetchAniListTMDBOverview(context.Background(), entry); overview != "" {
				t.Fatalf("overview = %q", overview)
			}
			if requests != 1 {
				t.Fatalf("request count = %d, want 1", requests)
			}
		})
	}
}

func TestFetchAniListTMDBOverviewUsesAliasAgreementToResolveTie(t *testing.T) {
	requests := 0
	client := importClient{
		tmdb: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requests++
			first := `{"id":1,"name":"同名动画","original_name":"同名动画","overview":"正确中文简介。","first_air_date":"2024-04-01","genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":12}`
			second := `{"id":2,"name":"同名动画","original_name":"同名动画","overview":"另一个中文简介。","first_air_date":"2024-04-01","genre_ids":[16],"origin_country":["JP"],"original_language":"ja","number_of_episodes":12}`
			if request.URL.Query().Get("query") == "同名动画" {
				return tmdbResponse(`{"results":[` + first + `,` + second + `]}`), nil
			}
			return tmdbResponse(`{"results":[` + first + `]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "1", WorkType: string(WorkAnime), Format: "tv",
		Title: "同名动画", OriginalTitle: "同名动画",
		LookupNames: []string{"同名动画", "别名甲", "别名乙", "别名丙"},
		ReleaseYear: 2024, EpisodeCount: 12, Region: "日本",
	}

	if overview := client.fetchAniListTMDBOverview(context.Background(), entry); overview != "正确中文简介。" {
		t.Fatalf("overview = %q", overview)
	}
	if requests != 3 {
		t.Fatalf("request count = %d, want 3", requests)
	}
}

func TestFetchAniListTMDBOverviewSkipsWithoutTokenAndSwallowsErrors(t *testing.T) {
	requests := 0
	withoutToken := importClient{http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
		requests++
		return tmdbResponse(`{"results":[]}`), nil
	})}}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime),
		Title: "进击的巨人", Format: "tv",
	}
	if overview := withoutToken.fetchAniListTMDBOverview(context.Background(), entry); overview != "" {
		t.Fatalf("overview without token = %q", overview)
	}
	if requests != 0 {
		t.Fatalf("request count without token = %d", requests)
	}

	failing := importClient{
		tmdb: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network unavailable")
		})},
	}
	if overview := failing.fetchAniListTMDBOverview(context.Background(), entry); overview != "" {
		t.Fatalf("overview after upstream failure = %q", overview)
	}
}

func TestMergeImportedOverviewPreservesExistingAniListOverview(t *testing.T) {
	anime := importedWork{Provider: "anilist", Overview: "AniList English overview"}
	cases := []struct {
		name             string
		existingOverview string
		hasExisting      bool
		tmdbOverview     string
		want             string
	}{
		{name: "new work uses tmdb", tmdbOverview: "TMDB 中文简介", want: "TMDB 中文简介"},
		{name: "new work falls back to anilist", want: "AniList English overview"},
		{name: "existing work keeps chinese overview", existingOverview: "已有中文简介", hasExisting: true, want: "已有中文简介"},
		{name: "existing work fills empty overview", existingOverview: " ", hasExisting: true, want: "AniList English overview"},
		{name: "tmdb match replaces existing overview", existingOverview: "旧简介", hasExisting: true, tmdbOverview: "新中文简介", want: "新中文简介"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := mergeImportedOverview(anime, testCase.existingOverview, testCase.hasExisting, testCase.tmdbOverview)
			if got != testCase.want {
				t.Fatalf("overview = %q, want %q", got, testCase.want)
			}
		})
	}

	tmdbWork := importedWork{Provider: "tmdb", Overview: "TMDB original overview"}
	if got := mergeImportedOverview(tmdbWork, "existing", true, "ignored"); got != "TMDB original overview" {
		t.Fatalf("tmdb overview = %q", got)
	}
}

func TestValidChineseTMDBOverviewRequiresHanCharacters(t *testing.T) {
	if got := validChineseTMDBOverview("  中文简介。 "); got != "中文简介。" {
		t.Fatalf("chinese overview = %q", got)
	}
	for _, value := range []string{"", "   ", "An English overview.", "12345"} {
		if got := validChineseTMDBOverview(value); got != "" {
			t.Fatalf("non-Chinese overview %q accepted as %q", strings.TrimSpace(value), got)
		}
	}
}
