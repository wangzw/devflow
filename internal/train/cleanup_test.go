package train

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

const cleanupTestHang = 5 * time.Second

var cleanupTestBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type cleanupTestTimer struct {
	at time.Time
	ch chan time.Time
}

type cleanupTestClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*cleanupTestTimer
	afterCh chan time.Duration
}

func newCleanupTestClock(now time.Time) *cleanupTestClock {
	return &cleanupTestClock{now: now.UTC(), afterCh: make(chan time.Duration, 16)}
}

func (c *cleanupTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.UTC()
}

func (c *cleanupTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, &cleanupTestTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.afterCh <- d:
	default:
	}
	return ch
}

func (c *cleanupTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	remaining := c.timers[:0]
	var ready []*cleanupTestTimer
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			ready = append(ready, timer)
			continue
		}
		remaining = append(remaining, timer)
	}
	c.timers = remaining
	c.mu.Unlock()
	for _, timer := range ready {
		timer.ch <- now
	}
}

func (c *cleanupTestClock) waitForAfter(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.afterCh:
		return d
	case <-time.After(cleanupTestHang):
		t.Fatal("timed out waiting for clock.After")
		return 0
	}
}

type cleanupTestLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *cleanupTestLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *cleanupTestLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type cleanupTestBackground struct{}

func (*cleanupTestBackground) Start(context.Context) error    { return nil }
func (*cleanupTestBackground) Stop(context.Context) error     { return nil }
func (*cleanupTestBackground) WaitIdle(context.Context) error { return nil }

type cleanupTestEnv struct {
	svc  *Service
	db   *gorm.DB
	clk  *cleanupTestClock
	logs *cleanupTestLogBuffer
}

func cleanupTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func cleanupTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func cleanupTestService(t *testing.T, db *gorm.DB, clk *cleanupTestClock, logs *cleanupTestLogBuffer, cfg Config, project external.Project) *Service {
	t.Helper()
	if logs == nil {
		logs = &cleanupTestLogBuffer{}
	}
	var svc *Service
	withIsolatedRuntimeSeams(t, func() {
		var err error
		svc, err = New(Options{
			Project: project,
			Config:  cfg,
			DB:      db,
			Logger:  slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Clock:   clk,
		})
		if err != nil {
			t.Fatalf("creating cleanup test service: %v", err)
		}
	})
	t.Cleanup(svc.workCancel)
	return svc
}

func newCleanupTestEnv(t *testing.T, configure func(*Config)) *cleanupTestEnv {
	t.Helper()
	cfg := cleanupTestConfig()
	if configure != nil {
		configure(&cfg)
	}
	clk := newCleanupTestClock(cleanupTestBaseTime)
	db := newStoreTestDB(t)
	logs := &cleanupTestLogBuffer{}
	svc := cleanupTestService(t, db, clk, logs, cfg, cleanupTestProject(7, "acme/app"))
	return &cleanupTestEnv{svc: svc, db: db, clk: clk, logs: logs}
}

func cleanupTestEventDraft(at time.Time, reason string) EventDraft {
	return EventDraft{
		Type:    "target_paused",
		At:      at.UTC(),
		Payload: map[string]any{"target": "main", "reason": reason, "requested_by": "tester"},
	}
}

func cleanupTestSegmentRow(repo, target, branch, state string, accepted time.Time, ended *time.Time) segmentRow {
	return segmentRow{
		Repo:        repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        "base-" + branch,
		Head:        "head-" + branch,
		RequestedBy: "tester",
		State:       state,
		AcceptedAt:  accepted.UTC(),
		Ended:       ended,
	}
}

func cleanupTestSeedSegment(t *testing.T, db *gorm.DB, st *store, row segmentRow, githubRunID int64, runEnded *time.Time, nullFailure bool) (segmentRow, runRow) {
	t.Helper()
	if err := st.insertSegment(db, &row); err != nil {
		t.Fatalf("inserting segment %s: %v", row.Branch, err)
	}
	if githubRunID == 0 {
		return row, runRow{}
	}
	started := row.AcceptedAt
	run := runRow{
		Repo:        row.Repo,
		SegmentID:   row.ID,
		GitHubRunID: githubRunID,
		RunAttempt:  1,
		URL:         fmt.Sprintf("https://example.test/runs/%d", githubRunID),
		Started:     &started,
		Ended:       runEnded,
		Verdict:     "failed",
		Conclusion:  "failure",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestExample"]`,
	}
	if err := st.insertRun(db, &run); err != nil {
		t.Fatalf("inserting run %d: %v", githubRunID, err)
	}
	runID := run.ID
	checkRun := checkRunRow{
		Repo:       row.Repo,
		RunID:      &runID,
		SegmentID:  row.ID,
		CheckRunID: githubRunID + 100000,
		Name:       "unit",
		AppID:      15368,
		Conclusion: "failure",
		State:      "completed",
		Started:    &started,
		Completed:  runEnded,
	}
	if err := st.insertCheckRun(db, &checkRun); err != nil {
		t.Fatalf("inserting check run for %d: %v", githubRunID, err)
	}
	failure := failureRow{
		RunID:      &runID,
		Source:     "check_run",
		CheckName:  "unit",
		AppID:      15368,
		Context:    "unit",
		Test:       "TestExample",
		Job:        "unit",
		Conclusion: "failure",
		Evidence:   `{}`,
	}
	if err := st.insertFailure(db, row.Repo, row.ID, failure, `[]`, 0); err != nil {
		t.Fatalf("inserting failure for segment %d: %v", row.ID, err)
	}
	if nullFailure {
		statusFailure := failureRow{
			Source:    "commit_status",
			CheckName: "ci/status",
			Context:   "ci/status",
			State:     "failure",
			TargetURL: "https://example.test/status",
			Evidence:  `{}`,
		}
		if err := st.insertFailure(db, row.Repo, row.ID, statusFailure, `[]`, 0); err != nil {
			t.Fatalf("inserting commit status failure for segment %d: %v", row.ID, err)
		}
	}
	return row, run
}

func cleanupTestSeedSubmitWindow(t *testing.T, db *gorm.DB, row submitWindowRow) submitWindowRow {
	t.Helper()
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("inserting submit window for session %d: %v", row.SessionID, err)
	}
	return row
}

func cleanupTestInsertAction(t *testing.T, db *gorm.DB, st *store, repo, target, kind, status string, created time.Time, finished *time.Time) int64 {
	t.Helper()
	id, err := st.insertAction(db, actionRow{
		Repo:     repo,
		Target:   target,
		Kind:     kind,
		Intent:   `{}`,
		Status:   status,
		Created:  created.UTC(),
		Finished: finished,
	})
	if err != nil {
		t.Fatalf("inserting %s action in %s: %v", status, repo, err)
	}
	return id
}

