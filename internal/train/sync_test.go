package train

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const wi2SyncHang = 5 * time.Second

var wi2SyncBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type wi2SyncTimer struct {
	at time.Time
	ch chan time.Time
}

type wi2SyncClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*wi2SyncTimer
	afterCh chan time.Duration
}

func newWi2SyncClock(now time.Time) *wi2SyncClock {
	return &wi2SyncClock{now: now, afterCh: make(chan time.Duration, 16)}
}

func (c *wi2SyncClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.UTC().Round(0)
}

func (c *wi2SyncClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, &wi2SyncTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.afterCh <- d:
	default:
	}
	return ch
}

func (c *wi2SyncClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []*wi2SyncTimer
	kept := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			due = append(due, timer)
		} else {
			kept = append(kept, timer)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, timer := range due {
		select {
		case timer.ch <- now:
		default:
		}
	}
}

func (c *wi2SyncClock) waitAfter(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.afterCh:
		return d
	case <-time.After(wi2SyncHang):
		t.Fatal("timed out waiting for clock.After")
		return 0
	}
}

type wi2SyncGitHub struct {
	github.Client

	mu       sync.Mutex
	branches map[string]string
	errs     map[string]error
	hook     func(context.Context, string) (string, error, bool)
	calls    map[string]int
}

func newWi2SyncGitHub(branches map[string]string) *wi2SyncGitHub {
	g := &wi2SyncGitHub{
		branches: make(map[string]string, len(branches)),
		errs:     make(map[string]error),
		calls:    make(map[string]int),
	}
	for branch, head := range branches {
		g.branches[branch] = head
	}
	return g
}

func (g *wi2SyncGitHub) setBranch(branch, head string) {
	g.mu.Lock()
	g.branches[branch] = head
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *wi2SyncGitHub) removeBranch(branch string) {
	g.mu.Lock()
	delete(g.branches, branch)
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *wi2SyncGitHub) setBranchError(branch string, err error) {
	g.mu.Lock()
	g.errs[branch] = err
	g.mu.Unlock()
}

func (g *wi2SyncGitHub) setBranchHook(hook func(context.Context, string) (string, error, bool)) {
	g.mu.Lock()
	g.hook = hook
	g.mu.Unlock()
}

func (g *wi2SyncGitHub) totalBranchHeadCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, count := range g.calls {
		total += count
	}
	return total
}

func (g *wi2SyncGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]int)
	}
	g.calls[branch]++
	hook := g.hook
	err := g.errs[branch]
	head, found := g.branches[branch]
	g.mu.Unlock()
	if hook != nil {
		if hookedHead, hookErr, handled := hook(ctx, branch); handled {
			return hookedHead, hookErr
		}
	}
	if err != nil {
		return "", err
	}
	if found {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

type wi2SyncTickExtension struct {
	mu    sync.Mutex
	calls int
	state tickState
	fn    func(context.Context, *targetActor, *tickState) error
}

func (e *wi2SyncTickExtension) ExtendTick(ctx context.Context, a *targetActor, st *tickState) error {
	e.mu.Lock()
	e.calls++
	if st != nil {
		e.state = *st
	}
	fn := e.fn
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, a, st)
	}
	return nil
}

func (e *wi2SyncTickExtension) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func (e *wi2SyncTickExtension) recordedState() tickState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

type wi2SyncEnv struct {
	t      *testing.T
	db     *gorm.DB
	svc    *Service
	gh     *wi2SyncGitHub
	clk    *wi2SyncClock
	cfg    Config
	repo   string
	target string
}

func newWi2SyncEnv(t *testing.T, mutate func(*Config, *wi2SyncGitHub)) *wi2SyncEnv {
	t.Helper()
	return newWi2SyncEnvWith(t, 7, newStoreTestDB(t), mutate)
}

func newWi2SyncEnvWith(t *testing.T, projectID external.ProjectID, db *gorm.DB, mutate func(*Config, *wi2SyncGitHub)) *wi2SyncEnv {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	saved := runtimeSeams
	runtimeSeams.runTick = wi2SyncTestRunTick
	t.Cleanup(func() { runtimeSeams = saved })

	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	gh := newWi2SyncGitHub(map[string]string{"main": "head-0"})
	if mutate != nil {
		mutate(&cfg, gh)
	}
	clk := newWi2SyncClock(wi2SyncBaseTime)
	svc, err := New(Options{
		Project: external.Project{ID: projectID, Name: "acme/app", Target: "main"},
		Config:  cfg,
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   clk,
		GitHub:  gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), wi2SyncHang)
		defer cancel()
		if err := svc.Stop(ctx); err != nil {
			t.Errorf("Stop() error = %v", err)
		}
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return &wi2SyncEnv{
		t:      t,
		db:     db,
		svc:    svc,
		gh:     gh,
		clk:    clk,
		cfg:    cfg,
		repo:   svc.repoKey(),
		target: cfg.DefaultTarget,
	}
}

