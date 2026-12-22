package httpapi

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLearningRoomName(t *testing.T) {
	if got := learningRoomName("  人工智能导论  "); got != "人工智能导论 · 共学" {
		t.Fatalf("room name = %q", got)
	}
	long := learningRoomName(strings.Repeat("课", 120))
	if utf8.RuneCountInString(long) != 100 || !strings.HasSuffix(long, " · 共学") {
		t.Fatalf("long room name = %q (%d runes)", long, utf8.RuneCountInString(long))
	}
	if got := learningRoomName(" "); got != "学习课程 · 共学" {
		t.Fatalf("empty room name = %q", got)
	}
}
