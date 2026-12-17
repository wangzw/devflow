package ledger

import "fmt"

const (
	planWorkItemsMetricName    = "plan-work-items"
	planLongestChainMetricName = "plan-longest-chain"
	planFirstBatchMetricName   = "plan-first-batch"
)

type planSizeCounts struct {
	workItems    int
	longestChain int
	firstBatch   int
}

func (w *writer) recordPlanSize(unit itemRow, eventID EventID) error {
	counts, err := w.planSize(unit)
	if err != nil {
		return err
	}
	itemID := unit.ID
	event := eventID
	rows := []metricRow{
		{
			ProjectID: unit.ProjectID,
			ItemID:    &itemID,
			EventID:   &event,
			Name:      planWorkItemsMetricName,
			Value:     float64(counts.workItems),
			At:        w.at,
		},
		{
			ProjectID: unit.ProjectID,
			ItemID:    &itemID,
			EventID:   &event,
			Name:      planLongestChainMetricName,
			Value:     float64(counts.longestChain),
			At:        w.at,
		},
		{
			ProjectID: unit.ProjectID,
			ItemID:    &itemID,
			EventID:   &event,
			Name:      planFirstBatchMetricName,
			Value:     float64(counts.firstBatch),
			At:        w.at,
		},
	}
	if err := w.tx.Create(&rows).Error; err != nil {
		return fmt.Errorf("ledger: recording plan size metrics: %w", err)
	}
	return nil
}

func (w *writer) planSize(unit itemRow) (planSizeCounts, error) {
	var children []itemRow
	if err := w.tx.Select("id").Where("parent = ? AND kind = ?", unit.ID, KindWorkItem).
		Order("id ASC").Find(&children).Error; err != nil {
		return planSizeCounts{}, fmt.Errorf("ledger: loading work items for unit %d: %w", unit.ID, err)
	}
	if len(children) == 0 {
		return planSizeCounts{}, nil
	}
	ids := make([]ItemID, len(children))
	for i, child := range children {
		ids[i] = child.ID
	}
	b, err := w.s.loadBook(w.tx, ids...)
	if err != nil {
		return planSizeCounts{}, err
	}

	return planSizeFromBook(b, ids), nil
}

func planSizeFromBook(b book, workItems []ItemID) planSizeCounts {
	active := make(map[ItemID]bool, len(workItems))
	for _, id := range workItems {
		item, ok := b.Items[id]
		if !ok {
			panic(fmt.Sprintf("ledger: derive: missing item %d", id))
		}
		if item.Kind == KindWorkItem {
			if _, ok := b.Items[item.Parent]; !ok {
				panic(fmt.Sprintf("ledger: derive: missing unit %d for work item %d", item.Parent, id))
			}
		}
		if deriveStatusScanItem(item).status != EventWithdrawn {
			active[id] = true
		}
	}
	if len(active) == 0 {
		return planSizeCounts{}
	}

	edges := make(map[ItemID]map[ItemID]bool, len(active))
	for id := range active {
		edges[id] = make(map[ItemID]bool)
	}
	for _, dep := range b.Deps {
		on, ok := b.Items[dep.On]
		if !ok {
			panic(fmt.Sprintf("ledger: derive: item %d depends on missing item %d", dep.Waiter, dep.On))
		}
		if on.Kind == KindWorkItem {
			if _, ok := b.Items[on.Parent]; !ok {
				panic(fmt.Sprintf("ledger: derive: missing unit %d for work item %d", on.Parent, on.ID))
			}
		}
		if !active[dep.Waiter] || !active[dep.On] || dep.Blocks != StepStart {
			continue
		}
		if dep.Until != EventStarted && dep.Until != EventCompleted {
			continue
		}
		edges[dep.Waiter][dep.On] = true
	}

	return planSizeFromEdges(active, edges)
}

func planSizeFromEdges(active map[ItemID]bool, edges map[ItemID]map[ItemID]bool) planSizeCounts {
	counts := planSizeCounts{workItems: len(active)}
	if len(active) == 0 {
		return counts
	}
	depth := make(map[ItemID]int, len(active))
	pending := make(map[ItemID]int, len(active))
	dependents := make(map[ItemID][]ItemID, len(active))
	queue := make([]ItemID, 0, len(active))
	for id := range active {
		depth[id] = 1
		pending[id] = len(edges[id])
		for on := range edges[id] {
			dependents[on] = append(dependents[on], id)
		}
		if pending[id] == 0 {
			queue = append(queue, id)
			counts.firstBatch++
		}
	}
	for len(queue) > 0 {
		on := queue[0]
		queue = queue[1:]
		if depth[on] > counts.longestChain {
			counts.longestChain = depth[on]
		}
		for _, waiter := range dependents[on] {
			if candidate := depth[on] + 1; candidate > depth[waiter] {
				depth[waiter] = candidate
			}
			pending[waiter]--
			if pending[waiter] == 0 {
				queue = append(queue, waiter)
			}
		}
	}
	for id := range active {
		if depth[id] > counts.longestChain {
			counts.longestChain = depth[id]
		}
	}
	return counts
}
