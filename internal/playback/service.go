package playback

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"syncroom/internal/bilibili"
	"syncroom/internal/playback/playbackdb"
)

const (
	defaultSessionTTL      = 6 * time.Hour
	defaultLimit           = 24
	maxLimit               = 50
	maxSessionSources      = 8
	durationToleranceMS    = 2000
	clientFailureWindow    = 10 * time.Minute
	clientFailureThreshold = 3
)

// Fault is a stable playback domain error that HTTP handlers can map directly.
type Fault struct {
	Code    string
	Message string
	Status  int
}

func (f *Fault) Error() string { return f.Message }

var (
	errNotFound = &Fault{"PLAYBACK_NOT_FOUND", "播放资源不存在", 404}
	errConflict = &Fault{"PLAYBACK_CONFLICT", "播放资源已被修改，请刷新后重试", 409}
)

// Service owns playback resources, provider sources and probe state.
type Service struct {
	db                   *sql.DB
	q                    *playbackdb.Queries
	client               *http.Client
	durationProbe        durationProbe
	probePath            string
	allowInsecure        bool
	now                  func() time.Time
	healthInterval       time.Duration
	healthCooldown       time.Duration
	healthBatch          int
	segmentProbeTimeout  time.Duration
	cmsPlayerPageTimeout time.Duration
	cmsHostsMu           sync.RWMutex
	cmsHosts             []string
	legacyCMSBaseURL     *url.URL
	legacyCMSLabel       string
	legacyCMSMediaHosts  []string
	cmsCacheMu           sync.Mutex
	cmsCache             map[string]cmsCacheEntry
	cmsDynamicLocks      sync.Map
	learningLocks        sync.Map
	bilibiliResolver     BilibiliResolver
}

type BilibiliResolver interface {
	Resolve(ctx context.Context, reference bilibili.Reference) (bilibili.ResolvedMedia, error)
}

// New creates the playback service using environment configuration for ffprobe.
func New(db *sql.DB) *Service {
	probePath := strings.TrimSpace(os.Getenv("PLAYBACK_FFPROBE"))
	if probePath == "" {
		probePath = strings.TrimSpace(os.Getenv("MEDIA_FFPROBE"))
	}
	if probePath == "" {
		probePath = "ffprobe"
	}
	s := &Service{
		db: db, q: playbackdb.New(db), probePath: probePath, now: time.Now,
		healthInterval: 30 * time.Minute, healthCooldown: 10 * time.Minute, healthBatch: 20,
		segmentProbeTimeout: defaultHLSSegmentProbeTimeout, cmsPlayerPageTimeout: defaultCMSPlayerPageTimeout,
		bilibiliResolver: bilibili.NewFromEnv(),
	}
	s.client = newSafeHTTPClient(false)
	s.durationProbe = s.ffprobeDuration
	s.configureCMS()
	s.configureHealth()
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.bootstrapLegacyCMS(ctx)
		if err := s.refreshCMSHostCache(ctx); err != nil {
			slog.Warn("playback CMS host cache unavailable", "error_type", fmt.Sprintf("%T", err))
		}
		cancel()
	}
	return s
}

func (s *Service) ConfigureBilibili(resolver BilibiliResolver) {
	if resolver != nil {
		s.bilibiliResolver = resolver
	}
}

func (s *Service) probe(ctx context.Context, raw string) (mediaFacts, error) {
	if s.durationProbe != nil {
		return s.durationProbe(ctx, raw)
	}
	return s.ffprobeDuration(ctx, raw)
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func hashLocator(locator string) string {
	sum := sha256.Sum256([]byte(locator))
	return hex.EncodeToString(sum[:])
}

// ResourceInfo is the safe public representation of a playback resource.
type ResourceInfo struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Title         string `json:"title"`
	Description   string `json:"description,omitempty"`
	CoverURL      string `json:"cover_url,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
	Status        string `json:"status"`
	Visibility    string `json:"visibility"`
	RightsStatus  string `json:"rights_status"`
	LicenseCode   string `json:"license_code,omitempty"`
	LicenseURL    string `json:"license_url,omitempty"`
	Attribution   string `json:"attribution,omitempty"`
	SourcePageURL string `json:"source_page_url,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Delivery      string `json:"delivery,omitempty"`
	CMSSourceID   string `json:"cms_source_id,omitempty"`
	CMSSourceName string `json:"cms_source_name,omitempty"`
	Revision      int64  `json:"revision"`
	CreatedAtMS   int64  `json:"created_at_ms,omitempty"`
	UpdatedAtMS   int64  `json:"updated_at_ms,omitempty"`
}

