package ledger

import (
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"
)

func timingTestTime(minute int) time.Time {
	return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func timingTestEvent(id EventID, minute int, ev Event) bookEvent {
	return bookEvent{ID: id, At: timingTestTime(minute), Event: ev}
}

func timingTestCheck(t *testing.T, got, want []eventDuration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("durationsOf() = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("durationsOf()[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestTimingDurationsOfStatusChanges checks which events write durations and
// how re-dispatches and non-status-changing events are skipped.
func TestTimingDurationsOfStatusChanges(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		timingTestEvent(3, 2, EventReplanned),
		timingTestEvent(4, 3, EventStarted),
		timingTestEvent(5, 4, EventDispatched),
		timingTestEvent(6, 5, EventSubmitted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: 2 * time.Minute, At: timingTestTime(3)},
		{Name: "started..submitted", Value: 2 * time.Minute, At: timingTestTime(5)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		timingTestEvent(3, 2, EventStarted),
		timingTestEvent(4, 3, EventDispatched),
		timingTestEvent(5, 4, EventSubmitted),
	}
	want = []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: 2 * time.Minute, At: timingTestTime(4)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfBackfill checks that backfilled events write no duration
// and do not alter durations written for earlier events.
func TestTimingDurationsOfBackfill(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventStarted),
		{ID: 4, At: timingTestTime(2), Event: EventApproved, Backfilled: true},
		timingTestEvent(3, 3, EventSubmitted),
		timingTestEvent(5, 4, EventReturned),
	}
	want := []eventDuration{
		{Name: "created..started", Value: time.Minute, At: timingTestTime(1)},
		{Name: "started..submitted", Value: 2 * time.Minute, At: timingTestTime(3)},
		{Name: "submitted..returned", Value: time.Minute, At: timingTestTime(4)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 2, At: timingTestTime(1), Event: EventApproved, Backfilled: true},
		timingTestEvent(3, 2, EventStarted),
		timingTestEvent(4, 3, EventSubmitted),
	}
	want = []eventDuration{
		{Name: "started..submitted", Value: time.Minute, At: timingTestTime(3)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfStatusOnlySmallerIDs checks that status changes and the
// previous event are judged using only events with smaller IDs.
func TestTimingDurationsOfStatusOnlySmallerIDs(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 5, At: timingTestTime(1), Event: EventDispatched, Backfilled: true},
		timingTestEvent(3, 2, EventDispatched),
		timingTestEvent(4, 3, EventStarted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: 2 * time.Minute, At: timingTestTime(2)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(3)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 5, At: timingTestTime(1), Event: EventDispatched, Backfilled: true},
		timingTestEvent(3, 2, EventDispatched),
	}
	want = []eventDuration{
		{Name: "created..dispatched", Value: 2 * time.Minute, At: timingTestTime(2)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfDeletedEvents checks that deleting an event merges the
// adjacent segments and that the result matches never recording it.
func TestTimingDurationsOfDeletedEvents(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		{ID: 3, At: timingTestTime(2), Event: EventStarted, Deleted: true},
		timingTestEvent(4, 3, EventSubmitted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..submitted", Value: 2 * time.Minute, At: timingTestTime(3)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 2, At: timingTestTime(1), Event: EventDispatched, Deleted: true},
		timingTestEvent(3, 2, EventStarted),
		timingTestEvent(4, 3, EventSubmitted),
	}
	want = []eventDuration{
		{Name: "created..started", Value: 2 * time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: time.Minute, At: timingTestTime(3)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfBackfillThenDelete checks that deleting another event
// after a backfill keeps the durations already written.
func TestTimingDurationsOfBackfillThenDelete(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 2, At: timingTestTime(1), Event: EventDispatched, Deleted: true},
		timingTestEvent(3, 2, EventStarted),
		{ID: 5, At: timingTestTime(2), Event: EventApproved, Backfilled: true},
		timingTestEvent(4, 3, EventSubmitted),
		timingTestEvent(6, 4, EventReturned),
	}
	want := []eventDuration{
		{Name: "created..started", Value: 2 * time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: time.Minute, At: timingTestTime(3)},
		{Name: "submitted..returned", Value: time.Minute, At: timingTestTime(4)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfBackfilledDispatch checks that with order 1 created,
// 3 backfilled dispatched, 2 dispatched, 4 started, event 4 takes its previous
// changed event from the backfilled dispatch and writes no duration, while
// event 2 keeps its duration.
func TestTimingDurationsOfBackfilledDispatch(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 3, At: timingTestTime(1), Event: EventDispatched, Backfilled: true},
		timingTestEvent(2, 2, EventDispatched),
		timingTestEvent(4, 3, EventStarted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: 2 * time.Minute, At: timingTestTime(2)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 3, At: timingTestTime(1), Event: EventDispatched, Backfilled: true},
		timingTestEvent(2, 2, EventDispatched),
		timingTestEvent(4, 3, EventStarted),
		{ID: 5, At: timingTestTime(4), Event: EventSubmitted, Deleted: true},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfBackfilledReopen checks that a backfilled reopen earlier
// in book order makes the following dispatch a status change for a later event.
func TestTimingDurationsOfBackfilledReopen(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		{ID: 4, At: timingTestTime(2), Event: EventReopened, Backfilled: true},
		timingTestEvent(3, 3, EventDispatched),
		timingTestEvent(5, 4, EventStarted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(4)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfReDispatchWithBackfill checks re-dispatches with and
// without a backfilled event placed before them in book order.
func TestTimingDurationsOfReDispatchWithBackfill(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 4, At: timingTestTime(1), Event: EventDispatched, Backfilled: true},
		timingTestEvent(2, 2, EventDispatched),
		timingTestEvent(3, 3, EventDispatched),
		timingTestEvent(5, 4, EventStarted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: 2 * time.Minute, At: timingTestTime(2)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		timingTestEvent(3, 2, EventStarted),
		timingTestEvent(4, 3, EventDispatched),
		timingTestEvent(5, 4, EventDispatched),
		timingTestEvent(6, 5, EventSubmitted),
	}
	want = []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: 3 * time.Minute, At: timingTestTime(5)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfDeletedReDispatch checks that deleting a re-dispatch or
// the last event keeps the remaining durations unchanged.
func TestTimingDurationsOfDeletedReDispatch(t *testing.T) {
	t.Parallel()

	events := []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		timingTestEvent(3, 2, EventStarted),
		{ID: 4, At: timingTestTime(3), Event: EventDispatched, Deleted: true},
		timingTestEvent(5, 4, EventSubmitted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: 2 * time.Minute, At: timingTestTime(4)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		timingTestEvent(2, 1, EventDispatched),
		timingTestEvent(3, 2, EventStarted),
		timingTestEvent(4, 3, EventSubmitted),
		{ID: 5, At: timingTestTime(4), Event: EventReturned, Deleted: true},
	}
	want = []eventDuration{
		{Name: "created..dispatched", Value: time.Minute, At: timingTestTime(1)},
		{Name: "dispatched..started", Value: time.Minute, At: timingTestTime(2)},
		{Name: "started..submitted", Value: time.Minute, At: timingTestTime(3)},
	}
	timingTestCheck(t, durationsOf(events), want)
}

// TestTimingDurationsOfRandomMatchesSequential checks that durationsOf agrees
// with registering the undeleted events one by one in ID order.
func TestTimingDurationsOfRandomMatchesSequential(t *testing.T) {
	t.Parallel()

	for _, seed := range []int64{1, 2, 3, 4, 5} {
		seed := seed
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			events := timingRandomEvents(rng)
			got := timingCanonicalDurations(durationsOf(events))
			want := timingCanonicalDurations(timingSequentialDurations(events))
			if len(got) != len(want) {
				t.Fatalf("durationsOf() = %v, sequential = %v", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("dur[%d] = %s, sequential = %s", i, got[i], want[i])
				}
			}
		})
	}
}

func timingRandomEvents(rng *rand.Rand) []bookEvent {
	nextID := EventID(2)
	at := 1
	add := func(events []bookEvent, ev Event, backfilled bool, insertBefore int) []bookEvent {
		event := bookEvent{ID: nextID, At: timingTestTime(at), Event: ev, Backfilled: backfilled}
		nextID++
		at++
		if insertBefore < 0 || insertBefore >= len(events) {
			return append(events, event)
		}
		out := make([]bookEvent, 0, len(events)+1)
		out = append(out, events[:insertBefore]...)
		out = append(out, event)
		out = append(out, events[insertBefore:]...)
		return out
	}
	events := []bookEvent{timingTestEvent(1, 0, EventCreated)}
	events = add(events, EventDispatched, false, -1)
	events = add(events, EventDispatched, true, 1)
	events = add(events, EventStarted, false, -1)
	events = add(events, EventWithdrawn, false, -1)
	events = add(events, EventReopened, true, len(events)-1)
	events = add(events, EventStarted, false, -1)
	events = add(events, EventReplanned, false, -1)
	events = add(events, EventReturned, false, -1)
	kinds := []Event{
		EventDispatched, EventReplanned, EventStarted, EventSubmitted,
		EventReturned, EventApproved, EventUnboarded, EventCompleted,
		EventWithdrawn, EventReopened,
	}
	for steps := 0; steps < 24; steps++ {
		switch op := rng.Intn(10); {
		case op < 6:
			ev := kinds[rng.Intn(len(kinds))]
			events = add(events, ev, false, -1)
		case op < 8:
			if len(events) > 2 {
				ev := kinds[rng.Intn(len(kinds))]
				if rng.Intn(2) == 0 {
					ev = []Event{EventDispatched, EventReopened}[rng.Intn(2)]
				}
				insert := 1 + rng.Intn(len(events)-1)
				events = add(events, ev, true, insert)
			}
		default:
			var candidates []int
			for i, e := range events {
				if e.Event != EventCreated && !e.Deleted {
					candidates = append(candidates, i)
				}
			}
			if len(candidates) > 0 {
				events[candidates[rng.Intn(len(candidates))]].Deleted = true
			}
		}
	}
	return events
}

func timingSequentialDurations(events []bookEvent) []eventDuration {
	ids := make([]EventID, 0, len(events))
	for _, e := range events {
		if !e.Deleted {
			ids = append(ids, e.ID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var out []eventDuration
	for _, id := range ids {
		var target bookEvent
		scope := make([]bookEvent, 0, len(events))
		for _, e := range events {
			if e.Deleted || e.ID > id {
				continue
			}
			scope = append(scope, e)
			if e.ID == id {
				target = e
			}
		}
		if target.Backfilled {
			continue
		}
		changed := statusEvents(scope)
		index := -1
		for i := range scope {
			if scope[i].ID == id {
				index = i
				break
			}
		}
		if index < 0 || !changed[index] {
			continue
		}
		prev := -1
		for i := index - 1; i >= 0; i-- {
			if changed[i] {
				prev = i
				break
			}
		}
		if prev < 0 {
			continue
		}
		name, value, ok := duration(scope[prev], target)
		if !ok {
			continue
		}
		out = append(out, eventDuration{Name: name, Value: value, At: target.At})
	}
	return out
}

func timingCanonicalDurations(durations []eventDuration) []string {
	out := make([]string, len(durations))
	for i, d := range durations {
		out[i] = fmt.Sprintf("%s|%d|%s", d.Name, int64(d.Value), d.At.UTC().Format(time.RFC3339Nano))
	}
	sort.Strings(out)
	return out
}

// TestTimingDurationsOfEdgeCases checks reversed timestamps, empty input and
// events that cannot produce a duration.
func TestTimingDurationsOfEdgeCases(t *testing.T) {
	t.Parallel()

	timingTestCheck(t, durationsOf(nil), nil)

	events := []bookEvent{
		timingTestEvent(1, 10, EventCreated),
		timingTestEvent(2, 5, EventDispatched),
		timingTestEvent(3, 12, EventStarted),
	}
	want := []eventDuration{
		{Name: "created..dispatched", Value: 0, At: timingTestTime(5)},
		{Name: "dispatched..started", Value: 7 * time.Minute, At: timingTestTime(12)},
	}
	timingTestCheck(t, durationsOf(events), want)

	events = []bookEvent{
		timingTestEvent(1, 0, EventCreated),
		{ID: 2, At: timingTestTime(1), Event: EventStarted, Backfilled: true},
		{ID: 3, At: timingTestTime(2), Event: EventStarted, Deleted: true},
		timingTestEvent(4, 3, EventReplanned),
	}
	timingTestCheck(t, durationsOf(events), nil)
}
