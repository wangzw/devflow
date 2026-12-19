package testkit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
)

func shortenSettleTimeout(t *testing.T, limit time.Duration) {
	t.Helper()
	old := settleTimeout
	settleTimeout = limit
	t.Cleanup(func() { settleTimeout = old })
}

func shortenWaitForTimeout(t *testing.T, limit time.Duration) {
	t.Helper()
	old := waitForTimeout
	waitForTimeout = limit
	t.Cleanup(func() { waitForTimeout = old })
}

func mustValues(t *testing.T, svc probeService, want ...string) {
	t.Helper()
	got, err := svc.Values()
	if err != nil {
		t.Fatalf("reading probe values: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("probe values = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("probe values = %v, want %v", got, want)
		}
	}
}

func runTestkitChildTest(t testing.TB, pattern string, env ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+pattern, "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child test %s timed out after %s:\n%s", pattern, time.Minute, out)
	}
	if err != nil {
		t.Fatalf("child test %s failed: %v\n%s", pattern, err, out)
	}
	return string(out)
}

// TestHarnessRestartRetriesWhenPortIsInUse checks that a harness whose chosen
// port is held by a competing listener starts and restarts.
func TestHarnessRestartRetriesWhenPortIsInUse(t *testing.T) {
	h := NewHarness(t, withTestModules(staticModules()))
	h.Start()
	firstURL := h.URL()
	h.Restart()
	if h.URL() != firstURL {
		t.Fatalf("URL after Restart = %q, want %q", h.URL(), firstURL)
	}
	h.Stop()
}

// TestHarnessRestartRetriesWhenPortIsInUseWithCompetingListener checks that
// the harness retries its first start when a competing listener holds the
// chosen port, then restarts on the bound port.
func TestHarnessRestartRetriesWhenPortIsInUseWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestHarnessRestartRetriesWhenPortIsInUse$", competingHarnessPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestHarnessRestartRetriesWhenPortIsInUse",
		"competing harness listener occupied",
		"while the port is in use; retrying",
		"competing harness listener found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestHarnessCompetingPortStartsOnce checks that a competing listener on the
// selected port does not repeat module callbacks or configuration callbacks.
func TestHarnessCompetingPortStartsOnce(t *testing.T) {
	recorder := &lifecycleRecorder{}
	module := core.Module{
		Name: "harness-competing-port-lifecycle",
		New: func(context.Context, *core.Registry) (any, error) {
			recorder.add("new")
			return struct{}{}, nil
		},
		Migrate: func(context.Context, *core.Registry, any) error {
			recorder.add("migrate")
			return nil
		},
		Init: func(context.Context, *core.Registry, any) error {
			recorder.add("init")
			return nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			recorder.add("start")
			return nil
		},
		Stop: func(context.Context, *core.Registry, any) error {
			recorder.add("stop")
			return nil
		},
	}
	moduleConfigCalls := 0
	withConfigCalls := 0
	h := NewHarness(t,
		withTestModules(func(host.Config, clock.Clock) []core.Module {
			moduleConfigCalls++
			return []core.Module{module}
		}),
		WithConfig(func(*host.Config) {
			withConfigCalls++
		}),
	)
	h.Start()
	if moduleConfigCalls != 1 {
		t.Fatalf("module config callback count after Start = %d, want 1", moduleConfigCalls)
	}
	if withConfigCalls != 1 {
		t.Fatalf("WithConfig callback count after Start = %d, want 1", withConfigCalls)
	}
	if got, want := strings.Join(recorder.snapshot(), ","), "new,migrate,init,start"; got != want {
		t.Fatalf("lifecycle events after Start = %s, want %s", got, want)
	}
	h.Stop()
	if got, want := strings.Join(recorder.snapshot(), ","), "new,migrate,init,start,stop"; got != want {
		t.Fatalf("lifecycle events after Stop = %s, want %s", got, want)
	}
}

// TestHarnessCompetingPortStartsOnceWithCompetingListener runs
// TestHarnessCompetingPortStartsOnce with a competing listener on the selected port.
func TestHarnessCompetingPortStartsOnceWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestHarnessCompetingPortStartsOnce$", competingHarnessPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestHarnessCompetingPortStartsOnce",
		"competing harness listener occupied",
		"while the port is in use; retrying",
		"competing harness listener found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestHarnessRestartStopsBeforeStartingWithCompetingListener runs
// TestHarnessRestartStopsBeforeStarting with a competing listener on the selected port.
func TestHarnessRestartStopsBeforeStartingWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestHarnessRestartStopsBeforeStarting$", competingHarnessPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestHarnessRestartStopsBeforeStarting",
		"competing harness listener occupied",
		"while the port is in use; retrying",
		"competing harness listener found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestHarnessRestartChangesOptionsWithCompetingListener runs
// TestHarnessRestartChangesOptions with a competing listener on the selected port.
func TestHarnessRestartChangesOptionsWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestHarnessRestartChangesOptions$", competingHarnessPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestHarnessRestartChangesOptions",
		"competing harness listener occupied",
		"while the port is in use; retrying",
		"competing harness listener found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestHarnessRestartFailsWhenBoundPortOccupied checks that Restart fails
