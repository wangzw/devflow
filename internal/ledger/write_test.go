package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type wtEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func wtNewEnv(t *testing.T) *wtEnv {
	t.Helper()
	f := newFixture(t)
	return &wtEnv{t: t, f: f, project: f.external.addProject("example/app")}
}

func (e *wtEnv) item(kind Kind, parent ItemID, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: e.project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("ledger test: creating item: %v", err)
	}
	return row.ID
}

func (e *wtEnv) dep(waiter, on ItemID, until Event, blocks Step) {
	e.t.Helper()
	row := dependencyRow{ItemID: waiter, DependsOn: on, Until: until, Blocks: blocks, Reason: "test"}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("ledger test: creating dependency: %v", err)
	}
}

func (e *wtEnv) session(name string) session.SessionID {
	return e.f.sessions.add(name, e.project)
}

func (e *wtEnv) event(as string, ev newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, as, ev)
}

func (e *wtEnv) itemOf(id ItemID) itemRow {
	e.t.Helper()
	var rows []itemRow
	if err := e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		e.t.Fatalf("ledger test: loading item: %v", err)
	}
	if len(rows) != 1 {
		e.t.Fatalf("ledger test: item %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func (e *wtEnv) eventsOf(id ItemID) []eventRow {
	e.t.Helper()
	var rows []eventRow
	if err := e.f.db.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("ledger test: loading events: %v", err)
	}
	return rows
}

func (e *wtEnv) metricsOf(id ItemID) []metricRow {
	e.t.Helper()
	var rows []metricRow
	if err := e.f.db.Where("item_id = ?", id).Order("at ASC, name ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("ledger test: loading metrics: %v", err)
	}
	return rows
}

func (e *wtEnv) changes(after int64, limit int) []Change {
	e.t.Helper()
	var out []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, after, limit)
		return err
	})
	if err != nil {
		e.t.Fatalf("ledger test: loading changes: %v", err)
	}
	return out
}

func (e *wtEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		e.t.Fatalf("ledger test: loading last sequence: %v", err)
	}
	return seq
}

func wtCode(t *testing.T, err error, want apperr.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %q", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("error = %v, want code %q", err, want)
	}
}

func wtCheckConditions(t *testing.T, row eventRow, start, board, children *bool) {
	t.Helper()
	check := func(name string, got, want *bool) {
		t.Helper()
		if (got == nil) != (want == nil) {
			t.Fatalf("event %d %s condition = %v, want %v", row.ID, name, got, want)
		}
		if got != nil && *got != *want {
			t.Fatalf("event %d %s condition = %v, want %v", row.ID, name, *got, *want)
		}
	}
	check("start_met", row.StartMet, start)
	check("board_met", row.BoardMet, board)
	check("children_ended", row.ChildrenEnded, children)
}

func wtBool(v bool) *bool { return &v }

// TestWriteCreatedEventRequirement010 checks recording created writes the event and change with caller and time.
func TestWriteCreatedEventRequirement010(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	architect := e.session("architect-a")
	item := e.item(KindUnit, 0, "unit")
	ctx := withSession(t.Context(), "architect-a")
	at := e.f.clock.Now()
	var eventID EventID
	err := e.f.svc.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		var err error
		eventID, err = w.addEvent(newEvent{Item: item, Event: EventCreated})
		return err
	})
	if err != nil {
		t.Fatalf("write created event: %v", err)
	}

	rows := e.eventsOf(item)
	if len(rows) != 1 {
		t.Fatalf("event count = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ID != eventID || row.Event != EventCreated || row.Position != 1 || row.Backfilled {
		t.Fatalf("created event = %+v, want id %d, created, position 1, not backfilled", row, eventID)
	}
	if row.By == nil || *row.By != architect {
		t.Fatalf("created event by = %v, want %d", row.By, architect)
	}
	if !row.At.Equal(at) {
		t.Fatalf("created event at = %v, want %v", row.At, at)
	}
	wtCheckConditions(t, row, nil, nil, nil)

	changes := e.changes(0, 0)
	if len(changes) != 1 {
		t.Fatalf("change count = %d, want 1", len(changes))
	}
	change := changes[0]
	if change.Kind != ChangeEvent || change.Item != item || change.Ref != int64(eventID) {
		t.Fatalf("change = %+v, want event for item %d ref %d", change, item, eventID)
	}
	if change.Project != e.project || change.By != architect || !change.At.Equal(at) {
		t.Fatalf("change scope = %+v, want project %d by %d at %v", change, e.project, architect, at)
	}
	var data EventData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding change data: %v", err)
	}
	if data.Event != EventCreated || data.Backfilled {
		t.Fatalf("change data = %+v, want created and not backfilled", data)
	}
}

// TestWriteRequireFailures checks session requirements fail writes without leaving rows or changes.
func TestWriteRequireFailures(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	item := e.item(KindUnit, 0, "unit")

	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		return w.require(t.Context())
	})
	wtCode(t, err, apperr.NoSessionKey)

	ctx := withSession(t.Context(), "unregistered")
	err = e.f.svc.write(ctx, e.f.clock.Now(), func(w *writer) error {
		if reqErr := w.require(ctx); reqErr != nil {
			return reqErr
		}
		_, addErr := w.addEvent(newEvent{Item: item, Event: EventCreated})
		return addErr
	})
	wtCode(t, err, apperr.NotRegistered)

	if rows := e.eventsOf(item); len(rows) != 0 {
		t.Fatalf("events after failed require = %d, want 0", len(rows))
	}
	if changes := e.changes(0, 0); len(changes) != 0 {
		t.Fatalf("changes after failed require = %d, want 0", len(changes))
	}
}

