package catalog

import (
	"errors"
	"strings"
	"testing"
)

func TestDefaultHomepageConfigHasCanonicalSections(t *testing.T) {
	config := DefaultHomepageConfig()
	if len(config.Heroes) != 0 || len(config.Sections) != 3 {
		t.Fatalf("unexpected default config: %#v", config)
	}
	want := []string{"popular_anime", "popular_tv", "popular_movie"}
	for index, key := range want {
		if config.Sections[index].Key != key || config.Sections[index].Title == "" ||
			config.Sections[index].Items == nil || len(config.Sections[index].Items) != 0 {
			t.Fatalf("unexpected section %d: %#v", index, config.Sections[index])
		}
	}
}

func TestNormalizeHomepageConfigPreservesOrderAndDeduplicates(t *testing.T) {
	config, err := NormalizeHomepageConfig(HomepageConfig{
		Heroes: []string{" hero-2 ", "hero-1", "hero-2"},
		Sections: []HomepageConfigSection{
			{Key: "popular_movie", Title: " 电影推荐 ", Subtitle: " 本周精选 ", Items: []string{"movie-2", "movie-1", "movie-2"}},
			{Key: "popular_anime", Title: "动漫推荐", Subtitle: "", Items: []string{"anime-1"}},
			{Key: "popular_tv", Title: "剧集推荐", Subtitle: "", Items: []string{}},
		},
	})
	if err != nil {
		t.Fatalf("normalize config: %v", err)
	}
	if strings.Join(config.Heroes, ",") != "hero-2,hero-1" {
		t.Fatalf("heroes = %#v", config.Heroes)
	}
	if config.Sections[0].Key != "popular_anime" || config.Sections[1].Key != "popular_tv" ||
		config.Sections[2].Key != "popular_movie" {
		t.Fatalf("sections not in canonical order: %#v", config.Sections)
	}
	movie := config.Sections[2]
	if movie.Title != "电影推荐" || movie.Subtitle != "本周精选" ||
		strings.Join(movie.Items, ",") != "movie-2,movie-1" {
		t.Fatalf("movie section = %#v", movie)
	}
}

func TestNormalizeHomepageConfigRejectsInvalidLayouts(t *testing.T) {
	valid := DefaultHomepageConfig()
	cases := []HomepageConfig{
		{Heroes: []string{"1", "2", "3", "4", "5"}, Sections: valid.Sections},
		{Sections: []HomepageConfigSection{{Key: "unknown", Title: "未知", Subtitle: ""}}},
		{Sections: []HomepageConfigSection{{Key: "popular_anime", Title: "", Subtitle: ""}}},
	}
	tooManyItems := DefaultHomepageConfig()
	tooManyItems.Sections[0].Items = make([]string, HomepageSectionLimit+1)
	for index := range tooManyItems.Sections[0].Items {
		tooManyItems.Sections[0].Items[index] = strings.Repeat("a", index+1)
	}
	cases = append(cases, tooManyItems)

	for index, input := range cases {
		if _, err := NormalizeHomepageConfig(input); !errors.Is(err, ErrInput) {
			t.Fatalf("case %d: got error %v, want ErrInput", index, err)
		}
	}
}

func TestParseHomepageConfigRejectsUnknownSection(t *testing.T) {
	if _, err := parseHomepageConfig([]byte(`{"heroes":[],"sections":[{"key":"unknown","title":"未知","subtitle":"","items":[]}]}`)); !errors.Is(err, ErrInput) {
		t.Fatalf("got error %v, want ErrInput", err)
	}
}