type SourceInfo struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Delivery      string `json:"delivery"`
	VariantLabel  string `json:"variant_label,omitempty"`
	Width         int32  `json:"width,omitempty"`
	Height        int32  `json:"height,omitempty"`
	BitrateKbps   int32  `json:"bitrate_kbps,omitempty"`
	DurationMS    int64  `json:"duration_ms,omitempty"`
	Status        string `json:"status"`
	Priority      int32  `json:"priority,omitempty"`
	LastProbeAtMS int64  `json:"last_probe_at_ms,omitempty"`
	LastOkAtMS    int64  `json:"last_ok_at_ms,omitempty"`
	LastErrorCode string `json:"last_error_code,omitempty"`
}

type ResourceDetail struct {
	ResourceInfo
	Sources []SourceInfo `json:"sources"`
}

type ResourceInput struct {
	Title            string `json:"title"`
	Description      string `json:"description"`
	CoverURL         string `json:"cover_url"`
	Visibility       string `json:"visibility"`
	RightsStatus     string `json:"rights_status"`
	LicenseCode      string `json:"license_code"`
	LicenseURL       string `json:"license_url"`
	Attribution      string `json:"attribution"`
	SourcePageURL    string `json:"source_page_url"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}

type SourceInput struct {
	Provider     string `json:"provider"`
	Delivery     string `json:"delivery"`
	LocatorType  string `json:"locator_type"`
	Locator      string `json:"locator"`
	VariantLabel string `json:"variant_label"`
	Priority     int32  `json:"priority"`
}

type Filter struct {
	Query     string
	Provider  string
	Status    string
	WorkID    string
	EpisodeID string
	Cursor    string
	Limit     int32
}

type Page struct {
	Items []ResourceInfo `json:"items"`
	Next  string         `json:"next_cursor,omitempty"`
}

type AvailableResource struct {
	ResourceInfo
	VersionID         string `json:"version_id,omitempty"`
	AssetID           string `json:"asset_id,omitempty"`
	AssetRevision     int64  `json:"asset_revision,omitempty"`
	PublicationStatus string `json:"publication_status,omitempty"`
	HasCover          bool   `json:"has_cover,omitempty"`
}

type AvailablePage struct {
	Items []AvailableResource `json:"items"`
	Next  string              `json:"next_cursor,omitempty"`
}

type Session struct {
	ResourceID string          `json:"playback_resource_id"`
	Kind       string          `json:"kind"`
	Provider   string          `json:"provider"`
	Delivery   string          `json:"delivery"`
	URL        string          `json:"url"`
	SourceID   string          `json:"source_id,omitempty"`
	Sources    []SessionSource `json:"sources,omitempty"`
	ExpiresAt  int64           `json:"expires_at_ms"`
}

type SessionSource struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	Delivery     string `json:"delivery"`
	VariantLabel string `json:"variant_label,omitempty"`
	URL          string `json:"url"`
	Priority     int32  `json:"priority,omitempty"`
}

func (s *Service) nowMS() int64 { return s.now().UnixMilli() }

func parseCursor(raw string) (int64, string, error) {
	if raw == "" {
		return 0, "", nil
	}
	msPart, id, ok := strings.Cut(raw, ".")
	var ms int64
	if !ok || !validUUID(id) {
		return 0, "", sourceFault("PLAYBACK_CURSOR_INVALID", "分页游标无效", 400)
	}
	ms, err := strconv.ParseInt(msPart, 10, 64)
	if err != nil || ms <= 0 {
		return 0, "", sourceFault("PLAYBACK_CURSOR_INVALID", "分页游标无效", 400)
	}
	return ms, id, nil
}

func validUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
	}
	return true
}

func pageLimit(limit int32) int32 {
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

func validateResourceInput(in ResourceInput) (ResourceInput, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	in.CoverURL = strings.TrimSpace(in.CoverURL)
	in.Visibility = strings.TrimSpace(in.Visibility)
	in.RightsStatus = strings.TrimSpace(in.RightsStatus)
	in.LicenseCode = strings.TrimSpace(in.LicenseCode)
	in.LicenseURL = strings.TrimSpace(in.LicenseURL)
	in.Attribution = strings.TrimSpace(in.Attribution)
	in.SourcePageURL = strings.TrimSpace(in.SourcePageURL)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || utf8.RuneCountInString(in.Description) > 5000 {
		return in, sourceFault("PLAYBACK_RESOURCE_INVALID", "请填写有效的资源标题和简介", 400)
	}
	if in.Visibility == "" {
		in.Visibility = "unlisted"
	}
	if in.Visibility != "public" && in.Visibility != "unlisted" {
		return in, sourceFault("PLAYBACK_VISIBILITY_INVALID", "可见范围无效", 400)
	}
	if in.RightsStatus == "" {
		in.RightsStatus = "pending"
	}
	switch in.RightsStatus {
	case "pending", "verified", "restricted":
	default:
		return in, sourceFault("PLAYBACK_RIGHTS_INVALID", "许可状态无效", 400)
	}
	for _, raw := range []string{in.CoverURL, in.LicenseURL, in.SourcePageURL} {
		if raw == "" {
			continue
		}
		if len(raw) > 1024 || !strings.HasPrefix(raw, "https://") {
			return in, sourceFault("PLAYBACK_URL_INVALID", "资源链接必须使用有效的 HTTPS 地址", 400)
		}
	}
	if utf8.RuneCountInString(in.Attribution) > 500 || utf8.RuneCountInString(in.LicenseCode) > 64 {
		return in, sourceFault("PLAYBACK_RESOURCE_INVALID", "署名或许可标识过长", 400)
	}
	if in.Visibility == "public" && in.RightsStatus != "verified" {
		return in, sourceFault("PLAYBACK_RIGHTS_REQUIRED", "公开资源必须先核验许可", 400)
	}
	return in, nil
}

func (s *Service) CreateResource(ctx context.Context, actor string, in ResourceInput) (ResourceDetail, error) {
	in, err := validateResourceInput(in)
	if err != nil {
		return ResourceDetail{}, err
	}
	id, now := newID(), s.nowMS()
	err = s.q.CreateResource(ctx, playbackdb.CreateResourceParams{
		ID: id, Kind: "external", Title: in.Title, Description: in.Description, CoverUrl: in.CoverURL,
		DurationMs: 0, Status: "draft", Visibility: in.Visibility, RightsStatus: in.RightsStatus,
		LicenseCode: in.LicenseCode, LicenseUrl: in.LicenseURL, Attribution: in.Attribution,
		SourcePageUrl: in.SourcePageURL, CreatedByUserID: sql.NullString{String: actor, Valid: actor != ""},
		CreatedAtMs: now, UpdatedAtMs: now,
	})
	if err != nil {
		return ResourceDetail{}, err
	}
	return s.AdminDetail(ctx, id)
}

func (s *Service) UpdateResource(ctx context.Context, id string, in ResourceInput) (ResourceDetail, error) {
	if !validUUID(id) {
		return ResourceDetail{}, errNotFound
	}
	in, err := validateResourceInput(in)
	if err != nil {
		return ResourceDetail{}, err
	}
	current, err := s.q.GetResource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ResourceDetail{}, errNotFound
	}
	if err != nil {
		return ResourceDetail{}, err
	}
	if current.Kind != "external" {
		return ResourceDetail{}, sourceFault("PLAYBACK_RESOURCE_KIND", "只能通过此接口编辑外部资源", 400)
	}
	if in.ExpectedRevision == 0 || in.ExpectedRevision != current.Revision {
		return ResourceDetail{}, errConflict
	}
	n, err := s.q.UpdateResource(ctx, playbackdb.UpdateResourceParams{
		Title: in.Title, Description: in.Description, CoverUrl: in.CoverURL, Visibility: in.Visibility,
		RightsStatus: in.RightsStatus, LicenseCode: in.LicenseCode, LicenseUrl: in.LicenseURL,
		Attribution: in.Attribution, SourcePageUrl: in.SourcePageURL, UpdatedAtMs: s.nowMS(),
		ID: id, Revision: current.Revision,
	})
	if err != nil {
		return ResourceDetail{}, err
	}
	if n == 0 {
		return ResourceDetail{}, errConflict
	}
	return s.AdminDetail(ctx, id)
}

func presentSource(src playbackdb.PlaybackSource) SourceInfo {
	return SourceInfo{
		ID: src.ID, Provider: src.Provider, Delivery: src.Delivery, VariantLabel: src.VariantLabel,
		Width: src.Width, Height: src.Height, BitrateKbps: src.BitrateKbps, DurationMS: src.DurationMs,
		Status: src.Status, Priority: src.Priority, LastProbeAtMS: src.LastProbeAtMs,
		LastOkAtMS: src.LastOkAtMs, LastErrorCode: src.LastErrorCode,
	}
}

func presentResource(r playbackdb.PlaybackResource, provider, delivery string) ResourceInfo {
	return ResourceInfo{
		ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
		DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
		LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
		SourcePageURL: r.SourcePageUrl, Provider: provider, Delivery: delivery, Revision: r.Revision,
		CreatedAtMS: r.CreatedAtMs, UpdatedAtMS: r.UpdatedAtMs,
	}
}

func (s *Service) AdminDetail(ctx context.Context, id string) (ResourceDetail, error) {
	if !validUUID(id) {
		return ResourceDetail{}, errNotFound
	}
	r, err := s.q.GetResource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ResourceDetail{}, errNotFound
	}
	if err != nil {
		return ResourceDetail{}, err
	}
	sources, err := s.q.ListSources(ctx, id)
	if err != nil {
		return ResourceDetail{}, err
	}
	info := ResourceDetail{ResourceInfo: presentResource(r, "", ""), Sources: make([]SourceInfo, 0, len(sources))}
	cmsSource, err := s.q.GetResourceCMSSource(ctx, id)
	if err == nil {
		info.CMSSourceID, info.CMSSourceName = cmsSource.CmsSourceID, cmsSource.CmsSourceName
	} else if !errors.Is(err, sql.ErrNoRows) {
		return ResourceDetail{}, err
	}
	for _, src := range sources {
		info.Sources = append(info.Sources, presentSource(src))
		if info.Provider == "" && (src.Status == "ready" || src.Status == "degraded" || info.Provider == "") {
			info.Provider, info.Delivery = src.Provider, src.Delivery
		}
	}
	return info, nil
}

func (s *Service) ListAdmin(ctx context.Context, f Filter) (Page, error) {
	beforeMS, beforeID, err := parseCursor(f.Cursor)
	if err != nil {
		return Page{}, err
	}
	limit := pageLimit(f.Limit)
	rows, err := s.q.ListAdminResources(ctx, playbackdb.ListAdminResourcesParams{
		Query: strings.TrimSpace(f.Query), Status: strings.TrimSpace(f.Status),
		Provider: strings.TrimSpace(f.Provider), BeforeMs: beforeMS, BeforeID: beforeID, Limit: limit + 1,
	})
	if err != nil {
		return Page{}, err
	}
	page := Page{Items: make([]ResourceInfo, 0, min(len(rows), int(limit)))}
	out := rows
	if len(out) > int(limit) {
		out = out[:limit]
		page.Next = cursorFor(out[len(out)-1].UpdatedAtMs, out[len(out)-1].ID)
	}
	for _, r := range out {
		page.Items = append(page.Items, ResourceInfo{
			ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
			DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
			LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
			SourcePageURL: r.SourcePageUrl, Provider: r.Provider, Delivery: r.Delivery,
			CMSSourceID: r.CmsSourceID, CMSSourceName: r.CmsSourceName,
			Revision: r.Revision, CreatedAtMS: r.CreatedAtMs, UpdatedAtMS: r.UpdatedAtMs,
		})
	}
	return page, nil
}

func cursorFor(ms int64, id string) string {
	return fmt.Sprintf("%d.%s", ms, id)
}

func (s *Service) ListPublic(ctx context.Context, f Filter) (Page, error) {
	beforeMS, beforeID, err := parseCursor(f.Cursor)
	if err != nil {
		return Page{}, err
	}
	limit := pageLimit(f.Limit)
	rows, err := s.q.ListPublicResources(ctx, playbackdb.ListPublicResourcesParams{
		Provider: strings.TrimSpace(f.Provider), WorkID: strings.TrimSpace(f.WorkID),
		EpisodeID: strings.TrimSpace(f.EpisodeID), Query: strings.TrimSpace(f.Query),
		BeforeMs: beforeMS, BeforeID: beforeID, Limit: limit + 1,
	})
	if err != nil {
		return Page{}, err
	}
	page := Page{Items: make([]ResourceInfo, 0, min(len(rows), int(limit)))}
	out := rows
	if len(out) > int(limit) {
		out = out[:limit]
		page.Next = cursorFor(out[len(out)-1].UpdatedAtMs, out[len(out)-1].ID)
	}
	for _, r := range out {
		page.Items = append(page.Items, ResourceInfo{
			ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
			DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
			LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
			SourcePageURL: r.SourcePageUrl, Provider: r.Provider, Delivery: r.Delivery,
			Revision: r.Revision, CreatedAtMS: r.CreatedAtMs, UpdatedAtMS: r.UpdatedAtMs,
		})
	}
	return page, nil
}

func (s *Service) PublicDetail(ctx context.Context, id string) (ResourceDetail, error) {
	if !validUUID(id) {
		return ResourceDetail{}, errNotFound
	}
	r, err := s.q.GetPublicResource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ResourceDetail{}, errNotFound
	}
	if err != nil {
		return ResourceDetail{}, err
	}
	sources, err := s.q.ListReadySources(ctx, id)
	if err != nil {
		return ResourceDetail{}, err
	}
	detail := ResourceDetail{ResourceInfo: presentResource(r, "", ""), Sources: make([]SourceInfo, 0)}
	for _, src := range sources {
		if detail.Provider == "" {
			detail.Provider, detail.Delivery = src.Provider, src.Delivery
		}
		detail.Sources = append(detail.Sources, presentSource(src))
	}
	if detail.Provider == "" {
		return ResourceDetail{}, errNotFound
	}
	return detail, nil
}

func (s *Service) memberOfActiveRoom(ctx context.Context, viewer, roomID string) (bool, error) {
	if viewer == "" || !validUUID(roomID) {
		return false, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM rooms r JOIN room_members m ON m.room_id=r.id
		WHERE r.id=? AND m.user_id=? AND m.status='active' AND r.status='active')`, roomID, viewer).Scan(&ok)
	return ok, err
}

