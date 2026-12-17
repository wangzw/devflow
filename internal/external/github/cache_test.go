package github

import (
	"bytes"
	"testing"
)

func clientTestCacheInvariant(t *testing.T, c *cache) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total > c.limit {
		t.Errorf("cache total = %d, want at most %d", c.total, c.limit)
	}
	var sum int64
	for _, elem := range c.entries {
		entry := elem.Value.(*cacheEntry)
		sum += entry.size
	}
	if sum != c.total {
		t.Errorf("sum of entry sizes = %d, want total %d", sum, c.total)
	}
}

// TestCacheEvictionLRU checks the size limit, least-recently-used eviction, oversized entry handling and removal of entries without ETag.
func TestCacheEvictionLRU(t *testing.T) {
	t.Parallel()

	c := newCache(8)
	c.store("a", "etag-a", []byte("aaaa"), "next-a")
	c.store("b", "etag-b", []byte("bbbb"), "next-b")
	clientTestCacheInvariant(t, c)

	if got, ok := c.lookup("a"); !ok || got.etag != "etag-a" || string(got.body) != "aaaa" || got.next != "next-a" {
		t.Fatalf("lookup a = (%+v, %v), want cached a", got, ok)
	}
	c.store("c", "etag-c", []byte("cccc"), "next-c")
	clientTestCacheInvariant(t, c)
	if _, ok := c.lookup("b"); ok {
		t.Error("lookup b hit after eviction, want miss")
	}
	if got, ok := c.lookup("a"); !ok || !bytes.Equal(got.body, []byte("aaaa")) {
		t.Errorf("lookup a after eviction = (%+v, %v), want hit", got, ok)
	}
	if got, ok := c.lookup("c"); !ok || !bytes.Equal(got.body, []byte("cccc")) {
		t.Errorf("lookup c after eviction = (%+v, %v), want hit", got, ok)
	}

	c.store("a", "etag-a2", []byte("aaaaaaaaa"), "next-a2")
	clientTestCacheInvariant(t, c)
	if _, ok := c.lookup("a"); ok {
		t.Error("oversized replacement remained cached")
	}
	if got, ok := c.lookup("c"); !ok || !bytes.Equal(got.body, []byte("cccc")) {
		t.Errorf("lookup c after oversized replacement = (%+v, %v), want hit", got, ok)
	}

	c.store("d", "etag-d", []byte("dddd"), "next-d")
	c.store("d", "", nil, "")
	if _, ok := c.lookup("d"); ok {
		t.Error("entry without ETag remained cached")
	}
	clientTestCacheInvariant(t, c)
}
