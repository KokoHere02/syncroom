package room

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"syncroom/internal/room/roomdb"
)

type Segment struct {
	Epoch              int64  `json:"media_epoch"`
	PlaybackResourceID string `json:"playback_resource_id"`
	Title              string `json:"title"`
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
		media, e := q.Watchable(ctx, roomdb.WatchableParams{RoomID: id, Viewer: actor, ResourceID: row.PlaybackResourceID})
		if e == nil {
			seg.PlaybackResourceID = row.PlaybackResourceID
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
	Nickname           string `json:"owner_name"`
	Created            int64  `json:"created_at_ms"`
	Reason             string `json:"reason"`
	Operator           string `json:"operator_id"`
	OperatorName       string `json:"operator_name,omitempty"`
	Capacity           int32  `json:"capacity"`
	JoinPolicy         string `json:"join_policy"`
	MediaTitle         string `json:"media_title"`
	PlaybackResourceID string `json:"playback_resource_id"`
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
		out.Items = append(out.Items, ManagedRoom{
			Summary:            Summary{ID: r.ID, Name: r.Name, Status: r.Status, OwnerID: r.OwnerID, Count: r.MemberCount, EndedAt: r.Ended},
			Nickname:           r.Nickname,
			Created:            r.CreatedAtMs,
			Reason:             r.Reason,
			Operator:           r.EndedBy,
			OperatorName:       r.OperatorName,
			Capacity:           r.Capacity,
			JoinPolicy:         r.JoinPolicy,
			MediaTitle:         r.MediaTitle,
			PlaybackResourceID: r.PlaybackResourceID,
		})
	}
	return out, nil
}

type AdminRoomSegment struct {
	Epoch              int64  `json:"media_epoch"`
	PlaybackResourceID string `json:"playback_resource_id"`
	Title              string `json:"title"`
}

type AdminRoomArchive struct {
	EndedAtMS  int64              `json:"ended_at_ms"`
	EndKind    string             `json:"end_kind"`
	FinalEpoch int64              `json:"final_epoch"`
	FinalSeq   int64              `json:"final_seq"`
	PositionMS int64              `json:"position_ms"`
	Segments   []AdminRoomSegment `json:"segments"`
}

type AdminRoomForceEnd struct {
	Reason       string `json:"reason"`
	OperatorID   string `json:"operator_id"`
	OperatorName string `json:"operator_name"`
	AtMS         int64  `json:"at_ms"`
	CommandID    string `json:"command_id"`
}

type AdminRoomDetail struct {
	ManagedRoom
	Description     string             `json:"description"`
	UpdatedAtMS     int64              `json:"updated_at_ms"`
	DurationMS      int64              `json:"duration_ms"`
	MediaEpoch      int64              `json:"media_epoch"`
	Playing         bool               `json:"playing"`
	PositionMS      int64              `json:"position_ms"`
	PlaybackRate    float64            `json:"playback_rate"`
	LastSeq         int64              `json:"last_seq"`
	SettingsVersion int64              `json:"settings_version"`
	PlaybackStatus  string             `json:"playback_status"`
	EndKind         string             `json:"end_kind,omitempty"`
	ForceEnd        *AdminRoomForceEnd `json:"force_end,omitempty"`
	Archive         *AdminRoomArchive  `json:"archive,omitempty"`
}

