package external

import (
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestOutageOpensOnThirdScheduledFailure checks that a source has no outage
// after one or two failures, opens one on the third, and updates its detail on
// later failures without opening another.
func TestOutageOpensOnThirdScheduledFailure(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	first := base
	outageTestFail(t, m, id, SourceGitHub, first, true, "first failure")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)

	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "second failure")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)

	outageTestFail(t, m, id, SourceGitHub, base.Add(2*time.Minute), true, "third failure")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "third failure"},
	})

	outageTestFail(t, m, id, SourceGitHub, base.Add(3*time.Minute), true, "fourth failure")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "fourth failure"},
	})
}

// TestOutageSuccessResetsFailureCount checks that a successful read resets the
// consecutive failure count so that three more failures are needed.
func TestOutageSuccessResetsFailureCount(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 5, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	outageTestFail(t, m, id, SourceGitHub, base, true, "one")
	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "two")
	outageTestSuccess(t, m, id, SourceGitHub, base.Add(2*time.Minute))

	_, failures, _ := outageTestPosition(t, m, id, SourceGitHub)
	if failures != 0 {
		t.Fatalf("failures after success = %d, want 0", failures)
	}

	outageTestFail(t, m, id, SourceGitHub, base.Add(3*time.Minute), true, "three")
	outageTestFail(t, m, id, SourceGitHub, base.Add(4*time.Minute), true, "four")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)

	outageTestFail(t, m, id, SourceGitHub, base.Add(5*time.Minute), true, "five")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: base.Add(3 * time.Minute), Detail: "five"},
	})
}

// TestOutageRefreshFailureDoesNotCount checks that failures caused by Refresh
// neither advance the failure count nor open an outage, and update the detail
// of an open outage.
func TestOutageRefreshFailureDoesNotCount(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 6, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	first := base
	outageTestFail(t, m, id, SourceGitHub, first, true, "scheduled one")
	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "scheduled two")
	outageTestFail(t, m, id, SourceGitHub, base.Add(2*time.Minute), false, "refresh failure")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)

	_, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub)
	if failures != 2 {
		t.Fatalf("failures after refresh failures = %d, want 2", failures)
	}
	if !firstFailure.Equal(first) {
		t.Fatalf("first failure = %v, want %v", firstFailure, first)
	}

	outageTestFail(t, m, id, SourceGitHub, base.Add(3*time.Minute), true, "scheduled three")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "scheduled three"},
	})

	outageTestFail(t, m, id, SourceGitHub, base.Add(4*time.Minute), false, "refresh detail")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "refresh detail"},
	})
}

// TestOutageRecoverySetsEndTime checks that a successful read closes the open
// outage at the write time and restarts the failure count.
func TestOutageRecoverySetsEndTime(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 7, 0, 0, 0, time.UTC)
	clk := testclock.New(base)
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	first := base
	outageTestFail(t, m, id, SourceGitHub, first, true, "one")
	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "two")
	outageTestFail(t, m, id, SourceGitHub, base.Add(2*time.Minute), true, "three")

	clk.Advance(10 * time.Minute)
	recoveryWrite := clk.Now()
	outageTestSuccess(t, m, id, SourceGitHub, base.Add(9*time.Minute))
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, To: recoveryWrite, Detail: "three"},
	})

	readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub)
	if !readAt.Equal(base.Add(9 * time.Minute)) {
		t.Errorf("readAt = %v, want %v", readAt, base.Add(9*time.Minute))
	}
	if failures != 0 || !firstFailure.IsZero() {
		t.Errorf("failure state = (%d, %v), want (0, zero)", failures, firstFailure)
	}

	clk.Advance(time.Minute)
	t4 := clk.Now()
	outageTestFail(t, m, id, SourceGitHub, t4, true, "four")
	outageTestFail(t, m, id, SourceGitHub, t4.Add(time.Minute), true, "five")
	outageTestCheck(t, outageTestList(t, m, id, recoveryWrite), nil)

	outageTestFail(t, m, id, SourceGitHub, t4.Add(2*time.Minute), true, "six")
	outageTestCheck(t, outageTestList(t, m, id, recoveryWrite), []Outage{
		{Source: SourceGitHub, From: t4, Detail: "six"},
	})
}

// TestOutageRestartKeepsOpenOutage checks that clearReads empties ReadAt and
// failure state while keeping an open outage, and that the first failure after
// a restart reuses it until a successful read closes it.
func TestOutageRestartKeepsOpenOutage(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 8, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	outageTestSuccess(t, m, id, SourceClone, base)
	first := base
	outageTestFail(t, m, id, SourceGitHub, first, true, "initial")
	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "second")
	outageTestFail(t, m, id, SourceGitHub, base.Add(2*time.Minute), true, "third")

	outageTestWrite(t, m, func(tx *gorm.DB) error { return m.clearReads(tx) })

	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceClone); !readAt.IsZero() || failures != 0 || !firstFailure.IsZero() {
		t.Errorf("clone after clearReads = (%v, %d, %v), want zero", readAt, failures, firstFailure)
	}
	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub); !readAt.IsZero() || failures != 0 || !firstFailure.IsZero() {
		t.Errorf("github after clearReads = (%v, %d, %v), want zero", readAt, failures, firstFailure)
	}
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "third"},
	})

	outageTestFail(t, m, id, SourceGitHub, base.Add(3*time.Minute), true, "after restart")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, Detail: "after restart"},
	})
	if _, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub); failures != 1 || !firstFailure.Equal(base.Add(3*time.Minute)) {
		t.Errorf("github after restart = (%d, %v), want (1, %v)", failures, firstFailure, base.Add(3*time.Minute))
	}

	clk.Advance(10 * time.Minute)
	recoveryWrite := clk.Now()
	outageTestSuccess(t, m, id, SourceGitHub, base.Add(4*time.Minute))
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: first, To: recoveryWrite, Detail: "after restart"},
	})
}

