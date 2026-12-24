package reconcile

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

func sdPlanMetrics(code, review, files float64) map[string]float64 {
	return map[string]float64{
		"plan-code-lines":   code,
		"plan-review-lines": review,
		"plan-files":        files,
	}
}

func sdSetSize(f *judgeFixture, event ledger.EventID, size ledger.Size) {
	if f.in.Sizes == nil {
		f.in.Sizes = make(map[ledger.EventID]ledger.Size)
	}
	f.in.Sizes[event] = size
}

func sdThresholdFixture(t *testing.T, advisory rules.Advisory, plan map[string]float64, size ledger.Size) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID) {
	t.Helper()
	f := newJudgeFixture(judgeSharedNow())
	f.in.Rules = advisoryRules(advisory)
	unit := f.item(ledger.KindUnit, 0, 0, "Threshold unit")
	dispatch := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: plan})
	submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
	sdSetSize(f, submitted, size)
	return f, unit, dispatch, submitted
}

type sdLedgerSnapshot struct {
	items  map[ledger.ItemID]ledger.Item
	events map[ledger.ItemID][]ledger.EventRecord
	deps   map[ledger.ItemID][]ledger.Dependency
	sizes  map[ledger.EventID]ledger.Size
}

func sdLedgerState(led *fakeLedger) sdLedgerSnapshot {
	led.mu.Lock()
	defer led.mu.Unlock()
	var snap sdLedgerSnapshot
	if led.items != nil {
		snap.items = make(map[ledger.ItemID]ledger.Item, len(led.items))
		for id, item := range led.items {
			snap.items[id] = item
		}
	}
	if led.events != nil {
		snap.events = make(map[ledger.ItemID][]ledger.EventRecord, len(led.events))
		for id, events := range led.events {
			snap.events[id] = slices.Clone(events)
		}
	}
	if led.deps != nil {
		snap.deps = make(map[ledger.ItemID][]ledger.Dependency, len(led.deps))
		for id, deps := range led.deps {
			snap.deps[id] = slices.Clone(deps)
		}
	}
	if led.sizes != nil {
		snap.sizes = make(map[ledger.EventID]ledger.Size, len(led.sizes))
		for id, size := range led.sizes {
			snap.sizes[id] = size
		}
	}
	return snap
}

func sdAssertLedgerUnchanged(t *testing.T, led *fakeLedger, want sdLedgerSnapshot) {
	t.Helper()
	if got := sdLedgerState(led); !reflect.DeepEqual(got, want) {
		t.Errorf("ledger state changed during check:\n got %+v\nwant %+v", got, want)
	}
}

type sdExternalSnapshot struct {
	projects map[external.ProjectID]external.Project
	facts    map[external.ProjectID]external.Facts
}

func sdExternalState(ext *fakeExternal) sdExternalSnapshot {
	ext.mu.Lock()
	defer ext.mu.Unlock()
	var snap sdExternalSnapshot
	if ext.projects != nil {
		snap.projects = make(map[external.ProjectID]external.Project, len(ext.projects))
		for id, project := range ext.projects {
			snap.projects[id] = project
		}
	}
	if ext.facts != nil {
		snap.facts = make(map[external.ProjectID]external.Facts, len(ext.facts))
		for id, facts := range ext.facts {
			if facts.ReadAt != nil {
				readAt := make(map[external.Source]time.Time, len(facts.ReadAt))
				for source, at := range facts.ReadAt {
					readAt[source] = at
				}
				facts.ReadAt = readAt
			}
			facts.Issues = slices.Clone(facts.Issues)
			facts.Branches = slices.Clone(facts.Branches)
			facts.Worktrees = slices.Clone(facts.Worktrees)
			facts.PullRequests = slices.Clone(facts.PullRequests)
			snap.facts[id] = facts
		}
	}
	return snap
}

func sdAssertExternalUnchanged(t *testing.T, ext *fakeExternal, want sdExternalSnapshot) {
	t.Helper()
	if got := sdExternalState(ext); !reflect.DeepEqual(got, want) {
		t.Errorf("external state changed during check:\n got %+v\nwant %+v", got, want)
	}
	ext.mu.Lock()
	calls := slices.Clone(ext.calls)
	ext.mu.Unlock()
	for _, call := range calls {
		if call.Method == "Refresh" || call.Method == "Register" || call.Method == "AddClone" {
			t.Errorf("external write call during check: %+v", call)
		}
	}
}

