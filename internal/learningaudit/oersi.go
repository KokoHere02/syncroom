package learningaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const oersiDefaultBaseURL = "https://oersi.org/api/search/oer_data"

type OERSIProvider struct {
	baseURL   string
	userAgent string
	client    *http.Client
	now       func() time.Time
}

func NewOERSIProvider(baseURL, userAgent string, client *http.Client) *OERSIProvider {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = oersiDefaultBaseURL
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "SyncroomLearningAudit/1.0 (education metadata audit)"
	}
	if client == nil {
		client = NewHTTPClient(25 * time.Second)
	}
	return &OERSIProvider{
		baseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		userAgent: strings.TrimSpace(userAgent),
		client:    client,
		now:       time.Now,
	}
}

func (p *OERSIProvider) Name() string {
	return "oersi"
}

var oersiSubjectQueries = map[SubjectCode]string{
	SubjectAdvancedMath:    "calculus OR linear algebra OR differential equations OR 高等数学 OR 微积分 OR 线性代数",
	SubjectComputerScience: "computer science course OR programming course OR algorithms OR data structures OR 计算机课程 OR 编程课程",
	SubjectEnglish:         "English as a second language OR English grammar OR English writing OR academic English OR business English OR 英语学习 OR 大学英语",
	SubjectChinese:         "语文 OR 现代汉语 OR 古代汉语 OR 汉语言文学 OR Chinese language and literature OR Chinese language arts",
}

func (p *OERSIProvider) Collect(ctx context.Context, specs []SubjectSpec, limit int) SourceBatch {
	type searchResult struct {
		spec SubjectSpec
		hits []oersiHit
		err  error
	}
	results := make([]searchResult, len(specs))
	var wait sync.WaitGroup
	size := max(limit*4, 60)
	if size > 100 {
		size = 100
	}
	for index, spec := range specs {
		wait.Add(1)
		go func(index int, spec SubjectSpec) {
			defer wait.Done()
			hits, err := p.search(ctx, oersiSubjectQueries[spec.Code], size)
			results[index] = searchResult{spec: spec, hits: hits, err: err}
		}(index, spec)
	}
	wait.Wait()

	batch := SourceBatch{
		Notes: []string{
			"OERSI 是元数据聚合器，不托管视频；视频可用性取决于原始资源记录和来源站",
			fmt.Sprintf("OERSI 每个学科按关键词最多取前 100 条搜索结果（本次取前 %d 条），再做本地课程与视频校验，不代表全量统计", size),
		},
	}
	var errorsFound []string
	for _, result := range results {
		if result.err != nil {
			errorsFound = append(errorsFound, fmt.Sprintf("%s: %v", result.spec.Label, result.err))
			continue
		}
		candidates := make([]Candidate, 0, limit)
		for _, hit := range result.hits {
			candidate, matched := p.candidate(hit, result.spec)
			if !matched {
				continue
			}
			candidates = append(candidates, finalizeCandidate(candidate))
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			return decisionRank(candidates[i].Decision) < decisionRank(candidates[j].Decision)
		})
		if len(candidates) > limit {
			candidates = candidates[:limit]
		}
		batch.Candidates = append(batch.Candidates, candidates...)
	}
	batch.Error = strings.Join(errorsFound, "；")
	return batch
}

type oersiSearchResponse struct {
	Hits struct {
		Hits []oersiHit `json:"hits"`
	} `json:"hits"`
}

type oersiHit struct {
	ID     string         `json:"_id"`
	Source map[string]any `json:"_source"`
}

