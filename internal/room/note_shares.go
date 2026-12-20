package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"syncroom/internal/room/roomdb"
)

type ShareInput struct {
	ID       string `json:"operation_id"`
	Revision int64  `json:"revision"`
	Scope    string `json:"scope"`
	Target   string `json:"target"`
}
type SharedNote struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	Body               string `json:"body,omitempty"`
	Scope              string `json:"scope"`
	Target             string `json:"target"`
	Author             string `json:"author"`
	Created            int64  `json:"created_at_ms"`
	Media              string `json:"media_title,omitempty"`
	PlaybackResourceID string `json:"playback_resource_id,omitempty"`
	Room               string `json:"source_room,omitempty"`
	Position           int64  `json:"position_ms"`
}
type ExportSelection struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}
type NoteExport struct {
	Format string            `json:"format"`
	Items  []ExportSelection `json:"items"`
}

var textURL = regexp.MustCompile(`(?i)https?://[^\s<>"）]+`)
var sensitiveQuery = regexp.MustCompile(`(?i)(?:[?&](?:q-signature|q-sign-algorithm|x-cos-security-token|x-amz-signature|signature|token)=|/invites?/[^/?#]+)`)

func sharedText(v string) string {
	return textURL.ReplaceAllStringFunc(v, func(link string) string {
		if sensitiveQuery.MatchString(link) {
			return "[受限链接已移除]"
		}
		return link
	})
}
func noteHeading(title, body string) string {
	if strings.TrimSpace(title) != "" {
		return sharedText(title)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	chars := []rune(sharedText(first))
	if len(chars) > 120 {
		return string(chars[:119]) + "…"
	}
	return string(chars)
}
func (s *Service) ShareNote(ctx context.Context, actor, id string, in ShareInput) (string, error) {
	if !uuidPattern.MatchString(in.ID) || !uuidPattern.MatchString(id) || in.Revision <= 0 {
		return "", ErrInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if _, err = q.LockOwner(ctx, actor); err != nil {
		return "", err
	}
	n, err := q.GetNote(ctx, roomdb.GetNoteParams{UserID: actor, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return "", noteMissing
	}
	if err != nil {
		return "", err
	}
	var target string
	switch in.Scope {
	case "user":
		targetKey := strings.TrimSpace(in.Target)
		if uuidPattern.MatchString(targetKey) {
			err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=? AND status='active'", targetKey).Scan(&target)
		} else {
			err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE username_normalized=? AND status='active'", strings.ToLower(targetKey)).Scan(&target)
		}
		if errors.Is(err, sql.ErrNoRows) || target == actor {
			return "", &Fault{"RECIPIENT_INVALID", "请选择其他有效用户", 400}
		}
		if err != nil {
			return "", err
		}
	case "room":
		if n.RoomID == "" || n.RoomID != in.Target {
			return "", ErrInput
		}
		target = n.RoomID
		r, err := q.LockRoom(ctx, target)
		if err != nil {
			return "", err
		}
		if r.Status != "active" {
			return "", ErrClosed
		}
		m, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: r.ID, UserID: actor})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if m.Status != "active" {
			return "", ErrDenied
		}
		limit, err := chatLimit(ctx, q, r.ID, actor)
		if err != nil {
			return "", err
		}
		if limit.Muted {
			return "", errMuted
		}
	default:
		return "", ErrInput
	}
	var prevAuthor, prevNote, prevScope, prevTarget string
	var revision int64
	var revoked bool
	err = tx.QueryRowContext(ctx, "SELECT author_id,note_id,scope,target_id,revision,revoked FROM note_shares WHERE id=?", in.ID).Scan(&prevAuthor, &prevNote, &prevScope, &prevTarget, &revision, &revoked)
	if err == nil {
		if actor != prevAuthor || id != prevNote || in.Scope != prevScope || target != prevTarget || in.Revision != revision {
			return "", ErrReused
		}
		if revoked {
			return "", noteMissing
		}
		return in.ID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if n.Revision != in.Revision {
		return "", noteConflict
	}
	var active bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM note_shares WHERE author_id=? AND note_id=? AND scope=? AND target_id=? AND revoked=FALSE)", actor, id, in.Scope, target).Scan(&active)
	if err != nil {
		return "", err
	}
	if active {
		return "", &Fault{"SHARE_EXISTS", "已经向该对象分享，请先撤回现有分享", 409}
	}
	position := n.PositionMs
	if n.PlaybackResourceID == "" {
		position = -1
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO note_shares(id,author_id,note_id,scope,target_id,revision,title,body,media_title,playback_resource_id,source_room,position_ms,created_at_ms)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, in.ID, actor, id, in.Scope, target, n.Revision, noteHeading(n.Title, n.Body), sharedText(n.Body), sharedText(n.MediaTitle), n.PlaybackResourceID, n.RoomID, position, time.Now().UnixMilli())
	if err != nil {
		return "", err
	}
	if err = s.finishShare(ctx, tx, actor, in.ID, in.Scope, target, "note.share"); err != nil {
		return "", err
	}
	return in.ID, nil
}
func (s *Service) RevokeNoteShare(ctx context.Context, actor, note, id string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.q.WithTx(tx).LockOwner(ctx, actor); err != nil {
		return err
	}
	var scope, target string
	err = tx.QueryRowContext(ctx, "SELECT scope,target_id FROM note_shares WHERE author_id=? AND note_id=? AND id=? AND revoked=FALSE", actor, note, id).Scan(&scope, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE note_shares SET revoked=TRUE,body='',title='',media_title='' WHERE id=?", id); err != nil {
		return err
	}
	return s.finishShare(ctx, tx, actor, id, scope, target, "note.revoke")
}

// finishShare records only scope metadata. Archived room timelines keep their final sequence.
func (s *Service) finishShare(ctx context.Context, tx *sql.Tx, actor, id, scope, target, action string) error {
	now := time.Now().UnixMilli()
	_, err := tx.ExecContext(ctx, "INSERT INTO operation_audit(actor,action,target,details,at_ms) VALUES(?,?,?,JSON_OBJECT('scope',?,'target_id',?),?)", actor, action, id, scope, target, now)
	if err != nil {
		return err
	}
	if scope == "room" {
		q := s.q.WithTx(tx)
		r, err := q.LockRoom(ctx, target)
		if err != nil {
			return err
		}
		if r.Status == "active" {
			if err = writeEvent(ctx, q, r.ID, actor, "note.shares.changed", r.LastSeq+1, now, nil); err != nil {
				return err
			}
			if err = q.AdvanceRoom(ctx, roomdb.AdvanceRoomParams{ID: r.ID, LastSeq: r.LastSeq + 1, UpdatedAtMs: now}); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if scope == "room" {
		s.live.notify(target)
	}
	return nil
}

const shareSelect = ` FROM note_shares s JOIN users a ON a.id=s.author_id AND a.status='active'
 LEFT JOIN rooms r ON s.scope='room' AND r.id=s.target_id
 LEFT JOIN users u ON s.scope='user' AND u.id=s.target_id
 WHERE s.revoked=FALSE `
const shareAudience = `((s.scope='user' AND s.target_id=?) OR (s.scope='room' AND EXISTS(SELECT 1 FROM room_members m WHERE m.room_id=s.target_id AND m.user_id=? AND m.status='active')))`
const shareLabels = `s.id,s.title,s.scope,COALESCE(r.name,u.nickname,''),a.nickname,s.created_at_ms,s.position_ms`

func (s *Service) NoteShares(ctx context.Context, actor, note, room, cursor string) ([]SharedNote, error) {
	list := []SharedNote{}
	query := "SELECT " + shareLabels + shareSelect
	args := []any{}
	switch {
	case note != "":
		query += " AND s.author_id=? AND s.note_id=?"
		args = append(args, actor, note)
	case room != "":
		query += " AND s.scope='room' AND s.target_id=? AND " + shareAudience
		args = append(args, room, actor, actor)
	default:
		query += " AND s.scope='user' AND s.target_id=?"
		args = append(args, actor)
	}
	query += " AND s.id>? ORDER BY s.id LIMIT 31"
	rows, err := s.db.QueryContext(ctx, query, append(args, cursor)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v SharedNote
		if err = rows.Scan(&v.ID, &v.Title, &v.Scope, &v.Target, &v.Author, &v.Created, &v.Position); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}
func (s *Service) ReadNoteShare(ctx context.Context, actor, id string) (SharedNote, error) {
	var v SharedNote
	err := s.db.QueryRowContext(ctx, "SELECT "+shareLabels+",s.body,s.media_title,s.playback_resource_id,CASE WHEN EXISTS(SELECT 1 FROM room_members m WHERE m.room_id=s.source_room AND m.user_id=? AND m.status='active') THEN s.source_room ELSE '' END"+shareSelect+" AND s.id=? AND (s.author_id=? OR "+shareAudience+")", actor, id, actor, actor, actor).Scan(&v.ID, &v.Title, &v.Scope, &v.Target, &v.Author, &v.Created, &v.Position, &v.Body, &v.Media, &v.PlaybackResourceID, &v.Room)
	if errors.Is(err, sql.ErrNoRows) {
		return v, noteMissing
	}
	return v, err
}
func (s *Service) ExportNotes(ctx context.Context, actor string, in NoteExport) (string, error) {
	if (in.Format != "md" && in.Format != "txt") || len(in.Items) == 0 || len(in.Items) > 100 {
		return "", &Fault{"EXPORT_SELECTION", "请选择 1 至 100 条笔记和有效格式", 400}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var out strings.Builder
	seen := map[string]bool{}
	for i, item := range in.Items {
		if !uuidPattern.MatchString(item.ID) || seen[item.ID] {
			return "", ErrInput
		}
		seen[item.ID] = true
		var title, body, media, resource string
		var revision, ms int64
		err = tx.QueryRowContext(ctx, "SELECT title,body,media_title,playback_resource_id,revision,position_ms FROM notes WHERE user_id=? AND id=?", actor, item.ID).Scan(&title, &body, &media, &resource, &revision, &ms)
		if errors.Is(err, sql.ErrNoRows) {
			return "", noteMissing
		}
		if err != nil {
			return "", err
		}
		if revision != item.Revision {
			return "", noteConflict
		}
		if i > 0 {
			out.WriteString("\n\n")
		}
		if in.Format == "md" {
			out.WriteString("## ")
		}
		out.WriteString(noteHeading(title, body) + "\n")
		if resource != "" && ms >= 0 {
			fmt.Fprintf(&out, "%s · %02d:%02d:%02d\n", sharedText(media), ms/3600000, ms/60000%60, ms/1000%60)
		}
		out.WriteString("\n" + sharedText(body) + "\n")
	}
	return out.String(), tx.Commit()
}
