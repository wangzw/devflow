package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type sizeCalcRecord struct {
	project external.ProjectID
	tip     string
	base    string
	outside bool
}

type sizeCalcLog struct {
	env   *sizeEnv
	mu    sync.Mutex
	calls []sizeCalcRecord
	fn    func(ctx context.Context, call int, project external.ProjectID, tip, base string) (external.Size, error)
}

func (c *sizeCalcLog) calculator() sizeCalculator {
	return func(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		outside := c.env.f.external.checkOutsideTransaction("ChangeSize")
		c.mu.Lock()
		call := len(c.calls) + 1
		c.calls = append(c.calls, sizeCalcRecord{
			project: id,
			tip:     tip,
			base:    base,
			outside: outside,
		})
		fn := c.fn
		c.mu.Unlock()
		if fn != nil {
			return fn(ctx, call, id, tip, base)
		}
		return external.Size{Base: base, Commits: []string{tip}, Rules: 1}, nil
	}
}

func (c *sizeCalcLog) snapshot() []sizeCalcRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]sizeCalcRecord, len(c.calls))
	copy(out, c.calls)
	return out
}

func (c *sizeCalcLog) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func newSizeLandingEnv(t *testing.T) *sizeEnv {
	t.Helper()
	e := newSizeEnv(t)
	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	e.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return false, nil
	}
	return e
}

func sizeRequireCalcCalls(t *testing.T, log *sizeCalcLog, want []sizeCalcRecord) {
	t.Helper()
	got := log.snapshot()
	if len(got) != len(want) {
		t.Fatalf("size calculator calls = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].project != want[i].project || got[i].tip != want[i].tip || got[i].base != want[i].base {
			t.Errorf("size calculator call %d = project %d tip %q base %q, want project %d tip %q base %q",
				i+1, got[i].project, got[i].tip, got[i].base, want[i].project, want[i].tip, want[i].base)
		}
		if !got[i].outside {
			t.Errorf("size calculator call %d ran inside a write transaction", i+1)
		}
	}
}

func (e *sizeEnv) waitSizeState(t *testing.T, event EventID, state SizeState) {
	t.Helper()
	landingLoopWaitFor(t, fmt.Sprintf("size for event %d to become %s", event, state), func() bool {
		rows := e.rows(event)
		return len(rows) == 1 && rows[0].State == state
	})
}

func sizeLandingEventRow(t *testing.T, e *sizeEnv, event EventID) eventRow {
	t.Helper()
	var rows []eventRow
	sizeMust(t, e.f.db.Where("id = ?", event).Limit(1).Find(&rows).Error, "loading event")
	if len(rows) != 1 {
		t.Fatalf("event %d rows = %d, want 1", event, len(rows))
	}
	return rows[0]
}

func sizeLandingSegments(t *testing.T, e *sizeEnv, event EventID) []string {
	t.Helper()
	var rows []segmentCommitRow
	sizeMust(t, e.f.db.Where("event_id = ?", event).Find(&rows).Error, "loading segment commits")
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Commit
	}
	slices.Sort(out)
	return out
}

func sizeEventSizedEvents(t *testing.T, e *sizeEnv) []EventID {
	t.Helper()
	rows := e.changeRows(ChangeEventSized)
	out := make([]EventID, len(rows))
	for i, row := range rows {
		if row.Ref == nil {
			t.Fatalf("event-sized change %d has no ref", i+1)
		}
		out[i] = EventID(*row.Ref)
	}
	return out
}

