package ledger

import (
	"context"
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
	tdcCommit1 = "1010101010101010101010101010101010101010"
	tdcCommit2 = "2020202020202020202020202020202020202020"
	tdcCommit3 = "3030303030303030303030303030303030303030"
	tdcCommit4 = "4040404040404040404040404040404040404040"
	tdcTip1    = "4141414141414141414141414141414141414141"
	tdcTip2    = "4242424242424242424242424242424242424242"
	tdcBase    = "5050505050505050505050505050505050505050"
	tdcBase2   = "6060606060606060606060606060606060606060"
	tdcOrigin  = "7070707070707070707070707070707070707070"
)

type tdcTraceSnapshot struct {
	Trace originTraceRow
	Fixes []originTraceFixRow
	Lines []originTraceLineRow
}

func tdcFactsBug(e *traceLandingEnv, issues ...int) {
	e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id != e.project {
			return external.Facts{}, nil
		}
		list := make([]external.Issue, 0, len(issues))
		for _, issue := range issues {
			list = append(list, external.Issue{Number: issue, Type: traceIssueTypeBug})
		}
		return external.Facts{Issues: list}, nil
	}
}

func tdcSetBlame(e *traceLandingEnv, originCommit string, lines int) {
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
		return []external.Blamed{{Commit: originCommit, Lines: lines}}, nil
	}
}

func tdcAddOrigin(t *testing.T, e *traceLandingEnv) ItemID {
	t.Helper()
	origin := e.unitWithoutIssue("origin")
	e.sessionLanded(origin, tdcOrigin, "", nil)
	return origin
}

func tdcRunTraces(t *testing.T, e *traceLandingEnv) {
	t.Helper()
	if err := e.f.svc.traces.run(t.Context()); err != nil {
		t.Fatalf("trace worker run: %v", err)
	}
}

func tdcDeleteEvent(t *testing.T, e *traceLandingEnv, as string, event EventID, reason string) {
	t.Helper()
	res := e.f.call(t, as, "delete", map[string]any{"event": int64(event), "reason": reason})
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.delete status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
}

func tdcCorrectEvent(t *testing.T, e *traceLandingEnv, as string, args map[string]any) {
	t.Helper()
	res := e.f.call(t, as, "correct", args)
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.correct status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
}

func tdcLineRows(t *testing.T, f *fixture, event EventID) []originTraceLineRow {
	t.Helper()
	var rows []originTraceLineRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).
			Order(`fix_commit ASC, "commit" ASC`).Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace lines for event %d: %v", event, err)
	}
	return rows
}

func tdcSnapshot(t *testing.T, f *fixture, event EventID) tdcTraceSnapshot {
	t.Helper()
	return tdcTraceSnapshot{
		Trace: tlRequireTrace(t, f, event),
		Fixes: tlFixRows(t, f, event),
		Lines: tdcLineRows(t, f, event),
	}
}

func tdcRequireSnapshotUnchanged(t *testing.T, label string, before, after tdcTraceSnapshot) {
	t.Helper()
	if !reflect.DeepEqual(before.Trace, after.Trace) {
		t.Errorf("%s trace = %+v, want unchanged %+v", label, after.Trace, before.Trace)
	}
	if !reflect.DeepEqual(before.Fixes, after.Fixes) {
		t.Errorf("%s fixes = %+v, want unchanged %+v", label, after.Fixes, before.Fixes)
	}
	if !reflect.DeepEqual(before.Lines, after.Lines) {
		t.Errorf("%s lines = %+v, want unchanged %+v", label, after.Lines, before.Lines)
	}
}

func tdcLastSeq(t *testing.T, f *fixture) int64 {
	t.Helper()
	var seq int64
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = f.svc.LastSeq(tx)
		return err
	}); err != nil {
		t.Fatalf("loading last sequence: %v", err)
	}
	return seq
}

func tdcChanges(t *testing.T, f *fixture, after int64) []Change {
	t.Helper()
	var out []Change
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		out, err = f.svc.Changes(tx, after, 0)
		return err
	}); err != nil {
		t.Fatalf("loading changes: %v", err)
	}
	return out
}

