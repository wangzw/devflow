//go:build perf

package perf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const sharedBookTestName = "perf-shared-full-book"

// sharedTestTB adapts one *testing.T for a Full book that outlives the first
// test that builds it. Harness cleanup and temporary directories belong to
// TestMain instead of the first test.
type sharedTestTB struct {
	testing.TB

	mu          sync.Mutex
	current     testing.TB
	cleanups    []func()
	cleanupsRan bool
	failed      bool
	name        string
}

var _ testing.TB = (*sharedTestTB)(nil)

func (s *sharedTestTB) setCurrent(t testing.TB) {
	s.mu.Lock()
	previous := s.current
	s.current = t
	s.mu.Unlock()
	t.Cleanup(func() {
		s.mu.Lock()
		if s.current == t {
			s.current = previous
		}
		s.mu.Unlock()
	})
}

func (s *sharedTestTB) currentTB() testing.TB {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *sharedTestTB) markFailed() {
	s.mu.Lock()
	s.failed = true
	s.mu.Unlock()
}

func (s *sharedTestTB) emitted(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "perf shared fixture: %s\n", fmt.Sprintf(format, args...))
}

func (s *sharedTestTB) ArtifactDir() string {
	if cur := s.currentTB(); cur != nil {
		return cur.ArtifactDir()
	}
	return s.TempDir()
}

func (s *sharedTestTB) Attr(key, value string) {
	if cur := s.currentTB(); cur != nil {
		cur.Attr(key, value)
	}
}

func (s *sharedTestTB) Cleanup(f func()) {
	s.mu.Lock()
	s.cleanups = append(s.cleanups, f)
	s.mu.Unlock()
}

func (s *sharedTestTB) Error(args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Error(args...)
		return
	}
	s.markFailed()
	s.emitted("%s", fmt.Sprint(args...))
}

func (s *sharedTestTB) Errorf(format string, args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Errorf(format, args...)
		return
	}
	s.markFailed()
	s.emitted(format, args...)
}

func (s *sharedTestTB) Fail() {
	if cur := s.currentTB(); cur != nil {
		cur.Fail()
		return
	}
	s.markFailed()
}

func (s *sharedTestTB) FailNow() {
	if cur := s.currentTB(); cur != nil {
		cur.FailNow()
		return
	}
	s.markFailed()
	runtime.Goexit()
}

func (s *sharedTestTB) Failed() bool {
	s.mu.Lock()
	failed := s.failed
	s.mu.Unlock()
	if cur := s.currentTB(); cur != nil && cur.Failed() {
		return true
	}
	return failed
}

func (s *sharedTestTB) Fatal(args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Fatal(args...)
		return
	}
	s.markFailed()
	s.emitted("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (s *sharedTestTB) Fatalf(format string, args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Fatalf(format, args...)
		return
	}
	s.markFailed()
	s.emitted(format, args...)
	runtime.Goexit()
}

func (s *sharedTestTB) Helper() {
	if cur := s.currentTB(); cur != nil {
		cur.Helper()
	}
}

func (s *sharedTestTB) Log(args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Log(args...)
	}
}

func (s *sharedTestTB) Logf(format string, args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Logf(format, args...)
		return
	}
	s.emitted(format, args...)
}

func (s *sharedTestTB) Name() string {
	if s.name != "" {
		return s.name
	}
	return sharedBookTestName
}

func (s *sharedTestTB) Setenv(key, value string) {
	old, had := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		s.Fatalf("perf: setting %s: %v", key, err)
		return
	}
	s.Cleanup(func() {
		var err error
		if had {
			err = os.Setenv(key, old)
		} else {
			err = os.Unsetenv(key)
		}
		if err != nil {
			s.Errorf("perf: restoring %s: %v", key, err)
		}
	})
}

func (s *sharedTestTB) Chdir(dir string) {
	old, err := os.Getwd()
	if err != nil {
		s.Fatalf("perf: reading working directory: %v", err)
		return
	}
	if err := os.Chdir(dir); err != nil {
		s.Fatalf("perf: changing directory to %s: %v", dir, err)
		return
	}
	s.Cleanup(func() {
		if err := os.Chdir(old); err != nil {
			s.Errorf("perf: restoring working directory %s: %v", old, err)
		}
	})
}

