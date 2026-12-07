package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// Use the production request, issuance, single-use consumption and device checks with a captured delivery.
func TestVerifiedResetRevokesDevices(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, e := sql.Open("mysql", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	a, e := NewAccounts(db)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("PUBLIC_ORIGIN", "https://syncroom.example.test")
	t.Setenv("SMTP_HOST", "test.invalid")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	name := rand.Text()
	if e = a.Register(ctx, "username", name, "before-reset", "学习者", "", ""); e != nil {
		t.Fatal(e)
	}
	u, version, e := a.Login(ctx, "username", name, "before-reset")
	if e != nil {
		t.Fatal(e)
	}
	device, e := a.OpenDevice(ctx, u.ID, version, rand.Text(), "Firefox/")
	if e != nil {
		t.Fatal(e)
	}
	email := strings.ToLower(name) + "@example.test"
	if _, e = db.ExecContext(ctx, "UPDATE users SET email_normalized=?,verified_contact=? WHERE id=?", email, email, u.ID); e != nil {
		t.Fatal(e)
	}
	deliveries := make(chan string, 2)
	a.mail = func(_ context.Context, _, _, body string) error { deliveries <- body; return nil }
	done := make(chan struct{})
	go func() { defer close(done); a.RunResetMail(ctx) }()
	defer func() { cancel(); <-done }()
	if e = a.RequestReset(ctx, email); e != nil {
		t.Fatal(e)
	}
	var body string
	select {
	case body = <-deliveries:
	case <-ctx.Done():
		t.Fatal("missing reset email")
	}
	_, tail, ok := strings.Cut(body, "/reset-password#")
	if !ok {
		t.Fatal("missing reset link")
	}
	token, _, _ := strings.Cut(tail, "\r\n")
	if _, e = a.ResetPassword(ctx, token, "after-reset"); e != nil {
		t.Fatal(e)
	}
	if _, e = a.ResetPassword(ctx, token, "other-password"); !errors.Is(e, ErrReset) {
		t.Fatal("consumed credential accepted")
	}
	if _, e = a.DeviceIdentity(ctx, u.ID, device, version); !errors.Is(e, ErrCredentials) {
		t.Fatal("old device active")
	}
	if _, _, e = a.Login(ctx, "username", name, "after-reset"); e != nil {
		t.Fatal(e)
	}
	link, e := a.ManualReset(ctx, u.ID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.ExecContext(ctx, "UPDATE password_reset_tokens SET expires_at_ms=0 WHERE user_id=?", u.ID); e != nil {
		t.Fatal(e)
	}
	_, token, _ = strings.Cut(link, "#")
	if _, e = a.ResetPassword(ctx, token, "other-password"); !errors.Is(e, ErrReset) {
		t.Fatal("expired credential accepted")
	}
}