func tdcInsertSegments(t *testing.T, f *fixture, event EventID, commits []string) {
	t.Helper()
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		for _, commit := range commits {
			if err := tx.Create(&segmentCommitRow{EventID: event, Commit: commit}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("inserting segment commits for event %d: %v", event, err)
	}
}

func tdcResolveBase(short, full string) func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
	return func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		switch sha {
		case short, full:
			return external.Commit{SHA: full}, external.CommitExists, nil
		default:
			return external.Commit{}, external.CommitMissing, nil
		}
	}
}

func tdcEventRow(t *testing.T, f *fixture, id EventID) eventRow {
	t.Helper()
	var rows []eventRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("id = ?", id).Limit(1).Find(&rows).Error
	}); err != nil {
		t.Fatalf("loading event %d: %v", id, err)
	}
	if len(rows) != 1 {
		t.Fatalf("event %d has %d rows, want 1", id, len(rows))
	}
	return rows[0]
}

func tdcAssertNoRows(t *testing.T, f *fixture, event EventID) {
	t.Helper()
	for _, table := range []string{"origin_traces", "origin_trace_fixes", "origin_trace_lines"} {
		if n := tlCountRows(t, f, table, "event_id = ?", event); n != 0 {
			t.Errorf("%s rows for event %d = %d, want 0", table, event, n)
		}
	}
}

// TestTraceDeleteLaterLandingKeepsEarlier deletes the later of two session
// landings and checks the earlier trace becomes current with its rows unchanged.
func TestTraceDeleteLaterLandingKeepsEarlier(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	origin := tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	first := e.sessionLanded(unit, tdcTip1, "", nil)
	second := e.sessionLanded(unit, tdcTip2, "", nil)
	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 3)
	tdcRunTraces(t, e)

	traces := tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || traces[0].Event != first || traces[0].Current ||
		traces[1].Event != second || !traces[1].Current {
		t.Fatalf("traces before delete = %+v, want first not current and second current", traces)
	}
	beforeFirst := tdcSnapshot(t, e.f, first)
	baseline := tdcLastSeq(t, e.f)

	tdcDeleteEvent(t, e, "engineer-1", second, "duplicate landing")

	tdcAssertNoRows(t, e.f, second)
	tdcRequireSnapshotUnchanged(t, "earlier landing", beforeFirst, tdcSnapshot(t, e.f, first))
	traces = tlReadTraces(t, e.f, unit)
	if len(traces) != 1 || traces[0].Event != first || !traces[0].Current || traces[0].State != TraceReady {
		t.Fatalf("traces after delete = %+v, want only ready current landing %d", traces, first)
	}
	if len(traces[0].Lines) != 1 || traces[0].Lines[0].Fix != tdcTip1 ||
		traces[0].Lines[0].Commit != tdcOrigin || traces[0].Lines[0].Unit != origin || traces[0].Lines[0].Lines != 3 {
		t.Errorf("trace lines after delete = %+v, want origin line for landing %s", traces[0].Lines, tdcTip1)
	}
	changes := tdcChanges(t, e.f, baseline)
	if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(second) {
		t.Errorf("changes after delete = %+v, want one event-deleted for %d", changes, second)
	}
}

// TestTraceDeleteNonTraceEventKeepsTrace deletes an event with no trace rows
// and checks another event's trace is unchanged.
func TestTraceDeleteNonTraceEventKeepsTrace(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	submitted := e.f.event(t, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: tdcCommit1})
	landed := e.sessionLanded(unit, tdcTip1, "", nil)
	before := tdcSnapshot(t, e.f, landed)

	tdcDeleteEvent(t, e, "engineer-1", submitted, "submitted recorded by mistake")

	tdcRequireSnapshotUnchanged(t, "landing trace", before, tdcSnapshot(t, e.f, landed))
}

