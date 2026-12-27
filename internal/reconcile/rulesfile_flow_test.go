package reconcile

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

func rfNow() time.Time {
	return time.Date(2026, 4, 5, 9, 0, 0, 0, time.UTC)
}

func rfBool(v bool) *bool { return &v }

// rfHistory stores parent links so reachability queries come from a table instead of git.
type rfHistory struct {
	next    int
	parents map[string][]string
}

func newRFHistory() *rfHistory {
	return &rfHistory{parents: map[string][]string{}}
}

func (h *rfHistory) commit(parents ...string) string {
	h.next++
	id := fmt.Sprintf("%07x%033x", h.next, 0)
	h.parents[id] = append([]string(nil), parents...)
	return id
}

func (h *rfHistory) reachable(from, commit string) bool {
	if h == nil || from == "" || commit == "" {
		return false
	}
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == "" || seen[cur] {
			continue
		}
		if cur == commit {
			return true
		}
		seen[cur] = true
		stack = append(stack, h.parents[cur]...)
	}
	return false
}

type rfJudgement struct {
	External judgement
	Flow     judgement
}

func rfFillReach(f *judgeFixture, h *rfHistory) {
	f.in.Reach = make(map[reachKey]bool)
	for _, q := range neededReach(f.in) {
		for _, commit := range q.Commits {
			f.in.Reach[reachKey{From: q.From, Commit: commit}] = h.reachable(q.From, commit)
		}
	}
}

func rfJudgeAtCurrent(f *judgeFixture, h *rfHistory) rfJudgement {
	rfFillReach(f, h)
	in := f.in
	if in.Sizes == nil {
		in.Sizes = make(map[ledger.EventID]ledger.Size)
		for _, evs := range in.Events {
			for _, e := range evs {
				if e.Event == ledger.EventSubmitted {
					in.Sizes[e.ID] = ledger.Size{State: ledger.SizeReady}
				}
			}
		}
	}
	if len(in.Changes) == 0 {
		in.Changes = make(map[ledger.EventID]ledger.Change)
		for _, evs := range in.Events {
			for _, e := range evs {
				if e.Event == ledger.EventApproved || e.Event == ledger.EventBoarded {
					in.Changes[e.ID] = ledger.Change{
						State:        ledger.ChangeReady,
						Version:      1,
						Rules:        "strict-tree-delta-v1",
						ObjectFormat: "sha1",
						Digest:       strings.Repeat("0", 64),
					}
				}
			}
		}
	}
	return rfJudgement{
		External: judgeExternal(in),
		Flow:     judgeFlow(in),
	}
}

func rfNineTenths(d time.Duration) time.Duration {
	return d * 9 / 10
}

type rfSpan struct {
	from time.Time
	to   time.Time
}

type rfWindow struct {
	rule  rules.Within
	item  ledger.ItemID
	start time.Time
	limit time.Duration
}

func rfEventRule(after string) (ledger.Event, bool) {
	ev := ledger.Event(after)
	switch ev {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReplanned,
		ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned,
		ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded,
		ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn,
		ledger.EventReopened:
		return ev, true
	default:
		return "", false
	}
}

// rfBlockedStep mirrors the production blocked-step selection for flow timing:
// unit dispatch rules also subtract the unit's own historical start blocks,
// while work-item and board blocks stay ignored there.
func rfBlockedStep(r rules.Within, it ledger.Item) (ledger.Step, bool) {
	if step, ok := timingBlockedStep(r, it.Status); ok {
		return step, true
	}
	if it.Kind == ledger.KindUnit &&
		(it.Status == ledger.EventCreated || it.Status == ledger.EventReopened) &&
		rfContains(r.Expect, string(ledger.EventDispatched)) {
		return ledger.StepStart, true
	}
	return "", false
}

func rfContains(list []string, want string) bool {
	return slices.Contains(list, want)
}

func rfEnded(f *judgeFixture, id ledger.ItemID) bool {
	it, ok := f.itemByID(id)
	if !ok {
		return false
	}
	if it.Ended {
		return true
	}
	if it.Kind != ledger.KindWorkItem || it.Parent == 0 {
		return false
	}
	parent, ok := f.itemByID(it.Parent)
	if !ok {
		return false
	}
	if parent.Ended {
		return true
	}
	pevs := f.in.Events[it.Parent]
	lastReopened := -1
	for i, e := range pevs {
		if e.Event == ledger.EventReopened {
			lastReopened = i
		}
	}
	if lastReopened < 0 {
		return false
	}
	boundary := pevs[lastReopened].ID
	for _, e := range pevs[lastReopened+1:] {
		if e.ID < boundary {
			boundary = e.ID
		}
	}
	var lastStatus ledger.EventID
	for _, e := range f.in.Events[id] {
		if e.ChangesStatus {
			lastStatus = e.ID
		}
	}
	return lastStatus < boundary
}

func rfTaskUnitsEndedAt(f *judgeFixture, task ledger.ItemID) (time.Time, bool) {
	var lastEnd time.Time
	count := 0
	for _, it := range f.in.Items {
		if it.Parent != task {
			continue
		}
		count++
		if !rfEnded(f, it.ID) {
			return time.Time{}, false
		}
		if it.EndedAt.After(lastEnd) {
			lastEnd = it.EndedAt
		}
	}
	if count == 0 {
		return time.Time{}, false
	}
	var reopenedAt time.Time
	for _, e := range f.in.Events[task] {
		if e.Event == ledger.EventReopened {
			reopenedAt = e.At
		}
	}
	if reopenedAt.After(lastEnd) {
		return reopenedAt, true
	}
	return lastEnd, true
}

func rfActiveWindows(f *judgeFixture) []rfWindow {
	r := f.in.Rules
	if r == nil {
		return nil
	}
	var out []rfWindow
	for _, wr := range r.Within {
		limit := rfEffectiveLimit(wr)
		if limit <= 0 {
			continue
		}
		if wr.After == rules.TargetCIStarted || wr.After == rules.TargetCIFailed {
			var start time.Time
			switch wr.After {
			case rules.TargetCIStarted:
				if f.in.Facts.CI != nil && !f.in.Facts.CI.StartedAt.IsZero() && f.in.Facts.CI.FinishedAt.IsZero() {
					start = f.in.Facts.CI.StartedAt
				}
			case rules.TargetCIFailed:
				if f.in.Facts.CIFailure != nil && !f.in.Facts.CIFailingSince.IsZero() {
					start = f.in.Facts.CIFailingSince
				}
			}
			if !start.IsZero() {
				out = append(out, rfWindow{rule: wr, start: start, limit: limit})
			}
			continue
		}
		for i := range f.in.Items {
			it := f.in.Items[i]
			if rfEnded(f, it.ID) {
				continue
			}
			if wr.Kind != "" && wr.Kind != it.Kind {
				continue
			}
			var start time.Time
			active := false
			switch wr.After {
			case rules.DependencyWaiting:
				if it.Kind != ledger.KindUnit && it.Kind != ledger.KindWorkItem {
					continue
				}
				b := f.in.Blocking[it.ID]
				if b == nil {
					continue
				}
				switch b.Step {
				case ledger.StepStart:
					if rfContains(wr.Expect, rules.DependenciesMet) {
						start = b.Since
						active = true
					}
				case ledger.StepBoard:
					if rfContains(wr.Expect, rules.BoardDependenciesMet) {
						start = b.Since
						active = true
					}
				}
			case rules.ChildrenEnded:
				if it.Kind != ledger.KindTask {
					continue
				}
				if at, ok := rfTaskUnitsEndedAt(f, it.ID); ok {
					start = at
					active = true
				}
			default:
				ev, ok := rfEventRule(wr.After)
				if !ok {
					continue
				}
				if !ev.AppliesTo(it.Kind) || it.Status != ev {
					continue
				}
				start = it.StepStartedAt
				if start.IsZero() {
					continue
				}
				active = true
			}
			if active && !start.IsZero() {
				out = append(out, rfWindow{rule: wr, item: it.ID, start: start, limit: limit})
			}
		}
	}
	return out
}

func rfWindowSpans(f *judgeFixture, w rfWindow, now time.Time) ([]rfSpan, bool) {
	var spans []rfSpan
	paused := false
	add := func(from, to time.Time) {
		if from.IsZero() || from.After(now) {
			return
		}
		if to.IsZero() || to.After(now) {
			paused = true
		}
		end := to
		if end.IsZero() || end.After(now) {
			end = now
		}
		begin := from
		if begin.Before(w.start) {
			begin = w.start
		}
		if end.After(begin) {
			spans = append(spans, rfSpan{from: begin, to: end})
		}
	}
	if w.item != 0 {
		it, ok := f.itemByID(w.item)
		if ok {
			for _, s := range f.in.Pendings[w.item] {
				add(s.From, s.To)
			}
			if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
				for _, s := range f.in.Pendings[it.Parent] {
					add(s.From, s.To)
				}
			}
			if _, ok := rfEventRule(string(w.rule.After)); ok {
				if step, ok := rfBlockedStep(w.rule, it); ok {
					for _, s := range f.in.Blocked[w.item][step] {
						add(s.From, s.To)
					}
				}
				if it.Kind == ledger.KindUnit {
					// Evaluate the timeline just past now so spans still open at now
					// reach add past now and mark the window paused; add clips them back.
					in := f.in
					in.Now = now.Add(time.Nanosecond)
					for _, s := range timingUnitStartBlocked(in, w.rule, it) {
						add(s.from, s.to)
					}
				}
			}
		}
	}
	needGitHub := strings.HasPrefix(w.rule.After, "target-ci-")
	needRemote := false
	for _, e := range w.rule.Expect {
		if strings.HasPrefix(e, "target-ci-") {
			needGitHub = true
		}
		if e == string(ledger.EventLanded) {
			needRemote = true
		}
	}
	for _, o := range f.in.Outages {
		if (needGitHub && o.Source == external.SourceGitHub) || (needRemote && o.Source == external.SourceRemote) {
			add(o.From, o.To)
		}
	}
	for _, g := range f.in.Gaps {
		add(g.From, g.To)
	}
	return spans, paused
}

func rfMergeSpanDuration(spans []rfSpan) time.Duration {
	if len(spans) == 0 {
		return 0
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].from.Equal(spans[j].from) {
			return spans[i].to.Before(spans[j].to)
		}
		return spans[i].from.Before(spans[j].from)
	})
	var total time.Duration
	cur := spans[0]
	for _, s := range spans[1:] {
		if !s.from.After(cur.to) {
			if s.to.After(cur.to) {
				cur.to = s.to
			}
			continue
		}
		total += cur.to.Sub(cur.from)
		cur = s
	}
	total += cur.to.Sub(cur.from)
	return total
}

func rfWindowElapsed(f *judgeFixture, w rfWindow, now time.Time) (time.Duration, bool) {
	spans, paused := rfWindowSpans(f, w, now)
	elapsed := now.Sub(w.start) - rfMergeSpanDuration(spans)
	if elapsed < 0 {
		elapsed = 0
	}
	return elapsed, paused
}

// rfAdvanceToCurrentLimit moves time to ninety percent of the nearest running limit so
// timing errors in the judge show up in the clean walk.
func rfAdvanceToCurrentLimit(t *testing.T, f *judgeFixture) time.Duration {
	t.Helper()
	now := f.in.Now
	var minTo90, minHard time.Duration
	hasTo90, hasHard := false, false
	for _, w := range rfActiveWindows(f) {
		elapsed, paused := rfWindowElapsed(f, w, now)
		if paused {
			continue
		}
		hard := w.limit - elapsed
		if hard < 0 {
			hard = 0
		}
		if !hasHard || hard < minHard {
			minHard = hard
			hasHard = true
		}
		target := rfNineTenths(w.limit)
		if elapsed < target {
			d := target - elapsed
			if !hasTo90 || d < minTo90 {
				minTo90 = d
				hasTo90 = true
			}
		}
	}
	if !hasTo90 || !hasHard || minTo90 <= 0 {
		return 0
	}
	delta := minTo90
	const safety = time.Minute
	if minHard <= safety {
		return 0
	}
	if cap := minHard - safety; delta > cap {
		delta = cap
	}
	if delta <= 0 {
		return 0
	}
	f.advance(delta)
	return delta
}

func rfShortestActiveLimit(t *testing.T, f *judgeFixture) time.Duration {
	t.Helper()
	var shortest time.Duration
	for _, w := range rfActiveWindows(f) {
		if shortest == 0 || w.limit < shortest {
			shortest = w.limit
		}
	}
	if shortest <= 0 {
		t.Fatalf("no active timing rule at %s", f.in.Now.Format(time.RFC3339))
	}
	return shortest
}

func rfProjectRuleLimit(t *testing.T, r *rules.Rules, after string) time.Duration {
	t.Helper()
	for _, w := range r.Within {
		if w.After == after && (after == rules.TargetCIStarted || after == rules.TargetCIFailed) {
			return rfEffectiveLimit(w)
		}
	}
	t.Fatalf("project rule after=%q not found", after)
	return 0
}

func rfEvaluate(t *testing.T, f *judgeFixture, h *rfHistory) rfJudgement {
	t.Helper()
	rfAdvanceToCurrentLimit(t, f)
	return rfJudgeAtCurrent(f, h)
}

func rfRequireClean(t *testing.T, label string, j rfJudgement) {
	t.Helper()
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 {
		t.Fatalf("%s: judgeExternal Found = %+v, Frozen = %+v, want none", label, j.External.Found, j.External.Frozen)
	}
	if len(j.Flow.Found) != 0 || len(j.Flow.Frozen) != 0 {
		t.Fatalf("%s: judgeFlow Found = %+v, Frozen = %+v, want none", label, j.Flow.Found, j.Flow.Frozen)
	}
}

func rfCheckClean(t *testing.T, f *judgeFixture, h *rfHistory, label string) {
	t.Helper()
	rfRequireClean(t, label, rfEvaluate(t, f, h))
}

func rfRequireExternalOnly(t *testing.T, label string, j rfJudgement) []candidate {
	t.Helper()
	if len(j.External.Frozen) != 0 {
		t.Fatalf("%s: judgeExternal Frozen = %+v, want none", label, j.External.Frozen)
	}
	if len(j.Flow.Found) != 0 || len(j.Flow.Frozen) != 0 {
		t.Fatalf("%s: judgeFlow Found = %+v, Frozen = %+v, want none", label, j.Flow.Found, j.Flow.Frozen)
	}
	return j.External.Found
}

func rfRequireSingleFlow(t *testing.T, f *judgeFixture, j rfJudgement, label string, kind Kind, key string, item ledger.ItemID, tell []rules.Role) {
	t.Helper()
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 {
		t.Fatalf("%s: judgeExternal Found = %+v, Frozen = %+v, want none", label, j.External.Found, j.External.Frozen)
	}
	if len(j.Flow.Frozen) != 0 {
		t.Fatalf("%s: judgeFlow Frozen = %+v, want none", label, j.Flow.Frozen)
	}
	if len(j.Flow.Found) != 1 {
		t.Fatalf("%s: judgeFlow Found = %+v, want one candidate", label, j.Flow.Found)
	}
	c := j.Flow.Found[0]
	if c.Kind != kind {
		t.Errorf("%s: candidate Kind = %s, want %s", label, c.Kind, kind)
	}
	if c.Key != key {
		t.Errorf("%s: candidate Key = %q, want %q", label, c.Key, key)
	}
	if c.Item != item {
		t.Errorf("%s: candidate Item = %d, want %d", label, c.Item, item)
	}
	if c.Project != f.in.Project.ID {
		t.Errorf("%s: candidate Project = %d, want %d", label, c.Project, f.in.Project.ID)
	}
	if !slices.Equal(c.Tell, tell) {
		t.Errorf("%s: candidate Tell = %v, want %v", label, c.Tell, tell)
	}
}

func rfEventKey(id ledger.EventID) string {
	return fmt.Sprintf("event/%d", id)
}

// rfRecord fills the self-reported content required by the shipped rules for a
// normal session event before recording it. Tests that check a missing item
// record the event directly.
func rfRecord(f *judgeFixture, id ledger.ItemID, e ledger.EventRecord) ledger.EventID {
	rfFillContent(f, id, &e)
	return f.record(id, e)
}

func rfFillContent(f *judgeFixture, id ledger.ItemID, e *ledger.EventRecord) {
	if e.By == 0 && e.Event != ledger.EventLanded {
		e.By = 1
	}
	switch e.Event {
	case ledger.EventDispatched:
		rfFillPlanMetrics(f, id, e)
	case ledger.EventReplanned:
		if e.Reason == "" {
			e.Reason = "the plan changed"
		}
		rfFillPlanMetrics(f, id, e)
	case ledger.EventSubmitted:
		if e.Reason == "" {
			e.Reason = "ready for review"
		}
		if e.Commit != "" && e.Base == "" {
			e.Base = "base"
		}
		if pending, ok := rfPendingReturn(evsOf(f, id)); ok && e.Commit == "" && e.Note == "" {
			e.Note = "no commits"
			rfSetMetric(e, "handled-items", pending)
		} else if ok {
			rfSetMetric(e, "handled-items", pending)
		}
	case ledger.EventReturned:
		rfSetMetric(e, "returned-items", 1)
	case ledger.EventApproved:
		if e.Reason == "" {
			e.Reason = "accepted"
		}
	}
}

func evsOf(f *judgeFixture, id ledger.ItemID) []ledger.EventRecord {
	return f.in.Events[id]
}

func rfSetMetric(e *ledger.EventRecord, name string, value float64) {
	if e.Metrics == nil {
		e.Metrics = map[string]float64{}
	}
	if _, ok := e.Metrics[name]; !ok {
		e.Metrics[name] = value
	}
}

func rfFillPlanMetrics(f *judgeFixture, id ledger.ItemID, e *ledger.EventRecord) {
	count := 0
	for _, it := range f.in.Items {
		if it.Parent == id && it.Kind == ledger.KindWorkItem && it.Status != ledger.EventWithdrawn {
			count++
		}
	}
	rfSetMetric(e, "plan-declared-items", float64(count))
	rfSetMetric(e, "plan-code-lines", 0)
	rfSetMetric(e, "plan-files", 0)
	rfSetMetric(e, "plan-review-lines", 0)
}

func rfPendingReturn(evs []ledger.EventRecord) (float64, bool) {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event != ledger.EventReturned {
			continue
		}
		value, ok := evs[i].Metrics["returned-items"]
		return value, ok
	}
	return 0, false
}

func rfMarkCreated(f *judgeFixture, id ledger.ItemID, reason string) {
	evs := f.in.Events[id]
	if len(evs) == 0 || evs[0].Event != ledger.EventCreated {
		return
	}
	evs[0].By = 1
	evs[0].Reason = reason
	f.in.Events[id] = evs
}

func rfAddIssue(f *judgeFixture, number int, title string, open bool, labels ...string) {
	f.in.Facts.Issues = append(f.in.Facts.Issues, external.Issue{
		Number:      number,
		Title:       title,
		Open:        open,
		StateLabels: append([]string(nil), labels...),
	})
}

func rfSetIssue(f *judgeFixture, number int, open bool, labels ...string) {
	for i := range f.in.Facts.Issues {
		if f.in.Facts.Issues[i].Number == number {
			f.in.Facts.Issues[i].Open = open
			f.in.Facts.Issues[i].StateLabels = append([]string(nil), labels...)
			return
		}
	}
	panic(fmt.Sprintf("rfSetIssue: issue %d not found", number))
}

func rfNewTask(f *judgeFixture, issue int, title string) ledger.ItemID {
	id := f.item(ledger.KindTask, 0, issue, title)
	rfMarkCreated(f, id, "record the task")
	rfAddIssue(f, issue, title, true)
	return id
}

