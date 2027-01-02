package catalog

import "testing"

func TestMergeImportedOverviewPreservesExistingAniListOverview(t *testing.T) {
	anime := importedWork{Provider: "anilist", Overview: "AniList original overview"}
	cases := []struct {
		name             string
		existingOverview string
		hasExisting      bool
		preferred        string
		want             string
	}{
		{name: "new work uses preferred", preferred: "优先中文简介", want: "优先中文简介"},
		{name: "new work falls back to anilist", want: "AniList original overview"},
		{name: "existing work keeps chinese overview", existingOverview: "已有中文简介", hasExisting: true, want: "已有中文简介"},
		{name: "existing work fills empty overview", existingOverview: " ", hasExisting: true, want: "AniList original overview"},
		{name: "preferred replaces existing overview", existingOverview: "旧简介", hasExisting: true, preferred: "新中文简介", want: "新中文简介"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := mergeImportedOverview(anime, testCase.existingOverview, testCase.hasExisting, testCase.preferred)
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
