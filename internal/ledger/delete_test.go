package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type dtWantMetric struct {
	name  string
	value float64
	at    time.Time
}

func dtDelete(t *testing.T, e *utEnv, as string, event EventID, reason string) toolResult {
	t.Helper()
	return e.f.call(t, as, "delete", map[string]any{"event": int64(event), "reason": reason})
}

func dtDecode(t *testing.T, res toolResult) ledgerDeleteOutput {
	t.Helper()
	if res.Status != 200 {
		t.Fatalf("delete status = %d, want 200; body = %s", res.Status, res.Body)
	}
	if res.Code != "" {
		t.Fatalf("delete returned code %q on success", res.Code)
	}
	var out ledgerDeleteOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding delete response %s: %v", res.Body, err)
	}
	return out
}

func dtRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("delete status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("delete error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("delete status = %d, want %d for code %q", res.Status, status, want)
	}
	var problem struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	return problem.Detail
}

func dtEvent(t *testing.T, e *utEnv, as string, ev newEvent) EventID {
	t.Helper()
	if as != "" {
		e.session(as)
	}
	return e.f.event(t, as, ev)
}

func dtEventRow(t *testing.T, e *utEnv, id EventID) eventRow {
	t.Helper()
	var rows []eventRow
	if err := e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		t.Fatalf("loading event %d: %v", id, err)
	}
	if len(rows) != 1 {
		t.Fatalf("event %d has %d rows, want 1", id, len(rows))
	}
	return rows[0]
}

func dtMetricsOf(t *testing.T, e *utEnv, item ItemID) []metricRow {
	t.Helper()
	var rows []metricRow
	if err := e.f.db.Where("item_id = ?", item).Order("at ASC, name ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading metrics of item %d: %v", item, err)
	}
	return rows
}

func dtEventMetrics(t *testing.T, e *utEnv, event EventID) []metricRow {
	t.Helper()
	var rows []metricRow
	if err := e.f.db.Where("event_id = ?", event).Order("name ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading metrics of event %d: %v", event, err)
	}
	return rows
}

func dtSegmentsOf(t *testing.T, e *utEnv, event EventID) []string {
	t.Helper()
	var rows []segmentCommitRow
	if err := e.f.db.Where("event_id = ?", event).Order(`"commit" ASC`).Find(&rows).Error; err != nil {
		t.Fatalf("loading segment commits of event %d: %v", event, err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Commit
	}
	return out
}

func dtMetricNamed(t *testing.T, rows []metricRow, name string) (metricRow, bool) {
	t.Helper()
	var found metricRow
	count := 0
	for _, m := range rows {
		if m.Name == name {
			found = m
			count++
		}
	}
	if count > 1 {
		t.Fatalf("metric %q appears %d times, want at most once", name, count)
	}
	return found, count == 1
}

func dtRequireDurations(t *testing.T, e *utEnv, item ItemID, want []dtWantMetric) []metricRow {
	t.Helper()
	all := dtMetricsOf(t, e, item)
	var got []metricRow
	for _, m := range all {
		if strings.Contains(m.Name, "..") {
			got = append(got, m)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("duration metrics for item %d = %+v, want %+v", item, got, want)
	}
	byName := make(map[string]metricRow, len(got))
	for _, m := range got {
		if _, exists := byName[m.Name]; exists {
			t.Fatalf("duplicate duration metric %q for item %d", m.Name, item)
		}
		byName[m.Name] = m
	}
	for _, w := range want {
		m, ok := byName[w.name]
		if !ok {
			t.Errorf("missing duration metric %q for item %d; got %+v", w.name, item, got)
			continue
		}
		if m.Value != w.value || !m.At.Equal(w.at) {
			t.Errorf("duration %q = {value:%v at:%v}, want {value:%v at:%v}", w.name, m.Value, m.At, w.value, w.at)
		}
		if m.EventID != nil || m.ItemID == nil || *m.ItemID != item || m.ProjectID != e.project {
			t.Errorf("duration %q link = {project:%d item:%v event:%v}, want project %d item %d and no event",
				w.name, m.ProjectID, m.ItemID, m.EventID, e.project, item)
		}
	}
	return all
}

func dtQueryItem(t *testing.T, e *utEnv, item ItemID) ledgerListItem {
	t.Helper()
	var out ledgerListItem
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		items, err := e.f.svc.loadItems(tx, item)
		if err != nil {
			return err
		}
		wired, err := e.f.svc.wireListItems(tx, items)
		if err != nil {
			return err
		}
		if len(wired) != 1 {
			return fmt.Errorf("query loaded %d items for %d", len(wired), item)
		}
		out = wired[0]
		return nil
	})
	if err != nil {
		t.Fatalf("querying item %d: %v", item, err)
	}
	return out
}

func dtRecordInput(t *testing.T, e *recEnv, as string, in ledgerRecordInput) EventID {
	t.Helper()
	out := recDecode(t, e.record(as, in))
	if len(out.Records) != 1 {
		t.Fatalf("record returned %d records, want 1", len(out.Records))
	}
	if out.Records[0].Duplicate {
		t.Fatalf("record returned duplicate for new event %s", in.Event)
	}
	return EventID(out.Records[0].EventID)
}

func dtRecDurationSummary(t *testing.T, e *recEnv, item ItemID) []string {
	t.Helper()
	var out []string
	for _, m := range e.metrics(item) {
		if strings.Contains(m.Name, "..") {
			out = append(out, fmt.Sprintf("%s=%v", m.Name, m.Value))
		}
	}
	sort.Strings(out)
	return out
}

func dtRecDelete(t *testing.T, e *recEnv, as string, event EventID) ledgerDeleteOutput {
	t.Helper()
	res := e.f.call(t, as, "delete", ledgerDeleteInput{Event: int64(event), Reason: "replanned by mistake"})
	return dtDecode(t, res)
}

// TestDeleteDurationsAfterBackfillAndReplan checks that deleting a replanned
// event keeps the durations that were written before it and does not add or
// drop a backfilled segment.
func TestDeleteDurationsAfterBackfillAndReplan(t *testing.T) {
	t.Parallel()

	t.Run("backfilled dispatch before existing dispatch", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		e.session("engineer-2")
		unit := e.item(KindUnit, 0, "unit", 0)

		e.f.clock.Advance(10 * time.Minute)
		first := dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-2",
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1", Before: recBefore(first),
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "engineer-1", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x",
		})
		want := []string{"created..dispatched=600"}
		before := dtRecDurationSummary(t, e, unit)
		if !reflect.DeepEqual(before, want) {
			t.Fatalf("durations before replan = %v, want %v", before, want)
		}
		e.f.clock.Advance(10 * time.Minute)
		replanned := dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "replan",
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecDelete(t, e, "engineer-1", replanned)
		if after := dtRecDurationSummary(t, e, unit); !reflect.DeepEqual(after, before) {
			t.Fatalf("durations after deleting replanned = %v, want %v", after, before)
		}
	})

	t.Run("backfilled reopen before second dispatch", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		e.session("engineer-2")
		unit := e.item(KindUnit, 0, "unit", 0)

		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1",
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventWithdrawn, Note: "stop",
		})
		e.f.clock.Advance(10 * time.Minute)
		second := dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-2",
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReopened, Note: "again", Before: recBefore(second),
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecordInput(t, e, "engineer-2", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x",
		})
		want := []string{"created..dispatched=600", "dispatched..started=1200", "dispatched..withdrawn=600"}
		before := dtRecDurationSummary(t, e, unit)
		if !reflect.DeepEqual(before, want) {
			t.Fatalf("durations before replan = %v, want %v", before, want)
		}
		e.f.clock.Advance(10 * time.Minute)
		replanned := dtRecordInput(t, e, "architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "replan",
		})
		e.f.clock.Advance(10 * time.Minute)
		dtRecDelete(t, e, "engineer-1", replanned)
		if after := dtRecDurationSummary(t, e, unit); !reflect.DeepEqual(after, before) {
			t.Fatalf("durations after deleting replanned = %v, want %v", after, before)
		}
	})
}

