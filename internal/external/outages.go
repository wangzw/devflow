package external

import (
	"database/sql"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
)

const outageFailureThreshold = 3

type outageRecord struct {
	Source    string         `gorm:"column:source"`
	Detail    string         `gorm:"column:detail"`
	StartedAt string         `gorm:"column:started_at"`
	EndedAt   sql.NullString `gorm:"column:ended_at"`
}

func (m *module) clearReads(tx *gorm.DB) error {
	return tx.Exec(
		`UPDATE external_positions SET read_at = NULL, failures = 0, first_failure_at = NULL`,
	).Error
}

func (m *module) sourceRead(tx *gorm.DB, id ProjectID, s Source, startedAt time.Time) error {
	now := m.clock.Now()
	if err := withdrawFutureTimes(tx, id, s, now); err != nil {
		return err
	}
	var readAt any
	if text := timeText(startedAt); text != "" {
		readAt = text
	}
	if err := tx.Exec(
		`INSERT INTO external_positions (project_id, source, read_at, failures, first_failure_at)
		 VALUES (?, ?, ?, 0, NULL)
		 ON CONFLICT (project_id, source) DO UPDATE SET
		     read_at = excluded.read_at,
		     failures = 0,
		     first_failure_at = NULL`,
		id, string(s), readAt,
	).Error; err != nil {
		return err
	}
	return tx.Exec(
		`UPDATE external_outages SET ended_at = ?
		 WHERE project_id = ? AND source = ? AND ended_at IS NULL`,
		timeText(now), id, string(s),
	).Error
}

func (m *module) sourceFailed(tx *gorm.DB, id ProjectID, s Source, startedAt time.Time, scheduled bool, detail string) error {
	now := m.clock.Now()
	if err := withdrawFutureTimes(tx, id, s, now); err != nil {
		return err
	}
	var (
		failureCount int
		firstFailure string
	)
	if scheduled {
		var rows []struct {
			Failures     int            `gorm:"column:failures"`
			FirstFailure sql.NullString `gorm:"column:first_failure_at"`
		}
		if err := tx.Raw(
			`SELECT failures, first_failure_at FROM external_positions WHERE project_id = ? AND source = ?`,
			id, string(s),
		).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			failureCount = rows[0].Failures
			if rows[0].FirstFailure.Valid {
				firstFailure = rows[0].FirstFailure.String
			}
		}
		if failureCount <= 0 || firstFailure == "" {
			failureCount = 0
			if startedAt.After(now) {
				startedAt = now
			}
			firstFailure = timeText(startedAt)
		}
		failureCount++
		if err := tx.Exec(
			`INSERT INTO external_positions (project_id, source, failures, first_failure_at)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT (project_id, source) DO UPDATE SET
			     failures = excluded.failures,
			     first_failure_at = excluded.first_failure_at`,
			id, string(s), failureCount, firstFailure,
		).Error; err != nil {
			return err
		}
	}

	var open []struct {
		StartedAt string `gorm:"column:started_at"`
	}
	if err := tx.Raw(
		`SELECT started_at FROM external_outages
		 WHERE project_id = ? AND source = ? AND ended_at IS NULL
		 LIMIT 1`,
		id, string(s),
	).Scan(&open).Error; err != nil {
		return err
	}
	if len(open) > 0 {
		return tx.Exec(
			`UPDATE external_outages SET detail = ?
			 WHERE project_id = ? AND source = ? AND ended_at IS NULL`,
			detail, id, string(s),
		).Error
	}
	if !scheduled || failureCount < outageFailureThreshold {
		return nil
	}
	return tx.Exec(
		`INSERT INTO external_outages (project_id, source, detail, started_at)
		 VALUES (?, ?, ?, ?)`,
		id, string(s), detail, firstFailure,
	).Error
}

