package reconcile

import (
	"fmt"
	"strconv"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeLimits(in judgeInput, x *judgeIndex) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{{Kind: KindOverLimit}}}
	}
	if len(in.Rules.Limits) == 0 {
		return judgement{}
	}

	var found []candidate
	var frozen []candidateKey
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || it.Ended {
			continue
		}
		for _, limit := range in.Rules.Limits {
			key := candidateKey{Kind: KindOverLimit, Key: limitCandidateKey(it.ID, limit.Limit)}
			switch limit.Limit {
			case rules.LimitPlanWorkItems, rules.LimitPlanCodeLines:
				event, value, ok := lastPlanMetric(in.Events[it.ID], limit.Limit, in.LimitsBaseline)
				if !ok || value <= float64(limit.Max) {
					continue
				}
				found = append(found, candidate{
					candidateKey: key,
					Project:      in.Project.ID,
					Item:         it.ID,
					Tell:         []rules.Role{rules.RoleOwner},
					Text:         planLimitText(x, it.ID, limit, event, value),
				})
			case rules.LimitSubmittedCodeLines:
				event, ok := lastSubmittedEvent(in.Events[it.ID], in.LimitsBaseline)
				if !ok {
					continue
				}
				size, ok := in.Sizes[event.ID]
				if !ok || size.State == "" || size.State == ledger.SizePending {
					frozen = append(frozen, key)
					continue
				}
				if size.State != ledger.SizeReady {
					continue
				}
				actual := size.Code.Added + size.Code.Deleted
				if actual <= limit.Max {
					continue
				}
				found = append(found, candidate{
					candidateKey: key,
					Project:      in.Project.ID,
					Item:         it.ID,
					Tell:         []rules.Role{rules.RoleOwner},
					Text:         submittedLimitText(x, it.ID, limit, event.ID, actual),
				})
			}
		}
	}

	flowSortCandidates(found)
	flowSortKeys(frozen)
	return judgement{Found: found, Frozen: frozen}
}

func limitCandidateKey(item ledger.ItemID, name string) string {
	return fmt.Sprintf("item/%d/limit/%s", item, name)
}

func lastPlanMetric(events []ledger.EventRecord, name string, baseline ledger.EventID) (ledger.EventRecord, float64, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.ID <= baseline {
			continue
		}
		if e.Event != ledger.EventDispatched && e.Event != ledger.EventReplanned {
			continue
		}
		value, ok := e.Metrics[name]
		if !ok {
			continue
		}
		return e, value, true
	}
	return ledger.EventRecord{}, 0, false
}

func lastSubmittedEvent(events []ledger.EventRecord, baseline ledger.EventID) (ledger.EventRecord, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.ID <= baseline || e.Event != ledger.EventSubmitted {
			continue
		}
		return e, true
	}
	return ledger.EventRecord{}, false
}

func planLimitText(x *judgeIndex, item ledger.ItemID, limit rules.SizeLimit, event ledger.EventRecord, actual float64) string {
	desc := x.describe(item)
	value := strconv.FormatFloat(actual, 'f', -1, 64)
	if limit.Limit == rules.LimitPlanWorkItems {
		return fmt.Sprintf("%s: plan has %s work items; limit %d (%s, event %d)", desc, value, limit.Max, event.Event, event.ID)
	}
	return fmt.Sprintf("%s: plan estimates %s lines of code; limit %d (%s, event %d)", desc, value, limit.Max, event.Event, event.ID)
}

func submittedLimitText(x *judgeIndex, item ledger.ItemID, limit rules.SizeLimit, event ledger.EventID, actual int) string {
	return fmt.Sprintf("%s: submission changed %d lines of code; limit %d (submitted, event %d)", x.describe(item), actual, limit.Max, event)
}
