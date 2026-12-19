package stats

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// TestFixedTraceDetailSequence covers fixed L1 row 218: the ledger and stats
// report the same pending detail before and after segment commits are filled.
func TestFixedTraceDetailSequence(t *testing.T) {
	const project = "example/stats-trace-detail"
	h := newQuietHarness(t, localTime(2026, 12, 1, 9, 0))
	h.Register(project)
	owner := h.Session(project, "architect-trace-detail")
	engineer := h.Session(project, "engineer-trace-detail")

	writer := createUnit(t, owner, project, "Trace detail writer", 0, nil)
	writerCommit, writerBase := branchFromTarget(t, h, project, "feature/detail-writer", map[string]string{
		"shared.txt": "one\ntwo\nthree\n",
	})
	landBranch(t, h, project, "feature/detail-writer")
	recordEvent(t, owner, writer, "landed", map[string]any{"commit": writerCommit, "base": writerBase})

	setGitHubIssue(t, h, project, 81, "Trace detail bug", "Bug", localTime(2026, 11, 20, 9, 30))
	refreshProject(t, h, project)
	fix := createUnit(t, owner, project, "Trace detail bug", 81, map[string]any{
		"introduced_by": map[string]any{"items": []string{strconv.FormatInt(writer, 10)}},
	})
	fixCommit, fixBase := branchFromTarget(t, h, project, "feature/detail-fix", map[string]string{
		"shared.txt": "one\nTWO\nthree\n",
	})

	shim := installGitShim(t)
	defer func() {
		shim.setBlameHold(false)
		shim.setRevList(false)
	}()
	shim.setRevList(true)
	shim.setBlameHold(true)
	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	recordEvent(t, engineer, fix, "landed", map[string]any{"commit": fixCommit, "base": fixBase})
	h.Settle()

	ref := strconv.FormatInt(fix, 10)
	show := waitShow(t, owner, ref, "fix commits not known yet", func(out showItemOutput) bool {
		trace := currentOriginTrace(t, out)
		return trace.State == "pending" && trace.Detail == "fix commits not known yet"
	})
	if trace := currentOriginTrace(t, show); len(trace.Fixes) != 0 || trace.TracedAt != nil {
		t.Errorf("trace before commits known = %+v, want no fixes and null traced_at", trace)
	}
	period := statsQuery(project, "2026-12-01", "2026-12-07")
	report, _ := getOriginsReport(t, h, period)
	row := originRowByItem(t, report, fix)
	if row.Trace.State != "pending" || row.Trace.Detail != "fix commits not known yet" ||
		len(row.Trace.Fixes) != 0 || row.Trace.TracedAt != nil {
		t.Errorf("stats trace before commits known = %+v, want pending fix commits not known yet", row.Trace)
	}

	shim.setRevList(false)
	h.clk.Advance(time.Minute)
	show = waitShow(t, owner, ref, "not traced yet", func(out showItemOutput) bool {
		trace := currentOriginTrace(t, out)
		return trace.State == "pending" && trace.Detail == "not traced yet" && len(trace.Fixes) > 0
	})
	if trace := currentOriginTrace(t, show); trace.Fixes[0].State != "untried" || trace.Fixes[0].TracedAt != nil {
		t.Errorf("trace before tracing = %+v, want untried fix with null traced_at", trace)
	}
	report, _ = getOriginsReport(t, h, period)
	row = originRowByItem(t, report, fix)
	if row.Trace.State != "pending" || row.Trace.Detail != "not traced yet" ||
		len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].State != "untried" || row.Trace.Fixes[0].TracedAt != nil {
		t.Errorf("stats trace before tracing = %+v, want pending not traced yet with untried fix", row.Trace)
	}
	if row.Trace.Detail != currentOriginTrace(t, show).Detail {
		t.Errorf("ledger detail %q and stats detail %q differ", currentOriginTrace(t, show).Detail, row.Trace.Detail)
	}

	shim.setBlameHold(false)
	show = waitShow(t, owner, ref, "ready trace", func(out showItemOutput) bool {
		trace := currentOriginTrace(t, out)
		return trace.State == "ready"
	})
	trace := currentOriginTrace(t, show)
	if len(trace.Fixes) != 1 || trace.Fixes[0].State != "ready" || trace.Fixes[0].TracedAt == nil {
		t.Errorf("ready trace fixes = %+v, want one ready fix", trace.Fixes)
	}
	report, _ = getOriginsReport(t, h, period)
	row = originRowByItem(t, report, fix)
	if row.Trace.State != "ready" || row.Trace.Detail != trace.Detail {
		t.Errorf("stats ready trace = %+v, want ready and detail matching ledger %q", row.Trace, trace.Detail)
	}
	if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].State != "ready" || row.Trace.Fixes[0].TracedAt == nil {
		t.Errorf("stats ready fixes = %+v, want one ready fix", row.Trace.Fixes)
	}
	if len(row.Trace.Units) != 1 || int64(row.Trace.Units[0].Item.ID) != writer || row.Trace.Units[0].Lines <= 0 {
		t.Errorf("stats ready trace units = %+v, want writer unit %d with lines", row.Trace.Units, writer)
	}
}

type originFixture struct {
	h            *statsHarness
	project      string
	owner        *testkit.FakeSession
	engineer     *testkit.FakeSession
	writer       int64
	writerCommit string
	writerBase   string
}

func newOriginFixture(t *testing.T, project string, start time.Time, configure func(*host.Config)) *originFixture {
	t.Helper()
	h := startStatsHarness(t, start, configure)
	h.Register(project)
	owner := h.Session(project, "architect-origins")
	engineer := h.Session(project, "engineer-origins")
	writer := createUnit(t, owner, project, "Writer unit", 0, nil)
	writerCommit, writerBase := branchFromTarget(t, h, project, "feature/writer", map[string]string{
		"shared.txt": "one\ntwo\nthree\nfour\nfive\n",
	})
	landBranch(t, h, project, "feature/writer")
	recordEvent(t, owner, writer, "landed", map[string]any{"commit": writerCommit, "base": writerBase})
	return &originFixture{
		h: h, project: project, owner: owner, engineer: engineer,
		writer: writer, writerCommit: writerCommit, writerBase: writerBase,
	}
}

