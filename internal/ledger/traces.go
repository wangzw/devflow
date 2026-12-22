package ledger

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"
)

const originsFromPosition = "origins-from"

const (
	traceDetailNotTraced       = "not traced yet"
	traceDetailFixUnknown      = "fix commits not known yet"
	traceDetailTimeout         = "timed out (30 seconds)"
	traceDetailTimeoutThrice   = "timed out 3 times"
	traceDetailNoLines         = "no changed or deleted lines"
	traceDetailAllSelf         = "all changed lines were written by this unit"
	traceDetailBoardingDeleted = "fix commits unknown: boarding deleted"
)

func traceEligible(item itemRow, originsFrom ItemID) bool {
	if item.Kind != KindUnit {
		return false
	}
	if item.Issue == nil || *item.Issue <= 0 {
		return false
	}
	return item.ID > originsFrom
}

func loadSegmentCommits(tx *gorm.DB, eventID EventID) ([]string, error) {
	var rows []segmentCommitRow
	if err := tx.Select(`event_id, "commit"`).Where("event_id = ?", eventID).
		Order(`"commit" ASC`).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading segment commits for event %d: %w", eventID, err)
	}
	commits := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Commit == "" {
			continue
		}
		commits = append(commits, row.Commit)
	}
	return commits, nil
}

func normalizeTraceCommits(commits []string) []string {
	seen := make(map[string]bool, len(commits))
	out := make([]string, 0, len(commits))
	for _, commit := range commits {
		if commit == "" || seen[commit] {
			continue
		}
		seen[commit] = true
		out = append(out, commit)
	}
	sort.Strings(out)
	return out
}

func insertOriginTraceFixes(tx *gorm.DB, rows []originTraceFixRow) error {
	return insertOriginTraceRows(tx, rows)
}

func insertOriginTraceLines(tx *gorm.DB, rows []originTraceLineRow) error {
	return insertOriginTraceRows(tx, rows)
}

func insertOriginTraceRows[T any](tx *gorm.DB, rows []T) error {
	const batchSize = 100
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		batch := rows[start:end]
		if err := tx.Create(&batch).Error; err != nil {
			return err
		}
	}
	return nil
}

func insertOriginTrace(tx *gorm.DB, eventID EventID, item ItemID, commits []string) error {
	normalized := normalizeTraceCommits(commits)
	detail := traceDetailFixUnknown
	if len(normalized) > 0 {
		detail = traceDetailNotTraced
	}
	trace := originTraceRow{
		EventID: eventID,
		ItemID:  item,
		State:   TracePending,
		Detail:  detail,
	}
	if err := tx.Create(&trace).Error; err != nil {
		return fmt.Errorf("ledger: creating origin trace for event %d: %w", eventID, err)
	}
	if len(normalized) == 0 {
		return nil
	}
	rows := make([]originTraceFixRow, len(normalized))
	for i, commit := range normalized {
		rows[i] = originTraceFixRow{
			EventID:   eventID,
			FixCommit: commit,
			State:     TraceFixUntried,
		}
	}
	if err := insertOriginTraceFixes(tx, rows); err != nil {
		return fmt.Errorf("ledger: creating origin trace fixes for event %d: %w", eventID, err)
	}
	return nil
}

