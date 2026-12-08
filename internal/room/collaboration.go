package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"syncroom/internal/room/roomdb"
)

var errMuted = &Fault{"CHAT_MUTED", "房主已限制你在本房间发送文字", 403}
var errRequest = &Fault{"REQUEST_CHANGED", "申请已处理或成员身份已变化，请查看最新状态", 409}

type capabilityRequest struct {
	ID         string `json:"id"`
	User       string `json:"user_id"`
	Capability string `json:"capability"`
	State      string `json:"state"`
}

func participantCommand(t string) bool {
	switch t {
	case "chat.send", "chat.question.set_status", "capability.request.create", "capability.request.cancel":
		return true
	}
	return annotationCommand(t) || playbackCapability(t) != ""
}
func chatLimit(ctx context.Context, q *roomdb.Queries, id, user string) (roomdb.ChatLimitRow, error) {
	limit, err := q.ChatLimit(ctx, roomdb.ChatLimitParams{RoomID: id, UserID: user})
	if errors.Is(err, sql.ErrNoRows) {
		return roomdb.ChatLimitRow{}, nil
	}
	return limit, err
}
func (s *Service) capabilityRequest(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, ack *Ack, now int64) (string, any, error) {
	if c.Type == "capability.request.create" {
		if actor == r.OwnerID || !knownCapability(c.Capability) {
			return "", nil, ErrInput
		}
		m, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: r.ID, UserID: actor})
		if err != nil {
			return "", nil, err
		}
		if c.Capability == publishAudio {
			if s.voice == nil {
				return "", nil, voiceUnavailable
			}
			session, e := q.CurrentVoiceSession(ctx, roomdb.CurrentVoiceSessionParams{RoomID: r.ID, UserID: actor})
			if errors.Is(e, sql.ErrNoRows) || (e == nil && !session.Connected) {
				return "", nil, &Fault{"VOICE_JOIN_REQUIRED", "请先加入语音再申请发言", 409}
			}
			if e != nil {
				return "", nil, e
			}
		}
		rights, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: actor})
		if err != nil {
			return "", nil, err
		}
		if hasGrant(c.Capability, grantMap(rights), now) {
			return "", nil, errGrantChanged
		}
		last, err := q.LastCapabilityRequest(ctx, roomdb.LastCapabilityRequestParams{RoomID: r.ID, UserID: actor, MembershipVersion: m.MembershipVersion, Capability: c.Capability})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", nil, err
		}
		if last.State == "pending" {
			return "", nil, nil
		}
		if last.CreatedAtMs+2000 > now {
			return "", nil, &Fault{"REQUEST_RATE", "请稍后再申请", 429}
		}
		return "capability.requests.changed", nil, q.NewRequest(ctx, roomdb.NewRequestParams{ID: c.ID, RoomID: r.ID, UserID: actor, MembershipVersion: m.MembershipVersion, Capability: c.Capability, CreatedAtMs: now})
	}
	req, err := q.PendingRequest(ctx, roomdb.PendingRequestParams{RoomID: r.ID, ID: c.RequestID})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, errRequest
	}
	if err != nil {
		return "", nil, err
	}
	state := "cancelled"
	if c.Type == "capability.request.cancel" {
		if actor != req.UserID {
			return "", nil, ErrDenied
		}
	} else {
		if actor != r.OwnerID {
			return "", nil, ErrDenied
		}
		switch c.Decision {
		case "approve":
			grant := Command{Type: "member.capability.grant", Target: req.UserID, TargetVersion: req.MembershipVersion, Capability: req.Capability}
			return "", nil, s.changeMember(ctx, q, r, actor, grant, now, ack)
		case "reject":
			state = "rejected"
		default:
			return "", nil, ErrInput
		}
	}
	return "capability.requests.changed", nil, q.DecideRequest(ctx, roomdb.DecideRequestParams{State: state, RoomID: r.ID, ID: req.ID})
}
func getMessage(ctx context.Context, q *roomdb.Queries, id string, seq int64) (ChatMessage, error) {
	var m ChatMessage
	data, err := q.MessageBySeq(ctx, roomdb.MessageBySeqParams{RoomID: id, Seq: seq})
	if errors.Is(err, sql.ErrNoRows) {
		return m, &Fault{"MESSAGE_UNAVAILABLE", "原消息不可用", 404}
	}
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(data, &m)
	return m, err
}
func questionStatus(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command) (string, any, error) {
	m, err := getMessage(ctx, q, r.ID, c.MessageSeq)
	if err != nil {
		return "", nil, err
	}
	if m.Kind != "question" || (c.Decision != "open" && c.Decision != "answered") {
		return "", nil, ErrInput
	}
	if m.Actor != actor && r.OwnerID != actor {
		return "", nil, ErrDenied
	}
	if m.Revision != c.ExpectedRevision {
		return "", nil, &Fault{"QUESTION_CHANGED", "问题状态已更新，请核对", 409}
	}
	if m.Status == c.Decision || (m.Status == "" && c.Decision == "open") {
		return "", nil, nil
	}
	m.Revision++
	m.Status = c.Decision
	data, err := json.Marshal(m)
	if err != nil {
		return "", nil, err
	}
	if err = q.IndexQuestion(ctx, roomdb.IndexQuestionParams{RoomID: r.ID, Seq: m.Seq, Status: m.Status}); err != nil {
		return "", nil, err
	}
	return "chat.question.changed", map[string]any{"seq": m.Seq, "status": m.Status, "revision": m.Revision}, q.SaveQuestionStatus(ctx, roomdb.SaveQuestionStatusParams{RoomID: r.ID, Seq: m.Seq, Message: data})
}
