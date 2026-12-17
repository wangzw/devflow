package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
)

type signalsFakeStopper struct {
	calls   atomic.Int32
	err     error
	entered chan struct{}
	release <-chan struct{}
}

func (s *signalsFakeStopper) Stop(context.Context) error {
	s.calls.Add(1)
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
	}
	if s.release != nil {
		<-s.release
	}
	return s.err
}

type signalsExitRecorder struct {
	mu    sync.Mutex
	codes []int
}

func (r *signalsExitRecorder) exit(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.codes = append(r.codes, code)
}

func (r *signalsExitRecorder) snapshot() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.codes...)
}

type signalsRun struct {
	result chan int
	exit   *signalsExitRecorder
}

func startSignalsRun(start func(context.Context, StartOptions) (stopper, error), o StartOptions, signals <-chan os.Signal) *signalsRun {
	run := &signalsRun{
		result: make(chan int, 1),
		exit:   &signalsExitRecorder{},
	}
	go func() {
		run.result <- runUntilStopped(start, o, signals, run.exit.exit)
	}()
	return run
}

func (r *signalsRun) awaitCode(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.result:
		return code
	case <-time.After(10 * time.Second):
		t.Fatal("runUntilStopped did not return")
		return -1
	}
}

func signalsReturningStart(instance stopper) func(context.Context, StartOptions) (stopper, error) {
	return func(context.Context, StartOptions) (stopper, error) {
		return instance, nil
	}
}

// TestSignalsServeUntilStoppedStopsRunningService checks that serveUntilStopped
// stops a real service on SIGTERM, exits 0, frees the lock, and writes nothing.
func TestSignalsServeUntilStoppedStopsRunningService(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stopped := make(chan struct{})
	modules := func(Config) []core.Module {
		return []core.Module{newStartTestModule(startTestModuleSpec{
			name:     "signals-serve-store",
			instance: &struct{}{},
			cb: startTestCallbacks{
				start: startTestNoopStage,
				stop: func(context.Context, *core.Registry, any) error {
					close(stopped)
					return nil
				},
			},
		})}
	}
	cfg := startTestConfig(dir)
	stderr := &bytes.Buffer{}
	o := startTestOptions(dir, cfg, modules)
	o.Stderr = stderr
	signals := make(chan os.Signal, 1)
	exit := &signalsExitRecorder{}
	result := make(chan int, 1)
	go func() { result <- serveUntilStopped(o, signals, exit.exit) }()

	addr := signalsWaitForLockAddress(t, dir)
	signalsWaitForHealthy(t, addr)
	signals <- syscall.SIGTERM
	if got := startTestWait(t, result, "serveUntilStopped 返回"); got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	select {
	case <-stopped:
	default:
		t.Error("模块的 Stop 没有运行")
	}
	if got := stderr.String(); got != "" {
		t.Errorf("stderr = %q, want empty", got)
	}
	if calls := exit.snapshot(); len(calls) != 0 {
		t.Errorf("exit calls = %v, want none", calls)
	}
	startTestAssertLockFree(t, dir)
}

// TestSignalsServeUntilStoppedStartupFailure checks that serveUntilStopped
// reports an occupied lock as exit 1 and a failing Load as exit 2, once each.
func TestSignalsServeUntilStoppedStartupFailure(t *testing.T) {
	t.Parallel()
	t.Run("occupied lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		holder, err := acquireLock(pathsOf(dir), startTestFixedTime)
		if err != nil {
			t.Fatalf("acquireLock: %v", err)
		}
		t.Cleanup(func() {
			if releaseErr := holder.Release(); releaseErr != nil {
				t.Errorf("release holder: %v", releaseErr)
			}
		})
		stderr := &bytes.Buffer{}
		o := startTestOptions(dir, startTestConfig(dir), nil)
		o.Stderr = stderr
		exit := &signalsExitRecorder{}
		code := serveUntilStopped(o, make(chan os.Signal, 1), exit.exit)
		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		assertSingleExplanation(t, stderr.String(), "devflow.lock")
		if calls := exit.snapshot(); len(calls) != 0 {
			t.Errorf("exit calls = %v, want none", calls)
		}
	})
	t.Run("failing load", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stderr := &bytes.Buffer{}
		o := startTestOptions(dir, startTestConfig(dir), nil)
		o.Stderr = stderr
		o.Load = func() (Config, error) { return Config{}, errors.New("配置有误") }
		exit := &signalsExitRecorder{}
		code := serveUntilStopped(o, make(chan os.Signal, 1), exit.exit)
		if code != 2 {
			t.Errorf("exit code = %d, want 2", code)
		}
		assertSingleExplanation(t, stderr.String(), "配置有误")
		if calls := exit.snapshot(); len(calls) != 0 {
			t.Errorf("exit calls = %v, want none", calls)
		}
		startTestAssertLockFree(t, dir)
	})
}