func (f *originFixture) setIssue(t *testing.T, number int, title, issueType string, createdAt time.Time) {
	t.Helper()
	setGitHubIssue(t, f.h, f.project, number, title, issueType, createdAt)
}

func (f *originFixture) branch(t *testing.T, name string, files map[string]string) (commit, base string) {
	t.Helper()
	return branchFromTarget(t, f.h, f.project, name, files)
}

func (f *originFixture) createUnit(t *testing.T, title string, issue int, introducedBy map[string]any) int64 {
	t.Helper()
	extra := map[string]any{}
	if introducedBy != nil {
		extra["introduced_by"] = introducedBy
	}
	return createUnit(t, f.owner, f.project, title, issue, extra)
}

func (f *originFixture) land(t *testing.T, unit int64, commit, base string) time.Time {
	t.Helper()
	h := f.h
	h.Settle()
	at := h.Clock().Now()
	recordEvent(t, f.engineer, unit, "landed", map[string]any{"commit": commit, "base": base})
	h.Settle()
	return at
}

func (f *originFixture) origins(t *testing.T, from, to string) (statsapi.OriginsReport, []byte) {
	t.Helper()
	return getOriginsReport(t, f.h, statsQuery(f.project, from, to))
}

func currentOriginConflict(t *testing.T, h *statsHarness, items []ledger.ItemID) map[ledger.ItemID]reconcile.OriginConflict {
	t.Helper()
	svc := h.Resolve[reconcile.Service]()
	var out map[ledger.ItemID]reconcile.OriginConflict
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		out, readErr = svc.OriginConflicts(tx, items)
		return readErr
	})
	if err != nil {
		t.Fatalf("OriginConflicts: %v", err)
	}
	return out
}

func waitOriginConflict(t *testing.T, h *statsHarness, owner *testkit.FakeSession, itemID int64) anomalyInfo {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		list := listAnomalies(t, owner, "")
		if a, ok := findOriginAnomaly(list, "origin-conflict", itemID); ok {
			return a
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for origin-conflict on unit %d: %+v", itemID, list)
		}
		h.Advance(5 * time.Minute)
		time.Sleep(5 * time.Millisecond)
	}
}

func requireOriginStatus(t *testing.T, row statsapi.OriginRow, want string) {
	t.Helper()
	if row.Status != want {
		t.Errorf("unit %d status = %q, want %q (introduced_by=%+v trace=%+v)", row.Item.ID, row.Status, want, row.IntroducedBy, row.Trace)
	}
}

func requireOriginUnitCount(t *testing.T, label string, report statsapi.OriginsReport, want int) {
	t.Helper()
	if len(report.Units) != want {
		t.Fatalf("%s units = %d, want %d: %+v", label, len(report.Units), want, report.Units)
	}
}

