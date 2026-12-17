package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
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

func createString(value string) *string { return &value }

func createInt(value int) *int { return &value }

func createDeps(values ...ledgerDependencyInput) *[]ledgerDependencyInput {
	if values == nil {
		values = []ledgerDependencyInput{}
	}
	return &values
}

type createWireItem struct {
	ID        ItemID         `json:"id"`
	Kind      Kind           `json:"kind"`
	Title     string         `json:"title"`
	Issue     *string        `json:"issue"`
	Status    string         `json:"status"`
	Parent    *ItemID        `json:"parent"`
	Owner     *string        `json:"owner"`
	Assignee  *string        `json:"assignee"`
	Branch    *string        `json:"branch"`
	StatusAt  time.Time      `json:"status_at"`
	Blocked   *ledgerBlocked `json:"blocked"`
	Duplicate bool           `json:"duplicate"`
}

type createWireOutput struct {
	Items []createWireItem `json:"items"`
}

type createEnv struct {
	t         *testing.T
	f         *fixture
	project   external.ProjectID
	other     external.ProjectID
	architect session.SessionID
	otherArch session.SessionID
}

func newCreateEnv(t *testing.T) *createEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	other := f.external.addProject("other/lib")
	architect := f.sessions.add("architect", project)
	otherArch := f.sessions.add("other-arch", other)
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
	return &createEnv{
		t:         t,
		f:         f,
		project:   project,
		other:     other,
		architect: architect,
		otherArch: otherArch,
	}
}

func (e *createEnv) call(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "ledger.create", args)
}

func (e *createEnv) ok(as string, args any) (createWireOutput, toolResult) {
	e.t.Helper()
	res := e.call(as, args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.create status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out createWireOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.create response %s: %v", res.Body, err)
	}
	return out, res
}

func (e *createEnv) fail(as string, args any, want apperr.Code) string {
	e.t.Helper()
	res := e.call(as, args)
	if res.Status == http.StatusOK {
		e.t.Fatalf("ledger.create succeeded, want code %q; body = %s", want, res.Body)
	}
	if res.Code != want {
		e.t.Fatalf("ledger.create status = %d, code = %q, body = %s, want code %q",
			res.Status, res.Code, res.Body, want)
	}
	var problem struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		e.t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	return problem.Detail
}

func (e *createEnv) changes() []Change {
	e.t.Helper()
	var out []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, 0, 0)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading changes: %v", err)
	}
	return out
}

func (e *createEnv) lastSeq() int64 {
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

func (e *createEnv) item(id ItemID) Item {
	e.t.Helper()
	var item Item
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		item, err = e.f.svc.Get(tx, id)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading item %d: %v", id, err)
	}
	return item
}

func createSeedItem(t *testing.T, f *fixture, row itemRow) ItemID {
	t.Helper()
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		event := eventRow{ItemID: row.ID, Position: 1, At: f.clock.Now(), Event: EventCreated}
		return tx.Create(&event).Error
	})
	if err != nil {
		t.Fatalf("seeding item %q: %v", row.Title, err)
	}
	return row.ID
}

func createItemRows(t *testing.T, f *fixture) []itemRow {
	t.Helper()
	var rows []itemRow
	if err := f.db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading item rows: %v", err)
	}
	return rows
}

func createEventsOf(t *testing.T, f *fixture, id ItemID) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := f.db.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading events of %d: %v", id, err)
	}
	return rows
}

func createDependenciesOf(t *testing.T, f *fixture, id ItemID) []dependencyRow {
	t.Helper()
	var rows []dependencyRow
	if err := f.db.Where("item_id = ?", id).Order("depends_on, until, blocks").Find(&rows).Error; err != nil {
		t.Fatalf("loading dependencies of %d: %v", id, err)
	}
	return rows
}

func createCheckWire(t *testing.T, got createWireItem, want createWireItem) {
	t.Helper()
	if got.ID != want.ID || got.Kind != want.Kind || got.Title != want.Title ||
		got.Status != want.Status || got.Duplicate != want.Duplicate {
		t.Errorf("wire item = %+v, want %+v", got, want)
	}
	checkPtr := func(name string, got, want *string) {
		t.Helper()
		if (got == nil) != (want == nil) {
			t.Errorf("%s = %v, want %v", name, got, want)
			return
		}
		if got != nil && *got != *want {
			t.Errorf("%s = %q, want %q", name, *got, *want)
		}
	}
	checkPtr("issue", got.Issue, want.Issue)
	checkPtr("owner", got.Owner, want.Owner)
	checkPtr("assignee", got.Assignee, want.Assignee)
	checkPtr("branch", got.Branch, want.Branch)
	if (got.Parent == nil) != (want.Parent == nil) {
		t.Errorf("parent = %v, want %v", got.Parent, want.Parent)
	} else if got.Parent != nil && *got.Parent != *want.Parent {
		t.Errorf("parent = %d, want %d", *got.Parent, *want.Parent)
	}
	if (got.Blocked == nil) != (want.Blocked == nil) {
		t.Errorf("blocked = %+v, want %+v", got.Blocked, want.Blocked)
	}
}

