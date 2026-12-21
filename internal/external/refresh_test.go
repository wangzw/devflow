package external

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var refreshBase = time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)

func refreshRequireCode(t *testing.T, err error, want apperr.Code) *apperr.Error {
	t.Helper()
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("error = %v (code %q, present %v), want code %q", err, code, ok, want)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("error = %T, want *apperr.Error", err)
	}
	return appErr
}

func refreshWaitResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case err := <-ch:
		return err
	case <-timer.C:
		t.Fatal("timed out waiting for Refresh")
		return nil
	}
}

func refreshRequirePending(t *testing.T, ch <-chan error) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("Refresh returned early: %v", err)
	default:
	}
}

func refreshWaitSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

func refreshReceiveTime(t *testing.T, ch <-chan time.Time) time.Time {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case at := <-ch:
		return at
	case <-timer.C:
		t.Fatal("timed out waiting for a round to start")
		return time.Time{}
	}
}

func refreshWaitingCount(m *module, id ProjectID) int {
	m.sched.mu.Lock()
	w := m.sched.workers[id]
	m.sched.mu.Unlock()
	if w == nil {
		return -1
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.waiting)
}

func refreshWaitWantWaiting(t *testing.T, m *module, id ProjectID, want int) {
	t.Helper()
	waitSchedulerCondition(t, fmt.Sprintf("project %d to have %d waiting Refresh callers", id, want), func() bool {
		return refreshWaitingCount(m, id) >= want
	})
}

func refreshWaitWantInRound(t *testing.T, m *module, id ProjectID, want int) {
	t.Helper()
	waitSchedulerCondition(t, fmt.Sprintf("project %d to have %d callers in its round", id, want), func() bool {
		m.sched.mu.Lock()
		w := m.sched.workers[id]
		m.sched.mu.Unlock()
		if w == nil {
			return false
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.inRound) == want
	})
}

func refreshWithBoundedContext(t *testing.T, m *module, id ProjectID) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return m.Refresh(ctx, id)
}

func refreshSlotWaiting(t *testing.T, m *module, id ProjectID) {
	t.Helper()
	waitSchedulerCondition(t, fmt.Sprintf("project %d to wait for an observation slot", id), func() bool {
		m.sched.mu.Lock()
		w := m.sched.workers[id]
		m.sched.mu.Unlock()
		if w == nil {
			return false
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.arming && !w.reading
	})
}

func refreshProject(t *testing.T, name string) Project {
	t.Helper()
	return Project{Name: name, Target: "main", Baseline: "base", RegisteredAt: refreshBase}
}

// TestRefreshWaitsForRoundStartedAfterCall checks that Refresh returns only
// after the round that starts reading after the call completes.
func TestRefreshWaitsForRoundStartedAfterCall(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	started := make(chan time.Time, 4)
	gate := make(chan struct{})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			started <- clk.Now()
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())

	firstAt := refreshReceiveTime(t, started)
	if !firstAt.Equal(refreshBase) {
		t.Fatalf("first round started at %v, want %v", firstAt, refreshBase)
	}

	callAt := clk.Now()
	result := make(chan error, 1)
	go func() { result <- m.Refresh(t.Context(), id) }()
	refreshWaitWantWaiting(t, m, id, 1)
	refreshRequirePending(t, result)

	clk.Advance(5 * time.Second)
	gate <- struct{}{}

	secondAt := refreshReceiveTime(t, started)
	if !secondAt.After(callAt) {
		t.Errorf("round after Refresh started at %v, want after call at %v", secondAt, callAt)
	}
	if want := callAt.Add(5 * time.Second); !secondAt.Equal(want) {
		t.Errorf("round after Refresh started at %v, want %v", secondAt, want)
	}
	refreshRequirePending(t, result)

	gate <- struct{}{}
	if err := refreshWaitResult(t, result); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	waitSchedulerIdle(t, m)
	facts := schedulerFacts(t, m, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(secondAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, secondAt)
	}
	select {
	case at := <-started:
		t.Fatalf("unexpected extra round started at %v", at)
	default:
	}
}