// TestDeleteUnit13Unit14ApprovalMistake covers the REQ-ledger-044 acceptance
// example: deleting an approval recorded by mistake restores unit 13 and makes
// unit 14's dependency unmet.
func TestDeleteUnit13Unit14ApprovalMistake(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	engineer := e.session("engineer-1")
	e.session("architect-a")
	unit13 := e.item(KindUnit, 0, "unit 13", 13)
	unit14 := e.item(KindUnit, 0, "unit 14", 14)
	e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")

	t1 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventDispatched, Assignee: engineer})
	t2 := e.f.clock.Now().Add(2 * time.Minute)
	e.f.clock.Advance(2 * time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit13, Event: EventStarted, Branch: "feature/13"})
	t3 := e.f.clock.Now().Add(3 * time.Minute)
	e.f.clock.Advance(3 * time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit13, Event: EventSubmitted, Commit: "abcdef1"})
	t4 := e.f.clock.Now().Add(4 * time.Minute)
	e.f.clock.Advance(4 * time.Minute)
	approved := dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})

	beforeMetrics := dtMetricsOf(t, e, unit13)
	if m, ok := dtMetricNamed(t, beforeMetrics, "submitted..approved"); !ok || m.Value != 240 || !m.At.Equal(t4) {
		t.Fatalf("submitted..approved before delete = %+v, %v; want 240 at %v", m, ok, t4)
	}
	deleteAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	baseline := e.lastSeq()

	res := dtDelete(t, e, "engineer-1", approved, "approved recorded by mistake")
	out := dtDecode(t, res)
	if out.Duplicate {
		t.Fatal("first delete returned duplicate = true, want false")
	}
	item := out.Item
	if item.ID != int64(unit13) || item.Status != EventSubmitted.Label() || !item.StatusAt.Equal(t3) {
		t.Errorf("deleted item = {id:%d status:%q status_at:%v}, want unit 13 at Submitted/%v", item.ID, item.Status, item.StatusAt, t3)
	}
	if item.Issue == nil || *item.Issue != "example/app#13" {
		t.Errorf("deleted item issue = %v, want example/app#13", item.Issue)
	}
	if item.Assignee == nil || *item.Assignee != "engineer-1" {
		t.Errorf("deleted item assignee = %v, want engineer-1", item.Assignee)
	}
	if item.Branch == nil || *item.Branch != "feature/13" {
		t.Errorf("deleted item branch = %v, want feature/13", item.Branch)
	}

	row := dtEventRow(t, e, approved)
	if row.DeletedAt == nil || !row.DeletedAt.Equal(deleteAt) {
		t.Errorf("approved deleted_at = %v, want %v", row.DeletedAt, deleteAt)
	}
	if row.DeletedBy == nil || *row.DeletedBy != engineer {
		t.Errorf("approved deleted_by = %v, want %d", row.DeletedBy, engineer)
	}
	if row.DeleteReason != "approved recorded by mistake" {
		t.Errorf("approved delete_reason = %q, want approved recorded by mistake", row.DeleteReason)
	}
	for _, ev := range e.events(unit13) {
		if ev.ID != approved && ev.DeletedAt != nil {
			t.Errorf("event %d was also deleted", ev.ID)
		}
	}

	dtRequireDurations(t, e, unit13, []dtWantMetric{
		{name: "created..dispatched", value: (1 * time.Minute).Seconds(), at: t1},
		{name: "dispatched..started", value: (2 * time.Minute).Seconds(), at: t2},
		{name: "started..submitted", value: (3 * time.Minute).Seconds(), at: t3},
	})

	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after delete = %+v, want event-deleted and dependency-unmet", changes)
	}
	wantData, err := json.Marshal(EventDeletedData{Event: EventApproved})
	if err != nil {
		t.Fatalf("encoding expected event-deleted data: %v", err)
	}
	if changes[0].Kind != ChangeEventDeleted || changes[0].Project != e.project ||
		changes[0].Item != unit13 || changes[0].Ref != int64(approved) ||
		!changes[0].At.Equal(deleteAt) || changes[0].By != engineer ||
		string(changes[0].Data) != string(wantData) {
		t.Errorf("first change = %+v, want event-deleted for event %d by engineer-1 at %v", changes[0], approved, deleteAt)
	}
	var depData DependencyData
	if depErr := json.Unmarshal(changes[1].Data, &depData); depErr != nil {
		t.Fatalf("decoding dependency change data %s: %v", changes[1].Data, depErr)
	}
	wantDep := DependencyData{Step: StepStart, CausedByItem: unit13, CausedByEvent: EventApproved, Deleted: true}
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Project != e.project ||
		changes[1].Item != unit14 || changes[1].Ref != 0 || changes[1].By != engineer || depData != wantDep {
		t.Errorf("second change = %+v data = %+v, want dependency-unmet for unit 14 with %+v", changes[1], depData, wantDep)
	}

	b, err := e.f.svc.loadBook(e.f.db, unit14)
	if err != nil {
		t.Fatalf("loading book for unit 14: %v", err)
	}
	d := derive(b, unit14)
	if len(d.Deps) != 1 || d.Deps[0].Met {
		t.Errorf("unit 14 dependencies after delete = %+v, want one unmet dependency", d.Deps)
	}
	if d.Blocked == nil || d.Blocked.Step != StepStart || !d.Blocked.Since.Equal(deleteAt) {
		t.Errorf("unit 14 blocked = %+v, want step start since %v", d.Blocked, deleteAt)
	}
}

// TestDeleteDependencyMetChange checks that deleting a returned event restores
// the dependency it broke and appends dependency-met with the deleted cause.
func TestDeleteDependencyMetChange(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("engineer-1")
	e.session("architect-a")
	target := e.item(KindUnit, 0, "target", 0)
	waiter := e.item(KindUnit, 0, "waiter", 0)
	e.dep(waiter, target, EventApproved, StepStart, "wait for approval")

	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: target, Event: EventApproved, Commit: "abcdef1"})
	e.f.clock.Advance(time.Minute)
	returned := dtEvent(t, e, "engineer-1", newEvent{Item: target, Event: EventReturned, Commit: "abcdef1", Note: "fix"})
	deleteAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	baseline := e.lastSeq()

	out := dtDecode(t, dtDelete(t, e, "architect-a", returned, "returned recorded by mistake"))
	if out.Duplicate || out.Item.ID != int64(target) || out.Item.Status != EventApproved.Label() {
		t.Errorf("delete returned item = %+v duplicate=%t, want approved", out.Item, out.Duplicate)
	}
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after delete = %+v, want event-deleted and dependency-met", changes)
	}
	if changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(returned) || !changes[0].At.Equal(deleteAt) {
		t.Errorf("first change = %+v, want event-deleted for event %d at %v", changes[0], returned, deleteAt)
	}
	var data DependencyData
	if err := json.Unmarshal(changes[1].Data, &data); err != nil {
		t.Fatalf("decoding dependency change data %s: %v", changes[1].Data, err)
	}
	want := DependencyData{Step: StepStart, CausedByItem: target, CausedByEvent: EventReturned, Deleted: true}
	if changes[1].Kind != ChangeDependencyMet || changes[1].Item != waiter || data != want {
		t.Errorf("second change = %+v data = %+v, want dependency-met for waiter %d with %+v", changes[1], data, waiter, want)
	}
	b, err := e.f.svc.loadBook(e.f.db, waiter)
	if err != nil {
		t.Fatalf("loading book for waiter: %v", err)
	}
	if d := derive(b, waiter); len(d.Deps) != 1 || !d.Deps[0].Met {
		t.Errorf("waiter dependencies after delete = %+v, want one met dependency", d.Deps)
	}
}

// TestDeleteWithdrawalCatchesUpChangesMadeWhileEnded checks that deleting a
// mistaken withdrawal appends dependency and child changes missed while the
// item was ended.
func TestDeleteWithdrawalCatchesUpChangesMadeWhileEnded(t *testing.T) {
	t.Parallel()

	t.Run("dependency becomes unmet", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		target := e.item(KindUnit, 0, "target", 13)
		waiter := e.item(KindUnit, 0, "waiter", 14)
		e.dep(waiter, target, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: target, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "engineer-1", newEvent{Item: waiter, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: target, Event: EventReturned, Commit: "abcdef1", Note: "fix"})
		e.f.clock.Advance(time.Minute)
		baseline := e.lastSeq()
		deleteAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)

		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != waiter || !changes[1].At.Equal(deleteAt) {
			t.Fatalf("changes after delete = %+v, want event-deleted and dependency-unmet for %d at %v", changes, waiter, deleteAt)
		}
		if out.Item.Blocked == nil || !out.Item.Blocked.Since.Equal(deleteAt) {
			t.Fatalf("delete response blocked = %+v, want blocked since restore time %v", out.Item.Blocked, deleteAt)
		}
		later := dtQueryItem(t, e, waiter)
		if later.Blocked == nil || !out.Item.Blocked.Since.Equal(later.Blocked.Since) {
			t.Errorf("blocked.since response = %v, later query blocked = %+v", out.Item.Blocked.Since, later.Blocked)
		}
	})

	t.Run("dependency becomes met", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		target := e.item(KindUnit, 0, "target", 13)
		waiter := e.item(KindUnit, 0, "waiter", 14)
		e.dep(waiter, target, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "engineer-1", newEvent{Item: waiter, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: target, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		baseline := e.lastSeq()

		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeDependencyMet || changes[1].Item != waiter {
			t.Fatalf("changes after delete = %+v, want event-deleted and dependency-met for %d", changes, waiter)
		}
		if out.Item.Blocked != nil {
			t.Errorf("delete response blocked = %+v, want nil", out.Item.Blocked)
		}
		b, err := e.f.svc.loadBook(e.f.db, waiter)
		if err != nil {
			t.Fatalf("loading book for waiter: %v", err)
		}
		if d := derive(b, waiter); len(d.Deps) != 1 || !d.Deps[0].Met {
			t.Errorf("waiter dependencies after delete = %+v, want one met dependency", d.Deps)
		}
	})

	t.Run("task children all ended becomes children-ended", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		task := e.item(KindTask, 0, "task", 0)
		unit := e.item(KindUnit, task, "unit", 1)

		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "architect-a", newEvent{Item: task, Event: EventWithdrawn, Note: "wrong"})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventCompleted, Note: "done"})
		e.f.clock.Advance(time.Minute)
		baseline := e.lastSeq()

		dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeChildrenEnded || changes[1].Item != task {
			t.Fatalf("changes after delete = %+v, want event-deleted and children-ended for task %d", changes, task)
		}
	})

	t.Run("unchanged during ended period adds nothing", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		target := e.item(KindUnit, 0, "target", 13)
		waiter := e.item(KindUnit, 0, "waiter", 14)
		e.dep(waiter, target, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: target, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "engineer-1", newEvent{Item: waiter, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		baseline := e.lastSeq()

		dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) {
			t.Fatalf("changes after delete = %+v, want only event-deleted for %d", changes, withdrawn)
		}
	})
}

