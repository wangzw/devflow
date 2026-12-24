package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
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
	trainFn    func(train.SourceEvent) error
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

func (h *testHandler) trainChange(_ *gorm.DB, ev train.SourceEvent) error {
	h.record(processorCall{stream: "train", seq: ev.ID, at: ev.At})
	if h.trainFn != nil {
		return h.trainFn(ev)
	}
	return nil
}

func (h *failByKeyHandler) trainChange(tx *gorm.DB, ev train.SourceEvent) error {
	return h.inner.trainChange(tx, ev)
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
		if got := e.clock.Waiters(); got != 2 {
			t.Fatalf("after attempt %d there are %d timers, want 2 (change retry and hourly shelved retry)", i+1, got)
		}
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 2 {
			t.Fatalf("attempt %d retried before %v: %d timers remain, want 2", i+1, delay, got)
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
		if got := e.clock.Waiters(); got != 2 {
			t.Fatalf("after panic %d there are %d timers, want 2 (change retry and hourly shelved retry)", i+1, got)
		}
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		if got := e.clock.Waiters(); got != 2 {
			t.Fatalf("panic attempt %d retried before %v: %d timers remain, want 2", i+1, delay, got)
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
	if got := e.clock.Waiters(); got != 2 {
		t.Fatalf("retry registered %d timers, want 2 (change retry and hourly shelved retry)", got)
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
	if got := e.clock.Waiters(); got != 2 {
		t.Fatalf("change 2 first failure registered %d timers, want 2 (change retry and hourly shelved retry)", got)
	}
	e.clock.Advance(999 * time.Millisecond)
	requireNoProcessorCall(t, h)
	if got := e.clock.Waiters(); got != 2 {
		t.Fatalf("change 2 retried before 1s: %d timers remain, want 2", got)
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

func requireNoShelvedOrRestoredLogs(t *testing.T, logged string) {
	t.Helper()
	for _, forbidden := range []string{
		`msg="notify: shelved change"`,
		`msg="notify: shelved change after panic"`,
		`msg="notify: restored shelved change"`,
	} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("logs = %q, want no %s", logged, forbidden)
		}
	}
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
	if got := e.clock.Waiters(); got != 2 {
		t.Fatalf("retry registered %d timers, want 2 (change retry and hourly shelved retry)", got)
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

func processorShelvedRows(t *testing.T, db *gorm.DB) []ShelvedChange {
	t.Helper()
	rows, err := (&module{}).Shelved(db)
	if err != nil {
		t.Fatalf("read shelved rows: %v", err)
	}
	return rows
}

func seedProcessorShelved(t *testing.T, db *gorm.DB, row ShelvedChange) {
	t.Helper()
	if err := insertShelved(db, row); err != nil {
		t.Fatalf("seed shelved change %s/%d: %v", row.Source, row.Seq, err)
	}
}

func processorRetryDelay(failures int) time.Duration {
	delay := time.Second
	for i := 1; i < failures; i++ {
		if delay >= time.Minute/2 {
			return time.Minute
		}
		delay *= 2
	}
	return delay
}

// TestProcessorShelvesAfterStrictlyTenMinutes checks a change retries at ten
// minutes and is shelved on the next failure strictly after ten minutes.
func TestProcessorShelvesAfterStrictlyTenMinutes(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	sentinel := errors.New("handler failed")

	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error { return sentinel }
	m := e.newModule(e.clock)
	p := newProcessor(m, h)
	change := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}

	if err := p.applyChecked(t.Context(), next); !errors.Is(err, sentinel) {
		t.Fatalf("first failure error = %v, want it to wrap %v", err, sentinel)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved after first failure = %+v, want none", rows)
	}

	e.clock.Reset(base.Add(10 * time.Minute))
	if err := p.applyChecked(t.Context(), next); !errors.Is(err, sentinel) {
		t.Fatalf("failure at exactly ten minutes = %v, want it to wrap %v", err, sentinel)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved at exactly ten minutes = %+v, want none", rows)
	}

	attemptAt := base.Add(10*time.Minute + time.Nanosecond)
	e.clock.Reset(attemptAt)
	if err := p.applyChecked(t.Context(), next); err != nil {
		t.Fatalf("failure after ten minutes = %v, want shelved", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 {
		t.Fatalf("shelved after ten minutes = %+v, want one row", rows)
	}
	want := ShelvedChange{
		Project:       0,
		Source:        streamLedger,
		Seq:           1,
		Attempts:      1,
		LastError:     sentinel.Error(),
		FirstFailedAt: base,
		LastFailedAt:  attemptAt,
	}
	if rows[0] != want {
		t.Fatalf("shelved row = %+v, want %+v", rows[0], want)
	}
	e.requirePosition(t, streamLedger, 1)
	if got := processorNotices(t, e.db); len(got) != 0 {
		t.Fatalf("notifications = %+v, want none", got)
	}
}

// TestProcessorShelvesFailingChangeAndContinues checks a repeatedly failing
// change is shelved after ten minutes without a notification and later changes
// from both sources continue in order.
func TestProcessorShelvesFailingChangeAndContinues(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Minute), Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base.Add(30 * time.Second), Kind: external.ChangeTargetMoved})

	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 {
			return errors.New("processing failed")
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)

	for attempt := 1; attempt <= 16; attempt++ {
		call := nextProcessorCall(t, h)
		if call.stream != streamLedger || call.seq != 1 {
			t.Fatalf("attempt %d handled %+v, want ledger change 1", attempt, call)
		}
		if attempt == 16 {
			break
		}
		waitProcessorFor(t, "idle while waiting for retry", m.Idle)
		requireNoProcessorCall(t, h)
		if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
			t.Fatalf("attempt %d shelved before ten minutes: %+v", attempt, rows)
		}
		delay := processorRetryDelay(attempt)
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		e.clock.Advance(time.Millisecond)
	}

	if call := nextProcessorCall(t, h); call.stream != streamExternal || call.seq != 1 {
		t.Fatalf("first change after shelving = %+v, want external change 1", call)
	}
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 2 {
		t.Fatalf("second change after shelving = %+v, want ledger change 2", call)
	}
	waitProcessorFor(t, "idle after later changes", m.Idle)

	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 {
		t.Fatalf("shelved rows = %+v, want one row", rows)
	}
	if rows[0].Source != streamLedger || rows[0].Seq != 1 || rows[0].Attempts != 1 ||
		rows[0].LastError != "processing failed" {
		t.Fatalf("shelved row = %+v, want ledger 1 attempts 1 with processing failed", rows[0])
	}
	if !rows[0].FirstFailedAt.Equal(base) || !rows[0].LastFailedAt.Equal(e.clock.Now()) {
		t.Fatalf("shelved times = %v, %v, want first %v and last %v",
			rows[0].FirstFailedAt, rows[0].LastFailedAt, base, e.clock.Now())
	}
	e.requirePosition(t, streamLedger, 2)
	e.requirePosition(t, streamExternal, 1)
	if got := processorNotices(t, e.db); len(got) != 0 {
		t.Fatalf("notifications = %+v, want none", got)
	}
}

// TestProcessorPanicFailureCanBeShelved checks a panic is counted as a failure
// and, strictly after ten minutes, is shelved while its stack is logged naming
// the change.
func TestProcessorPanicFailureCanBeShelved(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putItem(ledger.Item{ID: 12, Project: 2})
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error { panic("handler panicked") }
	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, h)
	change := ledger.Change{Seq: 1, Item: 12, At: base, Kind: ledger.ChangeItemUpdated}
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}

	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("first panic was not re-raised")
			}
			if !strings.Contains(fmt.Sprint(r), "ledger change 1") {
				t.Fatalf("panic = %v, want it to name ledger change 1", r)
			}
		}()
		_ = p.applyChecked(t.Context(), next)
	}()
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved after first panic = %+v, want none", rows)
	}

	attemptAt := base.Add(10*time.Minute + time.Second)
	e.clock.Reset(attemptAt)
	if err := p.applyChecked(t.Context(), next); err != nil {
		t.Fatalf("panic after ten minutes returned %v, want shelved", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Project != 2 || rows[0].Source != streamLedger || rows[0].Seq != 1 ||
		rows[0].Attempts != 1 || rows[0].LastError != "handler panicked" ||
		!rows[0].FirstFailedAt.Equal(base) || !rows[0].LastFailedAt.Equal(attemptAt) {
		t.Fatalf("shelved rows after panic = %+v, want project 2 ledger 1 attempts 1 first %v last %v",
			rows, base, attemptAt)
	}
	e.requirePosition(t, streamLedger, 1)
	logged := logs.String()
	for _, want := range []string{"ledger change 1", "stack=", "stream=ledger", "seq=1", "project=2"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("shelved panic log = %q, want it to contain %q", logged, want)
		}
	}
}