func (p *OERSIProvider) search(ctx context.Context, query string, size int) ([]oersiHit, error) {
	body := map[string]any{
		"size":             size,
		"track_total_hits": false,
		"query": map[string]any{
			"multi_match": map[string]any{
				"query":  query,
				"fields": []string{"name^3", "description", "keywords^2"},
			},
		},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	requestURL := p.baseURL + "/_search?size=" + strconv.Itoa(size)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", p.userAgent)
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("连接 OERSI 失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("OERSI 返回 HTTP %d", response.StatusCode)
	}
	var decoded oersiSearchResponse
	if err := decodeJSONBody(response, maxResponseBytes, &decoded); err != nil {
		return nil, fmt.Errorf("解析 OERSI 响应失败: %w", err)
	}
	return decoded.Hits.Hits, nil
}

func (p *OERSIProvider) candidate(hit oersiHit, spec SubjectSpec) (Candidate, bool) {
	source := hit.Source
	title := localizedText(source["name"])
	description := localizedText(source["description"])
	pageURL := firstURL(source["mainEntityOfPage"])
	if pageURL == "" {
		pageURL = firstURL(source["url"])
	}
	if pageURL == "" {
		pageURL = firstURL(source["id"])
	}
	imageURL := firstURL(source["image"])
	if imageURL == "" {
		imageURL = firstURL(source["thumbnailUrl"])
	}
	resourceTypes := textList(source["learningResourceType"])
	schemaTypes := textList(source["type"])
	displayTypes := resourceTypes
	if len(displayTypes) == 0 {
		displayTypes = schemaTypes
	}
	topics := append(textList(source["about"]), textList(source["educationalSubject"])...)
	topics = uniqueText(topics)
	keywords := textList(source["keywords"])
	match := classifySubject(subjectInput{
		Subject:     spec.Code,
		Title:       title,
		Description: description,
		Topics:      topics,
		Keywords:    keywords,
	})
	if !match.Matched {
		return Candidate{}, false
	}

	externalID := strings.TrimSpace(hit.ID)
	if externalID == "" {
		externalID = firstURL(source["id"])
	}
	if externalID == "" {
		externalID = pageURL
	}
	organization := firstOrganization(source)
	language := strings.Join(textList(source["inLanguage"]), ",")
	freeStatus := boolStatus(source["isAccessibleForFree"])
	license := detectLicense(source["license"])
	video := oersiVideo(source, displayTypes)
	candidate := Candidate{
		Provider:       p.Name(),
		ExternalID:     externalID,
		Subject:        spec.Code,
		Title:          title,
		Description:    description,
		URL:            pageURL,
		ImageURL:       imageURL,
		ResourceType:   strings.Join(displayTypes, " / "),
		Organization:   organization,
		Language:       limitRunes(language, 80),
		FreeStatus:     freeStatus,
		LicenseCode:    license.Code,
		LicenseURL:     license.URL,
		VideoStatus:    video.status,
		VideoSampleURL: video.sampleURL,
		VideoEmbedURL:  video.embedURL,
		VideoAccess:    video.access,
		Topics:         topics,
		FetchedAt:      p.now().UTC().Format(time.RFC3339),
	}
	if match.Confirmed {
		addEvidence(&candidate, "subject_confirmed_by_title_or_topic")
	} else {
		addIssue(&candidate, "subject_needs_review")
	}
	for _, evidence := range match.Evidence {
		addEvidence(&candidate, evidence)
	}
	p.validateCourseType(&candidate, resourceTypes, schemaTypes)
	if freeStatus == "no" {
		addIssue(&candidate, "not_free")
	}
	if freeStatus == "unknown" {
		addReviewNote(&candidate, "OERSI 未明确免费状态，需在原始资源页确认访问条件")
	}
	p.validateLicense(&candidate, license)
	if validHTTPSURL(imageURL) {
		addEvidence(&candidate, "cover_from_same_oersi_search_record")
	} else {
		addIssue(&candidate, "missing_cover")
	}
	if candidate.Description == "" {
		addIssue(&candidate, "missing_description")
	}
	if video.status != "available" {
		addIssue(&candidate, "video_unverified")
	} else {
		addEvidence(&candidate, "video_candidate_from_encoding_or_url")
	}
	return candidate, true
}

func firstOrganization(source map[string]any) string {
	for _, key := range []string{"sourceOrganization", "provider", "publisher", "creator"} {
		if value, exists := source[key]; exists {
			if text := localizedText(value); text != "" {
				return text
			}
		}
	}
	if name := mainEntityProviderName(source["mainEntityOfPage"]); name != "" {
		return name
	}
	return ""
}

func mainEntityProviderName(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		if raw, ok := typed["provider"]; ok {
			if name := localizedText(raw); name != "" {
				return name
			}
		}
	case []any:
		for _, item := range typed {
			if name := mainEntityProviderName(item); name != "" {
				return name
			}
		}
	}
	return ""
}

var oersiCourseTypeTerms = []string{
	"course", "kurs", "lecture", "vorlesung", "lesson", "lektion", "mooc",
	"online course", "online-kurs", "tutorial", "workshop", "seminar", "lecture series", "videokurs",
	"课程", "在线课程", "网课", "慕课", "教学单元",
}

var oersiNonCoursePhrases = []string{
	"notes", "slides", "transcript", "handout", "worksheet", "arbeitsblatt",
	"single video", "single lecture", "video clip", "aufzeichnung", "mitschrift", "folien", "skript",
	"podcast", "article", "artikel", "book", "buch", "pdf", "quiz", "exercise", "übung", "uebung",
	"讲义", "笔记", "幻灯片", "文章", "电子书", "教材", "练习", "单节视频",
}

var oersiNonCourseTypeTerms = []string{
	"pdf", "text", "book", "buch", "article", "artikel", "podcast", "audio", "image", "bild",
	"dataset", "quiz", "exercise", "worksheet", "arbeitsblatt", "video", "single video",
	"presentation", "simulation", "data", "tool", "文章", "电子书", "教材", "练习", "单节视频",
}

type courseTypeDecision int

const (
	courseTypeUnknown courseTypeDecision = iota
	courseTypeCourse
	courseTypeNonCourse
)

func classifyCourseTypes(types []string) (courseTypeDecision, string) {
	cleaned := make([]string, 0, len(types))
	for _, value := range types {
		if normalized(value) != "" {
			cleaned = append(cleaned, value)
		}
	}
	if len(cleaned) == 0 {
		return courseTypeUnknown, ""
	}
	for _, value := range cleaned {
		if matches := containsAny(value, oersiNonCoursePhrases); len(matches) > 0 {
			return courseTypeNonCourse, matches[0]
		}
	}
	for _, value := range cleaned {
		if matches := containsAny(value, oersiCourseTypeTerms); len(matches) > 0 {
			return courseTypeCourse, matches[0]
		}
	}
	for _, value := range cleaned {
		if matches := containsAny(value, oersiNonCourseTypeTerms); len(matches) > 0 {
			return courseTypeNonCourse, matches[0]
		}
	}
	return courseTypeUnknown, ""
}

