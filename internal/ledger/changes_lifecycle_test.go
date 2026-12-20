package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	lcBase1  = "1111111111111111111111111111111111111111"
	lcTip1   = "2222222222222222222222222222222222222222"
	lcBase2  = "3333333333333333333333333333333333333333"
	lcTip2   = "4444444444444444444444444444444444444444"
	lcBase3  = "5555555555555555555555555555555555555555"
	lcTip3   = "6666666666666666666666666666666666666666"
	lcDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type lifecycleEnv struct {
	*recEnv
	calc *fakeChangeCalculator
}

func newLifecycleEnv(t *testing.T) *lifecycleEnv {
	t.Helper()
	rec := newRecEnv(t)
	calc := &fakeChangeCalculator{}
	rec.f.svc.changeCalculator = calc
	return &lifecycleEnv{recEnv: rec, calc: calc}
}

func (e *lifecycleEnv) row(event EventID) (eventChangeRow, bool) {
	e.t.Helper()
	var rows []eventChangeRow
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Limit(1).Find(&rows).Error
	})
	if err != nil {
		e.t.Fatalf("reading change row for event %d: %v", event, err)
	}
	if len(rows) == 0 {
		return eventChangeRow{}, false
	}
	return rows[0], true
}

func (e *lifecycleEnv) mustRow(event EventID) eventChangeRow {
	e.t.Helper()
	row, ok := e.row(event)
	if !ok {
		e.t.Fatalf("event_changes row for event %d is missing", event)
	}
	return row
}

func (e *lifecycleEnv) rowCount(event EventID) int {
	e.t.Helper()
	var count int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventChangeRow{}).Where("event_id = ?", event).Count(&count).Error
	})
	if err != nil {
		e.t.Fatalf("counting change rows for event %d: %v", event, err)
	}
	return int(count)
}

func (e *lifecycleEnv) totalRows() int {
	e.t.Helper()
	var count int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventChangeRow{}).Count(&count).Error
	})
	if err != nil {
		e.t.Fatalf("counting change rows: %v", err)
	}
	return int(count)
}

func (e *lifecycleEnv) changes(after int64) []Change {
	e.t.Helper()
	var out []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading ledger changes: %v", err)
	}
	return out
}

func (e *lifecycleEnv) identified(after int64) []Change {
	e.t.Helper()
	var out []Change
	for _, change := range e.changes(after) {
		if change.Kind == ChangeEventIdentified {
			out = append(out, change)
		}
	}
	return out
}

func (e *lifecycleEnv) runWorker() {
	e.t.Helper()
	if err := e.f.svc.changes.run(e.t.Context()); err != nil {
		e.t.Fatalf("change worker run: %v", err)
	}
}

func (e *lifecycleEnv) resolveCommits(table map[string]string) {
	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		if full, ok := table[sha]; ok {
			return external.Commit{SHA: full}, external.CommitExists, nil
		}
		return external.Commit{}, external.CommitMissing, nil
	}
}

func (e *lifecycleEnv) deleteEvent(event EventID, reason string) ledgerDeleteOutput {
	e.t.Helper()
	res := e.f.call(e.t, "architect-a", "delete", map[string]any{"event": int64(event), "reason": reason})
	if res.Status != http.StatusOK || res.Code != "" {
		e.t.Fatalf("ledger.delete status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerDeleteOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.delete response %s: %v", res.Body, err)
	}
	return out
}

func lcIdentity(base, tip string) external.ChangeIdentity {
	return external.ChangeIdentity{
		Base: base, Tip: tip,
		Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
		ObjectFormat: "sha1", Digest: lcDigest, Files: 1,
	}
}

func lcExpectReady(t *testing.T, row eventChangeRow, detail string, base, tip string) {
	t.Helper()
	want := lcIdentity(base, tip)
	if row.State != ChangeReady || row.Base != want.Base || row.Tip != want.Tip ||
		row.Version != want.Version || row.Rules != want.Rules ||
		row.ObjectFormat != want.ObjectFormat || row.Digest != want.Digest || row.Files != want.Files {
		t.Errorf("%s row = %+v, want ready identity %+v", detail, row, want)
	}
}

func lcExpectPendingAt(t *testing.T, row eventChangeRow, detail string, at time.Time) {
	t.Helper()
	if row.State != ChangePending || row.Base != "" || row.Tip != "" ||
		row.Version != 0 || row.Rules != "" || row.ObjectFormat != "" ||
		row.Digest != "" || row.Files != 0 {
		t.Errorf("%s row = %+v, want pending with cleared fields", detail, row)
	}
	if row.UpdatedAt != formatChangeUpdatedAt(at) {
		t.Errorf("%s updated_at = %q, want %q", detail, row.UpdatedAt, formatChangeUpdatedAt(at))
	}
}