// TestJudgeSizeDriftThresholds checks the ratio and minimum thresholds, the
// three size dimensions, basis formatting and factual text.
func TestJudgeSizeDriftThresholds(t *testing.T) {
	t.Parallel()

	reviewLines := func(total int) external.Lines {
		return external.Lines{Added: total}
	}

	t.Run("threshold boundaries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			advisory rules.Advisory
			plan     map[string]float64
			size     ledger.Size
			want     bool
		}{
			{
				name: "code at floor triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 100},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 500}},
				want: true,
			},
			{
				name: "code below floor no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 100},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 499}},
			},
			{
				name: "code equal to ratio product no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 250},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 500}},
			},
			{
				name: "code above ratio product and floor triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 249},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 500}},
				want: true,
			},
			{
				name: "zero plan at floor triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 0},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 500}},
				want: true,
			},
			{
				name: "zero plan below floor no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-code-lines": 0},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 499}},
			},
			{
				name: "review at floor across categories triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-review-lines": 100},
				size: ledger.Size{
					State:     ledger.SizeReady,
					Test:      external.Lines{Added: 600, Deleted: 100},
					Docs:      external.Lines{Added: 200, Deleted: 50},
					Generated: external.Lines{Added: 50},
				},
				want: true,
			},
			{
				name: "review below floor no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-review-lines": 100},
				size: ledger.Size{
					State: ledger.SizeReady,
					Test:  external.Lines{Added: 600, Deleted: 100},
					Docs:  external.Lines{Added: 200, Deleted: 50},
				},
			},
			{
				name: "review equal to ratio product no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-review-lines": 500},
				size: ledger.Size{State: ledger.SizeReady, Test: reviewLines(1000)},
			},
			{
				name: "review above ratio product and floor triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-review-lines": 499},
				size: ledger.Size{State: ledger.SizeReady, Test: reviewLines(1000)},
				want: true,
			},
			{
				name: "files at floor across categories triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-files": 1},
				size: ledger.Size{
					State:     ledger.SizeReady,
					Code:      external.Lines{Files: 1},
					Test:      external.Lines{Files: 2},
					Docs:      external.Lines{Files: 3},
					Generated: external.Lines{Files: 4},
				},
				want: true,
			},
			{
				name: "files below floor no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-files": 1},
				size: ledger.Size{
					State:     ledger.SizeReady,
					Code:      external.Lines{Files: 1},
					Test:      external.Lines{Files: 2},
					Docs:      external.Lines{Files: 3},
					Generated: external.Lines{Files: 3},
				},
			},
			{
				name: "files equal to ratio product no", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-files": 5},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Files: 10}},
			},
			{
				name: "files above ratio product and floor triggers", advisory: advSizeDriftDefault,
				plan: map[string]float64{"plan-files": 4},
				size: ledger.Size{State: ledger.SizeReady, Code: external.Lines{Files: 10}},
				want: true,
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit, _, _ := sdThresholdFixture(t, tc.advisory, tc.plan, tc.size)
				j := advJudge(f)
				if got := advCountKind(j, KindSizeDrift); got != 1 && tc.want || got != 0 && !tc.want {
					t.Fatalf("candidates = %d, want triggered=%v; judgement = %+v", got, tc.want, j)
				}
				if tc.want {
					advCandidateByKey(t, j, KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
				}
				if len(j.Frozen) != 0 {
					t.Errorf("Frozen = %+v, want none", j.Frozen)
				}
			})
		}
	})

	t.Run("multiple dimensions one candidate with exact basis and text", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		dispatch := f.record(unit, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: sdPlanMetrics(200, 500, 12),
		})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submitted, ledger.Size{
			State:     ledger.SizeReady,
			Code:      external.Lines{Added: 500, Deleted: 227, Files: 8},
			Test:      external.Lines{Added: 800, Deleted: 200, Files: 10},
			Docs:      external.Lines{Added: 300, Deleted: 100, Files: 8},
			Generated: external.Lines{Added: 100, Files: 8},
		})

		j := advJudge(f)
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want one candidate and no frozen", j)
		}
		cand := j.Found[0]
		if cand.Kind != KindSizeDrift || cand.Key != "item/"+fmt.Sprint(unit)+"/size-drift" ||
			cand.Project != 1 || cand.Item != unit ||
			!slices.Equal(cand.Tell, []rules.Role{rules.RoleOwner}) ||
			len(cand.Sources) != 0 || len(cand.Tips) != 0 || cand.Grace || !cand.GraceFrom.IsZero() {
			t.Errorf("candidate = %+v, want unit-scoped size-drift owner advisory without sources or grace", cand)
		}
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:200:727;review:500:1500;files:12:34"
		if cand.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
		}
		for _, want := range []string{
			"Unit " + fmt.Sprint(unit) + " (example/app#44 Export to CSV)",
			"plan estimated 200 code lines, submitted changed 727",
			"plan estimated 500 review lines, submitted changed 1500",
			"plan estimated 12 files, submitted changed 34",
			"thresholds: ratio 2, min-code-lines 500, min-review-lines 1000, min-files 10",
			"(plan event " + fmt.Sprint(dispatch) + ", submitted event " + fmt.Sprint(submitted) + ")",
		} {
			if !strings.Contains(cand.Text, want) {
				t.Errorf("Text = %q, want %q", cand.Text, want)
			}
		}
		for _, forbidden := range []string{"should", "split", "session", "owner"} {
			if strings.Contains(cand.Text, forbidden) {
				t.Errorf("Text = %q, must not contain %q", cand.Text, forbidden)
			}
		}
	})

	t.Run("fractional plan formatting", func(t *testing.T) {
		t.Parallel()
		f, unit, dispatch, submitted := sdThresholdFixture(t, advSizeDriftDefault,
			map[string]float64{"plan-code-lines": 250.5},
			ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 550}})
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:250.5:550"
		if cand.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
		}
		if !strings.Contains(cand.Text, "plan estimated 250.5 code lines, submitted changed 550") {
			t.Errorf("Text = %q, want fractional plan value", cand.Text)
		}
	})

	t.Run("threshold changes do not change basis", func(t *testing.T) {
		t.Parallel()
		f, unit, dispatch, submitted := sdThresholdFixture(t, advSizeDriftDefault,
			map[string]float64{"plan-code-lines": 100},
			ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 600}})
		first := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		f.in.Rules.Advisories[0].Ratio = 3
		f.in.Rules.Advisories[0].MinCodeLines = 600
		f.in.Rules.Advisories[0].MinReviewLines = 50
		f.in.Rules.Advisories[0].MinFiles = 1
		second := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:100:600"
		if first.Basis != wantBasis || second.Basis != wantBasis {
			t.Errorf("Basis changed with thresholds: before %q after %q, want %q", first.Basis, second.Basis, wantBasis)
		}
		if first.Text == second.Text {
			t.Errorf("Text did not reflect threshold change: %q", first.Text)
		}
		for _, want := range []string{"ratio 3", "min-code-lines 600", "min-review-lines 50", "min-files 1"} {
			if !strings.Contains(second.Text, want) {
				t.Errorf("Text = %q, want %q", second.Text, want)
			}
		}
	})
}

