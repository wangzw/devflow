package ledger

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func reportedEvents(t *testing.T, f *fixture, id ItemID) []EventRecord {
	t.Helper()
	var records []EventRecord
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var readErr error
		records, readErr = f.svc.Events(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("reading events of item %d: %v", id, err)
	}
	return records
}

func reportedLastEvent(t *testing.T, f *fixture, id ItemID) EventRecord {
	t.Helper()
	records := reportedEvents(t, f, id)
	if len(records) == 0 {
		t.Fatalf("item %d has no events", id)
	}
	return records[len(records)-1]
}

func reportedDecision(t *testing.T, f *fixture, project external.ProjectID, question string) DecisionID {
	t.Helper()
	row := decisionRow{ProjectID: project, At: f.clock.Now(), Question: question, Options: "[]", Source: "session"}
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating decision %q: %v", question, err)
	}
	return row.ID
}

func reportedPending(t *testing.T, f *fixture, project external.ProjectID, question string) PendingID {
	t.Helper()
	row := pendingRow{ProjectID: project, Kind: PendingDecision, Question: question, RaisedAt: f.clock.Now()}
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating pending item %q: %v", question, err)
	}
	return row.ID
}

func reportedCause(kind string, id int64) ledgerCauseInput {
	return ledgerCauseInput{Kind: kind, ID: id}
}

func reportedWantCause(kind string, id int64) Cause {
	return Cause{Kind: kind, ID: id}
}

func reportedAdvanceTo(t *testing.T, f *fixture, target time.Time) {
	t.Helper()
	now := f.clock.Now()
	if !target.After(now) {
		t.Fatalf("target time %v is not after current clock %v", target, now)
	}
	f.clock.Advance(target.Sub(now))
}

// TestReportedReason checks REQ-ledger-047, the separation of reason and note,
// and REQ-ledger-050 leaving absent content empty.
func TestReportedReason(t *testing.T) {
	t.Parallel()

	t.Run("approval reason and absent reason", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reason := "800 random histories match the independent model"
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventApproved, Reason: reason,
		}))
		if got := reportedLastEvent(t, e.f, unit); got.Reason != reason || got.Note != "" {
			t.Fatalf("approved event = {reason:%q note:%q}, want reason and empty note", got.Reason, got.Note)
		}
		if got := reportedLastEvent(t, e.f, unit); got.ID != EventID(out.Records[0].EventID) {
			t.Fatalf("event id = %d, want %d", got.ID, out.Records[0].EventID)
		}
		other := e.item(KindUnit, 0, "other", 0)
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(other)}, Event: EventCompleted,
		}))
		if got := reportedLastEvent(t, e.f, other); got.Reason != "" {
			t.Fatalf("completed event without reason has Reason = %q, want empty", got.Reason)
		}
	})

	t.Run("whitespace reason is unwritten", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Reason: " \t\n",
		}))
		if got := reportedLastEvent(t, e.f, unit); got.Reason != "" {
			t.Fatalf("whitespace reason stored as %q, want empty", got.Reason)
		}
	})

	t.Run("reason and note stay separate for note-driven events", func(t *testing.T) {
		t.Parallel()
		events := []Event{EventReturned, EventUnboarded, EventWithdrawn, EventReopened}
		for _, event := range events {
			event := event
			t.Run(string(event), func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				noteText := "the note explains why"
				recDecode(t, e.record("architect-a", ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: event, Note: noteText,
				}))
				got := reportedLastEvent(t, e.f, unit)
				if got.Event != event || got.Note != noteText || got.Reason != "" {
					t.Fatalf("%s note-only event = {event:%s note:%q reason:%q}, want note kept separate and reason empty",
						event, got.Event, got.Note, got.Reason)
				}
				noteText = "more details"
				reasonText := "because it was necessary"
				recDecode(t, e.record("architect-a", ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: event, Note: noteText, Reason: reasonText,
				}))
				got = reportedLastEvent(t, e.f, unit)
				if got.Event != event || got.Note != noteText || got.Reason != reasonText {
					t.Fatalf("%s note and reason event = {event:%s note:%q reason:%q}, want both separate",
						event, got.Event, got.Note, got.Reason)
				}
			})
		}
	})

	t.Run("absent reason and causes stay empty", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted,
		}))
		got := reportedLastEvent(t, e.f, unit)
		if got.Reason != "" {
			t.Errorf("Reason = %q, want empty", got.Reason)
		}
		if got.Causes == nil || len(got.Causes) != 0 {
			t.Errorf("Causes = %#v, want empty non-nil slice", got.Causes)
		}
		if !got.OccurredAt.IsZero() || !got.CommitAt.IsZero() || len(got.Metrics) != 0 {
			t.Errorf("unexpected reported content = {occurred_at:%v commit_at:%v metrics:%v}",
				got.OccurredAt, got.CommitAt, got.Metrics)
		}
	})

	t.Run("duplicate ignores reported content and keeps original", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := reportedEvents(t, e.f, unit)[0].ID
		decision := reportedDecision(t, e.f, e.project, "q")
		first := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			Reason:     "first reason",
			Causes:     []ledgerCauseInput{reportedCause("event", int64(created))},
			OccurredAt: e.f.clock.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339),
		}
		out1 := recDecode(t, e.record("architect-a", first))
		before := dbtest.Dump(t, e.f.db)
		second := first
		second.Reason = "second reason"
		second.Causes = []ledgerCauseInput{reportedCause("decision", int64(decision))}
		second.OccurredAt = e.f.clock.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		out2 := recDecode(t, e.record("architect-a", second))
		if !out2.Records[0].Duplicate || out2.Records[0].EventID != out1.Records[0].EventID {
			t.Fatalf("retry = %+v, want duplicate %d", out2.Records[0], out1.Records[0].EventID)
		}
		recRequireUnchanged(t, e, before)
		got := reportedLastEvent(t, e.f, unit)
		if got.Reason != "first reason" {
			t.Errorf("duplicate changed Reason to %q", got.Reason)
		}
		wantCauses := []Cause{reportedWantCause("event", int64(created))}
		if len(got.Causes) != 1 || got.Causes[0] != wantCauses[0] {
			t.Errorf("duplicate changed Causes to %+v, want %+v", got.Causes, wantCauses)
		}
	})
}

// TestReportedCausesRequirement048 checks causes from a decision and another
// unit's landing, and their recorded order.
func TestReportedCausesRequirement048(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	unit := e.item(KindUnit, 0, "unit", 0)
	other := e.item(KindUnit, 0, "other", 0)
	decision := reportedDecision(t, e.f, e.project, "change the plan")
	landed := e.event("architect-a", newEvent{Item: other, Event: EventLanded, Commit: recFullC1})
	recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "split the work",
		Causes: []ledgerCauseInput{
			reportedCause("decision", int64(decision)),
			reportedCause("event", int64(landed)),
		},
	}))
	got := reportedLastEvent(t, e.f, unit)
	want := []Cause{
		reportedWantCause("decision", int64(decision)),
		reportedWantCause("event", int64(landed)),
	}
	if len(got.Causes) != len(want) || got.Causes[0] != want[0] || got.Causes[1] != want[1] {
		t.Fatalf("Causes = %+v, want %+v", got.Causes, want)
	}
	if got := reportedLastEvent(t, e.f, other); got.Event != EventLanded {
		t.Errorf("other unit last event = %s, want landed", got.Event)
	}
}

