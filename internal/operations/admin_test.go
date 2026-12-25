package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	_ "github.com/go-sql-driver/mysql"
)

func TestOverviewRangeShanghaiCalendar(t *testing.T) {
	zone := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 31, 23, 59, 59, 999000000, zone)
	from, to, err := overviewRange(now, 7)
	if err != nil {
		t.Fatal(err)
	}
	wantFrom := time.Date(2026, 12, 25, 0, 0, 0, 0, zone).UnixMilli()
	wantTo := time.Date(2027, 1, 1, 0, 0, 0, 0, zone).UnixMilli()
	if from != wantFrom || to != wantTo || to-from != 7*day {
		t.Fatalf("range = %d..%d, want %d..%d", from, to, wantFrom, wantTo)
	}
	from30, to30, err := overviewRange(now, 30)
	if err != nil || to30-from30 != 30*day || Midnight(from30) != from30 || Midnight(to30) != to30 {
		t.Fatal("30 day range", from30, to30, err)
	}
	for _, days := range []int{0, 1, 8, 31, -7} {
		if _, _, err = overviewRange(now, days); !errors.Is(err, ErrInput) {
			t.Fatalf("days=%d accepted", days)
		}
	}
}

func TestAdminCursorParsing(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	at, gotID, err := parseUserCursor("1765900800000." + id)
	if err != nil || at != 1765900800000 || gotID != id {
		t.Fatal("user cursor", at, gotID, err)
	}
	for _, raw := range []string{"", id, "-1." + id, "1.bad", "1." + id + ".extra"} {
		if _, _, err = parseUserCursor(raw); !errors.Is(err, ErrInput) {
			t.Fatalf("user cursor %q accepted", raw)
		}
	}
	at, rowID, err := parseAuditCursor("1765900800000.42")
	if err != nil || at != 1765900800000 || rowID != 42 {
		t.Fatal("audit cursor", at, rowID, err)
	}
	for _, raw := range []string{"", ".1", "1.", "-1.2", "1.0", "1.-2", "1.a"} {
		if _, _, err = parseAuditCursor(raw); !errors.Is(err, ErrInput) {
			t.Fatalf("audit cursor %q accepted", raw)
		}
	}
}