func (e *wi2SyncEnv) seedTarget(t *testing.T, target, head string) targetRow {
	t.Helper()
	now := e.clk.Now().UTC()
	row := targetRow{
		Repo:           e.repo,
		Target:         target,
		TargetHead:     head,
		NextBase:       head,
		LastLandedHead: head,
		ObservedAt:     &now,
		Updated:        now,
	}
	if err := e.svc.store.createTarget(e.db, row); err != nil {
		t.Fatalf("createTarget(%s): %v", target, err)
	}
	return e.loadTarget(t, target)
}

func (e *wi2SyncEnv) seedDefaultActor(t *testing.T) *targetActor {
	t.Helper()
	e.seedTarget(t, e.target, "head-0")
	actor, err := e.svc.ensureActor(e.target)
	if err != nil {
		t.Fatalf("ensureActor(%s): %v", e.target, err)
	}
	return actor
}

func (e *wi2SyncEnv) loadTarget(t *testing.T, target string) targetRow {
	t.Helper()
	row, found, err := e.svc.store.targetByKey(e.db, e.repo, target)
	if err != nil || !found {
		t.Fatalf("loading target %s: found=%v err=%v", target, found, err)
	}
	return row
}

func (e *wi2SyncEnv) events(t *testing.T, target string) []Event {
	t.Helper()
	events, err := e.svc.store.eventsAfter(e.db, e.repo, target, 0, 0, 0)
	if err != nil {
		t.Fatalf("reading events for %s: %v", target, err)
	}
	return events
}

func wi2SyncLaterObservedAt(row targetRow, candidate time.Time) time.Time {
	candidate = candidate.UTC()
	if row.ObservedAt != nil {
		existing := row.ObservedAt.UTC()
		if existing.After(candidate) {
			return existing
		}
	}
	return candidate
}

func wi2SyncTestRunTick(a *targetActor, ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if a == nil || a.s == nil {
		return errActorStopped
	}
	s := a.s
	done := s.trackRound()
	defer done()
	unlock, lockErr := a.lockWork(ctx)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if serviceStoppingContext(ctx) {
		return errServiceStopping
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if s.workContext().Err() != nil {
		return errServiceStopping
	}
	if a.isStopping() {
		return errActorStopped
	}
	if deadline, ok := tickDeadlineFromContext(ctx); ok && !s.clockNow().Before(deadline) {
		return errSyncDeadline
	}
	if s.store == nil || s.db == nil {
		return errors.New("train: database is not configured")
	}
	row, found, err := s.store.targetByKey(s.db, a.repo, a.target)
	if err != nil {
		return err
	}
	if !found {
		return newNotFoundProblem("target not found", "target is not registered")
	}
	if row.InvalidAt != nil {
		return nil
	}
	readAt := s.clockNow()
	gh := s.githubFor(a.target)
	if gh == nil {
		return newProblemError(errorCodeGitHubError, "GitHub request failed", "GitHub client is not configured", nil, nil)
	}
	head, err := gh.BranchHead(ctx, a.target)
	if err != nil {
		if isGitHubKind(err, github.NotFound) {
			return wi2SyncTestTickTargetMissing(a, ctx, readAt)
		}
		if isContextError(err) {
			return err
		}
		return problemFromGitHub(err, "target branch not found", "")
	}
	_, err = a.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		txNow := s.clockNow()
		cur, found, curErr := s.store.targetByKey(tx, a.repo, a.target)
		if curErr != nil {
			return curErr
		}
		if !found {
			return newNotFoundProblem("target not found", "target is not registered")
		}
		if cur.InvalidAt != nil {
			return nil
		}
		updated := cur
		if !targetHasBaseline(cur) {
			updated.TargetHead = head
			updated.LastLandedHead = head
			updated.NextBase = head
		} else if head != cur.TargetHead {
			updated.TargetHead = head
			updated.LastLandedHead = head
			updated.NextBase = head
			b.Add(EventDraft{
				Type: "target_changed_externally",
				At:   txNow,
				Payload: TargetChangedExternallyPayload{
					Target:         a.target,
					SchemaVersion:  storeEventSchemaVersion,
					PreviousHead:   cur.TargetHead,
					NewHead:        head,
					VoidedSegments: []int64{},
				},
			})
		}
		observed := wi2SyncLaterObservedAt(cur, readAt)
		updated.ObservedAt = &observed
		updated.Updated = txNow
		return s.store.updateTarget(tx, updated)
	})
	if err != nil {
		return err
	}
	stRow, ok, err := s.store.targetByKey(s.db, a.repo, a.target)
	if err != nil {
		return err
	}
	if !ok {
		return newNotFoundProblem("target not found", "target is not registered")
	}
	if stRow.InvalidAt != nil {
		return nil
	}
	open, err := s.store.openSegments(s.db, a.repo, a.target)
	if err != nil {
		return err
	}
	st := &tickState{Target: stRow, Open: open, At: readAt, ObservedAt: readAt}
	if s.tickExtension != nil {
		if extErr := s.tickExtension.ExtendTick(ctx, a, st); extErr != nil {
			return extErr
		}
	}
	return nil
}

