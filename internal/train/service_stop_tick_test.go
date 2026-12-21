package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"
)

const (
	stopTickReadWait = 3 * time.Second
	stopTickHang     = 10 * time.Second
)

type stopTickLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

type stopTickLogHandler struct {
	mu      sync.Mutex
	records []stopTickLogRecord
}

func (h *stopTickLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *stopTickLogHandler) Handle(_ context.Context, record slog.Record) error {
	entry := stopTickLogRecord{
		level: record.Level,
		msg:   record.Message,
		attrs: make(map[string]string),
	}
	record.Attrs(func(attr slog.Attr) bool {
		entry.attrs[attr.Key] = fmt.Sprint(attr.Value.Any())
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, entry)
	h.mu.Unlock()
	return nil
}

func (h *stopTickLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *stopTickLogHandler) WithGroup(string) slog.Handler      { return h }

func (h *stopTickLogHandler) snapshot() []stopTickLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]stopTickLogRecord(nil), h.records...)
}

func stopTickLogRecordsFor(capture *stopTickLogHandler, msg string) []stopTickLogRecord {
	var out []stopTickLogRecord
	for _, record := range capture.snapshot() {
		if record.msg == msg {
			out = append(out, record)
		}
	}
	return out
}

func waitForStopTickLogRecords(t *testing.T, capture *stopTickLogHandler, msg string, want int) []stopTickLogRecord {
	t.Helper()
	deadline := time.Now().Add(stopTickReadWait)
	for {
		records := stopTickLogRecordsFor(capture, msg)
		if len(records) >= want {
			return records
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d %q log records, got %d; all records: %+v", want, msg, len(records), capture.snapshot())
		}
		time.Sleep(time.Millisecond)
	}
}

func stopTickRequireInternal500(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s error = nil, want 500 internal", label)
	}
	var sc interface{ StatusCode() int }
	if !errors.As(err, &sc) || sc == nil {
		t.Fatalf("%s error = %v (%T), want a status-coded error", label, err, err)
	}
	if status := sc.StatusCode(); status != http.StatusInternalServerError {
		t.Errorf("%s status = %d, want %d", label, status, http.StatusInternalServerError)
	}
	var pw interface{ Problem() speedhttp.Problem }
	if errors.As(err, &pw) && pw != nil {
		doc := pw.Problem()
		if doc.Status != http.StatusInternalServerError {
			t.Errorf("%s problem status = %d, want %d", label, doc.Status, http.StatusInternalServerError)
		}
		if doc.Title != "" && doc.Title != http.StatusText(http.StatusInternalServerError) {
			t.Errorf("%s problem title = %q, want %q", label, doc.Title, http.StatusText(http.StatusInternalServerError))
		}
		if doc.Type != "" && doc.Type != "urn:devflow:internal" {
			t.Errorf("%s problem type = %q, want empty or urn:devflow:internal", label, doc.Type)
		}
	}
}

type stopTickSyncResult struct {
	resp SyncResponse
	err  error
}

func waitForStopTickSyncResult(t *testing.T, ch <-chan stopTickSyncResult) stopTickSyncResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(stopTickHang):
		t.Fatal("Sync did not return")
		return stopTickSyncResult{}
	}
}

func stopTickGoroutineFrameCount(substr string) int {
	buf := make([]byte, 1<<22)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), substr)
}

func stopTickWaitNoGoroutineFrames(t *testing.T, substr string) {
	t.Helper()
	deadline := time.Now().Add(stopTickHang)
	for {
		if count := stopTickGoroutineFrameCount(substr); count == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("leftover goroutine frames containing %q", substr)
		}
		time.Sleep(time.Millisecond)
	}
}

func stopTickBranchHeadCount(gh *tickTestGitHub, branch string) int {
	count := 0
	for _, called := range gh.branchHeads() {
		if called == branch {
			count++
		}
	}
	return count
}

