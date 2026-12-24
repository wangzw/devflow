package notify

import (
	"context"
	"log/slog"
	"time"

	"github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

// writtenEvent is one parsed event of a Written page that should be recorded
// and delivered.
type writtenEvent struct {
	number    int64
	createdAt time.Time
}

// writtenSubscription returns the Written closure for one subscription. It
// records the written events on the subscription before writing delivered_at
// in a write transaction and recording delivery samples after commit.
func (m *module) writtenSubscription(st *sessionSubscriptionState, sub *openSubscription) func(context.Context, []events.Event) {
	return func(ctx context.Context, written []events.Event) {
		m.handleSubscriptionWritten(ctx, st, sub, written)
	}
}

func (m *module) handleSubscriptionWritten(ctx context.Context, st *sessionSubscriptionState,
	sub *openSubscription, written []events.Event,
) {
	logger := m.matchLogger()
	if sub.closed.Load() {
		warnWrittenAfterClose(logger, sub, written)
		return
	}
	now := m.clock.Now().UTC()
	valid := make([]writtenEvent, 0, len(written))
	seen := make(map[int64]struct{}, len(written))
	for _, e := range written {
		number, createdAt, err := parseWrittenEvent(e)
		if err != nil {
			logger.Warn("notify: skip invalid subscription written event",
				"session_id", int64(sub.id), "event_id", e.ID, "cursor", e.Cursor, "error", err)
			continue
		}
		if _, ok := seen[number]; ok {
			continue
		}
		seen[number] = struct{}{}
		valid = append(valid, writtenEvent{number: number, createdAt: createdAt})
	}
	if len(valid) == 0 {
		return
	}

	st.mu.Lock()
	if sub.closed.Load() {
		st.mu.Unlock()
		warnWrittenAfterClose(logger, sub, written)
		return
	}
	for _, entry := range valid {
		m.recordWrittenLocked(st, sub, entry.number, now, entry.createdAt)
	}
	beforeWriteTx := sub.beforeWriteTx
	st.mu.Unlock()
	m.flushSubscriptionWakeEvents(st)

	if beforeWriteTx != nil {
		beforeWriteTx()
	}

	numbers := make([]int64, 0, len(valid))
	for _, entry := range valid {
		numbers = append(numbers, entry.number)
	}
	var samples []deliverySample
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		var writeErr error
		samples, writeErr = m.writeFirstDelivery(tx, sub.id, numbers, now, deliveryChannelSubscription)
		return writeErr
	})
	if err != nil {
		logger.Warn("notify: write subscription delivery failed",
			"session_id", int64(sub.id), "numbers", numbers, "error", err)
		return
	}
	m.recordDeliverySamples(samples)
}

func warnWrittenAfterClose(logger *slog.Logger, sub *openSubscription, written []events.Event) {
	attrs := []any{"session_id", int64(sub.id), "events", len(written)}
	if len(written) > 0 {
		attrs = append(attrs, "event_id", written[0].ID, "cursor", written[0].Cursor)
	}
	logger.Warn("notify: subscription written report ignored after close", attrs...)
}
