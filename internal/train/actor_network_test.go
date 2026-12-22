package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

const actorNetworkWait = 2 * time.Second

type actorNetworkTestEnv struct {
	*tickTestEnv
	net   *actorNetworkGitHub
	clock *wi2SyncClock
}

type actorNetworkExternal struct {
	*submitTestExternal
}

func (e *actorNetworkExternal) SegmentDiffFiles(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
	return []string{}, nil
}

func (e *actorNetworkExternal) LocalCommitRelation(_ context.Context, _ external.ProjectID, _, _ string) (external.CommitRelation, error) {
	return "", errLocalAncestryUnavailable
}

type actorNetworkGitHub struct {
	*breakageTestGitHub

	closedRequests  []int
	deletedBranches []string
	cancelledRuns   []int64
	rerunCalls      []int64
	ensureCalls     int
	ensureRequests  []github.CheckRequest
	findCalls       int
	runnerStatus    github.RunnerStatus
	inProgress      int
}

var _ github.Client = (*actorNetworkGitHub)(nil)

func newActorNetworkGitHub(base *tickTestGitHub) *actorNetworkGitHub {
	return &actorNetworkGitHub{
		breakageTestGitHub: newBreakageTestGitHub(base),
		runnerStatus:       github.RunnerStatus{ByLabel: map[string]github.LabelCount{}},
	}
}

func (g *actorNetworkGitHub) setCommitStatuses(sha string, statuses ...github.CommitStatus) {
	g.mu.Lock()
	g.statuses[sha] = append([]github.CommitStatus(nil), statuses...)
	g.mu.Unlock()
}

func (g *actorNetworkGitHub) setRunnerStatus(status github.RunnerStatus) {
	g.mu.Lock()
	g.runnerStatus = status
	g.mu.Unlock()
}

func (g *actorNetworkGitHub) closedCheckRequests() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int(nil), g.closedRequests...)
}

func (g *actorNetworkGitHub) deletedBranchCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.deletedBranches...)
}

func (g *actorNetworkGitHub) cancelledRunCalls() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.cancelledRuns...)
}

func (g *actorNetworkGitHub) rerunFailedJobsCalls() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.rerunCalls...)
}

func (g *actorNetworkGitHub) ensureCheckRequestCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ensureCalls
}

