package ledger

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func betweenAdvance(e *showEnv, d time.Duration) time.Time {
	e.f.clock.Advance(d)
	return e.f.clock.Now()
}

func betweenDisplay(record EventRecord) time.Time {
	if !record.OccurredAt.IsZero() {
		return record.OccurredAt.UTC()
	}
	return record.At.UTC()
}

func betweenCall(
	t *testing.T,
	e *showEnv,
	from, to time.Time,
	after *Cursor,
	limit int,
) ([]EventRecord, *Cursor) {
	t.Helper()
	records, next, err := e.f.svc.EventsBetween(e.f.db, e.app, from, to, after, limit)
	if err != nil {
		t.Fatalf("EventsBetween(%v, %v, after=%+v, limit=%d): %v", from, to, after, limit, err)
	}
	return records, next
}

func betweenIDs(records []EventRecord) []EventID {
	out := make([]EventID, len(records))
	for i, record := range records {
		out[i] = record.ID
	}
	return out
}

// TestEventsBetweenDisplayTimeOrderingAndRange checks occurrence-time display,
// backfilled placement, [from, to) boundaries, and ordering by display time.
func TestEventsBetweenDisplayTimeOrderingAndRange(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	t0 := e.f.clock.Now()
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "display"})
	created := e.event("architect", newEvent{Item: unit, Event: EventCreated})

	t1 := betweenAdvance(e, 10*time.Minute)
	dispatched := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})

	t2 := betweenAdvance(e, 10*time.Minute)
	startOccurred := t0.Add(5 * time.Minute)
	started := e.event("engineer-1", newEvent{
		Item: unit, Event: EventStarted, Branch: "feature/x",
		OccurredAt: startOccurred, Before: dispatched,
	})

	betweenAdvance(e, 10*time.Minute)
	approvedOccurred := t1.Add(5 * time.Minute)
	approved := e.event("architect", newEvent{Item: unit, Event: EventApproved, OccurredAt: approvedOccurred})

	t4 := betweenAdvance(e, 10*time.Minute)
	replanned := e.event("engineer-1", newEvent{Item: unit, Event: EventReplanned, Note: "plan"})

	t5 := betweenAdvance(e, 10*time.Minute)
	earlyOccurred := t0.Add(-time.Hour)
	early := e.event("engineer-1", newEvent{Item: unit, Event: EventReturned, OccurredAt: earlyOccurred})

	cases := []struct {
		name string
		from time.Time
		to   time.Time
		want []EventID
	}{
		{"occurred before dispatch", t0, t0.Add(time.Minute), []EventID{created}},
		{"backfilled started at occurrence", startOccurred, startOccurred.Add(time.Second), []EventID{started}},
		{"dispatched at from, approved at to", t1, approvedOccurred, []EventID{dispatched}},
		{"approved at from", approvedOccurred, approvedOccurred.Add(time.Second), []EventID{approved}},
		{"event without occurred uses at", t4, t4.Add(time.Second), []EventID{replanned}},
		{"whole range keeps display order", t0, t5, []EventID{created, started, dispatched, approved, replanned}},
		{"occurred before range excludes recorded in range", t5, t5.Add(time.Minute), []EventID{}},
		{"recorded after range includes occurred in range", earlyOccurred, earlyOccurred.Add(time.Second), []EventID{early}},
	}
	for _, tc := range cases {
		records, next := betweenCall(t, e, tc.from, tc.to, nil, 100)
		if got := betweenIDs(records); !slices.Equal(got, tc.want) {
			t.Errorf("%s: IDs = %v, want %v", tc.name, got, tc.want)
		}
		if next != nil {
			t.Errorf("%s: next = %+v, want nil", tc.name, next)
		}
	}

	records, _ := betweenCall(t, e, startOccurred, startOccurred.Add(time.Second), nil, 10)
	if len(records) != 1 {
		t.Fatalf("started window returned %d records, want 1", len(records))
	}
	rec := records[0]
	if rec.ID != started || !rec.At.Equal(t2) || !rec.OccurredAt.Equal(startOccurred) ||
		!rec.Backfilled || rec.Position != 2 {
		t.Errorf("started record = %+v, want at %v occurred %v backfilled position 2", rec, t2, startOccurred)
	}
	records, _ = betweenCall(t, e, t0, t5, nil, 100)
	if len(records) != 5 || records[2].ID != dispatched || records[2].Position != 3 {
		t.Fatalf("range records = %+v, want dispatched recorded at position 3", records)
	}
}

