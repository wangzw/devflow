package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

const (
	hcOldTitle  = "Alpha unit"
	hcNewTitle  = "Gamma unit"
	hcDepReason = "wait for beta"
)

var (
	hcListItemKeys          = []string{"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked"}
	hcShowEventRequiredKeys = []string{"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note", "backfilled", "deleted"}
	hcShowProjectKeys       = []string{"project", "items", "pendings", "decisions", "waits", "other_projects"}
	hcShowItemKeys          = []string{"item", "parent", "children", "summary", "dependencies", "start_met", "board_met", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces"}
	hcShowWorkKeys          = []string{"item", "parent", "start_met", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents"}
	hcLedgerItemKeys        = []string{"id", "kind", "title", "issue", "status"}
	hcDependencyKeys        = []string{"on", "until", "blocks", "reason", "met", "never_met"}
)

type hcEnv struct {
	t         *testing.T
	f         *fixture
	project   external.ProjectID
	architect session.SessionID
	editor    session.SessionID
	engineer  session.SessionID
}

func hcNewEnv(t *testing.T) *hcEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		if p, ok := f.external.projectByName(name); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if p, ok := f.external.projectByID(id); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	return &hcEnv{
		t:         t,
		f:         f,
		project:   project,
		architect: f.sessions.add("architect", project),
		editor:    f.sessions.add("editor", project),
		engineer:  f.sessions.add("engineer-1", project),
	}
}

func (e *hcEnv) call(as, name string, args any) toolResult {
	e.t.Helper()
	res := e.f.call(e.t, as, name, args)
	if res.Status != http.StatusOK {
		e.t.Fatalf("ledger.%s as %s: status = %d, code = %q, body = %s", name, as, res.Status, res.Code, res.Body)
	}
	return res
}

func (e *hcEnv) show(as string, args map[string]any) toolResult {
	e.t.Helper()
	return e.call(as, "show", args)
}

func (e *hcEnv) showItem(as string, id ItemID) toolResult {
	e.t.Helper()
	return e.show(as, map[string]any{"item": strconv.Itoa(int(id))})
}

func hcObject(t *testing.T, label string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding %s %s: %v", label, raw, err)
	}
	return out
}

func hcArray(t *testing.T, label string, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding %s %s: %v", label, raw, err)
	}
	return out
}

func hcAssertKeys(t *testing.T, label string, raw json.RawMessage, want ...string) map[string]json.RawMessage {
	t.Helper()
	obj := hcObject(t, label, raw)
	got := hcRawMapKeys(obj)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	if !slices.Equal(got, expected) {
		t.Errorf("%s keys = %v, want %v", label, got, expected)
	}
	return obj
}

func hcRawMapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func hcAssertEmptyArray(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "[]" {
		t.Errorf("%s = %s, want []", label, got)
	}
}

func hcAssertNullRaw(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "null" {
		t.Errorf("%s = %s, want null", label, got)
	}
}

func hcAssertStringPtr(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = null, want %q", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %q, want %q", label, *got, want)
	}
}

func hcAssertNullString(t *testing.T, label string, got *string) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %q, want null", label, *got)
	}
}

func hcAssertInt64Ptr(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = null, want %d", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %d, want %d", label, *got, want)
	}
}

func hcFindListItem(t *testing.T, label string, items []ledgerListItem, id ItemID) ledgerListItem {
	t.Helper()
	for _, item := range items {
		if ItemID(item.ID) == id {
			return item
		}
	}
	t.Fatalf("%s has no item %d", label, id)
	return ledgerListItem{}
}

func hcRequireShowEvents(t *testing.T, label string, raw json.RawMessage, wantEvents ...Event) []ledgerEvent {
	t.Helper()
	rawEvents := hcArray(t, label, raw)
	if len(rawEvents) != len(wantEvents) {
		t.Fatalf("%s = %d events, want %d: %s", label, len(rawEvents), len(wantEvents), raw)
	}
	out := make([]ledgerEvent, len(rawEvents))
	for i, rawEvent := range rawEvents {
		eventLabel := fmt.Sprintf("%s[%d]", label, i)
		eventMap := hcObject(t, eventLabel, rawEvent)
		for _, key := range hcShowEventRequiredKeys {
			if _, ok := eventMap[key]; !ok {
				t.Errorf("%s is missing key %q", eventLabel, key)
			}
		}
		if _, ok := eventMap["item"]; ok {
			t.Errorf("%s has an item key; created snapshots belong only in change data: %s", eventLabel, rawEvent)
		}
		if err := json.Unmarshal(rawEvent, &out[i]); err != nil {
			t.Fatalf("decoding %s: %v", eventLabel, err)
		}
		if out[i].Event != wantEvents[i] {
			t.Errorf("%s event = %q, want %q", eventLabel, out[i].Event, wantEvents[i])
		}
	}
	return out
}

func hcAssertListItemKeys(t *testing.T, label string, rawItems json.RawMessage) []json.RawMessage {
	t.Helper()
	items := hcArray(t, label, rawItems)
	for i, raw := range items {
		hcAssertKeys(t, fmt.Sprintf("%s[%d]", label, i), raw, hcListItemKeys...)
	}
	return items
}

func hcChanges(t *testing.T, f *fixture, after int64) []Change {
	t.Helper()
	var out []Change
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		out, err = f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		t.Fatalf("loading ledger changes after %d: %v", after, err)
	}
	return out
}

func hcLastSeq(t *testing.T, f *fixture) int64 {
	t.Helper()
	var seq int64
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		t.Fatalf("loading last sequence: %v", err)
	}
	return seq
}

func hcRawChanges(t *testing.T, f *fixture, after int64) []changeRow {
	t.Helper()
	var rows []changeRow
	if err := f.db.Where("seq > ?", after).Order("seq ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading ledger_changes after %d: %v", after, err)
	}
	return rows
}

func hcAssertChangeMeta(
	t *testing.T,
	label string,
	c Change,
	project external.ProjectID,
	item ItemID,
	kind string,
	ref int64,
	by session.SessionID,
	at time.Time,
) {
	t.Helper()
	if c.Project != project || c.Item != item || c.Kind != kind || c.Ref != ref || c.By != by || !c.At.Equal(at) {
		t.Errorf("%s = {project:%d item:%d kind:%q ref:%d by:%d at:%v}, want {project:%d item:%d kind:%q ref:%d by:%d at:%v}",
			label, c.Project, c.Item, c.Kind, c.Ref, c.By, c.At, project, item, kind, ref, by, at)
	}
}

