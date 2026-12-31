package playback

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"syncroom/internal/playback/playbackdb"
)

const (
	workSourceLookupTimeout     = 4 * time.Second
	workSourceSearchConcurrency = 4
	workSourceSearchCacheTTL    = 5 * time.Minute
	workSourceSearchCacheLimit  = 512
	workMatchStrongScore        = 0.78
	workMatchCandidateScore     = 0.45
	workMatchStrongGap          = 0.06
	maxWorkMatchCandidates      = 5
	maxWorkSearchKeywords       = 24
	maxDynamicEpisodeIndex      = 100000
	workPlaybackMatched         = "matched"
	workPlaybackAmbiguous       = "ambiguous"
	workPlaybackUnmatched       = "unmatched"
	workPlaybackUnavailable     = "unavailable"
)

type WorkPlaybackMatch struct {
	VodID    string  `json:"vod_id"`
	Title    string  `json:"title"`
	TypeName string  `json:"type_name,omitempty"`
	Year     string  `json:"year,omitempty"`
	CoverURL string  `json:"cover_url,omitempty"`
	Remarks  string  `json:"remarks,omitempty"`
	Score    float64 `json:"score"`
}

type WorkPlaybackSourceOption struct {
	SourceID     string              `json:"source_id"`
	SourceName   string              `json:"source_name"`
	Priority     int32               `json:"priority"`
	HealthStatus string              `json:"health_status"`
	Status       string              `json:"status"`
	Message      string              `json:"message,omitempty"`
	Matched      *WorkPlaybackMatch  `json:"matched,omitempty"`
	Candidates   []WorkPlaybackMatch `json:"candidates"`
	Confirmed    bool                `json:"confirmed,omitempty"`
}

type WorkPlaybackOptions struct {
	WorkID  string                     `json:"work_id"`
	Sources []WorkPlaybackSourceOption `json:"sources"`
}

type WorkPlaybackSourceDetail struct {
	SourceID     string    `json:"source_id"`
	SourceName   string    `json:"source_name"`
	VodID        string    `json:"vod_id"`
	Work         CMSWork   `json:"work"`
	Lines        []CMSLine `json:"lines"`
	EpisodeCount int       `json:"episode_count"`
}

type DynamicPlaybackInput struct {
	SourceID     string `json:"source_id"`
	VodID        string `json:"vod_id"`
	EpisodeIndex *int   `json:"episode_index"`
	LineName     string `json:"line_name,omitempty"`
}

type DynamicPlaybackResult struct {
	Resource     ResourceInfo `json:"resource"`
	SourceID     string       `json:"source_id"`
	SourceName   string       `json:"source_name"`
	LineName     string       `json:"line_name"`
	EpisodeIndex int          `json:"episode_index"`
	EpisodeName  string       `json:"episode_name"`
}

type cmsCacheEntry struct {
	response  *macCMSResponse
	expiresAt time.Time
}

type catalogWorkLookup struct {
	ID            string
	Type          string
	Format        string
	Title         string
	OriginalTitle string
	Overview      string
	Aliases       string
	LookupNames   string
	ReleaseYear   int
	EpisodeCount  int
}

type cmsContentKind uint8

const (
	cmsContentUnknown cmsContentKind = iota
	cmsContentMovie
	cmsContentSeries
)

var (
	seasonChinesePattern     = regexp.MustCompile(`第\s*([0-9]{1,2}|[一二三四五六七八九十百两]{1,4})\s*季`)
	seasonEnglishPattern     = regexp.MustCompile(`(?i)season\s*0*([0-9]{1,2})|(?:^|[^a-z])s0*([0-9]{1,2})(?:[^a-z]|$)`)
	normalizedSeasonPattern  = regexp.MustCompile(`第[0-9一二三四五六七八九十百两]+季|season[0-9]{1,2}`)
	normalizedEditionPattern = regexp.MustCompile(`(?:中文版|国语版|普通话版|日语版|原声版|粤语版|中文字幕版|中字版|中英双字|双语字幕|高清版|超清版|蓝光版|完整版|全集|已完结|hd|bd|1080p|720p|4k)+$`)
	cmsEpisodeRemarksPattern = regexp.MustCompile(`(?:全|更新至|更新到|更至|连载至)?\s*第?\s*[0-9]{1,4}\s*集(?:全|完结|已完结)?|(?i)\bep\s*[0-9]{1,4}\b`)
)