// TestCreateKindsFieldsAndOwner checks creating each kind with its fields, owner, created events, and wire output.
func TestCreateKindsFieldsAndOwner(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	input := ledgerCreateInput{
		Items: []ledgerCreateItemInput{
			{Kind: "task", Title: "Task 1", Issue: createInt(10)},
			{
				Kind:   "unit",
				Title:  "Unit 1",
				Parent: createString("#10"),
				Issue:  createInt(11),
				DependsOn: createDeps(ledgerDependencyInput{
					On: "#12", Until: "completed", Blocks: "board", Reason: "wait for task completion",
				}),
			},
			{Kind: "work-item", Title: "Work item 1", Parent: createString("#11")},
			{Kind: "task", Title: "Waited task", Issue: createInt(12)},
		},
	}
	out, _ := e.ok("architect", input)
	if len(out.Items) != 4 {
		t.Fatalf("returned %d items, want 4", len(out.Items))
	}
	taskID, unitID, workID, waitedTaskID := out.Items[0].ID, out.Items[1].ID, out.Items[2].ID, out.Items[3].ID
	if taskID == 0 || unitID == 0 || workID == 0 || waitedTaskID == 0 {
		t.Fatalf("zero item ID in response: %+v", out.Items)
	}
	at := e.f.clock.Now()
	owner := "architect"
	issueTask := "example/app#10"
	issueUnit := "example/app#11"
	createCheckWire(t, out.Items[0], createWireItem{
		ID: taskID, Kind: KindTask, Title: "Task 1", Issue: &issueTask, Status: "Created",
		Owner: &owner, StatusAt: at,
	})
	createCheckWire(t, out.Items[1], createWireItem{
		ID: unitID, Kind: KindUnit, Title: "Unit 1", Issue: &issueUnit, Status: "Created",
		Parent: &taskID, Owner: &owner, StatusAt: at,
	})
	createCheckWire(t, out.Items[2], createWireItem{
		ID: workID, Kind: KindWorkItem, Title: "Work item 1", Status: "Created",
		Parent: &unitID, Owner: &owner, StatusAt: at,
	})
	for _, item := range out.Items {
		if !item.StatusAt.Equal(at) {
			t.Errorf("item %d status_at = %v, want %v", item.ID, item.StatusAt, at)
		}
	}

	task := e.item(taskID)
	unit := e.item(unitID)
	work := e.item(workID)
	if task.Kind != KindTask || task.Title != "Task 1" || task.Parent != 0 || task.Issue != 10 || task.Owner != e.architect {
		t.Errorf("task item = %+v", task)
	}
	if unit.Kind != KindUnit || unit.Title != "Unit 1" || unit.Parent != taskID || unit.Issue != 11 || unit.Owner != e.architect {
		t.Errorf("unit item = %+v", unit)
	}
	if work.Kind != KindWorkItem || work.Title != "Work item 1" || work.Parent != unitID || work.Issue != 0 || work.Owner != e.architect {
		t.Errorf("work item = %+v", work)
	}

	for _, id := range []ItemID{taskID, unitID, workID, waitedTaskID} {
		events := createEventsOf(t, e.f, id)
		if len(events) != 1 || events[0].Event != EventCreated || events[0].Position != 1 ||
			!events[0].At.Equal(at) || events[0].By == nil || *events[0].By != e.architect {
			t.Errorf("events of item %d = %+v", id, events)
		}
	}
	deps := createDependenciesOf(t, e.f, unitID)
	if len(deps) != 1 || deps[0].DependsOn != waitedTaskID || deps[0].Until != EventCompleted ||
		deps[0].Blocks != StepBoard || deps[0].Reason != "wait for task completion" {
		t.Errorf("dependencies of unit = %+v", deps)
	}

	changes := e.changes()
	if len(changes) != 4 {
		t.Fatalf("changes = %d, want 4: %+v", len(changes), changes)
	}
	for i, change := range changes {
		if change.Kind != ChangeEvent || change.Item == 0 || change.By != e.architect ||
			!change.At.Equal(at) || change.Project != e.project || change.Ref == 0 {
			t.Errorf("change %d = %+v", i, change)
		}
		var data EventData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding change %d data: %v", i, err)
		}
		if data.Event != EventCreated || data.Backfilled {
			t.Errorf("change %d data = %+v", i, data)
		}
	}
	if changes[0].Item != taskID || changes[1].Item != unitID || changes[2].Item != workID ||
		changes[3].Item != waitedTaskID {
		t.Errorf("change items = %d, %d, %d, %d, want %d, %d, %d, %d",
			changes[0].Item, changes[1].Item, changes[2].Item, changes[3].Item,
			taskID, unitID, workID, waitedTaskID)
	}

	engineer := e.f.sessions.add("engineer-1", e.project)
	e.f.event(t, "architect", newEvent{Item: unitID, Event: EventDispatched, Assignee: engineer})
	work = e.item(workID)
	if work.Owner != e.architect || work.Assignee != engineer {
		t.Errorf("work item after dispatch = owner %d, assignee %d; want %d, %d",
			work.Owner, work.Assignee, e.architect, engineer)
	}
}

// TestCreateReversedOrderAndReferences checks parents and dependencies written as references to later batch items.
func TestCreateReversedOrderAndReferences(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	input := ledgerCreateInput{
		Items: []ledgerCreateItemInput{
			{Kind: "work-item", Title: "Work item", Parent: createString("#11")},
			{
				Kind:   "unit",
				Title:  "Unit",
				Parent: createString("#10"),
				Issue:  createInt(11),
				DependsOn: createDeps(ledgerDependencyInput{
					On: "#12", Until: "completed", Blocks: "start", Reason: "wait for task",
				}),
			},
			{Kind: "task", Title: "Task", Issue: createInt(10)},
			{Kind: "task", Title: "Another task", Issue: createInt(12)},
		},
	}
	out, _ := e.ok("architect", input)
	if len(out.Items) != 4 {
		t.Fatalf("returned %d items, want 4", len(out.Items))
	}
	workID, unitID, taskID := out.Items[0].ID, out.Items[1].ID, out.Items[2].ID
	otherTaskID := out.Items[3].ID
	if out.Items[0].Parent == nil || *out.Items[0].Parent != unitID {
		t.Errorf("work item parent = %v, want %d", out.Items[0].Parent, unitID)
	}
	if out.Items[1].Parent == nil || *out.Items[1].Parent != taskID {
		t.Errorf("unit parent = %v, want %d", out.Items[1].Parent, taskID)
	}
	if out.Items[2].Parent != nil {
		t.Errorf("task parent = %v, want nil", out.Items[2].Parent)
	}
	rows := createItemRows(t, e.f)
	if len(rows) != 4 || rows[0].ID != workID || rows[1].ID != unitID ||
		rows[2].ID != taskID || rows[3].ID != otherTaskID {
		t.Fatalf("item rows = %+v", rows)
	}
	if rows[0].Parent == nil || *rows[0].Parent != unitID {
		t.Errorf("stored work item parent = %v, want %d", rows[0].Parent, unitID)
	}
	if rows[1].Parent == nil || *rows[1].Parent != taskID {
		t.Errorf("stored unit parent = %v, want %d", rows[1].Parent, taskID)
	}
	deps := createDependenciesOf(t, e.f, unitID)
	if len(deps) != 1 || deps[0].DependsOn != otherTaskID || deps[0].Until != EventCompleted ||
		deps[0].Blocks != StepStart || deps[0].Reason != "wait for task" {
		t.Errorf("dependencies = %+v", deps)
	}
}

