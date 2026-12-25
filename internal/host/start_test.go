package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

var startTestFixedTime = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

type startTestRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *startTestRecorder) add(event string) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *startTestRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

type startTestCallbacks struct {
	newFn   func(context.Context, *core.Registry) (any, error)
	migrate func(context.Context, *core.Registry, any) error
	init    func(context.Context, *core.Registry, any) error
	start   func(context.Context, *core.Registry, any) error
	serve   func(context.Context, *core.Registry, any) error
	stop    func(context.Context, *core.Registry, any) error
	close   func(context.Context, *core.Registry, any) error
}

type startTestModuleSpec struct {
	name      string
	requires  []core.Requirement
	provides  []core.Provision
	resources []any
	instance  any
	cb        startTestCallbacks
	recorder  *startTestRecorder
}

func newStartTestModule(spec startTestModuleSpec) core.Module {
	module := core.Module{
		Name:      spec.name,
		Requires:  spec.requires,
		Provides:  spec.provides,
		Resources: spec.resources,
	}
	record := func(stage string) {
		if spec.recorder != nil {
			spec.recorder.add(stage + " " + spec.name)
		}
	}
	if spec.cb.newFn != nil || spec.instance != nil {
		module.New = func(ctx context.Context, reg *core.Registry) (any, error) {
			record("new")
			if spec.cb.newFn != nil {
				return spec.cb.newFn(ctx, reg)
			}
			return spec.instance, nil
		}
	}
	if spec.cb.migrate != nil {
		module.Migrate = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("migrate")
			return spec.cb.migrate(ctx, reg, instance)
		}
	}
	if spec.cb.init != nil {
		module.Init = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("init")
			return spec.cb.init(ctx, reg, instance)
		}
	}
	if spec.cb.start != nil {
		module.Start = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("start")
			return spec.cb.start(ctx, reg, instance)
		}
	}
	if spec.cb.serve != nil {
		module.Serve = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("serve")
			return spec.cb.serve(ctx, reg, instance)
		}
	}
	if spec.cb.stop != nil {
		module.Stop = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("stop")
			return spec.cb.stop(ctx, reg, instance)
		}
	}
	if spec.cb.close != nil {
		module.Close = func(ctx context.Context, reg *core.Registry, instance any) error {
			record("close")
			return spec.cb.close(ctx, reg, instance)
		}
	}
	return module
}

func startTestNoopStage(context.Context, *core.Registry, any) error { return nil }

func startTestRecordingCallbacks(recorder *startTestRecorder) startTestCallbacks {
	return startTestCallbacks{
		init:  startTestNoopStage,
		start: startTestNoopStage,
		stop:  startTestNoopStage,
		close: startTestNoopStage,
	}
}

func startTestConfig(dataDir string) Config {
	return Config{
		DataDir:      dataDir,
		LogLevel:     "info",
		Address:      "127.0.0.1:0",
		WriteTimeout: 5 * time.Second,
		Drain:        2 * time.Second,
	}
}

func startTestOptions(dir string, c Config, modules func(Config) []core.Module) StartOptions {
	if c.DataDir == "" {
		c.DataDir = dir
	}
	return StartOptions{
		DataDir: dir,
		Clock:   testclock.New(startTestFixedTime),
		Load:    func() (Config, error) { return c, nil },
		Modules: modules,
		Stderr:  io.Discard,
	}
}

func startTestStart(t *testing.T, ctx context.Context, o StartOptions) *Instance {
	t.Helper()
	if o.Clock == nil {
		o.Clock = testclock.New(startTestFixedTime)
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	inst, err := startTestTry(t, ctx, o)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { startTestCleanupStop(t, inst) })
	return inst
}

// startTestTry calls Start and sends the configuration diagnostics it wrote to
// t's log unless the caller set o.ConfigDiagnostics.
func startTestTry(t *testing.T, ctx context.Context, o StartOptions) (*Instance, error) {
	t.Helper()
	var diagnostics bytes.Buffer
	own := o.ConfigDiagnostics == nil
	if own {
		o.ConfigDiagnostics = &diagnostics
	}
	inst, err := Start(ctx, o)
	if own {
		startTestLogDiagnostics(t, &diagnostics)
	}
	return inst, err
}

func startTestLogDiagnostics(t *testing.T, diagnostics *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
}

func startTestCleanupStop(t *testing.T, inst *Instance) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(ctx); err != nil && !errors.Is(err, ErrDrainTimeout) {
		t.Errorf("Stop: %v", err)
	}
}

func startTestFreeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate a free port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("release the free port: %v", err)
	}
	return addr
}

func startTestHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	// Fresh connections keep a spare pooled connection from staying accepted
	// but unused, which holds the server's drain until its timeout expires.
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

type startTestResponse struct {
	status int
	body   string
	err    error
}

func startTestDo(client *http.Client, method, url string, body []byte) startTestResponse {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return startTestResponse{err: err}
	}
	resp, err := client.Do(req)
	if err != nil {
		return startTestResponse{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return startTestResponse{status: resp.StatusCode, err: err}
	}
	return startTestResponse{status: resp.StatusCode, body: string(data)}
}

func startTestAssertHealthy(t *testing.T, client *http.Client, inst *Instance) {
	t.Helper()
	res := startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/health", nil)
	if res.err != nil {
		t.Fatalf("GET /health: %v", res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("GET /health status = %d, body %q", res.status, res.body)
	}
}

func startTestReadLock(t *testing.T, dir string) lockInfo {
	t.Helper()
	raw, err := os.ReadFile(pathsOf(dir).Lock)
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	var info lockInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("decode lock file %q: %v", raw, err)
	}
	return info
}

func startTestAssertLockFree(t *testing.T, dir string) {
	t.Helper()
	lock, err := acquireLock(pathsOf(dir), startTestFixedTime)
	if err != nil {
		t.Errorf("lock was not released: %v", err)
		return
	}
	if releaseErr := lock.Release(); releaseErr != nil {
		t.Errorf("release test lock: %v", releaseErr)
	}
}

func startTestExpectStartError(t *testing.T, err error, wantKind StartErrorKind) *StartError {
	t.Helper()
	var startErr *StartError
	if !errors.As(err, &startErr) {
		t.Fatalf("Start error = %T %v, want *StartError", err, err)
	}
	if startErr.Kind != wantKind {
		t.Fatalf("StartError.Kind = %q, want %q; detail: %s", startErr.Kind, wantKind, startErr.Detail)
	}
	if startErr.Detail == "" {
		t.Fatal("StartError.Detail is empty")
	}
	return startErr
}

func startTestWait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("waited over 5 seconds for %s", what)
		var zero T
		return zero
	}
}

func startTestRouteModule(name string, setup func(api speedhttp.Endpoint)) core.Module {
	return core.Module{
		Name:     name,
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			api, err := router.Endpoint(endpointAPIName)
			if err != nil {
				return err
			}
			setup(api)
			return nil
		},
	}
}

type startTestTokenA interface {
	startTestTokenA()
}

type startTestTokenB interface {
	startTestTokenB()
}

type startTestTokenC interface {
	startTestTokenC()
}

type startTestChainInstance struct{}

func (*startTestChainInstance) startTestTokenA() {}
func (*startTestChainInstance) startTestTokenB() {}
func (*startTestChainInstance) startTestTokenC() {}

// TestStartOrderAndLock checks that modules start and stop in dependency order
// and the lock is held until stop completes.
func TestStartOrderAndLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	recorder := &startTestRecorder{}
	modules := func(Config) []core.Module {
		a := newStartTestModule(startTestModuleSpec{
			name:     "start-order-a",
			provides: []core.Provision{{Token: (*startTestTokenA)(nil)}},
			instance: &startTestChainInstance{},
			recorder: recorder,
			cb:       startTestRecordingCallbacks(recorder),
		})
		b := newStartTestModule(startTestModuleSpec{
			name:     "start-order-b",
			requires: []core.Requirement{{Token: (*startTestTokenA)(nil)}},
			provides: []core.Provision{{Token: (*startTestTokenB)(nil)}},
			instance: &startTestChainInstance{},
			recorder: recorder,
			cb:       startTestRecordingCallbacks(recorder),
		})
		c := newStartTestModule(startTestModuleSpec{
			name:     "start-order-c",
			requires: []core.Requirement{{Token: (*startTestTokenB)(nil)}},
			provides: []core.Provision{{Token: (*startTestTokenC)(nil)}},
			instance: &startTestChainInstance{},
			recorder: recorder,
			cb:       startTestRecordingCallbacks(recorder),
		})
		return []core.Module{a, b, c}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))

	wantBeforeStop := []string{
		"new start-order-a", "new start-order-b", "new start-order-c",
		"init start-order-a", "init start-order-b", "init start-order-c",
		"start start-order-a", "start start-order-b", "start start-order-c",
	}
	if got := recorder.snapshot(); !slices.Equal(got, wantBeforeStop) {
		t.Fatalf("event order during startup = %v, want %v", got, wantBeforeStop)
	}

	info := startTestReadLock(t, dir)
	if info.Address != inst.Addr() {
		t.Errorf("lock file address = %q, instance address %q", info.Address, inst.Addr())
	}
	if info.PID != os.Getpid() {
		t.Errorf("lock file pid = %d, want %d", info.PID, os.Getpid())
	}
	if !info.StartedAt.Equal(startTestFixedTime) {
		t.Errorf("lock file start time = %v, want %v", info.StartedAt, startTestFixedTime)
	}
	if _, err := acquireLock(pathsOf(dir), startTestFixedTime); err == nil {
		t.Error("second acquireLock succeeded while running")
	} else {
		var locked *lockedError
		if !errors.As(err, &locked) {
			t.Errorf("second acquireLock while running returned %T %v, want lockedError", err, err)
		}
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	wantAll := append(slices.Clone(wantBeforeStop),
		"stop start-order-c", "stop start-order-b", "stop start-order-a",
		"close start-order-c", "close start-order-b", "close start-order-a",
	)
	if got := recorder.snapshot(); !slices.Equal(got, wantAll) {
		t.Errorf("event order after stop = %v, want %v", got, wantAll)
	}
	startTestAssertLockFree(t, dir)
}

