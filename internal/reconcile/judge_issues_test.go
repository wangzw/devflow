package reconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeIssuesNow() time.Time {
	return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
}

func judgeExpectedBasisTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func judgeIssuesRun(f *judgeFixture) judgement {
	return judgeIssues(f.in, newJudgeIndex(f.in))
}

func judgeIssuesAddIssue(f *judgeFixture, issue external.Issue) {
	f.in.Facts.Issues = append(f.in.Facts.Issues, issue)
}

func judgeIssuesSetIssueReopened(f *judgeFixture, number int, at time.Time) {
	for i := range f.in.Facts.Issues {
		if f.in.Facts.Issues[i].Number == number {
			f.in.Facts.Issues[i].ReopenedAt = at
			return
		}
	}
	panic(fmt.Sprintf("issue %d not found", number))
}

func judgeIssuesStep(f *judgeFixture, id ledger.ItemID, e ledger.EventRecord) time.Time {
	f.advance(time.Minute)
	e.At = f.in.Now
	f.record(id, e)
	return e.At
}

func judgeIssuesStartedUnit(f *judgeFixture, parent ledger.ItemID, issue int, title string) ledger.ItemID {
	u := f.item(ledger.KindUnit, parent, issue, title)
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	return u
}

func judgeIssuesLandedUnit(f *judgeFixture, parent ledger.ItemID, issue int, title string) (ledger.ItemID, time.Time) {
	u := f.item(ledger.KindUnit, parent, issue, title)
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
	prev := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "segment/x"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventLanded, Commit: "aaaaaaa"})
	return u, prev
}

func judgeIssuesCompletedUnit(f *judgeFixture, parent ledger.ItemID, issue int, title string) (ledger.ItemID, time.Time) {
	u := f.item(ledger.KindUnit, parent, issue, title)
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
	prev := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "aaaaaaa"})
	return u, prev
}

func judgeIssuesWithdrawnUnit(f *judgeFixture, parent ledger.ItemID, issue int, title string) (ledger.ItemID, time.Time) {
	u := f.item(ledger.KindUnit, parent, issue, title)
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	ended := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn})
	return u, ended
}

func judgeIssuesCompletedTask(f *judgeFixture, issue int, title string) (ledger.ItemID, time.Time) {
	task := f.item(ledger.KindTask, 0, issue, title)
	u := f.item(ledger.KindUnit, task, 0, "Unit under task")
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
	unitEnd := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "aaaaaaa"})
	judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventCompleted})
	return task, unitEnd
}

func judgeIssuesItemBasis(f *judgeFixture, id ledger.ItemID, reopened time.Time) string {
	var last ledger.EventID
	for _, e := range f.in.Events[id] {
		last = e.ID
	}
	return fmt.Sprintf("event:%d;reopened:%s", last, judgeExpectedBasisTime(reopened))
}

func judgeIssuesCandidates(j judgement, kind Kind, key string) []candidate {
	var out []candidate
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			out = append(out, c)
		}
	}
	return out
}

func judgeIssuesRequire(t *testing.T, j judgement, kind Kind, key string) candidate {
	t.Helper()
	cs := judgeIssuesCandidates(j, kind, key)
	if len(cs) != 1 {
		t.Fatalf("%s %q: got %d candidates, want 1", kind, key, len(cs))
	}
	return cs[0]
}

func judgeIssuesAbsent(t *testing.T, j judgement, kind Kind, key string) {
	t.Helper()
	if cs := judgeIssuesCandidates(j, kind, key); len(cs) != 0 {
		t.Errorf("%s %q: got %d candidates, want none", kind, key, len(cs))
	}
}

func judgeIssuesCountKind(j judgement, kind Kind) int {
	n := 0
	for _, c := range j.Found {
		if c.Kind == kind {
			n++
		}
	}
	return n
}

func judgeIssuesRolesEqual(a, b []rules.Role) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func judgeIssuesCheckCommon(t *testing.T, c candidate, project external.ProjectID, item ledger.ItemID, tell []rules.Role, basis string) {
	t.Helper()
	if c.Project != project {
		t.Errorf("%s %s: Project = %d, want %d", c.Kind, c.Key, c.Project, project)
	}
	if c.Item != item {
		t.Errorf("%s %s: Item = %d, want %d", c.Kind, c.Key, c.Item, item)
	}
	if !judgeIssuesRolesEqual(c.Tell, tell) {
		t.Errorf("%s %s: Tell = %v, want %v", c.Kind, c.Key, c.Tell, tell)
	}
	if c.Basis != basis {
		t.Errorf("%s %s: Basis = %q, want %q", c.Kind, c.Key, c.Basis, basis)
	}
	if len(c.Tips) != 0 {
		t.Errorf("%s %s: Tips = %v, want none", c.Kind, c.Key, c.Tips)
	}
	if len(c.Sources) != 1 || c.Sources[0] != external.SourceGitHub {
		t.Errorf("%s %s: Sources = %v, want github", c.Kind, c.Key, c.Sources)
	}
	if !c.Grace {
		t.Errorf("%s %s: Grace = false, want true", c.Kind, c.Key)
	}
}

