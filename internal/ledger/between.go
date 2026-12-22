package ledger

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const eventDisplayTimeExpr = "COALESCE(events.occurred_at, events.at)"

func eventDisplayTime(row eventRow) time.Time {
	if row.OccurredAt != nil && !row.OccurredAt.IsZero() {
		return row.OccurredAt.UTC()
	}
	return row.At.UTC()
}

// EventsBetween returns non-deleted events of the project whose display time
// falls in [from, to), ordered by display time and ID, after the given cursor,
// up to limit events.
func (s *service) EventsBetween(
	tx *gorm.DB,
	project external.ProjectID,
	from, to time.Time,
	after *Cursor,
	limit int,
) ([]EventRecord, *Cursor, error) {
	if limit <= 0 {
		return nil, nil, apperr.New(apperr.InvalidArgument, "limit must be greater than zero")
	}
	query := tx.Table("events").
		Select("events.*").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL", project).
		Where(eventDisplayTimeExpr+" >= ? AND "+eventDisplayTimeExpr+" < ?", from.UTC(), to.UTC())
	if after != nil {
		at := after.At.UTC()
		query = query.Where(
			"("+eventDisplayTimeExpr+" > ? OR ("+eventDisplayTimeExpr+" = ? AND events.id > ?))",
			at, at, int64(after.ID),
		)
	}
	var rows []eventRow
	if err := query.Order(eventDisplayTimeExpr + " ASC, events.id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, nil, fmt.Errorf("ledger: loading events between: %w", err)
	}
	var next *Cursor
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = &Cursor{At: eventDisplayTime(last), ID: last.ID}
	}
	if len(rows) == 0 {
		return []EventRecord{}, nil, nil
	}
	status, err := loadDisplayEventStatus(tx, rows)
	if err != nil {
		return nil, nil, err
	}
	records, err := queryEventRecords(tx, rows, status)
	if err != nil {
		return nil, nil, err
	}
	if err := s.fillEventCauseTexts(tx, records); err != nil {
		return nil, nil, err
	}
	return records, next, nil
}

