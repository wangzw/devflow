package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const waitGateTimeout = 30 * time.Second

// waitGateClock blocks the next Now call after arm until releaseWait, so a
// test can hold a recording time captured before another write commits.
type waitGateClock struct {
	base *testclock.Clock

	mu      sync.Mutex
	armed   bool
	entered chan time.Time
	release chan struct{}
}

func newWaitGateClock(base *testclock.Clock) *waitGateClock {
	return &waitGateClock{base: base}
}

func (c *waitGateClock) Now() time.Time {
	at := c.base.Now()
	c.mu.Lock()
	if !c.armed {
		c.mu.Unlock()
		return at
	}
	c.armed = false
	entered, release := c.entered, c.release
	c.mu.Unlock()
	entered <- at
	<-release
	return at
}

func (c *waitGateClock) After(d time.Duration) <-chan time.Time {
	return c.base.After(d)
}

func (c *waitGateClock) arm() {
	c.mu.Lock()
	c.armed = true
	c.entered = make(chan time.Time, 1)
	c.release = make(chan struct{})
	c.mu.Unlock()
}

func (c *waitGateClock) waitEntered(t *testing.T) time.Time {
	t.Helper()
	c.mu.Lock()
	entered := c.entered
	c.mu.Unlock()
	select {
	case at := <-entered:
		return at
	case <-time.After(waitGateTimeout):
		t.Fatal("timed out waiting for a recording time to be captured")
		return time.Time{}
	}
}

func (c *waitGateClock) releaseWait() {
	c.mu.Lock()
	release := c.release
	c.mu.Unlock()
	close(release)
}

func waitGateResult[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(waitGateTimeout):
		t.Fatal("timed out waiting for the concurrent call to finish")
		var zero T
		return zero
	}
}

