package telemetry

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

func TestLRUCacheEvictionAndRecency(t *testing.T) {
	t.Parallel()
	cache := newLRUCache[int](3)
	cache.put("a", 1)
	cache.put("b", 2)
	cache.put("c", 3)
	if value, ok := cache.get("a"); !ok || value != 1 {
		t.Fatalf("get(a) = %d, %v", value, ok)
	}
	cache.put("d", 4)
	if _, ok := cache.get("b"); ok {
		t.Fatal("oldest entry b survived capacity pressure")
	}
	for key, want := range map[string]int{"a": 1, "c": 3, "d": 4} {
		if value, ok := cache.get(key); !ok || value != want {
			t.Errorf("get(%s) = %d, %v, want %d", key, value, ok, want)
		}
	}
	cache.put("c", 30)
	if value, ok := cache.get("c"); !ok || value != 30 {
		t.Errorf("updated c = %d, %v", value, ok)
	}
	if len(cache.snapshot()) != 3 {
		t.Errorf("snapshot has %d entries, want 3", len(cache.snapshot()))
	}
}

func TestRateLimiterBurstRefillAndPerKey(t *testing.T) {
	t.Parallel()
	limiter := newRateLimiter()
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := range rateLimitRecords {
		if !limiter.allow("a", start) {
			t.Fatalf("record %d of initial burst denied", i+1)
		}
	}
	if limiter.allow("a", start) {
		t.Fatal("record beyond burst allowed without time passing")
	}
	if !limiter.allow("b", start) {
		t.Fatal("another key denied at its own full bucket")
	}
	afterOneSecond := start.Add(time.Second)
	allowed := 0
	for limiter.allow("a", afterOneSecond) {
		allowed++
	}
	if allowed != 50 {
		t.Fatalf("records allowed after 1s = %d, want 50", allowed)
	}
	afterFraction := start.Add(1500 * time.Millisecond)
	allowed = 0
	for limiter.allow("a", afterFraction) {
		allowed++
	}
	if allowed != 25 {
		t.Fatalf("records allowed after 0.5s more = %d, want 25", allowed)
	}
	later := start.Add(10 * time.Minute)
	allowed = 0
	for limiter.allow("a", later) && allowed <= rateLimitRecords {
		allowed++
	}
	if allowed != rateLimitRecords {
		t.Fatalf("records allowed after full refill = %d, want %d", allowed, rateLimitRecords)
	}
}

// TestRateLimiterBoundsBucketsAndExpiresWithoutFullScan checks that distinct
// keys cannot grow the bucket table without limit, that least recently used
// buckets are evicted, that expired buckets are removed in age order and that
// oversized keys are refused.
func TestRateLimiterBoundsBucketsAndExpiresWithoutFullScan(t *testing.T) {
	t.Parallel()
	const maxBuckets = 4096
	const maxKeyBytes = 256
	limiter := newRateLimiter()
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := 0; i < maxBuckets*2; i++ {
		if !limiter.allow(fmt.Sprintf("key-%d", i), start) {
			t.Fatalf("new key %d denied its first record", i)
		}
	}
	if len(limiter.buckets) > maxBuckets {
		t.Fatalf("bucket count = %d, want at most %d", len(limiter.buckets), maxBuckets)
	}
	totalKeyBytes := 0
	for key := range limiter.buckets {
		totalKeyBytes += len(key)
		if len(key) > maxKeyBytes {
			t.Fatalf("bucket key length = %d, want at most %d", len(key), maxKeyBytes)
		}
	}
	if totalKeyBytes > maxBuckets*maxKeyBytes {
		t.Fatalf("bucket key bytes = %d, want at most %d", totalKeyBytes, maxBuckets*maxKeyBytes)
	}

	limiter = newRateLimiter()
	for i := 0; i < maxBuckets; i++ {
		limiter.allow(fmt.Sprintf("old-%d", i), start)
	}
	recentKey := "recent"
	limiter.allow(recentKey, start.Add(45*time.Second))
	later := start.Add(45*time.Second + rateLimitWindow/2)
	if !limiter.allow("fresh", later) {
		t.Fatal("fresh key denied after its first record")
	}
	if len(limiter.buckets) != 2 {
		t.Fatalf("bucket count after expiry = %d, want 2 (recent and fresh)", len(limiter.buckets))
	}
	if _, ok := limiter.buckets[recentKey]; !ok {
		t.Fatal("recently used bucket was pruned early")
	}
	if _, ok := limiter.buckets["fresh"]; !ok {
		t.Fatal("new bucket missing after insert")
	}
	for key := range limiter.buckets {
		if key != recentKey && key != "fresh" {
			t.Fatalf("expired bucket %q retained", key)
		}
	}

	before := len(limiter.buckets)
	longKey := strings.Repeat("k", 1<<20)
	if limiter.allow(longKey, later) {
		t.Fatal("oversized session key was allowed")
	}
	if len(limiter.buckets) != before {
		t.Fatalf("bucket count after oversized key = %d, want %d", len(limiter.buckets), before)
	}
}

