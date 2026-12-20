package train

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const actionTestHang = 5 * time.Second

var actionTestBaseTime = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

type actionTestTimer struct {
	at time.Time
	ch chan time.Time
}

type actionTestClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []actionTestTimer
}

func newActionTestClock() *actionTestClock {
	return &actionTestClock{now: actionTestBaseTime}
}

func (c *actionTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *actionTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, actionTestTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	return ch
}

func (c *actionTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	kept := c.timers[:0]
	var due []chan time.Time
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			due = append(due, timer.ch)
		} else {
			kept = append(kept, timer)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, ch := range due {
		select {
		case ch <- now:
		default:
		}
	}
}

type actionTestGitHub struct {
	github.Client

	mu         sync.Mutex
	branches   map[string]string
	deleted    []string
	branchRead []string
	runs       map[int64]github.WorkflowRun
	reruns     []int64
	cancelled  []int64
}

func newActionTestGitHub() *actionTestGitHub {
	return &actionTestGitHub{
		branches: make(map[string]string),
		runs:     make(map[int64]github.WorkflowRun),
	}
}

func (g *actionTestGitHub) setBranch(branch, head string) {
	g.mu.Lock()
	g.branches[branch] = head
	g.mu.Unlock()
}

func (g *actionTestGitHub) setRun(run github.WorkflowRun) {
	g.mu.Lock()
	g.runs[run.ID] = run
	g.mu.Unlock()
}

func (g *actionTestGitHub) setRunAttempt(id int64, attempt int) {
	g.mu.Lock()
	run := g.runs[id]
	run.RunAttempt = attempt
	g.runs[id] = run
	g.mu.Unlock()
}

func (g *actionTestGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.branchRead = append(g.branchRead, branch)
	if head, ok := g.branches[branch]; ok {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch not found"}
}

func (g *actionTestGitHub) DeleteBranch(_ context.Context, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deleted = append(g.deleted, branch)
	return nil
}

func (g *actionTestGitHub) WorkflowRun(_ context.Context, runID int64) (github.WorkflowRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if run, ok := g.runs[runID]; ok {
		return run, nil
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"}
}

func (g *actionTestGitHub) RerunFailedJobs(_ context.Context, runID int64) (github.Rerun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reruns = append(g.reruns, runID)
	return github.Rerun{RunID: runID}, nil
}

func (g *actionTestGitHub) CancelRun(_ context.Context, runID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelled = append(g.cancelled, runID)
	return nil
}

func (g *actionTestGitHub) snapshot() (branches []string, deleted []string, reruns []int64, cancelled []int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.branchRead...), append([]string(nil), g.deleted...),
		append([]int64(nil), g.reruns...), append([]int64(nil), g.cancelled...)
}

type actionTestEnv struct {
	svc  *Service
	act  *actionExecutor
	db   *gorm.DB
	clk  *actionTestClock
	repo string
	gh   *actionTestGitHub
}

func actionTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	return cfg
}

func actionTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func newActionTestService(t *testing.T, db *gorm.DB, project external.Project, clk *actionTestClock, gh github.Client, logger *slog.Logger) *Service {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	if clk == nil {
		clk = newActionTestClock()
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svc, err := New(Options{
		Project: project,
		Config:  actionTestConfig(),
		DB:      db,
		Logger:  logger,
		Clock:   clk,
		GitHub:  gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		_ = svc.Stop(context.Background())
		svc.mu.Lock()
		cancel := svc.workCancel
		svc.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
	return svc
}

func newActionTestEnv(t *testing.T) *actionTestEnv {
	return newActionTestEnvWith(t, nil)
}

func newActionTestEnvWith(t *testing.T, gh *actionTestGitHub) *actionTestEnv {
	return newActionTestEnvWithLogger(t, gh, nil)
}

func newActionTestEnvWithLogger(t *testing.T, gh *actionTestGitHub, logger *slog.Logger) *actionTestEnv {
	t.Helper()
	db := newStoreTestDB(t)
	clk := newActionTestClock()
	var client github.Client
	if gh != nil {
		client = gh
	}
	svc := newActionTestService(t, db, actionTestProject(7, "acme/app"), clk, client, logger)
	act := newActionExecutor(svc)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		_ = act.Stop(ctx)
	})
	return &actionTestEnv{svc: svc, act: act, db: db, clk: clk, repo: svc.repoKey(), gh: gh}
}

func (e *actionTestEnv) seedAction(t *testing.T, row actionRow) int64 {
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

func (e *actionTestEnv) enqueue(t *testing.T, intent actionIntent) int64 {
	t.Helper()
	id, err := e.act.Enqueue(context.Background(), e.db, e.repo, intent)
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", intent.Kind, err)
	}
	return id
}

func (e *actionTestEnv) loadAction(t *testing.T, id int64) actionRow {
	t.Helper()
	var row actionRow
	if err := e.db.Table("train_actions").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading action %d: %v", id, err)
	}
	row.Created = utcTime(row.Created)
	row.Finished = utcTimePtr(row.Finished)
	return row
}