// TestRefreshConcurrentCallersShareOneRound checks that concurrent Refresh
// callers waiting together are served by one shared round.
func TestRefreshConcurrentCallersShareOneRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	started := make(chan time.Time, 4)
	gate := make(chan struct{})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			started <- clk.Now()
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())

	firstAt := refreshReceiveTime(t, started)
	const callers = 3
	results := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() { results <- m.Refresh(t.Context(), id) }()
	}
	refreshWaitWantWaiting(t, m, id, callers)
	for i := 0; i < callers; i++ {
		refreshRequirePending(t, results)
	}

	clk.Advance(2 * time.Second)
	gate <- struct{}{}
	secondAt := refreshReceiveTime(t, started)
	if !secondAt.After(firstAt) {
		t.Fatalf("shared round started at %v, want after %v", secondAt, firstAt)
	}
	refreshWaitWantInRound(t, m, id, callers)
	for i := 0; i < callers; i++ {
		refreshRequirePending(t, results)
	}

	gate <- struct{}{}
	for i := 0; i < callers; i++ {
		if err := refreshWaitResult(t, results); err != nil {
			t.Errorf("caller %d Refresh: %v", i, err)
		}
	}
	waitSchedulerIdle(t, m)
	facts := schedulerFacts(t, m, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(secondAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, secondAt)
	}
	select {
	case at := <-started:
		t.Fatalf("unexpected extra round started at %v", at)
	default:
	}
}

// TestRefreshSourceFailureWritesOthers checks that a failed source in a
// Refresh round returns an error while the other sources' results are written.
func TestRefreshSourceFailureWritesOthers(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	var githubCalls, remoteCalls, cloneCalls atomic.Int64
	m.register(part{
		source: SourceGitHub,
		name:   "issues",
		read: func(context.Context, roundInput) (apply, error) {
			n := githubCalls.Add(1)
			return func(w *snapshotWriter) error {
				return w.PutIssues([]Issue{{Number: int(n), Title: fmt.Sprintf("issue %d", n), Open: true}})
			}, nil
		},
	})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			if remoteCalls.Add(1) > 1 {
				return nil, errors.New("remote down")
			}
			return nil, nil
		},
	})
	m.register(part{
		source: SourceClone,
		name:   "clone",
		read: func(context.Context, roundInput) (apply, error) {
			n := cloneCalls.Add(1)
			return func(w *snapshotWriter) error {
				return w.PutBranches([]Branch{{
					Name:   "main",
					Places: []Place{{Clone: "/clone/app", Commit: fmt.Sprintf("c%d", n)}},
				}})
			}, nil
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	clk.Advance(5 * time.Second)
	refreshAt := clk.Now()
	err := m.Refresh(t.Context(), id)
	appErr := refreshRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "remote") || !strings.Contains(appErr.Detail, "remote down") {
		t.Errorf("detail = %q, want failed source and reason", appErr.Detail)
	}
	if strings.Contains(appErr.Detail, "github") || strings.Contains(appErr.Detail, "clone") {
		t.Errorf("detail = %q, want only the failed source", appErr.Detail)
	}

	facts := schedulerFacts(t, m, id)
	seenIssues := map[int]bool{}
	for _, issue := range facts.Issues {
		seenIssues[issue.Number] = true
	}
	if !seenIssues[1] || !seenIssues[2] {
		t.Errorf("issues = %+v, want the initial and refreshed issues", facts.Issues)
	}
	if len(facts.Branches) != 1 || len(facts.Branches[0].Places) != 1 ||
		facts.Branches[0].Places[0].Commit != "c2" {
		t.Errorf("branches = %+v, want the refreshed branch at c2", facts.Branches)
	}
	if readAt := facts.ReadAt[SourceGitHub]; !readAt.Equal(refreshAt) {
		t.Errorf("ReadAt[github] = %v, want %v", readAt, refreshAt)
	}
	if readAt := facts.ReadAt[SourceClone]; !readAt.Equal(refreshAt) {
		t.Errorf("ReadAt[clone] = %v, want %v", readAt, refreshAt)
	}
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(refreshBase) {
		t.Errorf("ReadAt[remote] = %v, want previous success at %v", readAt, refreshBase)
	}
}

// TestRefreshCallerCancelDoesNotAffectSharedRound checks that canceling a
// queued Refresh caller does not cancel the shared round for another caller.
func TestRefreshCallerCancelDoesNotAffectSharedRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	started := make(chan time.Time, 4)
	gate := make(chan struct{})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			started <- clk.Now()
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())

	firstAt := refreshReceiveTime(t, started)
	ctx, cancel := context.WithCancel(t.Context())
	canceled := make(chan error, 1)
	go func() { canceled <- m.Refresh(ctx, id) }()
	refreshWaitWantWaiting(t, m, id, 1)
	other := make(chan error, 1)
	go func() { other <- m.Refresh(t.Context(), id) }()
	refreshWaitWantWaiting(t, m, id, 2)

	cancel()
	if err := refreshWaitResult(t, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Refresh error = %v, want %v", err, context.Canceled)
	}
	refreshRequirePending(t, other)

	clk.Advance(2 * time.Second)
	gate <- struct{}{}
	secondAt := refreshReceiveTime(t, started)
	if !secondAt.After(firstAt) {
		t.Fatalf("shared round started at %v, want after %v", secondAt, firstAt)
	}
	refreshWaitWantInRound(t, m, id, 1)
	refreshRequirePending(t, other)

	gate <- struct{}{}
	if err := refreshWaitResult(t, other); err != nil {
		t.Fatalf("remaining Refresh: %v", err)
	}
	waitSchedulerIdle(t, m)
	facts := schedulerFacts(t, m, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(secondAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, secondAt)
	}
	select {
	case at := <-started:
		t.Fatalf("unexpected extra round started at %v", at)
	default:
	}
}

