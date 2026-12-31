package catalog

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
)

const (
	anilistChinesePatchURL     = "https://raw.githubusercontent.com/soruly/anilist-chinese/master/anilist-chinese.json"
	anilistPatchRefreshTTL     = 24 * time.Hour
	anilistPatchRequestTimeout = 30 * time.Second
	anilistPatchStoreTimeout   = time.Minute
	anilistPatchRetryDelay     = time.Minute
	anilistPatchSearchLimit    = 500
)

type anilistTitlePatch struct {
	ID          int64    `json:"id"`
	Title       string   `json:"title"`
	Synonyms    []string `json:"synonyms"`
	UpdatedAtMs int64    `json:"-"`
}

func (c importClient) fetchAniListPatches(ctx context.Context) ([]anilistTitlePatch, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.chinesePatchURL, nil)
	if err != nil {
		return nil, err
	}
	var patches []anilistTitlePatch
	if err := c.decode(request, &patches); err != nil {
		return nil, err
	}
	valid := make([]anilistTitlePatch, 0, len(patches))
	for _, patch := range patches {
		normalized, ok := normalizeAniListTitlePatch(patch)
		if !ok {
			continue
		}
		valid = append(valid, normalized)
	}
	return valid, nil
}

func normalizeAniListTitlePatch(patch anilistTitlePatch) (anilistTitlePatch, bool) {
	patch.Title = toSimplifiedChinese(normalizeTitle(patch.Title))
	if patch.ID <= 0 || patch.Title == "" || utf8.RuneCountInString(patch.Title) > 200 {
		return anilistTitlePatch{}, false
	}
	synonyms := make([]string, 0, len(patch.Synonyms))
	seen := make(map[string]struct{}, len(patch.Synonyms))
	for _, synonym := range patch.Synonyms {
		synonym = toSimplifiedChinese(normalizeTitle(synonym))
		if synonym == "" {
			continue
		}
		key := strings.ToLower(synonym)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		synonyms = append(synonyms, synonym)
	}
	patch.Synonyms = synonyms
	return patch, true
}

func aniListTitlePatchNamesEqual(left, right anilistTitlePatch) bool {
	if left.Title != right.Title || len(left.Synonyms) != len(right.Synonyms) {
		return false
	}
	for index := range left.Synonyms {
		if left.Synonyms[index] != right.Synonyms[index] {
			return false
		}
	}
	return true
}

func aniListTitlePatchSlice(patches map[int64]anilistTitlePatch) []anilistTitlePatch {
	items := make([]anilistTitlePatch, 0, len(patches))
	for _, patch := range patches {
		items = append(items, patch)
	}
	sort.Slice(items, func(left, right int) bool {
		return items[left].ID < items[right].ID
	})
	return items
}

func (s *Service) ensureAniListPatches(ctx context.Context) {
	s.patchMu.RLock()
	ready := s.patchesLoaded || time.Now().Before(s.patchRetryAt)
	s.patchMu.RUnlock()
	if ready {
		return
	}
	s.refreshAniListPatches(ctx)
}

func (s *Service) refreshAniListPatches(ctx context.Context) {
	s.patchFetchMu.Lock()
	defer s.patchFetchMu.Unlock()

	rawPatches, storedPatches, latest, normalized, err := s.loadStoredAniListPatches(ctx)
	if err != nil {
		slog.Warn("load stored anilist title patches", "error", err)
	}
	next := storedPatches
	fetchedPatches := false
	needsFetch := len(storedPatches) == 0 || time.Since(time.UnixMilli(latest)) >= anilistPatchRefreshTTL
	if needsFetch {
		fetchCtx, cancel := context.WithTimeout(ctx, anilistPatchRequestTimeout)
		fetched, fetchErr := s.importer.fetchAniListPatches(fetchCtx)
		cancel()
		if fetchErr != nil {
			slog.Warn("refresh anilist title patches", "error", fetchErr)
			if ctx.Err() != nil {
				return
			}
		} else if len(fetched) > 0 {
			now := time.Now().UnixMilli()
			for index := range fetched {
				fetched[index].UpdatedAtMs = now
			}
			storeCtx, storeCancel := context.WithTimeout(ctx, anilistPatchStoreTimeout)
			storeErr := s.replaceAniListPatches(storeCtx, fetched)
			storeCancel()
			if storeErr != nil {
				slog.Warn("store anilist title patches", "error", storeErr)
			}
			next = make(map[int64]anilistTitlePatch, len(fetched))
			for _, patch := range fetched {
				next[patch.ID] = patch
			}
			fetchedPatches = true
		} else {
			slog.Warn("anilist title patch file is empty")
		}
	}
	if normalized {
		s.localizeImportedAniListWorks(ctx, rawPatches, storedPatches)
	}
	if fetchedPatches {
		s.localizeImportedAniListWorks(ctx, storedPatches, next)
	} else if normalized && len(storedPatches) > 0 {
		storeCtx, storeCancel := context.WithTimeout(ctx, anilistPatchStoreTimeout)
		storeErr := s.replaceAniListPatches(storeCtx, aniListTitlePatchSlice(storedPatches))
		storeCancel()
		if storeErr != nil {
			slog.Warn("store normalized anilist title patches", "error", storeErr)
		}
	}

	s.patchMu.Lock()
	s.patches = next
	s.patchesLoaded = len(next) > 0
	if s.patchesLoaded {
		s.patchRetryAt = time.Time{}
	} else {
		s.patchRetryAt = time.Now().Add(anilistPatchRetryDelay)
	}
	s.patchMu.Unlock()
}

