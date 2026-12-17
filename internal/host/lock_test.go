package host

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	lockTestChildAddress    = "127.0.0.1:40999"
	lockTestHelperEnv       = "DEVFLOW_HOST_LOCK_HELPER"
	lockTestHelperDirEnv    = "DEVFLOW_HOST_LOCK_HELPER_DIR"
	lockTestOrphanParentEnv = "DEVFLOW_HOST_LOCK_ORPHAN_PARENT"
	lockTestOrphanDirEnv    = "DEVFLOW_HOST_LOCK_ORPHAN_DIR"
)

var lockTestChildStartedAt = time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)

type lockTestContent struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	Address   string `json:"address"`
}

// TestLockCreatesDataDir checks that acquireLock creates a missing data directory with 0700 mode and a 0600 lock file holding the initial content.
func TestLockCreatesDataDir(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "data")
	p := pathsOf(dir)
	startedAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	lock, err := acquireLock(p, startedAt)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	t.Cleanup(func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			t.Errorf("release lock: %v", releaseErr)
		}
	})

	dataDirTestCheckDir(t, dir, 0o700)
	info, err := os.Stat(p.Lock)
	if err != nil {
		t.Fatalf("stat lock: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("锁文件权限 = %04o，想要 0600", got)
	}
	raw, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	content := lockTestParse(t, raw)
	if content.PID != os.Getpid() {
		t.Errorf("pid = %d，想要 %d", content.PID, os.Getpid())
	}
	if content.Address != "" {
		t.Errorf("address = %q，想要空字符串", content.Address)
	}
	if want := startedAt.UTC().Format(time.RFC3339); content.StartedAt != want {
		t.Errorf("started_at = %q，想要 %q", content.StartedAt, want)
	}
	parsed, err := time.Parse(time.RFC3339, content.StartedAt)
	if err != nil {
		t.Fatalf("parse started_at: %v", err)
	}
	if !parsed.Equal(startedAt) {
		t.Errorf("started_at = %v，想要同一时刻 %v", parsed, startedAt)
	}
	if parsed.Location() != time.UTC {
		t.Errorf("started_at 的时区 = %v，想要 UTC", parsed.Location())
	}
}

// TestLockSecondAcquireFails checks that a second acquire reports the holder and leaves the lock file and directory untouched.
func TestLockSecondAcquireFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	startedAt := time.Date(2026, 12, 17, 3, 4, 5, 0, time.FixedZone("UTC+8", 8*3600))
	const address = "127.0.0.1:40700"
	first, err := acquireLock(p, startedAt)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	t.Cleanup(func() {
		if releaseErr := first.Release(); releaseErr != nil {
			t.Errorf("release lock: %v", releaseErr)
		}
	})
	if addressErr := first.SetAddress(address); addressErr != nil {
		t.Fatalf("SetAddress: %v", addressErr)
	}
	dataDirTestWriteFile(t, filepath.Join(dir, "other.txt"), 0o640, "other content")
	if chmodErr := os.Chmod(p.Lock, 0o644); chmodErr != nil {
		t.Fatalf("chmod lock: %v", chmodErr)
	}
	if chmodErr := os.Chmod(dir, 0o755); chmodErr != nil {
		t.Fatalf("chmod data dir: %v", chmodErr)
	}

	before := lockTestSnapshotDir(t, dir)
	lockRawBefore, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock before: %v", err)
	}

	_, err = acquireLock(p, startedAt.Add(time.Hour))
	if err == nil {
		t.Fatalf("同一个目录第二次取锁成功了")
	}
	var locked *lockedError
	if !errors.As(err, &locked) {
		t.Fatalf("第二次取锁错误 = %v，想要 *lockedError", err)
	}
	if locked.Path != p.Lock {
		t.Errorf("Path = %q，想要 %q", locked.Path, p.Lock)
	}
	if locked.PID != os.Getpid() {
		t.Errorf("PID = %d，想要 %d", locked.PID, os.Getpid())
	}
	if locked.StartedAt.IsZero() || !locked.StartedAt.Equal(startedAt) {
		t.Errorf("StartedAt = %v，想要 %v", locked.StartedAt, startedAt)
	}
	if locked.Address != address {
		t.Errorf("Address = %q，想要 %q", locked.Address, address)
	}
	text := err.Error()
	if !strings.Contains(text, fmt.Sprintf("进程 %d", os.Getpid())) {
		t.Errorf("错误中没有进程号：%s", text)
	}
	if want := clock.Local(startedAt).Format(time.RFC3339); !strings.Contains(text, want) {
		t.Errorf("错误中没有本机时区的启动时间 %q：%s", want, text)
	}
	if !strings.Contains(text, address) {
		t.Errorf("错误中没有监听地址 %q：%s", address, text)
	}

	after := lockTestSnapshotDir(t, dir)
	lockTestCompareSnapshots(t, before, after)
	lockRawAfter, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock after: %v", err)
	}
	if !bytes.Equal(lockRawBefore, lockRawAfter) {
		t.Errorf("取锁失败后锁文件内容变了：%q -> %q", lockRawBefore, lockRawAfter)
	}
	dataDirTestCheckDir(t, dir, 0o755)
	if _, err := os.Stat(filepath.Join(dir, "logs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("取锁失败后建立了日志目录，stat 得到 %v", err)
	}
}

