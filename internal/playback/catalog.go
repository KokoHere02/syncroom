package playback

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"syncroom/internal/bilibili"
	"syncroom/internal/mediacatalog"
	"syncroom/internal/playback/playbackdb"
)

const (
	learningDefaultItemKey = "video:0"
	learningDefaultLineKey = "default"
)

func (f *Fault) CatalogFault() (string, string, int) {
	return f.Code, f.Message, f.Status
}

func cmsCatalogItemKey(sourceID, vodID string, episodeIndex int) string {
	return sourceID + ":" + vodID + ":" + strconv.Itoa(episodeIndex)
}

func parseCMSCatalogItemKey(key string) (string, string, int, error) {
	parts := strings.Split(key, ":")
	if len(parts) != 3 || !validUUID(parts[0]) || !cmsVodIDPattern.MatchString(parts[1]) {
		return "", "", 0, sourceFault("PLAYBACK_CATALOG_INPUT", "所选 CMS 片源标识无效", 400)
	}
	episodeIndex, err := strconv.Atoi(parts[2])
	if err != nil || episodeIndex < 0 || episodeIndex > maxDynamicEpisodeIndex {
		return "", "", 0, sourceFault("PLAYBACK_CATALOG_INPUT", "所选 CMS 剧集无效", 400)
	}
	return parts[0], parts[1], episodeIndex, nil
}

func (s *Service) recordCMSOrigin(
	ctx context.Context,
	work catalogWorkLookup,
	source playbackdb.PlaybackCmsSource,
	resourceID string,
	vodID string,
	episodeIndex int,
	episodeName string,
	lineName string,
) error {
	now := s.nowMS()
	return s.q.UpsertPlaybackOrigin(ctx, playbackdb.UpsertPlaybackOriginParams{
		ResourceID:      resourceID,
		Provider:        mediacatalog.ProviderCMS,
		CollectionID:    work.ID,
		ItemKey:         cmsCatalogItemKey(source.ID, vodID, episodeIndex),
		LineKey:         lineName,
		CollectionTitle: truncateRunes(work.Title, 200),
		ItemTitle:       truncateRunes(episodeName, 200),
		LineTitle:       truncateRunes(lineName, 64),
		CreatedAtMs:     now,
		UpdatedAtMs:     now,
	})
}

func (s *Service) recordLearningOrigin(ctx context.Context, resourceID string, in LearningPlaybackInput) error {
	now := s.nowMS()
	return s.q.UpsertPlaybackOrigin(ctx, playbackdb.UpsertPlaybackOriginParams{
		ResourceID:      resourceID,
		Provider:        mediacatalog.ProviderLearning,
		CollectionID:    truncateRunes(in.CollectionID, 64),
		ItemKey:         truncateRunes(in.ItemKey, 191),
		LineKey:         truncateRunes(in.LineKey, 64),
		CollectionTitle: truncateRunes(in.CollectionTitle, 200),
		ItemTitle:       truncateRunes(in.ItemTitle, 200),
		LineTitle:       truncateRunes(in.LineTitle, 64),
		CreatedAtMs:     now,
		UpdatedAtMs:     now,
	})
}

func (s *Service) ResolveCatalogSelection(ctx context.Context, actor string, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	selection = selection.Normalized()
	if err := selection.Validate(); err != nil {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_INPUT", "所选片源、线路或剧集无效", 400)
	}
	switch selection.Provider {
	case mediacatalog.ProviderCMS:
		return s.resolveCMSCatalogSelection(ctx, actor, selection)
	case mediacatalog.ProviderLearning:
		return s.resolveLearningCatalogSelection(ctx, actor, selection)
	default:
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_UNSUPPORTED", "暂不支持该类型的播放目录", 422)
	}
}

func (s *Service) resolveCMSCatalogSelection(ctx context.Context, actor string, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	if !validUUID(selection.CollectionID) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_INPUT", "所选作品标识无效", 400)
	}
	sourceID, vodID, episodeIndex, err := parseCMSCatalogItemKey(selection.ItemKey)
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	result, err := s.PrepareWorkPlayback(ctx, actor, selection.CollectionID, DynamicPlaybackInput{
		SourceID: sourceID, VodID: vodID, EpisodeIndex: &episodeIndex, LineName: selection.LineKey,
	})
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	origin, err := s.q.GetPlaybackOriginByResource(ctx, result.Resource.ID)
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	return mediacatalog.Resolution{
		PlaybackResourceID: result.Resource.ID,
		DurationMS:         result.Resource.DurationMS,
		Selection: mediacatalog.Metadata{
			Provider:        origin.Provider,
			CollectionID:    origin.CollectionID,
			CollectionTitle: origin.CollectionTitle,
			ItemKey:         origin.ItemKey,
			ItemTitle:       origin.ItemTitle,
			LineKey:         origin.LineKey,
			LineTitle:       origin.LineTitle,
		},
	}, nil
}

