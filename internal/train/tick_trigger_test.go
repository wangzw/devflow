package train

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/metrics"
)

const triggerReadWait = 2 * time.Second

type triggerTestRefCall struct {
	Branch string
	SHA    string
}

type triggerTestGitHub struct {
	*tickTestGitHub
	*lcGitHub

	checkHookMu sync.Mutex
	checkHook   func(ctx context.Context, sha string) error
	refMu       sync.Mutex
	refCalls    []triggerTestRefCall
}

var _ github.Client = (*triggerTestGitHub)(nil)

func newTriggerTestGitHub() *triggerTestGitHub {
	return &triggerTestGitHub{
		tickTestGitHub: newTickTestGitHub(),
		lcGitHub:       newLCGitHub(),
	}
}

func (g *triggerTestGitHub) setCheckHook(hook func(ctx context.Context, sha string) error) {
	g.checkHookMu.Lock()
	g.checkHook = hook
	g.checkHookMu.Unlock()
}

func (g *triggerTestGitHub) CheckRuns(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error) {
	g.checkHookMu.Lock()
	hook := g.checkHook
	g.checkHookMu.Unlock()
	if hook != nil {
		if err := hook(ctx, sha); err != nil {
			return nil, err
		}
	}
	return g.lcGitHub.CheckRuns(ctx, sha, filter)
}

func (g *triggerTestGitHub) UpdateRef(_ context.Context, branch, sha string) error {
	g.refMu.Lock()
	g.refCalls = append(g.refCalls, triggerTestRefCall{Branch: branch, SHA: sha})
	g.refMu.Unlock()
	return nil
}

func (g *triggerTestGitHub) updateRefCalls() []triggerTestRefCall {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return append([]triggerTestRefCall(nil), g.refCalls...)
}

func (g *triggerTestGitHub) setJobLog(jobID int64, text string) {
	g.lcGitHub.mu.Lock()
	g.lcGitHub.logs[jobID] = text
	g.lcGitHub.mu.Unlock()
}