// immediately without starting modules when the bound port is held.
func TestHarnessRestartFailsWhenBoundPortOccupied(t *testing.T) {
	recorder := &lifecycleRecorder{}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(lifecycleModule("harness-restart-occupied", recorder, nil))))
	})
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Stop() })
	if got, want := strings.Join(recorder.snapshot(), ","), "new,start,stop"; got != want {
		t.Fatalf("lifecycle events before occupied Restart = %s, want %s", got, want)
	}
	addr := strings.TrimPrefix(h.URL(), "http://")
	competitor, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("occupying bound address %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = competitor.Close() })

	startedAt := time.Now()
	runInHarnessGoroutine(func() { h.Restart() })
	elapsed := time.Since(startedAt)
	if !rec.didFail() {
		t.Fatalf("Restart on occupied bound address %s did not fail", addr)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("Restart on occupied bound address took %s, want immediate failure", elapsed)
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{addr, "in use"} {
		if !strings.Contains(message, want) {
			t.Fatalf("Restart failure output %q does not contain %q", message, want)
		}
	}
	if got, want := strings.Join(recorder.snapshot(), ","), "new,start,stop"; got != want {
		t.Fatalf("lifecycle events after occupied Restart = %s, want %s", got, want)
	}
	rec.runCleanups()
}

// TestHarnessStartStopRestartWithCompetingListener checks that
// TestHarnessStartStopRestart passes when a competing listener holds the
// harness's initially selected port.
func TestHarnessStartStopRestartWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestHarnessStartStopRestart$", competingHarnessPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestHarnessStartStopRestart",
		"competing harness listener occupied",
		"while the port is in use; retrying",
		"competing harness listener found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestHarnessStartStopRestart checks the clock start, the aliases, and that Stop and Kill
// restart on the same directory and port with content preserved and without Kill running
// module Stop.
func TestHarnessStartStopRestart(t *testing.T) {
	factory := newProbeFactory("harness-probe", 0, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	startAt := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	if got := h.Clock().Now(); !got.Equal(startAt) || got.Location() != time.UTC {
		t.Fatalf("Clock().Now() = %v, want %v UTC", got, startAt)
	}
	checkAliases := func(*ManualClock, *FakeGitHub, *SandboxRepo) {}
	checkAliases(h.Clock(), h.GitHub(), h.Repo("acme/widget"))
	if calls := len(h.GitHub().Requests()); calls != 0 {
		// Repo does not call GitHub itself; any request here would be a test bug.
		t.Fatalf("GitHub requests before Start = %d, want 0", calls)
	}
	h.mu.Lock()
	running := h.running
	inst := h.inst
	started := h.started
	url := h.url
	competingPort := h.competingPort
	port := h.port
	h.mu.Unlock()
	if running || inst != nil || started || url != "" {
		t.Fatalf("Harness is running before Start")
	}
	// A competing listener can hold the selected port; the synchronized state
	// above is the observable check that this Harness has not started.
	if !competingPort {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("port %d is listening before Start", port)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Fatalf("checking port %d before Start: %v", port, err)
		}
	}

	h.Start()
	firstURL := h.URL()
	if !strings.HasPrefix(firstURL, "http://127.0.0.1:") {
		t.Fatalf("URL() = %q, want 127.0.0.1 address", firstURL)
	}
	firstClock := h.Clock()
	svc := Resolve[probeService](h)
	if err := svc.Insert("one"); err != nil {
		t.Fatalf("insert one: %v", err)
	}
	h.Settle()
	if got := factory.state.stopCount(); got != 0 {
		t.Fatalf("module Stop count before stopping the service = %d, want 0", got)
	}

	h.Stop()
	if got := factory.state.stopCount(); got != 1 {
		t.Fatalf("module Stop count after Stop = %d, want 1", got)
	}
	if got := h.Clock().Now(); !got.Equal(startAt) {
		t.Fatalf("manual clock moved across Stop: %v", got)
	}

	h.Start()
	if h.URL() != firstURL {
		t.Fatalf("URL after Stop restart = %q, want %q", h.URL(), firstURL)
	}
	if h.Clock() != firstClock {
		t.Fatalf("manual clock was replaced across Stop restart")
	}
	svc = Resolve[probeService](h)
	mustValues(t, svc, "one")
	if err := svc.Insert("two"); err != nil {
		t.Fatalf("insert two: %v", err)
	}
	h.Settle()

	h.Kill()
	if got := factory.state.stopCount(); got != 1 {
		t.Fatalf("module Stop count after Kill = %d, want 1", got)
	}
	h.Restart()
	if h.URL() != firstURL {
		t.Fatalf("URL after Kill restart = %q, want %q", h.URL(), firstURL)
	}
	if got := factory.state.stopCount(); got != 1 {
		t.Fatalf("module Stop count after Kill Restart = %d, want 1", got)
	}
	svc = Resolve[probeService](h)
	mustValues(t, svc, "one", "two")

	h.Stop()
	if got := factory.state.stopCount(); got != 2 {
		t.Fatalf("module Stop count after second ordered Stop = %d, want 2", got)
	}
}

// TestHarnessRestartChangesOptions checks the default configuration and WithConfig ordering,
// and that Restart options replace earlier options rather than composing them.
func TestHarnessRestartChangesOptions(t *testing.T) {
	factory := newProbeFactory("harness-probe", 0, nil)
	migrations := harnessMigrations(t)
	var seen []host.Config
	var defaultsSeen host.Config
	withConfigCalls := 0
	modules := withTestModules(
		staticModules(migrations),
		func(c host.Config, clk clock.Clock) []core.Module {
			seen = append(seen, c)
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, modules, WithConfig(func(c *host.Config) {
		withConfigCalls++
		defaultsSeen = *c
		c.External.PollInterval = 5 * time.Minute
		c.Notify.Retention = 12 * time.Hour
	}))
	if got := h.Config(); got != (host.Config{}) {
		t.Fatalf("Config before Start = %+v, want zero Config", got)
	}
	h.Start()

	if len(seen) != 1 {
		t.Fatalf("module configs seen after Start = %d, want 1", len(seen))
	}
	if withConfigCalls != 1 {
		t.Fatalf("WithConfig callback count after Start = %d, want 1", withConfigCalls)
	}
	defaultRules := seen[0].Reconcile.Rules
	if !strings.HasSuffix(filepath.ToSlash(defaultRules), "skills/devflow-workflow/rules.yaml") {
		t.Fatalf("default rules path = %q, want repository rules.yaml", defaultRules)
	}
	if _, err := os.Stat(defaultRules); err != nil {
		t.Fatalf("default rules file %q: %v", defaultRules, err)
	}
	if defaultsSeen.External.PollInterval != time.Minute ||
		defaultsSeen.Notify.Retention != 720*time.Hour ||
		defaultsSeen.Reconcile.Grace != 20*time.Minute {
		t.Fatalf("WithConfig did not run after defaults: %+v", defaultsSeen)
	}
	cfg := seen[0]
	if cfg.DataDir != h.DataDir() {
		t.Fatalf("config DataDir = %q, want %q", cfg.DataDir, h.DataDir())
	}
	if cfg.LogLevel != "info" || cfg.WriteTimeout != 5*time.Minute || cfg.Drain != 10*time.Second {
		t.Fatalf("host defaults not filled: %+v", cfg)
	}
	if cfg.Address != strings.TrimPrefix(h.URL(), "http://") {
		t.Fatalf("config Address = %q, want %q", cfg.Address, strings.TrimPrefix(h.URL(), "http://"))
	}
	if cfg.External.GitHubAPI != h.GitHub().URL() {
		t.Fatalf("config GitHubAPI = %q, want %q", cfg.External.GitHubAPI, h.GitHub().URL())
	}
	if cfg.External.PollInterval != 5*time.Minute || cfg.Notify.Retention != 12*time.Hour {
		t.Fatalf("WithConfig overrides not applied: poll=%s retention=%s", cfg.External.PollInterval, cfg.Notify.Retention)
	}
	if cfg.Reconcile.Interval != time.Minute || cfg.Reconcile.Grace != 20*time.Minute {
		t.Fatalf("reconcile defaults changed: interval=%s grace=%s", cfg.Reconcile.Interval, cfg.Reconcile.Grace)
	}
	if got := h.Config(); got != seen[0] {
		t.Fatalf("Config after Start = %+v, want started config %+v", got, seen[0])
	}
	clockBefore := h.Clock()

	secondRules := filepath.Join(t.TempDir(), "second-rules.yaml")
	restartConfigCalls := 0
	h.Restart(WithConfig(func(c *host.Config) {
		restartConfigCalls++
		c.Reconcile.Grace = 2 * time.Hour
	}), WithRules(secondRules))
	if len(seen) != 2 {
		t.Fatalf("module configs seen after Restart = %d, want 2", len(seen))
	}
	if restartConfigCalls != 1 {
		t.Fatalf("Restart WithConfig callback count = %d, want 1", restartConfigCalls)
	}
	if withConfigCalls != 1 {
		t.Fatalf("initial WithConfig callback count after Restart = %d, want 1", withConfigCalls)
	}
	cfg = seen[1]
	if cfg.External.PollInterval != time.Minute || cfg.Notify.Retention != 720*time.Hour {
		t.Fatalf("Restart WithConfig kept a previous callback: poll=%s retention=%s", cfg.External.PollInterval, cfg.Notify.Retention)
	}
	if cfg.Reconcile.Grace != 2*time.Hour {
		t.Fatalf("Restart config Grace = %s, want 2h", cfg.Reconcile.Grace)
	}
	if cfg.Reconcile.Rules != secondRules {
		t.Fatalf("Restart rules = %q, want %q", cfg.Reconcile.Rules, secondRules)
	}
	if cfg.Address != strings.TrimPrefix(h.URL(), "http://") {
		t.Fatalf("Restart config Address = %q, want %q", cfg.Address, strings.TrimPrefix(h.URL(), "http://"))
	}
	if got := h.Config(); got != seen[1] {
		t.Fatalf("Config after Restart = %+v, want restarted config %+v", got, seen[1])
	}
	if h.Clock() != clockBefore || !h.Clock().Now().Equal(time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("Restart changed the manual clock")
	}
	h.Stop()
}

// TestHarnessRestartStopsBeforeStarting checks that Restart runs the ordered Stop of the running
// module before starting the new one.
func TestHarnessRestartStopsBeforeStarting(t *testing.T) {
	recorder := &lifecycleRecorder{}
	h := NewHarness(t, withTestModules(staticModules(lifecycleModule("harness-restart-order", recorder, nil))))
	h.Start()
	h.Restart()
	got := strings.Join(recorder.snapshot(), ",")
	if want := "new,start,stop,new,start"; got != want {
		t.Fatalf("lifecycle events after Restart = %s, want %s", got, want)
	}
	h.Stop()
	if got := strings.Join(recorder.snapshot(), ","); got != "new,start,stop,new,start,stop" {
		t.Fatalf("lifecycle events after Stop = %s", got)
	}
}

// TestHarnessRestartStopErrorFailsTest checks that an error from the ordered Stop before Restart
// fails the test and prevents the new service from starting.
func TestHarnessRestartStopErrorFailsTest(t *testing.T) {
	stopErr := errors.New("restart stop failed for test")
	recorder := &lifecycleRecorder{}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(lifecycleModule("harness-restart-stop-error", recorder, stopErr))))
	})
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Restart() })
	if !rec.didFail() {
		t.Fatalf("Restart did not fail the test when ordered Stop returned an error")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"stopping the service before Restart", stopErr.Error()} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure output %q does not contain %q", message, want)
		}
	}
	if got := strings.Join(recorder.snapshot(), ","); got != "new,start,stop" {
		t.Fatalf("lifecycle events after failed Restart = %s, want no new start", got)
	}
	rec.runCleanups()
}

