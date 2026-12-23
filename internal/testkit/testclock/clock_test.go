package testclock_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var testOrigin = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// TestNewNormalizesStart checks that the start time is converted to UTC and stripped of its monotonic clock reading.
func TestNewNormalizesStart(t *testing.T) {
	t.Parallel()

	start := time.Now()
	if !strings.Contains(start.String(), " m=") {
		t.Fatal("test start time has no monotonic clock reading")
	}
	c := testclock.New(start)
	got := c.Now()
	if got.Location() != time.UTC {
		t.Fatalf("Now().Location() = %v, want UTC", got.Location())
	}
	if !got.Equal(start) {
		t.Fatalf("Now() = %v, want the same instant as %v", got, start)
	}
	if got != got.Round(0) || strings.Contains(got.String(), " m=") {
		t.Fatalf("Now() has a monotonic clock reading: %v", got)
	}

	zoned := time.Date(2026, 12, 17, 12, 0, 0, 123, time.FixedZone("UTC+8", 8*3600))
	converted := testclock.New(zoned).Now()
	if converted.Location() != time.UTC || !converted.Equal(zoned) {
		t.Fatalf("Now() from zoned start = %v in %v, want %v in UTC", converted, converted.Location(), zoned)
	}
}

// TestResetSetsTimeAndDiscardsWaiters checks that Reset normalizes the reset time and drops pending After waiters.
func TestResetSetsTimeAndDiscardsWaiters(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	stale := c.After(10 * time.Second)

	reset := time.Date(2026, 5, 6, 7, 8, 9, 123, time.FixedZone("UTC+2", 2*3600))
	c.Reset(reset)
	got := c.Now()
	if got.Location() != time.UTC || !got.Equal(reset) || got != got.Round(0) {
		t.Fatalf("Now() after Reset = %v in %v, want %v in UTC without monotonic clock", got, got.Location(), reset)
	}
	if waiters := c.Waiters(); waiters != 0 {
		t.Fatalf("Waiters() after Reset = %d, want 0", waiters)
	}

	fresh := c.After(5 * time.Second)
	c.Advance(5 * time.Second)
	select {
	case tm := <-fresh:
		if !tm.Equal(reset.Add(5 * time.Second)) {
			t.Fatalf("fresh After delivered %v, want %v", tm, reset.Add(5*time.Second))
		}
	default:
		t.Fatal("fresh After did not fire at its deadline")
	}
	select {
	case tm := <-stale:
		t.Fatalf("stale After waiter fired with %v after Reset", tm)
	default:
	}
}

// TestAfterNonPositive checks that zero and negative durations are ready immediately and register no waiter.
func TestAfterNonPositive(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	for _, d := range []time.Duration{0, -time.Second} {
		before := c.Waiters()
		ch := c.After(d)
		if got := c.Waiters(); got != before {
			t.Fatalf("After(%v) registered a waiter: Waiters() %d -> %d", d, before, got)
		}
		select {
		case tm := <-ch:
			if !tm.Equal(testOrigin) {
				t.Fatalf("After(%v) delivered %v, want %v", d, tm, testOrigin)
			}
		default:
			t.Fatalf("After(%v) not ready immediately", d)
		}
	}
}

