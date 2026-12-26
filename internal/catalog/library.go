package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
)

type Viewer struct{ ID, Role string }

func (v Viewer) Moderator() bool { return v.Role == "admin" || v.Role == "operator" }

type Filter struct {
	Scope, Keyword, Category, PickerRoom string
	Page                                 int
	Review                               bool
}
type CatalogItem struct {
	Video
	Provider     string `json:"provider"`
	RightsSource string `json:"rights_source,omitempty"`
	CreatedAtMS  int64  `json:"created_at_ms,omitempty"`
}
type Page struct {
	Items []CatalogItem `json:"items"`
	More  bool          `json:"more"`
}

const pageSize = 24

func (s *Service) Browse(ctx context.Context, v Viewer, f Filter) (Page, error) {
	if f.Page < 1 || f.Page > 100000 || utf8.RuneCountInString(f.Keyword) > 256 || utf8.RuneCountInString(f.Category) > 64 {
		return Page{}, ErrInput
	}
	if f.Review && !v.Moderator() {
		return Page{}, sql.ErrNoRows
	}
	switch f.Scope {
	case "all", "public":
	case "private":
		if v.ID == "" {
			return Page{}, sql.ErrNoRows
		}
	case "pending", "published", "offline", "rejected", "failed":
		if !f.Review {
			return Page{}, ErrInput
		}
	default:
		return Page{}, ErrInput
	}
	rows, err := s.q.BrowseCatalog(ctx, catalogdb.BrowseCatalogParams{
		Viewer: v.ID, PickerRoom: f.PickerRoom, Moderation: f.Review, SingleItem: false, Scope: f.Scope,
		Keyword: strings.TrimSpace(f.Keyword), CategoryFilter: strings.TrimSpace(f.Category),
		Limit: pageSize + 1, Offset: int32((f.Page - 1) * pageSize),
	})
	if err != nil {
		return Page{}, err
	}
	page := Page{Items: make([]CatalogItem, 0, min(len(rows), pageSize)), More: len(rows) > pageSize}
	for _, r := range rows[:min(len(rows), pageSize)] {
		page.Items = append(page.Items, catalogItem(r))
	}
	return page, nil
}

func catalogItem(r catalogdb.BrowseCatalogRow) CatalogItem {
	if r.Curated {
		r.Category = r.CatalogCategory
		r.Tags = r.CatalogTags
	}
	return CatalogItem{
		Video: Video{
			Metadata: Metadata{Title: r.Title, Category: r.Category, Description: r.Description, Tags: r.Tags},
			ID:       r.ID, VersionID: r.VersionID, PlaybackResourceID: r.PlaybackResourceID, Status: r.Status, DurationMS: r.DurationMs, Size: r.SizeBytes,
			HasCover: r.CoverObjectKey != "", Publication: r.PublicationStatus, Blocked: r.PlaybackBlocked || r.VersionBlocked, Revision: r.Revision,
		},
		Provider: r.Provider, RightsSource: r.RightsSource, CreatedAtMS: r.CreatedAtMs,
	}
}

func (s *Service) accessible(ctx context.Context, v Viewer, asset, version string, review bool) (catalogdb.BrowseCatalogRow, error) {
	if (asset == "" && version == "") || (review && !v.Moderator()) {
		return catalogdb.BrowseCatalogRow{}, sql.ErrNoRows
	}
	rows, err := s.q.BrowseCatalog(ctx, catalogdb.BrowseCatalogParams{
		Viewer: v.ID, Moderation: review, SingleItem: true, Scope: "all",
		AssetFilter: asset, VersionFilter: version, Limit: 1,
	})
	if err != nil {
		return catalogdb.BrowseCatalogRow{}, err
	}
	if len(rows) == 0 {
		return catalogdb.BrowseCatalogRow{}, sql.ErrNoRows
	}
	return rows[0], nil
}

func (s *Service) Detail(ctx context.Context, v Viewer, id string, review bool) (CatalogItem, error) {
	r, e := s.accessible(ctx, v, id, "", review)
	return catalogItem(r), e
}