// TestCreateDuplicatesAndIssueTaken checks duplicate returns, issue-taken errors, ended items, and duplicate dependencies.
func TestCreateDuplicatesAndIssueTaken(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	taskInput := ledgerCreateItemInput{Kind: "task", Title: "Task", Issue: createInt(40)}
	unitAInput := ledgerCreateItemInput{Kind: "unit", Title: "Unit A", Issue: createInt(41)}
	unitBInput := ledgerCreateItemInput{Kind: "unit", Title: "Unit B", Issue: createInt(42)}
	unitCInput := ledgerCreateItemInput{Kind: "unit", Title: "Unit C", Parent: createString("#40")}
	first := ledgerCreateInput{Items: []ledgerCreateItemInput{taskInput, unitAInput, unitBInput, unitCInput}}
	out1, _ := e.ok("architect", first)
	if len(out1.Items) != 4 || out1.Items[0].Duplicate || out1.Items[1].Duplicate ||
		out1.Items[2].Duplicate || out1.Items[3].Duplicate {
		t.Fatalf("first create = %+v", out1.Items)
	}
	taskID := out1.Items[0].ID
	unitAID := out1.Items[1].ID
	unitBID := out1.Items[2].ID
	unitCID := out1.Items[3].ID
	seqAfterFirst := e.lastSeq()
	changesAfterFirst := len(e.changes())

	resubmitCh := e.f.svc.Subscribe()
	out2, _ := e.ok("architect", first)
	if len(out2.Items) != 4 {
		t.Fatalf("resubmit returned %d items, want 4", len(out2.Items))
	}
	for i := range out2.Items {
		if !out2.Items[i].Duplicate {
			t.Errorf("resubmit item %d duplicate = false, want true", i)
		}
		if out2.Items[i].ID != out1.Items[i].ID {
			t.Errorf("resubmit item %d ID = %d, want %d", i, out2.Items[i].ID, out1.Items[i].ID)
		}
	}
	if got := e.lastSeq(); got != seqAfterFirst {
		t.Errorf("resubmit last sequence = %d, want %d", got, seqAfterFirst)
	}
	if got := len(e.changes()); got != changesAfterFirst {
		t.Errorf("resubmit changes = %d, want %d", got, changesAfterFirst)
	}
	select {
	case <-resubmitCh:
		t.Errorf("duplicate-only create woke subscribers")
	default:
	}

	partial := ledgerCreateInput{Items: []ledgerCreateItemInput{
		unitAInput,
		{Kind: "unit", Title: "Unit D", Issue: createInt(43)},
		{Kind: "unit", Title: "Unit E", Parent: createString("#40")},
	}}
	out3, _ := e.ok("architect", partial)
	if len(out3.Items) != 3 {
		t.Fatalf("partial create returned %d items, want 3", len(out3.Items))
	}
	if !out3.Items[0].Duplicate || out3.Items[0].ID != unitAID {
		t.Errorf("partial duplicate item = %+v, want duplicate of %d", out3.Items[0], unitAID)
	}
	if out3.Items[1].Duplicate || out3.Items[2].Duplicate {
		t.Errorf("partial new items = %+v, want duplicate false", out3.Items)
	}
	if got, want := len(createEventsOf(t, e.f, unitAID)), 1; got != want {
		t.Errorf("duplicate item events = %d, want %d", got, want)
	}
	if got, want := len(e.changes()), changesAfterFirst+2; got != want {
		t.Errorf("partial create changes = %d, want %d", got, want)
	}

	beforeDump := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Other title", Issue: createInt(41)},
	}}, apperr.IssueTaken)
	if !strings.Contains(detail, strconv.Itoa(int(unitAID))) || !strings.Contains(detail, "#41") {
		t.Errorf("issue-taken detail = %q, does not name item %d and issue #41", detail, unitAID)
	}
	if got := dbtest.Dump(t, e.f.db); got != beforeDump {
		t.Errorf("issue-taken changed the database")
	}

	e.f.event(t, "architect", newEvent{Item: unitBID, Event: EventCompleted})
	if !e.item(unitBID).Ended {
		t.Fatalf("unit B did not end")
	}
	beforeDump = dbtest.Dump(t, e.f.db)
	detail = e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{unitBInput}}, apperr.IssueTaken)
	if !strings.Contains(detail, strconv.Itoa(int(unitBID))) {
		t.Errorf("ended issue-taken detail = %q, does not name item %d", detail, unitBID)
	}
	if got := dbtest.Dump(t, e.f.db); got != beforeDump {
		t.Errorf("ended issue-taken changed the database")
	}

	beforeDump = dbtest.Dump(t, e.f.db)
	detail = e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Same issue A", Issue: createInt(60)},
		{Kind: "unit", Title: "Same issue B", Issue: createInt(60)},
	}}, apperr.IssueTaken)
	if !strings.Contains(detail, "#60") || !strings.Contains(detail, "item 1") || !strings.Contains(detail, "item 2") {
		t.Errorf("same-batch issue-taken detail = %q", detail)
	}
	if got := dbtest.Dump(t, e.f.db); got != beforeDump {
		t.Errorf("same-batch issue-taken changed the database")
	}

	outC, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{unitCInput}})
	if len(outC.Items) != 1 || !outC.Items[0].Duplicate || outC.Items[0].ID != unitCID {
		t.Errorf("no-issue duplicate = %+v, want duplicate of %d", outC.Items, unitCID)
	}
	e.f.event(t, "architect", newEvent{Item: unitCID, Event: EventCompleted})
	outC2, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Unit C", Parent: createString("#40")},
	}})
	if len(outC2.Items) != 1 || outC2.Items[0].Duplicate || outC2.Items[0].ID == unitCID {
		t.Errorf("ended no-issue match = %+v, want a new item different from %d", outC2.Items, unitCID)
	}

	beforeDump = dbtest.Dump(t, e.f.db)
	detail = e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Same without issue"},
		{Kind: "unit", Title: "Same without issue"},
	}}, apperr.InvalidArgument)
	if !strings.Contains(detail, "item 1") || !strings.Contains(detail, "item 2") || !strings.Contains(detail, "Unit") {
		t.Errorf("same-batch no-issue duplicate detail = %q", detail)
	}
	if got := dbtest.Dump(t, e.f.db); got != beforeDump {
		t.Errorf("same-batch no-issue duplicate changed the database")
	}

	seqBeforeDuplicateDep := e.lastSeq()
	outDup, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Unit A", Issue: createInt(41),
		DependsOn: createDeps(ledgerDependencyInput{
			On: strconv.Itoa(int(unitAID)), Until: "started", Blocks: "start", Reason: "self dependency",
		}),
	}}})
	if len(outDup.Items) != 1 || !outDup.Items[0].Duplicate || outDup.Items[0].ID != unitAID {
		t.Errorf("duplicate with dependency = %+v", outDup.Items)
	}
	if got := len(createDependenciesOf(t, e.f, unitAID)); got != 0 {
		t.Errorf("duplicate item recorded %d dependencies, want 0", got)
	}
	if got := e.lastSeq(); got != seqBeforeDuplicateDep {
		t.Errorf("duplicate with dependency changed sequence %d -> %d", seqBeforeDuplicateDep, got)
	}

	beforeDump = dbtest.Dump(t, e.f.db)
	detail = e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Unit A", Issue: createInt(41),
		DependsOn: createDeps(ledgerDependencyInput{
			On: strconv.Itoa(int(unitAID)), Until: "created", Blocks: "start", Reason: "bad until",
		}),
	}}}, apperr.InvalidArgument)
	if !strings.Contains(detail, "until") || !strings.Contains(detail, "depends_on[0]") {
		t.Errorf("duplicate bad until detail = %q", detail)
	}
	detail = e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Unit A", Issue: createInt(41),
		DependsOn: createDeps(ledgerDependencyInput{
			On: strconv.Itoa(int(unitAID)), Until: "started", Blocks: "start", Reason: "   ",
		}),
	}}}, apperr.InvalidArgument)
	if !strings.Contains(detail, "reason") {
		t.Errorf("duplicate bad reason detail = %q", detail)
	}
	if got := dbtest.Dump(t, e.f.db); got != beforeDump {
		t.Errorf("invalid duplicate dependency changed the database")
	}
	if taskID == 0 {
		t.Errorf("task ID is zero")
	}
}