func lcExpectNoCommits(t *testing.T, row eventChangeRow, detail string) {
	t.Helper()
	if row.State != ChangeNoCommits || row.Base != "" || row.Tip != "" ||
		row.Version != 0 || row.Rules != "" || row.ObjectFormat != "" ||
		row.Digest != "" || row.Files != 0 {
		t.Errorf("%s row = %+v, want no-commits with cleared fields", detail, row)
	}
}

func lcSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for subscriber signal")
	}
}

func lcNoSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("subscriber unexpectedly signaled")
	default:
	}
}

func lcCalcCalls(c *fakeChangeCalculator) []changeCalcCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]changeCalcCall(nil), c.calls...)
}

// TestChangeLifecycleCreatesRows checks new submitted, approved and boarded
// events get pending identity rows while other events and duplicates do not.
func TestChangeLifecycleCreatesRows(t *testing.T) {
	t.Parallel()

	t.Run("target kinds create pending rows", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		if got := e.totalRows(); got != 0 {
			t.Fatalf("event_changes rows after created event = %d, want 0", got)
		}
		for _, kind := range []Event{EventSubmitted, EventApproved, EventBoarded} {
			e.f.clock.Advance(time.Minute)
			at := e.f.clock.Now()
			event := e.event("architect-a", newEvent{Item: unit, Event: kind, Commit: lcTip1, Base: lcBase1})
			row, ok := e.row(event)
			if !ok {
				t.Fatalf("%s event %d has no change row", kind, event)
			}
			lcExpectPendingAt(t, row, string(kind), at)
			if got := e.f.svc.ChangeOf(e.f.db, event); !reflect.DeepEqual(got, Change{State: ChangePending}) {
				t.Errorf("%s ChangeOf = %+v, want pending only", kind, got)
			}
		}
		if got := e.totalRows(); got != 3 {
			t.Errorf("event_changes rows for three target events = %d, want 3", got)
		}
		for _, kind := range []Event{EventDispatched, EventReturned, EventReopened, EventWithdrawn} {
			event := e.event("architect-a", newEvent{Item: unit, Event: kind, Note: "other"})
			if got := e.rowCount(event); got != 0 {
				t.Errorf("%s event %d has %d change rows, want 0", kind, event, got)
			}
		}
	})

	t.Run("duplicate record keeps one row", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		input := ledgerRecordInput{
			Items:  []string{fmt.Sprint(unit)},
			Event:  EventSubmitted,
			Commit: "abcdef1",
			Base:   "1234567",
		}
		first := recDecode(t, e.record("architect-a", input))
		if len(first.Records) != 1 || first.Records[0].Duplicate {
			t.Fatalf("first record = %+v, want one new record", first.Records)
		}
		event := EventID(first.Records[0].EventID)
		before := dbtest.Dump(t, e.f.db)
		row := e.mustRow(event)
		lcExpectPendingAt(t, row, "recorded submitted", e.f.clock.Now())

		second := recDecode(t, e.record("architect-a", input))
		if len(second.Records) != 1 || !second.Records[0].Duplicate || second.Records[0].EventID != int64(event) {
			t.Fatalf("duplicate record = %+v, want duplicate of %d", second.Records, event)
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Fatalf("duplicate record changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		if got := e.rowCount(event); got != 1 {
			t.Errorf("change rows after duplicate record = %d, want 1", got)
		}
		if got := e.mustRow(event); !reflect.DeepEqual(got, row) {
			t.Errorf("change row after duplicate record = %+v, want %+v", got, row)
		}
	})
}