// TestDeleteRestoreCatchesUpApprovalRecordedWhileEnded checks that either
// second deletion restoring unit 14 appends dependency-met from the approval
// recorded while it was ended, against the results saved when it first ended.
func TestDeleteRestoreCatchesUpApprovalRecordedWhileEnded(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"delete withdrawal then completed", "delete completed then withdrawal"} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newUTEnv(t)
			e.session("architect-a")
			e.session("engineer-1")
			unit13 := e.item(KindUnit, 0, "unit 13", 13)
			unit14 := e.item(KindUnit, 0, "unit 14", 14)
			e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")

			e.f.clock.Advance(time.Minute)
			withdrawn := dtEvent(t, e, "engineer-1", newEvent{Item: unit14, Event: EventWithdrawn, Note: "stop"})
			e.f.clock.Advance(time.Minute)
			dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})
			e.f.clock.Advance(time.Minute)
			completed := dtEvent(t, e, "engineer-1", newEvent{Item: unit14, Event: EventCompleted})

			first, second := withdrawn, completed
			secondEvent := EventCompleted
			if name == "delete completed then withdrawal" {
				first, second = completed, withdrawn
				secondEvent = EventWithdrawn
			}
			baseline := e.lastSeq()
			e.f.clock.Advance(time.Minute)
			dtDecode(t, dtDelete(t, e, "architect-a", first, "first event recorded by mistake"))
			firstChanges := e.changes(baseline)
			if len(firstChanges) != 1 || firstChanges[0].Kind != ChangeEventDeleted || firstChanges[0].Ref != int64(first) {
				t.Fatalf("first delete changes = %+v, want only event-deleted for %d", firstChanges, first)
			}
			if got := dtQueryItem(t, e, unit14).Status; got != secondEvent.Label() {
				t.Errorf("status after first delete = %q, want %q", got, secondEvent.Label())
			}

			baseline = e.lastSeq()
			restoreAt := e.f.clock.Now().Add(time.Minute)
			e.f.clock.Advance(time.Minute)
			out := dtDecode(t, dtDelete(t, e, "architect-a", second, "second event recorded by mistake"))
			changes := e.changes(baseline)
			if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(second) ||
				changes[1].Kind != ChangeDependencyMet || changes[1].Item != unit14 || !changes[1].At.Equal(restoreAt) {
				t.Fatalf("second delete changes = %+v, want event-deleted and dependency-met for %d at %v", changes, unit14, restoreAt)
			}
			var data DependencyData
			if err := json.Unmarshal(changes[1].Data, &data); err != nil {
				t.Fatalf("decoding dependency change data %s: %v", changes[1].Data, err)
			}
			want := DependencyData{Step: StepStart, CausedByItem: unit14, CausedByEvent: secondEvent, Deleted: true}
			if data != want {
				t.Errorf("dependency change data = %+v, want %+v", data, want)
			}
			if out.Item.Status != EventCreated.Label() {
				t.Errorf("status after restore = %q, want %q", out.Item.Status, EventCreated.Label())
			}
			if out.Item.Blocked != nil {
				t.Errorf("blocked after restore = %+v, want nil", out.Item.Blocked)
			}
			row := e.row(unit14)
			if row.EndedStartMet != nil || row.EndedBoardMet != nil || row.EndedChildrenEnded != nil {
				t.Errorf("ended results after restore = %v/%v/%v, want all nil",
					row.EndedStartMet, row.EndedBoardMet, row.EndedChildrenEnded)
			}
		})
	}
}

// TestDeleteRestoreUsesEndedResultsFromBeforeEndingWrite checks that the saved
// results come from before a write that ends an item together with its
// dependency target or with its task.
func TestDeleteRestoreUsesEndedResultsFromBeforeEndingWrite(t *testing.T) {
	t.Parallel()

	t.Run("dependency targets end in same write", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		targetStart := e.item(KindUnit, 0, "start target", 13)
		targetBoard := e.item(KindUnit, 0, "board target", 14)
		waiter := e.item(KindUnit, 0, "waiter", 15)
		e.dep(waiter, targetStart, EventApproved, StepStart, "wait for start")
		e.dep(waiter, targetBoard, EventApproved, StepBoard, "wait for board")

		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: targetStart, Event: EventApproved, Commit: "abcdef1"})
		dtEvent(t, e, "architect-a", newEvent{Item: targetBoard, Event: EventApproved, Commit: "abcdef2"})
		out := recDecode(t, e.f.call(t, "architect-a", "record", ledgerRecordInput{
			Items: []string{fmt.Sprint(targetStart), fmt.Sprint(targetBoard), fmt.Sprint(waiter)},
			Event: EventWithdrawn, Note: "stop",
		}))
		var waiterWithdrawn EventID
		for _, rec := range out.Records {
			if rec.Item.ID == int64(waiter) {
				waiterWithdrawn = EventID(rec.EventID)
			}
		}
		if waiterWithdrawn == 0 {
			t.Fatalf("record results = %+v, want waiter %d withdrawn", out.Records, waiter)
		}
		row := e.row(waiter)
		if row.EndedStartMet == nil || !*row.EndedStartMet ||
			row.EndedBoardMet == nil || !*row.EndedBoardMet {
			t.Fatalf("recorded results = start:%v board:%v, want both true", row.EndedStartMet, row.EndedBoardMet)
		}

		baseline := e.lastSeq()
		deleteAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		restored := dtDecode(t, dtDelete(t, e, "architect-a", waiterWithdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 3 {
			t.Fatalf("changes after restore = %+v, want event-deleted and two dependency-unmet", changes)
		}
		if changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(waiterWithdrawn) ||
			changes[0].Item != waiter || !changes[0].At.Equal(deleteAt) {
			t.Errorf("first change = %+v, want event-deleted for %d at %v", changes[0], waiterWithdrawn, deleteAt)
		}
		for i, step := range []Step{StepStart, StepBoard} {
			c := changes[i+1]
			var data DependencyData
			if err := json.Unmarshal(c.Data, &data); err != nil {
				t.Fatalf("decoding dependency change data %s: %v", c.Data, err)
			}
			want := DependencyData{Step: step, CausedByItem: waiter, CausedByEvent: EventWithdrawn, Deleted: true}
			if c.Kind != ChangeDependencyUnmet || c.Item != waiter || !c.At.Equal(deleteAt) || data != want {
				t.Errorf("dependency change %d = %+v data = %+v, want unmet for step %q with %+v", i, c, data, step, want)
			}
		}
		if restored.Item.Blocked == nil || restored.Item.Blocked.Step != StepStart ||
			!restored.Item.Blocked.Since.Equal(deleteAt) {
			t.Errorf("blocked after restore = %+v, want start since %v", restored.Item.Blocked, deleteAt)
		}
	})

	t.Run("task and unit end in same write", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		task := e.item(KindTask, 0, "task", 0)
		unit := e.item(KindUnit, task, "unit", 1)

		e.f.clock.Advance(time.Minute)
		out := recDecode(t, e.f.call(t, "architect-a", "record", ledgerRecordInput{
			Items: []string{fmt.Sprint(task), fmt.Sprint(unit)},
			Event: EventWithdrawn, Note: "stop",
		}))
		var taskWithdrawn EventID
		for _, rec := range out.Records {
			if rec.Item.ID == int64(task) {
				taskWithdrawn = EventID(rec.EventID)
			}
		}
		if taskWithdrawn == 0 {
			t.Fatalf("record results = %+v, want task %d withdrawn", out.Records, task)
		}
		row := e.row(task)
		if row.EndedChildrenEnded == nil || *row.EndedChildrenEnded {
			t.Fatalf("recorded children ended = %v, want false", row.EndedChildrenEnded)
		}

		baseline := e.lastSeq()
		deleteAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		restored := dtDecode(t, dtDelete(t, e, "architect-a", taskWithdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(taskWithdrawn) ||
			changes[1].Kind != ChangeChildrenEnded || changes[1].Item != task || !changes[1].At.Equal(deleteAt) {
			t.Fatalf("changes after restore = %+v, want event-deleted and children-ended for task %d at %v", changes, task, deleteAt)
		}
		if restored.Item.Status != EventCreated.Label() {
			t.Errorf("status after restore = %q, want %q", restored.Item.Status, EventCreated.Label())
		}
	})
}