// TestProcessorShelvesPanicAndContinues checks a panicking change shelved after
// ten minutes no longer blocks later changes.
func TestProcessorShelvesPanicAndContinues(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Second), Kind: ledger.ChangeItemUpdated})
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 {
			panic("handler panicked")
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)

	for attempt := 1; attempt <= 16; attempt++ {
		call := nextProcessorCall(t, h)
		if call.stream != streamLedger || call.seq != 1 {
			t.Fatalf("attempt %d handled %+v, want ledger change 1", attempt, call)
		}
		if attempt == 16 {
			break
		}
		waitProcessorFor(t, "idle while waiting for retry after panic", m.Idle)
		requireNoProcessorCall(t, h)
		delay := processorRetryDelay(attempt)
		e.clock.Advance(delay - time.Millisecond)
		requireNoProcessorCall(t, h)
		e.clock.Advance(time.Millisecond)
	}
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 2 {
		t.Fatalf("change after panic shelving = %+v, want ledger change 2", call)
	}
	waitProcessorFor(t, "idle after panic shelving", m.Idle)
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Source != streamLedger || rows[0].Seq != 1 {
		t.Fatalf("shelved rows = %+v, want ledger 1", rows)
	}
	e.requirePosition(t, streamLedger, 2)
}

type failOnceHandler struct {
	handler
	failed atomic.Bool
}

func (h *failOnceHandler) ledgerChange(tx *gorm.DB, c ledger.Change) error {
	if h.failed.CompareAndSwap(false, true) {
		return errors.New("temporary failure")
	}
	return h.handler.ledgerChange(tx, c)
}

func (h *failOnceHandler) externalChange(tx *gorm.DB, c external.Change) error {
	return h.handler.externalChange(tx, c)
}

// TestProcessorShelvingRecoveryWithinTenMinutes checks a change that recovers
// after a failure is processed normally without a shelved row or delayed
// metadata.
func TestProcessorShelvingRecoveryWithinTenMinutes(t *testing.T) {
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
		ID: 301, Item: item.ID, At: base, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	e.led.putChange(ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: base,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	})

	m := e.newModule(e.clock)
	h := &failOnceHandler{handler: newHandler(m)}
	e.start(m, h)
	waitProcessorFor(t, "first failure handled", func() bool {
		return h.failed.Load()
	})
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)
	e.clock.Advance(time.Second)
	waitProcessorFor(t, "recovered change processed", func() bool {
		return e.positions(t)[streamLedger] == 1 && m.Idle()
	})
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after recovery = %+v, want none", rows)
	}
	notices := processorNotices(t, e.db)
	if len(notices) == 0 {
		t.Fatal("recovered change produced no notifications")
	}
	var data []string
	if err := e.db.Raw("SELECT data FROM notifications").Scan(&data).Error; err != nil {
		t.Fatalf("read notification data: %v", err)
	}
	for _, stored := range data {
		if strings.Contains(stored, `"delayed"`) {
			t.Fatalf("notification data = %s, want no delayed metadata", stored)
		}
	}
}

// TestProcessorShelvingRollsBackOnWriteFailure checks a shelving transaction
// writes neither the shelved row nor the position when either write fails, and
// keeps retrying the change until shelving commits.
func TestProcessorShelvingRollsBackOnWriteFailure(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-shelve-fault",
		Resources: []any{fault.Plugin()},
	}
	e := newProcessorEnv(t, faultModule)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Second), Kind: ledger.ChangeItemUpdated})
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 {
			return errors.New("handler failed")
		}
		return nil
	}
	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, h)
	change := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}
	if err := p.applyChecked(t.Context(), next); err == nil {
		t.Fatal("initial failure returned nil error")
	}
	<-h.events
	e.clock.Advance(10*time.Minute + time.Second)

	m.background = []background{p}
	fault.Arm(1)
	m.Start(t.Context())
	t.Cleanup(m.Stop)

	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle after failed shelved insert", m.Idle)
	requireNoProcessorCall(t, h)
	requireNoShelvedOrRestoredLogs(t, logs.String())
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after failed insert = %+v, want none", rows)
	}
	if got := e.positions(t)[streamLedger]; got != 0 {
		t.Fatalf("ledger position after failed insert = %d, want 0", got)
	}

	fault.Arm(2)
	e.clock.Advance(time.Second)
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	waitProcessorFor(t, "idle after failed position write", m.Idle)
	requireNoProcessorCall(t, h)
	requireNoShelvedOrRestoredLogs(t, logs.String())
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after failed position write = %+v, want none", rows)
	}
	if got := e.positions(t)[streamLedger]; got != 0 {
		t.Fatalf("ledger position after failed position write = %d, want 0", got)
	}

	fault.Arm(0)
	e.clock.Advance(2 * time.Second)
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 1 {
		t.Fatalf("handled %+v, want ledger change 1", call)
	}
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 2 {
		t.Fatalf("handled %+v, want ledger change 2 after shelving", call)
	}
	waitProcessorFor(t, "idle after shelving succeeds", m.Idle)
	if got := strings.Count(logs.String(), `msg="notify: shelved change"`); got != 1 {
		t.Fatalf("shelved logs = %d, want 1: %q", got, logs.String())
	}
	if strings.Contains(logs.String(), `msg="notify: restored shelved change"`) {
		t.Fatalf("unexpected restored log after shelving: %q", logs.String())
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Source != streamLedger || rows[0].Seq != 1 {
		t.Fatalf("shelved rows = %+v, want ledger 1", rows)
	}
	e.requirePosition(t, streamLedger, 2)
}

// TestProcessorShelvingProjectAttribution checks shelved rows take the ledger
// item project, fall back to zero when the item is missing or lookup fails,
// and keep the external change project including zero.
func TestProcessorShelvingProjectAttribution(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		stream  string
		itemID  ledger.ItemID
		project external.ProjectID
		ext     external.ProjectID
		setup   func(*processorEnv)
		want    external.ProjectID
	}{
		{
			name:   "ledger item project",
			stream: streamLedger,
			itemID: 12,
			setup: func(e *processorEnv) {
				e.led.putItem(ledger.Item{ID: 12, Project: 2})
			},
			want: 2,
		},
		{
			name:   "ledger missing item",
			stream: streamLedger,
			itemID: 99,
			want:   0,
		},
		{
			name:   "ledger lookup error",
			stream: streamLedger,
			itemID: 12,
			setup: func(e *processorEnv) {
				e.led.putItem(ledger.Item{ID: 12, Project: 2})
				e.led.setGetErr(errors.New("ledger lookup failed"))
			},
			want: 0,
		},
		{
			name:   "external project",
			stream: streamExternal,
			ext:    5,
			want:   5,
		},
		{
			name:   "external zero project",
			stream: streamExternal,
			ext:    0,
			setup:  func(*processorEnv) {},
			want:   0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			m := e.newModule(e.clock)
			h := newTestHandler()
			h.ledgerFn = func(ledger.Change) error { return errors.New("handler failed") }
			h.externalFn = func(external.Change) error { return errors.New("handler failed") }
			p := newProcessor(m, h)
			var next nextChange
			if tc.stream == streamLedger {
				c := ledger.Change{Seq: 4, Item: tc.itemID, At: e.base, Kind: ledger.ChangeItemUpdated}
				next = nextChange{key: changeKey{stream: streamLedger, seq: c.Seq}, at: c.At, ledger: c}
			} else {
				c := external.Change{Seq: 7, ProjectID: tc.ext, At: e.base, Kind: external.ChangeTargetMoved}
				next = nextChange{key: changeKey{stream: streamExternal, seq: c.Seq}, at: c.At, external: c}
			}
			if err := p.applyChecked(t.Context(), next); err == nil {
				t.Fatal("initial failure returned nil error")
			}
			e.clock.Advance(10*time.Minute + time.Second)
			if err := p.applyChecked(t.Context(), next); err != nil {
				t.Fatalf("shelving call returned %v, want nil", err)
			}
			rows := processorShelvedRows(t, e.db)
			if len(rows) != 1 {
				t.Fatalf("shelved rows = %+v, want one row", rows)
			}
			if rows[0].Project != tc.want || rows[0].Source != tc.stream || rows[0].Seq != next.key.seq {
				t.Fatalf("shelved row = %+v, want project %d source %s seq %d",
					rows[0], tc.want, tc.stream, next.key.seq)
			}
		})
	}
}

