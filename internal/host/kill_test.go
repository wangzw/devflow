package host

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
)

type killTestLifecycleModule struct {
	pool       *sql.DB
	stopCalls  atomic.Int32
	closeCalls atomic.Int32
}

// TestKillSkipsModuleLifecycleAndCancelsBackground checks that Kill does not
// run business module Stop or Close callbacks while their background work ends
// through context cancellation and old database handles cannot write.
func TestKillSkipsModuleLifecycleAndCancelsBackground(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	backgroundStarted := make(chan struct{})
	backgroundStopped := make(chan struct{})
	var module *killTestLifecycleModule
	modules := func(Config) []core.Module {
		module = &killTestLifecycleModule{}
		return []core.Module{{
			Name:     "kill-lifecycle",
			Requires: []core.Requirement{{Token: (*speeddb.Database)(nil)}},
			New: func(_ context.Context, reg *core.Registry) (any, error) {
				database, err := core.Resolve[speeddb.Database](reg)
				if err != nil {
					return nil, err
				}
				pool, err := database.DB().DB()
				if err != nil {
					return nil, err
				}
				module.pool = pool
				return module, nil
			},
			Start: func(ctx context.Context, _ *core.Registry, _ any) error {
				go func() {
					bgCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					close(backgroundStarted)
					<-bgCtx.Done()
					close(backgroundStopped)
				}()
				return nil
			},
			Stop: func(context.Context, *core.Registry, any) error {
				module.stopCalls.Add(1)
				return nil
			},
			Close: func(context.Context, *core.Registry, any) error {
				module.closeCalls.Add(1)
				return nil
			},
		}}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	startTestWait(t, backgroundStarted, "background goroutine starts")

	inst.Kill()
	startTestWait(t, backgroundStopped, "background goroutine ends when ctx is canceled")
	if got := module.stopCalls.Load(); got != 0 {
		t.Errorf("Kill ran module Stop %d times", got)
	}
	if got := module.closeCalls.Load(); got != 0 {
		t.Errorf("Kill ran module Close %d times", got)
	}
	if _, err := module.pool.Exec("CREATE TABLE kill_after_kill (id INTEGER)"); err == nil {
		t.Error("database connections of the old instance are still writable after Kill returns")
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after Kill: %v", err)
	}
	if got := module.stopCalls.Load(); got != 0 {
		t.Errorf("Stop after Kill ran module Stop %d times", got)
	}
	if got := module.closeCalls.Load(); got != 0 {
		t.Errorf("Stop after Kill ran module Close %d times", got)
	}
}

// TestKillWaitingRequestReturns checks that a request waiting on the draining
// signal or its request context returns when Kill cuts the listener.
func TestKillWaitingRequestReturns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered := make(chan struct{})
	handlerReturned := make(chan struct{})
	route := startTestRouteModule("kill-wait", func(api speedhttp.Endpoint) {
		api.Route(http.MethodGet, "/api/test/wait", func(c *gin.Context) {
			close(entered)
			select {
			case <-speedhttp.Draining(c.Request.Context()):
				c.String(http.StatusServiceUnavailable, "stopping")
			case <-c.Request.Context().Done():
			}
			close(handlerReturned)
		})
	})
	cfg := startTestConfig(dir)
	cfg.Drain = 30 * time.Second
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, func(Config) []core.Module {
		return []core.Module{route}
	}))
	client := startTestHTTPClient(t)

	resCh := make(chan startTestResponse, 1)
	go func() {
		resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/wait", nil)
	}()
	startTestWait(t, entered, "request enters handler")
	inst.Kill()
	startTestWait(t, handlerReturned, "waiting request handler returns")
	res := startTestWait(t, resCh, "waiting request returns")
	if res.err == nil && (res.status != http.StatusServiceUnavailable || !strings.Contains(res.body, "stopping")) {
		t.Errorf("request got status = %d body %q, want connection dropped or stopping", res.status, res.body)
	}
}

type killTestTransactionModule struct {
	database speeddb.Database
}