func (s *Service) resolveLearningCatalogSelection(ctx context.Context, actor string, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	if validUUID(selection.CollectionID) {
		return s.resolveLegacyLearningSelection(ctx, selection)
	}
	if !bilibili.IsBVID(selection.CollectionID) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_INPUT", "所选学习合集标识无效", 400)
	}
	if selection.LineKey != learningDefaultLineKey {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_UNSUPPORTED", "该学习合集暂不支持切换播放线路", 422)
	}
	page, ok := bilibili.ParsePageItemKey(selection.ItemKey)
	if !ok {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_INPUT", "所选学习分集无效", 400)
	}
	externalID := bilibili.ExternalID(bilibili.Reference{BVID: selection.CollectionID, Page: page})
	var resourceID, title, episodeTitle, description string
	var pageURL, imageURL, organization, licenseCode, licenseURL string
	err := s.db.QueryRowContext(ctx, `SELECT id,title,episode_title,description,url,image_url,organization,license_code,license_url
 FROM learning_resources WHERE provider='bilibili' AND external_id=? AND review_status='approved'`, externalID).Scan(
		&resourceID, &title, &episodeTitle, &description, &pageURL, &imageURL, &organization, &licenseCode, &licenseURL,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_NOT_FOUND", "该分集尚未通过审核或已下线", 404)
	}
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	itemTitle := strings.TrimSpace(episodeTitle)
	if itemTitle == "" {
		itemTitle = "P" + strconv.Itoa(page)
	}
	collectionTitle := bilibili.StripPageSuffix(title)
	detail, err := s.PrepareLearningPlayback(ctx, actor, LearningPlaybackInput{
		LearningResourceID: resourceID,
		CollectionID:       selection.CollectionID,
		CollectionTitle:    collectionTitle,
		ItemKey:            bilibili.PageItemKey(page),
		ItemTitle:          itemTitle,
		LineKey:            learningDefaultLineKey,
		LineTitle:          "默认线路",
		Provider:           "bilibili",
		Title:              collectionTitle,
		Description:        description,
		CoverURL:           imageURL,
		SourcePageURL:      pageURL,
		Organization:       organization,
		LicenseCode:        licenseCode,
		LicenseURL:         licenseURL,
		BVID:               selection.CollectionID,
		Page:               page,
	})
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	origin, err := s.q.GetPlaybackOriginByResource(ctx, detail.ID)
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	return mediacatalog.Resolution{
		PlaybackResourceID: detail.ID,
		DurationMS:         detail.DurationMS,
		Selection: mediacatalog.Metadata{
			Provider:        origin.Provider,
			CollectionID:    origin.CollectionID,
			CollectionTitle: origin.CollectionTitle,
			ItemKey:         origin.ItemKey,
			ItemTitle:       origin.ItemTitle,
			LineKey:         origin.LineKey,
			LineTitle:       origin.LineTitle,
		},
	}, nil
}

func (s *Service) resolveLegacyLearningSelection(ctx context.Context, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	if selection.ItemKey != learningDefaultItemKey || selection.LineKey != learningDefaultLineKey {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_UNSUPPORTED", "该学习资源不支持此分集或线路", 422)
	}
	resourceID := learningPlaybackResourceID(selection.CollectionID)
	origin, err := s.q.GetPlaybackOriginByResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_NOT_FOUND", "该学习视频尚未准备好，请重新进入课程", 404)
	}
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	resource, err := s.q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_NOT_FOUND", "该学习视频尚未准备好，请重新进入课程", 404)
	}
	if err != nil {
		return mediacatalog.Resolution{}, err
	}
	if resource.Status != "ready" && resource.Status != "degraded" {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_UNAVAILABLE", "该学习视频当前不可播放", 422)
	}
	return mediacatalog.Resolution{
		PlaybackResourceID: resource.ID,
		DurationMS:         resource.DurationMs,
		Selection: mediacatalog.Metadata{
			Provider:        origin.Provider,
			CollectionID:    origin.CollectionID,
			CollectionTitle: origin.CollectionTitle,
			ItemKey:         origin.ItemKey,
			ItemTitle:       origin.ItemTitle,
			LineKey:         origin.LineKey,
			LineTitle:       origin.LineTitle,
		},
	}, nil
}