// TestAdvanceExactAndBeforeDeadline checks that a wait does not fire just before its deadline and fires exactly at it.
func TestAdvanceExactAndBeforeDeadline(t *testing.T) {
	t.Parallel()

	deadline := testOrigin.Add(10 * time.Second)
	c := testclock.New(testOrigin)
	ch := c.After(10 * time.Second)

	c.Advance(10*time.Second - time.Nanosecond)
	if got := c.Now(); !got.Equal(deadline.Add(-time.Nanosecond)) {
		t.Fatalf("Now() = %v, want %v", got, deadline.Add(-time.Nanosecond))
	}
	select {
	case tm := <-ch:
		t.Fatalf("After fired before deadline with %v", tm)
	default:
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	c.Advance(time.Nanosecond)
	if got := c.Now(); !got.Equal(deadline) {
		t.Fatalf("Now() = %v, want %v", got, deadline)
	}
	select {
	case tm := <-ch:
		if !tm.Equal(deadline) {
			t.Fatalf("After delivered %v, want %v", tm, deadline)
		}
	default:
		t.Fatal("After did not fire at deadline")
	}
	if got := c.Waiters(); got != 0 {
		t.Fatalf("Waiters() = %d, want 0", got)
	}
}

// TestAdvanceCrossesMultipleDeadlines checks that advancing across several deadlines delivers all due waits, keeps future ones, and fires a later wait at its own deadline.
func TestAdvanceCrossesMultipleDeadlines(t *testing.T) {
	t.Parallel()

	advanced := testOrigin.Add(4 * time.Second)
	c := testclock.New(testOrigin)
	later := c.After(3 * time.Second)
	first := c.After(time.Second)
	late := c.After(5 * time.Second)

	c.Advance(4 * time.Second)
	for name, ch := range map[string]<-chan time.Time{"first": first, "later": later} {
		select {
		case tm := <-ch:
			if !tm.Equal(advanced) {
				t.Fatalf("%s delivered %v, want %v", name, tm, advanced)
			}
		default:
			t.Fatalf("%s did not fire after crossing its deadline", name)
		}
	}
	select {
	case tm := <-late:
		t.Fatalf("late waiter fired early with %v", tm)
	default:
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	c.Advance(time.Second)
	select {
	case tm := <-late:
		if !tm.Equal(testOrigin.Add(5 * time.Second)) {
			t.Fatalf("late waiter delivered %v, want %v", tm, testOrigin.Add(5*time.Second))
		}
	default:
		t.Fatal("late waiter did not fire at its deadline")
	}
	if got := c.Waiters(); got != 0 {
		t.Fatalf("Waiters() = %d, want 0", got)
	}
}

// TestAdvanceDeliversShorterWaitRegisteredLater checks that a shorter wait registered after a longer one still fires at its own deadline.
func TestAdvanceDeliversShorterWaitRegisteredLater(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	longer := c.After(5 * time.Second)
	shorter := c.After(time.Second)

	c.Advance(2 * time.Second)
	select {
	case tm := <-shorter:
		if !tm.Equal(testOrigin.Add(2 * time.Second)) {
			t.Fatalf("shorter waiter delivered %v, want %v", tm, testOrigin.Add(2*time.Second))
		}
	default:
		t.Fatal("shorter waiter did not fire at its deadline")
	}
	select {
	case tm := <-longer:
		t.Fatalf("longer waiter fired early with %v", tm)
	default:
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	c.Advance(3 * time.Second)
	select {
	case tm := <-longer:
		if !tm.Equal(testOrigin.Add(5 * time.Second)) {
			t.Fatalf("longer waiter delivered %v, want %v", tm, testOrigin.Add(5*time.Second))
		}
	default:
		t.Fatal("longer waiter did not fire at its deadline")
	}
	if got := c.Waiters(); got != 0 {
		t.Fatalf("Waiters() = %d, want 0", got)
	}
}

// TestAdvanceUpdatesNowBeforeWaking checks that Now is already updated when a wait fires and an After re-registered by the woken goroutine is measured from the new time.
func TestAdvanceUpdatesNowBeforeWaking(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	wake := c.After(2 * time.Second)
	type result struct {
		seen time.Time
		next <-chan time.Time
	}
	results := make(chan result, 1)
	go func() {
		<-wake
		results <- result{seen: c.Now(), next: c.After(3 * time.Second)}
	}()

	c.Advance(2 * time.Second)
	if got := c.Now(); !got.Equal(testOrigin.Add(2 * time.Second)) {
		t.Fatalf("Now() after Advance = %v, want %v", got, testOrigin.Add(2*time.Second))
	}
	res := <-results
	if !res.seen.Equal(testOrigin.Add(2 * time.Second)) {
		t.Fatalf("woken waiter saw Now() = %v, want %v", res.seen, testOrigin.Add(2*time.Second))
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	c.Advance(3*time.Second - time.Nanosecond)
	select {
	case tm := <-res.next:
		t.Fatalf("re-registered waiter fired early with %v", tm)
	default:
	}
	c.Advance(time.Nanosecond)
	select {
	case tm := <-res.next:
		if !tm.Equal(testOrigin.Add(5 * time.Second)) {
			t.Fatalf("re-registered waiter delivered %v, want %v", tm, testOrigin.Add(5*time.Second))
		}
	default:
		t.Fatal("re-registered waiter did not fire at its deadline")
	}
}

// TestAdvanceHoursWakesRepeatedWaiterOnce checks that advancing several hours wakes a repeated waiter only once.
func TestAdvanceHoursWakesRepeatedWaiterOnce(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	wakes := make(chan time.Time, 4)
	rearmed := make(chan struct{}, 4)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		ch := c.After(time.Hour)
		rearmed <- struct{}{}
		for {
			select {
			case tm := <-ch:
				wakes <- tm
				ch = c.After(time.Hour)
				select {
				case rearmed <- struct{}{}:
				case <-stop:
					return
				}
			case <-stop:
				return
			}
		}
	}()

	<-rearmed
	c.Advance(3 * time.Hour)
	<-rearmed
	tm := <-wakes
	if !tm.Equal(testOrigin.Add(3 * time.Hour)) {
		t.Fatalf("waiter woke with %v, want %v", tm, testOrigin.Add(3*time.Hour))
	}
	select {
	case extra := <-wakes:
		t.Fatalf("waiter woke more than once at %v", extra)
	default:
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	c.Advance(time.Hour)
	<-rearmed
	if got := <-wakes; !got.Equal(testOrigin.Add(4 * time.Hour)) {
		t.Fatalf("second advance woke with %v, want %v", got, testOrigin.Add(4*time.Hour))
	}
}

// TestWaitersIncludesAbandoned checks that an abandoned wait still counts in Waiters until it expires.
func TestWaitersIncludesAbandoned(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	before := c.Waiters()
	abandoned := c.After(time.Hour)
	_ = abandoned
	if got := c.Waiters(); got != before+1 {
		t.Fatalf("Waiters() = %d, want %d", got, before+1)
	}
	c.Advance(time.Hour)
	if got := c.Waiters(); got != before {
		t.Fatalf("Waiters() after expiry = %d, want %d", got, before)
	}
}

// TestAdvanceZeroLeavesState checks that advancing by zero changes neither the time nor the waits.
func TestAdvanceZeroLeavesState(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	ch := c.After(time.Second)
	c.Advance(0)
	if got := c.Now(); !got.Equal(testOrigin) {
		t.Fatalf("Now() = %v, want %v", got, testOrigin)
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}
	select {
	case tm := <-ch:
		t.Fatalf("waiter fired on zero advance with %v", tm)
	default:
	}
}

// TestAdvanceNegativePanics checks that a negative advance panics without changing the time or the waits.
func TestAdvanceNegativePanics(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	ch := c.After(time.Second)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Advance with negative duration did not panic")
			}
		}()
		c.Advance(-time.Nanosecond)
	}()
	if got := c.Now(); !got.Equal(testOrigin) {
		t.Fatalf("Now() after panic = %v, want %v", got, testOrigin)
	}
	if got := c.Waiters(); got != 1 {
		t.Fatalf("Waiters() after panic = %d, want 1", got)
	}
	c.Advance(time.Second)
	select {
	case <-ch:
	default:
		t.Fatal("waiter lost after negative advance panic")
	}
}

// TestChangedClosesOnClockChanges checks Changed wakes waiters when a wait
// registers, time advances or Reset changes the clock.
func TestChangedClosesOnClockChanges(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	assertOpen := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
			t.Fatalf("Changed closed before %s", what)
		default:
		}
	}
	assertClosed := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		default:
			t.Fatalf("Changed did not close on %s", what)
		}
	}

	changed := c.Changed()
	assertOpen(changed, "After")
	c.After(time.Second)
	assertClosed(changed, "After")

	changed = c.Changed()
	assertOpen(changed, "Advance")
	c.Advance(time.Second)
	assertClosed(changed, "Advance")

	changed = c.Changed()
	assertOpen(changed, "Reset")
	c.Reset(testOrigin.Add(time.Hour))
	assertClosed(changed, "Reset")
}

