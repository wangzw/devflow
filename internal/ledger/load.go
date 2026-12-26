package ledger

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

// Get returns the item with the given ID. It returns not-found when no item
// has that ID.
func (s *service) Get(tx *gorm.DB, id ItemID) (Item, error) {
	items, err := s.loadItemsStatus(tx, []ItemID{id})
	if err != nil {
		return Item{}, err
	}
	return items[0], nil
}

// GetMany returns the items with the given IDs keyed by ID. It returns an empty
// map for an empty IDs slice, merges duplicate IDs, and returns not-found
// without partial results when any ID does not exist.
func (s *service) GetMany(tx *gorm.DB, ids []ItemID) (map[ItemID]Item, error) {
	out := make(map[ItemID]Item)
	if len(ids) == 0 {
		return out, nil
	}
	items, err := s.loadItemsStatus(tx, ids)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		out[item.ID] = item
	}
	return out, nil
}

// Origins returns the recorded defect origins of the given units keyed by item
// ID. It joins the caller's transaction and never commits.
func (s *service) Origins(tx *gorm.DB, ids []ItemID) (map[ItemID]DefectOrigin, error) {
	return loadDefectOrigins(tx, loadUniqueIDs(ids))
}

// ByIssue returns the item recorded for the issue number in the project. It
// returns not-recorded when no item has that issue.
func (s *service) ByIssue(tx *gorm.DB, project external.ProjectID, number int) (Item, error) {
	var rows []itemRow
	err := tx.Where("project_id = ? AND issue = ?", project, number).Limit(1).Find(&rows).Error
	if err != nil {
		return Item{}, fmt.Errorf("ledger: finding item by issue: %w", err)
	}
	if len(rows) == 0 {
		projectRow, projectErr := s.external.Get(tx, project)
		if projectErr != nil {
			return Item{}, projectErr
		}
		return Item{}, apperr.New(apperr.NotRecorded, "issue %s#%d is not recorded", projectRow.Name, number)
	}
	return s.Get(tx, rows[0].ID)
}

// loadBook returns the items, events, dependencies and UnmetSince that derive
// needs for ids. Any ID that does not exist returns not-found.
func (s *service) loadBook(tx *gorm.DB, ids ...ItemID) (book, error) {
	state, err := s.loadState(tx, ids)
	if err != nil {
		return book{}, err
	}
	return state.book, nil
}

// loadItems returns the items with the given IDs in the same order, with the
// derived fields filled in and work items using their unit's owner and
// assignee. Any ID that does not exist returns not-found.
func (s *service) loadItems(tx *gorm.DB, ids ...ItemID) ([]Item, error) {
	state, err := s.loadState(tx, ids)
	if err != nil {
		return nil, err
	}
	return loadItemsFromState(state, ids)
}

func loadItemsFromState(state loadedLedger, ids []ItemID) ([]Item, error) {
	items := make([]Item, 0, len(ids))
	for _, id := range ids {
		row, ok := state.rows[id]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		d := derive(state.book, id)
		items = append(items, itemFromDerived(row, state.rows, d))
	}
	return items, nil
}

func itemFromDerived(row itemRow, rows map[ItemID]itemRow, d derived) Item {
	item := Item{
		ID:            row.ID,
		Parent:        loadItemIDValue(row.Parent),
		Project:       row.ProjectID,
		Kind:          row.Kind,
		Title:         row.Title,
		Issue:         loadIntValue(row.Issue),
		Branch:        d.Branch,
		Owner:         loadSessionIDValue(row.Owner),
		Assignee:      d.Assignee,
		Status:        d.Status,
		StatusAt:      d.StatusAt,
		StepStartedAt: d.StepStartedAt,
		Ended:         d.Ended,
		EndedAt:       d.EndedAt,
		Dispatched:    d.Dispatched,
	}
	if row.Kind == KindWorkItem {
		if unitRow, ok := rows[item.Parent]; ok {
			item.Owner = loadSessionIDValue(unitRow.Owner)
		}
	}
	return item
}

// loadItemsStatus returns the items with the given IDs in order, deriving only
// the fields a read of the items needs. Any ID that does not exist returns
// not-found.
func (s *service) loadItemsStatus(tx *gorm.DB, ids []ItemID) ([]Item, error) {
	ordered := loadUniqueIDs(ids)
	if len(ordered) == 0 {
		return []Item{}, nil
	}
	rows, err := loadItemRows(tx, ordered)
	if err != nil {
		return nil, err
	}
	return loadItemsStatusFromRows(tx, rows, ordered)
}

func loadItemsStatusFromRows(tx *gorm.DB, rows map[ItemID]itemRow, ordered []ItemID) ([]Item, error) {
	return loadItemsStatusWithFacts(tx, rows, ordered, loadStatusFacts)
}