func TestFixedOriginsConclusionsAndOutage(t *testing.T) {
	const project = "example/stats-origins-220"
	f := newOriginFixture(t, project, localTime(2026, 11, 30, 9, 0), func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
		c.Reconcile.Grace = 24 * time.Hour
	})
	h := f.h
	owner := f.owner

	wrongUnit := createUnit(t, owner, project, "Wrong origin unit", 0, nil)
	issueCreated := localTime(2026, 11, 20, 9, 0)
	f.setIssue(t, 101, "Agree fix", "Bug", issueCreated)
	f.setIssue(t, 102, "Recorded only fix", "Bug", issueCreated)
	f.setIssue(t, 103, "Traced only fix", "Bug", issueCreated)
	f.setIssue(t, 104, "Conflict fix", "Bug", issueCreated)
	f.setIssue(t, 105, "Dismissed conflict fix", "Bug", issueCreated)
	f.setIssue(t, 106, "None fix", "Bug", issueCreated)
	refreshProject(t, h, project)

	introducedByWriter := map[string]any{"items": []string{strconv.FormatInt(f.writer, 10)}}
	introducedByWrong := map[string]any{"items": []string{strconv.FormatInt(wrongUnit, 10)}}
	unitA := f.createUnit(t, "Agree fix", 101, introducedByWriter)
	unitB := f.createUnit(t, "Recorded only fix", 102, introducedByWriter)
	unitC := f.createUnit(t, "Traced only fix", 103, map[string]any{"unknown": "logs incomplete"})
	unitD := f.createUnit(t, "Conflict fix", 104, introducedByWrong)
	unitE := f.createUnit(t, "Dismissed conflict fix", 105, introducedByWrong)
	unitF := f.createUnit(t, "None fix", 106, nil)

	shared := func(first, second, third, fourth string) map[string]string {
		return map[string]string{"shared.txt": first + "\n" + second + "\n" + third + "\n" + fourth + "\nfive\n"}
	}
	commitA, baseA := f.branch(t, "feature/fix-a", shared("ONE", "two", "three", "four"))
	commitB, baseB := f.branch(t, "feature/fix-b", map[string]string{"README.md": "changed by b\n"})
	commitC, baseC := f.branch(t, "feature/fix-c", shared("one", "TWO", "three", "four"))
	commitD, baseD := f.branch(t, "feature/fix-d", shared("one", "two", "THREE", "four"))
	commitE, baseE := f.branch(t, "feature/fix-e", shared("one", "two", "three", "FOUR"))
	commitF, baseF := f.branch(t, "feature/fix-f", map[string]string{"README.md": "changed by f\n"})

	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	f.land(t, unitA, commitA, baseA)
	h.Advance(5 * time.Minute)
	f.land(t, unitB, commitB, baseB)
	h.Advance(5 * time.Minute)
	f.land(t, unitC, commitC, baseC)
	h.Advance(5 * time.Minute)
	f.land(t, unitD, commitD, baseD)
	h.Advance(5 * time.Minute)
	f.land(t, unitE, commitE, baseE)
	h.Advance(5 * time.Minute)
	f.land(t, unitF, commitF, baseF)

	for _, unit := range []int64{unitA, unitB, unitC, unitD, unitE, unitF} {
		waitTraceReady(t, h, owner, unit)
	}

	anomalyD := waitOriginConflict(t, h, owner, unitD)
	anomalyE := waitOriginConflict(t, h, owner, unitE)
	if anomalyD.ID == anomalyE.ID {
		t.Fatalf("conflict anomalies share ID %d", anomalyD.ID)
	}
	items := []ledger.ItemID{ledger.ItemID(unitA), ledger.ItemID(unitB), ledger.ItemID(unitC), ledger.ItemID(unitD), ledger.ItemID(unitE), ledger.ItemID(unitF)}
	beforeDismissConflicts := currentOriginConflict(t, h, items)
	if _, ok := beforeDismissConflicts[ledger.ItemID(unitD)]; !ok {
		t.Errorf("reconcile has no conflict for unit D before dismissal: %+v", beforeDismissConflicts)
	}
	if conflict, ok := beforeDismissConflicts[ledger.ItemID(unitE)]; !ok || !conflict.DismissedAt.IsZero() {
		t.Errorf("reconcile conflict for unit E before dismissal = %+v (ok=%v), want undismissed", conflict, ok)
	}

	reason := "traced a formatting-only commit"
	dismissAnomaly(t, owner, anomalyE.ID, reason)
	h.Settle()
	if got := listAnomalies(t, owner, project); func() bool {
		_, stillThere := findOriginAnomaly(got, "origin-conflict", unitD)
		_, dismissedStillThere := findOriginAnomaly(got, "origin-conflict", unitE)
		return !stillThere || dismissedStillThere
	}() {
		t.Errorf("reconcile anomalies after dismissing E = %+v, want D kept and E gone", got)
	}

	from, to := "2026-12-01", "2026-12-07"
	report, rawBefore := f.origins(t, from, to)
	requireOriginUnitCount(t, "conclusions report", report, 6)
	gotOrder := []int64{
		int64(report.Units[0].Item.ID), int64(report.Units[1].Item.ID), int64(report.Units[2].Item.ID),
		int64(report.Units[3].Item.ID), int64(report.Units[4].Item.ID), int64(report.Units[5].Item.ID),
	}
	if !sameIDs(gotOrder, []int64{unitA, unitB, unitC, unitD, unitE, unitF}) {
		t.Fatalf("origin order = %v, want A..F", gotOrder)
	}
	rowA := originRowByItem(t, report, unitA)
	rowB := originRowByItem(t, report, unitB)
	rowC := originRowByItem(t, report, unitC)
	rowD := originRowByItem(t, report, unitD)
	rowE := originRowByItem(t, report, unitE)
	rowF := originRowByItem(t, report, unitF)
	requireOriginStatus(t, rowA, "agree")
	if len(rowA.Common) != 1 || int64(rowA.Common[0].ID) != f.writer || rowA.Dismissal != nil {
		t.Errorf("agree row common/dismissal = %+v / %+v", rowA.Common, rowA.Dismissal)
	}
	requireOriginStatus(t, rowB, "recorded-only")
	if len(rowB.Trace.Units) != 0 || len(rowB.Trace.Unmatched) != 1 || len(rowB.Common) != 0 || rowB.Dismissal != nil {
		t.Errorf("recorded-only row trace/common/dismissal = %+v / %+v / %+v", rowB.Trace, rowB.Common, rowB.Dismissal)
	}
	requireOriginStatus(t, rowC, "traced-only")
	if rowC.IntroducedBy.State != "unknown" || rowC.IntroducedBy.Unknown == nil || *rowC.IntroducedBy.Unknown != "logs incomplete" {
		t.Errorf("traced-only introduced_by = %+v, want unknown logs incomplete", rowC.IntroducedBy)
	}
	if len(rowC.Trace.Units) != 1 || int64(rowC.Trace.Units[0].Item.ID) != f.writer || len(rowC.Common) != 0 {
		t.Errorf("traced-only trace/common = %+v / %+v, want writer on trace only", rowC.Trace, rowC.Common)
	}
	requireOriginStatus(t, rowD, "conflict")
	if rowD.Dismissal == nil || rowD.Dismissal.Dismissed || rowD.Dismissal.Reason != nil || rowD.Dismissal.At != nil {
		t.Errorf("conflict row D dismissal = %+v, want not dismissed with null reason/at", rowD.Dismissal)
	}
	requireOriginStatus(t, rowE, "conflict")
	if rowE.Dismissal == nil || !rowE.Dismissal.Dismissed || rowE.Dismissal.Reason == nil || *rowE.Dismissal.Reason != reason || rowE.Dismissal.At == nil {
		t.Errorf("conflict row E dismissal = %+v, want dismissed with reason %q and time", rowE.Dismissal, reason)
	}
	requireOriginStatus(t, rowF, "none")
	if rowF.IntroducedBy.State != "unrecorded" || len(rowF.IntroducedBy.Items) != 0 || rowF.IntroducedBy.Unknown != nil {
		t.Errorf("none row introduced_by = %+v, want unrecorded", rowF.IntroducedBy)
	}
	if len(rowF.Trace.Units) != 0 || len(rowF.Trace.Unmatched) != 1 || rowF.Dismissal != nil {
		t.Errorf("none row trace/dismissal = %+v / %+v, want unmatched only and no dismissal", rowF.Trace, rowF.Dismissal)
	}

	conflicts := currentOriginConflict(t, h, items)
	for _, row := range report.Units {
		conflict, hasConflict := conflicts[ledger.ItemID(row.Item.ID)]
		if row.Status == "conflict" {
			if !hasConflict {
				t.Errorf("unit %d is conflict in stats but reconcile has no conflict", row.Item.ID)
				continue
			}
			dismissed := !conflict.DismissedAt.IsZero() && row.Dismissal != nil && row.Dismissal.Dismissed
			if row.Dismissal == nil || dismissed != !conflict.DismissedAt.IsZero() {
				t.Errorf("unit %d dismissal mismatch: stats=%+v reconcile=%+v", row.Item.ID, row.Dismissal, conflict)
			}
			if !conflict.DismissedAt.IsZero() && row.Dismissal.At != nil && !row.Dismissal.At.Equal(conflict.DismissedAt) {
				t.Errorf("unit %d dismissal time = %s, reconcile = %s", row.Item.ID, row.Dismissal.At, conflict.DismissedAt)
			}
		} else if hasConflict {
			t.Errorf("unit %d status %q but reconcile has conflict %+v", row.Item.ID, row.Status, conflict)
		}
	}

	// Disconnect GitHub, the sandbox remote and observe git for the statistics call.
	requestsBefore := len(h.GitHub().Requests())
	repo := h.Repo(project)
	repo.Break()
	h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
	shim := installGitShim(t)
	callsBefore := len(shim.calls())
	status, header, rawDisabled := h.httpGet(originsPath + "?" + statsQuery(project, from, to))
	if status != http.StatusOK {
		t.Fatalf("origins status with sources disconnected = %d: %s", status, rawDisabled)
	}
	requireNoStore(t, header)
	if string(rawDisabled) != string(rawBefore) {
		t.Errorf("origins response changed with sources disconnected:\nbefore: %s\nafter: %s", rawBefore, rawDisabled)
	}
	if got := len(shim.calls()); got != callsBefore {
		t.Errorf("stats origins invoked git while served: %v", shim.calls()[callsBefore:])
	}
	if got := len(h.GitHub().Requests()); got != requestsBefore {
		t.Errorf("stats origins made %d GitHub requests while served", got-requestsBefore)
	}
	repo.Break()
	h.GitHub().Fail(fakegithub.Fault{})
}

