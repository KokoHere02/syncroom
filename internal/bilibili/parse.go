package bilibili

import (
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	htmlTagPattern = regexp.MustCompile(`<[^>]+>`)
	bvidPattern    = regexp.MustCompile(`(?i)\bBV[0-9A-Za-z]{10}\b`)
)

func mapValue(value any) map[string]any {
	if item, ok := value.(map[string]any); ok && item != nil {
		return item
	}
	return map[string]any{}
}

func listValue(value any) []any {
	if items, ok := value.([]any); ok {
		return items
	}
	return nil
}

func cleanText(value string) string {
	value = html.UnescapeString(htmlTagPattern.ReplaceAllString(value, ""))
	return strings.Join(strings.Fields(value), " ")
}

func normalizeBV(value string) string {
	match := bvidPattern.FindString(strings.TrimSpace(value))
	if match == "" {
		return ""
	}
	return "BV" + match[2:]
}

func stringByKeys(row map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(textValue(row[key])); value != "" {
			return value
		}
	}
	return ""
}

func firstText(row map[string]any, keys ...string) string {
	if value := stringByKeys(row, keys...); value != "" {
		return cleanText(value)
	}
	for _, key := range keys {
		switch item := row[key].(type) {
		case map[string]any:
			if value := stringByKeys(item, "name", "title", "text"); value != "" {
				return cleanText(value)
			}
		case []any:
			for _, entry := range item {
				if nested := mapValue(entry); len(nested) > 0 {
					if value := stringByKeys(nested, "name", "title", "text"); value != "" {
						return cleanText(value)
					}
				}
			}
		}
	}
	return ""
}

func intByKeys(row map[string]any, keys ...string) int64 {
	for _, key := range keys {
		if value, ok := integerValue(row[key]); ok {
			return value
		}
	}
	return 0
}

func durationMilliseconds(row map[string]any) int64 {
	for _, key := range []string{"duration_ms", "durationMs", "duration_milliseconds"} {
		if value := intByKeys(row, key); value > 0 {
			return value
		}
	}
	for _, key := range []string{"duration", "length", "seconds"} {
		if value := intByKeys(row, key); value > 0 {
			return value * 1000
		}
	}
	if value := stringByKeys(row, "duration"); strings.Contains(value, ":") {
		return clockMilliseconds(value)
	}
	return 0
}

func clockMilliseconds(value string) int64 {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0
	}
	var total int64
	for _, part := range parts {
		number, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || number < 0 {
			return 0
		}
		total = total*60 + number
	}
	return total * 1000
}

func normalizeCover(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "//") {
		value = "https:" + value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil {
		return ""
	}
	if parsed.Scheme == "http" {
		parsed.Scheme = "https"
	}
	if parsed.Scheme != "https" {
		return ""
	}
	parsed.Fragment = ""
	return parsed.String()
}

func searchRecord(row map[string]any) SearchItem {
	bvid := normalizeBV(textValue(firstValue(row, "bvid", "bv", "bvid_str")))
	if bvid == "" {
		bvid = normalizeBV(stringByKeys(row, "url", "arcurl", "link"))
	}
	cover := normalizeCover(textValue(firstValue(row, "cover_url", "pic", "cover", "image")))
	item := SearchItem{
		BVID:        bvid,
		Title:       firstText(row, "title", "name"),
		Description: firstText(row, "description", "desc", "intro"),
		Author:      firstText(row, "author", "up_name", "uname", "owner", "up主"),
		CoverURL:    cover,
		DurationMS:  durationMilliseconds(row),
		PartCount:   int(intByKeys(row, "part_count", "page_count", "video_count")),
		Index:       int(intByKeys(row, "index", "position")),
		Type:        strings.TrimSpace(textValue(row["type"])),
	}
	if item.PartCount <= 0 {
		item.PartCount = 1
	}
	return item
}

