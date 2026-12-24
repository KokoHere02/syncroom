package playback

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"syncroom/internal/playback/playbackdb"
)

const (
	cmsResponseLimit      = 8 << 20
	maxCMSImportEpisodes  = 100
	maxCMSLinesPerEpisode = 6
	defaultCMSLabel       = "CMS 采集源"
)

var (
	cmsVodIDPattern = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)
	cmsScriptTag    = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	cmsHTMLTag      = regexp.MustCompile(`(?s)<[^>]*>`)
)

type CMSWork struct {
	ID          string `json:"id"`
	SourceID    string `json:"source_id"`
	SourceName  string `json:"source_name"`
	Title       string `json:"title"`
	CoverURL    string `json:"cover_url,omitempty"`
	Description string `json:"description,omitempty"`
	TypeName    string `json:"type_name,omitempty"`
	Year        string `json:"year,omitempty"`
	Remarks     string `json:"remarks,omitempty"`
}

type CMSEpisode struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	Host     string `json:"host,omitempty"`
	Delivery string `json:"delivery"`
}

type CMSLine struct {
	Name         string       `json:"name"`
	EpisodeCount int          `json:"episode_count"`
	Episodes     []CMSEpisode `json:"episodes"`
}

type CMSItem struct {
	Work  CMSWork   `json:"work"`
	Lines []CMSLine `json:"lines"`
}

type CMSSearchResult struct {
	Configured    bool               `json:"configured"`
	Label         string             `json:"label"`
	Items         []CMSWork          `json:"items"`
	FailedSources []CMSSourceFailure `json:"failed_sources"`
	Page          int                `json:"page"`
	PageCount     int                `json:"page_count"`
	Total         int                `json:"total"`
}

type CMSSourceFailure struct {
	SourceID   string `json:"source_id"`
	SourceName string `json:"source_name"`
	Code       string `json:"code"`
	Message    string `json:"message"`
}

type CMSImportInput struct {
	SourceID       string `json:"source_id"`
	VodID          string `json:"vod_id"`
	LineName       string `json:"line_name,omitempty"`
	EpisodeIndices []int  `json:"episode_indices"`
}

type CMSImportFailure struct {
	EpisodeIndex int    `json:"episode_index"`
	EpisodeName  string `json:"episode_name,omitempty"`
	Message      string `json:"message"`
}

type CMSImportResult struct {
	Items    []ResourceDetail   `json:"items"`
	Failures []CMSImportFailure `json:"failures"`
}

type cmsText string

func (v *cmsText) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		*v = ""
		return nil
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
		*v = cmsText(text)
		return nil
	}
	*v = cmsText(strings.TrimSpace(string(raw)))
	return nil
}

func (v cmsText) String() string { return string(v) }

type cmsInt int

func (v *cmsInt) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		*v = 0
		return nil
	}
	text := string(raw)
	if raw[0] == '"' {
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return err
		}
		text = strings.TrimSpace(decoded)
	}
	number, err := strconv.Atoi(text)
	if err != nil {
		*v = 0
		return nil
	}
	*v = cmsInt(number)
	return nil
}

type macCMSVideo struct {
	ID       cmsText `json:"vod_id"`
	Name     cmsText `json:"vod_name"`
	Sub      cmsText `json:"vod_sub"`
	En       cmsText `json:"vod_en"`
	Pic      cmsText `json:"vod_pic"`
	Content  cmsText `json:"vod_content"`
	PlayFrom cmsText `json:"vod_play_from"`
	PlayURL  cmsText `json:"vod_play_url"`
	TypeName cmsText `json:"type_name"`
	Year     cmsText `json:"vod_year"`
	Remarks  cmsText `json:"vod_remarks"`
}

type macCMSResponse struct {
	Code      cmsInt        `json:"code"`
	Msg       string        `json:"msg"`
	Page      cmsInt        `json:"page"`
	PageCount cmsInt        `json:"pagecount"`
	Total     cmsInt        `json:"total"`
	List      []macCMSVideo `json:"list"`
}

