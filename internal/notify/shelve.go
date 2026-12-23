package notify

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type shelvedRow struct {
	ProjectID     int64     `gorm:"column:project_id"`
	Stream        string    `gorm:"column:stream"`
	Seq           int64     `gorm:"column:seq"`
	Attempts      int       `gorm:"column:attempts"`
	LastError     string    `gorm:"column:last_error"`
	FirstFailedAt time.Time `gorm:"column:first_failed_at"`
	LastFailedAt  time.Time `gorm:"column:last_failed_at"`
}

var publishedHook = func() {}

// Published is a no-op placeholder until post-commit wake signals are implemented.
func (m *module) Published() {
	publishedHook()
}

// Shelved returns every shelved change in the caller's transaction, ordered by
// project, source, and sequence.
func (m *module) Shelved(tx *gorm.DB) ([]ShelvedChange, error) {
	return readShelved(tx)
}

func readShelved(tx *gorm.DB) ([]ShelvedChange, error) {
	var rows []shelvedRow
	if err := tx.Raw(`SELECT project_id, stream, seq, attempts, last_error, first_failed_at, last_failed_at
		FROM notify_shelved
		ORDER BY project_id ASC, stream ASC, seq ASC`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return convertShelvedRows(rows), nil
}

func listShelvedForRetry(tx *gorm.DB) ([]ShelvedChange, error) {
	var rows []shelvedRow
	if err := tx.Raw(`SELECT project_id, stream, seq, attempts, last_error, first_failed_at, last_failed_at
		FROM notify_shelved
		ORDER BY stream ASC, seq ASC`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return convertShelvedRows(rows), nil
}

func claimShelved(tx *gorm.DB, stream string, seq int64) (ShelvedChange, bool, error) {
	var rows []shelvedRow
	if err := tx.Raw(`SELECT project_id, stream, seq, attempts, last_error, first_failed_at, last_failed_at
		FROM notify_shelved
		WHERE stream = ? AND seq = ?
		LIMIT 1`, stream, seq).Scan(&rows).Error; err != nil {
		return ShelvedChange{}, false, err
	}
	if len(rows) == 0 {
		return ShelvedChange{}, false, nil
	}
	return convertShelvedRows(rows)[0], true, nil
}

func insertShelved(tx *gorm.DB, change ShelvedChange) error {
	return tx.Exec(`INSERT INTO notify_shelved
		(stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		change.Source, change.Seq, change.Project, change.Attempts, change.LastError,
		change.FirstFailedAt, change.LastFailedAt).Error
}

func updateShelvedFailure(tx *gorm.DB, stream string, seq int64, lastError string, lastFailedAt time.Time) error {
	return tx.Exec(`UPDATE notify_shelved
		SET attempts = attempts + 1, last_error = ?, last_failed_at = ?
		WHERE stream = ? AND seq = ?`,
		lastError, lastFailedAt, stream, seq).Error
}

func deleteShelved(tx *gorm.DB, stream string, seq int64) error {
	return tx.Exec(`DELETE FROM notify_shelved WHERE stream = ? AND seq = ?`, stream, seq).Error
}

func conciseFailure(message string) string {
	return strings.TrimSpace(message)
}

func (p *processor) shelveChange(ctx context.Context, next nextChange, lastError string, at time.Time) error {
	return dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		if err := insertShelved(tx, ShelvedChange{
			Project:       p.shelvedProject(tx, next),
			Source:        next.key.stream,
			Seq:           next.key.seq,
			Attempts:      1,
			LastError:     lastError,
			FirstFailedAt: at,
			LastFailedAt:  at,
		}); err != nil {
			return err
		}
		return writePosition(tx, next.key.stream, next.key.seq)
	})
}

func (p *processor) shelvedProject(tx *gorm.DB, next nextChange) external.ProjectID {
	switch next.key.stream {
	case streamLedger:
		item, err := p.m.ledger.Get(tx, next.ledger.Item)
		if err != nil {
			return 0
		}
		return item.Project
	case streamExternal:
		return next.external.ProjectID
	default:
		return 0
	}
}

func convertShelvedRows(rows []shelvedRow) []ShelvedChange {
	out := make([]ShelvedChange, 0, len(rows))
	for _, row := range rows {
		out = append(out, ShelvedChange{
			Project:       external.ProjectID(row.ProjectID),
			Source:        row.Stream,
			Seq:           row.Seq,
			Attempts:      row.Attempts,
			LastError:     row.LastError,
			FirstFailedAt: row.FirstFailedAt,
			LastFailedAt:  row.LastFailedAt,
		})
	}
	return out
}