// TestEventsBetweenPaginationAndDeleted checks cursor continuation, ID ties,
// project isolation, page exhaustion, and skipping deleted events.
func TestEventsBetweenPaginationAndDeleted(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	t0 := e.f.clock.Now()
	unitA := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "A"})
	unitB := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "B"})
	webUnit := queryAddItem(t, e.f, itemRow{ProjectID: e.web, Kind: KindUnit, Title: "web"})

	aCreated := e.event("architect", newEvent{Item: unitA, Event: EventCreated})
	bCreated := e.event("architect", newEvent{Item: unitB, Event: EventCreated})
	e.event("web-architect", newEvent{Item: webUnit, Event: EventCreated})

	betweenAdvance(e, 10*time.Minute)
	aDispatched := e.event("architect", newEvent{Item: unitA, Event: EventDispatched, Assignee: e.engineer1})
	bOccurred := t0.Add(30 * time.Second)
	bDispatched := e.event("architect", newEvent{Item: unitB, Event: EventDispatched, OccurredAt: bOccurred})
	deleted := e.event("engineer-1", newEvent{Item: unitA, Event: EventReplanned})
	e.deleteEvent(deleted, "engineer-1", "recorded by mistake")
	bStarted := e.event("engineer-1", newEvent{Item: unitB, Event: EventStarted})

	t2 := betweenAdvance(e, 10*time.Minute)
	aStarted := e.event("engineer-1", newEvent{Item: unitA, Event: EventStarted})

	want := []EventID{aCreated, bCreated, bDispatched, aDispatched, bStarted, aStarted}
	to := t2.Add(time.Minute)

	var got []EventID
	var after *Cursor
	pages := 0
	for {
		records, next := betweenCall(t, e, t0, to, after, 1)
		pages++
		if len(records) != 1 {
			t.Fatalf("page %d returned %d records, want 1", pages, len(records))
		}
		got = append(got, records[0].ID)
		if next == nil {
			break
		}
		if next.ID != records[0].ID || !next.At.Equal(betweenDisplay(records[0])) {
			t.Fatalf("cursor = %+v, want display time %v and ID %d", next, betweenDisplay(records[0]), records[0].ID)
		}
		if next.At.Location() != time.UTC {
			t.Errorf("cursor location = %v, want UTC", next.At.Location())
		}
		after = next
		if pages > len(want) {
			t.Fatal("pagination did not terminate")
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("paginated IDs = %v, want %v", got, want)
	}

	all, next := betweenCall(t, e, t0, to, nil, len(want))
	if next != nil {
		t.Errorf("exact-size page next = %+v, want nil", next)
	}
	if got := betweenIDs(all); !slices.Equal(got, want) {
		t.Errorf("exact-size page IDs = %v, want %v", got, want)
	}

	cur := &Cursor{At: bOccurred, ID: bDispatched}
	rest, next := betweenCall(t, e, t0, to, cur, 10)
	if wantRest := []EventID{aDispatched, bStarted, aStarted}; !slices.Equal(betweenIDs(rest), wantRest) || next != nil {
		t.Errorf("after cursor = %v, next = %+v, want %v and nil", betweenIDs(rest), next, wantRest)
	}
}