func cleanupTestCount(t *testing.T, db *gorm.DB, table, where string, args ...any) int64 {
	t.Helper()
	var count int64
	query := db.Table(table)
	if where != "" {
		query = query.Where(where, args...)
	}
	if err := query.Count(&count).Error; err != nil {
		t.Fatalf("counting %s where %q: %v", table, where, err)
	}
	return count
}

func cleanupTestRequireCount(t *testing.T, db *gorm.DB, table, where string, want int64, args ...any) {
	t.Helper()
	if got := cleanupTestCount(t, db, table, where, args...); got != want {
		t.Errorf("%s count where %q = %d, want %d", table, where, got, want)
	}
}

func cleanupTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(cleanupTestHang)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func cleanupTestWaitGoroutineGone(t *testing.T, name string) {
	t.Helper()
	deadline := time.Now().Add(cleanupTestHang)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		if !strings.Contains(string(buf[:n]), name) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine containing %q is still running", name)
		}
		time.Sleep(time.Millisecond)
	}
}

func cleanupTestBulkEvents(t *testing.T, db *gorm.DB, repo, target string, count int, at time.Time) (int64, int64) {
	t.Helper()
	var maxID int64
	if err := db.Table("train_events").Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		t.Fatalf("reading max event id: %v", err)
	}
	rows := make([]eventRow, count)
	for i := range rows {
		rows[i] = eventRow{
			ID:      maxID + int64(i) + 1,
			Repo:    repo,
			Target:  target,
			At:      at.UTC(),
			Type:    "target_paused",
			Payload: `{"schema_version":1}`,
		}
	}
	if err := db.CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("bulk inserting events: %v", err)
	}
	last := maxID + int64(count)
	if err := db.Table("train_targets").
		Where("repo = ? AND target = ?", repo, target).
		UpdateColumn("last_cursor", gorm.Expr("MAX(last_cursor, ?)", last)).Error; err != nil {
		t.Fatalf("updating last_cursor: %v", err)
	}
	return maxID + 1, last
}

func cleanupTestBulkActions(t *testing.T, db *gorm.DB, repo, target string, count int, at time.Time, status string) (int64, int64) {
	t.Helper()
	var maxID int64
	if err := db.Table("train_actions").Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		t.Fatalf("reading max action id: %v", err)
	}
	finished := at.UTC()
	rows := make([]actionRow, count)
	for i := range rows {
		rows[i] = actionRow{
			ID:       maxID + int64(i) + 1,
			Repo:     repo,
			Target:   target,
			Kind:     "land",
			Intent:   `{}`,
			Status:   status,
			Created:  at.UTC(),
			Finished: &finished,
		}
	}
	if err := db.CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("bulk inserting actions: %v", err)
	}
	return maxID + 1, maxID + int64(count)
}

func cleanupTestBulkSegments(t *testing.T, db *gorm.DB, repo, target string, count int, at time.Time) (int64, int64) {
	t.Helper()
	var maxID int64
	if err := db.Table("train_segments").Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		t.Fatalf("reading max segment id: %v", err)
	}
	ended := at.UTC()
	accepted := at.Add(-time.Hour).UTC()
	rows := make([]segmentRow, count)
	for i := range rows {
		id := maxID + int64(i) + 1
		rows[i] = segmentRow{
			ID:          id,
			Repo:        repo,
			Target:      target,
			Branch:      fmt.Sprintf("train/%s/batch-%d", target, id),
			Kind:        "segment",
			Base:        fmt.Sprintf("base-%d", id),
			Head:        fmt.Sprintf("head-%d", id),
			RequestedBy: "tester",
			State:       "landed",
			AcceptedAt:  accepted,
			Ended:       &ended,
		}
	}
	if err := db.CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("bulk inserting segments: %v", err)
	}
	return maxID + 1, maxID + int64(count)
}

