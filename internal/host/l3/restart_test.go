package l3

import (
	"bufio"
	cryptorand "crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	restartWaitTimeout             = 10 * time.Second
	restartPollInterval            = 25 * time.Millisecond
	restartExitTimeout             = 10 * time.Second
	restartImmediateCallMax        = time.Second
	restartCrashRounds             = 5
	restartCrashSeed        uint64 = 2026121701
	restartKillDelayMin            = 20 * time.Millisecond
	restartKillDelaySpread         = 80 * time.Millisecond
	restartDrainWarning            = "HTTP listener drain timeout expired; remaining requests were cut"
)

type restartFixture struct {
	proc *processFixture
	repo *sandbox.Repo
}

func newRestartFixture(t *testing.T, project string, edits ...func(*processConfig)) *restartFixture {
	t.Helper()
	env := sandbox.Setup(t)
	proc := newProcessFixture(t,
		withFakeGitHub(),
		withProcessConfig(func(c *processConfig) {
			c.PollInterval = time.Hour
			c.ReconcileInterval = time.Hour
			for _, edit := range edits {
				if edit != nil {
					edit(c)
				}
			}
		}),
	)
	repo := env.Repo(project)
	proc.github.SetRepo(project, fakegithub.Repo{Heads: repo.RemoteHeads})
	return &restartFixture{
		proc: proc,
		repo: repo,
	}
}

func restartBaseURL(f *processFixture) string {
	return "http://" + f.address
}

func restartStartServe(t testing.TB, f *processFixture, extraEnv []string) *testProcess {
	t.Helper()
	return f.startReadyProcess(t, extraEnv, f.initialStartRetryMode(), "devflow serve did not become ready before exiting")
}

func restartRestartServe(t testing.TB, f *processFixture, extraEnv []string) *testProcess {
	t.Helper()
	return f.startReadyProcess(t, extraEnv, processStartRetrySameAddress, "devflow serve did not become ready before exiting")
}

