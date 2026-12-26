package catalog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"syncroom/internal/catalog/catalogdb"
	"syncroom/internal/platformconfig"
	"syncroom/internal/storage"
)

var ErrFileLimit = errors.New("file exceeds limit")

type QuotaError struct{ Remaining int64 }

func (e *QuotaError) Error() string { return fmt.Sprintf("remaining bytes: %d", e.Remaining) }

var operationPattern = regexp.MustCompile("^[a-zA-Z0-9-]{16,64}$")

func (s *Service) reserve(ctx context.Context, tx *sql.Tx, owner string, size int64) error {
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id=? AND status='active' FOR UPDATE", owner).Scan(&id); err != nil {
		return err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT value FROM configs WHERE name=? FOR SHARE", platformconfig.RulesName).Scan(&raw); err != nil {
		return err
	}
	config, err := platformconfig.DecodeRules(raw)
	if err != nil {
		return err
	}
	file, quota := config.FileBytes, config.StorageBytes
	var occupied int64
	if file == 0 {
		file = s.maxBytes
	}
	if size > file || size > PartSize*10000 {
		return ErrFileLimit
	}
	if quota == 0 {
		return nil
	}
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(v.expected_size_bytes),0) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE a.owner_id=? AND v.storage_state<>'released'", owner).Scan(&occupied); err != nil {
		return err
	}
	if size > quota-occupied {
		return &QuotaError{max(int64(0), quota-occupied)}
	}
	return nil
}

type Replacement struct {
	Revision  int64  `json:"expected_revision"`
	Operation string `json:"operation_id"`
	Size      int64  `json:"size_bytes"`
	Hash      string `json:"file_sha256"`
}

