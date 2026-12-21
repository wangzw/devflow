package train

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

type wi2RestoreCall struct {
	target     string
	segmentID  int
	kind       string
	acceptedAt time.Time
	pools      map[string]int
	now        time.Time
}

type wi2RecordingArbiter struct {
	*lcArbiter
	mu      sync.Mutex
	restore []wi2RestoreCall
}

func (a *wi2RecordingArbiter) RestoreReservation(target string, segmentID int, kind string, acceptedAt time.Time, pools map[string]int, now time.Time) {
	copied := make(map[string]int, len(pools))
	for pool, demand := range pools {
		copied[pool] = demand
	}
	a.mu.Lock()
	a.restore = append(a.restore, wi2RestoreCall{target: target, segmentID: segmentID, kind: kind, acceptedAt: acceptedAt, pools: copied, now: now})
	a.mu.Unlock()
}

func (a *wi2RecordingArbiter) restoreCalls() []wi2RestoreCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]wi2RestoreCall(nil), a.restore...)
}

type wi2PendingHook struct {
	mu    sync.Mutex
	calls [][]int64
}

func (h *wi2PendingHook) PendingActions(_ context.Context, _ string, ids []int64) error {
	h.mu.Lock()
	h.calls = append(h.calls, append([]int64(nil), ids...))
	h.mu.Unlock()
	return nil
}

func (h *wi2PendingHook) snapshot() [][]int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]int64, len(h.calls))
	for i, ids := range h.calls {
		out[i] = append([]int64(nil), ids...)
	}
	return out
}

func wi2RequireProblem(t *testing.T, err error, status int, code string) *problem.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a *problem.Error %s, got nil", code)
	}
	var perr *problem.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %v, want *problem.Error %s", err, code)
	}
	if perr.Status != status || perr.Type != problem.ProblemTypePrefix+code {
		t.Fatalf("problem = status %d type %q, want %d %s", perr.Status, perr.Type, status, code)
	}
	return perr
}

func wi2FailedSegment(t *testing.T, env *lcEnv, branch, head string, mutate func(*segmentRow)) segmentRow {
	t.Helper()
	return env.seedSegment(branch, head, "segment", "failed", nil, func(row *segmentRow) {
		row.FailedAt = lcTimePtr(env.now)
		if mutate != nil {
			mutate(row)
		}
	})
}

func wi2SeedRunFailure(t *testing.T, env *lcEnv, segmentID, githubRunID int64, attempt int, demand string) runRow {
	t.Helper()
	ended := env.now
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: githubRunID,
		RunAttempt:  attempt,
		URL:         "https://example.test/runs/" + strconv.FormatInt(githubRunID, 10),
		Verdict:     "failed",
		DemandJSON:  demand,
		Conclusion:  "failure",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestFail"]`,
		Ended:       &ended,
	}
	if err := env.st.insertRun(env.db, &row); err != nil {
		t.Fatalf("inserting run %d: %v", githubRunID, err)
	}
	runID := row.ID
	failure := failureRow{
		RunID:      &runID,
		Source:     "check_run",
		CheckName:  "unit",
		AppID:      9,
		Test:       "TestFail",
		Job:        "unit",
		Conclusion: "failure",
		LogURL:     "https://example.test/jobs/1",
		Evidence:   `{"check":"unit","source":"check_run"}`,
	}
	if err := env.st.insertFailure(env.db, env.repo, segmentID, failure, `[]`, 0); err != nil {
		t.Fatalf("inserting failure for run %d: %v", githubRunID, err)
	}
	return row
}

func wi2SeedCommitStatusFailure(t *testing.T, env *lcEnv, segmentID int64) {
	t.Helper()
	failure := failureRow{
		Source:    "commit_status",
		CheckName: "ci/status",
		Context:   "ci/status",
		State:     "failure",
		TargetURL: "https://ci.example.test/status/1",
		Evidence:  `{"check":"ci/status","source":"commit_status"}`,
	}
	if err := env.st.insertFailure(env.db, env.repo, segmentID, failure, `[]`, 0); err != nil {
		t.Fatalf("inserting commit status failure: %v", err)
	}
}

func wi2TargetRow(t *testing.T, env *lcEnv) targetRow {
	t.Helper()
	row, found, err := env.st.targetByKey(env.db, env.repo, env.target)
	if err != nil || !found {
		t.Fatalf("loading target %s: found=%v err=%v", env.target, found, err)
	}
	return row
}

func wi2DecodeIntent(t *testing.T, raw string) actionIntent {
	t.Helper()
	var intent actionIntent
	if err := json.Unmarshal([]byte(raw), &intent); err != nil {
		t.Fatalf("decoding action intent %q: %v", raw, err)
	}
	return intent
}