func sizeCorrectEvent(t *testing.T, e *sizeEnv, args map[string]any) ledgerCorrectOutput {
	t.Helper()
	res := e.f.call(t, "architect-a", "correct", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.correct status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerCorrectOutput
	sizeMust(t, json.Unmarshal(res.Body, &out), "decoding correction response")
	return out
}

// TestSizeLandingRunComputesInSameRun checks the landing executor computes sizes for submitted, session landed and service landed events without waiting for the next tick.
func TestSizeLandingRunComputesInSameRun(t *testing.T) {
	t.Parallel()

	t.Run("submitted", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		want := external.Size{
			Base:        sizeC1,
			BaseDerived: false,
			Commits:     []string{sizeC2},
			Code:        external.Lines{Files: 1, Added: 12, Deleted: 3},
			Test:        external.Lines{Files: 1, Added: 8, Deleted: 1},
			Docs:        external.Lines{Files: 1, Added: 5, Deleted: 2},
			Generated:   external.Lines{Files: 2, Added: 7, Deleted: 4},
			Rules:       1,
		}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC2 || base != sizeC1 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return want, nil
		}}
		e.setSizeCalculator(calc.calculator())
		startLandingService(t, e.f.svc, t.Context())
		landingLoopWaitIdle(t, e.f.svc)

		out := e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
		})
		id := EventID(out.Records[0].EventID)
		e.waitSizeState(t, id, SizeReady)
		landingLoopWaitIdle(t, e.f.svc)

		if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
			t.Errorf("submitted size = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(id), want, 0)
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{{project: e.project, tip: sizeC2, base: sizeC1}})
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
			t.Errorf("event-sized events = %v, want [%d]", got, id)
		}
	})

	t.Run("session landed", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		want := external.Size{
			Base:    sizeC2,
			Commits: []string{sizeC3, sizeC4},
			Code:    external.Lines{Files: 2, Added: 30, Deleted: 6},
			Rules:   1,
		}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC3 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return want, nil
		}}
		e.setSizeCalculator(calc.calculator())
		startLandingService(t, e.f.svc, t.Context())
		landingLoopWaitIdle(t, e.f.svc)

		out := e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC3, Base: sizeC2,
		})
		id := EventID(out.Records[0].EventID)
		e.waitSizeState(t, id, SizeReady)
		landingLoopWaitIdle(t, e.f.svc)

		if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
			t.Errorf("session landed size = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(id), want, 0)
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{{project: e.project, tip: sizeC3, base: sizeC2}})
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
			t.Errorf("event-sized events = %v, want [%d]", got, id)
		}
	})

	t.Run("service landed", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		e.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
			return true, nil
		}
		unit := e.item(KindUnit, "unit")
		want := external.Size{
			Base:    sizeC2,
			Commits: []string{sizeC1},
			Code:    external.Lines{Files: 1, Added: 4, Deleted: 1},
			Rules:   1,
		}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC1 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return want, nil
		}}
		e.setSizeCalculator(calc.calculator())
		e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: sizeC1, Base: sizeC2, Branch: "segment/test"})

		sizeMust(t, e.f.svc.landing.run(t.Context()), "landing run")

		var landed []eventRow
		sizeMust(t, e.f.db.Where("item_id = ? AND event = ? AND deleted_at IS NULL", unit, EventLanded).
			Order("id ASC").Find(&landed).Error, "loading landed events")
		if len(landed) != 1 {
			t.Fatalf("landed events = %d, want 1", len(landed))
		}
		id := landed[0].ID
		if landed[0].By != nil || landed[0].Commit != sizeC1 {
			t.Fatalf("landed event = %+v, want service landing of %s", landed[0], sizeC1)
		}
		if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
			t.Errorf("service landed size = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(id), want, 0)
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{{project: e.project, tip: sizeC1, base: sizeC2}})
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
			t.Errorf("event-sized events = %v, want [%d]", got, id)
		}
	})
}

// TestSizeLandingFillSegmentsBeforeSizes checks segment commits filled in a run are visible to foreign item detection in the same run.
func TestSizeLandingFillSegmentsBeforeSizes(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	current := e.item(KindUnit, "current")
	other := e.item(KindUnit, "other")
	boarded := e.event("", newEvent{Item: other, Event: EventBoarded, Commit: sizeOther, Base: sizeC2, Branch: "segment/test"})
	if got := sizeLandingSegments(t, e, boarded); len(got) != 0 {
		t.Fatalf("initial segment commits = %v, want none", got)
	}
	eventID := e.event("architect-a", newEvent{Item: current, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2})
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != sizeOther || base != sizeC2 {
			return nil, fmt.Errorf("unexpected segment args %q %q", tip, base)
		}
		return []string{sizeC3}, nil
	}
	want := external.Size{Base: sizeC2, Commits: []string{sizeC3}, Rules: 1}
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		if tip != sizeC1 || base != sizeC2 {
			return external.Size{}, fmt.Errorf("unexpected size args %q %q", tip, base)
		}
		return want, nil
	})

	sizeMust(t, e.f.svc.landing.run(t.Context()), "landing run")

	if got := sizeLandingSegments(t, e, boarded); !slices.Equal(got, []string{sizeC3}) {
		t.Errorf("segment commits after run = %v, want [%s]", got, sizeC3)
	}
	if got := e.sizeOf(eventID); got != sizeFromExternal(want, other) {
		t.Errorf("size = %+v, want %+v with foreign item %d", got, sizeFromExternal(want, other), other)
	}
	sizeAssertReadyRow(t, e.requireRow(eventID), want, other)
}

// TestSizeLandingStartupComputesPending checks a pending size registered while the landing executor is stopped is computed by the first run after start.
func TestSizeLandingStartupComputesPending(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	id := e.submitted(unit, sizeC1, sizeC2)
	sizeAssertPending(t, e.requireRow(id), id)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 5, Deleted: 2},
		Rules:   1,
	}
	calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if tip != sizeC1 || base != sizeC2 {
			return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
		}
		return want, nil
	}}
	e.setSizeCalculator(calc.calculator())

	startLandingService(t, e.f.svc, t.Context())
	e.waitSizeState(t, id, SizeReady)
	landingLoopWaitIdle(t, e.f.svc)

	if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
		t.Errorf("startup size = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	sizeRequireCalcCalls(t, calc, []sizeCalcRecord{{project: e.project, tip: sizeC1, base: sizeC2}})
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
		t.Errorf("event-sized events = %v, want [%d]", got, id)
	}
}

