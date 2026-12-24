package playback

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"syncroom/internal/playback/playbackdb"
)

const (
	maxCMSMediaHosts   = 32
	maxCMSLearnedHosts = 256
)

type CMSSourceInput struct {
	Name           string   `json:"name"`
	BaseURL        string   `json:"base_url"`
	MediaHosts     []string `json:"media_hosts"`
	AutoLearnHosts bool     `json:"auto_learn_hosts"`
	Priority       int32    `json:"priority"`
}

type CMSSourceInfo struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	BaseURL             string   `json:"base_url"`
	MediaHosts          []string `json:"media_hosts"`
	AutoLearnHosts      bool     `json:"auto_learn_hosts"`
	LearnedHosts        []string `json:"learned_hosts"`
	Priority            int32    `json:"priority"`
	Enabled             bool     `json:"enabled"`
	HealthStatus        string   `json:"health_status"`
	LastProbeAtMS       int64    `json:"last_probe_at_ms"`
	LastOkAtMS          int64    `json:"last_ok_at_ms"`
	LastErrorCode       string   `json:"last_error_code,omitempty"`
	LastErrorMessage    string   `json:"last_error_message,omitempty"`
	ConsecutiveFailures int32    `json:"consecutive_failures"`
	CreatedAtMS         int64    `json:"created_at_ms"`
	UpdatedAtMS         int64    `json:"updated_at_ms"`
}

type CMSSourceList struct {
	Items []CMSSourceInfo `json:"items"`
}

func (s *Service) configureCMS() {
	label := strings.TrimSpace(os.Getenv("PLAYBACK_CMS_LABEL"))
	if label == "" {
		label = defaultCMSLabel
	}
	s.legacyCMSLabel = label

	mediaHosts := make([]string, 0, 4)
	for _, token := range splitMediaHostTokens(os.Getenv("PLAYBACK_CMS_MEDIA_HOSTS")) {
		if host := normalizeAllowedHost(token); host != "" {
			mediaHosts = append(mediaHosts, host)
		}
	}
	s.legacyCMSMediaHosts = uniqueStrings(mediaHosts)

	raw := strings.TrimSpace(os.Getenv("PLAYBACK_CMS_BASE_URL"))
	if raw == "" {
		s.legacyCMSBaseURL = nil
		s.setCMSHosts(s.legacyAllowedHosts())
		return
	}
	_, base, err := normalizeCMSBaseURL(raw, false)
	if err != nil {
		slog.Warn("playback CMS env disabled: PLAYBACK_CMS_BASE_URL must be a valid HTTPS URL")
		s.legacyCMSBaseURL = nil
		s.setCMSHosts(s.legacyAllowedHosts())
		return
	}
	s.legacyCMSBaseURL = base
	s.setCMSHosts(s.legacyAllowedHosts())
}

func (s *Service) legacyAllowedHosts() []string {
	hosts := append([]string{}, s.legacyCMSMediaHosts...)
	if s.legacyCMSBaseURL != nil {
		if host := normalizeAllowedHost(s.legacyCMSBaseURL.Hostname()); host != "" {
			hosts = append(hosts, host)
		}
	}
	return uniqueStrings(hosts)
}

func (s *Service) setCMSHosts(hosts []string) {
	s.cmsHostsMu.Lock()
	s.cmsHosts = uniqueStrings(hosts)
	s.cmsHostsMu.Unlock()
}

func splitMediaHostTokens(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', ';', '；', '\n', '\r', '\t', ' ':
			return true
		default:
			return false
		}
	})
}

func normalizeAllowedHost(raw string) string {
	host := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(host, "*.") {
		host = strings.TrimPrefix(host, "*.")
	} else if strings.HasPrefix(host, ".") {
		host = strings.TrimPrefix(host, ".")
	}
	if host == "" || strings.ContainsAny(host, "*/?:@#[] \t\r\n") {
		return ""
	}
	return host
}

func uniqueStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func normalizeCMSBaseURL(raw string, allowInsecure bool) (string, *url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return "", nil, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "请填写有效的 CMS 接口地址", 400)
	}
	base, err := url.Parse(raw)
	if err != nil || base.Hostname() == "" || base.User != nil || base.Fragment != "" {
		return "", nil, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "CMS 接口地址格式无效，且不能包含账号或片段", 400)
	}
	base.Scheme = strings.ToLower(base.Scheme)
	if base.Scheme != "https" && !(allowInsecure && base.Scheme == "http") {
		return "", nil, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "CMS 接口必须使用 HTTPS 地址", 400)
	}
	base.Host = strings.ToLower(base.Host)
	normalized := base.String()
	if len(normalized) > 1024 {
		return "", nil, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "CMS 接口地址过长", 400)
	}
	return normalized, base, nil
}

func validateCMSSourceInput(in CMSSourceInput, allowInsecure bool) (CMSSourceInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	if runes := utf8.RuneCountInString(in.Name); runes == 0 || runes > 80 {
		return in, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "数据源名称需为 1 到 80 个字", 400)
	}
	normalized, _, err := normalizeCMSBaseURL(in.BaseURL, allowInsecure)
	if err != nil {
		return in, err
	}
	in.BaseURL = normalized
	if in.Priority == 0 {
		in.Priority = 100
	}
	if in.Priority < 1 || in.Priority > 10000 {
		return in, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "数据源优先级必须在 1 到 10000 之间", 400)
	}
	hosts := make([]string, 0, len(in.MediaHosts))
	for _, raw := range in.MediaHosts {
		for _, token := range splitMediaHostTokens(raw) {
			host := normalizeAllowedHost(token)
			if host == "" {
				return in, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "媒体域名格式无效，请填写域名，不要包含路径或端口", 400)
			}
			hosts = append(hosts, host)
		}
	}
	in.MediaHosts = uniqueStrings(hosts)
	if len(in.MediaHosts) > maxCMSMediaHosts {
		return in, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "媒体域名最多填写 32 个", 400)
	}
	if len(strings.Join(in.MediaHosts, ",")) > 1024 {
		return in, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "媒体域名列表过长", 400)
	}
	return in, nil
}

func storedCMSMediaHosts(raw string) []string {
	hosts := make([]string, 0, 4)
	for _, token := range splitMediaHostTokens(raw) {
		if host := normalizeAllowedHost(token); host != "" {
			hosts = append(hosts, host)
		}
	}
	return uniqueStrings(hosts)
}

func presentCMSSource(src playbackdb.PlaybackCmsSource, learnedHosts []string) CMSSourceInfo {
	if learnedHosts == nil {
		learnedHosts = []string{}
	}
	return CMSSourceInfo{
		ID: src.ID, Name: src.Name, BaseURL: src.BaseUrl, MediaHosts: storedCMSMediaHosts(src.MediaHosts),
		AutoLearnHosts: src.AutoLearnHosts, LearnedHosts: learnedHosts,
		Priority: src.Priority, Enabled: src.Enabled, HealthStatus: src.HealthStatus,
		LastProbeAtMS: src.LastProbeAtMs, LastOkAtMS: src.LastOkAtMs,
		LastErrorCode: src.LastErrorCode, LastErrorMessage: src.LastErrorMessage,
		ConsecutiveFailures: src.ConsecutiveFailures,
		CreatedAtMS:         src.CreatedAtMs, UpdatedAtMS: src.UpdatedAtMs,
	}
}

func cmsSourceAllowedHosts(src playbackdb.PlaybackCmsSource) []string {
	hosts := make([]string, 0, 4)
	if base, err := url.Parse(src.BaseUrl); err == nil {
		if host := normalizeAllowedHost(base.Hostname()); host != "" {
			hosts = append(hosts, host)
		}
	}
	hosts = append(hosts, storedCMSMediaHosts(src.MediaHosts)...)
	return uniqueStrings(hosts)
}

func normalizeLearnedCMSHost(raw string) (string, bool) {
	if strings.Contains(raw, "*") {
		return "", false
	}
	host := strings.TrimSuffix(normalizeAllowedHost(raw), ".")
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", false
			}
		}
	}
	return host, true
}