// TestRetryOnlyAcceptsFailedSegments checks retry refuses every non-failed state without changing state or events.
func TestRetryOnlyAcceptsFailedSegments(t *testing.T) {
	states := []string{"accepted", "checking", "passed", "voided", "landed"}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			env := newLCEnv(t, nil)
			env.seedTarget(nil)
			seg := env.seedSegment("train/main/"+state, "head-"+state, "segment", state, nil, nil)
			resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
			if err == nil || resp.State != "" || resp.Cursor != 0 {
				t.Fatalf("Retry(%s) resp=%+v err=%v, want invalid-state", state, resp, err)
			}
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
			if got := env.segment(seg.ID); got.State != state || got.Ended != nil {
				t.Fatalf("segment after rejected retry = %+v, want state %s", got, state)
			}
			if events := env.events(); len(events) != 0 {
				t.Fatalf("events after rejected retry = %v, want none", events)
			}
			if actions := env.actions(); len(actions) != 0 {
				t.Fatalf("actions after rejected retry = %v, want none", actions)
			}
		})
	}
}

// TestRetryRejectsCommitStatusOnlyFailure checks a failure with no workflow run cannot be retried.
func TestRetryRejectsCommitStatusOnlyFailure(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := wi2FailedSegment(t, env, "train/main/status", "head-status", nil)
	wi2SeedCommitStatusFailure(t, env, seg.ID)
	resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
	if err == nil || resp.State != "" {
		t.Fatalf("Retry commit-status failure resp=%+v err=%v, want invalid-state", resp, err)
	}
	wi2RequireProblem(t, err, 409, errorCodeInvalidState)
	if got := env.segment(seg.ID); got.State != "failed" {
		t.Fatalf("segment state = %q, want failed", got.State)
	}
	if events := env.events(); len(events) != 0 {
		t.Fatalf("events after rejected retry = %v, want none", events)
	}
	if actions := env.actions(); len(actions) != 0 {
		t.Fatalf("actions after rejected retry = %v, want none", actions)
	}
	if target := wi2TargetRow(t, env); target.LastCursor != 0 {
		t.Fatalf("cursor after rejected retry = %d, want 0", target.LastCursor)
	}
}

// TestRetryRejectsPausedAndBrokenTargetsExceptUrgentUnderBreakage checks pause blocks all retries and breakage blocks normal segments only.
func TestRetryRejectsPausedAndBrokenTargetsExceptUrgentUnderBreakage(t *testing.T) {
	t.Run("paused normal", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(func(row *targetRow) { row.Paused = true })
		seg := wi2FailedSegment(t, env, "train/main/paused", "head-paused", nil)
		wi2SeedRunFailure(t, env, seg.ID, 101, 1, `{"hosted":1}`)
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err == nil {
			t.Fatal("Retry paused normal succeeded, want invalid-state")
		} else {
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
		}
		if got := env.segment(seg.ID); got.State != "failed" {
			t.Fatalf("segment state = %q, want failed", got.State)
		}
		if len(env.events()) != 0 || len(env.actions()) != 0 {
			t.Fatalf("paused retry wrote events=%v actions=%v", env.events(), env.actions())
		}
	})

	t.Run("paused urgent", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(func(row *targetRow) { row.Paused = true })
		seg := env.seedSegment("train/main/paused-urgent", "head-pu", "urgent", "failed", nil, func(row *segmentRow) {
			row.FailedAt = lcTimePtr(env.now)
		})
		wi2SeedRunFailure(t, env, seg.ID, 102, 1, `{"hosted":1}`)
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err == nil {
			t.Fatal("Retry paused urgent succeeded, want invalid-state")
		} else {
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
		}
		if got := env.segment(seg.ID); got.State != "failed" {
			t.Fatalf("segment state = %q, want failed", got.State)
		}
	})

	t.Run("broken normal", func(t *testing.T) {
		env := newLCEnv(t, nil)
		brokenAt := env.now
		env.seedTarget(func(row *targetRow) {
			row.BrokenAt = &brokenAt
			row.BrokenHead = "broken-head"
		})
		seg := wi2FailedSegment(t, env, "train/main/broken", "head-broken", nil)
		wi2SeedRunFailure(t, env, seg.ID, 103, 1, `{"hosted":1}`)
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err == nil {
			t.Fatal("Retry broken normal succeeded, want invalid-state")
		} else {
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
		}
		if got := env.segment(seg.ID); got.State != "failed" {
			t.Fatalf("segment state = %q, want failed", got.State)
		}
		if len(env.events()) != 0 || len(env.actions()) != 0 {
			t.Fatalf("broken retry wrote events=%v actions=%v", env.events(), env.actions())
		}
	})

	t.Run("broken urgent", func(t *testing.T) {
		env := newLCEnv(t, nil)
		brokenAt := env.now
		env.seedTarget(func(row *targetRow) {
			row.BrokenAt = &brokenAt
			row.BrokenHead = "broken-head"
		})
		seg := env.seedSegment("train/main/broken-urgent", "head-bu", "urgent", "failed", nil, func(row *segmentRow) {
			row.FailedAt = lcTimePtr(env.now)
		})
		wi2SeedRunFailure(t, env, seg.ID, 104, 1, `{"hosted":1}`)
		resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Retry broken urgent: %v", err)
		}
		if resp.State != "checking" || resp.Cursor != 1 {
			t.Fatalf("Retry broken urgent resp = %+v, want checking cursor 1", resp)
		}
		if got := env.segment(seg.ID); got.State != "checking" {
			t.Fatalf("segment state = %q, want checking", got.State)
		}
		if events := env.events(); len(events) != 1 || events[0].Type != "segment_retry_requested" {
			t.Fatalf("events = %v, want one segment_retry_requested", events)
		}
	})
}

