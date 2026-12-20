package train

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type actionReferenceGitHub struct {
	github.Client

	mu           sync.Mutex
	branches     map[string]string
	branchReads  []string
	deleted      []string
	closed       []int
	cancelled    []int64
	runs         map[int64]github.WorkflowRun
	runReads     []int64
	rerunIDs     []int64
	prs          map[string]github.CheckRequestRef
	ensureCalls  int
	nextPRNumber int
}

var _ github.Client = (*actionReferenceGitHub)(nil)

func newActionReferenceGitHub() *actionReferenceGitHub {
	return &actionReferenceGitHub{
		branches:     make(map[string]string),
		runs:         make(map[int64]github.WorkflowRun),
		prs:          make(map[string]github.CheckRequestRef),
		nextPRNumber: 100,
	}
}

func (g *actionReferenceGitHub) setBranch(branch, head string) {
	g.mu.Lock()
	g.branches[branch] = head
	g.mu.Unlock()
}

func (g *actionReferenceGitHub) setRun(run github.WorkflowRun) {
	g.mu.Lock()
	g.runs[run.ID] = run
	g.mu.Unlock()
}

func (g *actionReferenceGitHub) setRunAttempt(runID int64, attempt int) {
	g.mu.Lock()
	run := g.runs[runID]
	run.RunAttempt = attempt
	g.runs[runID] = run
	g.mu.Unlock()
}

func (g *actionReferenceGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.branchReads = append(g.branchReads, branch)
	if head, ok := g.branches[branch]; ok {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch not found"}
}

func (g *actionReferenceGitHub) CloseCheckRequest(_ context.Context, number int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = append(g.closed, number)
	return nil
}

func (g *actionReferenceGitHub) DeleteBranch(_ context.Context, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deleted = append(g.deleted, branch)
	delete(g.branches, branch)
	return nil
}

func (g *actionReferenceGitHub) CancelRun(_ context.Context, runID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelled = append(g.cancelled, runID)
	return nil
}

func (g *actionReferenceGitHub) WorkflowRun(_ context.Context, runID int64) (github.WorkflowRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runReads = append(g.runReads, runID)
	if run, ok := g.runs[runID]; ok {
		return run, nil
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"}
}

func (g *actionReferenceGitHub) RerunFailedJobs(_ context.Context, runID int64) (github.Rerun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rerunIDs = append(g.rerunIDs, runID)
	return github.Rerun{RunID: runID}, nil
}

func (g *actionReferenceGitHub) EnsureCheckRequest(_ context.Context, req github.CheckRequest) (github.CheckRequestRef, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureCalls++
	if ref, ok := g.prs[req.HeadBranch]; ok {
		return ref, nil
	}
	g.nextPRNumber++
	ref := github.CheckRequestRef{
		Number:  g.nextPRNumber,
		URL:     fmt.Sprintf("https://example.test/pulls/%d", g.nextPRNumber),
		HeadSHA: req.HeadSHA,
	}
	g.prs[req.HeadBranch] = ref
	return ref, nil
}

func (g *actionReferenceGitHub) branchHeadCallCount(branch string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, got := range g.branchReads {
		if got == branch {
			total++
		}
	}
	return total
}

func (g *actionReferenceGitHub) deletedBranchCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.deleted...)
}

func (g *actionReferenceGitHub) rerunCalls() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.rerunIDs...)
}

func (g *actionReferenceGitHub) ensureCheckRequestCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ensureCalls
}

func (g *actionReferenceGitHub) openPRCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.prs)
}

type actionReferenceEnv struct {
	svc  *Service
	act  *actionExecutor
	db   *gorm.DB
	clk  *actionTestClock
	repo string
}

func actionReferenceConfig(poll time.Duration) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	if poll > 0 {
		cfg.PollInterval = poll
	}
	return cfg
}

func newActionReferenceEnv(t *testing.T, gh github.Client, poll time.Duration, logger *slog.Logger) *actionReferenceEnv {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	db := newStoreTestDB(t)
	clk := newActionTestClock()
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svc, err := New(Options{
		Project: actionTestProject(7, "acme/app"),
		Config:  actionReferenceConfig(poll),
		DB:      db,
		Logger:  logger,
		Clock:   clk,
		GitHub:  gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	act := newActionExecutor(svc)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		_ = act.Stop(ctx)
		_ = svc.Stop(ctx)
		svc.mu.Lock()
		workCancel := svc.workCancel
		svc.mu.Unlock()
		if workCancel != nil {
			workCancel()
		}
	})
	return &actionReferenceEnv{svc: svc, act: act, db: db, clk: clk, repo: svc.repoKey()}
}

