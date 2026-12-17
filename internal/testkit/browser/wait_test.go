package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestWaitForRetriesLostContext checks that the errors from a page whose
// execution context is gone are retried until the condition holds.
func TestWaitForRetriesLostContext(t *testing.T) {
	t.Parallel()
	for _, lost := range []string{
		"Cannot find context with specified id (-32000)",
		"Execution context was destroyed. (-32000)",
		"Inspected target navigated or closed (-32000)",
	} {
		t.Run(lost, func(t *testing.T) {
			t.Parallel()
			calls := 0
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := WaitFor(ctx, func(context.Context) (bool, error) {
				calls++
				if calls == 1 {
					return false, errors.New(lost)
				}
				return true, nil
			})
			if err != nil {
				t.Fatalf("WaitFor returned %v, want nil", err)
			}
			if calls != 2 {
				t.Errorf("eval calls = %d, want 2", calls)
			}
		})
	}
}

// TestWaitForFailsOnOtherError checks that an error that is not a lost
// execution context fails at once and keeps its text.
func TestWaitForFailsOnOtherError(t *testing.T) {
	t.Parallel()
	original := "script failed: ReferenceError: boom"
	calls := 0
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := WaitFor(ctx, func(context.Context) (bool, error) {
		calls++
		return false, errors.New(original)
	})
	if err == nil {
		t.Fatal("WaitFor returned nil, want the original error")
	}
	if !strings.Contains(err.Error(), original) {
		t.Errorf("WaitFor error = %q, want it to contain %q", err, original)
	}
	if calls != 1 {
		t.Errorf("eval calls = %d, want 1 so the error fails immediately", calls)
	}
}

// TestWaitForWaitsUntilTrue checks that a false result is polled again.
func TestWaitForWaitsUntilTrue(t *testing.T) {
	t.Parallel()
	calls := 0
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := WaitFor(ctx, func(context.Context) (bool, error) {
		calls++
		return calls >= 2, nil
	})
	if err != nil {
		t.Fatalf("WaitFor returned %v, want nil", err)
	}
	if calls != 2 {
		t.Errorf("eval calls = %d, want 2", calls)
	}
}

// TestWaitForStopsAtDeadline checks that retrying a lost context ends when the
// context expires.
func TestWaitForStopsAtDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	calls := 0
	err := WaitFor(ctx, func(context.Context) (bool, error) {
		calls++
		return false, errors.New("Cannot find context with specified id (-32000)")
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitFor returned %v, want context deadline exceeded", err)
	}
	if calls == 0 {
		t.Error("eval was never called")
	}
}

// TestRetryRetriesLostContext checks that Retry repeats an action after a lost
// execution context and stops on the first other error.
func TestRetryRetriesLostContext(t *testing.T) {
	t.Parallel()
	calls := 0
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Retry(ctx, func(context.Context) error {
		calls++
		if calls == 1 {
			return errors.New("Execution context was destroyed. (-32000)")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Retry returned %v, want nil", err)
	}
	if calls != 2 {
		t.Errorf("action calls = %d, want 2", calls)
	}

	calls = 0
	original := "access denied"
	err = Retry(ctx, func(context.Context) error {
		calls++
		return errors.New(original)
	})
	if err == nil || !strings.Contains(err.Error(), original) {
		t.Fatalf("Retry error = %v, want it to contain %q", err, original)
	}
	if calls != 1 {
		t.Errorf("action calls = %d, want 1", calls)
	}
}
