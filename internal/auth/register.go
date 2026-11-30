package auth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"github.com/go-sql-driver/mysql"
	"syncroom/internal/auth/accountdb"
)

var (
	ErrRegistration          = errors.New("invalid registration")
	ErrUnavailableIdentifier = errors.New("identifier unavailable")
)

// Register creates an ordinary user with one login identifier.
func (a *Accounts) Register(ctx context.Context, method, identifier, password, nickname, code, session string) error {
	key, err := normalize(method, identifier)
	if err != nil {
		return err
	}
	nickname = strings.TrimSpace(nickname)
	if nickname == "" || utf8.RuneCountInString(nickname) > 24 || utf8.RuneCountInString(password) < 8 || len(password) > 1024 {
		return ErrRegistration
	}
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
	default:
		return ErrBusy
	}
	if method != "username" {
		if err := a.codes.verify(key.String, "register", session, code, true); err != nil {
			return err
		}
	}
	hash, err := argon2id.CreateHash(password, argon2id.DefaultParams)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	params := accountdb.CreateUserParams{Nickname: nickname, PasswordHash: hash, CreatedAtMs: now, UpdatedAtMs: now}
	if method != "username" {
		params.VerifiedContact = key
	}
	switch method {
	case "phone":
		params.PhoneE164 = key
	case "email":
		params.EmailNormalized = key
	case "username":
		params.UsernameNormalized = key
	}
	err = a.users.CreateUser(ctx, params)
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) && dbErr.Number == 1062 {
		return ErrUnavailableIdentifier
	}
	return err
}
