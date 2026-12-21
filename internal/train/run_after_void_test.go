package train

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type runAfterVoidClient struct {
	*rfClient

	mu            sync.Mutex
	cancelledRuns []int64
	closedPRs     []int
	runJobsHook   func(ctx context.Context, runID int64) ([]github.Job, error, bool)
}

func (c *runAfterVoidClient) setRunJobsHook(hook func(ctx context.Context, runID int64) ([]github.Job, error, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runJobsHook = hook
}

func (c *runAfterVoidClient) RunJobs(ctx context.Context, runID int64) ([]github.Job, error) {
	c.mu.Lock()
	hook := c.runJobsHook
	c.mu.Unlock()
	if hook != nil {
		if jobs, err, handled := hook(ctx, runID); handled {
			return jobs, err
		}
	}
	return c.rfClient.lcGitHub.RunJobs(ctx, runID)
}

func (c *runAfterVoidClient) WorkflowRun(_ context.Context, runID int64) (github.WorkflowRun, error) {
	gh := c.rfClient.lcGitHub
	gh.mu.Lock()
	defer gh.mu.Unlock()
	var best github.WorkflowRun
	found := false
	for _, runs := range gh.workflowRuns {
		for _, run := range runs {
			if run.ID != runID {
				continue
			}
			if !found || run.RunAttempt > best.RunAttempt {
				best = run
				found = true
			}
		}
	}
	if found {
		return best, nil
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: fmt.Sprintf("run %d not found", runID)}
}

func (c *runAfterVoidClient) CancelRun(_ context.Context, runID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelledRuns = append(c.cancelledRuns, runID)
	return nil
}

func (c *runAfterVoidClient) CloseCheckRequest(_ context.Context, number int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closedPRs = append(c.closedPRs, number)
	return nil
}

func (c *runAfterVoidClient) cancelledRunsSnapshot() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int64(nil), c.cancelledRuns...)
}

func newRunAfterVoidEnv(t *testing.T) (*rfEnv, *runAfterVoidClient, *actionExecutor) {
	t.Helper()
	env := newRFEnv(t, nil)
	client := &runAfterVoidClient{rfClient: env.client}
	env.svc.githubClient = client
	env.svc.pendingActionHook = &rfPendingHook{}
	act := newActionExecutor(env.svc)
	env.svc.act = act
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), rfHang)
		defer cancel()
		_ = act.Stop(ctx)
	})
	return env, client, act
}

func reconcileRunAfterVoidActions(t *testing.T, act *actionExecutor) {
	t.Helper()
	if err := act.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("reconciling pending actions: %v", err)
	}
}