// TestChangeLifecycleCorrectionResets checks base corrections reset affected
// rows and wake the worker while unrelated corrections leave rows ready.
func TestChangeLifecycleCorrectionResets(t *testing.T) {
	t.Parallel()

	t.Run("base correction resets and wakes", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.resolveCommits(map[string]string{"7654321": lcBase2, lcBase2: lcBase2, lcBase1: lcBase1, lcTip1: lcTip1})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "initial identities ready", func() bool {
			submittedRow, ok1 := e.row(submitted)
			approvedRow, ok2 := e.row(approved)
			return ok1 && ok2 && submittedRow.State == ChangeReady && approvedRow.State == ChangeReady
		})
		changeWaitFor(t, "worker idle after initial identities", e.f.svc.Idle)
		lcExpectReady(t, e.mustRow(submitted), "initial submitted", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved), "initial approved", lcBase1, lcTip1)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return lcIdentity(base, tip), nil
		})
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		out := e.correctOK("architect-a", map[string]any{
			"event": int64(submitted), "why": "fix base", "base": "7654321",
		})
		if out.Event == nil || out.Event.Base != lcBase2 {
			t.Fatalf("corrected event = %+v, want base %s", out.Event, lcBase2)
		}
		lcSignal(t, entered)
		lcExpectPendingAt(t, e.mustRow(submitted), "corrected submitted", at)
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
		calls := lcCalcCalls(e.calc)
		if len(calls) != 3 || calls[2].base != lcBase2 || calls[2].tip != lcTip1 {
			t.Fatalf("calculator calls after wake = %+v, want third call with %s..%s", calls, lcBase2, lcTip1)
		}
		close(release)
		changeWaitFor(t, "recomputed identities ready", func() bool {
			submittedRow, ok1 := e.row(submitted)
			approvedRow, ok2 := e.row(approved)
			return ok1 && ok2 && submittedRow.State == ChangeReady && approvedRow.State == ChangeReady
		})
		changeWaitFor(t, "worker idle after recompute", e.f.svc.Idle)
		lcExpectReady(t, e.mustRow(submitted), "recomputed submitted", lcBase2, lcTip1)
		lcExpectReady(t, e.mustRow(approved), "recomputed approved", lcBase2, lcTip1)

		before := dbtest.Dump(t, e.f.db)
		callsBefore := e.calc.callCount()
		e.correctOK("architect-a", map[string]any{
			"event": int64(submitted), "why": "same base", "base": "7654321",
		})
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Fatalf("same base correction changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		if got := e.calc.callCount(); got != callsBefore {
			t.Errorf("same base correction woke worker, calls = %d want %d", got, callsBefore)
		}
	})

	t.Run("unrelated correction does not reset", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		beforeSubmitted := e.mustRow(submitted)
		beforeApproved := e.mustRow(approved)
		lcExpectReady(t, beforeSubmitted, "initial submitted", lcBase1, lcTip1)
		lcExpectReady(t, beforeApproved, "initial approved", lcBase1, lcTip1)
		callsBefore := e.calc.callCount()

		e.f.clock.Advance(time.Minute)
		e.correctOK("architect-a", map[string]any{
			"event": int64(approved), "why": "fix reason", "reason": "reviewed",
		})
		e.correctOK("architect-a", map[string]any{
			"event": int64(submitted), "why": "fix reason", "reason": "ready",
		})
		if got := e.mustRow(submitted); !reflect.DeepEqual(got, beforeSubmitted) {
			t.Errorf("submitted row after unrelated correction = %+v, want %+v", got, beforeSubmitted)
		}
		if got := e.mustRow(approved); !reflect.DeepEqual(got, beforeApproved) {
			t.Errorf("approved row after unrelated correction = %+v, want %+v", got, beforeApproved)
		}
		if got := e.calc.callCount(); got != callsBefore {
			t.Errorf("unrelated correction called calculator %d times, want %d", got-callsBefore, 0)
		}
	})

	t.Run("submitted correction resets only anchored approved", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submittedA := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved1 := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		approved2 := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		submittedB := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip2, Base: lcBase2})
		approved3 := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(submittedA), "initial submitted A", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved1), "initial approved 1", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved2), "initial approved 2", lcBase1, lcTip1)
		beforeSubmittedB := e.mustRow(submittedB)
		beforeApproved3 := e.mustRow(approved3)
		lcExpectReady(t, beforeSubmittedB, "initial submitted B", lcBase2, lcTip2)
		lcExpectReady(t, beforeApproved3, "initial approved 3", lcBase2, lcTip2)
		initialCalls := e.calc.callCount()

		e.resolveCommits(map[string]string{"7654321": lcBase2, lcBase2: lcBase2, lcBase1: lcBase1, lcTip1: lcTip1})
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		e.correctOK("architect-a", map[string]any{
			"event": int64(submittedA), "why": "fix base", "base": "7654321",
		})
		lcExpectPendingAt(t, e.mustRow(submittedA), "corrected submitted A", at)
		lcExpectPendingAt(t, e.mustRow(approved1), "reset approved 1", at)
		lcExpectPendingAt(t, e.mustRow(approved2), "reset approved 2", at)
		if got := e.mustRow(submittedB); !reflect.DeepEqual(got, beforeSubmittedB) {
			t.Errorf("submitted B row changed to %+v, want %+v", got, beforeSubmittedB)
		}
		if got := e.mustRow(approved3); !reflect.DeepEqual(got, beforeApproved3) {
			t.Errorf("approved 3 row changed to %+v, want %+v", got, beforeApproved3)
		}

		e.runWorker()
		lcExpectReady(t, e.mustRow(submittedA), "recomputed submitted A", lcBase2, lcTip1)
		lcExpectReady(t, e.mustRow(approved1), "recomputed approved 1", lcBase2, lcTip1)
		lcExpectReady(t, e.mustRow(approved2), "recomputed approved 2", lcBase2, lcTip1)
		calls := lcCalcCalls(e.calc)
		if len(calls) != initialCalls+3 {
			t.Fatalf("calculator calls = %d, want %d", len(calls), initialCalls+3)
		}
		for _, call := range calls[initialCalls:] {
			if call.base != lcBase2 || call.tip != lcTip1 {
				t.Errorf("recompute calculator call = %+v, want %s..%s", call, lcBase2, lcTip1)
			}
		}
	})

	t.Run("identity field applicability", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			kind   Event
			fields []string
			want   bool
		}{
			{EventSubmitted, []string{"base"}, true},
			{EventSubmitted, []string{"commit"}, true},
			{EventApproved, []string{"base"}, true},
			{EventApproved, []string{"commit"}, true},
			{EventBoarded, []string{"commit"}, true},
			{EventSubmitted, []string{"reason", "note"}, false},
			{EventApproved, []string{"reason"}, false},
			{EventBoarded, []string{"causes"}, false},
			{EventLanded, []string{"base"}, false},
			{EventCreated, []string{"commit"}, false},
			{EventReturned, []string{"base", "commit"}, false},
		}
		for _, tc := range cases {
			if got := eventChangeFieldsAffectIdentity(tc.kind, tc.fields); got != tc.want {
				t.Errorf("eventChangeFieldsAffectIdentity(%s, %v) = %t, want %t", tc.kind, tc.fields, got, tc.want)
			}
		}
	})
}

