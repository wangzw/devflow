package reconcile

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const waitKeyPrefix = "wait/"

func waitCandidateKey(kind Kind, id ledger.WaitID) candidateKey {
	return candidateKey{Kind: kind, Key: waitKeyPrefix + strconv.FormatInt(int64(id), 10)}
}

func waitIDFromKey(key string) (ledger.WaitID, bool) {
	raw, ok := strings.CutPrefix(key, waitKeyPrefix)
	if !ok || raw == "" {
		return 0, false
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return ledger.WaitID(value), true
}

func isWaitKind(kind Kind) bool {
	switch kind {
	case KindWaitConflictEnded, KindWaitLoadIdle, KindWaitOverdue:
		return true
	default:
		return false
	}
}

func judgeWaits(in judgeInput, x *judgeIndex) judgement {
	var found []candidate
	var frozen []candidateKey
	for _, wait := range in.Waits {
		if c, ok := waitConflictEndedCandidate(in, x, wait); ok {
			found = append(found, c)
		}
		if c, ok := waitLoadIdleCandidate(in, x, wait); ok {
			found = append(found, c)
		}
		if waitLoadIdleFrozen(in, wait) {
			frozen = append(frozen, waitCandidateKey(KindWaitLoadIdle, wait.ID))
		}
	}

	if in.Rules == nil {
		frozen = append(frozen, candidateKey{Kind: KindWaitOverdue})
	} else {
		limits := make(map[string]time.Duration, len(in.Rules.Waits))
		for _, rule := range in.Rules.Waits {
			limits[rule.Kind] = rule.Limit
		}
		for _, wait := range in.Waits {
			limit, ok := limits[wait.Kind]
			if !ok {
				continue
			}
			if c, ok := waitOverdueCandidate(in, x, wait, limit); ok {
				found = append(found, c)
			}
		}
	}

	flowSortCandidates(found)
	flowSortKeys(frozen)
	return judgement{Found: found, Frozen: frozen}
}

func waitConflictEndedCandidate(in judgeInput, x *judgeIndex, wait ledger.Wait) (candidate, bool) {
	if wait.Kind != ledger.WaitConflict || wait.WaitedItem == 0 {
		return candidate{}, false
	}
	if !x.ended(wait.WaitedItem) {
		return candidate{}, false
	}
	return candidate{
		candidateKey: waitCandidateKey(KindWaitConflictEnded, wait.ID),
		Project:      in.Project.ID,
		Item:         wait.Item,
		Tell:         waitTell(wait.Item),
		Text:         waitConflictEndedText(x, wait),
	}, true
}

func waitLoadIdleCandidate(in judgeInput, x *judgeIndex, wait ledger.Wait) (candidate, bool) {
	if wait.Kind != ledger.WaitLoad {
		return candidate{}, false
	}
	if !in.InProgress {
		return candidate{
			candidateKey: waitCandidateKey(KindWaitLoadIdle, wait.ID),
			Project:      in.Project.ID,
			Item:         wait.Item,
			Tell:         waitTell(wait.Item),
			Text:         waitLoadIdleText(x, wait),
			Grace:        true,
		}, true
	}
	idleLoad, idleMemory, ok := waitLoadThresholds(in.Rules)
	if !ok || in.HostLoad.State != hostLoadRead {
		return candidate{}, false
	}
	sample := in.HostLoad.Sample
	if sample.Load1 < idleLoad*float64(sample.CPUs) && sample.MemAvailableRatio >= idleMemory {
		return candidate{
			candidateKey: waitCandidateKey(KindWaitLoadIdle, wait.ID),
			Project:      in.Project.ID,
			Item:         wait.Item,
			Tell:         waitTell(wait.Item),
			Text:         waitLoadIdleSampleText(x, wait, sample),
			Grace:        true,
		}, true
	}
	return candidate{}, false
}

func waitLoadIdleFrozen(in judgeInput, wait ledger.Wait) bool {
	if wait.Kind != ledger.WaitLoad || !in.InProgress || in.HostLoad.State != hostLoadFailed {
		return false
	}
	_, _, ok := waitLoadThresholds(in.Rules)
	return ok
}

func waitLoadThresholds(r *rules.Rules) (idleLoad, idleMemory float64, ok bool) {
	if r == nil {
		return 0, 0, false
	}
	for _, rule := range r.Waits {
		if rule.Kind != ledger.WaitLoad {
			continue
		}
		if rule.IdleLoad > 0 && rule.IdleMemory > 0 {
			return rule.IdleLoad, rule.IdleMemory, true
		}
		return 0, 0, false
	}
	return 0, 0, false
}

func waitOverdueCandidate(in judgeInput, x *judgeIndex, wait ledger.Wait, limit time.Duration) (candidate, bool) {
	if wait.StartedAt.IsZero() {
		return candidate{}, false
	}
	ck := waitCandidateKey(KindWaitOverdue, wait.ID)
	start := wait.StartedAt
	if dismissed, ok := in.Dismissed[ck]; ok && dismissed.After(start) {
		start = dismissed
	}
	if !start.Before(in.Now) {
		return candidate{}, false
	}
	elapsed := waitOverdueElapsed(in, start, in.Now)
	if elapsed <= limit {
		return candidate{}, false
	}
	return candidate{
		candidateKey: ck,
		Project:      in.Project.ID,
		Item:         wait.Item,
		Tell:         waitTell(wait.Item),
		Basis:        "from:" + start.UTC().Format(time.RFC3339Nano),
		Text:         waitOverdueText(x, wait, elapsed, limit),
	}, true
}

func waitTell(item ledger.ItemID) []rules.Role {
	if item == 0 {
		return nil
	}
	return []rules.Role{rules.RoleOwner, rules.RoleAssignee}
}

func waitOverdueElapsed(in judgeInput, start, now time.Time) time.Duration {
	spans := make([]timingSpan, 0, len(in.Gaps))
	for _, gap := range in.Gaps {
		from, end := gap.From, gap.To
		if end.IsZero() {
			end = now
		} else {
			end = end.Add(in.Interval)
		}
		if from.Before(start) {
			from = start
		}
		if end.After(now) {
			end = now
		}
		if end.After(from) {
			spans = append(spans, timingSpan{from: from, to: end})
		}
	}
	elapsed := now.Sub(start) - timingMergeSpans(spans)
	if elapsed < 0 {
		elapsed = 0
	}
	return elapsed
}

func waitTextLabel(wait ledger.Wait, x *judgeIndex) string {
	if wait.Item == 0 {
		return fmt.Sprintf("Wait %d", wait.ID)
	}
	desc := x.describe(wait.Item)
	if desc == "" {
		desc = fmt.Sprintf("item %d", wait.Item)
	} else if head, tail, ok := strings.Cut(desc, " ("); ok && strings.HasSuffix(tail, ")") {
		desc = head + ", " + strings.TrimSuffix(tail, ")")
	}
	return fmt.Sprintf("Wait %d (%s)", wait.ID, desc)
}

func waitConflictEndedText(x *judgeIndex, wait ledger.Wait) string {
	return fmt.Sprintf("%s: waiting because of a conflict with %s",
		waitTextLabel(wait, x), waitConflictTargetText(x, wait.WaitedItem))
}

func waitConflictTargetText(x *judgeIndex, id ledger.ItemID) string {
	desc := x.describe(id)
	if desc == "" {
		desc = fmt.Sprintf("item %d", id)
	}
	it, ok := x.item(id)
	if !ok {
		return desc + ", which has ended"
	}
	if it.Ended {
		if it.Status != "" {
			return fmt.Sprintf("%s, which has %s", desc, it.Status.Label())
		}
		return desc + ", which has ended"
	}
	if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
		if unit, ok := x.item(it.Parent); ok {
			unitDesc := x.describe(unit.ID)
			if unitDesc == "" {
				unitDesc = fmt.Sprintf("item %d", unit.ID)
			}
			if unit.Ended && unit.Status != "" {
				return fmt.Sprintf("%s, whose %s has %s", desc, unitDesc, unit.Status.Label())
			}
			return fmt.Sprintf("%s, whose %s has ended", desc, unitDesc)
		}
	}
	return desc + ", which has ended"
}