func (s *Service) ListAvailable(ctx context.Context, viewer, roomID string, f Filter) (AvailablePage, error) {
	if viewer == "" {
		return AvailablePage{}, sourceFault("UNAUTHENTICATED", "请先登录", 401)
	}
	if roomID != "" {
		if !validUUID(roomID) {
			return AvailablePage{}, sourceFault("ROOM_INVALID", "房间标识无效", 400)
		}
		ok, err := s.memberOfActiveRoom(ctx, viewer, roomID)
		if err != nil {
			return AvailablePage{}, err
		}
		if !ok {
			return AvailablePage{}, sourceFault("ROOM_FORBIDDEN", "无权访问该房间的片源", 403)
		}
	}
	beforeMS, beforeID, err := parseCursor(f.Cursor)
	if err != nil {
		return AvailablePage{}, err
	}
	limit := pageLimit(f.Limit)
	rows, err := s.q.ListAvailableResources(ctx, playbackdb.ListAvailableResourcesParams{
		Viewer: viewer, RoomID: roomID, Query: strings.TrimSpace(f.Query), Provider: strings.TrimSpace(f.Provider),
		BeforeMs: beforeMS, BeforeID: beforeID, Limit: limit + 1,
	})
	if err != nil {
		return AvailablePage{}, err
	}
	page := AvailablePage{Items: make([]AvailableResource, 0, min(len(rows), int(limit)))}
	out := rows
	if len(out) > int(limit) {
		out = out[:limit]
		page.Next = cursorFor(out[len(out)-1].UpdatedAtMs, out[len(out)-1].ID)
	}
	for _, r := range out {
		item := AvailableResource{
			ResourceInfo: ResourceInfo{
				ID: r.ID, Kind: r.Kind, Title: r.Title, Description: r.Description, CoverURL: r.CoverUrl,
				DurationMS: r.DurationMs, Status: r.Status, Visibility: r.Visibility, RightsStatus: r.RightsStatus,
				LicenseCode: r.LicenseCode, LicenseURL: r.LicenseUrl, Attribution: r.Attribution,
				SourcePageURL: r.SourcePageUrl, Provider: r.Provider, Delivery: r.Delivery,
				Revision: r.Revision, CreatedAtMS: r.CreatedAtMs, UpdatedAtMS: r.UpdatedAtMs,
			},
			VersionID: r.VersionID, AssetID: r.AssetID, AssetRevision: r.AssetRevision,
			PublicationStatus: r.PublicationStatus, HasCover: r.CoverObjectKey != "",
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func (s *Service) AddSource(ctx context.Context, resourceID string, in SourceInput) (SourceInfo, error) {
	if !validUUID(resourceID) {
		return SourceInfo{}, errNotFound
	}
	in.Provider = strings.TrimSpace(in.Provider)
	in.Delivery = strings.TrimSpace(in.Delivery)
	in.LocatorType = strings.TrimSpace(in.LocatorType)
	in.Locator = strings.TrimSpace(in.Locator)
	in.VariantLabel = strings.TrimSpace(in.VariantLabel)
	if in.VariantLabel == "" {
		in.VariantLabel = "default"
	}
	if utf8.RuneCountInString(in.VariantLabel) > 64 {
		return SourceInfo{}, sourceFault("PLAYBACK_SOURCE_INVALID", "清晰度标签过长", 400)
	}
	if in.Priority == 0 {
		in.Priority = 100
	}
	if in.Priority < 1 || in.Priority > 10000 {
		return SourceInfo{}, sourceFault("PLAYBACK_SOURCE_INVALID", "线路优先级必须在 1 到 10000 之间", 400)
	}
	if err := validateSourceInput(in.Provider, in.Delivery, in.LocatorType, in.Locator); err != nil {
		return SourceInfo{}, err
	}
	if in.Provider == "cos" {
		return SourceInfo{}, sourceFault("PLAYBACK_PROVIDER_INVALID", "COS 来源由上传流程自动维护", 400)
	}
	if in.LocatorType == "url" {
		if _, err := s.validateRemoteURL(in.Locator, func(host string) bool { return s.hostAllowed(in.Provider, host) }); err != nil {
			return SourceInfo{}, err
		}
	} else if in.LocatorType == "external_id" {
		if in.Provider == "bilibili" {
			if _, err := bilibili.ParseLocator(in.Locator); err != nil {
				return SourceInfo{}, sourceFault("PLAYBACK_LOCATOR_INVALID", err.Error(), 400)
			}
		} else if in.Provider != "internet_archive" {
			return SourceInfo{}, sourceFault("PLAYBACK_LOCATOR_UNSUPPORTED", "该提供方暂只支持直接媒体地址", 400)
		} else if _, _, err := parseArchiveLocator(in.Locator); err != nil {
			return SourceInfo{}, err
		}
	}
	r, err := s.q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return SourceInfo{}, errNotFound
	}
	if err != nil {
		return SourceInfo{}, err
	}
	if r.Kind != "external" {
		return SourceInfo{}, sourceFault("PLAYBACK_RESOURCE_KIND", "只能为外部资源添加播放来源", 400)
	}
	hash := hashLocator(in.Locator)
	if existing, err := s.q.SourceByHash(ctx, playbackdb.SourceByHashParams{ResourceID: resourceID, LocatorHash: hash}); err == nil {
		return presentSource(existing), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return SourceInfo{}, err
	}
	now := s.nowMS()
	sourceID := newID()
	if err := s.q.CreateSource(ctx, playbackdb.CreateSourceParams{
		ID: sourceID, ResourceID: resourceID, Provider: in.Provider, Delivery: in.Delivery,
		LocatorType: in.LocatorType, Locator: in.Locator, LocatorHash: hash, VariantLabel: in.VariantLabel,
		Status: "candidate", Priority: in.Priority, CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return SourceInfo{}, err
	}
	if _, probeErr := s.ProbeSource(ctx, resourceID, sourceID); probeErr != nil && ctx.Err() != nil {
		return SourceInfo{}, probeErr
	}
	src, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if err != nil {
		return SourceInfo{}, err
	}
	return presentSource(src), nil
}

func (s *Service) recomputeResourceProbe(ctx context.Context, resourceID string) error {
	sources, err := s.q.ListSources(ctx, resourceID)
	if err != nil {
		return err
	}
	status := "draft"
	var readyDuration, degradedDuration int64
	ready, degraded := 0, 0
	for _, src := range sources {
		switch src.Status {
		case "ready":
			ready++
			if src.DurationMs > readyDuration {
				readyDuration = src.DurationMs
			}
		case "degraded":
			degraded++
			if src.DurationMs > degradedDuration {
				degradedDuration = src.DurationMs
			}
		}
	}
	duration := readyDuration
	if duration == 0 {
		duration = degradedDuration
	}
	switch {
	case ready > 0:
		status = "ready"
	case degraded > 0:
		status = "degraded"
	case len(sources) > 0:
		status = "unavailable"
	}
	r, err := s.q.GetResource(ctx, resourceID)
	if err != nil {
		return err
	}
	if duration == 0 {
		duration = r.DurationMs
	}
	if r.Status == status && r.DurationMs == duration {
		return nil
	}
	return s.q.UpdateResourceProbe(ctx, playbackdb.UpdateResourceProbeParams{
		Status: status, DurationMs: duration, UpdatedAtMs: s.nowMS(), ID: resourceID,
	})
}

func (s *Service) LinkWork(ctx context.Context, workID, resourceID string, primary bool) error {
	if !validUUID(workID) || !validUUID(resourceID) {
		return sourceFault("PLAYBACK_LINK_INVALID", "作品或资源标识无效", 400)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_works WHERE id=?)", workID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return sourceFault("PLAYBACK_LINK_INVALID", "目录作品不存在", 404)
	}
	if primary {
		if err = q.ClearCatalogWorkPrimary(ctx, workID); err != nil {
			return err
		}
	}
	if err = q.LinkCatalogWork(ctx, playbackdb.LinkCatalogWorkParams{
		WorkID: workID, ResourceID: resourceID, IsPrimary: primary, CreatedAtMs: s.nowMS(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) UnlinkWork(ctx context.Context, workID, resourceID string) error {
	return s.q.UnlinkCatalogWork(ctx, playbackdb.UnlinkCatalogWorkParams{WorkID: workID, ResourceID: resourceID})
}

func (s *Service) LinkEpisode(ctx context.Context, episodeID, resourceID string, primary bool) error {
	if !validUUID(episodeID) || !validUUID(resourceID) {
		return sourceFault("PLAYBACK_LINK_INVALID", "剧集或资源标识无效", 400)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_episodes WHERE id=?)", episodeID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return sourceFault("PLAYBACK_LINK_INVALID", "目录剧集不存在", 404)
	}
	if primary {
		if err = q.ClearCatalogEpisodePrimary(ctx, episodeID); err != nil {
			return err
		}
	}
	if err = q.LinkCatalogEpisode(ctx, playbackdb.LinkCatalogEpisodeParams{
		EpisodeID: episodeID, ResourceID: resourceID, IsPrimary: primary, CreatedAtMs: s.nowMS(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) UnlinkEpisode(ctx context.Context, episodeID, resourceID string) error {
	return s.q.UnlinkCatalogEpisode(ctx, playbackdb.UnlinkCatalogEpisodeParams{EpisodeID: episodeID, ResourceID: resourceID})
}

// Resource returns the raw resource row for internal authorization routing.
func (s *Service) Resource(ctx context.Context, id string) (ResourceInfo, error) {
	if !validUUID(id) {
		return ResourceInfo{}, errNotFound
	}
	r, err := s.q.GetResource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ResourceInfo{}, errNotFound
	}
	if err != nil {
		return ResourceInfo{}, err
	}
	sources, err := s.q.ListReadySources(ctx, id)
	if err != nil {
		return ResourceInfo{}, err
	}
	provider, delivery := "", ""
	if len(sources) > 0 {
		provider, delivery = sources[0].Provider, sources[0].Delivery
	}
	return presentResource(r, provider, delivery), nil
}

// SourceForPlayback picks the highest-priority ready source for an external resource.
func (s *Service) SourceForPlayback(ctx context.Context, id string) (provider, delivery, rawURL string, err error) {
	session, err := s.ExternalSession(ctx, id)
	if err != nil {
		return "", "", "", err
	}
	return session.Provider, session.Delivery, session.URL, nil
}

// ExternalSession issues a short-lived playback session with ordered candidate lines.
func (s *Service) ExternalSession(ctx context.Context, id string) (Session, error) {
	if !validUUID(id) {
		return Session{}, errNotFound
	}
	resource, err := s.q.GetResource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, errNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if resource.Kind != "external" || resource.Visibility != "public" || resource.RightsStatus != "verified" {
		return Session{}, sourceFault("PLAYBACK_NOT_PUBLIC", "播放资源不可公开播放", 403)
	}
	if resource.Status != "ready" && resource.Status != "degraded" {
		return Session{}, sourceFault("PLAYBACK_SOURCE_UNAVAILABLE", "播放资源暂时没有可用来源", 409)
	}
	sources, err := s.q.ListReadySources(ctx, id)
	if err != nil {
		return Session{}, err
	}
	candidates := make([]SessionSource, 0, min(len(sources), maxSessionSources))
	firstExpiresAt := int64(0)
	for _, src := range sources {
		if len(candidates) >= maxSessionSources {
			break
		}
		resolved, resolveErr := s.resolveLocatorMedia(ctx, src.Provider, src.LocatorType, src.Locator)
		if resolveErr != nil {
			if ctx.Err() != nil {
				return Session{}, ctx.Err()
			}
			continue
		}
		delivery := src.Delivery
		if resolved.Delivery != "" {
			delivery = resolved.Delivery
		}
		if len(candidates) == 0 && resolved.ExpiresAtMS > 0 {
			firstExpiresAt = resolved.ExpiresAtMS
		}
		candidates = append(candidates, SessionSource{
			ID: src.ID, Provider: src.Provider, Delivery: delivery,
			VariantLabel: src.VariantLabel, URL: resolved.URL, Priority: src.Priority,
		})
	}
	if len(candidates) == 0 {
		return Session{}, sourceFault("PLAYBACK_SOURCE_UNAVAILABLE", "播放资源暂时没有可用来源", 409)
	}
	first := candidates[0]
	expiresAt := firstExpiresAt
	if expiresAt <= 0 {
		expiresAt = s.now().Add(defaultSessionTTL).UnixMilli()
	}
	return Session{
		ResourceID: id, Kind: "external", Provider: first.Provider, Delivery: first.Delivery,
		URL: first.URL, SourceID: first.ID, Sources: candidates,
		ExpiresAt: expiresAt,
	}, nil
}

// PeerSession confirms that the viewer may consume a room-scoped peer resource.
func (s *Service) PeerSession(ctx context.Context, viewer, roomID, resourceID string) (Session, error) {
	if !validUUID(resourceID) {
		return Session{}, errNotFound
	}
	if viewer == "" || !validUUID(roomID) {
		return Session{}, sourceFault("ROOM_REQUIRED", "P2P 播放需要提供当前房间", 400)
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM rooms r
		JOIN room_members m ON m.room_id=r.id AND m.user_id=? AND m.status='active'
		JOIN media_versions v ON v.playback_resource_id=? AND v.playback_resource_id=r.playback_resource_id
		JOIN media_assets a ON a.id=v.asset_id AND a.peer_room_id=r.id
		WHERE r.id=? AND r.status='active' AND v.status='ready'
	)`, viewer, resourceID, roomID).Scan(&ok)
	if err != nil {
		return Session{}, err
	}
	if !ok {
		return Session{}, sourceFault("PLAYBACK_FORBIDDEN", "当前无权访问该 P2P 播放资源", 403)
	}
	return Session{ResourceID: resourceID, Kind: "peer"}, nil
}
