package reconcile

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func ljRules(limits ...rules.SizeLimit) *rules.Rules {
	return &rules.Rules{Limits: limits}
}

func ljPlanWorkItems(max int) rules.SizeLimit {
	return rules.SizeLimit{Limit: rules.LimitPlanWorkItems, Max: max}
}

func ljPlanCodeLines(max int) rules.SizeLimit {
	return rules.SizeLimit{Limit: rules.LimitPlanCodeLines, Max: max}
}

func ljSubmittedCodeLines(max int) rules.SizeLimit {
	return rules.SizeLimit{Limit: rules.LimitSubmittedCodeLines, Max: max}
}

func ljMetrics(name string, value float64) map[string]float64 {
	return map[string]float64{name: value}
}

func ljPutSize(f *judgeFixture, event ledger.EventID, size ledger.Size) {
	if f.in.Sizes == nil {
		f.in.Sizes = map[ledger.EventID]ledger.Size{}
	}
	f.in.Sizes[event] = size
}

func ljRemoveEvent(f *judgeFixture, item ledger.ItemID, event ledger.EventID) {
	evs := f.in.Events[item]
	kept := make([]ledger.EventRecord, 0, len(evs))
	for _, e := range evs {
		if e.ID != event {
			kept = append(kept, e)
		}
	}
	f.in.Events[item] = kept
}

func ljCandidate(t *testing.T, j judgement, key string) candidate {
	t.Helper()
	return jfFindCandidate(t, j, KindOverLimit, key)
}

func ljLimitKey(item ledger.ItemID, name string) string {
	return fmt.Sprintf("item/%d/limit/%s", item, name)
}

func ljCheckCandidateFields(t *testing.T, c candidate, project external.ProjectID, item ledger.ItemID) {
	t.Helper()
	if c.Project != project || c.Item != item {
		t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, project, item)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want owner", c.Tell)
	}
	if c.Basis != "" {
		t.Errorf("Basis = %q, want empty", c.Basis)
	}
	if len(c.Tips) != 0 || len(c.Sources) != 0 || c.Grace {
		t.Errorf("candidate fields = %+v, want no tips or sources and no grace", c)
	}
}

// TestJudgeLimitsExamplesAndFields checks the documented description texts,
// candidate fields and number formatting.
func TestJudgeLimitsExamplesAndFields(t *testing.T) {
	t.Parallel()

	t.Run("design examples", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7), ljSubmittedCodeLines(3000))

		f.nextItem = 14
		unit15 := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		dispatch := f.record(unit15, ledger.EventRecord{
			ID:      312,
			Event:   ledger.EventDispatched,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 10),
		})

		f.nextItem = 15
		unit16 := f.item(ledger.KindUnit, 0, 45, "Import from CSV")
		submitted := f.record(unit16, ledger.EventRecord{ID: 330, Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: 4000, Deleted: 200},
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want two candidates and no frozen kinds", j)
		}

		c15 := ljCandidate(t, j, ljLimitKey(unit15, rules.LimitPlanWorkItems))
		ljCheckCandidateFields(t, c15, f.in.Project.ID, unit15)
		want15 := "Unit 15 (example/app#44 Export to CSV): plan has 10 work items; limit 7 (dispatched, event 312)"
		if c15.Text != want15 {
			t.Errorf("Text = %q, want %q", c15.Text, want15)
		}
		if dispatch != 312 {
			t.Fatalf("dispatch event = %d, want 312", dispatch)
		}

		c16 := ljCandidate(t, j, ljLimitKey(unit16, rules.LimitSubmittedCodeLines))
		ljCheckCandidateFields(t, c16, f.in.Project.ID, unit16)
		want16 := "Unit 16 (example/app#45 Import from CSV): submission changed 4200 lines of code; limit 3000 (submitted, event 330)"
		if c16.Text != want16 {
			t.Errorf("Text = %q, want %q", c16.Text, want16)
		}
	})

	t.Run("plan code lines text and number format", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanCodeLines(3000))

		f.nextItem = 13
		unit := f.item(ledger.KindUnit, 0, 43, "Review limits")
		replanned := f.record(unit, ledger.EventRecord{
			ID:      320,
			Event:   ledger.EventReplanned,
			Metrics: ljMetrics(rules.LimitPlanCodeLines, 4200),
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanCodeLines))
		ljCheckCandidateFields(t, c, f.in.Project.ID, unit)
		want := fmt.Sprintf("Unit 14 (example/app#43 Review limits): plan estimates 4200 lines of code; limit 3000 (replanned, event %d)", replanned)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("fractional metric keeps decimal", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanCodeLines(4200))

		unit := f.item(ledger.KindUnit, 0, 43, "Review limits")
		dispatch := f.record(unit, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: ljMetrics(rules.LimitPlanCodeLines, 4200.5),
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanCodeLines))
		want := fmt.Sprintf("Unit %d (example/app#43 Review limits): plan estimates 4200.5 lines of code; limit 4200 (dispatched, event %d)", unit, dispatch)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})
}

