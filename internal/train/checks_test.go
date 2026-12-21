package train

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

var (
	checkTestBase   = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	checkTestBranch = "train/main/seg"
)

func checkTestAt(minutes int) time.Time {
	return checkTestBase.Add(time.Duration(minutes) * time.Minute)
}

func checkTestRun(id int64, name string, appID, suiteID int64, status, conclusion string, started time.Time) github.CheckRun {
	return github.CheckRun{
		ID:           id,
		Name:         name,
		Status:       status,
		Conclusion:   conclusion,
		AppID:        appID,
		CheckSuiteID: suiteID,
		StartedAt:    started,
		DetailsURL:   fmt.Sprintf("https://example.test/checks/%d", id),
	}
}

func checkTestInt64sFromRuns(runs []github.CheckRun) []int64 {
	if len(runs) == 0 {
		return nil
	}
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}
	return ids
}

func checkTestInt64sFromObservations(observations []runObservation) []int64 {
	if len(observations) == 0 {
		return nil
	}
	ids := make([]int64, len(observations))
	for i, observation := range observations {
		ids[i] = observation.Run.ID
	}
	return ids
}

func checkTestContexts(statuses []github.CommitStatus) []string {
	if len(statuses) == 0 {
		return nil
	}
	contexts := make([]string, len(statuses))
	for i, status := range statuses {
		contexts[i] = status.Context
	}
	return contexts
}

func checkTestLatestRunsByIdentity(runs []github.CheckRun, checks []github.RequiredCheck) []github.CheckRun {
	seen := make(map[github.RequiredCheck]bool, len(checks))
	var out []github.CheckRun
	for _, identity := range checks {
		if seen[identity] {
			continue
		}
		seen[identity] = true
		var best github.CheckRun
		found := false
		for _, run := range runs {
			if run.Name != identity.Context {
				continue
			}
			if identity.AppID != 0 && run.AppID != identity.AppID {
				continue
			}
			if !found || checkRunLater(run, best) {
				best = run
				found = true
			}
		}
		if found {
			out = append(out, best)
		}
	}
	return out
}

func checkTestAssertFailedCheck(t *testing.T, got, want failedCheck) {
	t.Helper()
	if got != want {
		t.Fatalf("failed check = %+v, want %+v", got, want)
	}
}

func checkTestAssertEvaluation(t *testing.T, got checkEvaluation, wantState string, wantPending []string, wantFailures []failedCheck, wantCheckRunIDs []int64, wantStatuses []string, wantRunIDs []int64) {
	t.Helper()
	if got.State != wantState {
		t.Fatalf("State = %q, want %q", got.State, wantState)
	}
	if !slices.Equal(got.PendingNames, wantPending) {
		t.Fatalf("PendingNames = %v, want %v", got.PendingNames, wantPending)
	}
	if got.PendingCount != len(wantPending) {
		t.Fatalf("PendingCount = %d, want %d", got.PendingCount, len(wantPending))
	}
	if len(got.Failures) != len(wantFailures) {
		t.Fatalf("Failures = %+v, want %+v", got.Failures, wantFailures)
	}
	for i := range wantFailures {
		checkTestAssertFailedCheck(t, got.Failures[i], wantFailures[i])
	}
	if gotIDs := checkTestInt64sFromRuns(got.CheckRuns); !slices.Equal(gotIDs, wantCheckRunIDs) {
		t.Fatalf("CheckRuns IDs = %v, want %v", gotIDs, wantCheckRunIDs)
	}
	if gotContexts := checkTestContexts(got.Statuses); !slices.Equal(gotContexts, wantStatuses) {
		t.Fatalf("Statuses contexts = %v, want %v", gotContexts, wantStatuses)
	}
	if gotIDs := checkTestInt64sFromObservations(got.Runs); !slices.Equal(gotIDs, wantRunIDs) {
		t.Fatalf("Runs IDs = %v, want %v", gotIDs, wantRunIDs)
	}
}

type checkStubCall struct {
	kind     string
	sha      string
	checks   []github.RequiredCheck
	contexts []string
	filter   github.RunFilter
	runID    int64
}

type checkStubGitHub struct {
	github.Client

	mu                sync.Mutex
	checkRunsData     []github.CheckRun
	statusesData      []github.CommitStatus
	workflowRunsData  []github.WorkflowRun
	jobsData          map[int64][]github.Job
	callsData         []checkStubCall
	checkRunsErr      error
	commitStatusesErr error
	workflowRunsErr   error
	runJobsErr        error
}

func (s *checkStubGitHub) CheckRuns(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callsData = append(s.callsData, checkStubCall{
		kind:   "check_runs",
		sha:    sha,
		checks: append([]github.RequiredCheck(nil), filter.Checks...),
	})
	if s.checkRunsErr != nil {
		return nil, s.checkRunsErr
	}
	runs := append([]github.CheckRun(nil), s.checkRunsData...)
	if len(filter.Checks) == 0 {
		return runs, nil
	}
	return checkTestLatestRunsByIdentity(runs, filter.Checks), nil
}

func (s *checkStubGitHub) CommitStatuses(ctx context.Context, sha string, contexts []string) ([]github.CommitStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callsData = append(s.callsData, checkStubCall{
		kind:     "commit_statuses",
		sha:      sha,
		contexts: append([]string(nil), contexts...),
	})
	if s.commitStatusesErr != nil {
		return nil, s.commitStatusesErr
	}
	return append([]github.CommitStatus(nil), s.statusesData...), nil
}

func (s *checkStubGitHub) WorkflowRuns(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callsData = append(s.callsData, checkStubCall{
		kind: "workflow_runs",
		sha:  sha,
		filter: github.RunFilter{
			PullRequests: append([]int(nil), filter.PullRequests...),
			Events:       append([]string(nil), filter.Events...),
			CheckSuites:  append([]int64(nil), filter.CheckSuites...),
		},
	})
	if s.workflowRunsErr != nil {
		return nil, s.workflowRunsErr
	}
	return append([]github.WorkflowRun(nil), s.workflowRunsData...), nil
}

func (s *checkStubGitHub) RunJobs(ctx context.Context, runID int64) ([]github.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callsData = append(s.callsData, checkStubCall{kind: "run_jobs", runID: runID})
	if s.runJobsErr != nil {
		return nil, s.runJobsErr
	}
	return append([]github.Job(nil), s.jobsData[runID]...), nil
}

func (s *checkStubGitHub) calls() []checkStubCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]checkStubCall(nil), s.callsData...)
}

func checkStubKinds(calls []checkStubCall) []string {
	kinds := make([]string, len(calls))
	for i, call := range calls {
		kinds[i] = call.kind
	}
	return kinds
}

func checkStubCallsByKind(calls []checkStubCall, kind string) []checkStubCall {
	var out []checkStubCall
	for _, call := range calls {
		if call.kind == kind {
			out = append(out, call)
		}
	}
	return out
}

func checkStubCountKind(calls []checkStubCall, kind string) int {
	return len(checkStubCallsByKind(calls, kind))
}

func checkStubRunJobIDs(calls []checkStubCall) []int64 {
	var ids []int64
	for _, call := range calls {
		if call.kind == "run_jobs" {
			ids = append(ids, call.runID)
		}
	}
	return ids
}

// TestRequiredChecksIdentityMatching checks declared required-check identity matching, latest record selection, and conclusion classification.
func TestRequiredChecksIdentityMatching(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)
	t2 := checkTestAt(2)

	cases := []struct {
		name            string
		required        github.RequiredChecks
		checkRuns       []github.CheckRun
		statuses        []github.CommitStatus
		workflowRuns    []github.WorkflowRun
		wantState       string
		wantPending     []string
		wantFailures    []failedCheck
		wantCheckRunIDs []int64
		wantStatuses    []string
		wantRunIDs      []int64
	}{
		{
			name: "union of protection and ruleset with mixed sources",
			required: github.RequiredChecks{
				Checks:  []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint"}, {Context: "e2e", AppID: 8}},
				Sources: []string{"branch_protection", "ruleset"},
			},
			checkRuns: []github.CheckRun{
				checkTestRun(11, "unit", 7, 10, "completed", "success", t0),
				checkTestRun(12, "e2e", 8, 11, "completed", "success", t0),
				checkTestRun(13, "unit", 9, 10, "completed", "failure", t1),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t1},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{11, 12},
			wantStatuses:    []string{"lint"},
		},
		{
			name:     "single source bound check ignores other app check-run and commit status",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}, Sources: []string{"branch_protection"}},
			checkRuns: []github.CheckRun{
				checkTestRun(21, "unit", 8, 20, "completed", "success", t1),
				checkTestRun(22, "unit", 7, 21, "completed", "success", t0),
				checkTestRun(23, "other", 7, 21, "completed", "failure", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "unit", State: "failure", CreatedAt: t2},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{22},
		},
		{
			name:     "bound required check cannot be satisfied by commit status",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(31, "unit", 8, 30, "completed", "success", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "unit", State: "success", CreatedAt: t1},
			},
			wantState:   checkStateChecking,
			wantPending: []string{"unit"},
		},
		{
			name:     "unbound required check accepts any app same-name check-run",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(41, "lint", 42, 40, "completed", "success", t0),
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{41},
		},
		{
			name:     "same-name check-run uses latest started time",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(51, "lint", 1, 50, "completed", "failure", t0),
				checkTestRun(52, "lint", 2, 51, "completed", "success", t1),
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{52},
		},
		{
			name:     "same-name check-run tie breaks by larger ID",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(61, "lint", 1, 60, "completed", "success", t0),
				checkTestRun(62, "lint", 1, 60, "completed", "failure", t0),
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:     "check_run",
				CheckName:  "lint",
				AppID:      1,
				CheckRunID: 62,
				SuiteID:    60,
				Conclusion: "failure",
				URL:        "https://example.test/checks/62",
			}},
			wantCheckRunIDs: []int64{62},
		},
		{
			name:     "latest commit status by CreatedAt is used",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t0},
				{Context: "lint", State: "pending", CreatedAt: t1},
				{Context: "lint", State: "failure", TargetURL: "https://example.test/status/lint", CreatedAt: t2},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "commit_status",
				CheckName:     "lint",
				CommitContext: "lint",
				State:         "failure",
				TargetURL:     "https://example.test/status/lint",
			}},
			wantStatuses: []string{"lint"},
		},
		{
			name:     "older commit status failure overridden by newer success",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t0},
				{Context: "lint", State: "success", CreatedAt: t1},
			},
			wantState:    checkStatePassed,
			wantStatuses: []string{"lint"},
		},
		{
			name:     "newer commit status overrides older check-run",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(71, "lint", 1, 70, "completed", "success", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t1},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "commit_status",
				CheckName:     "lint",
				CommitContext: "lint",
				State:         "failure",
			}},
			wantStatuses: []string{"lint"},
		},
		{
			name:     "newer check-run overrides older commit status",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(81, "lint", 1, 80, "completed", "success", t1),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t0},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{81},
		},
		{
			name:     "cross-source time tie prefers check-run",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(91, "lint", 1, 90, "completed", "failure", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t0},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:     "check_run",
				CheckName:  "lint",
				AppID:      1,
				CheckRunID: 91,
				SuiteID:    90,
				Conclusion: "failure",
				URL:        "https://example.test/checks/91",
			}},
			wantCheckRunIDs: []int64{91},
		},
		{
			name:     "cross-source comparison uses check-run completion time",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{func() github.CheckRun {
				run := checkTestRun(101, "lint", 1, 100, "completed", "success", t0)
				run.CompletedAt = t2
				return run
			}()},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t1},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{101},
		},
		{
			name:        "unbound required check missing stays checking",
			required:    github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			wantState:   checkStateChecking,
			wantPending: []string{"lint"},
		},
		{
			name: "conclusion classification for completed check-runs",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{
				{Context: "unit", AppID: 7},
				{Context: "lint", AppID: 7},
				{Context: "e2e", AppID: 7},
				{Context: "docs", AppID: 7},
			}},
			checkRuns: []github.CheckRun{
				checkTestRun(111, "unit", 7, 110, "completed", "neutral", t0),
				checkTestRun(112, "lint", 7, 110, "completed", "skipped", t0),
				checkTestRun(113, "e2e", 7, 110, "completed", "timed_out", t0),
				checkTestRun(114, "docs", 7, 110, "completed", "cancelled", t0),
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{
				{
					Source:     "check_run",
					CheckName:  "e2e",
					AppID:      7,
					CheckRunID: 113,
					SuiteID:    110,
					Conclusion: "timed_out",
					URL:        "https://example.test/checks/113",
				},
				{
					Source:     "check_run",
					CheckName:  "docs",
					AppID:      7,
					CheckRunID: 114,
					SuiteID:    110,
					Conclusion: "cancelled",
					URL:        "https://example.test/checks/114",
				},
			},
			wantCheckRunIDs: []int64{111, 112, 113, 114},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				statusesData:     tc.statuses,
				workflowRunsData: tc.workflowRuns,
			}
			ev, err := evaluateSegmentChecks(context.Background(), stub, tc.required, "head-sha", 7, checkTestBranch)
			if err != nil {
				t.Fatalf("evaluateSegmentChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, tc.wantFailures, tc.wantCheckRunIDs, tc.wantStatuses, tc.wantRunIDs)
		})
	}
}

