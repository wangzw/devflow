package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func contentRules(rs ...rules.Content) *rules.Rules {
	if rs == nil {
		rs = []rules.Content{}
	}
	return &rules.Rules{Content: rs}
}

func contentFixture(now time.Time, rs *rules.Rules) *judgeFixture {
	f := newJudgeFixture(now)
	f.in.Rules = rs
	f.in.Sizes = map[ledger.EventID]ledger.Size{}
	return f
}

func contentItem(f *judgeFixture, kind ledger.Kind, parent ledger.ItemID, issue int, title string) ledger.ItemID {
	id := f.item(kind, parent, issue, title)
	evs := f.in.Events[id]
	evs[len(evs)-1].By = 1
	f.in.Events[id] = evs
	return id
}

func contentRecord(f *judgeFixture, id ledger.ItemID, e ledger.EventRecord) ledger.EventID {
	if e.By == 0 {
		e.By = 1
	}
	return f.record(id, e)
}

func contentItemDesc(f *judgeFixture, id ledger.ItemID) string {
	return newJudgeIndex(f.in).describe(id)
}

func contentMutateEvent(f *judgeFixture, item ledger.ItemID, id ledger.EventID, mutate func(*ledger.EventRecord)) {
	for i := range f.in.Events[item] {
		if f.in.Events[item][i].ID == id {
			mutate(&f.in.Events[item][i])
			f.recompute()
			return
		}
	}
	panic(fmt.Sprintf("contentMutateEvent: event %d not found", id))
}

func contentReadySize(added, deleted int, foreign ledger.ItemID) ledger.Size {
	return ledger.Size{
		State:       ledger.SizeReady,
		Code:        external.Lines{Added: added, Deleted: deleted},
		ForeignItem: foreign,
	}
}

func contentSetSize(f *judgeFixture, id ledger.EventID, size ledger.Size) {
	f.in.Sizes[id] = size
}

func contentFindingCounts(fs []contentFinding) (required, missing, mismatched int) {
	for _, f := range fs {
		required++
		switch f.Status {
		case contentMissing:
			missing++
		case contentMismatched:
			mismatched++
		}
	}
	return required, missing, mismatched
}

