package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const (
	jctTarget = "9999999999999999999999999999999999999999"
	jctC1     = "1111111111111111111111111111111111111111"
	jctC2     = "2222222222222222222222222222222222222222"
	jctC3     = "3333333333333333333333333333333333333333"
	jctC4     = "4444444444444444444444444444444444444444"
	jctC5     = "5555555555555555555555555555555555555555"
	jctC6     = "6666666666666666666666666666666666666666"
	jctC7     = "7777777777777777777777777777777777777777"
)

func jctNow() time.Time {
	return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
}

func jctSetBranch(f *judgeFixture, name string, places ...external.Place) {
	f.in.Facts.Branches = append(f.in.Facts.Branches, external.Branch{Name: name, Places: places})
}

func jctRemote(commit string, changedAt time.Time) external.Place {
	return external.Place{Remote: true, Commit: commit, ChangedAt: changedAt}
}

func jctClone(path, commit string, changedAt time.Time) external.Place {
	return external.Place{Clone: path, Commit: commit, ChangedAt: changedAt}
}

func jctMakeUnit(f *judgeFixture, branch string, issue int, title string, at time.Time) ledger.ItemID {
	id := f.item(ledger.KindUnit, 0, issue, title)
	f.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, At: at})
	f.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: branch, At: at})
	return id
}

func jctMakeLanded(f *judgeFixture, branch, commit string, at time.Time) ledger.ItemID {
	id := f.item(ledger.KindUnit, 0, 45, "Landed unit")
	f.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, At: at})
	f.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: branch, At: at})
	f.record(id, ledger.EventRecord{Event: ledger.EventLanded, Commit: commit, At: at.Add(time.Minute)})
	return id
}

func jctJudge(f *judgeFixture) judgement {
	return judgeCommits(f.in, newJudgeIndex(f.in))
}

func jctReachAll(t *testing.T, f *judgeFixture, answer func(from, commit string) bool) []reachQuery {
	t.Helper()
	queries := neededReach(f.in)
	for _, q := range queries {
		for _, c := range q.Commits {
			f.in.Reach[reachKey{From: q.From, Commit: c}] = answer(q.From, c)
		}
	}
	return queries
}

func jctFind(j judgement, kind Kind, key string) (candidate, bool) {
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			return c, true
		}
	}
	return candidate{}, false
}

func jctHasFrozen(j judgement, kind Kind, key string) bool {
	for _, k := range j.Frozen {
		if k.Kind == kind && k.Key == key {
			return true
		}
	}
	return false
}

func jctRequireFrozen(t *testing.T, j judgement, kind Kind, key string) {
	t.Helper()
	if !jctHasFrozen(j, kind, key) {
		t.Errorf("Frozen lacks %s %q: %+v", kind, key, j.Frozen)
	}
}

func jctRequireNoFrozen(t *testing.T, j judgement) {
	t.Helper()
	if len(j.Frozen) != 0 {
		t.Errorf("Frozen = %+v, want none", j.Frozen)
	}
}

func jctRequireNoCandidate(t *testing.T, j judgement, kind Kind, key string) {
	t.Helper()
	if c, ok := jctFind(j, kind, key); ok {
		t.Errorf("unexpected candidate %s %q: %+v", kind, key, c)
	}
}

func jctCloneReach(src map[reachKey]bool) map[reachKey]bool {
	out := make(map[reachKey]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// TestJudgeCommitsAfterSubmitBasic checks a newly pushed tip after submission and its candidate fields and query.
func TestJudgeCommitsAfterSubmitBasic(t *testing.T) {
	t.Parallel()
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	at := now.Add(time.Minute)
	unit := jctMakeUnit(f, "feature/x", 44, "Validate new config item", at)
	subAt := now.Add(2 * time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
	jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt.Add(time.Minute)))

	queries := jctReachAll(t, f, func(from, commit string) bool { return false })
	wantQueries := []reachQuery{
		{From: jctC1, Commits: []string{jctC2}},
		{From: jctTarget, Commits: []string{jctC2}},
	}
	if !reflect.DeepEqual(queries, wantQueries) {
		t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
	}

	j := jctJudge(f)
	jctRequireNoFrozen(t, j)
	if len(j.Found) != 1 {
		t.Fatalf("Found = %+v, want one candidate", j.Found)
	}
	c := j.Found[0]
	if c.Kind != KindCommitsAfterSubmit || c.Key != "item/1" || c.Item != unit {
		t.Errorf("candidate identity = %s %q item %d, want commits-after-submit item/1 item %d", c.Kind, c.Key, c.Item, unit)
	}
	if c.Project != 1 {
		t.Errorf("Project = %d, want 1", c.Project)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
	}
	if want := "event:4"; c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	if !reflect.DeepEqual(c.Tips, []string{jctC2}) {
		t.Errorf("Tips = %v, want [%s]", c.Tips, jctC2)
	}
	if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceRemote, external.SourceClone}) {
		t.Errorf("Sources = %v, want remote and clone", c.Sources)
	}
	if !c.Grace {
		t.Errorf("Grace = false, want true")
	}
	wantText := "Unit 1 (example/app#44 Validate new config item): new commits after the submitted commit 1111111: remote 2222222"
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
}

