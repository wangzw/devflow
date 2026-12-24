package notify

import (
	"bytes"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

func (e *processorEnv) newTrainModule(fm *fakeTrainManager) *module {
	m := e.newModule(e.clock)
	m.train = fm
	return m
}

func trainProcessorEvent(id int64, at time.Time, eventType string) train.SourceEvent {
	return train.SourceEvent{
		ID:      id,
		Project: 2,
		Target:  "main",
		Type:    eventType,
		At:      at,
	}
}

// TestProcessorTrainEventsAdvancePositionInOrder checks train events are handled in ID order and advance the train position.
func TestProcessorTrainEventsAdvancePositionInOrder(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	fm := &fakeTrainManager{}
	fm.putEvent(trainProcessorEvent(1, base.Add(2*time.Minute), "run_started"))
	fm.putEvent(trainProcessorEvent(2, base.Add(time.Minute), "run_finished"))
	fm.putEvent(trainProcessorEvent(3, base.Add(3*time.Minute), "segment_passed"))
	fm.setBounds(1, 3)

	h := newTestHandler()
	m := e.newTrainModule(fm)
	e.start(m, h)
	waitProcessorFor(t, "all train events processed", func() bool {
		return len(h.recorded()) == 3 && m.Idle()
	})
	want := []processorCall{
		{stream: streamTrain, seq: 1, at: base.Add(2 * time.Minute)},
		{stream: streamTrain, seq: 2, at: base.Add(time.Minute)},
		{stream: streamTrain, seq: 3, at: base.Add(3 * time.Minute)},
	}
	if got := h.recorded(); !slices.Equal(got, want) {
		t.Fatalf("handled changes = %+v, want %+v", got, want)
	}
	e.requirePosition(t, streamTrain, 3)
	if got := fm.subscribeCount(); got != 1 {
		t.Fatalf("Subscribe calls = %d, want 1", got)
	}
}

// TestProcessorOrdersTrainWithLedgerAndExternal checks source selection orders changes by time with ledger, external then train ties.
func TestProcessorOrdersTrainWithLedgerAndExternal(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ledgerChange := func(at time.Time) []ledger.Change {
		return []ledger.Change{{Seq: 1, At: at, Kind: ledger.ChangeItemUpdated}}
	}
	externalChange := func(at time.Time) []external.Change {
		return []external.Change{{Seq: 1, ProjectID: 1, At: at, Kind: external.ChangeTargetMoved}}
	}
	trainEvent := func(at time.Time) []train.SourceEvent {
		return []train.SourceEvent{{ID: 1, Project: 1, Target: "main", Type: "run_started", At: at}}
	}

	cases := []struct {
		name     string
		ledger   []ledger.Change
		external []external.Change
		train    []train.SourceEvent
		want     changeKey
		wantOK   bool
	}{
		{
			name:     "ledger tie beats external and train",
			ledger:   ledgerChange(base),
			external: externalChange(base),
			train:    trainEvent(base),
			want:     changeKey{stream: streamLedger, seq: 1},
			wantOK:   true,
		},
		{
			name:     "external tie beats train",
			external: externalChange(base),
			train:    trainEvent(base),
			want:     changeKey{stream: streamExternal, seq: 1},
			wantOK:   true,
		},
		{
			name:   "ledger tie beats train",
			ledger: ledgerChange(base),
			train:  trainEvent(base),
			want:   changeKey{stream: streamLedger, seq: 1},
			wantOK: true,
		},
		{
			name:     "earlier external beats later ledger and train",
			ledger:   ledgerChange(base.Add(2 * time.Minute)),
			external: externalChange(base.Add(-time.Minute)),
			train:    trainEvent(base.Add(time.Minute)),
			want:     changeKey{stream: streamExternal, seq: 1},
			wantOK:   true,
		},
		{
			name:     "earlier train beats later ledger and external",
			ledger:   ledgerChange(base.Add(2 * time.Minute)),
			external: externalChange(base.Add(time.Minute)),
			train:    trainEvent(base.Add(-time.Minute)),
			want:     changeKey{stream: streamTrain, seq: 1},
			wantOK:   true,
		},
		{
			name:     "earlier ledger beats later external and train",
			ledger:   ledgerChange(base.Add(-time.Minute)),
			external: externalChange(base.Add(time.Minute)),
			train:    trainEvent(base.Add(2 * time.Minute)),
			want:     changeKey{stream: streamLedger, seq: 1},
			wantOK:   true,
		},
		{
			name:   "no candidates",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, ok := pickNext(tc.ledger, tc.external, tc.train)
			if ok != tc.wantOK {
				t.Fatalf("pickNext ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if next.key != tc.want {
				t.Fatalf("pickNext key = %v, want %v", next.key, tc.want)
			}
			if next.key.stream == streamTrain && next.train.ID != tc.want.seq {
				t.Fatalf("pickNext train event = %+v, want ID %d", next.train, tc.want.seq)
			}
		})
	}

	t.Run("processor processes mixed streams in time order", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		fm := &fakeTrainManager{}
		e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
		e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base, Kind: external.ChangeTargetMoved})
		fm.putEvent(trainProcessorEvent(1, base, "target_paused"))
		fm.setBounds(1, 1)

		h := newTestHandler()
		m := e.newTrainModule(fm)
		e.start(m, h)
		waitProcessorFor(t, "mixed changes processed", func() bool {
			return len(h.recorded()) == 3 && m.Idle()
		})
		want := []changeKey{
			{stream: streamLedger, seq: 1},
			{stream: streamExternal, seq: 1},
			{stream: streamTrain, seq: 1},
		}
		if got := h.recordedKeys(); !slices.Equal(got, want) {
			t.Fatalf("handled changes = %v, want %v", got, want)
		}
		e.requirePosition(t, streamLedger, 1)
		e.requirePosition(t, streamExternal, 1)
		e.requirePosition(t, streamTrain, 1)
	})
}

