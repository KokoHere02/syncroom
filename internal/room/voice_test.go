package room

import (
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/twitchtv/twirp"
	"syncroom/internal/room/roomdb"
)

func TestVoiceTokenAndWebhook(t *testing.T) {
	s := New(nil, 3, [32]byte{})
	if err := s.ConfigureVoice("ws://localhost:7880", "", "key", "local-test-secret"); err != nil {
		t.Fatal(err)
	}
	token, err := s.voice.token("room-1", "terminal")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := auth.ParseAPIToken(token)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := parsed.Verify("local-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	g := grants.Video
	if g.Room != "room-1" || !g.RoomJoin || !g.GetCanSubscribe() || g.GetCanPublish() || g.GetCanPublishData() || g.RoomAdmin || g.RoomCreate || parsed.Identity() != "terminal" {
		t.Fatal("unexpected listener grants")
	}
	w := httptest.NewRecorder()
	s.VoiceWebhook(w, httptest.NewRequest("POST", "/", strings.NewReader("{}")))
	if w.Code != 401 {
		t.Fatal("accepted unsigned webhook")
	}
}

type voiceTestMedia struct {
	livekit.RoomService
	participants map[string]*livekit.ParticipantInfo
	failing      bool
	retired      string
}

func (v *voiceTestMedia) ListParticipants(_ context.Context, _ *livekit.ListParticipantsRequest) (*livekit.ListParticipantsResponse, error) {
	out := &livekit.ListParticipantsResponse{}
	for _, p := range v.participants {
		out.Participants = append(out.Participants, p)
	}
	return out, nil
}
func (v *voiceTestMedia) UpdateParticipant(_ context.Context, r *livekit.UpdateParticipantRequest) (*livekit.ParticipantInfo, error) {
	p := v.participants[r.Identity]
	p.Permission = r.Permission
	return p, nil
}
func (v *voiceTestMedia) DeleteRoom(_ context.Context, r *livekit.DeleteRoomRequest) (*livekit.DeleteRoomResponse, error) {
	if v.failing {
		return nil, twirp.NewError(twirp.Unavailable, "offline")
	}
	v.retired = r.Room
	clear(v.participants)
	return &livekit.DeleteRoomResponse{}, nil
}

func TestMySQLVoiceRevocationAndTakeover(t *testing.T) {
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
	device := func(user string) string {
		t.Helper()
		d := strings.ReplaceAll(newID(), "-", "")
		hash := newID()
		exec("INSERT INTO sessions(token,data,expiry) VALUES(?,X'00',DATE_ADD(UTC_TIMESTAMP(),INTERVAL 1 DAY))", hash)
		exec("INSERT INTO account_sessions(id,user_id,device_name,token_hash,created_at_ms,last_seen_ms,auth_version) VALUES(?,?,'test',?,1,1,1)", d, user, hash)
		return d
	}
	host, peer := newID(), newID()
	for _, u := range []string{host, peer} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$fixture',1,1)", u, u, u)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'voice','','published',1)", asset, host)
	exec("INSERT INTO media_versions(id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES(?,?,?,'ready',1000,1)", version, asset, version)
	s := New(db, 3, [32]byte{})
	if err = s.ConfigureVoice("ws://localhost:7880", "", "key", "test"); err != nil {
		t.Fatal(err)
	}
	media := &voiceTestMedia{participants: map[string]*livekit.ParticipantInfo{}}
	s.voice.api = media
	created, err := s.Create(ctx, host, Command{ID: newID(), MediaVersionID: version, Settings: Settings{Name: "voice", Capacity: 3, JoinPolicy: "invite_only"}})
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
	inv := apply(host, Command{Type: "invite.create"})
	if _, err = s.Accept(ctx, peer, tokenFor(s.inviteKey[:], inv.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE media_assets SET publication_status='private' WHERE id=?", asset)
	d1, d2 := device(peer), device(peer)
	hand := Command{ID: newID(), Type: "capability.request.create", Capability: publishAudio}
	if _, err = s.Apply(ctx, id, peer, hand); err == nil {
		t.Fatal("raised hand before joining")
	}
	op := Command{ID: newID()}
	join := func(d string, c Command) VoiceJoin {
		t.Helper()
		v, e := s.JoinVoice(ctx, id, peer, d, c)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	first := join(d1, op)
	if retry := join(d1, op); retry.Session != first.Session {
		t.Fatal("duplicate join")
	}
	initial, err := s.Snapshot(ctx, id, peer)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Voice == nil || !initial.Voice.Enabled || !initial.Voice.CanJoin || initial.Voice.CanPublish || initial.Voice.PermissionSynced {
		t.Fatalf("unexpected initial voice snapshot: %+v", initial.Voice)
	}
	media.participants[first.Session] = &livekit.ParticipantInfo{Identity: first.Session, State: livekit.ParticipantInfo_ACTIVE}
	sync := func() {
		t.Helper()
		if err := s.syncVoice(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	apply(peer, hand)
	grant := apply(host, Command{Type: "capability.request.decide", RequestID: hand.ID, Decision: "approve"})
	sync()
	p := media.participants[first.Session].Permission
	if !p.CanPublish || p.CanPublishData || len(p.CanPublishSources) != 1 || p.CanPublishSources[0] != livekit.TrackSource_MICROPHONE {
		t.Fatal("microphone-only grant not applied")
	}
	if current, e := s.Snapshot(ctx, id, peer); e != nil || !current.Voice.CanPublish || !current.Voice.PermissionSynced {
		t.Fatalf("granted voice snapshot: %+v %v", current.Voice, e)
	}
	apply(host, Command{Type: "member.capability.revoke", Target: peer, TargetVersion: 1, Capability: publishAudio, ExpectedGrant: grant.Seq})
	media.failing = true
	if err = s.syncVoice(ctx, id); err == nil {
		t.Fatal("lost retirement retry")
	}
	snap := func() *voiceSnapshot {
		t.Helper()
		v, e := s.Snapshot(ctx, id, peer)
		if e != nil {
			t.Fatal(e)
		}
		return v.Voice
	}
	if v := snap(); v.Epoch != first.Epoch+1 || !v.Closing || v.CanPublish || v.Members[peer].Allowed {
		t.Fatal("revoke status")
	}
	restarted := New(db, 3, [32]byte{})
	restarted.voice = s.voice
	s = restarted
	media.failing = false
	sync()
	if snap().Closing || media.retired != voiceName(id, first.Epoch) {
		t.Fatal("wrong room retired")
	}
	if _, err = s.JoinVoice(ctx, id, peer, d2, Command{ID: newID()}); err == nil {
		t.Fatal("implicit takeover")
	}
	takeover := Command{ID: newID(), ReplaceSession: first.Session}
	next := join(d2, takeover)
	if !next.Pending || next.Token != "" {
		t.Fatal("issued credentials before old terminal closed")
	}
	if next.Epoch <= first.Epoch || next.Session == first.Session {
		t.Fatal("old credential scope survived takeover")
	}
	if _, err = s.JoinVoice(ctx, id, peer, d1, op); !errors.Is(err, voiceChanged) {
		t.Fatal("replayed old join")
	}
	if err = s.LeaveVoice(ctx, id, peer, d1, first.Session); err != nil {
		t.Fatal(err)
	}
	if snap().Session != next.Session {
		t.Fatal("old leave closed new session")
	}
	sync()
	if ready := join(d2, takeover); ready.Token == "" || ready.Session != next.Session || ready.Pending {
		t.Fatal("takeover failed to resume")
	}
	media.participants[next.Session] = &livekit.ParticipantInfo{Identity: next.Session, State: livekit.ParticipantInfo_ACTIVE}
	sync()
	apply(peer, Command{Type: "capability.request.create", Capability: "seek"})
	// The request throttle applies to the former approved hand.
	exec("UPDATE capability_requests SET created_at_ms=0 WHERE id=?", hand.ID)
	apply(peer, Command{Type: "capability.request.create", Capability: publishAudio})
	exec("DELETE FROM account_sessions WHERE id=?", d2)
	sync()
	if v := snap(); v.Session != "" || v.Epoch <= next.Epoch {
		t.Fatal("revoked device retained voice")
	}
	pending, err := s.q.RoomRequests(ctx, roomdb.RoomRequestsParams{RoomID: id, Viewer: peer})
	if err != nil || len(pending) != 1 || pending[0].Capability != "seek" {
		t.Fatal("unrelated request affected", err)
	}
}