// TestSignalsServeUntilStoppedSignalDuringStartup checks that a stop signal
// while a module Start blocks on its context exits 0 and releases the lock.
func TestSignalsServeUntilStoppedSignalDuringStartup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered := make(chan struct{})
	modules := func(Config) []core.Module {
		return []core.Module{newStartTestModule(startTestModuleSpec{
			name:     "signals-serve-block",
			instance: &struct{}{},
			cb: startTestCallbacks{
				start: func(ctx context.Context, _ *core.Registry, _ any) error {
					close(entered)
					<-ctx.Done()
					return ctx.Err()
				},
			},
		})}
	}
	stderr := &bytes.Buffer{}
	o := startTestOptions(dir, startTestConfig(dir), modules)
	o.Stderr = stderr
	signals := make(chan os.Signal, 1)
	exit := &signalsExitRecorder{}
	result := make(chan int, 1)
	go func() { result <- serveUntilStopped(o, signals, exit.exit) }()
	startTestWait(t, entered, "阻塞的模块 Start 开始")
	signals <- syscall.SIGTERM
	if got := startTestWait(t, result, "serveUntilStopped 返回"); got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	if got := stderr.String(); got != "" {
		t.Errorf("stderr = %q, want empty", got)
	}
	if calls := exit.snapshot(); len(calls) != 0 {
		t.Errorf("exit calls = %v, want none", calls)
	}
	startTestAssertLockFree(t, dir)
}