// TestCreateCrossProjectIssuesAndTitles checks issue uniqueness and title matching stay within one project.
func TestCreateCrossProjectIssuesAndTitles(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	otherIssue := createSeedItem(t, e.f, itemRow{
		ProjectID: e.other, Kind: KindUnit, Title: "Same-name unit", Issue: createInt(9),
	})
	otherTitle := createSeedItem(t, e.f, itemRow{
		ProjectID: e.other, Kind: KindUnit, Title: "Same-name without issue",
	})

	outIssue, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Same-name unit", Issue: createInt(9),
	}}})
	if outIssue.Items[0].Duplicate || outIssue.Items[0].ID == otherIssue {
		t.Fatalf("same issue in another project = %+v, want a new item distinct from %d", outIssue.Items[0], otherIssue)
	}
	if got := e.item(outIssue.Items[0].ID); got.Project != e.project || got.Issue != 9 {
		t.Errorf("new item = %+v, want project %d issue 9", got, e.project)
	}
	if got := e.item(otherIssue); got.Title != "Same-name unit" || got.Issue != 9 {
		t.Errorf("other project item changed: %+v", got)
	}

	outTitle, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Same-name without issue",
	}}})
	if outTitle.Items[0].Duplicate || outTitle.Items[0].ID == otherTitle {
		t.Fatalf("same title in another project = %+v, want a new item distinct from %d", outTitle.Items[0], otherTitle)
	}
	if got := e.item(outTitle.Items[0].ID); got.Project != e.project {
		t.Errorf("new item = %+v, want project %d", got, e.project)
	}
}