func hcAssertRawChangeMeta(
	t *testing.T,
	label string,
	row changeRow,
	project external.ProjectID,
	item ItemID,
	kind string,
	ref int64,
	by session.SessionID,
	at time.Time,
) {
	t.Helper()
	itemID := ItemID(0)
	if row.ItemID != nil {
		itemID = *row.ItemID
	}
	refValue := int64(0)
	if row.Ref != nil {
		refValue = *row.Ref
	}
	byValue := session.SessionID(0)
	if row.By != nil {
		byValue = *row.By
	}
	if row.ProjectID != project || itemID != item || row.Kind != kind || refValue != ref || byValue != by || !row.At.Equal(at) {
		t.Errorf("%s = {project:%d item:%d kind:%q ref:%d by:%d at:%v}, want {project:%d item:%d kind:%q ref:%d by:%d at:%v}",
			label, row.ProjectID, itemID, row.Kind, refValue, byValue, row.At, project, item, kind, ref, by, at)
	}
}

func hcAssertSameData(t *testing.T, label string, left, right json.RawMessage) {
	t.Helper()
	var leftValue, rightValue any
	if err := json.Unmarshal(left, &leftValue); err != nil {
		t.Fatalf("decoding %s left %s: %v", label, left, err)
	}
	if err := json.Unmarshal(right, &rightValue); err != nil {
		t.Fatalf("decoding %s right %s: %v", label, right, err)
	}
	if !reflect.DeepEqual(leftValue, rightValue) {
		t.Errorf("%s = %#v, want %#v", label, leftValue, rightValue)
	}
}

func hcEventRows(t *testing.T, f *fixture, item ItemID) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := f.db.Where("item_id = ?", item).Order("position ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading events for item %d: %v", item, err)
	}
	return rows
}

func hcEventCount(t *testing.T, f *fixture) int64 {
	t.Helper()
	var count int64
	if err := f.db.Raw("SELECT COUNT(*) FROM events").Scan(&count).Error; err != nil {
		t.Fatalf("counting events: %v", err)
	}
	return count
}

type hcFlow struct {
	t               *testing.T
	env             *hcEnv
	task            ItemID
	unitA           ItemID
	unitB           ItemID
	work            ItemID
	createAt        time.Time
	updateAt        time.Time
	dispatchAt      time.Time
	createdSeq      int64
	updateData      ItemUpdatedData
	dispatchEventID EventID
}

func hcNewFlow(t *testing.T) *hcFlow {
	t.Helper()
	env := hcNewEnv(t)
	createAt := env.f.clock.Now()
	res := env.call("architect", "create", ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "task", Title: "Release task", Issue: createInt(10)},
		{
			Kind:   "unit",
			Title:  hcOldTitle,
			Parent: createString("#10"),
			Issue:  createInt(11),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#12", Until: "started", Blocks: "start", Reason: hcDepReason,
			}),
		},
		{Kind: "unit", Title: "Beta unit", Parent: createString("#10"), Issue: createInt(12)},
		{Kind: "work-item", Title: "Work item", Parent: createString("#11")},
	}})
	var out createWireOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.create response %s: %v", res.Body, err)
	}
	if len(out.Items) != 4 {
		t.Fatalf("ledger.create returned %d items, want 4: %s", len(out.Items), res.Body)
	}
	flow := &hcFlow{
		t:        t,
		env:      env,
		task:     ItemID(out.Items[0].ID),
		unitA:    ItemID(out.Items[1].ID),
		unitB:    ItemID(out.Items[2].ID),
		work:     ItemID(out.Items[3].ID),
		createAt: createAt,
	}
	ids := map[ItemID]bool{flow.task: true, flow.unitA: true, flow.unitB: true, flow.work: true}
	if flow.task == 0 || flow.unitA == 0 || flow.unitB == 0 || flow.work == 0 || len(ids) != 4 {
		t.Fatalf("ledger.create item IDs = %+v, want four distinct non-zero IDs", out.Items)
	}
	wantParents := []*ItemID{nil, &flow.task, &flow.task, &flow.unitA}
	wantKinds := []Kind{KindTask, KindUnit, KindUnit, KindWorkItem}
	wantIssues := []*string{createString("example/app#10"), createString("example/app#11"), createString("example/app#12"), nil}
	for i, item := range out.Items {
		if item.Kind != wantKinds[i] || item.Duplicate {
			t.Errorf("created item %d = {kind:%s duplicate:%t}, want kind %s and not duplicate", i, item.Kind, item.Duplicate, wantKinds[i])
		}
		if !reflect.DeepEqual(item.Parent, wantParents[i]) {
			t.Errorf("created item %d parent = %v, want %v", i, item.Parent, wantParents[i])
		}
		if !reflect.DeepEqual(item.Issue, wantIssues[i]) {
			t.Errorf("created item %d issue = %v, want %v", i, item.Issue, wantIssues[i])
		}
		hcAssertStringPtr(t, fmt.Sprintf("created item %d owner", i), item.Owner, "architect")
		hcAssertNullString(t, fmt.Sprintf("created item %d assignee", i), item.Assignee)
	}
	if blocked := out.Items[1].Blocked; blocked == nil || blocked.Step != StepStart {
		t.Errorf("created unit A blocked = %+v, want step %q", blocked, StepStart)
	}
	flow.createdSeq = hcLastSeq(t, env.f)
	if flow.createdSeq != 4 {
		t.Fatalf("last sequence after create = %d, want 4", flow.createdSeq)
	}
	return flow
}