func wi2SyncTestTickTargetMissing(a *targetActor, ctx context.Context, readAt time.Time) error {
	s := a.s
	var outcome voidOutcome
	var updatedTarget targetRow
	applied := false
	result, commitErr := a.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		txNow := s.clockNow()
		cur, found, err := s.store.targetByKey(tx, a.repo, a.target)
		if err != nil {
			return err
		}
		if !found {
			return newNotFoundProblem("target not found", "target is not registered")
		}
		if cur.InvalidAt != nil {
			return nil
		}
		lastHead := cur.TargetHead
		updated := cur
		updated.InvalidAt = &txNow
		updated.Updated = txNow
		if updateErr := s.store.updateTarget(tx, updated); updateErr != nil {
			return updateErr
		}
		open, err := s.store.openSegments(tx, a.repo, a.target)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			outcome, err = voidSegmentsTx(ctx, tx, s.store, a.repo, b, voidRequest{
				Target:        updated,
				FromID:        open[0].ID,
				VoidedAt:      txNow,
				TargetReason:  "target_missing",
				NextReason:    "target_missing",
				ReasonDetail:  "",
				By:            "system",
				FinalNextBase: lastHead,
				Why:           "",
			})
			if err != nil {
				return err
			}
		} else {
			outcome = voidOutcome{VoidedSegments: []int64{}, ActionIDs: []int64{}, NextBase: lastHead}
			updated.NextBase = lastHead
			if updateErr := s.store.updateTarget(tx, updated); updateErr != nil {
				return updateErr
			}
		}
		updated.NextBase = outcome.NextBase
		updatedTarget = updated
		b.Add(EventDraft{
			Type: "target_missing",
			At:   txNow,
			Payload: TargetMissingPayload{
				Target:         a.target,
				SchemaVersion:  storeEventSchemaVersion,
				LastHead:       lastHead,
				VoidedSegments: outcome.VoidedSegments,
			},
		})
		applied = true
		return nil
	}, func(hookCtx context.Context, _ commitResult) error {
		if !applied {
			return nil
		}
		s.retireActor(a)
		a.closeWatchersGraceful()
		hookErr := s.runVoidHooks(hookCtx, a.target, outcome)
		if s.targetMissingHook != nil {
			st := &tickState{Target: updatedTarget, Open: []segmentRow{}, At: readAt, ObservedAt: readAt}
			hookErr = errors.Join(hookErr, s.targetMissingHook.CleanupTargetMissing(hookCtx, a, st, outcome))
		}
		return hookErr
	})
	if commitErr != nil {
		return commitErr
	}
	return result.HookErr
}

type wi2SyncCallResult struct {
	resp SyncResponse
	err  error
}

func wi2SyncWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(wi2SyncHang):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func wi2SyncWaitResult(t *testing.T, ch <-chan wi2SyncCallResult) wi2SyncCallResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(wi2SyncHang):
		t.Fatal("timed out waiting for Sync to return")
		return wi2SyncCallResult{}
	}
}

func wi2SyncProblem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an *apperr.Error, got nil")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %v, want *apperr.Error", err)
	}
	return perr
}