// TestWaitEventsStaleRecordingTimeEndsWaitsAfterStart checks that ending waits
// automatically never stores an ended_at earlier than the wait's started_at
// when the event's recording time was captured before the wait was committed.
func TestWaitEventsStaleRecordingTimeEndsWaitsAfterStart(t *testing.T) {
	t.Parallel()

	t.Run("record started", func(t *testing.T) {
		t.Parallel()
		e := newShowEnv(t)
		gate := newWaitGateClock(e.f.clock)
		e.f.svc.clock = gate
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]

		gate.arm()
		type recordResult struct {
			out ledgerRecordOutput
			err error
		}
		done := make(chan recordResult, 1)
		ctx := withSession(t.Context(), "engineer-1")
		go func() {
			out, err := e.f.svc.recordEvents(ctx, ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)},
				Event: EventStarted,
			})
			done <- recordResult{out: out, err: err}
		}()
		oldAt := gate.waitEntered(t)

		e.f.clock.Advance(time.Minute)
		startedAt := e.f.clock.Now()
		if !oldAt.Before(startedAt) {
			t.Fatalf("old recording time %v is not before wait start %v", oldAt, startedAt)
		}
		started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "waiting for load",
		})
		if !started.Wait.StartedAt.Equal(startedAt) {
			t.Fatalf("wait started_at = %v, want %v", started.Wait.StartedAt, startedAt)
		}

		gate.releaseWait()
		res := waitGateResult(t, done)
		if res.err != nil {
			t.Fatalf("record with stale recording time: %v", res.err)
		}
		if len(res.out.Records) != 1 || !res.out.Records[0].At.Equal(oldAt) {
			t.Fatalf("record results = %+v, want event at %v", res.out.Records, oldAt)
		}
		wait := weWait(t, e, WaitID(started.Wait.ID))
		if !wait.StartedAt.Equal(startedAt) {
			t.Errorf("stored started_at = %v, want %v", wait.StartedAt, startedAt)
		}
		weAssertServiceEnded(t, "started after stale recording time", wait, startedAt)
		if wait.EndedAt.Before(wait.StartedAt) {
			t.Errorf("ended_at %v is earlier than started_at %v", wait.EndedAt, wait.StartedAt)
		}
	})

	t.Run("delete reopened", func(t *testing.T) {
		t.Parallel()
		e := newShowEnv(t)
		gate := newWaitGateClock(e.f.clock)
		e.f.svc.clock = gate
		unit := wtUnit(t, e, "engineer-1", "Reopened unit",
			EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded)
		recReopen := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "reopened",
			"note":  "continue work",
		})
		reopenID := recReopen.Records[0].EventID

		gate.arm()
		done := make(chan error, 1)
		ctx := withSession(t.Context(), "engineer-1")
		go func() {
			_, err := e.f.svc.deleteEvent(ctx, ledgerDeleteInput{
				Event:  int64(reopenID),
				Reason: "still landed",
			})
			done <- err
		}()
		oldAt := gate.waitEntered(t)

		e.f.clock.Advance(time.Minute)
		startedAt := e.f.clock.Now()
		if !oldAt.Before(startedAt) {
			t.Fatalf("old recording time %v is not before wait start %v", oldAt, startedAt)
		}
		started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitAnswer, "waited_session": "architect", "reason": "unit answer",
		})
		if !started.Wait.StartedAt.Equal(startedAt) {
			t.Fatalf("wait started_at = %v, want %v", started.Wait.StartedAt, startedAt)
		}

		gate.releaseWait()
		if err := waitGateResult(t, done); err != nil {
			t.Fatalf("delete with stale recording time: %v", err)
		}
		wait := weWait(t, e, WaitID(started.Wait.ID))
		weAssertServiceEnded(t, "deleted reopened after stale recording time", wait, startedAt)
		if wait.EndedAt.Before(wait.StartedAt) {
			t.Errorf("ended_at %v is earlier than started_at %v", wait.EndedAt, wait.StartedAt)
		}
		if shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)}); shown.Item.Status != "Landed" {
			t.Errorf("unit status after delete = %q, want Landed", shown.Item.Status)
		}
	})

	t.Run("service landing", func(t *testing.T) {
		t.Parallel()
		e := newShowEnv(t)
		gate := newWaitGateClock(e.f.clock)
		e.f.svc.clock = gate
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		boardedID := e.event("engineer-1", newEvent{
			Item:   unit,
			Event:  EventBoarded,
			Commit: weCommit,
			Base:   weBase,
			Branch: "segment/waits",
		})

		gate.arm()
		done := make(chan error, 1)
		go func() {
			done <- e.f.svc.landing.registerLanded(t.Context(), landingCandidate{
				item:    unit,
				project: e.app,
				boarded: boardedID,
				commit:  weCommit,
			}, weCommit)
		}()
		oldAt := gate.waitEntered(t)

		e.f.clock.Advance(time.Minute)
		startedAt := e.f.clock.Now()
		if !oldAt.Before(startedAt) {
			t.Fatalf("old recording time %v is not before wait start %v", oldAt, startedAt)
		}
		started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitAnswer, "waited_session": "architect", "reason": "unit answer",
		})
		if !started.Wait.StartedAt.Equal(startedAt) {
			t.Fatalf("wait started_at = %v, want %v", started.Wait.StartedAt, startedAt)
		}

		gate.releaseWait()
		if err := waitGateResult(t, done); err != nil {
			t.Fatalf("service landing with stale recording time: %v", err)
		}
		wait := weWait(t, e, WaitID(started.Wait.ID))
		weAssertServiceEnded(t, "service landing after stale recording time", wait, startedAt)
		if wait.EndedAt.Before(wait.StartedAt) {
			t.Errorf("ended_at %v is earlier than started_at %v", wait.EndedAt, wait.StartedAt)
		}
		if shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)}); shown.Item.Status != "Landed" {
			t.Errorf("unit status after service landing = %q, want Landed", shown.Item.Status)
		}
	})
}