// TestReportedCauseValidation checks each cause validation rule.
func TestReportedCauseValidation(t *testing.T) {
	t.Parallel()

	t.Run("invalid kind", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		for _, kind := range []string{"item", "", "event ", "pending-item"} {
			in := ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
				Causes: []ledgerCauseInput{reportedCause(kind, 1)},
			}
			recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			recRequireUnchanged(t, e, before)
		}
	})

	t.Run("missing target", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"event", "decision", "pending"} {
			kind := kind
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				before := dbtest.Dump(t, e.f.db)
				in := ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
					Causes: []ledgerCauseInput{reportedCause(kind, 99999)},
				}
				detail := recRequireError(t, e.record("architect-a", in), apperr.NotFound)
				if !strings.Contains(detail, "99999") {
					t.Errorf("detail = %q, want missing target ID", detail)
				}
				recRequireUnchanged(t, e, before)
			})
		}
	})

	t.Run("deleted event target", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		deleted := e.event("architect-a", newEvent{Item: unit, Event: EventReplanned, Note: "old"})
		e.deleteEvent(deleted, e.session("architect-a"), "wrong")
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			Causes: []ledgerCauseInput{reportedCause("event", int64(deleted))},
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		if !strings.Contains(detail, "deleted") {
			t.Errorf("detail = %q, want deleted target named", detail)
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("same item later event on backfill", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		started := e.event("architect-a", newEvent{Item: unit, Event: EventStarted})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		before := dbtest.Dump(t, e.f.db)
		for name, target := range map[string]EventID{"before event": started, "later event": approved} {
			in := ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "backfill",
				Before: recBefore(started),
				Causes: []ledgerCauseInput{reportedCause("event", int64(target))},
			}
			detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			if !strings.Contains(detail, fmt.Sprint(target)) {
				t.Errorf("%s detail = %q, want event %d named", name, detail, target)
			}
			recRequireUnchanged(t, e, before)
		}
	})

	t.Run("backfill pointing to earlier event allowed", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := reportedEvents(t, e.f, unit)[0].ID
		started := e.event("architect-a", newEvent{Item: unit, Event: EventStarted})
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "backfill",
			Before: recBefore(approved),
			Causes: []ledgerCauseInput{
				reportedCause("event", int64(created)),
				reportedCause("event", int64(started)),
			},
		}))
		records := reportedEvents(t, e.f, unit)
		var found EventRecord
		for _, record := range records {
			if record.Event == EventReplanned {
				found = record
			}
		}
		if found.ID == 0 || len(found.Causes) != 2 ||
			found.Causes[0] != reportedWantCause("event", int64(created)) ||
			found.Causes[1] != reportedWantCause("event", int64(started)) {
			t.Fatalf("backfilled event = %+v, want causes created %d and started %d", found, created, started)
		}
	})

	t.Run("cross project targets allowed", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		otherProject := e.addProject("other/lib")
		unit := e.item(KindUnit, 0, "unit", 0)
		otherUnit := e.itemIn(otherProject, KindUnit, 0, "other unit", 0)
		otherEvent := reportedEvents(t, e.f, otherUnit)[0].ID
		otherDecision := reportedDecision(t, e.f, otherProject, "other decision")
		otherPending := reportedPending(t, e.f, otherProject, "other pending")
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			Causes: []ledgerCauseInput{
				reportedCause("event", int64(otherEvent)),
				reportedCause("decision", int64(otherDecision)),
				reportedCause("pending", int64(otherPending)),
			},
		}))
		got := reportedLastEvent(t, e.f, unit)
		want := []Cause{
			reportedWantCause("event", int64(otherEvent)),
			reportedWantCause("decision", int64(otherDecision)),
			reportedWantCause("pending", int64(otherPending)),
		}
		if len(got.Causes) != len(want) {
			t.Fatalf("Causes = %+v, want %+v", got.Causes, want)
		}
		for i := range want {
			if got.Causes[i] != want[i] {
				t.Errorf("Causes[%d] = %+v, want %+v", i, got.Causes[i], want[i])
			}
		}
	})

	t.Run("duplicate causes keep first order", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := reportedEvents(t, e.f, unit)[0].ID
		decision := reportedDecision(t, e.f, e.project, "q")
		pending := reportedPending(t, e.f, e.project, "p")
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			Causes: []ledgerCauseInput{
				reportedCause("decision", int64(decision)),
				reportedCause("event", int64(created)),
				reportedCause("decision", int64(decision)),
				reportedCause("pending", int64(pending)),
				reportedCause("event", int64(created)),
			},
		}))
		got := reportedLastEvent(t, e.f, unit)
		want := []Cause{
			reportedWantCause("decision", int64(decision)),
			reportedWantCause("event", int64(created)),
			reportedWantCause("pending", int64(pending)),
		}
		if len(got.Causes) != len(want) {
			t.Fatalf("Causes = %+v, want %+v", got.Causes, want)
		}
		for i := range want {
			if got.Causes[i] != want[i] {
				t.Errorf("Causes[%d] = %+v, want %+v", i, got.Causes[i], want[i])
			}
		}
	})

	t.Run("same item earlier event on appended event allowed", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := reportedEvents(t, e.f, unit)[0].ID
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted,
			Causes: []ledgerCauseInput{reportedCause("event", int64(created))},
		}))
		got := reportedLastEvent(t, e.f, unit)
		if len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(created)) {
			t.Fatalf("Causes = %+v, want created event %d", got.Causes, created)
		}
	})
}

