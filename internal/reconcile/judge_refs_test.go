package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeRefsNow() time.Time {
	return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
}

func judgeRefsWant(t *testing.T, j judgement, kind Kind, key string) candidate {
	t.Helper()
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			return c
		}
	}
	t.Fatalf("candidate %s %q not found; got %s", kind, key, judgeRefsFoundKeys(j))
	return candidate{}
}

func judgeRefsAbsent(t *testing.T, j judgement, kind Kind, key string) {
	t.Helper()
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			t.Fatalf("unexpected candidate %s %q: %+v", kind, key, c)
		}
	}
}

func judgeRefsFoundKeys(j judgement) string {
	sigs := make([]string, len(j.Found))
	for i, c := range j.Found {
		sigs[i] = fmt.Sprintf("%s:%s", c.Kind, c.Key)
	}
	return "[" + strings.Join(sigs, ", ") + "]"
}

func judgeRefsFrozenSig(j judgement) []string {
	sigs := make([]string, len(j.Frozen))
	for i, k := range j.Frozen {
		sigs[i] = fmt.Sprintf("%s:%s", k.Kind, k.Key)
	}
	return sigs
}

func judgeRefsSameStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
}

func judgeRefsSameSources(t *testing.T, got, want []external.Source) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Sources = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Sources = %v, want %v", got, want)
		}
	}
}

func judgeRefsSameRoles(t *testing.T, got, want []rules.Role) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Tell = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Tell = %v, want %v", got, want)
		}
	}
}

// TestJudgeRefsUnrecorded checks unrecorded branches, worktrees and pull
// requests, their grouping, basis times, recipients and sources.
func TestJudgeRefsUnrecorded(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	appeared := now.Add(-2 * time.Hour)
	f.in.Facts.Branches = []external.Branch{
		{
			Name:       "feature/new",
			AppearedAt: appeared,
			Places: []external.Place{
				{Remote: true, Commit: "a"},
				{Clone: "/c2", Commit: "a"},
				{Clone: "/c1", Commit: "a"},
			},
		},
		{Name: "main", AppearedAt: now, Places: []external.Place{{Remote: true}}},
		{Name: "feature/ok", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	f.in.Facts.Worktrees = []external.Worktree{
		{Path: "/w/new", Clone: "/c1", Branch: "feature/new", Commit: "a", AppearedAt: now.Add(-3 * time.Hour)},
		{Path: "/w/main", Clone: "/c1", Branch: "main", Commit: "a", AppearedAt: now},
	}
	f.in.Facts.PullRequests = []external.PullRequest{
		{Number: 12, Branch: "feature/new", Commit: "a", AppearedAt: now.Add(-time.Hour)},
		{Number: 13, Branch: "feature/ok", Commit: "a", AppearedAt: now},
	}
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/ok"})

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 1 {
		t.Fatalf("Found = %s, want only branch/feature/new", judgeRefsFoundKeys(j))
	}
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %v, want none", judgeRefsFrozenSig(j))
	}
	c := judgeRefsWant(t, j, KindRefUnrecorded, "branch/feature/new")
	if c.Project != f.in.Project.ID || c.Item != 0 {
		t.Errorf("Project, Item = %d, %d; want %d, 0", c.Project, c.Item, f.in.Project.ID)
	}
	judgeRefsSameRoles(t, c.Tell, []rules.Role{rules.RoleOwner})
	if want := "appeared:" + judgeExpectedBasisTime(appeared); c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	judgeRefsSameSources(t, c.Sources, []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone})
	if !c.Grace {
		t.Errorf("Grace = false, want true")
	}
	for _, part := range []string{"feature/new", "remote", "/c1", "/c2", "/w/new", "#12"} {
		if !strings.Contains(c.Text, part) {
			t.Errorf("Text = %q, missing %q", c.Text, part)
		}
	}
	if strings.Contains(c.Text, "/w/main") || strings.Contains(c.Text, "#13") {
		t.Errorf("Text = %q includes unrelated worktree or pull request", c.Text)
	}
	judgeRefsAbsent(t, j, KindRefUnrecorded, "branch/main")
	judgeRefsAbsent(t, j, KindRefUnrecorded, "branch/feature/ok")
	judgeRefsAbsent(t, j, KindRefUnrecorded, "worktree//w/main")
	judgeRefsAbsent(t, j, KindRefUnrecorded, "pr/13")
}

// TestJudgeRefsUnrecordedDetachedWorktreeMergedByPath checks that detached
// worktrees sharing a path across clones produce one candidate whose basis
// uses the earliest non-zero appeared time regardless of input order.
func TestJudgeRefsUnrecordedDetachedWorktreeMergedByPath(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	earlier := now.Add(-3 * time.Hour)
	later := now.Add(-time.Hour)

	build := func(worktrees []external.Worktree) judgement {
		f := newJudgeFixture(now)
		f.in.Facts.Worktrees = worktrees
		return judgeExternal(f.in)
	}
	first := build([]external.Worktree{
		{Path: "/x", Clone: "/a", Branch: "", AppearedAt: earlier},
		{Path: "/x", Clone: "/b", Branch: "", AppearedAt: later},
	})
	second := build([]external.Worktree{
		{Path: "/x", Clone: "/b", Branch: "", AppearedAt: later},
		{Path: "/x", Clone: "/a", Branch: "", AppearedAt: earlier},
	})
	if len(first.Found) != 1 {
		t.Fatalf("Found = %s, want one worktree candidate", judgeRefsFoundKeys(first))
	}
	matching := 0
	for _, cand := range first.Found {
		if cand.Kind == KindRefUnrecorded && cand.Key == "worktree//x" {
			matching++
			if want := "appeared:" + judgeExpectedBasisTime(earlier); cand.Basis != want {
				t.Errorf("Basis = %q, want %q", cand.Basis, want)
			}
		}
	}
	if matching != 1 {
		t.Fatalf("worktree//x occurrences = %d, want 1", matching)
	}
	if len(second.Found) != 1 || second.Found[0].Basis != first.Found[0].Basis {
		t.Fatalf("reordered Found = %s, want same basis; first %+v second %+v", judgeRefsFoundKeys(second), first.Found, second.Found)
	}
	if _, err := compareList(listInput{Now: now, Grace: time.Minute, Result: first}); err != nil {
		t.Fatalf("compareList: %v", err)
	}

	zeroFirst := build([]external.Worktree{
		{Path: "/x", Clone: "/a", Branch: "", AppearedAt: time.Time{}},
		{Path: "/x", Clone: "/b", Branch: "", AppearedAt: later},
	})
	if len(zeroFirst.Found) != 1 {
		t.Fatalf("zero plus non-zero Found = %s, want one candidate", judgeRefsFoundKeys(zeroFirst))
	}
	if want := "appeared:" + judgeExpectedBasisTime(later); zeroFirst.Found[0].Basis != want {
		t.Errorf("zero plus non-zero Basis = %q, want %q", zeroFirst.Found[0].Basis, want)
	}
}

// TestJudgeRefsUnrecordedStandalone checks detached worktrees and pull
// requests from other repositories, which are separate anomalies.
func TestJudgeRefsUnrecordedStandalone(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	f.in.Facts.Worktrees = []external.Worktree{
		{Path: "/w/detached", Clone: "/c1", Branch: "", AppearedAt: time.Time{}},
		{Path: "/w/pronly", Clone: "/c1", Branch: "feature/pronly", AppearedAt: now.Add(-3 * time.Hour)},
	}
	f.in.Facts.PullRequests = []external.PullRequest{
		{Number: 7, Branch: "fork:feature/x", AppearedAt: now.Add(-time.Hour)},
		{Number: 8, Branch: "feature/pronly", AppearedAt: now.Add(-time.Hour)},
		{Number: 9, Branch: "", AppearedAt: now.Add(-30 * time.Minute)},
	}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 4 {
		t.Fatalf("Found = %s, want 4 candidates", judgeRefsFoundKeys(j))
	}
	detached := judgeRefsWant(t, j, KindRefUnrecorded, "worktree//w/detached")
	if detached.Basis != "appeared:-" {
		t.Errorf("detached Basis = %q, want appeared:-", detached.Basis)
	}
	if !strings.Contains(detached.Text, "/w/detached") || !strings.Contains(detached.Text, "has no checked-out branch") {
		t.Errorf("detached Text = %q", detached.Text)
	}
	judgeRefsSameRoles(t, detached.Tell, []rules.Role{rules.RoleOwner})

	pr := judgeRefsWant(t, j, KindRefUnrecorded, "pr/7")
	if !strings.Contains(pr.Text, "#7") || !strings.Contains(pr.Text, "fork:feature/x") {
		t.Errorf("pr/7 Text = %q", pr.Text)
	}
	if want := "appeared:" + judgeExpectedBasisTime(now.Add(-time.Hour)); pr.Basis != want {
		t.Errorf("pr/7 Basis = %q, want %q", pr.Basis, want)
	}
	emptyBranchPR := judgeRefsWant(t, j, KindRefUnrecorded, "pr/9")
	if !strings.Contains(emptyBranchPR.Text, "#9") || !strings.Contains(emptyBranchPR.Text, "has no branch") {
		t.Errorf("pr/9 Text = %q", emptyBranchPR.Text)
	}

	grouped := judgeRefsWant(t, j, KindRefUnrecorded, "branch/feature/pronly")
	if want := "appeared:" + judgeExpectedBasisTime(now.Add(-3*time.Hour)); grouped.Basis != want {
		t.Errorf("grouped Basis = %q, want %q", grouped.Basis, want)
	}
	for _, part := range []string{"feature/pronly", "/w/pronly", "#8"} {
		if !strings.Contains(grouped.Text, part) {
			t.Errorf("grouped Text = %q, missing %q", grouped.Text, part)
		}
	}
	judgeRefsAbsent(t, j, KindRefUnrecorded, "pr/8")
}

