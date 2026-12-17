package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	wantPlanWorkItems    = "plan-work-items"
	wantPlanLongestChain = "plan-longest-chain"
	wantPlanFirstBatch   = "plan-first-batch"
)

type planSizeEnv struct {
	*recEnv
}

func newPlanSizeEnv(t *testing.T) *planSizeEnv {
	t.Helper()
	return &planSizeEnv{recEnv: newRecEnv(t)}
}

func (e *planSizeEnv) unit(title string) ItemID {
	e.t.Helper()
	return e.item(KindUnit, 0, title, 0)
}

func (e *planSizeEnv) workItem(unit ItemID, title string) ItemID {
	e.t.Helper()
	return e.item(KindWorkItem, unit, title, 0)
}

func (e *planSizeEnv) dependency(waiter, on ItemID, until Event, blocks Step) {
	e.t.Helper()
	row := dependencyRow{ItemID: waiter, DependsOn: on, Until: until, Blocks: blocks, Reason: "plan test"}
	recMust(e.t, e.f.db.Create(&row).Error, "creating dependency")
}

func (e *planSizeEnv) startDependency(waiter, on ItemID, until Event) {
	e.t.Helper()
	e.dependency(waiter, on, until, StepStart)
}

func (e *planSizeEnv) recordedEvent(as string, in ledgerRecordInput) EventID {
	e.t.Helper()
	out := recDecode(e.t, e.record(as, in))
	if len(out.Records) != 1 {
		e.t.Fatalf("record returned %d records, want 1", len(out.Records))
	}
	return EventID(out.Records[0].EventID)
}

func (e *planSizeEnv) dispatch(unit ItemID, assignee string) EventID {
	e.t.Helper()
	e.session(assignee)
	return e.recordedEvent("architect-a", ledgerRecordInput{
		Items:    []string{fmt.Sprint(unit)},
		Event:    EventDispatched,
		Assignee: assignee,
	})
}

func (e *planSizeEnv) replan(unit ItemID, note string) EventID {
	e.t.Helper()
	return e.recordedEvent("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)},
		Event: EventReplanned,
		Note:  note,
	})
}

func (e *planSizeEnv) withdraw(item ItemID, note string) EventID {
	e.t.Helper()
	return e.recordedEvent("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(item)},
		Event: EventWithdrawn,
		Note:  note,
	})
}

func planSizeRows(t *testing.T, e *planSizeEnv, event EventID) []metricRow {
	t.Helper()
	var rows []metricRow
	recMust(t, e.f.db.Where("event_id = ? AND name IN ?", int64(event), []string{
		wantPlanWorkItems, wantPlanLongestChain, wantPlanFirstBatch,
	}).Order("name ASC").Find(&rows).Error, "loading plan metrics")
	return rows
}

type planSizeWant struct {
	workItems    int
	longestChain int
	firstBatch   int
}

func planSizeRequire(t *testing.T, e *planSizeEnv, event EventID, unit ItemID, want planSizeWant) {
	t.Helper()
	rows := planSizeRows(t, e, event)
	if len(rows) != 3 {
		t.Fatalf("event %d has %d plan metrics, want 3: %+v", event, len(rows), rows)
	}
	var events []eventRow
	recMust(t, e.f.db.Where("id = ?", int64(event)).Limit(1).Find(&events).Error, "loading event")
	if len(events) != 1 {
		t.Fatalf("event %d has %d rows, want 1", event, len(events))
	}
	wantValues := map[string]int{
		wantPlanWorkItems:    want.workItems,
		wantPlanLongestChain: want.longestChain,
		wantPlanFirstBatch:   want.firstBatch,
	}
	seen := make(map[string]bool, len(wantValues))
	for _, row := range rows {
		value, ok := wantValues[row.Name]
		if !ok {
			t.Errorf("unexpected plan metric %q on event %d", row.Name, event)
			continue
		}
		seen[row.Name] = true
		if row.Value != float64(value) {
			t.Errorf("event %d metric %s = %v, want %d", event, row.Name, row.Value, value)
		}
		if row.ProjectID != e.project {
			t.Errorf("event %d metric %s project = %d, want %d", event, row.Name, row.ProjectID, e.project)
		}
		if row.ItemID == nil || *row.ItemID != unit {
			t.Errorf("event %d metric %s item = %v, want %d", event, row.Name, row.ItemID, unit)
		}
		if row.EventID == nil || *row.EventID != event {
			t.Errorf("event %d metric %s event ID = %v, want %d", event, row.Name, row.EventID, event)
		}
		if !row.At.Equal(events[0].At.UTC()) {
			t.Errorf("event %d metric %s at = %v, want event time %v", event, row.Name, row.At, events[0].At.UTC())
		}
	}
	for name := range wantValues {
		if !seen[name] {
			t.Errorf("event %d is missing plan metric %s", event, name)
		}
	}
}

