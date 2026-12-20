package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type showEnv struct {
	t         *testing.T
	f         *fixture
	app       external.ProjectID
	web       external.ProjectID
	lib       external.ProjectID
	architect session.SessionID
	engineer1 session.SessionID
	engineer2 session.SessionID
}

func newShowEnv(t *testing.T) *showEnv {
	t.Helper()
	f := newFixture(t)
	app := f.external.addProject("example/app")
	web := f.external.addProject("example/web")
	lib := f.external.addProject("other/lib")
	architect := f.sessions.add("architect", app)
	engineer1 := f.sessions.add("engineer-1", app)
	engineer2 := f.sessions.add("engineer-2", app)
	f.sessions.add("web-architect", web)
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		p, ok := f.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return p, nil
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		p, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return p, nil
	}
	return &showEnv{
		t:         t,
		f:         f,
		app:       app,
		web:       web,
		lib:       lib,
		architect: architect,
		engineer1: engineer1,
		engineer2: engineer2,
	}
}

func (e *showEnv) sid(name string) session.SessionID {
	e.t.Helper()
	s, err := e.f.sessions.ByName(nil, name)
	if err != nil {
		e.t.Fatalf("show: looking up session %q: %v", name, err)
	}
	return s.ID
}

func (e *showEnv) sidPtr(name string) *session.SessionID {
	e.t.Helper()
	id := e.sid(name)
	return &id
}

func (e *showEnv) write(fn func(tx *gorm.DB) error) {
	e.t.Helper()
	if err := dbtx.Write(e.t.Context(), e.f.db, fn); err != nil {
		e.t.Fatalf("show: writing seed data: %v", err)
	}
}

func (e *showEnv) create(as, project string, items ...map[string]any) []ItemID {
	e.t.Helper()
	body := map[string]any{"items": items}
	if project != "" {
		body["project"] = project
	}
	res := e.f.call(e.t, as, "ledger.create", body)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.create status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out createWireOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.create response %s: %v", res.Body, err)
	}
	ids := make([]ItemID, len(out.Items))
	for i, item := range out.Items {
		ids[i] = item.ID
	}
	return ids
}

func (e *showEnv) call(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "ledger.show", args)
}

func (e *showEnv) callOK(as string, args any) ledgerShowOutput {
	e.t.Helper()
	res := e.call(as, args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.show status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerShowOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.show response %s: %v", res.Body, err)
	}
	return out
}

func (e *showEnv) rawOK(as string, args any) json.RawMessage {
	e.t.Helper()
	res := e.call(as, args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.show status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	return res.Body
}

func (e *showEnv) wantError(as string, args any, want apperr.Code) {
	e.t.Helper()
	res := e.call(as, args)
	if res.Status == http.StatusOK {
		e.t.Fatalf("ledger.show succeeded, want code %q; body = %s", want, res.Body)
	}
	if res.Code != want {
		e.t.Fatalf("ledger.show status = %d, code = %q, want %q; body = %s",
			res.Status, res.Code, want, res.Body)
	}
}

func (e *showEnv) seedPending(row pendingRow) PendingID {
	e.t.Helper()
	var id PendingID
	e.write(func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		id = row.ID
		return nil
	})
	return id
}

func (e *showEnv) seedDecision(row decisionRow) DecisionID {
	e.t.Helper()
	var id DecisionID
	e.write(func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		id = row.ID
		return nil
	})
	return id
}

func (e *showEnv) seedMetric(row metricRow) {
	e.t.Helper()
	e.write(func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	})
}

func (e *showEnv) event(as string, evt newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, as, evt)
}

func (e *showEnv) decide(as string, args any) int64 {
	e.t.Helper()
	res := e.f.call(e.t, as, "ledger.decide", args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.decide status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.decide response %s: %v", res.Body, err)
	}
	return out.ID
}

func (e *showEnv) correct(as string, args any) ledgerCorrectOutput {
	e.t.Helper()
	res := e.f.call(e.t, as, "ledger.correct", args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.correct status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerCorrectOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.correct response %s: %v", res.Body, err)
	}
	return out
}

func (e *showEnv) deleteEvent(eventID EventID, as, reason string) {
	e.t.Helper()
	by := e.sid(as)
	at := e.f.clock.Now()
	e.write(func(tx *gorm.DB) error {
		if err := tx.Model(&eventRow{}).Where("id = ?", eventID).Updates(map[string]any{
			"deleted_at":    at,
			"deleted_by":    by,
			"delete_reason": reason,
		}).Error; err != nil {
			return err
		}
		if err := tx.Where("event_id = ?", eventID).Delete(&metricRow{}).Error; err != nil {
			return err
		}
		return tx.Where("event_id = ?", eventID).Delete(&segmentCommitRow{}).Error
	})
}

func showOptions(values ...string) string {
	if len(values) == 0 {
		return ""
	}
	raw, err := json.Marshal(values)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func showEventIDs(events []ledgerEvent) []int64 {
	ids := make([]int64, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func showItemPtr(id ItemID) *ItemID {
	return &id
}

func showEventPtr(id EventID) *EventID {
	return &id
}

func showTimePtr(t time.Time) *time.Time {
	return &t
}

func showDecode(t *testing.T, raw json.RawMessage) ledgerShowOutput {
	t.Helper()
	var out ledgerShowOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding ledger.show response %s: %v", raw, err)
	}
	return out
}

func showObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding JSON object %s: %v", raw, err)
	}
	return out
}

func showArray(t *testing.T, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding JSON array %s: %v", raw, err)
	}
	return out
}

func showAssertKeys(t *testing.T, label string, raw json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(want)+4)
	for key := range showObject(t, raw) {
		got = append(got, key)
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	if !slices.Equal(got, expected) {
		t.Errorf("%s keys = %v, want %v", label, got, expected)
	}
}

func showAssertEmptyArray(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "[]" {
		t.Errorf("%s = %s, want []", label, got)
	}
}

func showAssertNull(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "null" {
		t.Errorf("%s = %s, want null", label, got)
	}
}

func showSummaryOf(t *testing.T, e *showEnv, id ItemID) (string, error) {
	t.Helper()
	var summary string
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		summary, err = e.f.svc.Summary(tx, id)
		return err
	})
	return summary, err
}

// TestShowProjectOverview checks the default project overview lists every open item including work items, pendings, decisions, and other projects.
func TestShowProjectOverview(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)

	unitA := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit A", "issue": 21})[0]
	e.event("architect", newEvent{Item: unitA, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	unitB := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit B", "issue": 22})[0]
	e.event("architect", newEvent{Item: unitB, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	unitC := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit C", "issue": 23})[0]
	e.event("engineer-1", newEvent{Item: unitC, Event: EventWithdrawn, Note: "not needed"})
	webUnit := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit", "issue": 31})[0]
	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task", "issue": 24})[0]
	openWork := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Open work", "parent": strconv.FormatInt(int64(unitA), 10),
	})[0]
	endedWork := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Ended work", "parent": strconv.FormatInt(int64(unitA), 10),
	})[0]
	e.event("engineer-1", newEvent{Item: endedWork, Event: EventCompleted})

	pendingID := e.seedPending(pendingRow{
		ProjectID: e.app,
		Kind:      PendingBlocker,
		Question:  "which environment?",
		Context:   "staging",
		Options:   showOptions("staging", "prod"),
		RaisedAt:  e.f.clock.Now(),
		RaisedBy:  e.sidPtr("architect"),
	})
	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app,
		At:        e.f.clock.Now(),
		By:        e.sidPtr("architect"),
		Question:  "which approach?",
		Options:   showOptions("one", "two"),
		Choice:    "one",
		Reason:    "simpler",
		Undo:      "revert",
	})

	out := e.callOK("engineer-1", map[string]string{})
	if out.Project != "example/app" {
		t.Fatalf("project = %q, want example/app", out.Project)
	}
	wantIDs := []int64{int64(unitA), int64(unitB), int64(task), int64(openWork)}
	gotIDs := make([]int64, len(out.Items))
	for i, item := range out.Items {
		gotIDs[i] = item.ID
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("items = %v, want %v", gotIDs, wantIDs)
	}
	a := out.Items[0]
	if a.Title != "Unit A" || a.Issue == nil || *a.Issue != "example/app#21" ||
		a.Owner == nil || *a.Owner != "engineer-1" ||
		a.Assignee == nil || *a.Assignee != "engineer-2" ||
		a.Status != EventDispatched.Label() {
		t.Errorf("item A = %+v", a)
	}
	b := out.Items[1]
	if b.Title != "Unit B" || b.Issue == nil || *b.Issue != "example/app#22" ||
		b.Owner == nil || *b.Owner != "architect" ||
		b.Assignee == nil || *b.Assignee != "engineer-1" ||
		b.Status != EventDispatched.Label() {
		t.Errorf("item B = %+v", b)
	}
	for _, item := range out.Items {
		if item.ID == int64(unitC) {
			t.Errorf("ended unit %d appears in items", unitC)
		}
		if item.ID == int64(webUnit) {
			t.Errorf("web unit %d appears in app items", webUnit)
		}
		if item.ID == int64(endedWork) {
			t.Errorf("ended work item %d appears in items", endedWork)
		}
	}
	if len(out.OtherProjects) != 1 || out.OtherProjects[0].Project != "example/web" || out.OtherProjects[0].Open != 1 {
		t.Fatalf("other_projects = %+v, want example/web open 1", out.OtherProjects)
	}
	if len(out.Pendings) != 1 || out.Pendings[0].ID != int64(pendingID) {
		t.Errorf("pendings = %+v, want pending %d", out.Pendings, pendingID)
	}
	if len(out.Decisions) != 1 || out.Decisions[0].ID != int64(decisionID) {
		t.Errorf("decisions = %+v, want decision %d", out.Decisions, decisionID)
	}
}

// TestShowOtherProjectsCounts checks other_projects lists each other project the caller owns or is assigned items in, with its open count and sorted by name.
func TestShowOtherProjectsCounts(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.external.addProject("work/items")

	appUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "App unit"})[0]
	e.event("architect", newEvent{Item: appUnit, Event: EventDispatched, Assignee: e.sid("engineer-1")})

	webUnit := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit"})[0]
	e.event("architect", newEvent{Item: webUnit, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	webItem := e.create("engineer-1", "example/web", map[string]any{
		"kind": "work-item", "title": "Web work item", "parent": strconv.FormatInt(int64(webUnit), 10),
	})[0]

	libUnit := e.create("engineer-1", "other/lib", map[string]any{"kind": "unit", "title": "Lib unit"})[0]
	e.event("engineer-1", newEvent{Item: libUnit, Event: EventWithdrawn, Note: "done"})

	workUnit := e.create("engineer-1", "work/items", map[string]any{"kind": "unit", "title": "Work unit"})[0]
	workItem := e.create("engineer-1", "work/items", map[string]any{
		"kind": "work-item", "title": "Work item", "parent": strconv.FormatInt(int64(workUnit), 10),
	})[0]

	e.create("architect", "work/items", map[string]any{"kind": "unit", "title": "Other's unit"})

	out := e.callOK("engineer-1", map[string]string{})
	want := []ledgerOtherProject{
		{Project: "example/web", Open: 2},
		{Project: "other/lib", Open: 0},
		{Project: "work/items", Open: 2},
	}
	if !slices.Equal(out.OtherProjects, want) {
		t.Errorf("other_projects = %+v, want %+v", out.OtherProjects, want)
	}
	for _, item := range out.Items {
		if item.ID == int64(webItem) || item.ID == int64(webUnit) || item.ID == int64(libUnit) ||
			item.ID == int64(workItem) || item.ID == int64(workUnit) {
			t.Errorf("other project item %d appears in app items", item.ID)
		}
	}
	if len(out.Items) != 1 || out.Items[0].ID != int64(appUnit) {
		t.Errorf("items = %+v, want only app unit %d", out.Items, appUnit)
	}
}

// TestShowOtherProjectsAssignee checks other_projects includes projects where the caller is only the assignee, counting open work items and ended projects as zero.
func TestShowOtherProjectsAssignee(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.external.addProject("work/items")

	appUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "App unit"})[0]
	e.event("architect", newEvent{Item: appUnit, Event: EventDispatched, Assignee: e.sid("engineer-1")})

	webUnit := e.create("architect", "example/web", map[string]any{"kind": "unit", "title": "Web unit"})[0]
	e.event("architect", newEvent{Item: webUnit, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	e.create("architect", "example/web", map[string]any{
		"kind": "work-item", "title": "Web open work", "parent": strconv.FormatInt(int64(webUnit), 10),
	})

	workUnit := e.create("architect", "work/items", map[string]any{"kind": "unit", "title": "Work unit"})[0]
	e.event("architect", newEvent{Item: workUnit, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	e.event("architect", newEvent{Item: workUnit, Event: EventWithdrawn, Note: "done"})

	out := e.callOK("engineer-1", map[string]string{})
	want := []ledgerOtherProject{
		{Project: "example/web", Open: 2},
		{Project: "work/items", Open: 0},
	}
	if !slices.Equal(out.OtherProjects, want) {
		t.Errorf("other_projects = %+v, want %+v", out.OtherProjects, want)
	}
}

// TestShowOtherProjectsEndedItemsReadNoEvents checks ended items added to other projects do not increase event rows read by the overview.
func TestShowOtherProjectsEndedItemsReadNoEvents(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.external.addProject("work/items")
	appUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "App unit"})[0]
	e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web open"})

	var first ledgerShowOutput
	firstRows := countEventRowsRead(t, e.f.db, func() {
		first = e.callOK("engineer-1", map[string]string{})
	})
	if len(first.OtherProjects) != 1 || first.OtherProjects[0] != (ledgerOtherProject{Project: "example/web", Open: 1}) {
		t.Fatalf("first other_projects = %+v, want example/web open 1", first.OtherProjects)
	}

	for i := 0; i < 5; i++ {
		webEnded := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": fmt.Sprintf("Web ended %d", i)})[0]
		e.event("engineer-1", newEvent{Item: webEnded, Event: EventWithdrawn})
		libEnded := e.create("engineer-1", "other/lib", map[string]any{"kind": "unit", "title": fmt.Sprintf("Lib ended %d", i)})[0]
		e.event("engineer-1", newEvent{Item: libEnded, Event: EventWithdrawn})
		assignedEnded := e.create("architect", "work/items", map[string]any{"kind": "unit", "title": fmt.Sprintf("Assigned ended %d", i)})[0]
		e.event("architect", newEvent{Item: assignedEnded, Event: EventDispatched, Assignee: e.sid("engineer-1")})
		e.event("engineer-1", newEvent{Item: assignedEnded, Event: EventWithdrawn})
	}

	var second ledgerShowOutput
	secondRows := countEventRowsRead(t, e.f.db, func() {
		second = e.callOK("engineer-1", map[string]string{})
	})
	if secondRows != firstRows {
		t.Fatalf("event rows read after adding ended items = %d, want %d", secondRows, firstRows)
	}
	wantOther := []ledgerOtherProject{
		{Project: "example/web", Open: 1},
		{Project: "other/lib", Open: 0},
		{Project: "work/items", Open: 0},
	}
	if !slices.Equal(second.OtherProjects, wantOther) {
		t.Errorf("second other_projects = %+v, want %+v", second.OtherProjects, wantOther)
	}
	if ids := showItemIDs(second.Items); !slices.Equal(ids, []ItemID{appUnit}) {
		t.Errorf("second items = %v, want only app unit %d", ids, appUnit)
	}
}

// TestShowPendingsAndDecisions checks the project overview returns pendings and decisions with their fields and resolved state.
func TestShowPendingsAndDecisions(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	now := e.f.clock.Now()
	pendingID := e.seedPending(pendingRow{
		ProjectID:      e.app,
		Kind:           PendingDecision,
		Question:       "ship it?",
		Context:        "all checks pass",
		Options:        showOptions("yes", "no"),
		Recommendation: "yes",
		RaisedAt:       now,
		RaisedBy:       e.sidPtr("architect"),
	})
	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app,
		At:        now,
		By:        e.sidPtr("architect"),
		Question:  "which database?",
		Options:   showOptions("sqlite", "postgres"),
		Choice:    "sqlite",
		Reason:    "one binary",
		Undo:      "restore the previous file",
	})

	out := e.callOK("engineer-1", map[string]string{})
	if len(out.Pendings) != 1 {
		t.Fatalf("pendings = %+v, want one", out.Pendings)
	}
	p := out.Pendings[0]
	if p.ID != int64(pendingID) || p.Item != nil || p.Kind != PendingDecision ||
		p.Question != "ship it?" || p.Context != "all checks pass" ||
		!slices.Equal(p.Options, []string{"yes", "no"}) || p.Recommendation != "yes" ||
		p.By != "architect" || !p.At.Equal(now) ||
		p.Resolution != nil || p.ResolvedBy != nil || p.ResolvedAt != nil {
		t.Errorf("pending = %+v", p)
	}
	if len(out.Decisions) != 1 {
		t.Fatalf("decisions = %+v, want one", out.Decisions)
	}
	d := out.Decisions[0]
	if d.ID != int64(decisionID) || d.Question != "which database?" ||
		!slices.Equal(d.Options, []string{"sqlite", "postgres"}) ||
		d.Choice != "sqlite" || d.Reason != "one binary" || d.Undo != "restore the previous file" ||
		d.By != "architect" || !d.At.Equal(now) {
		t.Errorf("decision = %+v", d)
	}

	e.f.clock.Advance(time.Minute)
	resolvedAt := e.f.clock.Now()
	e.write(func(tx *gorm.DB) error {
		return tx.Model(&pendingRow{}).Where("id = ?", pendingID).Updates(map[string]any{
			"resolution":  "yes",
			"resolved_by": e.sid("engineer-1"),
			"resolved_at": resolvedAt,
		}).Error
	})
	after := e.callOK("engineer-1", map[string]string{})
	if len(after.Pendings) != 1 {
		t.Fatalf("pendings after resolve = %+v, want one", after.Pendings)
	}
	rp := after.Pendings[0]
	if rp.Resolution == nil || *rp.Resolution != "yes" ||
		rp.ResolvedBy == nil || *rp.ResolvedBy != "engineer-1" ||
		rp.ResolvedAt == nil || !rp.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("resolved pending = %+v", rp)
	}
	if len(after.Decisions) != 1 || after.Decisions[0].ID != int64(decisionID) {
		t.Errorf("decisions after resolving pending = %+v, want only %d", after.Decisions, decisionID)
	}
}

