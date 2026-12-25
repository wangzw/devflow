package ledger

import (
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func tfTimePtr(t time.Time) *time.Time { return &t }

func tfStringPtr(v string) *string { return &v }

func tfPendingIDs(t *testing.T, e *showEnv, f Filter) []PendingID {
	t.Helper()
	pendings, err := e.f.svc.Pendings(e.f.db, f)
	if err != nil {
		t.Fatalf("Pendings(%+v): %v", f, err)
	}
	out := make([]PendingID, len(pendings))
	for i, pending := range pendings {
		out[i] = pending.ID
	}
	return out
}

func tfDecisionIDs(t *testing.T, e *showEnv, f Filter) []DecisionID {
	t.Helper()
	decisions, err := e.f.svc.Decisions(e.f.db, f)
	if err != nil {
		t.Fatalf("Decisions(%+v): %v", f, err)
	}
	out := make([]DecisionID, len(decisions))
	for i, decision := range decisions {
		out[i] = decision.ID
	}
	return out
}

func tfMetricNames(t *testing.T, e *showEnv, f Filter) []string {
	t.Helper()
	metrics, err := e.f.svc.Metrics(e.f.db, f)
	if err != nil {
		t.Fatalf("Metrics(%+v): %v", f, err)
	}
	out := make([]string, len(metrics))
	for i, metric := range metrics {
		out[i] = metric.Name
	}
	return out
}

func tfWaitIDs(t *testing.T, e *showEnv, f WaitFilter) []WaitID {
	t.Helper()
	waits, err := e.f.svc.Waits(e.f.db, f)
	if err != nil {
		t.Fatalf("Waits(%+v): %v", f, err)
	}
	out := make([]WaitID, len(waits))
	for i, wait := range waits {
		out[i] = wait.ID
	}
	return out
}

func tfItemIDs(t *testing.T, e *showEnv, f Filter) []ItemID {
	t.Helper()
	items, err := e.f.svc.List(e.f.db, f)
	if err != nil {
		t.Fatalf("List(%+v): %v", f, err)
	}
	out := make([]ItemID, len(items))
	for i, item := range items {
		out[i] = item.ID
	}
	return out
}

// TestPendingsTimeRangeFilter checks pending interval overlap, exact endpoint
// inclusion, open intervals ending at now, and Since and Unresolved stacking.
func TestPendingsTimeRangeFilter(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	from := base
	to := base.Add(2 * time.Hour)
	by := e.engineer1

	seed := func(raised time.Time, resolved *time.Time, question string) PendingID {
		var id PendingID
		e.write(func(tx *gorm.DB) error {
			row := pendingRow{
				ProjectID: e.app, Kind: PendingDecision, Question: question, Context: "ctx",
				RaisedAt: raised, RaisedBy: &by, ResolvedAt: resolved,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			id = row.ID
			return nil
		})
		return id
	}

	_ = seed(base.Add(-2*time.Hour), tfTimePtr(base.Add(-time.Hour)), "ended before")
	crossed := seed(base.Add(-30*time.Minute), tfTimePtr(base.Add(30*time.Minute)), "crosses start")
	raisedOpen := seed(base.Add(time.Hour), nil, "raised in period open")
	beforeOpen := seed(base.Add(-time.Hour), nil, "raised before open")
	resolvedAtFrom := seed(base.Add(-20*time.Minute), tfTimePtr(from), "resolved at from")
	_ = seed(to, nil, "raised at to")
	_ = seed(base.Add(2*time.Hour+10*time.Minute), tfTimePtr(base.Add(3*time.Hour-10*time.Minute)), "raised after")
	_ = seed(base.Add(-time.Hour), tfTimePtr(base.Add(-30*time.Minute)), "resolved before")
	resolvedAfter := seed(base.Add(30*time.Minute), tfTimePtr(base.Add(3*time.Hour)), "resolved after to")

	e.f.clock.Advance(3 * time.Hour)
	got := tfPendingIDs(t, e, Filter{Project: e.app, From: from, To: to})
	want := []PendingID{crossed, raisedOpen, beforeOpen, resolvedAtFrom, resolvedAfter}
	if !slices.Equal(got, want) {
		t.Errorf("pendings in period = %v, want %v", got, want)
	}

	future := tfPendingIDs(t, e, Filter{Project: e.app, From: base.Add(4 * time.Hour), To: base.Add(5 * time.Hour)})
	if len(future) != 0 {
		t.Errorf("pendings in future period = %v, want none because open intervals end at now", future)
	}

	withSince := tfPendingIDs(t, e, Filter{
		Project: e.app, From: from, To: to, Since: base.Add(time.Hour),
	})
	if want := []PendingID{raisedOpen}; !slices.Equal(withSince, want) {
		t.Errorf("pendings with Since = %v, want %v", withSince, want)
	}

	unresolved := tfPendingIDs(t, e, Filter{
		Project: e.app, From: from, To: to, Unresolved: true,
	})
	if want := []PendingID{raisedOpen, beforeOpen}; !slices.Equal(unresolved, want) {
		t.Errorf("unresolved pendings in period = %v, want %v", unresolved, want)
	}
}

// TestDecisionsAndMetricsTimeRangeFilter checks decisions and metrics use
// [From, To) on write time and stack with Since and MetricName.
func TestDecisionsAndMetricsTimeRangeFilter(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	from := base
	to := base.Add(2 * time.Hour)
	by := e.engineer1

	decisionAt := []time.Time{
		base.Add(-time.Minute),
		from,
		base.Add(time.Hour),
		to,
		to.Add(time.Minute),
	}
	decisionQuestions := []string{"before", "at from", "middle", "at to", "after"}
	var decisionIDs []DecisionID
	for i, at := range decisionAt {
		var id DecisionID
		question := decisionQuestions[i]
		e.write(func(tx *gorm.DB) error {
			row := decisionRow{
				ProjectID: e.app, At: at, By: &by, Source: "user", Question: question, Choice: "yes",
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			id = row.ID
			return nil
		})
		decisionIDs = append(decisionIDs, id)
	}
	gotDecisions := tfDecisionIDs(t, e, Filter{Project: e.app, From: from, To: to})
	if want := []DecisionID{decisionIDs[1], decisionIDs[2]}; !slices.Equal(gotDecisions, want) {
		t.Errorf("decisions in period = %v, want %v", gotDecisions, want)
	}
	gotDecisions = tfDecisionIDs(t, e, Filter{
		Project: e.app, From: from, To: to, Since: base.Add(30 * time.Minute),
	})
	if want := []DecisionID{decisionIDs[2]}; !slices.Equal(gotDecisions, want) {
		t.Errorf("decisions with Since = %v, want %v", gotDecisions, want)
	}

	metricNames := []string{"m-before", "m-from", "m-mid", "m-to", "m-after"}
	for i, at := range decisionAt {
		name := metricNames[i]
		e.write(func(tx *gorm.DB) error {
			row := metricRow{ProjectID: e.app, Name: name, Value: float64(i + 1), At: at}
			return tx.Create(&row).Error
		})
	}
	gotMetrics := tfMetricNames(t, e, Filter{Project: e.app, From: from, To: to})
	if want := []string{"m-from", "m-mid"}; !slices.Equal(gotMetrics, want) {
		t.Errorf("metrics in period = %v, want %v", gotMetrics, want)
	}
	gotMetrics = tfMetricNames(t, e, Filter{
		Project: e.app, From: from, To: to, Since: base.Add(30 * time.Minute),
	})
	if want := []string{"m-mid"}; !slices.Equal(gotMetrics, want) {
		t.Errorf("metrics with Since = %v, want %v", gotMetrics, want)
	}
	gotMetrics = tfMetricNames(t, e, Filter{
		Project: e.app, From: from, To: to, MetricName: "m-from",
	})
	if want := []string{"m-from"}; !slices.Equal(gotMetrics, want) {
		t.Errorf("metrics with MetricName = %v, want %v", gotMetrics, want)
	}
}

func tfAddWait(t *testing.T, e *showEnv, row waitRow) WaitID {
	t.Helper()
	if row.ProjectID == 0 {
		row.ProjectID = e.app
	}
	if row.Kind == "" {
		row.Kind = WaitLoad
	}
	if row.StartedBy == 0 {
		row.StartedBy = e.engineer1
	}
	if row.Reason == "" {
		row.Reason = "wait"
	}
	var id WaitID
	e.write(func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		id = row.ID
		return nil
	})
	return id
}

// TestWaitsTimeRangeFilter checks wait overlap uses display times, handles
// service-ended and open intervals, endpoint boundaries, and stacks with Open.
func TestWaitsTimeRangeFilter(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	from := base.Add(time.Hour)
	to := base.Add(2 * time.Hour)

	w1 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(90 * time.Minute), StartOccurredAt: tfTimePtr(base.Add(30 * time.Minute)),
		EndedAt: tfTimePtr(base.Add(100 * time.Minute)), EndOccurredAt: tfTimePtr(base.Add(45 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	w2 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(-time.Hour), StartOccurredAt: tfTimePtr(base.Add(70 * time.Minute)),
		EndedAt: tfTimePtr(base.Add(-30 * time.Minute)), EndOccurredAt: tfTimePtr(base.Add(110 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	w3 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(4 * time.Hour), StartOccurredAt: tfTimePtr(base.Add(75 * time.Minute)),
		EndedAt: tfTimePtr(base.Add(4*time.Hour + 10*time.Minute)), EndOccurredAt: tfTimePtr(base.Add(105 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("other"),
	})
	w4 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(30 * time.Minute), StartOccurredAt: tfTimePtr(base.Add(45 * time.Minute)),
		EndedAt: tfTimePtr(base.Add(90 * time.Minute)), EndOccurredAt: tfTimePtr(base.Add(80 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	w5 := tfAddWait(t, e, waitRow{StartedAt: base.Add(90 * time.Minute)})
	w6 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(70 * time.Minute), EndedAt: tfTimePtr(base.Add(110 * time.Minute)),
		EndedHow: tfStringPtr("service"),
	})
	w7 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(30 * time.Minute), StartOccurredAt: tfTimePtr(base.Add(40 * time.Minute)),
		EndedAt: tfTimePtr(from), EndOccurredAt: tfTimePtr(from),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	w8 := tfAddWait(t, e, waitRow{StartedAt: to})
	w9 := tfAddWait(t, e, waitRow{
		StartedAt: base.Add(-2 * time.Hour), StartOccurredAt: tfTimePtr(base.Add(-2 * time.Hour)),
		EndedAt: tfTimePtr(base.Add(-30 * time.Minute)), EndOccurredAt: tfTimePtr(base.Add(80 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	_ = tfAddWait(t, e, waitRow{
		StartedAt: base.Add(-2 * time.Hour), EndedAt: tfTimePtr(base.Add(30 * time.Minute)),
		EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	_ = tfAddWait(t, e, waitRow{
		ProjectID: e.web, StartedAt: base.Add(80 * time.Minute),
		EndedAt: tfTimePtr(base.Add(100 * time.Minute)), EndedBy: &e.engineer1, EndedHow: tfStringPtr("self"),
	})
	_ = w1
	_ = w8

	e.f.clock.Advance(3 * time.Hour)
	got := tfWaitIDs(t, e, WaitFilter{Project: e.app, From: from, To: to})
	want := []WaitID{w2, w3, w4, w5, w6, w7, w9}
	if !slices.Equal(got, want) {
		t.Errorf("waits in period = %v, want %v", got, want)
	}

	future := tfWaitIDs(t, e, WaitFilter{Project: e.app, From: base.Add(4 * time.Hour), To: base.Add(5 * time.Hour)})
	if len(future) != 0 {
		t.Errorf("waits in future period = %v, want none because open intervals end at now", future)
	}

	open := true
	gotOpen := tfWaitIDs(t, e, WaitFilter{Project: e.app, From: from, To: to, Open: &open})
	if wantOpen := []WaitID{w5}; !slices.Equal(gotOpen, wantOpen) {
		t.Errorf("open waits in period = %v, want %v", gotOpen, wantOpen)
	}
	closed := false
	gotClosed := tfWaitIDs(t, e, WaitFilter{Project: e.app, From: from, To: to, Open: &closed})
	if wantClosed := []WaitID{w2, w3, w4, w6, w7, w9}; !slices.Equal(gotClosed, wantClosed) {
		t.Errorf("closed waits in period = %v, want %v", gotClosed, wantClosed)
	}
}

// TestFilterTimeRangeValidationAndEmpty checks one-sided ranges fail and
// reversed or equal ranges return empty non-nil results.
func TestFilterTimeRangeValidationAndEmpty(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	by := e.engineer1
	var pendingID PendingID
	e.write(func(tx *gorm.DB) error {
		row := pendingRow{
			ProjectID: e.app, Kind: PendingDecision, Question: "q", Context: "ctx",
			RaisedAt: base, RaisedBy: &by,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		pendingID = row.ID
		return nil
	})
	if pendingID == 0 {
		t.Fatal("seeded pending has zero ID")
	}
	e.write(func(tx *gorm.DB) error {
		row := decisionRow{ProjectID: e.app, At: base, By: &by, Source: "user", Question: "q", Choice: "yes"}
		return tx.Create(&row).Error
	})
	e.write(func(tx *gorm.DB) error {
		row := metricRow{ProjectID: e.app, Name: "m", Value: 1, At: base}
		return tx.Create(&row).Error
	})
	tfAddWait(t, e, waitRow{StartedAt: base})
	e.f.clock.Advance(2 * time.Hour)

	from := base.Add(time.Hour)
	to := from.Add(time.Hour)
	oneSidedFilters := []Filter{
		{Project: e.app, From: from},
		{Project: e.app, To: to},
	}
	for _, f := range oneSidedFilters {
		if _, err := e.f.svc.Pendings(e.f.db, f); err != nil {
			loadTestCheckCode(t, err, apperr.InvalidArgument)
		} else {
			t.Errorf("Pendings(%+v) succeeded, want invalid-argument", f)
		}
		if _, err := e.f.svc.Decisions(e.f.db, f); err != nil {
			loadTestCheckCode(t, err, apperr.InvalidArgument)
		} else {
			t.Errorf("Decisions(%+v) succeeded, want invalid-argument", f)
		}
		if _, err := e.f.svc.Metrics(e.f.db, f); err != nil {
			loadTestCheckCode(t, err, apperr.InvalidArgument)
		} else {
			t.Errorf("Metrics(%+v) succeeded, want invalid-argument", f)
		}
	}
	for _, f := range []WaitFilter{
		{Project: e.app, From: from},
		{Project: e.app, To: to},
	} {
		if _, err := e.f.svc.Waits(e.f.db, f); err != nil {
			loadTestCheckCode(t, err, apperr.InvalidArgument)
		} else {
			t.Errorf("Waits(%+v) succeeded, want invalid-argument", f)
		}
	}

	reversed := []struct {
		name string
		from time.Time
		to   time.Time
	}{
		{"equal", from, from},
		{"reversed", from, from.Add(-time.Hour)},
	}
	for _, rangeCase := range reversed {
		f := Filter{Project: e.app, From: rangeCase.from, To: rangeCase.to}
		pendings, err := e.f.svc.Pendings(e.f.db, f)
		if err != nil || pendings == nil || len(pendings) != 0 {
			t.Errorf("%s Pendings = %#v, err %v; want non-nil empty", rangeCase.name, pendings, err)
		}
		decisions, err := e.f.svc.Decisions(e.f.db, f)
		if err != nil || decisions == nil || len(decisions) != 0 {
			t.Errorf("%s Decisions = %#v, err %v; want non-nil empty", rangeCase.name, decisions, err)
		}
		metrics, err := e.f.svc.Metrics(e.f.db, f)
		if err != nil || metrics == nil || len(metrics) != 0 {
			t.Errorf("%s Metrics = %#v, err %v; want non-nil empty", rangeCase.name, metrics, err)
		}
		waits, err := e.f.svc.Waits(e.f.db, WaitFilter{Project: e.app, From: rangeCase.from, To: rangeCase.to})
		if err != nil || waits == nil || len(waits) != 0 {
			t.Errorf("%s Waits = %#v, err %v; want non-nil empty", rangeCase.name, waits, err)
		}
	}
}

// TestListEndedUntilAndEndedSince checks ended-time filters use the latest
// ending, include EndedSince, exclude EndedUntil, and accept either alone.
func TestListEndedUntilAndEndedSince(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	early := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "early"})
	atB1 := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "at B1"})
	between := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "between"})
	atB2 := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "at B2"})
	afterB2 := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "after B2"})
	open := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "open"})
	reopenedOpen := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "reopened open"})
	reopenEnded := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "reopen ended"})
	for _, item := range []ItemID{early, atB1, between, atB2, afterB2, open, reopenedOpen, reopenEnded} {
		e.event("engineer-1", newEvent{Item: item, Event: EventCreated})
	}

	t10 := betweenAdvance(e, 10*time.Minute)
	e.event("engineer-1", newEvent{Item: early, Event: EventCompleted})
	e.event("engineer-1", newEvent{Item: reopenedOpen, Event: EventWithdrawn})
	e.event("engineer-1", newEvent{Item: reopenEnded, Event: EventWithdrawn})

	t12 := betweenAdvance(e, 2*time.Minute)
	e.event("engineer-1", newEvent{Item: reopenedOpen, Event: EventReopened})
	e.event("engineer-1", newEvent{Item: reopenEnded, Event: EventReopened})

	b1 := betweenAdvance(e, 8*time.Minute)
	if !b1.Equal(base.Add(20 * time.Minute)) {
		t.Fatalf("B1 = %v, want %v", b1, base.Add(20*time.Minute))
	}
	e.event("engineer-1", newEvent{Item: atB1, Event: EventCompleted})

	betweenAdvance(e, 5*time.Minute)
	e.event("engineer-1", newEvent{Item: between, Event: EventCompleted})
	e.event("engineer-1", newEvent{Item: reopenEnded, Event: EventCompleted})

	b2 := betweenAdvance(e, 5*time.Minute)
	if !b2.Equal(base.Add(30 * time.Minute)) {
		t.Fatalf("B2 = %v, want %v", b2, base.Add(30*time.Minute))
	}
	e.event("engineer-1", newEvent{Item: atB2, Event: EventCompleted})

	betweenAdvance(e, 5*time.Minute)
	e.event("engineer-1", newEvent{Item: afterB2, Event: EventCompleted})
	_ = t10
	_ = t12

	ended := true
	cases := []struct {
		name string
		f    Filter
		want []ItemID
	}{
		{
			"EndedSince inclusive",
			Filter{Project: e.app, EndedSince: b1},
			[]ItemID{atB1, between, atB2, afterB2, reopenEnded},
		},
		{
			"EndedUntil exclusive",
			Filter{Project: e.app, EndedUntil: b2},
			[]ItemID{early, atB1, between, reopenEnded},
		},
		{
			"both bounds",
			Filter{Project: e.app, EndedSince: b1, EndedUntil: b2},
			[]ItemID{atB1, between, reopenEnded},
		},
		{
			"EndedUntil uses latest ending",
			Filter{Project: e.app, EndedUntil: base.Add(22 * time.Minute)},
			[]ItemID{early, atB1},
		},
		{
			"EndedSince uses latest ending",
			Filter{Project: e.app, EndedSince: base.Add(22 * time.Minute)},
			[]ItemID{between, atB2, afterB2, reopenEnded},
		},
		{
			"Ended true with EndedSince",
			Filter{Project: e.app, Ended: &ended, EndedSince: b1},
			[]ItemID{atB1, between, atB2, afterB2, reopenEnded},
		},
		{
			"Ended true with EndedUntil",
			Filter{Project: e.app, Ended: &ended, EndedUntil: b2},
			[]ItemID{early, atB1, between, reopenEnded},
		},
	}
	for _, tc := range cases {
		if got := tfItemIDs(t, e, tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("%s: IDs = %v, want %v", tc.name, got, tc.want)
		}
	}
}