func loadItemsStatusForList(tx *gorm.DB, rows map[ItemID]itemRow, ordered []ItemID) ([]Item, error) {
	return loadItemsStatusWithFacts(tx, rows, ordered, loadStatusFactsQuery)
}

func loadItemsStatusWithFacts(
	tx *gorm.DB,
	rows map[ItemID]itemRow,
	ordered []ItemID,
	loadFacts func(*gorm.DB, []ItemID) (map[ItemID]statusFacts, error),
) ([]Item, error) {
	allRows, err := loadItemParentRows(tx, rows)
	if err != nil {
		return nil, err
	}
	allIDs := make([]ItemID, 0, len(allRows))
	for id := range allRows {
		allIDs = append(allIDs, id)
	}
	sort.Slice(allIDs, func(i, j int) bool { return allIDs[i] < allIDs[j] })
	facts, err := loadFacts(tx, allIDs)
	if err != nil {
		return nil, err
	}
	needed := make([]EventID, 0, len(allRows)*2)
	for id, row := range allRows {
		f := facts[id]
		needed = append(needed, f.statusID)
		switch row.Kind {
		case KindUnit:
			needed = append(needed, f.lastRepID, f.lastRepAfterID)
		case KindWorkItem:
			if row.Parent != nil {
				if unitFacts, ok := facts[*row.Parent]; ok {
					needed = append(needed, unitFacts.lastRepID)
				}
			}
		}
	}
	times, err := loadEventTimes(tx, needed)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(ordered))
	for _, id := range ordered {
		row, ok := rows[id]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		items = append(items, itemFromStatusFacts(row, allRows, facts, times))
	}
	return items, nil
}