// TestShowRecentWindow checks the 30-day window filters resolved unowned pendings and unowned decisions while keeping inclusive boundaries.
func TestShowRecentWindow(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	now := e.f.clock.Now()
	cutoff := now.Add(-720 * time.Hour)
	old := cutoff.Add(-time.Hour)
	inside := cutoff.Add(time.Hour)
	item := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]

	includeOpenOld := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingBlocker, Question: "old open", RaisedAt: old, RaisedBy: e.sidPtr("architect"),
	})
	includeResolvedAtStart := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingDecision, Question: "at start",
		RaisedAt: old, RaisedBy: e.sidPtr("architect"),
		Resolution: "ok", ResolvedAt: showTimePtr(cutoff), ResolvedBy: e.sidPtr("engineer-1"),
	})
	excludeResolvedBefore := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingDecision, Question: "before start",
		RaisedAt: old, RaisedBy: e.sidPtr("architect"),
		Resolution: "ok", ResolvedAt: showTimePtr(cutoff.Add(-time.Nanosecond)), ResolvedBy: e.sidPtr("engineer-1"),
	})
	includeResolvedInside := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingDecision, Question: "inside",
		RaisedAt: old, RaisedBy: e.sidPtr("architect"),
		Resolution: "ok", ResolvedAt: showTimePtr(inside), ResolvedBy: e.sidPtr("engineer-1"),
	})
	includeOwnedOpenOld := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(item), Kind: PendingBlocker,
		Question: "owned open", RaisedAt: old, RaisedBy: e.sidPtr("architect"),
	})
	excludeOwnedResolved := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(item), Kind: PendingBlocker,
		Question: "owned resolved", RaisedAt: old, RaisedBy: e.sidPtr("architect"),
		Resolution: "done", ResolvedAt: showTimePtr(cutoff), ResolvedBy: e.sidPtr("engineer-1"),
	})

	includeDecisionAtStart := e.seedDecision(decisionRow{
		ProjectID: e.app, At: cutoff, By: e.sidPtr("architect"),
		Question: "at start", Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	excludeDecisionBefore := e.seedDecision(decisionRow{
		ProjectID: e.app, At: cutoff.Add(-time.Nanosecond), By: e.sidPtr("architect"),
		Question: "before start", Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	includeOwnedOld := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(item), At: old, By: e.sidPtr("architect"),
		Question: "owned", Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})

	out := e.callOK("engineer-1", map[string]string{})
	var gotPendingIDs []PendingID
	for _, p := range out.Pendings {
		gotPendingIDs = append(gotPendingIDs, PendingID(p.ID))
	}
	wantPendingIDs := []PendingID{includeOpenOld, includeResolvedAtStart, includeResolvedInside, includeOwnedOpenOld}
	sort.Slice(wantPendingIDs, func(i, j int) bool { return wantPendingIDs[i] < wantPendingIDs[j] })
	sort.Slice(gotPendingIDs, func(i, j int) bool { return gotPendingIDs[i] < gotPendingIDs[j] })
	if !slices.Equal(gotPendingIDs, wantPendingIDs) {
		t.Errorf("project pendings = %v, want %v", gotPendingIDs, wantPendingIDs)
	}
	for _, excluded := range []PendingID{excludeResolvedBefore, excludeOwnedResolved} {
		if slices.Contains(gotPendingIDs, excluded) {
			t.Errorf("project pendings contain excluded pending %d", excluded)
		}
	}
	for i := 1; i < len(out.Pendings); i++ {
		if out.Pendings[i-1].ID >= out.Pendings[i].ID {
			t.Errorf("pendings not ordered by id: %+v", out.Pendings)
			break
		}
	}
	if len(out.Decisions) != 1 || out.Decisions[0].ID != int64(includeDecisionAtStart) {
		t.Fatalf("project decisions = %+v, want only %d", out.Decisions, includeDecisionAtStart)
	}
	if out.Decisions[0].ID == int64(excludeDecisionBefore) {
		t.Errorf("project decisions contain excluded decision %d", excludeDecisionBefore)
	}

	itemOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(item), 10)})
	wantItemPendings := []int64{int64(includeOwnedOpenOld), int64(excludeOwnedResolved)}
	sort.Slice(wantItemPendings, func(i, j int) bool { return wantItemPendings[i] < wantItemPendings[j] })
	var gotItemPendings []int64
	for _, p := range itemOut.Pendings {
		gotItemPendings = append(gotItemPendings, p.ID)
	}
	if !slices.Equal(gotItemPendings, wantItemPendings) {
		t.Errorf("item pendings = %v, want %v", gotItemPendings, wantItemPendings)
	}
	if len(itemOut.Decisions) != 1 || itemOut.Decisions[0].ID != int64(includeOwnedOld) {
		t.Errorf("item decisions = %+v, want only %d", itemOut.Decisions, includeOwnedOld)
	}
}

// TestShowTaskSummary checks task and unit summaries list child counts and status totals and match Summary.
func TestShowTaskSummary(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task", "issue": 10})[0]
	var units []ItemID
	for issue := 11; issue <= 15; issue++ {
		unit := e.create("architect", "", map[string]any{
			"kind": "unit", "title": fmt.Sprintf("Unit %d", issue),
			"parent": strconv.FormatInt(int64(task), 10), "issue": issue,
		})[0]
		units = append(units, unit)
	}
	for _, unit := range units[:3] {
		e.event("engineer-1", newEvent{Item: unit, Event: EventLanded, Commit: "c"})
	}
	work1 := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 1", "parent": strconv.FormatInt(int64(units[3]), 10),
	})[0]
	work2 := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 2", "parent": strconv.FormatInt(int64(units[3]), 10),
	})[0]
	e.event("engineer-1", newEvent{Item: work1, Event: EventCompleted})

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(task), 10)})
	out := showDecode(t, raw)
	if out.Item.ID != int64(task) || out.Item.Kind != KindTask {
		t.Fatalf("item = %+v, want task %d", out.Item, task)
	}
	if len(out.Children) != 5 {
		t.Fatalf("children = %d, want 5", len(out.Children))
	}
	for i, child := range out.Children {
		if child.ID != int64(units[i]) {
			t.Errorf("children[%d] = %d, want %d", i, child.ID, units[i])
		}
		if i < 3 && child.Status != EventLanded.Label() {
			t.Errorf("children[%d] status = %q, want %q", i, child.Status, EventLanded.Label())
		}
	}
	if out.Summary != "5 units, 3 landed" {
		t.Errorf("summary = %q, want %q", out.Summary, "5 units, 3 landed")
	}
	rawKeys := showObject(t, raw)
	if _, ok := rawKeys["parent"]; ok {
		t.Error("task response writes parent")
	}
	if _, ok := rawKeys["start_met"]; ok {
		t.Error("task response writes start_met")
	}
	if _, ok := rawKeys["board_met"]; ok {
		t.Error("task response writes board_met")
	}
	summary, err := showSummaryOf(t, e, task)
	if err != nil {
		t.Fatalf("Summary(task): %v", err)
	}
	if summary != out.Summary {
		t.Errorf("Summary(task) = %q, want %q", summary, out.Summary)
	}

	unitRaw := e.rawOK("engineer-1", map[string]string{"item": "#14"})
	unitOut := showDecode(t, unitRaw)
	if unitOut.Item.ID != int64(units[3]) {
		t.Fatalf("unit issue query = %d, want %d", unitOut.Item.ID, units[3])
	}
	if len(unitOut.Children) != 2 || unitOut.Children[0].ID != int64(work1) || unitOut.Children[1].ID != int64(work2) {
		t.Errorf("unit children = %+v, want [%d %d]", unitOut.Children, work1, work2)
	}
	if unitOut.Summary != "2 work items, 1 completed" {
		t.Errorf("unit summary = %q, want %q", unitOut.Summary, "2 work items, 1 completed")
	}
	unitSummary, err := showSummaryOf(t, e, units[3])
	if err != nil {
		t.Fatalf("Summary(unit): %v", err)
	}
	if unitSummary != unitOut.Summary {
		t.Errorf("Summary(unit) = %q, want %q", unitSummary, unitOut.Summary)
	}
}

// TestSummaryCounts checks Summary formats child counts by kind and statuses, returns empty for work items, and reports not-found for missing items.
func TestSummaryCounts(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)

	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task"})[0]
	statuses := []newEvent{
		{Event: EventLanded, Commit: "c1"},
		{Event: EventCompleted},
		{Event: EventWithdrawn, Note: "withdrawn 1"},
		{Event: EventWithdrawn, Note: "withdrawn 2"},
		{Event: EventStarted},
	}
	for i, evt := range statuses {
		unit := e.create("architect", "", map[string]any{
			"kind": "unit", "title": fmt.Sprintf("Unit %d", i),
			"parent": strconv.FormatInt(int64(task), 10),
		})[0]
		e.event("engineer-1", newEvent{Item: unit, Event: evt.Event, Commit: evt.Commit, Note: evt.Note})
	}
	emptyTask := e.create("architect", "", map[string]any{"kind": "task", "title": "Empty task"})[0]
	emptyUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Empty unit"})[0]
	unit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit with work"})[0]
	work1 := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 1", "parent": strconv.FormatInt(int64(unit), 10),
	})[0]
	work2 := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 2", "parent": strconv.FormatInt(int64(unit), 10),
	})[0]
	work3 := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 3", "parent": strconv.FormatInt(int64(unit), 10),
	})[0]
	e.event("engineer-1", newEvent{Item: work1, Event: EventCompleted})
	e.event("engineer-1", newEvent{Item: work2, Event: EventWithdrawn, Note: "stop"})

	cases := []struct {
		name string
		id   ItemID
		want string
	}{
		{"task statuses", task, "5 units, 1 landed, 1 completed, 2 withdrawn"},
		{"task without children", emptyTask, "0 units"},
		{"unit without children", emptyUnit, "0 work items"},
		{"unit with work items", unit, "3 work items, 1 completed, 1 withdrawn"},
		{"work item", work3, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := showSummaryOf(t, e, tc.id)
			if err != nil {
				t.Fatalf("Summary(%d): %v", tc.id, err)
			}
			if got != tc.want {
				t.Errorf("Summary(%d) = %q, want %q", tc.id, got, tc.want)
			}
		})
	}
	_, err := showSummaryOf(t, e, 99999)
	var coded *apperr.Error
	if !errors.As(err, &coded) || coded.Code != apperr.NotFound {
		t.Errorf("Summary(missing) error = %v, want not-found", err)
	}
}

