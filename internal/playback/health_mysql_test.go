package playback

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"syncroom/internal/playback/playbackdb"
)

func TestMySQLPlaybackMultiLineHealth(t *testing.T) {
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
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1,"msg":"ok","page":1,"pagecount":1,"total":1,"list":[{
				"vod_id":"9001","vod_name":"测试片源","vod_pic":"//img.example/cover.jpg",
				"vod_content":"<p>简介</p>","type_name":"电影","vod_year":"2026","vod_remarks":"HD",
				"vod_play_from":"主线路$$$备用线路$$$错时长",
				"vod_play_url":"正片$%s/v1.m3u8$$$正片$%s/v2.m3u8$$$正片$%s/v3.m3u8"
			}]}`, base, base, base)
		case "/v1.m3u8":
			if failPrimary.Load() {
				http.Error(w, "gone", http.StatusNotFound)
				return
			}
			writeVODPlaylist(w, 120)
		case "/v2.m3u8":
			writeVODPlaylist(w, 120)
		case "/v3.m3u8":
			writeVODPlaylist(w, 90)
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
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }

	actor := newID()
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,'测试管理员','$argon2id$test',1,1)",
		actor, "phase3-"+strings.ReplaceAll(actor, "-", ""),
	); err != nil {
		t.Fatal(err)
	}
	source, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "测试采集源", BaseURL: server.URL + "/api.php/provide/vod/", Priority: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if source.ID == "" || !source.Enabled || source.HealthStatus != "healthy" {
		t.Fatalf("created CMS source = %+v", source)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE created_by_user_id=?", actor)
		_, _ = db.Exec("DELETE FROM playback_cms_sources WHERE id=?", source.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id=?", actor)
	})

	imported, err := service.ImportCMS(ctx, actor, CMSImportInput{
		SourceID: source.ID, VodID: "9001", EpisodeIndices: []int{0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Items) != 1 || len(imported.Failures) != 0 {
		t.Fatalf("import result = %+v", imported)
	}
	detail := imported.Items[0]
	if detail.Visibility != "unlisted" || detail.RightsStatus != "pending" || detail.Status != "ready" || detail.DurationMS != 120000 || len(detail.Sources) != 3 {
		t.Fatalf("imported detail = %+v", detail)
	}
	if detail.CMSSourceID != source.ID || detail.CMSSourceName != "测试采集源" {
		t.Fatalf("imported CMS source = %+v", detail.ResourceInfo)
	}
	if detail.Sources[0].Status != "ready" || detail.Sources[1].Status != "ready" {
		t.Fatalf("expected two ready lines, got %+v", detail.Sources)
	}
	if detail.Sources[2].Status != "unavailable" || detail.Sources[2].LastErrorCode != "PLAYBACK_DURATION_MISMATCH" {
		t.Fatalf("expected mismatched third line to be rejected, got %+v", detail.Sources[2])
	}

	updated, err := service.UpdateResource(ctx, detail.ID, ResourceInput{
		Title: detail.Title, Description: detail.Description, CoverURL: detail.CoverURL,
		Visibility: "public", RightsStatus: "verified",
		ExpectedRevision: detail.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Visibility != "public" || updated.RightsStatus != "verified" {
		t.Fatalf("publish update = %+v", updated)
	}

	primaryID, backupID := detail.Sources[0].ID, detail.Sources[1].ID
	session, err := service.ExternalSession(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 2 || session.SourceID != primaryID || session.Sources[0].URL != server.URL+"/v1.m3u8" || session.Sources[1].URL != server.URL+"/v2.m3u8" {
		t.Fatalf("session = %+v", session)
	}
	raw, _ := json.Marshal(session)
	if strings.Contains(string(raw), "locator") {
		t.Fatalf("session leaked locator: %s", raw)
	}

	failPrimary.Store(true)
	if _, err := service.ProbeSource(ctx, detail.ID, primaryID); !hasCode(err, "PLAYBACK_PROBE_FAILED") {
		t.Fatalf("first probe failure error = %v", err)
	}
	afterOne, err := service.AdminDetail(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterOne.Sources[0].Status != "degraded" || afterOne.Sources[0].LastErrorCode == "" {
		t.Fatalf("after one failure = %+v", afterOne.Sources[0])
	}
	if _, err := service.ProbeSource(ctx, detail.ID, primaryID); !hasCode(err, "PLAYBACK_PROBE_FAILED") {
		t.Fatalf("second probe failure error = %v", err)
	}
	afterTwo, err := service.AdminDetail(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterTwo.Sources[0].Status != "unavailable" || afterTwo.Status != "ready" {
		t.Fatalf("after two failures source=%+v resource=%+v", afterTwo.Sources[0], afterTwo.ResourceInfo)
	}
	session, err = service.ExternalSession(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 1 || session.SourceID != backupID {
		t.Fatalf("expected fallback to backup after auto disable, got %+v", session)
	}

	failPrimary.Store(false)
	now = now.Add(11 * time.Minute)
	checked, err := service.ProbeDueSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("expected due source to be probed")
	}
	session, err = service.ExternalSession(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Sources) != 2 || session.SourceID != primaryID {
		t.Fatalf("expected primary to auto recover, got %+v", session)
	}

	blocked, err := service.SetSourceState(ctx, detail.ID, backupID, "disable")
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Status != "blocked" {
		t.Fatalf("manual disable status = %s", blocked.Status)
	}
	if err := service.q.UpdateSourceHealth(ctx, playbackdb.UpdateSourceHealthParams{
		Status: "ready", LastProbeAtMs: blocked.LastProbeAtMS, LastOkAtMs: blocked.LastProbeAtMS,
		UpdatedAtMs: service.nowMS(), ID: backupID,
	}); err != nil {
		t.Fatal(err)
	}
	afterStaleHealth, err := service.AdminDetail(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterStaleHealth.Sources[1].Status != "blocked" {
		t.Fatalf("stale health update overrode manual disable: %+v", afterStaleHealth.Sources[1])
	}
	beforeProbe := blocked.LastProbeAtMS
	now = now.Add(31 * time.Minute)
	if _, err := service.ProbeDueSources(ctx); err != nil {
		t.Fatal(err)
	}
	afterCycle, err := service.AdminDetail(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterCycle.Sources[1].Status != "blocked" || afterCycle.Sources[1].LastProbeAtMS != beforeProbe {
		t.Fatalf("blocked source should not be auto probed or recovered: %+v", afterCycle.Sources[1])
	}
	enabled, err := service.SetSourceState(ctx, detail.ID, backupID, "enable")
	if err != nil {
		t.Fatal(err)
	}
	if enabled.Status != "ready" {
		t.Fatalf("re-enabled source status = %s", enabled.Status)
	}
	if _, err := service.SetSourceState(ctx, detail.ID, backupID, "pause"); !hasCode(err, "PLAYBACK_SOURCE_ACTION_INVALID") {
		t.Fatalf("invalid action error = %v", err)
	}
	if _, err := service.UpdateSourcePriority(ctx, detail.ID, backupID, 5); err != nil {
		t.Fatal(err)
	}
	session, err = service.ExternalSession(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if session.SourceID != backupID {
		t.Fatalf("priority update did not change primary: %+v", session)
	}
	if _, err := service.UpdateSourcePriority(ctx, detail.ID, backupID, 0); !hasCode(err, "PLAYBACK_SOURCE_INVALID") {
		t.Fatalf("invalid priority error = %v", err)
	}

	now = now.Add(11 * time.Minute)
	for index := 0; index < clientFailureThreshold; index++ {
		report, reportErr := service.ReportSourceFailure(ctx, actor, detail.ID, primaryID, SourceReportInput{
			ReportID: newID(), ErrorCode: "HLS_SEGMENT_LOAD", Stage: "segment",
		})
		if reportErr != nil {
			t.Fatal(reportErr)
		}
		if (index < clientFailureThreshold-1 && report.AutoDisabled) || (index == clientFailureThreshold-1 && !report.AutoDisabled) {
			t.Fatalf("report %d result = %+v", index, report)
		}
	}
	session, err = service.ExternalSession(ctx, detail.ID)
	if err != nil {
		t.Fatal(err)
	}
	if session.SourceID != backupID || len(session.Sources) != 1 {
		t.Fatalf("expected primary disabled after client reports, got %+v", session)
	}
}

func writeVODPlaylist(w http.ResponseWriter, seconds int) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	half := seconds / 2
	_, _ = fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:%d.0,\nseg.ts\n#EXTINF:%d.0,\nseg.ts\n#EXT-X-ENDLIST\n", half, half, half)
}
