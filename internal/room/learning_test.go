package room

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

func TestMySQLLearningRoomReusesActiveRoom(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a disposable schema initialized with sql/init.sql")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, resourceID := newID(), newID()
	exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", owner, owner, owner)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM rooms WHERE owner_id=?", owner)
		_, _ = db.Exec("DELETE FROM playback_resources WHERE id=?", resourceID)
		_, _ = db.Exec("DELETE FROM users WHERE id=?", owner)
	})
	exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'external','线性代数','',120000,'ready','public','verified',1,1)", resourceID)
	service := New(db, 3, [32]byte{})
	first, err := service.EnsureLearningRoom(ctx, owner, resourceID, "线性代数 · 共看", 10)
	if err != nil || !uuidPattern.MatchString(first) {
		t.Fatalf("first learning room = %q, %v", first, err)
	}
	second, err := service.EnsureLearningRoom(ctx, owner, resourceID, "线性代数 · 共看", 10)
	if err != nil || second != first {
		t.Fatalf("reused learning room = %q, want %q, %v", second, first, err)
	}
	var count int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms WHERE owner_id=? AND playback_resource_id=? AND status='active'", owner, resourceID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("active learning rooms = %d", count)
	}
}

func TestMySQLLearningRoomReusesCollectionRoom(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set SYNCROOM_TEST_MYSQL_DSN to a disposable schema initialized with sql/init.sql")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, firstResource, secondResource := newID(), newID(), newID()
	exec("INSERT INTO users(id,username_normalized,nickname,password_hash,created_at_ms,updated_at_ms) VALUES (?,?,?,'$argon2id$test',1,1)", owner, owner, owner)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM rooms WHERE owner_id=?", owner)
		_, _ = db.Exec("DELETE FROM playback_resources WHERE id IN (?,?)", firstResource, secondResource)
		_, _ = db.Exec("DELETE FROM users WHERE id=?", owner)
	})
	for index, resourceID := range []string{firstResource, secondResource} {
		exec("INSERT INTO playback_resources(id,kind,title,description,duration_ms,status,visibility,rights_status,created_at_ms,updated_at_ms) VALUES (?,'external','高等数学','',120000,'ready','public','verified',1,1)", resourceID)
		exec(`INSERT INTO playback_resource_origins(resource_id,provider,collection_id,item_key,line_key,
 collection_title,item_title,line_title,created_at_ms,updated_at_ms)
 VALUES (?,?,?,?,?,?,?,?,?,?)`, resourceID, "learning", "BV1xx411c7mD", "p:"+[]string{"2", "32"}[index],
			"default", "高等数学", "P"+[]string{"2", "32"}[index], "默认线路", 1, 1)
	}
	service := New(db, 3, [32]byte{})
	first, err := service.EnsureLearningRoom(ctx, owner, firstResource, "高等数学", 10)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.EnsureLearningRoom(ctx, owner, secondResource, "高等数学", 10)
	if err != nil || second != first {
		t.Fatalf("collection room = %q, want %q, %v", second, first, err)
	}
}