// TestKillAbortsWriteTransaction checks that Kill rolls back an uncommitted
// write transaction and that a restart keeps only committed rows.
func TestKillAbortsWriteTransaction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	migrations := fstest.MapFS{
		"sqlite/0001_kill_tx.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE kill_tx (id INTEGER PRIMARY KEY AUTOINCREMENT, value TEXT NOT NULL);",
		)},
	}
	txEntered := make(chan struct{})
	txReturned := make(chan struct{})
	modules := func(Config) []core.Module {
		module := &killTestTransactionModule{}
		return []core.Module{{
			Name: "kill-tx",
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
				module.database = database
				return module, nil
			},
			Init: func(_ context.Context, reg *core.Registry, instance any) error {
				txModule := instance.(*killTestTransactionModule)
				router, err := core.Resolve[speedhttp.Router](reg)
				if err != nil {
					return err
				}
				api, err := router.Endpoint(endpointAPIName)
				if err != nil {
					return err
				}
				api.Route(http.MethodPost, "/api/test/commit", func(c *gin.Context) {
					if err := txModule.database.DB().Exec("INSERT INTO kill_tx (value) VALUES (?)", "committed").Error; err != nil {
						c.AbortWithStatus(http.StatusInternalServerError)
						return
					}
					c.Status(http.StatusNoContent)
				})
				api.Route(http.MethodPost, "/api/test/hold", func(c *gin.Context) {
					tx := txModule.database.DB().Begin()
					if tx.Error != nil {
						c.AbortWithStatus(http.StatusInternalServerError)
						return
					}
					if err := tx.Exec("INSERT INTO kill_tx (value) VALUES (?)", "pending").Error; err != nil {
						_ = tx.Rollback()
						c.AbortWithStatus(http.StatusInternalServerError)
						return
					}
					close(txEntered)
					select {
					case <-speedhttp.Draining(c.Request.Context()):
					case <-c.Request.Context().Done():
					}
					_ = tx.Rollback()
					close(txReturned)
				})
				api.Route(http.MethodGet, "/api/test/counts", func(c *gin.Context) {
					var committed, pending int64
					if err := txModule.database.DB().Raw("SELECT count(*) FROM kill_tx WHERE value = ?", "committed").Scan(&committed).Error; err != nil {
						c.AbortWithStatus(http.StatusInternalServerError)
						return
					}
					if err := txModule.database.DB().Raw("SELECT count(*) FROM kill_tx WHERE value = ?", "pending").Scan(&pending).Error; err != nil {
						c.AbortWithStatus(http.StatusInternalServerError)
						return
					}
					c.String(http.StatusOK, fmt.Sprintf("%d,%d", committed, pending))
				})
				return nil
			},
		}}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	client := startTestHTTPClient(t)

	res := startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/commit", nil)
	if res.err != nil || res.status != http.StatusNoContent {
		t.Fatalf("submit request = %d %q %v", res.status, res.body, res.err)
	}
	holdCh := make(chan startTestResponse, 1)
	go func() {
		holdCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/hold", nil)
	}()
	startTestWait(t, txEntered, "write transaction starts")
	inst.Kill()
	startTestWait(t, txReturned, "write transaction rolls back")
	_ = startTestWait(t, holdCh, "write transaction request returns")

	restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	res = startTestDo(client, http.MethodGet, "http://"+restarted.Addr()+"/api/test/counts", nil)
	if res.err != nil || res.status != http.StatusOK {
		t.Fatalf("query after restart = %d %q %v", res.status, res.body, res.err)
	}
	if res.body != "1,0" {
		t.Errorf("committed and uncommitted row counts after restart = %q, want %q", res.body, "1,0")
	}
}

// TestKillReleasesLockAndListener checks that Kill refuses connections to the
// old address, frees the data directory lock, and allows an immediate restart.
func TestKillReleasesLockAndListener(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	client := startTestHTTPClient(t)
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	oldAddr := inst.Addr()
	startTestAssertHealthy(t, client, inst)

	inst.Kill()
	if conn, err := net.DialTimeout("tcp", oldAddr, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("old address %s still accepts connections after Kill", oldAddr)
	}
	startTestAssertLockFree(t, dir)

	restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	startTestAssertHealthy(t, client, restarted)
}

// TestKillRepeatedAndDriveGoroutine checks that Kill is repeatable, reports a
// finished drive goroutine, and leaves Stop returning nil afterwards.
func TestKillRepeatedAndDriveGoroutine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))

	inst.Kill()
	select {
	case <-inst.driveDone:
	default:
		t.Fatal("the goroutine driving Drive has not ended when Kill returns")
	}
	inst.Kill()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after Kill: %v", err)
	}
	inst.Kill()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after repeated calls: %v", err)
	}
	startTestAssertLockFree(t, dir)
}

