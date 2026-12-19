//go:build perf

package perf

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	traceBudgetProject = "example/trace-budget"
	traceBudgetSession = "engineer-trace"

	traceBudgetIssueA = 101
	traceBudgetIssueB = 102
	traceBudgetIssueX = 103

	traceBudgetAFileCount     = 24
	traceBudgetALinesPerFile  = 200
	traceBudgetBFileCount     = 2
	traceBudgetBLinesPerFile  = 40
	traceBudgetXFileCount     = 1
	traceBudgetXFileLines     = 40
	traceBudgetAMarker        = "trace-budget-a-"
	traceBudgetBMarker        = "trace-budget-b-"
	traceBudgetXMarker        = "trace-budget-x-"
	traceBudgetPendingDetail  = "not traced yet"
	traceBudgetRunBudget      = 2 * time.Minute
	traceBudgetFirstAdvance   = 90 * time.Second
	traceBudgetOverAdvance    = time.Second
	traceBudgetConcurrentMax  = 10 * time.Second
	traceBudgetWaitLimit      = 30 * time.Second
	traceBudgetStateWait      = 10 * time.Second
	traceBudgetSizePollPeriod = 10 * time.Millisecond
)

var traceBudgetAFixGroups = []int{12, 4, 4, 4}

// TestTraceBudget checks that a probe landing records its first fix timeout
// after 90 seconds, that a large-rewrite landing whose git blame hits the
// exact two-minute round budget keeps its remaining fix commits untried, and
// that a concurrent landing registration succeeds quickly with separate trace
// snapshots.
func TestTraceBudget(t *testing.T) {
	started := time.Now()
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("perf: locating git: %v", err)
	}
	realGit, err = filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("perf: resolving git path: %v", err)
	}

	h := testkit.NewHarness(t,
		testkit.UpTo(ledger.ModuleName),
		testkit.WithTimeout(traceBudgetWaitLimit),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	h.Settle()
	h.Register(traceBudgetProject)
	session := h.Session(traceBudgetProject, traceBudgetSession)
	h.Settle()

	repo := h.Repo(traceBudgetProject)
	dir := repo.Path()
	targetBase := traceBudgetTargetHead(t, repo)
	traceBudgetCheckoutBranch(t, repo, "feature/trace-writer", targetBase)

	writerFiles := map[string]string{}
	traceBudgetAddFiles(writerFiles, traceBudgetXMarker, 1, traceBudgetXFileCount, traceBudgetXFileLines, "origin")
	traceBudgetAddFiles(writerFiles, traceBudgetAMarker, 1, traceBudgetAFileCount, traceBudgetALinesPerFile, "origin")
	traceBudgetAddFiles(writerFiles, traceBudgetBMarker, 1, traceBudgetBFileCount, traceBudgetBLinesPerFile, "origin")
	writerCommit := repo.Commit(dir, writerFiles)
	repo.Push(dir, "feature/trace-writer")
	repo.Land("feature/trace-writer")

	traceBudgetCheckoutBranch(t, repo, "feature/trace-fix-x", writerCommit)
	fixXFiles := map[string]string{}
	traceBudgetAddFiles(fixXFiles, traceBudgetXMarker, 1, traceBudgetXFileCount, traceBudgetXFileLines, "rewrite-x")
	fixX := repo.Commit(dir, fixXFiles)
	repo.Push(dir, "feature/trace-fix-x")

	traceBudgetCheckoutBranch(t, repo, "feature/trace-fix-a", writerCommit)
	fixA := make([]string, 0, len(traceBudgetAFixGroups))
	nextFile := 1
	for group, size := range traceBudgetAFixGroups {
		files := map[string]string{}
		traceBudgetAddFiles(files, traceBudgetAMarker, nextFile, nextFile+size-1, traceBudgetALinesPerFile, fmt.Sprintf("rewrite-%d", group+1))
		fixA = append(fixA, repo.Commit(dir, files))
		nextFile += size
	}
	if nextFile-1 != traceBudgetAFileCount {
		t.Fatalf("perf: trace budget fix groups cover %d files, want %d", nextFile-1, traceBudgetAFileCount)
	}
	repo.Push(dir, "feature/trace-fix-a")

	traceBudgetCheckoutBranch(t, repo, "feature/trace-fix-b", writerCommit)
	fixBFiles := map[string]string{}
	traceBudgetAddFiles(fixBFiles, traceBudgetBMarker, 1, traceBudgetBFileCount, traceBudgetBLinesPerFile, "rewrite-b")
	fixB := repo.Commit(dir, fixBFiles)
	repo.Push(dir, "feature/trace-fix-b")

	createdAt := h.Clock().Now()
	h.GitHub().SetIssue(traceBudgetProject, fakegithub.Issue{
		Number: traceBudgetIssueX, Title: "trace budget timeout probe", State: "open", Type: "Bug",
		CreatedAt: createdAt, UpdatedAt: createdAt,
	})
	h.GitHub().SetIssue(traceBudgetProject, fakegithub.Issue{
		Number: traceBudgetIssueA, Title: "trace budget large rewrite", State: "open", Type: "Bug",
		CreatedAt: createdAt, UpdatedAt: createdAt,
	})
	h.GitHub().SetIssue(traceBudgetProject, fakegithub.Issue{
		Number: traceBudgetIssueB, Title: "trace budget concurrent fix", State: "open", Type: "Bug",
		CreatedAt: createdAt, UpdatedAt: createdAt,
	})
	traceBudgetRefresh(t, h, traceBudgetProject)
	h.Settle()

	writerUnit := traceBudgetCreateUnit(t, session, "trace budget origin writer", 0, 0)
	unitX := traceBudgetCreateUnit(t, session, "trace budget timeout probe fix", traceBudgetIssueX, writerUnit)
	unitA := traceBudgetCreateUnit(t, session, "trace budget large rewrite fix", traceBudgetIssueA, writerUnit)
	unitB := traceBudgetCreateUnit(t, session, "trace budget concurrent fix", traceBudgetIssueB, writerUnit)

	var writerRecord traceBudgetRecordResult
	traceBudgetCallTool(t, session, "ledger.record", map[string]any{
		"items":  []string{strconv.FormatInt(writerUnit, 10)},
		"event":  "landed",
		"commit": writerCommit,
	}, &writerRecord)
	traceBudgetSingleEventID(t, writerRecord, "origin writer landing")
	h.Settle()

	t.Logf("perf: trace budget fixture: writer commit %s wrote %d X files x %d lines, %d A files x %d lines and %d B files x %d lines; probe landing X has 1 fix commit; landing A has %d fix commits rewriting %d files; landing B has 1 fix commit rewriting %d files",
		writerCommit, traceBudgetXFileCount, traceBudgetXFileLines,
		traceBudgetAFileCount, traceBudgetALinesPerFile,
		traceBudgetBFileCount, traceBudgetBLinesPerFile,
		len(fixA), traceBudgetAFileCount, traceBudgetBFileCount)

	shim := traceBudgetNewGitShim(t, realGit, traceBudgetAMarker, traceBudgetBMarker, traceBudgetXMarker)
	shim.install(t)
	t.Cleanup(func() {
		shim.release()
		h.Stop()
	})

	var recordX traceBudgetRecordResult
	traceBudgetCallTool(t, session, "ledger.record", map[string]any{
		"items":  []string{strconv.FormatInt(unitX, 10)},
		"event":  "landed",
		"commit": fixX,
		"base":   writerCommit,
	}, &recordX)
	eventX := traceBudgetSingleEventID(t, recordX, "timeout probe landing")
	h.WaitFor("trace budget probe git blame to enter the wrapper", func() bool {
		return shim.xEntries() >= 1
	})
	if got := shim.xEntries(); got != 1 {
		t.Fatalf("perf: gated probe git blame entries = %d, want 1", got)
	}
	traceBudgetAssertPending(t, h, "before budget probe landing X", eventX, unitX, []string{fixX})

	var recordA traceBudgetRecordResult
	traceBudgetCallTool(t, session, "ledger.record", map[string]any{
		"items":  []string{strconv.FormatInt(unitA, 10)},
		"event":  "landed",
		"commit": fixA[len(fixA)-1],
		"base":   writerCommit,
	}, &recordA)
	eventA := traceBudgetSingleEventID(t, recordA, "large rewrite landing")
	traceBudgetWaitTraceFixes(t, h, eventA, len(fixA))

	h.Clock().Advance(traceBudgetFirstAdvance)
	traceBudgetWaitFixTimeout(t, h, eventX, fixX)
	traceBudgetAssertExpired(t, h, "probe landing X after 90 seconds", eventX, unitX, fixX, nil)
	shim.releaseX()
	h.WaitFor("trace budget large rewrite git blame to enter the wrapper", func() bool {
		return shim.aEntries() >= 1
	})
	if got := shim.aEntries(); got != 1 {
		t.Fatalf("perf: gated large-rewrite git blame entries = %d, want 1", got)
	}
	t.Logf("perf: after %s: probe landing X fix %s timed out and was recorded pending; large-rewrite landing A entered git blame",
		traceBudgetFirstAdvance, fixX)

	argsB := map[string]any{
		"items":  []string{strconv.FormatInt(unitB, 10)},
		"event":  "landed",
		"commit": fixB,
		"base":   writerCommit,
	}
	recordBStart := time.Now()
	resB := session.Call("ledger.record", argsB)
	recordBElapsed := time.Since(recordBStart)
	if resB.Err != nil {
		t.Fatalf("perf: recording concurrent landing B: %v", resB.Err)
	}
	if resB.Status != http.StatusOK {
		t.Fatalf("perf: recording concurrent landing B: status %d, code %q, body %s", resB.Status, resB.Code, resB.Body)
	}
	var recordB traceBudgetRecordResult
	resB.Decode(t, &recordB)
	eventB := traceBudgetSingleEventID(t, recordB, "concurrent landing")
	if recordBElapsed > traceBudgetConcurrentMax {
		t.Fatalf("perf: concurrent landing B took %s, over %s, while trace blame was blocked by the two-minute budget",
			recordBElapsed, traceBudgetConcurrentMax)
	}
	traceBudgetWaitTraceFixes(t, h, eventB, 1)
	traceBudgetWaitSizesTerminal(t, h, eventA, eventB)
	traceBudgetAssertPending(t, h, "before budget landing A", eventA, unitA, fixA)
	traceBudgetAssertPending(t, h, "before budget landing B", eventB, unitB, []string{fixB})
	traceBudgetAssertLandings(t, h, eventA, unitA, eventB, unitB)
	t.Logf("perf: before budget: trace A pending (%s) with %d fixes, trace B pending (%s); concurrent ledger.record B took %s (limit %s)",
		traceBudgetPendingDetail, len(fixA), traceBudgetPendingDetail, recordBElapsed, traceBudgetConcurrentMax)

	sortedFixA := append([]string(nil), fixA...)
	slices.Sort(sortedFixA)
	firstFixA := sortedFixA[0]
	remainingFixA := sortedFixA[1:]

	h.Clock().Advance(traceBudgetRunBudget)
	traceBudgetWaitFixTimeout(t, h, eventA, firstFixA)
	traceBudgetAssertExpired(t, h, "landing A at the exact two-minute budget", eventA, unitA, firstFixA, remainingFixA)
	traceBudgetAssertPending(t, h, "landing B while landing A hit the budget", eventB, unitB, []string{fixB})
	traceBudgetAssertLandings(t, h, eventA, unitA, eventB, unitB)
	t.Logf("perf: at exact %s for landing A: first fix %s is pending timeout; %d remaining fixes stay untried; trace A pending with timeout detail",
		traceBudgetRunBudget, firstFixA, len(remainingFixA))

	h.Clock().Advance(traceBudgetOverAdvance)
	h.WaitFor("trace budget next-round git blame to enter the wrapper", func() bool {
		return shim.aEntries() >= 2
	})
	traceBudgetAssertExpired(t, h, "landing A past the two-minute budget", eventA, unitA, firstFixA, remainingFixA)
	traceBudgetAssertPending(t, h, "landing B past the budget", eventB, unitB, []string{fixB})
	traceBudgetAssertLandings(t, h, eventA, unitA, eventB, unitB)

	h.Stop()
	shim.release()
	t.Logf("perf: after budget: probe X timed out at %s; landing A at exact %s kept %d remaining fixes untried and stayed pending; advanced %s over the budget; trace B pending detail=%q; concurrent landing B elapsed=%s; wall clock=%s",
		traceBudgetFirstAdvance, traceBudgetRunBudget, len(remainingFixA), traceBudgetOverAdvance,
		traceBudgetPendingDetail, recordBElapsed, time.Since(started))
}

