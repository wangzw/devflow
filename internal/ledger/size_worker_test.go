package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	sizeC1        = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	sizeC2        = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	sizeC3        = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	sizeC4        = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	sizeOther     = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	sizeDerived   = "0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d"
	sizeUnrelated = "1234567890abcdef1234567890abcdef12345678"
)

type sizeCalcCall struct {
	project   external.ProjectID
	tip, base string
}

func (e *sizeEnv) setSizeCalculator(fn sizeCalculator) {
	e.f.svc.sizeCalculator = fn
}

func (e *sizeEnv) runFillSizes(ctx context.Context) error {
	e.t.Helper()
	return e.f.svc.landing.fillSizes(ctx)
}

func (e *sizeEnv) unitIn(project external.ProjectID, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: title}
	sizeMust(e.t, e.f.db.Create(&row).Error, "creating item")
	e.f.event(e.t, "", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *sizeEnv) submitted(unit ItemID, commit, base string) EventID {
	e.t.Helper()
	return e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: commit, Base: base})
}

func (e *sizeEnv) changeRows(kind string) []changeRow {
	e.t.Helper()
	var rows []changeRow
	sizeMust(e.t, e.f.db.Where("kind = ?", kind).Order("seq ASC").Find(&rows).Error, "loading changes")
	return rows
}

func sizeFromExternal(s external.Size, foreign ItemID) Size {
	return Size{
		State:       SizeReady,
		Base:        s.Base,
		BaseDerived: s.BaseDerived,
		Commits:     len(s.Commits),
		Code:        s.Code,
		Test:        s.Test,
		Docs:        s.Docs,
		Generated:   s.Generated,
		ForeignItem: foreign,
	}
}

func sizeAssertTerminalRow(t *testing.T, row sizeRow, state SizeState) {
	t.Helper()
	if row.State != state {
		t.Errorf("size row state = %q, want %q", row.State, state)
	}
	if row.Base != "" || row.BaseDerived != nil || row.Commits != nil ||
		row.CodeFiles != nil || row.CodeAdded != nil || row.CodeDeleted != nil ||
		row.TestFiles != nil || row.TestAdded != nil || row.TestDeleted != nil ||
		row.DocsFiles != nil || row.DocsAdded != nil || row.DocsDeleted != nil ||
		row.GeneratedFiles != nil || row.GeneratedAdded != nil || row.GeneratedDeleted != nil ||
		row.Rules != nil || row.ForeignItem != nil {
		t.Errorf("terminal size row for event %d = %+v, want no values", row.EventID, row)
	}
}

func sizeAssertReadyRow(t *testing.T, row sizeRow, want external.Size, wantForeign ItemID) {
	t.Helper()
	if row.State != SizeReady {
		t.Errorf("size row state = %q, want %q", row.State, SizeReady)
	}
	if row.Base != want.Base {
		t.Errorf("size row base = %q, want %q", row.Base, want.Base)
	}
	if row.BaseDerived == nil || *row.BaseDerived != want.BaseDerived {
		t.Errorf("size row base_derived = %v, want %v", row.BaseDerived, want.BaseDerived)
	}
	checkInt := func(column string, got *int, expected int) {
		t.Helper()
		if got == nil || *got != expected {
			t.Errorf("size row %s = %v, want %d", column, got, expected)
		}
	}
	checkInt("commits", row.Commits, len(want.Commits))
	checkInt("code_files", row.CodeFiles, want.Code.Files)
	checkInt("code_added", row.CodeAdded, want.Code.Added)
	checkInt("code_deleted", row.CodeDeleted, want.Code.Deleted)
	checkInt("test_files", row.TestFiles, want.Test.Files)
	checkInt("test_added", row.TestAdded, want.Test.Added)
	checkInt("test_deleted", row.TestDeleted, want.Test.Deleted)
	checkInt("docs_files", row.DocsFiles, want.Docs.Files)
	checkInt("docs_added", row.DocsAdded, want.Docs.Added)
	checkInt("docs_deleted", row.DocsDeleted, want.Docs.Deleted)
	checkInt("generated_files", row.GeneratedFiles, want.Generated.Files)
	checkInt("generated_added", row.GeneratedAdded, want.Generated.Added)
	checkInt("generated_deleted", row.GeneratedDeleted, want.Generated.Deleted)
	checkInt("rules", row.Rules, want.Rules)
	if wantForeign == 0 {
		if row.ForeignItem != nil {
			t.Errorf("size row foreign_item = %d, want none", *row.ForeignItem)
		}
	} else if row.ForeignItem == nil || *row.ForeignItem != wantForeign {
		t.Errorf("size row foreign_item = %v, want %d", row.ForeignItem, wantForeign)
	}
}

