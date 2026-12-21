package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const ciHangTimeout = 5 * time.Second

type ciPair struct {
	t    *testing.T
	db   *gorm.DB
	envA *lcEnv
	envB *lcEnv
}

func newCIPair(t *testing.T) *ciPair {
	t.Helper()
	db := newStoreTestDB(t)
	envA := newLCEnvWith(t, 41, nil, db)
	envB := newLCEnvWith(t, 42, nil, db)
	return &ciPair{t: t, db: db, envA: envA, envB: envB}
}

func ciCheckRunRows(t *testing.T, db *gorm.DB, repo string) []checkRunRow {
	t.Helper()
	var rows []checkRunRow
	if err := db.Table("train_check_runs").Where("repo = ?", repo).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("listing check runs for %s: %v", repo, err)
	}
	return rows
}

func ciRawEventRows(t *testing.T, db *gorm.DB, repo string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").Where("repo = ?", repo).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("listing events for %s: %v", repo, err)
	}
	return rows
}

func ciRegisteredHandler(t *testing.T, act *lcActionRuntime, kind string) actionHandler {
	t.Helper()
	act.mu.Lock()
	defer act.mu.Unlock()
	handler := act.handlers[kind]
	if handler == nil {
		t.Fatalf("%s handler was not registered", kind)
	}
	return handler
}

type ciGitHub struct {
	*lcGitHub
	mu         sync.Mutex
	rerunCalls []int64
	rerunRunID int64
}

func (g *ciGitHub) RerunFailedJobs(_ context.Context, runID int64) (github.Rerun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rerunCalls = append(g.rerunCalls, runID)
	if g.rerunRunID > 0 {
		return github.Rerun{RunID: g.rerunRunID}, nil
	}
	return github.Rerun{RunID: runID}, nil
}

func (g *ciGitHub) rerunSnapshot() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.rerunCalls...)
}

func ciWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(ciHangTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func ciSettledGoroutines(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(ciHangTimeout)
	last := runtime.NumGoroutine()
	stable := 0
	for {
		runtime.Gosched()
		count := runtime.NumGoroutine()
		if count == last {
			stable++
		} else {
			stable = 0
			last = count
		}
		if stable >= 3 {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine count did not settle, last = %d", last)
			return last
		}
		time.Sleep(time.Millisecond)
	}
}

func ciWaitGoroutinesAtMost(t *testing.T, max int, what string) {
	t.Helper()
	deadline := time.Now().Add(ciHangTimeout)
	for {
		if count := runtime.NumGoroutine(); count <= max {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: goroutines = %d, want <= %d", what, runtime.NumGoroutine(), max)
			return
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}

func ciSegmentFromTickState(st *tickState, id int64) (segmentRow, bool) {
	if st == nil {
		return segmentRow{}, false
	}
	for _, seg := range st.Open {
		if seg.ID == id {
			return seg, true
		}
	}
	return segmentRow{}, false
}

func ciMarshalIntent(t *testing.T, intent actionIntent) string {
	t.Helper()
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("marshal action intent: %v", err)
	}
	return string(raw)
}

// TestCheckIsolationLifecyclePollScheduleAndRows checks that two Services
// with the same target, branch and check names keep check runs, runs, events,
// schedule admissions and actions project-scoped.
func TestCheckIsolationLifecyclePollScheduleAndRows(t *testing.T) {
	pair := newCIPair(t)
	envA, envB := pair.envA, pair.envB
	envA.seedTarget(nil)
	envB.seedTarget(nil)

	branch := "train/main/shared-check"
	head := "head-shared-check"
	pr := 101
	segA := envA.seedSegment(branch, head, "segment", checkStateChecking, &pr, nil)
	segB := envB.seedSegment(branch, head, "segment", checkStateChecking, &pr, nil)
	started := envA.now.Add(-2 * time.Minute)
	ended := envA.now.Add(-time.Minute)
	for _, env := range []*lcEnv{envA, envB} {
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	}
	envA.gh.setCheckRuns(head, github.CheckRun{
		ID: 1001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 1101, HeadSHA: head, StartedAt: started, CompletedAt: ended,
	})
	runA := lcSuccessfulRun(segA, pr, started, ended)
	runA.ID = 9001
	runA.CheckSuiteID = 1101
	envA.gh.setWorkflowRuns(head, runA)
	envA.gh.setJobs(runA.ID, github.Job{ID: 101, RunID: runA.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})
	envB.gh.setCheckRuns(head, github.CheckRun{
		ID: 1002, Name: "unit", AppID: 1, Status: "in_progress",
		CheckSuiteID: 1102, HeadSHA: head, StartedAt: started,
	})
	runB := github.WorkflowRun{
		ID: 9002, Name: "ci", Event: "pull_request", Status: "in_progress",
		HeadSHA: head, CheckSuiteID: 1102, RunAttempt: 1, StartedAt: started,
		URL: "https://example.test/runs/9002", PullRequests: []int{pr},
	}
	envB.gh.setWorkflowRuns(head, runB)
	envB.gh.setJobs(runB.ID, github.Job{ID: 102, RunID: runB.ID, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}})

	if err := envA.pollChecks(); err != nil {
		t.Fatalf("envA pollChecks: %v", err)
	}
	if got := envA.segment(segA.ID); got.State != checkStatePassed {
		t.Fatalf("envA segment state = %q, want passed", got.State)
	}
	if got := envB.segment(segB.ID); got.State != checkStateChecking {
		t.Fatalf("envB segment state after envA poll = %q, want checking", got.State)
	}
	rowsA := ciCheckRunRows(t, pair.db, envA.repo)
	rowsB := ciCheckRunRows(t, pair.db, envB.repo)
	if len(rowsA) != 1 || rowsA[0].CheckRunID != 1001 || rowsA[0].State != "completed" || rowsA[0].Conclusion != "success" {
		t.Fatalf("envA check run rows = %+v, want check 1001 completed success", rowsA)
	}
	if len(rowsB) != 0 {
		t.Fatalf("envB check run rows after envA poll = %+v, want none", rowsB)
	}
	if _, found, err := envA.st.checkRunByID(pair.db, envA.repo, 1002); err != nil || found {
		t.Fatalf("envA lookup of envB check run = found:%v err=%v, want false nil", found, err)
	}
	if _, found, err := envB.st.checkRunByID(pair.db, envB.repo, 1001); err != nil || found {
		t.Fatalf("envB lookup of envA check run = found:%v err=%v, want false nil", found, err)
	}
	if _, found, err := envA.st.segmentByID(pair.db, envA.repo, segB.ID); err != nil || found {
		t.Fatalf("envA lookup of envB segment = found:%v err=%v, want false nil", found, err)
	}
	if _, found, err := envB.st.segmentByID(pair.db, envB.repo, segA.ID); err != nil || found {
		t.Fatalf("envB lookup of envA segment = found:%v err=%v, want false nil", found, err)
	}
	if runs := envA.runs(segA.ID); len(runs) != 1 || runs[0].Repo != envA.repo || runs[0].GitHubRunID != runA.ID {
		t.Fatalf("envA runs = %+v, want one run for project A", runs)
	}
	if runs := envB.runs(segB.ID); len(runs) != 0 {
		t.Fatalf("envB runs after envA poll = %+v, want none", runs)
	}
	if runs, err := envA.st.runsForSegment(pair.db, envA.repo, segB.ID); err != nil || len(runs) != 0 {
		t.Fatalf("envA query of envB segment runs = %+v err=%v, want none", runs, err)
	}
	if runs, err := envB.st.runsForSegment(pair.db, envB.repo, segA.ID); err != nil || len(runs) != 0 {
		t.Fatalf("envB query of envA segment runs = %+v err=%v, want none", runs, err)
	}

	eventsA := envA.events()
	if got, want := lcEventTypes(eventsA), []string{"run_started", "run_finished", "segment_passed"}; !slices.Equal(got, want) {
		t.Fatalf("envA event types = %v, want %v", got, want)
	}
	for _, ev := range eventsA {
		if ev.Target != envA.target || ev.SegmentID != segA.ID {
			t.Fatalf("envA event = %+v, want target %s segment %d", ev, envA.target, segA.ID)
		}
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("envB events after envA poll = %+v, want none", events)
	}
	rawEventsA := ciRawEventRows(t, pair.db, envA.repo)
	if len(rawEventsA) != len(eventsA) {
		t.Fatalf("envA raw event rows = %d, want %d", len(rawEventsA), len(eventsA))
	}
	for _, row := range rawEventsA {
		if row.Repo != envA.repo || row.Target != envA.target {
			t.Fatalf("envA raw event row = %+v, want repo %s target %s", row, envA.repo, envA.target)
		}
	}
	if rawEventsB := ciRawEventRows(t, pair.db, envB.repo); len(rawEventsB) != 0 {
		t.Fatalf("envB raw event rows after envA poll = %+v, want none", rawEventsB)
	}

	if err := envB.pollChecks(); err != nil {
		t.Fatalf("envB pollChecks: %v", err)
	}
	if got := envB.segment(segB.ID); got.State != checkStateChecking {
		t.Fatalf("envB segment after own poll = %q, want checking", got.State)
	}
	if got := envA.segment(segA.ID); got.State != checkStatePassed {
		t.Fatalf("envA segment after envB poll = %q, want passed", got.State)
	}
	if got, want := lcEventTypes(envB.events()), []string{"run_started"}; !slices.Equal(got, want) {
		t.Fatalf("envB event types after own poll = %v, want %v", got, want)
	}
	if events := envA.events(); len(events) != len(eventsA) {
		t.Fatalf("envA events changed after envB poll: %d, want %d", len(events), len(eventsA))
	}
	rowsB = ciCheckRunRows(t, pair.db, envB.repo)
	if len(rowsB) != 1 || rowsB[0].CheckRunID != 1002 || rowsB[0].State != "in_progress" {
		t.Fatalf("envB check run rows = %+v, want in-progress check 1002", rowsB)
	}
	if rowsA = ciCheckRunRows(t, pair.db, envA.repo); len(rowsA) != 1 || rowsA[0].CheckRunID != 1001 {
		t.Fatalf("envA check run rows changed after envB poll = %+v", rowsA)
	}

	schedBranch := "train/main/shared-schedule"
	schedHead := "head-shared-schedule"
	segA2 := envA.seedSegment(schedBranch, schedHead, "segment", "accepted", nil, nil)
	segB2 := envB.seedSegment(schedBranch, schedHead, "segment", "accepted", nil, nil)
	envA.arb.admissions = []admission{{Target: envA.target, SegmentID: int(segA2.ID), Granted: true}}
	envB.arb.admissions = []admission{{Target: envB.target, SegmentID: int(segB2.ID), Granted: true}}
	if err := envA.schedule(); err != nil {
		t.Fatalf("envA schedule: %v", err)
	}
	if got := envA.segment(segA2.ID); got.State != checkStateChecking {
		t.Fatalf("envA scheduled segment state = %q, want checking", got.State)
	}
	if got := envB.segment(segB2.ID); got.State != "accepted" {
		t.Fatalf("envB accepted segment state after envA schedule = %q, want accepted", got.State)
	}
	submittedA := envA.arb.submittedSnapshot()
	if len(submittedA) != 1 || submittedA[0].Target != envA.target || submittedA[0].SegmentID != int(segA2.ID) || submittedA[0].Kind != "segment" {
		t.Fatalf("envA submitted candidates = %+v, want only segment %d", submittedA, segA2.ID)
	}
	if submittedB := envB.arb.submittedSnapshot(); len(submittedB) != 0 {
		t.Fatalf("envB submitted candidates after envA schedule = %+v, want none", submittedB)
	}
	enqueuedA := envA.act.enqueuedSnapshot()
	if len(enqueuedA) != 1 || enqueuedA[0].repo != envA.repo ||
		enqueuedA[0].intent.Kind != actionKindCreateCheckRequest || enqueuedA[0].intent.Target != envA.target ||
		enqueuedA[0].intent.SegmentID != segA2.ID || enqueuedA[0].intent.Branch != segA2.Branch ||
		enqueuedA[0].intent.Base != segA2.Base || enqueuedA[0].intent.Head != segA2.Head ||
		enqueuedA[0].intent.Title != checkRequestTitle(segA2) || enqueuedA[0].intent.Body != checkRequestBody(segA2) {
		t.Fatalf("envA enqueued actions = %+v, want one create_check_request for %d", enqueuedA, segA2.ID)
	}
	if got := envA.act.kickCount(); got != 1 {
		t.Fatalf("envA action kicks = %d, want 1", got)
	}
	if enqueued := envB.act.enqueuedSnapshot(); len(enqueued) != 0 {
		t.Fatalf("envB enqueued actions after envA schedule = %+v, want none", enqueued)
	}
	if got := envB.act.kickCount(); got != 0 {
		t.Fatalf("envB action kicks after envA schedule = %d, want 0", got)
	}
	actionsA := envA.actions()
	if len(actionsA) != 1 || actionsA[0].Repo != envA.repo || actionsA[0].Kind != actionKindCreateCheckRequest {
		t.Fatalf("envA action rows = %+v, want one create_check_request in project A", actionsA)
	}
	if actionsB := envB.actions(); len(actionsB) != 0 {
		t.Fatalf("envB action rows after envA schedule = %+v, want none", actionsB)
	}

	if err := envB.schedule(); err != nil {
		t.Fatalf("envB schedule: %v", err)
	}
	if got := envB.segment(segB2.ID); got.State != checkStateChecking {
		t.Fatalf("envB scheduled segment state = %q, want checking", got.State)
	}
	submittedB := envB.arb.submittedSnapshot()
	if len(submittedB) != 1 || submittedB[0].Target != envB.target || submittedB[0].SegmentID != int(segB2.ID) {
		t.Fatalf("envB submitted candidates = %+v, want only segment %d", submittedB, segB2.ID)
	}
	enqueuedB := envB.act.enqueuedSnapshot()
	if len(enqueuedB) != 1 || enqueuedB[0].repo != envB.repo || enqueuedB[0].intent.SegmentID != segB2.ID {
		t.Fatalf("envB enqueued actions = %+v, want one action for segment %d in project B", enqueuedB, segB2.ID)
	}
	actionsA = envA.actions()
	if len(actionsA) != 1 || actionsA[0].Repo != envA.repo {
		t.Fatalf("envA action rows changed after envB schedule = %+v", actionsA)
	}
	actionsB := envB.actions()
	if len(actionsB) != 1 || actionsB[0].Repo != envB.repo || actionsB[0].Kind != actionKindCreateCheckRequest {
		t.Fatalf("envB action rows = %+v, want one create_check_request in project B", actionsB)
	}
}

// TestCheckIsolationEvaluationRerunAndHelpers checks evaluation, failed-run
// lookups, check-request handling and rerun handling against two projects.
func TestCheckIsolationEvaluationRerunAndHelpers(t *testing.T) {
	t.Run("evaluation reads only the supplied project client", func(t *testing.T) {
		ghA := newLCGitHub()
		ghB := newLCGitHub()
		sha := "sha-eval-shared"
		branch := "train/main/eval-shared"
		pr := 101
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 1}}}
		started := lcBaseTime.Add(-2 * time.Minute)
		ended := lcBaseTime.Add(-time.Minute)

		ghA.setCheckRuns(sha, github.CheckRun{
			ID: 1201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
			CheckSuiteID: 1301, HeadSHA: sha, StartedAt: started, CompletedAt: ended,
		})
		runA := github.WorkflowRun{
			ID: 9101, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: sha, CheckSuiteID: 1301, RunAttempt: 1, StartedAt: started, UpdatedAt: ended,
			URL: "https://example.test/runs/9101", PullRequests: []int{pr},
		}
		ghA.setWorkflowRuns(sha, runA)
		ghA.setJobs(runA.ID, github.Job{ID: 121, RunID: runA.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})

		ghB.setCheckRuns(sha, github.CheckRun{
			ID: 1202, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 1302, HeadSHA: sha, StartedAt: started, CompletedAt: ended,
		})
		runB := github.WorkflowRun{
			ID: 9102, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: sha, CheckSuiteID: 1302, RunAttempt: 1, StartedAt: started, UpdatedAt: ended,
			URL: "https://example.test/runs/9102", PullRequests: []int{pr},
		}
		ghB.setWorkflowRuns(sha, runB)
		ghB.setJobs(runB.ID, github.Job{ID: 122, RunID: runB.ID, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}})

		evalA, err := evaluateSegmentChecks(context.Background(), ghA, required, sha, pr, branch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks A: %v", err)
		}
		evalB, err := evaluateSegmentChecks(context.Background(), ghB, required, sha, pr, branch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks B: %v", err)
		}
		if evalA.State != checkStatePassed || len(evalA.Failures) != 0 || evalA.PendingCount != 0 {
			t.Fatalf("evalA = %+v, want passed with no failures", evalA)
		}
		if len(evalA.Runs) != 1 || evalA.Runs[0].Run.ID != runA.ID || len(evalA.CheckRuns) != 1 || evalA.CheckRuns[0].ID != 1201 {
			t.Fatalf("evalA observations = %+v checkRuns=%+v, want project A run 9101", evalA.Runs, evalA.CheckRuns)
		}
		if evalB.State != checkStateFailed || len(evalB.Failures) != 1 || evalB.Failures[0].CheckName != "unit" || evalB.Failures[0].WorkflowRunID != runB.ID || evalB.Failures[0].CheckRunID != 1202 {
			t.Fatalf("evalB = %+v, want failed run 9102 for unit", evalB)
		}
		if len(evalB.Runs) != 1 || evalB.Runs[0].Run.ID != runB.ID || len(evalB.CheckRuns) != 1 || evalB.CheckRuns[0].ID != 1202 {
			t.Fatalf("evalB observations = %+v checkRuns=%+v, want project B run 9102", evalB.Runs, evalB.CheckRuns)
		}
	})

	t.Run("failed runs and demand are scoped by repo", func(t *testing.T) {
		pair := newCIPair(t)
		envA, envB := pair.envA, pair.envB
		envA.seedTarget(nil)
		envB.seedTarget(nil)
		segA := envA.seedSegment("train/main/helpers-shared", "head-helpers", "segment", checkStateFailed, nil, nil)
		segB := envB.seedSegment("train/main/helpers-shared", "head-helpers", "segment", checkStateFailed, nil, nil)
		runA := runRow{
			Repo: envA.repo, SegmentID: segA.ID, GitHubRunID: 501, RunAttempt: 2,
			Verdict: "failed", DemandJSON: `{"hosted":2}`,
		}
		runB := runRow{
			Repo: envB.repo, SegmentID: segB.ID, GitHubRunID: 601, RunAttempt: 1,
			Verdict: "failed", DemandJSON: `{"self-hosted-a":1}`,
		}
		if err := envA.st.insertRun(pair.db, &runA); err != nil {
			t.Fatalf("insert run A: %v", err)
		}
		if err := envB.st.insertRun(pair.db, &runB); err != nil {
			t.Fatalf("insert run B: %v", err)
		}
		if err := envA.st.insertFailure(pair.db, envA.repo, segA.ID, failureRow{
			RunID: &runA.ID, Source: "check_run", CheckName: "unit", Conclusion: "failure",
		}, "[]", 0); err != nil {
			t.Fatalf("insert failure A: %v", err)
		}
		if err := envB.st.insertFailure(pair.db, envB.repo, segB.ID, failureRow{
			RunID: &runB.ID, Source: "check_run", CheckName: "unit", Conclusion: "failure",
		}, "[]", 0); err != nil {
			t.Fatalf("insert failure B: %v", err)
		}

		gotA, err := failedRunsForSegment(envA.st, pair.db, envA.repo, segA.ID)
		if err != nil || !slices.Equal(gotA, []failedRunRequest{{RunID: 501, PreviousAttempt: 2}}) {
			t.Fatalf("failedRunsForSegment A = %+v err=%v, want run 501 attempt 2", gotA, err)
		}
		gotB, err := failedRunsForSegment(envB.st, pair.db, envB.repo, segB.ID)
		if err != nil || !slices.Equal(gotB, []failedRunRequest{{RunID: 601, PreviousAttempt: 1}}) {
			t.Fatalf("failedRunsForSegment B = %+v err=%v, want run 601 attempt 1", gotB, err)
		}
		if got, err := failedRunsForSegment(envA.st, pair.db, envA.repo, segB.ID); err != nil || len(got) != 0 {
			t.Fatalf("failedRunsForSegment cross A/B = %+v err=%v, want none", got, err)
		}
		if got := latestSegmentDemand(envA.st, pair.db, envA.repo, segA.ID); len(got) != 1 || got["hosted"] != 2 {
			t.Fatalf("latestSegmentDemand A = %+v, want hosted:2", got)
		}
		if got := latestSegmentDemand(envB.st, pair.db, envB.repo, segB.ID); len(got) != 1 || got["self-hosted-a"] != 1 {
			t.Fatalf("latestSegmentDemand B = %+v, want self-hosted-a:1", got)
		}
		if got := latestSegmentDemand(envA.st, pair.db, envA.repo, segB.ID); len(got) != 0 {
			t.Fatalf("latestSegmentDemand cross = %+v, want none", got)
		}
	})

	t.Run("create and rerun handlers stay on their project", func(t *testing.T) {
		pair := newCIPair(t)
		envA, envB := pair.envA, pair.envB
		envA.seedTarget(nil)
		envB.seedTarget(nil)
		branch := "train/main/handler-shared"
		head := "head-handler-shared"
		segA := envA.seedSegment(branch, head, "segment", checkStateChecking, nil, nil)
		segB := envB.seedSegment(branch, head, "segment", checkStateChecking, nil, nil)
		ghA := &ciGitHub{lcGitHub: envA.gh, rerunRunID: 7001}
		ghB := &ciGitHub{lcGitHub: envB.gh, rerunRunID: 7002}
		envA.svc.githubClient = ghA
		envB.svc.githubClient = ghB

		intentA := actionIntent{
			Kind: actionKindCreateCheckRequest, Target: envA.target, SegmentID: segA.ID,
			Branch: segA.Branch, Base: segA.Base, Head: segA.Head,
			Title: checkRequestTitle(segA), Body: checkRequestBody(segA),
		}
		rowA := actionRow{
			ID: 71, Repo: envA.repo, Target: envA.target, Kind: actionKindCreateCheckRequest,
			Intent: ciMarshalIntent(t, intentA), Status: string(actionPending), Created: envA.now,
		}
		res, out, err := createCheckRequestHandler(envA.svc, envA.arb)(context.Background(), nil, rowA)
		if err != nil || out != actionDone || res.Number != 101 || res.HeadSHA != head {
			t.Fatalf("create handler A = (%+v, %q, %v), want number 101 done", res, out, err)
		}
		callsA, requestsA := envA.gh.ensureSnapshot()
		callsB, requestsB := envB.gh.ensureSnapshot()
		if callsA != 1 || len(requestsA) != 1 || requestsA[0].HeadBranch != branch || requestsA[0].HeadSHA != head || requestsA[0].BaseBranch != envA.target {
			t.Fatalf("envA EnsureCheckRequest = calls:%d requests:%+v, want one project request", callsA, requestsA)
		}
		if callsB != 0 || len(requestsB) != 0 {
			t.Fatalf("envB EnsureCheckRequest = calls:%d requests:%+v, want none", callsB, requestsB)
		}
		if got := envA.segment(segA.ID); got.CheckPR == nil || *got.CheckPR != 101 {
			t.Fatalf("envA segment after create = %+v, want check PR 101", got)
		}
		if got := envB.segment(segB.ID); got.CheckPR != nil {
			t.Fatalf("envB segment after envA create = %+v, want no check PR", got)
		}

		intentB := actionIntent{
			Kind: actionKindCreateCheckRequest, Target: envB.target, SegmentID: segB.ID,
			Branch: segB.Branch, Base: segB.Base, Head: segB.Head,
			Title: checkRequestTitle(segB), Body: checkRequestBody(segB),
		}
		crossRow := actionRow{
			ID: 72, Repo: envB.repo, Target: envB.target, Kind: actionKindCreateCheckRequest,
			Intent: ciMarshalIntent(t, intentB), Status: string(actionPending), Created: envB.now,
		}
		res, out, err = createCheckRequestHandler(envA.svc, envA.arb)(context.Background(), nil, crossRow)
		if err != nil || out != actionDone || res != (actionResult{}) {
			t.Fatalf("cross-project create handler = (%+v, %q, %v), want empty done", res, out, err)
		}
		if callsA, _ = envA.gh.ensureSnapshot(); callsA != 1 {
			t.Fatalf("envA EnsureCheckRequest after cross row = %d, want 1", callsA)
		}
		if callsB, _ = envB.gh.ensureSnapshot(); callsB != 0 {
			t.Fatalf("envB EnsureCheckRequest after cross row = %d, want 0", callsB)
		}
		if got := envB.segment(segB.ID); got.CheckPR != nil {
			t.Fatalf("envB segment changed by cross-project create = %+v, want no check PR", got)
		}

		registerRerunFailedJobsHandler(envA.svc, envA.act)
		registerRerunFailedJobsHandler(envB.svc, envB.act)
		rerunA := ciRegisteredHandler(t, envA.act, actionKindRerunFailedJobs)
		rerunB := ciRegisteredHandler(t, envB.act, actionKindRerunFailedJobs)
		rerunRow := func(project *lcEnv, seg segmentRow, runID int64) actionRow {
			intent := actionIntent{Kind: actionKindRerunFailedJobs, Target: project.target, SegmentID: seg.ID, RunID: runID}
			return actionRow{
				Repo: project.repo, Target: project.target, Kind: actionKindRerunFailedJobs,
				Intent: ciMarshalIntent(t, intent), Status: string(actionPending),
			}
		}
		res, out, err = rerunA(context.Background(), nil, rerunRow(envA, segA, 501))
		if err != nil || out != actionDone || res.RunID != 7001 {
			t.Fatalf("rerun A = (%+v, %q, %v), want run 7001 done", res, out, err)
		}
		res, out, err = rerunB(context.Background(), nil, rerunRow(envB, segB, 601))
		if err != nil || out != actionDone || res.RunID != 7002 {
			t.Fatalf("rerun B = (%+v, %q, %v), want run 7002 done", res, out, err)
		}
		crossRows := []struct {
			name    string
			handler actionHandler
			row     actionRow
		}{
			{name: "repo mismatch", handler: rerunA, row: rerunRow(envB, segB, 602)},
			{name: "segment mismatch", handler: rerunA, row: rerunRow(envA, segB, 603)},
			{name: "other handler mismatch", handler: rerunB, row: rerunRow(envA, segA, 604)},
		}
		for _, tc := range crossRows {
			res, out, err = tc.handler(context.Background(), nil, tc.row)
			if err != nil || out != actionDone || res != (actionResult{}) {
				t.Fatalf("cross rerun %s = (%+v, %q, %v), want empty done", tc.name, res, out, err)
			}
		}
		if got := ghA.rerunSnapshot(); !slices.Equal(got, []int64{501}) {
			t.Fatalf("project A rerun calls = %v, want [501]", got)
		}
		if got := ghB.rerunSnapshot(); !slices.Equal(got, []int64{601}) {
			t.Fatalf("project B rerun calls = %v, want [601]", got)
		}
	})
}

