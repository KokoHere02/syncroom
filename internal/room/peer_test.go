package room

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"syncroom/internal/catalog/catalogdb"
)

func TestPeerSignalsAreSocketAndEpochScoped(t *testing.T) {
	s := New(nil, 3, [32]byte{})
	snap := Snapshot{Status: "active", OwnerID: "host", Peer: &PeerSource{}, MediaEpoch: 1}
	snap.Self.Watch = true
	attach := func(room, user string) *PeerSocket { p := s.PeerSocket(room, user); p.Update(snap); return p }
	host := attach("a", "host")
	viewer := attach("a", "viewer")
	third := attach("a", "third")
	outside := attach("b", "else")
	attempt := newID()
	host.Route(PeerSignal{Type: "peer.ready", Epoch: 1})
	<-host.Signals()
	for _, p := range []*PeerSocket{viewer, third} {
		p.Route(PeerSignal{Type: "peer.join", Epoch: 1, Attempt: attempt})
		got := <-host.Signals()
		if got.From != p.id || got.User != p.user {
			t.Fatal("sender identity")
		}
	}
	for _, m := range []PeerSignal{
		{Type: "peer.offer", Epoch: 1, To: third.id, SDP: "x", Attempt: attempt},
		{Type: "peer.answer", Epoch: 1, To: outside.id, SDP: "x", Attempt: attempt},
		{Type: "peer.join", Epoch: 2, Attempt: attempt},
		{Type: "peer.ready", Epoch: 1},
	} {
		viewer.Route(m)
	}
	if viewer.serving || len(host.incoming)+len(third.incoming)+len(outside.incoming) != 0 {
		t.Fatal("invalid route")
	}
	viewer.Close()
	if (<-host.Signals()).From != viewer.id {
		t.Fatal("missing close")
	}
	host.Route(PeerSignal{Type: "peer.offer", Epoch: 1, To: viewer.id, SDP: "x", Attempt: attempt})
	if len(viewer.incoming) != 0 {
		t.Fatal("disconnected peer received offer")
	}
}

func TestMySQLPeerSourceLifecycle(t *testing.T) {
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
	owner := newID()
	if _, err = db.ExecContext(ctx, "INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", owner, owner, owner); err != nil {
		t.Fatal(err)
	}
	s := New(db, 3, [32]byte{})
	create := Command{ID: newID(), Settings: Settings{Name: "film", Capacity: 10, JoinPolicy: "invite_only"}, Peer: &PeerSource{Title: "local.mp4", Duration: 60000, Size: 52000, Hash: strings.Repeat("a", 64)}}
	a, err := s.Create(ctx, owner, create)
	if err != nil {
		t.Fatal(err)
	}
	if repeat, e := s.Create(ctx, owner, create); e != nil || a != repeat {
		t.Fatal("duplicate create", repeat, e)
	}
	snap, err := s.Snapshot(ctx, a.RoomID, owner)
	if err != nil || snap.Peer == nil || *snap.Peer != *create.Peer {
		t.Fatal("source", err)
	}
	id := snap.PlaybackResourceID
	if _, e := s.Create(ctx, owner, Command{ID: newID(), Settings: create.Settings, MediaVersionID: id}); !errors.Is(e, ErrWatch) {
		t.Fatal("peer leaked to another room", e)
	}
	if _, e := catalogdb.New(db).RoomPlaybackKey(ctx, catalogdb.RoomPlaybackKeyParams{RoomID: a.RoomID, Viewer: owner, ResourceID: id}); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal("peer received COS key", e)
	}
	play := Command{Type: "playback.play", ID: newID(), MediaVersionID: id, MediaEpoch: 1}
	if _, e := s.Apply(ctx, a.RoomID, owner, play); e == nil {
		t.Fatal("played without provider")
	}
	host := s.PeerSocket(a.RoomID, owner)
	host.Update(snap)
	host.Route(PeerSignal{Type: "peer.ready", Epoch: 1})
	if _, e := s.Apply(ctx, a.RoomID, owner, play); e != nil {
		t.Fatal(e)
	}
	host.Close()
	snap, err = s.Snapshot(ctx, a.RoomID, owner)
	if err != nil || snap.Playback.Playing {
		t.Fatal("provider disconnect did not freeze clock", err)
	}
	change := Command{Type: "room.media.change", ID: newID(), MediaEpoch: 1, Peer: create.Peer}
	ack, err := s.Apply(ctx, a.RoomID, owner, change)
	if err != nil {
		t.Fatal(err)
	}
	if replay, e := s.Apply(ctx, a.RoomID, owner, change); e != nil || replay.Seq != ack.Seq {
		t.Fatal("duplicate change", e)
	}
	snap, err = s.Snapshot(ctx, a.RoomID, owner)
	if err != nil || snap.MediaEpoch != 2 || snap.PlaybackResourceID == id || snap.Playback.Playing {
		t.Fatal("wrong new timeline", err)
	}
}