func (g *triggerTestGitHub) WorkflowRun(_ context.Context, runID int64) (github.WorkflowRun, error) {
	g.lcGitHub.mu.Lock()
	defer g.lcGitHub.mu.Unlock()
	for _, runs := range g.lcGitHub.workflowRuns {
		for _, run := range runs {
			if run.ID == runID {
				return run, nil
			}
		}
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"}
}

func (g *triggerTestGitHub) WorkflowRunAttempt(ctx context.Context, runID int64, _ int) (github.WorkflowRun, error) {
	return g.WorkflowRun(ctx, runID)
}

func (*triggerTestGitHub) InProgressJobs(context.Context) (int, error) { return 0, nil }

func (*triggerTestGitHub) Runners(context.Context, []string) (github.RunnerStatus, error) {
	return github.RunnerStatus{}, nil
}

func (*triggerTestGitHub) EnsureCheckRequest(_ context.Context, req github.CheckRequest) (github.CheckRequestRef, error) {
	return github.CheckRequestRef{Number: 101, URL: "https://example.test/pr/101", HeadSHA: req.HeadSHA}, nil
}

func (*triggerTestGitHub) CloseCheckRequest(context.Context, int) error { return nil }
func (*triggerTestGitHub) DeleteBranch(context.Context, string) error   { return nil }
func (*triggerTestGitHub) CancelRun(context.Context, int64) error       { return nil }

func (*triggerTestGitHub) RerunFailedJobs(_ context.Context, runID int64) (github.Rerun, error) {
	return github.Rerun{RunID: runID}, nil
}

type triggerTestExternal struct {
	*submitTestExternal
}

func newTriggerTestExternal() *triggerTestExternal {
	return &triggerTestExternal{submitTestExternal: &submitTestExternal{}}
}

func (*triggerTestExternal) LocalCommitRelation(_ context.Context, _ external.ProjectID, base, head string) (external.CommitRelation, error) {
	if base == head {
		return external.CommitIdentical, nil
	}
	return external.CommitAhead, nil
}

func (*triggerTestExternal) SegmentDiffFiles(context.Context, external.ProjectID, string, string) ([]string, error) {
	return []string{}, nil
}

type triggerWALEnv struct {
	t      *testing.T
	svc    *Service
	db     *gorm.DB
	gh     *triggerTestGitHub
	repo   string
	now    time.Time
	reader metrics.Reader
}

func newTickTriggerWALEnv(t *testing.T, configure func(*Config, *triggerTestGitHub), recorder metrics.Recorder, reader metrics.Reader) *triggerWALEnv {
	t.Helper()
	cfg := submitTestConfig()
	gh := newTriggerTestGitHub()
	if configure != nil {
		configure(&cfg, gh)
	}
	if recorder == nil {
		recorder, _ = metrics.NewNoop()
	}
	clk := newSubmitTestClock(submitTestTime)
	db := newWALStoreTestDB(t)
	svc, err := New(Options{
		Project:  submitTestProject(),
		Config:   cfg,
		DB:       db,
		External: newTriggerTestExternal(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		Recorder: recorder,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("creating WAL tick trigger service: %v", err)
	}
	env := &triggerWALEnv{t: t, svc: svc, db: db, gh: gh, repo: svc.repoKey(), now: submitTestTime, reader: reader}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return env
}

func (e *triggerWALEnv) seedTarget(target, head string, observed time.Time) targetRow {
	e.t.Helper()
	row, found, err := e.svc.store.targetByKey(e.db, e.repo, target)
	if err != nil {
		e.t.Fatalf("loading target %s: %v", target, err)
	}
	if !found {
		row = targetRow{Repo: e.repo, Target: target}
	}
	row.TargetHead = head
	row.NextBase = head
	row.LastLandedHead = head
	row.ObservedAt = tickTestTimePtr(observed)
	row.Updated = observed
	row.InvalidAt = nil
	if found {
		if err := e.svc.store.updateTarget(e.db, row); err != nil {
			e.t.Fatalf("updating target %s: %v", target, err)
		}
	} else if err := e.svc.store.createTarget(e.db, row); err != nil {
		e.t.Fatalf("creating target %s: %v", target, err)
	}
	return row
}

func (e *triggerWALEnv) seedSegment(target, branch, base, head, state string, checkPR *int) segmentRow {
	e.t.Helper()
	if base == "" {
		base = "base-" + branch
	}
	row := segmentRow{
		Repo:        e.repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        base,
		Head:        head,
		RequestedBy: "tester",
		State:       state,
		CheckPR:     checkPR,
		AcceptedAt:  e.now,
	}
	if err := e.svc.store.insertSegment(e.db, &row); err != nil {
		e.t.Fatalf("inserting segment %s: %v", branch, err)
	}
	return row
}

func (e *triggerWALEnv) loadTarget(target string) targetRow {
	e.t.Helper()
	row, found, err := e.svc.store.targetByKey(e.db, e.repo, target)
	if err != nil || !found {
		e.t.Fatalf("loading target %s: found=%v err=%v", target, found, err)
	}
	return row
}

func (e *triggerWALEnv) loadSegment(id int64) segmentRow {
	e.t.Helper()
	row, found, err := e.svc.store.segmentByID(e.db, e.repo, id)
	if err != nil || !found {
		e.t.Fatalf("loading segment %d: found=%v err=%v", id, found, err)
	}
	return row
}

func (e *triggerWALEnv) events(target string) []Event {
	e.t.Helper()
	events, err := e.svc.store.eventsAfter(e.db, e.repo, target, 0, 0, 0)
	if err != nil {
		e.t.Fatalf("reading events for %s: %v", target, err)
	}
	return events
}

func (e *triggerWALEnv) arbiter() *arbiter {
	e.t.Helper()
	arb, ok := e.svc.arb.(*arbiter)
	if !ok || arb == nil {
		e.t.Fatalf("svc.arb = %T, want *arbiter", e.svc.arb)
	}
	return arb
}

func (e *triggerWALEnv) waitIdle() {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	if err := e.svc.WaitIdle(ctx); err != nil {
		e.t.Fatalf("WaitIdle: %v", err)
	}
}

func triggerGateCheckRunsOnSHA(sha string) (func(context.Context, string) error, func(), <-chan struct{}) {
	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	before := func(ctx context.Context, got string) error {
		if got != sha {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-releaseCh:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	return before, release, entered
}

func triggerRunReadOperationWithin(t *testing.T, limit time.Duration, release func(), name string, fn func() error) {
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

func triggerWaitTickNowDone(t *testing.T, done <-chan error) {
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

func triggerRequireEventsWithout(t *testing.T, events []Event, forbidden ...string) {
	t.Helper()
	blocked := make(map[string]bool, len(forbidden))
	for _, item := range forbidden {
		blocked[item] = true
	}
	for _, ev := range events {
		if blocked[ev.Type] {
			t.Errorf("unexpected event %s: %+v", ev.Type, ev)
		}
	}
}

func triggerCountEvents(events []Event, eventType string) int {
	count := 0
	for _, ev := range events {
		if ev.Type == eventType {
			count++
		}
	}
	return count
}

// TestCancelDuringBlockedCheckRunDiscardsObservation checks a canceled segment discards a blocked check-run observation and leaves no run or reservation.
func TestCancelDuringBlockedCheckRunDiscardsObservation(t *testing.T) {
	const limit = 1
	rec, reader := metrics.NewWithMeterProvider(nil)
	recorder := projectMetricsRecorder{base: rec, project: submitTestProject().Name}
	env := newTickTriggerWALEnv(t, func(cfg *Config, gh *triggerTestGitHub) {
		cfg.MaxConcurrentJobs = arbiterTestPtr(limit)
		gh.setBranch("main", "head-main")
	}, recorder, reader)
	env.seedTarget("main", "head-main", env.now)
	branch := "train/main/blocked-check"
	seg := env.seedSegment("main", branch, "", "seg-head", "checking", nil)
	env.gh.setBranch(branch, seg.Head)
	arb := env.arbiter()

	arb.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{},
		MaxConcurrentJobs: arbiterTestPtr(limit),
		PoolConflicts:     map[string]bool{},
		ObservedAt:        env.now,
	})
	arb.Submit(segmentCandidate{Target: "main", SegmentID: int(seg.ID), Kind: "segment", AcceptedAt: env.now, Pools: map[string]int{arbiterHostedPool: 1}})
	admissions := arb.Admit(env.now)
	if len(admissions) != 1 || !admissions[0].Granted {
		t.Fatalf("initial admission = %+v, want granted", admissions)
	}
	if !arb.TracksSegment("main", int(seg.ID)) {
		t.Fatal("reservation missing before tick")
	}

	before, release, entered := triggerGateCheckRunsOnSHA(seg.Head)
	t.Cleanup(release)
	env.gh.setCheckHook(before)
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(triggerReadWait):
		t.Fatal("tick did not block reading check-runs")
	}

	var resp CancelResponse
	triggerRunReadOperationWithin(t, triggerReadWait, release, "Cancel", func() error {
		var err error
		resp, err = env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
		return err
	})
	if len(resp.VoidedSegments) != 1 || resp.VoidedSegments[0] != seg.ID {
		t.Fatalf("Cancel voided_segments = %v, want [%d]", resp.VoidedSegments, seg.ID)
	}
	release()
	triggerWaitTickNowDone(t, tickDone)
	env.waitIdle()
	triggerRequireEventsWithout(t, env.events("main"), "run_started", "run_finished", "segment_passed")
	var runs int64
	if err := env.db.Table("train_runs").Count(&runs).Error; err != nil {
		t.Fatalf("counting runs: %v", err)
	}
	if runs != 0 {
		t.Errorf("runs rows = %d, want 0", runs)
	}
	if _, ok := arbiterTestReservation(arb, "main", int(seg.ID), arbiterHostedPool); ok || arb.TracksSegment("main", int(seg.ID)) {
		t.Error("arbiter still tracks canceled segment reservation")
	}
	foundTickDuration := false
	for _, histogram := range env.reader.Histograms() {
		if histogram.Name == "devflow_tick_duration_seconds" && histogram.Labels["target"] == "main" && histogram.Count >= 1 {
			foundTickDuration = true
		}
	}
	if !foundTickDuration {
		t.Errorf("histograms = %+v, want devflow_tick_duration_seconds for main", env.reader.Histograms())
	}
}

// TestRetryReturnsWhileAnotherSegmentCheckRunIsBlocked checks retrying a failed segment does not wait behind another segment's blocked check-run read.
func TestRetryReturnsWhileAnotherSegmentCheckRunIsBlocked(t *testing.T) {
	const limit = 2
	env := newTickTriggerWALEnv(t, func(cfg *Config, gh *triggerTestGitHub) {
		cfg.MaxConcurrentJobs = arbiterTestPtr(limit)
		gh.setBranch("main", "head-main")
	}, nil, nil)
	env.seedTarget("main", "head-main", env.now)
	env.gh.setRequired("main", github.RequiredCheck{Context: "ci", AppID: 9})
	pr1, pr2 := 201, 202
	seg1 := env.seedSegment("main", "train/main/retry-first", "", "seg-first", "checking", &pr1)
	seg2 := env.seedSegment("main", "train/main/retry-second", "", "seg-second", "checking", &pr2)
	env.gh.setBranch(seg1.Branch, seg1.Head)
	env.gh.setBranch(seg2.Branch, seg2.Head)
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg1.Head, github.CheckRun{
		ID: 31, Name: "ci", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 301, HeadSHA: seg1.Head, StartedAt: started, CompletedAt: ended,
		DetailsURL: "https://example.test/checks/31",
	})
	env.gh.setCheckRuns(seg2.Head, github.CheckRun{
		ID: 32, Name: "ci", AppID: 9, Status: "in_progress",
		CheckSuiteID: 302, HeadSHA: seg2.Head, StartedAt: started,
	})
	env.gh.setWorkflowRuns(seg1.Head, github.WorkflowRun{
		ID: 401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: seg1.Head, CheckSuiteID: 301, RunAttempt: 1, URL: "https://example.test/runs/401",
		PullRequests: []int{pr1},
	})
	env.gh.setWorkflowRuns(seg2.Head, github.WorkflowRun{
		ID: 402, Name: "ci", Event: "pull_request", Status: "in_progress",
		HeadSHA: seg2.Head, CheckSuiteID: 302, RunAttempt: 1, URL: "https://example.test/runs/402",
		PullRequests: []int{pr2},
	})
	env.gh.setJobs(401, github.Job{ID: 71, RunID: 401, Name: "ci", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/71", Labels: []string{"ubuntu-latest"}})
	env.gh.setJobs(402, github.Job{ID: 72, RunID: 402, Name: "ci", Status: "in_progress", Labels: []string{"ubuntu-latest"}})
	env.gh.setJobLog(71, "--- FAIL: TestFirst\n")
	arb := env.arbiter()

	arb.UpdateSnapshot(capacitySnapshot{
		SelfHosted:        map[string]runnerCapacity{},
		MaxConcurrentJobs: arbiterTestPtr(limit),
		PoolConflicts:     map[string]bool{},
		ObservedAt:        env.now,
	})
	for _, seg := range []segmentRow{seg1, seg2} {
		arb.Submit(segmentCandidate{Target: "main", SegmentID: int(seg.ID), Kind: "segment", AcceptedAt: env.now, Pools: map[string]int{arbiterHostedPool: 1}})
	}
	if admissions := arb.Admit(env.now); len(admissions) != 2 {
		t.Fatalf("initial admissions = %+v, want two", admissions)
	}

	blockedSHA := seg2.Head
	before, release, entered := triggerGateCheckRunsOnSHA(blockedSHA)
	t.Cleanup(release)
	env.gh.setCheckHook(before)
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(triggerReadWait):
		t.Fatal("tick did not block reading the second segment check-runs")
	}
	if got := env.loadSegment(seg1.ID); got.State != "failed" {
		t.Fatalf("first segment state before Retry = %q, want failed", got.State)
	}

	var retryResp RetryResponse
	triggerRunReadOperationWithin(t, triggerReadWait, release, "Retry", func() error {
		var err error
		retryResp, err = env.svc.Retry(context.Background(), RetryRequest{ID: seg1.ID, RequestedBy: "ops"})
		return err
	})
	if retryResp.State != "checking" {
		t.Fatalf("Retry state = %q, want checking", retryResp.State)
	}
	if got := env.loadSegment(seg1.ID); got.State != "checking" || got.FailedAt != nil {
		t.Fatalf("first segment after Retry = %+v, want checking without failed_at", got)
	}
	if reservation, ok := arbiterTestReservation(arb, "main", int(seg1.ID), arbiterHostedPool); !ok || reservation.State != arbiterPendingState {
		t.Fatalf("reservation after Retry = %+v ok=%v, want pending", reservation, ok)
	}

	release()
	triggerWaitTickNowDone(t, tickDone)
	env.waitIdle()
	if got := env.loadSegment(seg1.ID); got.State != "checking" || got.FailedAt != nil {
		t.Fatalf("first segment after tick settled = %+v, want checking without failed_at", got)
	}
	if reservation, ok := arbiterTestReservation(arb, "main", int(seg1.ID), arbiterHostedPool); !ok || reservation.State != arbiterPendingState {
		t.Fatalf("reservation after tick settled = %+v ok=%v, want pending", reservation, ok)
	}
	if got := triggerCountEvents(env.events("main"), "segment_failed"); got != 1 {
		t.Errorf("segment_failed events = %d, want 1", got)
	}
}

// TestPassedSegmentBlockedAtBranchHeadDoesNotLandWhenPausedOrCanceled checks pausing or canceling a passed segment during its blocked branch head read prevents the landing push.
func TestPassedSegmentBlockedAtBranchHeadDoesNotLandWhenPausedOrCanceled(t *testing.T) {
	for _, tc := range []struct{ name string }{{name: "pause"}, {name: "cancel"}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTickTriggerWALEnv(t, func(_ *Config, gh *triggerTestGitHub) {
				gh.setBranch("main", "base-9")
			}, nil, nil)
			env.seedTarget("main", "base-9", env.now)
			branch := "train/main/passed-blocked-" + tc.name
			seg := env.seedSegment("main", branch, "base-9", "head-9", "passed", nil)
			env.gh.setBranch(branch, seg.Head)

			entered := make(chan struct{})
			releaseCh := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(releaseCh) }) }
			t.Cleanup(release)
			env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
				if called != branch {
					return "", nil, false
				}
				select {
				case <-entered:
				default:
					close(entered)
				}
				select {
				case <-releaseCh:
					return seg.Head, nil, true
				case <-ctx.Done():
					return "", ctx.Err(), true
				}
			})
			tickDone := make(chan error, 1)
			go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
			select {
			case <-entered:
			case <-time.After(triggerReadWait):
				t.Fatal("tick did not block reading segment branch head")
			}

			var pauseResp PauseResponse
			var cancelResp CancelResponse
			triggerRunReadOperationWithin(t, triggerReadWait, release, tc.name, func() error {
				if tc.name == "pause" {
					var err error
					pauseResp, err = env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "hold", RequestedBy: "ops"})
					return err
				}
				var err error
				cancelResp, err = env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
				return err
			})
			if tc.name == "pause" {
				if pauseResp.State != "paused" {
					t.Fatalf("Pause state = %q, want paused", pauseResp.State)
				}
			} else if len(cancelResp.VoidedSegments) != 1 || cancelResp.VoidedSegments[0] != seg.ID {
				t.Fatalf("Cancel voided_segments = %v, want [%d]", cancelResp.VoidedSegments, seg.ID)
			}
			release()
			triggerWaitTickNowDone(t, tickDone)
			if calls := env.gh.updateRefCalls(); len(calls) != 0 {
				t.Errorf("UpdateRef calls = %+v, want none", calls)
			}
		})
	}
}