// TestCheckSeamContractRegistrationAndCleanup verifies the init hook wiring,
// handler registration through Service.New, preservation of other hooks and
// goroutine cleanup after Start/Stop.
func TestCheckSeamContractRegistrationAndCleanup(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.registerCheckActions == nil {
		t.Fatal("runtimeSeams.registerCheckActions = nil after check seams init")
	}
	if _, ok := saved.stages.(checkLifecycleStages); !ok {
		t.Fatalf("runtimeSeams.stages = %T, want checkLifecycleStages", saved.stages)
	}

	// Warm one Service under skeleton-only check seams so Start/Stop exercises
	// the actor lifecycle without starting sibling units' background extensions.
	runtimeSeams = checkSeamsBaselineSeams()

	db := newStoreTestDB(t)
	warmCfg := DefaultConfig()
	warmCfg.DefaultTarget = "main"
	warmCfg.AllowedTargets = []string{"main"}
	warm, err := New(Options{
		Project: external.Project{ID: 50, Name: "acme/warm", Target: "main"},
		Config:  warmCfg,
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &lcClock{now: lcBaseTime},
	})
	if err != nil {
		t.Fatalf("warm New: %v", err)
	}
	err = warm.Start(context.Background())
	if err != nil {
		t.Fatalf("warm Start: %v", err)
	}
	warmActor, ok := warm.actorByTarget("main")
	if !ok {
		t.Fatal("warm actor missing after Start")
	}
	warmStopCtx, warmCancel := context.WithTimeout(context.Background(), ciHangTimeout)
	err = warm.Stop(warmStopCtx)
	warmCancel()
	if err != nil {
		t.Fatalf("warm Stop: %v", err)
	}
	ciWaitSignal(t, warmActor.done, "warm actor exit")
	baseline := ciSettledGoroutines(t)

	arb := newLCArbiter()
	act := newLCActionRuntime(nil)
	sentinelCalls := 0
	act.Register(actionKindDeleteBranch, func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
		sentinelCalls++
		return actionResult{URL: "sentinel"}, actionDone, nil
	})
	ext := &seamContractFakeExtension{}
	cleanup := &seamContractFakeBackground{name: "cleanup"}
	capacity := &seamContractFakeBackground{name: "capacity"}
	follower := &seamContractFakeBackground{name: "follower"}
	status := &seamContractFakeStatus{}
	voidHook := &seamContractFakeVoidHook{}
	pendingHook := &seamContractFakePendingHook{}
	missingHook := &seamContractFakeMissingHook{}
	landedHook := &seamContractFakeLandedHook{}

	seams := runtimeTestSkeletonSeams()
	seams.stages = saved.stages
	var (
		registerCalls int
		registerSvc   *Service
		registerArb   failureArbiterRuntime
		registerAct   actionRuntime
		bootstrapCall int
		bootstrapSvc  *Service
		bootstrapCtx  context.Context
	)
	type startCtxKey struct{}
	bootstrapDone := make(chan struct{})
	seams.newArbiter = func(s *Service) failureArbiterRuntime {
		if s == nil {
			t.Error("newArbiter received nil service")
		}
		return arb
	}
	seams.newActionExecutor = func(s *Service) actionRuntime {
		if s == nil {
			t.Error("newActionExecutor received nil service")
		}
		return act
	}
	seams.registerCheckActions = func(s *Service, a failureArbiterRuntime, r actionRuntime) {
		registerCalls++
		registerSvc = s
		registerArb = a
		registerAct = r
		saved.registerCheckActions(s, a, r)
	}
	seams.newTickExtension = func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return ext }
	seams.newPostCommitHooks = func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
		return runtimePostCommitHooks{
			Voided:        voidHook,
			Pending:       pendingHook,
			TargetMissing: missingHook,
			Landed:        landedHook,
		}
	}
	seams.newStatusSource = func(*Service) statusSource { return status }
	seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
	seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return capacity }
	seams.newRunFollower = func(*Service) backgroundService { return follower }
	seams.bootstrapRuntime = func(s *Service, ctx context.Context) {
		bootstrapCall++
		bootstrapSvc = s
		bootstrapCtx = ctx
		close(bootstrapDone)
	}
	runtimeSeams = seams

	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	svc1, err := New(Options{
		Project: external.Project{ID: 51, Name: "acme/first", Target: "main"},
		Config:  cfg,
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &lcClock{now: lcBaseTime},
	})
	if err != nil {
		t.Fatalf("New project 51: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			ctx, cancel := context.WithTimeout(context.Background(), ciHangTimeout)
			_ = svc1.Stop(ctx)
			cancel()
		}
		svc1.workCancel()
	})
	if registerCalls != 1 || registerSvc != svc1 || registerArb != failureArbiterRuntime(arb) || registerAct != actionRuntime(act) {
		t.Fatalf("registerCheckActions calls=%d svcMatch=%v arbMatch=%v actMatch=%v, want one call for svc1",
			registerCalls, registerSvc == svc1, registerArb == failureArbiterRuntime(arb), registerAct == actionRuntime(act))
	}
	if _, isLifecycle := svc1.stages().(checkLifecycleStages); !isLifecycle {
		t.Fatalf("svc1.stages() = %T, want checkLifecycleStages", svc1.stages())
	}
	if _, isLifecycle := runtimeSeams.stages.(checkLifecycleStages); !isLifecycle {
		t.Fatalf("runtimeSeams.stages = %T, want checkLifecycleStages", runtimeSeams.stages)
	}
	if svc1.arb != failureArbiterRuntime(arb) || svc1.act != actionRuntime(act) ||
		svc1.tickExtension != tickExtension(ext) || svc1.statusSource != statusSource(status) ||
		svc1.voidSegmentHook != voidedSegmentHook(voidHook) || svc1.pendingActionHook != pendingActionHook(pendingHook) ||
		svc1.targetMissingHook != targetMissingCleanupHook(missingHook) || svc1.landedHook != landedSegmentHook(landedHook) {
		t.Fatalf("svc1 wired hooks mismatch: arb=%T act=%T ext=%T status=%T", svc1.arb, svc1.act, svc1.tickExtension, svc1.statusSource)
	}
	if len(svc1.extensions) != 4 ||
		svc1.extensions[0] != backgroundService(cleanup) ||
		svc1.extensions[1] != backgroundService(act) ||
		svc1.extensions[2] != backgroundService(capacity) ||
		svc1.extensions[3] != backgroundService(follower) {
		t.Fatalf("svc1 extensions = %#v, want cleanup, action, capacity, follower", svc1.extensions)
	}
	act.mu.Lock()
	createH := act.handlers[actionKindCreateCheckRequest]
	rerunH := act.handlers[actionKindRerunFailedJobs]
	deleteH := act.handlers[actionKindDeleteBranch]
	handlerCount := len(act.handlers)
	act.mu.Unlock()
	if createH == nil || rerunH == nil || deleteH == nil || handlerCount != 3 {
		t.Fatalf("project 51 handlers create=%v rerun=%v delete=%v count=%d, want create/rerun plus sentinel",
			createH != nil, rerunH != nil, deleteH != nil, handlerCount)
	}
	res, out, err := deleteH(context.Background(), nil, actionRow{})
	if err != nil || out != actionDone || res.URL != "sentinel" || sentinelCalls != 1 {
		t.Fatalf("sentinel handler = (%+v, %q, %v) calls=%d, want untouched sentinel", res, out, err, sentinelCalls)
	}

	err = svc1.Start(context.WithValue(context.Background(), startCtxKey{}, "svc1"))
	if err != nil {
		t.Fatalf("svc1 Start: %v", err)
	}
	select {
	case <-bootstrapDone:
	case <-time.After(ciHangTimeout):
		t.Fatal("svc1 bootstrapRuntime did not complete")
	}
	if bootstrapCall != 1 || bootstrapSvc != svc1 ||
		bootstrapCtx == nil || bootstrapCtx.Value(startCtxKey{}) != "svc1" || bootstrapCtx.Err() != nil {
		t.Fatalf("bootstrapRuntime calls=%d svcMatch=%v ctx=%v, want one call for svc1 with live start values",
			bootstrapCall, bootstrapSvc == svc1, bootstrapCtx)
	}
	actor, ok := svc1.actorByTarget("main")
	if !ok {
		t.Fatal("svc1 actor missing after Start")
	}
	select {
	case <-actor.done:
		t.Fatal("svc1 actor exited while running")
	default:
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), ciHangTimeout)
	err = svc1.Stop(stopCtx)
	cancel()
	if err != nil {
		t.Fatalf("svc1 Stop: %v", err)
	}
	stopped = true
	if !errors.Is(bootstrapCtx.Err(), context.Canceled) {
		t.Fatalf("bootstrap context error after Stop = %v, want context canceled", bootstrapCtx.Err())
	}
	ciWaitSignal(t, actor.done, "svc1 actor exit")
	if starts, stops, _ := cleanup.counts(); starts != 1 || stops != 1 {
		t.Fatalf("cleanup lifecycle = starts:%d stops:%d, want 1/1", starts, stops)
	}
	if starts, stops, _ := capacity.counts(); starts != 1 || stops != 1 {
		t.Fatalf("capacity lifecycle = starts:%d stops:%d, want 1/1", starts, stops)
	}
	if starts, stops, _ := follower.counts(); starts != 1 || stops != 1 {
		t.Fatalf("follower lifecycle = starts:%d stops:%d, want 1/1", starts, stops)
	}
	if svc1.started || svc1.stopping || len(svc1.actors) != 0 || svc1.tickDone != nil || svc1.startupDone != nil {
		t.Fatalf("svc1 state after Stop = started:%v stopping:%v actors:%d tickDone:%v startupDone:%v",
			svc1.started, svc1.stopping, len(svc1.actors), svc1.tickDone, svc1.startupDone)
	}
	ciWaitGoroutinesAtMost(t, baseline, "after svc1 Stop")

	act2 := newLCActionRuntime(nil)
	arb2 := newLCArbiter()
	seams.newArbiter = func(*Service) failureArbiterRuntime { return arb2 }
	seams.newActionExecutor = func(*Service) actionRuntime { return act2 }
	runtimeSeams = seams
	svc2, err := New(Options{
		Project: external.Project{ID: 52, Name: "acme/second", Target: "main"},
		Config:  cfg,
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &lcClock{now: lcBaseTime},
	})
	if err != nil {
		t.Fatalf("New project 52: %v", err)
	}
	t.Cleanup(svc2.workCancel)
	if registerCalls != 2 || registerSvc != svc2 || registerArb != failureArbiterRuntime(arb2) || registerAct != actionRuntime(act2) {
		t.Fatalf("second registerCheckActions calls=%d svcMatch=%v arbMatch=%v actMatch=%v",
			registerCalls, registerSvc == svc2, registerArb == failureArbiterRuntime(arb2), registerAct == actionRuntime(act2))
	}
	if svc1.repoKey() == svc2.repoKey() {
		t.Fatalf("service repo keys collided: %q", svc1.repoKey())
	}
	if _, ok := svc2.stages().(checkLifecycleStages); !ok {
		t.Fatalf("svc2.stages() = %T, want checkLifecycleStages", svc2.stages())
	}
	act2.mu.Lock()
	create2 := act2.handlers[actionKindCreateCheckRequest]
	rerun2 := act2.handlers[actionKindRerunFailedJobs]
	count2 := len(act2.handlers)
	act2.mu.Unlock()
	if create2 == nil || rerun2 == nil || count2 != 2 {
		t.Fatalf("project 52 handlers create=%v rerun=%v count=%d, want create/rerun only",
			create2 != nil, rerun2 != nil, count2)
	}
	act.mu.Lock()
	count1 := len(act.handlers)
	_, stillSentinel := act.handlers[actionKindDeleteBranch]
	act.mu.Unlock()
	if count1 != 3 || !stillSentinel {
		t.Fatalf("project 51 handlers after second service = count %d sentinel %v, want 3 and true", count1, stillSentinel)
	}
	ciWaitGoroutinesAtMost(t, baseline, "after svc2 construction")
}

