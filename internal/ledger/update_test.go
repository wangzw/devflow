package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type utEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newUTEnv(t *testing.T) *utEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if p, ok := f.external.projectByID(id); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		if p, ok := f.external.projectByName(name); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
	}
	return &utEnv{t: t, f: f, project: project}
}

func (e *utEnv) session(name string) session.SessionID {
	return e.f.sessions.add(name, e.project)
}

func (e *utEnv) item(kind Kind, parent ItemID, title string, issue int) ItemID {
	e.t.Helper()
	return e.itemIn(e.project, kind, parent, title, issue)
}

func (e *utEnv) itemIn(project external.ProjectID, kind Kind, parent ItemID, title string, issue int) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	if issue != 0 {
		n := issue
		row.Issue = &n
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating item: %v", err)
	}
	e.event(row.ID, newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *utEnv) event(item ItemID, ev newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, "", ev)
}

func (e *utEnv) dep(waiter, on ItemID, until Event, blocks Step, reason string) {
	e.t.Helper()
	row := dependencyRow{ItemID: waiter, DependsOn: on, Until: until, Blocks: blocks, Reason: reason}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating dependency: %v", err)
	}
}

func (e *utEnv) row(id ItemID) itemRow {
	e.t.Helper()
	var rows []itemRow
	if err := e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		e.t.Fatalf("loading item: %v", err)
	}
	if len(rows) != 1 {
		e.t.Fatalf("item %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func (e *utEnv) deps(id ItemID) []dependencyRow {
	e.t.Helper()
	var rows []dependencyRow
	if err := e.f.db.Where("item_id = ?", id).Order("depends_on, until, blocks").Find(&rows).Error; err != nil {
		e.t.Fatalf("loading dependencies: %v", err)
	}
	return rows
}

func (e *utEnv) events(id ItemID) []eventRow {
	e.t.Helper()
	var rows []eventRow
	if err := e.f.db.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("loading events: %v", err)
	}
	return rows
}

func (e *utEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading last sequence: %v", err)
	}
	return seq
}

func (e *utEnv) changes(after int64) []Change {
	e.t.Helper()
	var out []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading changes: %v", err)
	}
	return out
}

func (e *utEnv) update(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "update", args)
}

func utDecodeItem(t *testing.T, res toolResult) ledgerListItem {
	t.Helper()
	if res.Status != 200 {
		t.Fatalf("update status = %d, want 200; body = %s", res.Status, res.Body)
	}
	if res.Code != "" {
		t.Fatalf("update returned code %q on success", res.Code)
	}
	var item ledgerListItem
	if err := json.Unmarshal(res.Body, &item); err != nil {
		t.Fatalf("decoding update response %s: %v", res.Body, err)
	}
	return item
}

func utRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("update status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("update error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("update status = %d, want %d for code %q", res.Status, status, want)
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

func utDecodeItemUpdated(t *testing.T, c Change) ItemUpdatedData {
	t.Helper()
	if c.Kind != ChangeItemUpdated {
		t.Fatalf("change kind = %q, want %q", c.Kind, ChangeItemUpdated)
	}
	var data ItemUpdatedData
	if err := json.Unmarshal(c.Data, &data); err != nil {
		t.Fatalf("decoding item-updated data %s: %v", c.Data, err)
	}
	return data
}

func utDecodeDependency(t *testing.T, c Change) DependencyData {
	t.Helper()
	var data DependencyData
	if err := json.Unmarshal(c.Data, &data); err != nil {
		t.Fatalf("decoding %s data %s: %v", c.Kind, c.Data, err)
	}
	return data
}

func utEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func utWatchReadQueries(t *testing.T, db *gorm.DB, fn func(tx *gorm.DB)) {
	t.Helper()
	const name = "ledger-test-read-query-watch"
	cb := db.Callback().Query()
	type writeTransaction interface {
		IsWriteTransaction() bool
	}
	if err := cb.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if writeTx, ok := tx.Statement.ConnPool.(writeTransaction); ok && writeTx.IsWriteTransaction() {
			return
		}
		fn(tx)
	}); err != nil {
		t.Fatalf("registering query watcher: %v", err)
	}
	t.Cleanup(func() {
		if err := cb.Remove(name); err != nil {
			t.Errorf("removing query watcher: %v", err)
		}
	})
}

func utCheckResponseMatchesRead(t *testing.T, e *utEnv, id ItemID, res toolResult) {
	t.Helper()
	var expected []ledgerListItem
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		items, err := e.f.svc.loadItems(tx, id)
		if err != nil {
			return err
		}
		expected, err = e.f.svc.wireListItems(tx, items)
		return err
	})
	if err != nil {
		t.Fatalf("reading item %d: %v", id, err)
	}
	want, err := json.Marshal(expected[0])
	if err != nil {
		t.Fatalf("encoding expected item: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(res.Body), want) {
		t.Errorf("update response = %s, want %s", res.Body, want)
	}
}

// TestUpdateResponseInWriteTransaction checks the update response is computed after changes in the same write transaction.
func TestUpdateResponseInWriteTransaction(t *testing.T) {
	t.Parallel()

	t.Run("query failure after commit", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 41)
		var armed, failed atomic.Bool
		armed.Store(true)
		utWatchReadQueries(t, e.f.db, func(tx *gorm.DB) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			failed.Store(true)
			tx.AddError(errors.New("injected post-commit read failure"))
		})

		res := e.update("architect-a", map[string]any{"item": "#41", "issue": 50})
		armed.Store(false)
		item := utDecodeItem(t, res)
		if item.Issue == nil || *item.Issue != "example/app#50" {
			t.Fatalf("updated issue = %v, want example/app#50", item.Issue)
		}
		if failed.Load() {
			t.Error("update read after its write transaction")
		}
		row := e.row(unit)
		if row.Issue == nil || *row.Issue != 50 {
			t.Fatalf("stored issue = %v, want 50", row.Issue)
		}
	})

	t.Run("concurrent title change after commit", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "old title", 0)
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

		res := e.update("architect-a", map[string]any{
			"item":  strconv.Itoa(int(unit)),
			"title": "new title",
		})
		armed.Store(false)
		item := utDecodeItem(t, res)
		if item.Title != "new title" {
			t.Errorf("updated title = %q, want new title", item.Title)
		}
		if changed.Load() {
			t.Error("another session changed the title before the response was computed")
		}
		if row := e.row(unit); row.Title != "new title" {
			t.Fatalf("stored title = %q, want new title", row.Title)
		}
	})
}