func withdrawFutureTimes(tx *gorm.DB, id ProjectID, s Source, now time.Time) error {
	nowText := timeText(now)
	if err := tx.Exec(
		`DELETE FROM external_outages
		 WHERE project_id = ? AND source = ? AND ended_at IS NOT NULL AND started_at > ?`,
		id, string(s), nowText,
	).Error; err != nil {
		return err
	}
	if err := tx.Exec(
		`UPDATE external_outages SET ended_at = ?
		 WHERE project_id = ? AND source = ? AND ended_at IS NOT NULL AND ended_at > ?`,
		nowText, id, string(s), nowText,
	).Error; err != nil {
		return err
	}

	var openFuture []struct {
		StartedAt string `gorm:"column:started_at"`
		Detail    string `gorm:"column:detail"`
	}
	if err := tx.Raw(
		`SELECT started_at, detail FROM external_outages
		 WHERE project_id = ? AND source = ? AND ended_at IS NULL AND started_at > ?
		 ORDER BY started_at DESC`,
		id, string(s), nowText,
	).Scan(&openFuture).Error; err != nil {
		return err
	}
	if len(openFuture) > 0 {
		survivor := openFuture[0]
		for _, row := range openFuture[1:] {
			if err := tx.Exec(
				`DELETE FROM external_outages WHERE project_id = ? AND source = ? AND started_at = ?`,
				id, string(s), row.StartedAt,
			).Error; err != nil {
				return err
			}
		}
		var atNow int
		if err := tx.Raw(
			`SELECT count(*) FROM external_outages WHERE project_id = ? AND source = ? AND started_at = ?`,
			id, string(s), nowText,
		).Scan(&atNow).Error; err != nil {
			return err
		}
		if atNow > 0 {
			if err := tx.Exec(
				`UPDATE external_outages SET detail = ?, ended_at = NULL
				 WHERE project_id = ? AND source = ? AND started_at = ?`,
				survivor.Detail, id, string(s), nowText,
			).Error; err != nil {
				return err
			}
			if err := tx.Exec(
				`DELETE FROM external_outages WHERE project_id = ? AND source = ? AND started_at = ?`,
				id, string(s), survivor.StartedAt,
			).Error; err != nil {
				return err
			}
		} else if err := tx.Exec(
			`UPDATE external_outages SET started_at = ?
			 WHERE project_id = ? AND source = ? AND started_at = ?`,
			nowText, id, string(s), survivor.StartedAt,
		).Error; err != nil {
			return err
		}
	}

	if err := tx.Exec(
		`UPDATE external_positions SET read_at = NULL
		 WHERE project_id = ? AND source = ? AND read_at IS NOT NULL AND read_at > ?`,
		id, string(s), nowText,
	).Error; err != nil {
		return err
	}
	return tx.Exec(
		`UPDATE external_positions SET first_failure_at = ?
		 WHERE project_id = ? AND source = ? AND first_failure_at IS NOT NULL AND first_failure_at > ?`,
		nowText, id, string(s), nowText,
	).Error
}

func (m *module) Outages(tx *gorm.DB, id ProjectID, since time.Time) ([]Outage, error) {
	if _, err := m.Get(tx, id); err != nil {
		return nil, err
	}
	var rows []outageRecord
	if err := tx.Raw(
		`SELECT source, detail, started_at, ended_at FROM external_outages WHERE project_id = ?`,
		id,
	).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Outage, 0, len(rows))
	for _, row := range rows {
		from, err := parseTimeText(row.StartedAt)
		if err != nil {
			return nil, err
		}
		var to time.Time
		if row.EndedAt.Valid {
			to, err = parseTimeText(row.EndedAt.String)
			if err != nil {
				return nil, err
			}
		}
		if !to.IsZero() && !to.After(since) {
			continue
		}
		out = append(out, Outage{
			Source: Source(row.Source),
			From:   from,
			To:     to,
			Detail: row.Detail,
		})
	}
	slices.SortFunc(out, func(a, b Outage) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		return strings.Compare(string(a.Source), string(b.Source))
	})
	return out, nil
}
