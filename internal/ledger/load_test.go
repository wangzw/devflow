package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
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

func loadTestIntPtr(v int) *int { return &v }

func loadTestItemIDPtr(v ItemID) *ItemID { return &v }

func loadTestSessionPtr(v session.SessionID) *session.SessionID { return &v }

func loadTestTimePtr(v time.Time) *time.Time { return &v }

func loadTestAddItem(t *testing.T, f *fixture, row itemRow) ItemID {
	t.Helper()
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating item: %v", err)
	}
	return row.ID
}

func loadTestAddEvent(t *testing.T, f *fixture, row eventRow) EventID {
	t.Helper()
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating event: %v", err)
	}
	return row.ID
}

func loadTestAddDependency(t *testing.T, f *fixture, row dependencyRow) {
	t.Helper()
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating dependency: %v", err)
	}
}

func loadTestAddChange(t *testing.T, f *fixture, row changeRow) {
	t.Helper()
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating change: %v", err)
	}
}

func loadTestUseProjects(f *fixture) {
	f.external.GetFn = func(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
		project, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return project, nil
	}
}

func loadTestCheckCode(t *testing.T, err error, want apperr.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %q", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("error = %v (code %q, ok=%v), want code %q", err, code, ok, want)
	}
}

func loadTestSeedItems(t *testing.T, f *fixture, project external.ProjectID, prefix string, n int) []ItemID {
	t.Helper()
	seed := func(suffix string) []itemRow {
		rows := make([]itemRow, n)
		for i := range rows {
			rows[i] = itemRow{
				ProjectID: project,
				Kind:      KindUnit,
				Title:     fmt.Sprintf("%s-%s-%d", prefix, suffix, i),
			}
		}
		if err := f.db.CreateInBatches(&rows, 500).Error; err != nil {
			t.Fatalf("creating %d %s items: %v", n, suffix, err)
		}
		var saved []itemRow
		if err := f.db.Where("title LIKE ?", prefix+"-"+suffix+"-%").Order("id").Find(&saved).Error; err != nil {
			t.Fatalf("reading seeded %s items: %v", suffix, err)
		}
		if len(saved) != n {
			t.Fatalf("seeded %d %s items, found %d", n, suffix, len(saved))
		}
		return saved
	}
	waiters := seed("waiter")
	targets := seed("target")
	at := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	ids := make([]ItemID, n)
	events := make([]eventRow, 0, 2*n)
	deps := make([]dependencyRow, n)
	for i := range waiters {
		ids[i] = waiters[i].ID
		events = append(events,
			eventRow{ItemID: waiters[i].ID, Position: 1, At: at, Event: EventCreated},
			eventRow{ItemID: targets[i].ID, Position: 1, At: at, Event: EventCreated},
		)
		deps[i] = dependencyRow{
			ItemID: waiters[i].ID, DependsOn: targets[i].ID, Until: EventStarted, Blocks: StepStart, Reason: "wait",
		}
	}
	if err := f.db.CreateInBatches(&events, 500).Error; err != nil {
		t.Fatalf("creating events for %d items: %v", n, err)
	}
	if err := f.db.CreateInBatches(&deps, 500).Error; err != nil {
		t.Fatalf("creating dependencies for %d items: %v", n, err)
	}
	return ids
}

// TestLoadGetAndByIssue checks Get and ByIssue lookups across projects and
// their not-found and not-recorded errors.
func TestLoadGetAndByIssue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	loadTestUseProjects(f)
	one := f.external.addProject("one/app")
	two := f.external.addProject("two/app")
	base := time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: one, Kind: KindTask, Title: "Task A", Issue: loadTestIntPtr(7),
	})
	loadTestAddEvent(t, f, eventRow{ItemID: task, Position: 1, At: base, Event: EventCreated})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: two, Kind: KindUnit, Title: "Unit B", Issue: loadTestIntPtr(7),
	})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base.Add(time.Minute), Event: EventCreated})

	got, err := f.svc.Get(f.db, task)
	if err != nil {
		t.Fatalf("Get(task): %v", err)
	}
	if got.ID != task || got.Project != one || got.Kind != KindTask || got.Title != "Task A" ||
		got.Issue != 7 || got.Status != EventCreated || !got.StatusAt.Equal(base) {
		t.Errorf("Get(task) = %+v", got)
	}

	_, err = f.svc.Get(f.db, 99999)
	loadTestCheckCode(t, err, apperr.NotFound)
	_, err = f.svc.Get(f.db, 99998)
	loadTestCheckCode(t, err, apperr.NotFound)

	for _, tc := range []struct {
		name    string
		project external.ProjectID
		number  int
		want    ItemID
	}{
		{name: "first project", project: one, number: 7, want: task},
		{name: "second project", project: two, number: 7, want: unit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, byIssueErr := f.svc.ByIssue(f.db, tc.project, tc.number)
			if byIssueErr != nil {
				t.Fatalf("ByIssue(%d, %d): %v", tc.project, tc.number, byIssueErr)
			}
			if got.ID != tc.want {
				t.Errorf("ByIssue(%d, %d).ID = %d, want %d", tc.project, tc.number, got.ID, tc.want)
			}
		})
	}
	_, err = f.svc.ByIssue(f.db, one, 8)
	loadTestCheckCode(t, err, apperr.NotRecorded)
	if !strings.Contains(err.Error(), "one/app#8") {
		t.Errorf("ByIssue missing issue error = %q, want project name and issue one/app#8", err)
	}
	_, err = f.svc.ByIssue(f.db, one, 0)
	loadTestCheckCode(t, err, apperr.NotRecorded)
	if !strings.Contains(err.Error(), "one/app#0") {
		t.Errorf("ByIssue zero issue error = %q, want one/app#0", err)
	}
}

