package operations

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
)

var (
	ErrLastAdmin      = errors.New("last active administrator")
	ErrSelfAction     = errors.New("self action forbidden")
	ErrReauthFailed   = errors.New("reauthentication failed")
	ErrInvalidState   = errors.New("invalid user state")
	ErrAdminForbidden = errors.New("administrator role required")
)

type AdminMetrics struct {
	ActiveRooms          int64 `json:"active_rooms"`
	PendingContent       int64 `json:"pending_content"`
	PendingReports       int64 `json:"pending_reports"`
	StorageUsedBytes     int64 `json:"storage_used_bytes"`
	StorageReservedBytes int64 `json:"storage_reserved_bytes"`
}

type AdminTodos struct {
	PendingContent   int64 `json:"pending_content"`
	PendingReports   int64 `json:"pending_reports"`
	UnclaimedReports int64 `json:"unclaimed_reports"`
	AbnormalTasks    int64 `json:"abnormal_tasks"`
	OverdueContent   int64 `json:"overdue_content"`
	OverdueReports   int64 `json:"overdue_reports"`
	OverdueTasks     int64 `json:"overdue_tasks"`
}

type AdminTrendPoint struct {
	DayStartMS  int64 `json:"day_start_ms"`
	ActiveRooms int64 `json:"active_rooms"`
	Submissions int64 `json:"submissions"`
	Reports     int64 `json:"reports"`
}

type AdminQueueItem struct {
	Type               string `json:"type"`
	ID                 string `json:"id"`
	AssetID            string `json:"asset_id"`
	VersionID          string `json:"version_id"`
	PlaybackResourceID string `json:"playback_resource_id,omitempty"`
	Title              string `json:"title"`
	Submitter          string `json:"submitter"`
	Status             string `json:"status"`
	CreatedAtMS        int64  `json:"created_at_ms"`
	Revision           int64  `json:"revision"`
}

type AdminOverview struct {
	GeneratedAtMS int64             `json:"generated_at_ms"`
	RangeDays     int               `json:"range_days"`
	FromMS        int64             `json:"from_ms"`
	ToMS          int64             `json:"to_ms"`
	Metrics       AdminMetrics      `json:"metrics"`
	Todos         AdminTodos        `json:"todos"`
	Trend         []AdminTrendPoint `json:"trend"`
	Queue         []AdminQueueItem  `json:"queue"`
}

func overviewRange(now time.Time, days int) (int64, int64, error) {
	if days != 7 && days != 30 {
		return 0, 0, ErrInput
	}
	to := Midnight(now.UnixMilli()) + day
	return to - int64(days)*day, to, nil
}

