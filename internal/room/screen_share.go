package room

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"syncroom/internal/room/roomdb"
)

const (
	screenShareGrace      = int64(15_000)
	screenShareStartGrace = int64(15_000)
)

var (
	errScreenShareChanged = &Fault{"SCREEN_SHARE_CHANGED", "屏幕共享状态已变化，请核对后再试", 409}
	errScreenShareBusy    = &Fault{"SCREEN_SHARE_BUSY", "已有成员正在共享屏幕", 409}
)

func isMediaCapability(key string) bool {
	return key == publishAudio || key == publishVideo || key == publishScreen
}

func screenShareStateActive(state string) bool {
	return state == "starting" || state == "live" || state == "stopping" || state == "suspended"
}

func screenShareSnapshotFor(share roomdb.RoomScreenShare) *screenShareSnapshot {
	return &screenShareSnapshot{
		ShareID: share.ShareID, Revision: share.Revision, ShareRevision: share.Revision, State: share.State,
		SharerID: share.SharerUserID, TrackSID: share.TrackSid.String,
		StartedAtMS: share.StartedAtMs, EndReason: share.EndReason,
	}
}

func screenShareRight(ctx context.Context, q *roomdb.Queries, r roomdb.Room, user string, now int64) (bool, error) {
	if user == r.OwnerID {
		return true, nil
	}
	rows, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: user})
	if err != nil {
		return false, err
	}
	return hasGrant(publishScreen, grantMap(rows), now), nil
}

func (s *Service) changeScreenShare(
	ctx context.Context,
	q *roomdb.Queries,
	r roomdb.Room,
	actor string,
	c Command,
	ack *Ack,
	now int64,
) (string, any, error) {
	if s.voice == nil {
		return "", nil, voiceUnavailable
	}
	current, currentErr := q.ScreenShare(ctx, r.ID)
	if currentErr != nil && !errors.Is(currentErr, sql.ErrNoRows) {
		return "", nil, currentErr
	}
	switch c.Type {
	case "screen_share.start":
		if currentErr == nil && screenShareStateActive(current.State) {
			return "", nil, errScreenShareBusy
		}
		if currentErr == nil {
			if c.ExpectedShare != 0 && c.ExpectedShare != current.Revision {
				return "", nil, errScreenShareChanged
			}
		} else if c.ExpectedShare != 0 {
			return "", nil, errScreenShareChanged
		}
		session, err := requireVoiceSession(ctx, q, r.ID, actor)
		if err != nil {
			return "", nil, err
		}
		allowed, err := screenShareRight(ctx, q, r, actor, now)
		if err != nil {
			return "", nil, err
		}
		if !allowed {
			return "", nil, ErrDenied
		}
		revision := int64(1)
		if currentErr == nil {
			revision = current.Revision + 1
		}
		share := roomdb.RoomScreenShare{
			RoomID: r.ID, ShareID: newID(), SharerUserID: actor, SharerSessionID: session.ID,
			Revision: revision, State: "starting", StartedAtMs: now, UpdatedAtMs: now,
		}
		if err = q.SaveScreenShare(ctx, roomdb.SaveScreenShareParams{
			RoomID: share.RoomID, ShareID: share.ShareID, SharerUserID: share.SharerUserID,
			SharerSessionID: share.SharerSessionID, Revision: share.Revision, State: share.State,
			StartedAtMs: share.StartedAtMs, UpdatedAtMs: share.UpdatedAtMs,
		}); err != nil {
			return "", nil, err
		}
		if err = q.BumpVoiceMediaRevision(ctx, r.ID); err != nil {
			return "", nil, err
		}
		ack.ShareID, ack.ShareRevision = share.ShareID, share.Revision
		return "screen_share.changed", screenShareSnapshotFor(share), nil

	case "screen_share.stop":
		if !uuidPattern.MatchString(c.ShareID) {
			return "", nil, ErrInput
		}
		if currentErr != nil {
			return "", nil, errScreenShareChanged
		}
		if current.ShareID != c.ShareID {
			return "", nil, errScreenShareChanged
		}
		if actor != current.SharerUserID && actor != r.OwnerID {
			return "", nil, ErrDenied
		}
		if current.State == "ended" {
			ack.ShareID, ack.ShareRevision = current.ShareID, current.Revision
			return "", nil, nil
		}
		if current.State == "stopping" {
			ack.ShareID, ack.ShareRevision = current.ShareID, current.Revision
			return "", nil, nil
		}
		if c.ExpectedShare != current.Revision {
			return "", nil, errScreenShareChanged
		}
		reason := "self_stopped"
		if actor == r.OwnerID && actor != current.SharerUserID {
			reason = "host_stopped"
		}
		next := current.Revision + 1
		if err := q.UpdateScreenShare(ctx, roomdb.UpdateScreenShareParams{
			Revision: next, State: "stopping", TrackSid: current.TrackSid,
			UpdatedAtMs: now, EndReason: reason, RoomID: r.ID, ShareID: current.ShareID,
		}); err != nil {
			return "", nil, err
		}
		if err := q.BumpVoiceMediaRevision(ctx, r.ID); err != nil {
			return "", nil, err
		}
		current.Revision, current.State, current.UpdatedAtMs, current.EndReason = next, "stopping", now, reason
		ack.ShareID, ack.ShareRevision = current.ShareID, current.Revision
		return "screen_share.changed", screenShareSnapshotFor(current), nil
	default:
		return "", nil, ErrInput
	}
}

