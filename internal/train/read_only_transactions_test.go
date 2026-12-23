package train

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

func readOnlyHoldWALWriteLock(t *testing.T, db *gorm.DB, repo, target string) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	t.Cleanup(cancel)
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("taking holder connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("starting writer transaction: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	})
	if _, err := conn.ExecContext(context.Background(),
		"UPDATE train_targets SET updated = ? WHERE repo = ? AND target = ?",
		"2000-01-01T00:00:00Z", repo, target); err != nil {
		t.Fatalf("taking write lock: %v", err)
	}
}

func readOnlyCallUnderWriteLock(t *testing.T, op string, call func(context.Context) error) time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	err := call(ctx)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("%s while another connection holds write lock failed after %s: %v", op, elapsed, err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("%s took %s while another connection holds write lock, want under 2s", op, elapsed)
	}
	return elapsed
}

func TestReportReturnsWhileAnotherConnectionHoldsWriteLock(t *testing.T) {
	db := newWALStoreTestDB(t)
	svc, _, _ := reportTestServiceOnDB(t, db, 7, "acme/app")
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from,
		Ended:      reportTestTimePtr(from.Add(30 * time.Second)),
	})
	readOnlyHoldWALWriteLock(t, db, svc.repoKey(), "main")

	var resp ReportResponse
	readOnlyCallUnderWriteLock(t, "Report", func(ctx context.Context) error {
		var err error
		resp, err = svc.Report(ctx, ReportRequest{Target: "main", Limit: "10"})
		return err
	})
	if resp.Target != "main" {
		t.Errorf("report target = %q, want main", resp.Target)
	}
	if len(resp.Landed) != 1 || resp.Landed[0].SegmentID != seg.ID || resp.Landed[0].Head != seg.Head {
		t.Errorf("report landed = %+v, want one segment %d head %q", resp.Landed, seg.ID, seg.Head)
	}
}

func TestReadOnlySegmentReturnsWhileAnotherConnectionHoldsWriteLock(t *testing.T) {
	db := newWALStoreTestDB(t)
	svc, _, _ := reportTestServiceOnDB(t, db, 7, "acme/app")
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	failedAt := reportTestNow.Add(-time.Minute)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "failed",
		AcceptedAt: reportTestNow,
		FailedAt:   &failedAt,
	})
	if err := svc.store.insertFailure(db, svc.repoKey(), seg.ID, failureRow{
		Source:     "check_run",
		CheckName:  "unit",
		Conclusion: "failure",
	}, `["a.go"]`, 1); err != nil {
		t.Fatalf("inserting failure: %v", err)
	}
	readOnlyHoldWALWriteLock(t, db, svc.repoKey(), "main")

	var resp SegmentResponse
	readOnlyCallUnderWriteLock(t, "Segment", func(ctx context.Context) error {
		var err error
		resp, err = svc.Segment(ctx, SegmentRequest{ID: seg.ID})
		return err
	})
	if resp.SegmentID != seg.ID || resp.State != "failed" || !resp.Failed || resp.Failure == nil {
		t.Errorf("segment = %+v, want failed segment %d with failure evidence", resp, seg.ID)
	}
}

func TestReadOnlySegmentDoesNotHoldWriteLockDuringReads(t *testing.T) {
	db := newWALStoreTestDB(t)
	svc, _, _ := reportTestServiceOnDB(t, db, 7, "acme/app")
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	failedAt := reportTestNow.Add(-time.Minute)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "failed",
		AcceptedAt: reportTestNow,
		FailedAt:   &failedAt,
	})
	if err := svc.store.insertFailure(db, svc.repoKey(), seg.ID, failureRow{
		Source:     "check_run",
		CheckName:  "unit",
		Conclusion: "failure",
	}, `["a.go"]`, 1); err != nil {
		t.Fatalf("inserting failure: %v", err)
	}

	pool, err := db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	probeCtx, probeCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer probeCancel()
	probeConn, err := pool.Conn(probeCtx)
	if err != nil {
		t.Fatalf("taking probe connection: %v", err)
	}
	defer func() { _ = probeConn.Close() }()
	if _, execErr := probeConn.ExecContext(probeCtx, "PRAGMA busy_timeout = 0"); execErr != nil {
		t.Fatalf("disabling probe busy timeout: %v", execErr)
	}

	probe := &readOnlyTestProbe{conn: probeConn}
	const callbackName = "test:segment_read_only_write_lock_probe"
	db.Callback().Query().After("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
		if _, ok := queryDB.Statement.ConnPool.(gorm.TxCommitter); !ok {
			return
		}
		probe.observe()
	})
	t.Cleanup(func() { db.Callback().Query().Remove(callbackName) })

	probe.arm()
	resp, err := svc.Segment(context.Background(), SegmentRequest{ID: seg.ID})
	if err != nil {
		t.Fatalf("Segment: %v", err)
	}
	if resp.SegmentID != seg.ID || resp.Failure == nil {
		t.Errorf("segment = %+v, want failed segment %d with failure evidence", resp, seg.ID)
	}
	probe.requireNoWriteLock(t, "Segment")
}

