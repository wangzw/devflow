package ledger

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type metricRowResult struct {
	metric Metric
	rowid  int64
}

// Metrics returns the metrics matching f ordered by At and then insertion
// order.
func (s *service) Metrics(tx *gorm.DB, f Filter) ([]Metric, error) {
	empty, err := validateTimeRange(f.From, f.To)
	if err != nil {
		return nil, err
	}
	if empty {
		return []Metric{}, nil
	}
	if len(f.Items) == 0 {
		rows, loadErr := loadMetricsChunk(tx, f, nil)
		if loadErr != nil {
			return nil, loadErr
		}
		return metricValues(rows), nil
	}
	var rows []metricRowResult
	err = forEachIDChunk(f.Items, func(chunk []ItemID) error {
		chunkRows, loadErr := loadMetricsChunk(tx, f, loadInt64Items(chunk))
		if loadErr != nil {
			return loadErr
		}
		rows = append(rows, chunkRows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ai, aj := rows[i].metric.At, rows[j].metric.At
		if !ai.Equal(aj) {
			return ai.Before(aj)
		}
		return rows[i].rowid < rows[j].rowid
	})
	return metricValues(rows), nil
}

func metricValues(rows []metricRowResult) []Metric {
	out := make([]Metric, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.metric)
	}
	return out
}

func loadMetricsChunk(tx *gorm.DB, f Filter, items []int64) ([]metricRowResult, error) {
	query := tx.Table("metrics").
		Select("metrics.item_id, metrics.event_id, metrics.name, metrics.value, metrics.at, COALESCE(items.kind, '') AS kind, metrics.rowid AS rowid").
		Joins("LEFT JOIN items ON items.id = metrics.item_id")
	if f.Project != 0 {
		query = query.Where("metrics.project_id = ?", f.Project)
	}
	if len(f.Kinds) > 0 {
		kinds := make([]string, len(f.Kinds))
		for i, kind := range f.Kinds {
			kinds[i] = string(kind)
		}
		query = query.Where("items.kind IN ?", kinds)
	}
	if f.Item != 0 {
		query = query.Where("metrics.item_id = ?", f.Item)
	}
	if items != nil {
		query = query.Where("metrics.item_id IN ?", items)
	}
	if !f.Since.IsZero() {
		query = query.Where("metrics.at >= ?", f.Since.UTC())
	}
	if !f.From.IsZero() {
		query = query.Where("metrics.at >= ? AND metrics.at < ?", f.From.UTC(), f.To.UTC())
	}
	if f.MetricName != "" {
		if strings.HasSuffix(f.MetricName, "..") {
			// Use a literal range rather than LIKE, which treats name characters as wildcards.
			lower, upper := statsPrefixRange(f.MetricName)
			query = query.Where("metrics.name >= ? AND metrics.name < ?", lower, upper)
		} else {
			query = query.Where("metrics.name = ?", f.MetricName)
		}
	}
	sqlRows, err := query.Order("metrics.at ASC, metrics.rowid ASC").Rows()
	if err != nil {
		return nil, fmt.Errorf("ledger: loading metrics: %w", err)
	}
	defer func() { _ = sqlRows.Close() }()
	out := make([]metricRowResult, 0)
	for sqlRows.Next() {
		var (
			itemID, eventID sql.NullInt64
			kind            string
			name            string
			value           float64
			at              time.Time
			rowid           int64
		)
		if err := sqlRows.Scan(&itemID, &eventID, &name, &value, &at, &kind, &rowid); err != nil {
			return nil, fmt.Errorf("ledger: loading metrics: %w", err)
		}
		metric := Metric{
			Kind:  Kind(kind),
			Name:  name,
			Value: value,
			At:    at.UTC(),
		}
		if itemID.Valid {
			metric.Item = ItemID(itemID.Int64)
		}
		if eventID.Valid {
			metric.Event = EventID(eventID.Int64)
		}
		out = append(out, metricRowResult{metric: metric, rowid: rowid})
	}
	if err := sqlRows.Err(); err != nil {
		return nil, fmt.Errorf("ledger: loading metrics: %w", err)
	}
	return out, nil
}