func (e *actionReferenceEnv) seedAction(t *testing.T, row actionRow) int64 {
	t.Helper()
	if row.Repo == "" {
		row.Repo = e.repo
	}
	if row.Status == "" {
		row.Status = string(actionPending)
	}
	if row.Created.IsZero() {
		row.Created = actionTestBaseTime
	}
	id, err := e.svc.store.insertAction(e.db, row)
	if err != nil {
		t.Fatalf("insertAction(%s): %v", row.Kind, err)
	}
	return id
}

func (e *actionReferenceEnv) enqueue(t *testing.T, intent actionIntent) int64 {
	t.Helper()
	id, err := e.act.Enqueue(context.Background(), e.db, e.repo, intent)
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", intent.Kind, err)
	}
	return id
}

func (e *actionReferenceEnv) loadAction(t *testing.T, id int64) actionRow {
	t.Helper()
	var row actionRow
	if err := e.db.Table("train_actions").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading action %d: %v", id, err)
	}
	row.Created = utcTime(row.Created)
	row.Finished = utcTimePtr(row.Finished)
	return row
}

func (e *actionReferenceEnv) waitIdle(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
	defer cancel()
	if err := e.act.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

func (e *actionReferenceEnv) advanceToIdle(t *testing.T, d time.Duration) {
	t.Helper()
	e.clk.Advance(d)
	e.waitIdle(t)
}

func actionReferenceSyncBuffer() *actionHandlerBuffer {
	return &actionHandlerBuffer{}
}

func actionReferenceLogger(buf *actionHandlerBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// TestActionReferenceIntentPersistedBeforeRemoteAndRunsAfterCommit ports
// reference actions_test.go: intent rows commit separately and the handler only
// runs after commit and Kick, observing the committed pending row.
func TestActionReferenceIntentPersistedBeforeRemoteAndRunsAfterCommit(t *testing.T) {
	env := newActionReferenceEnv(t, newActionReferenceGitHub(), 0, nil)
	var mu sync.Mutex
	calls := 0
	var seen actionRow
	seenStatus := ""
	env.act.Register(actionKindDeleteBranch, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		calls++
		seen = a
		mu.Unlock()
		var current actionRow
		if err := env.db.WithContext(ctx).Table("train_actions").Where("id = ?", a.ID).Take(&current).Error; err != nil {
			return actionResult{}, actionFailed, err
		}
		mu.Lock()
		seenStatus = current.Status
		mu.Unlock()
		return actionResult{}, actionDone, nil
	})

	intent := actionIntent{
		Kind:      actionKindDeleteBranch,
		Target:    "main",
		SegmentID: 7,
		Branch:    "segment/a",
		Head:      "abc123",
	}
	tx := env.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	id, err := env.act.Enqueue(context.Background(), tx, env.repo, intent)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("enqueueing in transaction: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	mu.Lock()
	if calls != 0 {
		_ = tx.Rollback()
		t.Fatalf("handler called %d times before commit, want 0", calls)
	}
	mu.Unlock()
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing transaction: %v", err)
	}

	row := env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("row after commit status=%q finished=%v, want pending with nil finished", row.Status, row.Finished)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Intent), &raw); err != nil {
		t.Fatalf("decoding stored intent: %v", err)
	}
	if _, ok := raw["kind"]; ok {
		t.Fatalf("stored intent unexpectedly contains kind: %s", row.Intent)
	}
	if string(raw["target"]) != `"main"` || string(raw["segment_id"]) != "7" || string(raw["branch"]) != `"segment/a"` || string(raw["head"]) != `"abc123"` {
		t.Fatalf("stored intent fields = %s", row.Intent)
	}

	env.act.Kick()
	env.waitIdle(t)
	mu.Lock()
	gotCalls, gotStatus, gotRow := calls, seenStatus, seen
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("handler calls = %d, want 1", gotCalls)
	}
	if gotStatus != string(actionPending) {
		t.Fatalf("handler observed status %q, want pending", gotStatus)
	}
	if gotRow.Repo != env.repo || gotRow.Target != "main" || gotRow.Kind != actionKindDeleteBranch || gotRow.Intent != row.Intent {
		t.Fatalf("handler row = %+v, want committed pending row", gotRow)
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("final status=%q finished=%v, want done with finished time", row.Status, row.Finished)
	}
}

