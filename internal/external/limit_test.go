package external

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestLimitExpiry checks that withLimit ends on the injected clock's deadline
// with context.DeadlineExceeded as its cause.
func TestLimitExpiry(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	clk, ok := m.clock.(*testclock.Clock)
	if !ok {
		t.Fatalf("newTestModule clock = %T, want *testclock.Clock", m.clock)
	}
	ctx, cancel := withLimit(context.Background(), clk, 30*time.Second)
	defer cancel()
	if got := clk.Waiters(); got != 1 {
		t.Fatalf("Waiters() = %d, want 1", got)
	}

	select {
	case <-ctx.Done():
		t.Fatal("context ended before the deadline")
	default:
	}
	clk.Advance(29 * time.Second)
	if got := clk.Waiters(); got != 1 {
		t.Fatalf("Waiters() after 29s = %d, want 1", got)
	}
	select {
	case <-ctx.Done():
		t.Fatal("context ended before the deadline was reached")
	default:
	}
	clk.Advance(time.Second)
	if got := clk.Waiters(); got != 0 {
		t.Errorf("Waiters() after 30s = %d, want 0", got)
	}
	waitLimitDone(t, ctx)

	cause := context.Cause(ctx)
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Errorf("context cause = %v, want context.DeadlineExceeded", cause)
	}
	wrapped := fmt.Errorf("limited operation: %w", cause)
	if !errors.Is(wrapped, context.DeadlineExceeded) {
		t.Errorf("wrapped cause %v is not context.DeadlineExceeded", wrapped)
	}
}

// TestLimitEarlyCancel checks that calling the cancel function early ends the
// context with context.Canceled and leaves it unchanged after the deadline.
func TestLimitEarlyCancel(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	clk, ok := m.clock.(*testclock.Clock)
	if !ok {
		t.Fatalf("newTestModule clock = %T, want *testclock.Clock", m.clock)
	}
	parent, parentCancel := context.WithCancel(context.Background())
	defer parentCancel()
	ctx, cancel := withLimit(parent, clk, time.Minute)
	cancel()
	waitLimitDone(t, ctx)

	if !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Errorf("context cause = %v, want context.Canceled", context.Cause(ctx))
	}
	if err := parent.Err(); err != nil {
		t.Errorf("parent context ended: %v", err)
	}
	clk.Advance(2 * time.Minute)
	if !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Errorf("context cause after deadline = %v, want context.Canceled", context.Cause(ctx))
	}
}

// TestLimitParentCancel checks that canceling the parent context ends the
// limited context and carries the parent's cancellation cause.
func TestLimitParentCancel(t *testing.T) {
	t.Parallel()

	t.Run("plain cancel", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		clk := m.clock.(*testclock.Clock)
		parent, parentCancel := context.WithCancel(context.Background())
		ctx, cancel := withLimit(parent, clk, time.Minute)
		defer cancel()
		parentCancel()
		waitLimitDone(t, ctx)
		if !errors.Is(context.Cause(ctx), context.Canceled) {
			t.Errorf("context cause = %v, want context.Canceled", context.Cause(ctx))
		}
		clk.Advance(2 * time.Minute)
		if !errors.Is(context.Cause(ctx), context.Canceled) {
			t.Errorf("context cause after deadline = %v, want context.Canceled", context.Cause(ctx))
		}
	})

	t.Run("custom cause", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		clk := m.clock.(*testclock.Clock)
		sentinel := errors.New("upper context ended")
		parent, parentCancel := context.WithCancelCause(context.Background())
		ctx, cancel := withLimit(parent, clk, time.Minute)
		defer cancel()
		parentCancel(sentinel)
		waitLimitDone(t, ctx)
		if !errors.Is(context.Cause(ctx), sentinel) {
			t.Errorf("context cause = %v, want %v", context.Cause(ctx), sentinel)
		}
	})
}

func waitLimitDone(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("limited context did not end")
	}
}