// TestSizeRetryAfterUnavailable checks a transient failure leaves the row pending, logs one warning without failing the run, and the next minute retries successfully.
func TestSizeRetryAfterUnavailable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "external unavailable", err: apperr.New(apperr.ExternalUnavailable, "git unavailable"), want: "git unavailable"},
		{name: "other temporary error", err: errors.New("temporary git failure"), want: "temporary git failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeLandingEnv(t)
			unit := e.item(KindUnit, "unit")
			want := external.Size{
				Base:    sizeC2,
				Commits: []string{sizeC1},
				Code:    external.Lines{Files: 1, Added: 3, Deleted: 1},
				Rules:   1,
			}
			calc := &sizeCalcLog{env: e, fn: func(_ context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
				if tip != sizeC1 || base != sizeC2 {
					return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
				}
				if call == 1 {
					return external.Size{}, tc.err
				}
				return want, nil
			}}
			e.setSizeCalculator(calc.calculator())
			h := &landingCheckLog{}
			startLandingService(t, e.f.svc, landingCheckContext(t.Context(), h))
			landingLoopWaitIdle(t, e.f.svc)

			out := e.record("architect-a", ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
			})
			id := EventID(out.Records[0].EventID)
			landingLoopWaitFor(t, "first failed size attempt to finish", func() bool {
				return calc.count() == 1 && e.f.svc.Idle()
			})

			sizeAssertPending(t, e.requireRow(id), id)
			if got := sizeEventSizedEvents(t, e); len(got) != 0 {
				t.Errorf("event-sized events after transient failure = %v, want none", got)
			}
			warns, errs := 0, 0
			for _, rec := range h.snapshot() {
				switch rec.level {
				case slog.LevelError:
					errs++
				case slog.LevelWarn:
					warns++
					if rec.message != "ledger: leaving change size for the next run" {
						t.Errorf("warning message = %q, want leaving change size", rec.message)
					}
					if got := landingCheckAttr(rec, "reason"); !strings.Contains(got, tc.want) {
						t.Errorf("warning reason = %q, want it to contain %q", got, tc.want)
					}
				}
			}
			if warns != 1 || errs != 0 {
				t.Fatalf("logs after transient failure: warns = %d errors = %d, want 1 and 0", warns, errs)
			}
			logsBefore := len(h.snapshot())

			e.f.clock.Advance(time.Minute)
			e.waitSizeState(t, id, SizeReady)
			landingLoopWaitIdle(t, e.f.svc)

			if calc.count() != 2 {
				t.Fatalf("size calculator calls = %d, want 2", calc.count())
			}
			if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
				t.Errorf("size after retry = %+v, want %+v", got, sizeFromExternal(want, 0))
			}
			sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
				{project: e.project, tip: sizeC1, base: sizeC2},
				{project: e.project, tip: sizeC1, base: sizeC2},
			})
			if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
				t.Errorf("event-sized events after retry = %v, want [%d]", got, id)
			}
			if logs := h.snapshot(); len(logs) != logsBefore {
				t.Errorf("logs after retry = %+v, want no new logs after %d", logs[logsBefore:], logsBefore)
			}
		})
	}
}

// TestSizeLandingBlockedDeleteDiscardsResult checks a result is discarded when the event is deleted while its size calculation is blocked.
func TestSizeLandingBlockedDeleteDiscardsResult(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	calc := &sizeCalcLog{env: e, fn: func(ctx context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
		case <-ctx.Done():
			return external.Size{}, ctx.Err()
		}
	}}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	landingLoopWaitSignal(t, "blocked size calculation", entered)
	if e.f.svc.Idle() {
		t.Fatal("Idle = true while a size calculation is running")
	}
	e.delete("architect-a", id, "recorded by mistake")
	close(release)
	landingLoopWaitIdle(t, e.f.svc)

	if rows := e.rows(id); len(rows) != 0 {
		t.Errorf("size rows after deletion during calculation = %+v, want none", rows)
	}
	if got := e.sizeOf(id); got != (Size{}) {
		t.Errorf("size after deletion during calculation = %+v, want zero", got)
	}
	if got := sizeEventSizedEvents(t, e); len(got) != 0 {
		t.Errorf("event-sized events after deletion = %v, want none", got)
	}
	if calc.count() != 1 {
		t.Errorf("size calculator calls = %d, want 1", calc.count())
	}
	if row := sizeLandingEventRow(t, e, id); row.DeletedAt == nil {
		t.Error("event was not deleted")
	}
}

