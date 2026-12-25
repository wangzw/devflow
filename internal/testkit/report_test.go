package testkit

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

type reportTB struct {
	testing.TB

	mu       sync.Mutex
	failed   bool
	cleanups []func()
	logs     []string
	messages []string
	logHook  func(string)
}

func newReportTB(t *testing.T) *reportTB {
	return &reportTB{TB: t}
}

func (r *reportTB) Helper() {}

func (r *reportTB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *reportTB) Error(args ...any) {
	r.record("%s", fmt.Sprint(args...))
}

func (r *reportTB) Errorf(format string, args ...any) {
	r.record(format, args...)
}

func (r *reportTB) Fail() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
}

func (r *reportTB) FailNow() {
	r.Fail()
	runtime.Goexit()
}

func (r *reportTB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *reportTB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *reportTB) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *reportTB) Cleanup(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanups = append(r.cleanups, fn)
}

func (r *reportTB) Log(args ...any) {
	r.log(fmt.Sprint(args...))
}

func (r *reportTB) Logf(format string, args ...any) {
	r.log(fmt.Sprintf(format, args...))
}

func (r *reportTB) log(message string) {
	r.mu.Lock()
	r.logs = append(r.logs, message)
	hook := r.logHook
	r.mu.Unlock()
	if hook != nil {
		hook(message)
	}
}

func (r *reportTB) setLogHook(hook func(string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logHook = hook
}

func (r *reportTB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		fn := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		r.mu.Unlock()
		fn()
	}
}

func (r *reportTB) markFailed() {
	r.Fail()
}

func (r *reportTB) logCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.logs)
}

func (r *reportTB) logOutput() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.logs, "\n")
}

func (r *reportTB) failureReports() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var reports []string
	for _, entry := range r.logs {
		if strings.HasPrefix(entry, "testkit: failure output: ") {
			reports = append(reports, entry)
		}
	}
	return reports
}

func (r *reportTB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func appendServiceLog(t *testing.T, h *Harness, lines ...string) {
	t.Helper()
	path := filepath.Join(h.DataDir(), "logs", "devflow.log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open service log %s: %v", path, err)
	}
	_, writeErr := f.WriteString(strings.Join(lines, "\n") + "\n")
	closeErr := f.Close()
	if writeErr != nil {
		t.Fatalf("append service log %s: %v", path, writeErr)
	}
	if closeErr != nil {
		t.Fatalf("close service log %s: %v", path, closeErr)
	}
}

func reportGitHubGet(t *testing.T, h *Harness, path string, headers map[string]string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.GitHub().URL()+path, nil)
	if err != nil {
		t.Fatalf("build GitHub request: %v", err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request FakeGitHub %s: %v", path, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close FakeGitHub response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("FakeGitHub GET %s status = %d, want 200", path, resp.StatusCode)
	}
}

func reportProbeModules(t *testing.T, extra ...core.Module) (Option, *probeFactory) {
	t.Helper()
	factory := newProbeFactory("report-probe", 0, nil)
	migrations := harnessMigrations(t)
	modules := withTestModules(
		staticModules(append([]core.Module{migrations}, extra...)...),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk)}
		},
	)
	return modules, factory
}