func restartRegisterProject(t testing.TB, f *processFixture, clonePath, target string) {
	t.Helper()
	body := struct {
		Path   string `json:"path"`
		Target string `json:"target,omitempty"`
	}{Path: clonePath, Target: target}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encoding project registration: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, restartBaseURL(f)+"/api/v1/projects", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatalf("building project registration request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("registering project from %s: %v", clonePath, err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatalf("reading project registration response: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("registering project answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reply struct {
		Name   string `json:"name"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("decoding project registration response %s: %v", raw, err)
	}
	if reply.Name == "" || reply.Target == "" {
		t.Fatalf("project registration answered malformed reply %s", raw)
	}
}

func restartNewSession(t testing.TB, f *processFixture) *testkit.FakeSession {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := cryptorand.Read(buf); err != nil {
		t.Fatalf("generating session key: %v", err)
	}
	return testkit.Connect(t, restartBaseURL(f), hex.EncodeToString(buf))
}

func restartRegisterSession(t testing.TB, s *testkit.FakeSession, project, directory, name string) {
	t.Helper()
	s.Do(t, "session.register", map[string]any{
		"name":      name,
		"project":   project,
		"directory": directory,
		"takeover":  true,
	}, nil)
}

type restartItem struct {
	ID    int64   `json:"id"`
	Kind  string  `json:"kind"`
	Title string  `json:"title"`
	Owner *string `json:"owner"`
}

type restartCreateOutput struct {
	Items []restartItem `json:"items"`
}

func restartCreateItem(t testing.TB, s *testkit.FakeSession, project string, item map[string]any) restartItem {
	t.Helper()
	var out restartCreateOutput
	s.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{item},
	}, &out)
	if len(out.Items) != 1 {
		t.Fatalf("ledger.create returned %d items, want 1", len(out.Items))
	}
	return out.Items[0]
}

type restartEvent struct {
	ID     int64  `json:"id"`
	By     string `json:"by"`
	Event  string `json:"event"`
	Commit string `json:"commit"`
	Base   string `json:"base"`
	Branch string `json:"branch"`
	Note   string `json:"note"`
}

type restartShowOutput struct {
	Item struct {
		ID     int64   `json:"id"`
		Kind   string  `json:"kind"`
		Title  string  `json:"title"`
		Owner  *string `json:"owner"`
		Status string  `json:"status"`
	} `json:"item"`
	Events []restartEvent `json:"events"`
}

func restartShowItem(t testing.TB, s *testkit.FakeSession, id int64) restartShowOutput {
	t.Helper()
	var out restartShowOutput
	s.Do(t, "ledger.show", map[string]any{"item": strconv.FormatInt(id, 10)}, &out)
	return out
}

func restartWaitFor(t testing.TB, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		wait := restartPollInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		<-timer.C
	}
}

func restartFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func restartReadLogRecords(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	lines := strings.Split(text, "\n")
	records := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			if i == len(lines)-1 {
				break
			}
			return nil, fmt.Errorf("decoding log line %d %q: %w", i+1, line, err)
		}
		records = append(records, record)
	}
	return records, nil
}

func restartWaitLog(t testing.TB, path, what string, pred func(record map[string]any) bool) {
	t.Helper()
	restartWaitFor(t, restartWaitTimeout, what, func() bool {
		records, err := restartReadLogRecords(path)
		if err != nil {
			return false
		}
		for _, record := range records {
			if pred(record) {
				return true
			}
		}
		return false
	})
}

type restartLedgerCountsResult struct {
	Items, Events, Changes       int64
	MaxItem, MaxEvent, MaxChange int64
}

func restartLedgerCounts(t testing.TB, db *sql.DB) restartLedgerCountsResult {
	t.Helper()
	var out restartLedgerCountsResult
	queries := []struct {
		query string
		count *int64
		max   *int64
	}{
		{`SELECT count(*), COALESCE(max(id), 0) FROM items`, &out.Items, &out.MaxItem},
		{`SELECT count(*), COALESCE(max(id), 0) FROM events`, &out.Events, &out.MaxEvent},
		{`SELECT count(*), COALESCE(max(seq), 0) FROM ledger_changes`, &out.Changes, &out.MaxChange},
	}
	for _, q := range queries {
		if err := db.QueryRow(q.query).Scan(q.count, q.max); err != nil {
			t.Fatalf("taking ledger snapshot with %q: %v", q.query, err)
		}
	}
	return out
}

func restartOpenDB(t testing.TB, f *processFixture) *sql.DB {
	t.Helper()
	path := filepath.Join(f.dataDir, "state.db")
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		t.Fatalf("opening state database %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("closing state database %s: %v", path, err)
		}
	})
	return db
}

func restartCount(t testing.TB, db *sql.DB, query string, args ...any) (int64, error) {
	t.Helper()
	var value int64
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

func restartWaitEvent(t testing.TB, db *sql.DB, itemID int64, event string) {
	t.Helper()
	const query = `SELECT count(*) FROM events WHERE item_id = ? AND event = ? AND deleted_at IS NULL`
	var last int64
	restartWaitFor(t, restartWaitTimeout, fmt.Sprintf("%s event for item %d", event, itemID), func() bool {
		count, err := restartCount(t, db, query, itemID, event)
		if err != nil {
			return false
		}
		last = count
		return count > 0
	})
	if last != 1 {
		t.Fatalf("found %d %s events for item %d, want 1", last, event, itemID)
	}
}

func restartStartedIdentity(t testing.TB, db *sql.DB, itemID int64) (registrar, owner string) {
	t.Helper()
	query := `SELECT s.name, o.name
		FROM events e
		JOIN sessions s ON s.id = e."by"
		JOIN items i ON i.id = e.item_id
		JOIN sessions o ON o.id = i.owner
		WHERE e.item_id = ? AND e.event = 'started' AND e.deleted_at IS NULL`
	rows, err := db.Query(query, itemID)
	if err != nil {
		t.Fatalf("querying started registrar for item %d: %v", itemID, err)
	}
	defer rows.Close()
	var found int
	for rows.Next() {
		found++
		if err := rows.Scan(&registrar, &owner); err != nil {
			t.Fatalf("scanning started registrar for item %d: %v", itemID, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating started registrars for item %d: %v", itemID, err)
	}
	if found != 1 {
		t.Fatalf("found %d started registrar rows for item %d, want 1", found, itemID)
	}
	return registrar, owner
}

func restartLandedEvent(t testing.TB, db *sql.DB, itemID int64) (commit string, recordedByService bool) {
	t.Helper()
	var by sql.NullInt64
	row := db.QueryRow(`SELECT "commit", "by" FROM events WHERE item_id = ? AND event = 'landed' AND deleted_at IS NULL`, itemID)
	if err := row.Scan(&commit, &by); err != nil {
		t.Fatalf("reading landed event for item %d: %v", itemID, err)
	}
	return commit, !by.Valid
}

func restartAdvanceToBoarded(t testing.TB, s *testkit.FakeSession, unitID int64, assignee, branch, commit, base string) {
	t.Helper()
	id := strconv.FormatInt(unitID, 10)
	steps := []map[string]any{
		{"items": []string{id}, "event": "dispatched", "assignee": assignee},
		{"items": []string{id}, "event": "started", "branch": branch},
		{"items": []string{id}, "event": "submitted", "commit": commit},
		{"items": []string{id}, "event": "approved", "commit": commit},
		{"items": []string{id}, "event": "boarded", "branch": branch, "commit": commit, "base": base},
	}
	for _, args := range steps {
		s.Do(t, "ledger.record", args, nil)
	}
}

func restartPrepareWorkBranch(t *testing.T, repo *sandbox.Repo) (base, commit string) {
	t.Helper()
	base = repo.RemoteHeads()["main"]
	if base == "" {
		t.Fatal("sandbox remote has no main branch")
	}
	worktree := repo.Worktree(repo.Path(), "work")
	commit = repo.Commit(worktree, map[string]string{"feature.txt": "work\n"})
	if commit == "" || commit == base {
		t.Fatalf("work branch commit = %q, base = %q", commit, base)
	}
	return base, commit
}

type restartCrashSuccess struct {
	ID    int64
	Title string
}

// TestRestartSameAddressRefusesOccupiedPort checks that starting again after a
// successful start does not silently move to another port when the bound port is occupied.
func TestRestartSameAddressRefusesOccupiedPort(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		restart func(testing.TB, *processFixture) *testProcess
	}{
		{name: "initial start retry mode", restart: func(tb testing.TB, f *processFixture) *testProcess {
			return f.startServeReady(tb)
		}},
		{name: "restart helper", restart: func(tb testing.TB, f *processFixture) *testProcess {
			return restartRestartServe(tb, f, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newL3TB(t)
			defer rec.runCleanups()
			var f *processFixture
			runInL3Goroutine(func() { f = newProcessFixture(rec) })
			if rec.didFail() {
				t.Fatalf("creating fixture: %v", rec.failureMessages())
			}
			var proc *testProcess
			runInL3Goroutine(func() { proc = f.startServeReady(rec) })
			if rec.didFail() {
				t.Fatalf("initial start failed: %v", rec.failureMessages())
			}
			runInL3Goroutine(func() {
				res := proc.stop(rec, syscall.SIGTERM)
				if res.Code != 0 || res.Signal != 0 {
					rec.Errorf("stopping initial start exited %s", exitDescription(res.Code, res.Signal))
				}
			})
			if rec.didFail() {
				t.Fatalf("stopping initial start failed: %v", rec.failureMessages())
			}
			originalAddress := f.address
			holder, err := net.Listen("tcp", originalAddress)
			if err != nil {
				t.Fatalf("occupying bound address %s: %v", originalAddress, err)
			}
			t.Cleanup(func() { _ = holder.Close() })

			runInL3Goroutine(func() { _ = tc.restart(rec, f) })
			if !rec.didFail() {
				t.Fatalf("restart on occupied bound address %s did not fail", originalAddress)
			}
			message := strings.Join(rec.failureMessages(), "\n")
			for _, want := range []string{originalAddress, "already in use"} {
				if !strings.Contains(message, want) {
					t.Fatalf("restart failure output %q does not contain %q", message, want)
				}
			}
			if f.address != originalAddress {
				t.Fatalf("failed restart changed address from %s to %s", originalAddress, f.address)
			}
		})
	}
}

// TestRestartSessionAfterRestartWithCompetingListener checks that a restart
// fixture whose first start moved to a new port keeps that port across restart.
func TestRestartSessionAfterRestartWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runL3ChildTest(t, "TestRestartSessionAfterRestart", competingFixturePortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestRestartSessionAfterRestart",
		"competing listener occupied",
		"retrying on another port",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestRestartStopDuringFetch checks that SIGTERM during a ledger record waiting
// on a target fetch answers stopping, leaves the ledger unchanged, and exits
// zero well before the drain timeout.
func TestRestartStopDuringFetch(t *testing.T) {
	project := "acme/widget"
	drainTimeout := 30 * time.Second
	rf := newRestartFixture(t, project, func(c *processConfig) {
		c.PollInterval = time.Hour
		c.ReconcileInterval = time.Hour
		c.DrainTimeout = drainTimeout
	})
	stopMarker := filepath.Join(t.TempDir(), "stop")
	arrivedMarker := filepath.Join(t.TempDir(), "arrived")
	exitMarker := filepath.Join(t.TempDir(), "exit")
	t.Cleanup(func() {
		_ = os.WriteFile(exitMarker, nil, 0o600)
	})
	gitDir := restartWriteGitGate(t, stopMarker, arrivedMarker, exitMarker)
	extraEnv := []string{"PATH=" + gitDir + string(os.PathListSeparator) + os.Getenv("PATH")}

	proc := restartStartServe(t, rf.proc, extraEnv)
	restartRegisterProject(t, rf.proc, rf.repo.Path(), "")

	session := restartNewSession(t, rf.proc)
	restartRegisterSession(t, session, project, rf.repo.Path(), "engineer-1")
	unit := restartCreateItem(t, session, project, map[string]any{
		"kind": "unit", "title": "fetch wait unit",
	})
	restartWaitLog(t, rf.proc.logPath, "initial observation round after project registration",
		func(record map[string]any) bool { return restartObservationDoneRecord(record, project) })

	extra := rf.repo.Clone("distant")
	newCommit := rf.repo.Commit(extra, map[string]string{"distant.txt": "remote change\n"})
	rf.repo.Push(extra, "main")
	beforeDB := restartOpenDB(t, rf.proc)
	before := restartLedgerCounts(t, beforeDB)

	if err := os.WriteFile(stopMarker, nil, 0o600); err != nil {
		t.Fatalf("writing fetch gate stop marker: %v", err)
	}
	callDone := make(chan testkit.Result, 1)
	go func() {
		callDone <- session.Call("ledger.record", map[string]any{
			"items":  []string{strconv.FormatInt(unit.ID, 10)},
			"event":  "submitted",
			"commit": newCommit,
		})
	}()
	restartWaitFor(t, restartWaitTimeout, "git fetch to reach the stub", func() bool {
		return restartFileExists(arrivedMarker)
	})

	stoppedAt := time.Now()
	procStop := proc.stop(t, syscall.SIGTERM)
	elapsed := time.Since(stoppedAt)

	if procStop.Code != 0 || procStop.Signal != 0 {
		t.Fatalf("devflow serve exited with %s after SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(procStop.Code, procStop.Signal), strings.TrimRight(procStop.Stderr, "\n"))
	}
	assertServeOutputClean(t, procStop)
	if elapsed >= drainTimeout/4 {
		t.Fatalf("stopping took %s, want well below drain timeout %s", elapsed, drainTimeout)
	}
	var outcome testkit.Result
	select {
	case outcome = <-callDone:
	case <-time.After(restartWaitTimeout):
		t.Fatal("timed out waiting for the waiting ledger.record call to return")
	}
	if outcome.Err != nil {
		t.Fatalf("ledger.record while stopping returned transport error %v, want stopping problem", outcome.Err)
	}
	if outcome.Status != http.StatusServiceUnavailable || outcome.Code != "stopping" {
		t.Fatalf("ledger.record while stopping = status %d code %q body %s, want 503 stopping",
			outcome.Status, outcome.Code, outcome.Body)
	}

	afterDB := restartOpenDB(t, rf.proc)
	after := restartLedgerCounts(t, afterDB)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("ledger counts after stopped record = %+v, want unchanged %+v", after, before)
	}
	submitted, err := restartCount(t, afterDB, `SELECT count(*) FROM events WHERE item_id = ? AND event = 'submitted' AND deleted_at IS NULL`, unit.ID)
	if err != nil {
		t.Fatalf("counting submitted events: %v", err)
	}
	if submitted != 0 {
		t.Fatalf("found %d submitted events for item %d, want 0", submitted, unit.ID)
	}
}

func restartObservationDoneRecord(record map[string]any, project string) bool {
	msg, _ := record["msg"].(string)
	name, _ := record["project"].(string)
	return msg == "observation round" && name == project
}

func restartShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func restartWriteGitGate(t testing.TB, stopMarker, arrivedMarker, exitMarker string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locating git: %v", err)
	}
	realGit, err = filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("resolving git path: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    want=
    continue
  fi
  case "$arg" in
    -C|-c) want=1; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = fetch ] && [ -e %s ]; then
  : > %s
  while [ -e %s ] && [ ! -e %s ]; do
    sleep 0.02 2>/dev/null || sleep 1
  done
  if [ -e %s ]; then exit 143; fi
fi
exec %s "$@"
`, restartShellQuote(stopMarker), restartShellQuote(arrivedMarker), restartShellQuote(stopMarker),
		restartShellQuote(exitMarker), restartShellQuote(exitMarker), restartShellQuote(realGit))
	dir := t.TempDir()
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("writing git gate stub: %v", err)
	}
	return dir
}

