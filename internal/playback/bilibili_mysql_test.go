package playback

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"syncroom/internal/bilibili"
)

func TestMySQLBilibiliLearningPlaybackAndSessionExpiry(t *testing.T) {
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
	now := time.Unix(1_800_000_000, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-1023/120000")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer server.Close()
	resolver := &fakeBilibiliResolver{}
	resolver.media = bilibili.ResolvedMedia{
		BVID: "BV1xx411c7mD", Page: 2, Delivery: "mp4",
		URL: server.URL + "/lecture.mp4", ExpiresAtMS: now.Add(20 * time.Minute).UnixMilli(),
	}
	service := New(db)
	service.client = server.Client()
	service.allowInsecure = true
	service.now = func() time.Time { return now }
	service.durationProbe = func(context.Context, string) (mediaFacts, error) {
		return mediaFacts{DurationMS: 120000, Width: 1280, Height: 720, BitrateKbps: 1500}, nil
	}
	service.bilibiliResolver = resolver
	learningID := newID()
	resourceID := learningPlaybackResourceID(learningID)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE id=?", resourceID)
	})
	prepared, err := service.PrepareLearningPlayback(ctx, "", LearningPlaybackInput{
		LearningResourceID: learningID, Provider: "bilibili", BVID: "BV1xx411c7mD", Page: 2,
		Title: "线性代数第二讲", Description: "矩阵与线性变换", Organization: "数学老师",
		SourcePageURL: "https://www.bilibili.com/video/BV1xx411c7mD?p=2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ID != resourceID || prepared.Status != "ready" || len(prepared.Sources) != 1 ||
		prepared.Sources[0].Provider != "bilibili" || prepared.Sources[0].Delivery != "mp4" ||
		prepared.Sources[0].Status != "ready" {
		t.Fatalf("prepared playback = %+v", prepared)
	}
	var locator, locatorType string
	if err = db.QueryRowContext(ctx, `SELECT locator,locator_type FROM playback_sources
 WHERE resource_id=?`, resourceID).Scan(&locator, &locatorType); err != nil {
		t.Fatal(err)
	}
	if locator != "BV1xx411c7mD|p=2" || locatorType != "external_id" {
		t.Fatalf("stored locator = %q type=%q", locator, locatorType)
	}
	session, err := service.ExternalSession(ctx, resourceID)
	if err != nil {
		t.Fatal(err)
	}
	if session.Provider != "bilibili" || session.URL != resolver.media.URL ||
		session.ExpiresAt != resolver.media.ExpiresAtMS {
		t.Fatalf("session = %+v", session)
	}
	resolver.media.URL = server.URL + "/lecture-refreshed.mp4"
	resolver.media.ExpiresAtMS = now.Add(40 * time.Minute).UnixMilli()
	refreshed, err := service.ExternalSession(ctx, resourceID)
	if err != nil || refreshed.URL != resolver.media.URL || refreshed.ExpiresAt != resolver.media.ExpiresAtMS {
		t.Fatalf("refreshed session = %+v, err=%v", refreshed, err)
	}
	verification, err := service.VerifyBilibili(ctx, "BV1xx411c7mD", 2)
	if err != nil || verification.Delivery != "mp4" || verification.DurationMS != 120000 {
		t.Fatalf("verification = %+v, err=%v", verification, err)
	}
}