func addOriginTraceFixes(tx *gorm.DB, eventID EventID, commits []string) (bool, error) {
	normalized := normalizeTraceCommits(commits)
	if len(normalized) == 0 {
		return false, nil
	}
	var traces []originTraceRow
	if err := tx.Where("event_id = ?", eventID).Limit(1).Find(&traces).Error; err != nil {
		return false, fmt.Errorf("ledger: loading origin trace for event %d: %w", eventID, err)
	}
	if len(traces) == 0 || traces[0].State != TracePending {
		return false, nil
	}
	var existing int64
	if err := tx.Model(&originTraceFixRow{}).Where("event_id = ?", eventID).Count(&existing).Error; err != nil {
		return false, fmt.Errorf("ledger: counting origin trace fixes for event %d: %w", eventID, err)
	}
	if existing > 0 {
		return false, nil
	}
	rows := make([]originTraceFixRow, len(normalized))
	for i, commit := range normalized {
		rows[i] = originTraceFixRow{
			EventID:   eventID,
			FixCommit: commit,
			State:     TraceFixUntried,
		}
	}
	if err := insertOriginTraceFixes(tx, rows); err != nil {
		return false, fmt.Errorf("ledger: creating origin trace fixes for event %d: %w", eventID, err)
	}
	if err := tx.Model(&originTraceRow{}).Where("event_id = ?", eventID).
		Update("detail", traceDetailNotTraced).Error; err != nil {
		return false, fmt.Errorf("ledger: updating origin trace detail for event %d: %w", eventID, err)
	}
	return true, nil
}

func deleteOriginTrace(tx *gorm.DB, eventID EventID) error {
	if err := tx.Where("event_id = ?", eventID).Delete(&originTraceLineRow{}).Error; err != nil {
		return fmt.Errorf("ledger: deleting origin trace lines for event %d: %w", eventID, err)
	}
	if err := tx.Where("event_id = ?", eventID).Delete(&originTraceFixRow{}).Error; err != nil {
		return fmt.Errorf("ledger: deleting origin trace fixes for event %d: %w", eventID, err)
	}
	if err := tx.Where("event_id = ?", eventID).Delete(&originTraceRow{}).Error; err != nil {
		return fmt.Errorf("ledger: deleting origin trace for event %d: %w", eventID, err)
	}
	return nil
}

func rebuildOriginTrace(tx *gorm.DB, item itemRow, eventID EventID, originsFrom ItemID, commits []string) error {
	if err := deleteOriginTrace(tx, eventID); err != nil {
		return err
	}
	if !traceEligible(item, originsFrom) {
		return nil
	}
	return insertOriginTrace(tx, eventID, item.ID, commits)
}

func (s *service) OriginsFrom(tx *gorm.DB) (ItemID, error) {
	return readOriginsFrom(tx)
}

type traceReadRow struct {
	EventID  EventID    `gorm:"column:event_id"`
	ItemID   ItemID     `gorm:"column:item_id"`
	State    string     `gorm:"column:state"`
	Detail   string     `gorm:"column:detail"`
	TracedAt *time.Time `gorm:"column:traced_at"`
	Position int        `gorm:"column:position"`
}

type traceLatestLandingRow struct {
	ID       EventID `gorm:"column:id"`
	ItemID   ItemID  `gorm:"column:item_id"`
	Position int     `gorm:"column:position"`
}