func (s *Service) AdminRoom(ctx context.Context, actor, id string) (AdminRoomDetail, error) {
	var out AdminRoomDetail
	if _, err := s.q.IsActiveAdmin(ctx, actor); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, ErrDenied
		}
		return out, err
	}
	if !uuidPattern.MatchString(id) {
		return out, sql.ErrNoRows
	}
	r, err := s.q.GetRoom(ctx, id)
	if err != nil {
		return out, err
	}
	var ownerName string
	if err = s.db.QueryRowContext(ctx, "SELECT nickname FROM users WHERE id=?", r.OwnerID).Scan(&ownerName); err != nil {
		return out, err
	}
	members, err := s.q.MemberCount(ctx, r.ID)
	if err != nil {
		return out, err
	}
	managed := ManagedRoom{
		Summary:            Summary{ID: r.ID, Name: r.Name, Status: r.Status, OwnerID: r.OwnerID, Count: members},
		Nickname:           ownerName,
		Created:            r.CreatedAtMs,
		Capacity:           r.Capacity,
		JoinPolicy:         r.JoinPolicy,
		PlaybackResourceID: r.PlaybackResourceID,
	}
	if r.EndedAtMs.Valid {
		managed.Summary.EndedAt = r.EndedAtMs.Int64
	}
	out = AdminRoomDetail{
		ManagedRoom: managed, Description: r.Description,
		UpdatedAtMS: r.UpdatedAtMs, MediaEpoch: r.MediaEpoch,
		Playing: r.Playing, PositionMS: r.PositionMs, PlaybackRate: r.PlaybackRate,
		LastSeq: r.LastSeq, SettingsVersion: r.SettingsVersion, PlaybackStatus: "paused",
	}
	if r.Status == "ended" {
		out.PlaybackStatus = "ended"
	} else if r.Playing {
		out.PlaybackStatus = "playing"
	}
	if err = s.db.QueryRowContext(ctx, "SELECT COALESCE(a.title,r.title),COALESCE(NULLIF(r.duration_ms,0),v.duration_ms,0) FROM playback_resources r LEFT JOIN media_versions v ON v.playback_resource_id=r.id LEFT JOIN media_assets a ON a.id=v.asset_id WHERE r.id=?", r.PlaybackResourceID).Scan(&out.MediaTitle, &out.DurationMS); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var forceReason, forceOperator, forceOperatorName, forceCommand string
	var forceAt int64
	err = s.db.QueryRowContext(ctx, "SELECT f.reason,f.actor_id,COALESCE(u.nickname,''),f.ended_at_ms,f.command_id FROM room_force_ends f LEFT JOIN users u ON u.id=f.actor_id WHERE f.room_id=?", r.ID).Scan(&forceReason, &forceOperator, &forceOperatorName, &forceAt, &forceCommand)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err == nil {
		out.Reason = forceReason
		out.Operator = forceOperator
		out.OperatorName = forceOperatorName
		out.ForceEnd = &AdminRoomForceEnd{Reason: forceReason, OperatorID: forceOperator, OperatorName: forceOperatorName, AtMS: forceAt, CommandID: forceCommand}
	}
	if r.Status == "ended" && r.EndedAtMs.Valid {
		endKind := "owner"
		if out.ForceEnd != nil {
			endKind = "admin"
		}
		out.EndKind = endKind
		archive := &AdminRoomArchive{
			EndedAtMS: r.EndedAtMs.Int64, EndKind: endKind, FinalEpoch: r.MediaEpoch,
			FinalSeq: r.LastSeq, PositionMS: r.PositionMs, Segments: []AdminRoomSegment{},
		}
		rows, queryErr := s.db.QueryContext(ctx, "SELECT h.media_epoch,h.playback_resource_id,COALESCE(a.title,pr.title,'') FROM room_media_history h LEFT JOIN playback_resources pr ON pr.id=h.playback_resource_id LEFT JOIN media_versions v ON v.playback_resource_id=h.playback_resource_id LEFT JOIN media_assets a ON a.id=v.asset_id WHERE h.room_id=? ORDER BY h.media_epoch", r.ID)
		if queryErr != nil {
			return out, queryErr
		}
		for rows.Next() {
			var segment AdminRoomSegment
			if queryErr = rows.Scan(&segment.Epoch, &segment.PlaybackResourceID, &segment.Title); queryErr != nil {
				rows.Close()
				return out, queryErr
			}
			archive.Segments = append(archive.Segments, segment)
		}
		queryErr = rows.Err()
		rows.Close()
		if queryErr != nil {
			return out, queryErr
		}
		out.Archive = archive
	}
	return out, nil
}