// TestRunAfterVoidLookupCancelsNewRuns covers rerun attempts that appear after
// a void and their cancel action deduplication.
func TestRunAfterVoidLookupCancelsNewRuns(t *testing.T) {
	t.Run("rerun attempt appearing after cancel is cancelled once", func(t *testing.T) {
		env, client, act := newRunAfterVoidEnv(t)
		env.seedTarget(nil)
		pr := 5
		branch, head := "train/main/rerun-after-void", "head-rerun-after-void"
		seg := env.seedSegment(branch, head, "segment", "checking", &pr, nil)
		endedAt := lcBaseTime.Add(-time.Minute)
		env.seedRun(seg.ID, runRow{
			GitHubRunID: 9403,
			RunAttempt:  1,
			Started:     rfTimePtr(lcBaseTime.Add(-3 * time.Minute)),
			Ended:       &endedAt,
			Verdict:     checkVerdictFailed,
			Conclusion:  "failure",
		})
		if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "test void", RequestedBy: "tester"}); err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8103)
		env.gh.setWorkflowRuns(head, rfLookupRun(9403, "pull_request", head, branch, 8103, 2, "in_progress", "", started, started))

		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("first runRound() error = %v", err)
		}
		runs := env.allRuns()
		if len(runs) != 2 {
			t.Fatalf("runs = %+v, want attempt 1 and attempt 2 rows", runs)
		}
		var attempt2 runRow
		for _, row := range runs {
			if row.RunAttempt == 2 {
				attempt2 = row
			}
		}
		if attempt2.ID == 0 || attempt2.GitHubRunID != 9403 || attempt2.SegmentID != seg.ID {
			t.Fatalf("attempt 2 row = %+v, want run 9403 on segment %d", attempt2, seg.ID)
		}
		startedEvents := env.eventsOfType("main", "run_started")
		if len(startedEvents) != 1 || startedEvents[0].RunID != 9403 {
			t.Fatalf("run_started events = %+v, want one for 9403", startedEvents)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want 1", actions)
		}
		reconcileRunAfterVoidActions(t, act)
		if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9403 {
			t.Fatalf("CancelRun calls after first round = %v, want [9403]", calls)
		}
		env.clock.Advance(time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		reconcileRunAfterVoidActions(t, act)
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions after second round = %+v, want still 1", actions)
		}
		if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9403 {
			t.Fatalf("CancelRun calls after second round = %v, want still [9403]", calls)
		}
	})

	t.Run("rerun after void with completed old cancel queues new cancel", func(t *testing.T) {
		env, client, act := newRunAfterVoidEnv(t)
		env.seedTarget(nil)
		pr := 6
		branch, head := "train/main/rerun-open-attempt", "head-rerun-open-attempt"
		seg := env.seedSegment(branch, head, "segment", "checking", &pr, nil)
		oldStarted := lcBaseTime.Add(-3 * time.Minute)
		env.seedRun(seg.ID, runRow{
			GitHubRunID: 9404,
			RunAttempt:  1,
			Started:     rfTimePtr(oldStarted),
		})
		if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "test void", RequestedBy: "tester"}); err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions after Cancel = %+v, want 1", actions)
		}
		env.seedRequiredUnitSuite(seg, 8104)
		oldRun := rfLookupRun(9404, "pull_request", head, branch, 8104, 1, "in_progress", "", oldStarted, oldStarted)
		env.gh.setWorkflowRuns(head, oldRun)
		env.client.setAttempt(9404, 1, rfAttemptRun(9404, 1, "in_progress", "", oldStarted, oldStarted, ""))
		reconcileRunAfterVoidActions(t, act)
		actions := env.cancelRunActions(seg.ID)
		if len(actions) != 1 || actions[0].Status != string(actionDone) {
			t.Fatalf("cancel_run actions after old cancel completes = %+v, want one done", actions)
		}
		if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9404 {
			t.Fatalf("CancelRun calls after old cancel = %v, want [9404]", calls)
		}

		started := lcBaseTime.Add(-30 * time.Second)
		env.gh.setWorkflowRuns(head, rfLookupRun(9404, "pull_request", head, branch, 8104, 2, "in_progress", "", started, started))
		env.client.setAttempt(9404, 2, rfAttemptRun(9404, 2, "in_progress", "", started, started, ""))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		runs := env.allRuns()
		if len(runs) != 2 {
			t.Fatalf("runs = %+v, want attempt 1 and attempt 2 rows", runs)
		}
		startedEvents := env.eventsOfType("main", "run_started")
		if len(startedEvents) != 1 || startedEvents[0].RunID != 9404 {
			t.Fatalf("run_started events = %+v, want one for 9404", startedEvents)
		}
		actions = env.cancelRunActions(seg.ID)
		if len(actions) != 2 {
			t.Fatalf("cancel_run actions after attempt 2 = %+v, want 2", actions)
		}
		var intent cancelRunIntent
		if err := json.Unmarshal([]byte(actions[1].Intent), &intent); err != nil {
			t.Fatalf("decoding new cancel_run intent %q: %v", actions[1].Intent, err)
		}
		if intent.RunID != 9404 || intent.SegmentID != seg.ID {
			t.Fatalf("new cancel_run intent = %+v, want run 9404 segment %d", intent, seg.ID)
		}
		if actions[1].Status != string(actionPending) && actions[1].Status != string(actionDone) {
			t.Fatalf("new cancel_run status = %q, want pending or done", actions[1].Status)
		}
		reconcileRunAfterVoidActions(t, act)
		if calls := client.cancelledRunsSnapshot(); len(calls) != 2 || calls[0] != 9404 || calls[1] != 9404 {
			t.Fatalf("CancelRun calls after attempt 2 = %v, want [9404 9404]", calls)
		}
		env.clock.Advance(time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		reconcileRunAfterVoidActions(t, act)
		if actions := env.cancelRunActions(seg.ID); len(actions) != 2 {
			t.Fatalf("cancel_run actions after second round = %+v, want still 2", actions)
		}
		if calls := client.cancelledRunsSnapshot(); len(calls) != 2 || calls[0] != 9404 || calls[1] != 9404 {
			t.Fatalf("CancelRun calls after second round = %v, want still [9404 9404]", calls)
		}
	})
}