// TestEventsBetweenCausesMatchShow checks all cause kinds, exact text and
// deletion flags, empty causes, and that Events/EventsSince leave text empty.
func TestEventsBetweenCausesMatchShow(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	t0 := e.f.clock.Now()
	issueTarget := 44
	targetUnit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "target", Issue: &issueTarget})
	outsideEvent := e.event("engineer-1", newEvent{Item: targetUnit, Event: EventApproved})

	issueDeleted := 9
	deletedUnit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "deleted", Issue: &issueDeleted})
	deletedTarget := e.event("engineer-1", newEvent{Item: deletedUnit, Event: EventSubmitted, Note: "wrong"})
	e.deleteEvent(deletedTarget, "engineer-1", "recorded by mistake")

	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(targetUnit), At: t0, By: e.sidPtr("architect"),
		Source: "user", Question: "Use CSV?", Choice: "yes",
	})
	pendingID := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingDecision, Question: "Deploy?", Context: "ctx",
		RaisedAt: t0, RaisedBy: e.sidPtr("engineer-1"),
	})
	var waitID WaitID
	e.write(func(tx *gorm.DB) error {
		row := waitRow{
			ProjectID: e.app, Kind: WaitLoad, Reason: "tests use all cores",
			StartedAt: t0, StartedBy: e.engineer1,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		waitID = row.ID
		return nil
	})

	tMid := betweenAdvance(e, 10*time.Minute)
	workUnit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "causes"})
	e.event("engineer-1", newEvent{Item: workUnit, Event: EventCreated})

	betweenAdvance(e, time.Minute)
	causes := []Cause{
		{Kind: causeKindDecision, ID: int64(decisionID)},
		{Kind: causeKindEvent, ID: int64(outsideEvent)},
		{Kind: causeKindPending, ID: int64(pendingID)},
		{Kind: causeKindWait, ID: int64(waitID)},
		{Kind: causeKindEvent, ID: int64(deletedTarget)},
	}
	started := e.event("engineer-1", newEvent{
		Item: workUnit, Event: EventStarted, Branch: "feature/x", Causes: causes,
	})
	betweenAdvance(e, 30*time.Second)
	plain := e.event("engineer-1", newEvent{Item: workUnit, Event: EventReplanned, Note: "no cause"})

	from := tMid.Add(time.Second)
	to := tMid.Add(5 * time.Minute)
	records, _ := betweenCall(t, e, from, to, nil, 10)
	if got := betweenIDs(records); !slices.Equal(got, []EventID{started, plain}) {
		t.Fatalf("EventsBetween IDs = %v, want %v", got, []EventID{started, plain})
	}
	gotStart := records[0]
	if gotStart.Causes == nil || len(gotStart.Causes) != len(causes) {
		t.Fatalf("started causes = %#v, want %d", gotStart.Causes, len(causes))
	}
	wantTexts := []string{
		fmt.Sprintf("Decision %d (example/app): Use CSV?", decisionID),
		fmt.Sprintf("Unit %d (example/app#44) Approved", targetUnit),
		fmt.Sprintf("Pending %d (example/app): Deploy?", pendingID),
		fmt.Sprintf("Wait %d: load, tests use all cores", waitID),
		fmt.Sprintf("Unit %d (example/app#9) Submitted", deletedUnit),
	}
	wantDeleted := []bool{false, false, false, false, true}
	for i, cause := range gotStart.Causes {
		if cause.Kind != causes[i].Kind || cause.ID != causes[i].ID ||
			cause.Text != wantTexts[i] || cause.Deleted != wantDeleted[i] {
			t.Errorf("cause[%d] = %+v, want kind %s id %d text %q deleted %v",
				i, cause, causes[i].Kind, causes[i].ID, wantTexts[i], wantDeleted[i])
		}
	}
	if records[1].Causes == nil || len(records[1].Causes) != 0 {
		t.Errorf("plain causes = %#v, want non-nil empty", records[1].Causes)
	}

	shown := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(workUnit), 10)})
	var shownStart *ledgerEvent
	for i := range shown.Events {
		if shown.Events[i].ID == int64(started) {
			shownStart = &shown.Events[i]
		}
	}
	if shownStart == nil {
		t.Fatalf("ledger.show did not return started event %d", started)
	}
	if len(shownStart.Causes) != len(gotStart.Causes) {
		t.Fatalf("show causes = %+v, EventsBetween causes = %+v", shownStart.Causes, gotStart.Causes)
	}
	for i, shownCause := range shownStart.Causes {
		if shownCause.Kind != gotStart.Causes[i].Kind || shownCause.ID != gotStart.Causes[i].ID ||
			shownCause.Text != gotStart.Causes[i].Text || shownCause.Deleted != gotStart.Causes[i].Deleted {
			t.Errorf("cause[%d] differs from ledger.show: show %+v, EventsBetween %+v",
				i, shownCause, gotStart.Causes[i])
		}
	}

	events, err := e.f.svc.Events(e.f.db, workUnit)
	if err != nil {
		t.Fatalf("Events(%d): %v", workUnit, err)
	}
	var plainEventsRecord *EventRecord
	for i := range events {
		if events[i].ID == started {
			plainEventsRecord = &events[i]
		}
	}
	if plainEventsRecord == nil || len(plainEventsRecord.Causes) != len(causes) {
		t.Fatalf("Events causes = %+v, want %d causes", plainEventsRecord, len(causes))
	}
	for i, cause := range plainEventsRecord.Causes {
		if cause.Kind != causes[i].Kind || cause.ID != causes[i].ID || cause.Text != "" || cause.Deleted {
			t.Errorf("Events cause[%d] = %+v, want only kind and ID", i, cause)
		}
	}
	since, err := e.f.svc.EventsSince(e.f.db, e.app, []Event{EventStarted}, tMid)
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(since) != 1 || since[0].ID != started {
		t.Fatalf("EventsSince = %+v, want started event %d", since, started)
	}
	for i, cause := range since[0].Causes {
		if cause.Kind != causes[i].Kind || cause.ID != causes[i].ID || cause.Text != "" || cause.Deleted {
			t.Errorf("EventsSince cause[%d] = %+v, want only kind and ID", i, cause)
		}
	}
}