func (s *Service) loadStoredAniListPatches(ctx context.Context) (
	rawPatches map[int64]anilistTitlePatch,
	normalizedPatches map[int64]anilistTitlePatch,
	latest int64,
	normalized bool,
	err error,
) {
	rows, err := s.q.ListAniListTitlePatches(ctx)
	if err != nil {
		return nil, nil, 0, false, err
	}
	rawPatches = make(map[int64]anilistTitlePatch, len(rows))
	normalizedPatches = make(map[int64]anilistTitlePatch, len(rows))
	for _, row := range rows {
		rawPatch := anilistTitlePatch{
			ID: int64(row.AnilistID), Title: normalizeTitle(row.TitleZh), UpdatedAtMs: row.UpdatedAtMs,
		}
		if unmarshalErr := json.Unmarshal([]byte(row.SynonymsJson), &rawPatch.Synonyms); unmarshalErr != nil {
			rawPatch.Synonyms = nil
		}
		for index := range rawPatch.Synonyms {
			rawPatch.Synonyms[index] = normalizeTitle(rawPatch.Synonyms[index])
		}
		normalizedPatch, ok := normalizeAniListTitlePatch(rawPatch)
		if !ok {
			continue
		}
		if !aniListTitlePatchNamesEqual(rawPatch, normalizedPatch) {
			normalized = true
		}
		rawPatches[rawPatch.ID] = rawPatch
		normalizedPatches[normalizedPatch.ID] = normalizedPatch
		if row.UpdatedAtMs > latest {
			latest = row.UpdatedAtMs
		}
	}
	return rawPatches, normalizedPatches, latest, normalized, nil
}