func (s *sharedTestTB) Skip(args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Skip(args...)
		return
	}
	runtime.Goexit()
}

func (s *sharedTestTB) SkipNow() {
	if cur := s.currentTB(); cur != nil {
		cur.SkipNow()
		return
	}
	runtime.Goexit()
}

func (s *sharedTestTB) Skipf(format string, args ...any) {
	if cur := s.currentTB(); cur != nil {
		cur.Skipf(format, args...)
		return
	}
	runtime.Goexit()
}

func (s *sharedTestTB) Skipped() bool {
	if cur := s.currentTB(); cur != nil {
		return cur.Skipped()
	}
	return false
}

func (s *sharedTestTB) TempDir() string {
	dir, err := os.MkdirTemp("", "devflow-perf-")
	if err != nil {
		s.Fatalf("perf: creating shared temporary directory: %v", err)
		return ""
	}
	s.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (s *sharedTestTB) Context() context.Context {
	if cur := s.currentTB(); cur != nil {
		return cur.Context()
	}
	return context.Background()
}

func (s *sharedTestTB) Output() io.Writer {
	if cur := s.currentTB(); cur != nil {
		return cur.Output()
	}
	return os.Stderr
}

func (s *sharedTestTB) runCleanups() {
	s.mu.Lock()
	if s.cleanupsRan {
		s.mu.Unlock()
		return
	}
	s.cleanupsRan = true
	cleanups := append([]func(){}, s.cleanups...)
	s.cleanups = nil
	s.current = nil
	s.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

var sharedFull struct {
	mu        sync.Mutex
	attempted bool
	book      *Book
	baseline  *sharedBookBaseline
	tb        sharedTestTB
	failed    bool
}

func sharedExitCode(runCode int, fixtureFailed bool) int {
	if runCode != 0 {
		return runCode
	}
	if fixtureFailed {
		return 1
	}
	return 0
}

func sharedFixtureFailed(sharedFailed bool, tb *sharedTestTB) bool {
	return sharedFailed || tb.Failed()
}

func TestMain(m *testing.M) {
	code := m.Run()
	if code != 0 {
		sharedFull.mu.Lock()
		sharedFull.failed = true
		sharedFull.mu.Unlock()
	}
	sharedFull.tb.runCleanups()
	sharedFull.mu.Lock()
	failed := sharedFull.failed
	sharedFull.mu.Unlock()
	os.Exit(sharedExitCode(code, sharedFixtureFailed(failed, &sharedFull.tb)))
}

// TestSharedExitCode checks that a fixture cleanup failure changes a zero run
// code to a nonzero exit code while a failing run keeps its code.
func TestSharedExitCode(t *testing.T) {
	tests := []struct {
		name     string
		runCode  int
		failed   bool
		wantCode int
	}{
		{name: "clean pass", runCode: 0, failed: false, wantCode: 0},
		{name: "cleanup failure", runCode: 0, failed: true, wantCode: 1},
		{name: "test failure", runCode: 2, failed: false, wantCode: 2},
		{name: "test and cleanup failure", runCode: 2, failed: true, wantCode: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sharedExitCode(tc.runCode, tc.failed); got != tc.wantCode {
				t.Errorf("sharedExitCode(%d, %v) = %d, want %d", tc.runCode, tc.failed, got, tc.wantCode)
			}
		})
	}
}

// TestSharedCleanupFailureChangesExit checks that an Errorf from a shared
// fixture cleanup makes the exit decision nonzero after runCleanups.
func TestSharedCleanupFailureChangesExit(t *testing.T) {
	tb := &sharedTestTB{name: "perf-shared-cleanup-failure-test"}
	ran := 0
	tb.Cleanup(func() {
		ran++
		tb.Errorf("injected cleanup failure")
	})
	if code := sharedExitCode(0, sharedFixtureFailed(false, tb)); code != 0 {
		t.Fatalf("exit decision before cleanup = %d, want 0", code)
	}
	tb.runCleanups()
	if ran != 1 {
		t.Fatalf("cleanup runs = %d, want 1", ran)
	}
	if code := sharedExitCode(0, sharedFixtureFailed(false, tb)); code == 0 {
		t.Fatal("exit decision after cleanup Errorf = 0, want nonzero")
	}
}

func restoreSharedFull(t *testing.T, book *Book, baseline *sharedBookBaseline) {
	t.Helper()
	if err := restoreSharedBookState(t, book, baseline); err != nil {
		t.Errorf("perf: restoring shared Full baseline: %v", err)
		return
	}
	checkFullBookBaseline(t, book, baseline)
}

// sharedFullBook builds the Full ledger once for the whole perf test process
// and reuses it across the dashboard, query and replay measurements, restoring
// the captured baseline after each test.
func sharedFullBook(t *testing.T) *Book {
	t.Helper()
	sharedFull.mu.Lock()
	if sharedFull.book != nil {
		book := sharedFull.book
		baseline := sharedFull.baseline
		sharedFull.mu.Unlock()
		sharedFull.tb.setCurrent(t)
		t.Cleanup(func() { restoreSharedFull(t, book, baseline) })
		checkFullBookBaseline(t, book, baseline)
		return book
	}
	if sharedFull.attempted {
		sharedFull.mu.Unlock()
		t.Fatal("perf: shared Full book build failed in an earlier test")
		return nil
	}
	sharedFull.attempted = true
	if sharedFull.tb.TB == nil {
		sharedFull.tb.TB = t
	}
	sharedFull.mu.Unlock()
	sharedFull.tb.setCurrent(t)
	book := Build(&sharedFull.tb, Full)
	snapshotPath := filepath.Join(sharedFull.tb.TempDir(), "baseline-state.db")
	baseline, err := captureSharedBookBaseline(t, book, snapshotPath)
	if err != nil {
		t.Fatalf("perf: capturing shared Full baseline: %v", err)
		return nil
	}
	if err := restoreSharedBookState(t, book, baseline); err != nil {
		t.Fatalf("perf: restoring shared Full baseline at start: %v", err)
		return nil
	}
	checkFullBookBaseline(t, book, baseline)
	sharedFull.mu.Lock()
	sharedFull.book = book
	sharedFull.baseline = baseline
	sharedFull.mu.Unlock()
	t.Cleanup(func() { restoreSharedFull(t, book, baseline) })
	return book
}

func runSharedTestTBAdapter(tb *sharedTestTB, build func() *Book) *Book {
	defer tb.runCleanups()
	return build()
}

// TestSharedTestTBAdapter checks that the shared test adapter builds a book
// and runs its cleanups.
func TestSharedTestTBAdapter(t *testing.T) {
	tb := &sharedTestTB{TB: t, name: "perf-shared-adapter-test"}
	tb.setCurrent(t)
	book := runSharedTestTBAdapter(tb, func() *Book {
		return Build(tb, Size{Projects: 2, Items: 40, Events: 200})
	})
	if len(book.Projects) != 2 {
		t.Fatalf("perf: shared adapter book has %d projects, want 2", len(book.Projects))
	}
	if tb.Failed() {
		t.Fatal("perf: shared adapter cleanup failed")
	}
}

// TestSharedAdapterCleansUpOnBuildFailure checks that a fatal failure inside
// the shared adapter build still runs cleanups, restores the environment and
// releases the service port.
func TestSharedAdapterCleansUpOnBuildFailure(t *testing.T) {
	const envKey = "DEVFLOW_SHARED_ADAPTER_FAILURE_TEST"
	original, hadOriginal := os.LookupEnv(envKey)
	t.Cleanup(func() {
		if hadOriginal {
			_ = os.Setenv(envKey, original)
		} else {
			_ = os.Unsetenv(envKey)
		}
	})

	tb := &sharedTestTB{name: "perf-shared-adapter-failure-test"}
	var (
		cleaned  int
		port     int
		panicVal any
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { panicVal = recover() }()
		_ = runSharedTestTBAdapter(tb, func() *Book {
			tb.Setenv(envKey, "mutated")
			h := testkit.NewHarness(tb, testkit.UpTo(notify.ModuleName))
			h.Start()
			_, portText, err := net.SplitHostPort(strings.TrimPrefix(h.URL(), "http://"))
			if err != nil {
				panic(err)
			}
			port, err = strconv.Atoi(portText)
			if err != nil {
				panic(err)
			}
			tb.Cleanup(func() { cleaned++ })
			tb.Fatalf("perf: injected build failure")
			return nil
		})
	}()
	<-done

	if panicVal != nil {
		t.Fatalf("failure injection panicked: %v", panicVal)
	}
	if !tb.Failed() {
		t.Fatal("shared adapter did not record the injected build failure")
	}
	if cleaned != 1 {
		t.Fatalf("cleanup runs = %d, want 1", cleaned)
	}
	if got, ok := os.LookupEnv(envKey); ok {
		if !hadOriginal || got != original {
			t.Fatalf("environment %s = %q, want restored baseline %q", envKey, got, original)
		}
	} else if hadOriginal {
		t.Fatalf("environment %s is unset, want %q", envKey, original)
	}
	if port == 0 {
		t.Fatal("failure injection did not start a service on a port")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("port %d is still bound after cleanup: %v", port, err)
	}
	_ = listener.Close()

	tb.runCleanups()
	if cleaned != 1 {
		t.Fatalf("second runCleanups ran cleanups again: %d", cleaned)
	}
}

type sharedLedgerCounts struct {
	Projects      int64 `gorm:"column:projects"`
	Sessions      int64 `gorm:"column:sessions"`
	Events        int64 `gorm:"column:events"`
	DeletedEvents int64 `gorm:"column:deleted_events"`
}

type sharedBookBaseline struct {
	config       host.Config
	clock        time.Time
	snapshotPath string
	counts       sharedLedgerCounts
	issues       map[string][]fakegithub.Issue
	heads        map[string]map[string]string
}

func readSharedLedgerCounts(h *testkit.Harness) (sharedLedgerCounts, error) {
	var counts sharedLedgerCounts
	err := h.DB().Raw(`SELECT
		(SELECT COUNT(*) FROM projects) AS projects,
		(SELECT COUNT(*) FROM sessions) AS sessions,
		(SELECT COUNT(*) FROM events) AS events,
		(SELECT COUNT(*) FROM events WHERE deleted_at IS NOT NULL) AS deleted_events`).Scan(&counts).Error
	if err != nil {
		return sharedLedgerCounts{}, err
	}
	return counts, nil
}

func sharedBoundAddress(h *testkit.Harness) (string, error) {
	rawURL := h.URL()
	address := strings.TrimPrefix(rawURL, "http://")
	if address == rawURL || address == "" {
		return "", fmt.Errorf("harness URL %q has no HTTP address", rawURL)
	}
	if err := validateSharedBoundAddress(address); err != nil {
		return "", fmt.Errorf("harness URL %q: %w", rawURL, err)
	}
	return address, nil
}

func validateSharedBoundAddress(address string) error {
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("parsing bound address %q: %w", address, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return fmt.Errorf("parsing bound port in %q: %w", address, err)
	}
	if port == 0 {
		return fmt.Errorf("bound address %q has port 0", address)
	}
	return nil
}

func captureSharedBookBaseline(tb testing.TB, book *Book, snapshotPath string) (*sharedBookBaseline, error) {
	tb.Helper()
	h := book.H
	address, err := sharedBoundAddress(h)
	if err != nil {
		return nil, err
	}
	config := h.Config()
	if config.Address != address {
		return nil, fmt.Errorf("baseline config address %q does not match bound address %q", config.Address, address)
	}
	base := &sharedBookBaseline{
		config:       config,
		clock:        h.Clock().Now(),
		snapshotPath: snapshotPath,
		issues:       make(map[string][]fakegithub.Issue, len(book.Projects)),
		heads:        make(map[string]map[string]string, len(book.Projects)),
	}
	for _, project := range book.Projects {
		base.issues[project] = h.GitHub().Issues(project)
		base.heads[project] = h.Repo(project).RemoteHeads()
	}
	before, err := readSharedLedgerCounts(h)
	if err != nil {
		return nil, fmt.Errorf("reading baseline counts: %w", err)
	}
	h.Stop()
	after, err := readSharedLedgerCounts(h)
	if err != nil {
		return nil, fmt.Errorf("reading baseline counts after stop: %w", err)
	}
	if after != before {
		return nil, fmt.Errorf("baseline counts changed on stop: before %+v after %+v", before, after)
	}
	base.counts = before
	handle := h.DB()
	if err := handle.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`).Error; err != nil {
		return nil, fmt.Errorf("checkpointing baseline database: %w", err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		return nil, fmt.Errorf("reading baseline database handle: %w", err)
	}
	if err := sqlDB.Close(); err != nil {
		return nil, fmt.Errorf("closing baseline database handle: %w", err)
	}
	dbPath := filepath.Join(h.DataDir(), "state.db")
	for _, suffix := range []string{"-wal", "-shm"} {
		info, statErr := os.Stat(dbPath + suffix)
		if statErr == nil && info.Size() > 0 {
			return nil, fmt.Errorf("baseline database sidecar %s is %d bytes after checkpoint", suffix, info.Size())
		}
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("reading baseline database sidecar %s: %w", suffix, statErr)
		}
	}
	if err := copySharedDB(dbPath, snapshotPath); err != nil {
		return nil, err
	}
	return base, nil
}

func copySharedDB(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening database %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("creating database copy %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("copying database %s to %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("closing database copy %s: %w", dst, err)
	}
	return nil
}

func closeSharedHarnessDB(h *testkit.Harness) error {
	sqlDB, err := h.DB().DB()
	if err != nil {
		return fmt.Errorf("reading shared database handle: %w", err)
	}
	if err := sqlDB.Close(); err != nil {
		return fmt.Errorf("closing shared database handle: %w", err)
	}
	return nil
}

func replaceSharedDB(snapshotPath, dbPath string) error {
	removeSidecars := func() error {
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Remove(dbPath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("removing %s: %w", dbPath+suffix, err)
			}
		}
		return nil
	}
	if err := removeSidecars(); err != nil {
		return err
	}
	tempPath := dbPath + ".restore"
	if err := copySharedDB(snapshotPath, tempPath); err != nil {
		return err
	}
	if err := os.Rename(tempPath, dbPath); err != nil {
		return fmt.Errorf("replacing %s: %w", dbPath, err)
	}
	return removeSidecars()
}

func restoreSharedIssues(h *testkit.Harness, projects []string, baseline map[string][]fakegithub.Issue) {
	gh := h.GitHub()
	for _, project := range projects {
		expected := make(map[int]fakegithub.Issue, len(baseline[project]))
		for _, issue := range baseline[project] {
			expected[issue.Number] = issue
		}
		for _, issue := range gh.Issues(project) {
			if _, ok := expected[issue.Number]; ok {
				continue
			}
			if issue.Deleted && issue.TransferredTo == "" {
				continue
			}
			issue.Deleted = true
			gh.SetIssue(project, issue)
		}
		for _, issue := range baseline[project] {
			gh.SetIssue(project, issue)
		}
	}
}

func restoreSharedHeads(h *testkit.Harness, projects []string, baseline map[string]map[string]string) error {
	for _, project := range projects {
		repo := h.Repo(project)
		want := baseline[project]
		current := repo.RemoteHeads()
		if mainCommit := want["main"]; mainCommit != "" && current["main"] != mainCommit {
			repo.ResetTarget(mainCommit)
			current = repo.RemoteHeads()
		}
		if !reflect.DeepEqual(current, want) {
			return fmt.Errorf("sandbox remote heads of %q = %v, want %v", project, current, want)
		}
	}
	return nil
}

func activeSharedIssues(issues []fakegithub.Issue) []fakegithub.Issue {
	active := make([]fakegithub.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.Deleted || issue.TransferredTo != "" {
			continue
		}
		active = append(active, issue)
	}
	return active
}

func checkSharedBookBaseline(tb testing.TB, book *Book, base *sharedBookBaseline) {
	tb.Helper()
	h := book.H
	if got := h.Clock().Now(); !got.Equal(base.clock) {
		tb.Errorf("perf: shared baseline clock = %s, want %s", got, base.clock)
	}
	if got := h.Config(); got != base.config {
		tb.Errorf("perf: shared baseline config = %+v, want %+v", got, base.config)
	}
	counts, err := readSharedLedgerCounts(h)
	if err != nil {
		tb.Errorf("perf: reading shared baseline counts: %v", err)
	} else if counts != base.counts {
		tb.Errorf("perf: shared baseline counts = %+v, want %+v", counts, base.counts)
	}
	for _, project := range book.Projects {
		if got, want := activeSharedIssues(h.GitHub().Issues(project)), activeSharedIssues(base.issues[project]); !reflect.DeepEqual(got, want) {
			tb.Errorf("perf: shared baseline active issues of %q = %v, want %v", project, got, want)
		}
		if got := h.Repo(project).RemoteHeads(); !reflect.DeepEqual(got, base.heads[project]) {
			tb.Errorf("perf: shared baseline remote heads of %q = %v, want %v", project, got, base.heads[project])
		}
	}
}

func checkFullBookBaseline(tb testing.TB, book *Book, base *sharedBookBaseline) {
	tb.Helper()
	want := sharedLedgerCounts{
		Projects:      fullProjects,
		Sessions:      fullSessions,
		Events:        fullTotalEventRows,
		DeletedEvents: fullDeletedEvents,
	}
	if base.counts != want {
		tb.Errorf("perf: shared Full baseline counts = %+v, want %+v", base.counts, want)
	}
	checkSharedBookBaseline(tb, book, base)
}

func restoreSharedBookState(tb testing.TB, book *Book, base *sharedBookBaseline) error {
	tb.Helper()
	h := book.H
	boundAddress := base.config.Address
	if err := validateSharedBoundAddress(boundAddress); err != nil {
		return fmt.Errorf("baseline config: %w", err)
	}
	h.Stop()
	if err := closeSharedHarnessDB(h); err != nil {
		return err
	}
	restoreSharedIssues(h, book.Projects, base.issues)
	if err := restoreSharedHeads(h, book.Projects, base.heads); err != nil {
		return err
	}
	if err := replaceSharedDB(base.snapshotPath, filepath.Join(h.DataDir(), "state.db")); err != nil {
		return err
	}
	h.Clock().Reset(base.clock)
	h.Restart(testkit.WithConfig(func(c *host.Config) {
		*c = base.config
		c.Address = boundAddress
	}))
	h.Settle()
	address, err := sharedBoundAddress(h)
	if err != nil {
		return err
	}
	if address != boundAddress {
		return fmt.Errorf("restored harness address = %q, want %q", address, boundAddress)
	}
	if got := h.Config(); got != base.config {
		return fmt.Errorf("restored harness config = %+v, want %+v", got, base.config)
	}
	return nil
}

func restoreSharedBookBaseline(tb testing.TB, book *Book, base *sharedBookBaseline) {
	tb.Helper()
	if err := restoreSharedBookState(tb, book, base); err != nil {
		tb.Errorf("perf: restoring shared baseline: %v", err)
		return
	}
	checkSharedBookBaseline(tb, book, base)
}

func checkSharedHarnessAddress(t *testing.T, h *testkit.Harness, wantURL, wantAddress string) {
	t.Helper()
	if got := h.URL(); got != wantURL {
		t.Fatalf("harness URL = %q, want %q", got, wantURL)
	}
	if got := h.Config().Address; got != wantAddress {
		t.Fatalf("harness config address = %q, want %q", got, wantAddress)
	}
	if strings.TrimPrefix(wantURL, "http://") != wantAddress {
		t.Fatalf("harness URL %q does not match bound address %q", wantURL, wantAddress)
	}
	if err := validateSharedBoundAddress(wantAddress); err != nil {
		t.Fatal(err)
	}
}

// TestSharedBookBaselineRestore checks that a mutated book is restored to its
// captured counts, clock, config, issues, remote heads and bound address, and
// that the snapshot can be restored again with retained sessions usable.
func TestSharedBookBaselineRestore(t *testing.T) {
	size := Size{Projects: 2, Items: 40, Events: 200}
	book := Build(t, size)
	baseline, err := captureSharedBookBaseline(t, book, filepath.Join(t.TempDir(), "baseline-state.db"))
	if err != nil {
		t.Fatalf("capturing baseline: %v", err)
	}
	h := book.H
	boundURL := h.URL()
	boundAddress := h.Config().Address
	checkSharedHarnessAddress(t, h, boundURL, boundAddress)
	restoreSharedBookBaseline(t, book, baseline)
	checkSharedHarnessAddress(t, h, boundURL, boundAddress)
	if _, err := book.Sessions[0].Tools(); err != nil {
		t.Fatalf("retained fake session after restore: %v", err)
	}
	h.Restart(testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 7 * time.Minute
		c.Reconcile.Interval = 11 * time.Minute
	}))
	h.Settle()
	checkSharedHarnessAddress(t, h, boundURL, boundAddress)

	h.Clock().Advance(5 * time.Minute)
	h.Session(book.Projects[0], "restore-mutation-session")
	h.GitHub().SetIssue(book.Projects[0], fakegithub.Issue{
		Number: 4242,
		Title:  "mutation issue",
		State:  "open",
		Type:   "Bug",
	})
	createTargetCommits(t, h.Repo(book.Projects[0]), 2)

	tx := h.DB()
	var eventID int64
	if err := tx.Raw(`SELECT MIN(id) FROM events`).Row().Scan(&eventID); err != nil {
		t.Fatalf("reading an event to mutate: %v", err)
	}
	var originalNote string
	if err := tx.Raw(`SELECT note FROM events WHERE id = ?`, eventID).Row().Scan(&originalNote); err != nil {
		t.Fatalf("reading the event note before mutation: %v", err)
	}
	if err := tx.Exec(`UPDATE events SET note = ? WHERE id = ?`, "mutated note", eventID).Error; err != nil {
		t.Fatalf("mutating the event note: %v", err)
	}
	var itemID, position int64
	if err := tx.Raw(`SELECT item_id, MAX(position) + 1 FROM events WHERE item_id = (SELECT item_id FROM events WHERE id = ?)`, eventID).Row().Scan(&itemID, &position); err != nil {
		t.Fatalf("choosing an event position: %v", err)
	}
	if err := tx.Exec(`INSERT INTO events (item_id, position, at, event) VALUES (?, ?, ?, 'started')`,
		itemID, position, h.Clock().Now()).Error; err != nil {
		t.Fatalf("inserting a mutation event: %v", err)
	}
	h.Settle()
	mutated, err := readSharedLedgerCounts(h)
	if err != nil {
		t.Fatalf("reading mutated counts: %v", err)
	}
	if mutated == baseline.counts {
		t.Fatalf("mutated counts = %+v, want a change from baseline %+v", mutated, baseline.counts)
	}
	if h.Clock().Now().Equal(baseline.clock) {
		t.Fatal("mutation did not advance the clock")
	}
	if h.Config() == baseline.config {
		t.Fatal("mutation did not change the config")
	}

	restoreSharedBookBaseline(t, book, baseline)
	checkSharedHarnessAddress(t, h, boundURL, boundAddress)
	var restoredNote string
	if err := h.DB().Raw(`SELECT note FROM events WHERE id = ?`, eventID).Row().Scan(&restoredNote); err != nil {
		t.Fatalf("reading the restored event note: %v", err)
	}
	if restoredNote != originalNote {
		t.Fatalf("restored event note = %q, want %q", restoredNote, originalNote)
	}
	restored, err := readSharedLedgerCounts(h)
	if err != nil {
		t.Fatalf("reading restored counts: %v", err)
	}
	if restored != baseline.counts {
		t.Fatalf("restored counts = %+v, want %+v", restored, baseline.counts)
	}

	h.Clock().Advance(time.Minute)
	restoreSharedBookBaseline(t, book, baseline)
	checkSharedHarnessAddress(t, h, boundURL, boundAddress)
	if _, err := book.Sessions[0].Tools(); err != nil {
		t.Fatalf("retained fake session after repeated restore: %v", err)
	}
}
