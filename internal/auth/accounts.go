package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"syncroom/internal/auth/accountdb"
)

var (
	ErrCredentials  = errors.New("invalid credentials")
	ErrIdentifier   = errors.New("invalid identifier")
	ErrBusy         = errors.New("authentication busy")
	phonePattern    = regexp.MustCompile(`^1[3-9][0-9]{9}$`)
	usernamePattern = regexp.MustCompile(`^[\p{L}\p{N}_-]{2,32}$`)
)

// Identity contains the account fields safe to return to the browser.
type Identity struct {
	ID       string `json:"id"`
	Nickname string `json:"nickname"`
	Role     string `json:"role"`
}

// Accounts verifies credentials and rechecks existing session identities.
type Accounts struct {
	db         *sql.DB
	resetQueue chan string
	notices    chan string
	mail       func(context.Context, string, string, string) error
	codes      codes
	users      *accountdb.Queries
	hashSlots  chan struct{}
	dummyHash  string
}

// NewAccounts prepares password verification for real and unknown accounts.
func NewAccounts(db *sql.DB) (*Accounts, error) {
	dummyHash, err := argon2id.CreateHash("unknown-account", argon2id.DefaultParams)
	if err != nil {
		return nil, err
	}
	return &Accounts{
		db: db, resetQueue: make(chan string, 32), notices: make(chan string, 32), mail: sendMail,
		users: accountdb.New(db), hashSlots: make(chan struct{}, 2), dummyHash: dummyHash,
		codes: newCodes(sendLimits{db}.reserve, deliverCode),
	}, nil
}

func normalize(method, input string) (sql.NullString, error) {
	value := strings.TrimSpace(input)
	switch method {
	case "phone":
		value = strings.TrimPrefix(value, "+86")
		if !phonePattern.MatchString(value) {
			return sql.NullString{}, ErrIdentifier
		}
		value = "+86" + value
	case "email":
		value = strings.ToLower(value)
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value || len(value) > 254 || strings.ContainsAny(value, "\r\n") {
			return sql.NullString{}, ErrIdentifier
		}
	case "username":
		value = norm.NFC.String(value)
		if !usernamePattern.MatchString(value) {
			return sql.NullString{}, ErrIdentifier
		}
		value = norm.NFC.String(cases.Fold().String(value))
	default:
		return sql.NullString{}, ErrIdentifier
	}
	return sql.NullString{String: value, Valid: true}, nil
}

// Login validates an active account and returns its current authentication version.
func (a *Accounts) Login(ctx context.Context, method, input, password string) (Identity, int64, error) {
	key, err := normalize(method, input)
	if err != nil {
		return Identity{}, 0, err
	}
	if password == "" || len(password) > 1024 || !utf8.ValidString(password) {
		return Identity{}, 0, ErrCredentials
	}
	user, err := a.lookup(ctx, method, key)
	hash := user.PasswordHash
	if errors.Is(err, sql.ErrNoRows) {
		hash = a.dummyHash
	} else if err != nil {
		return Identity{}, 0, err
	}
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
	default:
		return Identity{}, 0, ErrBusy
	}
	match, err := argon2id.ComparePasswordAndHash(password, hash)
	if err != nil || !match || user.Status != "active" {
		return Identity{}, 0, ErrCredentials
	}
	return Identity{ID: user.ID, Nickname: user.Nickname, Role: user.Role}, user.AuthVersion, nil
}

func (a *Accounts) lookup(ctx context.Context, method string, key sql.NullString) (accountdb.User, error) {
	switch method {
	case "phone":
		return a.users.UserByPhone(ctx, key)
	case "email":
		return a.users.UserByEmail(ctx, key)
	default:
		return a.users.UserByUsername(ctx, key)
	}
}

// LoginWithCode requires both factors the first time a legacy account verifies its contact.
func (a *Accounts) LoginWithCode(ctx context.Context, method, identifier, code, password, session string) (Identity, int64, error) {
	if method != "phone" && method != "email" {
		return Identity{}, 0, ErrCode
	}
	key, err := normalize(method, identifier)
	if err != nil {
		return Identity{}, 0, err
	}
	user, err := a.lookup(ctx, method, key)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, 0, a.codes.prepareRegistration(key.String, session, code)
	}
	if err != nil {
		return Identity{}, 0, err
	}
	needsPassword := user.Status == "active" && user.VerifiedContact != key
	if err := a.codes.verify(key.String, "login", session, code, !needsPassword || password != ""); err != nil {
		return Identity{}, 0, err
	}
	if user.Status != "active" {
		return Identity{}, 0, ErrCredentials
	}
	if needsPassword {
		if password == "" {
			return Identity{}, 0, ErrLinkPassword
		}
		identity, version, err := a.Login(ctx, method, identifier, password)
		if err != nil {
			return Identity{}, 0, err
		}
		if identity.ID != user.ID || version != user.AuthVersion {
			return Identity{}, 0, ErrCredentials
		}
		rows, err := a.users.VerifyContact(ctx, accountdb.VerifyContactParams{VerifiedContact: key, UpdatedAtMs: time.Now().UnixMilli(), ID: user.ID, AuthVersion: version})
		if err != nil {
			return Identity{}, 0, err
		}
		if rows != 1 {
			return Identity{}, 0, ErrCredentials
		}
	}
	return Identity{ID: user.ID, Nickname: user.Nickname, Role: user.Role}, user.AuthVersion, nil
}

// Current checks the account status and session version against the database.
func (a *Accounts) Current(ctx context.Context, id string, version int64) (Identity, error) {
	user, err := a.users.SessionUser(ctx, accountdb.SessionUserParams{ID: id, AuthVersion: version})
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrCredentials
	}
	if err != nil {
		return Identity{}, err
	}
	return Identity{ID: user.ID, Nickname: user.Nickname, Role: user.Role}, nil
}