// TestJudgeCommitsAfterSubmitNotNew checks cases that do not count as new commits after submission.
func TestJudgeCommitsAfterSubmitNotNew(t *testing.T) {
	t.Parallel()

	t.Run("tip same as submitted", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		jctSetBranch(f, "feature/x",
			jctRemote(jctC1[:7], subAt.Add(time.Minute)),
			jctClone("/src/app", jctC1, subAt.Add(time.Minute)),
		)
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		jctRequireNoCandidate(t, j, KindCommitsAfterSubmit, "item/1")
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("remote tip older than submitted", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt.Add(time.Minute)))
		jctReachAll(t, f, func(from, commit string) bool { return from == jctC1 })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("tip already on target branch", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		jctSetBranch(f, "feature/x", jctClone("/src/app", jctC2, subAt.Add(time.Minute)))
		jctReachAll(t, f, func(from, commit string) bool { return from == jctTarget })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("changed at equals submission time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt))
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("changed before submission time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt.Add(-time.Second)))
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("branch absent from facts", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: at.Add(time.Minute)})
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("unit without commit", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Title", at)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Note: "only changed config", At: at.Add(time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, at.Add(2*time.Minute)))
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none for submitted without commit", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}

		f2 := newJudgeFixture(now)
		f2.in.Facts.TargetHead = jctTarget
		u2 := jctMakeUnit(f2, "feature/y", 45, "Title 2", at)
		f2.record(u2, ledger.EventRecord{Event: ledger.EventSubmitted, Note: "no commit", At: at.Add(time.Minute)})
		f2.record(u2, ledger.EventRecord{Event: ledger.EventApproved, At: at.Add(2 * time.Minute)})
		jctSetBranch(f2, "feature/y", jctRemote(jctC2, at.Add(3*time.Minute)))
		if got := neededReach(f2.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none for approved without commit", got)
		}
		j2 := jctJudge(f2)
		jctRequireNoFrozen(t, j2)
		if len(j2.Found) != 0 {
			t.Errorf("Found = %+v, want none", j2.Found)
		}
	})

	t.Run("started without branch", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		unit := f.item(ledger.KindUnit, 0, 44, "Title")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1})
		jctSetBranch(f, "", jctRemote(jctC2, now.Add(time.Minute)))
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})
}