// TestActionReferenceBackoffCap ports reference actions_test.go: retry delays
// double from one second and cap at min(poll interval, 20 seconds) in the
// worker timer path.
func TestActionReferenceBackoffCap(t *testing.T) {
	env := newActionReferenceEnv(t, newActionReferenceGitHub(), 3*time.Second, nil)
	var mu sync.Mutex
	calls := 0
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 500, Message: "still down"}
	})
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	id := env.enqueue(t, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Branch: "segment/a", Head: "head"})
	env.act.Kick()
	env.waitIdle(t)
	if callCount() != 1 {
		t.Fatalf("initial calls = %d, want 1", callCount())
	}
	env.advanceToIdle(t, time.Second)
	if callCount() != 2 {
		t.Fatalf("calls after 1s = %d, want 2", callCount())
	}
	env.advanceToIdle(t, time.Second)
	if callCount() != 2 {
		t.Fatalf("calls after 2s = %d, want 2", callCount())
	}
	env.advanceToIdle(t, time.Second)
	if callCount() != 3 {
		t.Fatalf("calls after 3s = %d, want 3", callCount())
	}
	env.advanceToIdle(t, 2*time.Second)
	if callCount() != 3 {
		t.Fatalf("calls after 5s = %d, want 3 (cap 3s)", callCount())
	}
	env.advanceToIdle(t, time.Second)
	if callCount() != 4 {
		t.Fatalf("calls after 6s = %d, want 4", callCount())
	}
	if row := env.loadAction(t, id); row.Status != string(actionPending) {
		t.Fatalf("status = %q, want pending", row.Status)
	}
	if got := env.act.backoffDelay(6); got != 3*time.Second {
		t.Fatalf("backoffDelay(6) = %v, want 3s", got)
	}
	longPoll := &actionExecutor{pollInterval: 60 * time.Second}
	if got := longPoll.backoffDelay(10); got != 20*time.Second {
		t.Fatalf("backoffDelay with long poll = %v, want 20s", got)
	}
}

// TestActionReferenceDeleteBranchRefusesChangedHead ports reference
// actions_test.go: both reconciliation and worker execution preserve a branch
// whose head no longer matches the intent, reading it once and logging a skip.
func TestActionReferenceDeleteBranchRefusesChangedHead(t *testing.T) {
	t.Run("reconcile preserves branch with new commit", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setBranch("segment/live", "new-head")
		logs := actionReferenceSyncBuffer()
		env := newActionReferenceEnv(t, gh, 0, actionReferenceLogger(logs))
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindDeleteBranch,
			Intent: `{"target":"main","segment_id":7,"branch":"segment/live","head":"old-head"}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("delete action status = %q, want done", row.Status)
		}
		if calls := gh.branchHeadCallCount("segment/live"); calls != 1 {
			t.Errorf("BranchHead calls = %d, want 1 (reconcile must not read twice)", calls)
		}
		if deleted := gh.deletedBranchCalls(); len(deleted) != 0 {
			t.Errorf("DeleteBranch calls = %v, want none", deleted)
		}
		if !strings.Contains(logs.String(), "delete_branch skipped") {
			t.Errorf("logs = %q, want delete_branch skipped entry", logs.String())
		}
	})

	t.Run("worker preserves branch with new commit", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setBranch("segment/worker", "new-head")
		logs := actionReferenceSyncBuffer()
		env := newActionReferenceEnv(t, gh, 0, actionReferenceLogger(logs))
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindDeleteBranch,
			Intent: `{"target":"main","segment_id":8,"branch":"segment/worker","head":"old-head"}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("delete action status = %q, want done", row.Status)
		}
		if deleted := gh.deletedBranchCalls(); len(deleted) != 0 {
			t.Errorf("DeleteBranch calls = %v, want none", deleted)
		}
		if !strings.Contains(logs.String(), "delete_branch skipped") {
			t.Errorf("logs = %q, want delete_branch skipped entry", logs.String())
		}
	})
}

