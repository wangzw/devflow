package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type runnerWaiter struct {
	deadline time.Time
	ch       chan time.Time
	ready    bool
	origin   string
}

// waiterOrigin names the first reconcile wait function above runnerClock.After,
// so a test can wait for its own timer when a re-armed wait leaves an
// abandoned timer at the same deadline.
func waiterOrigin(pcs []uintptr) string {
	frames := runtime.CallersFrames(pcs)
	for {
		frame, more := frames.Next()
		name := frame.Function
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			name = name[dot+1:]
		}
		switch name {
		case "", "runtime.Callers", "After", "clockAfter", "waiterOrigin":
		default:
			return name
		}
		if !more {
			return ""
		}
	}
}

// runnerClock is a manual clock that can also hold due deliveries so tests can
// observe the interval between a deadline and the run that handles it.
type runnerClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []runnerWaiter
	hold    bool
}

func newRunnerClock(start time.Time) *runnerClock {
	return &runnerClock{now: start.UTC().Round(0)}
}

func (c *runnerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *runnerClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	pcs := make([]uintptr, 16)
	origin := waiterOrigin(pcs[:runtime.Callers(1, pcs)])
	c.waiters = append(c.waiters, runnerWaiter{deadline: c.now.Add(d), ch: ch, origin: origin})
	return ch
}

func (c *runnerClock) Advance(d time.Duration) {
	if d < 0 {
		panic("runnerClock: Advance with negative duration")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	sort.SliceStable(c.waiters, func(i, j int) bool {
		return c.waiters[i].deadline.Before(c.waiters[j].deadline)
	})
	due := 0
	for due < len(c.waiters) && !c.waiters[due].deadline.After(c.now) {
		due++
	}
	remaining := make([]runnerWaiter, 0, len(c.waiters))
	for _, waiter := range c.waiters[:due] {
		if c.hold {
			waiter.ready = true
			remaining = append(remaining, waiter)
			continue
		}
		waiter.ch <- c.now
	}
	remaining = append(remaining, c.waiters[due:]...)
	c.waiters = remaining
}

func (c *runnerClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC().Round(0)
}

func (c *runnerClock) Hold(hold bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold = hold
	if hold {
		return
	}
	remaining := make([]runnerWaiter, 0, len(c.waiters))
	for _, waiter := range c.waiters {
		if waiter.ready {
			waiter.ch <- c.now
			continue
		}
		remaining = append(remaining, waiter)
	}
	c.waiters = remaining
}

func (c *runnerClock) hasWaiterAt(deadline time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, waiter := range c.waiters {
		if waiter.deadline.Equal(deadline) {
			return true
		}
	}
	return false
}

// hasWaiterAtFrom reports whether a waiter registered by origin is still
// registered at deadline.
func (c *runnerClock) hasWaiterAtFrom(deadline time.Time, origin string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, waiter := range c.waiters {
		if waiter.deadline.Equal(deadline) && waiter.origin == origin {
			return true
		}
	}
	return false
}

func (c *runnerClock) Fire(deadline time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	fired := false
	remaining := make([]runnerWaiter, 0, len(c.waiters))
	for _, waiter := range c.waiters {
		if waiter.deadline.Equal(deadline) {
			waiter.ch <- c.now
			fired = true
			continue
		}
		remaining = append(remaining, waiter)
	}
	c.waiters = remaining
	return fired
}

type runnerFixture struct {
	t         *testing.T
	db        *gorm.DB
	led       *fakeLedger
	ext       *fakeExternal
	notifier  *fakeNotifier
	sessions  *fakeSessions
	clk       *runnerClock
	opts      Options
	now       time.Time
	rulesPath string
	svc       *service
}

func runnerTablesModule(t testing.TB) core.Module {
	t.Helper()
	return dbtest.Migrations(t, map[string]string{
		"0001_stand_in_notices.sql": `CREATE TABLE stand_in_notices (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    event TEXT NOT NULL,
    text TEXT NOT NULL,
    data TEXT NOT NULL,
    recipients TEXT NOT NULL,
    at DATETIME NOT NULL
);`,
		"0002_stand_in_decisions.sql": `CREATE TABLE stand_in_decisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    question TEXT NOT NULL,
    options TEXT NOT NULL,
    choice TEXT NOT NULL,
    reason TEXT NOT NULL,
    undo TEXT NOT NULL,
    by_session INTEGER NOT NULL,
    at DATETIME NOT NULL
);`,
	})
}

func newRunnerFixture(t *testing.T, now time.Time, interval, grace time.Duration, rulesPath string) *runnerFixture {
	t.Helper()
	if rulesPath == "" {
		rulesPath = filepath.Join(t.TempDir(), "rules.yaml")
		writeRules(t, rulesPath, checkEmptyRulesYAML)
	}
	db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t))
	f := &runnerFixture{
		t:         t,
		db:        db,
		led:       newFakeLedger(),
		ext:       newFakeExternal(),
		notifier:  &fakeNotifier{},
		sessions:  newFakeSessions(),
		clk:       newRunnerClock(now),
		opts:      Options{Clock: nil, Rules: rulesPath, Interval: interval, Grace: grace},
		now:       now,
		rulesPath: rulesPath,
	}
	f.opts.Clock = f.clk
	f.svc = f.newService()
	return f
}

func (f *runnerFixture) newService() *service {
	svc := newService(f.db, f.ext, f.led, f.sessions, f.opts)
	svc.notifier = f.notifier
	f.t.Cleanup(func() {
		svc.Stop()
	})
	return svc
}

func (f *runnerFixture) addProject(id external.ProjectID, name string) external.Project {
	project := external.Project{
		ID:           id,
		Name:         name,
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: f.now.Add(-48 * time.Hour),
	}
	f.ext.putProject(project)
	return project
}

func runnerTimingRules(limit string) string {
	return fmt.Sprintf(`status-labels: []
within:
  - {after: dispatched, kind: unit, expect: [started], limit: %s, tell: [owner]}
previous: []
issue-state: []
`, limit)
}