func (f *hcFlow) verifyCreatedChanges() {
	t := f.t
	changes := hcChanges(t, f.env.f, 0)
	rawRows := hcRawChanges(t, f.env.f, 0)
	if len(changes) != 4 || len(rawRows) != 4 {
		t.Fatalf("created changes = %d via Changes and %d via ledger_changes, want 4", len(changes), len(rawRows))
	}
	owner := f.env.architect
	issue10, issue11, issue12 := 10, 11, 12
	expected := []struct {
		id       ItemID
		snapshot ItemSnapshot
	}{
		{
			id: f.task,
			snapshot: ItemSnapshot{
				Kind:         KindTask,
				Title:        "Release task",
				Issue:        &issue10,
				Owner:        &owner,
				Dependencies: []DependencySnapshot{},
			},
		},
		{
			id: f.unitA,
			snapshot: ItemSnapshot{
				Kind:   KindUnit,
				Title:  hcOldTitle,
				Parent: &f.task,
				Issue:  &issue11,
				Owner:  &owner,
				Dependencies: []DependencySnapshot{
					{On: f.unitB, Until: EventStarted, Blocks: StepStart, Reason: hcDepReason},
				},
			},
		},
		{
			id: f.unitB,
			snapshot: ItemSnapshot{
				Kind:         KindUnit,
				Title:        "Beta unit",
				Parent:       &f.task,
				Issue:        &issue12,
				Owner:        &owner,
				Dependencies: []DependencySnapshot{},
			},
		},
		{
			id: f.work,
			snapshot: ItemSnapshot{
				Kind:         KindWorkItem,
				Title:        "Work item",
				Parent:       &f.unitA,
				Owner:        &owner,
				Dependencies: []DependencySnapshot{},
			},
		},
	}
	for i, change := range changes {
		label := fmt.Sprintf("created change %d", i)
		if change.Seq != int64(i+1) || rawRows[i].Seq != change.Seq {
			t.Errorf("%s seq = %d and raw row seq = %d, want %d", label, change.Seq, rawRows[i].Seq, i+1)
		}
		if change.Ref == 0 {
			t.Errorf("%s has zero event ref", label)
		}
		hcAssertChangeMeta(t, label, change, f.env.project, expected[i].id, ChangeEvent, change.Ref, owner, f.createAt)
		hcAssertRawChangeMeta(t, label+" row", rawRows[i], f.env.project, expected[i].id, ChangeEvent, change.Ref, owner, f.createAt)
		dataMap := hcAssertKeys(t, label+" data", change.Data, "event", "backfilled", "item")
		var eventName string
		if err := json.Unmarshal(dataMap["event"], &eventName); err != nil {
			t.Fatalf("decoding %s event: %v", label, err)
		}
		if eventName != string(EventCreated) {
			t.Errorf("%s event = %q, want %q", label, eventName, EventCreated)
		}
		var backfilled bool
		if err := json.Unmarshal(dataMap["backfilled"], &backfilled); err != nil {
			t.Fatalf("decoding %s backfilled: %v", label, err)
		}
		if backfilled {
			t.Errorf("%s backfilled = true, want false", label)
		}
		var data EventData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding %s: %v", label, err)
		}
		if data.Event != EventCreated || data.Backfilled || data.Item == nil {
			t.Fatalf("%s data = %+v, want created with item snapshot", label, data)
		}
		if !reflect.DeepEqual(*data.Item, expected[i].snapshot) {
			t.Errorf("%s item snapshot = %#v, want %#v", label, *data.Item, expected[i].snapshot)
		}
		hcAssertSameData(t, label+" ledger_changes data", change.Data, json.RawMessage(rawRows[i].Data))
		var rowData EventData
		if err := json.Unmarshal([]byte(rawRows[i].Data), &rowData); err != nil {
			t.Fatalf("decoding %s ledger_changes data %s: %v", label, rawRows[i].Data, err)
		}
		if !reflect.DeepEqual(rowData, data) {
			t.Errorf("%s ledger_changes data = %#v, want %#v", label, rowData, data)
		}
	}
}

