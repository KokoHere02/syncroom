package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"time"

	"syncroom/internal/playback/playbackdb"
)

const (
	manualBlockedErrorCode = "PLAYBACK_MANUAL_BLOCKED"
	clientFailureErrorCode = "PLAYBACK_CLIENT_FAILURES"
)

var (
	sourceReportErrorCodes = map[string]struct{}{
		"HLS_MANIFEST_LOAD":  {},
		"HLS_MANIFEST_PARSE": {},
		"HLS_SEGMENT_LOAD":   {},
		"HLS_SEGMENT_PARSE":  {},
		"HLS_KEY_LOAD":       {},
		"HLS_NETWORK":        {},
		"MEDIA_NETWORK":      {},
	}
	sourceReportStages = map[string]struct{}{
		"manifest": {},
		"segment":  {},
		"key":      {},
		"playback": {},
	}
)

type SourceReportInput struct {
	ReportID  string `json:"report_id"`
	ErrorCode string `json:"error_code"`
	Stage     string `json:"stage"`
}

type SourceReportResult struct {
	Accepted     bool   `json:"accepted"`
	AutoDisabled bool   `json:"auto_disabled"`
	Status       string `json:"status"`
}

func (s *Service) configureHealth() {
	if raw := strings.TrimSpace(os.Getenv("PLAYBACK_HEALTH_INTERVAL")); raw != "" {
		if value, err := time.ParseDuration(raw); err == nil && value >= 10*time.Second {
			s.healthInterval = value
		} else {
			slog.Warn("invalid PLAYBACK_HEALTH_INTERVAL; using default 30m")
		}
	}
	if raw := strings.TrimSpace(os.Getenv("PLAYBACK_HEALTH_COOLDOWN")); raw != "" {
		if value, err := time.ParseDuration(raw); err == nil && value >= 5*time.Second {
			s.healthCooldown = value
		} else {
			slog.Warn("invalid PLAYBACK_HEALTH_COOLDOWN; using default 10m")
		}
	}
}