func judgeIssuesContains(t *testing.T, c candidate, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(c.Text, p) {
			t.Errorf("%s %s: Text %q does not contain %q", c.Kind, c.Key, c.Text, p)
		}
	}
}

func judgeIssuesFrozenHas(j judgement, want candidateKey) bool {
	for _, k := range j.Frozen {
		if k == want {
			return true
		}
	}
	return false
}

// TestJudgeIssuesUnrecorded checks open issues without items, including reopened times and project-wide owners.
func TestJudgeIssuesUnrecorded(t *testing.T) {
	t.Parallel()
	now := judgeIssuesNow()
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{StatusLabels: []string{"in-progress"}}
	f.item(ledger.KindUnit, 0, 44, "Recorded unit")
	reopenAt := time.Date(2026, 1, 2, 11, 4, 5, 123000000, time.FixedZone("CST", 8*3600))
	judgeIssuesAddIssue(f, external.Issue{Number: 44, Title: "Recorded unit", Open: true})
	judgeIssuesAddIssue(f, external.Issue{Number: 45, Title: "newly opened issue", Open: true})
	judgeIssuesAddIssue(f, external.Issue{Number: 46, Title: "reopened issue", Open: true, ReopenedAt: reopenAt})
	judgeIssuesAddIssue(f, external.Issue{Number: 47, Title: "closed issue", Open: false})

	j := judgeIssuesRun(f)
	if len(j.Found) != 2 {
		t.Fatalf("Found = %d candidates, want 2: %+v", len(j.Found), j.Found)
	}
	if len(j.Frozen) != 0 {
		t.Errorf("Frozen = %+v, want none", j.Frozen)
	}

	c45 := judgeIssuesRequire(t, j, KindIssueUnrecorded, "issue/45")
	judgeIssuesCheckCommon(t, c45, f.in.Project.ID, 0, []rules.Role{rules.RoleOwner}, "reopened:-")
	judgeIssuesContains(t, c45, "example/app#45", "newly opened issue", "is open")

	c46 := judgeIssuesRequire(t, j, KindIssueUnrecorded, "issue/46")
	judgeIssuesCheckCommon(t, c46, f.in.Project.ID, 0, []rules.Role{rules.RoleOwner}, "reopened:2026-01-02T03:04:05.123Z")
	judgeIssuesContains(t, c46, "example/app#46", "reopened issue", "is open")
	judgeIssuesAbsent(t, j, KindIssueUnrecorded, "issue/44")
	judgeIssuesAbsent(t, j, KindIssueUnrecorded, "issue/47")
}

