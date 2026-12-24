package notify

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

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
