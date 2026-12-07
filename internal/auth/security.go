package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"syncroom/internal/auth/accountdb"
)

var ErrReset = errors.New("invalid reset credential")
var ErrConflict = errors.New("state has changed")

func deviceName(agent string) string {
	browser, platform := "浏览器", "未知系统"
	for _, item := range [][2]string{{"Edg/", "Edge"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}} {
		if strings.Contains(agent, item[0]) {
			browser = item[1]
			break
		}
	}
	for _, item := range [][2]string{{"Android", "Android"}, {"iPhone", "iOS"}, {"iPad", "iPadOS"}, {"Windows", "Windows"}, {"Macintosh", "macOS"}, {"Linux", "Linux"}} {
		if strings.Contains(agent, item[0]) {
			platform = item[1]
			break
		}
	}
	return browser + " · " + platform
}

func (a *Accounts) OpenDevice(ctx context.Context, user string, version int64, token, agent string) (string, error) {
	var raw [16]byte
	rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	digest := sha256.Sum256([]byte(token))
	now := time.Now().UnixMilli()
	result, err := a.db.ExecContext(ctx, `INSERT INTO account_sessions(id,user_id,token_hash,device_name,auth_version,created_at_ms,last_seen_ms)
 SELECT ?,id,?,?,auth_version,?,? FROM users WHERE id=? AND auth_version=? AND status='active'`, id, base64.RawURLEncoding.EncodeToString(digest[:]), deviceName(agent), now, now, user, version)
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return "", ErrCredentials
	}
	return id, err
}

func (a *Accounts) DeviceIdentity(ctx context.Context, user, device string, version int64) (Identity, error) {
	row, err := a.users.CheckDevice(ctx, accountdb.CheckDeviceParams{ID: device, UserID: user, AuthVersion: version})
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrCredentials
	}
	if err != nil {
		return Identity{}, err
	}
	now := time.Now()
	if row.LastSeenMs < now.Add(-time.Minute).UnixMilli() {
		err = a.users.TouchDevice(ctx, accountdb.TouchDeviceParams{ID: device, NowMs: now.UnixMilli(), Cutoff: now.Add(-time.Minute).UnixMilli()})
	}
	return Identity{ID: row.ID, Nickname: row.Nickname, Role: row.Role}, err
}

type Device struct {
	ID      string `json:"id"`
	Name    string `json:"device_name"`
	Created int64  `json:"created_at_ms"`
	Seen    int64  `json:"last_seen_at_ms"`
	Current bool   `json:"is_current"`
}

func (a *Accounts) Devices(ctx context.Context, user, current string) ([]Device, error) {
	rows, err := a.users.ListDevices(ctx, accountdb.ListDevicesParams{UserID: user, Expiry: time.Now().UTC()})
	items := make([]Device, 0, len(rows))
	for _, r := range rows {
		items = append(items, Device{r.ID, r.DeviceName, r.CreatedAtMs, r.LastSeenMs, r.ID == current})
	}
	return items, err
}
func (a *Accounts) RevokeDevice(ctx context.Context, user, id string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE s FROM sessions s JOIN account_sessions d ON d.token_hash=s.token WHERE d.user_id=? AND d.id=?", user, id); err != nil {
		return err
	}
	n, err := a.users.WithTx(tx).RemoveDevice(ctx, accountdb.RemoveDeviceParams{UserID: user, ID: id})
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}
func (a *Accounts) RevokeAll(ctx context.Context, user string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE users SET auth_version=auth_version+1 WHERE id=? AND status='active'", user); err != nil {
		return err
	}
	if err = clearDevices(ctx, tx, user); err != nil {
		return err
	}
	return tx.Commit()
}

func clearDevices(ctx context.Context, tx *sql.Tx, user string) error {
	if _, err := tx.ExecContext(ctx, "DELETE s FROM sessions s JOIN account_sessions d ON d.token_hash=s.token WHERE d.user_id=?", user); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM account_sessions WHERE user_id=?", user)
	return err
}

func resetOrigin() (string, error) {
	u, e := url.Parse(os.Getenv("PUBLIC_ORIGIN"))
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return "", ErrDelivery
	}
	return "https://" + u.Host, nil
}

func (a *Accounts) RequestReset(ctx context.Context, email string) error {
	key, err := normalize("email", email)
	if err != nil {
		return err
	}
	if _, err = resetOrigin(); err != nil {
		return err
	}
	if os.Getenv("SMTP_HOST") == "" {
		return ErrDelivery
	}
	if err = a.codes.reserve(ctx, key.String); err != nil {
		return err
	}
	select {
	case a.resetQueue <- key.String:
		return nil
	default:
		return ErrBusy
	}
}