// TestProcessorShelvingResetsFirstFailureOnRestart checks a new processor
// starts the ten-minute failure window from its own first failure.
func TestProcessorShelvingResetsFirstFailureOnRestart(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error { return errors.New("handler failed") }
	change := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}
	first := newProcessor(e.newModule(e.clock), h)
	if err := first.applyChecked(t.Context(), next); err == nil {
		t.Fatal("first processor failure returned nil error")
	}

	e.clock.Advance(20 * time.Minute)
	second := newProcessor(e.newModule(e.clock), h)
	if err := second.applyChecked(t.Context(), next); err == nil {
		t.Fatal("restarted processor first failure returned nil error")
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved after restart = %+v, want none", rows)
	}
	e.clock.Advance(10 * time.Minute)
	if err := second.applyChecked(t.Context(), next); err == nil {
		t.Fatalf("failure exactly ten minutes after restart returned nil")
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved exactly ten minutes after restart = %+v, want none", rows)
	}
	e.clock.Advance(time.Nanosecond)
	if err := second.applyChecked(t.Context(), next); err != nil {
		t.Fatalf("failure after ten minutes from restart returned %v, want nil", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 {
		t.Fatalf("shelved rows after restart window = %+v, want one row", rows)
	}
	restartedFirstFailedAt := base.Add(20 * time.Minute)
	shelvedAt := base.Add(30*time.Minute + time.Nanosecond)
	if !rows[0].FirstFailedAt.Equal(restartedFirstFailedAt) ||
		!rows[0].LastFailedAt.Equal(shelvedAt) {
		t.Fatalf("shelved times = %v, %v, want first %v and last %v",
			rows[0].FirstFailedAt, rows[0].LastFailedAt, restartedFirstFailedAt, shelvedAt)
	}
}

func waitProcessorEntry(t *testing.T, entered <-chan struct{}, what string) {
	t.Helper()
	timer := time.NewTimer(processorWaitLimit)
	defer timer.Stop()
	select {
	case <-entered:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestModuleShelvingStartupHourlyIdleAndStop checks a shelved change retries
// when the module starts without a change signal, does not retry again until the
// hourly deadline, keeps module Idle busy while a round runs and idle between
// rounds, and that Stop waits for the running retry and leaves no goroutines.
func TestModuleShelvingStartupHourlyIdleAndStop(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 7, At: base.Add(-time.Minute), Kind: ledger.ChangeItemUpdated})
	e.setPosition(t, streamLedger, 7)
	firstFailedAt := base.Add(-2 * time.Hour)
	lastFailedAt := base.Add(-90 * time.Minute)
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           7,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: firstFailedAt,
		LastFailedAt:  lastFailedAt,
	})

	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	enteredSecond := make(chan struct{})
	releaseSecond := make(chan struct{})
	var calls atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		switch calls.Add(1) {
		case 1:
			close(enteredFirst)
			<-releaseFirst
			return errors.New("first retry failed")
		case 2:
			close(enteredSecond)
			<-releaseSecond
			return nil
		default:
			return errors.New("unexpected retry")
		}
	}
	m := e.newModule(e.clock)
	p := newProcessor(m, h)
	m.background = []background{p}
	if !m.Idle() {
		t.Fatal("module is not idle before Start")
	}
	m.Start(t.Context())
	t.Cleanup(m.Stop)

	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 7 {
		t.Fatalf("startup retry handled %+v, want ledger change 7", call)
	}
	waitProcessorEntry(t, enteredFirst, "startup retry handler entry")
	if m.Idle() {
		t.Fatal("module Idle is true while the startup retry round is running")
	}
	close(releaseFirst)
	waitProcessorFor(t, "startup retry failure recorded", func() bool {
		rows := processorShelvedRows(t, e.db)
		return len(rows) == 1 && rows[0].Attempts == 2
	})
	waitProcessorFor(t, "module idle after startup retry", m.Idle)
	rows := processorShelvedRows(t, e.db)
	wantRow := ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           7,
		Attempts:      2,
		LastError:     "first retry failed",
		FirstFailedAt: firstFailedAt,
		LastFailedAt:  base,
	}
	if len(rows) != 1 || rows[0] != wantRow {
		t.Fatalf("shelved rows = %+v, want %+v", rows, wantRow)
	}
	if got := len(h.recorded()); got != 1 {
		t.Fatalf("handler calls = %d, want 1", got)
	}
	if got := e.clock.WaitersAt(base.Add(time.Hour)); got != 1 {
		t.Fatalf("hourly retry timers = %d, want 1", got)
	}

	e.clock.Advance(time.Hour - time.Millisecond)
	waitProcessorFor(t, "module idle before hourly retry deadline", m.Idle)
	if got := len(h.recorded()); got != 1 {
		t.Fatalf("handler calls within the hour = %d, want 1", got)
	}
	requireNoProcessorCall(t, h)

	e.clock.Advance(time.Millisecond)
	if call := nextProcessorCall(t, h); call.stream != streamLedger || call.seq != 7 {
		t.Fatalf("hourly retry handled %+v, want ledger change 7", call)
	}
	waitProcessorEntry(t, enteredSecond, "hourly retry handler entry")
	if m.Idle() {
		t.Fatal("module Idle is true while the hourly retry round is running")
	}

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
		t.Fatal("Stop returned while a shelved retry was still running")
	default:
	}
	close(releaseSecond)
	<-stopDone

	if !m.Idle() {
		t.Fatal("module is not idle after Stop")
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
}

// TestShelvedRetrySuccessDeletesRowsInOrder checks shelved rows with the same
// first failure time retry in source and sequence order, each success deletes
// its row, and positions stay unchanged.
func TestShelvedRetrySuccessDeletesRowsInOrder(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.ext.putChange(external.Change{Seq: 2, ProjectID: 1, At: base.Add(-2 * time.Minute), Kind: external.ChangeTargetMoved})
	e.led.putChange(ledger.Change{Seq: 3, At: base.Add(-3 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 9, At: base.Add(-time.Minute), Kind: ledger.ChangeItemUpdated})
	e.setPosition(t, streamExternal, 2)
	e.setPosition(t, streamLedger, 9)
	first := base.Add(-time.Hour)
	seed := []ShelvedChange{
		{Project: 2, Source: streamLedger, Seq: 9, Attempts: 1, LastError: "old nine", FirstFailedAt: first, LastFailedAt: first},
		{Project: 1, Source: streamLedger, Seq: 3, Attempts: 1, LastError: "old three", FirstFailedAt: first, LastFailedAt: first},
		{Project: 1, Source: streamExternal, Seq: 2, Attempts: 1, LastError: "old two", FirstFailedAt: first, LastFailedAt: first},
	}
	for _, row := range seed {
		seedProcessorShelved(t, e.db, row)
	}

	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "all shelved rows retried", func() bool {
		return len(h.recorded()) == 3 && len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
	})
	got := h.recorded()
	wantCalls := []processorCall{
		{stream: streamLedger, seq: 3, at: base.Add(-3 * time.Minute)},
		{stream: streamLedger, seq: 9, at: base.Add(-time.Minute)},
		{stream: streamExternal, seq: 2, at: base.Add(-2 * time.Minute)},
	}
	if !slices.Equal(got, wantCalls) {
		t.Fatalf("retried changes = %+v, want %+v", got, wantCalls)
	}
	e.requirePosition(t, streamExternal, 2)
	e.requirePosition(t, streamLedger, 9)
	if notices := processorNotices(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications = %+v, want none", notices)
	}
}

