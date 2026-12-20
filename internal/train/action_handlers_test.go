package train

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type actionHandlerGitHub struct {
	github.Client

	mu          sync.Mutex
	branches    map[string]string
	runs        map[int64]github.WorkflowRun
	closeFn     func(context.Context, int) error
	deleteFn    func(context.Context, string) error
	headFn      func(context.Context, string) (string, error)
	cancelFn    func(context.Context, int64) error
	runFn       func(context.Context, int64) (github.WorkflowRun, error)
	closedCalls []int
	deleteCalls []string
	headReads   []string
	cancelCalls []int64
	runReads    []int64
}

func newActionHandlerGitHub() *actionHandlerGitHub {
	return &actionHandlerGitHub{
		branches: make(map[string]string),
		runs:     make(map[int64]github.WorkflowRun),
	}
}

func (g *actionHandlerGitHub) setBranch(branch, head string) {
	g.mu.Lock()
	g.branches[branch] = head
	g.mu.Unlock()
}

func (g *actionHandlerGitHub) setRun(run github.WorkflowRun) {
	g.mu.Lock()
	g.runs[run.ID] = run
	g.mu.Unlock()
}

func (g *actionHandlerGitHub) setCloseFn(fn func(context.Context, int) error) {
	g.mu.Lock()
	g.closeFn = fn
	g.mu.Unlock()
}

func (g *actionHandlerGitHub) setDeleteFn(fn func(context.Context, string) error) {
	g.mu.Lock()
	g.deleteFn = fn
	g.mu.Unlock()
}

func (g *actionHandlerGitHub) setCancelFn(fn func(context.Context, int64) error) {
	g.mu.Lock()
	g.cancelFn = fn
	g.mu.Unlock()
}

func (g *actionHandlerGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	g.headReads = append(g.headReads, branch)
	fn := g.headFn
	head, ok := g.branches[branch]
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, branch)
	}
	if ok {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Status: 404, Message: "branch not found"}
}

func (g *actionHandlerGitHub) CloseCheckRequest(ctx context.Context, number int) error {
	g.mu.Lock()
	g.closedCalls = append(g.closedCalls, number)
	fn := g.closeFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, number)
	}
	return nil
}

func (g *actionHandlerGitHub) DeleteBranch(ctx context.Context, branch string) error {
	g.mu.Lock()
	g.deleteCalls = append(g.deleteCalls, branch)
	fn := g.deleteFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, branch)
	}
	g.mu.Lock()
	delete(g.branches, branch)
	g.mu.Unlock()
	return nil
}

func (g *actionHandlerGitHub) WorkflowRun(ctx context.Context, runID int64) (github.WorkflowRun, error) {
	g.mu.Lock()
	g.runReads = append(g.runReads, runID)
	fn := g.runFn
	run, ok := g.runs[runID]
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, runID)
	}
	if ok {
		return run, nil
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"}
}

func (g *actionHandlerGitHub) CancelRun(ctx context.Context, runID int64) error {
	g.mu.Lock()
	g.cancelCalls = append(g.cancelCalls, runID)
	fn := g.cancelFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, runID)
	}
	return nil
}

func (g *actionHandlerGitHub) closed() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int(nil), g.closedCalls...)
}

func (g *actionHandlerGitHub) deleted() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.deleteCalls...)
}

func (g *actionHandlerGitHub) heads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.headReads...)
}

func (g *actionHandlerGitHub) cancelled() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.cancelCalls...)
}

func (g *actionHandlerGitHub) runsRead() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.runReads...)
}

type actionHandlerFactory struct {
	mu      sync.Mutex
	views   map[string]github.Client
	targets []string
}

func (f *actionHandlerFactory) View(target string) github.Client {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.targets = append(f.targets, target)
	if f.views == nil {
		return nil
	}
	return f.views[target]
}

func (f *actionHandlerFactory) viewsCalled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.targets...)
}

type actionHandlerBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *actionHandlerBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *actionHandlerBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

type actionHandlerEnv struct {
	svc     *Service
	act     *actionExecutor
	db      *gorm.DB
	repo    string
	clk     *actionTestClock
	factory github.Factory
}

func newActionHandlerEnv(t *testing.T, gh github.Client, factory github.Factory, logger *slog.Logger) *actionHandlerEnv {
	t.Helper()
	return newActionHandlerEnvOnDB(t, newStoreTestDB(t), actionTestProject(7, "acme/app"), newActionTestClock(), gh, factory, logger)
}

func newActionHandlerEnvOnDB(t *testing.T, db *gorm.DB, project external.Project, clk *actionTestClock, gh github.Client, factory github.Factory, logger *slog.Logger) *actionHandlerEnv {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	if clk == nil {
		clk = newActionTestClock()
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svc, err := New(Options{
		Project:       project,
		Config:        actionTestConfig(),
		DB:            db,
		Logger:        logger,
		Clock:         clk,
		GitHub:        gh,
		GitHubFactory: factory,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	act := newActionExecutor(svc)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
		defer cancel()
		_ = act.Stop(ctx)
		_ = svc.Stop(context.Background())
		svc.mu.Lock()
		workCancel := svc.workCancel
		svc.mu.Unlock()
		if workCancel != nil {
			workCancel()
		}
	})
	return &actionHandlerEnv{
		svc:     svc,
		act:     act,
		db:      db,
		repo:    svc.repoKey(),
		clk:     clk,
		factory: factory,
	}
}

func (e *actionHandlerEnv) seedAction(t *testing.T, row actionRow) int64 {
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

func (e *actionHandlerEnv) enqueue(t *testing.T, intent actionIntent) int64 {
	t.Helper()
	id, err := e.act.Enqueue(context.Background(), e.db, e.repo, intent)
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", intent.Kind, err)
	}
	return id
}

func (e *actionHandlerEnv) loadAction(t *testing.T, id int64) actionRow {
	t.Helper()
	var row actionRow
	if err := e.db.Table("train_actions").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading action %d: %v", id, err)
	}
	row.Created = utcTime(row.Created)
	row.Finished = utcTimePtr(row.Finished)
	return row
}