// TestOutageClearReadsResetsFailureCount checks that clearReads resets the
// consecutive failure count and first failure time, so three new failures are
// required to open a new outage.
func TestOutageClearReadsResetsFailureCount(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 9, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	outageTestFail(t, m, id, SourceGitHub, base, true, "before one")
	outageTestFail(t, m, id, SourceGitHub, base.Add(time.Minute), true, "before two")
	outageTestWrite(t, m, func(tx *gorm.DB) error { return m.clearReads(tx) })

	outageTestFail(t, m, id, SourceGitHub, base.Add(2*time.Minute), true, "after one")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)
	outageTestFail(t, m, id, SourceGitHub, base.Add(3*time.Minute), true, "after two")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)
	outageTestFail(t, m, id, SourceGitHub, base.Add(4*time.Minute), true, "after three")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: base.Add(2 * time.Minute), Detail: "after three"},
	})

	_, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub)
	if failures != 3 || !firstFailure.Equal(base.Add(2*time.Minute)) {
		t.Errorf("github after failures = (%d, %v), want (3, %v)", failures, firstFailure, base.Add(2*time.Minute))
	}
}

// TestOutageSourcesAreIndependent checks that failures and recovery of one
// source do not change another source's failure state or outage.
func TestOutageSourcesAreIndependent(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 10, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	githubFirst := base
	remoteFirst := base.Add(10 * time.Minute)
	cloneFirst := base.Add(20 * time.Minute)
	for i := range 2 {
		outageTestFail(t, m, id, SourceGitHub, githubFirst.Add(time.Duration(i)*time.Minute), true, "github")
		outageTestFail(t, m, id, SourceRemote, remoteFirst.Add(time.Duration(i)*time.Minute), true, "remote")
		outageTestFail(t, m, id, SourceClone, cloneFirst.Add(time.Duration(i)*time.Minute), true, "clone")
	}
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)

	outageTestFail(t, m, id, SourceGitHub, githubFirst.Add(2*time.Minute), true, "github three")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: githubFirst, Detail: "github three"},
	})

	outageTestFail(t, m, id, SourceRemote, remoteFirst.Add(2*time.Minute), true, "remote three")
	outageTestFail(t, m, id, SourceClone, cloneFirst.Add(2*time.Minute), true, "clone three")
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: githubFirst, Detail: "github three"},
		{Source: SourceRemote, From: remoteFirst, Detail: "remote three"},
		{Source: SourceClone, From: cloneFirst, Detail: "clone three"},
	})

	recoveryWrite := clk.Now()
	outageTestSuccess(t, m, id, SourceGitHub, base.Add(30*time.Minute))
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceGitHub, From: githubFirst, To: recoveryWrite, Detail: "github three"},
		{Source: SourceRemote, From: remoteFirst, Detail: "remote three"},
		{Source: SourceClone, From: cloneFirst, Detail: "clone three"},
	})
	if readAt, failures, _ := outageTestPosition(t, m, id, SourceGitHub); !readAt.Equal(base.Add(30*time.Minute)) || failures != 0 {
		t.Errorf("github after recovery = (%v, %d), want (%v, 0)", readAt, failures, base.Add(30*time.Minute))
	}
	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceRemote); !readAt.IsZero() || failures != 3 || !firstFailure.Equal(remoteFirst) {
		t.Errorf("remote after github recovery = (%v, %d, %v), want zero/3/%v", readAt, failures, firstFailure, remoteFirst)
	}
	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceClone); !readAt.IsZero() || failures != 3 || !firstFailure.Equal(cloneFirst) {
		t.Errorf("clone after github recovery = (%v, %d, %v), want zero/3/%v", readAt, failures, firstFailure, cloneFirst)
	}
}