func (g *actorNetworkGitHub) WorkflowRun(ctx context.Context, runID int64) (github.WorkflowRun, error) {
	if err := ctx.Err(); err != nil {
		return github.WorkflowRun{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, runs := range g.workflowRuns {
		for _, run := range runs {
			if run.ID == runID {
				return run, nil
			}
		}
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: http.StatusNotFound, Message: "workflow run not found"}
}

func (g *actorNetworkGitHub) WorkflowRunAttempt(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error) {
	if err := ctx.Err(); err != nil {
		return github.WorkflowRun{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, runs := range g.workflowRuns {
		for _, run := range runs {
			if run.ID == runID && run.RunAttempt == attempt {
				return run, nil
			}
		}
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: http.StatusNotFound, Message: "workflow run attempt not found"}
}

func (g *actorNetworkGitHub) InProgressJobs(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inProgress, nil
}

func (g *actorNetworkGitHub) Runners(ctx context.Context, _ []string) (github.RunnerStatus, error) {
	if err := ctx.Err(); err != nil {
		return github.RunnerStatus{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runnerStatus, nil
}

func (g *actorNetworkGitHub) FindCheckRequest(ctx context.Context, headBranch, baseBranch string) (github.CheckRequestRef, bool, error) {
	if err := ctx.Err(); err != nil {
		return github.CheckRequestRef{}, false, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.findCalls++
	return github.CheckRequestRef{}, false, nil
}

func (g *actorNetworkGitHub) EnsureCheckRequest(ctx context.Context, req github.CheckRequest) (github.CheckRequestRef, error) {
	if err := ctx.Err(); err != nil {
		return github.CheckRequestRef{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureCalls++
	g.ensureRequests = append(g.ensureRequests, req)
	number := 100 + g.ensureCalls
	return github.CheckRequestRef{
		Number:  number,
		URL:     fmt.Sprintf("https://example.test/pr/%d", number),
		HeadSHA: req.HeadSHA,
	}, nil
}

func (g *actorNetworkGitHub) CloseCheckRequest(ctx context.Context, number int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	g.closedRequests = append(g.closedRequests, number)
	g.mu.Unlock()
	return nil
}

func (g *actorNetworkGitHub) DeleteBranch(ctx context.Context, branch string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	g.deletedBranches = append(g.deletedBranches, branch)
	g.mu.Unlock()
	g.removeBranch(branch)
	return nil
}

func (g *actorNetworkGitHub) RerunFailedJobs(ctx context.Context, runID int64) (github.Rerun, error) {
	if err := ctx.Err(); err != nil {
		return github.Rerun{}, err
	}
	g.mu.Lock()
	g.rerunCalls = append(g.rerunCalls, runID)
	g.mu.Unlock()
	return github.Rerun{RunID: runID}, nil
}

func (g *actorNetworkGitHub) CancelRun(ctx context.Context, runID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	g.cancelledRuns = append(g.cancelledRuns, runID)
	g.mu.Unlock()
	return nil
}

func actorNetworkUseFullSeams(t *testing.T) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = runtimeTestSkeletonSeams()
	registerActionArbiterSeams()
	runtimeSeams.registerCheckActions = registerCheckActions
	runtimeSeams.stages = checkLifecycleStages{}
	registerTickPipelineSeams()
	runtimeSeams.runTick = (*targetActor).runActorTick
	runtimeSeams.tryTick = (*targetActor).tryActorTick
	registerPostCommitHooks()
	registerCleanupLoopSeam()
	registerRunFollowerSeam()
	runtimeSeams.newStatusSource = newDefaultStatusSource
	t.Cleanup(func() { runtimeSeams = saved })
}

func newActorNetworkEnvCore(t *testing.T, project external.Project, cfg Config, clk *wi2SyncClock, gh github.Client, baseGH *tickTestGitHub, ext external.Service) *actorNetworkTestEnv {
	t.Helper()
	actorNetworkUseFullSeams(t)
	if baseGH == nil {
		baseGH = newTickTestGitHub()
	}
	db := newWALStoreTestDB(t)
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: ext,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("creating actor network test service: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return &actorNetworkTestEnv{
		tickTestEnv: &tickTestEnv{
			t:       t,
			svc:     svc,
			db:      db,
			gh:      baseGH,
			clk:     newTickTestClock(),
			repo:    svc.repoKey(),
			project: project,
		},
		clock: clk,
	}
}

func newActorNetworkEnv(t *testing.T, configure func(*Config, *actorNetworkGitHub)) *actorNetworkTestEnv {
	t.Helper()
	cfg := submitTestConfig()
	baseGH := newTickTestGitHub()
	net := newActorNetworkGitHub(baseGH)
	if configure != nil {
		configure(&cfg, net)
	}
	clk := newWi2SyncClock(tickTestBase)
	env := newActorNetworkEnvCore(t, submitTestProject(), cfg, clk, net, baseGH, &actorNetworkExternal{submitTestExternal: &submitTestExternal{}})
	env.net = net
	return env
}

func actorNetworkWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(actorNetworkWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func actorNetworkBlockBranch(branch, head string, entered chan<- struct{}) (func(context.Context, string) (string, error, bool), func()) {
	var enteredOnce sync.Once
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	hook := func(ctx context.Context, called string) (string, error, bool) {
		if called != branch {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-releaseCh:
			return head, nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	}
	return hook, release
}

func actorNetworkRunWithin(t *testing.T, limit time.Duration, release func(), name string, fn func() error) {
	t.Helper()
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("%s returned error after %s: %v", name, elapsed, err)
		}
		if elapsed > limit {
			t.Fatalf("%s returned success after %s, want within %s", name, elapsed, limit)
		}
	case <-time.After(limit):
		release()
		select {
		case err := <-done:
			t.Fatalf("%s did not return within %s (returned after %s, err=%v)", name, limit, time.Since(started), err)
		case <-time.After(tickTestTimeout):
			t.Fatalf("%s did not return even after releasing the tick", name)
		}
	}
}

func actorNetworkWaitTickDone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("TickNow after release: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("TickNow did not finish after release")
	}
}

func actorNetworkStartBlockedTick(t *testing.T, env *actorNetworkTestEnv, target, head string) (func(), <-chan error) {
	t.Helper()
	entered := make(chan struct{})
	hook, releaseFn := actorNetworkBlockBranch(target, head, entered)
	t.Cleanup(releaseFn)
	env.gh.setBranchHook(hook)
	done := make(chan error, 1)
	go func() {
		done <- env.svc.TickNow(context.Background(), target)
	}()
	actorNetworkWaitSignal(t, entered, "tick target BranchHead")
	return releaseFn, done
}

func actorNetworkPauseTarget(t *testing.T, env *actorNetworkTestEnv, target string) {
	t.Helper()
	row := env.loadTarget(target)
	since := tickTestBase
	row.Paused = true
	row.PausedSince = &since
	row.PausedReason = "existing pause"
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("seeding paused target %s: %v", target, err)
	}
}

func actorNetworkSeedFailedRun(t *testing.T, env *actorNetworkTestEnv, segmentID, githubRunID int64) {
	t.Helper()
	ended := tickTestBase
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: githubRunID,
		RunAttempt:  1,
		URL:         "https://example.test/runs/" + strconv.FormatInt(githubRunID, 10),
		Verdict:     "failed",
		Conclusion:  "failure",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestFail"]`,
		Ended:       &ended,
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		t.Fatalf("seeding run %d: %v", githubRunID, err)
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
	if err := env.svc.store.insertFailure(env.db, env.repo, segmentID, failure, `[]`, 0); err != nil {
		t.Fatalf("seeding failure for segment %d: %v", segmentID, err)
	}
}

func actorNetworkBranchHeadCount(gh *tickTestGitHub, branch string) int {
	count := 0
	for _, called := range gh.branchHeads() {
		if called == branch {
			count++
		}
	}
	return count
}

func actorNetworkWaitActorIdle(t *testing.T, env *actorNetworkTestEnv, target string) {
	t.Helper()
	deadline := time.Now().Add(actorNetworkWait)
	for {
		actor, ok := env.svc.actorByTarget(target)
		if !ok {
			return
		}
		actor.mu.Lock()
		pending := actor.pending
		active := actor.activeCommits
		actor.mu.Unlock()
		if pending == 0 && active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for actor %s tasks to drain: pending=%d active=%d", target, pending, active)
		}
		time.Sleep(time.Millisecond)
	}
}

func actorNetworkRequireTimeout(t *testing.T, err error, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: Sync succeeded, want timeout %d", label, http.StatusGatewayTimeout)
	}
	var carrier interface {
		Problem() speedhttp.Problem
	}
	if !errors.As(err, &carrier) {
		t.Fatalf("%s: error %T does not expose a problem document", label, err)
	}
	problem := carrier.Problem()
	code := problem.Type
	if idx := strings.LastIndex(code, ":"); idx >= 0 {
		code = code[idx+1:]
	}
	if code != string(errorCodeTimeout) || problem.Status != http.StatusGatewayTimeout {
		t.Fatalf("%s: problem = %s/%d, want timeout/%d", label, problem.Type, problem.Status, http.StatusGatewayTimeout)
	}
}

// TestActionsReturnWhileTickReadsTargetHead checks that actions do not wait behind a tick blocked in a GitHub request and that their effects persist after the tick finishes.
func TestActionsReturnWhileTickReadsTargetHead(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		env.seedBaselineTarget("main", "head-main", tickTestBase)
		branch := "train/main/tick-read-cancel"
		seg := env.seedSegment("main", branch, "base-"+branch, "seg-head", "accepted", nil)
		env.gh.setBranch(branch, seg.Head)
		release, tickDone := actorNetworkStartBlockedTick(t, env, "main", "head-main")

		var resp CancelResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Cancel", func() error {
			var err error
			resp, err = env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
			return err
		})
		if len(resp.VoidedSegments) != 1 || resp.VoidedSegments[0] != seg.ID {
			t.Errorf("Cancel voided_segments = %v, want [%d]", resp.VoidedSegments, seg.ID)
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" {
			t.Errorf("segment state after Cancel = %q, want voided", got.State)
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
		if got := env.loadSegment(seg.ID); got.State != "voided" {
			t.Errorf("segment state after tick finished = %q, want voided", got.State)
		}
	})

	t.Run("pause", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		env.seedBaselineTarget("main", "head-main", tickTestBase)
		release, tickDone := actorNetworkStartBlockedTick(t, env, "main", "head-main")

		var resp PauseResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Pause", func() error {
			var err error
			resp, err = env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
			return err
		})
		if resp.State != "paused" {
			t.Errorf("Pause state = %q, want paused", resp.State)
		}
		if row := env.loadTarget("main"); !row.Paused {
			t.Error("target is not paused after Pause returned")
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
		if row := env.loadTarget("main"); !row.Paused {
			t.Error("target pause was reverted after the tick finished")
		}
	})

	t.Run("resume", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		env.seedBaselineTarget("main", "head-main", tickTestBase)
		actorNetworkPauseTarget(t, env, "main")
		release, tickDone := actorNetworkStartBlockedTick(t, env, "main", "head-main")

		var resp ResumeResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Resume", func() error {
			var err error
			resp, err = env.svc.Resume(context.Background(), ResumeRequest{Target: "main", RequestedBy: "ops"})
			return err
		})
		if resp.State != "running" {
			t.Errorf("Resume state = %q, want running", resp.State)
		}
		if row := env.loadTarget("main"); row.Paused {
			t.Error("target is still paused after Resume returned")
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
		if row := env.loadTarget("main"); row.Paused {
			t.Error("target resume was reverted after the tick finished")
		}
	})

	t.Run("retry", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		env.seedBaselineTarget("main", "head-main", tickTestBase)
		branch := "train/main/tick-read-retry"
		seg := env.seedSegment("main", branch, "base-"+branch, "seg-head", "failed", nil)
		actorNetworkSeedFailedRun(t, env, seg.ID, 501)
		env.gh.setBranch(branch, seg.Head)
		release, tickDone := actorNetworkStartBlockedTick(t, env, "main", "head-main")

		var resp RetryResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Retry", func() error {
			var err error
			resp, err = env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
			return err
		})
		if resp.State != "checking" {
			t.Errorf("Retry state = %q, want checking", resp.State)
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
		got := env.loadSegment(seg.ID)
		if got.State != "checking" || got.FailedAt != nil {
			t.Errorf("segment after Retry and tick = state %q failed_at %v, want checking with no failed_at", got.State, got.FailedAt)
		}
	})

	t.Run("accept", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		env.seedBaselineTarget("main", "head-main", tickTestBase)
		branch := "train/main/tick-read-accept"
		seg := env.seedSegment("main", branch, "base-"+branch, "seg-head", "failed", nil)
		actorNetworkSeedFailedRun(t, env, seg.ID, 502)
		env.gh.setBranch(branch, seg.Head)
		release, tickDone := actorNetworkStartBlockedTick(t, env, "main", "head-main")

		var resp AcceptResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Accept", func() error {
			var err error
			resp, err = env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "known failure", RequestedBy: "ops"})
			return err
		})
		if resp.State != "passed" {
			t.Errorf("Accept state = %q, want passed", resp.State)
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
		got := env.loadSegment(seg.ID)
		if got.State != "passed" || !got.AcceptedFailure || got.FailedAt != nil {
			t.Errorf("segment after Accept and tick = state %q accepted_failure %v failed_at %v, want passed accepted failure without failed_at", got.State, got.AcceptedFailure, got.FailedAt)
		}
	})

	t.Run("submit", func(t *testing.T) {
		base := submitTestSHA('a')
		head := submitTestSHA('b')
		branch := "train/main/tick-read-submit"
		env := newActorNetworkEnv(t, func(_ *Config, gh *actorNetworkGitHub) {
			gh.setBranch("main", base)
			gh.setBranch(branch, head)
		})
		env.seedBaselineTarget("main", base, tickTestBase)

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		var mainCalls atomic.Int32
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			if mainCalls.Add(1) > 1 {
				return base, nil, true
			}
			close(entered)
			select {
			case <-releaseCh:
				return base, nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		})
		tickDone := make(chan error, 1)
		go func() {
			tickDone <- env.svc.TickNow(context.Background(), "main")
		}()
		actorNetworkWaitSignal(t, entered, "tick target BranchHead")

		var resp SubmitResponse
		actorNetworkRunWithin(t, actorNetworkWait, release, "Submit", func() error {
			var err error
			resp, err = env.svc.Submit(context.Background(), SubmitRequest{
				Target:      "main",
				Branch:      branch,
				Head:        head,
				Base:        base,
				Tag:         "tick-read-submit",
				RequestedBy: "ops",
			})
			return err
		})
		if resp.SegmentID <= 0 || resp.State != "accepted" {
			t.Errorf("Submit response = id %d state %q, want accepted segment", resp.SegmentID, resp.State)
		}
		if got := env.loadSegment(resp.SegmentID); got.State != "accepted" {
			t.Errorf("segment state after Submit = %q, want accepted", got.State)
		}
		release()
		actorNetworkWaitTickDone(t, tickDone)
	})
}

