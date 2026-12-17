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
	startTestWait(t, backgroundStarted, "后台协程启动")

	inst.Kill()
	startTestWait(t, backgroundStopped, "后台协程因 ctx 取消而结束")
	if got := module.stopCalls.Load(); got != 0 {
		t.Errorf("Kill 运行了模块的 Stop %d 次", got)
	}
	if got := module.closeCalls.Load(); got != 0 {
		t.Errorf("Kill 运行了模块的 Close %d 次", got)
	}
	if _, err := module.pool.Exec("CREATE TABLE kill_after_kill (id INTEGER)"); err == nil {
		t.Error("Kill 返回后旧实例的数据库连接仍然可以写入")
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Kill 之后 Stop: %v", err)
	}
	if got := module.stopCalls.Load(); got != 0 {
		t.Errorf("Kill 之后 Stop 运行了模块的 Stop %d 次", got)
	}
	if got := module.closeCalls.Load(); got != 0 {
		t.Errorf("Kill 之后 Stop 运行了模块的 Close %d 次", got)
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
	startTestWait(t, entered, "请求进入处理函数")
	inst.Kill()
	startTestWait(t, handlerReturned, "等待中的请求处理函数返回")
	res := startTestWait(t, resCh, "等待中的请求返回")
	if res.err == nil && (res.status != http.StatusServiceUnavailable || !strings.Contains(res.body, "stopping")) {
		t.Errorf("请求得到 status = %d body %q，想要连接断开或 stopping", res.status, res.body)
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
		t.Fatalf("提交请求 = %d %q %v", res.status, res.body, res.err)
	}
	holdCh := make(chan startTestResponse, 1)
	go func() {
		holdCh <- startTestDo(client, http.MethodPost, "http://"+inst.Addr()+"/api/test/hold", nil)
	}()
	startTestWait(t, txEntered, "写事务开始")
	inst.Kill()
	startTestWait(t, txReturned, "写事务回滚")
	_ = startTestWait(t, holdCh, "写事务请求返回")

	restarted := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	res = startTestDo(client, http.MethodGet, "http://"+restarted.Addr()+"/api/test/counts", nil)
	if res.err != nil || res.status != http.StatusOK {
		t.Fatalf("重启后查询 = %d %q %v", res.status, res.body, res.err)
	}
	if res.body != "1,0" {
		t.Errorf("重启后已提交和未提交的行数 = %q，想要 %q", res.body, "1,0")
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
		t.Fatalf("Kill 之后原来的地址 %s 仍然接受连接", oldAddr)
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
		t.Fatal("Kill 返回时执行 Drive 的协程还没有结束")
	}
	inst.Kill()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Kill 之后 Stop: %v", err)
	}
	inst.Kill()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("重复调用之后 Stop: %v", err)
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
		startTestWait(t, done, "并发 Kill 返回")
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("并发 Kill 之后 Stop: %v", err)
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
	startTestWait(t, stopEntered, "有序停止开始")
	killStarted := make(chan struct{})
	killDone := make(chan struct{})
	go func() {
		close(killStarted)
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, killStarted, "Kill 开始")
	select {
	case <-killDone:
		t.Fatal("有序停止尚未结束时 Kill 提前返回")
	case <-time.After(100 * time.Millisecond):
	}
	close(stopRelease)
	if err := startTestWait(t, stopDone, "Stop 返回"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	startTestWait(t, killDone, "Kill 返回")
	if got := stopCalls.Load(); got != 1 {
		t.Errorf("模块 Stop 调用了 %d 次，想要 1 次", got)
	}
	if got := closeCalls.Load(); got != 1 {
		t.Errorf("模块 Close 调用了 %d 次，想要 1 次", got)
	}
	inst.Kill()
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("停止之后再 Stop: %v", err)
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
	startTestWait(t, txEntered, "写事务开始")

	killDone := make(chan struct{})
	go func() {
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, requestCanceled, "被切断请求的上下文取消")
	early := false
	select {
	case <-killDone:
		early = true
		t.Errorf("Kill 在写事务仍握着连接时返回：OpenConnections=%d", inst.openConnections())
	case <-time.After(500 * time.Millisecond):
	}
	allow()
	if !early {
		startTestWait(t, killDone, "Kill 返回")
		if got := inst.openConnections(); got != 0 {
			t.Errorf("Kill 返回后 OpenConnections = %d，想要 0", got)
		}
		startTestAssertLockFree(t, dir)
	}
	startTestWait(t, handlerDone, "处理函数返回")
	_ = startTestWait(t, resCh, "被切断的请求返回")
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
		t.Errorf("Kill 只用了 %v，没有等待接近 %v 的连接上限", elapsed, inst.connectionWait)
	}
	if elapsed > 3*time.Second {
		t.Errorf("Kill 用了 %v，没有使用传入的连接上限", elapsed)
	}
	text := stderr.String()
	for _, want := range []string{
		"中断服务时等待未结束的事务释放数据库连接超过 0.1 秒",
		"仍有 1 个连接没有关闭",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("stderr = %q，没有包含 %q", text, want)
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
	startTestWait(t, entered, "有序停止开始")
	killStarted := make(chan struct{})
	killDone := make(chan struct{})
	go func() {
		close(killStarted)
		inst.Kill()
		close(killDone)
	}()
	startTestWait(t, killStarted, "Kill 开始")
	time.Sleep(50 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	deadlineResult := make(chan error, 1)
	start := time.Now()
	go func() { deadlineResult <- inst.Stop(ctx) }()
	select {
	case err := <-deadlineResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop(50ms) error = %v，想要 context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Stop(50ms) 用了 %v，Kill 等待期间阻塞了 Stop", elapsed)
		}
	case <-time.After(time.Second):
		releaseStop()
		startTestWait(t, stopDone, "有序停止返回")
		startTestWait(t, killDone, "Kill 返回")
		t.Fatal("Kill 等待有序停止期间，带 50ms 上限的 Stop 没有返回")
	}
	releaseStop()
	if err := startTestWait(t, stopDone, "有序停止返回"); err != nil {
		t.Fatalf("有序 Stop: %v", err)
	}
	startTestWait(t, killDone, "Kill 返回")
	if got := calls.Load(); got != 1 {
		t.Errorf("模块 Stop 调用了 %d 次，想要 1 次", got)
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
			t.Errorf("Stop(50ms) error = %v，想要 context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Stop(50ms) 用了 %v，Kill 等待连接期间阻塞了 Stop", elapsed)
		}
	case <-time.After(time.Second):
		_ = conn.Close()
		startTestWait(t, killDone, "Kill 返回")
		t.Fatal("Kill 等待数据库连接期间，带 50ms 上限的 Stop 没有返回")
	}
	_ = conn.Close()
	startTestWait(t, killDone, "Kill 返回")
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
		t.Errorf("Stop 在 Kill 释放锁之前返回：%v", earlyStopErr)
	case <-secondKillDone:
		t.Error("第二次 Kill 在第一次 Kill 释放锁之前返回")
	case <-time.After(150 * time.Millisecond):
	}
	if lock, lockErr := acquireLock(pathsOf(dir), startTestFixedTime); lockErr == nil {
		_ = lock.Release()
		t.Error("Kill 等待连接期间锁已经释放")
	}
	_ = conn.Close()
	startTestWait(t, killDone, "第一次 Kill 返回")
	if !stopEarly {
		if err := startTestWait(t, stopDone, "Stop 返回"); err != nil {
			t.Errorf("Stop error = %v，想要 nil", err)
		}
	}
	startTestWait(t, secondKillDone, "第二次 Kill 返回")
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
			t.Fatal("Kill 没有关闭数据库")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestKillWritesNoDrainTimeoutWarning checks that Kill never writes the drain