// TestEventsBetweenCorrectedAtAndPosition checks latest correction time and
// position on Events, EventsSince, and EventsBetween.
func TestEventsBetweenCorrectedAtAndPosition(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	t0 := e.f.clock.Now()
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "corrected"})
	created := e.event("architect", newEvent{Item: unit, Event: EventCreated})
	t1 := betweenAdvance(e, time.Minute)
	dispatched := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	t2 := betweenAdvance(e, time.Minute)
	submitted := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abc1234"})
	betweenAdvance(e, time.Minute)
	e.correct("engineer-1", map[string]any{
		"event": int64(submitted), "why": "clarify reason", "reason": "ready for review",
	})
	firstCorrection := e.f.clock.Now()
	betweenAdvance(e, time.Minute)
	e.correct("architect", map[string]any{
		"event": int64(submitted), "why": "clarify note", "note": "submitted for review",
	})
	secondCorrection := e.f.clock.Now()
	olderCorrection := firstCorrection.Add(-time.Hour)
	correctedBy := e.engineer1
	e.write(func(tx *gorm.DB) error {
		row := correctionRow{
			ProjectID: e.app, EventID: showEventPtr(submitted), At: olderCorrection,
			By: &correctedBy, Why: "older record", Before: "{}",
		}
		return tx.Create(&row).Error
	})
	t5 := betweenAdvance(e, time.Minute)
	started := e.event("engineer-1", newEvent{
		Item: unit, Event: EventStarted, Branch: "feature/x", Before: submitted,
	})
	_ = t2

	events, err := e.f.svc.Events(e.f.db, unit)
	if err != nil {
		t.Fatalf("Events(%d): %v", unit, err)
	}
	wantPositions := map[EventID]int{created: 1, dispatched: 2, started: 3, submitted: 4}
	for _, record := range events {
		if want, ok := wantPositions[record.ID]; !ok || record.Position != want {
			t.Errorf("Events record %d position = %d, want %d (present=%v)", record.ID, record.Position, want, ok)
		}
		if record.ID == submitted {
			if !record.CorrectedAt.Equal(secondCorrection) {
				t.Errorf("Events CorrectedAt = %v, want %v", record.CorrectedAt, secondCorrection)
			}
		} else if !record.CorrectedAt.IsZero() {
			t.Errorf("Events record %d CorrectedAt = %v, want zero", record.ID, record.CorrectedAt)
		}
	}

	records, _ := betweenCall(t, e, t0.Add(-time.Minute), t5.Add(time.Minute), nil, 10)
	if len(records) != 4 {
		t.Fatalf("EventsBetween returned %d records, want 4", len(records))
	}
	for _, record := range records {
		if want := wantPositions[record.ID]; record.Position != want {
			t.Errorf("EventsBetween record %d position = %d, want %d", record.ID, record.Position, want)
		}
		if record.ID == submitted {
			if !record.CorrectedAt.Equal(secondCorrection) {
				t.Errorf("EventsBetween CorrectedAt = %v, want %v", record.CorrectedAt, secondCorrection)
			}
		} else if !record.CorrectedAt.IsZero() {
			t.Errorf("EventsBetween record %d CorrectedAt = %v, want zero", record.ID, record.CorrectedAt)
		}
	}

	since, err := e.f.svc.EventsSince(e.f.db, e.app, []Event{EventSubmitted}, time.Time{})
	if err != nil {
		t.Fatalf("EventsSince: %v", err)
	}
	if len(since) != 1 || since[0].ID != submitted || since[0].Position != 4 ||
		!since[0].CorrectedAt.Equal(secondCorrection) {
		t.Errorf("EventsSince submitted = %+v, want position 4 corrected %v", since, secondCorrection)
	}
	_ = t1
}

