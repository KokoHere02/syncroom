package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"syncroom/internal/bilibili"
)

type fakeBilibiliGateway struct {
	media       bilibili.ResolvedMedia
	metadata    bilibili.VideoMetadata
	metadataErr error
	searches    int
	resolves    int
}

func (f *fakeBilibiliGateway) Search(context.Context, string, int) (bilibili.SearchPage, error) {
	f.searches++
	return bilibili.SearchPage{Items: []bilibili.SearchItem{}, Page: 1}, nil
}

func (f *fakeBilibiliGateway) ResolveInput(context.Context, string) (bilibili.ResolvedMedia, error) {
	f.resolves++
	return f.media, nil
}

func (f *fakeBilibiliGateway) Metadata(context.Context, string) (bilibili.VideoMetadata, error) {
	return f.metadata, f.metadataErr
}

func TestNormalizeBilibiliImport(t *testing.T) {
	item, reason := normalizeBilibiliImport(BilibiliImportItem{
		BVID: "BV1xx411c7mD", Page: 3, Title: strings.Repeat("课", 300),
		Author: "数学老师", DurationMS: 120000, CoverURL: "https://i0.hdslb.com/a.jpg",
	})
	if reason != "" {
		t.Fatal(reason)
	}
	if item.reference.BVID != "BV1xx411c7mD" || item.reference.Page != 3 ||
		strings.HasSuffix(item.title, " · P3") || len([]rune(item.title)) != 255 {
		t.Fatalf("normalized item = %+v", item)
	}
	suffixed, reason := normalizeBilibiliImport(BilibiliImportItem{
		BVID: "BV1xx411c7mD", Page: 3, Title: "线性代数 · P3", DurationMS: 120000,
	})
	if reason != "" || suffixed.title != "线性代数" {
		t.Fatalf("suffixed title = %+v, %v", suffixed, reason)
	}
	for _, invalid := range []BilibiliImportItem{
		{BVID: "bad", Page: 1, Title: "课程"},
		{BVID: "BV1xx411c7mD", Page: 0, Title: "课程"},
		{BVID: "BV1xx411c7mD", Page: 1, Title: ""},
	} {
		if _, reason = normalizeBilibiliImport(invalid); reason == "" {
			t.Fatalf("invalid import item accepted: %+v", invalid)
		}
	}
}

