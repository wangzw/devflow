package train

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

func wi5AssertSyncTimeoutLogs(t *testing.T, capture *stopTickLogHandler) {
	t.Helper()
	records := capture.snapshot()
	ended := 0
	canceled := 0
	otherErrors := 0
	for _, record := range records {
		switch {
		case record.msg == "train request canceled by caller":
			canceled++
		case record.msg == "train request context ended":
			if record.level != slog.LevelError {
				t.Errorf("context ended log level = %s, want ERROR", record.level)
			}
			if !strings.Contains(record.attrs["error"], "deadline exceeded") {
				t.Errorf("context ended error attr = %q, want deadline exceeded", record.attrs["error"])
			}
			ended++
		case record.level == slog.LevelError:
			otherErrors++
		}
	}
	if ended != 1 {
		t.Errorf("context ended ERROR records = %d, want exactly 1; records = %+v", ended, records)
	}
	if canceled != 0 {
		t.Errorf("canceled by caller records = %d, want 0; records = %+v", canceled, records)
	}
	if otherErrors != 0 {
		t.Errorf("other ERROR records = %d, want 0; records = %+v", otherErrors, records)
	}
}

func wi5AssertSyncCanceledLogs(t *testing.T, capture *stopTickLogHandler) {
	t.Helper()
	records := capture.snapshot()
	canceled := 0
	errorsCount := 0
	for _, record := range records {
		if record.level == slog.LevelError {
			errorsCount++
		}
		if record.msg == "train request canceled by caller" {
			if record.level != slog.LevelInfo {
				t.Errorf("canceled log level = %s, want INFO", record.level)
			}
			if !strings.Contains(record.attrs["error"], "context canceled") {
				t.Errorf("canceled error attr = %q, want context canceled", record.attrs["error"])
			}
			canceled++
		}
	}
	if canceled != 1 {
		t.Errorf("canceled by caller records = %d, want exactly 1; records = %+v", canceled, records)
	}
	if errorsCount != 0 {
		t.Errorf("ERROR records = %d, want 0; records = %+v", errorsCount, records)
	}
}

// TestSyncTimeoutContinuesTickAndLogsFailure checks a timed-out sync leaves the tick running and the later tick error is logged once as WARN.
func TestSyncTimeoutContinuesTickAndLogsFailure(t *testing.T) {
	capture := &stopTickLogHandler{}
	env := newTickTestEnv(t)
	env.svc.logger = slog.New(capture)
	clk := newPipelineTestClock(tickTestBase)
	env.svc.clock = clk
	env.svc.cfg.PollInterval = time.Hour
	env.gh.setBranch("main", "head-main")
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-releaseCh:
			return "", &github.Error{Kind: github.GitHub, Status: 500, Message: "tick boom"}, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	results := make(chan stopTickSyncResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- stopTickSyncResult{resp: resp, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("tick did not start reading target head")
	}
	clk.waitAfter(t, 1)
	clk.Advance(syncTimeout)
	result := waitForStopTickSyncResult(t, results)
	wi5RequireProblemCode(t, result.err, errorCodeTimeout, http.StatusGatewayTimeout)

	release()
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	records := stopTickLogRecordsFor(capture, "train target tick failed")
	if len(records) != 1 {
		t.Fatalf("tick failure warning count after WaitIdle = %d, want 1; records = %+v", len(records), capture.snapshot())
	}
	record := records[0]
	if record.level != slog.LevelWarn {
		t.Errorf("tick failure log level = %s, want WARN", record.level)
	}
	if record.attrs["target"] != "main" {
		t.Errorf("tick failure target = %q, want main", record.attrs["target"])
	}
	if !strings.Contains(record.attrs["error"], "tick boom") {
		t.Errorf("tick failure error = %q, want it to contain tick boom", record.attrs["error"])
	}
	wi5AssertSyncTimeoutLogs(t, capture)
}

// TestSyncTickFailureDeliveredDoesNotLogWarning checks a sync caller that receives a tick error synchronously does not also log a background warning.
func TestSyncTickFailureDeliveredDoesNotLogWarning(t *testing.T) {
	capture := &stopTickLogHandler{}
	env := newTickTestEnv(t)
	env.svc.logger = slog.New(capture)
	env.svc.cfg.PollInterval = time.Hour
	env.gh.setBranch("main", "head-main")
	env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		return "", &github.Error{Kind: github.GitHub, Status: 500, Message: "tick boom"}, true
	})

	_, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
	tickTestRequireProblem(t, err, http.StatusBadGateway, errorCodeGitHubError)
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	if records := stopTickLogRecordsFor(capture, "train target tick failed"); len(records) != 0 {
		t.Errorf("tick failure warnings = %+v, want none for delivered error", records)
	}
}

