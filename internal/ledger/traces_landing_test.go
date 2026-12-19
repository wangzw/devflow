package ledger

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	tlTip1    = "1111111111111111111111111111111111111111"
	tlTip2    = "2222222222222222222222222222222222222222"
	tlCommitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tlCommitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tlCommitC = "cccccccccccccccccccccccccccccccccccccccc"
	tlCommitD = "dddddddddddddddddddddddddddddddddddddddd"
	tlBase    = "0000000000000000000000000000000000000000"
)

type traceLandingEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newTraceLandingEnv(t *testing.T) *traceLandingEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if p, ok := f.external.projectByID(id); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		if p, ok := f.external.projectByName(name); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
	}
	f.sessions.add("engineer-1", project)
	f.sessions.add("architect-a", project)
	return &traceLandingEnv{t: t, f: f, project: project}
}

func (e *traceLandingEnv) unitWithIssue(label string, issue int) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: e.project, Kind: KindUnit, Title: label, Issue: &issue}
	id := queryAddItem(e.t, e.f, row)
	e.f.event(e.t, "architect-a", newEvent{Item: id, Event: EventCreated})
	return id
}

func (e *traceLandingEnv) unitWithoutIssue(label string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: e.project, Kind: KindUnit, Title: label}
	id := queryAddItem(e.t, e.f, row)
	e.f.event(e.t, "architect-a", newEvent{Item: id, Event: EventCreated})
	return id
}

func (e *traceLandingEnv) boarded(item ItemID, commit, base string, commits []string) EventID {
	e.t.Helper()
	return e.f.event(e.t, "engineer-1", newEvent{
		Item: item, Event: EventBoarded, Commit: commit, Base: base,
		Branch: "segment/test", Commits: commits,
	})
}

func (e *traceLandingEnv) serviceLanded(item ItemID, commit string, boarded EventID) EventID {
	e.t.Helper()
	return e.f.event(e.t, "", newEvent{
		Item: item, Event: EventLanded, Commit: commit,
		Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
	})
}

func (e *traceLandingEnv) sessionLanded(item ItemID, commit, base string, commits []string) EventID {
	e.t.Helper()
	return e.f.event(e.t, "engineer-1", newEvent{
		Item: item, Event: EventLanded, Commit: commit, Base: base, Commits: commits,
	})
}

func (e *traceLandingEnv) setOriginsFrom(value ItemID) {
	e.t.Helper()
	if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&positionRow{}).Where("name = ?", originsFromPosition).
			Update("seq", int64(value)).Error
	}); err != nil {
		e.t.Fatalf("setting origins-from to %d: %v", value, err)
	}
}

func (e *traceLandingEnv) segmentCommitsBackfill(commits []string) {
	e.t.Helper()
	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		return commits, nil
	}
}

func tlTraceRows(t *testing.T, f *fixture, event EventID) []originTraceRow {
	t.Helper()
	var rows []originTraceRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace for event %d: %v", event, err)
	}
	return rows
}

func tlRequireTrace(t *testing.T, f *fixture, event EventID) originTraceRow {
	t.Helper()
	rows := tlTraceRows(t, f, event)
	if len(rows) != 1 {
		t.Fatalf("origin trace rows for event %d = %d, want 1", event, len(rows))
	}
	return rows[0]
}

func tlFixRows(t *testing.T, f *fixture, event EventID) []originTraceFixRow {
	t.Helper()
	var rows []originTraceFixRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Order("fix_commit ASC").Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace fixes for event %d: %v", event, err)
	}
	return rows
}

func tlFixCommits(rows []originTraceFixRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.FixCommit
	}
	return out
}

func tlAssertUntriedFixes(t *testing.T, f *fixture, event EventID, want ...string) {
	t.Helper()
	rows := tlFixRows(t, f, event)
	if got := tlFixCommits(rows); !slices.Equal(got, want) {
		t.Fatalf("origin trace fixes for event %d = %v, want %v", event, got, want)
	}
	for _, row := range rows {
		if row.State != TraceFixUntried || row.Detail != "" || row.Timeouts != 0 || row.TracedAt != nil {
			t.Errorf("origin trace fix %+v, want untried with empty detail, zero timeouts and nil traced_at", row)
		}
	}
}

func tlSegmentCommits(t *testing.T, f *fixture, event EventID) []string {
	t.Helper()
	var rows []segmentCommitRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Order(`"commit" ASC`).Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading segment commits for event %d: %v", event, err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Commit
	}
	return out
}

func tlCountRows(t *testing.T, f *fixture, table string, where string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Table(table).Where(where, args...).Count(&count).Error
	}); err != nil {
		t.Fatalf("counting rows in %s: %v", table, err)
	}
	return count
}

