package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

type breakageTestGitHub struct {
	*landingTestGitHub

	mu              sync.Mutex
	required        github.RequiredChecks
	requiredErr     error
	checkRuns       map[string][]github.CheckRun
	checkRunsErr    error
	statuses        map[string][]github.CommitStatus
	statusesErr     error
	workflowRuns    map[string][]github.WorkflowRun
	workflowRunsErr error
	jobs            map[int64][]github.Job
	jobsErr         error
	logs            map[int64]string
	logsErr         error
	requiredCalls   []string
	eventLog        []string
}

func newBreakageTestGitHub(base *tickTestGitHub) *breakageTestGitHub {
	return &breakageTestGitHub{
		landingTestGitHub: newLandingTestGitHub(base),
		checkRuns:         make(map[string][]github.CheckRun),
		statuses:          make(map[string][]github.CommitStatus),
		workflowRuns:      make(map[string][]github.WorkflowRun),
		jobs:              make(map[int64][]github.Job),
		logs:              make(map[int64]string),
	}
}

func (g *breakageTestGitHub) setRequired(required github.RequiredChecks) {
	g.mu.Lock()
	g.required = required
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setRequiredErr(err error) {
	g.mu.Lock()
	g.requiredErr = err
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setCheckRuns(sha string, runs ...github.CheckRun) {
	g.mu.Lock()
	g.checkRuns[sha] = append([]github.CheckRun(nil), runs...)
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setCheckRunsErr(err error) {
	g.mu.Lock()
	g.checkRunsErr = err
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setStatuses(sha string, statuses ...github.CommitStatus) {
	g.mu.Lock()
	g.statuses[sha] = append([]github.CommitStatus(nil), statuses...)
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setWorkflowRuns(sha string, runs ...github.WorkflowRun) {
	g.mu.Lock()
	g.workflowRuns[sha] = append([]github.WorkflowRun(nil), runs...)
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setJobs(runID int64, jobs ...github.Job) {
	g.mu.Lock()
	g.jobs[runID] = append([]github.Job(nil), jobs...)
	g.mu.Unlock()
}

func (g *breakageTestGitHub) setJobLog(jobID int64, text string) {
	g.mu.Lock()
	g.logs[jobID] = text
	g.mu.Unlock()
}

func (g *breakageTestGitHub) record(event string) {
	g.mu.Lock()
	g.eventLog = append(g.eventLog, event)
	g.mu.Unlock()
}

func (g *breakageTestGitHub) eventSnapshot() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.eventLog...)
}

func (g *breakageTestGitHub) requiredSnapshot() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requiredCalls...)
}

func (g *breakageTestGitHub) RequiredChecks(ctx context.Context, branch string) (github.RequiredChecks, error) {
	if err := ctx.Err(); err != nil {
		return github.RequiredChecks{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requiredCalls = append(g.requiredCalls, branch)
	g.eventLog = append(g.eventLog, "required:"+branch)
	if g.requiredErr != nil {
		return github.RequiredChecks{}, g.requiredErr
	}
	return g.required, nil
}

func (g *breakageTestGitHub) CheckRuns(ctx context.Context, sha string, _ github.CheckFilter) ([]github.CheckRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.eventLog = append(g.eventLog, "checks:"+sha)
	if g.checkRunsErr != nil {
		return nil, g.checkRunsErr
	}
	return append([]github.CheckRun(nil), g.checkRuns[sha]...), nil
}

func (g *breakageTestGitHub) CommitStatuses(ctx context.Context, sha string, _ []string) ([]github.CommitStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.eventLog = append(g.eventLog, "statuses:"+sha)
	if g.statusesErr != nil {
		return nil, g.statusesErr
	}
	return append([]github.CommitStatus(nil), g.statuses[sha]...), nil
}

func (g *breakageTestGitHub) WorkflowRuns(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.eventLog = append(g.eventLog, "runs:"+sha)
	if g.workflowRunsErr != nil {
		return nil, g.workflowRunsErr
	}
	var filtered []github.WorkflowRun
	for _, run := range g.workflowRuns[sha] {
		if len(filter.Events) > 0 && !wi4StringIn(run.Event, filter.Events) {
			continue
		}
		if len(filter.CheckSuites) > 0 && !wi4Int64In(run.CheckSuiteID, filter.CheckSuites) {
			continue
		}
		if len(filter.PullRequests) > 0 && !wi4AnyIntIn(run.PullRequests, filter.PullRequests) {
			continue
		}
		filtered = append(filtered, run)
	}
	return filtered, nil
}

func (g *breakageTestGitHub) RunJobs(ctx context.Context, runID int64) ([]github.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.jobsErr != nil {
		return nil, g.jobsErr
	}
	return append([]github.Job(nil), g.jobs[runID]...), nil
}

func (g *breakageTestGitHub) JobLog(ctx context.Context, jobID int64, _ int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.logsErr != nil {
		return "", g.logsErr
	}
	return g.logs[jobID], nil
}

func wi4StringIn(value string, allowed []string) bool {
	for _, item := range allowed {
		if item == value {
			return true
		}
	}
	return false
}

func wi4Int64In(value int64, allowed []int64) bool {
	for _, item := range allowed {
		if item == value {
			return true
		}
	}
	return false
}

func wi4AnyIntIn(values, allowed []int) bool {
	for _, value := range values {
		for _, item := range allowed {
			if value == item {
				return true
			}
		}
	}
	return false
}

type breakageTestEnv struct {
	*tickTestEnv
	bgh *breakageTestGitHub
}

func newBreakageTestEnv(t *testing.T) *breakageTestEnv {
	t.Helper()
	env := newTickTestEnv(t)
	bgh := newBreakageTestGitHub(env.gh)
	env.svc.githubClient = bgh
	return &breakageTestEnv{tickTestEnv: env, bgh: bgh}
}

func (e *breakageTestEnv) seedPushFailure(sha, testName string, runID, jobID int64) {
	e.t.Helper()
	e.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	e.bgh.setCheckRuns(sha, github.CheckRun{
		ID:           11,
		Name:         "ci",
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: 77,
		HeadSHA:      sha,
		StartedAt:    tickTestBase.Add(-time.Minute),
		DetailsURL:   "https://example.test/details/11",
	})
	e.bgh.setWorkflowRuns(sha, github.WorkflowRun{
		ID:           runID,
		Name:         "ci",
		Event:        "push",
		Status:       "completed",
		Conclusion:   "failure",
		HeadSHA:      sha,
		CheckSuiteID: 77,
		URL:          fmt.Sprintf("https://example.test/runs/%d", runID),
	})
	e.bgh.setJobs(runID, github.Job{
		ID:         jobID,
		RunID:      runID,
		Name:       "ci",
		Status:     "completed",
		Conclusion: "failure",
		URL:        fmt.Sprintf("https://example.test/jobs/%d", jobID),
	})
	e.bgh.setJobLog(jobID, "=== RUN   "+testName+"\n--- FAIL: "+testName+" (0.01s)\n")
}

func (e *breakageTestEnv) seedHealthyChecks(sha string) {
	e.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	e.bgh.setCheckRuns(sha, github.CheckRun{
		ID:           12,
		Name:         "ci",
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 77,
		HeadSHA:      sha,
		StartedAt:    tickTestBase.Add(-time.Minute),
	})
}

func (e *breakageTestEnv) stageBreakage(ctx context.Context) error {
	return stageBreakage(ctx, e.svc, e.ensureActor("main"))
}

func wi4DecodeFailureChecks(t *testing.T, detail string) []FailureCheck {
	t.Helper()
	var checks []FailureCheck
	if err := json.Unmarshal([]byte(detail), &checks); err != nil {
		t.Fatalf("decode broken_detail %q: %v", detail, err)
	}
	return checks
}

func wi4DerefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func wi4DerefInt64(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

func (e *breakageTestEnv) seedBrokenTarget(targetHead, brokenHead string, brokenAt time.Time, mutate func(*targetRow)) targetRow {
	e.t.Helper()
	e.seedBaselineTarget("main", targetHead, tickTestBase.Add(-time.Hour))
	target := e.loadTarget("main")
	target.BrokenAt = &brokenAt
	target.BrokenHead = brokenHead
	target.BrokenDetail = `[{"check":"ci","app_id":0,"source":"check_run","tests":[]}]`
	if mutate != nil {
		mutate(&target)
	}
	if err := e.svc.store.updateTarget(e.db, target); err != nil {
		e.t.Fatalf("seeding broken target: %v", err)
	}
	return e.loadTarget("main")
}

func (e *breakageTestEnv) setTargetHead(head string) {
	e.t.Helper()
	e.seedTarget("main", head, head, head, tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
}

// TestBreakagePendingChecksStayHealthy checks pending target checks leave the
// target healthy and record no breakage events.
func TestBreakagePendingChecksStayHealthy(t *testing.T) {
	env := newBreakageTestEnv(t)
	old := tickTestBase.Add(-time.Hour)
	env.seedBaselineTarget("main", "head-1", old)
	env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	env.bgh.setCheckRuns("head-1", github.CheckRun{
		ID: 1, Name: "ci", Status: "in_progress", CheckSuiteID: 77, HeadSHA: "head-1",
	})
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage: %v", err)
	}
	target := env.loadTarget("main")
	if target.BrokenAt != nil || target.BrokenHead != "" || target.BrokenDetail != "" || target.BrokenLastPassed != "" {
		t.Errorf("target after pending checks = %+v, want healthy", target)
	}
	if !target.Updated.Equal(old) {
		t.Errorf("target updated = %v, want unchanged %v", target.Updated, old)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
	if calls := env.bgh.requiredSnapshot(); !reflect.DeepEqual(calls, []string{"main"}) {
		t.Errorf("RequiredChecks calls = %v, want [main]", calls)
	}
}

// TestBreakageFailureOpensAndRefreshes checks failed target checks open
// breakage with evidence, preserve since on repeated failure, and refresh
// detail without changing broken_head on an advanced head.
func TestBreakageFailureOpensAndRefreshes(t *testing.T) {
	t.Run("completed failure opens breakage at commit time", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-1", old)
		env.seedPushFailure("head-1", "TestTarget", 900, 77)

		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		target := env.loadTarget("main")
		if target.BrokenAt == nil || !target.BrokenAt.Equal(tickTestBase) || target.BrokenHead != "head-1" {
			t.Fatalf("target breakage = broken_at %v head %q, want %v/head-1", target.BrokenAt, target.BrokenHead, tickTestBase)
		}
		if target.BrokenLastPassed != "" || target.FixSegmentID != nil {
			t.Errorf("target last_passed=%q fix=%v, want empty/nil", target.BrokenLastPassed, target.FixSegmentID)
		}
		if !target.Updated.Equal(tickTestBase) {
			t.Errorf("target updated = %v, want %v", target.Updated, tickTestBase)
		}
		checks := wi4DecodeFailureChecks(t, target.BrokenDetail)
		if len(checks) != 1 {
			t.Fatalf("broken detail checks = %+v, want 1", checks)
		}
		check := checks[0]
		if check.Check != "ci" || check.Source != "check_run" || wi4DerefInt64(check.RunID) != 900 {
			t.Errorf("failure check = %+v, want ci/check_run/900", check)
		}
		if wi4DerefString(check.Job) != "ci" || wi4DerefString(check.Conclusion) != "failure" {
			t.Errorf("failure job/conclusion = %q/%q, want ci/failure", wi4DerefString(check.Job), wi4DerefString(check.Conclusion))
		}
		if wi4DerefString(check.LogURL) != "https://example.test/jobs/77" {
			t.Errorf("failure log_url = %q, want job URL", wi4DerefString(check.LogURL))
		}
		if !reflect.DeepEqual(check.Tests, []string{"TestTarget"}) {
			t.Errorf("failure tests = %v, want [TestTarget]", check.Tests)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_breakage_opened" {
			t.Fatalf("events = %+v, want target_breakage_opened", events)
		}
		event := events[0]
		if !event.At.Equal(tickTestBase) || !event.Since.Equal(tickTestBase) || event.LastPassed != "" ||
			len(event.Failing) != 1 || event.Failing[0].Check != "ci" {
			t.Errorf("breakage opened event = %+v", event)
		}

		env.clk.Advance(5 * time.Minute)
		env.bgh.setJobLog(77, "--- FAIL: TestRefresh (0.01s)\n")
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("second stageBreakage: %v", err)
		}
		refreshed := env.loadTarget("main")
		if refreshed.BrokenAt == nil || !refreshed.BrokenAt.Equal(tickTestBase) || refreshed.BrokenHead != "head-1" {
			t.Errorf("breakage identity changed = %+v", refreshed)
		}
		if !refreshed.Updated.Equal(tickTestBase.Add(5 * time.Minute)) {
			t.Errorf("refreshed updated = %v, want %v", refreshed.Updated, tickTestBase.Add(5*time.Minute))
		}
		checks = wi4DecodeFailureChecks(t, refreshed.BrokenDetail)
		if len(checks) != 1 || !reflect.DeepEqual(checks[0].Tests, []string{"TestRefresh"}) {
			t.Errorf("refreshed detail = %+v, want TestRefresh", checks)
		}
		if events := env.events("main"); len(events) != 1 {
			t.Errorf("events after refresh = %+v, want still one opened", events)
		}
	})

	t.Run("advanced head failure preserves since and fix segment", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-2", old)
		brokenAt := tickTestBase.Add(-10 * time.Minute)
		fixID := int64(5)
		target := env.loadTarget("main")
		target.BrokenAt = &brokenAt
		target.BrokenHead = "head-1"
		target.BrokenDetail = `[{"check":"old","app_id":0,"source":"check_run","tests":[]}]`
		target.BrokenLastPassed = "head-0"
		target.FixSegmentID = &fixID
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("seeding broken target: %v", err)
		}
		env.seedPushFailure("head-2", "TestStillBroken", 901, 78)

		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		after := env.loadTarget("main")
		if after.BrokenAt == nil || !after.BrokenAt.Equal(brokenAt) || after.BrokenHead != "head-1" {
			t.Errorf("breakage identity changed = %+v", after)
		}
		if after.BrokenLastPassed != "head-0" {
			t.Errorf("last_passed = %q, want head-0", after.BrokenLastPassed)
		}
		if after.FixSegmentID == nil || *after.FixSegmentID != fixID {
			t.Errorf("fix_segment_id = %v, want %d preserved", after.FixSegmentID, fixID)
		}
		checks := wi4DecodeFailureChecks(t, after.BrokenDetail)
		if len(checks) != 1 || checks[0].Check != "ci" || !reflect.DeepEqual(checks[0].Tests, []string{"TestStillBroken"}) {
			t.Errorf("refreshed detail = %+v, want ci/TestStillBroken", checks)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none for existing breakage", events)
		}
	})
}

// TestBreakagePassedPaths checks healthy heads record last_passed, same broken
// heads do not close, and fix landings or externally advanced passing heads
// emit target_breakage_closed.
func TestBreakagePassedPaths(t *testing.T) {
	t.Run("healthy head records last passed idempotently", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-1", old)
		env.seedHealthyChecks("head-1")
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		target := env.loadTarget("main")
		if target.BrokenAt != nil || target.BrokenLastPassed != "head-1" || !target.Updated.Equal(tickTestBase) {
			t.Fatalf("target after healthy pass = %+v, want last_passed head-1 at %v", target, tickTestBase)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		env.clk.Advance(5 * time.Minute)
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("second stageBreakage: %v", err)
		}
		after := env.loadTarget("main")
		if !after.Updated.Equal(tickTestBase) {
			t.Errorf("updated after repeated pass = %v, want unchanged %v", after.Updated, tickTestBase)
		}
	})

	t.Run("same broken head passing records last passed without closing", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-1", old)
		brokenAt := tickTestBase.Add(-5 * time.Minute)
		target := env.loadTarget("main")
		target.BrokenAt = &brokenAt
		target.BrokenHead = "head-1"
		target.BrokenDetail = `[{"check":"ci","app_id":0,"source":"check_run","tests":[]}]`
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("seeding broken target: %v", err)
		}
		env.seedHealthyChecks("head-1")
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		after := env.loadTarget("main")
		if after.BrokenAt == nil || !after.BrokenAt.Equal(brokenAt) || after.BrokenHead != "head-1" {
			t.Errorf("breakage cleared without head advance: %+v", after)
		}
		if after.BrokenLastPassed != "head-1" {
			t.Errorf("last_passed = %q, want head-1", after.BrokenLastPassed)
		}
		if !after.Updated.Equal(tickTestBase) {
			t.Errorf("updated = %v, want %v", after.Updated, tickTestBase)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		env.clk.Advance(5 * time.Minute)
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("second stageBreakage: %v", err)
		}
		repeated := env.loadTarget("main")
		if repeated.BrokenAt == nil || !repeated.BrokenAt.Equal(brokenAt) || repeated.BrokenHead != "head-1" || repeated.BrokenLastPassed != "head-1" {
			t.Errorf("breakage changed on repeated same-head pass: %+v", repeated)
		}
		if !repeated.Updated.Equal(tickTestBase) {
			t.Errorf("updated on repeated same-head pass = %v, want %v", repeated.Updated, tickTestBase)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events after repeated pass = %+v, want none", events)
		}
	})

	t.Run("fix landing closes breakage with fixed_by event", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-2", old)
		brokenAt := tickTestBase.Add(-10 * time.Minute)
		fixID := int64(5)
		target := env.loadTarget("main")
		target.BrokenAt = &brokenAt
		target.BrokenHead = "head-1"
		target.BrokenDetail = `[{"check":"ci","app_id":0,"source":"check_run","tests":[]}]`
		target.BrokenLastPassed = "head-0"
		target.FixSegmentID = &fixID
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("seeding broken target: %v", err)
		}
		env.seedHealthyChecks("head-2")
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		after := env.loadTarget("main")
		if after.BrokenAt != nil || after.BrokenHead != "" || after.BrokenDetail != "" || after.FixSegmentID != nil {
			t.Errorf("target after close = %+v, want breakage cleared", after)
		}
		if after.BrokenLastPassed != "head-2" {
			t.Errorf("last_passed = %q, want head-2", after.BrokenLastPassed)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_breakage_closed" {
			t.Fatalf("events = %+v, want target_breakage_closed", events)
		}
		closed := events[0]
		if !closed.At.Equal(tickTestBase) || !closed.Since.Equal(brokenAt) || !closed.ClosedAt.Equal(tickTestBase) {
			t.Errorf("closed event times = at %v since %v closed %v", closed.At, closed.Since, closed.ClosedAt)
		}
		if closed.FixedBy == nil || closed.FixedBy.SegmentID != fixID || closed.FixedBy.Head != "head-2" {
			t.Errorf("fixed_by = %+v, want %d/head-2", closed.FixedBy, fixID)
		}
	})

	t.Run("broken advanced head without fix segment closes with zero segment id", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-2", old)
		brokenAt := tickTestBase.Add(-10 * time.Minute)
		fixID := int64(0)
		target := env.loadTarget("main")
		target.BrokenAt = &brokenAt
		target.BrokenHead = "head-1"
		target.BrokenDetail = `[{"check":"ci","app_id":0,"source":"check_run","tests":[]}]`
		target.FixSegmentID = &fixID
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("seeding broken target: %v", err)
		}
		env.seedHealthyChecks("head-2")
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		after := env.loadTarget("main")
		if after.BrokenAt != nil || after.BrokenHead != "" || after.BrokenDetail != "" || after.FixSegmentID != nil {
			t.Errorf("target after close = %+v, want breakage cleared", after)
		}
		if after.BrokenLastPassed != "head-2" {
			t.Errorf("last_passed = %q, want head-2", after.BrokenLastPassed)
		}
		if !after.Updated.Equal(tickTestBase) {
			t.Errorf("target updated = %v, want %v", after.Updated, tickTestBase)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_breakage_closed" {
			t.Fatalf("events = %+v, want one target_breakage_closed", events)
		}
		closed := events[0]
		if !closed.At.Equal(tickTestBase) || !closed.Since.Equal(brokenAt) || !closed.ClosedAt.Equal(tickTestBase) {
			t.Errorf("closed event times = at %v since %v closed %v", closed.At, closed.Since, closed.ClosedAt)
		}
		if closed.FixedBy == nil || closed.FixedBy.SegmentID != 0 || closed.FixedBy.Head != "head-2" {
			t.Errorf("fixed_by = %+v, want 0/head-2", closed.FixedBy)
		}
	})
}

