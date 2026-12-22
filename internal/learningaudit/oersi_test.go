package learningaudit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestOERSIProviderParsesCourseVideoLicenseAndCover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/_search" {
			t.Errorf("unexpected request %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("User-Agent") != "TestAudit/1.0" {
			t.Errorf("User-Agent = %q", request.Header.Get("User-Agent"))
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !strings.Contains(strings.ToLower(request.Header.Get("Content-Type")), "application/json") {
			t.Errorf("Content-Type = %q", request.Header.Get("Content-Type"))
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"hits": map[string]any{
				"hits": []map[string]any{
					oersiHitFixture("math-1", "Calculus I", "Course", []string{"Calculus"}, "https://creativecommons.org/licenses/by-sa/4.0/", "https://cdn.example.org/calculus.jpg", "https://cdn.example.org/calculus.mp4"),
					oersiHitFixture("math-2", "Calculus Notes", "Text", []string{"Calculus"}, "https://creativecommons.org/licenses/by/4.0/", "https://cdn.example.org/notes.jpg", ""),
					oersiHitFixture("math-3", "Linear Algebra", "Course", []string{"Linear algebra"}, "https://creativecommons.org/licenses/by/4.0/", "", "https://cdn.example.org/linear.mp4"),
					oersiHitFixture("math-4", "Differential Equations", "Course", []string{"Differential equations"}, "https://creativecommons.org/licenses/by-nd/4.0/", "https://cdn.example.org/ode.jpg", "https://cdn.example.org/ode.mp4"),
					oersiHitFixture("math-5", "Introduction to Topology", "Course", []string{"Mathematics"}, "https://creativecommons.org/licenses/by/4.0/", "https://cdn.example.org/topology.jpg", "https://cdn.example.org/topology.mp4"),
				},
			},
		})
	}))
	defer server.Close()

	provider := NewOERSIProvider(server.URL, "TestAudit/1.0", server.Client())
	batch := provider.Collect(context.Background(), []SubjectSpec{{Code: SubjectAdvancedMath, Label: "高等数学"}}, 20)
	if batch.Error != "" {
		t.Fatalf("Collect() error = %q", batch.Error)
	}
	if len(batch.Candidates) != 4 {
		t.Fatalf("len(candidates) = %d, want 4", len(batch.Candidates))
	}
	byID := make(map[string]Candidate)
	for _, candidate := range batch.Candidates {
		byID[candidate.ExternalID] = candidate
	}
	if got := byID["math-1"]; got.Decision != DecisionShortlist || got.VideoAccess != "direct" ||
		got.LicenseCode != "CC-BY-SA" || got.Organization != "Open Math" {
		t.Fatalf("calculus candidate = %+v", got)
	}
	if got := byID["math-2"]; got.Decision != DecisionRejected || !slices.Contains(got.Issues, "not_course") {
		t.Fatalf("text candidate = %+v", got)
	}
	if got := byID["math-3"]; got.Decision != DecisionNeedsReview || !slices.Contains(got.Issues, "missing_cover") {
		t.Fatalf("missing-cover candidate = %+v", got)
	}
	if got := byID["math-4"]; got.Decision != DecisionRejected || !slices.Contains(got.Issues, "license_restricted") {
		t.Fatalf("no-derivatives candidate = %+v", got)
	}
	if _, exists := byID["math-5"]; exists {
		t.Fatal("generic topology course should not be included in advanced math")
	}
}

func TestOERSIVideoPrefersDirectMP4(t *testing.T) {
	source := map[string]any{
		"encoding": []any{
			map[string]any{
				"type":           "MediaObject",
				"encodingFormat": "video/webm",
				"contentUrl":     "https://cdn.example.org/lesson.webm",
			},
			map[string]any{
				"type":           "MediaObject",
				"encodingFormat": "video/mp4",
				"contentUrl":     "https://cdn.example.org/lesson.mp4",
			},
		},
	}
	got := oersiVideo(source, nil)
	if got.status != "available" || got.access != "direct" || got.sampleURL != "https://cdn.example.org/lesson.mp4" {
		t.Fatalf("oersiVideo() = %+v", got)
	}
}