// TestRefreshStoppingDeliversImmediately checks that Stop gives a queued
// Refresh caller a stopping error before the reading part returns.
func TestRefreshStoppingDeliversImmediately(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			started <- struct{}{}
			<-release
			return nil, nil
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	<-started

	result := make(chan error, 1)
	go func() { result <- m.Refresh(t.Context(), id) }()
	refreshWaitWantWaiting(t, m, id, 1)

	stopDone := make(chan struct{})
	go func() {
		m.stopScheduler()
		close(stopDone)
	}()

	appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.Stopping)
	if appErr.Detail == "" {
		t.Error("stopping detail is empty")
	}
	requireStillRunning(t, "Stop", stopDone)
	refreshRequireCode(t, m.Refresh(t.Context(), id), apperr.Stopping)

	releaseAll()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-stopDone:
	case <-timer.C:
		t.Fatal("timed out waiting for Stop")
	}
	if !m.Idle() {
		t.Error("Idle is false after Stop")
	}
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.IsZero() {
		t.Errorf("ReadAt[remote] = %v, want empty after canceled round", readAt)
	}
}

// TestRefreshFailuresDoNotOpenOutage checks that repeated failed Refresh calls
// do not count as scheduled failures or open an outage.
func TestRefreshFailuresDoNotOpenOutage(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	var calls atomic.Int64
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			if calls.Add(1) > 1 {
				return nil, errors.New("remote down")
			}
			return nil, nil
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	for i := 0; i < 5; i++ {
		err := m.Refresh(t.Context(), id)
		appErr := refreshRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "remote down") {
			t.Errorf("call %d detail = %q, want remote down", i, appErr.Detail)
		}
		if outages := schedulerOutages(t, m, id); len(outages) != 0 {
			t.Fatalf("after refresh failure %d outages = %+v, want none", i+1, outages)
		}
		row := roundPosition(t, m, id, SourceRemote)
		if row.failures != 0 || row.firstFailureAt != "" {
			t.Fatalf("after refresh failure %d position = %+v, want no failure count", i+1, row)
		}
	}
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.Equal(refreshBase) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, refreshBase)
	}
}

// TestRefreshReturnSeesFacts checks that results written by a Refresh round
// are readable from Facts when Refresh returns.
func TestRefreshReturnSeesFacts(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	var rounds atomic.Int64
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			n := rounds.Add(1)
			return func(w *snapshotWriter) error {
				return w.PutBranches([]Branch{{
					Name:   "main",
					Places: []Place{{Clone: "/clone/app", Commit: fmt.Sprintf("c%d", n)}},
				}})
			}, nil
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	clk.Advance(5 * time.Second)
	refreshAt := clk.Now()
	if err := m.Refresh(t.Context(), id); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	facts := schedulerFacts(t, m, id)
	if len(facts.Branches) != 1 || len(facts.Branches[0].Places) != 1 ||
		facts.Branches[0].Places[0].Commit != "c2" {
		t.Errorf("branches = %+v, want refreshed branch at c2 immediately on return", facts.Branches)
	}
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(refreshAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, refreshAt)
	}
}

// TestRefreshNotStartedReturnsInternal checks that Refresh before Start
// returns an internal error.
func TestRefreshNotStartedReturnsInternal(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	appErr := refreshRequireCode(t, m.Refresh(t.Context(), id), apperr.Internal)
	if appErr.Detail == "" {
		t.Error("not-started detail is empty")
	}
	refreshRequireCode(t, (&module{}).Refresh(t.Context(), 1), apperr.Internal)
}