// TestWriteOrderAndBackfill checks positions for normal and backfilled events.
func TestWriteOrderAndBackfill(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	engineer := e.session("engineer-1")
	item := e.item(KindUnit, 0, "unit")

	created := e.event("", newEvent{Item: item, Event: EventCreated})
	dispatched := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer})
	submitted := e.event("", newEvent{Item: item, Event: EventSubmitted, Commit: "abcdef1"})
	approved := e.event("", newEvent{Item: item, Event: EventApproved, Commit: "abcdef1"})
	returned := e.event("", newEvent{Item: item, Event: EventReturned, Note: "fix", Before: approved})
	replanned := e.event("", newEvent{Item: item, Event: EventReplanned, Note: "again", Before: approved})
	completed := e.event("", newEvent{Item: item, Event: EventCompleted})

	rows := e.eventsOf(item)
	want := []struct {
		id         EventID
		event      Event
		position   int
		backfilled bool
	}{
		{created, EventCreated, 1, false},
		{dispatched, EventDispatched, 2, false},
		{submitted, EventSubmitted, 3, false},
		{returned, EventReturned, 4, true},
		{replanned, EventReplanned, 5, true},
		{approved, EventApproved, 6, false},
		{completed, EventCompleted, 7, false},
	}
	if len(rows) != len(want) {
		t.Fatalf("event count = %d, want %d", len(rows), len(want))
	}
	for i, w := range want {
		row := rows[i]
		if row.ID != w.id || row.Event != w.event || row.Position != w.position || row.Backfilled != w.backfilled {
			t.Errorf("event %d = {id:%d event:%s position:%d backfilled:%t}, want %+v", i, row.ID, row.Event, row.Position, row.Backfilled, w)
		}
	}
}

// TestWriteBackfillCopies checks backfilled dispatch and start do not overwrite newer item copies.
func TestWriteBackfillCopies(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	engineer0 := e.session("engineer-0")
	engineer1 := e.session("engineer-1")
	engineer2 := e.session("engineer-2")
	item := e.item(KindUnit, 0, "unit")

	e.event("", newEvent{Item: item, Event: EventCreated})
	firstDispatch := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer1})
	e.event("", newEvent{Item: item, Event: EventStarted, Branch: "branch-1"})
	lastDispatch := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer2})
	e.event("", newEvent{Item: item, Event: EventStarted, Branch: "branch-2"})

	row := e.itemOf(item)
	if row.Assignee == nil || *row.Assignee != engineer2 || row.Branch != "branch-2" {
		t.Fatalf("item copies = {assignee:%v branch:%q}, want engineer2 and branch-2", row.Assignee, row.Branch)
	}

	oldDispatch := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer0, Before: firstDispatch})
	oldStart := e.event("", newEvent{Item: item, Event: EventStarted, Branch: "branch-0", Before: firstDispatch})

	row = e.itemOf(item)
	if row.Assignee == nil || *row.Assignee != engineer2 || row.Branch != "branch-2" {
		t.Fatalf("item copies after backfill = {assignee:%v branch:%q}, want engineer2 and branch-2", row.Assignee, row.Branch)
	}
	rows := e.eventsOf(item)
	positions := make(map[EventID]int, len(rows))
	backfilled := make(map[EventID]bool, len(rows))
	for _, r := range rows {
		positions[r.ID] = r.Position
		backfilled[r.ID] = r.Backfilled
	}
	if !backfilled[oldDispatch] || !backfilled[oldStart] {
		t.Fatalf("backfilled flags = {dispatch:%t start:%t}, want both true", backfilled[oldDispatch], backfilled[oldStart])
	}
	if positions[oldDispatch] >= positions[lastDispatch] || positions[oldStart] >= positions[lastDispatch] {
		t.Fatalf("backfilled positions = {dispatch:%d start:%d last:%d}, want both before the later dispatch", positions[oldDispatch], positions[oldStart], positions[lastDispatch])
	}
}

// TestWriteBeforeValidation checks invalid before references are rejected without adding events.
func TestWriteBeforeValidation(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	a := e.item(KindUnit, 0, "a")
	b := e.item(KindUnit, 0, "b")

	createdA := e.event("", newEvent{Item: a, Event: EventCreated})
	e.event("", newEvent{Item: b, Event: EventCreated})
	eventB := e.event("", newEvent{Item: b, Event: EventReplanned, Note: "b"})
	deleted := e.event("", newEvent{Item: a, Event: EventSubmitted, Commit: "abcdef1"})
	if err := e.f.db.Model(&eventRow{}).Where("id = ?", deleted).
		Updates(map[string]any{"deleted_at": e.f.clock.Now(), "delete_reason": "wrong"}).Error; err != nil {
		t.Fatalf("marking event deleted: %v", err)
	}
	before := len(e.eventsOf(a))

	cases := []struct {
		name string
		ev   newEvent
		code apperr.Code
	}{
		{name: "missing event", ev: newEvent{Item: a, Event: EventReturned, Before: 99999}, code: apperr.NotFound},
		{name: "other item event", ev: newEvent{Item: a, Event: EventReturned, Before: eventB}, code: apperr.NotFound},
		{name: "deleted event", ev: newEvent{Item: a, Event: EventReturned, Before: deleted}, code: apperr.NotFound},
		{name: "created event", ev: newEvent{Item: a, Event: EventReturned, Before: createdA}, code: apperr.InvalidArgument},
		{name: "missing item", ev: newEvent{Item: 99999, Event: EventCreated}, code: apperr.NotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
				_, err := w.addEvent(tc.ev)
				return err
			})
			wtCode(t, err, tc.code)
		})
	}
	if after := len(e.eventsOf(a)); after != before {
		t.Fatalf("events of item a = %d after failures, want %d", after, before)
	}
}