// TestJudgeLimitsCombinations checks all three limits on one unit, multiple
// units, non-unit kinds and ended units.
func TestJudgeLimitsCombinations(t *testing.T) {
	t.Parallel()

	t.Run("three limits on one unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7), ljPlanCodeLines(3000), ljSubmittedCodeLines(3000))

		unit := f.item(ledger.KindUnit, 0, 15, "Large unit")
		dispatch := f.record(unit, ledger.EventRecord{
			Event: ledger.EventDispatched,
			Metrics: map[string]float64{
				rules.LimitPlanWorkItems: 10,
				rules.LimitPlanCodeLines: 4000,
			},
		})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: 3000, Deleted: 500},
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 3 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want three candidates and no frozen kinds", j)
		}
		wantKeys := []candidateKey{
			{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitPlanCodeLines)},
			{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitPlanWorkItems)},
			{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitSubmittedCodeLines)},
		}
		gotKeys := make([]candidateKey, len(j.Found))
		for i, c := range j.Found {
			gotKeys[i] = c.candidateKey
		}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Fatalf("Found keys = %+v, want %+v", gotKeys, wantKeys)
		}
		workItems := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanWorkItems))
		wantWorkItems := fmt.Sprintf("Unit %d (example/app#15 Large unit): plan has 10 work items; limit 7 (dispatched, event %d)", unit, dispatch)
		if workItems.Text != wantWorkItems {
			t.Errorf("plan-work-items Text = %q, want %q", workItems.Text, wantWorkItems)
		}
		codeLines := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanCodeLines))
		wantCodeLines := fmt.Sprintf("Unit %d (example/app#15 Large unit): plan estimates 4000 lines of code; limit 3000 (dispatched, event %d)", unit, dispatch)
		if codeLines.Text != wantCodeLines {
			t.Errorf("plan-code-lines Text = %q, want %q", codeLines.Text, wantCodeLines)
		}
		submittedLines := ljCandidate(t, j, ljLimitKey(unit, rules.LimitSubmittedCodeLines))
		wantSubmitted := fmt.Sprintf("Unit %d (example/app#15 Large unit): submission changed 3500 lines of code; limit 3000 (submitted, event %d)", unit, submitted)
		if submittedLines.Text != wantSubmitted {
			t.Errorf("submitted-code-lines Text = %q, want %q", submittedLines.Text, wantSubmitted)
		}
	})

	t.Run("multiple units", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7))

		first := f.item(ledger.KindUnit, 0, 21, "First unit")
		f.record(first, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 9)})
		second := f.item(ledger.KindUnit, 0, 22, "Second unit")
		f.record(second, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 8)})
		third := f.item(ledger.KindUnit, 0, 23, "Third unit")
		f.record(third, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 7)})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want two candidates and no frozen kinds", j)
		}
		ljCandidate(t, j, ljLimitKey(first, rules.LimitPlanWorkItems))
		ljCandidate(t, j, ljLimitKey(second, rules.LimitPlanWorkItems))
	})

	t.Run("tasks and work items are not checked", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7), ljPlanCodeLines(3000), ljSubmittedCodeLines(3000))

		task := f.item(ledger.KindTask, 0, 30, "Task")
		f.record(task, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 10)})
		unit := f.item(ledger.KindUnit, 0, 31, "Owning unit")
		workItem := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(workItem, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics(rules.LimitPlanCodeLines, 5000)})
		taskSubmitted := f.record(task, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, taskSubmitted, ledger.Size{State: ledger.SizePending})
		itemSubmitted := f.record(workItem, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, itemSubmitted, ledger.Size{State: ledger.SizePending})

		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
	})

	t.Run("ended unit has no candidates or freezes", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7), ljPlanCodeLines(3000), ljSubmittedCodeLines(3000))

		unit := f.item(ledger.KindUnit, 0, 32, "Withdrawn unit")
		f.record(unit, ledger.EventRecord{
			Event: ledger.EventDispatched,
			Metrics: map[string]float64{
				rules.LimitPlanWorkItems: 10,
				rules.LimitPlanCodeLines: 5000,
			},
		})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{State: ledger.SizePending})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})

		it, ok := f.itemByID(unit)
		if !ok || !it.Ended {
			t.Fatalf("unit %d ended = %v, want ended", unit, it.Ended)
		}
		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeLimitsPlanSources checks source event selection, fallback, deletion
