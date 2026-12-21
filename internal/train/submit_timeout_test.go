package train

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type submitTimeoutOutcome struct {
	resp SubmitResponse
	err  error
}

func submitTimeoutAwait(t *testing.T, what string, results <-chan submitTimeoutOutcome, wait time.Duration, release func()) submitTimeoutOutcome {
	t.Helper()
	select {
	case outcome := <-results:
		return outcome
	case <-time.After(wait):
		if release != nil {
			release()
		}
		select {
		case <-results:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("%s did not finish within %s", what, wait)
		return submitTimeoutOutcome{}
	}
}

func submitTimeoutRequireTimedOut(t *testing.T, err error) {
	t.Helper()
	perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
	if perr.Title != "submission timed out" {
		t.Errorf("problem title = %q, want %q", perr.Title, "submission timed out")
	}
}

func submitTimeoutDeadlineContext(t *testing.T) *lockTestManualContext {
	t.Helper()
	ctx := newLockTestManualContext()
	t.Cleanup(func() { ctx.expire(errSubmitTimeLimit) })
	return ctx
}

func submitTimeoutBlockActorTask(t *testing.T, actor *targetActor) func() {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	go func() {
		_ = actor.run(context.Background(), func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "blocking actor task")
	return unblock
}

func submitTimeoutBlockBranchHeadUntilContext(t *testing.T, gh *submitTestGitHub, branch, head string) (entered <-chan struct{}, release func()) {
	t.Helper()
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(unblock)
	gh.setBranchHook(func(ctx context.Context, name string) (string, error, bool) {
		if name != branch {
			return "", nil, false
		}
		enterOnce.Do(func() { close(enteredCh) })
		select {
		case <-ctx.Done():
			return "", ctx.Err(), true
		case <-releaseCh:
			return head, nil, true
		}
	})
	return enteredCh, unblock
}

func newSubmitTimeoutRateLimitServer(t *testing.T, resetAt time.Time, targetHead string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
		_, _ = w.Write([]byte(`{"object":{"sha":"` + targetHead + `"}}`))
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func newSubmitTimeoutGitHubService(t *testing.T, db *gorm.DB, clk *engineTestClock, baseURL string, logs *submitTestLogHandler) *Service {
	t.Helper()
	submitTestUseSeams(t, nil)
	factory, err := github.New(github.Config{
		Owner:   "acme",
		Repo:    "app",
		BaseURL: baseURL,
		Token:   "test-token",
		Now:     clk.Now,
		After:   clk.After,
	})
	if err != nil {
		t.Fatalf("creating GitHub factory: %v", err)
	}
	svc, err := New(Options{
		Project:       submitTestProject(),
		Config:        submitTestConfig(),
		DB:            db,
		Logger:        slog.New(logs),
		Clock:         clk,
		GitHubFactory: factory,
	})
	if err != nil {
		t.Fatalf("creating service with GitHub factory: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := svc.Stop(ctx); err != nil {
			t.Errorf("stopping service: %v", err)
		}
	})
	return svc
}

func submitTimeoutArmUpdateCallback(t *testing.T, db *gorm.DB, name string, nth int32, hook func()) (<-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var count atomic.Int32
	var hookOnce sync.Once
	if err := db.Callback().Update().Before("gorm:update").Register(name, func(*gorm.DB) {
		if count.Add(1) != nth {
			return
		}
		hookOnce.Do(func() {
			hook()
			close(started)
			<-release
		})
	}); err != nil {
		t.Fatalf("registering update callback %s: %v", name, err)
	}
	return started, unblock
}

func submitTimeoutRequireErrorLog(t *testing.T, records []submitTestLogRecord) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("timeout 502 logged %d records, want 1: %#v", len(records), records)
	}
	if records[0].level != slog.LevelError {
		t.Errorf("timeout 502 log level = %s, want ERROR (record %#v)", records[0].level, records[0])
	}
	if value, ok := records[0].attrs["error"]; !ok || value == nil || value == "" {
		t.Errorf("timeout 502 log has empty error attribute: %#v", records[0])
	}
}