// TestOutageSinceFilter checks which outages overlap the period after since
// when since is before, inside and after their intervals.
func TestOutageSinceFilter(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 11, 0, 0, 0, time.UTC)
	clk := testclock.New(base)
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	githubFrom := base
	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, githubFrom.Add(time.Duration(i)*time.Minute), true, "github")
	}
	clk.Advance(10 * time.Minute)
	outageTestSuccess(t, m, id, SourceGitHub, base.Add(10*time.Minute))

	remoteFrom := base.Add(12 * time.Minute)
	clk.Advance(2 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, id, SourceRemote, remoteFrom.Add(time.Duration(i)*time.Minute), true, "remote")
	}
	clk.Advance(8 * time.Minute)
	outageTestSuccess(t, m, id, SourceRemote, base.Add(20*time.Minute))

	cloneFrom := base.Add(25 * time.Minute)
	clk.Advance(5 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, id, SourceClone, cloneFrom.Add(time.Duration(i)*time.Minute), true, "clone")
	}
	clk.Advance(5 * time.Minute)
	outageTestSuccess(t, m, id, SourceClone, base.Add(30*time.Minute))

	github := Outage{Source: SourceGitHub, From: base, To: base.Add(10 * time.Minute), Detail: "github"}
	remote := Outage{Source: SourceRemote, From: base.Add(12 * time.Minute), To: base.Add(20 * time.Minute), Detail: "remote"}
	clone := Outage{Source: SourceClone, From: base.Add(25 * time.Minute), To: base.Add(30 * time.Minute), Detail: "clone"}

	cases := []struct {
		name  string
		since time.Time
		want  []Outage
	}{
		{"before all", base.Add(-time.Hour), []Outage{github, remote, clone}},
		{"inside github", base.Add(5 * time.Minute), []Outage{github, remote, clone}},
		{"at github end", base.Add(10 * time.Minute), []Outage{remote, clone}},
		{"between github and remote", base.Add(11 * time.Minute), []Outage{remote, clone}},
		{"inside remote", base.Add(15 * time.Minute), []Outage{remote, clone}},
		{"at remote end", base.Add(20 * time.Minute), []Outage{clone}},
		{"inside clone", base.Add(26 * time.Minute), []Outage{clone}},
		{"at clone end", base.Add(30 * time.Minute), nil},
		{"after all", base.Add(time.Hour), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outageTestCheck(t, outageTestList(t, m, id, tc.since), tc.want)
		})
	}

	clk.Advance(10 * time.Minute)
	openFrom := base.Add(40 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, openFrom.Add(time.Duration(i)*time.Minute), true, "github open")
	}
	open := Outage{Source: SourceGitHub, From: openFrom, Detail: "github open"}
	outageTestCheck(t, outageTestList(t, m, id, base.Add(45*time.Minute)), []Outage{open})
	outageTestCheck(t, outageTestList(t, m, id, base.Add(time.Hour)), []Outage{open})
}

// TestOutageOrdering checks that outages are ordered by From and then by
// source when two starts are equal.
func TestOutageOrdering(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")

	cloneFrom := base
	tiedFrom := base.Add(10 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, id, SourceClone, cloneFrom.Add(time.Duration(i)*time.Minute), true, "clone")
	}
	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, tiedFrom.Add(time.Duration(i)*time.Minute), true, "github")
		outageTestFail(t, m, id, SourceRemote, tiedFrom.Add(time.Duration(i)*time.Minute), true, "remote")
	}
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceClone, From: cloneFrom, Detail: "clone"},
		{Source: SourceGitHub, From: tiedFrom, Detail: "github"},
		{Source: SourceRemote, From: tiedFrom, Detail: "remote"},
	})
}

// TestOutageFiltersByProject checks that Outages returns only the requested
// project's outages.
func TestOutageFiltersByProject(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 13, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	firstID := outageTestProject(t, m, 1, "example/app")
	secondID := outageTestProject(t, m, 2, "example/other")

	firstFrom := base
	secondFrom := base.Add(5 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, firstID, SourceGitHub, firstFrom.Add(time.Duration(i)*time.Minute), true, "first")
		outageTestFail(t, m, secondID, SourceGitHub, secondFrom.Add(time.Duration(i)*time.Minute), true, "second")
	}
	outageTestCheck(t, outageTestList(t, m, firstID, time.Time{}), []Outage{
		{Source: SourceGitHub, From: firstFrom, Detail: "first"},
	})
	outageTestCheck(t, outageTestList(t, m, secondID, time.Time{}), []Outage{
		{Source: SourceGitHub, From: secondFrom, Detail: "second"},
	})
}

// TestOutageUnknownProject checks that Outages reports an unknown project.
func TestOutageUnknownProject(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 14, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	outageTestProject(t, m, 1, "example/app")

	err := dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
		_, err := m.Outages(tx, 999, time.Time{})
		return err
	})
	code, ok := apperr.CodeOf(err)
	if !ok || code != apperr.UnknownProject {
		t.Fatalf("Outages error = %v (code %q, %v), want unknown-project", err, code, ok)
	}
}

// TestOutageSourceReadCommitsWithSnapshot checks that sourceRead and a part's
// snapshot write can commit in the same transaction.
func TestOutageSourceReadCommitsWithSnapshot(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 15, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")
	startedAt := base.Add(5 * time.Minute)

	outageTestWrite(t, m, func(tx *gorm.DB) error {
		if err := outageTestInsertIssue(tx, id, 1); err != nil {
			return err
		}
		return m.sourceRead(tx, id, SourceGitHub, startedAt)
	})
	if got := outageTestIssueCount(t, m, id); got != 1 {
		t.Fatalf("issue count = %d, want 1", got)
	}
	if readAt, _, _ := outageTestPosition(t, m, id, SourceGitHub); !readAt.Equal(startedAt) {
		t.Fatalf("readAt = %v, want %v", readAt, startedAt)
	}
}

// TestOutageRollbackLeavesNeitherSnapshotNorRead checks that rolling back the
// transaction removes both the snapshot write and sourceRead.
func TestOutageRollbackLeavesNeitherSnapshotNorRead(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 16, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	id := outageTestProject(t, m, 1, "example/app")
	startedAt := base.Add(5 * time.Minute)
	abort := errors.New("abort")

	err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		if err := outageTestInsertIssue(tx, id, 1); err != nil {
			return err
		}
		if err := m.sourceRead(tx, id, SourceGitHub, startedAt); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("write error = %v, want %v", err, abort)
	}
	if got := outageTestIssueCount(t, m, id); got != 0 {
		t.Fatalf("issue count after rollback = %d, want 0", got)
	}
	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub); !readAt.IsZero() || failures != 0 || !firstFailure.IsZero() {
		t.Fatalf("position after rollback = (%v, %d, %v), want zero", readAt, failures, firstFailure)
	}
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), nil)
}