// and corrections for plan-work-items and plan-code-lines.
func TestJudgeLimitsPlanSources(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		limit string
	}{
		{name: "plan-work-items", limit: rules.LimitPlanWorkItems},
		{name: "plan-code-lines", limit: rules.LimitPlanCodeLines},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			limitRule := rules.SizeLimit{Limit: tc.limit, Max: 7}

			t.Run("last event with the number", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 10)})
				replanned := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics(tc.limit, 12)})

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				c := ljCandidate(t, j, ljLimitKey(unit, tc.limit))
				desc := fmt.Sprintf("Unit %d (example/app#40 Unit)", unit)
				actual := "12"
				noun := "work items"
				verb := "plan has"
				if tc.limit == rules.LimitPlanCodeLines {
					actual = "12"
					noun = "lines of code"
					verb = "plan estimates"
				}
				want := fmt.Sprintf("%s: %s %s %s; limit 7 (replanned, event %d)", desc, verb, actual, noun, replanned)
				if c.Text != want {
					t.Errorf("Text = %q, want %q", c.Text, want)
				}
			})

			t.Run("latest within limit wins", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 10)})
				f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics(tc.limit, 6)})

				jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
			})

			t.Run("later event without the number falls back", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				dispatched := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 10)})
				f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics("other-metric", 99)})
				f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				c := ljCandidate(t, j, ljLimitKey(unit, tc.limit))
				desc := fmt.Sprintf("Unit %d (example/app#40 Unit)", unit)
				actual := "10"
				noun := "work items"
				verb := "plan has"
				if tc.limit == rules.LimitPlanCodeLines {
					noun = "lines of code"
					verb = "plan estimates"
				}
				want := fmt.Sprintf("%s: %s %s %s; limit 7 (dispatched, event %d)", desc, verb, actual, noun, dispatched)
				if c.Text != want {
					t.Errorf("Text = %q, want %q", c.Text, want)
				}
			})

			t.Run("later non-plan event with a higher number is ignored", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				dispatched := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 9)})
				f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Metrics: ljMetrics(tc.limit, 12)})
				f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Metrics: ljMetrics(tc.limit, 15)})

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				c := ljCandidate(t, j, ljLimitKey(unit, tc.limit))
				desc := fmt.Sprintf("Unit %d (example/app#40 Unit)", unit)
				noun := "work items"
				verb := "plan has"
				if tc.limit == rules.LimitPlanCodeLines {
					noun = "lines of code"
					verb = "plan estimates"
				}
				want := fmt.Sprintf("%s: %s 9 %s; limit 7 (dispatched, event %d)", desc, verb, noun, dispatched)
				if c.Text != want {
					t.Errorf("Text = %q, want %q", c.Text, want)
				}
			})

			t.Run("deleted event does not participate", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				dispatched := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 10)})
				replanned := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics(tc.limit, 12)})
				ljRemoveEvent(f, unit, replanned)

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				c := ljCandidate(t, j, ljLimitKey(unit, tc.limit))
				desc := fmt.Sprintf("Unit %d (example/app#40 Unit)", unit)
				noun := "work items"
				verb := "plan has"
				if tc.limit == rules.LimitPlanCodeLines {
					noun = "lines of code"
					verb = "plan estimates"
				}
				want := fmt.Sprintf("%s: %s 10 %s; limit 7 (dispatched, event %d)", desc, verb, noun, dispatched)
				if c.Text != want {
					t.Errorf("Text = %q, want %q", c.Text, want)
				}
			})

			t.Run("corrected value takes effect", func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(limitRule)
				unit := f.item(ledger.KindUnit, 0, 40, "Unit")
				f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(tc.limit, 10)})
				replanned := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Metrics: ljMetrics(tc.limit, 12)})
				for i := range f.in.Events[unit] {
					if f.in.Events[unit][i].ID == replanned {
						f.in.Events[unit][i].Metrics[tc.limit] = 8
					}
				}

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				c := ljCandidate(t, j, ljLimitKey(unit, tc.limit))
				desc := fmt.Sprintf("Unit %d (example/app#40 Unit)", unit)
				noun := "work items"
				verb := "plan has"
				if tc.limit == rules.LimitPlanCodeLines {
					noun = "lines of code"
					verb = "plan estimates"
				}
				want := fmt.Sprintf("%s: %s 8 %s; limit 7 (replanned, event %d)", desc, verb, noun, replanned)
				if c.Text != want {
					t.Errorf("Text = %q, want %q", c.Text, want)
				}

				for i := range f.in.Events[unit] {
					if f.in.Events[unit][i].ID == replanned {
						f.in.Events[unit][i].Metrics[tc.limit] = 6
					}
				}
				jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
			})
		})
	}
}