func (p *OERSIProvider) validateCourseType(candidate *Candidate, resourceTypes, schemaTypes []string) {
	if len(resourceTypes) > 0 {
		decision, term := classifyCourseTypes(resourceTypes)
		switch decision {
		case courseTypeCourse:
			addEvidence(candidate, "learning_resource_type:"+term)
			return
		case courseTypeNonCourse:
			addEvidence(candidate, "non_course_type:"+term)
			addIssue(candidate, "not_course")
			return
		}
	}
	if len(schemaTypes) > 0 {
		decision, term := classifyCourseTypes(schemaTypes)
		switch decision {
		case courseTypeCourse:
			addEvidence(candidate, "schema_type:"+term)
			return
		case courseTypeNonCourse:
			addEvidence(candidate, "non_course_schema_type:"+term)
			addIssue(candidate, "not_course")
			return
		}
	}
	addIssue(candidate, "resource_type_unverified")
}

func (p *OERSIProvider) validateLicense(candidate *Candidate, license licenseInfo) {
	if !license.Known {
		addIssue(candidate, "license_missing")
		return
	}
	if license.NoDerivatives {
		addIssue(candidate, "license_restricted")
		addReviewNote(candidate, "ND 许可不允许转码或改写字幕，I 期不进入 COS 导入清单")
		return
	}
	if !license.Allowed {
		addIssue(candidate, "license_restricted")
		return
	}
	if license.NonCommercial {
		addReviewNote(candidate, "NC 许可仅限非商业使用，商业化前必须移出可导入队列")
	}
	if license.URL == "" {
		addReviewNote(candidate, "OERSI 未返回许可链接，入库前需回源确认许可版本")
	}
}

type oersiVideoInfo struct {
	status    string
	access    string
	sampleURL string
	embedURL  string
}

func oersiVideo(source map[string]any, resourceTypes []string) oersiVideoInfo {
	result := oersiVideoInfo{status: "none", access: "unknown"}
	nodes := objectNodes(source["encoding"], 0)
	rootURL := firstURL(source["contentUrl"])
	if mp4URL := NormalizeMP4URL(rootURL); mp4URL != "" {
		return oersiVideoInfo{status: "available", access: "direct", sampleURL: mp4URL}
	}
	if rootURL != "" && isVideoURL(rootURL) {
		result = oersiVideoInfo{status: "available", access: "direct", sampleURL: rootURL}
	}
	for _, node := range nodes {
		hint := strings.ToLower(strings.Join(textList(node["encodingFormat"]), " "))
		hint += " " + strings.ToLower(strings.Join(textList(node["mimeType"]), " "))
		hint += " " + strings.ToLower(strings.Join(textList(node["type"]), " "))
		contentURL := firstURL(node["contentUrl"])
		if contentURL == "" {
			contentURL = firstURL(node["contentURL"])
		}
		embedURL := firstURL(node["embedUrl"])
		pageURL := firstURL(node["url"])
		isVideo := strings.Contains(hint, "video") || isVideoURL(contentURL) || embedURL != "" || isVideoURL(pageURL)
		if !isVideo {
			continue
		}
		switch {
		case contentURL != "":
			if mp4URL := NormalizeMP4URL(contentURL); mp4URL != "" {
				return oersiVideoInfo{status: "available", access: "direct", sampleURL: mp4URL}
			}
			result = oersiVideoInfo{status: "available", access: "direct", sampleURL: contentURL}
		case embedURL != "":
			result = oersiVideoInfo{status: "available", access: "embed", sampleURL: embedURL, embedURL: embedURL}
		case pageURL != "":
			result = oersiVideoInfo{status: "available", access: "page", sampleURL: pageURL}
		}
	}
	if result.status == "available" {
		return result
	}
	if containsAny(strings.Join(resourceTypes, " "), []string{"video", "lecture", "vorlesung"}) != nil {
		result.status = "unknown"
	}
	return result
}

func objectNodes(value any, depth int) []map[string]any {
	if value == nil || depth > 6 {
		return nil
	}
	switch typed := value.(type) {
	case map[string]any:
		result := []map[string]any{typed}
		for _, child := range typed {
			result = append(result, objectNodes(child, depth+1)...)
		}
		return result
	case []any:
		var result []map[string]any
		for _, item := range typed {
			result = append(result, objectNodes(item, depth+1)...)
		}
		return result
	default:
		return nil
	}
}

func isVideoURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	path := strings.ToLower(parsed.Path)
	for _, extension := range []string{".mp4", ".webm", ".m3u8", ".mov", ".ogv", ".ogg"} {
		if strings.HasSuffix(path, extension) {
			return true
		}
	}
	return false
}