// TestUpdateRemoveDependencyDefaultProjectIssue checks #N in remove_dependencies resolves in the session default project.
func TestUpdateRemoveDependencyDefaultProjectIssue(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	web := e.f.external.addProject("example/web")
	app41 := e.item(KindUnit, 0, "app 41", 41)
	web41 := e.itemIn(web, KindUnit, 0, "web 41", 41)
	waiter := e.itemIn(web, KindUnit, 0, "web waiter", 0)
	e.dep(waiter, app41, EventStarted, StepStart, "default project")
	e.dep(waiter, web41, EventStarted, StepStart, "item project")

	res := e.update("architect-a", map[string]any{
		"item":                strconv.Itoa(int(waiter)),
		"remove_dependencies": []map[string]any{{"on": "#41"}},
	})
	utDecodeItem(t, res)
	deps := e.deps(waiter)
	if len(deps) != 1 || deps[0].DependsOn != web41 {
		t.Fatalf("dependencies after removing #41 = %+v, want only item %d from example/web", deps, web41)
	}
}

// TestUpdateFieldsKeepsEvents checks that updating fields writes item-updated and leaves events unchanged.
func TestUpdateFieldsKeepsEvents(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	other := e.session("architect-b")
	target := e.item(KindUnit, 0, "target", 0)
	e.event(target, newEvent{Item: target, Event: EventStarted, Branch: "feature/target"})
	unit := e.item(KindUnit, 0, "old title", 10)
	e.dep(unit, target, EventStarted, StepStart, "needs target")
	if err := e.f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", owner).Error; err != nil {
		t.Fatalf("setting item owner: %v", err)
	}
	e.event(unit, newEvent{Item: unit, Event: EventDispatched, Assignee: owner})
	eventsBefore := e.events(unit)
	baseline := e.lastSeq()

	res := e.update("architect-a", map[string]any{
		"item":                strconv.Itoa(int(unit)),
		"title":               "new title",
		"owner":               "architect-b",
		"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target))}},
	})
	item := utDecodeItem(t, res)
	if item.ID != int64(unit) || item.Kind != KindUnit || item.Title != "new title" {
		t.Fatalf("updated item = %+v, want unit %d titled new title", item, unit)
	}
	if item.Issue == nil || *item.Issue != "example/app#10" {
		t.Errorf("updated issue = %v, want example/app#10", item.Issue)
	}
	if item.Owner == nil || *item.Owner != "architect-b" {
		t.Errorf("updated owner = %v, want architect-b", item.Owner)
	}
	if item.Status != EventDispatched.Label() {
		t.Errorf("updated status = %q, want %q", item.Status, EventDispatched.Label())
	}
	if item.Parent != nil || item.Branch != nil || item.Blocked != nil {
		t.Errorf("updated item parent/branch/blocked = %v/%v/%v, want nil", item.Parent, item.Branch, item.Blocked)
	}
	if item.StatusAt.IsZero() {
		t.Error("updated status_at is zero")
	}

	row := e.row(unit)
	if row.Title != "new title" || row.Owner == nil || *row.Owner != other {
		t.Errorf("stored item = %+v, want new title and owner %d", row, other)
	}
	if row.Issue == nil || *row.Issue != 10 {
		t.Errorf("stored issue = %v, want 10", row.Issue)
	}
	if deps := e.deps(unit); len(deps) != 0 {
		t.Errorf("dependencies after removal = %+v, want none", deps)
	}
	eventsAfter := e.events(unit)
	if len(eventsAfter) != len(eventsBefore) {
		t.Fatalf("event count = %d, want %d", len(eventsAfter), len(eventsBefore))
	}
	for i := range eventsBefore {
		if eventsAfter[i].ID != eventsBefore[i].ID || eventsAfter[i].Event != eventsBefore[i].Event ||
			eventsAfter[i].Position != eventsBefore[i].Position || !eventsAfter[i].At.Equal(eventsBefore[i].At) {
			t.Errorf("event %d changed: before %+v after %+v", i, eventsBefore[i], eventsAfter[i])
		}
	}

	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("change count = %d, want 1: %+v", len(changes), changes)
	}
	data := utDecodeItemUpdated(t, changes[0])
	if !utEqualStrings(data.Fields, []string{"title", "owner", "dependencies"}) {
		t.Errorf("item-updated fields = %v, want title, owner, dependencies", data.Fields)
	}
	if changes[0].Item != unit || changes[0].Project != e.project || changes[0].By != owner {
		t.Errorf("item-updated change = %+v", changes[0])
	}
}

// TestUpdateItemOnlyAndNoChange checks item-only and same-value updates append no changes.
func TestUpdateItemOnlyAndNoChange(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 5)
	if err := e.f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", owner).Error; err != nil {
		t.Fatalf("setting owner: %v", err)
	}
	baseline := e.lastSeq()

	item := utDecodeItem(t, e.update("architect-a", map[string]any{"item": strconv.Itoa(int(unit))}))
	if item.ID != int64(unit) || item.Title != "unit" || item.Issue == nil || *item.Issue != "example/app#5" {
		t.Fatalf("item-only update returned %+v", item)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("item-only update appended changes up to %d, want %d", seq, baseline)
	}

	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"title":  "unit",
		"issue":  5,
		"parent": "",
		"owner":  "architect-a",
	}))
	if item.ID != int64(unit) || item.Title != "unit" || item.Owner == nil || *item.Owner != "architect-a" {
		t.Fatalf("same-value update returned %+v", item)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("same-value update appended changes up to %d, want %d", seq, baseline)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Fatalf("same-value update changes = %+v, want none", changes)
	}
}