// TestJudgeIssuesClosedEarly checks an unfinished item whose issue is closed and uses the latest event for Basis.
func TestJudgeIssuesClosedEarly(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeIssuesNow())
	f.in.Rules = &rules.Rules{}
	reopenAt := f.in.Now.Add(-time.Hour)

	uOpen := f.item(ledger.KindUnit, 0, 50, "Unit with open issue")
	uClosed := f.item(ledger.KindUnit, 0, 51, "Unit with closed issue")
	judgeIssuesStep(f, uClosed, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, uClosed, ledger.EventRecord{Event: ledger.EventReplanned})
	uEnded, _ := judgeIssuesLandedUnit(f, 0, 52, "Landed unit")
	uMissing := f.item(ledger.KindUnit, 0, 53, "Unit with issue outside snapshot")
	judgeIssuesStep(f, uMissing, ledger.EventRecord{Event: ledger.EventDispatched})

	judgeIssuesAddIssue(f, external.Issue{Number: 50, Title: "open", Open: true})
	judgeIssuesAddIssue(f, external.Issue{Number: 51, Title: "closed", Open: false, ReopenedAt: reopenAt})
	judgeIssuesAddIssue(f, external.Issue{Number: 52, Title: "Landed", Open: false})

	j := judgeIssuesRun(f)
	if len(j.Found) != 1 {
		t.Fatalf("Found = %d candidates, want 1: %+v", len(j.Found), j.Found)
	}
	if len(j.Frozen) != 0 {
		t.Errorf("Frozen = %+v, want none", j.Frozen)
	}
	c := judgeIssuesRequire(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", uClosed))
	judgeIssuesCheckCommon(t, c, f.in.Project.ID, uClosed, []rules.Role{rules.RoleOwner},
		judgeIssuesItemBasis(f, uClosed, reopenAt))
	desc := newJudgeIndex(f.in).describe(uClosed)
	judgeIssuesContains(t, c, desc, "Dispatched", "its issue is closed")
	judgeIssuesAbsent(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", uOpen))
	judgeIssuesAbsent(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", uEnded))
	judgeIssuesAbsent(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", uMissing))
}

// TestJudgeIssuesLeftOpenAndReopened checks ended items with open issues, receivers, and the reopened partition.
func TestJudgeIssuesLeftOpenAndReopened(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeIssuesNow())
	f.in.Rules = &rules.Rules{}

	landed, _ := judgeIssuesLandedUnit(f, 0, 60, "Landed unit")
	completed, _ := judgeIssuesCompletedUnit(f, 0, 61, "Completed unit")
	withdrawn, _ := judgeIssuesWithdrawnUnit(f, 0, 62, "Withdrawn unit")
	task, _ := judgeIssuesCompletedTask(f, 63, "Completed task")
	reopenedCompleted, completedPrev := judgeIssuesCompletedUnit(f, 0, 64, "Reopened completed unit")
	reopenedCompletedAt := completedPrev.Add(time.Second)
	reopenedLanded, landedPrev := judgeIssuesLandedUnit(f, 0, 65, "Reopened landed unit")
	reopenedLandedAt := landedPrev.Add(time.Second)
	closedEnded, _ := judgeIssuesLandedUnit(f, 0, 66, "Landed and closed")
	unended := f.item(ledger.KindUnit, 0, 67, "Unfinished unit")

	for _, n := range []int{60, 61, 62, 63} {
		judgeIssuesAddIssue(f, external.Issue{Number: n, Title: fmt.Sprintf("issue %d", n), Open: true})
	}
	judgeIssuesAddIssue(f, external.Issue{Number: 64, Title: "issue 64", Open: true, ReopenedAt: reopenedCompletedAt})
	judgeIssuesAddIssue(f, external.Issue{Number: 65, Title: "issue 65", Open: true, ReopenedAt: reopenedLandedAt})
	judgeIssuesAddIssue(f, external.Issue{Number: 66, Title: "issue 66", Open: false})
	judgeIssuesAddIssue(f, external.Issue{Number: 67, Title: "issue 67", Open: true})

	j := judgeIssuesRun(f)
	if len(j.Found) != 6 {
		t.Fatalf("Found = %d candidates, want 6: %+v", len(j.Found), j.Found)
	}

	cases := []struct {
		id     ledger.ItemID
		tell   []rules.Role
		status string
		parts  []string
	}{
		{landed, []rules.Role{rules.RoleAssignee}, "Landed", []string{"is still open"}},
		{completed, []rules.Role{rules.RoleAssignee}, "Completed", []string{"is still open"}},
		{withdrawn, []rules.Role{rules.RoleOwner}, "Withdrawn", []string{"is still open"}},
		{task, []rules.Role{rules.RoleOwner}, "Completed", []string{"is still open"}},
	}
	for _, tc := range cases {
		c := judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", tc.id))
		judgeIssuesCheckCommon(t, c, f.in.Project.ID, tc.id, tc.tell, judgeIssuesItemBasis(f, tc.id, time.Time{}))
		desc := newJudgeIndex(f.in).describe(tc.id)
		judgeIssuesContains(t, c, append([]string{desc, tc.status}, tc.parts...)...)
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", tc.id))
	}

	for _, tc := range []struct {
		id         ledger.ItemID
		reopenedAt time.Time
		status     string
	}{
		{reopenedCompleted, reopenedCompletedAt, "Completed"},
		{reopenedLanded, reopenedLandedAt, "Landed"},
	} {
		c := judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", tc.id))
		judgeIssuesCheckCommon(t, c, f.in.Project.ID, tc.id, []rules.Role{rules.RoleOwner},
			judgeIssuesItemBasis(f, tc.id, tc.reopenedAt))
		desc := newJudgeIndex(f.in).describe(tc.id)
		judgeIssuesContains(t, c, desc, tc.status, "was closed and reopened", clock.Local(tc.reopenedAt).Format(time.RFC3339))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", tc.id))
	}

	judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", closedEnded))
	judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", unended))
	judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", closedEnded))
	judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", unended))
	judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", landed))
}

// TestJudgeIssuesReopenedTextLocalTime checks that the reopening time in Text
// uses the local timezone with RFC 3339 while Basis stays UTC with fractional seconds.
func TestJudgeIssuesReopenedTextLocalTime(t *testing.T) {
	original := time.Local
	time.Local = time.FixedZone("test+08", 8*60*60)
	t.Cleanup(func() { time.Local = original })

	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	f := newJudgeFixture(now)
	unit, _ := judgeIssuesLandedUnit(f, 0, 50, "Timezone unit")
	reopened := time.Date(2026, 2, 3, 8, 30, 0, 123456789, time.UTC)
	judgeIssuesAddIssue(f, external.Issue{Number: 50, Title: "Timezone unit", Open: true, ReopenedAt: reopened})
	j := judgeIssuesRun(f)
	c := judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", unit))
	if want := fmt.Sprintf("event:%d;reopened:2026-02-03T08:30:00.123456789Z", lastEventID(f, unit)); c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	if want := "most recently reopened at 2026-02-03T16:30:00+08:00"; !strings.Contains(c.Text, want) {
		t.Errorf("Text = %q, want %q", c.Text, want)
	}
	if strings.Contains(c.Text, "2026-02-03T08:30:00") || strings.Contains(c.Text, ".123456789") {
		t.Errorf("Text = %q, want local time without fractional seconds", c.Text)
	}
}

func lastEventID(f *judgeFixture, id ledger.ItemID) ledger.EventID {
	events := f.in.Events[id]
	return events[len(events)-1].ID
}

// TestJudgeIssuesReopenedReference checks the comparison time for every kind of ended item.
func TestJudgeIssuesReopenedReference(t *testing.T) {
	t.Parallel()

	t.Run("landed unit", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		u, prev := judgeIssuesLandedUnit(f, 0, 70, "Landed unit")
		judgeIssuesAddIssue(f, external.Issue{Number: 70, Title: "issue", Open: true})

		judgeIssuesSetIssueReopened(f, 70, prev)
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))

		judgeIssuesSetIssueReopened(f, 70, prev.Add(time.Nanosecond))
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
	})

	t.Run("completed unit", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		u, prev := judgeIssuesCompletedUnit(f, 0, 71, "Completed unit")
		judgeIssuesAddIssue(f, external.Issue{Number: 71, Title: "issue", Open: true})
		it, _ := newJudgeIndex(f.in).item(u)
		reopenAt := prev.Add(time.Second)
		if !reopenAt.Before(it.EndedAt) {
			t.Fatalf("test setup: reopen time %v is not before end %v", reopenAt, it.EndedAt)
		}

		judgeIssuesSetIssueReopened(f, 71, reopenAt)
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
	})

	t.Run("withdrawn unit", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		u := f.item(ledger.KindUnit, 0, 72, "Withdrawn unit")
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		startAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		withdrawAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventWithdrawn})
		judgeIssuesAddIssue(f, external.Issue{Number: 72, Title: "issue", Open: true})

		judgeIssuesSetIssueReopened(f, 72, startAt.Add(time.Second))
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))

		judgeIssuesSetIssueReopened(f, 72, withdrawAt.Add(time.Nanosecond))
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
	})

	t.Run("completed task with units", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		task, unitEnd := judgeIssuesCompletedTask(f, 73, "Completed task")
		judgeIssuesAddIssue(f, external.Issue{Number: 73, Title: "issue", Open: true})

		judgeIssuesSetIssueReopened(f, 73, unitEnd)
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))

		judgeIssuesSetIssueReopened(f, 73, unitEnd.Add(time.Nanosecond))
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
	})

	t.Run("completed task without units uses latest start", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		task := f.item(ledger.KindTask, 0, 74, "Task without units")
		reopenAt := judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventReopened})
		judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventCompleted})
		judgeIssuesAddIssue(f, external.Issue{Number: 74, Title: "issue", Open: true})

		judgeIssuesSetIssueReopened(f, 74, reopenAt)
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))

		judgeIssuesSetIssueReopened(f, 74, reopenAt.Add(time.Nanosecond))
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
	})

	t.Run("completed task clamps units ended time to task end", func(t *testing.T) {
		now := judgeIssuesNow()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		task := f.item(ledger.KindTask, 0, 75, "Task ended before its unit")
		taskEnd := now.Add(5 * time.Minute)
		u := f.item(ledger.KindUnit, task, 0, "Unit")
		f.record(u, ledger.EventRecord{Event: ledger.EventDispatched, At: now.Add(time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventStarted, At: now.Add(2 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(3 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, At: now.Add(4 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventCompleted, At: now.Add(10 * time.Minute)})
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, At: taskEnd})
		f.advance(20 * time.Minute)
		judgeIssuesAddIssue(f, external.Issue{Number: 75, Title: "issue", Open: true})

		judgeIssuesSetIssueReopened(f, 75, taskEnd)
		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))

		judgeIssuesSetIssueReopened(f, 75, taskEnd.Add(time.Minute))
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
	})
}