type macCMSEpisode struct {
	Name string
	URL  string
}

type macCMSLine struct {
	Name     string
	Episodes []macCMSEpisode
}

type cmsCandidate struct {
	lineName string
	rawURL   string
	priority int32
}

func cleanCMSHTML(raw string) string {
	text := cmsScriptTag.ReplaceAllString(raw, " ")
	text = cmsHTMLTag.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	return strings.Join(strings.Fields(text), " ")
}

func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}

func normalizeCMSCover(raw string) string {
	cover := strings.TrimSpace(raw)
	if cover == "" {
		return ""
	}
	if strings.HasPrefix(cover, "//") {
		cover = "https:" + cover
	} else if strings.HasPrefix(strings.ToLower(cover), "http://") {
		cover = "https://" + cover[len("http://"):]
	}
	if len(cover) > 1024 || !strings.HasPrefix(strings.ToLower(cover), "https://") {
		return ""
	}
	parsed, err := url.Parse(cover)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return ""
	}
	return cover
}

func cmsWorkFromVideo(video macCMSVideo, source playbackdb.PlaybackCmsSource, descriptionLimit int) CMSWork {
	title := strings.TrimSpace(video.Name.String())
	if title == "" {
		title = "未命名片源"
	}
	return CMSWork{
		ID:          strings.TrimSpace(video.ID.String()),
		SourceID:    source.ID,
		SourceName:  source.Name,
		Title:       truncateRunes(title, 200),
		CoverURL:    normalizeCMSCover(video.Pic.String()),
		Description: truncateRunes(cleanCMSHTML(video.Content.String()), descriptionLimit),
		TypeName:    truncateRunes(strings.TrimSpace(video.TypeName.String()), 100),
		Year:        truncateRunes(strings.TrimSpace(video.Year.String()), 20),
		Remarks:     truncateRunes(strings.TrimSpace(video.Remarks.String()), 100),
	}
}

func parseMacCMSEpisodeGroup(group string) []macCMSEpisode {
	episodes := make([]macCMSEpisode, 0)
	for _, entry := range strings.Split(group, "#") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, rawURL := "正片", entry
		if left, right, ok := strings.Cut(entry, "$"); ok {
			name, rawURL = strings.TrimSpace(left), strings.TrimSpace(right)
		}
		lower := strings.ToLower(rawURL)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
			continue
		}
		if name == "" {
			name = fmt.Sprintf("第%d集", len(episodes)+1)
		}
		episodes = append(episodes, macCMSEpisode{Name: truncateRunes(name, 120), URL: rawURL})
	}
	return episodes
}

func parseMacCMSLines(video macCMSVideo) []macCMSLine {
	fromList := strings.Split(video.PlayFrom.String(), "$$$")
	urlGroups := strings.Split(video.PlayURL.String(), "$$$")
	lines := make([]macCMSLine, 0, len(urlGroups))
	for index, group := range urlGroups {
		name := ""
		if index < len(fromList) {
			name = strings.TrimSpace(fromList[index])
		}
		if name == "" {
			name = fmt.Sprintf("线路 %d", len(lines)+1)
		}
		episodes := parseMacCMSEpisodeGroup(group)
		if len(episodes) == 0 {
			continue
		}
		lines = append(lines, macCMSLine{Name: truncateRunes(name, 64), Episodes: episodes})
	}
	return lines
}

func inferCMSDelivery(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err == nil && strings.Contains(strings.ToLower(u.Path), ".m3u8") {
		return "hls"
	}
	if strings.Contains(strings.ToLower(rawURL), ".m3u8") {
		return "hls"
	}
	return "mp4"
}

func cmsURLHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

func pickCMSVideo(list []macCMSVideo, vodID string) (macCMSVideo, bool) {
	for _, video := range list {
		if strings.TrimSpace(video.ID.String()) == vodID {
			return video, true
		}
	}
	if len(list) == 1 && strings.TrimSpace(list[0].ID.String()) == "" {
		return list[0], true
	}
	return macCMSVideo{}, false
}

