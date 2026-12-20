// Package personal stores private learning activity and playback settings.
package personal

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrInput = errors.New("invalid personal setting")
var ErrConflict = errors.New("personal data changed")
var uuid = regexp.MustCompile("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$")

type Service struct{ db *sql.DB }

func New(db *sql.DB) *Service { return &Service{db} }

type Preferences struct {
	Volume   int   `json:"volume_percent"`
	Show     bool  `json:"show_annotations"`
	Notify   bool  `json:"message_notifications"`
	Revision int64 `json:"revision"`
}
type Change struct {
	Volume   *int   `json:"volume_percent"`
	Show     *bool  `json:"show_annotations"`
	Notify   *bool  `json:"message_notifications"`
	Revision *int64 `json:"revision"`
}

func (s *Service) Preferences(ctx context.Context, user string) (Preferences, error) {
	var p Preferences
	err := s.db.QueryRowContext(ctx, "SELECT volume_percent,show_annotations,message_notifications,revision FROM user_preferences WHERE user_id=?", user).Scan(&p.Volume, &p.Show, &p.Notify, &p.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{100, true, true, 0}, nil
	}
	return p, err
}
func (s *Service) Change(ctx context.Context, user string, c Change) (Preferences, error) {
	if c.Revision == nil || *c.Revision < 0 || (c.Volume == nil && c.Show == nil && c.Notify == nil) || c.Volume != nil && (*c.Volume < 0 || *c.Volume > 100) {
		return Preferences{}, ErrInput
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return Preferences{}, e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, "INSERT INTO user_preferences(user_id) VALUES(?) ON DUPLICATE KEY UPDATE user_id=VALUES(user_id)", user); e != nil {
		return Preferences{}, e
	}
	r, e := tx.ExecContext(ctx, `UPDATE user_preferences SET volume_percent=COALESCE(?,volume_percent),show_annotations=COALESCE(?,show_annotations),
 message_notifications=COALESCE(?,message_notifications),revision=revision+1 WHERE user_id=? AND revision=?`, c.Volume, c.Show, c.Notify, user, *c.Revision)
	if e != nil {
		return Preferences{}, e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return Preferences{}, e
	}
	if n != 1 {
		return Preferences{}, ErrConflict
	}
	var p Preferences
	e = tx.QueryRowContext(ctx, "SELECT volume_percent,show_annotations,message_notifications,revision FROM user_preferences WHERE user_id=?", user).Scan(&p.Volume, &p.Show, &p.Notify, &p.Revision)
	if e != nil {
		return p, e
	}
	return p, tx.Commit()
}

const directAccess = `a.deleted_at_ms IS NULL AND a.playback_blocked=0 AND a.peer_room_id IS NULL AND
 (a.owner_id=? OR a.publication_status='published' OR EXISTS(SELECT 1 FROM media_user_grants g WHERE g.asset_id=a.id AND g.user_id=?))`

const favoriteAccess = directAccess + " AND EXISTS(SELECT 1 FROM media_versions current WHERE current.asset_id=a.id AND current.lifecycle='active' AND current.blocked=0 AND current.status='ready')"

func (s *Service) Favorite(ctx context.Context, user, id string, method string) (bool, error) {
	if !uuid.MatchString(id) {
		return false, ErrInput
	}
	switch method {
	case "PUT":
		var allowed int
		if err := s.db.QueryRowContext(ctx, "SELECT 1 FROM media_assets a WHERE a.id=? AND "+favoriteAccess, id, user, user).Scan(&allowed); err != nil {
			return false, err
		}
		_, err := s.db.ExecContext(ctx, "INSERT INTO video_favorites(user_id,asset_id,created_at_ms) VALUES(?,?,?) ON DUPLICATE KEY UPDATE asset_id=VALUES(asset_id)", user, id, time.Now().UnixMilli())
		return true, err
	case "DELETE":
		_, err := s.db.ExecContext(ctx, "DELETE FROM video_favorites WHERE user_id=? AND asset_id=?", user, id)
		return false, err
	}
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM video_favorites WHERE user_id=? AND asset_id=?)", user, id).Scan(&exists)
	return exists, err
}

type Item struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	At                 int64  `json:"at_ms"`
	Source             string `json:"source,omitempty"`
	PlaybackResourceID string `json:"playback_resource_id,omitempty"`
	Room               string `json:"room_id,omitempty"`
	Position           int64  `json:"position_ms"`
	Peer               bool   `json:"peer,omitempty"`
}
type Page struct {
	Items []Item `json:"items"`
	Next  string `json:"next_cursor,omitempty"`
}