// TestLoadGetMany checks GetMany for empty, duplicate, populated and missing
// IDs and that each result matches Get.
func TestLoadGetMany(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	owner := f.sessions.add("architect", project)
	engineer := f.sessions.add("engineer", project)
	base := time.Date(2026, 1, 2, 5, 30, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindTask, Title: "Task", Owner: loadTestSessionPtr(owner),
	})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit",
		Owner: loadTestSessionPtr(owner),
	})
	work := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit), Title: "Work",
	})
	target := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Title: "Target",
	})
	loadTestAddEvent(t, f, eventRow{ItemID: task, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 2, At: base.Add(time.Minute), Event: EventDispatched,
		Assignee: loadTestSessionPtr(engineer),
	})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 3, At: base.Add(2 * time.Minute), Event: EventStarted, Branch: "feature/batch",
	})
	loadTestAddEvent(t, f, eventRow{ItemID: work, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: target, Position: 1, At: base, Event: EventCreated})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: work, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "wait for target",
	})

	for name, ids := range map[string][]ItemID{"nil": nil, "empty": {}} {
		got, err := f.svc.GetMany(f.db, ids)
		if err != nil {
			t.Fatalf("GetMany(%s): %v", name, err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("GetMany(%s) = %#v, want non-nil empty map", name, got)
		}
	}

	many, err := f.svc.GetMany(f.db, []ItemID{work, task, unit, work})
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	if len(many) != 3 {
		t.Fatalf("GetMany returned %d items, want 3 unique items", len(many))
	}
	for _, id := range []ItemID{work, task, unit} {
		one, getErr := f.svc.Get(f.db, id)
		if getErr != nil {
			t.Fatalf("Get(%d): %v", id, getErr)
		}
		got, ok := many[id]
		if !ok {
			t.Errorf("GetMany is missing item %d", id)
			continue
		}
		if !reflect.DeepEqual(got, one) {
			t.Errorf("GetMany[%d] = %+v, Get = %+v", id, got, one)
		}
	}

	missing, err := f.svc.GetMany(f.db, []ItemID{task, 99999, unit})
	loadTestCheckCode(t, err, apperr.NotFound)
	if len(missing) != 0 {
		t.Errorf("GetMany with missing ID returned partial results: %#v", missing)
	}
}

// TestStatusLoaderMatchesDerive checks the status-only item projection agrees
// with full derivation across deleted, replanned, reopened and repeated
// dispatch events and work items.
func TestStatusLoaderMatchesDerive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	owner := f.sessions.add("architect", project)
	engineer1 := f.sessions.add("engineer-1", project)
	engineer2 := f.sessions.add("engineer-2", project)
	base := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindTask, Title: "Task", Owner: loadTestSessionPtr(owner),
	})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit",
		Owner: loadTestSessionPtr(owner),
	})
	work := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit), Title: "Work",
		Owner: loadTestSessionPtr(owner),
	})
	target := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Target"})
	repeatDispatch := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Repeated dispatch",
		Owner: loadTestSessionPtr(owner),
	})
	deletedUnit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Deleted last event",
		Owner: loadTestSessionPtr(owner),
	})

	deletedStarted := eventRow{
		ItemID: unit, Position: 6, At: base.Add(5 * time.Minute), Event: EventStarted, Branch: "feature/deleted",
	}
	deletedStarted.DeletedAt = loadTestTimePtr(base.Add(20 * time.Minute))
	deletedSubmitted := eventRow{
		ItemID: deletedUnit, Position: 2, At: base.Add(time.Minute), Event: EventSubmitted,
	}
	deletedSubmitted.DeletedAt = loadTestTimePtr(base.Add(2 * time.Minute))
	for _, row := range []eventRow{
		{ItemID: task, Position: 1, At: base, Event: EventCreated},
		{ItemID: task, Position: 2, At: base.Add(time.Minute), Event: EventStarted, Branch: "feature/task"},
		{ItemID: unit, Position: 1, At: base, Event: EventCreated},
		{ItemID: unit, Position: 2, At: base.Add(time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer1)},
		{ItemID: unit, Position: 3, At: base.Add(2 * time.Minute), Event: EventStarted, Branch: "feature/old"},
		{ItemID: unit, Position: 4, At: base.Add(3 * time.Minute), Event: EventReplanned},
		{ItemID: unit, Position: 5, At: base.Add(4 * time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer2)},
		deletedStarted,
		{ItemID: unit, Position: 7, At: base.Add(6 * time.Minute), Event: EventLanded},
		{ItemID: unit, Position: 8, At: base.Add(7 * time.Minute), Event: EventReopened},
		{ItemID: unit, Position: 9, At: base.Add(8 * time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer1)},
		{ItemID: unit, Position: 10, At: base.Add(9 * time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer2)},
		{ItemID: unit, Position: 11, At: base.Add(10 * time.Minute), Event: EventStarted, Branch: "feature/new"},
		{ItemID: work, Position: 1, At: base.Add(time.Minute), Event: EventCreated},
		{ItemID: work, Position: 2, At: base.Add(2 * time.Minute), Event: EventStarted, Branch: "work/branch"},
		{ItemID: work, Position: 3, At: base.Add(3 * time.Minute), Event: EventSubmitted},
		{ItemID: target, Position: 1, At: base, Event: EventCreated},
		{ItemID: target, Position: 2, At: base.Add(time.Minute), Event: EventCompleted},
		{ItemID: repeatDispatch, Position: 1, At: base.Add(time.Minute), Event: EventCreated},
		{ItemID: repeatDispatch, Position: 2, At: base.Add(2 * time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer1)},
		{ItemID: repeatDispatch, Position: 3, At: base.Add(3 * time.Minute), Event: EventDispatched, Assignee: loadTestSessionPtr(engineer2)},
		{ItemID: deletedUnit, Position: 1, At: base, Event: EventCreated},
		deletedSubmitted,
	} {
		loadTestAddEvent(t, f, row)
	}
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: work, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "wait",
	})
	data, _ := json.Marshal(DependencyData{Step: StepStart, CausedByItem: target})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyUnmet,
		At: base.Add(11 * time.Minute), Data: string(data),
	})

	ordered := []ItemID{work, task, unit, target, repeatDispatch, deletedUnit}
	got, err := f.svc.loadItemsStatus(f.db, ordered)
	if err != nil {
		t.Fatalf("loadItemsStatus: %v", err)
	}
	repeatIdx := queryIndex(t, ordered, repeatDispatch)
	if got[repeatIdx].Status != EventDispatched || !got[repeatIdx].StatusAt.Equal(base.Add(2*time.Minute)) ||
		!got[repeatIdx].StepStartedAt.Equal(base.Add(3*time.Minute)) {
		t.Errorf("repeatDispatch = %+v, want status dispatched at %v and step started at %v",
			got[repeatIdx], base.Add(2*time.Minute), base.Add(3*time.Minute))
	}
	deletedIdx := queryIndex(t, ordered, deletedUnit)
	if got[deletedIdx].Status != EventCreated || !got[deletedIdx].StatusAt.Equal(base) ||
		!got[deletedIdx].StepStartedAt.Equal(base) {
		t.Errorf("deletedUnit = %+v, want status created at %v", got[deletedIdx], base)
	}
	state, err := f.svc.loadState(f.db, ordered)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	want, err := loadItemsFromState(state, ordered)
	if err != nil {
		t.Fatalf("loadItemsFromState: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("loadItemsStatus = %+v, want derive %+v", got, want)
	}
	for _, id := range ordered {
		one, getErr := f.svc.Get(f.db, id)
		if getErr != nil {
			t.Fatalf("Get(%d): %v", id, getErr)
		}
		if !reflect.DeepEqual(one, want[queryIndex(t, ordered, id)]) {
			t.Errorf("Get(%d) = %+v, want %+v", id, one, want[queryIndex(t, ordered, id)])
		}
	}
	byIDs, err := f.svc.GetMany(f.db, []ItemID{work, task, unit, work})
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	if len(byIDs) != 3 {
		t.Fatalf("GetMany returned %d items, want 3", len(byIDs))
	}
	filter := Filter{Project: project, Kinds: []Kind{KindTask, KindUnit, KindWorkItem}}
	gotList, err := f.svc.List(f.db, filter)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	_, wantList, err := f.svc.listState(f.db, filter)
	if err != nil {
		t.Fatalf("listState: %v", err)
	}
	if !reflect.DeepEqual(gotList, wantList) {
		t.Errorf("List = %+v, want %+v", gotList, wantList)
	}
}

