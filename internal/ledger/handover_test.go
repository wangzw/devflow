package ledger

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type hoEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	other   external.ProjectID
	from    session.Session
	to      session.Session
	by      session.Session
}

func newHOEnv(t *testing.T) *hoEnv {
	t.Helper()
	f := newFixture(t)
	e := &hoEnv{
		t:       t,
		f:       f,
		project: f.external.addProject("example/app"),
		other:   f.external.addProject("other/lib"),
	}
	e.from = e.session("architect-a")
	e.to = e.session("architect-b")
	e.by = e.session("engineer-1")
	return e
}

func (e *hoEnv) session(name string) session.Session {
	e.t.Helper()
	e.f.sessions.add(name, e.project)
	s, err := e.f.sessions.ByName(nil, name)
	if err != nil {
		e.t.Fatalf("looking up session %s: %v", name, err)
	}
	return s
}

func hoDispatch(assignee session.Session) newEvent {
	return newEvent{Event: EventDispatched, Assignee: assignee.ID}
}

func hoEvent(event Event) newEvent {
	return newEvent{Event: event}
}

func (e *hoEnv) item(project external.ProjectID, kind Kind, parent ItemID, title string, owner session.SessionID, events ...newEvent) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	if owner != 0 {
		o := owner
		row.Owner = &o
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating item %q: %v", title, err)
	}
	e.f.event(e.t, "", newEvent{Item: row.ID, Event: EventCreated})
	for _, ev := range events {
		ev.Item = row.ID
		e.f.event(e.t, "", ev)
	}
	return row.ID
}

func (e *hoEnv) wait(row waitRow) WaitID {
	e.t.Helper()
	return waitsInsertRow(e.t, e.f, row).ID
}

func (e *hoEnv) run(to session.Session) (session.HandoverResult, error) {
	e.t.Helper()
	at := e.f.clock.Now()
	var result session.HandoverResult
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		result, err = e.f.svc.HandOver(tx, e.from, to, e.by, at)
		return err
	})
	if err == nil {
		requireNoDuplicateOpenWaits(e.t, e.f.db)
	}
	return result, err
}

// requireNoDuplicateOpenWaits fails the test when two open waits share the
// identity that must stay unique.
func requireNoDuplicateOpenWaits(t *testing.T, db *gorm.DB) {
	t.Helper()
	var duplicates []map[string]any
	if err := db.Raw(`SELECT started_by, project_id, kind, item_id, waited_session_id, waited_item_id, count(*) AS n
		FROM waits WHERE ended_at IS NULL GROUP BY 1, 2, 3, 4, 5, 6 HAVING count(*) > 1`).
		Scan(&duplicates).Error; err != nil {
		t.Fatalf("looking for duplicate open waits: %v", err)
	}
	if len(duplicates) > 0 {
		t.Errorf("duplicate open waits after the hand-over: %v", duplicates)
	}
}

func (e *hoEnv) handOver() session.HandoverResult {
	e.t.Helper()
	result, err := e.run(e.to)
	if err != nil {
		e.t.Fatalf("HandOver: %v", err)
	}
	if result.AfterCommit != nil {
		result.AfterCommit()
	}
	return result
}

func (e *hoEnv) get(id ItemID) Item {
	e.t.Helper()
	var item Item
	if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		item, err = e.f.svc.Get(tx, id)
		return err
	}); err != nil {
		e.t.Fatalf("reading item %d: %v", id, err)
	}
	return item
}

func (e *hoEnv) events(id ItemID) []EventRecord {
	e.t.Helper()
	var events []EventRecord
	if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		events, err = e.f.svc.Events(tx, id)
		return err
	}); err != nil {
		e.t.Fatalf("reading events of item %d: %v", id, err)
	}
	return events
}

func (e *hoEnv) list(f Filter) []ItemID {
	e.t.Helper()
	var items []Item
	if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		items, err = e.f.svc.List(tx, f)
		return err
	}); err != nil {
		e.t.Fatalf("listing items: %v", err)
	}
	ids := make([]ItemID, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

func (e *hoEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	}); err != nil {
		e.t.Fatalf("reading last sequence: %v", err)
	}
	return seq
}

func (e *hoEnv) changes(after int64) []Change {
	e.t.Helper()
	var changes []Change
	if err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		changes, err = e.f.svc.Changes(tx, after, 0)
		return err
	}); err != nil {
		e.t.Fatalf("reading changes: %v", err)
	}
	return changes
}