// TestJudgeCommitsAfterSubmitPlaces checks several places, per-place timing, tip dedupe, and sorted output.
func TestJudgeCommitsAfterSubmitPlaces(t *testing.T) {
	t.Parallel()
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	at := now.Add(time.Minute)
	unit := jctMakeUnit(f, "feature/x", 44, "Multiple branches", at)
	subAt := now.Add(2 * time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
	jctSetBranch(f, "feature/x",
		jctRemote(jctC4, subAt.Add(time.Minute)),
		jctClone("/src/a", jctC4, subAt.Add(2*time.Minute)),
		jctClone("/src/b", jctC2, subAt.Add(3*time.Minute)),
		jctClone("/src/c", jctC3, subAt.Add(-time.Minute)),
		jctClone("/src/d", jctC1, subAt.Add(time.Minute)),
	)

	queries := jctReachAll(t, f, func(from, commit string) bool { return false })
	wantQueries := []reachQuery{
		{From: jctC1, Commits: []string{jctC2, jctC4}},
		{From: jctTarget, Commits: []string{jctC2, jctC4}},
	}
	if !reflect.DeepEqual(queries, wantQueries) {
		t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
	}
	j := jctJudge(f)
	jctRequireNoFrozen(t, j)
	c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
	if !ok {
		t.Fatalf("candidate not found: %+v", j.Found)
	}
	if !reflect.DeepEqual(c.Tips, []string{jctC2, jctC4}) {
		t.Errorf("Tips = %v, want sorted deduplicated [%s %s]", c.Tips, jctC2, jctC4)
	}
	for _, part := range []string{
		"clone /src/a 4444444",
		"clone /src/b 2222222",
		"remote 4444444",
		"the submitted commit 1111111",
	} {
		if !strings.Contains(c.Text, part) {
			t.Errorf("Text %q lacks %q", c.Text, part)
		}
	}
	if strings.Contains(c.Text, "3333333") || strings.Contains(c.Text, "clone /src/c") || strings.Contains(c.Text, "clone /src/d") {
		t.Errorf("Text %q includes filtered place", c.Text)
	}
}

// TestJudgeCommitsAfterSubmitStates checks approved units, time bases, backfilled events, and reopened anchors.
func TestJudgeCommitsAfterSubmitStates(t *testing.T) {
	t.Parallel()

	t.Run("approved commit replaces submitted and uses submission time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Approved unit", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: now.Add(3 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC3, subAt.Add(30*time.Second)))

		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC2, Commits: []string{jctC3}},
			{From: jctTarget, Commits: []string{jctC3}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want queries from approved commit", queries)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
		if !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		}
		if !strings.Contains(c.Text, "the approved commit 2222222") {
			t.Errorf("Text = %q, want approved commit", c.Text)
		}
		if !reflect.DeepEqual(c.Tips, []string{jctC3}) {
			t.Errorf("Tips = %v, want [%s]", c.Tips, jctC3)
		}
	})

	t.Run("approved commit rejects change at submission time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Approved unit", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: now.Add(3 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC3, subAt))
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("approved without commit uses submitted commit", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "approval without commit", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, At: now.Add(3 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt.Add(time.Minute)))
		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC1, Commits: []string{jctC2}},
			{From: jctTarget, Commits: []string{jctC2}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want queries from submitted commit", queries)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
		if !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		}
		if !strings.Contains(c.Text, "the submitted commit 1111111") {
			t.Errorf("Text = %q, want submitted commit", c.Text)
		}
	})

	t.Run("approved without submission compares with approval time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		appAt := now.Add(2 * time.Minute)

		equal := newJudgeFixture(now)
		equal.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(equal, "feature/x", 44, "direct approval", at)
		equal.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: appAt})
		jctSetBranch(equal, "feature/x", jctRemote(jctC3, appAt))
		if got := neededReach(equal.in); len(got) != 0 {
			t.Errorf("neededReach (equal) = %+v, want none", got)
		}
		je := jctJudge(equal)
		jctRequireNoFrozen(t, je)
		if len(je.Found) != 0 {
			t.Errorf("Found (equal) = %+v, want none", je.Found)
		}

		later := newJudgeFixture(now)
		later.in.Facts.TargetHead = jctTarget
		u2 := jctMakeUnit(later, "feature/x", 44, "direct approval", at)
		later.record(u2, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: appAt})
		jctSetBranch(later, "feature/x", jctRemote(jctC3, appAt.Add(time.Second)))
		queries := jctReachAll(t, later, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC2, Commits: []string{jctC3}},
			{From: jctTarget, Commits: []string{jctC3}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach (later) = %+v, want queries from approved commit", queries)
		}
		jl := jctJudge(later)
		jctRequireNoFrozen(t, jl)
		if c, ok := jctFind(jl, KindCommitsAfterSubmit, "item/1"); !ok {
			t.Fatalf("candidate not found: %+v", jl.Found)
		} else if !strings.Contains(c.Text, "the approved commit 2222222") {
			t.Errorf("Text = %q, want approved commit", c.Text)
		}
	})

	t.Run("approved without submission backfilled skips time check", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "backfilled approval", at)
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, Backfilled: true, At: now.Add(2 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC3, now.Add(-time.Hour)))
		jctReachAll(t, f, func(from, commit string) bool { return false })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1"); !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		} else if !strings.Contains(c.Text, "the approved commit 2222222") {
			t.Errorf("Text = %q, want approved commit", c.Text)
		}
	})

	t.Run("latest submission backfilled skips time check", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "backfilled submission", at)
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, Backfilled: true, At: now.Add(2 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, now.Add(-time.Hour)))
		jctReachAll(t, f, func(from, commit string) bool { return false })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if _, ok := jctFind(j, KindCommitsAfterSubmit, "item/1"); !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		}
	})

	t.Run("approved after backfilled submission skips time check", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "approval after backfilled submission", at)
		approvedAt := now.Add(2 * time.Minute)
		submittedAt := now.Add(4 * time.Minute)
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, Backfilled: true, At: submittedAt})
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC1, At: approvedAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, now.Add(3*time.Minute)))
		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC1, Commits: []string{jctC2}},
			{From: jctTarget, Commits: []string{jctC2}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
		if !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		}
		if !strings.Contains(c.Text, "the approved commit 1111111") {
			t.Errorf("Text = %q, want approved commit", c.Text)
		}
	})

	t.Run("events before latest reopened ignored", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "reopen", at)
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: now.Add(2 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: now.Add(3 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventReturned, Note: "redo", At: now.Add(4 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventReopened, Note: "reopen", At: now.Add(5 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, At: now.Add(6 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x", At: now.Add(7 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC3, At: now.Add(8 * time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC4, now.Add(9*time.Minute)))

		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC3, Commits: []string{jctC4}},
			{From: jctTarget, Commits: []string{jctC4}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want queries from %s", queries, jctC3)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
		if !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		}
		if !strings.Contains(c.Text, "the submitted commit 3333333") {
			t.Errorf("Text = %q, want reopened submission commit", c.Text)
		}
	})

	t.Run("approved after reopen without submission uses approval time", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		appAt := now.Add(6 * time.Minute)
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "approval after reopen", at)
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: now.Add(2 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2, At: now.Add(3 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventReopened, Note: "reopen", At: now.Add(4 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, At: now.Add(5 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x", At: now.Add(5 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC3, At: appAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC4, appAt.Add(time.Second)))

		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC3, Commits: []string{jctC4}},
			{From: jctTarget, Commits: []string{jctC4}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want queries from %s", queries, jctC3)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1"); !ok {
			t.Fatalf("candidate not found: %+v", j.Found)
		} else if !strings.Contains(c.Text, "the approved commit 3333333") {
			t.Errorf("Text = %q, want reopened approval commit", c.Text)
		}
	})
}

// TestJudgeCommitsAfterSubmitBasisAndText checks basis from the last event, item descriptions, and short commits.
func TestJudgeCommitsAfterSubmitBasisAndText(t *testing.T) {
	t.Parallel()
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	at := now.Add(time.Minute)
	u := jctMakeUnit(f, "feature/x", 0, "Unit without issue", at)
	subAt := now.Add(2 * time.Minute)
	f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
	replanID := f.record(u, ledger.EventRecord{Event: ledger.EventReplanned, Note: "change plan", At: subAt.Add(time.Minute)})
	jctSetBranch(f, "feature/x", jctClone("/src/work", jctC2, subAt.Add(2*time.Minute)))

	jctReachAll(t, f, func(from, commit string) bool { return false })
	j := jctJudge(f)
	jctRequireNoFrozen(t, j)
	c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
	if !ok {
		t.Fatalf("candidate not found: %+v", j.Found)
	}
	if want := fmt.Sprintf("event:%d", replanID); c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	wantText := "Unit 1 (Unit without issue): new commits after the submitted commit 1111111: clone /src/work 2222222"
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
	if strings.Contains(c.Text, jctC1) || strings.Contains(c.Text, jctC2) {
		t.Errorf("Text = %q, want commits shortened to 7 characters", c.Text)
	}
}

// TestJudgeCommitsLandedMissing checks landed-commit-missing presence, absence, grouping, and missing answers.
func TestJudgeCommitsLandedMissing(t *testing.T) {
	t.Parallel()

	t.Run("landed commit absent from target", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeLanded(f, "feature/x", jctC1, at)
		f.in.Facts.Branches = nil

		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{{From: jctTarget, Commits: []string{jctC1}}}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindLandedCommitMissing || c.Key != "item/1" || c.Item != unit {
			t.Errorf("identity = %s %q item %d, want landed-commit-missing item/1 item %d", c.Kind, c.Key, c.Item, unit)
		}
		if c.Project != 1 {
			t.Errorf("Project = %d, want 1", c.Project)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		if want := "event:4"; c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceRemote}) {
			t.Errorf("Sources = %v, want remote", c.Sources)
		}
		if !c.Grace {
			t.Errorf("Grace = false, want true")
		}
		if len(c.Tips) != 0 {
			t.Errorf("Tips = %v, want none", c.Tips)
		}
		wantText := "Unit 1 (example/app#45 Landed unit): recorded commit 1111111 is not on the target branch"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("landed commit on target", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		jctMakeLanded(f, "feature/x", jctC1, at)
		jctReachAll(t, f, func(from, commit string) bool { return true })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
	})

	t.Run("multiple landed units group and freeze only missing", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u1 := jctMakeLanded(f, "feature/u1", jctC1, at)
		u2 := jctMakeLanded(f, "feature/u2", jctC2, at)
		_ = u1
		_ = u2

		queries := neededReach(f.in)
		wantQueries := []reachQuery{{From: jctTarget, Commits: []string{jctC1, jctC2}}}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
		}
		f.in.Reach[reachKey{From: jctTarget, Commit: jctC1}] = false
		j := jctJudge(f)
		if c, ok := jctFind(j, KindLandedCommitMissing, "item/1"); !ok {
			t.Errorf("missing candidate for first lost commit")
		} else if !strings.Contains(c.Text, "1111111") {
			t.Errorf("Text = %q, want first commit", c.Text)
		}
		if len(j.Frozen) != 1 || j.Frozen[0] != (candidateKey{Kind: KindLandedCommitMissing, Key: "item/2"}) {
			t.Errorf("Frozen = %+v, want only item/2", j.Frozen)
		}
		jctRequireNoCandidate(t, j, KindLandedCommitMissing, "item/2")
	})

	t.Run("ignores units not currently landed and uses latest landed", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)

		reopened := jctMakeLanded(f, "feature/r", jctC1, at)
		f.record(reopened, ledger.EventRecord{Event: ledger.EventReopened, Note: "rework", At: at.Add(2 * time.Minute)})

		again := jctMakeLanded(f, "feature/a", jctC1, at)
		f.record(again, ledger.EventRecord{Event: ledger.EventReopened, Note: "rework", At: at.Add(2 * time.Minute)})
		f.record(again, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, At: at.Add(3 * time.Minute)})
		f.record(again, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/a", At: at.Add(3 * time.Minute)})
		f.record(again, ledger.EventRecord{Event: ledger.EventLanded, Commit: jctC5, At: at.Add(4 * time.Minute)})
		f.in.Facts.Branches = nil

		queries := neededReach(f.in)
		wantQueries := []reachQuery{{From: jctTarget, Commits: []string{jctC5}}}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want only latest landed commit", queries)
		}
		jctReachAll(t, f, func(from, commit string) bool { return false })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one candidate", j.Found)
		}
		if j.Found[0].Key != "item/2" || !strings.Contains(j.Found[0].Text, "5555555") {
			t.Errorf("candidate = %+v, want latest landed commit of item/2", j.Found[0])
		}
	})

	t.Run("missing target head freezes landed units", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = ""
		at := now.Add(time.Minute)
		jctMakeLanded(f, "feature/x", jctC1, at)
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach = %+v, want none", got)
		}
		j := jctJudge(f)
		if len(j.Found) != 0 {
			t.Errorf("Found = %+v, want none", j.Found)
		}
		want := []candidateKey{{Kind: KindLandedCommitMissing, Key: "item/1"}}
		if !reflect.DeepEqual(j.Frozen, want) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
		}
	})
}