// TestContentSnapshotSkipsEventCorrections checks ContentSnapshot neither
// queries corrections nor fills CorrectedAt, while Events still fills it.
func TestContentSnapshotSkipsEventCorrections(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "snapshot"})
	e.event("architect", newEvent{Item: unit, Event: EventCreated})
	submitted := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abc1234"})
	e.correct("engineer-1", map[string]any{
		"event": int64(submitted), "why": "clarify reason", "reason": "ready for review",
	})
	correctedAt := e.f.clock.Now()

	corrections := 0
	const callbackName = "ledger-test-count-corrections"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "corrections" {
			corrections++
		}
	}); err != nil {
		t.Fatalf("registering corrections count: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing corrections count: %v", err)
		}
	})

	items, events, err := e.f.svc.ContentSnapshot(e.f.db, e.app, 0)
	if err != nil {
		t.Fatalf("ContentSnapshot: %v", err)
	}
	if corrections != 0 {
		t.Errorf("ContentSnapshot queried corrections %d times, want 0", corrections)
	}
	if len(items) != 1 || items[0].ID != unit {
		t.Fatalf("ContentSnapshot items = %+v, want only item %d", items, unit)
	}
	records := events[unit]
	if len(records) != 2 || records[0].Event != EventCreated || records[1].ID != submitted {
		t.Fatalf("ContentSnapshot events = %+v, want created and submitted %d", records, submitted)
	}
	for _, record := range records {
		if !record.CorrectedAt.IsZero() {
			t.Errorf("ContentSnapshot record %d CorrectedAt = %v, want zero", record.ID, record.CorrectedAt)
		}
	}

	external, err := e.f.svc.Events(e.f.db, unit)
	if err != nil {
		t.Fatalf("Events(%d): %v", unit, err)
	}
	if corrections != 1 {
		t.Errorf("Events queried corrections %d times, want 1", corrections)
	}
	var gotSubmitted *EventRecord
	for i := range external {
		if external[i].ID == submitted {
			gotSubmitted = &external[i]
		}
	}
	if gotSubmitted == nil || !gotSubmitted.CorrectedAt.Equal(correctedAt) {
		t.Errorf("Events submitted = %+v, want CorrectedAt %v", gotSubmitted, correctedAt)
	}
}

