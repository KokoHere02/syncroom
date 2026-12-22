package playback

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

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

func (s *Service) recordLearningOrigin(ctx context.Context, resourceID, learningResourceID, title string) error {
	now := s.nowMS()
	return s.q.UpsertPlaybackOrigin(ctx, playbackdb.UpsertPlaybackOriginParams{
		ResourceID:      resourceID,
		Provider:        mediacatalog.ProviderLearning,
		CollectionID:    learningResourceID,
		ItemKey:         learningDefaultItemKey,
		LineKey:         learningDefaultLineKey,
		CollectionTitle: truncateRunes(title, 200),
		ItemTitle:       truncateRunes(title, 200),
		LineTitle:       "默认线路",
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
		return s.resolveLearningCatalogSelection(ctx, selection)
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

func (s *Service) resolveLearningCatalogSelection(ctx context.Context, selection mediacatalog.Selection) (mediacatalog.Resolution, error) {
	if !validUUID(selection.CollectionID) {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_INPUT", "所选学习资源标识无效", 400)
	}
	if selection.ItemKey != learningDefaultItemKey || selection.LineKey != learningDefaultLineKey {
		return mediacatalog.Resolution{}, sourceFault("PLAYBACK_CATALOG_UNSUPPORTED", "该学习资源暂不支持多集切换", 422)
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