// TestJudgeCommitsTargetUnrecorded checks target-commit-unrecorded candidates and recorded commits skipped.
func TestJudgeCommitsTargetUnrecorded(t *testing.T) {
	t.Parallel()
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	f.in.Target = []external.TargetCommit{
		{Commit: jctC1, Subject: "Fix config reading", Author: "engineer-1", SeenAt: now},
		{Commit: jctC2, Subject: "push directly", Author: "architect-a", SeenAt: now.Add(time.Minute)},
		{Commit: jctC3, Subject: "recorded change", Author: "engineer-2", SeenAt: now.Add(2 * time.Minute)},
		{Commit: jctC1, Subject: "duplicate one", Author: "engineer-1", SeenAt: now},
	}
	f.in.UnitOf = map[string]ledger.ItemID{jctC3: 15}
	f.in.Facts.Branches = nil

	if got := neededReach(f.in); len(got) != 0 {
		t.Errorf("neededReach = %+v, want none", got)
	}
	j := jctJudge(f)
	jctRequireNoFrozen(t, j)
	if len(j.Found) != 2 {
		t.Fatalf("Found = %+v, want two candidates", j.Found)
	}
	c1, ok := jctFind(j, KindTargetCommitUnrecorded, "commit/"+jctC1)
	if !ok {
		t.Fatalf("candidate for %s not found", jctC1)
	}
	if c1.Project != 1 || c1.Item != 0 || c1.Basis != "" {
		t.Errorf("candidate fields = project %d item %d basis %q, want project 1 item 0 empty basis", c1.Project, c1.Item, c1.Basis)
	}
	if !reflect.DeepEqual(c1.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want owner", c1.Tell)
	}
	if !reflect.DeepEqual(c1.Sources, []external.Source{external.SourceRemote}) {
		t.Errorf("Sources = %v, want remote", c1.Sources)
	}
	if !c1.Grace {
		t.Errorf("Grace = false, want true")
	}
	wantText := "commit 1111111 on the target branch (Fix config reading, engineer-1) does not belong to any registered segment"
	if c1.Text != wantText {
		t.Errorf("Text = %q, want %q", c1.Text, wantText)
	}
	c2, ok := jctFind(j, KindTargetCommitUnrecorded, "commit/"+jctC2)
	if !ok {
		t.Fatalf("candidate for %s not found", jctC2)
	}
	if !strings.Contains(c2.Text, "2222222") || !strings.Contains(c2.Text, "push directly") || !strings.Contains(c2.Text, "architect-a") {
		t.Errorf("Text = %q, want short commit, subject, and author", c2.Text)
	}
	jctRequireNoCandidate(t, j, KindTargetCommitUnrecorded, "commit/"+jctC3)

	f2 := newJudgeFixture(now)
	f2.in.Facts.TargetHead = jctTarget
	f2.in.Target = []external.TargetCommit{{Commit: jctC4, Subject: "Unit zero", Author: "someone", SeenAt: now}}
	f2.in.UnitOf = map[string]ledger.ItemID{jctC4: 0}
	j2 := jctJudge(f2)
	jctRequireNoFrozen(t, j2)
	c4, ok := jctFind(j2, KindTargetCommitUnrecorded, "commit/"+jctC4)
	if !ok {
		t.Fatalf("zero UnitOf entry treated as recorded: %+v", j2.Found)
	}
	if !strings.Contains(c4.Text, "4444444") {
		t.Errorf("Text = %q, want short commit", c4.Text)
	}
}

