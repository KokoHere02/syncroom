package room

import (
	"context"
	"encoding/json"
	"math"
	"strconv"

	"syncroom/internal/room/roomdb"
)

func inactiveMember(state string) *Fault {
	switch state {
	case "left":
		return &Fault{"MEMBER_LEFT", "你已离开房间", 403}
	case "removed":
		return &Fault{"MEMBER_REMOVED", "你已被移出房间，可凭有效邀请重新加入", 403}
	case "banned":
		return ErrBanned
	}
	return ErrDenied
}

type Change struct {
	Seq        int64           `json:"seq"`
	Actor      string          `json:"actor_id,omitempty"`
	ActorName  string          `json:"actor_name"`
	Target     string          `json:"target_user_id"`
	TargetName string          `json:"target_name"`
	Action     string          `json:"action"`
	Capability string          `json:"capability,omitempty"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	Effective  int64           `json:"effective_at_ms"`
	Recorded   int64           `json:"recorded_at_ms"`
}
type ChangePage struct {
	Items []Change `json:"items"`
	Next  int64    `json:"next_cursor,omitempty"`
}

// History lists permission changes visible to the current owner.
func (s *Service) History(ctx context.Context, id, actor, cursor string) (ChangePage, error) {
	page := ChangePage{Items: []Change{}}
	before := int64(math.MaxInt64)
	if cursor != "" {
		v, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || v < 1 {
			return page, ErrInput
		}
		before = v
	}
	r, err := s.q.GetRoom(ctx, id)
	if err != nil {
		return page, err
	}
	if r.OwnerID != actor {
		return page, ErrDenied
	}
	rows, err := s.q.PermissionHistory(ctx, roomdb.PermissionHistoryParams{RoomID: id, Viewer: actor, BeforeSeq: before})
	if err != nil {
		return page, err
	}
	for i, row := range rows {
		if i == 30 {
			page.Next = rows[i-1].Seq
			break
		}
		page.Items = append(page.Items, Change{row.Seq, row.Actor, row.ActorName, row.TargetUserID, row.TargetName, row.Action, row.Capability, row.BeforeValue, row.AfterValue, row.EffectiveAtMs, row.CreatedAtMs})
	}
	return page, nil
}

// ExitReceipt confirms the caller's own exit/transfer even after losing access.
func (s *Service) ExitReceipt(ctx context.Context, id, actor, command string) (Ack, error) {
	data, err := s.q.OwnExitReceipt(ctx, roomdb.OwnExitReceiptParams{RoomID: id, ActorID: actor, CommandID: command})
	var ack Ack
	if err == nil {
		err = json.Unmarshal(data, &ack)
	}
	return ack, err
}