// TestUpdateDependencyChanges checks adding, updating reasons for, and removing dependencies and their changes.
func TestUpdateDependencyChanges(t *testing.T) {
	t.Parallel()
	t.Run("add, reason, remove", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		owner := e.session("architect-a")
		waiter := e.item(KindUnit, 0, "waiter", 0)
		target := e.item(KindUnit, 0, "target", 0)
		baseline := e.lastSeq()

		res := e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
			}},
		})
		if got := utDecodeItem(t, res); got.ID != int64(waiter) {
			t.Fatalf("add dependency returned item %d, want %d", got.ID, waiter)
		}
		deps := e.deps(waiter)
		if len(deps) != 1 || deps[0].DependsOn != target || deps[0].Until != EventStarted ||
			deps[0].Blocks != StepStart || deps[0].Reason != "wait" {
			t.Fatalf("dependencies after add = %+v", deps)
		}
		changes := e.changes(baseline)
		if len(changes) != 2 {
			t.Fatalf("changes after add = %d, want 2: %+v", len(changes), changes)
		}
		if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"dependencies"}) {
			t.Errorf("add item-updated fields = %v", data.Fields)
		}
		if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != waiter || changes[1].By != owner {
			t.Fatalf("dependency change = %+v, want unmet for item %d by %d", changes[1], waiter, owner)
		}
		depData := utDecodeDependency(t, changes[1])
		if depData.Step != StepStart || depData.CausedByItem != waiter || depData.CausedByEvent != "" || depData.Deleted {
			t.Errorf("dependency-unmet data = %+v, want step start caused by self with no event", depData)
		}

		baseline = e.lastSeq()
		res = e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "still waiting",
			}},
		})
		utDecodeItem(t, res)
		deps = e.deps(waiter)
		if len(deps) != 1 || deps[0].Reason != "still waiting" {
			t.Fatalf("dependencies after reason update = %+v", deps)
		}
		changes = e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeItemUpdated {
			t.Fatalf("changes after reason update = %+v, want one item-updated", changes)
		}
		if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"dependencies"}) {
			t.Errorf("reason item-updated fields = %v", data.Fields)
		}

		baseline = e.lastSeq()
		res = e.update("architect-a", map[string]any{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target))}},
		})
		utDecodeItem(t, res)
		if deps := e.deps(waiter); len(deps) != 0 {
			t.Fatalf("dependencies after removal = %+v, want none", deps)
		}
		changes = e.changes(baseline)
		if len(changes) != 2 {
			t.Fatalf("changes after removal = %d, want 2: %+v", len(changes), changes)
		}
		if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"dependencies"}) {
			t.Errorf("remove item-updated fields = %v", data.Fields)
		}
		if changes[1].Kind != ChangeDependencyMet || changes[1].Item != waiter || changes[1].By != owner {
			t.Fatalf("dependency change = %+v, want met for item %d", changes[1], waiter)
		}
		depData = utDecodeDependency(t, changes[1])
		if depData.Step != StepStart || depData.CausedByItem != waiter || depData.CausedByEvent != "" || depData.Deleted {
			t.Errorf("dependency-met data = %+v, want step start caused by self with no event", depData)
		}

		baseline = e.lastSeq()
		res = e.update("architect-a", map[string]any{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target))}},
		})
		utDecodeItem(t, res)
		if seq := e.lastSeq(); seq != baseline {
			t.Fatalf("removing a missing dependency appended changes up to %d, want %d", seq, baseline)
		}
	})

	t.Run("remove matches optional fields and duplicate adds keep last reason", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		waiter := e.item(KindUnit, 0, "waiter", 0)
		target := e.item(KindUnit, 0, "target", 0)
		e.dep(waiter, target, EventStarted, StepStart, "start")
		e.dep(waiter, target, EventSubmitted, StepStart, "submit")
		e.dep(waiter, target, EventStarted, StepBoard, "board")

		res := e.update("architect-a", map[string]any{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target)), "until": "submitted"}},
		})
		utDecodeItem(t, res)
		deps := e.deps(waiter)
		blocks := make(map[Step]bool, len(deps))
		for _, dep := range deps {
			if dep.DependsOn != target || dep.Until != EventStarted {
				t.Fatalf("unexpected dependency after until-filtered removal: %+v", dep)
			}
			blocks[dep.Blocks] = true
		}
		if len(deps) != 2 || !blocks[StepStart] || !blocks[StepBoard] {
			t.Fatalf("dependencies after until-filtered removal = %+v", deps)
		}

		res = e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{
				{"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "first"},
				{"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "second"},
			},
		})
		utDecodeItem(t, res)
		deps = e.deps(waiter)
		found := 0
		for _, dep := range deps {
			if dep.DependsOn == target && dep.Until == EventStarted && dep.Blocks == StepStart {
				found++
				if dep.Reason != "second" {
					t.Errorf("duplicate add reason = %q, want second", dep.Reason)
				}
			}
		}
		if found != 1 {
			t.Fatalf("duplicate add stored %d rows, want 1: %+v", found, deps)
		}
	})
}

// TestUpdateBlockedSinceResponse checks an update-caused dependency block reports the call time as blocked.since.
func TestUpdateBlockedSinceResponse(t *testing.T) {
	t.Parallel()

	t.Run("new unmet dependency", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 0)
		target := e.item(KindUnit, 0, "target", 0)
		e.f.clock.Advance(48 * time.Hour)
		at := e.f.clock.Now()

		res := e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(unit)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
			}},
		})
		item := utDecodeItem(t, res)
		if item.Blocked == nil || item.Blocked.Step != StepStart {
			t.Fatalf("blocked = %+v, want start", item.Blocked)
		}
		if !item.Blocked.Since.Equal(at) {
			t.Errorf("blocked.since = %v, want %v", item.Blocked.Since, at)
		}
		utCheckResponseMatchesRead(t, e, unit, res)
	})

	t.Run("met dependency replaced by unmet", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		target := e.item(KindUnit, 0, "target", 0)
		e.event(target, newEvent{Item: target, Event: EventStarted})
		unit := e.item(KindUnit, 0, "unit", 0)
		e.dep(unit, target, EventStarted, StepStart, "met dependency")
		other := e.item(KindUnit, 0, "other", 0)
		e.f.clock.Advance(48 * time.Hour)
		at := e.f.clock.Now()

		res := e.update("architect-a", map[string]any{
			"item":                strconv.Itoa(int(unit)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target))}},
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(other)), "until": "started", "blocks": "start", "reason": "wait",
			}},
		})
		item := utDecodeItem(t, res)
		if item.Blocked == nil || item.Blocked.Step != StepStart {
			t.Fatalf("blocked = %+v, want start", item.Blocked)
		}
		if !item.Blocked.Since.Equal(at) {
			t.Errorf("blocked.since = %v, want %v", item.Blocked.Since, at)
		}
		utCheckResponseMatchesRead(t, e, unit, res)
	})
}