func (e *actionTestEnv) waitIdle(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
	defer cancel()
	if err := e.act.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

func (e *actionTestEnv) advanceToIdle(t *testing.T, d time.Duration) {
	t.Helper()
	e.clk.Advance(d)
	e.waitIdle(t)
}

func actionTestWait(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(actionTestHang):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func actionTestResult(t *testing.T, row actionRow) actionResult {
	t.Helper()
	if row.Result == "" {
		return actionResult{}
	}
	var res actionResult
	if err := json.Unmarshal([]byte(row.Result), &res); err != nil {
		t.Fatalf("decoding action %d result %q: %v", row.ID, row.Result, err)
	}
	return res
}

func actionTestIntentJSON(t *testing.T, intent actionIntent) string {
	t.Helper()
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("encoding intent: %v", err)
	}
	return string(raw)
}

func TestActionQueueEnqueueTransactionCommitAndRollback(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{Number: 11, URL: "https://example.test/pr/11"}, actionDone, nil
	})

	intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Branch: "segment/a", Head: "head-commit", Title: "check"}
	tx := env.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	id, err := env.act.Enqueue(context.Background(), tx, env.repo, intent)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("Enqueue in transaction: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 0 {
		_ = tx.Rollback()
		t.Fatalf("handler ran %d times before commit, want 0", calls.Load())
	}
	if err = tx.Commit().Error; err != nil {
		t.Fatalf("committing transaction: %v", err)
	}

	row := env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("row after commit status=%q finished=%v, want pending with nil finished", row.Status, row.Finished)
	}
	if !row.Created.Equal(actionTestBaseTime) || row.Created.Location() != time.UTC {
		t.Errorf("created = %v, want %v UTC", row.Created, actionTestBaseTime)
	}
	var stored map[string]json.RawMessage
	if err = json.Unmarshal([]byte(row.Intent), &stored); err != nil {
		t.Fatalf("decoding stored intent: %v", err)
	}
	if _, ok := stored["kind"]; ok {
		t.Errorf("stored intent includes kind: %s", row.Intent)
	}

	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("handler calls = %d, want 1", calls.Load())
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("final row status=%q finished=%v, want done", row.Status, row.Finished)
	}
	res := actionTestResult(t, row)
	if res.Number != 11 || res.URL != "https://example.test/pr/11" || res.HeadSHA != "head-commit" {
		t.Fatalf("result = %+v, want handler number/url and intent head", res)
	}

	tx2 := env.db.Begin()
	rolledID, err := env.act.Enqueue(context.Background(), tx2, env.repo, intent)
	if err != nil {
		_ = tx2.Rollback()
		t.Fatalf("Enqueue rolled back transaction: %v", err)
	}
	if err = tx2.Rollback().Error; err != nil {
		t.Fatalf("rollback: %v", err)
	}
	var rolledCount int64
	if countErr := env.db.Table("train_actions").Where("id = ?", rolledID).Count(&rolledCount).Error; countErr != nil {
		t.Fatalf("counting rolled action: %v", countErr)
	}
	if rolledCount != 0 {
		t.Errorf("rolled back action count = %d, want 0", rolledCount)
	}
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Errorf("handler calls after rolled back transaction = %d, want 1", calls.Load())
	}

	defaultedID, err := env.act.Enqueue(context.Background(), nil, "", actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 3})
	if err != nil {
		t.Fatalf("Enqueue default repo: %v", err)
	}
	if row := env.loadAction(t, defaultedID); row.Repo != env.repo {
		t.Errorf("default repo = %q, want %q", row.Repo, env.repo)
	}
	if _, err := env.act.Enqueue(context.Background(), env.db, "project:999", intent); err == nil {
		t.Error("Enqueue for another project repo succeeded, want error")
	}
	if _, err := env.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{Target: "main"}); err == nil {
		t.Error("Enqueue without kind succeeded, want error")
	}
}

func TestActionWorkerClaimOrderingAndDuplicateKicks(t *testing.T) {
	env := newActionTestEnv(t)
	var mu sync.Mutex
	var order []int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		order = append(order, a.ID)
		mu.Unlock()
		return actionResult{}, actionDone, nil
	})

	late := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":"late"}`, Created: actionTestBaseTime.Add(2 * time.Second)})
	first := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":"first"}`, Created: actionTestBaseTime})
	third := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":"third"}`, Created: actionTestBaseTime.Add(time.Second)})
	second := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":"second"}`, Created: actionTestBaseTime})

	var kicks sync.WaitGroup
	for i := 0; i < 16; i++ {
		kicks.Add(1)
		go func() {
			defer kicks.Done()
			env.act.Kick()
		}()
	}
	kicks.Wait()
	env.waitIdle(t)

	mu.Lock()
	gotOrder := append([]int64(nil), order...)
	mu.Unlock()
	wantOrder := []int64{first, second, third, late}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("processed order = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("processed order = %v, want %v", gotOrder, wantOrder)
		}
	}
	for _, id := range wantOrder {
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Errorf("action %d status = %q, want done", id, row.Status)
		}
	}
}

func TestActionWorkerWaitIdleSerializesHandlers(t *testing.T) {
	env := newActionTestEnv(t)
	started := make(chan int, 2)
	release := make(chan struct{})
	var mu sync.Mutex
	active, maxActive, calls := 0, 0, 0
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		active++
		calls++
		call := calls
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		started <- call
		select {
		case <-release:
		case <-ctx.Done():
			return actionResult{}, actionFailed, ctx.Err()
		}
		mu.Lock()
		active--
		mu.Unlock()
		return actionResult{Number: call}, actionDone, nil
	})
	intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "head"}
	firstID := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: actionTestIntentJSON(t, intent)})
	secondID := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: actionTestIntentJSON(t, intent), Created: actionTestBaseTime.Add(time.Second)})
	landID := env.seedAction(t, actionRow{Kind: actionKindLand, Target: "main", Intent: `{"head":"land"}`})
	env.act.Kick()

	idleCtx, idleCancel := context.WithTimeout(context.Background(), actionTestHang)
	defer idleCancel()
	idleDone := make(chan error, 1)
	go func() {
		idleDone <- env.act.WaitIdle(idleCtx)
	}()

	select {
	case call := <-started:
		if call != 1 {
			t.Fatalf("first started call = %d, want 1", call)
		}
	case <-time.After(actionTestHang):
		t.Fatal("timed out waiting for first handler call")
	}
	select {
	case err := <-idleDone:
		t.Fatalf("WaitIdle returned %v while handler was executing", err)
	default:
	}
	release <- struct{}{}
	select {
	case call := <-started:
		if call != 2 {
			t.Fatalf("second started call = %d, want 2", call)
		}
	case <-time.After(actionTestHang):
		t.Fatal("timed out waiting for second handler call")
	}
	select {
	case err := <-idleDone:
		t.Fatalf("WaitIdle returned %v while second action was queued", err)
	default:
	}
	release <- struct{}{}
	select {
	case err := <-idleDone:
		if err != nil {
			t.Fatalf("WaitIdle returned error: %v", err)
		}
	case <-time.After(actionTestHang):
		t.Fatal("timed out waiting for WaitIdle to return")
	}
	mu.Lock()
	gotCalls, gotMax := calls, maxActive
	mu.Unlock()
	if gotCalls != 2 || gotMax != 1 {
		t.Fatalf("calls=%d maxActive=%d, want 2 and 1", gotCalls, gotMax)
	}
	for _, id := range []int64{firstID, secondID} {
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Errorf("action %d status = %q, want done", id, row.Status)
		}
	}
	if row := env.loadAction(t, landID); row.Status != string(actionPending) {
		t.Errorf("land action status = %q, want pending ignored by executor", row.Status)
	}
}

