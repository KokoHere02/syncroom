package learningaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	maxTitleRunes       = 200
	maxDescriptionRunes = 1200
)

var hardIssues = map[string]struct{}{
	"missing_title":       {},
	"missing_url":         {},
	"subject_mismatch":    {},
	"unsupported_subject": {},
	"not_course":          {},
	"not_free":            {},
	"not_cc_license":      {},
	"license_restricted":  {},
	"no_video":            {},
}

func addIssue(candidate *Candidate, issue string) {
	issue = strings.TrimSpace(issue)
	if issue == "" {
		return
	}
	for _, existing := range candidate.Issues {
		if existing == issue {
			return
		}
	}
	candidate.Issues = append(candidate.Issues, issue)
}

func addEvidence(candidate *Candidate, evidence string) {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return
	}
	for _, existing := range candidate.Evidence {
		if existing == evidence {
			return
		}
	}
	candidate.Evidence = append(candidate.Evidence, evidence)
}

func addReviewNote(candidate *Candidate, note string) {
	note = strings.TrimSpace(note)
	if note == "" {
		return
	}
	for _, existing := range candidate.ReviewNotes {
		if existing == note {
			return
		}
	}
	candidate.ReviewNotes = append(candidate.ReviewNotes, note)
}

func finalizeCandidate(candidate Candidate) Candidate {
	candidate.Title = limitRunes(cleanText(candidate.Title), maxTitleRunes)
	candidate.Description = limitRunes(cleanText(candidate.Description), maxDescriptionRunes)
	candidate.URL = strings.TrimSpace(candidate.URL)
	candidate.ImageURL = strings.TrimSpace(candidate.ImageURL)
	candidate.Organization = limitRunes(cleanText(candidate.Organization), 200)
	candidate.ResourceType = limitRunes(cleanText(candidate.ResourceType), 120)
	candidate.Topics = uniqueText(candidate.Topics)
	candidate.Evidence = uniqueText(candidate.Evidence)
	candidate.Issues = uniqueText(candidate.Issues)
	candidate.ReviewNotes = uniqueText(candidate.ReviewNotes)

	if candidate.Title == "" {
		addIssue(&candidate, "missing_title")
	}
	if candidate.URL == "" {
		addIssue(&candidate, "missing_url")
	}
	if candidate.BundleHash == "" {
		candidate.BundleHash = bundleHash(
			candidate.Provider,
			candidate.ExternalID,
			candidate.Title,
			candidate.Description,
			candidate.URL,
			candidate.ImageURL,
			candidate.ResourceType,
			candidate.LicenseCode,
		)
	}

	switch {
	case hasHardIssue(candidate):
		candidate.Decision = DecisionRejected
	case len(candidate.Issues) > 0:
		candidate.Decision = DecisionNeedsReview
	default:
		candidate.Decision = DecisionShortlist
	}
	return candidate
}

func hasHardIssue(candidate Candidate) bool {
	for _, issue := range candidate.Issues {
		if _, ok := hardIssues[issue]; ok {
			return true
		}
	}
	return false
}

func bundleHash(parts ...string) string {
	encoded, _ := json.Marshal(parts)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func limitRunes(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	runes := []rune(value)
	return string(runes[:max])
}

func uniqueText(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	result := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		result = append(result, item)
	}
	return result
}

func decisionRank(decision Decision) int {
	switch decision {
	case DecisionShortlist:
		return 0
	case DecisionNeedsReview:
		return 1
	default:
		return 2
	}
}