func queryIndex(t *testing.T, ids []ItemID, want ItemID) int {
	t.Helper()
	for i, id := range ids {
		if id == want {
			return i
		}
	}
	t.Fatalf("item %d not in list", want)
	return -1
}

// TestSummaryMatchesList checks Summary agrees with showSummary over List for
// tasks, units, work items and missing IDs.
func TestSummaryMatchesList(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	task := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "Task"})
	empty := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "Empty"})
	parentUnit := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Parent unit"})
	work := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(parentUnit), Title: "Work",
	})
	landed := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Landed"})
	completed := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Completed"})
	withdrawn := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Withdrawn"})
	repeatedLanded := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Repeated dispatch landed"})
	open := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Open"})
	reopened := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Reopened"})
	deletedLanded := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Deleted landed"})
	deletedDispatch := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Deleted dispatch"})
	deletedReopen := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Deleted reopen"})
	workCompleted := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(parentUnit), Title: "Work completed",
	})
	workWithdrawn := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(parentUnit), Title: "Work withdrawn",
	})

	for _, id := range []ItemID{task, empty, parentUnit, work, landed, completed, withdrawn, repeatedLanded, open, reopened, deletedLanded, deletedDispatch, deletedReopen, workCompleted, workWithdrawn} {
		f.event(t, "", newEvent{Item: id, Event: EventCreated})
	}
	f.event(t, "", newEvent{Item: landed, Event: EventStarted})
	f.event(t, "", newEvent{Item: landed, Event: EventLanded})
	f.event(t, "", newEvent{Item: completed, Event: EventCompleted})
	f.event(t, "", newEvent{Item: completed, Event: EventReplanned})
	f.event(t, "", newEvent{Item: withdrawn, Event: EventWithdrawn})
	f.event(t, "", newEvent{Item: repeatedLanded, Event: EventDispatched})
	f.event(t, "", newEvent{Item: repeatedLanded, Event: EventLanded})
	f.event(t, "", newEvent{Item: repeatedLanded, Event: EventDispatched})
	f.event(t, "", newEvent{Item: open, Event: EventDispatched})
	f.event(t, "", newEvent{Item: open, Event: EventDispatched})
	f.event(t, "", newEvent{Item: reopened, Event: EventDispatched})
	f.event(t, "", newEvent{Item: reopened, Event: EventReopened})
	f.event(t, "", newEvent{Item: reopened, Event: EventLanded})
	f.event(t, "", newEvent{Item: reopened, Event: EventDispatched})
	deletedLandedEvent := f.event(t, "", newEvent{Item: deletedLanded, Event: EventLanded})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deletedLandedEvent).Update("deleted_at", f.clock.Now()).Error; err != nil {
		t.Fatalf("deleting landed event: %v", err)
	}
	deletedDispatchEvent := f.event(t, "", newEvent{Item: deletedDispatch, Event: EventDispatched})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deletedDispatchEvent).Update("deleted_at", f.clock.Now()).Error; err != nil {
		t.Fatalf("deleting dispatched event: %v", err)
	}
	f.event(t, "", newEvent{Item: deletedDispatch, Event: EventLanded})
	f.event(t, "", newEvent{Item: deletedDispatch, Event: EventDispatched})
	f.event(t, "", newEvent{Item: deletedReopen, Event: EventDispatched})
	deletedReopenEvent := f.event(t, "", newEvent{Item: deletedReopen, Event: EventReopened})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deletedReopenEvent).Update("deleted_at", f.clock.Now()).Error; err != nil {
		t.Fatalf("deleting reopened event: %v", err)
	}
	f.event(t, "", newEvent{Item: deletedReopen, Event: EventLanded})
	f.event(t, "", newEvent{Item: deletedReopen, Event: EventDispatched})
	f.event(t, "", newEvent{Item: workCompleted, Event: EventCompleted})
	f.event(t, "", newEvent{Item: workWithdrawn, Event: EventWithdrawn})

	check := func(id ItemID, kind Kind, wantSummary string) {
		t.Helper()
		got, err := f.svc.Summary(f.db, id)
		if err != nil {
			t.Fatalf("Summary(%d): %v", id, err)
		}
		children, err := f.svc.List(f.db, Filter{Parent: id})
		if err != nil {
			t.Fatalf("List(parent %d): %v", id, err)
		}
		want := showSummary(kind, children)
		if got != want || got != wantSummary {
			t.Errorf("Summary(%d) = %q, want %q (List derived %q)", id, got, wantSummary, want)
		}
	}
	check(task, KindTask, "9 units, 3 landed, 1 completed, 1 withdrawn")
	check(empty, KindTask, "0 units")
	check(parentUnit, KindUnit, "3 work items, 1 completed, 1 withdrawn")
	children, err := f.svc.List(f.db, Filter{Parent: task})
	if err != nil {
		t.Fatalf("List(task children): %v", err)
	}
	for _, child := range children {
		switch child.ID {
		case reopened:
			if child.Status != EventDispatched {
				t.Errorf("reopened child status = %q, want %q", child.Status, EventDispatched)
			}
		case deletedLanded:
			if child.Status != EventCreated {
				t.Errorf("deletedLanded child status = %q, want %q", child.Status, EventCreated)
			}
		case deletedDispatch:
			if child.Status != EventDispatched {
				t.Errorf("deletedDispatch child status = %q, want %q", child.Status, EventDispatched)
			}
		case deletedReopen:
			if child.Status != EventLanded {
				t.Errorf("deletedReopen child status = %q, want %q", child.Status, EventLanded)
			}
		}
	}
	got, err := f.svc.Summary(f.db, work)
	if err != nil || got != "" {
		t.Errorf("Summary(work item) = %q, %v, want empty", got, err)
	}
	_, err = f.svc.Summary(f.db, 99999)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestBlockedManyMatchesBlockedOnStatusFlows checks BlockedMany agrees with