func signalsWaitForLockAddress(t *testing.T, dir string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(pathsOf(dir).Lock)
		if err == nil {
			var info lockInfo
			if json.Unmarshal(raw, &info) == nil && info.Address != "" {
				return info.Address
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("锁文件在 5 秒内没有写入监听地址：err=%v raw=%q", err, raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func signalsWaitForHealthy(t *testing.T, addr string) {
	t.Helper()
	client := startTestHTTPClient(t)
	deadline := time.Now().Add(5 * time.Second)
	for {
		res := startTestDo(client, http.MethodGet, "http://"+addr+"/health", nil)
		if res.err == nil && res.status == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("服务在 5 秒内没有就绪：status=%d err=%v", res.status, res.err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func assertSingleExplanation(t *testing.T, stderr, want string) {
	t.Helper()
	text := strings.TrimSpace(stderr)
	if text == "" {
		t.Fatal("stderr 为空，想要一条失败说明")
	}
	if strings.Contains(text, "\n") {
		t.Errorf("stderr 有多行说明：%q", stderr)
	}
	if !strings.Contains(text, want) {
		t.Errorf("stderr = %q，没有包含 %q", stderr, want)
	}
}

// TestSignalsRealStartDrainTimeoutWithModuleFailure checks that a drain cutoff
// joined with another module's Stop failure exits 1, explains that failure
// once, stops the remaining modules, and releases the lock.
func TestSignalsRealStartDrainTimeoutWithModuleFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered := make(chan struct{})
	handlerReturned := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHandler)
	route := startTestRouteModule("signals-joined-route", func(api speedhttp.Endpoint) {
		api.Route(http.MethodGet, "/api/test/block", func(c *gin.Context) {
			close(entered)
			<-release
			close(handlerReturned)
			c.Status(http.StatusOK)
		})
	})
	afterStopped := make(chan struct{})
	bad := newStartTestModule(startTestModuleSpec{
		name:     "signals-joined-bad",
		instance: &struct{}{},
		cb: startTestCallbacks{
			start: startTestNoopStage,
			stop: func(context.Context, *core.Registry, any) error {
				return errors.New("ledger stop failed")
			},
		},
	})
	after := newStartTestModule(startTestModuleSpec{
		name:     "signals-joined-after",
		instance: &struct{}{},
		cb: startTestCallbacks{
			start: startTestNoopStage,
			stop: func(context.Context, *core.Registry, any) error {
				close(afterStopped)
				return nil
			},
		},
	})
	cfg := startTestConfig(dir)
	cfg.Drain = 200 * time.Millisecond
	cfg.LogLevel = "warn"
	stderr := &bytes.Buffer{}
	o := startTestOptions(dir, cfg, func(Config) []core.Module {
		return []core.Module{route, bad, after}
	})
	o.Stderr = stderr
	signals := make(chan os.Signal, 1)
	exit := &signalsExitRecorder{}
	result := make(chan int, 1)
	go func() { result <- serveUntilStopped(o, signals, exit.exit) }()

	addr := signalsWaitForLockAddress(t, dir)
	client := startTestHTTPClient(t)
	reqCh := make(chan startTestResponse, 1)
	go func() {
		reqCh <- startTestDo(client, http.MethodGet, "http://"+addr+"/api/test/block", nil)
	}()
	startTestWait(t, entered, "阻塞的请求进入处理函数")
	signals <- syscall.SIGTERM
	code := startTestWait(t, result, "serveUntilStopped 返回")
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	text := stderr.String()
	if got := strings.Count(text, "ledger stop failed"); got != 1 {
		t.Errorf("stderr = %q，ledger stop failed 出现 %d 次，想要 1 次", text, got)
	}
	if !strings.Contains(text, "停止服务失败：") {
		t.Errorf("stderr = %q，没有停止失败的说明", text)
	}
	select {
	case <-afterStopped:
	default:
		t.Error("排空超时之后后面的模块没有停止")
	}
	startTestAssertLockFree(t, dir)
	releaseHandler()
	startTestWait(t, handlerReturned, "被切断的请求处理函数返回")
	_ = startTestWait(t, reqCh, "被切断的请求返回")
}

// TestSignalsStartFailureExitCodes checks that each startup failure kind maps
// to its exit code and prints its explanation exactly once.
func TestSignalsStartFailureExitCodes(t *testing.T) {
	cases := []struct {
		kind StartErrorKind
		want int
	}{
		{StartLocked, 1},
		{StartConfig, 2},
		{StartDataDir, 1},
		{StartCorrupt, 1},
		{StartUnknownMigration, 1},
		{StartMigration, 1},
		{StartPortInUse, 1},
		{StartModule, 1},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			t.Parallel()
			detail := "启动失败的说明：" + string(tc.kind)
			stderr := &bytes.Buffer{}
			run := startSignalsRun(func(context.Context, StartOptions) (stopper, error) {
				return nil, &StartError{Kind: tc.kind, Detail: detail, Err: errors.New("原因")}
			}, StartOptions{Stderr: stderr}, make(chan os.Signal, 1))
			if got := run.awaitCode(t); got != tc.want {
				t.Errorf("exit code = %d, want %d", got, tc.want)
			}
			if got := stderr.String(); got != detail+"\n" {
				t.Errorf("stderr = %q, want %q", got, detail+"\n")
			}
			if calls := run.exit.snapshot(); len(calls) != 0 {
				t.Errorf("exit calls = %v, want none", calls)
			}
		})
	}
	t.Run("other-error", func(t *testing.T) {
		t.Parallel()
		detail := "启动服务失败：未知原因"
		stderr := &bytes.Buffer{}
		run := startSignalsRun(func(context.Context, StartOptions) (stopper, error) {
			return nil, errors.New(detail)
		}, StartOptions{Stderr: stderr}, make(chan os.Signal, 1))
		if got := run.awaitCode(t); got != 1 {
			t.Errorf("exit code = %d, want 1", got)
		}
		if got := stderr.String(); got != detail+"\n" {
			t.Errorf("stderr = %q, want %q", got, detail+"\n")
		}
		if calls := run.exit.snapshot(); len(calls) != 0 {
			t.Errorf("exit calls = %v, want none", calls)
		}
	})
}

// TestSignalsStartFailureNilStderr checks that a nil Stderr discards the
// startup failure explanation without affecting the exit code.
func TestSignalsStartFailureNilStderr(t *testing.T) {
	t.Parallel()
	run := startSignalsRun(func(context.Context, StartOptions) (stopper, error) {
		return nil, &StartError{Kind: StartConfig, Detail: "配置不合法"}
	}, StartOptions{}, make(chan os.Signal, 1))
	if got := run.awaitCode(t); got != 2 {
		t.Errorf("exit code = %d, want 2", got)
	}
}

// TestSignalsSingleStopSignal checks that SIGTERM and SIGINT each trigger one
// orderly stop and exit with code 0 without writing to Stderr.
func TestSignalsSingleStopSignal(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  os.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGINT", syscall.SIGINT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &signalsFakeStopper{}
			signals := make(chan os.Signal, 1)
			stderr := &bytes.Buffer{}
			run := startSignalsRun(signalsReturningStart(fake), StartOptions{Stderr: stderr}, signals)
			signals <- tc.sig
			if got := run.awaitCode(t); got != 0 {
				t.Errorf("exit code = %d, want 0", got)
			}
			if calls := fake.calls.Load(); calls != 1 {
				t.Errorf("Stop calls = %d, want 1", calls)
			}
			if got := stderr.String(); got != "" {
				t.Errorf("stderr = %q, want empty", got)
			}
			if calls := run.exit.snapshot(); len(calls) != 0 {
				t.Errorf("exit calls = %v, want none", calls)
			}
		})
	}
}