// TestEvaluateSegmentChecks checks segment evaluation across full-check mode, unrelated workflows, run filtering, pending precedence, and failure evidence.
func TestEvaluateSegmentChecks(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)

	cases := []struct {
		name            string
		required        github.RequiredChecks
		checkRuns       []github.CheckRun
		statuses        []github.CommitStatus
		workflowRuns    []github.WorkflowRun
		jobs            map[int64][]github.Job
		pr              int
		wantState       string
		wantPending     []string
		wantFailures    []failedCheck
		wantCheckRunIDs []int64
		wantStatuses    []string
		wantRunIDs      []int64
	}{
		{
			name:     "all true checks all checks and statuses pass with pulls filtered runs",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(11, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(12, "lint", 1, 11, "completed", "success", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 100, Event: "pull_request", Status: "completed", CheckSuiteID: 10, PullRequests: []int{7}, URL: "https://example.test/runs/100"},
				{ID: 101, Event: "pull_request", Status: "completed", CheckSuiteID: 11, PullRequests: []int{7}, URL: "https://example.test/runs/101"},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{11, 12},
			wantStatuses:    []string{"deploy"},
			wantRunIDs:      []int64{100, 101},
		},
		{
			name:      "all true with no observed checks stays checking",
			required:  github.RequiredChecks{All: true},
			pr:        7,
			wantState: checkStateChecking,
		},
		{
			name:     "all true uses latest duplicate check-run and latest commit status",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(31, "unit", 1, 30, "completed", "failure", t0),
				checkTestRun(32, "unit", 2, 31, "completed", "success", t1),
				checkTestRun(33, "lint", 1, 32, "completed", "success", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t0},
				{Context: "deploy", State: "success", CreatedAt: t0},
				{Context: "lint", State: "success", CreatedAt: t1},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 300, Event: "pull_request", Status: "completed", CheckSuiteID: 31, PullRequests: []int{7}},
				{ID: 301, Event: "pull_request", Status: "completed", CheckSuiteID: 32, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{32},
			wantStatuses:    []string{"lint", "deploy"},
			wantRunIDs:      []int64{300},
		},
		{
			name:     "declared checks ignore unrelated workflow check-run run and job",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(41, "unit", 7, 40, "completed", "success", t0),
				checkTestRun(42, "other", 9, 41, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 400, Event: "pull_request", CheckSuiteID: 40, PullRequests: []int{7}, URL: "https://example.test/runs/400"},
				{ID: 401, Event: "pull_request", CheckSuiteID: 41, PullRequests: []int{7}, URL: "https://example.test/runs/401"},
			},
			jobs: map[int64][]github.Job{
				400: {{ID: 4001, Name: "unit", URL: "https://example.test/jobs/4001"}},
				401: {{ID: 4011, Name: "other", URL: "https://example.test/jobs/4011"}},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{41},
			wantRunIDs:      []int64{400},
		},
		{
			name:     "declared unbound status only skips run observation",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t0},
				{Context: "lint", State: "success", CreatedAt: t1},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 500, Event: "pull_request", CheckSuiteID: 50, PullRequests: []int{7}},
			},
			pr:           7,
			wantState:    checkStatePassed,
			wantStatuses: []string{"lint"},
		},
		{
			name:     "pending check keeps segment checking while collecting failed check",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(61, "unit", 7, 60, "completed", "failure", t0),
				checkTestRun(62, "lint", 7, 61, "in_progress", "", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 600, Event: "pull_request", CheckSuiteID: 60, PullRequests: []int{7}, URL: "https://example.test/runs/600"},
			},
			jobs: map[int64][]github.Job{
				600: {
					{ID: 6001, Name: "unit", URL: "https://example.test/jobs/6001"},
					{ID: 6002, Name: "lint", URL: "https://example.test/jobs/6002"},
				},
			},
			pr:          7,
			wantState:   checkStateChecking,
			wantPending: []string{"lint"},
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    61,
				SuiteID:       60,
				WorkflowRunID: 600,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/6001",
				JobName:       "unit",
				JobID:         6001,
			}},
			wantCheckRunIDs: []int64{61, 62},
			wantRunIDs:      []int64{600},
		},
		{
			name:     "all completed with failure returns failed and maps job by name",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(71, "unit", 7, 70, "completed", "failure", t0),
				checkTestRun(72, "lint", 7, 71, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 700, Event: "pull_request", CheckSuiteID: 70, PullRequests: []int{7}, URL: "https://example.test/runs/700"},
			},
			jobs: map[int64][]github.Job{
				700: {
					{ID: 7001, Name: "unit", URL: "https://example.test/jobs/7001"},
					{ID: 7002, Name: "lint", URL: "https://example.test/jobs/7002"},
				},
			},
			pr:        7,
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    71,
				SuiteID:       70,
				WorkflowRunID: 700,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/7001",
				JobName:       "unit",
				JobID:         7001,
			}},
			wantCheckRunIDs: []int64{71, 72},
			wantRunIDs:      []int64{700},
		},
		{
			name:     "commit status failure is collected",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", TargetURL: "https://example.test/status/lint", CreatedAt: t0},
			},
			pr:        7,
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "commit_status",
				CheckName:     "lint",
				CommitContext: "lint",
				State:         "failure",
				TargetURL:     "https://example.test/status/lint",
			}},
			wantStatuses: []string{"lint"},
		},
		{
			name:     "segment runs filter by check suite and pull request association",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(91, "unit", 7, 90, "completed", "success", t0),
				checkTestRun(92, "lint", 7, 91, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Event: "pull_request", CheckSuiteID: 90, PullRequests: []int{7}},
				{ID: 901, Event: "pull_request", CheckSuiteID: 90, PullRequests: []int{8}},
				{ID: 902, Event: "pull_request", CheckSuiteID: 91, PullRequests: []int{7, 9}},
				{ID: 903, Event: "pull_request", CheckSuiteID: 92, PullRequests: []int{7}},
				{ID: 904, Event: "pull_request", CheckSuiteID: 91},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{91, 92},
			wantRunIDs:      []int64{900, 902},
		},
		{
			name:     "all true pending check-run and status stay checking",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(101, "unit", 1, 100, "in_progress", "", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "deploy", State: "pending", CreatedAt: t0},
				{Context: "docs", State: "success", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 1000, Event: "pull_request", Status: "completed", CheckSuiteID: 100, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"unit", "deploy"},
			wantCheckRunIDs: []int64{101},
			wantStatuses:    []string{"deploy", "docs"},
			wantRunIDs:      []int64{1000},
		},
		{
			name:     "all true commit status failure",
			required: github.RequiredChecks{All: true},
			statuses: []github.CommitStatus{
				{Context: "build", State: "failure", TargetURL: "https://example.test/status/build", CreatedAt: t0},
			},
			pr:        7,
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "commit_status",
				CheckName:     "build",
				CommitContext: "build",
				State:         "failure",
				TargetURL:     "https://example.test/status/build",
			}},
			wantStatuses: []string{"build"},
		},
		{
			name:     "all true newer status overrides completed check-run",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(111, "unit", 1, 110, "completed", "failure", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "unit", State: "success", CreatedAt: t1},
			},
			pr:           7,
			wantState:    checkStatePassed,
			wantStatuses: []string{"unit"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				statusesData:     tc.statuses,
				workflowRunsData: tc.workflowRuns,
				jobsData:         tc.jobs,
			}
			ev, err := evaluateSegmentChecks(context.Background(), stub, tc.required, "head-sha", tc.pr, checkTestBranch)
			if err != nil {
				t.Fatalf("evaluateSegmentChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, tc.wantFailures, tc.wantCheckRunIDs, tc.wantStatuses, tc.wantRunIDs)
		})
	}
}

// TestEvaluateSegmentChecksQueries checks segment GitHub query filters and verifies unnecessary commit-status and workflow-run calls are skipped.
func TestEvaluateSegmentChecksQueries(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)

	t.Run("all true reads all sources and filters runs by suite and PR", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(2, "lint", 1, 11, "completed", "success", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 100, Event: "pull_request", Status: "completed", HeadBranch: checkTestBranch, CheckSuiteID: 10, PullRequests: []int{42}},
				{ID: 101, Event: "pull_request", Status: "completed", HeadBranch: checkTestBranch, CheckSuiteID: 11, PullRequests: []int{42}},
				{ID: 102, Event: "pull_request", Status: "completed", CheckSuiteID: 10, PullRequests: []int{99}},
				{ID: 103, Event: "pull_request", Status: "completed", HeadBranch: "feature/other", CheckSuiteID: 12, PullRequests: []int{42}},
			},
		}
		if _, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{All: true}, "sha-head", 42, checkTestBranch); err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if checkCall.sha != "sha-head" || len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns call = %+v, want sha-head and empty filter", checkCall)
		}
		statusCall := checkStubCallsByKind(calls, "commit_statuses")[0]
		if statusCall.sha != "sha-head" || len(statusCall.contexts) != 0 {
			t.Fatalf("CommitStatuses call = %+v, want sha-head and empty contexts", statusCall)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if runCall.sha != "sha-head" || len(runCall.filter.PullRequests) != 0 || !slices.Equal(runCall.filter.CheckSuites, []int64{10, 11}) || len(runCall.filter.Events) != 0 {
			t.Fatalf("WorkflowRuns call = %+v, want no PR filter and suites 10,11", runCall)
		}
		if got := checkStubRunJobIDs(calls); !slices.Equal(got, []int64{100, 101}) {
			t.Fatalf("RunJobs IDs = %v, want [100 101]", got)
		}
		if checkStubCountKind(calls, "check_runs") != 1 || checkStubCountKind(calls, "workflow_runs") != 1 || checkStubCountKind(calls, "run_jobs") != 2 {
			t.Fatalf("query counts = check_runs %d workflow_runs %d run_jobs %d, want 1/1/2", checkStubCountKind(calls, "check_runs"), checkStubCountKind(calls, "workflow_runs"), checkStubCountKind(calls, "run_jobs"))
		}
	})

	t.Run("declared bound checks read all check-runs and keep required identities", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 7, 10, "completed", "success", t0),
				checkTestRun(2, "e2e", 8, 11, "completed", "success", t0),
				checkTestRun(3, "unit", 9, 12, "completed", "success", t0),
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 200, Event: "pull_request", HeadBranch: checkTestBranch, CheckSuiteID: 10, PullRequests: []int{42}},
				{ID: 201, Event: "pull_request", HeadBranch: checkTestBranch, CheckSuiteID: 11, PullRequests: []int{42}},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "e2e", AppID: 8}}}
		ev, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		if got := checkTestInt64sFromRuns(ev.CheckRuns); !slices.Equal(got, []int64{1, 2}) {
			t.Fatalf("CheckRuns IDs = %v, want [1 2]", got)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "workflow_runs", "run_jobs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns filter = %+v, want empty", checkCall.checks)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if len(runCall.filter.PullRequests) != 0 || !slices.Equal(runCall.filter.CheckSuites, []int64{10, 11}) || len(runCall.filter.Events) != 0 {
			t.Fatalf("WorkflowRuns call = %+v, want no PR filter and suites 10,11", runCall)
		}
		if got := checkStubRunJobIDs(calls); !slices.Equal(got, []int64{200, 201}) {
			t.Fatalf("RunJobs IDs = %v, want [200 201]", got)
		}
		if checkStubCountKind(calls, "check_runs") != 1 || checkStubCountKind(calls, "workflow_runs") != 1 || checkStubCountKind(calls, "run_jobs") != 2 {
			t.Fatalf("query counts = check_runs %d workflow_runs %d run_jobs %d, want 1/1/2", checkStubCountKind(calls, "check_runs"), checkStubCountKind(calls, "workflow_runs"), checkStubCountKind(calls, "run_jobs"))
		}
	})

	t.Run("declared mixed checks query only unbound contexts for commit statuses", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 7, 10, "completed", "success", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t0},
				{Context: "docs", State: "success", CreatedAt: t0},
				{Context: "other", State: "success", CreatedAt: t0},
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 300, Event: "pull_request", HeadBranch: checkTestBranch, CheckSuiteID: 10, PullRequests: []int{42}},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{
			{Context: "unit", AppID: 7},
			{Context: "lint"},
			{Context: "docs"},
			{Context: "lint"},
		}}
		if _, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch); err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns filter = %+v, want empty", checkCall.checks)
		}
		statusCall := checkStubCallsByKind(calls, "commit_statuses")[0]
		if !slices.Equal(statusCall.contexts, []string{"lint", "docs"}) {
			t.Fatalf("CommitStatuses contexts = %v, want [lint docs]", statusCall.contexts)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if len(runCall.filter.PullRequests) != 0 || !slices.Equal(runCall.filter.CheckSuites, []int64{10}) {
			t.Fatalf("WorkflowRuns call = %+v, want no PR filter and suite 10", runCall)
		}
	})

	t.Run("status only required check skips workflow runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			statusesData: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t0},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}}
		if _, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch); err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		if got := checkStubCallsByKind(calls, "commit_statuses")[0].contexts; !slices.Equal(got, []string{"lint"}) {
			t.Fatalf("CommitStatuses contexts = %v, want [lint]", got)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns filter = %+v, want empty", checkCall.checks)
		}
	})

	t.Run("missing bound check skips commit statuses and workflow runs", func(t *testing.T) {
		stub := &checkStubGitHub{}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}}
		if _, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch); err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns filter = %+v, want empty", checkCall.checks)
		}
	})

	t.Run("newer commit status still reads workflow runs for branch filtering", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "lint", 1, 10, "completed", "success", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t1},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}}
		if _, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch); err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns filter = %+v, want empty", checkCall.checks)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if !slices.Equal(runCall.filter.CheckSuites, []int64{10}) {
			t.Fatalf("WorkflowRuns call = %+v, want suite 10", runCall)
		}
		if checkStubCountKind(calls, "check_runs") != 1 || checkStubCountKind(calls, "workflow_runs") != 1 || checkStubCountKind(calls, "run_jobs") != 0 {
			t.Fatalf("query counts = check_runs %d workflow_runs %d run_jobs %d, want 1/1/0", checkStubCountKind(calls, "check_runs"), checkStubCountKind(calls, "workflow_runs"), checkStubCountKind(calls, "run_jobs"))
		}
	})

	t.Run("same branch run without current PR is kept and observed", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 7, 10, "completed", "success", t0),
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 250, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: checkTestBranch, CheckSuiteID: 10, PullRequests: []int{999}},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}}
		ev, err := evaluateSegmentChecks(context.Background(), stub, required, "sha-head", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		checkTestAssertEvaluation(t, ev, checkStatePassed, nil, nil, []int64{1}, nil, []int64{250})
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		if got := checkStubRunJobIDs(calls); !slices.Equal(got, []int64{250}) {
			t.Fatalf("RunJobs IDs = %v, want [250]", got)
		}
		if checkStubCountKind(calls, "check_runs") != 1 || checkStubCountKind(calls, "workflow_runs") != 1 || checkStubCountKind(calls, "run_jobs") != 1 {
			t.Fatalf("query counts = check_runs %d workflow_runs %d run_jobs %d, want 1/1/1", checkStubCountKind(calls, "check_runs"), checkStubCountKind(calls, "workflow_runs"), checkStubCountKind(calls, "run_jobs"))
		}
	})
}