// RunResetMail owns queued email delivery for the server lifetime.
func (a *Accounts) RunResetMail(ctx context.Context) {
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-prune.C:
			if _, err := a.db.ExecContext(ctx, "DELETE d FROM account_sessions d LEFT JOIN sessions s ON s.token=d.token_hash WHERE d.created_at_ms<? AND (s.token IS NULL OR s.expiry<?)", time.Now().Add(-time.Minute).UnixMilli(), time.Now().UTC()); err != nil {
				slog.Warn("device index cleanup pending")
			}
			if _, err := a.db.ExecContext(ctx, "DELETE FROM password_reset_tokens WHERE expires_at_ms<?", time.Now().UnixMilli()); err != nil {
				slog.Warn("reset token cleanup pending")
			}
		case email := <-a.notices:
			if err := a.mail(ctx, email, "同幕共学 · 密码已重置", "你的账号密码已重置，所有旧设备均需重新登录。"); err != nil {
				slog.Warn("password change notification unavailable")
			}
		case email := <-a.resetQueue:
			u, err := a.users.UserByEmail(ctx, sql.NullString{String: email, Valid: true})
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err == nil && u.Status == "active" && u.VerifiedContact.Valid && u.VerifiedContact.String == email {
				var link string
				link, err = a.issueReset(ctx, u.ID, u.AuthVersion, false)
				if err == nil {
					err = a.mail(ctx, email, "同幕共学 · 找回密码", "请在 15 分钟内打开链接设置新密码：\r\n"+link+"\r\n若非本人操作，可忽略此邮件。")
				}
			}
			if err != nil {
				slog.Warn("password reset email unavailable")
			}
		}
	}
}
func (a *Accounts) issueReset(ctx context.Context, id string, version int64, manual bool) (string, error) {
	origin, err := resetOrigin()
	if err != nil {
		return "", err
	}
	var raw [32]byte
	rand.Read(raw[:])
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	_, err = a.db.ExecContext(ctx, `INSERT INTO password_reset_tokens(user_id,token_hash,auth_version,expires_at_ms,manual) VALUES(?,?,?,?,?)
 ON DUPLICATE KEY UPDATE token_hash=VALUES(token_hash),auth_version=VALUES(auth_version),expires_at_ms=VALUES(expires_at_ms),manual=VALUES(manual)`, id, hash[:], version, time.Now().Add(15*time.Minute).UnixMilli(), manual)
	return origin + "/reset-password#" + token, err
}

// ManualReset issues a recovery link after an operator verifies ownership outside the service.
func (a *Accounts) ManualReset(ctx context.Context, id string) (string, error) {
	var version int64
	err := a.db.QueryRowContext(ctx, "SELECT auth_version FROM users WHERE id=? AND status='active'", id).Scan(&version)
	if err != nil {
		return "", err
	}
	return a.issueReset(ctx, id, version, true)
}

func (a *Accounts) ResetOwner(ctx context.Context, token string) (string, error) {
	if len(token) != 43 {
		return "", ErrReset
	}
	hash := sha256.Sum256([]byte(token))
	var user string
	err := a.db.QueryRowContext(ctx, "SELECT user_id FROM password_reset_tokens WHERE token_hash=? AND expires_at_ms>?", hash[:], time.Now().UnixMilli()).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrReset
	}
	return user, err
}

func (a *Accounts) ResetPassword(ctx context.Context, token, password string) (string, error) {
	if len(token) != 43 {
		return "", ErrReset
	}
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < 8 || len(password) > 1024 {
		return "", ErrRegistration
	}
	hash := sha256.Sum256([]byte(token))
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var user, email string
	var version int64
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.auth_version,IF(u.email_normalized=u.verified_contact,u.email_normalized,'') FROM password_reset_tokens t JOIN users u ON u.id=t.user_id
 WHERE t.token_hash=? AND t.expires_at_ms>? AND u.status='active' AND t.auth_version=u.auth_version AND (t.manual OR u.email_normalized=u.verified_contact) FOR UPDATE`, hash[:], time.Now().UnixMilli()).Scan(&user, &version, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrReset
	}
	if err != nil {
		return "", err
	}
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
	default:
		return "", ErrBusy
	}
	encoded, err := argon2id.CreateHash(password, argon2id.DefaultParams)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE users SET password_hash=?,auth_version=auth_version+1,updated_at_ms=? WHERE id=?", encoded, time.Now().UnixMilli(), user); err != nil {
		return "", err
	}
	if err = clearDevices(ctx, tx, user); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM password_reset_tokens WHERE user_id=?", user); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	slog.Info("password reset completed", "user_id", user)
	if email != "" {
		select {
		case a.notices <- email:
		default:
			slog.Warn("password change notification queue full")
		}
	}
	return user, nil
}