// TestReportFailedTestPrintsDumpRequestsAndLogTail checks that a failed test outputs the database
// dump, FakeGitHub request records and service log tail after the service stops.
func TestReportFailedTestPrintsDumpRequestsAndLogTail(t *testing.T) {
	var stopCalled atomic.Bool
	stopModule := core.Module{
		Name: "report-stop-observer",
		Stop: func(context.Context, *core.Registry, any) error {
			stopCalled.Store(true)
			return nil
		},
	}
	opt, _ := reportProbeModules(t, stopModule)
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, opt) })
	runInHarnessGoroutine(func() { h.Start() })

	svc := Resolve[probeService](h)
	if err := svc.Insert("report-db-marker"); err != nil {
		t.Fatalf("insert report database row: %v", err)
	}
	h.Settle()
	h.Repo("acme/widget")
	reportGitHubGet(t, h, "/repos/acme/widget", nil)
	appendServiceLog(t, h, `{"msg":"report-service-log-marker"}`)

	var loggedAfterStop atomic.Bool
	rec.setLogHook(func(string) { loggedAfterStop.Store(stopCalled.Load()) })
	rec.markFailed()
	rec.runCleanups()

	if !stopCalled.Load() {
		t.Fatalf("service Stop was not called before failure output")
	}
	output := rec.logOutput()
	if output == "" {
		t.Fatalf("failed test produced no failure output")
	}
	for _, want := range []string{
		"report-db-marker",
		"GET /repos/acme/widget",
		"report-service-log-marker",
		"database dump",
		"FakeGitHub requests",
		"service log",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
	if !loggedAfterStop.Load() {
		t.Fatalf("failure output was not written after the service stopped")
	}
	if failures := rec.failureMessages(); len(failures) != 0 {
		t.Fatalf("unexpected cleanup failures: %v", failures)
	}
}

// TestReportSuccessfulTestPrintsNothing checks that a successful test outputs no failure report.
func TestReportSuccessfulTestPrintsNothing(t *testing.T) {
	opt, _ := reportProbeModules(t)
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, opt) })
	runInHarnessGoroutine(func() { h.Start() })

	svc := Resolve[probeService](h)
	if err := svc.Insert("report-success-marker"); err != nil {
		t.Fatalf("insert row: %v", err)
	}
	h.Settle()
	h.Repo("acme/widget")
	reportGitHubGet(t, h, "/repos/acme/widget", nil)
	appendServiceLog(t, h, `{"msg":"report-success-log-marker"}`)
	runInHarnessGoroutine(func() { h.Stop() })
	rec.runCleanups()

	if rec.Failed() {
		t.Fatalf("successful test was marked failed: %v", rec.failureMessages())
	}
	if reports := rec.failureReports(); len(reports) != 0 {
		t.Fatalf("successful test logged %d failure reports:\n%s", len(reports), strings.Join(reports, "\n"))
	}
}

// TestReportNotStartedPrintsNothing checks that a failed test with a Harness that never started
// outputs no failure report.
func TestReportNotStartedPrintsNothing(t *testing.T) {
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec) })
	if h == nil {
		t.Fatalf("newHarness returned nil")
	}
	rec.markFailed()
	rec.runCleanups()
	if n := rec.logCount(); n != 0 {
		t.Fatalf("failure report was printed before Start was called:\n%s", rec.logOutput())
	}
}

// TestReportCleanupFailurePrintsReport checks that a failure raised by a cleanup check still
// produces the failure report after the service stopped.
func TestReportCleanupFailurePrintsReport(t *testing.T) {
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec) })
	runInHarnessGoroutine(func() { h.Start() })

	resp, err := http.Get(h.GitHub().URL() + "/report-unmodelled")
	if err != nil {
		t.Fatalf("request to FakeGitHub: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close FakeGitHub response: %v", err)
	}

	rec.runCleanups()
	if !rec.Failed() {
		t.Fatalf("unmodelled FakeGitHub request did not fail the test at cleanup")
	}
	output := rec.logOutput()
	if output == "" {
		t.Fatalf("cleanup failure produced no failure output")
	}
	for _, want := range []string{
		"database dump (dbtest.Dump)",
		"FakeGitHub requests",
		"/report-unmodelled",
		"service log (last 200 lines)",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
}