// TestStartStopHoldsLockUntilDone checks that the lock stays held while Stop
// waits for a module's Stop callback.
func TestStartStopHoldsLockUntilDone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	modules := func(Config) []core.Module {
		return []core.Module{newStartTestModule(startTestModuleSpec{
			name:     "start-stop-lock",
			instance: &struct{}{},
			cb: startTestCallbacks{
				start: startTestNoopStage,
				stop: func(context.Context, *core.Registry, any) error {
					close(stopEntered)
					<-stopRelease
					return nil
				},
			},
		})}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))

	stopDone := make(chan error, 1)
	go func() { stopDone <- inst.Stop(context.Background()) }()
	startTestWait(t, stopEntered, "Stop starts")

	if _, err := acquireLock(pathsOf(dir), startTestFixedTime); err == nil {
		t.Fatal("acquireLock succeeded while Stop was in progress")
	} else {
		var locked *lockedError
		if !errors.As(err, &locked) {
			t.Errorf("acquireLock during Stop returned %T %v, want lockedError", err, err)
		}
	}
	close(stopRelease)
	if err := startTestWait(t, stopDone, "Stop returns"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	startTestAssertLockFree(t, dir)
}

// TestStartModuleStartBeforeListener checks that a module's Start runs before
// the HTTP listener accepts connections.
func TestStartModuleStartBeforeListener(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	client := startTestHTTPClient(t)
	var started *Instance
	for attempt := 0; attempt < 8; attempt++ {
		addr := startTestFreeAddress(t)
		cfg := startTestConfig(dir)
		cfg.Address = addr
		var dialErr error
		modules := func(c Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-before-listen",
				instance: &struct{}{},
				cb: startTestCallbacks{
					start: func(_ context.Context, _ *core.Registry, _ any) error {
						conn, err := net.DialTimeout("tcp", c.Address, 100*time.Millisecond)
						if err == nil {
							_ = conn.Close()
							return errors.New("start-before-listen: API has already started accepting requests")
						}
						dialErr = err
						return nil
					},
				},
			})}
		}
		inst, err := startTestTry(t, context.Background(), startTestOptions(dir, cfg, modules))
		if err != nil {
			var startErr *StartError
			if errors.As(err, &startErr) && (startErr.Kind == StartPortInUse || strings.Contains(startErr.Detail, "start-before-listen")) {
				continue
			}
			t.Fatalf("Start: %v", err)
		}
		started = inst
		t.Cleanup(func() { startTestCleanupStop(t, started) })
		if dialErr == nil {
			t.Fatal("connected to listening address during module Start, but listener should open only after Start")
		}
		startTestAssertHealthy(t, client, inst)
		if inst.Addr() != addr {
			t.Errorf("Addr() = %q, want fixed address %q", inst.Addr(), addr)
		}
		if info := startTestReadLock(t, dir); info.Address != addr {
			t.Errorf("lock file address = %q, want %q", info.Address, addr)
		}
		break
	}
	if started == nil {
		t.Fatal("could not start instance on a free port")
	}
}

func startTestStopAndAssertAddress(t *testing.T, inst *Instance, dir, addr string) {
	t.Helper()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if inst.Addr() != addr {
		t.Errorf("Addr() after Stop = %q, want %q", inst.Addr(), addr)
	}
	if info := startTestReadLock(t, dir); info.Address != addr {
		t.Errorf("lock file address after Stop = %q, want %q", info.Address, addr)
	}
}

// TestStartAddrAndLock checks that Addr reports the bound address, the lock
// file records it at port 0, a fixed port and error log level, and both keep
// the address after Stop.
func TestStartAddrAndLock(t *testing.T) {
	t.Parallel()
	t.Run("port zero", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		cfg := startTestConfig(dir)
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, nil))
		_, port, err := net.SplitHostPort(inst.Addr())
		if err != nil {
			t.Fatalf("Addr() = %q: %v", inst.Addr(), err)
		}
		if port == "" || port == "0" {
			t.Fatalf("Addr() = %q, port should be assigned by the system", inst.Addr())
		}
		if info := startTestReadLock(t, dir); info.Address != inst.Addr() {
			t.Errorf("lock file address = %q, Addr() = %q", info.Address, inst.Addr())
		}
		startTestAssertHealthy(t, client, inst)
		startTestStopAndAssertAddress(t, inst, dir, inst.Addr())
	})
	t.Run("fixed port", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		var inst *Instance
		var addr string
		for attempt := 0; attempt < 8; attempt++ {
			addr = startTestFreeAddress(t)
			cfg := startTestConfig(dir)
			cfg.Address = addr
			candidate, err := startTestTry(t, context.Background(), startTestOptions(dir, cfg, nil))
			if err == nil {
				inst = candidate
				t.Cleanup(func() { startTestCleanupStop(t, candidate) })
				break
			}
			var startErr *StartError
			if errors.As(err, &startErr) && startErr.Kind == StartPortInUse {
				continue
			}
			t.Fatalf("Start: %v", err)
		}
		if inst == nil {
			t.Fatal("could not start instance on fixed free port")
		}
		if inst.Addr() != addr {
			t.Errorf("Addr() = %q, want %q", inst.Addr(), addr)
		}
		if info := startTestReadLock(t, dir); info.Address != addr {
			t.Errorf("lock file address = %q, want %q", info.Address, addr)
		}
		startTestAssertHealthy(t, client, inst)
		startTestStopAndAssertAddress(t, inst, dir, addr)
	})
	t.Run("error log level", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		cfg := startTestConfig(dir)
		cfg.LogLevel = "error"
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, nil))
		_, port, err := net.SplitHostPort(inst.Addr())
		if err != nil {
			t.Fatalf("Addr() = %q: %v", inst.Addr(), err)
		}
		if port == "" || port == "0" {
			t.Fatalf("with log level error, Addr() = %q, did not obtain actual port", inst.Addr())
		}
		if info := startTestReadLock(t, dir); info.Address != inst.Addr() {
			t.Errorf("lock file address = %q, Addr() = %q", info.Address, inst.Addr())
		}
		startTestAssertHealthy(t, client, inst)
		startTestStopAndAssertAddress(t, inst, dir, inst.Addr())
	})
}

