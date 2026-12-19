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
	for _, row := range selected {
		selectedSet[row.ID] = true
		if !itemSet[row.ItemID] {
			itemSet[row.ItemID] = true
			itemIDs = append(itemIDs, row.ItemID)
		}
	}
	status := make(map[EventID]bool, len(selectedSet))
	if len(itemIDs) == 0 {
		return status, nil
	}
	var rows []eventRow
	err := tx.Where("deleted_at IS NULL AND item_id IN ?", loadInt64Items(itemIDs)).
		Order("item_id ASC, COALESCE(occurred_at, at) ASC, id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ledger: loading item events: %w", err)
	}
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].ItemID == rows[start].ItemID {
			end++
		}
		flags := queryEventStatus(rows[start:end])
		for i := start; i < end; i++ {
			if selectedSet[rows[i].ID] {
				status[rows[i].ID] = flags[i-start]
			}
		}
		start = end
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
	since         time.Time
	sentForReview bool
}

type statusAtEntry struct {
	state    ItemState
	statusID EventID
}

// StatusAt returns the project items established and not ended at t, with
// their status and rework state derived from events whose display time is
// strictly before t.
func (s *service) StatusAt(tx *gorm.DB, project external.ProjectID, t time.Time) ([]ItemState, error) {
	var rows []eventRow
	err := tx.Table("events").
		Select("events.*").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL", project).
		Where(eventDisplayTimeExpr+" < ?", t.UTC()).
		Order(eventDisplayTimeExpr + " ASC, events.id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ledger: loading events before time: %w", err)
	}
	states := make(map[ItemID]*statusAtItem)
	for _, row := range rows {
		state := states[row.ItemID]
		if state == nil {
			state = &statusAtItem{}
			states[row.ItemID] = state
		}
		changed := false
		switch row.Event {
		case EventReplanned:
		case EventDispatched:
			changed = !state.dispatched
			state.dispatched = true
		case EventCreated, EventReopened:
			changed = true
			state.dispatched = false
		default:
			changed = true
		}
		if row.Event == EventCreated {
			state.haveCreated = true
		}
		if row.Event == EventCreated || row.Event == EventReopened {
			state.sentForReview = false
		}
		if row.Event == EventSubmitted || row.Event == EventApproved {
			state.sentForReview = true
		}
		if changed {
			state.haveStatus = true
			state.status = row.Event
			state.statusID = row.ID
			state.since = eventDisplayTime(row)
		}
	}
	entries := make([]statusAtEntry, 0, len(states))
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
				Since:  state.since,
				Rework: rework,
			},
			statusID: state.statusID,
		})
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