// TestPauseReturnsWhileTickWaitsForRateLimitReset checks that a pause does not wait behind a tick blocked in the GitHub rate limiter until the reset time.
func TestPauseReturnsWhileTickWaitsForRateLimitReset(t *testing.T) {
	resetAt := tickTestBase.Add(time.Hour)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"head-main","type":"commit"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(server.Close)

	cfg := submitTestConfig()
	clk := newWi2SyncClock(tickTestBase)
	factory, err := github.New(github.Config{
		Owner:          "acme",
		Repo:           "app",
		BaseURL:        server.URL,
		Token:          "test-token",
		HTTPClient:     server.Client(),
		Now:            clk.Now,
		After:          clk.After,
		RequestTimeout: actorNetworkWait,
	})
	if err != nil {
		t.Fatalf("creating real GitHub client: %v", err)
	}
	env := newActorNetworkEnvCore(t, submitTestProject(), cfg, clk, factory.View("main"), newTickTestGitHub(), &actorNetworkExternal{submitTestExternal: &submitTestExternal{}})
	env.seedBaselineTarget("main", "head-main", tickTestBase)
	env.seedSegment("main", "train/main/rate-limit", "base-rate-limit", "seg-head", "accepted", nil)

	tickCtx, cancelTick := context.WithCancel(context.Background())
	tickDone := make(chan error, 1)
	go func() {
		tickDone <- env.svc.TickNow(tickCtx, "main")
	}()
	clk.waitAfter(t)
	if got := requests.Load(); got != 1 {
		t.Fatalf("GitHub requests before pause = %d, want 1 (second request waiting in rate limiter)", got)
	}
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			cancelTick()
			clk.Advance(time.Hour)
		})
	}
	t.Cleanup(release)

	var pauseResp PauseResponse
	actorNetworkRunWithin(t, actorNetworkWait, release, "Pause", func() error {
		var err error
		pauseResp, err = env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "rate limit pause", RequestedBy: "ops"})
		return err
	})
	if pauseResp.State != "paused" {
		t.Errorf("Pause state = %q, want paused", pauseResp.State)
	}
	if row := env.loadTarget("main"); !row.Paused {
		t.Error("target is not paused after Pause returned during rate limit wait")
	}
	release()
	select {
	case <-tickDone:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not finish after releasing the rate limit wait")
	}
}

