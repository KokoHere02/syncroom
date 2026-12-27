package bilibili

import (
	"container/list"
	"sync"
)

type cacheEntry struct {
	key       string
	media     ResolvedMedia
	expiresAt int64
}

type mediaCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List
	max     int
}

func newMediaCache(max int) *mediaCache {
	if max <= 0 {
		max = 256
	}
	return &mediaCache{
		entries: make(map[string]*list.Element),
		order:   list.New(),
		max:     max,
	}
}

func (c *mediaCache) get(key string, nowMS int64) (ResolvedMedia, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return ResolvedMedia{}, false
	}
	entry := element.Value.(*cacheEntry)
	if entry.expiresAt <= nowMS {
		c.order.Remove(element)
		delete(c.entries, key)
		return ResolvedMedia{}, false
	}
	c.order.MoveToFront(element)
	return entry.media, true
}

func (c *mediaCache) put(key string, media ResolvedMedia, expiresAt int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.entries[key]; ok {
		entry := element.Value.(*cacheEntry)
		entry.media = media
		entry.expiresAt = expiresAt
		c.order.MoveToFront(element)
		return
	}
	element := c.order.PushFront(&cacheEntry{key: key, media: media, expiresAt: expiresAt})
	c.entries[key] = element
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		entry := oldest.Value.(*cacheEntry)
		delete(c.entries, entry.key)
		c.order.Remove(oldest)
	}
}