// TestJudgeLimitsSubmitted checks submitted-code-lines across size states.
func TestJudgeLimitsSubmitted(t *testing.T) {
	t.Parallel()

	t.Run("ready at limit is not over", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
		unit := f.item(ledger.KindUnit, 0, 50, "Unit")
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: 1000, Deleted: 2000},
		})

		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
	})

	t.Run("ready one over counts code only", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
		unit := f.item(ledger.KindUnit, 0, 50, "Unit")
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: 1001, Deleted: 2000},
			Test:  external.Lines{Added: 5000, Deleted: 0},
			Docs:  external.Lines{Added: 5000, Deleted: 0},
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitSubmittedCodeLines))
		ljCheckCandidateFields(t, c, f.in.Project.ID, unit)
		want := fmt.Sprintf("Unit %d (example/app#50 Unit): submission changed 3001 lines of code; limit 3000 (submitted, event %d)", unit, submitted)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("pending and empty state freeze the limit", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			size  ledger.Size
			store bool
		}{
			{name: "pending", size: ledger.Size{State: ledger.SizePending}, store: true},
			{name: "empty state", size: ledger.Size{}, store: true},
			{name: "missing size row", store: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
				unit := f.item(ledger.KindUnit, 0, 51, "Pending unit")
				submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
				if tc.store {
					ljPutSize(f, submitted, tc.size)
				}

				j := judgeLimits(f.in, newJudgeIndex(f.in))
				if len(j.Found) != 0 {
					t.Fatalf("Found = %+v, want none", j.Found)
				}
				want := []candidateKey{{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitSubmittedCodeLines)}}
				if !reflect.DeepEqual(j.Frozen, want) {
					t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
				}
			})
		}
	})

	t.Run("unavailable and no commits produce nothing", func(t *testing.T) {
		t.Parallel()
		for _, state := range []ledger.SizeState{ledger.SizeUnavailable, ledger.SizeNoCommits} {
			t.Run(string(state), func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
				unit := f.item(ledger.KindUnit, 0, 52, "Unit")
				submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
				ljPutSize(f, submitted, ledger.Size{State: state, Code: external.Lines{Added: 3500, Deleted: 200}})

				jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
			})
		}
	})

	t.Run("pending on one unit does not freeze another", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
		pendingUnit := f.item(ledger.KindUnit, 0, 53, "Pending unit")
		pendingSubmitted := f.record(pendingUnit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, pendingSubmitted, ledger.Size{State: ledger.SizePending})
		readyUnit := f.item(ledger.KindUnit, 0, 54, "Ready unit")
		readySubmitted := f.record(readyUnit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, readySubmitted, ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: 100, Deleted: 100},
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none", j.Found)
		}
		want := []candidateKey{{Kind: KindOverLimit, Key: ljLimitKey(pendingUnit, rules.LimitSubmittedCodeLines)}}
		if !reflect.DeepEqual(j.Frozen, want) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
		}
	})

	t.Run("latest submitted event is used", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
		unit := f.item(ledger.KindUnit, 0, 55, "Unit")
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, first, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 4000, Deleted: 0}})
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, second, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 1000, Deleted: 0}})

		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
	})

	t.Run("deleted latest submitted falls back", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
		unit := f.item(ledger.KindUnit, 0, 56, "Unit")
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, first, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 4000, Deleted: 0}})
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, second, ledger.Size{State: ledger.SizePending})
		ljRemoveEvent(f, unit, second)

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitSubmittedCodeLines))
		want := fmt.Sprintf("Unit %d (example/app#56 Unit): submission changed 4000 lines of code; limit 3000 (submitted, event %d)", unit, first)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})
}

