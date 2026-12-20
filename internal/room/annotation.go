package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"syncroom/internal/room/roomdb"
)

// Drawing stores media-relative geometry. Each path is a flat sequence of x,y pairs.
type Drawing struct {
	Kind            string      `json:"kind"`
	Color           string      `json:"color"`
	CaptionColor    string      `json:"caption_color,omitempty"`
	CaptionPosition []float64   `json:"caption_position,omitempty"`
	Paths           [][]float64 `json:"paths"`
	Text            string      `json:"text,omitempty"`
	AtMS            int64       `json:"at_ms"`
	EndMS           *int64      `json:"end_ms,omitempty"`
}
type Annotation struct {
	ID       string   `json:"annotation_id"`
	Author   string   `json:"author_id"`
	Revision int64    `json:"revision"`
	Drawing  *Drawing `json:"drawing,omitempty"`
}

func annotationCommand(kind string) bool {
	return kind == "annotation.undo" || kind == "annotation.redo" || kind == "annotation.create" || kind == "annotation.update" || kind == "annotation.delete"
}

var errDrawing = &Fault{"ANNOTATION_INVALID", "请检查批注的画面位置、时间及内容", 400}
var errRevision = &Fault{"ANNOTATION_CONFLICT", "批注已被修改或删除，请核对最新内容", 409}

func (d *Drawing) valid(duration int64, preview bool) bool {
	if d == nil || duration <= 0 || d.AtMS < 0 || d.AtMS > duration || (d.EndMS != nil && (*d.EndMS <= d.AtMS || *d.EndMS > duration)) {
		return false
	}
	if !annotationColor(d.Color) || (d.CaptionColor != "" && !annotationColor(d.CaptionColor)) {
		return false
	}
	if p := d.CaptionPosition; p != nil && (len(p) != 2 || !(p[0] >= 0 && p[0] <= 1 && p[1] >= 0 && p[1] <= 1)) {
		return false
	}
	if len(d.Paths) == 0 {
		return false
	}
	count := 0
	for _, path := range d.Paths {
		if len(path) < 2 || len(path)%2 != 0 {
			return false
		}
		count += len(path)
		for _, v := range path {
			if !(v >= 0 && v <= 1) {
				return false
			}
		}
	}
	if count > 1024 {
		return false
	}
	if utf8.RuneCountInString(d.Text) > 200 || (d.Kind == "pointer" && d.Text != "") {
		return false
	}
	switch d.Kind {
	case "pen":
		return true
	case "line", "arrow", "rect":
		if len(d.Paths) != 1 || count != 4 {
			return false
		}
		p := d.Paths[0]
		if preview {
			return true
		}
		if d.Kind == "rect" {
			return p[0] != p[2] && p[1] != p[3]
		}
		return p[0] != p[2] || p[1] != p[3]
	case "pointer":
		return preview && len(d.Paths) == 1 && count == 2
	case "text":
		return len(d.Paths) == 1 && count == 2 && strings.TrimSpace(d.Text) != ""
	}
	return false
}
func annotationColor(color string) bool {
	switch color {
	case "#ffcf40", "#ff6275", "#5fcfff", "#ffffff":
		return true
	}
	return false
}

func changeAnnotation(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, ack *Ack, now int64) (string, any, error) {
	if c.PlaybackResourceID != r.PlaybackResourceID || c.MediaEpoch != r.MediaEpoch {
		return "", nil, errMediaChanged
	}
	if err := checkWatch(ctx, q, actor, r.ID, r.PlaybackResourceID); err != nil {
		return "", nil, err
	}
	if actor != r.OwnerID {
		rights, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: actor})
		if err != nil {
			return "", nil, err
		}
		if !canControl("annotate", false, true, true, grantMap(rights), now) {
			return "", nil, ErrDenied
		}
	}
	if c.Type == "annotation.undo" || c.Type == "annotation.redo" {
		return restoreAnnotation(ctx, q, r, actor, c, ack)
	}
	if !uuidPattern.MatchString(c.AnnotationID) {
		return "", nil, errDrawing
	}
	row, err := q.AnnotationHead(ctx, roomdb.AnnotationHeadParams{RoomID: r.ID, AnnotationID: c.AnnotationID})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	exists := err == nil
	a := Annotation{ID: c.AnnotationID, Author: actor, Revision: 1, Drawing: c.Drawing}
	if c.Type == "annotation.create" {
		if exists || c.ExpectedRevision != 0 {
			return "", nil, errRevision
		}
	} else {
		if !exists || row.Deleted || row.PlaybackResourceID != r.PlaybackResourceID {
			return "", nil, errRevision
		}
		if actor != row.AuthorID && actor != r.OwnerID {
			return "", nil, ErrDenied
		}
		if c.ExpectedRevision != row.Revision {
			return "", nil, errRevision
		}
		a.Author = row.AuthorID
		a.Revision = row.Revision + 1
	}
	at := row.AtMs
	deleted := c.Type == "annotation.delete"
	if deleted {
		a.Drawing = nil
	} else {
		duration, err := q.MediaDuration(ctx, r.PlaybackResourceID)
		if err != nil {
			return "", nil, err
		}
		if !c.Drawing.valid(duration, false) {
			return "", nil, errDrawing
		}
		at = c.Drawing.AtMS
	}
	data, err := json.Marshal(a)
	if err != nil {
		return "", nil, err
	}
	err = q.AppendAnnotation(ctx, roomdb.AppendAnnotationParams{RoomID: r.ID, PlaybackResourceID: r.PlaybackResourceID, AnnotationID: a.ID, AuthorID: a.Author, Seq: ack.Seq + 1, Revision: a.Revision, AtMs: at, Deleted: deleted, Annotation: data})
	if err != nil {
		return "", nil, err
	}
	if err = q.DiscardRedo(ctx, roomdb.DiscardRedoParams{RoomID: r.ID, PlaybackResourceID: r.PlaybackResourceID, ActorID: actor}); err != nil {
		return "", nil, err
	}
	if err = q.InvalidateForeignOperations(ctx, roomdb.InvalidateForeignOperationsParams{RoomID: r.ID, AnnotationID: a.ID, ActorID: actor}); err != nil {
		return "", nil, err
	}
	if err = q.NewAnnotationOperation(ctx, roomdb.NewAnnotationOperationParams{RoomID: r.ID, Seq: ack.Seq + 1, PlaybackResourceID: r.PlaybackResourceID, ActorID: actor, AnnotationID: a.ID, Kind: c.Type, OriginalRevision: a.Revision}); err != nil {
		return "", nil, err
	}
	ack.AnnotationID = a.ID
	ack.Revision = a.Revision
	// The durable room event carries no drawing. LiveEvents attaches it after checking the viewer.
	return "annotation.changed", nil, err
}