// TestContentMissing checks missing reported content, rule matching, exemptions,
// session-only events, and grouped candidates.
func TestContentMissing(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("reason and correction", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 10, "Approval unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		j := judgeContent(f.in)
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Project != f.in.Project.ID || c.Item != u {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, u)
		}
		if c.Basis != "missing:reason" {
			t.Errorf("Basis = %q, want missing:reason", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}
		wantText := fmt.Sprintf("%s: approved event %d is missing reason", contentItemDesc(f, u), id)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		if !c.Grace || c.Sources != nil || c.Tips != nil {
			t.Errorf("candidate fields = %+v, want grace, no sources, no tips", c)
		}

		contentMutateEvent(f, u, id, func(e *ledger.EventRecord) { e.Reason = "because" })
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("service landing skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventLanded, Require: []string{"base"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 11, "Landed unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		f.record(u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: ""})
		f.in.Recheck[u] = true
		jfWantNone(t, judgeContent(f.in))
	})

	for _, event := range []ledger.Event{
		ledger.EventReturned, ledger.EventUnboarded, ledger.EventWithdrawn, ledger.EventReopened,
	} {
		event := event
		t.Run("note counts as reason for "+string(event), func(t *testing.T) {
			t.Parallel()
			f := contentFixture(now, contentRules(rules.Content{
				Event: event, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
			}))
			u := contentItem(f, ledger.KindUnit, 0, 12, "Note unit")
			contentRecord(f, u, ledger.EventRecord{Event: event, Note: "explained"})
			f.in.Recheck[u] = true
			jfWantNone(t, judgeContent(f.in))
		})
	}

	t.Run("note is not reason for other events", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 13, "Note unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, Note: "only a note"})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:reason" {
			t.Errorf("Basis = %q, want missing:reason", c.Basis)
		}
	})

	t.Run("causes requires one", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventApproved, Require: []string{"causes"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 14, "Causes unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:causes" {
			t.Errorf("Basis = %q, want missing:causes", c.Basis)
		}
		contentMutateEvent(f, u, id, func(e *ledger.EventRecord) {
			e.Causes = []ledger.Cause{{Kind: "event", ID: 7}}
		})
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("base only with commit", func(t *testing.T) {
		t.Parallel()
		rule := contentRules(rules.Content{
			Event: ledger.EventSubmitted, Require: []string{"base"}, Tell: []rules.Role{rules.RoleAssignee},
		})
		f := contentFixture(now, rule)
		u := contentItem(f, ledger.KindUnit, 0, 15, "Base unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "", Base: ""})
		jfWantNone(t, judgeContent(f.in))

		f2 := contentFixture(now, rule)
		u2 := contentItem(f2, ledger.KindUnit, 0, 16, "Base unit")
		id := contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: ""})
		c := jfFindCandidate(t, judgeContent(f2.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:base" {
			t.Errorf("Basis = %q, want missing:base", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want assignee", c.Tell)
		}
		contentMutateEvent(f2, u2, id, func(e *ledger.EventRecord) { e.Base = "2222222" })
		jfWantNone(t, judgeContent(f2.in))
	})

	t.Run("metric key present counts even when zero", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventDispatched, Require: []string{"tokens", "plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 17, "Metric unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "Work item")
		contentRecord(f, u, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"tokens": 0, "plan-declared-items": 1},
		})
		jfWantNone(t, judgeContent(f.in))

		f2 := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventDispatched, Require: []string{"tokens", "plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u2 := contentItem(f2, ledger.KindUnit, 0, 18, "Metric unit")
		id := contentRecord(f2, u2, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"tokens": 0},
		})
		c := jfFindCandidate(t, judgeContent(f2.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:plan-declared-items" {
			t.Errorf("Basis = %q, want missing:plan-declared-items", c.Basis)
		}
	})

	t.Run("several missing items make one candidate", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event:   ledger.EventDispatched,
			Require: []string{"reason", "plan-declared-items", "plan-code-lines", "plan-files"},
			Tell:    []rules.Role{rules.RoleOwner, rules.RoleAssignee},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 19, "Missing unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "Work item one")
		contentItem(f, ledger.KindWorkItem, u, 0, "Work item two")
		id := contentRecord(f, u, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"plan-declared-items": 2},
		})
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id))
		wantBasis := "missing:plan-code-lines;missing:plan-files;missing:reason"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		for _, want := range []string{
			fmt.Sprintf("dispatched event %d is missing reason", id),
			fmt.Sprintf("dispatched event %d is missing plan-code-lines", id),
			fmt.Sprintf("dispatched event %d is missing plan-files", id),
		} {
			if !strings.Contains(c.Text, want) {
				t.Errorf("Text = %q, want it to contain %q", c.Text, want)
			}
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
	})

	t.Run("dispatched plan items need not be repeated", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(
			rules.Content{
				Event:   ledger.EventDispatched,
				Require: []string{"plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
			rules.Content{
				Event:   ledger.EventReplanned,
				Require: []string{"reason", "plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
		))
		u := contentItem(f, ledger.KindUnit, 0, 20, "Plan unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "Work item one")
		contentItem(f, ledger.KindWorkItem, u, 0, "Work item two")
		plan := map[string]float64{"plan-declared-items": 2, "plan-code-lines": 40, "plan-files": 3}
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: plan})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		jfWantNone(t, judgeContent(f.in))

		replanID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReplanned, Reason: "adjusted"})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", replanID))
		wantBasis := "missing:plan-code-lines;missing:plan-declared-items;missing:plan-files"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !strings.Contains(c.Text, fmt.Sprintf("replanned event %d is missing plan-declared-items", replanID)) {
			t.Errorf("Text = %q, want missing plan-declared-items", c.Text)
		}

		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want only the replan candidate", j.Found)
		}

		f2 := contentFixture(now, contentRules(
			rules.Content{
				Event:   ledger.EventDispatched,
				Require: []string{"plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
			rules.Content{
				Event:   ledger.EventReplanned,
				Require: []string{"reason", "plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
		))
		u2 := contentItem(f2, ledger.KindUnit, 0, 26, "Reopened plan unit")
		contentItem(f2, ledger.KindWorkItem, u2, 0, "Work item one")
		contentItem(f2, ledger.KindWorkItem, u2, 0, "Work item two")
		contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: plan})
		contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
		dispatchID := contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventDispatched})
		c = jfFindCandidate(t, judgeContent(f2.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispatchID))
		if c.Basis != "missing:plan-code-lines;missing:plan-declared-items;missing:plan-files" {
			t.Errorf("Basis after reopening = %q", c.Basis)
		}

		f3 := contentFixture(now, contentRules(
			rules.Content{
				Event:   ledger.EventDispatched,
				Require: []string{"plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
			rules.Content{
				Event:   ledger.EventReplanned,
				Require: []string{"reason", "plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
		))
		u3 := contentItem(f3, ledger.KindUnit, 0, 27, "Replanned plan unit")
		contentItem(f3, ledger.KindWorkItem, u3, 0, "Work item one")
		contentItem(f3, ledger.KindWorkItem, u3, 0, "Work item two")
		contentRecord(f3, u3, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: plan})
		contentRecord(f3, u3, ledger.EventRecord{Event: ledger.EventReplanned, Reason: "replan", Metrics: plan})
		contentRecord(f3, u3, ledger.EventRecord{Event: ledger.EventDispatched})
		jfWantNone(t, judgeContent(f3.in))
	})

	t.Run("rules for same event merge require and tell", func(t *testing.T) {
		t.Parallel()
		rs := []rules.Content{
			{
				Event:   ledger.EventApproved,
				Require: []string{"reason", "causes"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
			{
				Event:   ledger.EventApproved,
				Kind:    ledger.KindUnit,
				Require: []string{"causes", "tokens"},
				Tell:    []rules.Role{rules.RoleAssignee},
			},
		}
		wantReqs := []ContentRequirement{
			{Name: "reason", Tell: []rules.Role{rules.RoleOwner}},
			{Name: "causes", Tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}},
			{Name: "tokens", Tell: []rules.Role{rules.RoleAssignee}},
		}
		if got := ContentRequirements(ledger.EventApproved, ledger.KindUnit, rs); !reflect.DeepEqual(got, wantReqs) {
			t.Errorf("requirements = %+v, want %+v", got, wantReqs)
		}

		f := contentFixture(now, contentRules(rs...))
		u := contentItem(f, ledger.KindUnit, 0, 28, "Merged unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id))
		wantBasis := "missing:causes;missing:reason;missing:tokens"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		wantText := fmt.Sprintf("%s: approved event %d is missing reason; approved event %d is missing causes; approved event %d is missing tokens",
			contentItemDesc(f, u), id, id, id)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("ended item without recheck is skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 29, "Ended unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
		jfWantNone(t, judgeContent(f.in))

		f.in.Recheck[u] = true
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:reason" {
			t.Errorf("Basis = %q, want missing:reason", c.Basis)
		}
	})

	t.Run("rules match event and kind", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventCreated, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		unit := contentItem(f, ledger.KindUnit, 0, 21, "Unit")
		task := contentItem(f, ledger.KindTask, 0, 22, "Task")
		j := judgeContent(f.in)
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", f.in.Events[unit][0].ID))
		if c.Item != unit || c.Basis != "missing:reason" {
			t.Errorf("unit candidate = %+v", c)
		}
		for _, cand := range j.Found {
			if cand.Item == task {
				t.Errorf("task got candidate %+v, want none", cand)
			}
		}

		f2 := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventCreated, Require: []string{"causes"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		task2 := contentItem(f2, ledger.KindTask, 0, 23, "Task")
		workItem := contentItem(f2, ledger.KindWorkItem, task2, 0, "Work item")
		j2 := judgeContent(f2.in)
		jfFindCandidate(t, j2, KindContentIncorrect, fmt.Sprintf("event/%d", f2.in.Events[task2][0].ID))
		jfFindCandidate(t, j2, KindContentIncorrect, fmt.Sprintf("event/%d", f2.in.Events[workItem][0].ID))
	})
}

// TestContentLandedBase checks that a session-recorded landing on an ended
// unit in Recheck still requires a base through judgeFlow.
func TestContentLandedBase(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := contentFixture(now, contentRules(rules.Content{
		Event: ledger.EventLanded, Require: []string{"base"}, Tell: []rules.Role{rules.RoleOwner},
	}))
	u := contentItem(f, ledger.KindUnit, 0, 30, "Session landed unit")
	contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
	landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: ""})
	f.in.Recheck[u] = true

	c := jfFindCandidate(t, judgeFlow(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", landID))
	if !strings.Contains(c.Basis, "missing:base") {
		t.Errorf("Basis = %q, want missing:base", c.Basis)
	}
	if c.Item != u {
		t.Errorf("Item = %d, want %d", c.Item, u)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want owner", c.Tell)
	}

	contentMutateEvent(f, u, landID, func(e *ledger.EventRecord) { e.Base = "2222222" })
	jfWantNone(t, judgeFlow(f.in))
}

// TestContentReturnedItemsAndReplanReasonMissing checks that missing
// returned-items on returned events and missing reason on replanned events are
// reported with matching finding counts.
func TestContentReturnedItemsAndReplanReasonMissing(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("returned missing returned-items", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventReturned, Require: []string{"returned-items"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 40, "Returned unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix"})

		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:returned-items" {
			t.Errorf("Basis = %q, want missing:returned-items", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}
		findings := judgeContentFindings(contentCheckInput{
			Items:    f.in.Items,
			Events:   f.in.Events,
			Sizes:    f.in.Sizes,
			Content:  f.in.Rules.Content,
			Describe: contentDescriber(f.in),
		})
		required, missing, mismatched := contentFindingCounts(findings)
		if required != 1 || missing != 1 || mismatched != 0 {
			t.Errorf("counts = required %d, missing %d, mismatched %d; want 1, 1, 0", required, missing, mismatched)
		}

		contentMutateEvent(f, u, id, func(e *ledger.EventRecord) {
			e.Metrics = map[string]float64{"returned-items": 1}
		})
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("replanned missing reason", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventReplanned, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 41, "Replanned unit")
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReplanned})

		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", id))
		if c.Basis != "missing:reason" {
			t.Errorf("Basis = %q, want missing:reason", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}
		findings := judgeContentFindings(contentCheckInput{
			Items:    f.in.Items,
			Events:   f.in.Events,
			Sizes:    f.in.Sizes,
			Content:  f.in.Rules.Content,
			Describe: contentDescriber(f.in),
		})
		required, missing, mismatched := contentFindingCounts(findings)
		if required != 1 || missing != 1 || mismatched != 0 {
			t.Errorf("counts = required %d, missing %d, mismatched %d; want 1, 1, 0", required, missing, mismatched)
		}

		contentMutateEvent(f, u, id, func(e *ledger.EventRecord) { e.Reason = "adjusted" })
		jfWantNone(t, judgeContent(f.in))
	})
}