func countReadyTraces(out showItemOutput) int {
	count := 0
	for _, trace := range out.OriginTraces {
		if trace.State == "ready" {
			count++
		}
	}
	return count
}

// TestFixedOriginsViewsAndTraceEvidence covers REQ-stats-016, 017 and 018
// through the real services: cross-project item views, unavailable trace
// reasons, and grouped and unmatched trace line fields.
func TestFixedOriginsViewsAndTraceEvidence(t *testing.T) {
	const project = "example/stats-origins-views"
	const otherProject = "example/stats-origins-other"
	f := newOriginFixture(t, project, localTime(2026, 11, 30, 9, 0), func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	})
	h := f.h
	owner := f.owner

	h.Register(otherProject)
	otherOwner := h.Session(otherProject, "architect-origin-other")
	issueCreated := localTime(2026, 11, 20, 9, 0)
	setGitHubIssue(t, h, otherProject, 88, "Cross-project origin unit", "Bug", issueCreated)
	refreshProject(t, h, otherProject)
	otherUnit := createUnit(t, otherOwner, otherProject, "Cross-project origin unit", 88, nil)

	f.setIssue(t, 91, "Trace evidence fix", "Bug", issueCreated)
	f.setIssue(t, 92, "Merge commit fix", "Bug", issueCreated)
	refreshProject(t, h, project)
	fixA := f.createUnit(t, "Trace evidence fix", 91, map[string]any{
		"items": []string{strconv.FormatInt(f.writer, 10), strconv.FormatInt(otherUnit, 10)},
	})
	fixB := f.createUnit(t, "Merge commit fix", 92, nil)

	commitA, baseA := f.branch(t, "feature/trace-evidence", map[string]string{
		"shared.txt": "ONE\ntwo\nthree\nfour\n",
		"README.md":  "fixed readme\n",
	})
	commitB, baseB := mergeCommitBranch(t, h, project, "feature/merge-evidence", map[string]string{
		"merge.txt": "branch change\n",
	})

	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	f.land(t, fixA, commitA, baseA)
	h.Advance(5 * time.Minute)
	f.land(t, fixB, commitB, baseB)
	h.Settle()

	waitTraceReady(t, h, owner, fixA)
	refB := strconv.FormatInt(fixB, 10)
	showB := waitShow(t, owner, refB, "unavailable merge trace", func(out showItemOutput) bool {
		for _, trace := range out.OriginTraces {
			if trace.Current && trace.State == "unavailable" && trace.Detail == "merge commit" {
				return true
			}
		}
		return false
	})
	var traceB showTrace
	for _, trace := range showB.OriginTraces {
		if trace.Current {
			traceB = trace
		}
	}
	if traceB.State != "unavailable" || traceB.Detail != "merge commit" || traceB.TracedAt == nil {
		t.Errorf("ledger merge trace = %+v, want unavailable merge commit with traced_at", traceB)
	}

	report, _ := f.origins(t, "2026-12-01", "2026-12-07")
	requireOriginUnitCount(t, "views report", report, 2)
	rowA := originRowByItem(t, report, fixA)
	if rowA.Status != "agree" || rowA.IntroducedBy.State != "units" || len(rowA.IntroducedBy.Items) != 2 {
		t.Fatalf("row A status/introduced_by = %q / %+v, want agree with two units", rowA.Status, rowA.IntroducedBy)
	}
	views := make(map[int64]statsapi.ItemView, len(rowA.IntroducedBy.Items))
	viewIDs := make([]int64, 0, len(rowA.IntroducedBy.Items))
	for _, item := range rowA.IntroducedBy.Items {
		views[int64(item.ID)] = item
		viewIDs = append(viewIDs, int64(item.ID))
	}
	if !sameIDs(viewIDs, []int64{f.writer, otherUnit}) {
		t.Errorf("introduced_by IDs = %v, want [%d %d] in ascending order", viewIDs, f.writer, otherUnit)
	}
	otherView, ok := views[otherUnit]
	if !ok {
		t.Fatalf("introduced_by lacks other-project unit %d: %+v", otherUnit, rowA.IntroducedBy.Items)
	}
	if otherView.Kind != "unit" || otherView.Title != "Cross-project origin unit" ||
		otherView.Issue == nil || *otherView.Issue != otherProject+"#88" || otherView.Status != "Created" {
		t.Errorf("other-project item view = %+v, want unit with canonical project issue", otherView)
	}
	writerView, ok := views[f.writer]
	if !ok {
		t.Fatalf("introduced_by lacks writer unit %d: %+v", f.writer, rowA.IntroducedBy.Items)
	}
	if writerView.Kind != "unit" || writerView.Title != "Writer unit" || writerView.Issue != nil || writerView.Status != "Landed" {
		t.Errorf("writer item view = %+v, want landed writer unit without issue", writerView)
	}
	if len(rowA.Common) != 1 || int64(rowA.Common[0].ID) != f.writer {
		t.Errorf("row A common = %+v, want only writer unit %d", rowA.Common, f.writer)
	}

	if rowA.Trace.State != "ready" || rowA.Trace.Detail != "" || rowA.Trace.TracedAt == nil {
		t.Fatalf("row A trace header = %+v, want ready with traced_at", rowA.Trace)
	}
	if len(rowA.Trace.Fixes) != 1 || rowA.Trace.Fixes[0].Commit != commitA || rowA.Trace.Fixes[0].State != "ready" ||
		rowA.Trace.Fixes[0].TracedAt == nil {
		t.Errorf("row A trace fixes = %+v, want ready fix %s", rowA.Trace.Fixes, commitA)
	}
	if len(rowA.Trace.Units) != 1 {
		t.Fatalf("row A trace units = %+v, want writer group", rowA.Trace.Units)
	}
	unitView := rowA.Trace.Units[0]
	if int64(unitView.Item.ID) != f.writer || unitView.Item.Kind != "unit" || unitView.Item.Title != "Writer unit" ||
		unitView.Item.Status != "Landed" || unitView.Item.Issue != nil {
		t.Errorf("trace unit item = %+v, want landed writer unit %d without issue", unitView.Item, f.writer)
	}
	if unitView.Lines <= 0 || len(unitView.Commits) != 1 {
		t.Fatalf("trace unit = %+v, want positive lines and one write commit", unitView)
	}
	writeLine := unitView.Commits[0]
	if writeLine.Fix != commitA || writeLine.Commit != f.writerCommit || writeLine.Lines != unitView.Lines || writeLine.Lines <= 0 {
		t.Errorf("grouped trace line = %+v, want fix %s writer commit %s with lines", writeLine, commitA, f.writerCommit)
	}
	if len(rowA.Trace.Unmatched) != 1 {
		t.Fatalf("row A unmatched = %+v, want one direct commit", rowA.Trace.Unmatched)
	}
	unmatched := rowA.Trace.Unmatched[0]
	if unmatched.Fix != commitA || unmatched.Commit != f.writerBase || unmatched.Lines <= 0 {
		t.Errorf("unmatched trace line = %+v, want fix %s writer base %s with lines", unmatched, commitA, f.writerBase)
	}

	rowB := originRowByItem(t, report, fixB)
	if rowB.Trace.State != "unavailable" || rowB.Trace.Detail != "merge commit" || rowB.Trace.TracedAt == nil {
		t.Errorf("row B trace = %+v, want unavailable merge commit with traced_at", rowB.Trace)
	}
	if len(rowB.Trace.Fixes) != 1 || rowB.Trace.Fixes[0].Commit != commitB ||
		rowB.Trace.Fixes[0].State != "unavailable" || rowB.Trace.Fixes[0].Detail != "merge commit" || rowB.Trace.Fixes[0].TracedAt == nil {
		t.Errorf("row B fixes = %+v, want unavailable merge fix %s with reason and traced_at", rowB.Trace.Fixes, commitB)
	}
	if len(rowB.Trace.Units) != 0 || len(rowB.Trace.Unmatched) != 0 {
		t.Errorf("row B trace units/unmatched = %+v / %+v, want empty for unavailable", rowB.Trace.Units, rowB.Trace.Unmatched)
	}
}