func (e *actionHandlerEnv) waitIdle(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTestHang)
	defer cancel()
	if err := e.act.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

func (e *actionHandlerEnv) advanceToIdle(t *testing.T, d time.Duration) {
	t.Helper()
	e.clk.Advance(d)
	e.waitIdle(t)
}

func actionHandlerSeedTarget(t *testing.T, svc *Service, db *gorm.DB, repo, target string) {
	t.Helper()
	if err := svc.store.createTarget(db, targetRow{Repo: repo, Target: target, Updated: actionTestBaseTime}); err != nil {
		t.Fatalf("createTarget(%s/%s): %v", repo, target, err)
	}
}

func actionHandlerSeedSegment(t *testing.T, svc *Service, db *gorm.DB, seg segmentRow) segmentRow {
	t.Helper()
	if seg.Repo == "" {
		seg.Repo = "project:7"
	}
	if seg.Target == "" {
		seg.Target = "main"
	}
	if seg.Kind == "" {
		seg.Kind = "segment"
	}
	if seg.State == "" {
		seg.State = "checking"
	}
	if seg.AcceptedAt.IsZero() {
		seg.AcceptedAt = actionTestBaseTime
	}
	if err := svc.store.insertSegment(db, &seg); err != nil {
		t.Fatalf("insertSegment(%s): %v", seg.Branch, err)
	}
	return seg
}

func TestDefaultActionHandlersRegistered(t *testing.T) {
	env := newActionHandlerEnv(t, newActionHandlerGitHub(), nil, nil)
	for _, kind := range []string{actionKindCloseCheckRequest, actionKindDeleteBranch, actionKindCancelRun} {
		handler, custom := env.act.handlerFor(kind)
		if handler == nil {
			t.Errorf("default handler for %s is nil", kind)
		}
		if custom {
			t.Errorf("handler for %s reported as custom, want default", kind)
		}
	}
	if handler, custom := env.act.handlerFor(actionKindCreateCheckRequest); handler != nil || custom {
		t.Errorf("create_check_request handler = %v custom=%v, want none", handler != nil, custom)
	}

	sentinel := func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
		return actionResult{Number: 123}, actionDone, nil
	}
	env.act.mu.Lock()
	env.act.defaults[actionKindCancelRun] = sentinel
	env.act.mu.Unlock()
	env.act.registerDefaultHandlers()
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	env.act.registerDefaultHandlers()
	handler, custom := env.act.handlerFor(actionKindCancelRun)
	if handler == nil || custom {
		t.Fatalf("cancel handler = %v custom=%v, want existing default", handler != nil, custom)
	}
	res, out, err := handler(context.Background(), nil, actionRow{Kind: actionKindCancelRun})
	if err != nil || out != actionDone || res.Number != 123 {
		t.Fatalf("sentinel handler = (%+v, %q, %v), want number 123 done nil", res, out, err)
	}
}

func TestActionHandlerOverridesAndFallback(t *testing.T) {
	gh := newActionHandlerGitHub()
	env := newActionHandlerEnv(t, gh, nil, nil)
	var customCalls atomic.Int64
	env.act.Register(actionKindCloseCheckRequest, func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
		customCalls.Add(1)
		return actionResult{URL: "https://example.test/custom"}, actionDone, nil
	})
	first := env.enqueue(t, actionIntent{
		Kind: actionKindCloseCheckRequest, Target: "main", Number: 42, Branch: "segment/a", Head: "head42",
	})
	env.act.Kick()
	env.waitIdle(t)
	if customCalls.Load() != 1 {
		t.Fatalf("custom handler calls = %d, want 1", customCalls.Load())
	}
	if closed := gh.closed(); len(closed) != 0 {
		t.Fatalf("default close handler called %v, want none", closed)
	}
	row := env.loadAction(t, first)
	if row.Status != string(actionDone) {
		t.Fatalf("first close status = %q, want done", row.Status)
	}
	res := actionTestResult(t, row)
	if res.Number != 42 || res.HeadSHA != "head42" || res.URL != "https://example.test/custom" {
		t.Fatalf("first close result = %+v", res)
	}

	env.act.Register(actionKindCloseCheckRequest, nil)
	second := env.enqueue(t, actionIntent{
		Kind: actionKindCloseCheckRequest, Target: "main", Number: 43, Branch: "segment/b", Head: "head43",
	})
	env.act.Kick()
	env.waitIdle(t)
	if customCalls.Load() != 1 {
		t.Fatalf("custom handler calls after unregister = %d, want 1", customCalls.Load())
	}
	if closed := gh.closed(); len(closed) != 1 || closed[0] != 43 {
		t.Fatalf("default close calls = %v, want [43]", closed)
	}
	row = env.loadAction(t, second)
	if row.Status != string(actionDone) {
		t.Fatalf("second close status = %q, want done", row.Status)
	}
	if res = actionTestResult(t, row); res.Number != 43 || res.HeadSHA != "head43" {
		t.Fatalf("second close result = %+v, want number 43 head head43", res)
	}
}