// TestRefreshUnknownProject checks that Refresh for an unregistered project
// returns unknown-project without starting an executor.
func TestRefreshUnknownProject(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	bogus := id + 1000
	appErr := refreshRequireCode(t, m.Refresh(t.Context(), bogus), apperr.UnknownProject)
	if !strings.Contains(appErr.Detail, "example/app") {
		t.Errorf("detail = %q, want registered project listed", appErr.Detail)
	}
	m.sched.mu.Lock()
	_, exists := m.sched.workers[bogus]
	m.sched.mu.Unlock()
	if exists {
		t.Error("Refresh started an executor for an unknown project")
	}
}

// TestRefreshLowQuotaReadsAllSources checks that Refresh reads all sources
// under low quota and restarts GitHub's five-interval stretch from its start.
func TestRefreshLowQuotaReadsAllSources(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m, _, id := newQuotaTestModule(t, clk, schedulerBase.Add(time.Hour))
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceGitHub, "github", func(ctx context.Context, _ roundInput) error {
		_, err := readGitHubPage(ctx, m.gh, "/repos/example/app", nil)
		return err
	}))
	m.register(rec.part(SourceRemote, "remote", nil))
	m.register(rec.part(SourceClone, "clone", nil))
	startSchedulerForTest(t, m, t.Context())

	all := []Source{SourceGitHub, SourceRemote, SourceClone}
	first := waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, first, all)
	requireEventTimes(t, first, schedulerBase)
	waitSchedulerIdle(t, m)

	clk.Advance(time.Minute)
	second := waitSchedulerEvents(t, rec.events, 2)
	requireEventSources(t, second, []Source{SourceRemote, SourceClone})
	requireEventTimes(t, second, schedulerBase.Add(time.Minute))
	waitSchedulerIdle(t, m)

	clk.Advance(10 * time.Second)
	refreshAt := clk.Now()
	if err := m.Refresh(t.Context(), id); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	refreshed := waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, refreshed, all)
	requireEventTimes(t, refreshed, refreshAt)
	waitSchedulerIdle(t, m)

	if readAt := schedulerFacts(t, m, id).ReadAt[SourceGitHub]; !readAt.Equal(refreshAt) {
		t.Errorf("ReadAt[github] = %v, want %v", readAt, refreshAt)
	}
	for step := 1; step <= lowQuotaIntervalFactor-1; step++ {
		clk.Advance(time.Minute)
		at := refreshAt.Add(time.Duration(step) * time.Minute)
		events := waitSchedulerEvents(t, rec.events, 2)
		requireEventSources(t, events, []Source{SourceRemote, SourceClone})
		requireEventTimes(t, events, at)
		waitSchedulerIdle(t, m)
	}
	clk.Advance(time.Minute)
	at := refreshAt.Add(time.Duration(lowQuotaIntervalFactor) * time.Minute)
	events := waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, events, all)
	requireEventTimes(t, events, at)
	waitSchedulerIdle(t, m)
	if outages := schedulerOutages(t, m, id); len(outages) != 0 {
		t.Errorf("outages while quota is low = %+v, want none", outages)
	}
}

// TestRefreshRateLimitedStillFails checks that Refresh during a rate limit
// pause still fails without sending a request or opening an outage.
func TestRefreshRateLimitedStillFails(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	server := fakegithub.New(t, clk.Now)
	server.SetRepo("example/app", fakegithub.Repo{})
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour, GitHubAPI: server.URL()})
	m.register(part{
		source: SourceGitHub,
		name:   "github",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			_, err := readGitHubPage(ctx, m.gh, "/repos/example/app", nil)
			return nil, err
		},
	})
	m.register(part{source: SourceRemote, name: "remote", read: func(context.Context, roundInput) (apply, error) {
		return nil, nil
	}})
	m.register(part{source: SourceClone, name: "clone", read: func(context.Context, roundInput) (apply, error) {
		return nil, nil
	}})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)
	if got := len(server.Requests()); got != 1 {
		t.Fatalf("requests after initial round = %d, want 1", got)
	}

	server.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: time.Hour})
	clk.Advance(10 * time.Second)
	first := refreshRequireCode(t, m.Refresh(t.Context(), id), apperr.ExternalUnavailable)
	if !strings.Contains(first.Detail, "github") || !strings.Contains(first.Detail, "rate limit") {
		t.Errorf("detail = %q, want github and rate limit reason", first.Detail)
	}
	if got := len(server.Requests()); got != 2 {
		t.Fatalf("requests after rate limited refresh = %d, want 2", got)
	}

	clk.Advance(10 * time.Second)
	second := refreshRequireCode(t, m.Refresh(t.Context(), id), apperr.ExternalUnavailable)
	if !strings.Contains(second.Detail, "github") || !strings.Contains(second.Detail, "rate limit") {
		t.Errorf("paused detail = %q, want github and rate limit reason", second.Detail)
	}
	if got := len(server.Requests()); got != 2 {
		t.Errorf("requests during paused refresh = %d, want 2", got)
	}
	if outages := schedulerOutages(t, m, id); len(outages) != 0 {
		t.Errorf("outages after refresh rate limits = %+v, want none", outages)
	}
}

