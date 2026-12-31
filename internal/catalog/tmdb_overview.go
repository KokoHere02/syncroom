package catalog

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	tmdbOverviewLookupTimeout       = 8 * time.Second
	tmdbOverviewMaxRequests         = 4
	tmdbOverviewMaxAliases          = 32
	tmdbOverviewMinCandidateScore   = 60
	tmdbOverviewConfidentScore      = 92
	tmdbOverviewConfidentMargin     = 10
	tmdbOverviewAliasSupportBonus   = 8
	tmdbOverviewAliasSupportCap     = 16
	tmdbOverviewExactQueryScore     = 96
	tmdbOverviewExactAliasScore     = 88
	tmdbOverviewPrefixQueryScore    = 44
	tmdbOverviewPrefixAliasScore    = 40
	tmdbOverviewContainsQueryScore  = 24
	tmdbOverviewContainsAliasScore  = 20
	tmdbOverviewMaxAliasSearchChars = 100
)

type tmdbOverviewCandidate struct {
	ID            int
	MediaType     WorkType
	Title         string
	OriginalTitle string
	Overview      string
	Year          int
	EpisodeCount  int
	Popularity    float64
	Region        string
	GenreIDs      []int
}

type tmdbOverviewRequest struct {
	mediaType WorkType
	query     string
}

type tmdbOverviewEvidence struct {
	candidate tmdbOverviewCandidate
	score     int
	supports  map[string]struct{}
}

type tmdbOverviewRankedCandidate struct {
	candidate tmdbOverviewCandidate
	score     int
}

func (c importClient) fetchAniListTMDBOverview(ctx context.Context, entry importedWork) string {
	if c.tmdb == "" || entry.Provider != "anilist" {
		return ""
	}
	aliases := tmdbOverviewAliases(entry)
	if len(aliases) == 0 {
		return ""
	}
	requests := tmdbOverviewRequests(entry, aliases)
	if len(requests) == 0 {
		return ""
	}

	lookupCtx, cancel := context.WithTimeout(ctx, tmdbOverviewLookupTimeout)
	defer cancel()
	evidence := make(map[string]*tmdbOverviewEvidence)
	for _, request := range requests {
		if lookupCtx.Err() != nil {
			break
		}
		rows, err := c.searchTMDBOverview(lookupCtx, request.mediaType, request.query)
		if err != nil {
			slog.Debug("search tmdb overview", "anilist_id", entry.ExternalID, "query", request.query, "error", err)
			var statusErr upstreamHTTPError
			if errors.As(err, &statusErr) &&
				(statusErr.StatusCode == http.StatusUnauthorized ||
					statusErr.StatusCode == http.StatusForbidden ||
					statusErr.StatusCode == http.StatusTooManyRequests) {
				break
			}
			continue
		}
		addTMDBOverviewEvidence(evidence, rows, request, entry, aliases)
		if candidate, ok := chooseTMDBOverviewCandidate(evidence); ok {
			return validChineseTMDBOverview(candidate.Overview)
		}
	}
	if candidate, ok := chooseTMDBOverviewCandidate(evidence); ok {
		return validChineseTMDBOverview(candidate.Overview)
	}
	return ""
}

func (c importClient) searchTMDBOverview(ctx context.Context, mediaType WorkType, query string) ([]tmdbListItem, error) {
	if mediaType != WorkMovie && mediaType != WorkTV {
		return nil, ErrInput
	}
	queryValues := url.Values{
		"query":         {query},
		"language":      {"zh-CN"},
		"page":          {"1"},
		"include_adult": {"false"},
	}
	endpoint := "https://api.themoviedb.org/3/search/" + string(mediaType) + "?" + queryValues.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.tmdb)
	var data tmdbListResponse
	if err := c.decode(request, &data); err != nil {
		return nil, err
	}
	return data.Results, nil
}

func tmdbOverviewAliases(entry importedWork) []string {
	values := make([]string, 0, len(entry.LookupNames)+2)
	values = append(values, entry.Title)
	values = append(values, entry.LookupNames...)
	values = append(values, entry.OriginalTitle)
	aliases := make([]string, 0, min(len(values), tmdbOverviewMaxAliases))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = normalizeTitle(value)
		if value == "" || utf8.RuneCountInString(value) > tmdbOverviewMaxAliasSearchChars {
			continue
		}
		key := searchTitleKey(value)
		if utf8.RuneCountInString(key) < 2 {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		aliases = append(aliases, value)
		if len(aliases) >= tmdbOverviewMaxAliases {
			break
		}
	}
	return aliases
}