// TestWriteConditions checks start_met, board_met, and children_ended on recorded events.
func TestWriteConditions(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)

	plain := e.item(KindUnit, 0, "plain")
	created := e.event("", newEvent{Item: plain, Event: EventCreated})
	dispatched := e.event("", newEvent{Item: plain, Event: EventDispatched})
	started := e.event("", newEvent{Item: plain, Event: EventStarted, Branch: "feature/x"})
	submitted := e.event("", newEvent{Item: plain, Event: EventSubmitted, Commit: "abcdef1"})
	approved := e.event("", newEvent{Item: plain, Event: EventApproved, Commit: "abcdef1"})
	boarded := e.event("", newEvent{Item: plain, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "seg"})
	unitCompleted := e.event("", newEvent{Item: plain, Event: EventCompleted})
	_ = approved

	rows := e.eventsOf(plain)
	byID := make(map[EventID]eventRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	wtCheckConditions(t, byID[created], nil, nil, nil)
	wtCheckConditions(t, byID[dispatched], nil, nil, nil)
	wtCheckConditions(t, byID[started], wtBool(true), nil, nil)
	wtCheckConditions(t, byID[submitted], nil, nil, nil)
	wtCheckConditions(t, byID[approved], nil, nil, nil)
	wtCheckConditions(t, byID[boarded], nil, wtBool(true), nil)
	wtCheckConditions(t, byID[unitCompleted], nil, nil, nil)

	closedTask := e.item(KindTask, 0, "closed task")
	closedChild := e.item(KindUnit, closedTask, "closed child")
	e.event("", newEvent{Item: closedTask, Event: EventCreated})
	e.event("", newEvent{Item: closedChild, Event: EventCreated})
	e.event("", newEvent{Item: closedChild, Event: EventCompleted})
	closedDone := e.event("", newEvent{Item: closedTask, Event: EventCompleted})
	for _, row := range e.eventsOf(closedTask) {
		if row.ID == closedDone {
			wtCheckConditions(t, row, nil, nil, wtBool(true))
		} else {
			wtCheckConditions(t, row, nil, nil, nil)
		}
	}

	openTask := e.item(KindTask, 0, "open task")
	openChild := e.item(KindUnit, openTask, "open child")
	e.event("", newEvent{Item: openTask, Event: EventCreated})
	e.event("", newEvent{Item: openChild, Event: EventCreated})
	openDone := e.event("", newEvent{Item: openTask, Event: EventCompleted})
	for _, row := range e.eventsOf(openTask) {
		if row.ID == openDone {
			wtCheckConditions(t, row, nil, nil, wtBool(false))
		} else {
			wtCheckConditions(t, row, nil, nil, nil)
		}
	}

	target := e.item(KindUnit, 0, "target")
	w1 := e.item(KindUnit, 0, "waiter before")
	w2 := e.item(KindUnit, 0, "waiter after")
	e.dep(w1, target, EventStarted, StepStart)
	e.dep(w2, target, EventStarted, StepStart)
	for _, id := range []ItemID{target, w1, w2} {
		e.event("", newEvent{Item: id, Event: EventCreated})
	}
	w1Start := e.event("", newEvent{Item: w1, Event: EventStarted, Branch: "w1"})
	e.event("", newEvent{Item: target, Event: EventStarted, Branch: "t"})
	w2Start := e.event("", newEvent{Item: w2, Event: EventStarted, Branch: "w2"})
	for _, row := range e.eventsOf(w1) {
		if row.ID == w1Start {
			wtCheckConditions(t, row, wtBool(false), nil, nil)
		}
	}
	for _, row := range e.eventsOf(w2) {
		if row.ID == w2Start {
			wtCheckConditions(t, row, wtBool(true), nil, nil)
		}
	}

	btarget := e.item(KindUnit, 0, "board target")
	b1 := e.item(KindUnit, 0, "board before")
	b2 := e.item(KindUnit, 0, "board after")
	e.dep(b1, btarget, EventApproved, StepBoard)
	e.dep(b2, btarget, EventApproved, StepBoard)
	for _, id := range []ItemID{btarget, b1, b2} {
		e.event("", newEvent{Item: id, Event: EventCreated})
	}
	b1Board := e.event("", newEvent{Item: b1, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "b1"})
	e.event("", newEvent{Item: btarget, Event: EventApproved, Commit: "abcdef1"})
	b2Board := e.event("", newEvent{Item: b2, Event: EventBoarded, Commit: "abcdef2", Base: "1234567", Branch: "b2"})
	for _, row := range e.eventsOf(b1) {
		if row.ID == b1Board {
			wtCheckConditions(t, row, nil, wtBool(false), nil)
		}
	}
	for _, row := range e.eventsOf(b2) {
		if row.ID == b2Board {
			wtCheckConditions(t, row, nil, wtBool(true), nil)
		}
	}

	bf := e.item(KindUnit, 0, "backfilled unit")
	e.event("", newEvent{Item: bf, Event: EventCreated})
	bfDispatched := e.event("", newEvent{Item: bf, Event: EventDispatched})
	bfStarted := e.event("", newEvent{Item: bf, Event: EventStarted, Branch: "old", Before: bfDispatched})
	bfBoarded := e.event("", newEvent{Item: bf, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "old", Before: bfDispatched})
	for _, row := range e.eventsOf(bf) {
		if row.ID == bfStarted || row.ID == bfBoarded {
			if !row.Backfilled {
				t.Fatalf("event %d is not backfilled", row.ID)
			}
			wtCheckConditions(t, row, nil, nil, nil)
		}
	}

	bfTask := e.item(KindTask, 0, "backfilled task")
	e.event("", newEvent{Item: bfTask, Event: EventCreated})
	bfTaskDone := e.event("", newEvent{Item: bfTask, Event: EventCompleted})
	bfTaskBack := e.event("", newEvent{Item: bfTask, Event: EventCompleted, Before: bfTaskDone})
	for _, row := range e.eventsOf(bfTask) {
		if row.ID == bfTaskBack {
			if !row.Backfilled {
				t.Fatalf("backfilled task completion is not backfilled")
			}
			wtCheckConditions(t, row, nil, nil, nil)
		}
	}
}