// TestDeleteRestoreDoesNotRepeatCatchUp checks that restoring an item whose
// recorded results already match the state after the write appends no
// dependency change.
func TestDeleteRestoreDoesNotRepeatCatchUp(t *testing.T) {
	t.Parallel()

	t.Run("repeated dispatch after completion", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		engineer := e.session("engineer-1")
		unit13 := e.item(KindUnit, 0, "unit 13", 13)
		unit14 := e.item(KindUnit, 0, "unit 14", 14)
		e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		firstDispatch := dtEvent(t, e, "architect-a", newEvent{Item: unit14, Event: EventDispatched, Assignee: engineer})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit14, Event: EventCompleted})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit14, Event: EventDispatched, Assignee: engineer})
		baseline := e.lastSeq()
		restoreAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)

		out := dtDecode(t, dtDelete(t, e, "architect-a", firstDispatch, "dispatch recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(firstDispatch) || !changes[0].At.Equal(restoreAt) {
			t.Fatalf("changes after delete = %+v, want only event-deleted for %d at %v", changes, firstDispatch, restoreAt)
		}
		if out.Item.Status != EventDispatched.Label() {
			t.Errorf("status after restore = %q, want %q", out.Item.Status, EventDispatched.Label())
		}
		if out.Item.Blocked != nil {
			t.Errorf("blocked after restore = %+v, want nil", out.Item.Blocked)
		}
	})

	t.Run("delete reopen then withdrawal", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		unit13 := e.item(KindUnit, 0, "unit 13", 13)
		unit14 := e.item(KindUnit, 0, "unit 14", 14)
		e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "engineer-1", newEvent{Item: unit14, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		reopened := dtEvent(t, e, "architect-a", newEvent{Item: unit14, Event: EventReopened, Note: "again"})
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})

		baseline := e.lastSeq()
		e.f.clock.Advance(time.Minute)
		dtDecode(t, dtDelete(t, e, "architect-a", reopened, "reopen recorded by mistake"))
		firstChanges := e.changes(baseline)
		if len(firstChanges) != 1 || firstChanges[0].Kind != ChangeEventDeleted || firstChanges[0].Ref != int64(reopened) {
			t.Fatalf("delete reopen changes = %+v, want only event-deleted for %d", firstChanges, reopened)
		}
		row := e.row(unit14)
		if row.EndedStartMet == nil || !*row.EndedStartMet || row.EndedBoardMet == nil || !*row.EndedBoardMet {
			t.Errorf("recorded results while ended = %v/%v, want true/true", row.EndedStartMet, row.EndedBoardMet)
		}

		baseline = e.lastSeq()
		e.f.clock.Advance(time.Minute)
		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) {
			t.Fatalf("delete withdrawal changes = %+v, want only event-deleted for %d", changes, withdrawn)
		}
		if out.Item.Status != EventCreated.Label() {
			t.Errorf("status after restore = %q, want %q", out.Item.Status, EventCreated.Label())
		}
	})
}

// TestDeleteRestoreEndedCatchesUpLaterEdits checks dependency and child
// changes made while the item was ended are appended once when it is restored.
func TestDeleteRestoreEndedCatchesUpLaterEdits(t *testing.T) {
	t.Parallel()

	t.Run("approval deleted while ended", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		unit13 := e.item(KindUnit, 0, "unit 13", 13)
		unit14 := e.item(KindUnit, 0, "unit 14", 14)
		e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")

		e.f.clock.Advance(time.Minute)
		approved := dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "architect-a", newEvent{Item: unit14, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		dtDecode(t, dtDelete(t, e, "architect-a", approved, "approved recorded by mistake"))

		baseline := e.lastSeq()
		restoreAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != unit14 || !changes[1].At.Equal(restoreAt) {
			t.Fatalf("changes after restore = %+v, want event-deleted and dependency-unmet for %d at %v", changes, unit14, restoreAt)
		}
		if out.Item.Blocked == nil || out.Item.Blocked.Step != StepStart || !out.Item.Blocked.Since.Equal(restoreAt) {
			t.Errorf("blocked after restore = %+v, want start since %v", out.Item.Blocked, restoreAt)
		}
	})

	t.Run("dependency added while ended", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		unit13 := e.item(KindUnit, 0, "unit 13", 13)
		unit14 := e.item(KindUnit, 0, "unit 14", 14)

		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "architect-a", newEvent{Item: unit14, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		res := e.update("architect-a", map[string]any{
			"item": fmt.Sprint(unit14),
			"add_dependencies": []map[string]any{{
				"on": fmt.Sprint(unit13), "until": string(EventApproved), "blocks": string(StepStart), "reason": "wait",
			}},
		})
		utDecodeItem(t, res)

		baseline := e.lastSeq()
		restoreAt := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != unit14 || !changes[1].At.Equal(restoreAt) {
			t.Fatalf("changes after restore = %+v, want event-deleted and dependency-unmet for %d at %v", changes, unit14, restoreAt)
		}
		if out.Item.Blocked == nil || out.Item.Blocked.Step != StepStart || !out.Item.Blocked.Since.Equal(restoreAt) {
			t.Errorf("blocked after restore = %+v, want start since %v", out.Item.Blocked, restoreAt)
		}
	})

	t.Run("last active unit moved out while ended", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		task := e.item(KindTask, 0, "task", 0)
		doneUnit := e.item(KindUnit, task, "done", 1)
		activeUnit := e.item(KindUnit, task, "active", 2)
		dtEvent(t, e, "engineer-1", newEvent{Item: doneUnit, Event: EventCompleted})

		e.f.clock.Advance(time.Minute)
		withdrawn := dtEvent(t, e, "architect-a", newEvent{Item: task, Event: EventWithdrawn, Note: "stop"})
		e.f.clock.Advance(time.Minute)
		res := e.update("architect-a", map[string]any{
			"item":   fmt.Sprint(activeUnit),
			"parent": "",
		})
		utDecodeItem(t, res)

		baseline := e.lastSeq()
		e.f.clock.Advance(time.Minute)
		out := dtDecode(t, dtDelete(t, e, "architect-a", withdrawn, "withdrawal recorded by mistake"))
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(withdrawn) ||
			changes[1].Kind != ChangeChildrenEnded || changes[1].Item != task {
			t.Fatalf("changes after restore = %+v, want event-deleted and children-ended for task %d", changes, task)
		}
		if out.Item.Status != EventCreated.Label() {
			t.Errorf("status after restore = %q, want %q", out.Item.Status, EventCreated.Label())
		}
	})
}

// TestDeleteBoardedKeepsOtherSegmentCommits checks that deleting one boarding
// removes only that boarding's segment commits.
func TestDeleteBoardedKeepsOtherSegmentCommits(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	e.session("engineer-1")
	e.session("engineer-2")
	unit := e.item(KindUnit, 0, "unit", 0)

	e.f.clock.Advance(time.Minute)
	board1 := dtEvent(t, e, "engineer-1", newEvent{
		Item: unit, Event: EventBoarded, Commit: "c1c1c1c", Base: "b1b1b1b", Branch: "seg-1",
		Commits: []string{"c1c1c1c", "b1b1b1b"},
	})
	firstSegments := dtSegmentsOf(t, e, board1)
	if !reflect.DeepEqual(firstSegments, []string{"b1b1b1b", "c1c1c1c"}) {
		t.Fatalf("first boarding segments = %v, want [b1b1b1b c1c1c1c]", firstSegments)
	}
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventUnboarded, Note: "down"})
	e.f.clock.Advance(time.Minute)
	board2 := dtEvent(t, e, "engineer-2", newEvent{
		Item: unit, Event: EventBoarded, Commit: "c2c2c2c", Base: "b2b2b2b", Branch: "seg-2",
		Commits: []string{"c2c2c2c", "b2b2b2b"},
	})
	e.f.clock.Advance(time.Minute)

	dtDecode(t, dtDelete(t, e, "engineer-1", board2, "boarding recorded by mistake"))
	if got := dtSegmentsOf(t, e, board2); len(got) != 0 {
		t.Errorf("second boarding segments after delete = %v, want none", got)
	}
	if got := dtSegmentsOf(t, e, board1); !reflect.DeepEqual(got, firstSegments) {
		t.Errorf("first boarding segments after delete = %v, want %v", got, firstSegments)
	}
}