func tlAssertNoTrace(t *testing.T, f *fixture, event EventID) {
	t.Helper()
	if n := tlCountRows(t, f, "origin_traces", "event_id = ?", event); n != 0 {
		t.Fatalf("origin_traces rows for event %d = %d, want 0", event, n)
	}
	if n := tlCountRows(t, f, "origin_trace_fixes", "event_id = ?", event); n != 0 {
		t.Fatalf("origin_trace_fixes rows for event %d = %d, want 0", event, n)
	}
}

func tlReadTraces(t *testing.T, f *fixture, item ItemID) []OriginTrace {
	t.Helper()
	var traces map[ItemID][]OriginTrace
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		traces, err = f.svc.Traces(tx, []ItemID{item})
		return err
	}); err != nil {
		t.Fatalf("reading Traces for item %d: %v", item, err)
	}
	return traces[item]
}

func tlStartTraceWorker(t *testing.T, svc *service) {
	t.Helper()
	if err := svc.traces.start(t.Context()); err != nil {
		t.Fatalf("starting trace worker: %v", err)
	}
	t.Cleanup(svc.traces.stop)
	traceWaitFor(t, "trace worker idle", svc.Idle)
}

// TestTraceLandingServiceCopiesBoardedSegmentCommits checks a service landing copies every segment commit of its boarded event.
func TestTraceLandingServiceCopiesBoardedSegmentCommits(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tlTip1, tlBase, []string{tlCommitC, tlCommitA, tlCommitB})
	landed := e.serviceLanded(unit, tlTip1, boarded)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.ItemID != unit || trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Errorf("origin trace = %+v, want pending for unit %d with detail %q", trace, unit, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB, tlCommitC)
}

// TestTraceLandingSessionWithBase checks a session landing with base copies its own segment commits.
func TestTraceLandingSessionWithBase(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tlTip2, tlBase, []string{tlCommitB, tlCommitA})

	trace := tlRequireTrace(t, e.f, landed)
	if trace.ItemID != unit || trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Errorf("origin trace = %+v, want pending for unit %d with detail %q", trace, unit, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB)
	if got := tlSegmentCommits(t, e.f, landed); !reflect.DeepEqual(got, []string{tlCommitA, tlCommitB}) {
		t.Errorf("landed segment commits = %v, want the session landing commits", got)
	}
}

// TestTraceLandingSessionWithoutBase checks a session landing without base uses its single commit.
func TestTraceLandingSessionWithoutBase(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tlCommitA, "", nil)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.ItemID != unit || trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Errorf("origin trace = %+v, want pending for unit %d with detail %q", trace, unit, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA)
	if got := tlSegmentCommits(t, e.f, landed); len(got) != 0 {
		t.Errorf("landed segment commits = %v, want none", got)
	}
}

// TestTraceLandingEligibility checks units at or before origins-from and units without an issue get no trace.
func TestTraceLandingEligibility(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	preUpgrade := e.unitWithIssue("pre-upgrade", 41)
	e.setOriginsFrom(preUpgrade)
	noIssue := e.unitWithoutIssue("no issue")
	after := e.unitWithIssue("after upgrade", 42)

	preLanded := e.sessionLanded(preUpgrade, tlCommitA, "", nil)
	noIssueLanded := e.sessionLanded(noIssue, tlCommitB, "", nil)
	afterLanded := e.sessionLanded(after, tlCommitC, "", nil)

	tlAssertNoTrace(t, e.f, preLanded)
	tlAssertNoTrace(t, e.f, noIssueLanded)
	trace := tlRequireTrace(t, e.f, afterLanded)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
		t.Errorf("after-upgrade trace = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, afterLanded, tlCommitC)
}

// TestTraceLandingServiceUnknownThenBackfilled checks a service landing without segment commits gets them after backfill and is then traced.
func TestTraceLandingServiceUnknownThenBackfilled(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tlTip1, tlBase, nil)
	landed := e.serviceLanded(unit, tlTip1, boarded)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailFixUnknown || trace.TracedAt != nil {
		t.Fatalf("origin trace before backfill = %+v, want pending with detail %q", trace, traceDetailFixUnknown)
	}
	if got := tlFixRows(t, e.f, landed); len(got) != 0 {
		t.Fatalf("origin trace fixes before backfill = %+v, want none", got)
	}

	e.segmentCommitsBackfill([]string{tlCommitB, tlCommitA})
	if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
		t.Fatalf("fillSegments: %v", err)
	}
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("origin trace after backfill = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB)
	if got := tlSegmentCommits(t, e.f, boarded); !reflect.DeepEqual(got, []string{tlCommitA, tlCommitB}) {
		t.Errorf("boarded segment commits = %v, want the backfilled commits", got)
	}

	e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id != e.project {
			return external.Facts{}, nil
		}
		return external.Facts{Issues: []external.Issue{{Number: 42, Type: traceIssueTypeBug}}}, nil
	}
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
		return []external.Blamed{{Commit: tlCommitD, Lines: 2}}, nil
	}
	if err := e.f.svc.traces.run(t.Context()); err != nil {
		t.Fatalf("trace worker run: %v", err)
	}
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TraceReady || trace.Detail != "" || trace.TracedAt == nil {
		t.Errorf("origin trace after tracing = %+v, want ready with traced_at", trace)
	}
	for _, fix := range tlFixRows(t, e.f, landed) {
		if fix.State != TraceReady || fix.Detail != "" || fix.TracedAt == nil {
			t.Errorf("origin trace fix after tracing = %+v, want ready with traced_at", fix)
		}
	}
}