// TestUpdateChildrenEnded checks moving the last open unit out of a task appends children-ended.
func TestUpdateChildrenEnded(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	ended := e.item(KindUnit, task, "ended unit", 0)
	e.event(ended, newEvent{Item: ended, Event: EventCompleted})
	active := e.item(KindUnit, task, "active unit", 0)
	baseline := e.lastSeq()

	res := e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(active)),
		"parent": "",
	})
	item := utDecodeItem(t, res)
	if item.ID != int64(active) || item.Parent != nil {
		t.Fatalf("moved unit = %+v, want item %d without parent", item, active)
	}
	if row := e.row(active); row.Parent != nil {
		t.Fatalf("stored parent for moved unit = %v, want nil", row.Parent)
	}
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after moving unit out = %d, want 2: %+v", len(changes), changes)
	}
	if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"parent"}) {
		t.Errorf("item-updated fields = %v, want parent", data.Fields)
	}
	if changes[1].Kind != ChangeChildrenEnded || changes[1].Item != task || len(changes[1].Data) != 0 {
		t.Fatalf("second change = %+v, want children-ended for task %d with no data", changes[1], task)
	}

	res = e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(active)),
		"parent": strconv.Itoa(int(task)),
	})
	item = utDecodeItem(t, res)
	if item.Parent == nil || *item.Parent != int64(task) {
		t.Fatalf("unit moved back parent = %v, want %d", item.Parent, task)
	}
	if row := e.row(active); row.Parent == nil || *row.Parent != task {
		t.Fatalf("stored parent after moving back = %v, want %d", row.Parent, task)
	}
}

// TestUpdateParentMoves checks moving work items and units between their possible parents.
func TestUpdateParentMoves(t *testing.T) {
	t.Parallel()
	t.Run("work item between units", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unitA := e.item(KindUnit, 0, "unit a", 0)
		unitB := e.item(KindUnit, 0, "unit b", 0)
		work := e.item(KindWorkItem, unitA, "work", 0)
		baseline := e.lastSeq()
		item := utDecodeItem(t, e.update("architect-a", map[string]any{
			"item":   strconv.Itoa(int(work)),
			"parent": strconv.Itoa(int(unitB)),
		}))
		if item.Parent == nil || *item.Parent != int64(unitB) {
			t.Fatalf("work item parent = %v, want %d", item.Parent, unitB)
		}
		if row := e.row(work); row.Parent == nil || *row.Parent != unitB {
			t.Fatalf("stored work item parent = %v, want %d", row.Parent, unitB)
		}
		changes := e.changes(baseline)
		if len(changes) != 1 || changes[0].Kind != ChangeItemUpdated || changes[0].Item != work {
			t.Fatalf("work item parent changes = %+v, want one item-updated for %d", changes, work)
		}
		if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"parent"}) {
			t.Errorf("work item parent fields = %v, want parent", data.Fields)
		}
	})

	t.Run("unit between tasks", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		taskA := e.item(KindTask, 0, "task a", 0)
		taskB := e.item(KindTask, 0, "task b", 0)
		ended := e.item(KindUnit, taskA, "ended unit", 0)
		e.event(ended, newEvent{Item: ended, Event: EventCompleted})
		active := e.item(KindUnit, taskA, "active unit", 0)
		baseline := e.lastSeq()
		item := utDecodeItem(t, e.update("architect-a", map[string]any{
			"item":   strconv.Itoa(int(active)),
			"parent": strconv.Itoa(int(taskB)),
		}))
		if item.Parent == nil || *item.Parent != int64(taskB) {
			t.Fatalf("unit parent = %v, want %d", item.Parent, taskB)
		}
		if row := e.row(active); row.Parent == nil || *row.Parent != taskB {
			t.Fatalf("stored unit parent = %v, want %d", row.Parent, taskB)
		}
		changes := e.changes(baseline)
		if len(changes) != 2 {
			t.Fatalf("unit move changes = %d, want 2: %+v", len(changes), changes)
		}
		if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"parent"}) {
			t.Errorf("unit move item-updated fields = %v, want parent", data.Fields)
		}
		if changes[1].Kind != ChangeChildrenEnded || changes[1].Item != taskA {
			t.Fatalf("unit move second change = %+v, want children-ended for task %d", changes[1], taskA)
		}
	})
}

// TestUpdateParentCycle checks a parent change that creates a dependency cycle fails without changes.
func TestUpdateParentCycle(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	unitA := e.item(KindUnit, 0, "unit a", 0)
	unitB := e.item(KindUnit, 0, "unit b", 0)
	work := e.item(KindWorkItem, unitB, "work", 0)
	e.dep(unitA, work, EventStarted, StepStart, "wait work")
	baseline := e.lastSeq()
	before := e.row(work)

	res := e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(work)),
		"parent": strconv.Itoa(int(unitA)),
	})
	detail := utRequireError(t, res, apperr.DependencyCycle)
	for _, want := range []string{
		"dependency cycle",
		"item " + strconv.Itoa(int(unitA)), "Unit", "unit a",
		"item " + strconv.Itoa(int(work)), "Work item", "work",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("cycle detail %q does not contain %q", detail, want)
		}
	}
	after := e.row(work)
	if after.Parent == nil || *after.Parent != unitB {
		t.Fatalf("work item parent after failed cycle update = %v, want %d", after.Parent, unitB)
	}
	if after.Parent != nil && before.Parent != nil && *after.Parent != *before.Parent {
		t.Fatalf("parent changed from %d to %d despite cycle error", *before.Parent, *after.Parent)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("cycle update appended changes up to %d, want %d", seq, baseline)
	}

	res = e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(work)),
		"parent": strconv.Itoa(int(unitA)),
	})
	utRequireError(t, res, apperr.DependencyCycle)
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("second cycle update appended changes up to %d, want %d", seq, baseline)
	}
}