// TestChangedWakesForSpecificWaiterRegistration checks that an unrelated
// waiter does not satisfy a caller waiting for a different duration.
func TestChangedWakesForSpecificWaiterRegistration(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	const wait = 2 * time.Second
	baseline := c.WaitersFor(wait)
	c.After(20 * time.Second)
	if got := c.WaitersFor(wait); got != baseline {
		t.Fatalf("WaitersFor(%v) after unrelated waiter = %d, want %d", wait, got, baseline)
	}

	changed := c.Changed()
	registered := make(chan struct{})
	go func() {
		c.After(wait)
		close(registered)
	}()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("Changed did not close after waiter registration")
	}
	<-registered
	if got := c.WaitersFor(wait); got != baseline+1 {
		t.Fatalf("WaitersFor(%v) = %d, want %d", wait, got, baseline+1)
	}
}

// TestConcurrentUse checks that concurrent use of a clock is race-free.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()

	c := testclock.New(testOrigin)
	const goroutines = 8
	const rounds = 100
	var wg sync.WaitGroup
	for id := 0; id < goroutines; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				_ = c.Now()
				_ = c.Waiters()
				d := time.Duration((id+i)%3) * time.Millisecond
				ch := c.After(d)
				if d <= 0 {
					select {
					case <-ch:
					default:
						t.Errorf("After(%v) not ready immediately", d)
					}
				}
				if i%4 == id%4 {
					c.Advance(time.Millisecond)
				}
			}
		}(id)
	}
	wg.Wait()
}