func rfNewUnit(f *judgeFixture, issue int, title string) ledger.ItemID {
	id := f.item(ledger.KindUnit, 0, issue, title)
	rfMarkCreated(f, id, "record the unit")
	rfAddIssue(f, issue, title, true)
	return id
}

func rfNewUnitUnder(f *judgeFixture, parent ledger.ItemID, issue int, title string) ledger.ItemID {
	id := f.item(ledger.KindUnit, parent, issue, title)
	rfMarkCreated(f, id, "record the unit")
	rfAddIssue(f, issue, title, true)
	return id
}

func rfSyncUnitIssue(f *judgeFixture, id ledger.ItemID) {
	it, ok := f.itemByID(id)
	if !ok || it.Issue == 0 {
		return
	}
	open := true
	var labels []string
	switch it.Status {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded, ledger.EventReopened:
	case ledger.EventStarted, ledger.EventReturned:
		labels = []string{"in-progress"}
	case ledger.EventSubmitted:
		labels = []string{"needs-acceptance"}
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		open = false
	}
	rfSetIssue(f, it.Issue, open, labels...)
}

func rfSetBranch(f *judgeFixture, name, commit string, at time.Time) {
	var kept []external.Branch
	for _, b := range f.in.Facts.Branches {
		if b.Name != name {
			kept = append(kept, b)
		}
	}
	kept = append(kept, external.Branch{
		Name:       name,
		AppearedAt: at,
		Places: []external.Place{
			{Remote: true, Commit: commit, ChangedAt: at},
			{Clone: "/src/app", Commit: commit, ChangedAt: at},
		},
	})
	f.in.Facts.Branches = kept
}

func rfDeleteBranch(f *judgeFixture, name string) {
	var kept []external.Branch
	for _, b := range f.in.Facts.Branches {
		if b.Name != name {
			kept = append(kept, b)
		}
	}
	f.in.Facts.Branches = kept
}

func rfSetWorktree(f *judgeFixture, branch, commit string, at time.Time) {
	path := "/w/" + branch
	var kept []external.Worktree
	for _, wt := range f.in.Facts.Worktrees {
		if wt.Path != path && wt.Branch != branch {
			kept = append(kept, wt)
		}
	}
	kept = append(kept, external.Worktree{
		Path:       path,
		Clone:      "/src/app",
		Branch:     branch,
		Commit:     commit,
		AppearedAt: at,
	})
	f.in.Facts.Worktrees = kept
}

func rfDeleteWorktree(f *judgeFixture, branch string) {
	var kept []external.Worktree
	for _, wt := range f.in.Facts.Worktrees {
		if wt.Branch != branch {
			kept = append(kept, wt)
		}
	}
	f.in.Facts.Worktrees = kept
}

func rfSetPR(f *judgeFixture, number int, branch, commit string, at time.Time) {
	var kept []external.PullRequest
	for _, pr := range f.in.Facts.PullRequests {
		if pr.Number != number && pr.Branch != branch {
			kept = append(kept, pr)
		}
	}
	kept = append(kept, external.PullRequest{
		Number:     number,
		Title:      "PR",
		Branch:     branch,
		Commit:     commit,
		OpenedAt:   at,
		AppearedAt: at,
	})
	f.in.Facts.PullRequests = kept
}

func rfDeletePR(f *judgeFixture, number int) {
	var kept []external.PullRequest
	for _, pr := range f.in.Facts.PullRequests {
		if pr.Number != number {
			kept = append(kept, pr)
		}
	}
	f.in.Facts.PullRequests = kept
}

func rfLandTarget(f *judgeFixture, unit ledger.ItemID, commit, subject string) {
	f.in.Facts.TargetHead = commit
	f.in.Target = append(f.in.Target, external.TargetCommit{
		Commit:  commit,
		Subject: subject,
		Author:  "merge-train",
		SeenAt:  f.in.Now,
	})
	if f.in.UnitOf == nil {
		f.in.UnitOf = make(map[string]ledger.ItemID)
	}
	f.in.UnitOf[commit] = unit
}

type rfWalkOptions struct {
	omitSubmitLabel     bool
	omitLandCleanup     bool
	lateWorkItemCleanup bool
}

type rfWalkResult struct {
	faults  map[string]rfJudgement
	unit    ledger.ItemID
	cleanup *rfJudgement
}

// rfWalkthrough follows the normal flow in design-skill.md and returns the judgements of intentionally faulted steps.
func rfWalkthrough(t *testing.T, opts rfWalkOptions) rfWalkResult {
	t.Helper()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	c2 := h.commit(base)
	c3 := h.commit(base)
	c4 := h.commit(base)
	c5 := h.commit(base)
	c6 := h.commit(base)
	c7 := h.commit(base)
	c8 := h.commit(base)
	boardCommit1 := h.commit(base)
	boardCommit2 := h.commit(base)
	boardCommit3 := h.commit(base)
	landCommit := h.commit(base)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)

	task := rfNewTask(f, 40, "Deliver config validation")
	unit := rfNewUnitUnder(f, task, 41, "Implement config validation")
	wi := f.item(ledger.KindWorkItem, unit, 0, "Implement validation function")

	results := make(map[string]rfJudgement)
	var cleanup *rfJudgement
	res := rfWalkResult{faults: results, unit: unit}
	check := func(step string) {
		j := rfEvaluate(t, f, h)
		fault := (opts.omitSubmitLabel && step == "submit") ||
			(opts.omitLandCleanup && step == "land") ||
			(opts.lateWorkItemCleanup && step == "submit")
		if fault {
			results[step] = j
			return
		}
		rfRequireClean(t, step, j)
	}

	check("create task, unit and work item")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSetIssue(f, 40, true, "in-progress")
	rfSyncUnitIssue(f, unit)
	check("dispatch")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
	check("replan")

	at := f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41", c1, at)
	rfSetWorktree(f, "feature/unit-41", c1, at)
	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi-41", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/wi-41", c1, at)
	rfSetWorktree(f, "feature/wi-41", c1, at)
	rfSyncUnitIssue(f, unit)
	check("unit started with work item")

	limit := rfShortestActiveLimit(t, f)
	f.in.Pendings[unit] = []ledger.Span{{From: f.in.Now}}
	f.advance(rfNineTenths(limit))
	check("pending question open")
	f.in.Pendings[unit][0].To = f.in.Now
	check("pending question resolved")

	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventCompleted})
	check("work item completed")
	if !opts.lateWorkItemCleanup {
		rfDeleteBranch(f, "feature/wi-41")
		rfDeleteWorktree(f, "feature/wi-41")
	}

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c2})
	if !opts.omitSubmitLabel {
		rfSyncUnitIssue(f, unit)
	}
	rfSetBranch(f, "feature/unit-41", c2, at)
	rfSetWorktree(f, "feature/unit-41", c2, at)
	rfSetPR(f, 500, "feature/unit-41", c2, at)
	check("submit")
	if opts.lateWorkItemCleanup {
		rfDeleteBranch(f, "feature/wi-41")
		rfDeleteWorktree(f, "feature/wi-41")
		j := rfEvaluate(t, f, h)
		cleanup = &j
		rfRequireClean(t, "work item cleanup after submit", j)
	}

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41", c3, at)
	rfSetWorktree(f, "feature/unit-41", c3, at)
	rfSetPR(f, 500, "feature/unit-41", c3, at)
	rfSyncUnitIssue(f, unit)
	check("self rework after submit")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c3})
	rfSyncUnitIssue(f, unit)
	check("resubmit")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: c3, Note: "add tests"})
	rfSyncUnitIssue(f, unit)
	check("returned")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41-rework", StartMet: rfBool(true)})
	rfDeleteBranch(f, "feature/unit-41")
	rfDeleteWorktree(f, "feature/unit-41")
	rfDeletePR(f, 500)
	rfSetBranch(f, "feature/unit-41-rework", c4, at)
	rfSetWorktree(f, "feature/unit-41-rework", c4, at)
	rfSetPR(f, 501, "feature/unit-41-rework", c4, at)
	rfSyncUnitIssue(f, unit)
	check("rework on a new branch")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c4})
	rfSyncUnitIssue(f, unit)
	check("submit after rework")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c4})
	rfSyncUnitIssue(f, unit)
	check("approve")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: c4, Note: "omission found after approval"})
	rfSyncUnitIssue(f, unit)
	check("returned after approval")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41-rework", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41-rework", c5, at)
	rfSetWorktree(f, "feature/unit-41-rework", c5, at)
	rfSetPR(f, 501, "feature/unit-41-rework", c5, at)
	rfSyncUnitIssue(f, unit)
	check("rework after approval return")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c5})
	rfSyncUnitIssue(f, unit)
	check("submit after approval return")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c5})
	rfSyncUnitIssue(f, unit)
	check("approve after approval return")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41-rework", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41-rework", c6, at)
	rfSetWorktree(f, "feature/unit-41-rework", c6, at)
	rfSetPR(f, 501, "feature/unit-41-rework", c6, at)
	rfSyncUnitIssue(f, unit)
	check("conflict rework after approval")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c6})
	rfSyncUnitIssue(f, unit)
	check("submit after conflict rework")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c6})
	rfSyncUnitIssue(f, unit)
	check("approve after conflict rework")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-41", Commit: boardCommit1, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/unit-41", boardCommit1, at)
	rfSyncUnitIssue(f, unit)
	check("board")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "segment needs rebuild"})
	rfDeleteBranch(f, "merge/unit-41")
	rfSyncUnitIssue(f, unit)
	check("unboard")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-41", Commit: boardCommit2, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/unit-41", boardCommit2, at)
	rfSyncUnitIssue(f, unit)
	check("reboard from unboarded")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "rework after stop request"})
	rfDeleteBranch(f, "merge/unit-41")
	rfSyncUnitIssue(f, unit)
	check("unboard after reboard")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41-rework", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41-rework", c7, at)
	rfSetWorktree(f, "feature/unit-41-rework", c7, at)
	rfSetPR(f, 501, "feature/unit-41-rework", c7, at)
	rfSyncUnitIssue(f, unit)
	check("rework after unboard")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c7})
	rfSyncUnitIssue(f, unit)
	check("submit after unboard")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c7})
	rfSyncUnitIssue(f, unit)
	check("approve after unboard")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-41", Commit: boardCommit3, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/unit-41", boardCommit3, at)
	rfSyncUnitIssue(f, unit)
	check("board after unboard rework")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "rework after stop request"})
	rfDeleteBranch(f, "merge/unit-41")
	rfSyncUnitIssue(f, unit)
	check("unboard again")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: c7, Note: "return after stop request"})
	rfSyncUnitIssue(f, unit)
	check("returned after unboard")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-41-rework", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-41-rework", c8, at)
	rfSetWorktree(f, "feature/unit-41-rework", c8, at)
	rfSetPR(f, 501, "feature/unit-41-rework", c8, at)
	rfSyncUnitIssue(f, unit)
	check("rework after unboard return")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c8})
	rfSyncUnitIssue(f, unit)
	check("submit after unboard return")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c8})
	rfSyncUnitIssue(f, unit)
	check("approve after unboard return")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-41", Commit: landCommit, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/unit-41", landCommit, at)
	rfSyncUnitIssue(f, unit)
	check("board before land")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: landCommit})
	rfLandTarget(f, unit, landCommit, "Implement config validation")
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	cleanupLand := func() {
		rfDeleteBranch(f, "feature/unit-41-rework")
		rfDeleteWorktree(f, "feature/unit-41-rework")
		rfDeletePR(f, 501)
		rfDeleteBranch(f, "feature/wi-41")
		rfDeleteWorktree(f, "feature/wi-41")
		rfDeleteBranch(f, "merge/unit-41")
	}
	if !opts.omitLandCleanup {
		cleanupLand()
	}
	check("land")
	if opts.lateWorkItemCleanup {
		res.cleanup = cleanup
	}
	if opts.omitLandCleanup {
		cleanupLand()
		j := rfEvaluate(t, f, h)
		res.cleanup = &j
		rfRequireClean(t, "land cleanup after late cleanup", j)
		return res
	}

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "reopen"})
	rfSyncUnitIssue(f, unit)
	check("unit reopened after landed")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
	rfSyncUnitIssue(f, unit)
	check("reopened unit dispatched")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "no longer needed"})
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	check("reopened unit withdrawn")

	unit2 := rfNewUnitUnder(f, task, 42, "Update usage docs")
	rfRecord(f, unit2, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit2)
	check("second unit dispatched")

	at = f.in.Now
	rfRecord(f, unit2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-42", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-42", base, at)
	rfSetWorktree(f, "feature/unit-42", base, at)
	rfSyncUnitIssue(f, unit2)
	check("second unit started")

	rfRecord(f, unit2, ledger.EventRecord{Event: ledger.EventSubmitted, Note: "only changed usage docs"})
	rfSyncUnitIssue(f, unit2)
	check("second unit submitted without commit")

	rfRecord(f, unit2, ledger.EventRecord{Event: ledger.EventApproved})
	rfSyncUnitIssue(f, unit2)
	check("second unit approved without commit")

	rfRecord(f, unit2, ledger.EventRecord{Event: ledger.EventCompleted})
	rfDeleteBranch(f, "feature/unit-42")
	rfDeleteWorktree(f, "feature/unit-42")
	rfSyncUnitIssue(f, unit2)
	f.in.Recheck[unit2] = true
	check("second unit completed")

	rfSetIssue(f, 40, true, "needs-acceptance")
	check("task wrap-up")

	rfSetIssue(f, 40, false)
	rfRecord(f, task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: rfBool(true)})
	f.in.Recheck[task] = true
	check("task completed")

	at = f.in.Now
	round1 := &external.CIRound{Commit: landCommit, Attempt: 1, StartedAt: at}
	f.in.Facts.CI = round1
	check("target CI started")

	round1.FinishedAt = f.in.Now
	check("target CI finished")
	f.advance(rfNineTenths(rfProjectRuleLimit(t, f.in.Rules, rules.TargetCIStarted)))
	check("target CI stayed finished")

	at = f.in.Now
	round2 := &external.CIRound{Commit: landCommit, Attempt: 2, StartedAt: at}
	f.in.Facts.CI = round2
	check("failing target CI started")

	at = f.in.Now
	round2.FinishedAt = at
	round2.Failed = []string{"test"}
	f.in.Facts.CI = round2
	f.in.Facts.CIFailure = round2
	f.in.Facts.CIFailingSince = at
	check("target CI failed")

	f.in.Facts.CIFailure = nil
	f.in.Facts.CIFailingSince = time.Time{}
	at = f.in.Now
	f.in.Facts.CI = &external.CIRound{Commit: landCommit, Attempt: 3, StartedAt: at, FinishedAt: at}
	check("target CI recovered")
	f.advance(rfNineTenths(rfProjectRuleLimit(t, f.in.Rules, rules.TargetCIFailed)))
	check("target CI stayed recovered")

	rfRecord(f, task, ledger.EventRecord{Event: ledger.EventReopened, Note: "continue adding a unit"})
	rfSetIssue(f, 40, true)
	f.in.Recheck[task] = true
	check("task reopened")

	unit3 := rfNewUnitUnder(f, task, 43, "continue improving")
	rfRecord(f, unit3, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSetIssue(f, 40, true, "in-progress")
	rfSyncUnitIssue(f, unit3)
	check("task reopened and new unit dispatched")

	res.cleanup = cleanup
	return res
}

func TestRulesFileFlowWalkthrough(t *testing.T) {
	t.Parallel()
	if res := rfWalkthrough(t, rfWalkOptions{}); len(res.faults) != 0 {
		t.Fatalf("faults = %+v, want none", res.faults)
	}
}

func TestRulesFileFlowWalkthroughControls(t *testing.T) {
	t.Parallel()

	t.Run("submit without changing label", func(t *testing.T) {
		t.Parallel()
		res := rfWalkthrough(t, rfWalkOptions{omitSubmitLabel: true})
		result, ok := res.faults["submit"]
		if !ok || len(res.faults) != 1 {
			t.Fatalf("fault steps = %+v, want only submit", res.faults)
		}
		found := rfRequireExternalOnly(t, "submit control", result)
		if len(found) != 1 {
			t.Fatalf("Found = %+v, want one issue-state-mismatch", found)
		}
		c := found[0]
		if c.Kind != KindIssueStateMismatch {
			t.Errorf("candidate Kind = %s, want issue-state-mismatch", c.Kind)
		}
		wantKey := fmt.Sprintf("item/%d/%s", res.unit, ledger.EventSubmitted)
		if c.Key != wantKey {
			t.Errorf("candidate Key = %q, want %q", c.Key, wantKey)
		}
		if !slices.Equal(c.Tell, []rules.Role{rules.RoleAssignee}) {
			t.Errorf("candidate Tell = %v, want [assignee]", c.Tell)
		}
	})

	t.Run("land without deleting branch", func(t *testing.T) {
		t.Parallel()
		res := rfWalkthrough(t, rfWalkOptions{omitLandCleanup: true})
		result, ok := res.faults["land"]
		if !ok || len(res.faults) != 1 {
			t.Fatalf("fault steps = %+v, want only land", res.faults)
		}
		found := rfRequireExternalOnly(t, "land control", result)
		wantKeys := []string{
			fmt.Sprintf("item/%d/branch/feature/unit-41-rework", res.unit),
			fmt.Sprintf("item/%d/branch/merge/unit-41", res.unit),
		}
		if len(found) != len(wantKeys) {
			t.Fatalf("Found = %+v, want %d ref-left-behind candidates", found, len(wantKeys))
		}
		gotKeys := make([]string, 0, len(found))
		for _, c := range found {
			if c.Kind != KindRefLeftBehind {
				t.Errorf("candidate Kind = %s, want ref-left-behind: %+v", c.Kind, c)
			}
			if c.Item != res.unit {
				t.Errorf("candidate Item = %d, want %d", c.Item, res.unit)
			}
			if !slices.Equal(c.Tell, []rules.Role{rules.RoleAssignee}) {
				t.Errorf("candidate Tell = %v, want [assignee]", c.Tell)
			}
			gotKeys = append(gotKeys, c.Key)
		}
		if !slices.Equal(gotKeys, wantKeys) {
			t.Errorf("candidate keys = %v, want %v", gotKeys, wantKeys)
		}
		if res.cleanup == nil {
			t.Fatal("late land cleanup judgement missing")
		}
		if len(res.cleanup.External.Found) != 0 || len(res.cleanup.External.Frozen) != 0 ||
			len(res.cleanup.Flow.Found) != 0 || len(res.cleanup.Flow.Frozen) != 0 {
			t.Errorf("after late land cleanup: External = %+v, Flow = %+v; want clean", res.cleanup.External, res.cleanup.Flow)
		}
	})

	t.Run("clean work item branches after submit", func(t *testing.T) {
		t.Parallel()
		res := rfWalkthrough(t, rfWalkOptions{lateWorkItemCleanup: true})
		result, ok := res.faults["submit"]
		if !ok || len(res.faults) != 1 {
			t.Fatalf("fault steps = %+v, want only submit", res.faults)
		}
		found := rfRequireExternalOnly(t, "late work item cleanup", result)
		if len(found) != 1 {
			t.Fatalf("Found = %+v, want one ref-left-behind candidate", found)
		}
		c := found[0]
		wantKey := fmt.Sprintf("item/%d/branch/feature/wi-41", res.unit)
		if c.Kind != KindRefLeftBehind || c.Key != wantKey {
			t.Errorf("candidate = %+v, want %s %s", c, KindRefLeftBehind, wantKey)
		}
		if c.Item != res.unit || !slices.Equal(c.Tell, []rules.Role{rules.RoleAssignee}) {
			t.Errorf("candidate Item, Tell = %d, %v; want %d, [assignee]", c.Item, c.Tell, res.unit)
		}
		for _, part := range []string{"unit Submitted", "work item 3 branch", "feature/wi-41", "worktree /w/feature/wi-41"} {
			if !strings.Contains(c.Text, part) {
				t.Errorf("Text = %q, missing %q", c.Text, part)
			}
		}
		if res.cleanup == nil {
			t.Fatal("post-submit cleanup judgement missing")
		}
		if len(res.cleanup.External.Found) != 0 || len(res.cleanup.External.Frozen) != 0 ||
			len(res.cleanup.Flow.Found) != 0 || len(res.cleanup.Flow.Frozen) != 0 {
			t.Errorf("after late work item cleanup: External = %+v, Flow = %+v; want clean", res.cleanup.External, res.cleanup.Flow)
		}
	})
}

