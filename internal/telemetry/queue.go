package telemetry

import (
	"container/list"
	"slices"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

const (
	handlerCacheMax    = 1000
	runCacheMax        = 1000
	maxSessionKeyBytes = 256

	stagingMaxRecords = 5000
	stagingMaxBytes   = 8 << 20
	stagingTTL        = 10 * time.Minute

	rateLimitRecords    = 3000
	rateLimitWindow     = time.Minute
	rateLimitMaxBuckets = 4096

	queueMaxRecords = 50000
	queueMaxBytes   = 32 << 20

	batchMaxRecords = 200
	batchMaxBytes   = 256 << 10

	// recordBaseBytes approximates the non-string memory of one queued record.
	recordBaseBytes = 64

	dropNoSessionKey    = "no-session-key"
	dropInvalidSequence = "invalid-sequence"
	dropTooMany         = "too-many"
	dropRateLimited     = "rate-limited"
	dropBufferFull      = "buffer-full"
	dropQueueFull       = "queue-full"
	dropNotKept         = "not-kept"
	dropUnregistered    = "unregistered"
	dropWriteFailed     = "write-failed"
	dropStopped         = "stopped"
)

var requestDropReasons = []string{
	dropNoSessionKey,
	dropInvalidSequence,
	dropTooMany,
	dropRateLimited,
	dropBufferFull,
	dropQueueFull,
}

type lruEntry[V any] struct {
	key   string
	value V
}

type lruCache[V any] struct {
	max     int
	entries map[string]*list.Element
	order   *list.List
}

func newLRUCache[V any](max int) *lruCache[V] {
	return &lruCache[V]{
		max:     max,
		entries: make(map[string]*list.Element, max),
		order:   list.New(),
	}
}

func lruElement[V any](element *list.Element) *lruEntry[V] {
	entry, _ := element.Value.(*lruEntry[V])
	return entry
}

func (c *lruCache[V]) get(key string) (V, bool) {
	element, ok := c.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	entry := lruElement[V](element)
	if entry == nil {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(element)
	return entry.value, true
}

func (c *lruCache[V]) put(key string, value V) {
	if element, ok := c.entries[key]; ok {
		if entry := lruElement[V](element); entry != nil {
			entry.value = value
			c.order.MoveToFront(element)
			return
		}
	}
	element := c.order.PushFront(&lruEntry[V]{key: key, value: value})
	c.entries[key] = element
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		if entry := lruElement[V](oldest); entry != nil {
			delete(c.entries, entry.key)
		}
	}
}

func (c *lruCache[V]) remove(key string) {
	element, ok := c.entries[key]
	if !ok {
		return
	}
	c.order.Remove(element)
	delete(c.entries, key)
}

func (c *lruCache[V]) snapshot() map[string]V {
	out := make(map[string]V, len(c.entries))
	for element := c.order.Front(); element != nil; element = element.Next() {
		if entry := lruElement[V](element); entry != nil {
			out[entry.key] = entry.value
		}
	}
	return out
}

type queuedRecord struct {
	kind       recordKind
	key        string
	sessionID  session.SessionID
	receivedAt time.Time
	event      Event
	point      Point
	size       int64
}

func eventQueuedRecord(key string, sessionID session.SessionID, receivedAt time.Time, event Event) queuedRecord {
	record := queuedRecord{
		kind:       recordEvent,
		key:        key,
		sessionID:  sessionID,
		receivedAt: receivedAt,
		event:      event,
	}
	record.size = int64(recordBaseBytes + len(key) + len(event.Name) + len(event.Attrs))
	return record
}

func pointQueuedRecord(key string, sessionID session.SessionID, receivedAt time.Time, point Point) queuedRecord {
	record := queuedRecord{
		kind:       recordPoint,
		key:        key,
		sessionID:  sessionID,
		receivedAt: receivedAt,
		point:      point,
	}
	record.size = int64(recordBaseBytes + len(key) + len(point.Metric) + len(point.Attrs) + len(point.AttrsHash))
	return record
}

func (r queuedRecord) batchEvent() BatchEvent {
	return BatchEvent{
		Key:        r.key,
		SessionID:  r.sessionID,
		ReceivedAt: r.receivedAt,
		Event:      r.event,
	}
}

func (r queuedRecord) batchPoint() BatchPoint {
	return BatchPoint{
		Key:        r.key,
		SessionID:  r.sessionID,
		ReceivedAt: r.receivedAt,
		Point:      r.point,
	}
}

func batchFromRecords(records []queuedRecord, drops []DropCount) Batch {
	batch := Batch{Drops: drops}
	for _, record := range records {
		switch record.kind {
		case recordEvent:
			batch.Events = append(batch.Events, record.batchEvent())
		case recordPoint:
			batch.Points = append(batch.Points, record.batchPoint())
		}
	}
	return batch
}

type tokenBucket struct {
	key    string
	tokens float64
	last   time.Time
	elem   *list.Element
}

type rateLimiter struct {
	buckets map[string]*tokenBucket
	order   *list.List
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string]*tokenBucket, rateLimitMaxBuckets),
		order:   list.New(),
	}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	if len(key) > maxSessionKeyBytes {
		return false
	}
	l.pruneExpired(now)
	bucket, ok := l.buckets[key]
	if ok {
		l.order.MoveToBack(bucket.elem)
	}
	if !ok {
		if l.order.Len() >= rateLimitMaxBuckets {
			oldest := l.order.Front()
			if oldest != nil {
				if evicted, _ := oldest.Value.(*tokenBucket); evicted != nil {
					delete(l.buckets, evicted.key)
				}
				l.order.Remove(oldest)
			}
		}
		bucket = &tokenBucket{key: key, tokens: rateLimitRecords, last: now}
		bucket.elem = l.order.PushBack(bucket)
		l.buckets[key] = bucket
	}
	if elapsed := now.Sub(bucket.last); elapsed > 0 {
		bucket.tokens += elapsed.Seconds() * float64(rateLimitRecords) / rateLimitWindow.Seconds()
		if bucket.tokens > rateLimitRecords {
			bucket.tokens = rateLimitRecords
		}
		bucket.last = now
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

// pruneExpired removes buckets idle for a full window from the least recently
// used end. allow moves every touched bucket to the back, so order is sorted by
// last use and a fresh key never scans the whole table.
func (l *rateLimiter) pruneExpired(now time.Time) {
	for {
		front := l.order.Front()
		if front == nil {
			return
		}
		bucket, _ := front.Value.(*tokenBucket)
		if bucket == nil {
			l.order.Remove(front)
			continue
		}
		if now.Sub(bucket.last) < rateLimitWindow {
			return
		}
		delete(l.buckets, bucket.key)
		l.order.Remove(front)
	}
}

type pendingDropKey struct {
	day    string
	reason string
}

type pendingDrop struct {
	at     time.Time
	reason string
	count  int
}

type pendingDrops struct {
	entries map[pendingDropKey]*pendingDrop
}

func (d *pendingDrops) add(at time.Time, reason string, count int) {
	if count <= 0 || reason == "" {
		return
	}
	if d.entries == nil {
		d.entries = make(map[pendingDropKey]*pendingDrop)
	}
	at = normalizeTime(at)
	key := pendingDropKey{day: localDay(at), reason: reason}
	if existing, ok := d.entries[key]; ok {
		existing.count += count
		if at.Before(existing.at) {
			existing.at = at
		}
		return
	}
	d.entries[key] = &pendingDrop{at: at, reason: reason, count: count}
}

func (d *pendingDrops) take() []DropCount {
	if len(d.entries) == 0 {
		return nil
	}
	out := make([]DropCount, 0, len(d.entries))
	for key, entry := range d.entries {
		out = append(out, DropCount{At: entry.at, Reason: key.reason, Records: entry.count})
	}
	d.entries = make(map[pendingDropKey]*pendingDrop)
	slices.SortFunc(out, func(a, b DropCount) int {
		if a.At.Before(b.At) {
			return -1
		}
		if a.At.After(b.At) {
			return 1
		}
		if a.Reason < b.Reason {
			return -1
		}
		if a.Reason > b.Reason {
			return 1
		}
		return 0
	})
	return out
}

func (d *pendingDrops) restore(drops []DropCount) {
	for _, drop := range drops {
		d.add(drop.At, drop.Reason, drop.Records)
	}
}

func (d *pendingDrops) empty() bool {
	return len(d.entries) == 0
}

type memoryState struct {
	sessions       *lruCache[session.SessionID]
	staging        map[string][]queuedRecord
	stagingRecords int
	stagingBytes   int64
	queue          []queuedRecord
	queueBytes     int64
	limiter        *rateLimiter
	drops          pendingDrops
}

func newMemoryState() *memoryState {
	return &memoryState{
		sessions: newLRUCache[session.SessionID](handlerCacheMax),
		staging:  make(map[string][]queuedRecord),
		limiter:  newRateLimiter(),
	}
}

func (m *memoryState) enqueueLocked(record queuedRecord) bool {
	if !m.queueWouldFitLocked(record) {
		return false
	}
	m.queue = append(m.queue, record)
	m.queueBytes += record.size
	return true
}

func (m *memoryState) queueWouldFitLocked(record queuedRecord) bool {
	return len(m.queue)+1 <= queueMaxRecords && m.queueBytes+record.size <= queueMaxBytes
}

func (m *memoryState) stageLocked(record queuedRecord) bool {
	if !m.stageWouldFitLocked(record) {
		return false
	}
	m.staging[record.key] = append(m.staging[record.key], record)
	m.stagingRecords++
	m.stagingBytes += record.size
	return true
}

func (m *memoryState) stageWouldFitLocked(record queuedRecord) bool {
	return m.stagingRecords+1 <= stagingMaxRecords && m.stagingBytes+record.size <= stagingMaxBytes
}

func (m *memoryState) pruneStagingLocked(now time.Time) int {
	dropped := 0
	for key, records := range m.staging {
		kept := records[:0]
		for _, record := range records {
			if stagingExpired(record.receivedAt, now) {
				m.stagingRecords--
				m.stagingBytes -= record.size
				dropped++
				continue
			}
			kept = append(kept, record)
		}
		if len(kept) == 0 {
			delete(m.staging, key)
		} else {
			m.staging[key] = kept
		}
	}
	if dropped > 0 {
		m.drops.add(now, dropUnregistered, dropped)
	}
	return dropped
}

func (m *memoryState) stagingKeysLocked() []string {
	keys := make([]string, 0, len(m.staging))
	for key := range m.staging {
		keys = append(keys, key)
	}
	return keys
}

func (m *memoryState) resolveStagedLocked(now time.Time, found map[string]session.SessionID) {
	for key, records := range m.staging {
		sessionID := found[key]
		kept := records[:0]
		for _, record := range records {
			if stagingExpired(record.receivedAt, now) {
				m.stagingRecords--
				m.stagingBytes -= record.size
				m.drops.add(now, dropUnregistered, 1)
				continue
			}
			if sessionID != 0 {
				m.stagingRecords--
				m.stagingBytes -= record.size
				record.sessionID = sessionID
				if !m.enqueueLocked(record) {
					m.drops.add(now, dropQueueFull, 1)
				}
				continue
			}
			kept = append(kept, record)
		}
		if len(kept) == 0 {
			delete(m.staging, key)
		} else {
			m.staging[key] = kept
		}
	}
}

func stagingExpired(receivedAt, now time.Time) bool {
	return !now.Before(receivedAt.Add(stagingTTL))
}

func (m *memoryState) takeBatchLocked(maxRecords int, maxBytes int64) []queuedRecord {
	if len(m.queue) == 0 {
		return nil
	}
	count := 0
	bytes := int64(0)
	for count < len(m.queue) && count < maxRecords {
		record := m.queue[count]
		if count > 0 && bytes+record.size > maxBytes {
			break
		}
		count++
		bytes += record.size
		if bytes >= maxBytes {
			break
		}
	}
	if count == 0 {
		return nil
	}
	batch := append([]queuedRecord(nil), m.queue[:count]...)
	clear(m.queue[:count])
	m.queueBytes -= bytes
	if count == len(m.queue) {
		m.queue = nil
	} else {
		m.queue = m.queue[count:]
	}
	return batch
}

func (m *memoryState) queueThresholdReachedLocked() bool {
	return len(m.queue) >= batchMaxRecords || m.queueBytes >= batchMaxBytes
}

func (m *memoryState) pendingRecordsLocked() int {
	return len(m.queue) + m.stagingRecords
}

func (m *memoryState) dropAllLocked(now time.Time) int {
	remaining := m.pendingRecordsLocked()
	if remaining > 0 {
		m.drops.add(now, dropStopped, remaining)
	}
	m.queue = nil
	m.queueBytes = 0
	m.staging = make(map[string][]queuedRecord)
	m.stagingRecords = 0
	m.stagingBytes = 0
	return remaining
}