// TestSizeLandingBlockedBaseCorrectionRecomputes checks a base correction while calculation is blocked discards the first result and the next run computes with the new base.
func TestSizeLandingBlockedBaseCorrectionRecomputes(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	calc := &sizeCalcLog{env: e, fn: func(ctx context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if call == 1 {
			if tip != sizeC1 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected first args %q %q", tip, base)
			}
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
				return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
			case <-ctx.Done():
				return external.Size{}, ctx.Err()
			}
		}
		if tip != sizeC1 || base != sizeC3 {
			return external.Size{}, fmt.Errorf("unexpected second args %q %q", tip, base)
		}
		return external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}, nil
	}}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	landingLoopWaitSignal(t, "blocked size calculation", entered)

	sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "wrong base", "base": sizeC3})
	rows := e.rows(id)
	if len(rows) != 1 {
		t.Fatalf("size rows after base correction = %d, want 1", len(rows))
	}
	sizeAssertPending(t, rows[0], id)
	if row := sizeLandingEventRow(t, e, id); row.Base != sizeC3 {
		t.Fatalf("event base after correction = %q, want %q", row.Base, sizeC3)
	}

	close(release)
	landingLoopWaitFor(t, "size recomputed with corrected base", func() bool {
		rows := e.rows(id)
		return len(rows) == 1 && rows[0].State == SizeReady && rows[0].Base == sizeC3
	})
	landingLoopWaitIdle(t, e.f.svc)

	want := external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}
	if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
		t.Errorf("size after base correction = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	sizeAssertReadyRow(t, e.requireRow(id), want, 0)
	sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
		{project: e.project, tip: sizeC1, base: sizeC2},
		{project: e.project, tip: sizeC1, base: sizeC3},
	})
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
		t.Errorf("event-sized events = %v, want [%d]", got, id)
	}
}

// TestSizeLandingBlockedForeignUnitSeen checks a foreign unit event recorded while calculation is blocked is found by the write transaction.
func TestSizeLandingBlockedForeignUnitSeen(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit1 := e.item(KindUnit, "first")
	unit2 := e.item(KindUnit, "second")
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	calc := &sizeCalcLog{env: e, fn: func(ctx context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
		case <-ctx.Done():
			return external.Size{}, ctx.Err()
		}
	}}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit1)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	landingLoopWaitSignal(t, "blocked size calculation", entered)

	e.event("architect-a", newEvent{Item: unit2, Event: EventApproved, Commit: sizeC1})
	close(release)
	e.waitSizeState(t, id, SizeReady)
	landingLoopWaitIdle(t, e.f.svc)

	want := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}
	if got := e.sizeOf(id); got != sizeFromExternal(want, unit2) {
		t.Errorf("size = %+v, want %+v", got, sizeFromExternal(want, unit2))
	}
	sizeAssertReadyRow(t, e.requireRow(id), want, unit2)
	if calc.count() != 1 {
		t.Errorf("size calculator calls = %d, want 1", calc.count())
	}
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
		t.Errorf("event-sized events = %v, want [%d]", got, id)
	}
}

// TestSizeLandingStopCancelsCalculation checks stopping the service cancels a blocked calculation, leaves the row pending, and a restarted service computes it.
func TestSizeLandingStopCancelsCalculation(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	id := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 6, Deleted: 2},
		Rules:   1,
	}
	entered := make(chan struct{})
	var enteredOnce sync.Once
	calc := &sizeCalcLog{env: e, fn: func(ctx context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if tip != sizeC1 || base != sizeC2 {
			return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
		}
		if call == 1 {
			enteredOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return external.Size{}, ctx.Err()
		}
		return want, nil
	}}
	e.setSizeCalculator(calc.calculator())
	h := &landingCheckLog{}
	startLandingService(t, e.f.svc, landingCheckContext(t.Context(), h))
	landingLoopWaitSignal(t, "blocked size calculation", entered)
	if e.f.svc.Idle() {
		t.Fatal("Idle = true while a size calculation is running")
	}

	e.f.svc.landing.stop()

	sizeAssertPending(t, e.requireRow(id), id)
	if got := sizeEventSizedEvents(t, e); len(got) != 0 {
		t.Errorf("event-sized events after stop = %v, want none", got)
	}
	for _, rec := range h.snapshot() {
		if rec.level >= slog.LevelWarn {
			t.Fatalf("log after stop = %+v, want no warnings or errors", rec)
		}
	}
	if !e.f.svc.Idle() {
		t.Fatal("Idle after stop = false, want true")
	}

	second := newService(e.f.db, e.f.external, e.f.sessions, e.f.clock)
	second.sizeCalculator = calc.calculator()
	startLandingService(t, second, landingCheckContext(t.Context(), h))
	e.waitSizeState(t, id, SizeReady)
	landingLoopWaitIdle(t, second)

	if calc.count() != 2 {
		t.Fatalf("size calculator calls = %d, want 2", calc.count())
	}
	if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
		t.Errorf("size after restart = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
		{project: e.project, tip: sizeC1, base: sizeC2},
		{project: e.project, tip: sizeC1, base: sizeC2},
	})
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
		t.Errorf("event-sized events after restart = %v, want [%d]", got, id)
	}
	for _, rec := range h.snapshot() {
		if rec.level >= slog.LevelWarn {
			t.Errorf("unexpected warning or error after restart: %+v", rec)
		}
	}
}

// TestSizeLandingRunReturnsSizeError checks landing.run returns a size storage error without losing it.
func TestSizeLandingRunReturnsSizeError(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	id := e.submitted(unit, sizeC1, sizeC2)
	calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
	}}
	e.setSizeCalculator(calc.calculator())
	e.f.fault.Arm(1)

	err := e.f.svc.landing.run(t.Context())
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("landing.run error = %v, want injected write failure", err)
	}
	if !e.f.fault.Fired() {
		t.Fatal("write fault did not fire during size write")
	}
	sizeAssertPending(t, e.requireRow(id), id)
	if got := sizeEventSizedEvents(t, e); len(got) != 0 {
		t.Errorf("event-sized events after failed write = %v, want none", got)
	}
}

