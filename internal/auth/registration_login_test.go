package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"testing"
)

// Exercise a real login challenge through registration in the same browser.
func TestVerifiedNewContactRegistration(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a disposable test database")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, err := NewAccounts(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	email := rand.Text() + "@example.test"
	var otp string
	a.codes.deliver = func(_ context.Context, _, _, _, code string) error { otp = code; return nil }
	if err = a.SendCode(ctx, "email", email, "login", "browser"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.LoginWithCode(ctx, "email", email, otp, "", "other"); !errors.Is(err, ErrCode) {
		t.Fatal("challenge accepted in another browser", err)
	}
	if _, _, err = a.LoginWithCode(ctx, "email", email, otp, "", "browser"); !errors.Is(err, ErrRegistrationRequired) {
		t.Fatal("missing registration continuation", err)
	}
	if err = a.Register(ctx, "email", email, "test-password", "新成员", otp, "browser"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.Login(ctx, "email", email, "test-password"); err != nil {
		t.Fatal(err)
	}
	if err = a.Register(ctx, "email", email, "test-password", "新成员", otp, "browser"); !errors.Is(err, ErrCode) {
		t.Fatal("used challenge accepted", err)
	}
}