// TestRulesFileFlowDependencies checks start- and board-blocking dependencies, engineer changes and target commits.
func TestRulesFileFlowDependencies(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	cBoard := h.commit(base)
	cPre := h.commit(base)
	dPre := h.commit(base)
	dBoardLand := h.commit(dPre)
	cStart := h.commit(base)
	dStart := h.commit(dBoardLand)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)

	prereq := rfNewUnit(f, 60, "Prerequisite unit")
	boardDep := rfNewUnit(f, 62, "Unit waiting to board")

	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, boardDep)
	rfCheckClean(t, f, h, "board-blocked unit dispatched")

	at := f.in.Now
	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/board-dep", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/board-dep", base, at)
	rfSetWorktree(f, "feature/board-dep", base, at)
	rfSyncUnitIssue(f, boardDep)
	rfCheckClean(t, f, h, "board-blocked unit started")

	at = f.in.Now
	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: cBoard})
	rfSetBranch(f, "feature/board-dep", cBoard, at)
	rfSetWorktree(f, "feature/board-dep", cBoard, at)
	rfSyncUnitIssue(f, boardDep)
	rfCheckClean(t, f, h, "board-blocked unit submitted")

	at = f.in.Now
	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventApproved, Commit: cBoard})
	boardDeps := []ledger.Dependency{{On: prereq, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false, Reason: "wait for prerequisite unit to land"}}
	f.in.Deps[boardDep] = boardDeps
	f.in.Blocking[boardDep] = &ledger.Blocking{Step: ledger.StepBoard, Dependencies: append([]ledger.Dependency(nil), boardDeps...), Since: at}
	f.in.Blocked[boardDep] = map[ledger.Step][]ledger.Span{ledger.StepBoard: {{From: at}}}
	rfSyncUnitIssue(f, boardDep)

	startDep := rfNewUnit(f, 61, "Unit waiting for approval")
	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	startDeps := []ledger.Dependency{{On: prereq, Until: ledger.EventApproved, Blocks: ledger.StepStart, Met: false, Reason: "wait for prerequisite unit approval"}}
	f.in.Deps[startDep] = startDeps
	f.in.Blocking[startDep] = &ledger.Blocking{Step: ledger.StepStart, Dependencies: append([]ledger.Dependency(nil), startDeps...), Since: at}
	f.in.Blocked[startDep] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: at}}}
	rfSyncUnitIssue(f, startDep)
	rfCheckClean(t, f, h, "board-blocked unit approved and start-blocked unit dispatched")

	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
	rfSyncUnitIssue(f, prereq)
	rfCheckClean(t, f, h, "prerequisite dispatched and reassigned")

	at = f.in.Now
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/prereq", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/prereq", base, at)
	rfSetWorktree(f, "feature/prereq", base, at)
	rfSyncUnitIssue(f, prereq)
	rfCheckClean(t, f, h, "prerequisite started")

	at = f.in.Now
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: cPre})
	rfSetBranch(f, "feature/prereq", cPre, at)
	rfSetWorktree(f, "feature/prereq", cPre, at)
	rfSyncUnitIssue(f, prereq)
	rfCheckClean(t, f, h, "prerequisite submitted")

	at = f.in.Now
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventApproved, Commit: cPre})
	rfSyncUnitIssue(f, prereq)
	f.in.Deps[startDep][0].Met = true
	f.in.Blocking[startDep] = nil
	f.in.Blocked[startDep][ledger.StepStart][0].To = at
	rfCheckClean(t, f, h, "prerequisite approved and start dependency met")

	at = f.in.Now
	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/start-dep", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/start-dep", base, at)
	rfSetWorktree(f, "feature/start-dep", base, at)
	rfSyncUnitIssue(f, startDep)
	rfCheckClean(t, f, h, "start-blocked unit started")

	at = f.in.Now
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/prereq", Commit: dPre, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/prereq", dPre, at)
	rfSyncUnitIssue(f, prereq)
	rfCheckClean(t, f, h, "prerequisite boarded")

	at = f.in.Now
	rfRecord(f, prereq, ledger.EventRecord{Event: ledger.EventLanded, Commit: dPre})
	rfLandTarget(f, prereq, dPre, "Prerequisite unit")
	rfDeleteBranch(f, "feature/prereq")
	rfDeleteBranch(f, "merge/prereq")
	rfDeleteWorktree(f, "feature/prereq")
	rfSyncUnitIssue(f, prereq)
	f.in.Recheck[prereq] = true
	f.in.Deps[boardDep][0].Met = true
	f.in.Blocking[boardDep] = nil
	f.in.Blocked[boardDep][ledger.StepBoard][0].To = at
	rfCheckClean(t, f, h, "prerequisite landed and board dependency met")

	at = f.in.Now
	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/board-dep", Commit: dBoardLand, Base: dPre, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/board-dep", dBoardLand, at)
	rfSyncUnitIssue(f, boardDep)
	rfCheckClean(t, f, h, "board-blocked unit boarded")

	rfRecord(f, boardDep, ledger.EventRecord{Event: ledger.EventLanded, Commit: dBoardLand})
	rfLandTarget(f, boardDep, dBoardLand, "Unit waiting to board")
	rfDeleteBranch(f, "feature/board-dep")
	rfDeleteBranch(f, "merge/board-dep")
	rfDeleteWorktree(f, "feature/board-dep")
	rfSyncUnitIssue(f, boardDep)
	f.in.Recheck[boardDep] = true
	rfCheckClean(t, f, h, "board-blocked unit landed")

	at = f.in.Now
	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: cStart})
	rfSetBranch(f, "feature/start-dep", cStart, at)
	rfSetWorktree(f, "feature/start-dep", cStart, at)
	rfSyncUnitIssue(f, startDep)
	rfCheckClean(t, f, h, "start-blocked unit submitted")

	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventApproved, Commit: cStart})
	rfSyncUnitIssue(f, startDep)
	rfCheckClean(t, f, h, "start-blocked unit approved")

	at = f.in.Now
	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/start-dep", Commit: dStart, Base: dBoardLand, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/start-dep", dStart, at)
	rfSyncUnitIssue(f, startDep)
	rfCheckClean(t, f, h, "start-blocked unit boarded")

	rfRecord(f, startDep, ledger.EventRecord{Event: ledger.EventLanded, Commit: dStart})
	rfLandTarget(f, startDep, dStart, "Unit waiting for approval")
	rfDeleteBranch(f, "feature/start-dep")
	rfDeleteBranch(f, "merge/start-dep")
	rfDeleteWorktree(f, "feature/start-dep")
	rfSyncUnitIssue(f, startDep)
	f.in.Recheck[startDep] = true
	rfCheckClean(t, f, h, "start-blocked unit landed")
}

// TestRulesFileFlowWithdrawReopen checks withdrawal with an open work item, cleanup, reopening and redispatch.
func TestRulesFileFlowWithdrawReopen(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	c2 := h.commit(base)
	d2 := h.commit(base)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)
	unit := rfNewUnit(f, 71, "Unit redone after withdrawal")
	wi := f.item(ledger.KindWorkItem, unit, 0, "Implement change reused after withdrawal")
	rfCheckClean(t, f, h, "create unit and work item")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "dispatch")

	at := f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/withdraw-1", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/withdraw-1", base, at)
	rfSetWorktree(f, "feature/withdraw-1", base, at)
	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi-withdraw-1", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/wi-withdraw-1", base, at)
	rfSetWorktree(f, "feature/wi-withdraw-1", base, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "start with work item branch")

	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventCompleted})
	rfCheckClean(t, f, h, "work item completed")
	rfDeleteBranch(f, "feature/wi-withdraw-1")
	rfDeleteWorktree(f, "feature/wi-withdraw-1")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c1})
	rfSetBranch(f, "feature/withdraw-1", c1, at)
	rfSetWorktree(f, "feature/withdraw-1", c1, at)
	rfSetPR(f, 701, "feature/withdraw-1", c1, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "submit")

	wi2 := f.item(ledger.KindWorkItem, unit, 0, "Work item withdrawn with its unit")
	at = f.in.Now
	rfRecord(f, wi2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi-withdraw-2", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/wi-withdraw-2", base, at)
	rfSetWorktree(f, "feature/wi-withdraw-2", base, at)

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "no longer need this change"})
	rfRecord(f, wi2, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "withdraw with the unit"})
	rfDeleteBranch(f, "feature/withdraw-1")
	rfDeleteBranch(f, "feature/wi-withdraw-1")
	rfDeleteBranch(f, "feature/wi-withdraw-2")
	rfDeleteWorktree(f, "feature/withdraw-1")
	rfDeleteWorktree(f, "feature/wi-withdraw-1")
	rfDeleteWorktree(f, "feature/wi-withdraw-2")
	rfDeletePR(f, 701)
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	rfCheckClean(t, f, h, "withdraw with work item and clean up")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "reopen"})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "reopen")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "redispatch")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/withdraw-2", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/withdraw-2", base, at)
	rfSetWorktree(f, "feature/withdraw-2", base, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "start again")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c2})
	rfSetBranch(f, "feature/withdraw-2", c2, at)
	rfSetWorktree(f, "feature/withdraw-2", c2, at)
	rfSetPR(f, 702, "feature/withdraw-2", c2, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "submit again")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c2})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "approve again")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/withdraw", Commit: d2, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/withdraw", d2, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "board again")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: d2})
	rfLandTarget(f, unit, d2, "Unit redone after withdrawal")
	rfDeleteBranch(f, "feature/withdraw-2")
	rfDeleteBranch(f, "merge/withdraw")
	rfDeleteWorktree(f, "feature/withdraw-2")
	rfDeletePR(f, 702)
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	rfCheckClean(t, f, h, "land again")
}

// TestRulesFileFlowTargetCI checks the target branch CI limits from start to finish and failure to recovery.
func TestRulesFileFlowTargetCI(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	r := loadRulesFile(t)
	f.in.Rules = r
	h := newRFHistory()
	base := h.commit()
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)
	rfCheckClean(t, f, h, "before CI")

	at := f.in.Now
	round := &external.CIRound{Commit: base, Attempt: 1, StartedAt: at}
	f.in.Facts.CI = round
	rfCheckClean(t, f, h, "CI started")

	round.FinishedAt = f.in.Now
	rfCheckClean(t, f, h, "CI finished")
	f.advance(rfNineTenths(rfProjectRuleLimit(t, r, rules.TargetCIStarted)))
	rfCheckClean(t, f, h, "CI stayed finished")

	at = f.in.Now
	failing := &external.CIRound{Commit: base, Attempt: 2, StartedAt: at}
	f.in.Facts.CI = failing
	rfCheckClean(t, f, h, "failing CI started")

	at = f.in.Now
	failing.FinishedAt = at
	failing.Failed = []string{"test"}
	f.in.Facts.CIFailure = failing
	f.in.Facts.CIFailingSince = at
	rfCheckClean(t, f, h, "CI failed")

	at = f.in.Now
	f.in.Facts.CIFailure = nil
	f.in.Facts.CIFailingSince = time.Time{}
	f.in.Facts.CI = &external.CIRound{Commit: base, Attempt: 3, StartedAt: at, FinishedAt: at}
	rfCheckClean(t, f, h, "CI recovered")
	f.advance(rfNineTenths(rfProjectRuleLimit(t, r, rules.TargetCIFailed)))
	rfCheckClean(t, f, h, "CI stayed recovered")
}

// TestRulesFileFlowBackfill checks a boarded event backfilled after the merge train already landed the segment.
func TestRulesFileFlowBackfill(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	landCommit := h.commit(c1)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)
	unit := rfNewUnit(f, 81, "Unit boarded by backfill")
	rfCheckClean(t, f, h, "create unit")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "dispatch")

	at := f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/backfill", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/backfill", c1, at)
	rfSetWorktree(f, "feature/backfill", c1, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "start")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c1})
	rfSetBranch(f, "feature/backfill", c1, at)
	rfSetWorktree(f, "feature/backfill", c1, at)
	rfSetPR(f, 801, "feature/backfill", c1, at)
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "submit")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c1})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "approve")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{
		Event:      ledger.EventBoarded,
		Branch:     "merge/backfill",
		Commit:     landCommit,
		Base:       base,
		Backfilled: true,
	})
	rfSetBranch(f, "merge/backfill", landCommit, at)
	rfSyncUnitIssue(f, unit)

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: landCommit})
	rfLandTarget(f, unit, landCommit, "Unit boarded by backfill")
	rfDeleteBranch(f, "feature/backfill")
	rfDeleteBranch(f, "merge/backfill")
	rfDeleteWorktree(f, "feature/backfill")
	rfDeletePR(f, 801)
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	rfCheckClean(t, f, h, "landed with backfilled boarding")
}

func rfEffectiveLimit(r rules.Within) time.Duration {
	if r.Limit.Fixed > 0 {
		return r.Limit.Fixed
	}
	return r.Limit.AtLeast
}

type rfOverdueWant struct {
	rule rules.Within
	item ledger.ItemID
}

func rfRequireOverdue(t *testing.T, f *judgeFixture, label string, expected []rfOverdueWant) {
	t.Helper()
	j := rfJudgeAtCurrent(f, nil)
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 {
		t.Fatalf("%s: judgeExternal Found = %+v, Frozen = %+v, want none", label, j.External.Found, j.External.Frozen)
	}
	if len(j.Flow.Frozen) != 0 {
		t.Fatalf("%s: judgeFlow Frozen = %+v, want none", label, j.Flow.Frozen)
	}
	want := make(map[string]rfOverdueWant, len(expected))
	for _, e := range expected {
		key := timingKey(e.rule, e.item)
		if _, ok := want[key]; ok {
			t.Fatalf("%s: duplicate expected key %q", label, key)
		}
		want[key] = e
	}
	if len(j.Flow.Found) != len(want) {
		t.Fatalf("%s: judgeFlow Found = %+v, want %d overdue candidates", label, j.Flow.Found, len(want))
	}
	for _, c := range j.Flow.Found {
		if c.Kind != KindOverdue {
			t.Errorf("%s: candidate Kind = %s, want overdue", label, c.Kind)
		}
		e, ok := want[c.Key]
		if !ok {
			t.Errorf("%s: unexpected candidate %s %q: %+v", label, c.Kind, c.Key, c)
			continue
		}
		if c.Project != f.in.Project.ID {
			t.Errorf("%s: candidate Project = %d, want %d", label, c.Project, f.in.Project.ID)
		}
		if c.Item != e.item {
			t.Errorf("%s: candidate Item = %d, want %d", label, c.Item, e.item)
		}
		if !slices.Equal(c.Tell, e.rule.Tell) {
			t.Errorf("%s: candidate Tell = %v, want %v", label, c.Tell, e.rule.Tell)
		}
		delete(want, c.Key)
	}
	if len(want) != 0 {
		t.Fatalf("%s: missing overdue candidates %v", label, want)
	}
}

func rfVerifyOverdue(t *testing.T, r *rules.Rules, want withinWant, setup func(*judgeFixture) ledger.ItemID) {
	t.Helper()
	baseRule := r.Within[mustFindWithin(t, r, want)]
	limit := rfEffectiveLimit(baseRule)
	if limit <= 0 {
		t.Fatalf("rule after=%s effective limit = %v, want positive", want.after, limit)
	}
	newCase := func() (*judgeFixture, ledger.ItemID) {
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		return f, setup(f)
	}

	fExact, _ := newCase()
	fExact.advance(limit)
	rfRequireClean(t, want.after+" at limit", rfJudgeAtCurrent(fExact, nil))

	fOver, item := newCase()
	fOver.advance(limit + time.Minute)
	rfRequireOverdue(t, fOver, want.after+" limit+1m", []rfOverdueWant{{rule: baseRule, item: item}})

	if !needsDoubleWithinWant(want) {
		return
	}
	doubleRule := r.Within[mustFindWithin(t, r, withinWant{
		after:  want.after,
		kinds:  want.kinds,
		expect: want.expect,
		tell:   []rules.Role{oppositeRole(want.tell[0])},
	})]
	twice := 2 * limit

	fTwice, item := newCase()
	fTwice.advance(twice)
	rfRequireOverdue(t, fTwice, want.after+" at twice limit", []rfOverdueWant{{rule: baseRule, item: item}})

	fOverTwice, item := newCase()
	fOverTwice.advance(twice + time.Minute)
	rfRequireOverdue(t, fOverTwice, want.after+" twice limit+1m", []rfOverdueWant{
		{rule: baseRule, item: item},
		{rule: doubleRule, item: item},
	})
}

func rfSetupOverdue(t *testing.T, f *judgeFixture, want withinWant) ledger.ItemID {
	t.Helper()
	kind := ledger.Kind("")
	if len(want.kinds) == 1 {
		kind = want.kinds[0]
	}
	switch want.after + "/" + string(kind) {
	case "created/unit":
		return rfNewUnit(f, 101, "New unit")
	case "reopened/unit":
		u := rfNewUnit(f, 102, "Reopened unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn})
		rfSyncUnitIssue(f, u)
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened})
		rfSyncUnitIssue(f, u)
		return u
	case "dispatched/unit":
		u := rfNewUnit(f, 103, "Dispatched unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, u)
		return u
	case "started/unit":
		u := rfNewUnit(f, 104, "In-progress unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, u)
		return u
	case "started/work-item":
		f.in.Usual[usualKey{Kind: ledger.KindUnit, From: ledger.EventCreated, To: string(ledger.EventDispatched)}] = usual{Median: time.Hour, Count: 5}
		u := rfNewUnit(f, 105, "Owning unit")
		wi := f.item(ledger.KindWorkItem, u, 0, "Work item")
		rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, u)
		return wi
	case "submitted/unit":
		u := rfNewUnit(f, 106, "Submitted unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		rfSyncUnitIssue(f, u)
		return u
	case "returned/unit":
		u := rfNewUnit(f, 107, "Returned unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned})
		rfSyncUnitIssue(f, u)
		return u
	case "approved/unit":
		u := rfNewUnit(f, 108, "Approved unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		rfSyncUnitIssue(f, u)
		return u
	case "boarded/unit":
		u := rfNewUnit(f, 109, "Boarded unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: rfBool(true)})
		rfSyncUnitIssue(f, u)
		return u
	case "unboarded/unit":
		u := rfNewUnit(f, 110, "Unboarded unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventUnboarded})
		rfSyncUnitIssue(f, u)
		return u
	case "children-ended/task":
		task := rfNewTask(f, 111, "Task awaiting finish")
		u := rfNewUnitUnder(f, task, 112, "Ended unit")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn})
		rfSyncUnitIssue(f, u)
		return task
	case "target-ci-started/":
		f.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567890abcdef1234567890abcdef12", Attempt: 1, StartedAt: f.in.Now}
		return 0
	case "target-ci-failed/":
		at := f.in.Now
		round := &external.CIRound{Commit: "abcdef1234567890abcdef1234567890abcdef12", Attempt: 1, StartedAt: at, FinishedAt: at, Failed: []string{"test"}}
		f.in.Facts.CI = round
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = at
		return 0
	default:
		t.Fatalf("rfSetupOverdue: unsupported rule after=%q kind=%q", want.after, kind)
		return 0
	}
}

func rfSetupDependencyStart(f *judgeFixture) ledger.ItemID {
	dep := rfNewUnit(f, 113, "Prerequisite unit")
	rfRecord(f, dep, ledger.EventRecord{Event: ledger.EventWithdrawn})
	rfSyncUnitIssue(f, dep)
	u := rfNewUnit(f, 114, "Unit waiting on start dependency")
	at := f.in.Now
	deps := []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false, Reason: "wait for prerequisite landing"}}
	f.in.Deps[u] = deps
	f.in.Blocking[u] = &ledger.Blocking{Step: ledger.StepStart, Dependencies: append([]ledger.Dependency(nil), deps...), Since: at}
	f.in.Blocked[u] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: at}}}
	return u
}