// TestSyncWaitsForTickAndReturnsPostTickCursorAndObservedAt checks that Sync waits for the tick and its extension to finish and returns the updated cursor and observation time.
func TestSyncWaitsForTickAndReturnsPostTickCursorAndObservedAt(t *testing.T) {
	env := newWi2SyncEnv(t, func(_ *Config, gh *wi2SyncGitHub) {
		gh.setBranch("main", "head-0")
	})
	env.seedDefaultActor(t)
	ext := &wi2SyncTickExtension{}
	env.svc.tickExtension = ext
	env.clk.Advance(5 * time.Second)
	env.gh.setBranch("main", "head-1")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHook := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHook()
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "main" {
			return "", nil, false
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return "head-1", nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	results := make(chan wi2SyncCallResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- wi2SyncCallResult{resp: resp, err: err}
	}()
	wi2SyncWaitSignal(t, entered, "tick BranchHead")
	select {
	case result := <-results:
		t.Fatalf("Sync returned before the tick finished: %+v", result)
	default:
	}
	releaseHook()
	result := wi2SyncWaitResult(t, results)
	if result.err != nil {
		t.Fatalf("Sync: %v", result.err)
	}
	wantObserved := env.clk.Now()
	if result.resp.Cursor != 1 || !result.resp.ObservedAt.Equal(wantObserved) {
		t.Errorf("Sync response = %+v, want cursor 1 observed_at %v", result.resp, wantObserved)
	}
	row := env.loadTarget(t, "main")
	if row.TargetHead != "head-1" || row.LastCursor != 1 || row.ObservedAt == nil || !row.ObservedAt.Equal(wantObserved) {
		t.Errorf("target row after sync = %+v", row)
	}
	events := env.events(t, "main")
	if len(events) != 1 || events[0].Type != "target_changed_externally" || events[0].ID != 1 {
		t.Errorf("events after sync = %+v, want one target_changed_externally event", events)
	}
	if ext.callCount() != 1 {
		t.Errorf("tick extension calls = %d, want 1", ext.callCount())
	}
	if st := ext.recordedState(); st.Target.TargetHead != "head-1" || !st.ObservedAt.Equal(wantObserved) {
		t.Errorf("tick extension state = %+v, want target head-1 observed_at %v", st, wantObserved)
	}
}

// TestSyncTimeoutReturns504AndKeepsState checks that an unfinished tick returns timeout after the injected 30-second deadline without damaging persisted state.
func TestSyncTimeoutReturns504AndKeepsState(t *testing.T) {
	env := newWi2SyncEnv(t, func(_ *Config, gh *wi2SyncGitHub) {
		gh.setBranch("main", "head-0")
	})
	env.seedDefaultActor(t)
	before := env.loadTarget(t, "main")

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHook := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHook()
	enteredOnce := sync.Once{}
	env.svc.tickExtension = &wi2SyncTickExtension{fn: func(ctx context.Context, _ *targetActor, _ *tickState) error {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}

	results := make(chan wi2SyncCallResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- wi2SyncCallResult{resp: resp, err: err}
	}()
	wi2SyncWaitSignal(t, entered, "tick extension")
	if d := env.clk.waitAfter(t); d != 30*time.Second {
		t.Fatalf("Sync timer duration = %v, want 30s", d)
	}
	env.clk.Advance(30 * time.Second)

	result := wi2SyncWaitResult(t, results)
	if result.err == nil {
		t.Fatalf("Sync after 30s timeout succeeded with %+v", result.resp)
	}
	perr := wi2SyncProblem(t, result.err)
	p := apperr.Problem(perr)
	if perr.Code != errorCodeTimeout || p.Type != apperr.ProblemType(errorCodeTimeout) || p.Status != http.StatusGatewayTimeout {
		t.Errorf("timeout problem = %s/%d, want timeout/504", p.Type, p.Status)
	}
	row := env.loadTarget(t, "main")
	if row.TargetHead != "head-0" || row.InvalidAt != nil || row.LastCursor != 0 ||
		row.ObservedAt == nil || !row.ObservedAt.Equal(before.ObservedAt.UTC()) {
		t.Errorf("state changed on timeout: before=%+v after=%+v", before, row)
	}
	if events := env.events(t, "main"); len(events) != 0 {
		t.Errorf("events after timeout = %+v, want none", events)
	}

	releaseHook()
	idleCtx, cancel := context.WithTimeout(context.Background(), wi2SyncHang)
	defer cancel()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after releasing tick: %v", err)
	}
	row = env.loadTarget(t, "main")
	if row.TargetHead != "head-0" || row.InvalidAt != nil || row.LastCursor != 0 {
		t.Errorf("state damaged after delayed tick completion: %+v", row)
	}

	resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Sync after timeout recovery: %v", err)
	}
	if resp.Cursor != 0 || !resp.ObservedAt.Equal(wi2SyncBaseTime.Add(30*time.Second)) {
		t.Errorf("Sync after timeout = %+v, want cursor 0 observed_at %v", resp, wi2SyncBaseTime.Add(30*time.Second))
	}
}

// TestSyncResultWinsOverTimeout checks a ready successful result is returned even when the work timeout is also ready.
func TestSyncResultWinsOverTimeout(t *testing.T) {
	s := &Service{}
	for i := 0; i < 64; i++ {
		workCtx, cancel := context.WithCancelCause(context.Background())
		cancel(errSyncTimeout)
		done := make(chan syncWorkResult, 1)
		want := SyncResponse{Cursor: int64(i + 1), ObservedAt: wi2SyncBaseTime}
		done <- syncWorkResult{response: want}
		resp, err := s.awaitSyncResult(context.Background(), workCtx, done, cancel)
		if err != nil {
			t.Fatalf("awaitSyncResult() error = %v; want successful result", err)
		}
		if resp.Cursor != want.Cursor || !resp.ObservedAt.Equal(want.ObservedAt) {
			t.Fatalf("awaitSyncResult() response = %+v; want %+v", resp, want)
		}
	}
	realErr := &apperr.Error{Code: apperr.GitHubError, Detail: "github failure"}
	workCtx, cancel := context.WithCancelCause(context.Background())
	cancel(errSyncTimeout)
	done := make(chan syncWorkResult, 1)
	done <- syncWorkResult{err: realErr}
	_, err := s.awaitSyncResult(context.Background(), workCtx, done, cancel)
	if !errors.Is(err, realErr) {
		t.Fatalf("awaitSyncResult() error = %v; want real error %v", err, realErr)
	}
	if _, err := s.finishSyncWork(context.Background(), syncWorkResult{err: errSyncDeadline}); err == nil || apperr.Status(wi2SyncProblem(t, err).Code) != http.StatusGatewayTimeout {
		t.Fatalf("finishSyncWork(errSyncDeadline) = %v, want timeout 504", err)
	}
}