func cursor(input string) (int64, string, error) {
	if input == "" {
		return math.MaxInt64, "", nil
	}
	stamp, id, ok := strings.Cut(input, ".")
	ms, e := strconv.ParseInt(stamp, 10, 64)
	if !ok || e != nil || ms < 0 || !uuid.MatchString(id) {
		return 0, "", ErrInput
	}
	return ms, id, nil
}
func (s *Service) Favorites(ctx context.Context, user string, q url.Values) (Page, error) {
	at, id, e := cursor(q.Get("cursor"))
	if e != nil {
		return Page{}, e
	}
	rows, e := s.db.QueryContext(ctx, `SELECT f.asset_id,IF(`+favoriteAccess+`,a.title,''),f.created_at_ms FROM video_favorites f LEFT JOIN media_assets a ON a.id=f.asset_id
 WHERE f.user_id=? AND (f.created_at_ms,f.asset_id)<(?,?) ORDER BY f.created_at_ms DESC,f.asset_id DESC LIMIT 31`, user, user, user, at, id)
	if e != nil {
		return Page{}, e
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var i Item
		if e = rows.Scan(&i.ID, &i.Title, &i.At); e != nil {
			return Page{}, e
		}
		items = append(items, i)
	}
	return paginate(items), rows.Err()
}
func paginate(items []Item) Page {
	p := Page{Items: items}
	if len(items) > 30 {
		p.Items = items[:30]
		last := items[29]
		p.Next = strconv.FormatInt(last.At, 10) + "." + last.ID
	}
	return p
}

type Start struct {
	ID                 string `json:"id"`
	PlaybackResourceID string `json:"playback_resource_id"`
	VersionID          string `json:"version_id,omitempty"`
	Room               string `json:"room_id"`
	Source             string `json:"source"`
}
type Progress struct {
	Seq      int64 `json:"seq"`
	Position int64 `json:"position_ms"`
}

func resourceAccess(user, room string) string {
	return `(r.status IN ('ready','degraded') AND (
  (r.kind='external' AND r.visibility='public' AND r.rights_status='verified')
  OR (r.kind='upload' AND v.status='ready' AND v.blocked=0 AND v.lifecycle IN ('active','history')
      AND a.deleted_at_ms IS NULL AND a.playback_blocked=0 AND a.peer_room_id IS NULL
      AND ((a.publication_status='published' AND (v.lifecycle='active' OR v.was_public))
        OR a.owner_id=` + user + `
        OR EXISTS(SELECT 1 FROM media_user_grants ug WHERE ug.asset_id=a.id AND ug.user_id=` + user + `)
        OR (` + room + `<>'' AND EXISTS(SELECT 1 FROM media_room_grants rg WHERE rg.asset_id=a.id AND rg.room_id=` + room + `)
          AND EXISTS(SELECT 1 FROM rooms rm JOIN room_members m ON m.room_id=rm.id AND m.user_id=` + user + ` AND m.status='active'
            WHERE rm.id=` + room + ` AND (rm.playback_resource_id=r.id OR EXISTS(SELECT 1 FROM room_media_history rh WHERE rh.room_id=rm.id AND rh.playback_resource_id=r.id))))))
  OR (r.kind='peer' AND v.status='ready' AND a.peer_room_id IS NOT NULL
      AND ` + room + `<>'' AND EXISTS(SELECT 1 FROM rooms pr JOIN room_members m ON m.room_id=pr.id AND m.user_id=` + user + ` AND m.status='active'
          WHERE pr.id=` + room + ` AND pr.id=a.peer_room_id
            AND (pr.playback_resource_id=r.id OR EXISTS(SELECT 1 FROM room_media_history rh WHERE rh.room_id=pr.id AND rh.playback_resource_id=r.id))))
))`
}