// TestOutageWritesIsolatedByProject checks that a failure and a successful read
// in one project change only its own outage state, failure count and detail.
func TestOutageWritesIsolatedByProject(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 17, 0, 0, 0, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	firstID := outageTestProject(t, m, 1, "example/first")
	secondID := outageTestProject(t, m, 2, "example/second")

	firstFrom := base
	secondFrom := base.Add(5 * time.Minute)
	for i := range 3 {
		outageTestFail(t, m, firstID, SourceGitHub, firstFrom.Add(time.Duration(i)*time.Minute), true, "first")
		outageTestFail(t, m, secondID, SourceGitHub, secondFrom.Add(time.Duration(i)*time.Minute), true, "second")
	}
	outageTestFail(t, m, firstID, SourceGitHub, firstFrom.Add(3*time.Minute), true, "first four")
	outageTestCheck(t, outageTestList(t, m, secondID, time.Time{}), []Outage{
		{Source: SourceGitHub, From: secondFrom, Detail: "second"},
	})
	if readAt, failures, firstFailure := outageTestPosition(t, m, secondID, SourceGitHub); !readAt.IsZero() || failures != 3 || !firstFailure.Equal(secondFrom) {
		t.Errorf("second position after first failure = (%v, %d, %v)", readAt, failures, firstFailure)
	}

	clk.Advance(time.Minute)
	recovery := clk.Now()
	outageTestSuccess(t, m, firstID, SourceGitHub, base.Add(10*time.Minute))
	outageTestCheck(t, outageTestList(t, m, firstID, time.Time{}), []Outage{
		{Source: SourceGitHub, From: firstFrom, To: recovery, Detail: "first four"},
	})
	outageTestCheck(t, outageTestList(t, m, secondID, time.Time{}), []Outage{
		{Source: SourceGitHub, From: secondFrom, Detail: "second"},
	})
	if readAt, failures, firstFailure := outageTestPosition(t, m, secondID, SourceGitHub); !readAt.IsZero() || failures != 3 || !firstFailure.Equal(secondFrom) {
		t.Errorf("second position after first recovery = (%v, %d, %v), want zero/3/%v", readAt, failures, firstFailure, secondFrom)
	}
}

// TestOutageFactsReadAtThroughSources checks that Facts returns the nanosecond
// start time written by sourceRead and that clearReads empties ReadAt for all
// projects without changing snapshots.
func TestOutageFactsReadAtThroughSources(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 3, 18, 0, 0, 123456789, time.UTC)
	clk := testclock.New(base.Add(time.Hour))
	m := outageTestModule(t, clk)
	firstID := outageTestProject(t, m, 1, "example/first")
	secondID := outageTestProject(t, m, 2, "example/second")
	firstStarted := base.Add(5 * time.Minute)
	secondStarted := base.Add(10*time.Minute + 987654321*time.Nanosecond)

	write := func(id ProjectID, number int, startedAt time.Time) {
		t.Helper()
		err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
			return w.PutIssues([]Issue{{Number: number, Title: "issue", Open: true}})
		}, func(tx *gorm.DB) error {
			return m.sourceRead(tx, id, SourceGitHub, startedAt)
		})
		if err != nil {
			t.Fatalf("commitPart sourceRead: %v", err)
		}
	}
	write(firstID, 1, firstStarted)
	write(secondID, 2, secondStarted)

	firstFacts, err := m.Facts(m.db, firstID)
	if err != nil {
		t.Fatalf("Facts first: %v", err)
	}
	if !reflect.DeepEqual(firstFacts.ReadAt, map[Source]time.Time{SourceGitHub: firstStarted.UTC()}) {
		t.Errorf("first ReadAt = %v, want only github at %v", firstFacts.ReadAt, firstStarted)
	}
	secondFacts, err := m.Facts(m.db, secondID)
	if err != nil {
		t.Fatalf("Facts second: %v", err)
	}
	if !reflect.DeepEqual(secondFacts.ReadAt, map[Source]time.Time{SourceGitHub: secondStarted.UTC()}) {
		t.Errorf("second ReadAt = %v, want only github at %v", secondFacts.ReadAt, secondStarted)
	}

	outageTestWrite(t, m, func(tx *gorm.DB) error { return m.clearReads(tx) })
	for _, tc := range []struct {
		name  string
		id    ProjectID
		issue int
	}{
		{"first", firstID, 1},
		{"second", secondID, 2},
	} {
		facts, factsErr := m.Facts(m.db, tc.id)
		if factsErr != nil {
			t.Fatalf("Facts %s after clearReads: %v", tc.name, factsErr)
		}
		if facts.ReadAt == nil || len(facts.ReadAt) != 0 {
			t.Errorf("%s ReadAt after clearReads = %#v, want empty", tc.name, facts.ReadAt)
		}
		wantIssues := []Issue{{Number: tc.issue, Title: "issue", Open: true}}
		if !reflect.DeepEqual(facts.Issues, wantIssues) {
			t.Errorf("%s issues after clearReads = %+v, want %+v", tc.name, facts.Issues, wantIssues)
		}
	}
}

