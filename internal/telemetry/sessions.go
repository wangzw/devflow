package telemetry

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

type service struct{}

var _ Service = service{}

func newService() Service {
	return service{}
}

// LastReceived returns the last time written telemetry was received for each
// session in sessions, read only from telemetry_sessions. Sessions without a
// row are absent, an empty input returns an empty map, and a query failure
// returns an error.
func (service) LastReceived(tx *gorm.DB, sessions []session.SessionID) (map[session.SessionID]time.Time, error) {
	received := make(map[session.SessionID]time.Time, len(sessions))
	if len(sessions) == 0 {
		return received, nil
	}
	rawIDs := make([]int64, 0, len(sessions))
	seen := make(map[session.SessionID]struct{}, len(sessions))
	for _, id := range sessions {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
	}
	rows := make([]telemetrySessionRow, 0, len(rawIDs))
	if err := tx.Table("telemetry_sessions").Where("session_id IN ?", rawIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading last received times: %w", err)
	}
	for _, row := range rows {
		received[row.SessionID] = normalizeTime(row.LastReceivedAt)
	}
	return received, nil
}
