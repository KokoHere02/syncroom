package catalog

import "testing"

func TestToSimplifiedChinese(t *testing.T) {
	cases := map[string]string{
		"星際牛仔":  "星际牛仔",
		"進擊的巨人": "进击的巨人",
		"新世紀福音戰士 劇場版 死與新生": "新世纪福音战士 剧场版 死与新生",
		"槍神Trigun": "枪神Trigun",
		"进击的巨人":    "进击的巨人",
		"Trigun":   "Trigun",
		"":         "",
	}
	for input, want := range cases {
		if got := toSimplifiedChinese(input); got != want {
			t.Fatalf("toSimplifiedChinese(%q) = %q, want %q", input, got, want)
		}
	}
}