func (s *Service) cmsSearchSources(ctx context.Context, sourceID string) ([]playbackdb.PlaybackCmsSource, string, error) {
	sourceID = strings.TrimSpace(sourceID)
	if sourceID != "" {
		source, err := s.cmsSourceForRequest(ctx, sourceID, false)
		if err != nil {
			return nil, "", err
		}
		return []playbackdb.PlaybackCmsSource{source}, source.Name, nil
	}
	rows, err := s.q.ListEnabledCMSSources(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(rows) == 0 {
		return nil, "", nil
	}
	label := "全部数据源"
	if len(rows) == 1 {
		label = rows[0].Name
	}
	return rows, label, nil
}

func (s *Service) SearchCMS(ctx context.Context, keyword string, page int, sourceID string) (CMSSearchResult, error) {
	result := CMSSearchResult{Items: []CMSWork{}, FailedSources: []CMSSourceFailure{}}
	if s.q == nil {
		return result, nil
	}
	sources, label, err := s.cmsSearchSources(ctx, sourceID)
	if err != nil {
		return result, err
	}
	if len(sources) == 0 {
		return result, nil
	}
	result.Configured = true
	result.Label = label
	keyword = strings.TrimSpace(keyword)
	if keyword == "" || utf8.RuneCountInString(keyword) > 100 {
		return result, sourceFault("PLAYBACK_CMS_INPUT", "请输入 1 到 100 个字的片名", 400)
	}
	if page <= 0 {
		page = 1
	}
	if page > 100 {
		page = 100
	}

	type sourceOutcome struct {
		response *macCMSResponse
		err      error
	}
	outcomes := make([]sourceOutcome, len(sources))
	sem := make(chan struct{}, 4)
	var wait sync.WaitGroup
	for index, source := range sources {
		wait.Add(1)
		go func(index int, source playbackdb.PlaybackCmsSource) {
			defer wait.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				outcomes[index].err = ctx.Err()
				return
			}
			defer func() { <-sem }()
			response, fetchErr := s.fetchCMS(ctx, source, url.Values{
				"ac": {"videolist"}, "wd": {keyword}, "pg": {strconv.Itoa(page)},
			})
			outcomes[index] = sourceOutcome{response: response, err: fetchErr}
		}(index, source)
	}
	wait.Wait()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}

	var firstErr error
	serverPage := 0
	for index, outcome := range outcomes {
		source := sources[index]
		if outcome.err != nil {
			code, message := "PLAYBACK_CMS_FAILED", "CMS 数据源暂时不可用"
			if fault, ok := asFault(outcome.err); ok {
				if fault.Code != "" {
					code = fault.Code
				}
				if fault.Message != "" {
					message = fault.Message
				}
			}
			result.FailedSources = append(result.FailedSources, CMSSourceFailure{
				SourceID: source.ID, SourceName: source.Name, Code: code, Message: message,
			})
			if firstErr == nil {
				firstErr = outcome.err
			}
			continue
		}
		response := outcome.response
		if len(sources) == 1 && int(response.Page) > 0 {
			serverPage = int(response.Page)
		}
		if pages := int(response.PageCount); pages > result.PageCount {
			result.PageCount = pages
		}
		result.Total += int(response.Total)
		for _, video := range response.List {
			result.Items = append(result.Items, cmsWorkFromVideo(video, source, 300))
		}
	}
	if len(sources) == 1 && firstErr != nil {
		return result, firstErr
	}
	result.Page = page
	if len(sources) == 1 && serverPage > 0 {
		result.Page = serverPage
	}
	return result, nil
}

