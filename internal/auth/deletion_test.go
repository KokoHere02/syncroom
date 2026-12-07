package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"testing"
)

// The durable job survives a cleaner failure without restoring access or accepting a stale preview.
func TestDeletionRetry(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	a, err := NewAccounts(db)
	if err != nil {
		t.Fatal(err)
	}
	name := rand.Text()
	const password = "test-reset-password"
	if err = a.Register(ctx, "username", name, password, "学习者", "", ""); err != nil {
		t.Fatal(err)
	}
	user, version, err := a.Login(ctx, "username", name, password)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.DeletionPreview(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.DeleteAccount(ctx, user.ID, "wrong", p.Version); !errors.Is(err, ErrCredentials) {
		t.Fatal("reauthentication required")
	}
	if err = a.DeleteAccount(ctx, user.ID, password, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("outdated preview accepted")
	}
	if err = a.DeleteAccount(ctx, user.ID, password, p.Version); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Current(ctx, user.ID, version); !errors.Is(err, ErrCredentials) {
		t.Fatal("old identity usable")
	}
	failure := errors.New("temporary object store outage")
	archive := func(context.Context, string, string) error { return errors.New("unexpected room") }
	if _, err = a.cleanNext(ctx, archive, func(context.Context, string) error { return failure }); !errors.Is(err, failure) {
		t.Fatal("cleanup failure was lost", err)
	}
	if _, err = db.Exec("UPDATE account_deletions SET retry_at_ms=0 WHERE user_id=?", user.ID); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewAccounts(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.cleanNext(ctx, archive, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var completed bool
	var attempts int
	if err = db.QueryRow("SELECT completed_at_ms IS NOT NULL,attempts FROM account_deletions WHERE user_id=?", user.ID).Scan(&completed, &attempts); err != nil || !completed || attempts != 2 {
		t.Fatal("unexpected cleanup state", err)
	}
}