// TestKillConcurrentCalls checks that concurrent Kill callers are safe under
// the race detector and leave the lock released.
func TestKillConcurrentCalls(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))

	const callers = 8
	done := make(chan struct{}, callers)
	for range callers {
		go func() {
			inst.Kill()
			done <- struct{}{}
		}()
	}
	for range callers {
		startTestWait(t, done, "concurrent Kill returns")
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after concurrent Kill: %v", err)
	}
	startTestAssertLockFree(t, dir)
}

// TestKillWaitsForStop checks that Kill waits for a Stop already in progress
// and leaves the ordered shutdown's callbacks and result intact.
func TestKillWaitsForStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	var stopCalls, closeCalls atomic.Int32
	modules := func(Config) []core.Module {
		return []core.Module{newStartTestModule(startTestModuleSpec{
			name:     "kill-stop-wait",
			instance: &struct{}{},
			cb: startTestCallbacks{
				start: startTestNoopStage,
				stop: func(context.Context, *core.Registry, any) error {
					stopCalls.Add(1)
					close(stopEntered)
					<-stopRelease
					return nil
				},
				close: func(context.Context, *core.Registry, any) error {
					closeCalls.Add(1)
					return nil
				},
			},
		})}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))

	stopDone := make(chan error, 1)
	go func() { stopDone <- inst.Stop(context.Background()) }()
	startTestWait(t, stopEntered, "ordered stop starts")
	killStarted := make(chan struct{})
	killDone := make(chan struct{})
	go func() {
		close(killStarted)
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, killStarted, "Kill starts")
	select {
	case <-killDone:
		t.Fatal("Kill returned early before ordered stop finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(stopRelease)
	if err := startTestWait(t, stopDone, "Stop returns"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	startTestWait(t, killDone, "Kill returns")
	if got := stopCalls.Load(); got != 1 {
		t.Errorf("module Stop called %d times, want 1", got)
	}
	if got := closeCalls.Load(); got != 1 {
		t.Errorf("module Close called %d times, want 1", got)
	}
	inst.Kill()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after stop: %v", err)
	}
	startTestAssertLockFree(t, dir)
}

// TestKillWaitsForOpenDatabaseConnections checks that Kill waits for a cut
// request's open transaction to release its connection before returning.
func TestKillWaitsForOpenDatabaseConnections(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	txEntered := make(chan struct{})
	requestCanceled := make(chan struct{})
	allowEnd := make(chan struct{})
	var allowOnce sync.Once
	allow := func() { allowOnce.Do(func() { close(allowEnd) }) }
	t.Cleanup(allow)
	handlerDone := make(chan struct{})
	module := startTestHeldRowModule(txEntered, requestCanceled, allowEnd, handlerDone)
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
		return []core.Module{module}
	}))
	client := startTestHTTPClient(t)
	resCh := make(chan startTestResponse, 1)
	go func() {
		resCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/held", nil)
	}()
	startTestWait(t, txEntered, "write transaction starts")

	killDone := make(chan struct{})
	go func() {
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, requestCanceled, "cut request context is canceled")
	early := false
	select {
	case <-killDone:
		early = true
		t.Errorf("Kill returned while the write transaction still held the connection: OpenConnections=%d", inst.openConnections())
	case <-time.After(500 * time.Millisecond):
	}
	allow()
	if !early {
		startTestWait(t, killDone, "Kill returns")
		if got := inst.openConnections(); got != 0 {
			t.Errorf("OpenConnections after Kill returns = %d, want 0", got)
		}
		startTestAssertLockFree(t, dir)
	}
	startTestWait(t, handlerDone, "handler returns")
	_ = startTestWait(t, resCh, "cut request returns")
}

// TestKillConnectionWaitLimitReports checks that Kill reports a connection
// wait that reaches its value, releases the lock, and uses the supplied limit.
func TestKillConnectionWaitLimitReports(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stderr := &bytes.Buffer{}
	o := startTestOptions(dir, startTestConfig(dir), nil)
	o.Stderr = stderr
	inst := startTestStart(t, context.Background(), o)
	inst.connectionWait = 100 * time.Millisecond
	pool, err := killTestDatabase(t, inst).DB().DB()
	if err != nil {
		t.Fatalf("resolve pool: %v", err)
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	start := time.Now()
	inst.Kill()
	elapsed := time.Since(start)
	if elapsed < inst.connectionWait/2 {
		t.Errorf("Kill only took %v, did not wait near the %v connection limit", elapsed, inst.connectionWait)
	}
	if elapsed > 3*time.Second {
		t.Errorf("Kill took %v, did not use the supplied connection limit", elapsed)
	}
	text := stderr.String()
	for _, want := range []string{
		"killing the service: waited over 0.1 seconds",
		"open connections: 1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("stderr = %q, does not contain %q", text, want)
		}
	}
	startTestAssertLockFree(t, dir)
}

