package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"syncroom/internal/room/roomdb"
)

// ChatMessage is one committed item in the room discussion.
type Quote struct {
	Seq   int64  `json:"seq"`
	Body  string `json:"body"`
	Actor string `json:"actor_id"`
	Name  string `json:"nickname"`
}
type ChatMessage struct {
	Quote              *Quote `json:"quote,omitempty"`
	Status             string `json:"question_status,omitempty"`
	Revision           int64  `json:"revision,omitempty"`
	Seq                int64  `json:"seq"`
	Kind               string `json:"kind"`
	Body               string `json:"body"`
	Created            int64  `json:"created_at_ms"`
	Actor              string `json:"actor_id,omitempty"`
	Name               string `json:"nickname,omitempty"`
	CommandID          string `json:"command_id,omitempty"`
	PlaybackResourceID string `json:"playback_resource_id,omitempty"`
	Epoch              int64  `json:"media_epoch,omitempty"`
	Position           *int64 `json:"position_ms,omitempty"`
}

func saveMessage(ctx context.Context, q *roomdb.Queries, id string, m ChatMessage) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return q.AddMessage(ctx, qMessage(id, m, data))
}
func qMessage(id string, m ChatMessage, data []byte) roomdb.AddMessageParams {
	return roomdb.AddMessageParams{RoomID: id, Seq: m.Seq, CreatedAtMs: m.Created, Message: data,
		ActorID: sql.NullString{String: m.Actor, Valid: m.Actor != ""}, CommandID: sql.NullString{String: m.CommandID, Valid: m.CommandID != ""},
		PlaybackResourceID: sql.NullString{String: m.PlaybackResourceID, Valid: m.PlaybackResourceID != ""}}
}

func sendChat(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, ack *Ack, now int64) (string, any, error) {
	limit, err := chatLimit(ctx, q, r.ID, actor)
	if err != nil {
		return "", nil, err
	}
	if limit.Muted {
		return "", nil, errMuted
	}
	body := strings.TrimSpace(c.Body)
	if body == "" || utf8.RuneCountInString(body) > 1000 {
		return "", nil, &Fault{"CHAT_TEXT_INVALID", "请输入 1 至 1000 字的消息", 400}
	}
	count, err := q.MessageCountSince(ctx, roomdb.MessageCountSinceParams{RoomID: r.ID, ActorID: sql.NullString{String: actor, Valid: true}, CreatedAtMs: now - 10000})
	if err != nil {
		return "", nil, err
	}
	if count >= 12 {
		return "", nil, &Fault{"CHAT_RATE_LIMIT", "消息发送过快，请稍后重试", 429}
	}
	name, err := q.ChatNickname(ctx, actor)
	if err != nil {
		return "", nil, err
	}
	m := ChatMessage{Seq: ack.Seq + 1, Kind: "text", Body: body, Created: now, Actor: actor, Name: name, CommandID: c.ID}
	if c.ReplyTo != 0 {
		original, e := getMessage(ctx, q, r.ID, c.ReplyTo)
		if e != nil {
			return "", nil, e
		}
		if original.Kind == "system" {
			return "", nil, ErrInput
		}
		excerpt := []rune(original.Body)
		if len(excerpt) > 100 {
			excerpt = excerpt[:100]
		}
		m.Quote = &Quote{original.Seq, string(excerpt), original.Actor, original.Name}
	}
	if c.PositionMS != nil || c.PlaybackResourceID != "" || c.MediaEpoch != 0 {
		if c.MediaEpoch != r.MediaEpoch || c.PlaybackResourceID != r.PlaybackResourceID {
			return "", nil, errMediaChanged
		}
		if err = checkWatch(ctx, q, actor, r.ID, r.PlaybackResourceID); err != nil {
			return "", nil, err
		}
		duration, err := q.MediaDuration(ctx, r.PlaybackResourceID)
		if err != nil {
			return "", nil, err
		}
		if duration <= 0 || c.PositionMS == nil || *c.PositionMS < 0 || *c.PositionMS > duration {
			return "", nil, &Fault{"CHAT_TIME_INVALID", "请重新选择视频时间点", 400}
		}
		m.Kind = "question"
		m.Status = "open"
		m.PlaybackResourceID = c.PlaybackResourceID
		m.Epoch = c.MediaEpoch
		m.Position = c.PositionMS
	}
	if err = saveMessage(ctx, q, r.ID, m); err != nil {
		return "", nil, err
	}
	if m.Kind == "question" {
		if err = q.IndexQuestion(ctx, roomdb.IndexQuestionParams{RoomID: r.ID, Seq: m.Seq, Status: m.Status}); err != nil {
			return "", nil, err
		}
	}
	ack.Message = &m
	return "chat.message", nil, nil
}