// TestCreateNoIssueResendPrefersNoIssue checks a resent batch returns the item without an issue before one with an issue.
func TestCreateNoIssueResendPrefersNoIssue(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	input := ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Same-name X", Issue: createInt(41)},
		{Kind: "unit", Title: "Same-name X"},
	}}
	first, _ := e.ok("architect", input)
	if len(first.Items) != 2 || first.Items[0].Duplicate || first.Items[1].Duplicate {
		t.Fatalf("first create = %+v, want two new items", first.Items)
	}
	if first.Items[0].ID == first.Items[1].ID {
		t.Fatalf("first create returned the same item twice: %+v", first.Items)
	}
	seq := e.lastSeq()
	changeCount := len(e.changes())

	second, _ := e.ok("architect", input)
	if len(second.Items) != 2 {
		t.Fatalf("resend returned %d items, want 2", len(second.Items))
	}
	for i := range second.Items {
		if !second.Items[i].Duplicate || second.Items[i].ID != first.Items[i].ID {
			t.Errorf("resend item %d = %+v, want duplicate of %d", i, second.Items[i], first.Items[i].ID)
		}
	}
	if got := e.lastSeq(); got != seq {
		t.Errorf("resend last sequence = %d, want %d", got, seq)
	}
	if got := len(e.changes()); got != changeCount {
		t.Errorf("resend changes = %d, want %d", got, changeCount)
	}

	withIssue, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Only issue", Issue: createInt(42),
	}}})
	seq = e.lastSeq()
	onlyIssueMatch, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Only issue",
	}}})
	if !onlyIssueMatch.Items[0].Duplicate || onlyIssueMatch.Items[0].ID != withIssue.Items[0].ID {
		t.Errorf("issue-only match = %+v, want duplicate of %d", onlyIssueMatch.Items[0], withIssue.Items[0].ID)
	}
	if got := e.lastSeq(); got != seq {
		t.Errorf("issue-only match last sequence = %d, want %d", got, seq)
	}
}