// TestContentReturnCount checks the return and submission count comparison.
func TestContentReturnCount(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("mismatch and correction", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 20, "Returned unit")
		retID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 3}})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Metrics: map[string]float64{"handled-items": 2}})
		j := judgeContent(f.in)
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		if c.Item != u {
			t.Errorf("Item = %d, want %d", c.Item, u)
		}
		if c.Basis != fmt.Sprintf("return:%d:mismatch", retID) {
			t.Errorf("Basis = %q, want return:%d:mismatch", c.Basis, retID)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		wantText := fmt.Sprintf("%s: submitted event %d handled 2 items, returned event %d reported 3", contentItemDesc(f, u), subID, retID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}

		contentMutateEvent(f, u, subID, func(e *ledger.EventRecord) { e.Metrics["handled-items"] = 3 })
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("missing handled items", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 21, "Returned unit")
		retID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 3}})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		if c.Basis != fmt.Sprintf("return:%d:missing", retID) {
			t.Errorf("Basis = %q, want return:%d:missing", c.Basis, retID)
		}
		wantText := fmt.Sprintf("%s: submitted event %d reported no handled-items, returned event %d reported 3", contentItemDesc(f, u), subID, retID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("no subsequent submission", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 22, "Returned unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 3}})
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("last submission before next return", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 23, "Returned unit")
		retID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 3}})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Metrics: map[string]float64{"handled-items": 1}})
		lastID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "2222222", Metrics: map[string]float64{"handled-items": 3}})
		jfWantNone(t, judgeContent(f.in))

		contentMutateEvent(f, u, lastID, func(e *ledger.EventRecord) { e.Metrics["handled-items"] = 2 })
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want only the last submission candidate", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", lastID))
		if c.Basis != fmt.Sprintf("return:%d:mismatch", retID) {
			t.Errorf("Basis = %q, want return:%d:mismatch", c.Basis, retID)
		}
	})

	t.Run("submission after next return is not used", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 24, "Returned unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "first", Metrics: map[string]float64{"returned-items": 3}})
		ret2ID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "second", Metrics: map[string]float64{"returned-items": 1}})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Metrics: map[string]float64{"handled-items": 1}})
		jfWantNone(t, judgeContent(f.in))

		contentMutateEvent(f, u, subID, func(e *ledger.EventRecord) { e.Metrics["handled-items"] = 2 })
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		if c.Basis != fmt.Sprintf("return:%d:mismatch", ret2ID) {
			t.Errorf("Basis = %q, want return:%d:mismatch", c.Basis, ret2ID)
		}
	})

	t.Run("return without returned items is skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 25, "Returned unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "no metric"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Metrics: map[string]float64{"handled-items": 1}})
		jfWantNone(t, judgeContent(f.in))
	})
}

// TestContentWorkItemCount checks the declared work item count comparison.
func TestContentWorkItemCount(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	f := contentFixture(now, contentRules())
	u := contentItem(f, ledger.KindUnit, 0, 30, "Plan unit")
	contentItem(f, ledger.KindWorkItem, u, 0, "One")
	contentItem(f, ledger.KindWorkItem, u, 0, "Two")
	w2 := contentItem(f, ledger.KindWorkItem, u, 0, "Three")
	contentRecord(f, w2, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "drop"})
	w3 := contentItem(f, ledger.KindWorkItem, u, 0, "Four")
	contentRecord(f, w3, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "drop"})
	contentRecord(f, w3, ledger.EventRecord{Event: ledger.EventReopened, Note: "back"})
	dispatchID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 4}})

	c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispatchID))
	if c.Basis != "work-items" {
		t.Errorf("Basis = %q, want work-items", c.Basis)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want owner", c.Tell)
	}
	wantText := fmt.Sprintf("%s: dispatched event %d declared 4 work items, the unit has 3 work items", contentItemDesc(f, u), dispatchID)
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}

	contentMutateEvent(f, u, dispatchID, func(e *ledger.EventRecord) { e.Metrics["plan-declared-items"] = 3 })
	jfWantNone(t, judgeContent(f.in))

	replanID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReplanned, Reason: "more", Metrics: map[string]float64{"plan-declared-items": 5}})
	c = jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", replanID))
	wantText = fmt.Sprintf("%s: replanned event %d declared 5 work items, the unit has 3 work items", contentItemDesc(f, u), replanID)
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
	contentMutateEvent(f, u, replanID, func(e *ledger.EventRecord) { e.Metrics["plan-declared-items"] = 3 })
	jfWantNone(t, judgeContent(f.in))

	f2 := contentFixture(now, contentRules())
	u2 := contentItem(f2, ledger.KindUnit, 0, 31, "Empty plan unit")
	disp2 := contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 1}})
	c = jfFindCandidate(t, judgeContent(f2.in), KindContentIncorrect, fmt.Sprintf("event/%d", disp2))
	wantText = fmt.Sprintf("%s: dispatched event %d declared 1 work item, the unit has 0 work items", contentItemDesc(f2, u2), disp2)
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
}