func (f *hcFlow) verifyShowBeforeUpdate() {
	t := f.t
	projectRes := f.env.show("architect", map[string]any{})
	projectMap := hcAssertKeys(t, "show project response", projectRes.Body, hcShowProjectKeys...)
	hcAssertListItemKeys(t, "show project items", projectMap["items"])
	var projectOut ledgerShowOutput
	if err := json.Unmarshal(projectRes.Body, &projectOut); err != nil {
		t.Fatalf("decoding show project response %s: %v", projectRes.Body, err)
	}
	if len(projectOut.Items) != 4 {
		t.Fatalf("show project items = %d, want 4", len(projectOut.Items))
	}
	unitARow := hcFindListItem(t, "show project", projectOut.Items, f.unitA)
	if unitARow.Title != hcOldTitle || unitARow.Status != EventCreated.Label() {
		t.Errorf("show project unit A title/status = %q/%q, want %q/%q", unitARow.Title, unitARow.Status, hcOldTitle, EventCreated.Label())
	}
	hcAssertInt64Ptr(t, "show project unit A parent", unitARow.Parent, int64(f.task))
	hcAssertStringPtr(t, "show project unit A owner", unitARow.Owner, "architect")
	hcAssertNullString(t, "show project unit A assignee", unitARow.Assignee)
	hcAssertStringPtr(t, "show project unit A issue", unitARow.Issue, "example/app#11")
	if unitARow.Blocked == nil || unitARow.Blocked.Step != StepStart || !unitARow.Blocked.Since.Equal(f.createAt) {
		t.Errorf("show project unit A blocked = %+v, want step %q since %v", unitARow.Blocked, StepStart, f.createAt)
	}
	unitBRow := hcFindListItem(t, "show project", projectOut.Items, f.unitB)
	if unitBRow.Title != "Beta unit" {
		t.Errorf("show project unit B title = %q, want Beta unit", unitBRow.Title)
	}
	hcAssertInt64Ptr(t, "show project unit B parent", unitBRow.Parent, int64(f.task))
	workRow := hcFindListItem(t, "show project", projectOut.Items, f.work)
	hcAssertInt64Ptr(t, "show project work parent", workRow.Parent, int64(f.unitA))
	hcAssertStringPtr(t, "show project work owner", workRow.Owner, "architect")
	hcAssertNullString(t, "show project work assignee", workRow.Assignee)
	taskRow := hcFindListItem(t, "show project", projectOut.Items, f.task)
	if taskRow.Parent != nil || taskRow.Title != "Release task" {
		t.Errorf("show project task = %+v, want no parent and title Release task", taskRow)
	}

	itemRes := f.env.showItem("architect", f.unitA)
	itemMap := hcAssertKeys(t, "show unit A response", itemRes.Body, hcShowItemKeys...)
	hcAssertNullRaw(t, "show unit A introduced_by", itemMap["introduced_by"])
	hcAssertEmptyArray(t, "show unit A origin_traces", itemMap["origin_traces"])
	hcAssertKeys(t, "show unit A item", itemMap["item"], hcListItemKeys...)
	hcAssertKeys(t, "show unit A parent", itemMap["parent"], hcLedgerItemKeys...)
	var parent ledgerItem
	if err := json.Unmarshal(itemMap["parent"], &parent); err != nil {
		t.Fatalf("decoding show unit A parent: %v", err)
	}
	if parent.ID != int64(f.task) || parent.Kind != KindTask || parent.Title != "Release task" {
		t.Errorf("show unit A parent = %+v, want task %d Release task", parent, f.task)
	}
	childrenRaw := hcAssertListItemKeys(t, "show unit A children", itemMap["children"])
	if len(childrenRaw) != 1 {
		t.Fatalf("show unit A children = %d, want 1", len(childrenRaw))
	}
	depsRaw := hcArray(t, "show unit A dependencies", itemMap["dependencies"])
	if len(depsRaw) != 1 {
		t.Fatalf("show unit A dependencies = %d, want 1", len(depsRaw))
	}
	depMap := hcAssertKeys(t, "show unit A dependencies[0]", depsRaw[0], hcDependencyKeys...)
	hcAssertKeys(t, "show unit A dependencies[0].on", depMap["on"], hcLedgerItemKeys...)
	var dep ledgerDependency
	if err := json.Unmarshal(depsRaw[0], &dep); err != nil {
		t.Fatalf("decoding show unit A dependency: %v", err)
	}
	if ItemID(dep.On.ID) != f.unitB || dep.Until != EventStarted || dep.Blocks != StepStart ||
		dep.Reason != hcDepReason || dep.Met || dep.NeverMet {
		t.Errorf("show unit A dependency = %+v, want unmet wait for %d until %q blocks %q",
			dep, f.unitB, EventStarted, StepStart)
	}
	events := hcRequireShowEvents(t, "show unit A events", itemMap["events"], EventCreated)
	if !events[0].At.Equal(f.createAt) || events[0].By != "architect" || events[0].Backfilled ||
		events[0].Assignee != nil || events[0].Deleted != nil {
		t.Errorf("show unit A created event = %+v, want created by architect at %v", events[0], f.createAt)
	}
	hcAssertEmptyArray(t, "show unit A dependents", itemMap["dependents"])
	var itemOut ledgerShowOutput
	if err := json.Unmarshal(itemRes.Body, &itemOut); err != nil {
		t.Fatalf("decoding show unit A response %s: %v", itemRes.Body, err)
	}
	if itemOut.Item.Title != hcOldTitle || itemOut.Item.Parent == nil || ItemID(*itemOut.Item.Parent) != f.task {
		t.Errorf("show unit A item = %+v, want title %q with parent %d", itemOut.Item, hcOldTitle, f.task)
	}
	if itemOut.StartMet == nil || *itemOut.StartMet {
		t.Errorf("show unit A start_met = %v, want false", itemOut.StartMet)
	}
	if itemOut.BoardMet == nil || !*itemOut.BoardMet {
		t.Errorf("show unit A board_met = %v, want true", itemOut.BoardMet)
	}
	if len(itemOut.Children) != 1 || ItemID(itemOut.Children[0].ID) != f.work || itemOut.Parent == nil || ItemID(itemOut.Parent.ID) != f.task {
		t.Errorf("show unit A children/parent = %+v/%+v, want work %d and task %d", itemOut.Children, itemOut.Parent, f.work, f.task)
	}
}