// TestBreakageIncompleteChecksDoNotClose checks missing, pending or in-progress
// target check evidence leaves an existing breakage untouched.
func TestBreakageIncompleteChecksDoNotClose(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*breakageTestEnv)
	}{
		{
			name: "no required checks and no check outcomes",
			setup: func(env *breakageTestEnv) {
				env.bgh.setRequired(github.RequiredChecks{})
			},
		},
		{
			name: "required check without run or status",
			setup: func(env *breakageTestEnv) {
				env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
			},
		},
		{
			name: "required check with pending commit status",
			setup: func(env *breakageTestEnv) {
				env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
				env.bgh.setStatuses("head-2", github.CommitStatus{
					Context:   "ci",
					State:     "pending",
					CreatedAt: tickTestBase.Add(-time.Minute),
				})
			},
		},
		{
			name: "required check with in-progress check run",
			setup: func(env *breakageTestEnv) {
				env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
				env.bgh.setCheckRuns("head-2", github.CheckRun{
					ID:           31,
					Name:         "ci",
					Status:       "in_progress",
					CheckSuiteID: 77,
					HeadSHA:      "head-2",
					StartedAt:    tickTestBase.Add(-time.Minute),
				})
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env := newBreakageTestEnv(t)
			old := tickTestBase.Add(-time.Hour)
			brokenAt := tickTestBase.Add(-10 * time.Minute)
			env.seedBrokenTarget("head-2", "head-1", brokenAt, nil)
			tc.setup(env)
			if err := env.stageBreakage(context.Background()); err != nil {
				t.Fatalf("stageBreakage: %v", err)
			}
			after := env.loadTarget("main")
			if after.BrokenAt == nil || !after.BrokenAt.Equal(brokenAt) || after.BrokenHead != "head-1" {
				t.Errorf("breakage = broken_at %v head %q, want preserved", after.BrokenAt, after.BrokenHead)
			}
			if after.BrokenDetail == "" || after.BrokenLastPassed != "" || after.FixSegmentID != nil {
				t.Errorf("target = %+v, want detail preserved and no fix", after)
			}
			if !after.Updated.Equal(old) {
				t.Errorf("target updated = %v, want unchanged %v", after.Updated, old)
			}
			if events := env.events("main"); len(events) != 0 {
				t.Errorf("events = %+v, want none", events)
			}
		})
	}
}