// TestLockReleaseAllowsReacquire checks that Release keeps the lock file content, can be called twice, and lets the same directory be locked again.
func TestLockReleaseAllowsReacquire(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	startedAt := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)
	lock, err := acquireLock(p, startedAt)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	if setErr := lock.SetAddress("127.0.0.1:40800"); setErr != nil {
		t.Fatalf("SetAddress: %v", setErr)
	}
	before, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	if releaseErr := lock.Release(); releaseErr != nil {
		t.Fatalf("Release: %v", releaseErr)
	}
	if releaseErr := lock.Release(); releaseErr != nil {
		t.Fatalf("第二次 Release: %v", releaseErr)
	}
	after, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read released lock: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("释放后锁文件内容变了：%q -> %q", before, after)
	}
	content := lockTestParse(t, after)
	if content.Address != "127.0.0.1:40800" {
		t.Errorf("释放后 address = %q，想要 %q", content.Address, "127.0.0.1:40800")
	}
	if content.PID != os.Getpid() {
		t.Errorf("释放后 pid = %d，想要 %d", content.PID, os.Getpid())
	}

	reacquired, err := acquireLock(p, startedAt.Add(time.Hour))
	if err != nil {
		t.Fatalf("释放后重新取锁：%v", err)
	}
	t.Cleanup(func() {
		if releaseErr := reacquired.Release(); releaseErr != nil {
			t.Errorf("release reacquired lock: %v", releaseErr)
		}
	})
	raw, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read reacquired lock: %v", err)
	}
	content = lockTestParse(t, raw)
	if content.Address != "" {
		t.Errorf("重新取锁后 address = %q，想要空字符串", content.Address)
	}
	if want := startedAt.Add(time.Hour).Format(time.RFC3339); content.StartedAt != want {
		t.Errorf("重新取锁后 started_at = %q，想要 %q", content.StartedAt, want)
	}
}

// TestLockSetAddressTruncates checks that writing a shorter address leaves no bytes from the previous content.
func TestLockSetAddressTruncates(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	startedAt := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)
	lock, err := acquireLock(p, startedAt)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	t.Cleanup(func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			t.Errorf("release lock: %v", releaseErr)
		}
	})

	const longAddress = "127.0.0.1:40700"
	const shortAddress = "127.0.0.1:4"
	if setErr := lock.SetAddress(longAddress); setErr != nil {
		t.Fatalf("SetAddress(long): %v", setErr)
	}
	longRaw, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	longContent := lockTestParse(t, longRaw)
	if longContent.Address != longAddress {
		t.Errorf("address = %q，想要 %q", longContent.Address, longAddress)
	}

	if setErr := lock.SetAddress(shortAddress); setErr != nil {
		t.Fatalf("SetAddress(short): %v", setErr)
	}
	shortRaw, err := os.ReadFile(p.Lock)
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	shortContent := lockTestParse(t, shortRaw)
	if shortContent.Address != shortAddress {
		t.Errorf("address = %q，想要 %q", shortContent.Address, shortAddress)
	}
	if shortContent.PID != longContent.PID || shortContent.StartedAt != longContent.StartedAt {
		t.Errorf("写地址改变了 pid 或 started_at：%+v -> %+v", longContent, shortContent)
	}
	if len(shortRaw) >= len(longRaw) {
		t.Errorf("较短地址写入后长度没有缩短：%d -> %d", len(longRaw), len(shortRaw))
	}
	if strings.Contains(string(shortRaw), longAddress) {
		t.Errorf("锁文件末尾残留了旧地址：%q", shortRaw)
	}
}