func TestEventsReturnsWhileAnotherConnectionHoldsWriteLock(t *testing.T) {
	env := newEventsTestEnvOnDB(t, newWALStoreTestDB(t), nil)
	seeded := eventsTestSeed(t, env, 1)
	readOnlyHoldWALWriteLock(t, env.db, env.repo, "main")

	var resp EventsPage
	readOnlyCallUnderWriteLock(t, "Events", func(ctx context.Context) error {
		var err error
		resp, err = env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
		return err
	})
	if len(resp.Events) != 1 || resp.Events[0].ID != seeded[0].ID {
		t.Errorf("events = %+v, want one event %d", resp.Events, seeded[0].ID)
	}
	if resp.NextCursor != seeded[0].ID || resp.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", resp.NextCursor, resp.HasMore, seeded[0].ID)
	}
}

type readOnlyTestProbe struct {
	conn  *sql.Conn
	mu    sync.Mutex
	armed bool
	ran   bool
	err   error
}

func (p *readOnlyTestProbe) arm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = true
	p.ran = false
	p.err = nil
}

func (p *readOnlyTestProbe) observe() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed || p.ran {
		return
	}
	p.ran = true
	ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer cancel()
	if _, err := p.conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		p.err = err
		return
	}
	if _, err := p.conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		p.err = fmt.Errorf("rolling back probe transaction: %w", err)
	}
}

func (p *readOnlyTestProbe) requireNoWriteLock(t *testing.T, op string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = false
	if !p.ran {
		t.Fatalf("%s did not run a query inside a transaction", op)
	}
	if p.err != nil {
		t.Fatalf("%s held the write lock during its read transaction: %v", op, p.err)
	}
}

func TestReportAndEventsDoNotHoldWriteLockDuringReads(t *testing.T) {
	db := newWALStoreTestDB(t)
	svc, _, _ := reportTestServiceOnDB(t, db, 7, "acme/app")
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from,
		Ended:      reportTestTimePtr(from.Add(30 * time.Second)),
	})
	seeded := reportTestAppendEvents(t, svc, db, "main",
		eventsTestDraft(reportTestNow.Add(-time.Minute), "read-only"))

	pool, err := db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	probeCtx, probeCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer probeCancel()
	probeConn, err := pool.Conn(probeCtx)
	if err != nil {
		t.Fatalf("taking probe connection: %v", err)
	}
	defer func() { _ = probeConn.Close() }()
	if _, execErr := probeConn.ExecContext(probeCtx, "PRAGMA busy_timeout = 0"); execErr != nil {
		t.Fatalf("disabling probe busy timeout: %v", execErr)
	}

	probe := &readOnlyTestProbe{conn: probeConn}
	const callbackName = "test:read_only_write_lock_probe"
	db.Callback().Query().After("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
		if _, ok := queryDB.Statement.ConnPool.(gorm.TxCommitter); !ok {
			return
		}
		probe.observe()
	})
	t.Cleanup(func() { db.Callback().Query().Remove(callbackName) })

	probe.arm()
	if _, reportErr := svc.Report(context.Background(), ReportRequest{Target: "main", Limit: "10"}); reportErr != nil {
		t.Fatalf("Report: %v", reportErr)
	}
	probe.requireNoWriteLock(t, "Report")

	probe.arm()
	resp, err := svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(resp.Events) != 1 || resp.Events[0].ID != seeded[0].ID {
		t.Errorf("events = %+v, want one event %d", resp.Events, seeded[0].ID)
	}
	probe.requireNoWriteLock(t, "Events")
}

func readOnlyRestrictPoolToOneConnection(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
}

func readOnlyWaitTransactionRollback(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("reaching test connection pool: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer cancel()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("waiting for transaction rollback: %w", err)
	}
	return conn.Close()
}

