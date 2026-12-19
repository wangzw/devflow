package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type traceWorkerEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	issue   int
}

func newTraceWorkerEnv(t *testing.T) *traceWorkerEnv {
	t.Helper()
	f := newFixture(t)
	env := &traceWorkerEnv{
		t:       t,
		f:       f,
		project: f.external.addProject("example/app"),
		issue:   42,
	}
	env.factsBug()
	return env
}

func (e *traceWorkerEnv) facts(issues ...external.Issue) {
	e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id != e.project {
			return external.Facts{}, nil
		}
		return external.Facts{Issues: issues}, nil
	}
}

func (e *traceWorkerEnv) factsBug() {
	e.factsBugIssues(e.issue)
}

func (e *traceWorkerEnv) factsBugIssues(issues ...int) {
	list := make([]external.Issue, 0, len(issues))
	for _, issue := range issues {
		list = append(list, external.Issue{Number: issue, Type: "Bug"})
	}
	e.facts(list...)
}

func (e *traceWorkerEnv) unit(label, landingCommit string) (ItemID, EventID) {
	e.t.Helper()
	return e.unitWithIssue(e.issue, label, landingCommit)
}

func (e *traceWorkerEnv) unitWithIssue(issue int, label, landingCommit string) (ItemID, EventID) {
	return e.unitInProject(e.project, issue, label, landingCommit)
}

func (e *traceWorkerEnv) unitInProject(project external.ProjectID, issue int, label, landingCommit string) (ItemID, EventID) {
	e.t.Helper()
	item := queryAddItem(e.t, e.f, itemRow{
		ProjectID: project, Kind: KindUnit, Title: label, Issue: &issue,
	})
	e.f.event(e.t, "", newEvent{Item: item, Event: EventCreated})
	landed := e.f.event(e.t, "", newEvent{Item: item, Event: EventLanded, Commit: landingCommit})
	return item, landed
}

func (e *traceWorkerEnv) addTrace(event EventID, item ItemID, commits ...string) {
	e.t.Helper()
	if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return insertOriginTrace(tx, event, item, commits)
	}); err != nil {
		e.t.Fatalf("inserting origin trace: %v", err)
	}
}

func (e *traceWorkerEnv) originUnit(label, commit string) ItemID {
	e.t.Helper()
	item := queryAddItem(e.t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: label})
	e.f.event(e.t, "", newEvent{Item: item, Event: EventLanded, Commit: commit})
	return item
}

func (e *traceWorkerEnv) selfSegment(item ItemID, tip, writerCommit string) {
	e.t.Helper()
	e.f.event(e.t, "", newEvent{
		Item: item, Event: EventBoarded, Commit: tip, Base: "base", Commits: []string{writerCommit},
	})
}

func (e *traceWorkerEnv) runErr(ctx context.Context) error {
	return e.f.svc.traces.run(ctx)
}

func (e *traceWorkerEnv) run() {
	e.t.Helper()
	if err := e.runErr(e.t.Context()); err != nil {
		e.t.Fatalf("trace worker run: %v", err)
	}
}

func traceWorkerTraceRow(t *testing.T, f *fixture, event EventID) originTraceRow {
	t.Helper()
	var rows []originTraceRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Limit(1).Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace for event %d: %v", event, err)
	}
	if len(rows) != 1 {
		t.Fatalf("origin trace rows for event %d = %d, want 1", event, len(rows))
	}
	return rows[0]
}

func traceWorkerFixRows(t *testing.T, f *fixture, event EventID) []originTraceFixRow {
	t.Helper()
	var rows []originTraceFixRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Order("fix_commit ASC").Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace fixes for event %d: %v", event, err)
	}
	return rows
}

func traceWorkerFixRow(t *testing.T, f *fixture, event EventID, commit string) originTraceFixRow {
	t.Helper()
	for _, row := range traceWorkerFixRows(t, f, event) {
		if row.FixCommit == commit {
			return row
		}
	}
	t.Fatalf("fix %q missing for event %d", commit, event)
	return originTraceFixRow{}
}

func traceWorkerLineRows(t *testing.T, f *fixture, event EventID) []originTraceLineRow {
	t.Helper()
	var rows []originTraceLineRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Order(`fix_commit ASC, "commit" ASC`).Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading origin trace lines for event %d: %v", event, err)
	}
	return rows
}

func traceWorkerTraces(t *testing.T, f *fixture, id ItemID) []OriginTrace {
	t.Helper()
	var traces map[ItemID][]OriginTrace
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		traces, err = f.svc.Traces(tx, []ItemID{id})
		return err
	}); err != nil {
		t.Fatalf("reading Traces for item %d: %v", id, err)
	}
	return traces[id]
}

func traceWorkerAssertPtrTime(t *testing.T, label string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("%s = %v, want %v in UTC", label, got, want.UTC())
	}
}

type traceBlameLog struct {
	mu      sync.Mutex
	commits []string
}

func (l *traceBlameLog) add(commit string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.commits = append(l.commits, commit)
}

func (l *traceBlameLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.commits...)
}

func traceTimeoutError() error {
	return apperr.Wrap(apperr.ExternalUnavailable, external.ErrBlameTimeout, "timed out (30 seconds)")
}

func traceWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func traceWaitSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

func startTraceWorker(t *testing.T, svc *service) {
	t.Helper()
	if err := svc.traces.start(t.Context()); err != nil {
		t.Fatalf("starting trace worker: %v", err)
	}
	t.Cleanup(svc.traces.stop)
	traceWaitFor(t, "trace worker idle", svc.Idle)
}

type traceNoWakeBlame struct {
	calls   atomic.Int32
	release chan struct{}
	once    sync.Once
}