func startTestLogRecords(t *testing.T, dir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(pathsOf(dir).Log)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	var records []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// TestStartStopDrain checks that Stop signals draining requests, lets them
// finish within the timeout, cuts them at the timeout with a warning, and
// keeps background contexts live during drain.
func TestStartStopDrain(t *testing.T) {
	t.Parallel()

	t.Run("draining request returns on stop", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		entered := make(chan struct{})
		returned := make(chan struct{})
		route := startTestRouteModule("start-drain-signal", func(api speedhttp.Endpoint) {
			api.Route(http.MethodGet, "/api/test/draining", func(c *gin.Context) {
				close(entered)
				select {
				case <-speedhttp.Draining(c.Request.Context()):
				case <-c.Request.Context().Done():
				}
				c.Status(http.StatusServiceUnavailable)
				close(returned)
			})
		})
		cfg := startTestConfig(dir)
		cfg.Drain = 5 * time.Second
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{route}
		}))
		client := startTestHTTPClient(t)

		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/draining", nil)
		}()
		startTestWait(t, entered, "request enters handler")
		stopCh := make(chan error, 1)
		go func() { stopCh <- inst.Stop(context.Background()) }()
		startTestWait(t, returned, "handler waiting on Draining returns")
		res := startTestWait(t, resCh, "request response")
		if res.err != nil {
			t.Fatalf("request error: %v", res.err)
		}
		if res.status != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", res.status)
		}
		if err := startTestWait(t, stopCh, "Stop returns"); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})

	t.Run("request completes within drain timeout", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bodyRead := make(chan struct{})
		drainStarted := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseAll)
		route := startTestRouteModule("start-drain-finish", func(api speedhttp.Endpoint) {
			api.Route(http.MethodPost, "/api/test/finish", func(c *gin.Context) {
				if _, err := io.ReadAll(c.Request.Body); err != nil {
					c.AbortWithStatus(http.StatusInternalServerError)
					return
				}
				close(bodyRead)
				go func() {
					<-speedhttp.Draining(c.Request.Context())
					close(drainStarted)
				}()
				<-release
				c.String(http.StatusOK, "ok")
			})
		})
		cfg := startTestConfig(dir)
		cfg.Drain = 5 * time.Second
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{route}
		}))
		client := startTestHTTPClient(t)

		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/finish", []byte("payload"))
		}()
		startTestWait(t, bodyRead, "finished reading request body")
		stopCh := make(chan error, 1)
		go func() { stopCh <- inst.Stop(context.Background()) }()
		startTestWait(t, drainStarted, "drain starts")
		select {
		case err := <-stopCh:
			t.Fatalf("Stop returned before handler finished: %v", err)
		default:
		}
		releaseAll()
		res := startTestWait(t, resCh, "request response")
		if res.err != nil {
			t.Fatalf("request error: %v", res.err)
		}
		if res.status != http.StatusOK || res.body != "ok" {
			t.Errorf("response = %d %q, want 200 ok", res.status, res.body)
		}
		if err := startTestWait(t, stopCh, "Stop returns"); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})

	t.Run("timeout cuts request and warns", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseAll)
		route := startTestRouteModule("start-drain-cut", func(api speedhttp.Endpoint) {
			api.Route(http.MethodGet, "/api/test/cut", func(c *gin.Context) {
				close(entered)
				<-release
				c.Status(http.StatusOK)
			})
		})
		recorder := &startTestRecorder{}
		after := newStartTestModule(startTestModuleSpec{
			name:     "start-drain-after",
			instance: &struct{}{},
			recorder: recorder,
			cb: startTestCallbacks{
				start: startTestNoopStage,
				stop:  startTestNoopStage,
			},
		})
		cfg := startTestConfig(dir)
		cfg.LogLevel = "warn"
		cfg.Drain = 250 * time.Millisecond
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{route, after}
		}))
		client := startTestHTTPClient(t)

		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/cut", nil)
		}()
		startTestWait(t, entered, "request enters handler")
		stopCh := make(chan error, 1)
		go func() { stopCh <- inst.Stop(context.Background()) }()
		err := startTestWait(t, stopCh, "drain-timeout Stop returns")
		if !errors.Is(err, ErrDrainTimeout) {
			t.Fatalf("Stop error = %v, want ErrDrainTimeout", err)
		}
		if !errors.Is(err, speedhttp.ErrDrainTimeout) {
			t.Fatalf("Stop error = %v, not the same value as speed's http.ErrDrainTimeout", err)
		}
		res := startTestWait(t, resCh, "cut request returns")
		if res.err == nil {
			t.Errorf("request past drain timeout was not cut: status %d body %q", res.status, res.body)
		}
		if got := recorder.snapshot(); !slices.Equal(got, []string{"new start-drain-after", "start start-drain-after", "stop start-drain-after"}) {
			t.Errorf("module events after drain timeout = %v; later modules should stop normally", got)
		}
		warningCount := 0
		for _, record := range startTestLogRecords(t, dir) {
			level, _ := record["level"].(string)
			message, _ := record["msg"].(string)
			if strings.EqualFold(level, "warn") && strings.Contains(strings.ToLower(message), "drain") {
				warningCount++
			}
		}
		if warningCount != 1 {
			t.Errorf("log has %d drain timeout warnings, want 1: %+v", warningCount, startTestLogRecords(t, dir))
		}
		releaseAll()
	})

	t.Run("background context stays live during drain", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		state := &startTestContextState{}
		entered := make(chan struct{})
		observed := make(chan error, 1)
		module := startTestModuleSpec{
			name:     "start-drain-context",
			requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
			instance: state,
			cb: startTestCallbacks{
				init: func(_ context.Context, reg *core.Registry, instance any) error {
					s := instance.(*startTestContextState)
					router, err := core.Resolve[speedhttp.Router](reg)
					if err != nil {
						return err
					}
					api, err := router.Endpoint(endpointAPIName)
					if err != nil {
						return err
					}
					api.Route(http.MethodGet, "/api/test/context", func(c *gin.Context) {
						close(entered)
						select {
						case <-speedhttp.Draining(c.Request.Context()):
						case <-c.Request.Context().Done():
						}
						observed <- s.err()
						c.Status(http.StatusNoContent)
					})
					return nil
				},
				start: func(ctx context.Context, _ *core.Registry, instance any) error {
					instance.(*startTestContextState).set(ctx)
					return nil
				},
			},
		}
		cfg := startTestConfig(dir)
		cfg.Drain = 5 * time.Second
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{newStartTestModule(module)}
		}))
		client := startTestHTTPClient(t)
		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/context", nil)
		}()
		startTestWait(t, entered, "request enters handler")
		stopCh := make(chan error, 1)
		go func() { stopCh <- inst.Stop(context.Background()) }()
		if err := startTestWait(t, observed, "read module context during drain"); err != nil {
			t.Fatalf("module context was already canceled during drain: %v", err)
		}
		res := startTestWait(t, resCh, "request response")
		if res.err != nil || res.status != http.StatusNoContent {
			t.Fatalf("response = %d %v, want 204", res.status, res.err)
		}
		if err := startTestWait(t, stopCh, "Stop returns"); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := state.err(); err == nil {
			t.Error("instance context was still not canceled after Stop returned")
		}
	})
}

type startTestHeldRow struct {
	database speeddb.Database
}

func startTestHeldRowModule(txEntered, requestCanceled, allowEnd, handlerDone chan struct{}) core.Module {
	migrations := fstest.MapFS{
		"sqlite/0001_held.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE held_rows (id INTEGER PRIMARY KEY AUTOINCREMENT, value TEXT NOT NULL);",
		)},
	}
	return core.Module{
		Name: "start-held-row",
		Requires: []core.Requirement{
			{Token: (*speeddb.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
		},
		Resources: []any{speeddb.Migrations{FS: migrations}},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[speeddb.Database](reg)
			if err != nil {
				return nil, err
			}
			return &startTestHeldRow{database: database}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			held := instance.(*startTestHeldRow)
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			api, err := router.Endpoint(endpointAPIName)
			if err != nil {
				return err
			}
			api.Route(http.MethodPost, "/api/test/held", func(c *gin.Context) {
				tx := held.database.DB().Begin()
				if tx.Error != nil {
					c.AbortWithStatus(http.StatusInternalServerError)
					return
				}
				if err := tx.Exec("INSERT INTO held_rows (value) VALUES (?)", "pending").Error; err != nil {
					_ = tx.Rollback()
					c.AbortWithStatus(http.StatusInternalServerError)
					return
				}
				close(txEntered)
				if requestCanceled != nil {
					<-c.Request.Context().Done()
					close(requestCanceled)
				}
				<-allowEnd
				_ = tx.Rollback()
				if handlerDone != nil {
					close(handlerDone)
				}
				c.Status(http.StatusNoContent)
			})
			return nil
		},
	}
}

// TestStartStopWaitsForDatabaseConnections checks that ordered stop waits for
// an open request transaction before releasing the lock and bounds that wait.
func TestStartStopWaitsForDatabaseConnections(t *testing.T) {
	t.Parallel()

	t.Run("cut request transaction", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		paths := pathsOf(dir)
		txEntered := make(chan struct{})
		requestCanceled := make(chan struct{})
		allowEnd := make(chan struct{})
		var allowOnce sync.Once
		allow := func() { allowOnce.Do(func() { close(allowEnd) }) }
		t.Cleanup(allow)
		handlerDone := make(chan struct{})
		module := startTestHeldRowModule(txEntered, requestCanceled, allowEnd, handlerDone)
		cfg := startTestConfig(dir)
		cfg.Drain = 200 * time.Millisecond
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{module}
		}))
		client := startTestHTTPClient(t)
		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/held", nil)
		}()
		startTestWait(t, txEntered, "write transaction starts")
		stopDone := make(chan error, 1)
		go func() { stopDone <- inst.Stop(context.Background()) }()
		startTestWait(t, requestCanceled, "cut request context is canceled")
		early := false
		select {
		case err := <-stopDone:
			early = true
			t.Errorf("Stop returned while write transaction still held connection: err=%v OpenConnections=%d", err, inst.openConnections())
		case <-time.After(500 * time.Millisecond):
		}
		allow()
		if !early {
			err := startTestWait(t, stopDone, "Stop returns")
			if !errors.Is(err, ErrDrainTimeout) {
				t.Errorf("Stop error = %v, want ErrDrainTimeout", err)
			}
			if got := inst.openConnections(); got != 0 {
				t.Errorf("OpenConnections after Stop returns = %d, want 0", got)
			}
			if info, statErr := os.Stat(paths.Database + "-wal"); statErr == nil && info.Size() > 0 {
				t.Errorf("state.db-wal still has %d bytes after Stop returns", info.Size())
			} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("stat state.db-wal: %v", statErr)
			}
			startTestAssertLockFree(t, dir)
			if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM held_rows WHERE value = ?", "pending"); got != 0 {
				t.Errorf("uncommitted rows table has %d rows, want 0", got)
			}
		}
		startTestWait(t, handlerDone, "handler returns")
		_ = startTestWait(t, resCh, "cut request returns")
	})

	t.Run("bound expires and warns", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		txEntered := make(chan struct{})
		allowEnd := make(chan struct{})
		var allowOnce sync.Once
		allow := func() { allowOnce.Do(func() { close(allowEnd) }) }
		t.Cleanup(allow)
		handlerDone := make(chan struct{})
		module := startTestHeldRowModule(txEntered, nil, allowEnd, handlerDone)
		cfg := startTestConfig(dir)
		cfg.Drain = 150 * time.Millisecond
		stderr := &bytes.Buffer{}
		o := startTestOptions(dir, cfg, func(Config) []core.Module {
			return []core.Module{module}
		})
		o.Stderr = stderr
		inst := startTestStart(t, context.Background(), o)
		inst.connectionWait = 150 * time.Millisecond
		client := startTestHTTPClient(t)
		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/held", nil)
		}()
		startTestWait(t, txEntered, "write transaction starts")
		start := time.Now()
		err := inst.Stop(context.Background())
		elapsed := time.Since(start)
		if !errors.Is(err, ErrDrainTimeout) || !onlyDrainTimeout(err) {
			t.Errorf("Stop error = %v, want only ErrDrainTimeout", err)
		}
		if elapsed > 3*time.Second {
			t.Errorf("Stop took %v, connection wait limit had no effect", elapsed)
		}
		text := stderr.String()
		if !strings.Contains(text, "stopping the service: waited over") ||
			!strings.Contains(text, "open connections: 1") {
			t.Errorf("stderr = %q, no connection wait timeout explanation", text)
		}
		startTestAssertLockFree(t, dir)
		allow()
		startTestWait(t, handlerDone, "handler returns")
		_ = startTestWait(t, resCh, "cut request returns")
	})
}

// TestStartStopDeadlineExpires checks that Stop returns the context error
// while stopping continues, keeps the lock, and completes on the next call.
func TestStartStopDeadlineExpires(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseStop := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseStop)
	var calls atomic.Int32
	modules := func(Config) []core.Module {
		return []core.Module{newStartTestModule(startTestModuleSpec{
			name:     "start-stop-deadline",
			instance: &struct{}{},
			cb: startTestCallbacks{
				start: startTestNoopStage,
				stop: func(context.Context, *core.Registry, any) error {
					calls.Add(1)
					close(entered)
					<-release
					return nil
				},
			},
		})}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := inst.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop(50ms) error = %v, want context.DeadlineExceeded", err)
	}
	startTestWait(t, entered, "module Stop starts")
	if lock, err := acquireLock(pathsOf(dir), startTestFixedTime); err == nil {
		_ = lock.Release()
		t.Fatal("lock was released after Stop ctx expired while stop was still in progress")
	}
	releaseStop()
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer secondCancel()
	if err := inst.Stop(secondCtx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("module Stop called %d times, want 1", got)
	}
	startTestAssertLockFree(t, dir)
}