type cmsHostPolicy struct {
	s          *Service
	sourceID   string
	autoLearn  bool
	mu         sync.Mutex
	allowed    []string
	learnedSet map[string]struct{}
}

func (s *Service) newCMSHostPolicy(ctx context.Context, src playbackdb.PlaybackCmsSource) (*cmsHostPolicy, error) {
	policy := &cmsHostPolicy{
		s: s, sourceID: src.ID, autoLearn: src.AutoLearnHosts,
		allowed: cmsSourceAllowedHosts(src), learnedSet: map[string]struct{}{},
	}
	if src.AutoLearnHosts && s != nil && s.q != nil {
		learned, err := s.q.ListCMSLearnedHosts(ctx, src.ID)
		if err != nil {
			return nil, err
		}
		for _, raw := range learned {
			host, ok := normalizeLearnedCMSHost(raw)
			if !ok {
				continue
			}
			policy.learnedSet[host] = struct{}{}
			policy.allowed = append(policy.allowed, host)
		}
	}
	policy.allowed = uniqueStrings(policy.allowed)
	return policy, nil
}

func (p *cmsHostPolicy) Allows(ctx context.Context, host string) bool {
	if p == nil {
		return false
	}
	host = normalizeAllowedHost(host)
	if host == "" {
		return false
	}
	p.mu.Lock()
	allowed := hostMatchesAny(host, p.allowed)
	p.mu.Unlock()
	if allowed {
		return true
	}
	if !p.autoLearn || p.s == nil || p.s.q == nil {
		return false
	}
	normalized, ok := normalizeLearnedCMSHost(host)
	if !ok {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if hostMatchesAny(normalized, p.allowed) {
		return true
	}
	if len(p.learnedSet) >= maxCMSLearnedHosts {
		slog.Warn("playback CMS learned host limit reached", "source_id", p.sourceID, "limit", maxCMSLearnedHosts)
		return false
	}
	if err := p.s.learnCMSHost(ctx, p.sourceID, normalized); err != nil {
		if ctx.Err() == nil {
			slog.Warn("playback CMS media host auto-learn failed", "source_id", p.sourceID, "error_type", fmt.Sprintf("%T", err))
		}
		return false
	}
	p.allowed = append(p.allowed, normalized)
	p.learnedSet[normalized] = struct{}{}
	return true
}

func (s *Service) learnCMSHost(ctx context.Context, sourceID, host string) error {
	now := s.nowMS()
	if err := s.q.UpsertCMSLearnedHost(ctx, playbackdb.UpsertCMSLearnedHostParams{
		CmsSourceID: sourceID, Host: host, FirstSeenAtMs: now, LastSeenAtMs: now,
	}); err != nil {
		return err
	}
	s.addCMSHostCache(host)
	slog.Info("playback CMS media host auto-learned", "source_id", sourceID, "host", host)
	return nil
}

func (s *Service) addCMSHostCache(host string) {
	s.cmsHostsMu.Lock()
	defer s.cmsHostsMu.Unlock()
	if hostMatchesAny(host, s.cmsHosts) {
		return
	}
	s.cmsHosts = append(s.cmsHosts, host)
}

func (s *Service) presentCMSSourceInfo(ctx context.Context, src playbackdb.PlaybackCmsSource) (CMSSourceInfo, error) {
	learned := make([]string, 0)
	if s != nil && s.q != nil {
		rows, err := s.q.ListCMSLearnedHosts(ctx, src.ID)
		if err != nil {
			return CMSSourceInfo{}, err
		}
		learned = rows
	}
	return presentCMSSource(src, learned), nil
}

func cmsSourceAPIHosts(src playbackdb.PlaybackCmsSource) []string {
	base, err := url.Parse(src.BaseUrl)
	if err != nil {
		return nil
	}
	host := normalizeAllowedHost(base.Hostname())
	if host == "" {
		return nil
	}
	return []string{host}
}

func cmsSourceAllowsHost(src playbackdb.PlaybackCmsSource, host string) bool {
	return hostMatchesAny(host, cmsSourceAllowedHosts(src))
}

func (s *Service) refreshCMSHostCache(ctx context.Context) error {
	if s.q == nil {
		return nil
	}
	rows, err := s.q.ListCMSSources(ctx)
	if err != nil {
		return err
	}
	hosts := s.legacyAllowedHosts()
	for _, row := range rows {
		hosts = append(hosts, cmsSourceAllowedHosts(row)...)
		if row.AutoLearnHosts {
			learned, err := s.q.ListCMSLearnedHosts(ctx, row.ID)
			if err != nil {
				return err
			}
			hosts = append(hosts, learned...)
		}
	}
	s.setCMSHosts(hosts)
	return nil
}

func (s *Service) bootstrapLegacyCMS(ctx context.Context) {
	if s.q == nil || s.legacyCMSBaseURL == nil {
		return
	}
	rows, err := s.q.ListCMSSources(ctx)
	if err != nil || len(rows) > 0 {
		return
	}
	now := s.nowMS()
	err = s.q.CreateCMSSource(ctx, playbackdb.CreateCMSSourceParams{
		ID: newID(), Name: s.legacyCMSLabel, BaseUrl: s.legacyCMSBaseURL.String(),
		MediaHosts: strings.Join(s.legacyCMSMediaHosts, ","), Priority: 100, Enabled: true,
		HealthStatus: "unknown", CreatedAtMs: now, UpdatedAtMs: now,
	})
	if err != nil {
		slog.Warn("playback legacy CMS source was not created", "error_type", "database")
	}
}

func (s *Service) ListCMSSources(ctx context.Context) (CMSSourceList, error) {
	rows, err := s.q.ListCMSSources(ctx)
	if err != nil {
		return CMSSourceList{}, err
	}
	result := CMSSourceList{Items: make([]CMSSourceInfo, 0, len(rows))}
	for _, row := range rows {
		info, err := s.presentCMSSourceInfo(ctx, row)
		if err != nil {
			return CMSSourceList{}, err
		}
		result.Items = append(result.Items, info)
	}
	return result, nil
}

func (s *Service) RemoveCMSLearnedHost(ctx context.Context, sourceID, host string) (CMSSourceInfo, error) {
	if !validUUID(sourceID) {
		return CMSSourceInfo{}, errNotFound
	}
	source, err := s.q.GetCMSSource(ctx, sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return CMSSourceInfo{}, errNotFound
	}
	if err != nil {
		return CMSSourceInfo{}, err
	}
	normalized, ok := normalizeLearnedCMSHost(host)
	if !ok {
		return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "自动学习域名格式无效", 400)
	}
	if _, err := s.q.DeleteCMSLearnedHost(ctx, playbackdb.DeleteCMSLearnedHostParams{
		CmsSourceID: source.ID, Host: normalized,
	}); err != nil {
		return CMSSourceInfo{}, err
	}
	if err := s.refreshCMSHostCache(ctx); err != nil {
		return CMSSourceInfo{}, err
	}
	return s.presentCMSSourceInfo(ctx, source)
}