// TestEndWaitStaleRecordingTimeNeverPredatesStart checks that a session ending
// a wait recorded after the end request captured its recording time stores an
// ended_at no earlier than started_at, while still rejecting an occurred_at
// earlier than the wait's start.
func TestEndWaitStaleRecordingTimeNeverPredatesStart(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	gate := newWaitGateClock(e.f.clock)
	e.f.svc.clock = gate
	unit := wtUnit(t, e, "engineer-1", "Unit")
	other := wtUnit(t, e, "engineer-1", "Sentinel unit")
	sentinel := weStartWait(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(other), "kind": WaitLoad, "reason": "sentinel",
	})
	targetID := sentinel.ID + 1
	ctx := withSession(t.Context(), "engineer-1")
	type endResult struct {
		out ledgerEndWaitOutput
		err error
	}

	gate.arm()
	done := make(chan endResult, 1)
	go func() {
		out, err := e.f.svc.endWait(ctx, ledgerEndWaitInput{Wait: int64(targetID)})
		done <- endResult{out: out, err: err}
	}()
	oldAt := gate.waitEntered(t)
	e.f.clock.Advance(time.Minute)
	startedAt := e.f.clock.Now()
	if !oldAt.Before(startedAt) {
		t.Fatalf("old recording time %v is not before wait start %v", oldAt, startedAt)
	}
	started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "stale end",
	})
	if started.Wait.ID != int64(targetID) {
		t.Fatalf("new wait ID = %d, want predicted %d", started.Wait.ID, targetID)
	}
	gate.releaseWait()
	res := waitGateResult(t, done)
	if res.err != nil {
		t.Fatalf("end_wait with stale recording time: %v", res.err)
	}
	if res.out.Duplicate || res.out.Wait.EndedAt == nil || !res.out.Wait.EndedAt.Equal(startedAt) {
		t.Fatalf("end_wait result = %+v, want ended_at %v", res.out, startedAt)
	}
	wait := weWait(t, e, targetID)
	if !wait.StartedAt.Equal(startedAt) || !wait.EndedAt.Equal(startedAt) ||
		wait.EndedAt.Before(wait.StartedAt) ||
		wait.EndedBy != e.sid("engineer-1") || wait.EndedHow != "self" || !wait.EndOccurredAt.IsZero() {
		t.Errorf("wait after stale end = %+v, want self end at %v", wait, startedAt)
	}

	// An explicit occurred_at earlier than the wait start is still rejected,
	// even when the end request captured its recording time before the wait.
	nextID := targetID + 1
	occurredEarly := e.f.clock.Now()
	gate.arm()
	done2 := make(chan endResult, 1)
	go func() {
		out, err := e.f.svc.endWait(ctx, ledgerEndWaitInput{
			Wait:       int64(nextID),
			OccurredAt: occurredEarly.Format(time.RFC3339),
		})
		done2 <- endResult{out: out, err: err}
	}()
	oldAt2 := gate.waitEntered(t)
	e.f.clock.Advance(time.Minute)
	startedAt2 := e.f.clock.Now()
	if !oldAt2.Before(startedAt2) {
		t.Fatalf("second old recording time %v is not before wait start %v", oldAt2, startedAt2)
	}
	second, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "rejected stale end",
	})
	if second.Wait.ID != int64(nextID) {
		t.Fatalf("second wait ID = %d, want predicted %d", second.Wait.ID, nextID)
	}
	gate.releaseWait()
	rejected := waitGateResult(t, done2)
	if rejected.err == nil {
		t.Fatalf("end_wait accepted occurred_at %v earlier than start %v", occurredEarly, startedAt2)
	}
	if code, ok := apperr.CodeOf(rejected.err); !ok || code != apperr.InvalidArgument {
		t.Fatalf("early occurred_at error = %v, want code %q", rejected.err, apperr.InvalidArgument)
	}
	if !strings.Contains(rejected.err.Error(), "earlier than the start") {
		t.Errorf("early occurred_at error = %v, want start time rejection", rejected.err)
	}
	weAssertOpen(t, "wait after rejected stale end", weWait(t, e, nextID))
}

// TestUpdateParentToEndedUnitEndsWaits checks REQ-ledger-075: moving a work
// item under an ended unit ends all waits on that work item in the update
// transaction while leaving waits on other items open.
func TestUpdateParentToEndedUnitEndsWaits(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	endedUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Ended unit"})[0]
	weRecord(t, e, "engineer-1", map[string]any{
		"items": []string{fmt.Sprint(endedUnit)},
		"event": "completed",
	})
	activeUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Active unit"})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work", "parent": fmt.Sprint(activeUnit),
	})[0]
	other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other unit"})[0]

	workIDs := weStartAllWaitKinds(t, e, "engineer-1", work, other)
	otherWait := weStartWait(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(other), "kind": WaitAnswer, "waited_session": "architect", "reason": "other answer",
	})
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	res := e.f.call(t, "engineer-1", "ledger.update", map[string]any{
		"item":   fmt.Sprint(work),
		"parent": fmt.Sprint(endedUnit),
	})
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.update status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var updated ledgerListItem
	if err := json.Unmarshal(res.Body, &updated); err != nil {
		t.Fatalf("decoding ledger.update response %s: %v", res.Body, err)
	}
	if updated.Parent == nil || *updated.Parent != int64(endedUnit) {
		t.Fatalf("updated parent = %v, want %d", updated.Parent, endedUnit)
	}
	for kind, id := range workIDs {
		weAssertServiceEnded(t, "moved work item wait "+kind, weWait(t, e, WaitID(id)), at)
	}
	weAssertOpen(t, "wait on other item after work item move", weWait(t, e, otherWait.ID))
	if got := wtWaitCount(t, e); got != 5 {
		t.Errorf("wait count = %d, want 5 waits", got)
	}
}
