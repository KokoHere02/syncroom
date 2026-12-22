package httpapi

import (
	"context"
	"strings"
	"unicode/utf8"

	"syncroom/internal/playback"
	"syncroom/internal/room"
)

func learningRoomName(title string) string {
	const suffix = " · 共学"
	title = strings.TrimSpace(title)
	runes := []rune(title)
	maxTitleRunes := 100 - utf8.RuneCountInString(suffix)
	if len(runes) > maxTitleRunes {
		title = strings.TrimSpace(string(runes[:maxTitleRunes]))
	}
	if title == "" {
		title = "学习课程"
	}
	return title + suffix
}

func (a accountEndpoints) openLearningRoom(ctx context.Context, actor, resourceID string) (any, error) {
	if a.ops == nil || a.playback == nil || a.rooms == nil {
		return nil, &room.Fault{
			Code: "LEARNING_ROOM_UNAVAILABLE", Message: "学习房间服务尚未就绪，请稍后重试", Status: 503,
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
	resource, err := a.playback.PrepareLearningPlayback(ctx, actor, playback.LearningPlaybackInput{
		LearningResourceID: source.ResourceID,
		Provider:           source.Provider,
		Title:              source.Title,
		Description:        source.Description,
		CoverURL:           source.ImageURL,
		SourcePageURL:      source.SourcePageURL,
		Organization:       source.Organization,
		LicenseCode:        source.LicenseCode,
		LicenseURL:         source.LicenseURL,
		MediaURL:           source.MP4URL,
	})
	if err != nil {
		return nil, err
	}
	roomID, err := a.rooms.EnsureLearningRoom(
		ctx, actor, resource.ID, learningRoomName(source.Title), capacity,
	)
	if err != nil {
		return nil, err
	}
	return map[string]string{"room_id": roomID}, nil
}