func (e *hoEnv) waitRow(id WaitID) waitRow {
	e.t.Helper()
	var row waitRow
	if err := e.f.db.Where("id = ?", id).Take(&row).Error; err != nil {
		e.t.Fatalf("reading wait %d: %v", id, err)
	}
	return row
}

func hoRows[T any](t *testing.T, db *gorm.DB, where string, args ...any) []T {
	t.Helper()
	var rows []T
	query := db.Order("rowid")
	if where != "" {
		query = query.Where(where, args...)
	}
	if err := query.Find(&rows).Error; err != nil {
		t.Fatalf("reading rows: %v", err)
	}
	return rows
}

func (e *hoEnv) requireUnchanged(before string) {
	e.t.Helper()
	if after := dbtest.Dump(e.t, e.f.db); after != before {
		e.t.Errorf("the database changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestHandOverOwners checks that every task and unit the session owns, in any
// project and whatever its status, moves to the receiving session with one
// item-updated change each, while work items and other owners stay unchanged.
func TestHandOverOwners(t *testing.T) {
	t.Parallel()
	e := newHOEnv(t)
	other := e.session("architect-c")
	task := e.item(e.project, KindTask, 0, "task", e.from.ID)
	running := e.item(e.project, KindUnit, task, "running unit", e.from.ID,
		hoDispatch(e.by), hoEvent(EventStarted))
	landed := e.item(e.project, KindUnit, task, "landed unit", e.from.ID,
		hoDispatch(e.by), hoEvent(EventStarted), hoEvent(EventLanded))
	withdrawn := e.item(e.project, KindUnit, task, "withdrawn unit", e.from.ID,
		hoDispatch(e.by), hoEvent(EventWithdrawn))
	otherTask := e.item(e.other, KindTask, 0, "task in another project", e.from.ID)
	workItem := e.item(e.project, KindWorkItem, running, "work item", 0)
	foreign := e.item(e.project, KindTask, 0, "task of another owner", other.ID)
	owned := []ItemID{task, running, landed, withdrawn, otherTask}

	e.f.clock.Advance(time.Minute)
	seq := e.lastSeq()
	result := e.handOver()

	if result.Owned != len(owned) || result.Assigned != 0 {
		t.Fatalf("Owned, Assigned = %d, %d, want %d, 0", result.Owned, result.Assigned, len(owned))
	}
	for _, id := range owned {
		if got := e.get(id).Owner; got != e.to.ID {
			t.Errorf("item %d owner = %d, want %d", id, got, e.to.ID)
		}
	}
	if got := e.get(foreign).Owner; got != other.ID {
		t.Errorf("foreign task owner = %d, want %d", got, other.ID)
	}
	var workRow itemRow
	if err := e.f.db.Where("id = ?", workItem).Take(&workRow).Error; err != nil {
		t.Fatalf("reading work item: %v", err)
	}
	if workRow.Owner != nil {
		t.Errorf("work item owner column = %d, want none", *workRow.Owner)
	}

	updated := make(map[ItemID]int)
	for _, change := range e.changes(seq) {
		if change.Kind != ChangeItemUpdated {
			continue
		}
		updated[change.Item]++
		if change.By != e.by.ID {
			t.Errorf("item-updated change of item %d by = %d, want %d", change.Item, change.By, e.by.ID)
		}
		data := utDecodeItemUpdated(t, change)
		if !slices.Equal(data.Fields, []string{"owner"}) {
			t.Errorf("item-updated fields of item %d = %v, want [owner]", change.Item, data.Fields)
		}
		if got := string(data.Before["owner"]); got != jsonInt(int64(e.from.ID)) {
			t.Errorf("item-updated before owner of item %d = %s, want %d", change.Item, got, e.from.ID)
		}
		if got := string(data.After["owner"]); got != jsonInt(int64(e.to.ID)) {
			t.Errorf("item-updated after owner of item %d = %s, want %d", change.Item, got, e.to.ID)
		}
	}
	want := make(map[ItemID]int, len(owned))
	for _, id := range owned {
		want[id] = 1
	}
	if !reflect.DeepEqual(updated, want) {
		t.Errorf("item-updated changes per item = %v, want %v", updated, want)
	}
}

func jsonInt(v int64) string {
	encoded, _ := json.Marshal(v)
	return string(encoded)
}

// TestHandOverAssignees checks that every dispatched unit assigned to the
// session, ended ones included, gets a service dispatched event to the
// receiving session without a status change, while units not dispatched since
// their last reopening or creation are left alone.
func TestHandOverAssignees(t *testing.T) {
	t.Parallel()
	e := newHOEnv(t)
	owner := e.session("architect-c")
	running := e.item(e.project, KindUnit, 0, "running unit", owner.ID,
		hoDispatch(e.from), hoEvent(EventStarted))
	submitted := e.item(e.project, KindUnit, 0, "submitted unit", owner.ID,
		hoDispatch(e.from), hoEvent(EventStarted), hoEvent(EventSubmitted))
	landed := e.item(e.project, KindUnit, 0, "landed unit", owner.ID,
		hoDispatch(e.from), hoEvent(EventStarted), hoEvent(EventLanded))
	withdrawn := e.item(e.project, KindUnit, 0, "withdrawn unit", owner.ID,
		hoDispatch(e.from), hoEvent(EventWithdrawn))
	reopened := e.item(e.project, KindUnit, 0, "reopened unit", owner.ID,
		hoDispatch(e.from), hoEvent(EventStarted), hoEvent(EventWithdrawn), hoEvent(EventReopened))
	never := e.item(e.project, KindUnit, 0, "unit never dispatched", owner.ID)
	workItem := e.item(e.project, KindWorkItem, running, "work item", 0)
	moved := []ItemID{running, submitted, landed, withdrawn}

	before := make(map[ItemID]Item)
	counts := make(map[ItemID]int)
	for _, id := range append(slices.Clone(moved), reopened, never) {
		before[id] = e.get(id)
		counts[id] = len(e.events(id))
	}
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	result := e.handOver()

	if result.Assigned != len(moved) || result.Owned != 0 {
		t.Fatalf("Assigned, Owned = %d, %d, want %d, 0", result.Assigned, result.Owned, len(moved))
	}
	wantNote := "Handed over from architect-a to architect-b by engineer-1"
	for _, id := range moved {
		events := e.events(id)
		if len(events) != counts[id]+1 {
			t.Fatalf("unit %d has %d events, want %d", id, len(events), counts[id]+1)
		}
		last := events[len(events)-1]
		if last.Event != EventDispatched || last.By != 0 || last.Assignee != e.to.ID ||
			last.Note != wantNote || !last.At.Equal(at) || last.ChangesStatus {
			t.Errorf("unit %d hand-over event = %+v, want a service dispatched to %d at %v with note %q",
				id, last, e.to.ID, at, wantNote)
		}
		var planMetrics []string
		for _, metric := range hoRows[metricRow](t, e.f.db, "event_id = ?", last.ID) {
			if metric.ItemID == nil || *metric.ItemID != id || !metric.At.Equal(at) {
				t.Errorf("unit %d hand-over metric %+v, want it on the unit at %v", id, metric, at)
			}
			planMetrics = append(planMetrics, metric.Name)
		}
		slices.Sort(planMetrics)
		if want := []string{planFirstBatchMetricName, planLongestChainMetricName, planWorkItemsMetricName}; !slices.Equal(planMetrics, want) {
			t.Errorf("unit %d hand-over event metrics = %v, want %v", id, planMetrics, want)
		}
		got := e.get(id)
		was := before[id]
		if got.Status != was.Status || got.Ended != was.Ended || !got.EndedAt.Equal(was.EndedAt) || !got.StatusAt.Equal(was.StatusAt) {
			t.Errorf("unit %d status = %s ended %v at %v, want %s ended %v at %v",
				id, got.Status, got.Ended, got.EndedAt, was.Status, was.Ended, was.EndedAt)
		}
		if got.Assignee != e.to.ID || !got.Dispatched {
			t.Errorf("unit %d assignee = %d dispatched %v, want %d dispatched", id, got.Assignee, got.Dispatched, e.to.ID)
		}
	}
	if got := e.get(running).StepStartedAt; !got.Equal(at) {
		t.Errorf("running unit step started at %v, want %v", got, at)
	}
	if got := e.get(workItem).Assignee; got != e.to.ID {
		t.Errorf("work item assignee = %d, want %d", got, e.to.ID)
	}
	wantAssigned := []ItemID{running, submitted, landed, withdrawn, workItem}
	if got := e.list(Filter{Assignee: e.to.ID}); !slices.Equal(got, wantAssigned) {
		t.Errorf("items assigned to the receiving session = %v, want %v", got, wantAssigned)
	}
	for _, id := range []ItemID{reopened, never} {
		if got := len(e.events(id)); got != counts[id] {
			t.Errorf("unit %d has %d events, want %d", id, got, counts[id])
		}
		if got := e.get(id); got.Assignee != before[id].Assignee {
			t.Errorf("unit %d assignee = %d, want %d", id, got.Assignee, before[id].Assignee)
		}
	}
	if got := e.get(reopened).Assignee; got != e.from.ID {
		t.Errorf("reopened unit assignee = %d, want %d", got, e.from.ID)
	}
	for _, metric := range hoRows[metricRow](t, e.f.db, "name LIKE ?", "%..%") {
		if !metric.At.Before(at) {
			t.Errorf("hand-over recorded duration %+v, want none", metric)
		}
	}
}

// TestHandOverWaits checks how open waits recorded by or asking the session
// move to the receiving session, keeping their ID and start, and which ones the
// service ends instead.
func TestHandOverWaits(t *testing.T) {
	t.Parallel()
	e := newHOEnv(t)
	asker := e.session("engineer-2")
	third := e.session("engineer-3")
	unit := e.item(e.project, KindUnit, 0, "unit", 0)
	blocker := e.item(e.project, KindUnit, 0, "blocker", 0)
	start := e.f.clock.Now()
	open := func(item ItemID, kind string, waited session.SessionID, waitedItem ItemID, reason string, by session.SessionID) WaitID {
		return e.wait(waitsOpenRow(e.project, item, kind, waited, waitedItem, reason, start, by))
	}
	answer := open(0, WaitAnswer, asker.ID, 0, "answer from engineer-2", e.from.ID)
	load := open(unit, WaitLoad, 0, 0, "load", e.from.ID)
	conflict := open(unit, WaitConflict, 0, blocker, "conflict", e.from.ID)
	external := open(unit, WaitExternal, 0, 0, "external", e.from.ID)
	asksTo := open(0, WaitAnswer, e.to.ID, 0, "answer from architect-b", e.from.ID)
	asked := open(0, WaitAnswer, e.from.ID, 0, "engineer-2 asks architect-a", asker.ID)
	askerAsksTo := open(0, WaitAnswer, e.to.ID, 0, "engineer-2 asks architect-b", asker.ID)
	thirdAsks := open(0, WaitAnswer, e.from.ID, 0, "engineer-3 asks architect-a", third.ID)
	askedByTo := open(0, WaitAnswer, e.from.ID, 0, "architect-b asks architect-a", e.to.ID)
	existing := open(0, WaitAnswer, third.ID, 0, "architect-b asks engineer-3", e.to.ID)
	repeat := open(0, WaitAnswer, third.ID, 0, "architect-a asks engineer-3", e.from.ID)
	closed := e.wait(waitsEndedRow(waitsOpenRow(e.project, unit, WaitLoad, 0, 0, "closed", start, e.from.ID),
		start.Add(time.Second), e.from.ID, "self", time.Time{}))
	closedAsk := e.wait(waitsEndedRow(waitsOpenRow(e.project, 0, WaitAnswer, e.from.ID, 0, "closed ask", start, asker.ID),
		start.Add(time.Second), e.from.ID, "other", time.Time{}))

	rows := make(map[WaitID]waitRow)
	for _, id := range []WaitID{answer, load, conflict, external, asksTo, asked, askerAsksTo, thirdAsks, askedByTo, existing, repeat, closed, closedAsk} {
		rows[id] = e.waitRow(id)
	}
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	result := e.handOver()

	if result.Waits != 5 || result.WaitsEnded != 4 {
		t.Fatalf("Waits, WaitsEnded = %d, %d, want 5, 4", result.Waits, result.WaitsEnded)
	}
	for _, id := range []WaitID{answer, load, conflict, external} {
		want := rows[id]
		want.StartedBy = e.to.ID
		if got := e.waitRow(id); !reflect.DeepEqual(got, want) {
			t.Errorf("wait %d = %+v, want %+v", id, got, want)
		}
	}
	wantThirdAsks := rows[thirdAsks]
	to := e.to.ID
	wantThirdAsks.WaitedSessionID = &to
	if got := e.waitRow(thirdAsks); !reflect.DeepEqual(got, wantThirdAsks) {
		t.Errorf("wait asking architect-a = %+v, want %+v", got, wantThirdAsks)
	}
	for _, id := range []WaitID{asksTo, asked, askedByTo, repeat} {
		got := e.waitRow(id)
		if got.EndedAt == nil || !got.EndedAt.Equal(at) || got.EndedBy != nil || got.EndedHow == nil || *got.EndedHow != "service" {
			t.Errorf("wait %d end = %v by %v how %v, want ended by the service at %v", id, got.EndedAt, got.EndedBy, got.EndedHow, at)
		}
		want := rows[id]
		got.EndedAt, got.EndedBy, got.EndedHow = nil, nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("wait %d apart from its end = %+v, want %+v", id, got, want)
		}
	}
	for _, id := range []WaitID{askerAsksTo, existing, closed, closedAsk} {
		if got := e.waitRow(id); !reflect.DeepEqual(got, rows[id]) {
			t.Errorf("wait %d = %+v, want unchanged %+v", id, got, rows[id])
		}
	}
}

// TestHandOverKeepsHistory checks that what the session recorded stays under
// its name: events, decisions, pending items, ended waits, agent links and
// ledger changes.
func TestHandOverKeepsHistory(t *testing.T) {
	t.Parallel()
	e := newHOEnv(t)
	unit := e.item(e.project, KindUnit, 0, "unit", e.from.ID)
	e.f.event(t, e.from.Name, newEvent{Item: unit, Event: EventDispatched, Assignee: e.by.ID})
	e.f.event(t, e.from.Name, newEvent{Item: unit, Event: EventStarted})
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		_, err := e.f.svc.AddDecision(tx, Decision{
			Project:  e.project,
			Item:     unit,
			Question: "Which way?",
			Options:  []string{"left", "right"},
			Choice:   "left",
			Reason:   "shorter",
			By:       e.from.ID,
		})
		return err
	}); err != nil {
		t.Fatalf("adding decision: %v", err)
	}
	now := e.f.clock.Now()
	from := e.from.ID
	resolvedAt := now.Add(time.Second)
	for _, row := range []pendingRow{
		{ProjectID: e.project, Kind: PendingDecision, Question: "open", RaisedAt: now, RaisedBy: &from},
		{
			ProjectID: e.project, Kind: PendingDecision, Question: "resolved", RaisedAt: now, RaisedBy: &from,
			Resolution: "done", ResolvedAt: &resolvedAt, ResolvedBy: &from,
		},
	} {
		if err := e.f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating pending item: %v", err)
		}
	}
	e.wait(waitsEndedRow(waitsOpenRow(e.project, unit, WaitLoad, 0, 0, "closed", now, e.from.ID),
		now.Add(time.Second), e.from.ID, "self", time.Time{}))
	agentLinksInsert(t, e.f, AgentLink{Project: e.project, Item: unit, Kind: LinkAgent, Ref: "agent-1", At: now, By: e.from.ID})

	type history struct {
		Events    []eventRow
		Decisions []decisionRow
		Pendings  []pendingRow
		Waits     []waitRow
		Links     []agentLinkRow
		Changes   []changeRow
	}
	read := func() history {
		return history{
			Events:    hoRows[eventRow](t, e.f.db, `"by" = ?`, from),
			Decisions: hoRows[decisionRow](t, e.f.db, `"by" = ?`, from),
			Pendings:  hoRows[pendingRow](t, e.f.db, "raised_by = ? OR resolved_by = ?", from, from),
			Waits:     hoRows[waitRow](t, e.f.db, "ended_at IS NOT NULL AND started_by = ?", from),
			Links:     hoRows[agentLinkRow](t, e.f.db, `"by" = ?`, from),
			Changes:   hoRows[changeRow](t, e.f.db, `"by" = ?`, from),
		}
	}
	before := read()
	if len(before.Events) != 2 || len(before.Decisions) != 1 || len(before.Pendings) != 2 ||
		len(before.Waits) != 1 || len(before.Links) != 1 || len(before.Changes) == 0 {
		t.Fatalf("history before the hand-over = %+v, want two events, one decision, two pending items, one wait, one link and changes", before)
	}
	e.f.clock.Advance(time.Minute)
	if result := e.handOver(); result.Owned != 1 {
		t.Fatalf("Owned = %d, want 1", result.Owned)
	}
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Errorf("history after the hand-over = %+v, want %+v", after, before)
	}
}