func (s *Service) CMSItem(ctx context.Context, vodID, sourceID string) (CMSItem, error) {
	source, err := s.cmsSourceForRequest(ctx, sourceID, false)
	if err != nil {
		return CMSItem{}, err
	}
	vodID = strings.TrimSpace(vodID)
	if !cmsVodIDPattern.MatchString(vodID) {
		return CMSItem{}, sourceFault("PLAYBACK_CMS_INPUT", "CMS 片源标识无效", 400)
	}
	response, err := s.fetchCMS(ctx, source, url.Values{"ac": {"videolist"}, "ids": {vodID}})
	if err != nil {
		return CMSItem{}, err
	}
	video, ok := pickCMSVideo(response.List, vodID)
	if !ok {
		return CMSItem{}, sourceFault("PLAYBACK_CMS_EMPTY", "CMS 中未找到该片源", 404)
	}
	return cmsItemFromVideo(video, source), nil
}

func cmsItemFromVideo(video macCMSVideo, source playbackdb.PlaybackCmsSource) CMSItem {
	item := CMSItem{Work: cmsWorkFromVideo(video, source, 1000), Lines: []CMSLine{}}
	for _, line := range parseMacCMSLines(video) {
		refs := make([]CMSEpisode, 0, len(line.Episodes))
		for index, episode := range line.Episodes {
			refs = append(refs, CMSEpisode{
				Index: index, Name: episode.Name, Host: cmsURLHost(episode.URL), Delivery: inferCMSDelivery(episode.URL),
			})
		}
		item.Lines = append(item.Lines, CMSLine{Name: line.Name, EpisodeCount: len(refs), Episodes: refs})
	}
	return item
}

func gatherCMSCandidates(lines []macCMSLine, lineName string, episodeIndex int) []cmsCandidate {
	candidates := make([]cmsCandidate, 0, maxCMSLinesPerEpisode)
	seen := map[string]struct{}{}
	for index, line := range lines {
		if lineName != "" && line.Name != lineName {
			continue
		}
		if episodeIndex < 0 || episodeIndex >= len(line.Episodes) {
			continue
		}
		rawURL := line.Episodes[episodeIndex].URL
		if _, ok := seen[rawURL]; ok {
			continue
		}
		seen[rawURL] = struct{}{}
		candidates = append(candidates, cmsCandidate{lineName: line.Name, rawURL: rawURL, priority: int32((index + 1) * 10)})
		if len(candidates) >= maxCMSLinesPerEpisode {
			break
		}
	}
	return candidates
}

func cmsMaxEpisodes(lines []macCMSLine, lineName string) int {
	maxEpisodes := 0
	for _, line := range lines {
		if lineName != "" && line.Name != lineName {
			continue
		}
		if len(line.Episodes) > maxEpisodes {
			maxEpisodes = len(line.Episodes)
		}
	}
	return maxEpisodes
}

func cmsEpisodeName(lines []macCMSLine, lineName string, episodeIndex int) string {
	bestName := ""
	bestCount := -1
	for _, line := range lines {
		if lineName != "" && line.Name != lineName {
			continue
		}
		if episodeIndex < len(line.Episodes) && len(line.Episodes) > bestCount {
			bestCount = len(line.Episodes)
			bestName = line.Episodes[episodeIndex].Name
		}
	}
	if strings.TrimSpace(bestName) == "" {
		return fmt.Sprintf("第%d集", episodeIndex+1)
	}
	return bestName
}

func cmsResourceTitle(workTitle, episodeName string, singleEpisode bool) string {
	title := strings.TrimSpace(workTitle)
	if title == "" {
		title = "未命名片源"
	}
	name := strings.TrimSpace(episodeName)
	if name == "" || name == "正片" || (singleEpisode && strings.Contains(title, name)) || strings.Contains(title, name) {
		return truncateRunes(title, 200)
	}
	return truncateRunes(title+" · "+name, 200)
}