// TestLockDifferentDirectoriesIndependent checks that locking one directory does not affect another directory.
func TestLockDifferentDirectoriesIndependent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	p1 := pathsOf(filepath.Join(root, "one"))
	p2 := pathsOf(filepath.Join(root, "two"))
	startedAt := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)
	first, err := acquireLock(p1, startedAt)
	if err != nil {
		t.Fatalf("acquire p1: %v", err)
	}
	t.Cleanup(func() {
		if releaseErr := first.Release(); releaseErr != nil {
			t.Errorf("release p1: %v", releaseErr)
		}
	})
	second, err := acquireLock(p2, startedAt)
	if err != nil {
		t.Fatalf("acquire p2: %v", err)
	}
	t.Cleanup(func() {
		if releaseErr := second.Release(); releaseErr != nil {
			t.Errorf("release p2: %v", releaseErr)
		}
	})

	if _, acquireErr := acquireLock(p1, startedAt); acquireErr == nil {
		t.Fatalf("p1 已被占用时再次取锁成功了")
	}
	if _, acquireErr := acquireLock(p2, startedAt); acquireErr == nil {
		t.Fatalf("p2 已被占用时再次取锁成功了")
	}
	if releaseErr := first.Release(); releaseErr != nil {
		t.Fatalf("release first: %v", releaseErr)
	}
	reacquired, err := acquireLock(p1, startedAt)
	if err != nil {
		t.Fatalf("释放 p1 后重新取锁：%v", err)
	}
	t.Cleanup(func() {
		if err := reacquired.Release(); err != nil {
			t.Errorf("release reacquired p1: %v", err)
		}
	})
	if _, err := acquireLock(p2, startedAt); err == nil {
		t.Fatalf("释放 p1 之后 p2 的锁也失效了")
	}
}

// TestLockOccupiedUnreadableContent checks that an occupied lock file with empty or invalid content still reports a locked error with PID 0.
func TestLockOccupiedUnreadableContent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		content string
	}{
		{name: "empty", content: ""},
		{name: "not json", content: "not json"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			p := pathsOf(dir)
			lockTestHoldFile(t, p.Lock, tc.content)
			_, err := acquireLock(p, time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC))
			if err == nil {
				t.Fatalf("锁被占用且内容不可读时取锁成功了")
			}
			var locked *lockedError
			if !errors.As(err, &locked) {
				t.Fatalf("取锁错误 = %v，想要 *lockedError", err)
			}
			if locked.PID != 0 {
				t.Errorf("PID = %d，想要 0", locked.PID)
			}
			if locked.Path != p.Lock {
				t.Errorf("Path = %q，想要 %q", locked.Path, p.Lock)
			}
			if !strings.Contains(err.Error(), p.Lock) {
				t.Errorf("错误没有写明锁文件路径 %s：%v", p.Lock, err)
			}
			if !strings.Contains(err.Error(), "无法读出") {
				t.Errorf("错误没有说明读不出占用者：%v", err)
			}
		})
	}
}

// TestLockRetriesIncompleteOccupant checks that an incomplete lock file is reread and the holder reported once it is complete.
func TestLockRetriesIncompleteOccupant(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	f, err := os.OpenFile(p.Lock, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatalf("flock: %v", err)
	}
	t.Cleanup(func() {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
			t.Errorf("unlock: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Errorf("close lock: %v", err)
		}
	})
	livePID := os.Getpid()
	partial := []byte(fmt.Sprintf(`{"pid":%d,"started_at":"2026-12-17T04:05:06Z"`, livePID))
	if _, err := f.WriteAt(partial, 0); err != nil {
		t.Fatalf("write partial lock: %v", err)
	}
	writeErr := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		full := []byte(fmt.Sprintf(`{"pid":%d,"started_at":"2026-12-17T04:05:06Z","address":"127.0.0.1:1234"}`, livePID))
		if _, err := f.WriteAt(full, 0); err != nil {
			writeErr <- err
			return
		}
		writeErr <- f.Truncate(int64(len(full)))
	}()

	_, acquireErr := acquireLock(p, time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC))
	if err := <-writeErr; err != nil {
		t.Fatalf("write complete lock: %v", err)
	}
	var locked *lockedError
	if !errors.As(acquireErr, &locked) {
		t.Fatalf("取锁错误 = %v，想要 *lockedError", acquireErr)
	}
	if locked.PID != livePID {
		t.Errorf("PID = %d，想要 %d", locked.PID, livePID)
	}
	if locked.Address != "127.0.0.1:1234" {
		t.Errorf("Address = %q，想要 %q", locked.Address, "127.0.0.1:1234")
	}
	if !locked.StartedAt.Equal(time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)) {
		t.Errorf("StartedAt = %v，想要 2026-12-17T04:05:06Z", locked.StartedAt)
	}
}