// TestBreakageConsecutiveExternalAdvancesCloseOnce checks consecutive external
// head advances stay broken until the final head's required checks all pass,
// close exactly once, and repeated later passes do not close again.
func TestBreakageConsecutiveExternalAdvancesCloseOnce(t *testing.T) {
	env := newBreakageTestEnv(t)
	old := tickTestBase.Add(-time.Hour)
	brokenAt := tickTestBase.Add(-10 * time.Minute)
	env.seedBrokenTarget("head-1", "head-1", brokenAt, nil)

	env.setTargetHead("head-2")
	env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	env.bgh.setCheckRuns("head-2", github.CheckRun{
		ID: 41, Name: "ci", Status: "in_progress", CheckSuiteID: 77, HeadSHA: "head-2",
		StartedAt: tickTestBase.Add(-time.Minute),
	})
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage pending head-2: %v", err)
	}
	target := env.loadTarget("main")
	if target.BrokenAt == nil || !target.BrokenAt.Equal(brokenAt) || target.BrokenHead != "head-1" {
		t.Fatalf("target after pending head-2 = %+v, want breakage preserved", target)
	}
	if !target.Updated.Equal(old) {
		t.Errorf("updated after pending head-2 = %v, want unchanged %v", target.Updated, old)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events after pending head-2 = %+v, want none", events)
	}

	env.clk.Advance(5 * time.Minute)
	env.setTargetHead("head-3")
	env.seedPushFailure("head-3", "TestExternalAdvance", 930, 93)
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage failed head-3: %v", err)
	}
	target = env.loadTarget("main")
	if target.BrokenAt == nil || !target.BrokenAt.Equal(brokenAt) || target.BrokenHead != "head-1" {
		t.Fatalf("target after failed head-3 = %+v, want breakage preserved", target)
	}
	if !strings.Contains(target.BrokenDetail, "TestExternalAdvance") {
		t.Errorf("broken detail = %q, want refreshed TestExternalAdvance", target.BrokenDetail)
	}
	if !target.Updated.Equal(tickTestBase.Add(5 * time.Minute)) {
		t.Errorf("updated after failed head-3 = %v, want %v", target.Updated, tickTestBase.Add(5*time.Minute))
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events after failed head-3 = %+v, want none", events)
	}

	env.clk.Advance(5 * time.Minute)
	env.setTargetHead("head-4")
	env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	env.bgh.setStatuses("head-4", github.CommitStatus{
		Context: "ci", State: "pending", CreatedAt: tickTestBase.Add(-time.Minute),
	})
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage pending head-4: %v", err)
	}
	target = env.loadTarget("main")
	if target.BrokenAt == nil || target.BrokenHead != "head-1" {
		t.Fatalf("target after pending head-4 = %+v, want breakage preserved", target)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events after pending head-4 = %+v, want none", events)
	}

	env.clk.Advance(5 * time.Minute)
	env.setTargetHead("head-5")
	env.seedHealthyChecks("head-5")
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage healthy head-5: %v", err)
	}
	closedAt := tickTestBase.Add(15 * time.Minute)
	target = env.loadTarget("main")
	if target.BrokenAt != nil || target.BrokenHead != "" || target.BrokenDetail != "" || target.FixSegmentID != nil {
		t.Errorf("target after close = %+v, want breakage cleared", target)
	}
	if target.BrokenLastPassed != "head-5" || !target.Updated.Equal(closedAt) {
		t.Errorf("target after close = last_passed %q updated %v, want head-5 at %v", target.BrokenLastPassed, target.Updated, closedAt)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "target_breakage_closed" {
		t.Fatalf("events = %+v, want one target_breakage_closed", events)
	}
	if !events[0].Since.Equal(brokenAt) || !events[0].ClosedAt.Equal(closedAt) || !events[0].At.Equal(closedAt) {
		t.Errorf("closed event times = at %v since %v closed %v", events[0].At, events[0].Since, events[0].ClosedAt)
	}
	if events[0].FixedBy == nil || events[0].FixedBy.SegmentID != 0 || events[0].FixedBy.Head != "head-5" {
		t.Errorf("fixed_by = %+v, want 0/head-5", events[0].FixedBy)
	}

	env.clk.Advance(time.Minute)
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("repeated stageBreakage after close: %v", err)
	}
	repeated := env.loadTarget("main")
	if !repeated.Updated.Equal(closedAt) {
		t.Errorf("updated after repeated pass = %v, want unchanged %v", repeated.Updated, closedAt)
	}
	if got := env.events("main"); len(got) != 1 {
		t.Errorf("events after repeated pass = %+v, want still one closed", got)
	}

	env.setTargetHead("head-6")
	env.seedHealthyChecks("head-6")
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage healthy head-6: %v", err)
	}
	later := env.loadTarget("main")
	if later.BrokenAt != nil || later.BrokenHead != "" || later.BrokenLastPassed != "head-6" {
		t.Errorf("target after later head-6 = %+v, want healthy last_passed head-6", later)
	}
	if got := env.events("main"); len(got) != 1 || got[0].FixedBy == nil || got[0].FixedBy.Head != "head-5" {
		t.Errorf("events after later head-6 = %+v, want single head-5 closure", got)
	}
}

