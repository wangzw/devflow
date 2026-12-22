package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

type ledgerDependencyInput struct {
	On     string `json:"on" required:"true" description:"Item waited for, written as an item reference (such as 12, #41 or example/app#41); #41 refers to the project given in project for this call, or the session's default project when project is not given or omitted"`
	Until  string `json:"until" required:"true" description:"Event waited for; for a waited Task use completed, for a Unit use started, submitted, approved, boarded, landed, completed, and for a Work item use started, completed"`
	Blocks string `json:"blocks" required:"true" description:"Blocked step: start or board; board is only for Units"`
	Reason string `json:"reason" required:"true" description:"Reason for waiting"`
}

func (in *ledgerDependencyInput) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "on", "until", "blocks", "reason"); err != nil {
		return err
	}
	type plain ledgerDependencyInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*in = ledgerDependencyInput(decoded)
	return nil
}

type dependencyInput = ledgerDependencyInput

func dependencyUntilValues(kind Kind) []Event {
	switch kind {
	case KindTask:
		return []Event{EventCompleted}
	case KindUnit:
		return []Event{EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded, EventCompleted}
	case KindWorkItem:
		return []Event{EventStarted, EventCompleted}
	}
	return nil
}

func dependencyUntilAllowed(kind Kind, until Event) bool {
	for _, allowed := range dependencyUntilValues(kind) {
		if allowed == until {
			return true
		}
	}
	return false
}

func dependencyUntilList(kind Kind) string {
	values := dependencyUntilValues(kind)
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = string(value)
	}
	return strings.Join(parts, ", ")
}

func checkDependency(waiter Item, on Item, d dependencyInput) error {
	if waiter.Kind == KindTask {
		return apperr.New(apperr.InvalidArgument, "item %d (%s %q) is a task; tasks cannot have dependencies, write them on its units",
			waiter.ID, waiter.Kind.Label(), waiter.Title)
	}
	if waiter.Kind != KindUnit && waiter.Kind != KindWorkItem {
		return apperr.New(apperr.InvalidArgument, "item %d has kind %q and cannot have dependencies", waiter.ID, string(waiter.Kind))
	}
	if strings.TrimSpace(d.On) == "" {
		return apperr.New(apperr.InvalidArgument, "dependency is missing required field on")
	}
	if d.Until == "" {
		return apperr.New(apperr.InvalidArgument, "dependency is missing required field until")
	}
	if d.Blocks == "" {
		return apperr.New(apperr.InvalidArgument, "dependency is missing required field blocks")
	}
	if strings.TrimSpace(d.Reason) == "" {
		return apperr.New(apperr.InvalidArgument, "dependency reason cannot be empty")
	}
	if !dependencyUntilAllowed(on.Kind, Event(d.Until)) {
		return apperr.New(apperr.InvalidArgument, "dependency until %q cannot be used for the waited %s; allowed values are %s",
			d.Until, on.Kind.Label(), dependencyUntilList(on.Kind))
	}
	switch Step(d.Blocks) {
	case StepStart:
	case StepBoard:
		if waiter.Kind != KindUnit {
			return apperr.New(apperr.InvalidArgument, "%s cannot have blocks set to board; only start is allowed", waiter.Kind.Label())
		}
	default:
		return apperr.New(apperr.InvalidArgument, "dependency blocks must be start or board, got %q", d.Blocks)
	}
	return nil
}

type cycleDepKey struct {
	waiter, on ItemID
	until      Event
	blocks     Step
}

