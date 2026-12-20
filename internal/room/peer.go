package room

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"syncroom/internal/room/roomdb"
)

// PeerSource describes a local file. Its bytes never enter the room service.
type PeerSource struct {
	Title    string `json:"title"`
	Size     int64  `json:"size_bytes"`
	Duration int64  `json:"duration_ms"`
	Hash     string `json:"sha256"`
}

func (p PeerSource) valid() bool {
	digest, err := hex.DecodeString(p.Hash)
	return err == nil && len(digest) == 32 && p.Hash == strings.ToLower(p.Hash) && strings.TrimSpace(p.Title) != "" && utf8.RuneCountInString(p.Title) <= 200 && p.Size > 0 && p.Size <= 1<<50 && p.Duration > 0 && p.Duration <= 1<<45
}

func (p PeerSource) create(ctx context.Context, q *roomdb.Queries, room, owner, version string, now int64) error {
	if err := q.CreatePeerResource(ctx, roomdb.CreatePeerResourceParams{ID: version, Title: p.Title, DurationMs: p.Duration, CreatedByUserID: sql.NullString{String: owner, Valid: owner != ""}, CreatedAtMs: now, UpdatedAtMs: now}); err != nil {
		return err
	}
	asset := newID()
	err := q.CreatePeerAsset(ctx, roomdb.CreatePeerAssetParams{ID: asset, OwnerID: owner, PeerRoomID: sql.NullString{String: room, Valid: true}, Title: p.Title, CreatedAtMs: now})
	if err != nil {
		return err
	}
	return q.CreatePeerVersion(ctx, roomdb.CreatePeerVersionParams{ID: version, PlaybackResourceID: version, AssetID: asset, ObjectKey: "peer/" + version, FileSha256: p.Hash, SizeBytes: p.Size, DurationMs: p.Duration, UpdatedAtMs: now})
}

// PeerSignal is transient and addressed to a socket, including when a user has multiple tabs.
type PeerSignal struct {
	User       string `json:"user_id,omitempty"`
	Membership int64  `json:"membership_version,omitempty"`
	Type       string `json:"type"`
	To         string `json:"to,omitempty"`
	From       string `json:"from,omitempty"`
	Epoch      int64  `json:"media_epoch"`
	SDP        string `json:"sdp,omitempty"`
	Attempt    string `json:"attempt,omitempty"`
}

type peerHub struct {
	mu    sync.Mutex
	rooms map[string]map[string]*PeerSocket
}
type PeerSocket struct {
	svc                             *Service
	id, room, user, owner, resource string
	epoch                           int64
	membership                      int64
	serving                         bool
	incoming                        chan PeerSignal
}

func (s *Service) PeerSocket(room, user string) *PeerSocket {
	return &PeerSocket{svc: s, id: newID(), room: room, user: user, incoming: make(chan PeerSignal, 64)}
}
func (p *PeerSocket) Signals() <-chan PeerSignal { return p.incoming }
func (p *PeerSocket) Update(s Snapshot) {
	h := &p.svc.peers
	h.mu.Lock()
	defer h.mu.Unlock()
	group := h.rooms[p.room]
	if s.Peer == nil || s.Status != "active" || !s.Self.Watch {
		p.remove(group)
		return
	}
	if h.rooms == nil {
		h.rooms = make(map[string]map[string]*PeerSocket)
	}
	if group == nil {
		group = make(map[string]*PeerSocket)
		h.rooms[p.room] = group
	}
	if p.epoch != s.MediaEpoch || p.owner != s.OwnerID {
		p.remove(group)
	}
	p.epoch, p.owner, p.resource = s.MediaEpoch, s.OwnerID, s.PlaybackResourceID
	p.membership = s.Self.Version
	group[p.id] = p
}
func (p *PeerSocket) deliver(msg PeerSignal) {
	select {
	case p.incoming <- msg:
	default:
	} // The viewer retries negotiation if a signal expires.
}
func (p *PeerSocket) remove(group map[string]*PeerSocket) {
	if group[p.id] != p {
		return
	}
	delete(group, p.id)
	for _, other := range group {
		if p.serving || other.serving {
			other.deliver(PeerSignal{Type: "peer.gone", Epoch: p.epoch, From: p.id})
		}
	}
	p.serving = false
}
func (p *PeerSocket) Close() {
	h := &p.svc.peers
	h.mu.Lock()
	group := h.rooms[p.room]
	serving := p.serving
	p.remove(group)
	if len(group) == 0 {
		delete(h.rooms, p.room)
	}
	h.mu.Unlock()
	if serving {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := p.svc.Apply(ctx, p.room, p.user, Command{Type: "playback.pause", ID: newID(), providerLost: true, PlaybackResourceID: p.resource, MediaEpoch: p.epoch})
		if err != nil && !errors.Is(err, ErrClosed) && !errors.Is(err, errMediaChanged) && !errors.Is(err, ErrDenied) {
			slog.Warn("could not pause disconnected peer source", "room", p.room, "error", err)
		}
	}
}
func (p *PeerSocket) Route(m PeerSignal) {
	h := &p.svc.peers
	h.mu.Lock()
	defer h.mu.Unlock()
	group := h.rooms[p.room]
	if group[p.id] != p || m.Epoch != p.epoch {
		return
	}
	var host *PeerSocket
	for _, client := range group {
		if client.serving && client.epoch == p.epoch && client.user == p.owner {
			host = client
			break
		}
	}
	if m.Type == "peer.ready" {
		if p.user == p.owner && host != nil && host != p {
			p.deliver(PeerSignal{Type: "peer.occupied", Epoch: p.epoch})
			return
		}
		if p.user == p.owner {
			p.serving = true
			p.deliver(PeerSignal{Type: "peer.ready", Epoch: p.epoch})
		}
		return
	}
	if !uuidPattern.MatchString(m.Attempt) {
		return
	}
	dst := group[m.To]
	switch m.Type {
	case "peer.join":
		dst = host
		if p == host || m.SDP != "" {
			return
		}
	case "peer.offer":
		if p != host || m.SDP == "" {
			return
		}
	case "peer.answer":
		if host == nil || dst != host || m.SDP == "" {
			return
		}
	case "peer.leave":
		if dst != host && p != host {
			return
		}
	default:
		return
	}
	if dst == nil || dst == p || dst.epoch != p.epoch || dst.owner != p.owner {
		return
	}
	m.From, m.To = p.id, ""
	m.User, m.Membership = p.user, p.membership
	dst.deliver(m)
}

func (s *Service) hasProvider(room string, epoch int64, owner string) bool {
	s.peers.mu.Lock()
	defer s.peers.mu.Unlock()
	for _, p := range s.peers.rooms[room] {
		if p.serving && p.epoch == epoch && p.user == owner {
			return true
		}
	}
	return false
}

// RecoverPeerPlayback freezes clocks left running when the single-instance server stopped.
func (s *Service) RecoverPeerPlayback(ctx context.Context) error {
	rows, err := s.q.PlayingPeerRooms(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if _, err = s.Apply(ctx, r.ID, r.OwnerID, Command{ID: newID(), Type: "playback.pause", PlaybackResourceID: r.PlaybackResourceID, MediaEpoch: r.MediaEpoch}); err != nil {
			return err
		}
	}
	return nil
}
