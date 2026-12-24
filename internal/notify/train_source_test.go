package notify

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

// TestTrainSourceDisabled checks a disabled train source reports disabled, returns no signal channel and rejects events, bounds and eventAt.
func TestTrainSourceDisabled(t *testing.T) {
	t.Parallel()
	source := newTrainSource(nil)
	if source.enabled() {
		t.Fatal("trainSource.enabled() = true with nil manager")
	}
	if ch := source.subscribe(); ch != nil {
		t.Errorf("trainSource.subscribe() = %v, want nil when disabled", ch)
	}
	if _, err := source.events(nil, 0, 1); !errors.Is(err, errTrainSourceDisabled) {
		t.Errorf("trainSource.events() error = %v, want errTrainSourceDisabled", err)
	}
	if _, _, err := source.bounds(nil); !errors.Is(err, errTrainSourceDisabled) {
		t.Errorf("trainSource.bounds() error = %v, want errTrainSourceDisabled", err)
	}
}

// TestTrainSourceSubscribeCallsManager checks an enabled train source subscribes through the manager and delivers its signals.
func TestTrainSourceSubscribeCallsManager(t *testing.T) {
	t.Parallel()
	fm := &fakeTrainManager{}
	source := newTrainSource(fm)
	if !source.enabled() {
		t.Fatal("trainSource.enabled() = false with manager")
	}
	ch := source.subscribe()
	if ch == nil {
		t.Fatal("trainSource.subscribe() = nil, want a channel")
	}
	if got := fm.subscribeCount(); got != 1 {
		t.Errorf("Subscribe calls = %d, want 1", got)
	}
	fm.signal()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("subscribe channel did not receive signal")
	}
}

// TestTrainSourceEventsAndBoundsUseCallerTransaction checks train events and bounds read through the caller's transaction.
func TestTrainSourceEventsAndBoundsUseCallerTransaction(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	fm := &fakeTrainManager{}
	fm.putEvent(train.SourceEvent{ID: 3, Target: "main", Type: "run_started"})
	fm.putEvent(train.SourceEvent{ID: 4, Target: "main", Type: "run_finished"})
	fm.setBounds(3, 4)
	source := newTrainSource(fm)

	var txHandle *gorm.DB
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		txHandle = tx
		events, err := source.events(tx, 2, 5)
		if err != nil {
			return err
		}
		if len(events) != 2 || events[0].ID != 3 || events[1].ID != 4 {
			t.Errorf("events = %+v, want IDs 3 and 4", events)
		}
		oldest, latest, err := source.bounds(tx)
		if err != nil {
			return err
		}
		if oldest != 3 || latest != 4 {
			t.Errorf("bounds = (%d, %d), want (3, 4)", oldest, latest)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read transaction: %v", err)
	}
	if txHandle == nil || txHandle == db {
		t.Fatalf("transaction handle = %p, want a distinct handle", txHandle)
	}

	queries := fm.eventsQueries()
	if len(queries) != 1 {
		t.Fatalf("SourceEvents calls = %d, want 1", len(queries))
	}
	if queries[0].after != 2 || queries[0].limit != 5 {
		t.Errorf("SourceEvents args = after %d limit %d, want after 2 limit 5", queries[0].after, queries[0].limit)
	}
	if queries[0].handle != txHandle {
		t.Errorf("SourceEvents handle = %p, want %p", queries[0].handle, txHandle)
	}
	bounds := fm.boundsSnapshot()
	if len(bounds) != 1 {
		t.Fatalf("SourceBounds calls = %d, want 1", len(bounds))
	}
	if bounds[0] != txHandle {
		t.Errorf("SourceBounds handle = %p, want %p", bounds[0], txHandle)
	}
}

// TestTrainSourceEventAt checks eventAt resolves a matching event ID and rejects missing, mismatched or failed reads.
func TestTrainSourceEventAt(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))
	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	fm := &fakeTrainManager{}
	fm.putEvent(train.SourceEvent{ID: 3, At: at.Add(time.Minute), Target: "main", Type: "target_paused"})
	fm.putEvent(train.SourceEvent{ID: 4, At: at.Add(2 * time.Minute), Target: "main", Type: "target_resumed"})
	source := newTrainSource(fm)

	var txHandle *gorm.DB
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		txHandle = tx
		event, err := source.eventAt(tx, 3)
		if err != nil {
			return err
		}
		if event.ID != 3 || event.Type != "target_paused" {
			t.Errorf("eventAt(3) = %+v, want event 3 target_paused", event)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("eventAt hit: %v", err)
	}
	queries := fm.eventsQueries()
	if len(queries) != 1 {
		t.Fatalf("SourceEvents calls = %d, want 1", len(queries))
	}
	if queries[0].after != 2 || queries[0].limit != 1 {
		t.Errorf("SourceEvents args = after %d limit %d, want after 2 limit 1", queries[0].after, queries[0].limit)
	}
	if queries[0].handle != txHandle {
		t.Errorf("SourceEvents handle = %p, want %p", queries[0].handle, txHandle)
	}

	if _, err := source.eventAt(db, 5); err == nil || !strings.Contains(err.Error(), "train event 5 not found") {
		t.Errorf("eventAt(5) error = %v, want not found", err)
	}
	if _, err := source.eventAt(db, 2); err == nil || !strings.Contains(err.Error(), "train event 2 not found") {
		t.Errorf("eventAt(2) error = %v, want mismatch/not found", err)
	}

	failure := errors.New("source events failed")
	fm.setEventsErr(failure)
	if _, err := source.eventAt(db, 3); !errors.Is(err, failure) {
		t.Errorf("eventAt error = %v, want %v", err, failure)
	}
}

