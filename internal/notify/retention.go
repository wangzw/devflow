package notify

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	retentionWorkerName = "notify-retention"
	retentionEvery      = time.Hour
)

func newRetention(m *module) *worker.Loop {
	return newRetentionLoop(m.clock, m.deleteExpired)
}

func newRetentionLoop(clk clock.Clock, run func(context.Context) error) *worker.Loop {
	return worker.New(clk, worker.Options{
		Name:  retentionWorkerName,
		Every: retentionEvery,
	}, run)
}

func (m *module) deleteExpired(ctx context.Context) error {
	cutoff := m.clock.Now().UTC().Add(-m.retention)
	return dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		return tx.Exec("DELETE FROM notifications WHERE created_at <= ?", cutoff).Error
	})
}
