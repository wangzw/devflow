package external

import (
	"context"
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