// TestSizeComputeAcceptance checks submitted and landed events each record their own categorized size and rule version.
func TestSizeComputeAcceptance(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	}).Records[0].EventID)
	landed := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC3, Base: sizeC2,
	}).Records[0].EventID)

	submittedWant := external.Size{
		Base:        sizeC1,
		BaseDerived: false,
		Commits:     []string{sizeC2},
		Code:        external.Lines{Files: 1, Added: 12, Deleted: 3},
		Test:        external.Lines{Files: 1, Added: 8, Deleted: 1},
		Docs:        external.Lines{Files: 1, Added: 5, Deleted: 2},
		Generated:   external.Lines{Files: 2, Added: 7, Deleted: 4},
		Rules:       1,
	}
	landedWant := external.Size{
		Base:        sizeC2,
		BaseDerived: false,
		Commits:     []string{sizeC3, sizeC4},
		Code:        external.Lines{Files: 2, Added: 30, Deleted: 6},
		Test:        external.Lines{Files: 0, Added: 0, Deleted: 0},
		Docs:        external.Lines{Files: 0, Added: 0, Deleted: 0},
		Generated:   external.Lines{Files: 0, Added: 0, Deleted: 0},
		Rules:       1,
	}
	var calls []sizeCalcCall
	e.setSizeCalculator(func(_ context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		calls = append(calls, sizeCalcCall{project: id, tip: tip, base: base})
		switch tip {
		case sizeC2:
			return submittedWant, nil
		case sizeC3:
			return landedWant, nil
		default:
			return external.Size{}, fmt.Errorf("unexpected tip %q", tip)
		}
	})

	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	wantCalls := []sizeCalcCall{
		{project: e.project, tip: sizeC2, base: sizeC1},
		{project: e.project, tip: sizeC3, base: sizeC2},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("size calculator calls = %+v, want %+v", calls, wantCalls)
	}
	for i := range wantCalls {
		if calls[i] != wantCalls[i] {
			t.Errorf("size calculator call %d = %+v, want %+v", i, calls[i], wantCalls[i])
		}
	}
	if got, want := e.sizeOf(submitted), sizeFromExternal(submittedWant, 0); got != want {
		t.Errorf("submitted size = %+v, want %+v", got, want)
	}
	if got, want := e.sizeOf(landed), sizeFromExternal(landedWant, 0); got != want {
		t.Errorf("landed size = %+v, want %+v", got, want)
	}
	sizeAssertReadyRow(t, e.requireRow(submitted), submittedWant, 0)
	sizeAssertReadyRow(t, e.requireRow(landed), landedWant, 0)
	changes := e.changeRows(ChangeEventSized)
	if len(changes) != 2 {
		t.Fatalf("event-sized changes = %d, want 2", len(changes))
	}
	if changes[0].Ref == nil || EventID(*changes[0].Ref) != submitted {
		t.Errorf("first event-sized ref = %v, want %d", changes[0].Ref, submitted)
	}
	if changes[1].Ref == nil || EventID(*changes[1].Ref) != landed {
		t.Errorf("second event-sized ref = %v, want %d", changes[1].Ref, landed)
	}
}

// TestSizeComputeDerivedBase checks a submitted event without base passes an empty base and records the derived base and flag.
func TestSizeComputeDerivedBase(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC1,
	}).Records[0].EventID)
	want := external.Size{
		Base:        sizeDerived,
		BaseDerived: true,
		Commits:     []string{sizeC2, sizeC1},
		Code:        external.Lines{Files: 1, Added: 4, Deleted: 1},
		Rules:       1,
	}
	var gotTip, gotBase string
	called := 0
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		called++
		gotTip, gotBase = tip, base
		return want, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if called != 1 || gotTip != sizeC1 || gotBase != "" {
		t.Errorf("ChangeSize call = %d with tip %q base %q, want once with %q and empty base", called, gotTip, gotBase, sizeC1)
	}
	if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
		t.Errorf("derived-base size = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	sizeAssertReadyRow(t, e.requireRow(eventID), want, 0)
}

// TestSizeComputeImmediateStates checks no-commits and unavailable decisions without an external call.
func TestSizeComputeImmediateStates(t *testing.T) {
	t.Parallel()

	t.Run("submitted without commit", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := EventID(e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Note: "waiting for a commit",
		}).Records[0].EventID)
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		ch := e.f.svc.Subscribe()
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeNoCommits)
		if got := e.sizeOf(eventID); got != (Size{State: SizeNoCommits}) {
			t.Errorf("size = %+v, want state no-commits only", got)
		}
		if len(e.changeRows(ChangeEventSized)) != 0 {
			t.Errorf("event-sized changes present for no-commits event")
		}
		select {
		case <-ch:
			t.Error("subscribers woken for terminal size")
		default:
		}
	})

	t.Run("session landed without base", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := EventID(e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC1,
		}).Records[0].EventID)
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
		if got := e.sizeOf(eventID); got != (Size{State: SizeUnavailable}) {
			t.Errorf("size = %+v, want state unavailable only", got)
		}
		if len(e.changeRows(ChangeEventSized)) != 0 {
			t.Errorf("event-sized changes present for unavailable event")
		}
	})

	t.Run("service landed without cause", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.event("", newEvent{Item: unit, Event: EventLanded, Commit: sizeC1})
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
	})

	t.Run("service landed cause is not boarded", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: sizeC1})
		eventID := e.event("", newEvent{
			Item:   unit,
			Event:  EventLanded,
			Commit: sizeC1,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(approved)}},
		})
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
	})

	t.Run("service landed boarded commit empty", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		boarded := e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: "", Base: sizeC2, Branch: "segment/test"})
		eventID := e.event("", newEvent{
			Item:   unit,
			Event:  EventLanded,
			Commit: sizeC1,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
	})

	t.Run("service landed boarded base empty", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		boarded := e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: sizeC1, Base: "", Branch: "segment/test"})
		eventID := e.event("", newEvent{
			Item:   unit,
			Event:  EventLanded,
			Commit: sizeC1,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		called := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			called++
			return external.Size{}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if called != 0 {
			t.Errorf("size calculator calls = %d, want 0", called)
		}
		sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
	})
}

// TestSizeComputeInvalidArgument checks a definite rejection marks the size unavailable, warns nothing, and is not retried.
func TestSizeComputeInvalidArgument(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		base string
		err  error
	}{
		{"commit missing", sizeC2, apperr.New(apperr.InvalidArgument, "commit %s does not exist", sizeC1)},
		{"base missing", sizeC2, apperr.New(apperr.InvalidArgument, "base %s does not exist", sizeC2)},
		{"base not ancestor", sizeC2, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")},
		{"derived base no common ancestor", "", apperr.New(apperr.InvalidArgument, "commit has no common ancestor with target branch")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeEnv(t)
			unit := e.item(KindUnit, "unit")
			eventID := e.submitted(unit, sizeC1, tc.base)
			calls := 0
			e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
				calls++
				return external.Size{}, tc.err
			})
			handler := &segLogHandler{}
			ctx := segCtx(t, handler)
			sizeMust(t, e.runFillSizes(ctx), "fillSizes")
			if calls != 1 {
				t.Errorf("size calculator calls = %d, want 1", calls)
			}
			sizeAssertTerminalRow(t, e.requireRow(eventID), SizeUnavailable)
			if got := e.sizeOf(eventID); got != (Size{State: SizeUnavailable}) {
				t.Errorf("size = %+v, want state unavailable only", got)
			}
			if len(e.changeRows(ChangeEventSized)) != 0 {
				t.Errorf("event-sized changes present for unavailable event")
			}
			if warns := handler.warns(); len(warns) != 0 {
				t.Errorf("warnings = %+v, want none", warns)
			}
			sizeMust(t, e.runFillSizes(ctx), "fillSizes retry")
			if calls != 1 {
				t.Errorf("size calculator calls after retry = %d, want 1", calls)
			}
		})
	}
}