// TestEvaluateSegmentChecksErrors checks segment evaluation propagates GitHub errors and stops issuing further calls.
func TestEvaluateSegmentChecksErrors(t *testing.T) {
	stopErr := errors.New("stop")
	t0 := checkTestAt(0)

	cases := []struct {
		name      string
		required  github.RequiredChecks
		stub      *checkStubGitHub
		wantKinds []string
	}{
		{
			name:      "check runs error stops evaluation",
			required:  github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub:      &checkStubGitHub{checkRunsErr: stopErr},
			wantKinds: []string{"check_runs"},
		},
		{
			name:      "commit statuses error stops evaluation",
			required:  github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			stub:      &checkStubGitHub{commitStatusesErr: stopErr},
			wantKinds: []string{"check_runs", "commit_statuses"},
		},
		{
			name:     "workflow runs error stops evaluation",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub: &checkStubGitHub{
				checkRunsData:   []github.CheckRun{checkTestRun(1, "unit", 7, 10, "completed", "success", t0)},
				workflowRunsErr: stopErr,
			},
			wantKinds: []string{"check_runs", "workflow_runs"},
		},
		{
			name:     "run jobs error stops evaluation",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub: &checkStubGitHub{
				checkRunsData: []github.CheckRun{checkTestRun(1, "unit", 7, 10, "completed", "success", t0)},
				workflowRunsData: []github.WorkflowRun{
					{ID: 100, Event: "pull_request", CheckSuiteID: 10, PullRequests: []int{42}},
				},
				runJobsErr: stopErr,
			},
			wantKinds: []string{"check_runs", "workflow_runs", "run_jobs"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := evaluateSegmentChecks(context.Background(), tc.stub, tc.required, "sha-head", 42, checkTestBranch)
			if !errors.Is(err, stopErr) {
				t.Fatalf("evaluateSegmentChecks() error = %v, want %v", err, stopErr)
			}
			if ev.State != "" || len(ev.PendingNames) != 0 || len(ev.Failures) != 0 || len(ev.Runs) != 0 || len(ev.CheckRuns) != 0 || len(ev.Statuses) != 0 {
				t.Fatalf("evaluation = %+v, want zero value", ev)
			}
			if got := checkStubKinds(tc.stub.calls()); !slices.Equal(got, tc.wantKinds) {
				t.Fatalf("call kinds = %v, want %v", got, tc.wantKinds)
			}
		})
	}
}

// TestEvaluateSegmentChecksIgnoresOtherBranchCheckRuns checks segment evaluation ignores another branch's successful check on the same head.
func TestEvaluateSegmentChecksIgnoresOtherBranchCheckRuns(t *testing.T) {
	t0 := checkTestAt(0)
	stub := &checkStubGitHub{
		checkRunsData: []github.CheckRun{
			checkTestRun(601, "check", 7, 10, "completed", "success", t0),
		},
		workflowRunsData: []github.WorkflowRun{
			{ID: 900, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
		},
	}
	required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "check", AppID: 7}}}
	ev, err := evaluateSegmentChecks(context.Background(), stub, required, "head-sha", 7, checkTestBranch)
	if err != nil {
		t.Fatalf("evaluateSegmentChecks() error = %v", err)
	}
	if ev.State != checkStateChecking || !slices.Equal(ev.PendingNames, []string{"check"}) {
		t.Fatalf("evaluation = %+v, want checking pending [check]", ev)
	}
	if len(ev.CheckRuns) != 0 || len(ev.Runs) != 0 {
		t.Fatalf("evaluation check-runs = %v runs = %v, want none", checkTestInt64sFromRuns(ev.CheckRuns), checkTestInt64sFromObservations(ev.Runs))
	}
}

// TestEvaluateSegmentChecksFiltersCheckRequestBranch checks segment evaluation keeps only check-runs from the check request branch or without a branch.
func TestEvaluateSegmentChecksFiltersCheckRequestBranch(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)
	t2 := checkTestAt(2)

	cases := []struct {
		name            string
		required        github.RequiredChecks
		checkRuns       []github.CheckRun
		workflowRuns    []github.WorkflowRun
		jobs            map[int64][]github.Job
		wantState       string
		wantPending     []string
		wantFailures    []failedCheck
		wantCheckRunIDs []int64
		wantRunIDs      []int64
	}{
		{
			name:     "declared check uses own branch failure evidence",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 7, 10, "completed", "failure", t2),
				checkTestRun(602, "unit", 7, 20, "completed", "failure", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}, URL: "https://example.test/runs/900"},
				{ID: 901, Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}, URL: "https://example.test/runs/901"},
			},
			jobs: map[int64][]github.Job{
				900: {{ID: 9001, Name: "unit", URL: "https://example.test/jobs/9001"}},
				901: {{ID: 9011, Name: "unit", URL: "https://example.test/jobs/9011"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    602,
				SuiteID:       20,
				WorkflowRunID: 901,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/9011",
				JobName:       "unit",
				JobID:         9011,
			}},
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{901},
		},
		{
			name:     "declared check passes on own branch success despite other branch failure",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 7, 10, "completed", "failure", t2),
				checkTestRun(602, "unit", 7, 20, "completed", "success", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 901, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{901},
		},
		{
			name:     "declared check stays pending while own branch check is running",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 7, 10, "completed", "success", t2),
				checkTestRun(602, "unit", 7, 20, "in_progress", "", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 901, Event: "pull_request", Status: "in_progress", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"unit"},
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{901},
		},
		{
			name:     "all true waits for own branch running check and workflow run",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(602, "check", 1, 20, "in_progress", "", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Name: "other", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 901, Name: "ci", Event: "pull_request", Status: "in_progress", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"check", "ci"},
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{901},
		},
		{
			name:     "all true stays checking when own branch check is absent",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Name: "other", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			wantState: checkStateChecking,
		},
		{
			name:     "all true ignores other branch unfinished run when own branch completed",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(601, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(602, "check", 1, 20, "completed", "success", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Name: "other", Event: "pull_request", Status: "in_progress", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 901, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{901},
		},
		{
			name:     "all true own branch failure beats newer other branch success",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(611, "unit", 1, 10, "completed", "success", t1),
				checkTestRun(612, "unit", 1, 20, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 910, Name: "other", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 911, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         1,
				CheckRunID:    612,
				SuiteID:       20,
				WorkflowRunID: 911,
				Conclusion:    "failure",
				URL:           "https://example.test/checks/612",
			}},
			wantCheckRunIDs: []int64{612},
			wantRunIDs:      []int64{911},
		},
		{
			name:     "all true own branch queued check stays checking",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(621, "unit", 1, 10, "completed", "success", t1),
				checkTestRun(622, "unit", 1, 20, "queued", "", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 920, Name: "other", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"unit"},
			wantCheckRunIDs: []int64{622},
		},
		{
			name:     "check-run without workflow run keeps participating",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(602, "unit", 7, 30, "completed", "success", t0),
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{602},
		},
		{
			name:     "empty workflow run head branch keeps existing rules",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(602, "unit", 7, 40, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 900, Event: "pull_request", Status: "completed", Conclusion: "failure", CheckSuiteID: 40, PullRequests: []int{7}, URL: "https://example.test/runs/900"},
			},
			jobs: map[int64][]github.Job{
				900: {{ID: 9001, Name: "unit", URL: "https://example.test/jobs/9001"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    602,
				SuiteID:       40,
				WorkflowRunID: 900,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/9001",
				JobName:       "unit",
				JobID:         9001,
			}},
			wantCheckRunIDs: []int64{602},
			wantRunIDs:      []int64{900},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				workflowRunsData: tc.workflowRuns,
				jobsData:         tc.jobs,
			}
			ev, err := evaluateSegmentChecks(context.Background(), stub, tc.required, "head-sha", 7, checkTestBranch)
			if err != nil {
				t.Fatalf("evaluateSegmentChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, tc.wantFailures, tc.wantCheckRunIDs, nil, tc.wantRunIDs)
		})
	}
}

// TestEvaluateSegmentChecksDeclaredBranchDiscrimination checks declared segment evaluation selects only the check request branch's latest check-runs.
func TestEvaluateSegmentChecksDeclaredBranchDiscrimination(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)

	cases := []struct {
		name            string
		checkRuns       []github.CheckRun
		workflowRuns    []github.WorkflowRun
		wantState       string
		wantPending     []string
		wantFailures    []failedCheck
		wantCheckRunIDs []int64
		wantRunIDs      []int64
	}{
		{
			name: "own older failure fails despite newer other branch success",
			checkRuns: []github.CheckRun{
				checkTestRun(701, "unit", 7, 10, "completed", "success", t1),
				checkTestRun(702, "unit", 7, 20, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 901, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 902, Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    702,
				SuiteID:       20,
				WorkflowRunID: 902,
				Conclusion:    "failure",
				URL:           "https://example.test/checks/702",
			}},
			wantCheckRunIDs: []int64{702},
			wantRunIDs:      []int64{902},
		},
		{
			name: "own older success passes despite newer other branch success",
			checkRuns: []github.CheckRun{
				checkTestRun(703, "unit", 7, 11, "completed", "success", t1),
				checkTestRun(704, "unit", 7, 21, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 903, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 11, PullRequests: []int{7}},
				{ID: 904, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: checkTestBranch, CheckSuiteID: 21, PullRequests: []int{7}},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{704},
			wantRunIDs:      []int64{904},
		},
		{
			name: "own branch missing stays checking despite other branch success",
			checkRuns: []github.CheckRun{
				checkTestRun(705, "unit", 7, 12, "completed", "success", t1),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 905, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 12, PullRequests: []int{7}},
			},
			wantState:   checkStateChecking,
			wantPending: []string{"unit"},
		},
		{
			name: "own branch in_progress stays checking despite other branch success",
			checkRuns: []github.CheckRun{
				checkTestRun(706, "unit", 7, 13, "completed", "success", t1),
				checkTestRun(707, "unit", 7, 23, "in_progress", "", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 906, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 13, PullRequests: []int{7}},
				{ID: 907, Event: "pull_request", Status: "in_progress", HeadBranch: checkTestBranch, CheckSuiteID: 23, PullRequests: []int{7}},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"unit"},
			wantCheckRunIDs: []int64{707},
			wantRunIDs:      []int64{907},
		},
		{
			name: "own branch queued stays checking despite other branch success",
			checkRuns: []github.CheckRun{
				checkTestRun(708, "unit", 7, 14, "completed", "success", t1),
				checkTestRun(709, "unit", 7, 24, "queued", "", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 908, Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 14, PullRequests: []int{7}},
				{ID: 909, Event: "pull_request", Status: "queued", HeadBranch: checkTestBranch, CheckSuiteID: 24, PullRequests: []int{7}},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"unit"},
			wantCheckRunIDs: []int64{709},
			wantRunIDs:      []int64{909},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				workflowRunsData: tc.workflowRuns,
			}
			required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}}
			ev, err := evaluateSegmentChecks(context.Background(), stub, required, "head-sha", 7, checkTestBranch)
			if err != nil {
				t.Fatalf("evaluateSegmentChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, tc.wantFailures, tc.wantCheckRunIDs, nil, tc.wantRunIDs)
		})
	}
}