// TestStatusAtStatesOrderAndBoundaries checks established, ended, withdrawn,
// reopened, partial, boundary, recorded-later and ordering behavior.
func TestStatusAtStatesOrderAndBoundaries(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	atT := base.Add(35 * time.Minute)

	openBefore := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "open"})
	e.event("architect", newEvent{Item: openBefore, Event: EventCreated})
	t1 := betweenAdvance(e, time.Minute)
	e.event("architect", newEvent{Item: openBefore, Event: EventDispatched, Assignee: e.engineer1})
	betweenAdvance(e, 2*time.Minute)
	startedOccurred := base.Add(2 * time.Minute)
	startedOpen := e.event("engineer-1", newEvent{
		Item: openBefore, Event: EventStarted, Branch: "feature/x", OccurredAt: startedOccurred,
	})

	webItem := queryAddItem(t, e.f, itemRow{ProjectID: e.web, Kind: KindUnit, Title: "web"})
	e.event("web-architect", newEvent{Item: webItem, Event: EventCreated})

	endedLanded := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "landed"})
	e.event("engineer-1", newEvent{Item: endedLanded, Event: EventCreated})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: endedLanded, Event: EventLanded})

	endedCompleted := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "completed"})
	e.event("engineer-1", newEvent{Item: endedCompleted, Event: EventCreated})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: endedCompleted, Event: EventCompleted})

	withdrawn := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "withdrawn"})
	e.event("engineer-1", newEvent{Item: withdrawn, Event: EventCreated})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: withdrawn, Event: EventWithdrawn})

	reopened := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "reopened"})
	e.event("engineer-1", newEvent{Item: reopened, Event: EventCreated})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: reopened, Event: EventWithdrawn})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: reopened, Event: EventReopened})
	reopenedStartedAt := betweenAdvance(e, time.Minute)
	reopenedStarted := e.event("engineer-1", newEvent{Item: reopened, Event: EventStarted})

	reopenedWithdrawn := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "reopened withdrawn"})
	e.event("engineer-1", newEvent{Item: reopenedWithdrawn, Event: EventCreated})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: reopenedWithdrawn, Event: EventWithdrawn})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: reopenedWithdrawn, Event: EventReopened})
	betweenAdvance(e, time.Minute)
	e.event("engineer-1", newEvent{Item: reopenedWithdrawn, Event: EventWithdrawn})

	partialCreatedAt := betweenAdvance(e, time.Minute)
	partialCreated := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "created only"})
	createdPartial := e.event("engineer-1", newEvent{Item: partialCreated, Event: EventCreated})

	betweenAdvance(e, time.Minute)
	partialDispatched := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "dispatched only"})
	e.event("engineer-1", newEvent{Item: partialDispatched, Event: EventCreated})
	partialDispatchedAt := betweenAdvance(e, time.Minute)
	dispatchedPartial := e.event("engineer-1", newEvent{Item: partialDispatched, Event: EventDispatched, Assignee: e.engineer1})

	betweenAdvance(e, time.Minute)
	lateRecorded := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "late recorded"})
	e.event("engineer-1", newEvent{Item: lateRecorded, Event: EventCreated})

	boundary := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "boundary"})
	boundaryCreatedAt := betweenAdvance(e, time.Minute)
	createdBoundary := e.event("engineer-1", newEvent{Item: boundary, Event: EventCreated})

	tieAt := betweenAdvance(e, time.Minute)
	tieA := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "tie A"})
	tieB := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "tie B"})
	createdTieA := e.event("engineer-1", newEvent{Item: tieA, Event: EventCreated})
	createdTieB := e.event("engineer-1", newEvent{Item: tieB, Event: EventCreated})

	boundaryDispatchAt := betweenAdvance(e, atT.Sub(e.f.clock.Now()))
	e.event("engineer-1", newEvent{Item: boundary, Event: EventDispatched, Assignee: e.engineer1})

	betweenAdvance(e, time.Minute)
	future := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "future"})
	e.event("engineer-1", newEvent{Item: future, Event: EventCreated})

	bare := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "bare"})
	_ = bare

	betweenAdvance(e, time.Minute)
	lateOccurred := base.Add(17*time.Minute + 30*time.Second)
	startedLate := e.event("engineer-1", newEvent{
		Item: lateRecorded, Event: EventStarted, Branch: "feature/late", OccurredAt: lateOccurred,
	})

	states, err := e.f.svc.StatusAt(e.f.db, e.app, atT)
	if err != nil {
		t.Fatalf("StatusAt(%v): %v", atT, err)
	}
	type expected struct {
		state    ItemState
		statusID EventID
	}
	wantMap := map[ItemID]expected{
		openBefore:        {ItemState{Item: openBefore, Status: EventStarted, Since: startedOccurred}, startedOpen},
		reopened:          {ItemState{Item: reopened, Status: EventStarted, Since: reopenedStartedAt}, reopenedStarted},
		partialCreated:    {ItemState{Item: partialCreated, Status: EventCreated, Since: partialCreatedAt}, createdPartial},
		partialDispatched: {ItemState{Item: partialDispatched, Status: EventDispatched, Since: partialDispatchedAt}, dispatchedPartial},
		lateRecorded:      {ItemState{Item: lateRecorded, Status: EventStarted, Since: lateOccurred}, startedLate},
		boundary:          {ItemState{Item: boundary, Status: EventCreated, Since: boundaryCreatedAt}, createdBoundary},
		tieA:              {ItemState{Item: tieA, Status: EventCreated, Since: tieAt}, createdTieA},
		tieB:              {ItemState{Item: tieB, Status: EventCreated, Since: tieAt}, createdTieB},
	}
	want := make([]expected, 0, len(wantMap))
	for _, entry := range wantMap {
		want = append(want, entry)
	}
	slices.SortFunc(want, func(a, b expected) int {
		if a.state.Since.Before(b.state.Since) {
			return -1
		}
		if a.state.Since.After(b.state.Since) {
			return 1
		}
		switch {
		case a.statusID < b.statusID:
			return -1
		case a.statusID > b.statusID:
			return 1
		default:
			return 0
		}
	})
	if len(states) != len(want) {
		t.Fatalf("StatusAt returned %d states (%+v), want %d", len(states), states, len(want))
	}
	for i, entry := range want {
		got := states[i]
		if got.Item != entry.state.Item || got.Status != entry.state.Status ||
			got.Rework != entry.state.Rework || !got.Since.Equal(entry.state.Since) {
			t.Errorf("state[%d] = %+v, want %+v", i, got, entry.state)
		}
	}

	early, err := e.f.svc.StatusAt(e.f.db, e.app, startedOccurred)
	if err != nil {
		t.Fatalf("StatusAt at started display time: %v", err)
	}
	if len(early) != 1 || early[0].Item != openBefore || early[0].Status != EventDispatched ||
		!early[0].Since.Equal(t1) {
		t.Errorf("StatusAt at started display time = %+v, want openBefore dispatched at %v", early, t1)
	}
	justAfter, err := e.f.svc.StatusAt(e.f.db, e.app, startedOccurred.Add(time.Nanosecond))
	if err != nil {
		t.Fatalf("StatusAt just after started display time: %v", err)
	}
	if len(justAfter) != 1 || justAfter[0].Item != openBefore || justAfter[0].Status != EventStarted ||
		!justAfter[0].Since.Equal(startedOccurred) {
		t.Errorf("StatusAt just after started display time = %+v, want openBefore started at %v", justAfter, startedOccurred)
	}

	afterT, err := e.f.svc.StatusAt(e.f.db, e.app, atT.Add(time.Second))
	if err != nil {
		t.Fatalf("StatusAt after t: %v", err)
	}
	foundBoundary := false
	for _, state := range afterT {
		if state.Item == boundary {
			foundBoundary = true
			if state.Status != EventDispatched || !state.Since.Equal(boundaryDispatchAt) {
				t.Errorf("boundary state after t = %+v, want dispatched at %v", state, boundaryDispatchAt)
			}
		}
	}
	if !foundBoundary {
		t.Errorf("boundary item missing after dispatch display time: %+v", afterT)
	}
}

