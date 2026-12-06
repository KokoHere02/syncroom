package room

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"syncroom/internal/room/roomdb"
)

type Segment struct {
	Epoch   int64  `json:"media_epoch"`
	Version string `json:"media_version_id"`
	Title   string `json:"title"`
}
type Archive struct {
	Ended    int64     `json:"ended_at_ms"`
	Kind     string    `json:"end_kind"`
	Epoch    int64     `json:"final_epoch"`
	Position int64     `json:"position_ms"`
	Seq      int64     `json:"final_seq"`
	Segments []Segment `json:"segments"`
}

func (s *Service) Archive(ctx context.Context, actor, id string) (Archive, error) {
	out := Archive{Kind: "owner", Segments: []Segment{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	state, err := q.MemberState(ctx, roomdb.MemberStateParams{UserID: actor, RoomID: id})
	if err != nil {
		return out, err
	}
	if state != "active" {
		return out, inactiveMember(state)
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return out, err
	}
	if r.Status != "ended" {
		return out, &Fault{"ROOM_ACTIVE", "房间仍在进行中", 409}
	}
	forced, err := q.WasForced(ctx, id)
	if err != nil {
		return out, err
	}
	if forced {
		out.Kind = "admin"
	}
	out.Epoch = r.MediaEpoch
	out.Seq = r.LastSeq
	out.Ended = r.EndedAtMs.Int64
	out.Position = r.PositionMs
	rows, err := q.RoomSegments(ctx, id)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		seg := Segment{Epoch: row.MediaEpoch, Title: "片源受限"}
		media, e := q.Watchable(ctx, roomdb.WatchableParams{RoomID: id, Viewer: actor, VersionID: row.MediaVersionID})
		if e == nil {
			seg.Version = row.MediaVersionID
			seg.Title = media.Title
		} else if !errors.Is(e, sql.ErrNoRows) {
			return out, e
		}
		out.Segments = append(out.Segments, seg)
	}
	return out, tx.Commit()
}

type ManagedRoom struct {
	Summary
	Nickname string `json:"owner_name"`
	Created  int64  `json:"created_at_ms"`
	Reason   string `json:"reason"`
	Operator string `json:"operator_id"`
}
type ManagedPage struct {
	Items []ManagedRoom `json:"items"`
	Next  string        `json:"next_cursor"`
}

func (s *Service) AdminRooms(ctx context.Context, actor string, v url.Values) (ManagedPage, error) {
	out := ManagedPage{Items: []ManagedRoom{}}
	if _, err := s.q.IsActiveAdmin(ctx, actor); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, ErrDenied
		}
		return out, err
	}
	filter := roomdb.AdminRoomsParams{State: v.Get("status"), Term: v.Get("q"), CursorID: v.Get("cursor")}
	if (filter.CursorID != "" && !uuidPattern.MatchString(filter.CursorID)) || (filter.State != "" && filter.State != "active" && filter.State != "ended") {
		return out, ErrInput
	}
	if uuidPattern.MatchString(filter.Term) {
		filter.RoomID = filter.Term
	}
	rows, err := s.q.AdminRooms(ctx, filter)
	if err != nil {
		return out, err
	}
	for i, r := range rows {
		if i == 30 {
			out.Next = rows[i-1].ID
			break
		}
		out.Items = append(out.Items, ManagedRoom{Summary{r.ID, r.Name, r.Status, r.OwnerID, r.MemberCount, r.Ended}, r.Nickname, r.CreatedAtMs, r.Reason, r.EndedBy})
	}
	return out, nil
}