func (b *traceNoWakeBlame) fn(ctx context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
	b.calls.Add(1)
	select {
	case <-b.release:
		return []external.Blamed{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *traceNoWakeBlame) unblock() {
	b.once.Do(func() { close(b.release) })
}

func traceStartNoWakeWorker(t *testing.T, e *traceWorkerEnv) (EventID, *traceNoWakeBlame) {
	t.Helper()
	unit, landed := e.unit("unit", "landing")
	blame := &traceNoWakeBlame{release: make(chan struct{})}
	e.f.external.BlameFn = blame.fn
	startTraceWorker(t, e.f.svc)
	e.addTrace(landed, unit, "fix1")
	if !e.f.svc.traces.idle() {
		t.Fatal("trace worker is not idle before the non-waking write")
	}
	t.Cleanup(func() {
		e.f.svc.traces.stop()
		blame.unblock()
	})
	return landed, blame
}

func traceAssertNotWoken(t *testing.T, e *traceWorkerEnv, landed EventID, blame *traceNoWakeBlame, label string) {
	t.Helper()
	if !e.f.svc.traces.idle() {
		t.Errorf("trace worker woken by %s", label)
	}
	e.f.clock.Advance(30 * time.Second)
	if !e.f.svc.traces.idle() {
		t.Errorf("trace worker not idle after advancing clock following %s", label)
	}
	if got := blame.calls.Load(); got != 0 {
		t.Errorf("Blame calls after %s = %d, want 0", label, got)
	}
	if trace := traceWorkerTraceRow(t, e.f, landed); trace.State != "pending" || trace.Detail != "not traced yet" {
		t.Errorf("trace after %s = %+v, want pending not traced yet", label, trace)
	}
}

// TestTraceWorkerStateMapping checks mapping of each Blame outcome to a fix
// and whole landing state, including timeout precedence and invalid-argument
// rejections.
func TestTraceWorkerStateMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		err          error
		wantState    string
		wantDetail   string
		wantTimeouts int
	}{
		{
			name:       "merge commit",
			err:        apperr.New(apperr.InvalidArgument, "merge commit"),
			wantState:  "unavailable",
			wantDetail: "merge commit",
		},
		{
			name:       "commit no longer exists",
			err:        apperr.New(apperr.InvalidArgument, "commit no longer exists"),
			wantState:  "unavailable",
			wantDetail: "commit no longer exists",
		},
		{
			name:       "ambiguous commit id",
			err:        apperr.New(apperr.InvalidArgument, "ambiguous commit id"),
			wantState:  "unavailable",
			wantDetail: "ambiguous commit id",
		},
		{
			name:       "other invalid argument",
			err:        apperr.New(apperr.InvalidArgument, "invalid revision"),
			wantState:  "unavailable",
			wantDetail: "invalid revision",
		},
		{
			name:       "external unavailable",
			err:        apperr.New(apperr.ExternalUnavailable, "clone history is incomplete"),
			wantState:  "pending",
			wantDetail: "clone history is incomplete",
		},
		{
			name:       "plain git failure",
			err:        errors.New("git blame failed"),
			wantState:  "pending",
			wantDetail: "git blame failed",
		},
		{
			name:         "timeout before error code",
			err:          apperr.Wrap(apperr.InvalidArgument, external.ErrBlameTimeout, "merge commit"),
			wantState:    "pending",
			wantDetail:   "timed out (30 seconds)",
			wantTimeouts: 1,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newTraceWorkerEnv(t)
			unit, landed := e.unit("unit", "landing")
			e.addTrace(landed, unit, "fix1")
			e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
				return nil, tc.err
			}
			at := e.f.clock.Now()
			e.run()
			fix := traceWorkerFixRow(t, e.f, landed, "fix1")
			if fix.State != tc.wantState || fix.Detail != tc.wantDetail || fix.Timeouts != tc.wantTimeouts {
				t.Errorf("fix = %+v, want state %s detail %q timeouts %d", fix, tc.wantState, tc.wantDetail, tc.wantTimeouts)
			}
			traceWorkerAssertPtrTime(t, "fix TracedAt", fix.TracedAt, at)
			trace := traceWorkerTraceRow(t, e.f, landed)
			if trace.State != tc.wantState || trace.Detail != tc.wantDetail {
				t.Errorf("trace = %+v, want state %s detail %q", trace, tc.wantState, tc.wantDetail)
			}
			traceWorkerAssertPtrTime(t, "trace TracedAt", trace.TracedAt, at)
			if lines := traceWorkerLineRows(t, e.f, landed); len(lines) != 0 {
				t.Errorf("lines = %+v, want none", lines)
			}
		})
	}
}

// TestTraceWorkerTimeoutSequence checks repeated timeouts, a non-timeout
// pending attempt that keeps the count, and the third timeout turning
// unavailable.
func TestTraceWorkerTimeoutSequence(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")

	var calls int
	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		calls++
		switch calls {
		case 1, 2, 4:
			return nil, traceTimeoutError()
		case 3:
			return nil, apperr.New(apperr.ExternalUnavailable, "clone history is incomplete")
		default:
			return nil, errors.New("unexpected extra Blame call")
		}
	}

	round := func(label string) time.Time {
		t.Helper()
		e.f.clock.Advance(10 * time.Minute)
		at := e.f.clock.Now()
		e.run()
		return at
	}

	t1 := round("first timeout")
	fix := traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != "pending" || fix.Detail != "timed out (30 seconds)" || fix.Timeouts != 1 {
		t.Fatalf("after first timeout fix = %+v, want pending timeout with timeouts 1", fix)
	}
	traceWorkerAssertPtrTime(t, "round 1 fix TracedAt", fix.TracedAt, t1)
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "pending" || trace.Detail != "timed out (30 seconds)" {
		t.Fatalf("after first timeout trace = %+v, want pending timeout", trace)
	}
	traceWorkerAssertPtrTime(t, "round 1 trace TracedAt", trace.TracedAt, t1)

	t2 := round("second timeout")
	fix = traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != "pending" || fix.Detail != "timed out (30 seconds)" || fix.Timeouts != 2 {
		t.Fatalf("after second timeout fix = %+v, want pending timeout with timeouts 2", fix)
	}
	traceWorkerAssertPtrTime(t, "round 2 fix TracedAt", fix.TracedAt, t2)

	t3 := round("unreadable clone")
	fix = traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != TracePending || fix.Detail != "clone history is incomplete" || fix.Timeouts != 2 {
		t.Fatalf("after non-timeout failure fix = %+v, want pending detail without changing timeouts", fix)
	}
	traceWorkerAssertPtrTime(t, "round 3 fix TracedAt", fix.TracedAt, t3)
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != "clone history is incomplete" {
		t.Fatalf("after non-timeout failure trace = %+v, want pending with clone reason", trace)
	}

	t4 := round("third timeout")
	fix = traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != "unavailable" || fix.Detail != "timed out 3 times" || fix.Timeouts != 3 {
		t.Fatalf("after third timeout fix = %+v, want unavailable with timed out 3 times", fix)
	}
	traceWorkerAssertPtrTime(t, "round 4 fix TracedAt", fix.TracedAt, t4)
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "unavailable" || trace.Detail != "timed out 3 times" {
		t.Fatalf("after third timeout trace = %+v, want unavailable with timed out 3 times", trace)
	}
	traceWorkerAssertPtrTime(t, "round 4 trace TracedAt", trace.TracedAt, t4)

	round("after unavailable")
	if calls != 4 {
		t.Errorf("Blame calls after terminal = %d, want 4", calls)
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "unavailable" || trace.Detail != "timed out 3 times" {
		t.Errorf("terminal trace changed = %+v", trace)
	}
	traceWorkerAssertPtrTime(t, "terminal trace TracedAt", trace.TracedAt, t4)
}

// TestTraceWorkerTimeoutClearedOnSuccess checks that a successful Blame clears
// the accumulated timeout count.
func TestTraceWorkerTimeoutClearedOnSuccess(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")
	origin := e.originUnit("origin", "writer1")

	var calls int
	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		calls++
		if calls <= 2 {
			return nil, traceTimeoutError()
		}
		return []external.Blamed{{Commit: "writer1", Lines: 4}}, nil
	}

	e.f.clock.Advance(time.Minute)
	e.run()
	e.f.clock.Advance(time.Minute)
	e.run()
	fix := traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != "pending" || fix.Timeouts != 2 {
		t.Fatalf("before success fix = %+v, want pending with timeouts 2", fix)
	}

	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	e.run()
	fix = traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != "ready" || fix.Detail != "" || fix.Timeouts != 0 {
		t.Fatalf("after success fix = %+v, want ready with timeouts cleared", fix)
	}
	traceWorkerAssertPtrTime(t, "success fix TracedAt", fix.TracedAt, at)
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "ready" || trace.Detail != "" {
		t.Fatalf("trace after success = %+v, want ready", trace)
	}
	traceWorkerAssertPtrTime(t, "success trace TracedAt", trace.TracedAt, at)
	lines := traceWorkerLineRows(t, e.f, landed)
	if len(lines) != 1 || lines[0].FixCommit != "fix1" || lines[0].Commit != "writer1" ||
		lines[0].OriginItemID == nil || *lines[0].OriginItemID != origin || lines[0].Lines != 4 {
		t.Errorf("lines after success = %+v, want writer1 mapped to origin %d", lines, origin)
	}
}