// TestShowItemFull checks a named item returns its parent, children, dependencies, conditions, dependents, events, pendings, decisions, and metrics.
func TestShowItemFull(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)

	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task", "issue": 10})[0]
	unit1 := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 1", "issue": 11, "parent": strconv.FormatInt(int64(task), 10),
	})[0]
	e.event("architect", newEvent{Item: unit1, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	e.event("engineer-2", newEvent{Item: unit1, Event: EventStarted, Branch: "feat/u1"})
	e.event("engineer-1", newEvent{Item: unit1, Event: EventSubmitted, Commit: "c1", Note: "first submit"})
	e.event("architect", newEvent{Item: unit1, Event: EventApproved})

	unit3 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 3", "issue": 13, "parent": strconv.FormatInt(int64(task), 10),
	})[0]
	e.event("architect", newEvent{Item: unit3, Event: EventWithdrawn, Note: "dropped"})

	unit2 := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 2", "issue": 12, "parent": strconv.FormatInt(int64(task), 10),
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(unit1), 10), "until": "approved", "blocks": "start", "reason": "wait for unit 1 approval"},
			{"on": strconv.FormatInt(int64(unit3), 10), "until": "landed", "blocks": "board", "reason": "wait for unit 3 landing"},
		},
	})[0]
	e.event("architect", newEvent{Item: unit2, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	e.event("engineer-2", newEvent{Item: unit2, Event: EventStarted, Branch: "feat/u2"})
	submittedID := e.event("engineer-2", newEvent{Item: unit2, Event: EventSubmitted, Commit: "c3", Note: "ready"})
	e.event("architect", newEvent{Item: unit2, Event: EventApproved})

	work1 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work 1", "parent": strconv.FormatInt(int64(unit2), 10),
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(unit1), 10), "until": "started", "blocks": "start", "reason": "wait for unit 1 start"},
		},
	})[0]
	e.event("engineer-1", newEvent{Item: work1, Event: EventStarted})
	work2 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work 2", "parent": strconv.FormatInt(int64(unit2), 10),
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(unit2), 10), "until": "started", "blocks": "start", "reason": "wait for unit 2 start"},
		},
	})[0]
	e.event("engineer-1", newEvent{Item: work2, Event: EventCompleted})

	now := e.f.clock.Now()
	pendingOpen := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(unit2), Kind: PendingDecision,
		Question: "deploy?", Context: "check", Options: showOptions("yes", "no"),
		Recommendation: "no", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	pendingResolved := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(unit2), Kind: PendingBlocker,
		Question: "blocked?", Context: "waiting", Options: showOptions("one"),
		RaisedAt: now, RaisedBy: e.sidPtr("architect"),
		Resolution: "resolved", ResolvedAt: showTimePtr(now.Add(time.Minute)), ResolvedBy: e.sidPtr("engineer-1"),
	})
	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit2), At: now, By: e.sidPtr("engineer-1"),
		Question: "which option?", Options: showOptions("A", "B"), Choice: "A",
		Reason: "faster", Undo: "undo A",
	})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit2), EventID: showEventPtr(submittedID),
		Name: "tokens", Value: 1234, At: now,
	})

	out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit2), 10)})
	if out.Item.ID != int64(unit2) || out.Item.Title != "Unit 2" || out.Item.Kind != KindUnit {
		t.Fatalf("item = %+v, want unit 2", out.Item)
	}
	if out.Item.Parent == nil || *out.Item.Parent != int64(task) {
		t.Errorf("item parent = %v, want %d", out.Item.Parent, task)
	}
	if out.Item.Status != EventApproved.Label() ||
		out.Item.Owner == nil || *out.Item.Owner != "engineer-1" ||
		out.Item.Assignee == nil || *out.Item.Assignee != "engineer-2" ||
		out.Item.Branch == nil || *out.Item.Branch != "feat/u2" {
		t.Errorf("item fields = %+v", out.Item)
	}
	if out.Item.Blocked == nil || out.Item.Blocked.Step != StepBoard {
		t.Errorf("item blocked = %+v, want step board", out.Item.Blocked)
	}
	if out.Parent == nil || out.Parent.ID != int64(task) || out.Parent.Title != "Task" ||
		out.Parent.Kind != KindTask || out.Parent.Issue == nil || *out.Parent.Issue != "example/app#10" {
		t.Errorf("parent = %+v", out.Parent)
	}
	if len(out.Children) != 2 || out.Children[0].ID != int64(work1) || out.Children[1].ID != int64(work2) {
		t.Fatalf("children = %+v, want [%d %d]", out.Children, work1, work2)
	}
	if out.Children[0].Status != EventStarted.Label() || out.Children[1].Status != EventCompleted.Label() {
		t.Errorf("children statuses = %q, %q", out.Children[0].Status, out.Children[1].Status)
	}
	if out.Summary != "2 work items, 1 completed" {
		t.Errorf("summary = %q, want %q", out.Summary, "2 work items, 1 completed")
	}
	if len(out.Dependencies) != 2 {
		t.Fatalf("dependencies = %+v, want 2", out.Dependencies)
	}
	startDep := out.Dependencies[0]
	if startDep.On.ID != int64(unit1) || startDep.On.Status != EventApproved.Label() ||
		startDep.On.Title != "Unit 1" || startDep.On.Issue == nil || *startDep.On.Issue != "example/app#11" ||
		startDep.Until != EventApproved || startDep.Blocks != StepStart ||
		startDep.Reason != "wait for unit 1 approval" || !startDep.Met || startDep.NeverMet {
		t.Errorf("start dependency = %+v", startDep)
	}
	boardDep := out.Dependencies[1]
	if boardDep.On.ID != int64(unit3) || boardDep.On.Status != EventWithdrawn.Label() ||
		boardDep.Until != EventLanded || boardDep.Blocks != StepBoard ||
		boardDep.Reason != "wait for unit 3 landing" || boardDep.Met || !boardDep.NeverMet {
		t.Errorf("board dependency = %+v", boardDep)
	}
	if out.StartMet == nil || !*out.StartMet {
		t.Errorf("start_met = %v, want true", out.StartMet)
	}
	if out.BoardMet == nil || *out.BoardMet {
		t.Errorf("board_met = %v, want false", out.BoardMet)
	}
	if len(out.Dependents) != 1 {
		t.Fatalf("dependents = %+v, want 1", out.Dependents)
	}
	dep := out.Dependents[0]
	if dep.Item.ID != int64(work2) || dep.Item.Title != "Work 2" || dep.Item.Kind != KindWorkItem ||
		dep.Until != EventStarted || dep.Blocks != StepStart || !dep.Met {
		t.Errorf("dependent = %+v", dep)
	}
	wantEventNames := []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved}
	if len(out.Events) != len(wantEventNames) {
		t.Fatalf("events = %+v, want %d", out.Events, len(wantEventNames))
	}
	for i, evt := range out.Events {
		if evt.Event != wantEventNames[i] {
			t.Errorf("events[%d].event = %q, want %q", i, evt.Event, wantEventNames[i])
		}
		if evt.Deleted != nil {
			t.Errorf("events[%d].deleted = %+v, want nil", i, evt.Deleted)
		}
	}
	started := out.Events[2]
	if started.By != "engineer-2" || started.Branch != "feat/u2" || started.Assignee != nil {
		t.Errorf("started event = %+v", started)
	}
	dispatched := out.Events[1]
	if dispatched.By != "architect" || dispatched.Assignee == nil || *dispatched.Assignee != "engineer-2" {
		t.Errorf("dispatched event = %+v", dispatched)
	}
	submitted := out.Events[3]
	if submitted.Commit != "c3" || submitted.Note != "ready" || submitted.By != "engineer-2" {
		t.Errorf("submitted event = %+v", submitted)
	}
	if len(out.Pendings) != 2 || out.Pendings[0].ID != int64(pendingOpen) || out.Pendings[1].ID != int64(pendingResolved) {
		t.Fatalf("pendings = %+v, want [%d %d]", out.Pendings, pendingOpen, pendingResolved)
	}
	if out.Pendings[0].Item == nil || out.Pendings[0].Item.ID != int64(unit2) ||
		out.Pendings[0].Item.Title != "Unit 2" || out.Pendings[0].Item.Issue == nil ||
		*out.Pendings[0].Item.Issue != "example/app#12" ||
		out.Pendings[0].Resolution != nil || out.Pendings[0].ResolvedBy != nil || out.Pendings[0].ResolvedAt != nil {
		t.Errorf("open pending = %+v", out.Pendings[0])
	}
	if out.Pendings[1].Resolution == nil || *out.Pendings[1].Resolution != "resolved" ||
		out.Pendings[1].ResolvedBy == nil || *out.Pendings[1].ResolvedBy != "engineer-1" ||
		out.Pendings[1].ResolvedAt == nil || !out.Pendings[1].ResolvedAt.Equal(now.Add(time.Minute)) {
		t.Errorf("resolved pending = %+v", out.Pendings[1])
	}
	if len(out.Decisions) != 1 || out.Decisions[0].ID != int64(decisionID) ||
		out.Decisions[0].By != "engineer-1" ||
		!slices.Equal(out.Decisions[0].Options, []string{"A", "B"}) {
		t.Errorf("decisions = %+v", out.Decisions)
	}
	foundTokens := false
	foundDuration := false
	for _, metric := range out.Metrics {
		if metric.Name == "tokens" {
			foundTokens = true
			if metric.Value != 1234 || metric.EventID == nil || *metric.EventID != int64(submittedID) {
				t.Errorf("tokens metric = %+v", metric)
			}
		}
		if metric.EventID == nil && strings.Contains(metric.Name, "..") {
			foundDuration = true
		}
	}
	if !foundTokens {
		t.Errorf("metrics = %+v, want tokens metric", out.Metrics)
	}
	if !foundDuration {
		t.Errorf("metrics = %+v, want a duration metric without event_id", out.Metrics)
	}

	unit1Raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit1), 10)})
	unit1Out := showDecode(t, unit1Raw)
	if len(unit1Out.Dependents) != 2 ||
		unit1Out.Dependents[0].Item.ID != int64(unit2) ||
		unit1Out.Dependents[1].Item.ID != int64(work1) {
		t.Fatalf("unit 1 dependents = %+v, want %d and %d", unit1Out.Dependents, unit2, work1)
	}
	if unit1Out.Dependents[0].Until != EventApproved || unit1Out.Dependents[0].Blocks != StepStart || !unit1Out.Dependents[0].Met ||
		unit1Out.Dependents[1].Until != EventStarted || unit1Out.Dependents[1].Blocks != StepStart || !unit1Out.Dependents[1].Met {
		t.Errorf("unit 1 dependents = %+v", unit1Out.Dependents)
	}

	workRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(work1), 10)})
	workOut := showDecode(t, workRaw)
	if workOut.Parent == nil || workOut.Parent.ID != int64(unit2) {
		t.Errorf("work parent = %+v, want unit %d", workOut.Parent, unit2)
	}
	if workOut.StartMet == nil || !*workOut.StartMet {
		t.Errorf("work start_met = %v, want true", workOut.StartMet)
	}
	if workOut.BoardMet != nil {
		t.Errorf("work board_met = %v, want absent", *workOut.BoardMet)
	}
	if workOut.Summary != "" || workOut.Children != nil {
		t.Errorf("work summary/children = %q/%+v, want omitted", workOut.Summary, workOut.Children)
	}
	workKeys := showObject(t, workRaw)
	if _, ok := workKeys["children"]; ok {
		t.Error("work item response writes children")
	}
	if _, ok := workKeys["summary"]; ok {
		t.Error("work item response writes summary")
	}
	if _, ok := workKeys["board_met"]; ok {
		t.Error("work item response writes board_met")
	}
	if _, ok := workKeys["parent"]; !ok {
		t.Error("work item response omits parent")
	}
}

// TestShowItemDeletedEvent checks a deleted event appears with its deletion record and does not affect status or metrics.
func TestShowItemDeletedEvent(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit", "issue": 11})[0]
	e.event("engineer-1", newEvent{Item: unit, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feat/u"})
	submittedID := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "abc123", Note: "first submission"})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), EventID: showEventPtr(submittedID),
		Name: "tokens", Value: 77, At: e.f.clock.Now(),
	})
	e.f.clock.Advance(time.Minute)
	deletedAt := e.f.clock.Now()
	e.deleteEvent(submittedID, "engineer-1", "written on the wrong item")

	out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	var deleted *ledgerEvent
	for i := range out.Events {
		if out.Events[i].ID == int64(submittedID) {
			deleted = &out.Events[i]
		}
	}
	if deleted == nil {
		t.Fatalf("deleted event %d is missing from %+v", submittedID, out.Events)
	}
	if deleted.Event != EventSubmitted || deleted.Commit != "abc123" || deleted.Note != "first submission" ||
		deleted.By != "engineer-1" {
		t.Errorf("deleted event fields = %+v", deleted)
	}
	if deleted.Deleted == nil {
		t.Fatal("deleted event has no deleted record")
	}
	if !deleted.Deleted.At.Equal(deletedAt) || deleted.Deleted.By != "engineer-1" ||
		deleted.Deleted.Reason != "written on the wrong item" {
		t.Errorf("deleted record = %+v", deleted.Deleted)
	}
	for _, evt := range out.Events {
		if evt.ID != int64(submittedID) && evt.Deleted != nil {
			t.Errorf("event %d has deleted record %+v", evt.ID, evt.Deleted)
		}
	}
	for _, metric := range out.Metrics {
		if metric.Name == "tokens" {
			t.Errorf("metric tied to deleted event still listed: %+v", metric)
		}
	}
	if out.Item.Status != EventStarted.Label() {
		t.Errorf("status = %q, want %q (deleted event does not set status)", out.Item.Status, EventStarted.Label())
	}
}

// TestShowItemRefsAndErrors checks the three item reference forms resolve and invalid references and missing sessions return errors.
func TestShowItemRefsAndErrors(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task", "issue": 10})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit", "issue": 11, "parent": strconv.FormatInt(int64(task), 10),
	})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work", "parent": strconv.FormatInt(int64(unit), 10),
	})[0]

	refs := []struct {
		name    string
		item    string
		project string
	}{
		{"numeric", strconv.FormatInt(int64(unit), 10), ""},
		{"issue", "#11", ""},
		{"project-issue", "example/app#11", ""},
	}
	for _, ref := range refs {
		t.Run(ref.name, func(t *testing.T) {
			args := map[string]string{"item": ref.item}
			if ref.project != "" {
				args["project"] = ref.project
			}
			out := e.callOK("engineer-1", args)
			if out.Item.ID != int64(unit) {
				t.Errorf("item = %d, want %d", out.Item.ID, unit)
			}
			if len(out.Children) != 1 || out.Children[0].ID != int64(work) {
				t.Errorf("children = %+v, want [%d]", out.Children, work)
			}
		})
	}

	taskOut := e.callOK("engineer-1", map[string]string{"item": "#10"})
	if taskOut.Item.ID != int64(task) || len(taskOut.Children) != 1 || taskOut.Children[0].ID != int64(unit) {
		t.Errorf("task by issue = item %d children %+v, want task %d with unit %d",
			taskOut.Item.ID, taskOut.Children, task, unit)
	}

	e.wantError("engineer-1", map[string]string{"item": "#51"}, apperr.NotRecorded)
	e.wantError("engineer-1", map[string]string{"item": "99999"}, apperr.NotFound)
	e.wantError("engineer-1", map[string]string{"item": "example/app#51"}, apperr.NotRecorded)
	e.wantError("engineer-1", map[string]string{"item": "unknown/project#51"}, apperr.UnknownProject)
	e.wantError("engineer-1", map[string]string{"project": "unknown/project"}, apperr.UnknownProject)
	e.wantError("engineer-1", map[string]string{
		"item": strconv.FormatInt(int64(unit), 10), "project": "example/web",
	}, apperr.InvalidArgument)
	e.wantError("engineer-1", map[string]string{"item": "not-a-ref"}, apperr.InvalidArgument)
	e.wantError("", map[string]string{"item": "99999"}, apperr.NoSessionKey)
	e.wantError("", map[string]string{"project": "unknown/project"}, apperr.NoSessionKey)
}