// TestChangeLifecycleDeletion checks deleted events lose their identity rows
// and deleting a submitted event resets anchored approved rows.
func TestChangeLifecycleDeletion(t *testing.T) {
	t.Parallel()

	t.Run("delete submitted resets approved and wakes to no commits", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved1 := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		approved2 := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "initial identities ready", func() bool {
			for _, id := range []EventID{submitted, approved1, approved2} {
				row, ok := e.row(id)
				if !ok || row.State != ChangeReady {
					return false
				}
			}
			return true
		})
		changeWaitFor(t, "worker idle before delete", e.f.svc.Idle)

		e.f.clock.Advance(time.Minute)
		out := e.deleteEvent(submitted, "submission recorded by mistake")
		if out.Duplicate {
			t.Fatal("first delete returned duplicate = true")
		}
		if got := e.rowCount(submitted); got != 0 {
			t.Errorf("change rows for deleted submitted = %d, want 0", got)
		}
		changeWaitFor(t, "approved rows recomputed as no-commits", func() bool {
			for _, id := range []EventID{approved1, approved2} {
				row, ok := e.row(id)
				if !ok || row.State != ChangeNoCommits {
					return false
				}
			}
			return true
		})
		changeWaitFor(t, "worker idle after no-commits", e.f.svc.Idle)
		lcExpectNoCommits(t, e.mustRow(approved1), "approved 1")
		lcExpectNoCommits(t, e.mustRow(approved2), "approved 2")
		if got := e.f.svc.ChangeOf(e.f.db, approved1); !reflect.DeepEqual(got, Change{State: ChangeNoCommits}) {
			t.Errorf("ChangeOf(approved1) = %+v, want no-commits", got)
		}

		before := dbtest.Dump(t, e.f.db)
		e.f.clock.Advance(time.Minute)
		dup := e.deleteEvent(submitted, "again")
		if !dup.Duplicate {
			t.Fatal("duplicate delete returned duplicate = false")
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Fatalf("duplicate delete changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("delete submitted recomputes with earlier anchor", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		earlier := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		later := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip2, Base: lcBase2})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(earlier), "initial earlier submitted", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(later), "initial later submitted", lcBase2, lcTip2)
		lcExpectReady(t, e.mustRow(approved), "initial approved", lcBase2, lcTip2)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		e.deleteEvent(later, "later submission wrong")
		if got := e.rowCount(later); got != 0 {
			t.Errorf("change rows for deleted later submitted = %d, want 0", got)
		}
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
		lcExpectReady(t, e.mustRow(earlier), "earlier submitted remains ready", lcBase1, lcTip1)

		e.runWorker()
		lcExpectReady(t, e.mustRow(approved), "recomputed approved", lcBase1, lcTip1)
	})

	t.Run("delete approved and boarded cleans own row only", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		boarded := e.event("architect-a", newEvent{Item: unit, Event: EventBoarded, Commit: lcTip1, Base: lcBase1})
		e.runWorker()
		beforeSubmitted := e.mustRow(submitted)
		beforeBoarded := e.mustRow(boarded)

		e.f.clock.Advance(time.Minute)
		e.deleteEvent(approved, "approved by mistake")
		if got := e.rowCount(approved); got != 0 {
			t.Errorf("change rows for deleted approved = %d, want 0", got)
		}
		if got := e.mustRow(submitted); !reflect.DeepEqual(got, beforeSubmitted) {
			t.Errorf("submitted row after deleting approved = %+v, want %+v", got, beforeSubmitted)
		}
		if got := e.mustRow(boarded); !reflect.DeepEqual(got, beforeBoarded) {
			t.Errorf("boarded row after deleting approved = %+v, want %+v", got, beforeBoarded)
		}

		e.f.clock.Advance(time.Minute)
		e.deleteEvent(boarded, "boarded by mistake")
		if got := e.rowCount(boarded); got != 0 {
			t.Errorf("change rows for deleted boarded = %d, want 0", got)
		}
		if got := e.mustRow(submitted); !reflect.DeepEqual(got, beforeSubmitted) {
			t.Errorf("submitted row after deleting boarded = %+v, want %+v", got, beforeSubmitted)
		}
	})

	t.Run("delete reopened reanchors approved and wakes", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		reopened := e.event("architect-a", newEvent{Item: unit, Event: EventReopened, Note: "reopen"})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(submitted), "initial submitted", lcBase1, lcTip1)
		lcExpectNoCommits(t, e.mustRow(approved), "initial approved after reopen")

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return lcIdentity(base, tip), nil
		})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "worker idle before delete", e.f.svc.Idle)
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		out := e.deleteEvent(reopened, "reopened by mistake")
		if out.Duplicate {
			t.Fatal("first delete returned duplicate = true")
		}
		if got := e.rowCount(reopened); got != 0 {
			t.Errorf("change rows for deleted reopened = %d, want 0", got)
		}
		lcSignal(t, entered)
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
		lcExpectReady(t, e.mustRow(submitted), "submitted remains ready", lcBase1, lcTip1)
		close(release)
		changeWaitFor(t, "approved recomputed from earlier anchor", func() bool {
			row, ok := e.row(approved)
			return ok && row.State == ChangeReady && row.Base == lcBase1 && row.Tip == lcTip1
		})
		changeWaitFor(t, "worker idle after delete", e.f.svc.Idle)
		lcExpectReady(t, e.mustRow(approved), "recomputed approved", lcBase1, lcTip1)
	})

	t.Run("delete reopened keeps approved when anchor unchanged", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reopened := e.event("architect-a", newEvent{Item: unit, Event: EventReopened, Note: "reopen"})
		e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip2, Base: lcBase2})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		beforeApproved := e.mustRow(approved)
		lcExpectReady(t, beforeApproved, "initial approved", lcBase2, lcTip2)

		e.f.clock.Advance(time.Minute)
		e.deleteEvent(reopened, "reopened by mistake")
		if got := e.mustRow(approved); !reflect.DeepEqual(got, beforeApproved) {
			t.Errorf("approved row after deleting reopened = %+v, want unchanged %+v", got, beforeApproved)
		}
		e.runWorker()
		if got := e.mustRow(approved); !reflect.DeepEqual(got, beforeApproved) {
			t.Errorf("approved row after worker run = %+v, want unchanged %+v", got, beforeApproved)
		}
	})
}

