package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"syncroom/internal/mediacatalog"
	"syncroom/internal/room/roomdb"
)

var errMediaChanged = &Fault{"MEDIA_CHANGED", "房间已换片，请按当前片源重新操作", 409}
var errDuration = &Fault{"MEDIA_PREPARING", "片源时长正在核对，请稍后重试", 409}

// Playback is the room's media clock at AnchorMS, shared by authorized viewers.
type Playback struct {
	PlaybackResourceID string  `json:"playback_resource_id"`
	Epoch              int64   `json:"media_epoch"`
	Version            int64   `json:"playback_version"`
	PositionMS         int64   `json:"position_ms"`
	DurationMS         int64   `json:"duration_ms"`
	AnchorMS           int64   `json:"anchor_server_ms"`
	Rate               float64 `json:"rate"`
	Playing            bool    `json:"playing"`
}

func timeline(r roomdb.Room, duration int64) Playback {
	at := r.AnchorServerMs
	if at == 0 {
		at = r.CreatedAtMs
	}
	return Playback{r.PlaybackResourceID, r.MediaEpoch, r.PlaybackVersion, r.PositionMs, duration, at, r.PlaybackRate, r.Playing}
}
func (p Playback) position(now int64) int64 {
	pos := p.PositionMS
	if p.Playing {
		pos += int64(float64(max(0, now-p.AnchorMS)) * p.Rate)
	}
	return min(p.DurationMS, pos)
}
func (p *Playback) finish(now int64) {
	if p.Playing && p.position(now) >= p.DurationMS {
		p.Playing = false
		p.PositionMS = p.DurationMS
	}
}
func (p *Playback) save(ctx context.Context, q *roomdb.Queries, id string, now int64) error {
	p.AnchorMS = now
	p.Version++
	return q.SetPlayback(ctx, roomdb.SetPlaybackParams{ID: id, PlaybackResourceID: p.PlaybackResourceID, MediaEpoch: p.Epoch, PositionMs: p.PositionMS, PlaybackRate: p.Rate, Playing: p.Playing, AnchorServerMs: now})
}
func playbackCapability(kind string) string {
	switch kind {
	case "playback.play", "playback.pause":
		return "play_pause"
	case "playback.seek":
		return "seek"
	case "playback.rate":
		return "rate"
	}
	return ""
}
func (s *Service) changePlayback(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, now int64) (string, any, error) {
	if c.MediaEpoch != r.MediaEpoch || c.PlaybackResourceID != r.PlaybackResourceID {
		return "", nil, errMediaChanged
	}
	video, err := lockedVideo(ctx, q, actor, r.ID, r.PlaybackResourceID)
	if err != nil {
		return "", nil, err
	}
	if actor != r.OwnerID {
		rights, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: r.ID, UserID: actor})
		if err != nil {
			return "", nil, err
		}
		if !canControl(playbackCapability(c.Type), false, true, true, grantMap(rights), now) {
			return "", nil, ErrDenied
		}
	}
	if c.Type == "playback.play" && video.PeerRoom != "" && !s.hasProvider(r.ID, r.MediaEpoch, r.OwnerID) {
		return "", nil, &Fault{"PEER_OFFLINE", "等待房主恢复供片", 409}
	}
	duration := video.DurationMs
	if duration <= 0 {
		return "", nil, errDuration
	}
	p := timeline(r, duration)
	p.finish(now)
	p.PositionMS = p.position(now)
	switch c.Type {
	case "playback.play":
		if p.Playing {
			return "", nil, nil
		}
		if p.PositionMS == duration {
			p.PositionMS = 0
		}
		p.Playing = true
	case "playback.pause":
		if !p.Playing {
			return "", nil, nil
		}
		p.Playing = false
	case "playback.seek":
		if c.PositionMS == nil || *c.PositionMS < 0 || *c.PositionMS > duration {
			return "", nil, ErrInput
		}
		p.PositionMS = *c.PositionMS
		if p.PositionMS == duration {
			p.Playing = false
		}
	case "playback.rate":
		switch c.Rate {
		case .5, .75, 1, 1.25, 1.5, 2:
		default:
			return "", nil, ErrInput
		}
		if p.Rate == c.Rate {
			return "", nil, nil
		}
		p.Rate = c.Rate
	}
	err = p.save(ctx, q, r.ID, now)
	return "playback.changed", p, err
}
func changeMedia(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, now int64) (string, any, error) {
	if c.MediaEpoch != r.MediaEpoch {
		return "", nil, errMediaChanged
	}
	if !uuidPattern.MatchString(c.PlaybackResourceID) {
		return "", nil, ErrInput
	}
	if c.PlaybackResourceID == r.PlaybackResourceID {
		return "", nil, nil
	}
	if c.Peer != nil {
		return switchTimeline(ctx, q, r, c.PlaybackResourceID, c.Peer.Duration, now)
	}
	v, err := lockedVideo(ctx, q, actor, r.ID, c.PlaybackResourceID)
	if err != nil {
		return "", nil, err
	}
	if v.Kind == "upload" {
		if _, err = q.LockSwitchAsset(ctx, c.PlaybackResourceID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", nil, ErrWatch
			}
			return "", nil, err
		}
	}
	if c.AssetRevision != 0 && v.Revision != c.AssetRevision {
		return "", nil, errMediaChanged
	}
	if v.DurationMs <= 0 {
		return "", nil, errDuration
	}
	if v.Kind == "upload" && v.PublicationStatus != "published" && v.GrantedRoom != r.ID {
		missing, err := q.MissingViewers(ctx, roomdb.MissingViewersParams{RoomID: r.ID, OwnerID: v.OwnerID, AssetID: v.AssetID})
		if err != nil {
			return "", nil, err
		}
		if missing > 0 {
			if !c.ShareRoom || actor != v.OwnerID {
				code := "MEDIA_VIEWERS_MISSING"
				if actor == v.OwnerID {
					code = "MEDIA_SHARE_REQUIRED"
				}
				return "", nil, &Fault{code, fmt.Sprintf("有 %d 位成员无法观看此片", missing), 409}
			}
			if err = q.ShareNextAsset(ctx, roomdb.ShareNextAssetParams{AssetID: v.AssetID, RoomID: r.ID, GrantedByUserID: actor, GrantedAtMs: now}); err != nil {
				return "", nil, err
			}
			if err = q.MarkAssetGrant(ctx, v.AssetID); err != nil {
				return "", nil, err
			}
			if err = q.AuditShare(ctx, roomdb.AuditShareParams{AssetID: v.AssetID, PlaybackResourceID: c.PlaybackResourceID, ActorID: actor, TargetRoomID: sql.NullString{String: r.ID, Valid: true}, CreatedAtMs: now}); err != nil {
				return "", nil, err
			}
		}
	}
	return switchTimeline(ctx, q, r, c.PlaybackResourceID, v.DurationMs, now)
}
func switchTimeline(ctx context.Context, q *roomdb.Queries, r roomdb.Room, resource string, duration, now int64) (string, any, error) {
	p := Playback{PlaybackResourceID: resource, Epoch: r.MediaEpoch + 1, Version: r.PlaybackVersion, DurationMS: duration, Rate: 1}
	err := p.save(ctx, q, r.ID, now)
	return "room.media.changed", p, err
}

