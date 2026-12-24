package train

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	trainapi "github.com/wangzw/devflow/internal/train"
)

// l2GivenUpWriteGate is a GORM plugin installed on the service database that
// holds the first matching write inside a transaction until the test releases
// it. It lets a test cancel the HTTP caller after the transaction already
// passed its last context check and verify the committed result.
type l2GivenUpWriteGate struct {
	match       string
	mu          sync.Mutex
	armed       bool
	entered     chan struct{}
	releaseCh   chan struct{}
	releaseOnce sync.Once
}

func newL2GivenUpWriteGate(match string) *l2GivenUpWriteGate {
	return &l2GivenUpWriteGate{match: strings.ToLower(match)}
}

func (g *l2GivenUpWriteGate) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: l2GivenUpWriteGatePlugin{gate: g}}
}

func (g *l2GivenUpWriteGate) Arm() {
	g.mu.Lock()
	g.armed = true
	g.entered = make(chan struct{}, 1)
	g.releaseCh = make(chan struct{})
	g.releaseOnce = sync.Once{}
	g.mu.Unlock()
}

func (g *l2GivenUpWriteGate) Entered() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.entered
}

func (g *l2GivenUpWriteGate) Release() {
	g.mu.Lock()
	ch := g.releaseCh
	once := &g.releaseOnce
	g.mu.Unlock()
	if ch != nil {
		once.Do(func() { close(ch) })
	}
}

func l2GivenUpIsWrite(lower string) bool {
	for _, prefix := range []string{"insert ", "update ", "delete ", "replace "} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "with ") {
		for _, verb := range []string{"insert ", "update ", "delete ", "replace "} {
			if strings.Contains(lower, verb) {
				return true
			}
		}
	}
	return false
}

func (g *l2GivenUpWriteGate) before(query string) {
	lower := strings.ToLower(strings.TrimSpace(query))
	if !l2GivenUpIsWrite(lower) || !strings.Contains(lower, g.match) {
		return
	}
	g.mu.Lock()
	if !g.armed {
		g.mu.Unlock()
		return
	}
	g.armed = false
	entered := g.entered
	release := g.releaseCh
	g.mu.Unlock()
	select {
	case entered <- struct{}{}:
	default:
	}
	timer := time.NewTimer(l2TrainHangTimeout)
	defer timer.Stop()
	select {
	case <-release:
	case <-timer.C:
	}
}

type l2GivenUpWriteGatePlugin struct {
	gate *l2GivenUpWriteGate
}

func (p l2GivenUpWriteGatePlugin) Name() string {
	return "testkit:l2-train-given-up-write-gate"
}

type l2GivenUpCallbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func (p l2GivenUpWriteGatePlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name string
		proc l2GivenUpCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.proc.Get(registration.name)
		if original == nil {
			return fmt.Errorf("testkit: GORM callback %q not found", registration.name)
		}
		if err := registration.proc.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p l2GivenUpWriteGatePlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &l2GivenUpGatePool{inner: inner, gate: p.gate}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type l2GivenUpGatePool struct {
	inner gorm.ConnPool
	gate  *l2GivenUpWriteGate
}

func (p *l2GivenUpGatePool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	p.gate.before(query)
	return p.inner.PrepareContext(ctx, query)
}

func (p *l2GivenUpGatePool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	p.gate.before(query)
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *l2GivenUpGatePool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	p.gate.before(query)
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *l2GivenUpGatePool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	p.gate.before(query)
	return p.inner.QueryRowContext(ctx, query, args...)
}

func l2GivenUpStartHarness(t *testing.T, gate *l2GivenUpWriteGate) *testkit.Harness {
	t.Helper()
	opts := []testkit.Option{
		testkit.WithTimeout(l2TrainHangTimeout),
		testkit.WithTrain(),
		testkit.WithWritableProjects(l2TrainProject),
		testkit.WithTrainConfig(func(c *trainapi.Config) {
			c.PollInterval = l2TrainIdleInterval
			c.CleanupInterval = l2TrainIdleInterval
		}),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = l2TrainIdleInterval
			c.Reconcile.Interval = l2TrainIdleInterval
			c.Observe.Enabled = true
			c.Observe.Metrics = false
		}),
	}
	if gate != nil {
		opts = append(opts, testkit.WithPlugins(gate.Plugin()))
	}
	h := testkit.NewHarness(t, opts...)
	h.Start()
	h.Register(l2TrainProject, "main")
	return h
}

type l2GivenUpCall struct {
	done chan struct{}
	res  l2TrainHTTPResult
}

