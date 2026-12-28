package playback

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"

	"syncroom/internal/bilibili"
	"syncroom/internal/playback/playbackdb"
)

type LearningPlaybackInput struct {
	LearningResourceID string
	CollectionID       string
	CollectionTitle    string
	ItemKey            string
	ItemTitle          string
	LineKey            string
	LineTitle          string
	Provider           string
	Title              string
	Description        string
	CoverURL           string
	SourcePageURL      string
	Organization       string
	LicenseCode        string
	LicenseURL         string
	MediaURL           string
	BVID               string
	Page               int
}

func learningPlaybackResourceID(learningResourceID string) string {
	sum := sha256.Sum256([]byte("syncroom:learning-resource\x00" + learningResourceID))
	var id [16]byte
	copy(id[:], sum[:16])
	id[6] = id[6]&0x0f | 0x50
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func learningSourceProvider(mediaURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(mediaURL))
	if err != nil {
		return "learning"
	}
	host := parsed.Hostname()
	switch {
	case hostMatchesAny(host, []string{"ocw.mit.edu"}):
		return "mit_ocw"
	case hostAllowed("cs50", host):
		return "cs50"
	case hostAllowed("blender", host):
		return "blender"
	case hostAllowed("internet_archive", host):
		return "internet_archive"
	default:
		return "learning"
	}
}

func learningHTTPSURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
		return ""
	}
	return parsed.String()
}