// TestRunAfterVoidLookupContinuesAfterEmptyRound checks an empty lookup is
// rescheduled and a run appearing in the next round is recorded and cancelled.
func TestRunAfterVoidLookupContinuesAfterEmptyRound(t *testing.T) {
	env, client, act := newRunAfterVoidEnv(t)
	env.seedTarget(nil)
	pr := 41
	branch, head := "train/main/lookup-next-round", "head-lookup-next-round"
	seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime)
	env.seedRequiredUnitSuite(seg, 8401)

	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("first runRound() error = %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 1 {
		t.Fatalf("WorkflowRuns calls after first round = %d, want 1", calls)
	}
	if runs := env.allRuns(); len(runs) != 0 {
		t.Fatalf("runs after empty first round = %+v, want none", runs)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
		t.Fatalf("cancel_run actions after empty first round = %+v, want none", actions)
	}

	env.clock.Advance(20 * time.Second)
	started := env.clock.Now()
	env.gh.setWorkflowRuns(head, rfLookupRun(9423, "pull_request", head, branch, 8401, 1, "in_progress", "", started, started))
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound before lookup interval: %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 1 {
		t.Fatalf("WorkflowRuns calls before lookup interval = %d, want still 1", calls)
	}
	if runs := env.allRuns(); len(runs) != 0 {
		t.Fatalf("runs before lookup interval = %+v, want none", runs)
	}

	env.clock.Advance(40 * time.Second)
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("second lookup runRound() error = %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 2 {
		t.Fatalf("WorkflowRuns calls after lookup interval = %d, want 2", calls)
	}
	runs := env.allRuns()
	if len(runs) != 1 || runs[0].GitHubRunID != 9423 || runs[0].SegmentID != seg.ID {
		t.Fatalf("runs after lookup interval = %+v, want one 9423 for segment %d", runs, seg.ID)
	}
	startedEvents := env.eventsOfType("main", "run_started")
	if len(startedEvents) != 1 || startedEvents[0].RunID != 9423 {
		t.Fatalf("run_started events = %+v, want one for 9423", startedEvents)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
		t.Fatalf("cancel_run actions = %+v, want 1", actions)
	}
	reconcileRunAfterVoidActions(t, act)
	if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9423 {
		t.Fatalf("CancelRun calls = %v, want [9423]", calls)
	}
}

// TestRunAfterVoidLookupFindsLaterAttempt checks a voided segment lookup remains
// active after finding attempt 1 and records a later attempt in the next round.
func TestRunAfterVoidLookupFindsLaterAttempt(t *testing.T) {
	env, client, act := newRunAfterVoidEnv(t)
	env.seedTarget(nil)
	pr := 42
	branch, head := "train/main/lookup-later-attempt", "head-lookup-later-attempt"
	seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime)
	env.seedRequiredUnitSuite(seg, 8402)
	started1 := lcBaseTime.Add(-30 * time.Second)
	env.gh.setWorkflowRuns(head, rfLookupRun(9424, "pull_request", head, branch, 8402, 1, "in_progress", "", started1, started1))
	env.client.setAttempt(9424, 1, rfAttemptRun(9424, 1, "in_progress", "", started1, started1, ""))

	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("first runRound() error = %v", err)
	}
	runs := env.allRuns()
	if len(runs) != 1 || runs[0].RunAttempt != 1 {
		t.Fatalf("runs after first round = %+v, want attempt 1 only", runs)
	}
	if events := env.eventsOfType("main", "run_started"); len(events) != 1 {
		t.Fatalf("run_started events after first round = %+v, want 1", events)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
		t.Fatalf("cancel_run actions after first round = %+v, want 1", actions)
	}
	reconcileRunAfterVoidActions(t, act)
	if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9424 {
		t.Fatalf("CancelRun calls after first round = %v, want [9424]", calls)
	}

	env.clock.Advance(time.Minute)
	started2 := env.clock.Now()
	env.gh.setWorkflowRuns(head, rfLookupRun(9424, "pull_request", head, branch, 8402, 2, "in_progress", "", started2, started2))
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("second runRound() error = %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 2 {
		t.Fatalf("WorkflowRuns calls after second round = %d, want 2", calls)
	}
	runs = env.allRuns()
	if len(runs) != 2 {
		t.Fatalf("runs after second round = %+v, want attempts 1 and 2", runs)
	}
	attempts := map[int]bool{}
	for _, row := range runs {
		if row.GitHubRunID != 9424 || row.SegmentID != seg.ID {
			t.Fatalf("run row = %+v, want run 9424 for segment %d", row, seg.ID)
		}
		attempts[row.RunAttempt] = true
	}
	if !attempts[1] || !attempts[2] {
		t.Fatalf("run attempts = %v, want 1 and 2", attempts)
	}
	startedEvents := env.eventsOfType("main", "run_started")
	if len(startedEvents) != 2 || startedEvents[0].RunID != 9424 || startedEvents[1].RunID != 9424 {
		t.Fatalf("run_started events = %+v, want two for 9424", startedEvents)
	}
	actions := env.cancelRunActions(seg.ID)
	if len(actions) != 2 {
		t.Fatalf("cancel_run actions after second round = %+v, want 2", actions)
	}
	var intent cancelRunIntent
	if err := json.Unmarshal([]byte(actions[1].Intent), &intent); err != nil {
		t.Fatalf("decoding second cancel_run intent %q: %v", actions[1].Intent, err)
	}
	if intent.RunID != 9424 || intent.SegmentID != seg.ID {
		t.Fatalf("second cancel_run intent = %+v, want run 9424 segment %d", intent, seg.ID)
	}
	reconcileRunAfterVoidActions(t, act)
	if calls := client.cancelledRunsSnapshot(); len(calls) != 2 || calls[0] != 9424 || calls[1] != 9424 {
		t.Fatalf("CancelRun calls = %v, want [9424 9424]", calls)
	}
}