func loadDisplayEventStatus(tx *gorm.DB, selected []eventRow) (map[EventID]bool, error) {
	selectedSet := make(map[EventID]bool, len(selected))
	itemSet := make(map[ItemID]bool)
	itemIDs := make([]ItemID, 0)
	status := make(map[EventID]bool, len(selected))
	for _, row := range selected {
		selectedSet[row.ID] = true
		status[row.ID] = row.Event != EventReplanned && row.Event != EventDispatched
		// Only dispatched events need their item's dispatch history to decide
		// whether the dispatch changed status.
		if row.Event == EventDispatched && !itemSet[row.ItemID] {
			itemSet[row.ItemID] = true
			itemIDs = append(itemIDs, row.ItemID)
		}
	}
	if len(itemIDs) == 0 {
		return status, nil
	}
	err := forEachIDChunk(itemIDs, func(chunk []ItemID) error {
		sqlQuery := "SELECT id, item_id, event FROM events " +
			"WHERE deleted_at IS NULL AND item_id IN (" + loadPlaceholders(len(chunk)) + ") " +
			"ORDER BY item_id ASC, " + eventDisplayTimeExpr + " ASC, id ASC"
		args := loadAnyIDs(chunk)
		rows, err := tx.Raw(sqlQuery, args...).Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading item events: %w", err)
		}
		defer func() { _ = rows.Close() }()
		var (
			current    ItemID
			dispatched bool
		)
		for rows.Next() {
			var (
				id     int64
				itemID int64
				event  Event
			)
			if err := rows.Scan(&id, &itemID, &event); err != nil {
				return fmt.Errorf("ledger: loading item events: %w", err)
			}
			if ItemID(itemID) != current {
				current = ItemID(itemID)
				dispatched = false
			}
			switch event {
			case EventCreated, EventReopened:
				dispatched = false
			case EventDispatched:
				changed := !dispatched
				dispatched = true
				if selectedSet[EventID(id)] {
					status[EventID(id)] = changed
				}
			default:
				continue
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("ledger: loading item events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return status, nil
}

func (s *service) fillEventCauseTexts(tx *gorm.DB, records []EventRecord) error {
	eventIDs := make([]EventID, 0, len(records))
	causesByEvent := make(map[EventID][]Cause, len(records))
	for _, record := range records {
		eventIDs = append(eventIDs, record.ID)
		causesByEvent[record.ID] = record.Causes
	}
	resolved, err := s.resolveEventCauses(tx, eventIDs, causesByEvent)
	if err != nil {
		return err
	}
	for i := range records {
		for j := range records[i].Causes {
			if shown, ok := resolved[records[i].Causes[j]]; ok {
				records[i].Causes[j] = shown
			}
		}
	}
	return nil
}

type statusAtItem struct {
	dispatched    bool
	haveCreated   bool
	haveStatus    bool
	status        Event
	statusID      EventID
	sentForReview bool
}

type statusAtEntry struct {
	state    ItemState
	statusID EventID
}

func (state *statusAtItem) observe(id EventID, event Event) {
	changed := false
	switch event {
	case EventReplanned:
		return
	case EventDispatched:
		changed = !state.dispatched
		state.dispatched = true
	case EventCreated, EventReopened:
		changed = true
		state.dispatched = false
	default:
		changed = true
	}
	if event == EventCreated {
		state.haveCreated = true
	}
	if event == EventCreated || event == EventReopened {
		state.sentForReview = false
	}
	if event == EventSubmitted || event == EventApproved {
		state.sentForReview = true
	}
	if changed {
		state.haveStatus = true
		state.status = event
		state.statusID = id
	}
}

func statusEntriesAt(tx *gorm.DB, states map[ItemID]*statusAtItem) ([]ItemState, error) {
	entries := make([]statusAtEntry, 0, len(states))
	statusIDs := make([]EventID, 0, len(states))
	for itemID, state := range states {
		if !state.haveCreated || !state.haveStatus || deriveStatusEnded(state.status) {
			continue
		}
		rework := state.status == EventReturned ||
			(state.status == EventStarted && state.sentForReview)
		entries = append(entries, statusAtEntry{
			state: ItemState{
				Item:   itemID,
				Status: state.status,
				Rework: rework,
			},
			statusID: state.statusID,
		})
		statusIDs = append(statusIDs, state.statusID)
	}
	if len(entries) == 0 {
		return []ItemState{}, nil
	}
	since, err := loadEventDisplayTimes(tx, statusIDs)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		at, ok := since[entries[i].statusID]
		if !ok {
			return nil, fmt.Errorf("ledger: loading events before time: event %d not found", entries[i].statusID)
		}
		entries[i].state.Since = at
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].state.Since.Equal(entries[j].state.Since) {
			return entries[i].state.Since.Before(entries[j].state.Since)
		}
		return entries[i].statusID < entries[j].statusID
	})
	out := make([]ItemState, len(entries))
	for i, entry := range entries {
		out[i] = entry.state
	}
	return out, nil
}

// StatusAt returns the project items established and not ended at t, with
// their status and rework state derived from events whose display time is
// strictly before t.
func (s *service) StatusAt(tx *gorm.DB, project external.ProjectID, t time.Time) ([]ItemState, error) {
	states, err := loadStatusAtStates(tx, project, t)
	if err != nil {
		return nil, err
	}
	return statusEntriesAt(tx, states)
}

// StatusAndEventsBetween returns the status states at from and the first page
// of events in [from, to). It is equivalent to calling StatusAt(tx, project,
// from) and EventsBetween(tx, project, from, to, nil, limit). Events are
// ordered by display time and ID; the returned cursor is the last returned
// event's display time and ID for resuming with EventsBetween, and is nil when
// no further event in the window remains. It returns an InvalidArgument error
// when limit is zero or negative.
func (s *service) StatusAndEventsBetween(
	tx *gorm.DB,
	project external.ProjectID,
	from, to time.Time,
	limit int,
) ([]ItemState, []EventRecord, *Cursor, error) {
	if limit <= 0 {
		return nil, nil, nil, apperr.New(apperr.InvalidArgument, "limit must be greater than zero")
	}
	bound := to
	window := to.After(from)
	if !window {
		bound = from
	}
	sqlQuery := "SELECT events.id, events.item_id, events.event, CASE WHEN " +
		eventDisplayTimeExpr + " < ? THEN 0 ELSE 1 END FROM events " +
		"JOIN items ON items.id = events.item_id " +
		"WHERE items.project_id = ? AND events.deleted_at IS NULL " +
		"AND " + eventDisplayTimeExpr + " < ? " +
		"AND (events.event <> ? OR " + eventDisplayTimeExpr + " >= ?) " +
		"ORDER BY " + eventDisplayTimeExpr + " ASC, events.id ASC"
	rows, err := tx.Raw(sqlQuery, from.UTC(), project, bound.UTC(), string(EventReplanned), from.UTC()).Rows()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("ledger: loading events before time: %w", err)
	}
	defer func() { _ = rows.Close() }()
	states := make(map[ItemID]*statusAtItem)
	windowIDs := make([]EventID, 0, min(limit, 64))
	hasMore := false
	for rows.Next() {
		var (
			id     int64
			itemID int64
			event  Event
			inWin  int
		)
		if scanErr := rows.Scan(&id, &itemID, &event, &inWin); scanErr != nil {
			return nil, nil, nil, fmt.Errorf("ledger: loading events before time: %w", scanErr)
		}
		if inWin == 0 {
			state := states[ItemID(itemID)]
			if state == nil {
				state = &statusAtItem{}
				states[ItemID(itemID)] = state
			}
			state.observe(EventID(id), event)
			continue
		}
		if len(windowIDs) < limit {
			windowIDs = append(windowIDs, EventID(id))
			continue
		}
		hasMore = true
		break
	}
	if rowErr := rows.Err(); rowErr != nil {
		return nil, nil, nil, fmt.Errorf("ledger: loading events before time: %w", rowErr)
	}
	if closeErr := rows.Close(); closeErr != nil {
		return nil, nil, nil, fmt.Errorf("ledger: loading events before time: %w", closeErr)
	}
	statesOut, err := statusEntriesAt(tx, states)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(windowIDs) == 0 {
		return statesOut, []EventRecord{}, nil, nil
	}
	var loaded []eventRow
	err = forEachIDChunk(windowIDs, func(chunk []EventID) error {
		eventIDs := make([]int64, len(chunk))
		for i, id := range chunk {
			eventIDs[i] = int64(id)
		}
		var rows []eventRow
		if loadErr := tx.Table("events").Select("events.*").Where("events.id IN ?", eventIDs).Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading events between: %w", loadErr)
		}
		loaded = append(loaded, rows...)
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	byID := make(map[EventID]eventRow, len(loaded))
	for _, row := range loaded {
		byID[row.ID] = row
	}
	eventRows := make([]eventRow, 0, len(windowIDs))
	for _, id := range windowIDs {
		row, ok := byID[id]
		if !ok {
			return nil, nil, nil, fmt.Errorf("ledger: loading events between: event %d not found", id)
		}
		eventRows = append(eventRows, row)
	}
	var next *Cursor
	if hasMore {
		last := eventRows[len(eventRows)-1]
		next = &Cursor{At: eventDisplayTime(last), ID: last.ID}
	}
	status, err := loadDisplayEventStatus(tx, eventRows)
	if err != nil {
		return nil, nil, nil, err
	}
	records, err := queryEventRecords(tx, eventRows, status)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := s.fillEventCauseTexts(tx, records); err != nil {
		return nil, nil, nil, err
	}
	return statesOut, records, next, nil
}

func loadStatusAtStates(tx *gorm.DB, project external.ProjectID, t time.Time) (map[ItemID]*statusAtItem, error) {
	sqlQuery := "SELECT events.id, events.item_id, events.event FROM events " +
		"JOIN items ON items.id = events.item_id " +
		"WHERE items.project_id = ? AND events.deleted_at IS NULL " +
		"AND " + eventDisplayTimeExpr + " < ? AND events.event <> ? " +
		"ORDER BY " + eventDisplayTimeExpr + " ASC, events.id ASC"
	rows, err := tx.Raw(sqlQuery, project, t.UTC(), string(EventReplanned)).Rows()
	if err != nil {
		return nil, fmt.Errorf("ledger: loading events before time: %w", err)
	}
	defer func() { _ = rows.Close() }()
	states := make(map[ItemID]*statusAtItem)
	for rows.Next() {
		var (
			id     int64
			itemID int64
			event  Event
		)
		if scanErr := rows.Scan(&id, &itemID, &event); scanErr != nil {
			return nil, fmt.Errorf("ledger: loading events before time: %w", scanErr)
		}
		state := states[ItemID(itemID)]
		if state == nil {
			state = &statusAtItem{}
			states[ItemID(itemID)] = state
		}
		state.observe(EventID(id), event)
	}
	if rowErr := rows.Err(); rowErr != nil {
		return nil, fmt.Errorf("ledger: loading events before time: %w", rowErr)
	}
	return states, nil
}

func loadEventDisplayTimes(tx *gorm.DB, ids []EventID) (map[EventID]time.Time, error) {
	out := make(map[EventID]time.Time, len(ids))
	nonZero := make([]EventID, 0, len(ids))
	for _, id := range ids {
		if id != 0 {
			nonZero = append(nonZero, id)
		}
	}
	err := forEachIDChunk(nonZero, func(chunk []EventID) error {
		chunkTimes, err := loadEventDisplayTimeChunk(tx, chunk)
		if err != nil {
			return err
		}
		for id, at := range chunkTimes {
			out[id] = at
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func loadEventDisplayTimeChunk(tx *gorm.DB, chunk []EventID) (map[EventID]time.Time, error) {
	out := make(map[EventID]time.Time, len(chunk))
	values := make([]any, len(chunk))
	for i, id := range chunk {
		values[i] = int64(id)
	}
	sqlQuery := "SELECT id, " + eventDisplayTimeExpr + " FROM events WHERE id IN (" + loadPlaceholders(len(chunk)) + ")"
	rows, err := tx.Raw(sqlQuery, values...).Rows()
	if err != nil {
		return nil, fmt.Errorf("ledger: loading event display times: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			id      int64
			display string
		)
		if scanErr := rows.Scan(&id, &display); scanErr != nil {
			return nil, fmt.Errorf("ledger: loading event display times: %w", scanErr)
		}
		at, parseErr := parseEventDisplayText(display)
		if parseErr != nil {
			return nil, fmt.Errorf("ledger: parsing event display time: %w", parseErr)
		}
		out[EventID(id)] = at
	}
	if rowErr := rows.Err(); rowErr != nil {
		return nil, fmt.Errorf("ledger: loading event display times: %w", rowErr)
	}
	return out, nil
}

func parseEventDisplayText(raw string) (time.Time, error) {
	layouts := []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		time.RFC3339Nano,
	}
	var lastErr error
	for _, layout := range layouts {
		if at, err := time.Parse(layout, raw); err == nil {
			return at.UTC(), nil
		} else {
			lastErr = err
		}
	}
	return time.Time{}, lastErr
}