// TestHandOverPendingCount checks that unresolved pending items raised by the
// session are counted and left unchanged under its name.
func TestHandOverPendingCount(t *testing.T) {
	t.Parallel()
	e := newHOEnv(t)
	unit := e.item(e.project, KindUnit, 0, "unit", 0)
	now := e.f.clock.Now()
	from, by := e.from.ID, e.by.ID
	resolvedAt := now.Add(time.Second)
	for _, row := range []pendingRow{
		{ProjectID: e.project, ItemID: &unit, Kind: PendingBlocker, Question: "on the unit", RaisedAt: now, RaisedBy: &from},
		{ProjectID: e.other, Kind: PendingDecision, Question: "without an item", RaisedAt: now, RaisedBy: &from},
		{
			ProjectID: e.project, Kind: PendingDecision, Question: "resolved", RaisedAt: now, RaisedBy: &from,
			Resolution: "done", ResolvedAt: &resolvedAt, ResolvedBy: &by,
		},
		{ProjectID: e.project, Kind: PendingDecision, Question: "raised by another session", RaisedAt: now, RaisedBy: &by},
	} {
		if err := e.f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating pending item: %v", err)
		}
	}
	before := hoRows[pendingRow](t, e.f.db, "")
	if result := e.handOver(); result.Pending != 2 {
		t.Errorf("Pending = %d, want 2", result.Pending)
	}
	if after := hoRows[pendingRow](t, e.f.db, ""); !reflect.DeepEqual(after, before) {
		t.Errorf("pending items after the hand-over = %+v, want %+v", after, before)
	}
}