// TestReportedOccurredAt checks REQ-ledger-052 and REQ-ledger-053 for occurred_at.
func TestReportedOccurredAt(t *testing.T) {
	t.Parallel()
	at1040 := time.Date(2026, 1, 2, 10, 40, 0, 0, time.UTC)
	at1005 := time.Date(2026, 1, 2, 10, 5, 0, 0, time.UTC)

	t.Run("backfill at 10:05 registered at 10:40", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: recFullC2})
		reportedAdvanceTo(t, e.f, at1040)
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Before: recBefore(approved),
			OccurredAt: "2026-01-02T10:05:00Z",
		}))
		if !out.Records[0].At.Equal(at1040) {
			t.Fatalf("record at = %v, want %v", out.Records[0].At, at1040)
		}
		var row eventRow
		for _, candidate := range e.events(unit) {
			if candidate.ID == EventID(out.Records[0].EventID) {
				row = candidate
			}
		}
		if row.ID == 0 || row.Event != EventStarted || !row.Backfilled {
			t.Fatalf("backfilled started row = %+v", row)
		}
		if !row.At.Equal(at1040) {
			t.Errorf("stored registration at = %v, want %v", row.At, at1040)
		}
		if row.OccurredAt == nil || !row.OccurredAt.Equal(at1005) {
			t.Errorf("stored occurred_at = %v, want %v", row.OccurredAt, at1005)
		}
		record := reportedLatestByID(t, e.f, unit, row.ID)
		if !record.At.Equal(at1040) || !record.OccurredAt.Equal(at1005) {
			t.Errorf("EventRecord = {at:%v occurred_at:%v}, want %v and %v", record.At, record.OccurredAt, at1040, at1005)
		}
	})

	t.Run("offset time zone is accepted", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reportedAdvanceTo(t, e.f, at1040)
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			OccurredAt: "2026-01-02T18:05:00+08:00",
		}))
		got := reportedLastEvent(t, e.f, unit)
		if got.Event != EventCompleted || !got.OccurredAt.Equal(at1005) {
			t.Fatalf("occurred_at = %v, want %v", got.OccurredAt, at1005)
		}
	})

	t.Run("no time zone rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reportedAdvanceTo(t, e.f, at1040)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			OccurredAt: "2026-01-02T10:05:00",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})

	t.Run("parse failure rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reportedAdvanceTo(t, e.f, at1040)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			OccurredAt: "not-a-time",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})

	t.Run("later than recording time rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reportedAdvanceTo(t, e.f, at1040)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			OccurredAt: "2026-01-02T11:00:00Z",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})

	t.Run("equal to recording time accepted", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		reportedAdvanceTo(t, e.f, at1040)
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			OccurredAt: "2026-01-02T10:40:00Z",
		}))
		got := reportedLastEvent(t, e.f, unit)
		if !got.OccurredAt.Equal(at1040) {
			t.Fatalf("occurred_at = %v, want %v", got.OccurredAt, at1040)
		}
	})

	t.Run("empty and whitespace mean unwritten", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		for i, value := range []string{"", "  \t"} {
			recDecode(t, e.record("architect-a", ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Note: fmt.Sprintf("n%d", i),
				OccurredAt: value,
			}))
			if got := reportedLastEvent(t, e.f, unit); !got.OccurredAt.IsZero() {
				t.Fatalf("occurred_at %q stored as %v, want zero", value, got.OccurredAt)
			}
		}
	})
}

func reportedLatestByID(t *testing.T, f *fixture, item ItemID, id EventID) EventRecord {
	t.Helper()
	for _, record := range reportedEvents(t, f, item) {
		if record.ID == id {
			return record
		}
	}
	t.Fatalf("event %d not found on item %d", id, item)
	return EventRecord{}
}

// TestReportedCommitAt checks commit_at from ResolveCommit outcomes.
func TestReportedCommitAt(t *testing.T) {
	t.Parallel()

	t.Run("exists stores committer time", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		commitAt := time.Date(2026, 1, 2, 9, 30, 0, 0, time.UTC)
		e.f.external.ResolveCommitFn = func(_ context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if id != e.project || sha != "abcdef1" {
				t.Errorf("ResolveCommit(%d, %q), want project %d and lowercased sha", id, sha, e.project)
			}
			return external.Commit{SHA: strings.ToUpper(recFullC1), At: commitAt}, external.CommitExists, nil
		}
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1",
		}))
		row := e.events(unit)
		last := row[len(row)-1]
		if last.Commit != recFullC1 || last.CommitAt == nil || !last.CommitAt.Equal(commitAt) {
			t.Fatalf("stored event commit = %q commit_at = %v, want %s and %v", last.Commit, last.CommitAt, recFullC1, commitAt)
		}
		if got := reportedLastEvent(t, e.f, unit); !got.CommitAt.Equal(commitAt) {
			t.Errorf("EventRecord commit_at = %v, want %v", got.CommitAt, commitAt)
		}
	})

	t.Run("missing rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, nil)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		recRequireUnchanged(t, e, before)
	})

	t.Run("unknown leaves commit_at empty", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1",
		}))
		row := e.events(unit)
		last := row[len(row)-1]
		if last.Commit != "abcdef1" || last.CommitAt != nil {
			t.Fatalf("unknown commit stored commit = %q commit_at = %v, want lowercased input and nil", last.Commit, last.CommitAt)
		}
		if got := reportedLastEvent(t, e.f, unit); !got.CommitAt.IsZero() {
			t.Errorf("EventRecord commit_at = %v, want zero", got.CommitAt)
		}
	})

	t.Run("unreadable commit time leaves commit_at empty", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1",
		}))
		row := e.events(unit)
		last := row[len(row)-1]
		if last.Commit != recFullC1 || last.CommitAt != nil {
			t.Fatalf("unreadable commit time stored commit = %q commit_at = %v, want %s and nil", last.Commit, last.CommitAt, recFullC1)
		}
		if got := reportedLastEvent(t, e.f, unit); !got.CommitAt.IsZero() {
			t.Errorf("EventRecord commit_at = %v, want zero", got.CommitAt)
		}
	})
}