func TestFixedOriginsPeriodSelection(t *testing.T) {
	const project = "example/stats-origins-221"
	f := newOriginFixture(t, project, localTime(2026, 11, 30, 9, 0), func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
		c.Reconcile.Grace = 24 * time.Hour
	})
	h := f.h
	owner := f.owner

	wrongUnit := createUnit(t, owner, project, "Wrong origin unit", 0, nil)
	issueCreated := localTime(2026, 11, 20, 9, 0)
	f.setIssue(t, 201, "Landed twice fix", "Bug", issueCreated)
	f.setIssue(t, 202, "Reopened fix", "Bug", issueCreated)
	f.setIssue(t, 203, "Withdrawn fix", "Bug", issueCreated)
	f.setIssue(t, 204, "Later landing fix", "Bug", issueCreated)
	refreshProject(t, h, project)

	introducedByWriter := map[string]any{"items": []string{strconv.FormatInt(f.writer, 10)}}
	introducedByWrong := map[string]any{"items": []string{strconv.FormatInt(wrongUnit, 10)}}
	double := f.createUnit(t, "Landed twice fix", 201, introducedByWriter)
	reopened := f.createUnit(t, "Reopened fix", 202, introducedByWriter)
	withdrawn := f.createUnit(t, "Withdrawn fix", 203, introducedByWriter)
	later := f.createUnit(t, "Later landing fix", 204, introducedByWrong)

	baseLines := []string{"one", "two", "three", "four", "five"}
	sharedWith := func(index int, value string) map[string]string {
		lines := append([]string(nil), baseLines...)
		lines[index] = value
		return map[string]string{"shared.txt": lines[0] + "\n" + lines[1] + "\n" + lines[2] + "\n" + lines[3] + "\n" + lines[4] + "\n"}
	}
	doubleFirst, doubleBase := f.branch(t, "feature/double-first", sharedWith(0, "ONE"))
	doubleSecond, doubleSecondBase := f.branch(t, "feature/double-second", sharedWith(1, "TWO"))
	reopenCommit, reopenBase := f.branch(t, "feature/reopen", sharedWith(2, "THREE"))
	withdrawCommit, withdrawBase := f.branch(t, "feature/withdraw", sharedWith(3, "FOUR"))
	laterFirst, laterBase := f.branch(t, "feature/later-first", sharedWith(4, "FIVE"))
	laterSecond, laterSecondBase := f.branch(t, "feature/later-second", sharedWith(0, "ONE-AGAIN"))

	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	recordEvent(t, f.engineer, double, "landed", map[string]any{"commit": doubleFirst, "base": doubleBase})
	h.Advance(5 * time.Minute)
	secondDoubleAt := h.Clock().Now()
	recordEvent(t, f.engineer, double, "landed", map[string]any{"commit": doubleSecond, "base": doubleSecondBase})
	h.Advance(5 * time.Minute)
	recordEvent(t, f.engineer, reopened, "landed", map[string]any{"commit": reopenCommit, "base": reopenBase})
	h.Advance(5 * time.Minute)
	recordEvent(t, owner, reopened, "reopened", map[string]any{"note": "restarted after landing"})
	h.Advance(5 * time.Minute)
	recordEvent(t, f.engineer, withdrawn, "landed", map[string]any{"commit": withdrawCommit, "base": withdrawBase})
	h.Advance(5 * time.Minute)
	recordEvent(t, owner, withdrawn, "withdrawn", map[string]any{"note": "withdrawn after landing"})
	h.Advance(5 * time.Minute)
	laterFirstAt := h.Clock().Now()
	recordEvent(t, f.engineer, later, "landed", map[string]any{"commit": laterFirst, "base": laterBase})
	h.Settle()

	waitShow(t, owner, strconv.FormatInt(double, 10), "two ready landings", func(out showItemOutput) bool {
		return len(out.OriginTraces) >= 2 && countReadyTraces(out) >= 2
	})
	for _, unit := range []int64{reopened, withdrawn, later} {
		waitTraceReady(t, h, owner, unit)
	}
	conflict := waitOriginConflict(t, h, owner, later)
	dismissReason := "dismissed for landing selection test"
	dismissAnomaly(t, owner, conflict.ID, dismissReason)
	h.Settle()

	from, to := "2026-12-01", "2026-12-07"
	beforeReport, _ := f.origins(t, from, to)
	if len(beforeReport.Units) != 4 {
		t.Fatalf("origins before second landing = %d units, want 4: %+v", len(beforeReport.Units), beforeReport.Units)
	}
	laterBefore := originRowByItem(t, beforeReport, later)
	requireOriginStatus(t, laterBefore, "conflict")
	if laterBefore.Dismissal == nil || !laterBefore.Dismissal.Dismissed ||
		laterBefore.Dismissal.Reason == nil || *laterBefore.Dismissal.Reason != dismissReason {
		t.Fatalf("later unit dismissal before second landing = %+v, want dismissed", laterBefore.Dismissal)
	}
	if len(laterBefore.Trace.Fixes) != 1 || laterBefore.Trace.Fixes[0].Commit != laterFirst {
		t.Fatalf("later unit trace before second landing = %+v, want first fix %s", laterBefore.Trace, laterFirst)
	}

	h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
	h.AdvanceTo(localTime(2026, 12, 8, 0, 0))
	recordEvent(t, f.engineer, later, "landed", map[string]any{"commit": laterSecond, "base": laterSecondBase})
	h.Settle()
	waitTraceReady(t, h, owner, later)
	laterShow := showItem(t, owner, strconv.FormatInt(later, 10))
	var currentTrace, oldTrace *showTrace
	for i := range laterShow.OriginTraces {
		trace := &laterShow.OriginTraces[i]
		if trace.Current {
			currentTrace = trace
		} else {
			oldTrace = trace
		}
	}
	if currentTrace == nil || oldTrace == nil {
		t.Fatalf("later unit traces = %+v, want one current and one older", laterShow.OriginTraces)
	}
	if len(currentTrace.Fixes) != 1 || currentTrace.Fixes[0].Commit != laterSecond {
		t.Errorf("current trace fixes = %+v, want %s", currentTrace.Fixes, laterSecond)
	}
	if len(oldTrace.Fixes) != 1 || oldTrace.Fixes[0].Commit != laterFirst {
		t.Errorf("older trace fixes = %+v, want %s", oldTrace.Fixes, laterFirst)
	}
	h.GitHub().Fail(fakegithub.Fault{})

	report, _ := f.origins(t, from, to)
	if len(report.Units) != 4 {
		t.Fatalf("origins after later landing = %d units, want 4: %+v", len(report.Units), report.Units)
	}
	gotOrder := []int64{int64(report.Units[0].Item.ID), int64(report.Units[1].Item.ID), int64(report.Units[2].Item.ID), int64(report.Units[3].Item.ID)}
	if !sameIDs(gotOrder, []int64{double, reopened, withdrawn, later}) {
		t.Fatalf("origins order = %v, want double, reopened, withdrawn, later", gotOrder)
	}
	doubleRow := originRowByItem(t, report, double)
	if !doubleRow.LandedAt.Equal(secondDoubleAt) {
		t.Errorf("double unit landed_at = %s, want second landing %s", doubleRow.LandedAt, secondDoubleAt)
	}
	if len(doubleRow.Trace.Fixes) != 1 || doubleRow.Trace.Fixes[0].Commit != doubleSecond {
		t.Errorf("double unit trace fixes = %+v, want second fix %s", doubleRow.Trace.Fixes, doubleSecond)
	}
	if doubleRow.Item.Status != "Landed" || doubleRow.Status != "agree" {
		t.Errorf("double unit status = %q/%q, want Landed/agree", doubleRow.Item.Status, doubleRow.Status)
	}
	reopenedRow := originRowByItem(t, report, reopened)
	if reopenedRow.Item.Status != "Reopened" {
		t.Errorf("reopened unit status = %q, want Reopened", reopenedRow.Item.Status)
	}
	if len(reopenedRow.Trace.Fixes) != 1 || reopenedRow.Trace.Fixes[0].Commit != reopenCommit {
		t.Errorf("reopened unit trace fixes = %+v, want %s", reopenedRow.Trace.Fixes, reopenCommit)
	}
	withdrawnRow := originRowByItem(t, report, withdrawn)
	if withdrawnRow.Item.Status != "Withdrawn" {
		t.Errorf("withdrawn unit status = %q, want Withdrawn", withdrawnRow.Item.Status)
	}
	if len(withdrawnRow.Trace.Fixes) != 1 || withdrawnRow.Trace.Fixes[0].Commit != withdrawCommit {
		t.Errorf("withdrawn unit trace fixes = %+v, want %s", withdrawnRow.Trace.Fixes, withdrawCommit)
	}
	laterRow := originRowByItem(t, report, later)
	if !laterRow.LandedAt.Equal(laterFirstAt) {
		t.Errorf("later unit landed_at = %s, want period landing %s", laterRow.LandedAt, laterFirstAt)
	}
	if len(laterRow.Trace.Fixes) != 1 || laterRow.Trace.Fixes[0].Commit != laterFirst {
		t.Errorf("later unit trace fixes = %+v, want period fix %s", laterRow.Trace.Fixes, laterFirst)
	}
	requireOriginStatus(t, laterRow, "conflict")
	if laterRow.Dismissal == nil || laterRow.Dismissal.Dismissed || laterRow.Dismissal.Reason != nil || laterRow.Dismissal.At != nil {
		t.Errorf("later unit dismissal for non-current trace = %+v, want not dismissed with null reason/at", laterRow.Dismissal)
	}
}