// TestRefreshSharesRoundWaitingForSlot checks that a Refresh caller shares the
// round already waiting for a slot and the round's failure counts by the cause
// at the start of reading.
func TestRefreshSharesRoundWaitingForSlot(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	m.slots = 1
	startedA := make(chan struct{}, 1)
	startedB := make(chan time.Time, 1)
	releaseA := make(chan struct{})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			if in.Project.Name == "example/a" {
				startedA <- struct{}{}
				select {
				case <-releaseA:
					return nil, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			startedB <- clk.Now()
			return nil, errors.New("b down")
		},
	})
	idA := addProject(t, m, refreshProject(t, "example/a"), "/clone/a")
	startSchedulerForTest(t, m, t.Context())
	<-startedA

	idB := addProject(t, m, refreshProject(t, "example/b"), "/clone/b")
	m.observe(idB)
	refreshSlotWaiting(t, m, idB)

	callAt := clk.Now()
	result := make(chan error, 1)
	go func() { result <- m.Refresh(t.Context(), idB) }()
	refreshWaitWantWaiting(t, m, idB, 1)
	refreshRequirePending(t, result)
	select {
	case at := <-startedB:
		t.Fatalf("project b started reading at %v while project a held the only slot", at)
	default:
	}

	clk.Advance(5 * time.Second)
	close(releaseA)
	bAt := refreshReceiveTime(t, startedB)
	if !bAt.After(callAt) {
		t.Errorf("shared slot round started at %v, want after call at %v", bAt, callAt)
	}
	appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "remote") || !strings.Contains(appErr.Detail, "b down") {
		t.Errorf("detail = %q, want remote and b down", appErr.Detail)
	}
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, idB, SourceRemote); row.failures != 1 || row.firstFailureAt != timeText(bAt) {
		t.Errorf("position for shared slot round = %+v, want failures 1 from %v", row, bAt)
	}
	if outages := schedulerOutages(t, m, idB); len(outages) != 0 {
		t.Errorf("outages for shared slot round = %+v, want none", outages)
	}
	if readAt := schedulerFacts(t, m, idA).ReadAt[SourceRemote]; !readAt.Equal(refreshBase) {
		t.Errorf("ReadAt[a] = %v, want %v", readAt, refreshBase)
	}
}

// TestRefreshScheduledWaitingSlotCountsFailure checks that a Refresh caller
// joining a scheduled round waiting for a slot does not change its cause: the
// round's failure still counts toward consecutive failures.
func TestRefreshScheduledWaitingSlotCountsFailure(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	m.slots = 1
	startedA := make(chan struct{}, 1)
	releaseA := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseA) }) }
	t.Cleanup(release)
	startedB := make(chan time.Time, 1)
	var holdA, failB atomic.Bool
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			if in.Project.Name == "example/a" {
				if holdA.Swap(false) {
					startedA <- struct{}{}
					select {
					case <-releaseA:
						return nil, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return nil, nil
			}
			if failB.Load() {
				startedB <- clk.Now()
				return nil, errors.New("b down")
			}
			return nil, nil
		},
	})
	idA := addProject(t, m, refreshProject(t, "example/a"), "/clone/a")
	idB := addProject(t, m, refreshProject(t, "example/b"), "/clone/b")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	holdA.Store(true)
	failB.Store(true)
	m.observe(idA)
	refreshWaitSignal(t, "project a to hold the slot", startedA)

	clk.Advance(time.Minute)
	refreshSlotWaiting(t, m, idB)
	callAt := clk.Now()
	result := make(chan error, 1)
	go func() { result <- m.Refresh(t.Context(), idB) }()
	refreshWaitWantWaiting(t, m, idB, 1)
	refreshRequirePending(t, result)

	clk.Advance(5 * time.Second)
	release()
	bAt := refreshReceiveTime(t, startedB)
	if !bAt.After(callAt) {
		t.Errorf("scheduled slot round started at %v, want after call at %v", bAt, callAt)
	}
	appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "remote") || !strings.Contains(appErr.Detail, "b down") {
		t.Errorf("detail = %q, want remote and b down", appErr.Detail)
	}
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, idB, SourceRemote); row.failures != 1 || row.firstFailureAt != timeText(bAt) {
		t.Errorf("position for scheduled slot round = %+v, want failures 1 from %v", row, bAt)
	}
	if outages := schedulerOutages(t, m, idB); len(outages) != 0 {
		t.Errorf("outages for scheduled slot round = %+v, want none", outages)
	}
}