func TestOERSIChineseExcludesForeignLanguageCourses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"hits": map[string]any{
				"hits": []map[string]any{
					oersiHitFixture("zh-1", "Learn Chinese for Beginners", "Course", []string{"Chinese"}, "https://creativecommons.org/licenses/by/4.0/", "https://cdn.example.org/a.jpg", "https://cdn.example.org/a.mp4"),
					oersiHitFixture("zh-2", "大学语文", "课程", []string{"语文"}, "https://creativecommons.org/licenses/by-nc-sa/4.0/", "https://cdn.example.org/b.jpg", "https://cdn.example.org/b.mp4"),
				},
			},
		})
	}))
	defer server.Close()

	provider := NewOERSIProvider(server.URL, "TestAudit/1.0", server.Client())
	batch := provider.Collect(context.Background(), []SubjectSpec{{Code: SubjectChinese, Label: "语文"}}, 20)
	if batch.Error != "" || len(batch.Candidates) != 1 {
		t.Fatalf("Collect() error=%q candidates=%d", batch.Error, len(batch.Candidates))
	}
	candidate := batch.Candidates[0]
	if candidate.ExternalID != "zh-2" || candidate.Decision != DecisionShortlist {
		t.Fatalf("chinese candidate = %+v", candidate)
	}
	if !slices.Contains(candidate.ReviewNotes, "NC 许可仅限非商业使用，商业化前必须移出可导入队列") {
		t.Fatalf("missing noncommercial review note: %v", candidate.ReviewNotes)
	}
}

