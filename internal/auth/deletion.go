package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/alexedwards/argon2id"
)

type DeletionPreview struct {
	Videos     int    `json:"videos"`
	Rooms      int    `json:"rooms"`
	Notes      int    `json:"notes"`
	Version    string `json:"preview_version"`
	BackupDays *int   `json:"backup_retention_days,omitempty"`
}
type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func deletionPreview(ctx context.Context, db rowReader, id string) (DeletionPreview, error) {
	var p DeletionPreview
	e := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM media_assets WHERE owner_id=? AND deleted_at_ms IS NULL),
 (SELECT COUNT(*) FROM rooms WHERE owner_id=? AND status='active'),(SELECT COUNT(*) FROM notes WHERE user_id=?)`, id, id, id).Scan(&p.Videos, &p.Rooms, &p.Notes)
	retention := os.Getenv("ACCOUNT_BACKUP_RETENTION_DAYS")
	if retention != "" {
		days, err := strconv.Atoi(retention)
		if err != nil || days < 0 {
			return p, errors.New("invalid backup retention setting")
		}
		p.BackupDays = &days
	}
	p.Version = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("v1/%s/%d/%d/%d/%s", id, p.Videos, p.Rooms, p.Notes, retention))))
	return p, e
}
func (a *Accounts) DeletionPreview(ctx context.Context, user string) (DeletionPreview, error) {
	return deletionPreview(ctx, a.db, user)
}

func (a *Accounts) DeleteAccount(ctx context.Context, id, password, preview string) error {
	if len(password) == 0 || len(password) > 1024 {
		return ErrCredentials
	}
	tx, e := a.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var hash string
	e = tx.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id=? AND status='active' FOR UPDATE", id).Scan(&hash)
	if e != nil {
		return e
	}
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
	default:
		return ErrBusy
	}
	ok, e := argon2id.ComparePasswordAndHash(password, hash)
	if e != nil {
		return e
	}
	if !ok {
		return ErrCredentials
	}
	p, e := deletionPreview(ctx, tx, id)
	if e != nil {
		return e
	}
	if p.Version != preview {
		return ErrConflict
	}
	now := time.Now().UnixMilli()
	if _, e = tx.ExecContext(ctx, "INSERT INTO account_deletions(user_id,requested_at_ms) VALUES(?,?)", id, now); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE users SET status='deleted',nickname='已注销用户',phone_e164=NULL,email_normalized=NULL,username_normalized=NULL,verified_contact=NULL,password_hash='',role='user',auth_version=auth_version+1,updated_at_ms=? WHERE id=?`, now, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE media_assets SET deleted_at_ms=COALESCE(deleted_at_ms,?),playback_blocked=1,revision=revision+1 WHERE owner_id=?", now, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE room_invites SET revoked_at_ms=? WHERE created_by_user_id=? AND revoked_at_ms IS NULL", now, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE reports SET reporter=UUID() WHERE reporter=?", id); e != nil {
		return e
	}
	if e = clearDevices(ctx, tx, id); e != nil {
		return e
	}
	for _, table := range []string{"password_reset_tokens", "notes", "note_write_receipts", "study_visits", "video_favorites", "user_preferences", "media_user_grants", "member_capabilities"} {
		if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE user_id=?", id); e != nil {
			return e
		}
	}
	for _, table := range []string{"media_user_grants", "media_room_grants"} {
		if _, e = tx.ExecContext(ctx, "DELETE g FROM "+table+" g JOIN media_assets a ON a.id=g.asset_id WHERE a.owner_id=?", id); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, `UPDATE room_messages SET message=JSON_SET(message,'$.nickname','已注销用户') WHERE actor_id=?`, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE room_messages SET message=JSON_SET(message,'$.quote.nickname','已注销用户') WHERE message->>'$.quote.actor_id'=?`, id); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE room_messages m JOIN room_events e ON e.room_id=m.room_id AND e.seq=m.seq LEFT JOIN room_permission_changes p ON p.room_id=m.room_id AND p.seq=m.seq SET m.message=JSON_SET(m.message,'$.body','已注销用户的房间操作') WHERE COALESCE(p.target_user_id,e.actor_id)=? AND JSON_UNQUOTE(JSON_EXTRACT(m.message,'$.kind'))='system'`, id); e != nil {
		return e
	}
	return tx.Commit()
}

type ArchiveOwned func(context.Context, string, string) error
type PurgeMedia func(context.Context, string) error

func (a *Accounts) cleanNext(ctx context.Context, archive ArchiveOwned, purge PurgeMedia) (bool, error) {
	var user string
	now := time.Now().UnixMilli()
	e := a.db.QueryRowContext(ctx, "SELECT user_id FROM account_deletions WHERE completed_at_ms IS NULL AND retry_at_ms<=? ORDER BY requested_at_ms LIMIT 1", now).Scan(&user)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if _, e = a.db.ExecContext(ctx, "UPDATE account_deletions SET retry_at_ms=?,attempts=attempts+1 WHERE user_id=?", time.Now().Add(time.Minute).UnixMilli(), user); e != nil {
		return false, e
	}
	for {
		var id string
		e = a.db.QueryRowContext(ctx, "SELECT id FROM rooms WHERE owner_id=? AND status='active' LIMIT 1", user).Scan(&id)
		if errors.Is(e, sql.ErrNoRows) {
			break
		}
		if e != nil {
			return false, e
		}
		if e = archive(ctx, id, user); e != nil {
			return false, e
		}
	}
	if _, e = a.db.ExecContext(ctx, "UPDATE room_members SET status='left',membership_version=membership_version+1,status_changed_at_ms=? WHERE user_id=? AND status='active'", now, user); e != nil {
		return false, e
	}
	if e = purge(ctx, user); e != nil {
		return false, e
	}
	_, e = a.db.ExecContext(ctx, "UPDATE account_deletions SET completed_at_ms=? WHERE user_id=?", time.Now().UnixMilli(), user)
	return e == nil, e
}
func (a *Accounts) RunDeletions(ctx context.Context, archive ArchiveOwned, purge PurgeMedia) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		more, e := a.cleanNext(ctx, archive, purge)
		if e != nil && ctx.Err() == nil {
			slog.Warn("account cleanup pending")
		}
		if more {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