// TestRefreshConcurrentBatchesDoNotCountScheduledFailures checks that
// concurrent Refresh calls that fail keep the scheduled failure count at its
// initial value and open no outage.
func TestRefreshConcurrentBatchesDoNotCountScheduledFailures(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			return nil, errors.New("remote down")
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, id, SourceRemote); row.failures != 1 {
		t.Fatalf("initial position = %+v, want failures 1", row)
	}

	const (
		batches = 150
		callers = 2
	)
	for batch := 0; batch < batches; batch++ {
		results := make(chan error, callers)
		start := make(chan struct{})
		for caller := 0; caller < callers; caller++ {
			go func() {
				<-start
				results <- m.Refresh(t.Context(), id)
			}()
		}
		close(start)
		for caller := 0; caller < callers; caller++ {
			appErr := refreshRequireCode(t, refreshWaitResult(t, results), apperr.ExternalUnavailable)
			if !strings.Contains(appErr.Detail, "remote down") {
				t.Fatalf("batch %d detail = %q, want remote down", batch, appErr.Detail)
			}
		}
	}
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, id, SourceRemote); row.failures != 1 || row.firstFailureAt != timeText(refreshBase) {
		t.Fatalf("position after concurrent refreshes = %+v, want failures 1 from %v", row, refreshBase)
	}
	if outages := schedulerOutages(t, m, id); len(outages) != 0 {
		t.Fatalf("outages after concurrent refreshes = %+v, want none", outages)
	}
}

// TestRefreshCanceledBeforeReadingDoesNotCountFailure checks that a refresh
// canceled while its woken round waits for a slot leaves the scheduled failure
// count and outages unchanged.
func TestRefreshCanceledBeforeReadingDoesNotCountFailure(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	m.slots = 1
	holdB := atomic.Bool{}
	gates := make(chan chan struct{}, 4)
	enteredB := make(chan struct{}, 4)
	idA := addProject(t, m, refreshProject(t, "example/a"), "/clone/a")
	idB := addProject(t, m, refreshProject(t, "example/b"), "/clone/b")
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			if in.Project.ID == idB {
				if holdB.Load() {
					gate := <-gates
					enteredB <- struct{}{}
					select {
					case <-gate:
						return nil, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return nil, nil
			}
			return nil, errors.New("a down")
		},
	})
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, idA, SourceRemote); row.failures != 1 {
		t.Fatalf("initial position for a = %+v, want failures 1", row)
	}

	for i := 0; i < 3; i++ {
		gate := make(chan struct{})
		gates <- gate
		holdB.Store(true)
		m.observe(idB)
		select {
		case <-enteredB:
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for project b to hold the slot")
		}

		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- m.Refresh(ctx, idA) }()
		refreshWaitWantWaiting(t, m, idA, 1)
		refreshSlotWaiting(t, m, idA)
		cancel()
		if err := refreshWaitResult(t, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Refresh error = %v, want %v", err, context.Canceled)
		}

		close(gate)
		waitSchedulerIdle(t, m)
		if row := roundPosition(t, m, idA, SourceRemote); row.failures != 1 || row.firstFailureAt != timeText(refreshBase) {
			t.Fatalf("iteration %d position for a = %+v, want failures 1 from %v", i+1, row, refreshBase)
		}
		if outages := schedulerOutages(t, m, idA); len(outages) != 0 {
			t.Fatalf("iteration %d outages for a = %+v, want none", i+1, outages)
		}
	}
}