// TestRestartDrainTimeout checks that a connection with only request headers
// sent is cut when drain timeout expires and the process still exits zero with
// a warning log.
func TestRestartDrainTimeout(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t, withProcessConfig(func(c *processConfig) {
		c.DrainTimeout = time.Second
	}))
	proc := restartStartServe(t, f, nil)
	conn := restartHoldDrain(t, f)

	started := time.Now()
	proc.signal(t, syscall.SIGTERM)
	if err := conn.SetReadDeadline(started.Add(3 * time.Second)); err != nil {
		t.Fatalf("setting read deadline on held connection: %v", err)
	}
	var buf [64]byte
	var readErr error
	for {
		_, readErr = conn.Read(buf[:])
		if readErr != nil {
			break
		}
	}
	cutAt := time.Since(started)
	cutBeforeExit := !proc.isDone()
	var netErr net.Error
	if errors.As(readErr, &netErr) && netErr.Timeout() {
		t.Fatalf("held connection was not cut within %s of SIGTERM (read error %v)", cutAt, readErr)
	}
	res := proc.waitExit(t, restartExitTimeout)
	elapsed := time.Since(started)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow serve exited with %s when drain timed out, want exit code 0; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	if elapsed < 500*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("stopping with a held connection took %s, want between 500ms and 3s for a 1s drain timeout", elapsed)
	}
	if !cutBeforeExit {
		t.Errorf("held connection was cut after %s only after the process exited, want the drain timeout to cut it while running", cutAt)
	}
	assertServeOutputClean(t, res)
	if strings.Contains(res.Stderr, restartDrainWarning) {
		t.Errorf("drain timeout warning appeared on stderr, want log only: %q", res.Stderr)
	}

	records, err := restartReadLogRecords(f.logPath)
	if err != nil {
		t.Fatalf("reading devflow log: %v", err)
	}
	warnings := 0
	for _, record := range records {
		level, _ := record["level"].(string)
		msg, _ := record["msg"].(string)
		if strings.EqualFold(level, "WARN") && strings.Contains(msg, restartDrainWarning) {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("found %d drain timeout warnings in %s, want 1", warnings, f.logPath)
	}
}