func (s *service) checkCycle(tx *gorm.DB, changed []ItemID, created map[ItemID]int) error {
	pending := writeUniqueIDs(changed...)
	if len(pending) == 0 {
		return nil
	}

	loaded := make(map[ItemID]itemRow)
	events := make(map[ItemID][]bookEvent)
	var depRows []dependencyRow
	seenDep := make(map[cycleDepKey]bool)
	processed := make(map[ItemID]bool)

	for len(pending) > 0 {
		batch := make([]ItemID, 0, len(pending))
		for _, id := range pending {
			if !processed[id] {
				batch = append(batch, id)
			}
		}
		pending = nil
		if len(batch) == 0 {
			break
		}
		sort.Slice(batch, func(i, j int) bool { return batch[i] < batch[j] })

		missing := make([]ItemID, 0, len(batch))
		for _, id := range batch {
			if _, ok := loaded[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			found := make(map[ItemID]bool, len(missing))
			if err := forEachIDChunk(missing, func(chunk []ItemID) error {
				var rows []itemRow
				if err := tx.Where("id IN ?", writeIDValues(chunk)).Find(&rows).Error; err != nil {
					return fmt.Errorf("ledger: loading cycle items: %w", err)
				}
				for _, row := range rows {
					loaded[row.ID] = row
					found[row.ID] = true
				}
				return nil
			}); err != nil {
				return err
			}
			for _, id := range missing {
				if !found[id] {
					return apperr.New(apperr.NotFound, "item %d does not exist", id)
				}
			}
		}

		var batchEvents []eventRow
		if err := forEachIDChunk(batch, func(chunk []ItemID) error {
			var rows []eventRow
			if err := tx.Where("item_id IN ?", writeIDValues(chunk)).
				Order("item_id ASC, position ASC").Find(&rows).Error; err != nil {
				return fmt.Errorf("ledger: loading cycle events: %w", err)
			}
			batchEvents = append(batchEvents, rows...)
			return nil
		}); err != nil {
			return err
		}
		for _, row := range batchEvents {
			events[row.ItemID] = append(events[row.ItemID], row.bookEvent())
		}

		nextSet := make(map[ItemID]bool)
		enqueue := func(id ItemID) {
			if id == 0 || processed[id] || nextSet[id] {
				return
			}
			nextSet[id] = true
		}

		openIDs := make([]ItemID, 0, len(batch))
		for _, id := range batch {
			if !depItemEnded(bookItem{Events: events[id]}) {
				openIDs = append(openIDs, id)
			}
		}

		if len(openIDs) > 0 {
			var itemDeps []dependencyRow
			if err := forEachIDChunk(openIDs, func(chunk []ItemID) error {
				var rows []dependencyRow
				if err := tx.Where("item_id IN ?", writeIDValues(chunk)).Find(&rows).Error; err != nil {
					return fmt.Errorf("ledger: loading cycle dependencies: %w", err)
				}
				itemDeps = append(itemDeps, rows...)
				return nil
			}); err != nil {
				return err
			}
			for _, dep := range itemDeps {
				key := cycleDepKey{waiter: dep.ItemID, on: dep.DependsOn, until: dep.Until, blocks: dep.Blocks}
				if !seenDep[key] {
					seenDep[key] = true
					depRows = append(depRows, dep)
				}
				enqueue(dep.DependsOn)
			}

			for _, id := range openIDs {
				row := loaded[id]
				if row.Kind == KindWorkItem && row.Parent != nil && *row.Parent != 0 {
					enqueue(*row.Parent)
				}
			}

			var children []itemRow
			if err := forEachIDChunk(openIDs, func(chunk []ItemID) error {
				var rows []itemRow
				if err := tx.Where("parent IN ? AND kind IN ?", writeIDValues(chunk), []Kind{KindUnit, KindWorkItem}).
					Find(&rows).Error; err != nil {
					return fmt.Errorf("ledger: loading cycle children: %w", err)
				}
				children = append(children, rows...)
				return nil
			}); err != nil {
				return err
			}
			for _, child := range children {
				enqueue(child.ID)
			}
		}

		for _, id := range batch {
			processed[id] = true
		}
		for id := range nextSet {
			pending = append(pending, id)
		}
	}

	b := book{
		Items: make(map[ItemID]bookItem, len(loaded)),
		Deps:  make([]bookDep, 0, len(depRows)),
	}
	for id, row := range loaded {
		var parent ItemID
		if row.Parent != nil {
			parent = *row.Parent
		}
		b.Items[id] = bookItem{
			ID:      row.ID,
			Parent:  parent,
			Project: row.ProjectID,
			Kind:    row.Kind,
			Owner:   writeSessionValue(row.Owner),
			Events:  events[id],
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

	ring, ok := cycle(b, nil)
	if !ok {
		return nil
	}
	labels := make([]string, len(ring))
	names := make(map[external.ProjectID]string)
	for i, id := range ring {
		row := loaded[id]
		projectName := ""
		if _, isNew := created[id]; !isNew && row.Issue != nil {
			name, ok := names[row.ProjectID]
			if !ok {
				project, err := s.external.Get(tx, row.ProjectID)
				if err != nil {
					return fmt.Errorf("ledger: loading project %d for cycle: %w", row.ProjectID, err)
				}
				if project.Name == "" {
					return fmt.Errorf("ledger: project %d has no name", row.ProjectID)
				}
				name = project.Name
				names[row.ProjectID] = name
			}
			projectName = name
		}
		labels[i] = cycleItemLabel(row, created, projectName)
	}
	return apperr.New(apperr.DependencyCycle, "dependency cycle: %s", strings.Join(labels, ", "))
}

func cycleItemLabel(row itemRow, created map[ItemID]int, projectName string) string {
	if pos, ok := created[row.ID]; ok {
		return fmt.Sprintf("position %d (items[%d], %s %q)", pos+1, pos, row.Kind.Label(), row.Title)
	}
	if row.Issue != nil {
		return fmt.Sprintf("item %d (%s %q, %s#%d)", row.ID, row.Kind.Label(), row.Title, projectName, *row.Issue)
	}
	return fmt.Sprintf("item %d (%s %q)", row.ID, row.Kind.Label(), row.Title)
}