func readOnlyInstallFirstTransactionQueryHook(t *testing.T, db *gorm.DB, trigger func(*gorm.DB)) <-chan struct{} {
	t.Helper()
	entered := make(chan struct{})
	var once sync.Once
	const callbackName = "test:read_only_transaction_context_trigger"
	db.Callback().Query().Before("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
		if _, ok := queryDB.Statement.ConnPool.(gorm.TxCommitter); !ok {
			return
		}
		once.Do(func() {
			close(entered)
			trigger(queryDB)
		})
	})
	t.Cleanup(func() { db.Callback().Query().Remove(callbackName) })
	return entered
}

func TestReportCanceledDuringTransactionLogsCanceledAtInfo(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from,
		Ended:      reportTestTimePtr(from.Add(30 * time.Second)),
	})
	capture := &runtimeErrorsTestHandler{}
	svc.logger = slog.New(capture)
	readOnlyRestrictPoolToOneConnection(t, db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := readOnlyInstallFirstTransactionQueryHook(t, db, func(queryDB *gorm.DB) {
		cancel()
		queryDB.AddError(errors.New("injected storage failure"))
	})

	if _, err := svc.Report(ctx, ReportRequest{Target: "main", Limit: "10"}); err == nil {
		t.Fatal("Report after request cancellation returned nil error")
	} else {
		eventsTestRequireBaseProblem(t, err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("Report did not run a query inside a transaction")
	}
	if err := readOnlyWaitTransactionRollback(db); err != nil {
		t.Fatalf("waiting for transaction rollback after cancellation: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelInfo, "train request canceled by caller", "context canceled")
}

func TestReportTimeoutDuringTransactionLogsContextEnded(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from,
		Ended:      reportTestTimePtr(from.Add(30 * time.Second)),
	})
	capture := &runtimeErrorsTestHandler{}
	svc.logger = slog.New(capture)
	readOnlyRestrictPoolToOneConnection(t, db)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	entered := readOnlyInstallFirstTransactionQueryHook(t, db, func(queryDB *gorm.DB) {
		<-ctx.Done()
		queryDB.AddError(errors.New("injected storage failure"))
	})

	if _, err := svc.Report(ctx, ReportRequest{Target: "main", Limit: "10"}); err == nil {
		t.Fatal("Report after request timeout returned nil error")
	} else {
		eventsTestRequireBaseProblem(t, err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("Report did not run a query inside a transaction")
	}
	if err := readOnlyWaitTransactionRollback(db); err != nil {
		t.Fatalf("waiting for transaction rollback after timeout: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelError, "train request context ended", "deadline exceeded")
}

func TestEventsCanceledDuringTransactionLogsCanceledAtInfo(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	eventsTestSeed(t, env, 1)
	capture := &runtimeErrorsTestHandler{}
	env.svc.logger = slog.New(capture)
	readOnlyRestrictPoolToOneConnection(t, env.db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := readOnlyInstallFirstTransactionQueryHook(t, env.db, func(queryDB *gorm.DB) {
		cancel()
		queryDB.AddError(errors.New("injected storage failure"))
	})

	if _, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)}); err == nil {
		t.Fatal("Events after request cancellation returned nil error")
	} else {
		eventsTestRequireBaseProblem(t, err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("Events did not run a query inside a transaction")
	}
	if err := readOnlyWaitTransactionRollback(env.db); err != nil {
		t.Fatalf("waiting for transaction rollback after cancellation: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelInfo, "train request canceled by caller", "context canceled")
}

func TestEventsTimeoutDuringTransactionLogsContextEnded(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	eventsTestSeed(t, env, 1)
	capture := &runtimeErrorsTestHandler{}
	env.svc.logger = slog.New(capture)
	readOnlyRestrictPoolToOneConnection(t, env.db)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	entered := readOnlyInstallFirstTransactionQueryHook(t, env.db, func(queryDB *gorm.DB) {
		<-ctx.Done()
		queryDB.AddError(errors.New("injected storage failure"))
	})

	if _, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)}); err == nil {
		t.Fatal("Events after request timeout returned nil error")
	} else {
		eventsTestRequireBaseProblem(t, err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("Events did not run a query inside a transaction")
	}
	if err := readOnlyWaitTransactionRollback(env.db); err != nil {
		t.Fatalf("waiting for transaction rollback after timeout: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelError, "train request context ended", "deadline exceeded")
}