func (f *hcFlow) verifyUpdate() {
	t := f.t
	noopRes := f.env.call("editor", "update", map[string]any{"item": strconv.Itoa(int(f.unitA))})
	noopMap := hcAssertKeys(t, "no-op update response", noopRes.Body, hcListItemKeys...)
	var noop ledgerListItem
	if err := json.Unmarshal(noopRes.Body, &noop); err != nil {
		t.Fatalf("decoding no-op update response %s: %v", noopRes.Body, err)
	}
	if noop.ID != int64(f.unitA) || noop.Title != hcOldTitle {
		t.Errorf("no-op update item = %+v, want item %d with title %q", noop, f.unitA, hcOldTitle)
	}
	if seq := hcLastSeq(t, f.env.f); seq != f.createdSeq {
		t.Fatalf("no-op update changed last sequence from %d to %d", f.createdSeq, seq)
	}

	f.env.f.clock.Advance(2 * time.Minute)
	f.updateAt = f.env.f.clock.Now()
	updateRes := f.env.call("editor", "update", map[string]any{
		"item":                strconv.Itoa(int(f.unitA)),
		"title":               hcNewTitle,
		"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(f.unitB))}},
	})
	updateMap := hcAssertKeys(t, "update response", updateRes.Body, hcListItemKeys...)
	if !slices.Equal(hcRawMapKeys(noopMap), hcRawMapKeys(updateMap)) {
		t.Errorf("update response fields = %v, want same fields as before update %v", hcRawMapKeys(updateMap), hcRawMapKeys(noopMap))
	}
	var updated ledgerListItem
	if err := json.Unmarshal(updateRes.Body, &updated); err != nil {
		t.Fatalf("decoding update response %s: %v", updateRes.Body, err)
	}
	if updated.ID != int64(f.unitA) || updated.Title != hcNewTitle || updated.Status != EventCreated.Label() {
		t.Errorf("update response item = %+v, want item %d title %q status %q", updated, f.unitA, hcNewTitle, EventCreated.Label())
	}
	hcAssertInt64Ptr(t, "update response parent", updated.Parent, int64(f.task))
	hcAssertStringPtr(t, "update response issue", updated.Issue, "example/app#11")
	hcAssertStringPtr(t, "update response owner", updated.Owner, "architect")
	hcAssertNullString(t, "update response assignee", updated.Assignee)
	if updated.Blocked != nil {
		t.Errorf("update response blocked = %+v, want null", updated.Blocked)
	}

	changes := hcChanges(t, f.env.f, f.createdSeq)
	rawRows := hcRawChanges(t, f.env.f, f.createdSeq)
	if len(changes) != 2 || len(rawRows) != 2 {
		t.Fatalf("changes after update = %d via Changes and %d via ledger_changes, want 2: %+v",
			len(changes), len(rawRows), changes)
	}
	if changes[0].Seq != f.createdSeq+1 || changes[1].Seq != f.createdSeq+2 {
		t.Errorf("update change sequences = %d and %d, want %d and %d",
			changes[0].Seq, changes[1].Seq, f.createdSeq+1, f.createdSeq+2)
	}
	hcAssertChangeMeta(t, "item-updated change", changes[0], f.env.project, f.unitA, ChangeItemUpdated, 0, f.env.editor, f.updateAt)
	hcAssertRawChangeMeta(t, "item-updated ledger_changes row", rawRows[0], f.env.project, f.unitA, ChangeItemUpdated, 0, f.env.editor, f.updateAt)
	hcAssertSameData(t, "item-updated ledger_changes data", changes[0].Data, json.RawMessage(rawRows[0].Data))
	dataMap := hcAssertKeys(t, "item-updated data", changes[0].Data, "fields", "before", "after")
	var data ItemUpdatedData
	if err := json.Unmarshal(changes[0].Data, &data); err != nil {
		t.Fatalf("decoding item-updated data %s: %v", changes[0].Data, err)
	}
	var rowData ItemUpdatedData
	if err := json.Unmarshal([]byte(rawRows[0].Data), &rowData); err != nil {
		t.Fatalf("decoding item-updated ledger_changes data %s: %v", rawRows[0].Data, err)
	}
	if !reflect.DeepEqual(data, rowData) {
		t.Errorf("decoded ledger_changes item-updated data = %#v, want %#v", rowData, data)
	}
	if !slices.Equal(data.Fields, []string{"title", "dependencies"}) {
		t.Errorf("item-updated fields = %v, want [title dependencies]", data.Fields)
	}
	hcAssertKeys(t, "item-updated before", dataMap["before"], "title", "dependencies")
	hcAssertKeys(t, "item-updated after", dataMap["after"], "title", "dependencies")
	var beforeTitle, afterTitle string
	if err := json.Unmarshal(data.Before["title"], &beforeTitle); err != nil {
		t.Fatalf("decoding item-updated before title %s: %v", data.Before["title"], err)
	}
	if err := json.Unmarshal(data.After["title"], &afterTitle); err != nil {
		t.Fatalf("decoding item-updated after title %s: %v", data.After["title"], err)
	}
	if beforeTitle != hcOldTitle || afterTitle != hcNewTitle {
		t.Errorf("item-updated title before/after = %q/%q, want %q/%q", beforeTitle, afterTitle, hcOldTitle, hcNewTitle)
	}
	if string(data.After["dependencies"]) == "null" {
		t.Error("item-updated after dependencies is null, want empty array")
	}
	var beforeDeps, afterDeps []DependencySnapshot
	if err := json.Unmarshal(data.Before["dependencies"], &beforeDeps); err != nil {
		t.Fatalf("decoding item-updated before dependencies %s: %v", data.Before["dependencies"], err)
	}
	if err := json.Unmarshal(data.After["dependencies"], &afterDeps); err != nil {
		t.Fatalf("decoding item-updated after dependencies %s: %v", data.After["dependencies"], err)
	}
	wantBefore := []DependencySnapshot{{On: f.unitB, Until: EventStarted, Blocks: StepStart, Reason: hcDepReason}}
	if !slices.Equal(beforeDeps, wantBefore) {
		t.Errorf("item-updated before dependencies = %#v, want %#v", beforeDeps, wantBefore)
	}
	if afterDeps == nil || len(afterDeps) != 0 {
		t.Errorf("item-updated after dependencies = %#v, want empty array", afterDeps)
	}
	if got := strings.TrimSpace(string(data.After["dependencies"])); got != "[]" {
		t.Errorf("item-updated after dependencies JSON = %s, want []", got)
	}
	f.updateData = data

	hcAssertChangeMeta(t, "dependency-met change", changes[1], f.env.project, f.unitA, ChangeDependencyMet, 0, f.env.editor, f.updateAt)
	hcAssertRawChangeMeta(t, "dependency-met ledger_changes row", rawRows[1], f.env.project, f.unitA, ChangeDependencyMet, 0, f.env.editor, f.updateAt)
	hcAssertSameData(t, "dependency-met ledger_changes data", changes[1].Data, json.RawMessage(rawRows[1].Data))
	var depData, depRowData DependencyData
	if err := json.Unmarshal(changes[1].Data, &depData); err != nil {
		t.Fatalf("decoding dependency-met data %s: %v", changes[1].Data, err)
	}
	if err := json.Unmarshal([]byte(rawRows[1].Data), &depRowData); err != nil {
		t.Fatalf("decoding dependency-met ledger_changes data %s: %v", rawRows[1].Data, err)
	}
	if !reflect.DeepEqual(depData, depRowData) {
		t.Errorf("decoded ledger_changes dependency-met data = %#v, want %#v", depRowData, depData)
	}
	if depData.Step != StepStart || depData.CausedByItem != f.unitA || depData.CausedByEvent != "" || depData.Deleted {
		t.Errorf("dependency-met data = %+v, want start caused by item %d with no event", depData, f.unitA)
	}
	if events := hcEventRows(t, f.env.f, f.unitA); len(events) != 1 || events[0].Event != EventCreated {
		t.Errorf("unit A events after update = %+v, want only created", events)
	}
	if count := hcEventCount(t, f.env.f); count != 4 {
		t.Errorf("event count after update = %d, want 4", count)
	}
}

func (f *hcFlow) verifyCreatedSnapshotInChanges() {
	t := f.t
	rawRows := hcRawChanges(t, f.env.f, 0)
	found := false
	for _, row := range rawRows {
		if row.Kind != ChangeEvent || row.ItemID == nil || *row.ItemID != f.unitA {
			continue
		}
		var data EventData
		if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
			t.Fatalf("decoding created ledger_changes data %s: %v", row.Data, err)
		}
		if data.Event != EventCreated {
			continue
		}
		found = true
		if data.Item == nil || data.Item.Title != hcOldTitle || len(data.Item.Dependencies) != 1 ||
			data.Item.Dependencies[0].Reason != hcDepReason {
			t.Errorf("created snapshot in ledger_changes = %#v, want %q waiting for %q", data.Item, hcOldTitle, hcDepReason)
		}
	}
	if !found {
		t.Fatalf("ledger_changes has no created snapshot for item %d", f.unitA)
	}
}