// TestDeleteRejectsCreatedAndServiceLanded covers REQ-ledger-046 and the rule
// that landings recorded by a session can be deleted while service landings
// cannot.
func TestDeleteRejectsCreatedAndServiceLanded(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	architect := e.session("architect-a")

	unit := e.item(KindUnit, 0, "unit", 12)
	created := e.events(unit)[0].ID
	serviceUnit := e.item(KindUnit, 0, "service landed", 13)
	serviceLanded := e.event(serviceUnit, newEvent{Item: serviceUnit, Event: EventLanded, Commit: "abcdef1"})
	sessionUnit := e.item(KindUnit, 0, "session landed", 14)
	sessionLanded := dtEvent(t, e, "engineer-1", newEvent{Item: sessionUnit, Event: EventLanded, Commit: "abcdef2"})

	baselineDump := dbtest.Dump(t, e.f.db)
	baselineSeq := e.lastSeq()

	detail := dtRequireError(t, dtDelete(t, e, "engineer-1", created, "wrong"), apperr.InvalidArgument)
	if !strings.Contains(detail, "created") || !strings.Contains(detail, "withdrawn") {
		t.Errorf("created delete detail = %q, want created and withdrawn", detail)
	}
	detail = dtRequireError(t, dtDelete(t, e, "engineer-1", serviceLanded, "wrong"), apperr.InvalidArgument)
	if !strings.Contains(detail, "service") || !strings.Contains(detail, "landing") {
		t.Errorf("service landing delete detail = %q, want service and landed explanation", detail)
	}
	if got := dbtest.Dump(t, e.f.db); got != baselineDump {
		t.Fatalf("rejected deletes changed the database\nbefore:\n%s\nafter:\n%s", baselineDump, got)
	}
	if got := e.lastSeq(); got != baselineSeq {
		t.Fatalf("rejected deletes appended changes up to %d, want %d", got, baselineSeq)
	}

	out := dtDecode(t, dtDelete(t, e, "architect-a", sessionLanded, "recorded by mistake"))
	if out.Duplicate || out.Item.ID != int64(sessionUnit) || out.Item.Status != EventCreated.Label() {
		t.Errorf("session landing delete = %+v duplicate=%t, want created item", out.Item, out.Duplicate)
	}
	row := dtEventRow(t, e, sessionLanded)
	if row.DeletedBy == nil || *row.DeletedBy != architect || row.DeleteReason != "recorded by mistake" {
		t.Errorf("session landing deleted_by/reason = %v/%q, want architect-a and recorded by mistake", row.DeletedBy, row.DeleteReason)
	}

	seq := e.lastSeq()
	out = dtDecode(t, dtDelete(t, e, "engineer-1", sessionLanded, "another reason"))
	if !out.Duplicate {
		t.Fatal("second delete of session landing returned duplicate = false, want true")
	}
	row = dtEventRow(t, e, sessionLanded)
	if row.DeletedBy == nil || *row.DeletedBy != architect || row.DeleteReason != "recorded by mistake" {
		t.Errorf("retried delete changed deleted_by/reason to %v/%q, want architect-a and recorded by mistake", row.DeletedBy, row.DeleteReason)
	}
	if got := e.lastSeq(); got != seq {
		t.Errorf("retried delete appended changes up to %d, want %d", got, seq)
	}
}

// TestDeleteAssignsCopiesFromRemainingEvents checks items.assignee and
// items.branch after deleting dispatches and branch-carrying starts.
func TestDeleteAssignsCopiesFromRemainingEvents(t *testing.T) {
	t.Parallel()

	t.Run("latest dispatch falls back", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("engineer-1")
		eng1 := e.session("engineer-1")
		eng2 := e.session("engineer-2")
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.clock.Advance(time.Minute)
		dispatch1 := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: eng1})
		e.f.clock.Advance(time.Minute)
		dispatch2 := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: eng2})
		if row := e.row(unit); row.Assignee == nil || *row.Assignee != eng2 {
			t.Fatalf("assignee before delete = %v, want engineer-2", row.Assignee)
		}

		out := dtDecode(t, dtDelete(t, e, "engineer-1", dispatch2, "dispatch wrong"))
		if out.Item.Assignee == nil || *out.Item.Assignee != "engineer-1" {
			t.Errorf("response assignee after deleting latest dispatch = %v, want engineer-1", out.Item.Assignee)
		}
		if row := e.row(unit); row.Assignee == nil || *row.Assignee != eng1 {
			t.Errorf("stored assignee after deleting latest dispatch = %v, want engineer-1", row.Assignee)
		}

		out = dtDecode(t, dtDelete(t, e, "engineer-1", dispatch1, "first dispatch also deleted"))
		if out.Item.Assignee != nil {
			t.Errorf("response assignee after deleting all dispatches = %v, want nil", out.Item.Assignee)
		}
		if row := e.row(unit); row.Assignee != nil {
			t.Errorf("stored assignee after deleting all dispatches = %v, want nil", row.Assignee)
		}
	})

	t.Run("only branch start clears branch", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.clock.Advance(time.Minute)
		started := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/only"})

		out := dtDecode(t, dtDelete(t, e, "engineer-1", started, "start recorded by mistake"))
		if out.Item.Branch != nil || out.Item.Status != EventCreated.Label() {
			t.Errorf("response after deleting only started = branch %v status %q, want nil and Created", out.Item.Branch, out.Item.Status)
		}
		if row := e.row(unit); row.Branch != "" {
			t.Errorf("stored branch after deleting only started = %q, want empty", row.Branch)
		}
	})

	t.Run("latest branch start falls back", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/one"})
		e.f.clock.Advance(time.Minute)
		started2 := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/two"})

		out := dtDecode(t, dtDelete(t, e, "engineer-1", started2, "second start wrong"))
		if out.Item.Branch == nil || *out.Item.Branch != "feature/one" {
			t.Errorf("response branch after deleting latest started = %v, want feature/one", out.Item.Branch)
		}
		if row := e.row(unit); row.Branch != "feature/one" {
			t.Errorf("stored branch after deleting latest started = %q, want feature/one", row.Branch)
		}
	})
}

// TestDeleteMergesAdjacentDurations checks that deleting a status event merges
// the two adjacent durations and keeps reported metrics without dots.
func TestDeleteMergesAdjacentDurations(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	engineer := e.session("engineer-1")
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)

	t1 := e.f.clock.Now().Add(2 * time.Minute)
	e.f.clock.Advance(2 * time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	t2 := e.f.clock.Now().Add(3 * time.Minute)
	e.f.clock.Advance(3 * time.Minute)
	started := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	t3 := e.f.clock.Now().Add(5 * time.Minute)
	e.f.clock.Advance(5 * time.Minute)
	submitted := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})
	t4 := e.f.clock.Now().Add(7 * time.Minute)
	e.f.clock.Advance(7 * time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "abcdef1"})
	dtRequireDurations(t, e, unit, []dtWantMetric{
		{name: "created..dispatched", value: (2 * time.Minute).Seconds(), at: t1},
		{name: "dispatched..started", value: (3 * time.Minute).Seconds(), at: t2},
		{name: "started..submitted", value: (5 * time.Minute).Seconds(), at: t3},
		{name: "submitted..approved", value: (7 * time.Minute).Seconds(), at: t4},
	})

	itemID := unit
	submittedID := submitted
	reported := metricRow{ProjectID: e.project, ItemID: &itemID, EventID: &submittedID, Name: "tokens", Value: 1234, At: t3}
	custom := metricRow{ProjectID: e.project, ItemID: &itemID, Name: "custom", Value: 7, At: t3}
	if err := e.f.db.Create(&reported).Error; err != nil {
		t.Fatalf("creating reported metric: %v", err)
	}
	if err := e.f.db.Create(&custom).Error; err != nil {
		t.Fatalf("creating custom metric: %v", err)
	}
	beforeRows := e.events(unit)
	deleteAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	baseline := e.lastSeq()

	out := dtDecode(t, dtDelete(t, e, "engineer-1", started, "start recorded by mistake"))
	if out.Duplicate || out.Item.Status != EventApproved.Label() || out.Item.Branch != nil {
		t.Errorf("delete started response = %+v, want approved with no branch", out.Item)
	}

	afterRows := e.events(unit)
	if len(afterRows) != len(beforeRows) {
		t.Fatalf("event count after delete = %d, want %d", len(afterRows), len(beforeRows))
	}
	for i := range beforeRows {
		if afterRows[i].ID != beforeRows[i].ID || afterRows[i].Position != beforeRows[i].Position || afterRows[i].Event != beforeRows[i].Event {
			t.Errorf("event row %d changed from %+v to %+v", i, beforeRows[i], afterRows[i])
		}
		if afterRows[i].ID == started {
			if afterRows[i].DeletedAt == nil || !afterRows[i].DeletedAt.Equal(deleteAt) {
				t.Errorf("started deleted_at = %v, want %v", afterRows[i].DeletedAt, deleteAt)
			}
		} else if afterRows[i].DeletedAt != nil {
			t.Errorf("event %d was deleted, want only %d", afterRows[i].ID, started)
		}
	}

	allMetrics := dtRequireDurations(t, e, unit, []dtWantMetric{
		{name: "created..dispatched", value: (2 * time.Minute).Seconds(), at: t1},
		{name: "dispatched..submitted", value: (8 * time.Minute).Seconds(), at: t3},
		{name: "submitted..approved", value: (7 * time.Minute).Seconds(), at: t4},
	})
	if len(allMetrics) != 5 {
		t.Fatalf("metric count after delete = %d, want 5: %+v", len(allMetrics), allMetrics)
	}
	if m, ok := dtMetricNamed(t, allMetrics, "tokens"); !ok || m.Value != 1234 || !m.At.Equal(t3) {
		t.Errorf("tokens metric after delete = %+v, %v; want 1234 at %v", m, ok, t3)
	}
	if m, ok := dtMetricNamed(t, allMetrics, "custom"); !ok || m.Value != 7 || !m.At.Equal(t3) {
		t.Errorf("custom metric after delete = %+v, %v; want 7 at %v", m, ok, t3)
	}

	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(started) ||
		!changes[0].At.Equal(deleteAt) || changes[0].By != engineer || changes[0].Item != unit {
		t.Fatalf("changes after delete = %+v, want one event-deleted for event %d", changes, started)
	}
	var deletedData EventDeletedData
	if err := json.Unmarshal(changes[0].Data, &deletedData); err != nil {
		t.Fatalf("decoding event-deleted data %s: %v", changes[0].Data, err)
	}
	if deletedData.Event != EventStarted {
		t.Errorf("event-deleted data event = %q, want started", deletedData.Event)
	}
}