// TestCleanupRetentionRemovesExpiredHistory checks retention cleanup removes
// expired segments with cascades, finished actions and old events while
// keeping active, boundary and recent rows.
func TestCleanupRetentionRemovesExpiredHistory(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 45 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	old := env.clk.Now()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "integ")

	oldEvents, _ := storeTestAppend(t, env.db, env.svc.store, repo, "main",
		cleanupTestEventDraft(old.Add(-2*time.Hour), "old-1"),
		cleanupTestEventDraft(old.Add(-time.Hour), "old-2"),
	)

	oldEnded := old.UTC()
	expiredLanded, expiredLandedRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/expired-landed", "landed", old.Add(-3*time.Hour), &oldEnded), 9001, &oldEnded, true)
	expiredVoided, expiredVoidedRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "integ", "train/integ/expired-voided", "voided", old.Add(-4*time.Hour), &oldEnded), 9002, &oldEnded, false)

	pendingFinished := old.Add(-time.Minute)
	pendingActionOld := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "delete_branch", "pending", old.Add(-3*time.Hour), &pendingFinished)
	doneActionOld := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "delete_branch", "done", old.Add(-2*time.Hour), &oldEnded)
	failedActionOld := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "integ", "land", "failed", old.Add(-2*time.Hour), &oldEnded)

	env.clk.Advance(60 * 24 * time.Hour)
	now := env.clk.Now()
	historyCutoff := now.Add(-env.svc.cfg.HistoryRetention)
	eventCutoff := now.Add(-env.svc.cfg.EventRetention)

	boundaryLanded, boundaryLandedRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/boundary-landed", "landed", historyCutoff.Add(-time.Hour), &historyCutoff), 9003, &historyCutoff, false)
	recentEnded := now.Add(-time.Hour)
	recentLanded, recentLandedRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/recent-landed", "landed", now.Add(-2*time.Hour), &recentEnded), 9004, &recentEnded, false)

	checkingStarted := old.Add(-5 * time.Hour)
	activeChecking, activeCheckingRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/active-checking", "checking", checkingStarted, nil), 9005, nil, false)
	activePassed, _ := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/active-passed", "passed", now.Add(-2*time.Hour), nil), 0, nil, false)
	activeFailed, _ := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/active-failed", "failed", now.Add(-2*time.Hour), nil), 0, nil, false)
	activeAccepted, _ := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "integ", "train/integ/active-accepted", "accepted", old.Add(-10*time.Hour), nil), 0, nil, false)

	doneActionBoundary := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "delete_branch", "done", historyCutoff.Add(-time.Hour), &historyCutoff)
	doneActionRecent := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "delete_branch", "done", now.Add(-2*time.Hour), &recentEnded)
	failedActionRecent := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "integ", "land", "failed", now.Add(-2*time.Hour), &recentEnded)
	otherActionOld := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "land", "running", old.Add(-2*time.Hour), &oldEnded)

	boundaryEventAt := eventCutoff
	recentEventAt := now.Add(-time.Hour)
	justExpiredEventAt := eventCutoff.Add(-time.Second)
	followingEvents, _ := storeTestAppend(t, env.db, env.svc.store, repo, "main",
		cleanupTestEventDraft(boundaryEventAt, "boundary"),
		cleanupTestEventDraft(recentEventAt, "recent"),
		cleanupTestEventDraft(justExpiredEventAt, "just-expired"),
	)
	if len(followingEvents) != 3 {
		t.Fatalf("following events = %d, want 3", len(followingEvents))
	}
	retainedEventIDs := map[int64]bool{
		followingEvents[0].ID: true,
		followingEvents[1].ID: true,
	}
	justExpiredEventID := followingEvents[2].ID

	released := string(submitWindowEndReasonReleased)
	expiredWindowEndedAt := eventCutoff.Add(-time.Hour)
	expiredWindow := cleanupTestSeedSubmitWindow(t, env.db, submitWindowRow{
		Repo: repo, Target: "main", SessionID: 701, RequestedBy: "tester", Segments: 1,
		State: string(submitWindowEnded), EndReason: &released,
		ClaimedAt: old.Add(-4 * time.Hour), EndedAt: &expiredWindowEndedAt,
	})
	boundaryWindow := cleanupTestSeedSubmitWindow(t, env.db, submitWindowRow{
		Repo: repo, Target: "main", SessionID: 702, RequestedBy: "tester", Segments: 1,
		State: string(submitWindowEnded), EndReason: &released,
		ClaimedAt: old.Add(-4 * time.Hour), EndedAt: &eventCutoff,
	})
	recentWindowEndedAt := now.Add(-time.Hour)
	recentWindow := cleanupTestSeedSubmitWindow(t, env.db, submitWindowRow{
		Repo: repo, Target: "main", SessionID: 703, RequestedBy: "tester", Segments: 1,
		State: string(submitWindowEnded), EndReason: &released,
		ClaimedAt: old.Add(-4 * time.Hour), EndedAt: &recentWindowEndedAt,
	})
	waitingClaimedAt := old.Add(-100 * time.Hour)
	waitingWindow := cleanupTestSeedSubmitWindow(t, env.db, submitWindowRow{
		Repo: repo, Target: "main", SessionID: 704, RequestedBy: "tester", Segments: 2,
		State: string(submitWindowWaiting), ClaimedAt: waitingClaimedAt,
	})
	heldGrantedAt := old.Add(-100 * time.Hour)
	heldExpiresAt := heldGrantedAt.Add(5 * time.Minute)
	heldWindow := cleanupTestSeedSubmitWindow(t, env.db, submitWindowRow{
		Repo: repo, Target: "main", SessionID: 705, RequestedBy: "tester", Segments: 2,
		State: string(submitWindowHeld), ClaimedAt: heldGrantedAt,
		GrantedAt: &heldGrantedAt, ExpiresAt: &heldExpiresAt,
	})

	mainBefore, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading main target before cleanup: found=%v err=%v", found, err)
	}
	integBefore, found, err := env.svc.store.targetByKey(env.db, repo, "integ")
	if err != nil || !found {
		t.Fatalf("loading integ target before cleanup: found=%v err=%v", found, err)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if stats.segments != 2 || stats.actions != 2 || stats.events != 3 || stats.submitWindows != 1 {
		t.Errorf("cleanup stats = %+v, want segments=2 actions=2 events=3 submit_windows=1", stats)
	}
	if stats.batches != 4 || stats.maxBatch != 3 {
		t.Errorf("cleanup batches = %d max=%d, want 4/3", stats.batches, stats.maxBatch)
	}

	cleanupTestRequireCount(t, env.db, "train_submit_windows", "id = ?", 0, expiredWindow.ID)
	for _, id := range []int64{boundaryWindow.ID, recentWindow.ID, waitingWindow.ID, heldWindow.ID} {
		cleanupTestRequireCount(t, env.db, "train_submit_windows", "id = ?", 1, id)
	}

	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 0, expiredLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 0, expiredVoided.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "segment_id = ?", 0, expiredLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "segment_id = ?", 0, expiredVoided.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 0, expiredLandedRun.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 0, expiredVoidedRun.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 0, expiredLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 0, expiredVoided.ID)

	for _, id := range []int64{
		boundaryLanded.ID,
		recentLanded.ID,
		activeChecking.ID,
		activePassed.ID,
		activeFailed.ID,
		activeAccepted.ID,
	} {
		cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, id)
	}
	cleanupTestRequireCount(t, env.db, "train_runs", "segment_id = ?", 1, boundaryLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "segment_id = ?", 1, recentLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "segment_id = ?", 1, activeChecking.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 1, boundaryLandedRun.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 1, recentLandedRun.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 1, activeCheckingRun.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 1, boundaryLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 1, recentLanded.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 1, activeChecking.ID)

	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 0, doneActionOld)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 0, failedActionOld)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, pendingActionOld)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, doneActionBoundary)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, doneActionRecent)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, failedActionRecent)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, otherActionOld)

	for _, oldEvent := range oldEvents {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, oldEvent.ID)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, justExpiredEventID)
	remainingEvents, err := env.svc.store.eventsAfter(env.db, repo, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("reading remaining events: %v", err)
	}
	if len(remainingEvents) != len(retainedEventIDs) {
		t.Errorf("remaining events = %d, want %d", len(remainingEvents), len(retainedEventIDs))
	}
	for _, event := range remainingEvents {
		if !retainedEventIDs[event.ID] {
			t.Errorf("unexpected retained event id=%d type=%s", event.ID, event.Type)
		}
	}

	mainAfter, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading main target after cleanup: found=%v err=%v", found, err)
	}
	wantMain := mainBefore
	wantMain.CleanedEventID = justExpiredEventID
	if !reflect.DeepEqual(mainAfter, wantMain) {
		t.Errorf("main target changed during cleanup: before=%+v after=%+v want cleaned=%d", mainBefore, mainAfter, justExpiredEventID)
	}
	integAfter, found, err := env.svc.store.targetByKey(env.db, repo, "integ")
	if err != nil || !found {
		t.Fatalf("loading integ target after cleanup: found=%v err=%v", found, err)
	}
	if !reflect.DeepEqual(integAfter, integBefore) {
		t.Errorf("integ target changed during cleanup: before=%+v after=%+v", integBefore, integAfter)
	}
	cleanupTestRequireCount(t, env.db, "train_targets", "", 2)
}

