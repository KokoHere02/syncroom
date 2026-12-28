package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/bilibili"
	"syncroom/internal/learningaudit"
)

const (
	learningSyncTimeout        = 55 * time.Second
	learningSyncFinalizeWindow = 5 * time.Second
	learningHTTPTimeout        = 12 * time.Second
	learningSyncMaxLimit       = 30
	learningDefaultPageSize    = 20
	learningMaxPageSize        = 50
	learningMaxPage            = 10000
)

type LearningSyncInput struct {
	Provider string `json:"provider"`
	Limit    int    `json:"limit"`
}

type LearningSyncJob struct {
	ID              string `json:"id"`
	Provider        string `json:"provider"`
	Status          string `json:"status"`
	LimitPerSubject int    `json:"limit_per_subject"`
	Evaluated       int64  `json:"evaluated"`
	Shortlisted     int64  `json:"shortlisted"`
	NeedsReview     int64  `json:"needs_review"`
	Rejected        int64  `json:"rejected"`
	Upserted        int64  `json:"upserted"`
	ErrorMessage    string `json:"error_message"`
	StartedAtMS     int64  `json:"started_at_ms"`
	FinishedAtMS    int64  `json:"finished_at_ms"`
}

type LearningSyncJobPage struct {
	Items []LearningSyncJob `json:"items"`
}

type LearningSyncResult struct {
	Job      LearningSyncJob               `json:"job"`
	Sources  []learningaudit.SourceSummary `json:"sources"`
	Upserted int64                         `json:"upserted"`
}

type LearningResourceSummary struct {
	Total          int64 `json:"total"`
	Shortlisted    int64 `json:"shortlisted"`
	NeedsReview    int64 `json:"needs_review"`
	Rejected       int64 `json:"rejected"`
	PendingReview  int64 `json:"pending_review"`
	Approved       int64 `json:"approved"`
	ReviewRejected int64 `json:"review_rejected"`
	VideoAvailable int64 `json:"video_available"`
}

type LearningResource struct {
	ID               string   `json:"id"`
	Provider         string   `json:"provider"`
	ExternalID       string   `json:"external_id"`
	Subject          string   `json:"subject"`
	Tags             []string `json:"tags"`
	Decision         string   `json:"machine_decision"`
	Title            string   `json:"title"`
	EpisodeTitle     string   `json:"episode_title"`
	Description      string   `json:"description"`
	URL              string   `json:"url"`
	ImageURL         string   `json:"image_url"`
	ResourceType     string   `json:"resource_type"`
	Organization     string   `json:"organization"`
	Language         string   `json:"language"`
	FreeStatus       string   `json:"free_status"`
	LicenseCode      string   `json:"license_code"`
	LicenseURL       string   `json:"license_url"`
	VideoStatus      string   `json:"video_status"`
	VideoSampleCount int      `json:"video_sample_count"`
	VideoSampleURL   string   `json:"video_sample_url"`
	VideoEmbedURL    string   `json:"video_embed_url"`
	VideoAccess      string   `json:"video_access"`
	Topics           []string `json:"topics"`
	Evidence         []string `json:"evidence"`
	Issues           []string `json:"issues"`
	ReviewNotes      []string `json:"review_notes"`
	BundleHash       string   `json:"bundle_hash"`
	FetchedAtMS      int64    `json:"fetched_at_ms"`
	ReviewStatus     string   `json:"review_status"`
	ReviewNote       string   `json:"review_note"`
	ReviewedBy       string   `json:"reviewed_by"`
	ReviewedAtMS     int64    `json:"reviewed_at_ms"`
	CreatedAtMS      int64    `json:"created_at_ms"`
	UpdatedAtMS      int64    `json:"updated_at_ms"`
	Revision         int64    `json:"revision"`
}

type LearningResourceGroup struct {
	CollectionID        string             `json:"collection_id"`
	Provider            string             `json:"provider"`
	Subject             string             `json:"subject"`
	Tags                []string           `json:"tags"`
	Decision            string             `json:"machine_decision"`
	Title               string             `json:"title"`
	Description         string             `json:"description"`
	URL                 string             `json:"url"`
	ImageURL            string             `json:"image_url"`
	ResourceType        string             `json:"resource_type"`
	Organization        string             `json:"organization"`
	Language            string             `json:"language"`
	FreeStatus          string             `json:"free_status"`
	LicenseCode         string             `json:"license_code"`
	LicenseURL          string             `json:"license_url"`
	Topics              []string           `json:"topics"`
	Evidence            []string           `json:"evidence"`
	Issues              []string           `json:"issues"`
	ReviewNotes         []string           `json:"review_notes"`
	ReviewStatus        string             `json:"review_status"`
	ReviewNote          string             `json:"review_note"`
	ReviewedBy          string             `json:"reviewed_by"`
	ReviewedAtMS        int64              `json:"reviewed_at_ms"`
	FetchedAtMS         int64              `json:"fetched_at_ms"`
	UpdatedAtMS         int64              `json:"updated_at_ms"`
	Revision            int64              `json:"revision"`
	EpisodeCount        int                `json:"episode_count"`
	PendingCount        int                `json:"pending_count"`
	ApprovedCount       int                `json:"approved_count"`
	RejectedCount       int                `json:"rejected_count"`
	VideoAvailableCount int                `json:"video_available_count"`
	Episodes            []LearningResource `json:"episodes"`
}

type LearningResourcePage struct {
	Items         []LearningResourceGroup `json:"items"`
	Total         int64                   `json:"total"`
	Page          int                     `json:"page"`
	PageSize      int                     `json:"page_size"`
	Summary       LearningResourceSummary `json:"summary"`
	AvailableTags []string                `json:"available_tags"`
}

type LearningResourceTagsUpdate struct {
	Tags     []string `json:"tags"`
	Revision int64    `json:"revision"`
}

type LearningResourceTagsResult struct {
	ID       string   `json:"id"`
	Tags     []string `json:"tags"`
	Revision int64    `json:"revision"`
}

type LearningResourceUpdate struct {
	ReviewStatus string `json:"review_status"`
	ReviewNote   string `json:"review_note"`
	Revision     int64  `json:"revision"`
}

type LearningResourceReviewResult struct {
	ID           string `json:"id"`
	ReviewStatus string `json:"review_status"`
	ReviewNote   string `json:"review_note"`
	ReviewedBy   string `json:"reviewed_by"`
	ReviewedAtMS int64  `json:"reviewed_at_ms"`
	Revision     int64  `json:"revision"`
}

type LearningResourceCollectionReviewResult struct {
	CollectionID string `json:"collection_id"`
	ReviewStatus string `json:"review_status"`
	ReviewNote   string `json:"review_note"`
	ReviewedBy   string `json:"reviewed_by"`
	ReviewedAtMS int64  `json:"reviewed_at_ms"`
	Revision     int64  `json:"revision"`
	EpisodeCount int    `json:"episode_count"`
}

type LearningResourceCollectionTagsResult struct {
	CollectionID string   `json:"collection_id"`
	Tags         []string `json:"tags"`
	Revision     int64    `json:"revision"`
	EpisodeCount int      `json:"episode_count"`
}