// TestDeleteBoardedRemovesMetricsAndSegments checks that deleting a boarded
// event removes its reported metrics and segment commits and recomputes the
// item's durations.
func TestDeleteBoardedRemovesMetricsAndSegments(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	engineer := e.session("engineer-1")
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)

	t1 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	t2 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	t3 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})
	t4 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	approved := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "abcdef1"})
	t5 := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	boarded := dtEvent(t, e, "engineer-1", newEvent{
		Item: unit, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "seg",
		Commits: []string{"abcdef1", "1234567", "abcdef1"},
	})
	if segments := dtSegmentsOf(t, e, boarded); !reflect.DeepEqual(segments, []string{"1234567", "abcdef1"}) {
		t.Fatalf("segment commits before delete = %v, want [1234567 abcdef1]", segments)
	}

	itemID := unit
	boardedID := boarded
	approvedID := approved
	reported := metricRow{ProjectID: e.project, ItemID: &itemID, EventID: &boardedID, Name: "tokens", Value: 42, At: t5}
	kept := metricRow{ProjectID: e.project, ItemID: &itemID, EventID: &approvedID, Name: "approved-metric", Value: 5, At: t4}
	if err := e.f.db.Create(&reported).Error; err != nil {
		t.Fatalf("creating reported metric: %v", err)
	}
	if err := e.f.db.Create(&kept).Error; err != nil {
		t.Fatalf("creating kept metric: %v", err)
	}
	deleteAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	baseline := e.lastSeq()

	out := dtDecode(t, dtDelete(t, e, "engineer-1", boarded, "boarding recorded by mistake"))
	if out.Duplicate || out.Item.ID != int64(unit) || out.Item.Status != EventApproved.Label() {
		t.Errorf("delete boarded item = %+v, want unit %d at Approved", out.Item, unit)
	}
	if out.Item.Branch == nil || *out.Item.Branch != "feature/x" {
		t.Errorf("delete boarded branch = %v, want feature/x", out.Item.Branch)
	}
	row := dtEventRow(t, e, boarded)
	if row.DeletedAt == nil || !row.DeletedAt.Equal(deleteAt) || row.DeletedBy == nil || *row.DeletedBy != engineer ||
		row.DeleteReason != "boarding recorded by mistake" {
		t.Errorf("boarded row deletion fields = %+v, want deleted at %v by engineer-1", row, deleteAt)
	}
	if segments := dtSegmentsOf(t, e, boarded); len(segments) != 0 {
		t.Errorf("segment commits after delete = %v, want none", segments)
	}
	if metrics := dtEventMetrics(t, e, boarded); len(metrics) != 0 {
		t.Errorf("event metrics after delete = %+v, want none", metrics)
	}

	allMetrics := dtRequireDurations(t, e, unit, []dtWantMetric{
		{name: "created..dispatched", value: (1 * time.Minute).Seconds(), at: t1},
		{name: "dispatched..started", value: (1 * time.Minute).Seconds(), at: t2},
		{name: "started..submitted", value: (1 * time.Minute).Seconds(), at: t3},
		{name: "submitted..approved", value: (1 * time.Minute).Seconds(), at: t4},
	})
	if len(allMetrics) != 5 {
		t.Fatalf("metric count after delete = %d, want 5: %+v", len(allMetrics), allMetrics)
	}
	if m, ok := dtMetricNamed(t, allMetrics, "approved-metric"); !ok || m.Value != 5 || !m.At.Equal(t4) {
		t.Errorf("approved-metric after delete = %+v, %v; want 5 at %v", m, ok, t4)
	}

	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(boarded) ||
		changes[0].Item != unit || changes[0].By != engineer || !changes[0].At.Equal(deleteAt) {
		t.Fatalf("changes after delete = %+v, want one event-deleted for boarded event %d", changes, boarded)
	}
	var deletedData EventDeletedData
	if err := json.Unmarshal(changes[0].Data, &deletedData); err != nil {
		t.Fatalf("decoding event-deleted data %s: %v", changes[0].Data, err)
	}
	if deletedData.Event != EventBoarded {
		t.Errorf("event-deleted data event = %q, want boarded", deletedData.Event)
	}
}

// TestDeleteKeepsOriginalChangeAndDuplicateRetry checks that the original
// event change stays, and that retrying a delete changes neither the recorded
// reason nor the change stream.
func TestDeleteKeepsOriginalChangeAndDuplicateRetry(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	engineer := e.session("engineer-1")
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)

	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	e.f.clock.Advance(time.Minute)
	submitted := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})

	beforeChanges := e.changes(0)
	var original Change
	found := false
	for _, c := range beforeChanges {
		if c.Kind == ChangeEvent && c.Ref == int64(submitted) {
			original = c
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("event change for submitted event %d not found in %+v", submitted, beforeChanges)
	}
	beforeCount := len(beforeChanges)
	deleteAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)

	first := dtDecode(t, dtDelete(t, e, "engineer-1", submitted, "submission wrong"))
	if first.Duplicate || first.Item.Status != EventStarted.Label() {
		t.Errorf("first delete response = item %+v duplicate=%t, want started and not duplicate", first.Item, first.Duplicate)
	}
	afterFirst := e.changes(0)
	if len(afterFirst) != beforeCount+1 {
		t.Fatalf("change count after first delete = %d, want %d", len(afterFirst), beforeCount+1)
	}
	kept := false
	for _, c := range afterFirst {
		if c.Seq == original.Seq {
			kept = true
			if !reflect.DeepEqual(c, original) {
				t.Errorf("original event change changed: before %+v after %+v", original, c)
			}
			break
		}
	}
	if !kept {
		t.Errorf("original event change with seq %d is missing after delete", original.Seq)
	}
	last := afterFirst[len(afterFirst)-1]
	if last.Kind != ChangeEventDeleted || last.Ref != int64(submitted) || !last.At.Equal(deleteAt) || last.By != engineer {
		t.Errorf("delete change = %+v, want event-deleted for event %d by engineer-1 at %v", last, submitted, deleteAt)
	}
	seqAfterFirst := e.lastSeq()

	e.f.clock.Advance(5 * time.Minute)
	second := dtDecode(t, dtDelete(t, e, "architect-a", submitted, "another reason"))
	if !second.Duplicate {
		t.Fatal("second delete returned duplicate = false, want true")
	}
	firstJSON, err := json.Marshal(first.Item)
	if err != nil {
		t.Fatalf("encoding first item: %v", err)
	}
	secondJSON, err := json.Marshal(second.Item)
	if err != nil {
		t.Fatalf("encoding second item: %v", err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Errorf("duplicate delete item JSON = %s, want %s", secondJSON, firstJSON)
	}
	row := dtEventRow(t, e, submitted)
	if row.DeleteReason != "submission wrong" || row.DeletedBy == nil || *row.DeletedBy != engineer ||
		row.DeletedAt == nil || !row.DeletedAt.Equal(deleteAt) {
		t.Errorf("retried delete changed row to reason %q by %v at %v, want submission wrong by engineer-1 at %v",
			row.DeleteReason, row.DeletedBy, row.DeletedAt, deleteAt)
	}
	if got := e.lastSeq(); got != seqAfterFirst {
		t.Errorf("retried delete appended changes up to %d, want %d", got, seqAfterFirst)
	}
	if got := len(e.changes(0)); got != beforeCount+1 {
		t.Errorf("change count after retried delete = %d, want %d", got, beforeCount+1)
	}
}

