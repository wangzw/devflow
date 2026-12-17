package ledger

import (
	"encoding/json"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func historyCreatedChangesAfter(t *testing.T, f *fixture, after int64) []Change {
	t.Helper()
	var out []Change
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		out, err = f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		t.Fatalf("loading changes: %v", err)
	}
	return out
}

// TestHistoryCreatedSnapshotBatch checks a batch create records each item's created snapshot with resolved parents, own sorted dependencies and inherited owner, and a resend adds no change.
func TestHistoryCreatedSnapshotBatch(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	otherUnit := createSeedItem(t, e.f, itemRow{
		ProjectID: e.other,
		Kind:      KindUnit,
		Title:     "Other unit",
		Issue:     createInt(20),
	})
	input := ledgerCreateInput{Items: []ledgerCreateItemInput{
		{Kind: "task", Title: "Task", Issue: createInt(10)},
		{
			Kind:   "unit",
			Title:  "Unit A",
			Parent: createString("#10"),
			Issue:  createInt(11),
			DependsOn: createDeps(
				ledgerDependencyInput{On: "#12", Until: "completed", Blocks: "start", Reason: "wait for unit B"},
				ledgerDependencyInput{On: "#12", Until: "started", Blocks: "board", Reason: "board on unit B start"},
				ledgerDependencyInput{On: "other/lib#20", Until: "completed", Blocks: "board", Reason: "cross project wait"},
			),
		},
		{Kind: "unit", Title: "Unit B", Issue: createInt(12)},
		{
			Kind:   "work-item",
			Title:  "Work",
			Parent: createString("#11"),
			DependsOn: createDeps(
				ledgerDependencyInput{On: "#12", Until: "started", Blocks: "start", Reason: "work waits for unit B start"},
				ledgerDependencyInput{On: "#12", Until: "completed", Blocks: "start", Reason: "work waits for unit B"},
			),
		},
		{Kind: "unit", Title: "Loose unit"},
	}}
	out, _ := e.ok("architect", input)
	if len(out.Items) != 5 {
		t.Fatalf("created %d items, want 5", len(out.Items))
	}
	taskID := out.Items[0].ID
	unitAID := out.Items[1].ID
	unitBID := out.Items[2].ID
	workID := out.Items[3].ID
	looseID := out.Items[4].ID
	wantIDs := []ItemID{taskID, unitAID, unitBID, workID, looseID}

	at := e.f.clock.Now()
	owner := e.architect
	issue10, issue11, issue12 := 10, 11, 12
	wantItems := []ItemSnapshot{
		{
			Kind:         KindTask,
			Title:        "Task",
			Issue:        &issue10,
			Owner:        &owner,
			Dependencies: []DependencySnapshot{},
		},
		{
			Kind:   KindUnit,
			Title:  "Unit A",
			Parent: &taskID,
			Issue:  &issue11,
			Owner:  &owner,
			Dependencies: []DependencySnapshot{
				{On: otherUnit, Until: EventCompleted, Blocks: StepBoard, Reason: "cross project wait"},
				{On: unitBID, Until: EventCompleted, Blocks: StepStart, Reason: "wait for unit B"},
				{On: unitBID, Until: EventStarted, Blocks: StepBoard, Reason: "board on unit B start"},
			},
		},
		{
			Kind:         KindUnit,
			Title:        "Unit B",
			Issue:        &issue12,
			Owner:        &owner,
			Dependencies: []DependencySnapshot{},
		},
		{
			Kind:   KindWorkItem,
			Title:  "Work",
			Parent: &unitAID,
			Owner:  &owner,
			Dependencies: []DependencySnapshot{
				{On: unitBID, Until: EventCompleted, Blocks: StepStart, Reason: "work waits for unit B"},
				{On: unitBID, Until: EventStarted, Blocks: StepStart, Reason: "work waits for unit B start"},
			},
		},
		{
			Kind:         KindUnit,
			Title:        "Loose unit",
			Owner:        &owner,
			Dependencies: []DependencySnapshot{},
		},
	}

	changes := e.changes()
	if len(changes) != len(wantItems) {
		t.Fatalf("changes = %d, want %d: %+v", len(changes), len(wantItems), changes)
	}
	var rawRows []struct {
		Data string
	}
	if err := e.f.db.Raw("SELECT data FROM ledger_changes ORDER BY seq ASC").Scan(&rawRows).Error; err != nil {
		t.Fatalf("querying ledger_changes: %v", err)
	}
	if len(rawRows) != len(changes) {
		t.Fatalf("ledger_changes rows = %d, want %d", len(rawRows), len(changes))
	}

	for i, change := range changes {
		if change.Kind != ChangeEvent || change.Item != wantIDs[i] || change.Project != e.project ||
			change.By != owner || !change.At.Equal(at) || change.Ref == 0 {
			t.Errorf("change %d = %+v, want created event for item %d by %d at %v",
				i, change, wantIDs[i], owner, at)
		}
		var data EventData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding change %d data %s: %v", i, change.Data, err)
		}
		if data.Event != EventCreated || data.Backfilled {
			t.Errorf("change %d data = {event:%s backfilled:%t}, want created and not backfilled",
				i, data.Event, data.Backfilled)
		}
		if data.Item == nil {
			t.Fatalf("change %d item snapshot is nil", i)
		}
		if !reflect.DeepEqual(*data.Item, wantItems[i]) {
			t.Errorf("change %d item = %#v, want %#v", i, *data.Item, wantItems[i])
		}
		if data.Item.Owner == nil || *data.Item.Owner != owner {
			t.Errorf("change %d item owner = %v, want %d", i, data.Item.Owner, owner)
		}
		if got := e.item(wantIDs[i]).Owner; got != owner {
			t.Errorf("item %d owner read back = %d, want %d", wantIDs[i], got, owner)
		}

		var rawData EventData
		if err := json.Unmarshal([]byte(rawRows[i].Data), &rawData); err != nil {
			t.Fatalf("decoding ledger_changes row %d data %s: %v", i, rawRows[i].Data, err)
		}
		if !reflect.DeepEqual(rawData, data) {
			t.Errorf("ledger_changes row %d data = %#v, want %#v", i, rawData, data)
		}
		var rawMap, changeMap map[string]any
		if err := json.Unmarshal([]byte(rawRows[i].Data), &rawMap); err != nil {
			t.Fatalf("decoding ledger_changes row %d json: %v", i, err)
		}
		if err := json.Unmarshal(change.Data, &changeMap); err != nil {
			t.Fatalf("decoding change %d json: %v", i, err)
		}
		if !reflect.DeepEqual(rawMap, changeMap) {
			t.Errorf("ledger_changes row %d json = %#v, want %#v", i, rawMap, changeMap)
		}
		rawItem, ok := rawMap["item"].(map[string]any)
		if !ok {
			t.Errorf("ledger_changes row %d item = %#v, want object", i, rawMap["item"])
			continue
		}
		deps, ok := rawItem["dependencies"].([]any)
		if !ok || len(deps) != len(wantItems[i].Dependencies) {
			t.Errorf("ledger_changes row %d dependencies = %#v, want array of %d",
				i, rawItem["dependencies"], len(wantItems[i].Dependencies))
		}
	}

	seqBefore := e.lastSeq()
	changesBefore := len(changes)
	var eventCountBefore int64
	if err := e.f.db.Raw("SELECT COUNT(*) FROM events").Scan(&eventCountBefore).Error; err != nil {
		t.Fatalf("counting events before resend: %v", err)
	}
	again, _ := e.ok("architect", input)
	if len(again.Items) != len(wantIDs) {
		t.Fatalf("resend returned %d items, want %d", len(again.Items), len(wantIDs))
	}
	for i := range again.Items {
		if !again.Items[i].Duplicate || again.Items[i].ID != wantIDs[i] {
			t.Errorf("resend item %d = %+v, want duplicate of %d", i, again.Items[i], wantIDs[i])
		}
	}
	if got := e.lastSeq(); got != seqBefore {
		t.Errorf("resend last sequence = %d, want %d", got, seqBefore)
	}
	if got := len(e.changes()); got != changesBefore {
		t.Errorf("resend changes = %d, want %d", got, changesBefore)
	}
	var changeCount, eventCount int64
	if err := e.f.db.Raw("SELECT COUNT(*) FROM ledger_changes").Scan(&changeCount).Error; err != nil {
		t.Fatalf("counting ledger_changes: %v", err)
	}
	if int(changeCount) != changesBefore {
		t.Errorf("ledger_changes rows after resend = %d, want %d", changeCount, changesBefore)
	}
	if err := e.f.db.Raw("SELECT COUNT(*) FROM events").Scan(&eventCount).Error; err != nil {
		t.Fatalf("counting events after resend: %v", err)
	}
	if eventCount != eventCountBefore {
		t.Errorf("event rows after resend = %d, want %d", eventCount, eventCountBefore)
	}
}