func (s *Service) CreateCMSSource(ctx context.Context, in CMSSourceInput) (CMSSourceInfo, error) {
	in, err := validateCMSSourceInput(in, s.allowInsecure)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	rows, err := s.q.ListCMSSources(ctx)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	for _, row := range rows {
		if strings.EqualFold(strings.TrimSpace(row.Name), in.Name) {
			return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_CONFLICT", "已存在同名 CMS 数据源", 409)
		}
		if sameCMSBaseURL(row.BaseUrl, in.BaseURL, s.allowInsecure) {
			return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_CONFLICT", "该 CMS 接口地址已配置", 409)
		}
	}
	now := s.nowMS()
	id := newID()
	if err := s.q.CreateCMSSource(ctx, playbackdb.CreateCMSSourceParams{
		ID: id, Name: in.Name, BaseUrl: in.BaseURL, MediaHosts: strings.Join(in.MediaHosts, ","),
		AutoLearnHosts: in.AutoLearnHosts, Priority: in.Priority, Enabled: true,
		HealthStatus: "unknown", CreatedAtMs: now, UpdatedAtMs: now,
	}); err != nil {
		return CMSSourceInfo{}, err
	}
	row, err := s.q.GetCMSSource(ctx, id)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	if err := s.refreshCMSHostCache(ctx); err != nil {
		return CMSSourceInfo{}, err
	}
	info, probeErr := s.probeCMSSource(ctx, row)
	if info.ID == "" {
		return CMSSourceInfo{}, probeErr
	}
	return info, nil
}