// TestJudgeCommitsFixedCases covers the fixed testing scenarios that involve these checks.
func TestJudgeCommitsFixedCases(t *testing.T) {
	t.Parallel()

	t.Run("history rewritten and resubmitted without push", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		u := jctMakeUnit(f, "feature/x", 44, "rewrite history", at)
		firstAt := now.Add(2 * time.Minute)
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: firstAt})
		jctSetBranch(f, "feature/x", jctRemote(jctC1, firstAt))

		rewriteAt := now.Add(5 * time.Minute)
		f.record(u, ledger.EventRecord{Event: ledger.EventReturned, Note: "rewrite history", At: now.Add(3 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x", At: now.Add(4 * time.Minute)})
		f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC2, At: rewriteAt})
		f.in.Facts.Branches = nil
		jctSetBranch(f, "feature/x",
			jctRemote(jctC1, firstAt),
			jctClone("/src/work", jctC2, rewriteAt),
		)
		if got := neededReach(f.in); len(got) != 0 {
			t.Errorf("neededReach before push = %+v, want none", got)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found before push = %+v, want none", j.Found)
		}

		f.in.Facts.Branches = nil
		jctSetBranch(f, "feature/x",
			jctRemote(jctC3, now.Add(6*time.Minute)),
			jctClone("/src/work", jctC2, rewriteAt),
		)
		jctReachAll(t, f, func(from, commit string) bool { return false })
		j = jctJudge(f)
		jctRequireNoFrozen(t, j)
		c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1")
		if !ok {
			t.Fatalf("candidate after push not found: %+v", j.Found)
		}
		if !reflect.DeepEqual(c.Tips, []string{jctC3}) {
			t.Errorf("Tips = %v, want [%s]", c.Tips, jctC3)
		}
	})

	t.Run("force push removes landed commit then restores it", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		jctMakeLanded(f, "feature/x", jctC1, at)
		f.in.Facts.Branches = nil

		jctReachAll(t, f, func(from, commit string) bool { return false })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if _, ok := jctFind(j, KindLandedCommitMissing, "item/1"); !ok {
			t.Fatalf("candidate not found after force push: %+v", j.Found)
		}

		f.in.Reach[reachKey{From: jctTarget, Commit: jctC1}] = true
		j = jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 0 {
			t.Errorf("Found after restore = %+v, want none", j.Found)
		}
	})

	t.Run("first segment unrecorded second recorded", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		f.in.Target = []external.TargetCommit{
			{Commit: jctC1, Subject: "previous segment 1", Author: "engineer-1", SeenAt: now},
			{Commit: jctC2, Subject: "previous segment 2", Author: "engineer-1", SeenAt: now},
			{Commit: jctC3, Subject: "next segment", Author: "engineer-2", SeenAt: now.Add(time.Minute)},
		}
		f.in.UnitOf = map[string]ledger.ItemID{jctC3: 14}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 2 {
			t.Fatalf("Found = %+v, want two candidates", j.Found)
		}
		if _, ok := jctFind(j, KindTargetCommitUnrecorded, "commit/"+jctC1); !ok {
			t.Errorf("missing candidate for first segment first commit")
		}
		if _, ok := jctFind(j, KindTargetCommitUnrecorded, "commit/"+jctC2); !ok {
			t.Errorf("missing candidate for first segment second commit")
		}
		jctRequireNoCandidate(t, j, KindTargetCommitUnrecorded, "commit/"+jctC3)
	})
}

