package room

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/room/roomdb"
)

type NoteAnchor struct {
	RoomID             string `json:"room_id"`
	PlaybackResourceID string `json:"playback_resource_id"`
	Epoch              int64  `json:"media_epoch"`
	Position           int64  `json:"position_ms"`
	Annotation         string `json:"annotation_id,omitempty"`
}
type Note struct {
	SourceRoom string      `json:"source_room,omitempty"`
	Frame      []byte      `json:"frame,omitempty"`
	Global     bool        `json:"global,omitempty"`
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Body       string      `json:"body"`
	Anchor     *NoteAnchor `json:"anchor"`
	RoomName   string      `json:"room_name"`
	Asset      string      `json:"asset_id"`
	MediaTitle string      `json:"media_title"`
	Revision   int64       `json:"revision"`
	Updated    int64       `json:"updated_at_ms"`
	Reference  string      `json:"reference_state,omitempty"`
}
type NoteWrite struct {
	Frame         *[]byte     `json:"frame,omitempty"`
	Global        bool        `json:"global,omitempty"`
	ExpectedActor string      `json:"expected_actor,omitempty"`
	ID            string      `json:"id"`
	Operation     string      `json:"operation_id"`
	Revision      int64       `json:"base_revision"`
	Title         string      `json:"title"`
	Body          string      `json:"body"`
	Anchor        *NoteAnchor `json:"anchor"`
}
type NoteReceipt struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Updated  int64  `json:"updated_at_ms"`
}

var noteConflict = &Fault{"NOTE_CONFLICT", "笔记已在其他设备修改，请核对最新版本", 409}
var noteMissing = &Fault{"NOTE_NOT_FOUND", "笔记不存在或已删除", 404}

func presentNote(row roomdb.Note) Note {
	n := Note{SourceRoom: row.RoomID, ID: row.ID, Title: row.Title, Body: row.Body, RoomName: row.RoomName, MediaTitle: row.MediaTitle, Asset: row.AssetID, Revision: row.Revision, Updated: row.UpdatedAtMs}
	n.Frame = row.FrameJpeg
	n.Global = row.PositionMs < 0
	if row.PlaybackResourceID != "" && !n.Global {
		n.Anchor = &NoteAnchor{row.RoomID, row.PlaybackResourceID, row.MediaEpoch, row.PositionMs, row.AnnotationID}
	}
	return n
}
func (s *Service) Note(ctx context.Context, actor, id string) (Note, error) {
	if !uuidPattern.MatchString(id) {
		return Note{}, noteMissing
	}
	row, err := s.q.GetNote(ctx, roomdb.GetNoteParams{UserID: actor, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return Note{}, noteMissing
	}
	if err != nil {
		return Note{}, err
	}
	n := presentNote(row)
	if row.AnnotationID != "" {
		state, e := s.q.MemberState(ctx, roomdb.MemberStateParams{RoomID: row.RoomID, UserID: actor})
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return Note{}, e
		}
		if state == "active" {
			_, e = s.q.Watchable(ctx, roomdb.WatchableParams{RoomID: row.RoomID, Viewer: actor, ResourceID: row.PlaybackResourceID})
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return Note{}, e
			}
			if e == nil {
				a, e := s.q.AnnotationHead(ctx, roomdb.AnnotationHeadParams{RoomID: row.RoomID, AnnotationID: row.AnnotationID})
				if e != nil && !errors.Is(e, sql.ErrNoRows) {
					return Note{}, e
				}
				if errors.Is(e, sql.ErrNoRows) || a.Deleted {
					n.Reference = "deleted"
				} else {
					n.Reference = "available"
				}
			}
		}
	}
	return n, nil
}

type ListOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}
type NotesPage struct {
	RoomTotal *int64       `json:"room_total,omitempty"`
	Items     []Note       `json:"items"`
	Next      string       `json:"next_cursor"`
	Rooms     []ListOption `json:"rooms"`
	Assets    []ListOption `json:"assets"`
}