// TestCheckStageContractDispatchAndProjectScope exercises the tickStages
// contract through Service.stages() and verifies actor, state, event and action
// arguments stay on the owning project.
func TestCheckStageContractDispatchAndProjectScope(t *testing.T) {
	pair := newCIPair(t)
	envA, envB := pair.envA, pair.envB
	envA.seedTarget(nil)
	envB.seedTarget(nil)

	branch := "train/main/stage-shared"
	head := "head-stage-shared"
	pr := 101
	segA := envA.seedSegment(branch, head, "segment", checkStateChecking, &pr, nil)
	segB := envB.seedSegment(branch, head, "segment", checkStateChecking, &pr, nil)
	started := envA.now.Add(-2 * time.Minute)
	ended := envA.now.Add(-time.Minute)
	for _, env := range []*lcEnv{envA, envB} {
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	}
	envA.gh.setCheckRuns(head, github.CheckRun{
		ID: 1450, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 1750, HeadSHA: head, StartedAt: started, CompletedAt: ended,
	})
	runA := lcSuccessfulRun(segA, pr, started, ended)
	runA.ID = 1900
	runA.CheckSuiteID = 1750
	envA.gh.setWorkflowRuns(head, runA)
	envA.gh.setJobs(runA.ID, github.Job{ID: 131, RunID: runA.ID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}})

	stages := envA.svc.stages()
	if _, ok := stages.(checkLifecycleStages); !ok {
		t.Fatalf("envA.stages() = %T, want checkLifecycleStages", stages)
	}
	st := envA.tickState()
	if err := stages.pollChecks(context.Background(), envA.svc, envA.arb, envA.act, envA.actor, st, envA.now); err != nil {
		t.Fatalf("stages.pollChecks: %v", err)
	}
	if got := envA.segment(segA.ID); got.State != checkStatePassed {
		t.Fatalf("envA segment after polling = %q, want passed", got.State)
	}
	if got, ok := ciSegmentFromTickState(st, segA.ID); !ok || got.State != checkStatePassed {
		t.Fatalf("tick state segment = %+v ok=%v, want passed for segment %d", got, ok, segA.ID)
	}
	if got := envB.segment(segB.ID); got.State != checkStateChecking {
		t.Fatalf("envB segment after envA polling = %q, want checking", got.State)
	}
	observed := envA.arb.observedSnapshot()
	if len(observed) != 1 || observed[0].target != envA.target || observed[0].segmentID != segA.ID || observed[0].runID != runA.ID || !observed[0].now.Equal(envA.now) {
		t.Fatalf("ObserveJobs calls = %+v, want target %s segment %d run %d now %v",
			observed, envA.target, segA.ID, runA.ID, envA.now)
	}
	if observedB := envB.arb.observedSnapshot(); len(observedB) != 0 {
		t.Fatalf("envB ObserveJobs calls = %+v, want none", observedB)
	}
	eventsA := envA.events()
	if got, want := lcEventTypes(eventsA), []string{"run_started", "run_finished", "segment_passed"}; !slices.Equal(got, want) {
		t.Fatalf("envA event types = %v, want %v", got, want)
	}
	for _, ev := range eventsA {
		if ev.Target != envA.target || ev.SegmentID != segA.ID {
			t.Fatalf("envA event = %+v, want target %s segment %d", ev, envA.target, segA.ID)
		}
	}
	for _, row := range ciRawEventRows(t, pair.db, envA.repo) {
		if row.Repo != envA.repo {
			t.Fatalf("envA event row repo = %q, want %q", row.Repo, envA.repo)
		}
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("envB events after envA poll = %+v, want none", events)
	}

	schedBranch := "train/main/stage-schedule"
	schedHead := "head-stage-schedule"
	segA2 := envA.seedSegment(schedBranch, schedHead, "segment", "accepted", nil, nil)
	segB2 := envB.seedSegment(schedBranch, schedHead, "segment", "accepted", nil, nil)
	envA.arb.admissions = []admission{{Target: envA.target, SegmentID: int(segA2.ID), Granted: true, Pools: map[string]int{"hosted": 1}}}
	if err := stages.schedule(context.Background(), envA.svc, envA.arb, envA.act, envA.actor, st, envA.now); err != nil {
		t.Fatalf("stages.schedule: %v", err)
	}
	if got := envA.segment(segA2.ID); got.State != checkStateChecking {
		t.Fatalf("envA scheduled segment state = %q, want checking", got.State)
	}
	if got := envB.segment(segB2.ID); got.State != "accepted" {
		t.Fatalf("envB accepted segment after envA schedule = %q, want accepted", got.State)
	}
	submitted := envA.arb.submittedSnapshot()
	if len(submitted) != 1 || submitted[0].Target != envA.target || submitted[0].SegmentID != int(segA2.ID) ||
		submitted[0].Kind != "segment" || !submitted[0].AcceptedAt.Equal(envA.now) {
		t.Fatalf("submitted candidates = %+v, want target/segment/kind/acceptedAt for segment %d", submitted, segA2.ID)
	}
	if submittedB := envB.arb.submittedSnapshot(); len(submittedB) != 0 {
		t.Fatalf("envB submitted candidates = %+v, want none", submittedB)
	}
	enqueued := envA.act.enqueuedSnapshot()
	if len(enqueued) != 1 || enqueued[0].repo != envA.repo ||
		enqueued[0].intent.Kind != actionKindCreateCheckRequest || enqueued[0].intent.Target != envA.target ||
		enqueued[0].intent.SegmentID != segA2.ID || enqueued[0].intent.Branch != segA2.Branch ||
		enqueued[0].intent.Base != segA2.Base || enqueued[0].intent.Head != segA2.Head ||
		enqueued[0].intent.Title != checkRequestTitle(segA2) || enqueued[0].intent.Body != checkRequestBody(segA2) {
		t.Fatalf("enqueued actions = %+v, want create_check_request for segment %d in %s", enqueued, segA2.ID, envA.repo)
	}
	if envA.act.kickCount() != 1 {
		t.Fatalf("envA action kicks = %d, want 1", envA.act.kickCount())
	}
	if enqueuedB := envB.act.enqueuedSnapshot(); len(enqueuedB) != 0 {
		t.Fatalf("envB enqueued actions = %+v, want none", enqueuedB)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	beforeEvents := len(envA.events())
	beforeActions := len(envA.actions())
	if err := stages.pollChecks(canceled, envA.svc, envA.arb, envA.act, envA.actor, envA.tickState(), envA.now); err == nil {
		t.Fatal("stages.pollChecks with canceled context returned nil, want error")
	} else if !isContextError(err) {
		t.Fatalf("stages.pollChecks canceled error = %v, want context error", err)
	}
	if err := stages.schedule(canceled, envA.svc, envA.arb, envA.act, envA.actor, envA.tickState(), envA.now); err == nil {
		t.Fatal("stages.schedule with canceled context returned nil, want error")
	} else if !isContextError(err) {
		t.Fatalf("stages.schedule canceled error = %v, want context error", err)
	}
	if len(envA.events()) != beforeEvents {
		t.Fatalf("envA events after canceled stages = %d, want %d", len(envA.events()), beforeEvents)
	}
	if len(envA.actions()) != beforeActions {
		t.Fatalf("envA actions after canceled stages = %d, want %d", len(envA.actions()), beforeActions)
	}
	if got := envB.segment(segB2.ID); got.State != "accepted" {
		t.Fatalf("envB segment after canceled stages = %q, want accepted", got.State)
	}

	if got := checkStageTarget(envA.actor, nil); got != envA.target {
		t.Fatalf("checkStageTarget(actor) = %q, want %q", got, envA.target)
	}
	if got := checkStageTarget(nil, &tickState{Target: targetRow{Target: "release"}}); got != "release" {
		t.Fatalf("checkStageTarget(state) = %q, want release", got)
	}
	if got := checkStageTarget(nil, nil); got != "" {
		t.Fatalf("checkStageTarget(nil) = %q, want empty", got)
	}
	if got := checkStageRepo(envA.svc, envA.actor); got != envA.repo {
		t.Fatalf("checkStageRepo A = %q, want %q", got, envA.repo)
	}
	if got := checkStageRepo(envB.svc, nil); got != envB.repo {
		t.Fatalf("checkStageRepo B = %q, want %q", got, envB.repo)
	}
	if got := checkStageRepo(nil, nil); got != "" {
		t.Fatalf("checkStageRepo(nil) = %q, want empty", got)
	}
	if got, err := checkStageActor(envA.svc, envA.actor, envA.target); err != nil || got != envA.actor {
		t.Fatalf("checkStageActor explicit = (%p, %v), want %p", got, err, envA.actor)
	}
	if got, err := checkStageActor(envA.svc, nil, envA.target); err != nil || got != envA.actor {
		t.Fatalf("checkStageActor resolved = (%p, %v), want %p", got, err, envA.actor)
	}
	if _, err := checkStageActor(nil, nil, envA.target); err == nil {
		t.Fatal("checkStageActor without service returned nil error")
	}
}

