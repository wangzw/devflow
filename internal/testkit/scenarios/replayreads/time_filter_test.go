package replayreads

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// TestWaitAndPendingTimeFilterFixedCase covers design-testing.md fixed case 225.
func TestWaitAndPendingTimeFilterFixedCase(t *testing.T) {
	h := startLedgerHarness(t)
	const project = "replayreads/timerange"
	h.Register(project)
	architect := h.Session(project, "architect-range")
	engineer := h.Session(project, "engineer-range")
	h.Settle()
	pid := projectID(t, h, project)

	base := h.Clock().Now()
	preStart := base.Add(10 * time.Minute)
	beforeEnd := base.Add(20 * time.Minute)
	from := base.Add(time.Hour)
	to := base.Add(2 * time.Hour)
	inside := base.Add(90 * time.Minute)
	backfillStart := base.Add(80 * time.Minute)
	backfillEnd := base.Add(100 * time.Minute)
	recordedAfter := base.Add(3 * time.Hour)
	now := base.Add(4 * time.Hour)
	laterFrom := base.Add(150 * time.Minute)
	laterTo := base.Add(210 * time.Minute)

	unitBefore := createUnit(t, architect, project, "Wait ended before period")
	unitCross := createUnit(t, architect, project, "Wait crossing period start")
	unitOpen := createUnit(t, architect, project, "Wait open in period")
	unitBackfill := createUnit(t, architect, project, "Wait backfilled in period")

	advanceTo(t, h, preStart)
	waitBefore := startWait(t, engineer, unitBefore, nil, "wait ended before period")
	waitCross := startWait(t, engineer, unitCross, nil, "wait crossing period start")
	pendingBefore := raisePending(t, architect, project, "pending ended before period")
	pendingCross := raisePending(t, architect, project, "pending crossing period start")

	advanceTo(t, h, beforeEnd)
	endWait(t, engineer, waitBefore, nil)
	resolvePending(t, architect, pendingBefore, "resolved before period")

	advanceTo(t, h, inside)
	endWait(t, engineer, waitCross, nil)
	resolvePending(t, architect, pendingCross, "resolved inside period")
	waitOpen := startWait(t, engineer, unitOpen, nil, "wait open in period")
	pendingOpen := raisePending(t, architect, project, "pending open in period")

	advanceTo(t, h, recordedAfter)
	waitBackfill := startWait(t, engineer, unitBackfill, &backfillStart, "wait backfilled inside period")
	endWait(t, engineer, waitBackfill, &backfillEnd)

	advanceTo(t, h, now)
	h.Settle()

	waits := mustWaits(t, h, ledger.WaitFilter{Project: pid, From: from, To: to})
	requireSameWaitIDs(t, waits, []ledger.WaitID{waitCross, waitOpen, waitBackfill},
		"Waits in ["+formatTime(from)+", "+formatTime(to)+")")

	if w, ok := findWait(waits, waitCross); !ok {
		t.Errorf("crossing wait %d missing from %s", waitCross, formatWaits(waits))
	} else if !waitStartDisplay(w).Equal(preStart) || !waitEndDisplay(w).Equal(inside) {
		t.Errorf("crossing wait = %s; want display start %s before period start and display end %s inside period",
			formatWaits([]ledger.Wait{w}), formatTime(preStart), formatTime(inside))
	}
	if w, ok := findWait(waits, waitOpen); !ok {
		t.Errorf("open wait %d missing from %s", waitOpen, formatWaits(waits))
	} else if !waitStartDisplay(w).Equal(inside) || !w.EndedAt.IsZero() {
		t.Errorf("open wait = %s; want display start %s inside period and open end counted to now %s",
			formatWaits([]ledger.Wait{w}), formatTime(inside), formatTime(now))
	}
	if w, ok := findWait(waits, waitBackfill); !ok {
		t.Errorf("backfilled wait %d missing from %s", waitBackfill, formatWaits(waits))
	} else if !waitStartDisplay(w).Equal(backfillStart) || !waitEndDisplay(w).Equal(backfillEnd) ||
		!w.StartedAt.Equal(recordedAfter) || !w.EndedAt.Equal(recordedAfter) || !w.StartedAt.After(to) {
		t.Errorf("backfilled wait = %s; want display [%s, %s] inside period and recorded [%s, %s] after period end %s",
			formatWaits([]ledger.Wait{w}), formatTime(backfillStart), formatTime(backfillEnd),
			formatTime(recordedAfter), formatTime(recordedAfter), formatTime(to))
	}

	pendings := mustPendings(t, h, ledger.Filter{Project: pid, From: from, To: to})
	requireSamePendingIDs(t, pendings, []ledger.PendingID{pendingCross, pendingOpen},
		"Pendings in ["+formatTime(from)+", "+formatTime(to)+")")

	if p, ok := findPending(pendings, pendingCross); !ok {
		t.Errorf("crossing pending %d missing from %s", pendingCross, formatPendings(pendings))
	} else if !p.RaisedAt.Equal(preStart) || !p.ResolvedAt.Equal(inside) {
		t.Errorf("crossing pending = %s; want raised_at %s before period start and resolved_at %s inside period",
			formatPendings([]ledger.Pending{p}), formatTime(preStart), formatTime(inside))
	}
	if p, ok := findPending(pendings, pendingOpen); !ok {
		t.Errorf("open pending %d missing from %s", pendingOpen, formatPendings(pendings))
	} else if !p.RaisedAt.Equal(inside) || !p.ResolvedAt.IsZero() {
		t.Errorf("open pending = %s; want raised_at %s inside period and unresolved end counted to now %s",
			formatPendings([]ledger.Pending{p}), formatTime(inside), formatTime(now))
	}

	laterWaits := mustWaits(t, h, ledger.WaitFilter{Project: pid, From: laterFrom, To: laterTo})
	requireSameWaitIDs(t, laterWaits, []ledger.WaitID{waitOpen},
		"Waits in later window ["+formatTime(laterFrom)+", "+formatTime(laterTo)+") with now "+formatTime(now))

	laterPendings := mustPendings(t, h, ledger.Filter{Project: pid, From: laterFrom, To: laterTo})
	requireSamePendingIDs(t, laterPendings, []ledger.PendingID{pendingOpen},
		"Pendings in later window ["+formatTime(laterFrom)+", "+formatTime(laterTo)+") with now "+formatTime(now))
}

