package catalog

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

func TestPartBoundaries(t *testing.T) {
	total := PartSize + 3
	parts := []cos.Object{{PartNumber: 1, Size: PartSize, ETag: "first"}, {PartNumber: 2, Size: 3, ETag: "second"}}
	if !validParts(parts, total) || validParts(parts[:1], total) || partLength(total, 3) != 0 || partLength(total, 0) != 0 {
		t.Fatal("multipart boundaries")
	}
	parts[1].PartNumber = 1
	if validParts(parts, total) {
		t.Fatal("repeated part")
	}
}

func (s *testObjects) Delete(context.Context, string) error               { return nil }
func (s *testObjects) DeleteCovers(context.Context, string, string) error { return nil }

type testObjects struct {
	parts        []cos.Object
	completed    bool
	loseResponse bool
	probes       int
}

func (s *testObjects) Begin(context.Context, string) (string, error) { return "upload", nil }
func (s *testObjects) Abort(context.Context, string, string) error   { return nil }
func (s *testObjects) Parts(context.Context, string, string) ([]cos.Object, error) {
	return s.parts, nil
}

func (s *testObjects) Complete(context.Context, string, string, []cos.Object) error {
	s.completed = true
	if s.loseResponse {
		s.loseResponse = false
		return errors.New("response lost")
	}
	return nil
}

func (s *testObjects) Size(context.Context, string) (int64, error) {
	if !s.completed {
		return 0, &cos.ErrorResponse{Response: &http.Response{StatusCode: 404}}
	}
	return PartSize + 1, nil
}

func (s *testObjects) Probe(context.Context, string) (int64, error) { s.probes++; return 12345, nil }
func (s *testObjects) SignPart(context.Context, string, string, int, int64, string) (string, error) {
	return "signed", nil
}

func (s *testObjects) ReadURL(context.Context, string) (string, error)        { return "read", nil }
func (s *testObjects) Cover(context.Context, string, string, io.Reader) error { return nil }