func l2GivenUpStartRequest(t *testing.T, h *testkit.Harness, method, path string, payload any) (*l2GivenUpCall, context.CancelFunc) {
	t.Helper()
	var body string
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encoding %s %s payload: %v", method, path, err)
		}
		body = string(encoded)
	}
	ctx, cancel := context.WithCancel(context.Background())
	call := &l2GivenUpCall{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		call.res = l2TrainSend(ctx, method, h.URL()+l2TrainPathWithProject(path), body)
	}()
	return call, cancel
}

func (c *l2GivenUpCall) wait(t *testing.T, what string) l2TrainHTTPResult {
	t.Helper()
	timer := time.NewTimer(l2TrainHangTimeout)
	defer timer.Stop()
	select {
	case <-c.done:
		return c.res
	case <-timer.C:
		t.Fatalf("%s did not finish within %s", what, l2TrainHangTimeout)
		return l2TrainHTTPResult{}
	}
}

func l2GivenUpAbandonAtGate(t *testing.T, gate *l2GivenUpWriteGate, call *l2GivenUpCall, cancel context.CancelFunc, what string) {
	t.Helper()
	t.Cleanup(gate.Release)
	l2TrainWaitSignal(t, gate.Entered(), what+" write")
	cancel()
	_ = call.wait(t, what+" HTTP client")
	gate.Release()
}

func l2GivenUpRequireNoCancellationLog(t *testing.T, h *testkit.Harness, baseline int) {
	t.Helper()
	lines := cancelLogLines(t, h)
	if len(lines) < baseline {
		t.Fatalf("log shrank from %d to %d lines", baseline, len(lines))
	}
	for _, line := range lines[baseline:] {
		var record cancelLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decoding log line %q: %v", line, err)
		}
		if record.Module == "train" && record.Msg == "train request canceled by caller" {
			t.Fatalf("abandoned request that committed logged caller cancellation: %s", line)
		}
	}
}

// TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog checks that a cancel whose caller disconnects after its transaction started still commits and logs no caller cancellation.
func TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_segments")
	h := l2GivenUpStartHarness(t, gate)
	base := l2TrainPrepareTarget(t, h, "main")
	const (
		branch = "train/main/given-up-cancel"
		reason = "withdraw"
		by     = "engineer/session-a"
	)
	head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"given-up-cancel.txt": "cancel\n"})
	id := l2TrainSubmitSegment(t, h, "main", branch, head, base, "given-up-cancel")
	h.WaitTrainIdle()
	baseline := len(cancelLogLines(t, h))

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost,
		fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id),
		map[string]any{"reason": reason, "requested_by": by})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned cancel")

	observer := l2TrainObserverFor(t, h, l2TrainProject)
	l2TrainWaitNotification(t, h, observer, "segment-voided", l2TrainProject, "main", &id)
	l2TrainWaitSegmentState(t, h, id, "voided")
	h.WaitTrainIdle()
	view := l2TrainGetStatus(t, h, "main")
	if view.TargetHead != base || view.NextBase != base || len(view.Segments) != 0 {
		t.Errorf("status after abandoned cancel = head %s next_base %s segments %+v, want %s and empty",
			view.TargetHead, view.NextBase, view.Segments, base)
	}
	events := l2TrainTargetEvents(t, h, "main")
	voided := 0
	for _, event := range events {
		if event.Type != "segment_voided" || event.SegmentID != id {
			continue
		}
		voided++
		if event.Reason != "cancelled" || event.ReasonDetail != reason || event.By != by || event.NextBase != base {
			t.Errorf("segment_voided event = %+v, want cancelled/%q by %s next_base %s", event, reason, by, base)
		}
	}
	if voided != 1 {
		t.Errorf("segment_voided events for segment %d = %d, want 1; events=%+v", id, voided, events)
	}
	if notices := l2TrainNotificationsFor(observer, "segment-voided", l2TrainProject, "main", &id); len(notices) != 1 {
		t.Errorf("segment-voided notifications for segment %d = %+v, want 1", id, notices)
	}
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}

