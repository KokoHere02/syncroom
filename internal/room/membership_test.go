package room

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

func TestCapabilityDeadline(t *testing.T) {
	rights := grants{"seek": {Seq: 7, Expires: 100}}
	if !canControl("seek", false, true, true, rights, 99) {
		t.Fatal("missing grant")
	}
	if canControl("seek", false, true, true, rights, 100) || canControl("rate", false, true, true, rights, 99) || canControl("seek", false, true, false, rights, 99) || canControl("seek", true, false, true, rights, 99) {
		t.Fatal("invalid capability")
	}
}

func TestMySQLMembershipTransitions(t *testing.T) {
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
	exec("INSERT INTO playback_resources(id,kind,title,description,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'upload','test','','ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,updated_at_ms) VALUES (?,?,?,?,'ready',1)", version, version, asset, version)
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
	before, err := s.Invites(ctx, id, a)
	if err != nil || len(before) != 1 || before[0].Max != 0 {
		t.Fatal("default invite", err)
	}
	hours, uses, zero := int32(48), int32(6), int32(0)
	denied(a, Command{Type: "invite.rules.update", ValidHours: &zero, MaxUses: &uses})
	denied(b, Command{Type: "invite.rules.update", MaxUses: &uses})
	update := Command{ID: newID(), Type: "invite.rules.update", ValidHours: &hours}
	if first, replay := apply(a, update), apply(a, update); first != replay {
		t.Fatal("duplicate rule change")
	}
	apply(a, Command{Type: "invite.rules.update", MaxUses: &uses})
	rules, err := s.Snapshot(ctx, id, a)
	if err != nil || rules.InviteRules == nil || *rules.InviteRules != (InviteRules{hours, uses}) {
		t.Fatal("saved invite rules", err)
	}
	after, err := s.Invites(ctx, id, a)
	if err != nil || len(after) != 1 || after[0] != before[0] {
		t.Fatal("rule change modified issued invite", err)
	}
	invite = apply(a, Command{Type: "invite.replace", InviteID: invite.InviteID})
	after, err = s.Invites(ctx, id, a)
	if err != nil || len(after) == 0 || after[0].Max != uses || after[0].Expires < time.Now().Add(47*time.Hour).UnixMilli() {
		t.Fatal("replacement did not inherit room rules", err)
	}
	apply(a, Command{Type: "invite.rules.update", MaxUses: &zero})
	join := func() {
		t.Helper()
		if _, e := s.Accept(ctx, b, tokenFor(s.inviteKey[:], invite.InviteID), Command{ID: newID()}); e != nil {
			t.Fatal(e)
		}
	}
	join()
	grant := Command{Type: "member.capability.grant", Target: b, TargetVersion: 1, Capability: "seek"}
	until := time.Now().Add(time.Hour).UnixMilli()
	grant.Expires = &until
	denied(a, grant)
	grant.Expires = nil
	ack := apply(a, grant)
	snapshot := func(actor string) Snapshot {
		t.Helper()
		out, e := s.Snapshot(ctx, id, actor)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	peer := snapshot(b)
	if peer.InviteRules != nil || peer.Self.Grants["seek"].Expires != 0 || !peer.Self.Control["seek"] || peer.Self.Control["rate"] {
		t.Fatal("grant scope")
	}
	denied(b, Command{Type: "room.owner.transfer", Target: a, TargetVersion: 1})
	denied(a, grant)
	revoke := grant
	revoke.Type = "member.capability.revoke"
	revoke.ExpectedGrant = ack.Seq
	apply(a, revoke)
	if snapshot(b).Self.Control["seek"] {
		t.Fatal("revoked grant effective")
	}
	pending := apply(a, grant)
	exec("UPDATE member_capabilities SET expires_at_ms=? WHERE room_id=? AND grant_seq=?", time.Now().UnixMilli()-1, id, pending.Seq)
	if snapshot(b).Self.Control["seek"] {
		t.Fatal("stale permission before worker")
	}
	for range 2 {
		if err := s.expireRoom(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	log, e := s.History(ctx, id, a, "")
	if e != nil || len(log.Items) != 4 || log.Items[0].Actor != "" || log.Items[0].Action != "member.capability.expired" {
		t.Fatal(log, e)
	}
	apply(a, grant)
	apply(a, Command{Type: "member.remove", Target: b, TargetVersion: 1, Ban: true})
	if _, err = s.Accept(ctx, b, tokenFor(s.inviteKey[:], invite.InviteID), Command{ID: newID()}); !errors.Is(err, ErrBanned) {
		t.Fatal(err)
	}
	apply(a, Command{Type: "member.unban", Target: b, TargetVersion: 1})
	join()
	peer = snapshot(b)
	if peer.Self.Version != 2 || peer.Self.Control["seek"] {
		t.Fatal("old grants or version")
	}
	denied(b, Command{Type: "member.leave", ConnectionVersion: 1})
	denied(a, grant)
	transfer := Command{ID: newID(), Type: "room.owner.transfer", Target: b, TargetVersion: 2, LeaveAfter: true}
	denied(a, transfer)
	if snapshot(a).OwnerID != a {
		t.Fatal("partial transfer")
	}
	if _, err = s.Apply(ctx, other, b, Command{Type: "room.end", ID: newID()}); err != nil {
		t.Fatal(err)
	}
	result := apply(a, transfer)
	replay, e := s.ExitReceipt(ctx, id, a, transfer.ID)
	if e != nil || result != replay {
		t.Fatal("lost ACK", replay, e)
	}
	peer = snapshot(b)
	if peer.OwnerID != b || len(peer.Members) != 1 {
		t.Fatal("non-atomic exit")
	}
	if _, err = s.History(ctx, id, a, ""); !errors.Is(err, ErrDenied) {
		t.Fatal("former owner log", err)
	}
	// The old owner rejoins. Two devices race to transfer and end the same room.
	if _, err = s.Accept(ctx, a, tokenFor(s.inviteKey[:], invite.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, c := range []Command{{ID: newID(), Type: "room.owner.transfer", Target: a, TargetVersion: 2}, {ID: newID(), Type: "room.end"}} {
		go func() { _, e := s.Apply(ctx, id, b, c); results <- e }()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatal("expected one winner", first, second)
	}
}