// TestRetryValidationErrorsDoNotChangeState checks malformed retry requests and unknown segments are rejected without writes.
func TestRetryValidationErrorsDoNotChangeState(t *testing.T) {
	long := strings.Repeat("a", 1025)
	cases := []struct {
		name       string
		req        RetryRequest
		wantDetail string
	}{
		{name: "missing requested_by", req: RetryRequest{ID: 1}, wantDetail: "requested_by is required"},
		{name: "blank requested_by", req: RetryRequest{ID: 1, RequestedBy: "  "}, wantDetail: "requested_by is required"},
		{name: "long requested_by", req: RetryRequest{ID: 1, RequestedBy: long}, wantDetail: "requested_by must be at most 1024 bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newLCEnv(t, nil)
			env.seedTarget(nil)
			seg := wi2FailedSegment(t, env, "train/main/validation", "head-validation", nil)
			wi2SeedRunFailure(t, env, seg.ID, 201, 1, `{"hosted":1}`)
			tc.req.ID = seg.ID
			if _, err := env.svc.Retry(context.Background(), tc.req); err == nil {
				t.Fatal("Retry invalid request succeeded")
			} else {
				wi1AssertAppError(t, err, apperr.InvalidArgument, 400, "Bad Request", tc.wantDetail)
			}
			if got := env.segment(seg.ID); got.State != "failed" || got.FailedAt == nil {
				t.Fatalf("segment after invalid retry = %+v, want failed with failed_at", got)
			}
			if len(env.events()) != 0 || len(env.actions()) != 0 {
				t.Fatalf("invalid retry wrote events=%v actions=%v", env.events(), env.actions())
			}
		})
	}

	t.Run("not found", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: 999, RequestedBy: "ops"}); err == nil {
			t.Fatal("Retry unknown segment succeeded")
		} else {
			wi2RequireProblem(t, err, 404, errorCodeNotFound)
		}
	})
}

// TestRetryMultiRunCreatesSingleEventAndPerRunActions checks one retry across many runs emits one event and one action per run.
func TestRetryMultiRunCreatesSingleEventAndPerRunActions(t *testing.T) {
	env := newLCEnv(t, nil)
	arb := &wi2RecordingArbiter{lcArbiter: newLCArbiter()}
	env.svc.arb = arb
	env.seedTarget(nil)
	seg := wi2FailedSegment(t, env, "train/main/multi", "head-multi", nil)
	wi2SeedRunFailure(t, env, seg.ID, 202, 2, `{"hosted":1}`)
	wi2SeedRunFailure(t, env, seg.ID, 101, 1, `{"hosted":1}`)
	before := env.segment(seg.ID)
	if before.FailedAt == nil {
		t.Fatal("seeded failed segment has nil failed_at")
	}
	env.svc.act = nil
	env.svc.pendingActionHook = nil
	env.svc.voidSegmentHook = nil
	resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if resp.State != "checking" {
		t.Fatalf("Retry state = %q, want checking", resp.State)
	}
	events := env.events()
	if len(events) != 1 || events[0].Type != "segment_retry_requested" {
		t.Fatalf("events = %v, want one segment_retry_requested", events)
	}
	if resp.Cursor != events[0].ID {
		t.Fatalf("cursor = %d, want event id %d", resp.Cursor, events[0].ID)
	}
	ev := events[0]
	if ev.SegmentID != seg.ID || ev.RequestedBy != "ops" || ev.Target != env.target ||
		!slices.Equal(ev.RunIDs, []int64{101, 202}) {
		t.Fatalf("segment_retry_requested event = %+v, want run_ids [101 202] and requested_by ops", ev)
	}
	got := env.segment(seg.ID)
	if got.State != "checking" || got.FailedAt != nil || got.CheckWaitCount != 0 || got.CheckWaitNames != "" {
		t.Fatalf("segment after retry = %+v, want checking with cleared failure state", got)
	}
	actions := env.actions()
	if len(actions) != 2 {
		t.Fatalf("actions len = %d, want 2", len(actions))
	}
	wantRunIDs := []int64{101, 202}
	wantAttempts := []int{1, 2}
	for i, row := range actions {
		if row.Kind != actionKindRerunFailedJobs || row.Status != string(actionPending) {
			t.Fatalf("action %d = kind %q status %q, want pending rerun_failed_jobs", i, row.Kind, row.Status)
		}
		intent := wi2DecodeIntent(t, row.Intent)
		if intent.Target != env.target || intent.SegmentID != seg.ID || intent.RunID != wantRunIDs[i] || intent.PreviousAttempt != wantAttempts[i] {
			t.Fatalf("action %d intent = %+v, want target %s segment %d run %d previous_attempt %d",
				i, intent, env.target, seg.ID, wantRunIDs[i], wantAttempts[i])
		}
	}
	restores := arb.restoreCalls()
	if len(restores) != 1 {
		t.Fatalf("RestoreReservation calls = %d, want 1", len(restores))
	}
	restore := restores[0]
	if restore.target != env.target || restore.segmentID != int(seg.ID) || restore.kind != "segment" ||
		!restore.acceptedAt.Equal(seg.AcceptedAt) || restore.pools["hosted"] != 1 || !restore.now.Equal(env.now) {
		t.Fatalf("RestoreReservation call = %+v, want target main segment %d pools {hosted:1} at %v", restore, seg.ID, env.now)
	}
}