type LearningCatalogResource struct {
	ID               string                   `json:"id"`
	CollectionID     string                   `json:"collection_id"`
	Provider         string                   `json:"provider"`
	Subject          string                   `json:"subject"`
	Tags             []string                 `json:"tags"`
	Title            string                   `json:"title"`
	Description      string                   `json:"description"`
	URL              string                   `json:"url"`
	ImageURL         string                   `json:"image_url"`
	ResourceType     string                   `json:"resource_type"`
	Organization     string                   `json:"organization"`
	Language         string                   `json:"language"`
	FreeStatus       string                   `json:"free_status"`
	LicenseCode      string                   `json:"license_code"`
	LicenseURL       string                   `json:"license_url"`
	VideoStatus      string                   `json:"video_status"`
	VideoSampleCount int                      `json:"video_sample_count"`
	VideoSampleURL   string                   `json:"video_sample_url"`
	VideoEmbedURL    string                   `json:"video_embed_url"`
	VideoAccess      string                   `json:"video_access"`
	Topics           []string                 `json:"topics"`
	FetchedAtMS      int64                    `json:"fetched_at_ms"`
	EpisodeCount     int                      `json:"episode_count"`
	Episodes         []LearningCatalogEpisode `json:"episodes"`
}

type LearningCatalogEpisode struct {
	ID      string `json:"id"`
	ItemKey string `json:"item_key"`
	Page    int    `json:"page"`
	Title   string `json:"title"`
}

type LearningCatalogPage struct {
	Items         []LearningCatalogResource `json:"items"`
	Total         int64                     `json:"total"`
	Page          int                       `json:"page"`
	PageSize      int                       `json:"page_size"`
	AvailableTags []string                  `json:"available_tags"`
}

type LearningPlayback struct {
	ResourceID string `json:"resource_id"`
	URL        string `json:"url"`
	Reason     string `json:"reason,omitempty"`
}

type LearningRoomSource struct {
	ResourceID    string
	Provider      string
	Title         string
	EpisodeTitle  string
	Description   string
	ImageURL      string
	SourcePageURL string
	Organization  string
	LicenseCode   string
	LicenseURL    string
	MP4URL        string
	BVID          string
	Page          int
}

type LearningPlaybackUnavailableError struct {
	Reason string
}

func (e *LearningPlaybackUnavailableError) Error() string {
	return e.Reason
}

type learningCollector interface {
	Run(ctx context.Context, provider string, limit int) (learningaudit.Report, error)
}

type defaultLearningCollector struct{}

func (defaultLearningCollector) Run(ctx context.Context, provider string, limit int) (learningaudit.Report, error) {
	client := learningaudit.NewHTTPClient(learningHTTPTimeout)
	mitURL := strings.TrimSpace(os.Getenv("LEARNING_MIT_URL"))
	oersiURL := strings.TrimSpace(os.Getenv("LEARNING_OERSI_URL"))
	userAgent := strings.TrimSpace(os.Getenv("LEARNING_OERSI_USER_AGENT"))
	sources := make([]learningaudit.Source, 0, 2)
	if provider == "all" || provider == "mit_learn" {
		sources = append(sources, learningaudit.NewMITProvider(mitURL, client))
	}
	if provider == "all" || provider == "oersi" {
		sources = append(sources, learningaudit.NewOERSIProvider(oersiURL, userAgent, client))
	}
	if len(sources) == 0 {
		return learningaudit.Report{}, errors.New("unsupported learning provider")
	}
	runCtx, cancel := context.WithTimeout(ctx, learningSyncTimeout)
	defer cancel()
	return learningaudit.NewService(sources...).Run(runCtx, limit), nil
}

func normalizeLearningProvider(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "all", true
	case "mit", "mit_learn":
		return "mit_learn", true
	case "oersi":
		return "oersi", true
	default:
		return "", false
	}
}

func normalizeLearningResourceProvider(raw string) (string, bool) {
	if normalized, ok := normalizeLearningProvider(raw); ok && normalized != "all" {
		return normalized, true
	}
	if strings.EqualFold(strings.TrimSpace(raw), "bilibili") {
		return "bilibili", true
	}
	return "", false
}

func learningProviderLabel(provider string) string {
	switch provider {
	case "mit_learn":
		return "MIT Learn"
	case "oersi":
		return "OERSI"
	case "all":
		return "全部来源"
	default:
		return provider
	}
}

func learningSyncStatus(report learningaudit.Report) string {
	if len(report.Sources) == 0 {
		return "failed"
	}
	failedSources := 0
	for _, source := range report.Sources {
		if strings.TrimSpace(source.Error) != "" {
			failedSources++
		}
	}
	if failedSources == len(report.Sources) && len(report.Candidates) == 0 {
		return "failed"
	}
	if failedSources > 0 {
		return "partial"
	}
	return "success"
}

func learningReportCounts(report learningaudit.Report) (evaluated, shortlisted, needsReview, rejected int64) {
	for _, source := range report.Sources {
		evaluated += int64(source.Evaluated)
		shortlisted += int64(source.Shortlisted)
		needsReview += int64(source.NeedsReview)
		rejected += int64(source.Rejected)
	}
	return
}

func learningReportError(report learningaudit.Report) string {
	messages := make([]string, 0, len(report.Sources))
	for _, source := range report.Sources {
		message := strings.TrimSpace(source.Error)
		if message == "" {
			continue
		}
		entry := learningProviderLabel(source.Provider) + "：" + message
		duplicate := false
		for _, existing := range messages {
			if existing == entry {
				duplicate = true
				break
			}
		}
		if !duplicate {
			messages = append(messages, entry)
		}
	}
	return limitRunes(strings.Join(messages, "；"), 2000)
}

func limitRunes(value string, maximum int) string {
	value = strings.TrimSpace(value)
	if maximum <= 0 || utf8.RuneCountInString(value) <= maximum {
		return value
	}
	runes := []rune(value)
	return string(runes[:maximum])
}

func learningJSONList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func parseLearningJSONList(raw []byte) []string {
	items := []string{}
	if len(raw) == 0 {
		return items
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return []string{}
	}
	return items
}