func TestQueueAndStagingLimits(t *testing.T) {
	t.Parallel()
	state := newMemoryState()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	small := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: "{}"})
	if small.size <= 0 {
		t.Fatalf("record size = %d, want positive", small.size)
	}

	for i := 0; i < queueMaxRecords; i++ {
		if !state.enqueueLocked(small) {
			t.Fatalf("enqueue %d failed before count limit", i+1)
		}
	}
	if state.enqueueLocked(small) {
		t.Fatal("enqueue succeeded beyond queue record limit")
	}
	state = newMemoryState()
	// Each record is larger than 256 KiB, so two fit in the 32 MiB queue.
	big := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: strings.Repeat("x", 16<<20)})
	if !state.enqueueLocked(big) {
		t.Fatal("first big record rejected")
	}
	if state.enqueueLocked(big) {
		t.Fatal("second big record exceeded queue byte limit")
	}

	for i := 0; i < stagingMaxRecords; i++ {
		if !state.stageLocked(small) {
			t.Fatalf("stage %d failed before count limit", i+1)
		}
	}
	if state.stageLocked(small) {
		t.Fatal("stage succeeded beyond record limit")
	}
	state = newMemoryState()
	stageBig := eventQueuedRecord("unregistered", 0, now, Event{Name: "user_prompt", Attrs: strings.Repeat("y", 9<<20)})
	if state.stageLocked(stageBig) {
		t.Fatalf("stage accepted a %d-byte record over 8 MiB limit", stageBig.size)
	}
	half := eventQueuedRecord("unregistered", 0, now, Event{Name: "user_prompt", Attrs: strings.Repeat("y", 5<<20)})
	if !state.stageLocked(half) {
		t.Fatal("first staged large record rejected")
	}
	if state.stageLocked(half) {
		t.Fatal("second staged large record exceeded staging byte limit")
	}
}

func TestTakeBatchLimitsAndByteAccounting(t *testing.T) {
	t.Parallel()
	state := newMemoryState()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		record := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: strings.Repeat("a", 100)})
		if !state.enqueueLocked(record) {
			t.Fatalf("enqueue %d", i)
		}
	}
	batch := state.takeBatchLocked(3, batchMaxBytes)
	if len(batch) != 3 {
		t.Fatalf("takeBatch count = %d, want 3", len(batch))
	}
	if len(state.queue) != 2 {
		t.Fatalf("remaining queue = %d, want 2", len(state.queue))
	}
	expectedBytes := int64(0)
	for _, record := range state.queue {
		expectedBytes += record.size
	}
	if state.queueBytes != expectedBytes {
		t.Fatalf("queueBytes = %d, want %d", state.queueBytes, expectedBytes)
	}

	state = newMemoryState()
	first := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: strings.Repeat("b", 100)})
	second := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: strings.Repeat("c", 100)})
	state.enqueueLocked(first)
	state.enqueueLocked(second)
	limit := first.size + second.size - 1
	batch = state.takeBatchLocked(10, limit)
	if len(batch) != 1 {
		t.Fatalf("takeBatch byte limit returned %d records, want 1", len(batch))
	}

	oversized := eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: strings.Repeat("d", 2*batchMaxBytes)})
	state = newMemoryState()
	state.enqueueLocked(oversized)
	if batch := state.takeBatchLocked(10, batchMaxBytes); len(batch) != 1 {
		t.Fatalf("oversized head record was not taken: got %d records", len(batch))
	}
}