func TestCloseCheckRequestDefaultHandler(t *testing.T) {
	t.Run("reconcile success fills done result", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindCloseCheckRequest,
			Intent: `{"number":42,"branch":"segment/a","head":"head42"}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if closed := gh.closed(); len(closed) != 1 || closed[0] != 42 {
			t.Fatalf("CloseCheckRequest calls = %v, want [42]", closed)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) || row.Finished == nil {
			t.Fatalf("status=%q finished=%v, want done with finished time", row.Status, row.Finished)
		}
		if res := actionTestResult(t, row); res.Number != 42 || res.HeadSHA != "head42" {
			t.Fatalf("result = %+v, want number 42 head head42", res)
		}
	})

	t.Run("not found completes", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setCloseFn(func(context.Context, int) error {
			return &github.Error{Kind: github.NotFound, Status: 404, Message: "pull request not found"}
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{
			Kind: actionKindCloseCheckRequest, Target: "main", Number: 51, Branch: "segment/b", Head: "head51",
		})
		env.act.Kick()
		env.waitIdle(t)
		if closed := gh.closed(); len(closed) != 1 || closed[0] != 51 {
			t.Fatalf("CloseCheckRequest calls = %v, want [51]", closed)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("not-found close status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.Number != 51 || res.HeadSHA != "head51" {
			t.Fatalf("result = %+v, want number 51 head head51", res)
		}
	})

	t.Run("second close is idempotent", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		var calls atomic.Int64
		gh.setCloseFn(func(context.Context, int) error {
			if calls.Add(1) > 1 {
				return &github.Error{Kind: github.NotFound, Status: 404, Message: "pull request not found"}
			}
			return nil
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		first := env.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 61, Head: "head61"})
		env.act.Kick()
		env.waitIdle(t)
		second := env.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 61, Head: "head61"})
		env.act.Kick()
		env.waitIdle(t)
		for _, id := range []int64{first, second} {
			row := env.loadAction(t, id)
			if row.Status != string(actionDone) || row.Finished == nil {
				t.Errorf("action %d status=%q finished=%v, want done", id, row.Status, row.Finished)
			}
		}
		if closed := gh.closed(); len(closed) != 2 || closed[0] != 61 || closed[1] != 61 {
			t.Fatalf("CloseCheckRequest calls = %v, want [61 61]", closed)
		}
	})
}

func TestCloseCheckRequestDefaultHandlerSkipsActiveClaim(t *testing.T) {
	cases := []struct {
		name         string
		activeTarget string
		activeBranch string
		activeHead   string
		activePR     *int
		activeRepo   string
		closeBranch  string
		closeHead    string
		wantClosed   bool
	}{
		{
			name: "check pr claimed", activeTarget: "main", activeBranch: "train/main/reused",
			activeHead: "head-reused", activePR: actionHandlerIntPtr(77),
			closeBranch: "train/main/old", closeHead: "head-old",
		},
		{
			name: "same branch and head", activeTarget: "main", activeBranch: "train/main/old",
			activeHead: "head-old", closeBranch: "train/main/old", closeHead: "head-old",
		},
		{
			name: "claim on another target does not suppress", activeTarget: "other", activeBranch: "train/other/reused",
			activeHead: "head-reused", activePR: actionHandlerIntPtr(77),
			closeBranch: "train/main/old", closeHead: "head-old", wantClosed: true,
		},
		{
			name: "claim in another project does not suppress", activeTarget: "main", activeRepo: "project:99",
			activeBranch: "train/main/reused", activeHead: "head-reused", activePR: actionHandlerIntPtr(77),
			closeBranch: "train/main/old", closeHead: "head-old", wantClosed: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gh := newActionHandlerGitHub()
			env := newActionHandlerEnv(t, gh, nil, nil)
			activeRepo := tc.activeRepo
			if activeRepo == "" {
				activeRepo = env.repo
			}
			if tc.activeTarget == "" {
				tc.activeTarget = "main"
			}
			actionHandlerSeedTarget(t, env.svc, env.db, activeRepo, tc.activeTarget)
			actionHandlerSeedSegment(t, env.svc, env.db, segmentRow{
				Repo: activeRepo, Target: tc.activeTarget, Branch: tc.activeBranch,
				Head: tc.activeHead, State: "checking", CheckPR: tc.activePR,
			})
			id, err := env.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{
				Kind: actionKindCloseCheckRequest, Target: "main", Number: 77,
				Branch: tc.closeBranch, Head: tc.closeHead,
			})
			if err != nil {
				t.Fatalf("Enqueue close action: %v", err)
			}
			env.act.Kick()
			env.waitIdle(t)
			closed := gh.closed()
			if tc.wantClosed {
				if len(closed) != 1 || closed[0] != 77 {
					t.Fatalf("CloseCheckRequest calls = %v, want [77]", closed)
				}
			} else if len(closed) != 0 {
				t.Fatalf("CloseCheckRequest calls = %v, want none", closed)
			}
			row := env.loadAction(t, id)
			if row.Status != string(actionDone) {
				t.Fatalf("close action status = %q, want done", row.Status)
			}
			if res := actionTestResult(t, row); res.Number != 77 || res.HeadSHA != tc.closeHead {
				t.Fatalf("close result = %+v, want number 77 head %q", res, tc.closeHead)
			}
		})
	}
}

func actionHandlerIntPtr(v int) *int { return &v }

func TestDeleteBranchDefaultHandler(t *testing.T) {
	t.Run("deletes matching head", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setBranch("segment/live", "head-live")
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{
			Kind: actionKindDeleteBranch, Target: "main", Branch: "segment/live", Head: "head-live",
		})
		env.act.Kick()
		env.waitIdle(t)
		if reads := gh.heads(); len(reads) != 1 || reads[0] != "segment/live" {
			t.Fatalf("BranchHead calls = %v, want [segment/live]", reads)
		}
		if deleted := gh.deleted(); len(deleted) != 1 || deleted[0] != "segment/live" {
			t.Fatalf("DeleteBranch calls = %v, want [segment/live]", deleted)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) || row.Finished == nil {
			t.Fatalf("status=%q finished=%v, want done", row.Status, row.Finished)
		}
	})

	t.Run("missing branch completes without delete", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{
			Kind: actionKindDeleteBranch, Target: "main", Branch: "segment/gone", Head: "head-gone",
		})
		env.act.Kick()
		env.waitIdle(t)
		if deleted := gh.deleted(); len(deleted) != 0 {
			t.Fatalf("DeleteBranch calls = %v, want none", deleted)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("missing branch status = %q, want done", row.Status)
		}
	})

	t.Run("delete not found completes idempotently", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setBranch("segment/gone", "head-gone")
		gh.setDeleteFn(func(context.Context, string) error {
			return &github.Error{Kind: github.NotFound, Status: 404, Message: "ref not found"}
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{
			Kind: actionKindDeleteBranch, Target: "main", Branch: "segment/gone", Head: "head-gone",
		})
		env.act.Kick()
		env.waitIdle(t)
		if deleted := gh.deleted(); len(deleted) != 1 || deleted[0] != "segment/gone" {
			t.Fatalf("DeleteBranch calls = %v, want [segment/gone]", deleted)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("delete 404 status = %q, want done", row.Status)
		}
	})

	t.Run("missing branch intent fails", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindDeleteBranch,
			Intent: `{"segment_id":999}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if deleted := gh.deleted(); len(deleted) != 0 {
			t.Fatalf("DeleteBranch calls = %v, want none", deleted)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) {
			t.Fatalf("missing branch status = %q, want failed", row.Status)
		}
		res := actionTestResult(t, row)
		if res.ErrorKind != "invalid-request" || !strings.Contains(res.Error, "delete_branch intent is missing branch") {
			t.Fatalf("result = %+v, want invalid-request missing branch", res)
		}
	})

	t.Run("segment lookup resolves branch and target", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setBranch("segment/by-id", "head-id")
		env := newActionHandlerEnv(t, gh, nil, nil)
		actionHandlerSeedTarget(t, env.svc, env.db, env.repo, "main")
		seg := actionHandlerSeedSegment(t, env.svc, env.db, segmentRow{
			Repo: env.repo, Target: "main", Branch: "segment/by-id", Head: "head-id", State: "voided",
		})
		id := env.seedAction(t, actionRow{
			Target: "",
			Kind:   actionKindDeleteBranch,
			Intent: `{"segment_id":` + jsonInt64(seg.ID) + `}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if deleted := gh.deleted(); len(deleted) != 1 || deleted[0] != "segment/by-id" {
			t.Fatalf("DeleteBranch calls = %v, want [segment/by-id]", deleted)
		}
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
	})

	t.Run("segment in another project is not used", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		actionHandlerSeedTarget(t, env.svc, env.db, "project:99", "main")
		seg := actionHandlerSeedSegment(t, env.svc, env.db, segmentRow{
			Repo: "project:99", Target: "main", Branch: "segment/other", Head: "head-other", State: "voided",
		})
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindDeleteBranch,
			Intent: `{"segment_id":` + jsonInt64(seg.ID) + `}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if deleted := gh.deleted(); len(deleted) != 0 {
			t.Fatalf("DeleteBranch calls = %v, want none", deleted)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) {
			t.Fatalf("status = %q, want failed", row.Status)
		}
		if res := actionTestResult(t, row); res.ErrorKind != "invalid-request" {
			t.Fatalf("result = %+v, want invalid-request", res)
		}
	})
}