func (f *hcFlow) verifyShowAfterUpdate() {
	t := f.t
	projectRes := f.env.show("architect", map[string]any{})
	projectMap := hcAssertKeys(t, "show project response after update", projectRes.Body, hcShowProjectKeys...)
	hcAssertListItemKeys(t, "show project items after update", projectMap["items"])
	var projectOut ledgerShowOutput
	if err := json.Unmarshal(projectRes.Body, &projectOut); err != nil {
		t.Fatalf("decoding show project response %s: %v", projectRes.Body, err)
	}
	if len(projectOut.Items) != 4 {
		t.Fatalf("show project items after update = %d, want 4", len(projectOut.Items))
	}
	unitARow := hcFindListItem(t, "show project after update", projectOut.Items, f.unitA)
	if unitARow.Title != hcNewTitle || unitARow.Blocked != nil {
		t.Errorf("show project unit A = %+v, want title %q and no blocked dependency", unitARow, hcNewTitle)
	}
	hcAssertInt64Ptr(t, "show project unit A parent", unitARow.Parent, int64(f.task))
	hcAssertStringPtr(t, "show project unit A owner", unitARow.Owner, "architect")
	hcAssertNullString(t, "show project unit A assignee", unitARow.Assignee)
	hcAssertStringPtr(t, "show project unit A issue", unitARow.Issue, "example/app#11")
	workRow := hcFindListItem(t, "show project after update", projectOut.Items, f.work)
	hcAssertInt64Ptr(t, "show project work parent", workRow.Parent, int64(f.unitA))
	hcAssertStringPtr(t, "show project work owner", workRow.Owner, "architect")
	hcAssertNullString(t, "show project work assignee", workRow.Assignee)
	if bytesContain(projectRes.Body, hcOldTitle) || bytesContain(projectRes.Body, hcDepReason) {
		t.Errorf("show project response still mentions old title or removed dependency: %s", projectRes.Body)
	}

	itemRes := f.env.showItem("architect", f.unitA)
	itemMap := hcAssertKeys(t, "show unit A response after update", itemRes.Body, hcShowItemKeys...)
	hcAssertNullRaw(t, "show unit A introduced_by after update", itemMap["introduced_by"])
	hcAssertEmptyArray(t, "show unit A origin_traces after update", itemMap["origin_traces"])
	hcAssertKeys(t, "show unit A item after update", itemMap["item"], hcListItemKeys...)
	hcAssertKeys(t, "show unit A parent after update", itemMap["parent"], hcLedgerItemKeys...)
	hcAssertListItemKeys(t, "show unit A children after update", itemMap["children"])
	hcAssertEmptyArray(t, "show unit A dependencies after update", itemMap["dependencies"])
	hcRequireShowEvents(t, "show unit A events after update", itemMap["events"], EventCreated)
	var itemOut ledgerShowOutput
	if err := json.Unmarshal(itemRes.Body, &itemOut); err != nil {
		t.Fatalf("decoding show unit A response %s: %v", itemRes.Body, err)
	}
	if itemOut.Item.Title != hcNewTitle || itemOut.Item.Parent == nil || ItemID(*itemOut.Item.Parent) != f.task ||
		itemOut.Parent == nil || ItemID(itemOut.Parent.ID) != f.task || itemOut.Parent.Title != "Release task" {
		t.Errorf("show unit A after update = item %+v parent %+v, want title %q parent %d", itemOut.Item, itemOut.Parent, hcNewTitle, f.task)
	}
	if itemOut.StartMet == nil || !*itemOut.StartMet || itemOut.BoardMet == nil || !*itemOut.BoardMet {
		t.Errorf("show unit A met after update = %v/%v, want true/true", itemOut.StartMet, itemOut.BoardMet)
	}
	if len(itemOut.Dependencies) != 0 {
		t.Errorf("show unit A dependencies after update = %+v, want none", itemOut.Dependencies)
	}
	if bytesContain(itemRes.Body, hcOldTitle) || bytesContain(itemRes.Body, hcDepReason) {
		t.Errorf("show unit A response still mentions old title or removed dependency: %s", itemRes.Body)
	}

	workRes := f.env.showItem("architect", f.work)
	workMap := hcAssertKeys(t, "show work response", workRes.Body, hcShowWorkKeys...)
	hcAssertKeys(t, "show work item", workMap["item"], hcListItemKeys...)
	hcAssertKeys(t, "show work parent", workMap["parent"], hcLedgerItemKeys...)
	hcAssertEmptyArray(t, "show work dependencies", workMap["dependencies"])
	hcRequireShowEvents(t, "show work events", workMap["events"], EventCreated)
	var workOut ledgerShowOutput
	if err := json.Unmarshal(workRes.Body, &workOut); err != nil {
		t.Fatalf("decoding show work response %s: %v", workRes.Body, err)
	}
	if workOut.Item.Parent == nil || ItemID(*workOut.Item.Parent) != f.unitA ||
		workOut.Parent == nil || ItemID(workOut.Parent.ID) != f.unitA || workOut.Parent.Title != hcNewTitle {
		t.Errorf("show work item parent = %+v/%+v, want unit %d titled %q", workOut.Item.Parent, workOut.Parent, f.unitA, hcNewTitle)
	}
	hcAssertStringPtr(t, "show work owner", workOut.Item.Owner, "architect")
	hcAssertNullString(t, "show work assignee", workOut.Item.Assignee)
	if bytesContain(workRes.Body, hcOldTitle) || bytesContain(workRes.Body, hcDepReason) {
		t.Errorf("show work response still mentions old title or removed dependency: %s", workRes.Body)
	}

	f.verifyCreatedSnapshotInChanges()
	if count := hcEventCount(t, f.env.f); count != 4 {
		t.Errorf("event count after update shows = %d, want 4", count)
	}
}

