package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livekit/protocol/livekit"

	"syncroom/internal/room/roomdb"
)

func TestUpdateParticipantFenced(t *testing.T) {
	ctx := context.Background()
	expected := roomdb.RoomVoiceState{Epoch: 4, MediaRevision: 9}
	participant := &livekit.ParticipantInfo{Identity: "session", State: livekit.ParticipantInfo_ACTIVE}

	t.Run("before update generation change skips RTC", func(t *testing.T) {
		updated := 0
		got, stale, err := updateParticipantFenced(
			ctx,
			expected,
			func(context.Context) (roomdb.RoomVoiceState, error) {
				return roomdb.RoomVoiceState{Epoch: 5, MediaRevision: 9}, nil
			},
			func(context.Context) (*livekit.ParticipantInfo, error) {
				updated++
				return participant, nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if !stale || got != nil || updated != 0 {
			t.Fatalf("before-update fence: stale=%v participant=%+v updated=%d", stale, got, updated)
		}
	})

	t.Run("after update generation change marks stale", func(t *testing.T) {
		reads, updated := 0, 0
		got, stale, err := updateParticipantFenced(
			ctx,
			expected,
			func(context.Context) (roomdb.RoomVoiceState, error) {
				reads++
				if reads == 1 {
					return expected, nil
				}
				return roomdb.RoomVoiceState{Epoch: 4, MediaRevision: 10}, nil
			},
			func(context.Context) (*livekit.ParticipantInfo, error) {
				updated++
				return participant, nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if !stale || got != nil || updated != 1 || reads != 2 {
			t.Fatalf("after-update fence: stale=%v participant=%+v updated=%d reads=%d", stale, got, updated, reads)
		}
	})
}

func TestFencedVoiceSyncRetriesAfterWrite(t *testing.T) {
	ctx := context.Background()
	current := roomdb.RoomVoiceState{Epoch: 4, MediaRevision: 9}
	participant := &livekit.ParticipantInfo{Identity: "session", State: livekit.ParticipantInfo_ACTIVE}
	attempts, updates := 0, 0
	changed, err := retryVoiceSync(ctx, voiceSyncAttempts, func(context.Context) (bool, bool, error) {
		attempts++
		expected := current
		_, stale, updateErr := updateParticipantFenced(
			ctx,
			expected,
			func(context.Context) (roomdb.RoomVoiceState, error) {
				return current, nil
			},
			func(context.Context) (*livekit.ParticipantInfo, error) {
				updates++
				if updates == 1 {
					current.MediaRevision++
				}
				return participant, nil
			},
		)
		return false, stale, updateErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed || attempts != 2 || updates != 2 || current.MediaRevision != 10 {
		t.Fatalf("fenced retry did not converge: changed=%v attempts=%d updates=%d state=%+v", changed, attempts, updates, current)
	}
}

func TestRetryVoiceSyncIsBounded(t *testing.T) {
	attempts := 0
	_, err := retryVoiceSync(context.Background(), voiceSyncAttempts, func(context.Context) (bool, bool, error) {
		attempts++
		return false, true, nil
	})
	if !errors.Is(err, errVoiceSyncStale) {
		t.Fatalf("expected stale error, got %v", err)
	}
	if attempts != voiceSyncAttempts {
		t.Fatalf("attempts=%d want=%d", attempts, voiceSyncAttempts)
	}
}

func TestMediaPermissionFullSourceSet(t *testing.T) {
	tests := []struct {
		name                 string
		audio, camera, share bool
		want                 []livekit.TrackSource
	}{
		{name: "none"},
		{name: "audio", audio: true, want: []livekit.TrackSource{livekit.TrackSource_MICROPHONE}},
		{name: "camera", camera: true, want: []livekit.TrackSource{livekit.TrackSource_CAMERA}},
		{name: "screen", share: true, want: []livekit.TrackSource{livekit.TrackSource_SCREEN_SHARE}},
		{
			name: "all published sources", audio: true, camera: true, share: true,
			want: []livekit.TrackSource{
				livekit.TrackSource_MICROPHONE,
				livekit.TrackSource_CAMERA,
				livekit.TrackSource_SCREEN_SHARE,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			permission := mediaPermission(tt.audio, tt.camera, tt.share)
			if permission.CanPublish != (len(tt.want) > 0) {
				t.Fatalf("CanPublish=%v", permission.CanPublish)
			}
			if len(permission.CanPublishSources) != len(tt.want) {
				t.Fatalf("sources=%v want=%v", permission.CanPublishSources, tt.want)
			}
			for i := range tt.want {
				if permission.CanPublishSources[i] != tt.want[i] {
					t.Fatalf("sources=%v want=%v", permission.CanPublishSources, tt.want)
				}
			}
			if !permission.CanSubscribe || permission.CanPublishData {
				t.Fatalf("unexpected base permission: %+v", permission)
			}
		})
	}
}

func TestScreenShareStateTransitions(t *testing.T) {
	const shareID = "11111111-1111-4111-8111-111111111111"
	now := time.Now().UnixMilli()
	share := roomdb.RoomScreenShare{
		ShareID: shareID, SharerSessionID: "session", Revision: 1, State: "starting", UpdatedAtMs: now,
	}
	matching := &livekit.ParticipantInfo{
		Identity: "session", State: livekit.ParticipantInfo_ACTIVE,
		Tracks: []*livekit.TrackInfo{{
			Sid: "TR_screen", Name: shareID, Source: livekit.TrackSource_SCREEN_SHARE,
		}},
	}

	change, ok := nextScreenTransition(share, matching, now)
	if !ok || change.state != "live" || change.trackSID.String != "TR_screen" {
		t.Fatalf("starting track did not become live: %+v %v", change, ok)
	}

	share.State = "starting"
	share.UpdatedAtMs = now - screenShareStartGrace - 1
	change, ok = nextScreenTransition(share, &livekit.ParticipantInfo{Identity: "session", State: livekit.ParticipantInfo_ACTIVE}, now)
	if !ok || change.state != "ended" || change.reason != "start_failed" {
		t.Fatalf("stale starting share not ended: %+v %v", change, ok)
	}

	share.State = "starting"
	share.UpdatedAtMs = now
	wrongName := &livekit.ParticipantInfo{
		Identity: "session", State: livekit.ParticipantInfo_ACTIVE,
		Tracks: []*livekit.TrackInfo{{
			Sid: "TR_old", Name: "previous-share", Source: livekit.TrackSource_SCREEN_SHARE,
		}},
	}
	if change, ok = nextScreenTransition(share, wrongName, now); ok {
		t.Fatalf("stale screen track passed lease fencing: %+v", change)
	}

	share.State = "live"
	share.UpdatedAtMs = now
	change, ok = nextScreenTransition(share, &livekit.ParticipantInfo{Identity: "session", State: livekit.ParticipantInfo_ACTIVE}, now)
	if !ok || change.state != "suspended" || change.reason != "track_lost" {
		t.Fatalf("missing live track not suspended: %+v %v", change, ok)
	}

	share.State = "suspended"
	share.UpdatedAtMs = now
	change, ok = nextScreenTransition(share, matching, now)
	if !ok || change.state != "live" {
		t.Fatalf("suspended share did not resume: %+v %v", change, ok)
	}

	share.State = "suspended"
	share.UpdatedAtMs = now - screenShareGrace - 1
	change, ok = nextScreenTransition(share, nil, now)
	if !ok || change.state != "ended" || change.reason != "disconnected" {
		t.Fatalf("suspended share did not time out: %+v %v", change, ok)
	}

	share.State = "stopping"
	share.EndReason = "self_stopped"
	change, ok = nextScreenTransition(share, matching, now)
	if ok {
		t.Fatalf("stopping share ended before its publisher track disappeared: %+v", change)
	}
	change, ok = nextScreenTransition(share, &livekit.ParticipantInfo{Identity: "session", State: livekit.ParticipantInfo_ACTIVE}, now)
	if !ok || change.state != "ended" || change.reason != "self_stopped" {
		t.Fatalf("stopping share did not end: %+v %v", change, ok)
	}
}

func TestScreenShareTransitionSnapshot(t *testing.T) {
	const shareID = "11111111-1111-4111-8111-111111111111"
	now := time.Now().UnixMilli()
	share := roomdb.RoomScreenShare{
		ShareID: shareID, SharerUserID: "user", SharerSessionID: "session",
		Revision: 4, State: "live", TrackSid: sql.NullString{String: "TR_old", Valid: true},
		StartedAtMs: now - 1_000, UpdatedAtMs: now - 500,
	}
	next := screenShareAfterTransition(share, screenTransition{state: "suspended", reason: "track_lost"}, now)
	if next.Revision != 5 || next.State != "suspended" || next.EndReason != "track_lost" ||
		next.TrackSid.Valid || next.UpdatedAtMs != now || next.StartedAtMs != share.StartedAtMs {
		t.Fatalf("unexpected transitioned share: %+v", next)
	}
	snapshot := screenShareSnapshotFor(next)
	if snapshot.ShareID != shareID || snapshot.Revision != 5 || snapshot.ShareRevision != 5 ||
		snapshot.State != "suspended" || snapshot.SharerID != "user" || snapshot.EndReason != "track_lost" {
		t.Fatalf("unexpected screen share event payload: %+v", snapshot)
	}
}

func TestMediaSourcesRequireCurrentLease(t *testing.T) {
	const owner = "owner"
	row := roomdb.RoomVoiceSession{ID: "session-a", UserID: "member-a", Desired: true}
	now := time.Now().UnixMilli()
	all := map[string]grants{
		"member-a": {
			publishVideo:  {Seq: 1},
			publishScreen: {Seq: 1},
		},
	}
	share := roomdb.RoomScreenShare{
		ShareID: "share", SharerUserID: "member-a", SharerSessionID: "session-a", State: "starting",
	}
	audio, camera, screen := mediaSources(row, owner, all, share, true, now)
	if !audio || !camera || !screen {
		t.Fatalf("current lease missing source: %v %v %v", audio, camera, screen)
	}
	share.SharerSessionID = "old-session"
	_, _, screen = mediaSources(row, owner, all, share, true, now)
	if screen {
		t.Fatal("old screen session retained publication permission")
	}
	share.State = "stopping"
	share.SharerSessionID = "session-a"
	_, _, screen = mediaSources(row, owner, all, share, true, now)
	if screen {
		t.Fatal("stopping share retained publication permission")
	}
	row.Desired = false
	audio, camera, screen = mediaSources(row, owner, nil, roomdb.RoomScreenShare{}, false, now)
	if audio || camera || screen {
		t.Fatal("member without grants received media permission")
	}
	_, ownerCamera, _ := mediaSources(roomdb.RoomVoiceSession{ID: "owner-session", UserID: owner}, owner, nil, roomdb.RoomScreenShare{}, false, now)
	if !ownerCamera {
		t.Fatal("owner camera permission was not implicit")
	}
}

func TestScreenShareSnapshot(t *testing.T) {
	share := roomdb.RoomScreenShare{
		ShareID: "share", SharerUserID: "user", Revision: 7, State: "live",
		TrackSid: sql.NullString{String: "TR_1", Valid: true}, StartedAtMs: 123,
	}
	snapshot := screenShareSnapshotFor(share)
	if snapshot.ShareID != "share" || snapshot.SharerID != "user" || snapshot.Revision != 7 ||
		snapshot.ShareRevision != 7 || snapshot.State != "live" || snapshot.TrackSID != "TR_1" || snapshot.StartedAtMS != 123 {
		t.Fatalf("unexpected screen share snapshot: %+v", snapshot)
	}
}

func TestMediaJSONContract(t *testing.T) {
	wire, err := json.Marshal(voiceSnapshot{
		CanPublishVideo: true, CanPublishScreen: true, MediaRevision: 9,
		Members: map[string]voiceMember{
			"user": {SessionID: "session", CameraOn: true, CameraTrackSID: "TR_camera", ScreenSharing: true},
		},
		ScreenShare: screenShareSnapshotFor(roomdb.RoomScreenShare{
			ShareID: "share", Revision: 3, State: "live",
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(wire)
	for _, field := range []string{
		`"can_publish_video"`, `"can_publish_screen"`, `"media_revision"`,
		`"session_id"`, `"camera_track_sid"`, `"screen_sharing"`,
		`"share_id"`, `"share_revision"`, `"sharer_id"`,
	} {
		if !strings.Contains(text, field) {
			t.Fatalf("missing JSON field %s in %s", field, text)
		}
	}
	if strings.Contains(text, "shareRevision") || strings.Contains(text, "cameraTrackSid") {
		t.Fatalf("camelCase leaked into media contract: %s", text)
	}
	ack, err := json.Marshal(Ack{ShareID: "share", ShareRevision: 4})
	if err != nil {
		t.Fatal(err)
	}
	command, err := json.Marshal(Command{ShareID: "share", ExpectedShare: 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"share_id"`, `"share_revision"`, `"expected_share_revision"`} {
		if !strings.Contains(string(ack)+string(command), field) {
			t.Fatalf("missing command/ack JSON field %s", field)
		}
	}
	if strings.Contains(string(ack)+string(command), "shareRevision") ||
		strings.Contains(string(ack)+string(command), "expectedShare") {
		t.Fatalf("camelCase leaked into command/ack contract: %s %s", ack, command)
	}
}