// TestHarnessRestartReplacesPlugins checks that Restart WithPlugins replaces the earlier plugin
// list and installs a repeated plugin once.
func TestHarnessRestartReplacesPlugins(t *testing.T) {
	first := &harnessMarkerPlugin{pluginName: "harness-plugin-first"}
	second := &harnessMarkerPlugin{pluginName: "harness-plugin-second"}
	h := NewHarness(t, WithPlugins(speeddb.Plugin{Plugin: first}), withTestModules(staticModules()))
	h.Start()
	if got := first.initCount.Load(); got != 1 {
		t.Fatalf("first plugin Initialize count after Start = %d, want 1", got)
	}
	h.Restart(WithPlugins(speeddb.Plugin{Plugin: first}, speeddb.Plugin{Plugin: first}))
	if got := first.initCount.Load(); got != 2 {
		t.Fatalf("first plugin Initialize count after repeated plugin Restart = %d, want 1 more", got)
	}
	h.Restart(WithPlugins(speeddb.Plugin{Plugin: second}))
	if got := second.initCount.Load(); got != 1 {
		t.Fatalf("second plugin Initialize count after Restart = %d, want 1", got)
	}
	if got := first.initCount.Load(); got != 2 {
		t.Fatalf("first plugin Initialize count after replacement Restart = %d, want still 2", got)
	}
	h.Stop()
}

// TestHarnessRestartWithRealClock checks that Restart(WithRealClock) switches a manual Harness to
// the real clock for modules and makes Clock and Elapse fail.
func TestHarnessRestartWithRealClock(t *testing.T) {
	var mu sync.Mutex
	var clocks []clock.Clock
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(func(_ host.Config, clk clock.Clock) []core.Module {
			mu.Lock()
			clocks = append(clocks, clk)
			mu.Unlock()
			return nil
		}))
	})
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Restart(WithRealClock()) })
	mu.Lock()
	got := append([]clock.Clock(nil), clocks...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("module clock observations = %d, want 2", len(got))
	}
	if got[0] == clock.Real() {
		t.Fatalf("initial module clock is the real clock, want the manual clock")
	}
	if got[1] != clock.Real() {
		t.Fatalf("module clock after Restart(WithRealClock) = %T, want the real clock", got[1])
	}
	runInHarnessGoroutine(func() { _ = h.Clock() })
	runInHarnessGoroutine(func() { h.Elapse(time.Second) })
	if !rec.didFail() {
		t.Fatalf("Clock and Elapse did not fail after Restart(WithRealClock)")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"Clock is not available", "Elapse is not available"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure output %q does not contain %q", message, want)
		}
	}
	rec.runCleanups()
}

// TestHarnessSettleWaitsForWake checks that Settle waits for work triggered by a wake until
// that run finishes.
func TestHarnessSettleWaitsForWake(t *testing.T) {
	var block atomic.Bool
	started := make(chan struct{})
	release := make(chan struct{})
	factory := newProbeFactory("harness-probe", 0, func(ctx context.Context, _ *loopProbe) error {
		if block.CompareAndSwap(true, false) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	})
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.Settle()

	baseIdle := factory.state.idleN.Load()
	block.Store(true)
	svc := Resolve[probeService](h)
	svc.Trigger()
	h.WaitFor("wake-caused run", func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	})

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		h.Settle()
	}()
	h.WaitFor("Settle to inspect the active module", func() bool {
		return factory.state.idleN.Load() > baseIdle
	})
	select {
	case <-settled:
		t.Fatalf("Settle returned while a wake-caused run was still active")
	default:
	}
	close(release)
	h.WaitFor("Settle after the run finished", func() bool {
		select {
		case <-settled:
			return true
		default:
			return false
		}
	})
	h.Stop()
}