// TestTraceLandingSessionWithBaseUnknownThenBackfilled checks a session landing with base gets fixes when its segment commits are backfilled.
func TestTraceLandingSessionWithBaseUnknownThenBackfilled(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	landed := e.sessionLanded(unit, tlTip2, tlBase, nil)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailFixUnknown || trace.TracedAt != nil {
		t.Fatalf("origin trace before backfill = %+v, want pending with detail %q", trace, traceDetailFixUnknown)
	}
	if got := tlFixRows(t, e.f, landed); len(got) != 0 {
		t.Fatalf("origin trace fixes before backfill = %+v, want none", got)
	}

	e.segmentCommitsBackfill([]string{tlCommitB, tlCommitA})
	if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
		t.Fatalf("fillSegments: %v", err)
	}
	trace = tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced || trace.TracedAt != nil {
		t.Fatalf("origin trace after backfill = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB)
	if got := tlSegmentCommits(t, e.f, landed); !reflect.DeepEqual(got, []string{tlCommitA, tlCommitB}) {
		t.Errorf("landed segment commits = %v, want the backfilled commits", got)
	}
}

// TestTraceLandingDuplicateDoesNotCreateRows checks duplicate landing registration leaves the original trace and fixes in place.
func TestTraceLandingDuplicateDoesNotCreateRows(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	in := ledgerRecordInput{
		Items:  []string{fmt.Sprint(unit)},
		Event:  EventLanded,
		Commit: tlCommitA,
	}
	first := recDecode(t, e.f.call(t, "engineer-1", "record", in))
	eventID := EventID(first.Records[0].EventID)
	if first.Records[0].Duplicate {
		t.Fatalf("first landing = %+v, want not duplicate", first.Records[0])
	}
	trace := tlRequireTrace(t, e.f, eventID)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
		t.Fatalf("origin trace = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, eventID, tlCommitA)

	second := recDecode(t, e.f.call(t, "engineer-1", "record", in))
	if !second.Records[0].Duplicate || EventID(second.Records[0].EventID) != eventID {
		t.Fatalf("second landing = %+v, want duplicate of %d", second.Records[0], eventID)
	}
	if n := tlCountRows(t, e.f, "origin_traces", "item_id = ?", unit); n != 1 {
		t.Errorf("origin_traces rows for item %d = %d, want 1", unit, n)
	}
	if n := tlCountRows(t, e.f, "origin_trace_fixes", "event_id = ?", eventID); n != 1 {
		t.Errorf("origin_trace_fixes rows for event %d = %d, want 1", eventID, n)
	}
}

// TestTraceLandingTwoManualLandingsCreateTraces checks two session landings each get a trace and the later one is current.
func TestTraceLandingTwoManualLandingsCreateTraces(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	first := e.sessionLanded(unit, tlCommitA, "", nil)
	second := e.sessionLanded(unit, tlCommitB, "", nil)
	tlAssertUntriedFixes(t, e.f, first, tlCommitA)
	tlAssertUntriedFixes(t, e.f, second, tlCommitB)

	traces := tlReadTraces(t, e.f, unit)
	if len(traces) != 2 {
		t.Fatalf("traces = %+v, want 2", traces)
	}
	if traces[0].Event != first || traces[0].Current || traces[1].Event != second || !traces[1].Current {
		t.Errorf("trace events/current = %d/%v, %d/%v; want %d/false, %d/true",
			traces[0].Event, traces[0].Current, traces[1].Event, traces[1].Current, first, second)
	}
	if len(traces[0].Fixes) != 1 || traces[0].Fixes[0].Commit != tlCommitA ||
		len(traces[1].Fixes) != 1 || traces[1].Fixes[0].Commit != tlCommitB {
		t.Errorf("trace fixes = %+v / %+v, want single commits %s / %s",
			traces[0].Fixes, traces[1].Fixes, tlCommitA, tlCommitB)
	}
}

// TestTraceLandingFailEachWrite checks failing any write during landing registration leaves no partial trace or commits.
func TestTraceLandingFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	do := func() error {
		return e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			session, err := e.f.sessions.ByName(w.tx, "engineer-1")
			if err != nil {
				return err
			}
			w.by = session.ID
			_, err = w.addEvent(newEvent{
				Item: unit, Event: EventLanded, Commit: tlTip2, Base: tlBase,
				Commits: []string{tlCommitA, tlCommitB},
			})
			return err
		})
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

	if n := tlCountRows(t, e.f, "origin_traces", "item_id = ?", unit); n != 1 {
		t.Fatalf("origin_traces rows after FailEachWrite = %d, want 1", n)
	}
	var landed EventID
	if err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var rows []eventRow
		if err := tx.Where("item_id = ? AND event = ? AND deleted_at IS NULL", unit, EventLanded).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != 1 {
			return fmt.Errorf("landed event rows = %d, want 1", len(rows))
		}
		landed = rows[0].ID
		return nil
	}); err != nil {
		t.Fatalf("loading landed event after FailEachWrite: %v", err)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB)
	if got := tlSegmentCommits(t, e.f, landed); !reflect.DeepEqual(got, []string{tlCommitA, tlCommitB}) {
		t.Errorf("landed segment commits after FailEachWrite = %v, want %v", got, []string{tlCommitA, tlCommitB})
	}
}

