package playback

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"syncroom/internal/bilibili"
	"syncroom/internal/mediacatalog"
)

func TestMySQLBilibiliLearningCatalogSelection(t *testing.T) {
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

	now := time.Unix(1_800_000_000, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-1023/120000")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer server.Close()
	resolver := &fakeBilibiliResolver{media: bilibili.ResolvedMedia{
		BVID: "BV1xx411c7mD", Page: 2, Delivery: "mp4",
		URL: server.URL + "/lecture.mp4", ExpiresAtMS: now.Add(20 * time.Minute).UnixMilli(),
	}}
	service := New(db)
	service.client = server.Client()
	service.allowInsecure = true
	service.now = func() time.Time { return now }
	service.durationProbe = func(context.Context, string) (mediaFacts, error) {
		return mediaFacts{DurationMS: 120000, Width: 1280, Height: 720, BitrateKbps: 1500}, nil
	}
	service.bilibiliResolver = resolver

	bvid := "BV" + strings.ToUpper(strings.ReplaceAll(newID(), "-", "")[:10])
	firstID := newID()
	secondID := newID()
	thirdID := newID()
	externalIDs := []string{}
	insert := func(id string, page int, title, episodeTitle, status string) {
		externalID := bilibili.ExternalID(bilibili.Reference{BVID: bvid, Page: page})
		externalIDs = append(externalIDs, externalID)
		if _, err := db.ExecContext(ctx, `INSERT INTO learning_resources(
 id,provider,external_id,subject,machine_decision,title,episode_title,description,url,image_url,resource_type,
 organization,language,free_status,license_code,license_url,video_status,video_sample_count,
 video_sample_url,video_embed_url,video_access,topics_json,evidence_json,issues_json,review_notes_json,
 bundle_hash,fetched_at_ms,review_status,review_note,created_at_ms,updated_at_ms,revision
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1)`,
			id, "bilibili", externalID, "", "shortlist", title, episodeTitle, "分集目录测试",
			"https://www.bilibili.com/video/"+bvid+"?p="+strconv.Itoa(page), "", "video",
			"测试机构", "zh", "unknown", "", "", "available", 0, "", "", "direct",
			"[]", "[]", "[]", "[]", strings.Repeat("b", 64), now.UnixMilli(), status, "",
			now.UnixMilli(), now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	titleBase := "分集目录测试 " + bvid
	insert(firstID, 2, titleBase+" · P2", "", "approved")
	insert(secondID, 32, titleBase+" · P32", "第三十二讲 级数", "approved")
	insert(thirdID, 10, titleBase+" · P10", "第十讲 积分", "pending")
	t.Cleanup(func() {
		for _, id := range []string{firstID, secondID, thirdID} {
			_, _ = db.Exec("DELETE FROM playback_resources WHERE id=?", learningPlaybackResourceID(id))
		}
		for _, externalID := range externalIDs {
			_, _ = db.Exec("DELETE FROM learning_resources WHERE provider='bilibili' AND external_id=?", externalID)
		}
	})

	selection := mediacatalog.Selection{
		Provider: mediacatalog.ProviderLearning, CollectionID: bvid, ItemKey: "p:32", LineKey: "default",
	}
	resolved, err := service.ResolveCatalogSelection(ctx, "", selection)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.PlaybackResourceID != learningPlaybackResourceID(secondID) || resolved.DurationMS != 120000 {
		t.Fatalf("resolved playback = %+v", resolved)
	}
	want := mediacatalog.Metadata{
		Provider: mediacatalog.ProviderLearning, CollectionID: bvid,
		CollectionTitle: titleBase, ItemKey: "p:32", ItemTitle: "第三十二讲 级数",
		LineKey: "default", LineTitle: "默认线路",
	}
	if resolved.Selection != want {
		t.Fatalf("resolved selection = %+v, want %+v", resolved.Selection, want)
	}

	second, err := service.ResolveCatalogSelection(ctx, "", mediacatalog.Selection{
		Provider: mediacatalog.ProviderLearning, CollectionID: bvid, ItemKey: "p:2", LineKey: "default",
	})
	if err != nil || second.PlaybackResourceID != learningPlaybackResourceID(firstID) ||
		second.Selection.ItemTitle != "P2" || second.Selection.CollectionID != bvid {
		t.Fatalf("second episode = %+v, %v", second, err)
	}
	if second.PlaybackResourceID == resolved.PlaybackResourceID {
		t.Fatal("different episodes share one playback resource")
	}

	_, err = service.ResolveCatalogSelection(ctx, "", mediacatalog.Selection{
		Provider: mediacatalog.ProviderLearning, CollectionID: bvid, ItemKey: "p:10", LineKey: "default",
	})
	var fault *Fault
	if !errors.As(err, &fault) || fault.Code != "PLAYBACK_CATALOG_NOT_FOUND" || fault.Status != 404 {
		t.Fatalf("pending episode error = %v", err)
	}
	if _, err = service.ResolveCatalogSelection(ctx, "", mediacatalog.Selection{
		Provider: mediacatalog.ProviderLearning, CollectionID: "not-a-bvid", ItemKey: "p:2", LineKey: "default",
	}); !errors.As(err, &fault) || fault.Status != 400 {
		t.Fatalf("invalid collection error = %v", err)
	}
}