var noticeSuffix = map[string]string{
	"member.joined": " 加入了房间", "room.media.changed": " 更换了片源", "room.ended": " 结束并归档了房间",
	"member.leave": " 离开了房间", "member.remove": " 已被移出房间", "member.ban": " 已被移出房间", "member.unban": " 的禁入限制已解除",
	"room.owner.transfer": " 接任了房主", "member.capability.grant": " 获得了新的操作权限", "member.capability.revoke": " 的操作权限已调整", "member.capability.expired": " 的临时操作权限已到期",
}

func systemMessage(ctx context.Context, q *roomdb.Queries, id string, seq, now int64, user, action string) error {
	suffix, ok := noticeSuffix[action]
	if !ok {
		return nil
	}
	name, err := q.ChatNickname(ctx, user)
	if err != nil {
		return err
	}
	return saveMessage(ctx, q, id, ChatMessage{Kind: "system", Seq: seq, Created: now, Body: name + suffix})
}

type ChatPage struct {
	Items   []json.RawMessage `json:"items"`
	More    bool              `json:"more"`
	Through int64             `json:"through_seq"`
}

// Messages reads membership, the room watermark and one cursor page in the same snapshot.
func (s *Service) Messages(ctx context.Context, id, actor, before, after string) (ChatPage, error) {
	return s.Discussion(ctx, id, actor, before, after, "", "")
}

func (s *Service) Discussion(ctx context.Context, id, actor, before, after, filter, around string) (ChatPage, error) {
	page := ChatPage{Items: []json.RawMessage{}}
	if before != "" && after != "" {
		return page, ErrInput
	}
	cursor := int64(math.MaxInt64)
	if before != "" || after != "" {
		value, err := strconv.ParseInt(before+after, 10, 64)
		if err != nil || value < 0 || (before != "" && value == 0) {
			return page, ErrInput
		}
		cursor = value
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	member, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: id, UserID: actor})
	if errors.Is(err, sql.ErrNoRows) {
		return page, ErrDenied
	}
	if err != nil {
		return page, err
	}
	if member.Status != "active" {
		return page, inactiveMember(member.Status)
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return page, err
	}
	page.Through = r.LastSeq
	var rows []json.RawMessage
	if filter != "" {
		if after != "" || around != "" || (filter != "all" && filter != "open" && filter != "answered") {
			return page, ErrInput
		}
		rows, err = q.FilterQuestions(ctx, roomdb.FilterQuestionsParams{RoomID: id, StateFilter: filter, BeforeSeq: cursor})
	} else if around != "" {
		target, e := strconv.ParseInt(around, 10, 64)
		if e != nil || target < 1 || target >= math.MaxInt64 || before != "" || after != "" {
			return page, ErrInput
		}
		rows, err = q.MessagesBefore(ctx, roomdb.MessagesBeforeParams{RoomID: id, BeforeSeq: target + 1})
	} else if after != "" {
		rows, err = q.MessagesAfter(ctx, roomdb.MessagesAfterParams{RoomID: id, AfterSeq: cursor, ThroughSeq: r.LastSeq})
	} else {
		rows, err = q.MessagesBefore(ctx, roomdb.MessagesBeforeParams{RoomID: id, BeforeSeq: cursor})
	}
	if err != nil {
		return page, err
	}
	if len(rows) > 30 {
		page.More = true
		rows = rows[:30]
		if after != "" {
			var last ChatMessage
			if err = json.Unmarshal(rows[len(rows)-1], &last); err != nil {
				return page, err
			}
			page.Through = last.Seq
		}
	}
	if after == "" {
		slices.Reverse(rows)
	}
	page.Items = append(page.Items, rows...)
	return page, tx.Commit()
}