// TestCleanupBatchesAtMost1000 checks each cleanup batch selects at most 1000
// rows and loops until every expired row for this project is removed.
func TestCleanupBatchesAtMost1000(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	old := env.clk.Now().Add(-31 * 24 * time.Hour)

	cleanupTestBulkSegments(t, env.db, repo, "main", 1005, old)
	cleanupTestBulkActions(t, env.db, repo, "main", 1205, old, "done")
	firstEventID, lastEventID := cleanupTestBulkEvents(t, env.db, repo, "main", 2501, old)
	if firstEventID != 1 || lastEventID != 2501 {
		t.Fatalf("bulk events ids = %d..%d, want 1..2501", firstEventID, lastEventID)
	}

	now := env.clk.Now()
	recentEnded := now.Add(-time.Hour)
	recentSegment, _ := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/recent", "landed", now.Add(-2*time.Hour), &recentEnded), 0, nil, false)
	recentAction := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "land", "done", now.Add(-2*time.Hour), &recentEnded)
	recentEvents, cursor := storeTestAppend(t, env.db, env.svc.store, repo, "main", cleanupTestEventDraft(now.Add(-time.Hour), "recent"))
	if cursor != 2502 || len(recentEvents) != 1 || recentEvents[0].ID != 2502 {
		t.Fatalf("recent event = %+v cursor=%d, want id 2502", recentEvents, cursor)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if stats.segments != 1005 || stats.actions != 1205 || stats.events != 2501 {
		t.Errorf("cleanup stats = %+v, want segments=1005 actions=1205 events=2501", stats)
	}
	if stats.maxBatch != 1000 {
		t.Errorf("cleanup max batch = %d, want 1000", stats.maxBatch)
	}
	if stats.batches != 7 {
		t.Errorf("cleanup batches = %d, want 7 (2 segments + 2 actions + 3 events)", stats.batches)
	}

	cleanupTestRequireCount(t, env.db, "train_segments", "", 1)
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, recentSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_actions", "", 1)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, recentAction)
	cleanupTestRequireCount(t, env.db, "train_events", "", 1)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, recentEvents[0].ID)

	row, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after batch cleanup: found=%v err=%v", found, err)
	}
	if row.LastCursor != 2502 {
		t.Errorf("last_cursor after batch cleanup = %d, want 2502", row.LastCursor)
	}
	if row.CleanedEventID != lastEventID {
		t.Errorf("cleaned_event_id after batch cleanup = %d, want %d", row.CleanedEventID, lastEventID)
	}
}

// TestCleanupProjectIsolationSameTargetNames checks two Services sharing one
// database with identical target names only clean their own project's rows and
// update only their own cleaned_event_id cursor.
func TestCleanupProjectIsolationSameTargetNames(t *testing.T) {
	db := newStoreTestDB(t)
	clk := newCleanupTestClock(cleanupTestBaseTime)
	cfg := cleanupTestConfig()
	cfg.HistoryRetention = 30 * 24 * time.Hour
	cfg.EventRetention = 30 * 24 * time.Hour
	cfg.CleanupInterval = time.Hour
	svcA := cleanupTestService(t, db, clk, nil, cfg, cleanupTestProject(7, "acme/a"))
	svcB := cleanupTestService(t, db, clk, nil, cfg, cleanupTestProject(8, "acme/b"))
	repoA := svcA.repoKey()
	repoB := svcB.repoKey()
	if repoA == repoB {
		t.Fatalf("repo keys collide: %q", repoA)
	}
	stA, stB := svcA.store, svcB.store
	for _, repo := range []string{repoA, repoB} {
		for _, target := range []string{"main", "integ"} {
			storeTestSeedTarget(t, db, stA, repo, target)
		}
	}

	now := clk.Now()
	old := now.Add(-31 * 24 * time.Hour)
	oldEnded := old.UTC()
	recentEnded := now.Add(-time.Hour)

	segA, runA := cleanupTestSeedSegment(t, db, stA,
		cleanupTestSegmentRow(repoA, "main", "train/main/same-a", "landed", old.Add(-time.Hour), &oldEnded), 9101, &oldEnded, true)
	segAInteg, _ := cleanupTestSeedSegment(t, db, stA,
		cleanupTestSegmentRow(repoA, "integ", "train/integ/same-a", "voided", old.Add(-2*time.Hour), &oldEnded), 0, nil, false)
	freshA, _ := cleanupTestSeedSegment(t, db, stA,
		cleanupTestSegmentRow(repoA, "main", "train/main/fresh-a", "landed", now.Add(-2*time.Hour), &recentEnded), 0, nil, false)

	segB, runB := cleanupTestSeedSegment(t, db, stB,
		cleanupTestSegmentRow(repoB, "main", "train/main/same-b", "landed", old.Add(-time.Hour), &oldEnded), 9201, &oldEnded, true)
	segBInteg, _ := cleanupTestSeedSegment(t, db, stB,
		cleanupTestSegmentRow(repoB, "integ", "train/integ/same-b", "voided", old.Add(-2*time.Hour), &oldEnded), 0, nil, false)
	freshB, _ := cleanupTestSeedSegment(t, db, stB,
		cleanupTestSegmentRow(repoB, "main", "train/main/fresh-b", "landed", now.Add(-2*time.Hour), &recentEnded), 0, nil, false)

	actionAOld := cleanupTestInsertAction(t, db, stA, repoA, "main", "land", "done", old, &oldEnded)
	actionAFresh := cleanupTestInsertAction(t, db, stA, repoA, "main", "land", "done", now.Add(-2*time.Hour), &recentEnded)
	actionAActive := cleanupTestInsertAction(t, db, stA, repoA, "main", "delete_branch", "pending", old, nil)
	actionBOld := cleanupTestInsertAction(t, db, stB, repoB, "main", "land", "done", old, &oldEnded)
	actionBFresh := cleanupTestInsertAction(t, db, stB, repoB, "main", "land", "done", now.Add(-2*time.Hour), &recentEnded)
	actionBActive := cleanupTestInsertAction(t, db, stB, repoB, "main", "delete_branch", "pending", old, nil)

	oldAt := old.UTC()
	recentAt := now.Add(-time.Hour)
	appendOne := func(st *store, repo string, at time.Time, reason string) int64 {
		events, _ := storeTestAppend(t, db, st, repo, "main", cleanupTestEventDraft(at, reason))
		if len(events) != 1 {
			t.Fatalf("append %s/%s: got %d events, want 1", repo, reason, len(events))
		}
		return events[0].ID
	}
	aOld1 := appendOne(stA, repoA, oldAt, "a-old-1")
	bOld1 := appendOne(stB, repoB, oldAt, "b-old-1")
	aOld2 := appendOne(stA, repoA, oldAt.Add(time.Minute), "a-old-2")
	bOld2 := appendOne(stB, repoB, oldAt.Add(time.Minute), "b-old-2")
	aRecent := appendOne(stA, repoA, recentAt, "a-recent")
	bOld3 := appendOne(stB, repoB, oldAt.Add(2*time.Minute), "b-old-3")
	bRecent := appendOne(stB, repoB, recentAt, "b-recent")
	if aOld1 != 1 || bOld1 != 2 || aOld2 != 3 || bOld2 != 4 || aRecent != 5 || bOld3 != 6 || bRecent != 7 {
		t.Fatalf("event ids = %d,%d,%d,%d,%d,%d,%d, want 1..7 interleaved",
			aOld1, bOld1, aOld2, bOld2, aRecent, bOld3, bRecent)
	}

	targetBMainBefore, found, err := stB.targetByKey(db, repoB, "main")
	if err != nil || !found {
		t.Fatalf("loading target B before cleanup: found=%v err=%v", found, err)
	}
	if targetBMainBefore.LastCursor != bRecent || targetBMainBefore.CleanedEventID != 0 {
		t.Fatalf("target B before cleanup = cursor %d cleaned %d, want %d/0", targetBMainBefore.LastCursor, targetBMainBefore.CleanedEventID, bRecent)
	}

	loopA := newCleanupLoop(svcA)
	statsA, err := loopA.runRound(context.Background())
	if err != nil {
		t.Fatalf("cleanup repo A: %v", err)
	}
	if statsA.segments != 2 || statsA.actions != 1 || statsA.events != 2 {
		t.Errorf("cleanup A stats = %+v, want segments=2 actions=1 events=2", statsA)
	}

	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segA.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segAInteg.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 0, runA.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 0, runA.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 0, segA.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshA.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 0, actionAOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionAFresh)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionAActive)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 0, aOld1)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 0, aOld2)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, aRecent)
	targetAMain, found, err := stA.targetByKey(db, repoA, "main")
	if err != nil || !found {
		t.Fatalf("loading target A after cleanup: found=%v err=%v", found, err)
	}
	if targetAMain.CleanedEventID != aOld2 || targetAMain.LastCursor != aRecent {
		t.Errorf("target A after cleanup = cleaned %d cursor %d, want %d/%d",
			targetAMain.CleanedEventID, targetAMain.LastCursor, aOld2, aRecent)
	}

	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, segB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, segBInteg.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshB.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 1, runB.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 1, runB.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 2, segB.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBFresh)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBActive)
	for _, id := range []int64{bOld1, bOld2, bOld3, bRecent} {
		cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, id)
	}
	targetBMainAfterA, found, err := stB.targetByKey(db, repoB, "main")
	if err != nil || !found {
		t.Fatalf("loading target B after A cleanup: found=%v err=%v", found, err)
	}
	if !reflect.DeepEqual(targetBMainAfterA, targetBMainBefore) {
		t.Errorf("target B changed during A cleanup: before=%+v after=%+v", targetBMainBefore, targetBMainAfterA)
	}

	loopB := newCleanupLoop(svcB)
	statsB, err := loopB.runRound(context.Background())
	if err != nil {
		t.Fatalf("cleanup repo B: %v", err)
	}
	if statsB.segments != 2 || statsB.actions != 1 || statsB.events != 3 {
		t.Errorf("cleanup B stats = %+v, want segments=2 actions=1 events=3", statsB)
	}
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segBInteg.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 0, runB.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 0, runB.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 0, segB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshB.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 0, actionBOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBFresh)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBActive)
	for _, id := range []int64{bOld1, bOld2, bOld3} {
		cleanupTestRequireCount(t, db, "train_events", "id = ?", 0, id)
	}
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, bRecent)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, aRecent)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshA.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionAFresh)
	targetBMain, found, err := stB.targetByKey(db, repoB, "main")
	if err != nil || !found {
		t.Fatalf("loading target B after cleanup: found=%v err=%v", found, err)
	}
	if targetBMain.CleanedEventID != bOld3 || targetBMain.LastCursor != bRecent {
		t.Errorf("target B after cleanup = cleaned %d cursor %d, want %d/%d",
			targetBMain.CleanedEventID, targetBMain.LastCursor, bOld3, bRecent)
	}
	targetAMainAfter, found, err := stA.targetByKey(db, repoA, "main")
	if err != nil || !found {
		t.Fatalf("loading target A after B cleanup: found=%v err=%v", found, err)
	}
	if targetAMainAfter.CleanedEventID != aOld2 || targetAMainAfter.LastCursor != aRecent {
		t.Errorf("target A changed by B cleanup = cleaned %d cursor %d, want %d/%d",
			targetAMainAfter.CleanedEventID, targetAMainAfter.LastCursor, aOld2, aRecent)
	}
}

