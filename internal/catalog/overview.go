package catalog

import "strings"

func mergeImportedOverview(entry importedWork, existingOverview string, hasExisting bool, preferredOverview string) string {
	fallback := strings.TrimSpace(entry.Overview)
	if entry.Provider != "anilist" {
		return fallback
	}
	if preferredOverview = strings.TrimSpace(preferredOverview); preferredOverview != "" {
		return preferredOverview
	}
	if hasExisting {
		if existingOverview = strings.TrimSpace(existingOverview); existingOverview != "" {
			return existingOverview
		}
	}
	return fallback
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}