// TestReportSanitizesSessionKeysAndToken checks that session keys present only in the real
// sessions and displaced_keys tables, plus sandbox.Token, are replaced throughout the report
// even though the Harness did not track them.
func TestReportSanitizesSessionKeysAndToken(t *testing.T) {
	const sessionsOnlyKey = "sessions-only-key-report"
	const displacedKey = "displaced-only-key-report"
	const trackedKey = "tracked-session-key-report"
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, UpTo(session.ModuleName)) })
	runInHarnessGoroutine(func() { h.Start() })

	first := Connect(t, h.URL(), displacedKey)
	first.Do(t, "session.register", map[string]any{"name": "engineer-1"}, nil)
	second := Connect(t, h.URL(), sessionsOnlyKey)
	second.Do(t, "session.register", map[string]any{"name": "engineer-1", "takeover": true}, nil)
	var tracked *FakeSession
	runInHarnessGoroutine(func() { tracked = h.Connect(trackedKey) })

	db := h.DB()
	var currentKey string
	if err := db.Raw(`SELECT "key" FROM sessions WHERE name = ?`, "engineer-1").Scan(&currentKey).Error; err != nil {
		t.Fatalf("read sessions key: %v", err)
	}
	if currentKey != sessionsOnlyKey {
		t.Fatalf("sessions table key = %q, want %q", currentKey, sessionsOnlyKey)
	}
	var displaced string
	if err := db.Raw(`SELECT "key" FROM displaced_keys`).Scan(&displaced).Error; err != nil {
		t.Fatalf("read displaced key: %v", err)
	}
	if displaced != displacedKey {
		t.Fatalf("displaced_keys key = %q, want %q", displaced, displacedKey)
	}

	h.Repo("acme/widget")
	reportGitHubGet(t, h, "/repos/acme/widget", map[string]string{
		"Devflow-Session": trackedKey,
		"X-Sandbox-Token": sandbox.Token,
	})
	runInHarnessGoroutine(func() { h.Stop() })
	appendServiceLog(t, h, fmt.Sprintf(
		`{"msg":"report-sanitize-marker","session":%q,"token":%q}`,
		trackedKey, sandbox.Token))

	first.Exit()
	second.Exit()
	tracked.Exit()
	rec.markFailed()
	rec.runCleanups()

	output := rec.logOutput()
	if output == "" {
		t.Fatalf("failed test produced no failure output")
	}
	for _, want := range []string{"report-sanitize-marker", `table "sessions"`, `table "displaced_keys"`, "/repos/acme/widget"} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain %q:\n%s", want, output)
		}
	}
	for _, secret := range []string{sessionsOnlyKey, displacedKey, trackedKey, sandbox.Token} {
		if strings.Contains(output, secret) {
			t.Fatalf("failure output leaked %q:\n%s", secret, output)
		}
	}
	if !strings.Contains(output, "[masked]") {
		t.Fatalf("failure output has no redaction placeholder:\n%s", output)
	}
	if failures := rec.failureMessages(); len(failures) != 0 {
		t.Fatalf("unexpected cleanup failures: %v", failures)
	}
}

// TestReportSessionKeyQueryFailurePrintsDiagnostic checks that a failure to read session keys
// shows a diagnostic in the failure report instead of being silently skipped.
func TestReportSessionKeyQueryFailurePrintsDiagnostic(t *testing.T) {
	const wrongKey = "key-in-wrong-schema"
	migration := dbtest.Migrations(t, map[string]string{
		"0001_wrong_sessions.sql": `CREATE TABLE sessions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL UNIQUE,
    session_key TEXT NOT NULL UNIQUE
);`,
	})
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules(migration)))
	})
	runInHarnessGoroutine(func() { h.Start() })
	db := h.DB()
	if err := db.Exec(`INSERT INTO sessions (name, session_key) VALUES (?, ?)`, "engineer-1", wrongKey).Error; err != nil {
		t.Fatalf("insert wrong-schema session row: %v", err)
	}
	runInHarnessGoroutine(func() { h.Stop() })

	rec.markFailed()
	rec.runCleanups()
	output := rec.logOutput()
	for _, want := range []string{"collecting session keys for redaction", "reading session keys from table sessions"} {
		if !strings.Contains(output, want) {
			t.Fatalf("failure output does not contain diagnostic %q:\n%s", want, output)
		}
	}
}