// TestSizeComputePendingRetry checks transient calculation errors keep the row pending, warn once per project, and retry later.
func TestSizeComputePendingRetry(t *testing.T) {
	t.Parallel()

	runRetry := func(t *testing.T, firstErr error) {
		t.Helper()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		want := external.Size{
			Base:        sizeC2,
			BaseDerived: false,
			Commits:     []string{sizeC1},
			Code:        external.Lines{Files: 1, Added: 3, Deleted: 1},
			Rules:       1,
		}
		calls := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			calls++
			if calls == 1 {
				return external.Size{}, firstErr
			}
			return want, nil
		})
		handler := &segLogHandler{}
		ctx := segCtx(t, handler)
		sizeMust(t, e.runFillSizes(ctx), "first fillSizes")
		if calls != 1 {
			t.Errorf("size calculator calls = %d, want 1", calls)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := e.sizeOf(eventID); got != (Size{State: SizePending}) {
			t.Errorf("size after transient error = %+v, want state pending only", got)
		}
		if len(e.changeRows(ChangeEventSized)) != 0 {
			t.Errorf("event-sized changes present after transient error")
		}
		warns := handler.warns()
		if len(warns) != 1 {
			t.Fatalf("warnings = %d, want 1", len(warns))
		}
		if got := warns[0].attrs["project"].String(); got != "example/app" {
			t.Errorf("warning project = %q, want example/app", got)
		}
		if got := fmt.Sprint(warns[0].attrs["event"].Any()); got != fmt.Sprint(int64(eventID)) {
			t.Errorf("warning event = %q, want %d", got, eventID)
		}

		e.f.clock.Advance(time.Minute)
		sizeMust(t, e.runFillSizes(ctx), "second fillSizes")
		if calls != 2 {
			t.Errorf("size calculator calls after retry = %d, want 2", calls)
		}
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("size after retry = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		if rows := e.changeRows(ChangeEventSized); len(rows) != 1 {
			t.Errorf("event-sized changes after retry = %d, want 1", len(rows))
		}
		if warns := handler.warns(); len(warns) != 1 {
			t.Errorf("warnings after retry = %d, want 1", len(warns))
		}
	}

	t.Run("external unavailable", func(t *testing.T) {
		t.Parallel()
		runRetry(t, apperr.New(apperr.ExternalUnavailable, "clones cannot be read"))
	})

	t.Run("computation error", func(t *testing.T) {
		t.Parallel()
		runRetry(t, errors.New("shallow history cannot be computed"))
	})

	t.Run("warns once per project per round", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		otherProject := e.f.external.addProject("other/lib")
		unit1 := e.item(KindUnit, "first")
		unit2 := e.item(KindUnit, "second")
		unitOther := e.unitIn(otherProject, "other")
		ev1 := e.submitted(unit1, sizeC1, sizeC2)
		ev2 := e.submitted(unit2, sizeC3, sizeC2)
		evOther := e.submitted(unitOther, sizeOther, sizeC2)
		calls := 0
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			calls++
			return external.Size{}, apperr.New(apperr.ExternalUnavailable, "clones cannot be read")
		})
		handler := &segLogHandler{}
		sizeMust(t, e.runFillSizes(segCtx(t, handler)), "fillSizes")
		if calls != 3 {
			t.Errorf("size calculator calls = %d, want 3", calls)
		}
		for _, ev := range []EventID{ev1, ev2, evOther} {
			sizeAssertPending(t, e.requireRow(ev), ev)
		}
		warns := handler.warns()
		if len(warns) != 2 {
			t.Fatalf("warnings = %d, want 2", len(warns))
		}
		projects := make(map[string]bool, len(warns))
		for _, warn := range warns {
			projects[warn.attrs["project"].String()] = true
		}
		if len(projects) != 2 || !projects["example/app"] || !projects["other/lib"] {
			t.Errorf("warning projects = %v, want example/app and other/lib", projects)
		}
	})
}

// TestSizeComputeOrder checks pending sizes are processed by project and then event ID.
func TestSizeComputeOrder(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	otherProject := e.f.external.addProject("other/lib")
	otherUnit := e.unitIn(otherProject, "other")
	e.submitted(otherUnit, sizeOther, sizeC2)
	unitB := e.item(KindUnit, "unit-b")
	e.submitted(unitB, sizeC3, sizeC2)
	unitA := e.item(KindUnit, "unit-a")
	e.submitted(unitA, sizeC4, sizeC2)

	var calls []sizeCalcCall
	e.setSizeCalculator(func(_ context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		calls = append(calls, sizeCalcCall{project: id, tip: tip, base: base})
		return external.Size{Base: base, Commits: []string{tip}, Rules: 1}, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	want := []sizeCalcCall{
		{project: e.project, tip: sizeC3, base: sizeC2},
		{project: e.project, tip: sizeC4, base: sizeC2},
		{project: otherProject, tip: sizeOther, base: sizeC2},
	}
	if len(calls) != len(want) {
		t.Fatalf("size calculator calls = %+v, want %+v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("size calculator call %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
}

// TestSizeComputeSkipsSoftDeletedEvent checks a pending row whose event was soft deleted in SQL is skipped without calling the calculator or changing the row.
func TestSizeComputeSkipsSoftDeletedEvent(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	calls := 0
	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		calls++
		return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
	})
	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventRow{}).Where("id = ?", eventID).Update("deleted_at", e.f.clock.Now()).Error
	})
	sizeMust(t, err, "soft deleting event")
	sizeAssertPending(t, e.requireRow(eventID), eventID)

	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if calls != 0 {
		t.Errorf("size calculator calls = %d, want 0", calls)
	}
	sizeAssertPending(t, e.requireRow(eventID), eventID)
	if got := len(e.changeRows(ChangeEventSized)); got != 0 {
		t.Errorf("event-sized changes = %d, want 0", got)
	}
}