// TestActionReferenceCreateCheckRequestReconcileIdempotent ports reference
// actions_test.go: reconciliation replays without duplicate pull requests and
// conflict errors terminalize the action.
func TestActionReferenceCreateCheckRequestReconcileIdempotent(t *testing.T) {
	gh := newActionReferenceGitHub()
	env := newActionReferenceEnv(t, gh, 0, nil)
	var mu sync.Mutex
	var requests []github.CheckRequest
	handlerCalls := 0
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		intent, err := decodeActionIntent(a)
		if err != nil {
			return actionResult{}, actionFailed, err
		}
		req := github.CheckRequest{
			HeadBranch: intent.Branch,
			BaseBranch: intent.Base,
			Title:      intent.Title,
			Body:       intent.Body,
			HeadSHA:    intent.Head,
		}
		mu.Lock()
		handlerCalls++
		requests = append(requests, req)
		mu.Unlock()
		ref, err := env.svc.githubFor(a.Target).EnsureCheckRequest(ctx, req)
		if err != nil {
			return actionResult{}, "", err
		}
		return actionResult{Number: ref.Number, URL: ref.URL, HeadSHA: ref.HeadSHA}, actionDone, nil
	})
	rawIntent, err := json.Marshal(actionIntent{
		Kind:      actionKindCreateCheckRequest,
		Target:    "main",
		SegmentID: 3,
		Branch:    "segment/a",
		Base:      "main",
		Head:      "headsha",
		Title:     "merge segment/a",
		Body:      "check request body",
	})
	if err != nil {
		t.Fatalf("encoding intent: %v", err)
	}
	firstID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: string(rawIntent)})
	if err := env.act.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("ReconcilePending create: %v", err)
	}
	if gh.ensureCheckRequestCalls() != 1 {
		t.Fatalf("EnsureCheckRequest calls = %d, want 1", gh.ensureCheckRequestCalls())
	}
	mu.Lock()
	if len(requests) != 1 {
		mu.Unlock()
		t.Fatalf("handler requests = %d, want 1", len(requests))
	}
	gotReq := requests[0]
	mu.Unlock()
	if gotReq.HeadBranch != "segment/a" || gotReq.BaseBranch != "main" || gotReq.HeadSHA != "headsha" || gotReq.Title != "merge segment/a" || gotReq.Body != "check request body" {
		t.Fatalf("CheckRequest passed to handler = %+v", gotReq)
	}
	firstRow := env.loadAction(t, firstID)
	if firstRow.Status != string(actionDone) {
		t.Fatalf("first create status = %q, want done", firstRow.Status)
	}
	firstRes := actionTestResult(t, firstRow)
	if firstRes.Number == 0 || firstRes.URL == "" || firstRes.HeadSHA != "headsha" {
		t.Fatalf("first create result = %+v", firstRes)
	}

	secondID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: string(rawIntent)})
	if err := env.act.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("ReconcilePending replay create: %v", err)
	}
	if gh.ensureCheckRequestCalls() != 2 {
		t.Fatalf("EnsureCheckRequest replay calls = %d, want 2", gh.ensureCheckRequestCalls())
	}
	secondRes := actionTestResult(t, env.loadAction(t, secondID))
	if secondRes.Number != firstRes.Number || secondRes.URL != firstRes.URL || secondRes.HeadSHA != firstRes.HeadSHA {
		t.Fatalf("replayed create result = %+v, want same as %+v", secondRes, firstRes)
	}
	if count := gh.openPRCount(); count != 1 {
		t.Fatalf("open pull request count = %d, want 1 after idempotent recovery", count)
	}
	mu.Lock()
	if handlerCalls != 2 {
		mu.Unlock()
		t.Fatalf("handler calls = %d, want 2", handlerCalls)
	}
	mu.Unlock()

	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		return actionResult{}, "", &github.Error{Kind: github.Conflict, Status: 409, Message: "pull request head differs", CurrentHead: "other"}
	})
	conflictID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: string(rawIntent)})
	if err := env.act.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("ReconcilePending conflict create: %v", err)
	}
	conflictRow := env.loadAction(t, conflictID)
	if conflictRow.Status != string(actionFailed) {
		t.Fatalf("create conflict status = %q, want failed", conflictRow.Status)
	}
	conflictRes := actionTestResult(t, conflictRow)
	if conflictRes.ErrorKind != "conflict" || conflictRes.ConflictHead != "other" {
		t.Fatalf("create conflict result = %+v, want conflict and other", conflictRes)
	}
}

