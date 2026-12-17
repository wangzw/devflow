package notify

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type processorCall struct {
	stream string
	seq    int64
	at     time.Time
}

type testHandler struct {
	mu         sync.Mutex
	calls      []processorCall
	events     chan processorCall
	ledgerFn   func(ledger.Change) error
	externalFn func(external.Change) error
}

func newTestHandler() *testHandler {
	return &testHandler{events: make(chan processorCall, 1024)}
}

func (h *testHandler) record(call processorCall) {
	h.mu.Lock()
	h.calls = append(h.calls, call)
	h.mu.Unlock()
	h.events <- call
}

func (h *testHandler) ledgerChange(_ *gorm.DB, c ledger.Change) error {
	h.record(processorCall{stream: streamLedger, seq: c.Seq, at: c.At})
	if h.ledgerFn != nil {
		return h.ledgerFn(c)
	}
	return nil
}

func (h *testHandler) externalChange(_ *gorm.DB, c external.Change) error {
	h.record(processorCall{stream: streamExternal, seq: c.Seq, at: c.At})
	if h.externalFn != nil {
		return h.externalFn(c)
	}
	return nil
}

func (h *testHandler) recorded() []processorCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]processorCall(nil), h.calls...)
}

func (h *testHandler) recordedKeys() []changeKey {
	calls := h.recorded()
	keys := make([]changeKey, len(calls))
	for i, call := range calls {
		keys[i] = changeKey{stream: call.stream, seq: call.seq}
	}
	return keys
}

const processorWaitLimit = 10 * time.Second

func nextProcessorCall(t *testing.T, h *testHandler) processorCall {
	t.Helper()
	timer := time.NewTimer(processorWaitLimit)
	defer timer.Stop()
	select {
	case call := <-h.events:
		return call
	case <-timer.C:
		t.Fatal("timed out waiting for handler call")
		return processorCall{}
	}
}

func requireNoProcessorCall(t *testing.T, h *testHandler) {
	t.Helper()
	select {
	case call := <-h.events:
		t.Fatalf("unexpected handler call %+v", call)
	default:
	}
}

func waitProcessorFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(processorWaitLimit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("timed out waiting for %s", what)
}

type processorEnv struct {
	t     *testing.T
	base  time.Time
	clock *testclock.Clock
	db    *gorm.DB
	ext   *fakeExternal
	led   *fakeLedger
}

func newProcessorEnv(t *testing.T, extra ...core.Module) *processorEnv {
	t.Helper()
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clk := testclock.New(base)
	modules := append([]core.Module{Module(Options{})}, extra...)
	db := dbtest.Open(t, modules...)
	return &processorEnv{
		t:     t,
		base:  base,
		clock: clk,
		db:    db,
		ext:   &fakeExternal{},
		led:   &fakeLedger{},
	}
}

