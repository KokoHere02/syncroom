package catalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAniListEntryUsesNativeTitleAndKeepsLookupNames(t *testing.T) {
	entry := anilistEntry(anilistMedia{
		ID: 16498,
		Title: anilistTitle{
			Romaji: "Shingeki no Kyojin", English: "Attack on Titan", Native: "進撃の巨人",
		},
		Synonyms:     []string{"AoT", "巨人"},
		Format:       "TV",
		Episodes:     25,
		SeasonYear:   2013,
		Status:       "FINISHED",
		Country:      "JP",
		AverageScore: 86,
	})
	if entry.Provider != "anilist" || entry.WorkType != string(WorkAnime) || entry.Format != "tv" {
		t.Fatalf("unexpected identity: %#v", entry)
	}
	if entry.Title != "進撃の巨人" || entry.OriginalTitle != "進撃の巨人" {
		t.Fatalf("expected native fallback title, got %q / %q", entry.Title, entry.OriginalTitle)
	}
	joined := strings.Join(entry.LookupNames, "|")
	for _, want := range []string{"進撃の巨人", "Shingeki no Kyojin", "Attack on Titan", "AoT", "巨人"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("lookup names %q missing %q", joined, want)
		}
	}
}

func TestApplyAniListPatchUsesChineseAndLeavesMissingEntryNative(t *testing.T) {
	service := Service{patchesLoaded: true, patches: map[int64]anilistTitlePatch{
		16498: {ID: 16498, Title: "进击的巨人", Synonyms: []string{"巨人"}},
	}}
	entry := anilistEntry(anilistMedia{
		ID: 16498, Title: anilistTitle{Romaji: "Shingeki no Kyojin", English: "Attack on Titan", Native: "進撃の巨人"},
		Format: "TV",
	})
	service.applyAniListPatch(&entry)
	if entry.Title != "进击的巨人" {
		t.Fatalf("patched title = %q", entry.Title)
	}
	joined := strings.Join(entry.LookupNames, "|")
	for _, want := range []string{"进击的巨人", "巨人", "進撃の巨人", "Shingeki no Kyojin", "Attack on Titan"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("patched lookup names %q missing %q", joined, want)
		}
	}

	missing := anilistEntry(anilistMedia{
		ID: 99, Title: anilistTitle{Romaji: "Fallback", Native: "日本語タイトル"}, Format: "MOVIE",
	})
	service.applyAniListPatch(&missing)
	if missing.Title != "日本語タイトル" || missing.Format != "movie" {
		t.Fatalf("missing patch should keep native title: %#v", missing)
	}
}

func TestLocalizeAniListWorkLabelsRemovesStalePatchNames(t *testing.T) {
	previous := anilistTitlePatch{ID: 16498, Title: "进击的巨人", Synonyms: []string{"旧中文别名"}}
	current := anilistTitlePatch{ID: 16498, Title: "新译名", Synonyms: []string{"新中文别名"}}
	rawLookup := `["进击的巨人","進撃の巨人","Shingeki no Kyojin","Attack on Titan","旧中文别名"]`

	title, encoded, err := localizeAniListWorkLabels(
		"进击的巨人", "進撃の巨人", rawLookup, previous, true, current, true,
	)
	if err != nil {
		t.Fatalf("localize work labels: %v", err)
	}
	if title != "新译名" {
		t.Fatalf("localized title = %q", title)
	}
	names := decodeLookupNames(encoded)
	joined := strings.Join(names, "|")
	for _, want := range []string{"新译名", "新中文别名", "進撃の巨人", "Shingeki no Kyojin", "Attack on Titan"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("localized names %q missing %q", joined, want)
		}
	}
	for _, stale := range []string{"进击的巨人", "旧中文别名"} {
		if strings.Contains(joined, stale) {
			t.Fatalf("localized names %q kept stale %q", joined, stale)
		}
	}

	fallbackTitle, fallbackEncoded, err := localizeAniListWorkLabels(
		"新译名", "進撃の巨人", encoded, current, true, anilistTitlePatch{}, false,
	)
	if err != nil {
		t.Fatalf("remove work patch: %v", err)
	}
	if fallbackTitle != "進撃の巨人" {
		t.Fatalf("fallback title = %q", fallbackTitle)
	}
	if fallbackNames := strings.Join(decodeLookupNames(fallbackEncoded), "|"); strings.Contains(fallbackNames, "新译名") {
		t.Fatalf("fallback names kept removed patch title: %q", fallbackNames)
	}
}