func endScreenShareForUser(
	ctx context.Context,
	q *roomdb.Queries,
	roomID, userID, reason string,
	now int64,
) (roomdb.RoomScreenShare, bool, error) {
	share, err := q.ScreenShare(ctx, roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return roomdb.RoomScreenShare{}, false, nil
	}
	if err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	if share.State == "ended" || share.SharerUserID != userID {
		return roomdb.RoomScreenShare{}, false, nil
	}
	share.Revision++
	share.State, share.UpdatedAtMs, share.EndReason = "ended", now, reason
	if err = q.UpdateScreenShare(ctx, roomdb.UpdateScreenShareParams{
		Revision: share.Revision, State: share.State, TrackSid: share.TrackSid,
		UpdatedAtMs: now, EndReason: reason, RoomID: roomID, ShareID: share.ShareID,
	}); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	if err = q.BumpVoiceMediaRevision(ctx, roomID); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	return share, true, nil
}

func endScreenShareForRoom(
	ctx context.Context,
	q *roomdb.Queries,
	roomID, reason string,
	now int64,
) (roomdb.RoomScreenShare, bool, error) {
	share, err := q.ScreenShare(ctx, roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return roomdb.RoomScreenShare{}, false, nil
	}
	if err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	if share.State == "ended" {
		return roomdb.RoomScreenShare{}, false, nil
	}
	share.Revision++
	share.State, share.UpdatedAtMs, share.EndReason = "ended", now, reason
	if err = q.UpdateScreenShare(ctx, roomdb.UpdateScreenShareParams{
		Revision: share.Revision, State: share.State, TrackSid: share.TrackSid,
		UpdatedAtMs: now, EndReason: reason, RoomID: roomID, ShareID: share.ShareID,
	}); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	if err = q.BumpVoiceMediaRevision(ctx, roomID); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	return share, true, nil
}

func writeScreenShareEvent(
	ctx context.Context,
	q *roomdb.Queries,
	roomID, actor string,
	share roomdb.RoomScreenShare,
	ack *Ack,
	now int64,
) error {
	ack.Seq++
	return writeScreenShareEventAt(ctx, q, roomID, actor, share, ack.Seq, now)
}

func writeScreenShareEventAt(
	ctx context.Context,
	q *roomdb.Queries,
	roomID, actor string,
	share roomdb.RoomScreenShare,
	seq, now int64,
) error {
	if err := writeEvent(ctx, q, roomID, actor, "screen_share.changed", seq, now, screenShareSnapshotFor(share)); err != nil {
		return err
	}
	return q.AdvanceRoom(ctx, roomdb.AdvanceRoomParams{ID: roomID, LastSeq: seq, UpdatedAtMs: now})
}

// writeScreenShareEventLatest allocates the next room sequence under the
// caller's room lock. Callers must not reuse a LastSeq captured earlier.
func writeScreenShareEventLatest(
	ctx context.Context,
	q *roomdb.Queries,
	roomID string,
	share roomdb.RoomScreenShare,
	now int64,
) error {
	room, err := q.GetRoom(ctx, roomID)
	if err != nil {
		return err
	}
	return writeScreenShareEventAt(ctx, q, roomID, share.SharerUserID, share, room.LastSeq+1, now)
}

func isScreenShareCommand(kind string) bool {
	return strings.HasPrefix(kind, "screen_share.")
}