func (s *Service) currentTime() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *Service) cmsDynamicLock(key string) *sync.Mutex {
	lock, _ := s.cmsDynamicLocks.LoadOrStore(key, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func cmsCacheKey(sourceID string, updatedAtMs int64, params url.Values) string {
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	builder.WriteString(sourceID)
	builder.WriteString("@")
	builder.WriteString(strconv.FormatInt(updatedAtMs, 10))
	for _, key := range keys {
		values := append([]string{}, params[key]...)
		sort.Strings(values)
		builder.WriteString("|")
		builder.WriteString(key)
		builder.WriteString("=")
		builder.WriteString(strings.Join(values, ","))
	}
	return builder.String()
}

func (s *Service) fetchCachedCMS(ctx context.Context, source playbackdb.PlaybackCmsSource, params url.Values) (*macCMSResponse, error) {
	key := cmsCacheKey(source.ID, source.UpdatedAtMs, params)
	now := s.currentTime()
	s.cmsCacheMu.Lock()
	if entry, ok := s.cmsCache[key]; ok && now.Before(entry.expiresAt) {
		s.cmsCacheMu.Unlock()
		return entry.response, nil
	}
	s.cmsCacheMu.Unlock()

	response, err := s.fetchCMS(ctx, source, params)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.cmsCacheMu.Lock()
	if s.cmsCache == nil {
		s.cmsCache = make(map[string]cmsCacheEntry)
	}
	if len(s.cmsCache) >= workSourceSearchCacheLimit {
		for cacheKey, entry := range s.cmsCache {
			if !now.Before(entry.expiresAt) {
				delete(s.cmsCache, cacheKey)
			}
		}
		if len(s.cmsCache) >= workSourceSearchCacheLimit {
			s.cmsCache = make(map[string]cmsCacheEntry)
		}
	}
	s.cmsCache[key] = cmsCacheEntry{response: response, expiresAt: now.Add(workSourceSearchCacheTTL)}
	s.cmsCacheMu.Unlock()
	return response, nil
}

func (s *Service) loadCatalogWork(ctx context.Context, workID string) (catalogWorkLookup, error) {
	if !validUUID(workID) {
		return catalogWorkLookup{}, errNotFound
	}
	var work catalogWorkLookup
	var releaseYear sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id,work_type,format,title,original_title,overview,alias_names,lookup_names,release_year,episode_count
		FROM catalog_works WHERE id=?`, workID,
	).Scan(&work.ID, &work.Type, &work.Format, &work.Title, &work.OriginalTitle, &work.Overview, &work.Aliases, &work.LookupNames, &releaseYear, &work.EpisodeCount)
	if errors.Is(err, sql.ErrNoRows) {
		return catalogWorkLookup{}, errNotFound
	}
	if err != nil {
		return catalogWorkLookup{}, err
	}
	if releaseYear.Valid {
		work.ReleaseYear = int(releaseYear.Int64)
	}
	return work, nil
}

func splitWorkAliases(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', '/', '|', '\n', '\r', '\t':
			return true
		default:
			return false
		}
	})
}

func workSearchKeywords(work catalogWorkLookup) []string {
	raw := decodeWorkLookupNames(work.LookupNames)
	if len(raw) == 0 {
		raw = []string{work.Title, work.OriginalTitle}
		raw = append(raw, splitWorkAliases(work.Aliases)...)
	}
	seen := make(map[string]struct{}, len(raw))
	keywords := make([]string, 0, maxWorkSearchKeywords)
	for _, item := range raw {
		item = strings.TrimSpace(item)
		normalized := normalizeTitle(item)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		keywords = append(keywords, truncateRunes(item, 100))
		if len(keywords) >= maxWorkSearchKeywords {
			break
		}
	}
	return keywords
}

func decodeWorkLookupNames(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return nil
	}
	return names
}

var titleSimplified = map[rune]rune{
	'蓮': '莲', '滅': '灭', '劍': '剑', '龍': '龙', '鳳': '凤', '飛': '飞', '戰': '战',
	'鬥': '斗', '騎': '骑', '馬': '马', '車': '车', '機': '机', '靈': '灵', '異': '异',
	'紀': '纪', '錄': '录', '傳': '传', '說': '说', '進': '进', '擊': '击', '國': '国',
	'語': '语', '粵': '粤', '東': '东', '寶': '宝', '夢': '梦', '時': '时', '間': '间',
	'學': '学', '園': '园', '會': '会', '員': '员', '話': '话', '電': '电', '視': '视',
	'劇': '剧', '場': '场', '無': '无', '雙': '双', '聲': '声', '門': '门', '氣': '气',
	'運': '运', '動': '动', '暫': '暂', '職': '职', '業': '业', '級': '级', '惡': '恶',
	'總': '总', '結': '结', '終': '终', '記': '记', '憶': '忆', '戀': '恋', '愛': '爱',
	'詩': '诗', '誰': '谁', '為': '为', '於': '于', '與': '与', '從': '从', '來': '来',
	'這': '这', '個': '个', '們': '们', '裡': '里', '後': '后', '開': '开', '關': '关',
	'長': '长', '風': '风', '雲': '云', '頭': '头', '畫': '画', '聖': '圣', '闘': '斗',
	'輝': '辉', '導': '导', '師': '师', '隨': '随', '轉': '转', '變': '变',
	'對': '对', '應': '应', '數': '数', '據': '据', '網': '网', '線': '线',
	'頻': '频', '獨': '独', '貓': '猫', '宮': '宫', '偵': '侦', '謎': '谜',
}

func normalizeTitle(raw string) string {
	var builder strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		r = unicode.ToLower(r)
		if simplified, ok := titleSimplified[r]; ok {
			r = simplified
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func lcsLength(left, right []rune) int {
	if len(left) == 0 || len(right) == 0 {
		return 0
	}
	previous := make([]int, len(right)+1)
	current := make([]int, len(right)+1)
	for _, l := range left {
		for j, r := range right {
			if l == r {
				current[j+1] = previous[j] + 1
			} else if current[j] > previous[j+1] {
				current[j+1] = current[j]
			} else {
				current[j+1] = previous[j+1]
			}
		}
		previous, current = current, previous
		for i := range current {
			current[i] = 0
		}
	}
	return previous[len(right)]
}

func bigramDice(left, right []rune) float64 {
	if len(left) < 2 || len(right) < 2 {
		return 0
	}
	counts := make(map[string]int, len(left)-1)
	for i := 0; i < len(left)-1; i++ {
		counts[string(left[i:i+2])]++
	}
	common := 0
	for i := 0; i < len(right)-1; i++ {
		key := string(right[i : i+2])
		if counts[key] > 0 {
			counts[key]--
			common++
		}
	}
	return 2 * float64(common) / float64(len(left)+len(right)-2)
}

func titleSimilarity(left, right string) float64 {
	if left == "" || right == "" {
		return 0
	}
	if left == right {
		return 1
	}
	leftRunes := []rune(left)
	rightRunes := []rune(right)
	if strings.Contains(left, right) || strings.Contains(right, left) {
		shorter := min(len(leftRunes), len(rightRunes))
		longer := max(len(leftRunes), len(rightRunes))
		return 0.62 + 0.2*float64(shorter)/float64(longer)
	}
	lcsRatio := float64(lcsLength(leftRunes, rightRunes)) / float64(max(len(leftRunes), len(rightRunes)))
	return math.Max(lcsRatio, bigramDice(leftRunes, rightRunes))
}

func canonicalTitleVariant(normalized string) string {
	if normalized == "" {
		return ""
	}
	variant := normalizedSeasonPattern.ReplaceAllString(normalized, "")
	for {
		next := normalizedEditionPattern.ReplaceAllString(variant, "")
		if next == variant {
			break
		}
		variant = next
	}
	return variant
}

func parseSeasonToken(token string) int {
	if value, err := strconv.Atoi(token); err == nil && value > 0 {
		return value
	}
	digits := map[rune]int{
		'一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5,
		'六': 6, '七': 7, '八': 8, '九': 9, '十': 10, '百': 100,
	}
	total, current := 0, 0
	for _, r := range token {
		value, ok := digits[r]
		if !ok {
			return 0
		}
		switch r {
		case '百':
			if current == 0 {
				current = 1
			}
			total += current * value
			current = 0
		case '十':
			if current == 0 {
				current = 1
			}
			total += current * value
			current = 0
		default:
			current = value
		}
	}
	return total + current
}

func titleSeasonNumber(raw string) int {
	text := strings.ToLower(strings.TrimSpace(raw))
	if match := seasonChinesePattern.FindStringSubmatch(text); len(match) > 1 {
		return parseSeasonToken(match[1])
	}
	if match := seasonEnglishPattern.FindStringSubmatch(text); len(match) > 1 {
		token := match[1]
		if token == "" && len(match) > 2 {
			token = match[2]
		}
		if value, err := strconv.Atoi(token); err == nil && value > 0 {
			return value
		}
	}
	return 0
}

func workSeasonNumber(work catalogWorkLookup) int {
	titles := append([]string{work.Title, work.OriginalTitle}, splitWorkAliases(work.Aliases)...)
	titles = append(titles, decodeWorkLookupNames(work.LookupNames)...)
	for _, raw := range titles {
		if season := titleSeasonNumber(raw); season > 0 {
			return season
		}
	}
	return 0
}

func cmsVideoSeasonNumber(video macCMSVideo) int {
	for _, raw := range []string{video.Name.String(), video.En.String(), video.Sub.String()} {
		if season := titleSeasonNumber(raw); season > 0 {
			return season
		}
	}
	return 0
}

func cmsTypeContentKind(raw string) cmsContentKind {
	name := strings.ToLower(strings.Join(strings.Fields(raw), ""))
	if name == "" {
		return cmsContentUnknown
	}
	if strings.Contains(name, "动漫") || strings.Contains(name, "番剧") || strings.Contains(name, "综艺") ||
		(strings.Contains(name, "剧") && !strings.Contains(name, "片")) {
		return cmsContentSeries
	}
	if strings.Contains(name, "电影") || strings.HasSuffix(name, "片") || strings.Contains(name, "纪录") {
		return cmsContentMovie
	}
	return cmsContentUnknown
}

func cmsTypeLooksLikeAnime(raw string) bool {
	name := strings.ToLower(strings.Join(strings.Fields(raw), ""))
	return strings.Contains(name, "动漫") || strings.Contains(name, "番剧") || strings.Contains(name, "动画")
}

func cmsRemarksLookLikeMovie(raw string) bool {
	text := strings.ToLower(strings.TrimSpace(raw))
	if text == "" || cmsEpisodeRemarksPattern.MatchString(text) {
		return false
	}
	for _, marker := range []string{
		"正片", "hd", "bd", "1080", "720", "高清", "超清", "蓝光",
		"国语", "粤语", "日语", "普通话", "原声", "中字", "双字", "抢先", "tc", "ts",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func cmsEpisodeLooksLikeMovieVersion(name string) bool {
	text := strings.ToLower(strings.TrimSpace(name))
	if text == "" || cmsEpisodeRemarksPattern.MatchString(text) {
		return false
	}
	return cmsRemarksLookLikeMovie(text)
}

func cmsAllEpisodesLookLikeMovieVersions(lines []macCMSLine) bool {
	count := 0
	for _, line := range lines {
		for _, episode := range line.Episodes {
			if !cmsEpisodeLooksLikeMovieVersion(episode.Name) {
				return false
			}
			count++
		}
	}
	return count > 0
}

func cmsVideoContentKind(video macCMSVideo) cmsContentKind {
	rawType := video.TypeName.String()
	typeKind := cmsTypeContentKind(rawType)
	if typeKind == cmsContentMovie {
		return cmsContentMovie
	}
	for _, raw := range []string{video.Name.String(), video.En.String(), video.Sub.String()} {
		normalized := normalizeTitle(raw)
		if normalized == "" {
			continue
		}
		for _, marker := range []string{"电视剧", "连续剧", "电视版", "剧集版", "动画剧集"} {
			if strings.Contains(normalized, marker) {
				return cmsContentSeries
			}
		}
		if titleSeasonNumber(raw) > 0 {
			return cmsContentSeries
		}
		for _, marker := range []string{"剧场版", "电影版", "大电影", "映画", "themovie", "movie", "film", "gekijouban"} {
			if strings.Contains(normalized, marker) {
				return cmsContentMovie
			}
		}
	}
	if typeKind == cmsContentSeries && !cmsTypeLooksLikeAnime(rawType) {
		return cmsContentSeries
	}
	if cmsEpisodeRemarksPattern.MatchString(video.Remarks.String()) {
		return cmsContentSeries
	}
	lines := parseMacCMSLines(video)
	maxEpisodes := 0
	for _, line := range lines {
		if len(line.Episodes) > maxEpisodes {
			maxEpisodes = len(line.Episodes)
		}
	}
	if cmsAllEpisodesLookLikeMovieVersions(lines) && cmsRemarksLookLikeMovie(video.Remarks.String()) {
		return cmsContentMovie
	}
	if maxEpisodes > 1 {
		return cmsContentSeries
	}
	if typeKind == cmsContentSeries {
		if cmsRemarksLookLikeMovie(video.Remarks.String()) {
			return cmsContentMovie
		}
		return cmsContentSeries
	}
	if cmsRemarksLookLikeMovie(video.Remarks.String()) &&
		strings.ContainsAny(video.Name.String(), ":：") {
		return cmsContentMovie
	}
	return cmsContentUnknown
}

func catalogWorkContentKind(work catalogWorkLookup) cmsContentKind {
	switch strings.ToLower(strings.TrimSpace(work.Type)) {
	case "movie":
		return cmsContentMovie
	case "tv":
		return cmsContentSeries
	}
	if strings.EqualFold(strings.TrimSpace(work.Type), "anime") {
		switch strings.ToLower(strings.TrimSpace(work.Format)) {
		case "movie":
			return cmsContentMovie
		case "tv", "tv_short":
			return cmsContentSeries
		}
	}
	titles := append([]string{work.Title, work.OriginalTitle}, splitWorkAliases(work.Aliases)...)
	titles = append(titles, decodeWorkLookupNames(work.LookupNames)...)
	for _, raw := range titles {
		normalized := normalizeTitle(raw)
		for _, marker := range []string{"剧场版", "电影版", "大电影", "映画", "themovie", "movie", "film", "gekijouban"} {
			if normalized != "" && strings.Contains(normalized, marker) {
				return cmsContentMovie
			}
		}
	}
	for _, raw := range titles {
		if titleSeasonNumber(raw) > 0 {
			return cmsContentSeries
		}
	}
	if work.EpisodeCount > 1 {
		return cmsContentSeries
	}
	if work.EpisodeCount == 1 {
		return cmsContentMovie
	}
	overview := normalizeTitle(work.Overview)
	for _, marker := range []string{"电视动画", "电视版", "tv动画", "动画剧集", "连续剧", "每集", "连载", "番剧"} {
		if strings.Contains(overview, marker) {
			return cmsContentSeries
		}
	}
	for _, marker := range []string{"剧场版", "电影版", "大电影", "映画", "themovie", "movie", "gekijouban"} {
		if strings.Contains(overview, marker) {
			return cmsContentMovie
		}
	}
	return cmsContentUnknown
}

func leadingYear(raw string) int {
	digits := make([]rune, 0, 4)
	for _, r := range raw {
		if unicode.IsDigit(r) {
			digits = append(digits, r)
			if len(digits) == 4 {
				value, err := strconv.Atoi(string(digits))
				if err == nil && value >= 1900 && value <= 2200 {
					return value
				}
				return 0
			}
		} else if len(digits) > 0 {
			return 0
		}
	}
	return 0
}

func cmsVideoNames(video macCMSVideo) []string {
	names := make([]string, 0, 5)
	seen := map[string]struct{}{}
	add := func(raw string) {
		normalized := normalizeTitle(raw)
		if normalized == "" {
			return
		}
		for _, candidate := range []string{normalized, canonicalTitleVariant(normalized)} {
			if candidate == "" {
				continue
			}
			if _, ok := seen[candidate]; ok {
				continue
			}
			seen[candidate] = struct{}{}
			names = append(names, candidate)
		}
	}
	add(video.Name.String())
	add(video.En.String())
	for _, token := range splitWorkAliases(video.Sub.String()) {
		add(token)
	}
	return names
}

func catalogWorkNames(work catalogWorkLookup) []string {
	names := make([]string, 0, 5)
	seen := map[string]struct{}{}
	add := func(raw string) {
		normalized := normalizeTitle(raw)
		if normalized == "" {
			return
		}
		for _, candidate := range []string{normalized, canonicalTitleVariant(normalized)} {
			if candidate == "" {
				continue
			}
			if _, ok := seen[candidate]; ok {
				continue
			}
			seen[candidate] = struct{}{}
			names = append(names, candidate)
		}
	}
	add(work.Title)
	add(work.OriginalTitle)
	for _, name := range decodeWorkLookupNames(work.LookupNames) {
		add(name)
	}
	for _, alias := range splitWorkAliases(work.Aliases) {
		add(alias)
	}
	return names
}

func scoreCMSVideo(video macCMSVideo, work catalogWorkLookup, workNames []string) float64 {
	videoNames := cmsVideoNames(video)
	score := 0.0
	for _, videoName := range videoNames {
		for _, workName := range workNames {
			if similarity := titleSimilarity(workName, videoName); similarity > score {
				score = similarity
			}
		}
	}
	if score == 0 {
		return 0
	}
	workKind := catalogWorkContentKind(work)
	videoKind := cmsVideoContentKind(video)
	if workKind != cmsContentUnknown && videoKind != cmsContentUnknown && workKind != videoKind {
		return 0
	}
	if workSeason := workSeasonNumber(work); workSeason > 0 {
		if videoSeason := cmsVideoSeasonNumber(video); videoSeason > 0 && videoSeason != workSeason {
			return 0
		}
	}
	videoYear := leadingYear(video.Year.String())
	if work.ReleaseYear > 0 && videoYear > 0 {
		yearDiff := absInt(work.ReleaseYear - videoYear)
		switch {
		case yearDiff == 0:
			score += 0.08
		case yearDiff == 1:
			score += 0.02
		case yearDiff <= 3 && videoKind == cmsContentSeries && workKind != cmsContentMovie:
			score -= 0.04
		default:
			return 0
		}
	}
	return math.Max(0, math.Min(1, math.Round(score*10000)/10000))
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func rankedWorkMatches(videos []macCMSVideo, work catalogWorkLookup) []WorkPlaybackMatch {
	workNames := catalogWorkNames(work)
	bestByID := make(map[string]WorkPlaybackMatch, len(videos))
	for _, video := range videos {
		vodID := strings.TrimSpace(video.ID.String())
		if !cmsVodIDPattern.MatchString(vodID) {
			continue
		}
		title := strings.TrimSpace(video.Name.String())
		if title == "" {
			continue
		}
		score := scoreCMSVideo(video, work, workNames)
		if current, ok := bestByID[vodID]; ok && current.Score >= score {
			continue
		}
		bestByID[vodID] = WorkPlaybackMatch{
			VodID: vodID, Title: truncateRunes(title, 200),
			TypeName: truncateRunes(strings.TrimSpace(video.TypeName.String()), 100),
			Year:     strings.TrimSpace(video.Year.String()),
			CoverURL: normalizeCMSCover(video.Pic.String()),
			Remarks:  truncateRunes(strings.TrimSpace(video.Remarks.String()), 100), Score: score,
		}
	}
	ranked := make([]WorkPlaybackMatch, 0, len(bestByID))
	for _, match := range bestByID {
		if match.Score >= workMatchCandidateScore {
			ranked = append(ranked, match)
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		if len(ranked[i].Title) != len(ranked[j].Title) {
			return len(ranked[i].Title) < len(ranked[j].Title)
		}
		return ranked[i].VodID < ranked[j].VodID
	})
	return ranked
}

func classifyWorkMatches(ranked []WorkPlaybackMatch) (string, *WorkPlaybackMatch, []WorkPlaybackMatch) {
	if len(ranked) == 0 {
		return workPlaybackUnmatched, nil, []WorkPlaybackMatch{}
	}
	kept := ranked
	if len(kept) > maxWorkMatchCandidates {
		kept = kept[:maxWorkMatchCandidates]
	}
	best := kept[0]
	if best.Score >= workMatchStrongScore && (len(kept) == 1 || best.Score-kept[1].Score >= workMatchStrongGap) {
		matched := best
		return workPlaybackMatched, &matched, kept
	}
	return workPlaybackAmbiguous, nil, kept
}

func faultMessage(err error, fallback string) string {
	if fault, ok := asFault(err); ok && fault.Message != "" {
		return fault.Message
	}
	return fallback
}

func (s *Service) confirmedWorkMatch(ctx context.Context, viewer string, source playbackdb.PlaybackCmsSource, work catalogWorkLookup) (WorkPlaybackMatch, bool) {
	if s.q == nil || viewer == "" || !validUUID(viewer) {
		return WorkPlaybackMatch{}, false
	}
	confirmation, err := s.q.GetCMSConfirmation(ctx, playbackdb.GetCMSConfirmationParams{
		UserID: viewer, WorkID: work.ID, CmsSourceID: source.ID,
	})
	if err != nil {
		return WorkPlaybackMatch{}, false
	}
	video, err := s.fetchCMSItemVideo(ctx, source, confirmation.VodID)
	if err != nil {
		return WorkPlaybackMatch{}, false
	}
	ranked := rankedWorkMatches([]macCMSVideo{video}, work)
	if len(ranked) == 0 {
		return WorkPlaybackMatch{}, false
	}
	return ranked[0], true
}

func (s *Service) matchWorkSource(ctx context.Context, viewer string, source playbackdb.PlaybackCmsSource, work catalogWorkLookup, keywords []string) WorkPlaybackSourceOption {
	option := WorkPlaybackSourceOption{
		SourceID: source.ID, SourceName: source.Name, Priority: source.Priority,
		HealthStatus: source.HealthStatus, Candidates: []WorkPlaybackMatch{},
	}
	if match, ok := s.confirmedWorkMatch(ctx, viewer, source, work); ok {
		option.Status = workPlaybackMatched
		option.Matched = &match
		option.Candidates = []WorkPlaybackMatch{match}
		option.Confirmed = true
		option.Message = "沿用你上次确认的片源；如名称有变化，可在下方重新选择。"
		return option
	}
	seen := make(map[string]macCMSVideo)
	successes := 0
	firstError := ""
	for _, keyword := range keywords {
		response, err := s.fetchCachedCMS(ctx, source, url.Values{
			"ac": {"videolist"}, "wd": {keyword}, "pg": {"1"},
		})
		if err != nil {
			if firstError == "" {
				firstError = faultMessage(err, "数据源暂时不可用。")
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		successes++
		for _, video := range response.List {
			vodID := strings.TrimSpace(video.ID.String())
			if !cmsVodIDPattern.MatchString(vodID) {
				continue
			}
			if _, ok := seen[vodID]; !ok {
				seen[vodID] = video
			}
		}
		ranked := rankedWorkMatches(mapValues(seen), work)
		if len(ranked) > 0 && ranked[0].Score >= 0.95 {
			break
		}
	}
	if len(seen) == 0 && successes == 0 {
		option.Status = workPlaybackUnavailable
		option.Message = firstError
		if option.Message == "" {
			option.Message = "数据源暂时不可用。"
		}
		return option
	}
	status, matched, candidates := classifyWorkMatches(rankedWorkMatches(mapValues(seen), work))
	option.Status = status
	option.Matched = matched
	option.Candidates = candidates
	switch status {
	case workPlaybackAmbiguous:
		option.Message = "数据源内找到多个相近结果，请确认要使用的片源。"
	case workPlaybackUnmatched:
		option.Message = "数据源中未找到匹配此作品的片源。"
	}
	return option
}

func mapValues(values map[string]macCMSVideo) []macCMSVideo {
	items := make([]macCMSVideo, 0, len(values))
	for _, value := range values {
		items = append(items, value)
	}
	return items
}

func (s *Service) WorkPlaybackOptions(ctx context.Context, viewer, workID string) (WorkPlaybackOptions, error) {
	result := WorkPlaybackOptions{WorkID: workID, Sources: []WorkPlaybackSourceOption{}}
	work, err := s.loadCatalogWork(ctx, workID)
	if err != nil {
		return result, err
	}
	sources, err := s.q.ListEnabledCMSSources(ctx)
	if err != nil {
		return result, err
	}
	if len(sources) == 0 {
		return result, nil
	}
	keywords := workSearchKeywords(work)
	result.Sources = make([]WorkPlaybackSourceOption, len(sources))
	sem := make(chan struct{}, workSourceSearchConcurrency)
	var wait sync.WaitGroup
	for index, source := range sources {
		wait.Add(1)
		go func(index int, source playbackdb.PlaybackCmsSource) {
			defer wait.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			sourceCtx, cancel := context.WithTimeout(ctx, workSourceLookupTimeout)
			defer cancel()
			result.Sources[index] = s.matchWorkSource(sourceCtx, viewer, source, work, keywords)
		}(index, source)
	}
	wait.Wait()
	if err := ctx.Err(); err != nil {
		return WorkPlaybackOptions{WorkID: workID, Sources: []WorkPlaybackSourceOption{}}, err
	}
	for index := range result.Sources {
		if result.Sources[index].Status == "" {
			result.Sources[index] = WorkPlaybackSourceOption{
				SourceID: sources[index].ID, SourceName: sources[index].Name, Priority: sources[index].Priority,
				HealthStatus: sources[index].HealthStatus, Status: workPlaybackUnavailable,
				Message: "数据源查询超时，请稍后重试。", Candidates: []WorkPlaybackMatch{},
			}
		}
	}
	return result, nil
}

func (s *Service) fetchCMSItemVideo(ctx context.Context, source playbackdb.PlaybackCmsSource, vodID string) (macCMSVideo, error) {
	vodID = strings.TrimSpace(vodID)
	if !cmsVodIDPattern.MatchString(vodID) {
		return macCMSVideo{}, sourceFault("PLAYBACK_CMS_INPUT", "CMS 片源标识无效", 400)
	}
	response, err := s.fetchCachedCMS(ctx, source, url.Values{"ac": {"videolist"}, "ids": {vodID}})
	if err != nil {
		return macCMSVideo{}, err
	}
	video, ok := pickCMSVideo(response.List, vodID)
	if !ok {
		return macCMSVideo{}, sourceFault("PLAYBACK_CMS_EMPTY", "CMS 中未找到该片源", 404)
	}
	return video, nil
}

func (s *Service) WorkPlaybackSourceDetail(ctx context.Context, workID, sourceID, vodID string) (WorkPlaybackSourceDetail, error) {
	work, err := s.loadCatalogWork(ctx, workID)
	if err != nil {
		return WorkPlaybackSourceDetail{}, err
	}
	source, err := s.cmsSourceForRequest(ctx, sourceID, false)
	if err != nil {
		return WorkPlaybackSourceDetail{}, err
	}
	video, err := s.fetchCMSItemVideo(ctx, source, vodID)
	if err != nil {
		return WorkPlaybackSourceDetail{}, err
	}
	if _, err := ensureWorkVideoMatches(work, video); err != nil {
		return WorkPlaybackSourceDetail{}, err
	}
	item := cmsItemFromVideo(video, source)
	episodeCount := 0
	for _, line := range item.Lines {
		if line.EpisodeCount > episodeCount {
			episodeCount = line.EpisodeCount
		}
	}
	return WorkPlaybackSourceDetail{
		SourceID: source.ID, SourceName: source.Name, VodID: strings.TrimSpace(vodID),
		Work: item.Work, Lines: item.Lines, EpisodeCount: episodeCount,
	}, nil
}

func ensureWorkVideoMatches(work catalogWorkLookup, video macCMSVideo) (WorkPlaybackMatch, error) {
	ranked := rankedWorkMatches([]macCMSVideo{video}, work)
	if len(ranked) == 0 {
		return WorkPlaybackMatch{}, sourceFault(
			"PLAYBACK_CMS_MISMATCH",
			"该 CMS 片源的名称与当前作品差异过大，请返回重新选择匹配结果",
			422,
		)
	}
	return ranked[0], nil
}

func (s *Service) ConfirmWorkPlayback(ctx context.Context, viewer, workID, sourceID, vodID string) (WorkPlaybackMatch, error) {
	if !validUUID(viewer) {
		return WorkPlaybackMatch{}, sourceFault("UNAUTHENTICATED", "请先登录", 401)
	}
	work, err := s.loadCatalogWork(ctx, workID)
	if err != nil {
		return WorkPlaybackMatch{}, err
	}
	source, err := s.cmsSourceForRequest(ctx, sourceID, false)
	if err != nil {
		return WorkPlaybackMatch{}, err
	}
	video, err := s.fetchCMSItemVideo(ctx, source, vodID)
	if err != nil {
		return WorkPlaybackMatch{}, err
	}
	match, err := ensureWorkVideoMatches(work, video)
	if err != nil {
		return WorkPlaybackMatch{}, err
	}
	now := s.nowMS()
	if err := s.q.UpsertCMSConfirmation(ctx, playbackdb.UpsertCMSConfirmationParams{
		UserID: viewer, WorkID: work.ID, CmsSourceID: source.ID, VodID: strings.TrimSpace(vodID),
		CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return WorkPlaybackMatch{}, err
	}
	return match, nil
}

func (s *Service) ResetWorkPlaybackConfirmation(ctx context.Context, viewer, workID, sourceID string) error {
	if !validUUID(viewer) {
		return sourceFault("UNAUTHENTICATED", "请先登录", 401)
	}
	work, err := s.loadCatalogWork(ctx, workID)
	if err != nil {
		return err
	}
	source, err := s.cmsSourceForRequest(ctx, sourceID, false)
	if err != nil {
		return err
	}
	return s.q.DeleteCMSConfirmation(ctx, playbackdb.DeleteCMSConfirmationParams{
		UserID: viewer, WorkID: work.ID, CmsSourceID: source.ID,
	})
}

func gatherCMSCandidatesWithFallback(lines []macCMSLine, lineName string, episodeIndex int) []cmsCandidate {
	ordered := lines
	if lineName != "" {
		ordered = make([]macCMSLine, 0, len(lines))
		fallback := make([]macCMSLine, 0, len(lines))
		for _, line := range lines {
			if line.Name == lineName {
				ordered = append(ordered, line)
			} else {
				fallback = append(fallback, line)
			}
		}
		ordered = append(ordered, fallback...)
	}
	candidates := make([]cmsCandidate, 0, maxCMSLinesPerEpisode)
	seen := map[string]struct{}{}
	for index, line := range ordered {
		if episodeIndex < 0 || episodeIndex >= len(line.Episodes) {
			continue
		}
		rawURL := line.Episodes[episodeIndex].URL
		if _, ok := seen[rawURL]; ok {
			continue
		}
		seen[rawURL] = struct{}{}
		candidates = append(candidates, cmsCandidate{
			lineName: line.Name, rawURL: rawURL, priority: int32((index + 1) * 10),
		})
		if len(candidates) >= maxCMSLinesPerEpisode {
			break
		}
	}
	return candidates
}

func cmsDynamicEntryKey(workID, sourceID, vodID string, episodeIndex int, lineName string) string {
	raw := strings.Join([]string{workID, sourceID, vodID, strconv.Itoa(episodeIndex), lineName}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func validateDynamicPlaybackInput(in DynamicPlaybackInput) (DynamicPlaybackInput, int, string, error) {
	in.SourceID = strings.TrimSpace(in.SourceID)
	in.VodID = strings.TrimSpace(in.VodID)
	in.LineName = strings.TrimSpace(in.LineName)
	if in.EpisodeIndex == nil || *in.EpisodeIndex < 0 || *in.EpisodeIndex > maxDynamicEpisodeIndex {
		return in, 0, "", sourceFault("PLAYBACK_EPISODE_INVALID", "请选择有效的剧集", 400)
	}
	if !cmsVodIDPattern.MatchString(in.VodID) {
		return in, 0, "", sourceFault("PLAYBACK_CMS_INPUT", "CMS 片源标识无效", 400)
	}
	if in.LineName != "" && (utf8.RuneCountInString(in.LineName) > 64 || strings.ContainsAny(in.LineName, "\r\n")) {
		return in, 0, "", sourceFault("PLAYBACK_CMS_INPUT", "播放线路标识无效", 400)
	}
	return in, *in.EpisodeIndex, in.LineName, nil
}

func hasCMSCustomLine(lines []macCMSLine, lineName string) bool {
	if lineName == "" {
		return true
	}
	for _, line := range lines {
		if line.Name == lineName {
			return true
		}
	}
	return false
}

func (s *Service) PrepareWorkPlayback(ctx context.Context, actor, workID string, in DynamicPlaybackInput) (DynamicPlaybackResult, error) {
	in, episodeIndex, lineName, err := validateDynamicPlaybackInput(in)
	if err != nil {
		return DynamicPlaybackResult{}, err
	}
	work, err := s.loadCatalogWork(ctx, workID)
	if err != nil {
		return DynamicPlaybackResult{}, err
	}
	source, err := s.cmsSourceForRequest(ctx, in.SourceID, false)
	if err != nil {
		return DynamicPlaybackResult{}, err
	}
	video, err := s.fetchCMSItemVideo(ctx, source, in.VodID)
	if err != nil {
		return DynamicPlaybackResult{}, err
	}
	if _, err := ensureWorkVideoMatches(work, video); err != nil {
		return DynamicPlaybackResult{}, err
	}
	lines := parseMacCMSLines(video)
	if len(lines) == 0 {
		return DynamicPlaybackResult{}, sourceFault("PLAYBACK_CMS_EMPTY", "该片源没有可解析的播放线路", 422)
	}
	if !hasCMSCustomLine(lines, lineName) {
		return DynamicPlaybackResult{}, sourceFault("PLAYBACK_LINE_NOT_FOUND", "所选播放线路不存在，请刷新后重试", 422)
	}
	candidates := gatherCMSCandidatesWithFallback(lines, lineName, episodeIndex)
	if len(candidates) == 0 {
		return DynamicPlaybackResult{}, sourceFault("PLAYBACK_CMS_EPISODE_UNAVAILABLE", "该集没有可播放的候选线路", 422)
	}
	episodeName := cmsEpisodeName(lines, lineName, episodeIndex)
	originLineName := lineName
	if originLineName == "" {
		originLineName = lines[0].Name
	}
	entryKey := cmsDynamicEntryKey(workID, source.ID, in.VodID, episodeIndex, lineName)
	lock := s.cmsDynamicLock(entryKey)
	lock.Lock()
	defer lock.Unlock()

	existingID, err := s.q.GetCMSDynamicResource(ctx, entryKey)
	if err == nil {
		detail, ensureErr := s.ensureDynamicResource(ctx, source, existingID, candidates)
		if ensureErr != nil {
			return DynamicPlaybackResult{}, ensureErr
		}
		if err := s.recordCMSOrigin(ctx, work, source, detail.ID, in.VodID, episodeIndex, episodeName, originLineName); err != nil {
			return DynamicPlaybackResult{}, err
		}
		return dynamicPlaybackResult(detail, source, lineName, episodeIndex, episodeName), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return DynamicPlaybackResult{}, err
	}

	now := s.nowMS()
	resourceID := newID()
	maxEpisodes := cmsMaxEpisodes(lines, "")
	createdBy := sql.NullString{String: actor, Valid: validUUID(actor)}
	if err := s.q.CreateResource(ctx, playbackdb.CreateResourceParams{
		ID: resourceID, Kind: "external", Title: cmsResourceTitle(work.Title, episodeName, maxEpisodes <= 1),
		Description: truncateRunes(cleanCMSHTML(video.Content.String()), 5000),
		CoverUrl:    normalizeCMSCover(video.Pic.String()), DurationMs: 0, Status: "probing",
		Visibility: "public", RightsStatus: "verified", Attribution: truncateRunes(source.Name, 500),
		SourcePageUrl: cmsSourcePageURL(source.BaseUrl), CreatedByUserID: createdBy,
		CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return DynamicPlaybackResult{}, err
	}
	cleanup := func() {
		_ = s.q.DeleteExternalResource(context.WithoutCancel(ctx), resourceID)
	}
	if err := s.q.CreateCMSImport(ctx, playbackdb.CreateCMSImportParams{
		ResourceID: resourceID, CmsSourceID: source.ID, VodID: in.VodID,
		EpisodeIndex: int32(episodeIndex), CreatedAtMs: now,
	}); err != nil {
		cleanup()
		return DynamicPlaybackResult{}, err
	}
	rows, err := s.q.CreateCMSDynamicResource(ctx, playbackdb.CreateCMSDynamicResourceParams{
		EntryKey: entryKey, WorkID: workID, CmsSourceID: source.ID, VodID: in.VodID,
		EpisodeIndex: int32(episodeIndex), LineName: lineName, ResourceID: resourceID,
		CreatedAtMs: now, UpdatedAtMs: now,
	})
	if err != nil {
		cleanup()
		return DynamicPlaybackResult{}, err
	}
	if rows == 0 {
		cleanup()
		existingID, getErr := s.q.GetCMSDynamicResource(context.WithoutCancel(ctx), entryKey)
		if getErr != nil {
			return DynamicPlaybackResult{}, getErr
		}
		detail, ensureErr := s.ensureDynamicResource(ctx, source, existingID, candidates)
		if ensureErr != nil {
			return DynamicPlaybackResult{}, ensureErr
		}
		if err := s.recordCMSOrigin(ctx, work, source, detail.ID, in.VodID, episodeIndex, episodeName, originLineName); err != nil {
			return DynamicPlaybackResult{}, err
		}
		return dynamicPlaybackResult(detail, source, lineName, episodeIndex, episodeName), nil
	}
	detail, err := s.ensureDynamicResource(ctx, source, resourceID, candidates)
	if err != nil {
		return DynamicPlaybackResult{}, err
	}
	if err := s.recordCMSOrigin(ctx, work, source, detail.ID, in.VodID, episodeIndex, episodeName, originLineName); err != nil {
		return DynamicPlaybackResult{}, err
	}
	return dynamicPlaybackResult(detail, source, lineName, episodeIndex, episodeName), nil
}

func (s *Service) ensureDynamicResource(ctx context.Context, source playbackdb.PlaybackCmsSource, resourceID string, candidates []cmsCandidate) (ResourceDetail, error) {
	resource, err := s.q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return ResourceDetail{}, errNotFound
	}
	if err != nil {
		return ResourceDetail{}, err
	}
	if resource.Status == "ready" || resource.Status == "degraded" {
		return s.AdminDetail(ctx, resourceID)
	}
	usable, failures, err := s.attachDynamicCandidateSources(ctx, source, resourceID, candidates)
	if err != nil {
		return ResourceDetail{}, err
	}
	if usable == 0 {
		_ = s.q.SetResourceStatus(ctx, playbackdb.SetResourceStatusParams{
			Status: "unavailable", UpdatedAtMs: s.nowMS(), ID: resourceID,
		})
		message := "没有可用播放线路"
		if len(failures) > 0 {
			message += "：" + truncateRunes(strings.Join(failures, "；"), 700)
		}
		return ResourceDetail{}, sourceFault("PLAYBACK_CMS_SOURCE_UNAVAILABLE", message, 422)
	}
	return s.AdminDetail(ctx, resourceID)
}

func (s *Service) attachDynamicCandidateSources(ctx context.Context, source playbackdb.PlaybackCmsSource, resourceID string, candidates []cmsCandidate) (int, []string, error) {
	policy, err := s.newCMSHostPolicy(ctx, source)
	if err != nil {
		return 0, nil, err
	}
	verifyHost := func(host string) bool { return policy.Allows(ctx, host) }
	usable := 0
	failures := make([]string, 0, len(candidates))
	seenFailures := map[string]struct{}{}
	addFailure := func(lineName, detail string) {
		lineName = strings.TrimSpace(lineName)
		if lineName == "" {
			lineName = "线路"
		}
		lineName = truncateRunes(lineName, 24)
		detail = truncateRunes(strings.TrimSpace(detail), 180)
		if detail == "" {
			return
		}
		entry := lineName + "：" + detail
		if _, ok := seenFailures[entry]; ok {
			return
		}
		seenFailures[entry] = struct{}{}
		if len(failures) < maxCMSLinesPerEpisode {
			failures = append(failures, entry)
		}
	}
	seenHashes := map[string]struct{}{}
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return usable, failures, err
		}
		locator, delivery, err := s.resolveCMSCandidate(ctx, candidate.rawURL, verifyHost)
		if err != nil {
			addFailure(candidate.lineName, faultMessage(err, err.Error()))
			continue
		}
		if len(locator) > 1024 {
			addFailure(candidate.lineName, "播放地址过长")
			continue
		}
		locatorHash := hashLocator(locator)
		if _, ok := seenHashes[locatorHash]; ok {
			continue
		}
		seenHashes[locatorHash] = struct{}{}

		src, getErr := s.q.SourceByHash(ctx, playbackdb.SourceByHashParams{
			ResourceID: resourceID, LocatorHash: locatorHash,
		})
		var sourceID string
		if getErr == nil {
			if src.Status == "blocked" {
				addFailure(candidate.lineName, "该线路已被禁用")
				continue
			}
			if src.Status == "ready" || src.Status == "degraded" {
				usable++
				continue
			}
			sourceID = src.ID
		} else if errors.Is(getErr, sql.ErrNoRows) {
			sourceID = newID()
			variant := truncateRunes(candidate.lineName, 64)
			if variant == "" {
				variant = "default"
			}
			if err := s.q.CreateSource(ctx, playbackdb.CreateSourceParams{
				ID: sourceID, ResourceID: resourceID, Provider: "maccms",
				Delivery: delivery, LocatorType: "url", Locator: locator,
				LocatorHash: locatorHash, VariantLabel: variant, Status: "candidate",
				Priority: candidate.priority, CreatedAtMs: s.nowMS(), UpdatedAtMs: s.nowMS(),
			}); err != nil {
				return usable, failures, err
			}
		} else {
			return usable, failures, getErr
		}
		info, probeErr := s.probeSource(ctx, resourceID, sourceID)
		if probeErr != nil && ctx.Err() != nil {
			return usable, failures, ctx.Err()
		}
		if info.Status == "ready" || info.Status == "degraded" {
			usable++
		} else if probeErr != nil {
			addFailure(candidate.lineName, faultMessage(probeErr, probeErr.Error()))
		} else {
			addFailure(candidate.lineName, "线路未通过探测")
		}
	}
	if usable == 0 && len(failures) == 0 {
		failures = append(failures, "候选线路均未通过探测")
	}
	return usable, failures, nil
}

func dynamicPlaybackResult(detail ResourceDetail, source playbackdb.PlaybackCmsSource, lineName string, episodeIndex int, episodeName string) DynamicPlaybackResult {
	return DynamicPlaybackResult{
		Resource: detail.ResourceInfo, SourceID: source.ID, SourceName: source.Name,
		LineName: lineName, EpisodeIndex: episodeIndex, EpisodeName: episodeName,
	}
}
