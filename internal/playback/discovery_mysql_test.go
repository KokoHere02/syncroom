package playback

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

func TestMySQLDynamicWorkPlayback(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var failPrimary atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.php/provide/vod/":
			base := "http://" + r.Host
			keyword := r.URL.Query().Get("wd")
			if keyword != "" && !strings.Contains("测试动画", keyword) {
				_, _ = w.Write([]byte(`{"code":1,"msg":"ok","page":1,"pagecount":1,"total":0,"list":[]}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1,"msg":"ok","page":1,"pagecount":1,"total":1,"list":[{
				"vod_id":"9100","vod_name":"测试动画","vod_en":"Test Anime","vod_year":"2026",
				"vod_play_from":"主线路$$$备用线路",
				"vod_play_url":"正片$%s/main.m3u8$$$正片$%s/backup.m3u8"
			}]}`, base, base)
		case "/main.m3u8":
			if failPrimary.Load() {
				http.Error(w, "gone", http.StatusNotFound)
				return
			}
			writeVODPlaylist(w, 120)
		case "/backup.m3u8":
			writeVODPlaylist(w, 120)
		case "/seg.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("0123456789abcdef"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	service := New(db)
	service.allowInsecure = true
	service.client = server.Client()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }
	t.Setenv("PLAYBACK_CMS_BASE_URL", "")
	t.Setenv("PLAYBACK_CMS_MEDIA_HOSTS", "")

	actor, workID := newID(), newID()
	suffix := strings.ReplaceAll(newID(), "-", "")[:10]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,'测试用户','$argon2id$test',1,1)",
		actor, "dynamic-"+suffix,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO catalog_works(
			id,work_type,title,original_title,overview,release_year,episode_count,updated_at_ms,created_at_ms
		) VALUES(?, 'anime', '测试动画', 'Test Anime', '', 2026, 2, 1, 1)`, workID); err != nil {
		t.Fatal(err)
	}
	source, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "动态测试源-" + suffix, BaseURL: server.URL + "/api.php/provide/vod/", Priority: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE created_by_user_id=?", actor)
		_, _ = db.Exec("DELETE FROM playback_cms_sources WHERE id=?", source.ID)
		_, _ = db.Exec("DELETE FROM catalog_works WHERE id=?", workID)
		_, _ = db.Exec("DELETE FROM users WHERE id=?", actor)
	})

	options, err := service.WorkPlaybackOptions(ctx, "", workID)
	if err != nil {
		t.Fatal(err)
	}
	var found *WorkPlaybackSourceOption
	for index := range options.Sources {
		if options.Sources[index].SourceID == source.ID {
			found = &options.Sources[index]
			break
		}
	}
	if found == nil || found.Status != workPlaybackMatched || found.Matched == nil || found.Matched.VodID != "9100" {
		t.Fatalf("work options = %+v", found)
	}
	detail, err := service.WorkPlaybackSourceDetail(ctx, workID, source.ID, "9100")
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Lines) != 2 || detail.Lines[0].Name != "主线路" || detail.Lines[1].EpisodeCount != 1 {
		t.Fatalf("source detail = %+v", detail)
	}
	if _, err := service.ConfirmWorkPlayback(ctx, actor, workID, source.ID, "9100"); err != nil {
		t.Fatal(err)
	}
	options, err = service.WorkPlaybackOptions(ctx, actor, workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range options.Sources {
		if option.SourceID == source.ID && (!option.Confirmed || option.Status != workPlaybackMatched) {
			t.Fatalf("confirmed option = %+v", option)
		}
	}

	episodeIndex := 0
	prepared, err := service.PrepareWorkPlayback(ctx, actor, workID, DynamicPlaybackInput{
		SourceID: source.ID, VodID: "9100", EpisodeIndex: &episodeIndex, LineName: "主线路",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Resource.Status != "ready" {
		t.Fatalf("prepared resource = %+v", prepared.Resource)
	}
	session, err := service.ExternalSession(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 2 || session.Sources[0].VariantLabel != "主线路" || session.Sources[1].VariantLabel != "备用线路" {
		t.Fatalf("session sources = %+v", session.Sources)
	}
	if err := service.ResetWorkPlaybackConfirmation(ctx, actor, workID, source.ID); err != nil {
		t.Fatal(err)
	}
	options, err = service.WorkPlaybackOptions(ctx, actor, workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range options.Sources {
		if option.SourceID == source.ID && option.Confirmed {
			t.Fatalf("reset confirmation still present: %+v", option)
		}
	}

	adminDetail, err := service.AdminDetail(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	primaryID := ""
	for _, line := range adminDetail.Sources {
		if line.VariantLabel == "主线路" {
			primaryID = line.ID
			break
		}
	}
	if primaryID == "" {
		t.Fatalf("primary line missing: %+v", adminDetail.Sources)
	}
	failPrimary.Store(true)
	for attempt := 0; attempt < 2; attempt++ {
		if _, probeErr := service.ProbeSource(ctx, prepared.Resource.ID, primaryID); probeErr == nil {
			t.Fatalf("probe attempt %d unexpectedly succeeded", attempt+1)
		}
	}
	session, err = service.ExternalSession(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 1 || session.Sources[0].VariantLabel != "备用线路" {
		t.Fatalf("fallback session = %+v", session.Sources)
	}
}