// Blocked across blocking step entry times, UnmetSince changes, met targets,
// work-item targets, deleted events and targets that can no longer meet their dependency.
func TestBlockedManyMatchesBlockedOnStatusFlows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	targetOpen := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Open target"})
	targetEnded := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Ended target"})
	targetMet := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Met target"})
	unitParent := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Unit parent"})
	workItem := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unitParent), Title: "Work item",
	})
	prevCreated := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Prev created"})
	startedThenDispatch := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Started then dispatch"})
	approved := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Approved"})
	unmetChanged := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Unmet changed"})
	met := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Met"})
	neverMet := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Never met"})
	targetWorkParent := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Work target parent"})
	targetWork := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(targetWorkParent), Title: "Work target",
	})
	targetDeletedEvent := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Deleted event target"})
	waitingOnWork := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waiting on work"})
	waitingOnDeleted := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waiting on deleted"})
	multiWaiter := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Multiple dependencies"})

	add := func(id ItemID, events ...eventRow) {
		for i := range events {
			events[i].ItemID = id
			events[i].Position = i + 1
			loadTestAddEvent(t, f, events[i])
		}
	}
	add(targetOpen, eventRow{At: base, Event: EventCreated})
	add(targetEnded, eventRow{At: base, Event: EventCreated}, eventRow{At: base.Add(time.Minute), Event: EventCompleted})
	add(targetMet, eventRow{At: base, Event: EventCreated}, eventRow{At: base.Add(time.Minute), Event: EventStarted})
	add(unitParent, eventRow{At: base, Event: EventCreated})
	add(workItem, eventRow{At: base, Event: EventCreated})
	add(prevCreated, eventRow{At: base, Event: EventCreated},
		eventRow{At: base.Add(time.Minute), Event: EventDispatched})
	add(startedThenDispatch, eventRow{At: base, Event: EventCreated},
		eventRow{At: base.Add(time.Minute), Event: EventStarted},
		eventRow{At: base.Add(2 * time.Minute), Event: EventDispatched})
	add(approved, eventRow{At: base, Event: EventCreated},
		eventRow{At: base.Add(time.Minute), Event: EventSubmitted},
		eventRow{At: base.Add(2 * time.Minute), Event: EventApproved})
	add(unmetChanged, eventRow{At: base, Event: EventCreated})
	add(met, eventRow{At: base, Event: EventCreated})
	add(neverMet, eventRow{At: base, Event: EventCreated})
	add(targetWorkParent, eventRow{At: base, Event: EventCreated},
		eventRow{At: base.Add(time.Minute), Event: EventCompleted})
	add(targetWork, eventRow{At: base, Event: EventCreated})
	add(targetDeletedEvent, eventRow{At: base, Event: EventCreated},
		eventRow{At: base.Add(time.Minute), Event: EventStarted, DeletedAt: loadTestTimePtr(base.Add(2 * time.Minute))})
	add(waitingOnWork, eventRow{At: base, Event: EventCreated})
	add(waitingOnDeleted, eventRow{At: base, Event: EventCreated})
	add(multiWaiter, eventRow{At: base, Event: EventCreated})

	for _, dep := range []dependencyRow{
		{ItemID: workItem, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "work wait"},
		{ItemID: prevCreated, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		{ItemID: startedThenDispatch, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		{ItemID: approved, DependsOn: targetOpen, Until: EventStarted, Blocks: StepBoard, Reason: "board wait"},
		{ItemID: unmetChanged, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		{ItemID: met, DependsOn: targetMet, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		{ItemID: neverMet, DependsOn: targetEnded, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		{ItemID: waitingOnWork, DependsOn: targetWork, Until: EventStarted, Blocks: StepStart, Reason: "wait for work"},
		{ItemID: waitingOnDeleted, DependsOn: targetDeletedEvent, Until: EventStarted, Blocks: StepStart, Reason: "wait for deleted"},
		{ItemID: multiWaiter, DependsOn: targetMet, Until: EventStarted, Blocks: StepStart, Reason: "met start"},
		{ItemID: multiWaiter, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "open start"},
		{ItemID: multiWaiter, DependsOn: targetOpen, Until: EventApproved, Blocks: StepStart, Reason: "open approved"},
		{ItemID: multiWaiter, DependsOn: targetEnded, Until: EventStarted, Blocks: StepStart, Reason: "ended start"},
		{ItemID: multiWaiter, DependsOn: targetOpen, Until: EventStarted, Blocks: StepBoard, Reason: "open board"},
	} {
		loadTestAddDependency(t, f, dep)
	}
	data, _ := json.Marshal(DependencyData{Step: StepStart, CausedByItem: targetOpen})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unmetChanged), Kind: ChangeDependencyUnmet,
		At: base.Add(5 * time.Minute), Data: string(data),
	})

	ids := []ItemID{
		workItem, prevCreated, startedThenDispatch, approved, unmetChanged, met, neverMet,
		waitingOnWork, waitingOnDeleted, multiWaiter,
	}
	many, err := f.svc.BlockedMany(f.db, ids)
	if err != nil {
		t.Fatalf("BlockedMany: %v", err)
	}
	if len(many) != len(ids) {
		t.Fatalf("BlockedMany returned %d entries, want %d", len(many), len(ids))
	}
	for _, id := range ids {
		one, err := f.svc.Blocked(f.db, id)
		if err != nil {
			t.Fatalf("Blocked(%d): %v", id, err)
		}
		if !reflect.DeepEqual(many[id], one) {
			t.Errorf("BlockedMany[%d] = %+v, Blocked = %+v", id, many[id], one)
		}
	}
	if many[prevCreated] == nil || !many[prevCreated].Since.Equal(base) {
		t.Errorf("prevCreated blocking = %+v, want since %v", many[prevCreated], base)
	}
	if many[startedThenDispatch] == nil || !many[startedThenDispatch].Since.Equal(base.Add(2*time.Minute)) {
		t.Errorf("startedThenDispatch blocking = %+v, want since %v", many[startedThenDispatch], base.Add(2*time.Minute))
	}
	if many[approved] == nil || many[approved].Step != StepBoard || !many[approved].Since.Equal(base.Add(2*time.Minute)) {
		t.Errorf("approved blocking = %+v, want board since %v", many[approved], base.Add(2*time.Minute))
	}
	if many[unmetChanged] == nil || !many[unmetChanged].Since.Equal(base.Add(5*time.Minute)) {
		t.Errorf("unmetChanged blocking = %+v, want since %v", many[unmetChanged], base.Add(5*time.Minute))
	}
	if many[met] != nil {
		t.Errorf("met blocking = %+v, want nil", many[met])
	}
	if many[neverMet] == nil || len(many[neverMet].Dependencies) != 1 || !many[neverMet].Dependencies[0].NeverMet {
		t.Errorf("neverMet blocking = %+v, want dependency never met", many[neverMet])
	}
	if got := many[waitingOnWork]; got == nil || len(got.Dependencies) != 1 || !got.Dependencies[0].NeverMet {
		t.Errorf("waitingOnWork blocking = %+v, want one never-met dependency on ended work item unit", got)
	}
	if got := many[waitingOnDeleted]; got == nil || len(got.Dependencies) != 1 ||
		got.Dependencies[0].Met || got.Dependencies[0].NeverMet {
		t.Errorf("waitingOnDeleted blocking = %+v, want one unmet dependency ignoring deleted event", got)
	}
	wantMulti := []Dependency{
		{On: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "open start"},
		{On: targetOpen, Until: EventApproved, Blocks: StepStart, Reason: "open approved"},
		{On: targetEnded, Until: EventStarted, Blocks: StepStart, Reason: "ended start", NeverMet: true},
	}
	if got := many[multiWaiter]; got == nil || got.Step != StepStart || !got.Since.Equal(base) ||
		!reflect.DeepEqual(got.Dependencies, wantMulti) {
		t.Errorf("multiWaiter blocking = %+v, want step %q since %v with dependencies %+v",
			got, StepStart, base, wantMulti)
	}
}

// TestLoadBatchReadsStayReadOnly checks GetMany and BlockedMany join the caller's
// transaction without writing.
func TestLoadBatchReadsStayReadOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	waiter := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waiter"})
	target := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Target"})
	loadTestAddEvent(t, f, eventRow{ItemID: waiter, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: target, Position: 1, At: base, Event: EventCreated})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: waiter, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "wait",
	})
	ids := []ItemID{waiter, target, waiter}

	before := dbtest.Dump(t, f.db)
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		items, err := f.svc.GetMany(tx, ids)
		if err != nil {
			return err
		}
		if len(items) != 2 || items[waiter].ID != waiter || items[target].ID != target {
			t.Errorf("GetMany in read-only tx = %#v, want waiter and target", items)
		}
		blocked, err := f.svc.BlockedMany(tx, ids)
		if err != nil {
			return err
		}
		if len(blocked) != 2 || blocked[waiter] == nil || blocked[target] != nil {
			t.Errorf("BlockedMany in read-only tx = %#v, want waiter blocked and target nil", blocked)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read-only transaction: %v", err)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Fatalf("batch reads changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}

	f.fault.Arm(1)
	defer f.fault.Arm(0)
	if _, err = f.svc.GetMany(f.db, ids); err != nil {
		t.Fatalf("GetMany with write fault armed: %v", err)
	}
	if _, err = f.svc.BlockedMany(f.db, ids); err != nil {
		t.Fatalf("BlockedMany with write fault armed: %v", err)
	}
	if f.fault.Fired() {
		t.Fatal("batch reads executed a write statement")
	}
	f.fault.Arm(0)

	tx := f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	defer func() { _ = tx.Rollback().Error }()
	pending := itemRow{ProjectID: project, Kind: KindUnit, Title: "Uncommitted"}
	if err = tx.Create(&pending).Error; err != nil {
		t.Fatalf("creating uncommitted item: %v", err)
	}
	items, err := f.svc.GetMany(tx, []ItemID{pending.ID})
	if err != nil {
		t.Fatalf("GetMany in caller transaction: %v", err)
	}
	if _, ok := items[pending.ID]; !ok {
		t.Errorf("GetMany in caller transaction = %#v, want uncommitted item %d", items, pending.ID)
	}
	blocked, err := f.svc.BlockedMany(tx, []ItemID{pending.ID})
	if err != nil {
		t.Fatalf("BlockedMany in caller transaction: %v", err)
	}
	if _, ok := blocked[pending.ID]; !ok {
		t.Errorf("BlockedMany in caller transaction = %#v, want key for uncommitted item %d", blocked, pending.ID)
	}
}