// TestSyncTimeoutsDoNotInterruptTickLanding checks that repeated train.sync 30-second timeouts do not cancel an already running tick, so the passed segment lands once the slow branch read is released.
func TestSyncTimeoutsDoNotInterruptTickLanding(t *testing.T) {
	env := newActorNetworkEnv(t, func(_ *Config, gh *actorNetworkGitHub) {
		gh.setBranch("main", "head-main")
	})
	env.seedBaselineTarget("main", "head-main", tickTestBase)
	branch := "train/main/land"
	seg := env.seedSegment("main", branch, "head-main", "seg-head", "passed", nil)
	env.gh.setBranch(branch, seg.Head)

	entered := make(chan struct{}, 1)
	hook, release := actorNetworkBlockBranch(branch, "seg-head", entered)
	t.Cleanup(release)
	env.gh.setBranchHook(hook)

	startSync := func() <-chan actorNetworkSyncResult {
		results := make(chan actorNetworkSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			results <- actorNetworkSyncResult{resp: resp, err: err}
		}()
		return results
	}

	first := startSync()
	actorNetworkWaitSignal(t, entered, "tick segment branch read")
	env.clock.waitAfter(t)
	env.clock.Advance(30 * time.Second)
	firstResult := actorNetworkWaitSyncResult(t, first)
	actorNetworkRequireTimeout(t, firstResult.err, "first Sync")
	actorNetworkWaitActorIdle(t, env, "main")

	second := startSync()
	env.clock.waitAfter(t)
	env.clock.Advance(30 * time.Second)
	secondResult := actorNetworkWaitSyncResult(t, second)
	actorNetworkRequireTimeout(t, secondResult.err, "second Sync")
	actorNetworkWaitActorIdle(t, env, "main")
	if calls := actorNetworkBranchHeadCount(env.gh, branch); calls != 1 {
		t.Errorf("branch %s read %d times while the tick waited, want 1 tick read", branch, calls)
	}

	release()
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after releasing tick: %v", err)
	}
	if got := env.loadSegment(seg.ID); got.State != "landed" {
		t.Errorf("segment state after tick completed = %q, want landed", got.State)
	}
	if calls := actorNetworkBranchHeadCount(env.gh, branch); calls != 2 {
		t.Errorf("branch %s read %d times after landing, want tick read plus delete_branch head check", branch, calls)
	}
}

type actorNetworkSyncResult struct {
	resp SyncResponse
	err  error
}

func actorNetworkWaitSyncResult(t *testing.T, ch <-chan actorNetworkSyncResult) actorNetworkSyncResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for Sync to return")
		return actorNetworkSyncResult{}
	}
}

// TestPeriodicTickSkipsTargetWithRunningTick checks that a periodic tick skips a target whose tick is blocked and still reads later-sorted targets.
func TestPeriodicTickSkipsTargetWithRunningTick(t *testing.T) {
	env := newActorNetworkEnv(t, func(cfg *Config, gh *actorNetworkGitHub) {
		cfg.PollInterval = time.Hour
		gh.setBranch("integ/zeta", "head-zeta")
		gh.setBranch("main", "head-main")
	})
	env.seedBaselineTarget("integ/zeta", "head-zeta", tickTestBase)
	env.seedBaselineTarget("main", "head-main", tickTestBase)
	if err := env.svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	leadingEntered := make(chan struct{})
	laterEntered := make(chan struct{})
	var leadingOnce, laterOnce sync.Once
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		switch branch {
		case "integ/zeta":
			leadingOnce.Do(func() { close(leadingEntered) })
			select {
			case <-releaseCh:
				return "head-zeta", nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		case "main":
			laterOnce.Do(func() { close(laterEntered) })
			return "head-main", nil, true
		default:
			return "", nil, false
		}
	})

	tickDone := make(chan error, 1)
	go func() {
		tickDone <- env.svc.TickNow(context.Background(), "integ/zeta")
	}()
	actorNetworkWaitSignal(t, leadingEntered, "leading target tick BranchHead")

	env.clock.Advance(time.Hour)
	select {
	case <-laterEntered:
	case <-time.After(actorNetworkWait):
		t.Fatal("periodic tick did not read the later-sorted target within 2s while the leading target's tick was blocked")
	}
	release()
	actorNetworkWaitTickDone(t, tickDone)
}