// TestShelvedRetryOrdersByFirstFailureAcrossSources checks retries are ordered
// by first failure time across sources before source and sequence break ties.
func TestShelvedRetryOrdersByFirstFailureAcrossSources(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base.Add(-4 * time.Minute), Kind: external.ChangeTargetMoved})
	e.ext.putChange(external.Change{Seq: 2, ProjectID: 1, At: base.Add(-3 * time.Minute), Kind: external.ChangeTargetMoved})
	e.led.putChange(ledger.Change{Seq: 1, At: base.Add(-2 * time.Minute), Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(-time.Minute), Kind: ledger.ChangeItemUpdated})
	e.setPosition(t, streamExternal, 2)
	e.setPosition(t, streamLedger, 2)
	first := base.Add(-time.Hour)
	last := first.Add(4 * time.Minute)
	seed := []ShelvedChange{
		{Project: 1, Source: streamExternal, Seq: 1, Attempts: 1, LastError: "old one", FirstFailedAt: first.Add(2 * time.Minute), LastFailedAt: last},
		{Project: 1, Source: streamLedger, Seq: 1, Attempts: 1, LastError: "old one", FirstFailedAt: first, LastFailedAt: last},
		{Project: 1, Source: streamExternal, Seq: 2, Attempts: 1, LastError: "old two", FirstFailedAt: first.Add(time.Minute), LastFailedAt: last},
		{Project: 1, Source: streamLedger, Seq: 2, Attempts: 1, LastError: "old two", FirstFailedAt: first.Add(3 * time.Minute), LastFailedAt: last},
	}
	for _, row := range seed {
		seedProcessorShelved(t, e.db, row)
	}

	h := newTestHandler()
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "all shelved rows retried in first failure order", func() bool {
		return len(h.recorded()) == 4 && len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
	})
	got := h.recorded()
	wantCalls := []processorCall{
		{stream: streamLedger, seq: 1, at: base.Add(-2 * time.Minute)},
		{stream: streamExternal, seq: 2, at: base.Add(-3 * time.Minute)},
		{stream: streamExternal, seq: 1, at: base.Add(-4 * time.Minute)},
		{stream: streamLedger, seq: 2, at: base.Add(-time.Minute)},
	}
	if !slices.Equal(got, wantCalls) {
		t.Fatalf("retried changes = %+v, want %+v", got, wantCalls)
	}
	e.requirePosition(t, streamExternal, 2)
	e.requirePosition(t, streamLedger, 2)
}

// TestShelvedRetrySuccessSavesNotification checks a successful retry uses the
// normal handler to save a notification and delete the shelved row together.
func TestShelvedRetrySuccessSavesNotification(t *testing.T) {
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
		ID: 301, Item: item.ID, At: base.Add(-time.Hour), Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 7, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: base.Add(-time.Hour),
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(change)
	e.setPosition(t, streamLedger, 7)
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           7,
		Attempts:      2,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-2 * time.Hour),
		LastFailedAt:  base.Add(-time.Hour),
	})

	m := e.newModule(e.clock)
	e.start(m, newHandler(m))
	waitProcessorFor(t, "retry notification saved and row deleted", func() bool {
		return len(processorNotices(t, e.db)) == 1 && len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
	})
	notices := processorNotices(t, e.db)
	want := []processorNotice{{Number: 1, Event: recipients.EventUnitLanded}}
	if !slices.Equal(notices, want) {
		t.Fatalf("notifications = %+v, want %+v", notices, want)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{40}) {
		t.Fatalf("recipients of 1 = %v, want [40]", got)
	}
	var at time.Time
	if err := e.db.Raw("SELECT at FROM notifications WHERE number = 1").Scan(&at).Error; err != nil {
		t.Fatalf("read notification at: %v", err)
	}
	if !at.Equal(change.At) {
		t.Fatalf("notification at = %v, want original change time %v", at, change.At)
	}
	e.requirePosition(t, streamLedger, 7)
}

type publishThenFailHandler struct {
	m          *module
	err        error
	panicValue any
}

func (h *publishThenFailHandler) ledgerChange(tx *gorm.DB, c ledger.Change) error {
	if _, err := h.m.Publish(tx, Notice{
		Event:      recipients.EventAnomaly,
		Text:       "rolled back",
		Data:       []byte(`{"anomalies":[1]}`),
		Recipients: []session.SessionID{1},
		At:         c.At,
	}); err != nil {
		return err
	}
	if h.panicValue != nil {
		panic(h.panicValue)
	}
	return h.err
}

func (h *publishThenFailHandler) externalChange(*gorm.DB, external.Change) error {
	return nil
}

func (h *publishThenFailHandler) trainChange(*gorm.DB, train.SourceEvent) error {
	return nil
}

// TestShelvedRetryFailureAndPanic checks a failed or panicking retry rolls back
// its transaction, then increments attempts and updates the error and last
// failure time in a separate transaction while keeping first_failed_at.
func TestShelvedRetryFailureAndPanic(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		panicValue any
		wantError  string
	}{
		{name: "error", err: errors.New("retry failed"), wantError: "retry failed"},
		{name: "panic", panicValue: "retry panicked", wantError: "retry panicked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			base := e.base
			e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
			e.setPosition(t, streamLedger, 1)
			firstFailedAt := base.Add(-time.Hour)
			lastFailedAt := base.Add(-30 * time.Minute)
			seedProcessorShelved(t, e.db, ShelvedChange{
				Project:       0,
				Source:        streamLedger,
				Seq:           1,
				Attempts:      1,
				LastError:     "old failure",
				FirstFailedAt: firstFailedAt,
				LastFailedAt:  lastFailedAt,
			})
			m := e.newModule(e.clock)
			logs := &lockedBuffer{}
			m.logger = slog.New(slog.NewTextHandler(logs, nil))
			h := &publishThenFailHandler{m: m, err: tc.err, panicValue: tc.panicValue}
			e.start(m, h)

			waitProcessorFor(t, "failed retry recorded", func() bool {
				rows := processorShelvedRows(t, e.db)
				return len(rows) == 1 && rows[0].Attempts == 2 && m.Idle()
			})
			rows := processorShelvedRows(t, e.db)
			want := ShelvedChange{
				Project:       0,
				Source:        streamLedger,
				Seq:           1,
				Attempts:      2,
				LastError:     tc.wantError,
				FirstFailedAt: firstFailedAt,
				LastFailedAt:  base,
			}
			if rows[0] != want {
				t.Fatalf("shelved row = %+v, want %+v", rows[0], want)
			}
			if notices := processorNotices(t, e.db); len(notices) != 0 {
				t.Fatalf("notifications after failed retry = %+v, want none", notices)
			}
			requireNoShelvedOrRestoredLogs(t, logs.String())
			e.requirePosition(t, streamLedger, 1)
		})
	}
}

// TestShelvedRetryFailureDoesNotBlockOtherRows checks one shelved row failing
// does not prevent later shelved rows from being retried.
func TestShelvedRetryFailureDoesNotBlockOtherRows(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.led.putChange(ledger.Change{Seq: 2, At: base.Add(time.Minute), Kind: ledger.ChangeItemUpdated})
	e.setPosition(t, streamLedger, 2)
	firstFailedAt := base.Add(-time.Hour)
	for _, seq := range []int64{1, 2} {
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project:       1,
			Source:        streamLedger,
			Seq:           seq,
			Attempts:      1,
			LastError:     "old failure",
			FirstFailedAt: firstFailedAt,
			LastFailedAt:  firstFailedAt,
		})
	}
	h := newTestHandler()
	h.ledgerFn = func(c ledger.Change) error {
		if c.Seq == 1 {
			return errors.New("first row failed")
		}
		return nil
	}
	m := e.newModule(e.clock)
	e.start(m, h)
	waitProcessorFor(t, "second row retried after first failed", func() bool {
		rows := processorShelvedRows(t, e.db)
		return len(h.recorded()) == 2 && len(rows) == 1 && rows[0].Seq == 1 && rows[0].Attempts == 2 && m.Idle()
	})
	rows := processorShelvedRows(t, e.db)
	if rows[0].LastError != "first row failed" {
		t.Fatalf("first row last error = %q, want first row failed", rows[0].LastError)
	}
	if got := h.recordedKeys(); !slices.Equal(got, []changeKey{
		{stream: streamLedger, seq: 1},
		{stream: streamLedger, seq: 2},
	}) {
		t.Fatalf("handler calls = %v, want ledger 1 then ledger 2", got)
	}
}

