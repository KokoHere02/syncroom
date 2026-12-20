package personal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

// TestReviewIsolation covers late reports, live playback, permission loss and account-scoped preferences.
func TestReviewIsolation(t *testing.T) {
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
	service := New(db)
	var owner, viewer, asset, resource, version, first, latest, room, live string
	if err = db.QueryRow("SELECT UUID(),UUID(),UUID(),UUID(),UUID(),UUID(),UUID(),UUID(),UUID()").Scan(&owner, &viewer, &asset, &resource, &version, &first, &latest, &room, &live); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, viewer} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$test',1,1)", user, user, user)
	}
	exec("INSERT INTO media_assets(id,owner_id,title,description,created_at_ms,publication_status) VALUES(?,?,'Private title','',1,'private')", asset, owner)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_by_user_id,created_at_ms,updated_at_ms) VALUES(?,'upload','Private title','',20000,'ready','unlisted','own',?,1,1)", resource, owner)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES(?,?,?,?,'ready',20000,1)", version, resource, asset, rand.Text())
	exec("INSERT INTO media_user_grants VALUES(?,?,1)", asset, viewer)
	exec("INSERT INTO rooms(id,creator_id,owner_id,playback_resource_id,name,description,capacity,status,join_policy,settings_version,last_seq,created_at_ms,updated_at_ms,position_ms) VALUES(?,?,?,?,'Study','',3,'active','paused',1,1,1,1,6000)", room, owner, owner, resource)
	exec("INSERT INTO room_members(room_id,user_id,status,joined_at_ms,status_changed_at_ms) VALUES(?,?,'active',1,1)", room, viewer)
	for _, s := range []Start{{ID: first, PlaybackResourceID: resource, Source: "video"}, {ID: latest, PlaybackResourceID: resource, Source: "video"}, {ID: live, Room: room, PlaybackResourceID: resource, Source: "live"}} {
		if err := service.Start(ctx, viewer, s); err != nil {
			t.Fatal(err)
		}
		if err := service.Progress(ctx, viewer, s.ID, Progress{Seq: 1, Position: 10000}); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Progress(ctx, viewer, latest, Progress{Seq: 2, Position: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := service.Progress(ctx, viewer, first, Progress{Seq: 8, Position: 18000}); err != nil {
		t.Fatal(err)
	}
	list, err := service.History(ctx, viewer, "", url.Values{})
	if err != nil || len(list.Items) != 3 {
		t.Fatal("history", err)
	}
	for _, item := range list.Items {
		if item.Position != 5000 {
			t.Fatal("late or live progress overwrote personal review")
		}
	}
	var at, seq int64
	if err = db.QueryRow("SELECT position_ms,last_seq FROM rooms WHERE id=?", room).Scan(&at, &seq); err != nil || at != 6000 || seq != 1 {
		t.Fatal("shared playback changed", err)
	}
	if _, err := service.Favorite(ctx, viewer, asset, "PUT"); err != nil {
		t.Fatal(err)
	}
	exec("DELETE FROM media_user_grants WHERE user_id=? AND asset_id=?", viewer, asset)
	favorites, err := service.Favorites(ctx, viewer, url.Values{})
	if err != nil || len(favorites.Items) != 1 || favorites.Items[0].Title != "" {
		t.Fatal("restricted favorite", err)
	}
	list, err = service.History(ctx, viewer, "", url.Values{"q": {"Private title"}})
	if err != nil || len(list.Items) != 0 {
		t.Fatal("private title disclosed by search", err)
	}
	if _, err = service.History(ctx, owner, first, url.Values{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("another person's history accessible")
	}
	rev := int64(0)
	volume := 35
	if _, err = service.Change(ctx, viewer, Change{Revision: &rev, Volume: &volume}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Change(ctx, viewer, Change{Revision: &rev, Volume: &volume}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale preference accepted")
	}
	prefs, err := service.Preferences(ctx, owner)
	if err != nil || prefs.Volume != 100 {
		t.Fatal("preferences crossed accounts", err)
	}
}
