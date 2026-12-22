package learningaudit

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReport(t *testing.T) {
	outDir := t.TempDir()
	report := Report{
		GeneratedAt: "2026-12-21T00:00:00Z",
		SubjectSpecs: []SubjectSpec{
			{Code: SubjectAdvancedMath, Label: "高等数学"},
		},
		Sources: []SourceSummary{
			{Provider: "mit_learn", Evaluated: 1, Shortlisted: 1},
		},
		Subjects: []SubjectSummary{
			{Code: SubjectAdvancedMath, Label: "高等数学", Evaluated: 1, Shortlisted: 1},
		},
		Candidates: []Candidate{
			finalizeCandidate(Candidate{
				Provider:     "mit_learn",
				ExternalID:   "4384",
				Subject:      SubjectAdvancedMath,
				Title:        "Single Variable Calculus",
				Description:  "Complete course",
				URL:          "https://ocw.mit.edu/courses/18-01sc",
				ImageURL:     "https://ocw.mit.edu/cover.jpg",
				ResourceType: "course",
				FreeStatus:   "yes",
				LicenseCode:  "CC",
				VideoStatus:  "available",
				VideoAccess:  "embed",
			}),
		},
	}
	if err := WriteReport(outDir, report); err != nil {
		t.Fatalf("WriteReport() error = %v", err)
	}
	for _, name := range []string{JSONFilename, ReviewCSVFilename, MarkdownFilename} {
		if _, err := os.Stat(filepath.Join(outDir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	csvData, err := os.ReadFile(filepath.Join(outDir, ReviewCSVFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(csvData, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("review CSV must have UTF-8 BOM")
	}
	text := string(csvData)
	if !strings.Contains(text, "review_decision") || !strings.Contains(text, "reviewer_note") ||
		!strings.Contains(text, "Single Variable Calculus") {
		t.Fatalf("CSV missing review fields or candidate: %s", text)
	}
	records, err := csv.NewReader(bytes.NewReader(csvData[3:])).ReadAll()
	if err != nil {
		t.Fatalf("invalid review CSV: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("CSV rows = %d, want 2", len(records))
	}
	for index, record := range records {
		if len(record) != len(reviewCSVHeader) {
			t.Fatalf("CSV row %d columns = %d, want %d", index, len(record), len(reviewCSVHeader))
		}
	}
	jsonData, err := os.ReadFile(filepath.Join(outDir, JSONFilename))
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(jsonData, &decoded); err != nil {
		t.Fatalf("invalid report JSON: %v", err)
	}
	if len(decoded.Candidates) != 1 {
		t.Fatalf("decoded candidates = %d", len(decoded.Candidates))
	}
	markdown, err := os.ReadFile(filepath.Join(outDir, MarkdownFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(markdown), "Single Variable Calculus") || !strings.Contains(string(markdown), "机器初筛通过") {
		t.Fatalf("unexpected markdown report: %s", markdown)
	}
}