// TestChangeLifecycleBackfill checks backfilled events that change lifecycle
// anchors reset only the approved rows whose anchor changed and wake the worker.
func TestChangeLifecycleBackfill(t *testing.T) {
	t.Parallel()

	t.Run("backfill submitted before approved reanchors", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		earlier := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(earlier), "initial earlier submitted", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved), "initial approved", lcBase1, lcTip1)

		e.resolveCommits(map[string]string{
			lcBase1: lcBase1, lcTip1: lcTip1, lcBase2: lcBase2, lcTip2: lcTip2,
		})
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted,
			Commit: lcTip2, Base: lcBase2, Before: recBefore(approved),
		}))
		if len(out.Records) != 1 || out.Records[0].Duplicate {
			t.Fatalf("backfill records = %+v, want one new record", out.Records)
		}
		backfilled := EventID(out.Records[0].EventID)
		lcExpectPendingAt(t, e.mustRow(backfilled), "backfilled submitted", at)
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
		lcExpectReady(t, e.mustRow(earlier), "earlier submitted remains ready", lcBase1, lcTip1)

		e.runWorker()
		lcExpectReady(t, e.mustRow(backfilled), "recomputed backfilled submitted", lcBase2, lcTip2)
		lcExpectReady(t, e.mustRow(approved), "recomputed approved", lcBase2, lcTip2)
	})

	t.Run("backfill reopened before approved resets and wakes", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "initial identities ready", func() bool {
			submittedRow, ok1 := e.row(submitted)
			approvedRow, ok2 := e.row(approved)
			return ok1 && ok2 && submittedRow.State == ChangeReady && approvedRow.State == ChangeReady
		})
		changeWaitFor(t, "worker idle before backfill", e.f.svc.Idle)

		e.f.clock.Advance(time.Minute)
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReopened,
			Note: "reopen", Before: recBefore(approved),
		}))
		if len(out.Records) != 1 || out.Records[0].Duplicate {
			t.Fatalf("backfill records = %+v, want one new record", out.Records)
		}
		reopened := EventID(out.Records[0].EventID)
		if got := e.rowCount(reopened); got != 0 {
			t.Errorf("change rows for backfilled reopened = %d, want 0", got)
		}
		changeWaitFor(t, "approved reset to no-commits after backfill", func() bool {
			row, ok := e.row(approved)
			return ok && row.State == ChangeNoCommits
		})
		changeWaitFor(t, "worker idle after backfill", e.f.svc.Idle)
		lcExpectNoCommits(t, e.mustRow(approved), "approved after backfilled reopen")
		lcExpectReady(t, e.mustRow(submitted), "submitted remains ready", lcBase1, lcTip1)
	})

	t.Run("backfill before earlier submitted keeps approved", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		first := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		second := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip2, Base: lcBase2})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		beforeApproved := e.mustRow(approved)
		lcExpectReady(t, beforeApproved, "initial approved", lcBase2, lcTip2)

		e.resolveCommits(map[string]string{
			lcBase1: lcBase1, lcTip1: lcTip1, lcBase2: lcBase2, lcTip2: lcTip2,
			lcBase3: lcBase3, lcTip3: lcTip3,
		})
		e.f.clock.Advance(time.Minute)
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted,
			Commit: lcTip3, Base: lcBase3, Before: recBefore(first),
		}))
		if len(out.Records) != 1 || out.Records[0].Duplicate {
			t.Fatalf("backfill records = %+v, want one new record", out.Records)
		}
		backfilled := EventID(out.Records[0].EventID)
		if got := e.mustRow(approved); !reflect.DeepEqual(got, beforeApproved) {
			t.Errorf("approved row after unaffected backfill = %+v, want unchanged %+v", got, beforeApproved)
		}
		lcExpectReady(t, e.mustRow(first), "first submitted remains ready", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(second), "second submitted remains ready", lcBase2, lcTip2)

		e.runWorker()
		lcExpectReady(t, e.mustRow(backfilled), "backfilled submitted ready", lcBase3, lcTip3)
		if got := e.mustRow(approved); !reflect.DeepEqual(got, beforeApproved) {
			t.Errorf("approved row after worker run = %+v, want unchanged %+v", got, beforeApproved)
		}
	})
}