// TestStopInterruptsBlockedTickAndRestartLands checks Stop interrupts an
// in-flight tick within its deadline and a fresh service on the same database
// lands the segment.
func TestStopInterruptsBlockedTickAndRestartLands(t *testing.T) {
	env := newTickTestEnv(t)
	env.gh.setBranch("main", "base-stop")
	env.seedTarget("main", "base-stop", "base-stop", "base-stop", tickTestTimePtr(tickTestBase), nil)
	branch := "train/main/stop-land"
	seg := env.seedSegment("main", branch, "base-stop", "head-stop", "passed", nil)
	env.gh.setBranch(branch, seg.Head)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce sync.Once
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return "", ctx.Err(), true
		case <-releaseCh:
			return "base-stop", nil, true
		}
	})
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(stopTickReadWait):
		t.Fatal("tick did not start")
	}

	started := time.Now()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), stopTickReadWait)
	err := env.svc.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > stopTickReadWait {
		t.Fatalf("Stop took %s, want within %s", elapsed, stopTickReadWait)
	}
	select {
	case tickErr := <-tickDone:
		if tickErr == nil {
			t.Fatal("TickNow returned nil after Stop interrupted its tick")
		}
		if !errors.Is(tickErr, errServiceStopping) {
			t.Errorf("TickNow error = %v, want errServiceStopping", tickErr)
		}
	case <-time.After(stopTickHang):
		t.Fatal("TickNow did not return after Stop")
	}

	gh2 := newLandingTestGitHub(newTickTestGitHub())
	gh2.setBranch("main", "base-stop")
	gh2.setBranch(branch, seg.Head)
	svc2, err := New(Options{
		Project:  env.project,
		Config:   env.svc.cfg,
		DB:       env.db,
		Logger:   env.svc.logger,
		Clock:    env.clk,
		Recorder: env.rec,
		GitHub:   gh2,
	})
	if err != nil {
		t.Fatalf("creating replacement service: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopTickHang)
		defer cancel()
		_ = svc2.Stop(ctx)
	})
	svc2.tickExtension = newPipelineDeps(svc2, nil, nil)
	if err := svc2.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("replacement TickNow: %v", err)
	}
	got := env.loadSegment(seg.ID)
	if got.State != "landed" {
		t.Fatalf("segment after replacement service tick = %q, want landed", got.State)
	}
	if row := env.loadTarget("main"); row.TargetHead != seg.Head || row.LastLandedHead != seg.Head {
		t.Errorf("target after replacement landing = %+v, want head %s", row, seg.Head)
	}
}

// TestStartContextCancelInterruptsSyncWithServiceStopLog checks canceling
// Start's context interrupts a running train.sync with a 500 and one INFO
// service-stop log while a segment can still be canceled.
func TestStartContextCancelInterruptsSyncWithServiceStopLog(t *testing.T) {
	env := newTickTestEnv(t)
	capture := &stopTickLogHandler{}
	env.svc.logger = slog.New(capture)
	env.svc.cfg.PollInterval = time.Hour
	env.gh.setBranch("main", "head-main")

	startCtx, cancelStart := context.WithCancel(context.Background())
	defer cancelStart()
	if err := env.svc.Start(startCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	env.seedTarget("main", "head-main", "head-main", "head-main", tickTestTimePtr(tickTestBase), nil)
	seg := env.seedSegment("main", "train/main/stop-sync", "base-sync", "seg-head", "accepted", nil)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var enteredOnce sync.Once
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return "", ctx.Err(), true
		case <-releaseCh:
			return "head-main", nil, true
		}
	})
	results := make(chan stopTickSyncResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- stopTickSyncResult{resp: resp, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(stopTickReadWait):
		t.Fatal("sync tick did not start")
	}
	started := time.Now()
	cancelStart()
	result := waitForStopTickSyncResult(t, results)
	if elapsed := time.Since(started); elapsed > stopTickReadWait {
		t.Fatalf("Sync after Start context cancel took %s, want within %s", elapsed, stopTickReadWait)
	}
	stopTickRequireInternal500(t, "Sync", result.err)
	records := waitForStopTickLogRecords(t, capture, "train sync interrupted by service stop", 1)
	if len(records) != 1 || records[0].level != slog.LevelInfo {
		t.Fatalf("service stop log records = %+v, want one INFO", records)
	}
	for _, record := range capture.snapshot() {
		if record.level == slog.LevelError {
			t.Errorf("unexpected ERROR log after service stop: %+v", record)
		}
		if record.msg == "train request canceled by caller" {
			t.Errorf("unexpected caller-canceled log after service stop: %+v", record)
		}
	}

	cancelResp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop after service stop", RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Cancel after service context canceled: %v", err)
	}
	if len(cancelResp.VoidedSegments) != 1 || cancelResp.VoidedSegments[0] != seg.ID {
		t.Errorf("Cancel voided_segments = %v, want [%d]", cancelResp.VoidedSegments, seg.ID)
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment state after Cancel = %q, want voided", got.State)
	}
}