// TestJudgeCommitsReachQueries checks query grouping, deduplication, sorting, and per-unit freezing when one answer is missing.
func TestJudgeCommitsReachQueries(t *testing.T) {
	t.Parallel()
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	at := now.Add(time.Minute)
	subAt := now.Add(2 * time.Minute)

	uA := jctMakeUnit(f, "feature/a", 41, "Unit A", at)
	f.record(uA, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
	jctSetBranch(f, "feature/a", jctRemote(jctC3, subAt.Add(time.Minute)))

	uB := jctMakeUnit(f, "feature/b", 42, "Unit B", at)
	f.record(uB, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC2, At: subAt})
	jctSetBranch(f, "feature/b", jctClone("/src/b", jctC4, subAt.Add(time.Minute)))

	jctMakeLanded(f, "feature/c", jctC5, at)
	jctMakeLanded(f, "feature/d", jctC6, at)
	f.in.Target = []external.TargetCommit{
		{Commit: jctC7, Subject: "push directly", Author: "someone", SeenAt: now},
	}

	queries := jctReachAll(t, f, func(from, commit string) bool { return false })
	wantQueries := []reachQuery{
		{From: jctC1, Commits: []string{jctC3}},
		{From: jctC2, Commits: []string{jctC4}},
		{From: jctTarget, Commits: []string{jctC3, jctC4, jctC5, jctC6}},
	}
	if !reflect.DeepEqual(queries, wantQueries) {
		t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
	}

	j := jctJudge(f)
	jctRequireNoFrozen(t, j)
	wantFound := []candidateKey{
		{Kind: KindCommitsAfterSubmit, Key: "item/1"},
		{Kind: KindCommitsAfterSubmit, Key: "item/2"},
		{Kind: KindLandedCommitMissing, Key: "item/3"},
		{Kind: KindLandedCommitMissing, Key: "item/4"},
		{Kind: KindTargetCommitUnrecorded, Key: "commit/" + jctC7},
	}
	if len(j.Found) != len(wantFound) {
		t.Fatalf("Found = %+v, want %d candidates", j.Found, len(wantFound))
	}
	for i, want := range wantFound {
		if got := j.Found[i].candidateKey; got != want {
			t.Errorf("Found[%d] = %+v, want %+v", i, got, want)
		}
	}

	drops := []struct {
		key  reachKey
		want candidateKey
	}{
		{reachKey{From: jctC1, Commit: jctC3}, candidateKey{Kind: KindCommitsAfterSubmit, Key: "item/1"}},
		{reachKey{From: jctC2, Commit: jctC4}, candidateKey{Kind: KindCommitsAfterSubmit, Key: "item/2"}},
		{reachKey{From: jctTarget, Commit: jctC3}, candidateKey{Kind: KindCommitsAfterSubmit, Key: "item/1"}},
		{reachKey{From: jctTarget, Commit: jctC4}, candidateKey{Kind: KindCommitsAfterSubmit, Key: "item/2"}},
		{reachKey{From: jctTarget, Commit: jctC5}, candidateKey{Kind: KindLandedCommitMissing, Key: "item/3"}},
		{reachKey{From: jctTarget, Commit: jctC6}, candidateKey{Kind: KindLandedCommitMissing, Key: "item/4"}},
	}
	for _, d := range drops {
		in := f.in
		in.Reach = jctCloneReach(f.in.Reach)
		delete(in.Reach, d.key)
		got := judgeCommits(in, newJudgeIndex(in))
		if len(got.Frozen) != 1 || got.Frozen[0] != d.want {
			t.Errorf("drop %+v: Frozen = %+v, want [%+v]", d.key, got.Frozen, d.want)
		}
		if c, ok := jctFind(got, d.want.Kind, d.want.Key); ok {
			t.Errorf("drop %+v: unexpected candidate %+v", d.key, c)
		}
	}
}