func TestActionWorkerWaitIdleProcessesDuePending(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{Number: 3}, actionDone, nil
	})
	id := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":"h"}`})
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("handler calls = %d, want 1 from WaitIdle due processing", calls.Load())
	}
	if row := env.loadAction(t, id); row.Status != string(actionDone) {
		t.Fatalf("status = %q, want done", row.Status)
	}
}

func TestActionWorkerConcurrentKicksAndReconcile(t *testing.T) {
	env := newActionTestEnv(t)
	var mu sync.Mutex
	counts := make(map[int64]int)
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		counts[a.ID]++
		mu.Unlock()
		time.Sleep(time.Millisecond)
		return actionResult{}, actionDone, nil
	})
	ids := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		ids = append(ids, env.seedAction(t, actionRow{
			Kind:    actionKindCreateCheckRequest,
			Target:  "main",
			Intent:  `{"head":"h"}`,
			Created: actionTestBaseTime.Add(time.Duration(i) * time.Second),
		}))
	}
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				env.act.Kick()
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				if err := env.act.ReconcilePending(context.Background()); err != nil {
					t.Errorf("ReconcilePending: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	env.waitIdle(t)
	mu.Lock()
	defer mu.Unlock()
	for _, id := range ids {
		if counts[id] != 1 {
			t.Errorf("action %d processed %d times, want 1", id, counts[id])
		}
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Errorf("action %d status = %q, want done", id, row.Status)
		}
	}
}

func TestActionRetryTransientBackoffAndCap(t *testing.T) {
	env := newActionTestEnv(t)
	var mu sync.Mutex
	calls := 0
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		if call <= 2 {
			return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "upstream down"}
		}
		return actionResult{Number: 7, URL: "https://example.test/pr/7", HeadSHA: "head7"}, actionDone, nil
	})
	id := env.enqueue(t, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", SegmentID: 3, Branch: "segment/a", Base: "main", Head: "head7"})
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	env.act.Kick()
	env.waitIdle(t)
	if callCount() != 1 {
		t.Fatalf("calls after first failure = %d, want 1", callCount())
	}
	row := env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Finished != nil || row.Result != "" {
		t.Fatalf("row after transient failure status=%q finished=%v result=%q, want untouched pending", row.Status, row.Finished, row.Result)
	}
	env.advanceToIdle(t, 500*time.Millisecond)
	if callCount() != 1 {
		t.Fatalf("calls before first backoff = %d, want 1", callCount())
	}
	env.advanceToIdle(t, 500*time.Millisecond)
	if callCount() != 2 {
		t.Fatalf("calls at first backoff = %d, want 2", callCount())
	}
	env.advanceToIdle(t, 1500*time.Millisecond)
	if callCount() != 2 {
		t.Fatalf("calls before second backoff = %d, want 2", callCount())
	}
	env.advanceToIdle(t, 500*time.Millisecond)
	if callCount() != 3 {
		t.Fatalf("calls at second backoff = %d, want 3", callCount())
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("final row status=%q finished=%v, want done", row.Status, row.Finished)
	}
	res := actionTestResult(t, row)
	if res.Number != 7 || res.URL != "https://example.test/pr/7" || res.HeadSHA != "head7" {
		t.Fatalf("result = %+v", res)
	}
	if state := env.act.retryState(id); state.attempts != 0 || !state.due.IsZero() {
		t.Errorf("retry state after done = %+v, want cleared", state)
	}

	short := &actionExecutor{pollInterval: 3 * time.Second}
	if got := short.backoffDelay(1); got != time.Second {
		t.Errorf("backoffDelay(1) = %v, want 1s", got)
	}
	if got := short.backoffDelay(2); got != 2*time.Second {
		t.Errorf("backoffDelay(2) = %v, want 2s", got)
	}
	if got := short.backoffDelay(3); got != 3*time.Second {
		t.Errorf("backoffDelay(3) = %v, want cap 3s", got)
	}
	if got := short.backoffDelay(6); got != 3*time.Second {
		t.Errorf("backoffDelay(6) = %v, want cap 3s", got)
	}
	long := &actionExecutor{pollInterval: 60 * time.Second}
	if got := long.backoffDelay(10); got != actionBackoffCap {
		t.Errorf("backoffDelay with long poll = %v, want %v", got, actionBackoffCap)
	}
}

func TestActionRetryRateLimitedAndResetDelay(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		if calls.Add(1) == 1 {
			return actionResult{}, "", &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down", RetryAfter: 2 * time.Second}
		}
		return actionResult{Number: 9}, actionDone, nil
	})
	id := env.enqueue(t, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "head"})
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	row := env.loadAction(t, id)
	if row.Status != string(actionPending) {
		t.Fatalf("status after rate limit = %q, want pending", row.Status)
	}
	if res := actionTestResult(t, row); res.ErrorKind != "" {
		t.Errorf("pending row result should stay unwritten, got %+v", res)
	}
	env.advanceToIdle(t, time.Second)
	if calls.Load() != 1 {
		t.Fatalf("calls after 1s = %d, want 1", calls.Load())
	}
	env.advanceToIdle(t, time.Second)
	if calls.Load() != 2 {
		t.Fatalf("calls after RetryAfter = %d, want 2", calls.Load())
	}
	if row := env.loadAction(t, id); row.Status != string(actionDone) {
		t.Fatalf("status after retry = %q, want done", row.Status)
	}

	now := actionTestBaseTime
	if got := env.act.retryDelay(1, now, &github.Error{Kind: github.RateLimited, ResetAt: now.Add(5 * time.Second)}); got != 5*time.Second {
		t.Errorf("retryDelay ResetAt = %v, want 5s", got)
	}
	if got := env.act.retryDelay(1, now, &github.Error{Kind: github.RateLimited, RetryAfter: 2500 * time.Millisecond}); got != 2500*time.Millisecond {
		t.Errorf("retryDelay RetryAfter = %v, want 2.5s", got)
	}
}