func rfSetupDependencyBoard(f *judgeFixture) ledger.ItemID {
	dep := rfNewUnit(f, 115, "Prerequisite unit")
	rfRecord(f, dep, ledger.EventRecord{Event: ledger.EventWithdrawn})
	rfSyncUnitIssue(f, dep)
	u := rfNewUnit(f, 116, "Unit waiting on board dependency")
	rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
	rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
	rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
	rfSyncUnitIssue(f, u)
	at := f.in.Now
	deps := []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false, Reason: "wait for prerequisite landing"}}
	f.in.Deps[u] = deps
	f.in.Blocking[u] = &ledger.Blocking{Step: ledger.StepBoard, Dependencies: append([]ledger.Dependency(nil), deps...), Since: at}
	f.in.Blocked[u] = map[ledger.Step][]ledger.Span{ledger.StepBoard: {{From: at}}}
	return u
}

func rfDependencyStartRules(t *testing.T, r *rules.Rules) (owner, assignee, dependency rules.Within) {
	t.Helper()
	owner = r.Within[mustFindWithin(t, r, withinWant{
		after:  string(ledger.EventCreated),
		kinds:  []ledger.Kind{ledger.KindUnit},
		expect: []string{string(ledger.EventDispatched)},
		tell:   []rules.Role{rules.RoleOwner},
	})]
	assignee = r.Within[mustFindWithin(t, r, withinWant{
		after:  string(ledger.EventCreated),
		kinds:  []ledger.Kind{ledger.KindUnit},
		expect: []string{string(ledger.EventDispatched)},
		tell:   []rules.Role{rules.RoleAssignee},
	})]
	dependency = r.Within[mustFindWithin(t, r, withinTable[11])]
	return owner, assignee, dependency
}

func rfDependencyStartLimits(t *testing.T, r *rules.Rules) []time.Duration {
	t.Helper()
	owner, assignee, dependency := rfDependencyStartRules(t, r)
	var limits []time.Duration
	for _, rule := range []rules.Within{owner, assignee, dependency} {
		limit := rfEffectiveLimit(rule)
		if limit <= 0 {
			t.Fatalf("%s/%v effective limit = %v, want positive", rule.After, rule.Tell, limit)
		}
		if !slices.Contains(limits, limit) {
			limits = append(limits, limit)
		}
	}
	return limits
}

// rfDependencyStartWants returns the overdue candidates expected for a created
// unit whose own start dependency is still unmet: dispatch timing stays paused
// while the open start block covers the whole window, and dependency-waiting
// appears only after its own limit.
func rfDependencyStartWants(t *testing.T, r *rules.Rules, item ledger.ItemID, elapsed time.Duration) []rfOverdueWant {
	t.Helper()
	_, _, dependency := rfDependencyStartRules(t, r)
	if elapsed > rfEffectiveLimit(dependency) {
		return []rfOverdueWant{{rule: dependency, item: item}}
	}
	return nil
}

func rfVerifyDependencyStartOverdue(t *testing.T, r *rules.Rules, want withinWant) {
	t.Helper()
	baseRule := r.Within[mustFindWithin(t, r, want)]
	if limit := rfEffectiveLimit(baseRule); limit <= 0 {
		t.Fatalf("rule after=%s effective limit = %v, want positive", want.after, limit)
	}
	for _, limit := range rfDependencyStartLimits(t, r) {
		for _, elapsed := range []time.Duration{limit, limit + time.Minute} {
			f := newJudgeFixture(rfNow())
			f.in.Rules = r
			item := rfSetupDependencyStart(f)
			f.advance(elapsed)
			label := fmt.Sprintf("dependency-waiting start at %s", timingFormatDuration(elapsed))
			expected := rfDependencyStartWants(t, r, item, elapsed)
			if len(expected) == 0 {
				rfRequireClean(t, label, rfJudgeAtCurrent(f, nil))
				continue
			}
			rfRequireOverdue(t, f, label, expected)
			rfRequireStartDependencyOpen(t, f, item, label)
		}
	}
}

func rfWithinName(w withinWant) string {
	name := w.after
	if len(w.kinds) > 0 {
		name += "-" + string(w.kinds[0])
	}
	if len(w.tell) == 1 {
		name += "-" + string(w.tell[0])
	} else {
		name += "-paired"
	}
	return name
}

// TestRulesFileFlowOverdue checks REQ-workflow-033 and REQ-workflow-034 for every row of the table.
func TestRulesFileFlowOverdue(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	for _, want := range withinTable {
		want := want
		if want.after == rules.DependencyWaiting {
			t.Run(rfWithinName(want), func(t *testing.T) {
				t.Parallel()
				t.Run("start", func(t *testing.T) {
					t.Parallel()
					rfVerifyDependencyStartOverdue(t, r, want)
				})
				t.Run("board", func(t *testing.T) {
					t.Parallel()
					rfVerifyOverdue(t, r, want, rfSetupDependencyBoard)
				})
			})
			continue
		}
		t.Run(rfWithinName(want), func(t *testing.T) {
			t.Parallel()
			rfVerifyOverdue(t, r, want, func(f *judgeFixture) ledger.ItemID {
				return rfSetupOverdue(t, f, want)
			})
		})
	}
}

func rfDependencyWaitingRule(t *testing.T, r *rules.Rules) rules.Within {
	t.Helper()
	return r.Within[mustFindWithin(t, r, withinTable[11])]
}

func rfUnitDispatchRules(t *testing.T, r *rules.Rules, status ledger.Event) (owner, assignee rules.Within) {
	t.Helper()
	switch status {
	case ledger.EventCreated, ledger.EventReopened:
	default:
		t.Fatalf("rfUnitDispatchRules: unsupported status %q", status)
	}
	expect := []string{string(ledger.EventDispatched)}
	owner = rfWithinRule(t, r, string(status), ledger.KindUnit, expect, rules.RoleOwner)
	assignee = rfWithinRule(t, r, string(status), ledger.KindUnit, expect, rules.RoleAssignee)
	return owner, assignee
}

func rfUnitDispatchWants(t *testing.T, r *rules.Rules, status ledger.Event, unit ledger.ItemID, elapsed time.Duration) []rfOverdueWant {
	t.Helper()
	owner, assignee := rfUnitDispatchRules(t, r, status)
	var out []rfOverdueWant
	if elapsed > rfEffectiveLimit(owner) {
		out = append(out, rfOverdueWant{rule: owner, item: unit})
	}
	if elapsed > rfEffectiveLimit(assignee) {
		out = append(out, rfOverdueWant{rule: assignee, item: unit})
	}
	return out
}

func rfNewLifecycleUnit(t *testing.T, r *rules.Rules, status ledger.Event) (*judgeFixture, ledger.ItemID, time.Time) {
	t.Helper()
	f := newJudgeFixture(rfNow())
	f.in.Rules = r
	unit := rfNewUnit(f, 114, "Backlog unit")
	rfSyncUnitIssue(f, unit)
	switch status {
	case ledger.EventCreated:
		return f, unit, f.in.Now
	case ledger.EventReopened:
		f.advance(5 * time.Minute)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "reopen later"})
		rfSyncUnitIssue(f, unit)
		f.advance(10 * time.Minute)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReopened})
		rfSyncUnitIssue(f, unit)
		return f, unit, f.in.Now
	default:
		t.Fatalf("rfNewLifecycleUnit: unsupported status %q", status)
		return nil, 0, time.Time{}
	}
}

func rfBlockedDispatchUnit(t *testing.T, r *rules.Rules, status ledger.Event) (*judgeFixture, ledger.ItemID, time.Time) {
	t.Helper()
	f, unit, start := rfNewLifecycleUnit(t, r, status)
	target := rfEndedTargetWorkItem(f)
	rfAddStartDep(f, unit, target, ledger.EventLanded, start)
	return f, unit, start
}

func rfReblockStartDep(f *judgeFixture, waiter ledger.ItemID, at time.Time) {
	deps := f.in.Deps[waiter]
	for i := range deps {
		if deps[i].Blocks == ledger.StepStart {
			deps[i].Met = false
		}
	}
	f.in.Deps[waiter] = deps
	f.in.Blocking[waiter] = &ledger.Blocking{
		Step:         ledger.StepStart,
		Dependencies: append([]ledger.Dependency(nil), deps...),
		Since:        at,
	}
	if f.in.Blocked[waiter] == nil {
		f.in.Blocked[waiter] = map[ledger.Step][]ledger.Span{}
	}
	f.in.Blocked[waiter][ledger.StepStart] = append(f.in.Blocked[waiter][ledger.StepStart], ledger.Span{From: at})
}

func rfSortedLimits(limits ...time.Duration) []time.Duration {
	out := append([]time.Duration(nil), limits...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	unique := out[:0]
	for _, limit := range out {
		if len(unique) > 0 && unique[len(unique)-1] == limit {
			continue
		}
		unique = append(unique, limit)
	}
	return unique
}

// TestRulesFileFlowDependencyBlockedDispatch checks with the shipped rules that
// a unit's own unmet start dependency pauses created/reopened to dispatched
// timing, including effective time, re-blocking, historical spans, dismissal
// clipping, lifecycle scope and the work-item and board boundaries.
func TestRulesFileFlowDependencyBlockedDispatch(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	dependencyRule := rfDependencyWaitingRule(t, r)
	dependencyLimit := rfEffectiveLimit(dependencyRule)

	for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
		status := status
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			ownerRule, assigneeRule := rfUnitDispatchRules(t, r, status)
			ownerLimit := rfEffectiveLimit(ownerRule)
			assigneeLimit := rfEffectiveLimit(assigneeRule)
			maxLimit := ownerLimit
			if assigneeLimit > maxLimit {
				maxLimit = assigneeLimit
			}

			t.Run("unmet dependency never dispatch overdue", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfBlockedDispatchUnit(t, r, status)
				checkpoints := rfSortedLimits(
					ownerLimit,
					ownerLimit+time.Minute,
					assigneeLimit,
					assigneeLimit+time.Minute,
					2*maxLimit,
					dependencyLimit,
					dependencyLimit+time.Minute,
				)
				for _, elapsed := range checkpoints {
					f.advance(start.Add(elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s blocked at %s", status, timingFormatDuration(elapsed))
					var expected []rfOverdueWant
					if elapsed > dependencyLimit {
						expected = append(expected, rfOverdueWant{rule: dependencyRule, item: unit})
					}
					rfRequireOverdue(t, f, label, expected)
					rfRequireStartDependencyOpen(t, f, unit, label)
				}
			})

			t.Run("effective time starts when dependency is met", func(t *testing.T) {
				t.Parallel()
				f, unit, _ := rfBlockedDispatchUnit(t, r, status)
				f.advance(maxLimit + time.Minute)
				rfRequireCleanNow(t, f, "blocked past dispatch limits")
				metAt := f.in.Now
				rfMeetDeps(f, unit, metAt)
				rfRequireCleanNow(t, f, "dependency met")
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(metAt.Add(elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s met, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := f.in.Now.Sub(metAt)
				rfRequireOverdue(t, f, "past dispatch limits after dependency met",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("already-satisfied dependency times from lifecycle start", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfNewLifecycleUnit(t, r, status)
				target := rfEndedTargetWorkItem(f)
				f.in.Deps[unit] = []ledger.Dependency{{
					On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart,
					Met: true, Reason: "already satisfied",
				}}
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(start.Add(elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s already met, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := f.in.Now.Sub(start)
				rfRequireOverdue(t, f, "already met past dispatch limits",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("re-blocked dependency pauses and resumes remaining time", func(t *testing.T) {
				t.Parallel()
				f, unit, _ := rfBlockedDispatchUnit(t, r, status)
				f.advance(maxLimit + time.Minute)
				rfRequireCleanNow(t, f, "blocked before first satisfaction")
				rfMeetDeps(f, unit, f.in.Now)
				rfRequireCleanNow(t, f, "first satisfaction")
				preElapsed := ownerLimit / 2
				f.advance(preElapsed)
				rfRequireCleanNow(t, f, "running after first satisfaction")
				rfReblockStartDep(f, unit, f.in.Now)
				rfRequireCleanNow(t, f, "re-blocked")
				f.advance(2*maxLimit + time.Minute)
				rfRequireCleanNow(t, f, "paused during second block")
				secondMet := f.in.Now
				rfMeetDeps(f, unit, secondMet)
				rfRequireCleanNow(t, f, "second satisfaction")
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(secondMet.Add(elapsed - preElapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s resumed, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := preElapsed + f.in.Now.Sub(secondMet)
				rfRequireOverdue(t, f, "past resumed limits",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("closed historical spans stay deducted", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfNewLifecycleUnit(t, r, status)
				first := ownerLimit / 2
				second := assigneeLimit / 2
				total := first + second
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
					ledger.StepStart: {
						{From: start, To: start.Add(first)},
						{From: start.Add(first + ownerLimit/6), To: start.Add(first + ownerLimit/6 + second)},
					},
				}
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(start.Add(total + elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s closed spans, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := f.in.Now.Sub(start) - total
				rfRequireOverdue(t, f, "closed spans past dispatch limits",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("overlapping pending and gap spans count once", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfNewLifecycleUnit(t, r, status)
				blockedEnd := ownerLimit / 2
				pendingFrom := ownerLimit / 3
				gapFrom := ownerLimit/2 + ownerLimit/6
				unionEnd := ownerLimit
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
					ledger.StepStart: {{From: start, To: start.Add(blockedEnd)}},
				}
				f.in.Pendings[unit] = []ledger.Span{{
					From: start.Add(pendingFrom),
					To:   start.Add(ownerLimit/2 + ownerLimit/3),
				}}
				f.in.Gaps = []ledger.Span{{
					From: start.Add(gapFrom),
					To:   start.Add(unionEnd),
				}}
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(start.Add(unionEnd + elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s overlapping spans, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := f.in.Now.Sub(start) - unionEnd
				rfRequireOverdue(t, f, "overlapping spans past dispatch limits",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("no unit start dependency keeps dispatch timing", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfNewLifecycleUnit(t, r, status)
				for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
					f.advance(start.Add(elapsed).Sub(f.in.Now))
					label := fmt.Sprintf("%s no dependency, %s elapsed", status, timingFormatDuration(elapsed))
					rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, status, unit, elapsed))
				}
				f.advance(time.Minute)
				elapsed := f.in.Now.Sub(start)
				rfRequireOverdue(t, f, "no dependency past dispatch limits",
					rfUnitDispatchWants(t, r, status, unit, elapsed))
			})

			t.Run("board dependency does not pause dispatch", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfNewLifecycleUnit(t, r, status)
				target := rfEndedTargetWorkItem(f)
				rfAddBoardDep(f, unit, target, ledger.EventLanded, start)
				f.advance(ownerLimit)
				rfRequireOverdue(t, f, "board dependency at owner limit",
					rfUnitDispatchWants(t, r, status, unit, ownerLimit))
				f.advance(time.Minute)
				rfRequireOverdue(t, f, "board dependency past owner limit",
					rfUnitDispatchWants(t, r, status, unit, ownerLimit+time.Minute))
				w := rfWindow{rule: ownerRule, item: unit, start: start, limit: ownerLimit}
				spans, paused := rfWindowSpans(f, w, f.in.Now)
				if len(spans) != 0 || paused {
					t.Errorf("board dependency dispatch window spans = %+v, paused = %v; want none", spans, paused)
				}
				f.advance(start.Add(dependencyLimit + time.Minute).Sub(f.in.Now))
				expected := rfUnitDispatchWants(t, r, status, unit, dependencyLimit+time.Minute)
				expected = append(expected, rfOverdueWant{rule: dependencyRule, item: unit})
				rfRequireOverdue(t, f, "board dependency waiting overdue", expected)
			})

			for _, tc := range []struct {
				name    string
				blocked int
			}{
				{name: "all work items blocked", blocked: 2},
				{name: "some work items blocked", blocked: 1},
			} {
				tc := tc
				t.Run("work item dependencies do not pause dispatch/"+tc.name, func(t *testing.T) {
					t.Parallel()
					f, unit, start := rfNewLifecycleUnit(t, r, status)
					target := rfEndedTargetWorkItem(f)
					wis := []ledger.ItemID{
						f.item(ledger.KindWorkItem, unit, 0, "WI1"),
						f.item(ledger.KindWorkItem, unit, 0, "WI2"),
					}
					for _, wi := range wis[:tc.blocked] {
						rfAddStartDep(f, wi, target, ledger.EventLanded, start)
					}
					w := rfWindow{rule: ownerRule, item: unit, start: start, limit: ownerLimit}
					spans, paused := rfWindowSpans(f, w, f.in.Now)
					if len(spans) != 0 || paused {
						t.Errorf("work item dependency dispatch window spans = %+v, paused = %v; want none", spans, paused)
					}
					f.advance(ownerLimit)
					rfRequireOverdue(t, f, "work item dependency at owner limit",
						rfUnitDispatchWants(t, r, status, unit, ownerLimit))
					f.advance(time.Minute)
					rfRequireOverdue(t, f, "work item dependency past owner limit",
						rfUnitDispatchWants(t, r, status, unit, ownerLimit+time.Minute))
				})
			}

			t.Run("work item spans do not extend unit start pause", func(t *testing.T) {
				t.Parallel()
				f, unit, _ := rfBlockedDispatchUnit(t, r, status)
				target := rfEndedTargetWorkItem(f)
				wi := f.item(ledger.KindWorkItem, unit, 0, "Blocked WI")
				rfAddStartDep(f, wi, target, ledger.EventLanded, f.in.Now)
				f.advance(maxLimit + time.Minute)
				rfRequireCleanNow(t, f, "unit and work item blocked")
				metAt := f.in.Now
				rfMeetDeps(f, unit, metAt)
				rfRequireCleanNow(t, f, "unit dependency met and work item still blocked")
				f.advance(ownerLimit)
				rfRequireOverdue(t, f, "unit at owner limit while work item blocked",
					rfUnitDispatchWants(t, r, status, unit, ownerLimit))
				f.advance(time.Minute)
				rfRequireOverdue(t, f, "unit past owner limit while work item blocked",
					rfUnitDispatchWants(t, r, status, unit, ownerLimit+time.Minute))
			})

			t.Run("flow model pauses blocked dispatch window", func(t *testing.T) {
				t.Parallel()
				f, unit, start := rfBlockedDispatchUnit(t, r, status)
				f.advance(ownerLimit + time.Minute)
				w := rfWindow{rule: ownerRule, item: unit, start: start, limit: ownerLimit}
				spans, paused := rfWindowSpans(f, w, f.in.Now)
				if !paused {
					t.Errorf("blocked dispatch window paused = false, want true")
				}
				want := rfSpan{from: start, to: f.in.Now}
				if len(spans) != 1 || !spans[0].from.Equal(want.from) || !spans[0].to.Equal(want.to) {
					t.Errorf("blocked dispatch window spans = %+v, want [%+v]", spans, want)
				}
				elapsed, paused := rfWindowElapsed(f, w, f.in.Now)
				if !paused || elapsed != 0 {
					t.Errorf("blocked dispatch window elapsed, paused = %v, %v; want 0, true", elapsed, paused)
				}
			})
		})
	}

	t.Run("dismissal restarts timing and clips earlier spans", func(t *testing.T) {
		t.Parallel()
		f, unit, start := rfNewLifecycleUnit(t, r, ledger.EventCreated)
		ownerRule, assigneeRule := rfUnitDispatchRules(t, r, ledger.EventCreated)
		ownerLimit := rfEffectiveLimit(ownerRule)
		assigneeLimit := rfEffectiveLimit(assigneeRule)
		dismissAt := start.Add(ownerLimit + assigneeLimit/2)
		deducted := ownerLimit / 2
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {
				{From: start, To: start.Add(ownerLimit)},
				{From: dismissAt.Add(ownerLimit / 2), To: dismissAt.Add(ownerLimit)},
			},
		}
		for _, rule := range []rules.Within{ownerRule, assigneeRule} {
			f.in.Dismissed[candidateKey{Kind: KindOverdue, Key: timingKey(rule, unit)}] = dismissAt
		}
		f.advance(dismissAt.Sub(f.in.Now))
		rfRequireCleanNow(t, f, "at dismissal")
		for _, elapsed := range rfSortedLimits(ownerLimit, assigneeLimit) {
			f.advance(dismissAt.Add(deducted + elapsed).Sub(f.in.Now))
			label := fmt.Sprintf("after dismissal, %s elapsed", timingFormatDuration(elapsed))
			rfRequireOverdue(t, f, label, rfUnitDispatchWants(t, r, ledger.EventCreated, unit, elapsed))
		}
		f.advance(time.Minute)
		elapsed := f.in.Now.Sub(dismissAt) - deducted
		rfRequireOverdue(t, f, "after dismissal past dispatch limits",
			rfUnitDispatchWants(t, r, ledger.EventCreated, unit, elapsed))
		j := rfJudgeAtCurrent(f, nil)
		wantKey := timingKey(ownerRule, unit)
		found := false
		for _, c := range j.Flow.Found {
			if c.Key != wantKey {
				continue
			}
			found = true
			if want := "from:" + dismissAt.UTC().Format(time.RFC3339Nano); c.Basis != want {
				t.Errorf("owner Basis = %q, want %q", c.Basis, want)
			}
		}
		if !found {
			t.Errorf("judgeFlow Found = %+v, missing %q", j.Flow.Found, wantKey)
		}
	})

	t.Run("span before rule start is clipped", func(t *testing.T) {
		t.Parallel()
		f, unit, start := rfNewLifecycleUnit(t, r, ledger.EventCreated)
		ownerRule, _ := rfUnitDispatchRules(t, r, ledger.EventCreated)
		ownerLimit := rfEffectiveLimit(ownerRule)
		deducted := ownerLimit / 2
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{
				From: start.Add(-deducted),
				To:   start.Add(deducted),
			}},
		}
		f.advance(start.Add(deducted + ownerLimit).Sub(f.in.Now))
		rfRequireOverdue(t, f, "span before rule start at owner limit",
			rfUnitDispatchWants(t, r, ledger.EventCreated, unit, ownerLimit))
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "span before rule start past owner limit",
			rfUnitDispatchWants(t, r, ledger.EventCreated, unit, ownerLimit+time.Minute))
	})

	t.Run("reopened unit ignores spans from prior lifecycle", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		ownerRule, _ := rfUnitDispatchRules(t, r, ledger.EventReopened)
		ownerLimit := rfEffectiveLimit(ownerRule)
		unit := rfNewUnit(f, 114, "Reopened unit with prior block")
		rfSyncUnitIssue(f, unit)
		priorStart := f.in.Now
		f.advance(ownerLimit / 2)
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: priorStart, To: f.in.Now}},
		}
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "reopen later"})
		rfSyncUnitIssue(f, unit)
		f.advance(ownerLimit)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReopened})
		rfSyncUnitIssue(f, unit)
		reopenedAt := f.in.Now
		rfRequireCleanNow(t, f, "reopened with prior span")
		f.advance(ownerLimit)
		rfRequireOverdue(t, f, "at reopened owner limit",
			rfUnitDispatchWants(t, r, ledger.EventReopened, unit, ownerLimit))
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "past reopened owner limit",
			rfUnitDispatchWants(t, r, ledger.EventReopened, unit, ownerLimit+time.Minute))
		if !f.in.Now.After(reopenedAt.Add(ownerLimit)) {
			t.Errorf("now = %v, want after %v", f.in.Now, reopenedAt.Add(ownerLimit))
		}
	})
}

func rfRequireStartDependencyOpen(t *testing.T, f *judgeFixture, item ledger.ItemID, label string) {
	t.Helper()
	b := f.in.Blocking[item]
	if b == nil || b.Step != ledger.StepStart || len(b.Dependencies) != 1 || b.Dependencies[0].Met {
		t.Fatalf("%s: Blocking = %+v, want open start dependency", label, b)
	}
	spans := f.in.Blocked[item][ledger.StepStart]
	if len(spans) != 1 || !spans[0].To.IsZero() {
		t.Fatalf("%s: start blocked spans = %+v, want one open span", label, spans)
	}
}

type rfOrderCase struct {
	name     string
	event    ledger.Event
	expected Kind
	recheck  bool
	tell     []rules.Role
	build    func(*judgeFixture) (ledger.ItemID, ledger.EventID)
}

func rfUnitWithEvents(f *judgeFixture, issue int, title string, events ...ledger.EventRecord) (ledger.ItemID, ledger.EventID) {
	id := rfNewUnit(f, issue, title)
	var last ledger.EventID
	for _, e := range events {
		last = rfRecord(f, id, e)
	}
	rfSyncUnitIssue(f, id)
	return id, last
}

// TestRulesFileFlowOrder checks REQ-workflow-035 for every row and the two extra invalid orders.
func TestRulesFileFlowOrder(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	pair := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	cases := []rfOrderCase{
		{
			name:     "started after boarded",
			event:    ledger.EventStarted,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 101, "event before start",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
				)
			},
		},
		{
			name:     "submitted after returned",
			event:    ledger.EventSubmitted,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 102, "event before submission",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventReturned, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "bbbbbbb"},
				)
			},
		},
		{
			name:     "approved after started",
			event:    ledger.EventApproved,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 103, "event before approval",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"},
				)
			},
		},
		{
			name:     "approved different commit",
			event:    ledger.EventApproved,
			expected: KindCommitMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 111, "approval commit differs",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventApproved, Commit: "bbbbbbb"},
				)
			},
		},
		{
			name:     "returned after started",
			event:    ledger.EventReturned,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 104, "event before return",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventReturned},
				)
			},
		},
		{
			name:     "boarded after submitted",
			event:    ledger.EventBoarded,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 105, "event before boarding",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(true)},
				)
			},
		},
		{
			name:     "landed after approved",
			event:    ledger.EventLanded,
			expected: KindPreviousMismatch,
			recheck:  true,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 106, "event before landing",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventLanded},
				)
			},
		},
		{
			name:     "completed after submitted",
			event:    ledger.EventCompleted,
			expected: KindPreviousMismatch,
			recheck:  true,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 107, "event before completion",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventCompleted},
				)
			},
		},
		{
			name:     "returned after boarded without unboarding",
			event:    ledger.EventReturned,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 108, "return after boarding",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"},
					ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventReturned},
				)
			},
		},
		{
			name:     "started after reopened without dispatch",
			event:    ledger.EventStarted,
			expected: KindPreviousMismatch,
			tell:     pair,
			build: func(f *judgeFixture) (ledger.ItemID, ledger.EventID) {
				return rfUnitWithEvents(f, 109, "start after reopen",
					ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
					ledger.EventRecord{Event: ledger.EventWithdrawn},
					ledger.EventRecord{Event: ledger.EventReopened},
					ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)},
				)
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(rfNow())
			f.in.Rules = r
			item, eventID := tc.build(f)
			if tc.recheck {
				f.in.Recheck[item] = true
			}
			j := rfEvaluate(t, f, nil)
			rfRequireSingleFlow(t, f, j, tc.name, tc.expected, rfEventKey(eventID), item, tc.tell)
		})
	}
}