func (s *Service) AdminOverview(ctx context.Context, days int) (AdminOverview, error) {
	now := time.Now()
	from, to, err := overviewRange(now, days)
	if err != nil {
		return AdminOverview{}, err
	}
	nowMS := now.UnixMilli()
	overdueCutoff := nowMS - 24*int64(time.Hour/time.Millisecond)
	stalledCutoff := nowMS - 30*int64(time.Minute/time.Millisecond)

	var activeRooms, pendingAssets, pendingVersions, pendingReports, unclaimedReports int64
	var overdueContent, overdueReports, abnormalTasks, overdueTasks, usedBytes, reservedBytes int64
	err = s.db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM rooms WHERE status='active'),
 (SELECT COUNT(*) FROM media_assets a WHERE a.publication_status='pending' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL),
 (SELECT COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.lifecycle='pending' AND v.blocked=0 AND a.publication_status='published' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL AND a.playback_blocked=0),
 (SELECT COUNT(*) FROM reports WHERE status IN ('open','processing','ending')),
 (SELECT COUNT(*) FROM reports WHERE status='open'),
 (SELECT COUNT(*) FROM reports WHERE status IN ('open','processing','ending') AND created_at_ms<?),
 (SELECT COUNT(*) FROM media_assets a WHERE a.publication_status='pending' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL AND a.created_at_ms<?)
 + (SELECT COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.lifecycle='pending' AND v.blocked=0 AND a.publication_status='published' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL AND a.playback_blocked=0 AND v.created_at_ms<?),
 (SELECT COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE a.deleted_at_ms IS NULL AND v.lifecycle<>'cancelled' AND (v.status='failed' OR v.storage_state='cleanup' OR (v.status IN ('uploading','processing') AND v.updated_at_ms<?))),
 (SELECT COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE a.deleted_at_ms IS NULL AND v.lifecycle<>'cancelled' AND (v.status='failed' OR v.storage_state='cleanup' OR v.status IN ('uploading','processing')) AND COALESCE(v.failed_at_ms,v.updated_at_ms)<?),
 COALESCE((SELECT SUM(IF(v.status='ready',v.expected_size_bytes,0)) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.expected_size_bytes>0 AND v.storage_state<>'released'),0),
 COALESCE((SELECT SUM(IF(v.status<>'ready',v.expected_size_bytes,0)) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.expected_size_bytes>0 AND v.storage_state<>'released'),0)`,
		overdueCutoff, overdueCutoff, overdueCutoff, stalledCutoff, overdueCutoff,
	).Scan(&activeRooms, &pendingAssets, &pendingVersions, &pendingReports, &unclaimedReports, &overdueReports, &overdueContent, &abnormalTasks, &overdueTasks, &usedBytes, &reservedBytes)
	if err != nil {
		return AdminOverview{}, err
	}
	pendingContent := pendingAssets + pendingVersions
	overview := AdminOverview{
		GeneratedAtMS: nowMS,
		RangeDays:     days,
		FromMS:        from,
		ToMS:          to,
		Metrics: AdminMetrics{
			ActiveRooms: activeRooms, PendingContent: pendingContent, PendingReports: pendingReports,
			StorageUsedBytes: usedBytes, StorageReservedBytes: reservedBytes,
		},
		Todos: AdminTodos{
			PendingContent: pendingContent, PendingReports: pendingReports, UnclaimedReports: unclaimedReports,
			AbnormalTasks: abnormalTasks, OverdueContent: overdueContent, OverdueReports: overdueReports, OverdueTasks: overdueTasks,
		},
		Trend: make([]AdminTrendPoint, 0, days),
		Queue: make([]AdminQueueItem, 0, 12),
	}
	trendIndex := make(map[int64]int, days)
	for start := from; start < to; start += day {
		trendIndex[start] = len(overview.Trend)
		overview.Trend = append(overview.Trend, AdminTrendPoint{DayStartMS: start})
	}
	if err = s.loadTrend(ctx, `SELECT FLOOR((created_at_ms+28800000)/86400000)*86400000-28800000 bucket,COUNT(DISTINCT room_id) FROM room_events WHERE created_at_ms>=? AND created_at_ms<? AND (event_type LIKE 'playback.%' OR event_type LIKE '%annotation%' OR event_type LIKE '%message%' OR event_type LIKE '%media.changed%') GROUP BY bucket`, from, to, trendIndex, overview.Trend, func(p *AdminTrendPoint, n int64) { p.ActiveRooms = n }); err != nil {
		return AdminOverview{}, err
	}
	if err = s.loadTrend(ctx, `SELECT FLOOR((v.created_at_ms+28800000)/86400000)*86400000-28800000 bucket,COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.created_at_ms>=? AND v.created_at_ms<? AND a.peer_room_id IS NULL GROUP BY bucket`, from, to, trendIndex, overview.Trend, func(p *AdminTrendPoint, n int64) { p.Submissions = n }); err != nil {
		return AdminOverview{}, err
	}
	if err = s.loadTrend(ctx, `SELECT FLOOR((created_at_ms+28800000)/86400000)*86400000-28800000 bucket,COUNT(*) FROM reports WHERE created_at_ms>=? AND created_at_ms<? GROUP BY bucket`, from, to, trendIndex, overview.Trend, func(p *AdminTrendPoint, n int64) { p.Reports = n }); err != nil {
		return AdminOverview{}, err
	}
	quarters := []string{
		"SELECT 'content' AS `type`,a.id,a.id asset_id,COALESCE(a.current_version_id,'') version_id,COALESCE(cv.playback_resource_id,'') playback_resource_id,a.title,COALESCE(u.nickname,'') submitter,a.publication_status status,a.created_at_ms,a.revision FROM media_assets a LEFT JOIN media_versions cv ON cv.id=a.current_version_id LEFT JOIN users u ON u.id=a.owner_id WHERE a.publication_status='pending' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL ORDER BY a.created_at_ms,a.id LIMIT 12",
		"SELECT 'version' AS `type`,v.id,a.id asset_id,v.id version_id,v.playback_resource_id playback_resource_id,a.title,COALESCE(u.nickname,'') submitter,v.lifecycle status,v.created_at_ms,a.revision FROM media_versions v JOIN media_assets a ON a.id=v.asset_id LEFT JOIN users u ON u.id=a.owner_id WHERE v.lifecycle='pending' AND v.blocked=0 AND a.publication_status='published' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL AND a.playback_blocked=0 ORDER BY v.created_at_ms,v.id LIMIT 12",
		"SELECT 'report' AS `type`,r.id,IF(r.kind='asset',r.target_id,'') asset_id,IF(r.kind='asset',r.version_id,'') version_id,IF(r.kind='asset',COALESCE(rv.playback_resource_id,''),'') playback_resource_id,r.title,COALESCE(u.nickname,'') submitter,r.status,r.created_at_ms,r.revision FROM reports r LEFT JOIN users u ON u.id=r.reporter LEFT JOIN media_versions rv ON rv.id=r.version_id WHERE r.status IN ('open','processing','ending') ORDER BY r.created_at_ms,r.id LIMIT 12",
		"SELECT 'abnormal' AS `type`,v.id,a.id asset_id,v.id version_id,v.playback_resource_id playback_resource_id,a.title,u.nickname submitter,CASE WHEN v.status='failed' THEN 'failed' WHEN v.storage_state='cleanup' THEN 'cleanup' ELSE 'stalled' END status,COALESCE(v.failed_at_ms,v.updated_at_ms) created_at_ms,a.revision FROM media_versions v JOIN media_assets a ON a.id=v.asset_id JOIN users u ON u.id=a.owner_id WHERE a.deleted_at_ms IS NULL AND v.lifecycle<>'cancelled' AND (v.status='failed' OR v.storage_state='cleanup' OR (v.status IN ('uploading','processing') AND v.updated_at_ms<?)) ORDER BY created_at_ms,v.id LIMIT 12",
	}
	for i, query := range quarters {
		args := []any{}
		if i == len(quarters)-1 {
			args = append(args, stalledCutoff)
		}
		items, e := s.queueRows(ctx, query, args...)
		if e != nil {
			return AdminOverview{}, e
		}
		overview.Queue = append(overview.Queue, items...)
	}
	sort.Slice(overview.Queue, func(i, j int) bool {
		if overview.Queue[i].CreatedAtMS != overview.Queue[j].CreatedAtMS {
			return overview.Queue[i].CreatedAtMS < overview.Queue[j].CreatedAtMS
		}
		if overview.Queue[i].Type != overview.Queue[j].Type {
			return overview.Queue[i].Type < overview.Queue[j].Type
		}
		return overview.Queue[i].ID < overview.Queue[j].ID
	})
	if len(overview.Queue) > 12 {
		overview.Queue = overview.Queue[:12]
	}
	return overview, nil
}

func (s *Service) loadTrend(ctx context.Context, query string, from, to int64, index map[int64]int, trend []AdminTrendPoint, assign func(*AdminTrendPoint, int64)) error {
	rows, err := s.db.QueryContext(ctx, query, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bucket, amount int64
		if err = rows.Scan(&bucket, &amount); err != nil {
			return err
		}
		if position, ok := index[bucket]; ok {
			assign(&trend[position], amount)
		}
	}
	return rows.Err()
}

func (s *Service) queueRows(ctx context.Context, query string, args ...any) ([]AdminQueueItem, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AdminQueueItem{}
	for rows.Next() {
		var item AdminQueueItem
		if err = rows.Scan(&item.Type, &item.ID, &item.AssetID, &item.VersionID, &item.PlaybackResourceID, &item.Title, &item.Submitter, &item.Status, &item.CreatedAtMS, &item.Revision); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type AdminUser struct {
	ID          string `json:"id"`
	Nickname    string `json:"nickname"`
	Role        string `json:"role"`
	Status      string `json:"status"`
	Contact     string `json:"contact"`
	Revision    int64  `json:"revision"`
	CreatedAtMS int64  `json:"created_at_ms"`
	UpdatedAtMS int64  `json:"updated_at_ms"`
	LastSeenMS  int64  `json:"last_seen_ms"`
}

type AdminUserPage struct {
	Items      []AdminUser `json:"items"`
	NextCursor string      `json:"next_cursor"`
}

type AdminUserDetail struct {
	AdminUser
	OwnedRooms     int64           `json:"owned_rooms"`
	OwnedAssets    int64           `json:"owned_assets"`
	ActiveSessions int64           `json:"active_sessions"`
	ReportsCount   int64           `json:"reports_count"`
	Audit          []AdminAuditLog `json:"audit"`
}

type AdminUserAction struct {
	Revision        int64  `json:"revision"`
	Action          string `json:"action"`
	Role            string `json:"role"`
	Reason          string `json:"reason"`
	CurrentPassword string `json:"current_password"`
}

type AdminUserResult struct {
	ID       string `json:"id"`
	Role     string `json:"role"`
	Status   string `json:"status"`
	Revision int64  `json:"revision"`
}

func parseUserCursor(cursor string) (int64, string, error) {
	stamp, id, ok := strings.Cut(cursor, ".")
	if !ok || !identifier.MatchString(id) {
		return 0, "", ErrInput
	}
	ms, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || ms < 0 {
		return 0, "", ErrInput
	}
	return ms, id, nil
}

func parseAuditCursor(cursor string) (int64, int64, error) {
	stamp, id, ok := strings.Cut(cursor, ".")
	if !ok || id == "" {
		return 0, 0, ErrInput
	}
	ms, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || ms < 0 {
		return 0, 0, ErrInput
	}
	rowID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || rowID <= 0 {
		return 0, 0, ErrInput
	}
	return ms, rowID, nil
}

func isPhoneContact(value string) bool {
	value = strings.TrimPrefix(strings.TrimSpace(value), "+86")
	if len(value) != 11 || value[0] != '1' {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func maskPhone(phone string) string {
	phone = strings.TrimPrefix(strings.TrimSpace(phone), "+86")
	runes := []rune(phone)
	if len(runes) >= 7 {
		return string(runes[:3]) + "****" + string(runes[len(runes)-4:])
	}
	return strings.Repeat("*", len(runes))
}

func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		return "***"
	}
	local := []rune(email[:at])
	if len(local) >= 2 {
		return string(local[0]) + "***" + email[at:]
	}
	return "*" + email[at:]
}

func maskUsername(username string) string {
	runes := []rune(strings.TrimSpace(username))
	switch len(runes) {
	case 0:
		return ""
	case 1:
		return "*"
	case 2:
		return string(runes[0]) + "*"
	default:
		return string(runes[0]) + "***" + string(runes[len(runes)-1])
	}
}

func maskContact(status, verified, phone, email, username string) string {
	if status == "deleted" {
		return "已注销"
	}
	verified = strings.TrimSpace(verified)
	switch {
	case isPhoneContact(verified):
		return maskPhone(verified)
	case strings.Contains(verified, "@"):
		return maskEmail(verified)
	case verified != "":
		return maskUsername(verified)
	case phone != "":
		return maskPhone(phone)
	case email != "":
		return maskEmail(email)
	default:
		return maskUsername(username)
	}
}

type rowScanner interface {
	Scan(...any) error
}

func scanAdminUser(scanner rowScanner) (AdminUser, error) {
	var user AdminUser
	var phone, email, username, verified sql.NullString
	err := scanner.Scan(&user.ID, &user.Nickname, &user.Role, &user.Status, &phone, &email, &username, &verified, &user.Revision, &user.CreatedAtMS, &user.UpdatedAtMS, &user.LastSeenMS)
	if err != nil {
		return AdminUser{}, err
	}
	user.Contact = maskContact(user.Status, verified.String, phone.String, email.String, username.String)
	return user, nil
}

func contactExactSearch(search string) (string, string) {
	search = strings.TrimSpace(search)
	if strings.Contains(search, "@") {
		return "", strings.ToLower(search)
	}
	phone := strings.TrimPrefix(search, "+86")
	if isPhoneContact(phone) {
		return "+86" + phone, ""
	}
	return "", ""
}

func (s *Service) AdminUsers(ctx context.Context, q url.Values) (AdminUserPage, error) {
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	status := strings.TrimSpace(q.Get("status"))
	role := strings.TrimSpace(q.Get("role"))
	if utf8.RuneCountInString(search) > 254 ||
		status != "" && status != "active" && status != "disabled" && status != "deleted" ||
		role != "" && role != "user" && role != "operator" && role != "admin" {
		return AdminUserPage{}, ErrInput
	}
	before, cursorID := int64(math.MaxInt64), "ffffffff-ffff-ffff-ffff-ffffffffffff"
	if raw := strings.TrimSpace(q.Get("cursor")); raw != "" {
		var err error
		before, cursorID, err = parseUserCursor(raw)
		if err != nil {
			return AdminUserPage{}, err
		}
	}
	phone, email := contactExactSearch(search)
	rows, err := s.db.QueryContext(ctx, `SELECT u.id,u.nickname,u.role,u.status,u.phone_e164,u.email_normalized,u.username_normalized,u.verified_contact,u.revision,u.created_at_ms,u.updated_at_ms,
 COALESCE((SELECT MAX(d.last_seen_ms) FROM account_sessions d WHERE d.user_id=u.id),0)
 FROM users u
 WHERE (?='' OR u.id=? OR (?<>'' AND u.phone_e164=?) OR (?<>'' AND u.email_normalized=?) OR LOCATE(?,LOWER(u.nickname))>0 OR LOCATE(?,LOWER(COALESCE(u.username_normalized,'')))>0)
 AND (?='' OR u.status=?) AND (?='' OR u.role=?) AND (u.created_at_ms,u.id)<(?,?)
 ORDER BY u.created_at_ms DESC,u.id DESC LIMIT 31`,
		search, search, phone, phone, email, email, search, search, status, status, role, role, before, cursorID)
	if err != nil {
		return AdminUserPage{}, err
	}
	defer rows.Close()
	page := AdminUserPage{Items: []AdminUser{}}
	for rows.Next() {
		user, e := scanAdminUser(rows)
		if e != nil {
			return AdminUserPage{}, e
		}
		page.Items = append(page.Items, user)
	}
	if err = rows.Err(); err != nil {
		return AdminUserPage{}, err
	}
	if len(page.Items) > 30 {
		page.Items = page.Items[:30]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = fmt.Sprintf("%d.%s", last.CreatedAtMS, last.ID)
	}
	return page, nil
}

func (s *Service) AdminUser(ctx context.Context, id string) (AdminUserDetail, error) {
	if !identifier.MatchString(id) {
		return AdminUserDetail{}, ErrInput
	}
	var detail AdminUserDetail
	var phone, email, username, verified sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT u.id,u.nickname,u.role,u.status,u.phone_e164,u.email_normalized,u.username_normalized,u.verified_contact,u.revision,u.created_at_ms,u.updated_at_ms,
 COALESCE((SELECT MAX(d.last_seen_ms) FROM account_sessions d WHERE d.user_id=u.id),0),
 (SELECT COUNT(*) FROM rooms r WHERE r.owner_id=u.id),
 (SELECT COUNT(*) FROM media_assets a WHERE a.owner_id=u.id AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL),
 (SELECT COUNT(*) FROM account_sessions d JOIN sessions s ON s.token=d.token_hash WHERE d.user_id=u.id AND d.auth_version=u.auth_version AND s.expiry>?),
 (SELECT COUNT(*) FROM reports r WHERE r.reporter=u.id)
 FROM users u WHERE u.id=?`, time.Now().UTC(), id).Scan(
		&detail.ID, &detail.Nickname, &detail.Role, &detail.Status, &phone, &email, &username, &verified,
		&detail.Revision, &detail.CreatedAtMS, &detail.UpdatedAtMS, &detail.LastSeenMS,
		&detail.OwnedRooms, &detail.OwnedAssets, &detail.ActiveSessions, &detail.ReportsCount,
	)
	if err != nil {
		return AdminUserDetail{}, err
	}
	detail.Contact = maskContact(detail.Status, verified.String, phone.String, email.String, username.String)
	audit, err := s.recentUserAudit(ctx, detail.ID, 6)
	if err != nil {
		return AdminUserDetail{}, err
	}
	detail.Audit = audit
	return detail, nil
}

