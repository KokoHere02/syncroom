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
	participants  map[string]*livekit.ParticipantInfo
	failing       bool
	createFailing bool
	missing       bool
	retired       string
	created       int
	rooms         map[string]bool
}

func (v *voiceTestMedia) CreateRoom(_ context.Context, r *livekit.CreateRoomRequest) (*livekit.Room, error) {
	if v.createFailing {
		return nil, twirp.NewError(twirp.Unavailable, "offline")
	}
	if v.missing {
		delete(v.rooms, r.Name)
		v.missing = false
	}
	if v.rooms == nil {
		v.rooms = map[string]bool{}
	}
	if v.rooms[r.Name] {
		return &livekit.Room{Name: r.Name}, nil
	}
	v.rooms[r.Name] = true
	v.created++
	v.missing = false
	return &livekit.Room{Name: r.Name}, nil
}
func (v *voiceTestMedia) ListParticipants(_ context.Context, r *livekit.ListParticipantsRequest) (*livekit.ListParticipantsResponse, error) {
	if v.missing || v.rooms != nil && !v.rooms[r.Room] {
		return nil, twirp.NewError(twirp.NotFound, "missing")
	}
	out := &livekit.ListParticipantsResponse{}
	for _, p := range v.participants {
		out.Participants = append(out.Participants, p)
	}
	return out, nil
}
func (v *voiceTestMedia) UpdateParticipant(_ context.Context, r *livekit.UpdateParticipantRequest) (*livekit.ParticipantInfo, error) {
	p := v.participants[r.Identity]
	p.Permission = r.Permission
	allowed := make(map[livekit.TrackSource]bool, len(r.Permission.GetCanPublishSources()))
	for _, source := range r.Permission.GetCanPublishSources() {
		allowed[source] = true
	}
	kept := p.Tracks[:0]
	for _, track := range p.Tracks {
		if allowed[track.Source] {
			kept = append(kept, track)
		}
	}
	p.Tracks = kept
	return p, nil
}
func (v *voiceTestMedia) DeleteRoom(_ context.Context, r *livekit.DeleteRoomRequest) (*livekit.DeleteRoomResponse, error) {
	if v.failing {
		return nil, twirp.NewError(twirp.Unavailable, "offline")
	}
	v.retired = r.Room
	delete(v.rooms, r.Room)
	clear(v.participants)
	return &livekit.DeleteRoomResponse{}, nil
}
func (v *voiceTestMedia) RemoveParticipant(_ context.Context, r *livekit.RoomParticipantIdentity) (*livekit.RemoveParticipantResponse, error) {
	delete(v.participants, r.Identity)
	return &livekit.RemoveParticipantResponse{}, nil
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
	host, peer, other := newID(), newID(), newID()
	for _, u := range []string{host, peer, other} {
		exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES(?,?,?,'$argon2id$fixture',1,1)", u, u, u)
	}
	asset, version := newID(), newID()
	exec("INSERT INTO media_assets(id,owner_id,title,description,publication_status,created_at_ms) VALUES (?,?,'voice','','published',1)", asset, host)
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES(?,'upload','voice','',1000,'ready','unlisted','own',1,1)", version)
	exec("INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,duration_ms,updated_at_ms) VALUES(?,?,?,?,'ready',1000,1)", version, version, asset, version)
	s := New(db, 3, [32]byte{})
	if err = s.ConfigureVoice("ws://localhost:7880", "", "key", "test"); err != nil {
		t.Fatal(err)
	}
	media := &voiceTestMedia{participants: map[string]*livekit.ParticipantInfo{}, rooms: map[string]bool{}}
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
	latestScreenEvent := func(wantShareID, wantState, wantReason string) {
		t.Helper()
		var shareID, state, reason string
		if err = db.QueryRowContext(ctx, `
			SELECT JSON_UNQUOTE(JSON_EXTRACT(payload,'$.share_id')),
			       JSON_UNQUOTE(JSON_EXTRACT(payload,'$.state')),
			       JSON_UNQUOTE(JSON_EXTRACT(payload,'$.end_reason'))
			FROM room_events
			WHERE room_id=? AND event_type='screen_share.changed'
			ORDER BY seq DESC LIMIT 1`, id).Scan(&shareID, &state, &reason); err != nil {
			t.Fatal(err)
		}
		if shareID != wantShareID || state != wantState || reason != wantReason {
			t.Fatalf("screen event: %s %s %s want %s %s %s", shareID, state, reason, wantShareID, wantState, wantReason)
		}
	}
	inv := apply(host, Command{Type: "invite.create"})
	if _, err = s.Accept(ctx, peer, tokenFor(s.inviteKey[:], inv.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE media_assets SET publication_status='private' WHERE id=?", asset)
	d1, d2 := device(peer), device(peer)
	hand := Command{ID: newID(), Type: "capability.request.create", Capability: publishAudio}
	for _, capability := range []string{publishAudio, publishVideo, publishScreen} {
		request := Command{ID: newID(), Type: "capability.request.create", Capability: capability}
		if _, err = s.Apply(ctx, id, peer, request); !errors.Is(err, voiceJoinRequired) {
			t.Fatalf("media request without voice: %v", err)
		}
	}
	if _, err = s.Apply(ctx, id, host, Command{
		ID: newID(), Type: "member.capability.grant", Target: peer, TargetVersion: 1, Capability: publishVideo,
	}); !errors.Is(err, voiceJoinRequired) {
		t.Fatalf("media grant without voice: %v", err)
	}
	op := Command{ID: newID()}
	joinAs := func(user, d string, c Command) VoiceJoin {
		t.Helper()
		v, e := s.JoinVoice(ctx, id, user, d, c)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	join := func(d string, c Command) VoiceJoin {
		return joinAs(peer, d, c)
	}
	first := join(d1, op)
	if !first.Pending || first.Token != "" {
		t.Fatal("issued credentials before the RTC room was prepared")
	}
	if retry := join(d1, op); retry.Session != first.Session || !retry.Pending {
		t.Fatal("duplicate join before preparation")
	}
	initial, err := s.Snapshot(ctx, id, peer)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Voice == nil || !initial.Voice.Enabled || !initial.Voice.CanJoin || initial.Voice.CanPublish || initial.Voice.PermissionSynced {
		t.Fatalf("unexpected initial voice snapshot: %+v", initial.Voice)
	}
	sync := func() {
		t.Helper()
		if err := s.syncVoice(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	newVoice := func(user, d string) VoiceJoin {
		t.Helper()
		operation := Command{ID: newID()}
		joinAs(user, d, operation)
		sync()
		ready := joinAs(user, d, operation)
		if ready.Pending || ready.Token == "" {
			t.Fatalf("voice did not become ready: %+v", ready)
		}
		media.participants[ready.Session] = &livekit.ParticipantInfo{
			Identity: ready.Session, State: livekit.ParticipantInfo_ACTIVE,
		}
		sync()
		return ready
	}
	replaceVoice := func(user, d, previous string) VoiceJoin {
		t.Helper()
		operation := Command{ID: newID(), ReplaceSession: previous}
		joinAs(user, d, operation)
		sync()
		ready := joinAs(user, d, operation)
		if ready.Pending || ready.Token == "" {
			t.Fatalf("replacement voice did not become ready: %+v", ready)
		}
		media.participants[ready.Session] = &livekit.ParticipantInfo{
			Identity: ready.Session, State: livekit.ParticipantInfo_ACTIVE,
		}
		sync()
		return ready
	}
	sync()
	if media.created != 1 || !media.rooms[voiceName(id, first.Epoch)] {
		t.Fatal("current RTC room was not created explicitly")
	}
	ready := join(d1, op)
	if ready.Pending || ready.Token == "" || ready.Session != first.Session {
		t.Fatal("join after room preparation")
	}
	media.participants[first.Session] = &livekit.ParticipantInfo{Identity: first.Session, State: livekit.ParticipantInfo_ACTIVE}
	sync()
	media.missing = true
	sync()
	if !media.rooms[voiceName(id, first.Epoch)] || media.created != 2 {
		t.Fatal("missing current RTC room was not rebuilt")
	}
	media.missing = true
	media.createFailing = true
	if err = s.syncVoice(ctx, id); err == nil {
		t.Fatal("room creation failure was hidden")
	}
	media.createFailing = false
	sync()
	if !media.rooms[voiceName(id, first.Epoch)] || media.created != 3 {
		t.Fatal("room creation failure did not recover")
	}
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
	snapshotNow := func() *voiceSnapshot {
		t.Helper()
		current, e := s.Snapshot(ctx, id, peer)
		if e != nil {
			t.Fatal(e)
		}
		return current.Voice
	}
	videoGrant := apply(host, Command{
		Type: "member.capability.grant", Target: peer, TargetVersion: 1, Capability: publishVideo,
	})
	shareGrant := apply(host, Command{
		Type: "member.capability.grant", Target: peer, TargetVersion: 1, Capability: publishScreen,
	})
	sync()
	p = media.participants[first.Session].Permission
	if len(p.CanPublishSources) != 2 || p.CanPublishSources[0] != livekit.TrackSource_MICROPHONE ||
		p.CanPublishSources[1] != livekit.TrackSource_CAMERA {
		t.Fatalf("camera grant source set: %v", p.CanPublishSources)
	}
	type startResult struct {
		ack Ack
		err error
	}
	startResults := make(chan startResult, 2)
	for range 2 {
		go func() {
			ack, err := s.Apply(ctx, id, peer, Command{ID: newID(), Type: "screen_share.start"})
			startResults <- startResult{ack, err}
		}()
	}
	var started Ack
	var busy int
	for range 2 {
		result := <-startResults
		switch {
		case result.err == nil:
			if started.ShareID != "" {
				t.Fatalf("two concurrent shares succeeded: %+v %+v", started, result.ack)
			}
			started = result.ack
		case errors.Is(result.err, errScreenShareBusy):
			busy++
		default:
			t.Fatalf("concurrent share start: %v", result.err)
		}
	}
	if started.ShareID == "" || busy != 1 {
		t.Fatalf("concurrent share arbitration: %+v busy=%d", started, busy)
	}
	if started.ShareID == "" || started.ShareRevision != 1 {
		t.Fatalf("unexpected screen share start ack: %+v", started)
	}
	sync()
	p = media.participants[first.Session].Permission
	if len(p.CanPublishSources) != 3 || p.CanPublishSources[2] != livekit.TrackSource_SCREEN_SHARE {
		t.Fatalf("screen lease source set: %v", p.CanPublishSources)
	}
	media.participants[first.Session].Tracks = []*livekit.TrackInfo{
		{Sid: "TR_camera", Name: "camera", Source: livekit.TrackSource_CAMERA},
		{Sid: "TR_screen", Name: started.ShareID, Source: livekit.TrackSource_SCREEN_SHARE},
	}
	sync()
	liveShare := snapshotNow()
	if liveShare.ScreenShare == nil || liveShare.ScreenShare.State != "live" ||
		liveShare.ScreenShare.ShareID != started.ShareID || liveShare.ScreenShare.TrackSID != "TR_screen" ||
		!liveShare.Members[peer].CameraOn || liveShare.Members[peer].CameraTrackSID != "TR_camera" ||
		!liveShare.Members[peer].ScreenSharing || liveShare.Members[peer].SessionID != first.Session {
		t.Fatalf("screen share observation did not converge: %+v", liveShare)
	}
	epochBeforeMedia := liveShare.Epoch
	apply(host, Command{
		Type: "member.capability.revoke", Target: peer, TargetVersion: 1,
		Capability: publishVideo, ExpectedGrant: videoGrant.Seq,
	})
	sync()
	p = media.participants[first.Session].Permission
	if len(p.CanPublishSources) != 2 || p.CanPublishSources[0] != livekit.TrackSource_MICROPHONE ||
		p.CanPublishSources[1] != livekit.TrackSource_SCREEN_SHARE {
		t.Fatalf("camera revoke source set: %v", p.CanPublishSources)
	}
	afterVideoRevoke := snapshotNow()
	if afterVideoRevoke.Epoch != epochBeforeMedia || afterVideoRevoke.MediaRevision <= liveShare.MediaRevision ||
		afterVideoRevoke.CanPublishVideo || afterVideoRevoke.ScreenShare == nil ||
		afterVideoRevoke.ScreenShare.State != "live" {
		t.Fatalf("camera revoke affected screen or epoch: %+v", afterVideoRevoke)
	}
	apply(host, Command{
		Type: "member.capability.grant", Target: peer, TargetVersion: 1, Capability: publishVideo,
	})
	sync()
	hostStopped := apply(host, Command{
		Type: "screen_share.stop", ShareID: started.ShareID, ExpectedShare: afterVideoRevoke.ScreenShare.Revision,
	})
	duplicateStop := apply(host, Command{
		Type: "screen_share.stop", ShareID: started.ShareID, ExpectedShare: afterVideoRevoke.ScreenShare.Revision,
	})
	if duplicateStop.ShareID != started.ShareID || duplicateStop.ShareRevision != hostStopped.ShareRevision {
		t.Fatalf("duplicate stop was not idempotent: %+v %+v", hostStopped, duplicateStop)
	}
	sync()
	afterHostStop := snapshotNow()
	if afterHostStop.ScreenShare != nil || !afterHostStop.CanPublishScreen ||
		afterHostStop.Epoch != epochBeforeMedia || hostStopped.ShareID != started.ShareID {
		t.Fatalf("host stop did not preserve capability: %+v %+v", afterHostStop, hostStopped)
	}
	apply(peer, Command{
		Type: "screen_share.stop", ShareID: hostStopped.ShareID, ExpectedShare: hostStopped.ShareRevision,
	})
	nextShare := apply(peer, Command{Type: "screen_share.start"})
	if nextShare.ShareID == started.ShareID || nextShare.ShareRevision <= hostStopped.ShareRevision {
		t.Fatalf("new screen share did not advance identity: %+v previous=%+v", nextShare, hostStopped)
	}
	if _, err = s.Apply(ctx, id, peer, Command{
		ID: newID(), Type: "screen_share.stop", ShareID: started.ShareID, ExpectedShare: hostStopped.ShareRevision,
	}); err == nil {
		t.Fatal("late stop ended a newer screen share")
	}
	sync()
	beforeScreenRevoke := snapshotNow()
	if beforeScreenRevoke.ScreenShare == nil || beforeScreenRevoke.ScreenShare.ShareID != nextShare.ShareID {
		t.Fatalf("second screen share did not start: %+v", beforeScreenRevoke)
	}
	apply(host, Command{
		Type: "member.capability.revoke", Target: peer, TargetVersion: 1,
		Capability: publishScreen, ExpectedGrant: shareGrant.Seq,
	})
	sync()
	afterScreenRevoke := snapshotNow()
	if afterScreenRevoke.Epoch != epochBeforeMedia || afterScreenRevoke.CanPublishScreen ||
		afterScreenRevoke.ScreenShare != nil {
		t.Fatalf("screen revoke did not converge without an epoch change: %+v", afterScreenRevoke)
	}
	p = media.participants[first.Session].Permission
	if len(p.CanPublishSources) != 2 || p.CanPublishSources[0] != livekit.TrackSource_MICROPHONE ||
		p.CanPublishSources[1] != livekit.TrackSource_CAMERA {
		t.Fatalf("screen revoke damaged audio or camera: %v", p.CanPublishSources)
	}
	previousShare, err := s.q.ScreenShare(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	hostDevice := device(host)
	hostVoice := newVoice(host, hostDevice)
	ownerShare := apply(host, Command{Type: "screen_share.start", ExpectedShare: previousShare.Revision})
	if ownerShare.ShareID == "" {
		t.Fatal("owner screen share did not start")
	}
	if err = s.LeaveVoice(ctx, id, host, hostDevice, hostVoice.Session); err != nil {
		t.Fatal(err)
	}
	leftShare, err := s.q.ScreenShare(ctx, id)
	if err != nil || leftShare.ShareID != ownerShare.ShareID || leftShare.State != "ended" || leftShare.EndReason != "left" {
		t.Fatalf("voice leave did not end screen share: %+v %v", leftShare, err)
	}
	var eventState, eventReason string
	if err = db.QueryRowContext(ctx, `
		SELECT JSON_UNQUOTE(JSON_EXTRACT(payload,'$.state')),
		       JSON_UNQUOTE(JSON_EXTRACT(payload,'$.end_reason'))
		FROM room_events
		WHERE room_id=? AND event_type='screen_share.changed'
		ORDER BY seq DESC LIMIT 1`, id).Scan(&eventState, &eventReason); err != nil {
		t.Fatal(err)
	}
	if eventState != "ended" || eventReason != "left" {
		t.Fatalf("voice leave screen event: %s %s", eventState, eventReason)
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
	apply(host, Command{
		Type: "member.capability.grant", Target: peer, TargetVersion: 1, Capability: publishScreen,
	})
	rejoinedShare := apply(peer, Command{Type: "screen_share.start"})
	sync()
	if beforeDeviceLoss := snapshotNow(); beforeDeviceLoss.ScreenShare == nil ||
		beforeDeviceLoss.ScreenShare.ShareID != rejoinedShare.ShareID {
		t.Fatalf("screen share did not start after takeover: %+v", beforeDeviceLoss)
	}
	exec("DELETE FROM account_sessions WHERE id=?", d2)
	sync()
	if v := snap(); v.Session != "" || v.Epoch <= next.Epoch {
		t.Fatal("revoked device retained voice")
	}
	lostShare, lostErr := s.q.ScreenShare(ctx, id)
	if lostErr != nil || lostShare.State != "ended" || lostShare.EndReason != "revoked" {
		t.Fatalf("lost voice session retained screen lease: %+v %v", lostShare, lostErr)
	}
	latestScreenEvent(lostShare.ShareID, "ended", "revoked")
	pending, err := s.q.RoomRequests(ctx, roomdb.RoomRequestsParams{RoomID: id, Viewer: peer})
	if err != nil || len(pending) != 1 || pending[0].Capability != "seek" {
		t.Fatal("unrelated request affected", err)
	}

	peerDevice := device(peer)
	newVoice(peer, peerDevice)
	peerRemovedShare := apply(peer, Command{
		Type: "screen_share.start", ExpectedShare: lostShare.Revision,
	})
	apply(host, Command{Type: "member.remove", Target: peer, TargetVersion: 1})
	removedShare, err := s.q.ScreenShare(ctx, id)
	if err != nil || removedShare.ShareID != peerRemovedShare.ShareID || removedShare.State != "ended" ||
		removedShare.EndReason != "removed" {
		t.Fatalf("member removal did not end screen share: %+v %v", removedShare, err)
	}

	otherInvite := apply(host, Command{Type: "invite.create"})
	exec("UPDATE media_assets SET publication_status='published' WHERE id=?", asset)
	if _, err = s.Accept(ctx, other, tokenFor(s.inviteKey[:], otherInvite.InviteID), Command{ID: newID()}); err != nil {
		t.Fatal(err)
	}
	otherDevice := device(other)
	otherVoice := newVoice(other, otherDevice)
	apply(host, Command{Type: "member.capability.grant", Target: other, TargetVersion: 1, Capability: publishScreen})
	otherShare := apply(other, Command{
		Type: "screen_share.start", ExpectedShare: removedShare.Revision,
	})
	apply(host, Command{Type: "room.owner.transfer", Target: other, TargetVersion: 1})
	transferredShare, err := s.q.ScreenShare(ctx, id)
	if err != nil || transferredShare.ShareID != otherShare.ShareID || transferredShare.State != "ended" ||
		transferredShare.EndReason != "owner_changed" {
		t.Fatalf("owner transfer did not end screen share: %+v %v", transferredShare, err)
	}

	hostDevice2 := device(host)
	newVoice(host, hostDevice2)
	apply(other, Command{Type: "member.capability.grant", Target: host, TargetVersion: 1, Capability: publishScreen})
	hostShare := apply(host, Command{
		Type: "screen_share.start", ExpectedShare: transferredShare.Revision,
	})
	apply(host, Command{Type: "member.leave"})
	hostLeftShare, err := s.q.ScreenShare(ctx, id)
	if err != nil || hostLeftShare.ShareID != hostShare.ShareID || hostLeftShare.State != "ended" ||
		hostLeftShare.EndReason != "left" {
		t.Fatalf("member leave did not end screen share: %+v %v", hostLeftShare, err)
	}

	otherVoice = replaceVoice(other, otherDevice, otherVoice.Session)
	finalShare := apply(other, Command{
		Type: "screen_share.start", ExpectedShare: hostLeftShare.Revision,
	})
	sync()
	exec("UPDATE room_voice_sessions SET active_slot=NULL WHERE room_id=? AND id=?", id, otherVoice.Session)
	sync()
	emptyRowsShare, emptyRowsErr := s.q.ScreenShare(ctx, id)
	if emptyRowsErr != nil || emptyRowsShare.ShareID != finalShare.ShareID ||
		emptyRowsShare.State != "ended" || emptyRowsShare.EndReason != "disconnected" {
		t.Fatalf("empty voice rows did not end screen share: %+v %v", emptyRowsShare, emptyRowsErr)
	}
	latestScreenEvent(finalShare.ShareID, "ended", "disconnected")
	if _, exists := media.participants[otherVoice.Session]; exists {
		t.Fatal("empty voice rows retained the old RTC participant")
	}
	recoveredVoice := newVoice(other, otherDevice)
	recoveredShare := apply(other, Command{
		Type: "screen_share.start", ExpectedShare: emptyRowsShare.Revision,
	})
	sync()
	if recoveredShare.ShareID == "" || recoveredShare.ShareID == finalShare.ShareID {
		t.Fatalf("screen share did not recover after empty rows: %+v", recoveredShare)
	}
	if recoveredVoice.Session == "" || !media.rooms[voiceName(id, recoveredVoice.Epoch)] {
		t.Fatal("voice did not recover after empty rows")
	}
	delete(media.participants, recoveredVoice.Session)
	exec("UPDATE room_voice_sessions SET last_seen_ms=0 WHERE id=?", recoveredVoice.Session)
	sync()
	timedOutShare, timedOutErr := s.q.ScreenShare(ctx, id)
	if timedOutErr != nil || timedOutShare.ShareID != recoveredShare.ShareID ||
		timedOutShare.State != "ended" || timedOutShare.EndReason != "disconnected" {
		t.Fatalf("lost RTC participant did not end screen share as disconnected: %+v %v", timedOutShare, timedOutErr)
	}
	latestScreenEvent(recoveredShare.ShareID, "ended", "disconnected")
	finalVoice := newVoice(other, otherDevice)
	finalShareForEnd := apply(other, Command{
		Type: "screen_share.start", ExpectedShare: timedOutShare.Revision,
	})
	sync()
	if finalShareForEnd.ShareID == "" || finalVoice.Session == "" {
		t.Fatal("voice did not recover after participant loss")
	}
	createdRooms := media.created
	apply(other, Command{Type: "room.end"})
	sync()
	if media.created != createdRooms {
		t.Fatal("ended room created another RTC generation")
	}
	closedShare, err := s.q.ScreenShare(ctx, id)
	if err != nil || closedShare.ShareID != finalShareForEnd.ShareID || closedShare.State != "ended" ||
		closedShare.EndReason != "room_closed" {
		t.Fatalf("room end did not release screen share: %+v %v", closedShare, err)
	}
}