// TestShelvedRetryDropsAfterSevenDays checks rows failing for less than seven
// days stay shelved, while rows failing at or over seven days are deleted in a
// transaction with one error log naming source, sequence, project and error.
func TestShelvedRetryDropsAfterSevenDays(t *testing.T) {
	t.Parallel()
	const sevenDays = 7 * 24 * time.Hour
	cases := []struct {
		name         string
		age          time.Duration
		wantDropped  bool
		wantAttempts int
	}{
		{name: "under seven days", age: sevenDays - time.Nanosecond, wantAttempts: 2},
		{name: "exactly seven days", age: sevenDays, wantDropped: true},
		{name: "over seven days", age: sevenDays + time.Hour, wantDropped: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			base := e.base
			e.led.putChange(ledger.Change{Seq: 4, At: base, Kind: ledger.ChangeItemUpdated})
			e.setPosition(t, streamLedger, 4)
			firstFailedAt := base.Add(-tc.age)
			lastFailedAt := base.Add(-time.Hour)
			seedProcessorShelved(t, e.db, ShelvedChange{
				Project:       3,
				Source:        streamLedger,
				Seq:           4,
				Attempts:      1,
				LastError:     "old failure",
				FirstFailedAt: firstFailedAt,
				LastFailedAt:  lastFailedAt,
			})
			h := newTestHandler()
			h.ledgerFn = func(ledger.Change) error { return errors.New("still failing") }
			m := e.newModule(e.clock)
			logs := &lockedBuffer{}
			m.logger = slog.New(slog.NewTextHandler(logs, nil))
			e.start(m, h)

			if tc.wantDropped {
				waitProcessorFor(t, "expired shelved row dropped", func() bool {
					return len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
				})
				if notices := processorNotices(t, e.db); len(notices) != 0 {
					t.Fatalf("notifications after drop = %+v, want none", notices)
				}
				logged := logs.String()
				for _, want := range []string{"stream=ledger", "seq=4", "project=3", "still failing"} {
					if !strings.Contains(logged, want) {
						t.Fatalf("drop log = %q, want it to contain %q", logged, want)
					}
				}
				if got := strings.Count(logged, "dropped shelved change"); got != 1 {
					t.Fatalf("drop log entries = %d, want 1: %q", got, logged)
				}
				requireNoShelvedOrRestoredLogs(t, logged)
			} else {
				waitProcessorFor(t, "unexpired row kept and updated", func() bool {
					rows := processorShelvedRows(t, e.db)
					return len(rows) == 1 && rows[0].Attempts == tc.wantAttempts && m.Idle()
				})
				rows := processorShelvedRows(t, e.db)
				want := ShelvedChange{
					Project:       3,
					Source:        streamLedger,
					Seq:           4,
					Attempts:      tc.wantAttempts,
					LastError:     "still failing",
					FirstFailedAt: firstFailedAt,
					LastFailedAt:  base,
				}
				if rows[0] != want {
					t.Fatalf("shelved row = %+v, want %+v", rows[0], want)
				}
				logged := logs.String()
				if strings.Contains(logged, "dropped shelved change") {
					t.Fatalf("unexpected drop log before seven days: %q", logged)
				}
				requireNoShelvedOrRestoredLogs(t, logged)
			}
			e.requirePosition(t, streamLedger, 4)
			if got := len(h.recorded()); got != 1 {
				t.Fatalf("handler calls = %d, want 1", got)
			}
		})
	}
}

// TestShelvedRetryUnregisteredSource checks rows from a stream without a
// registered source are not retried and stay unchanged until seven days, then
// are dropped with a log, and that registering a source later enables retries.
func TestShelvedRetryUnregisteredSource(t *testing.T) {
	t.Parallel()
	t.Run("stays unchanged before seven days", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		firstFailedAt := base.Add(-7*24*time.Hour + time.Hour)
		lastFailedAt := base.Add(-30 * time.Minute)
		row := ShelvedChange{
			Project:       1,
			Source:        "train",
			Seq:           4,
			Attempts:      3,
			LastError:     "train error",
			FirstFailedAt: firstFailedAt,
			LastFailedAt:  lastFailedAt,
		}
		seedProcessorShelved(t, e.db, row)
		h := newTestHandler()
		m := e.newModule(e.clock)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		waitProcessorFor(t, "module idle with unregistered shelved row", m.Idle)
		requireNoProcessorCall(t, h)
		rows := processorShelvedRows(t, e.db)
		if len(rows) != 1 || rows[0] != row {
			t.Fatalf("shelved rows = %+v, want unchanged %+v", rows, row)
		}
		if logged := logs.String(); logged != "" {
			t.Fatalf("logs before expiry = %q, want none", logged)
		}
	})

	t.Run("dropped at seven days", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project:       1,
			Source:        "train",
			Seq:           4,
			Attempts:      3,
			LastError:     "train gave up",
			FirstFailedAt: base.Add(-7 * 24 * time.Hour),
			LastFailedAt:  base.Add(-time.Hour),
		})
		h := newTestHandler()
		m := e.newModule(e.clock)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		waitProcessorFor(t, "expired unregistered row dropped", func() bool {
			return len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
		})
		requireNoProcessorCall(t, h)
		logged := logs.String()
		for _, want := range []string{"stream=train", "seq=4", "project=1", "train gave up"} {
			if !strings.Contains(logged, want) {
				t.Fatalf("drop log = %q, want it to contain %q", logged, want)
			}
		}
		if got := strings.Count(logged, "dropped shelved change"); got != 1 {
			t.Fatalf("drop log entries = %d, want 1: %q", got, logged)
		}
		requireNoShelvedOrRestoredLogs(t, logged)
		if notices := processorNotices(t, e.db); len(notices) != 0 {
			t.Fatalf("notifications after drop = %+v, want none", notices)
		}
	})

	t.Run("registered test source retries", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		at := base.Add(-time.Minute)
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project:       1,
			Source:        "train",
			Seq:           4,
			Attempts:      1,
			LastError:     "old failure",
			FirstFailedAt: base.Add(-time.Hour),
			LastFailedAt:  base.Add(-30 * time.Minute),
		})
		source := &fakeShelvedSource{changes: map[int64]nextChange{
			4: {
				key: changeKey{stream: "train", seq: 4},
				at:  at,
				train: train.SourceEvent{
					ID: 4, Project: 1, Target: "main", Type: "target_paused", At: at,
				},
			},
		}}
		h := newTestHandler()
		m := e.newModule(e.clock)
		p := newProcessor(m, h)
		p.registerShelvedSource("train", source)
		m.background = []background{p}
		m.Start(t.Context())
		t.Cleanup(m.Stop)
		waitProcessorFor(t, "registered source row retried and deleted", func() bool {
			return len(h.recorded()) == 1 && len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
		})
		if got := source.queriesSnapshot(); !slices.Equal(got, []int64{4}) {
			t.Fatalf("source queries = %v, want [4]", got)
		}
		if got := h.recorded(); len(got) != 1 || got[0].seq != 4 || !got[0].at.Equal(at) {
			t.Fatalf("handler calls = %+v, want one call for seq 4 at %v", got, at)
		}
	})
}

type fakeShelvedSource struct {
	mu      sync.Mutex
	changes map[int64]nextChange
	queries []int64
}

func (s *fakeShelvedSource) resolveChange(_ *gorm.DB, seq int64) (nextChange, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, seq)
	next, ok := s.changes[seq]
	return next, ok, nil
}

func (s *fakeShelvedSource) queriesSnapshot() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.queries...)
}

// TestShelvedRetryMissingChange checks a missing or mismatched source change is
// recorded as a failed retry and never replaced by an adjacent sequence.
func TestShelvedRetryMissingChange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stream string
		seq    int64
		setup  func(*processorEnv, time.Time)
	}{
		{
			name:   "missing ledger change",
			stream: streamLedger,
			seq:    5,
			setup:  func(*processorEnv, time.Time) {},
		},
		{
			name:   "adjacent ledger change",
			stream: streamLedger,
			seq:    5,
			setup: func(e *processorEnv, base time.Time) {
				e.led.putChange(ledger.Change{Seq: 6, At: base, Kind: ledger.ChangeItemUpdated})
				e.setPosition(e.t, streamLedger, 6)
			},
		},
		{
			name:   "adjacent external change",
			stream: streamExternal,
			seq:    3,
			setup: func(e *processorEnv, base time.Time) {
				e.ext.putChange(external.Change{Seq: 4, ProjectID: 1, At: base, Kind: external.ChangeTargetMoved})
				e.setPosition(e.t, streamExternal, 4)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			base := e.base
			e.setPosition(t, tc.stream, tc.seq)
			tc.setup(e, base)
			firstFailedAt := base.Add(-time.Hour)
			lastFailedAt := base.Add(-30 * time.Minute)
			seedProcessorShelved(t, e.db, ShelvedChange{
				Project:       2,
				Source:        tc.stream,
				Seq:           tc.seq,
				Attempts:      1,
				LastError:     "old failure",
				FirstFailedAt: firstFailedAt,
				LastFailedAt:  lastFailedAt,
			})
			h := newTestHandler()
			m := e.newModule(e.clock)
			e.start(m, h)
			waitProcessorFor(t, "missing source change recorded", func() bool {
				rows := processorShelvedRows(t, e.db)
				return len(rows) == 1 && rows[0].Attempts == 2 && m.Idle()
			})
			requireNoProcessorCall(t, h)
			rows := processorShelvedRows(t, e.db)
			wantPrefix := fmt.Sprintf("%s change %d", tc.stream, tc.seq)
			if !strings.Contains(rows[0].LastError, wantPrefix) {
				t.Fatalf("last error = %q, want it to contain %q", rows[0].LastError, wantPrefix)
			}
			if !rows[0].FirstFailedAt.Equal(firstFailedAt) || !rows[0].LastFailedAt.Equal(base) {
				t.Fatalf("shelved times = %v, %v, want first %v and last %v",
					rows[0].FirstFailedAt, rows[0].LastFailedAt, firstFailedAt, base)
			}
			if notices := processorNotices(t, e.db); len(notices) != 0 {
				t.Fatalf("notifications = %+v, want none", notices)
			}
		})
	}
}