// TestTraceDeleteBoardedKeepsCopiedFixes deletes a boarded event whose service
// landing already copied its fix commits and checks the trace is unchanged.
func TestTraceDeleteBoardedKeepsCopiedFixes(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	landed := e.serviceLanded(unit, tdcTip1, boarded)
	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 2)
	tdcRunTraces(t, e)
	before := tdcSnapshot(t, e.f, landed)
	if before.Trace.State != TraceReady {
		t.Fatalf("service landing trace before delete = %+v, want ready", before.Trace)
	}

	tdcDeleteEvent(t, e, "engineer-1", boarded, "boarding recorded by mistake")

	tdcRequireSnapshotUnchanged(t, "service landing trace", before, tdcSnapshot(t, e.f, landed))
	if got := tlSegmentCommits(t, e.f, boarded); len(got) != 0 {
		t.Errorf("boarded segment commits after delete = %v, want none", got)
	}
}

// TestTraceDeleteBoardedBackfillsFixes deletes a boarded event whose segment
// commits exist while its service landing has only an origin trace row.
func TestTraceDeleteBoardedBackfillsFixes(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tdcTip1, tdcBase, nil)
	landed := e.serviceLanded(unit, tdcTip1, boarded)
	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailFixUnknown {
		t.Fatalf("trace before delete = %+v, want pending with detail %q", trace, traceDetailFixUnknown)
	}
	tlAssertUntriedFixes(t, e.f, landed)
	tdcInsertSegments(t, e.f, boarded, []string{tdcCommit2, tdcCommit1})

	tdcDeleteEvent(t, e, "engineer-1", boarded, "boarding recorded by mistake")

	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("trace after delete = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tdcCommit1, tdcCommit2)
	if got := tlSegmentCommits(t, e.f, boarded); len(got) != 0 {
		t.Errorf("boarded segment commits after delete = %v, want none", got)
	}

	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 2)
	tdcRunTraces(t, e)
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TraceReady || trace.Detail != "" || trace.TracedAt == nil {
		t.Errorf("trace after tracing = %+v, want ready with traced_at", trace)
	}
}

// TestTraceDeleteBoardedUnknownMarksUnavailable deletes a boarded event whose
// segment commits were never computed and marks the landing trace unavailable.
func TestTraceDeleteBoardedUnknownMarksUnavailable(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tdcTip1, tdcBase, nil)
	landed := e.serviceLanded(unit, tdcTip1, boarded)
	if trace := tlRequireTrace(t, e.f, landed); trace.State != TracePending || trace.Detail != traceDetailFixUnknown {
		t.Fatalf("trace before delete = %+v, want pending with detail %q", trace, traceDetailFixUnknown)
	}
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now().UTC()

	tdcDeleteEvent(t, e, "engineer-1", boarded, "boarding recorded by mistake")

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != "unavailable" || trace.Detail != "fix commits unknown: boarding deleted" ||
		trace.TracedAt == nil || !trace.TracedAt.Equal(at) || trace.TracedAt.Location() != time.UTC {
		t.Errorf("trace after delete = %+v, want unavailable with detail fix commits unknown: boarding deleted and traced_at %v UTC", trace, at)
	}
	if fixes := tlFixRows(t, e.f, landed); len(fixes) != 0 {
		t.Errorf("trace fixes after delete = %+v, want none", fixes)
	}
	if lines := tdcLineRows(t, e.f, landed); len(lines) != 0 {
		t.Errorf("trace lines after delete = %+v, want none", lines)
	}
	traces := tlReadTraces(t, e.f, unit)
	if len(traces) != 1 || traces[0].State != "unavailable" || traces[0].Detail != "fix commits unknown: boarding deleted" ||
		len(traces[0].Lines) != 0 {
		t.Errorf("traces after delete = %+v, want unavailable with no lines", traces)
	}
}

func tdcResetPendingWithoutFixes(t *testing.T, f *fixture, event EventID) {
	t.Helper()
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Where("event_id = ?", event).Delete(&originTraceFixRow{}).Error; err != nil {
			return err
		}
		return tx.Model(&originTraceRow{}).Where("event_id = ?", event).
			Updates(map[string]any{"state": TracePending, "detail": traceDetailFixUnknown, "traced_at": nil}).Error
	}); err != nil {
		t.Fatalf("resetting trace for event %d to pending without fixes: %v", event, err)
	}
}

