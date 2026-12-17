package operations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var identifier = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

type Report struct {
	Position  int64  `json:"position_ms"`
	Sequence  int64  `json:"event_seq"`
	Operation string `json:"operation_id"`
	Kind      string `json:"kind"`
	Target    string `json:"target_id"`
	Version   string `json:"version_id"`
	Reason    string `json:"reason"`
	Detail    string `json:"detail"`
}

func (s *Service) Report(ctx context.Context, user string, in Report) (string, error) {
	in.Detail = strings.TrimSpace(in.Detail)
	if in.Position < 0 || in.Sequence < 0 || !identifier.MatchString(in.Operation) || !identifier.MatchString(in.Target) || !validText(in.Detail, 1000) {
		return "", ErrInput
	}
	switch in.Reason {
	case "rights", "abuse", "unsafe", "other":
	default:
		return "", ErrInput
	}
	var id string
	err := s.write(ctx, func(tx *sql.Tx) error {
		var title string
		if e := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=? AND status='active' FOR UPDATE", user).Scan(&title); e != nil {
			return e
		}
		var prev Report
		e := tx.QueryRowContext(ctx, "SELECT id,kind,target_id,version_id,reason,detail,position_ms,event_seq FROM reports WHERE reporter=? AND operation_id=?", user, in.Operation).Scan(&id, &prev.Kind, &prev.Target, &prev.Version, &prev.Reason, &prev.Detail, &prev.Position, &prev.Sequence)
		if e == nil {
			prev.Operation = in.Operation
			if in != prev {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		now := time.Now().UnixMilli()
		var count int
		if e = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM reports WHERE reporter=? AND created_at_ms>?", user, now-3600000).Scan(&count); e != nil {
			return e
		}
		if count >= 12 {
			return ErrRate
		}
		switch in.Kind {
		case "room":
			if in.Version != "" || in.Position != 0 {
				return ErrInput
			}
			e = tx.QueryRowContext(ctx, "SELECT r.name FROM rooms r JOIN room_members m ON m.room_id=r.id WHERE r.id=? AND m.user_id=? AND m.status='active' AND (?=0 OR EXISTS(SELECT 1 FROM room_events e WHERE e.room_id=r.id AND e.seq=?))", in.Target, user, in.Sequence, in.Sequence).Scan(&title)
		case "asset":
			if in.Sequence != 0 || !identifier.MatchString(in.Version) {
				return ErrInput
			}
			e = tx.QueryRowContext(ctx, "SELECT a.title FROM media_assets a JOIN media_versions v ON v.asset_id=a.id WHERE a.id=? AND v.id=? AND v.duration_ms>=? AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL AND (a.owner_id=? OR (v.status='ready' AND NOT a.playback_blocked AND NOT v.blocked AND v.lifecycle IN ('active','history') AND ((a.publication_status='published' AND (v.lifecycle='active' OR v.was_public)) OR EXISTS(SELECT 1 FROM media_user_grants g WHERE g.asset_id=a.id AND g.user_id=?))))", in.Target, in.Version, in.Position, user, user).Scan(&title)
		default:
			return ErrInput
		}
		if e != nil {
			return e
		}
		id = uuid()
		_, e = tx.ExecContext(ctx, "INSERT INTO reports(id,reporter,operation_id,kind,target_id,version_id,title,reason,detail,created_at_ms,position_ms,event_seq) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", id, user, in.Operation, in.Kind, in.Target, in.Version, title, in.Reason, in.Detail, now, in.Position, in.Sequence)
		return e
	})
	return id, err
}

func parseReportFilters(staff bool, rawReason, rawAssignee string) (string, string, error) {
	reason := strings.TrimSpace(rawReason)
	assignee := strings.TrimSpace(rawAssignee)
	if !staff {
		if reason != "" || assignee != "" {
			return "", "", ErrInput
		}
		return "", "", nil
	}
	switch reason {
	case "", "rights", "abuse", "unsafe", "other":
	default:
		return "", "", ErrInput
	}
	if assignee != "" && assignee != "none" && !identifier.MatchString(assignee) {
		return "", "", ErrInput
	}
	return reason, assignee, nil
}

