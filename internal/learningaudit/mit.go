package learningaudit

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	mitDefaultBaseURL = "https://api.learn.mit.edu"
	mitPageSize       = 100
	mitVideoWorkers   = 6
	mitMaxVideoPages  = 5
	maxResponseBytes  = 16 << 20
)

type MITProvider struct {
	baseURL    string
	client     *http.Client
	now        func() time.Time
	resolveMP4 func(context.Context, string) (string, error)
}

func NewMITProvider(baseURL string, client *http.Client) *MITProvider {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = mitDefaultBaseURL
	}
	if client == nil {
		client = NewHTTPClient(25 * time.Second)
	}
	provider := &MITProvider{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client:  client,
		now:     time.Now,
	}
	provider.resolveMP4 = func(ctx context.Context, pageURL string) (string, error) {
		return ResolveMITOCWMP4(ctx, client, pageURL)
	}
	return provider
}

func (p *MITProvider) Name() string {
	return "mit_learn"
}

func (p *MITProvider) Collect(ctx context.Context, specs []SubjectSpec, limit int) SourceBatch {
	batch := SourceBatch{}
	var errorsFound []string
	notes := []string{"MIT Learn 每门学科按浏览量抽样前 100 条课程目录，不代表全量统计"}
	for _, spec := range specs {
		if spec.Code == SubjectChinese {
			notes = append(notes, "MIT Learn 不用于认定语文：其中国语言课程属于中文作为外语，不是面向母语者的语文课")
			continue
		}
		departments := mitDepartments(spec.Code)
		resources, err := p.fetchCourses(ctx, departments)
		if err != nil {
			errorsFound = append(errorsFound, fmt.Sprintf("%s: %v", spec.Label, err))
			continue
		}
		preliminary := make([]Candidate, 0, limit)
		seen := make(map[int]struct{}, len(resources))
		for _, resource := range resources {
			if _, exists := seen[resource.ID]; exists {
				continue
			}
			seen[resource.ID] = struct{}{}
			match := classifySubject(subjectInput{
				Subject:       spec.Code,
				Title:         resource.Title,
				Description:   cleanText(resource.Description),
				Topics:        mitTopicNames(resource.Topics),
				CourseNumbers: mitCourseNumbers(resource),
			})
			if !match.Matched {
				continue
			}
			preliminary = append(preliminary, p.baseCandidate(resource, spec, match))
			if len(preliminary) == limit {
				break
			}
		}
		batch.Candidates = append(batch.Candidates, p.enrichVideos(ctx, preliminary)...)
	}
	batch.Notes = uniqueText(notes)
	batch.Error = strings.Join(errorsFound, "；")
	return batch
}

func mitDepartments(subject SubjectCode) []string {
	switch subject {
	case SubjectAdvancedMath:
		return []string{"18"}
	case SubjectComputerScience:
		return []string{"6"}
	case SubjectEnglish:
		return []string{"21G", "CMS-W"}
	default:
		return nil
	}
}

type mitListResponse struct {
	Count   int                 `json:"count"`
	Results []mitCourseResource `json:"results"`
}

type mitCourseResource struct {
	ID            int               `json:"id"`
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	URL           string            `json:"url"`
	LearnURL      string            `json:"learn_url"`
	ResourceType  string            `json:"resource_type"`
	ReadableID    string            `json:"readable_id"`
	Free          bool              `json:"free"`
	LicenseCC     bool              `json:"license_cc"`
	CourseFeature []string          `json:"course_feature"`
	Topics        []mitNamedValue   `json:"topics"`
	OfferedBy     mitCodeName       `json:"offered_by"`
	Course        mitCourseMetadata `json:"course"`
	Image         *mitImage         `json:"image"`
}

type mitNamedValue struct {
	Name string `json:"name"`
}

type mitCodeName struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type mitCourseMetadata struct {
	CourseNumbers []struct {
		Value string `json:"value"`
	} `json:"course_numbers"`
}

type mitImage struct {
	URL string `json:"url"`
}

func (p *MITProvider) fetchCourses(ctx context.Context, departments []string) ([]mitCourseResource, error) {
	var resources []mitCourseResource
	for _, department := range departments {
		query := url.Values{}
		query.Set("offered_by", "ocw")
		query.Set("free", "true")
		query.Set("resource_type", "course")
		query.Set("department", department)
		query.Set("sortby", "-views")
		query.Set("limit", strconv.Itoa(mitPageSize))
		requestURL := p.apiURL("/api/v1/learning_resources/") + "?" + query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("User-Agent", "SyncroomLearningAudit/1.0")
		response, err := p.client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("读取 MIT Learn 课程失败: %w", err)
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, fmt.Errorf("MIT Learn 返回 HTTP %d", response.StatusCode)
		}
		var page mitListResponse
		if err := decodeJSONBody(response, maxResponseBytes, &page); err != nil {
			return nil, fmt.Errorf("解析 MIT Learn 课程失败: %w", err)
		}
		resources = append(resources, page.Results...)
	}
	return resources, nil
}