func tmdbOverviewRequests(entry importedWork, aliases []string) []tmdbOverviewRequest {
	mediaTypes := tmdbOverviewMediaTypes(entry)
	if len(aliases) == 0 || len(mediaTypes) == 0 {
		return nil
	}
	requests := make([]tmdbOverviewRequest, 0, tmdbOverviewMaxRequests)
	if len(mediaTypes) == 1 {
		for _, alias := range aliases[:min(len(aliases), tmdbOverviewMaxRequests)] {
			requests = append(requests, tmdbOverviewRequest{mediaType: mediaTypes[0], query: alias})
		}
		return requests
	}
	preferred := min(len(aliases), 2)
	for _, alias := range aliases[:preferred] {
		requests = append(requests, tmdbOverviewRequest{mediaType: mediaTypes[0], query: alias})
	}
	for _, alias := range aliases[:min(len(aliases), tmdbOverviewMaxRequests-preferred)] {
		if len(requests) >= tmdbOverviewMaxRequests {
			break
		}
		requests = append(requests, tmdbOverviewRequest{mediaType: mediaTypes[1], query: alias})
	}
	return requests
}

func tmdbOverviewMediaTypes(entry importedWork) []WorkType {
	switch entry.Format {
	case "movie":
		return []WorkType{WorkMovie}
	case "tv", "tv_short":
		return []WorkType{WorkTV}
	default:
		if entry.EpisodeCount == 1 {
			return []WorkType{WorkMovie, WorkTV}
		}
		return []WorkType{WorkTV, WorkMovie}
	}
}

func addTMDBOverviewEvidence(
	evidence map[string]*tmdbOverviewEvidence,
	rows []tmdbListItem,
	request tmdbOverviewRequest,
	entry importedWork,
	aliases []string,
) {
	queryKey := searchTitleKey(request.query)
	for _, row := range rows {
		candidate, ok := tmdbOverviewCandidateFromListItem(row, request.mediaType)
		if !ok {
			continue
		}
		score := scoreTMDBOverviewCandidate(entry, aliases, request.query, candidate)
		if score < tmdbOverviewMinCandidateScore {
			continue
		}
		key := string(candidate.MediaType) + ":" + strconv.Itoa(candidate.ID)
		current := evidence[key]
		if current == nil {
			current = &tmdbOverviewEvidence{
				candidate: candidate,
				supports:  make(map[string]struct{}),
			}
			evidence[key] = current
		}
		if score > current.score {
			current.candidate = candidate
			current.score = score
		} else if current.candidate.Overview == "" && candidate.Overview != "" {
			current.candidate.Overview = candidate.Overview
		}
		if queryKey != "" {
			current.supports[queryKey] = struct{}{}
		}
	}
}

func tmdbOverviewCandidateFromListItem(row tmdbListItem, mediaType WorkType) (tmdbOverviewCandidate, bool) {
	if row.ID <= 0 {
		return tmdbOverviewCandidate{}, false
	}
	title, original, date := row.Title, row.Original, row.Date
	if mediaType == WorkTV {
		title, original, date = row.Name, row.OriginalName, row.FirstDate
	}
	title, original = normalizeTitle(title), normalizeTitle(original)
	if title == "" {
		title = original
	}
	if original == "" {
		original = title
	}
	if title == "" {
		return tmdbOverviewCandidate{}, false
	}
	region := regionName(row.OriginCountry)
	if region == "" {
		region = regionFromLanguage(row.OriginalLanguage)
	}
	return tmdbOverviewCandidate{
		ID: row.ID, MediaType: mediaType, Title: title, OriginalTitle: original,
		Overview: strings.TrimSpace(row.Overview), Year: yearFromDate(date),
		EpisodeCount: row.EpisodeCount, Popularity: row.Popularity, Region: region,
		GenreIDs: row.GenreIDs,
	}, true
}