// TestActionReferenceRerunFailedJobsReconcile ports reference actions_test.go:
// attempt reconciliation and MayHaveSucceeded handling avoid duplicate reruns.
func TestActionReferenceRerunFailedJobsReconcile(t *testing.T) {
	t.Run("attempt already increased", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setRun(github.WorkflowRun{ID: 500, Status: "in_progress", RunAttempt: 2})
		env := newActionReferenceEnv(t, gh, 0, nil)
		var handlerCalls atomic.Int64
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			handlerCalls.Add(1)
			return actionResult{}, actionDone, nil
		})
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindRerunFailedJobs,
			Intent: `{"target":"main","segment_id":2,"run_id":500,"previous_attempt":1}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if handlerCalls.Load() != 0 {
			t.Fatalf("rerun handler calls = %d, want 0 when attempt already increased", handlerCalls.Load())
		}
		if calls := gh.rerunCalls(); len(calls) != 0 {
			t.Fatalf("RerunFailedJobs calls = %v, want none", calls)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 500 || res.Attempt != 2 {
			t.Fatalf("result = %+v, want run 500 attempt 2", res)
		}
	})

	t.Run("may have succeeded confirmed by attempt", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setRun(github.WorkflowRun{ID: 600, Status: "in_progress", RunAttempt: 1})
		env := newActionReferenceEnv(t, gh, 0, nil)
		calls := 0
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls++
			gh.setRunAttempt(600, 2)
			return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "response lost", MayHaveSucceeded: true}
		})
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindRerunFailedJobs,
			Intent: `{"target":"main","segment_id":2,"run_id":600,"previous_attempt":1}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if calls != 1 {
			t.Fatalf("handler calls = %d, want 1", calls)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done after attempt increased", row.Status)
		}
		if res := actionTestResult(t, row); res.Attempt != 2 || res.RunID != 600 {
			t.Fatalf("result = %+v, want attempt 2 run 600", res)
		}
	})

	t.Run("may have succeeded stays pending until attempt resolves", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setRun(github.WorkflowRun{ID: 700, Status: "in_progress", RunAttempt: 1})
		env := newActionReferenceEnv(t, gh, 0, nil)
		calls := 0
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls++
			_, err := env.svc.githubFor(a.Target).RerunFailedJobs(ctx, 700)
			if err != nil {
				return actionResult{}, "", err
			}
			return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "timeout", MayHaveSucceeded: true}
		})
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindRerunFailedJobs,
			Intent: `{"target":"main","segment_id":2,"run_id":700,"previous_attempt":1}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending first pass: %v", err)
		}
		if calls != 1 || len(gh.rerunCalls()) != 1 {
			t.Fatalf("calls=%d rerunCalls=%v, want one attempt", calls, gh.rerunCalls())
		}
		if row := env.loadAction(t, id); row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("status=%q finished=%v, want pending", row.Status, row.Finished)
		}
		gh.setRunAttempt(700, 2)
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending second pass: %v", err)
		}
		if calls != 1 || len(gh.rerunCalls()) != 1 {
			t.Fatalf("after attempt increased calls=%d rerunCalls=%v, want no resend", calls, gh.rerunCalls())
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.Attempt != 2 {
			t.Fatalf("result = %+v, want attempt 2", res)
		}
	})

	t.Run("definitive failure resends once on retry", func(t *testing.T) {
		gh := newActionReferenceGitHub()
		gh.setRun(github.WorkflowRun{ID: 800, Status: "in_progress", RunAttempt: 1})
		env := newActionReferenceEnv(t, gh, 0, nil)
		calls := 0
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls++
			if calls == 1 {
				return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 422, Message: "temporary failure"}
			}
			return actionResult{RunID: 800, Attempt: 2}, actionDone, nil
		})
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindRerunFailedJobs,
			Intent: `{"target":"main","segment_id":2,"run_id":800,"previous_attempt":1}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if calls != 1 || env.loadAction(t, id).Status != string(actionPending) {
			t.Fatalf("after first call calls=%d status=%q, want pending", calls, env.loadAction(t, id).Status)
		}
		env.advanceToIdle(t, time.Second)
		if calls != 2 {
			t.Fatalf("handler calls after retry = %d, want 2", calls)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 800 || res.Attempt != 2 {
			t.Fatalf("result = %+v, want run 800 attempt 2", res)
		}
	})
}