// TestTraceWorkerMixedUnavailableReady checks that one unavailable fix and one
// ready fix leave the landing ready while keeping the unavailable reason.
func TestTraceWorkerMixedUnavailableReady(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "a-merge", "b-good")
	origin := e.originUnit("origin", "writer-good")
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		if commit == "a-merge" {
			return nil, apperr.New(apperr.InvalidArgument, "merge commit")
		}
		return []external.Blamed{{Commit: "writer-good", Lines: 5}}, nil
	}
	at := e.f.clock.Now()
	e.run()

	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "ready" || trace.Detail != "" {
		t.Fatalf("trace = %+v, want ready", trace)
	}
	traceWorkerAssertPtrTime(t, "trace TracedAt", trace.TracedAt, at)
	merge := traceWorkerFixRow(t, e.f, landed, "a-merge")
	if merge.State != "unavailable" || merge.Detail != "merge commit" {
		t.Errorf("merge fix = %+v, want unavailable merge commit", merge)
	}
	good := traceWorkerFixRow(t, e.f, landed, "b-good")
	if good.State != "ready" || good.Detail != "" || good.Timeouts != 0 {
		t.Errorf("good fix = %+v, want ready", good)
	}
	gotTraces := traceWorkerTraces(t, e.f, unit)
	if len(gotTraces) != 1 {
		t.Fatalf("Traces = %+v, want one trace", gotTraces)
	}
	wantFixes := []TraceFix{
		{Commit: "a-merge", State: "unavailable", Detail: "merge commit", TracedAt: merge.TracedAt.UTC()},
		{Commit: "b-good", State: "ready", TracedAt: good.TracedAt.UTC()},
	}
	if !reflect.DeepEqual(gotTraces[0].Fixes, wantFixes) {
		t.Errorf("Traces Fixes = %+v, want %+v", gotTraces[0].Fixes, wantFixes)
	}
	wantLines := []TraceLine{{Fix: "b-good", Commit: "writer-good", Unit: origin, Lines: 5}}
	if !reflect.DeepEqual(gotTraces[0].Lines, wantLines) {
		t.Errorf("Traces Lines = %+v, want %+v", gotTraces[0].Lines, wantLines)
	}
}

// TestTraceWorkerAllUnavailableDetail checks all-unavailable traces join
// distinct fix reasons in fix-commit order.
func TestTraceWorkerAllUnavailableDetail(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "a-merge", "b-gone", "c-merge")
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		switch commit {
		case "a-merge", "c-merge":
			return nil, apperr.New(apperr.InvalidArgument, "merge commit")
		case "b-gone":
			return nil, apperr.New(apperr.InvalidArgument, "commit no longer exists")
		default:
			return nil, errors.New("unexpected commit " + commit)
		}
	}
	at := e.f.clock.Now()
	e.run()

	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TraceUnavailable || trace.Detail != "merge commit; commit no longer exists" {
		t.Errorf("trace = %+v, want unavailable with ordered deduplicated reasons", trace)
	}
	traceWorkerAssertPtrTime(t, "trace TracedAt", trace.TracedAt, at)
	for _, tc := range []struct {
		commit string
		detail string
	}{
		{commit: "a-merge", detail: "merge commit"},
		{commit: "b-gone", detail: "commit no longer exists"},
		{commit: "c-merge", detail: "merge commit"},
	} {
		fix := traceWorkerFixRow(t, e.f, landed, tc.commit)
		if fix.State != TraceUnavailable || fix.Detail != tc.detail {
			t.Errorf("fix %s = %+v, want unavailable detail %q", tc.commit, fix, tc.detail)
		}
	}
}

// TestTraceWorkerPendingDetailAndOrder checks pending fix details follow attempt
// time and the next Blame calls retry in that order.
func TestTraceWorkerPendingDetailAndOrder(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "a-fix", "b-fix")

	start := e.f.clock.Now()
	if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		for _, fix := range []struct {
			commit   string
			detail   string
			tracedAt time.Time
		}{
			{commit: "a-fix", detail: "seed a", tracedAt: start.Add(-time.Minute)},
			{commit: "b-fix", detail: "seed b", tracedAt: start.Add(-2 * time.Minute)},
		} {
			if err := tx.Model(&originTraceFixRow{}).
				Where("event_id = ? AND fix_commit = ?", landed, fix.commit).
				Updates(map[string]any{
					"state": TracePending, "detail": fix.detail,
					"timeouts": 1, "traced_at": fix.tracedAt.UTC(),
				}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding pending fixes: %v", err)
	}

	var log traceBlameLog
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		log.add(commit)
		switch commit {
		case "a-fix":
			e.f.clock.Advance(30 * time.Second)
			return nil, apperr.New(apperr.ExternalUnavailable, "git blame failed")
		case "b-fix":
			return nil, apperr.New(apperr.ExternalUnavailable, "clone history is incomplete")
		default:
			return nil, errors.New("unexpected commit " + commit)
		}
	}

	e.run()
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"b-fix", "a-fix"}) {
		t.Fatalf("first round Blame calls = %v, want [b-fix a-fix]", got)
	}
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != "clone history is incomplete" {
		t.Fatalf("after first round trace = %+v, want earlier pending reason", trace)
	}
	traceWorkerAssertPtrTime(t, "first round trace TracedAt", trace.TracedAt, start.Add(30*time.Second))
	aFix := traceWorkerFixRow(t, e.f, landed, "a-fix")
	if aFix.State != TracePending || aFix.Detail != "git blame failed" || aFix.Timeouts != 1 {
		t.Errorf("a-fix = %+v, want pending git blame failed with timeouts 1", aFix)
	}
	traceWorkerAssertPtrTime(t, "a-fix TracedAt", aFix.TracedAt, start.Add(30*time.Second))
	bFix := traceWorkerFixRow(t, e.f, landed, "b-fix")
	if bFix.State != TracePending || bFix.Detail != "clone history is incomplete" || bFix.Timeouts != 1 {
		t.Errorf("b-fix = %+v, want pending clone history incomplete with timeouts 1", bFix)
	}
	traceWorkerAssertPtrTime(t, "b-fix TracedAt", bFix.TracedAt, start)

	before := len(log.snapshot())
	e.run()
	if got := log.snapshot()[before:]; !reflect.DeepEqual(got, []string{"b-fix", "a-fix"}) {
		t.Fatalf("second round Blame calls = %v, want [b-fix a-fix]", got)
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != "clone history is incomplete" {
		t.Errorf("after second round trace = %+v, want earlier pending reason", trace)
	}
	traceWorkerAssertPtrTime(t, "second round trace TracedAt", trace.TracedAt, start.Add(time.Minute))
}