// TestWriteDurations checks durations, reversed times, backfilled events, and plan metrics on dispatched events.
func TestWriteDurations(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	engineer1 := e.session("engineer-1")
	engineer2 := e.session("engineer-2")
	item := e.item(KindUnit, 0, "unit")
	base := e.f.clock.Now()

	e.event("", newEvent{Item: item, Event: EventCreated})
	e.f.clock.Advance(2 * time.Minute)
	dispatched1 := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer1})
	e.f.clock.Advance(3 * time.Minute)
	e.event("", newEvent{Item: item, Event: EventStarted, Branch: "feature/x"})
	e.f.clock.Advance(2 * time.Minute)
	dispatched2 := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer2})
	e.f.clock.Advance(3 * time.Minute)
	submitted := e.event("", newEvent{Item: item, Event: EventSubmitted, Commit: "abcdef1"})

	var metrics []metricRow
	planRows := make(map[EventID][]metricRow, 2)
	for _, m := range e.metricsOf(item) {
		if strings.Contains(m.Name, "..") {
			metrics = append(metrics, m)
			continue
		}
		if m.EventID == nil || (m.Name != wantPlanWorkItems && m.Name != wantPlanLongestChain && m.Name != wantPlanFirstBatch) {
			t.Errorf("unexpected metric row = %+v", m)
			continue
		}
		planRows[EventID(*m.EventID)] = append(planRows[EventID(*m.EventID)], m)
	}
	want := []struct {
		name  string
		value float64
		at    time.Time
	}{
		{"created..dispatched", 120, base.Add(2 * time.Minute)},
		{"dispatched..started", 180, base.Add(5 * time.Minute)},
		{"started..submitted", 300, base.Add(10 * time.Minute)},
	}
	if len(metrics) != len(want) {
		t.Fatalf("metric count = %d, want %d: %+v", len(metrics), len(want), metrics)
	}
	for i, m := range metrics {
		w := want[i]
		if m.Name != w.name || m.Value != w.value || !m.At.Equal(w.at) {
			t.Errorf("metric %d = {name:%q value:%v at:%v}, want %+v", i, m.Name, m.Value, m.At, w)
		}
		if m.EventID != nil || m.ItemID == nil || *m.ItemID != item || m.ProjectID != e.project {
			t.Errorf("metric %d link = {project:%d item:%v event:%v}, want project %d item %d and no event", i, m.ProjectID, m.ItemID, m.EventID, e.project, item)
		}
	}

	wantPlans := map[EventID]time.Time{
		dispatched1: base.Add(2 * time.Minute),
		dispatched2: base.Add(7 * time.Minute),
	}
	if len(planRows) != len(wantPlans) {
		t.Fatalf("plan metric events = %v, want %v", planRows, wantPlans)
	}
	for event, at := range wantPlans {
		rows := planRows[event]
		if len(rows) != 3 {
			t.Fatalf("plan metrics for event %d = %+v, want three rows", event, rows)
		}
		names := make(map[string]bool, 3)
		for _, row := range rows {
			if row.ProjectID != e.project || row.ItemID == nil || *row.ItemID != item {
				t.Errorf("plan metric %+v = {project:%d item:%v}, want project %d item %d", row, row.ProjectID, row.ItemID, e.project, item)
			}
			if row.Value != 0 {
				t.Errorf("plan metric %s on event %d = %v, want 0", row.Name, event, row.Value)
			}
			if !row.At.Equal(at) {
				t.Errorf("plan metric %s on event %d at = %v, want %v", row.Name, event, row.At, at)
			}
			if names[row.Name] {
				t.Errorf("duplicate plan metric %s on event %d", row.Name, event)
			}
			names[row.Name] = true
		}
		for _, name := range []string{wantPlanWorkItems, wantPlanLongestChain, wantPlanFirstBatch} {
			if !names[name] {
				t.Errorf("event %d is missing plan metric %s: %+v", event, name, rows)
			}
		}
	}

	early := base.Add(2 * time.Minute)
	err := e.f.svc.write(t.Context(), early, func(w *writer) error {
		_, err := w.addEvent(newEvent{Item: item, Event: EventReturned, Note: "redo"})
		return err
	})
	if err != nil {
		t.Fatalf("write event at earlier time: %v", err)
	}
	foundZero := false
	for _, m := range e.metricsOf(item) {
		if m.Name == "submitted..returned" {
			foundZero = true
			if m.Value != 0 || !m.At.Equal(early) {
				t.Fatalf("earlier event duration = {value:%v at:%v}, want 0 at %v", m.Value, m.At, early)
			}
		}
	}
	if !foundZero {
		t.Fatal("metric submitted..returned not written")
	}

	beforeBackfill := len(e.metricsOf(item))
	e.event("", newEvent{Item: item, Event: EventApproved, Commit: "abcdef1", Before: submitted})
	if after := len(e.metricsOf(item)); after != beforeBackfill {
		t.Fatalf("metrics after backfill = %d, want %d", after, beforeBackfill)
	}
}