// TestActionReferenceRerunMayHaveSucceededDoesNotResend ports reference
// actions_test.go: an unknown rerun outcome with unchanged attempt stays
// pending across backoff cycles without resending on every cycle.
func TestActionReferenceRerunMayHaveSucceededDoesNotResend(t *testing.T) {
	gh := newActionReferenceGitHub()
	gh.setRun(github.WorkflowRun{ID: 900, Status: "in_progress", RunAttempt: 1})
	env := newActionReferenceEnv(t, gh, 0, nil)
	var mu sync.Mutex
	handlerCalls := 0
	env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		handlerCalls++
		mu.Unlock()
		if _, err := env.svc.githubFor(a.Target).RerunFailedJobs(ctx, 900); err != nil {
			return actionResult{}, "", err
		}
		return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "response lost", MayHaveSucceeded: true}
	})
	id := env.seedAction(t, actionRow{
		Target: "main",
		Kind:   actionKindRerunFailedJobs,
		Intent: `{"target":"main","segment_id":2,"run_id":900,"previous_attempt":1}`,
	})

	env.act.Kick()
	env.waitIdle(t)
	if row := env.loadAction(t, id); row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("initial unknown outcome status=%q finished=%v, want pending", row.Status, row.Finished)
	}
	for i := 0; i < 4; i++ {
		env.advanceToIdle(t, 20*time.Second)
	}
	mu.Lock()
	callsAfterCycles := handlerCalls
	mu.Unlock()
	rerunsAfterCycles := len(gh.rerunCalls())
	if callsAfterCycles > 2 {
		t.Fatalf("rerun handler calls after backoff cycles = %d, want at most initial plus one gated resend", callsAfterCycles)
	}
	if rerunsAfterCycles > 2 {
		t.Fatalf("RerunFailedJobs calls after backoff cycles = %d, want at most initial plus one gated resend", rerunsAfterCycles)
	}
	if callsAfterCycles == 0 || rerunsAfterCycles == 0 {
		t.Fatalf("calls=%d reruns=%d, want the initial attempt", callsAfterCycles, rerunsAfterCycles)
	}
	if row := env.loadAction(t, id); row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("after backoff cycles status=%q finished=%v, want pending until attempt changes", row.Status, row.Finished)
	}

	gh.setRunAttempt(900, 2)
	env.advanceToIdle(t, 20*time.Second)
	row := env.loadAction(t, id)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("after attempt increased status=%q finished=%v, want done", row.Status, row.Finished)
	}
	if res := actionTestResult(t, row); res.RunID != 900 || res.Attempt != 2 {
		t.Fatalf("result = %+v, want run 900 attempt 2", res)
	}
	mu.Lock()
	finalCalls := handlerCalls
	mu.Unlock()
	if finalCalls != callsAfterCycles {
		t.Fatalf("handler calls after attempt change = %d, want %d (no resend)", finalCalls, callsAfterCycles)
	}
}

func arbiterReferencePtr(value int) *int {
	copied := value
	return &copied
}

func arbiterReferenceSnapshot(selfHosted map[string]runnerCapacity, hostedInProgress int, max *int) capacitySnapshot {
	return capacitySnapshot{
		SelfHosted:        selfHosted,
		HostedInProgress:  hostedInProgress,
		MaxConcurrentJobs: cloneInt(max),
		PoolConflicts:     map[string]bool{},
	}
}

func arbiterReferenceIntEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func arbiterReferenceRequireResource(t *testing.T, got, want ResourceSnapshot) {
	t.Helper()
	if got.Online != want.Online || got.Busy != want.Busy || got.Pending != want.Pending {
		t.Fatalf("resource snapshot = online %d busy %d pending %d; want online %d busy %d pending %d",
			got.Online, got.Busy, got.Pending, want.Online, want.Busy, want.Pending)
	}
	if !arbiterReferenceIntEqual(got.Available, want.Available) ||
		!arbiterReferenceIntEqual(got.MaxConcurrentJobs, want.MaxConcurrentJobs) ||
		!arbiterReferenceIntEqual(got.InProgress, want.InProgress) {
		t.Fatalf("resource pointers = available %v max %v in_progress %v; want %v %v %v",
			got.Available, got.MaxConcurrentJobs, got.InProgress,
			want.Available, want.MaxConcurrentJobs, want.InProgress)
	}
}

// TestArbiterReferenceRuntimeInterface ports core reference arbiter_test.go
// scenarios through the frozen failureArbiterRuntime interface: resource math,
// admission ordering, observation visibility, pool conflicts and expiry.
func TestArbiterReferenceRuntimeInterface(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	t.Run("resource view and admission ordering", func(t *testing.T) {
		var arb failureArbiterRuntime = newArbiter([]string{"linux"}, nil)
		arb.UpdateSnapshot(arbiterReferenceSnapshot(map[string]runnerCapacity{"linux": {Online: 5, Busy: 2}}, 0, nil))
		arb.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 2}})
		decisions := arb.Admit(now)
		if len(decisions) != 1 || !decisions[0].Granted {
			t.Fatalf("Admit() = %+v; want one granted decision", decisions)
		}
		view := arb.ResourceView()
		arbiterReferenceRequireResource(t, view["linux"], ResourceSnapshot{Online: 5, Busy: 2, Pending: 2, Available: arbiterReferencePtr(1)})
		arbiterReferenceRequireResource(t, view[arbiterHostedPool], ResourceSnapshot{Pending: 0, InProgress: arbiterReferencePtr(0)})
		arb.Release("main", 1)
		arbiterReferenceRequireResource(t, arb.ResourceView()["linux"], ResourceSnapshot{Online: 5, Busy: 2, Pending: 0, Available: arbiterReferencePtr(3)})

		ordering := newArbiter([]string{"linux"}, nil)
		ordering.UpdateSnapshot(arbiterReferenceSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}}, 0, nil))
		base := now
		for _, candidate := range []segmentCandidate{
			{Target: "zeta", SegmentID: 1, Kind: "segment", AcceptedAt: base.Add(2 * time.Minute)},
			{Target: "main", SegmentID: 2, Kind: "segment", AcceptedAt: base.Add(time.Minute)},
			{Target: "alpha", SegmentID: 1, Kind: "segment", AcceptedAt: base.Add(time.Minute)},
			{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: base.Add(time.Minute)},
			{Target: "omega", SegmentID: 5, Kind: "urgent", AcceptedAt: base.Add(9 * time.Minute)},
		} {
			ordering.Submit(candidate)
		}
		results := ordering.Admit(base.Add(10 * time.Minute))
		wantOrder := []struct {
			target    string
			segmentID int
			granted   bool
		}{
			{target: "omega", segmentID: 5, granted: true},
			{target: "alpha", segmentID: 1, granted: true},
			{target: "main", segmentID: 1, granted: false},
			{target: "main", segmentID: 2, granted: false},
			{target: "zeta", segmentID: 1, granted: false},
		}
		if len(results) != len(wantOrder) {
			t.Fatalf("Admit() returned %d decisions; want %d", len(results), len(wantOrder))
		}
		for index, want := range wantOrder {
			got := results[index]
			if got.Target != want.target || got.SegmentID != want.segmentID || got.Granted != want.granted {
				t.Fatalf("decision %d = %+v; want %s/%d granted=%v", index, got, want.target, want.segmentID, want.granted)
			}
			if !want.granted && got.BlockedDetail != "pool=linux demand=1 available=0" {
				t.Fatalf("decision %d blocked detail = %q; want pool=linux demand=1 available=0", index, got.BlockedDetail)
			}
		}
		arbiterReferenceRequireResource(t, ordering.ResourceView()["linux"], ResourceSnapshot{Online: 2, Busy: 0, Pending: 2, Available: arbiterReferencePtr(0)})
	})

	t.Run("observation visibility and pool conflict", func(t *testing.T) {
		var arb failureArbiterRuntime = newArbiter([]string{"linux"}, nil)
		arb.UpdateSnapshot(arbiterReferenceSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 1}}, 0, nil))
		arb.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
		if results := arb.Admit(now); len(results) != 1 || !results[0].Granted {
			t.Fatalf("Admit() = %+v; want granted", results)
		}
		arb.ObserveJobs("main", 1, 55, []github.Job{{ID: 1, Status: "queued", Labels: []string{"self-hosted", "linux"}}}, now)
		if got := arb.ResourceView()["linux"].Pending; got != 1 {
			t.Fatalf("pending after queued observation = %d; want 1", got)
		}
		arb.ObserveJobs("main", 1, 55, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
		if got := arb.ResourceView()["linux"].Pending; got != 0 {
			t.Fatalf("pending after visible observation = %d; want 0", got)
		}

		conflict := newArbiter([]string{"linux", "gpu"}, nil)
		conflict.UpdateSnapshot(arbiterReferenceSnapshot(map[string]runnerCapacity{
			"linux": {Online: 2, Busy: 0},
			"gpu":   {Online: 2, Busy: 0},
		}, 0, nil))
		conflict.ObserveJobs("main", 1, 100, []github.Job{{ID: 10, Status: "in_progress", Labels: []string{"self-hosted", "linux", "gpu"}}}, now)
		conflict.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
		conflict.Submit(segmentCandidate{Target: "main", SegmentID: 2, Kind: "segment", AcceptedAt: now.Add(time.Second), Pools: map[string]int{"linux": 1}})
		results := conflict.Admit(now.Add(2 * time.Second))
		if len(results) != 2 || results[0].Granted || results[0].BlockedDetail != arbiterPoolConflictDetail || !results[1].Granted {
			t.Fatalf("pool conflict decisions = %+v; want segment 1 denied with pool_conflict and segment 2 granted", results)
		}
	})

	t.Run("pending expiry and reconcile", func(t *testing.T) {
		var arb failureArbiterRuntime = newArbiter(nil, arbiterReferencePtr(2))
		arb.UpdateSnapshot(arbiterReferenceSnapshot(nil, 0, arbiterReferencePtr(2)))
		arb.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{arbiterHostedPool: 1}})
		if results := arb.Admit(now); len(results) != 1 || !results[0].Granted {
			t.Fatalf("Admit() = %+v; want granted", results)
		}
		pollInterval := 20 * time.Second
		if expired := arb.ExpirePending(now.Add(2*pollInterval), pollInterval); len(expired) != 0 {
			t.Fatalf("ExpirePending(2 polls) = %+v; want none", expired)
		}
		expired := arb.ExpirePending(now.Add(3*pollInterval+time.Second), pollInterval)
		if len(expired) != 1 || expired[0].SegmentID != 1 {
			t.Fatalf("ExpirePending(3 polls + 1s) = %+v; want segment 1", expired)
		}
		reconcileAt := now.Add(4 * pollInterval)
		if err := arb.ReconcileExpired("main", expired, func() time.Time { return reconcileAt }, func(segmentID int) (bool, error) {
			return segmentID == 1, nil
		}); err != nil {
			t.Fatalf("ReconcileExpired(active) error = %v", err)
		}
		if candidates := arb.ExpiredCandidates("main"); len(candidates) != 0 {
			t.Fatalf("ExpiredCandidates() after active reconcile = %+v; want none", candidates)
		}
		if again := arb.ExpirePending(reconcileAt.Add(3*pollInterval+time.Second), pollInterval); len(again) != 1 {
			t.Fatalf("ExpirePending() after refresh = %+v; want segment 1", again)
		} else if err := arb.ReconcileExpired("main", again, func() time.Time { return reconcileAt.Add(3*pollInterval + 2*time.Second) }, func(int) (bool, error) {
			return false, nil
		}); err != nil {
			t.Fatalf("ReconcileExpired(inactive) error = %v", err)
		}
		if arb.TracksSegment("main", 1) {
			t.Fatal("inactive reconcile left segment 1 tracked")
		}
		arbiterReferenceRequireResource(t, arb.ResourceView()[arbiterHostedPool], ResourceSnapshot{Pending: 0, Available: arbiterReferencePtr(2), MaxConcurrentJobs: arbiterReferencePtr(2), InProgress: arbiterReferencePtr(0)})
	})
}