func loadItemRows(tx *gorm.DB, ids []ItemID) (map[ItemID]itemRow, error) {
	rows := make(map[ItemID]itemRow, len(ids))
	if len(ids) == 0 {
		return rows, nil
	}
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		var found []itemRow
		if err := tx.Where("id IN ?", loadInt64Items(chunk)).Find(&found).Error; err != nil {
			return fmt.Errorf("ledger: loading items: %w", err)
		}
		for _, row := range found {
			rows[row.ID] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func loadItemParentRows(tx *gorm.DB, rows map[ItemID]itemRow) (map[ItemID]itemRow, error) {
	all := make(map[ItemID]itemRow, len(rows))
	pending := make([]ItemID, 0)
	for id, row := range rows {
		all[id] = row
		if row.Kind == KindWorkItem && row.Parent != nil && *row.Parent != 0 {
			pending = append(pending, *row.Parent)
		}
	}
	for len(pending) > 0 {
		sort.Slice(pending, func(i, j int) bool { return pending[i] < pending[j] })
		next := make([]ItemID, 0, len(pending))
		for i, id := range pending {
			if i > 0 && id == pending[i-1] {
				continue
			}
			if _, ok := all[id]; ok {
				continue
			}
			next = append(next, id)
		}
		if len(next) == 0 {
			break
		}
		fetched, err := loadItemRows(tx, next)
		if err != nil {
			return nil, err
		}
		for _, id := range next {
			row, ok := fetched[id]
			if !ok {
				return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
			}
			all[id] = row
		}
		pending = pending[:0]
		for _, id := range next {
			row := all[id]
			if row.Kind == KindWorkItem && row.Parent != nil && *row.Parent != 0 {
				if _, ok := all[*row.Parent]; !ok {
					pending = append(pending, *row.Parent)
				}
			}
		}
	}
	return all, nil
}

type statusFacts struct {
	status         Event
	statusID       EventID
	prevStatus     Event
	prevStatusID   EventID
	branch         string
	assignee       session.SessionID
	dispatched     bool
	lastRepID      EventID
	lastRepAfterID EventID
}

type statusAccumulator struct {
	out        map[ItemID]statusFacts
	current    ItemID
	facts      statusFacts
	dispatched bool
	have       bool
}

func newStatusAccumulator(size int) *statusAccumulator {
	return &statusAccumulator{out: make(map[ItemID]statusFacts, size)}
}

func (a *statusAccumulator) flush() {
	if a.have {
		a.facts.dispatched = a.dispatched
		a.out[a.current] = a.facts
	}
}

func (a *statusAccumulator) add(item ItemID, id EventID, event Event, branch string, assignee session.SessionID) {
	if !a.have || item != a.current {
		a.flush()
		a.current = item
		a.facts = statusFacts{}
		a.dispatched = false
		a.have = true
	}
	changed := false
	switch event {
	case EventCreated, EventReopened:
		a.dispatched = false
		changed = true
	case EventReplanned:
	case EventDispatched:
		if a.dispatched {
			a.facts.lastRepID = id
			a.facts.lastRepAfterID = id
		} else {
			changed = true
			a.dispatched = true
		}
		a.facts.assignee = assignee
	default:
		changed = true
	}
	if event == EventStarted && branch != "" {
		a.facts.branch = branch
	}
	if changed {
		a.facts.prevStatus = a.facts.status
		a.facts.prevStatusID = a.facts.statusID
		a.facts.status = event
		a.facts.statusID = id
		a.facts.lastRepAfterID = 0
	}
}

func (a *statusAccumulator) result() map[ItemID]statusFacts {
	a.flush()
	return a.out
}

// loadStatusFacts derives the status-relevant facts of each item from its
// undeleted events in position order.
func loadStatusFacts(tx *gorm.DB, ids []ItemID) (map[ItemID]statusFacts, error) {
	if len(ids) == 0 {
		return map[ItemID]statusFacts{}, nil
	}
	acc := newStatusAccumulator(len(ids))
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		sqlQuery := "SELECT id, item_id, event, COALESCE(branch, ''), COALESCE(assignee, 0) FROM events " +
			"WHERE deleted_at IS NULL AND item_id IN (" + loadPlaceholders(len(chunk)) + ") ORDER BY item_id, position"
		rows, err := tx.Raw(sqlQuery, loadAnyIDs(chunk)...).Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				id       int64
				itemID   int64
				event    Event
				branch   string
				assignee int64
			)
			if err := rows.Scan(&id, &itemID, &event, &branch, &assignee); err != nil {
				return fmt.Errorf("ledger: loading events: %w", err)
			}
			acc.add(ItemID(itemID), EventID(id), event, branch, session.SessionID(assignee))
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return acc.result(), nil
}

func loadStatusFactsQuery(tx *gorm.DB, ids []ItemID) (map[ItemID]statusFacts, error) {
	if len(ids) == 0 {
		return map[ItemID]statusFacts{}, nil
	}
	acc := newStatusAccumulator(len(ids))
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		var rows []eventRow
		err := tx.Select("id, item_id, event, branch, assignee").
			Where("deleted_at IS NULL AND item_id IN ?", loadInt64Items(chunk)).
			Order("item_id, position").Find(&rows).Error
		if err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		for _, row := range rows {
			acc.add(row.ItemID, row.ID, row.Event, row.Branch, loadSessionIDValue(row.Assignee))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return acc.result(), nil
}

func loadEventTimes(tx *gorm.DB, ids []EventID) (map[EventID]time.Time, error) {
	out := make(map[EventID]time.Time, len(ids))
	nonZero := make([]EventID, 0, len(ids))
	for _, id := range ids {
		if id != 0 {
			nonZero = append(nonZero, id)
		}
	}
	err := forEachIDChunk(nonZero, func(chunk []EventID) error {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = int64(id)
		}
		sqlQuery := "SELECT id, at FROM events WHERE id IN (" + loadPlaceholders(len(chunk)) + ")"
		rows, err := tx.Raw(sqlQuery, args...).Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				id int64
				at time.Time
			)
			if err := rows.Scan(&id, &at); err != nil {
				return fmt.Errorf("ledger: loading events: %w", err)
			}
			out[EventID(id)] = at.UTC()
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func itemFromStatusFacts(
	row itemRow,
	rows map[ItemID]itemRow,
	facts map[ItemID]statusFacts,
	times map[EventID]time.Time,
) Item {
	f := facts[row.ID]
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
	switch row.Kind {
	case KindTask:
		d.Assignee = 0
		d.Dispatched = false
	case KindUnit:
		if at := times[f.lastRepAfterID]; at.After(d.StepStartedAt) {
			d.StepStartedAt = at
		}
	case KindWorkItem:
		if row.Parent != nil {
			if unitFacts, ok := facts[*row.Parent]; ok {
				d.Assignee = unitFacts.assignee
				d.Dispatched = unitFacts.dispatched
				if at := times[unitFacts.lastRepID]; at.After(d.StepStartedAt) {
					d.StepStartedAt = at
				}
			}
		}
	}
	return itemFromDerived(row, rows, d)
}

func loadEventKinds(tx *gorm.DB, ids []ItemID) (map[ItemID][]bookEvent, error) {
	out := make(map[ItemID][]bookEvent, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		sqlQuery := "SELECT item_id, event, deleted_at FROM events " +
			"WHERE item_id IN (" + loadPlaceholders(len(chunk)) + ") ORDER BY item_id, position"
		rows, err := tx.Raw(sqlQuery, loadAnyIDs(chunk)...).Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				itemID    int64
				event     Event
				deletedAt sql.NullTime
			)
			if err := rows.Scan(&itemID, &event, &deletedAt); err != nil {
				return fmt.Errorf("ledger: loading events: %w", err)
			}
			id := ItemID(itemID)
			out[id] = append(out[id], bookEvent{Event: event, Deleted: deletedAt.Valid})
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func loadPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func loadAnyIDs(ids []ItemID) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

type loadedLedger struct {
	book book
	rows map[ItemID]itemRow
}

// loadState reads the closure derive needs for ids: the requested items, their
// dependencies and dependency targets, work items' units, requested tasks'
// units, all their events and UnmetSince. It does not follow dependencies of
// dependency targets or units.
func (s *service) loadState(tx *gorm.DB, ids []ItemID) (loadedLedger, error) {
	requested := loadUniqueIDs(ids)
	empty := loadedLedger{
		book: book{Items: make(map[ItemID]bookItem)},
		rows: make(map[ItemID]itemRow),
	}
	if len(requested) == 0 {
		return empty, nil
	}

	requestedSet := make(map[ItemID]bool, len(requested))
	for _, id := range requested {
		requestedSet[id] = true
	}

	rows := make(map[ItemID]itemRow)
	var depRows []dependencyRow
	pending := requested
	for len(pending) > 0 {
		toFetch := make([]ItemID, 0, len(pending))
		for _, id := range pending {
			if _, ok := rows[id]; !ok {
				toFetch = append(toFetch, id)
			}
		}
		if len(toFetch) == 0 {
			break
		}
		err := forEachIDChunk(toFetch, func(chunk []ItemID) error {
			var found []itemRow
			if err := tx.Where("id IN ?", loadInt64Items(chunk)).Find(&found).Error; err != nil {
				return fmt.Errorf("ledger: loading items: %w", err)
			}
			for _, row := range found {
				rows[row.ID] = row
			}
			return nil
		})
		if err != nil {
			return loadedLedger{}, err
		}
		for _, id := range toFetch {
			if _, ok := rows[id]; !ok {
				return loadedLedger{}, apperr.New(apperr.NotFound, "item %d does not exist", id)
			}
		}

		next := make(map[ItemID]bool)
		var taskIDs []ItemID
		var requestedHere []ItemID
		for _, id := range toFetch {
			row := rows[id]
			if requestedSet[id] {
				requestedHere = append(requestedHere, id)
			}
			if row.Kind == KindWorkItem && row.Parent != nil && *row.Parent != 0 {
				if _, ok := rows[*row.Parent]; !ok {
					next[*row.Parent] = true
				}
			}
			if row.Kind == KindTask && requestedSet[id] {
				taskIDs = append(taskIDs, row.ID)
			}
		}

		if len(taskIDs) > 0 {
			err := forEachIDChunk(taskIDs, func(chunk []ItemID) error {
				var units []itemRow
				if err := tx.Where("parent IN ? AND kind = ?", loadInt64Items(chunk), KindUnit).Find(&units).Error; err != nil {
					return fmt.Errorf("ledger: loading task units: %w", err)
				}
				for _, unit := range units {
					if _, ok := rows[unit.ID]; !ok {
						rows[unit.ID] = unit
					}
				}
				return nil
			})
			if err != nil {
				return loadedLedger{}, err
			}
		}

		if len(requestedHere) > 0 {
			var deps []dependencyRow
			err := forEachIDChunk(requestedHere, func(chunk []ItemID) error {
				var chunkDeps []dependencyRow
				if err := tx.Where("item_id IN ?", loadInt64Items(chunk)).
					Order("item_id, depends_on, until, blocks").Find(&chunkDeps).Error; err != nil {
					return fmt.Errorf("ledger: loading dependencies: %w", err)
				}
				deps = append(deps, chunkDeps...)
				return nil
			})
			if err != nil {
				return loadedLedger{}, err
			}
			sort.SliceStable(deps, func(i, j int) bool { return loadDepLess(deps[i], deps[j]) })
			depRows = append(depRows, deps...)
			for _, dep := range deps {
				if _, ok := rows[dep.DependsOn]; !ok {
					next[dep.DependsOn] = true
				}
			}
		}

		pending = pending[:0]
		for id := range next {
			if _, ok := rows[id]; !ok {
				pending = append(pending, id)
			}
		}
		sort.Slice(pending, func(i, j int) bool { return pending[i] < pending[j] })
	}

	allIDs := make([]ItemID, 0, len(rows))
	for id := range rows {
		allIDs = append(allIDs, id)
	}
	sort.Slice(allIDs, func(i, j int) bool { return allIDs[i] < allIDs[j] })

	var eventRows []eventRow
	err := forEachIDChunk(allIDs, func(chunk []ItemID) error {
		var chunkRows []eventRow
		if err := tx.Where("item_id IN ?", loadInt64Items(chunk)).
			Order("item_id, position").Find(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading events: %w", err)
		}
		eventRows = append(eventRows, chunkRows...)
		return nil
	})
	if err != nil {
		return loadedLedger{}, err
	}
	events := make(map[ItemID][]bookEvent, len(rows))
	for _, row := range eventRows {
		events[row.ItemID] = append(events[row.ItemID], row.bookEvent())
	}

	unmetSince, err := loadUnmetSince(tx, allIDs)
	if err != nil {
		return loadedLedger{}, err
	}
	return loadedLedger{book: buildBook(rows, depRows, events, unmetSince), rows: rows}, nil
}

func loadUnmetSince(tx *gorm.DB, ids []ItemID) (map[ItemID]map[Step]time.Time, error) {
	unmetSince := make(map[ItemID]map[Step]time.Time)
	if len(ids) == 0 {
		return unmetSince, nil
	}
	type unmetKey struct {
		item ItemID
		step Step
	}
	type latestChange struct {
		seq int64
		at  time.Time
	}
	latest := make(map[unmetKey]latestChange)
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		sqlQuery := "SELECT item_id, seq, at, data FROM ledger_changes " +
			"WHERE item_id IN (" + loadPlaceholders(len(chunk)) + ") AND kind = ?"
		args := append(loadAnyIDs(chunk), ChangeDependencyUnmet)
		rows, err := tx.Raw(sqlQuery, args...).Rows()
		if err != nil {
			return fmt.Errorf("ledger: loading dependency changes: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				itemID sql.NullInt64
				seq    int64
				at     time.Time
				data   string
			)
			if err := rows.Scan(&itemID, &seq, &at, &data); err != nil {
				return fmt.Errorf("ledger: loading dependency changes: %w", err)
			}
			if !itemID.Valid || data == "" {
				continue
			}
			var decoded DependencyData
			if err := json.Unmarshal([]byte(data), &decoded); err != nil {
				return fmt.Errorf("ledger: decoding dependency change %d: %w", seq, err)
			}
			if decoded.Step == "" {
				continue
			}
			key := unmetKey{item: ItemID(itemID.Int64), step: decoded.Step}
			if previous, ok := latest[key]; ok && seq <= previous.seq {
				continue
			}
			latest[key] = latestChange{seq: seq, at: at.UTC()}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("ledger: loading dependency changes: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for key, change := range latest {
		steps := unmetSince[key.item]
		if steps == nil {
			steps = make(map[Step]time.Time)
			unmetSince[key.item] = steps
		}
		steps[key.step] = change.at
	}
	return unmetSince, nil
}

func buildBook(
	rows map[ItemID]itemRow,
	depRows []dependencyRow,
	events map[ItemID][]bookEvent,
	unmetSince map[ItemID]map[Step]time.Time,
) book {
	b := book{
		Items: make(map[ItemID]bookItem, len(rows)),
		Deps:  make([]bookDep, 0, len(depRows)),
	}
	for id, row := range rows {
		b.Items[id] = bookItem{
			ID:                 row.ID,
			Parent:             loadItemIDValue(row.Parent),
			Project:            row.ProjectID,
			Kind:               row.Kind,
			Owner:              loadSessionIDValue(row.Owner),
			Events:             events[id],
			UnmetSince:         unmetSince[id],
			EndedStartMet:      row.EndedStartMet,
			EndedBoardMet:      row.EndedBoardMet,
			EndedChildrenEnded: row.EndedChildrenEnded,
		}
	}
	for _, dep := range depRows {
		b.Deps = append(b.Deps, bookDep{
			Waiter: dep.ItemID,
			On:     dep.DependsOn,
			Until:  dep.Until,
			Blocks: dep.Blocks,
			Reason: dep.Reason,
		})
	}
	return b
}

func loadBlockingClosure(tx *gorm.DB, requested []ItemID) (map[ItemID]itemRow, []dependencyRow, error) {
	requestedSet := make(map[ItemID]bool, len(requested))
	for _, id := range requested {
		requestedSet[id] = true
	}
	rows := make(map[ItemID]itemRow)
	var depRows []dependencyRow
	pending := append([]ItemID(nil), requested...)
	for len(pending) > 0 {
		toFetch := make([]ItemID, 0, len(pending))
		for _, id := range pending {
			if _, ok := rows[id]; !ok {
				toFetch = append(toFetch, id)
			}
		}
		if len(toFetch) == 0 {
			break
		}
		found, err := loadItemRows(tx, toFetch)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range toFetch {
			row, ok := found[id]
			if !ok {
				return nil, nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
			}
			rows[id] = row
		}
		next := make(map[ItemID]bool)
		var requestedHere []ItemID
		for _, id := range toFetch {
			row := rows[id]
			if requestedSet[id] {
				requestedHere = append(requestedHere, id)
			}
			if row.Kind == KindWorkItem && row.Parent != nil && *row.Parent != 0 {
				if _, ok := rows[*row.Parent]; !ok {
					next[*row.Parent] = true
				}
			}
		}
		if len(requestedHere) > 0 {
			var deps []dependencyRow
			err := forEachIDChunk(requestedHere, func(chunk []ItemID) error {
				var chunkDeps []dependencyRow
				if err := tx.Where("item_id IN ?", loadInt64Items(chunk)).
					Order("item_id, depends_on, until, blocks").Find(&chunkDeps).Error; err != nil {
					return fmt.Errorf("ledger: loading dependencies: %w", err)
				}
				deps = append(deps, chunkDeps...)
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
			sort.SliceStable(deps, func(i, j int) bool { return loadDepLess(deps[i], deps[j]) })
			depRows = append(depRows, deps...)
			for _, dep := range deps {
				if _, ok := rows[dep.DependsOn]; !ok {
					next[dep.DependsOn] = true
				}
			}
		}
		pending = pending[:0]
		for id := range next {
			if _, ok := rows[id]; !ok {
				pending = append(pending, id)
			}
		}
		sort.Slice(pending, func(i, j int) bool { return pending[i] < pending[j] })
	}
	return rows, depRows, nil
}

// loadBlockings derives the blocking of each requested item. Requested items
// load their dependencies and targets; dependency targets and work items load
// their units, but dependencies are not followed beyond dependency targets.
func (s *service) loadBlockings(tx *gorm.DB, requested []ItemID) (map[ItemID]*Blocking, error) {
	out := make(map[ItemID]*Blocking, len(requested))
	if len(requested) == 0 {
		return out, nil
	}
	rows, depRows, err := loadBlockingClosure(tx, requested)
	if err != nil {
		return nil, err
	}
	allIDs := make([]ItemID, 0, len(rows))
	for id := range rows {
		allIDs = append(allIDs, id)
	}
	sort.Slice(allIDs, func(i, j int) bool { return allIDs[i] < allIDs[j] })
	facts, err := loadStatusFacts(tx, allIDs)
	if err != nil {
		return nil, err
	}
	targetSet := make(map[ItemID]bool)
	for _, dep := range depRows {
		targetSet[dep.DependsOn] = true
	}
	targetIDs := make([]ItemID, 0, len(targetSet))
	for id := range targetSet {
		targetIDs = append(targetIDs, id)
	}
	sort.Slice(targetIDs, func(i, j int) bool { return targetIDs[i] < targetIDs[j] })
	targetEvents, err := loadEventKinds(tx, targetIDs)
	if err != nil {
		return nil, err
	}
	unmetSince, err := loadUnmetSince(tx, requested)
	if err != nil {
		return nil, err
	}
	depsByWaiter := make(map[ItemID][]dependencyRow, len(requested))
	for _, dep := range depRows {
		depsByWaiter[dep.ItemID] = append(depsByWaiter[dep.ItemID], dep)
	}
	needed := make([]EventID, 0, len(requested)*2)
	for _, id := range requested {
		f := facts[id]
		needed = append(needed, f.statusID, blockedStepEntryID(rows[id].Kind, f))
	}
	times, err := loadEventTimes(tx, needed)
	if err != nil {
		return nil, err
	}
	for _, id := range requested {
		row := rows[id]
		f := facts[id]
		step, ok := depBlockedStep(row.Kind, f.status)
		if !ok {
			out[id] = nil
			continue
		}
		deps := make([]Dependency, 0, len(depsByWaiter[id]))
		for _, dep := range depsByWaiter[id] {
			depMet := depMetEvents(targetEvents[dep.DependsOn], dep.Until)
			deps = append(deps, Dependency{
				On:       dep.DependsOn,
				Until:    dep.Until,
				Blocks:   dep.Blocks,
				Reason:   dep.Reason,
				Met:      depMet,
				NeverMet: !depMet && depNeverMetFacts(dep, rows, facts),
			})
		}
		sort.SliceStable(deps, func(i, j int) bool { return depSortLess(deps[i], deps[j]) })
		var unmet []Dependency
		for _, dep := range deps {
			if dep.Blocks == step && !dep.Met {
				unmet = append(unmet, dep)
			}
		}
		if len(unmet) == 0 {
			out[id] = nil
			continue
		}
		since := times[blockedStepEntryID(row.Kind, f)]
		if t, ok := unmetSince[id][step]; ok && t.After(since) {
			since = t
		}
		out[id] = &Blocking{Step: step, Dependencies: unmet, Since: since}
	}
	return out, nil
}

// blockedStepEntryID returns the event whose time starts the current blocked
// step, following depStepEntryAt.
func blockedStepEntryID(kind Kind, f statusFacts) EventID {
	if f.statusID == 0 {
		return 0
	}
	step, ok := depBlockedStep(kind, f.status)
	if !ok {
		return f.statusID
	}
	if f.status != EventDispatched {
		return f.statusID
	}
	if f.prevStatusID != 0 {
		if prevStep, prevOK := depBlockedStep(kind, f.prevStatus); prevOK && prevStep == step {
			return f.prevStatusID
		}
	}
	return f.statusID
}

func depNeverMetFacts(dep dependencyRow, rows map[ItemID]itemRow, facts map[ItemID]statusFacts) bool {
	target, ok := rows[dep.DependsOn]
	if !ok {
		return false
	}
	if deriveStatusEnded(facts[target.ID].status) {
		return true
	}
	if target.Kind == KindWorkItem && target.Parent != nil {
		if unit, ok := rows[*target.Parent]; ok {
			return deriveStatusEnded(facts[unit.ID].status)
		}
	}
	return false
}

func loadEventExtras(tx *gorm.DB, ids []EventID) (map[EventID][]Cause, map[EventID]map[string]float64, error) {
	causes := make(map[EventID][]Cause, len(ids))
	metrics := make(map[EventID]map[string]float64, len(ids))
	if len(ids) == 0 {
		return causes, metrics, nil
	}
	err := forEachIDChunk(ids, func(chunk []EventID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var causeRows []eventCauseRow
		if loadErr := tx.Where("event_id IN ?", values).
			Order("event_id ASC, position ASC").Find(&causeRows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading event causes: %w", loadErr)
		}
		for _, row := range causeRows {
			causes[row.EventID] = append(causes[row.EventID], Cause{Kind: row.Kind, ID: row.Ref})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	err = forEachIDChunk(ids, func(chunk []EventID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var metricRows []metricRow
		if loadErr := tx.Where("event_id IN ?", values).
			Order("event_id ASC, name ASC").Find(&metricRows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading event metrics: %w", loadErr)
		}
		for _, row := range metricRows {
			if row.EventID == nil {
				continue
			}
			id := *row.EventID
			if metrics[id] == nil {
				metrics[id] = make(map[string]float64)
			}
			metrics[id][row.Name] = row.Value
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		if causes[id] == nil {
			causes[id] = []Cause{}
		}
		if metrics[id] == nil {
			metrics[id] = map[string]float64{}
		}
	}
	return causes, metrics, nil
}

func loadEventCorrectedAt(tx *gorm.DB, ids []EventID) (map[EventID]time.Time, error) {
	out := make(map[EventID]time.Time, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := forEachIDChunk(ids, func(chunk []EventID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var rows []struct {
			EventID EventID   `gorm:"column:event_id"`
			At      time.Time `gorm:"column:at"`
		}
		if err := tx.Model(&correctionRow{}).
			Select("event_id, at").
			Where("event_id IN ?", values).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading event corrections: %w", err)
		}
		for _, row := range rows {
			at := row.At.UTC()
			if at.After(out[row.EventID]) {
				out[row.EventID] = at
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func loadDecisionCorrectedAt(tx *gorm.DB, ids []DecisionID) (map[DecisionID]time.Time, error) {
	out := make(map[DecisionID]time.Time, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := forEachIDChunk(ids, func(chunk []DecisionID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var rows []struct {
			DecisionID DecisionID `gorm:"column:decision_id"`
			At         time.Time  `gorm:"column:at"`
		}
		if err := tx.Model(&correctionRow{}).
			Select("decision_id, at").
			Where("decision_id IN ?", values).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading decision corrections: %w", err)
		}
		for _, row := range rows {
			at := row.At.UTC()
			if at.After(out[row.DecisionID]) {
				out[row.DecisionID] = at
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func validateTimeRange(from, to time.Time) (empty bool, err error) {
	if from.IsZero() != to.IsZero() {
		return false, apperr.New(apperr.InvalidArgument, "from and to must both be set or both be zero")
	}
	if from.IsZero() {
		return false, nil
	}
	return !to.After(from), nil
}

// loadWaitRows returns the waits matching f ordered by ID.
func loadWaitRows(tx *gorm.DB, f WaitFilter, now time.Time) ([]waitRow, error) {
	query := waitFilterQuery(tx, f, now)
	var rows []waitRow
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading waits: %w", err)
	}
	return rows, nil
}

func waitFilterQuery(tx *gorm.DB, f WaitFilter, now time.Time) *gorm.DB {
	query := tx.Model(&waitRow{})
	if f.ID != 0 {
		query = query.Where("id = ?", f.ID)
	}
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if f.Item != 0 {
		query = query.Where("item_id = ?", f.Item)
	}
	if f.Kind != "" {
		query = query.Where("kind = ?", f.Kind)
	}
	if f.StartedBy != 0 {
		query = query.Where("started_by = ?", f.StartedBy)
	}
	if f.Open != nil {
		if *f.Open {
			query = query.Where("ended_at IS NULL")
		} else {
			query = query.Where("ended_at IS NOT NULL")
		}
	}
	if !f.From.IsZero() {
		const startExpr = "CASE WHEN start_occurred_at IS NULL THEN started_at ELSE start_occurred_at END"
		const endExpr = "CASE WHEN ended_at IS NULL THEN ? WHEN end_occurred_at IS NULL THEN ended_at ELSE end_occurred_at END"
		query = query.Where(startExpr+" < ? AND "+endExpr+" >= ?", f.To.UTC(), now, f.From.UTC())
	}
	return query
}

// loadAgentLinks returns the agent links matching f ordered by ID.
func loadAgentLinks(tx *gorm.DB, f LinkFilter) ([]AgentLink, error) {
	var rows []agentLinkRow
	if len(f.Items) == 0 {
		if err := agentLinkFilterQuery(tx, f).Order("id ASC").Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("ledger: loading agent links: %w", err)
		}
	} else {
		err := forEachIDChunk(f.Items, func(chunk []ItemID) error {
			chunkFilter := f
			chunkFilter.Items = chunk
			var chunkRows []agentLinkRow
			if err := agentLinkFilterQuery(tx, chunkFilter).Order("id ASC").Find(&chunkRows).Error; err != nil {
				return fmt.Errorf("ledger: loading agent links: %w", err)
			}
			rows = append(rows, chunkRows...)
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	}
	out := make([]AgentLink, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.agentLink())
	}
	return out, nil
}

func agentLinkFilterQuery(tx *gorm.DB, f LinkFilter) *gorm.DB {
	query := tx.Model(&agentLinkRow{})
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if len(f.Items) > 0 {
		query = query.Where("item_id IN ?", loadInt64Items(f.Items))
	}
	if f.Kind != "" {
		query = query.Where("kind = ?", f.Kind)
	}
	if f.Ref != "" {
		query = query.Where("ref = ?", f.Ref)
	}
	if f.ID != 0 {
		query = query.Where("id = ?", f.ID)
	}
	if f.Active {
		query = query.Where("removed_at IS NULL")
	}
	return query
}

// loadOpenWait returns the earliest open wait matching w's identity: the same
// starter, project, item, kind, waited session, and waited item. Reason and
// occurrence times do not take part in the match.
func loadOpenWait(tx *gorm.DB, w Wait) (waitRow, bool, error) {
	query := tx.Model(&waitRow{}).
		Where("ended_at IS NULL AND started_by = ? AND project_id = ? AND kind = ?",
			w.StartedBy, w.Project, w.Kind)
	if w.Item != 0 {
		query = query.Where("item_id = ?", w.Item)
	} else {
		query = query.Where("item_id IS NULL")
	}
	if w.WaitedSession != 0 {
		query = query.Where("waited_session_id = ?", w.WaitedSession)
	} else {
		query = query.Where("waited_session_id IS NULL")
	}
	if w.WaitedItem != 0 {
		query = query.Where("waited_item_id = ?", w.WaitedItem)
	} else {
		query = query.Where("waited_item_id IS NULL")
	}
	var rows []waitRow
	if err := query.Order("id ASC").Limit(1).Find(&rows).Error; err != nil {
		return waitRow{}, false, fmt.Errorf("ledger: finding open wait: %w", err)
	}
	if len(rows) == 0 {
		return waitRow{}, false, nil
	}
	return rows[0], true, nil
}

func loadDepLess(a, b dependencyRow) bool {
	if a.ItemID != b.ItemID {
		return a.ItemID < b.ItemID
	}
	if a.DependsOn != b.DependsOn {
		return a.DependsOn < b.DependsOn
	}
	if a.Until != b.Until {
		return string(a.Until) < string(b.Until)
	}
	return string(a.Blocks) < string(b.Blocks)
}

func loadUniqueIDs(ids []ItemID) []ItemID {
	seen := make(map[ItemID]bool, len(ids))
	out := make([]ItemID, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func loadInt64Items(ids []ItemID) []int64 {
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

func loadItemIDValue(v *ItemID) ItemID {
	if v == nil {
		return 0
	}
	return *v
}

func loadSessionIDValue(v *session.SessionID) session.SessionID {
	if v == nil {
		return 0
	}
	return *v
}

func loadIntValue(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}