func (s *Service) SyncLearningResources(ctx context.Context, actorID string, in LearningSyncInput) (LearningSyncResult, error) {
	provider, valid := normalizeLearningProvider(in.Provider)
	if !identifier.MatchString(actorID) || !valid || in.Limit < 1 || in.Limit > learningSyncMaxLimit {
		return LearningSyncResult{}, ErrInput
	}
	jobID := uuid()
	startedAt := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO learning_sync_jobs
 (id,provider,status,limit_per_subject,started_at_ms) VALUES(?,?,'running',?,?)`,
		jobID, provider, in.Limit, startedAt); err != nil {
		return LearningSyncResult{}, err
	}
	collector := s.learningCollector
	if collector == nil {
		collector = defaultLearningCollector{}
	}
	report, err := collector.Run(ctx, provider, in.Limit)
	if err != nil {
		_, _ = s.finishLearningSyncJob(context.WithoutCancel(ctx), jobID, "failed", 0, 0, 0, 0, 0, err.Error())
		return LearningSyncResult{}, err
	}
	status := learningSyncStatus(report)
	evaluated, shortlisted, needsReview, rejected := learningReportCounts(report)
	upserted, err := s.persistLearningReport(ctx, actorID, jobID, provider, in.Limit, status, report)
	if err != nil {
		_, _ = s.finishLearningSyncJob(context.WithoutCancel(ctx), jobID, "failed", evaluated, shortlisted, needsReview, rejected, upserted, err.Error())
		return LearningSyncResult{}, err
	}
	message := learningReportError(report)
	job, err := s.finishLearningSyncJob(context.WithoutCancel(ctx), jobID, status, evaluated, shortlisted, needsReview, rejected, upserted, message)
	if err != nil {
		return LearningSyncResult{}, err
	}
	sources := append([]learningaudit.SourceSummary(nil), report.Sources...)
	return LearningSyncResult{Job: job, Sources: sources, Upserted: upserted}, nil
}

func (s *Service) finishLearningSyncJob(ctx context.Context, jobID, status string, evaluated, shortlisted, needsReview, rejected, upserted int64, message string) (LearningSyncJob, error) {
	finishCtx, cancel := context.WithTimeout(ctx, learningSyncFinalizeWindow)
	defer cancel()
	finishedAt := time.Now().UnixMilli()
	message = limitRunes(message, 2000)
	result, err := s.db.ExecContext(finishCtx, `UPDATE learning_sync_jobs
 SET status=?,evaluated=?,shortlisted=?,needs_review=?,rejected=?,upserted=?,error_message=?,finished_at_ms=?
 WHERE id=?`,
		status, evaluated, shortlisted, needsReview, rejected, upserted, message, finishedAt, jobID)
	if err != nil {
		return LearningSyncJob{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return LearningSyncJob{}, err
	}
	if affected != 1 {
		return LearningSyncJob{}, sql.ErrNoRows
	}
	var job LearningSyncJob
	err = s.db.QueryRowContext(finishCtx, `SELECT id,provider,status,limit_per_subject,evaluated,shortlisted,needs_review,rejected,upserted,error_message,started_at_ms,COALESCE(finished_at_ms,0)
 FROM learning_sync_jobs WHERE id=?`, jobID).Scan(
		&job.ID, &job.Provider, &job.Status, &job.LimitPerSubject, &job.Evaluated,
		&job.Shortlisted, &job.NeedsReview, &job.Rejected, &job.Upserted,
		&job.ErrorMessage, &job.StartedAtMS, &job.FinishedAtMS,
	)
	return job, err
}

func normalizeLearningCandidate(candidate learningaudit.Candidate, now int64) ([]any, bool) {
	provider := strings.TrimSpace(candidate.Provider)
	externalID := limitRunes(candidate.ExternalID, 512)
	subject := string(candidate.Subject)
	decision := string(candidate.Decision)
	title := limitRunes(candidate.Title, 255)
	resourceURL := limitRunes(candidate.URL, 1024)
	if provider != "mit_learn" && provider != "oersi" || externalID == "" || title == "" || resourceURL == "" {
		return nil, false
	}
	switch candidate.Subject {
	case learningaudit.SubjectChinese, learningaudit.SubjectEnglish, learningaudit.SubjectAdvancedMath, learningaudit.SubjectComputerScience:
	default:
		return nil, false
	}
	switch candidate.Decision {
	case learningaudit.DecisionShortlist, learningaudit.DecisionNeedsReview, learningaudit.DecisionRejected:
	default:
		return nil, false
	}
	hash := strings.TrimSpace(candidate.BundleHash)
	if len(hash) != 64 {
		return nil, false
	}
	fetchedAt := now
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(candidate.FetchedAt)); err == nil {
		fetchedAt = parsed.UnixMilli()
	}
	freeStatus := strings.TrimSpace(candidate.FreeStatus)
	if freeStatus == "" {
		freeStatus = "unknown"
	}
	videoStatus := strings.TrimSpace(candidate.VideoStatus)
	if videoStatus == "" {
		videoStatus = "unknown"
	}
	videoAccess := strings.TrimSpace(candidate.VideoAccess)
	if videoAccess == "" {
		videoAccess = "unknown"
	}
	sampleCount := candidate.VideoSampleCount
	if sampleCount < 0 {
		sampleCount = 0
	}
	return []any{
		uuid(),
		provider,
		externalID,
		subject,
		decision,
		title,
		limitRunes(candidate.Description, 1200),
		resourceURL,
		limitRunes(candidate.ImageURL, 1024),
		limitRunes(candidate.ResourceType, 255),
		limitRunes(candidate.Organization, 255),
		limitRunes(candidate.Language, 80),
		limitRunes(freeStatus, 16),
		limitRunes(candidate.LicenseCode, 64),
		limitRunes(candidate.LicenseURL, 1024),
		limitRunes(videoStatus, 24),
		sampleCount,
		limitRunes(candidate.VideoSampleURL, 1024),
		limitRunes(candidate.VideoEmbedURL, 1024),
		limitRunes(videoAccess, 24),
		learningJSONList(candidate.Topics),
		learningJSONList(candidate.Evidence),
		learningJSONList(candidate.Issues),
		learningJSONList(candidate.ReviewNotes),
		hash,
		fetchedAt,
		now,
		now,
	}, true
}

const upsertLearningResourceSQL = `INSERT INTO learning_resources(
 id,provider,external_id,subject,machine_decision,title,description,url,image_url,resource_type,
 organization,language,free_status,license_code,license_url,video_status,video_sample_count,
 video_sample_url,video_embed_url,video_access,topics_json,evidence_json,issues_json,review_notes_json,
 bundle_hash,fetched_at_ms,review_status,review_note,created_at_ms,updated_at_ms,revision
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'pending','',?,?,1)
ON DUPLICATE KEY UPDATE
 revision=revision+IF(
   bundle_hash<>VALUES(bundle_hash) OR machine_decision<>VALUES(machine_decision)
   OR organization<>VALUES(organization) OR license_url<>VALUES(license_url)
   OR video_status<>VALUES(video_status) OR video_sample_count<>VALUES(video_sample_count)
   OR video_sample_url<>VALUES(video_sample_url) OR video_embed_url<>VALUES(video_embed_url)
   OR topics_json<>VALUES(topics_json) OR evidence_json<>VALUES(evidence_json)
   OR issues_json<>VALUES(issues_json) OR review_notes_json<>VALUES(review_notes_json),
   1,0
 ),
 machine_decision=VALUES(machine_decision),
 title=VALUES(title),
 description=VALUES(description),
 url=VALUES(url),
 image_url=VALUES(image_url),
 resource_type=VALUES(resource_type),
 organization=VALUES(organization),
 language=VALUES(language),
 free_status=VALUES(free_status),
 license_code=VALUES(license_code),
 license_url=VALUES(license_url),
 video_status=VALUES(video_status),
 video_sample_count=VALUES(video_sample_count),
 video_sample_url=VALUES(video_sample_url),
 video_embed_url=VALUES(video_embed_url),
 video_access=VALUES(video_access),
 topics_json=VALUES(topics_json),
 evidence_json=VALUES(evidence_json),
 issues_json=VALUES(issues_json),
 review_notes_json=VALUES(review_notes_json),
 bundle_hash=VALUES(bundle_hash),
 fetched_at_ms=VALUES(fetched_at_ms),
 updated_at_ms=VALUES(updated_at_ms)`

func (s *Service) persistLearningReport(ctx context.Context, actorID, jobID, provider string, limit int, status string, report learningaudit.Report) (int64, error) {
	var upserted int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		statement, err := tx.PrepareContext(ctx, upsertLearningResourceSQL)
		if err != nil {
			return err
		}
		defer statement.Close()
		now := time.Now().UnixMilli()
		for _, candidate := range report.Candidates {
			args, ok := normalizeLearningCandidate(candidate, now)
			if !ok {
				continue
			}
			if _, err = statement.ExecContext(ctx, args...); err != nil {
				return err
			}
			if err = attachLegacySubjectTagTx(ctx, tx, args[1].(string), args[2].(string), args[3].(string)); err != nil {
				return err
			}
			upserted++
		}
		evaluated, shortlisted, needsReview, rejected := learningReportCounts(report)
		return writeAudit(ctx, tx, actorID, "learning.sync", jobID, map[string]any{
			"provider":     provider,
			"limit":        limit,
			"status":       status,
			"evaluated":    evaluated,
			"shortlisted":  shortlisted,
			"needs_review": needsReview,
			"rejected":     rejected,
			"upserted":     upserted,
			"sources":      report.Sources,
			"generated_at": report.GeneratedAt,
		}, auditMeta{
			TargetType: "learning_sync",
			TargetID:   jobID,
			Reason:     "同步 " + learningProviderLabel(provider),
			RequestID:  jobID,
			Result:     status,
		})
	})
	return upserted, err
}

type learningResourceQuery struct {
	Keyword      string
	Subject      string
	Tag          string
	Decision     string
	ReviewStatus string
	Provider     string
	Page         int
	PageSize     int
}

func parseLearningResourceQuery(values url.Values) (learningResourceQuery, error) {
	query := learningResourceQuery{
		Keyword:      strings.TrimSpace(values.Get("q")),
		Subject:      strings.TrimSpace(values.Get("subject")),
		Tag:          strings.Join(strings.Fields(values.Get("tag")), " "),
		Decision:     strings.TrimSpace(values.Get("decision")),
		ReviewStatus: strings.TrimSpace(values.Get("review_status")),
		Page:         1,
		PageSize:     learningDefaultPageSize,
	}
	if utf8.RuneCountInString(query.Keyword) > 100 {
		return learningResourceQuery{}, ErrInput
	}
	if utf8.RuneCountInString(query.Tag) > 64 {
		return learningResourceQuery{}, ErrInput
	}
	switch learningaudit.SubjectCode(query.Subject) {
	case "", learningaudit.SubjectChinese, learningaudit.SubjectEnglish, learningaudit.SubjectAdvancedMath, learningaudit.SubjectComputerScience:
	default:
		return learningResourceQuery{}, ErrInput
	}
	switch learningaudit.Decision(query.Decision) {
	case "", learningaudit.DecisionShortlist, learningaudit.DecisionNeedsReview, learningaudit.DecisionRejected:
	default:
		return learningResourceQuery{}, ErrInput
	}
	switch query.ReviewStatus {
	case "", "pending", "approved", "rejected":
	default:
		return learningResourceQuery{}, ErrInput
	}
	if raw := strings.TrimSpace(values.Get("provider")); raw != "" {
		normalized, ok := normalizeLearningResourceProvider(raw)
		if !ok {
			return learningResourceQuery{}, ErrInput
		}
		query.Provider = normalized
	}
	if raw := strings.TrimSpace(values.Get("page")); raw != "" {
		page, err := strconv.Atoi(raw)
		if err != nil || page < 1 || page > learningMaxPage {
			return learningResourceQuery{}, ErrInput
		}
		query.Page = page
	}
	if raw := strings.TrimSpace(values.Get("page_size")); raw != "" {
		size, err := strconv.Atoi(raw)
		if err != nil || size < 1 || size > learningMaxPageSize {
			return learningResourceQuery{}, ErrInput
		}
		query.PageSize = size
	}
	return query, nil
}

const learningResourceColumns = `id,provider,external_id,subject,machine_decision,title,episode_title,description,url,image_url,
 resource_type,organization,language,free_status,license_code,license_url,video_status,video_sample_count,
 video_sample_url,video_embed_url,video_access,topics_json,evidence_json,issues_json,review_notes_json,
 bundle_hash,fetched_at_ms,review_status,review_note,reviewed_by,reviewed_at_ms,created_at_ms,updated_at_ms,revision`

func scanLearningResource(scanner rowScanner) (LearningResource, error) {
	item := LearningResource{Tags: []string{}}
	var topics, evidence, issues, notes []byte
	var reviewedBy sql.NullString
	var reviewedAt sql.NullInt64
	err := scanner.Scan(
		&item.ID, &item.Provider, &item.ExternalID, &item.Subject, &item.Decision,
		&item.Title, &item.EpisodeTitle, &item.Description, &item.URL, &item.ImageURL, &item.ResourceType,
		&item.Organization, &item.Language, &item.FreeStatus, &item.LicenseCode, &item.LicenseURL,
		&item.VideoStatus, &item.VideoSampleCount, &item.VideoSampleURL, &item.VideoEmbedURL,
		&item.VideoAccess, &topics, &evidence, &issues, &notes, &item.BundleHash,
		&item.FetchedAtMS, &item.ReviewStatus, &item.ReviewNote, &reviewedBy, &reviewedAt,
		&item.CreatedAtMS, &item.UpdatedAtMS, &item.Revision,
	)
	if err != nil {
		return LearningResource{}, err
	}
	item.ReviewedBy = reviewedBy.String
	item.ReviewedAtMS = reviewedAt.Int64
	item.Topics = parseLearningJSONList(topics)
	item.Evidence = parseLearningJSONList(evidence)
	item.Issues = parseLearningJSONList(issues)
	item.ReviewNotes = parseLearningJSONList(notes)
	return item, nil
}

func (s *Service) LearningResources(ctx context.Context, values url.Values) (LearningResourcePage, error) {
	query, err := parseLearningResourceQuery(values)
	if err != nil {
		return LearningResourcePage{}, err
	}
	groupSelect := `SELECT ` + learningCollectionKeySQL + ` AS collection_key,
 CASE WHEN MIN(learning_resources.machine_decision)=MAX(learning_resources.machine_decision)
   THEN MIN(learning_resources.machine_decision) ELSE 'needs_review' END AS group_decision,
 CASE WHEN MIN(learning_resources.review_status)=MAX(learning_resources.review_status)
   THEN MIN(learning_resources.review_status) ELSE 'pending' END AS group_review_status,
 MAX(LOCATE(LOWER(?),LOWER(CONCAT_WS(' ',learning_resources.title,learning_resources.episode_title,
   learning_resources.organization,learning_resources.external_id,learning_resources.description)))) AS keyword_score,
 MAX(tag_term.name=?) AS tag_score,
 MAX(learning_resources.subject=?) AS subject_score,
 MAX(learning_resources.provider=?) AS provider_score,
 MAX(learning_resources.updated_at_ms) AS updated_at_ms
 FROM learning_resources
 LEFT JOIN learning_resource_terms tag_link ON tag_link.resource_id=learning_resources.id
 LEFT JOIN catalog_terms tag_term ON tag_term.id=tag_link.term_id AND tag_term.kind='tag' AND tag_term.active=1
 GROUP BY ` + learningCollectionKeySQL
	scoreArgs := []any{query.Keyword, query.Tag, query.Subject, query.Provider}
	conditions := make([]string, 0, 6)
	filterArgs := make([]any, 0, 4)
	if query.Decision != "" {
		conditions = append(conditions, "group_decision=?")
		filterArgs = append(filterArgs, query.Decision)
	}
	if query.ReviewStatus != "" {
		conditions = append(conditions, "group_review_status=?")
		filterArgs = append(filterArgs, query.ReviewStatus)
	}
	if query.Keyword != "" {
		conditions = append(conditions, "keyword_score>0")
	}
	if query.Tag != "" {
		conditions = append(conditions, "tag_score=1")
	}
	if query.Subject != "" {
		conditions = append(conditions, "subject_score=1")
	}
	if query.Provider != "" {
		conditions = append(conditions, "provider_score=1")
	}
	havingSQL := ""
	if len(conditions) > 0 {
		havingSQL = " HAVING " + strings.Join(conditions, " AND ")
	}
	var total int64
	countArgs := append(append([]any{}, scoreArgs...), filterArgs...)
	if err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ("+groupSelect+havingSQL+") AS grouped", countArgs...).Scan(&total); err != nil {
		return LearningResourcePage{}, err
	}
	listSQL := `SELECT collection_key FROM (` + groupSelect + havingSQL + `) AS grouped
 ORDER BY FIELD(group_decision,'shortlist','needs_review','rejected'),
 FIELD(group_review_status,'pending','approved','rejected'),updated_at_ms DESC,collection_key
 LIMIT ? OFFSET ?`
	listArgs := append(append([]any{}, scoreArgs...), filterArgs...)
	listArgs = append(listArgs, query.PageSize, (query.Page-1)*query.PageSize)
	rows, err := s.db.QueryContext(ctx, listSQL, listArgs...)
	if err != nil {
		return LearningResourcePage{}, err
	}
	keys := make([]string, 0, query.PageSize)
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			_ = rows.Close()
			return LearningResourcePage{}, err
		}
		keys = append(keys, key)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return LearningResourcePage{}, err
	}
	_ = rows.Close()
	page := LearningResourcePage{
		Items:    []LearningResourceGroup{},
		Total:    total,
		Page:     query.Page,
		PageSize: query.PageSize,
	}
	page.Items, err = s.loadAdminLearningCollections(ctx, keys)
	if err != nil {
		return LearningResourcePage{}, err
	}
	page.AvailableTags, err = s.learningAvailableTags(ctx, false)
	if err != nil {
		return LearningResourcePage{}, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(group_decision='shortlist'),0),
 COALESCE(SUM(group_decision='needs_review'),0),
 COALESCE(SUM(group_decision='rejected'),0),
 COALESCE(SUM(group_review_status='pending'),0),
 COALESCE(SUM(group_review_status='approved'),0),
 COALESCE(SUM(group_review_status='rejected'),0),
 COALESCE(SUM(video_available_count>0),0)
 FROM (
 SELECT `+learningCollectionKeySQL+` AS collection_key,
 CASE WHEN MIN(machine_decision)=MAX(machine_decision) THEN MIN(machine_decision) ELSE 'needs_review' END AS group_decision,
 CASE WHEN MIN(review_status)=MAX(review_status) THEN MIN(review_status) ELSE 'pending' END AS group_review_status,
 SUM(video_status='available') AS video_available_count
 FROM learning_resources GROUP BY `+learningCollectionKeySQL+`
 ) AS grouped`).Scan(
		&page.Summary.Total, &page.Summary.Shortlisted, &page.Summary.NeedsReview,
		&page.Summary.Rejected, &page.Summary.PendingReview, &page.Summary.Approved,
		&page.Summary.ReviewRejected, &page.Summary.VideoAvailable,
	)
	if err != nil {
		return LearningResourcePage{}, err
	}
	return page, nil
}