// TestTraceDeleteBoardedSkipsSessionLanding checks boarded deletion and segment
// backfill only touch service landings, leaving a session landing with a
// boarded cause unchanged.
func TestTraceDeleteBoardedSkipsSessionLanding(t *testing.T) {
	t.Parallel()

	t.Run("delete boarded", func(t *testing.T) {
		t.Parallel()
		e := newTraceLandingEnv(t)
		unit := e.unitWithIssue("bug unit", 42)
		boarded := e.boarded(unit, tdcTip1, tdcBase, nil)
		sessionLanded := e.f.event(t, "engineer-1", newEvent{
			Item: unit, Event: EventLanded, Commit: tdcTip2,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		tdcResetPendingWithoutFixes(t, e.f, sessionLanded)
		serviceLanded := e.serviceLanded(unit, tdcTip1, boarded)
		before := tdcSnapshot(t, e.f, sessionLanded)
		if row := tdcEventRow(t, e.f, sessionLanded); row.By == nil {
			t.Fatalf("session landing event %d has nil by", sessionLanded)
		}

		tdcDeleteEvent(t, e, "engineer-1", boarded, "boarding recorded by mistake")

		tdcRequireSnapshotUnchanged(t, "session landing trace", before, tdcSnapshot(t, e.f, sessionLanded))
		serviceTrace := tlRequireTrace(t, e.f, serviceLanded)
		if serviceTrace.State != "unavailable" || serviceTrace.Detail != "fix commits unknown: boarding deleted" {
			t.Errorf("service landing trace after delete = %+v, want unavailable with boarding deleted detail", serviceTrace)
		}
	})

	t.Run("segment backfill", func(t *testing.T) {
		t.Parallel()
		e := newTraceLandingEnv(t)
		unit := e.unitWithIssue("bug unit", 42)
		boarded := e.boarded(unit, tdcTip1, tdcBase, nil)
		sessionLanded := e.f.event(t, "engineer-1", newEvent{
			Item: unit, Event: EventLanded, Commit: tdcTip2,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		tdcResetPendingWithoutFixes(t, e.f, sessionLanded)
		before := tdcSnapshot(t, e.f, sessionLanded)
		e.segmentCommitsBackfill([]string{tdcCommit2, tdcCommit1})

		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}

		if got := tlSegmentCommits(t, e.f, boarded); !reflect.DeepEqual(got, []string{tdcCommit1, tdcCommit2}) {
			t.Fatalf("boarded segment commits = %v, want [%s %s]", got, tdcCommit1, tdcCommit2)
		}
		tdcRequireSnapshotUnchanged(t, "session landing trace", before, tdcSnapshot(t, e.f, sessionLanded))
	})
}

// TestTraceDeleteCorrectFixedCase runs the fixed scenario of two manual
// landings, correcting the earlier base, deleting the later landing and
// deleting the boarded event behind a service landing.
func TestTraceDeleteCorrectFixedCase(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	origin := tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	first := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	second := e.sessionLanded(unit, tdcTip2, "", nil)

	traces := tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || traces[0].Event != first || traces[1].Event != second || !traces[1].Current {
		t.Fatalf("initial traces = %+v, want first not current and second current", traces)
	}
	beforeSecond := tdcSnapshot(t, e.f, second)

	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3, tdcCommit4}, nil
	}
	baseline := tdcLastSeq(t, e.f)
	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(first), "why": "wrong base", "base": "7654321",
	})
	firstTrace := tlRequireTrace(t, e.f, first)
	if firstTrace.State != TracePending || firstTrace.Detail != traceDetailNotTraced || firstTrace.TracedAt != nil {
		t.Fatalf("rebuilt trace = %+v, want pending with detail %q", firstTrace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, first, tdcCommit3, tdcCommit4)
	if lines := tdcLineRows(t, e.f, first); len(lines) != 0 {
		t.Errorf("rebuilt trace lines = %+v, want none", lines)
	}
	tdcRequireSnapshotUnchanged(t, "later landing", beforeSecond, tdcSnapshot(t, e.f, second))
	traces = tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || traces[0].Current || !traces[1].Current || traces[0].State != TracePending {
		t.Fatalf("traces after correct = %+v, want rebuilt first pending and second current", traces)
	}
	if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventCorrected {
		t.Errorf("changes after correct = %+v, want one event-corrected", changes)
	}

	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 2)
	tdcRunTraces(t, e)
	traces = tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || !traces[1].Current || traces[0].State != TraceReady || traces[1].State != TraceReady ||
		len(traces[0].Lines) != 2 || traces[0].Lines[0].Unit != origin || traces[0].Lines[1].Unit != origin {
		t.Fatalf("traces after retrace = %+v, want both ready with second current", traces)
	}
	beforeFirst := tdcSnapshot(t, e.f, first)
	tdcDeleteEvent(t, e, "engineer-1", second, "duplicate landing")
	tdcAssertNoRows(t, e.f, second)
	tdcRequireSnapshotUnchanged(t, "earlier landing after delete", beforeFirst, tdcSnapshot(t, e.f, first))
	traces = tlReadTraces(t, e.f, unit)
	if len(traces) != 1 || traces[0].Event != first || !traces[0].Current || traces[0].State != TraceReady {
		t.Fatalf("traces after delete = %+v, want first ready and current", traces)
	}

	other := e.unitWithIssue("other bug unit", 43)
	boarded := e.boarded(other, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	landed := e.serviceLanded(other, tdcTip1, boarded)
	serviceTrace := tdcSnapshot(t, e.f, landed)
	if serviceTrace.Trace.State != TracePending {
		t.Fatalf("service landing trace = %+v, want pending", serviceTrace.Trace)
	}
	tdcDeleteEvent(t, e, "engineer-1", boarded, "boarding recorded by mistake")
	tdcRequireSnapshotUnchanged(t, "service landing trace", serviceTrace, tdcSnapshot(t, e.f, landed))
}

