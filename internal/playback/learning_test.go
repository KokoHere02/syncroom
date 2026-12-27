package playback

import (
	"context"
	"strings"
	"testing"
	"time"

	"syncroom/internal/bilibili"
)

func TestLearningPlaybackResourceID(t *testing.T) {
	const learningID = "41b8745a-9671-49ca-9d5e-4c7a6ce96b29"
	first := learningPlaybackResourceID(learningID)
	if !validUUID(first) || first[14] != '5' || first != learningPlaybackResourceID(learningID) {
		t.Fatalf("deterministic UUID = %q", first)
	}
	if first == learningPlaybackResourceID("32c92bc3-70f4-4e04-8f94-7a32079243b6") {
		t.Fatal("different learning resources share a playback resource ID")
	}
}

type fakeBilibiliResolver struct {
	media bilibili.ResolvedMedia
	calls int
}

func (f *fakeBilibiliResolver) Resolve(context.Context, bilibili.Reference) (bilibili.ResolvedMedia, error) {
	f.calls++
	return f.media, nil
}

func TestResolveBilibiliLocatorUsesStableReference(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	resolver := &fakeBilibiliResolver{media: bilibili.ResolvedMedia{
		BVID: "BV1xx411c7mD", Page: 2, Delivery: "hls",
		URL: "https://cdn.example.com/lecture.m3u8", ExpiresAtMS: now.Add(20 * time.Minute).UnixMilli(),
	}}
	service := &Service{bilibiliResolver: resolver, now: func() time.Time { return now }}
	resolved, err := service.resolveBilibiliLocator(context.Background(), "BV1xx411c7mD|p=2")
	if err != nil || resolved.URL != resolver.media.URL || resolved.Delivery != "hls" ||
		resolved.ExpiresAtMS != resolver.media.ExpiresAtMS || resolver.calls != 1 {
		t.Fatalf("resolved = %+v, calls=%d, err=%v", resolved, resolver.calls, err)
	}
	if _, err = service.resolveBilibiliLocator(context.Background(), "not-a-locator"); err == nil {
		t.Fatal("invalid locator accepted")
	}
	if !hostAllowed("bilibili", "cdn.example.com") || hostAllowed("bilibili", "") {
		t.Fatal("bilibili public-host policy is invalid")
	}
	if err := validateSourceInput("bilibili", "mp4", "external_id", "BV1xx411c7mD|p=1"); err != nil {
		t.Fatal(err)
	}
}

func TestLearningSourceProviderAndHostPolicy(t *testing.T) {
	cases := map[string]string{
		"https://ocw.mit.edu/courses/a/video.mp4":         "mit_ocw",
		"https://cdn.cs50.net/2024/lecture.mp4":           "cs50",
		"https://download.blender.org/demo/movie.mp4":     "blender",
		"https://archive.org/download/item/lecture.mp4":   "internet_archive",
		"https://media.university.example/course/101.mp4": "learning",
	}
	for raw, want := range cases {
		if got := learningSourceProvider(raw); got != want {
			t.Fatalf("learningSourceProvider(%q) = %q, want %q", raw, got, want)
		}
	}
	if !hostAllowed("learning", "media.university.example") || hostAllowed("learning", "") {
		t.Fatal("learning provider host policy is invalid")
	}
	if err := validateSourceInput("learning", "mp4", "url", "https://media.university.example/course.mp4"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(providerLabel("learning"), "学习") {
		t.Fatal(providerLabel("learning"))
	}
}