// TestHarnessSettleWaitsForRequests checks that Settle waits until a request issued through
// Connect has finished.
func TestHarnessSettleWaitsForRequests(t *testing.T) {
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	stub := &scenarioStub{blockSession: block, entered: entered}
	factory := newProbeFactory("harness-probe", 0, nil)
	opt := withTestModules(
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk), scenarioModule(stub)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.Settle()

	baseIdle := factory.state.idleN.Load()
	session := h.Connect("settle-inflight-key")
	resultCh := make(chan Result, 1)
	go func() {
		resultCh <- session.Call("session.register", map[string]any{"name": "in-flight"})
	}()
	h.WaitFor("session.register to reach the handler", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		h.Settle()
	}()
	h.WaitFor("Settle to check while the request is in flight", func() bool {
		return factory.state.idleN.Load() > baseIdle
	})
	select {
	case <-settled:
		t.Fatalf("Settle returned while a request was still in flight")
	default:
	}
	close(block)
	h.WaitFor("in-flight request to finish", func() bool {
		select {
		case <-resultCh:
			return true
		default:
			return false
		}
	})
	h.WaitFor("Settle after the request finished", func() bool {
		select {
		case <-settled:
			return true
		default:
			return false
		}
	})
	h.Stop()
}

// TestHarnessCleanupStopErrorFailsTest checks that an error from ordered Stop during cleanup
// fails the test.
func TestHarnessCleanupStopErrorFailsTest(t *testing.T) {
	rec := newHarnessTB(t)
	stopErr := errors.New("module stop failed for test")
	stopModule := core.Module{
		Name: "harness-stop-error",
		Stop: func(context.Context, *core.Registry, any) error { return stopErr },
	}
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(stopModule)))
	})
	runInHarnessGoroutine(func() { h.Start() })

	rec.runCleanups()
	if !rec.didFail() {
		t.Fatalf("cleanup did not fail the test when ordered Stop returned an error")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"stopping the service during cleanup", "module stop failed for test"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure output %q does not contain %q", message, want)
		}
	}
}

// TestHarnessKillReportsDatabaseCloseFailure checks that a database close failure during Kill is
// written to the failure output and fails the test.
func TestHarnessKillReportsDatabaseCloseFailure(t *testing.T) {
	plugin := &closeFailPlugin{}
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, WithPlugins(speeddb.Plugin{Plugin: plugin}), withTestModules(staticModules()))
	})
	runInHarnessGoroutine(func() { h.Start() })
	pool := plugin.pool.Load()
	if pool == nil {
		t.Fatal("close-fail plugin did not capture the database pool")
	}
	pool.SetMaxIdleConns(0)
	deadline := time.Now().Add(time.Second)
	for pool.Stats().OpenConnections != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := pool.Stats().OpenConnections; got != 0 {
		t.Fatalf("open connections after clearing idle pool = %d, want 0", got)
	}
	plugin.fail.Store(true)
	runInHarnessGoroutine(func() { h.Kill() })
	plugin.fail.Store(false)

	if !rec.Failed() {
		t.Fatalf("Kill with a failed database close did not fail the test")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"killing the service", "close database", "injected connection pool close failure"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure messages %q do not contain %q", message, want)
		}
	}
	rec.runCleanups()
	output := rec.logOutput()
	for _, want := range []string{"service stderr", "killing the service: cannot close database"} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
	_ = pool.Close()
}

// TestHarnessKillReportsConnectionWaitTimeout checks that a connection wait timeout during Kill
// is written to the failure output and fails the test.
func TestHarnessKillReportsConnectionWaitTimeout(t *testing.T) {
	plugin := &poolCapturePlugin{}
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, WithPlugins(speeddb.Plugin{Plugin: plugin}), withTestModules(staticModules()))
	})
	runInHarnessGoroutine(func() { h.Start() })
	pool := plugin.pool.Load()
	if pool == nil {
		t.Fatal("pool-capture plugin did not capture the database pool")
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("take a database connection: %v", err)
	}

	runInHarnessGoroutine(func() { h.Kill() })
	if !rec.Failed() {
		t.Fatalf("Kill with an open connection past the wait timeout did not fail the test")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"killing the service", "waited over", "open connections: 1"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure messages %q do not contain %q", message, want)
		}
	}
	_ = conn.Close()
	rec.runCleanups()
	output := rec.logOutput()
	for _, want := range []string{"service stderr", "killing the service: waited over"} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
}

// TestHarnessStopReportsConnectionWaitTimeout checks that an ordered Stop connection wait timeout
// is written to the failure output and fails the test.
func TestHarnessStopReportsConnectionWaitTimeout(t *testing.T) {
	plugin := &poolCapturePlugin{}
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, WithPlugins(speeddb.Plugin{Plugin: plugin}), withTestModules(staticModules()))
	})
	runInHarnessGoroutine(func() { h.Start() })
	pool := plugin.pool.Load()
	if pool == nil {
		t.Fatal("pool-capture plugin did not capture the database pool")
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("take a database connection: %v", err)
	}

	runInHarnessGoroutine(func() { h.Stop() })
	if !rec.Failed() {
		t.Fatalf("ordered Stop with an open connection past the wait timeout did not fail the test")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{
		"stopping the service wrote service diagnostics",
		"stopping the service: waited over",
		"open connections: 1",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure messages %q do not contain %q", message, want)
		}
	}
	_ = conn.Close()
	rec.runCleanups()
	output := rec.logOutput()
	for _, want := range []string{"service stderr", "stopping the service: waited over"} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
}

// TestHarnessSettleTimeoutHidesSessionKeys checks that Settle timeout diagnostics name sessions by
// anonymous ordinal and never write the original session key.
func TestHarnessSettleTimeoutHidesSessionKeys(t *testing.T) {
	const sentinel = "secret-session-key-sentinel"
	shortenSettleTimeout(t, 200*time.Millisecond)
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	stub := &scenarioStub{blockSession: block, entered: entered}
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(scenarioModule(stub))))
	})
	runInHarnessGoroutine(func() { h.Start() })

	var session *FakeSession
	runInHarnessGoroutine(func() { session = h.Connect(sentinel) })
	resultCh := make(chan Result, 1)
	go func() {
		resultCh <- session.Call("session.register", map[string]any{"name": "blocked"})
	}()
	h.WaitFor("session.register to reach the handler", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	runInHarnessGoroutine(func() { h.Settle() })
	if !rec.Failed() {
		t.Fatalf("Settle did not fail when the request stayed in flight")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	if strings.Contains(message, sentinel) {
		t.Fatalf("Settle failure output leaked the session key: %s", message)
	}
	if !strings.Contains(message, "unfinished requests") || !strings.Contains(message, "session #") {
		t.Fatalf("Settle failure output %q does not identify the unfinished request anonymously", message)
	}
	close(block)
	select {
	case <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request did not finish after releasing the handler")
	}
	runInHarnessGoroutine(func() { h.Stop() })
	rec.runCleanups()
	if output := rec.logOutput(); strings.Contains(output, sentinel) {
		t.Fatalf("final test output leaked the session key:\n%s", output)
	}
}

// TestHarnessSettleChecksTwice checks that Settle does not return when an idler asked earlier
// becomes busy after a later idler answers.
func TestHarnessSettleChecksTwice(t *testing.T) {
	var aBusy atomic.Bool
	var aCalls, bCalls atomic.Int32
	triggered := make(chan struct{})
	var once sync.Once
	a := idlerModule("harness-a-idler", func() bool {
		aCalls.Add(1)
		return !aBusy.Load()
	})
	b := idlerModule("harness-b-idler", func() bool {
		bCalls.Add(1)
		once.Do(func() {
			aBusy.Store(true)
			close(triggered)
		})
		return true
	})
	h := NewHarness(t, withTestModules(staticModules(a, b)))
	h.Start()

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		h.Settle()
	}()
	h.WaitFor("later idler to give earlier idler work", func() bool {
		select {
		case <-triggered:
			return true
		default:
			return false
		}
	})
	select {
	case <-settled:
		t.Fatalf("Settle returned after only one idle check")
	default:
	}
	h.WaitFor("earlier idler to be asked twice", func() bool {
		return aCalls.Load() >= 2
	})
	aBusy.Store(false)
	h.WaitFor("Settle after earlier idler became idle", func() bool {
		select {
		case <-settled:
			return true
		default:
			return false
		}
	})
	if bCalls.Load() < 2 {
		t.Fatalf("later idler asked %d times, want at least 2", bCalls.Load())
	}
	h.Stop()
}

