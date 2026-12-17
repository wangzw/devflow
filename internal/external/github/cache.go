package github

import (
	"container/list"
	"sync"
)

const defaultCacheLimit int64 = 64 << 20

type cacheEntry struct {
	key  string
	etag string
	body []byte
	next string
	size int64
}

type cacheLookup struct {
	etag string
	body []byte
	next string
}

type cache struct {
	mu      sync.Mutex
	limit   int64
	total   int64
	order   *list.List
	entries map[string]*list.Element
}

func newCache(limit int64) *cache {
	return &cache{
		limit:   limit,
		order:   list.New(),
		entries: make(map[string]*list.Element),
	}
}

func (c *cache) lookup(key string) (cacheLookup, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.entries[key]
	if !ok {
		return cacheLookup{}, false
	}
	c.order.MoveToFront(elem)
	entry, ok := elem.Value.(*cacheEntry)
	if !ok {
		return cacheLookup{}, false
	}
	return cacheLookup{etag: entry.etag, body: entry.body, next: entry.next}, true
}

func (c *cache) store(key, etag string, body []byte, next string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.removeLocked(key)
	if etag == "" {
		return
	}
	size := int64(len(body))
	if size > c.limit {
		return
	}
	for c.total+size > c.limit {
		back := c.order.Back()
		if back == nil {
			return
		}
		c.removeElementLocked(back)
	}
	entry := &cacheEntry{key: key, etag: etag, body: body, next: next, size: size}
	c.entries[key] = c.order.PushFront(entry)
	c.total += size
}

func (c *cache) remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(key)
}

func (c *cache) removeLocked(key string) {
	elem, ok := c.entries[key]
	if !ok {
		return
	}
	c.removeElementLocked(elem)
}

func (c *cache) removeElementLocked(elem *list.Element) {
	entry, ok := elem.Value.(*cacheEntry)
	if !ok {
		c.order.Remove(elem)
		return
	}
	delete(c.entries, entry.key)
	c.order.Remove(elem)
	c.total -= entry.size
}