// TestLockSimultaneousStartReportsNewHolder checks that a valid record left by a dead holder is not reported when the new holder writes its record shortly after taking the lock.
func TestLockSimultaneousStartReportsNewHolder(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	oldPID := lockTestExitedPID(t)
	oldStarted := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)
	f := lockTestHoldFile(t, p.Lock, lockTestJSON(t, oldPID, oldStarted, "127.0.0.1:40001"))

	newStarted := time.Date(2026, 12, 17, 10, 11, 12, 0, time.UTC)
	const newAddress = "127.0.0.1:40002"
	newRaw := []byte(lockTestJSON(t, os.Getpid(), newStarted, newAddress))
	writeErr := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		if _, err := f.WriteAt(newRaw, 0); err != nil {
			writeErr <- err
			return
		}
		writeErr <- f.Truncate(int64(len(newRaw)))
	}()

	_, err := acquireLock(p, newStarted.Add(time.Hour))
	if writeRecordErr := <-writeErr; writeRecordErr != nil {
		t.Fatalf("write new lock record: %v", writeRecordErr)
	}
	var locked *lockedError
	if !errors.As(err, &locked) {
		t.Fatalf("取锁错误 = %v，想要 *lockedError", err)
	}
	if locked.PID != os.Getpid() {
		t.Errorf("PID = %d，想要新持有者 %d", locked.PID, os.Getpid())
	}
	if !locked.StartedAt.Equal(newStarted) {
		t.Errorf("StartedAt = %v，想要 %v", locked.StartedAt, newStarted)
	}
	if locked.Address != newAddress {
		t.Errorf("Address = %q，想要 %q", locked.Address, newAddress)
	}
}

// TestLockStaleRecordReportsPIDZero checks that a valid record whose process no longer exists is reported as an unknown occupant after retries expire.
func TestLockStaleRecordReportsPIDZero(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	exitedPID := lockTestExitedPID(t)
	startedAt := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)
	lockTestHoldFile(t, p.Lock, lockTestJSON(t, exitedPID, startedAt, "127.0.0.1:40001"))

	_, err := acquireLock(p, startedAt.Add(time.Hour))
	var locked *lockedError
	if !errors.As(err, &locked) {
		t.Fatalf("取锁错误 = %v，想要 *lockedError", err)
	}
	if locked.PID != 0 {
		t.Errorf("PID = %d，想要 0，不能报告已经退出的进程 %d", locked.PID, exitedPID)
	}
	if locked.Path != p.Lock {
		t.Errorf("Path = %q，想要 %q", locked.Path, p.Lock)
	}
	if !strings.Contains(err.Error(), "无法读出") {
		t.Errorf("错误没有说明读不出占用者：%v", err)
	}
}

// TestLockReleaseWorksWhileSpawningSubprocesses checks that Release unlocks before closing so another goroutine spawning short-lived subprocesses cannot keep the lock held.
func TestLockReleaseWorksWhileSpawningSubprocesses(t *testing.T) {
	t.Parallel()

	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skipf("找不到 true 命令：%v", err)
	}
	dir := t.TempDir()
	p := pathsOf(dir)
	startedAt := time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = exec.Command(truePath).Run()
			}
		}()
	}
	defer func() {
		close(stop)
		wg.Wait()
	}()

	for i := range 500 {
		lock, err := acquireLock(p, startedAt)
		if err != nil {
			t.Fatalf("第 %d 轮取锁失败：%v", i+1, err)
		}
		if err := lock.Release(); err != nil {
			t.Fatalf("第 %d 轮 Release：%v", i+1, err)
		}
	}
}