// TestSizeComputeWarnsEachFailedRound checks repeated transient failures in consecutive landing runs each write one warning and a later success writes none.
func TestSizeComputeWarnsEachFailedRound(t *testing.T) {
	t.Parallel()
	e := newSizeLandingEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}
	calls := 0
	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		calls++
		if calls <= 2 {
			return external.Size{}, apperr.New(apperr.ExternalUnavailable, "clones cannot be read")
		}
		return want, nil
	})
	h := &landingCheckLog{}
	ctx := landingCheckContext(t.Context(), h)
	warnCount := func() int {
		n := 0
		for _, rec := range h.snapshot() {
			if rec.level != slog.LevelWarn {
				continue
			}
			if rec.message != "ledger: leaving change size for the next run" {
				t.Errorf("warning message = %q, want leaving change size", rec.message)
			}
			if got := landingCheckAttr(rec, "project"); got != "example/app" {
				t.Errorf("warning project = %q, want example/app", got)
			}
			n++
		}
		return n
	}
	for round := 1; round <= 2; round++ {
		sizeMust(t, e.f.svc.landing.run(ctx), fmt.Sprintf("landing run %d", round))
		if got := warnCount(); got != round {
			t.Fatalf("warnings after failed round %d = %d, want %d", round, got, round)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
	}
	if got := len(e.changeRows(ChangeEventSized)); got != 0 {
		t.Errorf("event-sized changes after failed rounds = %d, want 0", got)
	}

	sizeMust(t, e.f.svc.landing.run(ctx), "landing run after failures")
	if calls != 3 {
		t.Errorf("size calculator calls = %d, want 3", calls)
	}
	if got := warnCount(); got != 2 {
		t.Errorf("warnings after success = %d, want 2", got)
	}
	if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
		t.Errorf("size after success = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	if got := sizeEventSizedEvents(t, e); !slices.Equal(got, []EventID{eventID}) {
		t.Errorf("event-sized events after success = %v, want [%d]", got, eventID)
	}
}

// TestSizeComputeForeignItem checks foreign unit detection across event kinds, segment commits, abbreviations, ordering, deletion and scope.
func TestSizeComputeForeignItem(t *testing.T) {
	t.Parallel()
	newCase := func(t *testing.T) (*sizeEnv, EventID) {
		t.Helper()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "current")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, _, base string) (external.Size, error) {
			return external.Size{Base: base, Commits: []string{sizeC1, sizeC3}, Rules: 1}, nil
		})
		return e, eventID
	}

	for _, kind := range []Event{EventSubmitted, EventApproved, EventBoarded, EventLanded} {
		kind := kind
		t.Run("event kind "+string(kind), func(t *testing.T) {
			t.Parallel()
			e, current := newCase(t)
			other := e.item(KindUnit, "other")
			e.event("architect-a", newEvent{
				Item: other, Event: kind, Commit: sizeC3, Base: sizeC2, Branch: "segment/test",
			})
			sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
			if got := e.sizeOf(current).ForeignItem; got != other {
				t.Errorf("foreign item = %d, want %d", got, other)
			}
		})
	}

	t.Run("event commit abbreviation", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeC3[:7]})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != other {
			t.Errorf("foreign item = %d, want %d", got, other)
		}
	})

	t.Run("segment commits", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		e.event("", newEvent{Item: other, Event: EventBoarded, Commit: sizeOther, Base: sizeC2, Commits: []string{sizeC3}})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != other {
			t.Errorf("foreign item = %d, want %d", got, other)
		}
	})

	t.Run("segment commit abbreviation", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		e.event("", newEvent{Item: other, Event: EventBoarded, Commit: sizeOther, Base: sizeC2, Commits: []string{sizeC3[:8]}})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != other {
			t.Errorf("foreign item = %d, want %d", got, other)
		}
	})

	t.Run("most recent matching event", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		unitA := e.item(KindUnit, "unit-a")
		unitC := e.item(KindUnit, "unit-c")
		unitB := e.item(KindUnit, "unit-b")
		matchA := e.event("architect-a", newEvent{Item: unitA, Event: EventApproved, Commit: sizeC1})
		matchB := e.event("architect-a", newEvent{Item: unitB, Event: EventApproved, Commit: sizeC3})
		matchC := e.event("architect-a", newEvent{Item: unitC, Event: EventApproved, Commit: sizeC3})
		base := e.f.clock.Now()
		times := []struct {
			event EventID
			at    time.Time
		}{
			{matchA, base.Add(-2 * time.Hour)},
			{matchC, base.Add(time.Hour)},
			{matchB, base.Add(2 * time.Hour)},
		}
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			for _, item := range times {
				if err := tx.Model(&eventRow{}).Where("id = ?", item.event).Update("at", item.at).Error; err != nil {
					return err
				}
			}
			return nil
		})
		sizeMust(t, err, "setting event times")
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != unitC {
			t.Errorf("foreign item = %d, want %d (largest matching event ID)", got, unitC)
		}
	})

	t.Run("same unit matches multiple times", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeC3})
		e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeC1})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != other {
			t.Errorf("foreign item = %d, want %d", got, other)
		}
	})

	t.Run("deleted event excluded", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		ev := e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeC3})
		e.delete("architect-a", ev, "recorded by mistake")
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("deleted event segment commits excluded", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		ev := e.event("", newEvent{Item: other, Event: EventBoarded, Commit: sizeOther, Base: sizeC2, Commits: []string{sizeC3}})
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", ev).Update("deleted_at", e.f.clock.Now()).Error
		})
		sizeMust(t, err, "soft deleting event")
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("other project excluded", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		otherProject := e.f.external.addProject("other/lib")
		other := e.unitIn(otherProject, "other")
		e.event("", newEvent{Item: other, Event: EventApproved, Commit: sizeC3})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("own item excluded", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		var unit ItemID
		var rows []eventRow
		sizeMust(t, e.f.db.Where("id = ?", current).Limit(1).Find(&rows).Error, "loading submitted event")
		unit = rows[0].ItemID
		e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: sizeC3})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("non-unit item excluded", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		task := e.item(KindTask, "task")
		e.event("", newEvent{Item: task, Event: EventApproved, Commit: sizeC3})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("no match", func(t *testing.T) {
		t.Parallel()
		e, current := newCase(t)
		other := e.item(KindUnit, "other")
		e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeUnrelated})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})

	t.Run("empty returned commits", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "current")
		current := e.submitted(unit, sizeC1, sizeC2)
		other := e.item(KindUnit, "other")
		e.event("architect-a", newEvent{Item: other, Event: EventApproved, Commit: sizeC1})
		e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, _, base string) (external.Size, error) {
			return external.Size{Base: base, Commits: nil, Rules: 1}, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(current).ForeignItem; got != 0 {
			t.Errorf("foreign item = %d, want none", got)
		}
	})
}