// TestHistoryCreatedSnapshotFixtureEvents checks fixture-recorded created events carry item snapshots with only the item's own dependencies and unit owner, while non-created events omit item.
func TestHistoryCreatedSnapshotFixtureEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	owner := f.sessions.add("owner", project)
	unit := itemRow{ProjectID: project, Kind: KindUnit, Title: "Unit", Owner: &owner}
	if err := f.db.Create(&unit).Error; err != nil {
		t.Fatalf("creating unit: %v", err)
	}
	waiter := itemRow{ProjectID: project, Kind: KindUnit, Title: "Waiter"}
	if err := f.db.Create(&waiter).Error; err != nil {
		t.Fatalf("creating waiter: %v", err)
	}
	work := itemRow{ProjectID: project, Kind: KindWorkItem, Title: "Work", Parent: &unit.ID}
	if err := f.db.Create(&work).Error; err != nil {
		t.Fatalf("creating work item: %v", err)
	}
	orphan := itemRow{ProjectID: project, Kind: KindUnit, Title: "Orphan"}
	if err := f.db.Create(&orphan).Error; err != nil {
		t.Fatalf("creating orphan: %v", err)
	}
	deps := []dependencyRow{
		{ItemID: waiter.ID, DependsOn: unit.ID, Until: EventStarted, Blocks: StepStart, Reason: "wait for unit"},
		{ItemID: work.ID, DependsOn: waiter.ID, Until: EventStarted, Blocks: StepStart, Reason: "work waits"},
	}
	if err := f.db.Create(&deps).Error; err != nil {
		t.Fatalf("creating dependencies: %v", err)
	}

	f.event(t, "", newEvent{Item: unit.ID, Event: EventCreated})
	f.event(t, "", newEvent{Item: work.ID, Event: EventCreated})
	f.event(t, "", newEvent{Item: orphan.ID, Event: EventCreated})

	changes := historyCreatedChangesAfter(t, f, 0)
	if len(changes) != 3 {
		t.Fatalf("changes = %d, want 3: %+v", len(changes), changes)
	}
	wantItems := []ItemSnapshot{
		{
			Kind:         KindUnit,
			Title:        "Unit",
			Owner:        &owner,
			Dependencies: []DependencySnapshot{},
		},
		{
			Kind:   KindWorkItem,
			Title:  "Work",
			Parent: &unit.ID,
			Owner:  &owner,
			Dependencies: []DependencySnapshot{
				{On: waiter.ID, Until: EventStarted, Blocks: StepStart, Reason: "work waits"},
			},
		},
		{
			Kind:         KindUnit,
			Title:        "Orphan",
			Dependencies: []DependencySnapshot{},
		},
	}
	wantIDs := []ItemID{unit.ID, work.ID, orphan.ID}
	for i, change := range changes {
		if change.Kind != ChangeEvent || change.Item != wantIDs[i] {
			t.Errorf("change %d = %+v, want created event for item %d", i, change, wantIDs[i])
		}
		var data EventData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decoding change %d data %s: %v", i, change.Data, err)
		}
		if data.Event != EventCreated || data.Backfilled {
			t.Errorf("change %d data = {event:%s backfilled:%t}, want created and not backfilled",
				i, data.Event, data.Backfilled)
		}
		if data.Item == nil {
			t.Fatalf("change %d item snapshot is nil", i)
		}
		if !reflect.DeepEqual(*data.Item, wantItems[i]) {
			t.Errorf("change %d item = %#v, want %#v", i, *data.Item, wantItems[i])
		}
	}
	rawUnit := changes[0].Data
	var unitData EventData
	if err := json.Unmarshal(rawUnit, &unitData); err != nil {
		t.Fatalf("decoding unit change data: %v", err)
	}
	if unitData.Item == nil || len(unitData.Item.Dependencies) != 0 {
		t.Errorf("unit snapshot dependencies = %#v, want empty; waiter's dependency must not be included",
			unitData.Item)
	}

	base := changes[len(changes)-1].Seq
	f.event(t, "", newEvent{Item: unit.ID, Event: EventStarted})
	var started *Change
	for _, change := range historyCreatedChangesAfter(t, f, base) {
		if change.Kind == ChangeEvent && change.Item == unit.ID {
			c := change
			started = &c
			break
		}
	}
	if started == nil {
		t.Fatalf("started event change not found after sequence %d", base)
	}
	var startedData EventData
	if err := json.Unmarshal(started.Data, &startedData); err != nil {
		t.Fatalf("decoding started change data %s: %v", started.Data, err)
	}
	if startedData.Event != EventStarted || startedData.Item != nil {
		t.Errorf("started data = %+v, want started without item snapshot", startedData)
	}
	var startedMap map[string]any
	if err := json.Unmarshal(started.Data, &startedMap); err != nil {
		t.Fatalf("decoding started change json: %v", err)
	}
	if _, ok := startedMap["item"]; ok {
		t.Errorf("started change data %s has item key", started.Data)
	}
}