func TestBilibiliPreviewStripsTemporaryURL(t *testing.T) {
	gateway := &fakeBilibiliGateway{media: bilibili.ResolvedMedia{
		BVID: "BV1xx411c7mD", Page: 2, Title: "线性代数", Author: "数学老师",
		DurationMS: 1800000, Delivery: "mp4", URL: "https://cdn.example.com/private-token.mp4",
		ExpiresAtMS: 1800000060000, QualityLabel: "720P",
	}}
	service := &Service{bilibiliGateway: gateway}
	preview, err := service.PreviewBilibili(context.Background(), "https://www.bilibili.com/video/BV1xx411c7mD?p=2")
	if err != nil || !preview.Playable || preview.BVID != "BV1xx411c7mD" || preview.Page != 2 ||
		preview.Delivery != "mp4" || len(preview.Parts) != 1 {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if _, err = service.PreviewBilibili(context.Background(), strings.Repeat("x", 2049)); !errors.Is(err, ErrInput) {
		t.Fatalf("oversized preview input error = %v", err)
	}
	if _, err = service.SearchBilibili(context.Background(), "线代", 0); !errors.Is(err, ErrInput) || gateway.searches != 0 {
		t.Fatalf("invalid search page accepted: %v", err)
	}
}

func TestBilibiliPreviewExpandsCollectionAndParts(t *testing.T) {
	gateway := &fakeBilibiliGateway{
		media: bilibili.ResolvedMedia{
			BVID: "BV1xx411c7mD", Page: 1, Title: "合集第一讲", Author: "数学老师",
			DurationMS: 600000, Delivery: "mp4", URL: "https://cdn.example.com/private-token.mp4",
			ExpiresAtMS: 1800000060000, QualityLabel: "1080P",
		},
		metadata: bilibili.VideoMetadata{
			BVID: "BV1xx411c7mD", Title: "数学合集", Description: "课程合集", Author: "数学老师",
			CoverURL: "https://i0.hdslb.com/cover.jpg", CollectionTitle: "高等数学全集",
			Episodes: []bilibili.Episode{
				{BVID: "BV1xx411c7mD", Page: 1, Title: "第一讲上", VideoTitle: "合集第一讲", DurationMS: 300000},
				{BVID: "BV1xx411c7mD", Page: 2, Title: "第一讲下", VideoTitle: "合集第一讲", DurationMS: 300000},
				{BVID: "BV1yy411c7mD", Page: 1, Title: "第二讲", VideoTitle: "合集第二讲", DurationMS: 900000},
			},
		},
	}
	service := &Service{bilibiliGateway: gateway}
	preview, err := service.PreviewBilibili(context.Background(), "https://www.bilibili.com/video/BV1xx411c7mD?p=1")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Title != "数学合集" || preview.CollectionTitle != "高等数学全集" ||
		preview.DurationMS != 300000 || len(preview.Episodes) != 3 || preview.Episodes[2].BVID != "BV1yy411c7mD" {
		t.Fatalf("preview = %+v", preview)
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-token") || strings.Contains(string(encoded), `"url"`) {
		t.Fatalf("preview leaked temporary media URL: %s", encoded)
	}
}

func TestBilibiliPreviewFallsBackWhenMetadataFails(t *testing.T) {
	gateway := &fakeBilibiliGateway{
		media: bilibili.ResolvedMedia{
			BVID: "BV1xx411c7mD", Page: 2, Title: "线性代数", Author: "数学老师",
			DurationMS: 1800000, Delivery: "hls", URL: "https://cdn.example.com/master.m3u8",
			ExpiresAtMS: 1800000060000,
			Parts: []bilibili.Part{
				{Page: 1, Title: "第一讲", DurationMS: 900000},
				{Page: 2, Title: "第二讲", DurationMS: 900000},
			},
		},
		metadataErr: errors.New("metadata unavailable"),
	}
	service := &Service{bilibiliGateway: gateway}
	preview, err := service.PreviewBilibili(context.Background(), "https://www.bilibili.com/video/BV1xx411c7mD?p=2")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Title != "线性代数" || preview.Page != 2 || preview.DurationMS != 900000 ||
		len(preview.Parts) != 2 || len(preview.Episodes) != 2 || preview.Episodes[1].Page != 2 ||
		preview.Episodes[1].Title != "第二讲" {
		t.Fatalf("fallback preview = %+v", preview)
	}
}

func TestListBilibiliEpisodesUsesMetadataWithoutResolve(t *testing.T) {
	gateway := &fakeBilibiliGateway{
		metadata: bilibili.VideoMetadata{
			BVID: "BV1xx411c7mD", Title: "Java 全套课程", Description: "课程简介",
			Author: "黑马程序员", CoverURL: "https://i0.hdslb.com/cover.jpg",
			DurationMS: 3600000,
			Parts: []bilibili.Part{
				{Page: 1, Title: "第一讲", DurationMS: 1200000},
				{Page: 2, Title: "第二讲", DurationMS: 1800000},
			},
		},
	}
	service := &Service{bilibiliGateway: gateway}
	episodes, err := service.ListBilibiliEpisodes(context.Background(), "BV1xx411c7mD", 2)
	if err != nil {
		t.Fatal(err)
	}
	if gateway.resolves != 0 {
		t.Fatalf("episodes endpoint called resolve %d times", gateway.resolves)
	}
	if episodes.BVID != "BV1xx411c7mD" || episodes.Page != 2 || episodes.DurationMS != 1800000 ||
		len(episodes.Parts) != 2 || len(episodes.Episodes) != 2 ||
		episodes.Episodes[1].Title != "第二讲" || episodes.Title != "Java 全套课程" {
		t.Fatalf("episodes = %+v", episodes)
	}
	if _, err = service.ListBilibiliEpisodes(context.Background(), "BV1xx411c7mD", 0); !errors.Is(err, ErrInput) {
		t.Fatalf("invalid page error = %v", err)
	}
}

func TestListBilibiliEpisodesExpandsCollectionAndAddsCurrent(t *testing.T) {
	gateway := &fakeBilibiliGateway{
		metadata: bilibili.VideoMetadata{
			BVID: "BV1xx411c7mD", Title: "合集入口", Author: "主讲人",
			CollectionTitle: "Java 入门全集",
			Episodes: []bilibili.Episode{
				{BVID: "BV1aa411c7mD", Page: 1, Title: "上", VideoTitle: "第一讲", DurationMS: 300000},
				{BVID: "BV1aa411c7mD", Page: 2, Title: "下", VideoTitle: "第一讲", DurationMS: 300000},
			},
		},
	}
	service := &Service{bilibiliGateway: gateway}
	episodes, err := service.ListBilibiliEpisodes(context.Background(), "BV1xx411c7mD", 3)
	if err != nil {
		t.Fatal(err)
	}
	if episodes.CollectionTitle != "Java 入门全集" || len(episodes.Episodes) != 3 ||
		episodes.Episodes[0].BVID != "BV1xx411c7mD" || episodes.Episodes[0].Page != 3 ||
		episodes.Episodes[0].Title != "P3" || episodes.DurationMS != 0 {
		t.Fatalf("episodes = %+v", episodes)
	}
}

type fakeLearningVerifier struct {
	calls int
	err   error
}

func (f *fakeLearningVerifier) VerifyBilibili(context.Context, string, int) (bilibili.Verification, error) {
	f.calls++
	if f.err != nil {
		return bilibili.Verification{}, f.err
	}
	return bilibili.Verification{Delivery: "mp4", DurationMS: 1800000, QualityLabel: "720P"}, nil
}

func TestMySQLBilibiliImportAndApproval(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	actorID := uuid()
	externalID := bilibili.ExternalID(bilibili.Reference{BVID: "BV1xx411c7mD", Page: 2})
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM operation_audit WHERE actor=?", actorID)
		_, _ = db.Exec("DELETE FROM learning_resources WHERE provider='bilibili' AND external_id=?", externalID)
	})
	service := New(db, 1024, 3)
	verifier := &fakeLearningVerifier{}
	service.ConfigureLearningPlaybackVerifier(verifier)
	input := BilibiliImportInput{
		Tags: []string{"高等数学", "线性代数"},
		Items: []BilibiliImportItem{{
			BVID: "BV1xx411c7mD", Page: 2, Title: "线性代数第二讲", EpisodeTitle: "第二讲 矩阵与线性变换",
			Author: "数学老师", DurationMS: 1800000, Description: "矩阵与线性变换",
			CoverURL: "https://i0.hdslb.com/test.jpg",
		}},
	}
	first, err := service.ImportBilibili(ctx, actorID, input)
	if err != nil || first.Created != 1 || first.Existing != 0 || first.Skipped != 0 {
		t.Fatalf("first import = %+v, %v", first, err)
	}
	second, err := service.ImportBilibili(ctx, actorID, input)
	if err != nil || second.Created != 0 || second.Existing != 1 {
		t.Fatalf("duplicate import = %+v, %v", second, err)
	}
	var resourceID, title, episodeTitle, pageURL, videoStatus, sampleURL, reviewStatus string
	var reviewedBy, reviewNote string
	var reviewedAtMS sql.NullInt64
	var revision int64
	if err = db.QueryRowContext(ctx, `SELECT id,title,episode_title,url,video_status,video_sample_url,review_status,review_note,reviewed_by,reviewed_at_ms,revision
 FROM learning_resources WHERE provider='bilibili' AND external_id=?`, externalID).Scan(
		&resourceID, &title, &episodeTitle, &pageURL, &videoStatus, &sampleURL, &reviewStatus, &reviewNote,
		&reviewedBy, &reviewedAtMS, &revision,
	); err != nil {
		t.Fatal(err)
	}
	if title != "线性代数第二讲" || pageURL != "https://www.bilibili.com/video/BV1xx411c7mD?p=2" ||
		videoStatus != "unknown" || sampleURL != "" || reviewStatus != "approved" {
		t.Fatalf("imported row: title=%q url=%q video=%q sample=%q review=%q", title, pageURL, videoStatus, sampleURL, reviewStatus)
	}
	if reviewedBy != actorID || !reviewedAtMS.Valid || reviewedAtMS.Int64 <= 0 || reviewNote != "手动导入，视为人工审核通过" {
		t.Fatalf("imported review evidence: by=%q at=%v note=%q", reviewedBy, reviewedAtMS, reviewNote)
	}
	if episodeTitle != "第二讲 矩阵与线性变换" {
		t.Fatalf("imported episode title = %q", episodeTitle)
	}
	adminPage, err := service.LearningResources(ctx, url.Values{"q": {externalID}, "tag": {"线性代数"}})
	if err != nil || adminPage.Total != 1 || len(adminPage.Items) != 1 || len(adminPage.Items[0].Tags) != 2 {
		t.Fatalf("tagged admin page = %+v, %v", adminPage, err)
	}
	publicPage, err := service.PublicLearningResources(ctx, url.Values{"tag": {"线性代数"}})
	if err != nil || publicPage.Total != 1 {
		t.Fatalf("imported resource not exposed publicly: %+v, %v", publicPage, err)
	}
	tagUpdate, err := service.UpdateLearningResourceTags(ctx, actorID, resourceID, LearningResourceTagsUpdate{
		Tags: []string{"计算机", "Python"}, Revision: revision,
	})
	if err != nil || tagUpdate.Revision != revision+1 || len(tagUpdate.Tags) != 2 {
		t.Fatalf("tag update = %+v, %v", tagUpdate, err)
	}
	revision = tagUpdate.Revision
	verified, err := service.VerifyBilibiliPlayback(ctx, actorID, resourceID)
	if err != nil || !verified.Playable || verified.DurationMS != 1800000 || verifier.calls != 1 {
		t.Fatalf("verification = %+v, calls=%d, err=%v", verified, verifier.calls, err)
	}
	if err = db.QueryRowContext(ctx, `SELECT video_status,revision FROM learning_resources WHERE id=?`,
		resourceID).Scan(&videoStatus, &revision); err != nil {
		t.Fatal(err)
	}
	if videoStatus != "available" || revision != tagUpdate.Revision+1 {
		t.Fatalf("manual verification evidence: video=%q revision=%d", videoStatus, revision)
	}
	rejected, err := service.UpdateLearningResource(ctx, actorID, resourceID, LearningResourceUpdate{
		ReviewStatus: "rejected", ReviewNote: "暂不下发", Revision: revision,
	})
	if err != nil || rejected.ReviewStatus != "rejected" || verifier.calls != 1 {
		t.Fatalf("rejection = %+v, calls=%d, err=%v", rejected, verifier.calls, err)
	}
	publicPage, err = service.PublicLearningResources(ctx, url.Values{"tag": {"Python"}})
	if err != nil || publicPage.Total != 0 {
		t.Fatalf("rejected resource exposed: %+v, %v", publicPage, err)
	}
	approved, err := service.UpdateLearningResource(ctx, actorID, resourceID, LearningResourceUpdate{
		ReviewStatus: "approved", ReviewNote: "人工复核通过", Revision: rejected.Revision,
	})
	if err != nil || approved.ReviewStatus != "approved" || verifier.calls != 1 {
		t.Fatalf("approval = %+v, calls=%d, err=%v", approved, verifier.calls, err)
	}
	var videoAccess string
	if err = db.QueryRowContext(ctx, `SELECT video_status,video_access,video_sample_url
 FROM learning_resources WHERE id=?`, resourceID).Scan(&videoStatus, &videoAccess, &sampleURL); err != nil {
		t.Fatal(err)
	}
	if videoStatus != "available" || videoAccess != "direct" || sampleURL != "" {
		t.Fatalf("approved video evidence = %q access=%q sample=%q", videoStatus, videoAccess, sampleURL)
	}
	if _, err = service.UpdateLearningResource(ctx, actorID, resourceID, LearningResourceUpdate{
		ReviewStatus: "rejected", ReviewNote: "再次退回", Revision: approved.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	reimported, err := service.ImportBilibili(ctx, actorID, input)
	if err != nil || reimported.Created != 0 || reimported.Existing != 1 || verifier.calls != 1 {
		t.Fatalf("reimport = %+v, calls=%d, err=%v", reimported, verifier.calls, err)
	}
	if err = db.QueryRowContext(ctx, `SELECT review_status,reviewed_by,revision FROM learning_resources WHERE id=?`,
		resourceID).Scan(&reviewStatus, &reviewedBy, &revision); err != nil {
		t.Fatal(err)
	}
	if reviewStatus != "approved" || reviewedBy != actorID || revision != approved.Revision+2 {
		t.Fatalf("reimported review = %q by=%q revision=%d", reviewStatus, reviewedBy, revision)
	}
	publicPage, err = service.PublicLearningResources(ctx, url.Values{"tag": {"Python"}})
	if err != nil || publicPage.Total < 1 {
		t.Fatalf("approved resource not found by tag: %+v, %v", publicPage, err)
	}
	var verifyAuditCount int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM operation_audit
 WHERE actor=? AND action='learning_resource.verify_playback'`, actorID).Scan(&verifyAuditCount); err != nil {
		t.Fatal(err)
	}
	if verifyAuditCount != 1 {
		t.Fatalf("manual verification audit count = %d, want 1", verifyAuditCount)
	}
}