// TestRestartSecondSignal checks that a second SIGINT during a 30s drain exits
// immediately with code 130.
func TestRestartSecondSignal(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t, withProcessConfig(func(c *processConfig) {
		c.DrainTimeout = 30 * time.Second
	}))
	proc := restartStartServe(t, f, nil)
	_ = restartHoldDrain(t, f)

	proc.signal(t, syscall.SIGTERM)
	restartWaitFor(t, 5*time.Second, "listening port to close while draining", func() bool {
		c, err := net.DialTimeout("tcp", f.address, 100*time.Millisecond)
		if err != nil {
			return true
		}
		_ = c.Close()
		return false
	})
	secondAt := time.Now()
	proc.signal(t, syscall.SIGINT)
	res := proc.waitExit(t, restartExitTimeout)
	elapsed := time.Since(secondAt)
	if res.Code != 130 || res.Signal != 0 {
		t.Fatalf("second signal exited with %s, want exit code 130; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	assertServeOutputClean(t, res)
	if elapsed >= 5*time.Second {
		t.Fatalf("second signal took %s to exit, want immediate 130", elapsed)
	}
}

func restartHoldDrain(t testing.TB, f *processFixture) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", f.address, 5*time.Second)
	if err != nil {
		t.Fatalf("connecting to devflow listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("setting connection deadline: %v", err)
	}
	request := fmt.Sprintf("POST /api/v1/projects HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\nExpect: 100-continue\r\n\r\n", f.address)
	if _, err = io.WriteString(conn, request); err != nil {
		t.Fatalf("writing request headers: %v", err)
	}
	reader := bufio.NewReader(conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("reading interim response: %v", err)
	}
	if !strings.HasPrefix(statusLine, "HTTP/1.1 100") {
		t.Fatalf("interim response status = %q, want HTTP/1.1 100 Continue", strings.TrimSpace(statusLine))
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("reading interim response headers: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Fatalf("clearing connection deadline: %v", err)
	}
	return conn
}

// TestRestartSessionAfterRestart checks REQ-operations-015 and REQ-operations-016:
// a call while stopped fails immediately, and after restart the same FakeSession
// records without registering its name again and stays the registrar.
func TestRestartSessionAfterRestart(t *testing.T) {
	project := "acme/widget"
	rf := newRestartFixture(t, project)
	proc := restartStartServe(t, rf.proc, nil)
	rf.proc.waitStartupLock(t, proc.cmd.Process.Pid)
	restartRegisterProject(t, rf.proc, rf.repo.Path(), "")

	session := restartNewSession(t, rf.proc)
	restartRegisterSession(t, session, project, rf.repo.Path(), "engineer-1")
	unit := restartCreateItem(t, session, project, map[string]any{
		"kind": "unit", "title": "restart session unit",
	})

	res := proc.stop(t, syscall.SIGTERM)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow serve exited with %s, want exit code 0", exitDescription(res.Code, res.Signal))
	}
	assertServeOutputClean(t, res)

	started := time.Now()
	stoppedCall := session.Call("ledger.record", map[string]any{
		"items": []string{strconv.FormatInt(unit.ID, 10)},
		"event": "started",
	})
	elapsed := time.Since(started)
	if stoppedCall.Err == nil {
		t.Fatalf("ledger.record while stopped returned status %d body %s, want connection failure",
			stoppedCall.Status, stoppedCall.Body)
	}
	if elapsed >= restartImmediateCallMax {
		t.Fatalf("ledger.record while stopped returned after %s, want immediate failure below %s",
			elapsed, restartImmediateCallMax)
	}

	proc = restartRestartServe(t, rf.proc, nil)
	rf.proc.waitStartupLock(t, proc.cmd.Process.Pid)
	afterRestart := session.Call("ledger.record", map[string]any{
		"items": []string{strconv.FormatInt(unit.ID, 10)},
		"event": "started",
	})
	if afterRestart.Err != nil {
		t.Fatalf("ledger.record after restart failed: %v", afterRestart.Err)
	}
	if afterRestart.Status != http.StatusOK {
		t.Fatalf("ledger.record after restart = status %d code %q body %s, want 200",
			afterRestart.Status, afterRestart.Code, afterRestart.Body)
	}
	db := restartOpenDB(t, rf.proc)
	startedCount, err := restartCount(t, db, `SELECT count(*) FROM events WHERE item_id = ? AND event = 'started' AND deleted_at IS NULL`, unit.ID)
	if err != nil {
		t.Fatalf("counting started events: %v", err)
	}
	if startedCount != 1 {
		t.Fatalf("found %d started events after restart, want 1", startedCount)
	}
	registrar, owner := restartStartedIdentity(t, db, unit.ID)
	if registrar != "engineer-1" {
		t.Errorf("started event registrar = %q, want engineer-1", registrar)
	}
	if owner != "engineer-1" {
		t.Errorf("item owner = %q, want engineer-1", owner)
	}
	if res := proc.stop(t, syscall.SIGTERM); res.Code != 0 || res.Signal != 0 {
		t.Fatalf("final stop exited with %s", exitDescription(res.Code, res.Signal))
	} else {
		assertServeOutputClean(t, res)
	}
}

// TestRestartLandingAfterSessionsExit checks REQ-operations-003: with every
// session disconnected, a unit lands and the ledger records the landing.
func TestRestartLandingAfterSessionsExit(t *testing.T) {
	project := "acme/widget"
	rf := newRestartFixture(t, project, func(c *processConfig) {
		c.PollInterval = 200 * time.Millisecond
	})
	base, commit := restartPrepareWorkBranch(t, rf.repo)
	proc := restartStartServe(t, rf.proc, nil)
	restartRegisterProject(t, rf.proc, rf.repo.Path(), "")

	engineer := restartNewSession(t, rf.proc)
	restartRegisterSession(t, engineer, project, rf.repo.Path(), "engineer-1")
	architect := restartNewSession(t, rf.proc)
	restartRegisterSession(t, architect, project, rf.repo.Path(), "architect-a")

	unit := restartCreateItem(t, engineer, project, map[string]any{
		"kind": "unit", "title": "landing without sessions",
	})
	restartAdvanceToBoarded(t, engineer, unit.ID, "engineer-1", "work", commit, base)
	engineer.Exit()
	architect.Exit()

	rf.repo.Land("work")

	db := restartOpenDB(t, rf.proc)
	restartWaitEvent(t, db, unit.ID, "landed")
	landedCommit, byService := restartLandedEvent(t, db, unit.ID)
	if landedCommit != commit {
		t.Errorf("landed commit = %q, want %q", landedCommit, commit)
	}
	if !byService {
		t.Error("landed event has a session registrar, want the service")
	}
	if res := proc.stop(t, syscall.SIGTERM); res.Code != 0 || res.Signal != 0 {
		t.Fatalf("final stop exited with %s", exitDescription(res.Code, res.Signal))
	} else {
		assertServeOutputClean(t, res)
	}
}

// TestRestartDowntimeChanges checks REQ-operations-017: a unit lands and an
// issue receives a comment while the service is stopped; after restart the
// recipient queries two notifications and the ledger shows the landing.
func TestRestartDowntimeChanges(t *testing.T) {
	project := "acme/widget"
	rf := newRestartFixture(t, project, func(c *processConfig) {
		c.PollInterval = 200 * time.Millisecond
		c.ReconcileInterval = time.Hour
		c.ReconcileGrace = 20 * time.Minute
	})
	rf.proc.github.SetIssue(project, fakegithub.Issue{Number: 42, Title: "Downtime issue"})
	base, commit := restartPrepareWorkBranch(t, rf.repo)
	proc := restartStartServe(t, rf.proc, nil)
	restartRegisterProject(t, rf.proc, rf.repo.Path(), "")

	session := restartNewSession(t, rf.proc)
	restartRegisterSession(t, session, project, rf.repo.Path(), "engineer-1")
	var created restartCreateOutput
	session.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items": []map[string]any{
			{"kind": "task", "title": "downtime task", "issue": 42},
			{"kind": "unit", "title": "downtime landing", "parent": "#42"},
			{"kind": "unit", "title": "still open", "parent": "#42"},
		},
	}, &created)
	unit := created.Items[1]
	restartAdvanceToBoarded(t, session, unit.ID, "engineer-1", "work", commit, base)

	res := proc.stop(t, syscall.SIGTERM)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow serve exited with %s, want exit code 0", exitDescription(res.Code, res.Signal))
	}
	assertServeOutputClean(t, res)
	rf.repo.Land("work")
	rf.proc.github.AddComment(project, 42, "a comment posted while the service was down")

	proc = restartRestartServe(t, rf.proc, nil)
	db := restartOpenDB(t, rf.proc)
	restartWaitFor(t, restartWaitTimeout, "two notifications", func() bool {
		count, err := restartCount(t, db, `SELECT count(*) FROM notifications`)
		return err == nil && count >= 2
	})
	list := session.Notifications(0)
	if len(list.Notifications) != 2 {
		t.Fatalf("engineer-1 received %d notifications, want 2: %+v", len(list.Notifications), list.Notifications)
	}
	events := map[string]bool{}
	for _, notification := range list.Notifications {
		events[notification.Event] = true
		if !reflect.DeepEqual(notification.Recipients, []string{"engineer-1"}) {
			t.Errorf("notification %d recipients = %v, want [engineer-1]", notification.Number, notification.Recipients)
		}
	}
	if !events["unit-landed"] || !events["issue-comment"] {
		t.Fatalf("notification events = %v, want unit-landed and issue-comment", events)
	}

	restartWaitEvent(t, db, unit.ID, "landed")
	landedCommit, byService := restartLandedEvent(t, db, unit.ID)
	if landedCommit != commit {
		t.Errorf("landed commit = %q, want %q", landedCommit, commit)
	}
	if !byService {
		t.Error("landed event has a session registrar, want the service")
	}
	if res := proc.stop(t, syscall.SIGTERM); res.Code != 0 || res.Signal != 0 {
		t.Fatalf("final stop exited with %s", exitDescription(res.Code, res.Signal))
	} else {
		assertServeOutputClean(t, res)
	}
}

