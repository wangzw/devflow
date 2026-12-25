package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

type writeState struct {
	before       book
	affected     map[ItemID]bool
	changed      map[ItemID]cause
	changedAny   bool
	wakeLanding  bool
	wakeTraces   bool
	wakeChanges  bool
	afterChanges func(tx *gorm.DB) error
}

func newWriteState() *writeState {
	return &writeState{
		before:   book{Items: make(map[ItemID]bookItem)},
		affected: make(map[ItemID]bool),
		changed:  make(map[ItemID]cause),
	}
}

func (w *writer) st() *writeState {
	if ws, ok := w.state.(*writeState); ok && ws != nil {
		return ws
	}
	ws := newWriteState()
	w.state = ws
	return ws
}

func (s *service) write(ctx context.Context, at time.Time, fn func(w *writer) error) error {
	var wake func()
	err := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		var err error
		wake, err = s.writeIn(tx, at, fn)
		return err
	})
	if err != nil {
		return err
	}
	wake()
	return nil
}

// writeIn runs fn as a ledger write in tx without committing it and returns
// the wake-ups to call once tx has committed.
func (s *service) writeIn(tx *gorm.DB, at time.Time, fn func(w *writer) error) (func(), error) {
	ws := newWriteState()
	w := &writer{s: s, tx: tx, at: at, state: ws}
	if err := fn(w); err != nil {
		return nil, err
	}
	if err := w.compareAfter(tx, ws); err != nil {
		return nil, err
	}
	if ws.afterChanges != nil {
		if err := ws.afterChanges(tx); err != nil {
			return nil, err
		}
	}
	return func() { s.wakeAfterWrite(ws) }, nil
}

func (s *service) wakeAfterWrite(ws *writeState) {
	if ws.changedAny {
		s.wakeSubscribers()
		if ws.wakeLanding && s.landing != nil {
			s.landing.wake()
		}
	}
	if ws.wakeTraces {
		s.wakeTraces()
	}
	if ws.wakeChanges {
		s.wakeChanges()
	}
}