// TestWriteChangesOrder checks events, dependency changes, and children-ended append in order.
func TestWriteChangesOrder(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	task := e.item(KindTask, 0, "task")
	u := e.item(KindUnit, task, "u")
	v := e.item(KindUnit, task, "v")
	w := e.item(KindUnit, 0, "w")
	x := e.item(KindUnit, 0, "x")
	for _, id := range []ItemID{task, u, v, w, x} {
		e.event("", newEvent{Item: id, Event: EventCreated})
	}
	e.event("", newEvent{Item: u, Event: EventCompleted})
	e.dep(w, v, EventCompleted, StepStart)
	base := e.lastSeq()

	var xEvent, vEvent EventID
	at := e.f.clock.Now()
	err := e.f.svc.write(t.Context(), at, func(wr *writer) error {
		var err error
		xEvent, err = wr.addEvent(newEvent{Item: x, Event: EventReplanned, Note: "plan"})
		if err != nil {
			return err
		}
		vEvent, err = wr.addEvent(newEvent{Item: v, Event: EventCompleted})
		return err
	})
	if err != nil {
		t.Fatalf("batch write: %v", err)
	}

	changes := e.changes(base, 0)
	if len(changes) != 4 {
		t.Fatalf("change count = %d, want 4: %+v", len(changes), changes)
	}
	for i := 1; i < len(changes); i++ {
		if changes[i].Seq <= changes[i-1].Seq {
			t.Fatalf("change sequences are not ascending: %+v", changes)
		}
	}
	wantEvents := []struct {
		item  ItemID
		ref   int64
		event Event
	}{
		{x, int64(xEvent), EventReplanned},
		{v, int64(vEvent), EventCompleted},
	}
	for i, want := range wantEvents {
		c := changes[i]
		if c.Kind != ChangeEvent || c.Item != want.item || c.Ref != want.ref {
			t.Fatalf("change %d = %+v, want event on item %d ref %d", i, c, want.item, want.ref)
		}
		var data EventData
		if err := json.Unmarshal(c.Data, &data); err != nil {
			t.Fatalf("decoding change %d data: %v", i, err)
		}
		if data.Event != want.event || data.Backfilled {
			t.Fatalf("change %d data = %+v, want event %s", i, data, want.event)
		}
	}

	dep := changes[2]
	if dep.Kind != ChangeDependencyMet || dep.Item != w || dep.Ref != 0 || dep.Project != e.project {
		t.Fatalf("dependency change = %+v, want dependency-met for item %d", dep, w)
	}
	var depData DependencyData
	if err := json.Unmarshal(dep.Data, &depData); err != nil {
		t.Fatalf("decoding dependency change data: %v", err)
	}
	if depData.Step != StepStart || depData.CausedByItem != v || depData.CausedByEvent != EventCompleted || depData.Deleted {
		t.Fatalf("dependency change data = %+v, want start caused by item %d event completed", depData, v)
	}

	child := changes[3]
	if child.Kind != ChangeChildrenEnded || child.Item != task || child.Ref != 0 || len(child.Data) != 0 {
		t.Fatalf("children-ended change = %+v, want task %d with empty data", child, task)
	}
	for _, c := range changes {
		if c.By != 0 || !c.At.Equal(at) {
			t.Fatalf("change scope = %+v, want service at %v", c, at)
		}
	}
}

// TestWriteTaskAndUnitsEndTogether checks ending a task and its units together skips children-ended.
func TestWriteTaskAndUnitsEndTogether(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	task := e.item(KindTask, 0, "task")
	u1 := e.item(KindUnit, task, "u1")
	u2 := e.item(KindUnit, task, "u2")
	for _, id := range []ItemID{task, u1, u2} {
		e.event("", newEvent{Item: id, Event: EventCreated})
	}
	base := e.lastSeq()

	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		for _, id := range []ItemID{task, u1, u2} {
			if _, err := w.addEvent(newEvent{Item: id, Event: EventWithdrawn, Note: "stop"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("withdrawing task and units: %v", err)
	}

	changes := e.changes(base, 0)
	if len(changes) != 3 {
		t.Fatalf("change count = %d, want 3: %+v", len(changes), changes)
	}
	wantItems := []ItemID{task, u1, u2}
	for i, c := range changes {
		if c.Kind != ChangeEvent || c.Item != wantItems[i] {
			t.Fatalf("change %d = %+v, want event for item %d", i, c, wantItems[i])
		}
	}
}

// TestWriteRollbackAndNoWake checks failed or no-change writes leave the ledger and subscribers untouched.
func TestWriteRollbackAndNoWake(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	item := e.item(KindUnit, 0, "unit")
	e.event("", newEvent{Item: item, Event: EventCreated})
	ch := e.f.svc.Subscribe()
	dump := dbtest.Dump(t, e.f.db)
	seq := e.lastSeq()

	boom := errors.New("boom")
	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		if _, err := w.addEvent(newEvent{Item: item, Event: EventSubmitted, Commit: "abcdef1"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("write error = %v, want %v", err, boom)
	}
	if got := dbtest.Dump(t, e.f.db); got != dump {
		t.Fatalf("database changed after failed write:\nbefore:\n%s\nafter:\n%s", dump, got)
	}
	if got := e.lastSeq(); got != seq {
		t.Fatalf("last sequence = %d after failed write, want %d", got, seq)
	}
	select {
	case <-ch:
		t.Fatal("subscriber woken after failed write")
	default:
	}

	err = e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		return w.touch(item)
	})
	if err != nil {
		t.Fatalf("write with no changes: %v", err)
	}
	if got := dbtest.Dump(t, e.f.db); got != dump {
		t.Fatalf("database changed after write with no changes:\nbefore:\n%s\nafter:\n%s", dump, got)
	}
	select {
	case <-ch:
		t.Fatal("subscriber woken after write with no changes")
	default:
	}
}

// prepareWriteWait raises the busy timeout on workers pooled connections so
// concurrent writers are not timed out by CPU load from other parallel tests.
func prepareWriteWait(t *testing.T, db *gorm.DB, workers int) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("opening connection pool: %v", err)
	}
	pool.SetMaxOpenConns(workers)
	pool.SetMaxIdleConns(workers)
	ctx := t.Context()
	conns := make([]*sql.Conn, 0, workers)
	defer func() {
		for _, conn := range conns {
			if err := conn.Close(); err != nil {
				t.Errorf("returning connection: %v", err)
			}
		}
	}()
	for i := 0; i < workers; i++ {
		conn, err := pool.Conn(ctx)
		if err != nil {
			t.Fatalf("taking connection %d: %v", i, err)
		}
		conns = append(conns, conn)
		if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 30000"); err != nil {
			t.Fatalf("setting busy timeout on connection %d: %v", i, err)
		}
	}
}