// TestHandOverRetireOnly checks that retiring without a hand-over changes
// nothing, counts the ended items left with the session but not its pending
// items, and is refused with invalid-state while the session has unfinished
// work.
func TestHandOverRetireOnly(t *testing.T) {
	t.Parallel()
	t.Run("only ended work", func(t *testing.T) {
		t.Parallel()
		e := newHOEnv(t)
		other := e.session("architect-c")
		e.item(e.project, KindUnit, 0, "owned landed unit", e.from.ID,
			hoDispatch(e.by), hoEvent(EventStarted), hoEvent(EventLanded))
		e.item(e.project, KindTask, 0, "owned withdrawn task", e.from.ID, hoEvent(EventWithdrawn))
		e.item(e.project, KindUnit, 0, "assigned landed unit", other.ID,
			hoDispatch(e.from), hoEvent(EventStarted), hoEvent(EventLanded))
		e.item(e.other, KindUnit, 0, "owned and assigned withdrawn unit", e.from.ID,
			hoDispatch(e.from), hoEvent(EventWithdrawn))
		e.item(e.project, KindUnit, 0, "reopened unit", other.ID,
			hoDispatch(e.from), hoEvent(EventStarted), hoEvent(EventWithdrawn), hoEvent(EventReopened))
		now := e.f.clock.Now()
		e.wait(waitsEndedRow(waitsOpenRow(e.project, 0, WaitAnswer, other.ID, 0, "closed", now, e.from.ID),
			now.Add(time.Second), e.from.ID, "self", time.Time{}))
		from := e.from.ID
		open := pendingRow{ProjectID: e.project, Kind: PendingDecision, Question: "open", RaisedAt: now, RaisedBy: &from}
		if err := e.f.db.Create(&open).Error; err != nil {
			t.Fatalf("creating pending item: %v", err)
		}
		before := dbtest.Dump(t, e.f.db)
		e.f.clock.Advance(time.Minute)

		result, err := e.run(session.Session{})
		if err != nil {
			t.Fatalf("retiring: %v", err)
		}
		want := session.HandoverResult{Ended: 4}
		if result.AfterCommit != nil || !reflect.DeepEqual(result, want) {
			t.Errorf("result = %+v, want %+v without AfterCommit", result, want)
		}
		e.requireUnchanged(before)
	})

	for _, tc := range []struct {
		name  string
		setup func(e *hoEnv)
		want  string
	}{
		{
			name: "unfinished owned unit",
			setup: func(e *hoEnv) {
				e.item(e.project, KindUnit, 0, "running unit", e.from.ID, hoDispatch(e.by), hoEvent(EventStarted))
			},
			want: "owner of 1 unfinished items, assignee of 0 unfinished dispatched units, 0 open waits",
		},
		{
			name: "unfinished assigned unit",
			setup: func(e *hoEnv) {
				e.item(e.project, KindUnit, 0, "running unit", e.by.ID, hoDispatch(e.from), hoEvent(EventStarted))
			},
			want: "owner of 0 unfinished items, assignee of 1 unfinished dispatched units, 0 open waits",
		},
		{
			name: "open wait it recorded",
			setup: func(e *hoEnv) {
				unit := e.item(e.project, KindUnit, 0, "unit", 0)
				e.wait(waitsOpenRow(e.project, unit, WaitLoad, 0, 0, "load", e.f.clock.Now(), e.from.ID))
			},
			want: "owner of 0 unfinished items, assignee of 0 unfinished dispatched units, 1 open waits",
		},
		{
			name: "open wait asking it",
			setup: func(e *hoEnv) {
				e.wait(waitsOpenRow(e.project, 0, WaitAnswer, e.from.ID, 0, "question", e.f.clock.Now(), e.by.ID))
			},
			want: "owner of 0 unfinished items, assignee of 0 unfinished dispatched units, 1 open waits",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newHOEnv(t)
			tc.setup(e)
			before := dbtest.Dump(t, e.f.db)
			e.f.clock.Advance(time.Minute)

			_, err := e.run(session.Session{})
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr.Code != apperr.InvalidState {
				t.Fatalf("retiring error = %v, want invalid-state", err)
			}
			if !strings.Contains(appErr.Detail, tc.want) || !strings.Contains(appErr.Detail, "architect-a") ||
				!strings.Contains(appErr.Detail, "hand it over") {
				t.Errorf("detail = %q, want the session name, %q and a pointer to the hand-over", appErr.Detail, tc.want)
			}
			e.requireUnchanged(before)
		})
	}
}