// TestSizeComputeEventSizedChange checks a ready size appends one event-sized change with the documented fields and wakes subscribers.
func TestSizeComputeEventSizedChange(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 2, Deleted: 3},
		Rules:   1,
	}
	calls := 0
	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		calls++
		return want, nil
	})
	ch := e.f.svc.Subscribe()
	e.f.clock.Advance(3 * time.Minute)
	writeAt := e.f.clock.Now()
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	landingLoopWaitSignal(t, "event-sized subscriber wake", ch)

	rows := e.changeRows(ChangeEventSized)
	if len(rows) != 1 {
		t.Fatalf("event-sized changes = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ProjectID != e.project {
		t.Errorf("event-sized project = %d, want %d", row.ProjectID, e.project)
	}
	if row.ItemID == nil || *row.ItemID != unit {
		t.Errorf("event-sized item = %v, want %d", row.ItemID, unit)
	}
	if row.Ref == nil || EventID(*row.Ref) != eventID {
		t.Errorf("event-sized ref = %v, want %d", row.Ref, eventID)
	}
	if row.By != nil {
		t.Errorf("event-sized by = %d, want service", *row.By)
	}
	if !row.At.Equal(writeAt) {
		t.Errorf("event-sized at = %v, want %v", row.At, writeAt)
	}
	if row.Data != "" {
		t.Errorf("event-sized data = %q, want empty", row.Data)
	}

	sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
	if calls != 1 {
		t.Errorf("size calculator calls = %d, want 1", calls)
	}
	if got := len(e.changeRows(ChangeEventSized)); got != 1 {
		t.Errorf("event-sized changes after second run = %d, want 1", got)
	}
	select {
	case <-ch:
		t.Error("subscribers woken by second fillSizes")
	default:
	}
}

// TestSizeComputeReadyRowNotRecomputed checks a ready row is not recomputed and keeps its recorded size when the external calculation fails later.
func TestSizeComputeReadyRowNotRecomputed(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 5, Deleted: 2},
		Rules:   1,
	}
	calls := 0
	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		calls++
		return want, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "first fillSizes")
	if calls != 1 {
		t.Fatalf("size calculator calls = %d, want 1", calls)
	}
	recorded := e.sizeOf(eventID)

	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		calls++
		return external.Size{}, apperr.New(apperr.InvalidArgument, "commit and branch no longer exist")
	})
	e.f.clock.Advance(time.Minute)
	sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
	if calls != 1 {
		t.Errorf("size calculator calls after ready = %d, want 1", calls)
	}
	if got := e.sizeOf(eventID); got != recorded {
		t.Errorf("stored size after second run = %+v, want %+v", got, recorded)
	}
	if got := len(e.changeRows(ChangeEventSized)); got != 1 {
		t.Errorf("event-sized changes = %d, want 1", got)
	}
}

// TestSizeComputeBackfilledAndZeroCommits checks backfilled pending events are computed and a ready size with no commits records zero.
func TestSizeComputeBackfilledAndZeroCommits(t *testing.T) {
	t.Parallel()

	t.Run("backfilled submitted", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		anchor := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: sizeC4})
		eventID := e.event("architect-a", newEvent{
			Item: unit, Event: EventSubmitted, Commit: sizeC1, Base: sizeC2, Before: anchor,
		})
		want := external.Size{
			Base:    sizeC2,
			Commits: []string{sizeC1},
			Code:    external.Lines{Files: 1, Added: 1, Deleted: 1},
			Rules:   1,
		}
		e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
			if tip != sizeC1 || base != sizeC2 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return want, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("backfilled size = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
	})

	t.Run("ready with zero commits", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		want := external.Size{
			Base:        sizeC2,
			BaseDerived: false,
			Commits:     nil,
			Rules:       1,
		}
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			return want, nil
		})
		sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("zero-commit size = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		sizeAssertReadyRow(t, e.requireRow(eventID), want, 0)
		if got := len(e.changeRows(ChangeEventSized)); got != 1 {
			t.Errorf("event-sized changes = %d, want 1", got)
		}
	})
}

// TestSizeComputeFailEachWrite checks every failed write while storing a ready size and its event-sized change rolls both back.
func TestSizeComputeFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 9, Deleted: 2},
		Rules:   1,
	}
	e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		return want, nil
	})
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		return e.f.svc.landing.fillSizes(t.Context())
	})
	if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
		t.Errorf("size after FailEachWrite = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	sizeAssertReadyRow(t, e.requireRow(eventID), want, 0)
	if rows := e.changeRows(ChangeEventSized); len(rows) != 1 {
		t.Errorf("event-sized changes after FailEachWrite = %d, want 1", len(rows))
	}
}