// TestOutageClockRollbackClearsFutureReadAt checks that a failed read after the
// clock moves backward clears a read_at later than now, leaves it out of ReadAt
// and lets the next successful read restore it.
func TestOutageClockRollbackClearsFutureReadAt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	c := &outageTestRollbackClock{now: future}
	m := outageTestModule(t, c)
	id := outageTestProject(t, m, 1, "example/app")

	outageTestSuccess(t, m, id, SourceGitHub, future)

	c.Set(now)
	outageTestFail(t, m, id, SourceGitHub, now, true, "after rollback")

	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub); !readAt.IsZero() || failures != 1 || !firstFailure.Equal(now) {
		t.Errorf("github position after rollback = (%v, %d, %v), want zero/1/%v", readAt, failures, firstFailure, now)
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after rollback: %v", err)
	}
	if got, ok := facts.ReadAt[SourceGitHub]; ok {
		t.Errorf("ReadAt includes github with future read_at %v", got)
	}

	outageTestSuccess(t, m, id, SourceGitHub, now)
	facts, err = m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after recovery: %v", err)
	}
	if got, ok := facts.ReadAt[SourceGitHub]; !ok || !got.Equal(now) {
		t.Errorf("ReadAt after recovery = %v (ok=%v), want github at %v", facts.ReadAt, ok, now)
	}
}

// TestOutageFutureStartClampsFirstFailure checks that a scheduled failure whose
// round started after now records now as the first failure time.
func TestOutageFutureStartClampsFirstFailure(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	m := outageTestModule(t, &outageTestRollbackClock{now: now})
	id := outageTestProject(t, m, 1, "example/app")

	outageTestFail(t, m, id, SourceGitHub, future, true, "future start")

	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceGitHub); !readAt.IsZero() || failures != 1 || !firstFailure.Equal(now) {
		t.Errorf("github position = (%v, %d, %v), want zero/1/%v", readAt, failures, firstFailure, now)
	}
}

// TestOutageClockRollbackClampsStoredTimes checks that reads and failures after
// the clock moves backward clamp or remove every stored outage time later than
// now, keep unresolved outages open, and clamp the first failure time.
func TestOutageClockRollbackClampsStoredTimes(t *testing.T) {
	t.Parallel()

	jan1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	jan2 := jan1.Add(24 * time.Hour)
	c := &outageTestRollbackClock{now: jan1}
	m := outageTestModule(t, c)
	id := outageTestProject(t, m, 1, "example/app")

	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, jan1.Add(time.Duration(i)*time.Minute), true, "github first")
	}
	c.Set(jan2.Add(3 * time.Minute))
	outageTestSuccess(t, m, id, SourceGitHub, jan2.Add(3*time.Minute))
	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, jan2.Add(4*time.Minute+time.Duration(i)*time.Minute), true, "github second")
	}
	outageTestSuccess(t, m, id, SourceGitHub, jan2.Add(7*time.Minute))

	for i := range 3 {
		outageTestFail(t, m, id, SourceRemote, jan2.Add(time.Duration(i)*time.Minute), true, "remote")
	}

	rollback := jan1.Add(10 * time.Minute)
	c.Set(rollback)
	outageTestSuccess(t, m, id, SourceGitHub, rollback)
	outageTestFail(t, m, id, SourceRemote, rollback, true, "remote after rollback")

	want := []Outage{
		{Source: SourceGitHub, From: jan1, To: rollback, Detail: "github first"},
		{Source: SourceRemote, From: rollback, Detail: "remote after rollback"},
	}
	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), want)
	for _, outage := range outageTestList(t, m, id, time.Time{}) {
		if outage.From.After(rollback) {
			t.Errorf("outage %+v starts after now %v", outage, rollback)
		}
		if !outage.To.IsZero() && (outage.To.Before(outage.From) || outage.To.After(rollback)) {
			t.Errorf("outage %+v has invalid end for now %v", outage, rollback)
		}
	}
	if readAt, failures, firstFailure := outageTestPosition(t, m, id, SourceRemote); !readAt.IsZero() || failures != 4 || !firstFailure.Equal(rollback) {
		t.Errorf("remote position after rollback = (%v, %d, %v), want zero/4/%v", readAt, failures, firstFailure, rollback)
	}
}

// TestOutageClockRollbackMergesOpenOutage checks that clamping an open outage
// started in the future onto an existing row at now merges them into one open
// row instead of violating the outage key.
func TestOutageClockRollbackMergesOpenOutage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	c := &outageTestRollbackClock{now: now}
	m := outageTestModule(t, c)
	id := outageTestProject(t, m, 1, "example/app")

	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, now.Add(time.Duration(i)*time.Second), true, "first")
	}
	outageTestSuccess(t, m, id, SourceGitHub, now.Add(time.Second))
	c.Set(future)
	for i := range 3 {
		outageTestFail(t, m, id, SourceGitHub, future.Add(time.Duration(i)*time.Minute), true, "future")
	}

	c.Set(now)
	outageTestFail(t, m, id, SourceGitHub, now, true, "after merge")

	got := outageTestList(t, m, id, time.Time{})
	want := []Outage{{Source: SourceGitHub, From: now, Detail: "after merge"}}
	outageTestCheck(t, got, want)
	var rows int
	if err := m.db.Raw(`SELECT count(*) FROM external_outages WHERE project_id = ? AND source = ?`, id, string(SourceGitHub)).Scan(&rows).Error; err != nil {
		t.Fatalf("count outages: %v", err)
	}
	if rows != 1 {
		t.Errorf("outage rows after merge = %d, want 1", rows)
	}
}