func (s *Service) ReadMedia(ctx context.Context, v Viewer, id string, cover, review bool) (string, error) {
	var asset, version string
	if cover {
		asset = id
	} else {
		if v.ID == "" {
			return "", sql.ErrNoRows
		}
		version = id
	}
	r, err := s.accessible(ctx, v, asset, version, review)
	if err != nil {
		return "", err
	}
	if cover {
		if r.CoverObjectKey == "" {
			return "", sql.ErrNoRows
		}
		return s.store.ReadURL(ctx, r.CoverObjectKey)
	}
	if r.Status != "ready" || (r.PlaybackBlocked && !(review && r.PublicationStatus == "pending")) {
		return "", ErrState
	}
	return s.store.ReadURL(ctx, r.ObjectKey)
}

// ReadPlaybackResource resolves the uploaded version bound to a playback resource.
func (s *Service) ReadPlaybackResource(ctx context.Context, v Viewer, resourceID string, review bool) (string, error) {
	var versionID string
	if err := s.db.QueryRowContext(ctx, "SELECT id FROM media_versions WHERE playback_resource_id=?", resourceID).Scan(&versionID); err != nil {
		return "", err
	}
	return s.ReadMedia(ctx, v, versionID, false, review)
}

type Command struct {
	Revision int64  `json:"revision"`
	Note     string `json:"note"`
	Target   string `json:"target"`
}
type editOperation func(*sql.Tx, *catalogdb.Queries, catalogdb.LockMediaRow) error

func (s *Service) change(ctx context.Context, id string, op editOperation) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	row, err := q.LockMedia(ctx, id)
	if err != nil {
		return err
	}
	if err = op(tx, q, row); err != nil {
		return err
	}
	return tx.Commit()
}