// TestLockReleaseUnlockFailureStillReturnsError checks that Release returns an error when unlocking fails and still marks the lock released.
func TestLockReleaseUnlockFailureStillReturnsError(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "devflow.lock")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatalf("close before release: %v", closeErr)
	}
	lock := &dirLock{file: f, path: path}
	err = lock.Release()
	if err == nil {
		t.Fatalf("解锁失败时 Release 返回了 nil")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("错误说明 %q 里没有路径 %q", err.Error(), path)
	}
	if !strings.Contains(err.Error(), "解锁") {
		t.Errorf("错误说明 %q 里没有说明解锁失败", err.Error())
	}
	if lock.file != nil {
		t.Errorf("Release 失败后没有清掉文件")
	}
	if err := lock.Release(); err != nil {
		t.Errorf("第二次 Release：%v", err)
	}
}

// TestLockProcessExistsClassification checks that EPERM counts as an existing process and ESRCH does not.
func TestLockProcessExistsClassification(t *testing.T) {
	t.Parallel()

	if !processExistsError(nil) {
		t.Errorf("processExistsError(nil) = false，想要 true")
	}
	if !processExistsError(syscall.EPERM) {
		t.Errorf("processExistsError(EPERM) = false，想要 true")
	}
	if processExistsError(syscall.ESRCH) {
		t.Errorf("processExistsError(ESRCH) = true，想要 false")
	}
	if !occupantProcessExists(os.Getpid()) {
		t.Errorf("当前进程没有被认作存在")
	}
	if occupantProcessExists(0) {
		t.Errorf("进程号 0 被认作存在")
	}
}

// TestLockOrphanHelperExitsWhenParentKilled checks that a lock helper exits on stdin EOF when the test process holding its stdin is killed.
func TestLockOrphanHelperExitsWhenParentKilled(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "data")
	parent := exec.Command(os.Args[0], "-test.run=^TestLockOrphanParentProcess$")
	parent.Env = append(os.Environ(),
		"GORACE=atexit_sleep_ms=0",
		lockTestOrphanParentEnv+"=1",
		lockTestOrphanDirEnv+"="+dir,
	)
	var stderr bytes.Buffer
	parent.Stderr = &stderr
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if startErr := parent.Start(); startErr != nil {
		t.Fatalf("start parent helper: %v", startErr)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = parent.Process.Kill()
			_ = parent.Wait()
			waited = true
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if len(lockTestHelperProcessIDs(dir)) == 0 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		for _, pid := range lockTestHelperProcessIDs(dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	lines := make(chan string, 8)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	timeout := time.After(10 * time.Second)
	childPID := 0
readyLoop:
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				_ = parent.Wait()
				waited = true
				t.Fatalf("父辅助进程没有报告子进程就绪；标准错误：%s", stderr.String())
			}
			if strings.HasPrefix(line, "ORPHAN_READY ") {
				pid, parseErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "ORPHAN_READY ")))
				if parseErr != nil {
					t.Fatalf("解析子进程号 %q：%v", line, parseErr)
				}
				childPID = pid
				break readyLoop
			}
		case <-timeout:
			t.Fatalf("等待父辅助进程报告超时；标准错误：%s", stderr.String())
		}
	}
	if !lockTestPIDAlive(childPID) {
		t.Fatalf("子进程 %d 没有在运行", childPID)
	}
	if killErr := parent.Process.Kill(); killErr != nil {
		t.Fatalf("kill parent helper: %v", killErr)
	}
	_ = parent.Wait()
	waited = true

	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := lockTestPIDAlive(childPID)
		ids := lockTestHelperProcessIDs(dir)
		if !alive && len(ids) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("父进程被强制结束 5 秒后仍有辅助进程：pid %d 存活 %v，扫描到 %v", childPID, alive, ids)
		}
		time.Sleep(50 * time.Millisecond)
	}

	lock, err := acquireLock(pathsOf(dir), time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("辅助进程退出后取不到锁：%v", err)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("release lock: %v", err)
	}
}