// TestReportedBase checks base rules for submitted, boarded and landed events.
func TestReportedBase(t *testing.T) {
	t.Parallel()

	t.Run("allowed events resolve and store base", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			fields   ledgerRecordInput
			segments bool
			calls    int
		}{
			{
				name:   "submitted with base",
				fields: ledgerRecordInput{Event: EventSubmitted, Commit: "abcdef1", Base: "1234567"},
				calls:  1,
			},
			{
				name:     "boarded with base",
				fields:   ledgerRecordInput{Event: EventBoarded, Branch: "segment-1", Commit: "abcdef1", Base: "1234567"},
				segments: true,
				calls:    1,
			},
			{
				name:     "landed with base",
				fields:   ledgerRecordInput{Event: EventLanded, Commit: "abcdef1", Base: "1234567"},
				segments: true,
				calls:    1,
			},
			{
				name:   "landed without base",
				fields: ledgerRecordInput{Event: EventLanded, Commit: "abcdef1"},
				calls:  0,
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
				e.f.external.SegmentCommitsFn = func(_ context.Context, id external.ProjectID, tip, base string) ([]string, error) {
					if id != e.project || tip != recFullC1 || base != recFullBase {
						t.Errorf("SegmentCommits(%d, %q, %q), want project %d and resolved commits", id, tip, base, e.project)
					}
					return []string{recFullTip, recFullMid}, nil
				}
				in := tc.fields
				in.Items = []string{fmt.Sprint(unit)}
				out := recDecode(t, e.record("architect-a", in))
				row := e.events(unit)
				last := row[len(row)-1]
				wantBase := ""
				if tc.fields.Base != "" {
					wantBase = recFullBase
				}
				if last.Commit != recFullC1 || last.Base != wantBase {
					t.Fatalf("stored commit/base = %q/%q, want %q/%q", last.Commit, last.Base, recFullC1, wantBase)
				}
				segs := e.segments(EventID(out.Records[0].EventID))
				if tc.segments && len(segs) != 2 {
					t.Fatalf("segment commits = %+v, want 2", segs)
				}
				if !tc.segments && len(segs) != 0 {
					t.Fatalf("segment commits = %+v, want none", segs)
				}
				if got := e.f.external.callCount("SegmentCommits"); got != tc.calls {
					t.Fatalf("SegmentCommits calls = %d, want %d", got, tc.calls)
				}
			})
		}
	})

	t.Run("base disallowed on other events", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		cases := []struct {
			event Event
			in    ledgerRecordInput
		}{
			{EventDispatched, ledgerRecordInput{Assignee: "architect-a"}},
			{EventReplanned, ledgerRecordInput{Note: "x"}},
			{EventStarted, ledgerRecordInput{}},
			{EventReturned, ledgerRecordInput{Note: "x"}},
			{EventApproved, ledgerRecordInput{}},
			{EventUnboarded, ledgerRecordInput{Note: "x"}},
			{EventCompleted, ledgerRecordInput{}},
			{EventWithdrawn, ledgerRecordInput{Note: "x"}},
			{EventReopened, ledgerRecordInput{Note: "x"}},
		}
		before := dbtest.Dump(t, e.f.db)
		for _, tc := range cases {
			in := tc.in
			in.Items = []string{fmt.Sprint(unit)}
			in.Event = tc.event
			in.Base = "1234567"
			recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			recRequireUnchanged(t, e, before)
		}
		if e.f.external.callCount("ResolveCommit") != 0 {
			t.Errorf("ResolveCommit calls = %d, want 0", e.f.external.callCount("ResolveCommit"))
		}
	})

	t.Run("submitted base without commit rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Note: "no commit", Base: "1234567",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if e.f.external.callCount("ResolveCommit") != 0 {
			t.Errorf("ResolveCommit called for base without commit")
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("boarded requires base", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded, Branch: "segment-1", Commit: "abcdef1",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if e.f.external.callCount("ResolveCommit") != 0 {
			t.Errorf("ResolveCommit called when boarded base is missing")
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("malformed base rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		events := []ledgerRecordInput{
			{Event: EventSubmitted, Commit: "abcdef1"},
			{Event: EventBoarded, Branch: "segment-1", Commit: "abcdef1"},
			{Event: EventLanded, Commit: "abcdef1"},
		}
		for _, fields := range events {
			for _, value := range []string{"xyz", "123456", strings.Repeat("a", 65), "abc def1"} {
				in := fields
				in.Items = []string{fmt.Sprint(unit)}
				in.Base = value
				recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
				recRequireUnchanged(t, e, before)
			}
		}
		if e.f.external.callCount("ResolveCommit") != 0 {
			t.Errorf("ResolveCommit called for malformed base")
		}
	})

	t.Run("base not found", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if sha == "abcdef1" {
				return external.Commit{SHA: recFullC1}, external.CommitExists, nil
			}
			return external.Commit{}, external.CommitMissing, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "1234567",
		}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		if e.f.external.callCount("SegmentCommits") != 0 {
			t.Errorf("SegmentCommits called for missing base")
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("base equals commit", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			t.Error("SegmentCommits called when base equals commit")
			return nil, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "abcdef1",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if e.f.external.callCount("SegmentCommits") != 0 {
			t.Errorf("SegmentCommits calls = %d, want 0", e.f.external.callCount("SegmentCommits"))
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("base equals commit in another spelling", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if sha == recFullC1 || sha == "c1c1c1c" {
				return external.Commit{SHA: recFullC1}, external.CommitExists, nil
			}
			return external.Commit{}, external.CommitMissing, nil
		}
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			t.Error("SegmentCommits called when base and commit resolve to the same commit")
			return nil, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: recFullC1, Base: "c1c1c1c",
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if got := e.f.external.callCount("SegmentCommits"); got != 0 {
			t.Errorf("SegmentCommits calls = %d, want 0", got)
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("submitted base not ancestor rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "1234567",
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if detail != "base is not an ancestor of commit" {
			t.Errorf("detail = %q, want external detail unchanged", detail)
		}
		if got := e.f.external.callCount("SegmentCommits"); got != 1 {
			t.Errorf("SegmentCommits calls = %d, want 1", got)
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("submitted SegmentCommits error still records", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, apperr.New(apperr.ExternalUnavailable, "external system unavailable")
		}
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "1234567",
		}))
		row := e.events(unit)
		last := row[len(row)-1]
		if last.Commit != recFullC1 || last.Base != recFullBase {
			t.Fatalf("stored commit/base = %q/%q, want %q/%q", last.Commit, last.Base, recFullC1, recFullBase)
		}
		if segs := e.segments(EventID(out.Records[0].EventID)); len(segs) != 0 {
			t.Fatalf("submitted segment commits = %+v, want none", segs)
		}
		if got := e.f.external.callCount("SegmentCommits"); got != 1 {
			t.Errorf("SegmentCommits calls = %d, want 1", got)
		}
	})

	t.Run("submitted base does not affect duplicate comparison", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{
			"abcdef1": recFullC1,
			"1234567": recFullBase,
			"7654321": recFullMid,
		})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, nil
		}
		first := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "1234567",
		}
		out1 := recDecode(t, e.record("architect-a", first))
		before := dbtest.Dump(t, e.f.db)
		for name, base := range map[string]string{"different base": "7654321", "no base": ""} {
			retry := first
			retry.Base = base
			out := recDecode(t, e.record("architect-a", retry))
			if !out.Records[0].Duplicate || out.Records[0].EventID != out1.Records[0].EventID {
				t.Fatalf("%s retry = %+v, want duplicate %d", name, out.Records[0], out1.Records[0].EventID)
			}
			recRequireUnchanged(t, e, before)
		}
		row := e.events(unit)
		if last := row[len(row)-1]; last.Base != recFullBase {
			t.Errorf("stored base = %q, want original %q", last.Base, recFullBase)
		}
	})

	t.Run("submitted unresolved base still records", func(t *testing.T) {
		t.Parallel()
		commitAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		outcomes := []struct {
			name  string
			state external.CommitState
			err   error
		}{
			{name: "unknown", state: external.CommitUnknown},
			{name: "error", err: apperr.New(apperr.ExternalUnavailable, "external system unavailable")},
		}
		for _, outcome := range outcomes {
			outcome := outcome
			t.Run(outcome.name, func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
					switch sha {
					case "abcdef1":
						return external.Commit{SHA: recFullC1, At: commitAt}, external.CommitExists, nil
					case "abcdef2":
						return external.Commit{SHA: sha}, outcome.state, outcome.err
					default:
						return external.Commit{}, external.CommitMissing, nil
					}
				}
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					return nil, apperr.New(apperr.ExternalUnavailable, "segment unavailable")
				}
				out := recDecode(t, e.record("architect-a", ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "ABCDEF2",
				}))
				last := e.events(unit)[len(e.events(unit))-1]
				if last.Commit != recFullC1 || last.Base != "abcdef2" {
					t.Fatalf("stored commit/base = %q/%q, want %q/abcdef2", last.Commit, last.Base, recFullC1)
				}
				if last.CommitAt == nil || !last.CommitAt.Equal(commitAt) {
					t.Fatalf("stored commit_at = %v, want %v", last.CommitAt, commitAt)
				}
				if segs := e.segments(EventID(out.Records[0].EventID)); len(segs) != 0 {
					t.Fatalf("submitted segment commits = %+v, want none", segs)
				}
				if got := e.f.external.callCount("SegmentCommits"); got != 0 {
					t.Errorf("SegmentCommits calls = %d, want 0", got)
				}
				record := reportedLatestByID(t, e.f, unit, EventID(out.Records[0].EventID))
				if record.Base != "abcdef2" || !record.CommitAt.Equal(commitAt) {
					t.Errorf("EventRecord base = %q commit_at = %v, want abcdef2 and %v", record.Base, record.CommitAt, commitAt)
				}
			})
		}
	})

	t.Run("landed SegmentCommits error still records", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			return nil, apperr.New(apperr.ExternalUnavailable, "external system unavailable")
		}
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567",
		}))
		eventID := EventID(out.Records[0].EventID)
		last := e.events(unit)[len(e.events(unit))-1]
		if last.Commit != recFullC1 || last.Base != recFullBase {
			t.Fatalf("stored commit/base = %q/%q, want %q/%q", last.Commit, last.Base, recFullC1, recFullBase)
		}
		if segs := e.segments(eventID); len(segs) != 0 {
			t.Fatalf("landed segment commits = %+v, want none", segs)
		}
		if got := e.f.external.callCount("SegmentCommits"); got != 1 {
			t.Errorf("SegmentCommits calls = %d, want 1", got)
		}
		recResolveTable(e, map[string]string{
			recFullC1: recFullC1, recFullBase: recFullBase,
		})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
			if tip != recFullC1 || base != recFullBase {
				t.Errorf("background SegmentCommits(%q, %q), want %q, %q", tip, base, recFullC1, recFullBase)
			}
			return []string{recFullTip}, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		segs := e.segments(eventID)
		if len(segs) != 1 || segs[0].Commit != recFullTip {
			t.Fatalf("background segment commits = %+v, want %s", segs, recFullTip)
		}
	})
}