func (f *hcFlow) verifyDispatch() {
	t := f.t
	baseline := hcLastSeq(t, f.env.f)
	if baseline != f.createdSeq+2 {
		t.Fatalf("last sequence before dispatch = %d, want %d", baseline, f.createdSeq+2)
	}
	f.env.f.clock.Advance(3 * time.Minute)
	f.dispatchAt = f.env.f.clock.Now()
	recordRes := f.env.call("architect", "record", ledgerRecordInput{
		Items:    []string{strconv.Itoa(int(f.unitA))},
		Event:    EventDispatched,
		Assignee: "engineer-1",
	})
	var recordOut ledgerRecordOutput
	if err := json.Unmarshal(recordRes.Body, &recordOut); err != nil {
		t.Fatalf("decoding ledger.record response %s: %v", recordRes.Body, err)
	}
	if len(recordOut.Records) != 1 {
		t.Fatalf("ledger.record returned %d records, want 1", len(recordOut.Records))
	}
	record := recordOut.Records[0]
	if record.Event != EventDispatched || record.Item.ID != int64(f.unitA) || record.Duplicate ||
		record.EventID == 0 || !record.At.Equal(f.dispatchAt) {
		t.Fatalf("ledger.record result = %+v, want dispatched event for item %d at %v", record, f.unitA, f.dispatchAt)
	}
	f.dispatchEventID = EventID(record.EventID)

	changes := hcChanges(t, f.env.f, baseline)
	rawRows := hcRawChanges(t, f.env.f, baseline)
	if len(changes) != 1 || len(rawRows) != 1 {
		t.Fatalf("changes after dispatch = %d via Changes and %d via ledger_changes, want 1: %+v",
			len(changes), len(rawRows), changes)
	}
	if changes[0].Seq != baseline+1 || rawRows[0].Seq != changes[0].Seq {
		t.Errorf("dispatch change seq = %d and raw row seq = %d, want %d", changes[0].Seq, rawRows[0].Seq, baseline+1)
	}
	hcAssertChangeMeta(t, "dispatched change", changes[0], f.env.project, f.unitA, ChangeEvent, int64(f.dispatchEventID), f.env.architect, f.dispatchAt)
	hcAssertRawChangeMeta(t, "dispatched ledger_changes row", rawRows[0], f.env.project, f.unitA, ChangeEvent, int64(f.dispatchEventID), f.env.architect, f.dispatchAt)
	dataMap := hcAssertKeys(t, "dispatched change data", changes[0].Data, "event", "backfilled")
	var eventName string
	if err := json.Unmarshal(dataMap["event"], &eventName); err != nil {
		t.Fatalf("decoding dispatched change event: %v", err)
	}
	if eventName != string(EventDispatched) {
		t.Errorf("dispatched change event = %q, want %q", eventName, EventDispatched)
	}
	var backfilled bool
	if err := json.Unmarshal(dataMap["backfilled"], &backfilled); err != nil {
		t.Fatalf("decoding dispatched change backfilled: %v", err)
	}
	if backfilled {
		t.Error("dispatched change backfilled = true, want false")
	}
	var eventData EventData
	if err := json.Unmarshal(changes[0].Data, &eventData); err != nil {
		t.Fatalf("decoding dispatched change data %s: %v", changes[0].Data, err)
	}
	if eventData.Event != EventDispatched || eventData.Backfilled || eventData.Item != nil {
		t.Errorf("dispatched change data = %+v, want dispatched without item snapshot", eventData)
	}
	hcAssertSameData(t, "dispatched ledger_changes data", changes[0].Data, json.RawMessage(rawRows[0].Data))
	var rowEventData EventData
	if err := json.Unmarshal([]byte(rawRows[0].Data), &rowEventData); err != nil {
		t.Fatalf("decoding dispatched ledger_changes data %s: %v", rawRows[0].Data, err)
	}
	if !reflect.DeepEqual(rowEventData, eventData) {
		t.Errorf("dispatched ledger_changes data = %+v, want %+v", rowEventData, eventData)
	}

	all := hcChanges(t, f.env.f, f.createdSeq)
	if len(all) != 3 || all[0].Kind != ChangeItemUpdated || all[1].Kind != ChangeDependencyMet || all[2].Kind != ChangeEvent {
		t.Fatalf("changes after create = %+v, want item-updated, dependency-met, event", all)
	}
	itemUpdatedCount := 0
	for _, change := range all {
		if change.Kind != ChangeItemUpdated {
			continue
		}
		itemUpdatedCount++
		var data ItemUpdatedData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding item-updated data %s: %v", change.Data, err)
		}
		for _, side := range []map[string]json.RawMessage{data.Before, data.After} {
			for _, forbidden := range []string{"assignee", "owner", "issue", "parent"} {
				if _, ok := side[forbidden]; ok {
					t.Errorf("item-updated data unexpectedly contains field %q: %s", forbidden, change.Data)
				}
			}
		}
		if !reflect.DeepEqual(data, f.updateData) {
			t.Errorf("item-updated data after dispatch = %#v, want %#v", data, f.updateData)
		}
	}
	if itemUpdatedCount != 1 {
		t.Errorf("item-updated changes = %d, want 1", itemUpdatedCount)
	}

	f.verifyShowAfterDispatch(baseline)
}