// TestSignalsOtherSignalsIgnored checks that signals other than SIGTERM and
// SIGINT neither stop the service nor trigger exit while running or stopping.
func TestSignalsOtherSignalsIgnored(t *testing.T) {
	t.Run("while-running", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		fake := &signalsFakeStopper{entered: entered, release: release}
		signals := make(chan os.Signal)
		run := startSignalsRun(signalsReturningStart(fake), StartOptions{}, signals)
		signals <- syscall.SIGHUP
		signals <- syscall.SIGUSR1
		signals <- syscall.SIGTERM
		<-entered
		close(release)
		if got := run.awaitCode(t); got != 0 {
			t.Errorf("exit code = %d, want 0", got)
		}
		if calls := fake.calls.Load(); calls != 1 {
			t.Errorf("Stop calls = %d, want 1", calls)
		}
		if calls := run.exit.snapshot(); len(calls) != 0 {
			t.Errorf("exit calls = %v, want none", calls)
		}
	})
	t.Run("while-stopping", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		fake := &signalsFakeStopper{entered: entered, release: release}
		signals := make(chan os.Signal)
		run := startSignalsRun(signalsReturningStart(fake), StartOptions{}, signals)
		signals <- syscall.SIGTERM
		<-entered
		signals <- syscall.SIGHUP
		close(release)
		if got := run.awaitCode(t); got != 0 {
			t.Errorf("exit code = %d, want 0", got)
		}
		if calls := fake.calls.Load(); calls != 1 {
			t.Errorf("Stop calls = %d, want 1", calls)
		}
		if calls := run.exit.snapshot(); len(calls) != 0 {
			t.Errorf("exit calls = %v, want none", calls)
		}
	})
}

// TestSignalsSecondStopSignalDuringStop checks that a second stop signal while
// stopping calls exit(130) and returns 130 immediately.
func TestSignalsSecondStopSignalDuringStop(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	fake := &signalsFakeStopper{entered: entered, release: release}
	signals := make(chan os.Signal)
	run := startSignalsRun(signalsReturningStart(fake), StartOptions{}, signals)
	signals <- syscall.SIGTERM
	<-entered
	signals <- syscall.SIGINT
	close(release)
	if got := run.awaitCode(t); got != 130 {
		t.Errorf("exit code = %d, want 130", got)
	}
	if calls := run.exit.snapshot(); len(calls) != 1 || calls[0] != 130 {
		t.Errorf("exit calls = %v, want [130]", calls)
	}
}

// TestSignalsSignalDuringStartupAbandons checks that a stop signal during
// startup cancels the start and returns 0 without writing a failure or calling Stop.
func TestSignalsSignalDuringStartupAbandons(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	canceled := make(chan struct{})
	finish := make(chan struct{})
	signals := make(chan os.Signal)
	stderr := &bytes.Buffer{}
	run := startSignalsRun(func(ctx context.Context, _ StartOptions) (stopper, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-finish
		return nil, ctx.Err()
	}, StartOptions{Stderr: stderr}, signals)
	<-started
	signals <- syscall.SIGTERM
	<-canceled
	close(finish)
	if got := run.awaitCode(t); got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	if got := stderr.String(); got != "" {
		t.Errorf("stderr = %q, want empty", got)
	}
	if calls := run.exit.snapshot(); len(calls) != 0 {
		t.Errorf("exit calls = %v, want none", calls)
	}
}