func (s *Service) replaceAniListPatches(ctx context.Context, patches []anilistTitlePatch) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	queries := catalogdb.New(tx)
	if err := queries.DeleteAniListTitlePatches(ctx); err != nil {
		return err
	}
	for _, patch := range patches {
		synonyms, err := json.Marshal(patch.Synonyms)
		if err != nil {
			return err
		}
		if err := queries.UpsertAniListTitlePatch(ctx, catalogdb.UpsertAniListTitlePatchParams{
			AnilistID: uint64(patch.ID), TitleZh: patch.Title, SynonymsJson: string(synonyms), UpdatedAtMs: patch.UpdatedAtMs,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) localizeImportedAniListWorks(
	ctx context.Context,
	previous map[int64]anilistTitlePatch,
	current map[int64]anilistTitlePatch,
) {
	rows, err := s.q.ListImportedAniListWorks(ctx)
	if err != nil {
		slog.Warn("list imported anilist works", "error", err)
		return
	}
	now := time.Now().UnixMilli()
	for _, row := range rows {
		externalID, err := strconv.ParseInt(strings.TrimSpace(row.ExternalID), 10, 64)
		if err != nil {
			continue
		}
		oldPatch, hasOldPatch := previous[externalID]
		newPatch, hasNewPatch := current[externalID]
		title, encoded, err := localizeAniListWorkLabels(
			row.Title, row.OriginalTitle, row.LookupNames,
			oldPatch, hasOldPatch, newPatch, hasNewPatch,
		)
		if err != nil {
			continue
		}
		if title == row.Title && encoded == row.LookupNames {
			continue
		}
		if err := s.q.UpdateCatalogWorkLocalization(ctx, catalogdb.UpdateCatalogWorkLocalizationParams{
			Title: title, LookupNames: encoded, UpdatedAtMs: now, ID: row.ID,
		}); err != nil {
			slog.Warn("apply anilist title patch to work", "work_id", row.ID, "error", err)
		}
	}
}

func localizeAniListWorkLabels(
	rowTitle, originalTitle, lookupNames string,
	previous anilistTitlePatch, hasPrevious bool,
	current anilistTitlePatch, hasCurrent bool,
) (string, string, error) {
	baseNames := decodeLookupNames(lookupNames)
	var previousNames []string
	if hasPrevious {
		previousNames = append([]string{previous.Title}, previous.Synonyms...)
		baseNames = removeLookupNames(baseNames, previousNames...)
	}
	if len(baseNames) == 0 {
		baseNames = []string{rowTitle}
		if hasPrevious {
			baseNames = removeLookupNames(baseNames, previousNames...)
		}
	}
	title := originalTitle
	names := make([]string, 0, len(baseNames)+4)
	if hasCurrent && current.Title != "" {
		title = current.Title
		names = append(names, current.Title)
		names = append(names, current.Synonyms...)
	}
	names = append(names, baseNames...)
	encoded, err := encodeLookupNames(title, originalTitle, names...)
	return title, encoded, err
}

func (s *Service) applyAniListPatch(entry *importedWork) {
	if entry.Provider != "anilist" {
		return
	}
	externalID, err := strconv.ParseInt(strings.TrimSpace(entry.ExternalID), 10, 64)
	if err != nil {
		return
	}
	s.patchMu.RLock()
	patch, exists := s.patches[externalID]
	s.patchMu.RUnlock()
	if !exists || patch.Title == "" {
		return
	}
	entry.Title = patch.Title
	names := make([]string, 0, 1+len(patch.Synonyms)+len(entry.LookupNames))
	names = append(names, patch.Title)
	names = append(names, patch.Synonyms...)
	names = append(names, entry.LookupNames...)
	entry.LookupNames = names
}

func (s *Service) matchAniListPatchIDs(query string) []int {
	s.patchMu.RLock()
	defer s.patchMu.RUnlock()
	return matchAniListPatchIDsFrom(s.patches, query)
}

func matchAniListPatchIDsFrom(patches map[int64]anilistTitlePatch, query string) []int {
	queryKey := searchTitleKey(query)
	if queryKey == "" {
		return nil
	}
	type match struct {
		id       int
		rank     int
		titleLen int
	}
	matches := make([]match, 0, 16)
	for id, patch := range patches {
		rank, titleLen, ok := aniListPatchMatchRank(queryKey, patch)
		if !ok {
			continue
		}
		matches = append(matches, match{id: int(id), rank: rank, titleLen: titleLen})
	}
	sort.Slice(matches, func(left, right int) bool {
		if matches[left].rank != matches[right].rank {
			return matches[left].rank < matches[right].rank
		}
		if matches[left].titleLen != matches[right].titleLen {
			return matches[left].titleLen < matches[right].titleLen
		}
		return matches[left].id > matches[right].id
	})
	if len(matches) > anilistPatchSearchLimit {
		matches = matches[:anilistPatchSearchLimit]
	}
	ids := make([]int, len(matches))
	for index, match := range matches {
		ids[index] = match.id
	}
	return ids
}

func aniListPatchMatchRank(queryKey string, patch anilistTitlePatch) (int, int, bool) {
	bestRank := 0
	bestLen := 0
	if titleKey := searchTitleKey(patch.Title); titleKey != "" {
		if rank, ok := searchTitleMatchRank(queryKey, titleKey, 0); ok {
			bestRank = rank
			bestLen = utf8.RuneCountInString(titleKey)
		}
	}
	for _, synonym := range patch.Synonyms {
		synonymKey := searchTitleKey(synonym)
		if synonymKey == "" {
			continue
		}
		rank, ok := searchTitleMatchRank(queryKey, synonymKey, 3)
		if !ok || bestRank != 0 && rank >= bestRank {
			continue
		}
		bestRank = rank
		bestLen = utf8.RuneCountInString(synonymKey)
	}
	return bestRank, bestLen, bestRank > 0
}

func searchTitleMatchRank(queryKey, targetKey string, base int) (int, bool) {
	switch {
	case targetKey == queryKey:
		return base + 1, true
	case strings.HasPrefix(targetKey, queryKey):
		return base + 2, true
	case strings.Contains(targetKey, queryKey):
		return base + 3, true
	default:
		return 0, false
	}
}

func (s *Service) runAniListPatchRefresh(ctx context.Context) {
	s.refreshAniListPatches(ctx)
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.refreshAniListPatches(ctx)
		}
	}
}