// TestJudgeSizeDriftPlanAnchor checks plan anchor selection, submitted event
// selection and excluded items.
func TestJudgeSizeDriftPlanAnchor(t *testing.T) {
	t.Parallel()
	ready := func(code, review, files int) ledger.Size {
		return ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: code, Files: files},
			Test:  external.Lines{Added: review},
		}
	}

	t.Run("latest plan and submitted after reopened", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Restarted unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(9000, 9000, 90)})
		oldSubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, oldSubmit, ready(9999, 9999, 99))
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		anchor := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(200, 500, 12)})
		earlier := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, earlier, ready(2000, 0, 0))
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submitted, ledger.Size{
			State:     ledger.SizeReady,
			Code:      external.Lines{Added: 400, Deleted: 100, Files: 8},
			Test:      external.Lines{Added: 800, Deleted: 200, Files: 10},
			Docs:      external.Lines{Added: 300, Deleted: 100, Files: 8},
			Generated: external.Lines{Added: 100, Files: 8},
		})

		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		wantBasis := "plan:" + fmt.Sprint(anchor) + ";submitted:" + fmt.Sprint(submitted) + ";code:200:500;review:500:1500;files:12:34"
		if cand.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
		}
	})

	t.Run("anchor only uses events after latest reopened", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Old anchor")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submitted, ready(600, 0, 0))
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 0 {
			t.Errorf("reopened unit without new anchor produced %d candidates, want 0", got)
		}
	})

	t.Run("replanned clears until new submission", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Replanned unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		oldSubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, oldSubmit, ready(600, 0, 0))
		replan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: map[string]float64{"plan-code-lines": 200}})
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 0 {
			t.Fatalf("replanned without new submission produced %d candidates, want 0", got)
		}
		newSubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, newSubmit, ready(900, 0, 0))
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		wantBasis := "plan:" + fmt.Sprint(replan) + ";submitted:" + fmt.Sprint(newSubmit) + ";code:200:900"
		if cand.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
		}
	})

	t.Run("latest submission replaces evidence", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Resubmitted unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, first, ready(600, 0, 0))
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, second, ready(300, 0, 0))
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 0 {
			t.Fatalf("latest small submission produced %d candidates, want 0", got)
		}
		sdSetSize(f, second, ready(800, 0, 0))
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		if !strings.Contains(cand.Basis, "submitted:"+fmt.Sprint(second)) || strings.Contains(cand.Basis, "submitted:"+fmt.Sprint(first)) {
			t.Errorf("Basis = %q, want latest submission %d", cand.Basis, second)
		}
	})

	t.Run("landed is never used and ended items produce no candidate", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Landed event")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		f.nextEvent++
		landed := f.nextEvent
		f.in.Events[unit] = append(f.in.Events[unit], ledger.EventRecord{
			ID: landed, Item: unit, Event: ledger.EventLanded, At: f.in.Now,
		})
		sdSetSize(f, landed, ready(900, 0, 0))
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 0 {
			t.Fatalf("landed event produced %d candidates, want 0", got)
		}
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submitted, ready(900, 0, 0))
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		if !strings.Contains(cand.Basis, "submitted:"+fmt.Sprint(submitted)) || strings.Contains(cand.Basis, "submitted:"+fmt.Sprint(landed)) {
			t.Errorf("Basis = %q, want submitted event %d, not landed event %d", cand.Basis, submitted, landed)
		}

		ended := f.item(ledger.KindUnit, 0, 0, "Ended unit")
		f.record(ended, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		endedSubmit := f.record(ended, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, endedSubmit, ready(900, 0, 0))
		f.record(ended, ledger.EventRecord{Event: ledger.EventLanded})
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 1 {
			t.Errorf("ended unit and unfinished unit produced %d candidates, want only unfinished one", got)
		}
	})

	t.Run("only unfinished units are checked", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		task := f.item(ledger.KindTask, 0, 0, "Task")
		f.record(task, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		taskSubmit := f.record(task, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, taskSubmit, ready(900, 0, 0))
		unit := f.item(ledger.KindUnit, 0, 0, "Parent unit")
		work := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(work, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: sdPlanMetrics(100, 0, 0)})
		workSubmit := f.record(work, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, workSubmit, ready(900, 0, 0))
		if got := advCountKind(advJudge(f), KindSizeDrift); got != 0 {
			t.Errorf("task and work item produced %d candidates, want 0", got)
		}
	})

	t.Run("missing plan dimensions are skipped", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = advisoryRules(advSizeDriftDefault)
		unit := f.item(ledger.KindUnit, 0, 0, "Old plan")
		dispatch := f.record(unit, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"plan-code-lines": 200, "plan-files": 12},
		})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submitted, ready(727, 5000, 34))
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:200:727;files:12:34"
		if cand.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
		}
		if strings.Contains(cand.Text, "review lines") {
			t.Errorf("Text = %q, want no review dimension", cand.Text)
		}

		reviewOnly := newJudgeFixture(judgeSharedNow())
		reviewOnly.in.Rules = advisoryRules(advSizeDriftDefault)
		reviewUnit := reviewOnly.item(ledger.KindUnit, 0, 0, "Review plan")
		reviewDispatch := reviewOnly.record(reviewUnit, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"plan-review-lines": 200},
		})
		reviewSubmit := reviewOnly.record(reviewUnit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(reviewOnly, reviewSubmit, ready(5000, 1500, 100))
		reviewCand := advCandidateByKey(t, advJudge(reviewOnly), KindSizeDrift, "item/"+fmt.Sprint(reviewUnit)+"/size-drift")
		wantReviewBasis := "plan:" + fmt.Sprint(reviewDispatch) + ";submitted:" + fmt.Sprint(reviewSubmit) + ";review:200:1500"
		if reviewCand.Basis != wantReviewBasis {
			t.Errorf("Basis = %q, want %q", reviewCand.Basis, wantReviewBasis)
		}
		if strings.Contains(reviewCand.Text, "code lines") || strings.Contains(reviewCand.Text, "files,") {
			t.Errorf("Text = %q, want only review dimension", reviewCand.Text)
		}

		noMetrics := newJudgeFixture(judgeSharedNow())
		noMetrics.in.Rules = advisoryRules(advSizeDriftDefault)
		noMetricsUnit := noMetrics.item(ledger.KindUnit, 0, 0, "No metrics")
		noMetrics.record(noMetricsUnit, ledger.EventRecord{Event: ledger.EventDispatched})
		noMetricsSubmit := noMetrics.record(noMetricsUnit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(noMetrics, noMetricsSubmit, ready(9000, 9000, 90))
		if j := advJudge(noMetrics); len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Errorf("anchor without plan metrics judgement = %+v, want none", j)
		}
	})
}