// TestRulesFileFlowConditions checks REQ-workflow-036 for the three required conditions.
func TestRulesFileFlowConditions(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	pair := []rules.Role{rules.RoleOwner, rules.RoleAssignee}

	t.Run("start dependencies unmet", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		dep := rfNewUnit(f, 201, "Prerequisite unit")
		u := rfNewUnit(f, 202, "Unit with unmet start condition")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		started := rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(false)})
		f.in.Deps[u] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false, Reason: "wait for prerequisite landing"}}
		rfSyncUnitIssue(f, u)
		j := rfEvaluate(t, f, nil)
		rfRequireSingleFlow(t, f, j, "start dependencies unmet", KindConditionUnmet, rfEventKey(started), u, pair)
	})

	t.Run("board dependencies unmet", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		dep := rfNewUnit(f, 203, "Prerequisite unit")
		u := rfNewUnit(f, 204, "Unit with unmet boarding condition")
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
		rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
		boarded := rfRecord(f, u, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(false)})
		f.in.Deps[u] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false, Reason: "wait for prerequisite landing"}}
		rfSyncUnitIssue(f, u)
		j := rfEvaluate(t, f, nil)
		rfRequireSingleFlow(t, f, j, "board dependencies unmet", KindConditionUnmet, rfEventKey(boarded), u, pair)
	})

	t.Run("task children not ended", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		task := rfNewTask(f, 205, "Unfinished task")
		u := rfNewUnitUnder(f, task, 206, "Unfinished unit")
		rfSyncUnitIssue(f, u)
		completed := rfRecord(f, task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: rfBool(false)})
		f.in.Recheck[task] = true
		rfSetIssue(f, 205, false)
		j := rfEvaluate(t, f, nil)
		rfRequireSingleFlow(t, f, j, "task children not ended", KindConditionUnmet, rfEventKey(completed), task, pair)
	})
}

type rfIssueStateCase struct {
	name  string
	event string
	tell  []rules.Role
	build func(*judgeFixture) ledger.ItemID
}

// TestRulesFileFlowIssueState checks REQ-workflow-037 for every issue-state rule and its recorded recipient.
func TestRulesFileFlowIssueState(t *testing.T) {
	t.Parallel()
	owner := []rules.Role{rules.RoleOwner}
	assignee := []rules.Role{rules.RoleAssignee}
	cases := []rfIssueStateCase{
		{
			name:  "created unit",
			event: string(ledger.EventCreated),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 401, "New unit")
				rfSetIssue(f, 401, true, "in-progress")
				return u
			},
		},
		{
			name:  "dispatched unit",
			event: string(ledger.EventDispatched),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 402, "Dispatched unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfSetIssue(f, 402, true, "in-progress")
				return u
			},
		},
		{
			name:  "started unit",
			event: string(ledger.EventStarted),
			tell:  assignee,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 403, "In-progress unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfSetIssue(f, 403, true, "needs-acceptance")
				return u
			},
		},
		{
			name:  "submitted unit",
			event: string(ledger.EventSubmitted),
			tell:  assignee,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 404, "Submitted unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
				rfSetIssue(f, 404, true, "in-progress")
				return u
			},
		},
		{
			name:  "returned unit",
			event: string(ledger.EventReturned),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 405, "Returned unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Commit: "aaaaaaa"})
				rfSetIssue(f, 405, true, "needs-acceptance")
				return u
			},
		},
		{
			name:  "approved unit",
			event: string(ledger.EventApproved),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 406, "Approved unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
				rfSetIssue(f, 406, true, "in-progress")
				return u
			},
		},
		{
			name:  "boarded unit",
			event: string(ledger.EventBoarded),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 407, "Boarded unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(true)})
				rfSetIssue(f, 407, true, "in-progress")
				return u
			},
		},
		{
			name:  "unboarded unit",
			event: string(ledger.EventUnboarded),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 408, "Unboarded unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbb", BoardMet: rfBool(true)})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventUnboarded})
				rfSetIssue(f, 408, true, "in-progress")
				return u
			},
		},
		{
			name:  "reopened unit",
			event: string(ledger.EventReopened),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				u := rfNewUnit(f, 409, "Reopened unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn})
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened})
				rfSetIssue(f, 409, true, "in-progress")
				return u
			},
		},
		{
			name:  "created task",
			event: string(ledger.EventCreated),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				task := rfNewTask(f, 410, "New task")
				rfSetIssue(f, 410, true, "in-progress")
				return task
			},
		},
		{
			name:  "reopened task",
			event: string(ledger.EventReopened),
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				task := rfNewTask(f, 411, "Reopened task")
				rfRecord(f, task, ledger.EventRecord{Event: ledger.EventWithdrawn})
				rfRecord(f, task, ledger.EventRecord{Event: ledger.EventReopened})
				rfSetIssue(f, 411, true, "in-progress")
				return task
			},
		},
		{
			name:  "unit dispatched task",
			event: rules.UnitDispatched,
			tell:  owner,
			build: func(f *judgeFixture) ledger.ItemID {
				task := rfNewTask(f, 412, "Task with dispatched unit")
				u := f.item(ledger.KindUnit, task, 0, "Child unit")
				rfMarkCreated(f, u, "record the child unit")
				rfRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				rfSetIssue(f, 412, true, "needs-info")
				return task
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(rfNow())
			f.in.Rules = loadRulesFile(t)
			item := tc.build(f)
			j := rfJudgeAtCurrent(f, nil)
			found := rfRequireExternalOnly(t, tc.name, j)
			if len(found) != 1 {
				t.Fatalf("%s: Found = %+v, want one issue-state-mismatch", tc.name, found)
			}
			c := found[0]
			if c.Kind != KindIssueStateMismatch {
				t.Errorf("%s: candidate Kind = %s, want issue-state-mismatch", tc.name, c.Kind)
			}
			wantKey := fmt.Sprintf("item/%d/%s", item, tc.event)
			if c.Key != wantKey {
				t.Errorf("%s: candidate Key = %q, want %q", tc.name, c.Key, wantKey)
			}
			if c.Project != f.in.Project.ID || c.Item != item {
				t.Errorf("%s: candidate project/item = %d/%d, want %d/%d", tc.name, c.Project, c.Item, f.in.Project.ID, item)
			}
			if !slices.Equal(c.Tell, tc.tell) {
				t.Errorf("%s: candidate Tell = %v, want %v", tc.name, c.Tell, tc.tell)
			}
		})
	}
}

// TestRulesFileFlowContentMissing checks that omitting one required content
// item raises a content-incorrect anomaly while the normal flow stays clean.
func TestRulesFileFlowContentMissing(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)

	unit := rfNewUnit(f, 91, "Unit with missing content")
	rfSyncUnitIssue(f, unit)
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit)
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
	rfSyncUnitIssue(f, unit)
	submitID := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c1, Reason: "ready for review", By: 1})
	rfSyncUnitIssue(f, unit)

	j := rfEvaluate(t, f, h)
	rfRequireSingleFlow(t, f, j, "submission missing base", KindContentIncorrect, rfEventKey(submitID), unit, []rules.Role{rules.RoleAssignee})
	c := j.Flow.Found[0]
	for _, part := range []string{"submitted event", "missing base"} {
		if !strings.Contains(c.Text, part) {
			t.Errorf("content text = %q, missing %q", c.Text, part)
		}
	}
}

// TestRulesFileFlowContentFilled checks that the normal flow fills all
// required content and yields no content-incorrect candidate.
func TestRulesFileFlowContentFilled(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)

	unit := rfNewUnit(f, 92, "Unit with complete content")
	rfSyncUnitIssue(f, unit)
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSyncUnitIssue(f, unit)
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
	rfSyncUnitIssue(f, unit)
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c1})
	rfSyncUnitIssue(f, unit)
	rfCheckClean(t, f, h, "complete content")
}

// TestRulesFileFlowContentPlanReviewLines checks that dispatched and replanned
// events missing plan-review-lines raise content-incorrect with the shipped
// rules and adding the metric clears the anomaly.
func TestRulesFileFlowContentPlanReviewLines(t *testing.T) {
	t.Parallel()

	t.Run("dispatched", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = loadRulesFile(t)
		h := newRFHistory()
		base := h.commit()
		f.in.Facts.TargetHead = base
		f.in.UnitOf = make(map[string]ledger.ItemID)

		unit := rfNewUnit(f, 93, "Unit missing review lines on dispatch")
		rfSyncUnitIssue(f, unit)
		dispatchID := f.record(unit, ledger.EventRecord{
			Event: ledger.EventDispatched, Assignee: 7, By: 1,
			Metrics: map[string]float64{"plan-declared-items": 0, "plan-code-lines": 0, "plan-files": 0},
		})
		rfSyncUnitIssue(f, unit)

		j := rfEvaluate(t, f, h)
		rfRequireSingleFlow(t, f, j, "dispatch missing plan-review-lines", KindContentIncorrect, rfEventKey(dispatchID), unit, []rules.Role{rules.RoleOwner})
		if c := j.Flow.Found[0]; !strings.Contains(c.Text, "is missing plan-review-lines") {
			t.Errorf("content text = %q, want missing plan-review-lines", c.Text)
		}
		for i := range f.in.Events[unit] {
			if f.in.Events[unit][i].ID == dispatchID {
				f.in.Events[unit][i].Metrics["plan-review-lines"] = 0
			}
		}
		rfCheckClean(t, f, h, "dispatch with plan-review-lines")
	})

	t.Run("replanned", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = loadRulesFile(t)
		h := newRFHistory()
		base := h.commit()
		f.in.Facts.TargetHead = base
		f.in.UnitOf = make(map[string]ledger.ItemID)

		unit := rfNewUnit(f, 94, "Unit missing review lines on replan")
		rfSyncUnitIssue(f, unit)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		replanID := f.record(unit, ledger.EventRecord{
			Event: ledger.EventReplanned, Reason: "adjust plan", By: 1,
			Metrics: map[string]float64{"plan-declared-items": 0, "plan-code-lines": 0, "plan-files": 0},
		})
		rfSyncUnitIssue(f, unit)

		j := rfEvaluate(t, f, h)
		rfRequireSingleFlow(t, f, j, "replan missing plan-review-lines", KindContentIncorrect, rfEventKey(replanID), unit, []rules.Role{rules.RoleOwner})
		if c := j.Flow.Found[0]; !strings.Contains(c.Text, "is missing plan-review-lines") {
			t.Errorf("content text = %q, want missing plan-review-lines", c.Text)
		}
		for i := range f.in.Events[unit] {
			if f.in.Events[unit][i].ID == replanID {
				f.in.Events[unit][i].Metrics["plan-review-lines"] = 0
			}
		}
		rfCheckClean(t, f, h, "replan with plan-review-lines")
	})
}

func rfWithinRule(t *testing.T, r *rules.Rules, after string, kind ledger.Kind, expect []string, tell ...rules.Role) rules.Within {
	t.Helper()
	want := withinWant{after: after, expect: expect, tell: tell}
	if kind != "" {
		want.kinds = []ledger.Kind{kind}
	}
	return r.Within[mustFindWithin(t, r, want)]
}

// rfEndedTargetWorkItem returns a withdrawn work item under a withdrawn unit.
// It can be the target of unmet dependencies without adding another timed item.
func rfEndedTargetWorkItem(f *judgeFixture) ledger.ItemID {
	unit := f.item(ledger.KindUnit, 0, 0, "Ended prerequisite unit")
	rfMarkCreated(f, unit, "record the prerequisite")
	f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "prerequisite no longer active"})
	wi := f.item(ledger.KindWorkItem, unit, 0, "Prerequisite work item")
	f.record(wi, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "prerequisite no longer active"})
	return wi
}