// TestLockOrphanParentProcess holds a lock helper as its child until the test process is killed.
func TestLockOrphanParentProcess(t *testing.T) {
	if os.Getenv(lockTestOrphanParentEnv) != "1" {
		t.Skip("只在测试二进制作为子进程启动时运行")
	}
	dir := os.Getenv(lockTestOrphanDirEnv)
	if dir == "" {
		t.Fatal("缺少父辅助进程使用的数据目录")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(),
		"GORACE=atexit_sleep_ms=0",
		lockTestHelperEnv+"=1",
		lockTestHelperDirEnv+"="+dir,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		_ = stdin.Close()
	}()
	scanner := bufio.NewScanner(stdout)
	ready := false
	for scanner.Scan() {
		if scanner.Text() == "LOCK_READY" {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("子进程没有报告取到锁：%v；标准错误：%s", scanner.Err(), stderr.String())
	}
	if _, err := fmt.Fprintf(os.Stdout, "ORPHAN_READY %d\n", cmd.Process.Pid); err != nil {
		t.Fatalf("write ready marker: %v", err)
	}
	for {
		time.Sleep(time.Hour)
		runtime.KeepAlive(stdin)
	}
}

// TestLockHeldByOtherProcess checks that a lock held by a child process reports its PID and can be taken after the child is killed.
func TestLockHeldByOtherProcess(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "data")
	p := pathsOf(dir)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(),
		"GORACE=atexit_sleep_ms=0",
		lockTestHelperEnv+"=1",
		lockTestHelperDirEnv+"="+dir,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	if startErr := cmd.Start(); startErr != nil {
		t.Fatalf("start helper: %v", startErr)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		_ = stdin.Close()
	})

	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "LOCK_READY" {
				ready <- "LOCK_READY"
				return
			}
		}
		if scanErr := scanner.Err(); scanErr != nil {
			ready <- "读取子进程输出失败：" + scanErr.Error()
			return
		}
		ready <- "子进程没有报告取到锁"
	}()
	select {
	case got := <-ready:
		if got != "LOCK_READY" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("%s；标准错误：%s", got, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("等待子进程取锁超时；标准错误：%s", stderr.String())
	}

	_, err = acquireLock(p, lockTestChildStartedAt.Add(time.Hour))
	if err == nil {
		t.Fatalf("子进程持有锁时取锁成功了")
	}
	var locked *lockedError
	if !errors.As(err, &locked) {
		t.Fatalf("取锁错误 = %v，想要 *lockedError", err)
	}
	if locked.PID != cmd.Process.Pid {
		t.Errorf("PID = %d，想要子进程进程号 %d", locked.PID, cmd.Process.Pid)
	}
	if !locked.StartedAt.Equal(lockTestChildStartedAt) {
		t.Errorf("StartedAt = %v，想要 %v", locked.StartedAt, lockTestChildStartedAt)
	}
	if locked.Address != lockTestChildAddress {
		t.Errorf("Address = %q，想要 %q", locked.Address, lockTestChildAddress)
	}
	text := err.Error()
	if !strings.Contains(text, fmt.Sprintf("进程 %d", cmd.Process.Pid)) {
		t.Errorf("错误中没有子进程的进程号：%s", text)
	}
	if want := clock.Local(lockTestChildStartedAt).Format(time.RFC3339); !strings.Contains(text, want) {
		t.Errorf("错误中没有子进程的启动时间 %q：%s", want, text)
	}
	if !strings.Contains(text, lockTestChildAddress) {
		t.Errorf("错误中没有子进程的监听地址：%s", text)
	}

	if killErr := cmd.Process.Kill(); killErr != nil {
		t.Fatalf("kill helper: %v", killErr)
	}
	_ = cmd.Wait()
	lock, err := acquireLock(p, time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("子进程被杀之后取不到锁：%v", err)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("release lock: %v", err)
	}
}

