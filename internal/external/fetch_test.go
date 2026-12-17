package external

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
)

type fetchGate struct {
	start   *os.File
	release *os.File
	reader  *bufio.Reader
	logPath string
}

func newFetchGate(t *testing.T, f *fixture) *fetchGate {
	t.Helper()
	return newFetchGateMode(t, f, false)
}

func newSlowStopFetchGate(t *testing.T, f *fixture) *fetchGate {
	t.Helper()
	return newFetchGateMode(t, f, true)
}

func newFetchGateMode(t *testing.T, f *fixture, slowStop bool) *fetchGate {
	t.Helper()

	dir := t.TempDir()
	startPath := filepath.Join(dir, "start.fifo")
	releasePath := filepath.Join(dir, "release.fifo")
	logPath := filepath.Join(dir, "fetch.log")
	for _, path := range []string{startPath, releasePath} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatalf("create fifo %s: %v", path, err)
		}
	}
	startFile, err := os.OpenFile(startPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open start fifo: %v", err)
	}
	releaseFile, err := os.OpenFile(releasePath, os.O_RDWR, 0)
	if err != nil {
		startFile.Close()
		t.Fatalf("open release fifo: %v", err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		startFile.Close()
		releaseFile.Close()
		t.Fatalf("look up git: %v", err)
	}

	fetchBlock := "IFS= read -r _ < " + fetchShellQuote(releasePath)
	if slowStop {
		fetchBlock = "trap 'sleep 0.2; exit 143' TERM\n  while :; do sleep 30; done"
	}
	body := fmt.Sprintf(`#!/bin/sh
sub=
want=
dir=
for arg in "$@"; do
  if [ -n "$want" ]; then
    if [ "$want" = C ]; then dir=$arg; fi
    want=
    continue
  fi
  case "$arg" in
    -C) want=C; continue ;;
    -c) want=c; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = fetch ]; then
  printf '%%s\n' "$dir" >> %s
  printf '%%s\n' "$$" > %s
  %s
fi
exec %s "$@"
`, fetchShellQuote(logPath), fetchShellQuote(startPath), fetchBlock, fetchShellQuote(realGit))

	wrapper := filepath.Join(dir, "git")
	if err := os.WriteFile(wrapper, []byte(body), 0o700); err != nil {
		startFile.Close()
		releaseFile.Close()
		t.Fatalf("write fake git: %v", err)
	}
	f.M.git = git.New(git.Options{Git: wrapper, GH: f.Env.GH()})

	gate := &fetchGate{
		start:   startFile,
		release: releaseFile,
		reader:  bufio.NewReader(startFile),
		logPath: logPath,
	}
	t.Cleanup(func() {
		f.M.stopFetches()
		startFile.Close()
		releaseFile.Close()
	})
	return gate
}