// TestBreakageClosureIdempotentAlreadyClosed checks an already healthy target
// whose last passed head equals the current head is left untouched on repeated passes.
func TestBreakageClosureIdempotentAlreadyClosed(t *testing.T) {
	env := newBreakageTestEnv(t)
	old := tickTestBase.Add(-time.Hour)
	env.seedBaselineTarget("main", "head-1", old)
	target := env.loadTarget("main")
	target.BrokenLastPassed = "head-1"
	if err := env.svc.store.updateTarget(env.db, target); err != nil {
		t.Fatalf("seeding passed target: %v", err)
	}
	env.seedHealthyChecks("head-1")
	for i := 0; i < 2; i++ {
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("stageBreakage call %d: %v", i+1, err)
		}
		env.clk.Advance(time.Minute)
	}
	after := env.loadTarget("main")
	if after.BrokenAt != nil || after.BrokenHead != "" || after.BrokenLastPassed != "head-1" {
		t.Errorf("target after already closed passes = %+v, want healthy head-1", after)
	}
	if !after.Updated.Equal(old) {
		t.Errorf("target updated = %v, want unchanged %v", after.Updated, old)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
}

// TestBreakageClosureDuringManualPause checks a paused broken target still
// closes when an externally advanced head passes while pause fields remain.
func TestBreakageClosureDuringManualPause(t *testing.T) {
	env := newBreakageTestEnv(t)
	brokenAt := tickTestBase.Add(-10 * time.Minute)
	env.seedBrokenTarget("head-1", "head-1", brokenAt, nil)
	if _, err := env.svc.Pause(context.Background(), PauseRequest{
		Target: "main", RequestedBy: "operator", Reason: "incident",
	}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	env.clk.Advance(time.Minute)
	env.setTargetHead("head-2")
	env.seedHealthyChecks("head-2")
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage: %v", err)
	}
	after := env.loadTarget("main")
	if after.BrokenAt != nil || after.BrokenHead != "" || after.BrokenDetail != "" || after.FixSegmentID != nil {
		t.Errorf("target after close = %+v, want breakage cleared", after)
	}
	if after.BrokenLastPassed != "head-2" {
		t.Errorf("last_passed = %q, want head-2", after.BrokenLastPassed)
	}
	if !after.Paused || after.PausedSince == nil || !after.PausedSince.Equal(tickTestBase) || after.PausedReason != "incident" {
		t.Errorf("pause state = paused %v since %v reason %q, want preserved since %v incident", after.Paused, after.PausedSince, after.PausedReason, tickTestBase)
	}
	if !after.Updated.Equal(tickTestBase.Add(time.Minute)) {
		t.Errorf("target updated = %v, want %v", after.Updated, tickTestBase.Add(time.Minute))
	}
	events := env.events("main")
	if len(events) != 2 || events[0].Type != "target_paused" || events[1].Type != "target_breakage_closed" {
		t.Fatalf("events = %+v, want target_paused then target_breakage_closed", events)
	}
	closed := events[1]
	if !closed.Since.Equal(brokenAt) || !closed.ClosedAt.Equal(tickTestBase.Add(time.Minute)) {
		t.Errorf("closed event times = since %v closed %v", closed.Since, closed.ClosedAt)
	}
	if closed.FixedBy == nil || closed.FixedBy.SegmentID != 0 || closed.FixedBy.Head != "head-2" {
		t.Errorf("fixed_by = %+v, want 0/head-2", closed.FixedBy)
	}
}