// TestLockHelperProcess holds the lock for a parent test until it is killed.
func TestLockHelperProcess(t *testing.T) {
	if os.Getenv(lockTestHelperEnv) != "1" {
		t.Skip("只在测试二进制作为子进程启动时运行")
	}
	dir := os.Getenv(lockTestHelperDirEnv)
	if dir == "" {
		t.Fatal("缺少子进程使用的数据目录")
	}
	lock, err := acquireLock(pathsOf(dir), lockTestChildStartedAt)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	if err := lock.SetAddress(lockTestChildAddress); err != nil {
		t.Fatalf("SetAddress: %v", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, "LOCK_READY"); err != nil {
		t.Fatalf("write ready marker: %v", err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if err := lock.Release(); err != nil {
		t.Errorf("release lock: %v", err)
	}
}

// TestLockFileIsDirectory checks that a lock path that is a directory returns an ordinary error naming the path.
func TestLockFileIsDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	if err := os.Mkdir(p.Lock, 0o700); err != nil {
		t.Fatalf("mkdir lock path: %v", err)
	}
	_, err := acquireLock(p, time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC))
	if err == nil {
		t.Fatalf("锁文件是目录时 acquireLock 成功了")
	}
	var locked *lockedError
	if errors.As(err, &locked) {
		t.Fatalf("锁文件是目录被报成了锁被占用：%v", err)
	}
	if !strings.Contains(err.Error(), p.Lock) {
		t.Errorf("错误没有写明锁文件路径 %s：%v", p.Lock, err)
	}
}

func lockTestJSON(t *testing.T, pid int, startedAt time.Time, address string) string {
	t.Helper()
	data, err := json.Marshal(lockInfo{PID: pid, StartedAt: startedAt.UTC(), Address: address})
	if err != nil {
		t.Fatalf("marshal lock record: %v", err)
	}
	return string(data)
}

func lockTestExitedPID(t *testing.T) int {
	t.Helper()
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skipf("找不到 true 命令：%v", err)
	}
	for range 5 {
		cmd := exec.Command(truePath)
		if err := cmd.Run(); err != nil {
			t.Fatalf("运行 true：%v", err)
		}
		pid := cmd.Process.Pid
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return pid
		}
	}
	t.Fatalf("无法取得已经退出的进程号")
	return 0
}

func lockTestPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "linux" {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			return false
		}
		if lockTestStatZombie(string(stat)) {
			return false
		}
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func lockTestStatZombie(stat string) bool {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		return false
	}
	state := stat[end+2]
	return state == 'Z' || state == 'X' || state == 'x'
}

func lockTestHelperProcessIDs(dir string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	prefix := lockTestHelperDirEnv + "=" + dir
	var ids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		base := filepath.Join("/proc", entry.Name())
		env, err := os.ReadFile(filepath.Join(base, "environ"))
		if err != nil {
			continue
		}
		found := false
		for _, item := range bytes.Split(env, []byte{0}) {
			if string(item) == prefix {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil || lockTestStatZombie(string(stat)) {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(base, "cmdline"))
		if err != nil || !bytes.Contains(cmdline, []byte("TestLockHelperProcess")) {
			continue
		}
		ids = append(ids, pid)
	}
	return ids
}

type lockTestSnapshotEntry struct {
	name string
	mode os.FileMode
	data string
}

func lockTestSnapshotDir(t *testing.T, dir string) []lockTestSnapshotEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	out := make([]lockTestSnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", entry.Name(), err)
		}
		snapshot := lockTestSnapshotEntry{name: entry.Name(), mode: info.Mode().Perm()}
		if !info.IsDir() {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", entry.Name(), err)
			}
			snapshot.data = string(data)
		}
		out = append(out, snapshot)
	}
	return out
}

func lockTestCompareSnapshots(t *testing.T, before, after []lockTestSnapshotEntry) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("目录项数量变了：%d -> %d（%v -> %v）", len(before), len(after), before, after)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("目录项 %q 变了：%+v -> %+v", before[i].name, before[i], after[i])
		}
	}
}

func lockTestParse(t *testing.T, raw []byte) lockTestContent {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("解析锁文件 JSON %q：%v", raw, err)
	}
	if len(keys) != 3 {
		t.Fatalf("锁文件有 %d 个字段，想要 3 个：%s", len(keys), raw)
	}
	for _, key := range []string{"pid", "started_at", "address"} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("锁文件缺少字段 %q：%s", key, raw)
		}
	}
	var content lockTestContent
	if err := json.Unmarshal(raw, &content); err != nil {
		t.Fatalf("解析锁文件字段 %q：%v", raw, err)
	}
	return content
}

func lockTestHoldFile(t *testing.T, path, content string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	if content != "" {
		if _, err := f.WriteAt([]byte(content), 0); err != nil {
			_ = f.Close()
			t.Fatalf("write lock file: %v", err)
		}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatalf("flock: %v", err)
	}
	t.Cleanup(func() {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
			t.Errorf("unlock: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Errorf("close lock: %v", err)
		}
	})
	return f
}