// TestCleanupFailureRetriesNextCycle checks a failed cleanup logs, leaves
// state untouched and succeeds on the next scheduled cycle.
func TestCleanupFailureRetriesNextCycle(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	old := env.clk.Now().Add(-31 * 24 * time.Hour)
	oldEnded := old.UTC()

	expiredSegment, expiredRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/expired", "landed", old.Add(-time.Hour), &oldEnded), 9101, &oldEnded, true)
	expiredAction := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "land", "done", old, &oldEnded)
	expiredEvents, cursorBefore := storeTestAppend(t, env.db, env.svc.store, repo, "main", cleanupTestEventDraft(old, "expired"))
	if cursorBefore != 1 || len(expiredEvents) != 1 {
		t.Fatalf("expired event seed = %+v cursor=%d", expiredEvents, cursorBefore)
	}
	pendingAction := cleanupTestInsertAction(t, env.db, env.svc.store, repo, "main", "delete_branch", "pending", old, nil)
	activeAccepted := old.Add(-time.Hour)
	activeSegment, activeRun := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/active", "checking", activeAccepted, nil), 9102, nil, false)

	targetBefore, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target before cleanup: found=%v err=%v", found, err)
	}

	if err = env.db.Exec("CREATE TRIGGER cleanup_block_segments BEFORE DELETE ON train_segments BEGIN SELECT RAISE(ABORT, 'injected cleanup failure'); END").Error; err != nil {
		t.Fatalf("creating failure trigger: %v", err)
	}
	loop := newCleanupLoop(env.svc)
	if err = loop.Start(context.Background()); err != nil {
		t.Fatalf("starting cleanup loop: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTestHang)
		defer cancel()
		_ = loop.Stop(ctx)
	})

	env.clk.waitForAfter(t)
	env.clk.Advance(time.Hour)
	cleanupTestWaitFor(t, "cleanup failure log", func() bool {
		return strings.Contains(env.logs.String(), "train retention cleanup failed")
	})

	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, expiredSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "id = ?", 1, expiredRun.ID)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, expiredAction)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, expiredEvents[0].ID)
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, activeSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "id = ?", 1, activeRun.ID)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, pendingAction)
	targetAfterFailure, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after failed cleanup: found=%v err=%v", found, err)
	}
	if !reflect.DeepEqual(targetAfterFailure, targetBefore) {
		t.Errorf("target changed after failed cleanup: before=%+v after=%+v", targetBefore, targetAfterFailure)
	}

	if err = env.db.Exec("DROP TRIGGER cleanup_block_segments").Error; err != nil {
		t.Fatalf("dropping failure trigger: %v", err)
	}
	env.clk.waitForAfter(t)
	env.clk.Advance(time.Hour)
	cleanupTestWaitFor(t, "retry cleanup deletion", func() bool {
		var count int64
		if countErr := env.db.Table("train_events").Where("id = ?", expiredEvents[0].ID).Count(&count).Error; countErr != nil {
			return false
		}
		return count == 0
	})

	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 0, expiredSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "id = ?", 0, expiredRun.ID)
	cleanupTestRequireCount(t, env.db, "train_check_runs", "run_id = ?", 0, expiredRun.ID)
	cleanupTestRequireCount(t, env.db, "train_failures", "segment_id = ?", 0, expiredSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 0, expiredAction)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, expiredEvents[0].ID)
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, activeSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_runs", "id = ?", 1, activeRun.ID)
	cleanupTestRequireCount(t, env.db, "train_actions", "id = ?", 1, pendingAction)
	targetAfterRetry, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after retry: found=%v err=%v", found, err)
	}
	wantAfterRetry := targetBefore
	wantAfterRetry.CleanedEventID = expiredEvents[0].ID
	if !reflect.DeepEqual(targetAfterRetry, wantAfterRetry) {
		t.Errorf("target changed after retry cleanup: before=%+v after=%+v want cleaned=%d", targetBefore, targetAfterRetry, expiredEvents[0].ID)
	}
}