// TestSizeLandingWakeOnEventChange checks submitted and landed event changes wake the landing worker while other events do not.
func TestSizeLandingWakeOnEventChange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		event    Event
		wantWake bool
	}{
		{name: "submitted", event: EventSubmitted, wantWake: true},
		{name: "landed", event: EventLanded, wantWake: true},
		{name: "boarded", event: EventBoarded, wantWake: true},
		{name: "approved", event: EventApproved, wantWake: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeLandingEnv(t)
			unit := e.item(KindUnit, "unit")
			var wake, changed bool
			err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
				w := &writer{s: e.f.svc, tx: tx, at: e.f.clock.Now(), state: newWriteState()}
				if _, addErr := w.addEvent(newEvent{Item: unit, Event: tc.event}); addErr != nil {
					return addErr
				}
				ws := w.st()
				wake, changed = ws.wakeLanding, ws.changedAny
				return nil
			})
			if err != nil {
				t.Fatalf("recording event in transaction: %v", err)
			}
			if !changed {
				t.Error("event change left changedAny false, want true")
			}
			if wake != tc.wantWake {
				t.Errorf("event %s set wakeLanding = %t, want %t", tc.event, wake, tc.wantWake)
			}
		})
	}
}

// TestSizeLandingDuplicateRecordNoExtraWake checks duplicate registration returns the original event without new changes, storage writes or wakes.
func TestSizeLandingDuplicateRecordNoExtraWake(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	want := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}
	calc := &sizeCalcLog{env: e, fn: func(context.Context, int, external.ProjectID, string, string) (external.Size, error) {
		return want, nil
	}}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2}
	first := e.record("architect-a", in)
	id := EventID(first.Records[0].EventID)
	e.waitSizeState(t, id, SizeReady)
	landingLoopWaitIdle(t, e.f.svc)

	ch := e.f.svc.Subscribe()
	dump := dbtest.Dump(t, e.f.db)
	second := e.record("architect-a", in)
	if !second.Records[0].Duplicate || EventID(second.Records[0].EventID) != id {
		t.Fatalf("second record = %+v, want duplicate of %d", second.Records[0], id)
	}
	if after := dbtest.Dump(t, e.f.db); after != dump {
		t.Fatalf("duplicate registration changed the database\nbefore:\n%s\nafter:\n%s", dump, after)
	}
	select {
	case <-ch:
		t.Fatal("duplicate registration woke subscribers")
	default:
	}
	if calc.count() != 1 {
		t.Errorf("size calculator calls = %d, want 1", calc.count())
	}
	if rows := e.rows(id); len(rows) != 1 || rows[0].State != SizeReady {
		t.Errorf("size rows after duplicate = %+v, want one ready row", rows)
	}
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
		t.Errorf("event-sized events = %v, want [%d]", got, id)
	}
	if !e.f.svc.Idle() {
		t.Fatal("Idle after duplicate = false, want true")
	}
}

// TestSizeLandingExternalCallsOutsideTransaction checks every size calculation for recorded events runs with no transaction open.
func TestSizeLandingExternalCallsOutsideTransaction(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	calc := &sizeCalcLog{env: e}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	submitted := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
	})
	landed := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC3, Base: sizeC2,
	})
	submittedID := EventID(submitted.Records[0].EventID)
	landedID := EventID(landed.Records[0].EventID)
	e.waitSizeState(t, submittedID, SizeReady)
	e.waitSizeState(t, landedID, SizeReady)
	landingLoopWaitIdle(t, e.f.svc)

	sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
		{project: e.project, tip: sizeC1, base: sizeC2},
		{project: e.project, tip: sizeC3, base: sizeC2},
	})
}