func planSizeRequireNone(t *testing.T, e *planSizeEnv, event EventID) {
	t.Helper()
	if rows := planSizeRows(t, e, event); len(rows) != 0 {
		t.Fatalf("event %d still has plan metrics: %+v", event, rows)
	}
}

func (e *planSizeEnv) recordAttempt(as string, in ledgerRecordInput) (EventID, error) {
	e.t.Helper()
	res := e.f.call(e.t, as, "record", in)
	if res.Status != http.StatusOK || res.Code != "" {
		return 0, fmt.Errorf("record %s status = %d code = %q body = %s", in.Event, res.Status, res.Code, res.Body)
	}
	var out ledgerRecordOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return 0, fmt.Errorf("decoding record response %s: %w", res.Body, err)
	}
	if len(out.Records) != 1 {
		return 0, fmt.Errorf("record returned %d records, want 1", len(out.Records))
	}
	return EventID(out.Records[0].EventID), nil
}

func planSizeDurations(t *testing.T, e *planSizeEnv, unit ItemID) []metricRow {
	t.Helper()
	var out []metricRow
	for _, row := range e.metrics(unit) {
		if strings.Contains(row.Name, "..") {
			out = append(out, row)
		}
	}
	return out
}

// TestPlanSizeDispatchAcceptance checks REQ-ledger-060: four work items with
// two depending in sequence on the first give 4 work items, chain 3, batch 2.
func TestPlanSizeDispatchAcceptance(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	first := e.workItem(unit, "first")
	second := e.workItem(unit, "second")
	third := e.workItem(unit, "third")
	e.workItem(unit, "fourth")
	e.startDependency(second, first, EventStarted)
	e.startDependency(third, second, EventStarted)

	baseline := e.lastSeq()
	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 4, longestChain: 3, firstBatch: 2})

	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangeEvent ||
		changes[0].Ref == nil || *changes[0].Ref != int64(event) {
		t.Errorf("changes after dispatch = %+v, want one event change for event %d", changes, event)
	}
	var got []Metric
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = e.f.svc.Metrics(tx, Filter{Item: unit})
		return queryErr
	})
	recMust(t, err, "loading metrics through the service")
	values := map[string]float64{}
	for _, metric := range got {
		switch metric.Name {
		case wantPlanWorkItems, wantPlanLongestChain, wantPlanFirstBatch:
			values[metric.Name] = metric.Value
			if metric.Event != event || !metric.At.Equal(e.f.clock.Now()) {
				t.Errorf("service metric %s = {event:%d at:%v}, want event %d at %v",
					metric.Name, metric.Event, metric.At, event, e.f.clock.Now())
			}
		}
	}
	want := map[string]float64{wantPlanWorkItems: 4, wantPlanLongestChain: 3, wantPlanFirstBatch: 2}
	for name, value := range want {
		if gotValue, ok := values[name]; !ok || gotValue != value {
			t.Errorf("service metrics plan values = %v, want %s = %v", values, name, value)
		}
	}
}

// TestPlanSizeLargeChainLinear checks a long chain under a unit with many events is counted proportionally to items, dependencies and events.
func TestPlanSizeLargeChainLinear(t *testing.T) {
	t.Parallel()
	const workItemCount = 12000
	const unitEventCount = 12000
	const budget = 2 * time.Second
	const unitID ItemID = 1

	b := book{Items: make(map[ItemID]bookItem, workItemCount+1)}
	unit := bookItem{ID: unitID, Kind: KindUnit, Events: make([]bookEvent, unitEventCount)}
	for i := range unit.Events {
		unit.Events[i] = bookEvent{ID: EventID(i + 1), Event: EventReplanned, At: time.Unix(int64(i), 0).UTC()}
	}
	b.Items[unitID] = unit
	ids := make([]ItemID, 0, workItemCount)
	for i := 0; i < workItemCount; i++ {
		id := ItemID(i + 2)
		b.Items[id] = bookItem{ID: id, Parent: unitID, Kind: KindWorkItem}
		ids = append(ids, id)
		if i > 0 {
			b.Deps = append(b.Deps, bookDep{Waiter: id, On: id - 1, Until: EventStarted, Blocks: StepStart})
		}
	}

	start := time.Now()
	counts := planSizeFromBook(b, ids)
	elapsed := time.Since(start)
	want := planSizeCounts{workItems: workItemCount, longestChain: workItemCount, firstBatch: 1}
	if counts != want {
		t.Fatalf("large chain counts = %+v, want %+v", counts, want)
	}
	if elapsed > budget {
		t.Fatalf("large chain plan size took %v, want at most %v", elapsed, budget)
	}
}