// TestUpdateDependencyCycle checks added dependencies that create a cycle fail without changes.
func TestUpdateDependencyCycle(t *testing.T) {
	t.Parallel()

	t.Run("waiter chain fixed row", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		u12 := e.item(KindUnit, 0, "Unit 12", 12)
		u14 := e.item(KindUnit, 0, "Unit 14", 14)
		w13 := e.item(KindWorkItem, u12, "Work item 13", 0)
		e.dep(u14, w13, EventCompleted, StepStart, "wait for work item 13 completion")
		baseline := e.lastSeq()
		before := dbtest.Dump(t, e.f.db)

		res := e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(u12)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(u14)), "until": "landed", "blocks": "start", "reason": "wait for unit 14 landing",
			}},
		})
		detail := utRequireError(t, res, apperr.DependencyCycle)
		for _, want := range []string{
			"dependency cycle",
			"item " + strconv.Itoa(int(u12)), "Unit", "Unit 12", "example/app#12",
			"item " + strconv.Itoa(int(u14)), "Unit 14", "example/app#14",
			"item " + strconv.Itoa(int(w13)), "Work item", "Work item 13",
		} {
			if !strings.Contains(detail, want) {
				t.Errorf("cycle detail %q does not contain %q", detail, want)
			}
		}
		if strings.Contains(detail, "position ") {
			t.Errorf("cycle detail %q labels an existing item by its batch position", detail)
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("dependency cycle update left content")
		}
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("dependency cycle update appended changes up to %d, want %d", seq, baseline)
		}
	})

	t.Run("self dependency", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "Self-waiting unit", 5)
		baseline := e.lastSeq()
		before := dbtest.Dump(t, e.f.db)

		res := e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(unit)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(unit)), "until": "started", "blocks": "start", "reason": "wait for itself",
			}},
		})
		detail := utRequireError(t, res, apperr.DependencyCycle)
		for _, want := range []string{
			"dependency cycle", "item " + strconv.Itoa(int(unit)), "Unit", "Self-waiting unit", "example/app#5",
		} {
			if !strings.Contains(detail, want) {
				t.Errorf("self dependency detail %q does not contain %q", detail, want)
			}
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("self dependency update left content")
		}
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("self dependency update appended changes up to %d, want %d", seq, baseline)
		}
	})
}

// TestUpdateCrossProjectDependencyCycle checks a cycle across projects names both projects' issues.
func TestUpdateCrossProjectDependencyCycle(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	web := e.f.external.addProject("example/web")
	app41 := e.item(KindUnit, 0, "app unit 41", 41)
	web41 := e.itemIn(web, KindUnit, 0, "web unit 41", 41)
	e.dep(app41, web41, EventStarted, StepStart, "wait web")
	baseline := e.lastSeq()
	before := dbtest.Dump(t, e.f.db)

	res := e.update("architect-a", map[string]any{
		"item": strconv.Itoa(int(web41)),
		"add_dependencies": []map[string]any{{
			"on": "#41", "until": "started", "blocks": "start", "reason": "wait app",
		}},
	})
	detail := utRequireError(t, res, apperr.DependencyCycle)
	for _, want := range []string{
		"dependency cycle",
		"item " + strconv.Itoa(int(app41)), "Unit", "app unit 41", "example/app#41",
		"item " + strconv.Itoa(int(web41)), "Unit", "web unit 41", "example/web#41",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("cycle detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "issue #41") {
		t.Errorf("cycle detail %q uses an issue without its project", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("cross-project dependency cycle left content")
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("cross-project dependency cycle appended changes up to %d, want %d", seq, baseline)
	}
}

// TestUpdateDefaultProjectIssueRefs checks #issue references in ledger.update resolve in the session default project.
func TestUpdateDefaultProjectIssueRefs(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	web := e.f.external.addProject("example/web")
	appUnit41 := e.item(KindUnit, 0, "app 41", 41)
	webUnit41 := e.itemIn(web, KindUnit, 0, "web 41", 41)
	appTask42 := e.item(KindTask, 0, "app task", 42)
	webTask42 := e.itemIn(web, KindTask, 0, "web task", 42)
	webUnit := e.itemIn(web, KindUnit, 0, "web unit", 0)

	res := e.update("architect-a", map[string]any{
		"item": strconv.Itoa(int(webUnit)),
		"add_dependencies": []map[string]any{{
			"on": "#41", "until": "started", "blocks": "start", "reason": "issue in default project",
		}},
	})
	utDecodeItem(t, res)
	deps := e.deps(webUnit)
	if len(deps) != 1 || deps[0].DependsOn != appUnit41 {
		t.Fatalf("dependencies = %+v, want on default project item %d (not %d)", deps, appUnit41, webUnit41)
	}

	before := dbtest.Dump(t, e.f.db)
	res = e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(webUnit)),
		"parent": "#42",
	})
	detail := utRequireError(t, res, apperr.InvalidArgument)
	for _, want := range []string{"parent", strconv.Itoa(int(appTask42)), "task", "app task"} {
		if !strings.Contains(detail, want) {
			t.Errorf("cross-project parent detail %q does not contain %q", detail, want)
		}
	}
	if got := dbtest.Dump(t, e.f.db); got != before {
		t.Errorf("cross-project parent changed the database")
	}
	if webTask42 == 0 || appTask42 == 0 {
		t.Fatal("seeded task ID is zero")
	}

	e.f.sessions.add("nomad", 0)
	before = dbtest.Dump(t, e.f.db)
	for _, args := range []map[string]any{
		{"item": strconv.Itoa(int(webUnit)), "add_dependencies": []map[string]any{{"on": "#41", "until": "started", "blocks": "start", "reason": "r"}}},
		{"item": strconv.Itoa(int(webUnit)), "parent": "#42"},
		{"item": "#41"},
	} {
		res = e.update("nomad", args)
		detail = utRequireError(t, res, apperr.InvalidArgument)
		if !strings.Contains(detail, "item") && !strings.Contains(detail, "on") && !strings.Contains(detail, "parent") {
			t.Errorf("no-default detail %q does not name the parameter", detail)
		}
		if !strings.Contains(detail, "default project") && !strings.Contains(detail, "project") {
			t.Errorf("no-default detail %q does not explain the missing project", detail)
		}
	}
	if got := dbtest.Dump(t, e.f.db); got != before {
		t.Errorf("no-default session update changed the database")
	}
}