// TestSyncMapsGitHubErrorsToProblems checks that GitHub failures during the tick map to the documented problem statuses without changing state.
func TestSyncMapsGitHubErrorsToProblems(t *testing.T) {
	cases := []struct {
		name       string
		tickErr    error
		wantStatus int
		wantCode   apperr.Code
		wantDetail string
	}{
		{
			name:       "github error",
			tickErr:    &github.Error{Kind: github.GitHub, Status: http.StatusBadGateway, Message: "service unavailable"},
			wantStatus: http.StatusBadGateway,
			wantCode:   errorCodeGitHubError,
			wantDetail: "service unavailable",
		},
		{
			name:       "raw network error",
			tickErr:    errors.New("dial tcp: connect: connection refused"),
			wantStatus: http.StatusBadGateway,
			wantCode:   errorCodeGitHubError,
			wantDetail: "upstream request failed",
		},
		{
			name:       "github context deadline",
			tickErr:    context.DeadlineExceeded,
			wantStatus: http.StatusBadGateway,
			wantCode:   errorCodeGitHubError,
			wantDetail: "GitHub request timed out",
		},
		{
			name:       "auth error",
			tickErr:    &github.Error{Kind: github.Auth, Message: "bad credentials"},
			wantStatus: http.StatusBadGateway,
			wantCode:   errorCodeAuthError,
			wantDetail: "bad credentials",
		},
		{
			name:       "rate limited",
			tickErr:    &github.Error{Kind: github.RateLimited, Message: "API rate limit exceeded", RetryAfter: 2500 * time.Millisecond},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   errorCodeRateLimited,
			wantDetail: "API rate limit exceeded",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWi2SyncEnv(t, func(_ *Config, gh *wi2SyncGitHub) {
				gh.setBranch("main", "head-0")
			})
			env.seedDefaultActor(t)
			before := env.loadTarget(t, "main")
			env.gh.setBranchError("main", tc.tickErr)

			_, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			if err == nil {
				t.Fatal("Sync with GitHub failure succeeded")
			}
			perr := wi2SyncProblem(t, err)
			p := apperr.Problem(perr)
			if p.Status != tc.wantStatus || perr.Code != tc.wantCode || p.Type != apperr.ProblemType(tc.wantCode) || perr.Detail != tc.wantDetail {
				t.Errorf("problem = %d %s %q, want %d %s %q", p.Status, p.Type, perr.Detail, tc.wantStatus, apperr.ProblemType(tc.wantCode), tc.wantDetail)
			}
			if tc.wantCode == errorCodeRateLimited && perr.Headers["Retry-After"] != "3" {
				t.Errorf("Retry-After = %q, want 3", perr.Headers["Retry-After"])
			}
			row := env.loadTarget(t, "main")
			if row.TargetHead != before.TargetHead || row.InvalidAt != nil || row.LastCursor != before.LastCursor ||
				row.ObservedAt == nil || !row.ObservedAt.Equal(before.ObservedAt.UTC()) {
				t.Errorf("GitHub failure changed state: before=%+v after=%+v", before, row)
			}
			if events := env.events(t, "main"); len(events) != 0 {
				t.Errorf("GitHub failure appended events: %+v", events)
			}
		})
	}
}

// TestSyncMapsBranchProtectedError checks that a branch protection rejection from the tick maps to branch-protected 409.
func TestSyncMapsBranchProtectedError(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "problem error",
			err:  problemFromGitHub(&github.Error{Kind: github.BranchProtected, Message: "required status checks"}, "", ""),
		},
		{
			name: "wrapped github error",
			err:  errors.Join(nil, &github.Error{Kind: github.BranchProtected, Message: "required status checks"}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWi2SyncEnv(t, func(_ *Config, gh *wi2SyncGitHub) {
				gh.setBranch("main", "head-0")
			})
			env.seedDefaultActor(t)
			before := env.loadTarget(t, "main")
			ext := &wi2SyncTickExtension{fn: func(context.Context, *targetActor, *tickState) error {
				return tc.err
			}}
			env.svc.tickExtension = ext

			_, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			if err == nil {
				t.Fatal("Sync with branch protection failure succeeded")
			}
			perr := wi2SyncProblem(t, err)
			p := apperr.Problem(perr)
			if p.Status != http.StatusConflict || perr.Code != errorCodeBranchProtected || p.Type != apperr.ProblemType(errorCodeBranchProtected) || perr.Detail != "required status checks" {
				t.Errorf("problem = %d %s %q, want 409 branch-protected %q", p.Status, p.Type, perr.Detail, "required status checks")
			}
			if ext.callCount() != 1 {
				t.Errorf("tick extension calls = %d, want 1", ext.callCount())
			}
			row := env.loadTarget(t, "main")
			if row.TargetHead != before.TargetHead || row.InvalidAt != nil || row.LastCursor != before.LastCursor ||
				row.ObservedAt == nil || !row.ObservedAt.Equal(before.ObservedAt.UTC()) {
				t.Errorf("branch protection failure changed state: before=%+v after=%+v", before, row)
			}
			if events := env.events(t, "main"); len(events) != 0 {
				t.Errorf("branch protection failure appended events: %+v", events)
			}
		})
	}
}

