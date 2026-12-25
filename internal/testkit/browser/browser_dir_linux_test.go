//go:build linux

package browser

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const (
	deathSignalHelperEnv = "DEVFLOW_TEST_BROWSER_DEATH_SIGNAL_HELPER"
	deathSignalRecordEnv = "DEVFLOW_TEST_BROWSER_DEATH_SIGNAL_RECORD"
)

// mainThreadDeathSignal is the parent-death signal of this process, read during initialization because Linux keeps it per thread and clears it for threads the Go runtime starts later.
var mainThreadDeathSignal, mainThreadDeathSignalErr = func() (int32, error) {
	var sig int32
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_GET_PDEATHSIG, uintptr(unsafe.Pointer(&sig)), 0); errno != 0 {
		return 0, errno
	}
	return sig, nil
}()

// TestBrowserDeathSignalHelperProcess records the parent-death signal of its process when started as the stub browser of TestBrowserProcessGetsParentDeathSignal.
func TestBrowserDeathSignalHelperProcess(t *testing.T) {
	record := os.Getenv(deathSignalRecordEnv)
	if record == "" {
		t.Skip("only runs as the stub browser of TestBrowserProcessGetsParentDeathSignal")
	}
	if mainThreadDeathSignalErr != nil {
		t.Fatalf("prctl(PR_GET_PDEATHSIG): %v", mainThreadDeathSignalErr)
	}
	if err := os.WriteFile(record, []byte(strconv.Itoa(int(mainThreadDeathSignal))), 0o600); err != nil {
		t.Fatalf("failed to record the parent-death signal: %v", err)
	}
}

// TestBrowserProcessGetsParentDeathSignal checks that the browser process starts with SIGKILL as its parent-death signal.
func TestBrowserProcessGetsParentDeathSignal(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("failed to find the test executable: %v", err)
	}
	record := filepath.Join(t.TempDir(), "signal")
	script := writeScript(t, "death-signal-browser", "#!/bin/sh\nexec \"$"+deathSignalHelperEnv+"\" '-test.run=^TestBrowserDeathSignalHelperProcess$'\n")
	t.Setenv(deathSignalHelperEnv, exe)
	t.Setenv(deathSignalRecordEnv, record)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	callNewExpectingFatal(t)
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("stub browser did not record its parent-death signal: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != strconv.Itoa(int(syscall.SIGKILL)) {
		t.Errorf("browser process parent-death signal = %s, want %d (SIGKILL)", got, int(syscall.SIGKILL))
	}
}

// newRecorded calls New with rt and fails t with New's message when New fails.
func newRecorded(t *testing.T, rt *recordingTB) context.Context {
	t.Helper()
	var (
		ctx       context.Context
		recovered any
	)
	func() {
		defer func() {
			recovered = recover()
		}()
		ctx = New(rt)
	}()
	if stopped, ok := recovered.(fatalStop); ok {
		t.Fatal(stopped.message)
	} else if recovered != nil {
		panic(recovered)
	}
	return ctx
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// findSocket returns the path of the first Unix socket named name under dir, or "" when there is none.
func findSocket(dir, name string) string {
	found := ""
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Name() == name && d.Type()&fs.ModeSocket != 0 {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// TestBrowserFilesStayInBrowserDir checks that a running browser keeps its files, its singleton socket included, in its browser directory and that closing it leaves TMPDIR empty.
func TestBrowserFilesStayInBrowserDir(t *testing.T) {
	long := useLongTempDir(t)
	rt := newRecordingTB(t)
	defer rt.runCleanups()
	newRecorded(t, rt)
	dir := currentSharedUserDataDir(t)
	names := dirNames(t, long)
	socket := findSocket(dir, "SingletonSocket")
	if !slices.Equal(names, []string{filepath.Base(dir)}) || socket == "" {
		t.Errorf("while the browser runs, %s holds %v and the SingletonSocket socket under %s is %q; want only the browser directory, holding the socket", long, names, dir, socket)
	}
	rt.runCleanups()
	if names := dirNames(t, long); len(names) != 0 {
		t.Errorf("%s holds %v after the browser closed, want nothing", long, names)
	}
}

// chromiumEntries returns the names in dir that Chromium gives its singleton directories and shared memory files.
func chromiumEntries(t *testing.T, dir string) map[string]bool {
	t.Helper()
	found := make(map[string]bool)
	for _, name := range dirNames(t, dir) {
		if strings.HasPrefix(name, "org.chromium.Chromium.") || strings.HasPrefix(name, ".org.chromium.Chromium.") {
			found[name] = true
		}
	}
	return found
}

// TestKilledBrowserLeavesNothingInTempDir checks that a browser killed while a test uses it leaves nothing in TMPDIR once its unexpected exit is handled.
func TestKilledBrowserLeavesNothingInTempDir(t *testing.T) {
	tmp := os.TempDir()
	// Other test processes can share TMPDIR, so only the names Chromium uses are compared.
	before := chromiumEntries(t, tmp)
	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := newRecorded(t, rt)
	dir := currentSharedUserDataDir(t)
	if err := browserProcess(t, ctx).Kill(); err != nil {
		t.Fatalf("failed to kill browser process: %v", err)
	}
	rt.waitErrorContaining(t, "browser process exited unexpectedly")
	waitForExitingWithin(t, 30*time.Second)
	var left []string
	for name := range chromiumEntries(t, tmp) {
		if !before[name] {
			left = append(left, filepath.Join(tmp, name))
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		left = append(left, dir)
	}
	if len(left) != 0 {
		t.Errorf("killed browser left %v", left)
	}
}

// TestBrowserLeavesConfigHomeEmpty checks that a browser started and closed by a test writes nothing to the test process's XDG_CONFIG_HOME.
func TestBrowserLeavesConfigHomeEmpty(t *testing.T) {
	tmp := t.TempDir()
	config := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_CONFIG_HOME", config)
	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := newRecorded(t, rt)
	if dir := currentSharedUserDataDir(t); filepath.Dir(dir) != tmp {
		t.Fatalf("browser directory %q is not a new directory in %q", dir, tmp)
	}
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Fatalf("browser computed 1+1 = %d", got)
	}
	rt.runCleanups()
	if names := dirNames(t, config); len(names) != 0 {
		t.Errorf("browser wrote %v to XDG_CONFIG_HOME %s, want it to stay empty", names, config)
	}
}

// processesNaming returns the command lines, by pid, of the other processes whose arguments name dir or a path under it.
func processesNaming(dir string) map[int]string {
	found := make(map[int]string)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return found
	}
	self := os.Getpid()
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(strings.TrimRight(string(data), "\x00"), "\x00", " ")
		if namesDir(cmdline, dir) {
			found[pid] = cmdline
		}
	}
	return found
}

// namesDir reports whether s contains dir followed by the end of s, a slash or a space.
func namesDir(s, dir string) bool {
	for rest := s; ; {
		i := strings.Index(rest, dir)
		if i < 0 {
			return false
		}
		rest = rest[i+len(dir):]
		if rest == "" || rest[0] == '/' || rest[0] == ' ' {
			return true
		}
	}
}

func waitForExitingWithin(t *testing.T, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		waitForExiting()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("browser exit handling did not finish within %v", limit)
	}
}

