package browser

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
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
)

const (
	cleanupHelperEnv     = "DEVFLOW_TEST_BROWSER_CLEANUP_HELPER"
	cleanupScenarioEnv   = "DEVFLOW_TEST_BROWSER_CLEANUP_SCENARIO"
	cleanupSyncFDEnv     = "DEVFLOW_TEST_BROWSER_CLEANUP_SYNC_FD"
	cleanupSyncFD        = 3
	cleanupHelperTimeout = 2 * time.Minute
)

func TestMain(m *testing.M) {
	if os.Getenv(cleanupHelperEnv) != "" {
		os.Exit(Main(m))
	}
	os.Exit(m.Run())
}

// TestBrowserCleanupHelperProcess runs one cleanup scenario inside a fresh test process started by the cleanup tests below.
func TestBrowserCleanupHelperProcess(t *testing.T) {
	scenario := os.Getenv(cleanupScenarioEnv)
	if scenario == "" {
		t.Skip("only runs as the helper process for browser cleanup tests")
	}
	syncFile := openCleanupSyncFile(t)
	defer syncFile.Close()
	switch scenario {
	case "failed":
		cleanupHelperFailedTest(t, syncFile)
	case "keep-outstanding":
		cleanupHelperKeepOutstanding(t, syncFile)
	case "unexpected-exit":
		cleanupHelperUnexpectedExit(t, syncFile)
	default:
		t.Fatalf("unknown cleanup helper scenario %q", scenario)
	}
}

func openCleanupSyncFile(t *testing.T) *os.File {
	t.Helper()
	fd, err := strconv.Atoi(os.Getenv(cleanupSyncFDEnv))
	if err != nil {
		t.Fatalf("invalid cleanup sync fd: %v", err)
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), "cleanup-sync")
}

func writeCleanupSyncLine(t *testing.T, file *os.File, format string, args ...any) {
	t.Helper()
	if _, err := fmt.Fprintf(file, format+"\n", args...); err != nil {
		t.Fatalf("failed to write cleanup sync line: %v", err)
	}
}

func cleanupHelperFailedTest(t *testing.T, syncFile *os.File) {
	ctx := New(t)
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Fatalf("shared browser computed 1+1 = %d", got)
	}
	pid := browserProcess(t, ctx).Pid
	dir := currentSharedUserDataDir(t)
	writeCleanupSyncLine(t, syncFile, "ready\t%d\t%s", pid, dir)
	panic("intentional cleanup helper failure")
}

func cleanupHelperKeepOutstanding(t *testing.T, syncFile *os.File) {
	closeKept := keepOpen()
	rt := newRecordingTB(t)
	ctx := New(rt)
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Fatalf("shared browser computed 1+1 = %d", got)
	}
	pid := browserProcess(t, ctx).Pid
	dir := currentSharedUserDataDir(t)
	writeCleanupSyncLine(t, syncFile, "ready\t%d\t%s", pid, dir)

	// Keep the recordingTB cleanup unrun so its page stays an outstanding user while the kept process is closed repeatedly.
	for i := 0; i < 2; i++ {
		var (
			closeErr  error
			recovered any
		)
		func() {
			defer func() {
				recovered = recover()
			}()
			closeErr = closeKept()
		}()
		if recovered != nil {
			t.Fatalf("kept browser close call %d panicked: %v", i+1, recovered)
		}
		if closeErr == nil {
			t.Fatalf("kept browser close call %d returned nil error while a test context still uses the browser", i+1)
		}
	}
	writeCleanupSyncLine(t, syncFile, "closed")
}

// blockingReportTB records the browser exit report and then waits for release, so Main's close runs while the unexpected-exit handler is still in flight.
type blockingReportTB struct {
	*recordingTB
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func newBlockingReportTB(t *testing.T, release <-chan struct{}) *blockingReportTB {
	return &blockingReportTB{
		recordingTB: newRecordingTB(t),
		entered:     make(chan struct{}),
		release:     release,
	}
}

func (b *blockingReportTB) Errorf(format string, args ...any) {
	b.recordingTB.Errorf(format, args...)
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
}

func cleanupHelperUnexpectedExit(t *testing.T, syncFile *os.File) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseReport := func() {
		releaseOnce.Do(func() {
			close(release)
		})
	}
	// The report is released when Main's close clears keep, so the handler stays in flight across the Main close path.
	go func() {
		for {
			sharedBrowser.mu.Lock()
			keep := sharedBrowser.keep
			sharedBrowser.mu.Unlock()
			if !keep {
				releaseReport()
				return
			}
			runtime.Gosched()
		}
	}()

	btb := newBlockingReportTB(t, release)
	ctx := New(btb)
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Fatalf("shared browser computed 1+1 = %d", got)
	}
	proc := browserProcess(t, ctx)
	pid := proc.Pid
	dir := currentSharedUserDataDir(t)
	writeCleanupSyncLine(t, syncFile, "ready\t%d\t%s", pid, dir)
	if err := proc.Kill(); err != nil {
		t.Fatalf("failed to kill shared browser process: %v", err)
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-btb.entered:
	case <-timer.C:
		t.Fatal("browser exit report did not reach the test")
	}
	reported := false
	for _, msg := range btb.errorsSnapshot() {
		if strings.Contains(msg, "browser process exited unexpectedly") {
			reported = true
			break
		}
	}
	if !reported {
		t.Fatalf("browser exit report is missing from errors: %v", btb.errorsSnapshot())
	}
	writeCleanupSyncLine(t, syncFile, "reported")
	// Return while the unexpected-exit handler is still blocked in Errorf; Main calls close after this test ends.
}