func recordAudit(ctx context.Context, tx *sql.Tx, actor, actorRole, action, targetType, targetID, reason, requestID, result string, details, before, after any) error {
	detailJSON, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var beforeJSON, afterJSON any
	if before != nil {
		encoded, err := json.Marshal(before)
		if err != nil {
			return err
		}
		beforeJSON = string(encoded)
	}
	if after != nil {
		encoded, err := json.Marshal(after)
		if err != nil {
			return err
		}
		afterJSON = string(encoded)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO operation_audit(actor,actor_role,action,target,target_type,target_id,reason,request_id,result,details,before_json,after_json,at_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
		actor, actorRole, action, targetID, targetType, targetID, reason, requestID, result, string(detailJSON), beforeJSON, afterJSON, time.Now().UnixMilli())
	return err
}

func recordEvent(ctx context.Context, q *catalogdb.Queries, a catalogdb.LockMediaRow, actor, action, target, note string) error {
	return q.RecordMediaEvent(ctx, catalogdb.RecordMediaEventParams{
		AssetID: a.ID, VersionID: a.VersionID, ActorID: actor, Action: action,
		TargetUserID: sql.NullString{String: target, Valid: target != ""}, Note: note, CreatedAtMs: time.Now().UnixMilli(),
	})
}

func updateStatus(ctx context.Context, q *catalogdb.Queries, a catalogdb.LockMediaRow, status, source string, blocked bool) error {
	if status != "published" && a.PublicationStatus == "published" {
		if err := q.WithdrawVersionReview(ctx, a.ID); err != nil {
			return err
		}
	}
	if status == "published" {
		if err := q.MarkPublicVersion(ctx, a.VersionID); err != nil {
			return err
		}
	}
	return q.UpdatePublication(ctx, catalogdb.UpdatePublicationParams{ID: a.ID, PublicationStatus: status, Submitting: source != "", Source: source, PlaybackBlocked: blocked})
}

func (s *Service) Apply(ctx context.Context, v Viewer, id, action string, c Command) error {
	return s.change(ctx, id, func(tx *sql.Tx, q *catalogdb.Queries, a catalogdb.LockMediaRow) error {
		moderate := action == "publish" || action == "reject" || action == "takedown"
		adminDelete := action == "delete" && a.OwnerID != v.ID
		if (moderate && !v.Moderator()) || (!moderate && !adminDelete && a.OwnerID != v.ID) {
			return sql.ErrNoRows
		}
		if adminDelete && (!v.Moderator() || a.Status != "failed") {
			return sql.ErrNoRows
		}
		if a.Revision != c.Revision {
			return ErrState
		}
		c.Note = strings.TrimSpace(c.Note)
		if utf8.RuneCountInString(c.Note) > 500 {
			return ErrInput
		}
		if adminDelete && c.Note == "" {
			return ErrInput
		}
		beforeStatus, beforeBlocked := a.PublicationStatus, a.PlaybackBlocked
		status, blocked := a.PublicationStatus, a.PlaybackBlocked
		var source, target string
		switch action {
		case "submit":
			if a.Status != "ready" || status == "published" || status == "pending" {
				return ErrState
			}
			if c.Note == "" {
				return ErrInput
			}
			source = c.Note
			status = "pending"
		case "withdraw":
			if status != "pending" && status != "published" {
				return ErrState
			}
			status = "private"
			if blocked {
				status = "offline"
			}
		case "publish", "reject":
			if status != "pending" || a.Status != "ready" {
				return ErrState
			}
			if action == "publish" {
				status = "published"
				blocked = false
			} else {
				if c.Note == "" {
					return ErrInput
				}
				status = "rejected"
			}
		case "takedown":
			if status != "published" {
				return ErrState
			}
			if c.Note == "" {
				return ErrInput
			}
			status = "offline"
			blocked = true
		case "grant_room", "revoke_room":
			if action == "grant_room" && (blocked || status == "published" || a.Status != "ready") {
				return ErrState
			}
			now := time.Now().UnixMilli()
			var n int64
			var err error
			if action == "grant_room" {
				n, err = q.GrantRoom(ctx, catalogdb.GrantRoomParams{Actor: v.ID, NowMs: now, RoomID: c.Target, AssetID: id})
			} else {
				n, err = q.RevokeRoom(ctx, catalogdb.RevokeRoomParams{RoomID: c.Target, AssetID: id})
			}
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrInput
			}
			if err = updateStatus(ctx, q, a, status, "", blocked); err != nil {
				return err
			}
			return q.RecordRoomGrant(ctx, catalogdb.RecordRoomGrantParams{AssetID: id, VersionID: a.VersionID, ActorID: v.ID, Action: action, TargetRoomID: sql.NullString{String: c.Target, Valid: true}, CreatedAtMs: now})
		case "grant":
			if blocked || status == "published" || a.Status != "ready" {
				return ErrState
			}
			recipient, err := q.FindRecipient(ctx, catalogdb.FindRecipientParams{Identifier: c.Target})
			if err != nil {
				return err
			}
			if recipient.ID != c.Target || recipient.ID == v.ID {
				return ErrInput
			}
			target = recipient.ID
			grants, err := q.AssetGrants(ctx, id)
			if err != nil {
				return err
			}
			for _, g := range grants {
				if g.ID == target {
					return nil
				}
			}
			if err = q.GrantViewer(ctx, catalogdb.GrantViewerParams{AssetID: id, UserID: target, GrantedAtMs: time.Now().UnixMilli()}); err != nil {
				return err
			}
		case "revoke":
			n, err := q.RevokeViewer(ctx, catalogdb.RevokeViewerParams{AssetID: id, UserID: c.Target})
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			target = c.Target
		case "delete":
			if err := q.ClearRoomGrants(ctx, id); err != nil {
				return err
			}
			if err := q.ClearGrants(ctx, id); err != nil {
				return err
			}
			if err := q.DeleteAsset(ctx, catalogdb.DeleteAssetParams{ID: id, DeletedAtMs: sql.NullInt64{Int64: time.Now().UnixMilli(), Valid: true}}); err != nil {
				return err
			}
		default:
			return ErrInput
		}
		if action != "delete" {
			if err := updateStatus(ctx, q, a, status, source, blocked); err != nil {
				return err
			}
		}
		if err := recordEvent(ctx, q, a, v.ID, action, target, c.Note); err != nil {
			return err
		}
		switch action {
		case "publish":
			if err := setResourceStatus(ctx, tx, a.VersionID, "ready"); err != nil {
				return err
			}
		case "takedown":
			if err := setResourceStatus(ctx, tx, a.VersionID, "blocked"); err != nil {
				return err
			}
		case "delete":
			if _, err := tx.ExecContext(ctx, `UPDATE playback_resources r
				JOIN media_versions v ON v.playback_resource_id=r.id
				SET r.status='unavailable',r.revision=r.revision+1,r.updated_at_ms=?
				WHERE v.asset_id=? AND r.status<>'unavailable'`, time.Now().UnixMilli(), id); err != nil {
				return err
			}
		}
		if moderate || adminDelete {
			before := map[string]any{"publication_status": beforeStatus, "playback_blocked": beforeBlocked, "revision": a.Revision, "version_id": a.VersionID}
			after := map[string]any{"publication_status": status, "playback_blocked": blocked, "revision": a.Revision + 1, "version_id": a.VersionID}
			details := map[string]any{"note": c.Note, "version_id": a.VersionID, "publication_status": status}
			if adminDelete {
				before["deleted"] = false
				after["deleted"] = true
				details["failure_cleanup"] = true
			}
			return recordAudit(ctx, tx, v.ID, v.Role, "content."+action, "media_asset", id, c.Note, "", "success", details, before, after)
		}
		return nil
	})
}

