package playback

import (
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeTitleAndSearchKeywords(t *testing.T) {
	if got := normalizeTitle("  【鬼滅之刃】 第一季！ "); got != "鬼灭之刃第一季" {
		t.Fatalf("normalizeTitle = %q", got)
	}
	work := catalogWorkLookup{
		Title: "鬼灭之刃", OriginalTitle: "鬼滅の刃",
		Aliases: "鬼灭,Kimetsu no Yaiba,炭治郎,第四个别名,第五个别名",
	}
	keywords := workSearchKeywords(work)
	if len(keywords) != 7 {
		t.Fatalf("keyword count = %d, keywords = %v", len(keywords), keywords)
	}
	if keywords[0] != "鬼灭之刃" || keywords[1] != "鬼滅の刃" || keywords[2] != "鬼灭" {
		t.Fatalf("unexpected keywords = %v", keywords)
	}
	if got := splitWorkAliases("甲，乙、丙;丁/戊|己"); len(got) != 6 {
		t.Fatalf("aliases = %v", got)
	}
}

func TestWorkSearchKeywordsUseLookupNamesField(t *testing.T) {
	work := catalogWorkLookup{
		Title: "进击的巨人", OriginalTitle: "進撃の巨人", Aliases: "旧别名不会优先",
		LookupNames: `["进击的巨人","進撃の巨人","Attack on Titan","Shingeki no Kyojin","巨人"]`,
	}
	keywords := workSearchKeywords(work)
	if len(keywords) != 5 || keywords[2] != "Attack on Titan" || keywords[4] != "巨人" {
		t.Fatalf("unexpected lookup keywords = %#v", keywords)
	}
	for _, keyword := range keywords {
		if keyword == "旧别名不会优先" {
			t.Fatalf("legacy aliases should not be used when lookup_names exists: %#v", keywords)
		}
	}
	if names := catalogWorkNames(work); len(names) < 5 {
		t.Fatalf("lookup names should participate in title matching: %#v", names)
	}
}

func TestWorkSearchKeywordsKeepAniListJapaneseAndPatchAliases(t *testing.T) {
	work := catalogWorkLookup{
		Title: "进击的巨人", OriginalTitle: "進撃の巨人",
		LookupNames: `["进击的巨人","進撃の巨人","巨人","Shingeki no Kyojin","Attack on Titan","AoT"]`,
	}
	keywords := workSearchKeywords(work)
	if len(keywords) != 6 {
		t.Fatalf("keyword count = %d, keywords = %v", len(keywords), keywords)
	}
	if keywords[1] != "進撃の巨人" || keywords[3] != "Shingeki no Kyojin" {
		t.Fatalf("Japanese or romaji lookup names missing: %v", keywords)
	}
}

func TestCatalogWorkFormatSeparatesAnimeMoviesFromSeries(t *testing.T) {
	movie := catalogWorkLookup{
		Type: "anime", Format: "movie", Title: "进击的巨人 剧场版", EpisodeCount: 1,
	}
	series := catalogWorkLookup{
		Type: "anime", Format: "tv", Title: "进击的巨人", EpisodeCount: 1,
	}
	if kind := catalogWorkContentKind(movie); kind != cmsContentMovie {
		t.Fatalf("anime movie kind = %v", kind)
	}
	if kind := catalogWorkContentKind(series); kind != cmsContentSeries {
		t.Fatalf("anime tv kind = %v", kind)
	}
}

func TestScoreAndClassifyWorkMatches(t *testing.T) {
	work := catalogWorkLookup{
		ID: "work", Title: "鬼灭之刃", OriginalTitle: "Kimetsu no Yaiba",
		Aliases: "炭治郎, Demon Slayer", ReleaseYear: 2019,
	}
	exact := macCMSVideo{
		ID: "101", Name: "鬼灭之刃", En: "Demon Slayer", Year: "2019",
	}
	score := scoreCMSVideo(exact, work, catalogWorkNames(work))
	if score < 1 {
		t.Fatalf("exact score = %.4f", score)
	}
	wrongYear := exact
	wrongYear.Year = "2005"
	if penalized := scoreCMSVideo(wrongYear, work, catalogWorkNames(work)); penalized >= score-0.1 {
		t.Fatalf("year penalty too small: exact=%.4f penalized=%.4f", score, penalized)
	}
	unrelated := macCMSVideo{ID: "102", Name: "星际穿越", Year: "2019"}
	if got := scoreCMSVideo(unrelated, work, catalogWorkNames(work)); got != 0 {
		t.Fatalf("unrelated score = %.4f", got)
	}
	season := macCMSVideo{ID: "103", Name: "鬼灭之刃 第一季", Year: "2019"}
	seasonStatus, seasonMatch, _ := classifyWorkMatches(rankedWorkMatches([]macCMSVideo{season}, work))
	if seasonStatus != workPlaybackMatched || seasonMatch == nil || seasonMatch.VodID != "103" {
		t.Fatalf("same-year season match = %s %+v", seasonStatus, seasonMatch)
	}
	bleach := catalogWorkLookup{
		ID: "work-bleach", Title: "死神", OriginalTitle: "Bleach", ReleaseYear: 2004,
	}
	original := macCMSVideo{ID: "102", Name: "死神Bleach", Year: "2004"}
	originalStatus, originalMatch, _ := classifyWorkMatches(rankedWorkMatches([]macCMSVideo{original}, bleach))
	if originalStatus != workPlaybackMatched || originalMatch == nil || originalMatch.VodID != "102" {
		t.Fatalf("original series match = %s %+v", originalStatus, originalMatch)
	}
	spinOff := macCMSVideo{
		ID: "104", Name: "死神 千年血战篇", En: "Bleach: Thousand-Year Blood War", Year: "2022",
	}
	spinOffStatus, spinOffMatch, _ := classifyWorkMatches(rankedWorkMatches([]macCMSVideo{spinOff}, bleach))
	if spinOffStatus != workPlaybackUnmatched || spinOffMatch != nil {
		t.Fatalf("different-year spin-off match = %s %+v", spinOffStatus, spinOffMatch)
	}
	if _, err := ensureWorkVideoMatches(work, unrelated); !hasCode(err, "PLAYBACK_CMS_MISMATCH") {
		t.Fatalf("unrelated video error = %v", err)
	}

	matchedStatus, matched, _ := classifyWorkMatches([]WorkPlaybackMatch{
		{VodID: "101", Title: "鬼灭之刃", Score: 0.96},
		{VodID: "102", Title: "鬼灭之刃 剧场版", Score: 0.88},
	})
	if matchedStatus != workPlaybackMatched || matched == nil || matched.VodID != "101" {
		t.Fatalf("classified = %s %+v", matchedStatus, matched)
	}
	ambiguousStatus, ambiguous, candidates := classifyWorkMatches([]WorkPlaybackMatch{
		{VodID: "101", Title: "鬼灭之刃", Score: 0.90},
		{VodID: "102", Title: "鬼灭之刃 剧场版", Score: 0.89},
	})
	if ambiguousStatus != workPlaybackAmbiguous || ambiguous != nil || len(candidates) != 2 {
		t.Fatalf("ambiguous = %s %+v %+v", ambiguousStatus, ambiguous, candidates)
	}
	unmatchedStatus, unmatched, empty := classifyWorkMatches(nil)
	if unmatchedStatus != workPlaybackUnmatched || unmatched != nil || len(empty) != 0 {
		t.Fatalf("unmatched = %s %+v %+v", unmatchedStatus, unmatched, empty)
	}
}

func TestMatchWorkDistinguishesMovieSeriesAndSeasonEditions(t *testing.T) {
	doraemon := catalogWorkLookup{
		ID: "doraemon", Type: "anime", Title: "哆啦A梦", OriginalTitle: "ドラえもん",
		Overview: "水田山葵版电视动画，简称水田版动画。", ReleaseYear: 2008,
	}
	series := macCMSVideo{
		ID: "1", Name: "哆啦A梦第一季中文版", TypeName: "日本动漫", Year: "2005",
		Remarks: "第142集已完结", PlayFrom: "线路",
		PlayURL: "第1集$https://cdn.example/1.m3u8#第142集$https://cdn.example/142.m3u8",
	}
	movie := macCMSVideo{
		ID: "2", Name: "哆啦A梦：大雄与绿巨人传", Sub: "哆啦A梦 第27部剧场版 / 映画ドラえもん",
		TypeName: "动画片", Year: "2008", Remarks: "正片", PlayFrom: "线路",
		PlayURL: "正片$https://cdn.example/movie.m3u8",
	}
	// Some CMS indexes put theatrical films under the anime category.
	mislabeledMovie := macCMSVideo{
		ID: "3", Name: "哆啦A梦：大雄与绿巨人传", TypeName: "日韩动漫", Year: "2008",
		Remarks: "HD国语", PlayFrom: "线路", PlayURL: "HD国语$https://cdn.example/movie-hd.m3u8",
	}
	multiVersionMovie := macCMSVideo{
		ID: "4", Name: "哆啦A梦：大雄的宇宙开拓史", TypeName: "日韩动漫", Year: "1981",
		Remarks: "HD中字|国语", PlayFrom: "线路",
		PlayURL: "HD中字$https://cdn.example/movie-cn.m3u8#HD国语$https://cdn.example/movie-dub.m3u8",
	}
	if kind := cmsVideoContentKind(series); kind != cmsContentSeries {
		t.Fatalf("series kind = %v", kind)
	}
	if kind := cmsVideoContentKind(movie); kind != cmsContentMovie {
		t.Fatalf("movie kind = %v", kind)
	}
	if kind := cmsVideoContentKind(mislabeledMovie); kind != cmsContentMovie {
		t.Fatalf("mislabeled movie kind = %v", kind)
	}
	if kind := cmsVideoContentKind(multiVersionMovie); kind != cmsContentMovie {
		t.Fatalf("multi-version movie kind = %v", kind)
	}
	if kind := catalogWorkContentKind(doraemon); kind != cmsContentSeries {
		t.Fatalf("work kind = %v", kind)
	}
	ranked := rankedWorkMatches([]macCMSVideo{movie, mislabeledMovie, series}, doraemon)
	if len(ranked) != 1 || ranked[0].VodID != "1" || ranked[0].Title != "哆啦A梦第一季中文版" {
		t.Fatalf("ranked matches = %+v", ranked)
	}
	if ranked[0].Score < workMatchStrongScore {
		t.Fatalf("season edition score = %.4f", ranked[0].Score)
	}
	status, matched, _ := classifyWorkMatches(ranked)
	if status != workPlaybackMatched || matched == nil || matched.VodID != "1" {
		t.Fatalf("classified = %s %+v", status, matched)
	}
	if _, err := ensureWorkVideoMatches(doraemon, movie); !hasCode(err, "PLAYBACK_CMS_MISMATCH") {
		t.Fatalf("movie confirmation error = %v", err)
	}
	if _, err := ensureWorkVideoMatches(doraemon, mislabeledMovie); !hasCode(err, "PLAYBACK_CMS_MISMATCH") {
		t.Fatalf("mislabeled movie confirmation error = %v", err)
	}

	older := doraemon
	older.ReleaseYear = 1979
	if matches := rankedWorkMatches([]macCMSVideo{series, multiVersionMovie}, older); len(matches) != 0 {
		t.Fatalf("far-year series should not match: %+v", matches)
	}

	movieWork := catalogWorkLookup{
		ID: "doraemon-movie", Type: "movie", Title: "哆啦A梦：大雄与绿巨人传",
		OriginalTitle: "映画ドラえもん のび太と緑の巨人伝", ReleaseYear: 2008,
	}
	if matches := rankedWorkMatches([]macCMSVideo{series}, movieWork); len(matches) != 0 {
		t.Fatalf("series should not match movie work: %+v", matches)
	}
	if match, err := ensureWorkVideoMatches(movieWork, movie); err != nil || match.VodID != "2" {
		t.Fatalf("movie work match = %+v, err=%v", match, err)
	}
}

func TestGatherCMSCandidatesStartsWithSelectedLineAndDeduplicates(t *testing.T) {
	lines := []macCMSLine{
		{Name: "主线路", Episodes: []macCMSEpisode{{Name: "1", URL: "https://cdn.example/a1.m3u8"}, {Name: "2", URL: "https://cdn.example/a2.m3u8"}}},
		{Name: "备用线路", Episodes: []macCMSEpisode{{Name: "1", URL: "https://cdn.example/b1.m3u8"}, {Name: "2", URL: "https://cdn.example/b2.m3u8"}}},
		{Name: "重复线路", Episodes: []macCMSEpisode{{Name: "1", URL: "https://cdn.example/b1.m3u8"}, {Name: "2", URL: "https://cdn.example/b2.m3u8"}}},
	}
	candidates := gatherCMSCandidatesWithFallback(lines, "备用线路", 1)
	if len(candidates) != 2 {
		t.Fatalf("candidate count = %d, candidates = %+v", len(candidates), candidates)
	}
	if candidates[0].lineName != "备用线路" || candidates[0].rawURL != "https://cdn.example/b2.m3u8" || candidates[0].priority != 10 {
		t.Fatalf("first candidate = %+v", candidates[0])
	}
	if candidates[1].lineName != "主线路" || candidates[1].rawURL != "https://cdn.example/a2.m3u8" || candidates[1].priority != 20 {
		t.Fatalf("fallback candidate = %+v", candidates[1])
	}
}

func TestDynamicPlaybackKeyAndInputValidation(t *testing.T) {
	base := cmsDynamicEntryKey("work", "source", "vod", 0, "主线路")
	if len(base) != 64 || strings.ToLower(base) != base {
		t.Fatalf("unexpected key = %q", base)
	}
	if base == cmsDynamicEntryKey("work", "source", "vod", 1, "主线路") {
		t.Fatal("episode index must change dynamic key")
	}
	if base == cmsDynamicEntryKey("work", "source", "vod", 0, "备用线路") {
		t.Fatal("line name must change dynamic key")
	}
	validIndex := 2
	normalized, index, lineName, err := validateDynamicPlaybackInput(DynamicPlaybackInput{
		SourceID: " source ", VodID: " vod-1 ", EpisodeIndex: &validIndex, LineName: " 主线路 ",
	})
	if err != nil || normalized.SourceID != "source" || normalized.VodID != "vod-1" ||
		index != 2 || lineName != "主线路" {
		t.Fatalf("normalized = %+v, index=%d, line=%q, err=%v", normalized, index, lineName, err)
	}
	for _, bad := range []DynamicPlaybackInput{
		{SourceID: "source", VodID: "vod", LineName: "主线路"},
		{SourceID: "source", VodID: "bad id", EpisodeIndex: &validIndex},
		{SourceID: "source", VodID: "vod", EpisodeIndex: &validIndex, LineName: strings.Repeat("线", 65)},
	} {
		if _, _, _, err := validateDynamicPlaybackInput(bad); err == nil {
			t.Fatalf("accepted invalid input %+v", bad)
		}
	}
}

func TestCMSCacheKeyChangesWhenSourceUpdates(t *testing.T) {
	params := url.Values{"ac": {"videolist"}, "wd": {"测试"}}
	first := cmsCacheKey("source", 100, params)
	if first != cmsCacheKey("source", 100, params) {
		t.Fatal("identical cache inputs must produce the same key")
	}
	if first == cmsCacheKey("source", 101, params) {
		t.Fatal("source updates must invalidate cached CMS responses")
	}
}