// TestEvaluateSegmentChecksStatusOverrideAfterBranchFilter checks commit status comparison uses only the check request branch's retained check-run.
func TestEvaluateSegmentChecksStatusOverrideAfterBranchFilter(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)
	t2 := checkTestAt(2)
	t5 := checkTestAt(5)
	t10 := checkTestAt(10)

	ownFailure := func(appID int64) github.CheckRun {
		run := checkTestRun(802, "unit", appID, 20, "completed", "failure", t0)
		run.CompletedAt = t10
		return run
	}
	otherSuccess := func(appID int64) github.CheckRun {
		run := checkTestRun(801, "unit", appID, 10, "completed", "success", t1)
		run.CompletedAt = t2
		return run
	}

	cases := []struct {
		name     string
		required github.RequiredChecks
		otherApp int64
		ownApp   int64
	}{
		{
			name:     "all true",
			required: github.RequiredChecks{All: true},
			otherApp: 1,
			ownApp:   1,
		},
		{
			name:     "unbound declared",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit"}}},
			otherApp: 1,
			ownApp:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData: []github.CheckRun{
					otherSuccess(tc.otherApp),
					ownFailure(tc.ownApp),
				},
				statusesData: []github.CommitStatus{
					{Context: "unit", State: "success", CreatedAt: t5},
				},
				workflowRunsData: []github.WorkflowRun{
					{ID: 901, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadBranch: "feature/other", CheckSuiteID: 10, PullRequests: []int{7}},
					{ID: 902, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadBranch: checkTestBranch, CheckSuiteID: 20, PullRequests: []int{7}},
				},
			}
			ev, err := evaluateSegmentChecks(context.Background(), stub, tc.required, "head-sha", 7, checkTestBranch)
			if err != nil {
				t.Fatalf("evaluateSegmentChecks() error = %v", err)
			}
			wantFailure := failedCheck{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         tc.ownApp,
				CheckRunID:    802,
				SuiteID:       20,
				WorkflowRunID: 902,
				Conclusion:    "failure",
				URL:           "https://example.test/checks/802",
			}
			checkTestAssertEvaluation(t, ev, checkStateFailed, nil, []failedCheck{wantFailure}, []int64{802}, nil, []int64{902})
			calls := stub.calls()
			if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
				t.Fatalf("call kinds = %v, want %v", got, want)
			}
		})
	}
}

// TestEvaluateTargetChecks checks target evaluation for declared identity matching, push run mapping, full-check push suite filtering, and statuses.
func TestEvaluateTargetChecks(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)

	cases := []struct {
		name            string
		required        github.RequiredChecks
		checkRuns       []github.CheckRun
		statuses        []github.CommitStatus
		workflowRuns    []github.WorkflowRun
		jobs            map[int64][]github.Job
		wantState       string
		wantPending     []string
		wantFailures    []failedCheck
		wantCheckRunIDs []int64
		wantStatuses    []string
		wantRunIDs      []int64
	}{
		{
			name:     "declared non-push check-run failure still judges but maps no push job",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(11, "unit", 7, 10, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 100, Event: "workflow_dispatch", CheckSuiteID: 10, URL: "https://example.test/runs/100"},
			},
			jobs: map[int64][]github.Job{
				100: {{ID: 1001, Name: "unit", URL: "https://example.test/jobs/1001"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:     "check_run",
				CheckName:  "unit",
				AppID:      7,
				CheckRunID: 11,
				SuiteID:    10,
				Conclusion: "failure",
			}},
			wantCheckRunIDs: []int64{11},
		},
		{
			name:     "declared target pull_request failure maps no evidence links",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{func() github.CheckRun {
				run := checkTestRun(12, "unit", 7, 10, "completed", "failure", t0)
				run.DetailsURL = "https://example.test/pr-jobs/1011"
				return run
			}()},
			workflowRuns: []github.WorkflowRun{
				{ID: 101, Event: "pull_request", CheckSuiteID: 10, PullRequests: []int{42}, URL: "https://example.test/runs/101"},
			},
			jobs: map[int64][]github.Job{
				101: {{ID: 1011, Name: "unit", URL: "https://example.test/pr-jobs/1011"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:     "check_run",
				CheckName:  "unit",
				AppID:      7,
				CheckRunID: 12,
				SuiteID:    10,
				Conclusion: "failure",
			}},
			wantCheckRunIDs: []int64{12},
		},
		{
			name:     "declared push run maps job and evidence",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(21, "unit", 7, 20, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 200, Event: "push", CheckSuiteID: 20, URL: "https://example.test/runs/200"},
			},
			jobs: map[int64][]github.Job{
				200: {
					{ID: 2001, Name: "unit", URL: "https://example.test/jobs/2001"},
					{ID: 2002, Name: "lint", URL: "https://example.test/jobs/2002"},
				},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    21,
				SuiteID:       20,
				WorkflowRunID: 200,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/2001",
				JobName:       "unit",
				JobID:         2001,
				PushRun:       true,
			}},
			wantCheckRunIDs: []int64{21},
			wantRunIDs:      []int64{200},
		},
		{
			name:     "declared target push run without same-name job falls back to run URL",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{func() github.CheckRun {
				run := checkTestRun(22, "unit", 7, 20, "completed", "failure", t0)
				run.DetailsURL = "https://example.test/pr-jobs/2201"
				return run
			}()},
			workflowRuns: []github.WorkflowRun{
				{ID: 220, Event: "pull_request", CheckSuiteID: 20, PullRequests: []int{42}, URL: "https://example.test/runs/220"},
				{ID: 210, Event: "push", CheckSuiteID: 20, URL: "https://example.test/runs/210"},
			},
			jobs: map[int64][]github.Job{
				220: {{ID: 2201, Name: "unit", URL: "https://example.test/pr-jobs/2201"}},
				210: {{ID: 2101, Name: "build", URL: "https://example.test/jobs/2101"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    22,
				SuiteID:       20,
				WorkflowRunID: 210,
				Conclusion:    "failure",
				URL:           "https://example.test/runs/210",
				PushRun:       true,
			}},
			wantCheckRunIDs: []int64{22},
			wantRunIDs:      []int64{210},
		},
		{
			name:     "declared target push job with empty URL falls back to run URL",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{func() github.CheckRun {
				run := checkTestRun(23, "unit", 7, 20, "completed", "failure", t0)
				run.DetailsURL = "https://example.test/pr-jobs/2301"
				return run
			}()},
			workflowRuns: []github.WorkflowRun{
				{ID: 230, Event: "pull_request", CheckSuiteID: 20, PullRequests: []int{42}, URL: "https://example.test/runs/230"},
				{ID: 211, Event: "push", CheckSuiteID: 20, URL: "https://example.test/runs/211"},
			},
			jobs: map[int64][]github.Job{
				230: {{ID: 2301, Name: "unit", URL: "https://example.test/pr-jobs/2301"}},
				211: {{ID: 2111, Name: "unit", URL: ""}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    23,
				SuiteID:       20,
				WorkflowRunID: 211,
				Conclusion:    "failure",
				URL:           "https://example.test/runs/211",
				JobName:       "unit",
				JobID:         2111,
				PushRun:       true,
			}},
			wantCheckRunIDs: []int64{23},
			wantRunIDs:      []int64{211},
		},
		{
			name:     "declared target pending status stays checking",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(31, "unit", 7, 30, "completed", "success", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "pending", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 300, Event: "push", CheckSuiteID: 30},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"lint"},
			wantCheckRunIDs: []int64{31},
			wantStatuses:    []string{"lint"},
			wantRunIDs:      []int64{300},
		},
		{
			name:     "declared target commit status failure",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", TargetURL: "https://example.test/status/lint", CreatedAt: t0},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "commit_status",
				CheckName:     "lint",
				CommitContext: "lint",
				State:         "failure",
				TargetURL:     "https://example.test/status/lint",
			}},
			wantStatuses: []string{"lint"},
		},
		{
			name:     "all true target keeps push suites check-runs and all statuses",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(41, "unit", 1, 40, "completed", "success", t0),
				checkTestRun(42, "nightly", 1, 41, "completed", "failure", t0),
				checkTestRun(43, "external", 99, 0, "completed", "failure", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 400, Event: "push", Status: "completed", CheckSuiteID: 40, URL: "https://example.test/runs/400"},
				{ID: 401, Event: "schedule", Status: "completed", CheckSuiteID: 41, URL: "https://example.test/runs/401"},
			},
			jobs: map[int64][]github.Job{
				400: {{ID: 4001, Name: "unit", URL: "https://example.test/jobs/4001"}},
				401: {{ID: 4011, Name: "nightly", URL: "https://example.test/jobs/4011"}},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{41},
			wantStatuses:    []string{"deploy"},
			wantRunIDs:      []int64{400},
		},
		{
			name:     "all true target push check-run failure records evidence",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(51, "unit", 1, 50, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 500, Event: "push", Status: "completed", CheckSuiteID: 50, URL: "https://example.test/runs/500"},
			},
			jobs: map[int64][]github.Job{
				500: {{ID: 5001, Name: "unit", URL: "https://example.test/jobs/5001"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         1,
				CheckRunID:    51,
				SuiteID:       50,
				WorkflowRunID: 500,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/5001",
				JobName:       "unit",
				JobID:         5001,
				PushRun:       true,
			}},
			wantCheckRunIDs: []int64{51},
			wantRunIDs:      []int64{500},
		},
		{
			name:     "all true target excludes non-push failure when push checks and statuses pass",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(61, "nightly", 1, 60, "completed", "failure", t0),
			},
			statuses: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 600, Event: "workflow_dispatch", CheckSuiteID: 60},
			},
			jobs: map[int64][]github.Job{
				600: {{ID: 6001, Name: "nightly", URL: "https://example.test/jobs/6001"}},
			},
			wantState:    checkStatePassed,
			wantStatuses: []string{"deploy"},
		},
		{
			name:      "all true target with no checks stays checking",
			required:  github.RequiredChecks{All: true},
			wantState: checkStateChecking,
		},
		{
			name:     "all true target statuses use latest per context",
			required: github.RequiredChecks{All: true},
			statuses: []github.CommitStatus{
				{Context: "build", State: "failure", CreatedAt: t0},
				{Context: "deploy", State: "success", CreatedAt: t0},
				{Context: "build", State: "success", CreatedAt: t1},
			},
			wantState:    checkStatePassed,
			wantStatuses: []string{"build", "deploy"},
		},
		{
			name:     "declared target newer check-run overrides older commit status",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}},
			checkRuns: []github.CheckRun{
				checkTestRun(71, "lint", 1, 70, "completed", "success", t1),
			},
			statuses: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t0},
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 700, Event: "push", CheckSuiteID: 70},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{71},
			wantRunIDs:      []int64{700},
		},
		{
			name:     "declared target maps only push run for same suite",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(81, "unit", 7, 80, "completed", "failure", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 800, Event: "workflow_dispatch", CheckSuiteID: 80, URL: "https://example.test/runs/800"},
				{ID: 801, Event: "push", CheckSuiteID: 80, URL: "https://example.test/runs/801"},
			},
			jobs: map[int64][]github.Job{
				800: {{ID: 8001, Name: "unit", URL: "https://example.test/jobs/8001"}},
				801: {{ID: 8011, Name: "unit", URL: "https://example.test/jobs/8011"}},
			},
			wantState: checkStateFailed,
			wantFailures: []failedCheck{{
				Source:        "check_run",
				CheckName:     "unit",
				AppID:         7,
				CheckRunID:    81,
				SuiteID:       80,
				WorkflowRunID: 801,
				Conclusion:    "failure",
				URL:           "https://example.test/jobs/8011",
				JobName:       "unit",
				JobID:         8011,
				PushRun:       true,
			}},
			wantCheckRunIDs: []int64{81},
			wantRunIDs:      []int64{801},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				statusesData:     tc.statuses,
				workflowRunsData: tc.workflowRuns,
				jobsData:         tc.jobs,
			}
			ev, err := evaluateTargetChecks(context.Background(), stub, tc.required, "target-sha")
			if err != nil {
				t.Fatalf("evaluateTargetChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, tc.wantFailures, tc.wantCheckRunIDs, tc.wantStatuses, tc.wantRunIDs)
		})
	}
}

// TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun verifies All=true target evaluation stays checking when no check belongs to an associated push workflow run.
func TestEvaluateTargetChecksAllStaysCheckingWithoutPushRun(t *testing.T) {
	t0 := checkTestAt(0)
	cases := []struct {
		name         string
		workflowRuns []github.WorkflowRun
		jobs         map[int64][]github.Job
	}{
		{
			name: "only non-push workflow run",
			workflowRuns: []github.WorkflowRun{
				{ID: 100, Event: "workflow_dispatch", Status: "completed", CheckSuiteID: 10, URL: "https://example.test/runs/100"},
			},
			jobs: map[int64][]github.Job{
				100: {{ID: 1001, Name: "unit", URL: "https://example.test/jobs/1001"}},
			},
		},
		{
			name: "no workflow runs",
		},
		{
			name: "push workflow run without matching suite",
			workflowRuns: []github.WorkflowRun{
				{ID: 101, Event: "push", Status: "completed", CheckSuiteID: 20, URL: "https://example.test/runs/101"},
			},
			jobs: map[int64][]github.Job{
				101: {{ID: 1011, Name: "unit", URL: "https://example.test/jobs/1011"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData: []github.CheckRun{
					checkTestRun(11, "unit", 7, 10, "completed", "failure", t0),
				},
				workflowRunsData: tc.workflowRuns,
				jobsData:         tc.jobs,
			}
			ev, err := evaluateTargetChecks(context.Background(), stub, github.RequiredChecks{All: true}, "target-sha")
			if err != nil {
				t.Fatalf("evaluateTargetChecks() error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, checkStateChecking, nil, nil, nil, nil, nil)
			calls := stub.calls()
			if jobsCalls := checkStubCallsByKind(calls, "run_jobs"); len(jobsCalls) != 0 {
				t.Errorf("run_jobs calls = %+v, want none", jobsCalls)
			}
			workflowCalls := checkStubCallsByKind(calls, "workflow_runs")
			if len(workflowCalls) != 1 || !slices.Equal(workflowCalls[0].filter.Events, []string{"push"}) {
				t.Errorf("workflow_runs calls = %+v, want one push filter", workflowCalls)
			}
		})
	}
}

// TestEvaluateTargetChecksQueries checks target GitHub query filters and verifies unused commit-status and workflow-run calls are skipped.
func TestEvaluateTargetChecksQueries(t *testing.T) {
	t0 := checkTestAt(0)
	t1 := checkTestAt(1)

	t.Run("declared bound target queries required identities and push runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 7, 10, "completed", "success", t0),
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 100, Event: "push", CheckSuiteID: 10},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}}
		if _, err := evaluateTargetChecks(context.Background(), stub, required, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if checkCall.sha != "target-sha" || !slices.Equal(checkCall.checks, required.Checks) {
			t.Fatalf("CheckRuns call = %+v, want target-sha and %+v", checkCall, required.Checks)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if runCall.sha != "target-sha" || !slices.Equal(runCall.filter.Events, []string{"push"}) || !slices.Equal(runCall.filter.CheckSuites, []int64{10}) || len(runCall.filter.PullRequests) != 0 {
			t.Fatalf("WorkflowRuns call = %+v, want push event and suite 10", runCall)
		}
		if got := checkStubRunJobIDs(calls); !slices.Equal(got, []int64{100}) {
			t.Fatalf("RunJobs IDs = %v, want [100]", got)
		}
	})

	t.Run("declared unbound target reads status contexts and push runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "lint", 1, 10, "completed", "success", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "lint", State: "success", CreatedAt: t0},
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 200, Event: "push", CheckSuiteID: 10},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}}
		if _, err := evaluateTargetChecks(context.Background(), stub, required, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		if got := checkStubCallsByKind(calls, "commit_statuses")[0].contexts; !slices.Equal(got, []string{"lint"}) {
			t.Fatalf("CommitStatuses contexts = %v, want [lint]", got)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if !slices.Equal(runCall.filter.Events, []string{"push"}) || !slices.Equal(runCall.filter.CheckSuites, []int64{10}) {
			t.Fatalf("WorkflowRuns call = %+v, want push event and suite 10", runCall)
		}
	})

	t.Run("all true target reads all checks and statuses and filters push runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(2, "nightly", 1, 20, "completed", "failure", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 300, Event: "push", Status: "completed", CheckSuiteID: 10},
				{ID: 301, Event: "schedule", Status: "completed", CheckSuiteID: 20},
				{ID: 302, Event: "pull_request", Status: "completed", CheckSuiteID: 10},
			},
		}
		if _, err := evaluateTargetChecks(context.Background(), stub, github.RequiredChecks{All: true}, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		checkCall := checkStubCallsByKind(calls, "check_runs")[0]
		if checkCall.sha != "target-sha" || len(checkCall.checks) != 0 {
			t.Fatalf("CheckRuns call = %+v, want target-sha and empty filter", checkCall)
		}
		statusCall := checkStubCallsByKind(calls, "commit_statuses")[0]
		if statusCall.sha != "target-sha" || len(statusCall.contexts) != 0 {
			t.Fatalf("CommitStatuses call = %+v, want target-sha and empty contexts", statusCall)
		}
		runCall := checkStubCallsByKind(calls, "workflow_runs")[0]
		if runCall.sha != "target-sha" || !slices.Equal(runCall.filter.Events, []string{"push"}) || !slices.Equal(runCall.filter.CheckSuites, []int64{10, 20}) || len(runCall.filter.PullRequests) != 0 {
			t.Fatalf("WorkflowRuns call = %+v, want push event and suites 10,20", runCall)
		}
		if got := checkStubRunJobIDs(calls); !slices.Equal(got, []int64{300}) {
			t.Fatalf("RunJobs IDs = %v, want [300]", got)
		}
	})

	t.Run("all true target with no check-runs skips workflow runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			statusesData: []github.CommitStatus{
				{Context: "deploy", State: "success", CreatedAt: t0},
			},
		}
		if _, err := evaluateTargetChecks(context.Background(), stub, github.RequiredChecks{All: true}, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
		if got := checkStubCallsByKind(calls, "commit_statuses")[0].contexts; len(got) != 0 {
			t.Fatalf("CommitStatuses contexts = %v, want empty", got)
		}
	})

	t.Run("declared target missing check skips commit statuses and workflow runs", func(t *testing.T) {
		stub := &checkStubGitHub{}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}}
		if _, err := evaluateTargetChecks(context.Background(), stub, required, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
	})

	t.Run("declared target newer commit status skips workflow runs", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(1, "lint", 1, 10, "completed", "success", t0),
			},
			statusesData: []github.CommitStatus{
				{Context: "lint", State: "failure", CreatedAt: t1},
			},
		}
		required := github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "lint"}}}
		if _, err := evaluateTargetChecks(context.Background(), stub, required, "target-sha"); err != nil {
			t.Fatalf("evaluateTargetChecks() error = %v", err)
		}
		calls := stub.calls()
		if got, want := checkStubKinds(calls), []string{"check_runs", "commit_statuses"}; !slices.Equal(got, want) {
			t.Fatalf("call kinds = %v, want %v", got, want)
		}
	})
}

// TestEvaluateTargetChecksErrors checks target evaluation propagates GitHub errors and stops issuing further calls.
func TestEvaluateTargetChecksErrors(t *testing.T) {
	stopErr := errors.New("stop")
	t0 := checkTestAt(0)

	cases := []struct {
		name      string
		required  github.RequiredChecks
		stub      *checkStubGitHub
		wantKinds []string
	}{
		{
			name:      "check runs error stops evaluation",
			required:  github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub:      &checkStubGitHub{checkRunsErr: stopErr},
			wantKinds: []string{"check_runs"},
		},
		{
			name:      "commit statuses error stops evaluation",
			required:  github.RequiredChecks{All: true},
			stub:      &checkStubGitHub{commitStatusesErr: stopErr},
			wantKinds: []string{"check_runs", "commit_statuses"},
		},
		{
			name:     "workflow runs error stops evaluation",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub: &checkStubGitHub{
				checkRunsData:   []github.CheckRun{checkTestRun(1, "unit", 7, 10, "completed", "success", t0)},
				workflowRunsErr: stopErr,
			},
			wantKinds: []string{"check_runs", "workflow_runs"},
		},
		{
			name:     "run jobs error stops evaluation",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			stub: &checkStubGitHub{
				checkRunsData: []github.CheckRun{checkTestRun(1, "unit", 7, 10, "completed", "success", t0)},
				workflowRunsData: []github.WorkflowRun{
					{ID: 100, Event: "push", CheckSuiteID: 10},
				},
				runJobsErr: stopErr,
			},
			wantKinds: []string{"check_runs", "workflow_runs", "run_jobs"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := evaluateTargetChecks(context.Background(), tc.stub, tc.required, "target-sha")
			if !errors.Is(err, stopErr) {
				t.Fatalf("evaluateTargetChecks() error = %v, want %v", err, stopErr)
			}
			if ev.State != "" || len(ev.PendingNames) != 0 || len(ev.Failures) != 0 || len(ev.Runs) != 0 || len(ev.CheckRuns) != 0 || len(ev.Statuses) != 0 {
				t.Fatalf("evaluation = %+v, want zero value", ev)
			}
			if got := checkStubKinds(tc.stub.calls()); !slices.Equal(got, tc.wantKinds) {
				t.Fatalf("call kinds = %v, want %v", got, tc.wantKinds)
			}
		})
	}
}

// TestAllChecksWaitForIncompleteWorkflowRuns checks that All=true stays checking while any associated workflow run is unfinished, while declared checks ignore unrelated workflow jobs.
func TestEvaluateAllChecksWaitForIncompleteWorkflowRuns(t *testing.T) {
	t0 := checkTestAt(0)

	cases := []struct {
		name            string
		target          bool
		required        github.RequiredChecks
		checkRuns       []github.CheckRun
		workflowRuns    []github.WorkflowRun
		pr              int
		wantState       string
		wantPending     []string
		wantCheckRunIDs []int64
		wantRunIDs      []int64
	}{
		{
			name:     "segment all true in_progress workflow run stays checking",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(11, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 100, Name: "ci", Event: "pull_request", Status: "in_progress", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"ci"},
			wantCheckRunIDs: []int64{11},
			wantRunIDs:      []int64{100},
		},
		{
			name:     "segment all true queued workflow run stays checking",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(12, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 101, Name: "ci", Event: "pull_request", Status: "queued", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"ci"},
			wantCheckRunIDs: []int64{12},
			wantRunIDs:      []int64{101},
		},
		{
			name:     "segment all true completed workflow run passes",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(13, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 102, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{13},
			wantRunIDs:      []int64{102},
		},
		{
			name:     "segment all true completed workflow run conclusion does not override check-run success",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(14, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 103, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{14},
			wantRunIDs:      []int64{103},
		},
		{
			name:     "segment all true waits for every workflow run",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(15, "unit", 1, 10, "completed", "success", t0),
				checkTestRun(16, "lint", 1, 11, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 104, Name: "build", Event: "pull_request", Status: "completed", Conclusion: "success", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 105, Name: "e2e", Event: "pull_request", Status: "in_progress", CheckSuiteID: 11, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"e2e"},
			wantCheckRunIDs: []int64{15, 16},
			wantRunIDs:      []int64{104, 105},
		},
		{
			name:     "segment all true empty workflow run name uses id fallback",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(17, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 106, Event: "pull_request", Status: "in_progress", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"workflow run 106"},
			wantCheckRunIDs: []int64{17},
			wantRunIDs:      []int64{106},
		},
		{
			name:     "segment all true counts unfinished workflow run once",
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(18, "unit", 1, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 107, Name: "ci", Event: "pull_request", Status: "in_progress", CheckSuiteID: 10, PullRequests: []int{7}},
				{ID: 107, Name: "ci", Event: "pull_request", Status: "in_progress", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStateChecking,
			wantPending:     []string{"ci"},
			wantCheckRunIDs: []int64{18},
			wantRunIDs:      []int64{107},
		},
		{
			name:     "declared checks ignore unfinished workflow run",
			required: github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}}},
			checkRuns: []github.CheckRun{
				checkTestRun(19, "unit", 7, 10, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 108, Name: "ci", Event: "pull_request", Status: "in_progress", CheckSuiteID: 10, PullRequests: []int{7}},
			},
			pr:              7,
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{19},
			wantRunIDs:      []int64{108},
		},
		{
			name:     "target all true in_progress workflow run stays checking",
			target:   true,
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(21, "unit", 1, 20, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 200, Name: "ci", Event: "push", Status: "in_progress", CheckSuiteID: 20},
			},
			wantState:       checkStateChecking,
			wantPending:     []string{"ci"},
			wantCheckRunIDs: []int64{21},
			wantRunIDs:      []int64{200},
		},
		{
			name:     "target all true completed workflow run passes",
			target:   true,
			required: github.RequiredChecks{All: true},
			checkRuns: []github.CheckRun{
				checkTestRun(22, "unit", 1, 20, "completed", "success", t0),
			},
			workflowRuns: []github.WorkflowRun{
				{ID: 201, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", CheckSuiteID: 20},
			},
			wantState:       checkStatePassed,
			wantCheckRunIDs: []int64{22},
			wantRunIDs:      []int64{201},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &checkStubGitHub{
				checkRunsData:    tc.checkRuns,
				workflowRunsData: tc.workflowRuns,
			}
			var ev checkEvaluation
			var err error
			if tc.target {
				ev, err = evaluateTargetChecks(context.Background(), stub, tc.required, "head-sha")
			} else {
				ev, err = evaluateSegmentChecks(context.Background(), stub, tc.required, "head-sha", tc.pr, checkTestBranch)
			}
			if err != nil {
				t.Fatalf("evaluation error = %v", err)
			}
			checkTestAssertEvaluation(t, ev, tc.wantState, tc.wantPending, nil, tc.wantCheckRunIDs, nil, tc.wantRunIDs)
		})
	}
}