func rfAddStartDep(f *judgeFixture, waiter, on ledger.ItemID, until ledger.Event, at time.Time) {
	dep := ledger.Dependency{On: on, Until: until, Blocks: ledger.StepStart, Met: false, Reason: "wait for prerequisite"}
	f.in.Deps[waiter] = append(f.in.Deps[waiter], dep)
	f.in.Blocking[waiter] = &ledger.Blocking{
		Step:         ledger.StepStart,
		Dependencies: append([]ledger.Dependency(nil), f.in.Deps[waiter]...),
		Since:        at,
	}
	if f.in.Blocked[waiter] == nil {
		f.in.Blocked[waiter] = map[ledger.Step][]ledger.Span{}
	}
	if len(f.in.Blocked[waiter][ledger.StepStart]) == 0 {
		f.in.Blocked[waiter][ledger.StepStart] = []ledger.Span{{From: at}}
	}
}

func rfAddBoardDep(f *judgeFixture, waiter, on ledger.ItemID, until ledger.Event, at time.Time) {
	dep := ledger.Dependency{On: on, Until: until, Blocks: ledger.StepBoard, Met: false, Reason: "wait for prerequisite to board"}
	f.in.Deps[waiter] = append(f.in.Deps[waiter], dep)
	f.in.Blocking[waiter] = &ledger.Blocking{
		Step:         ledger.StepBoard,
		Dependencies: append([]ledger.Dependency(nil), f.in.Deps[waiter]...),
		Since:        at,
	}
	if f.in.Blocked[waiter] == nil {
		f.in.Blocked[waiter] = map[ledger.Step][]ledger.Span{}
	}
	f.in.Blocked[waiter][ledger.StepBoard] = append(f.in.Blocked[waiter][ledger.StepBoard], ledger.Span{From: at})
}

func rfMeetDeps(f *judgeFixture, id ledger.ItemID, at time.Time) {
	deps := f.in.Deps[id]
	for i := range deps {
		deps[i].Met = true
	}
	f.in.Deps[id] = deps
	f.in.Blocking[id] = nil
	for step, spans := range f.in.Blocked[id] {
		for i := range spans {
			if spans[i].To.IsZero() || spans[i].To.After(at) {
				spans[i].To = at
			}
		}
		f.in.Blocked[id][step] = spans
	}
}

func rfRequireCleanNow(t *testing.T, f *judgeFixture, label string) {
	t.Helper()
	rfRequireClean(t, label, rfJudgeAtCurrent(f, nil))
}

func rfRequireGapOnly(t *testing.T, f *judgeFixture, label string, unit ledger.ItemID) candidate {
	t.Helper()
	j := rfJudgeAtCurrent(f, nil)
	rfRequireSingleFlow(t, f, j, label, KindUnitStartDependencyGap, fmt.Sprintf("item/%d", unit), unit, []rules.Role{rules.RoleOwner})
	return j.Flow.Found[0]
}

func rfFlowTest351Fixture(t *testing.T, r *rules.Rules) (*judgeFixture, ledger.ItemID, []ledger.ItemID, ledger.ItemID) {
	t.Helper()
	f := newJudgeFixture(rfNow())
	f.in.Rules = r
	target := rfEndedTargetWorkItem(f)
	unit := rfNewUnit(f, 351, "Complete unit")
	wis := make([]ledger.ItemID, 6)
	for i := range wis {
		wis[i] = f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1))
	}
	for _, wi := range wis[:5] {
		rfAddStartDep(f, wi, target, ledger.EventLanded, f.in.Now)
	}
	return f, unit, wis, target
}

// TestRulesFileFlowUnitStartActual351AndFullBlocked checks the real #351
// unblocked WI6 shape against the synthetic full-blocked variant with the
// shipped rules file.
func TestRulesFileFlowUnitStartActual351AndFullBlocked(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	dispatchRule := rfWithinRule(t, r, string(ledger.EventDispatched), ledger.KindUnit, []string{string(ledger.EventStarted)}, rules.RoleOwner, rules.RoleAssignee)
	limit := rfEffectiveLimit(dispatchRule)

	t.Run("actual 351 shape has unblocked work item", func(t *testing.T) {
		t.Parallel()
		f, unit, _, _ := rfFlowTest351Fixture(t, r)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "actual 351 dispatched")
		f.advance(limit)
		rfRequireCleanNow(t, f, "actual 351 at dispatch limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "actual 351 past dispatch limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	t.Run("full blocked variant", func(t *testing.T) {
		t.Parallel()
		f, unit, wis, _ := rfFlowTest351Fixture(t, r)
		rfAddStartDep(f, wis[5], wis[4], ledger.EventCompleted, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		first := rfRequireGapOnly(t, f, "full blocked dispatched", unit)
		if !strings.Contains(first.Text, "all 6 active work items") {
			t.Errorf("Text = %q, want all 6 active work items", first.Text)
		}
		f.advance(limit)
		rfRequireGapOnly(t, f, "full blocked at dispatch limit", unit)
		f.advance(time.Minute)
		rfRequireGapOnly(t, f, "full blocked past dispatch limit", unit)
		f.advance(limit)
		rfRequireGapOnly(t, f, "full blocked well past dispatch limit", unit)

		at := f.in.Now
		for _, wi := range wis {
			rfMeetDeps(f, wi, at)
		}
		rfRequireCleanNow(t, f, "full blocked dependencies met")
		before := f.in.Now
		if delta := rfAdvanceToCurrentLimit(t, f); delta <= 0 {
			t.Fatalf("rfAdvanceToCurrentLimit advanced %v after dependencies met, want positive", delta)
		}
		if !f.in.Now.After(before) {
			t.Fatalf("now = %v, want after %v", f.in.Now, before)
		}
		rfRequireCleanNow(t, f, "full blocked after flow model advance")
		f.advance(at.Add(limit + time.Minute).Sub(f.in.Now))
		rfRequireOverdue(t, f, "full blocked past resumed limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})
}

// TestRulesFileFlowUnitStartWithdrawAndReplan checks historical blocked spans,
// withdrawals, Replanned and unit start dependencies with the shipped rules file.
func TestRulesFileFlowUnitStartWithdrawAndReplan(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	dispatchRule := rfWithinRule(t, r, string(ledger.EventDispatched), ledger.KindUnit, []string{string(ledger.EventStarted)}, rules.RoleOwner, rules.RoleAssignee)
	limit := rfEffectiveLimit(dispatchRule)

	t.Run("withdraw blocked work item keeps anomaly and history", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit with blocked work items")
		wi1 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 1")
		wi2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 2")
		rfAddStartDep(f, wi1, target, ledger.EventLanded, f.in.Now)
		rfAddStartDep(f, wi2, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireGapOnly(t, f, "two blocked work items dispatched", unit)
		f.advance(2*limit + time.Minute)
		before := rfRequireGapOnly(t, f, "two blocked work items past limit", unit)
		rfRecord(f, wi2, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "no longer needed"})
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReplanned, Reason: "drop withdrawn work item from plan"})
		rfSyncUnitIssue(f, unit)
		after := rfRequireGapOnly(t, f, "blocked work item withdrawn", unit)
		if after.Basis == before.Basis {
			t.Errorf("Basis = %q, want changed after withdrawal", after.Basis)
		}
		f.advance(limit)
		rfRequireGapOnly(t, f, "remaining blocked work item past limit", unit)
		at := f.in.Now
		rfMeetDeps(f, wi1, at)
		rfRequireCleanNow(t, f, "remaining work item unblocked")
		f.advance(limit)
		rfRequireCleanNow(t, f, "remaining work item at limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "remaining work item past limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	t.Run("withdraw unblocked work item pauses only after withdrawal", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit with one startable work item")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
		free := f.item(ledger.KindWorkItem, unit, 0, "Startable work item")
		rfAddStartDep(f, blocked, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "startable work item dispatched")
		elapsedBefore := limit / 2
		f.advance(elapsedBefore)
		rfRequireCleanNow(t, f, "before withdrawing startable item")
		rfRecord(f, free, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "no longer needed"})
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReplanned, Reason: "drop withdrawn work item from plan"})
		rfSyncUnitIssue(f, unit)
		rfRequireGapOnly(t, f, "after withdrawing startable item", unit)
		f.advance(2 * limit)
		rfRequireGapOnly(t, f, "paused after withdrawal", unit)
		at := f.in.Now
		rfMeetDeps(f, blocked, at)
		rfRequireCleanNow(t, f, "blocked item unblocked")
		f.advance(limit - elapsedBefore)
		rfRequireCleanNow(t, f, "at resumed limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "past resumed limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	t.Run("replanned updates basis and unit dependency clears anomaly", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit replanned while blocked")
		wi1 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 1")
		wi2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 2")
		rfAddStartDep(f, wi1, target, ledger.EventLanded, f.in.Now)
		rfAddStartDep(f, wi2, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		f.advance(limit + time.Minute)
		before := rfRequireGapOnly(t, f, "blocked before replanned", unit)

		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
		rfSyncUnitIssue(f, unit)
		after := rfRequireGapOnly(t, f, "blocked after replanned", unit)
		if after.Basis == before.Basis {
			t.Errorf("Basis = %q, want changed after Replanned", after.Basis)
		}
		stored, err := encodeBasis(before.Basis, before.Tips)
		if err != nil {
			t.Fatalf("encodeBasis: %v", err)
		}
		changed, err := basisChanged(after, &stored)
		if err != nil || !changed {
			t.Errorf("basisChanged(after, stored) = %v, %v; want true, nil", changed, err)
		}
		same, err := basisChanged(before, &stored)
		if err != nil || same {
			t.Errorf("basisChanged(before, stored) = %v, %v; want false, nil", same, err)
		}
		dismissedAt := f.in.Now.Add(-time.Minute)
		row := anomalyRow{
			ID:             1,
			ProjectID:      f.in.Project.ID,
			Kind:           KindUnitStartDependencyGap,
			Key:            after.Key,
			Since:          dismissedAt,
			Text:           before.Text,
			Basis:          stored,
			DismissedAt:    &dismissedAt,
			DismissedBasis: &stored,
		}
		actions, err := compareList(listInput{Now: f.in.Now, Project: f.in.Project.ID, Rows: []anomalyRow{row}, Result: judgement{Found: []candidate{before}}})
		if err != nil {
			t.Fatalf("compareList dismissed same basis: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Errorf("dismissed same basis actions = %+v, want keep", actions)
		}
		actions, err = compareList(listInput{Now: f.in.Now, Project: f.in.Project.ID, Rows: []anomalyRow{row}, Result: judgement{Found: []candidate{after}}})
		if err != nil {
			t.Fatalf("compareList dismissed changed basis: %v", err)
		}
		if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise {
			t.Errorf("dismissed changed basis actions = %+v, want clear and re-raise", actions)
		}

		at := f.in.Now
		rfAddStartDep(f, unit, target, ledger.EventLanded, at)
		rfRequireCleanNow(t, f, "unit start dependency added")
		f.advance(2 * limit)
		rfRequireCleanNow(t, f, "unit and work items still blocked")
		at = f.in.Now
		rfMeetDeps(f, wi1, at)
		rfMeetDeps(f, wi2, at)
		rfMeetDeps(f, unit, at)
		rfRequireCleanNow(t, f, "all dependencies met")
		f.advance(limit)
		rfRequireCleanNow(t, f, "at resumed limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "past resumed limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})
}

// TestRulesFileFlowUnitStartStarted checks started -> submitted timing and
// anomaly clearing with the shipped rules file.
func TestRulesFileFlowUnitStartStarted(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	unitRule := rfWithinRule(t, r, string(ledger.EventStarted), ledger.KindUnit, []string{string(ledger.EventSubmitted)}, rules.RoleAssignee)
	wiRule := rfWithinRule(t, r, string(ledger.EventStarted), ledger.KindWorkItem, []string{string(ledger.EventCompleted)}, rules.RoleAssignee)
	unitLimit := rfEffectiveLimit(unitRule)
	wiLimit := rfEffectiveLimit(wiRule)

	t.Run("started with zero started work items pauses until item starts", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Started unit with blocked work items")
		wi1 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 1")
		wi2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 2")
		rfAddStartDep(f, wi1, target, ledger.EventLanded, f.in.Now)
		rfAddStartDep(f, wi2, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireGapOnly(t, f, "dispatched with blocked work items", unit)
		f.advance(unitLimit + time.Minute)
		rfRequireGapOnly(t, f, "still dispatched with blocked work items", unit)

		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, unit)
		rfRequireGapOnly(t, f, "unit started with zero work items started", unit)
		f.advance(unitLimit)
		rfRequireGapOnly(t, f, "unit started paused at limit", unit)
		f.advance(time.Minute)
		rfRequireGapOnly(t, f, "unit started paused past limit", unit)
		f.advance(30 * time.Minute)
		rfRequireGapOnly(t, f, "unit started paused longer", unit)

		at := f.in.Now
		rfMeetDeps(f, wi1, at)
		rfRecord(f, wi1, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRequireCleanNow(t, f, "work item started clears gap")
		minLimit := unitLimit
		if wiLimit < minLimit {
			minLimit = wiLimit
		}
		maxLimit := unitLimit
		if wiLimit > maxLimit {
			maxLimit = wiLimit
		}
		f.advance(minLimit)
		rfRequireCleanNow(t, f, "historical pause retained at limit")
		f.advance(maxLimit - minLimit + time.Minute)
		rfRequireOverdue(t, f, "past limit after work item started", []rfOverdueWant{
			{rule: unitRule, item: unit},
			{rule: wiRule, item: wi1},
		})
	})

	t.Run("started after work item completed pauses remaining blocked items", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Complete unit")
		wis := make([]ledger.ItemID, 6)
		for i := range wis {
			wis[i] = f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1))
		}
		for _, wi := range wis[2:5] {
			rfAddStartDep(f, wi, target, ledger.EventLanded, f.in.Now)
		}
		rfAddStartDep(f, wis[5], wis[4], ledger.EventCompleted, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "synthetic 351 dispatched with startable work items")

		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, wis[0], ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, wis[1], ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "unit and two work items started")
		f.advance(10 * time.Minute)
		rfRecord(f, wis[0], ledger.EventRecord{Event: ledger.EventCompleted})
		rfRequireCleanNow(t, f, "first work item completed with second in progress")
		f.advance(10 * time.Minute)
		rfRecord(f, wis[1], ledger.EventRecord{Event: ledger.EventCompleted})
		rfRequireCleanNow(t, f, "remaining blocked items after prior progress")
		f.advance(unitLimit)
		rfRequireCleanNow(t, f, "started to submitted paused while remaining items blocked")

		at := f.in.Now
		for _, wi := range wis[2:] {
			rfMeetDeps(f, wi, at)
		}
		rfRequireCleanNow(t, f, "remaining blocked items unblocked")
		elapsed := 20 * time.Minute
		f.advance(unitLimit - elapsed)
		rfRequireCleanNow(t, f, "unit at resumed limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "unit past resumed limit", []rfOverdueWant{{rule: unitRule, item: unit}})
	})

	t.Run("started with in-progress work item times normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Started unit with in-progress work item")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "In-progress work item")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
		rfAddStartDep(f, w2, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfRecord(f, w1, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "unit and in-progress work item started")
		minLimit := unitLimit
		if wiLimit < minLimit {
			minLimit = wiLimit
		}
		maxLimit := unitLimit
		if wiLimit > maxLimit {
			maxLimit = wiLimit
		}
		f.advance(minLimit)
		rfRequireCleanNow(t, f, "in-progress work item at limit")
		f.advance(maxLimit - minLimit + time.Minute)
		rfRequireOverdue(t, f, "in-progress work item past limit", []rfOverdueWant{
			{rule: unitRule, item: unit},
			{rule: wiRule, item: w1},
		})
	})

	t.Run("started with startable work item times normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Started unit with startable work item")
		f.item(ledger.KindWorkItem, unit, 0, "Startable work item")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
		rfAddStartDep(f, w2, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "unit started with startable work item")
		f.advance(unitLimit)
		rfRequireCleanNow(t, f, "startable work item at limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "startable work item past limit", []rfOverdueWant{{rule: unitRule, item: unit}})
	})

	t.Run("started with no active work items times normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		unit := rfNewUnit(f, 351, "Started unit without active work items")
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "unit started without work items")
		f.advance(unitLimit)
		rfRequireCleanNow(t, f, "no active work items at limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "no active work items past limit", []rfOverdueWant{{rule: unitRule, item: unit}})
	})
}

// TestRulesFileFlowUnitStartBoundaries checks partial, empty, chained and
// unit-dependency boundary cases with the shipped rules file.
func TestRulesFileFlowUnitStartBoundaries(t *testing.T) {
	t.Parallel()
	r := loadRulesFile(t)
	dispatchRule := rfWithinRule(t, r, string(ledger.EventDispatched), ledger.KindUnit, []string{string(ledger.EventStarted)}, rules.RoleOwner, rules.RoleAssignee)
	limit := rfEffectiveLimit(dispatchRule)

	t.Run("partial blocked work items time normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit with one startable item")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
		f.item(ledger.KindWorkItem, unit, 0, "Startable work item")
		rfAddStartDep(f, blocked, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "partial blocked dispatched")
		f.advance(limit)
		rfRequireCleanNow(t, f, "partial blocked at limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "partial blocked past limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	t.Run("no work items", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		unit := rfNewUnit(f, 351, "Unit with no work items")
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "no work items dispatched")
		f.advance(limit)
		rfRequireCleanNow(t, f, "no work items at limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "no work items past limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	for _, tc := range []struct {
		name string
		end  func(*judgeFixture, ledger.ItemID)
	}{
		{
			name: "all work items withdrawn",
			end: func(f *judgeFixture, wi ledger.ItemID) {
				rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "no longer needed"})
			},
		},
		{
			name: "all work items completed",
			end: func(f *judgeFixture, wi ledger.ItemID) {
				rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
				rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventCompleted})
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(rfNow())
			f.in.Rules = r
			target := rfEndedTargetWorkItem(f)
			unit := rfNewUnit(f, 351, "Unit with ended work items")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "Ended work item 1")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "Ended work item 2")
			rfAddStartDep(f, w1, target, ledger.EventLanded, f.in.Now)
			rfAddStartDep(f, w2, target, ledger.EventLanded, f.in.Now)
			tc.end(f, w1)
			tc.end(f, w2)
			rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			rfSyncUnitIssue(f, unit)
			rfRequireCleanNow(t, f, tc.name+" dispatched")
			f.advance(limit)
			rfRequireCleanNow(t, f, tc.name+" at limit")
			f.advance(time.Minute)
			rfRequireOverdue(t, f, tc.name+" past limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
		})
	}

	t.Run("chained start dependencies", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit with chained work items")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 1")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 2")
		w3 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 3")
		rfAddStartDep(f, w1, target, ledger.EventLanded, f.in.Now)
		rfAddStartDep(f, w2, w1, ledger.EventCompleted, f.in.Now)
		rfAddStartDep(f, w3, w2, ledger.EventCompleted, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireGapOnly(t, f, "chain dispatched", unit)
		f.advance(limit)
		rfRequireGapOnly(t, f, "chain at limit", unit)
		f.advance(time.Minute)
		rfRequireGapOnly(t, f, "chain past limit", unit)
		at := f.in.Now
		for _, wi := range []ledger.ItemID{w1, w2, w3} {
			rfMeetDeps(f, wi, at)
		}
		rfRequireCleanNow(t, f, "chain dependencies met")
		f.advance(limit)
		rfRequireCleanNow(t, f, "chain at resumed limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "chain past resumed limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	t.Run("unit unmet start dependency suppresses gap", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = r
		target := rfEndedTargetWorkItem(f)
		unit := rfNewUnit(f, 351, "Unit with its own start dependency")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
		rfAddStartDep(f, wi, target, ledger.EventLanded, f.in.Now)
		rfAddStartDep(f, unit, target, ledger.EventLanded, f.in.Now)
		rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		rfSyncUnitIssue(f, unit)
		rfRequireCleanNow(t, f, "unit and work item start dependencies unmet")
		f.advance(limit + time.Minute)
		rfRequireCleanNow(t, f, "unit and work item blocked past dispatch limit")
		at := f.in.Now
		rfMeetDeps(f, unit, at)
		rfRequireGapOnly(t, f, "unit dependency met and work item still blocked", unit)
		f.advance(limit + time.Minute)
		rfRequireGapOnly(t, f, "work item still blocked past dispatch limit", unit)
		at = f.in.Now
		rfMeetDeps(f, wi, at)
		rfRequireCleanNow(t, f, "work item dependency met after unit dependency")
		f.advance(limit)
		rfRequireCleanNow(t, f, "at resumed limit")
		f.advance(time.Minute)
		rfRequireOverdue(t, f, "past resumed limit", []rfOverdueWant{{rule: dispatchRule, item: unit}})
	})

	for _, tc := range []struct {
		name string
		add  func(*judgeFixture, ledger.ItemID, ledger.ItemID, time.Time)
	}{
		{
			name: "unit with only board dependency still has gap",
			add: func(f *judgeFixture, unit, target ledger.ItemID, at time.Time) {
				rfAddBoardDep(f, unit, target, ledger.EventLanded, at)
			},
		},
		{
			name: "unit with met start dependency still has gap",
			add: func(f *judgeFixture, unit, target ledger.ItemID, at time.Time) {
				f.in.Deps[unit] = append(f.in.Deps[unit], ledger.Dependency{
					On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: true, Reason: "already satisfied",
				})
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(rfNow())
			f.in.Rules = r
			target := rfEndedTargetWorkItem(f)
			unit := rfNewUnit(f, 351, "Unit with blocked work items")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 1")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item 2")
			rfAddStartDep(f, w1, target, ledger.EventLanded, f.in.Now)
			rfAddStartDep(f, w2, target, ledger.EventLanded, f.in.Now)
			tc.add(f, unit, target, f.in.Now)
			rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			rfSyncUnitIssue(f, unit)
			rfRequireGapOnly(t, f, tc.name+" dispatched", unit)
			f.advance(limit + time.Minute)
			rfRequireGapOnly(t, f, tc.name+" past dispatch limit", unit)
		})
	}
}

