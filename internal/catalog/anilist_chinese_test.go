package catalog

import (
	"strings"
	"testing"
)

func TestNormalizeAniListTitlePatchConvertsAndDeduplicatesSynonyms(t *testing.T) {
	patch, ok := normalizeAniListTitlePatch(anilistTitlePatch{
		ID: 1, Title: " 星際牛仔 ", Synonyms: []string{"槍神Trigun", "枪神Trigun", ""},
	})
	if !ok {
		t.Fatal("expected valid patch")
	}
	if patch.Title != "星际牛仔" {
		t.Fatalf("title = %q", patch.Title)
	}
	if len(patch.Synonyms) != 1 || patch.Synonyms[0] != "枪神Trigun" {
		t.Fatalf("synonyms = %#v", patch.Synonyms)
	}
}

func TestLocalizeAniListWorkLabelsMigratesTraditionalPatchNames(t *testing.T) {
	rawPatch := anilistTitlePatch{ID: 1, Title: "星際牛仔", Synonyms: []string{"星際牛郎"}}
	normalizedPatch, ok := normalizeAniListTitlePatch(rawPatch)
	if !ok {
		t.Fatal("expected normalized patch")
	}
	lookupNames, err := encodeLookupNames(
		"星際牛仔", "カウボーイビバップ",
		"星際牛郎", "Cowboy Bebop", "カウボーイビバップ",
	)
	if err != nil {
		t.Fatalf("encode lookup names: %v", err)
	}
	title, encoded, err := localizeAniListWorkLabels(
		"星際牛仔", "カウボーイビバップ", lookupNames,
		rawPatch, true, normalizedPatch, true,
	)
	if err != nil {
		t.Fatalf("localize work labels: %v", err)
	}
	if title != "星际牛仔" {
		t.Fatalf("title = %q", title)
	}
	joined := strings.Join(decodeLookupNames(encoded), "|")
	if !strings.Contains(joined, "星际牛仔") || !strings.Contains(joined, "星际牛郎") ||
		!strings.Contains(joined, "Cowboy Bebop") || !strings.Contains(joined, "カウボーイビバップ") {
		t.Fatalf("localized lookup names = %q", joined)
	}
	if strings.Contains(joined, "星際牛仔") || strings.Contains(joined, "星際牛郎") {
		t.Fatalf("localized lookup names kept traditional patch names: %q", joined)
	}
}