// TestContentWorkItemCountEndedUnits checks that ended units are skipped even
// when rechecked, while reopened and active units are still checked.
func TestContentWorkItemCountEndedUnits(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	for _, status := range []ledger.Event{ledger.EventWithdrawn, ledger.EventLanded, ledger.EventCompleted} {
		status := status
		t.Run("ended unit "+string(status), func(t *testing.T) {
			t.Parallel()
			f := contentFixture(now, contentRules())
			u := contentItem(f, ledger.KindUnit, 0, 90, "Ended unit")
			contentItem(f, ledger.KindWorkItem, u, 0, "One")
			contentItem(f, ledger.KindWorkItem, u, 0, "Two")
			contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 5}})
			end := ledger.EventRecord{Event: status}
			switch status {
			case ledger.EventLanded:
				end.Commit = "1111111"
				end.Base = "2222222"
			default:
				end.Note = "ended"
			}
			contentRecord(f, u, end)
			f.in.Recheck[u] = true
			if it, ok := f.itemByID(u); !ok || !it.Ended {
				t.Fatalf("unit %d ended = %v (found=%v), want ended", u, it.Ended, ok)
			}
			jfWantNone(t, judgeContent(f.in))
		})
	}

	t.Run("withdrawn then reopened still checked", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 91, "Reopened unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "One")
		contentItem(f, ledger.KindWorkItem, u, 0, "Two")
		dispatchID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 4}})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "stop"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened, Note: "back"})
		if it, ok := f.itemByID(u); !ok || it.Ended {
			t.Fatalf("unit %d ended = %v (found=%v), want active", u, it.Ended, ok)
		}
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispatchID))
		if c.Basis != "work-items" {
			t.Errorf("Basis = %q, want work-items", c.Basis)
		}
	})

	t.Run("active unit still checked when rechecked", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 92, "Active unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "One")
		contentItem(f, ledger.KindWorkItem, u, 0, "Two")
		dispatchID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 4}})
		f.in.Recheck[u] = true
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispatchID))
		if c.Basis != "work-items" {
			t.Errorf("Basis = %q, want work-items", c.Basis)
		}
	})

	t.Run("other content findings on rechecked ended unit remain", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		u := contentItem(f, ledger.KindUnit, 0, 93, "Ended missing unit")
		contentItem(f, ledger.KindWorkItem, u, 0, "One")
		contentItem(f, ledger.KindWorkItem, u, 0, "Two")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 4}})
		appID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Note: "done"})
		f.in.Recheck[u] = true
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want only the missing-reason candidate", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", appID))
		if c.Basis != "missing:reason" {
			t.Errorf("Basis = %q, want missing:reason", c.Basis)
		}
	})
}

// TestContentBaseEarly checks foreign commits in submission sizes and size states.
func TestContentBaseEarly(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	f := contentFixture(now, contentRules())
	foreign := contentItem(f, ledger.KindUnit, 0, 40, "Upstream unit")
	u := contentItem(f, ledger.KindUnit, 0, 41, "Stacked unit")
	subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
	contentSetSize(f, subID, contentReadySize(10, 5, foreign))
	c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
	if c.Basis != fmt.Sprintf("base-early:%d", foreign) {
		t.Errorf("Basis = %q, want base-early:%d", c.Basis, foreign)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleAssignee}) {
		t.Errorf("Tell = %+v, want assignee", c.Tell)
	}
	wantText := fmt.Sprintf("%s: submitted event %d base contains commits from %s", contentItemDesc(f, u), subID, contentItemDesc(f, foreign))
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}

	contentSetSize(f, subID, contentReadySize(10, 5, 0))
	jfWantNone(t, judgeContent(f.in))

	contentSetSize(f, subID, contentReadySize(10, 5, foreign))
	for _, state := range []ledger.SizeState{ledger.SizePending, ledger.SizeNoCommits, ledger.SizeUnavailable} {
		state := state
		t.Run("state "+string(state), func(t *testing.T) {
			t.Parallel()
			f2 := contentFixture(now, contentRules())
			fo := contentItem(f2, ledger.KindUnit, 0, 42, "Foreign")
			u2 := contentItem(f2, ledger.KindUnit, 0, 43, "Unit")
			id := contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
			f2.in.Sizes[id] = ledger.Size{State: state, ForeignItem: fo}
			jfWantNone(t, judgeContent(f2.in))
		})
	}

	t.Run("missing size key is not ready", func(t *testing.T) {
		t.Parallel()
		f2 := contentFixture(now, contentRules())
		u2 := contentItem(f2, ledger.KindUnit, 0, 44, "Unit")
		contentRecord(f2, u2, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f2.in.Sizes = nil
		jfWantNone(t, judgeContent(f2.in))
	})
}