// TestRetryRerunActionsReconcilePerRun checks retry queues per-run rerun actions,
// kicks the executor only without a pending hook, and per-run completion stays
// consistent with one retry event.
func TestRetryRerunActionsReconcilePerRun(t *testing.T) {
	t.Run("per-run actions and completion", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := wi2FailedSegment(t, env, "train/main/reconcile", "head-reconcile", nil)
		wi2SeedRunFailure(t, env, seg.ID, 301, 1, `{"hosted":1}`)
		wi2SeedRunFailure(t, env, seg.ID, 302, 1, `{"hosted":1}`)
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		enqueued := env.act.enqueuedSnapshot()
		if len(enqueued) != 2 {
			t.Fatalf("enqueued actions = %d, want 2", len(enqueued))
		}
		wantRuns := []int64{301, 302}
		for i, item := range enqueued {
			if item.repo != env.repo || item.intent.Kind != actionKindRerunFailedJobs || item.intent.Target != env.target ||
				item.intent.SegmentID != seg.ID || item.intent.RunID != wantRuns[i] || item.intent.PreviousAttempt != 1 ||
				!item.created.Equal(env.now) {
				t.Fatalf("enqueued action %d = %+v, want repo %s rerun run %d created %v", i, item, env.repo, wantRuns[i], env.now)
			}
		}
		if kicks := env.act.kickCount(); kicks != 1 {
			t.Fatalf("kicks after retry without pending hook = %d, want 1", kicks)
		}
		rows := env.actions()
		if len(rows) != 2 || rows[0].Status != string(actionPending) || rows[1].Status != string(actionPending) {
			t.Fatalf("actions after retry = %+v, want two pending", rows)
		}
		events := env.events()
		if len(events) != 1 || events[0].Type != "segment_retry_requested" {
			t.Fatalf("events after retry = %+v, want one segment_retry_requested", events)
		}

		finished := env.now
		if err := env.db.Table("train_actions").Where("id = ?", rows[0].ID).Updates(map[string]any{
			"status":   string(actionDone),
			"result":   `{"run_id":301,"attempt":2}`,
			"finished": finished,
		}).Error; err != nil {
			t.Fatalf("completing action 301: %v", err)
		}
		rows = env.actions()
		if len(rows) != 2 || rows[0].Status != string(actionDone) || rows[1].Status != string(actionPending) || rows[1].Finished != nil {
			t.Fatalf("actions after partial completion = %+v, want done/pending", rows)
		}
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		rows = env.actions()
		if len(rows) != 2 || rows[0].Status != string(actionDone) || rows[1].Status != string(actionPending) {
			t.Fatalf("actions after reconcile = %+v, want unchanged done/pending", rows)
		}
		if events := env.events(); len(events) != 1 {
			t.Fatalf("events after reconcile = %+v, want one", events)
		}

		if err := env.db.Table("train_actions").Where("id = ?", rows[1].ID).Updates(map[string]any{
			"status":   string(actionDone),
			"result":   `{"run_id":302,"attempt":2}`,
			"finished": finished,
		}).Error; err != nil {
			t.Fatalf("completing action 302: %v", err)
		}
		rows = env.actions()
		if len(rows) != 2 || rows[0].Status != string(actionDone) || rows[1].Status != string(actionDone) {
			t.Fatalf("actions after full completion = %+v, want two done", rows)
		}
		if got := env.segment(seg.ID); got.State != checkStateChecking {
			t.Fatalf("segment state = %q, want checking", got.State)
		}
		if events := env.events(); len(events) != 1 {
			t.Fatalf("events after full completion = %+v, want one", events)
		}
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err == nil {
			t.Fatal("second Retry on checking segment succeeded, want invalid-state")
		} else {
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
		}
		if actions := env.actions(); len(actions) != 2 {
			t.Fatalf("actions after rejected second retry = %d, want 2", len(actions))
		}
		if events := env.events(); len(events) != 1 {
			t.Fatalf("events after rejected second retry = %+v, want one", events)
		}
	})

	t.Run("pending hook suppresses kick", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := wi2FailedSegment(t, env, "train/main/hook", "head-hook", nil)
		wi2SeedRunFailure(t, env, seg.ID, 311, 1, `{"hosted":1}`)
		hook := &wi2PendingHook{}
		env.svc.pendingActionHook = hook
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		rows := env.actions()
		if len(rows) != 1 {
			t.Fatalf("actions len = %d, want 1", len(rows))
		}
		calls := hook.snapshot()
		if len(calls) != 1 || !slices.Equal(calls[0], []int64{rows[0].ID}) {
			t.Fatalf("PendingActions calls = %v, want [[%d]]", calls, rows[0].ID)
		}
		if kicks := env.act.kickCount(); kicks != 0 {
			t.Fatalf("kicks with pending hook = %d, want 0", kicks)
		}
	})
}