// TestLoadItemsOrderAndDerivation checks loadItems preserves order, fills
// derived fields, skips deleted events, and gives work items their unit's
// owner and assignee.
func TestLoadItemsOrderAndDerivation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	owner := f.sessions.add("architect", project)
	owner2 := f.sessions.add("architect-2", project)
	engineer := f.sessions.add("engineer-1", project)
	engineer2 := f.sessions.add("engineer-2", project)
	base := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindTask, Title: "Task", Owner: loadTestSessionPtr(owner),
	})
	unit := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit",
		Owner: loadTestSessionPtr(owner),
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
		ItemID: unit, Position: 3, At: base.Add(2 * time.Minute), Event: EventStarted, Branch: "feature/old",
	})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 4, At: base.Add(3 * time.Minute), Event: EventStarted, Branch: "feature/new",
	})
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 5, At: base.Add(4 * time.Minute), Event: EventApproved, Branch: "feature/deleted",
		DeletedAt: loadTestTimePtr(base.Add(5 * time.Minute)),
	})
	loadTestAddEvent(t, f, eventRow{ItemID: work, Position: 1, At: base, Event: EventCreated})

	items, err := f.svc.loadItems(f.db, work, task, unit, work)
	if err != nil {
		t.Fatalf("loadItems: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("loadItems returned %d items, want 4", len(items))
	}
	if items[0].ID != work || items[1].ID != task || items[2].ID != unit || items[3].ID != work {
		t.Fatalf("loadItems order = %v", []ItemID{items[0].ID, items[1].ID, items[2].ID, items[3].ID})
	}

	w := items[0]
	if w.Kind != KindWorkItem || w.Parent != unit || w.Title != "Work item" || w.Issue != 0 ||
		w.Owner != owner || w.Assignee != engineer || w.Status != EventCreated ||
		!w.StatusAt.Equal(base) || w.Ended || !w.Dispatched || w.Branch != "" {
		t.Errorf("work item = %+v", w)
	}

	tk := items[1]
	if tk.Kind != KindTask || tk.Parent != 0 || tk.Owner != owner || tk.Assignee != 0 ||
		tk.Status != EventCreated || tk.Ended || tk.Dispatched || tk.Branch != "" {
		t.Errorf("task = %+v", tk)
	}

	u := items[2]
	if u.Kind != KindUnit || u.Parent != task || u.Owner != owner || u.Assignee != engineer ||
		u.Branch != "feature/new" || u.Status != EventStarted || !u.StatusAt.Equal(base.Add(3*time.Minute)) ||
		!u.StepStartedAt.Equal(base.Add(3*time.Minute)) || u.Ended || !u.Dispatched {
		t.Errorf("unit = %+v", u)
	}

	if err = f.db.Model(&itemRow{}).Where("id = ?", unit).Update("owner", owner2).Error; err != nil {
		t.Fatalf("updating unit owner: %v", err)
	}
	loadTestAddEvent(t, f, eventRow{
		ItemID: unit, Position: 6, At: base.Add(6 * time.Minute), Event: EventDispatched,
		Assignee: loadTestSessionPtr(engineer2),
	})
	got, err := f.svc.Get(f.db, work)
	if err != nil {
		t.Fatalf("Get(work): %v", err)
	}
	if got.Owner != owner2 || got.Assignee != engineer2 {
		t.Errorf("work item after unit change: owner = %d, assignee = %d, want %d, %d",
			got.Owner, got.Assignee, owner2, engineer2)
	}

	_, err = f.svc.loadItems(f.db, work, 99999)
	loadTestCheckCode(t, err, apperr.NotFound)
	_, err = f.svc.loadBook(f.db, work, 99999)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestLoadBookClosureAndDerive checks loadBook loads the closure derive needs
// and excludes farther dependency targets.
func TestLoadBookClosureAndDerive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)

	task := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "Task"})
	unit1 := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit 1",
	})
	unit2 := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindUnit, Parent: loadTestItemIDPtr(task), Title: "Unit 2",
	})
	unit3 := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Unit 3"})
	unit4 := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Unit 4"})
	work1 := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit1), Title: "Work item 1",
	})
	work2 := loadTestAddItem(t, f, itemRow{
		ProjectID: project, Kind: KindWorkItem, Parent: loadTestItemIDPtr(unit2), Title: "Work item 2",
	})

	for _, row := range []eventRow{
		{ItemID: task, Position: 1, At: base, Event: EventCreated},
		{ItemID: unit1, Position: 1, At: base, Event: EventCreated},
		{ItemID: unit2, Position: 1, At: base, Event: EventCreated},
		{ItemID: unit3, Position: 1, At: base, Event: EventCreated},
		{ItemID: unit4, Position: 1, At: base, Event: EventCreated},
		{ItemID: work1, Position: 1, At: base, Event: EventCreated},
		{ItemID: work2, Position: 1, At: base, Event: EventCreated},
	} {
		loadTestAddEvent(t, f, row)
	}
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: work1, DependsOn: work2, Until: EventApproved, Blocks: StepStart, Reason: "wait for work item 2",
	})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: unit2, DependsOn: unit3, Until: EventStarted, Blocks: StepStart, Reason: "wait for unit 3",
	})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: unit3, DependsOn: unit4, Until: EventStarted, Blocks: StepStart, Reason: "wait for unit 4",
	})

	b, err := f.svc.loadBook(f.db, task, unit1, work1)
	if err != nil {
		t.Fatalf("loadBook: %v", err)
	}
	for _, id := range []ItemID{task, unit1, unit2, work1, work2} {
		if _, ok := b.Items[id]; !ok {
			t.Errorf("book is missing item %d", id)
		}
	}
	if _, ok := b.Items[unit3]; ok {
		t.Errorf("book includes farther dependency target %d", unit3)
	}
	if len(b.Deps) != 1 || b.Deps[0].Waiter != work1 || b.Deps[0].On != work2 {
		t.Errorf("book deps = %+v, want only work1 -> work2", b.Deps)
	}
	if len(b.Items[task].Events) != 1 || len(b.Items[work2].Events) != 1 || len(b.Items[unit2].Events) != 1 {
		t.Errorf("book is missing events: task=%d work2=%d unit2=%d",
			len(b.Items[task].Events), len(b.Items[work2].Events), len(b.Items[unit2].Events))
	}
	for _, id := range []ItemID{task, unit1, work1} {
		got := derive(b, id)
		want := modelDerive(b, id)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("derive(%d) = %+v, modelDerive = %+v", id, got, want)
		}
	}
	w := derive(b, work1)
	if len(w.Deps) != 1 || w.Deps[0].On != work2 || w.Deps[0].Met || w.Blocked == nil ||
		w.Blocked.Step != StepStart || !w.Blocked.Since.Equal(base) {
		t.Errorf("derive(work1) = %+v", w)
	}

	b2, err := f.svc.loadBook(f.db, unit2)
	if err != nil {
		t.Fatalf("loadBook(unit2): %v", err)
	}
	if _, ok := b2.Items[unit3]; !ok {
		t.Errorf("loadBook(unit2) is missing dependency target %d", unit3)
	}
	if _, ok := b2.Items[unit4]; ok {
		t.Errorf("loadBook(unit2) includes farther dependency target %d", unit4)
	}
}