// TestTraceWorkerNoLinesAndSelfLines checks empty blame results, self-only
// lines and partial self-line filtering.
func TestTraceWorkerNoLinesAndSelfLines(t *testing.T) {
	t.Parallel()

	t.Run("empty blame results", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix1")
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			return []external.Blamed{}, nil
		}
		at := e.f.clock.Now()
		e.run()
		fix := traceWorkerFixRow(t, e.f, landed, "fix1")
		if fix.State != TraceReady || fix.Detail != "" || fix.Timeouts != 0 {
			t.Errorf("fix = %+v, want ready", fix)
		}
		trace := traceWorkerTraceRow(t, e.f, landed)
		if trace.State != "unavailable" || trace.Detail != "no changed or deleted lines" {
			t.Errorf("trace = %+v, want unavailable with no changed or deleted lines", trace)
		}
		traceWorkerAssertPtrTime(t, "trace TracedAt", trace.TracedAt, at)
		if lines := traceWorkerLineRows(t, e.f, landed); len(lines) != 0 {
			t.Errorf("lines = %+v, want none", lines)
		}
	})

	t.Run("self lines only", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix1")
		e.selfSegment(unit, "tip-self", "self-writer")
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			return []external.Blamed{{Commit: "self-writer", Lines: 3}}, nil
		}
		e.run()
		fix := traceWorkerFixRow(t, e.f, landed, "fix1")
		if fix.State != TraceReady || fix.Detail != "" {
			t.Errorf("fix = %+v, want ready", fix)
		}
		trace := traceWorkerTraceRow(t, e.f, landed)
		if trace.State != "unavailable" || trace.Detail != "all changed lines were written by this unit" {
			t.Errorf("trace = %+v, want unavailable with all changed lines self", trace)
		}
		if lines := traceWorkerLineRows(t, e.f, landed); len(lines) != 0 {
			t.Errorf("lines = %+v, want self rows removed", lines)
		}
	})

	t.Run("self excluded unmatched kept", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix1")
		e.selfSegment(unit, "tip-self", "self-writer")
		origin := e.originUnit("origin", "other-writer")
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			return []external.Blamed{
				{Commit: "self-writer", Lines: 2},
				{Commit: "other-writer", Lines: 5},
				{Commit: "unknown-writer", Lines: 1},
			}, nil
		}
		e.run()
		trace := traceWorkerTraceRow(t, e.f, landed)
		if trace.State != TraceReady || trace.Detail != "" {
			t.Fatalf("trace = %+v, want ready", trace)
		}
		lines := traceWorkerLineRows(t, e.f, landed)
		if len(lines) != 2 {
			t.Fatalf("lines = %+v, want only other and unmatched", lines)
		}
		for _, line := range lines {
			if line.Commit == "self-writer" {
				t.Errorf("self line remained in origin_trace_lines: %+v", line)
			}
		}
		gotTraces := traceWorkerTraces(t, e.f, unit)
		if len(gotTraces) != 1 {
			t.Fatalf("Traces = %+v, want one", gotTraces)
		}
		want := []TraceLine{
			{Fix: "fix1", Commit: "other-writer", Unit: origin, Lines: 5},
			{Fix: "fix1", Commit: "unknown-writer", Unit: 0, Lines: 1},
		}
		if !reflect.DeepEqual(gotTraces[0].Lines, want) {
			t.Errorf("Traces Lines = %+v, want %+v", gotTraces[0].Lines, want)
		}
	})
}

// TestTraceWorkerBudget checks the two-minute per-landing round budget, the
// untried-before-pending ordering and timeout progression with one unreadable
// fix commit.
func TestTraceWorkerBudget(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	commits := []string{"fix01", "fix02", "fix03", "fix04", "fix05", "fix06", "fix07", "fix08"}
	e.addTrace(landed, unit, commits...)

	var log traceBlameLog
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		log.add(commit)
		e.f.clock.Advance(30 * time.Second)
		if commit == "fix08" {
			return nil, apperr.New(apperr.ExternalUnavailable, "clone unreadable")
		}
		return nil, traceTimeoutError()
	}

	round := func(want []string) {
		t.Helper()
		before := len(log.snapshot())
		e.run()
		calls := log.snapshot()[before:]
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("round Blame calls = %v, want %v", calls, want)
		}
	}

	round(commits[0:4])
	for i := 0; i < 4; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != TracePending || fix.Timeouts != 1 {
			t.Fatalf("round 1 fix %s = %+v, want pending timeouts 1", commits[i], fix)
		}
	}
	for i := 4; i < 8; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != "untried" || fix.Timeouts != 0 || fix.TracedAt != nil {
			t.Fatalf("round 1 fix %s = %+v, want untried", commits[i], fix)
		}
	}
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "pending" || trace.Detail != "timed out (30 seconds)" {
		t.Fatalf("round 1 trace = %+v, want pending timeout", trace)
	}
	traceWorkerAssertPtrTime(t, "round 1 trace TracedAt", trace.TracedAt, e.f.clock.Now())

	round(commits[4:8])
	for i := 4; i < 7; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != TracePending || fix.Timeouts != 1 || fix.TracedAt == nil {
			t.Fatalf("round 2 fix %s = %+v, want first attempt recorded", commits[i], fix)
		}
	}
	unreadable := traceWorkerFixRow(t, e.f, landed, "fix08")
	if unreadable.State != TracePending || unreadable.Detail != "clone unreadable" || unreadable.Timeouts != 0 {
		t.Fatalf("round 2 fix08 = %+v, want pending unreadable with timeouts 0", unreadable)
	}

	round(commits[0:4])
	for i := 0; i < 4; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != TracePending || fix.Timeouts != 2 {
			t.Fatalf("round 3 fix %s = %+v, want pending timeouts 2", commits[i], fix)
		}
	}

	round(commits[4:8])

	round(commits[0:4])
	for i := 0; i < 4; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != "unavailable" || fix.Detail != "timed out 3 times" || fix.Timeouts != 3 {
			t.Fatalf("round 5 fix %s = %+v, want unavailable after third timeout", commits[i], fix)
		}
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "pending" {
		t.Fatalf("round 5 trace = %+v, want still pending", trace)
	}

	round(commits[4:8])
	for i := 4; i < 7; i++ {
		fix := traceWorkerFixRow(t, e.f, landed, commits[i])
		if fix.State != "unavailable" || fix.Detail != "timed out 3 times" || fix.Timeouts != 3 {
			t.Fatalf("round 6 fix %s = %+v, want unavailable after third timeout", commits[i], fix)
		}
	}
	unreadable = traceWorkerFixRow(t, e.f, landed, "fix08")
	if unreadable.State != TracePending || unreadable.Detail != "clone unreadable" || unreadable.Timeouts != 0 {
		t.Fatalf("round 6 fix08 = %+v, want pending unreadable", unreadable)
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != "clone unreadable" {
		t.Fatalf("round 6 trace = %+v, want pending with unreadable reason", trace)
	}
	traceWorkerAssertPtrTime(t, "round 6 trace TracedAt", trace.TracedAt, e.f.clock.Now())

	round([]string{"fix08"})
	seen := map[string]bool{}
	for _, commit := range log.snapshot() {
		seen[commit] = true
	}
	for _, commit := range commits {
		if !seen[commit] {
			t.Errorf("commit %s was never attempted", commit)
		}
	}
}

// TestTraceWorkerBudgetIndependentLandings checks that two landings have
// independent two-minute round budgets.
func TestTraceWorkerBudgetIndependentLandings(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	e.factsBugIssues(42, 43)
	unitA, landedA := e.unitWithIssue(42, "unit A", "landingA")
	unitB, landedB := e.unitWithIssue(43, "unit B", "landingB")
	fixesA := []string{"a1", "a2", "a3", "a4"}
	fixesB := []string{"b1", "b2", "b3", "b4"}
	e.addTrace(landedA, unitA, fixesA...)
	e.addTrace(landedB, unitB, fixesB...)

	var log traceBlameLog
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		log.add(commit)
		e.f.clock.Advance(30 * time.Second)
		return nil, traceTimeoutError()
	}
	e.run()
	wantCalls := append(append([]string{}, fixesA...), fixesB...)
	if got := log.snapshot(); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("Blame calls = %v, want %v", got, wantCalls)
	}
	for _, event := range []EventID{landedA, landedB} {
		for _, fix := range traceWorkerFixRows(t, e.f, event) {
			if fix.State != TracePending || fix.Timeouts != 1 {
				t.Errorf("event %d fix %s = %+v, want pending timeouts 1", event, fix.FixCommit, fix)
			}
		}
	}
}

