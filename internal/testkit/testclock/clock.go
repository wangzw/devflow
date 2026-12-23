// Package testclock provides a manual clock for tests.
package testclock

import (
	"sort"
	"sync"
	"time"
)

// Clock is a manual clock advanced by Advance. Safe for concurrent use.
type Clock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
	changed chan struct{}
}

type waiter struct {
	deadline time.Time
	duration time.Duration
	ch       chan time.Time
}

// New returns a manual clock starting at start, converted to UTC without a monotonic clock reading.
func New(start time.Time) *Clock {
	return &Clock{now: start.UTC().Round(0), changed: make(chan struct{})}
}

// NewZoned returns a manual clock starting at start, keeping start's location
// and stripping any monotonic clock reading.
func NewZoned(start time.Time) *Clock {
	return &Clock{now: start.Round(0), changed: make(chan struct{})}
}

// Now returns the current time in the clock's location without a monotonic
// clock reading.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// After returns a channel ready when d has elapsed; d <= 0 is ready immediately and registers no waiter.
// The value returned on the channel is only a signal and its timezone is unspecified; take the time from Now().
func (c *Clock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, waiter{deadline: c.now.Add(d), duration: d, ch: ch})
	c.notifyChangedLocked()
	return ch
}

// Reset sets the clock to t in UTC without a monotonic clock reading and discards pending After waiters.
// Safe for concurrent use.
func (c *Clock) Reset(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC().Round(0)
	c.waiters = nil
	c.notifyChangedLocked()
	c.mu.Unlock()
}

// Advance moves time forward by d and delivers the advanced time to each due After channel in deadline order, returning after all deliveries.
// Delivery does not wait for a receiver. It panics if d is negative.
func (c *Clock) Advance(d time.Duration) {
	if d < 0 {
		panic("testclock: Advance with negative duration")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
	sort.SliceStable(c.waiters, func(i, j int) bool {
		return c.waiters[i].deadline.Before(c.waiters[j].deadline)
	})
	due := 0
	for due < len(c.waiters) && !c.waiters[due].deadline.After(c.now) {
		due++
	}
	for _, w := range c.waiters[:due] {
		w.ch <- c.now
	}
	remaining := copy(c.waiters, c.waiters[due:])
	c.waiters = c.waiters[:remaining]
	if d > 0 {
		c.notifyChangedLocked()
	}
}

// Waiters returns the number of After waits that have not expired, including waits with no receiver;
// callers compare changes rather than relying on the absolute count.
func (c *Clock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

// WaitersAt returns the number of unexpired After waits whose deadline equals
// deadline.
func (c *Clock) WaitersAt(deadline time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, w := range c.waiters {
		if w.deadline.Equal(deadline) {
			count++
		}
	}
	return count
}

// WaitersFor returns the number of unexpired After waits registered with
// duration d. Callers using exact counts pick a duration distinct from other
// timers in the harness.
func (c *Clock) WaitersFor(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, w := range c.waiters {
		if w.duration == d {
			count++
		}
	}
	return count
}

// Changed returns a channel that is closed the next time After registers a waiter,
// Advance advances time, or Reset changes the clock. Callers capture the channel
// before checking the condition and loop after it closes.
func (c *Clock) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

func (c *Clock) notifyChangedLocked() {
	if c.changed != nil {
		close(c.changed)
	}
	c.changed = make(chan struct{})
}