// TestSubmitRateLimitDeadlineReturns503 checks a submission waiting for a GitHub
// rate-limit window returns 503 with Retry-After when its time limit expires.
func TestSubmitRateLimitDeadlineReturns503(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	clk := newEngineTestClock()
	db := newStoreTestDB(t)
	server, requests := newSubmitTimeoutRateLimitServer(t, clk.Now().Add(time.Hour), targetHead)
	logs := &submitTestLogHandler{}
	svc := newSubmitTimeoutGitHubService(t, db, clk, server.URL, logs)
	if err := svc.store.createTarget(db, targetRow{
		Repo: svc.repoKey(), Target: "main", TargetHead: targetHead,
		NextBase: targetHead, LastLandedHead: targetHead, Updated: submitTestTime,
	}); err != nil {
		t.Fatalf("creating target row: %v", err)
	}
	svc.submitTimeout = time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan submitTimeoutOutcome, 1)
	started := time.Now()
	go func() {
		resp, err := svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	outcome := submitTimeoutAwait(t, "rate-limited submit", results, 5*time.Second, cancel)
	if elapsed := time.Since(started); elapsed < 800*time.Millisecond {
		t.Errorf("rate-limited submit returned after %v, want at least 800ms while waiting for the 1s limit", elapsed)
	}
	perr := submitCheckProblem(t, outcome.err, http.StatusServiceUnavailable, "rate-limited")
	retryAfterText := perr.Headers["Retry-After"]
	if retryAfterText == "" {
		t.Fatalf("Retry-After header is missing: %+v", perr)
	}
	retryAfter, parseErr := strconv.ParseInt(retryAfterText, 10, 64)
	if parseErr != nil || retryAfter <= 0 || retryAfter > 3600 {
		t.Errorf("Retry-After = %q, want an integer in 1..3600", retryAfterText)
	}
	if got := submitTestCount(t, db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("HTTP requests = %d, want 1", got)
	}
	if records := logs.snapshot(); len(records) != 0 {
		t.Errorf("503 timeout logged %d records, want none: %#v", len(records), records)
	}
}

// TestSubmitCallerDeadlineDuringRateLimitWaitReturnsGitHubError checks a caller
// deadline that ends a rate-limit wait keeps the ordinary GitHub timeout 502
// without Retry-After, unlike the submission time limit's 503 response.
func TestSubmitCallerDeadlineDuringRateLimitWaitReturnsGitHubError(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	clk := newEngineTestClock()
	db := newStoreTestDB(t)
	server, requests := newSubmitTimeoutRateLimitServer(t, clk.Now().Add(time.Hour), targetHead)
	logs := &submitTestLogHandler{}
	svc := newSubmitTimeoutGitHubService(t, db, clk, server.URL, logs)
	if err := svc.store.createTarget(db, targetRow{
		Repo: svc.repoKey(), Target: "main", TargetHead: targetHead,
		NextBase: targetHead, LastLandedHead: targetHead, Updated: submitTestTime,
	}); err != nil {
		t.Fatalf("creating target row: %v", err)
	}
	svc.submitTimeout = time.Minute

	ctx := newLockTestManualContext()
	t.Cleanup(func() { ctx.expire(context.DeadlineExceeded) })
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	clk.waitAfter(t)
	ctx.expire(context.DeadlineExceeded)
	outcome := submitTimeoutAwait(t, "caller-deadline submit", results, 2*time.Second, nil)
	perr := submitCheckProblem(t, outcome.err, http.StatusBadGateway, "github-error")
	if perr.Title != "GitHub request failed" || perr.Detail != "GitHub request timed out" {
		t.Errorf("problem title/detail = %q/%q, want GitHub request failed/GitHub request timed out", perr.Title, perr.Detail)
	}
	if got := perr.Headers["Retry-After"]; got != "" {
		t.Errorf("Retry-After = %q, want none", got)
	}
	if got := submitTestCount(t, db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("HTTP requests = %d, want 1", got)
	}
	if records := logs.snapshot(); len(records) != 0 {
		t.Errorf("caller-deadline 502 logged %d records, want none: %#v", len(records), records)
	}
}

