package operations

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"syncroom/internal/learningaudit"
)

type fakeLearningCollector struct {
	report learningaudit.Report
	err    error
	calls  int
}

func (f *fakeLearningCollector) Run(context.Context, string, int) (learningaudit.Report, error) {
	f.calls++
	return f.report, f.err
}

func TestLearningProviderAndQueryValidation(t *testing.T) {
	for raw, want := range map[string]string{
		"all":       "all",
		"mit":       "mit_learn",
		"mit_learn": "mit_learn",
		"OERSI":     "oersi",
	} {
		got, ok := normalizeLearningProvider(raw)
		if !ok || got != want {
			t.Fatalf("provider %q = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "tmdb", "zhihu"} {
		if _, ok := normalizeLearningProvider(raw); ok {
			t.Fatalf("provider %q accepted", raw)
		}
	}
	query, err := parseLearningResourceQuery(url.Values{
		"q":             {" calculus "},
		"subject":       {"advanced_math"},
		"decision":      {"shortlist"},
		"review_status": {"pending"},
		"provider":      {"mit"},
		"page":          {"2"},
		"page_size":     {"30"},
	})
	if err != nil || query.Keyword != "calculus" || query.Provider != "mit_learn" ||
		query.Page != 2 || query.PageSize != 30 {
		t.Fatalf("query parsing: %+v, %v", query, err)
	}
	bilibili, err := parseLearningResourceQuery(url.Values{"provider": {"bilibili"}})
	if err != nil || bilibili.Provider != "bilibili" {
		t.Fatalf("bilibili provider filter: %+v, %v", bilibili, err)
	}
	defaults, err := parseLearningResourceQuery(url.Values{})
	if err != nil || defaults.Page != 1 || defaults.PageSize != learningDefaultPageSize {
		t.Fatalf("query defaults: %+v, %v", defaults, err)
	}
	for _, values := range []url.Values{
		{"subject": {"topology"}},
		{"decision": {"published"}},
		{"review_status": {"online"}},
		{"provider": {"all"}},
		{"provider": {"tmdb"}},
		{"page": {"0"}},
		{"page": {"10001"}},
		{"page_size": {"51"}},
		{"page_size": {"invalid"}},
		{"q": {strings.Repeat("课", 101)}},
	} {
		if _, err = parseLearningResourceQuery(values); !errors.Is(err, ErrInput) {
			t.Fatalf("invalid query %v accepted", values)
		}
	}
}

func TestLearningSyncStatus(t *testing.T) {
	okSource := learningaudit.SourceSummary{Provider: "mit_learn", Evaluated: 2, Shortlisted: 1, NeedsReview: 1}
	failedSource := learningaudit.SourceSummary{Provider: "oersi", Error: "TLS timeout"}
	if got := learningSyncStatus(learningaudit.Report{Sources: []learningaudit.SourceSummary{okSource}}); got != "success" {
		t.Fatalf("success status = %q", got)
	}
	if got := learningSyncStatus(learningaudit.Report{
		Sources:    []learningaudit.SourceSummary{okSource, failedSource},
		Candidates: []learningaudit.Candidate{{Provider: "mit_learn"}},
	}); got != "partial" {
		t.Fatalf("partial status = %q", got)
	}
	if got := learningSyncStatus(learningaudit.Report{Sources: []learningaudit.SourceSummary{failedSource}}); got != "failed" {
		t.Fatalf("failed status = %q", got)
	}
	if got := learningSyncStatus(learningaudit.Report{}); got != "failed" {
		t.Fatalf("empty status = %q", got)
	}
	if message := learningReportError(learningaudit.Report{Sources: []learningaudit.SourceSummary{
		okSource,
		failedSource,
		failedSource,
	}}); message != "OERSI：TLS timeout" {
		t.Fatalf("error message = %q", message)
	}
}

func TestNormalizeLearningCandidate(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC).UnixMilli()
	candidate := learningaudit.Candidate{
		Provider:         "mit_learn",
		ExternalID:       "123",
		Subject:          learningaudit.SubjectAdvancedMath,
		Decision:         learningaudit.DecisionShortlist,
		Title:            strings.Repeat("课", 300),
		Description:      "微积分课程",
		URL:              "https://ocw.mit.edu/courses/test",
		FreeStatus:       "yes",
		VideoStatus:      "available",
		VideoSampleCount: 2,
		VideoAccess:      "page",
		BundleHash:       strings.Repeat("a", 64),
		FetchedAt:        "2026-12-21T00:00:00Z",
	}
	values, ok := normalizeLearningCandidate(candidate, now)
	if !ok || len(values) != 28 {
		t.Fatalf("normalized candidate: ok=%v len=%d", ok, len(values))
	}
	if got := values[5].(string); len([]rune(got)) != 255 {
		t.Fatalf("title length = %d", len([]rune(got)))
	}
	if got := values[25].(int64); got != time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("fetched time = %d", got)
	}
	candidate.BundleHash = "short"
	if _, ok = normalizeLearningCandidate(candidate, now); ok {
		t.Fatal("short bundle hash accepted")
	}
	candidate.BundleHash = strings.Repeat("a", 64)
	candidate.Subject = "topology"
	if _, ok = normalizeLearningCandidate(candidate, now); ok {
		t.Fatal("unsupported subject accepted")
	}
}