// TestJudgeIssuesBackfilledPreviousEvent checks that a backfilled status event is skipped when choosing the comparison time.
func TestJudgeIssuesBackfilledPreviousEvent(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeIssuesNow())
	f.in.Rules = &rules.Rules{}
	u := f.item(ledger.KindUnit, 0, 80, "Backfilled unit")
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	submittedAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventReturned, Backfilled: true})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Backfilled: true, Commit: "aaaaaaa"})
	judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "aaaaaaa"})
	judgeIssuesAddIssue(f, external.Issue{Number: 80, Title: "issue", Open: true})

	judgeIssuesSetIssueReopened(f, 80, submittedAt.Add(30*time.Second))
	j := judgeIssuesRun(f)
	judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
	judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))

	judgeIssuesSetIssueReopened(f, 80, submittedAt)
	j = judgeIssuesRun(f)
	judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
	judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
}

// TestJudgeIssuesStateMismatch checks status-label matching, rule selection, receivers, and missing rules.
func TestJudgeIssuesStateMismatch(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeIssuesNow())
	f.in.Rules = &rules.Rules{
		StatusLabels: []string{"in-progress", "needs-info", "needs-acceptance"},
		IssueState: []rules.IssueState{
			{Event: "created", Kind: ledger.KindUnit, States: []string{rules.StateNone}, By: rules.RoleOwner},
			{Event: "started", Kind: ledger.KindUnit, States: []string{"in-progress"}, By: rules.RoleAssignee},
			{Event: "submitted", Kind: ledger.KindUnit, States: []string{"needs-acceptance"}, By: rules.RoleAssignee},
			{Event: "created", Kind: ledger.KindTask, States: []string{rules.StateNone}, By: rules.RoleOwner},
			{Event: "reopened", Kind: ledger.KindTask, States: []string{rules.StateNone}, By: rules.RoleOwner},
			{Event: rules.UnitDispatched, Kind: ledger.KindTask, States: []string{"in-progress", "needs-acceptance"}, By: rules.RoleOwner},
		},
	}

	uNoLabels := judgeIssuesStartedUnit(f, 0, 90, "No labels")
	judgeIssuesAddIssue(f, external.Issue{Number: 90, Title: "No labels", Open: true})

	uCase := judgeIssuesStartedUnit(f, 0, 91, "Different case")
	judgeIssuesAddIssue(f, external.Issue{Number: 91, Title: "Different case", Open: true, StateLabels: []string{"In-Progress"}})

	uExtra := judgeIssuesStartedUnit(f, 0, 92, "Extra label")
	judgeIssuesAddIssue(f, external.Issue{Number: 92, Title: "Extra label", Open: true, StateLabels: []string{"in-progress", "bug"}})

	uWrong := judgeIssuesStartedUnit(f, 0, 93, "Mismatched label")
	judgeIssuesAddIssue(f, external.Issue{Number: 93, Title: "Mismatched label", Open: true, StateLabels: []string{"needs-info"}})

	uTwo := judgeIssuesStartedUnit(f, 0, 94, "Two state labels")
	judgeIssuesAddIssue(f, external.Issue{Number: 94, Title: "Two state labels", Open: true, StateLabels: []string{"needs-info", "in-progress"}})

	uNoRule := f.item(ledger.KindUnit, 0, 95, "No rule for this status")
	judgeIssuesStep(f, uNoRule, ledger.EventRecord{Event: ledger.EventDispatched})
	judgeIssuesStep(f, uNoRule, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	judgeIssuesStep(f, uNoRule, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
	judgeIssuesAddIssue(f, external.Issue{Number: 95, Title: "No rule for this status", Open: true, StateLabels: []string{"needs-info"}})

	uClosed := judgeIssuesStartedUnit(f, 0, 96, "Unit with closed issue")
	judgeIssuesAddIssue(f, external.Issue{Number: 96, Title: "Unit with closed issue", Open: false, StateLabels: []string{"needs-info"}})

	uEnded, _ := judgeIssuesCompletedUnit(f, 0, 97, "Ended unit")
	judgeIssuesAddIssue(f, external.Issue{Number: 97, Title: "Ended unit", Open: true, StateLabels: []string{"needs-info"}})

	uNoneOK := f.item(ledger.KindUnit, 0, 98, "No labels and allowed by rule")
	judgeIssuesAddIssue(f, external.Issue{Number: 98, Title: "No labels and allowed by rule", Open: true})

	uNoneBad := f.item(ledger.KindUnit, 0, 99, "Rule allows none but has a label")
	judgeIssuesAddIssue(f, external.Issue{Number: 99, Title: "Rule allows none but has a label", Open: true, StateLabels: []string{"in-progress"}})

	j := judgeIssuesRun(f)
	if got := judgeIssuesCountKind(j, KindIssueStateMismatch); got != 4 {
		t.Fatalf("issue-state-mismatch candidates = %d, want 4: %+v", got, j.Found)
	}
	if len(j.Frozen) != 0 {
		t.Errorf("Frozen = %+v, want none", j.Frozen)
	}

	cNoLabels := judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uNoLabels))
	judgeIssuesCheckCommon(t, cNoLabels, f.in.Project.ID, uNoLabels, []rules.Role{rules.RoleAssignee},
		judgeIssuesItemBasis(f, uNoLabels, time.Time{}))
	judgeIssuesContains(t, cNoLabels, newJudgeIndex(f.in).describe(uNoLabels), "In progress", "the issue has no state labels", "rules allow in-progress")

	cWrong := judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uWrong))
	judgeIssuesContains(t, cWrong, "needs-info", "rules allow in-progress")

	cTwo := judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uTwo))
	judgeIssuesContains(t, cTwo, "in-progress, needs-info", "rules allow in-progress")

	cNoneBad := judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", uNoneBad))
	judgeIssuesCheckCommon(t, cNoneBad, f.in.Project.ID, uNoneBad, []rules.Role{rules.RoleOwner},
		judgeIssuesItemBasis(f, uNoneBad, time.Time{}))
	judgeIssuesContains(t, cNoneBad, "Created", "issue state labels are in-progress", "rules allow no state labels")

	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uCase))
	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uExtra))
	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/approved", uNoRule))
	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uClosed))
	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/started", uEnded))
	judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", uNoneOK))
	judgeIssuesRequire(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", uClosed))
	judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", uEnded))
}