// TestLoadBookUnmetSince checks loadBook takes each step's latest
// dependency-unmet change by sequence, not by time.
func TestLoadBookUnmetSince(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)

	unit := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waiting unit"})
	other := loadTestAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "Waited unit"})
	loadTestAddEvent(t, f, eventRow{ItemID: unit, Position: 1, At: base, Event: EventCreated})
	loadTestAddEvent(t, f, eventRow{ItemID: other, Position: 1, At: base, Event: EventCreated})
	loadTestAddDependency(t, f, dependencyRow{
		ItemID: unit, DependsOn: other, Until: EventSubmitted, Blocks: StepStart, Reason: "wait for submission",
	})

	startData, _ := json.Marshal(DependencyData{Step: StepStart, CausedByItem: other})
	boardData, _ := json.Marshal(DependencyData{Step: StepBoard, CausedByItem: other})
	metData, _ := json.Marshal(DependencyData{Step: StepStart, CausedByItem: other})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyUnmet,
		At: base.Add(10 * time.Minute), Data: string(startData),
	})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyUnmet,
		At: base.Add(5 * time.Minute), Data: string(startData),
	})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyMet,
		At: base.Add(20 * time.Minute), Data: string(metData),
	})
	loadTestAddChange(t, f, changeRow{
		ProjectID: project, ItemID: loadTestItemIDPtr(unit), Kind: ChangeDependencyUnmet,
		At: base.Add(6 * time.Minute), Data: string(boardData),
	})

	b, err := f.svc.loadBook(f.db, unit)
	if err != nil {
		t.Fatalf("loadBook: %v", err)
	}
	unmet := b.Items[unit].UnmetSince
	if len(unmet) != 2 {
		t.Fatalf("UnmetSince = %v, want two steps", unmet)
	}
	if got := unmet[StepStart]; !got.Equal(base.Add(5 * time.Minute)) {
		t.Errorf("UnmetSince[start] = %v, want %v", got, base.Add(5*time.Minute))
	}
	if got := unmet[StepBoard]; !got.Equal(base.Add(6 * time.Minute)) {
		t.Errorf("UnmetSince[board] = %v, want %v", got, base.Add(6*time.Minute))
	}
	if b.Items[other].UnmetSince != nil {
		t.Errorf("UnmetSince for item without changes = %v, want nil", b.Items[other].UnmetSince)
	}

	d := derive(b, unit)
	if d.Blocked == nil || !d.Blocked.Since.Equal(base.Add(5*time.Minute)) {
		t.Errorf("Blocked = %+v, want Since %v", d.Blocked, base.Add(5*time.Minute))
	}
}