func TestDeleteBranchDefaultHandlerChangedHead(t *testing.T) {
	gh := newActionHandlerGitHub()
	gh.setBranch("segment/live", "new-head")
	logs := &actionHandlerBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	env := newActionHandlerEnv(t, gh, nil, logger)
	id := env.enqueue(t, actionIntent{
		Kind: actionKindDeleteBranch, Target: "main", Branch: "segment/live", Head: "old-head",
	})
	env.act.Kick()
	env.waitIdle(t)
	if deleted := gh.deleted(); len(deleted) != 0 {
		t.Fatalf("DeleteBranch calls = %v, want none", deleted)
	}
	if reads := gh.heads(); len(reads) != 1 || reads[0] != "segment/live" {
		t.Fatalf("BranchHead calls = %v, want [segment/live]", reads)
	}
	if row := env.loadAction(t, id); row.Status != string(actionDone) {
		t.Fatalf("status = %q, want done", row.Status)
	}
	if !strings.Contains(logs.String(), "delete_branch skipped") {
		t.Errorf("logs = %q, want delete_branch skipped entry", logs.String())
	}
}

func TestCancelRunDefaultHandler(t *testing.T) {
	t.Run("worker cancels active run", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{
			Kind: actionKindCancelRun, Target: "main", RunID: 77, SegmentID: 9,
		})
		env.act.Kick()
		env.waitIdle(t)
		if cancelled := gh.cancelled(); len(cancelled) != 1 || cancelled[0] != 77 {
			t.Fatalf("CancelRun calls = %v, want [77]", cancelled)
		}
		if reads := gh.runsRead(); len(reads) != 0 {
			t.Fatalf("WorkflowRun reads = %v, want none on worker path", reads)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 77 {
			t.Fatalf("result = %+v, want run_id 77", res)
		}
	})

	t.Run("reconcile cancels active run", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setRun(github.WorkflowRun{ID: 78, Status: "in_progress", RunAttempt: 1})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindCancelRun,
			Intent: `{"run_id":78,"segment_id":9}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if cancelled := gh.cancelled(); len(cancelled) != 1 || cancelled[0] != 78 {
			t.Fatalf("CancelRun calls = %v, want [78]", cancelled)
		}
		if reads := gh.runsRead(); len(reads) != 1 || reads[0] != 78 {
			t.Fatalf("WorkflowRun reads = %v, want [78]", reads)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 78 {
			t.Fatalf("result = %+v, want run_id 78", res)
		}
	})

	t.Run("reconcile completed run skips handler", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setRun(github.WorkflowRun{ID: 81, Status: "completed", Conclusion: "cancelled", RunAttempt: 1})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindCancelRun,
			Intent: `{"run_id":81,"segment_id":9}`,
		})
		if err := env.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending: %v", err)
		}
		if cancelled := gh.cancelled(); len(cancelled) != 0 {
			t.Fatalf("CancelRun calls = %v, want none", cancelled)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionDone) {
			t.Fatalf("status = %q, want done", row.Status)
		}
		if res := actionTestResult(t, row); res.RunID != 81 {
			t.Fatalf("result = %+v, want run_id 81", res)
		}
	})

	t.Run("not found and conflict complete", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setCancelFn(func(_ context.Context, runID int64) error {
			switch runID {
			case 79:
				return &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"}
			case 80:
				return &github.Error{Kind: github.Conflict, Status: 409, Message: "run already completed"}
			}
			return nil
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		notFound := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 79, SegmentID: 9})
		conflict := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 80, SegmentID: 9})
		env.act.Kick()
		env.waitIdle(t)
		for _, tc := range []struct {
			name string
			id   int64
			run  int64
		}{
			{name: "not found", id: notFound, run: 79},
			{name: "conflict", id: conflict, run: 80},
		} {
			row := env.loadAction(t, tc.id)
			if row.Status != string(actionDone) {
				t.Errorf("%s status = %q, want done", tc.name, row.Status)
			}
			if res := actionTestResult(t, row); res.RunID != tc.run {
				t.Errorf("%s result = %+v, want run_id %d", tc.name, res, tc.run)
			}
		}
		if cancelled := gh.cancelled(); len(cancelled) != 2 || cancelled[0] != 79 || cancelled[1] != 80 {
			t.Fatalf("CancelRun calls = %v, want [79 80]", cancelled)
		}
	})

	t.Run("missing run id fails", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.seedAction(t, actionRow{
			Target: "main",
			Kind:   actionKindCancelRun,
			Intent: `{"segment_id":9}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if cancelled := gh.cancelled(); len(cancelled) != 0 {
			t.Fatalf("CancelRun calls = %v, want none", cancelled)
		}
		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) {
			t.Fatalf("status = %q, want failed", row.Status)
		}
		res := actionTestResult(t, row)
		if res.ErrorKind != "invalid-request" || !strings.Contains(res.Error, "cancel_run intent is missing run_id") {
			t.Fatalf("result = %+v, want invalid-request missing run_id", res)
		}
	})
}