// Usual returns the median and count of recorded durations in the project from
// from to any of to. An empty to takes every duration leaving from except
// withdrawals.
func (s *service) Usual(tx *gorm.DB, project external.ProjectID, kind Kind, from Event, to []Event) (time.Duration, int, error) {
	sqlQuery := "SELECT metrics.value FROM metrics JOIN items ON items.id = metrics.item_id " +
		"WHERE metrics.project_id = ? AND items.kind = ?"
	args := []any{int64(project), string(kind)}
	if len(to) > 0 {
		names := make([]string, 0, len(to))
		seen := make(map[string]bool, len(to))
		for _, event := range to {
			name := string(from) + ".." + string(event)
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
		sqlQuery += " AND metrics.name IN (" + loadPlaceholders(len(names)) + ")"
		for _, name := range names {
			args = append(args, name)
		}
	} else {
		prefix := string(from) + ".."
		lower, upper := statsPrefixRange(prefix)
		sqlQuery += " AND metrics.name >= ? AND metrics.name < ? AND metrics.name <> ?"
		args = append(args, lower, upper, prefix+string(EventWithdrawn))
	}
	rows, err := tx.Raw(sqlQuery, args...).Rows()
	if err != nil {
		return 0, 0, fmt.Errorf("ledger: loading durations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var durations []time.Duration
	for rows.Next() {
		var value float64
		if err := rows.Scan(&value); err != nil {
			return 0, 0, fmt.Errorf("ledger: loading durations: %w", err)
		}
		durations = append(durations, time.Duration(math.Round(value*float64(time.Second))))
	}
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("ledger: loading durations: %w", err)
	}
	return median(durations), len(durations), nil
}

func statsPrefixRange(prefix string) (string, string) {
	return prefix, prefix[:len(prefix)-1] + "/"
}

// UsualCI returns the median and count of target branch CI durations recorded
// for the project.
func (s *service) UsualCI(tx *gorm.DB, project external.ProjectID) (time.Duration, int, error) {
	var rows []metricRow
	err := tx.Select("value").
		Where("project_id = ? AND name = ?", project, "target-ci").
		Find(&rows).Error
	if err != nil {
		return 0, 0, fmt.Errorf("ledger: loading target CI durations: %w", err)
	}
	durations := make([]time.Duration, len(rows))
	for i, row := range rows {
		durations[i] = time.Duration(math.Round(row.Value * float64(time.Second)))
	}
	return median(durations), len(durations), nil
}

// RegisteredBranches returns the branches registered by starting work or
// boarding in the project, ordered by event ID.
func (s *service) RegisteredBranches(tx *gorm.DB, project external.ProjectID) ([]RegisteredBranch, error) {
	var rows []eventRow
	err := tx.Table("events").
		Select("events.id, events.item_id, events.event, events.branch").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL AND events.branch <> '' AND events.event IN ?",
			project, []string{string(EventStarted), string(EventBoarded)}).
		Order("events.id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ledger: loading registered branches: %w", err)
	}
	out := make([]RegisteredBranch, 0, len(rows))
	for _, row := range rows {
		use := UseWork
		if row.Event == EventBoarded {
			use = UseSegment
		}
		out = append(out, RegisteredBranch{
			Item:   row.ItemID,
			Event:  row.ID,
			Branch: row.Branch,
			Use:    use,
		})
	}
	return out, nil
}

// LastRecorded returns the latest time the session recorded a change, a
// decision, or the start or end of a wait. Waits ended by the service have no
// ending session and count under no session. It returns the zero time when the
// session recorded none of them.
func (s *service) LastRecorded(tx *gorm.DB, id session.SessionID) (time.Time, error) {
	var latest time.Time
	// Order by at DESC rather than MAX: SQLite's MAX drops the column type and scanning a time fails.
	var changes []changeRow
	err := tx.Select("at").Where(`"by" = ?`, id).Order("at DESC").Limit(1).Find(&changes).Error
	if err != nil {
		return time.Time{}, fmt.Errorf("ledger: loading last change: %w", err)
	}
	if len(changes) > 0 {
		latest = changes[0].At
	}
	var decisions []decisionRow
	err = tx.Select("at").Where(`"by" = ?`, id).Order("at DESC").Limit(1).Find(&decisions).Error
	if err != nil {
		return time.Time{}, fmt.Errorf("ledger: loading last decision: %w", err)
	}
	if len(decisions) > 0 && decisions[0].At.After(latest) {
		latest = decisions[0].At
	}
	var waitStarts []waitRow
	err = tx.Select("started_at").Where("started_by = ?", id).Order("started_at DESC").Limit(1).Find(&waitStarts).Error
	if err != nil {
		return time.Time{}, fmt.Errorf("ledger: loading last wait start: %w", err)
	}
	if len(waitStarts) > 0 && waitStarts[0].StartedAt.After(latest) {
		latest = waitStarts[0].StartedAt
	}
	var waitEnds []waitRow
	err = tx.Select("ended_at").Where("ended_by = ?", id).Order("ended_at DESC").Limit(1).Find(&waitEnds).Error
	if err != nil {
		return time.Time{}, fmt.Errorf("ledger: loading last wait end: %w", err)
	}
	if len(waitEnds) > 0 && waitEnds[0].EndedAt != nil && waitEnds[0].EndedAt.After(latest) {
		latest = *waitEnds[0].EndedAt
	}
	if latest.IsZero() {
		return time.Time{}, nil
	}
	return latest.UTC(), nil
}