// TestSizeCorrectionLandedBaseRecomputes checks correcting a landed event's base replaces its segment commits and wakes the landing loop to recompute its size.
func TestSizeCorrectionLandedBaseRecomputes(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	wantOld := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 2, Deleted: 1},
		Rules:   1,
	}
	wantNew := external.Size{
		Base:    sizeC3,
		Commits: []string{sizeC1, sizeC2},
		Test:    external.Lines{Files: 1, Added: 4, Deleted: 0},
		Rules:   1,
	}
	type segCall struct {
		tip, base string
	}
	var segMu sync.Mutex
	var segCalls []segCall
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		segMu.Lock()
		segCalls = append(segCalls, segCall{tip: tip, base: base})
		segMu.Unlock()
		if tip != sizeC1 {
			return nil, fmt.Errorf("unexpected segment tip %q", tip)
		}
		switch base {
		case sizeC2:
			return []string{"old1", "old2"}, nil
		case sizeC3:
			return []string{"new1", "new2"}, nil
		default:
			return nil, fmt.Errorf("unexpected segment base %q", base)
		}
	}
	calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if tip != sizeC1 {
			return external.Size{}, fmt.Errorf("unexpected tip %q", tip)
		}
		switch base {
		case sizeC2:
			return wantOld, nil
		case sizeC3:
			return wantNew, nil
		default:
			return external.Size{}, fmt.Errorf("unexpected base %q", base)
		}
	}}
	e.setSizeCalculator(calc.calculator())
	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)

	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	e.waitSizeState(t, id, SizeReady)
	landingLoopWaitIdle(t, e.f.svc)

	if got := e.sizeOf(id); got != sizeFromExternal(wantOld, 0) {
		t.Fatalf("initial landed size = %+v, want %+v", got, sizeFromExternal(wantOld, 0))
	}
	if got := sizeLandingSegments(t, e, id); !slices.Equal(got, []string{"old1", "old2"}) {
		t.Fatalf("initial segment commits = %v, want [old1 old2]", got)
	}

	corrected := sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "wrong base", "base": sizeC3})
	if corrected.Event == nil || corrected.Event.Base != sizeC3 {
		t.Fatalf("corrected event = %+v, want base %s", corrected.Event, sizeC3)
	}
	landingLoopWaitFor(t, "size recomputed with corrected base", func() bool {
		rows := e.rows(id)
		return len(rows) == 1 && rows[0].State == SizeReady && rows[0].Base == sizeC3
	})
	landingLoopWaitIdle(t, e.f.svc)

	if row := sizeLandingEventRow(t, e, id); row.Base != sizeC3 {
		t.Errorf("event base = %q, want %q", row.Base, sizeC3)
	}
	if got := sizeLandingSegments(t, e, id); !slices.Equal(got, []string{"new1", "new2"}) {
		t.Errorf("segment commits after correction = %v, want [new1 new2]", got)
	}
	if got := e.sizeOf(id); got != sizeFromExternal(wantNew, 0) {
		t.Errorf("size after correction = %+v, want %+v", got, sizeFromExternal(wantNew, 0))
	}
	sizeAssertReadyRow(t, e.requireRow(id), wantNew, 0)
	sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
		{project: e.project, tip: sizeC1, base: sizeC2},
		{project: e.project, tip: sizeC1, base: sizeC3},
	})
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id, id}) {
		t.Errorf("event-sized events = %v, want [%d %d]", got, id, id)
	}
	segMu.Lock()
	gotSeg := append([]segCall(nil), segCalls...)
	segMu.Unlock()
	wantSeg := []segCall{{tip: sizeC1, base: sizeC2}, {tip: sizeC1, base: sizeC3}}
	if !slices.Equal(gotSeg, wantSeg) {
		t.Errorf("SegmentCommits calls = %+v, want %+v", gotSeg, wantSeg)
	}
}

// TestSizeCorrectionBaseResetInTransaction checks a base correction resets the size row in the same transaction as the event update and segment replacement.
func TestSizeCorrectionBaseResetInTransaction(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != sizeC1 {
			return nil, fmt.Errorf("unexpected segment tip %q", tip)
		}
		switch base {
		case sizeC2:
			return []string{"old1", "old2"}, nil
		case sizeC3:
			return []string{"new1", "new2"}, nil
		default:
			return nil, fmt.Errorf("unexpected segment base %q", base)
		}
	}
	wantOld := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Code: external.Lines{Files: 1, Added: 2, Deleted: 1}, Rules: 1}
	calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if tip != sizeC1 || base != sizeC2 {
			return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
		}
		return wantOld, nil
	}}
	e.setSizeCalculator(calc.calculator())
	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
	if got := e.sizeOf(id); got != sizeFromExternal(wantOld, 0) {
		t.Fatalf("initial size = %+v, want %+v", got, sizeFromExternal(wantOld, 0))
	}
	if got := sizeLandingSegments(t, e, id); !slices.Equal(got, []string{"old1", "old2"}) {
		t.Fatalf("initial segment commits = %v, want [old1 old2]", got)
	}
	sizedBefore := len(e.changeRows(ChangeEventSized))

	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.f.call(t, "architect-a", "correct", map[string]any{"event": int64(id), "why": "wrong base", "base": sizeC3})
		if res.Status < 200 || res.Status >= 300 {
			return fmt.Errorf("ledger.correct status = %d code = %q body = %s", res.Status, res.Code, res.Body)
		}
		return nil
	})

	if row := sizeLandingEventRow(t, e, id); row.Base != sizeC3 {
		t.Errorf("event base = %q, want %q", row.Base, sizeC3)
	}
	if got := sizeLandingSegments(t, e, id); !slices.Equal(got, []string{"new1", "new2"}) {
		t.Errorf("segment commits after correction = %v, want [new1 new2]", got)
	}
	sizeAssertPending(t, e.requireRow(id), id)
	if got := len(e.changeRows(ChangeEventSized)); got != sizedBefore {
		t.Errorf("event-sized changes = %d, want %d", got, sizedBefore)
	}
	if calc.count() != 1 {
		t.Errorf("size calculator calls = %d, want 1", calc.count())
	}
}