func (s *Service) UpdateCMSSource(ctx context.Context, id string, in CMSSourceInput) (CMSSourceInfo, error) {
	if !validUUID(id) {
		return CMSSourceInfo{}, errNotFound
	}
	if _, err := s.q.GetCMSSource(ctx, id); errors.Is(err, sql.ErrNoRows) {
		return CMSSourceInfo{}, errNotFound
	} else if err != nil {
		return CMSSourceInfo{}, err
	}
	in, err := validateCMSSourceInput(in, s.allowInsecure)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	rows, err := s.q.ListCMSSources(ctx)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(row.Name), in.Name) {
			return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_CONFLICT", "已存在同名 CMS 数据源", 409)
		}
		if sameCMSBaseURL(row.BaseUrl, in.BaseURL, s.allowInsecure) {
			return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_CONFLICT", "该 CMS 接口地址已配置", 409)
		}
	}
	if _, err := s.q.UpdateCMSSource(ctx, playbackdb.UpdateCMSSourceParams{
		Name: in.Name, BaseUrl: in.BaseURL, MediaHosts: strings.Join(in.MediaHosts, ","),
		AutoLearnHosts: in.AutoLearnHosts, Priority: in.Priority, UpdatedAtMs: s.nowMS(), ID: id,
	}); err != nil {
		return CMSSourceInfo{}, err
	}
	row, err := s.q.GetCMSSource(ctx, id)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	if err := s.refreshCMSHostCache(ctx); err != nil {
		return CMSSourceInfo{}, err
	}
	info, probeErr := s.probeCMSSource(ctx, row)
	if info.ID == "" {
		return CMSSourceInfo{}, probeErr
	}
	return info, nil
}

func sameCMSBaseURL(left, right string, allowInsecure bool) bool {
	leftURL, _, leftErr := normalizeCMSBaseURL(left, allowInsecure)
	rightURL, _, rightErr := normalizeCMSBaseURL(right, allowInsecure)
	if leftErr != nil || rightErr != nil {
		return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
	}
	return leftURL == rightURL
}

func (s *Service) SetCMSSourceState(ctx context.Context, id, action string) (CMSSourceInfo, error) {
	if !validUUID(id) {
		return CMSSourceInfo{}, errNotFound
	}
	if _, err := s.q.GetCMSSource(ctx, id); errors.Is(err, sql.ErrNoRows) {
		return CMSSourceInfo{}, errNotFound
	} else if err != nil {
		return CMSSourceInfo{}, err
	}
	switch strings.TrimSpace(action) {
	case "disable":
		if _, err := s.q.SetCMSSourceEnabled(ctx, playbackdb.SetCMSSourceEnabledParams{
			Enabled: false, UpdatedAtMs: s.nowMS(), ID: id,
		}); err != nil {
			return CMSSourceInfo{}, err
		}
		updated, err := s.q.GetCMSSource(ctx, id)
		if err != nil {
			return CMSSourceInfo{}, err
		}
		return s.presentCMSSourceInfo(ctx, updated)
	case "enable":
		if _, err := s.q.SetCMSSourceEnabled(ctx, playbackdb.SetCMSSourceEnabledParams{
			Enabled: true, UpdatedAtMs: s.nowMS(), ID: id,
		}); err != nil {
			return CMSSourceInfo{}, err
		}
		updated, err := s.q.GetCMSSource(ctx, id)
		if err != nil {
			return CMSSourceInfo{}, err
		}
		info, probeErr := s.probeCMSSource(ctx, updated)
		if info.ID == "" {
			return CMSSourceInfo{}, probeErr
		}
		if ctx.Err() != nil {
			return CMSSourceInfo{}, ctx.Err()
		}
		return info, nil
	default:
		return CMSSourceInfo{}, sourceFault("PLAYBACK_CMS_SOURCE_ACTION_INVALID", "不支持的数据源操作", 400)
	}
}