func TestOERSIProviderParsesOfficialIndexShapeAndFiltersTypes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits := []map[string]any{
			{
				"_id": "official-course",
				"_source": map[string]any{
					"id":                  "https://provider.org/course/1",
					"type":                []string{"LearningResource", "Course"},
					"name":                "Calculus I",
					"description":         "A complete online course with video lectures.",
					"license":             map[string]any{"id": "https://creativecommons.org/licenses/by-sa/4.0/"},
					"inLanguage":          []string{"en"},
					"isAccessibleForFree": true,
					"image":               "https://cdn.example.org/calculus.jpg",
					"keywords":            []string{"Calculus"},
					"mainEntityOfPage": []map[string]any{{
						"id":   "https://provider.org/courses/calculus-1",
						"type": "WebContent",
						"provider": map[string]any{
							"id":   "https://provider.org/",
							"type": "Service",
							"name": "Open Math University",
						},
					}},
					"encoding": []map[string]any{{
						"type":     "MediaObject",
						"embedUrl": "https://player.example.org/embed/1",
					}},
				},
			},
			{
				"_id": "lecture-notes",
				"_source": map[string]any{
					"id":                  "https://provider.org/notes/2",
					"type":                []string{"LearningResource"},
					"name":                "Calculus Lecture Notes",
					"description":         "Lecture notes for a calculus course.",
					"license":             map[string]any{"id": "https://creativecommons.org/licenses/by/4.0/"},
					"isAccessibleForFree": true,
					"image":               "https://cdn.example.org/notes.jpg",
					"learningResourceType": []map[string]any{{
						"id":        "https://w3id.org/kim/hcrt/script",
						"prefLabel": map[string]any{"en": "Lecture Notes"},
					}},
				},
			},
			{
				"_id": "schema-text",
				"_source": map[string]any{
					"id":                  "https://provider.org/text/3",
					"type":                []string{"LearningResource", "Text"},
					"name":                "Linear Algebra",
					"description":         "A text about linear algebra.",
					"license":             map[string]any{"id": "https://creativecommons.org/licenses/by/4.0/"},
					"isAccessibleForFree": true,
					"image":               "https://cdn.example.org/linear.jpg",
				},
			},
			{
				"_id": "video-course",
				"_source": map[string]any{
					"id":                  "https://provider.org/course/4",
					"type":                []string{"LearningResource"},
					"name":                "Video Course: Linear Algebra",
					"description":         "A complete online course with recorded lectures.",
					"license":             map[string]any{"id": "https://creativecommons.org/licenses/by/4.0/"},
					"isAccessibleForFree": true,
					"image":               "https://cdn.example.org/linear-course.jpg",
					"learningResourceType": []map[string]any{{
						"id":        "https://example.org/vocab/video-course",
						"prefLabel": map[string]any{"en": "Video course"},
					}},
					"encoding": []map[string]any{{
						"type":           "MediaObject",
						"encodingFormat": "video/mp4",
						"contentUrl":     "https://cdn.example.org/linear.mp4",
					}},
				},
			},
			{
				"_id": "generic-type",
				"_source": map[string]any{
					"id":                  "https://provider.org/course/5",
					"type":                []string{"LearningResource"},
					"name":                "Differential Equations",
					"description":         "A complete course with video lectures.",
					"license":             map[string]any{"id": "https://creativecommons.org/licenses/by/4.0/"},
					"isAccessibleForFree": true,
					"image":               "https://cdn.example.org/ode.jpg",
					"encoding": []map[string]any{{
						"type":           "MediaObject",
						"encodingFormat": "video/mp4",
						"contentUrl":     "https://cdn.example.org/ode.mp4",
					}},
				},
			},
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"hits": map[string]any{"hits": hits},
		})
	}))
	defer server.Close()

	provider := NewOERSIProvider(server.URL, "TestAudit/1.0", server.Client())
	batch := provider.Collect(context.Background(), []SubjectSpec{{Code: SubjectAdvancedMath, Label: "高等数学"}}, 20)
	if batch.Error != "" {
		t.Fatalf("Collect() error = %q", batch.Error)
	}
	if len(batch.Candidates) != 5 {
		t.Fatalf("len(candidates) = %d, want 5", len(batch.Candidates))
	}
	byID := make(map[string]Candidate)
	for _, candidate := range batch.Candidates {
		byID[candidate.ExternalID] = candidate
	}
	if got := byID["official-course"]; got.Decision != DecisionShortlist ||
		got.Organization != "Open Math University" ||
		got.VideoAccess != "embed" ||
		got.VideoEmbedURL != "https://player.example.org/embed/1" ||
		got.LicenseCode != "CC-BY-SA" ||
		got.URL != "https://provider.org/courses/calculus-1" {
		t.Fatalf("official-shaped course = %+v", got)
	}
	if got := byID["lecture-notes"]; got.Decision != DecisionRejected || !slices.Contains(got.Issues, "not_course") {
		t.Fatalf("lecture-notes candidate = %+v", got)
	}
	if got := byID["schema-text"]; got.Decision != DecisionRejected || !slices.Contains(got.Issues, "not_course") {
		t.Fatalf("schema-text candidate = %+v", got)
	}
	if got := byID["video-course"]; got.Decision != DecisionShortlist {
		t.Fatalf("video-course candidate = %+v", got)
	}
	if got := byID["generic-type"]; got.Decision != DecisionNeedsReview || !slices.Contains(got.Issues, "resource_type_unverified") {
		t.Fatalf("generic-type candidate = %+v", got)
	}
}

func oersiHitFixture(id, name, resourceType string, subjects []string, license, imageURL, videoURL string) map[string]any {
	about := make([]map[string]any, 0, len(subjects))
	for _, subject := range subjects {
		about = append(about, map[string]any{"prefLabel": subject})
	}
	source := map[string]any{
		"name":                   name,
		"description":            "A complete online course with structured lessons.",
		"mainEntityOfPage":       "https://example.org/resources/" + id,
		"learningResourceType":   []string{resourceType},
		"about":                  about,
		"license":                license,
		"isAccessibleForFree":    true,
		"sourceOrganization":     map[string]any{"name": "Open Math"},
		"inLanguage":             "en",
		"educationalSubject":     []map[string]any{{"prefLabel": "Mathematics"}},
		"learningResourceTypeId": "test",
	}
	if imageURL != "" {
		source["image"] = map[string]any{"url": imageURL}
	}
	if videoURL != "" {
		source["encoding"] = []map[string]any{{
			"encodingFormat": "video/mp4",
			"contentUrl":     videoURL,
		}}
	}
	return map[string]any{"_id": id, "_source": source}
}