// TestCheckVerdictConclusionClassification checks workflow conclusion verdicts and passing conclusions.
func TestCheckVerdictConclusionClassification(t *testing.T) {
	verdicts := map[string]string{
		"success":          checkVerdictPassed,
		"SUCCESS":          checkVerdictPassed,
		" success ":        checkVerdictPassed,
		"failure":          checkVerdictFailed,
		"timed_out":        checkVerdictFailed,
		"cancelled":        checkVerdictFailed,
		"startup_failure":  checkVerdictFailed,
		"action_required":  checkVerdictFailed,
		"error":            checkVerdictFailed,
		"neutral":          checkVerdictOther,
		"skipped":          checkVerdictOther,
		"stale":            checkVerdictOther,
		"":                 checkVerdictOther,
		"pending":          checkVerdictOther,
		"in_progress":      checkVerdictOther,
		"unexpected value": checkVerdictOther,
	}
	for conclusion, want := range verdicts {
		if got := checkConclusionVerdict(conclusion); got != want {
			t.Errorf("checkConclusionVerdict(%q) = %q, want %q", conclusion, got, want)
		}
	}

	passes := map[string]bool{
		"success":         true,
		"neutral":         true,
		"skipped":         true,
		"failure":         false,
		"timed_out":       false,
		"cancelled":       false,
		"startup_failure": false,
		"action_required": false,
		"error":           false,
		"":                false,
		"pending":         false,
	}
	for conclusion, want := range passes {
		if got := checkConclusionPasses(conclusion); got != want {
			t.Errorf("checkConclusionPasses(%q) = %v, want %v", conclusion, got, want)
		}
	}
}

// TestCheckVerdictJSONListAndObservationTimeHelpers checks shared observation encoding and UTC time helpers.
func TestCheckVerdictJSONListAndObservationTimeHelpers(t *testing.T) {
	if got := checkJSONStringList(nil); got != "[]" {
		t.Errorf("checkJSONStringList(nil) = %q, want []", got)
	}
	if got := checkJSONStringList([]string{}); got != "[]" {
		t.Errorf("checkJSONStringList(empty) = %q, want []", got)
	}
	if got := checkJSONStringList([]string{"unit", "lint"}); got != `["unit","lint"]` {
		t.Errorf("checkJSONStringList(values) = %q, want [\"unit\",\"lint\"]", got)
	}
	if got := checkJSONStringList([]string{`a"b`}); got != `["a\"b"]` {
		t.Errorf("checkJSONStringList(escaped) = %q, want JSON-escaped value", got)
	}

	if nonNil := nonNilStrings(nil); nonNil == nil || len(nonNil) != 0 {
		t.Errorf("nonNilStrings(nil) = %#v, want non-nil empty slice", nonNil)
	}
	values := []string{"unit"}
	if nonNil := nonNilStrings(values); len(nonNil) != 1 || nonNil[0] != "unit" {
		t.Errorf("nonNilStrings(values) = %#v, want [unit]", nonNil)
	}

	if got := utcTimePtrIfSet(time.Time{}); got != nil {
		t.Errorf("utcTimePtrIfSet(zero) = %v, want nil", got)
	}
	zone := time.FixedZone("UTC+8", 8*3600)
	local := time.Date(2026, 12, 14, 17, 0, 0, 123, zone)
	got := utcTimePtrIfSet(local)
	if got == nil {
		t.Fatal("utcTimePtrIfSet(local) = nil, want a time pointer")
	}
	if got.Location() != time.UTC {
		t.Errorf("utcTimePtrIfSet(local) location = %v, want UTC", got.Location())
	}
	if !got.Equal(local) {
		t.Errorf("utcTimePtrIfSet(local) = %v, want instant %v", got, local)
	}
	if local.Location() != zone {
		t.Errorf("utcTimePtrIfSet mutated the input location to %v", local.Location())
	}
}

// TestRequiredChecksDedupOrderAndEmptyFallback checks required-check deduplication, ordering and empty-declaration fallback to all checks.
func TestRequiredChecksDedupOrderAndEmptyFallback(t *testing.T) {
	if got := uniqueRequiredChecks(nil); got != nil {
		t.Errorf("uniqueRequiredChecks(nil) = %#v, want nil", got)
	}
	if got := uniqueRequiredChecks([]github.RequiredCheck{}); got != nil {
		t.Errorf("uniqueRequiredChecks(empty) = %#v, want nil", got)
	}
	checks := []github.RequiredCheck{
		{Context: "lint"},
		{Context: "unit", AppID: 7},
		{Context: "lint"},
		{Context: "unit", AppID: 7},
		{Context: "unit", AppID: 8},
	}
	want := []github.RequiredCheck{
		{Context: "lint"},
		{Context: "unit", AppID: 7},
		{Context: "unit", AppID: 8},
	}
	if got := uniqueRequiredChecks(checks); !slices.Equal(got, want) {
		t.Errorf("uniqueRequiredChecks() = %#v, want %#v", got, want)
	}
	if got, wantUnbound := unboundRequiredContexts(checks), []string{"lint"}; !slices.Equal(got, wantUnbound) {
		t.Errorf("unboundRequiredContexts() = %#v, want %#v", got, wantUnbound)
	}

	t0 := checkTestAt(0)
	t1 := checkTestAt(1)
	runs := []github.CheckRun{
		checkTestRun(1, "lint", 1, 10, "completed", "failure", t0),
		checkTestRun(2, "unit", 1, 11, "completed", "success", t0),
		checkTestRun(3, "lint", 1, 12, "completed", "success", t1),
	}
	latest := latestCheckRunsByName(runs)
	if got := checkTestInt64sFromRuns(latest); !slices.Equal(got, []int64{3, 2}) {
		t.Errorf("latestCheckRunsByName() IDs = %v, want [3 2]", got)
	}

	stub := &checkStubGitHub{
		checkRunsData: []github.CheckRun{
			checkTestRun(11, "unit", 1, 10, "completed", "success", t0),
		},
		statusesData: []github.CommitStatus{
			{Context: "deploy", State: "success", CreatedAt: t0},
		},
		workflowRunsData: []github.WorkflowRun{
			{ID: 100, Event: "pull_request", Status: "completed", CheckSuiteID: 10, PullRequests: []int{7}},
		},
	}
	ev, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{}, "head-sha", 7, checkTestBranch)
	if err != nil {
		t.Fatalf("evaluateSegmentChecks() error = %v", err)
	}
	checkTestAssertEvaluation(t, ev, checkStatePassed, nil, nil, []int64{11}, []string{"deploy"}, []int64{100})
	calls := stub.calls()
	if got, wantKinds := checkStubKinds(calls), []string{"check_runs", "commit_statuses", "workflow_runs", "run_jobs"}; !slices.Equal(got, wantKinds) {
		t.Fatalf("call kinds = %v, want %v", got, wantKinds)
	}
	if got := checkStubCallsByKind(calls, "check_runs")[0].checks; len(got) != 0 {
		t.Errorf("CheckRuns filter = %#v, want empty for all-checks fallback", got)
	}
	if got := checkStubCallsByKind(calls, "commit_statuses")[0].contexts; len(got) != 0 {
		t.Errorf("CommitStatuses contexts = %#v, want all for all-checks fallback", got)
	}
}

// TestCheckEvaluationMissingCheckRows checks missing required checks stay pending and still surface known failures.
func TestCheckEvaluationMissingCheckRows(t *testing.T) {
	t0 := checkTestAt(0)

	t.Run("missing bound check", func(t *testing.T) {
		stub := &checkStubGitHub{}
		ev, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{
			Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}},
		}, "head-sha", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		checkTestAssertEvaluation(t, ev, checkStateChecking, []string{"unit"}, nil, nil, nil, nil)
		if got, wantKinds := checkStubKinds(stub.calls()), []string{"check_runs"}; !slices.Equal(got, wantKinds) {
			t.Errorf("call kinds = %v, want %v", got, wantKinds)
		}
	})

	t.Run("missing unbound check", func(t *testing.T) {
		stub := &checkStubGitHub{}
		ev, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{
			Checks: []github.RequiredCheck{{Context: "lint"}},
		}, "head-sha", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		checkTestAssertEvaluation(t, ev, checkStateChecking, []string{"lint"}, nil, nil, nil, nil)
		calls := stub.calls()
		if got, wantKinds := checkStubKinds(calls), []string{"check_runs", "commit_statuses"}; !slices.Equal(got, wantKinds) {
			t.Errorf("call kinds = %v, want %v", got, wantKinds)
		}
		if got := checkStubCallsByKind(calls, "commit_statuses")[0].contexts; !slices.Equal(got, []string{"lint"}) {
			t.Errorf("CommitStatuses contexts = %v, want [lint]", got)
		}
	})

	t.Run("all true with no observed checks", func(t *testing.T) {
		stub := &checkStubGitHub{}
		ev, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{All: true}, "head-sha", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		checkTestAssertEvaluation(t, ev, checkStateChecking, nil, nil, nil, nil, nil)
		if got, wantKinds := checkStubKinds(stub.calls()), []string{"check_runs", "commit_statuses"}; !slices.Equal(got, wantKinds) {
			t.Errorf("call kinds = %v, want %v", got, wantKinds)
		}
	})

	t.Run("missing check remains pending beside a failure", func(t *testing.T) {
		stub := &checkStubGitHub{
			checkRunsData: []github.CheckRun{
				checkTestRun(61, "unit", 7, 60, "completed", "failure", t0),
			},
			workflowRunsData: []github.WorkflowRun{
				{ID: 600, Event: "pull_request", CheckSuiteID: 60, PullRequests: []int{42}, URL: "https://example.test/runs/600"},
			},
			jobsData: map[int64][]github.Job{
				600: {{ID: 6001, Name: "unit", URL: "https://example.test/jobs/6001"}},
			},
		}
		ev, err := evaluateSegmentChecks(context.Background(), stub, github.RequiredChecks{
			Checks: []github.RequiredCheck{{Context: "unit", AppID: 7}, {Context: "lint", AppID: 7}},
		}, "head-sha", 42, checkTestBranch)
		if err != nil {
			t.Fatalf("evaluateSegmentChecks() error = %v", err)
		}
		checkTestAssertEvaluation(t, ev, checkStateChecking, []string{"lint"}, []failedCheck{{
			Source:        "check_run",
			CheckName:     "unit",
			AppID:         7,
			CheckRunID:    61,
			SuiteID:       60,
			WorkflowRunID: 600,
			Conclusion:    "failure",
			URL:           "https://example.test/jobs/6001",
			JobName:       "unit",
			JobID:         6001,
		}}, []int64{61}, nil, []int64{600})
	})
}