// TestPlanSizeNoWorkItems checks a unit without work items records three zero plan metrics.
func TestPlanSizeNoWorkItems(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("empty unit")
	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 0, longestChain: 0, firstBatch: 0})
}

// TestPlanSizeWithdrawnWorkItems checks withdrawn work items are excluded from counts and break dependency chains.
func TestPlanSizeWithdrawnWorkItems(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	c := e.workItem(unit, "c")
	d := e.workItem(unit, "d")
	e.startDependency(b, a, EventStarted)
	e.startDependency(c, b, EventStarted)
	e.startDependency(d, c, EventCompleted)
	e.withdraw(b, "dropped from plan")

	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 3, longestChain: 2, firstBatch: 2})
}

// TestPlanSizeExternalDependenciesIgnored checks dependencies on other units, tasks, work items and projects are ignored.
func TestPlanSizeExternalDependenciesIgnored(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")

	otherUnit := e.item(KindUnit, 0, "other unit", 0)
	otherWorkItem := e.item(KindWorkItem, otherUnit, "outside work item", 0)
	task := e.item(KindTask, 0, "task", 0)
	otherProject := e.addProject("other/lib")
	otherProjectUnit := e.itemIn(otherProject, KindUnit, 0, "other project unit", 0)
	otherProjectWork := e.itemIn(otherProject, KindWorkItem, otherProjectUnit, "other project work", 0)

	e.startDependency(b, a, EventStarted)
	e.startDependency(a, otherWorkItem, EventCompleted)
	e.startDependency(a, otherUnit, EventCompleted)
	e.startDependency(b, task, EventCompleted)
	e.startDependency(b, otherProjectWork, EventStarted)

	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
}

// TestPlanSizeUntilBothCount checks start dependencies waiting for started and completed join the same chain.
func TestPlanSizeUntilBothCount(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	c := e.workItem(unit, "c")
	e.startDependency(b, a, EventStarted)
	e.startDependency(c, b, EventCompleted)

	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 3, longestChain: 3, firstBatch: 1})
}

// TestPlanSizeReDispatchKeepsOldEvent checks duplicate dispatches add no metrics and later dispatches leave the old snapshot unchanged.
func TestPlanSizeReDispatchKeepsOldEvent(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	e.workItem(unit, "a")
	b := e.workItem(unit, "b")

	first := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, first, unit, planSizeWant{workItems: 2, longestChain: 1, firstBatch: 2})

	e.session("engineer-a")
	dup := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-a",
	}))
	if !dup.Records[0].Duplicate || EventID(dup.Records[0].EventID) != first {
		t.Fatalf("duplicate dispatch = %+v, want duplicate of event %d", dup.Records[0], first)
	}
	planSizeRequire(t, e, first, unit, planSizeWant{workItems: 2, longestChain: 1, firstBatch: 2})

	c := e.workItem(unit, "c")
	e.startDependency(c, b, EventStarted)
	second := e.dispatch(unit, "engineer-b")
	planSizeRequire(t, e, second, unit, planSizeWant{workItems: 3, longestChain: 2, firstBatch: 2})
	planSizeRequire(t, e, first, unit, planSizeWant{workItems: 2, longestChain: 1, firstBatch: 2})
}

// TestPlanSizeReplannedWritesSnapshot checks a replanned event records the new plan while the dispatched snapshot stays unchanged.
func TestPlanSizeReplannedWritesSnapshot(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	e.startDependency(b, a, EventStarted)

	dispatched := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, dispatched, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})

	c := e.workItem(unit, "c")
	e.startDependency(c, a, EventStarted)
	replanned := e.replan(unit, "split work into three items")
	planSizeRequire(t, e, replanned, unit, planSizeWant{workItems: 3, longestChain: 2, firstBatch: 1})
	planSizeRequire(t, e, dispatched, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
}