func (e *processorEnv) newModule(clk clock.Clock) *module {
	return &module{
		clock:     clk,
		retention: time.Hour,
		db:        e.db,
		external:  e.ext,
		session:   &fakeSession{},
		ledger:    e.led,
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (e *processorEnv) start(m *module, h handler) *processor {
	e.t.Helper()
	p := newProcessor(m, h)
	m.background = []background{p}
	m.Start(e.t.Context())
	e.t.Cleanup(m.Stop)
	return p
}

func (e *processorEnv) setPosition(t *testing.T, stream string, seq int64) {
	t.Helper()
	if err := e.db.Exec(
		`INSERT INTO notify_positions (stream, seq) VALUES (?, ?) ON CONFLICT(stream) DO UPDATE SET seq = excluded.seq`,
		stream, seq,
	).Error; err != nil {
		t.Fatalf("set position %s=%d: %v", stream, seq, err)
	}
}

func (e *processorEnv) positions(t *testing.T) map[string]int64 {
	t.Helper()
	var rows []struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	if err := e.db.Raw("SELECT stream, seq FROM notify_positions").Scan(&rows).Error; err != nil {
		t.Fatalf("read positions: %v", err)
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Stream] = row.Seq
	}
	return out
}

func (e *processorEnv) requirePosition(t *testing.T, stream string, want int64) {
	t.Helper()
	if got := e.positions(t)[stream]; got != want {
		t.Errorf("position %s = %d, want %d", stream, got, want)
	}
}

type processorNotice struct {
	Number int64  `gorm:"column:number"`
	Event  string `gorm:"column:event"`
}

func processorNotices(t *testing.T, db *gorm.DB) []processorNotice {
	t.Helper()
	var rows []processorNotice
	if err := db.Raw("SELECT number, event FROM notifications ORDER BY number").Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

func processorRecipients(t *testing.T, db *gorm.DB, number int64) []session.SessionID {
	t.Helper()
	var rows []struct {
		SessionID int64 `gorm:"column:session_id"`
	}
	if err := db.Raw(
		"SELECT session_id FROM notification_recipients WHERE number = ? ORDER BY session_id",
		number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read recipients of notification %d: %v", number, err)
	}
	out := make([]session.SessionID, len(rows))
	for i, row := range rows {
		out[i] = session.SessionID(row.SessionID)
	}
	return out
}

func seedProcessorNotification(t *testing.T, db *gorm.DB, number int64, at time.Time) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO notifications (number, event, at, text, data, created_at) VALUES (?, 'anomaly', ?, 'old', '{"anomalies":[1]}', ?)`,
		number, at, at,
	).Error; err != nil {
		t.Fatalf("seed notification %d: %v", number, err)
	}
}

// TestProcessorOrdersChangesByTimeThenLedger_REQNotice024 checks changes are
// processed by time with ledger first on ties and by sequence within a stream.
func TestProcessorOrdersChangesByTimeThenLedger_REQNotice024(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(5 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 3, At: base.Add(2 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base, Kind: external.ChangeTargetMoved})
	e.ext.putChange(external.Change{Seq: 2, ProjectID: 1, At: base.Add(3 * time.Minute), Kind: external.ChangeTargetMoved})
	e.ext.putChange(external.Change{Seq: 3, ProjectID: 1, At: base.Add(time.Minute), Kind: external.ChangeTargetMoved})

	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "all changes processed", func() bool {
		return len(h.recorded()) == 6 && m.Idle()
	})
	got := h.recordedKeys()
	want := []changeKey{
		{stream: streamLedger, seq: 1},
		{stream: streamExternal, seq: 1},
		{stream: streamExternal, seq: 2},
		{stream: streamExternal, seq: 3},
		{stream: streamLedger, seq: 2},
		{stream: streamLedger, seq: 3},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("processing order = %v, want %v", got, want)
	}
	e.requirePosition(t, streamLedger, 3)
	e.requirePosition(t, streamExternal, 3)
	if got := processorNotices(t, e.db); len(got) != 0 {
		t.Fatalf("notifications = %v, want none", got)
	}
}

// TestProcessorUnlistedChangesOnlyAdvancePositions checks changes without
// notifications advance positions without taking notification numbers.
func TestProcessorUnlistedChangesOnlyAdvancePositions(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 301, Item: item.ID, At: base.Add(2 * time.Minute), Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	e.led.putByIssue(2, 41, item)
	e.led.putChange(ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeItemUpdated, At: base,
		Data: handleData(t, ledger.ItemUpdatedData{Fields: []string{"title"}}),
	})
	e.led.putChange(ledger.Change{
		Seq: 2, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: base.Add(2 * time.Minute),
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	})
	e.led.putChange(ledger.Change{
		Seq: 3, Project: 2, Item: item.ID, Kind: ledger.ChangePendingRaised, Ref: 5, At: base.Add(4 * time.Minute),
	})
	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 2, Kind: external.ChangeTargetMoved, At: base.Add(time.Minute),
	})
	e.ext.putChange(external.Change{
		Seq: 2, ProjectID: 2, Kind: external.ChangeIssueComment, At: base.Add(3 * time.Minute),
		Data: handleData(t, external.IssueCommentData{
			Issue: 41, CommentID: 9001, Author: "user", Body: "comment body",
			URL: "https://github.com/example/app/issues/41#issuecomment-9001",
		}),
	})

	m := e.newModule(e.clock)
	e.start(m, newHandler(m))
	waitProcessorFor(t, "all changes processed", func() bool {
		pos := e.positions(t)
		return pos[streamLedger] == 3 && pos[streamExternal] == 2 && m.Idle()
	})
	notices := processorNotices(t, e.db)
	want := []processorNotice{
		{Number: 1, Event: recipients.EventUnitLanded},
		{Number: 2, Event: recipients.EventIssueComment},
	}
	if !slices.Equal(notices, want) {
		t.Fatalf("notifications = %+v, want %+v", notices, want)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{40}) {
		t.Errorf("recipients of 1 = %v, want [40]", got)
	}
	if got := processorRecipients(t, e.db, 2); !slices.Equal(got, []session.SessionID{30}) {
		t.Errorf("recipients of 2 = %v, want [30]", got)
	}
}

// TestProcessorRetriesSameChangeWithBackoff checks a failing change retries
// with 1s, 2s, 4s, 8s, 16s, 32s, then 1m intervals while later changes wait,
// and processing continues after success.
func TestProcessorRetriesSameChangeWithBackoff(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Second), Kind: ledger.ChangeItemUpdated})

	var failures atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 && failures.Add(1) <= 8 {
			return errors.New("processing failed")
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)

	delays := []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		32 * time.Second,
		time.Minute,
		time.Minute,
	}
	for i, delay := range delays {
		call := nextProcessorCall(t, h)
		if call.stream != streamLedger || call.seq != 1 {
			t.Fatalf("attempt %d handled %+v, want ledger change 1", i+1, call)
		}
		waitProcessorFor(t, "idle while waiting for retry", m.Idle)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 1 {
			t.Fatalf("after attempt %d there are %d timers, want 1", i+1, got)
		}
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 1 {
			t.Fatalf("attempt %d retried before %v: %d timers remain", i+1, delay, got)
		}
		e.clock.Advance(time.Millisecond)
	}

	success := nextProcessorCall(t, h)
	if success.stream != streamLedger || success.seq != 1 {
		t.Fatalf("successful retry handled %+v, want ledger change 1", success)
	}
	next := nextProcessorCall(t, h)
	if next.stream != streamLedger || next.seq != 2 {
		t.Fatalf("after success handled %+v, want ledger change 2", next)
	}
	waitProcessorFor(t, "idle after success", m.Idle)
	got := h.recordedKeys()
	want := []changeKey{
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("handled changes = %v, want %v", got, want)
	}
	e.requirePosition(t, streamLedger, 2)
}

// TestProcessorRetriesAfterHandlerPanic checks a handler panic retries the
// same change with the same backoff and later changes wait.
func TestProcessorRetriesAfterHandlerPanic(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Second), Kind: ledger.ChangeItemUpdated})

	var attempts atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 && attempts.Add(1) <= 2 {
			panic("handler panic")
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)

	for i, delay := range []time.Duration{time.Second, 2 * time.Second} {
		call := nextProcessorCall(t, h)
		if call.stream != streamLedger || call.seq != 1 {
			t.Fatalf("attempt %d handled %+v, want ledger change 1", i+1, call)
		}
		waitProcessorFor(t, "idle while waiting after panic", m.Idle)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 1 {
			t.Fatalf("after panic %d there are %d timers, want 1", i+1, got)
		}
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 1 {
			t.Fatalf("panic attempt %d retried before %v: %d timers remain", i+1, delay, got)
		}
		e.clock.Advance(time.Millisecond)
	}

	success := nextProcessorCall(t, h)
	if success.stream != streamLedger || success.seq != 1 {
		t.Fatalf("successful retry handled %+v, want ledger change 1", success)
	}
	next := nextProcessorCall(t, h)
	if next.stream != streamLedger || next.seq != 2 {
		t.Fatalf("after success handled %+v, want ledger change 2", next)
	}
	waitProcessorFor(t, "idle after panic recovery", m.Idle)
	e.requirePosition(t, streamLedger, 2)
}

// TestProcessorProcessesWhenWakeMissed checks a committed change is processed
// by the one-minute timer when its wake signal never arrives.
func TestProcessorProcessesWhenWakeMissed(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	if m.Idle() {
		t.Fatal("Idle reported true with a pending change and no wake signal")
	}
	requireNoProcessorCall(t, h)
	e.clock.Advance(time.Minute)
	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle after timer run", m.Idle)
	e.requirePosition(t, streamLedger, 1)
}

// TestProcessorStartsFromStoredPosition checks a new processor continues from
// the positions saved in notify_positions.
func TestProcessorStartsFromStoredPosition(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.setPosition(t, streamLedger, 2)
	e.setPosition(t, streamExternal, 1)
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 3, At: base.Add(2 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base, Kind: external.ChangeTargetMoved})
	e.ext.putChange(external.Change{Seq: 2, ProjectID: 1, At: base.Add(time.Minute), Kind: external.ChangeTargetMoved})
	e.ext.putChange(external.Change{Seq: 3, ProjectID: 1, At: base.Add(3 * time.Minute), Kind: external.ChangeTargetMoved})

	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "stored-position changes processed", func() bool {
		return len(h.recorded()) == 3 && m.Idle()
	})
	got := h.recordedKeys()
	want := []changeKey{
		{stream: streamExternal, seq: 2},
		{stream: streamLedger, seq: 3},
		{stream: streamExternal, seq: 3},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("handled changes = %v, want %v", got, want)
	}
	e.requirePosition(t, streamLedger, 3)
	e.requirePosition(t, streamExternal, 3)
}

type stoppingChangeHandler struct {
	handler
	seq     int64
	entered chan struct{}
	once    sync.Once
}

func (h *stoppingChangeHandler) ledgerChange(tx *gorm.DB, c ledger.Change) error {
	if err := h.handler.ledgerChange(tx, c); err != nil {
		return err
	}
	if c.Seq == h.seq {
		h.once.Do(func() { close(h.entered) })
		<-tx.Statement.Context.Done()
	}
	return nil
}

// TestProcessorWalkthrough_REQNotice028 checks the documented walkthrough
// produces 61 and 62 across restarts without duplicating notifications, and
// that stopping while change 312 is being written keeps its notification and
// position together.
func TestProcessorWalkthrough_REQNotice028(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	at311 := e.base
	at312 := at311
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})

	unit12 := ledger.Item{
		ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	unit15 := ledger.Item{
		ID: 15, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Unit waiting on dependency", Issue: 42,
		Owner: 50, Status: ledger.EventApproved,
	}
	e.led.putItem(unit12)
	e.led.putItem(unit15)
	e.led.putEvents(unit12.ID, ledger.EventRecord{
		ID: 301, Item: unit12.ID, At: at311, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change311 := ledger.Change{
		Seq: 311, Project: 2, Item: unit12.ID, Kind: ledger.ChangeEvent, Ref: 301, At: at311,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	change312 := ledger.Change{
		Seq: 312, Project: 2, Item: unit15.ID, Kind: ledger.ChangeDependencyMet, At: at312,
		Data: handleData(t, ledger.DependencyData{
			Step: ledger.StepStart, CausedByItem: unit12.ID, CausedByEvent: ledger.EventLanded,
		}),
	}
	seedProcessorNotification(t, e.db, 60, e.base.Add(-time.Hour))
	e.setPosition(t, streamLedger, 310)
	e.setPosition(t, streamExternal, 200)
	e.led.putChange(change311)
	e.led.putChange(change312)

	startInstance := func(wrap func(handler) handler) *module {
		t.Helper()
		m := e.newModule(e.clock)
		h := newHandler(m)
		if wrap != nil {
			h = wrap(h)
		}
		p := newProcessor(m, h)
		m.background = []background{p}
		t.Cleanup(m.Stop)
		m.Start(t.Context())
		return m
	}

	entered := make(chan struct{})
	first := startInstance(func(h handler) handler {
		return &stoppingChangeHandler{handler: h, seq: change312.Seq, entered: entered}
	})
	select {
	case <-entered:
	case <-time.After(processorWaitLimit):
		t.Fatal("timed out waiting for change 312 to write its notification")
	}
	if notices := processorNotices(t, e.db); len(notices) != 2 {
		t.Fatalf("notifications before Stop = %+v, want 60 and 61", notices)
	}
	first.Stop()
	wantBeforeRestart := []processorNotice{
		{Number: 60, Event: recipients.EventAnomaly},
		{Number: 61, Event: recipients.EventUnitLanded},
	}
	if got := processorNotices(t, e.db); !slices.Equal(got, wantBeforeRestart) {
		t.Fatalf("notifications after Stop = %+v, want %+v", got, wantBeforeRestart)
	}
	e.requirePosition(t, streamLedger, 311)
	e.requirePosition(t, streamExternal, 200)
	if got := processorRecipients(t, e.db, 61); !slices.Equal(got, []session.SessionID{40}) {
		t.Fatalf("recipients of 61 = %v, want [40]", got)
	}

	second := startInstance(nil)
	waitProcessorFor(t, "change 312 processed after restart", func() bool {
		notices := processorNotices(t, e.db)
		pos := e.positions(t)
		return len(notices) == 3 && notices[2].Number == 62 && pos[streamLedger] == 312 && second.Idle()
	})
	if got := processorRecipients(t, e.db, 62); !slices.Equal(got, []session.SessionID{50}) {
		t.Fatalf("recipients of 62 = %v, want [50]", got)
	}
	second.Stop()

	third := startInstance(nil)
	waitProcessorFor(t, "clean restart idle", func() bool {
		return third.Idle()
	})
	wantNotices := []processorNotice{
		{Number: 60, Event: recipients.EventAnomaly},
		{Number: 61, Event: recipients.EventUnitLanded},
		{Number: 62, Event: recipients.EventDependencyMet},
	}
	if got := processorNotices(t, e.db); !slices.Equal(got, wantNotices) {
		t.Fatalf("notifications after clean restart = %+v, want %+v", got, wantNotices)
	}
	if got := e.positions(t); got[streamLedger] != 312 || got[streamExternal] != 200 {
		t.Fatalf("positions after clean restart = %v, want ledger 312 and external 200", got)
	}
	third.Stop()
}

// TestProcessorFailEachWrite checks one change with two notifications commits
// notifications, recipients, and position together or not at all.
func TestProcessorFailEachWrite(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-fault",
		Resources: []any{fault.Plugin()},
	}
	e := newProcessorEnv(t, faultModule)
	base := e.base
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 101, Item: item.ID, At: base, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 7, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 101, At: base,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(change)

	m := e.newModule(e.clock)
	p := newProcessor(m, newHandler(m))
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}
	dbtest.FailEachWrite(t, e.db, fault, func() error {
		return p.apply(t.Context(), next)
	})

	want := []processorNotice{
		{Number: 1, Event: recipients.EventUnitLanded},
		{Number: 2, Event: recipients.EventUnitEnded},
	}
	if got := processorNotices(t, e.db); !slices.Equal(got, want) {
		t.Fatalf("notifications after FailEachWrite = %+v, want %+v", got, want)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{40}) {
		t.Errorf("recipients of 1 = %v, want [40]", got)
	}
	if got := processorRecipients(t, e.db, 2); !slices.Equal(got, []session.SessionID{30}) {
		t.Errorf("recipients of 2 = %v, want [30]", got)
	}
	e.requirePosition(t, streamLedger, 7)
	e.requirePosition(t, streamExternal, 0)
}

// TestProcessorIdleBeforeStartAndAfterStop checks Idle does not query the
// database before Start or after Stop.
func TestProcessorIdleBeforeStartAndAfterStop(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	h := newTestHandler()
	m := e.newModule(e.clock)
	p := newProcessor(m, h)
	if !p.Idle() {
		t.Fatal("Idle is false before Start")
	}
	if got := e.led.changesCount(); got != 0 {
		t.Fatalf("ledger Changes called %d times before Start, want 0", got)
	}
	if got := e.ext.changesCount(); got != 0 {
		t.Fatalf("external Changes called %d times before Start, want 0", got)
	}

	e.start(m, h)
	waitProcessorFor(t, "pending change processed", func() bool {
		return len(h.recorded()) == 1 && m.Idle()
	})
	m.Stop()
	ledgerCalls := e.led.changesCount()
	externalCalls := e.ext.changesCount()
	e.led.putChange(ledger.Change{Seq: 2, At: e.base.Add(time.Minute), Kind: ledger.ChangeItemUpdated})
	e.led.setChangesErr(errors.New("must not query after Stop"))
	if !p.Idle() {
		t.Fatal("Idle is false after Stop")
	}
	if got := e.led.changesCount(); got != ledgerCalls {
		t.Fatalf("ledger Changes called %d times after Stop, want %d", got, ledgerCalls)
	}
	if got := e.ext.changesCount(); got != externalCalls {
		t.Fatalf("external Changes called %d times after Stop, want %d", got, externalCalls)
	}
}

// TestProcessorIdleReportsPendingChangeUntilProcessed checks Idle is false
// for an upstream change without a signal and true after processing finishes.
func TestProcessorIdleReportsPendingChangeUntilProcessed(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	if m.Idle() {
		t.Fatal("Idle is true while a pending change has no wake signal")
	}
	requireNoProcessorCall(t, h)
	e.led.signal()
	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle after processing", m.Idle)
	if !m.Idle() {
		t.Fatal("Idle is false after the pending change was processed")
	}
}

// TestProcessorIdleWaitsForRetry checks Idle is true while the failed change
// waits for its retry, including when a later change waits in the other stream.
func TestProcessorIdleWaitsForRetry(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		return errors.New("processing failed")
	}
	m := e.newModule(e.clock)
	e.start(m, h)
	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)

	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 1, At: base.Add(time.Minute), Kind: external.ChangeTargetMoved,
	})
	if !m.Idle() {
		t.Fatal("Idle is false while waiting for retry with a later change pending")
	}
	requireNoProcessorCall(t, h)
	if got := len(h.recorded()); got != 1 {
		t.Fatalf("handled %d changes, want 1", got)
	}
}

// TestProcessorIdleEarlierChangeDuringRetry checks Idle is false when an
// earlier change is appended to the other stream while a retry is waiting.
func TestProcessorIdleEarlierChangeDuringRetry(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		return errors.New("processing failed")
	}
	m := e.newModule(e.clock)
	e.start(m, h)
	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)

	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 1, At: base.Add(-time.Minute), Kind: external.ChangeTargetMoved,
	})
	if m.Idle() {
		t.Fatal("Idle is true when an earlier change is ready without a wake signal")
	}
	requireNoProcessorCall(t, h)
	if got := len(h.recorded()); got != 1 {
		t.Fatalf("handled %d changes, want 1", got)
	}
}

type skewClock struct {
	*testclock.Clock

	mu   sync.RWMutex
	skew time.Duration
}

var _ clock.Clock = (*skewClock)(nil)

func (c *skewClock) Now() time.Time {
	c.mu.RLock()
	skew := c.skew
	c.mu.RUnlock()
	return c.Clock.Now().Add(skew)
}

func (c *skewClock) addSkew(d time.Duration) {
	c.mu.Lock()
	c.skew += d
	c.mu.Unlock()
}

// TestProcessorIdleWhenRetryDueWithoutStarting checks Idle is false when a
// retry is due but has not started yet.
func TestProcessorIdleWhenRetryDueWithoutStarting(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	skew := &skewClock{Clock: e.clock}
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		return errors.New("processing failed")
	}
	m := e.newModule(skew)
	e.start(m, h)
	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)
	if got := e.clock.Waiters(); got != 1 {
		t.Fatalf("retry registered %d timers, want 1", got)
	}

	skew.addSkew(time.Second)
	if m.Idle() {
		t.Fatal("Idle is true when the retry is due but has not started")
	}
	requireNoProcessorCall(t, h)
	if got := len(h.recorded()); got != 1 {
		t.Fatalf("handled %d changes, want 1", got)
	}
}

// TestProcessorIdleReturnsFalseOnQueryError checks Idle is false when reading
// the next change from either stream fails.
func TestProcessorIdleReturnsFalseOnQueryError(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	e.ext.setChangesErr(errors.New("external query failed"))
	if m.Idle() {
		t.Fatal("Idle is true when the external changes query fails")
	}
	e.ext.setChangesErr(nil)
	e.led.setChangesErr(errors.New("ledger query failed"))
	if m.Idle() {
		t.Fatal("Idle is true when the ledger changes query fails")
	}
}

// TestProcessorStopWaitsForCurrentChangeAndLeavesNoGoroutines checks Stop waits
// for the change being handled, stops writing, and leaves no processor
// goroutines behind.
func TestProcessorStopWaitsForCurrentChangeAndLeavesNoGoroutines(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Minute), Kind: ledger.ChangeItemUpdated})
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}
	m := e.newModule(e.clock)
	p := newProcessor(m, h)
	m.background = []background{p}
	t.Cleanup(m.Stop)
	m.Start(t.Context())
	<-entered

	stopDone := make(chan struct{})
	go func() {
		m.Stop()
		close(stopDone)
	}()
	waitProcessorFor(t, "Stop to begin", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.stopped
	})
	select {
	case <-stopDone:
		t.Fatal("Stop returned while a change was still being handled")
	default:
	}
	close(release)
	<-stopDone

	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls = %d, want 1 (change 2 must not start)", got)
	}
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(processorWaitLimit)
	for {
		n := runtime.Stack(buf, true)
		if n >= len(buf) {
			t.Fatal("goroutine stacks exceed buffer")
		}
		stacks := buf[:n]
		if !bytes.Contains(stacks, []byte("notify.(*processor).watch")) &&
			!bytes.Contains(stacks, []byte("notify.(*processor).run")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("processor goroutines remain after Stop")
		}
		runtime.Gosched()
	}

	before := dbtest.Dump(t, e.db)
	beforePos := e.positions(t)
	e.led.addChange(ledger.Change{Seq: 3, At: base.Add(2 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.clock.Advance(time.Minute)
	if after := dbtest.Dump(t, e.db); after != before {
		t.Fatalf("database changed after Stop\nbefore:\n%s\nafter:\n%s", before, after)
	}
	afterPos := e.positions(t)
	if beforePos[streamLedger] != afterPos[streamLedger] || beforePos[streamExternal] != afterPos[streamExternal] {
		t.Fatalf("positions changed after Stop: before %v after %v", beforePos, afterPos)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls after Stop = %d, want 1", got)
	}
}

// TestProcessorRetryBackoffResetsForNextChange checks a change that succeeds
// after retries resets the failure count, so the next change's first failure
// waits one second rather than inheriting the previous change's backoff.
func TestProcessorRetryBackoffResetsForNextChange(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Second), Kind: ledger.ChangeItemUpdated})

	var firstFailures, secondFailures atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		switch c.Seq {
		case 1:
			if firstFailures.Add(1) <= 6 {
				return errors.New("change 1 failed")
			}
		case 2:
			if secondFailures.Add(1) <= 1 {
				return errors.New("change 2 failed")
			}
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)

	for i, delay := range []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		32 * time.Second,
	} {
		call := nextProcessorCall(t, h)
		if call.stream != streamLedger || call.seq != 1 {
			t.Fatalf("attempt %d handled %+v, want ledger change 1", i+1, call)
		}
		waitProcessorFor(t, "idle while change 1 waits for retry", m.Idle)
		requireNoProcessorCall(t, h)
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		e.clock.Advance(time.Millisecond)
	}

	success := nextProcessorCall(t, h)
	if success.stream != streamLedger || success.seq != 1 {
		t.Fatalf("successful change 1 retry handled %+v, want ledger change 1", success)
	}
	firstChange2 := nextProcessorCall(t, h)
	if firstChange2.stream != streamLedger || firstChange2.seq != 2 {
		t.Fatalf("after change 1 success handled %+v, want ledger change 2 without advancing the clock", firstChange2)
	}
	waitProcessorFor(t, "idle while change 2 waits for retry", m.Idle)
	requireNoProcessorCall(t, h)
	if got := e.clock.Waiters(); got != 1 {
		t.Fatalf("change 2 first failure registered %d timers, want 1", got)
	}
	e.clock.Advance(999 * time.Millisecond)
	requireNoProcessorCall(t, h)
	if got := e.clock.Waiters(); got != 1 {
		t.Fatalf("change 2 retried before 1s: %d timers remain", got)
	}
	e.clock.Advance(time.Millisecond)
	retry := nextProcessorCall(t, h)
	if retry.stream != streamLedger || retry.seq != 2 {
		t.Fatalf("change 2 retry handled %+v, want ledger change 2", retry)
	}
	waitProcessorFor(t, "idle after change 2 succeeds", m.Idle)
	e.requirePosition(t, streamLedger, 2)
}

// TestProcessorExternalSignalWakes checks an external change committed after
// idle is processed from the external Subscribe signal without the timer.
func TestProcessorExternalSignalWakes(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 1, At: e.base, Kind: external.ChangeTargetMoved,
	})
	if m.Idle() {
		t.Fatal("Idle is true while an external change has no wake signal")
	}
	requireNoProcessorCall(t, h)
	e.ext.signal()
	call := nextProcessorCall(t, h)
	if call.stream != streamExternal || call.seq != 1 {
		t.Fatalf("handled %+v, want external change 1", call)
	}
	waitProcessorFor(t, "idle after external signal", m.Idle)
	e.requirePosition(t, streamExternal, 1)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestProcessorFailureLogNamesChange checks errors and panics from handling a
// change are logged with the stream and sequence, and returned errors keep the
// original error discoverable with errors.Is.
func TestProcessorFailureLogNamesChange(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("handler failed")

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		change := ledger.Change{Seq: 312, At: e.base, Kind: ledger.ChangeItemUpdated}
		e.led.putChange(change)
		h := newTestHandler()
		h.ledgerFn = func(ledger.Change) error { return sentinel }

		check := newProcessor(e.newModule(e.clock), h)
		err := check.applyChecked(t.Context(), nextChange{
			key: changeKey{stream: streamLedger, seq: change.Seq}, at: change.At, ledger: change,
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("applyChecked error = %v, want it to wrap %v", err, sentinel)
		}

		m := e.newModule(e.clock)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		if call := nextProcessorCall(t, h); call.seq != change.Seq {
			t.Fatalf("handled %+v, want ledger change %d", call, change.Seq)
		}
		waitProcessorFor(t, "error log naming ledger change 312", func() bool {
			return strings.Contains(logs.String(), "ledger change 312")
		})
		m.Stop()
	})

	t.Run("panic", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		e.ext.putChange(external.Change{
			Seq: 7, ProjectID: 1, At: e.base, Kind: external.ChangeTargetMoved,
		})
		h := newTestHandler()
		h.externalFn = func(external.Change) error { panic("handler panicked") }
		m := e.newModule(e.clock)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		if call := nextProcessorCall(t, h); call.stream != streamExternal || call.seq != 7 {
			t.Fatalf("handled %+v, want external change 7", call)
		}
		waitProcessorFor(t, "panic log naming external change 7", func() bool {
			return strings.Contains(logs.String(), "external change 7")
		})
		m.Stop()
	})
}

type idleAdvanceLedger struct {
	*fakeLedger
	armed   atomic.Bool
	clock   *testclock.Clock
	entered <-chan struct{}
	t       *testing.T
}

func (l *idleAdvanceLedger) Changes(handle *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	out, err := l.fakeLedger.Changes(handle, after, limit)
	if err != nil {
		return out, err
	}
	if l.armed.CompareAndSwap(true, false) {
		l.clock.Advance(time.Second)
		timer := time.NewTimer(processorWaitLimit)
		defer timer.Stop()
		select {
		case <-l.entered:
		case <-timer.C:
			l.t.Errorf("timed out waiting for retry to enter handler")
		}
	}
	return out, nil
}

// TestProcessorIdleChecksPositionBeforeLoop checks Idle reads the position
// before asking Loop.Idle: a retry that becomes due during the position query
// and starts running must be reported busy, not idle.
func TestProcessorIdleChecksPositionBeforeLoop(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHandler()

	var attempts atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		if attempts.Add(1) == 1 {
			return errors.New("processing failed")
		}
		close(entered)
		<-release
		return nil
	}
	m := e.newModule(e.clock)
	wrapper := &idleAdvanceLedger{fakeLedger: e.led, clock: e.clock, entered: entered, t: t}
	m.ledger = wrapper
	e.start(m, h)

	call := nextProcessorCall(t, h)
	if call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)
	if got := e.clock.Waiters(); got != 1 {
		t.Fatalf("retry registered %d timers, want 1", got)
	}

	wrapper.armed.Store(true)
	idle := m.Idle()
	releaseHandler()
	if idle {
		t.Fatal("Idle is true while the retry started during the position query is running")
	}
	waitProcessorFor(t, "idle after retry succeeds", m.Idle)
	e.requirePosition(t, streamLedger, 1)
}

// TestProcessorChangesQueriesUseOneTransaction checks both Changes lookups
// during next run in one read transaction and ask for one change.
func TestProcessorChangesQueriesUseOneTransaction(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	e.led.putChange(ledger.Change{Seq: 1, At: e.base, Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 1, At: e.base, Kind: external.ChangeTargetMoved,
	})
	m := e.newModule(e.clock)
	p := newProcessor(m, newTestHandler())
	if _, ok, err := p.next(t.Context()); err != nil || !ok {
		t.Fatalf("next = ok %v, err %v, want a chosen change", ok, err)
	}
	ledgerQueries := e.led.changeQueries()
	externalQueries := e.ext.changeQueries()
	if len(ledgerQueries) != 1 || len(externalQueries) != 1 {
		t.Fatalf("Changes calls = ledger %d, external %d, want 1 each", len(ledgerQueries), len(externalQueries))
	}
	ledgerQuery, externalQuery := ledgerQueries[0], externalQueries[0]
	if ledgerQuery.limit != 1 || externalQuery.limit != 1 {
		t.Fatalf("Changes limits = ledger %d, external %d, want 1 each", ledgerQuery.limit, externalQuery.limit)
	}
	if ledgerQuery.handle == nil || externalQuery.handle == nil ||
		ledgerQuery.handle.Statement == nil || externalQuery.handle.Statement == nil ||
		ledgerQuery.handle.Statement.ConnPool == nil || externalQuery.handle.Statement.ConnPool == nil {
		t.Fatal("Changes received no transaction handle")
	}
	if ledgerQuery.handle != externalQuery.handle ||
		ledgerQuery.handle.Statement.ConnPool != externalQuery.handle.Statement.ConnPool {
		t.Fatalf("Changes handles differ: ledger %p, external %p, want the same read transaction",
			ledgerQuery.handle, externalQuery.handle)
	}
	if ledgerQuery.handle == m.db {
		t.Fatal("Changes received the pool handle instead of a read transaction")
	}
	if m.db.Statement != nil && ledgerQuery.handle.Statement.ConnPool == m.db.Statement.ConnPool {
		t.Fatal("Changes received the pool connection instead of a read transaction")
	}
}