// TestProcessorTrainSignalWakes checks a train subscription signal immediately processes a pending event without advancing the clock.
func TestProcessorTrainSignalWakes(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	h := newTestHandler()
	m := e.newTrainModule(fm)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	fm.putEvent(trainProcessorEvent(1, e.base, "target_paused"))
	fm.setBounds(1, 1)
	if m.Idle() {
		t.Fatal("Idle is true while a train event has no wake signal")
	}
	requireNoProcessorCall(t, h)
	fm.signal()
	call := nextProcessorCall(t, h)
	if call.stream != streamTrain || call.seq != 1 || !call.at.Equal(e.base) {
		t.Fatalf("handled %+v, want train event 1 at %v", call, e.base)
	}
	waitProcessorFor(t, "idle after train signal", m.Idle)
	e.requirePosition(t, streamTrain, 1)
}

// TestProcessorTrainStopWaitsForWatcher checks Stop waits for the train signal watcher and processor goroutines to exit.
func TestProcessorTrainStopWaitsForWatcher(t *testing.T) {
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	h := newTestHandler()
	m := e.newTrainModule(fm)
	p := newProcessor(m, h)
	m.background = []background{p}
	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitProcessorFor(t, "idle after start", m.Idle)
	if got := fm.subscribeCount(); got != 1 {
		t.Fatalf("Subscribe calls = %d, want 1", got)
	}

	m.Stop()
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
	if !m.Idle() {
		t.Fatal("module is not idle after Stop")
	}
}