// learningCollectionKeySQL groups approved Bilibili parts by BVID and keeps
// every other provider as its own single-item collection.
const learningCollectionKeySQL = `CASE WHEN learning_resources.provider='bilibili'
 THEN SUBSTRING_INDEX(SUBSTRING_INDEX(learning_resources.external_id, ':', 2), ':', -1)
 ELSE learning_resources.id END`

func learningCollectionKey(item LearningResource) string {
	if item.Provider == "bilibili" {
		if reference, err := bilibili.ParseExternalID(item.ExternalID); err == nil {
			return reference.BVID
		}
		if first := strings.Index(item.ExternalID, ":"); first >= 0 {
			segment := item.ExternalID[first+1:]
			if second := strings.Index(segment, ":"); second >= 0 {
				segment = segment[:second]
			}
			return segment
		}
		return item.ExternalID
	}
	return item.ID
}

func learningBilibiliPage(item LearningResource) int {
	if item.Provider != "bilibili" {
		return 0
	}
	reference, err := bilibili.ParseExternalID(item.ExternalID)
	if err != nil {
		return 0
	}
	return reference.Page
}

func aggregateLearningDecision(episodes []LearningResource) string {
	decision := episodes[0].Decision
	for _, episode := range episodes[1:] {
		if episode.Decision != decision {
			return string(learningaudit.DecisionNeedsReview)
		}
	}
	return decision
}

