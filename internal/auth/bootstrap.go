package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"github.com/go-sql-driver/mysql"
)

var (
	ErrAdminExists    = errors.New("active administrator already exists")
	ErrBootstrapInput = errors.New("invalid administrator bootstrap input")
)

// InitialAdminInput contains operator-supplied fields for the initial administrator.
type InitialAdminInput struct {
	Username string
	Nickname string
	Password string
	Ticket   string
}

// InitialAdminResult describes the administrator created by the bootstrap command.
type InitialAdminResult struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
	Role     string `json:"role"`
}

type initialAdminAuditDetails struct {
	Ticket   string `json:"ticket"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
}

type initialAdminAuditAfter struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
	Role     string `json:"role"`
	Status   string `json:"status"`
	Revision int64  `json:"revision"`
}

func validateInitialAdmin(input InitialAdminInput) (sql.NullString, string, string, error) {
	username, err := normalize("username", input.Username)
	if err != nil {
		return sql.NullString{}, "", "", ErrBootstrapInput
	}
	nickname := strings.TrimSpace(input.Nickname)
	ticket := strings.TrimSpace(input.Ticket)
	if nickname == "" || !utf8.ValidString(nickname) || utf8.RuneCountInString(nickname) > 24 ||
		ticket == "" || !utf8.ValidString(ticket) || utf8.RuneCountInString(ticket) > 200 ||
		input.Password == "" || !utf8.ValidString(input.Password) ||
		utf8.RuneCountInString(input.Password) < 8 || len(input.Password) > 1024 {
		return sql.NullString{}, "", "", ErrBootstrapInput
	}
	return username, nickname, ticket, nil
}

// CreateInitialAdmin creates the first active administrator and records the approval ticket.
func (a *Accounts) CreateInitialAdmin(ctx context.Context, input InitialAdminInput) (InitialAdminResult, error) {
	username, nickname, ticket, err := validateInitialAdmin(input)
	if err != nil {
		return InitialAdminResult{}, err
	}
	hash, err := func() (string, error) {
		select {
		case a.hashSlots <- struct{}{}:
			defer func() { <-a.hashSlots }()
		default:
			return "", ErrBusy
		}
		return argon2id.CreateHash(input.Password, argon2id.DefaultParams)
	}()
	if err != nil {
		return InitialAdminResult{}, err
	}
	tx, err := a.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return InitialAdminResult{}, err
	}
	defer tx.Rollback()

	var existing string
	err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE role='admin' AND status='active' ORDER BY id LIMIT 1 FOR UPDATE").Scan(&existing)
	if err == nil {
		return InitialAdminResult{}, ErrAdminExists
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return InitialAdminResult{}, err
	}

	var id string
	if err = tx.QueryRowContext(ctx, "SELECT UUID()").Scan(&id); err != nil {
		return InitialAdminResult{}, err
	}
	now := time.Now().UnixMilli()
	_, err = tx.ExecContext(ctx, `INSERT INTO users(
 id, username_normalized, nickname, password_hash, status, role, auth_version, revision, created_at_ms, updated_at_ms
) VALUES(?, ?, ?, ?, 'active', 'admin', 1, 1, ?, ?)`, id, username, nickname, hash, now, now)
	if err != nil {
		var dbErr *mysql.MySQLError
		if errors.As(err, &dbErr) && dbErr.Number == 1062 {
			return InitialAdminResult{}, ErrUnavailableIdentifier
		}
		return InitialAdminResult{}, err
	}

	details, err := json.Marshal(initialAdminAuditDetails{Ticket: ticket, Username: username.String, Nickname: nickname})
	if err != nil {
		return InitialAdminResult{}, err
	}
	after, err := json.Marshal(initialAdminAuditAfter{
		ID: id, Username: username.String, Nickname: nickname, Role: "admin", Status: "active", Revision: 1,
	})
	if err != nil {
		return InitialAdminResult{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO operation_audit(
 actor, actor_role, action, target, target_type, target_id, reason, request_id, result, details, before_json, after_json, at_ms
) VALUES('system', 'system', 'admin.bootstrap', ?, 'user', ?, ?, UUID(), 'success', ?, NULL, ?, ?)`,
		id, id, ticket, string(details), string(after), now)
	if err != nil {
		return InitialAdminResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return InitialAdminResult{}, err
	}
	return InitialAdminResult{ID: id, Username: username.String, Nickname: nickname, Role: "admin"}, nil
}