// TestJudgeIssuesUnitDispatched checks rule precedence and key changes as a task is created, dispatched, and reopened.
func TestJudgeIssuesUnitDispatched(t *testing.T) {
	t.Parallel()
	newRules := func() *rules.Rules {
		return &rules.Rules{
			StatusLabels: []string{"in-progress", "needs-acceptance", "needs-info"},
			IssueState: []rules.IssueState{
				{Event: "created", Kind: ledger.KindTask, States: []string{rules.StateNone}, By: rules.RoleOwner},
				{Event: "reopened", Kind: ledger.KindTask, States: []string{rules.StateNone}, By: rules.RoleOwner},
				{Event: rules.UnitDispatched, Kind: ledger.KindTask, States: []string{"in-progress", "needs-acceptance"}, By: rules.RoleOwner},
			},
		}
	}

	t.Run("task from created to dispatched to reopened", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = newRules()
		task := f.item(ledger.KindTask, 0, 110, "Task")
		judgeIssuesAddIssue(f, external.Issue{Number: 110, Title: "Task", Open: true, StateLabels: []string{"needs-info"}})

		j := judgeIssuesRun(f)
		c := judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", task))
		judgeIssuesContains(t, c, "Created", "rules allow no state labels")

		unit := f.item(ledger.KindUnit, task, 0, "First unit")
		j = judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", task))

		judgeIssuesStep(f, unit, ledger.EventRecord{Event: ledger.EventDispatched})
		j = judgeIssuesRun(f)
		c = judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/%s", task, rules.UnitDispatched))
		judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", task))
		judgeIssuesContains(t, c, "Created", "rules allow in-progress, needs-acceptance")

		judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventReopened})
		j = judgeIssuesRun(f)
		c = judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/reopened", task))
		judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/%s", task, rules.UnitDispatched))
		judgeIssuesContains(t, c, "Reopened", "rules allow no state labels")
	})

	t.Run("backfilled dispatch counts", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = newRules()
		task := f.item(ledger.KindTask, 0, 111, "Backfilled task")
		unit := f.item(ledger.KindUnit, task, 0, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Backfilled: true})
		judgeIssuesAddIssue(f, external.Issue{Number: 111, Title: "Backfilled task", Open: true, StateLabels: []string{"needs-info"}})

		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/%s", task, rules.UnitDispatched))
		judgeIssuesAbsent(t, j, KindIssueStateMismatch, fmt.Sprintf("item/%d/created", task))
	})
}