type cleanupHelperRun struct {
	lines    []string
	output   string
	exitCode int
}

func runCleanupHelper(t *testing.T, scenario string) cleanupHelperRun {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create cleanup sync pipe: %v", err)
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), cleanupHelperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBrowserCleanupHelperProcess$")
	cmd.Env = append(os.Environ(),
		cleanupHelperEnv+"=1",
		cleanupScenarioEnv+"="+scenario,
		cleanupSyncFDEnv+"="+strconv.Itoa(cleanupSyncFD),
	)
	cmd.ExtraFiles = []*os.File{w}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		w.Close()
		t.Fatalf("failed to start cleanup helper %s: %v", scenario, err)
	}
	w.Close()
	var run cleanupHelperRun
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		run.lines = append(run.lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.Errorf("reading cleanup helper %s sync output: %v", scenario, err)
	}
	waitErr := cmd.Wait()
	run.output = output.String()
	if ctx.Err() != nil {
		t.Fatalf("cleanup helper %s did not finish: %v\n%s", scenario, ctx.Err(), run.output)
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("waiting for cleanup helper %s: %v\n%s", scenario, waitErr, run.output)
		}
		run.exitCode = exitErr.ExitCode()
	}
	return run
}

func (r cleanupHelperRun) hasLine(want string) bool {
	for _, line := range r.lines {
		if line == want {
			return true
		}
	}
	return false
}

type cleanupHelperInfo struct {
	pid int
	dir string
}

func parseCleanupHelperReady(t *testing.T, run cleanupHelperRun) cleanupHelperInfo {
	t.Helper()
	for _, line := range run.lines {
		if !strings.HasPrefix(line, "ready\t") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			t.Fatalf("malformed ready line %q", line)
		}
		pid, err := strconv.Atoi(parts[1])
		if err != nil || pid <= 0 {
			t.Fatalf("malformed browser pid in ready line %q: %v", line, err)
		}
		dir := parts[2]
		if filepath.Clean(dir) != dir || !strings.HasPrefix(filepath.Base(dir), "devflow-test-browser-") {
			t.Fatalf("helper reported unexpected user data directory %q", dir)
		}
		return cleanupHelperInfo{pid: pid, dir: dir}
	}
	t.Fatalf("cleanup helper did not report a started browser; output:\n%s", run.output)
	return cleanupHelperInfo{}
}

func cleanupOwnedHelperBrowser(info cleanupHelperInfo) {
	if info.dir == "" {
		return
	}
	if _, err := os.Stat(info.dir); err == nil {
		killLeftovers(info.dir)
	}
	if processAlive(info.pid) {
		_ = syscall.Kill(info.pid, syscall.SIGKILL)
	}
	if info.dir != "" {
		_ = os.RemoveAll(info.dir)
	}
}

func assertCleanupHelperBrowserGone(t *testing.T, info cleanupHelperInfo) {
	t.Helper()
	if processAlive(info.pid) {
		t.Errorf("browser process %d is still running after the helper process exited", info.pid)
	}
	if _, err := os.Stat(info.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user data directory %q still exists after the helper process exited: %v", info.dir, err)
	}
}

// TestSharedBrowserCleansUpAfterFailedTest checks that a kept shared browser started by a test that panics is closed and its user data directory is removed.
func TestSharedBrowserCleansUpAfterFailedTest(t *testing.T) {
	sentinel, err := os.MkdirTemp("", "devflow-test-browser-sentinel-")
	if err != nil {
		t.Fatalf("failed to create sentinel directory: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(sentinel)
	})

	run := runCleanupHelper(t, "failed")
	info := parseCleanupHelperReady(t, run)
	t.Cleanup(func() {
		cleanupOwnedHelperBrowser(info)
	})
	if run.exitCode == 0 {
		t.Fatalf("failed-test helper unexpectedly passed; output:\n%s", run.output)
	}
	assertCleanupHelperBrowserGone(t, info)
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("unrelated directory %q was removed: %v", sentinel, err)
	}
}

// TestKeepCloseWithOutstandingUsersCleansUp checks that closing a kept browser with an unreleased user still stops the process and removes its directory, and that repeated closes do not panic.
func TestKeepCloseWithOutstandingUsersCleansUp(t *testing.T) {
	run := runCleanupHelper(t, "keep-outstanding")
	info := parseCleanupHelperReady(t, run)
	t.Cleanup(func() {
		cleanupOwnedHelperBrowser(info)
	})
	if run.exitCode != 0 {
		t.Fatalf("keep-outstanding helper failed with exit code %d; output:\n%s", run.exitCode, run.output)
	}
	if !run.hasLine("closed") {
		t.Fatalf("kept browser close calls did not finish; output:\n%s", run.output)
	}
	assertCleanupHelperBrowserGone(t, info)
}

// TestUnexpectedExitDuringMainCloseCleansUp checks that an unexpected browser exit reported while Main is closing still completes shutdown and removes the user data directory before the process exits.
func TestUnexpectedExitDuringMainCloseCleansUp(t *testing.T) {
	run := runCleanupHelper(t, "unexpected-exit")
	info := parseCleanupHelperReady(t, run)
	t.Cleanup(func() {
		cleanupOwnedHelperBrowser(info)
	})
	if run.exitCode != 0 {
		t.Fatalf("unexpected-exit helper failed with exit code %d; output:\n%s", run.exitCode, run.output)
	}
	if !run.hasLine("reported") {
		t.Fatalf("unexpected-exit helper did not receive the browser exit report; output:\n%s", run.output)
	}
	assertCleanupHelperBrowserGone(t, info)
}