func TestActionOutcomeErrorClassification(t *testing.T) {
	cases := []struct {
		name           string
		handlerErr     error
		handlerOutcome actionOutcome
		wantStatus     actionOutcome
		wantKind       string
		wantConflict   string
	}{
		{name: "auth terminal", handlerErr: &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"}, wantStatus: actionFailed, wantKind: "auth-error"},
		{name: "not found terminal", handlerErr: &github.Error{Kind: github.NotFound, Status: 404, Message: "missing"}, wantStatus: actionFailed, wantKind: "not-found"},
		{name: "conflict terminal", handlerErr: &github.Error{Kind: github.Conflict, Status: 409, Message: "not fast forward", CurrentHead: "other"}, wantStatus: actionFailed, wantKind: "conflict", wantConflict: "other"},
		{name: "branch protected terminal", handlerErr: &github.Error{Kind: github.BranchProtected, Status: 422, Message: "protected"}, wantStatus: actionFailed, wantKind: "branch-protected"},
		{name: "rate limited pending", handlerErr: &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down"}, wantStatus: actionPending, wantKind: "rate-limited"},
		{name: "github transient pending", handlerErr: &github.Error{Kind: github.GitHub, Status: 502, Message: "upstream"}, wantStatus: actionPending, wantKind: "github-error"},
		{name: "generic pending", handlerErr: errors.New("boom"), wantStatus: actionPending, wantKind: "github-error"},
		{name: "explicit failed outcome", handlerErr: errors.New("bad request"), handlerOutcome: actionFailed, wantStatus: actionFailed, wantKind: "github-error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newActionTestEnv(t)
			var calls atomic.Int64
			env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
				calls.Add(1)
				return actionResult{}, tc.handlerOutcome, tc.handlerErr
			})
			id := env.enqueue(t, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "head"})
			env.act.Kick()
			env.waitIdle(t)
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1", calls.Load())
			}
			row := env.loadAction(t, id)
			if row.Status != string(tc.wantStatus) {
				t.Fatalf("status = %q, want %q", row.Status, tc.wantStatus)
			}
			if tc.wantStatus == actionPending {
				if row.Finished != nil || row.Result != "" {
					t.Fatalf("pending row finished=%v result=%q, want nil and empty", row.Finished, row.Result)
				}
				return
			}
			if row.Finished == nil {
				t.Fatal("finished timestamp is nil for terminal action")
			}
			res := actionTestResult(t, row)
			if res.ErrorKind != tc.wantKind {
				t.Errorf("result error_kind = %q, want %q (result %+v)", res.ErrorKind, tc.wantKind, res)
			}
			if res.Error == "" {
				t.Errorf("result error is empty for %+v", res)
			}
			if res.ConflictHead != tc.wantConflict {
				t.Errorf("result conflict_head = %q, want %q", res.ConflictHead, tc.wantConflict)
			}
			if tc.wantKind == "auth-error" {
				env.advanceToIdle(t, time.Hour)
				if calls.Load() != 1 {
					t.Errorf("auth terminal retried %d times, want 1", calls.Load())
				}
			}
		})
	}
}

func TestActionOutcomeSuccessFillsDoneResult(t *testing.T) {
	env := newActionTestEnv(t)
	env.act.Register(actionKindCloseCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		return actionResult{}, "", nil
	})
	env.act.Register(actionKindCancelRun, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		return actionResult{}, actionDone, nil
	})
	env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		return actionResult{}, actionDone, nil
	})

	closeID := env.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 42, Head: "head42"})
	cancelID := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 77})
	rerunID := env.enqueue(t, actionIntent{Kind: actionKindRerunFailedJobs, Target: "main", RunID: 55, PreviousAttempt: 1})
	env.act.Kick()
	env.waitIdle(t)

	closeRes := actionTestResult(t, env.loadAction(t, closeID))
	if closeRes.Number != 42 || closeRes.HeadSHA != "head42" {
		t.Errorf("close result = %+v, want number 42 head head42", closeRes)
	}
	cancelRes := actionTestResult(t, env.loadAction(t, cancelID))
	if cancelRes.RunID != 77 {
		t.Errorf("cancel result = %+v, want run 77", cancelRes)
	}
	rerunRow := env.loadAction(t, rerunID)
	if rerunRow.Status != string(actionDone) {
		t.Fatalf("rerun status = %q, want done", rerunRow.Status)
	}
	rerunRes := actionTestResult(t, rerunRow)
	if rerunRes.RunID != 55 || rerunRes.Attempt != 2 {
		t.Errorf("rerun result = %+v, want run 55 attempt 2", rerunRes)
	}
}

func TestActionOutcomeInvalidIntentFails(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{}, actionDone, nil
	})
	id := env.seedAction(t, actionRow{Kind: actionKindCreateCheckRequest, Target: "main", Intent: `{"head":`})
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 0 {
		t.Fatalf("handler calls = %d, want 0", calls.Load())
	}
	row := env.loadAction(t, id)
	if row.Status != string(actionFailed) || row.Finished == nil {
		t.Fatalf("status=%q finished=%v, want failed", row.Status, row.Finished)
	}
	res := actionTestResult(t, row)
	if res.ErrorKind != "invalid-request" || !strings.Contains(res.Error, "decode create_check_request intent") {
		t.Errorf("result = %+v, want invalid-request decode error", res)
	}
}