// TestCreateValidation checks invalid arguments, field and dependency rules, and that failed calls leave no rows.
func TestCreateValidation(t *testing.T) {
	t.Parallel()
	type validationCase struct {
		name    string
		as      string
		project *string
		items   []ledgerCreateItemInput
		setup   func(*createEnv)
		want    apperr.Code
		detail  []string
	}
	unitBatch := func(dep ledgerDependencyInput) []ledgerCreateItemInput {
		return []ledgerCreateItemInput{
			{Kind: "unit", Title: "Waited unit", Issue: createInt(1)},
			{Kind: "unit", Title: "Waiting unit", DependsOn: createDeps(dep)},
		}
	}
	workWaitBatch := func(dep ledgerDependencyInput) []ledgerCreateItemInput {
		return []ledgerCreateItemInput{
			{Kind: "unit", Title: "Owning unit", Issue: createInt(1)},
			{Kind: "work-item", Title: "Work item", Parent: createString("#1"), DependsOn: createDeps(dep)},
		}
	}
	taskWaitBatch := func(dep ledgerDependencyInput) []ledgerCreateItemInput {
		return []ledgerCreateItemInput{
			{Kind: "task", Title: "Waited task", Issue: createInt(1)},
			{Kind: "unit", Title: "Waiting unit", Parent: createString("#1"), DependsOn: createDeps(dep)},
		}
	}
	cases := []validationCase{
		{name: "no items", want: apperr.InvalidArgument, detail: []string{"items"}},
		{name: "empty items", items: []ledgerCreateItemInput{}, want: apperr.InvalidArgument, detail: []string{"items"}},
		{name: "missing kind", items: []ledgerCreateItemInput{{Title: "x"}}, want: apperr.InvalidArgument, detail: []string{"kind", "item 1", "items[0]"}},
		{name: "unknown kind", items: []ledgerCreateItemInput{{Kind: "epic", Title: "x"}}, want: apperr.InvalidArgument, detail: []string{"kind", "epic"}},
		{name: "empty title", items: []ledgerCreateItemInput{{Kind: "unit", Title: ""}}, want: apperr.InvalidArgument, detail: []string{"title", "items[0]"}},
		{name: "whitespace title", items: []ledgerCreateItemInput{{Kind: "unit", Title: " \t\n"}}, want: apperr.InvalidArgument, detail: []string{"title"}},
		{name: "work item without parent", items: []ledgerCreateItemInput{{Kind: "work-item", Title: "w"}}, want: apperr.InvalidArgument, detail: []string{"parent", "items[0]"}},
		{name: "work item with empty parent", items: []ledgerCreateItemInput{{Kind: "work-item", Title: "w", Parent: createString("")}}, want: apperr.InvalidArgument, detail: []string{"parent", "item reference"}},
		{name: "work item with issue", items: []ledgerCreateItemInput{{Kind: "work-item", Title: "w", Parent: createString("1"), Issue: createInt(5)}}, want: apperr.InvalidArgument, detail: []string{"issue", "items[0]"}},
		{name: "task with empty parent", items: []ledgerCreateItemInput{{Kind: "task", Title: "t", Parent: createString("")}}, want: apperr.InvalidArgument, detail: []string{"parent", "task"}},
		{name: "task with parent", items: []ledgerCreateItemInput{{Kind: "task", Title: "t", Parent: createString("1")}}, want: apperr.InvalidArgument, detail: []string{"parent", "task"}},
		{name: "zero issue", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Issue: createInt(0)}}, want: apperr.InvalidArgument, detail: []string{"issue"}},
		{name: "negative issue", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Issue: createInt(-3)}}, want: apperr.InvalidArgument, detail: []string{"issue"}},
		{name: "work item zero issue", items: []ledgerCreateItemInput{{Kind: "work-item", Title: "w", Parent: createString("1"), Issue: createInt(0)}}, want: apperr.InvalidArgument, detail: []string{"issue", "work item"}},
		{name: "unit empty parent", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Parent: createString("")}}, want: apperr.InvalidArgument, detail: []string{"parent", "item reference"}},
		{name: "invalid parent ref", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Parent: createString("abc")}}, want: apperr.InvalidArgument, detail: []string{"parent", "item reference"}},
		{name: "invalid parent leading zero", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Parent: createString("#012")}}, want: apperr.InvalidArgument, detail: []string{"parent", "item reference"}},
		{name: "invalid parent multiple hashes", items: []ledgerCreateItemInput{{Kind: "unit", Title: "u", Parent: createString("a#b#1")}}, want: apperr.InvalidArgument, detail: []string{"parent", "item reference"}},
		{name: "task with dependencies", items: []ledgerCreateItemInput{{
			Kind: "task", Title: "TaskT", Issue: createInt(40),
			DependsOn: createDeps(ledgerDependencyInput{On: "1", Until: "completed", Blocks: "start", Reason: "r"}),
		}}, want: apperr.InvalidArgument, detail: []string{"items[0]", "TaskT", "dependenc", "unit"}},
		{name: "task with empty dependencies", items: []ledgerCreateItemInput{{
			Kind: "task", Title: "TaskT", Issue: createInt(40), DependsOn: createDeps(),
		}}, want: apperr.InvalidArgument, detail: []string{"items[0]", "TaskT", "dependenc", "unit"}},
		{name: "dependency missing on", items: unitBatch(ledgerDependencyInput{On: "", Until: "started", Blocks: "start", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "on"}},
		{name: "dependency whitespace on", items: unitBatch(ledgerDependencyInput{On: " ", Until: "started", Blocks: "start", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "on"}},
		{name: "dependency missing until", items: unitBatch(ledgerDependencyInput{On: "#1", Until: "", Blocks: "start", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "until"}},
		{name: "dependency missing blocks", items: unitBatch(ledgerDependencyInput{On: "#1", Until: "started", Blocks: "", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "blocks"}},
		{name: "dependency whitespace reason", items: unitBatch(ledgerDependencyInput{On: "#1", Until: "started", Blocks: "start", Reason: "  "}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "reason"}},
		{name: "dependency invalid blocks", items: unitBatch(ledgerDependencyInput{On: "#1", Until: "started", Blocks: "land", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "blocks", "land"}},
		{name: "work item board dependency", items: workWaitBatch(ledgerDependencyInput{On: "#1", Until: "started", Blocks: "board", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "blocks", "board", "Work item"}},
		{name: "unit until approved on task", items: taskWaitBatch(ledgerDependencyInput{On: "#1", Until: "approved", Blocks: "start", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "until", "approved", "Task"}},
		{name: "invalid on ref", items: unitBatch(ledgerDependencyInput{On: "abc", Until: "started", Blocks: "start", Reason: "r"}), want: apperr.InvalidArgument, detail: []string{"depends_on[0]", "on", "item reference"}},
		{name: "unknown project", project: createString("missing/repo"), items: []ledgerCreateItemInput{{Kind: "unit", Title: "u"}}, want: apperr.UnknownProject, detail: []string{"missing/repo"}},
		{
			name: "no default project",
			as:   "nomad",
			setup: func(e *createEnv) {
				e.f.sessions.add("nomad", 0)
			},
			items:  []ledgerCreateItemInput{{Kind: "unit", Title: "u"}},
			want:   apperr.InvalidArgument,
			detail: []string{"project"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			e := newCreateEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			as := tc.as
			if as == "" {
				as = "architect"
			}
			before := dbtest.Dump(t, e.f.db)
			detail := e.fail(as, ledgerCreateInput{Project: tc.project, Items: tc.items}, tc.want)
			for _, part := range tc.detail {
				if !strings.Contains(detail, part) {
					t.Errorf("detail = %q, does not contain %q", detail, part)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("failed create changed the database")
			}
		})
	}
}

// TestCreateParentHierarchyAndProject checks three-level parent kinds and that parents belong to the same project.
func TestCreateParentHierarchyAndProject(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	otherTask := createSeedItem(t, e.f, itemRow{
		ProjectID: e.other, Kind: KindTask, Title: "Other task", Issue: createInt(9),
	})
	existingUnit := createSeedItem(t, e.f, itemRow{
		ProjectID: e.project, Kind: KindUnit, Title: "Existing unit",
	})
	existingWork := createSeedItem(t, e.f, itemRow{
		ProjectID: e.project, Kind: KindWorkItem, Title: "Existing work item", Parent: &existingUnit,
	})

	cases := []struct {
		name   string
		item   ledgerCreateItemInput
		detail []string
	}{
		{
			name:   "unit parent is work item",
			item:   ledgerCreateItemInput{Kind: "unit", Title: "u", Parent: createString(strconv.Itoa(int(existingWork)))},
			detail: []string{"parent", "task", "Work item"},
		},
		{
			name:   "unit parent is unit",
			item:   ledgerCreateItemInput{Kind: "unit", Title: "u", Parent: createString(strconv.Itoa(int(existingUnit)))},
			detail: []string{"parent", "task", "Unit"},
		},
		{
			name:   "work item parent is task",
			item:   ledgerCreateItemInput{Kind: "work-item", Title: "w", Parent: createString(strconv.Itoa(int(otherTask)))},
			detail: []string{"parent", "unit", "Task"},
		},
		{
			name:   "work item parent is work item",
			item:   ledgerCreateItemInput{Kind: "work-item", Title: "w", Parent: createString(strconv.Itoa(int(existingWork)))},
			detail: []string{"parent", "unit", "Work item"},
		},
		{
			name:   "unit parent in another project by id",
			item:   ledgerCreateItemInput{Kind: "unit", Title: "u", Parent: createString(strconv.Itoa(int(otherTask)))},
			detail: []string{"parent", "project"},
		},
		{
			name:   "unit parent in another project by full name",
			item:   ledgerCreateItemInput{Kind: "unit", Title: "u", Parent: createString("other/lib#9")},
			detail: []string{"parent", "project"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			detail := e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{tc.item}}, apperr.InvalidArgument)
			for _, part := range tc.detail {
				if !strings.Contains(detail, part) {
					t.Errorf("detail = %q, does not contain %q", detail, part)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("failed create changed the database")
			}
		})
	}
}

// TestCreateDependencyUntilAndPresence checks cross-project and batch references, project-scoped #issue, and blocked output.
func TestCreateDependencyUntilAndPresence(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	otherTask := createSeedItem(t, e.f, itemRow{
		ProjectID: e.other, Kind: KindTask, Title: "Other task", Issue: createInt(9),
	})

	out, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Cross-project wait",
		DependsOn: createDeps(
			ledgerDependencyInput{On: strconv.Itoa(int(otherTask)), Until: "completed", Blocks: "start", Reason: "by ID"},
			ledgerDependencyInput{On: "OTHER/LIB#9", Until: "completed", Blocks: "board", Reason: "by full name"},
		),
	}}})
	unitID := out.Items[0].ID
	deps := createDependenciesOf(t, e.f, unitID)
	if len(deps) != 2 {
		t.Fatalf("cross-project dependencies = %+v, want 2", deps)
	}
	for _, dep := range deps {
		if dep.DependsOn != otherTask || dep.Until != EventCompleted {
			t.Errorf("dependency = %+v", dep)
		}
	}
	blocked := out.Items[0].Blocked
	if blocked == nil || blocked.Step != StepStart {
		t.Errorf("blocked = %+v, want start", blocked)
	}

	before := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Wait on #9 in default project",
		DependsOn: createDeps(ledgerDependencyInput{On: "#9", Until: "started", Blocks: "start", Reason: "r"}),
	}}}, apperr.NotRecorded)
	if !strings.Contains(detail, "#9") {
		t.Errorf("not-recorded detail = %q", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("failed create changed the database")
	}

	outOther, _ := e.ok("other-arch", ledgerCreateInput{Project: createString("other/lib"), Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Wait on #9 in project",
		DependsOn: createDeps(ledgerDependencyInput{On: "#9", Until: "completed", Blocks: "start", Reason: "r"}),
	}}})
	if outOther.Items[0].Blocked == nil || outOther.Items[0].Blocked.Step != StepStart {
		t.Errorf("other project blocked = %+v, want start", outOther.Items[0].Blocked)
	}

	outBatch, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "task", Title: "Batch task", Issue: createInt(70)},
		{
			Kind: "unit", Title: "Batch waiter", Parent: createString("#70"),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "EXAMPLE/APP#71", Until: "completed", Blocks: "start", Reason: "batch reference",
			}),
		},
		{Kind: "task", Title: "Batch waited task", Issue: createInt(71)},
	}})
	batchDeps := createDependenciesOf(t, e.f, outBatch.Items[1].ID)
	if len(batchDeps) != 1 || batchDeps[0].DependsOn != outBatch.Items[2].ID {
		t.Errorf("batch dependency = %+v, want on %d", batchDeps, outBatch.Items[2].ID)
	}
}