// TestRetryThenPollWritesRetryRunStartedAndUpdatedFailure checks a retried run observes a new attempt and a second failure updates evidence and attempts.
func TestRetryThenPollWritesRetryRunStartedAndUpdatedFailure(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	pr := 55
	head := "head-poll-retry"
	seg := env.seedSegment("train/main/poll", head, "segment", checkStateChecking, &pr, func(row *segmentRow) {
		row.Base = "base-poll-retry"
		row.Head = head
	})
	env.gh.setRequired(env.target, github.RequiredCheck{Context: "unit", AppID: 9})
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 11, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 77, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
	})
	env.gh.setWorkflowRuns(seg.Head, github.WorkflowRun{
		ID: 500, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: seg.Head, CheckSuiteID: 77, RunAttempt: 1, StartedAt: started, UpdatedAt: ended,
		URL: "https://example.test/runs/500", PullRequests: []int{pr},
	})
	env.gh.setJobs(500, github.Job{ID: 10, RunID: 500, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}})
	env.gh.mu.Lock()
	env.gh.logs[10] = "--- FAIL: TestFirst\n"
	env.gh.mu.Unlock()
	if err := stagePollChecks(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); err != nil {
		t.Fatalf("first stagePollChecks: %v", err)
	}
	if got := env.segment(seg.ID); got.State != "failed" || got.FailedAt == nil {
		t.Fatalf("segment after first poll = %+v, want failed", got)
	}
	resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if resp.State != "checking" {
		t.Fatalf("Retry state = %q, want checking", resp.State)
	}
	enqueued := env.act.enqueuedSnapshot()
	if len(enqueued) != 1 || enqueued[0].intent.Kind != actionKindRerunFailedJobs || enqueued[0].intent.RunID != 500 || enqueued[0].intent.PreviousAttempt != 1 {
		t.Fatalf("enqueued rerun actions = %+v, want one for run 500 attempt 1", enqueued)
	}
	if rows := env.actions(); len(rows) != 1 || rows[0].Kind != actionKindRerunFailedJobs || rows[0].Status != string(actionPending) {
		t.Fatalf("actions after retry = %+v, want one pending rerun", rows)
	}

	secondNow := env.now.Add(time.Minute)
	env.clk.now = secondNow
	env.now = secondNow
	secondStarted := secondNow.Add(-time.Minute)
	secondEnded := secondNow.Add(-30 * time.Second)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 12, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 77, HeadSHA: seg.Head, StartedAt: secondStarted, CompletedAt: secondEnded,
	})
	env.gh.setWorkflowRuns(seg.Head, github.WorkflowRun{
		ID: 500, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: seg.Head, CheckSuiteID: 77, RunAttempt: 2, StartedAt: secondStarted, UpdatedAt: secondEnded,
		URL: "https://example.test/runs/500", PullRequests: []int{pr},
	})
	env.gh.setJobs(500, github.Job{ID: 11, RunID: 500, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}})
	env.gh.mu.Lock()
	env.gh.logs[11] = "--- FAIL: TestSecond\n"
	env.gh.mu.Unlock()
	if err := stagePollChecks(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), secondNow); err != nil {
		t.Fatalf("second stagePollChecks: %v", err)
	}
	got := env.segment(seg.ID)
	if got.State != "failed" || got.FailedAt == nil || !got.FailedAt.Equal(secondNow) {
		t.Fatalf("segment after second poll = %+v, want failed at %v", got, secondNow)
	}
	events := env.events()
	wantTypes := []string{
		"run_started", "run_finished", "segment_failed",
		"segment_retry_requested",
		"run_started", "run_finished", "segment_failed",
	}
	gotTypes := make([]string, 0, len(events))
	for _, ev := range events {
		gotTypes = append(gotTypes, ev.Type)
	}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Fatalf("event types = %v, want %v", gotTypes, wantTypes)
	}
	if events[0].Trigger != "initial" {
		t.Fatalf("first run_started trigger = %q, want initial", events[0].Trigger)
	}
	if events[3].RequestedBy != "ops" || !slices.Equal(events[3].RunIDs, []int64{500}) {
		t.Fatalf("segment_retry_requested = %+v", events[3])
	}
	if events[4].Trigger != "retry" || events[4].RunID != 500 {
		t.Fatalf("second run_started = %+v, want trigger retry run 500", events[4])
	}
	secondFailure := events[6].Failure
	if secondFailure == nil || secondFailure.Attempts != 2 || len(secondFailure.Checks) != 1 ||
		!slices.Equal(secondFailure.Checks[0].Tests, []string{"TestSecond"}) {
		t.Fatalf("second segment_failed failure = %+v, want attempts 2 with TestSecond", secondFailure)
	}
	runs := env.runs(seg.ID)
	if len(runs) != 2 || runs[0].RunAttempt != 1 || runs[1].RunAttempt != 2 || runs[1].Verdict != "failed" {
		t.Fatalf("runs after retry failure = %+v, want attempts 1 and 2", runs)
	}
	failures := env.failures(seg.ID)
	if len(failures) != 1 || failures[0].Test != "TestSecond" || failures[0].RunID == nil || *failures[0].RunID != runs[1].ID {
		t.Fatalf("failures after retry failure = %+v, want one TestSecond row tied to attempt 2", failures)
	}
}