// TestCheckObservationRowsProjectScope checks check-run row generation and project-scoped persistence.
func TestCheckObservationRowsProjectScope(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	segA := storeTestSegmentRow(storeTestRepoA, "main", "train/checks/a")
	segA.State = "checking"
	if err := st.insertSegment(db, &segA); err != nil {
		t.Fatalf("inserting segment A: %v", err)
	}
	segB := storeTestSegmentRow(storeTestRepoB, "main", "train/checks/b")
	segB.State = "checking"
	if err := st.insertSegment(db, &segB); err != nil {
		t.Fatalf("inserting segment B: %v", err)
	}
	runA := runRow{
		Repo:        storeTestRepoA,
		SegmentID:   segA.ID,
		GitHubRunID: 9001,
		RunAttempt:  1,
		URL:         "https://example.test/runs/9001",
		Verdict:     checkVerdictFailed,
	}
	if err := st.insertRun(db, &runA); err != nil {
		t.Fatalf("inserting run A: %v", err)
	}

	zone := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 14, 17, 0, 0, 0, zone)
	completed := started.Add(2 * time.Minute)
	checkRuns := []github.CheckRun{
		{ID: 501, Name: "unit", AppID: 7, Status: "completed", Conclusion: "failure", CheckSuiteID: 10, StartedAt: started, CompletedAt: completed},
		{ID: 502, Name: "lint", AppID: 7, Status: "in_progress", CheckSuiteID: 20, StartedAt: started},
	}
	suiteRunIDs := map[int64]int64{10: runA.ID}
	skipSuites := map[int64]bool{20: true}

	rows := observationCheckRunRows(storeTestRepoA, segA.ID, checkRuns, suiteRunIDs, skipSuites)
	if len(rows) != 1 {
		t.Fatalf("observationCheckRunRows() len = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Repo != storeTestRepoA || got.SegmentID != segA.ID || got.CheckRunID != 501 || got.Name != "unit" || got.AppID != 7 || got.Conclusion != "failure" || got.State != "completed" {
		t.Errorf("generated check-run row = %+v", got)
	}
	if got.RunID == nil || *got.RunID != runA.ID {
		t.Errorf("generated check-run RunID = %v, want %d", got.RunID, runA.ID)
	}
	if got.Started == nil || got.Started.Location() != time.UTC || !got.Started.Equal(started) {
		t.Errorf("generated check-run Started = %v, want %v in UTC", got.Started, started)
	}
	if got.Completed == nil || got.Completed.Location() != time.UTC || !got.Completed.Equal(completed) {
		t.Errorf("generated check-run Completed = %v, want %v in UTC", got.Completed, completed)
	}

	unskipped := observationCheckRunRows(storeTestRepoA, segA.ID, checkRuns, suiteRunIDs, nil)
	if len(unskipped) != 2 {
		t.Fatalf("unskipped rows len = %d, want 2", len(unskipped))
	}
	if unskipped[1].CheckRunID != 502 || unskipped[1].RunID != nil || unskipped[1].Completed != nil || unskipped[1].State != "in_progress" {
		t.Errorf("unskipped second row = %+v", unskipped[1])
	}

	if err := upsertObservationCheckRuns(db, st, storeTestRepoA, segA.ID, checkRuns, suiteRunIDs, nil); err != nil {
		t.Fatalf("upsertObservationCheckRuns(A): %v", err)
	}
	storedA, found, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil || !found {
		t.Fatalf("loading check run 501 in repo A: found=%v err=%v", found, err)
	}
	if storedA.SegmentID != segA.ID || storedA.Name != "unit" || storedA.Conclusion != "failure" || storedA.State != "completed" {
		t.Errorf("stored check run A = %+v", storedA)
	}
	if storedA.RunID == nil || *storedA.RunID != runA.ID {
		t.Errorf("stored check run A RunID = %v, want %d", storedA.RunID, runA.ID)
	}
	if storedA.Started == nil || storedA.Started.Location() != time.UTC || !storedA.Started.Equal(started) {
		t.Errorf("stored check run A Started = %v, want %v in UTC", storedA.Started, started)
	}
	if _, leaked, leakErr := st.checkRunByID(db, storeTestRepoB, 501); leakErr != nil || leaked {
		t.Errorf("check run 501 leaked into repo B: found=%v err=%v", leaked, leakErr)
	}

	sharedRun := github.CheckRun{ID: 501, Name: "unit", AppID: 7, Status: "completed", Conclusion: "success", CheckSuiteID: 30, StartedAt: started, CompletedAt: completed}
	if upsertErr := upsertObservationCheckRuns(db, st, storeTestRepoB, segB.ID, []github.CheckRun{sharedRun}, nil, nil); upsertErr != nil {
		t.Fatalf("upsertObservationCheckRuns(B): %v", upsertErr)
	}
	storedB, foundB, err := st.checkRunByID(db, storeTestRepoB, 501)
	if err != nil || !foundB || storedB.SegmentID != segB.ID || storedB.Conclusion != "success" || storedB.Repo != storeTestRepoB {
		t.Fatalf("stored check run B = %+v found=%v err=%v", storedB, foundB, err)
	}
	stillA, _, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil || stillA.Conclusion != "failure" {
		t.Errorf("stored check run A changed after repo B upsert: %+v err=%v", stillA, err)
	}

	updated := sharedRun
	updated.Conclusion = "failure"
	if updateErr := upsertObservationCheckRuns(db, st, storeTestRepoA, segA.ID, []github.CheckRun{updated}, suiteRunIDs, nil); updateErr != nil {
		t.Fatalf("updating check run A: %v", updateErr)
	}
	reloadedA, _, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil {
		t.Fatalf("reloading updated check run A: %v", err)
	}
	if reloadedA.ID != storedA.ID || reloadedA.Conclusion != "failure" {
		t.Errorf("updated check run A = %+v, want same id %d and conclusion failure", reloadedA, storedA.ID)
	}
	var count int64
	if countErr := db.Table("train_check_runs").Where("repo = ? AND check_run_id = ?", storeTestRepoA, 501).Count(&count).Error; countErr != nil {
		t.Fatalf("counting check runs: %v", countErr)
	}
	if count != 1 {
		t.Errorf("repo A check run 501 row count = %d, want 1", count)
	}

	if ownerErr := upsertObservationCheckRuns(db, st, storeTestRepoB, segA.ID, []github.CheckRun{
		{ID: 503, Name: "lint", AppID: 7, Status: "completed", Conclusion: "success"},
	}, nil, nil); ownerErr == nil {
		t.Fatal("upsertObservationCheckRuns with repo B and repo A segment succeeded, want ownership error")
	}
	if _, leaked, leakErr := st.checkRunByID(db, storeTestRepoB, 503); leakErr != nil || leaked {
		t.Errorf("ownership failure leaked check run 503 into repo B: found=%v err=%v", leaked, leakErr)
	}
	if nilStoreErr := upsertObservationCheckRuns(db, nil, storeTestRepoA, segA.ID, checkRuns, suiteRunIDs, nil); nilStoreErr == nil {
		t.Error("upsertObservationCheckRuns with nil store succeeded, want error")
	}
}

// TestCheckObservationDataShape checks the shared check observation value carries run metadata and failure lists.
func TestCheckObservationDataShape(t *testing.T) {
	started := checkTestAt(0)
	ended := checkTestAt(1)
	row := runRow{
		ID:          9,
		Repo:        storeTestRepoA,
		SegmentID:   3,
		GitHubRunID: 100,
		RunAttempt:  2,
		URL:         "https://example.test/runs/100",
		Started:     &started,
		Ended:       &ended,
		Verdict:     checkVerdictFailed,
		Conclusion:  "failure",
		FailedJobs:  checkJSONStringList([]string{"unit"}),
		FailedTests: checkJSONStringList([]string{"TestA"}),
	}
	data := checkObservationData{
		obs: runObservation{
			Run:  github.WorkflowRun{ID: 100, RunAttempt: 2, Status: "completed", Conclusion: "failure"},
			Jobs: []github.Job{{ID: 1001, Name: "unit", Conclusion: "failure"}},
			Push: true,
		},
		attempt:     2,
		row:         row,
		started:     &started,
		ended:       &ended,
		finished:    true,
		failedJobs:  []string{"unit"},
		failedTests: []string{"TestA"},
	}
	if data.attempt != 2 || !data.finished || !data.obs.Push || data.obs.Run.ID != 100 || len(data.obs.Jobs) != 1 {
		t.Errorf("checkObservationData metadata = %+v", data)
	}
	if data.row.ID != 9 || data.row.Conclusion != "failure" || !data.started.Equal(started) || !data.ended.Equal(ended) {
		t.Errorf("checkObservationData row/times = %+v", data)
	}
	if !slices.Equal(data.failedJobs, []string{"unit"}) || !slices.Equal(data.failedTests, []string{"TestA"}) {
		t.Errorf("checkObservationData failures = jobs %v tests %v", data.failedJobs, data.failedTests)
	}
}

// TestL0CheckConclusionPasses checks the case-sensitive passing conclusion boundaries.
func TestL0CheckConclusionPasses(t *testing.T) {
	cases := []struct {
		conclusion string
		want       bool
	}{
		{conclusion: "stale", want: false},
		{conclusion: "SUCCESS", want: false},
		{conclusion: "successful", want: false},
	}
	for _, tc := range cases {
		if got := checkConclusionPasses(tc.conclusion); got != tc.want {
			t.Errorf("checkConclusionPasses(%q) = %v, want %v", tc.conclusion, got, tc.want)
		}
	}
}

// TestL0CheckOutcomeVerdict checks outcome aggregation across pending, passing,
// failing, timed-out, and empty-conclusion runs and commit statuses.
func TestL0CheckOutcomeVerdict(t *testing.T) {
	passingRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 1, Name: "unit", Status: "completed", Conclusion: "success"}}
	neutralRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 2, Name: "lint", Status: "completed", Conclusion: "neutral"}}
	skippedRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 3, Name: "docs", Status: "completed", Conclusion: "skipped"}}
	failingRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 11, Name: "unit", Status: "completed", Conclusion: "failure", AppID: 501}}
	timedOutRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 12, Name: "integration", Status: "completed", Conclusion: "timed_out", AppID: 502}}
	emptyConclusionRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 13, Name: "odd", Status: "completed", Conclusion: ""}}
	inProgressRun := checkOutcome{hasRun: true, run: github.CheckRun{ID: 14, Name: "slow", Status: "in_progress", Conclusion: ""}}
	failedStatus := checkOutcome{hasStatus: true, status: github.CommitStatus{Context: "ci/context", State: "failure", TargetURL: "https://example.test/status"}}
	erroredStatus := checkOutcome{hasStatus: true, status: github.CommitStatus{Context: "ci/error", State: "error"}}
	pendingStatus := checkOutcome{hasStatus: true, status: github.CommitStatus{Context: "ci/pending", State: "pending"}}
	successStatus := checkOutcome{hasStatus: true, status: github.CommitStatus{Context: "ci/ok", State: "success"}}

	type wantFailure struct {
		source     string
		checkName  string
		appID      int64
		checkRunID int64
		context    string
		state      string
		conclusion string
	}
	cases := []struct {
		name        string
		outcomes    []checkOutcome
		wantState   string
		wantPending []string
		wantFailed  []wantFailure
	}{
		{name: "all passing runs", outcomes: []checkOutcome{passingRun, neutralRun, skippedRun}, wantState: checkStatePassed},
		{name: "empty outcomes", outcomes: nil, wantState: checkStateChecking},
		{name: "named pending check", outcomes: []checkOutcome{{pendingName: "lint"}}, wantState: checkStateChecking, wantPending: []string{"lint"}},
		{name: "incomplete run", outcomes: []checkOutcome{inProgressRun}, wantState: checkStateChecking, wantPending: []string{"slow"}},
		{name: "completed failure run", outcomes: []checkOutcome{failingRun}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "check_run", checkName: "unit", appID: 501, checkRunID: 11, conclusion: "failure"}}},
		{name: "completed timed out run", outcomes: []checkOutcome{timedOutRun}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "check_run", checkName: "integration", appID: 502, checkRunID: 12, conclusion: "timed_out"}}},
		{name: "completed empty conclusion", outcomes: []checkOutcome{emptyConclusionRun}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "check_run", checkName: "odd", checkRunID: 13, conclusion: ""}}},
		{name: "successful commit status", outcomes: []checkOutcome{successStatus}, wantState: checkStatePassed},
		{name: "pending commit status", outcomes: []checkOutcome{pendingStatus}, wantState: checkStateChecking, wantPending: []string{"ci/pending"}},
		{name: "failed commit status", outcomes: []checkOutcome{failedStatus}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "commit_status", checkName: "ci/context", context: "ci/context", state: "failure"}}},
		{name: "errored commit status", outcomes: []checkOutcome{erroredStatus}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "commit_status", checkName: "ci/error", context: "ci/error", state: "error"}}},
		{name: "pending dominates failure", outcomes: []checkOutcome{failingRun, pendingStatus}, wantState: checkStateChecking, wantPending: []string{"ci/pending"}, wantFailed: []wantFailure{{source: "check_run", checkName: "unit", appID: 501, checkRunID: 11, conclusion: "failure"}}},
		{name: "failure dominates pass", outcomes: []checkOutcome{passingRun, failedStatus}, wantState: checkStateFailed, wantFailed: []wantFailure{{source: "commit_status", checkName: "ci/context", context: "ci/context", state: "failure"}}},
		{name: "both failure sources kept", outcomes: []checkOutcome{failingRun, erroredStatus}, wantState: checkStateFailed, wantFailed: []wantFailure{
			{source: "check_run", checkName: "unit", appID: 501, checkRunID: 11, conclusion: "failure"},
			{source: "commit_status", checkName: "ci/error", context: "ci/error", state: "error"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := checkEvaluation{}
			evaluateOutcomes(&ev, tc.outcomes, nil, false)
			if ev.State != tc.wantState {
				t.Fatalf("evaluateOutcomes() state = %q, want %q", ev.State, tc.wantState)
			}
			if ev.PendingCount != len(ev.PendingNames) {
				t.Fatalf("PendingCount = %d, len(PendingNames) = %d", ev.PendingCount, len(ev.PendingNames))
			}
			if !slices.Equal(ev.PendingNames, tc.wantPending) {
				t.Fatalf("PendingNames = %v, want %v", ev.PendingNames, tc.wantPending)
			}
			if len(ev.Failures) != len(tc.wantFailed) {
				t.Fatalf("Failures = %+v, want %d entries", ev.Failures, len(tc.wantFailed))
			}
			for i, want := range tc.wantFailed {
				got := ev.Failures[i]
				if got.Source != want.source || got.CheckName != want.checkName || got.AppID != want.appID ||
					got.CheckRunID != want.checkRunID || got.CommitContext != want.context ||
					got.State != want.state || got.Conclusion != want.conclusion {
					t.Fatalf("Failures[%d] = %+v, want %+v", i, got, want)
				}
			}
		})
	}
}