func TestFixedOriginsBackfilledLanding(t *testing.T) {
	const project = "example/stats-origins-222"
	f := newOriginFixture(t, project, localTime(2026, 11, 30, 9, 0), func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	})
	h := f.h
	owner := f.owner

	issueCreated := localTime(2026, 11, 20, 9, 0)
	f.setIssue(t, 301, "Backfilled landing fix", "Bug", issueCreated)
	refreshProject(t, h, project)
	unit := f.createUnit(t, "Backfilled landing fix", 301, map[string]any{
		"items": []string{strconv.FormatInt(f.writer, 10)},
	})
	registeredCommit, registeredBase := f.branch(t, "feature/backfill-registered", map[string]string{
		"shared.txt": "ONE\ntwo\nthree\nfour\nfive\n",
	})
	backfilledCommit, backfilledBase := f.branch(t, "feature/backfill-earlier", map[string]string{
		"shared.txt": "one\nTWO\nthree\nfour\nfive\n",
	})

	h.AdvanceTo(localTime(2026, 12, 1, 12, 0))
	registeredAt := h.Clock().Now()
	registeredEvent := recordEvent(t, f.engineer, unit, "landed", map[string]any{
		"commit": registeredCommit, "base": registeredBase,
	})
	h.Advance(5 * time.Minute)
	backfilledAt := h.Clock().Now()
	recordEvent(t, f.engineer, unit, "landed", map[string]any{
		"commit":      backfilledCommit,
		"base":        backfilledBase,
		"before":      registeredEvent,
		"occurred_at": localTime(2026, 12, 1, 10, 0).Format(time.RFC3339),
	})
	h.Settle()

	ref := strconv.FormatInt(unit, 10)
	show := waitShow(t, owner, ref, "both landings traced", func(out showItemOutput) bool {
		if len(out.OriginTraces) < 2 || countReadyTraces(out) < 2 {
			return false
		}
		return true
	})
	current := currentOriginTrace(t, show)
	if len(current.Fixes) != 1 || current.Fixes[0].Commit != registeredCommit {
		t.Errorf("current trace fixes = %+v, want registered landing fix %s", current.Fixes, registeredCommit)
	}
	foundBackfilled := false
	for _, trace := range show.OriginTraces {
		if len(trace.Fixes) == 1 && trace.Fixes[0].Commit == backfilledCommit {
			foundBackfilled = true
		}
	}
	if !foundBackfilled {
		t.Errorf("origin traces = %+v, want a trace for backfilled fix %s", show.OriginTraces, backfilledCommit)
	}
	events := show.Events
	if len(events) < 3 {
		t.Fatalf("unit events = %+v, want creation and two landings", events)
	}
	var registeredPosition, backfilledPosition int
	for i, event := range events {
		if event.Event != "landed" {
			continue
		}
		if event.Commit == registeredCommit {
			registeredPosition = i
		}
		if event.Commit == backfilledCommit {
			backfilledPosition = i
		}
	}
	if registeredPosition <= backfilledPosition {
		t.Errorf("event order registered=%d backfilled=%d, want registered landing after backfilled", registeredPosition, backfilledPosition)
	}

	report, _ := f.origins(t, "2026-12-01", "2026-12-07")
	if len(report.Units) != 1 {
		t.Fatalf("origins units = %d, want 1: %+v", len(report.Units), report.Units)
	}
	row := report.Units[0]
	if int64(row.Item.ID) != unit {
		t.Fatalf("origin unit = %d, want %d", row.Item.ID, unit)
	}
	if !row.LandedAt.Equal(registeredAt) {
		t.Errorf("landed_at = %s, want registered landing at %s, not backfilled at %s", row.LandedAt, registeredAt, backfilledAt)
	}
	if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != registeredCommit {
		t.Errorf("stats trace fixes = %+v, want registered landing fix %s (not backfilled %s)", row.Trace.Fixes, registeredCommit, backfilledCommit)
	}
	if len(row.Trace.Units) != 1 || int64(row.Trace.Units[0].Item.ID) != f.writer {
		t.Errorf("stats trace units = %+v, want writer unit %d", row.Trace.Units, f.writer)
	}
	requireOriginStatus(t, row, "agree")
}