// TestTraceCorrectEarlierLandingRebuildsAndRetraces corrects a base on an
// earlier landing, checks old trace rows are replaced, and retraces it.
func TestTraceCorrectEarlierLandingRebuildsAndRetraces(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	first := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	second := e.sessionLanded(unit, tdcTip2, "", nil)
	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 2)
	tdcRunTraces(t, e)
	if traces := tlReadTraces(t, e.f, unit); len(traces) != 2 || traces[0].State != TraceReady || !traces[1].Current {
		t.Fatalf("traces before correct = %+v, want both ready with second current", traces)
	}
	beforeSecond := tdcSnapshot(t, e.f, second)
	baseline := tdcLastSeq(t, e.f)

	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3, tdcCommit4}, nil
	}
	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(first), "why": "wrong base", "base": "7654321",
	})

	trace := tlRequireTrace(t, e.f, first)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("rebuilt trace = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, first, tdcCommit3, tdcCommit4)
	if lines := tdcLineRows(t, e.f, first); len(lines) != 0 {
		t.Errorf("rebuilt trace lines = %+v, want none", lines)
	}
	tdcRequireSnapshotUnchanged(t, "later landing", beforeSecond, tdcSnapshot(t, e.f, second))
	traces := tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || traces[0].Current || !traces[1].Current || traces[0].State != TracePending {
		t.Fatalf("traces after correct = %+v, want rebuilt first pending and second current", traces)
	}
	if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventCorrected {
		t.Errorf("changes after correct = %+v, want one event-corrected", changes)
	}
	afterCorrect := tdcLastSeq(t, e.f)

	tdcRunTraces(t, e)
	trace = tlRequireTrace(t, e.f, first)
	if trace.State != TraceReady || trace.Detail != "" || trace.TracedAt == nil {
		t.Errorf("retraced landing = %+v, want ready with traced_at", trace)
	}
	tdcRequireSnapshotUnchanged(t, "later landing after retrace", beforeSecond, tdcSnapshot(t, e.f, second))
	traces = tlReadTraces(t, e.f, unit)
	if len(traces) != 2 || traces[0].State != TraceReady || !traces[1].Current || len(traces[0].Lines) != 2 {
		t.Errorf("traces after retrace = %+v, want ready first and current second", traces)
	}
	if got := tdcLastSeq(t, e.f); got != afterCorrect {
		t.Errorf("LastSeq after retrace = %d, want unchanged %d", got, afterCorrect)
	}
}