// TestStopTimesOutWhileTickIgnoresCancellation checks a timed-out Stop leaves
// the service stopping and a second Stop after the tick releases succeeds
// cleanly.
func TestStopTimesOutWhileTickIgnoresCancellation(t *testing.T) {
	env := newTickTestEnv(t)
	env.gh.setBranch("main", "head-main")
	env.seedTarget("main", "head-main", "head-main", "head-main", tickTestTimePtr(tickTestBase), nil)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var (
		enteredOnce sync.Once
		releaseOnce sync.Once
	)
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		<-releaseCh
		return "head-main", nil, true
	})
	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(stopTickReadWait):
		t.Fatal("tick did not start")
	}

	stopCtx, cancelStop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	err := env.svc.Stop(stopCtx)
	cancelStop()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop error = %v, want context deadline exceeded", err)
	}
	release()
	select {
	case err := <-tickDone:
		if err == nil {
			t.Fatal("TickNow returned nil after interrupted Stop")
		}
	case <-time.After(stopTickHang):
		t.Fatal("TickNow did not finish after release")
	}
	freshCtx, cancelFresh := context.WithTimeout(context.Background(), stopTickHang)
	defer cancelFresh()
	if err := env.svc.Stop(freshCtx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	stopTickWaitNoGoroutineFrames(t, "targetActor).tick")
	stopTickWaitNoGoroutineFrames(t, "targetActor).loop")
}

// TestStopInterruptsBlockedTickAndWaitingSync checks Stop interrupts a blocked
// tick and releases a sync waiting on the work lock with a 500 and no extra
// target head read.
func TestStopInterruptsBlockedTickAndWaitingSync(t *testing.T) {
	env := newTickTestEnv(t)
	env.gh.setBranch("main", "head-main")
	env.seedTarget("main", "head-main", "head-main", "head-main", tickTestTimePtr(tickTestBase), nil)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var (
		enteredOnce sync.Once
		releaseOnce sync.Once
	)
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	env.gh.setBranchHook(func(ctx context.Context, called string) (string, error, bool) {
		if called != "main" {
			return "", nil, false
		}
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return "", ctx.Err(), true
		case <-releaseCh:
			return "head-main", nil, true
		}
	})
	firstDone := make(chan error, 1)
	go func() { firstDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(stopTickReadWait):
		t.Fatal("first tick did not start")
	}
	results := make(chan stopTickSyncResult, 1)
	go func() {
		resp, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		results <- stopTickSyncResult{resp: resp, err: err}
	}()
	tickTestWaitWaiter(t, env.svc, "main")

	started := time.Now()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), stopTickReadWait)
	err := env.svc.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(started); elapsed > stopTickReadWait {
		t.Fatalf("Stop took %s, want within %s", elapsed, stopTickReadWait)
	}
	select {
	case err := <-firstDone:
		if err == nil {
			t.Fatal("first TickNow returned nil after Stop")
		}
	case <-time.After(stopTickHang):
		t.Fatal("first TickNow did not finish")
	}
	result := waitForStopTickSyncResult(t, results)
	stopTickRequireInternal500(t, "waiting Sync", result.err)
	if calls := stopTickBranchHeadCount(env.gh, "main"); calls != 1 {
		t.Errorf("target head reads after Stop = %d, want 1", calls)
	}
}