func TestActionHandlerErrorsAndRetry(t *testing.T) {
	t.Run("close check auth is terminal", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setCloseFn(func(context.Context, int) error {
			return &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"}
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 42})
		env.act.Kick()
		env.waitIdle(t)
		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) || row.Finished == nil {
			t.Fatalf("status=%q finished=%v, want failed", row.Status, row.Finished)
		}
		if res := actionTestResult(t, row); res.ErrorKind != "auth-error" || res.Error == "" {
			t.Fatalf("result = %+v, want auth-error", res)
		}
		env.advanceToIdle(t, time.Hour)
		if closed := gh.closed(); len(closed) != 1 {
			t.Fatalf("auth failure retried, calls = %v", closed)
		}
	})

	t.Run("close check transient retries", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		var calls atomic.Int64
		gh.setCloseFn(func(context.Context, int) error {
			if calls.Add(1) == 1 {
				return &github.Error{Kind: github.GitHub, Status: 502, Message: "upstream down"}
			}
			return nil
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 43})
		env.act.Kick()
		env.waitIdle(t)
		row := env.loadAction(t, id)
		if row.Status != string(actionPending) || row.Finished != nil || row.Result != "" {
			t.Fatalf("row after transient failure status=%q finished=%v result=%q, want pending untouched", row.Status, row.Finished, row.Result)
		}
		env.advanceToIdle(t, time.Second)
		if row = env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
		if closed := gh.closed(); len(closed) != 2 || closed[0] != 43 || closed[1] != 43 {
			t.Fatalf("CloseCheckRequest calls = %v, want [43 43]", closed)
		}
	})

	t.Run("delete branch transient retries", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		var calls atomic.Int64
		gh.setDeleteFn(func(context.Context, string) error {
			if calls.Add(1) == 1 {
				return &github.Error{Kind: github.GitHub, Status: 502, Message: "upstream down"}
			}
			return nil
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{Kind: actionKindDeleteBranch, Target: "main", Branch: "segment/retry"})
		env.act.Kick()
		env.waitIdle(t)
		if row := env.loadAction(t, id); row.Status != string(actionPending) {
			t.Fatalf("status after transient failure = %q, want pending", row.Status)
		}
		env.advanceToIdle(t, time.Second)
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
		if deleted := gh.deleted(); len(deleted) != 2 || deleted[0] != "segment/retry" || deleted[1] != "segment/retry" {
			t.Fatalf("DeleteBranch calls = %v, want [segment/retry segment/retry]", deleted)
		}
	})

	t.Run("cancel run transient retries", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		var calls atomic.Int64
		gh.setCancelFn(func(context.Context, int64) error {
			if calls.Add(1) == 1 {
				return &github.Error{Kind: github.GitHub, Status: 502, Message: "upstream down"}
			}
			return nil
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 91, SegmentID: 9})
		env.act.Kick()
		env.waitIdle(t)
		if row := env.loadAction(t, id); row.Status != string(actionPending) {
			t.Fatalf("status after transient failure = %q, want pending", row.Status)
		}
		env.advanceToIdle(t, time.Second)
		if row := env.loadAction(t, id); row.Status != string(actionDone) {
			t.Fatalf("status after retry = %q, want done", row.Status)
		}
		if cancelled := gh.cancelled(); len(cancelled) != 2 || cancelled[0] != 91 || cancelled[1] != 91 {
			t.Fatalf("CancelRun calls = %v, want [91 91]", cancelled)
		}
	})

	t.Run("cancel run auth is terminal", func(t *testing.T) {
		gh := newActionHandlerGitHub()
		gh.setCancelFn(func(context.Context, int64) error {
			return &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"}
		})
		env := newActionHandlerEnv(t, gh, nil, nil)
		id := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 92, SegmentID: 9})
		env.act.Kick()
		env.waitIdle(t)
		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) {
			t.Fatalf("status = %q, want failed", row.Status)
		}
		if res := actionTestResult(t, row); res.ErrorKind != "auth-error" {
			t.Fatalf("result = %+v, want auth-error", res)
		}
		env.advanceToIdle(t, time.Hour)
		if cancelled := gh.cancelled(); len(cancelled) != 1 {
			t.Fatalf("auth failure retried, calls = %v", cancelled)
		}
	})
}

