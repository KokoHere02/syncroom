package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestNormalizeCatalogImportInput(t *testing.T) {
	input, err := normalizeCatalogImportInput(CatalogImportInput{
		Provider: " tmdb ", Type: WorkTV, ExternalIDs: []string{" 550 ", "001", "550"},
	})
	if err != nil {
		t.Fatalf("normalize import input: %v", err)
	}
	if input.Provider != "tmdb" || len(input.ExternalIDs) != 2 ||
		input.ExternalIDs[0] != "550" || input.ExternalIDs[1] != "1" {
		t.Fatalf("unexpected normalized import input: %#v", input)
	}
	anime, err := normalizeCatalogImportInput(CatalogImportInput{
		Provider: " anilist ", Type: WorkAnime, ExternalIDs: []string{" 16498 "},
	})
	if err != nil || anime.Provider != "anilist" || anime.ExternalIDs[0] != "16498" {
		t.Fatalf("unexpected normalized anilist input: %#v %v", anime, err)
	}

	invalidInputs := []CatalogImportInput{
		{Provider: "", Type: WorkMovie, ExternalIDs: []string{"550"}},
		{Provider: "anilist", Type: WorkMovie, ExternalIDs: []string{"550"}},
		{Provider: "tmdb", Type: WorkAnime, ExternalIDs: []string{"1396"}},
		{Provider: "tmdb", Type: WorkType("unknown"), ExternalIDs: []string{"550"}},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: nil},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: []string{""}},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: []string{"-1"}},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: []string{"0"}},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: []string{"1a"}},
		{Provider: "tmdb", Type: WorkMovie, ExternalIDs: []string{"../1"}},
	}
	for _, input := range invalidInputs {
		if _, err := normalizeCatalogImportInput(input); err == nil {
			t.Fatalf("expected invalid import input for %#v", input)
		}
	}

	tooMany := make([]string, 51)
	for index := range tooMany {
		tooMany[index] = strconv.Itoa(index + 1)
	}
	if _, err := normalizeCatalogImportInput(CatalogImportInput{
		Provider: "tmdb", Type: WorkMovie, ExternalIDs: tooMany,
	}); err == nil {
		t.Fatal("expected more than 50 unique items to be rejected")
	}

	atLimit := make([]string, 50)
	for index := range atLimit {
		atLimit[index] = strconv.Itoa(index + 1)
	}
	if normalized, err := normalizeCatalogImportInput(CatalogImportInput{
		Provider: "tmdb", Type: WorkMovie, ExternalIDs: atLimit,
	}); err != nil || len(normalized.ExternalIDs) != 50 {
		t.Fatalf("expected 50 items to be accepted: %v %#v", err, normalized)
	}
}