// TestHarnessSettleTimeoutReportsIdler checks that Settle fails inside the time limit and names
// each worker.Idler and its Idle result, while the default limit is ten seconds.
func TestHarnessSettleTimeoutReportsIdler(t *testing.T) {
	if settleTimeout != 10*time.Second {
		t.Fatalf("default settle timeout = %s, want 10s", settleTimeout)
	}
	const limit = 200 * time.Millisecond
	shortenSettleTimeout(t, limit)
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(stuckIdlerModule())))
	})
	runInHarnessGoroutine(func() { h.Start() })

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		h.Settle()
	}()
	select {
	case <-settled:
	case <-time.After(10 * limit):
		t.Fatalf("Settle did not return within %s after its %s timeout", 10*limit, limit)
	}
	if !rec.didFail() {
		t.Fatalf("Settle did not fail the test when a module was never idle")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"stuckIdler", "Idle=false", "unfinished requests"} {
		if !strings.Contains(message, want) {
			t.Fatalf("Settle failure output %q does not contain %q", message, want)
		}
	}
	rec.runCleanups()
}

// TestHarnessWithTimeout checks that WithTimeout overrides the real-time limits of Settle and
// WaitFor, survives Restart without options, and resets to the defaults when non-positive, while
// leaving the package defaults unchanged.
func TestHarnessWithTimeout(t *testing.T) {
	t.Run("Settle", func(t *testing.T) {
		const limit = 200 * time.Millisecond
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() {
			h = newHarness(rec, withTestModules(staticModules(stuckIdlerModule())), WithTimeout(limit))
		})
		runInHarnessGoroutine(func() { h.Start() })

		settled := make(chan struct{})
		go func() {
			defer close(settled)
			h.Settle()
		}()
		select {
		case <-settled:
		case <-time.After(10 * limit):
			t.Fatalf("Settle did not return within %s after its %s timeout", 10*limit, limit)
		}
		if !rec.didFail() {
			t.Fatalf("Settle did not fail the test when a module was never idle")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "within "+limit.String()) {
			t.Fatalf("Settle failure output %q does not report the %s limit", message, limit)
		}
		rec.runCleanups()
	})
	t.Run("WaitFor", func(t *testing.T) {
		const limit = 100 * time.Millisecond
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() { h = newHarness(rec, WithTimeout(limit)) })
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.WaitFor("never-ready condition", func() bool { return false })
		}()
		select {
		case <-done:
		case <-time.After(10 * limit):
			t.Fatalf("WaitFor did not return within %s after its %s timeout", 10*limit, limit)
		}
		if !rec.didFail() {
			t.Fatalf("WaitFor did not fail the test when its condition never held")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "timed out after "+limit.String()) {
			t.Fatalf("WaitFor failure output %q does not report the %s limit", message, limit)
		}
		rec.runCleanups()
	})
	t.Run("Restart", func(t *testing.T) {
		const limit = 50 * time.Millisecond
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() {
			h = newHarness(rec, withTestModules(staticModules(stuckIdlerModule())), WithTimeout(limit))
		})
		runInHarnessGoroutine(func() { h.Start() })
		runInHarnessGoroutine(func() { h.Restart() })

		start := time.Now()
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			h.Settle()
		}()
		select {
		case <-settled:
		case <-time.After(10 * limit):
			t.Fatalf("Settle did not return within %s after its %s timeout", 10*limit, limit)
		}
		elapsed := time.Since(start)
		if !rec.didFail() {
			t.Fatalf("Settle did not fail the test when a module was never idle")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "within "+limit.String()) {
			t.Fatalf("Settle failure output %q does not report the %s limit", message, limit)
		}
		if elapsed < limit || elapsed > 10*limit {
			t.Fatalf("Settle failed after %s, want about %s", elapsed, limit)
		}
		rec.runCleanups()
	})
	for _, tc := range []struct {
		name  string
		limit time.Duration
	}{
		{name: "Zero", limit: 0},
		{name: "Negative", limit: -time.Second},
	} {
		t.Run("NonPositive/"+tc.name, func(t *testing.T) {
			rec := newHarnessTB(t)
			var h *Harness
			runInHarnessGoroutine(func() {
				h = newHarness(rec, withTestModules(staticModules()), WithTimeout(50*time.Millisecond))
			})
			if h == nil {
				t.Fatalf("newHarness failed: %s", strings.Join(rec.failureMessages(), "\n"))
			}
			runInHarnessGoroutine(func() { h.Start() })
			if got := h.waitLimit(settleTimeout); got != 50*time.Millisecond {
				t.Fatalf("initial waitLimit = %s, want 50ms", got)
			}
			runInHarnessGoroutine(func() { h.Restart(WithTimeout(tc.limit)) })
			if got := h.waitLimit(settleTimeout); got != settleTimeout {
				t.Fatalf("waitLimit after WithTimeout(%s) = %s, want default %s", tc.limit, got, settleTimeout)
			}
			if got := h.waitLimit(waitForTimeout); got != waitForTimeout {
				t.Fatalf("waitLimit after WithTimeout(%s) = %s, want default %s", tc.limit, got, waitForTimeout)
			}
			rec.runCleanups()
		})
	}
	if settleTimeout != 10*time.Second || waitForTimeout != 10*time.Second {
		t.Fatalf("WithTimeout changed the defaults to %s and %s, want 10s and 10s", settleTimeout, waitForTimeout)
	}
}