func aggregateLearningReviewStatus(episodes []LearningResource) string {
	status := episodes[0].ReviewStatus
	for _, episode := range episodes[1:] {
		if episode.ReviewStatus != status {
			return "pending"
		}
	}
	return status
}

func firstGroupText(episodes []LearningResource, pick func(LearningResource) string) string {
	for _, episode := range episodes {
		if value := strings.TrimSpace(pick(episode)); value != "" {
			return value
		}
	}
	return ""
}

func uniqueGroupStrings(episodes []LearningResource, pick func(LearningResource) []string) []string {
	items := []string{}
	seen := map[string]struct{}{}
	for _, episode := range episodes {
		for _, value := range pick(episode) {
			key := strings.ToLower(value)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			items = append(items, value)
		}
	}
	return items
}

func buildLearningResourceGroup(collectionID string, episodes []LearningResource, tagsByID map[string][]string) LearningResourceGroup {
	for index := range episodes {
		if tags := tagsByID[episodes[index].ID]; tags != nil {
			episodes[index].Tags = tags
		}
	}
	sort.SliceStable(episodes, func(i, j int) bool {
		leftPage, rightPage := learningBilibiliPage(episodes[i]), learningBilibiliPage(episodes[j])
		if leftPage != rightPage {
			return leftPage < rightPage
		}
		return episodes[i].ID < episodes[j].ID
	})
	head := episodes[0]
	title := head.Title
	if head.Provider == "bilibili" {
		title = bilibili.StripPageSuffix(head.Title)
	}
	group := LearningResourceGroup{
		CollectionID: collectionID,
		Provider:     head.Provider,
		Subject:      firstGroupText(episodes, func(item LearningResource) string { return item.Subject }),
		Tags:         uniqueGroupStrings(episodes, func(item LearningResource) []string { return item.Tags }),
		Decision:     aggregateLearningDecision(episodes),
		Title:        title,
		Description:  firstGroupText(episodes, func(item LearningResource) string { return item.Description }),
		URL:          firstGroupText(episodes, func(item LearningResource) string { return item.URL }),
		ImageURL:     firstGroupText(episodes, func(item LearningResource) string { return item.ImageURL }),
		ResourceType: firstGroupText(episodes, func(item LearningResource) string { return item.ResourceType }),
		Organization: firstGroupText(episodes, func(item LearningResource) string { return item.Organization }),
		Language:     firstGroupText(episodes, func(item LearningResource) string { return item.Language }),
		FreeStatus:   firstGroupText(episodes, func(item LearningResource) string { return item.FreeStatus }),
		LicenseCode:  firstGroupText(episodes, func(item LearningResource) string { return item.LicenseCode }),
		LicenseURL:   firstGroupText(episodes, func(item LearningResource) string { return item.LicenseURL }),
		Topics:       uniqueGroupStrings(episodes, func(item LearningResource) []string { return item.Topics }),
		Evidence:     uniqueGroupStrings(episodes, func(item LearningResource) []string { return item.Evidence }),
		Issues:       uniqueGroupStrings(episodes, func(item LearningResource) []string { return item.Issues }),
		ReviewNotes:  uniqueGroupStrings(episodes, func(item LearningResource) []string { return item.ReviewNotes }),
		ReviewStatus: aggregateLearningReviewStatus(episodes),
		ReviewNote:   head.ReviewNote,
		ReviewedBy:   head.ReviewedBy,
		ReviewedAtMS: head.ReviewedAtMS,
		FetchedAtMS:  head.FetchedAtMS,
		EpisodeCount: len(episodes),
		Episodes:     episodes,
	}
	for _, episode := range episodes {
		if episode.ReviewNote != head.ReviewNote {
			group.ReviewNote = ""
		}
		if episode.ReviewedBy != head.ReviewedBy {
			group.ReviewedBy = ""
		}
		if episode.ReviewedAtMS != head.ReviewedAtMS {
			group.ReviewedAtMS = 0
		}
		if episode.FetchedAtMS > group.FetchedAtMS {
			group.FetchedAtMS = episode.FetchedAtMS
		}
		if episode.UpdatedAtMS > group.UpdatedAtMS {
			group.UpdatedAtMS = episode.UpdatedAtMS
		}
		group.Revision += episode.Revision
		switch episode.ReviewStatus {
		case "approved":
			group.ApprovedCount++
		case "rejected":
			group.RejectedCount++
		default:
			group.PendingCount++
		}
		if episode.VideoStatus == "available" {
			group.VideoAvailableCount++
		}
	}
	return group
}

