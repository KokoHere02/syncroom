package room

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

func TestPresenceCountsConnectionsPerRoom(t *testing.T) {
	s := New(nil, 3, [32]byte{})
	_, first := s.Subscribe("r", "alice")
	_, second := s.Subscribe("r", "alice")
	first()
	if s.live.status("r", "alice") != "online" || s.live.status("other", "alice") != "offline" {
		t.Fatal("connection counts leaked or lost")
	}
	second()
	if s.live.status("r", "alice") != "reconnecting" {
		t.Fatal("missing disconnect grace")
	}
	_, leave := s.Subscribe("r", "alice")
	defer leave()
	if s.live.status("r", "alice") != "online" {
		t.Fatal("failed to reconnect")
	}
}

func TestMySQLRoomCommands(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a disposable schema initialized with sql/init.sql")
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
	owner, peer, other := newID(), newID(), newID()
	for _, id := range []string{owner, peer, other} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", id, id, id)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'共学','', 'private',1)", asset, owner)
	exec("INSERT INTO playback_resources(id,kind,title,description,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','共学','','ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,updated_at_ms) VALUES (?,?,?,?,'ready',1)", version, version, asset, version)
	svc := New(db, 3, [32]byte{})
	create := Command{ID: newID(), Type: "room.create", MediaVersionID: version, Settings: Settings{Name: "共学", Capacity: 2, JoinPolicy: "invite_only"}}
	first, err := svc.Create(ctx, owner, create)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := svc.Create(ctx, owner, create); e != nil || got != first {
		t.Fatal("create replay", got, e)
	}
	create.Name = "不同房间"
	if _, e := svc.Create(ctx, owner, create); !errors.Is(e, ErrReused) {
		t.Fatal("key reuse", e)
	}
	create.ID = newID()
	second, err := svc.Create(ctx, owner, create)
	if err != nil {
		t.Fatal(err)
	}
	attempts := make(chan error, 2)
	for range 2 {
		c := create
		c.ID = newID()
		go func() { _, err := svc.Create(ctx, owner, c); attempts <- err }()
	}
	success := 0
	for range 2 {
		e := <-attempts
		if e == nil {
			success++
			continue
		}
		var f *Fault
		if !errors.As(e, &f) || f.Code != "ROOM_OWNER_LIMIT_REACHED" {
			t.Fatal(e)
		}
	}
	if success != 1 {
		t.Fatal("owner quota race", success)
	}
	// A cancelled or expired invitation never creates a member or consumes a use.
	createInvite := func() (Ack, Invite) {
		t.Helper()
		a, e := svc.Apply(ctx, second.RoomID, owner, Command{Type: "invite.create", ID: newID()})
		if e != nil {
			t.Fatal(e)
		}
		invites, e := svc.Invites(ctx, second.RoomID, owner)
		if e != nil {
			t.Fatal(e)
		}
		for _, i := range invites {
			if i.ID == a.InviteID {
				return a, i
			}
		}
		t.Fatal("invite not found")
		return Ack{}, Invite{}
	}
	// Two devices making independent first-copy requests must see one generation.
	issued := make(chan Ack, 2)
	failures := make(chan error, 2)
	for range 2 {
		go func() {
			a, e := svc.Apply(ctx, second.RoomID, owner, Command{ID: newID(), Type: "invite.create"})
			issued <- a
			failures <- e
		}()
	}
	one, two := <-issued, <-issued
	if e := <-failures; e != nil {
		t.Fatal(e)
	}
	if e := <-failures; e != nil {
		t.Fatal(e)
	}
	if one.InviteID != two.InviteID || one.Seq != two.Seq {
		t.Fatal("parallel copy produced different generations")
	}
	revoked, oldLink := createInvite()
	_, same := createInvite()
	if oldLink != same {
		t.Fatal("copy changed deadline, uses or token")
	}
	legacyID := newID()
	if e := svc.createInvite(ctx, svc.q, second.RoomID, owner, legacyID, Command{}, time.Now().Add(-time.Minute).UnixMilli()); e != nil {
		t.Fatal(e)
	}
	if _, e := svc.Accept(ctx, peer, tokenFor(svc.inviteKey[:], legacyID), Command{ID: newID()}); !errors.Is(e, ErrInvite) {
		t.Fatal("old parallel link accepted", e)
	}
	next := Command{ID: newID(), Type: "invite.replace", InviteID: revoked.InviteID}
	rotated, e := svc.Apply(ctx, second.RoomID, owner, next)
	if e != nil {
		t.Fatal(e)
	}
	if again, e := svc.Apply(ctx, second.RoomID, owner, next); e != nil || again != rotated {
		t.Fatal("replace replay", e)
	}
	next.ID = newID()
	if _, e := svc.Apply(ctx, second.RoomID, owner, next); e == nil {
		t.Fatal("stale replacement succeeded")
	}
	if _, e := svc.Preview(ctx, oldLink.Token, peer); !errors.Is(e, ErrInvite) {
		t.Fatal("old preview", e)
	}
	if _, e := svc.Accept(ctx, peer, oldLink.Token, Command{ID: newID()}); !errors.Is(e, ErrInvite) {
		t.Fatal("old acceptance", e)
	}
	revoked, oldLink = createInvite()
	if revoked.InviteID != rotated.InviteID {
		t.Fatal("rotation not retained")
	}
	settings := Command{ID: newID(), Type: "room.settings.update", Settings: create.Settings, ExpectedVersion: 1}
	settings.JoinPolicy = "paused"
	if _, e := svc.Apply(ctx, second.RoomID, owner, settings); e != nil {
		t.Fatal(e)
	}
	if _, e := svc.Accept(ctx, peer, oldLink.Token, Command{ID: newID()}); !errors.Is(e, ErrPaused) {
		t.Fatal("paused admission", e)
	}
	settings.ID = newID()
	settings.ExpectedVersion = 2
	settings.JoinPolicy = "invite_only"
	if _, e := svc.Apply(ctx, second.RoomID, owner, settings); e != nil {
		t.Fatal(e)
	}
	if _, e := svc.Preview(ctx, oldLink.Token, peer); e != nil {
		t.Fatal("resume lost invite", e)
	}
	if _, e := svc.Apply(ctx, second.RoomID, owner, Command{ID: newID(), Type: "invite.revoke", InviteID: revoked.InviteID}); e != nil {
		t.Fatal(e)
	}
	if _, e := svc.Accept(ctx, peer, oldLink.Token, Command{ID: newID()}); !errors.Is(e, ErrInvite) {
		t.Fatal("revoked invite", e)
	}
	expired, oldLink := createInvite()
	exec("UPDATE room_invites SET expires_at_ms=created_at_ms+1 WHERE invite_id=?", expired.InviteID)
	time.Sleep(5 * time.Millisecond)
	if _, e := svc.Accept(ctx, peer, oldLink.Token, Command{ID: newID()}); e == nil {
		t.Fatal("expired invitation accepted")
	} else {
		var f *Fault
		if !errors.As(e, &f) || f.Code != "INVITE_EXPIRED" {
			t.Fatal(e)
		}
	}
	max := int32(1)
	generate := Command{Type: "invite.create", ID: newID(), MaxUses: &max}
	ack, err := svc.Apply(ctx, first.RoomID, owner, generate)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := svc.Apply(ctx, first.RoomID, owner, generate); e != nil || got != ack {
		t.Fatal("invite replay", got, e)
	}
	links, err := svc.Invites(ctx, first.RoomID, owner)
	if err != nil || len(links) != 1 {
		t.Fatal(links, err)
	}
	token := links[0].Token
	if _, e := svc.Accept(ctx, peer, token, Command{ID: newID()}); !errors.Is(e, ErrWatch) {
		t.Fatal("private admission", e)
	}
	exec("INSERT INTO media_room_grants(asset_id,room_id,granted_by_user_id,granted_at_ms) VALUES (?,?,?,1)", asset, first.RoomID, owner)
	type outcome struct {
		actor string
		c     Command
		a     Ack
		e     error
	}
	out := make(chan outcome, 2)
	for _, actor := range []string{peer, other} {
		go func() {
			c := Command{ID: newID()}
			a, e := svc.Accept(ctx, actor, token, c)
			out <- outcome{actor, c, a, e}
		}()
	}
	success = 0
	var winner outcome
	for range 2 {
		x := <-out
		if x.e == nil {
			success++
			winner = x
		} else {
			var f *Fault
			if !errors.As(x.e, &f) || f.Code != "INVITE_EXHAUSTED" {
				t.Fatal(x.e)
			}
		}
	}
	if success != 1 {
		t.Fatal("invite race", success)
	}
	if a, e := New(db, 3, [32]byte{}).Accept(ctx, winner.actor, token, winner.c); e != nil || a != winner.a {
		t.Fatal("join replay after restart", a, e)
	}
	if _, e := svc.Snapshot(ctx, second.RoomID, winner.actor); !errors.Is(e, ErrDenied) {
		t.Fatal("room isolation", e)
	}
	snap, e := svc.Snapshot(ctx, first.RoomID, owner)
	if e != nil || len(snap.Members) != 2 || snap.Seq != 3 {
		t.Fatal(snap, e)
	}
	edit := Command{ID: newID(), Type: "room.settings.update", Settings: snap.Settings, ExpectedVersion: 1}
	edit.Name = "changed"
	if _, e := svc.Apply(ctx, first.RoomID, winner.actor, edit); !errors.Is(e, ErrDenied) {
		t.Fatal("ordinary member wrote settings", e)
	}
	if _, e := svc.Apply(ctx, first.RoomID, owner, edit); e != nil {
		t.Fatal(e)
	}
	edit.ID = newID()
	if _, e := svc.Apply(ctx, first.RoomID, owner, edit); e == nil {
		t.Fatal("stale settings accepted")
	}
	end := Command{Type: "room.end", ID: newID()}
	a, e := svc.Apply(ctx, first.RoomID, owner, end)
	if e != nil {
		t.Fatal(e)
	}
	if b, e := svc.Apply(ctx, first.RoomID, owner, end); e != nil || a != b {
		t.Fatal("archive replay", b, e)
	}
	if _, e := svc.Apply(ctx, first.RoomID, owner, edit); !errors.Is(e, ErrClosed) {
		t.Fatal("archived room accepted write", e)
	}
	create.ID = newID()
	if _, e := svc.Create(ctx, owner, create); e != nil {
		t.Fatal("quota not released", e)
	}
	events, e := svc.Events(ctx, first.RoomID, 1, a.Seq)
	if e != nil || len(events) != 4 {
		t.Fatal("ordered recovery", events, e)
	}
}