// TestActorForCallerDeadlineDuringRateLimitWaitReturnsGitHubError checks a
// registration path's caller deadline during a rate-limit wait returns 502
// github-error without Retry-After.
func TestActorForCallerDeadlineDuringRateLimitWaitReturnsGitHubError(t *testing.T) {
	targetHead := submitTestSHA('1')
	clk := newEngineTestClock()
	db := newStoreTestDB(t)
	server, requests := newSubmitTimeoutRateLimitServer(t, clk.Now().Add(time.Hour), targetHead)
	logs := &submitTestLogHandler{}
	svc := newSubmitTimeoutGitHubService(t, db, clk, server.URL, logs)
	if _, err := svc.githubFor("integ/side").BranchHead(context.Background(), "integ/side"); err != nil {
		t.Fatalf("priming rate limit window: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("priming HTTP requests = %d, want 1", got)
	}

	ctx := newLockTestManualContext()
	t.Cleanup(func() { ctx.expire(context.DeadlineExceeded) })
	done := make(chan error, 1)
	go func() {
		_, perr := svc.actorFor(ctx, "integ/side", targetAutoRegister)
		if perr == nil {
			done <- nil
			return
		}
		done <- perr
	}()
	clk.waitAfter(t)
	ctx.expire(context.DeadlineExceeded)
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("actorFor did not return after caller deadline")
	}
	if err == nil {
		t.Fatal("actorFor succeeded, want GitHub timeout")
	}
	perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
	if perr.Title != "GitHub request failed" || perr.Detail != "GitHub request timed out" {
		t.Errorf("problem title/detail = %q/%q, want GitHub request failed/GitHub request timed out", perr.Title, perr.Detail)
	}
	if got := perr.Headers["Retry-After"]; got != "" {
		t.Errorf("Retry-After = %q, want none", got)
	}
	if got := submitTestCount(t, db, "train_targets"); got != 0 {
		t.Errorf("targets = %d, want 0", got)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("HTTP requests = %d, want 1", got)
	}
	svc.regMu.Lock()
	regLocks := len(svc.regLocks)
	svc.regMu.Unlock()
	if regLocks != 0 {
		t.Errorf("registration locks remaining = %d, want 0", regLocks)
	}
	if records := logs.snapshot(); len(records) != 0 {
		t.Errorf("caller-deadline registration logged %d records, want none: %#v", len(records), records)
	}
}

// TestSubmitBranchHeadDeadlineReturnsTimedOut checks a submission whose
// BranchHead read blocks past the time limit returns the unified 502 timeout
// problem once.
func TestSubmitBranchHeadDeadlineReturnsTimedOut(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	branch := "train/main/seg"
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", targetHead)
	env.svc.submitTimeout = time.Minute
	entered, release := submitTimeoutBlockBranchHeadUntilContext(t, env.gh, branch, head)

	ctx := submitTimeoutDeadlineContext(t)
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	actorTestWaitSignal(t, entered, "blocked branch head read")
	ctx.expire(errSubmitTimeLimit)
	outcome := submitTimeoutAwait(t, "blocked branch head submit", results, 2*time.Second, release)
	submitTimeoutRequireTimedOut(t, outcome.err)
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 0 {
		t.Errorf("events = %d, want 0", got)
	}
	submitTimeoutRequireErrorLog(t, env.logs.snapshot())
}