func TestActionOutcomePrecheckReconcile(t *testing.T) {
	t.Run("delete branch reconcile paths", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setBranch("segment/live", "head-live")
		gh.setBranch("segment/changed", "new-head")
		env := newActionTestEnvWith(t, gh)

		missingID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindDeleteBranch, Intent: `{"branch":"segment/gone"}`})
		changedID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindDeleteBranch, Intent: `{"branch":"segment/changed","head":"old-head"}`})
		liveID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindDeleteBranch, Intent: `{"branch":"segment/live","head":"head-live"}`})
		invalidID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindDeleteBranch, Intent: `{"segment_id":5}`})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if row := env.loadAction(t, missingID); row.Status != string(actionDone) {
			t.Errorf("missing branch status = %q, want done", row.Status)
		}
		changed := env.loadAction(t, changedID)
		if changed.Status != string(actionDone) {
			t.Errorf("changed head status = %q, want done", changed.Status)
		}
		if row := env.loadAction(t, liveID); row.Status != string(actionDone) {
			t.Errorf("live branch status = %q, want done", row.Status)
		}
		invalid := env.loadAction(t, invalidID)
		if invalid.Status != string(actionFailed) {
			t.Errorf("invalid branch status = %q, want failed", invalid.Status)
		}
		if res := actionTestResult(t, invalid); res.ErrorKind != "invalid-request" {
			t.Errorf("invalid branch result = %+v, want invalid-request", res)
		}
		branches, deleted, _, _ := gh.snapshot()
		if len(deleted) != 1 || deleted[0] != "segment/live" {
			t.Errorf("deleted branches = %v, want [segment/live]", deleted)
		}
		wantReads := []string{"segment/gone", "segment/changed", "segment/live"}
		if len(branches) != len(wantReads) {
			t.Errorf("branch reads = %v, want %v", branches, wantReads)
		} else {
			for i := range wantReads {
				if branches[i] != wantReads[i] {
					t.Errorf("branch reads = %v, want %v", branches, wantReads)
					break
				}
			}
		}
	})

	t.Run("delete branch uses segment lookup within project", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setBranch("segment/by-id", "head-id")
		env := newActionTestEnvWith(t, gh)
		if err := env.svc.store.createTarget(env.db, targetRow{Repo: env.repo, Target: "main", Updated: actionTestBaseTime}); err != nil {
			t.Fatalf("createTarget: %v", err)
		}
		seg := segmentRow{Repo: env.repo, Target: "main", Branch: "segment/by-id", Kind: "segment", Head: "head-id", State: "voided", AcceptedAt: actionTestBaseTime}
		if err := env.svc.store.insertSegment(env.db, &seg); err != nil {
			t.Fatalf("insertSegment: %v", err)
		}
		id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindDeleteBranch, Intent: `{"segment_id":` + jsonInt64(seg.ID) + `}`})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		_, deleted, _, _ := gh.snapshot()
		if len(deleted) != 1 || deleted[0] != "segment/by-id" {
			t.Errorf("deleted branches = %v, want [segment/by-id]", deleted)
		}
	})

	t.Run("cancel run reconcile paths", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setRun(github.WorkflowRun{ID: 80, Status: "completed", Conclusion: "cancelled"})
		gh.setRun(github.WorkflowRun{ID: 81, Status: "in_progress"})
		env := newActionTestEnvWith(t, gh)
		var calls atomic.Int64
		env.act.Register(actionKindCancelRun, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls.Add(1)
			if err := env.svc.githubFor(a.Target).CancelRun(ctx, 81); err != nil {
				return actionResult{}, "", err
			}
			return actionResult{}, actionDone, nil
		})
		completedID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCancelRun, Intent: `{"run_id":80,"segment_id":9}`})
		missingID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCancelRun, Intent: `{"run_id":78,"segment_id":9}`})
		activeID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCancelRun, Intent: `{"run_id":81,"segment_id":9}`})
		invalidID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCancelRun, Intent: `{"segment_id":9}`})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		for _, tc := range []struct {
			name string
			id   int64
			want actionOutcome
		}{
			{"completed run", completedID, actionDone},
			{"missing run", missingID, actionDone},
			{"active run", activeID, actionDone},
			{"missing run id", invalidID, actionFailed},
		} {
			if row := env.loadAction(t, tc.id); row.Status != string(tc.want) {
				t.Errorf("%s status = %q, want %q", tc.name, row.Status, tc.want)
			}
		}
		if res := actionTestResult(t, env.loadAction(t, missingID)); res.RunID != 78 {
			t.Errorf("missing run result = %+v, want run 78", res)
		}
		if res := actionTestResult(t, env.loadAction(t, invalidID)); res.ErrorKind != "invalid-request" {
			t.Errorf("invalid cancel result = %+v, want invalid-request", res)
		}
		if calls.Load() != 1 {
			t.Errorf("cancel handler calls = %d, want 1", calls.Load())
		}
		_, _, _, cancelled := gh.snapshot()
		if len(cancelled) != 1 || cancelled[0] != 81 {
			t.Errorf("cancelled runs = %v, want [81]", cancelled)
		}
	})

	t.Run("rerun reconcile checks attempt first", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setRun(github.WorkflowRun{ID: 500, Status: "in_progress", RunAttempt: 2})
		env := newActionTestEnvWith(t, gh)
		var calls atomic.Int64
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls.Add(1)
			return actionResult{}, actionDone, nil
		})
		alreadyID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindRerunFailedJobs, Intent: `{"target":"main","segment_id":2,"run_id":500,"previous_attempt":1}`})
		invalidID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindRerunFailedJobs, Intent: `{"target":"main","segment_id":2,"previous_attempt":1}`})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		already := env.loadAction(t, alreadyID)
		if already.Status != string(actionDone) {
			t.Fatalf("already increased status = %q, want done", already.Status)
		}
		if res := actionTestResult(t, already); res.RunID != 500 || res.Attempt != 2 {
			t.Errorf("already increased result = %+v, want run 500 attempt 2", res)
		}
		invalid := env.loadAction(t, invalidID)
		if invalid.Status != string(actionFailed) {
			t.Fatalf("invalid rerun status = %q, want failed", invalid.Status)
		}
		if calls.Load() != 0 {
			t.Errorf("handler calls = %d, want 0 for precheck-completed and invalid rows", calls.Load())
		}
	})
}

func jsonInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestActionRetryMayHaveSucceeded(t *testing.T) {
	t.Run("confirmed by attempt", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setRun(github.WorkflowRun{ID: 600, Status: "in_progress", RunAttempt: 1})
		env := newActionTestEnvWith(t, gh)
		var calls atomic.Int64
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls.Add(1)
			gh.setRunAttempt(600, 2)
			return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "response lost", MayHaveSucceeded: true}
		})
		id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindRerunFailedJobs, Intent: `{"target":"main","segment_id":2,"run_id":600,"previous_attempt":1}`})
		env.act.Kick()
		env.waitIdle(t)
		if calls.Load() != 1 {
			t.Fatalf("handler calls = %d, want 1", calls.Load())
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) || row.Finished == nil {
			t.Fatalf("status=%q finished=%v, want done", row.Status, row.Finished)
		}
		if res := actionTestResult(t, row); res.RunID != 600 || res.Attempt != 2 {
			t.Errorf("result = %+v, want run 600 attempt 2", res)
		}
	})

	t.Run("unknown outcome stays pending until attempt changes", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setRun(github.WorkflowRun{ID: 700, Status: "in_progress", RunAttempt: 1})
		env := newActionTestEnvWith(t, gh)
		var calls atomic.Int64
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls.Add(1)
			return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 502, Message: "timeout", MayHaveSucceeded: true}
		})
		id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindRerunFailedJobs, Intent: `{"target":"main","segment_id":2,"run_id":700,"previous_attempt":1}`})
		env.act.Kick()
		env.waitIdle(t)
		if calls.Load() != 1 {
			t.Fatalf("initial handler calls = %d, want 1", calls.Load())
		}
		if row := env.loadAction(t, id); row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("initial status=%q finished=%v, want pending", row.Status, row.Finished)
		}
		env.advanceToIdle(t, time.Second)
		if calls.Load() != 1 {
			t.Fatalf("handler calls after gated retry = %d, want 1", calls.Load())
		}
		if row := env.loadAction(t, id); row.Status != string(actionPending) {
			t.Fatalf("status after gated retry = %q, want pending", row.Status)
		}
		gh.setRunAttempt(700, 2)
		env.advanceToIdle(t, 2*time.Second)
		if calls.Load() != 1 {
			t.Fatalf("handler calls after attempt increased = %d, want 1 (no resend)", calls.Load())
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status after attempt increased = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 700 || res.Attempt != 2 {
			t.Errorf("result = %+v, want run 700 attempt 2", res)
		}
	})

	t.Run("definitive failure resends once on retry", func(t *testing.T) {
		gh := newActionTestGitHub()
		gh.setRun(github.WorkflowRun{ID: 800, Status: "in_progress", RunAttempt: 1})
		env := newActionTestEnvWith(t, gh)
		var calls atomic.Int64
		env.act.Register(actionKindRerunFailedJobs, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			if calls.Add(1) == 1 {
				return actionResult{}, "", &github.Error{Kind: github.GitHub, Status: 422, Message: "temporary failure"}
			}
			return actionResult{RunID: 800, Attempt: 2}, actionDone, nil
		})
		id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindRerunFailedJobs, Intent: `{"target":"main","segment_id":2,"run_id":800,"previous_attempt":1}`})
		env.act.Kick()
		env.waitIdle(t)
		if calls.Load() != 1 || env.loadAction(t, id).Status != string(actionPending) {
			t.Fatalf("after first call calls=%d status=%q, want 1 and pending", calls.Load(), env.loadAction(t, id).Status)
		}
		env.advanceToIdle(t, time.Second)
		if calls.Load() != 2 {
			t.Fatalf("handler calls after retry = %d, want 2", calls.Load())
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 800 || res.Attempt != 2 {
			t.Errorf("result = %+v, want run 800 attempt 2", res)
		}
	})

	if isMayHaveSucceededError(nil) {
		t.Error("isMayHaveSucceededError(nil) = true")
	}
	wrapped := errors.New("outer")
	if isMayHaveSucceededError(wrapped) {
		t.Error("isMayHaveSucceededError(plain) = true")
	}
	if !isMayHaveSucceededError(errors.Join(wrapped, &github.Error{MayHaveSucceeded: true})) {
		t.Error("isMayHaveSucceededError(wrapped github error) = false")
	}
}