func (g *fetchGate) nextPID(t *testing.T) int {
	t.Helper()
	type lineResult struct {
		line string
		err  error
	}
	lines := make(chan lineResult, 1)
	go func() {
		line, err := g.reader.ReadString('\n')
		lines <- lineResult{line: line, err: err}
	}()
	select {
	case res := <-lines:
		if res.err != nil {
			t.Fatalf("read fetch start: %v", res.err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(res.line))
		if err != nil {
			t.Fatalf("parse fetch pid %q: %v", res.line, err)
		}
		return pid
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for fetch to start")
		return 0
	}
}

func (g *fetchGate) releaseOne(t *testing.T) {
	t.Helper()
	if _, err := g.release.WriteString("go\n"); err != nil {
		t.Fatalf("release fetch: %v", err)
	}
}

func (g *fetchGate) logLines(t *testing.T) []string {
	t.Helper()
	return fetchReadLines(t, g.logPath)
}

func fetchReadLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func fetchShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func fetchCall(m *module, ctx context.Context, id ProjectID) <-chan error {
	result := make(chan error, 1)
	go func() {
		result <- m.fetchTarget(ctx, id)
	}()
	return result
}

func fetchResult(t *testing.T, what string, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func fetchQueuedCount(m *module, id ProjectID) int {
	m.fetchMu.Lock()
	q := m.fetches[id]
	m.fetchMu.Unlock()
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queued)
}

func fetchActiveWaiters(m *module, id ProjectID) int {
	m.fetchMu.Lock()
	q := m.fetches[id]
	m.fetchMu.Unlock()
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.run == nil {
		return 0
	}
	return len(q.run.waiters)
}

func fetchWaitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func fetchAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// TestFetchLaterCallWaitsForNewFetch checks that a caller arriving during a
// fetch waits for a new fetch and sees commits pushed after the first fetch
// read the remote.
func TestFetchLaterCallWaitsForNewFetch(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)
	clone := repo.Path()
	oldHead := repo.RemoteHeads()["main"]

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)
	second := fetchCall(f.M, context.Background(), project.ID)
	fetchWaitFor(t, "second caller queued", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 1
	})

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	got, err := repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("read origin/main: %v", err)
	}
	if strings.TrimSpace(got) != oldHead {
		t.Fatalf("origin/main after first fetch = %s, want %s", strings.TrimSpace(got), oldHead)
	}

	gate.nextPID(t)
	pusher := repo.Clone("pusher")
	pushed := repo.Commit(pusher, map[string]string{"pushed.txt": "content\n"})
	repo.Push(pusher, "main")

	got, err = repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("read origin/main before second fetch: %v", err)
	}
	if strings.TrimSpace(got) != oldHead {
		t.Fatalf("origin/main before second fetch = %s, want %s", strings.TrimSpace(got), oldHead)
	}

	gate.releaseOne(t)
	if fetchErr := fetchResult(t, "second fetch", second); fetchErr != nil {
		t.Fatalf("second fetchTarget: %v", fetchErr)
	}
	got, err = repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("read origin/main after second fetch: %v", err)
	}
	if strings.TrimSpace(got) != pushed {
		t.Fatalf("origin/main after second fetch = %s, want %s", strings.TrimSpace(got), pushed)
	}
	if _, err = repo.Git(clone, "cat-file", "-e", pushed+"^{commit}"); err != nil {
		t.Fatalf("pushed commit is not in clone: %v", err)
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchConcurrentCallersShareNextFetch checks that callers arriving while a
// fetch runs share one additional fetch.
func TestFetchConcurrentCallersShareNextFetch(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)

	const extra = 3
	results := make([]<-chan error, extra)
	for i := range results {
		results[i] = fetchCall(f.M, context.Background(), project.ID)
	}
	fetchWaitFor(t, "queued callers", func() bool {
		return fetchQueuedCount(f.M, project.ID) == extra
	})

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	gate.nextPID(t)
	gate.releaseOne(t)
	for i, result := range results {
		if err := fetchResult(t, fmt.Sprintf("queued caller %d", i), result); err != nil {
			t.Fatalf("queued caller %d: %v", i, err)
		}
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchProjectsRunInParallel checks that fetches of two projects do not
// wait for each other.
func TestFetchProjectsRunInParallel(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/one")
	f.Repo("example/two")
	one := f.Register("example/one")
	two := f.Register("example/two")
	gate := newFetchGate(t, f)

	resultOne := fetchCall(f.M, context.Background(), one.ID)
	pidOne := gate.nextPID(t)
	resultTwo := fetchCall(f.M, context.Background(), two.ID)
	pidTwo := gate.nextPID(t)
	if pidOne == pidTwo {
		t.Fatalf("both projects reported fetch pid %d", pidOne)
	}

	gate.releaseOne(t)
	var firstErr error
	remaining := resultOne
	remainingName := "project one"
	select {
	case err := <-resultOne:
		firstErr = err
		remaining = resultTwo
		remainingName = "project two"
	case err := <-resultTwo:
		firstErr = err
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for one project fetch")
	}
	if firstErr != nil {
		t.Fatalf("first finished project fetch: %v", firstErr)
	}
	gate.releaseOne(t)
	if err := fetchResult(t, remainingName, remaining); err != nil {
		t.Fatalf("%s fetch: %v", remainingName, err)
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchCanceledWaiterLeavesOthersWaiting checks that canceling one waiter
// does not cancel a shared fetch or another waiter.
func TestFetchCanceledWaiterLeavesOthersWaiting(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)
	cancelCtx, cancel := context.WithCancel(context.Background())
	remaining := fetchCall(f.M, context.Background(), project.ID)
	canceled := fetchCall(f.M, cancelCtx, project.ID)
	fetchWaitFor(t, "queued callers", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 2
	})

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	gate.nextPID(t)

	cancel()
	if err := fetchResult(t, "canceled waiter", canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
	}
	gate.releaseOne(t)
	if err := fetchResult(t, "remaining waiter", remaining); err != nil {
		t.Fatalf("remaining waiter: %v", err)
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchAllWaitersCanceledStopsChild checks that canceling every waiter
// cancels the fetch and ends its git child process.
func TestFetchAllWaitersCanceledStopsChild(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)
	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	waitA := fetchCall(f.M, ctxA, project.ID)
	waitB := fetchCall(f.M, ctxB, project.ID)
	fetchWaitFor(t, "queued callers", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 2
	})

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	pid := gate.nextPID(t)
	fetchWaitFor(t, "active waiters", func() bool {
		return fetchActiveWaiters(f.M, project.ID) == 2
	})
	if !fetchAlive(pid) {
		t.Fatalf("fetch process %d is not running", pid)
	}

	cancelA()
	if err := fetchResult(t, "first canceled waiter", waitA); !errors.Is(err, context.Canceled) {
		t.Fatalf("first canceled waiter error = %v, want context.Canceled", err)
	}
	if !fetchAlive(pid) {
		t.Errorf("fetch process %d ended while another waiter remained", pid)
	}
	cancelB()
	if err := fetchResult(t, "second canceled waiter", waitB); !errors.Is(err, context.Canceled) {
		t.Fatalf("second canceled waiter error = %v, want context.Canceled", err)
	}
	if fetchAlive(pid) {
		t.Errorf("fetch process %d is still running after all waiters canceled", pid)
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchCanceledLastWaiterRestartsQueuedCaller checks that canceling the
// only waiter of a fetch stops it even when another caller is queued, and the
// queued caller starts a fresh fetch.
func TestFetchCanceledLastWaiterRestartsQueuedCaller(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	first := fetchCall(f.M, ctx, project.ID)
	firstPID := gate.nextPID(t)
	queued := fetchCall(f.M, context.Background(), project.ID)
	fetchWaitFor(t, "queued caller", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 1
	})

	cancel()
	if err := fetchResult(t, "canceled first caller", first); !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller error = %v, want context.Canceled", err)
	}
	if fetchAlive(firstPID) {
		t.Errorf("first fetch process %d is still running after its last waiter canceled", firstPID)
	}
	secondPID := gate.nextPID(t)
	if secondPID == firstPID {
		t.Fatalf("queued caller reused first fetch pid %d", firstPID)
	}
	gate.releaseOne(t)
	if err := fetchResult(t, "queued caller fetch", queued); err != nil {
		t.Fatalf("queued caller fetch: %v", err)
	}
	if got := len(gate.logLines(t)); got != 2 {
		t.Errorf("fetch invocations = %d, want 2", got)
	}
}

// TestFetchTimesOutAfterTwoMinutes checks that a fetch stops after two minutes
// on the injected clock and ends its git child process.
func TestFetchTimesOutAfterTwoMinutes(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")
	gate := newFetchGate(t, f)
	drainClockWaiters(t, f)

	result := fetchCall(f.M, context.Background(), project.ID)
	pid := gate.nextPID(t)
	if !fetchAlive(pid) {
		t.Fatalf("fetch process %d is not running", pid)
	}

	before := f.Clock.Waiters()
	if before != 1 {
		t.Fatalf("fetch registered %d deadline waiters, want 1", before)
	}
	f.Clock.Advance(2*time.Minute - time.Second)
	if got := f.Clock.Waiters(); got != before {
		t.Errorf("clock waiters one second before the fetch limit = %d, want %d", got, before)
	}
	select {
	case err := <-result:
		t.Fatalf("fetch returned before two minutes: %v", err)
	default:
	}
	f.Clock.Advance(time.Second)
	err := fetchResult(t, "timed out fetch", result)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed out fetch error = %v, want context.DeadlineExceeded", err)
	}
	if fetchAlive(pid) {
		t.Errorf("fetch process %d is still running after timeout", pid)
	}
	if got := len(gate.logLines(t)); got != 1 {
		t.Errorf("fetch invocations = %d, want 1", got)
	}
}

// TestFetchStopFetches checks that Module Stop cancels fetches, waits for git
// children, and makes later fetchTarget calls fail.
func TestFetchStopFetches(t *testing.T) {
	t.Run("before any fetch", func(t *testing.T) {
		m := &module{}
		m.stopFetches()
		m.stopFetches()
		err := m.fetchTarget(context.Background(), 1)
		if code, ok := apperr.CodeOf(err); !ok || code != apperr.Stopping {
			t.Fatalf("fetchTarget after stop error = %v, want stopping", err)
		}
	})

	t.Run("cancels fetch and rejects later calls", func(t *testing.T) {
		f := newFixture(t)
		f.Repo("example/app")
		project := f.Register("example/app")
		gate := newSlowStopFetchGate(t, f)

		first := fetchCall(f.M, context.Background(), project.ID)
		pid := gate.nextPID(t)
		queued := fetchCall(f.M, context.Background(), project.ID)
		fetchWaitFor(t, "queued caller", func() bool {
			return fetchQueuedCount(f.M, project.ID) == 1
		})

		decl := Module(Options{})
		if decl.Stop == nil {
			t.Fatal("Module Stop is nil")
		}
		if err := decl.Stop(t.Context(), nil, nil); err != nil {
			t.Fatalf("Stop with nil instance: %v", err)
		}
		stopDone := make(chan error, 1)
		go func() {
			stopDone <- decl.Stop(t.Context(), nil, f.M)
		}()
		select {
		case err := <-stopDone:
			if err != nil {
				t.Fatalf("Module Stop: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for Module Stop")
		}

		if fetchAlive(pid) {
			t.Errorf("fetch process %d is still running when Stop returned", pid)
		}
		if err := fetchResult(t, "running fetch after stop", first); err == nil {
			t.Fatal("running fetch returned nil after stop")
		}
		err := fetchResult(t, "queued fetch after stop", queued)
		if code, ok := apperr.CodeOf(err); !ok || code != apperr.Stopping {
			t.Errorf("queued fetch error = %v, want stopping", err)
		}
		if fetchAlive(pid) {
			t.Errorf("fetch process %d is still running after stop", pid)
		}

		f.M.stopFetches()
		if got := len(gate.logLines(t)); got != 1 {
			t.Errorf("fetch invocations = %d, want 1", got)
		}
		later := fetchCall(f.M, context.Background(), project.ID)
		err = fetchResult(t, "later fetch", later)
		if code, ok := apperr.CodeOf(err); !ok || code != apperr.Stopping {
			t.Fatalf("later fetch error = %v, want stopping", err)
		}
		if got := len(gate.logLines(t)); got != 1 {
			t.Errorf("later fetch started git: invocations = %d", got)
		}
	})
}

// TestFetchGitFailureReturnsGitError checks that a git failure is returned
// unchanged with git's error text.
func TestFetchGitFailureReturnsGitError(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	project := f.Register("example/app")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "fetch.log")
	script := filepath.Join(t.TempDir(), "git")
	body := fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    want=
    continue
  fi
  case "$arg" in
    -C|-c) want=skip; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = fetch ]; then
  printf 'fetch\n' >> %s
  printf 'fatal: simulated fetch failure\n' >&2
  exit 128