// TestCreateDependencyDedupeAndTwoSteps checks duplicate dependency collapsing and two steps on one pair.
func TestCreateDependencyDedupeAndTwoSteps(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	out, _ := e.ok("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "unit", Title: "Unit A", Issue: createInt(1)},
		{
			Kind: "unit", Title: "Unit B", Issue: createInt(2),
			DependsOn: createDeps(
				ledgerDependencyInput{On: "#1", Until: "approved", Blocks: "start", Reason: "first reason"},
				ledgerDependencyInput{On: "#1", Until: "approved", Blocks: "start", Reason: "second reason"},
				ledgerDependencyInput{On: "#1", Until: "landed", Blocks: "board", Reason: "wait for landing"},
			),
		},
	}})
	unitB := out.Items[1].ID
	deps := createDependenciesOf(t, e.f, unitB)
	if len(deps) != 2 {
		t.Fatalf("deduplicated dependencies = %+v, want 2", deps)
	}
	if deps[0].Until != EventApproved || deps[0].Blocks != StepStart || deps[0].Reason != "second reason" {
		t.Errorf("start dependency = %+v", deps[0])
	}
	if deps[1].Until != EventLanded || deps[1].Blocks != StepBoard || deps[1].Reason != "wait for landing" {
		t.Errorf("board dependency = %+v", deps[1])
	}
	if out.Items[1].Blocked == nil || out.Items[1].Blocked.Step != StepStart {
		t.Errorf("response blocked = %+v, want start", out.Items[1].Blocked)
	}
}

// TestCreateBatchRollback checks that one invalid item leaves no content from the valid items in its batch.
func TestCreateBatchRollback(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	before := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "task", Title: "First-written task", Issue: createInt(1)},
		{Kind: "unit", Title: "   ", Parent: createString("#1")},
	}}, apperr.InvalidArgument)
	if !strings.Contains(detail, "title") || !strings.Contains(detail, "item 2") {
		t.Errorf("detail = %q", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("invalid batch left content")
	}
	if changes := e.changes(); len(changes) != 0 {
		t.Errorf("invalid batch wrote changes: %+v", changes)
	}
}