func (s *Service) reportRows(ctx context.Context, user string, staff bool, id string, q url.Values, limit int) ([]Record, error) {
	status, kind := q.Get("status"), q.Get("kind")
	reason, assignee, err := parseReportFilters(staff, q.Get("reason"), q.Get("assignee"))
	if err != nil {
		return nil, err
	}
	before := int64(math.MaxInt64)
	cursorID := ""
	if cursor := q.Get("cursor"); cursor != "" {
		stamp, key, ok := strings.Cut(cursor, ".")
		if !ok || !identifier.MatchString(key) {
			return nil, ErrInput
		}
		before, err = strconv.ParseInt(stamp, 10, 64)
		if err != nil || before < 0 {
			return nil, ErrInput
		}
		cursorID = key
	}
	from, to := int64(0), int64(math.MaxInt64)
	if q.Get("from_ms") != "" {
		from, err = strconv.ParseInt(q.Get("from_ms"), 10, 64)
		if err != nil || from < 0 {
			return nil, ErrInput
		}
	}
	if q.Get("to_ms") != "" {
		to, err = strconv.ParseInt(q.Get("to_ms"), 10, 64)
		if err != nil || to <= from {
			return nil, ErrInput
		}
	}
	columns := "id,kind,title,reason,status,outcome,created_at_ms,closed_at_ms,revision"
	if staff {
		columns += ",detail,assignee,target_id,version_id,position_ms,event_seq"
	}
	clauses := []string{"(? OR reporter=?)", "(?='' OR status=?)", "(?='' OR kind=?)", "(?='' OR id=?)", "created_at_ms>=?", "created_at_ms<?", "(created_at_ms,id)<(?,?)"}
	args := []any{staff, user, status, status, kind, kind, id, id, from, to, before, cursorID}
	if reason != "" {
		clauses = append(clauses, "reason=?")
		args = append(args, reason)
	}
	if assignee == "none" {
		clauses = append(clauses, "assignee=''")
	} else if assignee != "" {
		clauses = append(clauses, "assignee=?")
		args = append(args, assignee)
	}
	return list(ctx, s.db, fmt.Sprintf("SELECT %s FROM reports WHERE %s ORDER BY created_at_ms DESC,id DESC LIMIT %d", columns, strings.Join(clauses, " AND "), limit), args...)
}

func (s *Service) Reports(ctx context.Context, user string, staff bool, id string, q url.Values) ([]Record, error) {
	return s.reportRows(ctx, user, staff, id, q, 50)
}

type ReportPage struct {
	Items      []Record `json:"items"`
	NextCursor string   `json:"next_cursor"`
}

func (s *Service) AdminReports(ctx context.Context, user, id string, q url.Values) (ReportPage, error) {
	items, err := s.reportRows(ctx, user, true, id, q, 51)
	if err != nil {
		return ReportPage{}, err
	}
	page := ReportPage{Items: items}
	if len(items) > 50 {
		page.Items = items[:50]
		last := page.Items[len(page.Items)-1]
		stamp, ok := last["created_at_ms"].(int64)
		cursorID, idOK := last["id"].(string)
		if !ok || !idOK {
			return ReportPage{}, errors.New("invalid report cursor fields")
		}
		page.NextCursor = fmt.Sprintf("%d.%s", stamp, cursorID)
	}
	return page, nil
}

func (s *Service) ReportHistory(ctx context.Context, id string, staff bool) ([]Record, error) {
	fields := "id,action,at_ms"
	filter := " AND action IN ('report.claim','report.resolve','report.dismiss','report.block','report.takedown','report.ended','report.duplicate')"
	if staff {
		fields += ",actor,COALESCE(JSON_UNQUOTE(JSON_EXTRACT(details,'$.note')),'') note"
		filter = ""
	}
	return list(ctx, s.db, "SELECT "+fields+" FROM operation_audit WHERE target=? AND action LIKE 'report.%'"+filter+" ORDER BY id", id)
}

type Decision struct {
	Revision int64  `json:"revision"`
	Action   string `json:"action"`
	Note     string `json:"note"`
	Outcome  string `json:"outcome"`
	Target   string `json:"target"`
}
type EndRoom func(context.Context, string, string, string, string) error