type actorNetworkCollector struct {
	mu         sync.Mutex
	calls      map[string]int
	violations []string
}

func newActorNetworkCollector() *actorNetworkCollector {
	return &actorNetworkCollector{calls: make(map[string]int)}
}

func (c *actorNetworkCollector) add(method, violation string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.calls[method]++
	if violation != "" {
		c.violations = append(c.violations, violation)
	}
	c.mu.Unlock()
}

func (c *actorNetworkCollector) snapshot() (map[string]int, []string) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := make(map[string]int, len(c.calls))
	for name, count := range c.calls {
		calls[name] = count
	}
	return calls, append([]string(nil), c.violations...)
}

func (c *actorNetworkCollector) requireAllMethods(t *testing.T) {
	t.Helper()
	calls, violations := c.snapshot()
	for _, violation := range violations {
		t.Errorf("GitHub call on actor goroutine: %s", violation)
	}
	clientType := reflect.TypeOf((*github.Client)(nil)).Elem()
	for i := 0; i < clientType.NumMethod(); i++ {
		name := clientType.Method(i).Name
		if calls[name] == 0 {
			t.Errorf("GitHub method %s was not called; calls = %v", name, calls)
		}
	}
}

func actorNetworkActorGoroutines(svc *Service) map[uint64]string {
	out := make(map[uint64]string)
	if svc == nil {
		return out
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	for _, actor := range svc.actors {
		if actor != nil && actor.goid != 0 {
			out[actor.goid] = actor.target
		}
	}
	for actor := range svc.retiring {
		if actor != nil && actor.goid != 0 {
			out[actor.goid] = actor.target
		}
	}
	return out
}

type actorNetworkClient struct {
	next      github.Client
	svc       *Service
	collector *actorNetworkCollector

	mu         sync.Mutex
	calls      []string
	violations []string
}

var _ github.Client = (*actorNetworkClient)(nil)

func (c *actorNetworkClient) record(method string) {
	c.mu.Lock()
	c.calls = append(c.calls, method)
	c.mu.Unlock()
	violation := ""
	goid := currentGoroutineID()
	if target, ok := actorNetworkActorGoroutines(c.svc)[goid]; ok {
		violation = method + " on actor " + target
		c.mu.Lock()
		c.violations = append(c.violations, violation)
		c.mu.Unlock()
	}
	c.collector.add(method, violation)
}

func (c *actorNetworkClient) snapshot() ([]string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...), append([]string(nil), c.violations...)
}

func (c *actorNetworkClient) BranchHead(ctx context.Context, branch string) (string, error) {
	c.record("BranchHead")
	return c.next.BranchHead(ctx, branch)
}

func (c *actorNetworkClient) CheckRuns(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error) {
	c.record("CheckRuns")
	return c.next.CheckRuns(ctx, sha, filter)
}

func (c *actorNetworkClient) CommitStatuses(ctx context.Context, sha string, contexts []string) ([]github.CommitStatus, error) {
	c.record("CommitStatuses")
	return c.next.CommitStatuses(ctx, sha, contexts)
}

func (c *actorNetworkClient) WorkflowRuns(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error) {
	c.record("WorkflowRuns")
	return c.next.WorkflowRuns(ctx, sha, filter)
}

func (c *actorNetworkClient) WorkflowRun(ctx context.Context, runID int64) (github.WorkflowRun, error) {
	c.record("WorkflowRun")
	return c.next.WorkflowRun(ctx, runID)
}

func (c *actorNetworkClient) WorkflowRunAttempt(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error) {
	c.record("WorkflowRunAttempt")
	return c.next.WorkflowRunAttempt(ctx, runID, attempt)
}

func (c *actorNetworkClient) RunJobs(ctx context.Context, runID int64) ([]github.Job, error) {
	c.record("RunJobs")
	return c.next.RunJobs(ctx, runID)
}

func (c *actorNetworkClient) InProgressJobs(ctx context.Context) (int, error) {
	c.record("InProgressJobs")
	return c.next.InProgressJobs(ctx)
}

func (c *actorNetworkClient) JobLog(ctx context.Context, jobID int64, maxBytes int64) (string, error) {
	c.record("JobLog")
	return c.next.JobLog(ctx, jobID, maxBytes)
}

func (c *actorNetworkClient) RequiredChecks(ctx context.Context, branch string) (github.RequiredChecks, error) {
	c.record("RequiredChecks")
	return c.next.RequiredChecks(ctx, branch)
}

func (c *actorNetworkClient) Runners(ctx context.Context, labels []string) (github.RunnerStatus, error) {
	c.record("Runners")
	return c.next.Runners(ctx, labels)
}

func (c *actorNetworkClient) FindCheckRequest(ctx context.Context, headBranch, baseBranch string) (github.CheckRequestRef, bool, error) {
	c.record("FindCheckRequest")
	return c.next.FindCheckRequest(ctx, headBranch, baseBranch)
}

func (c *actorNetworkClient) EnsureCheckRequest(ctx context.Context, req github.CheckRequest) (github.CheckRequestRef, error) {
	c.record("EnsureCheckRequest")
	return c.next.EnsureCheckRequest(ctx, req)
}

func (c *actorNetworkClient) CloseCheckRequest(ctx context.Context, number int) error {
	c.record("CloseCheckRequest")
	return c.next.CloseCheckRequest(ctx, number)
}

func (c *actorNetworkClient) DeleteBranch(ctx context.Context, branch string) error {
	c.record("DeleteBranch")
	return c.next.DeleteBranch(ctx, branch)
}

