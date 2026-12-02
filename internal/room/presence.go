package room

import (
	"sync"
	"time"
)

// A buffered wakeup coalesces changes. Each subscriber reads a fresh, personal snapshot.
type presence struct {
	mu    sync.Mutex
	rooms map[string]map[string]*connections
}
type connections struct {
	clients map[chan struct{}]bool
	timer   *time.Timer
}

func newPresence() *presence { return &presence{rooms: make(map[string]map[string]*connections)} }
func (p *presence) wake(id string) {
	for _, m := range p.rooms[id] {
		for ch := range m.clients {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}
func (p *presence) notify(id string) { p.mu.Lock(); defer p.mu.Unlock(); p.wake(id) }
func (p *presence) status(id, user string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.rooms[id][user]
	if m == nil {
		return "offline"
	}
	if len(m.clients) > 0 {
		return "online"
	}
	return "reconnecting"
}
func (s *Service) Subscribe(id, user string) (<-chan struct{}, func()) {
	p := s.live
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rooms[id] == nil {
		p.rooms[id] = make(map[string]*connections)
	}
	m := p.rooms[id][user]
	if m == nil {
		m = &connections{clients: make(map[chan struct{}]bool)}
		p.rooms[id][user] = m
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	ch := make(chan struct{}, 1)
	m.clients[ch] = true
	p.wake(id)
	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(m.clients, ch)
		if len(m.clients) > 0 {
			return
		}
		p.wake(id)
		var timer *time.Timer
		timer = time.AfterFunc(30*time.Second, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if m.timer != timer {
				return
			}
			delete(p.rooms[id], user)
			p.wake(id)
			if len(p.rooms[id]) == 0 {
				delete(p.rooms, id)
			}
		})
		m.timer = timer
	}
}