// TestGivenUpCanceledPauseStillApplies checks that a pause whose caller disconnects inside its transaction still commits and logs no caller cancellation.
func TestGivenUpCanceledPauseStillApplies(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_targets")
	h := l2GivenUpStartHarness(t, gate)
	l2TrainPrepareTarget(t, h, "main")
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	baseline := len(cancelLogLines(t, h))
	pausedAt := h.Clock().Now().UTC()

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost, l2TrainTargetPath("main", "/pause"),
		map[string]any{"reason": "maintenance", "requested_by": "ops"})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned pause")

	l2TrainWaitNotification(t, h, observer, "target-paused", l2TrainProject, "main", nil)
	h.WaitTrainIdle()
	if count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_targets WHERE target = ? AND paused = 1 AND paused_reason = ?", "main", "maintenance"); count != 1 {
		t.Errorf("paused target rows after abandoned pause = %d, want 1", count)
	}
	requirePausedObject(t, callerActionStatusRaw(t, h, "main"), pausedAt, "maintenance")
	event := l2TrainRequireEvent(t, l2TrainTargetEvents(t, h, "main"), "target_paused", nil)
	if event.Reason != "maintenance" || event.RequestedBy != "ops" || !event.Since.Equal(pausedAt) || !event.At.Equal(pausedAt) {
		t.Errorf("target_paused event = %+v, want maintenance by ops at %v", event, pausedAt)
	}
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}

// TestGivenUpCanceledResumeStillApplies checks that a resume whose caller disconnects inside its transaction still commits and logs no caller cancellation.
func TestGivenUpCanceledResumeStillApplies(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_targets")
	h := l2GivenUpStartHarness(t, gate)
	l2TrainPrepareTarget(t, h, "main")
	l2TrainPause(t, h, "main", "maintenance")
	h.WaitTrainIdle()
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	baseline := len(cancelLogLines(t, h))
	resumedAt := h.Clock().Now().UTC()

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost, l2TrainTargetPath("main", "/resume"),
		map[string]any{"reason": "done", "requested_by": "ops"})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned resume")

	l2TrainWaitNotification(t, h, observer, "target-resumed", l2TrainProject, "main", nil)
	h.WaitTrainIdle()
	if raw := callerActionStatusRaw(t, h, "main"); raw["paused"] != false {
		t.Errorf("train.status paused after abandoned resume = %#v, want false", raw["paused"])
	}
	if count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_targets WHERE target = ? AND paused = 0", "main"); count != 1 {
		t.Errorf("resumed target rows after abandoned resume = %d, want 1", count)
	}
	event := l2TrainRequireEvent(t, l2TrainTargetEvents(t, h, "main"), "target_resumed", nil)
	if event.Reason != "done" || event.RequestedBy != "ops" || event.Since.IsZero() || !event.At.Equal(resumedAt) {
		t.Errorf("target_resumed event = %+v, want done by ops at %v", event, resumedAt)
	}
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}

// TestGivenUpCanceledRetryStillApplies checks that a retry whose caller disconnects inside its transaction still commits and logs no caller cancellation.
func TestGivenUpCanceledRetryStillApplies(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_actions")
	h := l2GivenUpStartHarness(t, gate)
	base := l2TrainPrepareTarget(t, h, "main")
	id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/given-up-retry", base, "given-up-retry", nil)
	const (
		runID   = int64(7301)
		checkID = int64(7302)
		jobID   = int64(7303)
		suiteID = int64(7304)
	)
	l2TrainFailSegment(t, h, "main", id, head, pr, runID, checkID, jobID, suiteID, "--- FAIL: TestGivenUpRetry\n")
	h.WaitTrainIdle()
	baseline := len(cancelLogLines(t, h))

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost,
		fmt.Sprintf("/api/v1/trains/segments/%d/retry", id),
		map[string]any{"requested_by": "ops"})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned retry")

	l2TrainWaitSegmentState(t, h, id, "checking")
	h.WaitTrainIdle()
	if cleared := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND failed_at IS NULL", id); cleared != 1 {
		t.Errorf("segment failed_at not cleared after abandoned retry")
	}
	events := l2TrainTargetEvents(t, h, "main")
	retryEvents := l2TrainFilterEvents(events, "segment_retry_requested", func(event trainapi.Event) bool {
		return event.SegmentID == id
	})
	if len(retryEvents) != 1 {
		t.Fatalf("segment_retry_requested events for %d = %+v, want 1; all events=%+v", id, retryEvents, events)
	}
	event := retryEvents[0]
	if event.RequestedBy != "ops" || len(event.RunIDs) != 1 || event.RunIDs[0] != runID {
		t.Errorf("segment_retry_requested event = %+v, want ops run %d", event, runID)
	}
	h.WaitFor("rerun-failed-jobs requested after abandoned retry", func() bool {
		return githubRequestCount(h, http.MethodPost, fmt.Sprintf("/actions/runs/%d/rerun-failed-jobs", runID)) == 1
	})
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}