// TestProcessorTrainQueriesUseOneTransaction checks train, ledger and external source reads share one read transaction.
func TestProcessorTrainQueriesUseOneTransaction(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	fm.putEvent(trainProcessorEvent(3, e.base, "target_paused"))
	fm.setBounds(3, 3)
	e.setPosition(t, streamTrain, 2)
	e.led.putChange(ledger.Change{Seq: 1, At: e.base.Add(time.Minute), Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: e.base.Add(time.Minute), Kind: external.ChangeTargetMoved})

	m := e.newTrainModule(fm)
	p := newProcessor(m, newTestHandler())
	next, ok, err := p.next(t.Context())
	if err != nil || !ok {
		t.Fatalf("next = ok %v, err %v, want a chosen change", ok, err)
	}
	if next.key != (changeKey{stream: streamTrain, seq: 3}) {
		t.Fatalf("next key = %v, want train 3", next.key)
	}

	queries := fm.eventsQueries()
	if len(queries) != 1 {
		t.Fatalf("SourceEvents calls = %d, want 1", len(queries))
	}
	if queries[0].after != 2 || queries[0].limit != 1 {
		t.Fatalf("SourceEvents args = after %d limit %d, want after 2 limit 1", queries[0].after, queries[0].limit)
	}
	bounds := fm.boundsSnapshot()
	if len(bounds) != 1 {
		t.Fatalf("SourceBounds calls = %d, want 1", len(bounds))
	}
	ledgerQueries := e.led.changeQueries()
	externalQueries := e.ext.changeQueries()
	if len(ledgerQueries) != 1 || len(externalQueries) != 1 {
		t.Fatalf("Changes calls = ledger %d, external %d, want 1 each", len(ledgerQueries), len(externalQueries))
	}
	handles := []*gorm.DB{
		ledgerQueries[0].handle,
		externalQueries[0].handle,
		queries[0].handle,
		bounds[0],
	}
	for i, handle := range handles {
		if handle == nil || handle.Statement == nil || handle.Statement.ConnPool == nil {
			t.Fatalf("source %d received no transaction handle", i)
		}
		if handle != handles[0] || handle.Statement.ConnPool != handles[0].Statement.ConnPool {
			t.Fatalf("source %d handle %p differs from first handle %p, want the same read transaction",
				i, handle, handles[0])
		}
		if handle == e.db {
			t.Fatalf("source %d received the pool handle instead of a read transaction", i)
		}
	}

	failure := errors.New("source failed")
	fm.setEventsErr(failure)
	if _, _, err := p.next(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("next error = %v, want %v", err, failure)
	}
	fm.setEventsErr(nil)
	fm.setBoundsErr(failure)
	if _, _, err := p.next(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("next bounds error = %v, want %v", err, failure)
	}
}

func trainPausedPayload(t *testing.T, target string) string {
	t.Helper()
	raw := string(handleData(t, train.TargetPausedPayload{
		Target:      target,
		Since:       trainHandleAt,
		Reason:      "maintenance",
		RequestedBy: "user-a",
	}))
	return raw
}

// TestProcessorTrainApplyRollsBackTogether checks a train notice, recipients and position commit atomically across write faults.
func TestProcessorTrainApplyRollsBackTogether(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-notify-train-fault",
		Resources: []any{fault.Plugin()},
	}
	e := newProcessorEnv(t, faultModule)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	e.led.putOwners(2, 30)
	fm := &fakeTrainManager{}
	ev := trainProcessorEvent(5, e.base, "target_paused")
	ev.Payload = []byte(trainPausedPayload(t, "main"))
	m := e.newTrainModule(fm)
	p := newProcessor(m, newHandler(m))
	next := nextChange{
		key:   changeKey{stream: streamTrain, seq: ev.ID},
		at:    ev.At,
		train: ev,
	}
	dbtest.FailEachWrite(t, e.db, fault, func() error {
		return p.apply(t.Context(), next)
	})
	notices := processorNotices(t, e.db)
	want := []processorNotice{{Number: 1, Event: recipients.EventTargetPaused}}
	if !slices.Equal(notices, want) {
		t.Fatalf("notifications = %+v, want %+v", notices, want)
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{30}) {
		t.Fatalf("recipients of 1 = %v, want [30]", got)
	}
	e.requirePosition(t, streamTrain, 5)
}