// TestRetrySiblingInitHookIsolation simulates sibling units' init hooks being
// present in runtimeSeams and verifies failure action test envs strip them so
// post-commit hooks stay nil and retry still kicks the fake action runtime.
func TestRetrySiblingInitHookIsolation(t *testing.T) {
	calls := installSiblingInitHookSpy(t)
	simulated := runtimeSeams

	env := newLCEnv(t, nil)
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times during newLCEnv, want 0", *calls)
	}
	if env.svc.pendingActionHook != nil || env.svc.voidSegmentHook != nil ||
		env.svc.targetMissingHook != nil || env.svc.landedHook != nil {
		t.Fatalf("service wired sibling post-commit hooks: void=%T pending=%T missing=%T landed=%T",
			env.svc.voidSegmentHook, env.svc.pendingActionHook, env.svc.targetMissingHook, env.svc.landedHook)
	}
	if env.svc.statusSource != nil {
		t.Fatalf("service wired sibling status source %T, want nil", env.svc.statusSource)
	}
	if _, ok := env.svc.tickExtension.(noopTickExtension); !ok {
		t.Fatalf("service tick extension = %T, want noopTickExtension", env.svc.tickExtension)
	}
	if len(env.svc.extensions) != 0 {
		t.Fatalf("service extensions = %#v, want none under baseline isolation", env.svc.extensions)
	}
	rfRequireHooksUnchanged(t, simulated, runtimeSeams)

	env.seedTarget(nil)
	seg := wi2FailedSegment(t, env, "train/main/sibling-isolation", "head-sibling-isolation", nil)
	wi2SeedRunFailure(t, env, seg.ID, 412, 1, `{"hosted":1}`)
	if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err != nil {
		t.Fatalf("Retry under sibling hooks: %v", err)
	}
	if kicks := env.act.kickCount(); kicks != 1 {
		t.Fatalf("kicks after retry under sibling hooks = %d, want 1", kicks)
	}
	if enqueued := env.act.enqueuedSnapshot(); len(enqueued) != 1 || enqueued[0].intent.RunID != 412 {
		t.Fatalf("enqueued actions under sibling hooks = %+v, want one for run 412", enqueued)
	}
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times after retry, want 0", *calls)
	}
	rfRequireHooksUnchanged(t, simulated, runtimeSeams)
}

// TestRetryProjectIsolation checks retry state, events and actions are scoped to one project for shared targets, branches and run ids.
func TestRetryProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newLCEnvWith(t, 71, nil, db)
	envB := newLCEnvWith(t, 72, nil, db)
	envA.seedTarget(nil)
	envB.seedTarget(nil)
	branch := "train/main/shared-retry"
	head := "head-shared-retry"
	segA := wi2FailedSegment(t, envA, branch, head, nil)
	segB := wi2FailedSegment(t, envB, branch, head, nil)
	wi2SeedRunFailure(t, envA, segA.ID, 777, 1, `{"hosted":1}`)
	wi2SeedRunFailure(t, envB, segB.ID, 777, 1, `{"hosted":1}`)

	if _, err := envA.svc.Retry(context.Background(), RetryRequest{ID: segB.ID, RequestedBy: "ops-a"}); err == nil {
		t.Fatal("Retry of another project's segment succeeded, want not-found")
	} else {
		wi2RequireProblem(t, err, 404, errorCodeNotFound)
	}
	if len(envA.events()) != 0 || len(envB.events()) != 0 || len(envA.actions()) != 0 || len(envB.actions()) != 0 {
		t.Fatalf("cross-project Retry wrote events A=%v B=%v actions A=%v B=%v", envA.events(), envB.events(), envA.actions(), envB.actions())
	}

	respA, err := envA.svc.Retry(context.Background(), RetryRequest{ID: segA.ID, RequestedBy: "ops-a"})
	if err != nil {
		t.Fatalf("Retry A: %v", err)
	}
	if respA.State != "checking" || respA.Cursor == 0 {
		t.Fatalf("Retry A resp = %+v, want checking with cursor", respA)
	}
	if got := envA.segment(segA.ID); got.State != "checking" || got.FailedAt != nil {
		t.Fatalf("segment A after retry = %+v, want checking", got)
	}
	if got := envB.segment(segB.ID); got.State != "failed" || got.FailedAt == nil {
		t.Fatalf("segment B changed by retry A = %+v, want failed", got)
	}
	if events := envA.events(); len(events) != 1 || events[0].Type != "segment_retry_requested" || events[0].RequestedBy != "ops-a" {
		t.Fatalf("events A = %+v, want one ops-a retry event", events)
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("events B after retry A = %+v, want none", events)
	}
	if actions := envA.actions(); len(actions) != 1 || actions[0].Repo != envA.repo {
		t.Fatalf("actions A after retry A = %+v, want one for repo A", actions)
	}
	if actions := envB.actions(); len(actions) != 0 {
		t.Fatalf("actions B after retry A = %+v, want none", actions)
	}

	respB, err := envB.svc.Retry(context.Background(), RetryRequest{ID: segB.ID, RequestedBy: "ops-b"})
	if err != nil {
		t.Fatalf("Retry B: %v", err)
	}
	if respB.State != "checking" {
		t.Fatalf("Retry B state = %q, want checking", respB.State)
	}
	if events := envB.events(); len(events) != 1 || events[0].RequestedBy != "ops-b" {
		t.Fatalf("events B = %+v, want one ops-b retry event", events)
	}
	if events := envA.events(); len(events) != 1 || events[0].RequestedBy != "ops-a" {
		t.Fatalf("events A after retry B = %+v, want original ops-a event", events)
	}
	if actions := envB.actions(); len(actions) != 1 || actions[0].Repo != envB.repo {
		t.Fatalf("actions B after retry B = %+v, want one for repo B", actions)
	}
	if actions := envA.actions(); len(actions) != 1 || actions[0].Repo != envA.repo {
		t.Fatalf("actions A after retry B = %+v, want one for repo A", actions)
	}
}