// TestTraceWorkerBudgetDiscardsInFlight checks that a call finishing after the
// budget keeps the earlier results but discards its own result.
func TestTraceWorkerBudgetDiscardsInFlight(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1", "fix2")
	origin := e.originUnit("origin", "writer1")
	start := e.f.clock.Now()

	var calls int
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		calls++
		if commit == "fix1" {
			e.f.clock.Advance(30 * time.Second)
			return []external.Blamed{{Commit: "writer1", Lines: 2}}, nil
		}
		e.f.clock.Advance(100 * time.Second)
		return []external.Blamed{{Commit: "unused-writer", Lines: 9}}, nil
	}
	e.run()

	fix1 := traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix1.State != TraceReady || fix1.Detail != "" || fix1.Timeouts != 0 {
		t.Fatalf("fix1 = %+v, want ready", fix1)
	}
	traceWorkerAssertPtrTime(t, "fix1 TracedAt", fix1.TracedAt, start.Add(30*time.Second))
	fix2 := traceWorkerFixRow(t, e.f, landed, "fix2")
	if fix2.State != TraceFixUntried || fix2.Detail != "" || fix2.Timeouts != 0 || fix2.TracedAt != nil {
		t.Fatalf("fix2 = %+v, want untried after in-flight result discarded", fix2)
	}
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
		t.Fatalf("trace = %+v, want pending with only untried left", trace)
	}
	traceWorkerAssertPtrTime(t, "trace TracedAt", trace.TracedAt, start.Add(30*time.Second))
	lines := traceWorkerLineRows(t, e.f, landed)
	if len(lines) != 1 || lines[0].FixCommit != "fix1" || lines[0].Commit != "writer1" ||
		lines[0].OriginItemID == nil || *lines[0].OriginItemID != origin {
		t.Errorf("lines after discarded round = %+v, want only fix1 writer1", lines)
	}

	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		if commit != "fix2" {
			return nil, errors.New("unexpected commit " + commit)
		}
		return []external.Blamed{{Commit: "writer1", Lines: 1}}, nil
	}
	e.run()
	if calls != 2 {
		t.Errorf("Blame calls before second round = %d, want 2", calls)
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TraceReady || trace.Detail != "" {
		t.Fatalf("trace after second round = %+v, want ready", trace)
	}
}

// TestTraceWorkerFactsWaitAndNonBug checks that a missing issue waits and a
// non-Bug issue is never processed.
func TestTraceWorkerFactsWaitAndNonBug(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")
	calls := 0
	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		calls++
		return []external.Blamed{}, nil
	}

	e.facts()
	e.run()
	if calls != 0 {
		t.Fatalf("Blame calls without issue = %d, want 0", calls)
	}
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
		t.Fatalf("trace without issue = %+v, want pending not traced yet", trace)
	}
	fix := traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != TraceFixUntried || fix.TracedAt != nil {
		t.Fatalf("fix without issue = %+v, want untried", fix)
	}

	for _, issueType := range []string{"Task", "Feature", "bug", "Bug "} {
		e.facts(external.Issue{Number: e.issue, Type: issueType})
		e.run()
		if calls != 0 {
			t.Fatalf("Blame calls for issue type %q = %d, want 0", issueType, calls)
		}
		if got := traceWorkerTraceRow(t, e.f, landed); got.State != TracePending || got.Detail != traceDetailNotTraced {
			t.Errorf("trace for issue type %q = %+v, want unchanged pending", issueType, got)
		}
		if got := traceWorkerFixRow(t, e.f, landed, "fix1"); got.State != TraceFixUntried || got.TracedAt != nil {
			t.Errorf("fix for issue type %q = %+v, want untried", issueType, got)
		}
	}

	e.factsBug()
	e.run()
	if calls != 1 {
		t.Fatalf("Blame calls for Bug issue = %d, want 1", calls)
	}
	fix = traceWorkerFixRow(t, e.f, landed, "fix1")
	if fix.State != TraceReady || fix.TracedAt == nil {
		t.Fatalf("fix for Bug issue = %+v, want ready", fix)
	}
	trace = traceWorkerTraceRow(t, e.f, landed)
	if trace.State != TraceUnavailable || trace.Detail != traceDetailNoLines {
		t.Fatalf("trace for Bug issue = %+v, want unavailable with no lines", trace)
	}
}

// TestTraceWorkerTerminalNoRetry checks ready and unavailable traces are not
// processed again.
func TestTraceWorkerTerminalNoRetry(t *testing.T) {
	t.Parallel()
	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix1")
		e.originUnit("origin", "writer")
		calls := 0
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("terminal trace was retried")
			}
			return []external.Blamed{{Commit: "writer", Lines: 1}}, nil
		}
		e.run()
		first := traceWorkerTraceRow(t, e.f, landed)
		if first.State != TraceReady {
			t.Fatalf("first trace = %+v, want ready", first)
		}
		e.f.clock.Advance(5 * time.Minute)
		e.run()
		if calls != 1 {
			t.Errorf("Blame calls after ready = %d, want 1", calls)
		}
		again := traceWorkerTraceRow(t, e.f, landed)
		if !reflect.DeepEqual(again, first) {
			t.Errorf("ready trace changed = %+v, want %+v", again, first)
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix1")
		calls := 0
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("terminal trace was retried")
			}
			return nil, apperr.New(apperr.InvalidArgument, "merge commit")
		}
		e.run()
		first := traceWorkerTraceRow(t, e.f, landed)
		if first.State != TraceUnavailable {
			t.Fatalf("first trace = %+v, want unavailable", first)
		}
		e.f.clock.Advance(5 * time.Minute)
		e.run()
		if calls != 1 {
			t.Errorf("Blame calls after unavailable = %d, want 1", calls)
		}
		again := traceWorkerTraceRow(t, e.f, landed)
		if !reflect.DeepEqual(again, first) {
			t.Errorf("unavailable trace changed = %+v, want %+v", again, first)
		}
	})
}

// TestTraceWorkerFailureIsolation checks one landing's Blame failure does not
// stop another landing.
func TestTraceWorkerFailureIsolation(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	e.factsBugIssues(42, 43)
	unitA, landedA := e.unitWithIssue(42, "unit A", "landingA")
	unitB, landedB := e.unitWithIssue(43, "unit B", "landingB")
	e.addTrace(landedA, unitA, "fixA")
	e.addTrace(landedB, unitB, "fixB")
	e.originUnit("origin", "writerB")
	var log traceBlameLog
	e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		log.add(commit)
		if commit == "fixA" {
			return nil, errors.New("blame failed for A")
		}
		return []external.Blamed{{Commit: "writerB", Lines: 2}}, nil
	}
	if err := e.runErr(e.t.Context()); err != nil {
		t.Fatalf("trace worker run returned error: %v", err)
	}
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"fixA", "fixB"}) {
		t.Fatalf("Blame calls = %v, want [fixA fixB]", got)
	}
	fixA := traceWorkerFixRow(t, e.f, landedA, "fixA")
	if fixA.State != TracePending || fixA.Detail != "blame failed for A" || fixA.Timeouts != 0 {
		t.Errorf("fixA = %+v, want pending with error detail", fixA)
	}
	traceA := traceWorkerTraceRow(t, e.f, landedA)
	if traceA.State != TracePending || traceA.Detail != "blame failed for A" {
		t.Errorf("traceA = %+v, want pending failure", traceA)
	}
	traceB := traceWorkerTraceRow(t, e.f, landedB)
	if traceB.State != TraceReady || traceB.Detail != "" {
		t.Errorf("traceB = %+v, want ready after A failed", traceB)
	}
}