// TestSyncRecoversInvalidTarget checks that Sync marks a missing target invalid, returns not-found, and clears invalid_at when the branch reappears.
func TestSyncRecoversInvalidTarget(t *testing.T) {
	env := newWi2SyncEnv(t, func(_ *Config, gh *wi2SyncGitHub) {
		gh.setBranch("main", "head-0")
	})
	env.seedDefaultActor(t)
	env.gh.removeBranch("main")

	_, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err == nil {
		t.Fatal("Sync with missing branch succeeded")
	}
	perr := wi2SyncProblem(t, err)
	p := apperr.Problem(perr)
	if perr.Code != errorCodeNotFound || p.Type != apperr.ProblemType(errorCodeNotFound) || p.Status != http.StatusNotFound {
		t.Errorf("missing branch problem = %s/%d, want not-found/404", p.Type, p.Status)
	}
	row := env.loadTarget(t, "main")
	if row.InvalidAt == nil || !row.InvalidAt.Equal(wi2SyncBaseTime) || row.LastCursor != 1 {
		t.Errorf("target after missing branch = %+v, want invalid_at %v cursor 1", row, wi2SyncBaseTime)
	}
	if _, ok := env.svc.actorByTarget("main"); ok {
		t.Error("actor remains registered after target_missing")
	}
	events := env.events(t, "main")
	if len(events) != 1 || events[0].Type != "target_missing" {
		t.Errorf("events after missing branch = %+v, want one target_missing", events)
	}

	_, err = env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err == nil {
		t.Fatal("repeated Sync with missing branch succeeded")
	}
	perr = wi2SyncProblem(t, err)
	p = apperr.Problem(perr)
	if perr.Code != errorCodeNotFound || p.Type != apperr.ProblemType(errorCodeNotFound) || p.Status != http.StatusNotFound {
		t.Errorf("repeated missing branch problem = %s/%d, want not-found/404", p.Type, p.Status)
	}
	row = env.loadTarget(t, "main")
	if row.InvalidAt == nil || !row.InvalidAt.Equal(wi2SyncBaseTime) || row.LastCursor != 1 {
		t.Errorf("repeated missing branch changed target: %+v", row)
	}
	if events := env.events(t, "main"); len(events) != 1 {
		t.Errorf("repeated missing branch events = %+v, want one", events)
	}

	env.clk.Advance(10 * time.Second)
	env.gh.setBranch("main", "head-2")
	ext := &wi2SyncTickExtension{}
	env.svc.tickExtension = ext
	wantObserved := wi2SyncBaseTime.Add(10 * time.Second)
	resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Sync after branch recovery: %v", err)
	}
	if resp.Cursor != 1 || !resp.ObservedAt.Equal(wantObserved) {
		t.Errorf("recovered Sync response = %+v, want cursor 1 observed_at %v", resp, wantObserved)
	}
	row = env.loadTarget(t, "main")
	if row.InvalidAt != nil || row.TargetHead != "head-2" || row.NextBase != "head-2" || row.LastLandedHead != "head-2" ||
		row.LastCursor != 1 || row.ObservedAt == nil || !row.ObservedAt.Equal(wantObserved) {
		t.Errorf("recovered target row = %+v", row)
	}
	if _, ok := env.svc.actorByTarget("main"); !ok {
		t.Error("actor not restored after branch recovery")
	}
	if ext.callCount() != 1 {
		t.Errorf("tick extension calls after recovery = %d, want 1", ext.callCount())
	}
	if events := env.events(t, "main"); len(events) != 1 || events[0].Type != "target_missing" {
		t.Errorf("events after branch recovery = %+v, want the earlier target_missing only", events)
	}

	resp, err = env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err != nil {
		t.Fatalf("repeated Sync after recovery: %v", err)
	}
	if resp.Cursor != 1 || !resp.ObservedAt.Equal(wantObserved) {
		t.Errorf("repeated recovered response = %+v, want cursor 1 observed_at %v", resp, wantObserved)
	}
	if events := env.events(t, "main"); len(events) != 1 {
		t.Errorf("repeated recovered events = %+v, want one", events)
	}
	if ext.callCount() != 2 {
		t.Errorf("tick extension calls after repeated recovery = %d, want 2", ext.callCount())
	}
}