func (s *Service) Notes(ctx context.Context, actor string, params url.Values) (NotesPage, error) {
	page := NotesPage{Items: []Note{}, Rooms: []ListOption{}, Assets: []ListOption{}}
	filter := roomdb.ListNotesParams{Viewer: actor, RoomFilter: params.Get("room_id"), AssetFilter: params.Get("asset_id"), Term: strings.TrimSpace(params.Get("q")), BeforeMs: math.MaxInt64}
	filter.VersionFilter = playbackResourceQuery(params)
	if (filter.RoomFilter != "" && !uuidPattern.MatchString(filter.RoomFilter)) || (filter.AssetFilter != "" && !uuidPattern.MatchString(filter.AssetFilter)) || (filter.VersionFilter != "" && !uuidPattern.MatchString(filter.VersionFilter)) {
		return page, ErrInput
	}
	if v := params.Get("cursor"); v != "" {
		ms, id, ok := strings.Cut(v, ".")
		n, e := strconv.ParseInt(ms, 10, 64)
		if !ok || e != nil || n < 1 || !uuidPattern.MatchString(id) {
			return page, ErrInput
		}
		filter.BeforeMs = n
		filter.BeforeID = id
	}
	countRoom := params.Get("count_room_id")
	if countRoom == "" {
		countRoom = filter.RoomFilter
	}
	if countRoom != "" {
		if !uuidPattern.MatchString(countRoom) {
			return page, ErrInput
		}
		total, err := s.q.RoomNoteCount(ctx, roomdb.RoomNoteCountParams{UserID: actor, RoomID: countRoom})
		if err != nil {
			return page, err
		}
		page.RoomTotal = &total
	}
	rows, err := s.q.ListNotes(ctx, filter)
	if err != nil {
		return page, err
	}
	for i, row := range rows {
		if i == 30 {
			prev := rows[i-1]
			page.Next = fmt.Sprintf("%d.%s", prev.UpdatedAtMs, prev.ID)
			break
		}
		page.Items = append(page.Items, presentNote(row))
	}
	rooms, err := s.q.NoteRoomOptions(ctx, actor)
	if err != nil {
		return page, err
	}
	for _, r := range rooms {
		page.Rooms = append(page.Rooms, ListOption{r.RoomID, r.Label})
	}
	assets, err := s.q.NoteAssetOptions(ctx, actor)
	if err != nil {
		return page, err
	}
	for _, a := range assets {
		page.Assets = append(page.Assets, ListOption{a.AssetID, a.Label})
	}
	return page, nil
}
func (s *Service) bindPersonalNote(ctx context.Context, a *NoteAnchor, p *roomdb.CreateNoteParams) error {
	if !uuidPattern.MatchString(a.PlaybackResourceID) || a.Annotation != "" {
		return &Fault{"NOTE_ANCHOR_INVALID", "请核对视频时间点", 400}
	}
	var title, kind, status, visibility, rights string
	var duration int64
	err := s.db.QueryRowContext(ctx, `SELECT title,duration_ms,kind,status,visibility,rights_status FROM playback_resources WHERE id=?`, a.PlaybackResourceID).Scan(
		&title, &duration, &kind, &status, &visibility, &rights,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &Fault{"NOTE_ANCHOR_INVALID", "播放资源不存在或已失效", 404}
	}
	if err != nil {
		return err
	}
	if kind != "external" || status != "ready" && status != "degraded" || visibility != "public" || rights != "verified" {
		return &Fault{"NOTE_ANCHOR_INVALID", "当前片源暂不支持个人时间点笔记", 403}
	}
	if duration <= 0 || a.Position < 0 || a.Position > duration {
		return &Fault{"NOTE_ANCHOR_INVALID", "请核对视频时间点", 400}
	}
	p.RoomID = ""
	p.RoomName = ""
	p.AssetID = ""
	p.PlaybackResourceID = a.PlaybackResourceID
	p.MediaTitle = title
	p.MediaEpoch = 0
	p.PositionMs = a.Position
	p.AnnotationID = ""
	return nil
}