// TestHarnessSettleWithFutureTimer checks that a loop waiting for a future interval does not
// keep Settle waiting.
func TestHarnessSettleWithFutureTimer(t *testing.T) {
	shortenSettleTimeout(t, 2*time.Second)
	factory := newProbeFactory("harness-probe", time.Minute, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.Settle()
	h.Settle()
	if factory.state.runCount() != 1 {
		t.Fatalf("loop ran %d times, want 1 before its interval", factory.state.runCount())
	}
	h.Stop()
}

// TestHarnessElapseSteps checks that Elapse uses the smaller interval, runs Settle after each
// step, and advances the final remainder.
func TestHarnessElapseSteps(t *testing.T) {
	factory := newProbeFactory("harness-probe", time.Minute, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt, WithConfig(func(c *host.Config) {
		c.External.PollInterval = time.Minute
		c.Reconcile.Interval = 5 * time.Minute
	}))
	h.Start()
	h.Settle()
	start := h.Clock().Now()
	h.Elapse(3*time.Minute + 30*time.Second)
	end := h.Clock().Now()
	if want := start.Add(3*time.Minute + 30*time.Second); !end.Equal(want) {
		t.Fatalf("clock after Elapse = %v, want %v", end, want)
	}
	times := factory.state.times()
	if len(times) != 4 {
		t.Fatalf("loop runs during Elapse = %d, want 4: %v", len(times), times)
	}
	for i, want := range []time.Time{
		start,
		start.Add(time.Minute),
		start.Add(2 * time.Minute),
		start.Add(3 * time.Minute),
	} {
		if !times[i].Equal(want) {
			t.Fatalf("loop run %d at %v, want %v", i, times[i], want)
		}
	}
	h.Stop()
}

// TestHarnessElapseWaitsForCurrentWork checks that Elapse settles active work before moving the
// clock, even when the caller did not settle first.
func TestHarnessElapseWaitsForCurrentWork(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseRun)

	factory := newProbeFactory("harness-probe", time.Minute, func(ctx context.Context, _ *loopProbe) error {
		if first.CompareAndSwap(false, true) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	})
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.WaitFor("initial loop run to start", func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	})

	start := h.Clock().Now()
	baseIdle := factory.state.idleN.Load()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Elapse(time.Minute)
	}()
	h.WaitFor("Settle to inspect the active loop", func() bool {
		return factory.state.idleN.Load() > baseIdle
	})
	if got := h.Clock().Now(); !got.Equal(start) {
		t.Fatalf("clock moved to %v while work was still active, want %v", got, start)
	}
	releaseRun()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Elapse did not return after the active work finished")
	}
	if got := h.Clock().Now(); !got.Equal(start.Add(time.Minute)) {
		t.Fatalf("clock after Elapse = %v, want %v", got, start.Add(time.Minute))
	}
	h.Stop()
}

// TestHarnessElapseUsesSmallerReconcileInterval checks that Elapse uses reconcile.interval when
// it is smaller than external.poll-interval.
func TestHarnessElapseUsesSmallerReconcileInterval(t *testing.T) {
	factory := newProbeFactory("harness-probe", 30*time.Second, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt, WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 30 * time.Second
	}))
	h.Start()
	h.Settle()
	start := h.Clock().Now()
	h.Elapse(2 * time.Minute)
	times := factory.state.times()
	want := []time.Time{
		start,
		start.Add(30 * time.Second),
		start.Add(60 * time.Second),
		start.Add(90 * time.Second),
		start.Add(120 * time.Second),
	}
	if len(times) != len(want) {
		t.Fatalf("loop runs during Elapse = %d, want %d: %v", len(times), len(want), times)
	}
	for i := range want {
		if !times[i].Equal(want[i]) {
			t.Fatalf("loop run %d at %v, want %v", i, times[i], want[i])
		}
	}
	h.Stop()
}

// TestHarnessElapseShortRetrySemantics checks that Elapse fires a retry shorter than its step at
// the end of the step, while Clock.Advance observes the shorter interval exactly.
func TestHarnessElapseShortRetrySemantics(t *testing.T) {
	factory := newProbeFactory("harness-probe", 0, func(context.Context, *loopProbe) error {
		return errors.New("backoff failure for test")
	})
	factory.minBackoff = 10 * time.Second
	factory.maxBackoff = 10 * time.Second
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.Settle()
	start := h.Clock().Now()
	checkTimes := func(want ...time.Time) {
		t.Helper()
		got := factory.state.times()
		if len(got) != len(want) {
			t.Fatalf("loop runs = %d, want %d: %v", len(got), len(want), got)
		}
		for i := range want {
			if !got[i].Equal(want[i]) {
				t.Fatalf("loop run %d at %v, want %v", i, got[i], want[i])
			}
		}
	}
	checkTimes(start)
	h.Elapse(time.Minute)
	checkTimes(start, start.Add(time.Minute))
	h.Clock().Advance(10 * time.Second)
	h.Settle()
	checkTimes(start, start.Add(time.Minute), start.Add(time.Minute+10*time.Second))
	h.Stop()
}

// TestHarnessWithRealClockSettle checks that Settle works with the real clock.
func TestHarnessWithRealClockSettle(t *testing.T) {
	factory := newProbeFactory("harness-probe", 0, nil)
	opt := withTestModules(
		staticModules(harnessMigrations(t)),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, WithRealClock(), opt)
	h.Start()
	h.Settle()
	h.Stop()
}

// TestHarnessWithRealClockFailsManualOperations checks that Clock and Elapse fail the test with
// WithRealClock while Settle still works.
func TestHarnessWithRealClockFailsManualOperations(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, WithRealClock(), withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Settle() })

	runInHarnessGoroutine(func() { _ = h.Clock() })
	runInHarnessGoroutine(func() { h.Elapse(time.Second) })
	if !rec.didFail() {
		t.Fatalf("Clock and Elapse did not fail the test with WithRealClock")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"Clock is not available", "Elapse is not available"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure output %q does not contain %q", message, want)
		}
	}
	rec.runCleanups()
}

// TestHarnessPluginsInstalled checks that WithPlugins declares plugins that the service database
// installs during startup.
func TestHarnessPluginsInstalled(t *testing.T) {
	plugin := &harnessMarkerPlugin{}
	h := NewHarness(t, WithPlugins(speeddb.Plugin{Plugin: plugin}), withTestModules(staticModules()))
	h.Start()
	if !plugin.installed.Load() || plugin.db.Load() == nil {
		t.Fatalf("plugin was not installed on the service database")
	}
	h.Stop()
}

// TestHarnessResolveMissingFails checks that Resolve fails the test when no module provides the
// requested interface.
func TestHarnessResolveMissingFails(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() {
		_ = Resolve[interface{ MissingHarnessMethod() }](h)
	})
	if !rec.didFail() {
		t.Fatalf("Resolve did not fail for an unprovided interface")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	if !strings.Contains(message, "MissingHarnessMethod") && !strings.Contains(message, "Resolve") {
		t.Fatalf("failure output %q does not describe the missing interface", message)
	}
	rec.runCleanups()
}

// TestHarnessUnmodelledGitHubFailsTest checks that an unmodelled FakeGitHub request fails the
// test during cleanup.
func TestHarnessUnmodelledGitHubFailsTest(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { h.Start() })

	resp, err := http.Get(h.GitHub().URL() + "/unmodelled/path")
	if err != nil {
		t.Fatalf("request to FakeGitHub: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close response: %v", err)
	}

	rec.runCleanups()
	if !rec.didFail() {
		t.Fatalf("unmodelled GitHub request did not fail the test at cleanup")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"fakegithub", "/unmodelled/path"} {
		if !strings.Contains(message, want) {
			t.Fatalf("failure output %q does not contain %q", message, want)
		}
	}
}