func jctAllKindsFixture() (*judgeFixture, time.Time) {
	now := jctNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jctTarget
	at := now.Add(time.Minute)
	u := jctMakeUnit(f, "feature/sub", 44, "Submitted unit", at)
	f.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: at.Add(time.Minute)})
	jctSetBranch(f, "feature/sub", jctRemote(jctC3, at.Add(2*time.Minute)))
	jctMakeLanded(f, "feature/land", jctC5, at)
	f.in.Target = []external.TargetCommit{
		{Commit: jctC7, Subject: "push directly", Author: "someone", SeenAt: now},
	}
	return f, now
}

// TestJudgeCommitsSources checks source readability freezing and neededReach omission per source.
func TestJudgeCommitsSources(t *testing.T) {
	t.Parallel()

	t.Run("all sources readable and github unreadable do not freeze", func(t *testing.T) {
		t.Parallel()
		f, _ := jctAllKindsFixture()
		f.in.Rules = nil
		queries := jctReachAll(t, f, func(from, commit string) bool { return false })
		wantQueries := []reachQuery{
			{From: jctC1, Commits: []string{jctC3}},
			{From: jctTarget, Commits: []string{jctC3, jctC5}},
		}
		if !reflect.DeepEqual(queries, wantQueries) {
			t.Fatalf("neededReach = %+v, want %+v", queries, wantQueries)
		}
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 3 {
			t.Fatalf("Found = %+v, want three candidates", j.Found)
		}

		delete(f.in.Facts.ReadAt, external.SourceGitHub)
		if got := neededReach(f.in); !reflect.DeepEqual(got, wantQueries) {
			t.Errorf("neededReach with github unreadable = %+v, want %+v", got, wantQueries)
		}
		j = jctJudge(f)
		jctRequireNoFrozen(t, j)
		if len(j.Found) != 3 {
			t.Errorf("Found with github unreadable = %+v, want three candidates", j.Found)
		}
	})

	t.Run("remote unreadable freezes all three kinds", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(f *judgeFixture, now time.Time)
		}{
			{
				name: "missing read time",
				mutate: func(f *judgeFixture, now time.Time) {
					delete(f.in.Facts.ReadAt, external.SourceRemote)
				},
			},
			{
				name: "zero read time",
				mutate: func(f *judgeFixture, now time.Time) {
					f.in.Facts.ReadAt[external.SourceRemote] = time.Time{}
				},
			},
			{
				name: "active outage",
				mutate: func(f *judgeFixture, now time.Time) {
					f.in.Outages = append(f.in.Outages, external.Outage{Source: external.SourceRemote, From: now.Add(-time.Minute)})
				},
			},
			{
				name: "read before gap",
				mutate: func(f *judgeFixture, now time.Time) {
					f.in.Facts.ReadAt[external.SourceRemote] = now.Add(-2 * time.Minute)
					f.in.Gaps = append(f.in.Gaps, ledger.Span{From: now.Add(-3 * time.Minute), To: now.Add(-time.Minute)})
				},
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, now := jctAllKindsFixture()
				tc.mutate(f, now)
				if got := neededReach(f.in); len(got) != 0 {
					t.Errorf("neededReach = %+v, want none when remote unreadable", got)
				}
				j := jctJudge(f)
				jctRequireFrozen(t, j, KindCommitsAfterSubmit, "")
				jctRequireFrozen(t, j, KindLandedCommitMissing, "")
				jctRequireFrozen(t, j, KindTargetCommitUnrecorded, "")
				if len(j.Found) != 0 {
					t.Errorf("Found = %+v, want none", j.Found)
				}
			})
		}
	})

	t.Run("clone unreadable freezes only commits-after-submit", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(f *judgeFixture, now time.Time)
		}{
			{
				name: "missing read time",
				mutate: func(f *judgeFixture, now time.Time) {
					delete(f.in.Facts.ReadAt, external.SourceClone)
				},
			},
			{
				name: "active outage",
				mutate: func(f *judgeFixture, now time.Time) {
					f.in.Outages = append(f.in.Outages, external.Outage{Source: external.SourceClone, From: now.Add(-time.Minute)})
				},
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, now := jctAllKindsFixture()
				tc.mutate(f, now)
				wantQueries := []reachQuery{{From: jctTarget, Commits: []string{jctC5}}}
				if got := neededReach(f.in); !reflect.DeepEqual(got, wantQueries) {
					t.Errorf("neededReach = %+v, want %+v", got, wantQueries)
				}
				f.in.Reach[reachKey{From: jctTarget, Commit: jctC5}] = true
				j := jctJudge(f)
				wantFrozen := []candidateKey{{Kind: KindCommitsAfterSubmit}}
				if !reflect.DeepEqual(j.Frozen, wantFrozen) {
					t.Errorf("Frozen = %+v, want only commits-after-submit", j.Frozen)
				}
				if len(j.Found) != 1 {
					t.Fatalf("Found = %+v, want only target commit candidate", j.Found)
				}
				if j.Found[0].Kind != KindTargetCommitUnrecorded {
					t.Errorf("Found kind = %s, want target-commit-unrecorded", j.Found[0].Kind)
				}
			})
		}
	})
}