func TestActionHandlerStoppingSuppressesCall(t *testing.T) {
	gh := newActionHandlerGitHub()
	env := newActionHandlerEnv(t, gh, nil, nil)
	id := env.seedAction(t, actionRow{
		Target: "main",
		Kind:   actionKindCancelRun,
		Intent: `{"run_id":77}`,
	})
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	if _, err := env.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{
		Kind: actionKindCancelRun, Target: "main", RunID: 78,
	}); !errors.Is(err, errServiceStopping) {
		t.Fatalf("Enqueue after Stop error = %v, want errServiceStopping", err)
	}

	direct := []struct {
		name string
		row  actionRow
		call func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error)
	}{
		{name: "close", row: actionRow{Kind: actionKindCloseCheckRequest, Target: "main", Intent: `{"number":1}`}, call: env.act.defaultCloseCheckRequest},
		{name: "delete", row: actionRow{Kind: actionKindDeleteBranch, Target: "main", Intent: `{"branch":"segment/x"}`}, call: env.act.defaultDeleteBranch},
		{name: "cancel", row: actionRow{Kind: actionKindCancelRun, Target: "main", Intent: `{"run_id":79}`}, call: env.act.defaultCancelRun},
	}
	for _, tc := range direct {
		_, out, err := tc.call(context.Background(), nil, tc.row)
		if !errors.Is(err, errServiceStopping) || out != "" {
			t.Errorf("%s handler on stopped executor = (%q, %v), want errServiceStopping", tc.name, out, err)
		}
	}

	activeGH := newActionHandlerGitHub()
	activeEnv := newActionHandlerEnv(t, activeGH, nil, nil)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := activeEnv.act.defaultCancelRun(canceledCtx, nil, actionRow{Kind: actionKindCancelRun, Target: "main", Intent: `{"run_id":80}`}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel handler with canceled context error = %v, want context.Canceled", err)
	}
	if cancelled := activeGH.cancelled(); len(cancelled) != 0 {
		t.Fatalf("CancelRun calls with canceled context = %v, want none", cancelled)
	}

	if cancelled := gh.cancelled(); len(cancelled) != 0 {
		t.Fatalf("CancelRun calls after Stop = %v, want none", cancelled)
	}
	if closed := gh.closed(); len(closed) != 0 {
		t.Fatalf("CloseCheckRequest calls after Stop = %v, want none", closed)
	}
	if deleted := gh.deleted(); len(deleted) != 0 {
		t.Fatalf("DeleteBranch calls after Stop = %v, want none", deleted)
	}
	if row := env.loadAction(t, id); row.Status != string(actionPending) {
		t.Fatalf("stopped action status = %q, want pending", row.Status)
	}
}