// TestJudgeLimitsBaseline checks event ID filtering against LimitsBaseline and
// ledger order for backfilled events.
func TestJudgeLimitsBaseline(t *testing.T) {
	t.Parallel()

	t.Run("events at or below baseline are not checked", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7), ljSubmittedCodeLines(3000))
		unit := f.item(ledger.KindUnit, 0, 60, "Unit")
		dispatched := f.record(unit, ledger.EventRecord{
			ID:      10,
			Event:   ledger.EventDispatched,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 10),
		})
		submitted := f.record(unit, ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{State: ledger.SizePending})

		f.in.LimitsBaseline = dispatched
		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none at the dispatched baseline", j.Found)
		}
		wantFrozen := []candidateKey{{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitSubmittedCodeLines)}}
		if !reflect.DeepEqual(j.Frozen, wantFrozen) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
		}

		f.in.LimitsBaseline = submitted
		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))

		f.in.LimitsBaseline = dispatched - 1
		j = judgeLimits(f.in, newJudgeIndex(f.in))
		ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanWorkItems))
		if !reflect.DeepEqual(j.Frozen, wantFrozen) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
		}
	})

	t.Run("baseline filters before ledger order", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7))
		f.in.LimitsBaseline = 100
		unit := f.item(ledger.KindUnit, 0, 61, "Unit")
		f.record(unit, ledger.EventRecord{
			ID:      300,
			Event:   ledger.EventDispatched,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 10),
		})
		f.record(unit, ledger.EventRecord{
			ID:      100,
			Event:   ledger.EventReplanned,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 5),
		})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanWorkItems))
		want := fmt.Sprintf("Unit %d (example/app#61 Unit): plan has 10 work items; limit 7 (dispatched, event 300)", unit)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("backfilled larger id follows ledger order", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7))
		f.in.LimitsBaseline = 100
		unit := f.item(ledger.KindUnit, 0, 62, "Unit")
		backfilled := f.record(unit, ledger.EventRecord{
			ID:      500,
			Event:   ledger.EventReplanned,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 10),
		})
		f.record(unit, ledger.EventRecord{
			ID:      300,
			Event:   ledger.EventDispatched,
			Metrics: ljMetrics(rules.LimitPlanWorkItems, 6),
		})

		jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))

		f.in.LimitsBaseline = 400
		j := judgeLimits(f.in, newJudgeIndex(f.in))
		c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitPlanWorkItems))
		want := fmt.Sprintf("Unit %d (example/app#62 Unit): plan has 10 work items; limit 7 (replanned, event %d)", unit, backfilled)
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("submitted backfill follows ledger order", func(t *testing.T) {
		t.Parallel()

		t.Run("ready event at ledger end is used", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(judgeSharedNow())
			f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
			f.in.LimitsBaseline = 100
			unit := f.item(ledger.KindUnit, 0, 63, "Unit")
			backfilled := f.record(unit, ledger.EventRecord{ID: 500, Event: ledger.EventSubmitted})
			ljPutSize(f, backfilled, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 5000, Deleted: 0}})
			last := f.record(unit, ledger.EventRecord{ID: 300, Event: ledger.EventSubmitted})
			ljPutSize(f, last, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 1000, Deleted: 0}})

			jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))

			f.in.LimitsBaseline = 400
			j := judgeLimits(f.in, newJudgeIndex(f.in))
			c := ljCandidate(t, j, ljLimitKey(unit, rules.LimitSubmittedCodeLines))
			want := fmt.Sprintf("Unit %d (example/app#63 Unit): submission changed 5000 lines of code; limit 3000 (submitted, event %d)", unit, backfilled)
			if c.Text != want {
				t.Errorf("Text = %q, want %q", c.Text, want)
			}
		})

		t.Run("pending event at ledger end freezes", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(judgeSharedNow())
			f.in.Rules = ljRules(ljSubmittedCodeLines(3000))
			f.in.LimitsBaseline = 100
			unit := f.item(ledger.KindUnit, 0, 64, "Pending unit")
			backfilled := f.record(unit, ledger.EventRecord{ID: 500, Event: ledger.EventSubmitted})
			ljPutSize(f, backfilled, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 5000, Deleted: 0}})
			last := f.record(unit, ledger.EventRecord{ID: 300, Event: ledger.EventSubmitted})
			ljPutSize(f, last, ledger.Size{State: ledger.SizePending})

			j := judgeLimits(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 0 {
				t.Fatalf("Found = %+v, want none", j.Found)
			}
			want := []candidateKey{{Kind: KindOverLimit, Key: ljLimitKey(unit, rules.LimitSubmittedCodeLines)}}
			if !reflect.DeepEqual(j.Frozen, want) {
				t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
			}
		})
	})
}