// TestTraceCorrectClearsBaseUsesSingleCommit clears a landing's base and
// checks the trace is rebuilt with that landing's commit as the fix commit.
func TestTraceCorrectClearsBaseUsesSingleCommit(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	tdcFactsBug(e, 42)
	tdcSetBlame(e, tdcOrigin, 2)
	tdcRunTraces(t, e)
	if trace := tlRequireTrace(t, e.f, landed); trace.State != TraceReady {
		t.Fatalf("trace before clear = %+v, want ready", trace)
	}
	baseline := tdcLastSeq(t, e.f)

	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(landed), "why": "no base", "base": "",
	})

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("rebuilt trace = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tdcTip1)
	if lines := tdcLineRows(t, e.f, landed); len(lines) != 0 {
		t.Errorf("rebuilt trace lines = %+v, want none", lines)
	}
	if segments := tlSegmentCommits(t, e.f, landed); len(segments) != 0 {
		t.Errorf("segment commits after clearing base = %v, want none", segments)
	}
	if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventCorrected {
		t.Errorf("changes after clearing base = %+v, want one event-corrected", changes)
	}

	tdcRunTraces(t, e)
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TraceReady || trace.Detail != "" {
		t.Errorf("retraced landing = %+v, want ready", trace)
	}
	if fixes := tlFixRows(t, e.f, landed); len(fixes) != 1 || fixes[0].FixCommit != tdcTip1 || fixes[0].State != TraceReady {
		t.Errorf("trace fixes after retrace = %+v, want single ready fix %s", fixes, tdcTip1)
	}
}

// TestTraceCorrectUncomputableBaseThenBackfill checks a corrected base whose
// segment commits cannot be computed rebuilds an empty fix list and is filled
// by the background landing worker.
func TestTraceCorrectUncomputableBaseThenBackfill(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, apperr.New(apperr.ExternalUnavailable, "git unavailable")
	}

	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(landed), "why": "wrong base", "base": "7654321",
	})

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailFixUnknown || trace.TracedAt != nil {
		t.Fatalf("trace after uncomputable base = %+v, want pending with detail %q", trace, traceDetailFixUnknown)
	}
	if fixes := tlFixRows(t, e.f, landed); len(fixes) != 0 {
		t.Errorf("trace fixes after uncomputable base = %+v, want none", fixes)
	}
	if segments := tlSegmentCommits(t, e.f, landed); len(segments) != 0 {
		t.Errorf("segment commits after uncomputable base = %v, want none", segments)
	}

	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("background SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3, tdcCommit4}, nil
	}
	if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
		t.Fatalf("fillSegments: %v", err)
	}
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Errorf("trace after backfill = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tdcCommit3, tdcCommit4)
	if segments := tlSegmentCommits(t, e.f, landed); !reflect.DeepEqual(segments, []string{tdcCommit3, tdcCommit4}) {
		t.Errorf("segment commits after backfill = %v, want %v", segments, []string{tdcCommit3, tdcCommit4})
	}
}

// TestTraceCorrectPreUpgradeUnitNoTrace corrects a landing base on a unit at
// or before origins-from and checks no trace is rebuilt.
func TestTraceCorrectPreUpgradeUnitNoTrace(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("pre-upgrade bug unit", 42)
	e.setOriginsFrom(unit)
	landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	tlAssertNoTrace(t, e.f, landed)
	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3, tdcCommit4}, nil
	}

	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(landed), "why": "wrong base", "base": "7654321",
	})

	tdcAssertNoRows(t, e.f, landed)
}

