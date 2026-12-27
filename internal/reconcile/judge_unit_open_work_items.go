package reconcile

import (
	"fmt"
	"strings"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeUnitOpenWorkItems(in judgeInput, x *judgeIndex) []candidate {
	var out []candidate
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || !unitOpenWorkItemsStatus(it.Status) {
			continue
		}
		var open []ledger.Item
		for _, child := range x.children(it.ID) {
			if child.Kind != ledger.KindWorkItem {
				continue
			}
			if child.Status == ledger.EventCompleted || child.Status == ledger.EventWithdrawn {
				continue
			}
			open = append(open, child)
		}
		if len(open) == 0 {
			continue
		}
		out = append(out, unitOpenWorkItemsCandidate(in, x, it, open))
	}
	return out
}

func unitOpenWorkItemsStatus(status ledger.Event) bool {
	switch status {
	case ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded,
		ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		return true
	default:
		return false
	}
}

func unitOpenWorkItemsCandidate(in judgeInput, x *judgeIndex, unit ledger.Item, open []ledger.Item) candidate {
	parts := []string{fmt.Sprintf("u:%d", x.lastEvent(unit.ID))}
	items := make([]string, 0, len(open))
	for _, wi := range open {
		parts = append(parts, fmt.Sprintf("w:%d:%d", wi.ID, x.lastEvent(wi.ID)))
		label := fmt.Sprintf("%d", wi.ID)
		if wi.Title != "" {
			label += " " + wi.Title
		}
		items = append(items, label)
	}
	desc := x.describe(unit.ID)
	if desc == "" {
		desc = fmt.Sprintf("Unit %d", unit.ID)
	}
	noun := "work items"
	if len(open) == 1 {
		noun = "work item"
	}
	text := fmt.Sprintf("%s: %s with %d unfinished %s: %s",
		desc, unit.Status, len(open), noun, strings.Join(items, ", "))
	return candidate{
		candidateKey: candidateKey{
			Kind: KindUnitWorkItemsOpen,
			Key:  fmt.Sprintf("item/%d", unit.ID),
		},
		Project: in.Project.ID,
		Item:    unit.ID,
		Tell:    []rules.Role{rules.RoleOwner, rules.RoleAssignee},
		Basis:   strings.Join(parts, ";"),
		Text:    text,
	}
}