// TestReportedMetricsRules checks fixed metric names, events, lower bounds and
// integer requirements.
func TestReportedMetricsRules(t *testing.T) {
	t.Parallel()
	allEvents := []Event{
		EventDispatched, EventReplanned, EventStarted, EventSubmitted,
		EventReturned, EventApproved, EventBoarded, EventUnboarded,
		EventLanded, EventCompleted, EventWithdrawn, EventReopened,
	}
	validInputs := map[Event]ledgerRecordInput{
		EventDispatched: {Event: EventDispatched, Assignee: "architect-a"},
		EventReplanned:  {Event: EventReplanned, Note: "plan"},
		EventStarted:    {Event: EventStarted, Branch: "feature/x"},
		EventSubmitted:  {Event: EventSubmitted, Note: "submitted"},
		EventReturned:   {Event: EventReturned, Note: "returned"},
		EventApproved:   {Event: EventApproved, Note: "approved"},
		EventBoarded:    {Event: EventBoarded, Branch: "segment-1", Commit: "abcdef1", Base: "1234567"},
		EventUnboarded:  {Event: EventUnboarded, Note: "unboarded"},
		EventLanded:     {Event: EventLanded, Commit: "abcdef1"},
		EventCompleted:  {Event: EventCompleted, Note: "completed"},
		EventWithdrawn:  {Event: EventWithdrawn, Note: "withdrawn"},
		EventReopened:   {Event: EventReopened, Note: "reopened"},
	}
	all := func() map[Event]bool {
		out := make(map[Event]bool, len(allEvents))
		for _, event := range allEvents {
			out[event] = true
		}
		return out
	}()
	planEvents := map[Event]bool{EventDispatched: true, EventReplanned: true}
	type metricCase struct {
		name          string
		allowedEvents map[Event]bool
		distinct      ledgerRecordInput
		min           float64
		nonInteger    float64
		below         float64
	}
	cases := []metricCase{
		{
			name:          "tokens",
			allowedEvents: all,
			distinct:      ledgerRecordInput{Event: EventCompleted, Note: "another"},
			min:           0,
			nonInteger:    0.5,
			below:         -1,
		},
		{
			name:          "plan-declared-items",
			allowedEvents: planEvents,
			distinct:      ledgerRecordInput{Event: EventReplanned, Note: "plan two"},
			min:           1,
			nonInteger:    1.5,
			below:         0,
		},
		{
			name:          "plan-code-lines",
			allowedEvents: planEvents,
			distinct:      ledgerRecordInput{Event: EventReplanned, Note: "plan two"},
			min:           0,
			nonInteger:    0.5,
			below:         -1,
		},
		{
			name:          "plan-files",
			allowedEvents: planEvents,
			distinct:      ledgerRecordInput{Event: EventReplanned, Note: "plan two"},
			min:           0,
			nonInteger:    0.5,
			below:         -1,
		},
		{
			name:          "plan-review-lines",
			allowedEvents: planEvents,
			distinct:      ledgerRecordInput{Event: EventReplanned, Note: "plan two"},
			min:           0,
			nonInteger:    0.5,
			below:         -1,
		},
		{
			name:          "returned-items",
			allowedEvents: map[Event]bool{EventReturned: true},
			distinct:      ledgerRecordInput{Event: EventReturned, Note: "returned two"},
			min:           1,
			nonInteger:    1.5,
			below:         0,
		},
		{
			name:          "handled-items",
			allowedEvents: map[Event]bool{EventSubmitted: true},
			distinct:      ledgerRecordInput{Event: EventSubmitted, Note: "submitted two"},
			min:           0,
			nonInteger:    0.5,
			below:         -1,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
			e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
				return []string{recFullTip}, nil
			}
			for _, event := range allEvents {
				unit := e.item(KindUnit, 0, "unit-"+string(event), 0)
				in := validInputs[event]
				in.Items = []string{fmt.Sprint(unit)}
				value := tc.min
				in.Metrics = []ledgerRecordMetric{{Name: tc.name, Value: &value}}
				if !tc.allowedEvents[event] {
					before := dbtest.Dump(t, e.f.db)
					detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
					if !strings.Contains(detail, tc.name) {
						t.Errorf("wrong-event detail = %q, want metric %q named", detail, tc.name)
					}
					recRequireUnchanged(t, e, before)
					continue
				}
				out := recDecode(t, e.record("architect-a", in))
				eventID := EventID(out.Records[0].EventID)
				got := reportedLatestByID(t, e.f, unit, eventID)
				valueGot, ok := got.Metrics[tc.name]
				if !ok || valueGot != tc.min {
					t.Fatalf("event %s metrics = %v, want %s = %v", got.Event, got.Metrics, tc.name, tc.min)
				}
				found := false
				for _, row := range e.metrics(unit) {
					if row.Name == tc.name && row.EventID != nil && *row.EventID == eventID {
						found = true
						if row.Value != tc.min || row.ItemID == nil || *row.ItemID != unit {
							t.Errorf("metric row = %+v, want value %v on item %d", row, tc.min, unit)
						}
						if !row.At.Equal(got.At) {
							t.Errorf("metric at = %v, want event at %v", row.At, got.At)
						}
					}
				}
				if !found {
					t.Errorf("no %s metric row attached to event %d", tc.name, eventID)
				}
			}
			unit := e.item(KindUnit, 0, "unit-invalid", 0)
			before := dbtest.Dump(t, e.f.db)
			nonInteger := tc.distinct
			nonInteger.Items = []string{fmt.Sprint(unit)}
			value := tc.nonInteger
			nonInteger.Metrics = []ledgerRecordMetric{{Name: tc.name, Value: &value}}
			detail := recRequireError(t, e.record("architect-a", nonInteger), apperr.InvalidArgument)
			if !strings.Contains(detail, tc.name) {
				t.Errorf("non-integer detail = %q, want metric %q named", detail, tc.name)
			}
			recRequireUnchanged(t, e, before)

			below := tc.distinct
			below.Items = []string{fmt.Sprint(unit)}
			below.Note = below.Note + " below"
			belowValue := tc.below
			below.Metrics = []ledgerRecordMetric{{Name: tc.name, Value: &belowValue}}
			detail = recRequireError(t, e.record("architect-a", below), apperr.InvalidArgument)
			if !strings.Contains(detail, tc.name) {
				t.Errorf("below-minimum detail = %q, want metric %q named", detail, tc.name)
			}
			recRequireUnchanged(t, e, before)
		})
	}
}