func (c *actorNetworkClient) CompareCommits(ctx context.Context, base, head string) (github.CommitRelation, error) {
	c.record("CompareCommits")
	return c.next.CompareCommits(ctx, base, head)
}

func (c *actorNetworkClient) UpdateRef(ctx context.Context, branch, sha string) error {
	c.record("UpdateRef")
	return c.next.UpdateRef(ctx, branch, sha)
}

func (c *actorNetworkClient) RerunFailedJobs(ctx context.Context, runID int64) (github.Rerun, error) {
	c.record("RerunFailedJobs")
	return c.next.RerunFailedJobs(ctx, runID)
}

func (c *actorNetworkClient) CancelRun(ctx context.Context, runID int64) error {
	c.record("CancelRun")
	return c.next.CancelRun(ctx, runID)
}

func installActorNetworkWrapper(svc *Service, next github.Client, collector *actorNetworkCollector) *actorNetworkClient {
	wrapper := &actorNetworkClient{next: next, svc: svc, collector: collector}
	svc.githubClient = wrapper
	return wrapper
}

func requireNoActorNetworkViolations(t *testing.T, wrapper *actorNetworkClient, requiredCalls ...string) {
	t.Helper()
	calls, violations := wrapper.snapshot()
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		seen[call] = true
	}
	for _, want := range requiredCalls {
		if !seen[want] {
			t.Errorf("GitHub method %s was not called; calls = %v", want, calls)
		}
	}
	for _, violation := range violations {
		t.Errorf("GitHub call on actor goroutine: %s", violation)
	}
}