var loadTestQueryCounters struct {
	sync.Mutex
	byDB map[*gorm.DB]*atomic.Int64
}

func loadTestQueryCounter(t *testing.T, db *gorm.DB) *atomic.Int64 {
	t.Helper()
	loadTestQueryCounters.Lock()
	defer loadTestQueryCounters.Unlock()
	if counter := loadTestQueryCounters.byDB[db]; counter != nil {
		return counter
	}
	counter := &atomic.Int64{}
	inc := func(*gorm.DB) { counter.Add(1) }
	const name = "ledger-test-count-queries"
	if err := db.Callback().Query().After("gorm:query").Register(name, inc); err != nil {
		t.Fatalf("registering query counter: %v", err)
	}
	if err := db.Callback().Row().After("gorm:row").Register(name, inc); err != nil {
		t.Fatalf("registering row counter: %v", err)
	}
	if loadTestQueryCounters.byDB == nil {
		loadTestQueryCounters.byDB = make(map[*gorm.DB]*atomic.Int64)
	}
	loadTestQueryCounters.byDB[db] = counter
	return counter
}

func loadTestCountQueries(t *testing.T, db *gorm.DB, fn func()) int {
	t.Helper()
	counter := loadTestQueryCounter(t, db)
	before := counter.Load()
	fn()
	return int(counter.Load() - before)
}