// TestStartStopRepeatedResultAfterDrainTimeout checks that repeated sequential
// and concurrent Stop calls after a drain timeout all return ErrDrainTimeout.
func TestStartStopRepeatedResultAfterDrainTimeout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	returned := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHandler)
	route := startTestRouteModule("start-repeat-drain", func(api speedhttp.Endpoint) {
		api.Route(http.MethodGet, "/api/test/repeat", func(c *gin.Context) {
			close(entered)
			<-release
			close(returned)
			c.Status(http.StatusOK)
		})
	})
	cfg := startTestConfig(dir)
	cfg.Drain = 200 * time.Millisecond
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
		return []core.Module{route}
	}))
	client := startTestHTTPClient(t)
	resCh := make(chan startTestResponse, 1)
	go func() {
		resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/repeat", nil)
	}()
	startTestWait(t, entered, "request enters handler")

	firstCtx, cancelFirst := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFirst()
	first := inst.Stop(firstCtx)
	if !errors.Is(first, ErrDrainTimeout) {
		t.Fatalf("first Stop error = %v, want ErrDrainTimeout", first)
	}
	secondCtx, cancelSecond := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelSecond()
	second := inst.Stop(secondCtx)
	if !errors.Is(second, ErrDrainTimeout) {
		t.Errorf("second Stop error = %v, want ErrDrainTimeout", second)
	}
	const callers = 4
	concurrent := make(chan error, callers)
	for range callers {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			concurrent <- inst.Stop(ctx)
		}()
	}
	for range callers {
		if err := startTestWait(t, concurrent, "concurrent Stop returns"); !errors.Is(err, ErrDrainTimeout) {
			t.Errorf("concurrent Stop error = %v, want ErrDrainTimeout", err)
		}
	}
	releaseHandler()
	startTestWait(t, returned, "handler returns")
	_ = startTestWait(t, resCh, "cut request returns")
}

type startTestContextState struct {
	mu  sync.Mutex
	ctx context.Context
}

func (s *startTestContextState) set(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
}

func (s *startTestContextState) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return nil
	}
	return s.ctx.Err()
}

