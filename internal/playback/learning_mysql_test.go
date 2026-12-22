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
)

func TestMySQLLearningPlaybackPreparation(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema initialized with sql/init.sql")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-1023/120000")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer server.Close()
	service := New(db)
	service.client = server.Client()
	service.allowInsecure = true
	service.durationProbe = func(context.Context, string) (mediaFacts, error) {
		return mediaFacts{DurationMS: 120000, Width: 1280, Height: 720, BitrateKbps: 1500}, nil
	}

	learningID := newID()
	resourceID := learningPlaybackResourceID(learningID)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE id=?", resourceID)
	})
	input := LearningPlaybackInput{
		LearningResourceID: learningID,
		Provider:           "oersi",
		Title:              "线性代数导论",
		Description:        "矩阵、向量空间与特征值",
		SourcePageURL:      "https://courses.example.edu/linear-algebra",
		Organization:       "Example University",
		LicenseCode:        "CC BY 4.0",
		LicenseURL:         "https://creativecommons.org/licenses/by/4.0/",
		MediaURL:           server.URL + "/linear-algebra.mp4",
	}
	first, err := service.PrepareLearningPlayback(ctx, "", input)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != resourceID || first.Status != "ready" || first.DurationMS != 120000 ||
		len(first.Sources) != 1 || first.Sources[0].Provider != "learning" || first.Sources[0].Status != "ready" {
		t.Fatalf("prepared playback = %+v", first)
	}
	second, err := service.PrepareLearningPlayback(ctx, "", input)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || len(second.Sources) != 1 {
		t.Fatalf("reused playback = %+v", second)
	}
	input.MediaURL = server.URL + "/linear-algebra-v2.mp4"
	updated, err := service.PrepareLearningPlayback(ctx, "", input)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != first.ID || len(updated.Sources) != 2 {
		t.Fatalf("updated playback = %+v", updated)
	}
}