// TestBreakageExternalAdvancePreservesLandedSegment checks a landed fix keeps
// its segment id when a later external head advance passes and closes breakage.
func TestBreakageExternalAdvancePreservesLandedSegment(t *testing.T) {
	env := newBreakageTestEnv(t)
	brokenAt := tickTestBase.Add(-10 * time.Minute)
	fixID := int64(9)
	env.seedBrokenTarget("head-2", "head-1", brokenAt, func(target *targetRow) {
		target.BrokenLastPassed = "head-0"
		target.FixSegmentID = &fixID
	})
	env.clk.Advance(time.Minute)
	env.setTargetHead("head-3")
	env.seedHealthyChecks("head-3")
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage: %v", err)
	}
	after := env.loadTarget("main")
	if after.BrokenAt != nil || after.BrokenHead != "" || after.BrokenDetail != "" || after.FixSegmentID != nil {
		t.Errorf("target after close = %+v, want breakage cleared", after)
	}
	if after.BrokenLastPassed != "head-3" {
		t.Errorf("last_passed = %q, want head-3", after.BrokenLastPassed)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "target_breakage_closed" {
		t.Fatalf("events = %+v, want one target_breakage_closed", events)
	}
	if events[0].FixedBy == nil || events[0].FixedBy.SegmentID != fixID || events[0].FixedBy.Head != "head-3" {
		t.Errorf("fixed_by = %+v, want %d/head-3", events[0].FixedBy, fixID)
	}
}