func traceBudgetTargetHead(t *testing.T, repo *testkit.SandboxRepo) string {
	t.Helper()
	dir := repo.Path()
	if _, err := repo.Git(dir, "fetch", "--no-write-fetch-head", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("perf: fetching target branch: %v", err)
	}
	out, err := repo.Git(dir, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("perf: reading target head: %v", err)
	}
	return strings.TrimSpace(out)
}

func traceBudgetCheckoutBranch(t *testing.T, repo *testkit.SandboxRepo, branch, base string) {
	t.Helper()
	if _, err := repo.Git(repo.Path(), "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("perf: creating branch %s at %s: %v", branch, base, err)
	}
}

func traceBudgetAddFiles(files map[string]string, prefix string, start, end, lines int, tag string) {
	for i := start; i <= end; i++ {
		name := fmt.Sprintf("%s%02d.txt", prefix, i)
		files[name] = traceBudgetFileContent(name, lines, tag)
	}
}

func traceBudgetFileContent(name string, lines int, tag string) string {
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "%s %s line %04d\n", tag, name, i)
	}
	return b.String()
}

func traceBudgetRefresh(t *testing.T, h *testkit.Harness, project string) {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	found, err := ext.Find(h.DB(), project)
	if err != nil {
		t.Fatalf("perf: finding project %q: %v", project, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := ext.Refresh(ctx, found.ID); err != nil {
		t.Fatalf("perf: refreshing project %q: %v", project, err)
	}
}

type traceBudgetCreateResult struct {
	Items []struct {
		ID        int64 `json:"id"`
		Duplicate bool  `json:"duplicate"`
	} `json:"items"`
}

type traceBudgetRecordResult struct {
	Records []struct {
		EventID   int64 `json:"event_id"`
		Duplicate bool  `json:"duplicate"`
	} `json:"records"`
}

func traceBudgetCallTool(t *testing.T, session *testkit.FakeSession, tool string, args any, out any) {
	t.Helper()
	result := session.Call(tool, args)
	if result.Err != nil {
		t.Fatalf("perf: %s: %v", tool, result.Err)
	}
	if result.Status != http.StatusOK {
		t.Fatalf("perf: %s: status %d, code %q, body %s", tool, result.Status, result.Code, result.Body)
	}
	if out != nil {
		result.Decode(t, out)
	}
}

func traceBudgetCreateUnit(t *testing.T, session *testkit.FakeSession, title string, issue int, introducedBy int64) int64 {
	t.Helper()
	item := map[string]any{"kind": "unit", "title": title}
	if issue > 0 {
		item["issue"] = issue
	}
	if introducedBy > 0 {
		item["introduced_by"] = map[string]any{
			"items": []string{strconv.FormatInt(introducedBy, 10)},
		}
	}
	var out traceBudgetCreateResult
	traceBudgetCallTool(t, session, "ledger.create", map[string]any{
		"project": traceBudgetProject,
		"items":   []map[string]any{item},
	}, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 || out.Items[0].Duplicate {
		t.Fatalf("perf: ledger.create %q returned %+v, want one fresh item", title, out.Items)
	}
	return out.Items[0].ID
}

func traceBudgetSingleEventID(t *testing.T, out traceBudgetRecordResult, label string) int64 {
	t.Helper()
	if len(out.Records) != 1 || out.Records[0].EventID == 0 || out.Records[0].Duplicate {
		t.Fatalf("perf: %s returned %+v, want one fresh event", label, out.Records)
	}
	return out.Records[0].EventID
}

type traceBudgetTraceRow struct {
	EventID  int64      `gorm:"column:event_id"`
	ItemID   int64      `gorm:"column:item_id"`
	State    string     `gorm:"column:state"`
	Detail   string     `gorm:"column:detail"`
	TracedAt *time.Time `gorm:"column:traced_at"`
}

type traceBudgetFixRow struct {
	EventID   int64      `gorm:"column:event_id"`
	FixCommit string     `gorm:"column:fix_commit"`
	State     string     `gorm:"column:state"`
	Detail    string     `gorm:"column:detail"`
	Timeouts  int        `gorm:"column:timeouts"`
	TracedAt  *time.Time `gorm:"column:traced_at"`
}

func traceBudgetAssertPending(t *testing.T, h *testkit.Harness, label string, eventID, itemID int64, wantCommits []string) {
	t.Helper()
	var traces []traceBudgetTraceRow
	if err := h.DB().Table("origin_traces").Where("event_id = ?", eventID).Find(&traces).Error; err != nil {
		t.Fatalf("perf: %s: reading origin trace: %v", label, err)
	}
	if len(traces) != 1 {
		t.Fatalf("perf: %s: origin_traces rows for event %d = %d, want 1", label, eventID, len(traces))
	}
	trace := traces[0]
	if trace.ItemID != itemID {
		t.Fatalf("perf: %s: trace item = %d, want %d", label, trace.ItemID, itemID)
	}
	if trace.State != ledger.TracePending || trace.Detail != traceBudgetPendingDetail || trace.TracedAt != nil {
		t.Fatalf("perf: %s: trace = %+v, want pending %q without traced_at", label, trace, traceBudgetPendingDetail)
	}

	var fixes []traceBudgetFixRow
	if err := h.DB().Table("origin_trace_fixes").Where("event_id = ?", eventID).Order("fix_commit ASC").Find(&fixes).Error; err != nil {
		t.Fatalf("perf: %s: reading origin trace fixes: %v", label, err)
	}
	gotCommits := make([]string, len(fixes))
	for i, fix := range fixes {
		gotCommits[i] = strings.ToLower(fix.FixCommit)
		if fix.State != ledger.TraceFixUntried || fix.Detail != "" || fix.Timeouts != 0 || fix.TracedAt != nil {
			t.Errorf("perf: %s: fix %s = %+v, want untried without detail, timeouts or traced_at", label, fix.FixCommit, fix)
		}
	}
	want := make([]string, len(wantCommits))
	for i, commit := range wantCommits {
		want[i] = strings.ToLower(commit)
	}
	slices.Sort(gotCommits)
	slices.Sort(want)
	if !slices.Equal(gotCommits, want) {
		t.Fatalf("perf: %s: trace fix commits = %v, want %v", label, gotCommits, want)
	}

	var lineRows int64
	if err := h.DB().Table("origin_trace_lines").Where("event_id = ?", eventID).Count(&lineRows).Error; err != nil {
		t.Fatalf("perf: %s: counting origin trace lines: %v", label, err)
	}
	if lineRows != 0 {
		t.Fatalf("perf: %s: origin_trace_lines rows for event %d = %d, want 0", label, eventID, lineRows)
	}
}

func traceBudgetWaitTraceFixes(t *testing.T, h *testkit.Harness, eventID int64, want int) {
	t.Helper()
	deadline := time.Now().Add(traceBudgetWaitLimit)
	for {
		var count int64
		if err := h.DB().Table("origin_trace_fixes").Where("event_id = ?", eventID).Count(&count).Error; err != nil {
			t.Fatalf("perf: counting trace fixes for event %d: %v", eventID, err)
		}
		if int(count) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("perf: timed out waiting for event %d trace fixes = %d, want %d", eventID, count, want)
		}
		time.Sleep(traceBudgetSizePollPeriod)
	}
}

func traceBudgetWaitFixTimeout(t *testing.T, h *testkit.Harness, eventID int64, commit string) {
	t.Helper()
	deadline := time.Now().Add(traceBudgetStateWait)
	wantCommit := strings.ToLower(commit)
	for {
		var rows []traceBudgetFixRow
		if err := h.DB().Table("origin_trace_fixes").
			Where("event_id = ? AND lower(fix_commit) = ?", eventID, wantCommit).
			Limit(1).Find(&rows).Error; err != nil {
			t.Fatalf("perf: reading trace fix %s for event %d: %v", commit, eventID, err)
		}
		if len(rows) == 1 && rows[0].State == ledger.TracePending && rows[0].TracedAt != nil {
			return
		}
		if time.Now().After(deadline) {
			got := traceBudgetFixRow{}
			if len(rows) == 1 {
				got = rows[0]
			}
			t.Fatalf("perf: timed out waiting for fix %s of event %d to record a pending timeout, got %+v",
				commit, eventID, got)
		}
		time.Sleep(traceBudgetSizePollPeriod)
	}
}

func traceBudgetAssertExpired(t *testing.T, h *testkit.Harness, label string, eventID, itemID int64, firstCommit string, remainingCommits []string) {
	t.Helper()
	var traces []traceBudgetTraceRow
	if err := h.DB().Table("origin_traces").Where("event_id = ?", eventID).Find(&traces).Error; err != nil {
		t.Fatalf("perf: %s: reading origin trace: %v", label, err)
	}
	if len(traces) != 1 {
		t.Fatalf("perf: %s: origin_traces rows for event %d = %d, want 1", label, eventID, len(traces))
	}
	trace := traces[0]
	if trace.ItemID != itemID {
		t.Fatalf("perf: %s: trace item = %d, want %d", label, trace.ItemID, itemID)
	}
	if trace.State != ledger.TracePending || trace.Detail == "" || trace.Detail == traceBudgetPendingDetail || trace.TracedAt == nil {
		t.Fatalf("perf: %s: trace = %+v, want pending with a timeout detail and traced_at", label, trace)
	}

	var fixes []traceBudgetFixRow
	if err := h.DB().Table("origin_trace_fixes").Where("event_id = ?", eventID).Order("fix_commit ASC").Find(&fixes).Error; err != nil {
		t.Fatalf("perf: %s: reading origin trace fixes: %v", label, err)
	}
	byCommit := make(map[string]traceBudgetFixRow, len(fixes))
	for _, fix := range fixes {
		key := strings.ToLower(fix.FixCommit)
		if _, exists := byCommit[key]; exists {
			t.Fatalf("perf: %s: duplicate trace fix %s", label, fix.FixCommit)
		}
		byCommit[key] = fix
	}
	firstKey := strings.ToLower(firstCommit)
	first, ok := byCommit[firstKey]
	if !ok {
		t.Fatalf("perf: %s: missing first fix %s", label, firstCommit)
	}
	if first.State != ledger.TracePending || first.Detail == "" || first.Detail == traceBudgetPendingDetail ||
		first.Timeouts != 1 || first.TracedAt == nil {
		t.Errorf("perf: %s: first fix %s = %+v, want one recorded timeout without traced_at unset or not-traced detail",
			label, firstCommit, first)
	}
	wantCommits := make([]string, 0, len(remainingCommits)+1)
	wantCommits = append(wantCommits, firstKey)
	for _, commit := range remainingCommits {
		key := strings.ToLower(commit)
		wantCommits = append(wantCommits, key)
		fix, ok := byCommit[key]
		if !ok {
			t.Errorf("perf: %s: missing remaining fix %s", label, commit)
			continue
		}
		if fix.State != ledger.TraceFixUntried || fix.Detail != "" || fix.Timeouts != 0 || fix.TracedAt != nil {
			t.Errorf("perf: %s: remaining fix %s = %+v, want untried without detail, timeouts or traced_at", label, commit, fix)
		}
	}
	gotCommits := make([]string, 0, len(byCommit))
	for key := range byCommit {
		gotCommits = append(gotCommits, key)
	}
	slices.Sort(gotCommits)
	slices.Sort(wantCommits)
	if !slices.Equal(gotCommits, wantCommits) {
		t.Fatalf("perf: %s: trace fix commits = %v, want %v", label, gotCommits, wantCommits)
	}
	var lineRows int64
	if err := h.DB().Table("origin_trace_lines").Where("event_id = ?", eventID).Count(&lineRows).Error; err != nil {
		t.Fatalf("perf: %s: counting origin trace lines: %v", label, err)
	}
	if lineRows != 0 {
		t.Fatalf("perf: %s: origin_trace_lines rows for event %d = %d, want 0", label, eventID, lineRows)
	}
}

type traceBudgetEventRow struct {
	ID     int64 `gorm:"column:id"`
	ItemID int64 `gorm:"column:item_id"`
}

func traceBudgetAssertLandings(t *testing.T, h *testkit.Harness, eventA, unitA, eventB, unitB int64) {
	t.Helper()
	var rows []traceBudgetEventRow
	if err := h.DB().Table("events").
		Select("id, item_id").
		Where("id IN ? AND event = ? AND deleted_at IS NULL", []int64{eventA, eventB}, string(ledger.EventLanded)).
		Find(&rows).Error; err != nil {
		t.Fatalf("perf: reading landing events: %v", err)
	}
	got := make(map[int64]int64, len(rows))
	for _, row := range rows {
		got[row.ID] = row.ItemID
	}
	if len(got) != 2 || got[eventA] != unitA || got[eventB] != unitB {
		t.Fatalf("perf: landing events = %+v, want %d on item %d and %d on item %d", got, eventA, unitA, eventB, unitB)
	}
}

type traceBudgetSizeState struct {
	State string `gorm:"column:state"`
}

func traceBudgetWaitSizesTerminal(t *testing.T, h *testkit.Harness, eventIDs ...int64) {
	t.Helper()
	deadline := time.Now().Add(traceBudgetWaitLimit)
	for {
		var rows []traceBudgetSizeState
		if err := h.DB().Table("event_sizes").Select("state").Where("event_id IN ?", eventIDs).Find(&rows).Error; err != nil {
			t.Fatalf("perf: reading event sizes: %v", err)
		}
		done := len(rows) == len(eventIDs)
		for _, row := range rows {
			if row.State == "pending" {
				done = false
			}
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("perf: timed out waiting for event sizes %v to finish: %+v", eventIDs, rows)
		}
		time.Sleep(traceBudgetSizePollPeriod)
	}
}

type traceBudgetGitShim struct {
	dir          string
	gateX        string
	gateA        string
	gateB        string
	xEntriesFile string
	aEntriesFile string
	bEntriesFile string
}

func traceBudgetNewGitShim(t *testing.T, realGit, markerA, markerB, markerX string) *traceBudgetGitShim {
	t.Helper()
	dir := t.TempDir()
	shim := &traceBudgetGitShim{
		dir:          dir,
		gateX:        filepath.Join(dir, "gate-x"),
		gateA:        filepath.Join(dir, "gate-a"),
		gateB:        filepath.Join(dir, "gate-b"),
		xEntriesFile: filepath.Join(dir, "entries-x"),
		aEntriesFile: filepath.Join(dir, "entries-a"),
		bEntriesFile: filepath.Join(dir, "entries-b"),
	}
	for _, gate := range []string{shim.gateX, shim.gateA, shim.gateB} {
		if err := os.WriteFile(gate, []byte("hold"), 0o600); err != nil {
			t.Fatalf("perf: writing git shim gate: %v", err)
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *" blame "*)
    case " $* " in
      *%s*)
        printf '%%s\n' "$*" >> %s
        while [ "$(cat %s 2>/dev/null)" = "hold" ]; do sleep 0.02; done
        ;;
      *%s*)
        printf '%%s\n' "$*" >> %s
        while [ "$(cat %s 2>/dev/null)" = "hold" ]; do sleep 0.02; done
        ;;
      *%s*)
        printf '%%s\n' "$*" >> %s
        while [ "$(cat %s 2>/dev/null)" = "hold" ]; do sleep 0.02; done
        ;;
    esac
    ;;
esac
exec %s "$@"
`, markerX, traceBudgetShellQuote(shim.xEntriesFile), traceBudgetShellQuote(shim.gateX),
		markerA, traceBudgetShellQuote(shim.aEntriesFile), traceBudgetShellQuote(shim.gateA),
		markerB, traceBudgetShellQuote(shim.bEntriesFile), traceBudgetShellQuote(shim.gateB),
		traceBudgetShellQuote(realGit))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatalf("perf: writing git shim: %v", err)
	}
	return shim
}

func (s *traceBudgetGitShim) install(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", s.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (s *traceBudgetGitShim) release() {
	for _, gate := range []string{s.gateX, s.gateA, s.gateB} {
		_ = os.WriteFile(gate, []byte("pass"), 0o600)
	}
}

func (s *traceBudgetGitShim) releaseX() {
	_ = os.WriteFile(s.gateX, []byte("pass"), 0o600)
}

func (s *traceBudgetGitShim) xEntries() int { return traceBudgetShimEntries(s.xEntriesFile) }

func (s *traceBudgetGitShim) aEntries() int { return traceBudgetShimEntries(s.aEntriesFile) }

func (s *traceBudgetGitShim) bEntries() int { return traceBudgetShimEntries(s.bEntriesFile) }

func traceBudgetShimEntries(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return 0
	}
	return len(strings.Split(text, "\n"))
}

func traceBudgetShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
