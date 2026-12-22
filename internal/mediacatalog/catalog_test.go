package mediacatalog

import (
	"errors"
	"strings"
	"testing"
)

func TestSelectionNormalizationAndValidation(t *testing.T) {
	selection := Selection{
		Provider:     " CMS ",
		CollectionID: "  work-id  ",
		ItemKey:      " source:vod:0 ",
		LineKey:      " 主线 ",
	}
	normalized := selection.Normalized()
	if normalized.Provider != ProviderCMS || normalized.CollectionID != "work-id" ||
		normalized.ItemKey != "source:vod:0" || normalized.LineKey != "主线" {
		t.Fatalf("normalized selection = %+v", normalized)
	}
	if err := normalized.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSelectionRejectsInvalidInput(t *testing.T) {
	valid := Selection{
		Provider:     ProviderLearning,
		CollectionID: "learning-1",
		ItemKey:      "video:0",
		LineKey:      "default",
	}
	cases := []Selection{
		{Provider: "other", CollectionID: valid.CollectionID, ItemKey: valid.ItemKey, LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: "", ItemKey: valid.ItemKey, LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: valid.CollectionID, ItemKey: "", LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: valid.CollectionID, ItemKey: valid.ItemKey, LineKey: ""},
		{Provider: valid.Provider, CollectionID: strings.Repeat("a", 65), ItemKey: valid.ItemKey, LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: "bad\nid", ItemKey: valid.ItemKey, LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: valid.CollectionID, ItemKey: strings.Repeat("a", 192), LineKey: valid.LineKey},
		{Provider: valid.Provider, CollectionID: valid.CollectionID, ItemKey: valid.ItemKey, LineKey: "bad\x00line"},
	}
	for index, selection := range cases {
		if err := selection.Validate(); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("case %d: err = %v", index, err)
		}
	}
}

func TestMetadataSelection(t *testing.T) {
	metadata := Metadata{
		Provider:        ProviderCMS,
		CollectionID:    "work-1",
		CollectionTitle: "咒术回战",
		ItemKey:         "source:9200:1",
		ItemTitle:       "第02集",
		LineKey:         "主线",
		LineTitle:       "主线",
	}
	selection := metadata.Selection()
	if selection.Provider != ProviderCMS || selection.CollectionID != "work-1" ||
		selection.ItemKey != "source:9200:1" || selection.LineKey != "主线" {
		t.Fatalf("selection = %+v", selection)
	}
}