// Only connection-local temporary tables receive test data.
func TestMySQLPrivateResumableVideo(t *testing.T) {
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
	ctx := context.Background()
	store := &testObjects{}
	s := New(db, store, PartSize*2, "")
	owner, other := newID(), newID()
	if _, err = db.Exec("CREATE TEMPORARY TABLE users (id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci PRIMARY KEY, nickname VARCHAR(80), status VARCHAR(8), username_normalized VARCHAR(80))"); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{owner, other} {
		if _, err = db.Exec("INSERT INTO users VALUES (?,?, 'active', ?)", user, user, user); err != nil {
			t.Fatal(err)
		}
	}
	id, err := s.Start(ctx, owner, Metadata{Title: "数学", Category: "基础课程"}, PartSize+1, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	if items, err := s.List(ctx, other, false); err != nil || len(items) != 0 {
		t.Fatal("foreign library", err)
	}
	if _, err = s.Play(ctx, other, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign playback", err)
	}
	if _, err = s.Parts(ctx, other, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign parts", err)
	}
	if err = s.Finish(ctx, other, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign completion", err)
	}
	if _, err = s.Play(ctx, owner, id); !errors.Is(err, ErrState) {
		t.Fatal("unfinished playback", err)
	}
	if _, err = s.Parts(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	store.parts = []cos.Object{{PartNumber: 1, Size: PartSize, ETag: "first"}}
	resumed := New(db, store, PartSize*2, "")
	got, err := resumed.Parts(ctx, owner, id)
	if err != nil || len(got) != 1 || got[0] != 1 {
		t.Fatal("resume", got, err)
	}
	if err = resumed.Finish(ctx, owner, id); !errors.Is(err, ErrIncomplete) {
		t.Fatal("incomplete", err)
	}
	store.parts = append(store.parts, cos.Object{PartNumber: 2, Size: 1, ETag: "second"})
	store.loseResponse = true
	if err = resumed.Finish(ctx, owner, id); err == nil {
		t.Fatal("expected lost completion")
	}
	for range 2 {
		if err = resumed.Finish(ctx, owner, id); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := resumed.List(ctx, owner, true)
	if err != nil || len(rows) != 1 || rows[0].DurationMS != 12345 || store.probes != 1 {
		t.Fatal("idempotent completion", rows, err)
	}
	if err = resumed.Edit(ctx, other, rows[0].ID, Metadata{Title: "改名"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign edit", err)
	}
	if _, err = resumed.Play(ctx, other, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("ready foreign playback", err)
	}
	if _, err = resumed.Play(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	asset := rows[0].ID
	creator, recipient, moderator := Viewer{ID: owner}, Viewer{ID: other}, Viewer{ID: newID(), Role: "operator"}
	revision := rows[0].Revision
	apply := func(who Viewer, action, note, target string) {
		t.Helper()
		if err := s.Apply(ctx, who, asset, action, Command{Revision: revision, Note: note, Target: target}); err != nil {
			t.Fatal(action, err)
		}
		revision++
	}
	visible := func(who Viewer, want bool) {
		t.Helper()
		page, err := s.Browse(ctx, who, Filter{Scope: "all", Page: 1, Keyword: "数学"})
		if err != nil || (len(page.Items) == 1) != want {
			t.Fatal("catalog visibility", len(page.Items), want, err)
		}
		_, err = s.Detail(ctx, who, asset, false)
		if (err == nil) != want {
			t.Fatal("detail visibility", want, err)
		}
	}
	visible(Viewer{}, false)
	apply(creator, "grant", "", other)
	visible(recipient, true)
	if _, err = s.Play(ctx, other, id); err != nil {
		t.Fatal(err)
	}
	apply(creator, "revoke", "", other)
	visible(recipient, false)
	apply(creator, "submit", "原创授权", "")
	visible(Viewer{}, false)
	if err = s.Apply(ctx, recipient, asset, "publish", Command{Revision: revision}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("non-moderator", err)
	}
	old := revision
	apply(creator, "withdraw", "", "")
	apply(creator, "submit", "原创授权", "")
	if err = s.Apply(ctx, moderator, asset, "publish", Command{Revision: old}); !errors.Is(err, ErrState) {
		t.Fatal("stale review", err)
	}
	apply(moderator, "reject", "需补充来源", "")
	if versions, err := resumed.Versions(ctx, moderator, asset); err != nil || len(versions) == 0 {
		t.Fatal("moderator rejected versions", err)
	}
	if _, err = resumed.Versions(ctx, Viewer{}, asset); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("guest rejected versions", err)
	}
	apply(creator, "submit", "授权已补充", "")
	apply(moderator, "publish", "", "")
	visible(Viewer{}, true)
	byCategory, err := s.Browse(ctx, Viewer{}, Filter{Scope: "public", Page: 1, Keyword: "课程"})
	if err != nil || len(byCategory.Items) != 1 || byCategory.Items[0].ID != asset {
		t.Fatal("keyword matches category", err)
	}
	if _, err = s.Play(ctx, "", id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("anonymous playback", err)
	}
	if err = s.Edit(ctx, owner, asset, Metadata{Title: "绕开复审"}); !errors.Is(err, ErrState) {
		t.Fatal("edit without confirmation", err)
	}
	if err = s.EditWithCover(ctx, owner, asset, Metadata{Title: "坏封面", ExpectedRevision: revision}, []byte("not an image")); !errors.Is(err, ErrInput) {
		t.Fatal("invalid cover edit", err)
	}
	visible(Viewer{}, true)
	if err = s.Edit(ctx, owner, asset, Metadata{Title: "数学", Tags: "代数", ExpectedRevision: revision}); err != nil {
		t.Fatal("confirmed edit", err)
	}
	revision++
	visible(Viewer{}, false)
	if _, err = resumed.Versions(ctx, moderator, asset); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("moderator private versions", err)
	}
	apply(creator, "submit", "修改后审核", "")
	apply(moderator, "publish", "", "")
	apply(moderator, "takedown", "授权到期", "")
	visible(Viewer{}, false)
	if versions, err := resumed.Versions(ctx, moderator, asset); err != nil || len(versions) == 0 {
		t.Fatal("moderator offline versions", err)
	}
	apply(creator, "submit", "续期授权", "")
	if _, err = s.Play(ctx, owner, id); !errors.Is(err, ErrState) {
		t.Fatal("play blocked on resubmit", err)
	}
	if _, err = s.ReadMedia(ctx, moderator, id, false, true); err != nil {
		t.Fatal("moderator preview", err)
	}
	apply(moderator, "publish", "", "")
	visible(Viewer{}, true)
	apply(creator, "delete", "", "")
	visible(Viewer{}, false)
	visible(creator, false)
	summary, err := s.ReviewSummary(ctx)
	if err != nil || summary.Counts["published"] != 0 || summary.Days[6] < 1 {
		t.Fatal("review summary", summary, err)
	}
	if _, err = s.Play(ctx, owner, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("deleted playback", err)
	}
	var contentAudits int
	if err = db.QueryRow("SELECT COUNT(*) FROM operation_audit WHERE action IN ('content.publish','content.reject','content.takedown') AND target_type='media_asset' AND target_id=? AND actor_role='operator' AND before_json IS NOT NULL AND after_json IS NOT NULL", asset).Scan(&contentAudits); err != nil || contentAudits != 5 {
		t.Fatal("moderation audits", contentAudits, err)
	}

}