// TestHistoryCreatedSnapshotRollback checks a failed create batch leaves no created snapshot, change, event or item rows.
func TestHistoryCreatedSnapshotRollback(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t)
	before := dbtest.Dump(t, e.f.db)
	input := ledgerCreateInput{Items: []ledgerCreateItemInput{
		{
			Kind: "unit", Title: "Unit A", Issue: createInt(70),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#71", Until: "started", Blocks: "start", Reason: "wait for unit B",
			}),
		},
		{
			Kind: "unit", Title: "Unit B", Issue: createInt(71),
			DependsOn: createDeps(ledgerDependencyInput{
				On: "#70", Until: "started", Blocks: "start", Reason: "wait for unit A",
			}),
		},
	}}
	e.fail("architect", input, apperr.DependencyCycle)
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("failed batch changed the database")
	}
	if rows := createItemRows(t, e.f); len(rows) != 0 {
		t.Errorf("failed batch left %d item rows", len(rows))
	}
	if changes := e.changes(); len(changes) != 0 {
		t.Errorf("failed batch wrote changes: %+v", changes)
	}
	var rawRows []struct {
		Data string
	}
	if err := e.f.db.Raw("SELECT data FROM ledger_changes ORDER BY seq ASC").Scan(&rawRows).Error; err != nil {
		t.Fatalf("querying ledger_changes: %v", err)
	}
	if len(rawRows) != 0 {
		t.Errorf("failed batch left %d ledger_changes rows", len(rawRows))
	}
	var eventCount int64
	if err := e.f.db.Raw("SELECT COUNT(*) FROM events").Scan(&eventCount).Error; err != nil {
		t.Fatalf("counting events: %v", err)
	}
	if eventCount != 0 {
		t.Errorf("failed batch left %d event rows", eventCount)
	}
}
