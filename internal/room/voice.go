package room

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"syncroom/internal/room/roomdb"
)

const publishAudio = "publish_audio"

var voiceUnavailable = &Fault{"VOICE_DISABLED", "房间语音尚未启用", 503}
var voiceChanged = &Fault{"VOICE_CHANGED", "语音会话已变化，请重新加入", 409}

type VoiceJoin struct {
	Pending bool   `json:"pending,omitempty"`
	URL     string `json:"url,omitempty"`
	Token   string `json:"token,omitempty"`
	Session string `json:"voice_session_id"`
	Epoch   int64  `json:"voice_epoch"`
}

type voiceMember struct {
	Connected bool `json:"connected"`
	Allowed   bool `json:"allowed"`
	Applied   bool `json:"applied"`
	Speaking  bool `json:"microphone_on"`
}
type voiceSnapshot struct {
	Enabled          bool                   `json:"enabled"`
	Epoch            int64                  `json:"epoch"`
	Closing          bool                   `json:"closing"`
	CanJoin          bool                   `json:"can_join"`
	CanPublish       bool                   `json:"can_publish"`
	PermissionSynced bool                   `json:"permission_synced"`
	Session          string                 `json:"self_session,omitempty"`
	Members          map[string]voiceMember `json:"members"`
}

func voiceSnapshotFor(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, canPublish bool) (*voiceSnapshot, error) {
	out := &voiceSnapshot{Enabled: true, Epoch: 1, CanJoin: r.Status == "active", CanPublish: canPublish, Members: map[string]voiceMember{}}
	v, err := q.VoiceState(ctx, r.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Epoch = v.Epoch
	out.Closing = v.ClosedEpoch < v.Epoch-1
	rows, err := q.VoiceSessions(ctx, r.ID)
	for _, row := range rows {
		out.Members[row.UserID] = voiceMember{row.Connected, row.Desired, row.Applied, row.Speaking}
		if row.UserID == actor {
			out.Session = row.ID
			out.PermissionSynced = out.CanPublish && row.Applied
		}
	}
	return out, err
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
func closeVoice(ctx context.Context, q *roomdb.Queries, row roomdb.RoomVoiceSession) error {
	if err := q.CloseVoiceSession(ctx, row.ID); err != nil {
		return err
	}
	return q.CancelVoiceRequest(ctx, roomdb.CancelVoiceRequestParams{RoomID: row.RoomID, UserID: row.UserID})
}
func rotateVoice(ctx context.Context, q *roomdb.Queries, id string, now int64) error {
	if err := q.AdvanceVoiceEpoch(ctx, id); err != nil {
		return err
	}
	return q.ResetVoiceObservations(ctx, roomdb.ResetVoiceObservationsParams{RoomID: id, LastSeenMs: now})
}

// Under the business room lock, persist losses before a new token can be issued.
func refreshVoice(ctx context.Context, q *roomdb.Queries, id string, now time.Time) error {
	rows, err := q.ExposedVoiceSessions(ctx, id)
	if err != nil || len(rows) == 0 {
		return err
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return err
	}
	rotate := false
	for _, row := range rows {
		version, err := q.EligibleVoiceDevice(ctx, roomdb.EligibleVoiceDeviceParams{RoomID: id, UserID: row.UserID, ID: row.DeviceID, Expiry: now.UTC()})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if r.Status != "active" || errors.Is(err, sql.ErrNoRows) || version != row.MembershipVersion {
			if row.ActiveSlot.Valid {
				if err = closeVoice(ctx, q, row); err != nil {
					return err
				}
			}
			rotate = true
			continue
		}
		allowed, err := voiceRight(ctx, q, r, row.UserID, now.UnixMilli())
		if err != nil {
			return err
		}
		if !row.ActiveSlot.Valid {
			if !allowed && row.Desired {
				rotate = true
			}
			continue
		}
		if allowed != row.Desired {
			if err = q.SetVoiceDesired(ctx, roomdb.SetVoiceDesiredParams{ID: row.ID, Desired: allowed}); err != nil {
				return err
			}
			if !allowed {
				rotate = true
			}
		}
	}
	if rotate {
		return rotateVoice(ctx, q, id, now.UnixMilli())
	}
	return nil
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
	if err = refreshVoice(ctx, q, id, now); err != nil {
		return out, err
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
			if e = closeVoice(ctx, q, current); e != nil {
				return out, e
			}
			if e = rotateVoice(ctx, q, id, now.UnixMilli()); e != nil {
				return out, e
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
	out.Pending = v.ClosedEpoch < v.Epoch-1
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
	if err = closeVoice(ctx, q, row); err != nil {
		return err
	}
	remaining, err := q.VoiceSessions(ctx, id)
	if err != nil {
		return err
	}
	if len(remaining) == 0 {
		if err = rotateVoice(ctx, q, id, time.Now().UnixMilli()); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.live.notify(id)
	s.wakeVoice()
	return nil
}