func waitLoadIdleText(x *judgeIndex, wait ledger.Wait) string {
	return fmt.Sprintf("%s: waiting for local load while no unit or work item is in progress",
		waitTextLabel(wait, x))
}

func waitLoadIdleSampleText(x *judgeIndex, wait ledger.Wait, sample hostload.Sample) string {
	return fmt.Sprintf("%s: waiting for local load while the machine is idle: 1-minute load %.2f on %d CPUs, %d%% of memory available",
		waitTextLabel(wait, x), sample.Load1, sample.CPUs, int(math.Round(sample.MemAvailableRatio*100)))
}

func waitOverdueText(x *judgeIndex, wait ledger.Wait, elapsed, limit time.Duration) string {
	return fmt.Sprintf("%s: %s for %s; limit %s",
		waitTextLabel(wait, x), waitKindPhrase(wait.Kind),
		timingFormatDuration(elapsed), timingFormatDuration(limit))
}

func waitKindPhrase(kind string) string {
	switch kind {
	case ledger.WaitAnswer:
		return "waiting for an answer"
	case ledger.WaitLoad:
		return "waiting for local load"
	case ledger.WaitConflict:
		return "waiting because of a conflict"
	case ledger.WaitExternal:
		return "waiting for an external condition"
	default:
		return fmt.Sprintf("waiting for %s", kind)
	}
}