// TestProcessorIdleWithUnregisteredShelvedRow checks a future hourly retry
// deadline leaves the module idle while an unregistered shelved row waits for
// its seven-day expiry.
func TestProcessorIdleWithUnregisteredShelvedRow(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       1,
		Source:        "train",
		Seq:           4,
		Attempts:      1,
		LastError:     "train error",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-time.Hour),
	})
	m := e.newModule(e.clock)
	p := newProcessor(m, newTestHandler())
	m.background = []background{p}
	if !m.Idle() {
		t.Fatal("module Idle is false before Start")
	}
	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitProcessorFor(t, "module idle after startup retry round", m.Idle)
	if !m.Idle() {
		t.Fatal("module Idle is false while only a future hourly retry remains")
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Source != "train" || rows[0].Attempts != 1 {
		t.Fatalf("unregistered shelved row = %+v, want it unchanged", rows)
	}
}

type retryNoticeRow struct {
	Number    int64     `gorm:"column:number"`
	Event     string    `gorm:"column:event"`
	Data      string    `gorm:"column:data"`
	At        time.Time `gorm:"column:at"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func processorRetryNotices(t *testing.T, db *gorm.DB) []retryNoticeRow {
	t.Helper()
	var rows []retryNoticeRow
	if err := db.Raw(
		"SELECT number, event, data, at, created_at FROM notifications ORDER BY number",
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

func storedNotificationData(t *testing.T, raw string) storedData {
	t.Helper()
	var data storedData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("decode stored data %q: %v", raw, err)
	}
	return data
}

func observePublished(t *testing.T, fn func()) {
	t.Helper()
	original := publishedHook
	publishedHook = fn
	t.Cleanup(func() { publishedHook = original })
}

// TestProcessorRetryMarksDelayedAndPublishes checks a successful retry stores
// delayed metadata on every notification it produces, and calls Published only
// after the transaction commits, once for the retry.
func TestProcessorRetryMarksDelayedAndPublishes(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	eventAt := base.Add(-time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Parent: 0, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 60, Assignee: 50, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 301, Item: item.ID, At: eventAt, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 7, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: eventAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(change)
	e.setPosition(t, streamLedger, 7)
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           7,
		Attempts:      2,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-2 * time.Hour),
		LastFailedAt:  base.Add(-time.Hour),
	})

	var hookCalls int
	var hookedNotices, hookedDelayed, hookedShelved int
	var hookErr error
	observePublished(t, func() {
		hookCalls++
		if err := e.db.Raw("SELECT count(*) FROM notifications").Scan(&hookedNotices).Error; err != nil {
			hookErr = err
			return
		}
		if err := e.db.Raw(`SELECT count(*) FROM notifications WHERE data LIKE '%"delayed":true%'`).Scan(&hookedDelayed).Error; err != nil {
			hookErr = err
			return
		}
		if err := e.db.Raw("SELECT count(*) FROM notify_shelved").Scan(&hookedShelved).Error; err != nil {
			hookErr = err
		}
	})

	m := e.newModule(e.clock)
	p := newProcessor(m, newHandler(m))
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	if hookCalls != 1 {
		t.Fatalf("Published calls = %d, want 1", hookCalls)
	}
	if hookErr != nil {
		t.Fatalf("Published observed database error: %v", hookErr)
	}
	if hookedNotices != 2 || hookedDelayed != 2 || hookedShelved != 0 {
		t.Fatalf("Published observed notices=%d delayed=%d shelved=%d, want 2, 2, 0 after commit",
			hookedNotices, hookedDelayed, hookedShelved)
	}
	notices := processorRetryNotices(t, e.db)
	if len(notices) != 2 {
		t.Fatalf("notifications = %+v, want 2", notices)
	}
	wantEvents := []string{recipients.EventUnitLanded, recipients.EventUnitEnded}
	for i, row := range notices {
		if row.Number != int64(i+1) || row.Event != wantEvents[i] {
			t.Errorf("notification %d = %+v, want number %d event %s", i, row, i+1, wantEvents[i])
		}
		if data := storedNotificationData(t, row.Data); !data.Delayed {
			t.Errorf("notification %d data = %s, want delayed true", row.Number, row.Data)
		}
		if !row.At.Equal(eventAt) {
			t.Errorf("notification %d at = %v, want original event time %v", row.Number, row.At, eventAt)
		}
		if !row.CreatedAt.Equal(e.clock.Now().UTC()) {
			t.Errorf("notification %d created_at = %v, want %v", row.Number, row.CreatedAt, e.clock.Now().UTC())
		}
	}
	if got := processorRecipients(t, e.db, notices[0].Number); !slices.Equal(got, []session.SessionID{50}) {
		t.Errorf("recipients of first notice = %v, want [50]", got)
	}
	if got := processorRecipients(t, e.db, notices[1].Number); !slices.Equal(got, []session.SessionID{60}) {
		t.Errorf("recipients of second notice = %v, want [60]", got)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after retry = %+v, want none", rows)
	}
	e.requirePosition(t, streamLedger, 7)
}

// TestProcessorRetryRecomputesCurrentState checks a retry computes recipients
// and text from the current item state and leaves older notifications intact.
func TestProcessorRetryRecomputesCurrentState(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	eventAt := base.Add(-2 * time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Old title", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 301, Item: item.ID, At: eventAt, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: eventAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(change)
	m := e.newModule(e.clock)
	if err := dbtx.Write(t.Context(), e.db, func(tx *gorm.DB) error {
		_, err := m.Publish(tx, Notice{
			Project:    2,
			Item:       item.ID,
			Event:      recipients.EventUnitLanded,
			Text:       "old snapshot",
			Recipients: []session.SessionID{40},
			At:         base.Add(-3 * time.Hour),
		})
		return err
	}); err != nil {
		t.Fatalf("seed old notification: %v", err)
	}

	updated := item
	updated.Title = "New title"
	updated.Assignee = 50
	updated.Owner = 60
	e.led.putItem(updated)
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           1,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	})
	p := newProcessor(m, newHandler(m))
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	notices := processorRetryNotices(t, e.db)
	if len(notices) != 2 {
		t.Fatalf("notifications = %+v, want 2", notices)
	}
	oldData := `{"project":"example/app","item":{"kind":"unit","title":"Old title","issue":"example/app#41","status":"Landed"}}`
	if notices[0].Number != 1 || notices[0].Data != oldData || notices[0].Event != recipients.EventUnitLanded {
		t.Errorf("old notification = %+v, want unchanged number 1 with data %s", notices[0], oldData)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{40}) {
		t.Errorf("old notification recipients = %v, want [40]", got)
	}
	var oldText string
	if err := e.db.Raw("SELECT text FROM notifications WHERE number = 1").Scan(&oldText).Error; err != nil {
		t.Fatalf("read old text: %v", err)
	}
	if oldText != "old snapshot" {
		t.Errorf("old notification text = %q, want old snapshot", oldText)
	}

	newData := `{"project":"example/app","item":{"kind":"unit","title":"New title","issue":"example/app#41","status":"Landed"},"delayed":true}`
	if notices[1].Number != 2 || notices[1].Data != newData || notices[1].Event != recipients.EventUnitLanded {
		t.Errorf("retried notification = %+v, want number 2 with data %s", notices[1], newData)
	}
	if got := processorRecipients(t, e.db, 2); !slices.Equal(got, []session.SessionID{50}) {
		t.Errorf("retried notification recipients = %v, want [50]", got)
	}
	var newText string
	if err := e.db.Raw("SELECT text FROM notifications WHERE number = 2").Scan(&newText).Error; err != nil {
		t.Fatalf("read new text: %v", err)
	}
	wantText := "Unit 12 (example/app#41 New title) landed\nCommit a1b2c3d"
	if newText != wantText {
		t.Errorf("retried notification text = %q, want %q", newText, wantText)
	}
	if !notices[1].At.Equal(eventAt) {
		t.Errorf("retried notification at = %v, want original event time %v", notices[1].At, eventAt)
	}
	if !notices[1].CreatedAt.Equal(e.clock.Now().UTC()) {
		t.Errorf("retried notification created_at = %v, want %v", notices[1].CreatedAt, e.clock.Now().UTC())
	}
}

// TestProcessorRetryNumberAfterLaterNotifications_REQNotice058 checks a
// shelved change retried after later changes gets a number greater than the
// notifications saved after it was shelved.
func TestProcessorRetryNumberAfterLaterNotifications_REQNotice058(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	earlyAt := base.Add(-2 * time.Hour)
	lateAt := base.Add(-time.Hour)
	early := ledger.Item{
		ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Early unit", Issue: 41, Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	late := ledger.Item{
		ID: 13, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Later unit", Issue: 42, Owner: 31, Assignee: 41, Status: ledger.EventLanded,
	}
	e.led.putItem(early)
	e.led.putItem(late)
	e.led.putEvents(early.ID, ledger.EventRecord{
		ID: 301, Item: early.ID, At: earlyAt, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	e.led.putEvents(late.ID, ledger.EventRecord{
		ID: 302, Item: late.ID, At: lateAt, Event: ledger.EventLanded,
		Commit: "b1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	earlyChange := ledger.Change{
		Seq: 1, Project: 2, Item: early.ID, Kind: ledger.ChangeEvent, Ref: 301, At: earlyAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	lateChange := ledger.Change{
		Seq: 2, Project: 2, Item: late.ID, Kind: ledger.ChangeEvent, Ref: 302, At: lateAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(earlyChange)
	e.led.putChange(lateChange)
	m := e.newModule(e.clock)
	p := newProcessor(m, newHandler(m))
	if err := p.apply(t.Context(), nextChange{
		key:    changeKey{stream: streamLedger, seq: lateChange.Seq},
		at:     lateChange.At,
		ledger: lateChange,
	}); err != nil {
		t.Fatalf("process later change: %v", err)
	}
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           1,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	})
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	notices := processorRetryNotices(t, e.db)
	if len(notices) != 2 {
		t.Fatalf("notifications = %+v, want 2", notices)
	}
	if notices[0].Number != 1 || notices[1].Number != 2 || notices[1].Number <= notices[0].Number {
		t.Fatalf("notification numbers = %d, %d, want later change 1 then retried change 2",
			notices[0].Number, notices[1].Number)
	}
	if notices[0].Event != recipients.EventUnitLanded || storedNotificationData(t, notices[0].Data).Delayed {
		t.Errorf("later change notification = %+v, want non-delayed unit-landed", notices[0])
	}
	if !notices[0].At.Equal(lateAt) {
		t.Errorf("later change notification at = %v, want %v", notices[0].At, lateAt)
	}
	if notices[1].Event != recipients.EventUnitLanded || !storedNotificationData(t, notices[1].Data).Delayed {
		t.Errorf("retried notification = %+v, want delayed unit-landed", notices[1])
	}
	if !notices[1].At.Equal(earlyAt) {
		t.Errorf("retried notification at = %v, want %v", notices[1].At, earlyAt)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{41}) {
		t.Errorf("later change recipients = %v, want [41]", got)
	}
	if got := processorRecipients(t, e.db, 2); !slices.Equal(got, []session.SessionID{40}) {
		t.Errorf("retried change recipients = %v, want [40]", got)
	}
	e.requirePosition(t, streamLedger, 2)
}

// TestProcessorRetryWriteFaultRollsBack checks failing any notification,
// recipient or shelved-row write rolls back the whole retry, keeps the shelved
// row, and only publishes the signal after the successful commit.
func TestProcessorRetryWriteFaultRollsBack(t *testing.T) {
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-retry-fault",
		Resources: []any{fault.Plugin()},
	}
	e := newProcessorEnv(t, faultModule)
	base := e.base
	eventAt := base.Add(-time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Parent: 0, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 60, Assignee: 50, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 301, Item: item.ID, At: eventAt, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 7, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: eventAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	e.led.putChange(change)
	row := ShelvedChange{
		Project:       2,
		Source:        streamLedger,
		Seq:           7,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	}
	seedProcessorShelved(t, e.db, row)

	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, newHandler(m))
	source := p.sources[streamLedger]
	var hookCalls int
	observePublished(t, func() { hookCalls++ })
	dbtest.FailEachWrite(t, e.db, fault, func() error {
		return p.retryApplyShelved(t.Context(), row, source)
	})
	requireNoShelvedOrRestoredLogs(t, logs.String())
	if hookCalls != 1 {
		t.Fatalf("Published calls across write faults = %d, want 1 (only final commit)", hookCalls)
	}
	notices := processorRetryNotices(t, e.db)
	if len(notices) != 2 {
		t.Fatalf("notifications = %+v, want 2", notices)
	}
	for _, notice := range notices {
		if !storedNotificationData(t, notice.Data).Delayed {
			t.Errorf("notification %d data = %s, want delayed true", notice.Number, notice.Data)
		}
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
	}
}

type delayedThenFailHandler struct {
	m   *module
	err error
}

func (h *delayedThenFailHandler) ledgerChange(tx *gorm.DB, c ledger.Change) error {
	if _, err := h.m.publishWithMetadata(tx, Notice{
		Event:      recipients.EventAnomaly,
		Text:       "rolled back",
		Data:       []byte(`{"anomalies":[1]}`),
		Recipients: []session.SessionID{1},
		At:         c.At,
	}, storedMetadata{Delayed: true}); err != nil {
		return err
	}
	return h.err
}

func (h *delayedThenFailHandler) externalChange(*gorm.DB, external.Change) error {
	return nil
}

func (h *delayedThenFailHandler) trainChange(*gorm.DB, train.SourceEvent) error {
	return nil
}

// TestProcessorRetryRollbackDoesNotPublish checks a retry transaction that
// wrote delayed notifications but then failed rolls back without publishing,
// leaving the shelved row updated by the failure path.
func TestProcessorRetryRollbackDoesNotPublish(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	row := ShelvedChange{
		Project:       0,
		Source:        streamLedger,
		Seq:           1,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	}
	seedProcessorShelved(t, e.db, row)
	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, &delayedThenFailHandler{m: m, err: errors.New("handler failed")})
	var hookCalls int
	observePublished(t, func() { hookCalls++ })
	if err := p.retryShelvedRow(t.Context(), row); err != nil {
		t.Fatalf("retryShelvedRow: %v", err)
	}
	if hookCalls != 0 {
		t.Fatalf("Published calls on rolled-back retry = %d, want 0", hookCalls)
	}
	if notices := processorRetryNotices(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after rolled-back retry = %+v, want none", notices)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Attempts != 2 || rows[0].LastError != "handler failed" {
		t.Fatalf("shelved rows after failed retry = %+v, want one attempts 2 handler failed", rows)
	}
	requireNoShelvedOrRestoredLogs(t, logs.String())
}

// TestProcessorRetryWithoutNotificationsDoesNotPublish checks a successful
// retry that saves no notification does not call Published.
func TestProcessorRetryWithoutNotificationsDoesNotPublish(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{
		Seq: 1, At: base, Kind: ledger.ChangeItemUpdated,
		Data: handleData(t, ledger.ItemUpdatedData{Fields: []string{"title"}}),
	})
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       0,
		Source:        streamLedger,
		Seq:           1,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	})
	m := e.newModule(e.clock)
	p := newProcessor(m, newHandler(m))
	var hookCalls int
	observePublished(t, func() { hookCalls++ })
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	if hookCalls != 0 {
		t.Fatalf("Published calls without notifications = %d, want 0", hookCalls)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after retry = %+v, want none", rows)
	}
	if notices := processorRetryNotices(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications = %+v, want none", notices)
	}
}

// TestProcessorShelvingLogsProjectZeroAndRestore checks shelving and restoring
// a project-zero change each log once with stream, sequence, and project.
func TestProcessorShelvingLogsProjectZeroAndRestore(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})

	var calls atomic.Int32
	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error {
		if calls.Add(1) <= 2 {
			return errors.New("handler failed")
		}
		return nil
	}
	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, h)
	change := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}

	if err := p.applyChecked(t.Context(), next); err == nil {
		t.Fatal("first failure returned nil error")
	}
	e.clock.Advance(10*time.Minute + time.Second)
	if err := p.applyChecked(t.Context(), next); err != nil {
		t.Fatalf("shelving call returned %v, want nil", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || !rows[0].FirstFailedAt.Equal(base) || !rows[0].LastFailedAt.Equal(e.clock.Now()) {
		t.Fatalf("shelved rows = %+v, want first %v and last %v", rows, base, e.clock.Now())
	}
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after restore = %+v, want none", rows)
	}

	var shelvedLogs, restoredLogs []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		switch {
		case strings.Contains(line, `msg="notify: shelved change"`):
			shelvedLogs = append(shelvedLogs, line)
		case strings.Contains(line, `msg="notify: restored shelved change"`):
			restoredLogs = append(restoredLogs, line)
		}
	}
	if len(shelvedLogs) != 1 {
		t.Fatalf("shelved logs = %q, want one", shelvedLogs)
	}
	for _, want := range []string{"stream=ledger", "seq=1", "project=0", "handler failed"} {
		if !strings.Contains(shelvedLogs[0], want) {
			t.Errorf("shelved log = %q, want it to contain %q", shelvedLogs[0], want)
		}
	}
	if len(restoredLogs) != 1 {
		t.Fatalf("restored logs = %q, want one", restoredLogs)
	}
	for _, want := range []string{"stream=ledger", "seq=1", "project=0"} {
		if !strings.Contains(restoredLogs[0], want) {
			t.Errorf("restored log = %q, want it to contain %q", restoredLogs[0], want)
		}
	}
	for _, forbidden := range []string{"address=", "body="} {
		if strings.Contains(logs.String(), forbidden) {
			t.Fatalf("shelving logs = %q, want no %q attribute", logs.String(), forbidden)
		}
	}
}

// TestProcessorClearOtherFailureResetsFailure checks selecting and processing
// another change clears the previous failure and its first failure time.
func TestProcessorClearOtherFailureResetsFailure(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	ledgerChange := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	e.led.putChange(ledgerChange)
	e.ext.putChange(external.Change{
		Seq: 1, ProjectID: 1, At: base.Add(-time.Minute), Kind: external.ChangeTargetMoved,
	})

	h := newTestHandler()
	h.ledgerFn = func(ledger.Change) error { return errors.New("ledger failed") }
	m := e.newModule(e.clock)
	p := newProcessor(m, h)
	ledgerNext := nextChange{
		key:    changeKey{stream: streamLedger, seq: ledgerChange.Seq},
		at:     ledgerChange.At,
		ledger: ledgerChange,
	}
	if err := p.applyChecked(t.Context(), ledgerNext); err == nil {
		t.Fatal("first ledger failure returned nil error")
	}
	p.mu.Lock()
	failed, firstFailedAt := p.failed, p.firstFailedAt
	p.mu.Unlock()
	if failed == nil || *failed != ledgerNext.key || !firstFailedAt.Equal(base) {
		t.Fatalf("failure state = %v, %v, want ledger 1 first failed %v", failed, firstFailedAt, base)
	}

	e.clock.Advance(5 * time.Minute)
	if err := p.run(t.Context()); err == nil {
		t.Fatal("second ledger failure returned nil error")
	}
	wantKeys := []changeKey{
		{stream: streamLedger, seq: 1},
		{stream: streamExternal, seq: 1},
		{stream: streamLedger, seq: 1},
	}
	if got := h.recordedKeys(); !slices.Equal(got, wantKeys) {
		t.Fatalf("handled changes = %v, want %v", got, wantKeys)
	}
	p.mu.Lock()
	failed, firstFailedAt = p.failed, p.firstFailedAt
	p.mu.Unlock()
	if failed == nil || *failed != ledgerNext.key || !firstFailedAt.Equal(e.clock.Now()) {
		t.Fatalf("failure state after other change = %v, %v, want ledger 1 first failed %v",
			failed, firstFailedAt, e.clock.Now())
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows = %+v, want none", rows)
	}
}

// TestProcessorPublishesAfterCommittedNotification checks a normal change that
// saves notifications calls Published once after the transaction commits and
// the hook sees the saved rows.
func TestProcessorPublishesAfterCommittedNotification(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	eventAt := base.Add(-time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Parent: 0, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 60, Assignee: 50, Status: ledger.EventLanded,
	}
	e.led.putItem(item)
	e.led.putEvents(item.ID, ledger.EventRecord{
		ID: 301, Item: item.ID, At: eventAt, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	e.led.putChange(ledger.Change{
		Seq: 7, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: eventAt,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	})

	var hookCalls int
	var hookedNotices, hookedRecipients int
	var hookErr error
	observePublished(t, func() {
		hookCalls++
		if err := e.db.Raw("SELECT count(*) FROM notifications").Scan(&hookedNotices).Error; err != nil {
			hookErr = err
			return
		}
		if err := e.db.Raw("SELECT count(*) FROM notification_recipients").Scan(&hookedRecipients).Error; err != nil {
			hookErr = err
		}
	})

	m := e.newModule(e.clock)
	p := newProcessor(m, newHandler(m))
	m.background = []background{p}
	t.Cleanup(m.Stop)
	m.Start(t.Context())
	waitProcessorFor(t, "change processed and idle", func() bool {
		return len(processorNotices(t, e.db)) == 2 && m.Idle()
	})
	if hookCalls != 1 {
		t.Fatalf("Published calls = %d, want 1", hookCalls)
	}
	if hookErr != nil {
		t.Fatalf("Published observed database error: %v", hookErr)
	}
	if hookedNotices != 2 || hookedRecipients != 2 {
		t.Fatalf("Published observed notices=%d recipients=%d, want 2, 2 after commit",
			hookedNotices, hookedRecipients)
	}
	e.requirePosition(t, streamLedger, 7)
}

// TestProcessorPublishesSkipsNoNotificationAndZeroRecipients checks changes
// that save nothing do not call Published.
func TestProcessorPublishesSkipsNoNotificationAndZeroRecipients(t *testing.T) {
	t.Run("no notification", func(t *testing.T) {
		e := newProcessorEnv(t)
		base := e.base
		e.led.putChange(ledger.Change{
			Seq: 1, At: base, Kind: ledger.ChangeItemUpdated,
			Data: handleData(t, ledger.ItemUpdatedData{Fields: []string{"title"}}),
		})
		var hookCalls int
		observePublished(t, func() { hookCalls++ })
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		m.background = []background{p}
		t.Cleanup(m.Stop)
		m.Start(t.Context())
		waitProcessorFor(t, "change processed and idle", func() bool {
			return e.positions(t)[streamLedger] == 1 && m.Idle()
		})
		if hookCalls != 0 {
			t.Fatalf("Published calls without notification = %d, want 0", hookCalls)
		}
		if notices := processorNotices(t, e.db); len(notices) != 0 {
			t.Fatalf("notifications = %+v, want none", notices)
		}
	})

	t.Run("zero recipients", func(t *testing.T) {
		e := newProcessorEnv(t)
		base := e.base
		eventAt := base.Add(-time.Hour)
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Parent: 0, Project: 2, Kind: ledger.KindUnit,
			Title: "No recipients", Status: ledger.EventLanded,
		}
		e.led.putItem(item)
		e.led.putEvents(item.ID, ledger.EventRecord{
			ID: 301, Item: item.ID, At: eventAt, Event: ledger.EventLanded,
			Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
		})
		e.led.putChange(ledger.Change{
			Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: eventAt,
			Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
		})
		var hookCalls int
		observePublished(t, func() { hookCalls++ })
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		m.background = []background{p}
		t.Cleanup(m.Stop)
		m.Start(t.Context())
		waitProcessorFor(t, "zero-recipient change processed and idle", func() bool {
			return e.positions(t)[streamLedger] == 1 && m.Idle()
		})
		if hookCalls != 0 {
			t.Fatalf("Published calls for zero recipients = %d, want 0", hookCalls)
		}
		if notices := processorNotices(t, e.db); len(notices) != 0 {
			t.Fatalf("notifications = %+v, want none", notices)
		}
	})
}

// TestProcessorPublishesSkipsRolledBackTransaction checks a transaction that
// saves a notification and then fails rolls back without calling Published.
func TestProcessorPublishesSkipsRolledBackTransaction(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	change := ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated}
	e.led.putChange(change)
	var hookCalls int
	observePublished(t, func() { hookCalls++ })
	m := e.newModule(e.clock)
	p := newProcessor(m, &publishThenFailHandler{m: m, err: errors.New("boom")})
	next := nextChange{
		key:    changeKey{stream: streamLedger, seq: change.Seq},
		at:     change.At,
		ledger: change,
	}
	if err := p.apply(t.Context(), next); err == nil {
		t.Fatal("apply succeeded, want failure")
	}
	if hookCalls != 0 {
		t.Fatalf("Published calls on rolled-back transaction = %d, want 0", hookCalls)
	}
	if notices := processorNotices(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications = %+v, want none", notices)
	}
}