// TestWaitAndPendingClosedBoundaries checks that an interval ending at From is
// included, one starting at From is included, and one starting at To is not.
func TestWaitAndPendingClosedBoundaries(t *testing.T) {
	h := startLedgerHarness(t)
	const project = "replayreads/boundaries"
	h.Register(project)
	architect := h.Session(project, "architect-boundary")
	engineer := h.Session(project, "engineer-boundary")
	h.Settle()
	pid := projectID(t, h, project)

	base := h.Clock().Now()
	beforeRaise := base.Add(30 * time.Minute)
	from := base.Add(time.Hour)
	to := base.Add(2 * time.Hour)
	now := base.Add(3 * time.Hour)

	unitEndAtFrom := createUnit(t, architect, project, "Wait ending at period start")
	unitStartAtFrom := createUnit(t, architect, project, "Wait starting at period start")
	unitStartAtTo := createUnit(t, architect, project, "Wait starting at period end")

	advanceTo(t, h, beforeRaise)
	waitEndAtFrom := startWait(t, engineer, unitEndAtFrom, nil, "wait ending at period start")
	pendingEndAtFrom := raisePending(t, architect, project, "pending ending at period start")

	advanceTo(t, h, from)
	endWait(t, engineer, waitEndAtFrom, nil)
	resolvePending(t, architect, pendingEndAtFrom, "resolved at period start")
	waitStartAtFrom := startWait(t, engineer, unitStartAtFrom, nil, "wait starting at period start")
	pendingStartAtFrom := raisePending(t, architect, project, "pending starting at period start")

	advanceTo(t, h, to)
	waitStartAtTo := startWait(t, engineer, unitStartAtTo, nil, "wait starting at period end")
	pendingStartAtTo := raisePending(t, architect, project, "pending starting at period end")

	advanceTo(t, h, now)
	h.Settle()

	waits := mustWaits(t, h, ledger.WaitFilter{Project: pid, From: from, To: to})
	requireSameWaitIDs(t, waits, []ledger.WaitID{waitEndAtFrom, waitStartAtFrom},
		"Waits on boundaries ["+formatTime(from)+", "+formatTime(to)+")")
	if w, ok := findWait(waits, waitEndAtFrom); !ok {
		t.Errorf("wait ending at From %d missing from %s", waitEndAtFrom, formatWaits(waits))
	} else if !waitEndDisplay(w).Equal(from) {
		t.Errorf("wait ending at From = %s; want display end %s", formatWaits([]ledger.Wait{w}), formatTime(from))
	}
	if w, ok := findWait(waits, waitStartAtFrom); !ok {
		t.Errorf("wait starting at From %d missing from %s", waitStartAtFrom, formatWaits(waits))
	} else if !waitStartDisplay(w).Equal(from) || !w.EndedAt.IsZero() {
		t.Errorf("wait starting at From = %s; want display start %s and open end counted to now %s",
			formatWaits([]ledger.Wait{w}), formatTime(from), formatTime(now))
	}
	if w, ok := findWait(waits, waitStartAtTo); ok {
		t.Errorf("wait starting at To = %s; want excluded because period is half-open at To", formatWaits([]ledger.Wait{w}))
	}

	pendings := mustPendings(t, h, ledger.Filter{Project: pid, From: from, To: to})
	requireSamePendingIDs(t, pendings, []ledger.PendingID{pendingEndAtFrom, pendingStartAtFrom},
		"Pendings on boundaries ["+formatTime(from)+", "+formatTime(to)+")")
	if p, ok := findPending(pendings, pendingEndAtFrom); !ok {
		t.Errorf("pending ending at From %d missing from %s", pendingEndAtFrom, formatPendings(pendings))
	} else if !p.ResolvedAt.Equal(from) {
		t.Errorf("pending ending at From = %s; want resolved_at %s", formatPendings([]ledger.Pending{p}), formatTime(from))
	}
	if p, ok := findPending(pendings, pendingStartAtFrom); !ok {
		t.Errorf("pending starting at From %d missing from %s", pendingStartAtFrom, formatPendings(pendings))
	} else if !p.RaisedAt.Equal(from) || !p.ResolvedAt.IsZero() {
		t.Errorf("pending starting at From = %s; want raised_at %s and open end counted to now %s",
			formatPendings([]ledger.Pending{p}), formatTime(from), formatTime(now))
	}
	if p, ok := findPending(pendings, pendingStartAtTo); ok {
		t.Errorf("pending starting at To = %s; want excluded because period is half-open at To", formatPendings([]ledger.Pending{p}))
	}
}
