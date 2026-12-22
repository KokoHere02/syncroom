package learningaudit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMITProviderCollectsCoursesAndVideoEvidence(t *testing.T) {
	var listRequests atomic.Int32
	var contentRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/api/v1/learning_resources/":
			listRequests.Add(1)
			if request.URL.Query().Get("offered_by") != "ocw" ||
				request.URL.Query().Get("free") != "true" ||
				request.URL.Query().Get("resource_type") != "course" ||
				request.URL.Query().Get("department") != "18" {
				t.Errorf("unexpected list query: %s", request.URL.RawQuery)
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"count": 5,
				"results": []map[string]any{
					mitTestCourse(101, "Single Variable Calculus", "18.01SC", true, true, []string{"Lecture Videos"}, "https://ocw.mit.edu/calculus.jpg"),
					mitTestCourse(102, "Introduction to Topology", "18.901", true, true, []string{"Lecture Notes"}, "https://ocw.mit.edu/topology.jpg"),
					mitTestCourse(103, "Linear Algebra", "18.06SC", false, false, []string{"Lecture Videos"}, "https://ocw.mit.edu/linear.jpg"),
					mitTestCourse(104, "Calculus Review", "18.199", true, true, []string{"Lecture Notes"}, "https://ocw.mit.edu/review.jpg"),
					mitTestCourse(105, "Differential Equations", "18.03SC", true, true, []string{"Lecture Videos"}, ""),
				},
			})
		case strings.HasSuffix(request.URL.Path, "/contentfiles/"):
			contentRequests.Add(1)
			id := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/api/v1/learning_resources/"), "/contentfiles/")
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"count": 2,
				"results": []map[string]any{
					{"id": 1, "title": "Syllabus", "content_type": "pdf", "url": "https://ocw.mit.edu/syllabus"},
					{
						"id": 2, "title": "Lecture " + id, "content_type": "video",
						"url": "https://ocw.mit.edu/lecture-" + id, "youtube_id": "abc123",
					},
				},
			})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	provider := NewMITProvider(server.URL, server.Client())
	provider.resolveMP4 = func(_ context.Context, pageURL string) (string, error) {
		if pageURL == "https://ocw.mit.edu/lecture-101" {
			return "https://ocw.mit.edu/courses/18.01SC/lecture-101_360p_16_9.mp4", nil
		}
		return "", nil
	}
	batch := provider.Collect(context.Background(), []SubjectSpec{{Code: SubjectAdvancedMath, Label: "高等数学"}}, 20)
	if batch.Error != "" {
		t.Fatalf("Collect() error = %q", batch.Error)
	}
	if len(batch.Candidates) != 4 {
		t.Fatalf("len(candidates) = %d, want 4", len(batch.Candidates))
	}
	if listRequests.Load() != 1 || contentRequests.Load() != 2 {
		t.Fatalf("requests list=%d content=%d, want 1 and 2", listRequests.Load(), contentRequests.Load())
	}

	byID := make(map[string]Candidate)
	for _, candidate := range batch.Candidates {
		byID[candidate.ExternalID] = candidate
	}
	if _, exists := byID["102"]; exists {
		t.Fatal("generic topology course should not be included in advanced math")
	}
	if got := byID["101"]; got.Decision != DecisionShortlist || got.VideoStatus != "available" ||
		got.VideoSampleCount != 1 || got.VideoAccess != "direct" ||
		got.VideoSampleURL != "https://ocw.mit.edu/courses/18.01SC/lecture-101_360p_16_9.mp4" ||
		got.VideoEmbedURL != "https://www.youtube.com/watch?v=abc123" {
		t.Fatalf("calculus candidate = %+v", got)
	}
	if got := byID["103"]; got.Decision != DecisionRejected ||
		!slices.Contains(got.Issues, "not_free") || !slices.Contains(got.Issues, "not_cc_license") {
		t.Fatalf("paid candidate = %+v", got)
	}
	if got := byID["104"]; got.Decision != DecisionRejected || !slices.Contains(got.Issues, "no_video") {
		t.Fatalf("no-video candidate = %+v", got)
	}
	if got := byID["105"]; got.Decision != DecisionNeedsReview || !slices.Contains(got.Issues, "missing_cover") {
		t.Fatalf("missing-cover candidate = %+v", got)
	}
	if got := byID["105"]; got.VideoAccess != "embed" || got.VideoSampleURL != "https://ocw.mit.edu/lecture-105" {
		t.Fatalf("unresolved-video candidate = %+v", got)
	}
}

func TestMITProviderDoesNotTreatChineseForeignLanguageAsChineseArts(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		http.Error(writer, "unexpected request", http.StatusInternalServerError)
	}))
	defer server.Close()

	provider := NewMITProvider(server.URL, server.Client())
	batch := provider.Collect(context.Background(), []SubjectSpec{{Code: SubjectChinese, Label: "语文"}}, 20)
	if batch.Error != "" || len(batch.Candidates) != 0 || requests != 0 {
		t.Fatalf("Collect() error=%q candidates=%d requests=%d", batch.Error, len(batch.Candidates), requests)
	}
	if len(batch.Notes) == 0 {
		t.Fatal("expected a coverage note for Chinese")
	}
}

func mitTestCourse(id int, title, number string, free, licenseCC bool, features []string, imageURL string) map[string]any {
	var image any
	if imageURL != "" {
		image = map[string]any{"url": imageURL}
	}
	return map[string]any{
		"id":             id,
		"title":          title,
		"description":    "<p>Complete online course with readings and exercises.</p>",
		"url":            "https://ocw.mit.edu/courses/" + number,
		"resource_type":  "course",
		"free":           free,
		"license_cc":     licenseCC,
		"course_feature": features,
		"topics":         []map[string]any{{"name": "Mathematics"}},
		"offered_by":     map[string]any{"code": "ocw", "name": "MIT OpenCourseWare"},
		"course": map[string]any{
			"course_numbers": []map[string]any{{"value": number}},
		},
		"image": image,
	}
}