// TestHandOverTransaction checks that a hand-over leaves nothing behind when
// the caller rolls back, and that after a commit AfterCommit wakes the ledger
// subscribers and the changes can be read.
func TestHandOverTransaction(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*hoEnv, ItemID) {
		e := newHOEnv(t)
		unit := e.item(e.project, KindUnit, 0, "unit", e.from.ID, hoDispatch(e.from), hoEvent(EventStarted))
		e.wait(waitsOpenRow(e.project, unit, WaitLoad, 0, 0, "load", e.f.clock.Now(), e.from.ID))
		e.f.clock.Advance(time.Minute)
		return e, unit
	}

	t.Run("rollback", func(t *testing.T) {
		t.Parallel()
		e, _ := setup(t)
		before := dbtest.Dump(t, e.f.db)
		errRollback := errors.New("roll back")
		var result session.HandoverResult
		err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			var err error
			if result, err = e.f.svc.HandOver(tx, e.from, e.to, e.by, e.f.clock.Now()); err != nil {
				return err
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("transaction error = %v, want the rollback error", err)
		}
		if result.Owned != 1 || result.Assigned != 1 || result.Waits != 1 {
			t.Fatalf("result inside the transaction = %+v, want one item, one unit and one wait", result)
		}
		e.requireUnchanged(before)
	})

	t.Run("commit", func(t *testing.T) {
		t.Parallel()
		e, unit := setup(t)
		updates := e.f.svc.Subscribe()
		seq := e.lastSeq()
		result, err := e.run(e.to)
		if err != nil {
			t.Fatalf("HandOver: %v", err)
		}
		if result.AfterCommit == nil {
			t.Fatal("AfterCommit is nil")
		}
		wtNoSignal(t, updates)
		result.AfterCommit()
		wtSignal(t, updates)

		events := e.events(unit)
		dispatched := events[len(events)-1]
		var kinds []string
		for _, change := range e.changes(seq) {
			if change.Item != unit {
				continue
			}
			kinds = append(kinds, change.Kind)
			if change.Kind == ChangeEvent && change.Ref != int64(dispatched.ID) {
				t.Errorf("event change ref = %d, want the hand-over event %d", change.Ref, dispatched.ID)
			}
		}
		if want := []string{ChangeItemUpdated, ChangeEvent}; !slices.Equal(kinds, want) {
			t.Errorf("changes of the unit = %v, want %v", kinds, want)
		}
	})
}
