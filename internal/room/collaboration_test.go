package room

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// This workflow exercises independent authors, durable operation history and scoped note reads.
func TestMySQLRoomCollaborationAndNoteScopes(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	host, peer, outsider := newID(), newID(), newID()
	for _, id := range []string{host, peer, outsider} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$fixture',1,1)", id, id, id)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'课程','','published',1)", asset, host)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_by_user_id,created_at_ms,updated_at_ms) VALUES (?,'upload','课程','',90000,'ready','unlisted','own',?,1,1)", version, host)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',90000,1)", version, version, asset, version)
	s := New(db, 3, [32]byte{})
	created, err := s.Create(ctx, host, Command{ID: newID(), MediaVersionID: version, Settings: Settings{Name: "协作", Capacity: 3, JoinPolicy: "invite_only"}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.RoomID
	apply := func(actor string, c Command) Ack {
		t.Helper()
		if c.ID == "" {
			c.ID = newID()
		}
		ack, e := s.Apply(ctx, id, actor, c)
		if e != nil {
			t.Fatal(c.Type, e)
		}
		return ack
	}
	denied := func(actor string, c Command, want error) {
		t.Helper()
		c.ID = newID()
		if _, e := s.Apply(ctx, id, actor, c); !errors.Is(e, want) {
			t.Fatalf("%s: got %v, want %v", c.Type, e, want)
		}
	}
	inv := apply(host, Command{Type: "invite.create"})
	join := func(actor string) {
		t.Helper()
		if _, e := s.Accept(ctx, actor, tokenFor(s.inviteKey[:], inv.InviteID), Command{ID: newID()}); e != nil {
			t.Fatal(e)
		}
	}
	join(peer)
	request := Command{Type: "capability.request.create", ID: newID(), Capability: "annotate"}
	apply(peer, request)
	draw := Command{Type: "annotation.create", AnnotationID: newID(), MediaVersionID: version, MediaEpoch: 1, Drawing: &Drawing{Kind: "rect", Color: "#ffcf40", AtMS: 1234, Paths: [][]float64{{0, 0, .2, .4}}}}
	denied(peer, draw, ErrDenied)
	decision := Command{Type: "capability.request.decide", ID: newID(), RequestID: request.ID, Decision: "approve"}
	denied(peer, decision, ErrDenied)
	first := apply(host, decision)
	if again := apply(host, decision); first.Seq != again.Seq {
		t.Fatal("duplicate approval")
	}
	a := apply(peer, draw)
	edit := draw
	edit.Type = "annotation.update"
	edit.ExpectedRevision = 1
	b := apply(peer, edit)
	history := func(kind string, seq, revision int64) Ack {
		t.Helper()
		return apply(peer, Command{Type: "annotation." + kind, OperationSeq: seq, ExpectedRevision: revision, MediaVersionID: version, MediaEpoch: 1})
	}
	history("undo", b.Seq, 2)
	history("undo", a.Seq, 3)
	history("redo", a.Seq, 4)
	history("redo", b.Seq, 5)
	edit.ExpectedRevision = 6
	apply(host, edit)
	denied(peer, Command{Type: "annotation.undo", OperationSeq: b.Seq, ExpectedRevision: 6, MediaVersionID: version, MediaEpoch: 1}, errRevision)
	snap, err := s.Snapshot(ctx, id, peer)
	if err != nil || snap.Undo == nil || !snap.Undo.Conflict || snap.Undo.Revision != 7 {
		t.Fatalf("foreign edit conflict: %+v %v", snap.Undo, err)
	}
	history("undo", b.Seq, 7)
	// A different object remains independently undoable; deletion restores its previous geometry.
	draw.AnnotationID = newID()
	apply(peer, draw)
	del := draw
	del.Type = "annotation.delete"
	del.ExpectedRevision = 1
	deleted := apply(peer, del)
	history("undo", deleted.Seq, 2)
	history("redo", deleted.Seq, 3)
	ms := int64(1000)
	question := apply(peer, Command{Type: "chat.send", Body: "提问", PositionMS: &ms, MediaEpoch: 1, MediaVersionID: version})
	reply := apply(host, Command{Type: "chat.send", Body: "回复", ReplyTo: question.Seq})
	if reply.Message.Quote == nil || reply.Message.Quote.Actor != peer {
		t.Fatal("quote missing source")
	}
	apply(host, Command{Type: "chat.question.set_status", MessageSeq: question.Seq, Decision: "answered"})
	page, err := s.Discussion(ctx, id, peer, "", "", "answered", "")
	if err != nil || len(page.Items) != 1 {
		t.Fatal("question index", err, len(page.Items))
	}
	mute := apply(host, Command{Type: "member.chat.mute", Target: peer, TargetVersion: 1})
	denied(peer, Command{Type: "chat.send", Body: "引用", ReplyTo: question.Seq}, errMuted)
	n := NoteWrite{ID: newID(), Operation: newID(), Title: "标题", Body: "第一稿 https://fixture.test/a?q-signature=secret", Anchor: &NoteAnchor{RoomID: id, PlaybackResourceID: version, Epoch: 1, Position: ms}}
	if _, err = s.WriteNote(ctx, peer, "POST", n); err != nil {
		t.Fatal("muted note", err)
	}
	share := ShareInput{ID: newID(), Scope: "room", Target: id, Revision: 1}
	if _, err = s.ShareNote(ctx, peer, n.ID, share); !errors.Is(err, errMuted) {
		t.Fatal("muted room share", err)
	}
	apply(host, Command{Type: "member.chat.unmute", Target: peer, TargetVersion: 1, ExpectedRevision: mute.Seq})
	if _, err = s.ShareNote(ctx, peer, n.ID, share); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadNoteShare(ctx, outsider, share.ID); !errors.Is(err, noteMissing) {
		t.Fatal("outsider", err)
	}
	join(outsider)
	read, err := s.ReadNoteShare(ctx, outsider, share.ID)
	if err != nil || strings.Contains(read.Body, "secret") {
		t.Fatal("room share", err)
	}
	apply(outsider, Command{Type: "member.leave"})
	if _, err = s.ReadNoteShare(ctx, outsider, share.ID); !errors.Is(err, noteMissing) {
		t.Fatal("former member", err)
	}
	direct := ShareInput{ID: newID(), Scope: "user", Target: outsider, Revision: 1}
	if _, err = s.ShareNote(ctx, peer, n.ID, direct); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ShareNote(ctx, peer, n.ID, direct); err != nil {
		t.Fatal("duplicate share", err)
	}
	n.Operation = newID()
	n.Revision = 1
	n.Body = "第二稿"
	if _, err = s.WriteNote(ctx, peer, "PATCH", n); err != nil {
		t.Fatal(err)
	}
	read, err = s.ReadNoteShare(ctx, outsider, direct.ID)
	if err != nil || !strings.Contains(read.Body, "第一稿") || strings.Contains(read.Body, "第二稿") {
		t.Fatal("shared revision changed", err)
	}
	if _, err = s.ReadNoteShare(ctx, host, direct.ID); !errors.Is(err, noteMissing) {
		t.Fatal("wrong audience", err)
	}
	export := NoteExport{Format: "txt", Items: []ExportSelection{{n.ID, 2}}}
	if _, err = s.ExportNotes(ctx, outsider, export); !errors.Is(err, noteMissing) {
		t.Fatal("recipient exported original", err)
	}
	text, err := s.ExportNotes(ctx, peer, export)
	if err != nil || !strings.Contains(text, "00:00:01") || !strings.Contains(text, "第二稿") {
		t.Fatal("export missing anchor", err)
	}
	if err = s.RevokeNoteShare(ctx, peer, n.ID, direct.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadNoteShare(ctx, outsider, direct.ID); !errors.Is(err, noteMissing) {
		t.Fatal("revoked", err)
	}
	n.Revision = 2
	n.Operation = newID()
	n.Anchor = nil
	if _, err = s.WriteNote(ctx, peer, "DELETE", n); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadNoteShare(ctx, host, share.ID); !errors.Is(err, noteMissing) {
		t.Fatal("deleted original", err)
	}
}