func (s *Service) Replace(ctx context.Context, owner, asset string, in Replacement) (string, error) {
	if !operationPattern.MatchString(in.Operation) || !digestPattern.MatchString(in.Hash) || in.Size <= 0 {
		return "", ErrInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	a, err := q.LockMedia(ctx, asset)
	if err != nil {
		return "", err
	}
	if a.OwnerID != owner {
		return "", sql.ErrNoRows
	}
	var id, hash string
	var size, revision int64
	err = tx.QueryRowContext(ctx, "SELECT id,file_sha256,expected_size_bytes,operation_revision FROM media_versions WHERE asset_id=? AND operation_id=?", asset, in.Operation).Scan(&id, &hash, &size, &revision)
	if err == nil {
		if size != in.Size || hash != in.Hash || revision != in.Revision {
			return "", ErrState
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if a.Revision != in.Revision || a.Status != "ready" || a.PlaybackBlocked || a.PublicationStatus == "pending" {
		return "", ErrState
	}
	var open, next int
	if err = tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(lifecycle IN ('candidate','pending','rejected') AND status<>'failed'),0),MAX(version_no)+1 FROM media_versions WHERE asset_id=?", asset).Scan(&open, &next); err != nil {
		return "", err
	}
	if open != 0 {
		return "", ErrState
	}
	if err = s.reserve(ctx, tx, owner, in.Size); err != nil {
		return "", err
	}
	id = newID()
	now := time.Now().UnixMilli()
	var title, description string
	if err = tx.QueryRowContext(ctx, "SELECT title,description FROM media_assets WHERE id=?", asset).Scan(&title, &description); err != nil {
		return "", err
	}
	objectKey := "media/" + id + ".mp4"
	if err = q.CreateUploadResource(ctx, catalogdb.CreateUploadResourceParams{
		ID: id, Title: title, Description: description, CreatedByUserID: sql.NullString{String: owner, Valid: owner != ""},
		CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return "", err
	}
	locatorHash := sha256.Sum256([]byte(objectKey))
	if err = q.CreateUploadSource(ctx, catalogdb.CreateUploadSourceParams{
		ID: newID(), ResourceID: id, Locator: objectKey, LocatorHash: hex.EncodeToString(locatorHash[:]),
		CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,file_sha256,expected_size_bytes,updated_at_ms,created_at_ms,version_no,lifecycle,operation_id,operation_revision) VALUES(?,?,?,?,'uploading',?,?,?,?,?,'candidate',?,?)", id, id, asset, objectKey, in.Hash, in.Size, now, now, next, in.Operation, in.Revision)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE media_assets SET revision=revision+1 WHERE id=?", asset); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

type Version struct {
	ID                 string `json:"version_id"`
	PlaybackResourceID string `json:"playback_resource_id"`
	Number             int    `json:"version_no"`
	Stage              string `json:"lifecycle"`
	Status             string `json:"status"`
	Blocked            bool   `json:"blocked"`
	WasPublic          bool   `json:"was_public"`
	Size               int64  `json:"expected_size_bytes"`
	Duration           int64  `json:"duration_ms"`
	Created            int64  `json:"created_at_ms"`
	Hash               string `json:"file_sha256"`
	Note               string `json:"review_note"`
}

func (s *Service) Versions(ctx context.Context, v Viewer, id string) ([]Version, error) {
	var owner, status string
	var failed bool
	if err := s.db.QueryRowContext(ctx, `SELECT a.owner_id,a.publication_status,
		EXISTS(SELECT 1 FROM media_versions f WHERE f.asset_id=a.id AND f.status='failed' AND f.lifecycle<>'cancelled')
		FROM media_assets a WHERE a.id=? AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL`, id).Scan(&owner, &status, &failed); err != nil {
		return nil, err
	}
	mine := owner == v.ID
	if !mine && (!v.Moderator() || !failed && status != "published" && status != "pending" && status != "offline" && status != "rejected") {
		return nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,playback_resource_id,version_no,lifecycle,status,blocked,was_public,IF(expected_size_bytes=0,size_bytes,expected_size_bytes),duration_ms,created_at_ms,IF(?,file_sha256,''),review_note FROM media_versions WHERE asset_id=? AND (? OR lifecycle IN ('active','history','pending','rejected') OR (status='failed' AND lifecycle<>'cancelled')) ORDER BY version_no DESC", mine, id, mine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		var x Version
		if err = rows.Scan(&x.ID, &x.PlaybackResourceID, &x.Number, &x.Stage, &x.Status, &x.Blocked, &x.WasPublic, &x.Size, &x.Duration, &x.Created, &x.Hash, &x.Note); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
func (s *Service) VersionAction(ctx context.Context, v Viewer, asset, id, action string, c Command) error {
	unlock := s.lock(id)
	defer unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	a, err := q.LockMedia(ctx, asset)
	if err != nil {
		return err
	}
	staff := action == "publish" || action == "reject" || action == "block"
	adminCancel := action == "cancel" && a.OwnerID != v.ID
	if staff && !v.Moderator() || !staff && !adminCancel && a.OwnerID != v.ID {
		return sql.ErrNoRows
	}
	if adminCancel && !v.Moderator() {
		return sql.ErrNoRows
	}
	if a.Revision != c.Revision {
		return ErrState
	}
	c.Note = strings.TrimSpace(c.Note)
	if utf8.RuneCountInString(c.Note) > 500 {
		return ErrInput
	}
	var stage, status string
	var blocked, wasPublic bool
	if err = tx.QueryRowContext(ctx, "SELECT lifecycle,status,blocked,was_public FROM media_versions WHERE asset_id=? AND id=? FOR UPDATE", asset, id).Scan(&stage, &status, &blocked, &wasPublic); err != nil {
		return err
	}
	beforeStage, beforeStatus, beforeBlocked := stage, status, blocked
	activate := false
	switch action {
	case "cancel":
		if stage != "candidate" && stage != "pending" && stage != "rejected" {
			return ErrState
		}
		if adminCancel && status != "failed" {
			return sql.ErrNoRows
		}
		if adminCancel && c.Note == "" {
			return ErrInput
		}
		stage = "cancelled"
		_, err = tx.ExecContext(ctx, "UPDATE media_versions SET storage_state='cleanup' WHERE id=?", id)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE playback_resources r JOIN media_versions v ON v.playback_resource_id=r.id SET r.status='unavailable',r.revision=r.revision+1,r.updated_at_ms=? WHERE v.id=?", time.Now().UnixMilli(), id)
		}
	case "submit":
		if stage != "candidate" && stage != "rejected" || status != "ready" || blocked || a.PlaybackBlocked || a.PublicationStatus != "published" {
			return ErrState
		}
		if c.Note == "" {
			return ErrInput
		}
		stage = "pending"
	case "reject", "publish":
		if stage != "pending" || a.PublicationStatus != "published" || blocked || a.PlaybackBlocked || status != "ready" {
			return ErrState
		}
		if action == "reject" {
			if c.Note == "" {
				return ErrInput
			}
			stage = "rejected"
		} else {
			activate = true
		}
	case "activate":
		if stage != "candidate" && stage != "rejected" || a.PublicationStatus == "published" || a.PublicationStatus == "pending" || a.PlaybackBlocked || blocked || status != "ready" {
			return ErrState
		}
		activate = true
	case "block":
		if c.Note == "" {
			return ErrInput
		}
		if !wasPublic && !(stage == "pending" && a.PublicationStatus == "published") {
			return sql.ErrNoRows
		}
		_, err = tx.ExecContext(ctx, "UPDATE media_versions SET blocked=1 WHERE id=?", id)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE playback_resources r JOIN media_versions v ON v.playback_resource_id=r.id SET r.status='blocked',r.revision=r.revision+1,r.updated_at_ms=? WHERE v.id=?", time.Now().UnixMilli(), id)
		}
	default:
		return ErrInput
	}
	if err != nil {
		return err
	}
	if activate {
		stage = "active"
		if _, err = tx.ExecContext(ctx, "UPDATE media_versions SET lifecycle='history' WHERE id=?", a.VersionID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE media_assets SET current_version_id=?,published_version_id=IF(publication_status='published',?,NULL) WHERE id=?", id, id, asset); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE playback_resources r JOIN media_versions v ON v.playback_resource_id=r.id SET r.status='ready',r.revision=r.revision+1,r.updated_at_ms=? WHERE v.id=?", time.Now().UnixMilli(), id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE media_versions SET lifecycle=?,was_public=(was_public OR ?),review_note=? WHERE id=?", stage, action == "publish", c.Note, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE media_assets SET revision=revision+1 WHERE id=?", asset); err != nil {
		return err
	}
	a.VersionID = id
	if err = recordEvent(ctx, q, a, v.ID, "version_"+action, "", c.Note); err != nil {
		return err
	}
	if staff || adminCancel {
		afterBlocked := blocked || action == "block"
		if err = recordAudit(ctx, tx, v.ID, v.Role, "version."+action, "media_asset", asset, c.Note, "", "success",
			map[string]any{"note": c.Note, "version_id": id, "lifecycle": stage},
			map[string]any{"lifecycle": beforeStage, "status": beforeStatus, "blocked": beforeBlocked, "was_public": wasPublic, "revision": a.Revision, "version_id": id},
			map[string]any{"lifecycle": stage, "status": status, "blocked": afterBlocked, "was_public": wasPublic || action == "publish", "revision": a.Revision + 1, "version_id": id}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) cleanupVersions(ctx context.Context) error {
	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	rows, err := s.db.QueryContext(ctx, "SELECT v.id FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.expected_size_bytes>0 AND v.storage_state<>'released' AND (a.deleted_at_ms IS NOT NULL OR v.storage_state='cleanup' OR (v.status='uploading' AND v.updated_at_ms<?)) ORDER BY v.updated_at_ms,v.id LIMIT 32", cutoff)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		unlock := s.lock(id)
		err = s.cleanVersion(ctx, id, cutoff)
		unlock()
		if err != nil {
			if _, dbErr := s.db.ExecContext(ctx, "UPDATE media_versions SET updated_at_ms=? WHERE id=? AND storage_state='cleanup'", time.Now().UnixMilli(), id); dbErr != nil {
				return dbErr
			}
			if first == nil {
				first = err
			}
		}
	}
	return first
}
func (s *Service) cleanVersion(ctx context.Context, id string, cutoff int64) error {
	res, err := s.db.ExecContext(ctx, "UPDATE media_versions v JOIN media_assets a ON a.id=v.asset_id SET v.storage_state='cleanup',v.failed_at_ms=IF(v.status='uploading' AND v.lifecycle<>'cancelled' AND a.deleted_at_ms IS NULL,COALESCE(v.failed_at_ms,?),v.failed_at_ms),v.status=IF(v.status='uploading','failed',v.status) WHERE v.id=? AND v.expected_size_bytes>0 AND v.storage_state<>'released' AND (a.deleted_at_ms IS NOT NULL OR v.storage_state='cleanup' OR (v.status='uploading' AND v.updated_at_ms<?))", time.Now().UnixMilli(), id, cutoff)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	var key, upload string
	err = s.db.QueryRowContext(ctx, "SELECT object_key,upload_id FROM media_versions WHERE id=? AND storage_state='cleanup' AND expected_size_bytes>0", id).Scan(&key, &upload)
	if errors.Is(err, sql.ErrNoRows) && n == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if key != "media/"+id+".mp4" {
		return ErrState
	}
	if upload != "" {
		if err = s.store.Abort(ctx, key, upload); err != nil && !storage.Missing(err) {
			return err
		}
	}
	if err = s.store.Delete(ctx, key); err != nil && !storage.Missing(err) {
		return err
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE media_versions SET storage_state='released',upload_id='' WHERE id=? AND storage_state='cleanup'", id); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE playback_resources r
		JOIN media_versions v ON v.playback_resource_id=r.id
		SET r.status='unavailable',r.revision=r.revision+1,r.updated_at_ms=?
		WHERE v.id=? AND r.status<>'unavailable'`, time.Now().UnixMilli(), id)
	return err
}