// TestSyncValidationAndUnregisteredTarget checks target validation, the not-found response for unregistered targets, and that Sync never auto-registers or calls GitHub.
func TestSyncValidationAndUnregisteredTarget(t *testing.T) {
	env := newWi2SyncEnv(t, func(cfg *Config, gh *wi2SyncGitHub) {
		cfg.AllowedTargets = []string{"main", "integ/*"}
		gh.setBranch("main", "head-0")
		gh.setBranch("integ/valid", "head-valid")
	})
	ctx := context.Background()

	_, err := env.svc.Sync(ctx, SyncRequest{Target: ""})
	if err == nil {
		t.Fatal("Sync with empty target succeeded")
	}
	perr := wi2SyncProblem(t, err)
	p := apperr.Problem(perr)
	if perr.Code != errorCodeInvalidRequest || p.Type != apperr.ProblemType(errorCodeInvalidRequest) || p.Status != http.StatusBadRequest {
		t.Errorf("empty target problem = %s/%d, want invalid-argument/400", p.Type, p.Status)
	}
	if perr.Extensions["target"] != "" {
		t.Errorf("empty target extension = %v, want empty", perr.Extensions["target"])
	}
	if allowed, ok := perr.Extensions["allowed_targets"].([]string); !ok || len(allowed) != 2 || allowed[0] != "main" || allowed[1] != "integ/*" {
		t.Errorf("allowed_targets extension = %#v", perr.Extensions["allowed_targets"])
	}

	_, err = env.svc.Sync(ctx, SyncRequest{Target: "other/branch"})
	if err == nil {
		t.Fatal("Sync with disallowed target succeeded")
	}
	perr = wi2SyncProblem(t, err)
	p = apperr.Problem(perr)
	if perr.Code != errorCodeInvalidRequest || p.Type != apperr.ProblemType(errorCodeInvalidRequest) || p.Status != http.StatusBadRequest {
		t.Errorf("disallowed target problem = %s/%d, want invalid-argument/400", p.Type, p.Status)
	}
	if perr.Extensions["target"] != "other/branch" {
		t.Errorf("disallowed target extension = %v, want other/branch", perr.Extensions["target"])
	}

	_, err = env.svc.Sync(ctx, SyncRequest{Target: "integ/valid"})
	if err == nil {
		t.Fatal("Sync with unregistered allowed target succeeded")
	}
	perr = wi2SyncProblem(t, err)
	p = apperr.Problem(perr)
	if perr.Code != errorCodeNotFound || p.Type != apperr.ProblemType(errorCodeNotFound) || p.Status != http.StatusNotFound {
		t.Errorf("unregistered target problem = %s/%d, want not-found/404", p.Type, p.Status)
	}
	if calls := env.gh.totalBranchHeadCalls(); calls != 0 {
		t.Errorf("Sync made %d GitHub calls for invalid or unregistered targets, want 0", calls)
	}
	count, err := env.svc.countTargets()
	if err != nil {
		t.Fatalf("counting targets: %v", err)
	}
	if count != 0 {
		t.Errorf("registered target count = %d, want 0", count)
	}
	if _, found, loadErr := env.svc.store.targetByKey(env.db, env.repo, "integ/valid"); loadErr != nil || found {
		t.Errorf("unregistered target lookup found=%v err=%v, want not found", found, loadErr)
	}

	_, err = env.svc.Sync(ctx, SyncRequest{Target: "integ/none"})
	if err == nil {
		t.Fatal("Sync with unregistered missing target succeeded")
	}
	perr = wi2SyncProblem(t, err)
	p = apperr.Problem(perr)
	if perr.Code != errorCodeNotFound || p.Type != apperr.ProblemType(errorCodeNotFound) || p.Status != http.StatusNotFound {
		t.Errorf("unregistered missing target problem = %s/%d, want not-found/404", p.Type, p.Status)
	}
	if calls := env.gh.totalBranchHeadCalls(); calls != 0 {
		t.Errorf("Sync made %d GitHub calls for unregistered missing target, want 0", calls)
	}
}

// TestSyncSiblingInitHookIsolation simulates sibling units' init hooks being
// present in runtimeSeams and verifies sync test envs strip them so sibling
// providers and post-commit hooks are not wired into the service.
func TestSyncSiblingInitHookIsolation(t *testing.T) {
	calls := installSiblingInitHookSpy(t)
	env := newWi2SyncEnv(t, nil)
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times during newWi2SyncEnv, want 0", *calls)
	}
	if env.svc.pendingActionHook != nil || env.svc.voidSegmentHook != nil ||
		env.svc.targetMissingHook != nil || env.svc.landedHook != nil {
		t.Fatalf("service wired sibling post-commit hooks: void=%T pending=%T missing=%T landed=%T",
			env.svc.voidSegmentHook, env.svc.pendingActionHook, env.svc.targetMissingHook, env.svc.landedHook)
	}
	if env.svc.arb != nil || env.svc.act != nil || env.svc.statusSource != nil {
		t.Fatalf("service wired sibling providers: arb=%T act=%T status=%T", env.svc.arb, env.svc.act, env.svc.statusSource)
	}
	if _, ok := env.svc.tickExtension.(noopTickExtension); !ok {
		t.Fatalf("service tick extension = %T, want noopTickExtension", env.svc.tickExtension)
	}
	if len(env.svc.extensions) != 0 {
		t.Fatalf("service extensions = %#v, want none under skeleton isolation", env.svc.extensions)
	}
	if wi5FuncPointer(runtimeSeams.runTick) != wi5FuncPointer(wi2SyncTestRunTick) {
		t.Fatalf("runtimeSeams.runTick = %x, want sync test runTick %x", wi5FuncPointer(runtimeSeams.runTick), wi5FuncPointer(wi2SyncTestRunTick))
	}
	if runtimeSeams.newPostCommitHooks != nil || runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil {
		t.Fatal("sync test env kept sibling init hooks installed during the test")
	}
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times, want 0", *calls)
	}
}

