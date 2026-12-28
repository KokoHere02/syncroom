package bilibili

import "testing"

func TestEpisodePageMarkerAndSuffix(t *testing.T) {
	if got := PageMarker(32); got != " · P32" {
		t.Fatalf("page marker = %q", got)
	}
	cases := map[string]string{
		"《高等数学(上)》精讲课程 | 框框老师 | 完结！ · P32": "《高等数学(上)》精讲课程 | 框框老师 | 完结！",
		" 线性代数 · P2  ": "线性代数",
		"不含分集标记的标题":    "不含分集标记的标题",
		" · P3":        "· P3",
	}
	for title, want := range cases {
		if got := StripPageSuffix(title); got != want {
			t.Fatalf("StripPageSuffix(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestParsePageItemKey(t *testing.T) {
	page, ok := ParsePageItemKey(" p:12 ")
	if !ok || page != 12 {
		t.Fatalf("parsed page = %d, %v", page, ok)
	}
	for _, raw := range []string{"", "p:", "p:0", "p:-1", "p:10001", "p:abc", "12", "video:0"} {
		if _, ok = ParsePageItemKey(raw); ok {
			t.Fatalf("item key %q accepted", raw)
		}
	}
}

func TestIsBVID(t *testing.T) {
	for _, raw := range []string{"BV1xx411c7mD", "BV11XhF6REBv"} {
		if !IsBVID(raw) {
			t.Fatalf("BVID %q rejected", raw)
		}
	}
	for _, raw := range []string{"", "BV1xx411c7m", "BV1xx411c7mDx", "bv1xx411c7mD", "https://www.bilibili.com/video/BV1xx411c7mD", "BV1xx411c7m_"} {
		if IsBVID(raw) {
			t.Fatalf("invalid BVID %q accepted", raw)
		}
	}
}