// TestUpdateCrossProjectReferences checks issue numbers and parents stay within the item project.
func TestUpdateCrossProjectReferences(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	other := e.f.external.addProject("other/lib")
	otherTask := e.itemIn(other, KindTask, 0, "other task", 9)
	otherUnit := e.itemIn(other, KindUnit, 0, "other unit", 8)
	unit := e.item(KindUnit, 0, "unit", 5)
	work := e.item(KindWorkItem, unit, "work", 0)

	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 9,
	}))
	if item.Issue == nil || *item.Issue != "example/app#9" {
		t.Fatalf("updated issue = %v, want example/app#9", item.Issue)
	}
	if row := e.row(unit); row.Issue == nil || *row.Issue != 9 {
		t.Fatalf("stored issue = %v, want 9", row.Issue)
	}

	before := dbtest.Dump(t, e.f.db)
	res := e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"parent": strconv.Itoa(int(otherTask)),
	})
	detail := utRequireError(t, res, apperr.InvalidArgument)
	for _, want := range []string{"parent", strconv.Itoa(int(otherTask)), "task", "other task"} {
		if !strings.Contains(detail, want) {
			t.Errorf("unit cross-project parent detail %q does not contain %q", detail, want)
		}
	}
	if got := dbtest.Dump(t, e.f.db); got != before {
		t.Errorf("unit cross-project parent changed the database")
	}

	res = e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(work)),
		"parent": strconv.Itoa(int(otherUnit)),
	})
	detail = utRequireError(t, res, apperr.InvalidArgument)
	for _, want := range []string{"parent", strconv.Itoa(int(otherUnit)), "unit", "other unit"} {
		if !strings.Contains(detail, want) {
			t.Errorf("work item cross-project parent detail %q does not contain %q", detail, want)
		}
	}
	if got := dbtest.Dump(t, e.f.db); got != before {
		t.Errorf("work item cross-project parent changed the database")
	}
}

// TestUpdateIssue checks updating, clearing, and rejecting issue numbers.
func TestUpdateIssue(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 5)
	other := e.item(KindUnit, 0, "other", 7)
	work := e.item(KindWorkItem, unit, "work", 0)
	baseline := e.lastSeq()

	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 9,
	}))
	if item.Issue == nil || *item.Issue != "example/app#9" {
		t.Fatalf("updated issue = %v, want example/app#9", item.Issue)
	}
	if row := e.row(unit); row.Issue == nil || *row.Issue != 9 {
		t.Fatalf("stored issue = %v, want 9", row.Issue)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("issue changes = %d, want 1: %+v", len(changes), changes)
	}
	if data := utDecodeItemUpdated(t, changes[0]); !utEqualStrings(data.Fields, []string{"issue"}) {
		t.Errorf("issue fields = %v, want issue", data.Fields)
	}

	baseline = e.lastSeq()
	res := e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 7,
	})
	detail := utRequireError(t, res, apperr.IssueTaken)
	if !strings.Contains(detail, strconv.Itoa(int(other))) && !strings.Contains(detail, "other") {
		t.Errorf("issue-taken detail %q does not name item %d", detail, other)
	}
	if row := e.row(unit); row.Issue == nil || *row.Issue != 9 {
		t.Fatalf("issue changed after issue-taken: %v", row.Issue)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("issue-taken appended changes up to %d, want %d", seq, baseline)
	}

	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 0,
	}))
	if item.Issue != nil {
		t.Errorf("removed issue = %v, want nil", item.Issue)
	}
	if row := e.row(unit); row.Issue != nil {
		t.Fatalf("stored issue after removal = %v, want nil", row.Issue)
	}
	if changes := e.changes(baseline); len(changes) != 1 || !utEqualStrings(utDecodeItemUpdated(t, changes[0]).Fields, []string{"issue"}) {
		t.Errorf("issue removal changes = %+v", changes)
	}

	before := e.row(unit)
	baseline = e.lastSeq()
	res = e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": -1,
	})
	utRequireError(t, res, apperr.InvalidArgument)
	if after := e.row(unit); after.Issue != nil {
		t.Fatalf("negative issue changed stored row: %v", after.Issue)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("negative issue appended changes up to %d, want %d", seq, baseline)
	}
	if before.ID != unit {
		t.Fatalf("unexpected unit id %d", before.ID)
	}

	res = e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(work)),
		"issue": 4,
	})
	utRequireError(t, res, apperr.InvalidArgument)
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("work item issue update appended changes up to %d, want %d", seq, baseline)
	}
}

// TestUpdateReferencesAndParentKinds checks item, parent, and dependency references in all supported forms.
func TestUpdateReferencesAndParentKinds(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ids", "issue forms", "full names", "cross project dependency"} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newUTEnv(t)
			e.session("architect-a")
			otherProject := e.f.external.addProject("other/lib")
			otherIssue := 9
			otherRow := itemRow{ProjectID: otherProject, Kind: KindUnit, Title: "other unit", Issue: &otherIssue}
			if err := e.f.db.Create(&otherRow).Error; err != nil {
				t.Fatalf("creating other task: %v", err)
			}
			e.event(otherRow.ID, newEvent{Item: otherRow.ID, Event: EventCreated})
			taskID := e.item(KindTask, 0, "task", 42)
			unitID := e.item(KindUnit, 0, "unit", 41)
			depID := e.item(KindUnit, 0, "dep target", 43)

			itemRef := strconv.Itoa(int(unitID))
			parentRef := strconv.Itoa(int(taskID))
			depRef := strconv.Itoa(int(depID))
			wantDep := depID
			switch name {
			case "issue forms":
				itemRef, parentRef, depRef = "#41", "#42", "#43"
			case "full names":
				itemRef, parentRef, depRef = "EXAMPLE/APP#41", "example/app#42", "example/app#43"
			case "cross project dependency":
				depRef = "other/lib#9"
				wantDep = otherRow.ID
			}
			res := e.update("architect-a", map[string]any{
				"item":                itemRef,
				"parent":              parentRef,
				"add_dependencies":    []map[string]any{{"on": depRef, "until": "started", "blocks": "start", "reason": "wait"}},
				"remove_dependencies": []map[string]any{{"on": depRef}},
			})
			item := utDecodeItem(t, res)
			if item.ID != int64(unitID) {
				t.Fatalf("resolved item = %d, want %d", item.ID, unitID)
			}
			if item.Parent == nil || *item.Parent != int64(taskID) {
				t.Fatalf("resolved parent = %v, want %d", item.Parent, taskID)
			}
			deps := e.deps(unitID)
			if len(deps) != 1 || deps[0].DependsOn != wantDep {
				t.Fatalf("resolved dependency = %+v, want on %d", deps, wantDep)
			}
		})
	}
}