// TestCleanupEventsRollbackTogether checks deleting events and updating
// cleaned_event_id commit or roll back as one transaction per batch.
func TestCleanupEventsRollbackTogether(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	old := env.clk.Now().Add(-31 * 24 * time.Hour)
	expiredEvents, _ := storeTestAppend(t, env.db, env.svc.store, repo, "main",
		cleanupTestEventDraft(old, "expired-1"),
		cleanupTestEventDraft(old.Add(time.Minute), "expired-2"),
	)
	if len(expiredEvents) != 2 {
		t.Fatalf("seeded events = %d, want 2", len(expiredEvents))
	}
	targetBefore, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target before cleanup: found=%v err=%v", found, err)
	}
	if err = env.db.Exec("CREATE TRIGGER cleanup_block_cleaned_event BEFORE UPDATE OF cleaned_event_id ON train_targets BEGIN SELECT RAISE(ABORT, 'injected cleaned update failure'); END").Error; err != nil {
		t.Fatalf("creating cleaned_event_id trigger: %v", err)
	}

	loop := newCleanupLoop(env.svc)
	if _, err = loop.runRound(context.Background()); err == nil {
		t.Fatal("runRound succeeded while cleaned_event_id update was blocked")
	}
	for _, event := range expiredEvents {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, event.ID)
	}
	targetAfterFailure, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after failed cleanup: found=%v err=%v", found, err)
	}
	if !reflect.DeepEqual(targetAfterFailure, targetBefore) {
		t.Errorf("target changed after failed cleanup: before=%+v after=%+v", targetBefore, targetAfterFailure)
	}

	if err = env.db.Exec("DROP TRIGGER cleanup_block_cleaned_event").Error; err != nil {
		t.Fatalf("dropping cleaned_event_id trigger: %v", err)
	}
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound after dropping trigger: %v", err)
	}
	if stats.events != 2 {
		t.Errorf("cleanup deleted %d events, want 2", stats.events)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "", 0)
	targetAfterRetry, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after retry cleanup: found=%v err=%v", found, err)
	}
	if targetAfterRetry.CleanedEventID != expiredEvents[1].ID {
		t.Errorf("cleaned_event_id after retry = %d, want %d", targetAfterRetry.CleanedEventID, expiredEvents[1].ID)
	}
}

// TestCleanupEventsCleanedPositionMonotonic checks a later cleanup of a lower
// event id never lowers cleaned_event_id.
func TestCleanupEventsCleanedPositionMonotonic(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	now := env.clk.Now()
	old := now.Add(-31 * 24 * time.Hour)
	seeded, cursor := storeTestAppend(t, env.db, env.svc.store, repo, "main",
		cleanupTestEventDraft(old, "old-1"),
		cleanupTestEventDraft(old.Add(time.Minute), "old-2"),
		cleanupTestEventDraft(now.Add(-time.Hour), "recent-3"),
		cleanupTestEventDraft(old.Add(3*time.Minute), "old-4"),
		cleanupTestEventDraft(old.Add(4*time.Minute), "old-5"),
	)
	if len(seeded) != 5 || seeded[0].ID != 1 || seeded[4].ID != 5 || cursor != 5 {
		t.Fatalf("seeded events = %+v cursor=%d, want ids 1..5 cursor 5", seeded, cursor)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("first runRound: %v", err)
	}
	if stats.events != 4 {
		t.Errorf("first cleanup deleted %d events, want 4", stats.events)
	}
	for _, id := range []int64{1, 2, 4, 5} {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, id)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, seeded[2].ID)
	row, found, err := env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after first cleanup: found=%v err=%v", found, err)
	}
	if row.CleanedEventID != 5 {
		t.Fatalf("cleaned_event_id after first cleanup = %d, want 5", row.CleanedEventID)
	}

	env.clk.Advance(30 * 24 * time.Hour)
	stats, err = loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("second runRound: %v", err)
	}
	if stats.events != 1 {
		t.Errorf("second cleanup deleted %d events, want 1", stats.events)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "", 0)
	row, found, err = env.svc.store.targetByKey(env.db, repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target after second cleanup: found=%v err=%v", found, err)
	}
	if row.CleanedEventID != 5 {
		t.Errorf("cleaned_event_id after lower id cleanup = %d, want 5", row.CleanedEventID)
	}
}