func (s *Service) loadAdminLearningCollections(ctx context.Context, keys []string) ([]LearningResourceGroup, error) {
	if len(keys) == 0 {
		return []LearningResourceGroup{}, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(keys)), ",")
	args := make([]any, len(keys))
	for index, key := range keys {
		args[index] = key
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+learningResourceColumns+`
 FROM learning_resources WHERE `+learningCollectionKeySQL+` IN (`+placeholders+`)
 ORDER BY `+learningCollectionKeySQL+`,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grouped := make(map[string][]LearningResource, len(keys))
	resourceIDs := []string{}
	for rows.Next() {
		item, scanErr := scanLearningResource(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		key := learningCollectionKey(item)
		grouped[key] = append(grouped[key], item)
		resourceIDs = append(resourceIDs, item.ID)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	tagsByID, err := loadLearningResourceTags(ctx, s.db, resourceIDs)
	if err != nil {
		return nil, err
	}
	groups := make([]LearningResourceGroup, 0, len(keys))
	for _, key := range keys {
		episodes := grouped[key]
		if len(episodes) == 0 {
			continue
		}
		groups = append(groups, buildLearningResourceGroup(key, episodes, tagsByID))
	}
	return groups, nil
}

func (s *Service) PublicLearningResources(ctx context.Context, values url.Values) (LearningCatalogPage, error) {
	query, err := parseLearningResourceQuery(values)
	if err != nil {
		return LearningCatalogPage{}, err
	}
	clauses := []string{"review_status='approved'"}
	args := make([]any, 0, 4)
	if query.Keyword != "" {
		clauses = append(clauses, "LOCATE(LOWER(?),LOWER(CONCAT_WS(' ',title,organization,external_id,description)))>0")
		args = append(args, query.Keyword)
	}
	if query.Subject != "" {
		clauses = append(clauses, "subject=?")
		args = append(args, query.Subject)
	}
	if query.Tag != "" {
		clauses = append(clauses, `EXISTS (
 SELECT 1 FROM learning_resource_terms tag_link
 JOIN catalog_terms tag_term ON tag_term.id=tag_link.term_id
 WHERE tag_link.resource_id=learning_resources.id AND tag_term.kind='tag'
   AND tag_term.active=1 AND tag_term.name=?)`)
		args = append(args, query.Tag)
	}
	where := strings.Join(clauses, " AND ")
	var total int64
	if err = s.db.QueryRowContext(ctx, "SELECT COUNT(DISTINCT "+learningCollectionKeySQL+") FROM learning_resources WHERE "+where, args...).Scan(&total); err != nil {
		return LearningCatalogPage{}, err
	}
	pageArgs := append(append([]any{}, args...), query.PageSize, (query.Page-1)*query.PageSize)
	keyRows, err := s.db.QueryContext(ctx, `SELECT `+learningCollectionKeySQL+` AS collection_key,MIN(title) AS sort_title
 FROM learning_resources WHERE `+where+`
 GROUP BY `+learningCollectionKeySQL+`
 ORDER BY sort_title,collection_key LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return LearningCatalogPage{}, err
	}
	keys := make([]string, 0, query.PageSize)
	for keyRows.Next() {
		var key, sortTitle string
		if err = keyRows.Scan(&key, &sortTitle); err != nil {
			_ = keyRows.Close()
			return LearningCatalogPage{}, err
		}
		keys = append(keys, key)
	}
	if err = keyRows.Err(); err != nil {
		_ = keyRows.Close()
		return LearningCatalogPage{}, err
	}
	_ = keyRows.Close()
	page := LearningCatalogPage{
		Items:    []LearningCatalogResource{},
		Total:    total,
		Page:     query.Page,
		PageSize: query.PageSize,
	}
	page.Items, err = s.loadPublicLearningCollections(ctx, keys)
	if err != nil {
		return LearningCatalogPage{}, err
	}
	page.AvailableTags, err = s.learningAvailableTags(ctx, true)
	if err != nil {
		return LearningCatalogPage{}, err
	}
	return page, nil
}

func (s *Service) PublicLearningCollection(ctx context.Context, collectionID string) (LearningCatalogResource, error) {
	collectionID = strings.TrimSpace(collectionID)
	if !bilibili.IsBVID(collectionID) && !identifier.MatchString(collectionID) {
		return LearningCatalogResource{}, ErrInput
	}
	items, err := s.loadPublicLearningCollections(ctx, []string{collectionID})
	if err != nil {
		return LearningCatalogResource{}, err
	}
	if len(items) == 0 {
		return LearningCatalogResource{}, sql.ErrNoRows
	}
	return items[0], nil
}

type publicLearningRow struct {
	collectionKey  string
	id             string
	provider       string
	externalID     string
	subject        string
	title          string
	episodeTitle   string
	description    string
	url            string
	imageURL       string
	resourceType   string
	organization   string
	language       string
	freeStatus     string
	licenseCode    string
	licenseURL     string
	videoStatus    string
	videoSampleCnt int
	videoSampleURL string
	videoEmbedURL  string
	videoAccess    string
	topics         []string
	fetchedAtMS    int64
	page           int
}

