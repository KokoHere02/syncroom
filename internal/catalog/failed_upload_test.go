package catalog

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	cos "github.com/tencentyun/cos-go-sdk-v5"

	"syncroom/internal/storage"
)

func TestMySQLFailedUploadCleanup(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a schema with media tables")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, name := range []string{"playback_resources", "playback_sources", "media_assets", "media_versions", "media_events", "media_user_grants", "operation_audit"} {
		if _, err = db.Exec("CREATE TEMPORARY TABLE pattern_" + name + " LIKE " + name); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("CREATE TEMPORARY TABLE " + name + " LIKE pattern_" + name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("CREATE TEMPORARY TABLE users (id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY, nickname VARCHAR(80), status VARCHAR(8), username_normalized VARCHAR(80))"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	owner, staff, other := newID(), newID(), newID()
	for _, user := range []string{owner, staff, other} {
		if _, err = db.Exec("INSERT INTO users VALUES (?,?, 'active', ?)", user, user, user); err != nil {
			t.Fatal(err)
		}
	}
	store := &testObjects{}
	s := New(db, store, PartSize*2, "")
	ownerViewer := Viewer{ID: owner}
	staffViewer := Viewer{ID: staff, Role: "operator"}
	otherViewer := Viewer{ID: other}

	failedUpload := func(title string) (version, asset, resource string, revision int64) {
		t.Helper()
		version, err = s.Start(ctx, owner, Metadata{Title: title}, PartSize+1, strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		if err = db.QueryRow(`SELECT v.asset_id,v.playback_resource_id,a.revision
			FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.id=?`, version).Scan(&asset, &resource, &revision); err != nil {
			t.Fatal(err)
		}
		if err = s.fail(ctx, version, resource, "UNSUPPORTED_MEDIA", storage.ErrUnsupported); !errors.Is(err, storage.ErrUnsupported) {
			t.Fatal("mark upload failed", err)
		}
		return version, asset, resource, revision
	}

	version, asset, _, revision := failedUpload("失败待删除")
	items, err := s.List(ctx, owner, false)
	if err != nil || len(items) != 1 || items[0].ID != asset || items[0].Status != "failed" {
		t.Fatal("failed upload missing from owner list", items, err)
	}
	if _, err = s.Browse(ctx, ownerViewer, Filter{Scope: "failed", Page: 1}); !errors.Is(err, ErrInput) {
		t.Fatal("non-review failed scope accepted", err)
	}
	page, err := s.Browse(ctx, staffViewer, Filter{Scope: "failed", Page: 1, Review: true})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != asset {
		t.Fatal("failed upload missing from admin queue", page, err)
	}
	if _, err = s.Detail(ctx, staffViewer, asset, true); err != nil {
		t.Fatal("admin failed detail", err)
	}
	if got, err := s.Versions(ctx, staffViewer, asset); err != nil || len(got) != 1 || got[0].Status != "failed" {
		t.Fatal("admin failed versions", got, err)
	}
	if _, err = s.Management(ctx, staffViewer, asset, true); err != nil {
		t.Fatal("admin failed management", err)
	}
	if err = s.Apply(ctx, otherViewer, asset, "delete", Command{Revision: revision}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign failed delete", err)
	}
	if err = s.Apply(ctx, staffViewer, asset, "delete", Command{Revision: revision}); !errors.Is(err, ErrInput) {
		t.Fatal("admin delete without note", err)
	}
	if err = s.Apply(ctx, staffViewer, asset, "delete", Command{Revision: revision, Note: "清理失败上传"}); err != nil {
		t.Fatal("admin failed delete", err)
	}
	items, err = s.List(ctx, owner, false)
	if err != nil || len(items) != 0 {
		t.Fatal("deleted failed upload remained in list", items, err)
	}
	var deleted, audits int
	if err = db.QueryRow(`SELECT (SELECT COUNT(*) FROM media_assets WHERE id=? AND deleted_at_ms IS NOT NULL),
		(SELECT COUNT(*) FROM operation_audit WHERE action='content.delete' AND target_id=?)`, asset, asset).Scan(&deleted, &audits); err != nil || deleted != 1 || audits != 1 {
		t.Fatal("admin delete record", deleted, audits, err)
	}
	if err = s.cleanVersion(ctx, version, 0); err != nil {
		t.Fatal(err)
	}
	var state string
	if err = db.QueryRow("SELECT storage_state FROM media_versions WHERE id=?", version).Scan(&state); err != nil || state != "released" {
		t.Fatal("failed upload cleanup", state, err)
	}

	ownerVersion, ownerAsset, _, ownerRevision := failedUpload("所有者删除")
	if err = s.Apply(ctx, ownerViewer, ownerAsset, "delete", Command{Revision: ownerRevision}); err != nil {
		t.Fatal("owner failed delete", err)
	}
	if err = s.cleanVersion(ctx, ownerVersion, 0); err != nil {
		t.Fatal(err)
	}

	ready, err := s.Start(ctx, owner, Metadata{Title: "可播放"}, PartSize+1, strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Parts(ctx, owner, ready); err != nil {
		t.Fatal(err)
	}
	store.parts = []cos.Object{{PartNumber: 1, Size: PartSize, ETag: "first"}, {PartNumber: 2, Size: 1, ETag: "second"}}
	store.completed = true
	if err = s.Finish(ctx, owner, ready); err != nil {
		t.Fatal(err)
	}
	var readyAsset string
	var readyRevision int64
	if err = db.QueryRow(`SELECT v.asset_id,a.revision FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.id=?`, ready).Scan(&readyAsset, &readyRevision); err != nil {
		t.Fatal(err)
	}
	if err = s.Apply(ctx, staffViewer, readyAsset, "delete", Command{Revision: readyRevision, Note: "不应允许"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("admin deleted ready asset", err)
	}

	candidate, err := s.Replace(ctx, owner, readyAsset, Replacement{Revision: readyRevision, Operation: newID(), Size: PartSize + 1, Hash: strings.Repeat("c", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.fail(ctx, candidate, candidate, "UNSUPPORTED_MEDIA", storage.ErrUnsupported); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatal("mark replacement failed", err)
	}
	page, err = s.Browse(ctx, staffViewer, Filter{Scope: "failed", Page: 1, Review: true})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != readyAsset || page.Items[0].VersionID != candidate || page.Items[0].Status != "failed" {
		t.Fatal("failed replacement missing from admin queue", page, err)
	}
	versions, err := s.Versions(ctx, staffViewer, readyAsset)
	if err != nil || len(versions) != 2 {
		t.Fatal("admin failed replacement versions", versions, err)
	}
	if _, err = s.Detail(ctx, staffViewer, readyAsset, true); err != nil {
		t.Fatal("admin detail with failed replacement", err)
	}
	if err = db.QueryRow("SELECT revision FROM media_assets WHERE id=?", readyAsset).Scan(&readyRevision); err != nil {
		t.Fatal(err)
	}
	if err = s.VersionAction(ctx, otherViewer, readyAsset, candidate, "cancel", Command{Revision: readyRevision, Note: "无权清理"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign failed version cleanup", err)
	}
	if err = s.VersionAction(ctx, staffViewer, readyAsset, candidate, "cancel", Command{Revision: readyRevision}); !errors.Is(err, ErrInput) {
		t.Fatal("admin failed version cleanup without note", err)
	}
	if err = s.VersionAction(ctx, staffViewer, readyAsset, candidate, "cancel", Command{Revision: readyRevision, Note: "清理失败版本"}); err != nil {
		t.Fatal("admin failed version cleanup", err)
	}
	var lifecycle string
	if err = db.QueryRow("SELECT lifecycle FROM media_versions WHERE id=?", candidate).Scan(&lifecycle); err != nil || lifecycle != "cancelled" {
		t.Fatal("failed version lifecycle", lifecycle, err)
	}
	versions, err = s.Versions(ctx, staffViewer, readyAsset)
	if err != nil || len(versions) != 1 || versions[0].ID != ready {
		t.Fatal("cancelled failed version remained visible", versions, err)
	}
	page, err = s.Browse(ctx, staffViewer, Filter{Scope: "failed", Page: 1, Review: true})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("cancelled failed version remained in admin queue", page, err)
	}
	if _, err = s.Detail(ctx, staffViewer, readyAsset, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("private asset remained visible after failed version cleanup", err)
	}
	if err = s.cleanVersion(ctx, candidate, 0); err != nil {
		t.Fatal(err)
	}
}