// TestJudgeIssuesUnitDispatchedBoundary checks that task start boundaries use the lowest event ID of the start and later events.
func TestJudgeIssuesUnitDispatchedBoundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		taskEvents []ledger.EventRecord
		dispatchID ledger.EventID
		want       bool
	}{
		{
			name: "backfilled reopened before lower task event",
			taskEvents: []ledger.EventRecord{
				{ID: 1, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 5, Event: ledger.EventReopened, Backfilled: true, ChangesStatus: true},
				{ID: 3, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			dispatchID: 4,
			want:       true,
		},
		{
			name: "backfilled created before lower task event",
			taskEvents: []ledger.EventRecord{
				{ID: 5, Event: ledger.EventCreated, Backfilled: true, ChangesStatus: true},
				{ID: 3, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			dispatchID: 4,
			want:       true,
		},
		{
			name: "dispatch below anchor",
			taskEvents: []ledger.EventRecord{
				{ID: 5, Event: ledger.EventCreated, ChangesStatus: true},
			},
			dispatchID: 4,
			want:       false,
		},
		{
			name: "dispatch before boundary",
			taskEvents: []ledger.EventRecord{
				{ID: 1, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 5, Event: ledger.EventReopened, Backfilled: true, ChangesStatus: true},
				{ID: 4, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			dispatchID: 3,
			want:       false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newJudgeIndex(judgeInput{
				Items: []ledger.Item{
					{ID: 1, Kind: ledger.KindTask},
					{ID: 2, Kind: ledger.KindUnit, Parent: 1},
				},
				Events: map[ledger.ItemID][]ledger.EventRecord{
					1: tc.taskEvents,
					2: {
						{ID: 2, Event: ledger.EventCreated, ChangesStatus: true},
						{ID: tc.dispatchID, Event: ledger.EventDispatched},
					},
				},
			})
			if got := issueJudgeUnitDispatched(x, 1); got != tc.want {
				t.Errorf("issueJudgeUnitDispatched(1) = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestJudgeIssuesMissingIssueAndFreeze checks missing issues, rules freezing, and github readability.
func TestJudgeIssuesMissingIssueAndFreeze(t *testing.T) {
	t.Parallel()

	t.Run("missing issue is neither reported nor frozen", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{
			StatusLabels: []string{"in-progress"},
			IssueState: []rules.IssueState{
				{Event: "created", Kind: ledger.KindUnit, States: []string{rules.StateNone}, By: rules.RoleOwner},
			},
		}
		f.item(ledger.KindUnit, 0, 120, "issue not in snapshot")
		judgeIssuesAddIssue(f, external.Issue{Number: 121, Title: "Closed", Open: false})

		j := judgeIssuesRun(f)
		if len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Errorf("got Found=%+v Frozen=%+v, want none", j.Found, j.Frozen)
		}
	})

	t.Run("nil rules freeze only state mismatch", func(t *testing.T) {
		now := judgeIssuesNow()
		f := newJudgeFixture(now)
		f.item(ledger.KindUnit, 0, 130, "Unfinished")
		closedUnit := f.item(ledger.KindUnit, 0, 131, "Closed issue")
		judgeIssuesStep(f, closedUnit, ledger.EventRecord{Event: ledger.EventDispatched})
		ended, _ := judgeIssuesLandedUnit(f, 0, 132, "Landed")
		judgeIssuesAddIssue(f, external.Issue{Number: 130, Title: "Unfinished", Open: true, StateLabels: []string{"in-progress"}})
		judgeIssuesAddIssue(f, external.Issue{Number: 131, Title: "Closed issue", Open: false})
		judgeIssuesAddIssue(f, external.Issue{Number: 132, Title: "Landed", Open: true})
		judgeIssuesAddIssue(f, external.Issue{Number: 133, Title: "Unregistered", Open: true})

		j := judgeIssuesRun(f)
		if len(j.Frozen) != 1 || j.Frozen[0] != (candidateKey{Kind: KindIssueStateMismatch}) {
			t.Fatalf("Frozen = %+v, want only %s with an empty key", j.Frozen, KindIssueStateMismatch)
		}
		if len(j.Found) != 3 {
			t.Fatalf("Found = %d candidates, want 3: %+v", len(j.Found), j.Found)
		}
		judgeIssuesRequire(t, j, KindIssueClosedEarly, fmt.Sprintf("item/%d", closedUnit))
		judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", ended))
		judgeIssuesRequire(t, j, KindIssueUnrecorded, "issue/133")
		if got := judgeIssuesCountKind(j, KindIssueStateMismatch); got != 0 {
			t.Errorf("issue-state-mismatch candidates = %d, want 0", got)
		}
	})

	t.Run("empty non-nil rules do not freeze", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		f.item(ledger.KindUnit, 0, 140, "No rule")
		judgeIssuesAddIssue(f, external.Issue{Number: 140, Title: "No rule", Open: true, StateLabels: []string{"in-progress"}})

		j := judgeIssuesRun(f)
		if len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Errorf("got Found=%+v Frozen=%+v, want none", j.Found, j.Frozen)
		}
	})

	t.Run("github unreadable freezes all five kinds", func(t *testing.T) {
		cases := []struct {
			name   string
			unread func(f *judgeFixture, now time.Time)
		}{
			{"never read", func(f *judgeFixture, now time.Time) {
				delete(f.in.Facts.ReadAt, external.SourceGitHub)
			}},
			{"ongoing outage", func(f *judgeFixture, now time.Time) {
				f.in.Outages = []external.Outage{{Source: external.SourceGitHub, From: now.Add(-time.Minute)}}
			}},
			{"read before gap end", func(f *judgeFixture, now time.Time) {
				f.in.Facts.ReadAt[external.SourceGitHub] = now.Add(-2 * time.Minute)
				f.in.Gaps = []ledger.Span{{From: now.Add(-time.Minute), To: now.Add(-time.Second)}}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				now := judgeIssuesNow()
				f := newJudgeFixture(now)
				f.in.Rules = &rules.Rules{StatusLabels: []string{"in-progress"}}
				f.item(ledger.KindUnit, 0, 150, "Unit in snapshot")
				judgeIssuesAddIssue(f, external.Issue{Number: 150, Title: "Unit in snapshot", Open: true, StateLabels: []string{"needs-info"}})
				judgeIssuesAddIssue(f, external.Issue{Number: 151, Title: "Unregistered", Open: true})
				tc.unread(f, now)

				j := judgeIssuesRun(f)
				if len(j.Found) != 0 {
					t.Errorf("Found = %+v, want none", j.Found)
				}
				if len(j.Frozen) != 5 {
					t.Fatalf("Frozen = %+v, want 5 entries", j.Frozen)
				}
				for _, kind := range issueJudgeKinds {
					if !judgeIssuesFrozenHas(j, candidateKey{Kind: kind}) {
						t.Errorf("Frozen %+v missing %s with empty key", j.Frozen, kind)
					}
				}
			})
		}
	})

	t.Run("remote outage does not freeze issue checks", func(t *testing.T) {
		now := judgeIssuesNow()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(-time.Minute)}}
		judgeIssuesAddIssue(f, external.Issue{Number: 152, Title: "Unregistered", Open: true})

		j := judgeIssuesRun(f)
		judgeIssuesRequire(t, j, KindIssueUnrecorded, "issue/152")
		if len(j.Frozen) != 0 {
			t.Errorf("Frozen = %+v, want none", j.Frozen)
		}
	})
}

// TestJudgeIssuesFixedCases checks the three fixed issue cases from the testing design.
func TestJudgeIssuesFixedCases(t *testing.T) {
	t.Parallel()

	t.Run("approved unit without commit reopened during gap then completed", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		u := f.item(ledger.KindUnit, 0, 160, "Unit without commit")
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted})
		approvedAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Gaps = []ledger.Span{{From: approvedAt.Add(time.Minute), To: approvedAt.Add(2 * time.Hour)}}
		reopenAt := approvedAt.Add(time.Hour)
		judgeIssuesAddIssue(f, external.Issue{Number: 160, Title: "Unit without commit", Open: true, ReopenedAt: reopenAt})
		f.in.Now = approvedAt.Add(2 * time.Hour)
		f.in.Facts.ReadAt[external.SourceGitHub] = f.in.Now
		completedAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted})

		j := judgeIssuesRun(f)
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("got Found=%+v Frozen=%+v, want one reopened candidate", j.Found, j.Frozen)
		}
		c := judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", u))
		judgeIssuesCheckCommon(t, c, f.in.Project.ID, u, []rules.Role{rules.RoleOwner},
			judgeIssuesItemBasis(f, u, reopenAt))
		if gt := c.Basis; gt != fmt.Sprintf("event:%d;reopened:%s", newJudgeIndex(f.in).lastEvent(u), judgeExpectedBasisTime(reopenAt)) {
			t.Errorf("Basis = %q", gt)
		}
		judgeIssuesContains(t, c, "Completed", "was closed and reopened")
		if !completedAt.After(approvedAt) {
			t.Fatalf("test setup: completion time %v not after approval %v", completedAt, approvedAt)
		}
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", u))
	})

	t.Run("task issue reopened during gap then completed", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		task := f.item(ledger.KindTask, 0, 161, "Task")
		u := f.item(ledger.KindUnit, task, 0, "Unit")
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
		unitEnd := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "aaaaaaa"})
		f.in.Gaps = []ledger.Span{{From: unitEnd.Add(time.Minute), To: unitEnd.Add(2 * time.Hour)}}
		reopenAt := unitEnd.Add(time.Hour)
		judgeIssuesAddIssue(f, external.Issue{Number: 161, Title: "Task", Open: true, ReopenedAt: reopenAt})
		f.in.Now = unitEnd.Add(2 * time.Hour)
		f.in.Facts.ReadAt[external.SourceGitHub] = f.in.Now
		judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventCompleted})

		j := judgeIssuesRun(f)
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("got Found=%+v Frozen=%+v, want one reopened candidate", j.Found, j.Frozen)
		}
		c := judgeIssuesRequire(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))
		judgeIssuesCheckCommon(t, c, f.in.Project.ID, task, []rules.Role{rules.RoleOwner},
			judgeIssuesItemBasis(f, task, reopenAt))
		judgeIssuesContains(t, c, "Completed", "was closed and reopened")
		judgeIssuesAbsent(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
	})

	t.Run("task reopened unit ends again then completed with issue open", func(t *testing.T) {
		f := newJudgeFixture(judgeIssuesNow())
		f.in.Rules = &rules.Rules{}
		task := f.item(ledger.KindTask, 0, 162, "Reopened task")
		u := f.item(ledger.KindUnit, task, 0, "Unit")
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "aaaaaaa"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "aaaaaaa"})
		judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventCompleted})

		taskReopenAt := judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventReopened})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventReopened})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventDispatched})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "bbbbbbb"})
		judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventApproved, Commit: "bbbbbbb"})
		unitReendAt := judgeIssuesStep(f, u, ledger.EventRecord{Event: ledger.EventCompleted, Commit: "bbbbbbb"})
		judgeIssuesStep(f, task, ledger.EventRecord{Event: ledger.EventCompleted})
		judgeIssuesAddIssue(f, external.Issue{Number: 162, Title: "Reopened task", Open: true, ReopenedAt: taskReopenAt})
		if !unitReendAt.After(taskReopenAt) {
			t.Fatalf("test setup: unit end %v not after task reopen %v", unitReendAt, taskReopenAt)
		}

		j := judgeIssuesRun(f)
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("got Found=%+v Frozen=%+v, want one left-open candidate", j.Found, j.Frozen)
		}
		c := judgeIssuesRequire(t, j, KindIssueLeftOpen, fmt.Sprintf("item/%d", task))
		judgeIssuesCheckCommon(t, c, f.in.Project.ID, task, []rules.Role{rules.RoleOwner},
			judgeIssuesItemBasis(f, task, taskReopenAt))
		judgeIssuesContains(t, c, "Completed", "is still open")
		judgeIssuesAbsent(t, j, KindIssueReopened, fmt.Sprintf("item/%d", task))
	})
}