// TestRunAfterVoidLookupWindowCoversBoundary checks a run appearing after the
// second-to-last lookup is found by the lookup at the ten-minute boundary.
func TestRunAfterVoidLookupWindowCoversBoundary(t *testing.T) {
	env, _, _ := newRunAfterVoidEnv(t)
	env.seedTarget(nil)
	pr := 32
	branch, head := "train/main/lookup-boundary", "head-lookup-boundary"
	t0 := lcBaseTime
	seg := env.seedVoidedSegmentAt(branch, head, &pr, t0)
	env.seedRequiredUnitSuite(seg, 8302)

	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("initial runRound() error = %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 1 {
		t.Fatalf("WorkflowRuns calls after initial round = %d, want 1", calls)
	}

	const step = 20 * time.Second
	for i := 0; i < 27; i++ {
		env.clock.Advance(step)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound at %v: %v", env.clock.Now().Sub(t0), err)
		}
	}
	if got := env.clock.Now().Sub(t0); got != 540*time.Second {
		t.Fatalf("clock advanced by %v, want 540s", got)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 10 {
		t.Fatalf("WorkflowRuns calls through 540s = %d, want 10", calls)
	}

	env.clock.Advance(10 * time.Second)
	started := t0.Add(550 * time.Second)
	env.gh.setWorkflowRuns(head, rfLookupRun(9422, "pull_request", head, branch, 8302, 1, "in_progress", "", started, started))

	env.clock.Advance(10 * time.Second)
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound at 560s: %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 10 {
		t.Fatalf("WorkflowRuns calls at 560s = %d, want still 10 before the boundary round", calls)
	}

	env.clock.Advance(40 * time.Second)
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound at 600s: %v", err)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 11 {
		t.Fatalf("WorkflowRuns calls at 600s = %d, want 11", calls)
	}
	runs := env.allRuns()
	if len(runs) != 1 {
		t.Fatalf("runs at 600s = %+v, want 1", runs)
	}
	row := runs[0]
	if row.GitHubRunID != 9422 || row.SegmentID != seg.ID || row.RunAttempt != 1 {
		t.Fatalf("run row = %+v, want run 9422 attempt 1 for segment %d", row, seg.ID)
	}
	startedEvents := env.eventsOfType("main", "run_started")
	if len(startedEvents) != 1 || startedEvents[0].RunID != 9422 {
		t.Fatalf("run_started events = %+v, want one for 9422", startedEvents)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
		t.Fatalf("cancel_run actions = %+v, want 1", actions)
	}

	for _, step := range []time.Duration{20 * time.Second, 20 * time.Second, 20 * time.Second, 60 * time.Second} {
		env.clock.Advance(step)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound after boundary at %v: %v", env.clock.Now().Sub(t0), err)
		}
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 11 {
		t.Fatalf("WorkflowRuns calls after ten minutes = %d, want still 11", calls)
	}
}