// TestL0RequiredCheckIdentity checks the missing required-check identity
// boundaries: unbound/bound same context, nil, only-bound, and empty context.
func TestL0RequiredCheckIdentity(t *testing.T) {
	t.Run("unique", func(t *testing.T) {
		cases := []struct {
			name string
			in   []github.RequiredCheck
			want []github.RequiredCheck
		}{
			{name: "unbound and bound same context kept", in: []github.RequiredCheck{{Context: "test"}, {Context: "test", AppID: 3}}, want: []github.RequiredCheck{{Context: "test"}, {Context: "test", AppID: 3}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := uniqueRequiredChecks(tc.in)
				if !slices.Equal(got, tc.want) {
					t.Fatalf("uniqueRequiredChecks() = %v, want %v", got, tc.want)
				}
			})
		}
	})
	t.Run("unbound", func(t *testing.T) {
		cases := []struct {
			name string
			in   []github.RequiredCheck
			want []string
		}{
			{name: "nil", in: nil, want: nil},
			{name: "only bound", in: []github.RequiredCheck{{Context: "test", AppID: 7}}, want: nil},
			{name: "mixed order and dedupe", in: []github.RequiredCheck{{Context: "ci", AppID: 7}, {Context: "test"}, {Context: "lint"}, {Context: "test"}}, want: []string{"test", "lint"}},
			{name: "empty context unbound kept", in: []github.RequiredCheck{{Context: "", AppID: 0}}, want: []string{""}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := unboundRequiredContexts(tc.in)
				if !slices.Equal(got, tc.want) {
					t.Fatalf("unboundRequiredContexts() = %v, want %v", got, tc.want)
				}
			})
		}
	})
}

// TestL0LatestCheckRunSelection checks latest check-run selection by name, app, start time, and id.
func TestL0LatestCheckRunSelection(t *testing.T) {
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	runs := []github.CheckRun{
		{ID: 10, Name: "test", AppID: 1, StartedAt: start},
		{ID: 11, Name: "test", AppID: 2, StartedAt: start.Add(2 * time.Minute)},
		{ID: 12, Name: "test", AppID: 1, StartedAt: start.Add(time.Minute)},
		{ID: 13, Name: "lint", AppID: 1, StartedAt: start.Add(3 * time.Minute)},
		{ID: 14, Name: "lint", AppID: 1, StartedAt: start.Add(3 * time.Minute)},
	}
	forCases := []struct {
		name      string
		req       github.RequiredCheck
		wantFound bool
		wantID    int64
	}{
		{name: "bound app picks latest for app", req: github.RequiredCheck{Context: "test", AppID: 1}, wantFound: true, wantID: 12},
		{name: "bound app excludes other apps", req: github.RequiredCheck{Context: "test", AppID: 3}},
		{name: "unbound picks latest across apps", req: github.RequiredCheck{Context: "test"}, wantFound: true, wantID: 11},
		{name: "name mismatch", req: github.RequiredCheck{Context: "missing"}},
		{name: "start time tie prefers higher id", req: github.RequiredCheck{Context: "lint", AppID: 1}, wantFound: true, wantID: 14},
	}
	for _, tc := range forCases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := latestCheckRunFor(runs, tc.req)
			if ok != tc.wantFound {
				t.Fatalf("latestCheckRunFor() found = %v, want %v (run %+v)", ok, tc.wantFound, got)
			}
			if ok && got.ID != tc.wantID {
				t.Fatalf("latestCheckRunFor() id = %d, want %d", got.ID, tc.wantID)
			}
		})
	}

	byNameCases := []struct {
		name string
		in   []github.CheckRun
		want []int64
	}{
		{name: "nil", in: nil, want: nil},
		{name: "unique preserve order", in: []github.CheckRun{{ID: 3, Name: "b", StartedAt: start}, {ID: 1, Name: "a", StartedAt: start}}, want: []int64{3, 1}},
		{name: "duplicate latest keeps first position", in: []github.CheckRun{{ID: 1, Name: "a", StartedAt: start}, {ID: 2, Name: "b", StartedAt: start}, {ID: 3, Name: "a", StartedAt: start.Add(time.Minute)}}, want: []int64{3, 2}},
		{name: "older duplicate ignored", in: []github.CheckRun{{ID: 1, Name: "a", StartedAt: start.Add(time.Minute)}, {ID: 2, Name: "a", StartedAt: start}}, want: []int64{1}},
		{name: "tie prefers higher id", in: []github.CheckRun{{ID: 1, Name: "a", StartedAt: start}, {ID: 2, Name: "a", StartedAt: start}}, want: []int64{2}},
	}
	for _, tc := range byNameCases {
		t.Run("by name "+tc.name, func(t *testing.T) {
			got := latestCheckRunsByName(tc.in)
			if !slices.Equal(checkTestInt64sFromRuns(got), tc.want) {
				t.Fatalf("latestCheckRunsByName() = %+v, want ids %v", got, tc.want)
			}
		})
	}
}

// TestL0CommitStatusSelection checks latest commit status selection, ordering, and allowed-context filtering.
func TestL0CommitStatusSelection(t *testing.T) {
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	statuses := []github.CommitStatus{
		{Context: "ci/lint", State: "pending", CreatedAt: start},
		{Context: "ci/test", State: "failure", CreatedAt: start.Add(2 * time.Minute)},
		{Context: "ci/lint", State: "success", CreatedAt: start.Add(time.Minute)},
		{Context: "ci/test", State: "success", CreatedAt: start.Add(2 * time.Minute)},
	}
	cases := []struct {
		name        string
		in          []github.CommitStatus
		allowed     map[string]bool
		wantOrdered []string
		wantStates  map[string]string
	}{
		{name: "nil", in: nil, wantOrdered: nil},
		{name: "newest per context", in: statuses, wantOrdered: []string{"ci/lint", "ci/test"}, wantStates: map[string]string{"ci/lint": "success", "ci/test": "success"}},
		{name: "allowed filter excludes", in: statuses, allowed: map[string]bool{"ci/lint": true}, wantOrdered: []string{"ci/lint"}, wantStates: map[string]string{"ci/lint": "success"}},
		{name: "empty allowed filters all", in: statuses, allowed: map[string]bool{}, wantOrdered: nil},
		{name: "unknown allowed none", in: statuses, allowed: map[string]bool{"other": true}, wantOrdered: nil},
		{name: "tie prefers later input", in: []github.CommitStatus{{Context: "ci/x", State: "failure", CreatedAt: start}, {Context: "ci/x", State: "success", CreatedAt: start}}, wantOrdered: []string{"ci/x"}, wantStates: map[string]string{"ci/x": "success"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			latest, ordered := selectLatestCommitStatuses(tc.in, tc.allowed)
			if len(ordered) != len(tc.wantOrdered) || len(latest) != len(tc.wantStates) {
				t.Fatalf("selectLatestCommitStatuses() = ordered %v latest %v, want ordered %v latest %v", ordered, latest, tc.wantOrdered, tc.wantStates)
			}
			if !slices.Equal(checkTestContexts(ordered), tc.wantOrdered) {
				t.Fatalf("ordered contexts = %v, want %v", checkTestContexts(ordered), tc.wantOrdered)
			}
			for context, wantState := range tc.wantStates {
				if latest[context].State != wantState {
					t.Fatalf("latest[%q].State = %q, want %q", context, latest[context].State, wantState)
				}
			}
		})
	}
}

// TestL0WorkflowRunPullRequestMatch checks workflow run pull request association boundaries.
func TestL0WorkflowRunPullRequestMatch(t *testing.T) {
	cases := []struct {
		name string
		run  github.WorkflowRun
		pr   int
		want bool
	}{
		{name: "single match", run: github.WorkflowRun{PullRequests: []int{7}}, pr: 7, want: true},
		{name: "among several", run: github.WorkflowRun{PullRequests: []int{3, 7, 9}}, pr: 7, want: true},
		{name: "missing", run: github.WorkflowRun{PullRequests: []int{3, 9}}, pr: 7, want: false},
		{name: "empty list", run: github.WorkflowRun{}, pr: 7, want: false},
		{name: "zero pr not associated", run: github.WorkflowRun{}, pr: 0, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workflowRunHasPullRequest(tc.run, tc.pr); got != tc.want {
				t.Errorf("workflowRunHasPullRequest() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestL0FailureDedup checks failure deduplication preserves first-seen contents and source order.
func TestL0FailureDedup(t *testing.T) {
	base := []failedCheck{{Source: "check_run", CheckRunID: 10, CheckName: "unit"}}
	cases := []struct {
		name string
		in   []failedCheck
		add  failedCheck
		want []failedCheck
	}{
		{
			name: "same check run id deduped",
			in:   base,
			add:  failedCheck{Source: "check_run", CheckRunID: 10, CheckName: "other"},
			want: []failedCheck{{Source: "check_run", CheckRunID: 10, CheckName: "unit"}},
		},
		{
			name: "new check run id appended",
			in:   base,
			add:  failedCheck{Source: "check_run", CheckRunID: 11, CheckName: "unit"},
			want: []failedCheck{
				{Source: "check_run", CheckRunID: 10, CheckName: "unit"},
				{Source: "check_run", CheckRunID: 11, CheckName: "unit"},
			},
		},
		{
			name: "same status context deduped",
			in:   []failedCheck{{Source: "commit_status", CommitContext: "ci/x"}},
			add:  failedCheck{Source: "commit_status", CommitContext: "ci/x"},
			want: []failedCheck{{Source: "commit_status", CommitContext: "ci/x"}},
		},
		{
			name: "different status context appended",
			in:   []failedCheck{{Source: "commit_status", CommitContext: "ci/x"}},
			add:  failedCheck{Source: "commit_status", CommitContext: "ci/y"},
			want: []failedCheck{
				{Source: "commit_status", CommitContext: "ci/x"},
				{Source: "commit_status", CommitContext: "ci/y"},
			},
		},
		{
			name: "same identity across sources kept",
			in:   base,
			add:  failedCheck{Source: "commit_status", CheckRunID: 10, CommitContext: "unit"},
			want: []failedCheck{
				{Source: "check_run", CheckRunID: 10, CheckName: "unit"},
				{Source: "commit_status", CheckRunID: 10, CommitContext: "unit"},
			},
		},
		{
			name: "empty input appends",
			in:   nil,
			add:  failedCheck{Source: "check_run", CheckRunID: 1},
			want: []failedCheck{{Source: "check_run", CheckRunID: 1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := appendFailureUnique(append([]failedCheck(nil), tc.in...), tc.add)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("appendFailureUnique() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