// TestNoProcessNamesBrowserDirAfterExit checks that no process naming the browser directory on its command line outlives a browser that closes or is killed.
func TestNoProcessNamesBrowserDirAfterExit(t *testing.T) {
	for _, tc := range []struct {
		name string
		kill bool
	}{
		{"closed", false},
		{"killed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := newRecordingTB(t)
			defer rt.runCleanups()
			ctx := newRecorded(t, rt)
			dir := currentSharedUserDataDir(t)
			t.Cleanup(func() {
				for pid := range processesNaming(dir) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			// Stopping the processes without --user-data-dir, such as the crashpad handler, keeps them from exiting on their own before the check.
			for pid, cmdline := range processesNaming(dir) {
				if !strings.Contains(cmdline, "--user-data-dir=") {
					_ = syscall.Kill(pid, syscall.SIGSTOP)
				}
			}
			if tc.kill {
				if err := browserProcess(t, ctx).Kill(); err != nil {
					t.Fatalf("failed to kill browser process: %v", err)
				}
				rt.waitErrorContaining(t, "browser process exited unexpectedly")
				waitForExitingWithin(t, 30*time.Second)
			} else {
				rt.runCleanups()
			}
			if left := processesNaming(dir); len(left) != 0 {
				t.Errorf("processes naming %s outlived the browser: %v", dir, left)
			}
		})
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startShutdownHelper starts TestBrowserShutdownHelperProcess with title as argv[0], waits until it is ready and returns a channel that receives the result of its Wait.
func startShutdownHelper(t *testing.T, exe, title string) <-chan error {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := &exec.Cmd{
		Path: exe,
		Args: []string{title, "-test.run=^TestBrowserShutdownHelperProcess$"},
		Env:  append(os.Environ(), "DEVFLOW_TEST_BROWSER_HELPER=1", "DEVFLOW_TEST_BROWSER_READY="+ready),
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start helper process %q: %v", title, err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	waitForFile(t, ready)
	return exited
}

// TestKillLeftoversFindsRewrittenCommandLines checks that killLeftovers ends a process whose arguments are rewritten into one space-separated string naming the directory, and not one naming a longer directory.
func TestKillLeftoversFindsRewrittenCommandLines(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("failed to find the test executable: %v", err)
	}
	dir := t.TempDir()
	named := startShutdownHelper(t, exe, "fake --type=renderer --user-data-dir="+dir+" --x")
	longer := startShutdownHelper(t, exe, "fake --type=renderer --user-data-dir="+dir+"X --x")
	killLeftovers(dir)
	select {
	case err := <-named:
		var exitErr *exec.ExitError
		killed := false
		if errors.As(err, &exitErr) {
			status, isStatus := exitErr.Sys().(syscall.WaitStatus)
			killed = isStatus && status.Signaled() && status.Signal() == syscall.SIGKILL
		}
		if !killed {
			t.Errorf("process naming %s ended with %v, want SIGKILL", dir, err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("process naming %s in a rewritten command line is still running after killLeftovers", dir)
	}
	select {
	case err := <-longer:
		t.Errorf("process naming %sX ended with %v, want it left running", dir, err)
	default:
	}
}