// TestContentBaseLate checks the code line comparison between the submissions
// of a round and its landing, including the ratio and 100-line boundaries, size
// states and where a round starts.
func TestContentBaseLate(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	build := func(t *testing.T, subAdded, subDeleted, landAdded, landDeleted int, subSize, landSize *ledger.Size) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID) {
		t.Helper()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 50, "Landed unit")
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
		f.in.Recheck[u] = true
		if subSize != nil {
			f.in.Sizes[subID] = *subSize
		} else {
			f.in.Sizes[subID] = contentReadySize(subAdded, subDeleted, 0)
		}
		if landSize != nil {
			f.in.Sizes[landID] = *landSize
		} else {
			f.in.Sizes[landID] = contentReadySize(landAdded, landDeleted, 0)
		}
		return f, u, subID, landID
	}

	t.Run("mismatch and correction", func(t *testing.T) {
		t.Parallel()
		f, u, subID, landID := build(t, 50, 10, 600, 100, nil, nil)
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		if c.Basis != "base-late" {
			t.Errorf("Basis = %q, want base-late", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want assignee", c.Tell)
		}
		wantText := fmt.Sprintf("%s: submitted event %d changed 60 code lines, landed event %d changed 700 code lines", contentItemDesc(f, u), subID, landID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		contentSetSize(f, landID, contentReadySize(40, 20, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	cases := []struct {
		name         string
		subA, subD   int
		landA, landD int
		want         bool
	}{
		{"double and 101 over", 70, 30, 150, 51, true},
		{"double and exactly 100 over", 70, 30, 150, 50, false},
		{"under double with large difference", 80, 20, 140, 50, false},
		{"double with small difference", 5, 5, 15, 5, false},
		{"not doubled with 99 over", 70, 30, 149, 50, false},
		{"not doubled with 110 over", 70, 50, 200, 30, false},
		{"reversed but still doubled", 600, 100, 50, 10, true},
		{"one side zero", 0, 0, 60, 41, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, subID, _ := build(t, tc.subA, tc.subD, tc.landA, tc.landD, nil, nil)
			j := judgeContent(f.in)
			if tc.want {
				jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", subID))
				return
			}
			jfWantNone(t, j)
		})
	}

	t.Run("size states not ready are skipped", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			sub  ledger.Size
			land ledger.Size
			want bool
		}{
			{"submission pending", ledger.Size{State: ledger.SizePending}, contentReadySize(600, 100, 0), false},
			{"submission no commits", ledger.Size{State: ledger.SizeNoCommits}, contentReadySize(600, 100, 0), false},
			{"submission unavailable", ledger.Size{State: ledger.SizeUnavailable}, contentReadySize(600, 100, 0), false},
			{"landing pending", contentReadySize(50, 10, 0), ledger.Size{State: ledger.SizePending}, false},
			{"landing no commits", contentReadySize(50, 10, 0), ledger.Size{State: ledger.SizeNoCommits}, false},
			{"landing unavailable", contentReadySize(50, 10, 0), ledger.Size{State: ledger.SizeUnavailable}, false},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, _, subID, _ := build(t, 0, 0, 0, 0, &tc.sub, &tc.land)
				j := judgeContent(f.in)
				if tc.want {
					jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", subID))
				} else {
					jfWantNone(t, j)
				}
			})
		}
	})

	t.Run("no submission before landing", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 51, "Landed unit")
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		f.in.Recheck[u] = true
		contentSetSize(f, landID, contentReadySize(600, 100, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("not currently landed", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 52, "Reopened unit")
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
		f.in.Recheck[u] = true
		contentSetSize(f, subID, contentReadySize(50, 10, 0))
		contentSetSize(f, landID, contentReadySize(600, 100, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("last submission before landing", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 53, "Landed unit")
		first := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		second := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "2222222"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "2222222"})
		f.in.Recheck[u] = true
		contentSetSize(f, first, contentReadySize(10, 10, 0))
		contentSetSize(f, second, contentReadySize(50, 10, 0))
		contentSetSize(f, landID, contentReadySize(600, 100, 0))
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", second))
		if c.Basis != "base-late" {
			t.Errorf("Basis = %q, want base-late", c.Basis)
		}
	})

	resubmitted := func(t *testing.T, subs []ledger.Size, land ledger.Size) (*judgeFixture, ledger.ItemID, []ledger.EventID, ledger.EventID) {
		t.Helper()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 54, "Resubmitted unit")
		ids := make([]ledger.EventID, 0, len(subs))
		for i, size := range subs {
			if i > 0 {
				contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework"})
			}
			e := ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"}
			if size.State == ledger.SizeNoCommits {
				e.Commit, e.Base = "", ""
			}
			id := contentRecord(f, u, e)
			if size.State != "" {
				f.in.Sizes[id] = size
			}
			ids = append(ids, id)
		}
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
		f.in.Sizes[landID] = land
		f.in.Recheck[u] = true
		return f, u, ids, landID
	}

	t.Run("small rework after a resubmission", func(t *testing.T) {
		t.Parallel()
		f, _, _, _ := resubmitted(t, []ledger.Size{contentReadySize(900, 70, 0), contentReadySize(0, 0, 0)}, contentReadySize(902, 70, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("rework deleting most lines", func(t *testing.T) {
		t.Parallel()
		f, _, _, _ := resubmitted(t, []ledger.Size{contentReadySize(300, 100, 0), contentReadySize(0, 300, 0)}, contentReadySize(80, 20, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("first submission base late", func(t *testing.T) {
		t.Parallel()
		f, u, subs, landID := resubmitted(t, []ledger.Size{contentReadySize(50, 10, 0), contentReadySize(15, 5, 0)}, contentReadySize(600, 100, 0))
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subs[1]))
		if c.Basis != "base-late" {
			t.Errorf("Basis = %q, want base-late", c.Basis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want assignee", c.Tell)
		}
		wantText := fmt.Sprintf("%s: submitted events %d, %d changed 80 code lines in total, landed event %d changed 700 code lines",
			contentItemDesc(f, u), subs[0], subs[1], landID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	for _, tc := range []struct {
		name string
		subs []ledger.Size
		land ledger.Size
		want bool
		text func(subs []ledger.EventID, land ledger.EventID) string
	}{
		{"resubmission base late", []ledger.Size{contentReadySize(250, 50, 0), contentReadySize(15, 5, 0)}, contentReadySize(600, 120, 0), true, nil},
		{"rework rewriting lines", []ledger.Size{contentReadySize(150, 50, 0), contentReadySize(150, 150, 0)}, contentReadySize(150, 50, 0), false, nil},
		{"earlier submission pending", []ledger.Size{{State: ledger.SizePending}, contentReadySize(0, 0, 0)}, contentReadySize(902, 70, 0), false, nil},
		{"earlier submission unavailable", []ledger.Size{{State: ledger.SizeUnavailable}, contentReadySize(0, 0, 0)}, contentReadySize(902, 70, 0), false, nil},
		{"earlier submission without size", []ledger.Size{{}, contentReadySize(0, 0, 0)}, contentReadySize(902, 70, 0), false, nil},
		{"earlier no commits counts as zero", []ledger.Size{{State: ledger.SizeNoCommits}, contentReadySize(50, 10, 0)}, contentReadySize(600, 100, 0), true, nil},
		{
			name: "latest no commits counts as zero",
			subs: []ledger.Size{contentReadySize(50, 10, 0), {State: ledger.SizeNoCommits}},
			land: contentReadySize(600, 100, 0),
			want: true,
			text: func(subs []ledger.EventID, land ledger.EventID) string {
				return fmt.Sprintf("submitted events %d, %d changed 60 code lines in total, landed event %d changed 700 code lines", subs[0], subs[1], land)
			},
		},
		{
			name: "one ready submission compares both ways",
			subs: []ledger.Size{contentReadySize(600, 100, 0), {State: ledger.SizeNoCommits}},
			land: contentReadySize(50, 10, 0),
			want: true,
			text: func(subs []ledger.EventID, land ledger.EventID) string {
				return fmt.Sprintf("submitted events %d, %d changed 700 code lines in total, landed event %d changed 60 code lines", subs[0], subs[1], land)
			},
		},
		{"all no commits", []ledger.Size{{State: ledger.SizeNoCommits}, {State: ledger.SizeNoCommits}}, contentReadySize(600, 100, 0), false, nil},
	} {
		tc := tc
		t.Run("round "+tc.name, func(t *testing.T) {
			t.Parallel()
			f, u, subs, landID := resubmitted(t, tc.subs, tc.land)
			j := judgeContent(f.in)
			if tc.want {
				c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", subs[len(subs)-1]))
				if tc.text != nil {
					if wantText := contentItemDesc(f, u) + ": " + tc.text(subs, landID); c.Text != wantText {
						t.Errorf("Text = %q, want %q", c.Text, wantText)
					}
				}
				return
			}
			jfWantNone(t, j)
		})
	}

	t.Run("round starts at the latest reopening", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 55, "Reopened unit")
		first := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		firstLand := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
		second := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "3333333", Base: "1111111"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "3333333", Base: "1111111"})
		f.in.Recheck[u] = true
		contentSetSize(f, first, contentReadySize(540, 100, 0))
		contentSetSize(f, firstLand, contentReadySize(540, 100, 0))
		contentSetSize(f, second, contentReadySize(50, 10, 0))
		contentSetSize(f, landID, contentReadySize(600, 100, 0))
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", second))
		wantText := fmt.Sprintf("%s: submitted event %d changed 60 code lines, landed event %d changed 700 code lines", contentItemDesc(f, u), second, landID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("redispatch keeps the round", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 56, "Handed over unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 2})
		first := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 3})
		second := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "3333333", Base: "1111111"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "3333333", Base: "2222222"})
		f.in.Recheck[u] = true
		contentSetSize(f, first, contentReadySize(900, 70, 0))
		contentSetSize(f, second, contentReadySize(0, 0, 0))
		contentSetSize(f, landID, contentReadySize(902, 70, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("landing again after reopening without a submission", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 57, "Landed again unit")
		sub := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		firstLand := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
		landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "3333333", Base: "1111111"})
		f.in.Recheck[u] = true
		contentSetSize(f, sub, contentReadySize(50, 10, 0))
		contentSetSize(f, firstLand, contentReadySize(50, 10, 0))
		contentSetSize(f, landID, contentReadySize(600, 100, 0))
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("submission without a commit counts as zero whatever its size state", func(t *testing.T) {
		t.Parallel()
		build := func(size *ledger.Size) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID, ledger.EventID) {
			f := contentFixture(now, contentRules())
			u := contentItem(f, ledger.KindUnit, 0, 58, "Resubmitted without a commit")
			first := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
			contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework"})
			second := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
			landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
			f.in.Recheck[u] = true
			contentSetSize(f, first, contentReadySize(50, 10, 0))
			if size != nil {
				contentSetSize(f, second, *size)
			}
			contentSetSize(f, landID, contentReadySize(600, 100, 0))
			return f, u, first, second, landID
		}
		f, u, first, second, landID := build(&ledger.Size{State: ledger.SizeNoCommits})
		want := judgeContent(f.in)
		c := jfFindCandidate(t, want, KindContentIncorrect, fmt.Sprintf("event/%d", second))
		wantText := fmt.Sprintf("%s: submitted events %d, %d changed 60 code lines in total, landed event %d changed 700 code lines",
			contentItemDesc(f, u), first, second, landID)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		for _, tc := range []struct {
			name string
			size *ledger.Size
		}{
			{"pending", &ledger.Size{State: ledger.SizePending}},
			{"without size", nil},
		} {
			f, _, _, _, _ := build(tc.size)
			if got := judgeContent(f.in); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: judgement = %+v, want %+v as for no-commits", tc.name, got, want)
			}
		}
	})
}

// TestContentOccurredTime checks occurrence time comparisons against adjacent
// events, backfilled neighbors, and commit time.
func TestContentOccurredTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 18, h, m, 0, 0, time.UTC) }
	text := func(t time.Time) string { return clock.Local(t).Format(time.RFC3339) }

	t.Run("earlier than previous and correction", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 60, "Time unit")
		createdID := f.in.Events[u][0].ID
		dispID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, At: at(10, 30), OccurredAt: at(8, 50)})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispID))
		if c.Basis != fmt.Sprintf("occurred-before-event:%d", createdID) {
			t.Errorf("Basis = %q, want occurred-before-event:%d", c.Basis, createdID)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		wantText := fmt.Sprintf("%s: dispatched event %d occurred at %s, earlier than previous created event %d at %s",
			contentItemDesc(f, u), dispID, text(at(8, 50)), createdID, text(at(9, 0)))
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		contentMutateEvent(f, u, dispID, func(e *ledger.EventRecord) { e.OccurredAt = at(9, 5) })
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("later than next using occurred time", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 61, "Time unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, At: at(9, 10)})
		startID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 40), OccurredAt: at(10, 30)})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, At: at(10, 20), OccurredAt: at(10, 15)})
		j := judgeContent(f.in)
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if c.Basis != fmt.Sprintf("occurred-after-event:%d", subID) {
			t.Errorf("Basis = %q, want occurred-after-event:%d", c.Basis, subID)
		}
		wantText := fmt.Sprintf("%s: started event %d occurred at %s, later than next submitted event %d at %s",
			contentItemDesc(f, u), startID, text(at(10, 30)), subID, text(at(10, 15)))
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("later than next using recorded time", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 62, "Time unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, At: at(9, 10)})
		startID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 40), OccurredAt: at(10, 30)})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, At: at(10, 20)})
		j := judgeContent(f.in)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if c.Basis != fmt.Sprintf("occurred-after-event:%d", subID) {
			t.Errorf("Basis = %q, want occurred-after-event:%d", c.Basis, subID)
		}
		if !strings.Contains(c.Text, fmt.Sprintf("later than next submitted event %d at %s", subID, text(at(10, 20)))) {
			t.Errorf("Text = %q, want recorded time of next event", c.Text)
		}
	})

	t.Run("earlier than commit time", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 63, "Commit unit")
		startID := contentRecord(f, u, ledger.EventRecord{
			Event:      ledger.EventStarted,
			Commit:     "abcdef1234567890",
			CommitAt:   at(10, 5),
			At:         at(10, 10),
			OccurredAt: at(10, 0),
		})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if c.Basis != "occurred-before-commit" {
			t.Errorf("Basis = %q, want occurred-before-commit", c.Basis)
		}
		wantText := fmt.Sprintf("%s: started event %d occurred at %s, earlier than commit abcdef1 at %s",
			contentItemDesc(f, u), startID, text(at(10, 0)), text(at(10, 5)))
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}

		contentMutateEvent(f, u, startID, func(e *ledger.EventRecord) { e.CommitAt = time.Time{} })
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("backfilled neighbor without occurred time is skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 64, "Backfilled unit")
		createdID := f.in.Events[u][0].ID
		id := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Backfilled: true, At: at(10, 30)})
		startID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 40), OccurredAt: at(8, 50)})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if c.Basis != fmt.Sprintf("occurred-before-event:%d", createdID) {
			t.Errorf("Basis = %q, want occurred-before-event:%d (skipping backfilled %d)", c.Basis, createdID, id)
		}
	})

	t.Run("backfilled next without occurred time is skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 65, "Backfilled next unit")
		startID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 40), OccurredAt: at(10, 10)})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Backfilled: true, At: at(10, 5)})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, At: at(10, 20)})
		jfWantNone(t, judgeContent(f.in))

		contentMutateEvent(f, u, startID, func(e *ledger.EventRecord) { e.OccurredAt = at(10, 30) })
		subID := f.in.Events[u][3].ID
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if c.Basis != fmt.Sprintf("occurred-after-event:%d", subID) {
			t.Errorf("Basis = %q, want occurred-after-event:%d (skipping backfilled dispatch)", c.Basis, subID)
		}
	})

	t.Run("backfilled neighbor with occurred time is used", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 66, "Backfilled occurred unit")
		startID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 40), OccurredAt: at(10, 10)})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Backfilled: true, At: at(11, 0), OccurredAt: at(10, 5)})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", startID))
		if !strings.HasSuffix(c.Basis, fmt.Sprintf("occurred-after-event:%d", f.in.Events[u][2].ID)) {
			t.Errorf("Basis = %q, want occurred-after-event for backfilled neighbor with occurred time", c.Basis)
		}
	})

	t.Run("equal times are allowed", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 69, "Equal time unit")
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, At: at(10, 0), OccurredAt: at(9, 0)})
		contentRecord(f, u, ledger.EventRecord{Event: ledger.EventStarted, At: at(10, 30), OccurredAt: at(10, 0)})
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("no comparison target is skipped", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 67, "Alone unit")
		evs := f.in.Events[u]
		evs[0].At = at(10, 30)
		evs[0].OccurredAt = at(10, 10)
		f.in.Events[u] = evs
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("multiple comparisons give two basis ids", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(base, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 68, "Multi time unit")
		createdID := f.in.Events[u][0].ID
		dispID := contentRecord(f, u, ledger.EventRecord{
			Event:      ledger.EventDispatched,
			Commit:     "abcdef1234567890",
			CommitAt:   at(8, 30),
			At:         at(10, 0),
			OccurredAt: at(8, 0),
		})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", dispID))
		wantBasis := fmt.Sprintf("occurred-before-commit;occurred-before-event:%d", createdID)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !strings.Contains(c.Text, "earlier than previous") || !strings.Contains(c.Text, "earlier than commit") {
			t.Errorf("Text = %q, want both comparison clauses", c.Text)
		}
	})
}