// TestPlanSizeLaterChangesKeepOldEvent checks work item additions, dependency changes, withdrawals and updates leave the old plan snapshot unchanged.
func TestPlanSizeLaterChangesKeepOldEvent(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	otherUnit := e.unit("other unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	e.startDependency(b, a, EventStarted)

	event := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})

	c := e.workItem(unit, "c")
	e.startDependency(c, b, EventStarted)
	e.withdraw(a, "dropped after dispatch")
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})

	res := e.f.call(t, "architect-a", "update", map[string]any{
		"item":   fmt.Sprint(b),
		"title":  "renamed after dispatch",
		"parent": fmt.Sprint(otherUnit),
	})
	if res.Status != http.StatusOK {
		t.Fatalf("update work item status = %d code %q body %s", res.Status, res.Code, res.Body)
	}
	planSizeRequire(t, e, event, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
}

// TestPlanSizeBackfilledDispatch checks a backfilled dispatch records its plan at backfill time.
func TestPlanSizeBackfilledDispatch(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	e.session("engineer-a")
	started := e.recordedEvent("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x",
	})
	b := e.workItem(unit, "b")
	e.startDependency(b, a, EventStarted)

	e.f.clock.Advance(time.Minute)
	backfillAt := e.f.clock.Now()
	backfilled := e.recordedEvent("architect-a", ledgerRecordInput{
		Items:    []string{fmt.Sprint(unit)},
		Event:    EventDispatched,
		Assignee: "engineer-a",
		Before:   recBefore(started),
	})
	var rows []eventRow
	recMust(t, e.f.db.Where("id = ?", int64(backfilled)).Limit(1).Find(&rows).Error, "loading backfilled event")
	if len(rows) != 1 || !rows[0].Backfilled || !rows[0].At.UTC().Equal(backfillAt.UTC()) {
		t.Fatalf("backfilled dispatch row = %+v, want backfilled at %v", rows, backfillAt.UTC())
	}
	planSizeRequire(t, e, backfilled, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
}

// TestPlanSizeDeleteDispatchRemovesMetrics checks deleting a dispatch removes its plan metrics and leaves other events intact.
func TestPlanSizeDeleteDispatchRemovesMetrics(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	e.workItem(unit, "a")
	e.workItem(unit, "b")

	first := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, first, unit, planSizeWant{workItems: 2, longestChain: 1, firstBatch: 2})
	e.workItem(unit, "c")
	second := e.dispatch(unit, "engineer-b")
	planSizeRequire(t, e, second, unit, planSizeWant{workItems: 3, longestChain: 1, firstBatch: 3})

	res := e.f.call(t, "architect-a", "delete", map[string]any{
		"event": int64(first), "reason": "dispatch recorded by mistake",
	})
	if res.Status != http.StatusOK {
		t.Fatalf("delete dispatch status = %d code %q body %s", res.Status, res.Code, res.Body)
	}
	planSizeRequireNone(t, e, first)
	planSizeRequire(t, e, second, unit, planSizeWant{workItems: 3, longestChain: 1, firstBatch: 3})
}

// TestPlanSizeReservedMetricNamesRejected checks recording and correcting plan metric names directly is rejected without writes.
func TestPlanSizeReservedMetricNamesRejected(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	e.session("engineer-a")
	e.workItem(unit, "w")

	for _, name := range []string{wantPlanWorkItems, wantPlanLongestChain, wantPlanFirstBatch} {
		before := dbtest.Dump(t, e.f.db)
		detail := recRequireError(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-a",
			Metrics: []ledgerRecordMetric{recMetric(name, 1)},
		}), apperr.InvalidArgument)
		if !strings.Contains(detail, name) {
			t.Errorf("record %s detail = %q, want metric name", name, detail)
		}
		recRequireUnchanged(t, e.recEnv, before)

		before = dbtest.Dump(t, e.f.db)
		detail = recRequireError(t, e.record("architect-a", ledgerRecordInput{
			Items:   []string{fmt.Sprint(unit)},
			Event:   EventReplanned,
			Note:    "plan",
			Metrics: []ledgerRecordMetric{recMetric(name, 1)},
		}), apperr.InvalidArgument)
		if !strings.Contains(detail, name) {
			t.Errorf("replanned record %s detail = %q, want metric name", name, detail)
		}
		recRequireUnchanged(t, e.recEnv, before)
	}

	event := e.dispatch(unit, "engineer-a")
	for _, name := range []string{wantPlanWorkItems, wantPlanLongestChain, wantPlanFirstBatch} {
		for _, value := range []any{1, nil} {
			before := dbtest.Dump(t, e.f.db)
			res := e.f.call(t, "architect-a", "correct", map[string]any{
				"event": int64(event),
				"why":   "try to correct service metric",
				"metrics": []map[string]any{
					{"name": name, "value": value},
				},
			})
			detail := recRequireError(t, res, apperr.InvalidArgument)
			if !strings.Contains(detail, name) {
				t.Errorf("correct %s value %v detail = %q, want metric name", name, value, detail)
			}
			recRequireUnchanged(t, e.recEnv, before)
		}
	}
}