// TestRunAfterVoidLookupWindowStopsAtDeadline checks a polling phase offset does
// not let lookups slip past the ten-minute deadline.
func TestRunAfterVoidLookupWindowStopsAtDeadline(t *testing.T) {
	env, _, _ := newRunAfterVoidEnv(t)
	env.seedTarget(nil)
	pr := 33
	branch, head := "train/main/lookup-deadline-offset", "head-lookup-deadline-offset"
	t0 := lcBaseTime
	seg := env.seedVoidedSegmentAt(branch, head, &pr, t0)
	env.seedRequiredUnitSuite(seg, 8303)

	env.clock.Advance(10 * time.Second)
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("initial runRound() error = %v", err)
	}
	const step = 20 * time.Second
	for i := 0; i < 27; i++ {
		env.clock.Advance(step)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound at %v: %v", env.clock.Now().Sub(t0), err)
		}
	}
	if got := env.clock.Now().Sub(t0); got != 550*time.Second {
		t.Fatalf("clock advanced by %v, want 550s", got)
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 10 {
		t.Fatalf("WorkflowRuns calls through 550s = %d, want 10", calls)
	}

	env.clock.Advance(10 * time.Second)
	started := env.clock.Now()
	env.gh.setWorkflowRuns(head, rfLookupRun(9425, "pull_request", head, branch, 8303, 1, "in_progress", "", started, started))
	for _, advance := range []time.Duration{10 * time.Second, 20 * time.Second, 20 * time.Second, 40 * time.Second} {
		env.clock.Advance(advance)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound at %v: %v", env.clock.Now().Sub(t0), err)
		}
	}
	if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 10 {
		t.Fatalf("WorkflowRuns calls after the ten-minute window = %d, want still 10", calls)
	}
	if runs := env.allRuns(); len(runs) != 0 {
		t.Fatalf("runs after the window = %+v, want none", runs)
	}
	if events := env.eventsOfType("main", "run_started"); len(events) != 0 {
		t.Fatalf("run_started events after the window = %+v, want none", events)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
		t.Fatalf("cancel_run actions after the window = %+v, want none", actions)
	}
}

// TestRunAfterVoidTickDiscardsVoidedResult checks a tick that read a new run
// before the segment was cancelled discards it and the next lookup cancels it.
func TestRunAfterVoidTickDiscardsVoidedResult(t *testing.T) {
	env, client, act := newRunAfterVoidEnv(t)
	env.seedTarget(nil)
	pr := 12
	branch, head := "train/main/tick-race-void", "head-tick-race-void"
	seg := env.seedSegment(branch, head, "segment", "checking", &pr, nil)
	env.gh.setRequired(env.target, github.RequiredCheck{Context: "unit", AppID: 1})
	started := lcBaseTime.Add(-30 * time.Second)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 8311, Name: "unit", AppID: 1, Status: "in_progress",
		CheckSuiteID: 8310, HeadSHA: seg.Head,
	})
	tickRun := rfLookupRun(9431, "pull_request", head, branch, 8310, 1, "in_progress", "", started, started)
	tickRun.PullRequests = []int{pr}
	env.gh.setWorkflowRuns(head, tickRun)

	var once sync.Once
	var cancelErr error
	client.setRunJobsHook(func(ctx context.Context, runID int64) ([]github.Job, error, bool) {
		once.Do(func() {
			_, cancelErr = env.svc.Cancel(ctx, CancelRequest{ID: seg.ID, Reason: "cancel before tick write", RequestedBy: "tester"})
		})
		return []github.Job{}, nil, true
	})
	if err := env.pollChecks(); err != nil {
		t.Fatalf("pollChecks() error = %v", err)
	}
	if cancelErr != nil {
		t.Fatalf("Cancel() during tick read error = %v", cancelErr)
	}
	if got := env.segment(seg.ID); got.State != "voided" {
		t.Fatalf("segment state = %q, want voided", got.State)
	}
	if runs := env.allRuns(); len(runs) != 0 {
		t.Fatalf("runs after discarded tick = %+v, want none", runs)
	}
	if events := env.eventsOfType("main", "run_started"); len(events) != 0 {
		t.Fatalf("run_started events after discarded tick = %+v, want none", events)
	}

	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound() error = %v", err)
	}
	runs := env.allRuns()
	if len(runs) != 1 || runs[0].GitHubRunID != 9431 {
		t.Fatalf("runs after lookup = %+v, want one 9431", runs)
	}
	if events := env.eventsOfType("main", "run_started"); len(events) != 1 || events[0].RunID != 9431 {
		t.Fatalf("run_started events = %+v, want one for 9431", events)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
		t.Fatalf("cancel_run actions = %+v, want 1", actions)
	}
	reconcileRunAfterVoidActions(t, act)
	if calls := client.cancelledRunsSnapshot(); len(calls) != 1 || calls[0] != 9431 {
		t.Fatalf("CancelRun calls = %v, want [9431]", calls)
	}
}