const runnerContentRulesYAML = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - {event: submitted, require: [reason], tell: [assignee]}
`

func runnerTimePtr(at time.Time) *time.Time {
	return &at
}

func runnerChange(t *testing.T, seq int64, project external.ProjectID, item ledger.ItemID, event ledger.Event, at time.Time) ledger.Change {
	t.Helper()
	data, err := json.Marshal(ledger.EventData{Event: event})
	if err != nil {
		t.Fatalf("encode event data: %v", err)
	}
	return ledger.Change{
		Seq:     seq,
		Project: project,
		Item:    item,
		Kind:    ledger.ChangeEvent,
		At:      at,
		Data:    data,
	}
}

func runnerPutSubmittedUnit(f *runnerFixture, project external.ProjectID, id ledger.ItemID, owner session.SessionID, branch, commit string) {
	f.led.putItem(ledger.Item{
		ID: id, Project: project, Kind: ledger.KindUnit, Title: "submitted unit",
		Branch: branch, Owner: owner, Status: ledger.EventSubmitted,
	})
	f.led.putEvents(id,
		ledger.EventRecord{ID: ledger.EventID(id * 10), Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: f.now.Add(-20 * time.Minute)},
		ledger.EventRecord{ID: ledger.EventID(id*10 + 1), Item: id, Event: ledger.EventDispatched, ChangesStatus: true, At: f.now.Add(-15 * time.Minute)},
		ledger.EventRecord{ID: ledger.EventID(id*10 + 2), Item: id, Event: ledger.EventStarted, ChangesStatus: true, At: f.now.Add(-12 * time.Minute)},
		ledger.EventRecord{ID: ledger.EventID(id*10 + 3), Item: id, Event: ledger.EventSubmitted, Commit: commit, ChangesStatus: true, At: f.now.Add(-10 * time.Minute)},
	)
	f.led.putBranches(project, ledger.RegisteredBranch{Item: id, Event: ledger.EventID(id*10 + 1), Branch: branch, Use: ledger.UseWork})
}

func fakeExternalMethodCalls(f *fakeExternal, method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call.Method == method {
			n++
		}
	}
	return n
}

func runnerGaps(t *testing.T, db *gorm.DB) []gapRow {
	t.Helper()
	var rows []gapRow
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load gaps: %v", err)
	}
	return rows
}

func runnerAlive(t *testing.T, db *gorm.DB) (positionRow, bool) {
	t.Helper()
	var rows []positionRow
	if err := db.Where("name = ? AND project_id = ?", positionNameAlive, 0).Find(&rows).Error; err != nil {
		t.Fatalf("load alive position: %v", err)
	}
	if len(rows) == 0 {
		return positionRow{}, false
	}
	return rows[0], true
}

func waitForRunner(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func waitRunnerIdle(t *testing.T, s *service) {
	t.Helper()
	waitForRunner(t, "service idle", s.Idle)
}

func startRunner(t *testing.T, s *service) {
	t.Helper()
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
}

func stopRunner(t *testing.T, s *service) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Stop()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return")
	}
}

func waitChannel(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestRunnerScheduledEveryInterval checks scheduled checks run once at startup and then once per elapsed interval.
func TestRunnerScheduledEveryInterval(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 1 {
		t.Fatalf("List calls after start = %d, want 1", got)
	}

	f.clk.Advance(3 * time.Minute)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 2 {
		t.Fatalf("List calls after crossing three intervals = %d, want 2", got)
	}

	f.clk.Advance(time.Minute)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 3 {
		t.Fatalf("List calls after one interval = %d, want 3", got)
	}

	f.clk.Advance(5 * time.Minute)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 4 {
		t.Fatalf("List calls after crossing five more intervals = %d, want 4", got)
	}
}

// TestRunnerFirstContentCheckWithoutProjectsRecordsZeroBaseline checks an empty
// project list still records the content baseline so events registered before
// the next scheduled round are checked and counted.
func TestRunnerFirstContentCheckWithoutProjectsRecordsZeroBaseline(t *testing.T) {
	t.Parallel()

	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, rulesPath, runnerContentRulesYAML)
	f := newRunnerFixture(t, checkBase, time.Minute, 0, rulesPath)
	f.svc.ledger = &qualityLedger{fakeLedger: f.led, deleted: make(map[ledger.EventID]bool)}

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	pos, ok := cpBaselinePosition(t, f.db)
	if !ok || pos.Seq != 0 || pos.ProjectID != 0 {
		t.Fatalf("content baseline after empty scheduled round = %+v (present=%v), want seq 0", pos, ok)
	}

	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(checkBase.Add(time.Minute))})
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Status: ledger.EventSubmitted, Owner: 101, Assignee: 102,
	})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 101, At: checkBase.Add(-2 * time.Minute)},
		ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 101, At: checkBase.Add(-time.Minute)},
	)

	f.clk.Advance(time.Minute)
	waitRunnerIdle(t, f.svc)

	rows := cpContentRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 1 || rows[0].Key != "event/20" || rows[0].RaisedAt == nil || rows[0].ClearedAt != nil {
		t.Fatalf("content anomalies after registering events = %+v, want live raised event/20", rows)
	}
	if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 0 {
		t.Fatalf("content baseline after checking registered events = %+v (present=%v), want seq 0", pos, ok)
	}
	quality, err := f.svc.ContentQuality(f.db, 1, checkBase.Add(-time.Hour))
	if err != nil {
		t.Fatalf("ContentQuality: %v", err)
	}
	if quality != (Quality{Required: 1, Missing: 1}) {
		t.Errorf("ContentQuality = %+v, want Required 1 Missing 1", quality)
	}
}

// TestRunnerRulesReloadShortensLimit checks a shorter limit edited into the rules file raises overdue anomalies on the next scheduled check.
func TestRunnerRulesReloadShortensLimit(t *testing.T) {
	t.Parallel()

	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, rulesPath, runnerTimingRules("120m"))
	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, rulesPath)
	f.addProject(1, "example/a")
	f.addProject(2, "example/b")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 201)
	f.led.putItem(ledger.Item{
		ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "unit eleven",
		Status: ledger.EventDispatched, StepStartedAt: checkBase.Add(-40 * time.Minute), Owner: 101,
	})
	f.led.putItem(ledger.Item{
		ID: 21, Project: 2, Kind: ledger.KindUnit, Title: "unit twenty-one",
		Status: ledger.EventDispatched, StepStartedAt: checkBase.Add(-40 * time.Minute), Owner: 201,
	})

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies with the long limit = %d, want 0", len(rows))
	}

	writeRules(t, rulesPath, runnerTimingRules("10m"))
	f.clk.Advance(time.Minute)
	waitRunnerIdle(t, f.svc)

	var overdue []anomalyRow
	for _, row := range loadCheckAnomalies(t, f.db) {
		if row.Kind == KindOverdue && row.RaisedAt != nil && row.ClearedAt == nil {
			overdue = append(overdue, row)
		}
	}
	if len(overdue) != 2 {
		t.Fatalf("raised overdue anomalies = %d, want 2: %+v", len(overdue), overdue)
	}
	projects := map[external.ProjectID]bool{}
	for _, row := range overdue {
		projects[row.ProjectID] = true
	}
	if !projects[1] || !projects[2] {
		t.Fatalf("overdue anomaly projects = %v, want 1 and 2", projects)
	}
}

// TestRunnerRestartWritesGapOnce checks a restart after more than three intervals writes one gap and repeated restarts do not duplicate it.
func TestRunnerRestartWritesGapOnce(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	stopRunner(t, f.svc)
	if gaps := runnerGaps(t, f.db); len(gaps) != 0 {
		t.Fatalf("gaps after first run = %+v, want none", gaps)
	}

	f.clk.Advance(4 * time.Minute)
	second := f.newService()
	startRunner(t, second)
	waitRunnerIdle(t, second)
	stopRunner(t, second)

	gaps := runnerGaps(t, f.db)
	if len(gaps) != 1 || !gaps[0].From.Equal(checkBase) || !gaps[0].To.Equal(checkBase.Add(4*time.Minute)) {
		t.Fatalf("gaps after restart = %+v, want one from %v to %v", gaps, checkBase, checkBase.Add(4*time.Minute))
	}

	third := f.newService()
	startRunner(t, third)
	waitRunnerIdle(t, third)
	stopRunner(t, third)

	gaps = runnerGaps(t, f.db)
	if len(gaps) != 1 || !gaps[0].From.Equal(checkBase) || !gaps[0].To.Equal(checkBase.Add(4*time.Minute)) {
		t.Fatalf("gaps after repeated restart = %+v, want the same single gap", gaps)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase.Add(4*time.Minute)) {
		t.Fatalf("alive position after restart = %+v, want %v", alive, checkBase.Add(4*time.Minute))
	}
}

// TestRunnerSleepDuringCheckEightHours checks a clock jump during a slow check records the sleep as a gap without raising anomalies.
func TestRunnerSleepDuringCheckEightHours(t *testing.T) {
	t.Parallel()

	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, rulesPath, runnerTimingRules("1h"))
	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, rulesPath)
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "landed unit",
		Status: ledger.EventLanded, Ended: true, EndedAt: checkBase.Add(-time.Hour), Owner: 101,
	})
	f.led.putEvents(10, ledger.EventRecord{
		ID: 100, Item: 10, Event: ledger.EventLanded, Commit: "commit10",
		ChangesStatus: true, At: checkBase.Add(-time.Hour),
	})
	f.led.putItem(ledger.Item{
		ID: 20, Project: 1, Kind: ledger.KindUnit, Title: "running unit",
		Status: ledger.EventDispatched, StepStartedAt: checkBase.Add(-5 * time.Minute), Owner: 101,
	})
	f.ext.putFacts(1, external.Facts{
		TargetHead: "targethead",
		ReadAt:     checkReadAt(checkBase),
	})

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	startRunner(t, f.svc)
	waitChannel(t, "NotReachable call", entered)
	f.clk.Advance(8 * time.Hour)
	waitForRunner(t, "gap recorded while checking", func() bool {
		var rows []gapRow
		return f.db.Order("id").Find(&rows).Error == nil && len(rows) == 1
	})
	releaseNow()
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "List"); got != 2 {
		t.Fatalf("List calls = %d, want 2 (the interrupted check and the next one)", got)
	}
	gaps := runnerGaps(t, f.db)
	if len(gaps) != 1 || !gaps[0].From.Equal(checkBase) || !gaps[0].To.Equal(checkBase.Add(8*time.Hour)) {
		t.Fatalf("gaps after eight-hour sleep = %+v, want one from %v to %v",
			gaps, checkBase, checkBase.Add(8*time.Hour))
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies after eight-hour sleep = %+v, want none", rows)
	}
}

// TestRunnerImmediateDoesNotShiftScheduleOrRefresh checks an immediate check does not move the scheduled cadence or re-read the rules file.
func TestRunnerImmediateDoesNotShiftScheduleOrRefresh(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})

	var parseCalls atomic.Int32
	f.svc.rulesFile.parse = func(data []byte) (*rules.Rules, error) {
		parseCalls.Add(1)
		return rules.Parse(data)
	}

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	if got := parseCalls.Load(); got != 1 {
		t.Fatalf("initial rules parses = %d, want 1", got)
	}

	// Changing the file now must not be read by the immediate check.
	writeRules(t, f.rulesPath, checkEmptyRulesYAML+"\n# changed\n")
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(5 * time.Second))
	})
	f.clk.Advance(5 * time.Second)
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "List"); got != 1 {
		t.Fatalf("List calls after immediate check = %d, want 1", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after immediate check = %d, want 1", got)
	}
	if got := parseCalls.Load(); got != 1 {
		t.Fatalf("rules parses after immediate check = %d, want 1 (no extra refresh)", got)
	}

	f.clk.Advance(54 * time.Second)
	for range 20 {
		runtime.Gosched()
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 1 {
		t.Fatalf("List calls before the next interval = %d, want 1", got)
	}

	f.clk.Advance(time.Second)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 2 {
		t.Fatalf("List calls after the next interval = %d, want 2", got)
	}
	if got := parseCalls.Load(); got != 2 {
		t.Fatalf("rules parses after the next interval = %d, want 2", got)
	}
}

// TestBeatFirstRecordAndGapThreshold checks beat writes its first record without a gap and records a gap only after more than three intervals.
func TestBeatFirstRecordAndGapThreshold(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	ctx := context.Background()

	got, err := f.svc.beat(ctx)
	if err != nil {
		t.Fatalf("first beat: %v", err)
	}
	if !got.Equal(checkBase) {
		t.Fatalf("first beat time = %v, want %v", got, checkBase)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase) {
		t.Fatalf("alive after first beat = %+v, want %v", alive, checkBase)
	}
	if gaps := runnerGaps(t, f.db); len(gaps) != 0 {
		t.Fatalf("gaps after first beat = %+v, want none", gaps)
	}

	f.clk.Advance(3 * time.Minute)
	if _, err = f.svc.beat(ctx); err != nil {
		t.Fatalf("beat at three intervals: %v", err)
	}
	if gaps := runnerGaps(t, f.db); len(gaps) != 0 {
		t.Fatalf("gaps after exactly three intervals = %+v, want none", gaps)
	}

	f.clk.Advance(3*time.Minute + time.Second)
	got, err = f.svc.beat(ctx)
	if err != nil {
		t.Fatalf("beat after more than three intervals: %v", err)
	}
	wantGapStart := checkBase.Add(3 * time.Minute)
	wantGapEnd := wantGapStart.Add(3*time.Minute + time.Second)
	gaps := runnerGaps(t, f.db)
	if len(gaps) != 1 || !gaps[0].From.Equal(wantGapStart) || !gaps[0].To.Equal(wantGapEnd) {
		t.Fatalf("gaps after gap beat = %+v, want one from %v to %v", gaps, wantGapStart, wantGapEnd)
	}
	alive, ok = runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(wantGapEnd) || !got.Equal(wantGapEnd) {
		t.Fatalf("alive after gap beat = %+v (now %v), want %v", alive, got, wantGapEnd)
	}
}

// TestBeatRollbackCleanup checks a clock rollback deletes future gaps, truncates running ones and rewrites future live record times without touching cleared rows.
func TestBeatRollbackCleanup(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	ctx := context.Background()

	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("initial beat: %v", err)
	}
	f.clk.Advance(24 * time.Hour)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("future beat: %v", err)
	}

	futureStart := gapRow{From: checkBase.Add(2 * time.Hour), To: checkBase.Add(3 * time.Hour)}
	past := gapRow{From: checkBase.Add(-20 * time.Minute), To: checkBase.Add(-10 * time.Minute)}
	for _, row := range []*gapRow{&futureStart, &past} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatalf("insert gap %+v: %v", row, err)
		}
	}
	tell, err := encodeTell([]rules.Role{rules.RoleOwner})
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	basis, err := encodeBasis("reopened:-", nil)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	liveSince := anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/1",
		Since: checkBase.Add(5 * time.Hour), Text: "live since", Tell: tell, Basis: basis,
	}
	liveDismissed := anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/2",
		Since: checkBase.Add(-5 * time.Minute), Text: "live dismissed", Tell: tell, Basis: basis,
		RaisedAt:    runnerTimePtr(checkBase.Add(-4 * time.Minute)),
		DismissedAt: runnerTimePtr(checkBase.Add(5 * time.Hour)), DismissedBasis: &basis,
	}
	cleared := anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/3",
		Since: checkBase.Add(5 * time.Hour), Text: "cleared", Tell: tell, Basis: basis,
		ClearedAt: runnerTimePtr(checkBase.Add(5 * time.Hour)),
	}
	for _, row := range []*anomalyRow{&liveSince, &liveDismissed, &cleared} {
		if createErr := f.db.Create(row).Error; createErr != nil {
			t.Fatalf("insert anomaly %+v: %v", row, createErr)
		}
	}

	rollback := checkBase.Add(time.Minute)
	f.clk.Set(rollback)
	got, err := f.svc.beat(ctx)
	if err != nil {
		t.Fatalf("rollback beat: %v", err)
	}
	if !got.Equal(rollback) {
		t.Fatalf("rollback beat time = %v, want %v", got, rollback)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(rollback) {
		t.Fatalf("alive after rollback = %+v, want %v", alive, rollback)
	}

	gaps := runnerGaps(t, f.db)
	if len(gaps) != 2 {
		t.Fatalf("gaps after rollback = %+v, want two", gaps)
	}
	for _, row := range gaps {
		if row.From.Equal(futureStart.From) {
			t.Errorf("future-start gap was not deleted: %+v", row)
		}
		if !row.To.After(rollback) {
			if !row.To.Equal(rollback) && !row.To.Equal(past.To) {
				t.Errorf("unexpected gap to %v", row.To)
			}
		}
	}
	wantGaps := map[string]bool{
		fmt.Sprintf("%v|%v", checkBase, rollback): true,
		fmt.Sprintf("%v|%v", past.From, past.To):  true,
	}
	for _, row := range gaps {
		key := fmt.Sprintf("%v|%v", row.From, row.To)
		if !wantGaps[key] {
			t.Errorf("unexpected gap after rollback: %+v", row)
		}
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("anomalies after rollback = %d, want 3", len(rows))
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	if got := byKey["issue/1"]; !got.Since.Equal(rollback) {
		t.Errorf("live Since = %v, want %v", got.Since, rollback)
	}
	if got := byKey["issue/2"]; !got.Since.Equal(checkBase.Add(-5 * time.Minute)) {
		t.Errorf("live dismissed Since = %v, want unchanged", got.Since)
	}
	if got := byKey["issue/2"]; got.DismissedAt == nil || !got.DismissedAt.Equal(rollback) {
		t.Errorf("live dismissed DismissedAt = %v, want %v", got.DismissedAt, rollback)
	}
	if got := byKey["issue/3"]; !got.Since.Equal(checkBase.Add(5 * time.Hour)) {
		t.Errorf("cleared Since = %v, want unchanged future value", got.Since)
	}
}

// TestBeatRollbackGraceAndDismissedReappear checks a rollback rewrites future watching and dismissed times so grace runs and a dismissed anomaly reappears after its basis changes.
func TestBeatRollbackGraceAndDismissedReappear(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, 20*time.Minute, "")
	project := f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	ctx := context.Background()
	emptyRules := checkEmptyRules(t)

	future := checkBase.Add(24 * time.Hour)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("initial beat: %v", err)
	}
	f.clk.Advance(24 * time.Hour)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("future beat: %v", err)
	}

	tell, err := encodeTell([]rules.Role{rules.RoleOwner})
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	basis, err := encodeBasis("reopened:-", nil)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	dismissed := anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/7",
		Since: future, Text: "issue seven", Tell: tell, Basis: basis,
		RaisedAt: runnerTimePtr(future),
	}
	if err := f.db.Create(&dismissed).Error; err != nil {
		t.Fatalf("insert raised anomaly: %v", err)
	}
	if err := dbtx.Write(ctx, f.db, func(tx *gorm.DB) error {
		_, _, dismissErr := f.svc.dismiss(tx, 101, []AnomalyID{dismissed.ID}, "reason", future)
		return dismissErr
	}); err != nil {
		t.Fatalf("dismiss during jump: %v", err)
	}
	watching := anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/8",
		Since: future, Text: "issue eight", Tell: tell, Basis: basis,
	}
	if err := f.db.Create(&watching).Error; err != nil {
		t.Fatalf("insert watching anomaly: %v", err)
	}

	rollback := checkBase.Add(time.Minute)
	f.clk.Set(rollback)
	if got, err := f.svc.beat(ctx); err != nil || !got.Equal(rollback) {
		t.Fatalf("rollback beat = %v, %v; want %v", got, err, rollback)
	}
	gaps := runnerGaps(t, f.db)
	if len(gaps) != 1 || !gaps[0].To.Equal(rollback) {
		t.Fatalf("gaps after rollback = %+v, want to truncated to %v", gaps, rollback)
	}
	rows := loadCheckAnomalies(t, f.db)
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	if got := byKey["issue/7"]; got.DismissedAt == nil || !got.DismissedAt.Equal(rollback) {
		t.Fatalf("dismissed_at after rollback = %v, want %v", got.DismissedAt, rollback)
	}
	if got := byKey["issue/8"]; !got.Since.Equal(rollback) {
		t.Fatalf("since after rollback = %v, want %v", got.Since, rollback)
	}

	facts := external.Facts{
		Issues: []external.Issue{
			{Number: 7, Title: "issue seven", Open: true},
			{Number: 8, Title: "issue eight", Open: true},
		},
		ReadAt: checkReadAt(rollback),
	}
	f.ext.putFacts(project.ID, facts)
	if err := f.svc.check(ctx, checkRequest{Project: project.ID, Now: rollback, Rules: emptyRules}); err != nil {
		t.Fatalf("check at rollback: %v", err)
	}

	later := rollback.Add(20 * time.Minute)
	f.clk.Set(later)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("later beat: %v", err)
	}
	facts.ReadAt = checkReadAt(later)
	f.ext.putFacts(project.ID, facts)
	if err := f.svc.check(ctx, checkRequest{Project: project.ID, Now: later, Rules: emptyRules}); err != nil {
		t.Fatalf("check after grace: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	byKey = make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	if got := byKey["issue/8"]; got.RaisedAt == nil || got.ClearedAt != nil {
		t.Fatalf("issue/8 after grace = %+v, want raised", got)
	}
	if got := byKey["issue/7"]; got.DismissedAt == nil || got.ClearedAt != nil {
		t.Fatalf("issue/7 before basis change = %+v, want still dismissed", got)
	}

	basisChange := later.Add(time.Minute)
	f.clk.Set(basisChange)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("basis-change beat: %v", err)
	}
	facts.Issues = []external.Issue{
		{Number: 7, Title: "issue seven", Open: true, ReopenedAt: basisChange},
		{Number: 8, Title: "issue eight", Open: true},
	}
	facts.ReadAt = checkReadAt(basisChange)
	f.ext.putFacts(project.ID, facts)
	if err := f.svc.check(ctx, checkRequest{Project: project.ID, Now: basisChange, Rules: emptyRules}); err != nil {
		t.Fatalf("check after basis change: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	var newLive anomalyRow
	for _, row := range rows {
		if row.Key == "issue/7" {
			if row.ID == dismissed.ID {
				if row.ClearedAt == nil || !row.ClearedAt.Equal(basisChange) {
					t.Fatalf("old dismissed row = %+v, want cleared at %v", row, basisChange)
				}
				continue
			}
			if row.ClearedAt == nil && row.DismissedAt == nil {
				newLive = row
			}
		}
	}
	if newLive.ID == 0 || !newLive.Since.Equal(basisChange) {
		t.Fatalf("new live issue/7 row = %+v, want since %v", newLive, basisChange)
	}

	final := basisChange.Add(20 * time.Minute)
	f.clk.Set(final)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("final beat: %v", err)
	}
	facts.ReadAt = checkReadAt(final)
	f.ext.putFacts(project.ID, facts)
	if err := f.svc.check(ctx, checkRequest{Project: project.ID, Now: final, Rules: emptyRules}); err != nil {
		t.Fatalf("check after new grace: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	var raisedAgain *anomalyRow
	for i := range rows {
		if rows[i].ID == newLive.ID {
			raisedAgain = &rows[i]
		}
	}
	if raisedAgain == nil || raisedAgain.RaisedAt == nil || raisedAgain.ClearedAt != nil {
		t.Fatalf("issue/7 after new grace = %+v, want raised", raisedAgain)
	}
}

// TestIdleBeforeFirstRunFinishes checks Idle is false from Start until the first scheduled run finishes.
func TestIdleBeforeFirstRunFinishes(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	project := f.addProject(1, "example/app")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	var enteredOnce sync.Once
	f.ext.putList(func(tx *gorm.DB) ([]external.Project, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return []external.Project{project}, nil
		case <-time.After(10 * time.Second):
			return nil, errors.New("list hook timed out")
		}
	})

	startRunner(t, f.svc)
	waitChannel(t, "first List call", entered)
	if f.svc.Idle() {
		t.Fatal("Idle = true after Start returned before the first run finished")
	}
	releaseNow()
	waitRunnerIdle(t, f.svc)
}

// TestIdleDueBeforeProcessing checks Idle is false once an interval deadline passes but the run has not started.
func TestIdleDueBeforeProcessing(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 1 {
		t.Fatalf("List calls after first run = %d, want 1", got)
	}

	f.clk.Hold(true)
	defer f.clk.Hold(false)
	f.clk.Advance(time.Minute)
	if f.svc.Idle() {
		t.Fatal("Idle = true after the interval deadline was reached but not processed")
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 1 {
		t.Fatalf("List calls while clock is held = %d, want 1", got)
	}
	f.clk.Hold(false)
	waitForRunner(t, "second scheduled run", func() bool {
		return fakeExternalMethodCalls(f.ext, "List") >= 2
	})
	waitRunnerIdle(t, f.svc)
}

// TestIdleLastSeqWithoutSubscribeSignal checks Idle is false after the ledger position advances even before a Subscribe signal arrives.
func TestIdleLastSeqWithoutSubscribeSignal(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	if f.svc.Idle() {
		t.Fatal("Idle = true after LastSeq advanced without a Subscribe signal")
	}
}

// TestIdleAfterFailedChangeRead checks Idle turns true after a failed change read and false only when newer changes arrive.
func TestIdleAfterFailedChangeRead(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.led.failOn("Changes", errors.New("read changes failed"))
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "idle after failed change read", f.svc.Idle)

	f.led.putChanges(
		runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase),
		runnerChange(t, 2, 1, 10, ledger.EventCompleted, checkBase),
	)
	if f.svc.Idle() {
		t.Fatal("Idle = true after a new change arrived following the failed read")
	}
}

// TestIdleDuringWaitAndRefresh checks Idle stays true during the five-second wait and false while the immediate Refresh runs.
func TestIdleDuringWaitAndRefresh(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	var released sync.Once
	releaseNow := func() { released.Do(func() { close(release) }) }
	defer releaseNow()
	var enteredOnce sync.Once
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()

	waitDeadline := checkBase.Add(5 * time.Second)
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(waitDeadline)
	})
	if !f.svc.Idle() {
		t.Fatal("Idle = false while an immediate check waits out five seconds")
	}
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 0 {
		t.Fatalf("Refresh calls during five-second wait = %d, want 0", got)
	}

	f.clk.Advance(5 * time.Second)
	waitChannel(t, "Refresh call", entered)
	if f.svc.Idle() {
		t.Fatal("Idle = true while an immediate Refresh is running")
	}
	releaseNow()
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after immediate check = %d, want 1", got)
	}
}

// TestIdleAfterStop checks Idle is true after Stop even when the ledger later advances.
func TestIdleAfterStop(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	stopRunner(t, f.svc)
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Stop")
	}
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Stop even though LastSeq advanced")
	}
	stopRunner(t, f.svc)
}

// TestRunnerStopDuringCheck checks Stop cancels and waits for a scheduled check stuck in NotReachable and Idle becomes true.
func TestRunnerStopDuringCheck(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "landed unit",
		Status: ledger.EventLanded, Ended: true, EndedAt: checkBase.Add(-time.Hour), Owner: 101,
	})
	f.led.putEvents(10, ledger.EventRecord{
		ID: 100, Item: 10, Event: ledger.EventLanded, Commit: "commit10",
		ChangesStatus: true, At: checkBase.Add(-time.Hour),
	})
	f.ext.putFacts(1, external.Facts{TargetHead: "targethead", ReadAt: checkReadAt(checkBase)})
	entered := make(chan struct{})
	var once sync.Once
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return nil, ctx.Err()
	})

	startRunner(t, f.svc)
	waitChannel(t, "NotReachable call", entered)
	stopRunner(t, f.svc)
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Stop during check")
	}
	lists := fakeExternalMethodCalls(f.ext, "List")
	f.clk.Advance(10 * time.Minute)
	for range 50 {
		runtime.Gosched()
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != lists {
		t.Fatalf("List calls after Stop during check = %d, want %d", got, lists)
	}
}

// TestRunnerStopDuringWait checks Stop during the five-second wait cancels it without a later Refresh or scheduled run.
func TestRunnerStopDuringWait(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(5 * time.Second))
	})
	if !f.svc.Idle() {
		t.Fatal("Idle = false during five-second wait")
	}

	lists := fakeExternalMethodCalls(f.ext, "List")
	stopRunner(t, f.svc)
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Stop during wait")
	}
	f.clk.Advance(10 * time.Minute)
	for range 50 {
		runtime.Gosched()
	}
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 0 {
		t.Fatalf("Refresh calls after Stop during wait = %d, want 0", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != lists {
		t.Fatalf("List calls after Stop during wait = %d, want %d", got, lists)
	}
}

// TestRunnerStopDuringRefresh checks Stop during a stuck immediate Refresh cancels it and stops further checks.
func TestRunnerStopDuringRefresh(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})
	entered := make(chan struct{})
	var once sync.Once
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(5 * time.Second))
	})
	f.clk.Advance(5 * time.Second)
	waitChannel(t, "Refresh call", entered)
	if f.svc.Idle() {
		t.Fatal("Idle = true during Refresh")
	}

	lists := fakeExternalMethodCalls(f.ext, "List")
	stopRunner(t, f.svc)
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Stop during Refresh")
	}
	f.clk.Advance(10 * time.Minute)
	for range 50 {
		runtime.Gosched()
	}
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after Stop during Refresh = %d, want 1", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != lists {
		t.Fatalf("List calls after Stop during Refresh = %d, want %d", got, lists)
	}
}

// TestRunnerStopUnstartedAndRepeated checks Stop works before Start and more than once, and a later Start after Stop does nothing.
func TestRunnerStopUnstartedAndRepeated(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.svc.Stop()
	f.svc.Stop()
	if !f.svc.Idle() {
		t.Fatal("Idle = false after stopping an unstarted module")
	}
	if err := f.svc.Start(t.Context()); err != nil {
		t.Fatalf("Start after Stop: %v", err)
	}
	if !f.svc.Idle() {
		t.Fatal("Idle = false after Start following Stop")
	}
	f.clk.Advance(10 * time.Minute)
	for range 50 {
		runtime.Gosched()
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 0 {
		t.Fatalf("List calls after Start following Stop = %d, want 0", got)
	}

	second := f.newService()
	startRunner(t, second)
	waitRunnerIdle(t, second)
	stopRunner(t, second)
	stopRunner(t, second)
	if !second.Idle() {
		t.Fatal("Idle = false after repeated Stop")
	}
}

func newRunnerFixtureOnDB(t *testing.T, db *gorm.DB, now time.Time, interval, grace time.Duration, rulesPath string) *runnerFixture {
	t.Helper()
	clk := newRunnerClock(now)
	f := &runnerFixture{
		t:         t,
		db:        db,
		led:       newFakeLedger(),
		ext:       newFakeExternal(),
		notifier:  &fakeNotifier{},
		clk:       clk,
		opts:      Options{Clock: clk, Rules: rulesPath, Interval: interval, Grace: grace},
		now:       now,
		rulesPath: rulesPath,
	}
	f.svc = f.newService()
	return f
}

// TestRunnerProjectFailureDoesNotStopOthers checks one project's check error does not stop later projects and all project errors are joined with project names.
func TestRunnerProjectFailureDoesNotStopOthers(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, 0, "")
	f.addProject(1, "example/a")
	f.addProject(2, "example/b")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 201)
	facts2 := external.Facts{
		Issues: []external.Issue{{Number: 99, Title: "issue ninety-nine", Open: true}},
		ReadAt: checkReadAt(checkBase),
	}
	project1Err := errors.New("project one facts failed")
	f.ext.putFactsFn(func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		switch id {
		case 1:
			return external.Facts{}, project1Err
		case 2:
			return facts2, nil
		default:
			return external.Facts{}, nil
		}
	})

	err := f.svc.runScheduled(t.Context())
	if !errors.Is(err, project1Err) {
		t.Fatalf("runScheduled error = %v, want %v", err, project1Err)
	}
	if text := err.Error(); !strings.Contains(text, "example/a") || !strings.Contains(text, "1") {
		t.Errorf("runScheduled error text = %q, want project 1 or example/a", text)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %+v, want only project 2's anomaly", rows)
	}
	row := rows[0]
	if row.ProjectID != 2 || row.Kind != KindIssueUnrecorded || row.Key != "issue/99" || row.RaisedAt == nil || row.NotifiedAt == nil {
		t.Fatalf("project 2 anomaly = %+v, want raised and notified issue-unrecorded for issue 99", row)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ProjectID != 2 {
		t.Fatalf("notices = %+v, want only project 2's notice", notices)
	}

	second1Err := errors.New("project one second failure")
	second2Err := errors.New("project two second failure")
	f.ext.putFactsFn(func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id == 1 {
			return external.Facts{}, second1Err
		}
		return external.Facts{}, second2Err
	})
	err = f.svc.runScheduled(t.Context())
	if !errors.Is(err, second1Err) || !errors.Is(err, second2Err) {
		t.Fatalf("both-failed runScheduled error = %v, want both project errors", err)
	}
	text := err.Error()
	if !strings.Contains(text, "example/a") || !strings.Contains(text, "example/b") {
		t.Errorf("both-failed error text = %q, want both project names", text)
	}
}

// TestRunnerScheduledAndImmediateChecksMutuallyExclusive checks an immediate check waits for an in-flight scheduled check before reading inputs.
func TestRunnerScheduledAndImmediateChecksMutuallyExclusive(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})
	facts := external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(checkBase.Add(6 * time.Second)),
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	var enteredOnce sync.Once
	f.ext.putNotReachable(func(ctx context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	var armed, released atomic.Bool
	earlyFacts := make(chan struct{})
	var earlyOnce sync.Once
	f.ext.putFactsFn(func(_ *gorm.DB, _ external.ProjectID) (external.Facts, error) {
		if armed.Load() && !released.Load() {
			earlyOnce.Do(func() { close(earlyFacts) })
		}
		return facts, nil
	})

	startRunner(t, f.svc)
	waitChannel(t, "scheduled NotReachable call", entered)
	factsBefore := fakeExternalMethodCalls(f.ext, "Facts")
	armed.Store(true)

	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitForRunner(t, "immediate beat", func() bool {
		alive, ok := runnerAlive(t, f.db)
		return ok && alive.At != nil && alive.At.Equal(checkBase.Add(immediateWait))
	})
	select {
	case <-earlyFacts:
		t.Fatal("immediate check read external facts while the scheduled check was still running")
	case <-time.After(200 * time.Millisecond):
	}
	if got := fakeExternalMethodCalls(f.ext, "Facts"); got != factsBefore {
		t.Fatalf("Facts calls while scheduled check is blocked = %d, want unchanged %d", got, factsBefore)
	}
	if f.svc.Idle() {
		t.Fatal("Idle = true while scheduled and immediate checks are blocked")
	}

	released.Store(true)
	releaseNow()
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "Facts"); got <= factsBefore {
		t.Fatalf("Facts calls after release = %d, want more than %d", got, factsBefore)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ProjectID != 1 || notices[0].ItemID != 10 {
		t.Fatalf("notices after release = %+v, want one for task 10", notices)
	}
}

// TestRunnerClockRollbackDiscardsInFlightCheck checks an in-flight check is discarded when a clock rollback rewrites alive during its run and the next check raises within grace.
func TestRunnerClockRollbackDiscardsInFlightCheck(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, 20*time.Minute, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
	f.ext.putFacts(1, external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "issue five", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(checkBase),
	})
	ctx := t.Context()
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("initial beat: %v", err)
	}
	emptyRules := checkEmptyRules(t)
	rollback := checkBase.Add(-24 * time.Hour)
	var hookErr error
	var rollbackOnce sync.Once
	f.ext.putNotReachable(func(inner context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
		rollbackOnce.Do(func() {
			f.clk.Set(rollback)
			_, hookErr = f.svc.beat(inner)
		})
		return nil, nil
	})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: checkBase, Rules: emptyRules}); err != nil {
		t.Fatalf("check before rollback: %v", err)
	}
	if hookErr != nil {
		t.Fatalf("beat during NotReachable: %v", hookErr)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies after discarded check = %+v, want none", rows)
	}

	f.ext.putFacts(1, external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "issue five", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", rollback.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(rollback),
	})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: rollback, Rules: emptyRules}); err != nil {
		t.Fatalf("check after rollback: %v", err)
	}
	afterGrace := rollback.Add(20 * time.Minute)
	f.clk.Set(afterGrace)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("grace beat: %v", err)
	}
	f.ext.putFacts(1, external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "issue five", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", rollback.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(afterGrace),
	})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: afterGrace, Rules: emptyRules}); err != nil {
		t.Fatalf("check after grace: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindIssueUnrecorded || rows[0].Key != "issue/5" || rows[0].RaisedAt == nil {
		t.Fatalf("anomalies after grace = %+v, want raised issue-unrecorded for issue 5", rows)
	}
	if !rows[0].Since.Equal(rollback) {
		t.Errorf("raised anomaly since = %v, want %v", rows[0].Since, rollback)
	}
}

// TestRunnerClockRollbackSameRoundSecondProject checks a second project in the same scheduled round discards its check when alive already moved back before the round's time, and its anomaly is raised after grace.
func TestRunnerClockRollbackSameRoundSecondProject(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, 20*time.Minute, "")
	f.addProject(1, "example/app")
	f.addProject(2, "example/other")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 102)
	runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
	f.ext.putFacts(1, external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "issue five", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(checkBase),
	})
	f.ext.putFacts(2, external.Facts{
		Issues: []external.Issue{{Number: 9, Title: "issue nine", Open: true}},
		ReadAt: checkReadAt(checkBase),
	})
	ctx := t.Context()
	emptyRules := checkEmptyRules(t)
	rollback := checkBase.Add(-24 * time.Hour)
	var hookErr error
	var rollbackOnce sync.Once
	f.ext.putNotReachable(func(inner context.Context, id external.ProjectID, _ string, _ []string) ([]string, error) {
		if id == 1 {
			rollbackOnce.Do(func() {
				f.clk.Set(rollback)
				_, hookErr = f.svc.beat(inner)
			})
		}
		return nil, nil
	})
	if err := f.svc.runScheduled(ctx); err != nil {
		t.Fatalf("scheduled round: %v", err)
	}
	if hookErr != nil {
		t.Fatalf("beat during NotReachable: %v", hookErr)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(rollback) {
		t.Fatalf("alive after rollback = %+v, want %v", alive, rollback)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies after rolled-back round = %+v, want none", rows)
	}

	facts := external.Facts{
		Issues: []external.Issue{{Number: 9, Title: "issue nine", Open: true}},
		ReadAt: checkReadAt(rollback),
	}
	f.ext.putFacts(2, facts)
	if err := f.svc.check(ctx, checkRequest{Project: 2, Now: rollback, Rules: emptyRules}); err != nil {
		t.Fatalf("check after rollback: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ProjectID != 2 || rows[0].Kind != KindIssueUnrecorded || rows[0].Key != "issue/9" {
		t.Fatalf("anomalies after rollback = %+v, want watching issue-unrecorded for issue 9", rows)
	}
	if rows[0].RaisedAt != nil {
		t.Fatalf("anomaly raised before grace = %+v", rows[0])
	}
	if !rows[0].Since.Equal(rollback) {
		t.Fatalf("watching anomaly since = %v, want %v", rows[0].Since, rollback)
	}

	afterGrace := rollback.Add(20 * time.Minute)
	f.clk.Set(afterGrace)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("grace beat: %v", err)
	}
	facts.ReadAt = checkReadAt(afterGrace)
	f.ext.putFacts(2, facts)
	if err := f.svc.check(ctx, checkRequest{Project: 2, Now: afterGrace, Rules: emptyRules}); err != nil {
		t.Fatalf("check after grace: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindIssueUnrecorded || rows[0].Key != "issue/9" || rows[0].RaisedAt == nil {
		t.Fatalf("anomalies after grace = %+v, want raised issue-unrecorded for issue 9", rows)
	}
	if !rows[0].Since.Equal(rollback) {
		t.Errorf("raised anomaly since = %v, want %v", rows[0].Since, rollback)
	}
}

// TestBeatRollbackUpdatesClearedDismissedAt checks a beat rollback rewrites future dismissed_at on a cleared row so the cleared time limit reappears after one full limit.
func TestBeatRollbackUpdatesClearedDismissedAt(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, 30*time.Minute, "")
	f.addProject(1, "example/app")
	parsed, err := rules.Parse([]byte(runnerTimingRules("30m")))
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	ctx := t.Context()
	rollback := checkBase
	future := rollback.Add(24 * time.Hour)
	f.clk.Set(future)
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(future)})
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("future beat: %v", err)
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Status: ledger.EventDispatched, StepStartedAt: future.Add(-40 * time.Minute), Owner: 101,
	})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: future, Rules: parsed}); err != nil {
		t.Fatalf("initial check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindOverdue || rows[0].RaisedAt == nil {
		t.Fatalf("initial anomalies = %+v, want raised overdue", rows)
	}
	first := rows[0]
	if err := dbtx.Write(ctx, f.db, func(tx *gorm.DB) error {
		_, _, dismissErr := f.svc.dismiss(tx, 101, []AnomalyID{first.ID}, "known", future)
		return dismissErr
	}); err != nil {
		t.Fatalf("dismiss overdue: %v", err)
	}

	later := future.Add(31 * time.Minute)
	f.clk.Set(later)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("later beat: %v", err)
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Status: ledger.EventDispatched, StepStartedAt: rollback.Add(-time.Hour), Owner: 101,
	})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(later)})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: later, Rules: parsed}); err != nil {
		t.Fatalf("basis-change check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies after basis change = %d, want 2: %+v", len(rows), rows)
	}
	var newID AnomalyID
	for _, row := range rows {
		if row.ID == first.ID {
			if row.ClearedAt == nil || !row.ClearedAt.Equal(later) || row.DismissedAt == nil || !row.DismissedAt.Equal(future) {
				t.Fatalf("old dismissed row after basis change = %+v, want cleared at %v with dismissal %v", row, later, future)
			}
			continue
		}
		if row.Kind != KindOverdue || row.RaisedAt == nil || !row.RaisedAt.Equal(later) {
			t.Fatalf("new overdue row = %+v, want raised at %v", row, later)
		}
		newID = row.ID
	}
	if newID == 0 {
		t.Fatal("no replacement overdue row was created")
	}

	f.clk.Set(rollback)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("rollback beat: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	for _, row := range rows {
		if row.ID == first.ID && (row.DismissedAt == nil || !row.DismissedAt.Equal(rollback)) {
			t.Fatalf("cleared dismissed_at after rollback = %v, want %v", row.DismissedAt, rollback)
		}
		if row.ID == newID && !row.Since.Equal(rollback) {
			t.Fatalf("new row since after rollback = %v, want %v", row.Since, rollback)
		}
	}

	final := rollback.Add(31 * time.Minute)
	f.clk.Set(final)
	if _, err := f.svc.beat(ctx); err != nil {
		t.Fatalf("final beat: %v", err)
	}
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(final)})
	if err := f.svc.check(ctx, checkRequest{Project: 1, Now: final, Rules: parsed}); err != nil {
		t.Fatalf("post-rollback check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	var replacement *anomalyRow
	for i := range rows {
		if rows[i].ID == newID {
			replacement = &rows[i]
		}
	}
	if replacement == nil || replacement.ClearedAt != nil || replacement.RaisedAt == nil {
		t.Fatalf("replacement overdue row after rollback = %+v, want live and raised", replacement)
	}
}

// TestBeatFailEachWrite checks beat remains atomic when any write statement fails in both its gap and rollback paths.
func TestBeatFailEachWrite(t *testing.T) {
	t.Parallel()

	t.Run("gap and alive", func(t *testing.T) {
		t.Parallel()
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-beat-gap-write-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t), faultModule)
		f := newRunnerFixtureOnDB(t, db, checkBase, time.Minute, time.Minute, "")
		ctx := t.Context()
		if _, err := f.svc.beat(ctx); err != nil {
			t.Fatalf("initial beat: %v", err)
		}
		f.clk.Advance(4 * time.Minute)
		dbtest.FailEachWrite(t, db, fault, func() error {
			_, err := f.svc.beat(ctx)
			return err
		})
		wantEnd := checkBase.Add(4 * time.Minute)
		gaps := runnerGaps(t, db)
		if len(gaps) != 1 || !gaps[0].From.Equal(checkBase) || !gaps[0].To.Equal(wantEnd) {
			t.Fatalf("gaps after FailEachWrite = %+v, want one from %v to %v", gaps, checkBase, wantEnd)
		}
		alive, ok := runnerAlive(t, db)
		if !ok || alive.At == nil || !alive.At.Equal(wantEnd) {
			t.Fatalf("alive after FailEachWrite = %+v, want %v", alive, wantEnd)
		}
	})

	t.Run("rollback and alive", func(t *testing.T) {
		t.Parallel()
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-beat-rollback-write-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t), faultModule)
		f := newRunnerFixtureOnDB(t, db, checkBase, time.Minute, time.Minute, "")
		ctx := t.Context()
		if _, err := f.svc.beat(ctx); err != nil {
			t.Fatalf("initial beat: %v", err)
		}
		f.clk.Advance(24 * time.Hour)
		if _, err := f.svc.beat(ctx); err != nil {
			t.Fatalf("future beat: %v", err)
		}
		futureStart := gapRow{From: checkBase.Add(2 * time.Hour), To: checkBase.Add(3 * time.Hour)}
		futureTo := gapRow{From: checkBase.Add(-20 * time.Minute), To: checkBase.Add(5 * time.Hour)}
		for _, row := range []*gapRow{&futureStart, &futureTo} {
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("insert gap %+v: %v", row, err)
			}
		}
		tell, err := encodeTell([]rules.Role{rules.RoleOwner})
		if err != nil {
			t.Fatalf("encodeTell: %v", err)
		}
		basis, err := encodeBasis("reopened:-", nil)
		if err != nil {
			t.Fatalf("encodeBasis: %v", err)
		}
		liveSince := anomalyRow{
			ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/1",
			Since: checkBase.Add(5 * time.Hour), Text: "future since", Tell: tell, Basis: basis,
		}
		liveDismissed := anomalyRow{
			ProjectID: 1, Kind: KindIssueUnrecorded, Key: "issue/2",
			Since: checkBase.Add(-5 * time.Minute), Text: "future dismissed", Tell: tell, Basis: basis,
			RaisedAt:    runnerTimePtr(checkBase.Add(-4 * time.Minute)),
			DismissedAt: runnerTimePtr(checkBase.Add(5 * time.Hour)), DismissedBasis: &basis,
		}
		for _, row := range []*anomalyRow{&liveSince, &liveDismissed} {
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("insert anomaly %+v: %v", row, err)
			}
		}
		rollback := checkBase.Add(time.Minute)
		f.clk.Set(rollback)
		dbtest.FailEachWrite(t, db, fault, func() error {
			_, err := f.svc.beat(ctx)
			return err
		})
		alive, ok := runnerAlive(t, db)
		if !ok || alive.At == nil || !alive.At.Equal(rollback) {
			t.Fatalf("alive after rollback FailEachWrite = %+v, want %v", alive, rollback)
		}
		for _, row := range runnerGaps(t, db) {
			if row.From.Equal(futureStart.From) {
				t.Errorf("future-start gap was not deleted: %+v", row)
			}
			if row.From.Equal(futureTo.From) && !row.To.Equal(rollback) {
				t.Errorf("future-to gap = %+v, want to truncated to %v", row, rollback)
			}
		}
		for _, row := range loadCheckAnomalies(t, db) {
			switch row.Key {
			case "issue/1":
				if !row.Since.Equal(rollback) {
					t.Errorf("live since = %v, want %v", row.Since, rollback)
				}
			case "issue/2":
				if row.DismissedAt == nil || !row.DismissedAt.Equal(rollback) {
					t.Errorf("live dismissed_at = %v, want %v", row.DismissedAt, rollback)
				}
			}
		}
	})
}

// TestRunnerScheduledProjectPanicIsolated checks a panic in one project's scheduled check is logged with a stack and later projects still complete and notify.
func TestRunnerScheduledProjectPanicIsolated(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, 0, "")
	buf, logger := newTestLogger()
	f.svc.logger = logger
	f.addProject(1, "example/a")
	f.addProject(2, "example/b")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 201)
	facts2 := external.Facts{
		Issues: []external.Issue{{Number: 99, Title: "issue ninety-nine", Open: true}},
		ReadAt: checkReadAt(checkBase),
	}
	f.ext.putFactsFn(func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id == 1 {
			panic("scheduled boom")
		}
		return facts2, nil
	})

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	logText := buf.String()
	if !strings.Contains(logText, "scheduled check panicked") || !strings.Contains(logText, "scheduled boom") {
		t.Fatalf("log = %q, want project 1 panic record", logText)
	}
	if !strings.Contains(logText, "project=1") || !strings.Contains(logText, "goroutine") {
		t.Errorf("log = %q, want project 1 and a stack", logText)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ProjectID != 2 || rows[0].Kind != KindIssueUnrecorded || rows[0].RaisedAt == nil {
		t.Fatalf("anomalies after project 1 panic = %+v, want raised project 2 anomaly", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 || notices[0].ProjectID != 2 {
		t.Fatalf("notices after project 1 panic = %+v, want one for project 2", notices)
	}
}

// TestRunnerLogsCheckDurations checks scheduled rounds and immediate checks log their elapsed durations from the injected clock.
func TestRunnerLogsCheckDurations(t *testing.T) {
	t.Parallel()

	t.Run("scheduled round", func(t *testing.T) {
		t.Parallel()
		f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
		buf, logger := newTestLogger()
		f.svc.logger = logger
		f.addProject(1, "example/app")
		f.led.putOwners(1, 101)
		runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
		f.ext.putFacts(1, external.Facts{
			Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
			TargetHead: "target-a",
			ReadAt:     checkReadAt(checkBase),
		})
		var advanced atomic.Bool
		f.ext.putNotReachable(func(_ context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
			if advanced.CompareAndSwap(false, true) {
				f.clk.Advance(7 * time.Second)
			}
			return nil, nil
		})
		startRunner(t, f.svc)
		waitRunnerIdle(t, f.svc)
		logText := buf.String()
		if !strings.Contains(logText, "scheduled round finished") || !strings.Contains(logText, "duration=7s") {
			t.Fatalf("log = %q, want scheduled round duration 7s", logText)
		}
	})

	t.Run("immediate check", func(t *testing.T) {
		t.Parallel()
		f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
		buf, logger := newTestLogger()
		f.svc.logger = logger
		f.addProject(1, "example/app")
		f.led.putOwners(1, 101)
		runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
		f.led.putItem(ledger.Item{
			ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
			Issue: 5, Status: ledger.EventStarted, Owner: 101,
		})
		facts := external.Facts{
			Issues:     []external.Issue{{Number: 5, Title: "task issue", Open: true}},
			Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
			TargetHead: "target-a",
			ReadAt:     checkReadAt(checkBase.Add(6 * time.Second)),
		}
		f.ext.putFacts(1, facts)
		var armed, advanced atomic.Bool
		f.ext.putNotReachable(func(_ context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
			if armed.Load() && advanced.CompareAndSwap(false, true) {
				f.clk.Advance(7 * time.Second)
			}
			return nil, nil
		})
		startRunner(t, f.svc)
		waitRunnerIdle(t, f.svc)
		buf.Reset()
		armed.Store(true)
		completed := ledger.Item{
			ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
			Issue: 5, Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
		}
		f.led.putItem(completed)
		f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
		f.led.signalChanges()
		waitForRunner(t, "five-second wait registration", func() bool {
			return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
		})
		f.clk.Advance(immediateWait)
		waitRunnerIdle(t, f.svc)
		logText := buf.String()
		if !strings.Contains(logText, "immediate check finished") || !strings.Contains(logText, "duration=7s") {
			t.Fatalf("log = %q, want immediate check duration 7s", logText)
		}
	})
}