// TestSizeCorrectionClearsBase checks clearing a submitted base recomputes with a derived base, clearing a session landed base becomes unavailable, and service landings reject base corrections.
func TestSizeCorrectionClearsBase(t *testing.T) {
	t.Parallel()

	t.Run("submitted uses derived base", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		wantInitial := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Code: external.Lines{Files: 1, Added: 2, Deleted: 1}, Rules: 1}
		wantDerived := external.Size{Base: sizeDerived, BaseDerived: true, Commits: []string{sizeC1, sizeC2}, Code: external.Lines{Files: 2, Added: 5, Deleted: 3}, Rules: 1}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC1 {
				return external.Size{}, fmt.Errorf("unexpected tip %q", tip)
			}
			switch call {
			case 1:
				if base != sizeC2 {
					return external.Size{}, fmt.Errorf("unexpected first base %q", base)
				}
				return wantInitial, nil
			case 2:
				if base != "" {
					return external.Size{}, fmt.Errorf("unexpected second base %q, want empty", base)
				}
				return wantDerived, nil
			default:
				return external.Size{}, fmt.Errorf("unexpected call %d", call)
			}
		}}
		e.setSizeCalculator(calc.calculator())
		out := e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
		})
		id := EventID(out.Records[0].EventID)
		sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
		if got := e.sizeOf(id); got != sizeFromExternal(wantInitial, 0) {
			t.Fatalf("initial size = %+v, want %+v", got, sizeFromExternal(wantInitial, 0))
		}

		sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "let base be derived", "base": ""})
		sizeAssertPending(t, e.requireRow(id), id)
		if row := sizeLandingEventRow(t, e, id); row.Base != "" {
			t.Fatalf("event base after clearing = %q, want empty", row.Base)
		}
		sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
		if got := e.sizeOf(id); got != sizeFromExternal(wantDerived, 0) {
			t.Errorf("size after clearing base = %+v, want %+v", got, sizeFromExternal(wantDerived, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(id), wantDerived, 0)
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
			{project: e.project, tip: sizeC1, base: sizeC2},
			{project: e.project, tip: sizeC1, base: ""},
		})
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id, id}) {
			t.Errorf("event-sized events = %v, want [%d %d]", got, id, id)
		}
	})

	t.Run("session landed becomes unavailable", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		wantInitial := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if call != 1 || tip != sizeC1 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected call %d args %q %q", call, tip, base)
			}
			return wantInitial, nil
		}}
		e.setSizeCalculator(calc.calculator())
		id := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: sizeC1, Base: sizeC2})
		sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
		if got := e.sizeOf(id); got != sizeFromExternal(wantInitial, 0) {
			t.Fatalf("initial size = %+v, want %+v", got, sizeFromExternal(wantInitial, 0))
		}

		sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "no base", "base": ""})
		sizeAssertPending(t, e.requireRow(id), id)
		sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
		sizeAssertTerminalRow(t, e.requireRow(id), SizeUnavailable)
		if got := e.sizeOf(id); got != (Size{State: SizeUnavailable}) {
			t.Errorf("size after clearing landed base = %+v, want unavailable", got)
		}
		if calc.count() != 1 {
			t.Errorf("size calculator calls = %d, want 1", calc.count())
		}
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{id}) {
			t.Errorf("event-sized events = %v, want [%d]", got, id)
		}
	})

	t.Run("service landed rejects base correction", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		boarded := e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: sizeC1, Base: sizeC2, Branch: "segment/test"})
		landed := e.event("", newEvent{
			Item:   unit,
			Event:  EventLanded,
			Commit: sizeC1,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		res := e.f.call(t, "architect-a", "correct", map[string]any{"event": int64(landed), "why": "try base", "base": sizeC3})
		if res.Status < 400 || res.Code != apperr.InvalidArgument {
			t.Fatalf("ledger.correct status = %d code = %q, want invalid-argument", res.Status, res.Code)
		}
		if row := sizeLandingEventRow(t, e, landed); row.Base != "" {
			t.Errorf("service landed base = %q, want empty", row.Base)
		}
		sizeAssertPending(t, e.requireRow(landed), landed)
	})
}

