package room

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"syncroom/internal/room/roomdb"
)

// Preview is transient and scoped to a single gesture and playback epoch.
type Preview struct {
	Type               string   `json:"type"`
	Actor              string   `json:"actor_id"`
	Gesture            string   `json:"gesture_id"`
	Frame              int64    `json:"frame"`
	PlaybackResourceID string   `json:"playback_resource_id"`
	Epoch              int64    `json:"media_epoch"`
	Drawing            *Drawing `json:"drawing"`
	membership         int64
	created            time.Time
	grant              int64
}

type previewHub struct {
	mu    sync.Mutex
	rooms map[string]map[chan Preview]struct{}
}

func (s *Service) SubscribePreviews(room string) (<-chan Preview, func()) {
	h := &s.previews
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms == nil {
		h.rooms = make(map[string]map[chan Preview]struct{})
	}
	if h.rooms[room] == nil {
		h.rooms[room] = make(map[chan Preview]struct{})
	}
	ch := make(chan Preview, 1)
	h.rooms[room][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.rooms[room], ch)
		if len(h.rooms[room]) == 0 {
			delete(h.rooms, room)
		}
	}
}

// previewAccess checks both ends against one consistent authorization snapshot.
func (s *Service) previewAccess(ctx context.Context, id, viewer string, member int64, p Preview) (int64, bool) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return 0, false
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	r, err := q.GetRoom(ctx, id)
	if err != nil || r.Status != "active" || r.PlaybackResourceID != p.PlaybackResourceID || r.MediaEpoch != p.Epoch {
		return 0, false
	}
	check := func(user string, v int64) bool {
		m, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: id, UserID: user})
		if err != nil || m.Status != "active" || m.MembershipVersion != v {
			return false
		}
		media, err := q.Watchable(ctx, roomdb.WatchableParams{RoomID: id, Viewer: user, ResourceID: p.PlaybackResourceID})
		return err == nil && (p.Type == "annotation.cancel" || p.Drawing.valid(media.DurationMs, true))
	}
	if !check(p.Actor, p.membership) || (viewer != p.Actor && !check(viewer, member)) {
		return 0, false
	}
	if viewer == p.Actor && member != p.membership {
		return 0, false
	}
	if r.OwnerID == p.Actor {
		return -1, true
	}
	rights, err := q.UserCapabilities(ctx, roomdb.UserCapabilitiesParams{RoomID: id, UserID: p.Actor})
	grants := grantMap(rights)
	return grants["annotate"].Seq, err == nil && canControl("annotate", false, true, true, grants, time.Now().UnixMilli())
}
func (s *Service) PublishPreview(ctx context.Context, id, actor string, member int64, p Preview) {
	if !uuidPattern.MatchString(p.Gesture) || p.Frame <= 0 {
		return
	}
	if p.Type == "annotation.cancel" {
		p.Drawing = nil
	} else if p.Drawing == nil || (p.Type == "annotation.pointer") != (p.Drawing.Kind == "pointer") {
		return
	}
	p.Actor = actor
	p.membership = member
	p.created = time.Now()
	grant, ok := s.previewAccess(ctx, id, actor, member, p)
	if !ok {
		return
	}
	p.grant = grant
	h := &s.previews
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.rooms[id] {
		select {
		case ch <- p:
		default:
			select {
			case <-ch:
			default:
			}
			ch <- p
		}
	}
}
func (s *Service) CanDeliverPreview(ctx context.Context, id, user string, member int64, p Preview) bool {
	if user == p.Actor || time.Since(p.created) > 500*time.Millisecond {
		return false
	}
	grant, ok := s.previewAccess(ctx, id, user, member, p)
	return ok && grant == p.grant
}
