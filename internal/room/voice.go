package room

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"syncroom/internal/room/roomdb"
)

const (
	publishAudio  = "publish_audio"
	publishVideo  = "publish_video"
	publishScreen = "publish_screen"
)

var voiceUnavailable = &Fault{"VOICE_DISABLED", "房间语音尚未启用", 503}
var voiceChanged = &Fault{"VOICE_CHANGED", "语音会话已变化，请重新加入", 409}
var voiceJoinRequired = &Fault{"VOICE_JOIN_REQUIRED", "请先加入语音并等待连接就绪", 409}

type VoiceJoin struct {
	Pending bool   `json:"pending,omitempty"`
	URL     string `json:"url,omitempty"`
	Token   string `json:"token,omitempty"`
	Session string `json:"voice_session_id"`
	Epoch   int64  `json:"voice_epoch"`
}

type voiceMember struct {
	Connected      bool   `json:"connected"`
	Allowed        bool   `json:"allowed"`
	Applied        bool   `json:"applied"`
	Speaking       bool   `json:"microphone_on"`
	CameraOn       bool   `json:"camera_on"`
	CameraTrackSID string `json:"camera_track_sid,omitempty"`
	ScreenSharing  bool   `json:"screen_sharing"`
	SessionID      string `json:"session_id,omitempty"`
}

type screenShareSnapshot struct {
	ShareID       string `json:"share_id"`
	Revision      int64  `json:"revision"`
	ShareRevision int64  `json:"share_revision"`
	State         string `json:"state"`
	SharerID      string `json:"sharer_id"`
	TrackSID      string `json:"track_sid,omitempty"`
	StartedAtMS   int64  `json:"started_at_ms,omitempty"`
	EndReason     string `json:"end_reason,omitempty"`
}

type voiceSnapshot struct {
	Enabled          bool                   `json:"enabled"`
	Epoch            int64                  `json:"epoch"`
	Closing          bool                   `json:"closing"`
	CanJoin          bool                   `json:"can_join"`
	CanPublish       bool                   `json:"can_publish"`
	CanPublishVideo  bool                   `json:"can_publish_video"`
	CanPublishScreen bool                   `json:"can_publish_screen"`
	MediaRevision    int64                  `json:"media_revision"`
	PermissionSynced bool                   `json:"permission_synced"`
	Session          string                 `json:"self_session,omitempty"`
	ScreenShare      *screenShareSnapshot   `json:"screen_share,omitempty"`
	Members          map[string]voiceMember `json:"members"`
}