// TestProcessorTrainRollbackOnErrorAndPanic checks handler errors and panics roll back the train transaction and leave no position.
func TestProcessorTrainRollbackOnErrorAndPanic(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		fail    func(train.SourceEvent) error
		panics  bool
		wantErr string
	}{
		{
			name:    "error",
			fail:    func(train.SourceEvent) error { return errors.New("train handler failed") },
			wantErr: "train handler failed",
		},
		{
			name:   "panic",
			panics: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			ev := trainProcessorEvent(3, e.base, "target_paused")
			h := newTestHandler()
			if tc.panics {
				h.trainFn = func(train.SourceEvent) error { panic("train handler panicked") }
			} else {
				h.trainFn = tc.fail
			}
			m := e.newTrainModule(&fakeTrainManager{})
			p := newProcessor(m, h)
			next := nextChange{key: changeKey{stream: streamTrain, seq: ev.ID}, at: ev.At, train: ev}
			var err error
			func() {
				defer func() {
					r := recover()
					if tc.panics {
						if r == nil {
							t.Fatal("panic was not re-raised")
						}
						if !strings.Contains(strings.ToLower(sprintAny(r)), "train handler panicked") {
							t.Fatalf("panic = %v, want train panic", r)
						}
						return
					}
					if r != nil {
						t.Fatalf("unexpected panic: %v", r)
					}
				}()
				err = p.applyChecked(t.Context(), next)
			}()
			if !tc.panics && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("applyChecked error = %v, want %q", err, tc.wantErr)
			}
			if notices := processorNotices(t, e.db); len(notices) != 0 {
				t.Fatalf("notifications = %+v, want none", notices)
			}
			if got := e.positions(t)[streamTrain]; got != 0 {
				t.Fatalf("train position = %d, want 0 after rollback", got)
			}
		})
	}
}

// TestProcessorTrainNoRecipientsAndProcessEventsAdvancePositions checks process events and events without recipients advance the position without saving or numbering notifications.
func TestProcessorTrainNoRecipientsAndProcessEventsAdvancePositions(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	e.ext.putProject(external.Project{ID: 3, Name: "example/empty", Target: "main"})
	seedProcessorNotification(t, e.assembly, 10, base.Add(-time.Hour))
	fm := &fakeTrainManager{}
	process := trainProcessorEvent(1, base, "run_started")
	noRecipients := trainProcessorEvent(2, base.Add(time.Second), "target_paused")
	noRecipients.Project = 3
	noRecipients.Payload = []byte(trainPausedPayload(t, "main"))
	notifying := trainProcessorEvent(3, base.Add(2*time.Second), "target_paused")
	notifying.Payload = []byte(trainPausedPayload(t, "main"))
	fm.putEvent(process)
	fm.putEvent(noRecipients)
	fm.putEvent(notifying)
	fm.setBounds(1, 3)

	e.led.putOwners(2, 30)
	m := e.newTrainModule(fm)
	e.start(m, newHandler(m))
	waitProcessorFor(t, "all train events processed", func() bool {
		return e.positions(t)[streamTrain] == 3 && m.Idle()
	})
	notices := processorNotices(t, e.db)
	want := []processorNotice{
		{Number: 10, Event: recipients.EventAnomaly},
		{Number: 11, Event: recipients.EventTargetPaused},
	}
	if !slices.Equal(notices, want) {
		t.Fatalf("notifications = %+v, want %+v", notices, want)
	}
	if got := processorRecipients(t, e.db, 11); !slices.Equal(got, []session.SessionID{30}) {
		t.Fatalf("recipients of 11 = %v, want [30]", got)
	}
	e.requirePosition(t, streamTrain, 3)
}