func switchCatalogLine(r roomdb.Room, currentDuration int64, resourceID string, nextDuration, now int64) Playback {
	position := r.PositionMs
	playing := r.Playing
	rate := r.PlaybackRate
	if rate <= 0 {
		rate = 1
	}
	if playing {
		position += int64(float64(max(0, now-r.AnchorServerMs)) * rate)
	}
	if currentDuration > 0 && position > currentDuration {
		position = currentDuration
		playing = false
	}
	if nextDuration <= 0 {
		nextDuration = 0
		position = 0
		playing = false
	} else if position > nextDuration {
		position = nextDuration
		playing = false
	}
	return Playback{
		PlaybackResourceID: resourceID,
		Epoch:              r.MediaEpoch + 1,
		Version:            r.PlaybackVersion,
		PositionMS:         position,
		DurationMS:         nextDuration,
		AnchorMS:           now,
		Rate:               rate,
		Playing:            playing && position < nextDuration,
	}
}

func changeMediaSelection(
	ctx context.Context,
	q *roomdb.Queries,
	r roomdb.Room,
	actor string,
	c Command,
	resolved *mediacatalog.Resolution,
	now int64,
) (string, any, error) {
	if actor != r.OwnerID {
		return "", nil, ErrDenied
	}
	if c.MediaEpoch != r.MediaEpoch {
		return "", nil, errMediaChanged
	}
	if c.CatalogSelection == nil || resolved == nil {
		return "", nil, ErrInput
	}
	selection := c.CatalogSelection.Normalized()
	if err := selection.Validate(); err != nil {
		return "", nil, ErrInput
	}
	if resolved.Selection.Selection() != selection {
		return "", nil, &Fault{"MEDIA_CATALOG_STALE", "片源目录已变化，请重新选择后再切换", 409}
	}
	if resolved.PlaybackResourceID == r.PlaybackResourceID {
		return "", nil, nil
	}
	target, err := lockedVideo(ctx, q, actor, r.ID, resolved.PlaybackResourceID)
	if err != nil {
		return "", nil, err
	}
	if target.DurationMs <= 0 {
		return "", nil, errDuration
	}
	current, err := q.GetPlaybackOrigin(ctx, r.PlaybackResourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, errCatalogUnavailable
	}
	if err != nil {
		return "", nil, err
	}
	if current.Provider != resolved.Selection.Provider || current.CollectionID != resolved.Selection.CollectionID {
		return "", nil, errCatalogMismatch
	}
	sameItem := current.Provider == resolved.Selection.Provider &&
		current.CollectionID == resolved.Selection.CollectionID &&
		current.ItemKey == resolved.Selection.ItemKey
	if !sameItem {
		return switchTimeline(ctx, q, r, resolved.PlaybackResourceID, target.DurationMs, now)
	}
	currentDuration, err := q.MediaDuration(ctx, r.PlaybackResourceID)
	if err != nil {
		return "", nil, err
	}
	p := switchCatalogLine(r, currentDuration, resolved.PlaybackResourceID, target.DurationMs, now)
	err = p.save(ctx, q, r.ID, now)
	return "room.media.changed", p, err
}