// TestJudgeRefsUnrecordedFractionalTime checks that appeared times keep
// fractional seconds in UTC.
func TestJudgeRefsUnrecordedFractionalTime(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	appeared := time.Date(2026, 2, 3, 4, 5, 6, 123456789, time.UTC)
	f := newJudgeFixture(now)
	f.in.Facts.Branches = []external.Branch{{
		Name:       "feature/fraction",
		AppearedAt: appeared,
		Places:     []external.Place{{Remote: true}},
	}}
	j := judgeRefs(f.in, newJudgeIndex(f.in))
	c := judgeRefsWant(t, j, KindRefUnrecorded, "branch/feature/fraction")
	if want := "appeared:2026-02-03T04:05:06.123456789Z"; c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
}

// TestJudgeRefsLeftBehind checks ended units with retained branches,
// worktrees or pull requests, exclusions, grouping and basis events.
func TestJudgeRefsLeftBehind(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	appearedUnit := now.Add(-5 * time.Hour)
	appearedWI := now.Add(-4 * time.Hour)
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/u"})
	f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
	ended := f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
	f.in.Facts.Branches = []external.Branch{
		{Name: "feature/u", AppearedAt: appearedUnit, Places: []external.Place{
			{Remote: true},
			{Clone: "/c1"},
			{Clone: "/c2"},
		}},
		{Name: "feature/wi", AppearedAt: appearedWI, Places: []external.Place{{Remote: true}}},
		{Name: "main", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	f.in.Facts.Worktrees = []external.Worktree{
		{Path: "/w/u", Clone: "/c1", Branch: "feature/u", AppearedAt: now.Add(-time.Hour)},
	}
	f.in.Facts.PullRequests = []external.PullRequest{
		{Number: 20, Branch: "feature/u", AppearedAt: now.Add(-time.Hour)},
		{Number: 21, Branch: "feature/wi", AppearedAt: now.Add(-time.Hour)},
	}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 2 {
		t.Fatalf("Found = %s, want two candidates", judgeRefsFoundKeys(j))
	}
	u := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/u", unit))
	if u.Project != f.in.Project.ID || u.Item != unit {
		t.Errorf("Project, Item = %d, %d; want %d, %d", u.Project, u.Item, f.in.Project.ID, unit)
	}
	judgeRefsSameRoles(t, u.Tell, []rules.Role{rules.RoleAssignee})
	if want := fmt.Sprintf("event:%d;appeared:%s", ended, judgeExpectedBasisTime(appearedUnit)); u.Basis != want {
		t.Errorf("Basis = %q, want %q", u.Basis, want)
	}
	judgeRefsSameSources(t, u.Sources, []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone})
	if !u.Grace {
		t.Errorf("Grace = false, want true")
	}
	for _, part := range []string{fmt.Sprintf("Unit %d", unit), "example/app#45", "feature/u", "remote", "/c1", "/c2", "/w/u", "#20"} {
		if !strings.Contains(u.Text, part) {
			t.Errorf("Text = %q, missing %q", u.Text, part)
		}
	}
	w := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi", unit))
	if want := fmt.Sprintf("event:%d;appeared:%s", ended, judgeExpectedBasisTime(appearedWI)); w.Basis != want {
		t.Errorf("wi Basis = %q, want %q", w.Basis, want)
	}
	if !strings.Contains(w.Text, "#21") || !strings.Contains(w.Text, "feature/wi") {
		t.Errorf("wi Text = %q", w.Text)
	}
	judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/main", unit))
	judgeRefsAbsent(t, j, KindRefUnrecorded, "branch/feature/u")
	judgeRefsAbsent(t, j, KindRefUnrecorded, "branch/feature/wi")
}

// TestJudgeRefsLeftBehindExclusions checks active units, completed work items
// and branches registered on another unfinished unit.
func TestJudgeRefsLeftBehindExclusions(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	active := newJudgeFixture(now)
	u := active.item(ledger.KindUnit, 0, 45, "unit")
	w := active.item(ledger.KindWorkItem, u, 0, "work item")
	active.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	active.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/active-unit"})
	active.record(w, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/done-item"})
	active.record(w, ledger.EventRecord{Event: ledger.EventCompleted})
	active.in.Facts.Branches = []external.Branch{
		{Name: "feature/active-unit", AppearedAt: now, Places: []external.Place{{Remote: true}}},
		{Name: "feature/done-item", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	j := judgeRefs(active.in, newJudgeIndex(active.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("active unit found=%s frozen=%v, want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}

	shared := newJudgeFixture(now)
	u1 := shared.item(ledger.KindUnit, 0, 45, "ended unit")
	u2 := shared.item(ledger.KindUnit, 0, 46, "open unit")
	w2 := shared.item(ledger.KindWorkItem, u2, 0, "open work item")
	shared.record(u1, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	shared.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
	shared.record(u1, ledger.EventRecord{Event: ledger.EventWithdrawn})
	shared.record(u2, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
	shared.record(w2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
	shared.in.Facts.Branches = []external.Branch{
		{Name: "feature/shared", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	j = judgeRefs(shared.in, newJudgeIndex(shared.in))
	if len(j.Found) != 0 {
		t.Fatalf("shared branch on open unit found=%s, want none", judgeRefsFoundKeys(j))
	}

	// The same branch on another ended unit does not exclude the first unit.
	shared2 := newJudgeFixture(now)
	ua := shared2.item(ledger.KindUnit, 0, 45, "ended a")
	ub := shared2.item(ledger.KindUnit, 0, 46, "ended b")
	for _, id := range []ledger.ItemID{ua, ub} {
		shared2.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		shared2.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/both"})
		shared2.record(id, ledger.EventRecord{Event: ledger.EventWithdrawn})
	}
	shared2.in.Facts.Branches = []external.Branch{
		{Name: "feature/both", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	j = judgeRefs(shared2.in, newJudgeIndex(shared2.in))
	if len(j.Found) != 2 {
		t.Fatalf("ended units found=%s, want two", judgeRefsFoundKeys(j))
	}
	judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/both", ua))
	judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/both", ub))

	// A branch registered by a finished work item under another open unit still
	// excludes the ended unit.
	otherOpen := newJudgeFixture(now)
	ua = otherOpen.item(ledger.KindUnit, 0, 45, "ended unit")
	ub = otherOpen.item(ledger.KindUnit, 0, 46, "open unit")
	ow := otherOpen.item(ledger.KindWorkItem, ub, 0, "finished work item")
	otherOpen.record(ua, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	otherOpen.record(ua, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/reused"})
	otherOpen.record(ua, ledger.EventRecord{Event: ledger.EventWithdrawn})
	otherOpen.record(ub, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
	otherOpen.record(ow, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/reused"})
	otherOpen.record(ow, ledger.EventRecord{Event: ledger.EventCompleted})
	otherOpen.in.Facts.Branches = []external.Branch{
		{Name: "feature/reused", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	j = judgeRefs(otherOpen.in, newJudgeIndex(otherOpen.in))
	if len(j.Found) != 0 {
		t.Fatalf("ended unit branch registered under open unit found=%s, want none", judgeRefsFoundKeys(j))
	}
}

// TestJudgeRefsLeftBehindTargetBranch checks that a unit started on the
// target branch does not report the target branch as left behind.
func TestJudgeRefsLeftBehindTargetBranch(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "main"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
	f.in.Facts.Branches = []external.Branch{
		{Name: "main", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("Found = %s, Frozen = %v; want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}

	unitOld := newJudgeFixture(now)
	ou := unitOld.item(ledger.KindUnit, 0, 45, "unit")
	unitOld.record(ou, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	unitOld.record(ou, ledger.EventRecord{Event: ledger.EventStarted, Branch: "main"})
	unitOld.record(ou, ledger.EventRecord{Event: ledger.EventReturned})
	unitOld.record(ou, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
	unitOld.record(ou, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
	unitOld.in.Facts.Branches = []external.Branch{
		judgeRefsRemoteBranch("main", now),
		judgeRefsRemoteBranch("feature/current", now),
	}
	j = judgeRefs(unitOld.in, newJudgeIndex(unitOld.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("open unit old branch on target found = %s, Frozen = %v; want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}

	workItem := newJudgeFixture(now)
	wu := workItem.item(ledger.KindUnit, 0, 45, "unit")
	ww := workItem.item(ledger.KindWorkItem, wu, 0, "work item")
	workItem.record(wu, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	workItem.record(wu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
	workItem.record(ww, ledger.EventRecord{Event: ledger.EventStarted, Branch: "main"})
	workItem.record(ww, ledger.EventRecord{Event: ledger.EventCompleted})
	workItem.record(wu, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
	workItem.in.Facts.Branches = []external.Branch{
		judgeRefsRemoteBranch("main", now),
		judgeRefsRemoteBranch("feature/current", now),
	}
	j = judgeRefs(workItem.in, newJudgeIndex(workItem.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("work item branch on target found = %s, Frozen = %v; want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}
}

// TestJudgeRefsLeftBehindFallback checks the appeared time when a branch is
// gone from Branches and the basis event after a non-status event.
func TestJudgeRefsLeftBehindFallback(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
	replanned := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
	appearedWT := now.Add(-6 * time.Hour)
	appearedPR := now.Add(-2 * time.Hour)
	f.in.Facts.Worktrees = []external.Worktree{
		{Path: "/w/old", Clone: "/c1", Branch: "feature/old", AppearedAt: appearedPR},
		{Path: "/w/older", Clone: "/c1", Branch: "feature/old", AppearedAt: appearedWT},
	}
	f.in.Facts.PullRequests = []external.PullRequest{
		{Number: 30, Branch: "feature/old", AppearedAt: appearedPR},
	}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
	want := fmt.Sprintf("event:%d;appeared:%s", replanned, judgeExpectedBasisTime(appearedWT))
	if c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	for _, part := range []string{"feature/old", "/w/old", "/w/older", "#30"} {
		if !strings.Contains(c.Text, part) {
			t.Errorf("Text = %q, missing %q", c.Text, part)
		}
	}
}

// TestJudgeRefsBranchMissing checks missing work branches, the latest
// started branch, ended items and units, and restarts without a new start.
func TestJudgeRefsBranchMissing(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-missing"})
	last := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
	f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi-missing"})
	wiLast := f.record(wi, ledger.EventRecord{Event: ledger.EventReplanned})

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 2 {
		t.Fatalf("Found = %s, want two candidates", judgeRefsFoundKeys(j))
	}
	u := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", unit))
	if u.Project != f.in.Project.ID || u.Item != unit {
		t.Errorf("Project, Item = %d, %d; want %d, %d", u.Project, u.Item, f.in.Project.ID, unit)
	}
	judgeRefsSameRoles(t, u.Tell, []rules.Role{rules.RoleAssignee})
	if want := fmt.Sprintf("event:%d", last); u.Basis != want {
		t.Errorf("unit Basis = %q, want %q", u.Basis, want)
	}
	judgeRefsSameSources(t, u.Sources, []external.Source{external.SourceRemote, external.SourceClone})
	if !u.Grace {
		t.Errorf("Grace = false, want true")
	}
	for _, part := range []string{fmt.Sprintf("Unit %d", unit), "example/app#45", "feature/unit-missing"} {
		if !strings.Contains(u.Text, part) {
			t.Errorf("unit Text = %q, missing %q", u.Text, part)
		}
	}
	w := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", wi))
	if want := fmt.Sprintf("event:%d", wiLast); w.Basis != want {
		t.Errorf("wi Basis = %q, want %q", w.Basis, want)
	}
	if !strings.Contains(w.Text, fmt.Sprintf("Work item %d", wi)) || !strings.Contains(w.Text, "feature/wi-missing") {
		t.Errorf("wi Text = %q", w.Text)
	}

	// A branch that exists only in one local clone is not missing.
	local := newJudgeFixture(now)
	lu := local.item(ledger.KindUnit, 0, 45, "unit")
	local.record(lu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/local"})
	local.in.Facts.Branches = []external.Branch{{
		Name:       "feature/local",
		AppearedAt: now,
		Places:     []external.Place{{Clone: "/c1"}},
	}}
	j = judgeRefs(local.in, newJudgeIndex(local.in))
	if len(j.Found) != 0 {
		t.Fatalf("local branch found=%s, want none", judgeRefsFoundKeys(j))
	}

	// Only the most recent started branch is checked.
	latest := newJudgeFixture(now)
	ru := latest.item(ledger.KindUnit, 0, 45, "unit")
	latest.record(ru, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	latest.record(ru, ledger.EventRecord{Event: ledger.EventReturned})
	latest.record(ru, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
	latest.in.Facts.Branches = []external.Branch{{
		Name:       "feature/new",
		AppearedAt: now,
		Places:     []external.Place{{Remote: true}},
	}}
	j = judgeRefs(latest.in, newJudgeIndex(latest.in))
	if len(j.Found) != 0 {
		t.Fatalf("latest branch present found=%s, want none", judgeRefsFoundKeys(j))
	}

	// When the latest branch is missing, an older present branch does not help.
	latestMissing := newJudgeFixture(now)
	lm := latestMissing.item(ledger.KindUnit, 0, 45, "unit")
	latestMissing.record(lm, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	latestMissing.record(lm, ledger.EventRecord{Event: ledger.EventReturned})
	latestMissing.record(lm, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
	latestMissing.in.Facts.Branches = []external.Branch{{
		Name:       "feature/old",
		AppearedAt: now,
		Places:     []external.Place{{Remote: true}},
	}}
	j = judgeRefs(latestMissing.in, newJudgeIndex(latestMissing.in))
	c := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", lm))
	if !strings.Contains(c.Text, "feature/new") {
		t.Errorf("Text = %q, want latest branch feature/new", c.Text)
	}
}

// TestJudgeRefsBranchMissingEndedAndRestarted checks ended items and restarts
// without a new started event, including work items ended through their unit.
func TestJudgeRefsBranchMissingEndedAndRestarted(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	withdrawn := newJudgeFixture(now)
	wU := withdrawn.item(ledger.KindUnit, 0, 45, "unit")
	withdrawn.record(wU, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/gone"})
	withdrawn.record(wU, ledger.EventRecord{Event: ledger.EventWithdrawn})
	j := judgeRefs(withdrawn.in, newJudgeIndex(withdrawn.in))
	if len(j.Found) != 0 {
		t.Fatalf("withdrawn unit found=%s, want none", judgeRefsFoundKeys(j))
	}

	restarted := newJudgeFixture(now)
	rU := restarted.item(ledger.KindUnit, 0, 45, "unit")
	restarted.record(rU, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/gone"})
	restarted.record(rU, ledger.EventRecord{Event: ledger.EventCompleted})
	restarted.record(rU, ledger.EventRecord{Event: ledger.EventReopened})
	j = judgeRefs(restarted.in, newJudgeIndex(restarted.in))
	if len(j.Found) != 0 {
		t.Fatalf("restarted unit found=%s, want none", judgeRefsFoundKeys(j))
	}

	restartedStarted := newJudgeFixture(now)
	rsU := restartedStarted.item(ledger.KindUnit, 0, 45, "unit")
	restartedStarted.record(rsU, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	restartedStarted.record(rsU, ledger.EventRecord{Event: ledger.EventCompleted})
	restartedStarted.record(rsU, ledger.EventRecord{Event: ledger.EventReopened})
	restartedStarted.record(rsU, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
	j = judgeRefs(restartedStarted.in, newJudgeIndex(restartedStarted.in))
	c := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", rsU))
	if !strings.Contains(c.Text, "feature/new") {
		t.Errorf("Text = %q, want feature/new", c.Text)
	}

	unitEnded := newJudgeFixture(now)
	eu := unitEnded.item(ledger.KindUnit, 0, 45, "unit")
	ew := unitEnded.item(ledger.KindWorkItem, eu, 0, "work item")
	unitEnded.record(eu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit"})
	unitEnded.record(ew, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
	unitEnded.record(eu, ledger.EventRecord{Event: ledger.EventWithdrawn})
	j = judgeRefs(unitEnded.in, newJudgeIndex(unitEnded.in))
	if len(j.Found) != 0 {
		t.Fatalf("unit ended with work item branch found=%s, want none", judgeRefsFoundKeys(j))
	}

	unitEndedAgain := newJudgeFixture(now)
	au := unitEndedAgain.item(ledger.KindUnit, 0, 45, "unit")
	aw := unitEndedAgain.item(ledger.KindWorkItem, au, 0, "work item")
	unitEndedAgain.record(au, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	unitEndedAgain.record(au, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit"})
	unitEndedAgain.record(aw, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
	unitEndedAgain.record(au, ledger.EventRecord{Event: ledger.EventWithdrawn})
	unitEndedAgain.record(au, ledger.EventRecord{Event: ledger.EventReopened})
	unitEndedAgain.record(aw, ledger.EventRecord{Event: ledger.EventStarted})
	unitEndedAgain.in.Facts.Branches = []external.Branch{{
		Name:       "feature/unit",
		AppearedAt: now,
		Places:     []external.Place{{Remote: true}},
	}}
	j = judgeRefs(unitEndedAgain.in, newJudgeIndex(unitEndedAgain.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("unit ended before new work item start found=%s frozen=%v, want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}
}

// TestJudgeRefsBranchMissingLedgerOrder checks that branch-missing follows
// ledger order rather than event IDs, including backfilled events and the
// owning unit check.
func TestJudgeRefsBranchMissingLedgerOrder(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	falsePositive := newJudgeFixture(now)
	u := falsePositive.item(ledger.KindUnit, 0, 45, "unit")
	falsePositive.record(u, ledger.EventRecord{Event: ledger.EventDispatched, ID: 2})
	falsePositive.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/a", ID: 6, Backfilled: true})
	falsePositive.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "aaaaaaa", ID: 3})
	falsePositive.record(u, ledger.EventRecord{Event: ledger.EventWithdrawn, ID: 4})
	falsePositive.record(u, ledger.EventRecord{Event: ledger.EventReopened, ID: 5})
	falsePositive.recompute()
	j := judgeRefs(falsePositive.in, newJudgeIndex(falsePositive.in))
	if len(j.Found) != 0 {
		t.Fatalf("backfilled start before end found=%s, want none", judgeRefsFoundKeys(j))
	}

	backfilledEnd := newJudgeFixture(now)
	bu := backfilledEnd.item(ledger.KindUnit, 0, 45, "unit")
	backfilledEnd.record(bu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/a", ID: 2})
	backfilledEnd.record(bu, ledger.EventRecord{Event: ledger.EventWithdrawn, ID: 6, Backfilled: true})
	backfilledEnd.record(bu, ledger.EventRecord{Event: ledger.EventReopened, ID: 3})
	backfilledEnd.record(bu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/b", ID: 4})
	backfilledEnd.recompute()
	j = judgeRefs(backfilledEnd.in, newJudgeIndex(backfilledEnd.in))
	c := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", bu))
	if !strings.Contains(c.Text, "feature/b") {
		t.Errorf("Text = %q, want latest branch feature/b", c.Text)
	}
	if len(j.Found) != 1 {
		t.Fatalf("backfilled end found=%s, want one", judgeRefsFoundKeys(j))
	}

	crossItem := newJudgeFixture(now)
	cu := crossItem.item(ledger.KindUnit, 0, 45, "unit")
	cw := crossItem.item(ledger.KindWorkItem, cu, 0, "work item")
	crossItem.in.Events[cw][0].ID = 4
	crossItem.record(cu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/u", ID: 2})
	crossItem.record(cu, ledger.EventRecord{Event: ledger.EventWithdrawn, ID: 8, Backfilled: true})
	crossItem.record(cu, ledger.EventRecord{Event: ledger.EventReopened, ID: 3})
	crossItem.record(cw, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w", ID: 5})
	crossItem.recompute()
	j = judgeRefs(crossItem.in, newJudgeIndex(crossItem.in))
	if len(j.Found) != 1 {
		t.Fatalf("cross-item found=%s, want one for work item", judgeRefsFoundKeys(j))
	}
	c = judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", cw))
	if !strings.Contains(c.Text, "feature/w") {
		t.Errorf("Text = %q, want feature/w", c.Text)
	}
}

// TestJudgeRefsReworkAndFixedCase checks old branches after rework and the
// withdraw-and-reopen fixed case with two started work items.
func TestJudgeRefsReworkAndFixedCase(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	rework := newJudgeFixture(now)
	u := rework.item(ledger.KindUnit, 0, 45, "unit")
	rework.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	rework.record(u, ledger.EventRecord{Event: ledger.EventReturned})
	rework.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
	rework.in.Facts.Branches = []external.Branch{{
		Name:       "feature/new",
		AppearedAt: now,
		Places:     []external.Place{{Remote: true}},
	}}
	j := judgeRefs(rework.in, newJudgeIndex(rework.in))
	if len(j.Found) != 0 {
		t.Fatalf("rework active found=%s, want none", judgeRefsFoundKeys(j))
	}

	reworkEnded := newJudgeFixture(now)
	eu := reworkEnded.item(ledger.KindUnit, 0, 45, "unit")
	reworkEnded.record(eu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
	reworkEnded.record(eu, ledger.EventRecord{Event: ledger.EventReturned})
	reworkEnded.record(eu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
	reworkEnded.record(eu, ledger.EventRecord{Event: ledger.EventWithdrawn})
	reworkEnded.in.Facts.Branches = []external.Branch{{
		Name:       "feature/old",
		AppearedAt: now.Add(-time.Hour),
		Places:     []external.Place{{Remote: true}},
	}}
	j = judgeRefs(reworkEnded.in, newJudgeIndex(reworkEnded.in))
	judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", eu))

	fixed := newJudgeFixture(now)
	fu := fixed.item(ledger.KindUnit, 0, 45, "unit")
	w1 := fixed.item(ledger.KindWorkItem, fu, 0, "work 1")
	w2 := fixed.item(ledger.KindWorkItem, fu, 0, "work 2")
	fixed.record(fu, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	fixed.record(w1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w1"})
	fixed.record(w2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w2"})
	fixed.record(fu, ledger.EventRecord{Event: ledger.EventWithdrawn})
	j = judgeRefs(fixed.in, newJudgeIndex(fixed.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("withdrawn fixed case found=%s frozen=%v, want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}
	fixed.record(fu, ledger.EventRecord{Event: ledger.EventReopened})
	j = judgeRefs(fixed.in, newJudgeIndex(fixed.in))
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("reopened fixed case found=%s frozen=%v, want none", judgeRefsFoundKeys(j), judgeRefsFrozenSig(j))
	}
}

// TestJudgeRefsFrozen checks which ref kinds freeze when one source is
// unreadable.
func TestJudgeRefsFrozen(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	build := func() *judgeFixture {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/missing"})
		f.in.Facts.Branches = []external.Branch{{
			Name:       "feature/stray",
			AppearedAt: now,
			Places:     []external.Place{{Remote: true}},
		}}
		return f
	}

	t.Run("github", func(t *testing.T) {
		t.Parallel()
		f := build()
		delete(f.in.Facts.ReadAt, external.SourceGitHub)
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		judgeRefsSameStrings(t, "Frozen", judgeRefsFrozenSig(j),
			[]string{"ref-left-behind:", "ref-unrecorded:"})
		if len(j.Found) != 1 || j.Found[0].Kind != KindBranchMissing {
			t.Fatalf("Found = %s, want only branch-missing", judgeRefsFoundKeys(j))
		}
	})

	t.Run("github outage", func(t *testing.T) {
		t.Parallel()
		f := build()
		f.in.Outages = []external.Outage{{
			Source: external.SourceGitHub,
			From:   now.Add(-time.Minute),
		}}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		judgeRefsSameStrings(t, "Frozen", judgeRefsFrozenSig(j),
			[]string{"ref-left-behind:", "ref-unrecorded:"})
		if len(j.Found) != 1 || j.Found[0].Kind != KindBranchMissing {
			t.Fatalf("Found = %s, want only branch-missing", judgeRefsFoundKeys(j))
		}
	})

	for _, source := range []external.Source{external.SourceRemote, external.SourceClone} {
		t.Run(string(source), func(t *testing.T) {
			t.Parallel()
			f := build()
			delete(f.in.Facts.ReadAt, source)
			j := judgeRefs(f.in, newJudgeIndex(f.in))
			judgeRefsSameStrings(t, "Frozen", judgeRefsFrozenSig(j),
				[]string{"branch-missing:", "ref-left-behind:", "ref-unrecorded:"})
			if len(j.Found) != 0 {
				t.Fatalf("Found = %s, want none", judgeRefsFoundKeys(j))
			}
		})
	}
}

// TestJudgeRefsOrdering checks that candidates are ordered by kind and key
// regardless of input order.
func TestJudgeRefsOrdering(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	ended := f.item(ledger.KindUnit, 0, 45, "ended")
	f.record(ended, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/left"})
	f.record(ended, ledger.EventRecord{Event: ledger.EventWithdrawn})
	active := f.item(ledger.KindUnit, 0, 46, "active")
	f.record(active, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/missing"})
	f.in.Facts.Branches = []external.Branch{
		{Name: "feature/left", AppearedAt: now, Places: []external.Place{{Remote: true}}},
		{Name: "z", AppearedAt: now, Places: []external.Place{{Remote: true}}},
		{Name: "a", AppearedAt: now, Places: []external.Place{{Remote: true}}},
	}
	f.in.Facts.Worktrees = []external.Worktree{{Path: "/w/detached", Clone: "/c1"}}
	f.in.Facts.PullRequests = []external.PullRequest{{Number: 4, Branch: "fork:x", AppearedAt: now}}
	j := judgeRefs(f.in, newJudgeIndex(f.in))
	want := []string{
		fmt.Sprintf("branch-missing:item/%d", active),
		fmt.Sprintf("ref-left-behind:item/%d/branch/feature/left", ended),
		"ref-unrecorded:branch/a",
		"ref-unrecorded:branch/z",
		"ref-unrecorded:pr/4",
		"ref-unrecorded:worktree//w/detached",
	}
	got := append([]string(nil), judgeRefsFoundKeysSlice(j)...)
	sort.Strings(want)
	judgeRefsSameStrings(t, "Found order", got, want)
}

func judgeRefsFoundKeysSlice(j judgement) []string {
	out := make([]string, len(j.Found))
	for i, c := range j.Found {
		out[i] = fmt.Sprintf("%s:%s", c.Kind, c.Key)
	}
	return out
}

// TestJudgeRefsLeftBehindUsesGroupedBranches checks that left-behind checks use
// the branches grouped by unit when the state was built rather than walking the
// registered branch list again.
func TestJudgeRefsLeftBehindUsesGroupedBranches(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/u"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
	f.in.Facts.Branches = []external.Branch{{
		Name:       "feature/u",
		AppearedAt: now,
		Places:     []external.Place{{Remote: true}},
	}}
	state := newRefState(f.in, newJudgeIndex(f.in))
	state.in.Branches = nil
	out := judgeRefsLeftBehind(state)
	if len(out) != 1 || out[0].Key != fmt.Sprintf("item/%d/branch/feature/u", unit) {
		t.Fatalf("Found = %s, want one candidate for feature/u", judgeRefsFoundKeys(judgement{Found: out}))
	}
}

func judgeRefsRemoteBranch(name string, appeared time.Time) external.Branch {
	return external.Branch{
		Name:       name,
		AppearedAt: appeared,
		Places:     []external.Place{{Remote: true}},
	}
}

func judgeRefsRaisedRow(c candidate, now time.Time) anomalyRow {
	return anomalyRow{
		ID:        1,
		ProjectID: c.Project,
		Kind:      c.Kind,
		Key:       c.Key,
		ItemID:    itemIDPointer(c.Item),
		Since:     now,
		Text:      c.Text,
		Basis:     c.Basis,
		RaisedAt:  &now,
	}
}

func judgeRefsDismissedRow(t *testing.T, c candidate, now time.Time) anomalyRow {
	t.Helper()
	row := judgeRefsRaisedRow(c, now)
	dismissedAt := now.Add(-time.Minute)
	dismissedBasis, err := encodeBasis(c.Basis, nil)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	row.DismissedAt = &dismissedAt
	row.DismissedBasis = &dismissedBasis
	return row
}

// TestJudgeRefsLeftBehindLeftSegment checks segment branches left behind by a
// unit that has left the train before it ended.
func TestJudgeRefsLeftBehindLeftSegment(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	t.Run("unboarded unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "segment invalidated"})
		appeared := now.Add(-4 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if c.Project != f.in.Project.ID || c.Item != unit {
			t.Errorf("Project, Item = %d, %d; want %d, %d", c.Project, c.Item, f.in.Project.ID, unit)
		}
		judgeRefsSameRoles(t, c.Tell, []rules.Role{rules.RoleAssignee})
		judgeRefsSameSources(t, c.Sources, []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone})
		if !c.Grace {
			t.Errorf("Grace = false, want true")
		}
		wantBasis := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appeared))
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		for _, part := range []string{
			fmt.Sprintf("Unit %d", unit), "segment unboarded", "branch merge/seg-1 is still on remote",
		} {
			if !strings.Contains(c.Text, part) {
				t.Errorf("Text = %q, missing %q", c.Text, part)
			}
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/unit-w", unit))
	})

	t.Run("reboard to another branch", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-2"})
		appeared := now.Add(-3 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
			judgeRefsRemoteBranch("merge/seg-2", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-2", unit))
	})

	t.Run("missing unboarded and direct reboard", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		reboard := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-2"})
		appeared := now.Add(-3 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
			judgeRefsRemoteBranch("merge/seg-2", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", reboard, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-2", unit))
	})

	t.Run("rework keeps segment leftover and ignores work branches", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w1"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w2"})
		appeared := now.Add(-5 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/w1", now),
			judgeRefsRemoteBranch("feature/wi", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
			judgeRefsRemoteBranch("feature/w2", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/w1", unit))
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi", unit))
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/w2", unit))
	})

	t.Run("current work branch target branch and branch on another open item", func(t *testing.T) {
		t.Parallel()

		sameAsWork := newJudgeFixture(now)
		su := sameAsWork.item(ledger.KindUnit, 0, 45, "unit")
		sameAsWork.record(su, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		sameAsWork.record(su, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w"})
		sameAsWork.record(su, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "feature/w"})
		sameAsWork.record(su, ledger.EventRecord{Event: ledger.EventUnboarded})
		sameAsWork.in.Facts.Branches = []external.Branch{judgeRefsRemoteBranch("feature/w", now)}
		j := judgeRefs(sameAsWork.in, newJudgeIndex(sameAsWork.in))
		if len(j.Found) != 0 {
			t.Fatalf("current work branch found = %s, want none", judgeRefsFoundKeys(j))
		}

		target := newJudgeFixture(now)
		tu := target.item(ledger.KindUnit, 0, 45, "unit")
		target.record(tu, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		target.record(tu, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w"})
		target.record(tu, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "main"})
		target.record(tu, ledger.EventRecord{Event: ledger.EventUnboarded})
		target.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/w", now),
			judgeRefsRemoteBranch("main", now),
		}
		j = judgeRefs(target.in, newJudgeIndex(target.in))
		if len(j.Found) != 0 {
			t.Fatalf("target branch found = %s, want none", judgeRefsFoundKeys(j))
		}

		shared := newJudgeFixture(now)
		u1 := shared.item(ledger.KindUnit, 0, 45, "first")
		u2 := shared.item(ledger.KindUnit, 0, 46, "second")
		shared.record(u1, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		shared.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w"})
		shared.record(u1, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg"})
		shared.record(u1, ledger.EventRecord{Event: ledger.EventUnboarded})
		shared.record(u2, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		shared.record(u2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "merge/seg"})
		shared.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/w", now),
			judgeRefsRemoteBranch("merge/seg", now),
		}
		j = judgeRefs(shared.in, newJudgeIndex(shared.in))
		if len(j.Found) != 0 {
			t.Fatalf("branch registered on open unit found = %s, want none", judgeRefsFoundKeys(j))
		}
	})

	t.Run("ended unit keeps latest event basis", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		ended := f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		appeared := now.Add(-2 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", ended, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		if strings.Contains(c.Text, "segment unboarded") {
			t.Errorf("Text = %q, ended unit text should keep the old explanation", c.Text)
		}
		judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/unit-w", unit))
	})

	t.Run("replanned and redispatch are not leaving the train", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		reboard := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-2"})
		appeared := now.Add(-4 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
			judgeRefsRemoteBranch("merge/seg-2", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", reboard, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
	})

	t.Run("same branch unboarded twice uses latest leaving event", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "first unboard"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "second unboard"})
		appeared := now.Add(-4 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
	})

	t.Run("reopened after landing explains restarted unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit-w"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		landed := f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "reopen"})
		appeared := now.Add(-4 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit-w", now),
			judgeRefsRemoteBranch("merge/seg-1", appeared),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", landed, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		for _, part := range []string{"unit Reopened", "segment branch merge/seg-1 is still on remote"} {
			if !strings.Contains(c.Text, part) {
				t.Errorf("Text = %q, missing %q", c.Text, part)
			}
		}
		if strings.Contains(c.Text, "segment unboarded") {
			t.Errorf("Text = %q, want no segment unboarded", c.Text)
		}
	})
}

// TestJudgeRefsLeftBehindOpenWorkBranches checks old work branches and
// finished work item branches left behind while the unit has not ended.
func TestJudgeRefsLeftBehindOpenWorkBranches(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	t.Run("old work branch after submit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		appeared := now.Add(-3 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", appeared),
			judgeRefsRemoteBranch("feature/current", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %s, want only feature/old", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
		judgeRefsSameRoles(t, c.Tell, []rules.Role{rules.RoleAssignee})
		if want := fmt.Sprintf("event:%d;appeared:%s", submitted, judgeExpectedBasisTime(appeared)); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		for _, part := range []string{
			fmt.Sprintf("Unit %d", unit), "unit Submitted", "previous work branch feature/old is still on remote",
		} {
			if !strings.Contains(c.Text, part) {
				t.Errorf("Text = %q, missing %q", c.Text, part)
			}
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/current", unit))
	})

	t.Run("finished work item branch worktree and pull request", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "work 1")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "work 2")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(w1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi1"})
		f.record(w1, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(w2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi2"})
		f.record(w2, ledger.EventRecord{Event: ledger.EventCompleted})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		appearedW1 := now.Add(-4 * time.Hour)
		appearedW2 := now.Add(-2 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/current", now),
			judgeRefsRemoteBranch("feature/wi1", appearedW1),
		}
		f.in.Facts.Worktrees = []external.Worktree{{
			Path:       "/w/wi1",
			Clone:      "/c1",
			Branch:     "feature/wi1",
			AppearedAt: now.Add(-time.Hour),
		}}
		f.in.Facts.PullRequests = []external.PullRequest{{
			Number:     30,
			Branch:     "feature/wi2",
			AppearedAt: appearedW2,
		}}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 {
			t.Fatalf("Found = %s, want two work item branches", judgeRefsFoundKeys(j))
		}
		c1 := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", submitted, judgeExpectedBasisTime(appearedW1)); c1.Basis != want {
			t.Errorf("wi1 Basis = %q, want %q", c1.Basis, want)
		}
		for _, part := range []string{
			"unit Submitted", fmt.Sprintf("work item %d branch feature/wi1 is still on remote", w1), "worktree /w/wi1",
		} {
			if !strings.Contains(c1.Text, part) {
				t.Errorf("wi1 Text = %q, missing %q", c1.Text, part)
			}
		}
		c2 := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi2", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", submitted, judgeExpectedBasisTime(appearedW2)); c2.Basis != want {
			t.Errorf("wi2 Basis = %q, want %q", c2.Basis, want)
		}
		for _, part := range []string{
			"unit Submitted", fmt.Sprintf("work item %d branch feature/wi2 is not on the remote or in any clone", w2), "PR #30",
		} {
			if !strings.Contains(c2.Text, part) {
				t.Errorf("wi2 Text = %q, missing %q", c2.Text, part)
			}
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/current", unit))
	})

	t.Run("approved boarded and unboarded keep submit basis", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now.Add(-time.Hour)),
			judgeRefsRemoteBranch("feature/current", now),
		}
		wantBasis := fmt.Sprintf("event:%d;appeared:%s", submitted, judgeExpectedBasisTime(now.Add(-time.Hour)))
		check := func(step, statusText string) {
			t.Helper()
			j := judgeRefs(f.in, newJudgeIndex(f.in))
			c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
			if c.Basis != wantBasis {
				t.Errorf("%s Basis = %q, want %q", step, c.Basis, wantBasis)
			}
			if !strings.Contains(c.Text, statusText) {
				t.Errorf("%s Text = %q, missing %q", step, c.Text, statusText)
			}
		}
		check("submitted", "unit Submitted")
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c1"})
		check("approved", "unit Approved")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-45"})
		check("boarded", "unit Boarded")
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		check("unboarded", "unit Unboarded")
	})

	t.Run("current branch shared with finished work item", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.in.Facts.Branches = []external.Branch{judgeRefsRemoteBranch("feature/shared", now)}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("shared current branch found = %s, want none", judgeRefsFoundKeys(j))
		}
	})

	t.Run("latest boarded branch excludes old work branch", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "feature/old"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now),
			judgeRefsRemoteBranch("feature/current", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("latest boarded branch found = %s, want none", judgeRefsFoundKeys(j))
		}
	})

	t.Run("branch registered on unfinished work item in same unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "open work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now),
			judgeRefsRemoteBranch("feature/current", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("branch on same-unit open work item found = %s, want none", judgeRefsFoundKeys(j))
		}
	})

	t.Run("work item branch registered on another open unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
		other := f.item(ledger.KindUnit, 0, 46, "other unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(other, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		f.record(other, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/current", now),
			judgeRefsRemoteBranch("feature/wi", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("work item branch on open unit found = %s, want none", judgeRefsFoundKeys(j))
		}
	})

	t.Run("rework statuses do not report work leftovers", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now),
			judgeRefsRemoteBranch("feature/wi", now),
			judgeRefsRemoteBranch("feature/current", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 {
			t.Fatalf("submitted Found = %s, want old and work item branches", judgeRefsFoundKeys(j))
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: "c1"})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("returned Found = %s, want none", judgeRefsFoundKeys(j))
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/rework"})
		f.in.Facts.Branches = append(f.in.Facts.Branches, judgeRefsRemoteBranch("feature/rework", now))
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("started rework Found = %s, want none", judgeRefsFoundKeys(j))
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		wantKeys := []string{
			fmt.Sprintf("item/%d/branch/feature/current", unit),
			fmt.Sprintf("item/%d/branch/feature/old", unit),
			fmt.Sprintf("item/%d/branch/feature/wi", unit),
		}
		gotKeys := make([]string, 0, len(j.Found))
		for _, c := range j.Found {
			gotKeys = append(gotKeys, c.Key)
		}
		judgeRefsSameStrings(t, "resubmitted keys", gotKeys, wantKeys)
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/rework", unit))
	})

	t.Run("rework on a new branch reports the old branch after resubmit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/new"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now.Add(-time.Hour)),
			judgeRefsRemoteBranch("feature/new", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("rework Found = %s, want none", judgeRefsFoundKeys(j))
		}
		resubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", resubmit, judgeExpectedBasisTime(now.Add(-time.Hour))); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/new", unit))
	})

	t.Run("withdraw and reopen", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w1"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		withdrawn := f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		appearedSeg := now.Add(-3 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/w1", now),
			judgeRefsRemoteBranch("feature/wi", now),
			judgeRefsRemoteBranch("merge/seg-1", appearedSeg),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 3 {
			t.Fatalf("withdrawn Found = %s, want three branches", judgeRefsFoundKeys(j))
		}
		for _, name := range []string{"feature/w1", "feature/wi", "merge/seg-1"} {
			c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/%s", unit, name))
			if want := fmt.Sprintf("event:%d;appeared:", withdrawn); !strings.HasPrefix(c.Basis, want) {
				t.Errorf("%s Basis = %q, want prefix %q", name, c.Basis, want)
			}
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("reopened Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appearedSeg)); c.Basis != want {
			t.Errorf("reopened segment Basis = %q, want %q", c.Basis, want)
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("redispatch Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/w2"})
		f.in.Facts.Branches = append(f.in.Facts.Branches, judgeRefsRemoteBranch("feature/w2", now))
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("restarted Found = %s, want only merge/seg-1", judgeRefsFoundKeys(j))
		}
		resubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		j = judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 3 {
			t.Fatalf("resubmitted Found = %s, want three branches", judgeRefsFoundKeys(j))
		}
		c = judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi", unit))
		if want := fmt.Sprintf("event:%d;appeared:", resubmit); !strings.HasPrefix(c.Basis, want) {
			t.Errorf("resubmitted work item Basis = %q, want prefix %q", c.Basis, want)
		}
		c = judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:%s", unboard, judgeExpectedBasisTime(appearedSeg)); c.Basis != want {
			t.Errorf("resubmitted segment Basis = %q, want %q", c.Basis, want)
		}
		c = judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/w1", unit))
		if want := fmt.Sprintf("event:%d;appeared:", resubmit); !strings.HasPrefix(c.Basis, want) {
			t.Errorf("resubmitted old work branch Basis = %q, want prefix %q", c.Basis, want)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/w2", unit))
	})

	t.Run("two open units switched away from shared branch both report", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		u1 := f.item(ledger.KindUnit, 0, 45, "first")
		u2 := f.item(ledger.KindUnit, 0, 46, "second")
		f.record(u1, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.record(u1, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/first"})
		sub1 := f.record(u1, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(u2, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		f.record(u2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.record(u2, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(u2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/second"})
		sub2 := f.record(u2, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		appeared := now.Add(-2 * time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/shared", appeared),
			judgeRefsRemoteBranch("feature/first", now),
			judgeRefsRemoteBranch("feature/second", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 {
			t.Fatalf("Found = %s, want both units", judgeRefsFoundKeys(j))
		}
		c1 := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/shared", u1))
		if want := fmt.Sprintf("event:%d;appeared:%s", sub1, judgeExpectedBasisTime(appeared)); c1.Basis != want {
			t.Errorf("first Basis = %q, want %q", c1.Basis, want)
		}
		c2 := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/shared", u2))
		if want := fmt.Sprintf("event:%d;appeared:%s", sub2, judgeExpectedBasisTime(appeared)); c2.Basis != want {
			t.Errorf("second Basis = %q, want %q", c2.Basis, want)
		}
	})

	t.Run("branch still used by another open unit is not reported", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		u1 := f.item(ledger.KindUnit, 0, 45, "switched")
		u2 := f.item(ledger.KindUnit, 0, 46, "still using")
		f.record(u1, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.record(u1, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(u1, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/first"})
		f.record(u1, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.record(u2, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		f.record(u2, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/shared"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/shared", now),
			judgeRefsRemoteBranch("feature/first", now),
		}
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %s, want none while another open unit uses the branch", judgeRefsFoundKeys(j))
		}
	})
}

// TestJudgeRefsLeftBehindContinuityAndDismissal checks that the same anomaly
// continues from an open unit into its end, and that dismissals hold across
// approval and boarding but not across another submission.
func TestJudgeRefsLeftBehindContinuityAndDismissal(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()

	t.Run("same anomaly continues into unit end", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now.Add(-time.Hour)),
			judgeRefsRemoteBranch("feature/current", now),
		}
		before := judgeRefsWant(t, judgeRefs(f.in, newJudgeIndex(f.in)), KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
		row := judgeRefsRaisedRow(before, now)
		f.in.Facts.Branches = []external.Branch{judgeRefsRemoteBranch("feature/old", now.Add(-time.Hour))}
		f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		after := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/old", unit))
		actions, err := compareList(listInput{Now: now, Grace: 10 * time.Minute, Rows: []anomalyRow{row}, Result: j})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listUpdate {
			t.Fatalf("actions = %+v, want one update for the same anomaly", actions)
		}
		if actions[0].Row.ID != row.ID || actions[0].Candidate.Key != after.Key || actions[0].Candidate.Basis != after.Basis {
			t.Errorf("update = %+v, want row %d candidate %+v", actions[0], row.ID, after)
		}
	})

	t.Run("dismissal holds across approval and board then resubmit re-raises", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		firstSubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", now.Add(-time.Hour)),
			judgeRefsRemoteBranch("feature/current", now),
		}
		key := fmt.Sprintf("item/%d/branch/feature/old", unit)
		c1 := judgeRefsWant(t, judgeRefs(f.in, newJudgeIndex(f.in)), KindRefLeftBehind, key)
		if want := fmt.Sprintf("event:%d;appeared:", firstSubmit); !strings.HasPrefix(c1.Basis, want) {
			t.Fatalf("Basis = %q, want prefix %q", c1.Basis, want)
		}
		row := judgeRefsDismissedRow(t, c1, now)

		checkKept := func(step string) {
			t.Helper()
			j := judgeRefs(f.in, newJudgeIndex(f.in))
			c := judgeRefsWant(t, j, KindRefLeftBehind, key)
			if c.Basis != c1.Basis {
				t.Errorf("%s Basis = %q, want unchanged %q", step, c.Basis, c1.Basis)
			}
			actions, err := compareList(listInput{Now: now, Grace: 10 * time.Minute, Rows: []anomalyRow{row}, Result: j})
			if err != nil {
				t.Fatalf("%s compareList: %v", step, err)
			}
			if len(actions) != 1 || actions[0].Action != listKeep {
				t.Errorf("%s actions = %+v, want one keep", step, actions)
			}
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c1"})
		checkKept("approved")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-45"})
		checkKept("boarded")

		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		secondSubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		c2 := judgeRefsWant(t, j, KindRefLeftBehind, key)
		if want := fmt.Sprintf("event:%d;appeared:", secondSubmit); !strings.HasPrefix(c2.Basis, want) {
			t.Fatalf("resubmit Basis = %q, want prefix %q", c2.Basis, want)
		}
		if c2.Basis == c1.Basis {
			t.Fatalf("resubmit Basis = %q, want it to change from %q", c2.Basis, c1.Basis)
		}
		actions, err := compareList(listInput{Now: now, Grace: 0, Rows: []anomalyRow{row}, Result: j})
		if err != nil {
			t.Fatalf("resubmit compareList: %v", err)
		}
		if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise {
			t.Fatalf("resubmit actions = %+v, want clear then create raised", actions)
		}
		if actions[1].Candidate.Key != key || actions[1].Candidate.Basis != c2.Basis {
			t.Errorf("resubmit candidate = %+v, want %+v", actions[1].Candidate, c2)
		}
	})

	t.Run("segment dismissal holds across reboard to another branch", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/unit"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/unit", now),
			judgeRefsRemoteBranch("merge/seg-1", now.Add(-time.Hour)),
			judgeRefsRemoteBranch("merge/seg-2", now),
		}
		key := fmt.Sprintf("item/%d/branch/merge/seg-1", unit)
		c1 := judgeRefsWant(t, judgeRefs(f.in, newJudgeIndex(f.in)), KindRefLeftBehind, key)
		row := judgeRefsDismissedRow(t, c1, now)
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/seg-2"})
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		c2 := judgeRefsWant(t, j, KindRefLeftBehind, key)
		if c2.Basis != c1.Basis {
			t.Errorf("Basis = %q, want unchanged %q", c2.Basis, c1.Basis)
		}
		actions, err := compareList(listInput{Now: now, Grace: 10 * time.Minute, Rows: []anomalyRow{row}, Result: j})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Errorf("actions = %+v, want one keep", actions)
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/seg-2", unit))
	})

	t.Run("approval without submit keeps dismissal across replan and board then resubmit re-raises", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/old"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c1"})
		appeared := now.Add(-time.Hour)
		f.in.Facts.Branches = []external.Branch{
			judgeRefsRemoteBranch("feature/old", appeared),
			judgeRefsRemoteBranch("feature/current", now),
		}
		key := fmt.Sprintf("item/%d/branch/feature/old", unit)
		c1 := judgeRefsWant(t, judgeRefs(f.in, newJudgeIndex(f.in)), KindRefLeftBehind, key)
		if want := fmt.Sprintf("event:%d;appeared:%s", approved, judgeExpectedBasisTime(appeared)); c1.Basis != want {
			t.Fatalf("Basis = %q, want %q", c1.Basis, want)
		}
		row := judgeRefsDismissedRow(t, c1, now)
		checkKept := func(step string) {
			t.Helper()
			j := judgeRefs(f.in, newJudgeIndex(f.in))
			c := judgeRefsWant(t, j, KindRefLeftBehind, key)
			if c.Basis != c1.Basis {
				t.Errorf("%s Basis = %q, want unchanged %q", step, c.Basis, c1.Basis)
			}
			actions, err := compareList(listInput{Now: now, Grace: 10 * time.Minute, Rows: []anomalyRow{row}, Result: j})
			if err != nil {
				t.Fatalf("%s compareList: %v", step, err)
			}
			if len(actions) != 1 || actions[0].Action != listKeep {
				t.Errorf("%s actions = %+v, want one keep", step, actions)
			}
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
		checkKept("replanned")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-45"})
		checkKept("boarded")

		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, Commit: "c1"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/current"})
		resubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		c2 := judgeRefsWant(t, j, KindRefLeftBehind, key)
		if want := fmt.Sprintf("event:%d;appeared:", resubmit); !strings.HasPrefix(c2.Basis, want) {
			t.Fatalf("resubmit Basis = %q, want prefix %q", c2.Basis, want)
		}
		if c2.Basis == c1.Basis {
			t.Fatalf("resubmit Basis = %q, want it to change from %q", c2.Basis, c1.Basis)
		}
		actions, err := compareList(listInput{Now: now, Grace: 0, Rows: []anomalyRow{row}, Result: j})
		if err != nil {
			t.Fatalf("resubmit compareList: %v", err)
		}
		if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise {
			t.Fatalf("resubmit actions = %+v, want clear then create raised", actions)
		}
	})
}

// TestJudgeRefsLeftBehindFailedSegmentWorktrees reproduces a unit that reboarded after a
// failed segment while several work item worktrees were still present when it
// was submitted again.
func TestJudgeRefsLeftBehindFailedSegmentWorktrees(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 105, "Reconciliation leftover branch")
	w1 := f.item(ledger.KindWorkItem, unit, 0, "Judge segment leftovers")
	w2 := f.item(ledger.KindWorkItem, unit, 0, "Judge leftovers after submission")
	w3 := f.item(ledger.KindWorkItem, unit, 0, "Add tests")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/105-reconcile-leftovers"})
	for i, wi := range []ledger.ItemID{w1, w2, w3} {
		branch := fmt.Sprintf("feature/wi-105-%d", i+1)
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: branch})
		f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
	}
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c1"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c1"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-105-1"})
	unboard := f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "segment check failed"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/105-reconcile-leftovers"})
	resubmit := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "c2"})

	f.in.Facts.Branches = []external.Branch{
		judgeRefsRemoteBranch("feature/105-reconcile-leftovers", now),
		judgeRefsRemoteBranch("merge/unit-105-1", now.Add(-4*time.Hour)),
		judgeRefsRemoteBranch("feature/wi-105-1", now.Add(-5*time.Hour)),
		judgeRefsRemoteBranch("feature/wi-105-2", now.Add(-4*time.Hour)),
		judgeRefsRemoteBranch("feature/wi-105-3", now.Add(-3*time.Hour)),
	}
	for i := 1; i <= 3; i++ {
		f.in.Facts.Worktrees = append(f.in.Facts.Worktrees, external.Worktree{
			Path:       fmt.Sprintf("/w/wi-105-%d", i),
			Clone:      "/c1",
			Branch:     fmt.Sprintf("feature/wi-105-%d", i),
			AppearedAt: now.Add(-time.Hour),
		})
	}
	wantKeys := []string{
		fmt.Sprintf("item/%d/branch/feature/wi-105-1", unit),
		fmt.Sprintf("item/%d/branch/feature/wi-105-2", unit),
		fmt.Sprintf("item/%d/branch/feature/wi-105-3", unit),
		fmt.Sprintf("item/%d/branch/merge/unit-105-1", unit),
	}
	check := func(step string) judgement {
		t.Helper()
		j := judgeRefs(f.in, newJudgeIndex(f.in))
		if len(j.Found) != len(wantKeys) {
			t.Fatalf("%s Found = %s, want %d candidates", step, judgeRefsFoundKeys(j), len(wantKeys))
		}
		got := make([]string, len(j.Found))
		for i, c := range j.Found {
			got[i] = c.Key
		}
		judgeRefsSameStrings(t, step+" keys", got, wantKeys)
		seg := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/unit-105-1", unit))
		if want := fmt.Sprintf("event:%d;appeared:", unboard); !strings.HasPrefix(seg.Basis, want) {
			t.Errorf("%s segment Basis = %q, want prefix %q", step, seg.Basis, want)
		}
		if !strings.Contains(seg.Text, "segment unboarded") {
			t.Errorf("%s segment Text = %q, missing segment unboarded", step, seg.Text)
		}
		for i, wi := range []ledger.ItemID{w1, w2, w3} {
			c := judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/wi-105-%d", unit, i+1))
			if want := fmt.Sprintf("event:%d;appeared:", resubmit); !strings.HasPrefix(c.Basis, want) {
				t.Errorf("%s work item %d Basis = %q, want prefix %q", step, wi, c.Basis, want)
			}
			for _, part := range []string{
				fmt.Sprintf("work item %d branch", wi),
				fmt.Sprintf("worktree /w/wi-105-%d", i+1),
			} {
				if !strings.Contains(c.Text, part) {
					t.Errorf("%s work item %d Text = %q, missing %q", step, wi, c.Text, part)
				}
			}
		}
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/feature/105-reconcile-leftovers", unit))
		judgeRefsAbsent(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/merge/unit-105-2", unit))
		return j
	}
	check("resubmit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "c2"})
	f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-105-2"})
	f.in.Facts.Branches = append(f.in.Facts.Branches, judgeRefsRemoteBranch("merge/unit-105-2", now))
	check("reboard")
}

func judgeRefsAgentLink(f *judgeFixture, item ledger.ItemID, ref string) {
	f.in.AgentLinks = append(f.in.AgentLinks, ledger.AgentLink{
		ID:      ledger.LinkID(len(f.in.AgentLinks) + 1),
		Project: f.in.Project.ID,
		Item:    item,
		Kind:    ledger.LinkAgent,
		Ref:     ref,
	})
}

func judgeRefsLocalBranch(name string, at time.Time) external.Branch {
	return external.Branch{Name: name, AppearedAt: at, Places: []external.Place{{Clone: "/c1"}}}
}

// TestJudgeRefsAgentBranchOpenUnit checks a subagent branch linked to a work item of an unfinished unit raises no anomaly whether or not a worktree exists.
func TestJudgeRefsAgentBranchOpenUnit(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	cases := []struct {
		name      string
		worktrees []external.Worktree
	}{
		{name: "no worktree"},
		{name: "worktree checks out the branch", worktrees: []external.Worktree{
			{Path: "/w/agent", Clone: "/c1", Branch: "worktree-agent-a7f20e", AppearedAt: now},
		}},
		{name: "worktree checks out the work branch", worktrees: []external.Worktree{
			{Path: "/w/agent", Clone: "/c1", Branch: "feature/wi", AppearedAt: now},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 45, "unit")
			wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
			judgeRefsAgentLink(f, wi, "a7f20e")
			f.in.Facts.Branches = []external.Branch{
				judgeRefsLocalBranch("feature/wi", now),
				judgeRefsLocalBranch("worktree-agent-a7f20e", now),
			}
			f.in.Facts.Worktrees = tc.worktrees

			j := judgeRefs(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 0 {
				t.Fatalf("Found = %s, want none", judgeRefsFoundKeys(j))
			}
		})
	}
}

// TestJudgeRefsAgentBranchLinkedToUnit checks a subagent branch linked directly to an unfinished unit raises no anomaly.
func TestJudgeRefsAgentBranchLinkedToUnit(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/u"})
	judgeRefsAgentLink(f, unit, "a7f20e")
	f.in.Facts.Branches = []external.Branch{
		judgeRefsLocalBranch("feature/u", now),
		judgeRefsLocalBranch("worktree-agent-a7f20e", now),
	}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 0 {
		t.Fatalf("Found = %s, want none", judgeRefsFoundKeys(j))
	}
}

// TestJudgeRefsAgentBranchLeftBehind checks a subagent branch still present after its unit ended is reported as left behind to the assignee and disappears with the branch.
func TestJudgeRefsAgentBranchLeftBehind(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "work item")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/wi"})
	ended := f.record(unit, ledger.EventRecord{Event: ledger.EventLanded})
	judgeRefsAgentLink(f, wi, "a7f20e")
	appeared := now.Add(-3 * time.Hour)
	f.in.Facts.Branches = []external.Branch{judgeRefsLocalBranch("worktree-agent-a7f20e", appeared)}

	key := fmt.Sprintf("item/%d/branch/worktree-agent-a7f20e", unit)
	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 1 {
		t.Fatalf("Found = %s, want only %s", judgeRefsFoundKeys(j), key)
	}
	c := judgeRefsWant(t, j, KindRefLeftBehind, key)
	judgeRefsSameRoles(t, c.Tell, []rules.Role{rules.RoleAssignee})
	if want := fmt.Sprintf("event:%d;appeared:%s", ended, judgeExpectedBasisTime(appeared)); c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}

	f.in.Facts.Branches = nil
	j = judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 0 {
		t.Fatalf("Found after the branch is deleted = %s, want none", judgeRefsFoundKeys(j))
	}
}

// TestJudgeRefsAgentBranchOtherOpenUnit checks a subagent branch tied to two units, by link on one and by registration on the other, is left alone until both have ended.
func TestJudgeRefsAgentBranchOtherOpenUnit(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	cases := []struct {
		name       string
		registered int // 0 for unit a, 1 for unit b
	}{
		{name: "link on the ended unit, registration on the open one", registered: 1},
		{name: "registration on the ended unit, link on the open one", registered: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			a := f.item(ledger.KindUnit, 0, 45, "unit a")
			b := f.item(ledger.KindUnit, 0, 46, "unit b")
			f.record(a, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			f.record(b, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
			units := []ledger.ItemID{a, b}
			f.record(units[tc.registered], ledger.EventRecord{Event: ledger.EventStarted, Branch: "worktree-agent-a7f20e"})
			judgeRefsAgentLink(f, units[1-tc.registered], "a7f20e")
			f.record(a, ledger.EventRecord{Event: ledger.EventLanded})
			f.in.Facts.Branches = []external.Branch{judgeRefsLocalBranch("worktree-agent-a7f20e", now)}

			j := judgeRefs(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 0 {
				t.Fatalf("Found with unit b open = %s, want none", judgeRefsFoundKeys(j))
			}

			f.record(b, ledger.EventRecord{Event: ledger.EventLanded})
			j = judgeRefs(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 2 {
				t.Fatalf("Found with both units ended = %s, want one per unit", judgeRefsFoundKeys(j))
			}
			judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/worktree-agent-a7f20e", a))
			judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/worktree-agent-a7f20e", b))
		})
	}
}

// TestJudgeRefsAgentBranchRegisteredAndLinked checks a unit that both registered the branch and has a link for it gets one left-behind anomaly.
func TestJudgeRefsAgentBranchRegisteredAndLinked(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "worktree-agent-a7f20e"})
	judgeRefsAgentLink(f, unit, "a7f20e")
	f.record(unit, ledger.EventRecord{Event: ledger.EventLanded})
	f.in.Facts.Branches = []external.Branch{judgeRefsLocalBranch("worktree-agent-a7f20e", now)}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 1 {
		t.Fatalf("Found = %s, want one left-behind anomaly", judgeRefsFoundKeys(j))
	}
	judgeRefsWant(t, j, KindRefLeftBehind, fmt.Sprintf("item/%d/branch/worktree-agent-a7f20e", unit))
}

// TestJudgeRefsAgentBranchNameMismatch checks branch names that are not exactly the prefix followed by a link's ref stay unrecorded.
func TestJudgeRefsAgentBranchNameMismatch(t *testing.T) {
	t.Parallel()
	now := judgeRefsNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/u"})
	judgeRefsAgentLink(f, unit, "a7f20e")
	f.in.Facts.Branches = []external.Branch{judgeRefsLocalBranch("feature/u", now)}
	names := []string{"worktree-agent-a7f20e-x", "worktree-a7f20e", "Worktree-Agent-a7f20e", "worktree-agent-A7F20E"}
	for _, name := range names {
		f.in.Facts.Branches = append(f.in.Facts.Branches, judgeRefsLocalBranch(name, now))
	}

	j := judgeRefs(f.in, newJudgeIndex(f.in))
	if len(j.Found) != len(names) {
		t.Fatalf("Found = %s, want one unrecorded anomaly per name", judgeRefsFoundKeys(j))
	}
	for _, name := range names {
		judgeRefsWant(t, j, KindRefUnrecorded, "branch/"+name)
	}
}