func TestStagingExpiryAndResolution(t *testing.T) {
	t.Parallel()
	state := newMemoryState()
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		record := eventQueuedRecord("unregistered", 0, start, Event{Name: "user_prompt", Attrs: "{}"})
		if !state.stageLocked(record) {
			t.Fatalf("stage %d", i)
		}
	}
	if dropped := state.pruneStagingLocked(start.Add(stagingTTL - time.Nanosecond)); dropped != 0 {
		t.Fatalf("pruned %d before expiry", dropped)
	}
	if dropped := state.pruneStagingLocked(start.Add(stagingTTL)); dropped != 3 {
		t.Fatalf("pruned %d at expiry, want 3", dropped)
	}
	if len(state.staging) != 0 || state.stagingRecords != 0 || state.stagingBytes != 0 {
		t.Fatalf("staging not empty after expiry: %+v", state.staging)
	}
	drops := state.drops.take()
	if len(drops) != 1 || drops[0].Reason != dropUnregistered || drops[0].Records != 3 {
		t.Fatalf("expiry drops = %+v, want 3 unregistered", drops)
	}

	state = newMemoryState()
	for i := 0; i < 2; i++ {
		state.stageLocked(eventQueuedRecord("key-1", 0, start, Event{Name: "user_prompt", Attrs: "{}"}))
	}
	state.stageLocked(eventQueuedRecord("key-2", 0, start, Event{Name: "user_prompt", Attrs: "{}"}))
	resolveAt := start.Add(time.Minute)
	state.resolveStagedLocked(resolveAt, map[string]session.SessionID{"key-1": 9})
	if len(state.staging) != 1 || len(state.staging["key-2"]) != 1 {
		t.Fatalf("staging after resolution = %+v, want only key-2", state.staging)
	}
	if len(state.queue) != 2 {
		t.Fatalf("queue after resolution = %d, want 2", len(state.queue))
	}
	for _, record := range state.queue {
		if record.sessionID != 9 || record.key != "key-1" {
			t.Errorf("resolved record = key %q session %d", record.key, record.sessionID)
		}
		if !record.receivedAt.Equal(start) {
			t.Errorf("resolved receivedAt = %v, want %v", record.receivedAt, start)
		}
	}

	state = newMemoryState()
	for i := 0; i < 3; i++ {
		state.stageLocked(eventQueuedRecord("key-3", 0, start, Event{Name: "user_prompt", Attrs: "{}"}))
	}
	for i := 0; i < queueMaxRecords; i++ {
		state.enqueueLocked(eventQueuedRecord("full", 1, start, Event{Name: "user_prompt", Attrs: "{}"}))
	}
	state.resolveStagedLocked(start.Add(time.Minute), map[string]session.SessionID{"key-3": 7})
	if len(state.staging) != 0 || state.stagingRecords != 0 {
		t.Fatalf("staging remained after queue-full move: %+v", state.staging)
	}
	drops = state.drops.take()
	if len(drops) != 1 || drops[0].Reason != dropQueueFull || drops[0].Records != 3 {
		t.Fatalf("queue-full drops = %+v, want 3 queue-full", drops)
	}
}

func TestPendingDropsMergeTakeRestore(t *testing.T) {
	t.Parallel()
	var drops pendingDrops
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	drops.add(at, dropTooMany, 2)
	drops.add(at.Add(time.Minute), dropTooMany, 3)
	drops.add(at, dropNotKept, 1)
	first := drops.take()
	if len(first) != 2 {
		t.Fatalf("take returned %d entries, want 2: %+v", len(first), first)
	}
	byReason := map[string]int{}
	for _, drop := range first {
		byReason[drop.Reason] += drop.Records
	}
	if byReason[dropTooMany] != 5 || byReason[dropNotKept] != 1 {
		t.Fatalf("drop totals = %+v", byReason)
	}
	if !drops.empty() {
		t.Fatal("pending drops not empty after take")
	}
	drops.restore(first)
	second := drops.take()
	if len(second) != 2 {
		t.Fatalf("restored take returned %d entries, want 2", len(second))
	}
	total := 0
	for _, drop := range second {
		total += drop.Records
	}
	if total != 6 {
		t.Fatalf("restored total = %d, want 6", total)
	}
}

func TestDropAllCountsQueueAndStaging(t *testing.T) {
	t.Parallel()
	state := newMemoryState()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	state.enqueueLocked(eventQueuedRecord("k", 1, now, Event{Name: "user_prompt", Attrs: "{}"}))
	state.stageLocked(eventQueuedRecord("u", 0, now, Event{Name: "user_prompt", Attrs: "{}"}))
	state.stageLocked(eventQueuedRecord("u", 0, now, Event{Name: "user_prompt", Attrs: "{}"}))
	if remaining := state.dropAllLocked(now); remaining != 3 {
		t.Fatalf("dropAll remaining = %d, want 3", remaining)
	}
	if len(state.queue) != 0 || state.queueBytes != 0 || len(state.staging) != 0 || state.stagingRecords != 0 || state.stagingBytes != 0 {
		t.Fatalf("state not cleared after dropAll: %+v", state)
	}
	drops := state.drops.take()
	if len(drops) != 1 || drops[0].Reason != dropStopped || drops[0].Records != 3 {
		t.Fatalf("dropAll drops = %+v, want 3 stopped", drops)
	}
}
