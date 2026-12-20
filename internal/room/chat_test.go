package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func TestMySQLChatDeliveryAndMembership(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, peer, outsider := newID(), newID(), newID()
	for _, id := range []string{owner, peer, outsider} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", id, id, id)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'Chat','','published',1)", asset, owner)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','Chat','',90000,'ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES (?,?,?,?,'ready',90000,1)", version, version, asset, version)
	s := New(db, 5, [32]byte{})
	created, err := s.Create(ctx, owner, Command{ID: newID(), MediaVersionID: version, Settings: Settings{Name: "Chat", Capacity: 3, JoinPolicy: "invite_only"}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.RoomID
	apply := func(actor string, c Command) Ack {
		t.Helper()
		if c.ID == "" {
			c.ID = newID()
		}
		ack, err := s.Apply(ctx, id, actor, c)
		if err != nil {
			t.Fatal(c.Type, err)
		}
		return ack
	}
	inv := apply(owner, Command{Type: "invite.create"})
	if _, err = s.Accept(ctx, peer, tokenFor(s.inviteKey[:], inv.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	ms := int64(4100)
	q := Command{Type: "chat.send", ID: newID(), Body: "问题", MediaVersionID: version, MediaEpoch: 1, PositionMS: &ms}
	if _, err = s.Apply(ctx, id, outsider, q); !errors.Is(err, ErrDenied) {
		t.Fatal("outsider send", err)
	}
	if _, err = s.Messages(ctx, id, outsider, "", ""); !errors.Is(err, ErrDenied) {
		t.Fatal("outsider read", err)
	}
	result := make(chan Ack, 2)
	failures := make(chan error, 2)
	for range 2 {
		go func() { ack, err := s.Apply(ctx, id, peer, q); result <- ack; failures <- err }()
	}
	first, again := <-result, <-result
	if err1, err2 := <-failures, <-failures; err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if first.Message == nil || again.Seq != first.Seq || *first.Message.Position != ms {
		t.Fatal("duplicate receipt", first, again)
	}
	changed := q
	changed.Body = "different"
	if _, err = s.Apply(ctx, id, peer, changed); !errors.Is(err, ErrReused) {
		t.Fatal("reused ID", err)
	}
	stale := q
	stale.ID = newID()
	stale.MediaEpoch++
	if _, err = s.Apply(ctx, id, peer, stale); !errors.Is(err, errMediaChanged) {
		t.Fatal("stale timestamp", err)
	}
	// Scheduling a message into an occupied sequence forces a transaction failure.
	exec("INSERT INTO room_messages(room_id,seq,created_at_ms,message) VALUES (?,?,0,JSON_OBJECT())", id, first.Seq+1)
	next := Command{Type: "chat.send", ID: newID(), Body: "next"}
	if _, err = s.Apply(ctx, id, peer, next); err == nil {
		t.Fatal("expected insert failure")
	}
	exec("DELETE FROM room_messages WHERE room_id=? AND seq=?", id, first.Seq+1)
	if ack := apply(peer, next); ack.Seq != first.Seq+1 {
		t.Fatal("failed write advanced the room")
	}
	apply(owner, Command{Type: "member.remove", Target: peer, TargetVersion: 1, Ban: true})
	if _, err = s.Messages(ctx, id, peer, "", "1"); !errors.Is(err, ErrBanned) {
		t.Fatal("banned history", err)
	}
	if _, err = s.Apply(ctx, id, peer, q); !errors.Is(err, ErrBanned) {
		t.Fatal("banned replay", err)
	}
	end := apply(owner, Command{Type: "room.end"})
	history, err := s.Messages(ctx, id, owner, "", "")
	if err != nil || history.More || len(history.Items) != 5 || history.Through != end.Seq {
		t.Fatal("archive", history, err)
	}
	var last ChatMessage
	if err = json.Unmarshal(history.Items[4], &last); err != nil || last.Kind != "system" || last.Seq != end.Seq {
		t.Fatal("archive notice", last, err)
	}
	if _, err = s.Apply(ctx, id, owner, Command{ID: newID(), Type: "chat.send", Body: "closed"}); !errors.Is(err, ErrClosed) {
		t.Fatal("archived send", err)
	}
}