func (s *Service) Start(ctx context.Context, user string, in Start) error {
	if in.PlaybackResourceID == "" {
		in.PlaybackResourceID = in.VersionID
	} else if in.VersionID != "" && in.VersionID != in.PlaybackResourceID {
		return ErrInput
	}
	if !uuid.MatchString(in.ID) || !uuid.MatchString(in.PlaybackResourceID) || in.Room != "" && !uuid.MatchString(in.Room) {
		return ErrInput
	}
	switch in.Source {
	case "video":
		if in.Room != "" {
			return ErrInput
		}
	case "live", "archive", "note", "review":
		if in.Source != "review" && in.Room == "" {
			return ErrInput
		}
	default:
		return ErrInput
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var ok int
	e = tx.QueryRowContext(ctx, `SELECT 1 FROM playback_resources r
 LEFT JOIN media_versions v ON v.playback_resource_id=r.id
 LEFT JOIN media_assets a ON a.id=v.asset_id
 CROSS JOIN (SELECT ? AS uid, ? AS rid) sc
 WHERE r.id=? AND `+resourceAccess("sc.uid", "sc.rid"), user, in.Room, in.PlaybackResourceID).Scan(&ok)
	if e != nil {
		return e
	}
	if in.Source == "live" || in.Source == "archive" {
		status := "active"
		if in.Source == "archive" {
			status = "ended"
		}
		e = tx.QueryRowContext(ctx, `SELECT 1 FROM rooms r JOIN room_members m ON m.room_id=r.id AND m.user_id=? AND m.status='active'
 WHERE r.id=? AND r.status=? AND (
   (?='live' AND r.playback_resource_id=?)
   OR (?='archive' AND EXISTS(SELECT 1 FROM room_media_history h WHERE h.room_id=r.id AND h.playback_resource_id=?))
 )`, user, in.Room, status, in.Source, in.PlaybackResourceID, in.Source, in.PlaybackResourceID).Scan(&ok)
		if e != nil {
			return e
		}
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO study_visits(id,user_id,playback_resource_id,room_id,source,last_seen_ms) VALUES(?,?,?,?,?,?) ON DUPLICATE KEY UPDATE id=VALUES(id)`, in.ID, user, in.PlaybackResourceID, in.Room, in.Source, time.Now().UnixMilli())
	if e != nil {
		return e
	}
	e = tx.QueryRowContext(ctx, "SELECT 1 FROM study_visits WHERE id=? AND user_id=? AND playback_resource_id=? AND room_id=? AND source=?", in.ID, user, in.PlaybackResourceID, in.Room, in.Source).Scan(&ok)
	if errors.Is(e, sql.ErrNoRows) {
		return ErrConflict
	}
	if e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Service) Progress(ctx context.Context, user, id string, p Progress) error {
	if p.Seq < 1 || p.Position < 0 || !uuid.MatchString(id) {
		return ErrInput
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var seq, position int64
	var source, resource, room string
	e = tx.QueryRowContext(ctx, "SELECT seq,position_ms,source,playback_resource_id,room_id FROM study_visits WHERE user_id=? AND id=? FOR UPDATE", user, id).Scan(&seq, &position, &source, &resource, &room)
	if e != nil {
		return e
	}
	var duration int64
	e = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(r.duration_ms,0),v.duration_ms,0) FROM playback_resources r
 LEFT JOIN media_versions v ON v.playback_resource_id=r.id
 LEFT JOIN media_assets a ON a.id=v.asset_id
 CROSS JOIN (SELECT ? AS uid, ? AS rid) sc
 WHERE r.id=? AND `+resourceAccess("sc.uid", "sc.rid"), user, room, resource).Scan(&duration)
	if e != nil {
		return e
	}
	if p.Seq <= seq {
		return tx.Commit()
	}
	if source == "live" {
		p.Position = 0
	}
	if duration > 0 {
		p.Position = min(duration, p.Position)
	}
	_, e = tx.ExecContext(ctx, "UPDATE study_visits SET seq=?,position_ms=?,last_seen_ms=? WHERE user_id=? AND id=?", p.Seq, p.Position, time.Now().UnixMilli(), user, id)
	if e != nil {
		return e
	}
	return tx.Commit()
}

// History uses the newest personal playback instance for each resource's resume position.
// Late updates from an older instance therefore never take over the resume point.
func (s *Service) History(ctx context.Context, user, one string, q url.Values) (Page, error) {
	at, id, e := cursor(q.Get("cursor"))
	if e != nil {
		return Page{}, e
	}
	bounds := [2]int64{0, math.MaxInt64}
	for i, k := range []string{"from_ms", "to_ms"} {
		if raw := q.Get(k); raw != "" {
			bounds[i], e = strconv.ParseInt(raw, 10, 64)
			if e != nil || bounds[i] < 0 {
				return Page{}, ErrInput
			}
		}
	}
	term := strings.TrimSpace(q.Get("q"))
	if bounds[0] >= bounds[1] || utf8.RuneCountInString(term) > 200 {
		return Page{}, ErrInput
	}
	rows, e := s.db.QueryContext(ctx, `SELECT id,IF(allowed,title,''),last_seen_ms,source,IF(allowed,playback_resource_id,''),IF(allowed,room_id,''),IF(allowed,resume_pos,0),IF(allowed,peer,FALSE) FROM (
 SELECT h.*,COALESCE(NULLIF(a.title,''),r.title,'') AS title,a.peer_room_id IS NOT NULL AS peer,(`+resourceAccess("h.user_id", "h.room_id")+`) AS allowed,
 COALESCE((SELECT p.position_ms FROM study_visits p WHERE p.user_id=h.user_id AND p.playback_resource_id=h.playback_resource_id AND p.source<>'live' AND p.seq>0 ORDER BY p.visit_order DESC LIMIT 1),0) AS resume_pos
 FROM study_visits h JOIN playback_resources r ON r.id=h.playback_resource_id LEFT JOIN media_versions v ON v.playback_resource_id=r.id LEFT JOIN media_assets a ON a.id=v.asset_id
 WHERE h.user_id=? AND (?='' OR h.id=?) AND h.last_seen_ms>=? AND h.last_seen_ms<? AND (h.last_seen_ms,h.id)<(?,?)
 ) records WHERE (?='' OR (allowed AND LOCATE(?,title)>0)) ORDER BY last_seen_ms DESC,id DESC LIMIT 31`, user, one, one, bounds[0], bounds[1], at, id, term, term)
	if e != nil {
		return Page{}, e
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var i Item
		if e = rows.Scan(&i.ID, &i.Title, &i.At, &i.Source, &i.PlaybackResourceID, &i.Room, &i.Position, &i.Peer); e != nil {
			return Page{}, e
		}
		items = append(items, i)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if one != "" && len(items) == 0 {
		return Page{}, sql.ErrNoRows
	}
	return paginate(items), nil
}