// TestStartFailureKinds checks that each startup failure maps to its documented
// kind, explains it, and releases the lock.
func TestStartFailureKinds(t *testing.T) {
	t.Parallel()

	t.Run("locked", func(t *testing.T) {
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
		const holderAddress = "127.0.0.1:40991"
		if setErr := holder.SetAddress(holderAddress); setErr != nil {
			t.Fatalf("SetAddress: %v", setErr)
		}
		loadCalled := false
		modulesCalled := false
		opts := StartOptions{
			DataDir: dir,
			Clock:   testclock.New(startTestFixedTime),
			Stderr:  io.Discard,
			Load: func() (Config, error) {
				loadCalled = true
				return Config{}, errors.New("Load should not be called when lock is held")
			},
			Modules: func(Config) []core.Module {
				modulesCalled = true
				return nil
			},
		}
		_, err = startTestTry(t, context.Background(), opts)
		startErr := startTestExpectStartError(t, err, StartLocked)
		if loadCalled {
			t.Error("Load was still called when lock is held")
		}
		if modulesCalled {
			t.Error("Modules was still called when lock is held")
		}
		for _, want := range []string{strconv.Itoa(os.Getpid()), holderAddress, "devflow.lock"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("locked Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		if _, err := acquireLock(pathsOf(dir), startTestFixedTime); err == nil {
			t.Error("held lock was released after Start failed")
		} else {
			var locked *lockedError
			if !errors.As(err, &locked) {
				t.Errorf("acquireLock again returned %T %v, want lockedError", err, err)
			}
		}
	})

	t.Run("config load error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		badPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(badPath, []byte("log:\n  level: bogus\n"), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		modulesCalled := false
		opts := StartOptions{
			DataDir: dir,
			Clock:   testclock.New(startTestFixedTime),
			Stderr:  io.Discard,
			Load:    func() (Config, error) { return LoadConfig(badPath) },
			Modules: func(Config) []core.Module {
				modulesCalled = true
				return nil
			},
		}
		_, err := startTestTry(t, context.Background(), opts)
		startErr := startTestExpectStartError(t, err, StartConfig)
		if modulesCalled {
			t.Error("Modules was still called after Load failed")
		}
		for _, want := range []string{"log.level", "bogus"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("config Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("config data directory mismatch", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		other := t.TempDir()
		cfg := startTestConfig(other)
		modulesCalled := false
		opts := StartOptions{
			DataDir: dir,
			Clock:   testclock.New(startTestFixedTime),
			Stderr:  io.Discard,
			Load:    func() (Config, error) { return cfg, nil },
			Modules: func(Config) []core.Module {
				modulesCalled = true
				return nil
			},
		}
		_, err := startTestTry(t, context.Background(), opts)
		startErr := startTestExpectStartError(t, err, StartConfig)
		if modulesCalled {
			t.Error("Modules was still called when data directory differs")
		}
		for _, want := range []string{dir, other} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("config Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("data directory unreadable database", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("file permission checks do not work as root; skipping the unreadable state.db case")
		}
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 5)
		if err := os.Chmod(paths.Database, 0o000); err != nil {
			t.Fatalf("chmod state.db: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(paths.Database, 0o600) })
		newCalled := false
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name: "start-unreadable-db",
				cb: startTestCallbacks{newFn: func(context.Context, *core.Registry) (any, error) {
					newCalled = true
					return &struct{}{}, nil
				}},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartDataDir)
		if newCalled {
			t.Error("module New still ran when database was unreadable")
		}
		lower := strings.ToLower(startErr.Detail)
		if !strings.Contains(startErr.Detail, paths.Database) {
			t.Errorf("data-dir Detail %q does not contain database path %q", startErr.Detail, paths.Database)
		}
		if !strings.Contains(lower, "permission denied") && !strings.Contains(lower, "operation not permitted") {
			t.Errorf("data-dir Detail %q does not contain the system-provided reason", startErr.Detail)
		}
		if strings.Contains(lower, "corrupt") {
			t.Errorf("data-dir Detail %q describes an unreadable database as corrupt", startErr.Detail)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("data directory database journal directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		paths := pathsOf(dir)
		if err := os.MkdirAll(paths.Database+"-journal", 0o700); err != nil {
			t.Fatalf("create state.db-journal directory: %v", err)
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		startErr := startTestExpectStartError(t, err, StartDataDir)
		lower := strings.ToLower(startErr.Detail)
		if !strings.Contains(startErr.Detail, paths.Database) {
			t.Errorf("data-dir Detail %q does not contain database path %q", startErr.Detail, paths.Database)
		}
		if !strings.Contains(lower, "unable to open database file") && !strings.Contains(lower, "disk i/o error") {
			t.Errorf("data-dir Detail %q does not contain the system-provided reason", startErr.Detail)
		}
		if strings.Contains(lower, "corrupt") {
			t.Errorf("data-dir Detail %q describes an unopenable database as corrupt", startErr.Detail)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("data directory log file directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		paths := pathsOf(dir)
		if err := os.MkdirAll(paths.Log, 0o700); err != nil {
			t.Fatalf("create logs/devflow.log directory: %v", err)
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		startErr := startTestExpectStartError(t, err, StartDataDir)
		lower := strings.ToLower(startErr.Detail)
		if !strings.Contains(startErr.Detail, paths.Log) {
			t.Errorf("data-dir Detail %q does not contain log path %q", startErr.Detail, paths.Log)
		}
		if !strings.Contains(lower, "is a directory") && !strings.Contains(lower, "directory") {
			t.Errorf("data-dir Detail %q does not contain the system-provided reason", startErr.Detail)
		}
		if strings.Contains(lower, "corrupt") {
			t.Errorf("data-dir Detail %q describes an unopenable log file as corrupt", startErr.Detail)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("corrupt database", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 5)
		data := dbCheckTestRead(t, paths.Database)
		text := bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1)
		copy(data, text)
		if err := os.WriteFile(paths.Database, data, 0o600); err != nil {
			t.Fatalf("corrupt database: %v", err)
		}
		before := dbCheckTestRead(t, paths.Database)
		newCalled := false
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name: "start-corrupt",
				cb: startTestCallbacks{newFn: func(context.Context, *core.Registry) (any, error) {
					newCalled = true
					return &struct{}{}, nil
				}},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartCorrupt)
		if newCalled {
			t.Error("module New still ran when database was corrupt")
		}
		if !strings.Contains(startErr.Detail, paths.Database) {
			t.Errorf("corrupt Detail %q does not contain database path %q", startErr.Detail, paths.Database)
		}
		if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(before, after) {
			t.Error("Start changed database content when database was corrupt")
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("unknown migration", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		paths := pathsOf(dir)
		records := []migrationID{{Module: "fake-unknown", File: "0002_unknown.sql"}}
		dbCheckTestCreateDB(t, paths.Database, true, records, 2)
		before := dbCheckTestRead(t, paths.Database)
		newCalled := false
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name: "fake-unknown",
				cb: startTestCallbacks{newFn: func(context.Context, *core.Registry) (any, error) {
					newCalled = true
					return &struct{}{}, nil
				}},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartUnknownMigration)
		if newCalled {
			t.Error("module New still ran when there are unknown migrations")
		}
		for _, want := range []string{paths.Database, "fake-unknown", "0002_unknown.sql", "newer version"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("unknown-migration Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(before, after) {
			t.Error("Start changed database content when there are unknown migrations")
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("migration failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		recorder := &startTestRecorder{}
		migrations := fstest.MapFS{
			"sqlite/0001_fail.sql": &fstest.MapFile{Data: []byte("INSERT INTO no_such_table (id) VALUES (1);")},
		}
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:      "start-mig-fail",
				requires:  []core.Requirement{{Token: (*speeddb.Database)(nil)}},
				resources: []any{speeddb.Migrations{FS: migrations}},
				instance:  &startTestChainInstance{},
				recorder:  recorder,
				cb: startTestCallbacks{
					start: startTestNoopStage,
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartMigration)
		if !errors.Is(err, speeddb.ErrMigrationFailed) {
			t.Errorf("Start error %v is not classified by errors.Is as db.ErrMigrationFailed", err)
		}
		for _, want := range []string{"start-mig-fail", "0001_fail.sql"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("migration Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		got := recorder.snapshot()
		if !slices.Contains(got, "new start-mig-fail") || !slices.Contains(got, "stop start-mig-fail") {
			t.Errorf("events after migration failure = %v; modules should be constructed and stopped", got)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("port in use", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		holder, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = holder.Close() })
		addr := holder.Addr().String()
		cfg := startTestConfig(dir)
		cfg.Address = addr
		recorder := &startTestRecorder{}
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-port-module",
				instance: &struct{}{},
				recorder: recorder,
				cb: startTestCallbacks{
					start: startTestNoopStage,
					stop:  startTestNoopStage,
				},
			})}
		}
		_, err = startTestTry(t, context.Background(), startTestOptions(dir, cfg, modules))
		startErr := startTestExpectStartError(t, err, StartPortInUse)
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("Start error %v is not classified by errors.Is as syscall.EADDRINUSE", err)
		}
		if !strings.Contains(startErr.Detail, addr) {
			t.Errorf("port-in-use Detail %q does not contain listen address %q", startErr.Detail, addr)
		}
		lower := strings.ToLower(startErr.Detail)
		if !strings.Contains(lower, "address already in use") && !strings.Contains(lower, "bind") && !strings.Contains(lower, "already in use") {
			t.Errorf("port-in-use Detail %q does not contain the system-provided reason", startErr.Detail)
		}
		if got := recorder.snapshot(); !slices.Contains(got, "start start-port-module") || !slices.Contains(got, "stop start-port-module") {
			t.Errorf("events after port in use = %v; started modules should stop", got)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("module failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		sentinel := errors.New("start fake module failure")
		recorder := &startTestRecorder{}
		modules := func(Config) []core.Module {
			a := newStartTestModule(startTestModuleSpec{
				name:     "start-fail-a",
				provides: []core.Provision{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb:       startTestRecordingCallbacks(recorder),
			})
			b := newStartTestModule(startTestModuleSpec{
				name:     "start-fail-b",
				requires: []core.Requirement{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb: startTestCallbacks{
					init: startTestNoopStage,
					start: func(context.Context, *core.Registry, any) error {
						return sentinel
					},
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})
			return []core.Module{a, b}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartModule)
		if !errors.Is(err, sentinel) {
			t.Errorf("Start error %v does not carry the error returned by module", err)
		}
		if !strings.Contains(startErr.Detail, sentinel.Error()) {
			t.Errorf("module Detail %q does not contain the reason returned by module", startErr.Detail)
		}
		got := recorder.snapshot()
		for _, want := range []string{"start start-fail-a", "start start-fail-b", "stop start-fail-b", "stop start-fail-a"} {
			if !slices.Contains(got, want) {
				t.Errorf("events after module start failure %v do not contain %q", got, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("listener address lookup failure", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			router   speedhttp.Router
			sentinel error
		}{
			{name: "missing optional interface", router: listenerAddressTestRouter{}},
			{
				name: "unknown listener",
				router: listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
					return "", fmt.Errorf("unknown: %w", speedhttp.ErrUnknownListener)
				}},
				sentinel: speedhttp.ErrUnknownListener,
			},
			{
				name: "not accepting",
				router: listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
					return "", fmt.Errorf("not bound: %w", speedhttp.ErrNotAccepting)
				}},
				sentinel: speedhttp.ErrNotAccepting,
			},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				recorder := &startTestRecorder{}
				modules := func(Config) []core.Module {
					return []core.Module{newStartTestModule(startTestModuleSpec{
						name:     "start-listener-address-fail",
						instance: &struct{}{},
						recorder: recorder,
						cb: startTestCallbacks{
							start: func(context.Context, *core.Registry, any) error {
								_, err := listenerAddress(tc.router)
								return err
							},
							stop: startTestNoopStage,
						},
					})}
				}
				_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
				startTestExpectStartError(t, err, StartModule)
				if tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
					t.Errorf("Start error %v does not wrap %v", err, tc.sentinel)
				}
				if tc.sentinel == nil && !strings.Contains(err.Error(), "does not report listener addresses") {
					t.Errorf("Start error %v does not explain the missing ListenerAddresses interface", err)
				}
				got := recorder.snapshot()
				for _, want := range []string{"start start-listener-address-fail", "stop start-listener-address-fail"} {
					if !slices.Contains(got, want) {
						t.Errorf("events after listener address failure %v do not contain %q", got, want)
					}
				}
				startTestAssertLockFree(t, dir)
			})
		}
	})

	t.Run("declared migrations invalid", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bad := fstest.MapFS{
			"sqlite/README.txt": &fstest.MapFile{Data: []byte("not a migration")},
		}
		newCalled := false
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:      "start-bad-migrations",
				resources: []any{speeddb.Migrations{FS: bad}},
				cb: startTestCallbacks{newFn: func(context.Context, *core.Registry) (any, error) {
					newCalled = true
					return &struct{}{}, nil
				}},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartModule)
		if newCalled {
			t.Error("module New still ran after declaredMigrations failed")
		}
		for _, want := range []string{"start-bad-migrations", "README.txt"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("module Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})
}

func startTestQueryInt(t *testing.T, path, query string, args ...any) int {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, readOnlyDatabaseDSN(path))
	defer dbCheckTestClose(t, pool)
	var value int
	if err := handle.Raw(query, args...).Scan(&value).Error; err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

// TestStartMigrationResume checks that a failed migration keeps completed
// migrations and resumes from the failed file on restart.
func TestStartMigrationResume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := pathsOf(dir).Database
	firstMigrations := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE a_items (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO a_items (note) VALUES ('first');",
		)},
	}
	secondMigrations := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE b_items (id INTEGER PRIMARY KEY); INSERT INTO missing_table (id) VALUES (1);",
		)},
	}
	modules := func(Config) []core.Module {
		a := newStartTestModule(startTestModuleSpec{
			name:      "start-mig-a",
			requires:  []core.Requirement{{Token: (*speeddb.Database)(nil)}},
			provides:  []core.Provision{{Token: (*startTestTokenA)(nil)}},
			resources: []any{speeddb.Migrations{FS: firstMigrations}},
			instance:  &startTestChainInstance{},
		})
		b := newStartTestModule(startTestModuleSpec{
			name: "start-mig-b",
			requires: []core.Requirement{
				{Token: (*speeddb.Database)(nil)},
				{Token: (*startTestTokenA)(nil)},
			},
			resources: []any{speeddb.Migrations{FS: secondMigrations}},
			instance:  &startTestChainInstance{},
		})
		return []core.Module{a, b}
	}

	_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	startErr := startTestExpectStartError(t, err, StartMigration)
	for _, want := range []string{"start-mig-b", "0001_init.sql"} {
		if !strings.Contains(startErr.Detail, want) {
			t.Errorf("migration Detail %q does not contain %q", startErr.Detail, want)
		}
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM a_items"); got != 1 {
		t.Errorf("a_items row count = %d, want 1", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "start-mig-a", "0001_init.sql"); got != 1 {
		t.Errorf("start-mig-a migration records = %d, want 1", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "start-mig-b", "0001_init.sql"); got != 0 {
		t.Errorf("start-mig-b migration records = %d; failed file should leave no record", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'b_items'"); got != 0 {
		t.Errorf("b_items table exists after failure, count = %d", got)
	}

	secondMigrations["sqlite/0001_init.sql"] = &fstest.MapFile{Data: []byte(
		"CREATE TABLE b_items (id INTEGER PRIMARY KEY); INSERT INTO b_items (id) VALUES (7);",
	)}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM a_items"); got != 1 {
		t.Errorf("a_items row count after restart = %d, want 1", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM b_items WHERE id = 7"); got != 1 {
		t.Errorf("b_items rows with id=7 after restart = %d, want 1", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "start-mig-a", "0001_init.sql"); got != 1 {
		t.Errorf("start-mig-a migration records after restart = %d, want 1", got)
	}
	if got := startTestQueryInt(t, path, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "start-mig-b", "0001_init.sql"); got != 1 {
		t.Errorf("start-mig-b migration records after restart = %d, want 1", got)
	}
}

// TestStartPartialAndEmptyModules checks that empty and partial module lists
// start, and a shorter list after a full start is refused.
func TestStartPartialAndEmptyModules(t *testing.T) {
	t.Parallel()

	t.Run("no modules callback", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		startTestAssertHealthy(t, client, inst)
	})

	t.Run("empty module list", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{}
		}))
		startTestAssertHealthy(t, client, inst)
	})

	t.Run("partial module list", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		recorder := &startTestRecorder{}
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-partial",
				instance: &struct{}{},
				recorder: recorder,
				cb:       startTestRecordingCallbacks(recorder),
			})}
		}
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startTestAssertHealthy(t, client, inst)
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		want := []string{"new start-partial", "init start-partial", "start start-partial", "stop start-partial", "close start-partial"}
		if got := recorder.snapshot(); !slices.Equal(got, want) {
			t.Errorf("event order = %v, want %v", got, want)
		}
	})

	t.Run("shorter module list after full start", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		migrations := fstest.MapFS{
			"sqlite/0001_keep.sql": &fstest.MapFile{Data: []byte("CREATE TABLE kept (id INTEGER PRIMARY KEY);")},
		}
		full := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:      "start-shorter",
				resources: []any{speeddb.Migrations{FS: migrations}},
				instance:  &struct{}{},
			})}
		}
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), full))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return nil
		}))
		startErr := startTestExpectStartError(t, err, StartUnknownMigration)
		for _, want := range []string{"start-shorter", "0001_keep.sql"} {
			if !strings.Contains(startErr.Detail, want) {
				t.Errorf("unknown-migration Detail %q does not contain %q", startErr.Detail, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})
}

