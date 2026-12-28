package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"syncroom/internal/operations"
)

func TestDecodeOpLimitAllowsBilibiliImportBatch(t *testing.T) {
	description := strings.Repeat("课程简介", 300)
	item := `{"bvid":"BV1xx411c7mD","page":1,"title":"课程","episode_title":"第一讲",` +
		`"author":"老师","duration_ms":1000,"description":"` + description + `",` +
		`"cover_url":"https://i0.hdslb.com/a.jpg"}`
	items := make([]string, 37)
	for index := range items {
		items[index] = item
	}
	body := `{"tags":[],"items":[` + strings.Join(items, ",") + `]}`
	if len(body) <= 65536 {
		t.Fatalf("test payload too small: %d bytes", len(body))
	}

	request := httptest.NewRequest("POST", "/", strings.NewReader(body))
	if err := decodeOp(request, &operations.BilibiliImportInput{}); err == nil {
		t.Fatal("default 64KB body limit should reject large import payload")
	}
	var input operations.BilibiliImportInput
	request = httptest.NewRequest("POST", "/", strings.NewReader(body))
	if err := decodeOpLimit(request, &input, 1<<20); err != nil {
		t.Fatalf("import body limit rejected batch: %v", err)
	}
	if len(input.Items) != 37 || input.Items[0].EpisodeTitle != "第一讲" {
		t.Fatalf("decoded import = %d items", len(input.Items))
	}
}