// TestContentGroupingAndBaseline checks event grouping, the content baseline,
// frozen and absent content rules, and non-nil empty content rules.
func TestContentGroupingAndBaseline(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	build := func() (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.ItemID, ledger.EventID) {
		f := contentFixture(now, contentRules(
			rules.Content{
				Event:   ledger.EventDispatched,
				Require: []string{"plan-declared-items", "plan-code-lines", "plan-files"},
				Tell:    []rules.Role{rules.RoleOwner},
			},
			rules.Content{
				Event:   ledger.EventApproved,
				Require: []string{"reason"},
				Tell:    []rules.Role{rules.RoleAssignee},
			},
		))
		u1 := contentItem(f, ledger.KindUnit, 0, 70, "Unit one")
		contentItem(f, ledger.KindWorkItem, u1, 0, "Item one")
		id1 := contentRecord(f, u1, ledger.EventRecord{
			Event:   ledger.EventDispatched,
			Metrics: map[string]float64{"plan-declared-items": 4, "plan-code-lines": 10},
		})
		u2 := contentItem(f, ledger.KindUnit, 0, 71, "Unit two")
		id2 := contentRecord(f, u2, ledger.EventRecord{Event: ledger.EventApproved, Reason: ""})
		return f, u1, id1, u2, id2
	}

	t.Run("same event two findings and different events", func(t *testing.T) {
		t.Parallel()
		f, u1, id1, _, id2 := build()
		j := judgeContent(f.in)
		if len(j.Found) != 2 {
			t.Fatalf("Found = %+v, want two candidates", j.Found)
		}
		c := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id1))
		wantBasis := "missing:plan-files;work-items"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}
		if !strings.Contains(c.Text, fmt.Sprintf("dispatched event %d is missing plan-files", id1)) ||
			!strings.Contains(c.Text, fmt.Sprintf("dispatched event %d declared 4 work items, the unit has 1 work item", id1)) {
			t.Errorf("Text = %q, want both findings", c.Text)
		}
		c2 := jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id2))
		if c2.Basis != "missing:reason" {
			t.Errorf("second Basis = %q, want missing:reason", c2.Basis)
		}
		if c.Item != u1 {
			t.Errorf("Item = %d, want %d", c.Item, u1)
		}

		flow := judgeFlow(f.in)
		jfFindCandidate(t, flow, KindContentIncorrect, fmt.Sprintf("event/%d", id1))
		jfFindCandidate(t, flow, KindContentIncorrect, fmt.Sprintf("event/%d", id2))
	})

	t.Run("tell is the union of findings", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules(rules.Content{
			Event: ledger.EventSubmitted, Require: []string{"tokens"}, Tell: []rules.Role{rules.RoleOwner},
		}))
		foreign := contentItem(f, ledger.KindUnit, 0, 73, "Foreign unit")
		u := contentItem(f, ledger.KindUnit, 0, 74, "Submitted unit")
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Base: "2222222"})
		contentSetSize(f, subID, contentReadySize(10, 5, foreign))
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		wantBasis := fmt.Sprintf("base-early:%d;missing:tokens", foreign)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
	})

	t.Run("baseline skips equal and lower event ids", func(t *testing.T) {
		t.Parallel()
		f, _, id1, _, id2 := build()
		f.in.ContentBaseline = id1
		j := judgeContent(f.in)
		for _, c := range j.Found {
			if c.Key == fmt.Sprintf("event/%d", id1) {
				t.Errorf("candidate at baseline event %d: %+v", id1, c)
			}
		}
		jfFindCandidate(t, j, KindContentIncorrect, fmt.Sprintf("event/%d", id2))

		f.in.ContentBaseline = id2
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("rules nil freezes content kind", func(t *testing.T) {
		t.Parallel()
		f, _, _, _, _ := build()
		f.in.Rules = nil
		j := judgeContent(f.in)
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none", j.Found)
		}
		want := []candidateKey{{Kind: KindContentIncorrect}}
		if !reflect.DeepEqual(j.Frozen, want) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
		}
	})

	t.Run("nil content section produces nothing", func(t *testing.T) {
		t.Parallel()
		f, _, _, _, _ := build()
		f.in.Rules = &rules.Rules{}
		jfWantNone(t, judgeContent(f.in))
	})

	t.Run("empty content list still checks comparisons", func(t *testing.T) {
		t.Parallel()
		f := contentFixture(now, contentRules())
		u := contentItem(f, ledger.KindUnit, 0, 72, "Returned unit")
		retID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 2}})
		subID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111", Metrics: map[string]float64{"handled-items": 1}})
		c := jfFindCandidate(t, judgeContent(f.in), KindContentIncorrect, fmt.Sprintf("event/%d", subID))
		if c.Basis != fmt.Sprintf("return:%d:mismatch", retID) {
			t.Errorf("Basis = %q, want return:%d:mismatch", c.Basis, retID)
		}
	})
}