// TestStatusAtRework checks Rework for returned, resubmitted, approved, plain,
// reopened, and approved-status items.
func TestStatusAtRework(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	items := make(map[string]ItemID)
	add := func(name string) ItemID {
		id := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: name})
		items[name] = id
		return id
	}
	record := func(item ItemID, events ...Event) {
		for _, event := range events {
			e.event("engineer-1", newEvent{Item: item, Event: event})
			e.f.clock.Advance(10 * time.Second)
		}
	}

	record(add("returned"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventReturned)
	record(add("resubmitted"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventStarted)
	record(add("approved-start"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventStarted)
	record(add("plain"), EventCreated, EventDispatched, EventStarted)
	record(add("reopened-plain"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventLanded, EventReopened, EventStarted)
	record(add("reopened-submitted"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventLanded, EventReopened, EventSubmitted, EventStarted)
	record(add("approved"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved)
	record(add("returned-restarted"), EventCreated, EventDispatched, EventStarted, EventSubmitted, EventReturned, EventStarted)

	atT := e.f.clock.Now().Add(time.Minute)
	states, err := e.f.svc.StatusAt(e.f.db, e.app, atT)
	if err != nil {
		t.Fatalf("StatusAt: %v", err)
	}
	got := make(map[ItemID]ItemState, len(states))
	for _, state := range states {
		got[state.Item] = state
	}
	want := []struct {
		name   string
		status Event
		rework bool
	}{
		{"returned", EventReturned, true},
		{"resubmitted", EventStarted, true},
		{"approved-start", EventStarted, true},
		{"plain", EventStarted, false},
		{"reopened-plain", EventStarted, false},
		{"reopened-submitted", EventStarted, true},
		{"approved", EventApproved, false},
		{"returned-restarted", EventStarted, true},
	}
	for _, tc := range want {
		state, ok := got[items[tc.name]]
		if !ok {
			t.Errorf("%s: missing from StatusAt result", tc.name)
			continue
		}
		if state.Status != tc.status || state.Rework != tc.rework {
			t.Errorf("%s: state = %+v, want status %s rework %v", tc.name, state, tc.status, tc.rework)
		}
	}
}

// TestStatusAtDisplayOrderFixedCase reproduces the fixed case where a start is
// recorded after dispatch but occurred before it.
func TestStatusAtDisplayOrderFixedCase(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	t0 := e.f.clock.Now()
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "fixed"})
	e.event("architect", newEvent{Item: unit, Event: EventCreated})
	t1 := betweenAdvance(e, 10*time.Minute)
	e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	betweenAdvance(e, 10*time.Minute)
	startedOccurred := t0.Add(30 * time.Second)
	e.event("engineer-1", newEvent{
		Item: unit, Event: EventStarted, Branch: "feature/x", OccurredAt: startedOccurred,
	})
	after := betweenAdvance(e, 10*time.Minute)

	item, err := e.f.svc.Get(e.f.db, unit)
	if err != nil {
		t.Fatalf("Get(%d): %v", unit, err)
	}
	if item.Status != EventStarted {
		t.Fatalf("ledger current status = %s, want %s", item.Status, EventStarted)
	}

	records, _ := betweenCall(t, e, t0, after, nil, 10)
	wantOrder := []EventID{}
	for _, record := range records {
		if record.Item == unit {
			wantOrder = append(wantOrder, record.ID)
		}
	}
	if len(wantOrder) != 3 || records[0].Event != EventCreated ||
		records[1].Event != EventStarted || records[2].Event != EventDispatched {
		t.Fatalf("EventsBetween order = %+v, want created, started, dispatched", records)
	}

	states, err := e.f.svc.StatusAt(e.f.db, e.app, after)
	if err != nil {
		t.Fatalf("StatusAt(after): %v", err)
	}
	var fixed *ItemState
	for i := range states {
		if states[i].Item == unit {
			fixed = &states[i]
		}
	}
	if fixed == nil {
		t.Fatalf("StatusAt(after) missing item %d: %+v", unit, states)
	}
	if fixed.Status != EventDispatched || !fixed.Since.Equal(t1) || fixed.Rework {
		t.Errorf("StatusAt(after) = %+v, want dispatched since %v", *fixed, t1)
	}

	mid, err := e.f.svc.StatusAt(e.f.db, e.app, startedOccurred.Add(time.Second))
	if err != nil {
		t.Fatalf("StatusAt between display times: %v", err)
	}
	if len(mid) != 1 || mid[0].Item != unit || mid[0].Status != EventStarted ||
		!mid[0].Since.Equal(startedOccurred) {
		t.Errorf("StatusAt between display times = %+v, want started since %v", mid, startedOccurred)
	}

	atDispatch, err := e.f.svc.StatusAt(e.f.db, e.app, t1)
	if err != nil {
		t.Fatalf("StatusAt(at dispatch): %v", err)
	}
	if len(atDispatch) != 1 || atDispatch[0].Status != EventStarted {
		t.Errorf("StatusAt(at dispatch) = %+v, want started because display time is not before t", atDispatch)
	}
	afterDispatch, err := e.f.svc.StatusAt(e.f.db, e.app, t1.Add(time.Second))
	if err != nil {
		t.Fatalf("StatusAt(after dispatch): %v", err)
	}
	if len(afterDispatch) != 1 || afterDispatch[0].Status != EventDispatched ||
		!afterDispatch[0].Since.Equal(t1) {
		t.Errorf("StatusAt(after dispatch) = %+v, want dispatched since %v", afterDispatch, t1)
	}
}

// TestEventsBetweenInvalidLimitAndEmpty checks limit validation and empty pages.
func TestEventsBetweenInvalidLimitAndEmpty(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	from := e.f.clock.Now()
	to := from.Add(time.Hour)
	for _, limit := range []int{0, -1} {
		records, next, err := e.f.svc.EventsBetween(e.f.db, e.app, from, to, nil, limit)
		loadTestCheckCode(t, err, apperr.InvalidArgument)
		if records != nil || next != nil {
			t.Errorf("limit %d: records=%v next=%v, want nil results", limit, records, next)
		}
	}
	records, next, err := e.f.svc.EventsBetween(e.f.db, e.app, from, to, nil, 10)
	if err != nil {
		t.Fatalf("empty EventsBetween: %v", err)
	}
	if records == nil || len(records) != 0 || next != nil {
		t.Errorf("empty EventsBetween = %#v, next %+v; want non-nil empty slice and nil cursor", records, next)
	}
}