func (p *MITProvider) baseCandidate(resource mitCourseResource, spec SubjectSpec, match subjectMatch) Candidate {
	resourceURL := strings.TrimSpace(resource.URL)
	if !validHTTPSURL(resourceURL) {
		resourceURL = strings.TrimSpace(resource.LearnURL)
	}
	imageURL := ""
	if resource.Image != nil {
		imageURL = strings.TrimSpace(resource.Image.URL)
	}
	freeStatus := "no"
	if resource.Free {
		freeStatus = "yes"
	}
	licenseCode := ""
	if resource.LicenseCC {
		licenseCode = "CC"
	}
	candidate := Candidate{
		Provider:     p.Name(),
		ExternalID:   strconv.Itoa(resource.ID),
		Subject:      spec.Code,
		Title:        resource.Title,
		Description:  resource.Description,
		URL:          resourceURL,
		ImageURL:     imageURL,
		ResourceType: resource.ResourceType,
		Organization: resource.OfferedBy.Name,
		FreeStatus:   freeStatus,
		LicenseCode:  licenseCode,
		VideoStatus:  "none",
		VideoAccess:  "unknown",
		Topics:       mitTopicNames(resource.Topics),
		FetchedAt:    p.now().UTC().Format(time.RFC3339),
	}
	if match.Confirmed {
		addEvidence(&candidate, "subject_confirmed_by_title_or_topic")
	} else {
		addIssue(&candidate, "subject_needs_review")
	}
	for _, evidence := range match.Evidence {
		addEvidence(&candidate, evidence)
	}
	for _, number := range mitCourseNumbers(resource) {
		addEvidence(&candidate, "mit_course_number:"+number)
	}
	if resource.OfferedBy.Code != "" {
		addEvidence(&candidate, "mit_offered_by:"+resource.OfferedBy.Code)
	}
	if resource.ResourceType != "course" {
		addIssue(&candidate, "not_course")
	}
	if !resource.Free {
		addIssue(&candidate, "not_free")
	}
	if !resource.LicenseCC {
		addIssue(&candidate, "not_cc_license")
	} else {
		addReviewNote(&candidate, "MIT Learn 仅返回 CC 布尔值，入库前需到原始课程页核对具体许可与第三方素材例外")
	}
	if validHTTPSURL(imageURL) {
		addEvidence(&candidate, "cover_from_same_mit_record")
		if !hostMatches(imageURL, "ocw.mit.edu", "learn.mit.edu") {
			addIssue(&candidate, "cover_host_unverified")
		}
	} else {
		addIssue(&candidate, "missing_cover")
	}
	if candidate.Description == "" {
		addIssue(&candidate, "missing_description")
	}
	videoFeature := ""
	for _, feature := range resource.CourseFeature {
		if strings.Contains(strings.ToLower(feature), "video") {
			videoFeature = feature
			break
		}
	}
	if videoFeature == "" {
		addIssue(&candidate, "no_video")
	} else {
		candidate.VideoStatus = "available"
		addEvidence(&candidate, "mit_course_feature:"+videoFeature)
	}
	return candidate
}

func (p *MITProvider) enrichVideos(ctx context.Context, candidates []Candidate) []Candidate {
	if len(candidates) == 0 {
		return nil
	}
	if len(candidates) > mitVideoWorkers {
		workers := mitVideoWorkers
		jobs := make(chan int)
		var wait sync.WaitGroup
		for range workers {
			wait.Add(1)
			go func() {
				defer wait.Done()
				for index := range jobs {
					if candidates[index].VideoStatus == "available" && !hasHardIssue(candidates[index]) {
						p.resolveVideoSample(ctx, &candidates[index])
					}
					candidates[index] = finalizeCandidate(candidates[index])
				}
			}()
		}
		for index := range candidates {
			if ctx.Err() != nil {
				break
			}
			jobs <- index
		}
		close(jobs)
		wait.Wait()
	} else {
		for index := range candidates {
			if candidates[index].VideoStatus == "available" && !hasHardIssue(candidates[index]) {
				p.resolveVideoSample(ctx, &candidates[index])
			}
			candidates[index] = finalizeCandidate(candidates[index])
		}
	}
	for index := range candidates {
		if candidates[index].Decision == "" {
			candidates[index] = finalizeCandidate(candidates[index])
		}
	}
	return candidates
}

type mitContentFileList struct {
	Count   int              `json:"count"`
	Results []mitContentFile `json:"results"`
}

type mitContentFile struct {
	ID          int      `json:"id"`
	Title       string   `json:"title"`
	ContentType string   `json:"content_type"`
	URL         string   `json:"url"`
	YouTubeID   string   `json:"youtube_id"`
	Features    []string `json:"content_feature_type"`
}