// TestWriteConcurrentSequences checks concurrent writes get consecutive change sequences.
func TestWriteConcurrentSequences(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	const workers = 8
	items := make([]ItemID, workers)
	for i := range items {
		items[i] = e.item(KindUnit, 0, fmt.Sprintf("unit-%d", i))
	}
	prepareWriteWait(t, e.f.db, workers)
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for _, id := range items {
		wg.Add(1)
		go func(id ItemID) {
			defer wg.Done()
			err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
				_, err := w.addEvent(newEvent{Item: id, Event: EventCreated})
				return err
			})
			errs <- err
		}(id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent write: %v", err)
		}
	}
	changes := e.changes(0, 0)
	if len(changes) != workers {
		t.Fatalf("change count = %d, want %d", len(changes), workers)
	}
	for i, c := range changes {
		if c.Seq != int64(i+1) {
			t.Fatalf("change %d sequence = %d, want %d", i, c.Seq, i+1)
		}
		if c.Kind != ChangeEvent {
			t.Fatalf("change %d kind = %q, want event", i, c.Kind)
		}
	}
}

// TestWriteRefreshCopiesAfterDeletedEvents checks refreshCopies derives branch and assignee from live events.
func TestWriteRefreshCopiesAfterDeletedEvents(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	engineer := e.session("engineer-1")
	item := e.item(KindUnit, 0, "unit")
	e.event("", newEvent{Item: item, Event: EventCreated})
	dispatched := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer})
	started := e.event("", newEvent{Item: item, Event: EventStarted, Branch: "feature/x"})

	row := e.itemOf(item)
	if row.Assignee == nil || *row.Assignee != engineer || row.Branch != "feature/x" {
		t.Fatalf("item copies = {assignee:%v branch:%q}, want engineer and feature/x", row.Assignee, row.Branch)
	}
	now := e.f.clock.Now()
	if err := e.f.db.Model(&eventRow{}).Where("id IN ?", []EventID{dispatched, started}).
		Update("deleted_at", now).Error; err != nil {
		t.Fatalf("marking events deleted: %v", err)
	}
	if err := e.f.svc.write(t.Context(), now, func(w *writer) error {
		return w.refreshCopies(item)
	}); err != nil {
		t.Fatalf("refreshing copies: %v", err)
	}
	row = e.itemOf(item)
	if row.Assignee != nil || row.Branch != "" {
		t.Fatalf("item copies after deleting events = {assignee:%v branch:%q}, want cleared", row.Assignee, row.Branch)
	}
}

// TestWriteCreatedItemSkipsDependencyChanges checks a newly created waiter gets no dependency change in the same write.
func TestWriteCreatedItemSkipsDependencyChanges(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	waiter := e.item(KindUnit, 0, "waiter")
	target := e.item(KindUnit, 0, "target")
	for _, id := range []ItemID{waiter, target} {
		e.event("", newEvent{Item: id, Event: EventCreated})
	}
	e.dep(waiter, target, EventStarted, StepStart)
	base := e.lastSeq()

	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		row := itemRow{ProjectID: e.project, Kind: KindUnit, Title: "new"}
		if err := w.tx.Create(&row).Error; err != nil {
			return err
		}
		if err := w.tx.Create(&dependencyRow{
			ItemID: row.ID, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "test",
		}).Error; err != nil {
			return err
		}
		if _, err := w.addEvent(newEvent{Item: row.ID, Event: EventCreated}); err != nil {
			return err
		}
		_, err := w.addEvent(newEvent{Item: target, Event: EventStarted, Branch: "feature/x"})
		return err
	})
	if err != nil {
		t.Fatalf("batch with created item: %v", err)
	}

	changes := e.changes(base, 0)
	if len(changes) != 3 {
		t.Fatalf("change count = %d, want 3: %+v", len(changes), changes)
	}
	if changes[0].Kind != ChangeEvent || changes[0].Item <= waiter || changes[0].Item == target {
		t.Fatalf("first change = %+v, want event for the created item", changes[0])
	}
	if changes[1].Kind != ChangeEvent || changes[1].Item != target {
		t.Fatalf("second change = %+v, want event for target %d", changes[1], target)
	}
	if changes[2].Kind != ChangeDependencyMet || changes[2].Item != waiter {
		t.Fatalf("third change = %+v, want dependency-met for existing waiter %d", changes[2], waiter)
	}
}

