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

type cmsPlaybackTestTransport struct {
	base   http.RoundTripper
	target string
}

func (t cmsPlaybackTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = t.target
	clone.Host = t.target
	return t.base.RoundTrip(clone)
}

func TestMySQLCMSSourceAutoLearnsAndRemovesMediaHosts(t *testing.T) {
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
	t.Setenv("PLAYBACK_CMS_BASE_URL", "")
	t.Setenv("PLAYBACK_CMS_MEDIA_HOSTS", "")

	const learnedHost = "vip.ffzy-play9.example"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.php/provide/vod/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1,"msg":"ok","page":1,"pagecount":1,"total":1,"list":[{
				"vod_id":"9200","vod_name":"自动学习测试","vod_year":"2026",
				"vod_play_from":"feifan$$$ffm3u8",
				"vod_play_url":"正片$https://%s/feifan.m3u8$$$正片$https://%s/ffm3u8.m3u8"
			}]}`, learnedHost, learnedHost)
		case "/feifan.m3u8", "/ffm3u8.m3u8":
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
	service.client = &http.Client{Transport: cmsPlaybackTestTransport{
		base: server.Client().Transport, target: strings.TrimPrefix(server.URL, "http://"),
	}}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }

	actor, workID := newID(), newID()
	suffix := strings.ReplaceAll(newID(), "-", "")[:10]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,'测试用户','$argon2id$test',1,1)",
		actor, "autolearn-"+suffix,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO catalog_works(
			id,work_type,title,original_title,overview,release_year,episode_count,updated_at_ms,created_at_ms
		) VALUES(?, 'anime', '自动学习测试', 'Auto Learn Test', '', 2026, 1, 1, 1)`, workID); err != nil {
		t.Fatal(err)
	}
	source, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "自动学习源-" + suffix, BaseURL: server.URL + "/api.php/provide/vod/",
		AutoLearnHosts: true, Priority: 100,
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
	if !source.AutoLearnHosts || len(source.LearnedHosts) != 0 {
		t.Fatalf("created source = %+v", source)
	}
	if service.hostAllowed("maccms", learnedHost) {
		t.Fatal("new host should not be allowed before playback probing")
	}

	episodeIndex := 0
	prepared, err := service.PrepareWorkPlayback(ctx, actor, workID, DynamicPlaybackInput{
		SourceID: source.ID, VodID: "9200", EpisodeIndex: &episodeIndex, LineName: "feifan",
	})
	if err != nil {
		t.Fatalf("auto-learn playback preparation failed: %v", err)
	}
	if prepared.Resource.Status != "ready" {
		t.Fatalf("prepared resource = %+v", prepared.Resource)
	}
	listed, err := service.ListCMSSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range listed.Items {
		if item.ID != source.ID {
			continue
		}
		found = true
		if !item.AutoLearnHosts || len(item.LearnedHosts) != 1 || item.LearnedHosts[0] != learnedHost {
			t.Fatalf("learned source = %+v", item)
		}
	}
	if !found {
		t.Fatal("created source missing from CMS source list")
	}
	var learnedCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM playback_cms_learned_hosts WHERE cms_source_id=? AND host=?",
		source.ID, learnedHost,
	).Scan(&learnedCount); err != nil {
		t.Fatal(err)
	}
	if learnedCount != 1 || !service.hostAllowed("maccms", learnedHost) {
		t.Fatalf("learned host not persisted or cached: count=%d allowed=%v", learnedCount, service.hostAllowed("maccms", learnedHost))
	}

	updated, err := service.UpdateCMSSource(ctx, source.ID, CMSSourceInput{
		Name: source.Name, BaseURL: source.BaseURL, MediaHosts: source.MediaHosts,
		AutoLearnHosts: false, Priority: source.Priority,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.AutoLearnHosts || len(updated.LearnedHosts) != 1 || service.hostAllowed("maccms", learnedHost) {
		t.Fatalf("strict mode should exclude learned hosts: %+v allowed=%v", updated, service.hostAllowed("maccms", learnedHost))
	}
	updated, err = service.UpdateCMSSource(ctx, source.ID, CMSSourceInput{
		Name: source.Name, BaseURL: source.BaseURL, MediaHosts: source.MediaHosts,
		AutoLearnHosts: true, Priority: source.Priority,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.AutoLearnHosts || !service.hostAllowed("maccms", learnedHost) {
		t.Fatalf("re-enabled auto-learn should restore learned hosts: %+v allowed=%v", updated, service.hostAllowed("maccms", learnedHost))
	}

	removed, err := service.RemoveCMSLearnedHost(ctx, source.ID, learnedHost)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed.LearnedHosts) != 0 || service.hostAllowed("maccms", learnedHost) {
		t.Fatalf("removed host still present: %+v allowed=%v", removed, service.hostAllowed("maccms", learnedHost))
	}
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM playback_cms_learned_hosts WHERE cms_source_id=? AND host=?",
		source.ID, learnedHost,
	).Scan(&learnedCount); err != nil {
		t.Fatal(err)
	}
	if learnedCount != 0 {
		t.Fatalf("removed learned host still persisted: %d", learnedCount)
	}
}

func TestMySQLPlayerPageDeduplicatesAndToleratesSlowSegment(t *testing.T) {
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

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.php/provide/vod/":
			base := "http://" + r.Host
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1,"msg":"ok","page":1,"pagecount":1,"total":1,"list":[{
				"vod_id":"9200","vod_name":"测试动画","vod_en":"Test Anime","type_name":"动漫","vod_year":"2026",
				"vod_play_from":"jsyun$$$jsm3u8",
				"vod_play_url":"正片$%s/play/abc$$$正片$%s/play/abc/index.m3u8"
			}]}`, base, base)
		case "/play/abc":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><script>const vid = 'http://%s/play/abc/index.m3u8';</script></html>`, r.Host)
		case "/play/abc/index.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nslow.ts\n#EXT-X-ENDLIST\n"))
		case "/play/abc/slow.ts":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	t.Setenv("PLAYBACK_CMS_BASE_URL", "")
	t.Setenv("PLAYBACK_CMS_MEDIA_HOSTS", "")
	service := New(db)
	service.allowInsecure = true
	service.client = server.Client()
	service.cmsPlayerPageTimeout = time.Second
	service.segmentProbeTimeout = 50 * time.Millisecond
	service.now = func() time.Time { return time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC) }

	workID := newID()
	suffix := strings.ReplaceAll(newID(), "-", "")[:10]
	if _, err := db.ExecContext(ctx, `
		INSERT INTO catalog_works(
			id,work_type,title,original_title,overview,release_year,episode_count,updated_at_ms,created_at_ms
		) VALUES(?, 'anime', '测试动画', 'Test Anime', '', 2026, 0, 1, 1)`, workID); err != nil {
		t.Fatal(err)
	}
	source, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "慢分片测试源-" + suffix, BaseURL: server.URL + "/api.php/provide/vod/", Priority: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE id IN (SELECT resource_id FROM playback_cms_dynamic WHERE work_id=?)", workID)
		_, _ = db.Exec("DELETE FROM playback_cms_sources WHERE id=?", source.ID)
		_, _ = db.Exec("DELETE FROM catalog_works WHERE id=?", workID)
	})

	episodeIndex := 0
	prepared, err := service.PrepareWorkPlayback(ctx, "", workID, DynamicPlaybackInput{
		SourceID: source.ID, VodID: "9200", EpisodeIndex: &episodeIndex, LineName: "jsyun",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Resource.Status != "degraded" || prepared.Resource.DurationMS != 4000 {
		t.Fatalf("prepared resource = %+v", prepared.Resource)
	}
	detail, err := service.AdminDetail(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Sources) != 1 || detail.Sources[0].Delivery != "hls" ||
		detail.Sources[0].Status != "degraded" || detail.Sources[0].LastErrorCode != "PLAYBACK_PROBE_TIMEOUT" {
		t.Fatalf("deduplicated degraded sources = %+v", detail.Sources)
	}
	if _, err := service.ProbeSource(ctx, prepared.Resource.ID, detail.Sources[0].ID); err != nil {
		t.Fatalf("soft timeout probe should remain usable: %v", err)
	}
	afterProbe, err := service.AdminDetail(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterProbe.Sources[0].Status != "degraded" || afterProbe.Status != "degraded" {
		t.Fatalf("after repeated slow probe source=%+v resource=%+v", afterProbe.Sources[0], afterProbe.ResourceInfo)
	}
	session, err := service.ExternalSession(ctx, prepared.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 1 || session.Delivery != "hls" || !strings.HasSuffix(session.URL, "/play/abc/index.m3u8") {
		t.Fatalf("session = %+v", session)
	}
}