func (p *MITProvider) resolveVideoSample(ctx context.Context, candidate *Candidate) {
	offset := 0
	observed := 0
	videoFound := false
	mp4Attempts := 0
	for page := 0; page < mitMaxVideoPages; page++ {
		query := url.Values{}
		query.Set("limit", "100")
		query.Set("offset", strconv.Itoa(offset))
		requestURL := p.apiURL("/api/v1/learning_resources/"+candidate.ExternalID+"/contentfiles/") + "?" + query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
		if err != nil {
			addIssue(candidate, "video_lookup_failed")
			candidate.VideoStatus = "unknown"
			return
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("User-Agent", "SyncroomLearningAudit/1.0")
		response, err := p.client.Do(request)
		if err != nil {
			addIssue(candidate, "video_lookup_failed")
			candidate.VideoStatus = "unknown"
			return
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			addIssue(candidate, "video_lookup_failed")
			candidate.VideoStatus = "unknown"
			return
		}
		var pageResult mitContentFileList
		if err := decodeJSONBody(response, maxResponseBytes, &pageResult); err != nil {
			addIssue(candidate, "video_lookup_failed")
			candidate.VideoStatus = "unknown"
			return
		}
		for _, file := range pageResult.Results {
			if file.ContentType != "video" {
				continue
			}
			observed++
			pageURL := strings.TrimSpace(file.URL)
			if !videoFound {
				videoFound = true
				candidate.VideoSampleURL = pageURL
				if file.YouTubeID != "" {
					candidate.VideoEmbedURL = "https://www.youtube.com/watch?v=" + url.QueryEscape(file.YouTubeID)
					candidate.VideoAccess = "embed"
				} else if pageURL != "" {
					candidate.VideoAccess = "page"
				}
				addEvidence(candidate, "mit_video_content:"+cleanText(file.Title))
			}
			if candidate.VideoAccess == "direct" {
				continue
			}
			if direct := NormalizeMP4URL(pageURL); direct != "" {
				candidate.VideoSampleURL = direct
				candidate.VideoAccess = "direct"
				addEvidence(candidate, "mit_video_direct_mp4")
				continue
			}
			if mp4Attempts >= 3 || !CanResolveMITOCWPage(pageURL) {
				continue
			}
			mp4Attempts++
			addEvidence(candidate, "mit_video_source_page:"+pageURL)
			resolveMP4 := p.resolveMP4
			if resolveMP4 == nil {
				resolveMP4 = func(ctx context.Context, rawURL string) (string, error) {
					return ResolveMITOCWMP4(ctx, p.client, rawURL)
				}
			}
			mp4, err := resolveMP4(ctx, pageURL)
			if err != nil {
				addReviewNote(candidate, "MIT OCW 课节页 MP4 解析失败，可稍后重试")
				continue
			}
			if mp4 != "" {
				candidate.VideoSampleURL = mp4
				candidate.VideoAccess = "direct"
				addEvidence(candidate, "mit_video_mp4_resolved")
			}
		}
		if observed > 0 {
			candidate.VideoSampleCount = observed
			candidate.VideoStatus = "available"
			if candidate.VideoAccess == "direct" {
				addReviewNote(candidate, "MIT OCW 视频已解析为 MP4 直链，转存或再分发前仍需核对具体许可")
			} else {
				addReviewNote(candidate, "MIT 视频链接是 OCW 课节页或 YouTube 嵌入，导入 COS 前仍需解析可下载文件与具体许可")
			}
			return
		}
		offset += len(pageResult.Results)
		if len(pageResult.Results) == 0 || offset >= pageResult.Count {
			break
		}
	}
	candidate.VideoStatus = "unknown"
	addIssue(candidate, "video_lookup_incomplete")
}

func (p *MITProvider) apiURL(path string) string {
	if strings.HasSuffix(p.baseURL, "/api/v1") && strings.HasPrefix(path, "/api/v1") {
		return p.baseURL + strings.TrimPrefix(path, "/api/v1")
	}
	return p.baseURL + path
}

func mitTopicNames(topics []mitNamedValue) []string {
	names := make([]string, 0, len(topics))
	for _, topic := range topics {
		if name := cleanText(topic.Name); name != "" {
			names = append(names, name)
		}
	}
	return uniqueText(names)
}

func mitCourseNumbers(resource mitCourseResource) []string {
	numbers := make([]string, 0, len(resource.Course.CourseNumbers)+1)
	for _, number := range resource.Course.CourseNumbers {
		if value := strings.TrimSpace(number.Value); value != "" {
			numbers = append(numbers, value)
		}
	}
	if len(numbers) == 0 && strings.TrimSpace(resource.ReadableID) != "" {
		numbers = append(numbers, resource.ReadableID)
	}
	return uniqueText(numbers)
}