// TestDeleteDoesNotMovePositionsAndBackfillShiftsDeletedEvent checks that
// deletion leaves positions alone and a later backfill still shifts the deleted
// event.
func TestDeleteDoesNotMovePositionsAndBackfillShiftsDeletedEvent(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)

	e.f.clock.Advance(time.Minute)
	dispatched := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventDispatched})
	e.f.clock.Advance(time.Minute)
	started := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	e.f.clock.Advance(time.Minute)
	submitted := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})

	before := e.events(unit)
	beforePositions := make(map[EventID]int, len(before))
	for _, row := range before {
		beforePositions[row.ID] = row.Position
	}
	dtDecode(t, dtDelete(t, e, "engineer-1", started, "start recorded by mistake"))
	afterDelete := e.events(unit)
	if len(afterDelete) != len(before) {
		t.Fatalf("event count after delete = %d, want %d", len(afterDelete), len(before))
	}
	for _, row := range afterDelete {
		if row.Position != beforePositions[row.ID] {
			t.Errorf("event %d position after delete = %d, want %d", row.ID, row.Position, beforePositions[row.ID])
		}
	}

	e.f.clock.Advance(time.Minute)
	backfilled := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventReplanned, Note: "replan", Before: dispatched})
	rows := e.events(unit)
	wantIDs := []EventID{before[0].ID, backfilled, dispatched, started, submitted}
	wantPositions := []int{1, 2, 3, 4, 5}
	if len(rows) != len(wantIDs) {
		t.Fatalf("event count after backfill = %d, want %d: %+v", len(rows), len(wantIDs), rows)
	}
	for i := range rows {
		if rows[i].ID != wantIDs[i] || rows[i].Position != wantPositions[i] {
			t.Errorf("row %d = {id:%d position:%d}, want {id:%d position:%d}", i, rows[i].ID, rows[i].Position, wantIDs[i], wantPositions[i])
		}
	}
	if !rows[1].Backfilled {
		t.Errorf("replanned event backfilled = false, want true")
	}
	if rows[3].ID != started || rows[3].Position != 4 || rows[3].DeletedAt == nil {
		t.Errorf("deleted started row after backfill = %+v, want position 4 and deleted", rows[3])
	}
}

// TestDeleteWakesLanding checks that deleting an event marks the write state
// for the landing worker to be woken; a duplicate delete does not.
func TestDeleteWakesLanding(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	e.f.clock.Advance(time.Minute)
	submitted := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})
	ctx := withSession(t.Context(), "engineer-1")

	var wake, changed bool
	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		w := &writer{s: e.f.svc, tx: tx, at: e.f.clock.Now(), state: newWriteState()}
		if err := w.require(ctx); err != nil {
			return err
		}
		if _, _, err := e.f.svc.deleteEventInTx(w, ledgerDeleteInput{Event: int64(submitted), Reason: "submission recorded by mistake"}); err != nil {
			return err
		}
		ws := w.st()
		wake, changed = ws.wakeLanding, ws.changedAny
		return nil
	})
	if err != nil {
		t.Fatalf("deleting event in transaction: %v", err)
	}
	if !wake {
		t.Error("deleting event left wakeLanding false, want true")
	}
	if !changed {
		t.Error("deleting event left changedAny false, want true")
	}

	e.f.clock.Advance(time.Minute)
	err = dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		w := &writer{s: e.f.svc, tx: tx, at: e.f.clock.Now(), state: newWriteState()}
		if requireErr := w.require(ctx); requireErr != nil {
			return requireErr
		}
		_, duplicate, deleteErr := e.f.svc.deleteEventInTx(w, ledgerDeleteInput{Event: int64(submitted), Reason: "another reason"})
		if deleteErr != nil {
			return deleteErr
		}
		if !duplicate {
			return fmt.Errorf("duplicate delete = false, want true")
		}
		ws := w.st()
		if ws.wakeLanding || ws.changedAny {
			return fmt.Errorf("duplicate delete set wakeLanding=%t changedAny=%t, want false false", ws.wakeLanding, ws.changedAny)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retrying delete in transaction: %v", err)
	}
}

// TestDeleteValidation checks parameter errors, missing events and session
// errors, and that none of them change the database.
func TestDeleteValidation(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	e.f.clock.Advance(time.Minute)
	submitted := dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})

	baselineDump := dbtest.Dump(t, e.f.db)
	baselineSeq := e.lastSeq()
	cases := []struct {
		name      string
		as        string
		args      any
		want      apperr.Code
		detailHas []string
	}{
		{
			name:      "missing event",
			args:      map[string]any{"reason": "wrong"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"event"},
		},
		{
			name:      "zero event",
			args:      map[string]any{"event": 0, "reason": "wrong"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"event"},
		},
		{
			name:      "negative event",
			args:      map[string]any{"event": -5, "reason": "wrong"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"event"},
		},
		{
			name:      "missing reason",
			args:      map[string]any{"event": int64(submitted)},
			want:      apperr.InvalidArgument,
			detailHas: []string{"reason"},
		},
		{
			name:      "blank reason",
			args:      map[string]any{"event": int64(submitted), "reason": " \t\n"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"reason"},
		},
		{
			name:      "unknown event",
			args:      map[string]any{"event": 999999, "reason": "wrong"},
			want:      apperr.NotFound,
			detailHas: []string{"999999"},
		},
		{
			name: "unknown top-level field",
			args: map[string]any{"event": int64(submitted), "reason": "wrong", "bogus": true},
			want: apperr.InvalidArgument,
		},
		{
			name: "unregistered session",
			as:   "ghost",
			args: map[string]any{"event": int64(submitted), "reason": "wrong"},
			want: apperr.NotRegistered,
		},
		{
			name: "missing session",
			as:   "",
			args: map[string]any{"event": int64(submitted), "reason": "wrong"},
			want: apperr.NoSessionKey,
		},
	}
	for _, tc := range cases {
		as := tc.as
		if as == "" && tc.name != "missing session" {
			as = "engineer-1"
		}
		res := e.f.call(t, as, "delete", tc.args)
		detail := dtRequireError(t, res, tc.want)
		for _, want := range tc.detailHas {
			if !strings.Contains(detail, want) {
				t.Errorf("%s: detail %q does not contain %q", tc.name, detail, want)
			}
		}
	}
	if got := dbtest.Dump(t, e.f.db); got != baselineDump {
		t.Fatalf("failed deletes changed the database\nbefore:\n%s\nafter:\n%s", baselineDump, got)
	}
	if got := e.lastSeq(); got != baselineSeq {
		t.Fatalf("failed deletes appended changes up to %d, want %d", got, baselineSeq)
	}
}

// TestDeleteResponseShape checks the delete response envelope and item fields.
func TestDeleteResponseShape(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	engineer := e.session("engineer-1")
	task := e.item(KindTask, 0, "task", 0)
	unit := e.item(KindUnit, task, "unit", 12)
	if err := e.f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", owner).Error; err != nil {
		t.Fatalf("setting item owner: %v", err)
	}
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	startedAt := e.f.clock.Now().Add(time.Minute)
	e.f.clock.Advance(time.Minute)
	dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/12"})
	e.f.clock.Advance(time.Minute)
	approved := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "abcdef1"})

	res := dtDelete(t, e, "engineer-1", approved, "approved recorded by mistake")
	out := dtDecode(t, res)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding delete response object %s: %v", res.Body, err)
	}
	if len(raw) != 2 {
		t.Errorf("delete response has %d top-level fields, want 2: %s", len(raw), res.Body)
	}
	for _, key := range []string{"item", "duplicate"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("delete response lacks field %q: %s", key, res.Body)
		}
	}
	var itemRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw["item"], &itemRaw); err != nil {
		t.Fatalf("decoding delete response item %s: %v", raw["item"], err)
	}
	wantKeys := []string{"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked"}
	if len(itemRaw) != len(wantKeys) {
		t.Errorf("delete response item has %d fields, want %d: %s", len(itemRaw), len(wantKeys), raw["item"])
	}
	for _, key := range wantKeys {
		if _, ok := itemRaw[key]; !ok {
			t.Errorf("delete response item lacks field %q: %s", key, raw["item"])
		}
	}
	item := out.Item
	if out.Duplicate || item.ID != int64(unit) || item.Kind != KindUnit || item.Title != "unit" {
		t.Errorf("response item = %+v duplicate=%t, want unit %d", item, out.Duplicate, unit)
	}
	if item.Issue == nil || *item.Issue != "example/app#12" {
		t.Errorf("response issue = %v, want example/app#12", item.Issue)
	}
	if item.Parent == nil || *item.Parent != int64(task) {
		t.Errorf("response parent = %v, want %d", item.Parent, task)
	}
	if item.Owner == nil || *item.Owner != "architect-a" {
		t.Errorf("response owner = %v, want architect-a", item.Owner)
	}
	if item.Assignee == nil || *item.Assignee != "engineer-1" {
		t.Errorf("response assignee = %v, want engineer-1", item.Assignee)
	}
	if item.Branch == nil || *item.Branch != "feature/12" {
		t.Errorf("response branch = %v, want feature/12", item.Branch)
	}
	if item.Status != EventStarted.Label() || !item.StatusAt.Equal(startedAt) {
		t.Errorf("response status = %q at %v, want %q at %v", item.Status, item.StatusAt, EventStarted.Label(), startedAt)
	}
	if item.Blocked != nil {
		t.Errorf("response blocked = %+v, want nil", item.Blocked)
	}
}