// TestGitHubCallsOffActorGoroutine checks every GitHub client call stays off actor goroutines and that the wrapper covers the whole client interface.
func TestGitHubCallsOffActorGoroutine(t *testing.T) {
	collector := newActorNetworkCollector()
	t.Run("check polling failure log and breakage", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.gh.setBranch("main", "target-head")
		env.seedBaselineTarget("main", "target-head", tickTestBase)
		env.net.setRequired(github.RequiredChecks{
			Checks:  []github.RequiredCheck{{Context: "ci", AppID: 9}, {Context: "legacy-status", AppID: 0}},
			Sources: []string{"branch_protection"},
		})
		pr := 107
		seg := env.seedSegment("main", "train/main/audit-fail", "base-audit", "seg-audit", "checking", &pr)
		env.gh.setBranch(seg.Branch, seg.Head)
		started := tickTestBase.Add(-2 * time.Minute)
		ended := tickTestBase.Add(-time.Minute)
		env.net.setCommitStatuses("target-head", github.CommitStatus{
			Context: "legacy-status", State: "success", CreatedAt: tickTestBase.Add(-3 * time.Minute),
		})
		env.net.setCommitStatuses(seg.Head, github.CommitStatus{
			Context: "legacy-status", State: "success", CreatedAt: tickTestBase.Add(-3 * time.Minute),
		})
		env.net.setCheckRuns("target-head", github.CheckRun{
			ID: 11, Name: "ci", AppID: 9, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 77, HeadSHA: "target-head", StartedAt: started, CompletedAt: ended,
			DetailsURL: "https://example.test/checks/11",
		})
		env.net.setCheckRuns(seg.Head, github.CheckRun{
			ID: 21, Name: "ci", AppID: 9, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 88, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
			DetailsURL: "https://example.test/checks/21",
		})
		env.net.setWorkflowRuns("target-head", github.WorkflowRun{
			ID: 900, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure",
			HeadSHA: "target-head", CheckSuiteID: 77, URL: "https://example.test/runs/900",
		})
		env.net.setWorkflowRuns(seg.Head, github.WorkflowRun{
			ID: 901, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: seg.Head, CheckSuiteID: 88, RunAttempt: 1, URL: "https://example.test/runs/901",
			PullRequests: []int{pr},
		})
		env.net.setJobs(900, github.Job{ID: 77, RunID: 900, Name: "ci", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/77", Labels: []string{"ubuntu-latest"}})
		env.net.setJobs(901, github.Job{ID: 88, RunID: 901, Name: "ci", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/88", Labels: []string{"ubuntu-latest"}})
		env.net.setJobLog(77, "--- FAIL: TestTarget\n")
		env.net.setJobLog(88, "--- FAIL: TestSegment\n")

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "failed" {
			t.Fatalf("segment state = %q, want failed", got.State)
		}
		if target := env.loadTarget("main"); target.BrokenAt == nil {
			t.Fatalf("target after failing head checks = %+v, want broken", target)
		}
		requireNoActorNetworkViolations(t, wrapper, "RequiredChecks", "CheckRuns", "CommitStatuses", "WorkflowRuns", "RunJobs", "JobLog")
	})

	t.Run("ancestry", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.gh.setBranch("main", "external-head")
		env.gh.setCompareFn(func(context.Context, string, string) (github.CommitRelation, error) {
			return github.CommitDiverged, nil
		})
		env.seedTarget("main", "external-head", "seg-head", "base-0", &tickTestBase, nil)
		seg := env.seedSegment("main", "train/main/audit-anc", "base-0", "seg-head", "passed", nil)
		env.gh.setBranch(seg.Branch, seg.Head)
		env.seedLandAction(seg, nil, "main")

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" {
			t.Fatalf("segment state = %q, want voided", got.State)
		}
		requireNoActorNetworkViolations(t, wrapper, "BranchHead", "CompareCommits")
	})

	t.Run("run follow-up", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/audit-followup", "head-audit-followup", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			ended := lcBaseTime.Add(-10 * time.Minute)
			row.Ended = &ended
		})
		started := lcBaseTime.Add(-15 * time.Minute)
		ended := lcBaseTime.Add(-5 * time.Minute)
		run := env.seedRun(seg.ID, runRow{
			GitHubRunID: 9601, RunAttempt: 1,
			URL: "https://example.test/runs/9601", Started: &started,
		})
		env.seedInProgressCheckRun(run, 9611, "unit", started)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 9611, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 9501, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
		})
		attempt := rfAttemptRun(9601, 1, "completed", "failure", started, ended, run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(9601, 1, attempt)
		wrapper := installActorNetworkWrapper(env.svc, env.client, collector)

		var failed atomic.Bool
		const callback = "test:fail_actor_network_followup_commit_once"
		if err := env.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
			if tx.Statement.Table == "train_runs" && failed.CompareAndSwap(false, true) {
				_ = tx.AddError(errors.New("injected follow-up commit failure"))
			}
		}); err != nil {
			t.Fatalf("registering update callback: %v", err)
		}
		t.Cleanup(func() { env.db.Callback().Update().Remove(callback) })
		if err := newRunFollower(env.svc).runRound(context.Background()); err == nil {
			t.Fatal("first runRound() error = nil, want injected commit failure")
		}
		if !failed.Load() {
			t.Fatal("injected runs update failure did not run")
		}
		var got runRow
		if err := env.db.Table("train_runs").Where("id = ?", run.ID).Take(&got).Error; err != nil {
			t.Fatalf("loading run row after failed commit: %v", err)
		}
		if canonicalRun(got).Ended != nil {
			t.Fatalf("run ended after failed commit = %v, want nil", got.Ended)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "in_progress" || checks[0].Completed != nil {
			t.Fatalf("check_runs after failed commit = %+v err=%v, want unchanged in_progress row", checks, err)
		}
		if roundErr := newRunFollower(env.svc).runRound(context.Background()); roundErr != nil {
			t.Fatalf("second runRound() error = %v", roundErr)
		}
		calls, violations := wrapper.snapshot()
		wantCalls := map[string]bool{"WorkflowRunAttempt": false, "CheckRuns": false}
		for _, call := range calls {
			if _, ok := wantCalls[call]; ok {
				wantCalls[call] = true
			}
		}
		for name, found := range wantCalls {
			if !found {
				t.Fatalf("%s was not called; calls = %v", name, calls)
			}
		}
		for _, violation := range violations {
			t.Errorf("GitHub call on actor goroutine: %s", violation)
		}
		if got := env.segment(seg.ID); got.State != "failed" {
			t.Fatalf("segment state = %q, want failed", got.State)
		}
		if loadErr := env.db.Table("train_runs").Where("id = ?", run.ID).Take(&got).Error; loadErr != nil {
			t.Fatalf("loading run row: %v", loadErr)
		}
		got = canonicalRun(got)
		if got.Ended == nil || !got.Ended.Equal(ended) {
			t.Fatalf("run ended = %v, want %v", got.Ended, ended)
		}
		checks, err = env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "completed" || checks[0].Conclusion != "failure" ||
			checks[0].Completed == nil || !checks[0].Completed.Equal(ended) {
			t.Fatalf("check_runs after follow-up = %+v err=%v, want completed failure at %v", checks, err, ended)
		}
	})

	t.Run("landing", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.gh.setBranch("main", "base-land")
		env.seedBaselineTarget("main", "base-land", tickTestBase)
		seg := env.seedSegment("main", "train/main/audit-land", "base-land", "land-head", "passed", nil)
		env.gh.setBranch(seg.Branch, seg.Head)

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" {
			t.Fatalf("segment state = %q, want landed", got.State)
		}
		attempts := env.net.updateAttempts()
		if len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "land-head" {
			t.Fatalf("UpdateRef attempts = %+v, want main->land-head", attempts)
		}
		requireNoActorNetworkViolations(t, wrapper, "BranchHead", "UpdateRef")
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		requireNoActorNetworkViolations(t, wrapper, "BranchHead", "UpdateRef")
	})

	t.Run("submit", func(t *testing.T) {
		base := submitTestSHA('a')
		head := submitTestSHA('b')
		branch := "train/main/audit-submit"
		env := newActorNetworkEnv(t, func(_ *Config, gh *actorNetworkGitHub) {
			gh.setBranch("main", base)
			gh.setBranch(branch, head)
		})
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedBaselineTarget("main", base, tickTestBase)
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base,
			Tag: "audit-submit", RequestedBy: "ops",
		})
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		if resp.SegmentID <= 0 || resp.State != "accepted" {
			t.Errorf("Submit response = %+v, want accepted", resp)
		}
		requireNoActorNetworkViolations(t, wrapper, "BranchHead")
	})

	t.Run("start check", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedTarget("main", "base-0", "head-1", "base-0", &tickTestBase, nil)
		seg := env.seedSegment("main", "train/main/audit-start", "base-0", "head-1", "checking", nil)
		if _, err := env.svc.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{
			Kind: actionKindCreateCheckRequest, Target: "main", SegmentID: seg.ID,
			Branch: seg.Branch, Base: seg.Base, Head: seg.Head,
			Title: checkRequestTitle(seg), Body: checkRequestBody(seg),
		}); err != nil {
			t.Fatalf("enqueue create_check_request: %v", err)
		}
		if err := env.svc.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending start check: %v", err)
		}
		if calls := env.net.ensureCheckRequestCalls(); calls == 0 {
			t.Errorf("EnsureCheckRequest calls = %d, want at least 1", calls)
		}
		requireNoActorNetworkViolations(t, wrapper, "EnsureCheckRequest")
	})

	t.Run("inactive create reconcile", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedTarget("main", "base-0", "head-1", "base-0", &tickTestBase, nil)
		seg := env.seedSegment("main", "train/main/audit-inactive", "base-0", "head-1", "failed", nil)
		if _, err := env.svc.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{
			Kind: actionKindCreateCheckRequest, Target: "main", SegmentID: seg.ID,
			Branch: seg.Branch, Base: seg.Base, Head: seg.Head,
			Title: checkRequestTitle(seg), Body: checkRequestBody(seg),
		}); err != nil {
			t.Fatalf("enqueue create_check_request: %v", err)
		}
		if err := env.svc.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending inactive create_check_request: %v", err)
		}
		requireNoActorNetworkViolations(t, wrapper, "FindCheckRequest")
	})

	t.Run("retry", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedTarget("main", "base-0", "head-2", "base-0", &tickTestBase, nil)
		seg := env.seedSegment("main", "train/main/audit-retry", "head-1", "head-2", "failed", nil)
		run := runRow{
			Repo: env.repo, SegmentID: seg.ID, GitHubRunID: 601, RunAttempt: 1,
			URL: "https://example.test/runs/601", Verdict: "failed", Conclusion: "failure",
		}
		if err := env.svc.store.insertRun(env.db, &run); err != nil {
			t.Fatalf("inserting run: %v", err)
		}
		runID := run.ID
		if err := env.svc.store.insertFailure(env.db, env.repo, seg.ID, failureRow{
			RunID: &runID, Source: "check_run", CheckName: "unit", AppID: 1,
			Test: "TestAudit", Job: "unit", Conclusion: "failure",
			LogURL: "https://example.test/jobs/601", Evidence: `{"check":"unit","source":"check_run"}`,
		}, `[]`, 0); err != nil {
			t.Fatalf("inserting failure: %v", err)
		}
		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		waitCtx, cancelWait := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelWait()
		if err := env.svc.act.WaitIdle(waitCtx); err != nil {
			t.Fatalf("waiting for retry action: %v", err)
		}
		if calls := env.net.rerunFailedJobsCalls(); len(calls) == 0 || calls[0] != 601 {
			t.Errorf("RerunFailedJobs calls = %v, want 601", calls)
		}
		requireNoActorNetworkViolations(t, wrapper, "RerunFailedJobs")
	})

	t.Run("rerun reconciliation", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedTarget("main", "base-0", "head-1", "base-0", &tickTestBase, nil)
		seg := env.seedSegment("main", "train/main/audit-rerun-reconcile", "base-0", "head-1", "checking", nil)
		env.net.setWorkflowRuns(seg.Head, github.WorkflowRun{
			ID: 701, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: seg.Head, RunAttempt: 1, URL: "https://example.test/runs/701",
		})
		if _, err := env.svc.act.Enqueue(context.Background(), env.db, env.repo, actionIntent{
			Kind: actionKindRerunFailedJobs, Target: "main", SegmentID: seg.ID,
			RunID: 701, PreviousAttempt: 1,
		}); err != nil {
			t.Fatalf("enqueue rerun action: %v", err)
		}
		if err := env.svc.act.ReconcilePending(context.Background()); err != nil {
			t.Fatalf("ReconcilePending rerun: %v", err)
		}
		requireNoActorNetworkViolations(t, wrapper, "WorkflowRun", "RerunFailedJobs")
	})

	t.Run("cancel checking segment", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedTarget("main", "base-0", "head-1", "base-0", &tickTestBase, nil)
		pr := 77
		seg := env.seedSegment("main", "train/main/audit-cancel", "base-0", "head-1", "checking", &pr)
		run := runRow{
			Repo: env.repo, SegmentID: seg.ID, GitHubRunID: 801, RunAttempt: 1,
			URL: "https://example.test/runs/801",
		}
		if err := env.svc.store.insertRun(env.db, &run); err != nil {
			t.Fatalf("inserting run: %v", err)
		}
		if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"}); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		waitCtx, cancelWait := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelWait()
		if err := env.svc.act.WaitIdle(waitCtx); err != nil {
			t.Fatalf("waiting for cancel actions: %v", err)
		}
		if calls := env.net.cancelledRunCalls(); len(calls) == 0 || calls[0] != 801 {
			t.Errorf("CancelRun calls = %v, want 801", calls)
		}
		if closed := env.net.closedCheckRequests(); len(closed) == 0 || closed[0] != 77 {
			t.Errorf("CloseCheckRequest calls = %v, want 77", closed)
		}
		requireNoActorNetworkViolations(t, wrapper, "CloseCheckRequest", "CancelRun")
	})

	t.Run("landing cleanup", func(t *testing.T) {
		env := newActorNetworkEnv(t, nil)
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.gh.setBranch("main", "base-0")
		env.seedBaselineTarget("main", "base-0", tickTestBase)
		pr := 88
		seg := env.seedSegment("main", "train/main/audit-cleanup", "base-0", "head-1", "passed", &pr)
		env.gh.setBranch(seg.Branch, seg.Head)
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow landing cleanup: %v", err)
		}
		waitCtx, cancelWait := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelWait()
		if err := env.svc.act.WaitIdle(waitCtx); err != nil {
			t.Fatalf("waiting for landing cleanup actions: %v", err)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" {
			t.Errorf("segment state = %q, want landed", got.State)
		}
		if closed := env.net.closedCheckRequests(); len(closed) == 0 || closed[0] != 88 {
			t.Errorf("CloseCheckRequest calls = %v, want 88", closed)
		}
		if deleted := env.net.deletedBranchCalls(); len(deleted) == 0 || deleted[0] != seg.Branch {
			t.Errorf("DeleteBranch calls = %v, want %s", deleted, seg.Branch)
		}
		requireNoActorNetworkViolations(t, wrapper, "UpdateRef", "CloseCheckRequest", "DeleteBranch")
	})

	t.Run("capacity refresh", func(t *testing.T) {
		env := newActorNetworkEnv(t, func(cfg *Config, _ *actorNetworkGitHub) {
			cfg.SelfHostedLabels = []string{"self-hosted"}
		})
		wrapper := installActorNetworkWrapper(env.svc, env.net, collector)
		env.seedBaselineTarget("main", "base-0", tickTestBase)
		env.net.setRunnerStatus(github.RunnerStatus{
			Total:   1,
			ByLabel: map[string]github.LabelCount{"self-hosted": {Online: 1}},
		})
		poller := newCapacityPoller(env.svc, env.svc.arb)
		if err := poller.refreshOnce(context.Background()); err != nil {
			t.Fatalf("capacity refresh: %v", err)
		}
		requireNoActorNetworkViolations(t, wrapper, "Runners", "InProgressJobs")
	})

	collector.requireAllMethods(t)
}