fi
exec %s "$@"
`, fetchShellQuote(logPath), fetchShellQuote(realGit))
	if writeErr := os.WriteFile(script, []byte(body), 0o700); writeErr != nil {
		t.Fatalf("write fake git: %v", writeErr)
	}
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

	err = f.M.fetchTarget(t.Context(), project.ID)
	const stderr = "fatal: simulated fetch failure\n"
	want := fmt.Sprintf("command git failed (exit code %d): %s", 128, stderr)
	if err == nil {
		t.Fatal("fetchTarget succeeded, want git error")
	}
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	var exitErr *git.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error %v is not *git.ExitError", err)
	}
	if exitErr.Code != 128 || exitErr.Stderr != stderr {
		t.Errorf("exit error = %+v, want code 128 and stderr %q", exitErr, stderr)
	}
	if got := len(fetchReadLines(t, logPath)); got != 1 {
		t.Errorf("fetch invocations = %d, want 1", got)
	}
}

// TestFetchEmptyRegisteredClone checks a project whose registered clone moved
// to another project fails with the registration sentence and no other clone
// paths or project IDs.
func TestFetchEmptyRegisteredClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/fetch-empty"
	project := f.Register(projectName)
	repo := f.Repo(projectName)
	registered := repo.Path()
	other := repo.Clone("fetch-empty/other")
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	const receiverName = "example/fetch-empty-receiver"
	receiver := f.Register(receiverName)
	if err := f.M.AddClone(f.DB, receiver.ID, registered); err != nil {
		t.Fatalf("AddClone registered path to receiver: %v", err)
	}

	err := f.M.fetchTarget(t.Context(), project.ID)
	appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
	const want = "the registered clone already belongs to another project; register it again with a new path"
	if appErr.Detail != want {
		t.Errorf("detail = %q, want %q", appErr.Detail, want)
	}
	if strings.Contains(appErr.Detail, other) || strings.Contains(appErr.Detail, "fetch-empty-receiver") {
		t.Errorf("detail = %q, must not name another clone or project", appErr.Detail)
	}
}

// TestFetchReadsRegistrationAtStart checks that each fetch reads the
// registered clone when that fetch starts.
func TestFetchReadsRegistrationAtStart(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	project := f.Register("example/app")
	secondClone := repo.Clone("second")
	gate := newFetchGate(t, f)
	firstClone := repo.Path()

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)
	second := fetchCall(f.M, context.Background(), project.ID)
	fetchWaitFor(t, "second caller queued", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 1
	})

	if _, err := f.M.Register(t.Context(), secondClone, ""); err != nil {
		t.Fatalf("Register with second clone: %v", err)
	}

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	gate.nextPID(t)
	gate.releaseOne(t)
	if err := fetchResult(t, "second fetch", second); err != nil {
		t.Fatalf("second fetchTarget: %v", err)
	}
	dirs := gate.logLines(t)
	if len(dirs) != 2 {
		t.Fatalf("fetch log lines = %d, want 2", len(dirs))
	}
	if got := filepath.Clean(strings.TrimSpace(dirs[0])); got != filepath.Clean(firstClone) {
		t.Errorf("first fetch clone = %s, want %s", got, firstClone)
	}
	if got := filepath.Clean(strings.TrimSpace(dirs[1])); got != filepath.Clean(secondClone) {
		t.Errorf("second fetch clone = %s, want %s", got, secondClone)
	}
}
