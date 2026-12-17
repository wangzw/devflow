package ledger

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

func wireTestUnmarshal(t *testing.T, value any) []map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var records []map[string]json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	return records
}

func wireTestKeys(t *testing.T, record map[string]json.RawMessage) []string {
	t.Helper()
	keys := make([]string, 0, len(record))
	for key := range record {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func wireTestString(t *testing.T, record map[string]json.RawMessage, key string) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(record[key], &value); err != nil {
		t.Fatalf("decoding %s as string from %s: %v", key, record[key], err)
	}
	return value
}

func wireTestInt(t *testing.T, record map[string]json.RawMessage, key string) int64 {
	t.Helper()
	var value int64
	if err := json.Unmarshal(record[key], &value); err != nil {
		t.Fatalf("decoding %s as int from %s: %v", key, record[key], err)
	}
	return value
}

func wireTestNull(t *testing.T, record map[string]json.RawMessage, key string) {
	t.Helper()
	if string(record[key]) != "null" {
		t.Errorf("%s = %s, want null", key, record[key])
	}
}

func wireTestTime(t *testing.T, record map[string]json.RawMessage, key string, want time.Time) {
	t.Helper()
	var value time.Time
	if err := json.Unmarshal(record[key], &value); err != nil {
		t.Fatalf("decoding %s as time from %s: %v", key, record[key], err)
	}
	if !value.Equal(want) {
		t.Errorf("%s = %v, want %v", key, value, want)
	}
}

// TestWireItemsFormat checks the item fields and nulls returned by wireItems.
func TestWireItemsFormat(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	loadTestUseProjects(f)
	base := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "Task"})
	loadTestAddEvent(t, f, eventRow{ItemID: task, Position: 1, At: base, Event: EventCreated})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Title: "Unit", Issue: loadTestIntPtr(12),
	})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 2, At: base.Add(time.Minute), Event: EventStarted})

	items, err := f.svc.loadItems(f.db, task, unit)
	if err != nil {
		t.Fatalf("loadItems: %v", err)
	}
	wired, err := f.svc.wireItems(f.db, items)
	if err != nil {
		t.Fatalf("wireItems: %v", err)
	}
	records := wireTestUnmarshal(t, wired)
	if len(records) != 2 {
		t.Fatalf("wireItems returned %d records, want 2", len(records))
	}
	wantKeys := []string{"id", "issue", "kind", "status", "title"}
	for i, record := range records {
		if got := wireTestKeys(t, record); !slices.Equal(got, wantKeys) {
			t.Errorf("record %d keys = %v, want %v", i, got, wantKeys)
		}
	}
	if got := wireTestInt(t, records[0], "id"); got != int64(task) {
		t.Errorf("task id = %d, want %d", got, task)
	}
	if got := wireTestString(t, records[0], "kind"); got != string(KindTask) {
		t.Errorf("task kind = %q", got)
	}
	if got := wireTestString(t, records[0], "title"); got != "Task" {
		t.Errorf("task title = %q", got)
	}
	wireTestNull(t, records[0], "issue")
	if got := wireTestString(t, records[0], "status"); got != "Created" {
		t.Errorf("task status = %q", got)
	}
	if got := wireTestString(t, records[1], "issue"); got != "example/app#12" {
		t.Errorf("unit issue = %q, want example/app#12", got)
	}
	if got := wireTestString(t, records[1], "status"); got != "In progress" {
		t.Errorf("unit status = %q, want In progress", got)
	}
	if calls := f.external.callCount("Get"); calls != 1 {
		t.Errorf("external.Get calls = %d, want 1", calls)
	}

	empty, err := f.svc.wireItems(f.db, nil)
	if err != nil {
		t.Fatalf("wireItems(nil): %v", err)
	}
	data, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("json.Marshal(empty): %v", err)
	}
	if string(data) != "[]" {
		t.Errorf("empty wireItems JSON = %s, want []", data)
	}
}