func (s *service) Traces(tx *gorm.DB, ids []ItemID) (map[ItemID][]OriginTrace, error) {
	out := make(map[ItemID][]OriginTrace)
	if len(ids) == 0 {
		return out, nil
	}
	unique := loadUniqueIDs(ids)
	var rows []traceReadRow
	if err := forEachIDChunk(unique, func(chunk []ItemID) error {
		var chunkRows []traceReadRow
		if err := tx.Raw(`
		SELECT ot.event_id AS event_id, ot.item_id AS item_id, ot.state AS state,
		       ot.detail AS detail, ot.traced_at AS traced_at, e.position AS position
		FROM origin_traces AS ot
		JOIN events AS e ON e.id = ot.event_id
		WHERE ot.item_id IN ? AND e.deleted_at IS NULL
		ORDER BY ot.item_id ASC, e.position ASC, ot.event_id ASC
	`, loadInt64Items(chunk)).Scan(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading origin traces: %w", err)
		}
		rows = append(rows, chunkRows...)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}

	var latestRows []traceLatestLandingRow
	if err := forEachIDChunk(unique, func(chunk []ItemID) error {
		var chunkRows []traceLatestLandingRow
		if err := tx.Raw(`
		SELECT id AS id, item_id AS item_id, position AS position
		FROM events
		WHERE item_id IN ? AND event = ? AND deleted_at IS NULL
		ORDER BY item_id ASC, position ASC, id ASC
	`, loadInt64Items(chunk), string(EventLanded)).Scan(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading latest landings: %w", err)
		}
		latestRows = append(latestRows, chunkRows...)
		return nil
	}); err != nil {
		return nil, err
	}
	latest := make(map[ItemID]EventID, len(unique))
	latestPosition := make(map[ItemID]int, len(unique))
	for _, row := range latestRows {
		position, ok := latestPosition[row.ItemID]
		if !ok || row.Position > position {
			latest[row.ItemID] = row.ID
			latestPosition[row.ItemID] = row.Position
		}
	}

	eventIDs := make([]int64, 0, len(rows))
	itemByEvent := make(map[EventID]ItemID, len(rows))
	readyEventIDs := make([]int64, 0, len(rows))
	seenEvents := make(map[EventID]bool, len(rows))
	seenReady := make(map[EventID]bool, len(rows))
	for _, row := range rows {
		itemByEvent[row.EventID] = row.ItemID
		if !seenEvents[row.EventID] {
			seenEvents[row.EventID] = true
			eventIDs = append(eventIDs, int64(row.EventID))
		}
		if row.State == TraceReady && !seenReady[row.EventID] {
			seenReady[row.EventID] = true
			readyEventIDs = append(readyEventIDs, int64(row.EventID))
		}
	}

	var fixRows []originTraceFixRow
	if err := forEachIDChunk(eventIDs, func(chunk []int64) error {
		var rows []originTraceFixRow
		if err := tx.Where("event_id IN ?", chunk).
			Order("event_id ASC, fix_commit ASC").Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading origin trace fixes: %w", err)
		}
		fixRows = append(fixRows, rows...)
		return nil
	}); err != nil {
		return nil, err
	}
	fixesByEvent := make(map[EventID][]TraceFix, len(eventIDs))
	for _, row := range fixRows {
		fix := TraceFix{
			Commit: row.FixCommit,
			State:  row.State,
			Detail: row.Detail,
		}
		if row.TracedAt != nil {
			fix.TracedAt = row.TracedAt.UTC()
		}
		fixesByEvent[row.EventID] = append(fixesByEvent[row.EventID], fix)
	}

	linesByEvent := make(map[EventID][]TraceLine, len(readyEventIDs))
	if len(readyEventIDs) > 0 {
		var lineRows []originTraceLineRow
		if err := forEachIDChunk(readyEventIDs, func(chunk []int64) error {
			var rows []originTraceLineRow
			if err := tx.Where("event_id IN ?", chunk).
				Order(`event_id ASC, fix_commit ASC, "commit" ASC`).Find(&rows).Error; err != nil {
				return fmt.Errorf("ledger: loading origin trace lines: %w", err)
			}
			lineRows = append(lineRows, rows...)
			return nil
		}); err != nil {
			return nil, err
		}
		for _, row := range lineRows {
			if row.OriginItemID != nil && *row.OriginItemID == itemByEvent[row.EventID] {
				continue
			}
			line := TraceLine{
				Fix:    row.FixCommit,
				Commit: row.Commit,
				Unit:   loadItemIDValue(row.OriginItemID),
				Lines:  row.Lines,
			}
			linesByEvent[row.EventID] = append(linesByEvent[row.EventID], line)
		}
	}

	for _, row := range rows {
		trace := OriginTrace{
			Event:   row.EventID,
			Item:    row.ItemID,
			Current: latest[row.ItemID] == row.EventID,
			State:   row.State,
			Detail:  row.Detail,
			Fixes:   fixesByEvent[row.EventID],
			Lines:   []TraceLine{},
		}
		if row.TracedAt != nil {
			trace.TracedAt = row.TracedAt.UTC()
		}
		if trace.Fixes == nil {
			trace.Fixes = []TraceFix{}
		}
		if row.State == TraceReady {
			if lines := linesByEvent[row.EventID]; lines != nil {
				trace.Lines = lines
			}
		}
		out[row.ItemID] = append(out[row.ItemID], trace)
	}
	return out, nil
}