// TestTraceCorrectOtherFieldsKeepTrace checks corrections that do not change a
// landing's base leave its trace rows untouched.
func TestTraceCorrectOtherFieldsKeepTrace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args func(EventID) map[string]any
	}{
		{
			name: "reason only",
			args: func(event EventID) map[string]any {
				return map[string]any{"event": int64(event), "why": "fix reason", "reason": "new reason"}
			},
		},
		{
			name: "same base with reason",
			args: func(event EventID) map[string]any {
				return map[string]any{
					"event": int64(event), "why": "same base", "base": "5050505", "reason": "new reason",
				}
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newTraceLandingEnv(t)
			unit := e.unitWithIssue("bug unit", 42)
			landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
			before := tdcSnapshot(t, e.f, landed)
			segmentBefore := tlSegmentCommits(t, e.f, landed)
			if tc.name == "same base with reason" {
				e.f.external.ResolveCommitFn = tdcResolveBase("5050505", tdcBase)
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					return []string{"should-not-write"}, nil
				}
			} else {
				e.f.external.ResolveCommitFn = func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
					t.Error("ResolveCommit called for a reason-only correction")
					return external.Commit{}, external.CommitMissing, nil
				}
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					t.Error("SegmentCommits called for a reason-only correction")
					return nil, nil
				}
			}
			baseline := tdcLastSeq(t, e.f)

			tdcCorrectEvent(t, e, "architect-a", tc.args(landed))

			tdcRequireSnapshotUnchanged(t, "landing trace", before, tdcSnapshot(t, e.f, landed))
			if got := tlSegmentCommits(t, e.f, landed); !reflect.DeepEqual(got, segmentBefore) {
				t.Errorf("segment commits = %v, want unchanged %v", got, segmentBefore)
			}
			if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventCorrected {
				t.Errorf("changes after correction = %+v, want one event-corrected", changes)
			}
		})
	}
}

// TestTraceCorrectWakesWorker checks correcting a landing base wakes the
// running trace worker and retraces the rebuilt fixes.
func TestTraceCorrectWakesWorker(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	tdcAddOrigin(t, e)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1})
	tdcFactsBug(e, 42)
	var mu sync.Mutex
	var calls []string
	blamed := make(chan struct{}, 16)
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		mu.Lock()
		calls = append(calls, commit)
		mu.Unlock()
		select {
		case blamed <- struct{}{}:
		default:
		}
		return []external.Blamed{{Commit: tdcOrigin, Lines: 2}}, nil
	}
	tdcRunTraces(t, e)
	for {
		select {
		case <-blamed:
			continue
		default:
		}
		break
	}
	tlStartTraceWorker(t, e.f.svc)
	mu.Lock()
	before := len(calls)
	mu.Unlock()

	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3}, nil
	}
	tdcCorrectEvent(t, e, "architect-a", map[string]any{
		"event": int64(landed), "why": "wrong base", "base": "7654321",
	})
	traceWaitSignal(t, "trace worker wake after base correction", blamed)
	traceWaitFor(t, "trace worker idle after base correction", e.f.svc.Idle)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TraceReady || trace.Detail != "" {
		t.Errorf("trace after wake = %+v, want ready", trace)
	}
	fixes := tlFixRows(t, e.f, landed)
	if len(fixes) != 1 || fixes[0].State != TraceReady || fixes[0].TracedAt == nil {
		t.Errorf("fixes after wake = %+v, want single ready fix %s", fixes, tdcCommit3)
	}
	mu.Lock()
	gotCalls := append([]string(nil), calls[before:]...)
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != tdcCommit3 {
		t.Errorf("Blame calls after wake = %v, want [%s]", gotCalls, tdcCommit3)
	}
}

