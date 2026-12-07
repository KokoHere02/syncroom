package catalog

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

type delayedDelete struct {
	*testObjects
	fail bool
}

func (s *delayedDelete) Delete(context.Context, string) error {
	if s.fail {
		return errors.New("storage temporarily unavailable")
	}
	return nil
}

func TestReplacementKeepsApprovedHistory(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	owner, staff, guest := Viewer{ID: newID()}, Viewer{ID: newID(), Role: "operator"}, Viewer{ID: newID()}
	for _, u := range []Viewer{owner, staff, guest} {
		if _, err = db.Exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$fixture',0,0)", u.ID, u.ID, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	objects := &delayedDelete{testObjects: &testObjects{completed: true}}
	s := New(db, objects, PartSize*2, "")
	hash := strings.Repeat("a", 64)
	old, err := s.Start(ctx, owner.ID, Metadata{Title: "版本回归"}, PartSize+1, hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Parts(ctx, owner.ID, old); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, owner.ID, old); err != nil {
		t.Fatal(err)
	}
	var asset string
	if err = db.QueryRow("SELECT asset_id FROM media_versions WHERE id=?", old).Scan(&asset); err != nil {
		t.Fatal(err)
	}
	rev := func() int64 {
		t.Helper()
		var r int64
		if e := db.QueryRow("SELECT revision FROM media_assets WHERE id=?", asset).Scan(&r); e != nil {
			t.Fatal(e)
		}
		return r
	}
	replace := func() (string, Replacement) {
		t.Helper()
		in := Replacement{Revision: rev(), Operation: newID(), Size: PartSize + 1, Hash: hash}
		id, e := s.Replace(ctx, owner.ID, asset, in)
		if e != nil {
			t.Fatal(e)
		}
		again, e := s.Replace(ctx, owner.ID, asset, in)
		if e != nil || again != id {
			t.Fatal("replayed replacement", e)
		}
		if _, e = s.Parts(ctx, owner.ID, id); e != nil {
			t.Fatal(e)
		}
		if e = s.Finish(ctx, owner.ID, id); e != nil {
			t.Fatal(e)
		}
		return id, in
	}
	versionAction := func(u Viewer, id, action string) {
		t.Helper()
		if e := s.VersionAction(ctx, u, asset, id, action, Command{Revision: rev(), Note: "测试凭据"}); e != nil {
			t.Fatal(action, e)
		}
	}
	apply := func(u Viewer, action string) {
		t.Helper()
		if e := s.Apply(ctx, u, asset, action, Command{Revision: rev(), Note: "测试凭据"}); e != nil {
			t.Fatal(action, e)
		}
	}
	read := func(u Viewer, id string, review, allowed bool) {
		t.Helper()
		_, e := s.ReadMedia(ctx, u, id, false, review)
		if (e == nil) != allowed {
			t.Fatalf("read version %s review=%v allowed=%v: %v", id, review, allowed, e)
		}
	}
	current, _ := replace()
	versionAction(owner, current, "activate")
	apply(owner, "submit")
	apply(staff, "publish")
	read(guest, old, false, false)
	read(owner, old, false, true)
	next, in := replace()
	in.Size++
	if _, e := s.Replace(ctx, owner.ID, asset, in); !errors.Is(e, ErrState) {
		t.Fatal("operation parameters changed", e)
	}
	read(guest, next, false, false)
	read(staff, next, true, false)
	versionAction(owner, next, "submit")
	read(staff, next, true, true)
	previous := rev()
	apply(owner, "withdraw")
	if e := s.VersionAction(ctx, staff, asset, next, "publish", Command{Revision: previous}); !errors.Is(e, ErrState) {
		t.Fatal("stale review", e)
	}
	apply(owner, "submit")
	apply(staff, "publish")
	if e := s.VersionAction(ctx, staff, asset, next, "publish", Command{Revision: rev()}); !errors.Is(e, ErrState) {
		t.Fatal("withdrawn review", e)
	}
	versionAction(owner, next, "submit")
	versionAction(staff, next, "publish")
	read(guest, current, false, true)
	read(guest, old, false, false)
	read(guest, next, false, true)
	versionAction(staff, current, "block")
	read(guest, current, false, false)
	read(guest, next, false, true)
	cancelled, _ := replace()
	versionAction(owner, cancelled, "cancel")
	objects.fail = true
	if e := s.cleanVersion(ctx, cancelled, 0); e == nil {
		t.Fatal("lost cleanup failure")
	}
	state := func() string {
		var value string
		if e := db.QueryRow("SELECT storage_state FROM media_versions WHERE id=?", cancelled).Scan(&value); e != nil {
			t.Fatal(e)
		}
		return value
	}
	if state() != "cleanup" {
		t.Fatal("released before object deletion")
	}
	objects.fail = false
	for range 2 {
		if e := s.cleanVersion(ctx, cancelled, 0); e != nil {
			t.Fatal(e)
		}
	}
	if state() != "released" {
		t.Fatal("cleanup did not release reservation")
	}
}