func (s *Service) ProbeCMSSource(ctx context.Context, id string) (CMSSourceInfo, error) {
	if !validUUID(id) {
		return CMSSourceInfo{}, errNotFound
	}
	row, err := s.q.GetCMSSource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return CMSSourceInfo{}, errNotFound
	}
	if err != nil {
		return CMSSourceInfo{}, err
	}
	info, probeErr := s.probeCMSSource(ctx, row)
	if info.ID == "" {
		return CMSSourceInfo{}, probeErr
	}
	return info, probeErr
}

func (s *Service) probeCMSSource(ctx context.Context, row playbackdb.PlaybackCmsSource) (CMSSourceInfo, error) {
	now := s.nowMS()
	_, probeErr := s.fetchCMS(ctx, row, url.Values{"ac": {"videolist"}, "pg": {"1"}})
	if probeErr != nil && (errors.Is(probeErr, context.Canceled) || ctx.Err() != nil) {
		info, infoErr := s.presentCMSSourceInfo(ctx, row)
		if infoErr != nil {
			return presentCMSSource(row, nil), probeErr
		}
		return info, probeErr
	}
	if probeErr == nil {
		if err := s.q.UpdateCMSSourceHealth(ctx, playbackdb.UpdateCMSSourceHealthParams{
			HealthStatus: "healthy", LastProbeAtMs: now, LastOkAtMs: now,
			LastErrorCode: "", LastErrorMessage: "", ConsecutiveFailures: 0, UpdatedAtMs: now, ID: row.ID,
		}); err != nil {
			return CMSSourceInfo{}, err
		}
	} else {
		code, message := "PLAYBACK_CMS_FAILED", "CMS 接口检测失败"
		if fault, ok := asFault(probeErr); ok {
			if fault.Code != "" {
				code = fault.Code
			}
			if fault.Message != "" {
				message = fault.Message
			}
		}
		if err := s.q.UpdateCMSSourceHealth(ctx, playbackdb.UpdateCMSSourceHealthParams{
			HealthStatus: "unavailable", LastProbeAtMs: now, LastOkAtMs: row.LastOkAtMs,
			LastErrorCode: code, LastErrorMessage: truncateRunes(message, 500),
			ConsecutiveFailures: row.ConsecutiveFailures + 1, UpdatedAtMs: now, ID: row.ID,
		}); err != nil {
			return CMSSourceInfo{}, err
		}
	}
	updated, err := s.q.GetCMSSource(ctx, row.ID)
	if err != nil {
		return CMSSourceInfo{}, err
	}
	info, infoErr := s.presentCMSSourceInfo(ctx, updated)
	if infoErr != nil {
		return CMSSourceInfo{}, infoErr
	}
	return info, probeErr
}

func (s *Service) ProbeDueCMSSources(ctx context.Context) (int, error) {
	if s.db == nil || s.q == nil {
		return 0, nil
	}
	now := s.now()
	interval := s.healthInterval
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	cooldown := s.healthCooldown
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	batch := s.healthBatch
	if batch <= 0 {
		batch = 20
	}
	targets, err := s.q.ListDueCMSSources(ctx, playbackdb.ListDueCMSSourcesParams{
		HealthyBeforeMs: now.Add(-interval).UnixMilli(),
		RetryBeforeMs:   now.Add(-cooldown).UnixMilli(),
		Limit:           int32(batch),
	})
	if err != nil {
		return 0, err
	}
	checked := 0
	for _, target := range targets {
		if ctx.Err() != nil {
			return checked, ctx.Err()
		}
		if _, probeErr := s.probeCMSSource(ctx, target); probeErr != nil && ctx.Err() != nil {
			return checked, ctx.Err()
		}
		checked++
	}
	return checked, nil
}