// TestReportedMetricsValidation checks reserved names, name syntax, duplicates,
// negative values and unknown decimal metrics.
func TestReportedMetricsValidation(t *testing.T) {
	t.Parallel()

	t.Run("service names rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		for _, name := range []string{"target-ci", "plan-work-items", "plan-longest-chain", "plan-first-batch"} {
			in := ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
				Metrics: []ledgerRecordMetric{recMetric(name, 1)},
			}
			recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			recRequireUnchanged(t, e, before)
		}
	})

	t.Run("invalid names duplicates and values", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		cases := []struct {
			name    string
			metrics []ledgerRecordMetric
		}{
			{"empty name", []ledgerRecordMetric{recMetric("", 1)}},
			{"uppercase", []ledgerRecordMetric{recMetric("Tokens", 1)}},
			{"underscore", []ledgerRecordMetric{recMetric("a_b", 1)}},
			{"dot", []ledgerRecordMetric{recMetric("a.b", 1)}},
			{"space", []ledgerRecordMetric{recMetric("a b", 1)}},
			{"duplicate fixed", []ledgerRecordMetric{recMetric("tokens", 1), recMetric("tokens", 2)}},
			{"duplicate unknown", []ledgerRecordMetric{recMetric("delta", 1), recMetric("delta", 2)}},
			{"negative fixed", []ledgerRecordMetric{recMetric("tokens", -1)}},
			{"negative unknown", []ledgerRecordMetric{recMetric("delta", -1)}},
			{"missing value", []ledgerRecordMetric{{Name: "tokens"}}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				in := ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Metrics: tc.metrics,
				}
				recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
				recRequireUnchanged(t, e, before)
			})
		}
	})

	t.Run("unknown decimal accepted and zero stored separately", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		out := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventCompleted,
			Metrics: []ledgerRecordMetric{recMetric("latency-ms", 12.5), recMetric("tokens", 0)},
		}))
		reportedID := EventID(out.Records[0].EventID)
		got := reportedLatestByID(t, e.f, unit, reportedID)
		if got.Metrics["latency-ms"] != 12.5 {
			t.Errorf("latency-ms = %v, want 12.5", got.Metrics["latency-ms"])
		}
		if value, ok := got.Metrics["tokens"]; !ok || value != 0 {
			t.Errorf("tokens = %v (present %v), want reported zero", value, ok)
		}

		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted,
		}))
		other := reportedLastEvent(t, e.f, unit)
		if other.Event != EventStarted || len(other.Metrics) != 0 {
			t.Fatalf("unreported event metrics = %v, want empty map", other.Metrics)
		}
		if _, ok := other.Metrics["latency-ms"]; ok {
			t.Error("unreported event contains latency-ms")
		}

		var rows []Metric
		err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
			var readErr error
			rows, readErr = e.f.svc.Metrics(tx, Filter{Item: unit, MetricName: "tokens"})
			return readErr
		})
		if err != nil {
			t.Fatalf("reading metrics: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("tokens metrics = %+v, want one reported row", rows)
		}
		if rows[0].Value != 0 || rows[0].Event != reportedID || rows[0].Name != "tokens" {
			t.Errorf("tokens metric = %+v, want zero attached to event %d", rows[0], reportedID)
		}
	})
}