// TestJudgeLimitsRulesAndFreeze checks nil and empty limit rules, whole-kind
// freezing and selective configuration.
func TestJudgeLimitsRulesAndFreeze(t *testing.T) {
	t.Parallel()

	t.Run("rules nil freezes the whole kind", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = nil
		unit := f.item(ledger.KindUnit, 0, 70, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 10)})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{State: ledger.SizePending})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none", j.Found)
		}
		want := []candidateKey{{Kind: KindOverLimit}}
		if !reflect.DeepEqual(j.Frozen, want) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
		}

		flow := judgeFlow(f.in)
		if !slices.Contains(flow.Frozen, candidateKey{Kind: KindOverLimit}) {
			t.Errorf("judgeFlow Frozen = %+v, want whole over-limit kind", flow.Frozen)
		}
	})

	t.Run("nil and empty limits produce nothing", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "nil limits", rules: &rules.Rules{}},
			{name: "empty limits", rules: &rules.Rules{Limits: []rules.SizeLimit{}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(judgeSharedNow())
				f.in.Rules = tc.rules
				unit := f.item(ledger.KindUnit, 0, 71, "Unit")
				f.record(unit, ledger.EventRecord{
					Event: ledger.EventDispatched,
					Metrics: map[string]float64{
						rules.LimitPlanWorkItems: 10,
						rules.LimitPlanCodeLines: 5000,
					},
				})
				submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
				ljPutSize(f, submitted, ledger.Size{State: ledger.SizePending})

				jfWantNone(t, judgeLimits(f.in, newJudgeIndex(f.in)))
			})
		}
	})

	t.Run("only configured limit is checked", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = ljRules(ljPlanWorkItems(7))
		overAll := f.item(ledger.KindUnit, 0, 72, "All limits unit")
		f.record(overAll, ledger.EventRecord{
			Event: ledger.EventDispatched,
			Metrics: map[string]float64{
				rules.LimitPlanWorkItems: 10,
				rules.LimitPlanCodeLines: 5000,
			},
		})
		submitted := f.record(overAll, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, submitted, ledger.Size{State: ledger.SizeReady, Code: external.Lines{Added: 9000, Deleted: 0}})
		pending := f.item(ledger.KindUnit, 0, 73, "Pending unit")
		f.record(pending, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 1)})
		pendingSubmitted := f.record(pending, ledger.EventRecord{Event: ledger.EventSubmitted})
		ljPutSize(f, pendingSubmitted, ledger.Size{State: ledger.SizePending})

		j := judgeLimits(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		ljCandidate(t, j, ljLimitKey(overAll, rules.LimitPlanWorkItems))
	})
}