// TestBranchChangeDuringBlockedLastSegmentReadVoidsAppendedSegment checks tick commit re-reads open segments and rolls next_base back to the prior segment or target head.
func TestBranchChangeDuringBlockedLastSegmentReadVoidsAppendedSegment(t *testing.T) {
	runCase := func(t *testing.T, withPrevious bool) {
		base := submitTestSHA('1')
		prevHead := submitTestSHA('2')
		seg1Head := submitTestSHA('3')
		seg2Head := submitTestSHA('4')
		blockedHead := submitTestSHA('5')
		prevBranch := "train/main/row10-prev"
		branch1 := "train/main/row10-first"
		branch2 := "train/main/row10-second"

		env := newTickTriggerWALEnv(t, func(_ *Config, gh *triggerTestGitHub) {
			gh.setBranch("main", base)
			gh.setBranch(branch2, seg2Head)
			if withPrevious {
				gh.setBranch(prevBranch, prevHead)
			}
		}, nil, nil)
		target := env.seedTarget("main", base, env.now)
		target.NextBase = seg1Head
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("updating target next_base: %v", err)
		}
		var prev segmentRow
		if withPrevious {
			prev = env.seedSegment("main", prevBranch, base, prevHead, "accepted", nil)
		}
		seg1Base := base
		if withPrevious {
			seg1Base = prevHead
		}
		seg1 := env.seedSegment("main", branch1, seg1Base, seg1Head, "accepted", nil)

		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != branch1 {
				return "", nil, false
			}
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-releaseCh:
				return blockedHead, nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		})
		tickDone := make(chan error, 1)
		go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(triggerReadWait):
			t.Fatal("tick did not block reading the segment branch head")
		}

		var submitted SubmitResponse
		triggerRunReadOperationWithin(t, triggerReadWait, release, "Submit", func() error {
			var err error
			submitted, err = env.svc.Submit(context.Background(), SubmitRequest{
				Target:      "main",
				Branch:      branch2,
				Head:        seg2Head,
				Base:        seg1Head,
				Tag:         "row10",
				RequestedBy: "ops",
			})
			return err
		})
		if submitted.SegmentID <= 0 || submitted.State != "accepted" {
			t.Fatalf("Submit response = %+v, want accepted", submitted)
		}
		release()
		triggerWaitTickNowDone(t, tickDone)
		env.waitIdle()

		if withPrevious {
			if got := env.loadSegment(prev.ID); got.State != "accepted" && got.State != "checking" {
				t.Errorf("previous segment state = %q, want accepted or checking", got.State)
			}
		}
		if got := env.loadSegment(seg1.ID); got.State != "voided" {
			t.Errorf("blocked segment state = %q, want voided", got.State)
		}
		appended := env.loadSegment(submitted.SegmentID)
		if appended.State != "voided" {
			t.Errorf("appended segment state = %q, want voided", appended.State)
		}
		var branchChanged, superseded bool
		for _, ev := range env.events("main") {
			if ev.Type != "segment_voided" {
				continue
			}
			if ev.SegmentID == seg1.ID && ev.Reason == "branch_changed" {
				branchChanged = true
			}
			if ev.SegmentID == submitted.SegmentID && ev.Reason == "superseded" {
				superseded = true
			}
		}
		if !branchChanged || !superseded {
			t.Errorf("segment_voided reasons missing branch_changed=%v superseded=%v", branchChanged, superseded)
		}
		row := env.loadTarget("main")
		wantNext := base
		if withPrevious {
			wantNext = prevHead
		}
		if row.NextBase != wantNext {
			t.Errorf("target next_base = %q, want %q", row.NextBase, wantNext)
		}
	}
	t.Run("rolls back to previous segment head", func(t *testing.T) { runCase(t, true) })
	t.Run("rolls back to target head", func(t *testing.T) { runCase(t, false) })
}