// TestKillAllowsStopDeadlineWhileWaitingForStop checks that Stop honours its
// context while Kill waits for an ordered stop already in progress to finish.
func TestKillAllowsStopDeadlineWhileWaitingForStop(t *testing.T) {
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
			name:     "kill-wait-stop",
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
	stopDone := make(chan error, 1)
	go func() { stopDone <- inst.Stop(context.Background()) }()
	startTestWait(t, entered, "ordered stop starts")
	killStarted := make(chan struct{})
	killDone := make(chan struct{})
	go func() {
		close(killStarted)
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, killStarted, "Kill starts")
	time.Sleep(50 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	deadlineResult := make(chan error, 1)
	start := time.Now()
	go func() { deadlineResult <- inst.Stop(ctx) }()
	select {
	case err := <-deadlineResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop(50ms) error = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Stop(50ms) took %v, Kill blocked Stop while waiting", elapsed)
		}
	case <-time.After(time.Second):
		releaseStop()
		startTestWait(t, stopDone, "ordered stop returns")
		startTestWait(t, killDone, "Kill returns")
		t.Fatal("Stop with a 50ms limit did not return while Kill waited for ordered stop")
	}
	releaseStop()
	if err := startTestWait(t, stopDone, "ordered stop returns"); err != nil {
		t.Fatalf("ordered Stop: %v", err)
	}
	startTestWait(t, killDone, "Kill returns")
	if got := calls.Load(); got != 1 {
		t.Errorf("module Stop called %d times, want 1", got)
	}
	startTestAssertLockFree(t, dir)
}

