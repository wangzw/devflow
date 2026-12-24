package reconcile

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type sizeDriftPlan struct {
	name   string
	plan   float64
	actual int
	floor  int
}

func judgeSizeDrift(in judgeInput, x *judgeIndex, advisory rules.Advisory) judgement {
	var found []candidate
	var frozen []candidateKey
	for _, unit := range in.Items {
		if unit.Project != in.Project.ID || unit.Kind != ledger.KindUnit || x.ended(unit.ID) {
			continue
		}
		events := in.Events[unit.ID]
		anchor, anchorIndex, ok := sizeDriftAnchor(events)
		if !ok {
			continue
		}
		plans := sizeDriftPlans(anchor, advisory)
		if len(plans) == 0 {
			continue
		}
		submitted, ok := sizeDriftSubmitted(events, anchorIndex)
		if !ok {
			continue
		}
		size, ok := in.Sizes[submitted.ID]
		if !ok {
			continue
		}
		if size.State == ledger.SizePending {
			frozen = append(frozen, sizeDriftKey(unit.ID))
			continue
		}
		if size.State != ledger.SizeReady {
			continue
		}
		applySizeDriftActuals(plans, size)
		var exceeded []sizeDriftPlan
		for _, plan := range plans {
			if plan.actual >= plan.floor && float64(plan.actual) > advisory.Ratio*plan.plan {
				exceeded = append(exceeded, plan)
			}
		}
		if len(exceeded) == 0 {
			continue
		}
		found = append(found, candidate{
			candidateKey: sizeDriftKey(unit.ID),
			Project:      in.Project.ID,
			Item:         unit.ID,
			Tell:         []rules.Role{rules.RoleOwner},
			Basis:        sizeDriftBasis(anchor, submitted, plans),
			Text:         sizeDriftText(in, x, unit.ID, advisory, anchor, submitted, exceeded),
		})
	}
	flowSortCandidates(found)
	frozen = flowSortKeys(frozen)
	return judgement{Found: found, Frozen: frozen}
}

func sizeDriftKey(unit ledger.ItemID) candidateKey {
	return candidateKey{Kind: KindSizeDrift, Key: fmt.Sprintf("item/%d/size-drift", unit)}
}

func sizeDriftAnchor(events []ledger.EventRecord) (ledger.EventRecord, int, bool) {
	start := 0
	for i, event := range events {
		if event.Event == ledger.EventReopened {
			start = i + 1
		}
	}
	index := -1
	for i := start; i < len(events); i++ {
		if events[i].Event == ledger.EventDispatched || events[i].Event == ledger.EventReplanned {
			index = i
		}
	}
	if index < 0 {
		return ledger.EventRecord{}, -1, false
	}
	return events[index], index, true
}

func sizeDriftSubmitted(events []ledger.EventRecord, anchorIndex int) (ledger.EventRecord, bool) {
	for i := len(events) - 1; i > anchorIndex; i-- {
		if events[i].Event == ledger.EventSubmitted {
			return events[i], true
		}
	}
	return ledger.EventRecord{}, false
}

func sizeDriftPlans(anchor ledger.EventRecord, advisory rules.Advisory) []sizeDriftPlan {
	plans := make([]sizeDriftPlan, 0, 3)
	add := func(name, metric string, floor int) {
		value, ok := anchor.Metrics[metric]
		if !ok {
			return
		}
		plans = append(plans, sizeDriftPlan{name: name, plan: value, floor: floor})
	}
	add("code", "plan-code-lines", advisory.MinCodeLines)
	add("review", "plan-review-lines", advisory.MinReviewLines)
	add("files", "plan-files", advisory.MinFiles)
	return plans
}

func applySizeDriftActuals(plans []sizeDriftPlan, size ledger.Size) {
	code := size.Code.Added + size.Code.Deleted
	review := size.Test.Added + size.Test.Deleted +
		size.Docs.Added + size.Docs.Deleted +
		size.Generated.Added + size.Generated.Deleted
	files := size.Code.Files + size.Test.Files + size.Docs.Files + size.Generated.Files
	for i := range plans {
		switch plans[i].name {
		case "code":
			plans[i].actual = code
		case "review":
			plans[i].actual = review
		case "files":
			plans[i].actual = files
		}
	}
}

func sizeDriftFormatPlan(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func sizeDriftBasis(anchor, submitted ledger.EventRecord, plans []sizeDriftPlan) string {
	parts := []string{
		fmt.Sprintf("plan:%d", anchor.ID),
		fmt.Sprintf("submitted:%d", submitted.ID),
	}
	for _, plan := range plans {
		parts = append(parts, fmt.Sprintf("%s:%s:%d", plan.name, sizeDriftFormatPlan(plan.plan), plan.actual))
	}
	return strings.Join(parts, ";")
}

func sizeDriftText(in judgeInput, x *judgeIndex, unit ledger.ItemID, advisory rules.Advisory, anchor, submitted ledger.EventRecord, exceeded []sizeDriftPlan) string {
	parts := make([]string, 0, len(exceeded))
	for _, plan := range exceeded {
		label := "files"
		switch plan.name {
		case "code":
			label = "code lines"
		case "review":
			label = "review lines"
		}
		parts = append(parts, fmt.Sprintf("plan estimated %s %s, submitted changed %d",
			sizeDriftFormatPlan(plan.plan), label, plan.actual))
	}
	ratio := sizeDriftFormatPlan(advisory.Ratio)
	return fmt.Sprintf("%s: %s; thresholds: ratio %s, min-code-lines %d, min-review-lines %d, min-files %d (plan event %d, submitted event %d)",
		advisoryDescribe(x, unit), strings.Join(parts, "; "), ratio,
		advisory.MinCodeLines, advisory.MinReviewLines, advisory.MinFiles, anchor.ID, submitted.ID)
}
