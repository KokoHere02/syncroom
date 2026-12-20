package room

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"syncroom/internal/catalog"
)

func TestMySQLPlaybackAndSwitch(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	a, b := newID(), newID()
	for _, user := range []string{a, b} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", user, user, user)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'test','','published',1)", asset, a)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','test','',120000,'ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',120000,1)", version, version, asset, version)
	s := New(db, 1, [32]byte{})
	create := func(actor string) string {
		t.Helper()
		ack, e := s.Create(ctx, actor, Command{ID: newID(), MediaVersionID: version, Settings: Settings{Name: "test", Capacity: 2, JoinPolicy: "invite_only"}})
		if e != nil {
			t.Fatal(e)
		}
		return ack.RoomID
	}
	id, other := create(a), create(b)
	apply := func(actor string, c Command) Ack {
		t.Helper()
		if c.ID == "" {
			c.ID = newID()
		}
		ack, e := s.Apply(ctx, id, actor, c)
		if e != nil {
			t.Fatal(e)
		}
		return ack
	}
	denied := func(actor string, c Command) {
		t.Helper()
		c.ID = newID()
		if _, e := s.Apply(ctx, id, actor, c); e == nil {
			t.Fatal("unexpected success", c.Type)
		}
	}
	invite := apply(a, Command{Type: "invite.create"})
	if _, err := s.Accept(ctx, b, tokenFor(s.inviteKey[:], invite.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	snap := func() *Playback {
		t.Helper()
		r, err := s.Snapshot(ctx, id, b)
		if err != nil || r.Playback == nil {
			t.Fatal("snapshot", err)
		}
		return r.Playback
	}
	if p := snap(); p.Playing || p.DurationMS != 120000 || p.Epoch != 1 || p.PositionMS != 0 {
		t.Fatal(p)
	}
	pos := int64(30000)
	seek := Command{Type: "playback.seek", ID: newID(), MediaEpoch: 1, MediaVersionID: version, PositionMS: &pos}
	denied(b, seek)
	grant := apply(a, Command{Type: "member.capability.grant", Target: b, TargetVersion: 1, Capability: "seek"})
	ack := apply(b, seek)
	if apply(b, seek) != ack || snap().PositionMS != pos {
		t.Fatal("repeat seek")
	}
	if result, err := s.ExitReceipt(ctx, id, b, ack.ID); err != nil || result != ack {
		t.Fatal("playback receipt", err)
	}
	denied(b, Command{Type: "playback.play", MediaEpoch: 1, MediaVersionID: version})
	apply(a, Command{Type: "member.capability.revoke", Target: b, TargetVersion: 1, Capability: "seek", ExpectedGrant: grant.Seq})
	denied(b, seek)
	play := Command{Type: "playback.play", MediaEpoch: 1, MediaVersionID: version}
	apply(a, play)
	apply(a, Command{Type: "playback.rate", MediaEpoch: 1, MediaVersionID: version, Rate: 1.5})
	if p := snap(); !p.Playing || p.Rate != 1.5 || p.PositionMS < pos {
		t.Fatal(p)
	}
	apply(a, Command{Type: "playback.pause", MediaEpoch: 1, MediaVersionID: version})
	if snap().Playing {
		t.Fatal("pause")
	}
	private, next := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'next','','private',1)", private, a)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','next','',65000,'ready','unlisted','own',1,1)", next)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',65000,1)", next, next, private, next)
	change := Command{Type: "room.media.change", MediaEpoch: 1, PlaybackResourceID: next}
	denied(b, change)
	denied(a, change)
	if snap().PlaybackResourceID != version {
		t.Fatal("partial switch")
	}
	change.ShareRoom = true
	// If the transaction fails after the implicit grant, both grant and switch roll back.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	locked, err := q.LockRoom(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = changeMedia(ctx, q, locked, a, change, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	withoutGrant := change
	withoutGrant.ShareRoom = false
	denied(a, withoutGrant)
	if snap().PlaybackResourceID != version {
		t.Fatal("media switched on rollback")
	}
	apply(a, change)
	if p := snap(); p.Epoch != 2 || p.PlaybackResourceID != next || p.Rate != 1 || p.PositionMS != 0 || p.Playing {
		t.Fatal(p)
	}
	// A fresh service instance has only durable room state to recover from.
	recovered, err := New(db, 1, [32]byte{}).Snapshot(ctx, id, b)
	if err != nil || recovered.Playback == nil || *recovered.Playback != *snap() {
		t.Fatal("recovered wrong timeline", err)
	}
	if events, err := s.Events(ctx, id, 1, 130); err != nil || events != nil {
		t.Fatal("large gap should request a full snapshot", err)
	}
	old, err := s.Snapshot(ctx, other, b)
	if err != nil || old.Playback.Version != 1 {
		t.Fatal("room isolation", err)
	}
	apply(a, Command{Type: "room.media.change", MediaVersionID: version, MediaEpoch: 2})
	play.ID = newID()
	if _, err := s.Apply(ctx, id, a, play); !errors.Is(err, errMediaChanged) {
		t.Fatal("late A command", err)
	}
	play.ID = newID()
	play.MediaEpoch = 3
	apply(a, play)
	apply(a, Command{Type: "room.end"})
	if snap().Playing {
		t.Fatal("archive advanced")
	}
	// A room-specific grant is discoverable only in that active room's owner picker.
	exec("INSERT INTO media_room_grants(asset_id,room_id,granted_by_user_id,granted_at_ms) VALUES (?,?,?,1)", private, other, a)
	library := catalog.New(db, nil, 1, "")
	for _, scope := range []string{other, id, ""} {
		page, err := library.Browse(ctx, catalog.Viewer{ID: b}, catalog.Filter{Scope: "all", Keyword: "next", Page: 1, PickerRoom: scope})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range page.Items {
			if item.VersionID == next {
				found = true
			}
		}
		if found != (scope == other) {
			t.Fatal("room-only media visibility", scope)
		}
	}
	// Whichever wins the room lock must leave every active member able to watch.
	privateB, versionB := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'race','','private',1)", privateB, b)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','race','',50000,'ready','unlisted','own',1,1)", versionB)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',50000,1)", versionB, versionB, privateB, versionB)
	link, err := s.Apply(ctx, other, b, Command{Type: "invite.create", ID: newID()})
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	go func() {
		_, err := s.Apply(ctx, other, b, Command{Type: "room.media.change", ID: newID(), MediaEpoch: 1, MediaVersionID: versionB})
		results <- err
	}()
	go func() {
		_, err := s.Accept(ctx, a, tokenFor(s.inviteKey[:], link.InviteID), Command{ID: newID()})
		results <- err
	}()
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatal("expected one of join and restricted switch to win", first, second)
	}

}

func TestPlaybackClockAtEnd(t *testing.T) {
	p := Playback{PositionMS: 30000, DurationMS: 50000, AnchorMS: 1000, Rate: 1.5, Playing: true}
	if p.position(9000) != 42000 || p.position(500) != 30000 {
		t.Fatal("incorrect time projection")
	}
	p.finish(20000)
	if p.Playing || p.PositionMS != 50000 || p.position(50000) != 50000 {
		t.Fatal("end did not freeze")
	}
}