// timeout warning, with a request in flight or idle.
func TestKillWritesNoDrainTimeoutWarning(t *testing.T) {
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
		route := startTestRouteModule("kill-log-route", func(api speedhttp.Endpoint) {
			api.Route(http.MethodGet, "/api/test/kill-log", func(c *gin.Context) {
				close(entered)
				<-release
				close(returned)
				c.Status(http.StatusOK)
			})
		})
		inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
			return []core.Module{route}
		}))
		client := startTestHTTPClient(t)
		resCh := make(chan startTestResponse, 1)
		go func() {
			resCh <- startTestDo(client, http.MethodGet, "http://"+inst.Addr()+"/api/test/kill-log", nil)
		}()
		startTestWait(t, entered, "请求进入处理函数")
		inst.Kill()
		killTestAssertNoDrainWarning(t, dir)
		releaseHandler()
		startTestWait(t, returned, "处理函数返回")
		_ = startTestWait(t, resCh, "被切断的请求返回")
	})
	t.Run("idle repeated", func(t *testing.T) {
		t.Parallel()
		for range 8 {
			dir := t.TempDir()
			inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
			inst.Kill()
			killTestAssertNoDrainWarning(t, dir)
		}
	})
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
	if !strings.Contains(text, "中断服务时关闭监听失败") {
		t.Errorf("stderr = %q，没有关闭监听失败的说明", text)
	}
	if got := strings.Count(text, "socket close failed"); got != 1 {
		t.Errorf("stderr = %q，错误出现 %d 次，想要 1 次", text, got)
	}
}

func killTestAssertNoDrainWarning(t *testing.T, dir string) {
	t.Helper()
	for _, record := range startTestLogRecords(t, dir) {
		message, _ := record["msg"].(string)
		if strings.Contains(message, "drain timeout expired") {
			t.Errorf("Kill 之后日志里有排空超时警告：%s", message)
		}
	}
}