func TestFetchAniListPageSearchesWithKeywordAndMapsMedia(t *testing.T) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	client := importClient{http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"data":{"Page":{"pageInfo":{"total":25,"currentPage":2,"lastPage":2,"perPage":20,"hasNextPage":false},"media":[{"id":16498,"title":{"romaji":"Shingeki no Kyojin","english":"Attack on Titan","native":"進撃の巨人"},"synonyms":["AoT"],"format":"TV","episodes":25,"seasonYear":2013,"status":"FINISHED","countryOfOrigin":"JP","genres":["Action"],"averageScore":86,"popularity":100}]}}}`)),
		}, nil
	})}}
	page, err := client.fetchAniListPage(context.Background(), CatalogSyncInput{
		Provider: "anilist", Type: WorkAnime, Mode: catalogSyncModeSearch, Query: "巨人",
	}, 2)
	if err != nil {
		t.Fatalf("fetch anilist search: %v", err)
	}
	if !strings.Contains(body.Query, "search:$search") || body.Variables["search"] != "巨人" {
		t.Fatalf("unexpected request: %#v", body)
	}
	if body.Variables["page"] != float64(2) || body.Variables["perPage"] != float64(catalogSyncPageSize) {
		t.Fatalf("unexpected pagination variables: %#v", body.Variables)
	}
	if page.TotalResults != 25 || page.TotalPages != 2 || page.Page != 2 || len(page.Entries) != 1 {
		t.Fatalf("unexpected page: %#v", page)
	}
	entry := page.Entries[0]
	if entry.Title != "進撃の巨人" || entry.Format != "tv" || entry.EpisodeCount != 25 {
		t.Fatalf("unexpected entry: %#v", entry)
	}
}

func TestFetchAniListPatchesParsesPatchFile(t *testing.T) {
	client := importClient{
		http: &http.Client{Transport: discoverRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`[{"id":16498,"title":" 進擊的巨人 ","synonyms":["巨人","巨人",""]},{"id":0,"title":"无效"}]`)),
			}, nil
		})},
		chinesePatchURL: "https://example.test/anilist-chinese.json",
	}
	patches, err := client.fetchAniListPatches(context.Background())
	if err != nil {
		t.Fatalf("fetch patches: %v", err)
	}
	if len(patches) != 1 || patches[0].ID != 16498 || patches[0].Title != "进击的巨人" {
		t.Fatalf("unexpected patches: %#v", patches)
	}
	if len(patches[0].Synonyms) != 1 || patches[0].Synonyms[0] != "巨人" {
		t.Fatalf("unexpected synonyms: %#v", patches[0].Synonyms)
	}
}

func TestMatchAniListPatchIDsSupportsSimplifiedChineseAndSynonyms(t *testing.T) {
	patches := map[int64]anilistTitlePatch{
		16498: {ID: 16498, Title: "進擊的巨人", Synonyms: []string{"巨人"}},
		1:     {ID: 1, Title: "星際牛仔"},
		2:     {ID: 2, Title: "鋼之鍊金術師", Synonyms: []string{"篮球飞人"}},
	}
	assertIDs := func(query string, want ...int) {
		t.Helper()
		got := matchAniListPatchIDsFrom(patches, query)
		if len(got) != len(want) {
			t.Fatalf("match %q = %v, want %v", query, got, want)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Fatalf("match %q = %v, want %v", query, got, want)
			}
		}
	}
	assertIDs("进击的巨人", 16498)
	assertIDs("進擊", 16498)
	assertIDs("巨人", 16498)
	assertIDs("钢之炼金术师", 2)
	assertIDs("不存在")

	large := make(map[int64]anilistTitlePatch, anilistPatchSearchLimit+5)
	for id := int64(1); id <= anilistPatchSearchLimit+5; id++ {
		large[id] = anilistTitlePatch{ID: id, Title: "测试作品"}
	}
	if got := matchAniListPatchIDsFrom(large, "测试"); len(got) != anilistPatchSearchLimit {
		t.Fatalf("matched %d patches, want limit %d", len(got), anilistPatchSearchLimit)
	}
}

func TestFetchAniListPageUsesPatchMatchedIDs(t *testing.T) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	client := importClient{http: &http.Client{Transport: discoverRoundTrip(func(request *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"data":{"Page":{"pageInfo":{"total":2,"currentPage":1,"lastPage":1,"perPage":20,"hasNextPage":false},"media":[{"id":16498,"title":{"native":"進撃の巨人"},"format":"TV"}]}}}`)),
		}, nil
	})}}
	page, err := client.fetchAniListPage(context.Background(), CatalogSyncInput{
		Provider: "anilist", Type: WorkAnime, Mode: catalogSyncModeSearch, Query: "进击的巨人",
		aniListIDs: []int{16498, 5},
	}, 1)
	if err != nil {
		t.Fatalf("fetch anilist by patch ids: %v", err)
	}
	if !strings.Contains(body.Query, "id_in:$ids") || strings.Contains(body.Query, "search:$search") {
		t.Fatalf("unexpected query: %s", body.Query)
	}
	ids, ok := body.Variables["ids"].([]any)
	if !ok || len(ids) != 2 || ids[0] != float64(16498) || ids[1] != float64(5) {
		t.Fatalf("unexpected ids variable: %#v", body.Variables["ids"])
	}
	if page.TotalResults != 2 || len(page.Entries) != 1 || page.Entries[0].Title != "進撃の巨人" {
		t.Fatalf("unexpected page: %#v", page)
	}
}

func TestLookupNamesJSONAndChannelValidation(t *testing.T) {
	encoded, err := encodeLookupNames("进击的巨人", "進撃の巨人", "Attack on Titan", "进击的巨人")
	if err != nil {
		t.Fatalf("encode lookup names: %v", err)
	}
	names := decodeLookupNames(encoded)
	if len(names) != 3 || names[0] != "进击的巨人" || names[2] != "Attack on Titan" {
		t.Fatalf("decoded names = %#v (%s)", names, encoded)
	}
	if !validCatalogChannel("anilist", WorkAnime) || validCatalogChannel("tmdb", WorkAnime) ||
		validCatalogChannel("anilist", WorkMovie) {
		t.Fatal("unexpected channel validation")
	}
	if normalizeCatalogFormat("anilist", WorkAnime, "TV_SHORT") != "tv_short" ||
		normalizeCatalogFormat("anilist", WorkAnime, "UNKNOWN") != "" {
		t.Fatal("unexpected anilist format normalization")
	}
	if !IsLegacyCatalogWork("tmdb", "anime") || IsLegacyCatalogWork("anilist", "anime") ||
		IsLegacyCatalogWork("tmdb", "movie") {
		t.Fatal("unexpected legacy work classification")
	}
}
