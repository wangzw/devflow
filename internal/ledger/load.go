package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

// Get returns the item with the given ID. It returns not-found when no item
// has that ID.
func (s *service) Get(tx *gorm.DB, id ItemID) (Item, error) {
	items, err := s.loadItems(tx, id)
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
	items, err := s.loadItems(tx, loadUniqueIDs(ids)...)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		out[item.ID] = item
	}
	return out, nil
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
			if unitRow, ok := state.rows[item.Parent]; ok {
				item.Owner = loadSessionIDValue(unitRow.Owner)
			}
		}
		items = append(items, item)
	}
	return items, nil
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
		var found []itemRow
		if err := tx.Where("id IN ?", loadInt64Items(toFetch)).Find(&found).Error; err != nil {
			return loadedLedger{}, fmt.Errorf("ledger: loading items: %w", err)
		}
		for _, row := range found {
			rows[row.ID] = row
		}
		for _, id := range toFetch {
			if _, ok := rows[id]; !ok {
				return loadedLedger{}, apperr.New(apperr.NotFound, "item %d does not exist", id)
			}
		}

		next := make(map[ItemID]bool)
		var taskIDs []int64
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
				taskIDs = append(taskIDs, int64(row.ID))
			}
		}

		if len(taskIDs) > 0 {
			var units []itemRow
			if err := tx.Where("parent IN ? AND kind = ?", taskIDs, KindUnit).Find(&units).Error; err != nil {
				return loadedLedger{}, fmt.Errorf("ledger: loading task units: %w", err)
			}
			for _, unit := range units {
				if _, ok := rows[unit.ID]; !ok {
					rows[unit.ID] = unit
				}
			}
		}

		if len(requestedHere) > 0 {
			var deps []dependencyRow
			err := tx.Where("item_id IN ?", loadInt64Items(requestedHere)).
				Order("item_id, depends_on, until, blocks").Find(&deps).Error
			if err != nil {
				return loadedLedger{}, fmt.Errorf("ledger: loading dependencies: %w", err)
			}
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
	if err := tx.Where("item_id IN ?", loadInt64Items(allIDs)).
		Order("item_id, position").Find(&eventRows).Error; err != nil {
		return loadedLedger{}, fmt.Errorf("ledger: loading events: %w", err)
	}
	events := make(map[ItemID][]bookEvent, len(rows))
	for _, row := range eventRows {
		events[row.ItemID] = append(events[row.ItemID], row.bookEvent())
	}

	var changeRows []changeRow
	err := tx.Where("item_id IN ? AND kind = ?", loadInt64Items(allIDs), ChangeDependencyUnmet).
		Order("seq DESC").Find(&changeRows).Error
	if err != nil {
		return loadedLedger{}, fmt.Errorf("ledger: loading dependency changes: %w", err)
	}
	unmetSince := make(map[ItemID]map[Step]time.Time)
	for _, row := range changeRows {
		if row.ItemID == nil || row.Data == "" {
			continue
		}
		var data DependencyData
		if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
			return loadedLedger{}, fmt.Errorf("ledger: decoding dependency change %d: %w", row.Seq, err)
		}
		if data.Step == "" {
			continue
		}
		id := *row.ItemID
		steps := unmetSince[id]
		if steps == nil {
			steps = make(map[Step]time.Time)
			unmetSince[id] = steps
		}
		if _, seen := steps[data.Step]; seen {
			continue
		}
		steps[data.Step] = row.At.UTC()
	}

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
	return loadedLedger{book: b, rows: rows}, nil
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