// TestLoadQueryCountIndependentOfItemCount checks loading 50 items and loading
// enough items to fill one ID chunk issues the same number of queries.
func TestLoadQueryCountIndependentOfItemCount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	fifty := loadTestSeedItems(t, f, project, "load-fifty", 50)
	// The query count is independent of the item count only within one ID chunk,
	// and each seeded item brings its dependency target into the loaded IDs.
	full := loadTestSeedItems(t, f, project, "load-full-chunk", sqlIDChunkSize/2)

	measure := func(name string, fn func() error) int {
		var err error
		count := loadTestCountQueries(t, f.db, func() { err = fn() })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return count
	}

	rawCount := measure("raw rows", func() error {
		rows, err := f.db.Raw("SELECT 1").Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
		}
		return rows.Err()
	})
	if rawCount != 1 {
		t.Errorf("Raw(...).Rows() query count = %d, want 1", rawCount)
	}

	items50 := measure("loadItems 50", func() error {
		_, err := f.svc.loadItems(f.db, fifty...)
		return err
	})
	itemsFull := measure("loadItems full chunk", func() error {
		_, err := f.svc.loadItems(f.db, full...)
		return err
	})
	if items50 != itemsFull {
		t.Errorf("loadItems queries: 50 items = %d, %d items = %d", items50, len(full), itemsFull)
	}
	if items50 == 0 {
		t.Error("loadItems issued no queries")
	}

	getMany50 := measure("GetMany 50", func() error {
		_, err := f.svc.GetMany(f.db, fifty)
		return err
	})
	getManyFull := measure("GetMany full chunk", func() error {
		_, err := f.svc.GetMany(f.db, full)
		return err
	})
	if getMany50 != getManyFull {
		t.Errorf("GetMany queries: 50 items = %d, %d items = %d", getMany50, len(full), getManyFull)
	}
	if getMany50 == 0 {
		t.Error("GetMany issued no queries")
	}

	blockedMany50 := measure("BlockedMany 50", func() error {
		_, err := f.svc.BlockedMany(f.db, fifty)
		return err
	})
	blockedManyFull := measure("BlockedMany full chunk", func() error {
		_, err := f.svc.BlockedMany(f.db, full)
		return err
	})
	if blockedMany50 != blockedManyFull {
		t.Errorf("BlockedMany queries: 50 items = %d, %d items = %d", blockedMany50, len(full), blockedManyFull)
	}
	if blockedMany50 == 0 {
		t.Error("BlockedMany issued no queries")
	}

	book50 := measure("loadBook 50", func() error {
		_, err := f.svc.loadBook(f.db, fifty...)
		return err
	})
	bookFull := measure("loadBook full chunk", func() error {
		_, err := f.svc.loadBook(f.db, full...)
		return err
	})
	if book50 != bookFull {
		t.Errorf("loadBook queries: 50 items = %d, %d items = %d", book50, len(full), bookFull)
	}

	itemsForWire, err := f.svc.loadItems(f.db, fifty...)
	if err != nil {
		t.Fatalf("loadItems 50: %v", err)
	}
	itemsForWireFull, err := f.svc.loadItems(f.db, full...)
	if err != nil {
		t.Fatalf("loadItems full chunk: %v", err)
	}
	wire50 := measure("wireListItems 50", func() error {
		_, err := f.svc.wireListItems(f.db, itemsForWire)
		return err
	})
	wireFull := measure("wireListItems full chunk", func() error {
		_, err := f.svc.wireListItems(f.db, itemsForWireFull)
		return err
	})
	if wire50 != wireFull {
		t.Errorf("wireListItems queries: 50 items = %d, %d items = %d", wire50, len(full), wireFull)
	}
}