func anomalyHistory(t *testing.T, h *statsHarness, project string) []reconcile.AnomalyRecord {
	t.Helper()
	svc := h.Resolve[reconcile.Service]()
	var out []reconcile.AnomalyRecord
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		out, readErr = svc.History(tx, projectID(t, h, project), time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
		return readErr
	})
	if err != nil {
		t.Fatalf("reconcile History: %v", err)
	}
	return out
}

func conflictHistoryFor(records []reconcile.AnomalyRecord, itemID int64) []reconcile.AnomalyRecord {
	out := make([]reconcile.AnomalyRecord, 0)
	for _, record := range records {
		if record.Kind == "origin-conflict" && record.Item != nil && int64(*record.Item) == itemID {
			out = append(out, record)
		}
	}
	return out
}

func TestFixedOriginsDismissalBasis(t *testing.T) {
	const project = "example/stats-origins-223"
	f := newOriginFixture(t, project, localTime(2026, 11, 30, 9, 0), func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
		c.Reconcile.Grace = 24 * time.Hour
	})
	h := f.h
	owner := f.owner

	firstWrong := createUnit(t, owner, project, "First wrong origin", 0, nil)
	secondWrong := createUnit(t, owner, project, "Second wrong origin", 0, nil)
	issueCreated := localTime(2026, 11, 20, 9, 0)
	f.setIssue(t, 75, "Dismissal basis fix", "Bug", issueCreated)
	refreshProject(t, h, project)

	unit := f.createUnit(t, "Dismissal basis fix", 75, map[string]any{
		"items": []string{strconv.FormatInt(firstWrong, 10)},
	})
	fixCommit, fixBase := f.branch(t, "feature/dismissal-basis", map[string]string{
		"shared.txt": "ONE\ntwo\nthree\nfour\nfive\n",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	landedAt := h.Clock().Now()
	recordEvent(t, f.engineer, unit, "landed", map[string]any{"commit": fixCommit, "base": fixBase})
	h.Settle()
	waitTraceReady(t, h, owner, unit)

	oldAnomaly := waitOriginConflict(t, h, owner, unit)
	reason := "traced a formatting-only commit"
	dismissAnomaly(t, owner, oldAnomaly.ID, reason)
	h.Settle()

	period := statsQuery(project, "2026-12-01", "2026-12-07")
	beforeUpdate, _ := getOriginsReport(t, h, period)
	requireOriginUnitCount(t, "report before origin update", beforeUpdate, 1)
	row := originRowByItem(t, beforeUpdate, unit)
	requireOriginStatus(t, row, "conflict")
	if row.Dismissal == nil || !row.Dismissal.Dismissed || row.Dismissal.Reason == nil || *row.Dismissal.Reason != reason {
		t.Fatalf("dismissal before origin change = %+v, want dismissed with reason %q", row.Dismissal, reason)
	}
	if !row.LandedAt.Equal(landedAt) || len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != fixCommit {
		t.Fatalf("row before origin change = %+v", row)
	}

	updateIntroducedBy(t, owner, unit, map[string]any{"items": []string{strconv.FormatInt(secondWrong, 10)}})
	beforeCheck, _ := getOriginsReport(t, h, period)
	requireOriginUnitCount(t, "report before next check", beforeCheck, 1)
	row = originRowByItem(t, beforeCheck, unit)
	requireOriginStatus(t, row, "conflict")
	if row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
		t.Errorf("dismissal after origin change before next check = %+v, want conflict not dismissed with null reason/at", row.Dismissal)
	}
	if row.IntroducedBy.State != "units" || len(row.IntroducedBy.Items) != 1 || int64(row.IntroducedBy.Items[0].ID) != secondWrong {
		t.Errorf("introduced_by after change = %+v, want unit %d", row.IntroducedBy, secondWrong)
	}
	if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != fixCommit {
		t.Errorf("trace after origin change = %+v, want unchanged fix %s", row.Trace, fixCommit)
	}
	oldHistory := conflictHistoryFor(anomalyHistory(t, h, project), unit)
	if len(oldHistory) != 1 || int64(oldHistory[0].ID) != oldAnomaly.ID || !oldHistory[0].ClearedAt.IsZero() {
		t.Errorf("history before next check = %+v, want old anomaly %d not yet cleared", oldHistory, oldAnomaly.ID)
	}

	var newAnomaly anomalyInfo
	deadline := time.Now().Add(20 * time.Second)
	for {
		conflicts := currentOriginConflict(t, h, []ledger.ItemID{ledger.ItemID(unit)})
		conflict, ok := conflicts[ledger.ItemID(unit)]
		if ok && int64(conflict.Anomaly) != oldAnomaly.ID && conflict.DismissedAt.IsZero() {
			newAnomaly.ID = int64(conflict.Anomaly)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for new origin-conflict after check; conflicts=%+v history=%+v",
				conflicts, conflictHistoryFor(anomalyHistory(t, h, project), unit))
		}
		h.Advance(5 * time.Minute)
		time.Sleep(5 * time.Millisecond)
	}
	history := conflictHistoryFor(anomalyHistory(t, h, project), unit)
	if len(history) != 2 {
		t.Fatalf("origin-conflict history after next check = %+v, want two records", history)
	}
	var oldRecord, newRecord *reconcile.AnomalyRecord
	for i := range history {
		if int64(history[i].ID) == oldAnomaly.ID {
			oldRecord = &history[i]
		} else {
			newRecord = &history[i]
		}
	}
	if oldRecord == nil || oldRecord.ClearedAt.IsZero() {
		t.Errorf("old anomaly record = %+v, want cleared after next check", oldRecord)
	}
	if newRecord == nil || int64(newRecord.ID) != newAnomaly.ID || !newRecord.ClearedAt.IsZero() || !newRecord.DismissedAt.IsZero() {
		t.Errorf("new anomaly record = %+v, want new undismissed conflict %d", newRecord, newAnomaly.ID)
	}
	list := listAnomalies(t, owner, project)
	raised, ok := findOriginAnomaly(list, "origin-conflict", unit)
	if !ok || raised.ID != newAnomaly.ID {
		t.Errorf("reconcile list after next check = %+v, want new origin-conflict %d", list, newAnomaly.ID)
	}

	afterCheck, _ := getOriginsReport(t, h, period)
	requireOriginUnitCount(t, "report after next check", afterCheck, 1)
	row = originRowByItem(t, afterCheck, unit)
	requireOriginStatus(t, row, "conflict")
	if row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
		t.Errorf("stats dismissal after new conflict raised = %+v, want conflict not dismissed", row.Dismissal)
	}

	newReason := "new conflict dismissed after the next check"
	dismissAnomaly(t, owner, newAnomaly.ID, newReason)
	h.Settle()
	finalReport, _ := f.origins(t, "2026-12-01", "2026-12-07")
	requireOriginUnitCount(t, "final report", finalReport, 1)
	finalRow := originRowByItem(t, finalReport, unit)
	requireOriginStatus(t, finalRow, "conflict")
	if finalRow.Dismissal == nil || !finalRow.Dismissal.Dismissed || finalRow.Dismissal.Reason == nil || *finalRow.Dismissal.Reason != newReason || finalRow.Dismissal.At == nil {
		t.Errorf("stats dismissal after dismissing new conflict = %+v, want dismissed with %q", finalRow.Dismissal, newReason)
	}
}