// TestHarnessCloneModificationFailsTest checks that a direct change to a sandbox clone fails
// the test during cleanup.
func TestHarnessCloneModificationFailsTest(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	var repo *SandboxRepo
	runInHarnessGoroutine(func() { h = newHarness(rec, withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })

	readme := filepath.Join(repo.Path(), "README.md")
	if err := os.WriteFile(readme, []byte("changed by test\n"), 0o600); err != nil {
		t.Fatalf("modify clone file: %v", err)
	}
	rec.runCleanups()
	if !rec.didFail() {
		t.Fatalf("clone modification did not fail the test at cleanup")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	if !strings.Contains(message, "README.md") {
		t.Fatalf("failure output %q does not mention README.md", message)
	}
}

// TestHarnessRegisterAndSession checks project registration, session registration arguments and
// generated session keys.
func TestHarnessRegisterAndSession(t *testing.T) {
	stub := &scenarioStub{}
	migrations := harnessMigrations(t)
	factory := newProbeFactory("harness-probe", 0, nil)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk), scenarioModule(stub)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	repo := h.Repo("acme/widget")
	if calls := stub.registerCallsCopy(); len(calls) != 0 {
		t.Fatalf("Repo registered the project with the service: %+v", calls)
	}

	h.Register("acme/widget")
	calls := stub.registerCallsCopy()
	if len(calls) != 1 || calls[0].Path != repo.Path() || calls[0].Target != "" {
		t.Fatalf("Register calls = %+v, want path %q and empty target", calls, repo.Path())
	}
	h.Register("acme/widget", "develop")
	calls = stub.registerCallsCopy()
	if len(calls) != 2 || calls[1].Path != repo.Path() || calls[1].Target != "develop" {
		t.Fatalf("Register with target = %+v", calls)
	}

	first := h.Session("acme/widget", "engineer-1")
	if len(first.Key()) != 32 {
		t.Fatalf("session key length = %d, want 32", len(first.Key()))
	}
	if _, err := hex.DecodeString(first.Key()); err != nil {
		t.Fatalf("session key is not hexadecimal: %v", err)
	}
	sessionCalls := stub.sessionCallsCopy()
	if len(sessionCalls) != 1 {
		t.Fatalf("session.register calls = %d, want 1", len(sessionCalls))
	}
	call := sessionCalls[0]
	if call.Name != "engineer-1" {
		t.Fatalf("session.register name = %q", call.Name)
	}
	if call.Takeover == nil || !*call.Takeover {
		t.Fatalf("session.register takeover = %v, want true", call.Takeover)
	}
	if call.Project == nil || *call.Project != "acme/widget" {
		t.Fatalf("session.register project = %v, want acme/widget", call.Project)
	}
	if call.Directory == nil || *call.Directory != repo.Path() {
		t.Fatalf("session.register directory = %v, want %q", call.Directory, repo.Path())
	}

	second := h.Session("acme/widget", "engineer-1")
	if second.Key() == first.Key() {
		t.Fatalf("two Sessions generated the same key %q", second.Key())
	}
	sessionCalls = stub.sessionCallsCopy()
	if last := sessionCalls[len(sessionCalls)-1]; last.Takeover == nil || !*last.Takeover || last.Name != "engineer-1" {
		t.Fatalf("same-name session.register = %+v, want takeover true", last)
	}

	solo := h.Session("", "solo")
	if solo.Key() == first.Key() || solo.Key() == second.Key() {
		t.Fatalf("Session generated a repeated key %q", solo.Key())
	}
	sessionCalls = stub.sessionCallsCopy()
	last := sessionCalls[len(sessionCalls)-1]
	if last.Name != "solo" || last.Project != nil || last.Directory != nil {
		t.Fatalf("projectless session.register = %+v, want no project or directory", last)
	}
	if last.Takeover == nil || !*last.Takeover {
		t.Fatalf("projectless session.register takeover = %v, want true", last.Takeover)
	}
	h.Stop()
}

// TestHarnessRegisterFailureWritesResponse checks that Register writes the service response and
// fails the test when the service rejects registration.
func TestHarnessRegisterFailureWritesResponse(t *testing.T) {
	stub := &scenarioStub{registerErr: apperr.New(apperr.InvalidArgument, "register rejected for test")}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(scenarioModule(stub))))
	})
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Register("acme/widget") })

	if !rec.didFail() {
		t.Fatalf("Register did not fail the test on an error response")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"400", "register rejected for test"} {
		if !strings.Contains(message, want) {
			t.Fatalf("Register failure output %q does not contain %q", message, want)
		}
	}
	rec.runCleanups()
}