// TestShowJSONShapes checks both response forms write exactly the documented keys, null fields, and empty arrays.
func TestShowJSONShapes(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Task", "issue": 10})[0]
	depTarget := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Dep target"})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit", "issue": 11, "parent": strconv.FormatInt(int64(task), 10),
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(depTarget), 10), "until": "approved", "blocks": "start", "reason": "wait for dep target"},
		},
	})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work", "parent": strconv.FormatInt(int64(unit), 10),
	})[0]
	e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other unit"})
	e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feat/unit"})
	submitted := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1", Note: "submit"})
	e.f.clock.Advance(time.Minute)
	e.deleteEvent(submitted, "engineer-1", "mistake")
	dependent := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Dependent", "parent": strconv.FormatInt(int64(task), 10),
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(unit), 10), "until": "started", "blocks": "start", "reason": "wait for unit start"},
		},
	})[0]
	e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit"})

	now := e.f.clock.Now()
	pendingUnowned := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingBlocker, Question: "unowned pending", Context: "ctx",
		Options: showOptions("a", "b"), Recommendation: "a", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	decisionUnowned := e.seedDecision(decisionRow{
		ProjectID: e.app, At: now, By: e.sidPtr("architect"), Question: "unowned decision",
		Options: showOptions("x"), Choice: "x", Reason: "r", Undo: "u",
	})
	e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), Kind: PendingDecision,
		Question: "unit pending", Context: "c", Options: showOptions("yes", "no"),
		Recommendation: "yes", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	unitDecision := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), At: now, By: e.sidPtr("architect"),
		Question: "unit decision", Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), Name: "tokens", Value: 5, At: now,
	})

	projectRaw := e.rawOK("engineer-1", map[string]string{"item": ""})
	showAssertKeys(t, "project response", projectRaw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	projectMap := showObject(t, projectRaw)
	items := showArray(t, projectMap["items"])
	if len(items) == 0 {
		t.Fatal("project response items is empty")
	}
	showAssertKeys(t, "ledgerListItem", items[0],
		"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
	pendings := showArray(t, projectMap["pendings"])
	if len(pendings) != 2 {
		t.Fatalf("project pendings = %d, want 2", len(pendings))
	}
	for i, rawPending := range pendings {
		showAssertKeys(t, fmt.Sprintf("ledgerPending[%d]", i), rawPending,
			"id", "item", "kind", "question", "context", "options", "recommendation",
			"by", "at", "resolution", "resolved_by", "resolved_at")
	}
	pendingMap := showObject(t, pendings[0])
	showAssertNull(t, "pending.item", pendingMap["item"])
	showAssertNull(t, "pending.resolution", pendingMap["resolution"])
	showAssertNull(t, "pending.resolved_by", pendingMap["resolved_by"])
	showAssertNull(t, "pending.resolved_at", pendingMap["resolved_at"])
	if got := string(pendingMap["options"]); got != `["a","b"]` {
		t.Errorf("pending.options = %s", got)
	}
	var itemPending ledgerPending
	if err := json.Unmarshal(pendings[1], &itemPending); err != nil {
		t.Fatalf("decoding item pending: %v", err)
	}
	if itemPending.Item == nil || itemPending.Item.ID != int64(unit) ||
		itemPending.Item.Kind != KindUnit || itemPending.Item.Title != "Unit" ||
		itemPending.Item.Issue == nil || *itemPending.Item.Issue != "example/app#11" ||
		itemPending.Item.Status != EventStarted.Label() {
		t.Errorf("item pending item = %+v, want unit %d", itemPending.Item, unit)
	}
	pendingItemRaw := showObject(t, pendings[1])["item"]
	showAssertKeys(t, "pending.item", pendingItemRaw, "id", "kind", "title", "issue", "status")
	decisions := showArray(t, projectMap["decisions"])
	if len(decisions) != 1 {
		t.Fatalf("project decisions = %d, want 1", len(decisions))
	}
	showAssertKeys(t, "ledgerDecision", decisions[0],
		"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
	otherProjects := showArray(t, projectMap["other_projects"])
	if len(otherProjects) != 1 {
		t.Fatalf("other_projects = %s", projectMap["other_projects"])
	}
	showAssertKeys(t, "ledgerOtherProject", otherProjects[0], "project", "open")
	var unownedPending ledgerPending
	if err := json.Unmarshal(pendings[0], &unownedPending); err != nil {
		t.Fatalf("decoding unowned pending: %v", err)
	}
	if unownedPending.ID != int64(pendingUnowned) {
		t.Errorf("unowned pending id = %d, want %d", unownedPending.ID, pendingUnowned)
	}
	var unownedDecision ledgerDecision
	if err := json.Unmarshal(decisions[0], &unownedDecision); err != nil {
		t.Fatalf("decoding unowned decision: %v", err)
	}
	if unownedDecision.ID != int64(decisionUnowned) {
		t.Errorf("unowned decision id = %d, want %d", unownedDecision.ID, decisionUnowned)
	}

	unitRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	showAssertKeys(t, "item response", unitRaw,
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
	unitMap := showObject(t, unitRaw)
	showAssertNull(t, "item introduced_by", unitMap["introduced_by"])
	showAssertEmptyArray(t, "item origin_traces", unitMap["origin_traces"])
	showAssertKeys(t, "item.item", unitMap["item"],
		"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
	showAssertKeys(t, "item.parent", unitMap["parent"], "id", "kind", "title", "issue", "status")
	children := showArray(t, unitMap["children"])
	if len(children) != 1 {
		t.Fatalf("unit children = %d, want 1", len(children))
	}
	showAssertKeys(t, "item.children[0]", children[0],
		"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
	deps := showArray(t, unitMap["dependencies"])
	if len(deps) != 1 {
		t.Fatalf("unit dependencies = %d, want 1", len(deps))
	}
	showAssertKeys(t, "item.dependencies[0]", deps[0],
		"on", "until", "blocks", "reason", "met", "never_met")
	depMap := showObject(t, deps[0])
	showAssertKeys(t, "item.dependencies[0].on", depMap["on"], "id", "kind", "title", "issue", "status")

	eventArray := showArray(t, unitMap["events"])
	var deletedEvent, liveEvent json.RawMessage
	for _, rawEvent := range eventArray {
		evt := showObject(t, rawEvent)
		showAssertKeys(t, "item.events[]", rawEvent,
			"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
			"reason", "causes", "occurred_at", "commit_at", "metrics", "corrections",
			"backfilled", "deleted")
		if string(evt["reason"]) != `""` {
			t.Errorf("event reason = %s, want empty string", evt["reason"])
		}
		if string(evt["causes"]) != `[]` {
			t.Errorf("event causes = %s, want []", evt["causes"])
		}
		if string(evt["occurred_at"]) != `null` {
			t.Errorf("event occurred_at = %s, want null", evt["occurred_at"])
		}
		if string(evt["commit_at"]) != `null` {
			t.Errorf("event commit_at = %s, want null", evt["commit_at"])
		}
		if string(evt["metrics"]) != `{}` {
			t.Errorf("event metrics = %s, want {}", evt["metrics"])
		}
		if string(evt["corrections"]) != `[]` {
			t.Errorf("event corrections = %s, want []", evt["corrections"])
		}
		if string(evt["deleted"]) == "null" {
			liveEvent = rawEvent
		} else {
			deletedEvent = rawEvent
			showAssertKeys(t, "item.events[].deleted", evt["deleted"], "at", "by", "reason")
		}
	}
	if liveEvent == nil || deletedEvent == nil {
		t.Fatalf("events = %s, want one live and one deleted event", unitMap["events"])
	}
	dependents := showArray(t, unitMap["dependents"])
	if len(dependents) != 1 {
		t.Fatalf("unit dependents = %d, want 1", len(dependents))
	}
	showAssertKeys(t, "item.dependents[0]", dependents[0], "item", "until", "blocks", "met")
	showAssertKeys(t, "item.dependents[0].item", showObject(t, dependents[0])["item"],
		"id", "kind", "title", "issue", "status")
	var dependentWire ledgerDependent
	if err := json.Unmarshal(dependents[0], &dependentWire); err != nil {
		t.Fatalf("decoding dependent: %v", err)
	}
	if dependentWire.Item.ID != int64(dependent) {
		t.Errorf("dependent item = %d, want %d", dependentWire.Item.ID, dependent)
	}
	itemDecisions := showArray(t, unitMap["decisions"])
	if len(itemDecisions) != 1 {
		t.Fatalf("unit decisions = %d, want 1", len(itemDecisions))
	}
	showAssertKeys(t, "item.decisions[0]", itemDecisions[0],
		"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
	var unitDecisionWire ledgerDecision
	if err := json.Unmarshal(itemDecisions[0], &unitDecisionWire); err != nil {
		t.Fatalf("decoding unit decision: %v", err)
	}
	if unitDecisionWire.ID != int64(unitDecision) {
		t.Errorf("unit decision = %d, want %d", unitDecisionWire.ID, unitDecision)
	}
	itemPendings := showArray(t, unitMap["pendings"])
	if len(itemPendings) != 1 {
		t.Fatalf("unit pendings = %d, want 1", len(itemPendings))
	}
	showAssertKeys(t, "item.pendings[0]", itemPendings[0],
		"id", "item", "kind", "question", "context", "options", "recommendation",
		"by", "at", "resolution", "resolved_by", "resolved_at")
	metrics := showArray(t, unitMap["metrics"])
	if len(metrics) == 0 {
		t.Fatal("unit metrics is empty")
	}
	showAssertKeys(t, "item.metrics[0]", metrics[0], "name", "value", "event_id", "at")
	showAssertNull(t, "metric.event_id", showObject(t, metrics[0])["event_id"])

	taskRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(task), 10)})
	showAssertKeys(t, "task response", taskRaw,
		"item", "children", "summary", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
	taskMap := showObject(t, taskRaw)
	if _, ok := taskMap["parent"]; ok {
		t.Error("task response writes parent")
	}
	if _, ok := taskMap["start_met"]; ok {
		t.Error("task response writes start_met")
	}
	if _, ok := taskMap["board_met"]; ok {
		t.Error("task response writes board_met")
	}
	if _, ok := taskMap["origin_traces"]; ok {
		t.Error("task response writes origin_traces")
	}

	workRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(work), 10)})
	showAssertKeys(t, "work response", workRaw,
		"item", "parent", "start_met", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
	workMap := showObject(t, workRaw)
	if _, ok := workMap["children"]; ok {
		t.Error("work response writes children")
	}
	if _, ok := workMap["summary"]; ok {
		t.Error("work response writes summary")
	}
	if _, ok := workMap["board_met"]; ok {
		t.Error("work response writes board_met")
	}
	if _, ok := workMap["origin_traces"]; ok {
		t.Error("work response writes origin_traces")
	}
}

// TestShowEmptyLists checks an empty project and item return empty JSON arrays and true conditions when there are no dependencies.
func TestShowEmptyLists(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	raw := e.rawOK("engineer-1", map[string]string{})
	showAssertKeys(t, "empty project response", raw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	m := showObject(t, raw)
	showAssertEmptyArray(t, "items", m["items"])
	showAssertEmptyArray(t, "pendings", m["pendings"])
	showAssertEmptyArray(t, "decisions", m["decisions"])
	showAssertEmptyArray(t, "waits", m["waits"])
	showAssertEmptyArray(t, "other_projects", m["other_projects"])

	task := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Empty task"})[0]
	taskRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(task), 10)})
	taskMap := showObject(t, taskRaw)
	showAssertEmptyArray(t, "task.children", taskMap["children"])
	showAssertEmptyArray(t, "task.dependencies", taskMap["dependencies"])
	showAssertEmptyArray(t, "task.dependents", taskMap["dependents"])
	showAssertEmptyArray(t, "task.decisions", taskMap["decisions"])
	showAssertEmptyArray(t, "task.pendings", taskMap["pendings"])
	showAssertEmptyArray(t, "task.metrics", taskMap["metrics"])
	showAssertEmptyArray(t, "task.waits", taskMap["waits"])
	taskOut := showDecode(t, taskRaw)
	if taskOut.Summary != "0 units" {
		t.Errorf("empty task summary = %q, want 0 units", taskOut.Summary)
	}

	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Empty unit"})[0]
	unitRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	unitMap := showObject(t, unitRaw)
	showAssertEmptyArray(t, "unit.children", unitMap["children"])
	showAssertEmptyArray(t, "unit.dependencies", unitMap["dependencies"])
	showAssertEmptyArray(t, "unit.dependents", unitMap["dependents"])
	showAssertEmptyArray(t, "unit.decisions", unitMap["decisions"])
	showAssertEmptyArray(t, "unit.pendings", unitMap["pendings"])
	showAssertEmptyArray(t, "unit.metrics", unitMap["metrics"])
	showAssertEmptyArray(t, "unit.waits", unitMap["waits"])
	showAssertEmptyArray(t, "unit.origin_traces", unitMap["origin_traces"])
	unitOut := showDecode(t, unitRaw)
	if unitOut.Summary != "0 work items" {
		t.Errorf("empty unit summary = %q, want 0 work items", unitOut.Summary)
	}
	if unitOut.StartMet == nil || !*unitOut.StartMet || unitOut.BoardMet == nil || !*unitOut.BoardMet {
		t.Errorf("unit met = %v/%v, want true/true", unitOut.StartMet, unitOut.BoardMet)
	}

	now := e.f.clock.Now()
	e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingBlocker, Question: "no options",
		RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	e.seedDecision(decisionRow{
		ProjectID: e.app, At: now, By: e.sidPtr("architect"),
		Question: "no options", Choice: "c", Reason: "r", Undo: "u",
	})
	withPending := e.rawOK("engineer-1", map[string]string{})
	withMap := showObject(t, withPending)
	showAssertEmptyArray(t, "empty pending options", showObject(t, showArray(t, withMap["pendings"])[0])["options"])
	showAssertEmptyArray(t, "empty decision options", showObject(t, showArray(t, withMap["decisions"])[0])["options"])
}

// TestShowProjectsIsolated checks project overviews and named items do not mix records across projects and reject mismatched projects.
func TestShowProjectsIsolated(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	now := e.f.clock.Now()
	appUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "App unit", "issue": 20})[0]
	webUnit := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit", "issue": 21})[0]
	appPending := e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingBlocker, Question: "app pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	webPending := e.seedPending(pendingRow{
		ProjectID: e.web, Kind: PendingBlocker, Question: "web pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	appDecision := e.seedDecision(decisionRow{
		ProjectID: e.app, At: now, By: e.sidPtr("architect"), Question: "app decision",
		Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	webDecision := e.seedDecision(decisionRow{
		ProjectID: e.web, At: now, By: e.sidPtr("architect"), Question: "web decision",
		Options: showOptions("b"), Choice: "b", Reason: "r", Undo: "u",
	})
	appItemPending := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(appUnit), Kind: PendingDecision,
		Question: "app item pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	webItemPending := e.seedPending(pendingRow{
		ProjectID: e.web, ItemID: showItemPtr(webUnit), Kind: PendingDecision,
		Question: "web item pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	appItemDecision := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(appUnit), At: now, By: e.sidPtr("architect"),
		Question: "app item decision", Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	webItemDecision := e.seedDecision(decisionRow{
		ProjectID: e.web, ItemID: showItemPtr(webUnit), At: now, By: e.sidPtr("architect"),
		Question: "web item decision", Options: showOptions("b"), Choice: "b", Reason: "r", Undo: "u",
	})

	out := e.callOK("engineer-1", map[string]string{})
	if out.Project != "example/app" {
		t.Fatalf("project = %q", out.Project)
	}
	if len(out.Items) != 1 || out.Items[0].ID != int64(appUnit) {
		t.Errorf("app items = %+v, want only %d", out.Items, appUnit)
	}
	if len(out.Pendings) != 2 || out.Pendings[0].ID != int64(appPending) || out.Pendings[1].ID != int64(appItemPending) {
		t.Errorf("app pendings = %+v, want %d and %d", out.Pendings, appPending, appItemPending)
	}
	if len(out.Decisions) != 1 || out.Decisions[0].ID != int64(appDecision) {
		t.Errorf("app decisions = %+v, want only %d", out.Decisions, appDecision)
	}
	if len(out.OtherProjects) != 1 || out.OtherProjects[0] != (ledgerOtherProject{Project: "example/web", Open: 1}) {
		t.Errorf("other_projects = %+v, want example/web open 1", out.OtherProjects)
	}

	webOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(webUnit), 10)})
	if webOut.Item.ID != int64(webUnit) {
		t.Fatalf("web item = %d, want %d", webOut.Item.ID, webUnit)
	}
	if len(webOut.Pendings) != 1 || webOut.Pendings[0].ID != int64(webItemPending) {
		t.Errorf("web item pendings = %+v, want only %d", webOut.Pendings, webItemPending)
	}
	if len(webOut.Decisions) != 1 || webOut.Decisions[0].ID != int64(webItemDecision) {
		t.Errorf("web item decisions = %+v, want only %d", webOut.Decisions, webItemDecision)
	}
	for _, id := range []int64{
		int64(appPending), int64(webPending), int64(appDecision), int64(webDecision),
		int64(appItemPending), int64(appItemDecision),
	} {
		for _, p := range webOut.Pendings {
			if p.ID == id {
				t.Errorf("web item pendings contains app record %d", id)
			}
		}
		for _, d := range webOut.Decisions {
			if d.ID == id {
				t.Errorf("web item decisions contains app record %d", id)
			}
		}
	}
	e.wantError("engineer-1", map[string]string{
		"item": strconv.FormatInt(int64(webUnit), 10), "project": "example/app",
	}, apperr.InvalidArgument)
	e.wantError("engineer-1", map[string]string{
		"item": strconv.FormatInt(int64(appUnit), 10), "project": "example/web",
	}, apperr.InvalidArgument)
	webExplicit := e.callOK("engineer-1", map[string]string{
		"item": strconv.FormatInt(int64(webUnit), 10), "project": "example/web",
	})
	if webExplicit.Item.ID != int64(webUnit) {
		t.Errorf("web item with explicit project = %d, want %d", webExplicit.Item.ID, webUnit)
	}
}