// rfAdvisoryKinds lists the project-wide owner advisories configured in the shipped rules file.
var rfAdvisoryKinds = []Kind{KindParallelismImbalance, KindSharedIdlePrerequisite, KindTaskCloseoutGate, KindLongDependencyChain}

func rfSeedCreatedDispatchUsual(f *judgeFixture) {
	f.in.Usual[usualKey{
		Kind: ledger.KindUnit,
		From: ledger.EventCreated,
		To:   string(ledger.EventDispatched),
	}] = usual{Median: time.Hour, Count: 5}
}

func rfOldItem(f *judgeFixture, kind ledger.Kind, parent ledger.ItemID, title string, at time.Time) ledger.ItemID {
	id := f.item(kind, parent, 0, title)
	evs := f.in.Events[id]
	evs[0].At = at
	f.in.Events[id] = evs
	f.refreshItem(id)
	return id
}

func rfOldStartedUnit(f *judgeFixture, title string, created, started time.Time) ledger.ItemID {
	id := rfOldItem(f, ledger.KindUnit, 0, title, created)
	f.record(id, ledger.EventRecord{Event: ledger.EventDispatched, At: created})
	f.record(id, ledger.EventRecord{Event: ledger.EventStarted, At: started, StartMet: rfBool(true)})
	return id
}

func rfOldEndedUnit(f *judgeFixture, parent ledger.ItemID, title string, status ledger.Event, at time.Time) ledger.ItemID {
	id := rfOldItem(f, ledger.KindUnit, parent, title, at)
	f.record(id, ledger.EventRecord{Event: status, At: at})
	return id
}

func rfAdvisoryKindFound(j rfJudgement, kind Kind) []candidate {
	var out []candidate
	for _, c := range j.Flow.Found {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func rfAdvisoryFound(j rfJudgement) []candidate {
	var out []candidate
	for _, kind := range rfAdvisoryKinds {
		out = append(out, rfAdvisoryKindFound(j, kind)...)
	}
	return out
}

func rfAdvisoryJudgement(f *judgeFixture, kind Kind) judgement {
	j := rfJudgeAtCurrent(f, nil)
	var out judgement
	for _, c := range j.Flow.Found {
		if c.Kind == kind {
			out.Found = append(out.Found, c)
		}
	}
	for _, k := range j.Flow.Frozen {
		if k.Kind == kind {
			out.Frozen = append(out.Frozen, k)
		}
	}
	return out
}

func rfRequireAdvisory(t *testing.T, f *judgeFixture, label string, kind Kind, key string) candidate {
	t.Helper()
	j := rfJudgeAtCurrent(f, nil)
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 {
		t.Fatalf("%s: judgeExternal Found = %+v, Frozen = %+v, want none", label, j.External.Found, j.External.Frozen)
	}
	if len(j.Flow.Frozen) != 0 {
		t.Fatalf("%s: judgeFlow Frozen = %+v, want none", label, j.Flow.Frozen)
	}
	var matches []candidate
	for _, c := range j.Flow.Found {
		if c.Kind == kind && c.Key == key {
			matches = append(matches, c)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("%s: Found = %+v, want one %s %q", label, j.Flow.Found, kind, key)
	}
	c := matches[0]
	if c.Project != f.in.Project.ID || c.Item != 0 {
		t.Errorf("%s: candidate Project=%d Item=%d, want %d and 0", label, c.Project, c.Item, f.in.Project.ID)
	}
	if !slices.Equal(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("%s: candidate Tell=%v, want [owner]", label, c.Tell)
	}
	if len(c.Sources) != 0 || c.Grace || !c.GraceFrom.IsZero() || len(c.Tips) != 0 {
		t.Errorf("%s: candidate Sources=%v Grace=%v GraceFrom=%v Tips=%v, want none", label, c.Sources, c.Grace, c.GraceFrom, c.Tips)
	}
	if c.Basis == "" {
		t.Errorf("%s: candidate Basis is empty", label)
	}
	return c
}

func rfRequireAdvisoryKindAbsent(t *testing.T, f *judgeFixture, label string, kind Kind) {
	t.Helper()
	j := rfJudgeAtCurrent(f, nil)
	if got := rfAdvisoryKindFound(j, kind); len(got) != 0 {
		t.Fatalf("%s: %s Found = %+v, want none", label, kind, got)
	}
}

func rfCompareAdvisoryList(t *testing.T, f *judgeFixture, kind Kind, rows []anomalyRow) []listAction {
	t.Helper()
	actions, err := compareList(listInput{
		Now:     f.in.Now,
		Project: f.in.Project.ID,
		Rows:    rows,
		Result:  rfAdvisoryJudgement(f, kind),
	})
	if err != nil {
		t.Fatalf("compareList: %v", err)
	}
	return actions
}

func rfAdvisoryRow(t *testing.T, id AnomalyID, cand candidate, raisedAt, dismissedAt time.Time) anomalyRow {
	t.Helper()
	tell, err := encodeTell(cand.Tell)
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	basis, err := encodeBasis(cand.Basis, cand.Tips)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	raised := raisedAt
	row := anomalyRow{
		ID:        id,
		ProjectID: cand.Project,
		Kind:      cand.Kind,
		Key:       cand.Key,
		ItemID:    itemIDPointer(cand.Item),
		Since:     raisedAt,
		Text:      cand.Text,
		Tell:      tell,
		Basis:     basis,
		RaisedAt:  &raised,
	}
	if !dismissedAt.IsZero() {
		dismissed := dismissedAt
		dismissedBasis := basis
		row.DismissedAt = &dismissed
		row.DismissedBasis = &dismissedBasis
	}
	return row
}

type rfAdvisoryLifecycleCase struct {
	name     string
	f        *judgeFixture
	kind     Kind
	key      string
	change   func()
	gone     func()
	reappear func()
}

// rfCheckAdvisoryLifecycle walks the rule-file advisory lifecycle between the
// given mutations: new raise, dismiss without re-raise, basis change re-raise,
// clearing when gone and a fresh raise when the condition reappears.
func rfCheckAdvisoryLifecycle(t *testing.T, tc rfAdvisoryLifecycleCase) candidate {
	t.Helper()
	f := tc.f
	initial := rfRequireAdvisory(t, f, tc.name+"/initial", tc.kind, tc.key)
	actions := rfCompareAdvisoryList(t, f, tc.kind, nil)
	if len(actions) != 1 || actions[0].Action != listCreateRaise || actions[0].Candidate.Key != tc.key {
		t.Fatalf("%s: new actions = %s, want createRaise %s", tc.name, listTestSignatures(actions), tc.key)
	}

	dismissedRow := rfAdvisoryRow(t, 1, initial, f.in.Now.Add(-2*time.Hour), f.in.Now.Add(-time.Hour))
	f.advance(10 * time.Minute)
	later := rfRequireAdvisory(t, f, tc.name+"/after time", tc.kind, tc.key)
	if later.Basis != initial.Basis {
		t.Errorf("%s: Basis changed with time alone: %q -> %q", tc.name, initial.Basis, later.Basis)
	}
	if later.Text != initial.Text {
		t.Errorf("%s: Text changed with time alone: %q -> %q", tc.name, initial.Text, later.Text)
	}
	actions = rfCompareAdvisoryList(t, f, tc.kind, []anomalyRow{dismissedRow})
	if len(actions) != 1 || actions[0].Action != listKeep || actions[0].Row.ID != dismissedRow.ID {
		t.Fatalf("%s: dismissed same basis actions = %s, want keep", tc.name, listTestSignatures(actions))
	}

	tc.change()
	changed := rfRequireAdvisory(t, f, tc.name+"/changed", tc.kind, tc.key)
	if changed.Basis == initial.Basis {
		t.Fatalf("%s: Basis did not change: %q", tc.name, changed.Basis)
	}
	actions = rfCompareAdvisoryList(t, f, tc.kind, []anomalyRow{dismissedRow})
	if len(actions) != 2 || actions[0].Action != listClear || actions[0].Row.ID != dismissedRow.ID ||
		actions[1].Action != listCreateRaise || actions[1].Candidate.Key != tc.key || actions[1].Candidate.Basis != changed.Basis {
		t.Fatalf("%s: changed basis actions = %s, want clear old and createRaise new", tc.name, listTestSignatures(actions))
	}

	activeRow := rfAdvisoryRow(t, 2, changed, f.in.Now.Add(-time.Hour), time.Time{})
	tc.gone()
	rfRequireAdvisoryKindAbsent(t, f, tc.name+"/gone", tc.kind)
	actions = rfCompareAdvisoryList(t, f, tc.kind, []anomalyRow{activeRow})
	if len(actions) != 1 || actions[0].Action != listClear || actions[0].Row.ID != activeRow.ID {
		t.Fatalf("%s: active row after condition gone actions = %s, want clear", tc.name, listTestSignatures(actions))
	}
	actions = rfCompareAdvisoryList(t, f, tc.kind, []anomalyRow{dismissedRow})
	if len(actions) != 1 || actions[0].Action != listClear || actions[0].Row.ID != dismissedRow.ID {
		t.Fatalf("%s: dismissed row after condition gone actions = %s, want clear", tc.name, listTestSignatures(actions))
	}

	tc.reappear()
	reappeared := rfRequireAdvisory(t, f, tc.name+"/reappeared", tc.kind, tc.key)
	actions = rfCompareAdvisoryList(t, f, tc.kind, nil)
	if len(actions) != 1 || actions[0].Action != listCreateRaise || actions[0].Candidate.Key != tc.key || actions[0].Candidate.Basis != reappeared.Basis {
		t.Fatalf("%s: reappeared actions = %s, want new createRaise", tc.name, listTestSignatures(actions))
	}
	return reappeared
}

// TestRulesFileFlowAdvisoriesNormalLifecycle checks that the normal task,
// unit and work-item flow stays free of advisory candidates with the shipped rules.
func TestRulesFileFlowAdvisoriesNormalLifecycle(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	h := newRFHistory()
	base := h.commit()
	c1 := h.commit(base)
	land := h.commit(base)
	f.in.Facts.TargetHead = base
	f.in.UnitOf = make(map[string]ledger.ItemID)

	task := rfNewTask(f, 501, "Deliver advisory-safe change")
	unit := rfNewUnitUnder(f, task, 502, "Implement advisory-safe change")
	wi := f.item(ledger.KindWorkItem, unit, 0, "Implement change")

	check := func(label string) {
		t.Helper()
		j := rfEvaluate(t, f, h)
		if got := rfAdvisoryFound(j); len(got) != 0 {
			t.Fatalf("%s: advisory Found = %+v, want none", label, got)
		}
		rfRequireClean(t, label, j)
	}

	check("create task, unit and work item")
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	rfSetIssue(f, 501, true, "in-progress")
	rfSyncUnitIssue(f, unit)
	check("dispatch")

	at := f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-502", StartMet: rfBool(true)})
	rfSetBranch(f, "feature/unit-502", c1, at)
	rfSetWorktree(f, "feature/unit-502", c1, at)
	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventStarted, StartMet: rfBool(true)})
	rfSyncUnitIssue(f, unit)
	check("start")

	rfRecord(f, wi, ledger.EventRecord{Event: ledger.EventCompleted})
	check("work item completed")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: c1})
	rfSetBranch(f, "feature/unit-502", c1, at)
	rfSetWorktree(f, "feature/unit-502", c1, at)
	rfSetPR(f, 502, "feature/unit-502", c1, at)
	rfSyncUnitIssue(f, unit)
	check("submit")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: c1})
	rfSyncUnitIssue(f, unit)
	check("approve")

	at = f.in.Now
	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-502", Commit: land, Base: base, BoardMet: rfBool(true)})
	rfSetBranch(f, "merge/unit-502", land, at)
	rfSyncUnitIssue(f, unit)
	check("board")

	rfRecord(f, unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: land})
	rfLandTarget(f, unit, land, "Implement advisory-safe change")
	rfDeleteBranch(f, "feature/unit-502")
	rfDeleteWorktree(f, "feature/unit-502")
	rfDeletePR(f, 502)
	rfDeleteBranch(f, "merge/unit-502")
	rfSyncUnitIssue(f, unit)
	f.in.Recheck[unit] = true
	check("land")

	rfSetIssue(f, 501, false)
	rfRecord(f, task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: rfBool(true)})
	f.in.Recheck[task] = true
	check("complete task")

	f.advance(2 * time.Hour)
	check("idle after completion")
}