// TestJudgeSizeDriftLifecycle checks pending freezing, absent conditions,
// rules freezing and the advisory row lifecycle.
func TestJudgeSizeDriftLifecycle(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	newCandidate := func(t *testing.T) (*judgeFixture, ledger.ItemID, candidate) {
		t.Helper()
		f, unit, _, _ := sdThresholdFixture(t, advSizeDriftDefault,
			map[string]float64{"plan-code-lines": 100},
			ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 600}})
		cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		return f, unit, cand
	}
	raisedRow := func(t *testing.T, unit ledger.ItemID, cand candidate, at time.Time) anomalyRow {
		t.Helper()
		raised := at
		return anomalyRow{
			ID: 1, ProjectID: 1, Kind: KindSizeDrift, Key: cand.Key,
			ItemID: itemIDPointer(unit), Since: at, Text: cand.Text,
			Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, cand.Basis), RaisedAt: &raised,
		}
	}

	t.Run("dismissed same basis stays and threshold change keeps basis", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		row := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("actions = %+v, want keep", actions)
		}

		f.in.Rules.Advisories[0].Ratio = 3
		f.in.Rules.Advisories[0].MinCodeLines = 600
		after := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
		if after.Basis != cand.Basis {
			t.Fatalf("Basis changed with thresholds: %q -> %q", cand.Basis, after.Basis)
		}
		actions, err = compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{after}},
		})
		if err != nil {
			t.Fatalf("compareList after threshold change: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("actions after threshold change = %+v, want keep", actions)
		}
	})

	t.Run("new submission changes basis and re-raises", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		row := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		submit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submit, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 700}})
		changed := advCandidateByKey(t, advJudge(f), KindSizeDrift, cand.Key)
		if changed.Basis == cand.Basis {
			t.Fatalf("Basis did not change for new submission: %q", changed.Basis)
		}
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{changed}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise ||
			actions[1].Candidate.Basis != changed.Basis {
			t.Fatalf("actions = %+v, want clear then create raise", actions)
		}
	})

	t.Run("new plan and new submission change basis", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		row := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		replan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: map[string]float64{"plan-code-lines": 150}})
		submit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submit, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 800}})
		changed := advCandidateByKey(t, advJudge(f), KindSizeDrift, cand.Key)
		wantBasis := "plan:" + fmt.Sprint(replan) + ";submitted:" + fmt.Sprint(submit) + ";code:150:800"
		if changed.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", changed.Basis, wantBasis)
		}
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{changed}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise {
			t.Fatalf("actions = %+v, want clear then create raise", actions)
		}
	})

	t.Run("pending freezes same key only", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		submitted := ledger.EventID(0)
		for _, ev := range f.in.Events[unit] {
			if ev.Event == ledger.EventSubmitted {
				submitted = ev.ID
			}
		}
		sdSetSize(f, submitted, ledger.Size{State: ledger.SizePending})
		j := advJudge(f)
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none while pending", j.Found)
		}
		wantFrozen := []candidateKey{{Kind: KindSizeDrift, Key: cand.Key}}
		if !reflect.DeepEqual(j.Frozen, wantFrozen) {
			t.Fatalf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
		}
		row := raisedRow(t, unit, cand, now.Add(-time.Hour))
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList active row: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("active row actions = %+v, want keep while pending", actions)
		}
		dismissed := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		actions, err = compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{dismissed}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList dismissed row: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("dismissed row actions = %+v, want keep while pending", actions)
		}

		second := f.item(ledger.KindUnit, 0, 0, "Second unit")
		f.record(second, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-code-lines": 100}})
		secondSubmit := f.record(second, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, secondSubmit, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 600}})
		shared := advJudge(f)
		if len(shared.Found) != 1 || shared.Found[0].Item != second {
			t.Fatalf("Found = %+v, want only the second unit", shared.Found)
		}
		if !reflect.DeepEqual(shared.Frozen, wantFrozen) {
			t.Errorf("Frozen = %+v, want only %+v", shared.Frozen, wantFrozen)
		}
	})

	t.Run("unavailable no-commits and missing sizes clear", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			size *ledger.Size
		}{
			{name: "unavailable", size: &ledger.Size{State: ledger.SizeUnavailable}},
			{name: "no-commits", size: &ledger.Size{State: ledger.SizeNoCommits}},
			{name: "missing", size: nil},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit, cand := newCandidate(t)
				var submitted ledger.EventID
				for _, ev := range f.in.Events[unit] {
					if ev.Event == ledger.EventSubmitted {
						submitted = ev.ID
					}
				}
				if tc.size == nil {
					delete(f.in.Sizes, submitted)
				} else {
					sdSetSize(f, submitted, *tc.size)
				}
				j := advJudge(f)
				if len(j.Found) != 0 || len(j.Frozen) != 0 {
					t.Fatalf("judgement = %+v, want no candidates or frozen", j)
				}
				active := raisedRow(t, unit, cand, now.Add(-time.Hour))
				actions, err := compareList(listInput{
					Now: now, Project: 1, Rows: []anomalyRow{active}, Result: j,
				})
				if err != nil {
					t.Fatalf("compareList active: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listClear {
					t.Fatalf("active actions = %+v, want clear", actions)
				}
				dismissed := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
				actions, err = compareList(listInput{
					Now: now, Project: 1, Rows: []anomalyRow{dismissed}, Result: j,
				})
				if err != nil {
					t.Fatalf("compareList dismissed: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listClear {
					t.Fatalf("dismissed actions = %+v, want clear", actions)
				}
			})
		}
	})

	t.Run("condition gone clears and reappearance raises anew", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		active := raisedRow(t, unit, cand, now.Add(-time.Hour))
		dismissed := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		replan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: map[string]float64{"plan-code-lines": 100}})
		j := advJudge(f)
		if len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Fatalf("judgement after replan = %+v, want none", j)
		}
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{active, dismissed}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList gone: %v", err)
		}
		for _, action := range actions {
			if action.Action != listClear {
				t.Fatalf("actions = %+v, want clear", actions)
			}
		}
		submit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		sdSetSize(f, submit, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 700}})
		reappeared := advCandidateByKey(t, advJudge(f), KindSizeDrift, cand.Key)
		wantBasis := "plan:" + fmt.Sprint(replan) + ";submitted:" + fmt.Sprint(submit) + ";code:100:700"
		if reappeared.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", reappeared.Basis, wantBasis)
		}
		actions, err = compareList(listInput{
			Now: now, Project: 1, Result: judgement{Found: []candidate{reappeared}},
		})
		if err != nil {
			t.Fatalf("compareList reappear: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listCreateRaise || actions[0].Candidate.Basis != reappeared.Basis {
			t.Fatalf("reappear actions = %+v, want create raise", actions)
		}
	})

	t.Run("invalid rules freeze kind and valid rules without size-drift clear", func(t *testing.T) {
		t.Parallel()
		f, unit, cand := newCandidate(t)
		active := raisedRow(t, unit, cand, now.Add(-time.Hour))
		f.in.Rules = nil
		j := advJudge(f)
		if len(j.Found) != 0 || !slices.Contains(j.Frozen, candidateKey{Kind: KindSizeDrift}) {
			t.Fatalf("invalid rules judgement = %+v, want size-drift frozen", j)
		}
		actions, err := compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{active}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList frozen: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("frozen actions = %+v, want keep", actions)
		}
		dismissed := advDismissedRow(t, KindSizeDrift, cand.Key, cand.Basis, now)
		actions, err = compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{dismissed}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList frozen dismissed: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("frozen dismissed actions = %+v, want keep", actions)
		}

		f.in.Rules = &rules.Rules{}
		j = advJudge(f)
		if len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Fatalf("rules without size-drift judgement = %+v, want none", j)
		}
		actions, err = compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{active}, Result: j,
		})
		if err != nil {
			t.Fatalf("compareList without rule: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listClear {
			t.Fatalf("without rule actions = %+v, want clear", actions)
		}
	})
}

