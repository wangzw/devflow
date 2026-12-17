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
	for _, part := range []string{"feature/new", "远端", "/c1", "/c2", "/w/new", "#12"} {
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
	if !strings.Contains(detached.Text, "/w/detached") || !strings.Contains(detached.Text, "没有检出分支") {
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
	if !strings.Contains(emptyBranchPR.Text, "#9") || !strings.Contains(emptyBranchPR.Text, "没有分支") {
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
	for _, part := range []string{fmt.Sprintf("单元 %d", unit), "example/app#45", "feature/u", "远端", "/c1", "/c2", "/w/u", "#20"} {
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

// TestJudgeRefsBranchMissing checks missing working branches, the latest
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
	for _, part := range []string{fmt.Sprintf("单元 %d", unit), "example/app#45", "feature/unit-missing"} {
		if !strings.Contains(u.Text, part) {
			t.Errorf("unit Text = %q, missing %q", u.Text, part)
		}
	}
	w := judgeRefsWant(t, j, KindBranchMissing, fmt.Sprintf("item/%d", wi))
	if want := fmt.Sprintf("event:%d", wiLast); w.Basis != want {
		t.Errorf("wi Basis = %q, want %q", w.Basis, want)
	}
	if !strings.Contains(w.Text, fmt.Sprintf("工作项 %d", wi)) || !strings.Contains(w.Text, "feature/wi-missing") {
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