func TestActionHandlerTargetResolutionAndProjectIdentity(t *testing.T) {
	t.Run("factory views default and explicit targets", func(t *testing.T) {
		ghMain := newActionHandlerGitHub()
		ghOther := newActionHandlerGitHub()
		factory := &actionHandlerFactory{views: map[string]github.Client{
			"main":  ghMain,
			"other": ghOther,
		}}
		env := newActionHandlerEnv(t, nil, factory, nil)
		if called := factory.viewsCalled(); len(called) != 0 {
			t.Fatalf("factory View called during construction: %v", called)
		}
		defaultID := env.seedAction(t, actionRow{
			Kind:   actionKindDeleteBranch,
			Intent: `{"branch":"segment/default"}`,
		})
		env.act.Kick()
		env.waitIdle(t)
		if row := env.loadAction(t, defaultID); row.Status != string(actionDone) {
			t.Fatalf("default target action status = %q, want done", row.Status)
		}
		otherID := env.enqueue(t, actionIntent{
			Kind: actionKindDeleteBranch, Target: "other", Branch: "segment/other",
		})
		env.act.Kick()
		env.waitIdle(t)
		if row := env.loadAction(t, otherID); row.Status != string(actionDone) {
			t.Fatalf("explicit target action status = %q, want done", row.Status)
		}
		if called := factory.viewsCalled(); len(called) != 2 || called[0] != "main" || called[1] != "other" {
			t.Fatalf("factory View targets = %v, want [main other]", called)
		}
		if deleted := ghMain.deleted(); len(deleted) != 1 || deleted[0] != "segment/default" {
			t.Fatalf("main client deleted = %v, want [segment/default]", deleted)
		}
		if deleted := ghOther.deleted(); len(deleted) != 1 || deleted[0] != "segment/other" {
			t.Fatalf("other client deleted = %v, want [segment/other]", deleted)
		}
	})

	t.Run("two projects keep handlers and rows separate", func(t *testing.T) {
		db := newStoreTestDB(t)
		clk := newActionTestClock()
		ghA := newActionHandlerGitHub()
		ghB := newActionHandlerGitHub()
		envA := newActionHandlerEnvOnDB(t, db, actionTestProject(1, "acme/a"), clk, ghA, nil, nil)
		envB := newActionHandlerEnvOnDB(t, db, actionTestProject(2, "acme/b"), clk, ghB, nil, nil)

		actionHandlerSeedTarget(t, envA.svc, db, envA.repo, "main")
		actionHandlerSeedSegment(t, envA.svc, db, segmentRow{
			Repo: envA.repo, Target: "main", Branch: "train/main/reused", Head: "head-reused",
			State: "checking", CheckPR: actionHandlerIntPtr(5),
		})

		cancelA := envA.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 111})
		closeB := envB.enqueue(t, actionIntent{Kind: actionKindCloseCheckRequest, Target: "main", Number: 5, Head: "head-b"})
		envA.act.Kick()
		envA.waitIdle(t)
		if cancelled := ghA.cancelled(); len(cancelled) != 1 || cancelled[0] != 111 {
			t.Fatalf("project A CancelRun calls = %v, want [111]", cancelled)
		}
		if cancelled := ghB.cancelled(); len(cancelled) != 0 {
			t.Fatalf("project B CancelRun calls = %v, want none", cancelled)
		}
		if row := envB.loadAction(t, closeB); row.Status != string(actionPending) {
			t.Fatalf("project B row status after A pass = %q, want pending", row.Status)
		}

		envB.act.Kick()
		envB.waitIdle(t)
		if closed := ghB.closed(); len(closed) != 1 || closed[0] != 5 {
			t.Fatalf("project B CloseCheckRequest calls = %v, want [5] (project A claim must not suppress)", closed)
		}
		if closed := ghA.closed(); len(closed) != 0 {
			t.Fatalf("project A CloseCheckRequest calls = %v, want none", closed)
		}
		if row := envA.loadAction(t, cancelA); row.Status != string(actionDone) {
			t.Fatalf("project A action status = %q, want done", row.Status)
		}
		if row := envB.loadAction(t, closeB); row.Status != string(actionDone) {
			t.Fatalf("project B action status = %q, want done", row.Status)
		}
	})
}

func TestActionHandlerFactoryLazyAuth(t *testing.T) {
	gh := newActionHandlerGitHub()
	gh.setCancelFn(func(context.Context, int64) error {
		return &github.Error{Kind: github.Auth, Status: 401, Message: "credentials unavailable"}
	})
	factory := &actionHandlerFactory{views: map[string]github.Client{"main": gh}}
	env := newActionHandlerEnv(t, nil, factory, nil)
	if called := factory.viewsCalled(); len(called) != 0 {
		t.Fatalf("factory View called during Service/executor construction: %v", called)
	}
	id := env.enqueue(t, actionIntent{Kind: actionKindCancelRun, Target: "main", RunID: 77, SegmentID: 9})
	env.act.Kick()
	env.waitIdle(t)
	if called := factory.viewsCalled(); len(called) != 1 || called[0] != "main" {
		t.Fatalf("factory View calls = %v, want [main]", called)
	}
	row := env.loadAction(t, id)
	if row.Status != string(actionFailed) {
		t.Fatalf("auth failure status = %q, want failed", row.Status)
	}
	res := actionTestResult(t, row)
	if res.ErrorKind != "auth-error" || !strings.Contains(res.Error, "credentials unavailable") {
		t.Fatalf("result = %+v, want auth-error with message", res)
	}
	if cancelled := gh.cancelled(); len(cancelled) != 1 || cancelled[0] != 77 {
		t.Fatalf("CancelRun calls = %v, want [77]", cancelled)
	}
	srvCtx, cancel := context.WithTimeout(context.Background(), actionTestHang)
	defer cancel()
	if err := env.svc.Start(srvCtx); err != nil {
		t.Fatalf("Service.Start after auth action failure: %v", err)
	}
}