// TestGivenUpCanceledAcceptStillApplies checks that an accept whose caller disconnects inside its transaction still commits and logs no caller cancellation.
func TestGivenUpCanceledAcceptStillApplies(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_segments")
	h := l2GivenUpStartHarness(t, gate)
	base := l2TrainPrepareTarget(t, h, "main")
	id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/given-up-accept", base, "given-up-accept", nil)
	const (
		runID   = int64(7401)
		checkID = int64(7402)
		jobID   = int64(7403)
		suiteID = int64(7404)
	)
	l2TrainFailSegment(t, h, "main", id, head, pr, runID, checkID, jobID, suiteID, "--- FAIL: TestGivenUpAccept\n")
	h.WaitTrainIdle()
	baseline := len(cancelLogLines(t, h))

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost,
		fmt.Sprintf("/api/v1/trains/segments/%d/accept", id),
		map[string]any{"reason": "known flaky", "requested_by": "ops"})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned accept")

	l2TrainWaitSegmentState(t, h, id, "passed")
	h.WaitTrainIdle()
	if recorded := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND accepted_failure = 1 AND accept_reason = ? AND failed_at IS NULL", id, "known flaky"); recorded != 1 {
		t.Errorf("segment accepted_failure/accept_reason/failed_at not recorded after abandoned accept")
	}
	events := l2TrainTargetEvents(t, h, "main")
	passedEvents := l2TrainFilterEvents(events, "segment_passed", func(event trainapi.Event) bool {
		return event.SegmentID == id
	})
	if len(passedEvents) != 1 {
		t.Fatalf("segment_passed events for %d = %+v, want 1; all events=%+v", id, passedEvents, events)
	}
	event := passedEvents[0]
	if !event.AcceptedFailure || event.Reason != "known flaky" {
		t.Errorf("segment_passed event = %+v, want accepted_failure reason known flaky", event)
	}
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}

// TestGivenUpCanceledSubmitStillAccepted checks that a submit whose caller disconnects inside its transaction still commits and logs no caller cancellation.
func TestGivenUpCanceledSubmitStillAccepted(t *testing.T) {
	gate := newL2GivenUpWriteGate("train_segments")
	h := l2GivenUpStartHarness(t, gate)
	base := l2TrainPrepareTarget(t, h, "main")
	const (
		branch = "train/main/given-up-submit"
		tag    = "given-up-submit"
	)
	head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"given-up-submit.txt": "submit\n"})
	h.WaitTrainIdle()
	baseline := len(cancelLogLines(t, h))

	gate.Arm()
	call, cancel := l2GivenUpStartRequest(t, h, http.MethodPost, "/api/v1/trains/submit", map[string]any{
		"target": "main", "branch": branch, "head": head, "base": base,
		"tag": tag, "requested_by": "session-a",
	})
	l2GivenUpAbandonAtGate(t, gate, call, cancel, "abandoned submit")

	h.WaitFor("submit accepted after caller cancel", func() bool {
		view := l2TrainGetStatus(t, h, "main")
		for _, segment := range view.Segments {
			if segment.Branch == branch && (segment.State == "accepted" || segment.State == "checking") {
				return true
			}
		}
		return false
	})
	h.WaitTrainIdle()
	view := l2TrainGetStatus(t, h, "main")
	var id int64
	for _, segment := range view.Segments {
		if segment.Branch == branch {
			id = segment.SegmentID
		}
	}
	if id <= 0 || view.TargetHead != base || view.NextBase != head || len(view.Segments) != 1 || view.Segments[0].SegmentID != id {
		t.Errorf("status after abandoned submit = head %s next_base %s segments %+v, want head %s next_base %s and segment %d",
			view.TargetHead, view.NextBase, view.Segments, base, head, id)
	}
	if id <= 0 {
		t.Fatalf("status after abandoned submit lacks segment on branch %s", branch)
	}
	events := l2TrainTargetEvents(t, h, "main")
	acceptedEvents := l2TrainFilterEvents(events, "segment_accepted", func(event trainapi.Event) bool {
		return event.SegmentID == id
	})
	if len(acceptedEvents) != 1 {
		t.Fatalf("segment_accepted events for %d = %+v, want 1; all events=%+v", id, acceptedEvents, events)
	}
	event := acceptedEvents[0]
	if event.Branch != branch || event.Head != head || event.Tag != tag || event.RequestedBy != "session-a" {
		t.Errorf("segment_accepted event = %+v, want branch %s head %s tag %s by session-a", event, branch, head, tag)
	}
	l2GivenUpRequireNoCancellationLog(t, h, baseline)
}