// TestSizeComputeRecheck checks the write transaction discards results when the event is deleted or inputs or its boarded event change during calculation.
func TestSizeComputeRecheck(t *testing.T) {
	t.Parallel()

	t.Run("event deleted", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		entered := make(chan struct{})
		release := make(chan struct{})
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
			close(entered)
			select {
			case <-release:
				return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
			case <-ctx.Done():
				return external.Size{}, ctx.Err()
			}
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.landing.fillSizes(t.Context()) }()
		landingLoopWaitSignal(t, "size calculation to start", entered)
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", eventID).Update("deleted_at", e.f.clock.Now()).Error
		})
		sizeMust(t, err, "soft deleting event")
		close(release)
		select {
		case err := <-done:
			sizeMust(t, err, "fillSizes")
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for fillSizes")
		}
		rows := e.rows(eventID)
		if len(rows) != 1 || rows[0].State != SizePending {
			t.Errorf("size rows after deletion during calculation = %+v, want pending", rows)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after deletion = %d, want 0", got)
		}
	})

	t.Run("base changed", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		entered := make(chan struct{})
		release := make(chan struct{})
		calls := 0
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
			calls++
			if calls == 1 {
				close(entered)
				select {
				case <-release:
					return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
				case <-ctx.Done():
					return external.Size{}, ctx.Err()
				}
			}
			if tip != sizeC1 || base != sizeC3 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}, nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.landing.fillSizes(t.Context()) }()
		landingLoopWaitSignal(t, "first size calculation to start", entered)
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			if err := tx.Model(&eventRow{}).Where("id = ?", eventID).Update("base", sizeC3).Error; err != nil {
				return err
			}
			return e.f.svc.resetSizeForBaseChange(tx, eventID)
		})
		sizeMust(t, err, "changing base")
		close(release)
		select {
		case err := <-done:
			sizeMust(t, err, "first fillSizes")
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first fillSizes")
		}
		if rows := e.rows(eventID); len(rows) != 1 || rows[0].State != SizePending {
			t.Errorf("size rows after base change = %+v, want pending", rows)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after base change = %d, want 0", got)
		}
		sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
		if calls != 2 {
			t.Errorf("size calculator calls = %d, want 2", calls)
		}
		want := external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("size after base change = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 1 {
			t.Errorf("event-sized changes after recompute = %d, want 1", got)
		}
	})

	t.Run("boarded base changed", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		boarded := e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: sizeC1, Base: sizeC2, Branch: "segment/test"})
		eventID := e.event("", newEvent{
			Item:   unit,
			Event:  EventLanded,
			Commit: sizeC1,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
		})
		entered := make(chan struct{})
		release := make(chan struct{})
		calls := 0
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
			calls++
			if calls == 1 {
				close(entered)
				select {
				case <-release:
					return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
				case <-ctx.Done():
					return external.Size{}, ctx.Err()
				}
			}
			if tip != sizeC1 || base != sizeC3 {
				return external.Size{}, fmt.Errorf("unexpected args %q %q", tip, base)
			}
			return external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}, nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.landing.fillSizes(t.Context()) }()
		landingLoopWaitSignal(t, "service landed size calculation to start", entered)
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", boarded).Update("base", sizeC3).Error
		})
		sizeMust(t, err, "changing boarded base")
		close(release)
		select {
		case err := <-done:
			sizeMust(t, err, "first fillSizes")
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first fillSizes")
		}
		if rows := e.rows(eventID); len(rows) != 1 || rows[0].State != SizePending {
			t.Errorf("size rows after boarded base change = %+v, want pending", rows)
		}
		sizeMust(t, e.runFillSizes(t.Context()), "second fillSizes")
		if calls != 2 {
			t.Errorf("size calculator calls = %d, want 2", calls)
		}
		want := external.Size{Base: sizeC3, Commits: []string{sizeC1}, Rules: 1}
		if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
			t.Errorf("size after boarded base change = %+v, want %+v", got, sizeFromExternal(want, 0))
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 1 {
			t.Errorf("event-sized changes after recompute = %d, want 1", got)
		}
	})
}

// TestSizeComputeRecheckStateAndIdentity checks the write recheck discards a ready result when the size row leaves pending or the event identity changes while calculation is blocked.
func TestSizeComputeRecheckStateAndIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		wantState SizeState
		mutate    func(t *testing.T, e *sizeEnv, eventID EventID, unit ItemID)
	}{
		{
			name:      "size row ready",
			wantState: SizeReady,
			mutate: func(t *testing.T, e *sizeEnv, eventID EventID, _ ItemID) {
				t.Helper()
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&sizeRow{}).Where("event_id = ?", eventID).Update("state", string(SizeReady)).Error
				})
				sizeMust(t, err, "changing size row state")
			},
		},
		{
			name:      "size row unavailable",
			wantState: SizeUnavailable,
			mutate: func(t *testing.T, e *sizeEnv, eventID EventID, _ ItemID) {
				t.Helper()
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&sizeRow{}).Where("event_id = ?", eventID).Update("state", string(SizeUnavailable)).Error
				})
				sizeMust(t, err, "changing size row state")
			},
		},
		{
			name:      "event kind",
			wantState: SizePending,
			mutate: func(t *testing.T, e *sizeEnv, eventID EventID, _ ItemID) {
				t.Helper()
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&eventRow{}).Where("id = ?", eventID).Update("event", string(EventApproved)).Error
				})
				sizeMust(t, err, "changing event kind")
			},
		},
		{
			name:      "event item",
			wantState: SizePending,
			mutate: func(t *testing.T, e *sizeEnv, eventID EventID, _ ItemID) {
				t.Helper()
				other := e.item(KindUnit, "other unit")
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&eventRow{}).Where("id = ?", eventID).Update("item_id", other).Error
				})
				sizeMust(t, err, "changing event item")
			},
		},
		{
			name:      "event project",
			wantState: SizePending,
			mutate: func(t *testing.T, e *sizeEnv, _ EventID, unit ItemID) {
				t.Helper()
				otherProject := e.f.external.addProject("other/lib")
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&itemRow{}).Where("id = ?", unit).Update("project_id", otherProject).Error
				})
				sizeMust(t, err, "changing event project")
			},
		},
		{
			name:      "event by",
			wantState: SizePending,
			mutate: func(t *testing.T, e *sizeEnv, eventID EventID, _ ItemID) {
				t.Helper()
				err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
					return tx.Model(&eventRow{}).Where("id = ?", eventID).Update("by", nil).Error
				})
				sizeMust(t, err, "changing event by")
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeEnv(t)
			unit := e.item(KindUnit, "unit")
			eventID := e.submitted(unit, sizeC1, sizeC2)
			entered := make(chan struct{})
			release := make(chan struct{})
			var enteredOnce sync.Once
			e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
				enteredOnce.Do(func() { close(entered) })
				select {
				case <-release:
					return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
				case <-ctx.Done():
					return external.Size{}, ctx.Err()
				}
			})
			done := make(chan error, 1)
			go func() { done <- e.runFillSizes(t.Context()) }()
			landingLoopWaitSignal(t, "blocked size calculation", entered)
			tc.mutate(t, e, eventID, unit)
			close(release)
			select {
			case err := <-done:
				sizeMust(t, err, "fillSizes")
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for fillSizes")
			}
			row := e.requireRow(eventID)
			if tc.wantState == SizePending {
				sizeAssertPending(t, row, eventID)
			} else {
				sizeAssertTerminalRow(t, row, tc.wantState)
			}
			if got := len(e.changeRows(ChangeEventSized)); got != 0 {
				t.Errorf("event-sized changes = %d, want 0", got)
			}
		})
	}
}