// TestShowSnapshotIsolation checks named item and project overview reads do not include rows committed by another connection after the first query.
func TestShowSnapshotIsolation(t *testing.T) {
	t.Parallel()
	t.Run("named item", func(t *testing.T) {
		t.Parallel()
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feat/u"})
		note := "committed-after-first-query"

		errCh, wait := showRunAfterFirstQuery(t, e, func() error {
			return commitEventDuringRead(e.f, unit, note)
		})
		out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
		if err := wait(); err != nil {
			t.Fatalf("committing event from another connection: %v", err)
		}
		if err := <-errCh; err != nil {
			t.Fatalf("query callback: %v", err)
		}
		for _, evt := range out.Events {
			if evt.Note == note {
				t.Errorf("response contains event committed after the first query: %+v", evt)
			}
		}
		var count int
		if err := e.f.db.Raw("SELECT count(*) FROM events WHERE item_id = ? AND note = ?", unit, note).Scan(&count).Error; err != nil {
			t.Fatalf("counting committed event: %v", err)
		}
		if count != 1 {
			t.Errorf("committed event count = %d, want 1", count)
		}
	})

	t.Run("project overview", func(t *testing.T) {
		t.Parallel()
		e := newShowEnv(t)
		other := e.f.external.addProject("committed/project")
		e.create("engineer-1", "other/lib", map[string]any{"kind": "unit", "title": "Existing other"})
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feat/u"})
		unitPending := e.seedPending(pendingRow{
			ProjectID: e.app, ItemID: showItemPtr(unit), Kind: PendingDecision,
			Question: "existing unit pending", RaisedAt: e.f.clock.Now(), RaisedBy: e.sidPtr("architect"),
		})
		engineer := e.sid("engineer-1")
		architect := e.sid("architect")
		marker := "committed-after-first-query"

		errCh, wait := showRunAfterFirstQuery(t, e, func() error {
			return commitProjectRowsDuringRead(e.f, e.app, e.lib, other, unit, engineer, architect, marker)
		})
		out := e.callOK("engineer-1", map[string]string{})
		if err := wait(); err != nil {
			t.Fatalf("committing rows from another connection: %v", err)
		}
		if err := <-errCh; err != nil {
			t.Fatalf("query callback: %v", err)
		}
		if len(out.Items) != 1 || out.Items[0].ID != int64(unit) || out.Items[0].Status != EventStarted.Label() {
			t.Errorf("items = %+v, want only unit %d started", out.Items, unit)
		}
		for _, item := range out.Items {
			if item.Title == marker {
				t.Errorf("response contains item committed after the first query: %+v", item)
			}
		}
		if len(out.Pendings) != 1 || out.Pendings[0].ID != int64(unitPending) ||
			out.Pendings[0].Item == nil || out.Pendings[0].Item.ID != int64(unit) ||
			out.Pendings[0].Item.Status != EventStarted.Label() {
			t.Errorf("pendings = %+v, want only existing pending %d for started unit %d", out.Pendings, unitPending, unit)
		}
		for _, pending := range out.Pendings {
			if pending.Question == marker {
				t.Errorf("response contains pending committed after the first query: %+v", pending)
			}
		}
		if len(out.Decisions) != 0 {
			t.Errorf("decisions = %+v, want none", out.Decisions)
		}
		wantOther := []ledgerOtherProject{{Project: "other/lib", Open: 1}}
		if !slices.Equal(out.OtherProjects, wantOther) {
			t.Errorf("other_projects = %+v, want %+v", out.OtherProjects, wantOther)
		}
		for _, project := range out.OtherProjects {
			if project.Project == "committed/project" {
				t.Errorf("response contains other project committed after the first query: %+v", project)
			}
		}
		var count int
		if err := e.f.db.Raw("SELECT count(*) FROM items WHERE title = ?", marker).Scan(&count).Error; err != nil {
			t.Fatalf("counting committed item: %v", err)
		}
		if count != 3 {
			t.Errorf("committed item count = %d, want 3", count)
		}
	})
}

func showRunAfterFirstQuery(t *testing.T, e *showEnv, commit func() error) (<-chan error, func() error) {
	t.Helper()
	var once sync.Once
	errCh := make(chan error, 1)
	fired := make(chan struct{})
	var mu sync.Mutex
	var callbackErr error
	callback := func(tx *gorm.DB) {
		once.Do(func() {
			defer close(fired)
			err := commit()
			mu.Lock()
			callbackErr = err
			mu.Unlock()
		})
	}
	if err := e.f.db.Callback().Query().After("gorm:query").Register("show-test:after-first-query", callback); err != nil {
		t.Fatalf("registering query callback: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove("show-test:after-first-query"); err != nil {
			t.Errorf("removing query callback: %v", err)
		}
	})
	return errCh, func() error {
		select {
		case <-fired:
		default:
			t.Fatal("query callback did not run during the read")
		}
		mu.Lock()
		defer mu.Unlock()
		errCh <- callbackErr
		return callbackErr
	}
}

func commitEventDuringRead(f *fixture, item ItemID, note string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := f.db.DB()
	if err != nil {
		return err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	var position int
	if err := conn.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(position), 0) + 1 FROM events WHERE item_id = ?", item).Scan(&position); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO events (item_id, position, at, event, note) VALUES (?, ?, ?, ?, ?)`,
		item, position, f.clock.Now(), EventReplanned, note); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func commitProjectRowsDuringRead(
	f *fixture,
	current, existingOther, other external.ProjectID,
	unit ItemID,
	engineer, architect session.SessionID,
	marker string,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := f.db.DB()
	if err != nil {
		return err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	now := f.clock.Now()
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO items (project_id, kind, title, owner) VALUES (?, ?, ?, ?)`,
		current, KindUnit, marker, engineer); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO items (project_id, kind, title, owner) VALUES (?, ?, ?, ?)`,
		existingOther, KindUnit, marker, engineer); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO items (project_id, kind, title, owner) VALUES (?, ?, ?, ?)`,
		other, KindUnit, marker, engineer); err != nil {
		return err
	}
	var position int
	if err := conn.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(position), 0) + 1 FROM events WHERE item_id = ?", unit).Scan(&position); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO events (item_id, position, at, event, note) VALUES (?, ?, ?, ?, ?)`,
		unit, position, now, string(EventCompleted), marker); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO pending (project_id, kind, question, raised_at, raised_by) VALUES (?, ?, ?, ?, ?)`,
		current, PendingBlocker, marker, now, architect); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO decisions (project_id, at, "by", question) VALUES (?, ?, ?, ?)`,
		current, now, architect, marker); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// TestShowWhileWriteLockHeld checks both show modes still read while another connection holds the write lock.
func TestShowWhileWriteLockHeld(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool, err := e.f.db.DB()
	if err != nil {
		t.Fatalf("opening pool: %v", err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("taking writer connection: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		t.Fatalf("taking write lock: %v", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
	}()

	projectOut := e.callOK("engineer-1", map[string]string{})
	if len(projectOut.Items) != 1 || projectOut.Items[0].ID != int64(unit) {
		t.Errorf("project items while write lock held = %+v, want unit %d", projectOut.Items, unit)
	}
	itemOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	if itemOut.Item.ID != int64(unit) {
		t.Errorf("item while write lock held = %d, want %d", itemOut.Item.ID, unit)
	}
}

// TestShowToolDescription checks the tool descriptor has the expected identity and no suggestion wording.
func TestShowToolDescription(t *testing.T) {
	t.Parallel()
	tl := showTool()
	if !tl.implemented() {
		t.Fatal("showTool is not implemented")
	}
	desc := tl.operation.Descriptor()
	if desc.ID != "ledger.show" || desc.Method != http.MethodGet || desc.Path != "/ledger/show" {
		t.Errorf("operation = %s %s %s, want ledger.show GET /ledger/show", desc.ID, desc.Method, desc.Path)
	}
	if tl.spec.Endpoint != apiEndpoint || tl.spec.Prefix != "api" || tl.spec.Version != "v1" {
		t.Errorf("spec = %+v", tl.spec)
	}
	for _, text := range []string{desc.Summary, desc.Description} {
		for _, banned := range []string{"please", "next", "should", "can", "suggest"} {
			if strings.Contains(text, banned) {
				t.Errorf("tool description %q contains suggestion wording %q", text, banned)
			}
		}
	}
}

// TestShowEventsOrderAndBackfill checks events are ordered by ledger position and a backfilled event carries the recording time and backfilled flag.
func TestShowEventsOrderAndBackfill(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	createdAt := e.f.clock.Now()
	e.f.clock.Advance(time.Minute)
	approvedAt := e.f.clock.Now()
	approved := e.event("architect", newEvent{Item: unit, Event: EventApproved})
	e.f.clock.Advance(2 * time.Minute)
	backfillAt := e.f.clock.Now()
	e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1", Before: approved})

	out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	wantNames := []Event{EventCreated, EventSubmitted, EventApproved}
	if len(out.Events) != len(wantNames) {
		t.Fatalf("events = %+v, want %d", out.Events, len(wantNames))
	}
	for i, want := range wantNames {
		if out.Events[i].Event != want {
			t.Errorf("events[%d].event = %q, want %q", i, out.Events[i].Event, want)
		}
		wantBackfilled := want == EventSubmitted
		if out.Events[i].Backfilled != wantBackfilled {
			t.Errorf("events[%d].backfilled = %v, want %v", i, out.Events[i].Backfilled, wantBackfilled)
		}
	}
	if !out.Events[0].At.Equal(createdAt) {
		t.Errorf("created at = %v, want %v", out.Events[0].At, createdAt)
	}
	if !out.Events[1].At.Equal(backfillAt) {
		t.Errorf("backfilled submitted at = %v, want %v", out.Events[1].At, backfillAt)
	}
	if !out.Events[2].At.Equal(approvedAt) {
		t.Errorf("approved at = %v, want %v", out.Events[2].At, approvedAt)
	}
}

// TestShowPendingItemEnded checks a pending item attached to an ended item returns the item object even though the overview omits ended items.
func TestShowPendingItemEnded(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Ended unit", "issue": 12})[0]
	e.event("engineer-1", newEvent{Item: unit, Event: EventWithdrawn, Note: "done"})
	e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), Kind: PendingDecision,
		Question: "follow up?", RaisedAt: e.f.clock.Now(), RaisedBy: e.sidPtr("architect"),
	})

	out := e.callOK("engineer-1", map[string]string{})
	if len(out.Items) != 0 {
		t.Fatalf("items = %+v, want ended unit omitted", out.Items)
	}
	if len(out.Pendings) != 1 || out.Pendings[0].Item == nil {
		t.Fatalf("pendings = %+v, want one pending item", out.Pendings)
	}
	ref := out.Pendings[0].Item
	if ref.ID != int64(unit) || ref.Kind != KindUnit || ref.Title != "Ended unit" ||
		ref.Issue == nil || *ref.Issue != "example/app#12" || ref.Status != EventWithdrawn.Label() {
		t.Errorf("pending item = %+v, want ended unit %d", ref, unit)
	}
}

// TestShowPendingItemReusesProjectState checks pendings pointing at overview items do not reread their events, while pendings pointing at omitted items still load them.
func TestShowPendingItemReusesProjectState(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	open := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Open unit", "issue": 12})[0]
	e.event("architect", newEvent{Item: open, Event: EventDispatched, Assignee: e.sid("engineer-1")})

	var before ledgerShowOutput
	baseRows := countEventRowsRead(t, e.f.db, func() {
		before = e.callOK("engineer-1", map[string]string{})
	})
	if ids := showItemIDs(before.Items); !slices.Equal(ids, []ItemID{open}) {
		t.Fatalf("items = %v, want [%d]", ids, open)
	}
	if len(before.Pendings) != 0 {
		t.Fatalf("pendings = %+v, want none", before.Pendings)
	}
	if baseRows != 2 {
		t.Fatalf("event rows read = %d, want 2", baseRows)
	}

	pendingID := e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(open), Kind: PendingDecision,
		Question: "follow up?", RaisedAt: e.f.clock.Now(), RaisedBy: e.sidPtr("architect"),
	})
	var withPending ledgerShowOutput
	pendingRows := countEventRowsRead(t, e.f.db, func() {
		withPending = e.callOK("engineer-1", map[string]string{})
	})
	if pendingRows != baseRows {
		t.Fatalf("event rows read after adding pending on open item = %d, want %d", pendingRows, baseRows)
	}
	if len(withPending.Pendings) != 1 || withPending.Pendings[0].Item == nil {
		t.Fatalf("pendings = %+v, want one pending with item", withPending.Pendings)
	}
	if withPending.Pendings[0].ID != int64(pendingID) {
		t.Errorf("pending id = %d, want %d", withPending.Pendings[0].ID, pendingID)
	}
	ref := withPending.Pendings[0].Item
	if ref.ID != int64(open) || ref.Kind != KindUnit || ref.Title != "Open unit" ||
		ref.Issue == nil || *ref.Issue != "example/app#12" || ref.Status != EventDispatched.Label() {
		t.Errorf("pending item = %+v, want open unit %d", ref, open)
	}

	ended := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Ended unit", "issue": 13})[0]
	e.event("engineer-1", newEvent{Item: ended, Event: EventWithdrawn})
	e.seedPending(pendingRow{
		ProjectID: e.app, ItemID: showItemPtr(ended), Kind: PendingDecision,
		Question: "follow up ended?", RaisedAt: e.f.clock.Now(), RaisedBy: e.sidPtr("architect"),
	})
	var withEnded ledgerShowOutput
	endedRows := countEventRowsRead(t, e.f.db, func() {
		withEnded = e.callOK("engineer-1", map[string]string{})
	})
	if endedRows != baseRows+2 {
		t.Fatalf("event rows read after adding pending on ended item = %d, want %d", endedRows, baseRows+2)
	}
	if ids := showItemIDs(withEnded.Items); !slices.Equal(ids, []ItemID{open}) {
		t.Errorf("items = %v, want only open unit %d", ids, open)
	}
	if len(withEnded.Pendings) != 2 || withEnded.Pendings[1].Item == nil {
		t.Fatalf("pendings = %+v, want two pendings with items", withEnded.Pendings)
	}
	endedRef := withEnded.Pendings[1].Item
	if endedRef.ID != int64(ended) || endedRef.Kind != KindUnit || endedRef.Title != "Ended unit" ||
		endedRef.Issue == nil || *endedRef.Issue != "example/app#13" || endedRef.Status != EventWithdrawn.Label() {
		t.Errorf("ended pending item = %+v, want ended unit %d", endedRef, ended)
	}
}

// TestShowProjectReadsEventsOnce checks the default overview reads every open item's events once and skips ended items' events.
func TestShowProjectReadsEventsOnce(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	openA := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Open A"})[0]
	e.event("architect", newEvent{Item: openA, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	e.event("engineer-1", newEvent{Item: openA, Event: EventStarted})
	openB := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Open B"})[0]
	e.event("engineer-1", newEvent{Item: openB, Event: EventReplanned})
	ended := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Ended"})[0]
	e.event("engineer-1", newEvent{Item: ended, Event: EventWithdrawn})

	var out ledgerShowOutput
	rows := countEventRowsRead(t, e.f.db, func() {
		out = e.callOK("engineer-1", map[string]string{})
	})
	if ids := showItemIDs(out.Items); !slices.Equal(ids, []ItemID{openA, openB}) {
		t.Fatalf("items = %v, want [%d %d]", ids, openA, openB)
	}
	if rows != 5 {
		t.Fatalf("event rows read = %d, want 5", rows)
	}
}

func showItemIDs(items []ledgerListItem) []ItemID {
	out := make([]ItemID, len(items))
	for i, item := range items {
		out[i] = ItemID(item.ID)
	}
	return out
}

// TestShowDependentMetValues checks dependents report each waiting dependency's own met value and matched until and blocks.
func TestShowDependentMetValues(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	target := e.create("architect", "", map[string]any{"kind": "unit", "title": "Target"})[0]
	e.event("engineer-1", newEvent{Item: target, Event: EventStarted})
	waiter := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Waiter",
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(target), 10), "until": "started", "blocks": "start", "reason": "met"},
			{"on": strconv.FormatInt(int64(target), 10), "until": "approved", "blocks": "start", "reason": "unmet same blocks"},
			{"on": strconv.FormatInt(int64(target), 10), "until": "started", "blocks": "board", "reason": "met other blocks"},
			{"on": strconv.FormatInt(int64(target), 10), "until": "approved", "blocks": "board", "reason": "unmet"},
		},
	})[0]

	type depKey struct {
		until  Event
		blocks Step
	}
	wantMet := map[depKey]bool{
		{until: EventStarted, blocks: StepStart}:  true,
		{until: EventApproved, blocks: StepStart}: false,
		{until: EventStarted, blocks: StepBoard}:  true,
		{until: EventApproved, blocks: StepBoard}: false,
	}

	out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(target), 10)})
	if len(out.Dependents) != len(wantMet) {
		t.Fatalf("dependents = %+v, want %d", out.Dependents, len(wantMet))
	}
	for _, dep := range out.Dependents {
		if dep.Item.ID != int64(waiter) {
			t.Errorf("dependent item = %d, want %d", dep.Item.ID, waiter)
		}
		want, ok := wantMet[depKey{until: dep.Until, blocks: dep.Blocks}]
		if !ok {
			t.Errorf("unexpected dependent until=%q blocks=%q", dep.Until, dep.Blocks)
			continue
		}
		if dep.Met != want {
			t.Errorf("dependent until=%q blocks=%q met = %v, want %v", dep.Until, dep.Blocks, dep.Met, want)
		}
	}

	waiterOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(waiter), 10)})
	if len(waiterOut.Dependencies) != len(wantMet) {
		t.Fatalf("dependencies = %+v, want %d", waiterOut.Dependencies, len(wantMet))
	}
	for _, dep := range waiterOut.Dependencies {
		if dep.On.ID != int64(target) {
			t.Errorf("dependency on = %d, want %d", dep.On.ID, target)
		}
		want, ok := wantMet[depKey{until: dep.Until, blocks: dep.Blocks}]
		if !ok {
			t.Errorf("unexpected dependency until=%q blocks=%q", dep.Until, dep.Blocks)
			continue
		}
		if dep.Met != want {
			t.Errorf("dependency until=%q blocks=%q met = %v, want %v", dep.Until, dep.Blocks, dep.Met, want)
		}
	}
}