func (s *Service) RunHealth(ctx context.Context) {
	if s.db == nil {
		return
	}
	tick := time.Minute
	if s.healthCooldown > 0 && s.healthCooldown < tick {
		tick = s.healthCooldown
	}
	if s.healthInterval > 0 && s.healthInterval < tick {
		tick = s.healthInterval
	}
	if tick < 2*time.Second {
		tick = 2 * time.Second
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		checked, err := s.ProbeDueSources(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("playback health cycle failed", "error_type", fmt.Sprintf("%T", err))
		} else if checked > 0 {
			slog.Info("playback health probes finished", "sources", checked)
		}
		checked, err = s.ProbeDueCMSSources(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("playback CMS health cycle failed", "error_type", fmt.Sprintf("%T", err))
		} else if checked > 0 {
			slog.Info("playback CMS health probes finished", "sources", checked)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) ProbeDueSources(ctx context.Context) (int, error) {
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
	if err := s.q.DeleteOldSourceReports(ctx, now.Add(-24*time.Hour).UnixMilli()); err != nil && ctx.Err() == nil {
		slog.Warn("playback report cleanup failed", "error_type", fmt.Sprintf("%T", err))
	}
	batch := s.healthBatch
	if batch <= 0 {
		batch = 20
	}
	targets, err := s.q.ListDueProbeSources(ctx, playbackdb.ListDueProbeSourcesParams{
		ReadyBeforeMs: now.Add(-interval).UnixMilli(),
		RetryBeforeMs: now.Add(-cooldown).UnixMilli(),
		Limit:         int32(batch),
	})
	if err != nil {
		return 0, err
	}
	checked := 0
	for _, target := range targets {
		if ctx.Err() != nil {
			return checked, ctx.Err()
		}
		_, probeErr := s.probeSource(ctx, target.ResourceID, target.ID)
		if probeErr != nil && ctx.Err() != nil {
			return checked, ctx.Err()
		}
		checked++
	}
	return checked, nil
}

func (s *Service) ProbeSource(ctx context.Context, resourceID, sourceID string) (SourceInfo, error) {
	return s.probeSource(ctx, resourceID, sourceID)
}

func (s *Service) probeSource(ctx context.Context, resourceID, sourceID string) (SourceInfo, error) {
	if !validUUID(resourceID) || !validUUID(sourceID) {
		return SourceInfo{}, errNotFound
	}
	src, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if errors.Is(err, sql.ErrNoRows) {
		return SourceInfo{}, errNotFound
	}
	if err != nil {
		return SourceInfo{}, err
	}
	resource, err := s.q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return SourceInfo{}, errNotFound
	}
	if err != nil {
		return SourceInfo{}, err
	}
	now := s.nowMS()
	resolvedMedia, probeErr := s.resolveLocatorMedia(ctx, src.Provider, src.LocatorType, src.Locator)
	resolved := resolvedMedia.URL
	var facts mediaFacts
	if probeErr == nil {
		checkHost := func(host string) bool { return s.hostAllowed(src.Provider, host) }
		if src.Provider == "maccms" && s.q != nil {
			if row, rowErr := s.q.GetResourceCMSSource(ctx, resourceID); rowErr == nil {
				if source, sourceErr := s.q.GetCMSSource(ctx, row.CmsSourceID); sourceErr == nil {
					if policy, policyErr := s.newCMSHostPolicy(ctx, source); policyErr == nil {
						checkHost = func(host string) bool { return policy.Allows(ctx, host) }
					}
				}
			}
		}
		delivery := src.Delivery
		if resolvedMedia.Delivery != "" {
			delivery = resolvedMedia.Delivery
		}
		facts, probeErr = s.probeMediaURL(ctx, resolved, delivery, checkHost)
	}
	segmentProbeTimedOut := errors.Is(probeErr, errHLSSegmentProbeTimeout)
	if segmentProbeTimedOut {
		probeErr = nil
	}
	mismatch := false
	if probeErr == nil {
		reference, refErr := s.referenceSourceDuration(ctx, resourceID, src.ID, resource)
		if refErr != nil {
			return SourceInfo{}, refErr
		}
		if reference > 0 && !durationsWithinTolerance(reference, facts.DurationMS) {
			mismatch = true
			probeErr = sourceFault("PLAYBACK_DURATION_MISMATCH", fmt.Sprintf(
				"该线路时长与片源不一致（片源 %.1f 秒，本线路 %.1f 秒），不能作为同片备用线路",
				float64(reference)/1000, float64(facts.DurationMS)/1000,
			), 422)
		}
	}
	if probeErr == nil {
		if segmentProbeTimedOut {
			if src.Status == "blocked" {
				if err = s.q.UpdateBlockedSourceProbe(ctx, playbackdb.UpdateBlockedSourceProbeParams{
					LastProbeAtMs: now, LastOkAtMs: src.LastOkAtMs, LastErrorCode: "PLAYBACK_PROBE_TIMEOUT", UpdatedAtMs: now, ID: src.ID,
				}); err != nil {
					return SourceInfo{}, err
				}
			} else if err = s.q.UpdateSourceHealth(ctx, playbackdb.UpdateSourceHealthParams{
				Status: "degraded", DurationMs: facts.DurationMS, Width: facts.Width, Height: facts.Height,
				BitrateKbps: facts.BitrateKbps, LastProbeAtMs: now, LastOkAtMs: src.LastOkAtMs,
				LastErrorCode: "PLAYBACK_PROBE_TIMEOUT", ConsecutiveFailures: 0, UnavailableAtMs: 0,
				UpdatedAtMs: now, ID: src.ID,
			}); err != nil {
				return SourceInfo{}, err
			}
		} else if src.Status == "blocked" {
			if err = s.q.UpdateBlockedSourceProbe(ctx, playbackdb.UpdateBlockedSourceProbeParams{
				LastProbeAtMs: now, LastOkAtMs: now, LastErrorCode: "", UpdatedAtMs: now, ID: src.ID,
			}); err != nil {
				return SourceInfo{}, err
			}
		} else if err = s.q.UpdateSourceHealth(ctx, playbackdb.UpdateSourceHealthParams{
			Status: "ready", DurationMs: facts.DurationMS, Width: facts.Width, Height: facts.Height,
			BitrateKbps: facts.BitrateKbps, LastProbeAtMs: now, LastOkAtMs: now, LastErrorCode: "",
			ConsecutiveFailures: 0, UnavailableAtMs: 0, UpdatedAtMs: now, ID: src.ID,
		}); err != nil {
			return SourceInfo{}, err
		}
	} else {
		if errors.Is(probeErr, context.Canceled) || errors.Is(probeErr, context.DeadlineExceeded) || ctx.Err() != nil {
			return SourceInfo{}, probeErr
		}
		code := "PLAYBACK_PROBE_FAILED"
		if fault, ok := asFault(probeErr); ok && fault.Code != "" {
			code = fault.Code
		}
		if src.Status == "blocked" {
			if err = s.q.UpdateBlockedSourceProbe(ctx, playbackdb.UpdateBlockedSourceProbeParams{
				LastProbeAtMs: now, LastOkAtMs: src.LastOkAtMs, LastErrorCode: code, UpdatedAtMs: now, ID: src.ID,
			}); err != nil {
				return SourceInfo{}, err
			}
		} else {
			nextStatus := "unavailable"
			failures := src.ConsecutiveFailures + 1
			unavailableAt := now
			switch {
			case mismatch:
				unavailableAt = 0
			case src.Status == "ready":
				if failures < 2 {
					nextStatus = "degraded"
					unavailableAt = 0
				}
			case src.Status == "degraded":
				nextStatus = "unavailable"
				unavailableAt = now
			case src.Status == "unavailable":
				if src.UnavailableAtMs == 0 {
					unavailableAt = 0
				}
			default:
				unavailableAt = now
			}
			if err = s.q.UpdateSourceHealth(ctx, playbackdb.UpdateSourceHealthParams{
				Status: nextStatus, DurationMs: src.DurationMs, Width: src.Width, Height: src.Height,
				BitrateKbps: src.BitrateKbps, LastProbeAtMs: now, LastOkAtMs: src.LastOkAtMs,
				LastErrorCode: code, ConsecutiveFailures: failures, UnavailableAtMs: unavailableAt,
				UpdatedAtMs: now, ID: src.ID,
			}); err != nil {
				return SourceInfo{}, err
			}
		}
	}
	if err = s.recomputeResourceProbe(ctx, resourceID); err != nil {
		return SourceInfo{}, err
	}
	src, err = s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if err != nil {
		return SourceInfo{}, err
	}
	return presentSource(src), probeErr
}

func (s *Service) referenceSourceDuration(ctx context.Context, resourceID, sourceID string, resource playbackdb.PlaybackResource) (int64, error) {
	sources, err := s.q.ListSources(ctx, resourceID)
	if err != nil {
		return 0, err
	}
	var reference int64
	for _, other := range sources {
		if other.ID == sourceID || (other.Status != "ready" && other.Status != "degraded") || other.DurationMs <= 0 {
			continue
		}
		if reference == 0 || other.DurationMs < reference {
			reference = other.DurationMs
		}
	}
	if reference == 0 {
		reference = resource.DurationMs
	}
	return reference, nil
}

func durationsWithinTolerance(reference, candidate int64) bool {
	if reference <= 0 || candidate <= 0 {
		return false
	}
	diff := float64(candidate) - float64(reference)
	if diff < 0 {
		diff = -diff
	}
	return diff <= math.Abs(float64(durationToleranceMS))
}

func (s *Service) SetSourceState(ctx context.Context, resourceID, sourceID, action string) (SourceInfo, error) {
	if !validUUID(resourceID) || !validUUID(sourceID) {
		return SourceInfo{}, errNotFound
	}
	if _, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SourceInfo{}, errNotFound
		}
		return SourceInfo{}, err
	}
	now := s.nowMS()
	switch strings.TrimSpace(action) {
	case "disable":
		if err := s.q.SetSourceBlocked(ctx, playbackdb.SetSourceBlockedParams{
			UpdatedAtMs: now, ID: sourceID, ResourceID: resourceID,
		}); err != nil {
			return SourceInfo{}, err
		}
		if err := s.recomputeResourceProbe(ctx, resourceID); err != nil {
			return SourceInfo{}, err
		}
	case "enable":
		if err := s.q.SetSourceEnabled(ctx, playbackdb.SetSourceEnabledParams{
			UpdatedAtMs: now, ID: sourceID, ResourceID: resourceID,
		}); err != nil {
			return SourceInfo{}, err
		}
		if _, probeErr := s.probeSource(ctx, resourceID, sourceID); probeErr != nil && ctx.Err() != nil {
			return SourceInfo{}, ctx.Err()
		}
	default:
		return SourceInfo{}, sourceFault("PLAYBACK_SOURCE_ACTION_INVALID", "不支持的线路操作", 400)
	}
	src, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if err != nil {
		return SourceInfo{}, err
	}
	return presentSource(src), nil
}