type startTestIdler struct {
	idle atomic.Bool
}

func (i *startTestIdler) Idle() bool { return i.idle.Load() }

// TestStartIdle checks that Idle reports true only when every module with an
// idler is idle.
func TestStartIdle(t *testing.T) {
	t.Parallel()

	t.Run("no background modules", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		if !inst.Idle() {
			t.Error("Idle() is false when there are no background modules")
		}
	})

	t.Run("one busy module", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		first := &startTestIdler{}
		first.idle.Store(true)
		second := &startTestIdler{}
		second.idle.Store(true)
		modules := func(Config) []core.Module {
			return []core.Module{
				newStartTestModule(startTestModuleSpec{
					name:     "start-idle-a",
					provides: []core.Provision{{Token: (*worker.Idler)(nil)}},
					instance: first,
				}),
				newStartTestModule(startTestModuleSpec{
					name:     "start-idle-b",
					provides: []core.Provision{{Token: (*worker.Idler)(nil)}},
					instance: second,
				}),
			}
		}
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		if !inst.Idle() {
			t.Error("Idle() is false when both modules are idle")
		}
		first.idle.Store(false)
		if inst.Idle() {
			t.Error("Idle() is true when one module is not idle")
		}
		second.idle.Store(false)
		if inst.Idle() {
			t.Error("Idle() is true when both modules are not idle")
		}
		first.idle.Store(true)
		if inst.Idle() {
			t.Error("Idle() is true while one module is not idle")
		}
		second.idle.Store(true)
		if !inst.Idle() {
			t.Error("Idle() is false when both modules are idle again")
		}
	})
}

// TestStartContextCancel checks that cancelling the startup context rolls back,
// an already cancelled context fails, and cancelling after startup has no effect.
func TestStartContextCancel(t *testing.T) {
	t.Parallel()

	t.Run("during startup", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		blockEntered := make(chan struct{})
		recorder := &startTestRecorder{}
		modules := func(Config) []core.Module {
			a := newStartTestModule(startTestModuleSpec{
				name:     "start-cancel-a",
				provides: []core.Provision{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb:       startTestRecordingCallbacks(recorder),
			})
			b := newStartTestModule(startTestModuleSpec{
				name:     "start-cancel-b",
				requires: []core.Requirement{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb: startTestCallbacks{
					init: startTestNoopStage,
					start: func(ctx context.Context, _ *core.Registry, _ any) error {
						close(blockEntered)
						<-ctx.Done()
						return ctx.Err()
					},
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})
			return []core.Module{a, b}
		}
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		var diagnostics bytes.Buffer
		go func() {
			o := startTestOptions(dir, startTestConfig(dir), modules)
			o.ConfigDiagnostics = &diagnostics
			_, err := Start(ctx, o)
			result <- err
		}()
		startTestWait(t, blockEntered, "blocking module Start begins")
		cancel()
		err := startTestWait(t, result, "Start returns after cancellation during startup")
		startTestLogDiagnostics(t, &diagnostics)
		if err == nil {
			t.Fatal("Start returned successfully after cancellation during startup")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Start error %v is not classified by errors.Is as context.Canceled", err)
		}
		var startErr *StartError
		if !errors.As(err, &startErr) || startErr.Detail == "" {
			t.Errorf("Start error = %#v, want *StartError with an explanation", err)
		}
		got := recorder.snapshot()
		for _, want := range []string{
			"start start-cancel-a", "start start-cancel-b",
			"stop start-cancel-b", "stop start-cancel-a",
		} {
			if !slices.Contains(got, want) {
				t.Errorf("events after cancellation during startup %v do not contain %q", got, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("already canceled", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := startTestTry(t, ctx, startTestOptions(dir, startTestConfig(dir), nil))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Start error = %v, want context.Canceled", err)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("after startup", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		state := &startTestContextState{}
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-cancel-after",
				instance: state,
				cb: startTestCallbacks{
					start: func(ctx context.Context, _ *core.Registry, instance any) error {
						instance.(*startTestContextState).set(ctx)
						return nil
					},
				},
			})}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		inst := startTestStart(t, ctx, startTestOptions(dir, startTestConfig(dir), modules))
		cancel()
		if err := state.err(); err != nil {
			t.Fatalf("canceling the ctx passed to Start after startup canceled the module context: %v", err)
		}
		startTestAssertHealthy(t, client, inst)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// TestStartTwoInstancesAndRestart checks that two instances run independently
// and a restart keeps stored content while the old address is closed.
func TestStartTwoInstancesAndRestart(t *testing.T) {
	t.Parallel()

	t.Run("two instances", func(t *testing.T) {
		t.Parallel()
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		idModule := func(id string) func(Config) []core.Module {
			return func(Config) []core.Module {
				return []core.Module{startTestRouteModule("start-two-id-"+id, func(api speedhttp.Endpoint) {
					api.Route(http.MethodGet, "/api/test/id", func(c *gin.Context) {
						c.String(http.StatusOK, id)
					})
				})}
			}
		}
		type result struct {
			inst *Instance
			err  error
		}
		ch1 := make(chan result, 1)
		ch2 := make(chan result, 1)
		var diagnostics1, diagnostics2 bytes.Buffer
		go func() {
			o := startTestOptions(dir1, startTestConfig(dir1), idModule("one"))
			o.ConfigDiagnostics = &diagnostics1
			inst, err := Start(context.Background(), o)
			ch1 <- result{inst: inst, err: err}
		}()
		go func() {
			o := startTestOptions(dir2, startTestConfig(dir2), idModule("two"))
			o.ConfigDiagnostics = &diagnostics2
			inst, err := Start(context.Background(), o)
			ch2 <- result{inst: inst, err: err}
		}()
		r1 := startTestWait(t, ch1, "first instance starts")
		startTestLogDiagnostics(t, &diagnostics1)
		r2 := startTestWait(t, ch2, "second instance starts")
		startTestLogDiagnostics(t, &diagnostics2)
		if r1.err != nil || r2.err != nil {
			t.Fatalf("Start: one=%v two=%v", r1.err, r2.err)
		}
		t.Cleanup(func() { startTestCleanupStop(t, r1.inst) })
		t.Cleanup(func() { startTestCleanupStop(t, r2.inst) })
		if r1.inst.Addr() == r2.inst.Addr() {
			t.Fatalf("two instances used the same address %q", r1.inst.Addr())
		}
		if info := startTestReadLock(t, dir1); info.Address != r1.inst.Addr() {
			t.Errorf("first lock file address = %q, want %q", info.Address, r1.inst.Addr())
		}
		if info := startTestReadLock(t, dir2); info.Address != r2.inst.Addr() {
			t.Errorf("second lock file address = %q, want %q", info.Address, r2.inst.Addr())
		}
		client := startTestHTTPClient(t)
		var wg sync.WaitGroup
		errs := make(chan error, 32)
		for range 8 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				res := startTestDo(client, http.MethodGet, "http://"+r1.inst.Addr()+"/api/test/id", nil)
				if res.err != nil {
					errs <- fmt.Errorf("one: status=%d body=%q: %w", res.status, res.body, res.err)
				} else if res.status != http.StatusOK || res.body != "one" {
					errs <- fmt.Errorf("one: status=%d body=%q", res.status, res.body)
				}
			}()
			go func() {
				defer wg.Done()
				res := startTestDo(client, http.MethodGet, "http://"+r2.inst.Addr()+"/api/test/id", nil)
				if res.err != nil {
					errs <- fmt.Errorf("two: status=%d body=%q: %w", res.status, res.body, res.err)
				} else if res.status != http.StatusOK || res.body != "two" {
					errs <- fmt.Errorf("two: status=%d body=%q", res.status, res.body)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		stop1 := make(chan error, 1)
		stop2 := make(chan error, 1)
		go func() { stop1 <- r1.inst.Stop(context.Background()) }()
		go func() { stop2 <- r2.inst.Stop(context.Background()) }()
		if err := startTestWait(t, stop1, "first instance stops"); err != nil {
			t.Errorf("Stop one: %v", err)
		}
		if err := startTestWait(t, stop2, "second instance stops"); err != nil {
			t.Errorf("Stop two: %v", err)
		}
		startTestAssertLockFree(t, dir1)
		startTestAssertLockFree(t, dir2)
	})

	t.Run("restart keeps content", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		client := startTestHTTPClient(t)
		migrations := fstest.MapFS{
			"sqlite/0001_content.sql": &fstest.MapFile{Data: []byte("CREATE TABLE content (id INTEGER PRIMARY KEY, value TEXT);")},
		}
		modules := func(Config) []core.Module {
			return []core.Module{startTestRetentionModule(migrations)}
		}
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		res := startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/content", nil)
		if res.err != nil || res.status != http.StatusOK || res.body != "kept" {
			t.Fatalf("first content response = %d %q %v", res.status, res.body, res.err)
		}
		oldAddr := inst.Addr()
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if conn, err := net.DialTimeout("tcp", oldAddr, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			t.Fatalf("old address %s still accepts connections after stop", oldAddr)
		}
		startTestAssertLockFree(t, dir)

		restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		res = startTestDo(client, http.MethodGet, "http://"+restarted.Addr()+"/api/test/content", nil)
		if res.err != nil || res.status != http.StatusOK || res.body != "kept" {
			t.Fatalf("restarted content response = %d %q %v", res.status, res.body, res.err)
		}
	})
}

func startTestRetentionModule(migrations fstest.MapFS) core.Module {
	return core.Module{
		Name: "start-retention",
		Requires: []core.Requirement{
			{Token: (*speeddb.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
		},
		Resources: []any{speeddb.Migrations{FS: migrations}},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[speeddb.Database](reg)
			if err != nil {
				return nil, err
			}
			return &startTestRetention{database: database}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			retention := instance.(*startTestRetention)
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			api, err := router.Endpoint(endpointAPIName)
			if err != nil {
				return err
			}
			api.Route(http.MethodGet, "/api/test/content", func(c *gin.Context) {
				var value string
				if err := retention.database.DB().Raw("SELECT value FROM content WHERE id = 1").Scan(&value).Error; err != nil {
					c.AbortWithStatus(http.StatusInternalServerError)
					return
				}
				c.String(http.StatusOK, value)
			})
			return nil
		},
		Start: func(ctx context.Context, _ *core.Registry, instance any) error {
			return instance.(*startTestRetention).database.DB().WithContext(ctx).
				Exec("INSERT OR IGNORE INTO content (id, value) VALUES (1, 'kept')").Error
		},
	}
}

type startTestRetention struct {
	database speeddb.Database
}

// TestStartEnvironmentIgnored checks that LOG_LEVEL, HTTP_LISTENERS,
// DB_SQLITE_DSN and DEVFLOW_SESSION do not change startup.
func TestStartEnvironmentIgnored(t *testing.T) {
	dir := t.TempDir()
	otherDir := t.TempDir()
	otherDB := filepath.Join(otherDir, "other.db")
	t.Setenv("LOG_LEVEL", "definitely-not-a-level")
	t.Setenv("HTTP_LISTENERS", `{"main":{"address":"127.0.0.1:1","write-timeout":"0s","drain-timeout":"1s"}}`)
	t.Setenv("DB_SQLITE_DSN", dbtx.DSN(otherDB))
	t.Setenv("DEVFLOW_SESSION", "env-session-value")

	client := startTestHTTPClient(t)
	cfg := startTestConfig(dir)
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, nil))
	startTestAssertHealthy(t, client, inst)
	if inst.Addr() == "127.0.0.1:1" {
		t.Fatalf("Addr() = %q, listening address was affected by HTTP_LISTENERS", inst.Addr())
	}
	_, port, err := net.SplitHostPort(inst.Addr())
	if err != nil || port == "" || port == "0" {
		t.Fatalf("Addr() = %q, did not use configured port 0 to allocate an actual address", inst.Addr())
	}
	if _, err := os.Stat(pathsOf(dir).Database); err != nil {
		t.Errorf("database file is missing from configured data directory: %v", err)
	}
	if _, err := os.Stat(otherDB); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file pointed to by DB_SQLITE_DSN exists or stat failed: %v", err)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	foundListening := false
	for _, record := range startTestLogRecords(t, dir) {
		message, _ := record["msg"].(string)
		if message != "an HTTP listener is listening" {
			continue
		}
		listener, _ := record["listener"].(string)
		address, _ := record["address"].(string)
		configured, _ := record["configured"].(string)
		tls, _ := record["tls"].(bool)
		endpoints, _ := record["endpoints"].([]any)
		names := make([]string, 0, len(endpoints))
		for _, endpoint := range endpoints {
			name, _ := endpoint.(string)
			names = append(names, name)
		}
		if listener == mainListenerName && address == inst.Addr() && configured == cfg.Address &&
			!tls && slices.Equal(names, []string{endpointAPIName, endpointDashboardName, endpointOpsName, endpointOtelName}) {
			foundListening = true
			break
		}
	}
	if !foundListening {
		t.Errorf("log has no listening record for the configured file: %+v", startTestLogRecords(t, dir))
	}
}

const startTestPanicIterations = 40

// TestStartModuleStartPanicReportsPanicAndExitsNonZero checks that speed core
// recovers a panic in a module's Start, rolls the module back, reports a startup
// error with its stack, exits 1, and frees the lock.
func TestStartModuleStartPanicReportsPanicAndExitsNonZero(t *testing.T) {
	t.Parallel()
	for iteration := 1; iteration <= startTestPanicIterations; iteration++ {
		dir := t.TempDir()
		stderr := &bytes.Buffer{}
		recorder := &startTestRecorder{}
		o := startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-panic-module",
				instance: &struct{}{},
				recorder: recorder,
				cb: startTestCallbacks{
					start: func(context.Context, *core.Registry, any) error {
						panic("module Start panic")
					},
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})}
		})
		o.Stderr = stderr
		code := serveUntilStopped(o, make(chan os.Signal), func(int) {})
		if code != 1 {
			t.Fatalf("run %d exit code = %d, want 1; stderr = %q", iteration, code, stderr.String())
		}
		text := stderr.String()
		for _, want := range []string{"failed to start modules", "panic", "module Start panic", "start_test.go"} {
			if !strings.Contains(text, want) {
				t.Fatalf("run %d stderr = %q, does not contain %q", iteration, text, want)
			}
		}
		events := recorder.snapshot()
		for _, want := range []string{"stop start-panic-module", "close start-panic-module"} {
			if !slices.Contains(events, want) {
				t.Fatalf("run %d rollback events = %v, does not contain %q", iteration, events, want)
			}
		}
		startTestAssertLockFree(t, dir)
	}
}

// TestStartModuleStopPanicReportsPanicAndExitsNonZero checks that speed core
// recovers a panic in a module's Stop, reports a stop error with its stack,
// exits 1, and frees the lock.
func TestStartModuleStopPanicReportsPanicAndExitsNonZero(t *testing.T) {
	t.Parallel()
	for iteration := 1; iteration <= startTestPanicIterations; iteration++ {
		dir := t.TempDir()
		stderr := &bytes.Buffer{}
		o := startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "stop-panic-module",
				instance: &struct{}{},
				cb: startTestCallbacks{
					start: startTestNoopStage,
					stop: func(context.Context, *core.Registry, any) error {
						panic("module Stop panic")
					},
				},
			})}
		})
		o.Stderr = stderr
		inst, err := startTestTry(t, context.Background(), o)
		if err != nil {
			t.Fatalf("run %d Start: %v", iteration, err)
		}
		signals := make(chan os.Signal, 1)
		signals <- syscall.SIGTERM
		code := runUntilStopped(signalsReturningStart(inst), o, signals, func(int) {})
		if code != 1 {
			t.Fatalf("run %d exit code = %d, want 1; stderr = %q", iteration, code, stderr.String())
		}
		text := stderr.String()
		for _, want := range []string{"failed to stop the service", "panic", "module Stop panic", "start_test.go"} {
			if !strings.Contains(text, want) {
				t.Fatalf("run %d stderr = %q, does not contain %q", iteration, text, want)
			}
		}
		startTestAssertLockFree(t, dir)
	}
}