// TestRestartSIGKILLDuringRegistrations checks that killing the process at
// random moments during continuous registration never loses a successful
// registration, duplicates an item, or leaves the database damaged.
func TestRestartSIGKILLDuringRegistrations(t *testing.T) {
	project := "acme/widget"
	rf := newRestartFixture(t, project)
	proc := restartStartServe(t, rf.proc, nil)
	restartRegisterProject(t, rf.proc, rf.repo.Path(), "")

	first := restartNewSession(t, rf.proc)
	restartRegisterSession(t, first, project, rf.repo.Path(), "engineer-1")
	second := restartNewSession(t, rf.proc)
	restartRegisterSession(t, second, project, rf.repo.Path(), "engineer-2")
	sessions := []*testkit.FakeSession{first, second}
	names := []string{"engineer-1", "engineer-2"}

	rng := randv2.New(randv2.NewPCG(restartCrashSeed, 0))
	var successes []restartCrashSuccess
	var successMu sync.Mutex

	for round := 1; round <= restartCrashRounds; round++ {
		killDelay := restartKillDelayMin + time.Duration(rng.Int64N(int64(restartKillDelaySpread)))
		roundStart := time.Now()
		killAt := time.Duration(-1)
		t.Logf("SIGKILL round %d: seed=%d killDelay=%s", round, restartCrashSeed, killDelay)
		fail := func(format string, args ...any) {
			t.Fatalf("seed=%d round=%d killDelay=%s killAt=%s elapsed=%s: %s",
				restartCrashSeed, round, killDelay, killAt, time.Since(roundStart), fmt.Sprintf(format, args...))
		}
		previous := len(successes)
		stopCh := make(chan struct{})
		progress := make(chan struct{}, 1)
		workerErr := make(chan error, len(sessions))
		var wg sync.WaitGroup
		for i, session := range sessions {
			wg.Add(1)
			go func(index int, s *testkit.FakeSession) {
				defer wg.Done()
				for seq := 0; ; seq++ {
					select {
					case <-stopCh:
						return
					default:
					}
					title := fmt.Sprintf("crash-%d-%d-%d", round, index, seq)
					res := s.Call("ledger.create", map[string]any{
						"project": project,
						"items":   []map[string]any{{"kind": "task", "title": title}},
					})
					if res.Err != nil || res.Status != http.StatusOK {
						select {
						case <-stopCh:
							return
						default:
						}
						continue
					}
					var created restartCreateOutput
					if err := json.Unmarshal(res.Body, &created); err != nil {
						workerErr <- fmt.Errorf("session %s decoding ledger.create body %s: %w", names[index], res.Body, err)
						return
					}
					if len(created.Items) != 1 {
						workerErr <- fmt.Errorf("session %s decoded ledger.create body %s with %d items, want 1", names[index], res.Body, len(created.Items))
						return
					}
					successMu.Lock()
					successes = append(successes, restartCrashSuccess{ID: created.Items[0].ID, Title: title})
					successMu.Unlock()
					select {
					case progress <- struct{}{}:
					default:
					}
				}
			}(i, session)
		}

		select {
		case <-progress:
		case <-proc.done:
			close(stopCh)
			res := proc.exitResult()
			fail("process exited before a registration succeeded: %s stderr:\n%s",
				exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		case <-time.After(restartWaitTimeout):
			close(stopCh)
			fail("no registration succeeded within %s", restartWaitTimeout)
		}
		timer := time.NewTimer(killDelay)
		select {
		case <-timer.C:
		case <-proc.done:
			timer.Stop()
			close(stopCh)
			res := proc.exitResult()
			fail("process exited before the scheduled kill: %s stderr:\n%s",
				exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		killAt = time.Since(roundStart)
		t.Logf("SIGKILL round %d: killing at %s after start", round, killAt)
		proc.signal(t, syscall.SIGKILL)
		close(stopCh)
		joined := make(chan struct{})
		go func() {
			wg.Wait()
			close(joined)
		}()
		select {
		case <-joined:
		case <-time.After(restartExitTimeout):
			fail("registration workers did not return after SIGKILL")
		}
		close(workerErr)
		for err := range workerErr {
			fail("%v", err)
		}
		killed := proc.waitExit(t, restartExitTimeout)
		if killed.Signal != syscall.SIGKILL {
			fail("process exit = %s, want SIGKILL", exitDescription(killed.Code, killed.Signal))
		}

		successMu.Lock()
		roundSuccesses := append([]restartCrashSuccess(nil), successes...)
		successMu.Unlock()
		if len(roundSuccesses) <= previous {
			fail("no registration succeeded before the kill")
		}

		proc = restartRestartServe(t, rf.proc, nil)
		select {
		case <-proc.done:
			res := proc.exitResult()
			fail("restarted process exited during round: %s stderr:\n%s",
				exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		default:
		}
		restartCheckCrashState(t, rf.proc, roundSuccesses, fail)
	}

	successMu.Lock()
	finalSuccesses := append([]restartCrashSuccess(nil), successes...)
	successMu.Unlock()
	finalFail := func(format string, args ...any) {
		t.Fatalf("after final restart: %s", fmt.Sprintf(format, args...))
	}
	restartCheckCrashState(t, rf.proc, finalSuccesses, finalFail)
	last := finalSuccesses[len(finalSuccesses)-1]
	shown := restartShowItem(t, first, last.ID)
	if shown.Item.Title != last.Title {
		t.Fatalf("ledger.show returned title %q, want %q", shown.Item.Title, last.Title)
	}
	if res := proc.stop(t, syscall.SIGTERM); res.Code != 0 || res.Signal != 0 {
		t.Fatalf("final stop exited with %s", exitDescription(res.Code, res.Signal))
	} else {
		assertServeOutputClean(t, res)
	}
}

func restartCheckCrashState(t testing.TB, f *processFixture, successes []restartCrashSuccess, fail func(string, ...any)) {
	t.Helper()
	path := filepath.Join(f.dataDir, "state.db")
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		fail("opening state database %s: %v", path, err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			fail("closing state database %s: %v", path, closeErr)
		}
	}()
	db.SetMaxOpenConns(1)

	integrity, err := restartIntegrityCheck(db)
	if err != nil {
		fail("running integrity_check: %v", err)
	}
	if !reflect.DeepEqual(integrity, []string{"ok"}) {
		fail("integrity_check = %v, want [ok]", integrity)
	}

	rows, err := db.Query(`SELECT id, title FROM items ORDER BY id`)
	if err != nil {
		fail("querying items: %v", err)
	}
	defer rows.Close()
	idsByTitle := map[string][]int64{}
	for rows.Next() {
		var id int64
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			fail("scanning item: %v", err)
		}
		idsByTitle[title] = append(idsByTitle[title], id)
	}
	if err := rows.Err(); err != nil {
		fail("iterating items: %v", err)
	}
	if err := rows.Close(); err != nil {
		fail("closing items rows: %v", err)
	}
	for title, ids := range idsByTitle {
		if len(ids) != 1 {
			fail("title %q has %d items (%v), want exactly one", title, len(ids), ids)
		}
	}
	for _, success := range successes {
		ids, ok := idsByTitle[success.Title]
		if !ok || len(ids) != 1 || ids[0] != success.ID {
			fail("successful registration %d %q has database ids %v (present %v), want [%d]",
				success.ID, success.Title, ids, ok, success.ID)
		}
		events, err := restartCount(t, db, `SELECT count(*) FROM events WHERE item_id = ? AND event = 'created' AND deleted_at IS NULL`, success.ID)
		if err != nil {
			fail("counting created events for item %d: %v", success.ID, err)
		}
		if events != 1 {
			fail("item %d has %d created events, want 1", success.ID, events)
		}
	}
}

func restartIntegrityCheck(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}