// TestSubmitRegistrationLockDeadlineReturnsTimedOut checks waiting for a
// registration lock held by another request maps a time-limit expiry to 502.
func TestSubmitRegistrationLockDeadlineReturnsTimedOut(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	branch := "train/main/seg"
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch(branch, head)
	env.svc.submitTimeout = time.Minute

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	env.gh.setBranchHook(func(ctx context.Context, name string) (string, error, bool) {
		if name != "main" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return targetHead, nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_, _ = env.svc.actorFor(context.Background(), "main", targetAutoRegister)
	}()
	actorTestWaitSignal(t, entered, "registration lock holder to reach GitHub")
	releaseAll := func() {
		unblock()
		select {
		case <-holderDone:
		case <-time.After(5 * time.Second):
		}
	}

	ctx := submitTimeoutDeadlineContext(t)
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	submitTestWaitFor(t, "submit waiting for registration lock", func() bool {
		env.svc.regMu.Lock()
		defer env.svc.regMu.Unlock()
		lock := env.svc.regLocks["main"]
		return lock != nil && lock.lock.held() && lock.refs == 2
	})
	select {
	case outcome := <-results:
		releaseAll()
		t.Fatalf("submit returned before context deadline: %+v", outcome)
	default:
	}
	ctx.expire(errSubmitTimeLimit)
	outcome := submitTimeoutAwait(t, "submit waiting for registration lock", results, 2*time.Second, releaseAll)
	submitTimeoutRequireTimedOut(t, outcome.err)
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	releaseAll()
}

// TestSubmitWaitingRegistrationLockHeldByRateLimitWaiterReturnsTimedOut checks
// a submit waiting for a registration lock whose holder waits for a rate-limit
// window returns 502, not 503.
func TestSubmitWaitingRegistrationLockHeldByRateLimitWaiterReturnsTimedOut(t *testing.T) {
	targetHead := submitTestSHA('1')
	clk := newEngineTestClock()
	db := newStoreTestDB(t)
	server, _ := newSubmitTimeoutRateLimitServer(t, clk.Now().Add(time.Hour), targetHead)
	logs := &submitTestLogHandler{}
	svc := newSubmitTimeoutGitHubService(t, db, clk, server.URL, logs)
	if _, err := svc.githubFor("integ/side").BranchHead(context.Background(), "integ/side"); err != nil {
		t.Fatalf("priming rate limit window: %v", err)
	}
	svc.submitTimeout = time.Minute

	holderCtx, holderCancel := context.WithCancel(context.Background())
	t.Cleanup(holderCancel)
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_, _ = svc.actorFor(holderCtx, "integ/side", targetAutoRegister)
	}()
	clk.waitAfter(t)
	svc.regMu.Lock()
	lock := svc.regLocks["integ/side"]
	held := lock != nil && lock.lock.held()
	svc.regMu.Unlock()
	if !held {
		holderCancel()
		t.Fatal("registration lock holder did not hold the registration lock while waiting for the rate limit")
	}

	ctx := submitTimeoutDeadlineContext(t)
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := svc.Submit(ctx, SubmitRequest{
			Target: "integ/side", Branch: "train/integ/side/seg", Head: submitTestSHA('2'),
			Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	submitTestWaitFor(t, "registration lock while submit waits", func() bool {
		svc.regMu.Lock()
		defer svc.regMu.Unlock()
		lock := svc.regLocks["integ/side"]
		return lock != nil && lock.lock.held() && lock.refs == 2
	})
	select {
	case outcome := <-results:
		holderCancel()
		t.Fatalf("submit returned before context deadline: %+v", outcome)
	default:
	}
	ctx.expire(errSubmitTimeLimit)
	outcome := submitTimeoutAwait(t, "submit waiting behind rate-limited registration", results, 2*time.Second, nil)
	submitTimeoutRequireTimedOut(t, outcome.err)
	if got := submitTestCount(t, db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	submitTimeoutRequireErrorLog(t, logs.snapshot())
	submitTestWaitFor(t, "registration lock holder refs 1", func() bool {
		svc.regMu.Lock()
		defer svc.regMu.Unlock()
		lock := svc.regLocks["integ/side"]
		return lock != nil && lock.refs == 1
	})
	holderCancel()
	select {
	case <-holderDone:
	case <-time.After(2 * time.Second):
		t.Fatal("registration lock holder did not return after cancel")
	}
	if got := submitTestCount(t, db, "train_targets"); got != 0 {
		t.Errorf("targets = %d, want 0", got)
	}
}

// TestSubmitFetchDeadlineReturnsTimedOut checks a time-limit expiry while the
// external linear-history fetch/validation is blocked returns 502 and accepts
// no segment after the validation unblocks.
func TestSubmitFetchDeadlineReturnsTimedOut(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	branch := "train/main/seg"
	entered := make(chan struct{})
	var enterOnce sync.Once
	ext := &submitTestExternal{
		validateFn: func(ctx context.Context, _ external.ProjectID, _, _ string) (external.LinearState, error) {
			enterOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", targetHead)
	env.svc.submitTimeout = time.Minute

	ctx := submitTimeoutDeadlineContext(t)
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	actorTestWaitSignal(t, entered, "blocked linear validation fetch")
	ctx.expire(errSubmitTimeLimit)
	outcome := submitTimeoutAwait(t, "blocked fetch submit", results, 2*time.Second, nil)
	submitTimeoutRequireTimedOut(t, outcome.err)
	if records := ext.records(); len(records) != 1 {
		t.Errorf("ValidateSegmentLinear calls = %d, want 1", len(records))
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 0 {
		t.Errorf("events = %d, want 0", got)
	}
	submitTimeoutRequireErrorLog(t, env.logs.snapshot())
}

// TestSubmitQueuedDeadlineReturnsTimedOutAndRetryAccepted checks a submission
// expiring in the actor queue is withdrawn, leaves no state, and can be retried.
func TestSubmitQueuedDeadlineReturnsTimedOutAndRetryAccepted(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	branch := "train/main/seg"
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch(branch, head)
	actor := submitRegisterTarget(t, env, "main", targetHead)
	env.svc.submitTimeout = time.Minute
	release := submitTimeoutBlockActorTask(t, actor)
	req := SubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: targetHead, RequestedBy: "dev",
	}
	ctx := submitTimeoutDeadlineContext(t)
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, req)
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	actorTestWaitPending(t, actor, 2)
	select {
	case outcome := <-results:
		release()
		t.Fatalf("queued submit returned before context deadline: %+v", outcome)
	default:
	}
	ctx.expire(errSubmitTimeLimit)
	outcome := submitTimeoutAwait(t, "queued submit", results, 2*time.Second, release)
	submitTimeoutRequireTimedOut(t, outcome.err)
	submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0 while actor is blocked", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 0 {
		t.Errorf("events = %d, want 0 while actor is blocked", got)
	}
	release()
	submitWaitIdle(t, env)
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0 after actor released withdrawn task", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 0 {
		t.Errorf("events = %d, want 0 after actor released withdrawn task", got)
	}

	env.svc.submitTimeout = 5 * time.Second
	retry, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("retrying same submit after timeout: %v", err)
	}
	if retry.State != "accepted" || retry.SegmentID == 0 {
		t.Errorf("retry response = %+v, want accepted segment", retry)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 1 {
		t.Errorf("segments after retry = %d, want 1", got)
	}
}

// TestSubmitWriteTransactionOutlivesDeadlineReturnsAccepted checks a write
// transaction already started finishes and returns the accepted result.
func TestSubmitWriteTransactionOutlivesDeadlineReturnsAccepted(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	branch := "train/main/seg"
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", targetHead)
	env.svc.submitTimeout = time.Minute
	ctx := submitTimeoutDeadlineContext(t)
	started, unblock := submitTimeoutArmUpdateCallback(t, env.db, "test:submit_timeout_write_tx", 1, func() {
		ctx.expire(errSubmitTimeLimit)
	})
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	actorTestWaitSignal(t, started, "submit write transaction")
	time.Sleep(50 * time.Millisecond)
	unblock()
	outcome := submitTimeoutAwait(t, "write transaction submit", results, 5*time.Second, unblock)
	if outcome.err != nil {
		t.Fatalf("submit whose write transaction started before timeout returned %v, want success", outcome.err)
	}
	if outcome.resp.State != "accepted" || outcome.resp.SegmentID == 0 {
		t.Errorf("submit response = %+v, want accepted segment", outcome.resp)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 1 {
		t.Errorf("segments = %d, want 1", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 1 {
		t.Errorf("events = %d, want 1", got)
	}
}

// TestSubmitUrgentGitFailureReturnsGitHubErrorWithoutExtensions checks urgent
// mode includes no conflict extensions when linear validation fails.
func TestSubmitUrgentGitFailureReturnsGitHubErrorWithoutExtensions(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	ext := &submitTestExternal{
		validateFn: func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return "", errors.New("git execution failed")
		},
	}
	env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch("train/main/urgent", head)
	submitRegisterTarget(t, env, "main", targetHead)
	_, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: head, Base: targetHead,
		RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
	})
	perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
	if perr.Title != "linear validation failed" || perr.Detail != "could not validate linear history" {
		t.Errorf("problem title/detail = %q/%q, want linear validation failed/could not validate linear history", perr.Title, perr.Detail)
	}
	if len(perr.Ext) != 0 {
		t.Errorf("urgent git failure extensions = %v, want none", perr.Ext)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	if got := submitTestCount(t, env.db, "train_events"); got != 0 {
		t.Errorf("events = %d, want 0", got)
	}
}

// TestSubmitCanceledDuringGitHubReadLogsInfo checks caller cancellation keeps
// its existing problem and writes one INFO log.
func TestSubmitCanceledDuringGitHubReadLogsInfo(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", targetHead)
	env.gh.setBranch("train/main/seg", head)
	submitRegisterTarget(t, env, "main", targetHead)
	entered := make(chan struct{})
	var enterOnce sync.Once
	env.gh.setBranchHook(func(ctx context.Context, name string) (string, error, bool) {
		if name != "main" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		<-ctx.Done()
		return "", ctx.Err(), true
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan submitTimeoutOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(ctx, SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: targetHead, RequestedBy: "dev",
		})
		results <- submitTimeoutOutcome{resp: resp, err: err}
	}()
	actorTestWaitSignal(t, entered, "blocked branch head read")
	cancel()
	outcome := submitTimeoutAwait(t, "canceled submit", results, 2*time.Second, nil)
	perr := submitCheckProblem(t, outcome.err, http.StatusBadGateway, "github-error")
	if perr.Title != "GitHub request failed" || perr.Detail != "GitHub request was canceled" {
		t.Errorf("problem title/detail = %q/%q, want GitHub request failed/GitHub request was canceled", perr.Title, perr.Detail)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments = %d, want 0", got)
	}
	records := env.logs.snapshot()
	if len(records) != 1 {
		t.Fatalf("canceled submit logged %d records, want 1: %#v", len(records), records)
	}
	if records[0].level != slog.LevelInfo || records[0].msg != "train request canceled by caller" {
		t.Errorf("canceled submit log = %#v, want INFO train request canceled by caller", records[0])
	}
}

// TestActorForSubmitTimeLimitReturnsBadGateway checks registration time-limit
// failures map to 502 submission timed out rather than 500.
func TestActorForSubmitTimeLimitReturnsBadGateway(t *testing.T) {
	t.Run("registration branch head read", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		entered := make(chan struct{})
		var enterOnce sync.Once
		env.gh.setBranchHook(func(ctx context.Context, name string) (string, error, bool) {
			if name != "main" {
				return "", nil, false
			}
			enterOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return "", ctx.Err(), true
		})
		ctx := submitTimeoutDeadlineContext(t)
		done := make(chan error, 1)
		go func() {
			_, perr := env.svc.actorFor(ctx, "main", targetAutoRegister)
			if perr == nil {
				done <- nil
				return
			}
			done <- perr
		}()
		actorTestWaitSignal(t, entered, "registration branch head read")
		ctx.expire(errSubmitTimeLimit)
		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("actorFor did not return after time limit")
		}
		submitTimeoutRequireTimedOut(t, err)
		if got := submitTestCount(t, env.db, "train_targets"); got != 0 {
			t.Errorf("targets = %d, want 0", got)
		}
		submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	})

	t.Run("registration github error kind", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		entered := make(chan struct{})
		var enterOnce sync.Once
		env.gh.setBranchHook(func(ctx context.Context, name string) (string, error, bool) {
			if name != "main" {
				return "", nil, false
			}
			enterOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return "", &github.Error{Kind: github.GitHub, Status: 0, Message: "GitHub request timed out"}, true
		})
		ctx := submitTimeoutDeadlineContext(t)
		done := make(chan error, 1)
		go func() {
			_, perr := env.svc.actorFor(ctx, "main", targetAutoRegister)
			if perr == nil {
				done <- nil
				return
			}
			done <- perr
		}()
		actorTestWaitSignal(t, entered, "registration branch head read")
		ctx.expire(errSubmitTimeLimit)
		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("actorFor did not return after time limit")
		}
		submitTimeoutRequireTimedOut(t, err)
		submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	})

	t.Run("registration lock wait", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		unlock, err := env.svc.lockTargetRegistration(context.Background(), "main")
		if err != nil {
			t.Fatalf("holding registration lock: %v", err)
		}
		defer unlock()
		env.svc.regMu.Lock()
		entry := env.svc.regLocks["main"]
		env.svc.regMu.Unlock()
		if entry == nil {
			t.Fatal("registration lock entry missing after lock")
		}
		ctx := submitTimeoutDeadlineContext(t)
		done := make(chan error, 1)
		go func() {
			_, perr := env.svc.actorFor(ctx, "main", targetAutoRegister)
			if perr == nil {
				done <- nil
				return
			}
			done <- perr
		}()
		lockTestWaitForWaiters(t, entry.lock, 1)
		ctx.expire(errSubmitTimeLimit)
		var waitErr error
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("actorFor did not return after time limit")
		}
		submitTimeoutRequireTimedOut(t, waitErr)
		submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	})

	t.Run("registration baseline commit queued", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", targetHead)
		if err := env.svc.store.createTarget(env.db, targetRow{
			Repo: env.svc.repoKey(), Target: "main", Updated: submitTestTime,
		}); err != nil {
			t.Fatalf("creating target row without baseline: %v", err)
		}
		actor, err := env.svc.ensureActor("main")
		if err != nil {
			t.Fatalf("ensuring actor: %v", err)
		}
		release := submitTimeoutBlockActorTask(t, actor)
		ctx := submitTimeoutDeadlineContext(t)
		done := make(chan error, 1)
		go func() {
			_, perr := env.svc.actorFor(ctx, "main", targetAutoRegister)
			if perr == nil {
				done <- nil
				return
			}
			done <- perr
		}()
		actorTestWaitPending(t, actor, 2)
		ctx.expire(errSubmitTimeLimit)
		var waitErr error
		select {
		case waitErr = <-done:
		case <-time.After(2 * time.Second):
			release()
			t.Fatal("actorFor did not return after time limit")
		}
		release()
		submitTimeoutRequireTimedOut(t, waitErr)
		submitTimeoutRequireErrorLog(t, env.logs.snapshot())
	})
}

