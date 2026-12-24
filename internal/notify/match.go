package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/changelog/eventsource"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

// dataRecipients decodes the internal session ids recorded in a notification
// stream entry's data.
func dataRecipients(data json.RawMessage) ([]int64, error) {
	var payload struct {
		Recipients *[]int64 `json:"recipients"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload.Recipients == nil {
		return nil, fmt.Errorf("notify: event data has no recipients")
	}
	return *payload.Recipients, nil
}

// eventID returns a notification's stable event id: its number and the saved
// created_at in UTC Unix nanoseconds.
func eventID(number int64, createdAt time.Time) string {
	return strconv.FormatInt(number, 10) + "-" + strconv.FormatInt(createdAt.UTC().UnixNano(), 10)
}

func (m *module) matchLogger() *slog.Logger {
	if m.logger != nil {
		return m.logger
	}
	return slog.Default()
}

func (m *module) logMatchError(position int64, err error) {
	m.matchLogger().Error("notify: match notification event failed", "position", position, "error", err)
}

// matchEntry filters one notification stream entry for a subscription and
// renders it for delivery. Malformed recipient data is logged and skipped;
// a notification row removed by retention is skipped silently; any other read
// or render error is logged and returned so the source retries it.
func (m *module) matchEntry(ctx context.Context, sid session.SessionID, key string,
	displaced <-chan struct{}, closed func() bool, e changelog.Entry,
) (eventsource.Item, bool, error) {
	if closed != nil && closed() {
		return eventsource.Item{}, false, nil
	}
	if displaced != nil {
		select {
		case <-displaced:
			return eventsource.Item{}, false, nil
		default:
		}
	}

	recipients, err := dataRecipients(e.Data)
	if err != nil {
		m.logMatchError(e.Position, err)
		return eventsource.Item{}, false, nil
	}
	if !slices.Contains(recipients, int64(sid)) {
		return eventsource.Item{}, false, nil
	}

	var (
		item  eventsource.Item
		found bool
	)
	err = dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		var rows []pageRow
		if queryErr := tx.Raw(
			`SELECT n.number, n.item_id, n.event, n.at, n.text, n.data, n.created_at FROM notifications n WHERE n.number = ?`,
			e.Position,
		).Scan(&rows).Error; queryErr != nil {
			return queryErr
		}
		if len(rows) == 0 {
			return nil
		}
		notifications, renderErr := m.renderRows(tx, rows)
		if renderErr != nil {
			return renderErr
		}
		payload, trimErr := trimEventPayload(notifications[0])
		if trimErr != nil {
			return trimErr
		}
		found = true
		item = eventsource.Item{
			ID:      eventID(rows[0].Number, rows[0].CreatedAt),
			Payload: payload,
		}
		return nil
	})
	if err != nil {
		m.logMatchError(e.Position, err)
		return eventsource.Item{}, false, err
	}
	if !found {
		return eventsource.Item{}, false, nil
	}
	return item, true, nil
}