func (s *Service) ImportCMS(ctx context.Context, actor string, in CMSImportInput) (CMSImportResult, error) {
	result := CMSImportResult{Items: []ResourceDetail{}, Failures: []CMSImportFailure{}}
	in, err := validateCMSImportInput(in)
	if err != nil {
		return result, err
	}
	source, err := s.cmsSourceForRequest(ctx, in.SourceID, false)
	if err != nil {
		return result, err
	}
	policy, err := s.newCMSHostPolicy(ctx, source)
	if err != nil {
		return result, err
	}
	indices := uniqueSortedIndices(in.EpisodeIndices)
	response, err := s.fetchCMS(ctx, source, url.Values{"ac": {"videolist"}, "ids": {in.VodID}})
	if err != nil {
		return result, err
	}
	video, ok := pickCMSVideo(response.List, in.VodID)
	if !ok {
		return result, sourceFault("PLAYBACK_CMS_EMPTY", "CMS 中未找到该片源", 404)
	}
	lines := parseMacCMSLines(video)
	if in.LineName != "" {
		filtered := make([]macCMSLine, 0, len(lines))
		for _, line := range lines {
			if line.Name == in.LineName {
				filtered = append(filtered, line)
			}
		}
		lines = filtered
	}
	if len(lines) == 0 {
		return result, sourceFault("PLAYBACK_CMS_EMPTY", "该片源没有可解析的播放线路", 422)
	}
	maxEpisodes := cmsMaxEpisodes(lines, "")
	workTitle := strings.TrimSpace(video.Name.String())
	if workTitle == "" {
		workTitle = "未命名片源"
	}
	for _, episodeIndex := range indices {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		episodeName := cmsEpisodeName(lines, in.LineName, episodeIndex)
		if episodeIndex < 0 || episodeIndex >= maxEpisodes {
			result.Failures = append(result.Failures, CMSImportFailure{
				EpisodeIndex: episodeIndex, EpisodeName: episodeName, Message: "该片源没有这一集",
			})
			continue
		}
		candidates := gatherCMSCandidates(lines, in.LineName, episodeIndex)
		if len(candidates) == 0 {
			result.Failures = append(result.Failures, CMSImportFailure{
				EpisodeIndex: episodeIndex, EpisodeName: episodeName, Message: "没有可用的播放线路",
			})
			continue
		}
		detail, importErr := s.importCMSEpisode(ctx, cmsEpisodeImport{
			actor: actor, source: source, video: video, vodID: in.VodID, workTitle: workTitle,
			episodeName: episodeName, episodeIndex: episodeIndex, candidates: candidates,
			singleEpisode: maxEpisodes <= 1, policy: policy,
		})
		if importErr != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			message := importErr.Error()
			if fault, ok := asFault(importErr); ok && fault.Message != "" {
				message = fault.Message
			}
			result.Failures = append(result.Failures, CMSImportFailure{
				EpisodeIndex: episodeIndex, EpisodeName: episodeName, Message: message,
			})
			continue
		}
		result.Items = append(result.Items, detail)
	}
	return result, nil
}

func validateCMSImportInput(in CMSImportInput) (CMSImportInput, error) {
	in.SourceID = strings.TrimSpace(in.SourceID)
	in.VodID = strings.TrimSpace(in.VodID)
	in.LineName = strings.TrimSpace(in.LineName)
	if !cmsVodIDPattern.MatchString(in.VodID) {
		return in, sourceFault("PLAYBACK_CMS_INPUT", "CMS 片源标识无效", 400)
	}
	if len(in.EpisodeIndices) == 0 {
		return in, sourceFault("PLAYBACK_CMS_INPUT", "请至少选择一集", 400)
	}
	if len(in.EpisodeIndices) > maxCMSImportEpisodes {
		return in, sourceFault("PLAYBACK_CMS_INPUT", "单次最多导入 100 集", 400)
	}
	return in, nil
}