// TestStartBackupAndFingerprint checks migration safety backups, fingerprint
// writing, and the failure classifications around them.
func TestStartBackupAndFingerprint(t *testing.T) {
	const emptyDigest = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	fixedBackupName := "state-20261217T100000Z.db"
	migrationModule := func(name string, migrations fstest.MapFS, recorder *startTestRecorder) func(Config) []core.Module {
		return func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:      name,
				requires:  []core.Requirement{{Token: (*speeddb.Database)(nil)}},
				resources: []any{speeddb.Migrations{FS: migrations}},
				instance:  &startTestChainInstance{},
				recorder:  recorder,
				cb: startTestCallbacks{
					start: startTestNoopStage,
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})}
		}
	}

	t.Run("fresh database skips backup and writes empty fingerprint", func(t *testing.T) {
		dir := t.TempDir()
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		paths := pathsOf(dir)
		if _, err := os.Stat(paths.Backups); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("fresh database startup created backup directory: %v", err)
		}
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, emptyDigest+"\n")
	})

	t.Run("zero byte database skips backup", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		if err := os.WriteFile(paths.Database, nil, 0o600); err != nil {
			t.Fatalf("write empty state.db: %v", err)
		}
		if err := writeFingerprint(paths.Fingerprint, "sha256:stale"); err != nil {
			t.Fatalf("write stale fingerprint: %v", err)
		}
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if _, err := os.Stat(paths.Backups); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("zero-byte database startup created backup directory: %v", err)
		}
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, emptyDigest+"\n")
	})

	t.Run("existing database backs up when fingerprint missing", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 3)
		migrations := fstest.MapFS{
			"sqlite/0001_extra.sql": &fstest.MapFile{Data: []byte("CREATE TABLE extra (id INTEGER PRIMARY KEY);")},
		}
		modules := migrationModule("start-backup-ok", migrations, nil)
		cfg := startTestConfig(dir)
		cfg.BackupKeep = 5
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, modules))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		backupPath := filepath.Join(paths.Backups, fixedBackupName)
		dataDirTestCheckDir(t, paths.Backups, 0o700)
		info, err := os.Stat(backupPath)
		if err != nil {
			t.Fatalf("stat backup: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("backup permissions = %04o, want 0600", info.Mode().Perm())
		}
		if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM notes"); got != 3 {
			t.Errorf("backup notes count = %d, want 3", got)
		}
		if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'extra'"); got != 0 {
			t.Errorf("backup extra table count = %d, want 0 before migration", got)
		}
		fingerprint, err := computeFingerprintModules(modules(startTestConfig(dir)))
		if err != nil {
			t.Fatalf("computeFingerprintModules: %v", err)
		}
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, fingerprint+"\n")
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'extra'"); got != 1 {
			t.Errorf("extra table count after startup = %d, want 1", got)
		}
		if entries, err := os.ReadDir(paths.Backups); err != nil {
			t.Fatalf("reading backups: %v", err)
		} else if len(entries) != 1 || entries[0].Name() != fixedBackupName {
			t.Errorf("backup entries = %v, want only %s", entries, fixedBackupName)
		}
	})

	t.Run("existing same-second snapshot uses next second", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 4)
		if err := os.MkdirAll(paths.Backups, 0o700); err != nil {
			t.Fatalf("creating backup directory: %v", err)
		}
		existingPath := filepath.Join(paths.Backups, fixedBackupName)
		backupTestSeed(t, existingPath)
		if err := os.Chmod(existingPath, 0o600); err != nil {
			t.Fatalf("chmod existing backup: %v", err)
		}
		existingBefore := backupTestReadFile(t, existingPath)
		migrations := fstest.MapFS{
			"sqlite/0001_extra.sql": &fstest.MapFile{Data: []byte("CREATE TABLE extra (id INTEGER PRIMARY KEY);")},
		}
		modules := migrationModule("start-backup-next-second", migrations, nil)
		cfg := startTestConfig(dir)
		cfg.BackupKeep = 5
		inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, modules))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		nextName := "state-20261217T100001Z.db"
		nextPath := filepath.Join(paths.Backups, nextName)
		if got := startTestQueryInt(t, nextPath, "SELECT count(*) FROM notes"); got != 4 {
			t.Errorf("next-second backup notes count = %d, want 4", got)
		}
		if got := startTestQueryInt(t, nextPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'extra'"); got != 0 {
			t.Errorf("next-second backup extra table count = %d, want 0 before migration", got)
		}
		if after := backupTestReadFile(t, existingPath); !slices.Equal(after, existingBefore) {
			t.Error("existing same-second snapshot was modified")
		}
		names := migrateTestBackupNames(t, paths.Backups)
		if !slices.Equal(names, []string{fixedBackupName, nextName}) {
			t.Errorf("backup entries = %v, want [%s %s]", names, fixedBackupName, nextName)
		}
		fingerprint, err := computeFingerprintModules(modules(startTestConfig(dir)))
		if err != nil {
			t.Fatalf("computeFingerprintModules: %v", err)
		}
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, fingerprint+"\n")
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'extra'"); got != 1 {
			t.Errorf("extra table count after startup = %d, want 1", got)
		}
	})

	t.Run("existing database skips backup when fingerprint matches", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		migrations := fstest.MapFS{
			"sqlite/0001_extra.sql": &fstest.MapFile{Data: []byte("CREATE TABLE extra (id INTEGER PRIMARY KEY);")},
		}
		modules := migrationModule("start-backup-match", migrations, nil)
		first := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := first.Stop(stopCtx); err != nil {
			t.Fatalf("first Stop: %v", err)
		}
		second := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		if err := second.Stop(stopCtx); err != nil {
			t.Fatalf("second Stop: %v", err)
		}
		if _, err := os.Stat(paths.Backups); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("matching fingerprint created backup directory: %v", err)
		}
	})

	t.Run("migration failure includes backup and preserves fingerprint", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 2)
		if err := writeFingerprint(paths.Fingerprint, "sha256:stale"); err != nil {
			t.Fatalf("write stale fingerprint: %v", err)
		}
		broken := fstest.MapFS{
			"sqlite/0001_bad.sql": &fstest.MapFile{Data: []byte("INSERT INTO no_such_table (id) VALUES (1);")},
		}
		modules := migrationModule("start-backup-migrate-fail", broken, nil)
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartMigration)
		if !errors.Is(err, speeddb.ErrMigrationFailed) {
			t.Errorf("Start error %v is not classified by errors.Is as db.ErrMigrationFailed", err)
		}
		backupPath := filepath.Join(paths.Backups, fixedBackupName)
		if !strings.Contains(startErr.Detail, backupPath) {
			t.Errorf("migration failure detail %q does not include backup path %q", startErr.Detail, backupPath)
		}
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, "sha256:stale\n")
		if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM notes"); got != 2 {
			t.Errorf("original database notes count = %d, want 2", got)
		}
		if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM notes"); got != 2 {
			t.Errorf("backup notes count = %d, want 2", got)
		}
		if entries, readErr := os.ReadDir(paths.Backups); readErr != nil {
			t.Fatalf("reading backups: %v", readErr)
		} else if len(entries) != 1 || entries[0].Name() != fixedBackupName {
			t.Errorf("backup entries = %v, want only %s", entries, fixedBackupName)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("backup failure blocks startup", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		dbCheckTestCreateDB(t, paths.Database, false, nil, 1)
		if err := writeFingerprint(paths.Fingerprint, "sha256:stale"); err != nil {
			t.Fatalf("write stale fingerprint: %v", err)
		}
		if err := os.MkdirAll(paths.Backups, 0o700); err != nil {
			t.Fatalf("create backups dir: %v", err)
		}
		existingPath := filepath.Join(paths.Backups, fixedBackupName)
		dataDirTestWriteFile(t, existingPath, 0o600, "existing snapshot")
		newCalled := false
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name: "start-backup-blocked",
				cb: startTestCallbacks{newFn: func(context.Context, *core.Registry) (any, error) {
					newCalled = true
					return &struct{}{}, nil
				}},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartBackup)
		if newCalled {
			t.Error("module New still ran after backup failed")
		}
		if !strings.Contains(startErr.Detail, existingPath) {
			t.Errorf("backup failure detail %q does not name existing backup %q", startErr.Detail, existingPath)
		}
		dataDirTestCheckFile(t, existingPath, 0o600, "existing snapshot")
		dataDirTestCheckFile(t, paths.Fingerprint, 0o600, "sha256:stale\n")
		if entries, readErr := os.ReadDir(paths.Backups); readErr != nil {
			t.Fatalf("reading backups: %v", readErr)
		} else if len(entries) != 1 || entries[0].Name() != fixedBackupName {
			t.Errorf("backup entries = %v, want only existing %s", entries, fixedBackupName)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("fingerprint write failure stops startup", func(t *testing.T) {
		dir := t.TempDir()
		paths := pathsOf(dir)
		writeErr := errors.New("fingerprint write failed")
		original := startWriteFingerprint
		t.Cleanup(func() { startWriteFingerprint = original })
		startWriteFingerprint = func(string, string) error { return writeErr }
		recorder := &startTestRecorder{}
		modules := func(Config) []core.Module {
			return []core.Module{newStartTestModule(startTestModuleSpec{
				name:     "start-fingerprint-fail",
				instance: &struct{}{},
				recorder: recorder,
				cb: startTestCallbacks{
					start: startTestNoopStage,
					stop:  startTestNoopStage,
					close: startTestNoopStage,
				},
			})}
		}
		_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
		startErr := startTestExpectStartError(t, err, StartDataDir)
		if !errors.Is(err, writeErr) {
			t.Errorf("Start error %v does not carry fingerprint write error", err)
		}
		if !strings.Contains(startErr.Detail, paths.Fingerprint) || !strings.Contains(startErr.Detail, writeErr.Error()) {
			t.Errorf("fingerprint failure detail %q does not explain write failure", startErr.Detail)
		}
		if _, statErr := os.Stat(paths.Fingerprint); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("fingerprint file exists after write failure: %v", statErr)
		}
		got := recorder.snapshot()
		for _, want := range []string{"start start-fingerprint-fail", "stop start-fingerprint-fail"} {
			if !slices.Contains(got, want) {
				t.Errorf("events after fingerprint failure = %v, do not contain %q", got, want)
			}
		}
		startTestAssertLockFree(t, dir)
	})
}