// TestTraceSegmentBackfillFailEachWrite checks failing any write during segment backfill leaves no partial segments or trace fixes.
func TestTraceSegmentBackfillFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newTraceLandingEnv(t)
	unit := e.unitWithIssue("bug unit", 42)
	boarded := e.boarded(unit, tlTip1, tlBase, nil)
	landed := e.serviceLanded(unit, tlTip1, boarded)
	tlRequireTrace(t, e.f, landed)
	tlAssertUntriedFixes(t, e.f, landed)
	e.segmentCommitsBackfill([]string{tlCommitA, tlCommitB})

	do := func() error {
		return e.f.svc.landing.fillSegments(t.Context())
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

	trace := tlRequireTrace(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
		t.Errorf("origin trace after FailEachWrite = %+v, want pending with detail %q", trace, traceDetailNotTraced)
	}
	tlAssertUntriedFixes(t, e.f, landed, tlCommitA, tlCommitB)
	if got := tlSegmentCommits(t, e.f, boarded); !reflect.DeepEqual(got, []string{tlCommitA, tlCommitB}) {
		t.Errorf("boarded segment commits after FailEachWrite = %v, want %v", got, []string{tlCommitA, tlCommitB})
	}
}

// TestTraceBackfillWakesWorker checks segment backfill wakes the trace worker without waiting for its interval.
func TestTraceBackfillWakesWorker(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(e *traceLandingEnv, unit ItemID) EventID
	}{
		{
			name: "boarded",
			setup: func(e *traceLandingEnv, unit ItemID) EventID {
				boarded := e.boarded(unit, tlTip1, tlBase, nil)
				return e.serviceLanded(unit, tlTip1, boarded)
			},
		},
		{
			name: "landed with base",
			setup: func(e *traceLandingEnv, unit ItemID) EventID {
				return e.sessionLanded(unit, tlTip2, tlBase, nil)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newTraceLandingEnv(t)
			unit := e.unitWithIssue("bug unit", 42)
			landed := tc.setup(e, unit)
			tlRequireTrace(t, e.f, landed)

			e.segmentCommitsBackfill([]string{tlCommitA})
			e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
				if id != e.project {
					return external.Facts{}, nil
				}
				return external.Facts{Issues: []external.Issue{{Number: 42, Type: traceIssueTypeBug}}}, nil
			}
			var calls atomic.Int32
			blamed := make(chan struct{}, 1)
			e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
				calls.Add(1)
				select {
				case blamed <- struct{}{}:
				default:
				}
				return []external.Blamed{{Commit: tlCommitD, Lines: 2}}, nil
			}

			tlStartTraceWorker(t, e.f.svc)
			if got := calls.Load(); got != 0 {
				t.Fatalf("Blame calls before backfill = %d, want 0", got)
			}
			if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
				t.Fatalf("fillSegments: %v", err)
			}
			traceWaitSignal(t, "trace worker wake after backfill", blamed)
			traceWaitFor(t, "trace worker idle after wake", e.f.svc.Idle)
			if got := calls.Load(); got != 1 {
				t.Errorf("Blame calls after wake = %d, want 1", got)
			}
			trace := tlRequireTrace(t, e.f, landed)
			if trace.State != TraceReady {
				t.Errorf("origin trace after wake = %+v, want ready", trace)
			}
		})
	}
}