// TestRulesFileFlowAdvisoriesParallelism checks parallelism-imbalance with the
// shipped rules, including the dismissed, changed, cleared and re-raised flow.
func TestRulesFileFlowAdvisoriesParallelism(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	rfSeedCreatedDispatchUsual(f)
	old := f.in.Now.Add(-2 * time.Hour)

	ready := make([]ledger.ItemID, 0, 5)
	for i := 1; i <= 4; i++ {
		ready = append(ready, rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Ready unit %d", i), old))
	}
	active := rfOldStartedUnit(f, "Active unit", old, f.in.Now.Add(-30*time.Minute))
	target := rfOldItem(f, ledger.KindTask, 0, "Backlog target task", old)
	blocked := rfOldItem(f, ledger.KindUnit, 0, "Blocked backlog unit", old)
	rfAddStartDep(f, blocked, target, ledger.EventCompleted, old)

	initial := rfRequireAdvisory(t, f, "parallelism initial", KindParallelismImbalance, "project")
	for _, id := range ready {
		if !strings.Contains(initial.Basis, fmt.Sprintf("ready:%d:", id)) {
			t.Errorf("Basis = %q, want ready unit %d", initial.Basis, id)
		}
	}
	if !strings.Contains(initial.Basis, fmt.Sprintf("inflight:%d:", active)) {
		t.Errorf("Basis = %q, want in-flight unit %d", initial.Basis, active)
	}
	if strings.Contains(initial.Basis, fmt.Sprintf("ready:%d:", blocked)) || strings.Contains(initial.Basis, fmt.Sprintf("inflight:%d:", blocked)) {
		t.Errorf("Basis = %q, want backlog unit %d excluded", initial.Basis, blocked)
	}
	for _, want := range []string{
		"example/app", "4 ready units", "min-ready 4", "1 hour",
		"1 units in flight", "max-active 1", "Ready unit 1", "Ready unit 4", "Active unit",
	} {
		if !strings.Contains(initial.Text, want) {
			t.Errorf("Text = %q, want %q", initial.Text, want)
		}
	}
	if strings.Contains(initial.Text, "Blocked backlog unit") {
		t.Errorf("Text = %q, want backlog unit excluded", initial.Text)
	}
	if strings.Contains(initial.Text, "should") || strings.Contains(initial.Text, "owner") {
		t.Errorf("Text = %q, want facts only", initial.Text)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindSharedIdlePrerequisite); len(got) != 0 {
		t.Errorf("shared prerequisite Found = %+v, want none", got)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindTaskCloseoutGate); len(got) != 0 {
		t.Errorf("task closeout Found = %+v, want none", got)
	}

	reappeared := rfCheckAdvisoryLifecycle(t, rfAdvisoryLifecycleCase{
		name: "parallelism",
		f:    f,
		kind: KindParallelismImbalance,
		key:  "project",
		change: func() {
			ready = append(ready, rfOldItem(f, ledger.KindUnit, 0, "Ready unit 5", old))
		},
		gone: func() {
			for _, id := range []ledger.ItemID{ready[0], ready[4]} {
				f.record(id, ledger.EventRecord{Event: ledger.EventWithdrawn, At: f.in.Now})
			}
		},
		reappear: func() {
			ready = append(ready,
				rfOldItem(f, ledger.KindUnit, 0, "Replacement ready unit 1", old),
				rfOldItem(f, ledger.KindUnit, 0, "Replacement ready unit 2", old),
			)
		},
	})
	if strings.Contains(reappeared.Basis, fmt.Sprintf("ready:%d:", blocked)) || strings.Contains(reappeared.Basis, fmt.Sprintf("inflight:%d:", blocked)) {
		t.Errorf("reappeared Basis = %q, want backlog unit %d excluded", reappeared.Basis, blocked)
	}
}

// TestRulesFileFlowAdvisoriesSharedPrerequisite checks shared-idle-prerequisite
// with the shipped rules through its full anomaly lifecycle.
func TestRulesFileFlowAdvisoriesSharedPrerequisite(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	rfSeedCreatedDispatchUsual(f)
	old := f.in.Now.Add(-2 * time.Hour)

	prereq := rfOldItem(f, ledger.KindUnit, 0, "Prerequisite unit", old)
	waiters := make([]ledger.ItemID, 0, 4)
	for i := 1; i <= 3; i++ {
		waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Waiter %d", i), old)
		rfAddStartDep(f, waiter, prereq, ledger.EventLanded, old)
		waiters = append(waiters, waiter)
	}
	key := fmt.Sprintf("prerequisite/%d", prereq)
	initial := rfRequireAdvisory(t, f, "shared prerequisite initial", KindSharedIdlePrerequisite, key)
	if !strings.Contains(initial.Basis, fmt.Sprintf("prerequisite:%d:", prereq)) {
		t.Errorf("Basis = %q, want prerequisite %d", initial.Basis, prereq)
	}
	for _, waiter := range waiters {
		if !strings.Contains(initial.Basis, fmt.Sprintf("waiter:%d:", waiter)) ||
			!strings.Contains(initial.Basis, fmt.Sprintf("dep:%d:%d:landed:start", waiter, prereq)) {
			t.Errorf("Basis = %q, want waiter %d and its dependency tuple", initial.Basis, waiter)
		}
	}
	for _, want := range []string{
		"example/app", fmt.Sprintf("Unit %d (Prerequisite unit)", prereq),
		"has no work in progress", "status Created", "3 units wait on it",
		"min-waiters 3", "30 minutes", "Waiter 1", "Waiter 3",
		"until landed", "blocks start",
	} {
		if !strings.Contains(initial.Text, want) {
			t.Errorf("Text = %q, want %q", initial.Text, want)
		}
	}
	if strings.Contains(initial.Text, "should") || strings.Contains(initial.Text, "owner") {
		t.Errorf("Text = %q, want facts only", initial.Text)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindParallelismImbalance); len(got) != 0 {
		t.Errorf("parallelism Found = %+v, want none", got)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindTaskCloseoutGate); len(got) != 0 {
		t.Errorf("task closeout Found = %+v, want none", got)
	}

	rfCheckAdvisoryLifecycle(t, rfAdvisoryLifecycleCase{
		name: "shared prerequisite",
		f:    f,
		kind: KindSharedIdlePrerequisite,
		key:  key,
		change: func() {
			fourth := rfOldItem(f, ledger.KindUnit, 0, "Waiter 4", old)
			rfAddStartDep(f, fourth, prereq, ledger.EventLanded, old)
			waiters = append(waiters, fourth)
		},
		gone: func() {
			for _, id := range []ledger.ItemID{waiters[0], waiters[3]} {
				f.record(id, ledger.EventRecord{Event: ledger.EventWithdrawn, At: f.in.Now})
			}
		},
		reappear: func() {
			for i := 5; i <= 6; i++ {
				waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Waiter %d", i), old)
				rfAddStartDep(f, waiter, prereq, ledger.EventLanded, old)
				waiters = append(waiters, waiter)
			}
		},
	})
}

// TestRulesFileFlowAdvisoriesTaskCloseout checks task-closeout-gate with the
// shipped rules through its full anomaly lifecycle.
func TestRulesFileFlowAdvisoriesTaskCloseout(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	rfSeedCreatedDispatchUsual(f)
	old := f.in.Now.Add(-2 * time.Hour)

	task := rfOldItem(f, ledger.KindTask, 0, "Finishing task", old)
	landed := rfOldEndedUnit(f, task, "Landed unit", ledger.EventLanded, old)
	completed := rfOldEndedUnit(f, task, "Completed unit", ledger.EventCompleted, old)
	waiters := make([]ledger.ItemID, 0, 3)
	for i := 1; i <= 2; i++ {
		waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Waiter %d", i), old)
		rfAddStartDep(f, waiter, task, ledger.EventCompleted, old)
		waiters = append(waiters, waiter)
	}
	key := fmt.Sprintf("task/%d", task)
	initial := rfRequireAdvisory(t, f, "task closeout initial", KindTaskCloseoutGate, key)
	for _, want := range []string{
		fmt.Sprintf("task:%d:", task), fmt.Sprintf("unit:%d:", landed), fmt.Sprintf("unit:%d:", completed),
	} {
		if !strings.Contains(initial.Basis, want) {
			t.Errorf("Basis = %q, want %q", initial.Basis, want)
		}
	}
	for _, waiter := range waiters {
		if !strings.Contains(initial.Basis, fmt.Sprintf("waiter:%d:", waiter)) ||
			!strings.Contains(initial.Basis, fmt.Sprintf("dep:%d:%d:completed:start", waiter, task)) {
			t.Errorf("Basis = %q, want waiter %d and its dependency tuple", initial.Basis, waiter)
		}
	}
	for _, want := range []string{
		"example/app", fmt.Sprintf("Task %d (Finishing task)", task),
		"all 2 direct units have ended", "including 2 landed or completed",
		"2 units wait on it", "min-waiters 2", "1 hour", "Waiter 1", "Waiter 2",
		"until completed", "blocks start",
	} {
		if !strings.Contains(initial.Text, want) {
			t.Errorf("Text = %q, want %q", initial.Text, want)
		}
	}
	if strings.Contains(initial.Text, "should") || strings.Contains(initial.Text, "owner") {
		t.Errorf("Text = %q, want facts only", initial.Text)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindParallelismImbalance); len(got) != 0 {
		t.Errorf("parallelism Found = %+v, want none", got)
	}
	if got := rfAdvisoryKindFound(rfJudgeAtCurrent(f, nil), KindSharedIdlePrerequisite); len(got) != 0 {
		t.Errorf("shared prerequisite Found = %+v, want none", got)
	}

	rfCheckAdvisoryLifecycle(t, rfAdvisoryLifecycleCase{
		name: "task closeout",
		f:    f,
		kind: KindTaskCloseoutGate,
		key:  key,
		change: func() {
			third := rfOldItem(f, ledger.KindUnit, 0, "Waiter 3", old)
			rfAddStartDep(f, third, task, ledger.EventCompleted, old)
			waiters = append(waiters, third)
		},
		gone: func() {
			for _, id := range []ledger.ItemID{waiters[0], waiters[2]} {
				f.record(id, ledger.EventRecord{Event: ledger.EventWithdrawn, At: f.in.Now})
			}
		},
		reappear: func() {
			for i := 4; i <= 5; i++ {
				waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Waiter %d", i), old)
				rfAddStartDep(f, waiter, task, ledger.EventCompleted, old)
				waiters = append(waiters, waiter)
			}
		},
	})
}

func rfAdvisoryAllKindsFixture(t *testing.T) *judgeFixture {
	t.Helper()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	rfSeedCreatedDispatchUsual(f)
	old := f.in.Now.Add(-2 * time.Hour)

	for i := 1; i <= 2; i++ {
		prereq := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Idle prerequisite %d", i), old)
		for j := 1; j <= 3; j++ {
			waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Prerequisite %d waiter %d", i, j), old)
			rfAddStartDep(f, waiter, prereq, ledger.EventLanded, old)
		}
	}
	for i := 1; i <= 2; i++ {
		rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Extra ready unit %d", i), old)
	}
	for i := 1; i <= 2; i++ {
		task := rfOldItem(f, ledger.KindTask, 0, fmt.Sprintf("Closeout task %d", i), old)
		rfOldEndedUnit(f, task, fmt.Sprintf("Task %d landed unit", i), ledger.EventLanded, old)
		for j := 1; j <= 2; j++ {
			waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Task %d waiter %d", i, j), old)
			rfAddStartDep(f, waiter, task, ledger.EventCompleted, old)
		}
	}
	chain := make([]ledger.ItemID, 0, 4)
	for i := 1; i <= 4; i++ {
		unit := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Chain unit %d", i), old)
		if i > 1 {
			rfAddStartDep(f, unit, chain[i-2], ledger.EventLanded, old)
		}
		chain = append(chain, unit)
	}
	return f
}

// TestRulesFileFlowAdvisoriesNoticeMerging checks that multiple candidates of
// the same advisory kind and owner recipient merge into one anomaly notice.
func TestRulesFileFlowAdvisoriesNoticeMerging(t *testing.T) {
	t.Parallel()
	f := rfAdvisoryAllKindsFixture(t)
	j := rfJudgeAtCurrent(f, nil)
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 || len(j.Flow.Frozen) != 0 {
		t.Fatalf("judgement frozen or external = %+v", j)
	}
	advisories := rfAdvisoryFound(j)
	if len(advisories) != 6 {
		t.Fatalf("advisory Found = %+v, want 6 candidates", advisories)
	}
	wantCounts := map[Kind]int{
		KindParallelismImbalance:   1,
		KindSharedIdlePrerequisite: 2,
		KindTaskCloseoutGate:       2,
		KindLongDependencyChain:    1,
	}
	for kind, want := range wantCounts {
		if got := len(rfAdvisoryKindFound(j, kind)); got != want {
			t.Errorf("%s candidates = %d, want %d", kind, got, want)
		}
	}

	recipients := []session.SessionID{701}
	anomalies := make([]Anomaly, 0, len(advisories))
	kindsByID := make(map[int64]Kind, len(advisories))
	textsByID := make(map[int64]string, len(advisories))
	expectedIDs := make(map[Kind][]int64)
	for i, cand := range advisories {
		id := AnomalyID(i + 1)
		anomalies = append(anomalies, Anomaly{
			ID:         id,
			Project:    f.in.Project.ID,
			Kind:       cand.Kind,
			Text:       cand.Text,
			Recipients: recipients,
		})
		kindsByID[int64(id)] = cand.Kind
		textsByID[int64(id)] = cand.Text
		expectedIDs[cand.Kind] = append(expectedIDs[cand.Kind], int64(id))
	}
	notices, err := prepareNotices(f.in.Now, anomalies)
	if err != nil {
		t.Fatalf("prepareNotices: %v", err)
	}
	if len(notices) != 4 {
		t.Fatalf("notices = %d, want 4 merged by kind: %+v", len(notices), notices)
	}
	seen := make(map[Kind]int)
	for _, notice := range notices {
		if notice.Notice.Event != notify.EventAnomaly || notice.Notice.Project != f.in.Project.ID || notice.Notice.Item != 0 {
			t.Errorf("notice = %+v, want project anomaly notice", notice.Notice)
		}
		if !slices.Equal(notice.Notice.Recipients, recipients) {
			t.Errorf("notice recipients = %v, want %v", notice.Notice.Recipients, recipients)
		}
		if len(notice.IDs) == 0 {
			t.Fatal("notice has no anomaly IDs")
		}
		kind := kindsByID[int64(notice.IDs[0])]
		seen[kind]++
		var gotIDs []int64
		for _, id := range notice.IDs {
			raw := int64(id)
			if kindsByID[raw] != kind {
				t.Errorf("notice kind %s contains anomaly %d of kind %s", kind, id, kindsByID[raw])
			}
			gotIDs = append(gotIDs, raw)
			line := fmt.Sprintf("%d  %s", id, textsByID[raw])
			if !strings.Contains(notice.Notice.Text, line) {
				t.Errorf("notice text = %q, missing %q", notice.Notice.Text, line)
			}
		}
		if !slices.Equal(gotIDs, expectedIDs[kind]) {
			t.Errorf("notice %s IDs = %v, want %v", kind, gotIDs, expectedIDs[kind])
		}
		if strings.Count(notice.Notice.Text, "\n") != len(notice.IDs)-1 {
			t.Errorf("notice text = %q, want %d lines", notice.Notice.Text, len(notice.IDs))
		}
	}
	for kind := range wantCounts {
		if seen[kind] != 1 {
			t.Errorf("notices for %s = %d, want 1", kind, seen[kind])
		}
	}
}

// TestRulesFileFlowAdvisoriesRulesInvalidFreeze checks that invalid rules freeze
// all five advisory kinds without raising or clearing their rows.
func TestRulesFileFlowAdvisoriesRulesInvalidFreeze(t *testing.T) {
	t.Parallel()
	f := rfAdvisoryAllKindsFixture(t)
	j := rfJudgeAtCurrent(f, nil)
	initial := rfAdvisoryFound(j)
	if len(initial) != 6 {
		t.Fatalf("advisory Found = %+v, want 6 candidates before rules become invalid", initial)
	}
	rows := make([]anomalyRow, 0, len(initial))
	for i, cand := range initial {
		rows = append(rows, rfAdvisoryRow(t, AnomalyID(i+1), cand, f.in.Now.Add(-time.Hour), time.Time{}))
	}

	f.in.Rules = nil
	j = rfJudgeAtCurrent(f, nil)
	if got := rfAdvisoryFound(j); len(got) != 0 {
		t.Fatalf("invalid rules advisory Found = %+v, want none", got)
	}
	wantFrozen := []candidateKey{
		{Kind: KindParallelismImbalance},
		{Kind: KindSharedIdlePrerequisite},
		{Kind: KindTaskCloseoutGate},
		{Kind: KindLongDependencyChain},
		{Kind: KindSizeDrift},
	}
	for _, want := range wantFrozen {
		if !slices.Contains(j.Flow.Frozen, want) {
			t.Errorf("judgeFlow Frozen = %+v, want %+v", j.Flow.Frozen, want)
		}
	}
	actions, err := compareList(listInput{
		Now:     f.in.Now,
		Project: f.in.Project.ID,
		Rows:    rows,
		Result:  j.Flow,
	})
	if err != nil {
		t.Fatalf("compareList: %v", err)
	}
	if len(actions) != len(rows) {
		t.Fatalf("actions = %s, want one keep for each of %d rows", listTestSignatures(actions), len(rows))
	}
	for _, action := range actions {
		if action.Action != listKeep {
			t.Errorf("action = %s, want keep while frozen", listTestSignatures([]listAction{action}))
		}
	}
}

// TestRulesFileFlowAdvisoriesBacklog474 checks that #474 start-dependency backlog
// units do not count as ready or in flight for parallelism-imbalance, while
// shared-idle-prerequisite can still report their idle prerequisite.
func TestRulesFileFlowAdvisoriesBacklog474(t *testing.T) {
	t.Parallel()

	t.Run("backlog unit excluded from parallelism counts", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = loadRulesFile(t)
		rfSeedCreatedDispatchUsual(f)
		old := f.in.Now.Add(-2 * time.Hour)
		ready := make([]ledger.ItemID, 0, 4)
		for i := 1; i <= 3; i++ {
			ready = append(ready, rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Ready unit %d", i), old))
		}
		target := rfOldItem(f, ledger.KindTask, 0, "Backlog target task", old)
		backlog := rfOldItem(f, ledger.KindUnit, 0, "Backlog unit", old)
		rfAddStartDep(f, backlog, target, ledger.EventCompleted, old)

		rfRequireAdvisoryKindAbsent(t, f, "three ready plus backlog", KindParallelismImbalance)
		rfRequireAdvisoryKindAbsent(t, f, "three ready plus backlog", KindSharedIdlePrerequisite)

		ready = append(ready, rfOldItem(f, ledger.KindUnit, 0, "Ready unit 4", old))
		cand := rfRequireAdvisory(t, f, "four ready plus backlog", KindParallelismImbalance, "project")
		for _, id := range ready {
			if !strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", id)) {
				t.Errorf("Basis = %q, want ready unit %d", cand.Basis, id)
			}
		}
		if strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", backlog)) || strings.Contains(cand.Basis, fmt.Sprintf("inflight:%d:", backlog)) {
			t.Errorf("Basis = %q, want backlog unit %d excluded", cand.Basis, backlog)
		}
		if strings.Contains(cand.Text, "Backlog unit") {
			t.Errorf("Text = %q, want backlog unit excluded", cand.Text)
		}
	})

	t.Run("backlog units may be shared prerequisite waiters", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(rfNow())
		f.in.Rules = loadRulesFile(t)
		rfSeedCreatedDispatchUsual(f)
		old := f.in.Now.Add(-2 * time.Hour)
		prereq := rfOldItem(f, ledger.KindUnit, 0, "Shared prerequisite", old)
		waiters := make([]ledger.ItemID, 0, 3)
		for i := 1; i <= 3; i++ {
			waiter := rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Backlog waiter %d", i), old)
			rfAddStartDep(f, waiter, prereq, ledger.EventLanded, old)
			waiters = append(waiters, waiter)
		}
		cand := rfRequireAdvisory(t, f, "backlog shared prerequisite", KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", prereq))
		rfRequireAdvisoryKindAbsent(t, f, "backlog shared prerequisite", KindParallelismImbalance)
		for _, waiter := range waiters {
			if !strings.Contains(cand.Basis, fmt.Sprintf("waiter:%d:", waiter)) {
				t.Errorf("Basis = %q, want waiter %d", cand.Basis, waiter)
			}
		}
		for i := 1; i <= 3; i++ {
			if !strings.Contains(cand.Text, fmt.Sprintf("Backlog waiter %d", i)) {
				t.Errorf("Text = %q, want Backlog waiter %d", cand.Text, i)
			}
		}
		if !strings.Contains(cand.Text, "3 units wait on it") {
			t.Errorf("Text = %q, want 3 waiting units", cand.Text)
		}
	})
}

// TestRulesFileFlowAdvisoriesExistingChecksUnchanged checks that overdue,
// dependency-never-met and over-limit remain reported alongside the advisories.
func TestRulesFileFlowAdvisoriesExistingChecksUnchanged(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(rfNow())
	f.in.Rules = loadRulesFile(t)
	rfSeedCreatedDispatchUsual(f)
	old := f.in.Now.Add(-2 * time.Hour)

	for i := 1; i <= 4; i++ {
		rfOldItem(f, ledger.KindUnit, 0, fmt.Sprintf("Existing ready unit %d", i), old)
	}
	late := rfOldItem(f, ledger.KindUnit, 0, "Late dispatched unit", old)
	f.record(late, ledger.EventRecord{Event: ledger.EventDispatched, At: old, Assignee: 7})

	neverTarget := rfOldItem(f, ledger.KindUnit, 0, "Never-met target", old)
	f.record(neverTarget, ledger.EventRecord{Event: ledger.EventWithdrawn, At: old})
	neverWaiter := rfOldItem(f, ledger.KindUnit, 0, "Never-met waiter", old)
	rfAddStartDep(f, neverWaiter, neverTarget, ledger.EventLanded, old)
	for i := range f.in.Deps[neverWaiter] {
		f.in.Deps[neverWaiter][i].NeverMet = true
	}
	for i := range f.in.Blocking[neverWaiter].Dependencies {
		f.in.Blocking[neverWaiter].Dependencies[i].NeverMet = true
	}

	big := rfOldItem(f, ledger.KindUnit, 0, "Large plan unit", old)
	f.record(big, ledger.EventRecord{
		Event:    ledger.EventDispatched,
		At:       f.in.Now,
		Assignee: 7,
		Metrics:  map[string]float64{rules.LimitPlanWorkItems: 8},
	})

	j := rfJudgeAtCurrent(f, nil)
	if len(j.External.Found) != 0 || len(j.External.Frozen) != 0 || len(j.Flow.Frozen) != 0 {
		t.Fatalf("judgement frozen or external = %+v", j)
	}
	rfRequireAdvisory(t, f, "parallelism beside existing checks", KindParallelismImbalance, "project")

	dispatchRule := rfWithinRule(t, f.in.Rules, string(ledger.EventDispatched), ledger.KindUnit, []string{string(ledger.EventStarted)}, rules.RoleOwner, rules.RoleAssignee)
	overdue := jfFindCandidate(t, j.Flow, KindOverdue, timingKey(dispatchRule, late))
	if overdue.Item != late {
		t.Errorf("overdue item = %d, want %d", overdue.Item, late)
	}

	dep := f.in.Deps[neverWaiter][0]
	never := jfFindCandidate(t, j.Flow, KindDependencyNeverMet, flowDependencyKey(neverWaiter, dep))
	if never.Item != neverWaiter {
		t.Errorf("dependency-never-met item = %d, want %d", never.Item, neverWaiter)
	}

	overKey := fmt.Sprintf("item/%d/limit/%s", big, rules.LimitPlanWorkItems)
	over := jfFindCandidate(t, j.Flow, KindOverLimit, overKey)
	if over.Item != big || !strings.Contains(over.Text, "plan has 8 work items; limit 7") {
		t.Errorf("over-limit candidate = %+v, want large plan on unit %d", over, big)
	}

	if got := rfAdvisoryKindFound(j, KindSharedIdlePrerequisite); len(got) != 0 {
		t.Errorf("shared prerequisite Found = %+v, want none", got)
	}
	if got := rfAdvisoryKindFound(j, KindTaskCloseoutGate); len(got) != 0 {
		t.Errorf("task closeout Found = %+v, want none", got)
	}
}