// TestTraceWorkerRunFailureIsolation checks a failed landing write is logged
// while the next landing continues, and a Facts failure keeps that project for
// the next round while another project proceeds.
func TestTraceWorkerRunFailureIsolation(t *testing.T) {
	t.Parallel()

	t.Run("landing write error", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		e.factsBugIssues(42, 43)
		unitA, landedA := e.unitWithIssue(42, "unit A", "landingA")
		unitB, landedB := e.unitWithIssue(43, "unit B", "landingB")
		e.addTrace(landedA, unitA, "fixA")
		e.addTrace(landedB, unitB, "fixB")
		var log traceBlameLog
		e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
			log.add(commit)
			return []external.Blamed{{Commit: "writer-" + commit, Lines: 2}}, nil
		}
		e.f.fault.Arm(1)
		logs := &landingCheckLog{}
		if err := e.runErr(landingCheckContext(e.t.Context(), logs)); err != nil {
			t.Fatalf("trace worker run returned error: %v", err)
		}
		if !e.f.fault.Fired() {
			t.Fatal("write fault did not fire during the first landing write")
		}
		if got := log.snapshot(); !reflect.DeepEqual(got, []string{"fixA", "fixB"}) {
			t.Fatalf("Blame calls = %v, want [fixA fixB]", got)
		}
		traceA := traceWorkerTraceRow(t, e.f, landedA)
		if traceA.State != TracePending || traceA.Detail != traceDetailNotTraced {
			t.Errorf("traceA = %+v, want pending unchanged after failed write", traceA)
		}
		if fixA := traceWorkerFixRow(t, e.f, landedA, "fixA"); fixA.State != TraceFixUntried ||
			fixA.Detail != "" || fixA.Timeouts != 0 || fixA.TracedAt != nil {
			t.Errorf("fixA = %+v, want untried unchanged after failed write", fixA)
		}
		if lines := traceWorkerLineRows(t, e.f, landedA); len(lines) != 0 {
			t.Errorf("lines for failed landing = %+v, want none", lines)
		}
		traceB := traceWorkerTraceRow(t, e.f, landedB)
		if traceB.State != TraceReady || traceB.Detail != "" {
			t.Errorf("traceB = %+v, want ready after A failed", traceB)
		}
		if fixB := traceWorkerFixRow(t, e.f, landedB, "fixB"); fixB.State != TraceReady {
			t.Errorf("fixB = %+v, want ready after A failed", fixB)
		}
		var errorRecords []landingCheckRecord
		for _, rec := range logs.snapshot() {
			if rec.level == slog.LevelError {
				errorRecords = append(errorRecords, rec)
			}
		}
		if len(errorRecords) != 1 {
			t.Fatalf("error log records = %d, want 1: %+v", len(errorRecords), errorRecords)
		}
		if errorRecords[0].message != "ledger: leaving origin trace for the next run" {
			t.Errorf("error log message = %q, want leaving origin trace for the next run", errorRecords[0].message)
		}
		if got := landingCheckAttr(errorRecords[0], "event"); got != fmt.Sprint(landedA) {
			t.Errorf("error log event = %q, want %d", got, landedA)
		}
		if got := landingCheckAttr(errorRecords[0], "reason"); !strings.Contains(got, dbtest.ErrInjected.Error()) {
			t.Errorf("error log reason = %q, want it to contain %q", got, dbtest.ErrInjected.Error())
		}
	})

	t.Run("facts failure", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		projectA := e.project
		projectB := e.f.external.addProject("example/other")
		unitA, landedA := e.unit("unit A", "landingA")
		unitB, landedB := e.unitInProject(projectB, 43, "unit B", "landingB")
		e.addTrace(landedA, unitA, "fixA")
		e.addTrace(landedB, unitB, "fixB")

		var log traceBlameLog
		e.f.external.BlameFn = func(_ context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
			log.add(commit)
			return []external.Blamed{{Commit: "writer-" + commit, Lines: 2}}, nil
		}
		facts := func(failA bool) {
			e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
				switch id {
				case projectA:
					if failA {
						return external.Facts{}, errors.New("github unavailable")
					}
					return external.Facts{Issues: []external.Issue{{Number: 42, Type: "Bug"}}}, nil
				case projectB:
					return external.Facts{Issues: []external.Issue{{Number: 43, Type: "Bug"}}}, nil
				default:
					return external.Facts{}, nil
				}
			}
		}
		facts(true)
		logs := &landingCheckLog{}
		if err := e.runErr(landingCheckContext(e.t.Context(), logs)); err != nil {
			t.Fatalf("trace worker run returned error: %v", err)
		}
		if got := log.snapshot(); !reflect.DeepEqual(got, []string{"fixB"}) {
			t.Fatalf("first round Blame calls = %v, want [fixB]", got)
		}
		traceA := traceWorkerTraceRow(t, e.f, landedA)
		if traceA.State != TracePending || traceA.Detail != traceDetailNotTraced {
			t.Errorf("traceA = %+v, want pending unchanged for next round", traceA)
		}
		if fixA := traceWorkerFixRow(t, e.f, landedA, "fixA"); fixA.State != TraceFixUntried || fixA.TracedAt != nil {
			t.Errorf("fixA = %+v, want untried unchanged for next round", fixA)
		}
		traceB := traceWorkerTraceRow(t, e.f, landedB)
		if traceB.State != TraceReady || traceB.Detail != "" {
			t.Errorf("traceB = %+v, want ready for other project", traceB)
		}
		if fixB := traceWorkerFixRow(t, e.f, landedB, "fixB"); fixB.State != TraceReady {
			t.Errorf("fixB = %+v, want ready for other project", fixB)
		}
		var warnings []landingCheckRecord
		for _, rec := range logs.snapshot() {
			if rec.level == slog.LevelWarn {
				warnings = append(warnings, rec)
			}
		}
		if len(warnings) != 1 || warnings[0].message != "ledger: leaving origin traces for the next run" ||
			!strings.Contains(landingCheckAttr(warnings[0], "reason"), "github unavailable") ||
			landingCheckAttr(warnings[0], "project") != fmt.Sprint(projectA) {
			t.Errorf("warnings after facts failure = %+v, want one warning for project %d", warnings, projectA)
		}

		before := len(log.snapshot())
		facts(false)
		e.run()
		if got := log.snapshot()[before:]; !reflect.DeepEqual(got, []string{"fixA"}) {
			t.Fatalf("second round Blame calls = %v, want [fixA]", got)
		}
		traceA = traceWorkerTraceRow(t, e.f, landedA)
		if traceA.State != TraceReady || traceA.Detail != "" {
			t.Errorf("traceA after recovery = %+v, want ready", traceA)
		}
		if fixA := traceWorkerFixRow(t, e.f, landedA, "fixA"); fixA.State != TraceReady {
			t.Errorf("fixA after recovery = %+v, want ready", fixA)
		}
	})
}

// TestTraceWorkerBlameOutsideWrite checks Blame runs without holding a write
// transaction, so another landing can be recorded while it blocks.
func TestTraceWorkerBlameOutsideWrite(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	e.factsBugIssues(42, 43)
	unit, landed := e.unitWithIssue(42, "unit", "landing")
	e.addTrace(landed, unit, "fixA")
	unitB, landedB := e.unitWithIssue(43, "unit B", "landingB")
	e.addTrace(landedB, unitB, "fixB")
	e.originUnit("originA", "writerA")
	e.originUnit("originB", "writerB")

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	e.f.external.BlameFn = func(ctx context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
		if commit == "fixA" {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []external.Blamed{{Commit: "writerA", Lines: 3}}, nil
		}
		return []external.Blamed{{Commit: "writerB", Lines: 1}}, nil
	}

	runDone := make(chan error, 1)
	go func() {
		runDone <- e.runErr(e.t.Context())
	}()
	traceWaitSignal(t, "Blame to start", entered)

	other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "new landing"})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- e.f.svc.write(e.t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: other, Event: EventLanded, Commit: "new-landing"})
			return err
		})
	}()
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("recording landing while Blame blocked: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("recording a landing blocked while Blame was running")
	}

	close(release)
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("trace worker run returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("trace worker did not finish after Blame was released")
	}

	for _, event := range []EventID{landed, landedB} {
		trace := traceWorkerTraceRow(t, e.f, event)
		if trace.State != TraceReady {
			t.Errorf("trace for event %d = %+v, want ready", event, trace)
		}
	}
}