// TestSignalsSecondStopSignalDuringStartupAbandon checks that a second stop
// signal while startup is being abandoned calls exit(130) and returns 130.
func TestSignalsSecondStopSignalDuringStartupAbandon(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	canceled := make(chan struct{})
	finish := make(chan struct{})
	signals := make(chan os.Signal)
	run := startSignalsRun(func(ctx context.Context, _ StartOptions) (stopper, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-finish
		return nil, ctx.Err()
	}, StartOptions{}, signals)
	<-started
	signals <- syscall.SIGTERM
	<-canceled
	signals <- syscall.SIGINT
	close(finish)
	if got := run.awaitCode(t); got != 130 {
		t.Errorf("exit code = %d, want 130", got)
	}
	if calls := run.exit.snapshot(); len(calls) != 1 || calls[0] != 130 {
		t.Errorf("exit calls = %v, want [130]", calls)
	}
}

// TestSignalsDrainTimeoutExitCode checks that every drain-timeout-only error
// tree exits 0 silently and any other leaf exits 1 with its failure once.
func TestSignalsDrainTimeoutExitCode(t *testing.T) {
	other := errors.New("ledger stop failed")
	speedNested := fmt.Errorf("core: module %q Stop: %w", "http",
		fmt.Errorf("%w: listener did not drain", ErrDrainTimeout))
	joinedOther := errors.Join(
		speedNested,
		fmt.Errorf("core: module %q Stop: %w", "bad", other),
	)
	cases := []struct {
		name       string
		err        error
		wantCode   int
		wantStderr string
		wantCount  int
	}{
		{"exact", ErrDrainTimeout, 0, "", 0},
		{"wrapped", fmt.Errorf("排空超时：%w", ErrDrainTimeout), 0, "", 0},
		{"speed nested", speedNested, 0, "", 0},
		{"joined drain only", errors.Join(ErrDrainTimeout, speedNested), 0, "", 0},
		{"joined with other", joinedOther, 1, other.Error(), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &signalsFakeStopper{err: tc.err}
			signals := make(chan os.Signal, 1)
			stderr := &bytes.Buffer{}
			run := startSignalsRun(signalsReturningStart(fake), StartOptions{Stderr: stderr}, signals)
			signals <- syscall.SIGTERM
			if got := run.awaitCode(t); got != tc.wantCode {
				t.Errorf("exit code = %d, want %d", got, tc.wantCode)
			}
			if calls := fake.calls.Load(); calls != 1 {
				t.Errorf("Stop calls = %d, want 1", calls)
			}
			text := stderr.String()
			if tc.wantCode == 0 && text != "" {
				t.Errorf("stderr = %q, want empty", text)
			}
			if tc.wantCode != 0 {
				if !strings.Contains(text, "停止服务失败：") {
					t.Errorf("stderr = %q，没有停止失败的说明", text)
				}
				if got := strings.Count(text, tc.wantStderr); got != tc.wantCount {
					t.Errorf("stderr = %q，%q 出现 %d 次，想要 %d 次", text, tc.wantStderr, got, tc.wantCount)
				}
			}
			if calls := run.exit.snapshot(); len(calls) != 0 {
				t.Errorf("exit calls = %v, want none", calls)
			}
		})
	}
}

// TestSignalsStopFailureExitCode checks that an orderly stop failure exits with
// code 1 and explains the failure once on Stderr.
func TestSignalsStopFailureExitCode(t *testing.T) {
	t.Parallel()
	stopErr := errors.New("关闭数据库失败")
	fake := &signalsFakeStopper{err: stopErr}
	signals := make(chan os.Signal, 1)
	stderr := &bytes.Buffer{}
	run := startSignalsRun(signalsReturningStart(fake), StartOptions{Stderr: stderr}, signals)
	signals <- syscall.SIGTERM
	if got := run.awaitCode(t); got != 1 {
		t.Errorf("exit code = %d, want 1", got)
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Errorf("Stop calls = %d, want 1", calls)
	}
	text := stderr.String()
	if got := strings.TrimSpace(text); got != "停止服务失败：关闭数据库失败" {
		t.Errorf("stderr = %q, want stop failure message", got)
	}
	if got := strings.Count(text, "关闭数据库失败"); got != 1 {
		t.Errorf("failure message occurrences = %d, want 1", got)
	}
	if calls := run.exit.snapshot(); len(calls) != 0 {
		t.Errorf("exit calls = %v, want none", calls)
	}
}
