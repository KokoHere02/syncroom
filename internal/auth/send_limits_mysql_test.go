package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

// Run against a disposable schema initialized with sql/init.sql.
func TestMySQLSendReservations(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a disposable test database")
	}
	connect := func() *sql.DB {
		db, err := sql.Open("mysql", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	recipient := rand.Text() + "@example.test"
	limits := sendLimits{connect()}
	start, results := make(chan struct{}), make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- limits.reserve(ctx, recipient)
		}()
	}
	close(start)
	accepted := 0
	for range cap(results) {
		err := <-results
		switch {
		case err == nil:
			accepted++
		case !errors.Is(err, ErrCooldown):
			t.Errorf("reserve: %v", err)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d concurrent reservations, want 1", accepted)
	}
	fresh := sendLimits{connect()}
	if err := fresh.reserve(ctx, recipient); !errors.Is(err, ErrCooldown) {
		t.Fatalf("fresh connection did not retain quota: %v", err)
	}
	if err := fresh.reserve(ctx, rand.Text()+"@example.test"); err != nil {
		t.Fatalf("independent recipient: %v", err)
	}
}
