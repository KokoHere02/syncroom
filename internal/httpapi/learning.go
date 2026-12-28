package httpapi

import (
	"context"
	"strings"

	"syncroom/internal/bilibili"
	"syncroom/internal/playback"
	"syncroom/internal/room"
)

func learningRoomName(title string) string {
	title = strings.TrimSpace(title)
	runes := []rune(title)
	if len(runes) > 100 {
		title = strings.TrimSpace(string(runes[:100]))
	}
	if title == "" {
		title = "学习课程"
	}
	return title
}

func (a accountEndpoints) openLearningRoom(ctx context.Context, actor, resourceID string) (any, error) {
	if a.ops == nil || a.playback == nil || a.rooms == nil {
		return nil, &room.Fault{
			Code: "LEARNING_ROOM_UNAVAILABLE", Message: "观看房间服务尚未就绪，请稍后重试", Status: 503,
		}
	}
	source, err := a.ops.LearningRoomSource(ctx, resourceID)
	if err != nil {
		return nil, err
	}
	rules, err := a.ops.Rules(ctx)
	if err != nil {
		return nil, err
	}
	capacity := int32(10)
	if rules.Capacity > 0 && int(capacity) > rules.Capacity {
		capacity = int32(rules.Capacity)
	}
	playbackTitle := source.Title
	if source.Provider == "bilibili" {
		playbackTitle = bilibili.StripPageSuffix(source.Title)
	}
	resource, err := a.playback.PrepareLearningPlayback(ctx, actor, playback.LearningPlaybackInput{
		LearningResourceID: source.ResourceID,
		Provider:           source.Provider,
		Title:              playbackTitle,
		ItemTitle:          source.EpisodeTitle,
		Description:        source.Description,
		CoverURL:           source.ImageURL,
		SourcePageURL:      source.SourcePageURL,
		Organization:       source.Organization,
		LicenseCode:        source.LicenseCode,
		LicenseURL:         source.LicenseURL,
		MediaURL:           source.MP4URL,
		BVID:               source.BVID,
		Page:               source.Page,
	})
	if err != nil {
		return nil, err
	}
	roomID, err := a.rooms.EnsureLearningRoom(
		ctx, actor, resource.ID, learningRoomName(playbackTitle), capacity,
	)
	if err != nil {
		return nil, err
	}
	return map[string]string{"room_id": roomID}, nil
}