// TestTraceDeleteFailEachWrite fails every write statement of deleting a
// landing with trace rows and checks each failure rolls back.
func TestTraceDeleteFailEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("session landing", func(t *testing.T) {
		t.Parallel()
		e := newTraceLandingEnv(t)
		tdcAddOrigin(t, e)
		unit := e.unitWithIssue("bug unit", 42)
		landed := e.sessionLanded(unit, tdcTip1, "", nil)
		tdcFactsBug(e, 42)
		tdcSetBlame(e, tdcOrigin, 2)
		tdcRunTraces(t, e)
		baseline := tdcLastSeq(t, e.f)
		args := map[string]any{"event": int64(landed), "reason": "wrong landing"}

		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.f.call(t, "engineer-1", "delete", args)
			if res.Status != http.StatusOK || res.Code != "" {
				return fmt.Errorf("delete status %d code %q", res.Status, res.Code)
			}
			return nil
		})

		if row := tdcEventRow(t, e.f, landed); row.DeletedAt == nil {
			t.Fatalf("landed event after FailEachWrite = %+v, want deleted", row)
		}
		tdcAssertNoRows(t, e.f, landed)
		if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventDeleted {
			t.Errorf("changes after FailEachWrite = %+v, want one event-deleted", changes)
		}
	})

	t.Run("boarded with unknown segments", func(t *testing.T) {
		t.Parallel()
		e := newTraceLandingEnv(t)
		unit := e.unitWithIssue("bug unit", 42)
		boarded := e.boarded(unit, tdcTip1, tdcBase, nil)
		landed := e.serviceLanded(unit, tdcTip1, boarded)
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now().UTC()
		baseline := tdcLastSeq(t, e.f)
		args := map[string]any{"event": int64(boarded), "reason": "boarding recorded by mistake"}

		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.f.call(t, "engineer-1", "delete", args)
			if res.Status != http.StatusOK || res.Code != "" {
				return fmt.Errorf("delete status %d code %q", res.Status, res.Code)
			}
			return nil
		})

		if row := tdcEventRow(t, e.f, boarded); row.DeletedAt == nil {
			t.Fatalf("boarded event after FailEachWrite = %+v, want deleted", row)
		}
		trace := tlRequireTrace(t, e.f, landed)
		if trace.State != "unavailable" || trace.Detail != "fix commits unknown: boarding deleted" ||
			trace.TracedAt == nil || !trace.TracedAt.Equal(at) {
			t.Errorf("trace after FailEachWrite = %+v, want unavailable with detail fix commits unknown: boarding deleted and traced_at %v", trace, at)
		}
		if changes := tdcChanges(t, e.f, baseline); len(changes) != 1 || changes[0].Kind != ChangeEventDeleted {
			t.Errorf("changes after FailEachWrite = %+v, want one event-deleted", changes)
		}
	})
}

// TestTraceCorrectFailEachWrite fails every write statement of correcting a
// landing base with trace rows and checks each failure rolls back.
func TestTraceCorrectFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tdcTip1, tdcBase, []string{tdcCommit1, tdcCommit2})
	e.f.external.ResolveCommitFn = tdcResolveBase("7654321", tdcBase2)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != tdcTip1 || base != tdcBase2 {
			t.Errorf("SegmentCommits(%q, %q), want %q, %q", tip, base, tdcTip1, tdcBase2)
		}
		return []string{tdcCommit3, tdcCommit4}, nil
	}
	baseline := tdcLastSeq(t, e.f)
	args := map[string]any{"event": int64(landed), "why": "wrong base", "base": "7654321"}

	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.f.call(t, "architect-a", "correct", args)
		if res.Status != http.StatusOK || res.Code != "" {
			return fmt.Errorf("correct status %d code %q", res.Status, res.Code)
		}
		return nil
	})

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("trace after FailEachWrite = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tdcCommit3, tdcCommit4)
	if lines := tdcLineRows(t, e.f, landed); len(lines) != 0 {
		t.Errorf("trace lines after FailEachWrite = %+v, want none", lines)
	}
	changes := tdcChanges(t, e.f, baseline)
	if len(changes) != 1 || changes[0].Kind != ChangeEventCorrected {
		t.Errorf("changes after FailEachWrite = %+v, want one event-corrected", changes)
	}
}