// TestUpdateValidationErrors checks invalid arguments return the right code and detail without changing the ledger.
func TestUpdateValidationErrors(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	unit := e.item(KindUnit, 0, "unit", 0)
	work := e.item(KindWorkItem, unit, "work", 0)
	other := e.item(KindUnit, 0, "other unit", 0)
	baseline := e.lastSeq()

	cases := []struct {
		name      string
		as        string
		args      any
		want      apperr.Code
		detailHas []string
	}{
		{name: "missing session", as: "nobody", args: map[string]any{}, want: apperr.NotRegistered},
		{name: "missing item", args: map[string]any{}, want: apperr.InvalidArgument, detailHas: []string{"item"}},
		{name: "task parent", args: map[string]any{"item": strconv.Itoa(int(task)), "parent": strconv.Itoa(int(task))}, want: apperr.InvalidArgument},
		{name: "task empty parent", args: map[string]any{"item": strconv.Itoa(int(task)), "parent": ""}, want: apperr.InvalidArgument},
		{name: "work item issue", args: map[string]any{"item": strconv.Itoa(int(work)), "issue": 1}, want: apperr.InvalidArgument},
		{name: "work item owner", args: map[string]any{"item": strconv.Itoa(int(work)), "owner": "architect-a"}, want: apperr.InvalidArgument},
		{name: "work item empty parent", args: map[string]any{"item": strconv.Itoa(int(work)), "parent": ""}, want: apperr.InvalidArgument},
		{name: "unit parent unit", args: map[string]any{"item": strconv.Itoa(int(unit)), "parent": strconv.Itoa(int(other))}, want: apperr.InvalidArgument, detailHas: []string{"parent", strconv.Itoa(int(other)), "unit", "other unit"}},
		{name: "work item parent work item", args: map[string]any{"item": strconv.Itoa(int(work)), "parent": strconv.Itoa(int(work))}, want: apperr.InvalidArgument, detailHas: []string{"parent", strconv.Itoa(int(work)), "Work item"}},
		{name: "blank title", args: map[string]any{"item": strconv.Itoa(int(unit)), "title": "   "}, want: apperr.InvalidArgument},
		{name: "unknown owner", args: map[string]any{"item": strconv.Itoa(int(unit)), "owner": "missing"}, want: apperr.UnknownSession},
		{name: "malformed item", args: map[string]any{"item": "not-a-ref"}, want: apperr.InvalidArgument, detailHas: []string{"item", "item reference"}},
		{name: "item issue not recorded", args: map[string]any{"item": "#999"}, want: apperr.NotRecorded, detailHas: []string{"item", "example/app#999"}},
		{name: "parent issue not recorded", args: map[string]any{"item": strconv.Itoa(int(unit)), "parent": "#999"}, want: apperr.NotRecorded, detailHas: []string{"parent", "example/app#999"}},
		{name: "unknown top-level field", args: map[string]any{"item": strconv.Itoa(int(unit)), "bogus": 1}, want: apperr.InvalidArgument},
		{name: "nested add unknown field", args: json.RawMessage(`{"item":"` + strconv.Itoa(int(unit)) + `","add_dependencies":[{"on":"` + strconv.Itoa(int(other)) + `","until":"started","blocks":"start","reason":"r","extra":true}]}`), want: apperr.InvalidArgument},
		{name: "nested remove unknown field", args: json.RawMessage(`{"item":"` + strconv.Itoa(int(unit)) + `","remove_dependencies":[{"on":"` + strconv.Itoa(int(other)) + `","reason":"r"}]}`), want: apperr.InvalidArgument},
		{name: "add missing reason", args: map[string]any{"item": strconv.Itoa(int(unit)), "add_dependencies": []map[string]any{{"on": strconv.Itoa(int(other)), "until": "started", "blocks": "start"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "reason"}},
		{name: "add missing on", args: map[string]any{"item": strconv.Itoa(int(unit)), "add_dependencies": []map[string]any{{"until": "started", "blocks": "start", "reason": "r"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "on"}},
		{name: "add bad until", args: map[string]any{"item": strconv.Itoa(int(unit)), "add_dependencies": []map[string]any{{"on": strconv.Itoa(int(task)), "until": "approved", "blocks": "start", "reason": "r"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "until", "approved", "Task", "completed"}},
		{name: "remove missing on", args: map[string]any{"item": strconv.Itoa(int(unit)), "remove_dependencies": []map[string]any{{"until": "started"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "on"}},
		{name: "remove bad until", args: map[string]any{"item": strconv.Itoa(int(unit)), "remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(other)), "until": "bogus"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "until", "Unit", "started", "completed", "boarded"}},
		{name: "remove bad blocks", args: map[string]any{"item": strconv.Itoa(int(unit)), "remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(other)), "blocks": "bogus"}}}, want: apperr.InvalidArgument, detailHas: []string{"item 1", "blocks"}},
		{name: "task add dependency", args: map[string]any{"item": strconv.Itoa(int(task)), "add_dependencies": []map[string]any{{"on": strconv.Itoa(int(other)), "until": "started", "blocks": "start", "reason": "r"}}}, want: apperr.InvalidArgument, detailHas: []string{"add_dependencies", "task", "dependenc", "unit"}},
		{name: "task add empty dependencies", args: map[string]any{"item": strconv.Itoa(int(task)), "add_dependencies": []map[string]any{}}, want: apperr.InvalidArgument, detailHas: []string{"add_dependencies", "task", "dependenc", "unit"}},
		{name: "task remove dependency", args: map[string]any{"item": strconv.Itoa(int(task)), "remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(other))}}}, want: apperr.InvalidArgument, detailHas: []string{"remove_dependencies", "task", "dependenc", "unit"}},
		{name: "task remove empty dependencies", args: map[string]any{"item": strconv.Itoa(int(task)), "remove_dependencies": []map[string]any{}}, want: apperr.InvalidArgument, detailHas: []string{"remove_dependencies", "task", "dependenc", "unit"}},
	}
	for _, tc := range cases {
		as := tc.as
		if as == "" {
			as = "architect-a"
		}
		res := e.f.call(t, as, "update", tc.args)
		detail := utRequireError(t, res, tc.want)
		for _, want := range tc.detailHas {
			if !strings.Contains(detail, want) {
				t.Errorf("%s: detail %q does not contain %q", tc.name, detail, want)
			}
		}
	}
	nullArgs := json.RawMessage(`{"item":"` + strconv.Itoa(int(task)) + `","add_dependencies":null,"remove_dependencies":null}`)
	res := e.f.call(t, "architect-a", "update", nullArgs)
	if res.Status != 200 {
		t.Errorf("task with null dependencies = status %d code %q body %s, want 200", res.Status, res.Code, res.Body)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("failed validation appended changes up to %d, want %d", seq, baseline)
	}
}

// TestUpdateFailEachWrite checks failing any write rolls back a whole update.
func TestUpdateFailEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("fields and dependencies", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		e.session("architect-b")
		waiter := e.item(KindUnit, 0, "waiter", 0)
		oldTarget := e.item(KindUnit, 0, "old target", 0)
		e.event(oldTarget, newEvent{Item: oldTarget, Event: EventStarted})
		newTarget := e.item(KindUnit, 0, "new target", 0)
		e.dep(waiter, oldTarget, EventStarted, StepStart, "old")
		args := map[string]any{
			"item":                strconv.Itoa(int(waiter)),
			"title":               "new title",
			"owner":               "architect-b",
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(oldTarget))}},
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(newTarget)), "until": "started", "blocks": "start", "reason": "new",
			}},
		}
		do := func() error {
			res := e.f.call(t, "architect-a", "update", args)
			if res.Status < 200 || res.Status >= 300 {
				return fmt.Errorf("update status %d code %q", res.Status, res.Code)
			}
			return nil
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)
		row := e.row(waiter)
		if row.Title != "new title" || row.Owner == nil || *row.Owner != e.f.sessions.add("architect-b", e.project) {
			t.Fatalf("stored item after fail-each-write = %+v", row)
		}
		deps := e.deps(waiter)
		if len(deps) != 1 || deps[0].DependsOn != newTarget {
			t.Fatalf("dependencies after fail-each-write = %+v, want only %d", deps, newTarget)
		}
	})

	t.Run("dependency reason", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		waiter := e.item(KindUnit, 0, "waiter", 0)
		target := e.item(KindUnit, 0, "target", 0)
		e.dep(waiter, target, EventStarted, StepStart, "old")
		args := map[string]any{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "new",
			}},
		}
		do := func() error {
			res := e.f.call(t, "architect-a", "update", args)
			if res.Status < 200 || res.Status >= 300 {
				return fmt.Errorf("update status %d code %q", res.Status, res.Code)
			}
			return nil
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)
		deps := e.deps(waiter)
		if len(deps) != 1 || deps[0].Reason != "new" {
			t.Fatalf("dependencies after fail-each-write = %+v", deps)
		}
	})
}

// TestUpdateResponseShape checks the update response has the ledger.show list item fields.
func TestUpdateResponseShape(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	res := e.update("architect-a", map[string]any{"item": strconv.Itoa(int(unit))})
	item := utDecodeItem(t, res)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding response object: %v", err)
	}
	for _, key := range []string{"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("response body lacks field %q: %s", key, res.Body)
		}
	}
	if len(raw) != 11 {
		t.Errorf("response has %d fields, want 11: %s", len(raw), res.Body)
	}
	if item.ID != int64(unit) || item.Kind != KindUnit || item.Title != "unit" || item.Issue != nil ||
		item.Parent != nil || item.Owner != nil || item.Assignee != nil || item.Branch != nil || item.Blocked != nil {
		t.Errorf("zero-valued fields in response = %+v", item)
	}
	if item.StatusAt.IsZero() {
		t.Error("status_at is zero")
	}
	for _, key := range []string{"parent", "owner", "assignee", "branch", "blocked", "issue"} {
		if string(raw[key]) != "null" {
			t.Errorf("nullable field %s = %s, want null", key, raw[key])
		}
	}
}

// retireFakeSession writes name's record in the fake session store the way a
// retirement leaves it; a zero handedOverTo retires it without a hand-over.
func retireFakeSession(t *testing.T, sessions *fakeSessions, name string, at time.Time, by, handedOverTo session.SessionID) {
	t.Helper()
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	s, ok := sessions.byName[name]
	if !ok {
		t.Fatalf("session %q is not registered", name)
	}
	s.RetiredAt = at
	s.RetiredBy = by
	s.HandedOverTo = handedOverTo
	s.PeersAddress = ""
	sessions.byName[name] = s
	sessions.byID[s.ID] = s
}

// TestUpdateRetiredOwner checks that ledger.update refuses a retired session as
// owner, names the last session down its hand-over chain or that no session
// carries its work, and writes nothing.
func TestUpdateRetiredOwner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		chain     []string
		detailHas []string
		detailNot []string
	}{
		{
			name: "handed over", chain: []string{"architect-old", "architect-new"},
			detailHas: []string{"owner", "architect-old", "retired", `handed over to the session now named "architect-new"`},
		},
		{
			name: "retired without hand-over", chain: []string{"architect-old", ""},
			detailHas: []string{"owner", "architect-old", "retired", "without a hand-over"}, detailNot: []string{"architect-new"},
		},
		{
			name: "handed over twice", chain: []string{"architect-old", "architect-mid", "architect-new"},
			detailHas: []string{"owner", "architect-old", "retired", `handed over to the session now named "architect-new"`},
			detailNot: []string{"architect-mid"},
		},
		{
			name: "handed over to a session retired without hand-over", chain: []string{"architect-old", "architect-mid", ""},
			detailHas: []string{"owner", "architect-old", "retired", "no session carries its work now", "the last session on its hand-over chain was retired without a hand-over"},
			detailNot: []string{"architect-mid", "architect-new", "without a hand-over and no session took over"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newUTEnv(t)
			caller := e.session("architect-a")
			ids := map[string]session.SessionID{}
			for _, name := range []string{"architect-old", "architect-mid", "architect-new"} {
				ids[name] = e.session(name)
			}
			unit := e.item(KindUnit, 0, "unit", 0)
			if err := e.f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", caller).Error; err != nil {
				t.Fatalf("setting item owner: %v", err)
			}
			for i := 0; i+1 < len(tc.chain); i++ {
				retireFakeSession(t, e.f.sessions, tc.chain[i], e.f.clock.Now(), caller, ids[tc.chain[i+1]])
			}
			before := dbtest.Dump(t, e.f.db)

			res := e.update("architect-a", map[string]any{"item": strconv.Itoa(int(unit)), "owner": "architect-old"})
			detail := utRequireError(t, res, apperr.InvalidState)
			for _, want := range tc.detailHas {
				if !strings.Contains(detail, want) {
					t.Errorf("detail %q does not contain %q", detail, want)
				}
			}
			for _, unwanted := range tc.detailNot {
				if strings.Contains(detail, unwanted) {
					t.Errorf("detail %q unexpectedly contains %q", detail, unwanted)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Fatalf("refused update changed the database\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