// TestKillAllowsStopDeadlineWhileWaitingForConnections checks that Stop honours
// its context while Kill waits for open database connections to close.
func TestKillAllowsStopDeadlineWhileWaitingForConnections(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	inst.connectionWait = 5 * time.Second
	pool, err := killTestDatabase(t, inst).DB().DB()
	if err != nil {
		t.Fatalf("resolve pool: %v", err)
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	killDone := make(chan struct{})
	go func() {
		inst.Kill()
		close(killDone)
	}()
	killTestWaitForClosedPool(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	deadlineResult := make(chan error, 1)
	start := time.Now()
	go func() { deadlineResult <- inst.Stop(ctx) }()
	select {
	case err := <-deadlineResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop(50ms) error = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Stop(50ms) took %v, Kill blocked Stop while waiting for connections", elapsed)
		}
	case <-time.After(time.Second):
		_ = conn.Close()
		startTestWait(t, killDone, "Kill returns")
		t.Fatal("Stop with a 50ms limit did not return while Kill waited for database connections")
	}
	_ = conn.Close()
	startTestWait(t, killDone, "Kill returns")
	startTestAssertLockFree(t, dir)
}

// TestKillMakesStopAndSecondKillWaitForLockRelease checks that Stop and a
// second Kill during a Kill do not return before the first Kill releases the lock.
func TestKillMakesStopAndSecondKillWaitForLockRelease(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	inst.connectionWait = 5 * time.Second
	pool, err := killTestDatabase(t, inst).DB().DB()
	if err != nil {
		t.Fatalf("resolve pool: %v", err)
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	killDone := make(chan struct{})
	go func() {
		inst.Kill()
		close(killDone)
	}()
	killTestWaitForClosedPool(t, pool)

	stopDone := make(chan error, 1)
	go func() { stopDone <- inst.Stop(context.Background()) }()
	secondKillDone := make(chan struct{})
	go func() {
		inst.Kill()
		close(secondKillDone)
	}()
	stopEarly := false
	var earlyStopErr error
	select {
	case earlyStopErr = <-stopDone:
		stopEarly = true
		t.Errorf("Stop returned before Kill released the lock: %v", earlyStopErr)
	case <-secondKillDone:
		t.Error("second Kill returned before first Kill released the lock")
	case <-time.After(150 * time.Millisecond):
	}
	if lock, lockErr := acquireLock(pathsOf(dir), startTestFixedTime); lockErr == nil {
		_ = lock.Release()
		t.Error("lock was released while Kill was waiting for connections")
	}
	_ = conn.Close()
	startTestWait(t, killDone, "first Kill returns")
	if !stopEarly {
		if err := startTestWait(t, stopDone, "Stop returns"); err != nil {
			t.Errorf("Stop error = %v, want nil", err)
		}
	}
	startTestWait(t, secondKillDone, "second Kill returns")
	startTestAssertLockFree(t, dir)
}

func killTestDatabase(t *testing.T, inst *Instance) speeddb.Database {
	t.Helper()
	database, err := core.Resolve[speeddb.Database](inst.registry)
	if err != nil {
		t.Fatalf("resolve database: %v", err)
	}
	return database
}

func killTestWaitForClosedPool(t *testing.T, pool *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := pool.Exec("SELECT 1"); err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("Kill did not close the database")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestKillCompletesAndReleasesResources checks that Kill completes with a
// request in flight and when repeated while idle, cutting the request, freeing
// the listener and data directory lock, and allowing a restart afterwards.
func TestKillCompletesAndReleasesResources(t *testing.T) {
	t.Parallel()
	t.Run("request in flight", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		entered := make(chan struct{})
		release := make(chan struct{})
		returned := make(chan struct{})
		var releaseOnce sync.Once
		releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseHandler)
		route := startTestRouteModule("kill-release-route", func(api speedhttp.Endpoint) {
			api.Route(http.MethodGet, "/api/test/kill-release", func(c *gin.Context) {
				close(entered)
				select {
				case <-c.Request.Context().Done():
				case <-release:
				}
				close(returned)
				c.Status(http.StatusOK)
			})
		})
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{route}
		}))
		oldAddr := inst.Addr()
		client := startTestHTTPClient(t)
		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodGet, "http://"+oldAddr+"/api/test/kill-release", nil)
		}()
		startTestWait(t, entered, "request enters handler")
		inst.Kill()
		startTestWait(t, returned, "handler exits after Kill cuts the request")
		res := startTestWait(t, resCh, "cut request returns")
		if res.err == nil && res.status == http.StatusOK {
			t.Errorf("in-flight request completed with status %d after Kill, want connection cut", res.status)
		}
		killTestAssertNotListening(t, oldAddr)
		startTestAssertLockFree(t, dir)
		inst.Kill()
		killTestAssertStoppedAfterKill(t, inst)

		restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{route}
		}))
		startTestAssertHealthy(t, client, restarted)
		killTestAssertStoppedAfterKill(t, restarted)
		startTestAssertLockFree(t, dir)
	})
	t.Run("idle repeated", func(t *testing.T) {
		t.Parallel()
		for range 8 {
			dir := t.TempDir()
			client := startTestHTTPClient(t)
			inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
			oldAddr := inst.Addr()
			startTestAssertHealthy(t, client, inst)

			inst.Kill()
			killTestAssertNotListening(t, oldAddr)
			startTestAssertLockFree(t, dir)
			inst.Kill()
			killTestAssertStoppedAfterKill(t, inst)

			restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
			startTestAssertHealthy(t, client, restarted)
			killTestAssertStoppedAfterKill(t, restarted)
			startTestAssertLockFree(t, dir)
		}
	})
}

func killTestAssertNotListening(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Errorf("address %s still accepts connections after Kill", addr)
	}
}

func killTestAssertStoppedAfterKill(t *testing.T, inst *Instance) {
	t.Helper()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after Kill: %v", err)
	}
}

// TestKillReportsListenerErrorJoinedWithDrainTimeout checks that Kill reports
// a listener error joined to the drain timeout exactly once.
func TestKillReportsListenerErrorJoinedWithDrainTimeout(t *testing.T) {
	t.Parallel()
	stderr := &bytes.Buffer{}
	inst := &Instance{stderr: stderr}
	inst.killHTTP = func(context.Context) error {
		return errors.Join(
			fmt.Errorf("%w: listener drain", ErrDrainTimeout),
			errors.New("socket close failed"),
		)
	}
	inst.killRuntime()
	text := stderr.String()
	if !strings.Contains(text, "killing the service: cannot close listener") {
		t.Errorf("stderr = %q, no close listener failure explanation", text)
	}
	if got := strings.Count(text, "socket close failed"); got != 1 {
		t.Errorf("stderr = %q, error appears %d times, want 1", text, got)
	}
}