func (s *Service) cmsSourceForRequest(ctx context.Context, sourceID string, allowDisabled bool) (playbackdb.PlaybackCmsSource, error) {
	if s.q == nil {
		return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_NOT_CONFIGURED", "尚未配置可用的 CMS 数据源", 503)
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID != "" {
		if !validUUID(sourceID) {
			return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "CMS 数据源标识无效", 400)
		}
		row, err := s.q.GetCMSSource(ctx, sourceID)
		if errors.Is(err, sql.ErrNoRows) {
			return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_SOURCE_NOT_FOUND", "CMS 数据源不存在", 404)
		}
		if err != nil {
			return playbackdb.PlaybackCmsSource{}, err
		}
		if !row.Enabled && !allowDisabled {
			return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_SOURCE_DISABLED", "该 CMS 数据源已停用", 409)
		}
		return row, nil
	}
	rows, err := s.q.ListEnabledCMSSources(ctx)
	if err != nil {
		return playbackdb.PlaybackCmsSource{}, err
	}
	if len(rows) == 0 {
		return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_NOT_CONFIGURED", "尚未配置可用的 CMS 数据源", 503)
	}
	if len(rows) == 1 {
		return rows[0], nil
	}
	return playbackdb.PlaybackCmsSource{}, sourceFault("PLAYBACK_CMS_SOURCE_REQUIRED", "存在多个 CMS 数据源，请先选择来源", 400)
}

func cmsEndpoint(baseURL string, params url.Values) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Hostname() == "" {
		return "", sourceFault("PLAYBACK_CMS_SOURCE_INVALID", "CMS 接口地址无效", 400)
	}
	target := *base
	query := target.Query()
	for _, key := range []string{"ac", "wd", "ids", "pg"} {
		query.Del(key)
	}
	for key, values := range params {
		for _, value := range values {
			query.Add(key, value)
		}
	}
	target.RawQuery = query.Encode()
	return target.String(), nil
}

func cmsSourcePageURL(raw string) string {
	page, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	page.RawQuery = ""
	page.ForceQuery = false
	page.Fragment = ""
	return truncateRunes(page.String(), 1024)
}

func (s *Service) fetchCMS(ctx context.Context, source playbackdb.PlaybackCmsSource, params url.Values) (*macCMSResponse, error) {
	endpoint, err := cmsEndpoint(source.BaseUrl, params)
	if err != nil {
		return nil, err
	}
	allowed := cmsSourceAPIHosts(source)
	checkHost := func(host string) bool { return hostMatchesAny(host, allowed) }
	body, _, err := s.fetchLimited(ctx, endpoint, "application/json,text/plain,*/*", cmsResponseLimit, checkHost)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return nil, err
		}
		if fault, ok := asFault(err); ok {
			if fault.Code == "PLAYBACK_HOST_NOT_ALLOWED" {
				return nil, sourceFault("PLAYBACK_HOST_NOT_ALLOWED", "CMS 接口重定向到了未授权域名", 502)
			}
			message := fault.Message
			if message == "" {
				message = "无法读取 CMS 接口，请检查配置与网络"
			}
			status := fault.Status
			if status < 400 {
				status = 502
			}
			return nil, sourceFault("PLAYBACK_CMS_FAILED", message, status)
		}
		return nil, sourceFault("PLAYBACK_CMS_FAILED", "无法读取 CMS 接口，请检查配置与网络", 502)
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	var response macCMSResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, sourceFault("PLAYBACK_CMS_INVALID", "CMS 接口返回的数据格式无效", 502)
	}
	if int(response.Code) != 1 || response.List == nil {
		return nil, sourceFault("PLAYBACK_CMS_INVALID", "CMS 接口返回的数据不符合 MacCMS 规范", 502)
	}
	return &response, nil
}