func (s *Service) UpdateSourcePriority(ctx context.Context, resourceID, sourceID string, priority int32) (SourceInfo, error) {
	if !validUUID(resourceID) || !validUUID(sourceID) {
		return SourceInfo{}, errNotFound
	}
	if priority < 1 || priority > 10000 {
		return SourceInfo{}, sourceFault("PLAYBACK_SOURCE_INVALID", "线路优先级必须在 1 到 10000 之间", 400)
	}
	changed, err := s.q.UpdateSourcePriority(ctx, playbackdb.UpdateSourcePriorityParams{
		Priority: priority, UpdatedAtMs: s.nowMS(), ID: sourceID, ResourceID: resourceID,
	})
	if err != nil {
		return SourceInfo{}, err
	}
	if changed == 0 {
		return SourceInfo{}, errNotFound
	}
	src, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if err != nil {
		return SourceInfo{}, err
	}
	return presentSource(src), nil
}

func validateSourceReport(in SourceReportInput) (SourceReportInput, error) {
	in.ReportID = strings.TrimSpace(in.ReportID)
	in.ErrorCode = strings.ToUpper(strings.TrimSpace(in.ErrorCode))
	in.Stage = strings.ToLower(strings.TrimSpace(in.Stage))
	if !validUUID(in.ReportID) {
		return in, sourceFault("PLAYBACK_REPORT_INVALID", "播放故障上报标识无效", 400)
	}
	if _, ok := sourceReportErrorCodes[in.ErrorCode]; !ok {
		return in, sourceFault("PLAYBACK_REPORT_INVALID", "播放故障类型无效", 400)
	}
	if _, ok := sourceReportStages[in.Stage]; !ok {
		return in, sourceFault("PLAYBACK_REPORT_INVALID", "播放故障阶段无效", 400)
	}
	return in, nil
}

