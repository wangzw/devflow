package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

func (m *module) migrateReads(ctx context.Context) error {
	return dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		offered, ok, err := readNotifyReadsUpgradeMarker(tx)
		if err != nil {
			return fmt.Errorf("notify: read notify reads upgrade marker: %w", err)
		}
		if !ok {
			return nil
		}
		if m.session == nil {
			return fmt.Errorf("notify: migrate notify reads: session service is unavailable")
		}
		sessions, err := m.session.All(tx)
		if err != nil {
			return fmt.Errorf("notify: list sessions for notify reads migration: %w", err)
		}
		for _, s := range sessions {
			if err := tx.Exec(
				`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, 0, ?, NULL)
				ON CONFLICT(session_id) DO UPDATE SET offered = MAX(notify_reads.offered, excluded.offered)`,
				int64(s.ID), offered,
			).Error; err != nil {
				return fmt.Errorf("notify: backfill notify reads for session %d: %w", s.ID, err)
			}
		}
		result := tx.Exec(`DELETE FROM notify_reads WHERE session_id = 0`)
		if result.Error != nil {
			return fmt.Errorf("notify: delete notify reads upgrade marker: %w", result.Error)
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("notify: delete notify reads upgrade marker: deleted %d rows, want 1", result.RowsAffected)
		}
		return nil
	})
}

func readNotifyReadsUpgradeMarker(tx *gorm.DB) (int64, bool, error) {
	var offered int64
	err := tx.Raw(`SELECT offered FROM notify_reads WHERE session_id = 0`).Row().Scan(&offered)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return offered, true, nil
}