type AdminStaffMember struct {
	ID       string `json:"id"`
	Nickname string `json:"nickname"`
	Role     string `json:"role"`
}

type AdminStaffPage struct {
	Items      []AdminStaffMember `json:"items"`
	NextCursor string             `json:"next_cursor"`
}

func (s *Service) AdminStaff(ctx context.Context) (AdminStaffPage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,nickname,role FROM users
 WHERE status='active' AND role IN ('operator','admin')
 ORDER BY CASE role WHEN 'admin' THEN 0 ELSE 1 END,nickname,id`)
	if err != nil {
		return AdminStaffPage{}, err
	}
	defer rows.Close()
	page := AdminStaffPage{Items: []AdminStaffMember{}}
	for rows.Next() {
		var member AdminStaffMember
		if err = rows.Scan(&member.ID, &member.Nickname, &member.Role); err != nil {
			return AdminStaffPage{}, err
		}
		page.Items = append(page.Items, member)
	}
	return page, rows.Err()
}

type adminUserState struct {
	ID           string
	Role         string
	Status       string
	Revision     int64
	PasswordHash string
}

func validateUserChange(actorID string, target adminUserState, action AdminUserAction, activeAdmins int64) (string, string, error) {
	switch action.Action {
	case "disable":
		if target.ID == actorID {
			return "", "", ErrSelfAction
		}
		if target.Status != "active" {
			return "", "", ErrInvalidState
		}
		if target.Role == "admin" && activeAdmins <= 1 {
			return "", "", ErrLastAdmin
		}
		return "disabled", target.Role, nil
	case "restore":
		if target.Status != "disabled" {
			return "", "", ErrInvalidState
		}
		return "active", target.Role, nil
	case "role":
		if target.ID == actorID {
			return "", "", ErrSelfAction
		}
		if action.Role != "user" && action.Role != "operator" && action.Role != "admin" {
			return "", "", ErrInput
		}
		if target.Status != "active" {
			return "", "", ErrInvalidState
		}
		if target.Role == action.Role {
			return "", "", ErrInput
		}
		if target.Role == "admin" && activeAdmins <= 1 {
			return "", "", ErrLastAdmin
		}
		return target.Status, action.Role, nil
	default:
		return "", "", ErrInput
	}
}

func verifyActorPassword(ctx context.Context, db *sql.DB, actor, password string) (string, error) {
	if password == "" || len(password) > 1024 || !utf8.ValidString(password) {
		return "", ErrReauthFailed
	}
	var hash string
	if err := db.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id=? AND role='admin' AND status='active'", actor).Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrReauthFailed
		}
		return "", err
	}
	match, err := argon2id.ComparePasswordAndHash(password, hash)
	if err != nil || !match {
		return "", ErrReauthFailed
	}
	return hash, nil
}

func (s *Service) AdminUpdateUser(ctx context.Context, actorID, targetID string, in AdminUserAction) (AdminUserResult, error) {
	if !identifier.MatchString(actorID) || !identifier.MatchString(targetID) {
		return AdminUserResult{}, ErrInput
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if !validText(in.Reason, 500) || in.Revision < 1 {
		return AdminUserResult{}, ErrInput
	}
	switch in.Action {
	case "disable", "restore", "role":
	default:
		return AdminUserResult{}, ErrInput
	}
	if in.Action == "role" && in.Role != "user" && in.Role != "operator" && in.Role != "admin" {
		return AdminUserResult{}, ErrInput
	}
	if targetID == actorID && (in.Action == "disable" || in.Action == "role") {
		return AdminUserResult{}, ErrSelfAction
	}
	verifiedHash := ""
	if in.Action == "role" {
		var err error
		verifiedHash, err = verifyActorPassword(ctx, s.db, actorID, in.CurrentPassword)
		if err != nil {
			return AdminUserResult{}, err
		}
	}
	var result AdminUserResult
	err := s.write(ctx, func(tx *sql.Tx) error {
		adminRows, err := tx.QueryContext(ctx, "SELECT id,role,status,revision,password_hash FROM users WHERE role='admin' AND status='active' ORDER BY id FOR UPDATE")
		if err != nil {
			return err
		}
		activeAdmins := int64(0)
		var actor adminUserState
		foundActor := false
		for adminRows.Next() {
			var row adminUserState
			if err = adminRows.Scan(&row.ID, &row.Role, &row.Status, &row.Revision, &row.PasswordHash); err != nil {
				adminRows.Close()
				return err
			}
			activeAdmins++
			if row.ID == actorID {
				actor, foundActor = row, true
			}
		}
		if err = adminRows.Err(); err != nil {
			adminRows.Close()
			return err
		}
		adminRows.Close()
		if !foundActor {
			return ErrAdminForbidden
		}
		if in.Action == "role" && actor.PasswordHash != verifiedHash {
			return ErrReauthFailed
		}
		var target adminUserState
		if targetID == actorID {
			target = actor
		} else {
			err = tx.QueryRowContext(ctx, "SELECT id,role,status,revision FROM users WHERE id=? FOR UPDATE", targetID).Scan(&target.ID, &target.Role, &target.Status, &target.Revision)
			if err != nil {
				return err
			}
		}
		if target.Revision != in.Revision {
			return ErrConflict
		}
		newStatus, newRole, err := validateUserChange(actorID, target, in, activeAdmins)
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		updated, err := tx.ExecContext(ctx, "UPDATE users SET status=?,role=?,auth_version=auth_version+1,revision=revision+1,updated_at_ms=? WHERE id=? AND revision=?", newStatus, newRole, now, targetID, in.Revision)
		if err != nil {
			return err
		}
		if count, err := updated.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return ErrConflict
		}
		if _, err = tx.ExecContext(ctx, "DELETE s FROM sessions s JOIN account_sessions d ON d.token_hash=s.token WHERE d.user_id=?", targetID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM account_sessions WHERE user_id=?", targetID); err != nil {
			return err
		}
		if err = writeAudit(ctx, tx, actorID, "user."+in.Action, targetID, map[string]any{
			"action": in.Action, "reason": in.Reason,
		}, auditMeta{
			ActorRole: "admin", TargetType: "user", TargetID: targetID, Reason: in.Reason, RequestID: uuid(), Result: "success",
			Before: map[string]any{"id": target.ID, "role": target.Role, "status": target.Status, "revision": target.Revision},
			After:  map[string]any{"id": target.ID, "role": newRole, "status": newStatus, "revision": target.Revision + 1},
		}); err != nil {
			return err
		}
		result = AdminUserResult{ID: targetID, Role: newRole, Status: newStatus, Revision: target.Revision + 1}
		return nil
	})
	return result, err
}

type AdminAuditLog struct {
	ID         int64  `json:"id"`
	AtMS       int64  `json:"at_ms"`
	ActorID    string `json:"actor_id"`
	ActorName  string `json:"actor_name"`
	ActorRole  string `json:"actor_role"`
	Action     string `json:"action"`
	Target     string `json:"target"`
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	Reason     string `json:"reason"`
	RequestID  string `json:"request_id"`
	Result     string `json:"result"`
	Details    any    `json:"details"`
	BeforeJSON any    `json:"before_json"`
	AfterJSON  any    `json:"after_json"`
}

type AdminAuditPage struct {
	Items      []AdminAuditLog `json:"items"`
	NextCursor string          `json:"next_cursor"`
}

func parseAuditJSON(value any) any {
	if value == nil {
		return nil
	}
	var raw []byte
	switch typed := value.(type) {
	case []byte:
		raw = typed
	case string:
		raw = []byte(typed)
	default:
		return nil
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return nil
	}
	return parsed
}

func legacyAuditTargetTypeFilter(targetType string) (string, bool) {
	switch targetType {
	case "report":
		return "(o.target_type='report' OR (o.target_type='' AND o.action LIKE 'report.%'))", true
	case "term":
		return "(o.target_type='term' OR (o.target_type='' AND o.action LIKE 'term.%'))", true
	case "media_asset":
		return "(o.target_type='media_asset' OR (o.target_type='' AND (o.action='asset.terms' OR o.action='migration.public_version' OR o.action LIKE 'content.%' OR o.action LIKE 'version.%')))", true
	case "collection":
		return "(o.target_type='collection' OR (o.target_type='' AND o.action LIKE 'collection.%'))", true
	case "config":
		return "(o.target_type='config' OR (o.target_type='' AND o.action LIKE 'config.%'))", true
	case "platform_rule":
		return "(o.target_type='platform_rule' OR (o.target_type='' AND o.action LIKE 'rules.%'))", true
	case "room":
		return "(o.target_type='room' OR (o.target_type='' AND o.action LIKE 'room.%'))", true
	case "user":
		return "(o.target_type='user' OR (o.target_type='' AND o.action LIKE 'user.%'))", true
	case "learning_resource":
		return "(o.target_type='learning_resource' OR (o.target_type='' AND o.action LIKE 'learning_resource.%'))", true
	case "learning_sync":
		return "(o.target_type='learning_sync' OR (o.target_type='' AND o.action='learning.sync'))", true
	default:
		return "", false
	}
}

func scanAdminAudit(scanner rowScanner) (AdminAuditLog, error) {
	var item AdminAuditLog
	var details, before, after any
	if err := scanner.Scan(&item.ID, &item.AtMS, &item.ActorID, &item.ActorName, &item.ActorRole, &item.Action, &item.Target, &item.TargetType, &item.TargetID, &item.Reason, &item.RequestID, &item.Result, &details, &before, &after); err != nil {
		return AdminAuditLog{}, err
	}
	if item.TargetType == "" {
		item.TargetType = inferTargetType(item.Action)
	}
	if item.ActorID == "system" && item.ActorName == "" {
		item.ActorName = "系统"
	}
	if item.TargetID == "" {
		item.TargetID = item.Target
	}
	item.Details = parseAuditJSON(details)
	item.BeforeJSON = parseAuditJSON(before)
	item.AfterJSON = parseAuditJSON(after)
	return item, nil
}

func (s *Service) AdminAuditLogs(ctx context.Context, q url.Values) (AdminAuditPage, error) {
	actor := strings.TrimSpace(q.Get("actor"))
	action := strings.TrimSpace(q.Get("action"))
	targetType := strings.TrimSpace(q.Get("target_type"))
	targetID := strings.TrimSpace(q.Get("target_id"))
	result := strings.TrimSpace(q.Get("result"))
	if len(actor) > 64 || len(action) > 48 || len(targetType) > 24 || len(targetID) > 64 || len(result) > 16 {
		return AdminAuditPage{}, ErrInput
	}
	var from int64
	to := int64(math.MaxInt64)
	var err error
	if raw := strings.TrimSpace(q.Get("from_ms")); raw != "" {
		from, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || from < 0 {
			return AdminAuditPage{}, ErrInput
		}
	}
	if raw := strings.TrimSpace(q.Get("to_ms")); raw != "" {
		to, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || to <= from {
			return AdminAuditPage{}, ErrInput
		}
	}
	beforeAt, beforeID := int64(math.MaxInt64), int64(math.MaxInt64)
	if raw := strings.TrimSpace(q.Get("cursor")); raw != "" {
		beforeAt, beforeID, err = parseAuditCursor(raw)
		if err != nil {
			return AdminAuditPage{}, err
		}
	}
	clauses := []string{"o.at_ms>=?", "o.at_ms<?", "(o.at_ms,o.id)<(?,?)"}
	args := []any{from, to, beforeAt, beforeID}
	if actor != "" {
		clauses = append(clauses, "o.actor=?")
		args = append(args, actor)
	}
	if action != "" {
		clauses = append(clauses, "o.action=?")
		args = append(args, action)
	}
	if targetType != "" {
		if condition, ok := legacyAuditTargetTypeFilter(targetType); ok {
			clauses = append(clauses, condition)
		} else {
			clauses = append(clauses, "o.target_type=?")
			args = append(args, targetType)
		}
	}
	if targetID != "" {
		clauses = append(clauses, "(o.target_id=? OR (o.target_id='' AND o.target=?))")
		args = append(args, targetID, targetID)
	}
	if result != "" {
		clauses = append(clauses, "o.result=?")
		args = append(args, result)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.at_ms,o.actor,COALESCE(u.nickname,''),COALESCE(NULLIF(o.actor_role,''),u.role,''),o.action,o.target,o.target_type,o.target_id,o.reason,o.request_id,o.result,o.details,o.before_json,o.after_json
 FROM operation_audit o LEFT JOIN users u ON u.id=o.actor WHERE `+strings.Join(clauses, " AND ")+` ORDER BY o.at_ms DESC,o.id DESC LIMIT 51`, args...)
	if err != nil {
		return AdminAuditPage{}, err
	}
	defer rows.Close()
	all := []AdminAuditLog{}
	for rows.Next() {
		item, scanErr := scanAdminAudit(rows)
		if scanErr != nil {
			return AdminAuditPage{}, scanErr
		}
		all = append(all, item)
	}
	if err = rows.Err(); err != nil {
		return AdminAuditPage{}, err
	}
	page := AdminAuditPage{Items: all}
	if len(all) > 50 {
		page.Items = all[:50]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = fmt.Sprintf("%d.%d", last.AtMS, last.ID)
	}
	return page, nil
}

func (s *Service) recentUserAudit(ctx context.Context, id string, limit int) ([]AdminAuditLog, error) {
	condition, _ := legacyAuditTargetTypeFilter("user")
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.at_ms,o.actor,COALESCE(u.nickname,''),COALESCE(NULLIF(o.actor_role,''),u.role,''),o.action,o.target,o.target_type,o.target_id,o.reason,o.request_id,o.result,o.details,o.before_json,o.after_json
 FROM operation_audit o LEFT JOIN users u ON u.id=o.actor WHERE `+condition+` AND (o.target_id=? OR (o.target_id='' AND o.target=?)) ORDER BY o.at_ms DESC,o.id DESC LIMIT ?`, id, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AdminAuditLog{}
	for rows.Next() {
		item, scanErr := scanAdminAudit(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
