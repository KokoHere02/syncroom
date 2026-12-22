package learningaudit

import (
	"strings"
)

type licenseInfo struct {
	Code          string
	URL           string
	Known         bool
	Allowed       bool
	NonCommercial bool
	NoDerivatives bool
}

func detectLicense(value any) licenseInfo {
	texts := licenseTexts(value)
	joined := normalized(strings.Join(texts, " "))
	joined = strings.NewReplacer("_", "-", " ", "-").Replace(joined)
	info := licenseInfo{URL: firstURL(value)}

	switch {
	case strings.Contains(joined, "cc0") || strings.Contains(joined, "creativecommons.org/publicdomain/zero"):
		info.Code, info.Known, info.Allowed = "CC0-1.0", true, true
	case strings.Contains(joined, "publicdomain") || strings.Contains(joined, "public-domain"):
		info.Code, info.Known, info.Allowed = "public-domain", true, true
	case strings.Contains(joined, "by-nc-nd") || strings.Contains(joined, "by-nc-nd-"):
		info.Code, info.Known, info.NonCommercial, info.NoDerivatives = "CC-BY-NC-ND", true, true, true
	case strings.Contains(joined, "by-nd"):
		info.Code, info.Known, info.NoDerivatives = "CC-BY-ND", true, true
	case strings.Contains(joined, "by-nc-sa"):
		info.Code, info.Known, info.Allowed, info.NonCommercial = "CC-BY-NC-SA", true, true, true
	case strings.Contains(joined, "by-nc"):
		info.Code, info.Known, info.Allowed, info.NonCommercial = "CC-BY-NC", true, true, true
	case strings.Contains(joined, "by-sa"):
		info.Code, info.Known, info.Allowed = "CC-BY-SA", true, true
	case strings.Contains(joined, "by-4") || strings.Contains(joined, "by-3") ||
		strings.Contains(joined, "/licenses/by/") || joined == "by" || strings.HasSuffix(joined, "-by"):
		info.Code, info.Known, info.Allowed = "CC-BY", true, true
	}
	return info
}

func licenseTexts(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		return []string{typed}
	case []any:
		var result []string
		for _, item := range typed {
			result = append(result, licenseTexts(item)...)
		}
		return result
	case map[string]any:
		var result []string
		for _, key := range []string{"name", "label", "prefLabel", "@value", "value", "@id", "id", "url", "identifier"} {
			if raw, ok := typed[key]; ok {
				result = append(result, licenseTexts(raw)...)
			}
		}
		return result
	default:
		return nil
	}
}