// TestJudgeLimitsSorting checks that candidates and frozen keys are sorted like
// the other judge results and merged by judgeFlow.
func TestJudgeLimitsSorting(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	f.in.Rules = ljRules(ljPlanWorkItems(7), ljSubmittedCodeLines(3000))

	f.nextItem = 29
	unit30 := f.item(ledger.KindUnit, 0, 80, "Thirty")
	f.record(unit30, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 10)})
	f.nextItem = 3
	unit4 := f.item(ledger.KindUnit, 0, 81, "Four")
	f.record(unit4, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 10)})
	f.nextItem = 9
	unit10 := f.item(ledger.KindUnit, 0, 82, "Ten")
	f.record(unit10, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: ljMetrics(rules.LimitPlanWorkItems, 10)})
	f.nextItem = 19
	unit20 := f.item(ledger.KindUnit, 0, 83, "Twenty")
	submitted := f.record(unit20, ledger.EventRecord{Event: ledger.EventSubmitted})
	ljPutSize(f, submitted, ledger.Size{State: ledger.SizePending})

	j := judgeLimits(f.in, newJudgeIndex(f.in))
	wantFound := []candidateKey{
		{Kind: KindOverLimit, Key: ljLimitKey(unit10, rules.LimitPlanWorkItems)},
		{Kind: KindOverLimit, Key: ljLimitKey(unit30, rules.LimitPlanWorkItems)},
		{Kind: KindOverLimit, Key: ljLimitKey(unit4, rules.LimitPlanWorkItems)},
	}
	gotFound := make([]candidateKey, len(j.Found))
	for i, c := range j.Found {
		gotFound[i] = c.candidateKey
	}
	if !reflect.DeepEqual(gotFound, wantFound) {
		t.Errorf("Found keys = %+v, want %+v", gotFound, wantFound)
	}
	wantFrozen := []candidateKey{{Kind: KindOverLimit, Key: ljLimitKey(unit20, rules.LimitSubmittedCodeLines)}}
	if !reflect.DeepEqual(j.Frozen, wantFrozen) {
		t.Errorf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
	}

	flow := judgeFlow(f.in)
	gotFlow := make([]candidateKey, len(flow.Found))
	for i, c := range flow.Found {
		gotFlow[i] = c.candidateKey
	}
	if !reflect.DeepEqual(gotFlow, wantFound) {
		t.Errorf("judgeFlow Found keys = %+v, want %+v", gotFlow, wantFound)
	}
	if !reflect.DeepEqual(flow.Frozen, wantFrozen) {
		t.Errorf("judgeFlow Frozen = %+v, want %+v", flow.Frozen, wantFrozen)
	}
}