// TestOutageClockRollbackContinuesFailures checks that failures recorded before
// the clock moved back keep counting, and the outage opened by the next failure
// starts no later than now.
func TestOutageClockRollbackContinuesFailures(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	c := &outageTestRollbackClock{now: future}
	m := outageTestModule(t, c)
	id := outageTestProject(t, m, 1, "example/app")

	outageTestFail(t, m, id, SourceClone, future.Add(time.Minute), true, "first")
	outageTestFail(t, m, id, SourceClone, future.Add(2*time.Minute), true, "second")
	c.Set(now)
	outageTestFail(t, m, id, SourceClone, now, true, "third")

	outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
		{Source: SourceClone, From: now, Detail: "third"},
	})
	if _, failures, firstFailure := outageTestPosition(t, m, id, SourceClone); failures != 3 || !firstFailure.Equal(now) {
		t.Errorf("clone position after rollback = (%d, %v), want (3, %v)", failures, firstFailure, now)
	}
}

// TestOutageClockRollbackIsolatedByProject checks that withdrawing future
// stored times after the clock moves backward changes only the project that
// writes its read result and leaves another project's future outages and
// failure state intact.
func TestOutageClockRollbackIsolatedByProject(t *testing.T) {
	t.Parallel()

	jan1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	jan2 := jan1.Add(24 * time.Hour)
	now := jan1.Add(10 * time.Minute)
	c := &outageTestRollbackClock{now: now}
	m := outageTestModule(t, c)
	firstID := outageTestProject(t, m, 1, "example/first")
	secondID := outageTestProject(t, m, 2, "example/second")

	insertOutage := func(id ProjectID, s Source, detail string, from, to time.Time) {
		t.Helper()
		outageTestWrite(t, m, func(tx *gorm.DB) error {
			var ended any
			if !to.IsZero() {
				ended = timeText(to)
			}
			return tx.Exec(
				`INSERT INTO external_outages (project_id, source, detail, started_at, ended_at)
				 VALUES (?, ?, ?, ?, ?)`,
				id, string(s), detail, timeText(from), ended,
			).Error
		})
	}
	insertPosition := func(id ProjectID, s Source, failures int, firstFailure time.Time) {
		t.Helper()
		outageTestWrite(t, m, func(tx *gorm.DB) error {
			return tx.Exec(
				`INSERT INTO external_positions (project_id, source, failures, first_failure_at)
				 VALUES (?, ?, ?, ?)`,
				id, string(s), failures, timeText(firstFailure),
			).Error
		})
	}

	insertOutage(firstID, SourceRemote, "a-now", now, now)
	insertOutage(firstID, SourceRemote, "a-future-1", jan2.Add(2*time.Minute), time.Time{})
	insertOutage(firstID, SourceRemote, "a-future-2", jan2.Add(3*time.Minute), time.Time{})
	insertOutage(firstID, SourceClone, "a-clone-future", jan2.Add(4*time.Minute), time.Time{})
	insertPosition(firstID, SourceRemote, 3, jan2.Add(3*time.Minute))
	insertPosition(firstID, SourceClone, 3, jan2.Add(4*time.Minute))

	insertOutage(secondID, SourceGitHub, "b-github-past", jan1, jan2.Add(5*time.Minute))
	insertOutage(secondID, SourceGitHub, "b-github-future", jan2.Add(time.Minute), jan2.Add(2*time.Minute))
	insertOutage(secondID, SourceRemote, "b-now", now, now)
	insertOutage(secondID, SourceRemote, "b-future-1", jan2.Add(2*time.Minute), time.Time{})
	insertOutage(secondID, SourceRemote, "b-future-2", jan2.Add(3*time.Minute), time.Time{})
	insertOutage(secondID, SourceClone, "b-clone-future", jan2.Add(4*time.Minute), time.Time{})
	for _, s := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		insertPosition(secondID, s, 3, jan2.Add(3*time.Minute))
	}

	outageTestSuccess(t, m, firstID, SourceGitHub, now)
	outageTestFail(t, m, firstID, SourceRemote, now, true, "a-remote-after")
	outageTestSuccess(t, m, firstID, SourceClone, now)

	want := []Outage{
		{Source: SourceGitHub, From: jan1, To: jan2.Add(5 * time.Minute), Detail: "b-github-past"},
		{Source: SourceRemote, From: now, To: now, Detail: "b-now"},
		{Source: SourceGitHub, From: jan2.Add(time.Minute), To: jan2.Add(2 * time.Minute), Detail: "b-github-future"},
		{Source: SourceRemote, From: jan2.Add(2 * time.Minute), Detail: "b-future-1"},
		{Source: SourceRemote, From: jan2.Add(3 * time.Minute), Detail: "b-future-2"},
		{Source: SourceClone, From: jan2.Add(4 * time.Minute), Detail: "b-clone-future"},
	}
	outageTestCheck(t, outageTestList(t, m, secondID, time.Time{}), want)
	for _, s := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		if readAt, failures, firstFailure := outageTestPosition(t, m, secondID, s); !readAt.IsZero() || failures != 3 || !firstFailure.Equal(jan2.Add(3*time.Minute)) {
			t.Errorf("second %s position after rollback = (%v, %d, %v), want zero/3/%v", s, readAt, failures, firstFailure, jan2.Add(3*time.Minute))
		}
	}
}

