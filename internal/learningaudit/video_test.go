package learningaudit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeMP4URL(t *testing.T) {
	tests := map[string]string{
		"https://cdn.example.org/lesson.mp4":            "https://cdn.example.org/lesson.mp4",
		"https://cdn.example.org/lesson.MP4?token=abc":  "https://cdn.example.org/lesson.MP4?token=abc",
		"http://archive.org/download/course/lesson.mp4": "https://archive.org/download/course/lesson.mp4",
		"http://cdn.example.org/lesson.mp4?token=abc":   "",
		"https://cdn.example.org/lesson.webm":           "",
		"https://user:pass@cdn.example.org/lesson.mp4":  "",
		"/courses/lesson.mp4":                           "",
	}
	for input, want := range tests {
		if got := NormalizeMP4URL(input); got != want {
			t.Fatalf("NormalizeMP4URL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestExtractMP4URLFromHTML(t *testing.T) {
	pageURL, err := url.Parse("https://ocw.mit.edu/courses/18-01/resources/lecture/")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`<html><body>
 <video src="https://www.youtube.com/embed/abc"></video>
 <a href="/courses/18-01/lecture_480p.mp4">Download</a>
 <div data-downloadlink = "http://archive.org/download/18-01/lecture_300k.mp4"></div>
 </body></html>`)
	if got := ExtractMP4URLFromHTML(pageURL, body); got != "https://archive.org/download/18-01/lecture_300k.mp4" {
		t.Fatalf("download link = %q", got)
	}
	relativeBody := []byte(`<a href="/courses/18-01/lecture_480p.mp4">Download</a>`)
	if got := ExtractMP4URLFromHTML(pageURL, relativeBody); got != "https://ocw.mit.edu/courses/18-01/lecture_480p.mp4" {
		t.Fatalf("relative download link = %q", got)
	}
	if got := ExtractMP4URLFromHTML(pageURL, []byte(`<a href="https://example.org/lesson.webm">video</a>`)); got != "" {
		t.Fatalf("non-mp4 link accepted: %q", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestResolveMITOCWMP4(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != "ocw.mit.edu" || request.URL.Path != "/courses/18-01/resources/lecture/" {
			t.Fatalf("unexpected OCW request: %s", request.URL.String())
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body: io.NopCloser(strings.NewReader(
				`<div data-downloadlink="/courses/18-01/lecture_360p_16_9.mp4"></div>`,
			)),
		}, nil
	})}
	got, err := ResolveMITOCWMP4(
		context.Background(),
		client,
		"https://ocw.mit.edu/courses/18-01/resources/lecture/",
	)
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://ocw.mit.edu/courses/18-01/lecture_360p_16_9.mp4" {
		t.Fatalf("ResolveMITOCWMP4() = %q", got)
	}
	got, err = ResolveMITOCWMP4(context.Background(), client, "https://example.org/lecture/")
	if err != nil || got != "" {
		t.Fatalf("non-OCW page = %q, %v", got, err)
	}
}

func TestResolveMITOCWMP4RetriesTransientError(t *testing.T) {
	attempts := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporary TLS failure")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body: io.NopCloser(strings.NewReader(
				`<div data-downloadlink="/courses/18-01/lecture_360p_16_9.mp4"></div>`,
			)),
		}, nil
	})}
	got, err := ResolveMITOCWMP4(
		context.Background(),
		client,
		"https://ocw.mit.edu/courses/18-01/resources/lecture/",
	)
	if err != nil || got != "https://ocw.mit.edu/courses/18-01/lecture_360p_16_9.mp4" || attempts != 2 {
		t.Fatalf("retry result = %q, %v, attempts = %d", got, err, attempts)
	}
}
