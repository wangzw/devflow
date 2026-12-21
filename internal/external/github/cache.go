package github

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"sync"
	"time"
)

type cacheEntry struct {
	ETag     string
	Link     string
	Body     []byte
	LastUsed time.Time
}

type cacheNode struct {
	key   string
	entry cacheEntry
	seq   uint64
}

type etagCache struct {
	mu       sync.Mutex
	capacity int
	maxBytes int64
	total    int64
	now      func() time.Time
	order    *list.List
	items    map[string]*list.Element
	seq      uint64
}

// newETagCache returns a cache holding at most capacity entries and maxBytes
// total body bytes. A non-positive capacity or maxBytes caches nothing. Safe
// for concurrent use.
func newETagCache(capacity int, maxBytes int64, now func() time.Time) *etagCache {
	if now == nil {
		now = time.Now
	}
	return &etagCache{
		capacity: capacity,
		maxBytes: maxBytes,
		now:      now,
		order:    list.New(),
		items:    make(map[string]*list.Element),
	}
}

// get returns a copy of the entry for key and refreshes its last-used time.
func (c *etagCache) get(key string) (cacheEntry, bool) {
	if c == nil {
		return cacheEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return cacheEntry{}, false
	}
	node, ok := elem.Value.(*cacheNode)
	if !ok {
		return cacheEntry{}, false
	}
	c.seq++
	node.entry.LastUsed = c.now()
	node.seq = c.seq
	out := node.entry
	out.Body = slices.Clone(node.entry.Body)
	return out, true
}

// put inserts or replaces the entry for key and evicts the least recently used
// entries until the entry count and total body size fit. An entry without an
// ETag removes any existing entry; an entry larger than maxBytes is not cached.
func (c *etagCache) put(key string, e cacheEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteLocked(key)
	if e.ETag == "" || c.capacity <= 0 || c.maxBytes <= 0 {
		return
	}
	size := int64(len(e.Body))
	if size > c.maxBytes {
		return
	}
	for c.order.Len() >= c.capacity || c.total+size > c.maxBytes {
		if !c.evictLocked() {
			break
		}
	}
	if c.order.Len() >= c.capacity || c.total+size > c.maxBytes {
		return
	}
	c.seq++
	e.LastUsed = c.now()
	e.Body = slices.Clone(e.Body)
	node := &cacheNode{key: key, entry: e, seq: c.seq}
	elem := c.order.PushBack(node)
	c.items[key] = elem
	c.total += size
}

func (c *etagCache) evictLocked() bool {
	var victim *list.Element
	var victimNode *cacheNode
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		node, ok := elem.Value.(*cacheNode)
		if !ok {
			continue
		}
		if victim == nil ||
			node.entry.LastUsed.Before(victimNode.entry.LastUsed) ||
			(node.entry.LastUsed.Equal(victimNode.entry.LastUsed) && node.seq < victimNode.seq) {
			victim = elem
			victimNode = node
		}
	}
	if victim == nil {
		return false
	}
	c.removeElementLocked(victim, victimNode)
	return true
}

func (c *etagCache) delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteLocked(key)
}

func (c *etagCache) deleteLocked(key string) {
	elem, ok := c.items[key]
	if !ok {
		return
	}
	node, ok := elem.Value.(*cacheNode)
	if !ok {
		c.order.Remove(elem)
		delete(c.items, key)
		return
	}
	c.removeElementLocked(elem, node)
}

func (c *etagCache) removeElementLocked(elem *list.Element, node *cacheNode) {
	c.order.Remove(elem)
	delete(c.items, node.key)
	c.total -= int64(len(node.entry.Body))
}

// cacheKey builds the cache key for a request. The token is represented only
// by its SHA-256 digest.
func cacheKey(token, method, path string, query url.Values) string {
	sum := sha256.Sum256([]byte(token))
	return method + "\x00" + path + "\x00" + canonicalQuery(query) + "\x00" + hex.EncodeToString(sum[:])
}

func canonicalQuery(query url.Values) string {
	if len(query) == 0 {
		return ""
	}
	normalized := make(url.Values, len(query))
	for key, values := range query {
		copied := slices.Clone(values)
		slices.Sort(copied)
		normalized[key] = copied
	}
	return normalized.Encode()
}