// TestOutageWithdrawIsolatedBySource checks that every statement withdrawing
// future times changes only the source whose read result is written.
func TestOutageWithdrawIsolatedBySource(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour)
	past := now.Add(-time.Hour)
	const target = SourceGitHub
	const other = SourceRemote

	insertOutage := func(t *testing.T, m *module, id ProjectID, s Source, detail string, from, to time.Time) {
		t.Helper()
		outageTestWrite(t, m, func(tx *gorm.DB) error {
			var ended any
			if !to.IsZero() {
				ended = timeText(to)
			}
			return tx.Exec(
				`INSERT INTO external_outages (project_id, source, detail, started_at, ended_at)
				 VALUES (?, ?, ?, ?, ?)`,
				id, string(s), detail, timeText(from), ended,
			).Error
		})
	}
	insertPosition := func(t *testing.T, m *module, id ProjectID, s Source, readAt time.Time, failures int, firstFailure time.Time) {
		t.Helper()
		outageTestWrite(t, m, func(tx *gorm.DB) error {
			var readAtText, firstFailureText any
			if !readAt.IsZero() {
				readAtText = timeText(readAt)
			}
			if !firstFailure.IsZero() {
				firstFailureText = timeText(firstFailure)
			}
			return tx.Exec(
				`INSERT INTO external_positions (project_id, source, read_at, failures, first_failure_at)
				 VALUES (?, ?, ?, ?, ?)`,
				id, string(s), readAtText, failures, firstFailureText,
			).Error
		})
	}
	withdraw := func(t *testing.T, m *module, id ProjectID) {
		t.Helper()
		outageTestWrite(t, m, func(tx *gorm.DB) error {
			return withdrawFutureTimes(tx, id, target, now)
		})
	}

	cases := []struct {
		name  string
		seed  func(t *testing.T, m *module, id ProjectID)
		check func(t *testing.T, m *module, id ProjectID)
	}{
		{
			name: "delete closed future outage",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-closed", future.Add(2*time.Minute), future.Add(3*time.Minute))
				insertOutage(t, m, id, other, "remote-closed", future.Add(2*time.Minute), future.Add(3*time.Minute))
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: other, From: future.Add(2 * time.Minute), To: future.Add(3 * time.Minute), Detail: "remote-closed"},
				})
			},
		},
		{
			name: "clamp closed outage end",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-closed", past, future.Add(5*time.Minute))
				insertOutage(t, m, id, other, "remote-closed", past, future.Add(5*time.Minute))
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: past, To: now, Detail: "target-closed"},
					{Source: other, From: past, To: future.Add(5 * time.Minute), Detail: "remote-closed"},
				})
			},
		},
		{
			name: "clear future read_at",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertPosition(t, m, id, target, future.Add(time.Minute), 0, time.Time{})
				insertPosition(t, m, id, other, future.Add(time.Minute), 2, past)
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				if readAt, failures, firstFailure := outageTestPosition(t, m, id, target); !readAt.IsZero() || failures != 0 || !firstFailure.IsZero() {
					t.Errorf("target position = (%v, %d, %v), want zero", readAt, failures, firstFailure)
				}
				if readAt, failures, firstFailure := outageTestPosition(t, m, id, other); !readAt.Equal(future.Add(time.Minute)) || failures != 2 || !firstFailure.Equal(past) {
					t.Errorf("other position = (%v, %d, %v), want %v/2/%v", readAt, failures, firstFailure, future.Add(time.Minute), past)
				}
			},
		},
		{
			name: "open future query limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-now", now, now)
				insertOutage(t, m, id, other, "remote-open", future.Add(time.Minute), time.Time{})
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, To: now, Detail: "target-now"},
					{Source: other, From: future.Add(time.Minute), Detail: "remote-open"},
				})
			},
		},
		{
			name: "duplicate open future delete limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-old", future.Add(time.Minute), time.Time{})
				insertOutage(t, m, id, target, "target-new", future.Add(2*time.Minute), time.Time{})
				insertOutage(t, m, id, other, "remote-same-start", future.Add(time.Minute), time.Time{})
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, Detail: "target-new"},
					{Source: other, From: future.Add(time.Minute), Detail: "remote-same-start"},
				})
			},
		},
		{
			name: "existing row at now count limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-future", future.Add(time.Minute), time.Time{})
				insertOutage(t, m, id, other, "remote-now", now, now)
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, Detail: "target-future"},
					{Source: other, From: now, To: now, Detail: "remote-now"},
				})
			},
		},
		{
			name: "merge update at now limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-future", future.Add(time.Minute), time.Time{})
				insertOutage(t, m, id, target, "target-now", now, now)
				insertOutage(t, m, id, other, "remote-now", now, now)
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, Detail: "target-future"},
					{Source: other, From: now, To: now, Detail: "remote-now"},
				})
			},
		},
		{
			name: "survivor delete limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-future", future.Add(time.Minute), time.Time{})
				insertOutage(t, m, id, target, "target-now", now, now)
				insertOutage(t, m, id, other, "remote-future", future.Add(time.Minute), time.Time{})
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, Detail: "target-future"},
					{Source: other, From: future.Add(time.Minute), Detail: "remote-future"},
				})
			},
		},
		{
			name: "open future clamp limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertOutage(t, m, id, target, "target-future", future.Add(time.Minute), time.Time{})
				insertOutage(t, m, id, other, "remote-future", future.Add(time.Minute), time.Time{})
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				outageTestCheck(t, outageTestList(t, m, id, time.Time{}), []Outage{
					{Source: target, From: now, Detail: "target-future"},
					{Source: other, From: future.Add(time.Minute), Detail: "remote-future"},
				})
			},
		},
		{
			name: "first failure clamp limited to source",
			seed: func(t *testing.T, m *module, id ProjectID) {
				insertPosition(t, m, id, target, time.Time{}, 3, future.Add(time.Minute))
				insertPosition(t, m, id, other, time.Time{}, 3, future.Add(2*time.Minute))
			},
			check: func(t *testing.T, m *module, id ProjectID) {
				if _, failures, firstFailure := outageTestPosition(t, m, id, target); failures != 3 || !firstFailure.Equal(now) {
					t.Errorf("target position = (%d, %v), want (3, %v)", failures, firstFailure, now)
				}
				if _, failures, firstFailure := outageTestPosition(t, m, id, other); failures != 3 || !firstFailure.Equal(future.Add(2*time.Minute)) {
					t.Errorf("other position = (%d, %v), want (3, %v)", failures, firstFailure, future.Add(2*time.Minute))
				}
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := outageTestModule(t, testclock.New(now))
			id := outageTestProject(t, m, 1, "example/app")
			tc.seed(t, m, id)
			withdraw(t, m, id)
			tc.check(t, m, id)
		})
	}
}

type outageTestRollbackClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *outageTestRollbackClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *outageTestRollbackClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

func (c *outageTestRollbackClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func outageTestModule(t *testing.T, clk clock.Clock) *module {
	t.Helper()
	o := Options{Clock: clk, PollInterval: time.Minute}
	return newModule(o, dbtest.Open(t, Module(o)))
}

func outageTestProject(t *testing.T, m *module, repoID int64, name string) ProjectID {
	t.Helper()
	if err := m.db.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, 'main', '', '/clone', ?)`,
		repoID, name, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	).Error; err != nil {
		t.Fatalf("insert project: %v", err)
	}
	var id ProjectID
	if err := m.db.Raw(`SELECT id FROM projects WHERE repo_id = ?`, repoID).Scan(&id).Error; err != nil {
		t.Fatalf("read project id: %v", err)
	}
	return id
}

func outageTestWrite(t *testing.T, m *module, fn func(tx *gorm.DB) error) {
	t.Helper()
	if err := dbtx.Write(t.Context(), m.db, fn); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func outageTestFail(t *testing.T, m *module, id ProjectID, s Source, at time.Time, scheduled bool, detail string) {
	t.Helper()
	outageTestWrite(t, m, func(tx *gorm.DB) error {
		return m.sourceFailed(tx, id, s, at, scheduled, detail)
	})
}

func outageTestSuccess(t *testing.T, m *module, id ProjectID, s Source, startedAt time.Time) {
	t.Helper()
	outageTestWrite(t, m, func(tx *gorm.DB) error {
		return m.sourceRead(tx, id, s, startedAt)
	})
}

func outageTestList(t *testing.T, m *module, id ProjectID, since time.Time) []Outage {
	t.Helper()
	var out []Outage
	err := dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
		var err error
		out, err = m.Outages(tx, id, since)
		return err
	})
	if err != nil {
		t.Fatalf("Outages: %v", err)
	}
	return out
}

func outageTestCheck(t *testing.T, got, want []Outage) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("outages = %+v, want %+v", got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Source != w.Source || g.Detail != w.Detail || !g.From.Equal(w.From) || !g.To.Equal(w.To) {
			t.Errorf("outage[%d] = %+v, want %+v", i, g, w)
		}
	}
}

func outageTestPosition(t *testing.T, m *module, id ProjectID, s Source) (readAt time.Time, failures int, firstFailure time.Time) {
	t.Helper()
	var rows []struct {
		ReadAt       sql.NullString `gorm:"column:read_at"`
		Failures     int            `gorm:"column:failures"`
		FirstFailure sql.NullString `gorm:"column:first_failure_at"`
	}
	if err := m.db.Raw(
		`SELECT read_at, failures, first_failure_at FROM external_positions WHERE project_id = ? AND source = ?`,
		id, string(s),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read position: %v", err)
	}
	if len(rows) == 0 {
		return time.Time{}, 0, time.Time{}
	}
	row := rows[0]
	if row.ReadAt.Valid {
		var err error
		readAt, err = parseTimeText(row.ReadAt.String)
		if err != nil {
			t.Fatalf("parse read_at %q: %v", row.ReadAt.String, err)
		}
	}
	if row.FirstFailure.Valid {
		var err error
		firstFailure, err = parseTimeText(row.FirstFailure.String)
		if err != nil {
			t.Fatalf("parse first_failure_at %q: %v", row.FirstFailure.String, err)
		}
	}
	return readAt, row.Failures, firstFailure
}

func outageTestInsertIssue(tx *gorm.DB, id ProjectID, number int) error {
	return tx.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels, closed_at, reopened_at)
		 VALUES (?, ?, 'issue', 1, '[]', NULL, NULL)`,
		id, number,
	).Error
}

func outageTestIssueCount(t *testing.T, m *module, id ProjectID) int64 {
	t.Helper()
	var count int64
	if err := m.db.Raw(`SELECT count(*) FROM external_issues WHERE project_id = ?`, id).Scan(&count).Error; err != nil {
		t.Fatalf("count issues: %v", err)
	}
	return count
}