// TestRefreshCallerCancelDuringSharedRound checks that canceling one caller
// already inside a shared round leaves the other caller and the round intact.
func TestRefreshCallerCancelDuringSharedRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	entered := make(chan struct{}, 4)
	starts := make(chan time.Time, 4)
	gates := make(chan chan struct{}, 4)
	var calls atomic.Int32
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			calls.Add(1)
			starts <- clk.Now()
			entered <- struct{}{}
			var gate chan struct{}
			select {
			case gate = <-gates:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	gate1 := make(chan struct{})
	gates <- gate1
	startSchedulerForTest(t, m, t.Context())

	refreshWaitSignal(t, "the first round to start", entered)
	select {
	case at := <-starts:
		if !at.Equal(refreshBase) {
			t.Fatalf("first round started at %v, want %v", at, refreshBase)
		}
	default:
		t.Fatal("first round start time was not recorded")
	}

	ctxA, cancelA := context.WithCancel(t.Context())
	resultA := make(chan error, 1)
	resultB := make(chan error, 1)
	go func() { resultA <- m.Refresh(ctxA, id) }()
	go func() { resultB <- m.Refresh(t.Context(), id) }()
	refreshWaitWantWaiting(t, m, id, 2)
	refreshRequirePending(t, resultA)
	refreshRequirePending(t, resultB)

	clk.Advance(2 * time.Second)
	secondAt := clk.Now()
	gate2 := make(chan struct{})
	gates <- gate2
	close(gate1)
	refreshWaitSignal(t, "the shared round to start", entered)
	refreshWaitWantInRound(t, m, id, 2)
	if got := <-starts; !got.Equal(secondAt) {
		t.Fatalf("shared round started at %v, want %v", got, secondAt)
	}

	cancelA()
	if err := refreshWaitResult(t, resultA); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller error = %v, want %v", err, context.Canceled)
	}
	refreshRequirePending(t, resultB)
	if m.Idle() {
		t.Fatal("Idle is true while the shared round is still reading")
	}

	close(gate2)
	if err := refreshWaitResult(t, resultB); err != nil {
		t.Fatalf("remaining caller Refresh: %v", err)
	}
	waitSchedulerIdle(t, m)
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.Equal(secondAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, secondAt)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("rounds started = %d, want 2", got)
	}
}

// TestRefreshSoleCallerCancelDuringRound checks that canceling the only caller
// while its round is reading still lets the round finish and write ReadAt.
func TestRefreshSoleCallerCancelDuringRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	gate := make(chan struct{})
	entered := make(chan struct{}, 2)
	var calls atomic.Int32
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, _ roundInput) (apply, error) {
			if calls.Add(1) == 1 {
				return nil, nil
			}
			entered <- struct{}{}
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)

	clk.Advance(3 * time.Second)
	roundAt := clk.Now()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- m.Refresh(ctx, id) }()
	refreshWaitSignal(t, "the refresh round to start", entered)
	refreshWaitWantInRound(t, m, id, 1)
	cancel()
	if err := refreshWaitResult(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller error = %v, want %v", err, context.Canceled)
	}
	if m.Idle() {
		t.Fatal("Idle is true while the round is still reading")
	}

	close(gate)
	waitSchedulerIdle(t, m)
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.Equal(roundAt) {
		t.Errorf("ReadAt[remote] = %v, want %v", readAt, roundAt)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("rounds started = %d, want 2", got)
	}
}

// TestRefreshStoppingDeliversToInRoundCaller checks that Stop immediately
// gives a stopping error to a caller already in the reading round before the
// part returns.
func TestRefreshStoppingDeliversToInRoundCaller(t *testing.T) {
	t.Parallel()

	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
	gate1 := make(chan struct{})
	gate2 := make(chan struct{})
	var gate1Once, gate2Once sync.Once
	releaseFirst := func() { gate1Once.Do(func() { close(gate1) }) }
	releaseAll := func() {
		releaseFirst()
		gate2Once.Do(func() { close(gate2) })
	}
	entered := make(chan struct{}, 2)
	var calls atomic.Int32
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			n := calls.Add(1)
			entered <- struct{}{}
			if n == 1 {
				<-gate1
			} else {
				<-gate2
			}
			return nil, nil
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	startSchedulerForTest(t, m, t.Context())
	t.Cleanup(releaseAll)

	refreshWaitSignal(t, "the first round to start", entered)
	result := make(chan error, 1)
	go func() { result <- m.Refresh(t.Context(), id) }()
	refreshWaitWantWaiting(t, m, id, 1)
	releaseFirst()
	refreshWaitSignal(t, "the refresh round to start", entered)
	refreshWaitWantInRound(t, m, id, 1)

	stopDone := make(chan struct{})
	go func() {
		m.stopScheduler()
		close(stopDone)
	}()
	appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.Stopping)
	if appErr.Detail == "" {
		t.Error("stopping detail is empty")
	}
	requireStillRunning(t, "Stop", stopDone)

	releaseAll()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-stopDone:
	case <-timer.C:
		t.Fatal("timed out waiting for Stop")
	}
	if !m.Idle() {
		t.Error("Idle is false after Stop")
	}
}