func (s *Service) learningLock(learningResourceID string) *sync.Mutex {
	lock, _ := s.learningLocks.LoadOrStore(learningResourceID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (s *Service) PrepareLearningPlayback(ctx context.Context, actor string, in LearningPlaybackInput) (ResourceDetail, error) {
	in.LearningResourceID = strings.TrimSpace(in.LearningResourceID)
	in.MediaURL = strings.TrimSpace(in.MediaURL)
	if !validUUID(in.LearningResourceID) {
		return ResourceDetail{}, errNotFound
	}
	provider := learningSourceProvider(in.MediaURL)
	locatorType := "url"
	locator := ""
	delivery := "mp4"
	bilibiliBVID := ""
	if strings.EqualFold(strings.TrimSpace(in.Provider), "bilibili") || strings.TrimSpace(in.BVID) != "" {
		reference, parseErr := bilibili.ParseLocator(bilibili.Locator(bilibili.Reference{
			BVID: strings.TrimSpace(in.BVID), Page: in.Page,
		}))
		if parseErr != nil {
			return ResourceDetail{}, sourceFault("PLAYBACK_LOCATOR_INVALID", "哔哩哔哩视频或分 P 无效", 400)
		}
		resolved, resolveErr := s.resolveBilibiliLocator(ctx, bilibili.Locator(reference))
		if resolveErr != nil {
			return ResourceDetail{}, resolveErr
		}
		if _, validateErr := s.validateRemoteURL(resolved.URL, func(host string) bool {
			return s.hostAllowed("bilibili", host)
		}); validateErr != nil {
			return ResourceDetail{}, validateErr
		}
		provider = "bilibili"
		bilibiliBVID = reference.BVID
		locatorType = "external_id"
		locator = bilibili.Locator(reference)
		delivery = resolved.Delivery
		if delivery == "" {
			delivery = "mp4"
		}
	} else {
		mediaURL, validateErr := s.validateRemoteURL(in.MediaURL, func(host string) bool {
			return hostAllowed(provider, host)
		})
		if validateErr != nil {
			return ResourceDetail{}, validateErr
		}
		if !strings.EqualFold(path.Ext(mediaURL.Path), ".mp4") {
			return ResourceDetail{}, sourceFault("PLAYBACK_LOCATOR_INVALID", "学习视频地址必须是 HTTPS MP4 文件", 400)
		}
		locator = mediaURL.String()
	}

	title := truncateRunes(strings.TrimSpace(in.Title), 200)
	if title == "" {
		return ResourceDetail{}, sourceFault("PLAYBACK_RESOURCE_INVALID", "学习课程标题为空", 400)
	}
	if in.CollectionID == "" {
		if provider == "bilibili" {
			in.CollectionID = bilibiliBVID
		} else {
			in.CollectionID = in.LearningResourceID
		}
	}
	if in.ItemKey == "" {
		if provider == "bilibili" {
			in.ItemKey = bilibili.PageItemKey(in.Page)
		} else {
			in.ItemKey = learningDefaultItemKey
		}
	}
	if in.LineKey == "" {
		in.LineKey = learningDefaultLineKey
	}
	if in.LineTitle == "" {
		if in.LineKey == learningDefaultLineKey {
			in.LineTitle = "默认线路"
		} else {
			in.LineTitle = in.LineKey
		}
	}
	if in.CollectionTitle == "" {
		if provider == "bilibili" {
			in.CollectionTitle = bilibili.StripPageSuffix(title)
		} else {
			in.CollectionTitle = title
		}
	}
	if in.ItemTitle == "" {
		if provider == "bilibili" {
			in.ItemTitle = "P" + strconv.Itoa(in.Page)
		} else {
			in.ItemTitle = title
		}
	}
	attribution := strings.TrimSpace(in.Organization)
	if attribution == "" {
		switch in.Provider {
		case "mit_learn":
			attribution = "MIT Learn"
		case "oersi":
			attribution = "OERSI"
		case "bilibili":
			attribution = "哔哩哔哩"
		default:
			attribution = "学习资源"
		}
	}
	resourceInput, err := validateResourceInput(ResourceInput{
		Title:         title,
		Description:   truncateRunes(strings.TrimSpace(in.Description), 5000),
		CoverURL:      learningHTTPSURL(in.CoverURL),
		Visibility:    "public",
		RightsStatus:  "verified",
		LicenseCode:   truncateRunes(strings.TrimSpace(in.LicenseCode), 64),
		LicenseURL:    learningHTTPSURL(in.LicenseURL),
		Attribution:   truncateRunes(attribution, 500),
		SourcePageURL: learningHTTPSURL(in.SourcePageURL),
	})
	if err != nil {
		return ResourceDetail{}, err
	}

	lock := s.learningLock(in.LearningResourceID)
	lock.Lock()
	defer lock.Unlock()

	resourceID := learningPlaybackResourceID(in.LearningResourceID)
	resource, err := s.q.GetResource(ctx, resourceID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		now := s.nowMS()
		createdBy := sql.NullString{String: actor, Valid: validUUID(actor)}
		createErr := s.q.CreateResource(ctx, playbackdb.CreateResourceParams{
			ID: resourceID, Kind: "external", Title: resourceInput.Title,
			Description: resourceInput.Description, CoverUrl: resourceInput.CoverURL,
			DurationMs: 0, Status: "probing", Visibility: resourceInput.Visibility,
			RightsStatus: resourceInput.RightsStatus, LicenseCode: resourceInput.LicenseCode,
			LicenseUrl: resourceInput.LicenseURL, Attribution: resourceInput.Attribution,
			SourcePageUrl: resourceInput.SourcePageURL, CreatedByUserID: createdBy,
			CreatedAtMs: now, UpdatedAtMs: now,
		})
		if createErr != nil {
			if _, getErr := s.q.GetResource(ctx, resourceID); getErr != nil {
				return ResourceDetail{}, createErr
			}
		}
	case err != nil:
		return ResourceDetail{}, err
	default:
		if resource.Kind != "external" {
			return ResourceDetail{}, sourceFault("PLAYBACK_RESOURCE_KIND", "学习资源播放类型无效", 400)
		}
		if resource.Status == "blocked" {
			return ResourceDetail{}, sourceFault("PLAYBACK_RESOURCE_BLOCKED", "该学习视频已被禁用", 403)
		}
		if resource.Visibility != "public" || resource.RightsStatus != "verified" {
			return ResourceDetail{}, sourceFault("PLAYBACK_NOT_PUBLIC", "该学习视频当前不可播放", 403)
		}
	}

	locatorHash := hashLocator(locator)
	source, err := s.q.SourceByHash(ctx, playbackdb.SourceByHashParams{
		ResourceID: resourceID, LocatorHash: locatorHash,
	})
	if errors.Is(err, sql.ErrNoRows) {
		now := s.nowMS()
		sourceID := newID()
		createErr := s.q.CreateSource(ctx, playbackdb.CreateSourceParams{
			ID: sourceID, ResourceID: resourceID, Provider: provider, Delivery: delivery,
			LocatorType: locatorType, Locator: locator, LocatorHash: locatorHash,
			VariantLabel: "default", Status: "candidate", Priority: 1,
			CreatedAtMs: now, UpdatedAtMs: now,
		})
		if createErr != nil {
			source, err = s.q.SourceByHash(ctx, playbackdb.SourceByHashParams{
				ResourceID: resourceID, LocatorHash: locatorHash,
			})
			if err != nil {
				return ResourceDetail{}, createErr
			}
		} else {
			source, err = s.q.GetSource(ctx, playbackdb.GetSourceParams{ID: sourceID, ResourceID: resourceID})
		}
	}
	if err != nil {
		return ResourceDetail{}, err
	}
	if source.Status == "blocked" {
		return ResourceDetail{}, sourceFault("PLAYBACK_SOURCE_BLOCKED", "该学习视频线路已被禁用", 403)
	}
	if source.Status != "ready" && source.Status != "degraded" {
		probed, probeErr := s.probeSource(ctx, resourceID, source.ID)
		if probeErr != nil {
			if ctx.Err() != nil {
				return ResourceDetail{}, ctx.Err()
			}
			detail := truncateRunes(faultMessage(probeErr, "课程视频暂时无法加载，请稍后重试"), 400)
			return ResourceDetail{}, sourceFault("PLAYBACK_LEARNING_UNAVAILABLE", detail, 422)
		}
		if probed.Status != "ready" && probed.Status != "degraded" {
			return ResourceDetail{}, sourceFault("PLAYBACK_LEARNING_UNAVAILABLE", "课程视频暂时无法加载，请稍后重试", 422)
		}
	}
	if err = s.recomputeResourceProbe(ctx, resourceID); err != nil {
		return ResourceDetail{}, err
	}
	detail, err := s.AdminDetail(ctx, resourceID)
	if err != nil {
		return ResourceDetail{}, err
	}
	if detail.Status != "ready" && detail.Status != "degraded" {
		return ResourceDetail{}, sourceFault("PLAYBACK_LEARNING_UNAVAILABLE", "课程视频暂时无法加载，请稍后重试", 422)
	}
	if detail.DurationMS <= 0 {
		return ResourceDetail{}, sourceFault("PLAYBACK_DURATION_MISSING", "未能读取课程视频时长，请稍后重试", 422)
	}
	if err := s.recordLearningOrigin(ctx, detail.ID, in); err != nil {
		return ResourceDetail{}, err
	}
	return detail, nil
}