// TestShowDependencyMetMatchesUntilAndBlocks checks dependency matching distinguishes until and blocks.
func TestShowDependencyMetMatchesUntilAndBlocks(t *testing.T) {
	t.Parallel()
	deps := []Dependency{
		{On: 1, Until: EventStarted, Blocks: StepStart, Met: true},
		{On: 1, Until: EventStarted, Blocks: StepBoard, Met: false},
		{On: 1, Until: EventApproved, Blocks: StepStart, Met: false},
	}
	if met, found := showDependencyMet(deps, 1, EventStarted, StepBoard); !found || met {
		t.Errorf("showDependencyMet(started, board) = %v, %v; want false, true", met, found)
	}
	if met, found := showDependencyMet(deps, 1, EventApproved, StepStart); !found || met {
		t.Errorf("showDependencyMet(approved, start) = %v, %v; want false, true", met, found)
	}
	if met, found := showDependencyMet(deps, 2, EventStarted, StepStart); found || met {
		t.Errorf("showDependencyMet(other item) = %v, %v; want false, false", met, found)
	}
}

// TestShowCrossProjectDependency checks a dependency on another project's item shows its issue and met value from both sides.
func TestShowCrossProjectDependency(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	webUnit := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit", "issue": 41})[0]
	appUnit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "App unit", "issue": 42,
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(webUnit), 10), "until": "started", "blocks": "start", "reason": "wait for web"},
		},
	})[0]

	appOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(appUnit), 10)})
	if len(appOut.Dependencies) != 1 {
		t.Fatalf("dependencies = %+v, want 1", appOut.Dependencies)
	}
	on := appOut.Dependencies[0].On
	if on.ID != int64(webUnit) || on.Issue == nil || *on.Issue != "example/web#41" ||
		appOut.Dependencies[0].Met || appOut.StartMet == nil || *appOut.StartMet {
		t.Errorf("app dependency = %+v start_met = %v", appOut.Dependencies[0], appOut.StartMet)
	}
	webOut := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(webUnit), 10)})
	if len(webOut.Dependents) != 1 || webOut.Dependents[0].Item.ID != int64(appUnit) ||
		webOut.Dependents[0].Item.Issue == nil || *webOut.Dependents[0].Item.Issue != "example/app#42" ||
		webOut.Dependents[0].Met {
		t.Errorf("web dependents = %+v, want unmet app unit", webOut.Dependents)
	}

	e.event("engineer-1", newEvent{Item: webUnit, Event: EventStarted})
	appAfter := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(appUnit), 10)})
	if len(appAfter.Dependencies) != 1 || !appAfter.Dependencies[0].Met ||
		appAfter.StartMet == nil || !*appAfter.StartMet {
		t.Errorf("after web start dependency = %+v start_met = %v, want met", appAfter.Dependencies, appAfter.StartMet)
	}
	webAfter := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(webUnit), 10)})
	if len(webAfter.Dependents) != 1 || !webAfter.Dependents[0].Met {
		t.Errorf("after web start dependents = %+v, want met", webAfter.Dependents)
	}
}

// TestShowExplicitProjectOverview checks naming a project without an item returns that project's overview and other projects.
func TestShowExplicitProjectOverview(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	now := e.f.clock.Now()
	e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "App unit"})
	webUnit := e.create("engineer-1", "example/web", map[string]any{"kind": "unit", "title": "Web unit"})[0]
	e.seedPending(pendingRow{
		ProjectID: e.app, Kind: PendingBlocker, Question: "app pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	webPending := e.seedPending(pendingRow{
		ProjectID: e.web, Kind: PendingBlocker, Question: "web pending", RaisedAt: now, RaisedBy: e.sidPtr("architect"),
	})
	e.seedDecision(decisionRow{
		ProjectID: e.app, At: now, By: e.sidPtr("architect"), Question: "app decision",
		Options: showOptions("a"), Choice: "a", Reason: "r", Undo: "u",
	})
	webDecision := e.seedDecision(decisionRow{
		ProjectID: e.web, At: now, By: e.sidPtr("architect"), Question: "web decision",
		Options: showOptions("b"), Choice: "b", Reason: "r", Undo: "u",
	})

	out := e.callOK("engineer-1", map[string]string{"project": "example/web"})
	if out.Project != "example/web" {
		t.Fatalf("project = %q, want example/web", out.Project)
	}
	if ids := showItemIDs(out.Items); !slices.Equal(ids, []ItemID{webUnit}) {
		t.Errorf("items = %v, want only web unit %d", ids, webUnit)
	}
	if len(out.Pendings) != 1 || out.Pendings[0].ID != int64(webPending) || out.Pendings[0].Question != "web pending" {
		t.Errorf("pendings = %+v, want only web pending %d", out.Pendings, webPending)
	}
	if len(out.Decisions) != 1 || out.Decisions[0].ID != int64(webDecision) || out.Decisions[0].Question != "web decision" {
		t.Errorf("decisions = %+v, want only web decision %d", out.Decisions, webDecision)
	}
	foundApp := false
	for _, other := range out.OtherProjects {
		if other.Project == "example/app" {
			foundApp = true
			if other.Open != 1 {
				t.Errorf("other_projects example/app open = %d, want 1", other.Open)
			}
		}
	}
	if !foundApp {
		t.Errorf("other_projects = %+v, want example/app", out.OtherProjects)
	}
}

// TestShowDecisionSourcesAndCorrections checks project decisions include their source, recorder, empty user fields and ordered correction history.
func TestShowDecisionSourcesAndCorrections(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	sessionID := e.decide("architect", map[string]any{
		"project":  "example/app",
		"question": "Which database?",
		"options":  []string{"sqlite", "postgres"},
		"choice":   "sqlite",
		"reason":   "single binary",
		"undo":     "restore the file",
	})
	userID := e.decide("architect", map[string]any{
		"project":  "example/app",
		"source":   "user",
		"question": "Ship it?",
		"choice":   "yes",
	})
	e.f.clock.Advance(time.Minute)
	firstCorrectionAt := e.f.clock.Now()
	e.correct("architect", map[string]any{
		"decision": userID,
		"why":      "user worded it differently",
		"question": "Export as CSV?",
	})
	e.f.clock.Advance(time.Minute)
	secondCorrectionAt := e.f.clock.Now()
	e.correct("engineer-1", map[string]any{
		"decision": userID,
		"why":      "clarified the choice",
		"choice":   "yes, CSV only",
	})

	raw := e.rawOK("engineer-1", map[string]string{})
	decisionsRaw := showArray(t, showObject(t, raw)["decisions"])
	if len(decisionsRaw) != 2 {
		t.Fatalf("decisions = %s, want 2", decisionsRaw)
	}
	for i, decisionRaw := range decisionsRaw {
		showAssertKeys(t, fmt.Sprintf("decisions[%d]", i), decisionRaw,
			"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
	}
	out := showDecode(t, raw)
	if len(out.Decisions) != 2 {
		t.Fatalf("decoded decisions = %+v, want 2", out.Decisions)
	}
	sessionDecision := out.Decisions[0]
	if sessionDecision.ID != sessionID || sessionDecision.Source != "session" ||
		sessionDecision.By != "architect" ||
		!slices.Equal(sessionDecision.Options, []string{"sqlite", "postgres"}) ||
		sessionDecision.Reason != "single binary" || sessionDecision.Undo != "restore the file" ||
		len(sessionDecision.Corrections) != 0 {
		t.Errorf("session decision = %+v", sessionDecision)
	}
	userDecision := out.Decisions[1]
	if userDecision.ID != userID || userDecision.Source != "user" || userDecision.By != "architect" ||
		userDecision.Question != "Export as CSV?" || userDecision.Choice != "yes, CSV only" ||
		!slices.Equal(userDecision.Options, []string{}) || userDecision.Reason != "" || userDecision.Undo != "" {
		t.Errorf("user decision = %+v", userDecision)
	}
	if len(userDecision.Corrections) != 2 {
		t.Fatalf("user decision corrections = %+v, want 2", userDecision.Corrections)
	}
	first, second := userDecision.Corrections[0], userDecision.Corrections[1]
	if !first.At.Equal(firstCorrectionAt) || first.By != "architect" || first.Why != "user worded it differently" ||
		len(first.Before) != 1 || string(first.Before["question"]) != `"Ship it?"` {
		t.Errorf("first correction = %+v", first)
	}
	if !second.At.Equal(secondCorrectionAt) || second.By != "engineer-1" || second.Why != "clarified the choice" ||
		len(second.Before) != 1 || string(second.Before["choice"]) != `"yes"` {
		t.Errorf("second correction = %+v", second)
	}

	userRaw := showObject(t, decisionsRaw[1])
	if string(userRaw["options"]) != `[]` || string(userRaw["reason"]) != `""` || string(userRaw["undo"]) != `""` ||
		string(userRaw["source"]) != `"user"` {
		t.Errorf("user decision raw = %s", decisionsRaw[1])
	}
	correctionsRaw := showArray(t, userRaw["corrections"])
	if len(correctionsRaw) != 2 {
		t.Fatalf("decision corrections raw = %s, want 2", userRaw["corrections"])
	}
	for i, correctionRaw := range correctionsRaw {
		showAssertKeys(t, fmt.Sprintf("decision correction[%d]", i), correctionRaw, "at", "by", "why", "before")
	}
	showAssertKeys(t, "first decision correction before", showObject(t, correctionsRaw[0])["before"], "question")
	showAssertKeys(t, "second decision correction before", showObject(t, correctionsRaw[1])["before"], "choice")
	if got := string(showObject(t, showObject(t, correctionsRaw[0])["before"])["question"]); got != `"Ship it?"` {
		t.Errorf("first decision correction before question = %s", got)
	}
	if got := string(showObject(t, showObject(t, correctionsRaw[1])["before"])["choice"]); got != `"yes"` {
		t.Errorf("second decision correction before choice = %s", got)
	}
}

// TestShowEventReportedContentAndCauses checks event new fields, cause texts, correction history, and that corrections leave derived state and event order unchanged.
func TestShowEventReportedContentAndCauses(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	depTarget := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Dep", "issue": 10})[0]
	e.event("architect", newEvent{Item: depTarget, Event: EventApproved})
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit", "issue": 44,
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(int64(depTarget), 10), "until": "approved", "blocks": "start", "reason": "needs approval"},
		},
	})[0]

	webUnit := e.create("web-architect", "example/web", map[string]any{"kind": "unit", "title": "Web unit", "issue": 7})[0]
	webLanded := e.event("web-architect", newEvent{Item: webUnit, Event: EventLanded})
	noIssueUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "No issue"})[0]
	noIssueEvent := e.event("engineer-1", newEvent{Item: noIssueUnit, Event: EventApproved})
	deletedUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Deleted target", "issue": 9})[0]
	deletedTargetEvent := e.event("engineer-1", newEvent{Item: deletedUnit, Event: EventSubmitted, Note: "wrong"})
	e.deleteEvent(deletedTargetEvent, "engineer-1", "recorded by mistake")

	now := e.f.clock.Now()
	decisionTarget := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), At: now, By: e.sidPtr("architect"),
		Source: "user", Question: "Use CSV?", Choice: "yes",
	})
	itemDecision := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), At: now, By: e.sidPtr("architect"),
		Source: "user", Question: "Original?", Choice: "a",
	})
	pendingTarget := e.seedPending(pendingRow{
		ProjectID: e.web, Kind: PendingDecision, Question: "Deploy?", Context: "ctx",
		RaisedAt: now, RaisedBy: e.sidPtr("web-architect"),
	})

	recordedAt := e.f.clock.Now()
	occurredAt := recordedAt.Add(-time.Hour)
	commitAt := recordedAt.Add(-24 * time.Hour)
	causes := []Cause{
		{Kind: causeKindDecision, ID: int64(decisionTarget)},
		{Kind: causeKindEvent, ID: int64(webLanded)},
		{Kind: causeKindPending, ID: int64(pendingTarget)},
		{Kind: causeKindEvent, ID: int64(deletedTargetEvent)},
		{Kind: causeKindEvent, ID: int64(noIssueEvent)},
	}
	submittedID := e.event("engineer-1", newEvent{
		Item: unit, Event: EventSubmitted, Commit: "abc123", CommitAt: commitAt,
		Note: "submit", Reason: "ready", OccurredAt: occurredAt, Causes: causes,
	})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), EventID: showEventPtr(submittedID),
		Name: "tokens", Value: 42, At: recordedAt,
	})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), EventID: showEventPtr(submittedID),
		Name: "custom-cost", Value: 1.5, At: recordedAt,
	})
	e.event("architect", newEvent{Item: unit, Event: EventApproved})

	before := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	beforeEventIDs := showEventIDs(before.Events)
	beforeStatus := before.Item.Status
	beforeStatusAt := before.Item.StatusAt
	beforeDependencies := before.Dependencies

	e.f.clock.Advance(time.Minute)
	firstCorrectionAt := e.f.clock.Now()
	e.correct("engineer-1", map[string]any{
		"event":  int64(submittedID),
		"why":    "clarify reason",
		"reason": "ready for review",
	})
	e.f.clock.Advance(time.Minute)
	secondCorrectionAt := e.f.clock.Now()
	e.correct("architect", map[string]any{
		"event": int64(submittedID),
		"why":   "clarify note",
		"note":  "submitted for review",
	})
	e.f.clock.Advance(time.Minute)
	decisionCorrectionAt := e.f.clock.Now()
	e.correct("architect", map[string]any{
		"decision": int64(itemDecision),
		"why":      "user corrected wording",
		"question": "Corrected?",
	})

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	out := showDecode(t, raw)
	if out.Item.Status != beforeStatus || !out.Item.StatusAt.Equal(beforeStatusAt) {
		t.Errorf("item status after corrections = %q at %v, want %q at %v",
			out.Item.Status, out.Item.StatusAt, beforeStatus, beforeStatusAt)
	}
	if !reflect.DeepEqual(out.Dependencies, beforeDependencies) {
		t.Errorf("dependencies after corrections = %+v, want %+v", out.Dependencies, beforeDependencies)
	}
	afterEventIDs := showEventIDs(out.Events)
	if !slices.Equal(beforeEventIDs, afterEventIDs) {
		t.Errorf("event order after corrections = %v, want %v", afterEventIDs, beforeEventIDs)
	}

	var submitted *ledgerEvent
	for i := range out.Events {
		if out.Events[i].ID == int64(submittedID) {
			submitted = &out.Events[i]
		}
	}
	if submitted == nil {
		t.Fatalf("submitted event %d is missing from %+v", submittedID, out.Events)
	}
	if submitted.Reason != "ready for review" || submitted.Note != "submitted for review" || submitted.Commit != "abc123" {
		t.Errorf("submitted content = %+v", submitted)
	}
	if submitted.OccurredAt == nil || !submitted.OccurredAt.Equal(occurredAt) {
		t.Errorf("occurred_at = %v, want %v", submitted.OccurredAt, occurredAt)
	}
	if submitted.CommitAt == nil || !submitted.CommitAt.Equal(commitAt) {
		t.Errorf("commit_at = %v, want %v", submitted.CommitAt, commitAt)
	}
	wantMetrics := map[string]float64{"tokens": 42, "custom-cost": 1.5}
	if !reflect.DeepEqual(submitted.Metrics, wantMetrics) {
		t.Errorf("event metrics = %v, want %v", submitted.Metrics, wantMetrics)
	}
	wantCauses := []ledgerCause{
		{Kind: causeKindDecision, ID: int64(decisionTarget), Text: fmt.Sprintf("Decision %d (example/app): Use CSV?", decisionTarget)},
		{Kind: causeKindEvent, ID: int64(webLanded), Text: fmt.Sprintf("Unit %d (example/web#7) Landed", webUnit)},
		{Kind: causeKindPending, ID: int64(pendingTarget), Text: fmt.Sprintf("Pending %d (example/web): Deploy?", pendingTarget)},
		{Kind: causeKindEvent, ID: int64(deletedTargetEvent), Text: fmt.Sprintf("Unit %d (example/app#9) Submitted", deletedUnit), Deleted: true},
		{Kind: causeKindEvent, ID: int64(noIssueEvent), Text: fmt.Sprintf("Unit %d (example/app) Approved", noIssueUnit)},
	}
	if !slices.Equal(submitted.Causes, wantCauses) {
		t.Errorf("causes = %+v, want %+v", submitted.Causes, wantCauses)
	}
	if len(submitted.Corrections) != 2 {
		t.Fatalf("event corrections = %+v, want 2", submitted.Corrections)
	}
	first, second := submitted.Corrections[0], submitted.Corrections[1]
	if !first.At.Equal(firstCorrectionAt) || first.By != "engineer-1" || first.Why != "clarify reason" ||
		len(first.Before) != 1 || string(first.Before["reason"]) != `"ready"` {
		t.Errorf("first event correction = %+v", first)
	}
	if !second.At.Equal(secondCorrectionAt) || second.By != "architect" || second.Why != "clarify note" ||
		len(second.Before) != 1 || string(second.Before["note"]) != `"submit"` {
		t.Errorf("second event correction = %+v", second)
	}

	var correctedDecision *ledgerDecision
	for i := range out.Decisions {
		if out.Decisions[i].ID == int64(itemDecision) {
			correctedDecision = &out.Decisions[i]
		}
	}
	if correctedDecision == nil {
		t.Fatalf("decision %d is missing from %+v", itemDecision, out.Decisions)
	}
	if correctedDecision.Source != "user" || correctedDecision.Question != "Corrected?" ||
		!slices.Equal(correctedDecision.Options, []string{}) || correctedDecision.Reason != "" ||
		correctedDecision.Undo != "" || correctedDecision.By != "architect" {
		t.Errorf("corrected decision = %+v", correctedDecision)
	}
	if len(correctedDecision.Corrections) != 1 {
		t.Fatalf("corrected decision corrections = %+v, want 1", correctedDecision.Corrections)
	}
	decisionCorrection := correctedDecision.Corrections[0]
	if !decisionCorrection.At.Equal(decisionCorrectionAt) || decisionCorrection.By != "architect" ||
		decisionCorrection.Why != "user corrected wording" || len(decisionCorrection.Before) != 1 ||
		string(decisionCorrection.Before["question"]) != `"Original?"` {
		t.Errorf("decision correction = %+v", decisionCorrection)
	}

	unitMap := showObject(t, raw)
	eventsRaw := showArray(t, unitMap["events"])
	var submittedRaw json.RawMessage
	for _, eventRaw := range eventsRaw {
		eventMap := showObject(t, eventRaw)
		if string(eventMap["id"]) == strconv.FormatInt(int64(submittedID), 10) {
			submittedRaw = eventRaw
			break
		}
	}
	if submittedRaw == nil {
		t.Fatalf("submitted event raw is missing from %s", unitMap["events"])
	}
	showAssertKeys(t, "submitted event", submittedRaw,
		"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
		"reason", "causes", "occurred_at", "size", "commit_at", "metrics", "corrections",
		"backfilled", "deleted", "change")
	submittedMap := showObject(t, submittedRaw)
	sizeRaw, hasSize := submittedMap["size"]
	if !hasSize {
		t.Error("submitted event is missing size")
	} else {
		showAssertKeys(t, "submitted event size", sizeRaw, "state")
		if string(showObject(t, sizeRaw)["state"]) != `"pending"` {
			t.Errorf("submitted event size = %s, want pending", sizeRaw)
		}
	}
	if string(submittedMap["occurred_at"]) == "null" || string(submittedMap["commit_at"]) == "null" {
		t.Errorf("occurred_at/commit_at = %s/%s, want times", submittedMap["occurred_at"], submittedMap["commit_at"])
	}
	causesRaw := showArray(t, submittedMap["causes"])
	if len(causesRaw) != len(wantCauses) {
		t.Fatalf("causes raw = %s, want %d", submittedMap["causes"], len(wantCauses))
	}
	for i, causeRaw := range causesRaw {
		showAssertKeys(t, fmt.Sprintf("cause[%d]", i), causeRaw, "kind", "id", "text", "deleted")
	}
	if string(showObject(t, causesRaw[3])["deleted"]) != "true" {
		t.Errorf("deleted cause deleted = %s, want true", showObject(t, causesRaw[3])["deleted"])
	}
	if string(showObject(t, causesRaw[0])["deleted"]) != "false" {
		t.Errorf("decision cause deleted = %s, want false", showObject(t, causesRaw[0])["deleted"])
	}
	metricsRaw := showObject(t, submittedMap["metrics"])
	if len(metricsRaw) != 2 || string(metricsRaw["tokens"]) != "42" || string(metricsRaw["custom-cost"]) != "1.5" {
		t.Errorf("event metrics raw = %s, want tokens and custom-cost", submittedMap["metrics"])
	}
	eventCorrectionsRaw := showArray(t, submittedMap["corrections"])
	if len(eventCorrectionsRaw) != 2 {
		t.Fatalf("event corrections raw = %s, want 2", submittedMap["corrections"])
	}
	for i, correctionRaw := range eventCorrectionsRaw {
		showAssertKeys(t, fmt.Sprintf("event correction[%d]", i), correctionRaw, "at", "by", "why", "before")
	}
	showAssertKeys(t, "first event correction before", showObject(t, eventCorrectionsRaw[0])["before"], "reason")
	showAssertKeys(t, "second event correction before", showObject(t, eventCorrectionsRaw[1])["before"], "note")

	decisionsRaw := showArray(t, unitMap["decisions"])
	var decisionRaw json.RawMessage
	for _, candidate := range decisionsRaw {
		candidateMap := showObject(t, candidate)
		if string(candidateMap["id"]) == strconv.FormatInt(int64(itemDecision), 10) {
			decisionRaw = candidate
			break
		}
	}
	if decisionRaw == nil {
		t.Fatalf("decision raw is missing from %s", unitMap["decisions"])
	}
	showAssertKeys(t, "corrected decision", decisionRaw,
		"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
	decisionMap := showObject(t, decisionRaw)
	if string(decisionMap["options"]) != `[]` || string(decisionMap["reason"]) != `""` || string(decisionMap["undo"]) != `""` {
		t.Errorf("corrected decision raw = %s, want empty options, reason and undo", decisionRaw)
	}
	decisionCorrectionsRaw := showArray(t, decisionMap["corrections"])
	if len(decisionCorrectionsRaw) != 1 {
		t.Fatalf("decision corrections raw = %s, want 1", decisionMap["corrections"])
	}
	showAssertKeys(t, "decision correction raw", decisionCorrectionsRaw[0], "at", "by", "why", "before")
	showAssertKeys(t, "decision correction before", showObject(t, decisionCorrectionsRaw[0])["before"], "question")
}