func (s *Service) ReportSourceFailure(ctx context.Context, viewer, resourceID, sourceID string, in SourceReportInput) (SourceReportResult, error) {
	if !validUUID(viewer) {
		return SourceReportResult{}, sourceFault("UNAUTHENTICATED", "请先登录", 401)
	}
	if !validUUID(resourceID) || !validUUID(sourceID) {
		return SourceReportResult{}, errNotFound
	}
	in, err := validateSourceReport(in)
	if err != nil {
		return SourceReportResult{}, err
	}
	src, err := s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
	if errors.Is(err, sql.ErrNoRows) {
		return SourceReportResult{}, errNotFound
	}
	if err != nil {
		return SourceReportResult{}, err
	}
	resource, err := s.q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return SourceReportResult{}, errNotFound
	}
	if err != nil {
		return SourceReportResult{}, err
	}
	if resource.Kind != "external" || resource.Visibility != "public" || resource.RightsStatus != "verified" {
		return SourceReportResult{}, sourceFault("PLAYBACK_FORBIDDEN", "无权上报该播放资源", 403)
	}
	now := s.nowMS()
	if _, err := s.q.InsertSourceReport(ctx, playbackdb.InsertSourceReportParams{
		SourceID: sourceID, ReportID: in.ReportID, ReporterUserID: viewer,
		ErrorCode: in.ErrorCode, Stage: in.Stage, CreatedAtMs: now,
	}); err != nil {
		return SourceReportResult{}, err
	}
	result := SourceReportResult{Accepted: true, Status: src.Status}
	if src.Status != "ready" && src.Status != "degraded" {
		return result, nil
	}
	count, err := s.q.CountSourceReports(ctx, playbackdb.CountSourceReportsParams{
		SourceID: sourceID, CreatedAtMs: now - clientFailureWindow.Milliseconds(),
	})
	if err != nil {
		return SourceReportResult{}, err
	}
	if count < clientFailureThreshold {
		return result, nil
	}
	if err := s.q.UpdateSourceHealth(ctx, playbackdb.UpdateSourceHealthParams{
		Status: "unavailable", DurationMs: src.DurationMs, Width: src.Width, Height: src.Height,
		BitrateKbps: src.BitrateKbps, LastProbeAtMs: src.LastProbeAtMs, LastOkAtMs: src.LastOkAtMs,
		LastErrorCode: clientFailureErrorCode, ConsecutiveFailures: src.ConsecutiveFailures + 1,
		UnavailableAtMs: now, UpdatedAtMs: now, ID: src.ID,
	}); err != nil {
		return SourceReportResult{}, err
	}
	if err := s.recomputeResourceProbe(ctx, resourceID); err != nil {
		return SourceReportResult{}, err
	}
	result.AutoDisabled = true
	result.Status = "unavailable"
	return result, nil
}
