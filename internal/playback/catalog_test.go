package playback

import (
	"strconv"
	"testing"
)

func TestCMSCatalogItemKeyRoundTrip(t *testing.T) {
	sourceID := newID()
	key := cmsCatalogItemKey(sourceID, "9200", 12)
	parsedSource, parsedVod, parsedEpisode, err := parseCMSCatalogItemKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if parsedSource != sourceID || parsedVod != "9200" || parsedEpisode != 12 {
		t.Fatalf("parsed = %s %s %d", parsedSource, parsedVod, parsedEpisode)
	}
}

func TestParseCMSCatalogItemKeyRejectsInvalidKeys(t *testing.T) {
	validSource := newID()
	cases := []string{
		"",
		validSource,
		validSource + ":9200",
		validSource + ":9200:0:extra",
		"not-a-uuid:9200:0",
		validSource + ":bad vod:0",
		validSource + "::0",
		validSource + ":9200:-1",
		validSource + ":9200:not-number",
		validSource + ":9200:" + strconv.Itoa(maxDynamicEpisodeIndex+1),
	}
	for _, key := range cases {
		if _, _, _, err := parseCMSCatalogItemKey(key); err == nil {
			t.Fatalf("key %q unexpectedly accepted", key)
		}
	}
}