// TestContentFindingCounts checks the shared check function's denominators and
// statuses, including satisfied checks.
func TestContentFindingCounts(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := contentFixture(now, contentRules(
		rules.Content{Event: ledger.EventCreated, Kind: ledger.KindUnit, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}},
		rules.Content{Event: ledger.EventDispatched, Require: []string{"plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner}},
		rules.Content{Event: ledger.EventReturned, Require: []string{"returned-items"}, Tell: []rules.Role{rules.RoleOwner}},
		rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason", "base"}, Tell: []rules.Role{rules.RoleAssignee}},
		rules.Content{Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}},
	))
	u := contentItem(f, ledger.KindUnit, 0, 80, "Count unit")
	f.in.Events[u][0].Reason = "create"
	contentItem(f, ledger.KindWorkItem, u, 0, "Work item")
	contentRecord(f, u, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: map[string]float64{"plan-declared-items": 1}})
	retID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix", Metrics: map[string]float64{"returned-items": 2}})
	subID := contentRecord(f, u, ledger.EventRecord{
		Event:   ledger.EventSubmitted,
		Commit:  "1111111",
		Base:    "2222222",
		Reason:  "done",
		Metrics: map[string]float64{"handled-items": 1},
	})
	appID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventApproved, At: now, OccurredAt: now})
	landID := contentRecord(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111", Base: "2222222"})
	f.in.Recheck[u] = true
	contentSetSize(f, subID, contentReadySize(30, 30, 0))
	contentSetSize(f, landID, contentReadySize(100, 0, 0))

	findings := judgeContentFindings(contentCheckInput{
		Items:    f.in.Items,
		Events:   f.in.Events,
		Sizes:    f.in.Sizes,
		Content:  f.in.Rules.Content,
		Describe: contentDescriber(f.in),
	})
	required, missing, mismatched := contentFindingCounts(findings)
	if required != 10 || missing != 1 || mismatched != 1 {
		t.Fatalf("counts = required %d, missing %d, mismatched %d; want 10, 1, 1", required, missing, mismatched)
	}

	var sawApproveMissing bool
	for _, finding := range findings {
		if finding.Event == appID && finding.Status == contentMissing {
			if !reflect.DeepEqual(finding.Basis, []string{"missing:reason"}) {
				t.Errorf("approval finding basis = %+v, want missing:reason", finding.Basis)
			}
			sawApproveMissing = true
		}
		if finding.Event == subID && finding.Status == contentMismatched {
			if !reflect.DeepEqual(finding.Basis, []string{fmt.Sprintf("return:%d:mismatch", retID)}) {
				t.Errorf("submission finding basis = %+v, want return:%d:mismatch", finding.Basis, retID)
			}
		}
	}
	if !sawApproveMissing {
		t.Errorf("missing approval finding not found in %+v", findings)
	}
}

// TestContentItemDescriptionFallback checks the description used when the index cannot describe an item.
func TestContentItemDescriptionFallback(t *testing.T) {
	t.Parallel()
	items := map[ledger.ItemID]ledger.Item{
		20: {ID: 20, Kind: ledger.KindUnit, Issue: 57, Title: "Fix check"},
		21: {ID: 21, Kind: ledger.KindWorkItem, Title: "Plain work"},
	}
	none := func(ledger.ItemID) string { return "" }
	cases := []struct {
		id   ledger.ItemID
		want string
	}{
		{20, "Unit #57 (Fix check)"},
		{21, "Work item 21 (Plain work)"},
		{22, "unit 22"},
	}
	for _, tc := range cases {
		if got := contentItemDescription(items, none, tc.id); got != tc.want {
			t.Errorf("contentItemDescription(%d) = %q, want %q", tc.id, got, tc.want)
		}
	}
}