// TestBreakageEmptyBrokenHeadDoesNotClose checks a broken target with an empty
// broken_head never closes on a passing advanced head.
func TestBreakageEmptyBrokenHeadDoesNotClose(t *testing.T) {
	env := newBreakageTestEnv(t)
	old := tickTestBase.Add(-time.Hour)
	brokenAt := tickTestBase.Add(-10 * time.Minute)
	env.seedBrokenTarget("head-2", "", brokenAt, nil)
	env.seedHealthyChecks("head-2")
	if err := env.stageBreakage(context.Background()); err != nil {
		t.Fatalf("stageBreakage: %v", err)
	}
	after := env.loadTarget("main")
	if after.BrokenAt == nil || !after.BrokenAt.Equal(brokenAt) || after.BrokenHead != "" {
		t.Errorf("breakage = broken_at %v head %q, want preserved empty broken_head", after.BrokenAt, after.BrokenHead)
	}
	if after.BrokenDetail == "" || after.BrokenLastPassed != "" || after.FixSegmentID != nil {
		t.Errorf("target = %+v, want detail preserved and no fix", after)
	}
	if !after.Updated.Equal(old) {
		t.Errorf("target updated = %v, want unchanged %v", after.Updated, old)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
}

// TestBreakageGitHubErrors checks target check error classification: transient
// GitHub failures defer to the next tick while other kinds map to problems.
func TestBreakageGitHubErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   apperr.Code
	}{
		{name: "auth", err: &github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"}, wantStatus: 502, wantCode: errorCodeAuthError},
		{name: "rate limited", err: &github.Error{Kind: github.RateLimited, Status: 429, Message: "API rate limit exceeded", RetryAfter: 2 * time.Second}, wantStatus: 503, wantCode: errorCodeRateLimited},
		{name: "conflict", err: &github.Error{Kind: github.Conflict, Status: 409, Message: "conflict"}, wantStatus: 409, wantCode: errorCodeConflict},
		{name: "not found", err: &github.Error{Kind: github.NotFound, Status: 404, Message: "missing"}, wantStatus: 404, wantCode: errorCodeNotFound},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env := newBreakageTestEnv(t)
			env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
			env.bgh.setRequiredErr(tc.err)
			err := env.stageBreakage(context.Background())
			if err == nil {
				t.Fatalf("stageBreakage error = nil, want %s", tc.wantCode)
			}
			tickTestRequireProblem(t, err, tc.wantStatus, tc.wantCode)
			if events := env.events("main"); len(events) != 0 {
				t.Errorf("events = %+v, want none", events)
			}
		})
	}

	t.Run("transient github error defers", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "head-1", old)
		var logs bytes.Buffer
		env.svc.logger = slog.New(slog.NewTextHandler(&logs, nil))
		env.bgh.setRequiredErr(&github.Error{Kind: github.GitHub, Status: 503, Message: "unavailable"})
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Fatalf("transient stageBreakage = %v, want nil", err)
		}
		if !strings.Contains(logs.String(), "train target checks failed; retrying next tick") {
			t.Errorf("log = %q, want retry warning", logs.String())
		}
		if target := env.loadTarget("main"); target.BrokenAt != nil || !target.Updated.Equal(old) {
			t.Errorf("target = %+v, want unchanged", target)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("check run read error maps to problem", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
		env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
		env.bgh.setCheckRunsErr(&github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		err := env.stageBreakage(context.Background())
		if err == nil {
			t.Fatal("stageBreakage error = nil, want auth problem")
		}
		tickTestRequireProblem(t, err, 502, errorCodeAuthError)
	})

	t.Run("handleTargetCheckError classification", func(t *testing.T) {
		svc := &Service{logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
		actor := &targetActor{target: "main"}
		if err := handleTargetCheckError(context.Background(), svc, actor, nil); err != nil {
			t.Errorf("nil error = %v, want nil", err)
		}
		generic := errors.New("boom")
		if got := handleTargetCheckError(context.Background(), svc, actor, generic); !errors.Is(got, generic) {
			t.Errorf("generic error = %v, want identity", got)
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if got := handleTargetCheckError(canceled, svc, actor, generic); !errors.Is(got, generic) {
			t.Errorf("canceled ctx error = %v, want original", got)
		}
		transient := &github.Error{Kind: github.GitHub, Status: 503}
		if got := handleTargetCheckError(context.Background(), svc, actor, transient); got != nil {
			t.Errorf("transient error = %v, want nil", got)
		}
		auth := &github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"}
		got := handleTargetCheckError(context.Background(), svc, actor, auth)
		tickTestRequireProblem(t, got, 502, errorCodeAuthError)
	})
}

// TestBreakageNilGuardsAndProjectScope checks disabled paths and verifies two
// projects sharing a database only mutate their own target rows and events.
func TestBreakageNilGuardsAndProjectScope(t *testing.T) {
	t.Run("nil and disabled guards", func(t *testing.T) {
		if err := stageBreakage(context.Background(), nil, nil); err != nil {
			t.Errorf("nil service = %v, want nil", err)
		}
		env := newBreakageTestEnv(t)
		if err := stageBreakage(context.Background(), env.svc, nil); err != nil {
			t.Errorf("nil actor = %v, want nil", err)
		}
		if err := stageBreakage(context.Background(), env.svc, &targetActor{target: "missing", repo: env.repo}); err != nil {
			t.Errorf("missing target = %v, want nil", err)
		}
		invalidAt := tickTestBase.Add(-time.Minute)
		env.seedTarget("main", "head-1", "head-1", "head-1", nil, &invalidAt)
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Errorf("invalid target = %v, want nil", err)
		}
		if calls := env.bgh.requiredSnapshot(); len(calls) != 0 {
			t.Errorf("RequiredChecks calls for invalid target = %v, want none", calls)
		}
	})

	t.Run("missing head or client skips checks", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		env.seedTarget("main", "", "", "", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		if err := env.stageBreakage(context.Background()); err != nil {
			t.Errorf("headless target = %v, want nil", err)
		}
		if calls := env.bgh.requiredSnapshot(); len(calls) != 0 {
			t.Errorf("RequiredChecks calls without head = %v, want none", calls)
		}
		env2 := newBreakageTestEnv(t)
		env2.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
		env2.svc.githubClient = nil
		env2.svc.githubFactory = nil
		if err := env2.stageBreakage(context.Background()); err != nil {
			t.Errorf("missing client = %v, want nil", err)
		}
	})

	t.Run("projects stay isolated", func(t *testing.T) {
		db := newStoreTestDB(t)
		projectA := external.Project{ID: 7, Name: "acme/a", Target: "main"}
		projectB := external.Project{ID: 8, Name: "acme/b", Target: "main"}
		envA := newTickTestEnvWithProject(t, db, projectA)
		envB := newTickTestEnvWithProject(t, db, projectB)
		bghA := newBreakageTestGitHub(envA.gh)
		bghB := newBreakageTestGitHub(envB.gh)
		envA.svc.githubClient = bghA
		envB.svc.githubClient = bghB
		old := tickTestBase.Add(-time.Hour)
		envA.seedBaselineTarget("main", "head-a", old)
		envB.seedBaselineTarget("main", "head-b", old)
		bghA.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
		bghA.setCheckRuns("head-a", github.CheckRun{
			ID: 21, Name: "ci", Status: "completed", Conclusion: "failure", CheckSuiteID: 77, HeadSHA: "head-a",
		})
		bghB.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
		bghB.setCheckRuns("head-b", github.CheckRun{
			ID: 22, Name: "ci", Status: "completed", Conclusion: "success", CheckSuiteID: 77, HeadSHA: "head-b",
		})

		actorA, err := envA.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensureActor project A: %v", err)
		}
		if err := stageBreakage(context.Background(), envA.svc, actorA); err != nil {
			t.Fatalf("stageBreakage project A: %v", err)
		}
		targetA := envA.loadTarget("main")
		if targetA.BrokenAt == nil || targetA.BrokenHead != "head-a" {
			t.Errorf("project A target = %+v, want broken at head-a", targetA)
		}
		targetB := envB.loadTarget("main")
		if targetB.BrokenAt != nil || targetB.BrokenLastPassed != "" {
			t.Errorf("project B target = %+v, want untouched", targetB)
		}
		if events := envA.events("main"); len(events) != 1 || events[0].Type != "target_breakage_opened" {
			t.Errorf("project A events = %+v, want one opened", events)
		}
		if events := envB.events("main"); len(events) != 0 {
			t.Errorf("project B events = %+v, want none", events)
		}
	})
}