// TestSizeComputeTerminalRecheck checks a terminal write rechecks the row and event after a calculation or immediate decision becomes stale.
func TestSizeComputeTerminalRecheck(t *testing.T) {
	t.Parallel()

	t.Run("invalid argument after base correction", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		entered := make(chan struct{})
		release := make(chan struct{})
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
			close(entered)
			select {
			case <-release:
				return external.Size{}, apperr.New(apperr.InvalidArgument, "base %s does not exist", sizeC2)
			case <-ctx.Done():
				return external.Size{}, ctx.Err()
			}
		})
		done := make(chan error, 1)
		go func() { done <- e.runFillSizes(t.Context()) }()
		landingLoopWaitSignal(t, "blocked size calculation", entered)
		sizeCorrectEvent(t, e, map[string]any{
			"event": int64(eventID), "why": "base corrected while calculation blocked", "base": sizeC3,
		})
		if row := sizeLandingEventRow(t, e, eventID); row.Base != sizeC3 {
			t.Fatalf("event base after correction = %q, want %q", row.Base, sizeC3)
		}
		close(release)
		select {
		case err := <-done:
			sizeMust(t, err, "fillSizes")
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for fillSizes")
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := e.sizeOf(eventID); got != (Size{State: SizePending}) {
			t.Errorf("size after stale unavailable result = %+v, want state pending only", got)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after stale unavailable result = %d, want 0", got)
		}
	})

	t.Run("invalid argument after event deletion", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		entered := make(chan struct{})
		release := make(chan struct{})
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
			close(entered)
			select {
			case <-release:
				return external.Size{}, apperr.New(apperr.InvalidArgument, "base %s does not exist", sizeC2)
			case <-ctx.Done():
				return external.Size{}, ctx.Err()
			}
		})
		done := make(chan error, 1)
		go func() { done <- e.runFillSizes(t.Context()) }()
		landingLoopWaitSignal(t, "blocked size calculation", entered)
		e.delete("architect-a", eventID, "recorded by mistake")
		close(release)
		select {
		case err := <-done:
			sizeMust(t, err, "fillSizes")
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for fillSizes")
		}
		if rows := e.rows(eventID); len(rows) != 0 {
			t.Errorf("size rows after deletion during calculation = %+v, want none", rows)
		}
		if got := e.sizeOf(eventID); got != (Size{}) {
			t.Errorf("size after deletion during calculation = %+v, want zero", got)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after deletion = %d, want 0", got)
		}
	})

	t.Run("immediate terminal after base correction", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: sizeC1})
		jobs, err := e.f.svc.landing.loadSizeJobs(t.Context())
		sizeMust(t, err, "loading size jobs")
		var job sizeJob
		found := false
		for _, candidate := range jobs {
			if candidate.eventID == eventID {
				job, found = candidate, true
			}
		}
		if !found {
			t.Fatalf("size job for event %d not loaded, jobs = %+v", eventID, jobs)
		}
		state, immediate := immediateSizeState(job)
		if !immediate || state != SizeUnavailable {
			t.Fatalf("immediate terminal state = (%q, %t), want unavailable", state, immediate)
		}
		sizeCorrectEvent(t, e, map[string]any{
			"event": int64(eventID), "why": "adding base while terminal write pending", "base": sizeC2,
		})
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		wrote, err := e.f.svc.landing.recordTerminalSize(t.Context(), job, state)
		sizeMust(t, err, "recording terminal size")
		if wrote {
			t.Error("recordTerminalSize wrote after the base changed")
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after immediate terminal recheck = %d, want 0", got)
		}
	})

	t.Run("immediate terminal after event deletion", func(t *testing.T) {
		t.Parallel()
		e := newSizeLandingEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: sizeC1})
		jobs, err := e.f.svc.landing.loadSizeJobs(t.Context())
		sizeMust(t, err, "loading size jobs")
		var job sizeJob
		found := false
		for _, candidate := range jobs {
			if candidate.eventID == eventID {
				job, found = candidate, true
			}
		}
		if !found {
			t.Fatalf("size job for event %d not loaded, jobs = %+v", eventID, jobs)
		}
		state, immediate := immediateSizeState(job)
		if !immediate || state != SizeUnavailable {
			t.Fatalf("immediate terminal state = (%q, %t), want unavailable", state, immediate)
		}
		e.delete("architect-a", eventID, "recorded by mistake")
		wrote, err := e.f.svc.landing.recordTerminalSize(t.Context(), job, state)
		sizeMust(t, err, "recording terminal size")
		if wrote {
			t.Error("recordTerminalSize wrote after the event was deleted")
		}
		if rows := e.rows(eventID); len(rows) != 0 {
			t.Errorf("size rows after deletion during immediate terminal = %+v, want none", rows)
		}
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after immediate deletion = %d, want 0", got)
		}
	})
}