func (s *Service) Decide(ctx context.Context, user, role, id string, in Decision, end EndRoom) (string, error) {
	var target, kind, version, status, assignee string
	var revision int64
	if utf8.RuneCountInString(in.Note) > 500 || utf8.RuneCountInString(in.Outcome) > 500 {
		return "", ErrInput
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if e := tx.QueryRowContext(ctx, "SELECT target_id,version_id,kind,status,assignee,revision FROM reports WHERE id=? FOR UPDATE", id).Scan(&target, &version, &kind, &status, &assignee, &revision); e != nil {
			return e
		}
		if status == "ending" && in.Action == "end" && assignee == user && role == "admin" && end != nil {
			return tx.QueryRowContext(ctx, "SELECT JSON_UNQUOTE(JSON_EXTRACT(details,'$.note')),JSON_UNQUOTE(JSON_EXTRACT(details,'$.outcome')) FROM operation_audit WHERE target=? AND action='report.end' ORDER BY id LIMIT 1", id).Scan(&in.Note, &in.Outcome)
		}
		if revision != in.Revision {
			return ErrConflict
		}
		beforeStatus, beforeAssignee := status, assignee
		if in.Action == "claim" {
			if status != "open" {
				return ErrConflict
			}
			assignee = user
			status = "processing"
		} else {
			if assignee != user || status != "processing" && !(status == "ending" && in.Action == "end") {
				return ErrConflict
			}
			switch in.Action {
			case "transfer":
				var r string
				if e := tx.QueryRowContext(ctx, "SELECT role FROM users WHERE id=? AND status='active' AND role IN ('admin','operator')", in.Target).Scan(&r); e != nil {
					return e
				}
				assignee = in.Target
			case "duplicate":
				if in.Target == id || !validText(in.Outcome, 500) {
					return ErrInput
				}
				var exists int
				if e := tx.QueryRowContext(ctx, "SELECT 1 FROM reports WHERE id=? AND kind=? AND target_id=? AND version_id=?", in.Target, kind, target, version).Scan(&exists); e != nil {
					return e
				}
				status = "closed"
			case "resolve", "dismiss", "block", "takedown", "end":
				if !validText(in.Outcome, 500) {
					return ErrInput
				}
				status = "closed"
				if in.Action == "dismiss" {
					status = "dismissed"
				}
				if in.Action == "block" || in.Action == "takedown" {
					if kind != "asset" || !validText(in.Note, 500) {
						return ErrInput
					}
					var current string
					if e := tx.QueryRowContext(ctx, "SELECT publication_status FROM media_assets WHERE id=? AND deleted_at_ms IS NULL FOR UPDATE", target).Scan(&current); e != nil {
						return e
					}
					if in.Action == "block" {
						_, e := tx.ExecContext(ctx, "UPDATE media_versions SET blocked=1 WHERE asset_id=? AND id=?", target, version)
						if e != nil {
							return e
						}

						if _, e = tx.ExecContext(ctx, "UPDATE media_assets SET revision=revision+1 WHERE id=?", target); e != nil {
							return e
						}
					} else {
						if _, e := tx.ExecContext(ctx, "UPDATE media_versions SET lifecycle='candidate' WHERE asset_id=? AND lifecycle='pending'", target); e != nil {
							return e
						}
						if current != "published" {
							return ErrConflict
						}
						if _, e := tx.ExecContext(ctx, "UPDATE media_assets SET publication_status='offline',playback_blocked=1,published_version_id=NULL,revision=revision+1 WHERE id=?", target); e != nil {
							return e
						}
					}
				}
				if in.Action == "end" {
					if role != "admin" || kind != "room" || end == nil || !validText(in.Note, 500) {
						return ErrInput
					}
					status = "ending"
				}
			default:
				return ErrInput
			}
		}
		reason := strings.TrimSpace(in.Note)
		if reason == "" {
			reason = strings.TrimSpace(in.Outcome)
		}
		if e := writeAudit(ctx, tx, user, "report."+in.Action, id, in, auditMeta{
			ActorRole: role, TargetType: "report", TargetID: id, Reason: reason, Result: "success",
			Before: map[string]any{"status": beforeStatus, "assignee": beforeAssignee, "revision": revision},
			After:  map[string]any{"status": status, "assignee": assignee, "revision": revision + 1},
		}); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, "UPDATE reports SET status=?,assignee=?,outcome=IF(? IN ('closed','dismissed'),?,outcome),closed_at_ms=IF(? IN ('closed','dismissed'),?,NULL),revision=revision+1 WHERE id=?", status, assignee, status, in.Outcome, status, time.Now().UnixMilli(), id)
		return e
	})
	if err == nil && status == "ending" {
		if err = end(ctx, target, user, id, in.Note); err == nil {
			err = s.write(ctx, func(tx *sql.Tx) error {
				if result, e := tx.ExecContext(ctx, "UPDATE reports SET status='closed',outcome=?,closed_at_ms=?,revision=revision+1 WHERE id=? AND status='ending'", in.Outcome, time.Now().UnixMilli(), id); e != nil {
					return e
				} else if n, e := result.RowsAffected(); e != nil || n == 0 {
					return e
				}
				return writeAudit(ctx, tx, user, "report.ended", id, in.Outcome, auditMeta{
					ActorRole: role, TargetType: "report", TargetID: id, Reason: in.Outcome, Result: "success",
					Before: map[string]any{"status": "ending"},
					After:  map[string]any{"status": "closed", "outcome": in.Outcome},
				})
			})
		}
	}
	if kind != "asset" {
		target = ""
	}
	return target, err
}