func scoreTMDBOverviewCandidate(
	entry importedWork,
	aliases []string,
	query string,
	candidate tmdbOverviewCandidate,
) int {
	score := tmdbOverviewTitleScore(candidate, aliases, query)
	if score == 0 {
		return 0
	}
	if entry.ReleaseYear > 0 && candidate.Year > 0 {
		switch difference := absInt(entry.ReleaseYear - candidate.Year); {
		case difference == 0:
			score += 20
		case difference == 1:
			score += 8
		case difference == 2:
			score -= 10
		default:
			score -= 28
		}
	}
	if candidate.MediaType == WorkTV && entry.EpisodeCount > 0 && candidate.EpisodeCount > 0 {
		difference := absInt(entry.EpisodeCount - candidate.EpisodeCount)
		switch {
		case difference == 0:
			score += 10
		case difference <= 2:
			score += 2
		case difference*4 > max(entry.EpisodeCount, candidate.EpisodeCount):
			score -= 6
		}
	}
	if entry.Region != "" && candidate.Region != "" {
		if entry.Region == candidate.Region {
			score += 5
		} else {
			score -= 4
		}
	}
	if len(candidate.GenreIDs) > 0 {
		if containsInt(candidate.GenreIDs, 16) {
			score += 5
		} else {
			score -= 10
		}
	}
	return score
}

func tmdbOverviewTitleScore(candidate tmdbOverviewCandidate, aliases []string, query string) int {
	queryKey := searchTitleKey(query)
	best := 0
	for _, title := range []string{candidate.Title, candidate.OriginalTitle} {
		titleKey := searchTitleKey(title)
		if titleKey == "" {
			continue
		}
		for _, alias := range aliases {
			aliasKey := searchTitleKey(alias)
			if aliasKey == "" {
				continue
			}
			exactQuery := aliasKey == queryKey
			score := 0
			switch {
			case aliasKey == titleKey:
				score = tmdbOverviewExactAliasScore
				if exactQuery {
					score = tmdbOverviewExactQueryScore
				}
			case strings.HasPrefix(aliasKey, titleKey) || strings.HasPrefix(titleKey, aliasKey):
				score = tmdbOverviewPrefixAliasScore
				if exactQuery {
					score = tmdbOverviewPrefixQueryScore
				}
			case strings.Contains(aliasKey, titleKey) || strings.Contains(titleKey, aliasKey):
				score = tmdbOverviewContainsAliasScore
				if exactQuery {
					score = tmdbOverviewContainsQueryScore
				}
			}
			if score > best {
				best = score
			}
		}
	}
	return best
}

func chooseTMDBOverviewCandidate(evidence map[string]*tmdbOverviewEvidence) (tmdbOverviewCandidate, bool) {
	if len(evidence) == 0 {
		return tmdbOverviewCandidate{}, false
	}
	ranked := make([]tmdbOverviewRankedCandidate, 0, len(evidence))
	for _, item := range evidence {
		score := item.score
		if extra := len(item.supports) - 1; extra > 0 {
			score += min(extra*tmdbOverviewAliasSupportBonus, tmdbOverviewAliasSupportCap)
		}
		ranked = append(ranked, tmdbOverviewRankedCandidate{candidate: item.candidate, score: score})
	}
	sort.SliceStable(ranked, func(left, right int) bool {
		if ranked[left].score != ranked[right].score {
			return ranked[left].score > ranked[right].score
		}
		if ranked[left].candidate.Popularity != ranked[right].candidate.Popularity {
			return ranked[left].candidate.Popularity > ranked[right].candidate.Popularity
		}
		if ranked[left].candidate.MediaType != ranked[right].candidate.MediaType {
			return ranked[left].candidate.MediaType < ranked[right].candidate.MediaType
		}
		return ranked[left].candidate.ID < ranked[right].candidate.ID
	})
	best := ranked[0]
	if best.score < tmdbOverviewConfidentScore {
		return tmdbOverviewCandidate{}, false
	}
	if len(ranked) > 1 && best.score-ranked[1].score < tmdbOverviewConfidentMargin {
		return tmdbOverviewCandidate{}, false
	}
	return best.candidate, true
}

func validChineseTMDBOverview(value string) string {
	value = strings.TrimSpace(value)
	if !containsHan(value) {
		return ""
	}
	return value
}

func mergeImportedOverview(entry importedWork, existingOverview string, hasExisting bool, tmdbOverview string) string {
	fallback := strings.TrimSpace(entry.Overview)
	if entry.Provider != "anilist" {
		return fallback
	}
	if tmdbOverview = strings.TrimSpace(tmdbOverview); tmdbOverview != "" {
		return tmdbOverview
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