// TestReportedCreate checks reason and causes on created events, batch
// atomicity, cross-project causes and duplicate creation.
func TestReportedCreate(t *testing.T) {
	t.Parallel()

	t.Run("batch shares reason and causes", func(t *testing.T) {
		t.Parallel()
		e := newCreateEnv(t)
		seed := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindTask, Title: "seed", Issue: createInt(1)})
		seedEvent := createEventsOf(t, e.f, seed)[0].ID
		decision := reportedDecision(t, e.f, e.project, "why")
		out, _ := e.ok("architect", ledgerCreateInput{
			Reason: "both units are needed",
			Causes: []ledgerCauseInput{
				reportedCause("event", int64(seedEvent)),
				reportedCause("decision", int64(decision)),
			},
			Items: []ledgerCreateItemInput{
				{Kind: "unit", Title: "unit one"},
				{Kind: "unit", Title: "unit two"},
			},
		})
		if len(out.Items) != 2 || out.Items[0].Duplicate || out.Items[1].Duplicate {
			t.Fatalf("create output = %+v, want two new items", out.Items)
		}
		wantCauses := []Cause{
			reportedWantCause("event", int64(seedEvent)),
			reportedWantCause("decision", int64(decision)),
		}
		for _, item := range out.Items {
			got := reportedLastEvent(t, e.f, ItemID(item.ID))
			if got.Event != EventCreated || got.Reason != "both units are needed" {
				t.Errorf("item %d created event = %+v, want reason on created event", item.ID, got)
			}
			if len(got.Causes) != len(wantCauses) {
				t.Fatalf("item %d Causes = %+v, want %+v", item.ID, got.Causes, wantCauses)
			}
			for i := range wantCauses {
				if got.Causes[i] != wantCauses[i] {
					t.Errorf("item %d Causes[%d] = %+v, want %+v", item.ID, i, got.Causes[i], wantCauses[i])
				}
			}
		}
	})

	t.Run("whitespace reason and absent causes stay empty", func(t *testing.T) {
		t.Parallel()
		e := newCreateEnv(t)
		out, _ := e.ok("architect", ledgerCreateInput{
			Reason: " \t\n",
			Items:  []ledgerCreateItemInput{{Kind: "unit", Title: "unit"}},
		})
		if len(out.Items) != 1 {
			t.Fatalf("create output = %+v", out.Items)
		}
		got := reportedLastEvent(t, e.f, ItemID(out.Items[0].ID))
		if got.Event != EventCreated || got.Reason != "" || got.Causes == nil || len(got.Causes) != 0 {
			t.Fatalf("created event = %+v, want empty reason and empty causes", got)
		}
	})

	t.Run("bad cause rejects whole batch", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			cause func(*testing.T, *createEnv) ledgerCauseInput
			code  apperr.Code
		}{
			{
				name: "invalid kind",
				cause: func(*testing.T, *createEnv) ledgerCauseInput {
					return reportedCause("item", 1)
				},
				code: apperr.InvalidArgument,
			},
			{
				name: "missing target",
				cause: func(*testing.T, *createEnv) ledgerCauseInput {
					return reportedCause("event", 99999)
				},
				code: apperr.NotFound,
			},
			{
				name: "deleted target",
				cause: func(t *testing.T, e *createEnv) ledgerCauseInput {
					seed := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindTask, Title: "seed"})
					eventID := createEventsOf(t, e.f, seed)[0].ID
					if err := e.f.db.Model(&eventRow{}).Where("id = ?", eventID).
						Updates(map[string]any{"deleted_at": e.f.clock.Now(), "delete_reason": "wrong"}).Error; err != nil {
						t.Fatalf("deleting seed event: %v", err)
					}
					return reportedCause("event", int64(eventID))
				},
				code: apperr.NotFound,
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				e := newCreateEnv(t)
				cause := tc.cause(t, e)
				before := dbtest.Dump(t, e.f.db)
				baselineItems := len(createItemRows(t, e.f))
				input := ledgerCreateInput{
					Causes: []ledgerCauseInput{cause},
					Items: []ledgerCreateItemInput{
						{Kind: "unit", Title: "unit one"},
						{Kind: "unit", Title: "unit two"},
					},
				}
				e.fail("architect", input, tc.code)
				recRequireUnchangedCreate(t, e, before)
				if rows := createItemRows(t, e.f); len(rows) != baselineItems {
					t.Fatalf("failed batch left items: %+v", rows)
				}
			})
		}
	})

	t.Run("cross project cause allowed", func(t *testing.T) {
		t.Parallel()
		e := newCreateEnv(t)
		seed := createSeedItem(t, e.f, itemRow{ProjectID: e.other, Kind: KindTask, Title: "other seed"})
		seedEvent := createEventsOf(t, e.f, seed)[0].ID
		out, _ := e.ok("architect", ledgerCreateInput{
			Causes: []ledgerCauseInput{reportedCause("event", int64(seedEvent))},
			Items:  []ledgerCreateItemInput{{Kind: "unit", Title: "unit"}},
		})
		got := reportedLastEvent(t, e.f, ItemID(out.Items[0].ID))
		if len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(seedEvent)) {
			t.Fatalf("Causes = %+v, want cross-project event %d", got.Causes, seedEvent)
		}
	})

	t.Run("duplicate create does not rewrite existing event", func(t *testing.T) {
		t.Parallel()
		e := newCreateEnv(t)
		decision := reportedDecision(t, e.f, e.project, "first cause")
		first := ledgerCreateInput{
			Reason: "first reason",
			Causes: []ledgerCauseInput{reportedCause("decision", int64(decision))},
			Items:  []ledgerCreateItemInput{{Kind: "unit", Title: "existing unit"}},
		}
		out1, _ := e.ok("architect", first)
		existingID := ItemID(out1.Items[0].ID)
		createdID := createEventsOf(t, e.f, existingID)[0].ID
		beforeDump := dbtest.Dump(t, e.f.db)
		retry := first
		retry.Reason = "ignored retry reason"
		retry.Causes = []ledgerCauseInput{reportedCause("event", int64(createdID))}
		out2, _ := e.ok("architect", retry)
		if len(out2.Items) != 1 || !out2.Items[0].Duplicate || ItemID(out2.Items[0].ID) != existingID {
			t.Fatalf("duplicate create = %+v, want duplicate of %d", out2.Items, existingID)
		}
		recRequireUnchangedCreate(t, e, beforeDump)
		got := reportedLastEvent(t, e.f, existingID)
		if got.Reason != "first reason" || len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("decision", int64(decision)) {
			t.Fatalf("existing created event changed: %+v", got)
		}

		partial := ledgerCreateInput{
			Reason: "second reason",
			Causes: []ledgerCauseInput{reportedCause("event", int64(createdID))},
			Items: []ledgerCreateItemInput{
				{Kind: "unit", Title: "existing unit"},
				{Kind: "unit", Title: "new unit"},
			},
		}
		out3, _ := e.ok("architect", partial)
		if len(out3.Items) != 2 || !out3.Items[0].Duplicate || out3.Items[1].Duplicate {
			t.Fatalf("partial duplicate create = %+v, want first duplicate and second new", out3.Items)
		}
		if got := reportedLastEvent(t, e.f, existingID); got.Reason != "first reason" ||
			len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("decision", int64(decision)) {
			t.Fatalf("partial duplicate rewrote existing event: %+v", got)
		}
		if got, want := len(createEventsOf(t, e.f, existingID)), 1; got != want {
			t.Fatalf("existing item events = %d, want %d", got, want)
		}
		newID := ItemID(out3.Items[1].ID)
		newRecord := reportedLastEvent(t, e.f, newID)
		if newRecord.Reason != "second reason" || len(newRecord.Causes) != 1 ||
			newRecord.Causes[0] != reportedWantCause("event", int64(createdID)) {
			t.Fatalf("new item created event = %+v, want second reason and cause", newRecord)
		}
	})
}