func (w *writer) compareAfter(tx *gorm.DB, ws *writeState) error {
	if !ws.changedAny || len(ws.affected) == 0 {
		return nil
	}
	ids := make([]ItemID, 0, len(ws.affected))
	for id := range ws.affected {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	after, err := w.s.loadBook(tx, ids...)
	if err != nil {
		return err
	}
	for _, change := range diff(ws.before, after, ws.changed, ids) {
		if _, err := w.appendChange(change); err != nil {
			return err
		}
	}
	if err := w.writeEndedResults(tx, ws, after, ids); err != nil {
		return err
	}
	return w.endWaitsAfterWrite(ws, after, ids)
}

// endWaitsAfterWrite ends open waits that no longer hold for the ledger after
// the event writes and deletions in this transaction. A started or boarded
// event ends load, conflict and external waits on its item; an item that has
// ended ends all waits on it; an ended unit also ends all waits on its
// unfinished work items.
func (w *writer) endWaitsAfterWrite(ws *writeState, after book, ids []ItemID) error {
	startKinds := []string{WaitLoad, WaitConflict, WaitExternal}
	for _, id := range ids {
		change, ok := ws.changed[id]
		if !ok || change.Event == "" {
			continue
		}
		item, ok := after.Items[id]
		if !ok {
			continue
		}
		if !change.Deleted && (change.Event == EventStarted || change.Event == EventBoarded) {
			if err := w.endServiceWaits([]ItemID{id}, startKinds); err != nil {
				return err
			}
		}
		if !deriveStatusEnded(deriveStatusScanItem(item).status) {
			continue
		}
		if err := w.endServiceWaits([]ItemID{id}, nil); err != nil {
			return err
		}
		if item.Kind != KindUnit {
			continue
		}
		workItems, err := w.unfinishedWorkItems(id)
		if err != nil {
			return err
		}
		if err := w.endServiceWaits(workItems, nil); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) unfinishedWorkItems(unit ItemID) ([]ItemID, error) {
	var rows []itemRow
	if err := w.tx.Select("id").Where("parent = ? AND kind = ?", unit, KindWorkItem).
		Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading work items of unit %d: %w", unit, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	facts, err := loadStatusFacts(w.tx, ids)
	if err != nil {
		return nil, err
	}
	unfinished := make([]ItemID, 0, len(ids))
	for _, id := range ids {
		if !deriveStatusEnded(facts[id].status) {
			unfinished = append(unfinished, id)
		}
	}
	return unfinished, nil
}

// waitEndTime returns the registration time to store when ending a wait that
// started at startedAt. A recording time taken before the wait was stored is
// raised to startedAt so an end never predates the wait it ends.
func (w *writer) waitEndTime(startedAt time.Time) time.Time {
	at := w.at.UTC()
	started := startedAt.UTC()
	if started.After(at) {
		return started
	}
	return at
}

func (w *writer) endServiceWaits(itemIDs []ItemID, kinds []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	var rows []waitRow
	err := forEachIDChunk(itemIDs, func(chunk []ItemID) error {
		query := w.tx.Select("id, started_at").Model(&waitRow{}).
			Where("item_id IN ? AND ended_at IS NULL", writeIDValues(chunk))
		if len(kinds) > 0 {
			query = query.Where("kind IN ?", kinds)
		}
		var chunkRows []waitRow
		if err := query.Order("id ASC").Find(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading service waits: %w", err)
		}
		rows = append(rows, chunkRows...)
		return nil
	})
	if err != nil {
		return err
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	for _, row := range rows {
		if err := w.endWaitByService(row); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) endWaitByService(row waitRow) error {
	if err := w.tx.Model(&waitRow{}).
		Where("id = ?", row.ID).
		Updates(map[string]any{
			"ended_at":        w.waitEndTime(row.StartedAt),
			"ended_by":        nil,
			"ended_how":       "service",
			"end_occurred_at": nil,
		}).Error; err != nil {
		return fmt.Errorf("ledger: ending service waits: %w", err)
	}
	return nil
}

func (w *writer) writeEndedResults(tx *gorm.DB, ws *writeState, after book, ids []ItemID) error {
	for _, id := range ids {
		_, hadBefore := ws.before.Items[id]
		afterItem, ok := after.Items[id]
		if !hadBefore || !ok {
			continue
		}
		beforeEnded := derive(ws.before, id).Ended
		afterEnded := derive(after, id).Ended
		switch {
		case !beforeEnded && afterEnded:
			values := map[string]any{
				"ended_start_met": stepMet(ws.before, id, StepStart),
				"ended_board_met": stepMet(ws.before, id, StepBoard),
			}
			if afterItem.Kind == KindTask {
				values["ended_children_ended"] = derive(ws.before, id).ChildrenEnded
			} else {
				values["ended_children_ended"] = nil
			}
			if err := tx.Model(&itemRow{}).Where("id = ?", id).Updates(values).Error; err != nil {
				return err
			}
		case beforeEnded && !afterEnded:
			if err := tx.Model(&itemRow{}).Where("id = ?", id).Updates(map[string]any{
				"ended_start_met":      nil,
				"ended_board_met":      nil,
				"ended_children_ended": nil,
			}).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *writer) require(ctx context.Context) error {
	caller, err := w.s.sessions.Require(ctx, w.tx)
	if err != nil {
		return err
	}
	w.by = caller.Session.ID
	return nil
}

// afterChanges registers fn to run in the same write transaction after derived
// changes are appended and before commit.
func (w *writer) afterChanges(fn func(tx *gorm.DB) error) {
	w.st().afterChanges = fn
}

// touch must run before the change it compares, so it records the derived
// state from before the write.
func (w *writer) touch(ids ...ItemID) error {
	ws := w.st()
	base := writeUniqueIDs(ids...)
	if len(base) == 0 {
		return nil
	}
	var rows []itemRow
	if err := forEachIDChunk(base, func(chunk []ItemID) error {
		var chunkRows []itemRow
		if err := w.tx.Where("id IN ?", writeIDValues(chunk)).Find(&chunkRows).Error; err != nil {
			return err
		}
		rows = append(rows, chunkRows...)
		return nil
	}); err != nil {
		return err
	}
	found := make(map[ItemID]bool, len(rows))
	affected := make(map[ItemID]bool, len(rows))
	for _, row := range rows {
		found[row.ID] = true
		affected[row.ID] = true
		if row.Parent != nil && *row.Parent != 0 {
			affected[*row.Parent] = true
		}
	}
	for _, id := range base {
		if !found[id] {
			return apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
	}
	var waiters []dependencyRow
	if err := forEachIDChunk(base, func(chunk []ItemID) error {
		var chunkWaiters []dependencyRow
		if err := w.tx.Model(&dependencyRow{}).Select("item_id").
			Where("depends_on IN ?", writeIDValues(chunk)).Find(&chunkWaiters).Error; err != nil {
			return err
		}
		waiters = append(waiters, chunkWaiters...)
		return nil
	}); err != nil {
		return err
	}
	for _, dep := range waiters {
		if dep.ItemID != 0 {
			affected[dep.ItemID] = true
		}
	}
	newIDs := make([]ItemID, 0, len(affected))
	for id := range affected {
		if !ws.affected[id] {
			newIDs = append(newIDs, id)
		}
	}
	if len(newIDs) == 0 {
		return nil
	}
	sort.Slice(newIDs, func(i, j int) bool { return newIDs[i] < newIDs[j] })
	loaded, err := w.s.loadBook(w.tx, newIDs...)
	if err != nil {
		return err
	}
	newSet := make(map[ItemID]bool, len(newIDs))
	for _, id := range newIDs {
		ws.affected[id] = true
		newSet[id] = true
	}
	writeMergeBook(&ws.before, loaded, newSet)
	return nil
}

func (w *writer) addEvent(e newEvent) (EventID, error) {
	ws := w.st()
	if e.Item == 0 {
		return 0, apperr.New(apperr.NotFound, "item 0 does not exist")
	}
	item, found, itemErr := w.fetchWriterItem(e.Item)
	if itemErr != nil {
		return 0, itemErr
	}
	if !found {
		return 0, apperr.New(apperr.NotFound, "item %d does not exist", e.Item)
	}

	backfilled := e.Before != 0
	var beforeRow eventRow
	if backfilled {
		rows, eventErr := w.fetchEventRows(e.Before)
		if eventErr != nil {
			return 0, eventErr
		}
		if len(rows) == 0 || rows[0].ItemID != e.Item {
			return 0, apperr.New(apperr.NotFound, "event %d does not belong to item %d", e.Before, e.Item)
		}
		if rows[0].DeletedAt != nil {
			return 0, apperr.New(apperr.NotFound, "event %d is deleted", e.Before)
		}
		if rows[0].Event == EventCreated {
			return 0, apperr.New(apperr.InvalidArgument, "an event cannot be backfilled before creation")
		}
		beforeRow = rows[0]
	}

	if err := w.touch(e.Item); err != nil {
		return 0, err
	}

	var startMet, boardMet, childrenEnded *bool
	if !backfilled {
		before := ws.before
		switch e.Event {
		case EventStarted:
			if _, ok := before.Items[e.Item]; !ok {
				return 0, fmt.Errorf("ledger: before book is missing item %d", e.Item)
			}
			met := stepMet(before, e.Item, StepStart)
			startMet = &met
		case EventBoarded:
			if _, ok := before.Items[e.Item]; !ok {
				return 0, fmt.Errorf("ledger: before book is missing item %d", e.Item)
			}
			met := stepMet(before, e.Item, StepBoard)
			boardMet = &met
		case EventCompleted:
			if item.Kind == KindTask {
				if _, ok := before.Items[e.Item]; !ok {
					return 0, fmt.Errorf("ledger: before book is missing item %d", e.Item)
				}
				ended := derive(before, e.Item).ChildrenEnded
				childrenEnded = &ended
			}
		}
	}

	position := 1
	var anchorStates map[EventID]changeAnchorState
	if backfilled {
		position = beforeRow.Position
		var anchorErr error
		anchorStates, anchorErr = approvedChangeAnchorStates(w.tx, e.Item)
		if anchorErr != nil {
			return 0, anchorErr
		}
		// SQLite checks the (item_id, position) unique constraint row by row,
		// so shifting positions up goes through negative values first.
		if err := w.tx.Model(&eventRow{}).
			Where("item_id = ? AND position >= ?", e.Item, position).
			Update("position", gorm.Expr("-position")).Error; err != nil {
			return 0, err
		}
		if err := w.tx.Model(&eventRow{}).
			Where("item_id = ? AND position < 0", e.Item).
			Update("position", gorm.Expr("-position + 1")).Error; err != nil {
			return 0, err
		}
	} else {
		rows, err := w.fetchLastPosition(e.Item)
		if err != nil {
			return 0, err
		}
		if len(rows) > 0 {
			position = rows[0].Position + 1
		}
	}

	row := eventRow{
		ItemID:        e.Item,
		Position:      position,
		At:            w.at,
		By:            writeSessionPtr(w.by),
		Event:         e.Event,
		Commit:        e.Commit,
		CommitAt:      writeTimePtr(e.CommitAt),
		Base:          e.Base,
		Branch:        e.Branch,
		Note:          e.Note,
		Reason:        e.Reason,
		OccurredAt:    writeTimePtr(e.OccurredAt),
		Assignee:      writeSessionPtr(e.Assignee),
		Backfilled:    backfilled,
		StartMet:      startMet,
		BoardMet:      boardMet,
		ChildrenEnded: childrenEnded,
	}
	if err := w.tx.Create(&row).Error; err != nil {
		return 0, err
	}
	if backfilled {
		anchorsChanged, anchorErr := resetChangeRowsForAnchorChanges(w.tx, e.Item, anchorStates, w.at)
		if anchorErr != nil {
			return 0, anchorErr
		}
		if anchorsChanged {
			ws.wakeChanges = true
		}
	}
	if changeEventKind(e.Event) {
		if err := createEventChangeRow(w.tx, row.ID, row.At); err != nil {
			return 0, err
		}
		ws.wakeChanges = true
	}
	if e.Event == EventSubmitted || e.Event == EventLanded {
		if err := w.initEventSize(row.ID); err != nil {
			return 0, err
		}
	}
	if err := w.writeEventCauses(row.ID, e.Causes); err != nil {
		return 0, err
	}

	if err := w.refreshCopies(e.Item); err != nil {
		return 0, err
	}
	if !backfilled {
		if err := w.writeDuration(item, row.ID, row.At); err != nil {
			return 0, err
		}
	}
	if e.Event == EventDispatched || e.Event == EventReplanned {
		if err := w.recordPlanSize(item, row.ID); err != nil {
			return 0, err
		}
	}
	if err := w.writeSegmentCommits(row.ID, e.Commits); err != nil {
		return 0, err
	}
	if e.Event == EventLanded {
		if err := createLandedTrace(w, item, row.ID, e); err != nil {
			return 0, err
		}
	}

	eventData := EventData{Event: e.Event, Backfilled: backfilled}
	if e.Event == EventCreated {
		snapshot, err := w.createdItemSnapshot(item)
		if err != nil {
			return 0, err
		}
		eventData.Item = snapshot
	}
	data, err := json.Marshal(eventData)
	if err != nil {
		return 0, fmt.Errorf("ledger: encoding event change data: %w", err)
	}
	if err := w.note(Change{
		Project: item.ProjectID,
		Item:    e.Item,
		Kind:    ChangeEvent,
		Ref:     int64(row.ID),
		Data:    data,
	}); err != nil {
		return 0, err
	}
	return row.ID, nil
}

func (w *writer) refreshCopies(id ItemID) error {
	var rows []eventRow
	if err := w.tx.Where("item_id = ? AND deleted_at IS NULL", id).
		Order("position ASC").Find(&rows).Error; err != nil {
		return err
	}
	var branch string
	var assignee session.SessionID
	for _, row := range rows {
		switch row.Event {
		case EventDispatched:
			assignee = writeSessionValue(row.Assignee)
		case EventStarted:
			if row.Branch != "" {
				branch = row.Branch
			}
		}
	}
	values := map[string]any{"branch": branch}
	if assignee != 0 {
		values["assignee"] = assignee
	} else {
		values["assignee"] = nil
	}
	return w.tx.Model(&itemRow{}).Where("id = ?", id).Updates(values).Error
}

func (w *writer) writeDuration(item itemRow, eventID EventID, at time.Time) error {
	rows, err := w.fetchItemEvents(item.ID)
	if err != nil {
		return err
	}
	events := make([]bookEvent, len(rows))
	index := -1
	for i, row := range rows {
		events[i] = row.bookEvent()
		if row.ID == eventID {
			index = i
		}
	}
	if index < 0 {
		return fmt.Errorf("ledger: event %d is missing after insert", eventID)
	}
	flags := statusEvents(events)
	if !flags[index] || events[index].Backfilled {
		return nil
	}
	prev := -1
	for i := index - 1; i >= 0; i-- {
		if flags[i] {
			prev = i
			break
		}
	}
	if prev < 0 {
		return nil
	}
	name, d, ok := duration(events[prev], events[index])
	if !ok {
		return nil
	}
	itemID := item.ID
	return w.tx.Create(&metricRow{
		ProjectID: item.ProjectID,
		ItemID:    &itemID,
		Name:      name,
		Value:     d.Seconds(),
		At:        at,
	}).Error
}

func (w *writer) writeEventCauses(eventID EventID, causes []Cause) error {
	if len(causes) == 0 {
		return nil
	}
	type causeKey struct {
		kind string
		ref  int64
	}
	seen := make(map[causeKey]bool, len(causes))
	rows := make([]eventCauseRow, 0, len(causes))
	for _, cause := range causes {
		key := causeKey{kind: cause.Kind, ref: cause.ID}
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, eventCauseRow{
			EventID:  eventID,
			Position: len(rows) + 1,
			Kind:     cause.Kind,
			Ref:      cause.ID,
		})
	}
	const batchSize = 200
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		batchRows := rows[start:end]
		if err := w.tx.Create(&batchRows).Error; err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) writeSegmentCommits(eventID EventID, commits []string) error {
	if len(commits) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(commits))
	rows := make([]segmentCommitRow, 0, len(commits))
	for _, commit := range commits {
		if commit == "" || seen[commit] {
			continue
		}
		seen[commit] = true
		rows = append(rows, segmentCommitRow{EventID: eventID, Commit: commit})
	}
	if len(rows) == 0 {
		return nil
	}
	const batchSize = 500
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		batchRows := rows[start:end]
		if err := w.tx.Create(&batchRows).Error; err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) note(c Change) error {
	ws := w.st()
	switch c.Kind {
	case ChangeEvent:
		var data EventData
		if len(c.Data) > 0 {
			if err := json.Unmarshal(c.Data, &data); err != nil {
				return fmt.Errorf("ledger: decoding event change data: %w", err)
			}
		}
		ws.changed[c.Item] = cause{Event: data.Event}
		switch data.Event {
		case EventBoarded, EventSubmitted, EventLanded:
			ws.wakeLanding = true
		}
		if data.Event == EventLanded {
			ws.wakeTraces = true
		}
	case ChangeEventDeleted:
		var data EventDeletedData
		if len(c.Data) > 0 {
			if err := json.Unmarshal(c.Data, &data); err != nil {
				return fmt.Errorf("ledger: decoding event-deleted change data: %w", err)
			}
		}
		ws.changed[c.Item] = cause{Event: data.Event, Deleted: true}
		ws.wakeLanding = true
		ws.wakeTraces = true
	case ChangeEventCorrected:
		if len(c.Data) > 0 {
			var data EventCorrectedData
			if err := json.Unmarshal(c.Data, &data); err != nil {
				return fmt.Errorf("ledger: decoding event-corrected change data: %w", err)
			}
			if containsString(data.Fields, "base") {
				ws.wakeTraces = true
			}
		}
	case ChangeItemUpdated:
		ws.changed[c.Item] = cause{}
	case ChangeAgentLinked, ChangeAgentUnlinked:
		// Agent link changes affect no derived state in the ledger.
	}
	if _, err := w.appendChange(c); err != nil {
		return err
	}
	ws.changedAny = true
	return nil
}

func (w *writer) appendChange(c Change) (int64, error) {
	row := changeRow{
		ProjectID: c.Project,
		Kind:      c.Kind,
		At:        w.at,
		Data:      string(c.Data),
	}
	if c.Item != 0 {
		item := c.Item
		row.ItemID = &item
	}
	if c.Ref != 0 {
		ref := c.Ref
		row.Ref = &ref
	}
	if w.by != 0 {
		by := w.by
		row.By = &by
	}
	if err := w.tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return row.Seq, nil
}

func (w *writer) fetchWriterItem(id ItemID) (itemRow, bool, error) {
	var rows []itemRow
	if err := w.tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return itemRow{}, false, err
	}
	if len(rows) == 0 {
		return itemRow{}, false, nil
	}
	return rows[0], true, nil
}

func (w *writer) fetchEventRows(id EventID) ([]eventRow, error) {
	var rows []eventRow
	if err := w.tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (w *writer) fetchLastPosition(item ItemID) ([]eventRow, error) {
	var rows []eventRow
	if err := w.tx.Select("position").Where("item_id = ?", item).
		Order("position DESC").Limit(1).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (w *writer) fetchItemEvents(item ItemID) ([]eventRow, error) {
	var rows []eventRow
	if err := w.tx.Where("item_id = ?", item).Order("position ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func writeMergeBook(dst *book, src book, waiters map[ItemID]bool) {
	if dst.Items == nil {
		dst.Items = make(map[ItemID]bookItem)
	}
	for id, item := range src.Items {
		if _, ok := dst.Items[id]; !ok {
			dst.Items[id] = item
		}
	}
	type depKey struct {
		waiter, on ItemID
		until      Event
		blocks     Step
	}
	seen := make(map[depKey]bool, len(dst.Deps))
	for _, dep := range dst.Deps {
		seen[depKey{waiter: dep.Waiter, on: dep.On, until: dep.Until, blocks: dep.Blocks}] = true
	}
	for _, dep := range src.Deps {
		if !waiters[dep.Waiter] {
			continue
		}
		key := depKey{waiter: dep.Waiter, on: dep.On, until: dep.Until, blocks: dep.Blocks}
		if seen[key] {
			continue
		}
		seen[key] = true
		dst.Deps = append(dst.Deps, dep)
	}
}

func writeUniqueIDs(ids ...ItemID) []ItemID {
	seen := make(map[ItemID]bool, len(ids))
	out := make([]ItemID, 0, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func writeIDValues(ids []ItemID) []int64 {
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

func writeTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func writeSessionPtr(id session.SessionID) *session.SessionID {
	if id == 0 {
		return nil
	}
	value := id
	return &value
}

func writeSessionValue(id *session.SessionID) session.SessionID {
	if id == nil {
		return 0
	}
	return *id
}