// TestFixtureEventUsesWritePath checks the fixture records events through service.write with dependency changes and wakeups.
func TestFixtureEventUsesWritePath(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	e.session("architect-a")
	waiter := e.item(KindUnit, 0, "waiter")
	target := e.item(KindUnit, 0, "target")
	e.event("", newEvent{Item: waiter, Event: EventCreated})
	e.event("", newEvent{Item: target, Event: EventCreated})
	e.dep(waiter, target, EventStarted, StepStart)
	base := e.lastSeq()
	ch := e.f.svc.Subscribe()

	eventID := e.event("", newEvent{Item: target, Event: EventStarted, Branch: "feature/x"})

	changes := e.changes(base, 0)
	if len(changes) != 2 {
		t.Fatalf("change count after fixture event = %d, want 2: %+v", len(changes), changes)
	}
	if changes[0].Kind != ChangeEvent || changes[0].Item != target || changes[0].Ref != int64(eventID) || changes[0].By != 0 {
		t.Errorf("first change = %+v, want service event for target %d ref %d", changes[0], target, eventID)
	}
	if changes[1].Kind != ChangeDependencyMet || changes[1].Item != waiter {
		t.Errorf("second change = %+v, want dependency-met for waiter %d", changes[1], waiter)
	}
	select {
	case <-ch:
	default:
		t.Fatal("fixture event did not wake subscribers")
	}
}

// TestWriteSegmentCommitsLarge checks a boarding with 20000 segment commits is stored in batches.
func TestWriteSegmentCommitsLarge(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	e.session("architect-a")
	item := e.item(KindUnit, 0, "unit")
	e.event("", newEvent{Item: item, Event: EventCreated})
	commits := make([]string, 20000)
	for i := range commits {
		commits[i] = fmt.Sprintf("%040x", i+1)
	}
	var eventID EventID
	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		var err error
		eventID, err = w.addEvent(newEvent{
			Item:    item,
			Event:   EventBoarded,
			Commit:  commits[len(commits)-1],
			Base:    "0000000000000000000000000000000000000001",
			Branch:  "segment-large",
			Commits: commits,
		})
		return err
	})
	if err != nil {
		t.Fatalf("boarding with 20000 segment commits: %v", err)
	}
	var count int64
	if err := e.f.db.Model(&segmentCommitRow{}).Where("event_id = ?", eventID).Count(&count).Error; err != nil {
		t.Fatalf("count segment commits: %v", err)
	}
	if count != int64(len(commits)) {
		t.Fatalf("segment commit rows = %d, want %d", count, len(commits))
	}
}

// TestWriteAddEventFailEachWrite checks addEvent rolls back when any write statement fails.
func TestWriteAddEventFailEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("normal event", func(t *testing.T) {
		t.Parallel()
		e := wtNewEnv(t)
		item := e.item(KindUnit, 0, "unit")
		created := e.event("", newEvent{Item: item, Event: EventCreated})
		e.f.clock.Advance(2 * time.Minute)
		e.event("", newEvent{Item: item, Event: EventStarted, Branch: "feature/x"})
		e.f.clock.Advance(1 * time.Minute)
		metricsBefore := len(e.metricsOf(item))
		occurred := time.Date(2026, 1, 2, 2, 30, 0, 0, time.FixedZone("UTC+8", 8*3600))

		var eventID EventID
		do := func() error {
			return e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
				var err error
				eventID, err = w.addEvent(newEvent{
					Item:       item,
					Event:      EventBoarded,
					Commit:     "abcdef1",
					Base:       "1234567",
					Branch:     "segment-a",
					Reason:     "checks passed",
					OccurredAt: occurred,
					Commits:    []string{"abcdef1", "1234567", "abcdef1"},
					Causes: []Cause{
						{Kind: "event", ID: int64(created)},
						{Kind: "decision", ID: 7},
					},
				})
				return err
			})
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

		rows := e.eventsOf(item)
		found := false
		for _, row := range rows {
			if row.ID == eventID {
				found = true
				if row.Event != EventBoarded || row.Position != 3 {
					t.Fatalf("boarded event = {event:%s position:%d}, want boarded at 3", row.Event, row.Position)
				}
				if row.Reason != "checks passed" {
					t.Fatalf("boarded event reason = %q, want checks passed", row.Reason)
				}
				if row.OccurredAt == nil || !row.OccurredAt.Equal(occurred) {
					t.Fatalf("boarded event occurred_at = %v, want %v", row.OccurredAt, occurred)
				}
				wtCheckConditions(t, row, nil, wtBool(true), nil)
			}
		}
		if !found {
			t.Fatalf("boarded event %d not found", eventID)
		}
		var causes []eventCauseRow
		if err := e.f.db.Where("event_id = ?", eventID).Order("position ASC").Find(&causes).Error; err != nil {
			t.Fatalf("loading event causes: %v", err)
		}
		if len(causes) != 2 || causes[0].Kind != "event" || causes[0].Ref != int64(created) ||
			causes[1].Kind != "decision" || causes[1].Ref != 7 {
			t.Fatalf("event causes = %+v, want event %d then decision 7", causes, created)
		}
		var commits []segmentCommitRow
		if err := e.f.db.Where("event_id = ?", eventID).Order(`"commit" ASC`).Find(&commits).Error; err != nil {
			t.Fatalf("loading segment commits: %v", err)
		}
		if len(commits) != 2 || commits[0].Commit != "1234567" || commits[1].Commit != "abcdef1" {
			t.Fatalf("segment commits = %+v, want 1234567 and abcdef1", commits)
		}
		metrics := e.metricsOf(item)
		if len(metrics) != metricsBefore+1 {
			t.Fatalf("metric count = %d, want %d", len(metrics), metricsBefore+1)
		}
		foundDuration := false
		for _, m := range metrics {
			if m.Name == "started..boarded" {
				foundDuration = true
				if m.Value != 60 {
					t.Fatalf("started..boarded value = %v, want 60", m.Value)
				}
			}
		}
		if !foundDuration {
			t.Fatal("metric started..boarded not written")
		}
	})

	t.Run("backfill event", func(t *testing.T) {
		t.Parallel()
		e := wtNewEnv(t)
		item := e.item(KindUnit, 0, "unit")
		e.event("", newEvent{Item: item, Event: EventCreated})
		approved := e.event("", newEvent{Item: item, Event: EventApproved, Commit: "abcdef1"})

		do := func() error {
			return e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
				_, err := w.addEvent(newEvent{Item: item, Event: EventSubmitted, Commit: "abcdef1", Before: approved})
				return err
			})
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

		rows := e.eventsOf(item)
		if len(rows) != 3 {
			t.Fatalf("event count = %d, want 3", len(rows))
		}
		if rows[0].Event != EventCreated || rows[1].Event != EventSubmitted || rows[2].Event != EventApproved {
			t.Fatalf("event order = [%s, %s, %s], want created, submitted, approved", rows[0].Event, rows[1].Event, rows[2].Event)
		}
		if rows[0].Position != 1 || rows[1].Position != 2 || rows[2].Position != 3 || !rows[1].Backfilled {
			t.Fatalf("positions = [%d, %d, %d] backfilled=%t, want [1, 2, 3] backfilled", rows[0].Position, rows[1].Position, rows[2].Position, rows[1].Backfilled)
		}
		wtCheckConditions(t, rows[1], nil, nil, nil)
	})
}

