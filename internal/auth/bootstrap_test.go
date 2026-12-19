package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestValidateInitialAdmin(t *testing.T) {
	username, nickname, ticket, err := validateInitialAdmin(InitialAdminInput{
		Username: "  Admin_User  ",
		Nickname: "  管理员  ",
		Password: "AdminPass123!",
		Ticket:   "  DEV-20261218  ",
	})
	if err != nil || username.String != "admin_user" || nickname != "管理员" || ticket != "DEV-20261218" {
		t.Fatalf("valid input normalized to %q %q %q, %v", username.String, nickname, ticket, err)
	}

	valid := InitialAdminInput{
		Username: "admin",
		Nickname: "管理员",
		Password: "AdminPass123!",
		Ticket:   "DEV-20261218",
	}
	tests := []struct {
		name   string
		mutate func(*InitialAdminInput)
	}{
		{"short username", func(in *InitialAdminInput) { in.Username = "a" }},
		{"invalid username", func(in *InitialAdminInput) { in.Username = "管理员!" }},
		{"empty nickname", func(in *InitialAdminInput) { in.Nickname = "   " }},
		{"long nickname", func(in *InitialAdminInput) { in.Nickname = strings.Repeat("学", 25) }},
		{"invalid nickname encoding", func(in *InitialAdminInput) { in.Nickname = string([]byte{0xff}) }},
		{"empty ticket", func(in *InitialAdminInput) { in.Ticket = "   " }},
		{"long ticket", func(in *InitialAdminInput) { in.Ticket = strings.Repeat("票", 201) }},
		{"empty password", func(in *InitialAdminInput) { in.Password = "" }},
		{"short password", func(in *InitialAdminInput) { in.Password = "1234567" }},
		{"invalid password encoding", func(in *InitialAdminInput) {
			in.Password = string([]byte{0xff, 0xfe, 'a', 'b', 'c', 'd', 'e', 'f'})
		}},
		{"long password", func(in *InitialAdminInput) {
			in.Password = strings.Repeat("a", 1025)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			test.mutate(&input)
			if _, _, _, err := validateInitialAdmin(input); !errors.Is(err, ErrBootstrapInput) {
				t.Fatalf("invalid input accepted: %v", err)
			}
		})
	}
}

func TestCreateInitialAdmin(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	accounts, err := NewAccounts(db)
	if err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToLower(rand.Text())[:12]
	username := "bootstrap_" + suffix
	nickname := "管理员" + suffix[:4]
	ticket := "DEV-BOOTSTRAP-" + suffix
	password := "Initial-" + rand.Text() + "!9a"

	t.Cleanup(func() {
		var id string
		if err := db.QueryRow("SELECT id FROM users WHERE username_normalized=?", username).Scan(&id); err != nil {
			return
		}
		_, _ = db.Exec("DELETE FROM operation_audit WHERE target_id=? OR target=?", id, id)
		_, _ = db.Exec("DELETE FROM users WHERE id=?", id)
	})

	result, err := accounts.CreateInitialAdmin(ctx, InitialAdminInput{
		Username: "  " + strings.ToUpper(username[:9]) + username[9:] + "  ",
		Nickname: "  " + nickname + "  ",
		Password: password,
		Ticket:   "  " + ticket + "  ",
	})
	if errors.Is(err, ErrAdminExists) {
		t.Skip("disposable schema already contains an active administrator")
	}
	if err != nil {
		t.Fatal(err)
	}
	if result.ID == "" || result.Username != username || result.Nickname != nickname || result.Role != "admin" {
		t.Fatalf("unexpected result: %+v", result)
	}

	var hash, role, status, storedUsername, storedNickname string
	if err = db.QueryRowContext(ctx, "SELECT password_hash,role,status,username_normalized,nickname FROM users WHERE id=?", result.ID).
		Scan(&hash, &role, &status, &storedUsername, &storedNickname); err != nil {
		t.Fatal(err)
	}
	if hash == password || !strings.HasPrefix(hash, "$argon2id$") || role != "admin" || status != "active" ||
		storedUsername != username || storedNickname != nickname {
		t.Fatalf("unexpected stored administrator: hash=%q role=%q status=%q username=%q nickname=%q", hash, role, status, storedUsername, storedNickname)
	}

	identity, version, err := accounts.Login(ctx, "username", strings.ToUpper(username), password)
	if err != nil || identity.ID != result.ID || identity.Role != "admin" || identity.Nickname != nickname || version != 1 {
		t.Fatalf("administrator login: identity=%+v version=%d err=%v", identity, version, err)
	}

	var actor, actorRole, action, target, targetType, targetID, reason, requestID, auditResult string
	var detailsRaw, afterRaw string
	var beforeRaw sql.NullString
	if err = db.QueryRowContext(ctx, `SELECT actor,actor_role,action,target,target_type,target_id,reason,request_id,result,details,before_json,after_json
 FROM operation_audit WHERE action='admin.bootstrap' AND target_id=?`, result.ID).
		Scan(&actor, &actorRole, &action, &target, &targetType, &targetID, &reason, &requestID, &auditResult, &detailsRaw, &beforeRaw, &afterRaw); err != nil {
		t.Fatal(err)
	}
	if actor != "system" || actorRole != "system" || action != "admin.bootstrap" || target != result.ID ||
		targetType != "user" || targetID != result.ID || reason != ticket || requestID == "" || auditResult != "success" || beforeRaw.Valid {
		t.Fatalf("unexpected bootstrap audit: actor=%q actorRole=%q action=%q target=%q targetType=%q targetID=%q reason=%q requestID=%q result=%q before=%v",
			actor, actorRole, action, target, targetType, targetID, reason, requestID, auditResult, beforeRaw)
	}
	if strings.Contains(detailsRaw, password) || strings.Contains(afterRaw, password) {
		t.Fatal("bootstrap audit contains the plaintext password")
	}
	var details, after map[string]any
	if err = json.Unmarshal([]byte(detailsRaw), &details); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(afterRaw), &after); err != nil {
		t.Fatal(err)
	}
	if details["ticket"] != ticket || details["username"] != username || details["nickname"] != nickname {
		t.Fatalf("unexpected audit details: %#v", details)
	}
	if after["id"] != result.ID || after["username"] != username || after["nickname"] != nickname ||
		after["role"] != "admin" || after["status"] != "active" || after["revision"] != float64(1) {
		t.Fatalf("unexpected audit after state: %#v", after)
	}

	if _, err = accounts.CreateInitialAdmin(ctx, InitialAdminInput{
		Username: "second_" + suffix,
		Nickname: "第二个管理员",
		Password: password,
		Ticket:   ticket,
	}); !errors.Is(err, ErrAdminExists) {
		t.Fatalf("second bootstrap returned %v", err)
	}
}