// TestJudgeSizeDriftRecipients checks candidate scoping and owner resolution
// and that judging and list actions leave ledger and external state untouched.
func TestJudgeSizeDriftRecipients(t *testing.T) {
	t.Parallel()
	f, unit, _, _ := sdThresholdFixture(t, advSizeDriftDefault,
		map[string]float64{"plan-code-lines": 100},
		ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 600}})
	inputItems := slices.Clone(f.in.Items)
	inputEvents := make(map[ledger.ItemID][]ledger.EventRecord, len(f.in.Events))
	for id, events := range f.in.Events {
		inputEvents[id] = slices.Clone(events)
	}
	inputDeps := make(map[ledger.ItemID][]ledger.Dependency, len(f.in.Deps))
	for id, deps := range f.in.Deps {
		inputDeps[id] = slices.Clone(deps)
	}
	inputSizes := make(map[ledger.EventID]ledger.Size, len(f.in.Sizes))
	for id, size := range f.in.Sizes {
		inputSizes[id] = size
	}

	cand := advCandidateByKey(t, advJudge(f), KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
	if cand.Item != unit || cand.Project != 1 || !slices.Equal(cand.Tell, []rules.Role{rules.RoleOwner}) {
		t.Fatalf("candidate = %+v, want unit %d owner advisory", cand, unit)
	}

	led := newFakeLedger()
	led.putItem(ledger.Item{ID: unit, Project: 1, Kind: ledger.KindUnit, Owner: 101})
	led.putItem(ledger.Item{ID: unit + 10, Project: 1, Kind: ledger.KindUnit, Owner: 102})
	led.putItem(ledger.Item{ID: unit + 20, Project: 2, Kind: ledger.KindUnit, Owner: 202})
	ext := newFakeExternal()
	s := newService(nil, ext, led, Options{})
	recips := func() []session.SessionID {
		got, err := s.recipients(nil, 1, cand.Item, cand.Tell)
		if err != nil {
			t.Fatalf("recipients: %v", err)
		}
		return got
	}
	if got := recips(); !slices.Equal(got, []session.SessionID{101}) {
		t.Errorf("recipients = %v, want [101]", got)
	}
	led.putItem(ledger.Item{ID: unit, Project: 1, Kind: ledger.KindUnit, Owner: 103})
	if got := recips(); !slices.Equal(got, []session.SessionID{103}) {
		t.Errorf("recipients after owner change = %v, want [103]", got)
	}
	tell, err := encodeTell(cand.Tell)
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	rowRecips, err := s.recipientsForRow(nil, anomalyRow{
		ProjectID: 1, Kind: KindSizeDrift, Key: cand.Key, ItemID: itemIDPointer(unit), Tell: tell,
	}, cand.Tell, nil, nil)
	if err != nil {
		t.Fatalf("recipientsForRow: %v", err)
	}
	if !slices.Equal(rowRecips, []session.SessionID{103}) {
		t.Errorf("row recipients = %v, want [103]", rowRecips)
	}
	led.mu.Lock()
	decisionCalls := led.decisionCalls
	calls := slices.Clone(led.calls)
	led.mu.Unlock()
	if decisionCalls != 0 {
		t.Errorf("decision calls = %d, want 0", decisionCalls)
	}
	for _, call := range calls {
		if call.Method != "Get" {
			t.Errorf("ledger call = %s, want only Get", call.Method)
		}
	}
	ext.mu.Lock()
	extCalls := len(ext.calls)
	ext.mu.Unlock()
	if extCalls != 0 {
		t.Errorf("external calls = %d, want 0", extCalls)
	}

	// Judging and comparing the list neither mutate the snapshot nor allocate notices.
	_ = advJudge(f)
	actions, err := compareList(listInput{
		Now: f.in.Now, Project: 1, Result: judgement{Found: []candidate{cand}},
	})
	if err != nil {
		t.Fatalf("compareList: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listCreateRaise {
		t.Fatalf("actions = %+v, want create raise", actions)
	}
	if !reflect.DeepEqual(f.in.Items, inputItems) || !reflect.DeepEqual(f.in.Events, inputEvents) ||
		!reflect.DeepEqual(f.in.Deps, inputDeps) || !reflect.DeepEqual(f.in.Sizes, inputSizes) {
		t.Errorf("judge input changed during judging")
	}
}

// TestJudgeSizeDriftReadOnly checks that raising, dismissing, clearing and
// re-raising size-drift never changes ledger items, events, dependencies, plans
// or external state.
func TestJudgeSizeDriftReadOnly(t *testing.T) {
	t.Parallel()
	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Parent task",
		Owner: 301, Status: ledger.EventCompleted, StatusAt: now.Add(-4 * time.Hour),
		Ended: true, EndedAt: now.Add(-4 * time.Hour),
	})
	f.led.putEvents(20, ledger.EventRecord{
		ID: 9, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-4 * time.Hour),
	})
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV",
		Owner: 101, Status: ledger.EventSubmitted, StatusAt: now.Add(-time.Hour), StepStartedAt: now.Add(-time.Hour),
	})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
		ledger.EventRecord{ID: 11, Item: 10, Event: ledger.EventDispatched, ChangesStatus: true, At: now.Add(-2 * time.Hour), Metrics: sdPlanMetrics(200, 500, 12)},
		ledger.EventRecord{ID: 12, Item: 10, Event: ledger.EventSubmitted, ChangesStatus: true, At: now.Add(-time.Hour)},
	)
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Met: true})
	size := ledger.Size{
		State:     ledger.SizeReady,
		Code:      external.Lines{Added: 500, Deleted: 227, Files: 8},
		Test:      external.Lines{Added: 800, Deleted: 200, Files: 10},
		Docs:      external.Lines{Added: 300, Deleted: 100, Files: 8},
		Generated: external.Lines{Added: 100, Files: 8},
	}
	f.led.putSize(12, size)

	r := checkEmptyRules(t)
	r.Advisories = []rules.Advisory{advSizeDriftDefault}
	check := func(at time.Time, label string) {
		t.Helper()
		wantLedger := sdLedgerState(f.led)
		wantExt := sdExternalState(f.ext)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: at, Rules: r}); err != nil {
			t.Fatalf("%s: check: %v", label, err)
		}
		sdAssertLedgerUnchanged(t, f.led, wantLedger)
		sdAssertExternalUnchanged(t, f.ext, wantExt)
	}

	check(now, "raise")
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %+v, want one size-drift row", rows)
	}
	first := rows[0]
	if first.Kind != KindSizeDrift || first.Key != "item/10/size-drift" || first.ItemID == nil ||
		ledger.ItemID(*first.ItemID) != 10 || first.RaisedAt == nil || !first.RaisedAt.Equal(now) ||
		first.NotifiedAt == nil || !first.NotifiedAt.Equal(now) || first.ClearedAt != nil || first.DismissedAt != nil {
		t.Fatalf("raised row = %+v, want raised and notified size-drift anomaly for unit 10", first)
	}
	for _, want := range []string{
		"Unit 10 (example/app#44 Export to CSV)",
		"plan estimated 200 code lines, submitted changed 727",
		"plan estimated 500 review lines, submitted changed 1500",
		"plan estimated 12 files, submitted changed 34",
		"thresholds: ratio 2, min-code-lines 500, min-review-lines 1000, min-files 10",
		"(plan event 11, submitted event 12)",
	} {
		if !strings.Contains(first.Text, want) {
			t.Errorf("Text = %q, want %q", first.Text, want)
		}
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ItemID != 10 || notices[0].Event != notify.EventAnomaly {
		t.Fatalf("notices = %+v, want one anomaly notice for unit 10", notices)
	}
	if got := noticeRowRecipients(t, notices[0]); !slices.Equal(got, []session.SessionID{101}) {
		t.Errorf("notice recipients = %v, want [101]", got)
	}
	if f.led.decisionCalls != 0 {
		t.Errorf("decision calls = %d, want 0", f.led.decisionCalls)
	}

	result := f.db.Model(&anomalyRow{}).Where("id = ?", first.ID).Updates(map[string]any{
		"dismissed_at":    now.Add(time.Minute),
		"dismissed_basis": first.Basis,
		"dismiss_reason":  "accepted drift",
	})
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("dismiss row %d: err=%v rows=%d", first.ID, result.Error, result.RowsAffected)
	}
	check(now.Add(2*time.Minute), "dismissed")
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].DismissedAt == nil || rows[0].ClearedAt != nil ||
		rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) {
		t.Fatalf("rows after dismissal = %+v, want original dismissed row kept", rows)
	}
	if got := loadStandInNotices(t, f.db); len(got) != 1 {
		t.Errorf("notices after dismissal = %d, want 1", len(got))
	}

	clearEvents := slices.Clone(f.led.events[10])
	clearEvents = append(clearEvents, ledger.EventRecord{
		ID: 13, Item: 10, Event: ledger.EventReplanned, At: now.Add(3 * time.Minute),
		Metrics: sdPlanMetrics(200, 500, 12),
	})
	f.led.putEvents(10, clearEvents...)
	check(now.Add(3*time.Minute), "cleared")
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt == nil {
		t.Fatalf("rows after replan = %+v, want dismissed row cleared", rows)
	}
	if anomalies, currentErr := f.svc.Current(f.db, []external.ProjectID{1}, nil); currentErr != nil {
		t.Fatalf("Current: %v", currentErr)
	} else if len(anomalies) != 0 {
		t.Errorf("Current after clear = %+v, want none", anomalies)
	}
	if got := loadStandInNotices(t, f.db); len(got) != 1 {
		t.Errorf("notices after clear = %d, want 1", len(got))
	}

	reappearEvents := slices.Clone(f.led.events[10])
	reappearEvents = append(reappearEvents, ledger.EventRecord{
		ID: 14, Item: 10, Event: ledger.EventSubmitted, ChangesStatus: true, At: now.Add(4 * time.Minute),
	})
	f.led.putEvents(10, reappearEvents...)
	f.led.putSize(14, size)
	check(now.Add(4*time.Minute), "reappeared")
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 2 || rows[0].ID != first.ID || rows[0].ClearedAt == nil ||
		rows[1].ID == first.ID || rows[1].Kind != KindSizeDrift || rows[1].Key != "item/10/size-drift" ||
		rows[1].RaisedAt == nil || !rows[1].RaisedAt.Equal(now.Add(4*time.Minute)) || rows[1].ClearedAt != nil {
		t.Fatalf("rows after reappearance = %+v, want cleared old row and new raised row", rows)
	}
	notices = loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices after reappearance = %d, want 2", len(notices))
	}
	if got := noticeRowRecipients(t, notices[1]); !slices.Equal(got, []session.SessionID{101}) {
		t.Errorf("reappeared notice recipients = %v, want [101]", got)
	}
	if f.led.decisionCalls != 0 {
		t.Errorf("decision calls = %d, want 0", f.led.decisionCalls)
	}
}