// TestTraceWorkerRebuildInvalidates checks that a correction rebuilding a
// trace or a deleted landing discards the in-flight Blame results.
func TestTraceWorkerRebuildInvalidates(t *testing.T) {
	t.Parallel()

	t.Run("rebuilt fixes", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix-old")
		e.originUnit("origin", "writer")
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.f.external.BlameFn = func(ctx context.Context, _ external.ProjectID, commit string) ([]external.Blamed, error) {
			if commit != "fix-old" {
				return nil, errors.New("unexpected commit " + commit)
			}
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []external.Blamed{{Commit: "writer", Lines: 4}}, nil
		}
		runDone := make(chan error, 1)
		go func() { runDone <- e.runErr(e.t.Context()) }()
		traceWaitSignal(t, "Blame to block", entered)

		var originsFrom ItemID
		if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
			var err error
			originsFrom, err = e.f.svc.OriginsFrom(tx)
			return err
		}); err != nil {
			t.Fatalf("reading OriginsFrom: %v", err)
		}
		var item itemRow
		if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
			row, found, err := fetchCorrectItemRow(tx, unit)
			if err != nil || !found {
				return err
			}
			item = row
			return rebuildOriginTrace(tx, item, landed, originsFrom, []string{"fix-new"})
		}); err != nil {
			t.Fatalf("rebuilding trace while Blame blocked: %v", err)
		}
		close(release)
		if err := <-runDone; err != nil {
			t.Fatalf("trace worker run returned error: %v", err)
		}
		trace := traceWorkerTraceRow(t, e.f, landed)
		if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
			t.Errorf("trace after rebuild = %+v, want rebuilt pending not traced yet", trace)
		}
		fixes := traceWorkerFixRows(t, e.f, landed)
		if len(fixes) != 1 || fixes[0].FixCommit != "fix-new" || fixes[0].State != TraceFixUntried ||
			fixes[0].Timeouts != 0 || fixes[0].TracedAt != nil {
			t.Errorf("fixes after rebuild = %+v, want only fix-new untried", fixes)
		}
		if lines := traceWorkerLineRows(t, e.f, landed); len(lines) != 0 {
			t.Errorf("lines after rebuild = %+v, want none from discarded result", lines)
		}
	})

	t.Run("deleted landing", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		e.addTrace(landed, unit, "fix-old")
		e.originUnit("origin", "writer")
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.f.external.BlameFn = func(ctx context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []external.Blamed{{Commit: "writer", Lines: 4}}, nil
		}
		runDone := make(chan error, 1)
		go func() { runDone <- e.runErr(e.t.Context()) }()
		traceWaitSignal(t, "Blame to block", entered)

		if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", landed).
				Update("deleted_at", e.f.clock.Now()).Error
		}); err != nil {
			t.Fatalf("deleting landing while Blame blocked: %v", err)
		}
		close(release)
		if err := <-runDone; err != nil {
			t.Fatalf("trace worker run returned error: %v", err)
		}
		fix := traceWorkerFixRow(t, e.f, landed, "fix-old")
		if fix.State != TraceFixUntried || fix.Timeouts != 0 || fix.TracedAt != nil {
			t.Errorf("fix after deletion = %+v, want untried unchanged", fix)
		}
		trace := traceWorkerTraceRow(t, e.f, landed)
		if trace.State != TracePending || trace.Detail != traceDetailNotTraced {
			t.Errorf("trace after deletion = %+v, want unchanged pending", trace)
		}
		if lines := traceWorkerLineRows(t, e.f, landed); len(lines) != 0 {
			t.Errorf("lines after deletion = %+v, want none from discarded result", lines)
		}
	})
}

// TestTraceWorkerNoChangesAndSubscriber checks trace writes append no ledger
// changes and signal no subscriber.
func TestTraceWorkerNoChangesAndSubscriber(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")
	e.originUnit("origin", "writer")
	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		return []external.Blamed{{Commit: "writer", Lines: 2}}, nil
	}
	beforeSeq, err := e.f.svc.LastSeq(e.f.db)
	if err != nil {
		t.Fatalf("LastSeq before run: %v", err)
	}
	var beforeChanges int64
	if readErr := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Table("ledger_changes").Count(&beforeChanges).Error
	}); readErr != nil {
		t.Fatalf("counting changes before run: %v", readErr)
	}
	sub := e.f.svc.Subscribe()
	e.run()
	afterSeq, err := e.f.svc.LastSeq(e.f.db)
	if err != nil {
		t.Fatalf("LastSeq after run: %v", err)
	}
	if afterSeq != beforeSeq {
		t.Errorf("LastSeq after trace run = %d, want %d", afterSeq, beforeSeq)
	}
	var afterChanges int64
	if readErr := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Table("ledger_changes").Count(&afterChanges).Error
	}); readErr != nil {
		t.Fatalf("counting changes after run: %v", readErr)
	}
	if afterChanges != beforeChanges {
		t.Errorf("ledger_changes count after trace run = %d, want %d", afterChanges, beforeChanges)
	}
	select {
	case <-sub:
		t.Error("trace run signaled a change subscriber")
	default:
	}
	if trace := traceWorkerTraceRow(t, e.f, landed); trace.State != TraceReady {
		t.Errorf("trace = %+v, want ready", trace)
	}
}

// TestTraceWorkerWakesOnWrites checks landed writes, event deletions and base
// corrections wake the trace worker without a clock tick.
func TestTraceWorkerWakesOnWrites(t *testing.T) {
	t.Parallel()

	t.Run("landed", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		unit, landed := e.unit("unit", "landing")
		other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "trigger"})
		startTraceWorker(t, e.f.svc)
		e.addTrace(landed, unit, "fix1")
		calls := 0
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			calls++
			return []external.Blamed{}, nil
		}
		if err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: other, Event: EventLanded, Commit: "trigger-landing"})
			return err
		}); err != nil {
			t.Fatalf("recording trigger landing: %v", err)
		}
		traceWaitFor(t, "trace after landed wake", func() bool {
			return traceWorkerTraceRow(t, e.f, landed).State != TracePending
		})
		if calls != 1 {
			t.Errorf("Blame calls = %d, want 1", calls)
		}
	})

	t.Run("event deleted", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		e.f.sessions.add("eng", e.project)
		other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "trigger"})
		trigger := e.f.event(t, "eng", newEvent{Item: other, Event: EventReplanned, Note: "plan"})
		unit, landed := e.unit("unit", "landing")
		startTraceWorker(t, e.f.svc)
		e.addTrace(landed, unit, "fix1")
		calls := 0
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			calls++
			return []external.Blamed{}, nil
		}
		if _, err := e.f.svc.deleteEvent(withSession(t.Context(), "eng"), ledgerDeleteInput{
			Event: int64(trigger), Reason: "recorded by mistake",
		}); err != nil {
			t.Fatalf("deleting trigger event: %v", err)
		}
		traceWaitFor(t, "trace after delete wake", func() bool {
			return traceWorkerTraceRow(t, e.f, landed).State != TracePending
		})
		if calls != 1 {
			t.Errorf("Blame calls = %d, want 1", calls)
		}
	})

	t.Run("base corrected", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		e.f.sessions.add("eng", e.project)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitExists, nil
		}
		other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "trigger"})
		e.f.event(t, "eng", newEvent{
			Item: other, Event: EventSubmitted, Commit: "1234567", Base: "1111111",
		})
		eventID := traceWorkerSubmittedEvent(t, e.f, other)
		unit, landed := e.unit("unit", "landing")
		startTraceWorker(t, e.f.svc)
		e.addTrace(landed, unit, "fix1")
		calls := 0
		e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
			calls++
			return []external.Blamed{}, nil
		}
		newBase := "2222222"
		if _, err := e.f.svc.correct(withSession(t.Context(), "eng"), ledgerCorrectInput{
			Event: &eventID, Why: "base was wrong", Base: &newBase,
		}); err != nil {
			t.Fatalf("correcting base: %v", err)
		}
		traceWaitFor(t, "trace after base correction wake", func() bool {
			return traceWorkerTraceRow(t, e.f, landed).State != TracePending
		})
		if calls != 1 {
			t.Errorf("Blame calls = %d, want 1", calls)
		}
	})

	t.Run("other correction does not wake", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		e.f.sessions.add("eng", e.project)
		other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "trigger"})
		e.f.event(t, "eng", newEvent{
			Item: other, Event: EventSubmitted, Commit: "1234567", Base: "1111111",
		})
		eventID := traceWorkerSubmittedEvent(t, e.f, other)
		landed, blame := traceStartNoWakeWorker(t, e)
		newReason := "corrected reason"
		if _, err := e.f.svc.correct(withSession(t.Context(), "eng"), ledgerCorrectInput{
			Event: &eventID, Why: "reason was wrong", Reason: &newReason,
		}); err != nil {
			t.Fatalf("correcting reason: %v", err)
		}
		traceAssertNotWoken(t, e, landed, blame, "non-base correction")
	})

	t.Run("non-landed event does not wake", func(t *testing.T) {
		t.Parallel()
		e := newTraceWorkerEnv(t)
		e.f.sessions.add("eng", e.project)
		other := queryAddItem(t, e.f, itemRow{ProjectID: e.project, Kind: KindUnit, Title: "trigger"})
		landed, blame := traceStartNoWakeWorker(t, e)
		e.f.event(t, "eng", newEvent{Item: other, Event: EventReplanned, Note: "plan"})
		traceAssertNotWoken(t, e, landed, blame, "non-landed event registration")
	})
}