// TestRefreshStartContextEndReturnsStopping checks that ending the context
// given to Start without Stop makes Refresh return stopping for an in-round
// caller, a slot-waiting caller, and later calls, with Idle true once executors
// exit.
func TestRefreshStartContextEndReturnsStopping(t *testing.T) {
	t.Parallel()

	t.Run("in round", func(t *testing.T) {
		clk := testclock.New(refreshBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
		entered := make(chan struct{}, 2)
		var calls atomic.Int32
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(ctx context.Context, _ roundInput) (apply, error) {
				if calls.Add(1) == 1 {
					return nil, nil
				}
				entered <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
		startCtx, kill := context.WithCancel(t.Context())
		defer kill()
		startSchedulerForTest(t, m, startCtx)
		waitSchedulerIdle(t, m)

		result := make(chan error, 1)
		go func() { result <- m.Refresh(t.Context(), id) }()
		refreshWaitSignal(t, "the refresh round to start", entered)
		refreshWaitWantInRound(t, m, id, 1)
		kill()
		appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.Stopping)
		if appErr.Detail == "" {
			t.Error("stopping detail is empty")
		}
		waitSchedulerCondition(t, "scheduler to be idle after Start context ended", m.Idle)
		refreshRequireCode(t, refreshWithBoundedContext(t, m, id), apperr.Stopping)
	})

	t.Run("waiting for slot", func(t *testing.T) {
		clk := testclock.New(refreshBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
		m.slots = 1
		startedA := make(chan struct{}, 1)
		var idA, idB ProjectID
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(ctx context.Context, in roundInput) (apply, error) {
				if in.Project.ID == idA {
					startedA <- struct{}{}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return nil, nil
			},
		})
		idA = addProject(t, m, refreshProject(t, "example/a"), "/clone/a")
		startCtx, kill := context.WithCancel(t.Context())
		defer kill()
		startSchedulerForTest(t, m, startCtx)
		refreshWaitSignal(t, "project a to hold the slot", startedA)

		idB = addProject(t, m, refreshProject(t, "example/b"), "/clone/b")
		m.observe(idB)
		waitSchedulerSlotWaiting(t, m, idB)
		callerCtx, cancelCaller := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelCaller()
		result := make(chan error, 1)
		go func() { result <- m.Refresh(callerCtx, idB) }()
		refreshWaitWantWaiting(t, m, idB, 1)
		kill()
		appErr := refreshRequireCode(t, refreshWaitResult(t, result), apperr.Stopping)
		if appErr.Detail == "" {
			t.Error("stopping detail is empty")
		}
		waitSchedulerCondition(t, "scheduler to be idle after Start context ended", m.Idle)
		refreshRequireCode(t, refreshWithBoundedContext(t, m, idB), apperr.Stopping)
	})

	t.Run("idle executor", func(t *testing.T) {
		clk := testclock.New(refreshBase)
		m := openModule(t, Options{Clock: clk, PollInterval: time.Hour})
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				return nil, nil
			},
		})
		id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
		startCtx, kill := context.WithCancel(t.Context())
		defer kill()
		startSchedulerForTest(t, m, startCtx)
		waitSchedulerIdle(t, m)
		kill()
		waitSchedulerCondition(t, "scheduler to be idle after Start context ended", m.Idle)
		refreshRequireCode(t, refreshWithBoundedContext(t, m, id), apperr.Stopping)
	})
}

// TestRefreshWriteFaultReturnsInternal checks that a failed write of Refresh
// results returns an internal error explaining the write failure.
func TestRefreshWriteFaultReturnsInternal(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	clk := testclock.New(refreshBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Hour}, snapshotFaultModule(fault))
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			return nil, errors.New("remote down")
		},
	})
	id := addProject(t, m, refreshProject(t, "example/app"), "/clone/app")
	err := m.commitPart(t.Context(), id, nil, func(tx *gorm.DB) error {
		for i := 0; i < outageFailureThreshold; i++ {
			startedAt := refreshBase.Add(-time.Duration(outageFailureThreshold-i) * time.Minute)
			if writeErr := m.sourceFailed(tx, id, SourceRemote, startedAt, true, "old detail"); writeErr != nil {
				return writeErr
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed open outage: %v", err)
	}
	startSchedulerForTest(t, m, t.Context())
	waitSchedulerIdle(t, m)
	if outages := schedulerOutages(t, m, id); len(outages) != 1 || !outages[0].To.IsZero() {
		t.Fatalf("outages before refresh = %+v, want one open outage", outages)
	}

	clk.Advance(5 * time.Second)
	fault.Arm(1)
	appErr := refreshRequireCode(t, m.Refresh(t.Context(), id), apperr.Internal)
	if !fault.Fired() {
		t.Error("write fault did not fire during Refresh")
	}
	if !strings.Contains(appErr.Detail, "to the database") {
		t.Errorf("detail = %q, want write failure explanation", appErr.Detail)
	}
}