// TestShowCorrectionBeforeMetrics checks REQ-ledger-064: a query shows the original returned-items value in corrections[].before.metrics.
func TestShowCorrectionBeforeMetrics(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	recordedAt := e.f.clock.Now()
	eventID := e.event("engineer-1", newEvent{Item: unit, Event: EventReturned, Note: "issues remained"})
	e.seedMetric(metricRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), EventID: showEventPtr(eventID),
		Name: "returned-items", Value: 5, At: recordedAt,
	})
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	out := e.correct("engineer-1", map[string]any{
		"event": int64(eventID), "why": "misreported count",
		"metrics": []any{map[string]any{"name": "returned-items", "value": 3}},
	})
	if out.Event == nil || !reflect.DeepEqual(out.Event.Metrics, map[string]float64{"returned-items": 3}) ||
		len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["metrics"]) != `{"returned-items":5}` {
		t.Fatalf("correction response = %+v, want returned-items 3 and before 5", out.Event)
	}

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	var eventRaw json.RawMessage
	for _, candidate := range showArray(t, showObject(t, raw)["events"]) {
		if string(showObject(t, candidate)["id"]) == strconv.FormatInt(int64(eventID), 10) {
			eventRaw = candidate
			break
		}
	}
	if eventRaw == nil {
		t.Fatalf("event %d missing from show output %s", eventID, raw)
	}
	eventMap := showObject(t, eventRaw)
	if got := string(showObject(t, eventMap["metrics"])["returned-items"]); got != "3" {
		t.Errorf("event returned-items = %s, want 3", got)
	}
	corrections := showArray(t, eventMap["corrections"])
	if len(corrections) != 1 {
		t.Fatalf("event corrections = %s, want 1", eventMap["corrections"])
	}
	correctionMap := showObject(t, corrections[0])
	showAssertKeys(t, "event correction", corrections[0], "at", "by", "why", "before")
	var gotAt time.Time
	if err := json.Unmarshal(correctionMap["at"], &gotAt); err != nil {
		t.Fatalf("decoding correction at %s: %v", correctionMap["at"], err)
	}
	if !gotAt.Equal(at) || string(correctionMap["by"]) != `"engineer-1"` || string(correctionMap["why"]) != `"misreported count"` {
		t.Errorf("event correction = %s, want at %v by engineer-1 and why", corrections[0], at)
	}
	beforeMap := showObject(t, correctionMap["before"])
	showAssertKeys(t, "event correction before", correctionMap["before"], "metrics")
	if got := string(showObject(t, beforeMap["metrics"])["returned-items"]); got != "5" {
		t.Errorf("correction before returned-items = %s, want 5", got)
	}
}