func TestActionPendingResultWrite(t *testing.T) {
	env := newActionTestEnv(t)
	pendingID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
	otherRepoID := env.seedAction(t, actionRow{Repo: "project:99", Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
	doneID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`, Status: string(actionDone), Result: `{"number":1}`})

	if err := env.act.writePendingResult(context.Background(), pendingID, actionResult{Number: 42, URL: "https://example.test/pr/42"}); err != nil {
		t.Fatalf("writePendingResult: %v", err)
	}
	row := env.loadAction(t, pendingID)
	if row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("row status=%q finished=%v, want pending with nil finished", row.Status, row.Finished)
	}
	res := actionTestResult(t, row)
	if res.Number != 42 || res.URL != "https://example.test/pr/42" {
		t.Errorf("pending result = %+v, want number 42 url", res)
	}
	if got := actionTestResult(t, env.loadAction(t, otherRepoID)); got.Number != 0 || got.URL != "" {
		t.Errorf("other project row result changed: %+v", got)
	}
	if err := env.act.writePendingResult(context.Background(), otherRepoID, actionResult{Number: 7}); err != nil {
		t.Fatalf("writePendingResult other repo: %v", err)
	}
	if got := actionTestResult(t, env.loadAction(t, otherRepoID)); got.Number != 0 {
		t.Errorf("other project row updated across repo: %+v", got)
	}
	if err := env.act.writePendingResult(context.Background(), doneID, actionResult{Number: 99}); err != nil {
		t.Fatalf("writePendingResult done row: %v", err)
	}
	if got := actionTestResult(t, env.loadAction(t, doneID)); got.Number != 1 {
		t.Errorf("done row result changed: %+v", got)
	}
	if err := env.act.writePendingResult(context.Background(), 0, actionResult{Number: 99}); err != nil {
		t.Errorf("writePendingResult zero id = %v, want nil", err)
	}
}

func TestActionPendingHandlerKeepsIntent(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	var finalPhase atomic.Bool
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		if finalPhase.Load() {
			return actionResult{Number: 12}, actionDone, nil
		}
		return actionResult{Number: 12}, actionPending, nil
	})
	intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", SegmentID: 4, Branch: "segment/a", Head: "head4"}
	stored := actionTestIntentJSON(t, intent)
	id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: stored})
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("handler calls = %d, want 1", calls.Load())
	}
	row := env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Finished != nil || row.Result != "" || row.Intent != stored {
		t.Fatalf("row after pending handler = %+v, want untouched pending with same intent", row)
	}
	env.advanceToIdle(t, time.Second)
	if calls.Load() != 2 {
		t.Fatalf("handler calls after retry = %d, want 2", calls.Load())
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Intent != stored {
		t.Fatalf("row after retry status=%q intent changed=%v, want pending", row.Status, row.Intent != stored)
	}
	finalPhase.Store(true)
	env.advanceToIdle(t, 2*time.Second)
	if calls.Load() != 3 {
		t.Fatalf("handler calls after second retry = %d, want 3", calls.Load())
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionDone) {
		t.Fatalf("final status = %q, want done", row.Status)
	}
	if res := actionTestResult(t, row); res.Number != 12 || res.HeadSHA != "head4" {
		t.Errorf("final result = %+v, want number 12 head head4", res)
	}
}

func TestActionPendingLogWakesExecutor(t *testing.T) {
	var logs actionTestLogBuffer
	env := newActionTestEnvWithLogger(t, nil, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		return actionResult{Number: 5}, actionDone, nil
	})
	id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
	env.act.logPendingActions("main", []int64{id})
	env.waitIdle(t)
	if row := env.loadAction(t, id); row.Status != string(actionDone) {
		t.Fatalf("status = %q, want done", row.Status)
	}
	if !strings.Contains(logs.String(), "train pending actions enqueued") {
		t.Errorf("logs = %q, want pending action debug log", logs.String())
	}
}

type actionTestLogBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *actionTestLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *actionTestLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestActionExecutorStopAndAfterStopBehavior(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{Number: 8}, actionDone, nil
	})
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 0 {
		t.Fatalf("handler calls before seed = %d, want 0", calls.Load())
	}
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if _, err := env.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "h"}); !errors.Is(err, errServiceStopping) {
		t.Fatalf("Enqueue after Stop error = %v, want errServiceStopping", err)
	}
	var count int64
	if err := env.db.Table("train_actions").Where("repo = ?", env.repo).Count(&count).Error; err != nil {
		t.Fatalf("count actions: %v", err)
	}
	if count != 0 {
		t.Fatalf("actions written after Stop = %d, want 0", count)
	}
	env.act.Kick()
	env.act.mu.Lock()
	started := env.act.workerStarted
	env.act.mu.Unlock()
	if started {
		t.Fatal("Kick after Stop started worker")
	}
	seededID := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
	if err := env.act.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle while stopped: %v", err)
	}
	if row := env.loadAction(t, seededID); row.Status != string(actionPending) {
		t.Fatalf("row processed while stopped: status=%q", row.Status)
	}
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	row := env.loadAction(t, seededID)
	if row.Status != string(actionDone) {
		t.Fatalf("status after restart = %q, want done", row.Status)
	}
	if calls.Load() != 1 {
		t.Errorf("handler calls = %d, want 1", calls.Load())
	}
	if _, err := env.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "h"}); err != nil {
		t.Fatalf("Enqueue after restart: %v", err)
	}
}

func TestActionExecutorStopWhileWorking(t *testing.T) {
	t.Run("handler observes cancellation", func(t *testing.T) {
		env := newActionTestEnv(t)
		started := make(chan struct{})
		var once sync.Once
		var calls atomic.Int64
		var fail atomic.Bool
		fail.Store(true)
		env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			calls.Add(1)
			if fail.Load() {
				once.Do(func() { close(started) })
				<-ctx.Done()
				return actionResult{}, actionFailed, ctx.Err()
			}
			return actionResult{Number: 5}, actionDone, nil
		})
		id := env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
		if err := env.act.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.act.Kick()
		actionTestWait(t, started, "handler start")
		stopCtx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		if err := env.act.Stop(stopCtx); err != nil {
			t.Fatalf("Stop while working: %v", err)
		}
		if row := env.loadAction(t, id); row.Status != string(actionPending) {
			t.Fatalf("status after canceled work = %q, want pending", row.Status)
		}
		fail.Store(false)
		env.clk.Advance(time.Second)
		if err := env.act.Start(context.Background()); err != nil {
			t.Fatalf("restart Start: %v", err)
		}
		env.act.Kick()
		env.waitIdle(t)
		if calls.Load() != 2 {
			t.Fatalf("handler calls = %d, want 2", calls.Load())
		}
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
	})

	t.Run("stop honors context deadline for blocking handler", func(t *testing.T) {
		env := newActionTestEnv(t)
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		env.act.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
			once.Do(func() { close(started) })
			<-release
			return actionResult{}, actionDone, nil
		})
		env.seedAction(t, actionRow{Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"h"}`})
		if err := env.act.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.act.Kick()
		actionTestWait(t, started, "blocking handler start")
		stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		if err := env.act.Stop(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Stop with blocked handler = %v, want context deadline exceeded", err)
		}
		close(release)
		stopCtx2, cancel2 := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel2()
		if err := env.act.Stop(stopCtx2); err != nil {
			t.Fatalf("second Stop after releasing handler: %v", err)
		}
	})
}

func TestActionQueueTwoServicesProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	clk := newActionTestClock()
	svcA := newActionTestService(t, db, actionTestProject(1, "acme/a"), clk, nil, nil)
	svcB := newActionTestService(t, db, actionTestProject(2, "acme/b"), clk, nil, nil)
	actA := newActionExecutor(svcA)
	actB := newActionExecutor(svcB)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		_ = actA.Stop(ctx)
		_ = actB.Stop(ctx)
	})
	if svcA.failureActionExecutor() != actionRuntime(actA) || svcB.failureActionExecutor() != actionRuntime(actB) {
		t.Fatalf("executors not attached to services: A=%v B=%v", svcA.failureActionExecutor(), svcB.failureActionExecutor())
	}

	var callsA, callsB atomic.Int64
	actA.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		callsA.Add(1)
		if a.Repo != svcA.repoKey() {
			t.Errorf("executor A received row repo %q, want %q", a.Repo, svcA.repoKey())
		}
		return actionResult{Number: 1}, actionDone, nil
	})
	actB.Register(actionKindCreateCheckRequest, func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error) {
		callsB.Add(1)
		if a.Repo != svcB.repoKey() {
			t.Errorf("executor B received row repo %q, want %q", a.Repo, svcB.repoKey())
		}
		return actionResult{Number: 2}, actionDone, nil
	})
	idA, err := actA.Enqueue(context.Background(), db, svcA.repoKey(), actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "a"})
	if err != nil {
		t.Fatalf("enqueue A: %v", err)
	}
	idB, err := actB.Enqueue(context.Background(), db, svcB.repoKey(), actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "b"})
	if err != nil {
		t.Fatalf("enqueue B: %v", err)
	}
	landRowID, err := svcA.store.insertAction(db, actionRow{Repo: svcA.repoKey(), Target: "main", Kind: actionKindLand, Intent: `{"head":"land"}`, Status: string(actionPending), Created: actionTestBaseTime})
	if err != nil {
		t.Fatalf("seed land A: %v", err)
	}

	if err = actA.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("reconcile A: %v", err)
	}
	load := func(id int64) actionRow {
		var row actionRow
		if loadErr := db.Table("train_actions").Where("id = ?", id).Take(&row).Error; loadErr != nil {
			t.Fatalf("load action %d: %v", id, loadErr)
		}
		return row
	}
	if row := load(idA); row.Status != string(actionDone) {
		t.Fatalf("A row status = %q, want done", row.Status)
	}
	if row := load(idB); row.Status != string(actionPending) {
		t.Fatalf("B row status after reconcile A = %q, want pending", row.Status)
	}
	if row := load(landRowID); row.Status != string(actionPending) {
		t.Fatalf("A land row status = %q, want pending", row.Status)
	}
	if callsA.Load() != 1 || callsB.Load() != 0 {
		t.Fatalf("handler calls A=%d B=%d, want 1 and 0", callsA.Load(), callsB.Load())
	}

	if err = actB.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("reconcile B: %v", err)
	}
	if row := load(idB); row.Status != string(actionDone) {
		t.Fatalf("B row status = %q, want done", row.Status)
	}
	if callsA.Load() != 1 || callsB.Load() != 1 {
		t.Fatalf("handler calls A=%d B=%d, want 1 and 1", callsA.Load(), callsB.Load())
	}

	pendingB, err := svcB.store.insertAction(db, actionRow{Repo: svcB.repoKey(), Target: "main", Kind: actionKindCreateCheckRequest, Intent: `{"head":"b2"}`, Status: string(actionPending), Created: actionTestBaseTime.Add(time.Second)})
	if err != nil {
		t.Fatalf("seed pending B: %v", err)
	}
	if err = actA.writePendingResult(context.Background(), pendingB, actionResult{Number: 42}); err != nil {
		t.Fatalf("writePendingResult cross project: %v", err)
	}
	if row := load(pendingB); row.Result != "" {
		t.Fatalf("cross-project writePendingResult changed B row result to %q", row.Result)
	}
	if _, enqErr := actA.Enqueue(context.Background(), db, svcB.repoKey(), actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "x"}); enqErr == nil {
		t.Error("executor A enqueued into project B repo, want error")
	}
	if err = actB.Start(context.Background()); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	actB.Kick()
	waitIdle := func(act *actionExecutor) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		if err := act.WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
	}
	waitIdle(actB)
	if row := load(pendingB); row.Status != string(actionDone) {
		t.Fatalf("B pending row status = %q, want done", row.Status)
	}
	if callsA.Load() != 1 || callsB.Load() != 2 {
		t.Fatalf("handler calls A=%d B=%d, want 1 and 2", callsA.Load(), callsB.Load())
	}
}

func TestActionExecutorGuards(t *testing.T) {
	var nilExec *actionExecutor
	if _, err := nilExec.Enqueue(context.Background(), nil, "", actionIntent{Kind: actionKindLand}); err == nil {
		t.Error("nil Enqueue = nil, want error")
	}
	if err := nilExec.Start(context.Background()); err == nil {
		t.Error("nil Start = nil, want error")
	}
	if err := nilExec.Stop(context.Background()); err != nil {
		t.Errorf("nil Stop = %v, want nil", err)
	}
	if err := nilExec.WaitIdle(context.Background()); err != nil {
		t.Errorf("nil WaitIdle = %v, want nil", err)
	}
	if err := nilExec.ReconcilePending(context.Background()); err == nil {
		t.Error("nil ReconcilePending = nil, want error")
	}
	if err := nilExec.writePendingResult(context.Background(), 1, actionResult{}); err != nil {
		t.Errorf("nil writePendingResult = %v, want nil", err)
	}
	nilExec.Register(actionKindLand, nil)
	nilExec.Kick()
	nilExec.logPendingActions("main", []int64{1})

	empty := &actionExecutor{}
	if _, err := empty.Enqueue(context.Background(), nil, "project:1", actionIntent{Kind: actionKindLand}); err == nil {
		t.Error("unconfigured Enqueue = nil, want error")
	}
	if err := empty.ReconcilePending(context.Background()); err == nil {
		t.Error("unconfigured ReconcilePending = nil, want error")
	}
	if _, err := empty.listPendingActions(context.Background()); err == nil {
		t.Error("unconfigured listPendingActions = nil, want error")
	}
}