// TestPlanSizeDispatchFailEachWrite checks every failed write while recording a dispatch rolls back its event, duration, plan metrics and change.
func TestPlanSizeDispatchFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	e.startDependency(b, a, EventStarted)
	e.session("engineer-a")
	e.f.clock.Advance(2 * time.Minute)
	eventsBefore := len(e.events(unit))
	changesBefore := e.lastSeq()

	var eventID EventID
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		id, err := e.recordAttempt("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-a",
		})
		if err != nil {
			return err
		}
		eventID = id
		return nil
	})

	events := e.events(unit)
	if len(events) != eventsBefore+1 {
		t.Fatalf("events after dispatch FailEachWrite = %d, want %d", len(events), eventsBefore+1)
	}
	if last := events[len(events)-1]; last.ID != eventID || last.Event != EventDispatched {
		t.Fatalf("last event = %+v, want dispatched event %d", last, eventID)
	}
	planSizeRequire(t, e, eventID, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
	metrics := e.metrics(unit)
	if len(metrics) != 4 {
		t.Fatalf("metrics after dispatch FailEachWrite = %+v, want one duration and three plan metrics", metrics)
	}
	durations := planSizeDurations(t, e, unit)
	if len(durations) != 1 || durations[0].Name != "created..dispatched" || durations[0].Value != 120 {
		t.Errorf("durations after dispatch FailEachWrite = %+v, want one created..dispatched of 120", durations)
	}
	changes := e.changes(changesBefore)
	if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref == nil || *changes[0].Ref != int64(eventID) {
		t.Errorf("changes after dispatch FailEachWrite = %+v, want one event change for event %d", changes, eventID)
	}
}

// TestPlanSizeReplannedFailEachWrite checks every failed write while recording a replanned event rolls back its event, plan metrics and change while keeping earlier durations intact.
func TestPlanSizeReplannedFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newPlanSizeEnv(t)
	unit := e.unit("unit")
	a := e.workItem(unit, "a")
	b := e.workItem(unit, "b")
	e.startDependency(b, a, EventStarted)
	dispatched := e.dispatch(unit, "engineer-a")
	planSizeRequire(t, e, dispatched, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
	c := e.workItem(unit, "c")
	e.startDependency(c, b, EventStarted)
	e.f.clock.Advance(time.Minute)
	eventsBefore := len(e.events(unit))
	metricsBefore := e.metrics(unit)
	durationsBefore := planSizeDurations(t, e, unit)
	changesBefore := e.lastSeq()

	var eventID EventID
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		id, err := e.recordAttempt("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "split work",
		})
		if err != nil {
			return err
		}
		eventID = id
		return nil
	})

	events := e.events(unit)
	if len(events) != eventsBefore+1 {
		t.Fatalf("events after replanned FailEachWrite = %d, want %d", len(events), eventsBefore+1)
	}
	if last := events[len(events)-1]; last.ID != eventID || last.Event != EventReplanned {
		t.Fatalf("last event = %+v, want replanned event %d", last, eventID)
	}
	planSizeRequire(t, e, dispatched, unit, planSizeWant{workItems: 2, longestChain: 2, firstBatch: 1})
	planSizeRequire(t, e, eventID, unit, planSizeWant{workItems: 3, longestChain: 3, firstBatch: 1})
	metricsAfter := e.metrics(unit)
	if len(metricsAfter) != len(metricsBefore)+3 {
		t.Fatalf("metrics after replanned FailEachWrite = %d, want %d", len(metricsAfter), len(metricsBefore)+3)
	}
	durationsAfter := planSizeDurations(t, e, unit)
	if len(durationsAfter) != len(durationsBefore) {
		t.Fatalf("durations after replanned FailEachWrite = %+v, want unchanged %+v", durationsAfter, durationsBefore)
	}
	for i := range durationsAfter {
		if durationsAfter[i].Name != durationsBefore[i].Name || durationsAfter[i].Value != durationsBefore[i].Value ||
			!durationsAfter[i].At.Equal(durationsBefore[i].At) {
			t.Errorf("duration %d after replanned FailEachWrite = %+v, want %+v", i, durationsAfter[i], durationsBefore[i])
		}
	}
	changes := e.changes(changesBefore)
	if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref == nil || *changes[0].Ref != int64(eventID) {
		t.Errorf("changes after replanned FailEachWrite = %+v, want one event change for event %d", changes, eventID)
	}
}