// TestChangeLifecycleConcurrentWorker checks in-flight calculations do not
// overwrite a concurrent correction or deletion.
func TestChangeLifecycleConcurrentWorker(t *testing.T) {
	t.Parallel()

	t.Run("correction during calculation is not overwritten", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		e.resolveCommits(map[string]string{"7654321": lcBase2, lcBase2: lcBase2, lcBase1: lcBase1, lcTip1: lcTip1})
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return lcIdentity(base, tip), nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(t.Context()) }()
		changeWaitSignal(t, "calculator call", entered)
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		e.correctOK("architect-a", map[string]any{
			"event": int64(submitted), "why": "fix base", "base": "7654321",
		})
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("change worker run: %v", err)
		}
		lcExpectPendingAt(t, e.mustRow(submitted), "row after stale result", at)
		if got := len(e.identified(0)); got != 0 {
			t.Errorf("event-identified changes after stale result = %d, want 0", got)
		}
		e.calc.set(nil)
		e.runWorker()
		lcExpectReady(t, e.mustRow(submitted), "row after recompute", lcBase2, lcTip1)
		if got := len(e.identified(0)); got != 1 {
			t.Errorf("event-identified changes after recompute = %d, want 1", got)
		}
	})

	t.Run("deletion during calculation is not overwritten", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return lcIdentity(base, tip), nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(t.Context()) }()
		changeWaitSignal(t, "calculator call", entered)
		e.f.clock.Advance(time.Minute)
		e.deleteEvent(submitted, "submission recorded by mistake")
		if got := e.rowCount(submitted); got != 0 {
			t.Fatalf("change rows after delete = %d, want 0", got)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("change worker run: %v", err)
		}
		if got := e.rowCount(submitted); got != 0 {
			t.Errorf("change rows after stale result = %d, want 0", got)
		}
		if got := len(e.identified(0)); got != 0 {
			t.Errorf("event-identified changes after deleted event = %d, want 0", got)
		}
	})
}