func (f *hcFlow) verifyShowAfterDispatch(baseline int64) {
	t := f.t
	projectRes := f.env.show("architect", map[string]any{})
	projectMap := hcAssertKeys(t, "show project response after dispatch", projectRes.Body, hcShowProjectKeys...)
	hcAssertListItemKeys(t, "show project items after dispatch", projectMap["items"])
	var projectOut ledgerShowOutput
	if err := json.Unmarshal(projectRes.Body, &projectOut); err != nil {
		t.Fatalf("decoding show project response %s: %v", projectRes.Body, err)
	}
	if len(projectOut.Items) != 4 {
		t.Fatalf("show project items after dispatch = %d, want 4", len(projectOut.Items))
	}
	unitARow := hcFindListItem(t, "show project after dispatch", projectOut.Items, f.unitA)
	if unitARow.Title != hcNewTitle || unitARow.Status != EventDispatched.Label() || unitARow.Blocked != nil {
		t.Errorf("show project unit A after dispatch = %+v, want title %q dispatched without blocked", unitARow, hcNewTitle)
	}
	hcAssertInt64Ptr(t, "show project unit A parent after dispatch", unitARow.Parent, int64(f.task))
	hcAssertStringPtr(t, "show project unit A owner after dispatch", unitARow.Owner, "architect")
	hcAssertStringPtr(t, "show project unit A assignee after dispatch", unitARow.Assignee, "engineer-1")
	workRow := hcFindListItem(t, "show project after dispatch", projectOut.Items, f.work)
	hcAssertInt64Ptr(t, "show project work parent after dispatch", workRow.Parent, int64(f.unitA))
	hcAssertStringPtr(t, "show project work owner after dispatch", workRow.Owner, "architect")
	hcAssertStringPtr(t, "show project work assignee after dispatch", workRow.Assignee, "engineer-1")
	unitBRow := hcFindListItem(t, "show project after dispatch", projectOut.Items, f.unitB)
	hcAssertNullString(t, "show project unit B assignee after dispatch", unitBRow.Assignee)
	if bytesContain(projectRes.Body, hcOldTitle) || bytesContain(projectRes.Body, hcDepReason) {
		t.Errorf("show project response after dispatch still mentions old title or removed dependency: %s", projectRes.Body)
	}

	itemRes := f.env.showItem("architect", f.unitA)
	itemMap := hcAssertKeys(t, "show unit A response after dispatch", itemRes.Body, hcShowItemKeys...)
	hcAssertNullRaw(t, "show unit A introduced_by after dispatch", itemMap["introduced_by"])
	hcAssertEmptyArray(t, "show unit A origin_traces after dispatch", itemMap["origin_traces"])
	hcAssertKeys(t, "show unit A item after dispatch", itemMap["item"], hcListItemKeys...)
	hcAssertEmptyArray(t, "show unit A dependencies after dispatch", itemMap["dependencies"])
	events := hcRequireShowEvents(t, "show unit A events after dispatch", itemMap["events"], EventCreated, EventDispatched)
	if !events[0].At.Equal(f.createAt) || events[0].By != "architect" || events[0].Backfilled ||
		events[0].Assignee != nil || events[0].Deleted != nil {
		t.Errorf("show unit A created event after dispatch = %+v, want unchanged created at %v", events[0], f.createAt)
	}
	if events[1].ID != int64(f.dispatchEventID) || !events[1].At.Equal(f.dispatchAt) || events[1].By != "architect" || events[1].Backfilled {
		t.Errorf("show unit A dispatched event = %+v, want event %d at %v by architect", events[1], f.dispatchEventID, f.dispatchAt)
	}
	hcAssertStringPtr(t, "show unit A dispatched event assignee", events[1].Assignee, "engineer-1")
	var itemOut ledgerShowOutput
	if err := json.Unmarshal(itemRes.Body, &itemOut); err != nil {
		t.Fatalf("decoding show unit A response %s: %v", itemRes.Body, err)
	}
	if itemOut.Item.Title != hcNewTitle || itemOut.Item.Status != EventDispatched.Label() ||
		itemOut.Item.Parent == nil || ItemID(*itemOut.Item.Parent) != f.task || itemOut.Item.Blocked != nil {
		t.Errorf("show unit A item after dispatch = %+v, want title %q dispatched with parent %d", itemOut.Item, hcNewTitle, f.task)
	}
	hcAssertStringPtr(t, "show unit A owner after dispatch", itemOut.Item.Owner, "architect")
	hcAssertStringPtr(t, "show unit A assignee after dispatch", itemOut.Item.Assignee, "engineer-1")
	if itemOut.StartMet == nil || !*itemOut.StartMet || itemOut.BoardMet == nil || !*itemOut.BoardMet {
		t.Errorf("show unit A met after dispatch = %v/%v, want true/true", itemOut.StartMet, itemOut.BoardMet)
	}
	if bytesContain(itemRes.Body, hcOldTitle) || bytesContain(itemRes.Body, hcDepReason) {
		t.Errorf("show unit A response after dispatch still mentions old title or removed dependency: %s", itemRes.Body)
	}

	workRes := f.env.showItem("architect", f.work)
	workMap := hcAssertKeys(t, "show work response after dispatch", workRes.Body, hcShowWorkKeys...)
	hcAssertKeys(t, "show work item after dispatch", workMap["item"], hcListItemKeys...)
	hcAssertKeys(t, "show work parent after dispatch", workMap["parent"], hcLedgerItemKeys...)
	hcRequireShowEvents(t, "show work events after dispatch", workMap["events"], EventCreated)
	var workOut ledgerShowOutput
	if err := json.Unmarshal(workRes.Body, &workOut); err != nil {
		t.Fatalf("decoding show work response %s: %v", workRes.Body, err)
	}
	if workOut.Item.Parent == nil || ItemID(*workOut.Item.Parent) != f.unitA ||
		workOut.Parent == nil || ItemID(workOut.Parent.ID) != f.unitA || workOut.Parent.Title != hcNewTitle {
		t.Errorf("show work item after dispatch = %+v parent %+v, want unit %d titled %q", workOut.Item, workOut.Parent, f.unitA, hcNewTitle)
	}
	hcAssertStringPtr(t, "show work owner after dispatch", workOut.Item.Owner, "architect")
	hcAssertStringPtr(t, "show work assignee after dispatch", workOut.Item.Assignee, "engineer-1")
	if bytesContain(workRes.Body, hcOldTitle) || bytesContain(workRes.Body, hcDepReason) {
		t.Errorf("show work response after dispatch still mentions old title or removed dependency: %s", workRes.Body)
	}

	if rows := hcEventRows(t, f.env.f, f.unitA); len(rows) != 2 || rows[0].Event != EventCreated || rows[1].Event != EventDispatched {
		t.Errorf("unit A event rows after dispatch = %+v, want created then dispatched", rows)
	}
	if count := hcEventCount(t, f.env.f); count != 5 {
		t.Errorf("event count after dispatch = %d, want 5", count)
	}
	if seq := hcLastSeq(t, f.env.f); seq != baseline+1 {
		t.Errorf("last sequence after dispatch = %d, want %d", seq, baseline+1)
	}
	f.verifyCreatedSnapshotInChanges()
}

func bytesContain(raw json.RawMessage, want string) bool {
	return strings.Contains(string(raw), want)
}

// TestHistoryContract exercises the ledger create, update, show, record, Changes and ledger_changes contract.
func TestHistoryContract(t *testing.T) {
	t.Parallel()
	flow := hcNewFlow(t)
	flow.verifyCreatedChanges()
	flow.verifyShowBeforeUpdate()
	flow.verifyUpdate()
	flow.verifyShowAfterUpdate()
	flow.verifyDispatch()
}