// TestProcessorTrainPositionPersistsAcrossRestart checks a restarted processor resumes after the persisted train position.
func TestProcessorTrainPositionPersistsAcrossRestart(t *testing.T) {
	e := newProcessorEnv(t)
	base := e.base
	first := &fakeTrainManager{}
	first.putEvent(trainProcessorEvent(1, base, "run_started"))
	first.putEvent(trainProcessorEvent(2, base.Add(time.Second), "run_finished"))
	first.setBounds(1, 2)
	h := newTestHandler()
	m := e.newTrainModule(first)
	e.start(m, h)
	waitProcessorFor(t, "first run processed", func() bool {
		return len(h.recorded()) == 2 && m.Idle()
	})
	m.Stop()
	e.requirePosition(t, streamTrain, 2)

	second := &fakeTrainManager{}
	second.putEvent(trainProcessorEvent(1, base, "run_started"))
	second.putEvent(trainProcessorEvent(2, base.Add(time.Second), "run_finished"))
	third := trainProcessorEvent(3, base.Add(2*time.Second), "segment_passed")
	second.putEvent(third)
	second.setBounds(1, 3)
	h2 := newTestHandler()
	m2 := e.newTrainModule(second)
	e.start(m2, h2)
	waitProcessorFor(t, "second run processed only new event", func() bool {
		return len(h2.recorded()) == 1 && m2.Idle()
	})
	want := []processorCall{{stream: streamTrain, seq: 3, at: third.At}}
	if got := h2.recorded(); !slices.Equal(got, want) {
		t.Fatalf("second run handled = %+v, want %+v", got, want)
	}
	e.requirePosition(t, streamTrain, 3)
	queries := second.eventsQueries()
	if len(queries) == 0 || queries[0].after != 2 {
		t.Fatalf("second run SourceEvents queries = %+v, want first after 2", queries)
	}
}

// TestProcessorTrainRetentionGapWarning checks the retained-event gap warning appears only for a selected train candidate behind the oldest retained event.
func TestProcessorTrainRetentionGapWarning(t *testing.T) {
	t.Parallel()
	const gapMessage = "notify: train position behind retained events"

	cases := []struct {
		name        string
		position    int64
		oldest      int64
		eventID     int64
		wantWarning bool
	}{
		{name: "position zero never warns", position: 0, oldest: 5, eventID: 5, wantWarning: false},
		{name: "next event retained without gap", position: 4, oldest: 5, eventID: 5, wantWarning: false},
		{name: "next event already cleaned warns", position: 2, oldest: 5, eventID: 5, wantWarning: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			fm := &fakeTrainManager{}
			ev := trainProcessorEvent(tc.eventID, e.base, "target_paused")
			ev.Payload = []byte(`{"secret":"do-not-log"}`)
			ev.SegmentSessionID = 77
			ev.ActorSessionID = 88
			fm.putEvent(ev)
			fm.setBounds(tc.oldest, tc.eventID)
			e.setPosition(t, streamTrain, tc.position)

			h := newTestHandler()
			m := e.newTrainModule(fm)
			logs := &lockedBuffer{}
			m.logger = slog.New(slog.NewTextHandler(logs, nil))
			e.start(m, h)
			waitProcessorFor(t, "train event processed", func() bool {
				return len(h.recorded()) == 1 && m.Idle()
			})
			e.requirePosition(t, streamTrain, tc.eventID)

			logged := logs.String()
			count := strings.Count(logged, gapMessage)
			if tc.wantWarning {
				if count != 1 {
					t.Fatalf("warning logs = %d, want 1: %q", count, logged)
				}
				for _, want := range []string{
					"stream=train",
					"position=2",
					"oldest=5",
				} {
					if !strings.Contains(logged, want) {
						t.Fatalf("warning log = %q, want %q", logged, want)
					}
				}
				for _, forbidden := range []string{"do-not-log", "session"} {
					if strings.Contains(logged, forbidden) {
						t.Fatalf("warning log = %q, want no %q", logged, forbidden)
					}
				}
			} else if count != 0 {
				t.Fatalf("warning logs = %d, want 0: %q", count, logged)
			}
		})
	}

	t.Run("no candidate does not warn or spin", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		fm := &fakeTrainManager{}
		fm.setBounds(100, 99)
		e.setPosition(t, streamTrain, 50)
		h := newTestHandler()
		m := e.newTrainModule(fm)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		waitProcessorFor(t, "idle with no train events", m.Idle)
		requireNoProcessorCall(t, h)
		if got := e.positions(t)[streamTrain]; got != 50 {
			t.Fatalf("train position = %d, want 50 unchanged", got)
		}
		before := len(fm.eventsQueries())
		if !m.Idle() {
			t.Fatal("Idle is false with no train events")
		}
		after := len(fm.eventsQueries())
		if after != before+1 {
			t.Fatalf("SourceEvents calls changed from %d to %d across one Idle check, want one", before, after)
		}
		if logged := logs.String(); strings.Contains(logged, gapMessage) {
			t.Fatalf("logs = %q, want no gap warning without a candidate", logged)
		}
	})
}