// TestChangeLifecycleRollback checks identity row writes roll back with the
// event record, correction or deletion that owns them.
func TestChangeLifecycleRollback(t *testing.T) {
	t.Parallel()

	t.Run("event creation rollback leaves no half rows", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		input := ledgerRecordInput{
			Items:  []string{fmt.Sprint(unit)},
			Event:  EventSubmitted,
			Commit: "abcdef1",
			Base:   "1234567",
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.f.call(t, "architect-a", "record", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("record status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		events := e.events(unit)
		if len(events) != 2 || events[1].Event != EventSubmitted {
			t.Fatalf("events after record = %+v, want created and submitted", events)
		}
		if got := e.totalRows(); got != 1 {
			t.Fatalf("event_changes rows after record = %d, want 1", got)
		}
		lcExpectPendingAt(t, e.mustRow(events[1].ID), "recorded submitted", events[1].At)
	})

	t.Run("correction rollback keeps rows whole", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(submitted), "initial submitted", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved), "initial approved", lcBase1, lcTip1)
		e.resolveCommits(map[string]string{"7654321": lcBase2, lcBase2: lcBase2, lcBase1: lcBase1, lcTip1: lcTip1})
		input := map[string]any{"event": int64(submitted), "why": "fix base", "base": "7654321"}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.f.call(t, "architect-a", "correct", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("correct status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		at := e.f.clock.Now()
		lcExpectPendingAt(t, e.mustRow(submitted), "corrected submitted", at)
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
	})

	t.Run("delete rollback keeps rows whole", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		e.runWorker()
		lcExpectReady(t, e.mustRow(submitted), "initial submitted", lcBase1, lcTip1)
		lcExpectReady(t, e.mustRow(approved), "initial approved", lcBase1, lcTip1)
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		input := map[string]any{"event": int64(submitted), "reason": "submission recorded by mistake"}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.f.call(t, "architect-a", "delete", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("delete status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		if got := e.rowCount(submitted); got != 0 {
			t.Errorf("change rows for deleted submitted = %d, want 0", got)
		}
		lcExpectPendingAt(t, e.mustRow(approved), "reset approved", at)
		row := e.events(unit)
		if len(row) != 3 || row[1].ID != submitted || row[1].DeletedAt == nil {
			t.Errorf("events after delete = %+v, want submitted soft-deleted", row)
		}
	})
}

// TestChangeStreamLifecycle checks terminal identity changes emit
// event-identified once with the expected fields and wake subscribers.
func TestChangeStreamLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("retryable failure is silent and ready emits once", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		baseline := e.lastSeq()
		sub := e.f.svc.Subscribe()
		var calls int
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			calls++
			if calls == 1 {
				return external.ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "unavailable")
			}
			return lcIdentity(base, tip), nil
		})
		at0 := e.f.clock.Now()
		e.runWorker()
		row := e.mustRow(submitted)
		if row.State != ChangeUnavailable || row.Base != "" || row.Tip != "" ||
			row.Version != 0 || row.Rules != "" || row.ObjectFormat != "" ||
			row.Digest != "" || row.Files != 0 || row.UpdatedAt != formatChangeUpdatedAt(at0) {
			t.Errorf("unavailable row = %+v, want cleared unavailable at %v", row, at0)
		}
		if got := len(e.identified(baseline)); got != 0 {
			t.Errorf("event-identified changes after retryable failure = %d, want 0", got)
		}
		lcNoSignal(t, sub)

		e.f.clock.Advance(changeRetryBackoff)
		at1 := e.f.clock.Now()
		e.runWorker()
		lcExpectReady(t, e.mustRow(submitted), "ready after retry", lcBase1, lcTip1)
		changes := e.identified(baseline)
		if len(changes) != 1 {
			t.Fatalf("event-identified changes = %+v, want one", changes)
		}
		change := changes[0]
		if change.Seq != baseline+1 || change.Project != e.project || change.Item != unit ||
			change.Kind != ChangeEventIdentified || change.Ref != int64(submitted) ||
			!change.At.Equal(at1) || change.By != 0 {
			t.Errorf("event-identified change = %+v, want seq %d project %d item %d ref %d at %v",
				change, baseline+1, e.project, unit, submitted, at1)
		}
		var data changeIdentifiedData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding event-identified data %s: %v", change.Data, err)
		}
		if data.EventID != submitted || string(change.Data) != fmt.Sprintf(`{"event_id":%d}`, submitted) {
			t.Errorf("event-identified data = %s, want event_id %d", change.Data, submitted)
		}
		lcSignal(t, sub)

		callsBefore := calls
		e.runWorker()
		if got := calls; got != callsBefore {
			t.Errorf("identical rerun called calculator %d times, want 0", got-callsBefore)
		}
		if got := len(e.identified(baseline)); got != 1 {
			t.Errorf("event-identified changes after identical rerun = %d, want 1", got)
		}
		lcNoSignal(t, sub)
	})

	t.Run("no commits emits once", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted})
		baseline := e.lastSeq()
		sub := e.f.svc.Subscribe()
		e.runWorker()
		lcExpectNoCommits(t, e.mustRow(submitted), "no-commits")
		changes := e.identified(baseline)
		if len(changes) != 1 || changes[0].Ref != int64(submitted) || changes[0].Seq != baseline+1 {
			t.Fatalf("event-identified changes = %+v, want one for event %d at seq %d", changes, submitted, baseline+1)
		}
		lcSignal(t, sub)
		e.runWorker()
		if got := len(e.identified(baseline)); got != 1 {
			t.Errorf("event-identified changes after rerun = %d, want 1", got)
		}
		lcNoSignal(t, sub)
	})

	t.Run("terminal unavailable emits once", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		baseline := e.lastSeq()
		sub := e.f.svc.Subscribe()
		calcs := 0
		e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
			calcs++
			return external.ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "invalid")
		})
		e.runWorker()
		row := e.mustRow(submitted)
		if row.State != ChangeUnavailable || !isInvalidArgumentDigest(row.Digest) {
			t.Fatalf("terminal row = %+v, want unavailable marker", row)
		}
		changes := e.identified(baseline)
		if len(changes) != 1 || changes[0].Ref != int64(submitted) {
			t.Fatalf("event-identified changes = %+v, want one for event %d", changes, submitted)
		}
		lcSignal(t, sub)
		e.f.clock.Advance(time.Minute)
		e.runWorker()
		if calcs != 1 {
			t.Errorf("calculator calls after terminal retry = %d, want 1", calcs)
		}
		if got := len(e.identified(baseline)); got != 1 {
			t.Errorf("event-identified changes after terminal retry = %d, want 1", got)
		}
		lcNoSignal(t, sub)
	})

	t.Run("correction wakes worker and emits terminal change", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: lcTip1, Base: lcBase1})
		e.runWorker()
		e.resolveCommits(map[string]string{"7654321": lcBase2, lcBase2: lcBase2, lcBase1: lcBase1, lcTip1: lcTip1})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "worker idle before correction", e.f.svc.Idle)
		baseline := e.lastSeq()
		e.f.clock.Advance(time.Minute)
		e.correctOK("architect-a", map[string]any{
			"event": int64(submitted), "why": "fix base", "base": "7654321",
		})
		changeWaitFor(t, "corrected row ready", func() bool {
			row, ok := e.row(submitted)
			return ok && row.State == ChangeReady && row.Base == lcBase2
		})
		changes := e.identified(baseline)
		if len(changes) != 1 || changes[0].Ref != int64(submitted) {
			t.Fatalf("event-identified changes after correction = %+v, want one for event %d", changes, submitted)
		}
		changeWaitFor(t, "worker idle after correction", e.f.svc.Idle)
	})
}