// TestBreakageStageLandAndBreakage checks landing runs before breakage, both
// outcomes commit and join errors, and cancellation skips breakage checks.
func TestBreakageStageLandAndBreakage(t *testing.T) {
	t.Run("nil guards", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		if err := stageLandAndBreakage(context.Background(), nil, nil, nil, nil, nil); err != nil {
			t.Errorf("nil service = %v, want nil", err)
		}
		if err := stageLandAndBreakage(context.Background(), env.svc, nil, nil, nil, &tickState{}); err != nil {
			t.Errorf("nil actor = %v, want nil", err)
		}
		if err := stageLandAndBreakage(context.Background(), env.svc, nil, nil, env.ensureActor("main"), nil); err != nil {
			t.Errorf("nil state = %v, want nil", err)
		}
	})

	t.Run("landing runs before breakage and both commit", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "base-0", old)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.seedPushFailure("head-1", "TestLanding", 910, 91)
		env.bgh.setUpdateFn(func(context.Context, string, string) error {
			env.bgh.record("update")
			return nil
		})
		actor := env.ensureActor("main")
		st := &tickState{Target: env.loadTarget("main"), Open: []segmentRow{seg}, At: tickTestBase, ObservedAt: tickTestBase}
		if err := stageLandAndBreakage(context.Background(), env.svc, nil, nil, actor, st); err != nil {
			t.Fatalf("stageLandAndBreakage: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" {
			t.Errorf("segment state = %q, want landed", got.State)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "head-1" || target.BrokenAt == nil || target.BrokenHead != "head-1" {
			t.Errorf("target after land+breakage = %+v, want head-1 broken", target)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_landed" || events[1].Type != "target_breakage_opened" {
			t.Fatalf("events = %+v, want segment_landed then target_breakage_opened", events)
		}
		if log := env.bgh.eventSnapshot(); len(log) < 2 || log[0] != "update" || !strings.HasPrefix(log[1], "required:") {
			t.Errorf("backend call order = %v, want update before required checks", log)
		}
	})

	t.Run("landing and breakage errors join", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		old := tickTestBase.Add(-time.Hour)
		env.seedBaselineTarget("main", "base-0", old)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.bgh.setUpdateErr(&github.Error{Kind: github.BranchProtected, Status: 403, Message: "protected"})
		env.bgh.setRequiredErr(&github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})
		actor := env.ensureActor("main")
		st := &tickState{Target: env.loadTarget("main"), Open: []segmentRow{seg}, At: tickTestBase, ObservedAt: tickTestBase}
		err := stageLandAndBreakage(context.Background(), env.svc, nil, nil, actor, st)
		if err == nil {
			t.Fatal("stageLandAndBreakage error = nil, want joined errors")
		}
		if !strings.Contains(err.Error(), "protected") || !strings.Contains(err.Error(), "bad credentials") {
			t.Errorf("joined error = %v, want both landing and breakage errors", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" {
			t.Errorf("segment state = %q, want passed", got.State)
		}
		if target := env.loadTarget("main"); target.BrokenAt != nil || target.TargetHead != "base-0" {
			t.Errorf("target = %+v, want unchanged base-0 healthy", target)
		}
		if updates := env.bgh.updateAttempts(); len(updates) != 1 {
			t.Errorf("UpdateRef attempts = %+v, want one", updates)
		}
		if calls := env.bgh.requiredSnapshot(); len(calls) != 1 {
			t.Errorf("RequiredChecks calls = %v, want one", calls)
		}
	})

	t.Run("canceled context skips breakage checks", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		actor := env.ensureActor("main")
		st := &tickState{Target: env.loadTarget("main"), At: tickTestBase, ObservedAt: tickTestBase}
		err := stageLandAndBreakage(ctx, env.svc, nil, nil, actor, st)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stageLandAndBreakage canceled = %v, want context.Canceled", err)
		}
		if calls := env.bgh.requiredSnapshot(); len(calls) != 0 {
			t.Errorf("RequiredChecks calls = %v, want none after cancel", calls)
		}
	})
}