// TestTrainSourceDisabledEventAt checks eventAt on a disabled train source returns errTrainSourceDisabled.
func TestTrainSourceDisabledEventAt(t *testing.T) {
	t.Parallel()
	source := newTrainSource(nil)
	if _, err := source.eventAt(nil, 1); !errors.Is(err, errTrainSourceDisabled) {
		t.Errorf("trainSource.eventAt() error = %v, want errTrainSourceDisabled", err)
	}
}

// TestTrainSourceProjectOf checks projectOf returns the event's project including zero.
func TestTrainSourceProjectOf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ev   train.SourceEvent
		want external.ProjectID
	}{
		{name: "project", ev: train.SourceEvent{Project: 7}, want: 7},
		{name: "zero project", ev: train.SourceEvent{}, want: 0},
	}
	for _, tc := range cases {
		if got := projectOf(tc.ev); got != tc.want {
			t.Errorf("%s: projectOf() = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestTrainSourceRegistrationFollowsEnablement checks the train shelved source is registered only when train is enabled and resolves events by sequence.
func TestTrainSourceRegistrationFollowsEnablement(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	disabled := e.newModule(e.clock)
	disabledProcessor := newProcessor(disabled, newTestHandler())
	if _, ok := disabledProcessor.sources[streamTrain]; ok {
		t.Fatal("train shelved source registered while train is disabled")
	}

	at := e.base.Add(-time.Minute)
	ev := train.SourceEvent{ID: 5, Project: 3, Target: "main", Type: "target_paused", At: at}
	fm := &fakeTrainManager{}
	fm.putEvent(ev)
	enabled := e.newTrainModule(fm)
	enabledProcessor := newProcessor(enabled, newTestHandler())
	source, ok := enabledProcessor.sources[streamTrain]
	if !ok {
		t.Fatal("train shelved source not registered while train is enabled")
	}

	var txHandle *gorm.DB
	err := dbtx.Read(t.Context(), e.db, func(tx *gorm.DB) error {
		txHandle = tx
		next, err := resolveShelvedChange(source, tx, streamTrain, 5)
		if err != nil {
			return err
		}
		if next.key != (changeKey{stream: streamTrain, seq: 5}) {
			t.Errorf("resolved key = %+v, want train/5", next.key)
		}
		if next.at != at {
			t.Errorf("resolved at = %v, want %v", next.at, at)
		}
		if next.train.ID != 5 || projectOf(next.train) != 3 {
			t.Errorf("resolved train event = %+v, want ID 5 project 3", next.train)
		}
		if _, err := resolveShelvedChange(source, tx, streamTrain, 6); err == nil || !strings.Contains(err.Error(), "train event 6 not found") {
			t.Errorf("resolve missing event error = %v, want train event 6 not found", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read transaction: %v", err)
	}
	queries := fm.eventsQueries()
	if len(queries) != 2 {
		t.Fatalf("SourceEvents calls = %d, want 2 (hit and missing)", len(queries))
	}
	if queries[0].after != 4 || queries[0].limit != 1 {
		t.Errorf("hit SourceEvents args = after %d limit %d, want after 4 limit 1", queries[0].after, queries[0].limit)
	}
	if queries[0].handle != txHandle {
		t.Errorf("hit SourceEvents handle = %p, want %p", queries[0].handle, txHandle)
	}
	if queries[1].after != 5 || queries[1].limit != 1 {
		t.Errorf("missing SourceEvents args = after %d limit %d, want after 5 limit 1", queries[1].after, queries[1].limit)
	}
}

// TestTrainSourceRetryResolutionErrors checks retry resolution propagates source errors and rejects a later event for the requested sequence.
func TestTrainSourceRetryResolutionErrors(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	fm := &fakeTrainManager{}
	failure := errors.New("train source failed")
	fm.setEventsErr(failure)
	m := e.newTrainModule(fm)
	p := newProcessor(m, newTestHandler())
	source, ok := p.sources[streamTrain]
	if !ok {
		t.Fatal("train shelved source not registered")
	}
	if _, err := resolveShelvedChange(source, e.db, streamTrain, 5); !errors.Is(err, failure) {
		t.Errorf("resolve error = %v, want %v", err, failure)
	}

	fm.setEventsErr(nil)
	fm.putEvent(train.SourceEvent{ID: 5, Project: 2, Target: "main", Type: "target_paused", At: e.base})
	if _, err := resolveShelvedChange(source, e.db, streamTrain, 4); err == nil || !strings.Contains(err.Error(), "train event 4 not found") {
		t.Errorf("resolve ahead event error = %v, want train event 4 not found", err)
	}
}