func firstValue(row map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := row[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

func parseSearchItems(data, root map[string]any) []SearchItem {
	results := findRecordList(data, "results", "result", "list", "items", "videos", "data")
	if len(results) == 0 {
		results = findRecordList(root, "results", "result", "list", "items", "videos")
	}
	items := make([]SearchItem, 0, len(results))
	for _, row := range results {
		item := searchRecord(row)
		if item.Title == "" && item.BVID == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func findRecordList(container map[string]any, keys ...string) []map[string]any {
	for _, key := range keys {
		value, ok := container[key]
		if !ok {
			continue
		}
		if records := recordsFromAny(value, 0); len(records) > 0 {
			return records
		}
	}
	return nil
}

func recordsFromAny(value any, depth int) []map[string]any {
	if depth > 3 {
		return nil
	}
	if text, ok := value.(string); ok {
		text = strings.TrimSpace(text)
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			var decoded any
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.UseNumber()
			if decoder.Decode(&decoded) == nil {
				return recordsFromAny(decoded, depth+1)
			}
		}
		return nil
	}
	items := listValue(value)
	if items == nil {
		return nil
	}
	records := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if row := mapValue(item); len(row) > 0 {
			records = append(records, row)
		}
	}
	return records
}

func parsePublicSearchResults(data map[string]any) []SearchItem {
	records := findRecordList(data, "result", "results", "list", "items")
	items := make([]SearchItem, 0, len(records))
	for _, row := range records {
		item := searchRecord(row)
		if item.BVID == "" || item.Title == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func normalizedTitle(value string) string {
	var builder strings.Builder
	for _, char := range strings.ToLower(cleanText(value)) {
		if unicode.IsLetter(char) || unicode.IsNumber(char) {
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

func titleMatchScore(left, right string) int {
	a, b := normalizedTitle(left), normalizedTitle(right)
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 100
	}
	shorter, longer := a, b
	if len([]rune(shorter)) > len([]rune(longer)) {
		shorter, longer = longer, shorter
	}
	shorterRunes := []rune(shorter)
	if len(shorterRunes) >= 5 && strings.Contains(longer, shorter) {
		return 70 + min(len(shorterRunes), 20)
	}
	common := 0
	shorterSet := map[rune]int{}
	for _, char := range shorterRunes {
		shorterSet[char]++
	}
	for _, char := range []rune(longer) {
		if shorterSet[char] > 0 {
			shorterSet[char]--
			common++
		}
	}
	if common*100 < len(shorterRunes)*55 {
		return 0
	}
	return common * 50 / len(shorterRunes)
}

func mergeSearchItems(primary, public []SearchItem) []SearchItem {
	used := make([]bool, len(public))
	merged := make([]SearchItem, 0, len(public))
	for _, item := range primary {
		bestIndex, bestScore := -1, 0
		if item.BVID != "" {
			for index, candidate := range public {
				if !used[index] && strings.EqualFold(candidate.BVID, item.BVID) {
					bestIndex, bestScore = index, 1000
					break
				}
			}
		} else {
			for index, candidate := range public {
				if used[index] {
					continue
				}
				if score := titleMatchScore(item.Title, candidate.Title); score > bestScore {
					bestIndex, bestScore = index, score
				}
			}
		}
		if bestIndex >= 0 && bestScore >= 55 {
			used[bestIndex] = true
			enriched := mergeSearchItem(item, public[bestIndex])
			if enriched.BVID != "" && enriched.Title != "" {
				merged = append(merged, enriched)
			}
			continue
		}
		if item.BVID != "" && item.Title != "" {
			merged = append(merged, item)
		}
	}
	for index, item := range public {
		if !used[index] && item.BVID != "" && item.Title != "" {
			merged = append(merged, item)
		}
	}
	return merged
}

func mergeSearchItem(primary, fallback SearchItem) SearchItem {
	merged := fallback
	if primary.Title != "" {
		merged.Title = primary.Title
	}
	if primary.BVID != "" {
		merged.BVID = primary.BVID
	}
	if primary.Description != "" {
		merged.Description = primary.Description
	}
	if primary.Author != "" {
		merged.Author = primary.Author
	}
	if primary.CoverURL != "" {
		merged.CoverURL = primary.CoverURL
	}
	if primary.DurationMS > 0 {
		merged.DurationMS = primary.DurationMS
	}
	if primary.PartCount > 1 {
		merged.PartCount = primary.PartCount
	}
	if len(primary.Parts) > 0 {
		merged.Parts = primary.Parts
	}
	return merged
}