func recRequireUnchangedCreate(t *testing.T, e *createEnv, before string) {
	t.Helper()
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Fatalf("call changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestReportedLandingCause checks REQ-ledger-051 and that session landings keep
// the causes they wrote.
func TestReportedLandingCause(t *testing.T) {
	t.Parallel()

	t.Run("service landing cause is the boarding", func(t *testing.T) {
		t.Parallel()
		r := landingCheckNewRig(t)
		r.session("engineer-1")
		unit := r.unit("unit")
		r.event(newEvent{Item: unit, Event: EventCreated})
		boarded := r.boardAs("engineer-1", unit, landingCheckSHA1)
		if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
			t.Fatalf("checkBoarded: %v", err)
		}
		landed := r.landed(unit)
		if len(landed) != 1 {
			t.Fatalf("landed events = %+v, want 1", landed)
		}
		got := reportedLatestByID(t, r.f, unit, landed[0].ID)
		if got.Reason != "" {
			t.Errorf("service landing Reason = %q, want empty", got.Reason)
		}
		want := []Cause{reportedWantCause("event", int64(boarded))}
		if len(got.Causes) != 1 || got.Causes[0] != want[0] {
			t.Fatalf("service landing Causes = %+v, want %+v", got.Causes, want)
		}
	})

	t.Run("service landing cause is latest boarding after unboard", func(t *testing.T) {
		t.Parallel()
		r := landingCheckNewRig(t)
		r.session("engineer-1")
		unit := r.unit("unit")
		r.event(newEvent{Item: unit, Event: EventCreated})
		r.boardAs("engineer-1", unit, landingCheckSHA1)
		r.event(newEvent{Item: unit, Event: EventUnboarded, Note: "back off"})
		secondBoarded := r.boardAs("engineer-1", unit, landingCheckSHA2)
		if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
			t.Fatalf("checkBoarded: %v", err)
		}
		landed := r.landed(unit)
		if len(landed) != 1 || landed[0].Commit != landingCheckSHA2 {
			t.Fatalf("landed events = %+v, want one with commit %s", landed, landingCheckSHA2)
		}
		got := reportedLatestByID(t, r.f, unit, landed[0].ID)
		want := []Cause{reportedWantCause("event", int64(secondBoarded))}
		if got.Reason != "" || len(got.Causes) != 1 || got.Causes[0] != want[0] {
			t.Fatalf("service landing Reason = %q Causes = %+v, want empty reason and %+v", got.Reason, got.Causes, want)
		}
	})

	t.Run("service landing cause is reboarding after reopen", func(t *testing.T) {
		t.Parallel()
		r := landingCheckNewRig(t)
		r.session("engineer-1")
		unit := r.unit("unit")
		r.event(newEvent{Item: unit, Event: EventCreated})
		firstBoarded := r.boardAs("engineer-1", unit, landingCheckSHA1)
		if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
			t.Fatalf("first checkBoarded: %v", err)
		}
		firstLanded := r.landed(unit)
		if len(firstLanded) != 1 || firstLanded[0].Commit != landingCheckSHA1 {
			t.Fatalf("first landed events = %+v, want one with commit %s", firstLanded, landingCheckSHA1)
		}
		firstRecord := reportedLatestByID(t, r.f, unit, firstLanded[0].ID)
		if len(firstRecord.Causes) != 1 || firstRecord.Causes[0] != reportedWantCause("event", int64(firstBoarded)) {
			t.Fatalf("first landing Causes = %+v, want boarding %d", firstRecord.Causes, firstBoarded)
		}

		r.f.clock.Advance(time.Minute)
		r.event(newEvent{Item: unit, Event: EventReopened, Note: "again"})
		r.event(newEvent{Item: unit, Event: EventStarted})
		secondBoarded := r.boardAs("engineer-1", unit, landingCheckSHA2)
		if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
			t.Fatalf("second checkBoarded: %v", err)
		}
		landed := r.landed(unit)
		if len(landed) != 2 || landed[0].Commit != landingCheckSHA1 || landed[1].Commit != landingCheckSHA2 {
			t.Fatalf("landed events = %+v, want commits %s then %s", landed, landingCheckSHA1, landingCheckSHA2)
		}
		secondRecord := reportedLatestByID(t, r.f, unit, landed[1].ID)
		want := []Cause{reportedWantCause("event", int64(secondBoarded))}
		if len(secondRecord.Causes) != 1 || secondRecord.Causes[0] != want[0] {
			t.Fatalf("second landing Causes = %+v, want boarding %d", secondRecord.Causes, secondBoarded)
		}
	})

	t.Run("session landing keeps its causes", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		decision := reportedDecision(t, e.f, e.project, "manual landing")
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1",
			Causes: []ledgerCauseInput{reportedCause("decision", int64(decision))},
		}))
		got := reportedLastEvent(t, e.f, unit)
		want := []Cause{reportedWantCause("decision", int64(decision))}
		if got.Event != EventLanded || len(got.Causes) != 1 || got.Causes[0] != want[0] {
			t.Fatalf("session landing = %+v, want causes %+v", got, want)
		}
	})
}

// TestReportedFailEachWrite checks atomic rollback on each write statement for
// calls carrying causes, metrics and several items.
func TestReportedFailEachWrite(t *testing.T) {
	t.Parallel()

	t.Run("create with causes and several items", func(t *testing.T) {
		t.Parallel()
		e := newCreateEnv(t)
		seed := createSeedItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindTask, Title: "seed"})
		seedEvent := createEventsOf(t, e.f, seed)[0].ID
		input := ledgerCreateInput{
			Reason: "batch reason",
			Causes: []ledgerCauseInput{reportedCause("event", int64(seedEvent))},
			Items: []ledgerCreateItemInput{
				{Kind: "unit", Title: "fail unit one"},
				{Kind: "unit", Title: "fail unit two"},
			},
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.call("architect", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		var created []ItemID
		for _, row := range createItemRows(t, e.f) {
			if row.Title == "fail unit one" || row.Title == "fail unit two" {
				created = append(created, row.ID)
			}
		}
		if len(created) != 2 {
			t.Fatalf("created items = %v, want two", created)
		}
		for _, id := range created {
			got := reportedLastEvent(t, e.f, id)
			if got.Event != EventCreated || got.Reason != "batch reason" ||
				len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(seedEvent)) {
				t.Errorf("item %d created event = %+v, want reason and cause", id, got)
			}
		}
	})

	t.Run("record with causes and metrics", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := reportedEvents(t, e.f, unit)[0].ID
		occurred := e.f.clock.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		input := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventApproved,
			Reason:     "approved after review",
			OccurredAt: occurred,
			Causes:     []ledgerCauseInput{reportedCause("event", int64(created))},
			Metrics:    []ledgerRecordMetric{recMetric("tokens", 5)},
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.record("architect-a", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		if got := len(e.events(unit)); got != 2 {
			t.Fatalf("events = %d, want created and approved", got)
		}
		got := reportedLastEvent(t, e.f, unit)
		if got.Event != EventApproved || got.Reason != "approved after review" || got.OccurredAt.IsZero() {
			t.Fatalf("approved event = %+v, want reason and occurred_at", got)
		}
		if len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(created)) {
			t.Fatalf("approved Causes = %+v, want created event %d", got.Causes, created)
		}
		if got.Metrics["tokens"] != 5 {
			t.Fatalf("approved metrics = %v, want tokens 5", got.Metrics)
		}
		rows := e.metrics(unit)
		found := false
		for _, row := range rows {
			if row.Name == "tokens" && row.EventID != nil && *row.EventID == got.ID && row.Value == 5 {
				found = true
			}
		}
		if !found {
			t.Fatalf("tokens metric missing from %+v", rows)
		}
	})

	t.Run("record several items with causes", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		u1 := e.item(KindUnit, 0, "u1", 0)
		u2 := e.item(KindUnit, 0, "u2", 0)
		created := reportedEvents(t, e.f, u1)[0].ID
		input := ledgerRecordInput{
			Items:  []string{fmt.Sprint(u1), fmt.Sprint(u2)},
			Event:  EventCompleted,
			Reason: "both finished",
			Causes: []ledgerCauseInput{reportedCause("event", int64(created))},
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.record("architect-a", input)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		for _, unit := range []ItemID{u1, u2} {
			if got := len(e.events(unit)); got != 2 {
				t.Fatalf("item %d events = %d, want created and completed", unit, got)
			}
			got := reportedLastEvent(t, e.f, unit)
			if got.Event != EventCompleted || got.Reason != "both finished" ||
				len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(created)) {
				t.Errorf("item %d completed event = %+v, want reason and cause", unit, got)
			}
		}
	})
}
