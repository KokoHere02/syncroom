package learningaudit

import (
	"html"
	"net/url"
	"sort"
	"strings"
	"unicode"
)

func cleanText(value string) string {
	value = stripHTML(value)
	value = html.UnescapeString(value)
	value = stripHTML(value)
	value = html.UnescapeString(value)
	return strings.Join(strings.Fields(value), " ")
}

func stripHTML(value string) string {
	var builder strings.Builder
	inTag := false
	runes := []rune(value)
	for index, r := range runes {
		switch {
		case r == '<' && !inTag && looksLikeTagStart(runes, index):
			inTag = true
			builder.WriteRune(' ')
		case r == '>' && inTag:
			inTag = false
			builder.WriteRune(' ')
		case !inTag:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func looksLikeTagStart(runes []rune, index int) bool {
	if index+1 >= len(runes) {
		return false
	}
	next := runes[index+1]
	return next == '/' || next == '!' || next == '?' || unicode.IsLetter(next)
}

func normalized(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func containsAny(text string, terms []string) []string {
	text = normalized(text)
	matches := make([]string, 0, 2)
	for _, term := range terms {
		if term = strings.TrimSpace(term); term != "" && strings.Contains(text, normalized(term)) {
			matches = append(matches, term)
		}
	}
	return matches
}

func validHTTPSURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != ""
}

func hostMatches(raw string, allowed ...string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return false
	}
	for _, suffix := range allowed {
		suffix = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(suffix), "*."))
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

type localizedCandidate struct {
	text     string
	language string
	order    int
}

func localizedText(value any) string {
	candidates := collectLocalized(value, 0)
	if len(candidates) == 0 {
		return ""
	}
	best := candidates[0]
	bestScore := languageScore(best.language)
	for _, candidate := range candidates[1:] {
		score := languageScore(candidate.language)
		if score < bestScore || (score == bestScore && candidate.order < best.order) {
			best, bestScore = candidate, score
		}
	}
	return cleanText(best.text)
}

func languageScore(language string) int {
	language = strings.ToLower(strings.TrimSpace(language))
	switch {
	case strings.HasPrefix(language, "zh"):
		return 0
	case strings.HasPrefix(language, "en"):
		return 1
	case strings.HasPrefix(language, "de"):
		return 2
	case language == "":
		return 3
	default:
		return 4
	}
}

func collectLocalized(value any, depth int) []localizedCandidate {
	if value == nil || depth > 8 {
		return nil
	}
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil
		}
		return []localizedCandidate{{text: typed, order: depth}}
	case []any:
		var result []localizedCandidate
		for index, item := range typed {
			for _, candidate := range collectLocalized(item, depth+1) {
				candidate.order = index*10 + candidate.order
				result = append(result, candidate)
			}
		}
		return result
	case map[string]any:
		if raw, ok := typed["@value"]; ok {
			language := ""
			if languageValue, ok := typed["@language"].(string); ok {
				language = languageValue
			}
			var result []localizedCandidate
			for _, candidate := range collectLocalized(raw, depth+1) {
				candidate.language = language
				result = append(result, candidate)
			}
			return result
		}
		for _, key := range []string{"zh", "zh-CN", "zh-Hans", "en", "de"} {
			if raw, ok := typed[key]; ok {
				var result []localizedCandidate
				for _, candidate := range collectLocalized(raw, depth+1) {
					if candidate.language == "" {
						candidate.language = key
					}
					result = append(result, candidate)
				}
				if len(result) > 0 {
					return result
				}
			}
		}
		for _, key := range []string{"prefLabel", "label", "name", "@value", "value", "title"} {
			if raw, ok := typed[key]; ok {
				return collectLocalized(raw, depth+1)
			}
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			if isLanguageKey(key) {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		var result []localizedCandidate
		for _, key := range keys {
			for _, candidate := range collectLocalized(typed[key], depth+1) {
				if candidate.language == "" {
					candidate.language = key
				}
				result = append(result, candidate)
			}
		}
		return result
	}
	return nil
}

func isLanguageKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	parts := strings.FieldsFunc(key, func(r rune) bool {
		return r == '-' || r == '_'
	})
	if len(parts) == 0 {
		return false
	}
	language := parts[0]
	if len(language) < 2 || len(language) > 3 {
		return false
	}
	for _, r := range language {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func textList(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		if text := cleanText(typed); text != "" {
			return []string{text}
		}
		return nil
	case []any:
		var result []string
		for _, item := range typed {
			result = append(result, textList(item)...)
		}
		return uniqueText(result)
	case map[string]any:
		if text := localizedText(typed); text != "" {
			return []string{text}
		}
		return nil
	default:
		return nil
	}
}

func firstURL(value any) string {
	for _, raw := range allURLs(value) {
		if validHTTPSURL(raw) {
			return raw
		}
	}
	return ""
}

func allURLs(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		text := strings.TrimSpace(typed)
		if strings.HasPrefix(text, "https://") {
			return []string{text}
		}
		return nil
	case []any:
		var result []string
		for _, item := range typed {
			result = append(result, allURLs(item)...)
		}
		return result
	case map[string]any:
		var result []string
		for _, key := range []string{"url", "contentUrl", "embedUrl", "contentURL", "@id", "id", "identifier", "@value", "value"} {
			if raw, ok := typed[key]; ok {
				result = append(result, allURLs(raw)...)
			}
		}
		return result
	default:
		return nil
	}
}

func boolStatus(value any) string {
	switch typed := value.(type) {
	case bool:
		if typed {
			return "yes"
		}
		return "no"
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "yes", "1":
			return "yes"
		case "false", "no", "0":
			return "no"
		}
	case map[string]any:
		for _, key := range []string{"@value", "value"} {
			if raw, ok := typed[key]; ok {
				if status := boolStatus(raw); status != "unknown" {
					return status
				}
			}
		}
	}
	return "unknown"
}