func TestActionHandlerInvalidIntent(t *testing.T) {
	gh := newActionHandlerGitHub()
	env := newActionHandlerEnv(t, gh, nil, nil)
	cases := []struct {
		name       string
		call       func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error)
		row        actionRow
		wantErr    string
		wantDecode bool
	}{
		{
			name: "close malformed", call: env.act.defaultCloseCheckRequest,
			row: actionRow{Kind: actionKindCloseCheckRequest, Intent: `{"number":`}, wantDecode: true,
		},
		{
			name: "close missing number", call: env.act.defaultCloseCheckRequest,
			row: actionRow{Kind: actionKindCloseCheckRequest, Intent: `{}`}, wantErr: "missing number",
		},
		{
			name: "close empty intent", call: env.act.defaultCloseCheckRequest,
			row: actionRow{Kind: actionKindCloseCheckRequest, Intent: ``}, wantDecode: true,
		},
		{
			name: "delete malformed", call: env.act.defaultDeleteBranch,
			row: actionRow{Kind: actionKindDeleteBranch, Intent: `{"branch":`}, wantDecode: true,
		},
		{
			name: "delete missing branch", call: env.act.defaultDeleteBranch,
			row: actionRow{Kind: actionKindDeleteBranch, Intent: `{}`}, wantErr: "missing branch",
		},
		{
			name: "delete empty intent", call: env.act.defaultDeleteBranch,
			row: actionRow{Kind: actionKindDeleteBranch, Intent: ``}, wantDecode: true,
		},
		{
			name: "cancel malformed", call: env.act.defaultCancelRun,
			row: actionRow{Kind: actionKindCancelRun, Intent: `{"run_id":`}, wantDecode: true,
		},
		{
			name: "cancel missing run id", call: env.act.defaultCancelRun,
			row: actionRow{Kind: actionKindCancelRun, Intent: `{}`}, wantErr: "missing run_id",
		},
		{
			name: "cancel empty intent", call: env.act.defaultCancelRun,
			row: actionRow{Kind: actionKindCancelRun, Intent: ``}, wantDecode: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, out, err := tc.call(context.Background(), nil, tc.row)
			if err != nil {
				t.Fatalf("handler error = %v, want nil with failed outcome", err)
			}
			if out != actionFailed {
				t.Fatalf("outcome = %q, want failed", out)
			}
			if res.ErrorKind != "invalid-request" || res.Error == "" {
				t.Fatalf("result = %+v, want invalid-request error", res)
			}
			if tc.wantDecode && !strings.Contains(res.Error, "decode") && !strings.Contains(res.Error, "empty action intent") {
				t.Fatalf("decode error = %q, want decode/empty intent message", res.Error)
			}
			if tc.wantErr != "" && !strings.Contains(res.Error, tc.wantErr) {
				t.Fatalf("error = %q, want %q", res.Error, tc.wantErr)
			}
		})
	}
	if closed := gh.closed(); len(closed) != 0 {
		t.Fatalf("CloseCheckRequest calls = %v, want none", closed)
	}
	if deleted := gh.deleted(); len(deleted) != 0 {
		t.Fatalf("DeleteBranch calls = %v, want none", deleted)
	}
	if cancelled := gh.cancelled(); len(cancelled) != 0 {
		t.Fatalf("CancelRun calls = %v, want none", cancelled)
	}

	t.Run("missing client returns error", func(t *testing.T) {
		noClient := newActionHandlerEnv(t, nil, nil, nil)
		for _, tc := range []struct {
			name string
			call func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error)
			row  actionRow
		}{
			{name: "close", call: noClient.act.defaultCloseCheckRequest, row: actionRow{Kind: actionKindCloseCheckRequest, Target: "main", Intent: `{"number":1}`}},
			{name: "delete", call: noClient.act.defaultDeleteBranch, row: actionRow{Kind: actionKindDeleteBranch, Target: "main", Intent: `{"branch":"segment/x"}`}},
			{name: "cancel", call: noClient.act.defaultCancelRun, row: actionRow{Kind: actionKindCancelRun, Target: "main", Intent: `{"run_id":1}`}},
		} {
			_, out, err := tc.call(context.Background(), nil, tc.row)
			if err == nil || !strings.Contains(err.Error(), "GitHub client is not configured") || out != "" {
				t.Errorf("%s without client = (%q, %v), want client not configured error", tc.name, out, err)
			}
		}
	})

	t.Run("nil executor does not panic", func(t *testing.T) {
		var nilExec *actionExecutor
		if _, _, err := nilExec.defaultCancelRun(context.Background(), nil, actionRow{Kind: actionKindCancelRun, Intent: `{"run_id":1}`}); err == nil {
			t.Error("nil executor cancel run succeeded, want error")
		}
		if _, _, err := nilExec.defaultCloseCheckRequest(context.Background(), nil, actionRow{Kind: actionKindCloseCheckRequest, Intent: `{"number":1}`}); err == nil {
			t.Error("nil executor close check succeeded, want error")
		}
	})
}