// TestWireListItemsFormatThreeKinds checks list item fields for tasks, units
// and work items, including nulls and local status times.
func TestWireListItemsFormatThreeKinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	loadTestUseProjects(f)
	architect := f.sessions.add("architect", project)
	engineer := f.sessions.add("engineer-1", project)
	base := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindTask, Title: "Task", Owner: loadTestSessionPtr(architect),
	})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit",
		Issue: loadTestIntPtr(12), Owner: loadTestSessionPtr(architect),
	})
	work := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit), Title: "Work item",
	})

	loadTestAddEvent(t, f, eventRow{ItemID: task, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 2, At: base.Add(time.Minute), Event: EventDispatched,
		Assignee: loadTestSessionPtr(engineer),
	})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 3, At: base.Add(2 * time.Minute), Event: EventStarted, Branch: "feature/12",
	})
	loadTestAddEvent(t, f, eventRow{ItemID: work, Position: 1, At: base, Event: EventCreated})

	items, err := f.svc.loadItems(f.db, task, unit, work)
	if err != nil {
		t.Fatalf("loadItems: %v", err)
	}
	wired, err := f.svc.wireListItems(f.db, items)
	if err != nil {
		t.Fatalf("wireListItems: %v", err)
	}
	if len(wired) != 3 {
		t.Fatalf("wireListItems returned %d items, want 3", len(wired))
	}

	tk := wired[0]
	if tk.ID != int64(task) || tk.Kind != KindTask || tk.Title != "Task" || tk.Issue != nil ||
		tk.Parent != nil || tk.Branch != nil || tk.Blocked != nil {
		t.Errorf("task = %+v", tk)
	}
	if tk.Owner == nil || *tk.Owner != "architect" || tk.Assignee != nil {
		t.Errorf("task owner = %v, assignee = %v", tk.Owner, tk.Assignee)
	}
	if tk.Status != "Created" || !tk.StatusAt.Equal(base) || tk.StatusAt.Location() != time.Local {
		t.Errorf("task status = %q, status_at = %v", tk.Status, tk.StatusAt)
	}

	u := wired[1]
	if u.ID != int64(unit) || u.Kind != KindUnit || u.Title != "Unit" || u.Status != "In progress" ||
		!u.StatusAt.Equal(base.Add(2*time.Minute)) || u.StatusAt.Location() != time.Local || u.Blocked != nil {
		t.Errorf("unit = %+v", u)
	}
	if u.Parent == nil || *u.Parent != int64(task) {
		t.Errorf("unit parent = %v, want %d", u.Parent, task)
	}
	if u.Owner == nil || *u.Owner != "architect" || u.Assignee == nil || *u.Assignee != "engineer-1" {
		t.Errorf("unit owner = %v, assignee = %v", u.Owner, u.Assignee)
	}
	if u.Branch == nil || *u.Branch != "feature/12" {
		t.Errorf("unit branch = %v, want feature/12", u.Branch)
	}
	if u.Issue == nil || *u.Issue != "example/app#12" {
		t.Errorf("unit issue = %v, want example/app#12", u.Issue)
	}

	w := wired[2]
	if w.ID != int64(work) || w.Kind != KindWorkItem || w.Title != "Work item" || w.Issue != nil ||
		w.Branch != nil || w.Blocked != nil || w.Status != "Created" {
		t.Errorf("work item = %+v", w)
	}
	if w.Parent == nil || *w.Parent != int64(unit) {
		t.Errorf("work item parent = %v, want %d", w.Parent, unit)
	}
	if w.Owner == nil || *w.Owner != "architect" || w.Assignee == nil || *w.Assignee != "engineer-1" {
		t.Errorf("work item owner = %v, assignee = %v", w.Owner, w.Assignee)
	}

	records := wireTestUnmarshal(t, wired)
	wantKeys := []string{
		"assignee", "blocked", "branch", "id", "issue", "kind", "owner", "parent", "status", "status_at", "title",
	}
	for i, record := range records {
		if got := wireTestKeys(t, record); !slices.Equal(got, wantKeys) {
			t.Errorf("record %d keys = %v, want %v", i, got, wantKeys)
		}
	}
	wireTestNull(t, records[0], "issue")
	wireTestNull(t, records[0], "parent")
	wireTestNull(t, records[0], "assignee")
	wireTestNull(t, records[0], "branch")
	wireTestNull(t, records[0], "blocked")
	wireTestTime(t, records[0], "status_at", base)
	if got := wireTestString(t, records[1], "issue"); got != "example/app#12" {
		t.Errorf("unit issue = %q", got)
	}
	if got := wireTestInt(t, records[1], "parent"); got != int64(task) {
		t.Errorf("unit parent = %q, want %d", records[1]["parent"], task)
	}
	wireTestNull(t, records[1], "blocked")
	wireTestNull(t, records[2], "issue")
	wireTestNull(t, records[2], "branch")
	wireTestNull(t, records[2], "blocked")
	if got := wireTestString(t, records[2], "owner"); got != "architect" {
		t.Errorf("work item owner = %q", got)
	}
	if got := wireTestString(t, records[2], "assignee"); got != "engineer-1" {
		t.Errorf("work item assignee = %q", got)
	}

	empty, err := f.svc.wireListItems(f.db, nil)
	if err != nil {
		t.Fatalf("wireListItems(nil): %v", err)
	}
	data, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("json.Marshal(empty): %v", err)
	}
	if string(data) != "[]" {
		t.Errorf("empty wireListItems JSON = %s, want []", data)
	}
}

