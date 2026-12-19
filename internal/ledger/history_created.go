package ledger

import "fmt"

// createdItemSnapshot reads the snapshot recorded for a created event, using
// the unit's owner for work items and only the item's own dependencies.
func (w *writer) createdItemSnapshot(item itemRow) (*ItemSnapshot, error) {
	owner := item.Owner
	if item.Kind == KindWorkItem && item.Parent != nil && *item.Parent != 0 {
		parent, found, err := w.fetchWriterItem(*item.Parent)
		if err != nil {
			return nil, err
		}
		if found {
			owner = parent.Owner
		}
	}

	var depRows []dependencyRow
	if err := w.tx.Where("item_id = ?", item.ID).
		Order("depends_on ASC, until ASC, blocks ASC").Find(&depRows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading item snapshot dependencies: %w", err)
	}
	deps := make([]DependencySnapshot, 0, len(depRows))
	for _, dep := range depRows {
		deps = append(deps, DependencySnapshot{
			On:     dep.DependsOn,
			Until:  dep.Until,
			Blocks: dep.Blocks,
			Reason: dep.Reason,
		})
	}
	sortDependencySnapshots(deps)

	snapshot := &ItemSnapshot{
		Kind:         item.Kind,
		Title:        item.Title,
		Owner:        writeSessionPtr(writeSessionValue(owner)),
		Dependencies: deps,
	}
	if item.Parent != nil && *item.Parent != 0 {
		parent := *item.Parent
		snapshot.Parent = &parent
	}
	if item.Issue != nil && *item.Issue != 0 {
		issue := *item.Issue
		snapshot.Issue = &issue
	}
	if item.Kind == KindUnit {
		origins, err := loadDefectOrigins(w.tx, []ItemID{item.ID})
		if err != nil {
			return nil, err
		}
		if origin, ok := origins[item.ID]; ok {
			snapshot.IntroducedBy = defectOriginSnapshot(origin)
		}
	}
	return snapshot, nil
}
