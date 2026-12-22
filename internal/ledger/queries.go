package ledger

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func (s *service) List(tx *gorm.DB, f Filter) ([]Item, error) {
	var rows []itemRow
	if err := listQuery(tx, f).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: listing items: %w", err)
	}
	out := make([]Item, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ordered := make([]ItemID, len(rows))
	rowMap := make(map[ItemID]itemRow, len(rows))
	for i, row := range rows {
		ordered[i] = row.ID
		rowMap[row.ID] = row
	}
	items, err := loadItemsStatusForList(tx, rowMap, ordered)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if !listMatches(item, f) {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func listQuery(tx *gorm.DB, f Filter) *gorm.DB {
	query := tx.Model(&itemRow{})
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if len(f.Kinds) > 0 {
		kinds := make([]string, len(f.Kinds))
		for i, kind := range f.Kinds {
			kinds[i] = string(kind)
		}
		query = query.Where("kind IN ?", kinds)
	}
	if f.Parent != 0 {
		query = query.Where("parent = ?", f.Parent)
	}
	if f.Item != 0 {
		query = query.Where("id = ?", f.Item)
	}
	if f.Owner != 0 {
		query = query.Where(
			"((items.kind <> ? AND items.owner = ?) OR "+
				"(items.kind = ? AND items.parent IN (SELECT u.id FROM items u WHERE u.owner = ?)))",
			string(KindWorkItem), int64(f.Owner),
			string(KindWorkItem), int64(f.Owner),
		)
	}
	if f.Assignee != 0 {
		query = query.Where(
			"((items.kind = ? AND items.assignee = ?) OR "+
				"(items.kind = ? AND items.parent IN (SELECT u.id FROM items u WHERE u.assignee = ?)))",
			string(KindUnit), int64(f.Assignee),
			string(KindWorkItem), int64(f.Assignee),
		)
	}
	if !f.EndedSince.IsZero() {
		query = query.Where(
			"EXISTS (SELECT 1 FROM events e WHERE e.item_id = items.id AND e.deleted_at IS NULL AND e.event IN ? AND e.at >= ?)",
			[]string{string(EventLanded), string(EventCompleted), string(EventWithdrawn)}, f.EndedSince.UTC(),
		)
	}
	if !f.EndedUntil.IsZero() {
		query = query.Where(
			"EXISTS (SELECT 1 FROM events e WHERE e.item_id = items.id AND e.deleted_at IS NULL AND e.event IN ? AND e.at < ?)",
			[]string{string(EventLanded), string(EventCompleted), string(EventWithdrawn)}, f.EndedUntil.UTC(),
		)
	}
	if f.Ended != nil {
		if !*f.Ended {
			condition, args := listOpenPrefilter()
			query = query.Where(condition, args...)
		} else if f.EndedSince.IsZero() {
			query = query.Where(
				"EXISTS (SELECT 1 FROM events e WHERE e.item_id = items.id AND e.deleted_at IS NULL AND e.event IN ?)",
				[]string{string(EventLanded), string(EventCompleted), string(EventWithdrawn)},
			)
		}
	}
	return query
}

func (s *service) listState(tx *gorm.DB, f Filter) (loadedLedger, []Item, error) {
	empty := loadedLedger{
		book: book{Items: make(map[ItemID]bookItem)},
		rows: make(map[ItemID]itemRow),
	}
	var rows []itemRow
	if err := listQuery(tx, f).Order("id ASC").Find(&rows).Error; err != nil {
		return empty, nil, fmt.Errorf("ledger: listing items: %w", err)
	}
	out := make([]Item, 0, len(rows))
	if len(rows) == 0 {
		return empty, out, nil
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	state, err := s.loadState(tx, ids)
	if err != nil {
		return empty, nil, err
	}
	items, err := loadItemsFromState(state, ids)
	if err != nil {
		return empty, nil, err
	}
	for _, item := range items {
		if !listMatches(item, f) {
			continue
		}
		out = append(out, item)
	}
	return state, out, nil
}

// listOpenPrefilter finds the last event that changes status, ignoring deleted
// events, plan changes, and dispatches repeated since the last creation or
// reopening, and keeps items whose last status-changing event is not an ending
// event. Derivation still decides whether an item is open.
func listOpenPrefilter() (string, []any) {
	const condition = "COALESCE((" +
		"SELECT e.event FROM events e " +
		"WHERE e.item_id = items.id AND e.deleted_at IS NULL " +
		"AND e.event <> ? " +
		"AND NOT (e.event = ? AND EXISTS (" +
		"SELECT 1 FROM events d " +
		"WHERE d.item_id = e.item_id AND d.deleted_at IS NULL " +
		"AND d.event = ? AND d.position < e.position " +
		"AND d.position > COALESCE((" +
		"SELECT MAX(r.position) FROM events r " +
		"WHERE r.item_id = e.item_id AND r.deleted_at IS NULL " +
		"AND r.event IN (?, ?) AND r.position < e.position" +
		"), 0))) " +
		"ORDER BY e.position DESC LIMIT 1" +
		"), '') NOT IN (?, ?, ?)"
	args := []any{
		string(EventReplanned),
		string(EventDispatched),
		string(EventDispatched),
		string(EventCreated), string(EventReopened),
		string(EventLanded), string(EventCompleted), string(EventWithdrawn),
	}
	return condition, args
}

func listMatches(item Item, f Filter) bool {
	if f.Project != 0 && item.Project != f.Project {
		return false
	}
	if len(f.Kinds) > 0 && !slices.Contains(f.Kinds, item.Kind) {
		return false
	}
	if f.Parent != 0 && item.Parent != f.Parent {
		return false
	}
	if f.Item != 0 && item.ID != f.Item {
		return false
	}
	if f.Ended != nil && item.Ended != *f.Ended {
		return false
	}
	if !f.EndedSince.IsZero() || !f.EndedUntil.IsZero() {
		if !item.Ended {
			return false
		}
		if !f.EndedSince.IsZero() && item.EndedAt.Before(f.EndedSince) {
			return false
		}
		if !f.EndedUntil.IsZero() && !item.EndedAt.Before(f.EndedUntil) {
			return false
		}
	}
	if f.Owner != 0 && item.Owner != f.Owner {
		return false
	}
	if f.Assignee != 0 && item.Assignee != f.Assignee {
		return false
	}
	return true
}

func (s *service) Events(tx *gorm.DB, id ItemID) ([]EventRecord, error) {
	if err := queryRequireItem(tx, id); err != nil {
		return nil, err
	}
	var rows []eventRow
	if err := tx.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading events: %w", err)
	}
	flags := queryEventStatus(rows)
	filtered := make([]eventRow, 0, len(rows))
	status := make(map[EventID]bool, len(rows))
	for i, row := range rows {
		if row.DeletedAt != nil {
			continue
		}
		filtered = append(filtered, row)
		status[row.ID] = flags[i]
	}
	return queryEventRecords(tx, filtered, status)
}

// EventsMany returns all non-deleted events of each item keyed by item ID,
// in Events order. It returns an empty map for an empty IDs slice, merges
// duplicate IDs, and returns not-found without partial results when any ID
// does not exist.
func (s *service) EventsMany(tx *gorm.DB, ids []ItemID) (map[ItemID][]EventRecord, error) {
	out := make(map[ItemID][]EventRecord)
	if len(ids) == 0 {
		return out, nil
	}
	unique := loadUniqueIDs(ids)
	found := make(map[ItemID]bool, len(unique))
	err := forEachIDChunk(unique, func(chunk []ItemID) error {
		var foundRows []struct {
			ID ItemID `gorm:"column:id"`
		}
		if err := tx.Model(&itemRow{}).Select("id").
			Where("id IN ?", loadInt64Items(chunk)).Find(&foundRows).Error; err != nil {
			return fmt.Errorf("ledger: loading items: %w", err)
		}
		for _, row := range foundRows {
			found[row.ID] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, id := range unique {
		if !found[id] {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		out[id] = []EventRecord{}
	}
	var rows []eventRow
	err = forEachIDChunk(unique, func(chunk []ItemID) error {
		var chunkRows []eventRow
		if loadErr := tx.Where("item_id IN ?", loadInt64Items(chunk)).
			Order("item_id ASC, position ASC").Find(&chunkRows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading events: %w", loadErr)
		}
		rows = append(rows, chunkRows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	grouped := make(map[ItemID][]eventRow, len(unique))
	for _, row := range rows {
		grouped[row.ItemID] = append(grouped[row.ItemID], row)
	}
	filtered := make([]eventRow, 0, len(rows))
	status := make(map[EventID]bool, len(rows))
	for _, id := range unique {
		itemRows := grouped[id]
		if len(itemRows) == 0 {
			continue
		}
		flags := queryEventStatus(itemRows)
		for i, row := range itemRows {
			if row.DeletedAt != nil {
				continue
			}
			filtered = append(filtered, row)
			status[row.ID] = flags[i]
		}
	}
	records, err := queryEventRecords(tx, filtered, status)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		out[record.Item] = append(out[record.Item], record)
	}
	return out, nil
}

func (s *service) EventsSince(tx *gorm.DB, project external.ProjectID, events []Event, since time.Time) ([]EventRecord, error) {
	if len(events) == 0 {
		return s.eventsSinceAllKinds(tx, project, since)
	}
	kinds := make([]string, len(events))
	for i, event := range events {
		kinds[i] = string(event)
	}
	query := tx.Table("events").
		Select("events.*").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL", project).
		Where("events.event IN ?", kinds)
	if !since.IsZero() {
		query = query.Where("events.at >= ?", since.UTC())
	}
	var rows []eventRow
	if err := query.Order("events.item_id ASC, events.position ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading project events: %w", err)
	}
	if len(rows) == 0 {
		return []EventRecord{}, nil
	}
	seen := make(map[ItemID]bool, len(rows))
	itemIDs := make([]ItemID, 0)
	for _, row := range rows {
		if seen[row.ItemID] {
			continue
		}
		seen[row.ItemID] = true
		itemIDs = append(itemIDs, row.ItemID)
	}
	selected := make(map[EventID]bool, len(rows))
	for _, row := range rows {
		selected[row.ID] = true
	}
	status := make(map[EventID]bool, len(rows))
	err := forEachIDChunk(itemIDs, func(chunk []ItemID) error {
		itemCursor, err := tx.Table("events").
			Select("id, item_id, event").
			Where("item_id IN ? AND deleted_at IS NULL", loadInt64Items(chunk)).
			Order("item_id ASC, position ASC").
			Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading item events: %w", err)
		}
		defer func() { _ = itemCursor.Close() }()
		var current ItemID
		var dispatched bool
		for itemCursor.Next() {
			var id EventID
			var itemID ItemID
			var event Event
			if err := itemCursor.Scan(&id, &itemID, &event); err != nil {
				return fmt.Errorf("ledger: loading item events: %w", err)
			}
			if itemID != current {
				current = itemID
				dispatched = false
			}
			changed := false
			switch event {
			case EventReplanned:
			case EventDispatched:
				changed = !dispatched
				dispatched = true
			case EventCreated, EventReopened:
				dispatched = false
				changed = true
			default:
				changed = true
			}
			if selected[id] {
				status[id] = changed
			}
		}
		if err := itemCursor.Err(); err != nil {
			return fmt.Errorf("ledger: loading item events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return queryEventRecords(tx, rows, status)
}

// ContentSnapshot returns the project items with a non-deleted event whose ID
// is greater than after, ordered by item ID, with all non-deleted events of
// those items keyed by item ID. Each item's status is derived from its events.
func (s *service) ContentSnapshot(tx *gorm.DB, project external.ProjectID, after EventID) ([]Item, map[ItemID][]EventRecord, error) {
	var itemIDRows []struct {
		ItemID ItemID `gorm:"column:item_id"`
	}
	err := tx.Raw(
		"SELECT e.item_id FROM events e "+
			"WHERE e.id > ? AND e.deleted_at IS NULL "+
			"AND (SELECT i.project_id FROM items i WHERE i.id = e.item_id) = ?",
		int64(after), project,
	).Scan(&itemIDRows).Error
	if err != nil {
		return nil, nil, fmt.Errorf("ledger: loading content candidate events: %w", err)
	}
	if len(itemIDRows) == 0 {
		return []Item{}, map[ItemID][]EventRecord{}, nil
	}
	ids := make([]ItemID, 0, len(itemIDRows))
	seen := make(map[ItemID]bool, len(itemIDRows))
	for _, row := range itemIDRows {
		if seen[row.ItemID] {
			continue
		}
		seen[row.ItemID] = true
		ids = append(ids, row.ItemID)
	}
	slices.Sort(ids)

	itemRows, err := loadItemRows(tx, ids)
	if err != nil {
		return nil, nil, err
	}
	var eventRows []eventRow
	err = forEachIDChunk(ids, func(chunk []ItemID) error {
		var chunkRows []eventRow
		if loadErr := tx.Where("deleted_at IS NULL AND item_id IN ?", loadInt64Items(chunk)).
			Order("item_id ASC, position ASC").Find(&chunkRows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading item events: %w", loadErr)
		}
		eventRows = append(eventRows, chunkRows...)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	byItemRows := make(map[ItemID][]eventRow, len(ids))
	for _, row := range eventRows {
		byItemRows[row.ItemID] = append(byItemRows[row.ItemID], row)
	}
	acc := newStatusAccumulator(len(ids))
	status := make(map[EventID]bool, len(eventRows))
	times := make(map[EventID]time.Time, len(eventRows))
	for _, row := range eventRows {
		acc.add(row.ItemID, row.ID, row.Event, row.Branch, loadSessionIDValue(row.Assignee))
		times[row.ID] = row.At.UTC()
	}
	for _, itemEvents := range byItemRows {
		flags := queryEventStatus(itemEvents)
		for i, row := range itemEvents {
			status[row.ID] = flags[i]
		}
	}
	facts := acc.result()
	records, err := queryEventRecordsWithoutCorrectedAt(tx, eventRows, status)
	if err != nil {
		return nil, nil, err
	}
	eventsByItem := make(map[ItemID][]EventRecord, len(ids))
	for _, record := range records {
		eventsByItem[record.Item] = append(eventsByItem[record.Item], record)
	}
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		row, ok := itemRows[id]
		if !ok {
			return nil, nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		f := facts[id]
		statusAt := times[f.statusID]
		d := derived{
			Status:        f.status,
			StatusAt:      statusAt,
			StepStartedAt: statusAt,
			Ended:         deriveStatusEnded(f.status),
			Branch:        f.branch,
			Assignee:      f.assignee,
			Dispatched:    f.dispatched,
		}
		if d.Ended {
			d.EndedAt = statusAt
		}
		items = append(items, itemFromDerived(row, itemRows, d))
	}
	return items, eventsByItem, nil
}

// WorkItemCounts counts non-withdrawn work items for each parent ID.
func (s *service) WorkItemCounts(tx *gorm.DB, parents []ItemID) (map[ItemID]int, error) {
	out := make(map[ItemID]int)
	if len(parents) == 0 {
		return out, nil
	}
	unique := loadUniqueIDs(parents)
	var rows []itemRow
	err := forEachIDChunk(unique, func(chunk []ItemID) error {
		var chunkRows []itemRow
		if err := tx.Where("parent IN ? AND kind = ?", loadInt64Items(chunk), KindWorkItem).
			Order("id ASC").Find(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading work items: %w", err)
		}
		rows = append(rows, chunkRows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	facts, err := loadStatusFactsQuery(tx, ids)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Parent == nil || facts[row.ID].status == EventWithdrawn {
			continue
		}
		out[*row.Parent]++
	}
	return out, nil
}

func (s *service) eventsSinceAllKinds(tx *gorm.DB, project external.ProjectID, since time.Time) ([]EventRecord, error) {
	var rows []eventRow
	err := tx.Table("events").
		Select("events.*").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL", project).
		Order("events.item_id ASC, events.position ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ledger: loading project events: %w", err)
	}
	out := make([]EventRecord, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	status := make(map[EventID]bool, len(rows))
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].ItemID == rows[start].ItemID {
			end++
		}
		flags := queryEventStatus(rows[start:end])
		for i := start; i < end; i++ {
			status[rows[i].ID] = flags[i-start]
		}
		start = end
	}
	sinceUTC := since.UTC()
	selected := make([]eventRow, 0, len(rows))
	for _, row := range rows {
		if !since.IsZero() && row.At.Before(sinceUTC) {
			continue
		}
		selected = append(selected, row)
	}
	return queryEventRecords(tx, selected, status)
}

func (s *service) Dependencies(tx *gorm.DB, id ItemID) ([]Dependency, error) {
	b, err := s.loadBook(tx, id)
	if err != nil {
		return nil, err
	}
	deps := derive(b, id).Deps
	if deps == nil {
		deps = []Dependency{}
	}
	return deps, nil
}

func (s *service) StepMet(tx *gorm.DB, id ItemID, step Step) (bool, error) {
	b, err := s.loadBook(tx, id)
	if err != nil {
		return false, err
	}
	return stepMet(b, id, step), nil
}

func (s *service) ChildrenEnded(tx *gorm.DB, id ItemID) (bool, error) {
	b, err := s.loadBook(tx, id)
	if err != nil {
		return false, err
	}
	return derive(b, id).ChildrenEnded, nil
}

func (s *service) Blocked(tx *gorm.DB, id ItemID) (*Blocking, error) {
	b, err := s.loadBook(tx, id)
	if err != nil {
		return nil, err
	}
	return derive(b, id).Blocked, nil
}

// BlockedMany returns the blocking of each item with the given ID keyed by ID,
// with nil for an item that is not blocked. It returns an empty map for an
// empty IDs slice, merges duplicate IDs, and returns not-found without partial
// results when any ID does not exist.
func (s *service) BlockedMany(tx *gorm.DB, ids []ItemID) (map[ItemID]*Blocking, error) {
	out := make(map[ItemID]*Blocking)
	if len(ids) == 0 {
		return out, nil
	}
	unique := loadUniqueIDs(ids)
	return s.loadBlockings(tx, unique)
}

func (s *service) BlockedSpans(tx *gorm.DB, id ItemID, step Step, since time.Time) ([]Span, error) {
	b, err := s.loadBook(tx, id)
	if err != nil {
		return nil, err
	}
	met := stepMet(b, id, step)
	var rows []changeRow
	if err := tx.Where("item_id = ? AND kind IN ?", id, []string{ChangeDependencyMet, ChangeDependencyUnmet}).
		Order("seq ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading dependency changes: %w", err)
	}
	changes := make([]Change, 0, len(rows))
	for _, row := range rows {
		if row.ItemID == nil || row.Data == "" {
			continue
		}
		var data DependencyData
		if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
			return nil, fmt.Errorf("ledger: decoding dependency change %d: %w", row.Seq, err)
		}
		if data.Step != step {
			continue
		}
		changes = append(changes, Change{Kind: row.Kind, At: row.At.UTC()})
	}
	spans := blockedSpans(changes, met, since)
	if spans == nil {
		spans = []Span{}
	}
	return spans, nil
}

func (s *service) Owners(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	var rows []struct {
		Owner session.SessionID `gorm:"column:owner"`
	}
	if err := tx.Table("items").
		Distinct("owner").
		Where("project_id = ? AND owner IS NOT NULL AND owner <> 0", project).
		Order("owner ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading owners: %w", err)
	}
	out := make([]session.SessionID, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Owner)
	}
	return out, nil
}

func queryRequireItem(tx *gorm.DB, id ItemID) error {
	var rows []itemRow
	if err := tx.Select("id").Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return fmt.Errorf("ledger: loading item %d: %w", id, err)
	}
	if len(rows) == 0 {
		return apperr.New(apperr.NotFound, "item %d does not exist", id)
	}
	return nil
}

func queryEventStatus(rows []eventRow) []bool {
	events := make([]bookEvent, len(rows))
	for i, row := range rows {
		events[i] = queryBookEvent(row)
	}
	return statusEvents(events)
}

func queryBookEvent(row eventRow) bookEvent {
	return bookEvent{
		ID:         row.ID,
		At:         row.At.UTC(),
		By:         loadSessionIDValue(row.By),
		Event:      row.Event,
		Commit:     row.Commit,
		Base:       row.Base,
		Branch:     row.Branch,
		Note:       row.Note,
		Assignee:   loadSessionIDValue(row.Assignee),
		Backfilled: row.Backfilled,
		Deleted:    row.DeletedAt != nil,
	}
}

func queryEventRecords(tx *gorm.DB, rows []eventRow, changesStatus map[EventID]bool) ([]EventRecord, error) {
	return queryEventRecordsWithCorrectedAt(tx, rows, changesStatus, true)
}

// queryEventRecordsWithoutCorrectedAt returns event records without querying
// corrections; ContentSnapshot callers count their queries and do not read CorrectedAt.
func queryEventRecordsWithoutCorrectedAt(tx *gorm.DB, rows []eventRow, changesStatus map[EventID]bool) ([]EventRecord, error) {
	return queryEventRecordsWithCorrectedAt(tx, rows, changesStatus, false)
}

func queryEventRecordsWithCorrectedAt(tx *gorm.DB, rows []eventRow, changesStatus map[EventID]bool, loadCorrectedAt bool) ([]EventRecord, error) {
	out := make([]EventRecord, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]EventID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	causes, metrics, err := loadEventExtras(tx, ids)
	if err != nil {
		return nil, err
	}
	var correctedAt map[EventID]time.Time
	if loadCorrectedAt {
		correctedAt, err = loadEventCorrectedAt(tx, ids)
		if err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		out = append(out, queryEventRecord(row, changesStatus[row.ID], causes[row.ID], metrics[row.ID], correctedAt[row.ID]))
	}
	return out, nil
}

func queryEventRecord(row eventRow, changesStatus bool, causes []Cause, metrics map[string]float64, correctedAt time.Time) EventRecord {
	if causes == nil {
		causes = []Cause{}
	}
	if metrics == nil {
		metrics = map[string]float64{}
	}
	return EventRecord{
		ID:            row.ID,
		Item:          row.ItemID,
		Position:      row.Position,
		At:            row.At.UTC(),
		By:            loadSessionIDValue(row.By),
		Event:         row.Event,
		Commit:        row.Commit,
		CommitAt:      queryTimeValue(row.CommitAt),
		CorrectedAt:   correctedAt,
		Base:          row.Base,
		Branch:        row.Branch,
		Note:          row.Note,
		Reason:        row.Reason,
		OccurredAt:    queryTimeValue(row.OccurredAt),
		Causes:        causes,
		Metrics:       metrics,
		Assignee:      loadSessionIDValue(row.Assignee),
		Backfilled:    row.Backfilled,
		ChangesStatus: changesStatus,
		StartMet:      queryCopyBool(row.StartMet),
		BoardMet:      queryCopyBool(row.BoardMet),
		ChildrenEnded: queryCopyBool(row.ChildrenEnded),
	}
}

func queryCopyBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func queryTimeValue(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.UTC()
}