func traceWorkerSubmittedEvent(t *testing.T, f *fixture, item ItemID) int64 {
	t.Helper()
	var rows []eventRow
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Where("item_id = ? AND event = ?", item, EventSubmitted).Order("id ASC").Find(&rows).Error
	}); err != nil {
		t.Fatalf("reading submitted event: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("submitted events = %d, want 1", len(rows))
	}
	return int64(rows[0].ID)
}

// TestTraceWorkerStopRestartIdle checks cancellation, persistence across a
// restart and Idle reporting.
func TestTraceWorkerStopRestartIdle(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")

	entered := make(chan struct{})
	var enteredOnce sync.Once
	e.f.external.BlameFn = func(ctx context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
		enteredOnce.Do(func() { close(entered) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := e.f.svc.traces.start(t.Context()); err != nil {
		t.Fatalf("starting trace worker: %v", err)
	}
	traceWaitSignal(t, "blocked Blame", entered)
	if e.f.svc.Idle() {
		t.Fatal("Idle = true while trace worker is blocked in Blame")
	}
	e.f.svc.traces.stop()
	if !e.f.svc.Idle() {
		t.Fatal("Idle = false after stopping trace worker")
	}
	if fix := traceWorkerFixRow(t, e.f, landed, "fix1"); fix.State != "untried" || fix.TracedAt != nil {
		t.Fatalf("fix after stopped worker = %+v, want untried", fix)
	}
	if trace := traceWorkerTraceRow(t, e.f, landed); trace.State != "pending" || trace.Detail != "not traced yet" {
		t.Fatalf("trace after stopped worker = %+v, want pending", trace)
	}

	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		return []external.Blamed{}, nil
	}
	restarted := newService(e.f.db, e.f.external, e.f.sessions, e.f.clock)
	if err := restarted.traces.start(t.Context()); err != nil {
		t.Fatalf("starting restarted trace worker: %v", err)
	}
	t.Cleanup(restarted.traces.stop)
	traceWaitFor(t, "restarted worker to finish pending trace", func() bool {
		return traceWorkerTraceRow(t, e.f, landed).State != TracePending
	})
	traceWaitFor(t, "restarted service idle", restarted.Idle)
	if trace := traceWorkerTraceRow(t, e.f, landed); trace.State != "unavailable" || trace.Detail != "no changed or deleted lines" {
		t.Errorf("trace after restart = %+v, want unavailable no lines", trace)
	}
}

type traceModuleExternal struct {
	*fakeExternal
	onSubscribe func()
}

func (e *traceModuleExternal) Subscribe() <-chan struct{} {
	if e.onSubscribe != nil {
		e.onSubscribe()
	}
	return e.fakeExternal.Subscribe()
}

// TestTraceWorkerModuleLifecycle checks module Start starts the trace worker
// before landing and Stop stops both.
func TestTraceWorkerModuleLifecycle(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit, "fix1")

	var blameCalls atomic.Int32
	entered := make(chan struct{})
	var enteredOnce sync.Once
	blameDone := make(chan struct{})
	var blameDoneOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() {
		releaseOnce.Do(func() { close(release) })
	}
	e.f.external.BlameFn = func(ctx context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
		blameCalls.Add(1)
		enteredOnce.Do(func() { close(entered) })
		defer blameDoneOnce.Do(func() { close(blameDone) })
		select {
		case <-release:
			return []external.Blamed{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	wrapped := &traceModuleExternal{fakeExternal: e.f.external}
	var svc *service
	wrapped.onSubscribe = func() {
		if svc == nil {
			return
		}
		svc.traces.mu.Lock()
		started := svc.traces.started
		svc.traces.mu.Unlock()
		if !started {
			t.Error("landing started before the trace worker started")
		}
	}

	m := Module(Options{Clock: e.f.clock})
	reg := core.New()
	supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: e.f.db})
	supply(t, reg, "test-external", (*external.Service)(nil), wrapped)
	supply(t, reg, "test-session", (*session.Service)(nil), e.f.sessions)
	instance, err := m.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("module New: %v", err)
	}
	var ok bool
	svc, ok = instance.(*service)
	if !ok || svc == nil {
		t.Fatalf("module New returned %T, want *service", instance)
	}
	t.Cleanup(func() {
		svc.traces.stop()
		unblock()
	})
	if err := m.Start(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Start: %v", err)
	}
	traceWaitSignal(t, "trace worker Blame to block", entered)
	if svc.Idle() {
		t.Error("module instance idle while trace worker is blocked in Blame")
	}
	if err := m.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Stop: %v", err)
	}
	select {
	case <-blameDone:
	default:
		t.Error("module Stop returned before the trace worker Blame call was cancelled")
	}
	if !svc.Idle() {
		t.Error("module instance not idle after Stop")
	}
	e.f.clock.Advance(2 * time.Minute)
	svc.traces.wake()
	if got := blameCalls.Load(); got != 1 {
		t.Errorf("Blame calls after module Stop and clock advance = %d, want 1", got)
	}
	if !svc.traces.idle() {
		t.Error("trace worker became active after module Stop")
	}
}

// TestTraceWorkerSkipsNoFixTrace checks pending traces without fix commits are
// left untouched while waiting for segment commits.
func TestTraceWorkerSkipsNoFixTrace(t *testing.T) {
	t.Parallel()
	e := newTraceWorkerEnv(t)
	unit, landed := e.unit("unit", "landing")
	e.addTrace(landed, unit)
	calls := 0
	e.f.external.BlameFn = func(context.Context, external.ProjectID, string) ([]external.Blamed, error) {
		calls++
		return nil, nil
	}
	e.run()
	if calls != 0 {
		t.Errorf("Blame calls for trace without fixes = %d, want 0", calls)
	}
	trace := traceWorkerTraceRow(t, e.f, landed)
	if trace.State != "pending" || trace.Detail != "fix commits not known yet" {
		t.Errorf("trace without fixes = %+v, want unchanged", trace)
	}
}