func TestMaskContact(t *testing.T) {
	if got := maskContact("deleted", "+8613800138000", "", "", ""); got != "已注销" {
		t.Fatal("deleted contact", got)
	}
	cases := []struct {
		name                                     string
		status, verified, phone, email, username string
		want                                     string
	}{
		{"phone", "active", "+8613800138000", "", "", "", "138****8000"},
		{"email", "active", "alice@example.com", "", "", "", "a***@example.com"},
		{"short email", "active", "a@example.com", "", "", "", "*@example.com"},
		{"username", "active", "Alice Wong", "", "", "", "A***g"},
		{"fallback phone", "active", "", "+8613912345678", "x@example.com", "user", "139****5678"},
		{"fallback email", "active", "", "", "bob@example.com", "user", "b***@example.com"},
		{"fallback username", "active", "", "", "", "学习者", "学***者"},
		{"two runes", "disabled", "", "", "", "张三", "张*"},
	}
	for _, tc := range cases {
		if got := maskContact(tc.status, tc.verified, tc.phone, tc.email, tc.username); got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestContactExactSearch(t *testing.T) {
	if phone, email := contactExactSearch(" 13800138000 "); phone != "+8613800138000" || email != "" {
		t.Fatal("phone normalization", phone, email)
	}
	if phone, email := contactExactSearch("+8613900139000"); phone != "+8613900139000" || email != "" {
		t.Fatal("+86 phone", phone, email)
	}
	if phone, email := contactExactSearch("Alice@Example.COM"); phone != "" || email != "alice@example.com" {
		t.Fatal("email normalization", phone, email)
	}
	if phone, email := contactExactSearch("1380013800"); phone != "" || email != "" {
		t.Fatal("partial phone should not normalize", phone, email)
	}
	if phone, email := contactExactSearch("alice"); phone != "" || email != "" {
		t.Fatal("username should not normalize as contact", phone, email)
	}
}

func TestParseReportFilters(t *testing.T) {
	const staffID = "00000000-0000-4000-8000-000000000001"
	for _, reason := range []string{"", "rights", "abuse", "unsafe", "other"} {
		for _, assignee := range []string{"", "none", staffID} {
			gotReason, gotAssignee, err := parseReportFilters(true, reason, assignee)
			if err != nil || gotReason != reason || gotAssignee != assignee {
				t.Fatalf("valid filter %q %q: %q %q %v", reason, assignee, gotReason, gotAssignee, err)
			}
		}
	}
	for _, tc := range []struct {
		reason, assignee string
	}{
		{"spam", ""},
		{"", "not-a-uuid"},
		{"", staffID + "x"},
		{"rights", "all"},
	} {
		if _, _, err := parseReportFilters(true, tc.reason, tc.assignee); !errors.Is(err, ErrInput) {
			t.Fatalf("invalid filter %q %q accepted", tc.reason, tc.assignee)
		}
	}
	if reason, assignee, err := parseReportFilters(false, "", ""); err != nil || reason != "" || assignee != "" {
		t.Fatal("empty non-staff filter", reason, assignee, err)
	}
	if _, _, err := parseReportFilters(false, "rights", ""); !errors.Is(err, ErrInput) {
		t.Fatal("non-staff reason filter accepted")
	}
	if _, _, err := parseReportFilters(false, "", "none"); !errors.Is(err, ErrInput) {
		t.Fatal("non-staff assignee filter accepted")
	}
}

func TestValidateUserChange(t *testing.T) {
	actor := "00000000-0000-4000-8000-000000000001"
	targetID := "00000000-0000-4000-8000-000000000002"
	activeUser := adminUserState{ID: targetID, Role: "user", Status: "active", Revision: 1}
	activeAdmin := adminUserState{ID: targetID, Role: "admin", Status: "active", Revision: 1}
	if status, role, err := validateUserChange(actor, activeUser, AdminUserAction{Action: "disable"}, 2); err != nil || status != "disabled" || role != "user" {
		t.Fatal("disable user", status, role, err)
	}
	self := activeAdmin
	self.ID = actor
	if _, _, err := validateUserChange(actor, self, AdminUserAction{Action: "disable"}, 2); !errors.Is(err, ErrSelfAction) {
		t.Fatal("self disable", err)
	}
	if _, _, err := validateUserChange(actor, self, AdminUserAction{Action: "role", Role: "operator"}, 2); !errors.Is(err, ErrSelfAction) {
		t.Fatal("self role", err)
	}
	if _, _, err := validateUserChange(actor, activeAdmin, AdminUserAction{Action: "disable"}, 1); !errors.Is(err, ErrLastAdmin) {
		t.Fatal("last admin disable", err)
	}
	if _, _, err := validateUserChange(actor, activeAdmin, AdminUserAction{Action: "role", Role: "operator"}, 1); !errors.Is(err, ErrLastAdmin) {
		t.Fatal("last admin demote", err)
	}
	if status, role, err := validateUserChange(actor, activeAdmin, AdminUserAction{Action: "role", Role: "operator"}, 2); err != nil || status != "active" || role != "operator" {
		t.Fatal("demote admin", status, role, err)
	}
	if _, _, err := validateUserChange(actor, activeUser, AdminUserAction{Action: "role", Role: "user"}, 2); !errors.Is(err, ErrInput) {
		t.Fatal("same role", err)
	}
	disabled := activeUser
	disabled.Status = "disabled"
	if status, role, err := validateUserChange(actor, disabled, AdminUserAction{Action: "restore"}, 1); err != nil || status != "active" || role != "user" {
		t.Fatal("restore", status, role, err)
	}
	deleted := activeUser
	deleted.Status = "deleted"
	if _, _, err := validateUserChange(actor, deleted, AdminUserAction{Action: "restore"}, 1); !errors.Is(err, ErrInvalidState) {
		t.Fatal("restore deleted", err)
	}
}

func TestAuditCompatibilityHelpers(t *testing.T) {
	expectedTypes := map[string]string{
		"report.claim":       "report",
		"term.save":          "term",
		"content.publish":    "media_asset",
		"version.block":      "media_asset",
		"asset.terms":        "media_asset",
		"collection.publish": "collection",
		"config.update":      "config",
		"rules.update":       "platform_rule",
		"room.force_end":     "room",
		"user.role":          "user",
		"unknown.action":     "",
	}
	for action, want := range expectedTypes {
		if got := inferTargetType(action); got != want {
			t.Fatalf("%s target type = %q want %q", action, got, want)
		}
	}
	for _, targetType := range []string{"report", "term", "media_asset", "collection", "config", "platform_rule"} {
		condition, ok := legacyAuditTargetTypeFilter(targetType)
		if !ok || condition == "" || !strings.Contains(condition, "o.target_type") {
			t.Fatalf("legacy filter %s: %q %v", targetType, condition, ok)
		}
	}
	parsed := parseAuditJSON([]byte(`{"note":"ok","large":9007199254740993}`))
	object, ok := parsed.(map[string]any)
	if !ok || object["note"] != "ok" || object["large"] != json.Number("9007199254740993") {
		t.Fatal("JSON object parsing", parsed)
	}
	if parseAuditJSON(nil) != nil || parseAuditJSON([]byte("null")) != nil || parseAuditJSON([]byte("not-json")) != nil {
		t.Fatal("null and invalid JSON parsing")
	}
}

func TestMySQLAdminUsersAndAudit(t *testing.T) {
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
	service := New(db, 1024, 3)
	adminID, targetID, disabledOperatorID := uuid(), uuid(), uuid()
	suffix := strings.ReplaceAll(uuid(), "-", "")[:12]
	adminEmail := "admin-" + suffix + "@example.com"
	targetEmail := "target-" + suffix + "@example.com"
	disabledEmail := "disabled-op-" + suffix + "@example.com"
	adminNickname := "管理员" + suffix
	targetNickname := "测试用户" + suffix
	disabledNickname := "停用运营" + suffix
	reportUnassignedID, reportAssignedID := uuid(), uuid()
	hash, err := argon2id.CreateHash("AdminPass123!", argon2id.DefaultParams)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	lastSeen := now - 60000
	token := strings.Repeat("t", 31) + suffix
	sessionID := strings.ReplaceAll(uuid(), "-", "")
	defer func() {
		_, _ = db.Exec("DELETE FROM sessions WHERE token=?", token)
		_, _ = db.Exec("DELETE FROM reports WHERE id IN (?,?)", reportUnassignedID, reportAssignedID)
		_, _ = db.Exec("DELETE FROM account_sessions WHERE user_id IN (?,?,?)", adminID, targetID, disabledOperatorID)
		_, _ = db.Exec("DELETE FROM operation_audit WHERE actor IN (?,?,?) OR target_id IN (?,?,?)", adminID, targetID, disabledOperatorID, adminID, targetID, disabledOperatorID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN (?,?,?)", adminID, targetID, disabledOperatorID)
	}()
	for _, row := range []struct {
		id, email, nickname, role, status string
		created                           int64
	}{
		{adminID, adminEmail, adminNickname, "admin", "active", now - 1000},
		{targetID, targetEmail, targetNickname, "user", "active", now},
		{disabledOperatorID, disabledEmail, disabledNickname, "operator", "disabled", now + 1},
	} {
		_, err = db.ExecContext(ctx, "INSERT INTO users(id,email_normalized,username_normalized,verified_contact,nickname,password_hash,status,role,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,?,?,?,?)",
			row.id, row.email, row.id, row.email, row.nickname, hash, row.status, row.role, row.created, row.created)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.ExecContext(ctx, "INSERT INTO sessions(token,data,expiry) VALUES(?,?,?)", token, []byte("{}"), time.Now().UTC().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, "INSERT INTO account_sessions(id,user_id,token_hash,device_name,auth_version,created_at_ms,last_seen_ms) VALUES(?,?,?,'test',1,?,?)", sessionID, targetID, token, now, lastSeen)
	if err != nil {
		t.Fatal(err)
	}

	overview, err := service.AdminOverview(ctx, 7)
	if err != nil || overview.RangeDays != 7 || len(overview.Trend) != 7 || len(overview.Queue) > 12 || overview.FromMS != Midnight(overview.FromMS) || overview.ToMS-overview.FromMS != 7*day {
		t.Fatal("overview", overview, err)
	}
	if _, err = service.AdminOverview(ctx, 14); !errors.Is(err, ErrInput) {
		t.Fatal("invalid overview range", err)
	}

	page, err := service.AdminUsers(ctx, url.Values{"q": {targetEmail}})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != targetID || page.Items[0].Contact != maskEmail(targetEmail) || page.NextCursor != "" {
		t.Fatal("user search", page, err)
	}
	partialEmail, err := service.AdminUsers(ctx, url.Values{"q": {targetEmail[:8]}})
	if err != nil || len(partialEmail.Items) != 0 {
		t.Fatal("partial email must not traverse contacts", partialEmail, err)
	}
	detail, err := service.AdminUser(ctx, targetID)
	if err != nil || detail.ActiveSessions != 1 || detail.LastSeenMS != lastSeen || detail.Revision != 1 || detail.Status != "active" || len(detail.Audit) != 0 {
		t.Fatal("user detail", detail, err)
	}

	staffBefore, err := service.AdminStaff(ctx)
	if err != nil {
		t.Fatal("staff before promotion", err)
	}
	staffPositions := func(page AdminStaffPage) map[string]int {
		positions := make(map[string]int, len(page.Items))
		for i, member := range page.Items {
			positions[member.ID] = i
		}
		return positions
	}
	beforePositions := staffPositions(staffBefore)
	if _, ok := beforePositions[adminID]; !ok {
		t.Fatal("active admin missing from staff")
	}
	if _, ok := beforePositions[targetID]; ok {
		t.Fatal("ordinary user appeared in staff")
	}
	if _, ok := beforePositions[disabledOperatorID]; ok {
		t.Fatal("disabled operator appeared in staff")
	}

	if _, err = service.AdminUpdateUser(ctx, adminID, targetID, AdminUserAction{Revision: 99, Action: "disable", Reason: "冲突测试"}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision", err)
	}
	disabled, err := service.AdminUpdateUser(ctx, adminID, targetID, AdminUserAction{Revision: 1, Action: "disable", Reason: "风控核验"})
	if err != nil || disabled.Status != "disabled" || disabled.Role != "user" || disabled.Revision != 2 {
		t.Fatal("disable user", disabled, err)
	}
	var authVersion, liveSessions int
	if err = db.QueryRowContext(ctx, "SELECT auth_version FROM users WHERE id=?", targetID).Scan(&authVersion); err != nil || authVersion != 2 {
		t.Fatal("auth version after disable", authVersion, err)
	}
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions s JOIN account_sessions d ON d.token_hash=s.token WHERE d.user_id=?", targetID).Scan(&liveSessions); err != nil || liveSessions != 0 {
		t.Fatal("sessions after disable", liveSessions, err)
	}
	detail, err = service.AdminUser(ctx, targetID)
	if err != nil || detail.Revision != 2 || len(detail.Audit) != 1 || detail.Audit[0].Action != "user.disable" || detail.Audit[0].Reason != "风控核验" {
		t.Fatal("user detail audit", detail, err)
	}

	audits, err := service.AdminAuditLogs(ctx, url.Values{
		"actor": {adminID}, "action": {"user.disable"}, "target_type": {"user"}, "target_id": {targetID}, "result": {"success"},
	})
	if err != nil || len(audits.Items) != 1 {
		t.Fatal("disable audit", audits, err)
	}
	entry := audits.Items[0]
	if entry.ActorName != adminNickname || entry.ActorRole != "admin" || entry.Reason != "风控核验" || entry.RequestID == "" || entry.Result != "success" {
		t.Fatal("audit metadata", entry)
	}
	if details, ok := entry.Details.(map[string]any); !ok || details["reason"] != "风控核验" {
		t.Fatal("audit details", entry.Details)
	}
	if before, ok := entry.BeforeJSON.(map[string]any); !ok || before["status"] != "active" {
		t.Fatal("audit before", entry.BeforeJSON)
	}
	if after, ok := entry.AfterJSON.(map[string]any); !ok || after["status"] != "disabled" {
		t.Fatal("audit after", entry.AfterJSON)
	}

	restored, err := service.AdminUpdateUser(ctx, adminID, targetID, AdminUserAction{Revision: 2, Action: "restore", Reason: "核验通过"})
	if err != nil || restored.Status != "active" || restored.Revision != 3 {
		t.Fatal("restore user", restored, err)
	}
	if _, err = service.AdminUpdateUser(ctx, adminID, targetID, AdminUserAction{Revision: 3, Action: "role", Role: "operator", Reason: "调整角色", CurrentPassword: "wrong-password"}); !errors.Is(err, ErrReauthFailed) {
		t.Fatal("wrong password", err)
	}
	promoted, err := service.AdminUpdateUser(ctx, adminID, targetID, AdminUserAction{Revision: 3, Action: "role", Role: "operator", Reason: "调整角色", CurrentPassword: "AdminPass123!"})
	if err != nil || promoted.Role != "operator" || promoted.Status != "active" || promoted.Revision != 4 {
		t.Fatal("role change", promoted, err)
	}
	if err = db.QueryRowContext(ctx, "SELECT auth_version FROM users WHERE id=?", targetID).Scan(&authVersion); err != nil || authVersion != 4 {
		t.Fatal("auth version after role change", authVersion, err)
	}
	staffAfter, err := service.AdminStaff(ctx)
	if err != nil || staffAfter.NextCursor != "" {
		t.Fatal("staff after promotion", staffAfter, err)
	}
	afterPositions := staffPositions(staffAfter)
	adminPosition, adminOK := afterPositions[adminID]
	operatorPosition, operatorOK := afterPositions[targetID]
	if !adminOK || !operatorOK || operatorPosition <= adminPosition {
		t.Fatal("promoted operator missing or not ordered after admins", afterPositions)
	}
	if _, ok := afterPositions[disabledOperatorID]; ok {
		t.Fatal("disabled operator appeared in staff after promotion")
	}

	for _, report := range []struct {
		id, reason, assignee string
		created              int64
	}{
		{reportUnassignedID, "rights", "", now + 10},
		{reportAssignedID, "abuse", adminID, now + 20},
	} {
		if _, err = db.ExecContext(ctx, "INSERT INTO reports(id,reporter,operation_id,kind,target_id,title,reason,detail,status,assignee,created_at_ms) VALUES(?,?,?,'asset',?,?,?,?, 'open',?,?)",
			report.id, targetID, uuid(), uuid(), "举报筛选测试", report.reason, "测试材料", report.assignee, report.created); err != nil {
			t.Fatal(err)
		}
	}
	unassigned, err := service.Reports(ctx, adminID, true, reportUnassignedID, url.Values{"reason": {"rights"}, "assignee": {"none"}})
	if err != nil || len(unassigned) != 1 || unassigned[0]["assignee"] != "" || unassigned[0]["reason"] != "rights" {
		t.Fatal("unassigned report filter", unassigned, err)
	}
	if mismatched, err := service.Reports(ctx, adminID, true, reportUnassignedID, url.Values{"reason": {"abuse"}}); err != nil || len(mismatched) != 0 {
		t.Fatal("reason filter mismatch", mismatched, err)
	}
	assigned, err := service.Reports(ctx, adminID, true, reportAssignedID, url.Values{"reason": {"abuse"}, "assignee": {adminID}})
	if err != nil || len(assigned) != 1 || assigned[0]["assignee"] != adminID || assigned[0]["reason"] != "abuse" {
		t.Fatal("assigned report filter", assigned, err)
	}
	reportPage, err := service.AdminReports(ctx, adminID, reportUnassignedID, url.Values{"reason": {"rights"}, "assignee": {"none"}})
	if err != nil || len(reportPage.Items) != 1 || reportPage.Items[0]["id"] != reportUnassignedID || reportPage.NextCursor != "" {
		t.Fatal("admin report page", reportPage, err)
	}
	reporterView, err := service.Reports(ctx, targetID, false, reportUnassignedID, nil)
	if err != nil || len(reporterView) != 1 || reporterView[0]["assignee"] != nil {
		t.Fatal("reporter report should hide assignee", reporterView, err)
	}
	for _, query := range []url.Values{
		{"reason": {"spam"}},
		{"assignee": {"not-a-uuid"}},
		{"assignee": {"all"}},
	} {
		if _, err = service.Reports(ctx, adminID, true, "", query); !errors.Is(err, ErrInput) {
			t.Fatalf("invalid report filter %v accepted", query)
		}
	}
	if _, err = service.Reports(ctx, targetID, false, "", url.Values{"reason": {"rights"}}); !errors.Is(err, ErrInput) {
		t.Fatal("non-staff report filter accepted")
	}

	legacyTarget := "legacy-" + suffix
	legacyAt := now + 50
	if _, err = db.ExecContext(ctx, "INSERT INTO operation_audit(actor,action,target,details,at_ms) VALUES(?,?,?,?,?)", targetID, "report.claim", legacyTarget, `{"note":"旧记录"}`, legacyAt); err != nil {
		t.Fatal(err)
	}
	legacy, err := service.AdminAuditLogs(ctx, url.Values{
		"actor": {targetID}, "action": {"report.claim"}, "target_type": {"report"}, "target_id": {legacyTarget},
	})
	if err != nil || len(legacy.Items) != 1 {
		t.Fatal("legacy audit", legacy, err)
	}
	old := legacy.Items[0]
	if old.ActorName != targetNickname || old.ActorRole != "operator" || old.TargetType != "report" || old.TargetID != legacyTarget || old.BeforeJSON != nil || old.AfterJSON != nil {
		t.Fatal("legacy audit compatibility", old)
	}
	if details, ok := old.Details.(map[string]any); !ok || details["note"] != "旧记录" {
		t.Fatal("legacy details", old.Details)
	}
}
