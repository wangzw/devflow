package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

const (
	shelvedRetryWorkerName = "notify-shelved-retry"
	shelvedRetryEvery      = time.Hour
	shelvedDropAfter       = 7 * 24 * time.Hour
)

type shelvedSource interface {
	resolveChange(tx *gorm.DB, seq int64) (nextChange, bool, error)
}

type ledgerShelvedSource struct {
	svc ledger.Service
}

func (s ledgerShelvedSource) resolveChange(tx *gorm.DB, seq int64) (nextChange, bool, error) {
	changes, err := s.svc.Changes(tx, seq-1, 1)
	if err != nil {
		return nextChange{}, false, err
	}
	if len(changes) == 0 {
		return nextChange{}, false, nil
	}
	c := changes[0]
	return nextChange{
		key:    changeKey{stream: streamLedger, seq: c.Seq},
		at:     c.At,
		ledger: c,
	}, true, nil
}

type externalShelvedSource struct {
	svc external.Service
}

func (s externalShelvedSource) resolveChange(tx *gorm.DB, seq int64) (nextChange, bool, error) {
	changes, err := s.svc.Changes(tx, seq-1, 1)
	if err != nil {
		return nextChange{}, false, err
	}
	if len(changes) == 0 {
		return nextChange{}, false, nil
	}
	c := changes[0]
	return nextChange{
		key:      changeKey{stream: streamExternal, seq: c.Seq},
		at:       c.At,
		external: c,
	}, true, nil
}

func (p *processor) registerShelvedSource(stream string, source shelvedSource) {
	if p.sources == nil {
		p.sources = make(map[string]shelvedSource)
	}
	p.sources[stream] = source
}

func resolveShelvedChange(source shelvedSource, tx *gorm.DB, stream string, seq int64) (nextChange, error) {
	next, ok, err := source.resolveChange(tx, seq)
	if err != nil {
		return nextChange{}, fmt.Errorf("notify: resolve %s change %d: %w", stream, seq, err)
	}
	if !ok || next.key.seq != seq {
		return nextChange{}, fmt.Errorf("notify: %s change %d not found", stream, seq)
	}
	if next.key.stream != stream {
		return nextChange{}, fmt.Errorf("notify: %s change %d resolved with stream %q", stream, seq, next.key.stream)
	}
	return next, nil
}

func (p *processor) runShelvedRetries(ctx context.Context) error {
	p.execMu.Lock()
	defer p.execMu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	rows, err := p.listShelved(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	var firstErr error
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil
		}
		if err := p.retryShelvedRow(ctx, row); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (p *processor) listShelved(ctx context.Context) ([]ShelvedChange, error) {
	var rows []ShelvedChange
	err := dbtx.Read(ctx, p.m.db, func(tx *gorm.DB) error {
		var err error
		rows, err = listShelvedForRetry(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (p *processor) retryShelvedRow(ctx context.Context, row ShelvedChange) error {
	source, ok := p.sources[row.Source]
	if !ok {
		if !shelvedExpired(p.m.clock.Now(), row.FirstFailedAt) {
			return nil
		}
		return p.dropShelved(ctx, row, row.LastError)
	}
	err := p.retryApplyShelved(ctx, row, source)
	if err == nil {
		p.logShelvedRestored(row)
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	now := p.m.clock.Now()
	lastError := conciseFailure(err.Error())
	if shelvedExpired(now, row.FirstFailedAt) {
		return p.dropShelved(ctx, row, lastError)
	}
	return dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		return updateShelvedFailure(tx, row.Source, row.Seq, lastError, now)
	})
}

func (p *processor) retryApplyShelved(ctx context.Context, row ShelvedChange, source shelvedSource) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New(panicMessage(r))
		}
	}()
	return dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		next, err := resolveShelvedChange(source, tx, row.Source, row.Seq)
		if err != nil {
			return err
		}
		if err := p.handleChange(tx, next); err != nil {
			return err
		}
		return deleteShelved(tx, row.Source, row.Seq)
	})
}

func (p *processor) dropShelved(ctx context.Context, row ShelvedChange, lastError string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		return deleteShelved(tx, row.Source, row.Seq)
	})
	if err != nil {
		return err
	}
	p.logShelvedDrop(row, lastError)
	return nil
}

func (p *processor) shelvedLogger() *slog.Logger {
	logger := p.m.logger
	if logger == nil {
		logger = slog.Default()
	}
	return logger
}

func (p *processor) logShelved(next nextChange, project external.ProjectID, lastError string) {
	p.shelvedLogger().Error("notify: shelved change",
		"stream", next.key.stream,
		"seq", next.key.seq,
		"project", int64(project),
		"error", lastError)
}

func (p *processor) logShelvedRestored(row ShelvedChange) {
	p.shelvedLogger().Info("notify: restored shelved change",
		"stream", row.Source,
		"seq", row.Seq,
		"project", int64(row.Project))
}

func (p *processor) logShelvedDrop(row ShelvedChange, lastError string) {
	p.shelvedLogger().Error("notify: dropped shelved change after 7 days",
		"stream", row.Source,
		"seq", row.Seq,
		"project", int64(row.Project),
		"error", lastError)
}

func shelvedExpired(now, firstFailedAt time.Time) bool {
	return now.Sub(firstFailedAt) >= shelvedDropAfter
}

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

// Published notifies the module that a caller committed new notifications.
func (m *module) Published() {
	publishedHook()
	if m == nil || m.wake == nil {
		return
	}
	m.wake.signal()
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
		FROM notify_shelved`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].FirstFailedAt.Equal(rows[j].FirstFailedAt) {
			return rows[i].FirstFailedAt.Before(rows[j].FirstFailedAt)
		}
		left, right := retryStreamRank(rows[i].Stream), retryStreamRank(rows[j].Stream)
		if left != right {
			return left < right
		}
		return rows[i].Seq < rows[j].Seq
	})
	return convertShelvedRows(rows), nil
}

func retryStreamRank(stream string) int {
	switch stream {
	case streamLedger:
		return 0
	case streamExternal:
		return 1
	case streamTrain:
		return 2
	default:
		return 3
	}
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

func (p *processor) shelveChange(ctx context.Context, next nextChange, lastError string, firstFailedAt, at time.Time) (external.ProjectID, error) {
	var project external.ProjectID
	err := dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		project = p.shelvedProject(tx, next)
		if err := insertShelved(tx, ShelvedChange{
			Project:       project,
			Source:        next.key.stream,
			Seq:           next.key.seq,
			Attempts:      1,
			LastError:     lastError,
			FirstFailedAt: firstFailedAt,
			LastFailedAt:  at,
		}); err != nil {
			return err
		}
		return writePosition(tx, next.key.stream, next.key.seq)
	})
	return project, err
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
	case streamTrain:
		return projectOf(next.train)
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