func (s *Service) loadPublicLearningCollections(ctx context.Context, keys []string) ([]LearningCatalogResource, error) {
	if len(keys) == 0 {
		return []LearningCatalogResource{}, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(keys)), ",")
	args := make([]any, len(keys))
	for index, key := range keys {
		args[index] = key
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+learningCollectionKeySQL+` AS collection_key,
 id,provider,external_id,subject,title,episode_title,description,url,image_url,resource_type,organization,language,
 free_status,license_code,license_url,video_status,video_sample_count,video_sample_url,video_embed_url,
 video_access,topics_json,fetched_at_ms
 FROM learning_resources WHERE review_status='approved' AND `+learningCollectionKeySQL+` IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grouped := make(map[string][]publicLearningRow, len(keys))
	resourceIDs := make([]string, 0, len(keys))
	for rows.Next() {
		var row publicLearningRow
		var topics []byte
		if err = rows.Scan(&row.collectionKey, &row.id, &row.provider, &row.externalID, &row.subject, &row.title,
			&row.episodeTitle,
			&row.description, &row.url, &row.imageURL, &row.resourceType, &row.organization, &row.language,
			&row.freeStatus, &row.licenseCode, &row.licenseURL, &row.videoStatus, &row.videoSampleCnt,
			&row.videoSampleURL, &row.videoEmbedURL, &row.videoAccess, &topics, &row.fetchedAtMS); err != nil {
			return nil, err
		}
		if row.provider == "bilibili" {
			reference, parseErr := bilibili.ParseExternalID(row.externalID)
			if parseErr != nil {
				continue
			}
			row.page = reference.Page
		}
		row.topics = parseLearningJSONList(topics)
		grouped[row.collectionKey] = append(grouped[row.collectionKey], row)
		resourceIDs = append(resourceIDs, row.id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	tagsByID, err := loadLearningResourceTags(ctx, s.db, resourceIDs)
	if err != nil {
		return nil, err
	}
	items := make([]LearningCatalogResource, 0, len(keys))
	for _, key := range keys {
		group := grouped[key]
		if len(group) == 0 {
			continue
		}
		sort.SliceStable(group, func(i, j int) bool {
			if group[i].page != group[j].page {
				return group[i].page < group[j].page
			}
			return group[i].id < group[j].id
		})
		head := group[0]
		episodes := make([]LearningCatalogEpisode, 0, len(group))
		seenTags := map[string]struct{}{}
		tags := make([]string, 0)
		for _, row := range group {
			itemKey := "video:0"
			if row.provider == "bilibili" {
				itemKey = bilibili.PageItemKey(row.page)
			}
			episodeTitle := row.title
			if row.provider == "bilibili" {
				episodeTitle = "P" + strconv.Itoa(row.page)
				if strings.TrimSpace(row.episodeTitle) != "" {
					episodeTitle = row.episodeTitle
				}
			}
			episodes = append(episodes, LearningCatalogEpisode{
				ID: row.id, ItemKey: itemKey, Page: row.page, Title: episodeTitle,
			})
			for _, tag := range tagsByID[row.id] {
				if _, exists := seenTags[tag]; exists {
					continue
				}
				seenTags[tag] = struct{}{}
				tags = append(tags, tag)
			}
		}
		title := head.title
		if head.provider == "bilibili" {
			title = bilibili.StripPageSuffix(head.title)
		}
		items = append(items, LearningCatalogResource{
			ID: head.id, CollectionID: key, Provider: head.provider, Subject: head.subject,
			Tags: tags, Title: title, Description: head.description, URL: head.url, ImageURL: head.imageURL,
			ResourceType: head.resourceType, Organization: head.organization, Language: head.language,
			FreeStatus: head.freeStatus, LicenseCode: head.licenseCode, LicenseURL: head.licenseURL,
			VideoStatus: head.videoStatus, VideoSampleCount: head.videoSampleCnt,
			VideoSampleURL: head.videoSampleURL, VideoEmbedURL: head.videoEmbedURL,
			VideoAccess: head.videoAccess, Topics: head.topics, FetchedAtMS: head.fetchedAtMS,
			EpisodeCount: len(episodes), Episodes: episodes,
		})
	}
	return items, nil
}

func (s *Service) PublicLearningPlayback(ctx context.Context, resourceID string) (LearningPlayback, error) {
	if !identifier.MatchString(resourceID) {
		return LearningPlayback{}, ErrInput
	}
	var provider, sampleURL, embedURL string
	if err := s.db.QueryRowContext(ctx, `SELECT provider,video_sample_url,video_embed_url
 FROM learning_resources WHERE id=? AND review_status='approved'`, resourceID).Scan(
		&provider, &sampleURL, &embedURL,
	); err != nil {
		return LearningPlayback{}, err
	}
	if mp4URL := learningaudit.NormalizeMP4URL(sampleURL); mp4URL != "" {
		return LearningPlayback{ResourceID: resourceID, URL: mp4URL}, nil
	}
	if provider == "mit_learn" {
		client := learningaudit.NewHTTPClient(learningHTTPTimeout)
		var resolveErr error
		for _, candidate := range []string{sampleURL, embedURL} {
			if !learningaudit.CanResolveMITOCWPage(candidate) {
				continue
			}
			mp4URL, err := learningaudit.ResolveMITOCWMP4(ctx, client, candidate)
			if err != nil {
				resolveErr = err
				slog.Warn("learning playback resolve failed", "resource_id", resourceID, "provider", provider, "error", err)
				continue
			}
			if mp4URL != "" {
				if _, updateErr := s.db.ExecContext(ctx,
					`UPDATE learning_resources SET video_sample_url=?,video_access='direct'
 WHERE id=? AND review_status='approved'`, mp4URL, resourceID,
				); updateErr != nil {
					slog.Warn("cache learning playback url failed", "resource_id", resourceID, "error", updateErr)
				}
				return LearningPlayback{ResourceID: resourceID, URL: mp4URL}, nil
			}
		}
		if resolveErr != nil {
			return LearningPlayback{
				ResourceID: resourceID,
				Reason:     "暂时无法解析此课程的 MP4 视频，请稍后重试",
			}, nil
		}
	}
	return LearningPlayback{
		ResourceID: resourceID,
		Reason:     "该课程暂未提供可直接播放的 MP4 文件",
	}, nil
}

func (s *Service) LearningRoomSource(ctx context.Context, resourceID string) (LearningRoomSource, error) {
	if !identifier.MatchString(resourceID) {
		return LearningRoomSource{}, ErrInput
	}
	var source LearningRoomSource
	var externalID string
	if err := s.db.QueryRowContext(ctx, `SELECT provider,external_id,title,episode_title,description,url,image_url,organization,license_code,license_url
 FROM learning_resources WHERE id=? AND review_status='approved'`, resourceID).Scan(
		&source.Provider, &externalID, &source.Title, &source.EpisodeTitle, &source.Description, &source.SourcePageURL, &source.ImageURL,
		&source.Organization, &source.LicenseCode, &source.LicenseURL,
	); err != nil {
		return LearningRoomSource{}, err
	}
	source.ResourceID = resourceID
	if source.Provider == "bilibili" {
		reference, parseErr := bilibili.ParseExternalID(externalID)
		if parseErr != nil {
			return LearningRoomSource{}, &LearningPlaybackUnavailableError{Reason: parseErr.Error()}
		}
		source.BVID = reference.BVID
		source.Page = reference.Page
		return source, nil
	}
	playback, err := s.PublicLearningPlayback(ctx, resourceID)
	if err != nil {
		return LearningRoomSource{}, err
	}
	if playback.URL == "" {
		reason := strings.TrimSpace(playback.Reason)
		if reason == "" {
			reason = "该课程暂未提供可直接播放的 MP4 文件"
		}
		return LearningRoomSource{}, &LearningPlaybackUnavailableError{Reason: reason}
	}
	source.MP4URL = playback.URL
	return source, nil
}

func (s *Service) LearningSyncJobs(ctx context.Context) (LearningSyncJobPage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,provider,status,limit_per_subject,evaluated,shortlisted,
 needs_review,rejected,upserted,error_message,started_at_ms,COALESCE(finished_at_ms,0)
 FROM learning_sync_jobs ORDER BY started_at_ms DESC,id DESC LIMIT 20`)
	if err != nil {
		return LearningSyncJobPage{}, err
	}
	defer rows.Close()
	page := LearningSyncJobPage{Items: []LearningSyncJob{}}
	for rows.Next() {
		var job LearningSyncJob
		if err = rows.Scan(
			&job.ID, &job.Provider, &job.Status, &job.LimitPerSubject, &job.Evaluated,
			&job.Shortlisted, &job.NeedsReview, &job.Rejected, &job.Upserted,
			&job.ErrorMessage, &job.StartedAtMS, &job.FinishedAtMS,
		); err != nil {
			return LearningSyncJobPage{}, err
		}
		page.Items = append(page.Items, job)
	}
	return page, rows.Err()
}