func TestLearningAuditTypes(t *testing.T) {
	if got := inferTargetType("learning.sync"); got != "learning_sync" {
		t.Fatalf("sync target type = %q", got)
	}
	if got := inferTargetType("learning_resource.review"); got != "learning_resource" {
		t.Fatalf("review target type = %q", got)
	}
	for _, targetType := range []string{"learning_resource", "learning_sync"} {
		condition, ok := legacyAuditTargetTypeFilter(targetType)
		if !ok || condition == "" {
			t.Fatalf("audit filter %q not supported", targetType)
		}
	}
}

func TestMySQLLearningResourceWorkflow(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	suffix := strings.ReplaceAll(uuid(), "-", "")[:12]
	actorID := uuid()
	firstExternalID := "learning-test-" + suffix + "-1"
	secondExternalID := "learning-test-" + suffix + "-2"
	jobIDs := make([]string, 0, 2)
	defer func() {
		_, _ = db.Exec("DELETE FROM operation_audit WHERE actor=?", actorID)
		for _, id := range jobIDs {
			_, _ = db.Exec("DELETE FROM operation_audit WHERE target_id=?", id)
			_, _ = db.Exec("DELETE FROM learning_sync_jobs WHERE id=?", id)
		}
		_, _ = db.Exec("DELETE FROM learning_resources WHERE external_id IN (?,?)", firstExternalID, secondExternalID)
	}()
	first := learningaudit.Candidate{
		Provider:         "mit_learn",
		ExternalID:       firstExternalID,
		Subject:          learningaudit.SubjectAdvancedMath,
		Decision:         learningaudit.DecisionShortlist,
		Title:            "微积分测试课程 " + suffix,
		Description:      "用于验证学习资源入库的课程",
		URL:              "https://example.com/learning/" + suffix + "/1",
		ImageURL:         "https://example.com/cover/" + suffix + ".jpg",
		ResourceType:     "course",
		Organization:     "MIT OpenCourseWare",
		Language:         "en",
		FreeStatus:       "yes",
		LicenseCode:      "CC",
		VideoStatus:      "available",
		VideoSampleCount: 2,
		VideoSampleURL:   "https://example.com/video/" + suffix + ".mp4",
		VideoAccess:      "direct",
		Topics:           []string{"微积分"},
		Evidence:         []string{"subject_confirmed_by_title_or_topic"},
		Issues:           []string{},
		ReviewNotes:      []string{"核对许可"},
		BundleHash:       strings.Repeat("a", 64),
		FetchedAt:        "2026-12-21T00:00:00Z",
	}
	second := first
	second.ExternalID = secondExternalID
	second.Subject = learningaudit.SubjectEnglish
	second.Decision = learningaudit.DecisionRejected
	second.Title = "英语测试课程 " + suffix
	second.Issues = []string{"no_video"}
	report := learningaudit.Report{
		GeneratedAt: "2026-12-21T00:00:00Z",
		Sources: []learningaudit.SourceSummary{{
			Provider: "mit_learn", Evaluated: 2, Shortlisted: 1, Rejected: 1,
		}},
		Candidates: []learningaudit.Candidate{first, second},
	}
	collector := &fakeLearningCollector{report: report}
	service := New(db, 1024, 3)
	service.learningCollector = collector

	synced, err := service.SyncLearningResources(ctx, actorID, LearningSyncInput{Provider: "mit", Limit: 10})
	if err != nil {
		t.Fatal("first sync", err)
	}
	jobIDs = append(jobIDs, synced.Job.ID)
	if synced.Job.Status != "success" || synced.Upserted != 2 || synced.Job.Shortlisted != 1 || synced.Job.Rejected != 1 {
		t.Fatalf("first sync result: %+v", synced)
	}
	publicPage, err := service.PublicLearningResources(ctx, url.Values{"q": {suffix}})
	if err != nil || publicPage.Total != 0 || len(publicPage.Items) != 0 {
		t.Fatalf("unapproved resources exposed publicly: %+v, %v", publicPage, err)
	}

	page, err := service.LearningResources(ctx, url.Values{
		"q": {suffix}, "subject": {"advanced_math"}, "decision": {"shortlist"},
	})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Summary.Total != 2 ||
		page.Summary.Shortlisted != 1 || page.Summary.Rejected != 1 || page.Summary.PendingReview != 2 {
		t.Fatalf("resource page: %+v, %v", page, err)
	}
	resource := page.Items[0]
	if resource.ReviewStatus != "pending" || resource.VideoSampleCount != 2 || len(resource.Topics) != 1 {
		t.Fatalf("resource row: %+v", resource)
	}
	reviewed, err := service.UpdateLearningResource(ctx, actorID, resource.ID, LearningResourceUpdate{
		ReviewStatus: "approved", ReviewNote: "许可与视频入口已人工核对", Revision: resource.Revision,
	})
	if err != nil || reviewed.ReviewStatus != "approved" || reviewed.Revision != resource.Revision+1 {
		t.Fatalf("review update: %+v, %v", reviewed, err)
	}
	publicPage, err = service.PublicLearningResources(ctx, url.Values{
		"q": {suffix}, "subject": {"advanced_math"},
	})
	if err != nil || publicPage.Total != 1 || len(publicPage.Items) != 1 ||
		publicPage.Items[0].ID != resource.ID || len(publicPage.Items[0].Topics) != 1 {
		t.Fatalf("approved resource not exposed publicly: %+v, %v", publicPage, err)
	}
	playback, err := service.PublicLearningPlayback(ctx, resource.ID)
	if err != nil || playback.URL != "https://example.com/video/"+suffix+".mp4" || playback.Reason != "" {
		t.Fatalf("approved resource playback: %+v, %v", playback, err)
	}
	roomSource, err := service.LearningRoomSource(ctx, resource.ID)
	if err != nil || roomSource.ResourceID != resource.ID || roomSource.Title != resource.Title ||
		roomSource.MP4URL != playback.URL || roomSource.SourcePageURL != resource.URL {
		t.Fatalf("approved room source: %+v, %v", roomSource, err)
	}

	report.Candidates[0].Description = "来源描述已有更新"
	report.Candidates[0].BundleHash = strings.Repeat("b", 64)
	collector.report = report
	syncedAgain, err := service.SyncLearningResources(ctx, actorID, LearningSyncInput{Provider: "mit_learn", Limit: 10})
	if err != nil {
		t.Fatal("second sync", err)
	}
	jobIDs = append(jobIDs, syncedAgain.Job.ID)
	page, err = service.LearningResources(ctx, url.Values{"q": {suffix}, "subject": {"advanced_math"}})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("reload page: %+v, %v", page, err)
	}
	resource = page.Items[0]
	if resource.ReviewStatus != "approved" || resource.ReviewNote != "许可与视频入口已人工核对" ||
		resource.Description != "来源描述已有更新" || resource.Revision != reviewed.Revision+1 {
		t.Fatalf("sync should preserve review and bump revision: %+v", resource)
	}
	publicPage, err = service.PublicLearningResources(ctx, url.Values{"q": {suffix}})
	if err != nil || publicPage.Total != 1 || publicPage.Items[0].Description != "来源描述已有更新" {
		t.Fatalf("public resource after resync: %+v, %v", publicPage, err)
	}
	if _, err = service.UpdateLearningResource(ctx, actorID, resource.ID, LearningResourceUpdate{
		ReviewStatus: "rejected", ReviewNote: "过期修订", Revision: resource.Revision - 1,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale review accepted: %v", err)
	}
	jobs, err := service.LearningSyncJobs(ctx)
	if err != nil || len(jobs.Items) < 2 || jobs.Items[0].ID != syncedAgain.Job.ID || jobs.Items[0].Status != "success" {
		t.Fatalf("sync jobs: %+v, %v", jobs, err)
	}
	var auditCount int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM operation_audit
 WHERE (actor=? AND action IN ('learning.sync','learning_resource.review'))`, actorID).Scan(&auditCount); err != nil {
		t.Fatal("audit count", err)
	}
	if auditCount < 3 {
		t.Fatalf("learning audit count = %d, want at least 3", auditCount)
	}
}