func (s *Service) bindNote(ctx context.Context, q *roomdb.Queries, actor string, w NoteWrite, p *roomdb.CreateNoteParams) error {
	if a := w.Anchor; a != nil {
		if a.RoomID == "" {
			if err := s.bindPersonalNote(ctx, a, p); err != nil {
				return err
			}
		} else {
			r, err := q.LockRoom(ctx, a.RoomID)
			if err != nil {
				return err
			}
			state, err := q.MemberState(ctx, roomdb.MemberStateParams{RoomID: r.ID, UserID: actor})
			if errors.Is(err, sql.ErrNoRows) {
				return ErrDenied
			}
			if err != nil {
				return err
			}
			if state != "active" {
				return inactiveMember(state)
			}
			resource, err := q.MediaSegment(ctx, roomdb.MediaSegmentParams{RoomID: r.ID, MediaEpoch: a.Epoch})
			if errors.Is(err, sql.ErrNoRows) {
				return errMediaChanged
			}
			if err != nil {
				return err
			}
			if resource != a.PlaybackResourceID {
				return errMediaChanged
			}
			if err = checkWatch(ctx, q, actor, r.ID, resource); err != nil {
				return err
			}
			media, err := q.Watchable(ctx, roomdb.WatchableParams{RoomID: r.ID, Viewer: actor, ResourceID: resource})
			if err != nil {
				return err
			}
			if media.DurationMs == 0 || a.Position < 0 || a.Position > media.DurationMs {
				return &Fault{"NOTE_ANCHOR_INVALID", "请核对视频时间点", 400}
			}
			if a.Annotation != "" {
				mark, e := q.AnnotationHead(ctx, roomdb.AnnotationHeadParams{RoomID: r.ID, AnnotationID: a.Annotation})
				if e != nil && !errors.Is(e, sql.ErrNoRows) {
					return e
				}
				if e != nil || mark.Deleted || mark.PlaybackResourceID != resource || mark.AtMs != a.Position {
					return &Fault{"REFERENCE_CHANGED", "原批注已更改，请移除引用后保存", 409}
				}
			}
			p.RoomID = r.ID
			p.RoomName = r.Name
			p.AssetID = media.AssetID
			p.MediaTitle = media.Title
			p.PlaybackResourceID = resource
			p.MediaEpoch = a.Epoch
			p.PositionMs = a.Position
			p.AnnotationID = a.Annotation
		}
	}
	if w.Global {
		p.PositionMs = -1
		p.AnnotationID = ""
	}
	return nil
}
func (s *Service) WriteNote(ctx context.Context, actor, method string, w NoteWrite) (NoteReceipt, error) {
	result := NoteReceipt{ID: w.ID}
	if w.ExpectedActor != "" && w.ExpectedActor != actor {
		return result, &Fault{"ACCOUNT_CHANGED", "请使用原账号继续保存", 401}
	}
	if !uuidPattern.MatchString(w.ID) || !uuidPattern.MatchString(w.Operation) || w.Revision < 0 {
		return result, ErrInput
	}
	if method != "DELETE" && (strings.TrimSpace(w.Body) == "" || utf8.RuneCountInString(w.Body) > 10000 || utf8.RuneCountInString(w.Title) > 120) {
		return result, &Fault{"NOTE_TEXT_INVALID", "请输入正文（最多一万字），标题最多 120 字", 400}
	}
	if (method == "POST") != (w.Revision == 0) || (method == "DELETE" && w.Anchor != nil) {
		return result, ErrInput
	}
	if w.Frame != nil && len(*w.Frame) > 0 {
		info, err := jpeg.DecodeConfig(bytes.NewReader(*w.Frame))
		if err != nil || info.Width > 320 || info.Height > 320 || len(*w.Frame) > 49152 {
			return result, &Fault{"NOTE_FRAME_INVALID", "截图格式或大小有误", 400}
		}
		if _, err := jpeg.Decode(bytes.NewReader(*w.Frame)); err != nil {
			return result, ErrInput
		}
	}
	payload, err := json.Marshal(w)
	if err != nil {
		return result, err
	}
	hash := sha256.Sum256(append([]byte(method), payload...))
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	// Serialize one author's operations across devices, including a replay after deletion.
	if _, err = q.LockOwner(ctx, actor); err != nil {
		return result, err
	}
	old, err := q.NoteReceipt(ctx, roomdb.NoteReceiptParams{UserID: actor, OperationID: w.Operation})
	if err == nil {
		if !bytes.Equal(old.RequestHash, hash[:]) {
			return result, ErrReused
		}
		return NoteReceipt{w.ID, old.Revision, old.UpdatedAtMs}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	row, err := q.GetNote(ctx, roomdb.GetNoteParams{UserID: actor, ID: w.ID})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if err != nil && method != "POST" {
		return result, noteMissing
	}
	if err == nil && (method == "POST" || row.Revision != w.Revision) {
		return result, noteConflict
	}
	now := time.Now().UnixMilli()
	p := roomdb.CreateNoteParams{UserID: actor, ID: w.ID, Title: w.Title, Body: w.Body, CreatedAtMs: now, UpdatedAtMs: now}
	if method == "POST" || w.Anchor != nil {
		if err := s.bindNote(ctx, q, actor, w, &p); err != nil {
			return result, err
		}
	}
	switch method {
	case "POST":
		err = q.CreateNote(ctx, p)
	case "PATCH":
		_, err = q.EditNote(ctx, roomdb.EditNoteParams{UserID: actor, ID: w.ID, Revision: w.Revision, Title: w.Title, Body: w.Body, UpdatedAtMs: now})
	case "DELETE":
		_, err = q.DeleteNote(ctx, roomdb.DeleteNoteParams{UserID: actor, ID: w.ID, Revision: w.Revision})
	default:
		return result, ErrInput
	}
	if err != nil {
		return result, err
	}
	if method == "PATCH" && w.Anchor != nil {
		err = q.SetNoteBinding(ctx, roomdb.SetNoteBindingParams{UserID: actor, ID: w.ID, RoomID: p.RoomID, RoomName: p.RoomName, AssetID: p.AssetID, PlaybackResourceID: p.PlaybackResourceID, MediaTitle: p.MediaTitle, MediaEpoch: p.MediaEpoch, PositionMs: p.PositionMs, AnnotationID: p.AnnotationID})
		if err != nil {
			return result, err
		}
	}
	if method != "DELETE" && w.Frame != nil {
		if err := q.SetNoteFrame(ctx, roomdb.SetNoteFrameParams{UserID: actor, ID: w.ID, FrameJpeg: *w.Frame}); err != nil {
			return result, err
		}
	}
	result = NoteReceipt{w.ID, w.Revision + 1, now}
	if err = q.SaveNoteReceipt(ctx, roomdb.SaveNoteReceiptParams{UserID: actor, OperationID: w.Operation, RequestHash: hash[:], Revision: result.Revision, UpdatedAtMs: now}); err != nil {
		return result, err
	}
	return result, tx.Commit()
}