// TestShowCorrectionsFollowWriteOrderWithReversedTimes checks show correction history follows write order when correction times run backward.
func TestShowCorrectionsFollowWriteOrderWithReversedTimes(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	t0 := e.f.clock.Now()
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)
	t4 := t0.Add(4 * time.Minute)
	eventID := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Note: "x"})
	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), At: t0, By: e.sidPtr("architect"),
		Source: "user", Question: "Q", Choice: "A",
	})
	decisionRef := decisionID
	e.write(func(tx *gorm.DB) error {
		rows := []correctionRow{
			{
				ProjectID: e.app, EventID: showEventPtr(eventID), At: t2,
				By: e.sidPtr("architect"), Why: "late first", Before: `{"reason":"A"}`,
			},
			{
				ProjectID: e.app, EventID: showEventPtr(eventID), At: t1,
				By: e.sidPtr("engineer-1"), Why: "early second", Before: `{"reason":"B"}`,
			},
			{
				ProjectID: e.app, DecisionID: &decisionRef, At: t4,
				By: e.sidPtr("architect"), Why: "decision late first", Before: `{"question":"Q1"}`,
			},
			{
				ProjectID: e.app, DecisionID: &decisionRef, At: t3,
				By: e.sidPtr("engineer-1"), Why: "decision early second", Before: `{"question":"Q2"}`,
			},
		}
		for i := range rows {
			if err := tx.Create(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})

	out := e.callOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	var event *ledgerEvent
	for i := range out.Events {
		if out.Events[i].ID == int64(eventID) {
			event = &out.Events[i]
		}
	}
	if event == nil {
		t.Fatalf("event %d missing from show output", eventID)
	}
	if len(event.Corrections) != 2 {
		t.Fatalf("event corrections = %+v, want 2", event.Corrections)
	}
	if event.Corrections[0].Why != "late first" || !event.Corrections[0].At.Equal(t2) ||
		string(event.Corrections[0].Before["reason"]) != `"A"` ||
		event.Corrections[1].Why != "early second" || !event.Corrections[1].At.Equal(t1) ||
		string(event.Corrections[1].Before["reason"]) != `"B"` {
		t.Errorf("event corrections = %+v, want write order late first then early second", event.Corrections)
	}
	var decision *ledgerDecision
	for i := range out.Decisions {
		if out.Decisions[i].ID == int64(decisionID) {
			decision = &out.Decisions[i]
		}
	}
	if decision == nil {
		t.Fatalf("decision %d missing from show output", decisionID)
	}
	if len(decision.Corrections) != 2 {
		t.Fatalf("decision corrections = %+v, want 2", decision.Corrections)
	}
	if decision.Corrections[0].Why != "decision late first" || !decision.Corrections[0].At.Equal(t4) ||
		string(decision.Corrections[0].Before["question"]) != `"Q1"` ||
		decision.Corrections[1].Why != "decision early second" || !decision.Corrections[1].At.Equal(t3) ||
		string(decision.Corrections[1].Before["question"]) != `"Q2"` {
		t.Errorf("decision corrections = %+v, want write order late first then early second", decision.Corrections)
	}
}

// TestShowOldRecordsWithoutReportedFields checks records without reported fields return empty values and lists.
func TestShowOldRecordsWithoutReportedFields(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Old unit"})[0]
	e.event("engineer-1", newEvent{Item: unit, Event: EventStarted})
	decisionID := e.seedDecision(decisionRow{
		ProjectID: e.app, ItemID: showItemPtr(unit), At: e.f.clock.Now(), By: e.sidPtr("architect"),
		Question: "Old question", Choice: "old",
	})

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	out := showDecode(t, raw)
	if len(out.Events) != 2 {
		t.Fatalf("events = %+v, want 2", out.Events)
	}
	for _, event := range out.Events {
		if event.Reason != "" || event.Causes == nil || len(event.Causes) != 0 ||
			event.OccurredAt != nil || event.CommitAt != nil ||
			event.Metrics == nil || len(event.Metrics) != 0 ||
			event.Corrections == nil || len(event.Corrections) != 0 {
			t.Errorf("old event new fields = %+v", event)
		}
	}
	unitMap := showObject(t, raw)
	for _, eventRaw := range showArray(t, unitMap["events"]) {
		eventMap := showObject(t, eventRaw)
		if string(eventMap["reason"]) != `""` || string(eventMap["causes"]) != `[]` ||
			string(eventMap["occurred_at"]) != `null` || string(eventMap["commit_at"]) != `null` ||
			string(eventMap["metrics"]) != `{}` || string(eventMap["corrections"]) != `[]` {
			t.Errorf("old event raw = %s", eventRaw)
		}
	}

	if len(out.Decisions) != 1 {
		t.Fatalf("decisions = %+v, want 1", out.Decisions)
	}
	decision := out.Decisions[0]
	if decision.ID != int64(decisionID) || decision.Source != "session" ||
		decision.Options == nil || len(decision.Options) != 0 ||
		decision.Reason != "" || decision.Undo != "" ||
		decision.Corrections == nil || len(decision.Corrections) != 0 {
		t.Errorf("old decision = %+v", decision)
	}
	decisionRaw := showArray(t, unitMap["decisions"])[0]
	decisionMap := showObject(t, decisionRaw)
	if string(decisionMap["source"]) != `"session"` || string(decisionMap["options"]) != `[]` ||
		string(decisionMap["reason"]) != `""` || string(decisionMap["undo"]) != `""` ||
		string(decisionMap["corrections"]) != `[]` {
		t.Errorf("old decision raw = %s", decisionRaw)
	}
}

type showBenchmarkData struct {
	f        *fixture
	itemArgs map[string]string
}

type showBenchEvent struct {
	event    Event
	assignee *session.SessionID
}

type showBenchmarkItem struct {
	id        ItemID
	project   external.ProjectID
	kind      Kind
	parent    *ItemID
	title     string
	issue     *int
	owner     *session.SessionID
	assignee  *session.SessionID
	open      bool
	events    []showBenchEvent
	trailing  []showBenchEvent
	preExtras int
}

func showSeedBenchmarkLedger(b *testing.B) showBenchmarkData {
	b.Helper()
	f := newFixture(b)
	const totalItems = 10000
	const totalEvents = 100000
	projects := []external.ProjectID{
		f.external.addProject("example/app"),
		f.external.addProject("example/web"),
		f.external.addProject("other/lib"),
		f.external.addProject("work/items"),
	}
	arch := f.sessions.add("architect", projects[0])
	current := f.sessions.add("engineer-current", projects[0])
	multi := f.sessions.add("engineer-multi", projects[0])
	engineer2 := f.sessions.add("engineer-2", projects[0])
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		p, ok := f.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return p, nil
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		p, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return p, nil
	}
	now := f.clock.Now()
	var firstUnit ItemID

	err := dbtx.Write(b.Context(), f.db, func(tx *gorm.DB) error {
		seeds := make([]*showBenchmarkItem, 0, totalItems)
		nextID := ItemID(1)
		addSeed := func(item *showBenchmarkItem) *showBenchmarkItem {
			item.id = nextID
			nextID++
			seeds = append(seeds, item)
			return item
		}

		const taskCount = 20
		taskIDs := make([]ItemID, 0, taskCount)
		for i := 0; i < taskCount; i++ {
			open := i < 10
			item := addSeed(&showBenchmarkItem{
				project: projects[0], kind: KindTask, title: fmt.Sprintf("Task %d", i),
				owner: &arch, open: open,
				events: []showBenchEvent{{event: EventCreated}},
			})
			if !open {
				item.events = append(item.events, showBenchEvent{event: EventCompleted})
			}
			taskIDs = append(taskIDs, item.id)
		}

		const unitCount = 980
		unitItems := make([]*showBenchmarkItem, 0, unitCount)
		unitIDs := make([]ItemID, 0, unitCount)
		for i := 0; i < unitCount; i++ {
			open := i < 60
			parentTask := 10 + i%10
			if open {
				parentTask = i % 10
			}
			parent := taskIDs[parentTask]
			item := &showBenchmarkItem{
				project: projects[0], kind: KindUnit, parent: &parent,
				title: fmt.Sprintf("Unit %d", i), open: open,
			}
			if i%10 == 0 || i == 0 {
				issue := 1000 + i
				item.issue = &issue
			}
			ownerID := arch
			assigneeID := engineer2
			if open && i < 30 {
				ownerID = current
			}
			if i == 0 {
				assigneeID = current
			}
			item.owner = &ownerID
			item.assignee = &assigneeID
			item.events = []showBenchEvent{
				{event: EventCreated},
				{event: EventDispatched, assignee: &assigneeID},
			}
			if open {
				if i < 40 {
					item.events = append(item.events, showBenchEvent{event: EventStarted})
				}
			} else {
				item.events = append(item.events,
					showBenchEvent{event: EventStarted},
					showBenchEvent{event: EventSubmitted},
					showBenchEvent{event: EventApproved},
					showBenchEvent{event: EventBoarded},
					showBenchEvent{event: EventLanded},
				)
			}
			addSeed(item)
			unitItems = append(unitItems, item)
			unitIDs = append(unitIDs, item.id)
		}
		firstUnit = unitIDs[0]

		const workCount = 8997
		for i := 0; i < workCount; i++ {
			open := i < 230
			parent := unitIDs[i%60]
			item := &showBenchmarkItem{
				project: projects[0], kind: KindWorkItem, parent: &parent,
				title: fmt.Sprintf("Work %d", i), open: open,
				events: []showBenchEvent{{event: EventCreated}, {event: EventStarted}},
			}
			if !open {
				item.events = append(item.events, showBenchEvent{event: EventCompleted})
			}
			addSeed(item)
		}

		for p := 1; p < len(projects); p++ {
			ownerID := multi
			if p == 2 {
				ownerID = arch
			}
			assigneeID := multi
			events := []showBenchEvent{{event: EventCreated}}
			var assignee *session.SessionID
			if p != 1 {
				events = append(events, showBenchEvent{event: EventDispatched, assignee: &assigneeID})
				assignee = &assigneeID
			}
			addSeed(&showBenchmarkItem{
				project: projects[p], kind: KindUnit, title: fmt.Sprintf("Other %d", p),
				owner: &ownerID, assignee: assignee, open: true, events: events,
			})
		}
		if len(seeds) != totalItems {
			return fmt.Errorf("seeded %d items, want %d", len(seeds), totalItems)
		}

		trailingReplanned := 0
		trailingDispatch := 0
		for _, item := range unitItems {
			if item.open {
				continue
			}
			if trailingReplanned < 30 {
				item.trailing = []showBenchEvent{{event: EventReplanned}}
				trailingReplanned++
			} else if trailingDispatch < 20 {
				assigneeID := engineer2
				item.trailing = []showBenchEvent{{event: EventDispatched, assignee: &assigneeID}}
				trailingDispatch++
			}
		}
		baseEvents := 0
		eligible := make([]*showBenchmarkItem, 0, totalItems)
		for _, item := range seeds {
			baseEvents += len(item.events) + len(item.trailing)
			if !item.open && len(item.trailing) == 0 {
				eligible = append(eligible, item)
			}
		}
		remaining := totalEvents - baseEvents
		if remaining < 0 {
			return fmt.Errorf("base events %d exceed %d", baseEvents, totalEvents)
		}
		extraPer := remaining / len(eligible)
		extraRest := remaining % len(eligible)
		for i, item := range eligible {
			item.preExtras = extraPer
			if i < extraRest {
				item.preExtras++
			}
		}

		itemRows := make([]*showBenchmarkItem, len(seeds))
		copy(itemRows, seeds)
		itemBatch := 2000
		for start := 0; start < len(itemRows); start += itemBatch {
			end := start + itemBatch
			if end > len(itemRows) {
				end = len(itemRows)
			}
			chunk := itemRows[start:end]
			var sqlText strings.Builder
			sqlText.WriteString("INSERT INTO items (id, project_id, kind, parent, title, issue, owner, assignee) VALUES ")
			args := make([]any, 0, len(chunk)*8)
			for i, item := range chunk {
				if i > 0 {
					sqlText.WriteByte(',')
				}
				sqlText.WriteString("(?,?,?,?,?,?,?,?)")
				var parent, issue, owner, assignee any
				if item.parent != nil {
					parent = int64(*item.parent)
				}
				if item.issue != nil {
					issue = *item.issue
				}
				if item.owner != nil {
					owner = int64(*item.owner)
				}
				if item.assignee != nil {
					assignee = int64(*item.assignee)
				}
				args = append(args, int64(item.id), int64(item.project), string(item.kind), parent,
					item.title, issue, owner, assignee)
			}
			if err := tx.Exec(sqlText.String(), args...).Error; err != nil {
				return err
			}
		}

		eventStart := now.Add(-48 * time.Hour)
		eventRows := make([]eventRow, 0, totalEvents)
		emitted := 0
		addEvent := func(item ItemID, position int, e showBenchEvent) {
			eventRows = append(eventRows, eventRow{
				ItemID: item, Position: position,
				At:    eventStart.Add(time.Duration(emitted) * time.Second),
				Event: e.event, Assignee: e.assignee,
			})
			emitted++
		}
		for _, item := range seeds {
			position := 1
			emit := func(e showBenchEvent) {
				addEvent(item.id, position, e)
				position++
			}
			if item.preExtras > 0 {
				for _, e := range item.events[:len(item.events)-1] {
					emit(e)
				}
				for k := 0; k < item.preExtras; k++ {
					emit(showBenchEvent{event: EventReplanned})
				}
				emit(item.events[len(item.events)-1])
			} else {
				for _, e := range item.events {
					emit(e)
				}
			}
			for _, e := range item.trailing {
				emit(e)
			}
		}
		if emitted != totalEvents {
			return fmt.Errorf("built %d events, want %d", emitted, totalEvents)
		}
		const eventBatch = 4000
		for start := 0; start < len(eventRows); start += eventBatch {
			end := start + eventBatch
			if end > len(eventRows) {
				end = len(eventRows)
			}
			chunk := eventRows[start:end]
			var sqlText strings.Builder
			sqlText.WriteString("INSERT INTO events (item_id, position, at, event, assignee) VALUES ")
			args := make([]any, 0, len(chunk)*5)
			for i, row := range chunk {
				if i > 0 {
					sqlText.WriteByte(',')
				}
				sqlText.WriteString("(?,?,?,?,?)")
				var assignee any
				if row.Assignee != nil {
					assignee = int64(*row.Assignee)
				}
				args = append(args, int64(row.ItemID), row.Position, row.At, string(row.Event), assignee)
			}
			if err := tx.Exec(sqlText.String(), args...).Error; err != nil {
				return err
			}
		}

		type depSeed struct {
			waiter, on ItemID
			until      Event
			blocks     Step
			met        bool
		}
		for k := 0; k < 31; k++ {
			var dep depSeed
			if k == 30 {
				dep = depSeed{waiter: firstUnit, on: unitIDs[500], until: EventLanded, blocks: StepBoard, met: true}
			} else {
				dep = depSeed{waiter: unitIDs[30+k], blocks: StepStart}
				if k%2 == 0 {
					dep.on = unitIDs[500+k]
					dep.until = EventLanded
					dep.blocks = StepBoard
					dep.met = true
				} else {
					dep.on = unitIDs[10+k]
					dep.until = EventApproved
				}
			}
			if err := tx.Exec(
				"INSERT INTO dependencies (item_id, depends_on, until, blocks, reason) VALUES (?,?,?,?,?)",
				int64(dep.waiter), int64(dep.on), string(dep.until), string(dep.blocks), "benchmark dependency",
			).Error; err != nil {
				return err
			}
			unmetData, err := json.Marshal(DependencyData{
				Step: dep.blocks, CausedByItem: dep.on, CausedByEvent: dep.until,
			})
			if err != nil {
				return err
			}
			if err := tx.Exec(
				`INSERT INTO ledger_changes (project_id, item_id, kind, at, "by", data) VALUES (?,?,?,?,?,?)`,
				int64(projects[0]), int64(dep.waiter), ChangeDependencyUnmet,
				eventStart.Add(-time.Hour), int64(arch), string(unmetData),
			).Error; err != nil {
				return err
			}
			if dep.met {
				metData, err := json.Marshal(DependencyData{
					Step: dep.blocks, CausedByItem: dep.on, CausedByEvent: dep.until,
				})
				if err != nil {
					return err
				}
				if err := tx.Exec(
					`INSERT INTO ledger_changes (project_id, item_id, kind, at, "by", data) VALUES (?,?,?,?,?,?)`,
					int64(projects[0]), int64(dep.waiter), ChangeDependencyMet,
					eventStart.Add(-30*time.Minute), int64(arch), string(metData),
				).Error; err != nil {
					return err
				}
			}
		}

		pendingRows := make([]pendingRow, 0, 60)
		for i := 0; i < 40; i++ {
			kind := PendingDecision
			if i%2 == 1 {
				kind = PendingBlocker
			}
			pendingRows = append(pendingRows, pendingRow{
				ProjectID: projects[0], ItemID: showItemPtr(unitIDs[i]),
				Kind: kind, Question: fmt.Sprintf("pending %d", i),
				Options: showOptions("a", "b"), RaisedAt: now.Add(-time.Duration(i) * time.Minute),
				RaisedBy: &arch,
			})
		}
		for i := 0; i < 10; i++ {
			resolved := now.Add(-time.Duration(30+i) * time.Minute)
			pendingRows = append(pendingRows, pendingRow{
				ProjectID: projects[0], Kind: PendingDecision,
				Question: fmt.Sprintf("resolved pending %d", i),
				Options:  showOptions("a"), RaisedAt: now.Add(-2 * time.Hour),
				RaisedBy: &arch, Resolution: "ok", ResolvedAt: &resolved, ResolvedBy: &arch,
			})
		}
		for i := 0; i < 10; i++ {
			old := now.Add(-40 * 24 * time.Hour)
			pendingRows = append(pendingRows, pendingRow{
				ProjectID: projects[0], Kind: PendingDecision,
				Question: fmt.Sprintf("old pending %d", i), RaisedAt: old, RaisedBy: &arch,
				Resolution: "ok", ResolvedAt: &old, ResolvedBy: &arch,
			})
		}
		if err := tx.CreateInBatches(&pendingRows, 50).Error; err != nil {
			return err
		}

		decisionRows := make([]decisionRow, 0, 80)
		for i := 0; i < 50; i++ {
			decisionRows = append(decisionRows, decisionRow{
				ProjectID: projects[0], At: now.Add(-time.Duration(i) * time.Minute), By: &arch,
				Question: fmt.Sprintf("decision %d", i), Options: showOptions("a", "b"),
				Choice: "a", Reason: "reason", Undo: "undo",
			})
		}
		for i := 0; i < 10; i++ {
			decisionRows = append(decisionRows, decisionRow{
				ProjectID: projects[0], At: now.Add(-40 * 24 * time.Hour), By: &arch,
				Question: fmt.Sprintf("old decision %d", i), Options: showOptions("a"),
				Choice: "a", Reason: "reason", Undo: "undo",
			})
		}
		for i := 0; i < 20; i++ {
			firstID := firstUnit
			decisionRows = append(decisionRows, decisionRow{
				ProjectID: projects[0], ItemID: &firstID,
				At: now.Add(-time.Duration(i) * time.Minute), By: &current,
				Question: fmt.Sprintf("item decision %d", i), Options: showOptions("a"),
				Choice: "a", Reason: "reason", Undo: "undo",
			})
		}
		if err := tx.CreateInBatches(&decisionRows, 50).Error; err != nil {
			return err
		}

		metricRows := make([]metricRow, 0, 1150)
		for i := 0; i < 1000; i++ {
			name := "started..submitted"
			if i%2 == 1 {
				name = "started..approved"
			}
			metricRows = append(metricRows, metricRow{
				ProjectID: projects[0], ItemID: showItemPtr(unitIDs[i%60]),
				Name: name, Value: float64(60 + i%300),
				At: now.Add(-time.Duration(i) * time.Minute),
			})
		}
		for i := 0; i < 50; i++ {
			metricRows = append(metricRows, metricRow{
				ProjectID: projects[0], Name: "target-ci", Value: float64(120 + i),
				At: now.Add(-time.Duration(i) * time.Minute),
			})
		}
		for i := 0; i < 100; i++ {
			metricRows = append(metricRows, metricRow{
				ProjectID: projects[0], ItemID: showItemPtr(firstUnit),
				Name: "tokens", Value: float64(1000 + i),
				At: now.Add(-time.Duration(i) * time.Minute),
			})
		}
		if err := tx.CreateInBatches(&metricRows, 250).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		b.Fatalf("seeding benchmark ledger: %v", err)
	}
	return showBenchmarkData{
		f:        f,
		itemArgs: map[string]string{"item": strconv.FormatInt(int64(firstUnit), 10)},
	}
}

func benchmarkShowCalls(b *testing.B, f *fixture, as string, args map[string]string) {
	b.Helper()
	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := time.Now()
		res := f.call(b, as, "ledger.show", args)
		durations = append(durations, time.Since(start))
		if res.Status != http.StatusOK {
			b.Fatalf("ledger.show status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
		}
	}
	b.StopTimer()
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	index := int(math.Ceil(0.95*float64(len(durations)))) - 1
	if index < 0 {
		index = 0
	}
	p95 := durations[index]
	b.ReportMetric(float64(p95)/float64(time.Millisecond), "p95-ms")
}

// BenchmarkShow measures ledger.show latency on a four-project ledger with 10,000 items and 100,000 events.
func BenchmarkShow(b *testing.B) {
	data := showSeedBenchmarkLedger(b)
	b.Run("Project", func(b *testing.B) {
		benchmarkShowCalls(b, data.f, "engineer-current", map[string]string{})
	})
	b.Run("OtherProjects", func(b *testing.B) {
		benchmarkShowCalls(b, data.f, "engineer-multi", map[string]string{})
	})
	b.Run("Item", func(b *testing.B) {
		benchmarkShowCalls(b, data.f, "engineer-multi", data.itemArgs)
	})
}