// TestReportTruncatesPartsKeepingEachTail checks that output over 64 KiB is capped, every part
// keeps its tail, and each truncated part states how many bytes it dropped.
func TestReportTruncatesPartsKeepingEachTail(t *testing.T) {
	opt, _ := reportProbeModules(t)
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, opt) })
	runInHarnessGoroutine(func() { h.Start() })

	dbValue := "DB-HEAD-START-" + strings.Repeat("d", 60000) + "-DB-TAIL-END"
	svc := Resolve[probeService](h)
	if err := svc.Insert(dbValue); err != nil {
		t.Fatalf("insert large row: %v", err)
	}
	h.Settle()
	h.Repo("acme/widget")
	reportGitHubGet(t, h, "/repos/acme/widget", map[string]string{
		"X-Report-Pad": "GH-HEAD-START-" + strings.Repeat("g", 60000) + "-GH-TAIL-END",
	})
	runInHarnessGoroutine(func() { h.Stop() })

	logLines := make([]string, 200)
	for i := range logLines {
		prefix := fmt.Sprintf("LOG-LINE-%03d-", i)
		if i == 0 {
			prefix = "LOG-HEAD-START-" + prefix
		}
		tail := fmt.Sprintf("-LOG-TAIL-%03d", i)
		if i == len(logLines)-1 {
			tail = "-LOG-TAIL-END"
		}
		logLines[i] = prefix + strings.Repeat("l", 500) + tail
	}
	appendServiceLog(t, h, logLines...)

	rec.markFailed()
	rec.runCleanups()

	output := strings.Join(rec.failureReports(), "\n")
	if len(output) > 64<<10 {
		t.Fatalf("failure output length = %d bytes, want at most %d", len(output), 64<<10)
	}
	for _, tail := range []string{"DB-TAIL-END", "GH-TAIL-END", "LOG-TAIL-END"} {
		if !strings.Contains(output, tail) {
			t.Fatalf("failure output does not keep tail %q:\n%s", tail, output)
		}
	}
	for _, head := range []string{"DB-HEAD-START", "GH-HEAD-START", "LOG-HEAD-START"} {
		if strings.Contains(output, head) {
			t.Fatalf("failure output kept truncated head %q", head)
		}
	}
	notice := regexp.MustCompile(`truncated ([1-9][0-9]*) bytes from the beginning`)
	if matches := notice.FindAllStringSubmatch(output, -1); len(matches) != 3 {
		t.Fatalf("truncation notices = %d, want 3 for three oversized parts:\n%s", len(matches), output)
	}
}

// TestReportServiceLogKeepsLast200Lines checks that the service log part contains only the last
// 200 lines.
func TestReportServiceLogKeepsLast200Lines(t *testing.T) {
	rec := newReportTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec) })
	runInHarnessGoroutine(func() { h.Start() })
	runInHarnessGoroutine(func() { h.Stop() })

	lines := make([]string, 250)
	for i := range lines {
		lines[i] = fmt.Sprintf("LOG-ENTRY-%03d", i)
	}
	appendServiceLog(t, h, lines...)

	rec.markFailed()
	rec.runCleanups()

	output := rec.logOutput()
	if output == "" {
		t.Fatalf("failed test produced no failure output")
	}
	if !strings.Contains(output, "LOG-ENTRY-050") || !strings.Contains(output, "LOG-ENTRY-249") {
		t.Fatalf("failure output does not contain the last 200 log lines")
	}
	if strings.Contains(output, "LOG-ENTRY-049") {
		t.Fatalf("failure output contains log line before the last 200 lines")
	}
	if strings.Contains(output, "truncated ") {
		t.Fatalf("short failure output was truncated:\n%s", output)
	}
}