// TestRegistrationTargetMissingSubmitTimeLimitReturnsBadGateway checks the
// target-missing commit path maps a time-limit expiry to 502 rather than 500.
func TestRegistrationTargetMissingSubmitTimeLimitReturnsBadGateway(t *testing.T) {
	targetHead := submitTestSHA('1')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	actor, err := env.svc.ensureActor("main")
	if err != nil {
		t.Fatalf("ensuring actor: %v", err)
	}
	release := submitTimeoutBlockActorTask(t, actor)
	ctx := submitTimeoutDeadlineContext(t)
	row := targetRow{
		Repo: env.svc.repoKey(), Target: "main", TargetHead: targetHead,
		NextBase: targetHead, LastLandedHead: targetHead, Updated: submitTestTime,
	}
	done := make(chan error, 1)
	go func() {
		_, perr := env.svc.registrationTargetMissing(ctx, "main", true, row, submitTestTime)
		if perr == nil {
			done <- nil
			return
		}
		done <- perr
	}()
	actorTestWaitPending(t, actor, 2)
	ctx.expire(errSubmitTimeLimit)
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("registrationTargetMissing did not return after time limit")
	}
	release()
	submitTimeoutRequireTimedOut(t, waitErr)
	submitTimeoutRequireErrorLog(t, env.logs.snapshot())
}