type annotationPage struct {
	Items   []json.RawMessage `json:"items"`
	Through int64             `json:"through_seq"`
	Next    int64             `json:"next_seq,omitempty"`
}

func cursorNumber(params url.Values, key string) (int64, error) {
	if !params.Has(key) {
		return 0, nil
	}
	n, err := strconv.ParseInt(params.Get(key), 10, 64)
	if err != nil || n < 0 {
		return 0, ErrInput
	}
	return n, nil
}

func playbackResourceQuery(params url.Values) string {
	if value := params.Get("playback_resource_id"); value != "" {
		return value
	}
	return params.Get("media_version_id")
}

// Annotations pages a stable baseline or delta through a fixed room sequence.
func (s *Service) Annotations(ctx context.Context, id, actor string, params url.Values) (annotationPage, error) {
	page := annotationPage{Items: []json.RawMessage{}}
	resource := playbackResourceQuery(params)
	after, err := cursorNumber(params, "after_seq")
	if err != nil {
		return page, err
	}
	through, err := cursorNumber(params, "through_seq")
	if err != nil {
		return page, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	state, err := q.MemberState(ctx, roomdb.MemberStateParams{RoomID: id, UserID: actor})
	if err != nil {
		return page, err
	}
	if state != "active" {
		return page, inactiveMember(state)
	}
	r, err := q.GetRoom(ctx, id)
	if err != nil {
		return page, err
	}
	if resource != r.PlaybackResourceID && r.Status != "ended" {
		return page, errMediaChanged
	}
	if resource != r.PlaybackResourceID {
		used, e := q.RoomUsedVersion(ctx, roomdb.RoomUsedVersionParams{RoomID: id, PlaybackResourceID: resource})
		if e != nil {
			return page, e
		}
		if !used {
			return page, ErrWatch
		}
	}
	_, err = q.Watchable(ctx, roomdb.WatchableParams{Viewer: actor, RoomID: id, ResourceID: resource})
	if errors.Is(err, sql.ErrNoRows) {
		return page, ErrWatch
	}
	if err != nil {
		return page, err
	}
	if !params.Has("through_seq") {
		through = r.LastSeq
	}
	if after > through || through > r.LastSeq {
		return page, ErrInput
	}
	page.Through = through
	appendRow := func(seq int64, data json.RawMessage) {
		page.Items = append(page.Items, data)
		if len(page.Items) == 32 {
			page.Next = seq
		}
	}
	mode := params.Get("mode")
	if mode != "" && mode != "baseline" && mode != "delta" {
		return page, ErrInput
	}
	if mode == "baseline" || (mode == "" && !params.Has("after_seq")) {
		rows, err := q.AnnotationBaseline(ctx, roomdb.AnnotationBaselineParams{RoomID: id, PlaybackResourceID: resource, AfterSeq: after, ThroughSeq: through})
		if err != nil {
			return page, err
		}
		for _, row := range rows {
			appendRow(row.Seq, row.Annotation)
		}
	} else {
		rows, err := q.AnnotationDelta(ctx, roomdb.AnnotationDeltaParams{RoomID: id, PlaybackResourceID: resource, AfterSeq: after, ThroughSeq: through})
		if err != nil {
			return page, err
		}
		for _, row := range rows {
			appendRow(row.Seq, row.Annotation)
		}
	}
	if len(page.Items) > 32 {
		page.Items = page.Items[:32]
	} else {
		page.Next = 0
	}
	return page, tx.Commit()
}
