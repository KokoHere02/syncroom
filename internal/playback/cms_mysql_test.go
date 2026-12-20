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

func TestMySQLMultiCMSSourceSearchAndImport(t *testing.T) {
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

	var failC atomic.Bool
	failC.Store(true)
	serverA := httptest.NewServer(cmsTestHandler("A", nil))
	defer serverA.Close()
	serverB := httptest.NewServer(cmsTestHandler("B", nil))
	defer serverB.Close()
	serverC := httptest.NewServer(cmsTestHandler("C", &failC))
	defer serverC.Close()

	service := New(db)
	service.allowInsecure = true
	service.client = serverA.Client()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }

	actor := newID()
	suffix := strings.ReplaceAll(newID(), "-", "")[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,'测试管理员','$argon2id$test',1,1)",
		actor, "cms-"+suffix,
	); err != nil {
		t.Fatal(err)
	}
	sourceA, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "SourceA-" + suffix, BaseURL: serverA.URL + "/api.php/provide/vod/", Priority: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceB, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "SourceB-" + suffix, BaseURL: serverB.URL + "/api.php/provide/vod/", Priority: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceC, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "SourceC-" + suffix, BaseURL: serverC.URL + "/api.php/provide/vod/", Priority: 30,
	})
	if err != nil {
		t.Fatalf("unhealthy source creation should keep the saved source: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM playback_resources WHERE created_by_user_id=?", actor)
		for _, id := range []string{sourceA.ID, sourceB.ID, sourceC.ID} {
			_, _ = db.Exec("DELETE FROM playback_cms_sources WHERE id=?", id)
		}
		_, _ = db.Exec("DELETE FROM users WHERE id=?", actor)
	})
	if sourceA.HealthStatus != "healthy" || sourceB.HealthStatus != "healthy" {
		t.Fatalf("healthy sources = %+v / %+v", sourceA, sourceB)
	}
	if !sourceC.Enabled || sourceC.HealthStatus != "unavailable" ||
		sourceC.LastErrorCode != "PLAYBACK_CMS_FAILED" || sourceC.ConsecutiveFailures != 1 || sourceC.LastErrorMessage == "" {
		t.Fatalf("unhealthy source = %+v", sourceC)
	}
	if _, err := service.CreateCMSSource(ctx, CMSSourceInput{
		Name: "sourcea-" + suffix, BaseURL: serverA.URL + "/api/v1/", Priority: 40,
	}); !hasCode(err, "PLAYBACK_CMS_SOURCE_CONFLICT") {
		t.Fatalf("duplicate source name error = %v", err)
	}

	listed, err := service.ListCMSSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) < 3 {
		t.Fatalf("source list = %+v", listed)
	}
	ordered := make([]string, 0, 3)
	for _, item := range listed.Items {
		if item.ID == sourceA.ID || item.ID == sourceB.ID || item.ID == sourceC.ID {
			ordered = append(ordered, item.ID)
		}
	}
	if len(ordered) != 3 || ordered[0] != sourceB.ID || ordered[1] != sourceA.ID || ordered[2] != sourceC.ID {
		t.Fatalf("source priority order = %v", ordered)
	}

	aggregated, err := service.SearchCMS(ctx, "共享", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if !aggregated.Configured || aggregated.Label != "全部数据源" || len(aggregated.Items) != 2 {
		t.Fatalf("aggregated search = %+v", aggregated)
	}
	seen := map[string]string{}
	for _, item := range aggregated.Items {
		if item.ID != "100" {
			t.Fatalf("aggregated item = %+v", item)
		}
		seen[item.SourceID] = item.SourceName
	}
	if seen[sourceA.ID] != sourceA.Name || seen[sourceB.ID] != sourceB.Name {
		t.Fatalf("aggregated sources = %v", seen)
	}
	if len(aggregated.FailedSources) != 1 || aggregated.FailedSources[0].SourceID != sourceC.ID ||
		aggregated.FailedSources[0].SourceName != sourceC.Name || aggregated.FailedSources[0].Code != "PLAYBACK_CMS_FAILED" {
		t.Fatalf("aggregated failures = %+v", aggregated.FailedSources)
	}

	single, err := service.SearchCMS(ctx, "共享", 1, sourceA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if single.Label != sourceA.Name || len(single.Items) != 1 || single.Items[0].SourceID != sourceA.ID || len(single.FailedSources) != 0 {
		t.Fatalf("single source search = %+v", single)
	}
	if _, err := service.CMSItem(ctx, "100", ""); !hasCode(err, "PLAYBACK_CMS_SOURCE_REQUIRED") {
		t.Fatalf("multi-source item without source_id error = %v", err)
	}
	item, err := service.CMSItem(ctx, "100", sourceA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if item.Work.ID != "100" || item.Work.SourceID != sourceA.ID || item.Work.SourceName != sourceA.Name || len(item.Lines) != 1 {
		t.Fatalf("item = %+v", item)
	}

	disabledC, err := service.SetCMSSourceState(ctx, sourceC.ID, "disable")
	if err != nil || disabledC.Enabled {
		t.Fatalf("disable C = %+v, %v", disabledC, err)
	}
	partial, err := service.SearchCMS(ctx, "共享", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(partial.Items) != 2 || len(partial.FailedSources) != 0 {
		t.Fatalf("search after disabling C = %+v", partial)
	}
	if _, err := service.SearchCMS(ctx, "共享", 1, sourceC.ID); !hasCode(err, "PLAYBACK_CMS_SOURCE_DISABLED") {
		t.Fatalf("disabled source search error = %v", err)
	}
	enabledC, err := service.SetCMSSourceState(ctx, sourceC.ID, "enable")
	if err != nil || !enabledC.Enabled || enabledC.HealthStatus != "unavailable" || enabledC.ConsecutiveFailures < 2 {
		t.Fatalf("enable C = %+v, %v", enabledC, err)
	}
	if _, err := service.ProbeCMSSource(ctx, sourceC.ID); !hasCode(err, "PLAYBACK_CMS_FAILED") {
		t.Fatalf("explicit failed probe error = %v", err)
	}
	if _, err := service.SetCMSSourceState(ctx, sourceC.ID, "disable"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SetCMSSourceState(ctx, sourceB.ID, "disable"); err != nil {
		t.Fatal(err)
	}
	singleItem, err := service.CMSItem(ctx, "100", "")
	if err != nil || singleItem.Work.SourceID != sourceA.ID {
		t.Fatalf("single enabled source item = %+v, %v", singleItem, err)
	}
	if _, err := service.SetCMSSourceState(ctx, sourceB.ID, "enable"); err != nil {
		t.Fatal(err)
	}

	importA, err := service.ImportCMS(ctx, actor, CMSImportInput{
		SourceID: sourceA.ID, VodID: "100", EpisodeIndices: []int{0},
	})
	if err != nil {
		t.Fatal(err)
	}
	importB, err := service.ImportCMS(ctx, actor, CMSImportInput{
		SourceID: sourceB.ID, VodID: "100", EpisodeIndices: []int{0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(importA.Items) != 1 || len(importB.Items) != 1 {
		t.Fatalf("import results = %+v / %+v", importA, importB)
	}
	detailA, detailB := importA.Items[0], importB.Items[0]
	if detailA.ID == detailB.ID || detailA.CMSSourceID != sourceA.ID || detailA.CMSSourceName != sourceA.Name {
		t.Fatalf("import A = %+v", detailA.ResourceInfo)
	}
	if detailB.CMSSourceID != sourceB.ID || detailB.CMSSourceName != sourceB.Name || detailB.Title != detailA.Title {
		t.Fatalf("import B = %+v", detailB.ResourceInfo)
	}
	if len(detailA.Sources) != 1 || detailA.Sources[0].Status != "ready" || detailA.Sources[0].DurationMS != 120000 {
		t.Fatalf("import A lines = %+v", detailA.Sources)
	}
}

func cmsTestHandler(label string, fail *atomic.Bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api.php/provide/vod/":
			if fail != nil && fail.Load() {
				http.Error(w, "cms unavailable", http.StatusServiceUnavailable)
				return
			}
			if r.URL.Query().Get("ac") != "videolist" {
				http.Error(w, "unsupported action", http.StatusBadRequest)
				return
			}
			keyword := r.URL.Query().Get("wd")
			if keyword != "" && !strings.Contains("共享片源", keyword) {
				_, _ = w.Write([]byte(`{"code":1,"msg":"ok","page":1,"pagecount":1,"total":0,"list":[]}`))
				return
			}
			base := "http://" + r.Host
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1,"msg":"ok","page":1,"pagecount":1,"total":1,"list":[{
				"vod_id":100,"vod_name":"共享片源","vod_pic":"//img.example/cover.jpg",
				"vod_content":"<p>简介</p>","type_name":"电影","vod_year":"2026","vod_remarks":"HD",
				"vod_play_from":"主线路","vod_play_url":"正片$%s/%s.m3u8"
			}]}`, base, strings.ToLower(label))
		case "/a.m3u8", "/b.m3u8", "/c.m3u8":
			writeVODPlaylist(w, 120)
		case "/seg.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("0123456789abcdef"))
		default:
			http.NotFound(w, r)
		}
	}
}
