package clock_test

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

// TestRealNow checks that the real clock returns UTC time without a monotonic clock reading.
func TestRealNow(t *testing.T) {
	t.Parallel()

	now := clock.Real().Now()
	if now.Location() != time.UTC {
		t.Fatalf("Now().Location() = %v, want UTC", now.Location())
	}
	if _, offset := now.Zone(); offset != 0 {
		t.Fatalf("Now() offset = %d, want 0", offset)
	}
	if now != now.Round(0) {
		t.Fatalf("Now() has a monotonic clock reading: %v", now)
	}
	if strings.Contains(now.String(), " m=") {
		t.Fatalf("Now() formatted with monotonic reading: %v", now)
	}
}

// TestRealAfterNonPositive checks that the real clock's After is ready immediately for zero and negative durations.
func TestRealAfterNonPositive(t *testing.T) {
	t.Parallel()

	clk := clock.Real()
	for _, d := range []time.Duration{0, -time.Second} {
		select {
		case <-clk.After(d):
		case <-time.After(2 * time.Second):
			t.Fatalf("After(%v) did not fire", d)
		}
	}
}

// TestLocal checks that Local converts to the local timezone for the same instant and returns zero unchanged.
func TestLocal(t *testing.T) {
	t.Parallel()

	in := time.Date(2026, 12, 17, 12, 0, 0, 123, time.FixedZone("UTC+8", 8*3600))
	got := clock.Local(in)
	if !got.Equal(in) {
		t.Fatalf("Local(%v) = %v, not the same instant", in, got)
	}
	if got.Location() != time.Local {
		t.Fatalf("Local(%v).Location() = %v, want time.Local", in, got.Location())
	}

	zero := time.Time{}
	if got := clock.Local(zero); got != zero {
		t.Fatalf("Local(zero) = %v, want zero value", got)
	}
}