// TestWireListItemsBlockedAndUnitFollows checks blocked output and that a work
// item's owner and assignee follow its unit.
func TestWireListItemsBlockedAndUnitFollows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	loadTestUseProjects(f)
	architect := f.sessions.add("architect", project)
	architect2 := f.sessions.add("architect-2", project)
	engineer := f.sessions.add("engineer-1", project)
	engineer2 := f.sessions.add("engineer-2", project)
	base := time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindTask, Title: "Task", Owner: loadTestSessionPtr(architect),
	})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit",
		Owner: loadTestSessionPtr(architect),
	})
	other := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waited unit"})
	work := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit), Title: "Work item",
	})

	loadTestAddEvent(t, f, eventRow{ItemID: task, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 2, At: base.Add(time.Minute), Event: EventDispatched,
		Assignee: loadTestSessionPtr(engineer),
	})
	loadTestAddEvent(t, f, eventRow{ItemID: other, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: work, Position: 1, At: base, Event: EventCreated})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: unit, DependsOn: other, Until: EventStarted, Blocks: StepStart, Reason: "wait for start",
	})
	data, err := json.Marshal(DependencyData{Step: StepStart, CausedByItem: other})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyUnmet,
		At: base.Add(4 * time.Minute), Data: string(data),
	})

	items, err := f.svc.loadItems(f.db, unit, work)
	if err != nil {
		t.Fatalf("loadItems: %v", err)
	}
	wired, err := f.svc.wireListItems(f.db, items)
	if err != nil {
		t.Fatalf("wireListItems: %v", err)
	}
	if wired[0].Blocked == nil {
		t.Fatalf("unit blocked = nil, want blocked at start")
	}
	if wired[0].Blocked.Step != StepStart || !wired[0].Blocked.Since.Equal(base.Add(4*time.Minute)) ||
		wired[0].Blocked.Since.Location() != time.Local {
		t.Errorf("unit blocked = %+v", wired[0].Blocked)
	}
	if wired[1].Blocked != nil {
		t.Errorf("work item blocked = %+v, want nil", wired[1].Blocked)
	}
	if wired[1].Owner == nil || *wired[1].Owner != "architect" ||
		wired[1].Assignee == nil || *wired[1].Assignee != "engineer-1" {
		t.Errorf("work item owner = %v, assignee = %v", wired[1].Owner, wired[1].Assignee)
	}

	records := wireTestUnmarshal(t, wired)
	blockedKeys := []string{"since", "step"}
	var blocked map[string]json.RawMessage
	if err = json.Unmarshal(records[0]["blocked"], &blocked); err != nil {
		t.Fatalf("decoding blocked: %v", err)
	}
	if got := wireTestKeys(t, blocked); !slices.Equal(got, blockedKeys) {
		t.Errorf("blocked keys = %v, want %v", got, blockedKeys)
	}
	if got := wireTestString(t, blocked, "step"); got != string(StepStart) {
		t.Errorf("blocked step = %q, want %q", got, StepStart)
	}
	wireTestTime(t, blocked, "since", base.Add(4*time.Minute))
	wireTestNull(t, records[1], "blocked")

	if err = f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", architect2).Error; err != nil {
		t.Fatalf("updating unit owner: %v", err)
	}
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 3, At: base.Add(5 * time.Minute), Event: EventDispatched,
		Assignee: loadTestSessionPtr(engineer2),
	})
	items, err = f.svc.loadItems(f.db, unit, work)
	if err != nil {
		t.Fatalf("loadItems after unit change: %v", err)
	}
	wired, err = f.svc.wireListItems(f.db, items)
	if err != nil {
		t.Fatalf("wireListItems after unit change: %v", err)
	}
	for _, got := range wired {
		if got.Owner == nil || *got.Owner != "architect-2" {
			t.Errorf("item %d owner = %v, want architect-2", got.ID, got.Owner)
		}
		if got.Assignee == nil || *got.Assignee != "engineer-2" {
			t.Errorf("item %d assignee = %v, want engineer-2", got.ID, got.Assignee)
		}
	}
	if wired[0].Blocked == nil || !wired[0].Blocked.Since.Equal(base.Add(4*time.Minute)) {
		t.Errorf("unit blocked after dispatch = %+v, want since %v", wired[0].Blocked, base.Add(4*time.Minute))
	}

	_, err = f.svc.wireListItems(f.db, []Item{{ID: 99999}})
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestWireDifferentProjectsAndRecorderName checks issue formatting per project,
// project lookup caching, and recorderName.
func TestWireDifferentProjectsAndRecorderName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	one := f.external.addProject("owner/one")
	two := f.external.addProject("owner/two")
	loadTestUseProjects(f)
	base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

	first := loadTestAddItem(t, f, itemRow{
		ProjectID: one, Kind: KindTask, Title: "one", Issue: loadTestIntPtr(7),
	})
	second := loadTestAddItem(t, f, itemRow{
		ProjectID: two, Kind: KindTask, Title: "two", Issue: loadTestIntPtr(7),
	})
	third := loadTestAddItem(t, f, itemRow{
		ProjectID: one, Kind: KindTask, Title: "three", Issue: loadTestIntPtr(8),
	})
	fourth := loadTestAddItem(t, f, itemRow{
		ProjectID: one, Kind: KindTask, Title: "four",
	})
	for _, id := range []ItemID{first, second, third, fourth} {
		loadTestAddEvent(t, f, eventRow{ItemID: id, Position: 1, At: base, Event: EventCreated})
	}

	items, err := f.svc.loadItems(f.db, first, second, third, fourth)
	if err != nil {
		t.Fatalf("loadItems: %v", err)
	}
	before := f.external.callCount("Get")
	wired, err := f.svc.wireItems(f.db, items)
	if err != nil {
		t.Fatalf("wireItems: %v", err)
	}
	if calls := f.external.callCount("Get") - before; calls != 2 {
		t.Errorf("wireItems external.Get calls = %d, want 2", calls)
	}
	records := wireTestUnmarshal(t, wired)
	wantIssues := []json.RawMessage{
		json.RawMessage(`"owner/one#7"`),
		json.RawMessage(`"owner/two#7"`),
		json.RawMessage(`"owner/one#8"`),
	}
	for i, want := range wantIssues {
		if got := records[i]["issue"]; string(got) != string(want) {
			t.Errorf("record %d issue = %s, want %s", i, got, want)
		}
	}
	wireTestNull(t, records[3], "issue")

	before = f.external.callCount("Get")
	listed, err := f.svc.wireListItems(f.db, items)
	if err != nil {
		t.Fatalf("wireListItems: %v", err)
	}
	if calls := f.external.callCount("Get") - before; calls != 2 {
		t.Errorf("wireListItems external.Get calls = %d, want 2", calls)
	}
	listRecords := wireTestUnmarshal(t, listed)
	for i, want := range wantIssues {
		if got := listRecords[i]["issue"]; string(got) != string(want) {
			t.Errorf("list record %d issue = %s, want %s", i, got, want)
		}
	}
	wireTestNull(t, listRecords[3], "issue")

	sessionID := f.sessions.add("architect", one)
	names := map[session.SessionID]string{sessionID: "architect"}
	if got := recorderName(names, 0); got != "service" {
		t.Errorf("recorderName(0) = %q, want service", got)
	}
	if got := recorderName(names, sessionID); got != "architect" {
		t.Errorf("recorderName(%d) = %q, want architect", sessionID, got)
	}
	if got := recorderName(names, sessionID+100); got != "" {
		t.Errorf("recorderName(missing) = %q, want empty", got)
	}
}
