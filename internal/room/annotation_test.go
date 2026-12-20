package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDrawingValidation(t *testing.T) {
	d := Drawing{Kind: "rect", Color: "#ffcf40", AtMS: 400, Paths: [][]float64{{0, 0, 1, 1}}}
	if !d.valid(400, false) {
		t.Fatal("last frame rejected")
	}
	d.Text = "锁定画面上的反光区域"
	if !d.valid(400, false) {
		t.Fatal("shape caption rejected")
	}
	d.Text = strings.Repeat("帧", 201)
	if d.valid(400, false) {
		t.Fatal("oversized caption accepted")
	}
	d.Text = ""
	d.EndMS = &d.AtMS
	if d.valid(400, false) {
		t.Fatal("empty interval accepted")
	}
	d.EndMS = nil
	d.Paths[0][2] = 1.001
	if d.valid(400, false) {
		t.Fatal("outside frame accepted")
	}
	d.Kind = "pointer"
	d.Paths = [][]float64{{.2, .5}}
	if d.valid(400, false) || !d.valid(400, true) {
		t.Fatal("pointer persisted or ignored")
	}
}

func TestMySQLAnnotationRevisionsAndRecovery(t *testing.T) {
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
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, member := newID(), newID()
	for _, id := range []string{owner, member} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", id, id, id)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'lesson','','published',1)", asset, owner)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','lesson','',6000,'ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',6000,1)", version, version, asset, version)
	s := New(db, 2, [32]byte{})
	room, err := s.Create(ctx, owner, Command{ID: newID(), MediaVersionID: version, Settings: Settings{Name: "Annotation", Capacity: 2, JoinPolicy: "invite_only"}})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(actor string, c Command) Ack {
		t.Helper()
		if c.ID == "" {
			c.ID = newID()
		}
		a, err := s.Apply(ctx, room.RoomID, actor, c)
		if err != nil {
			t.Fatal(c.Type, err)
		}
		return a
	}
	inv := apply(owner, Command{Type: "invite.create"})
	if _, err = s.Accept(ctx, member, tokenFor(s.inviteKey[:], inv.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	create := Command{ID: newID(), Type: "annotation.create", AnnotationID: newID(), MediaVersionID: version, MediaEpoch: 1, Drawing: &Drawing{Kind: "arrow", Color: "#ffcf40", AtMS: 330, Paths: [][]float64{{0, 0, .25, .5}}}}
	if _, err = s.Apply(ctx, room.RoomID, member, create); !errors.Is(err, ErrDenied) {
		t.Fatal("missing grant", err)
	}
	apply(owner, Command{Type: "member.capability.grant", Capability: "annotate", Target: member, TargetVersion: 1})
	a := apply(member, create)
	if a != apply(member, create) || a.Revision != 1 {
		t.Fatal("duplicate create", a)
	}
	if got, err := s.ExitReceipt(ctx, room.RoomID, member, create.ID); err != nil || got != a {
		t.Fatal("receipt", got, err)
	}
	edit := create
	edit.ID = newID()
	edit.Type = "annotation.update"
	edit.ExpectedRevision = 1
	if apply(owner, edit).Revision != 2 {
		t.Fatal("update revision")
	}
	edit.ID = newID()
	if _, err = s.Apply(ctx, room.RoomID, member, edit); !errors.Is(err, errRevision) {
		t.Fatal("stale update", err)
	}
	edit.ExpectedRevision = 2
	edit.MediaEpoch = 2
	if _, err = s.Apply(ctx, room.RoomID, member, edit); !errors.Is(err, errMediaChanged) {
		t.Fatal("stale epoch", err)
	}
	edit.MediaEpoch = 1
	edit.Type = "annotation.delete"
	del := apply(member, edit)
	params := url.Values{"playback_resource_id": {version}, "mode": {"baseline"}, "through_seq": {strconv.FormatInt(a.Seq, 10)}}
	page, err := s.Annotations(ctx, room.RoomID, owner, params)
	if err != nil || len(page.Items) != 1 {
		t.Fatal("historical baseline", page, err)
	}
	params.Del("through_seq")
	page, err = s.Annotations(ctx, room.RoomID, owner, params)
	if err != nil || len(page.Items) != 0 {
		t.Fatal("deleted item remained", page, err)
	}
	params.Set("mode", "delta")
	params.Set("after_seq", strconv.FormatInt(a.Seq, 10))
	page, err = s.Annotations(ctx, room.RoomID, owner, params)
	if err != nil || len(page.Items) != 2 || page.Through != del.Seq {
		t.Fatal("delta", page, err)
	}
	var tombstone Annotation
	if json.Unmarshal(page.Items[1], &tombstone) != nil || tombstone.Drawing != nil || tombstone.Revision != 3 || tombstone.Author != member {
		t.Fatal("invalid deletion", tombstone)
	}
	// Page the original baseline while later updates, deletes and unrelated events arrive.
	firstID := ""
	var firstRevision, high Ack
	for i := 0; i < 35; i++ {
		c := create
		c.ID = newID()
		c.AnnotationID = newID()
		high = apply(member, c)
		if i == 0 {
			firstID = c.AnnotationID
			firstRevision = high
		}
	}
	base := url.Values{"playback_resource_id": {version}, "mode": {"baseline"}, "through_seq": {strconv.FormatInt(high.Seq, 10)}}
	first, err := s.Annotations(ctx, room.RoomID, owner, base)
	if err != nil || len(first.Items) != 32 || first.Next == 0 {
		t.Fatal("baseline first page", err)
	}
	change := create
	change.ID = newID()
	change.AnnotationID = firstID
	change.ExpectedRevision = firstRevision.Revision
	change.Type = "annotation.delete"
	apply(owner, change)
	base.Set("after_seq", strconv.FormatInt(first.Next, 10))
	second, err := s.Annotations(ctx, room.RoomID, owner, base)
	if err != nil || len(second.Items) != 3 || second.Next != 0 {
		t.Fatal("unstable baseline", err)
	}
	for i := 0; i < 129; i++ {
		apply(owner, Command{Type: "playback.seek", MediaVersionID: version, MediaEpoch: 1, PositionMS: &create.Drawing.AtMS})
	}
	params.Set("after_seq", strconv.FormatInt(high.Seq, 10))
	delta, err := s.Annotations(ctx, room.RoomID, owner, params)
	if err != nil || len(delta.Items) != 1 || delta.Through-high.Seq <= 128 {
		t.Fatal("long gap", err, delta.Through)
	}
	// A failed event write rolls back the revision and its receipt as one transaction.
	next := delta.Through + 1
	exec("INSERT INTO room_events(room_id,seq,event_type,payload,created_at_ms) VALUES (?,?,'test',JSON_OBJECT(),0)", room.RoomID, next)
	failed := create
	failed.ID = newID()
	failed.AnnotationID = newID()
	if _, err = s.Apply(ctx, room.RoomID, member, failed); err == nil {
		t.Fatal("expected transaction failure")
	}
	exec("DELETE FROM room_events WHERE room_id=? AND seq=?", room.RoomID, next)
	if ack := apply(member, failed); ack.Seq != next || ack.Revision != 1 {
		t.Fatal("rollback failed", ack)
	}
	otherVersion := newID()
	secondAsset := newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'second lesson','','published',2)", secondAsset, owner)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','second lesson','',6000,'ready','unlisted','own',2,2)", otherVersion)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',6000,2)", otherVersion, otherVersion, secondAsset, otherVersion)
	apply(owner, Command{Type: "room.media.change", MediaEpoch: 1, MediaVersionID: otherVersion})
	view := url.Values{"playback_resource_id": {otherVersion}}
	page, err = s.Annotations(ctx, room.RoomID, owner, view)
	if err != nil || len(page.Items) != 0 {
		t.Fatal("drawing leaked across versions", err)
	}
	apply(owner, Command{Type: "room.media.change", MediaEpoch: 2, MediaVersionID: version})
	stale := create
	stale.ID = newID()
	stale.AnnotationID = newID()
	if _, err = s.Apply(ctx, room.RoomID, member, stale); !errors.Is(err, errMediaChanged) {
		t.Fatal("previous visit accepted", err)
	}
	view.Set("playback_resource_id", version)
	page, err = s.Annotations(ctx, room.RoomID, owner, view)
	if err != nil || len(page.Items) != 32 {
		t.Fatal("return to original version", err)
	}
	// Losing private media access after taking a snapshot must also redact WS replay.
	snap, err := s.Snapshot(ctx, room.RoomID, member)
	if err != nil {
		t.Fatal(err)
	}
	final := create
	final.ID = newID()
	final.AnnotationID = newID()
	final.MediaEpoch = 3
	saved := apply(owner, final)
	snap.Seq = saved.Seq
	exec("UPDATE media_assets SET publication_status='private' WHERE id=?", asset)
	if _, err = s.Annotations(ctx, room.RoomID, member, view); !errors.Is(err, ErrWatch) {
		t.Fatal("revoked media read", err)
	}
	ev, err := s.LiveEvents(ctx, member, saved.Seq-1, snap)
	if err != nil || len(ev) != 1 || len(ev[0].Annotation) != 0 {
		t.Fatal("revoked media broadcast", err)
	}
	if _, err = s.Apply(ctx, room.RoomID, member, final); !errors.Is(err, ErrWatch) {
		t.Fatal("revoked media write", err)
	}
	apply(owner, Command{Type: "room.end"})
	page, err = s.Annotations(ctx, room.RoomID, owner, view)
	if err != nil || len(page.Items) == 0 {
		t.Fatal("archive", err)
	}
	final.ID = newID()
	if _, err = s.Apply(ctx, room.RoomID, owner, final); !errors.Is(err, ErrClosed) {
		t.Fatal("archived write", err)
	}
}