// TestDeleteFailEachWrite checks that every failed write inside a delete rolls
// the whole call back, and that a retry completes the deletion.
func TestDeleteFailEachWrite(t *testing.T) {
	t.Parallel()

	t.Run("approval with dependency", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("engineer-1")
		e.session("architect-a")
		unit13 := e.item(KindUnit, 0, "unit 13", 13)
		unit14 := e.item(KindUnit, 0, "unit 14", 14)
		e.dep(unit14, unit13, EventApproved, StepStart, "wait for approval")
		t1 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventDispatched})
		t2 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit13, Event: EventStarted, Branch: "feature/13"})
		t3 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit13, Event: EventSubmitted, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		approved := dtEvent(t, e, "architect-a", newEvent{Item: unit13, Event: EventApproved, Commit: "abcdef1"})
		baseline := e.lastSeq()
		args := map[string]any{"event": int64(approved), "reason": "approved recorded by mistake"}

		do := func() error {
			res := e.f.call(t, "engineer-1", "delete", args)
			if res.Status < 200 || res.Status >= 300 {
				return fmt.Errorf("delete status %d code %q", res.Status, res.Code)
			}
			return nil
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

		row := dtEventRow(t, e, approved)
		if row.DeletedAt == nil || row.DeleteReason != "approved recorded by mistake" {
			t.Fatalf("approved event after FailEachWrite = %+v, want deleted", row)
		}
		items, err := e.f.svc.loadItems(e.f.db, unit13)
		if err != nil {
			t.Fatalf("loading unit 13 after FailEachWrite: %v", err)
		}
		if len(items) != 1 || items[0].Status != EventSubmitted {
			t.Errorf("unit 13 after FailEachWrite = %+v, want submitted", items)
		}
		dtRequireDurations(t, e, unit13, []dtWantMetric{
			{name: "created..dispatched", value: 60, at: t1},
			{name: "dispatched..started", value: 60, at: t2},
			{name: "started..submitted", value: 60, at: t3},
		})
		changes := e.changes(baseline)
		if len(changes) != 2 || changes[0].Kind != ChangeEventDeleted || changes[1].Kind != ChangeDependencyUnmet {
			t.Fatalf("changes after FailEachWrite = %+v, want event-deleted and dependency-unmet", changes)
		}
	})

	t.Run("boarded with metrics and segments", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("engineer-1")
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 0)
		t1 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched})
		t2 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
		t3 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abcdef1"})
		t4 := e.f.clock.Now().Add(time.Minute)
		e.f.clock.Advance(time.Minute)
		dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "abcdef1"})
		e.f.clock.Advance(time.Minute)
		boarded := dtEvent(t, e, "engineer-1", newEvent{
			Item: unit, Event: EventBoarded, Commit: "abcdef1", Base: "1234567", Branch: "seg",
			Commits: []string{"abcdef1", "1234567"},
		})
		itemID := unit
		eventID := boarded
		if err := e.f.db.Create(&metricRow{
			ProjectID: e.project, ItemID: &itemID, EventID: &eventID, Name: "tokens", Value: 9, At: e.f.clock.Now(),
		}).Error; err != nil {
			t.Fatalf("creating reported metric: %v", err)
		}
		baseline := e.lastSeq()
		args := map[string]any{"event": int64(boarded), "reason": "boarding recorded by mistake"}

		do := func() error {
			res := e.f.call(t, "engineer-1", "delete", args)
			if res.Status < 200 || res.Status >= 300 {
				return fmt.Errorf("delete status %d code %q", res.Status, res.Code)
			}
			return nil
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

		row := dtEventRow(t, e, boarded)
		if row.DeletedAt == nil || row.DeleteReason != "boarding recorded by mistake" {
			t.Fatalf("boarded event after FailEachWrite = %+v, want deleted", row)
		}
		if segments := dtSegmentsOf(t, e, boarded); len(segments) != 0 {
			t.Errorf("segment commits after FailEachWrite = %v, want none", segments)
		}
		all := dtRequireDurations(t, e, unit, []dtWantMetric{
			{name: "created..dispatched", value: 60, at: t1},
			{name: "dispatched..started", value: 60, at: t2},
			{name: "started..submitted", value: 60, at: t3},
			{name: "submitted..approved", value: 60, at: t4},
		})
		if m, ok := dtMetricNamed(t, all, "tokens"); ok {
			t.Errorf("tokens metric after FailEachWrite = %+v, want gone", m)
		}
		items, err := e.f.svc.loadItems(e.f.db, unit)
		if err != nil {
			t.Fatalf("loading unit after FailEachWrite: %v", err)
		}
		if len(items) != 1 || items[0].Status != EventApproved {
			t.Errorf("unit after FailEachWrite = %+v, want approved", items)
		}
		changes := e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != int64(boarded) {
			t.Fatalf("changes after FailEachWrite = %+v, want one event-deleted for boarded", changes)
		}
	})
}

// TestDeleteResponseInWriteTransaction checks the delete response is computed
// after changes in the same write transaction.
func TestDeleteResponseInWriteTransaction(t *testing.T) {
	t.Parallel()

	t.Run("query failure after commit", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 41)
		e.f.clock.Advance(time.Minute)
		dispatched := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched})
		e.f.clock.Advance(time.Minute)
		var armed, failed atomic.Bool
		armed.Store(true)
		utWatchReadQueries(t, e.f.db, func(tx *gorm.DB) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			failed.Store(true)
			tx.AddError(errors.New("injected post-commit read failure"))
		})

		res := dtDelete(t, e, "architect-a", dispatched, "dispatch recorded by mistake")
		armed.Store(false)
		out := dtDecode(t, res)
		if out.Item.ID != int64(unit) || out.Item.Status != EventCreated.Label() {
			t.Errorf("deleted item = {id:%d status:%q}, want unit %d at %q", out.Item.ID, out.Item.Status, unit, EventCreated.Label())
		}
		if failed.Load() {
			t.Error("delete read after its write transaction")
		}
		row := dtEventRow(t, e, dispatched)
		if row.DeletedAt == nil || row.DeleteReason != "dispatch recorded by mistake" {
			t.Fatalf("dispatched row = %+v, want deleted with reason", row)
		}
	})

	t.Run("concurrent title change after commit", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "original title", 0)
		e.f.clock.Advance(time.Minute)
		dispatched := dtEvent(t, e, "architect-a", newEvent{Item: unit, Event: EventDispatched})
		e.f.clock.Advance(time.Minute)
		sqlDB, err := e.f.db.DB()
		if err != nil {
			t.Fatalf("opening connection pool: %v", err)
		}
		var armed, changed atomic.Bool
		armed.Store(true)
		utWatchReadQueries(t, e.f.db, func(tx *gorm.DB) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			if _, execErr := sqlDB.ExecContext(t.Context(), "UPDATE items SET title = ? WHERE id = ?", "other title", unit); execErr != nil {
				tx.AddError(fmt.Errorf("updating title from another session: %w", execErr))
				return
			}
			changed.Store(true)
		})

		res := dtDelete(t, e, "architect-a", dispatched, "dispatch recorded by mistake")
		armed.Store(false)
		out := dtDecode(t, res)
		if out.Item.Title != "original title" {
			t.Errorf("deleted item title = %q, want original title", out.Item.Title)
		}
		if changed.Load() {
			t.Error("another session changed the title before the response was computed")
		}
		if row := dtEventRow(t, e, dispatched); row.DeletedAt == nil {
			t.Fatalf("dispatched row = %+v, want deleted", row)
		}
	})
}