// TestAcceptMovesFailedToPassedAndStopsTimeout checks accept updates state, evidence fields and event, and clears timeout applicability.
func TestAcceptMovesFailedToPassedAndStopsTimeout(t *testing.T) {
	env := newLCEnv(t, nil)
	brokenAt := env.now
	env.seedTarget(func(row *targetRow) {
		row.Paused = true
		row.BrokenAt = &brokenAt
		row.BrokenHead = "broken-head"
	})
	seg := wi2FailedSegment(t, env, "train/main/accept", "head-accept", nil)
	wi2SeedRunFailure(t, env, seg.ID, 602, 1, `{"hosted":1}`)
	wi2SeedRunFailure(t, env, seg.ID, 601, 2, `{"hosted":1}`)
	reason := "known flaky test, tracked in issue 52"
	resp, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: reason, RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if resp.State != "passed" {
		t.Fatalf("Accept state = %q, want passed", resp.State)
	}
	events := env.events()
	if len(events) != 1 || events[0].Type != "segment_passed" {
		t.Fatalf("events = %v, want one segment_passed", events)
	}
	if resp.Cursor != events[0].ID {
		t.Fatalf("cursor = %d, want event id %d", resp.Cursor, events[0].ID)
	}
	ev := events[0]
	if ev.SegmentID != seg.ID || !ev.AcceptedFailure || ev.Reason != reason ||
		!slices.Equal(ev.RunIDs, []int64{601, 602}) {
		t.Fatalf("segment_passed event = %+v, want accepted_failure and reason and run_ids [601 602]", ev)
	}
	got := env.segment(seg.ID)
	if got.State != "passed" || !got.AcceptedFailure || got.AcceptReason != reason || got.FailedAt != nil {
		t.Fatalf("segment after accept = %+v, want passed with accepted failure, reason and cleared failed_at", got)
	}
	if actions := env.actions(); len(actions) != 0 {
		t.Fatalf("actions after accept = %v, want none", actions)
	}
	target := wi2TargetRow(t, env)
	if !target.Paused || target.BrokenAt == nil || target.BrokenHead != "broken-head" || target.NextBase != "target-head" {
		t.Fatalf("target changed by accept = %+v, want paused/broken with unchanged next_base", target)
	}
	if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "again", RequestedBy: "ops"}); err == nil {
		t.Fatal("second Accept succeeded, want invalid-state")
	} else {
		wi2RequireProblem(t, err, 409, errorCodeInvalidState)
	}
	if events := env.events(); len(events) != 1 {
		t.Fatalf("events after second accept = %v, want one", events)
	}
}