func voiceSnapshotFor(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, canAudio, canVideo, canScreen bool) (*voiceSnapshot, error) {
	out := &voiceSnapshot{
		Enabled: true, Epoch: 1, CanJoin: r.Status == "active",
		CanPublish: canAudio, CanPublishVideo: canVideo, CanPublishScreen: canScreen,
		Members: map[string]voiceMember{},
	}
	v, err := q.VoiceState(ctx, r.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Epoch = v.Epoch
	out.Closing = v.ClosedEpoch < v.Epoch-1
	out.MediaRevision = v.MediaRevision
	rows, err := q.VoiceSessions(ctx, r.ID)
	for _, row := range rows {
		out.Members[row.UserID] = voiceMember{
			Connected: row.Connected, Allowed: row.Desired, Applied: row.Applied, Speaking: row.Speaking,
			CameraOn: row.CameraOn, CameraTrackSID: row.CameraTrackSid.String,
			ScreenSharing: row.ScreenSharing, SessionID: row.ID,
		}
		if row.UserID == actor {
			out.Session = row.ID
			out.PermissionSynced = row.Applied
		}
	}
	if err != nil {
		return nil, err
	}
	share, err := q.ScreenShare(ctx, r.ID)
	if err == nil && share.State != "ended" {
		out.ScreenShare = screenShareSnapshotFor(share)
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

func voiceRight(ctx context.Context, q *roomdb.Queries, r roomdb.Room, user string, now int64) (bool, error) {
	if user == r.OwnerID {
		return true, nil
	}
	grants, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: user})
	if err != nil {
		return false, err
	}
	return hasGrant(publishAudio, grantMap(grants), now), nil
}

func requireVoiceSession(
	ctx context.Context,
	q *roomdb.Queries,
	roomID, userID string,
) (roomdb.RoomVoiceSession, error) {
	session, err := q.CurrentVoiceSession(ctx, roomdb.CurrentVoiceSessionParams{RoomID: roomID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return session, voiceJoinRequired
	}
	if err != nil {
		return session, err
	}
	state, err := q.VoiceState(ctx, roomID)
	if err != nil {
		return session, err
	}
	if !session.Connected || session.IssuedEpoch != state.Epoch {
		return session, voiceJoinRequired
	}
	return session, nil
}

func closeVoice(
	ctx context.Context,
	q *roomdb.Queries,
	row roomdb.RoomVoiceSession,
	reason string,
	now int64,
) (roomdb.RoomScreenShare, bool, error) {
	if err := q.CloseVoiceSession(ctx, row.ID); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	ended, err := q.EndScreenShareForSession(ctx, roomdb.EndScreenShareForSessionParams{
		UpdatedAtMs: now, EndReason: reason, RoomID: row.RoomID, SharerSessionID: row.ID,
	})
	if err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	var share roomdb.RoomScreenShare
	if ended > 0 {
		if err = q.BumpVoiceMediaRevision(ctx, row.RoomID); err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
		if share, err = q.ScreenShare(ctx, row.RoomID); err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
	}
	if err = q.CancelVoiceRequest(ctx, roomdb.CancelVoiceRequestParams{RoomID: row.RoomID, UserID: row.UserID}); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	return share, ended > 0, nil
}
func rotateVoice(
	ctx context.Context,
	q *roomdb.Queries,
	id string,
	now int64,
) (roomdb.RoomScreenShare, bool, error) {
	ended, err := q.EndScreenShareForRoom(ctx, roomdb.EndScreenShareForRoomParams{
		UpdatedAtMs: now, EndReason: "voice_changed", RoomID: id,
	})
	if err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	var share roomdb.RoomScreenShare
	if ended > 0 {
		if err = q.BumpVoiceMediaRevision(ctx, id); err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
		if share, err = q.ScreenShare(ctx, id); err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
	}
	if err := q.AdvanceVoiceEpoch(ctx, id); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	if err := q.ResetVoiceObservations(ctx, roomdb.ResetVoiceObservationsParams{RoomID: id, LastSeenMs: now}); err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	return share, ended > 0, nil
}

// Under the business room lock, persist losses before a new token can be issued.
func refreshVoice(
	ctx context.Context,
	q *roomdb.Queries,
	id string,
	now time.Time,
) (roomdb.RoomScreenShare, bool, error) {
	rows, err := q.ExposedVoiceSessions(ctx, id)
	if err != nil || len(rows) == 0 {
		return roomdb.RoomScreenShare{}, false, err
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return roomdb.RoomScreenShare{}, false, err
	}
	rotate := false
	var endedShare roomdb.RoomScreenShare
	var shareEnded bool
	for _, row := range rows {
		version, err := q.EligibleVoiceDevice(ctx, roomdb.EligibleVoiceDeviceParams{RoomID: id, UserID: row.UserID, ID: row.DeviceID, Expiry: now.UTC()})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return roomdb.RoomScreenShare{}, false, err
		}
		if r.Status != "active" || errors.Is(err, sql.ErrNoRows) || version != row.MembershipVersion {
			if row.ActiveSlot.Valid {
				share, ended, e := closeVoice(ctx, q, row, "revoked", now.UnixMilli())
				if e != nil {
					return roomdb.RoomScreenShare{}, false, e
				}
				if ended && !shareEnded {
					endedShare, shareEnded = share, true
				}
			}
			rotate = true
			continue
		}
		allowed, err := voiceRight(ctx, q, r, row.UserID, now.UnixMilli())
		if err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
		if !row.ActiveSlot.Valid {
			if !allowed && row.Desired {
				rotate = true
			}
			continue
		}
		if allowed != row.Desired {
			if err = q.SetVoiceDesired(ctx, roomdb.SetVoiceDesiredParams{ID: row.ID, Desired: allowed}); err != nil {
				return roomdb.RoomScreenShare{}, false, err
			}
			if !allowed {
				rotate = true
			}
		}
	}
	if rotate {
		share, ended, err := rotateVoice(ctx, q, id, now.UnixMilli())
		if err != nil {
			return roomdb.RoomScreenShare{}, false, err
		}
		if ended && !shareEnded {
			endedShare, shareEnded = share, true
		}
	}
	return endedShare, shareEnded, nil
}

func (s *Service) JoinVoice(ctx context.Context, id, actor, device string, c Command) (VoiceJoin, error) {
	var out VoiceJoin
	if s.voice == nil {
		return out, voiceUnavailable
	}
	if !uuidPattern.MatchString(c.ID) {
		return out, ErrInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	r, err := q.LockRoom(ctx, id)
	if err != nil {
		return out, err
	}
	if r.Status != "active" {
		return out, ErrClosed
	}
	now := time.Now()
	version, err := q.EligibleVoiceDevice(ctx, roomdb.EligibleVoiceDeviceParams{RoomID: id, UserID: actor, ID: device, Expiry: now.UTC()})
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrDenied
	}
	if err != nil {
		return out, err
	}
	if err = q.EnsureVoiceRoom(ctx, id); err != nil {
		return out, err
	}
	endedShare, shareEnded, err := refreshVoice(ctx, q, id, now)
	if err != nil {
		return out, err
	}
	if shareEnded {
		if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now.UnixMilli()); err != nil {
			return out, err
		}
	}
	previous, err := q.VoiceByOperation(ctx, roomdb.VoiceByOperationParams{RoomID: id, UserID: actor, OperationID: c.ID})
	switch {
	case err == nil:
		if !previous.ActiveSlot.Valid || previous.DeviceID != device || previous.MembershipVersion != version {
			return out, voiceChanged
		}
		out.Session = previous.ID
	case errors.Is(err, sql.ErrNoRows):
		current, e := q.CurrentVoiceSession(ctx, roomdb.CurrentVoiceSessionParams{RoomID: id, UserID: actor})
		if e == nil {
			if c.ReplaceSession != current.ID {
				return out, &Fault{"VOICE_IN_USE", "语音正在另一终端使用", 409}
			}
			endedShare, shareEnded, e = closeVoice(ctx, q, current, "replaced", now.UnixMilli())
			if e != nil {
				return out, e
			}
			if shareEnded {
				if e = writeScreenShareEventLatest(ctx, q, id, endedShare, now.UnixMilli()); e != nil {
					return out, e
				}
			}
			endedShare, shareEnded, e = rotateVoice(ctx, q, id, now.UnixMilli())
			if e != nil {
				return out, e
			}
			if shareEnded {
				if e = writeScreenShareEventLatest(ctx, q, id, endedShare, now.UnixMilli()); e != nil {
					return out, e
				}
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return out, e
		} else if c.ReplaceSession != "" {
			return out, voiceChanged
		}
		allowed, e := voiceRight(ctx, q, r, actor, now.UnixMilli())
		if e != nil {
			return out, e
		}
		out.Session = newID()
		err = q.OpenVoiceSession(ctx, roomdb.OpenVoiceSessionParams{RoomID: id, UserID: actor, ID: out.Session, DeviceID: device, OperationID: c.ID, MembershipVersion: version, LastSeenMs: now.UnixMilli(), Desired: allowed})
		if err != nil {
			return out, err
		}
	default:
		return out, err
	}
	v, err := q.VoiceState(ctx, id)
	if err != nil {
		return out, err
	}
	out.Epoch = v.Epoch
	out.Pending = v.ClosedEpoch < v.Epoch-1 || v.ReadyEpoch < v.Epoch
	if !out.Pending {
		if err = q.MarkVoiceIssued(ctx, roomdb.MarkVoiceIssuedParams{ID: out.Session, IssuedEpoch: v.Epoch}); err != nil {
			return out, err
		}
		out.URL = s.voice.url
		out.Token, err = s.voice.token(voiceName(id, v.Epoch), out.Session)
		if err != nil {
			return out, err
		}
	}
	if err = tx.Commit(); err != nil {
		return VoiceJoin{}, err
	}
	s.live.notify(id)
	s.wakeVoice()
	return out, nil
}
func (s *Service) LeaveVoice(ctx context.Context, id, actor, device, session string) error {
	if s.voice == nil {
		return voiceUnavailable
	}
	if !uuidPattern.MatchString(session) {
		return ErrInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if _, err = q.LockRoom(ctx, id); err != nil {
		return err
	}
	row, err := q.CurrentVoiceSession(ctx, roomdb.CurrentVoiceSessionParams{RoomID: id, UserID: actor})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.ID != session || row.DeviceID != device {
		return nil
	}
	now := time.Now().UnixMilli()
	endedShare, shareEnded, err := closeVoice(ctx, q, row, "left", now)
	if err != nil {
		return err
	}
	if shareEnded {
		if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now); err != nil {
			return err
		}
	}
	remaining, err := q.VoiceSessions(ctx, id)
	if err != nil {
		return err
	}
	if len(remaining) == 0 {
		endedShare, shareEnded, err = rotateVoice(ctx, q, id, now)
		if err != nil {
			return err
		}
		if shareEnded {
			if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.live.notify(id)
	s.wakeVoice()
	return nil
}
