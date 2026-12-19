package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

type service struct {
	db        *gorm.DB
	clk       clock.Clock
	retention time.Duration
	logger    *slog.Logger
}

var _ Service = service{}

func newService() Service {
	return service{}
}

func (s service) now() time.Time {
	if s.clk != nil {
		return normalizeTime(s.clk.Now())
	}
	return normalizeTime(clock.Real().Now())
}

func (s service) retentionPeriod() time.Duration {
	if s.retention <= 0 {
		return DefaultRetention
	}
	return s.retention
}

func (s service) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// RawSince returns the later of now minus retention and the stored cleanup
// watermark, reading the watermark in its own read-only transaction. Reading
// fails soft to now minus retention.
func (s service) RawSince() time.Time {
	base := s.now().Add(-s.retentionPeriod())
	var rawSince time.Time
	err := dbtx.Read(context.Background(), s.db, func(tx *gorm.DB) error {
		var readErr error
		rawSince, readErr = s.RawSinceTx(tx)
		return readErr
	})
	if err != nil {
		s.log().Warn("telemetry cleanup watermark read failed", "error", err)
		return base
	}
	return rawSince
}

// RawSinceTx returns the later of now minus retention and the stored cleanup
// watermark, reading the watermark in tx.
func (s service) RawSinceTx(tx *gorm.DB) (time.Time, error) {
	return s.rawSinceWithin(tx)
}

func uniqueSessionIDs(sessions []session.SessionID) []int64 {
	rawIDs := make([]int64, 0, len(sessions))
	seen := make(map[session.SessionID]struct{}, len(sessions))
	for _, id := range sessions {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
	}
	return rawIDs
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
	rawIDs := uniqueSessionIDs(sessions)
	rows := make([]telemetrySessionRow, 0, len(rawIDs))
	if err := tx.Table("telemetry_sessions").Where("session_id IN ?", rawIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading last received times: %w", err)
	}
	for _, row := range rows {
		received[row.SessionID] = normalizeTime(row.LastReceivedAt)
	}
	return received, nil
}