// TestHarnessRegisterMalformedResponseFailsTest checks that Register validates the JSON name and
// target fields instead of accepting any HTTP 200.
func TestHarnessRegisterMalformedResponseFailsTest(t *testing.T) {
	var mu sync.Mutex
	reply := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		body := reply
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	rec := newHarnessTB(t)
	h := newHarness(rec, withTestModules(staticModules()))
	h.mu.Lock()
	h.url = srv.URL
	h.mu.Unlock()

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "empty object", body: `{}`},
		{name: "html", body: `<html>not devflow</html>`},
		{name: "missing target", body: `{"name":"acme/widget"}`},
		{name: "empty target", body: `{"name":"acme/widget","target":""}`},
		{name: "empty name", body: `{"name":"","target":"main"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			reply = tc.body
			mu.Unlock()
			before := len(rec.failureMessages())
			runInHarnessGoroutine(func() { h.Register("acme/widget") })
			messages := rec.failureMessages()[before:]
			if len(messages) == 0 {
				t.Fatalf("Register accepted malformed response %s", tc.body)
			}
			if joined := strings.Join(messages, "\n"); !strings.Contains(joined, "malformed response") {
				t.Fatalf("Register failure output %q does not mention malformed response", joined)
			}
		})
	}
	rec.runCleanups()
}

// TestHarnessCallRawRejectsUndeclaredArguments checks that CallRaw can send arguments speed
// rejects before forwarding, returning Result.Err with status zero.
func TestHarnessCallRawRejectsUndeclaredArguments(t *testing.T) {
	stub := &scenarioStub{}
	h := NewHarness(t, withTestModules(staticModules(scenarioModule(stub))))
	h.Start()
	session := h.Connect("raw-harness-key")
	result := session.CallRaw("session.register", map[string]any{
		"body":  map[string]any{"name": "engineer-1"},
		"bogus": true,
	})
	if result.Err == nil || result.Status != 0 {
		t.Fatalf("CallRaw with an undeclared argument = %+v, want Err with status 0", result)
	}
	if !strings.Contains(result.Err.Error(), "bogus") {
		t.Fatalf("CallRaw error = %v, want it to name the undeclared argument", result.Err)
	}
	if calls := stub.sessionCallsCopy(); len(calls) != 0 {
		t.Fatalf("undeclared argument call reached the handler: %+v", calls)
	}
	h.Stop()
}

// TestHarnessWaitForTimeoutFailsTest checks that WaitFor fails inside its shortened timeout with
// the requested description.
func TestHarnessWaitForTimeoutFailsTest(t *testing.T) {
	if waitForTimeout != 10*time.Second {
		t.Fatalf("default WaitFor timeout = %s, want 10s", waitForTimeout)
	}
	shortenWaitForTimeout(t, 100*time.Millisecond)
	rec := newHarnessTB(t)
	h := newHarness(rec)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.WaitFor("never-ready condition", func() bool { return false })
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("WaitFor did not return after its timeout")
	}
	if !rec.didFail() {
		t.Fatalf("WaitFor did not fail the test when its condition never held")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	if !strings.Contains(message, "never-ready condition") {
		t.Fatalf("WaitFor failure output %q does not contain the description", message)
	}
	rec.runCleanups()
}

// TestHarnessSessionFailureFailsTest checks that a failed session.register call fails the test
// with the response body.
func TestHarnessSessionFailureFailsTest(t *testing.T) {
	stub := &scenarioStub{sessionErr: apperr.New(apperr.InvalidArgument, "session rejected for test")}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(scenarioModule(stub))))
	})
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Session("acme/widget", "engineer-1") })

	if !rec.didFail() {
		t.Fatalf("Session did not fail the test when registration failed")
	}
	message := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"session.register", "400", "session rejected for test"} {
		if !strings.Contains(message, want) {
			t.Fatalf("Session failure output %q does not contain %q", message, want)
		}
	}
	rec.runCleanups()
}

// TestHarnessDBLifecycle checks that DB opens lazily after Start, stays usable after Stop, is
// closed before the next Start, and sees persisted content after restart.
func TestHarnessDBLifecycle(t *testing.T) {
	factory := newProbeFactory("harness-probe", 0, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	svc := Resolve[probeService](h)
	if err := svc.Insert("one"); err != nil {
		t.Fatalf("insert one: %v", err)
	}
	h.Settle()

	db := h.DB()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("database sql handle: %v", err)
	}
	var count int
	if err := db.Raw("SELECT count(*) FROM probe").Scan(&count).Error; err != nil {
		t.Fatalf("count probe rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("probe rows = %d, want 1", count)
	}

	h.Stop()
	if err := db.Exec("INSERT INTO probe (value) VALUES (?)", "after-stop").Error; err != nil {
		t.Fatalf("test database after Stop: %v", err)
	}
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("test database ping after Stop: %v", err)
	}

	h.Start()
	if err := sqlDB.Ping(); err == nil {
		t.Fatalf("previous test database is still open after restart")
	}
	newDB := h.DB()
	if newDB == db {
		t.Fatalf("DB returned the closed handle after restart")
	}
	if err := newDB.Raw("SELECT count(*) FROM probe").Scan(&count).Error; err != nil {
		t.Fatalf("count probe rows after restart: %v", err)
	}
	if count != 2 {
		t.Fatalf("probe rows after restart = %d, want 2", count)
	}
	h.Stop()
}

// TestHarnessKillStopsInFlightRequest checks that Kill ends an in-flight call with either a
// dropped connection or a stopping response.
func TestHarnessKillStopsInFlightRequest(t *testing.T) {
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	stub := &scenarioStub{blockSession: block, entered: entered}
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(scenarioModule(stub))))
	})
	runInHarnessGoroutine(func() { h.Start() })

	session := h.Connect("inflight-key")
	resultCh := make(chan Result, 1)
	go func() {
		resultCh <- session.Call("session.register", map[string]any{"name": "blocked"})
	}()
	h.WaitFor("session.register to reach the handler", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	h.Kill()

	var result Result
	h.WaitFor("in-flight request to return after Kill", func() bool {
		select {
		case result = <-resultCh:
			return true
		default:
			return false
		}
	})
	if result.Err == nil && result.Status != http.StatusServiceUnavailable {
		t.Fatalf("in-flight request result = %+v, want connection error or stopping status", result)
	}
	if st := stub.registerCallsCopy(); len(st) != 0 {
		t.Fatalf("unexpected project registration calls: %+v", st)
	}
	rec.runCleanups()
}

// TestHarnessLogFile checks that service logs are JSON lines under DataDir/logs/devflow.log.
func TestHarnessLogFile(t *testing.T) {
	h := NewHarness(t, withTestModules(staticModules()))
	h.Start()
	h.Settle()
	path := filepath.Join(h.DataDir(), "logs", "devflow.log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read service log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("service log %s is empty", path)
	}
	for i, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %d is not JSON: %v: %s", i+1, err, line)
		}
	}
	h.Stop()
}

// TestHarnessScenarioTiming measures the Harness's own start, registration, session, Settle and
// stop overhead with stand-in modules and reports it without a load-sensitive pass threshold.
func TestHarnessScenarioTiming(t *testing.T) {
	stub := &scenarioStub{}
	factory := newProbeFactory("harness-probe", 0, nil)
	migrations := harnessMigrations(t)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk), scenarioModule(stub)}
		},
	)
	h := NewHarness(t, opt)

	start := time.Now()
	h.Start()
	startDur := time.Since(start)

	begin := time.Now()
	h.Register("acme/widget")
	registerDur := time.Since(begin)

	begin = time.Now()
	session := h.Session("acme/widget", "engineer-1")
	sessionDur := time.Since(begin)

	begin = time.Now()
	h.Settle()
	settleDur := time.Since(begin)

	begin = time.Now()
	h.Stop()
	stopDur := time.Since(begin)

	total := time.Since(start)
	if session.Key() == "" {
		t.Fatalf("scenario session has no key")
	}
	t.Logf("harness scenario timing with stand-in modules: start=%s register=%s session=%s settle=%s stop=%s total=%s",
		startDur, registerDur, sessionDur, settleDur, stopDur, total)
}

// TestHarnessRealScenarioTiming reports the fixed cost of one start, project registration,
// session registration, Settle and stop with the production modules.
func TestHarnessRealScenarioTiming(t *testing.T) {
	h := NewHarness(t)

	start := time.Now()
	h.Start()
	startDur := time.Since(start)

	begin := time.Now()
	h.Register("acme/widget")
	registerDur := time.Since(begin)

	begin = time.Now()
	session := h.Session("acme/widget", "engineer-1")
	sessionDur := time.Since(begin)

	begin = time.Now()
	h.Settle()
	settleDur := time.Since(begin)

	begin = time.Now()
	h.Stop()
	stopDur := time.Since(begin)

	total := time.Since(start)
	if session.Key() == "" {
		t.Fatalf("real scenario session has no key")
	}
	t.Logf("real scenario fixed cost: start=%s register=%s session=%s settle=%s stop=%s total=%s",
		startDur, registerDur, sessionDur, settleDur, stopDur, total)
}