// TestSizeCorrectionFromUnavailable checks unavailable sizes return to pending and recompute when a base correction makes them computable.
func TestSizeCorrectionFromUnavailable(t *testing.T) {
	t.Parallel()

	t.Run("session landed without base", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		want := external.Size{
			Base:    sizeC2,
			Commits: []string{sizeC1},
			Code:    external.Lines{Files: 1, Added: 5, Deleted: 2},
			Rules:   1,
		}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC1 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected size args %q %q", tip, base)
			}
			return want, nil
		}}
		e.setSizeCalculator(calc.calculator())
		eventID := e.event("architect-a", newEvent{
			Item: unit, Event: EventLanded, Commit: sizeC1, Commits: []string{"old1", "old2"},
		})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
			if tip != sizeC1 || base != sizeC2 {
				return nil, fmt.Errorf("unexpected segment args %q %q", tip, base)
			}
			return []string{"new1", "new2"}, nil
		}

		sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
		if got := e.sizeOf(eventID); got != (Size{State: SizeUnavailable}) {
			t.Fatalf("initial size = %+v, want unavailable", got)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Fatalf("event-sized changes after unavailable = %d, want 0", got)
		}
		if got := sizeLandingSegments(t, e, eventID); !slices.Equal(got, []string{"old1", "old2"}) {
			t.Fatalf("initial segment commits = %v, want [old1 old2]", got)
		}

		sizeCorrectEvent(t, e, map[string]any{"event": int64(eventID), "why": "add missing base", "base": sizeC2})
		if row := sizeLandingEventRow(t, e, eventID); row.Base != sizeC2 {
			t.Errorf("event base after correction = %q, want %q", row.Base, sizeC2)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := sizeLandingSegments(t, e, eventID); !slices.Equal(got, []string{"new1", "new2"}) {
			t.Errorf("segment commits after correction = %v, want [new1 new2]", got)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after correction = %d, want 0", got)
		}

		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes after correction")
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("size after correction = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(eventID), want, 0)
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{eventID}) {
			t.Errorf("event-sized events = %v, want [%d]", got, eventID)
		}
		if got := sizeLandingSegments(t, e, eventID); !slices.Equal(got, []string{"new1", "new2"}) {
			t.Errorf("segment commits after size = %v, want [new1 new2]", got)
		}
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{{project: e.project, tip: sizeC1, base: sizeC2}})
	})

	t.Run("submitted invalid base", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		want := external.Size{
			Base:    sizeC3,
			Commits: []string{sizeC1},
			Test:    external.Lines{Files: 1, Added: 4, Deleted: 1},
			Rules:   1,
		}
		calc := &sizeCalcLog{env: e, fn: func(_ context.Context, _ int, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC1 {
				return external.Size{}, fmt.Errorf("unexpected tip %q", tip)
			}
			switch base {
			case sizeC2:
				return external.Size{}, apperr.New(apperr.InvalidArgument, "base %s does not exist", sizeC2)
			case sizeC3:
				return want, nil
			default:
				return external.Size{}, fmt.Errorf("unexpected base %q", base)
			}
		}}
		e.setSizeCalculator(calc.calculator())
		eventID := e.submitted(unit, sizeC1, sizeC2)

		sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
		if got := e.sizeOf(eventID); got != (Size{State: SizeUnavailable}) {
			t.Fatalf("initial size = %+v, want unavailable", got)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Fatalf("event-sized changes after unavailable = %d, want 0", got)
		}

		sizeCorrectEvent(t, e, map[string]any{"event": int64(eventID), "why": "fix invalid base", "base": sizeC3})
		if row := sizeLandingEventRow(t, e, eventID); row.Base != sizeC3 {
			t.Errorf("event base after correction = %q, want %q", row.Base, sizeC3)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after correction = %d, want 0", got)
		}

		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes after correction")
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("size after correction = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(eventID), want, 0)
		if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{eventID}) {
			t.Errorf("event-sized events = %v, want [%d]", got, eventID)
		}
		sizeRequireCalcCalls(t, calc, []sizeCalcRecord{
			{project: e.project, tip: sizeC1, base: sizeC2},
			{project: e.project, tip: sizeC1, base: sizeC3},
		})
	})
}

// TestSizeCorrectionNonBaseKeepsSize checks corrections that do not change base leave the stored size untouched.
func TestSizeCorrectionNonBaseKeepsSize(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	want := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Code: external.Lines{Files: 1, Added: 3, Deleted: 1}, Rules: 1}
	calc := &sizeCalcLog{env: e, fn: func(_ context.Context, call int, _ external.ProjectID, tip, base string) (external.Size, error) {
		if call != 1 || tip != sizeC1 || base != sizeC2 {
			return external.Size{}, fmt.Errorf("unexpected call %d args %q %q", call, tip, base)
		}
		return want, nil
	}}
	e.setSizeCalculator(calc.calculator())
	out := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2,
	})
	id := EventID(out.Records[0].EventID)
	sizeMust(t, e.runFillSizes(t.Context()), "initial fillSizes")
	before := e.requireRow(id)
	if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
		t.Fatalf("initial size = %+v, want %+v", got, sizeFromExternal(want, 0))
	}

	sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "fix reason", "reason": "new reason"})
	if after := e.requireRow(id); !reflect.DeepEqual(after, before) {
		t.Fatalf("reason correction changed size row\nbefore: %+v\nafter:  %+v", before, after)
	}
	sizeCorrectEvent(t, e, map[string]any{"event": int64(id), "why": "same base", "base": sizeC2})
	if after := e.requireRow(id); !reflect.DeepEqual(after, before) {
		t.Fatalf("same base correction changed size row\nbefore: %+v\nafter:  %+v", before, after)
	}
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes after non-base corrections")
	if calc.count() != 1 {
		t.Errorf("size calculator calls = %d, want 1", calc.count())
	}
	if got := e.sizeOf(id); got != sizeFromExternal(want, 0) {
		t.Errorf("size after non-base corrections = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
}
