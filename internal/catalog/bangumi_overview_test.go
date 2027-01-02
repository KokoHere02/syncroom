package catalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFetchAniListBangumiOverviewMatchesExactSubject(t *testing.T) {
	var requests int
	var search bangumiSearchRequest
	var requestURL, userAgent, authorization, contentType string
	client := importClient{
		bangumiUserAgent:   "SyncroomTest/1.0 (test@example.com)",
		bangumiAccessToken: "test-token",
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requests++
			requestURL = request.URL.String()
			userAgent = request.Header.Get("User-Agent")
			authorization = request.Header.Get("Authorization")
			contentType = request.Header.Get("Content-Type")
			if err := json.NewDecoder(request.Body).Decode(&search); err != nil {
				t.Fatalf("decode search body: %v", err)
			}
			return tmdbResponse(`{"data":[{"id":12,"type":2,"name":"進撃の巨人","name_cn":"进击的巨人","summary":"人类为了对抗巨人而战。","date":"2013-04-07","platform":"TV","eps":25,"total_episodes":25},{"id":99,"type":2,"name":"進撃の巨人","name_cn":"进击的巨人","summary":"错误的同名作品。","date":"2013-04-07","platform":"TV","eps":12,"total_episodes":12}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "tv",
		Title: "进击的巨人", OriginalTitle: "進撃の巨人",
		LookupNames: []string{"进击的巨人", "進撃の巨人", "Attack on Titan"},
		ReleaseYear: 2013, EpisodeCount: 25,
	}

	if overview := client.fetchAniListBangumiOverview(context.Background(), entry); overview != "人类为了对抗巨人而战。" {
		t.Fatalf("overview = %q", overview)
	}
	if requests != 1 {
		t.Fatalf("request count = %d, want 1", requests)
	}
	if requestURL != bangumiSearchEndpoint+"?limit=10&offset=0" {
		t.Fatalf("request URL = %q", requestURL)
	}
	if userAgent != "SyncroomTest/1.0 (test@example.com)" || authorization != "Bearer test-token" ||
		contentType != "application/json" {
		t.Fatalf("unexpected headers: user-agent=%q authorization=%q content-type=%q", userAgent, authorization, contentType)
	}
	if search.Keyword != "进击的巨人" || search.Sort != "match" || len(search.Filter.Type) != 1 ||
		search.Filter.Type[0] != 2 || search.Filter.NSFW {
		t.Fatalf("unexpected search body: %#v", search)
	}
}

func TestFetchAniListBangumiOverviewTriesNextAlias(t *testing.T) {
	var queries []string
	client := importClient{
		bangumiUserAgent: "SyncroomTest/1.0 (test@example.com)",
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			var search bangumiSearchRequest
			if err := json.NewDecoder(request.Body).Decode(&search); err != nil {
				t.Fatalf("decode search body: %v", err)
			}
			queries = append(queries, search.Keyword)
			if search.Keyword == "进击的巨人 第一季" {
				return tmdbResponse(`{"data":[]}`), nil
			}
			return tmdbResponse(`{"data":[{"id":12,"type":2,"name":"進撃の巨人","name_cn":"进击的巨人","summary":"人类为了对抗巨人而战。","date":"2013-04-07","platform":"TV","eps":25,"total_episodes":25}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "tv",
		Title: "进击的巨人 第一季", OriginalTitle: "進撃の巨人",
		ReleaseYear: 2013, EpisodeCount: 25,
	}

	if overview := client.fetchAniListBangumiOverview(context.Background(), entry); overview != "人类为了对抗巨人而战。" {
		t.Fatalf("overview = %q", overview)
	}
	if len(queries) != 2 || queries[0] != "进击的巨人 第一季" || queries[1] != "進撃の巨人" {
		t.Fatalf("queries = %#v", queries)
	}
}

func TestFetchAniListBangumiOverviewRejectsAmbiguousCandidatesAndCapsRequests(t *testing.T) {
	requests := 0
	client := importClient{
		bangumiUserAgent: "SyncroomTest/1.0 (test@example.com)",
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			requests++
			return tmdbResponse(`{"data":[{"id":1,"type":2,"name":"同名动画","name_cn":"同名动画","summary":"简介一。","date":"2024-04-01","platform":"TV","eps":12,"total_episodes":12},{"id":2,"type":2,"name":"同名动画","name_cn":"同名动画","summary":"简介二。","date":"2024-04-01","platform":"TV","eps":12,"total_episodes":12}]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "1", WorkType: string(WorkAnime), Format: "tv",
		Title: "同名动画", OriginalTitle: "同名动画",
		LookupNames: []string{"别名二", "别名三", "别名四"}, ReleaseYear: 2024, EpisodeCount: 12,
	}

	if overview := client.fetchAniListBangumiOverview(context.Background(), entry); overview != "" {
		t.Fatalf("ambiguous overview = %q", overview)
	}
	if requests != bangumiOverviewMaxRequests {
		t.Fatalf("request count = %d, want %d", requests, bangumiOverviewMaxRequests)
	}
}

func TestFetchAniListBangumiOverviewSkipsWithoutUserAgentAndRejectsNonChinese(t *testing.T) {
	requests := 0
	withoutUserAgent := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			requests++
			return tmdbResponse(`{"data":[]}`), nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "16498", WorkType: string(WorkAnime), Format: "tv",
		Title: "进击的巨人", OriginalTitle: "進撃の巨人", ReleaseYear: 2013, EpisodeCount: 25,
	}
	if overview := withoutUserAgent.fetchAniListBangumiOverview(context.Background(), entry); overview != "" {
		t.Fatalf("overview without user agent = %q", overview)
	}
	if requests != 0 {
		t.Fatalf("request count without user agent = %d", requests)
	}

	for _, summary := range []string{"", "An English overview."} {
		client := importClient{
			bangumiUserAgent: "SyncroomTest/1.0 (test@example.com)",
			http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
				body := `{"data":[{"id":12,"type":2,"name":"進撃の巨人","name_cn":"进击的巨人","summary":"` + summary + `","date":"2013-04-07","platform":"TV","eps":25,"total_episodes":25}]}`
				return tmdbResponse(body), nil
			})},
		}
		if overview := client.fetchAniListBangumiOverview(context.Background(), entry); overview != "" {
			t.Fatalf("non-Chinese overview = %q", overview)
		}
	}
}

func TestFetchAniListBangumiOverviewStopsAfterRateLimit(t *testing.T) {
	requests := 0
	client := importClient{
		bangumiUserAgent: "SyncroomTest/1.0 (test@example.com)",
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			requests++
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})},
	}
	entry := importedWork{
		Provider: "anilist", ExternalID: "1", WorkType: string(WorkAnime), Format: "tv",
		Title: "同名动画", OriginalTitle: "同名动画",
		LookupNames: []string{"别名二", "别名三", "别名四"},
	}
	if overview := client.fetchAniListBangumiOverview(context.Background(), entry); overview != "" {
		t.Fatalf("overview after rate limit = %q", overview)
	}
	if requests != 1 {
		t.Fatalf("request count after rate limit = %d, want 1", requests)
	}
}

func TestBangumiPlatformScore(t *testing.T) {
	cases := []struct {
		format   string
		platform string
		want     int
	}{
		{format: "tv", platform: "TV", want: 6},
		{format: "movie", platform: "剧场版", want: 6},
		{format: "movie", platform: "TV", want: -8},
		{format: "tv", platform: "剧场版", want: -8},
		{format: "ova", platform: "OVA", want: 6},
		{format: "ona", platform: "WEB", want: 6},
		{format: "special", platform: "TV", want: 0},
	}
	for _, testCase := range cases {
		if got := bangumiPlatformScore(testCase.format, testCase.platform); got != testCase.want {
			t.Fatalf("bangumiPlatformScore(%q, %q) = %d, want %d", testCase.format, testCase.platform, got, testCase.want)
		}
	}
}

func TestValidChineseBangumiOverviewRequiresHanCharacters(t *testing.T) {
	if got := validChineseBangumiOverview("  中文简介。 "); got != "中文简介。" {
		t.Fatalf("chinese overview = %q", got)
	}
	for _, value := range []string{"", "   ", "An English overview.", "12345"} {
		if got := validChineseBangumiOverview(value); got != "" {
			t.Fatalf("non-Chinese overview %q accepted as %q", value, got)
		}
	}
}