func uniqueSortedIndices(items []int) []int {
	seen := make(map[int]struct{}, len(items))
	out := make([]int, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	sort.Ints(out)
	return out
}

type cmsEpisodeImport struct {
	actor         string
	source        playbackdb.PlaybackCmsSource
	video         macCMSVideo
	vodID         string
	workTitle     string
	episodeName   string
	episodeIndex  int
	candidates    []cmsCandidate
	singleEpisode bool
	policy        *cmsHostPolicy
}

func (s *Service) importCMSEpisode(ctx context.Context, in cmsEpisodeImport) (ResourceDetail, error) {
	now := s.nowMS()
	resourceID := newID()
	description := truncateRunes(cleanCMSHTML(in.video.Content.String()), 5000)
	createdBy := sql.NullString{String: in.actor, Valid: validUUID(in.actor)}
	if err := s.q.CreateResource(ctx, playbackdb.CreateResourceParams{
		ID: resourceID, Kind: "external", Title: cmsResourceTitle(in.workTitle, in.episodeName, in.singleEpisode),
		Description: description, CoverUrl: normalizeCMSCover(in.video.Pic.String()), DurationMs: 0,
		Status: "draft", Visibility: "unlisted", RightsStatus: "pending",
		SourcePageUrl: cmsSourcePageURL(in.source.BaseUrl), CreatedByUserID: createdBy,
		CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return ResourceDetail{}, err
	}
	cleanup := func() {
		_ = s.q.DeleteExternalResource(context.WithoutCancel(ctx), resourceID)
	}
	if err := s.q.CreateCMSImport(ctx, playbackdb.CreateCMSImportParams{
		ResourceID: resourceID, CmsSourceID: in.source.ID, VodID: in.vodID,
		EpisodeIndex: int32(in.episodeIndex), CreatedAtMs: now,
	}); err != nil {
		cleanup()
		return ResourceDetail{}, err
	}
	policy := in.policy
	if policy == nil {
		var err error
		policy, err = s.newCMSHostPolicy(ctx, in.source)
		if err != nil {
			cleanup()
			return ResourceDetail{}, err
		}
	}
	seen := map[string]struct{}{}
	usable := 0
	firstError := ""
	for _, candidate := range in.candidates {
		if ctx.Err() != nil {
			cleanup()
			return ResourceDetail{}, ctx.Err()
		}
		locator, delivery, err := s.resolveCMSCandidate(ctx, candidate.rawURL, func(host string) bool {
			return policy.Allows(ctx, host)
		})
		if err != nil {
			if firstError == "" {
				if fault, ok := asFault(err); ok && fault.Message != "" {
					firstError = fault.Message
				} else {
					firstError = err.Error()
				}
			}
			continue
		}
		if len(locator) > 1024 {
			if firstError == "" {
				firstError = "播放地址过长"
			}
			continue
		}
		hash := hashLocator(locator)
		if _, ok := seen[hash]; ok {
			continue
		}
		seen[hash] = struct{}{}
		sourceID := newID()
		variant := truncateRunes(candidate.lineName, 64)
		if variant == "" {
			variant = "default"
		}
		if err := s.q.CreateSource(ctx, playbackdb.CreateSourceParams{
			ID: sourceID, ResourceID: resourceID, Provider: "maccms", Delivery: delivery,
			LocatorType: "url", Locator: locator, LocatorHash: hash, VariantLabel: variant,
			Status: "candidate", Priority: candidate.priority, CreatedAtMs: s.nowMS(), UpdatedAtMs: s.nowMS(),
		}); err != nil {
			cleanup()
			return ResourceDetail{}, err
		}
		info, probeErr := s.probeSource(ctx, resourceID, sourceID)
		if probeErr != nil && ctx.Err() != nil {
			cleanup()
			return ResourceDetail{}, ctx.Err()
		}
		if info.Status == "ready" || info.Status == "degraded" {
			usable++
		} else if firstError == "" && probeErr != nil {
			if fault, ok := asFault(probeErr); ok && fault.Message != "" {
				firstError = fault.Message
			} else {
				firstError = probeErr.Error()
			}
		}
	}
	if usable == 0 {
		cleanup()
		message := "没有可用播放线路"
		if firstError != "" {
			message += "：" + firstError
		}
		return ResourceDetail{}, sourceFault("PLAYBACK_CMS_SOURCE_UNAVAILABLE", message, 422)
	}
	return s.AdminDetail(ctx, resourceID)
}
