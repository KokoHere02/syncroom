package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	bangumiSearchEndpoint            = "https://api.bgm.tv/v0/search/subjects"
	bangumiSearchResultLimit         = 10
	bangumiOverviewLookupTimeout     = 8 * time.Second
	bangumiOverviewMaxRequests       = 4
	bangumiOverviewMaxAliases        = 32
	bangumiOverviewMinCandidateScore = 60
	bangumiOverviewConfidentScore    = 92
	bangumiOverviewConfidentMargin   = 10
	bangumiOverviewAliasSupportBonus = 8
	bangumiOverviewAliasSupportCap   = 16
	bangumiOverviewExactQueryScore   = 96
	bangumiOverviewExactAliasScore   = 88
	bangumiOverviewPrefixQueryScore  = 44
	bangumiOverviewPrefixAliasScore  = 40
	bangumiOverviewContainsQuery     = 24
	bangumiOverviewContainsAlias     = 20
	bangumiOverviewMaxAliasChars     = 100
	bangumiRequestInterval           = 350 * time.Millisecond
	bangumiRateLimitPause            = 30 * time.Second
)

type bangumiSearchRequest struct {
	Keyword string              `json:"keyword"`
	Sort    string              `json:"sort"`
	Filter  bangumiSearchFilter `json:"filter"`
}

type bangumiSearchFilter struct {
	Type []int `json:"type"`
	NSFW bool  `json:"nsfw"`
}

type bangumiSearchResponse struct {
	Data []bangumiSubject `json:"data"`
}

type bangumiSubject struct {
	ID            int    `json:"id"`
	Type          int    `json:"type"`
	Name          string `json:"name"`
	NameCN        string `json:"name_cn"`
	Summary       string `json:"summary"`
	Date          string `json:"date"`
	Platform      string `json:"platform"`
	Eps           int    `json:"eps"`
	TotalEpisodes int    `json:"total_episodes"`
}

type bangumiOverviewCandidate struct {
	ID            int
	Title         string
	OriginalTitle string
	Summary       string
	Year          int
	EpisodeCount  int
	Platform      string
}

type bangumiOverviewEvidence struct {
	candidate bangumiOverviewCandidate
	score     int
	supports  map[string]struct{}
}

type bangumiOverviewRankedCandidate struct {
	candidate bangumiOverviewCandidate
	score     int
}