// TestStartAndMigrateShareFingerprint checks serve and offline migrate share
// the data directory lock, migration records, and schema fingerprint.
func TestStartAndMigrateShareFingerprint(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE shared_items (id INTEGER PRIMARY KEY); INSERT INTO shared_items (id) VALUES (1);",
		)},
	}
	modules := func(Config) []core.Module {
		return migrateTestModules("shared-migrate", files, nil)
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg.Address = "127.0.0.1:0"
	inst := startTestStart(t, context.Background(), StartOptions{
		DataDir: dataDir,
		Load:    func() (Config, error) { return cfg, nil },
		Clock:   testclock.New(startTestFixedTime),
		Modules: modules,
		Stderr:  io.Discard,
	})
	paths := pathsOf(dataDir)
	wantFingerprint := migrateTestFingerprint(t, migrateTestModules("shared-migrate", files, nil))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")

	migrateTestOverrideModules(t, migrateTestModulesFunc("shared-migrate", files, nil))
	if code, stderr := migrateTestRun(t, configPath); code != cliExitRuntime || !strings.Contains(stderr, "devflow.lock") {
		t.Errorf("migrate while serve running = exit %d, stderr %q; want locked runtime failure", code, stderr)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	startTestAssertLockFree(t, dataDir)

	if code, stderr := migrateTestRun(t, configPath); code != cliExitSuccess || stderr != "" {
		t.Fatalf("migrate after serve stop = exit %d, stderr %q; want success", code, stderr)
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("matching fingerprint after serve created backups %v", backups)
	}
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM shared_items WHERE id = 1"); got != 1 {
		t.Errorf("shared_items rows = %d, want 1", got)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestConfigDiagnostics checks that Start writes the configuration diagnostics
// of the three sensitive SQLite items to StartOptions.ConfigDiagnostics before
// it returns.
func TestConfigDiagnostics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var diagnostics bytes.Buffer
	o := startTestOptions(dir, startTestConfig(dir), nil)
	o.ConfigDiagnostics = &diagnostics
	startTestStart(t, context.Background(), o)
	lines := strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("diagnostics have %d lines, want 3:\n%s", len(lines), diagnostics.String())
	}
	for _, path := range []string{"db.sqlite.dsn", "db.sqlite.encryption-key", "db.sqlite.encryption-retired-keys"} {
		count := 0
		for _, line := range lines {
			if strings.HasPrefix(line, "config: sensitive item") && strings.Contains(line, `"`+path+`"`) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("diagnostics have %d lines for %s, want 1:\n%s", count, path, diagnostics.String())
		}
	}
}