func (s *Service) UpdateLearningResource(ctx context.Context, actorID, resourceID string, in LearningResourceUpdate) (LearningResourceReviewResult, error) {
	in.ReviewStatus = strings.TrimSpace(in.ReviewStatus)
	in.ReviewNote = strings.TrimSpace(in.ReviewNote)
	if !identifier.MatchString(actorID) || !identifier.MatchString(resourceID) || in.Revision < 1 ||
		utf8.RuneCountInString(in.ReviewNote) > 1000 {
		return LearningResourceReviewResult{}, ErrInput
	}
	switch in.ReviewStatus {
	case "pending", "approved", "rejected":
	default:
		return LearningResourceReviewResult{}, ErrInput
	}
	var result LearningResourceReviewResult
	err := s.write(ctx, func(tx *sql.Tx) error {
		var title, previousStatus, previousNote string
		var previousRevision int64
		if err := tx.QueryRowContext(ctx, `SELECT title,review_status,review_note,revision
 FROM learning_resources WHERE id=? FOR UPDATE`, resourceID).Scan(
			&title, &previousStatus, &previousNote, &previousRevision,
		); err != nil {
			return err
		}
		if previousRevision != in.Revision {
			return ErrConflict
		}
		now := time.Now().UnixMilli()
		var reviewedBy any = actorID
		var reviewedAt any = now
		reviewedByText := actorID
		reviewedAtValue := now
		if in.ReviewStatus == "pending" {
			reviewedBy = nil
			reviewedAt = nil
			reviewedByText = ""
			reviewedAtValue = 0
		}
		updateSQL := `UPDATE learning_resources
 SET review_status=?,review_note=?,reviewed_by=?,reviewed_at_ms=?,updated_at_ms=?,revision=revision+1
 WHERE id=? AND revision=?`
		updated, err := tx.ExecContext(ctx, updateSQL,
			in.ReviewStatus, in.ReviewNote, reviewedBy, reviewedAt, now, resourceID, in.Revision)
		if err != nil {
			return err
		}
		affected, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return ErrConflict
		}
		nextRevision := previousRevision + 1
		requestID := uuid()
		if err = writeAudit(ctx, tx, actorID, "learning_resource.review", resourceID, map[string]any{
			"title":         title,
			"review_status": in.ReviewStatus,
			"review_note":   in.ReviewNote,
			"revision":      nextRevision,
		}, auditMeta{
			TargetType: "learning_resource",
			TargetID:   resourceID,
			Reason:     in.ReviewNote,
			RequestID:  requestID,
			Before: map[string]any{
				"review_status": previousStatus,
				"review_note":   previousNote,
				"revision":      previousRevision,
			},
			After: map[string]any{
				"review_status": in.ReviewStatus,
				"review_note":   in.ReviewNote,
				"revision":      nextRevision,
			},
		}); err != nil {
			return err
		}
		result = LearningResourceReviewResult{
			ID:           resourceID,
			ReviewStatus: in.ReviewStatus,
			ReviewNote:   in.ReviewNote,
			ReviewedBy:   reviewedByText,
			ReviewedAtMS: reviewedAtValue,
			Revision:     nextRevision,
		}
		return nil
	})
	if err != nil {
		return LearningResourceReviewResult{}, err
	}
	return result, nil
}

func validLearningCollectionID(value string) bool {
	return bilibili.IsBVID(value) || identifier.MatchString(value)
}

func learningCollectionWhere(collectionID string) (string, []any) {
	if bilibili.IsBVID(collectionID) {
		return `provider='bilibili' AND SUBSTRING_INDEX(SUBSTRING_INDEX(external_id, ':', 2), ':', -1)=?`,
			[]any{collectionID}
	}
	return "id=?", []any{collectionID}
}

type lockedLearningResource struct {
	id       string
	title    string
	revision int64
}

func lockLearningCollectionTx(ctx context.Context, tx *sql.Tx, collectionID string) ([]lockedLearningResource, int64, error) {
	where, args := learningCollectionWhere(collectionID)
	rows, err := tx.QueryContext(ctx,
		`SELECT id,title,revision FROM learning_resources WHERE `+where+` ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []lockedLearningResource{}
	var revisionSum int64
	for rows.Next() {
		var item lockedLearningResource
		if err = rows.Scan(&item.id, &item.title, &item.revision); err != nil {
			return nil, 0, err
		}
		items = append(items, item)
		revisionSum += item.revision
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(items) == 0 {
		return nil, 0, sql.ErrNoRows
	}
	return items, revisionSum, nil
}

func lockedLearningResourceIDs(items []lockedLearningResource) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.id)
	}
	return ids
}

func (s *Service) UpdateLearningCollection(
	ctx context.Context, actorID, collectionID string, in LearningResourceUpdate,
) (LearningResourceCollectionReviewResult, error) {
	collectionID = strings.TrimSpace(collectionID)
	in.ReviewStatus = strings.TrimSpace(in.ReviewStatus)
	in.ReviewNote = strings.TrimSpace(in.ReviewNote)
	if !identifier.MatchString(actorID) || !validLearningCollectionID(collectionID) || in.Revision < 1 ||
		utf8.RuneCountInString(in.ReviewNote) > 1000 {
		return LearningResourceCollectionReviewResult{}, ErrInput
	}
	switch in.ReviewStatus {
	case "pending", "approved", "rejected":
	default:
		return LearningResourceCollectionReviewResult{}, ErrInput
	}
	var result LearningResourceCollectionReviewResult
	err := s.write(ctx, func(tx *sql.Tx) error {
		items, revisionSum, err := lockLearningCollectionTx(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		if revisionSum != in.Revision {
			return ErrConflict
		}
		now := time.Now().UnixMilli()
		var reviewedBy any = actorID
		var reviewedAt any = now
		reviewedByText := actorID
		reviewedAtValue := now
		if in.ReviewStatus == "pending" {
			reviewedBy = nil
			reviewedAt = nil
			reviewedByText = ""
			reviewedAtValue = 0
		}
		where, whereArgs := learningCollectionWhere(collectionID)
		updateArgs := []any{in.ReviewStatus, in.ReviewNote, reviewedBy, reviewedAt, now}
		updateArgs = append(updateArgs, whereArgs...)
		updated, err := tx.ExecContext(ctx, `UPDATE learning_resources
 SET review_status=?,review_note=?,reviewed_by=?,reviewed_at_ms=?,updated_at_ms=?,revision=revision+1
 WHERE `+where, updateArgs...)
		if err != nil {
			return err
		}
		affected, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if affected != int64(len(items)) {
			return ErrConflict
		}
		nextRevision := revisionSum + int64(len(items))
		episodeIDs := lockedLearningResourceIDs(items)
		requestID := uuid()
		if err = writeAudit(ctx, tx, actorID, "learning_resource.review", collectionID, map[string]any{
			"collection_id": collectionID,
			"title":         items[0].title,
			"episode_ids":   episodeIDs,
			"episode_count": len(items),
			"review_status": in.ReviewStatus,
			"review_note":   in.ReviewNote,
			"revision":      nextRevision,
		}, auditMeta{
			TargetType: "learning_resource",
			TargetID:   collectionID,
			Reason:     in.ReviewNote,
			RequestID:  requestID,
			Before: map[string]any{
				"revision":      revisionSum,
				"episode_count": len(items),
			},
			After: map[string]any{
				"review_status": in.ReviewStatus,
				"review_note":   in.ReviewNote,
				"revision":      nextRevision,
				"episode_count": len(items),
			},
		}); err != nil {
			return err
		}
		result = LearningResourceCollectionReviewResult{
			CollectionID: collectionID,
			ReviewStatus: in.ReviewStatus,
			ReviewNote:   in.ReviewNote,
			ReviewedBy:   reviewedByText,
			ReviewedAtMS: reviewedAtValue,
			Revision:     nextRevision,
			EpisodeCount: len(items),
		}
		return nil
	})
	if err != nil {
		return LearningResourceCollectionReviewResult{}, err
	}
	return result, nil
}