// TestSizeComputeCancel checks cancellation during or after an external call stops the run and leaves the row pending.
func TestSizeComputeCancel(t *testing.T) {
	t.Parallel()

	t.Run("cancel during external call", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		handler := &segLogHandler{}
		ctx, cancel := context.WithCancel(segCtx(t, handler))
		defer cancel()
		entered := make(chan struct{})
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
			close(entered)
			<-ctx.Done()
			return external.Size{}, ctx.Err()
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.landing.fillSizes(ctx) }()
		landingLoopWaitSignal(t, "size calculation to start", entered)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("fillSizes error = %v, want context canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for fillSizes to return")
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after cancel = %d, want 0", got)
		}
		if warns := handler.warns(); len(warns) != 0 {
			t.Errorf("warnings after cancel = %+v, want none", warns)
		}
	})

	t.Run("cancel after external call", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		handler := &segLogHandler{}
		ctx, cancel := context.WithCancel(segCtx(t, handler))
		defer cancel()
		e.setSizeCalculator(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
			cancel()
			return external.Size{Base: sizeC2, Commits: []string{sizeC1}, Rules: 1}, nil
		})
		err := e.f.svc.landing.fillSizes(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fillSizes error = %v, want context canceled", err)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if got := len(e.changeRows(ChangeEventSized)); got != 0 {
			t.Errorf("event-sized changes after cancel = %d, want 0", got)
		}
		if warns := handler.warns(); len(warns) != 0 {
			t.Errorf("warnings after cancel = %+v, want none", warns)
		}
	})

	t.Run("calculator returns cancellation", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		eventID := e.submitted(unit, sizeC1, sizeC2)
		handler := &segLogHandler{}
		e.setSizeCalculator(func(context.Context, external.ProjectID, string, string) (external.Size, error) {
			return external.Size{}, context.Canceled
		})
		err := e.f.svc.landing.fillSizes(segCtx(t, handler))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fillSizes error = %v, want context canceled", err)
		}
		sizeAssertPending(t, e.requireRow(eventID), eventID)
		if warns := handler.warns(); len(warns) != 0 {
			t.Errorf("warnings after cancellation = %+v, want none", warns)
		}
	})
}

// TestSizeComputeOutsideTransaction checks every size calculation runs with no transaction open on the pool.
func TestSizeComputeOutsideTransaction(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit1 := e.item(KindUnit, "first")
	unit2 := e.item(KindUnit, "second")
	ev1 := e.submitted(unit1, sizeC1, sizeC2)
	ev2 := e.submitted(unit2, sizeC3, sizeC2)
	var inUse []int64
	var outside []bool
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		pool, err := e.f.db.DB()
		if err != nil {
			t.Errorf("opening connection pool: %v", err)
		} else {
			inUse = append(inUse, int64(pool.Stats().InUse))
		}
		outside = append(outside, e.f.external.checkOutsideTransaction("ChangeSize"))
		return external.Size{Base: base, Commits: []string{tip}, Rules: 1}, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if len(inUse) != 2 {
		t.Fatalf("calculator calls = %d, want 2", len(inUse))
	}
	for i, value := range inUse {
		if value != 0 {
			t.Errorf("calculator call %d ran with %d connections in use, want 0", i+1, value)
		}
	}
	for i, ok := range outside {
		if !ok {
			t.Errorf("calculator call %d ran inside a write transaction", i+1)
		}
	}
	for _, ev := range []EventID{ev1, ev2} {
		if got := e.sizeOf(ev); got.State != SizeReady {
			t.Errorf("size state for event %d = %q, want ready", ev, got.State)
		}
	}
}

// TestSizeComputeDefaultCalculator checks the service calculator delegates to external.ChangeSize outside transactions.
func TestSizeComputeDefaultCalculator(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	eventID := e.submitted(unit, sizeC1, sizeC2)
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 2, Deleted: 1},
		Rules:   1,
	}
	var gotTip, gotBase string
	e.f.external.ChangeSizeFn = func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		gotTip, gotBase = tip, base
		return want, nil
	}
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if calls := e.f.external.callCount("ChangeSize"); calls != 1 {
		t.Errorf("ChangeSize calls = %d, want 1", calls)
	}
	if gotTip != sizeC1 || gotBase != sizeC2 {
		t.Errorf("ChangeSize args = (%q, %q), want (%q, %q)", gotTip, gotBase, sizeC1, sizeC2)
	}
	if got := e.sizeOf(eventID); got != sizeFromExternal(want, 0) {
		t.Errorf("size = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
}

// TestSizeComputeServiceLandedAfterBoardedDeleted checks a service landed event still computes from its boarded row after that event is deleted.
func TestSizeComputeServiceLandedAfterBoardedDeleted(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	boarded := e.event("", newEvent{Item: unit, Event: EventBoarded, Commit: sizeC1, Base: sizeC2, Branch: "segment/test"})
	landed := e.event("", newEvent{
		Item:   unit,
		Event:  EventLanded,
		Commit: sizeC3,
		Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded)}},
	})
	e.delete("architect-a", boarded, "recorded by mistake")
	want := external.Size{
		Base:    sizeC2,
		Commits: []string{sizeC1},
		Code:    external.Lines{Files: 1, Added: 4, Deleted: 1},
		Rules:   1,
	}
	var gotTip, gotBase string
	calls := 0
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		calls++
		gotTip, gotBase = tip, base
		return want, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if calls != 1 {
		t.Errorf("size calculator calls = %d, want 1", calls)
	}
	if gotTip != sizeC1 || gotBase != sizeC2 {
		t.Errorf("ChangeSize args = (%q, %q), want (%q, %q)", gotTip, gotBase, sizeC1, sizeC2)
	}
	if got := e.sizeOf(landed); got != sizeFromExternal(want, 0) {
		t.Errorf("size = %+v, want %+v", got, sizeFromExternal(want, 0))
	}
	if got := len(e.changeRows(ChangeEventSized)); got != 1 {
		t.Errorf("event-sized changes = %d, want 1", got)
	}
}