// wtBoardedDependency returns units x and y where y may board only after x
// boards; x is boarded and y is approved, or boarded too when waiterBoarded.
func wtBoardedDependency(t *testing.T, waiterBoarded bool) (*utEnv, ItemID, ItemID) {
	t.Helper()
	e := newUTEnv(t)
	e.session("engineer-1")
	x := e.item(KindUnit, 0, "x", 0)
	y := e.item(KindUnit, 0, "y", 0)
	e.dep(y, x, EventBoarded, StepBoard, "stack on x")
	dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventApproved, Commit: "abcdef1"})
	dtEvent(t, e, "engineer-1", newEvent{Item: y, Event: EventApproved, Commit: "abcdef2"})
	dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "seg-x"})
	if waiterBoarded {
		dtEvent(t, e, "engineer-1", newEvent{Item: y, Event: EventBoarded, Commit: "abcdef2", Base: "abcdef1", Branch: "seg-y"})
	}
	return e, x, y
}

// wtDependencyChange returns the only dependency change appended after seq.
func wtDependencyChange(t *testing.T, e *utEnv, seq int64) (Change, DependencyData) {
	t.Helper()
	var found []Change
	for _, c := range e.changes(seq) {
		if c.Kind == ChangeDependencyMet || c.Kind == ChangeDependencyUnmet {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("dependency changes after sequence %d = %+v, want one", seq, found)
	}
	var data DependencyData
	if err := json.Unmarshal(found[0].Data, &data); err != nil {
		t.Fatalf("decoding dependency change data %s: %v", found[0].Data, err)
	}
	return found[0], data
}

// TestWriteBoardedDependencyFollowsUnboarding checks that a dependency waiting
// for boarded becomes unmet when the awaited unit unboards and met again when
// it boards again, lands or has its unboarding deleted.
func TestWriteBoardedDependencyFollowsUnboarding(t *testing.T) {
	t.Parallel()
	for _, waiterBoarded := range []bool{false, true} {
		name := "waiter approved"
		if waiterBoarded {
			name = "waiter boarded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, x, y := wtBoardedDependency(t, waiterBoarded)

			seq := e.lastSeq()
			dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventUnboarded, Note: "segment canceled"})
			c, data := wtDependencyChange(t, e, seq)
			want := DependencyData{Step: StepBoard, CausedByItem: x, CausedByEvent: EventUnboarded}
			if c.Kind != ChangeDependencyUnmet || c.Item != y || data != want {
				t.Errorf("change after unboarding = %+v data = %+v, want dependency-unmet for %d with %+v", c, data, y, want)
			}

			seq = e.lastSeq()
			dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventBoarded, Commit: "abcdef1", Base: "7654321", Branch: "seg-x2"})
			c, data = wtDependencyChange(t, e, seq)
			want = DependencyData{Step: StepBoard, CausedByItem: x, CausedByEvent: EventBoarded}
			if c.Kind != ChangeDependencyMet || c.Item != y || data != want {
				t.Errorf("change after boarding again = %+v data = %+v, want dependency-met for %d with %+v", c, data, y, want)
			}
		})
	}

	t.Run("landed after unboarding", func(t *testing.T) {
		t.Parallel()
		e, x, y := wtBoardedDependency(t, true)
		dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventUnboarded, Note: "segment canceled"})

		seq := e.lastSeq()
		dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventLanded, Commit: "abcdef1"})
		c, data := wtDependencyChange(t, e, seq)
		want := DependencyData{Step: StepBoard, CausedByItem: x, CausedByEvent: EventLanded}
		if c.Kind != ChangeDependencyMet || c.Item != y || data != want {
			t.Errorf("change after landing = %+v data = %+v, want dependency-met for %d with %+v", c, data, y, want)
		}
	})

	t.Run("unboarding deleted", func(t *testing.T) {
		t.Parallel()
		e, x, y := wtBoardedDependency(t, true)
		unboarded := dtEvent(t, e, "engineer-1", newEvent{Item: x, Event: EventUnboarded, Note: "segment canceled"})

		seq := e.lastSeq()
		dtDecode(t, dtDelete(t, e, "engineer-1", unboarded, "unboarded recorded by mistake"))
		c, data := wtDependencyChange(t, e, seq)
		want := DependencyData{Step: StepBoard, CausedByItem: x, CausedByEvent: EventUnboarded, Deleted: true}
		if c.Kind != ChangeDependencyMet || c.Item != y || data != want {
			t.Errorf("change after deleting unboarding = %+v data = %+v, want dependency-met for %d with %+v", c, data, y, want)
		}
	})
}