// TestProcessorTrainDisabledDoesNotReadTrain checks disabled train leaves its position and dormant events untouched while ledger and external still process.
func TestProcessorTrainDisabledDoesNotReadTrain(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	if err := e.db.Exec(`CREATE TABLE train_events (id INTEGER PRIMARY KEY, type TEXT, at DATETIME)`).Error; err != nil {
		t.Fatalf("create dormant train_events: %v", err)
	}
	if err := e.db.Exec(`INSERT INTO train_events (id, type, at) VALUES (5, 'target_paused', ?)`, base).Error; err != nil {
		t.Fatalf("seed dormant train_events: %v", err)
	}
	e.setPosition(t, streamTrain, 4)
	e.led.putChange(ledger.Change{Seq: 1, At: base, Kind: ledger.ChangeItemUpdated})
	e.ext.putChange(external.Change{Seq: 1, ProjectID: 1, At: base, Kind: external.ChangeTargetMoved})

	h := newTestHandler()
	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	e.start(m, h)
	waitProcessorFor(t, "ledger and external processed with train disabled", func() bool {
		pos := e.positions(t)
		return pos[streamLedger] == 1 && pos[streamExternal] == 1 && m.Idle()
	})
	want := []changeKey{
		{stream: streamLedger, seq: 1},
		{stream: streamExternal, seq: 1},
	}
	if got := h.recordedKeys(); !slices.Equal(got, want) {
		t.Fatalf("handled changes = %v, want %v", got, want)
	}
	if got := e.positions(t)[streamTrain]; got != 4 {
		t.Fatalf("train position = %d, want 4 preserved", got)
	}
	if logged := logs.String(); strings.Contains(logged, "notify: train") {
		t.Fatalf("logs = %q, want no train logs when disabled", logged)
	}
}

// TestProcessorRemainsIdleWithTrainChanges checks Idle is false while a train event is pending and true after it is processed.
func TestProcessorRemainsIdleWithTrainChanges(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	h := newTestHandler()
	m := e.newTrainModule(fm)
	e.start(m, h)
	waitProcessorFor(t, "idle after start", m.Idle)

	fm.putEvent(trainProcessorEvent(1, e.base, "run_started"))
	fm.setBounds(1, 1)
	if m.Idle() {
		t.Fatal("Idle is true while a train event is pending")
	}
	fm.signal()
	nextProcessorCall(t, h)
	waitProcessorFor(t, "idle after train event processed", m.Idle)
	e.requirePosition(t, streamTrain, 1)
}

// TestProcessorTrainRetriesAfterFailure checks a failed train event retries and advances the position once it succeeds.
func TestProcessorTrainRetriesAfterFailure(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	fm.putEvent(trainProcessorEvent(1, e.base, "run_started"))
	fm.setBounds(1, 1)
	var failures int
	h := newTestHandler()
	h.trainFn = func(train.SourceEvent) error {
		if failures == 0 {
			failures++
			return errors.New("train failure")
		}
		return nil
	}
	m := e.newTrainModule(fm)
	e.start(m, h)
	if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 1 {
		t.Fatalf("first attempt handled %+v, want train 1", call)
	}
	waitProcessorFor(t, "idle while waiting for retry", m.Idle)
	e.clock.Advance(time.Second)
	if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 1 {
		t.Fatalf("retry handled %+v, want train 1", call)
	}
	waitProcessorFor(t, "idle after train retry succeeds", m.Idle)
	e.requirePosition(t, streamTrain, 1)
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows = %+v, want none", rows)
	}
}

