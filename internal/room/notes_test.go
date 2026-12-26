package room

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"syncroom/internal/catalog/catalogdb"
	"syncroom/internal/room/roomdb"
)

func TestPresentPersonalNoteAnchor(t *testing.T) {
	resourceID := newID()
	n := presentNote(roomdb.Note{
		ID: newID(), PlaybackResourceID: resourceID, MediaTitle: "在线观看测试",
		PositionMs: 4200, Revision: 1,
	})
	if n.Anchor == nil || n.Anchor.RoomID != "" || n.Anchor.PlaybackResourceID != resourceID || n.Anchor.Position != 4200 {
		t.Fatalf("personal anchor = %#v", n.Anchor)
	}
	global := presentNote(roomdb.Note{PlaybackResourceID: resourceID, PositionMs: -1})
	if global.Anchor != nil || !global.Global {
		t.Fatalf("global note anchor = %#v", global)
	}
	roomOnly := presentNote(roomdb.Note{RoomID: newID(), PositionMs: 100})
	if roomOnly.Anchor != nil {
		t.Fatalf("room note without playback resource = %#v", roomOnly.Anchor)
	}
}

func TestMySQLNotesAfterForcedArchive(t *testing.T) {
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
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	owner, peer, admin := newID(), newID(), newID()
	for user, role := range map[string]string{owner: "user", peer: "user", admin: "admin"} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,role,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$test',?,1,1)", user, user, user, role)
	}
	media := func() (string, string) {
		t.Helper()
		a, v := newID(), newID()
		exec("INSERT INTO media_assets(id,owner_id,title,description,created_at_ms) VALUES(?,?,'教学视频','',1)", a, owner)
		exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES(?,'upload','教学视频','',10000,'ready','unlisted','own',1,1)", v)
		exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES(?,?,?,?,'ready',10000,1)", v, v, a, v)
		return a, v
	}
	asset, a := media()
	_, b := media()
	s := New(db, 1, [32]byte{})
	created, err := s.Create(ctx, owner, Command{ID: newID(), MediaVersionID: a, Settings: Settings{Name: "回看", Capacity: 3, JoinPolicy: "invite_only"}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.RoomID
	exec("INSERT INTO room_members(room_id,user_id,status,joined_at_ms,status_changed_at_ms) VALUES(?,?,'active',1,1)", id, peer)
	exec("INSERT INTO media_room_grants(asset_id,room_id,granted_by_user_id,granted_at_ms) VALUES(?,?,?,1)", asset, id, owner)
	if _, err = s.Apply(ctx, id, owner, Command{ID: newID(), Type: "room.media.change", MediaVersionID: b, MediaEpoch: 1, ShareRoom: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ForceEnd(ctx, id, peer, newID(), "无权限"); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	managed, e := s.AdminRooms(ctx, admin, url.Values{"q": {"回看"}})
	if e != nil || len(managed.Items) == 0 {
		t.Fatal("admin room search", managed, e)
	}
	listed := managed.Items[0]
	if listed.ID != id || listed.Capacity != 3 || listed.JoinPolicy != "invite_only" || listed.MediaTitle != "教学视频" || listed.PlaybackResourceID != b || listed.OperatorName != "" {
		t.Fatal("admin room list summary", listed)
	}
	command := newID()
	end, err := s.ForceEnd(ctx, id, admin, command, "测试结束")
	if err != nil {
		t.Fatal(err)
	}
	managed, e = s.AdminRooms(ctx, admin, url.Values{"q": {"回看"}})
	if e != nil || len(managed.Items) == 0 || managed.Items[0].OperatorName != admin || managed.Items[0].Reason != "测试结束" {
		t.Fatal("admin room list disposition", managed, e)
	}
	if replay, e := s.ForceEnd(ctx, id, admin, command, "测试结束"); e != nil || replay != end || replay.EndKind != "admin" {
		t.Fatal(replay, e)
	}
	var forceAudits int
	if e := db.QueryRow("SELECT COUNT(*) FROM operation_audit WHERE action='room.force_end' AND target_type='room' AND target_id=? AND actor_role='admin' AND request_id=? AND result='success'", id, command).Scan(&forceAudits); e != nil || forceAudits != 1 {
		t.Fatal("force end audit", forceAudits, e)
	}
	if _, e := s.Apply(ctx, id, owner, Command{Type: "room.end", ID: newID()}); !errors.Is(e, ErrClosed) {
		t.Fatal(e)
	}
	archive, e := s.Archive(ctx, peer, id)
	if e != nil || len(archive.Segments) != 2 || archive.Segments[0].PlaybackResourceID != a || archive.Kind != "admin" {
		t.Fatal(archive, e)
	}
	detail, e := s.AdminRoom(ctx, admin, id)
	if e != nil || detail.Capacity != 3 || detail.JoinPolicy != "invite_only" || detail.MediaTitle != "教学视频" || detail.PlaybackStatus != "ended" || detail.EndKind != "admin" || detail.ForceEnd == nil || detail.ForceEnd.CommandID != command || detail.ForceEnd.Reason != "测试结束" || detail.ForceEnd.OperatorName != admin || detail.Archive == nil || detail.Archive.FinalSeq != end.FinalSeq || len(detail.Archive.Segments) != 2 {
		t.Fatal("admin room detail", detail, e)
	}
	if _, e = s.AdminRoom(ctx, peer, id); !errors.Is(e, ErrDenied) {
		t.Fatal("non-admin room detail", e)
	}
	if _, e = s.AdminRoom(ctx, admin, newID()); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal("missing room detail", e)
	}
	w := NoteWrite{ID: newID(), Operation: newID(), Title: "疑问", Body: "第一个画面", Anchor: &NoteAnchor{id, a, 1, 7000, ""}}
	first, e := s.WriteNote(ctx, peer, "POST", w)
	if e != nil {
		t.Fatal(e)
	}
	if replay, e := s.WriteNote(ctx, peer, "POST", w); e != nil || first != replay {
		t.Fatal(replay, e)
	}
	w.Body += "改"
	if _, e = s.WriteNote(ctx, peer, "POST", w); !errors.Is(e, ErrReused) {
		t.Fatal(e)
	}
	for _, other := range []string{admin, owner} {
		if _, e = s.Note(ctx, other, w.ID); !errors.Is(e, noteMissing) {
			t.Fatal(e)
		}
	}
	page, e := s.Notes(ctx, peer, url.Values{"q": {"画面"}, "room_id": {id}, "asset_id": {asset}})
	if e != nil || len(page.Items) != 1 || page.Rooms[0].Label != "回看" {
		t.Fatal(page, e)
	}
	signing := catalogdb.RoomPlaybackKeyParams{RoomID: id, Viewer: peer, ResourceID: a, Personal: true}
	catalog := catalogdb.New(db)
	if _, e = catalog.RoomPlaybackKey(ctx, signing); e != nil {
		t.Fatal(e)
	}
	exec("DELETE FROM media_room_grants WHERE room_id=? AND asset_id=?", id, asset)
	if _, e = catalog.RoomPlaybackKey(ctx, signing); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal(e)
	}
	w.Revision = 1
	w.Anchor = nil
	w.Operation = newID()
	if _, e = s.WriteNote(ctx, owner, "PATCH", w); !errors.Is(e, noteMissing) {
		t.Fatal(e)
	}
	if _, e = s.WriteNote(ctx, peer, "PATCH", w); e != nil {
		t.Fatal(e)
	}
	w.Operation = newID()
	if _, e = s.WriteNote(ctx, peer, "PATCH", w); !errors.Is(e, noteConflict) {
		t.Fatal(e)
	}
	w.Revision = 2
	w.Operation = newID()
	if _, e = s.WriteNote(ctx, peer, "DELETE", w); e != nil {
		t.Fatal(e)
	}
	if _, e = s.WriteNote(ctx, peer, "DELETE", w); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Note(ctx, peer, w.ID); !errors.Is(e, noteMissing) {
		t.Fatal(e)
	}
	personalResource := newID()
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES(?,'external','在线观看测试','',60000,'ready','public','verified',1,1)", personalResource)
	personalWrite := NoteWrite{
		ID: newID(), Operation: newID(), Title: "在线观看", Body: "个人时间点笔记",
		Anchor: &NoteAnchor{PlaybackResourceID: personalResource, Position: 5000},
	}
	if _, e = s.WriteNote(ctx, peer, "POST", personalWrite); e != nil {
		t.Fatal(e)
	}
	personalNote, e := s.Note(ctx, peer, personalWrite.ID)
	if e != nil || personalNote.Anchor == nil || personalNote.Anchor.RoomID != "" ||
		personalNote.Anchor.PlaybackResourceID != personalResource || personalNote.Anchor.Position != 5000 ||
		personalNote.MediaTitle != "在线观看测试" {
		t.Fatalf("personal note = %#v, err = %v", personalNote, e)
	}
	personalPage, e := s.Notes(ctx, peer, url.Values{"playback_resource_id": {personalResource}})
	if e != nil || len(personalPage.Items) != 1 || personalPage.Items[0].ID != personalWrite.ID {
		t.Fatalf("personal notes = %#v, err = %v", personalPage, e)
	}
}