type bangumiRequestPacer struct {
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func (p *bangumiRequestPacer) wait(ctx context.Context) error {
	if p == nil || p.interval <= 0 {
		return nil
	}
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	delay := time.Until(p.next)
	p.next = p.next.Add(p.interval)
	p.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (p *bangumiRequestPacer) pause(delay time.Duration) {
	if p == nil || delay <= 0 {
		return
	}
	p.mu.Lock()
	until := time.Now().Add(delay)
	if p.next.Before(until) {
		p.next = until
	}
	p.mu.Unlock()
}

func (c importClient) fetchAniListBangumiOverview(ctx context.Context, entry importedWork) string {
	if entry.Provider != "anilist" || c.bangumiUserAgent == "" {
		return ""
	}
	aliases := bangumiOverviewAliases(entry)
	if len(aliases) == 0 {
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, bangumiOverviewLookupTimeout)
	defer cancel()

	evidence := make(map[int]*bangumiOverviewEvidence)
	for _, query := range aliases[:min(len(aliases), bangumiOverviewMaxRequests)] {
		if err := c.bangumiLimiter.wait(lookupCtx); err != nil {
			break
		}
		rows, err := c.searchBangumiSubjects(lookupCtx, query)
		if err != nil {
			slog.Debug("search bangumi overview", "anilist_id", entry.ExternalID, "query", query, "error", err)
			var statusErr upstreamHTTPError
			if errors.As(err, &statusErr) {
				switch statusErr.StatusCode {
				case http.StatusUnauthorized, http.StatusForbidden:
					return ""
				case http.StatusTooManyRequests:
					c.bangumiLimiter.pause(bangumiRateLimitPause)
					return ""
				}
			}
			continue
		}
		addBangumiOverviewEvidence(evidence, rows, query, entry, aliases)
		if candidate, ok := chooseBangumiOverviewCandidate(evidence); ok {
			return validChineseBangumiOverview(candidate.Summary)
		}
	}
	if candidate, ok := chooseBangumiOverviewCandidate(evidence); ok {
		return validChineseBangumiOverview(candidate.Summary)
	}
	return ""
}

func (c importClient) searchBangumiSubjects(ctx context.Context, query string) ([]bangumiSubject, error) {
	payload, err := json.Marshal(bangumiSearchRequest{
		Keyword: query,
		Sort:    "match",
		Filter:  bangumiSearchFilter{Type: []int{2}, NSFW: false},
	})
	if err != nil {
		return nil, err
	}
	endpoint := bangumiSearchEndpoint + "?limit=" + strconv.Itoa(bangumiSearchResultLimit) + "&offset=0"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", c.bangumiUserAgent)
	if c.bangumiAccessToken != "" {
		request.Header.Set("Authorization", "Bearer "+c.bangumiAccessToken)
	}
	var data bangumiSearchResponse
	if err := c.decode(request, &data); err != nil {
		return nil, err
	}
	return data.Data, nil
}

func bangumiOverviewAliases(entry importedWork) []string {
	values := make([]string, 0, len(entry.LookupNames)+2)
	values = append(values, entry.Title)
	values = append(values, entry.LookupNames...)
	values = append(values, entry.OriginalTitle)
	aliases := make([]string, 0, min(len(values), bangumiOverviewMaxAliases))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = normalizeTitle(value)
		if value == "" || utf8.RuneCountInString(value) > bangumiOverviewMaxAliasChars {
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
		if len(aliases) >= bangumiOverviewMaxAliases {
			break
		}
	}
	return aliases
}

func addBangumiOverviewEvidence(
	evidence map[int]*bangumiOverviewEvidence,
	rows []bangumiSubject,
	query string,
	entry importedWork,
	aliases []string,
) {
	queryKey := searchTitleKey(query)
	for _, row := range rows {
		candidate, ok := bangumiOverviewCandidateFromSubject(row)
		if !ok {
			continue
		}
		score := scoreBangumiOverviewCandidate(entry, aliases, query, candidate)
		if score < bangumiOverviewMinCandidateScore {
			continue
		}
		current := evidence[candidate.ID]
		if current == nil {
			current = &bangumiOverviewEvidence{
				candidate: candidate,
				supports:  make(map[string]struct{}),
			}
			evidence[candidate.ID] = current
		}
		if score > current.score {
			current.candidate = candidate
			current.score = score
		}
		if queryKey != "" {
			current.supports[queryKey] = struct{}{}
		}
	}
}

func bangumiOverviewCandidateFromSubject(row bangumiSubject) (bangumiOverviewCandidate, bool) {
	if row.ID <= 0 || row.Type != 2 {
		return bangumiOverviewCandidate{}, false
	}
	name := normalizeTitle(row.Name)
	nameCN := normalizeTitle(row.NameCN)
	title := nameCN
	if title == "" {
		title = name
	}
	if title == "" {
		return bangumiOverviewCandidate{}, false
	}
	if name == "" {
		name = title
	}
	episodeCount := row.TotalEpisodes
	if episodeCount <= 0 {
		episodeCount = row.Eps
	}
	return bangumiOverviewCandidate{
		ID: row.ID, Title: title, OriginalTitle: name, Summary: strings.TrimSpace(row.Summary),
		Year: yearFromDate(row.Date), EpisodeCount: episodeCount, Platform: row.Platform,
	}, true
}

func scoreBangumiOverviewCandidate(
	entry importedWork,
	aliases []string,
	query string,
	candidate bangumiOverviewCandidate,
) int {
	score := bangumiOverviewTitleScore(candidate, aliases, query)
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
	if entry.EpisodeCount > 0 && candidate.EpisodeCount > 0 {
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
	score += bangumiPlatformScore(entry.Format, candidate.Platform)
	return score
}

func bangumiOverviewTitleScore(candidate bangumiOverviewCandidate, aliases []string, query string) int {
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
				score = bangumiOverviewExactAliasScore
				if exactQuery {
					score = bangumiOverviewExactQueryScore
				}
			case strings.HasPrefix(aliasKey, titleKey) || strings.HasPrefix(titleKey, aliasKey):
				score = bangumiOverviewPrefixAliasScore
				if exactQuery {
					score = bangumiOverviewPrefixQueryScore
				}
			case strings.Contains(aliasKey, titleKey) || strings.Contains(titleKey, aliasKey):
				score = bangumiOverviewContainsAlias
				if exactQuery {
					score = bangumiOverviewContainsQuery
				}
			}
			if score > best {
				best = score
			}
		}
	}
	return best
}

func bangumiPlatformScore(format, platform string) int {
	format = strings.ToLower(strings.TrimSpace(format))
	platform = strings.ToLower(strings.TrimSpace(platform))
	if format == "" || platform == "" {
		return 0
	}
	movie := platform == "movie" || strings.Contains(platform, "剧场") || strings.Contains(platform, "电影")
	tv := platform == "tv" || strings.Contains(platform, "电视")
	ova := platform == "ova" || platform == "oad"
	web := platform == "web" || platform == "ona" || strings.Contains(platform, "网络")
	switch format {
	case "movie":
		if movie {
			return 6
		}
		if tv {
			return -8
		}
	case "tv", "tv_short":
		if tv {
			return 6
		}
		if movie {
			return -8
		}
	case "ova":
		if ova {
			return 6
		}
	case "ona":
		if web {
			return 6
		}
	}
	return 0
}

func chooseBangumiOverviewCandidate(evidence map[int]*bangumiOverviewEvidence) (bangumiOverviewCandidate, bool) {
	if len(evidence) == 0 {
		return bangumiOverviewCandidate{}, false
	}
	ranked := make([]bangumiOverviewRankedCandidate, 0, len(evidence))
	for _, item := range evidence {
		score := item.score
		if extra := len(item.supports) - 1; extra > 0 {
			score += min(extra*bangumiOverviewAliasSupportBonus, bangumiOverviewAliasSupportCap)
		}
		ranked = append(ranked, bangumiOverviewRankedCandidate{candidate: item.candidate, score: score})
	}
	sort.SliceStable(ranked, func(left, right int) bool {
		if ranked[left].score != ranked[right].score {
			return ranked[left].score > ranked[right].score
		}
		return ranked[left].candidate.ID < ranked[right].candidate.ID
	})
	best := ranked[0]
	if best.score < bangumiOverviewConfidentScore {
		return bangumiOverviewCandidate{}, false
	}
	if len(ranked) > 1 && best.score-ranked[1].score < bangumiOverviewConfidentMargin {
		return bangumiOverviewCandidate{}, false
	}
	return best.candidate, true
}

func validChineseBangumiOverview(value string) string {
	value = strings.TrimSpace(value)
	if !containsHan(value) {
		return ""
	}
	return value
}