// TestCreateNestedUnknownFields checks strict JSON decoding and null optional fields.
func TestCreateNestedUnknownFields(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	cases := []struct {
		name string
		body string
	}{
		{name: "outer field", body: `{"items":[],"extra":1}`},
		{name: "item field", body: `{"items":[{"kind":"unit","title":"u","extra":1}]}`},
		{name: "dependency field", body: `{"items":[{"kind":"unit","title":"u","depends_on":[{"on":"1","until":"started","blocks":"start","reason":"r","extra":1}]}]}`},
		{name: "item wrong type", body: `{"items":[{"kind":"unit","title":"u","issue":"41"}]}`},
		{name: "dependency wrong type", body: `{"items":[{"kind":"unit","title":"u","depends_on":[{"on":1,"until":"started","blocks":"start","reason":"r"}]}]}`},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			res := e.call("architect", json.RawMessage(tc.body))
			if res.Status != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s, want 400", res.Status, res.Body)
			}
			if res.Code != apperr.InvalidArgument {
				t.Errorf("code = %q, want %q; body = %s", res.Code, apperr.InvalidArgument, res.Body)
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("failed binding changed the database")
			}
		})
	}

	before := dbtest.Dump(t, e.f.db)
	out, _ := e.ok("architect", json.RawMessage(
		`{"items":[{"kind":"unit","title":"null value","parent":null,"issue":null,"depends_on":null}]}`))
	if len(out.Items) != 1 || out.Items[0].Title != "null value" || out.Items[0].Parent != nil {
		t.Errorf("null optional fields = %+v", out.Items)
	}
	if after := dbtest.Dump(t, e.f.db); after == before {
		t.Errorf("valid request did not write")
	}
}

// TestCreateRequireBeforeArguments checks that session errors come before argument checks and explicit projects work.
func TestCreateRequireBeforeArguments(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	e.f.sessions.add("nomad", 0)
	before := dbtest.Dump(t, e.f.db)

	res := e.call("", ledgerCreateInput{})
	if res.Status != http.StatusUnauthorized || res.Code != apperr.NoSessionKey {
		t.Errorf("no session key = status %d code %q body %s", res.Status, res.Code, res.Body)
	}
	res = e.call("ghost", ledgerCreateInput{})
	if res.Status != http.StatusUnauthorized || res.Code != apperr.NotRegistered {
		t.Errorf("unregistered = status %d code %q body %s", res.Status, res.Code, res.Body)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("unauthorized calls changed the database")
	}

	out, _ := e.ok("nomad", ledgerCreateInput{
		Project: createString("example/app"),
		Items:   []ledgerCreateItemInput{{Kind: "unit", Title: "Unit with project"}},
	})
	if len(out.Items) != 1 || out.Items[0].Owner == nil || *out.Items[0].Owner != "nomad" {
		t.Errorf("nomad create = %+v", out.Items)
	}
}

// TestCreateFailEachWrite checks that failing any write statement rolls the whole batch back.
func TestCreateFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	input := ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "work-item", Title: "Work item", Parent: createString("#11")},
		{
			Kind: "unit", Title: "Unit", Parent: createString("#10"), Issue: createInt(11),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#12", Until: "completed", Blocks: "start", Reason: "wait for task",
			}),
		},
		{Kind: "task", Title: "Task", Issue: createInt(10)},
		{Kind: "task", Title: "Waited task", Issue: createInt(12)},
	}}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.call("architect", input)
		if res.Status != http.StatusOK {
			return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		return nil
	})
	if rows := createItemRows(t, e.f); len(rows) != 4 {
		t.Errorf("items after FailEachWrite = %d, want 4", len(rows))
	}
}

// TestCreateCycleFixedCases checks the first fixed cycle case through ledger.create.
func TestCreateCycleFixedCases(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	before := dbtest.Dump(t, e.f.db)
	input := ledgerCreateInput{Items: []ledgerCreateItemInput{
		{
			Kind: "unit", Title: "Unit 12", Issue: createInt(12),
		},
		{
			Kind: "unit", Title: "Unit 14", Issue: createInt(14),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#12", Until: "approved", Blocks: "start", Reason: "wait for unit 12 approval",
			}),
		},
		{
			Kind: "work-item", Title: "Work item 13", Parent: createString("#12"),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#14", Until: "landed", Blocks: "start", Reason: "wait for unit 14 landing",
			}),
		},
	}}
	detail := e.fail("architect", input, apperr.DependencyCycle)
	for _, label := range []string{
		"dependency cycle", "position 2 (", "items[1]", "Unit", "Unit 14",
		"position 3 (", "items[2]", "Work item", "Work item 13",
	} {
		if !strings.Contains(detail, label) {
			t.Errorf("cycle detail = %q, does not contain %q", detail, label)
		}
	}
	for _, rolledBack := range []string{"item 2", "item 3"} {
		if strings.Contains(detail, rolledBack) {
			t.Errorf("cycle detail = %q, names rolled-back item %q", detail, rolledBack)
		}
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("dependency cycle left content")
	}
	if changes := e.changes(); len(changes) != 0 {
		t.Errorf("dependency cycle wrote changes: %+v", changes)
	}
}

// TestCreateSelfDependency checks that an item depending on itself is rejected as a cycle and leaves no content.
func TestCreateSelfDependency(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	before := dbtest.Dump(t, e.f.db)
	detail := e.fail("architect", ledgerCreateInput{Items: []ledgerCreateItemInput{{
		Kind: "unit", Title: "Self-waiting unit", Issue: createInt(5),
		DependsOn: createDeps(ledgerDependencyInput{
			On: "#5", Until: "started", Blocks: "start", Reason: "wait for itself",
		}),
	}}}, apperr.DependencyCycle)
	for _, label := range []string{"dependency cycle", "position 1 (", "items[0]", "Unit", "Self-waiting unit"} {
		if !strings.Contains(detail, label) {
			t.Errorf("self dependency detail = %q, does not contain %q", detail, label)
		}
	}
	if strings.Contains(detail, "item 1") {
		t.Errorf("self dependency detail = %q, names rolled-back item 1", detail)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("self dependency left content")
	}
	if changes := e.changes(); len(changes) != 0 {
		t.Errorf("self dependency wrote changes: %+v", changes)
	}
}