// TestProcessorTrainShelvingProjectAttribution checks a shelved train event records its event project, including zero.
func TestProcessorTrainShelvingProjectAttribution(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		project external.ProjectID
	}{
		{name: "train project", project: 7},
		{name: "zero project", project: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newProcessorEnv(t)
			h := newTestHandler()
			h.trainFn = func(train.SourceEvent) error { return errors.New("handler failed") }
			m := e.newTrainModule(&fakeTrainManager{})
			p := newProcessor(m, h)
			ev := trainProcessorEvent(4, e.base, "target_paused")
			ev.Project = tc.project
			next := nextChange{key: changeKey{stream: streamTrain, seq: ev.ID}, at: ev.At, train: ev}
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
			if rows[0].Project != tc.project || rows[0].Source != streamTrain || rows[0].Seq != 4 {
				t.Fatalf("shelved row = %+v, want project %d source train seq 4", rows[0], tc.project)
			}
			e.requirePosition(t, streamTrain, 4)
		})
	}
}

func sprintAny(v any) string {
	if err, ok := v.(error); ok {
		return err.Error()
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// TestProcessorTrainGapWarningLoggedOnceOnRetry checks a train retention gap
// warning is recorded once when the candidate recovers on retry or is shelved.
func TestProcessorTrainGapWarningLoggedOnceOnRetry(t *testing.T) {
	const gapMessage = "notify: train position behind retained events"

	t.Run("recovery on retry", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		fm := &fakeTrainManager{}
		fm.putEvent(trainProcessorEvent(5, e.base, "target_paused"))
		fm.setBounds(5, 5)
		e.setPosition(t, streamTrain, 2)
		var attempts int
		h := newTestHandler()
		h.trainFn = func(train.SourceEvent) error {
			attempts++
			if attempts == 1 {
				return errors.New("first failure")
			}
			return nil
		}
		m := e.newTrainModule(fm)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 5 {
			t.Fatalf("first attempt handled %+v, want train 5", call)
		}
		waitProcessorFor(t, "idle while waiting for retry", m.Idle)
		e.clock.Advance(time.Second)
		if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 5 {
			t.Fatalf("retry handled %+v, want train 5", call)
		}
		waitProcessorFor(t, "idle after gap retry succeeds", m.Idle)
		e.requirePosition(t, streamTrain, 5)
		assertSingleTrainGapWarning(t, logs.String(), gapMessage)
	})

	t.Run("shelved after retry", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		fm := &fakeTrainManager{}
		fm.putEvent(trainProcessorEvent(5, e.base, "target_paused"))
		fm.setBounds(5, 5)
		e.setPosition(t, streamTrain, 2)
		h := newTestHandler()
		h.trainFn = func(train.SourceEvent) error { return errors.New("handler failed") }
		m := e.newTrainModule(fm)
		logs := &lockedBuffer{}
		m.logger = slog.New(slog.NewTextHandler(logs, nil))
		e.start(m, h)
		if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 5 {
			t.Fatalf("first attempt handled %+v, want train 5", call)
		}
		waitProcessorFor(t, "idle while waiting for retry", m.Idle)
		e.clock.Advance(time.Second)
		if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 5 {
			t.Fatalf("second attempt handled %+v, want train 5", call)
		}
		waitProcessorFor(t, "idle while waiting for shelving retry", m.Idle)
		e.clock.Advance(10 * time.Minute)
		if call := nextProcessorCall(t, h); call.stream != streamTrain || call.seq != 5 {
			t.Fatalf("shelving attempt handled %+v, want train 5", call)
		}
		waitProcessorFor(t, "train event shelved", func() bool {
			rows := processorShelvedRows(t, e.db)
			return len(rows) == 1 && rows[0].Source == streamTrain && rows[0].Seq == 5 && m.Idle()
		})
		e.requirePosition(t, streamTrain, 5)
		assertSingleTrainGapWarning(t, logs.String(), gapMessage)
	})
}

func assertSingleTrainGapWarning(t *testing.T, logged, gapMessage string) {
	t.Helper()
	if count := strings.Count(logged, gapMessage); count != 1 {
		t.Fatalf("warning logs = %d, want 1: %q", count, logged)
	}
	for _, want := range []string{"stream=train", "position=2", "oldest=5"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("warning log = %q, want %q", logged, want)
		}
	}
}