// TestCheckStageContractStageErrorPath checks stage failures remain on the
// owning project and do not create foreign rows or events.
func TestCheckStageContractStageErrorPath(t *testing.T) {
	pair := newCIPair(t)
	envA, envB := pair.envA, pair.envB
	envA.seedTarget(nil)
	envB.seedTarget(nil)
	segA := envA.seedSegment("train/main/stage-error", "head-stage-error", "segment", checkStateChecking, nil, nil)
	segB := envB.seedSegment("train/main/stage-error", "head-stage-error", "segment", checkStateChecking, nil, nil)
	envA.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	envB.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 1})
	envA.gh.mu.Lock()
	envA.gh.requiredErr = fmt.Errorf("project A required checks unavailable")
	envA.gh.mu.Unlock()

	stages := envA.svc.stages()
	err := stages.pollChecks(context.Background(), envA.svc, envA.arb, envA.act, envA.actor, envA.tickState(), envA.now)
	if err == nil {
		t.Fatal("pollChecks with required checks error returned nil")
	}
	if got := envA.segment(segA.ID); got.State != checkStateChecking {
		t.Fatalf("envA segment after failed poll = %q, want checking", got.State)
	}
	if got := envB.segment(segB.ID); got.State != checkStateChecking {
		t.Fatalf("envB segment after envA failed poll = %q, want checking", got.State)
	}
	if len(envA.events()) != 0 || len(envB.events()) != 0 {
		t.Fatalf("events after failed poll = A:%d B:%d, want none", len(envA.events()), len(envB.events()))
	}
	if len(envA.runs(segA.ID)) != 0 || len(envB.runs(segB.ID)) != 0 {
		t.Fatalf("runs after failed poll = A:%d B:%d, want none", len(envA.runs(segA.ID)), len(envB.runs(segB.ID)))
	}
}