func TestFetchTMDBDetailMapsMovieAndTVFields(t *testing.T) {
	var requested []*http.Request
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
			requested = append(requested, request)
			switch request.URL.Path {
			case "/3/movie/550":
				return tmdbResponse(`{"id":550,"title":"搏击俱乐部","original_title":"Fight Club","overview":"共同建立搏击俱乐部。","release_date":"1999-10-15","poster_path":"/fight.jpg","backdrop_path":"/fight-backdrop.jpg","popularity":61.4,"vote_average":8.4,"status":"Released","production_countries":[{"iso_3166_1":"US"}],"original_language":"en","genres":[{"id":18,"name":"Drama"},{"id":53,"name":"Thriller"}]}`), nil
			case "/3/tv/1396":
				return tmdbResponse(`{"id":1396,"name":"进击的巨人","original_name":"進撃の巨人","overview":"围墙之外。","first_air_date":"2013-04-07","poster_path":"/titan.jpg","backdrop_path":"/titan-backdrop.jpg","popularity":300.2,"vote_average":8.7,"status":"Ended","origin_country":["JP"],"original_language":"ja","number_of_episodes":25,"genres":[{"id":16,"name":"Animation"},{"id":18,"name":"Drama"}]}`), nil
			default:
				return tmdbResponse(`{"id":99,"name":"普通剧集","first_air_date":"2024-01-01","status":"Returning Series","origin_country":["US"],"genres":[{"id":18,"name":"Drama"}]}`), nil
			}
		})},
		tmdb: "test-token",
	}

	movie, err := client.fetchTMDBDetail(context.Background(), WorkMovie, "550")
	if err != nil {
		t.Fatalf("fetch movie detail: %v", err)
	}
	if movie.ExternalID != "550" || movie.WorkType != string(WorkMovie) || movie.Title != "搏击俱乐部" ||
		movie.OriginalTitle != "Fight Club" || movie.ReleaseYear != 1999 || movie.Region != "美国" ||
		movie.AirStatus != "ended" || movie.GenreNames != "剧情 惊悚" ||
		movie.PosterURL != "https://image.tmdb.org/t/p/w780/fight.jpg" ||
		movie.SourceURL != "https://www.themoviedb.org/movie/550" {
		t.Fatalf("unexpected movie entry: %#v", movie)
	}

	tv, err := client.fetchTMDBDetail(context.Background(), WorkTV, "99")
	if err != nil {
		t.Fatalf("fetch tv detail: %v", err)
	}
	if tv.WorkType != string(WorkTV) || tv.Title != "普通剧集" || tv.ReleaseYear != 2024 ||
		tv.Region != "美国" || tv.GenreNames != "剧情" ||
		tv.SourceURL != "https://www.themoviedb.org/tv/99" {
		t.Fatalf("unexpected tv entry: %#v", tv)
	}

	if _, err := client.fetchTMDBDetail(context.Background(), WorkTV, "1396"); !errors.Is(err, errTMDBAnimation) {
		t.Fatalf("expected animation TV to be rejected, got %v", err)
	}
	for _, request := range requested {
		if request.Header.Get("Authorization") != "Bearer test-token" {
			t.Fatalf("unexpected authorization header: %q", request.Header.Get("Authorization"))
		}
		if request.URL.Query().Get("language") != "zh-CN" {
			t.Fatalf("unexpected language query: %s", request.URL.RawQuery)
		}
	}
}

func TestFetchTMDBDetailRetriesRateLimit(t *testing.T) {
	attempts := 0
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       http.NoBody,
				}, nil
			}
			return tmdbResponse(`{"id":550,"title":"搏击俱乐部","release_date":"1999-10-15","genres":[{"id":18}]}`), nil
		})},
		tmdb: "test-token",
	}
	if _, err := client.fetchTMDBDetailWithRetry(context.Background(), WorkMovie, "550"); err != nil {
		t.Fatalf("retry rate-limited detail request: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("got %d attempts, want 2", attempts)
	}
}

func TestImportFailureMessage(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{err: errTMDBAnimation, want: "动画作品请切换到动漫分类，通过 AniList 导入"},
		{err: context.DeadlineExceeded, want: "读取作品详情超时，请重试"},
		{err: upstreamHTTPError{StatusCode: http.StatusNotFound}, want: "TMDB 中未找到该作品"},
		{err: upstreamHTTPError{StatusCode: http.StatusUnauthorized}, want: "TMDB 凭据无效，无法读取作品详情"},
		{err: upstreamHTTPError{StatusCode: http.StatusTooManyRequests}, want: "TMDB 请求过于频繁，请稍后重试"},
		{err: fmt.Errorf("wrapped: %w", upstreamHTTPError{StatusCode: http.StatusBadGateway}), want: "TMDB 返回异常（502）"},
		{err: errors.New("network down"), want: "读取 TMDB 作品详情失败"},
	}
	for _, testCase := range cases {
		if got := importFailureMessage("tmdb", testCase.err); got != testCase.want {
			t.Fatalf("importFailureMessage(%v) = %q, want %q", testCase.err, got, testCase.want)
		}
	}
	if strings.TrimSpace(importFailureMessage("tmdb", context.Canceled)) == "" {
		t.Fatal("expected cancellation message")
	}
}