// TestCleanupEventsUpdatesCleanedAcrossBatchesAndTargets checks each cleanup
// batch advances the cleaned position for every affected target in this
// project and leaves another project's events and cursor untouched.
func TestCleanupEventsUpdatesCleanedAcrossBatchesAndTargets(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	otherRepo := "project:99"
	targets := []string{"main", "integ", "release"}
	for _, target := range targets {
		storeTestSeedTarget(t, env.db, env.svc.store, repo, target)
	}
	storeTestSeedTarget(t, env.db, env.svc.store, otherRepo, "main")

	oldAt := env.clk.Now().Add(-2 * time.Hour)
	lastDeleted := make(map[string]int64, len(targets))
	nextID := int64(0)
	for _, target := range targets {
		const count = 335
		drafts := make([]EventDraft, count)
		for i := range drafts {
			drafts[i] = cleanupTestEventDraft(oldAt.Add(time.Duration(i)*time.Second), fmt.Sprintf("%s-%d", target, i+1))
		}
		nextID += count
		lastDeleted[target] = nextID
		_, cursor := storeTestAppend(t, env.db, env.svc.store, repo, target, drafts...)
		if cursor != nextID {
			t.Fatalf("cursor for %s = %d, want %d", target, cursor, nextID)
		}
	}
	otherEvents, otherCursor := storeTestAppend(t, env.db, env.svc.store, otherRepo, "main",
		cleanupTestEventDraft(oldAt, "other-1"),
		cleanupTestEventDraft(oldAt.Add(time.Second), "other-2"),
	)
	if otherCursor != nextID+2 || len(otherEvents) != 2 {
		t.Fatalf("other project events = %d cursor=%d, want 2 at %d", len(otherEvents), otherCursor, nextID+2)
	}

	env.clk.Advance(31 * 24 * time.Hour)
	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if stats.events != 1005 || stats.batches != 2 {
		t.Errorf("cleanup stats = events %d batches %d, want 1005 events in 2 batches", stats.events, stats.batches)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "repo = ?", 0, repo)
	cleanupTestRequireCount(t, env.db, "train_events", "repo = ?", 2, otherRepo)
	for _, target := range targets {
		row, targetFound, lookupErr := env.svc.store.targetByKey(env.db, repo, target)
		if lookupErr != nil || !targetFound {
			t.Fatalf("loading target %s: found=%v err=%v", target, targetFound, lookupErr)
		}
		if row.CleanedEventID != lastDeleted[target] {
			t.Errorf("cleaned_event_id for %s = %d, want %d", target, row.CleanedEventID, lastDeleted[target])
		}
		if row.LastCursor != lastDeleted[target] {
			t.Errorf("last_cursor for %s = %d, want %d", target, row.LastCursor, lastDeleted[target])
		}
	}
	otherTarget, found, err := env.svc.store.targetByKey(env.db, otherRepo, "main")
	if err != nil || !found {
		t.Fatalf("loading other project target: found=%v err=%v", found, err)
	}
	if otherTarget.CleanedEventID != 0 || otherTarget.LastCursor != otherCursor {
		t.Errorf("other project target = cleaned %d cursor %d, want 0/%d",
			otherTarget.CleanedEventID, otherTarget.LastCursor, otherCursor)
	}
}

// TestCleanupLoopStartStopWaitIdle checks the cleanup loop starts once, runs
// on its interval, waits idle, stops idempotently and leaves no goroutine.
func TestCleanupLoopStartStopWaitIdle(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	old := env.clk.Now().Add(-31 * 24 * time.Hour)
	oldEnded := old.UTC()
	expiredSegment, _ := cleanupTestSeedSegment(t, env.db, env.svc.store,
		cleanupTestSegmentRow(repo, "main", "train/main/old", "landed", old.Add(-time.Hour), &oldEnded), 0, nil, false)
	expiredEvents, _ := storeTestAppend(t, env.db, env.svc.store, repo, "main", cleanupTestEventDraft(old, "old"))

	loop := newCleanupLoop(env.svc)
	if loop.repo != repo || loop.db != env.db {
		t.Fatalf("cleanup loop configured repo=%q db=%v, want %q/%v", loop.repo, loop.db, repo, env.db)
	}
	if err := loop.Start(context.Background()); err != nil {
		t.Fatalf("starting cleanup loop: %v", err)
	}
	if err := loop.Start(context.Background()); err != nil {
		t.Errorf("second Start: %v, want nil", err)
	}
	env.clk.waitForAfter(t)
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 1, expiredSegment.ID)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, expiredEvents[0].ID)
	env.clk.Advance(time.Hour)
	cleanupTestWaitFor(t, "cleanup round completion", func() bool {
		var segments, events int64
		if err := env.db.Table("train_segments").Where("id = ?", expiredSegment.ID).Count(&segments).Error; err != nil {
			return false
		}
		if err := env.db.Table("train_events").Where("id = ?", expiredEvents[0].ID).Count(&events).Error; err != nil {
			return false
		}
		return segments == 0 && events == 0
	})

	ctx, cancel := context.WithTimeout(context.Background(), cleanupTestHang)
	defer cancel()
	if err := loop.WaitIdle(ctx); err != nil {
		t.Errorf("WaitIdle during loop: %v", err)
	}
	if err := loop.Stop(ctx); err != nil {
		t.Fatalf("stopping cleanup loop: %v", err)
	}
	cleanupTestWaitGoroutineGone(t, "train.(*cleanupLoop).loop")
	if err := loop.Stop(ctx); err != nil {
		t.Errorf("second Stop: %v, want nil", err)
	}
	if err := loop.WaitIdle(ctx); err != nil {
		t.Errorf("WaitIdle after Stop: %v", err)
	}
	loop.mu.Lock()
	started := loop.started
	done := loop.done
	loop.mu.Unlock()
	if started || done != nil {
		t.Errorf("cleanup loop state after Stop = started:%v done:%v, want false/nil", started, done)
	}
}

// TestCleanupLoopContextCancellation checks canceling the Start context stops
// the loop without a goroutine leak.
func TestCleanupLoopContextCancellation(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	loop := newCleanupLoop(env.svc)
	ctx, cancel := context.WithCancel(context.Background())
	if err := loop.Start(ctx); err != nil {
		t.Fatalf("starting cleanup loop: %v", err)
	}
	env.clk.waitForAfter(t)
	cancel()
	cleanupTestWaitGoroutineGone(t, "train.(*cleanupLoop).loop")
	stopCtx, stopCancel := context.WithTimeout(context.Background(), cleanupTestHang)
	defer stopCancel()
	if err := loop.Stop(stopCtx); err != nil {
		t.Errorf("Stop after cancel: %v, want nil", err)
	}
	if err := loop.WaitIdle(stopCtx); err != nil {
		t.Errorf("WaitIdle after cancel: %v", err)
	}
	loop.mu.Lock()
	started := loop.started
	loop.mu.Unlock()
	if started {
		t.Error("cleanup loop reports started after cancel and Stop")
	}
}

// TestCleanupLoopStartValidation checks nil loops are inert and Start/runRound
// refuse to run without a database or a project repo scope.
func TestCleanupLoopStartValidation(t *testing.T) {
	var nilLoop *cleanupLoop
	if err := nilLoop.Start(context.Background()); err != nil {
		t.Errorf("nil cleanupLoop Start = %v, want nil", err)
	}
	if err := nilLoop.Stop(context.Background()); err != nil {
		t.Errorf("nil cleanupLoop Stop = %v, want nil", err)
	}
	if err := nilLoop.WaitIdle(context.Background()); err != nil {
		t.Errorf("nil cleanupLoop WaitIdle = %v, want nil", err)
	}

	noDB := newCleanupLoop(nil)
	if err := noDB.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "database is not configured") {
		t.Errorf("Start without database = %v, want database error", err)
	}
	if _, err := noDB.runRound(context.Background()); err == nil || !strings.Contains(err.Error(), "database is not configured") {
		t.Errorf("runRound without database = %v, want database error", err)
	}

	db := newStoreTestDB(t)
	noScope := &cleanupLoop{
		db:               db,
		clock:            newCleanupTestClock(cleanupTestBaseTime),
		logger:           slog.New(slog.NewTextHandler(&cleanupTestLogBuffer{}, nil)),
		historyRetention: 30 * 24 * time.Hour,
		eventRetention:   30 * 24 * time.Hour,
		interval:         time.Hour,
	}
	if err := noScope.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "project scope") {
		t.Errorf("Start without project scope = %v, want project scope error", err)
	}
	if _, err := noScope.runRound(context.Background()); err == nil || !strings.Contains(err.Error(), "project scope") {
		t.Errorf("runRound without project scope = %v, want project scope error", err)
	}
	noScope.mu.Lock()
	started := noScope.started
	noScope.mu.Unlock()
	if started {
		t.Error("cleanup loop without scope started a goroutine")
	}
}

func cleanupTestFuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

func cleanupTestRequireHooksUnchanged(t *testing.T, want, got runtimeHooks) {
	t.Helper()
	fields := []struct {
		name      string
		want, got any
	}{
		{"newArbiter", want.newArbiter, got.newArbiter},
		{"newActionExecutor", want.newActionExecutor, got.newActionExecutor},
		{"registerCheckActions", want.registerCheckActions, got.registerCheckActions},
		{"newTickExtension", want.newTickExtension, got.newTickExtension},
		{"newCapacityPoller", want.newCapacityPoller, got.newCapacityPoller},
		{"newRunFollower", want.newRunFollower, got.newRunFollower},
		{"newStatusSource", want.newStatusSource, got.newStatusSource},
		{"newPostCommitHooks", want.newPostCommitHooks, got.newPostCommitHooks},
		{"runTick", want.runTick, got.runTick},
		{"tryTick", want.tryTick, got.tryTick},
		{"bootstrapRuntime", want.bootstrapRuntime, got.bootstrapRuntime},
	}
	for _, field := range fields {
		if cleanupTestFuncPointer(field.want) != cleanupTestFuncPointer(field.got) {
			t.Errorf("%s changed: want %x got %x", field.name,
				cleanupTestFuncPointer(field.want), cleanupTestFuncPointer(field.got))
		}
	}
	if (want.stages == nil) != (got.stages == nil) {
		t.Errorf("stages changed: want %v got %v", want.stages, got.stages)
	} else if want.stages != nil && want.stages != got.stages {
		t.Errorf("stages changed: want %T got %T", want.stages, got.stages)
	}
}

// TestCleanupTestEnvSiblingInitHookIsolation simulates sibling units' init
// hooks being present in runtimeSeams and verifies cleanup test services are
// built under baseline isolation without picking those hooks up.
func TestCleanupTestEnvSiblingInitHookIsolation(t *testing.T) {
	calls := installSiblingInitHookSpy(t)
	simulated := runtimeSeams

	env := newCleanupTestEnv(t, nil)
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times, want 0", *calls)
	}
	if env.svc.pendingActionHook != nil || env.svc.voidSegmentHook != nil ||
		env.svc.targetMissingHook != nil || env.svc.landedHook != nil {
		t.Fatalf("service wired sibling post-commit hooks: void=%T pending=%T missing=%T landed=%T",
			env.svc.voidSegmentHook, env.svc.pendingActionHook, env.svc.targetMissingHook, env.svc.landedHook)
	}
	if env.svc.statusSource != nil {
		t.Fatalf("service wired sibling status source %T, want nil", env.svc.statusSource)
	}
	if _, ok := env.svc.tickExtension.(noopTickExtension); !ok {
		t.Fatalf("service tick extension = %T, want noopTickExtension", env.svc.tickExtension)
	}
	if len(env.svc.extensions) != 0 {
		t.Fatalf("service extensions = %#v, want none under baseline isolation", env.svc.extensions)
	}
	rfRequireHooksUnchanged(t, simulated, runtimeSeams)

	loop := newCleanupLoop(env.svc)
	if loop.repo != env.svc.repoKey() || loop.db != env.db || loop.clock != env.clk {
		t.Fatalf("cleanup loop = %+v, want service-scoped loop", loop)
	}
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times after cleanup loop use, want 0", *calls)
	}
}

// TestCleanupLoopSeamRegistration checks the cleanup hook registration is
// idempotent, nil-safe and leaves every other runtime hook untouched.
func TestCleanupLoopSeamRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	sentinelBg := &cleanupTestBackground{}
	sentinelHooks := runtimeHooks{
		newArbiter:           func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor:    func(*Service) actionRuntime { return nil },
		registerCheckActions: func(*Service, failureArbiterRuntime, actionRuntime) {},
		newTickExtension:     func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		newCleanupLoop:       func(*Service) backgroundService { return sentinelBg },
		newCapacityPoller:    func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:       func(*Service) backgroundService { return nil },
		newStatusSource:      func(*Service) statusSource { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
		stages:           noopTickStages{},
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
	runtimeSeams = sentinelHooks
	registerCleanupLoopSeam()
	if got := runtimeSeams.newCleanupLoop(nil); got != sentinelBg {
		t.Errorf("registerCleanupLoopSeam overwrote existing hook: got %v, want sentinel", got)
	}
	cleanupTestRequireHooksUnchanged(t, sentinelHooks, runtimeSeams)

	runtimeSeams.newCleanupLoop = nil
	registerCleanupLoopSeam()
	if runtimeSeams.newCleanupLoop == nil {
		t.Fatal("registerCleanupLoopSeam did not install the cleanup hook")
	}
	cleanupTestRequireHooksUnchanged(t, sentinelHooks, runtimeSeams)
	if got := runtimeSeams.newCleanupLoop(nil); got != nil {
		t.Errorf("registered cleanup hook for nil service = %v, want nil", got)
	}
	pointer := cleanupTestFuncPointer(runtimeSeams.newCleanupLoop)
	registerCleanupLoopSeam()
	if got := cleanupTestFuncPointer(runtimeSeams.newCleanupLoop); got != pointer {
		t.Errorf("registerCleanupLoopSeam is not idempotent: pointer %x, want %x", got, pointer)
	}

	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 45 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	ext := runtimeSeams.newCleanupLoop(env.svc)
	loop, ok := ext.(*cleanupLoop)
	if !ok || loop == nil {
		t.Fatalf("registered cleanup hook for service = %T, want *cleanupLoop", ext)
	}
	if loop.repo != env.svc.repoKey() || loop.db != env.db || loop.clock != env.clk ||
		loop.historyRetention != 30*24*time.Hour || loop.eventRetention != 45*24*time.Hour ||
		loop.interval != time.Hour {
		t.Errorf("registered cleanup loop = %+v, want repo/db/clock/config from service", loop)
	}
	cleanupTestRequireHooksUnchanged(t, sentinelHooks, runtimeSeams)
}