// TestAcceptValidationErrorsDoNotChangeState checks accept field validation and state checks leave the segment untouched.
func TestAcceptValidationErrorsDoNotChangeState(t *testing.T) {
	long := strings.Repeat("a", 1025)
	cases := []struct {
		name       string
		reason     string
		by         string
		wantDetail string
	}{
		{name: "missing requested_by", reason: "ok", by: "", wantDetail: "requested_by is required"},
		{name: "blank requested_by", reason: "ok", by: "  ", wantDetail: "requested_by is required"},
		{name: "long requested_by", reason: "ok", by: long, wantDetail: "requested_by must be at most 1024 bytes"},
		{name: "missing reason", reason: "", by: "ops", wantDetail: "reason is required"},
		{name: "blank reason", reason: " \t", by: "ops", wantDetail: "reason is required"},
		{name: "long reason", reason: long, by: "ops", wantDetail: "reason must be at most 1024 bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newLCEnv(t, nil)
			env.seedTarget(nil)
			seg := wi2FailedSegment(t, env, "train/main/accept-validation", "head-av", nil)
			wi2SeedRunFailure(t, env, seg.ID, 701, 1, `{"hosted":1}`)
			if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: tc.reason, RequestedBy: tc.by}); err == nil {
				t.Fatal("Accept invalid request succeeded")
			} else {
				wi1AssertAppError(t, err, apperr.InvalidArgument, 400, "Bad Request", tc.wantDetail)
			}
			if got := env.segment(seg.ID); got.State != "failed" || got.AcceptedFailure || got.AcceptReason != "" {
				t.Fatalf("segment after invalid accept = %+v, want unchanged failed", got)
			}
			if len(env.events()) != 0 || len(env.actions()) != 0 {
				t.Fatalf("invalid accept wrote events=%v actions=%v", env.events(), env.actions())
			}
		})
	}

	t.Run("non-failed state", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/accept-state", "head-as", "segment", "checking", nil, nil)
		if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "ok", RequestedBy: "ops"}); err == nil {
			t.Fatal("Accept checking segment succeeded")
		} else {
			wi2RequireProblem(t, err, 409, errorCodeInvalidState)
		}
		if got := env.segment(seg.ID); got.State != "checking" || got.AcceptedFailure {
			t.Fatalf("segment after rejected accept = %+v, want unchanged checking", got)
		}
	})

	t.Run("not found", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: 999, Reason: "ok", RequestedBy: "ops"}); err == nil {
			t.Fatal("Accept unknown segment succeeded")
		} else {
			wi2RequireProblem(t, err, 404, errorCodeNotFound)
		}
	})

	t.Run("reason at limit", func(t *testing.T) {
		env := newLCEnv(t, nil)
		env.seedTarget(nil)
		seg := wi2FailedSegment(t, env, "train/main/accept-limit", "head-al", nil)
		wi2SeedRunFailure(t, env, seg.ID, 702, 1, `{"hosted":1}`)
		reason := strings.Repeat("r", 1024)
		if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: reason, RequestedBy: strings.Repeat("b", 1024)}); err != nil {
			t.Fatalf("Accept at 1024-byte limits: %v", err)
		}
		if got := env.segment(seg.ID); got.State != "passed" || got.AcceptReason != reason {
			t.Fatalf("segment after boundary accept = %+v", got)
		}
	})
}

// TestAcceptProjectIsolation checks accept state and events are scoped to one project for shared targets, branches and run ids.
func TestAcceptProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newLCEnvWith(t, 71, nil, db)
	envB := newLCEnvWith(t, 72, nil, db)
	envA.seedTarget(nil)
	envB.seedTarget(nil)
	branch := "train/main/shared-accept"
	head := "head-shared-accept"
	segA := wi2FailedSegment(t, envA, branch, head, nil)
	segB := wi2FailedSegment(t, envB, branch, head, nil)
	wi2SeedRunFailure(t, envA, segA.ID, 888, 1, `{"hosted":1}`)
	wi2SeedRunFailure(t, envB, segB.ID, 888, 1, `{"hosted":1}`)

	if _, err := envA.svc.Accept(context.Background(), AcceptRequest{ID: segB.ID, Reason: "cross", RequestedBy: "ops-a"}); err == nil {
		t.Fatal("Accept of another project's segment succeeded, want not-found")
	} else {
		wi2RequireProblem(t, err, 404, errorCodeNotFound)
	}
	if len(envA.events()) != 0 || len(envB.events()) != 0 {
		t.Fatalf("cross-project Accept wrote events A=%v B=%v", envA.events(), envB.events())
	}

	if _, err := envA.svc.Accept(context.Background(), AcceptRequest{ID: segA.ID, Reason: "flaky-a", RequestedBy: "ops-a"}); err != nil {
		t.Fatalf("Accept A: %v", err)
	}
	if got := envA.segment(segA.ID); got.State != "passed" || !got.AcceptedFailure || got.AcceptReason != "flaky-a" {
		t.Fatalf("segment A after accept = %+v, want passed accepted failure", got)
	}
	if got := envB.segment(segB.ID); got.State != "failed" || got.AcceptedFailure || got.FailedAt == nil {
		t.Fatalf("segment B changed by accept A = %+v, want failed", got)
	}
	if events := envA.events(); len(events) != 1 || events[0].Type != "segment_passed" || events[0].Reason != "flaky-a" {
		t.Fatalf("events A = %+v, want one segment_passed", events)
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("events B after accept A = %+v, want none", events)
	}

	if _, err := envB.svc.Accept(context.Background(), AcceptRequest{ID: segB.ID, Reason: "flaky-b", RequestedBy: "ops-b"}); err != nil {
		t.Fatalf("Accept B: %v", err)
	}
	if got := envB.segment(segB.ID); got.State != "passed" || got.AcceptReason != "flaky-b" {
		t.Fatalf("segment B after accept = %+v, want passed with reason flaky-b", got)
	}
	if events := envB.events(); len(events) != 1 || events[0].Reason != "flaky-b" {
		t.Fatalf("events B = %+v, want one flaky-b event", events)
	}
	if events := envA.events(); len(events) != 1 || events[0].Reason != "flaky-a" {
		t.Fatalf("events A after accept B = %+v, want original flaky-a event", events)
	}
}