// TestSyncProjectIsolation checks sync state, invalid targets and events are scoped to one project for shared targets and branches.
func TestSyncProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newWi2SyncEnvWith(t, 71, db, func(_ *Config, gh *wi2SyncGitHub) {
		gh.setBranch("main", "head-a0")
	})
	envB := newWi2SyncEnvWith(t, 72, db, func(_ *Config, gh *wi2SyncGitHub) {
		gh.setBranch("main", "head-b0")
	})
	envA.seedTarget(t, "main", "head-a0")
	envB.seedTarget(t, "main", "head-b0")
	envA.gh.setBranch("main", "head-a1")
	envB.gh.setBranch("main", "head-b1")

	respA, err := envA.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Sync A: %v", err)
	}
	eventsA := envA.events(t, "main")
	if len(eventsA) != 1 || eventsA[0].Type != "target_changed_externally" || eventsA[0].PreviousHead != "head-a0" || eventsA[0].NewHead != "head-a1" {
		t.Fatalf("events A = %+v, want one head-a0 -> head-a1 event", eventsA)
	}
	if respA.Cursor != eventsA[0].ID {
		t.Fatalf("Sync A cursor = %d, want event id %d", respA.Cursor, eventsA[0].ID)
	}
	rowA := envA.loadTarget(t, "main")
	if rowA.TargetHead != "head-a1" || rowA.LastCursor != eventsA[0].ID || rowA.InvalidAt != nil {
		t.Fatalf("target A after Sync A = %+v", rowA)
	}
	rowB := envB.loadTarget(t, "main")
	if rowB.TargetHead != "head-b0" || rowB.LastCursor != 0 || rowB.InvalidAt != nil {
		t.Fatalf("target B changed by Sync A = %+v", rowB)
	}
	if events := envB.events(t, "main"); len(events) != 0 {
		t.Fatalf("events B after Sync A = %+v, want none", events)
	}

	respB, err := envB.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Sync B: %v", err)
	}
	eventsB := envB.events(t, "main")
	if len(eventsB) != 1 || eventsB[0].PreviousHead != "head-b0" || eventsB[0].NewHead != "head-b1" {
		t.Fatalf("events B = %+v, want one head-b0 -> head-b1 event", eventsB)
	}
	if respB.Cursor != eventsB[0].ID {
		t.Fatalf("Sync B cursor = %d, want event id %d", respB.Cursor, eventsB[0].ID)
	}
	rowB = envB.loadTarget(t, "main")
	if rowB.TargetHead != "head-b1" || rowB.LastCursor != eventsB[0].ID || rowB.InvalidAt != nil {
		t.Fatalf("target B after Sync B = %+v", rowB)
	}
	rowA = envA.loadTarget(t, "main")
	if rowA.TargetHead != "head-a1" || rowA.LastCursor != eventsA[0].ID {
		t.Fatalf("target A changed by Sync B = %+v", rowA)
	}
	if events := envA.events(t, "main"); len(events) != 1 || events[0].NewHead != "head-a1" {
		t.Fatalf("events A after Sync B = %+v, want original A event", events)
	}

	envA.gh.removeBranch("main")
	if _, err := envA.svc.Sync(context.Background(), SyncRequest{Target: "main"}); err == nil {
		t.Fatal("Sync A with missing branch succeeded")
	} else if perr := wi2SyncProblem(t, err); apperr.Status(perr.Code) != http.StatusNotFound {
		t.Fatalf("Sync A missing branch problem = %d, want 404", apperr.Status(perr.Code))
	}
	rowA = envA.loadTarget(t, "main")
	if rowA.InvalidAt == nil {
		t.Fatalf("target A after missing branch = %+v, want invalid_at set", rowA)
	}
	rowB = envB.loadTarget(t, "main")
	if rowB.InvalidAt != nil || rowB.TargetHead != "head-b1" || rowB.LastCursor != eventsB[0].ID {
		t.Fatalf("target B changed by Sync A missing branch = %+v", rowB)
	}
	if events := envB.events(t, "main"); len(events) != 1 {
		t.Fatalf("events B after Sync A missing branch = %+v, want one", events)
	}
	if _, err := envB.svc.Sync(context.Background(), SyncRequest{Target: "main"}); err != nil {
		t.Fatalf("Sync B after Sync A missing branch: %v", err)
	}
	if rowB = envB.loadTarget(t, "main"); rowB.InvalidAt != nil || rowB.TargetHead != "head-b1" {
		t.Fatalf("target B after repeated Sync B = %+v", rowB)
	}
}
