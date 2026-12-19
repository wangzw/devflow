package ledger

import (
	"encoding/json"
	"fmt"

	"github.com/wangzw/devflow/internal/session"
)

type itemUpdateContent struct {
	title        string
	issue        int
	parent       ItemID
	owner        session.SessionID
	dependencies map[updateDepKey]string
	introducedBy *DefectOriginSnapshot
}

func collectItemUpdateBefore(item Item, deps map[updateDepKey]string, introducedBy *DefectOriginSnapshot) itemUpdateContent {
	return itemUpdateContent{
		title:        item.Title,
		issue:        item.Issue,
		parent:       item.Parent,
		owner:        item.Owner,
		dependencies: copyUpdateDependencies(deps),
		introducedBy: introducedBy,
	}
}

func itemUpdateAfter(title string, issue int, parent ItemID, owner session.SessionID, deps map[updateDepKey]string, introducedBy *DefectOriginSnapshot) itemUpdateContent {
	return itemUpdateContent{
		title:        title,
		issue:        issue,
		parent:       parent,
		owner:        owner,
		dependencies: copyUpdateDependencies(deps),
		introducedBy: introducedBy,
	}
}

func copyUpdateDependencies(deps map[updateDepKey]string) map[updateDepKey]string {
	out := make(map[updateDepKey]string, len(deps))
	for key, reason := range deps {
		out[key] = reason
	}
	return out
}

func buildItemUpdatedData(before, after itemUpdateContent, fields []string) (ItemUpdatedData, error) {
	beforeValues := make(map[string]any, len(fields))
	afterValues := make(map[string]any, len(fields))
	for _, field := range fields {
		beforeValue, err := itemUpdateFieldValue(before, field)
		if err != nil {
			return ItemUpdatedData{}, err
		}
		afterValue, err := itemUpdateFieldValue(after, field)
		if err != nil {
			return ItemUpdatedData{}, err
		}
		beforeValues[field] = beforeValue
		afterValues[field] = afterValue
	}
	encodedBefore, err := encodeFieldValues(beforeValues)
	if err != nil {
		return ItemUpdatedData{}, fmt.Errorf("ledger: encoding item-updated before values: %w", err)
	}
	encodedAfter, err := encodeFieldValues(afterValues)
	if err != nil {
		return ItemUpdatedData{}, fmt.Errorf("ledger: encoding item-updated after values: %w", err)
	}
	return ItemUpdatedData{Fields: fields, Before: encodedBefore, After: encodedAfter}, nil
}

func itemUpdateFieldValue(content itemUpdateContent, field string) (any, error) {
	switch field {
	case "title":
		return content.title, nil
	case "issue":
		if content.issue == 0 {
			return nil, nil
		}
		return content.issue, nil
	case "parent":
		if content.parent == 0 {
			return nil, nil
		}
		return content.parent, nil
	case "owner":
		if content.owner == 0 {
			return nil, nil
		}
		return content.owner, nil
	case "dependencies":
		return itemUpdateDependencySnapshots(content.dependencies), nil
	case "introduced_by":
		if content.introducedBy == nil {
			return nil, nil
		}
		return content.introducedBy, nil
	default:
		return nil, fmt.Errorf("ledger: unknown item-updated field %q", field)
	}
}

func itemUpdateDependencySnapshots(deps map[updateDepKey]string) []DependencySnapshot {
	snapshots := make([]DependencySnapshot, 0, len(deps))
	for key, reason := range deps {
		snapshots = append(snapshots, DependencySnapshot{
			On:     key.on,
			Until:  key.until,
			Blocks: key.blocks,
			Reason: reason,
		})
	}
	sortDependencySnapshots(snapshots)
	return snapshots
}

func encodeItemUpdatedChange(before, after itemUpdateContent, fields []string) (json.RawMessage, error) {
	data, err := buildItemUpdatedData(before, after, fields)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("ledger: encoding item-updated change data: %w", err)
	}
	return encoded, nil
}
