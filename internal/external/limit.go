package external

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

func withLimit(ctx context.Context, clk clock.Clock, d time.Duration) (context.Context, context.CancelFunc) {
	limited, cancel := context.WithCancelCause(ctx)
	after := clk.After(d)
	select {
	case <-after:
		cancel(context.DeadlineExceeded)
		return limited, func() { cancel(context.Canceled) }
	default:
	}
	go func() {
		select {
		case <-after:
			cancel(context.DeadlineExceeded)
		case <-limited.Done():
		}
	}()
	return limited, func() { cancel(context.Canceled) }
}

func limitTimedOut(parent, limited context.Context) bool {
	return parent.Err() == nil && limited.Err() != nil &&
		errors.Is(context.Cause(limited), context.DeadlineExceeded)
}

func limitText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	}
	return fmt.Sprintf("%d seconds", int(d/time.Second))
}