func setResourceStatus(ctx context.Context, tx *sql.Tx, versionID, status string) error {
	_, err := tx.ExecContext(ctx, `UPDATE playback_resources r
		JOIN media_versions v ON v.playback_resource_id=r.id
		SET r.status=?,r.revision=r.revision+1,r.updated_at_ms=?
		WHERE v.id=? AND r.status<>?`, status, time.Now().UnixMilli(), versionID, status)
	return err
}

type Person struct {
	ID       string `json:"id"`
	Nickname string `json:"nickname"`
}
type Event struct {
	ID     int64  `json:"id"`
	Action string `json:"action"`
	Note   string `json:"note"`
	Actor  string `json:"actor"`
	At     int64  `json:"at_ms"`
}
type Management struct {
	RoomGrants []RoomGrant `json:"room_grants"`
	Grants     []Person    `json:"grants"`
	Events     []Event     `json:"events"`
	Revision   int64       `json:"revision"`
}

func (s *Service) Management(ctx context.Context, v Viewer, id string, review bool) (Management, error) {
	row, err := s.accessible(ctx, v, id, "", review)
	if err != nil {
		return Management{}, err
	}
	if row.OwnerID != v.ID && !review {
		return Management{}, sql.ErrNoRows
	}
	result := Management{Grants: []Person{}, Events: []Event{}, Revision: row.Revision}
	if row.OwnerID == v.ID {
		rooms, err := s.q.AssetRooms(ctx, id)
		if err != nil {
			return result, err
		}
		for _, r := range rooms {
			result.RoomGrants = append(result.RoomGrants, RoomGrant{r.ID, r.Name})
		}
		grants, err := s.q.AssetGrants(ctx, id)
		if err != nil {
			return result, err
		}
		for _, g := range grants {
			result.Grants = append(result.Grants, Person{g.ID, g.Nickname})
		}
	}
	events, err := s.q.AssetEvents(ctx, id)
	if err != nil {
		return result, err
	}
	for _, e := range events {
		result.Events = append(result.Events, Event{e.ID, e.Action, e.Note, e.Actor, e.CreatedAtMs})
	}
	return result, nil
}

func (s *Service) Recipient(ctx context.Context, owner, id, identifier string) (Person, error) {
	if _, err := s.asset(ctx, owner, id); err != nil {
		return Person{}, err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" || utf8.RuneCountInString(identifier) > 255 {
		return Person{}, ErrInput
	}
	p, err := s.q.FindRecipient(ctx, catalogdb.FindRecipientParams{Identifier: identifier})
	if err != nil {
		return Person{}, err
	}
	if p.ID == owner {
		return Person{}, ErrInput
	}
	return Person{p.ID, p.Nickname}, nil
}

// ReviewSummary combines current queue sizes with seven Shanghai calendar days.
type ReviewSummary struct {
	Counts  map[string]int64 `json:"counts"`
	Days    [7]int64         `json:"days"`
	StartMS int64            `json:"start_ms"`
}

func (s *Service) ReviewSummary(ctx context.Context) (ReviewSummary, error) {
	const dayMS int64 = 86400000
	start := (time.Now().UnixMilli()+28800000)/dayMS - 6
	result := ReviewSummary{StartMS: start*dayMS - 28800000, Counts: map[string]int64{"pending": 0, "published": 0, "rejected": 0, "offline": 0}}
	counts, err := s.q.PublicationCounts(ctx)
	if err != nil {
		return result, err
	}
	for _, c := range counts {
		result.Counts[c.PublicationStatus] = c.Amount
	}
	days, err := s.q.SubmissionTrend(ctx, result.StartMS)
	if err != nil {
		return result, err
	}
	for _, d := range days {
		index := d.DayNumber - start
		if index >= 0 && index < 7 {
			result.Days[index] = d.Amount
		}
	}
	return result, nil
}
