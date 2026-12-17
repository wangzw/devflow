package browser

import (
	"context"
	"strings"
	"time"
)

const waitInterval = 10 * time.Millisecond

// contextLost reports whether err says the execution context that ran the script
// no longer exists because the page is being replaced by a navigation or click.
func contextLost(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Cannot find context with specified id") ||
		strings.Contains(msg, "Execution context was destroyed") ||
		strings.Contains(msg, "Inspected target navigated or closed")
}

// WaitFor calls eval until it returns true, returns an error that is not the page
// losing its execution context, or ctx ends.
// While a navigation or click replaces the page, scripts can fail because their
// execution context is gone; WaitFor retries those errors until the page is
// ready or ctx ends.
func WaitFor(ctx context.Context, eval func(context.Context) (bool, error)) error {
	for {
		ok, err := eval(ctx)
		if err != nil && !contextLost(err) {
			return err
		}
		if err == nil && ok {
			return nil
		}
		if err := sleepContext(ctx); err != nil {
			return err
		}
	}
}

// Retry calls fn until it returns nil, returns an error that is not the page
// losing its execution context, or ctx ends.
func Retry(ctx context.Context, fn func(context.Context) error) error {
	return WaitFor(ctx, func(ctx context.Context) (bool, error) {
		if err := fn(ctx); err != nil {
			return false, err
		}
		return true, nil
	})
}

func sleepContext(ctx context.Context) error {
	timer := time.NewTimer(waitInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