// TestSyncTimeoutLogsOneError checks timeouts while a tick runs, while waiting for the work lock, and while re-registering an invalid target log exactly one ERROR without caller-canceled messages.
func TestSyncTimeoutLogsOneError(t *testing.T) {
	t.Run("tick running", func(t *testing.T) {
		capture := &stopTickLogHandler{}
		env := newTickTestEnv(t)
		env.svc.logger = slog.New(capture)
		clk := newPipelineTestClock(tickTestBase)
		env.svc.clock = clk
		env.svc.cfg.PollInterval = time.Hour
		env.gh.setBranch("main", "head-main")
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-releaseCh:
				return "head-main", nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		})
		results := make(chan stopTickSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			results <- stopTickSyncResult{resp: resp, err: err}
		}()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("tick did not start")
		}
		clk.waitAfter(t, 1)
		clk.Advance(syncTimeout)
		wi5RequireProblemCode(t, waitForStopTickSyncResult(t, results).err, errorCodeTimeout, http.StatusGatewayTimeout)
		release()
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		wi5AssertSyncTimeoutLogs(t, capture)
	})

	t.Run("waiting for work lock", func(t *testing.T) {
		capture := &stopTickLogHandler{}
		env := newTickTestEnv(t)
		env.svc.logger = slog.New(capture)
		clk := newPipelineTestClock(tickTestBase)
		env.svc.clock = clk
		env.svc.cfg.PollInterval = time.Hour
		env.gh.setBranch("main", "head-main")
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		var callsMu sync.Mutex
		calls := 0
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			callsMu.Lock()
			calls++
			n := calls
			callsMu.Unlock()
			if n == 1 {
				close(entered)
				select {
				case <-releaseCh:
				case <-ctx.Done():
					return "", ctx.Err(), true
				}
			}
			return "head-main", nil, true
		})
		firstDone := make(chan error, 1)
		go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("first tick did not start")
		}
		results := make(chan stopTickSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			results <- stopTickSyncResult{resp: resp, err: err}
		}()
		tickTestWaitWaiter(t, env.svc, "main")
		clk.waitAfter(t, 1)
		clk.Advance(syncTimeout)
		wi5RequireProblemCode(t, waitForStopTickSyncResult(t, results).err, errorCodeTimeout, http.StatusGatewayTimeout)
		release()
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("first TickNow did not finish")
		}
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		wi5AssertSyncTimeoutLogs(t, capture)
	})

	t.Run("re-registering invalid target", func(t *testing.T) {
		capture := &stopTickLogHandler{}
		env := newTickTestEnv(t)
		env.svc.logger = slog.New(capture)
		clk := newPipelineTestClock(tickTestBase)
		env.svc.clock = clk
		env.svc.cfg.PollInterval = time.Hour
		env.gh.setBranch("main", "head-main")
		env.seedBaselineTarget("main", "old-head", tickTestBase.Add(-time.Hour))
		invalid := tickTestBase
		row := env.loadTarget("main")
		row.InvalidAt = &invalid
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("marking target invalid: %v", err)
		}
		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-releaseCh:
				return "head-main", nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		})
		results := make(chan stopTickSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
			results <- stopTickSyncResult{resp: resp, err: err}
		}()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("Sync registration did not start reading target head")
		}
		clk.waitAfter(t, 1)
		clk.Advance(syncTimeout)
		wi5RequireProblemCode(t, waitForStopTickSyncResult(t, results).err, errorCodeTimeout, http.StatusGatewayTimeout)
		release()
		tickTestWaitFor(t, "registration locks to drain", func() bool {
			env.svc.regMu.Lock()
			defer env.svc.regMu.Unlock()
			return len(env.svc.regLocks) == 0
		})
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		wi5AssertSyncTimeoutLogs(t, capture)
	})
}

// TestSyncCallerDisconnectLogsOneInfo checks a caller disconnecting while a tick runs or while waiting for the work lock logs one INFO and no ERROR.
func TestSyncCallerDisconnectLogsOneInfo(t *testing.T) {
	t.Run("tick running", func(t *testing.T) {
		capture := &stopTickLogHandler{}
		env := newTickTestEnv(t)
		env.svc.logger = slog.New(capture)
		env.svc.cfg.PollInterval = time.Hour
		env.gh.setBranch("main", "head-main")
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-releaseCh:
				return "head-main", nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		results := make(chan stopTickSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(ctx, SyncRequest{Target: "main"})
			results <- stopTickSyncResult{resp: resp, err: err}
		}()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("tick did not start")
		}
		cancel()
		result := waitForStopTickSyncResult(t, results)
		if result.err == nil {
			t.Fatal("Sync succeeded after caller disconnect")
		}
		stopTickRequireInternal500(t, "Sync", result.err)
		release()
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		wi5AssertSyncCanceledLogs(t, capture)
	})

	t.Run("waiting for work lock", func(t *testing.T) {
		capture := &stopTickLogHandler{}
		env := newTickTestEnv(t)
		env.svc.logger = slog.New(capture)
		env.svc.cfg.PollInterval = time.Hour
		env.gh.setBranch("main", "head-main")
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		entered := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseCh) }) }
		t.Cleanup(release)
		var callsMu sync.Mutex
		calls := 0
		env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
			if called != "main" {
				return "", nil, false
			}
			callsMu.Lock()
			calls++
			n := calls
			callsMu.Unlock()
			if n == 1 {
				close(entered)
				select {
				case <-releaseCh:
				case <-ctx.Done():
					return "", ctx.Err(), true
				}
			}
			return "head-main", nil, true
		})
		firstDone := make(chan error, 1)
		go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("first tick did not start")
		}
		ctx, cancel := context.WithCancel(context.Background())
		results := make(chan stopTickSyncResult, 1)
		go func() {
			resp, err := env.svc.Sync(ctx, SyncRequest{Target: "main"})
			results <- stopTickSyncResult{resp: resp, err: err}
		}()
		tickTestWaitWaiter(t, env.svc, "main")
		cancel()
		result := waitForStopTickSyncResult(t, results)
		if result.err == nil {
			t.Fatal("Sync succeeded after caller disconnect")
		}
		stopTickRequireInternal500(t, "Sync", result.err)
		release()
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first TickNow: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("first TickNow did not finish")
		}
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancelIdle()
		if err := env.svc.WaitIdle(idleCtx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		wi5AssertSyncCanceledLogs(t, capture)
	})
}
