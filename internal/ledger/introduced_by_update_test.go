package ledger

import (
	"encoding/json"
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
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func ibuSeedOrigin(t *testing.T, e *utEnv, item ItemID, value introducedByValue, at time.Time, by session.SessionID) {
	t.Helper()
	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return insertIntroducedBy(tx, item, value, at, by)
	})
	if err != nil {
		t.Fatalf("seeding origin for item %d: %v", item, err)
	}
}

func ibuRequireIntroSnapshots(t *testing.T, data ItemUpdatedData, before, after *ibTestSnapshot) {
	t.Helper()
	beforeRaw, ok := data.Before["introduced_by"]
	if !ok {
		t.Errorf("before is missing introduced_by")
	} else if before == nil {
		ibTestRequireNull(t, "before introduced_by", beforeRaw)
	} else {
		ibTestRequireSnapshot(t, "before introduced_by", beforeRaw, *before)
	}
	afterRaw, ok := data.After["introduced_by"]
	if !ok {
		t.Errorf("after is missing introduced_by")
	} else if after == nil {
		ibTestRequireNull(t, "after introduced_by", afterRaw)
	} else {
		ibTestRequireSnapshot(t, "after introduced_by", afterRaw, *after)
	}
}

func ibuHistory(t *testing.T, e *utEnv, item ItemID) []ibTestSnapshot {
	t.Helper()
	var raws []json.RawMessage
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		raws, readErr = introducedByHistory(tx, item)
		return readErr
	})
	if err != nil {
		t.Fatalf("introducedByHistory(%d): %v", item, err)
	}
	out := make([]ibTestSnapshot, 0, len(raws))
	for _, raw := range raws {
		snapshot, _ := ibTestSnapshotRaw(t, raw)
		out = append(out, snapshot)
	}
	return out
}

func ibuItem(t *testing.T, e *utEnv, id ItemID) Item {
	t.Helper()
	var item Item
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		item, readErr = e.f.svc.Get(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("loading item %d: %v", id, err)
	}
	return item
}

// TestIntroducedByUpdateAfterEnd checks an ended unit accepts changing unknown
// introduced_by to a unit and keeps the before and after snapshots.
func TestIntroducedByUpdateAfterEnd(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("architect-a")
	createdAt := e.f.clock.Now()
	unit12 := e.item(KindUnit, 0, "Unit 12", 12)
	createRes := e.f.call(t, "architect-a", "create", map[string]any{
		"items": []map[string]any{{
			"kind": "unit", "title": "Unit 71", "issue": 71,
			"introduced_by": map[string]any{"unknown": "日志不全"},
		}},
	})
	if createRes.Status != http.StatusOK {
		t.Fatalf("create status = %d code = %q body = %s", createRes.Status, createRes.Code, createRes.Body)
	}
	var created createWireOutput
	if err := json.Unmarshal(createRes.Body, &created); err != nil {
		t.Fatalf("decoding create: %v", err)
	}
	unit71 := ItemID(created.Items[0].ID)
	e.event(unit71, newEvent{Item: unit71, Event: EventCompleted})
	if !ibuItem(t, e, unit71).Ended {
		t.Fatal("unit 71 did not end")
	}
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Hour)
	at := e.f.clock.Now()

	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":          strconv.Itoa(int(unit71)),
		"introduced_by": map[string]any{"items": []string{"#12"}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after update = %d, want 1: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit71, sid, at)
	data := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	beforeSnap := &ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: createdAt, By: sid}
	afterSnap := &ibTestSnapshot{Items: []ItemID{unit12}, Unknown: "", At: at, By: sid}
	ibuRequireIntroSnapshots(t, data, beforeSnap, afterSnap)
	ibTestRequireOrigin(t, e.f, unit71, DefectOrigin{
		Items: []ItemID{unit12}, Unknown: "", At: at, By: sid,
	})
	history := ibuHistory(t, e, unit71)
	if len(history) != 1 || !reflect.DeepEqual(history[0], *beforeSnap) {
		t.Errorf("history = %+v, want [%+v]", history, *beforeSnap)
	}
}

// TestIntroducedByUpdateValidation checks invalid introduced_by updates return
// the right error and leave the ledger and existing origin unchanged.
func TestIntroducedByUpdateValidation(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("architect-a")
	other := e.f.external.addProject("example/lib")
	task := e.item(KindTask, 0, "Task 9", 9)
	unit70 := e.item(KindUnit, 0, "Unit 70", 70)
	unit15 := e.item(KindUnit, 0, "Unit 15", 15)
	e.itemIn(other, KindUnit, 0, "Other unit", 8)
	work := e.item(KindWorkItem, unit70, "Work item 41", 0)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit70, introducedByValue{items: []ItemID{}, unknown: "日志不全"}, seedAt, sid)
	baseline := e.lastSeq()

	cases := []struct {
		name    string
		item    ItemID
		args    map[string]any
		want    apperr.Code
		details []string
	}{
		{
			name: "task owner", item: task,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unit15))}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "unit", "Task 9"},
		},
		{
			name: "task owner unknown", item: task,
			args:    map[string]any{"introduced_by": map[string]any{"unknown": "日志不全"}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "unit"},
		},
		{
			name: "work item owner", item: work,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unit15))}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "unit", "Work item 41"},
		},
		{
			name: "non-unit target by ID", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(task))}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "not a unit", "Task 9"},
		},
		{
			name: "non-unit target by issue", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"#9"}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "not a unit"},
		},
		{
			name: "work item target", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(work))}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "not a unit", "Work item 41"},
		},
		{
			name: "self by ID", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unit70))}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "itself"},
		},
		{
			name: "self by issue", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"#70"}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "itself"},
		},
		{
			name: "both items and unknown", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"#15"}, "unknown": "日志不全"}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "both"},
		},
		{
			name: "cannot remove empty object", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "items", "unknown"},
		},
		{
			name: "cannot remove empty items", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{}, "unknown": ""}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "items", "unknown"},
		},
		{
			name: "cannot remove whitespace unknown", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"unknown": " \t\n "}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by", "items", "unknown"},
		},
		{
			name: "missing item ID", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"#15", "999999"}}},
			want:    apperr.NotFound,
			details: []string{"introduced_by.items[1]", "999999"},
		},
		{
			name: "missing issue", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"#999"}}},
			want:    apperr.NotRecorded,
			details: []string{"introduced_by.items[0]", "#999"},
		},
		{
			name: "unknown project", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"missing/lib#1"}}},
			want:    apperr.UnknownProject,
			details: []string{"introduced_by.items[0]", "missing/lib"},
		},
		{
			name: "malformed reference", item: unit70,
			args:    map[string]any{"introduced_by": map[string]any{"items": []string{"not-a-ref"}}},
			want:    apperr.InvalidArgument,
			details: []string{"introduced_by.items[0]", "item reference"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"item": strconv.Itoa(int(tc.item))}
			for key, value := range tc.args {
				args[key] = value
			}
			before := dbtest.Dump(t, e.f.db)
			res := e.update("architect-a", args)
			detail := utRequireError(t, res, tc.want)
			for _, part := range tc.details {
				if !strings.Contains(detail, part) {
					t.Errorf("detail = %q, does not contain %q", detail, part)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("failed update changed the database")
			}
			if seq := e.lastSeq(); seq != baseline {
				t.Errorf("failed update changed last sequence to %d, want %d", seq, baseline)
			}
		})
	}

	t.Run("nested unknown field", func(t *testing.T) {
		before := dbtest.Dump(t, e.f.db)
		res := e.f.call(t, "architect-a", "update", json.RawMessage(
			`{"item":"`+strconv.Itoa(int(unit70))+`","introduced_by":{"items":["15"],"extra":true}}`))
		utRequireError(t, res, apperr.InvalidArgument)
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("nested unknown field update changed the database")
		}
	})
}

// TestIntroducedByUpdateHistoryChain checks registration from none, repeated
// replacements, the chained before/after snapshots, and reverting old content.
func TestIntroducedByUpdateHistoryChain(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sidA := e.session("architect-a")
	sidB := e.session("architect-b")
	unit := e.item(KindUnit, 0, "History unit", 70)
	unit12 := e.item(KindUnit, 0, "Unit 12", 12)
	baseline := e.lastSeq()
	at1 := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}))
	e.f.clock.Advance(time.Hour)
	at2 := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#12"}},
	}))
	e.f.clock.Advance(time.Hour)
	at3 := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}))

	created := e.changes(baseline)
	if len(created) != 3 {
		t.Fatalf("changes = %d, want 3: %+v", len(created), created)
	}
	snap1 := ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at1, By: sidA}
	snap2 := ibTestSnapshot{Items: []ItemID{unit12}, Unknown: "", At: at2, By: sidB}
	snap3 := ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at3, By: sidA}
	data1 := huRequireUpdated(t, created[0], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, data1, nil, &snap1)
	data2 := huRequireUpdated(t, created[1], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, data2, &snap1, &snap2)
	data3 := huRequireUpdated(t, created[2], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, data3, &snap2, &snap3)

	history := ibuHistory(t, e, unit)
	if len(history) != 2 || !reflect.DeepEqual(history[0], snap1) || !reflect.DeepEqual(history[1], snap2) {
		t.Errorf("history = %+v, want [%+v %+v]", history, snap1, snap2)
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: at3, By: sidA,
	})
	for i := 1; i < len(created); i++ {
		prev := utDecodeItemUpdated(t, created[i-1])
		next := utDecodeItemUpdated(t, created[i])
		prevAfter, _ := ibTestSnapshotRaw(t, prev.After["introduced_by"])
		nextBefore, _ := ibTestSnapshotRaw(t, next.Before["introduced_by"])
		if !reflect.DeepEqual(prevAfter, nextBefore) {
			t.Errorf("change %d after = %+v, change %d before = %+v; want equal", i-1, prevAfter, i, nextBefore)
		}
	}
}

// TestIntroducedByUpdateOtherFields checks changing other fields without
// introduced_by, or passing the current introduced_by, leaves origin history unchanged.
func TestIntroducedByUpdateOtherFields(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sidA := e.session("architect-a")
	e.session("architect-b")
	unit := e.item(KindUnit, 0, "Unit", 70)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{}, unknown: "日志不全"}, seedAt, sidA)
	baseline := e.lastSeq()
	sameDump := dbtest.Dump(t, e.f.db)
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}))
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("same introduced_by append changes up to %d, want %d", seq, baseline)
	}
	if after := dbtest.Dump(t, e.f.db); after != sameDump {
		t.Errorf("same introduced_by changed the database")
	}
	e.f.clock.Advance(time.Hour)

	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"title": "Renamed",
	}))
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after title update = %d, want 1: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"title"})
	huRequireValue(t, data, "title", "Unit", "Renamed")
	if _, ok := data.Before["introduced_by"]; ok {
		t.Errorf("before unexpectedly contains introduced_by")
	}
	if _, ok := data.After["introduced_by"]; ok {
		t.Errorf("after unexpectedly contains introduced_by")
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: seedAt, By: sidA,
	})
	if history := ibuHistory(t, e, unit); len(history) != 0 {
		t.Errorf("history after unrelated title change = %+v, want none", history)
	}

	baseline = e.lastSeq()
	e.f.clock.Advance(time.Hour)
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"title":         "Renamed again",
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}))
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after unchanged introduced_by = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"title"})
	if _, ok := data.Before["introduced_by"]; ok {
		t.Errorf("unchanged before unexpectedly contains introduced_by")
	}
	if _, ok := data.After["introduced_by"]; ok {
		t.Errorf("unchanged after unexpectedly contains introduced_by")
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: seedAt, By: sidA,
	})
	if history := ibuHistory(t, e, unit); len(history) != 0 {
		t.Errorf("history after unchanged introduced_by = %+v, want none", history)
	}
}

// TestIntroducedByUpdateNullAndOmit checks null and omitted introduced_by are
// the same no-op on units and tasks and leave the database unchanged.
func TestIntroducedByUpdateNullAndOmit(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "Unit", 70)
	plain := e.item(KindUnit, 0, "Plain unit", 71)
	task := e.item(KindTask, 0, "Task", 9)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{}, unknown: "日志不全"}, seedAt, sid)
	baseline := e.lastSeq()
	before := dbtest.Dump(t, e.f.db)

	calls := []struct {
		name string
		args any
	}{
		{name: "unit null", args: map[string]any{"item": strconv.Itoa(int(unit)), "introduced_by": nil}},
		{name: "unit omit", args: map[string]any{"item": strconv.Itoa(int(unit))}},
		{name: "plain null", args: map[string]any{"item": strconv.Itoa(int(plain)), "introduced_by": nil}},
		{name: "task null", args: map[string]any{"item": strconv.Itoa(int(task)), "introduced_by": nil}},
	}
	for _, tc := range calls {
		res := e.update("architect-a", tc.args)
		if res.Status != http.StatusOK {
			t.Errorf("%s: status = %d code = %q body = %s, want 200", tc.name, res.Status, res.Code, res.Body)
		}
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("null or omitted introduced_by changed the database")
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("last sequence = %d, want %d", seq, baseline)
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: seedAt, By: sid,
	})
}

// TestIntroducedByUpdateCombinedFields checks a combined update has one
// item-updated with the fixed field order, partial keys, and dependency and
// children-ended changes after it.
func TestIntroducedByUpdateCombinedFields(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	taskA := e.item(KindTask, 0, "Task A", 0)
	taskB := e.item(KindTask, 0, "Task B", 0)
	endedSibling := e.item(KindUnit, taskA, "Ended sibling", 0)
	e.event(endedSibling, newEvent{Item: endedSibling, Event: EventCompleted})
	active := e.item(KindUnit, taskA, "Old title", 5)
	target := e.item(KindUnit, 0, "Target unit", 12)
	huSetOwner(t, e, active, ownerA)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, active, introducedByValue{items: []ItemID{}, unknown: "日志不全"}, seedAt, ownerA)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Hour)
	at := e.f.clock.Now()

	res := e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(active)),
		"title":  "New title",
		"issue":  6,
		"parent": strconv.Itoa(int(taskB)),
		"owner":  "architect-b",
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
		}},
		"introduced_by": map[string]any{"items": []string{"#12"}},
	})
	utDecodeItem(t, res)
	changes := e.changes(baseline)
	if len(changes) != 3 {
		t.Fatalf("changes after combined update = %d, want 3: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, active, ownerA, at)
	wantFields := []string{"title", "issue", "parent", "owner", "dependencies", "introduced_by"}
	data := huRequireUpdated(t, changes[0], wantFields)
	huRequireValue(t, data, "title", "Old title", "New title")
	huRequireValue(t, data, "issue", 5, 6)
	huRequireValue(t, data, "parent", int64(taskA), int64(taskB))
	huRequireValue(t, data, "owner", ownerA, ownerB)
	huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
		{On: target, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
	})
	ibuRequireIntroSnapshots(t,
		data,
		&ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: seedAt, By: ownerA},
		&ibTestSnapshot{Items: []ItemID{target}, Unknown: "", At: at, By: ownerA},
	)
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != active || changes[1].Seq <= changes[0].Seq {
		t.Errorf("second change = %+v, want dependency-unmet for item %d after %d", changes[1], active, changes[0].Seq)
	}
	if changes[2].Kind != ChangeChildrenEnded || changes[2].Item != taskA || changes[2].Seq <= changes[1].Seq {
		t.Errorf("third change = %+v, want children-ended for task %d after %d", changes[2], taskA, changes[1].Seq)
	}
	if got := len(e.events(active)); got != 1 {
		t.Errorf("active unit events = %d, want only the seeded created event", got)
	}
	row := e.row(active)
	if row.Title != "New title" || row.Issue == nil || *row.Issue != 6 ||
		row.Parent == nil || *row.Parent != taskB || row.Owner == nil || *row.Owner != ownerB {
		t.Errorf("stored active item = %+v", row)
	}
	ibTestRequireOrigin(t, e.f, active, DefectOrigin{
		Items: []ItemID{target}, Unknown: "", At: at, By: ownerA,
	})
}

// TestIntroducedByUpdateConcurrent checks concurrent introduced_by updates get
// consecutive sequence numbers and chain before and after snapshots.
func TestIntroducedByUpdateConcurrent(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "Unit", 70)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{}, unknown: "base"}, seedAt, sid)
	baseline := e.lastSeq()

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, unknown := range []string{"one", "two"} {
		unknown := unknown
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := json.Marshal(map[string]any{
				"item":          strconv.Itoa(int(unit)),
				"introduced_by": map[string]any{"unknown": unknown},
			})
			if err != nil {
				results <- err
				return
			}
			var in ledgerUpdateInput
			if err = json.Unmarshal(data, &in); err != nil {
				results <- err
				return
			}
			<-start
			_, err = e.f.svc.updateItem(withSession(t.Context(), "architect-a"), in)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent update: %v", err)
		}
	}

	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after concurrent updates = %d, want 2: %+v", len(changes), changes)
	}
	if changes[1].Seq != changes[0].Seq+1 {
		t.Errorf("concurrent sequences = %d, %d, want consecutive", changes[0].Seq, changes[1].Seq)
	}
	first := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	second := huRequireUpdated(t, changes[1], []string{"introduced_by"})
	firstBefore, _ := ibTestSnapshotRaw(t, first.Before["introduced_by"])
	firstAfter, _ := ibTestSnapshotRaw(t, first.After["introduced_by"])
	secondBefore, _ := ibTestSnapshotRaw(t, second.Before["introduced_by"])
	secondAfter, _ := ibTestSnapshotRaw(t, second.After["introduced_by"])
	if firstBefore.Unknown != "base" {
		t.Errorf("first before unknown = %q, want base", firstBefore.Unknown)
	}
	if !reflect.DeepEqual(firstAfter, secondBefore) {
		t.Errorf("concurrent updates do not chain: first after = %+v, second before = %+v", firstAfter, secondBefore)
	}
	got := []string{firstAfter.Unknown, secondAfter.Unknown}
	sort.Strings(got)
	if !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("concurrent unknown changes = %v, want one and two", got)
	}
	if secondAfter.At.IsZero() || secondAfter.By != sid {
		t.Errorf("second after = %+v, want at and by %d", secondAfter, sid)
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: secondAfter.Unknown, At: secondAfter.At, By: secondAfter.By,
	})
}

// TestIntroducedByUpdateFailEachWrite checks failing each write statement in
// an update with introduced_by rolls back and a retry stores the origin and change.
func TestIntroducedByUpdateFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "Unit", 70)
	originUnit := e.item(KindUnit, 0, "Origin unit", 15)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{originUnit}}, seedAt, sid)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Hour)
	at := e.f.clock.Now()
	args := map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"title":         "Updated title",
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.f.call(t, "architect-a", "update", args)
		if res.Status < http.StatusOK || res.Status >= http.StatusMultipleChoices {
			return &apperr.Error{Code: apperr.InvalidArgument, Detail: string(res.Body)}
		}
		return nil
	})
	if row := e.row(unit); row.Title != "Updated title" {
		t.Errorf("stored title = %q, want Updated title", row.Title)
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{}, Unknown: "日志不全", At: at, By: sid,
	})
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after FailEachWrite = %d, want 1: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"title", "introduced_by"})
	huRequireValue(t, data, "title", "Unit", "Updated title")
	ibuRequireIntroSnapshots(t,
		data,
		&ibTestSnapshot{Items: []ItemID{originUnit}, Unknown: "", At: seedAt, By: sid},
		&ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at, By: sid},
	)
}

// TestIntroducedByUpdateMultipleReplacements checks repeated replacements
// rewrite both origin tables completely and keep old snapshots intact.
func TestIntroducedByUpdateMultipleReplacements(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sidA := e.session("architect-a")
	sidB := e.session("architect-b")
	unit := e.item(KindUnit, 0, "Unit", 70)
	origin1 := e.item(KindUnit, 0, "Origin 1", 15)
	origin2 := e.item(KindUnit, 0, "Origin 2", 16)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{origin1, origin2}}, seedAt, sidA)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Hour)
	at1 := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	}))
	if count := ibTestOriginUnitCount(t, e.f.db, unit); count != 0 {
		t.Errorf("origin unit rows after replacing with unknown = %d, want 0", count)
	}
	e.f.clock.Advance(time.Hour)
	at2 := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#16"}},
	}))
	if count := ibTestOriginUnitCount(t, e.f.db, unit); count != 1 {
		t.Errorf("origin unit rows after replacing with one unit = %d, want 1", count)
	}
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes = %d, want 2: %+v", len(changes), changes)
	}
	first := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t,
		first,
		&ibTestSnapshot{Items: []ItemID{origin1, origin2}, Unknown: "", At: seedAt, By: sidA},
		&ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at1, By: sidB},
	)
	second := huRequireUpdated(t, changes[1], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t,
		second,
		&ibTestSnapshot{Items: []ItemID{}, Unknown: "日志不全", At: at1, By: sidB},
		&ibTestSnapshot{Items: []ItemID{origin2}, Unknown: "", At: at2, By: sidA},
	)
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{origin2}, Unknown: "", At: at2, By: sidA,
	})
	history := ibuHistory(t, e, unit)
	wantHistory := []ibTestSnapshot{
		{Items: []ItemID{origin1, origin2}, Unknown: "", At: seedAt, By: sidA},
		{Items: []ItemID{}, Unknown: "日志不全", At: at1, By: sidB},
	}
	if !reflect.DeepEqual(history, wantHistory) {
		t.Errorf("history = %+v, want %+v", history, wantHistory)
	}
}

// TestIntroducedByUpdateReplacesUnitList checks replacing a unit list directly
// rewrites both origin tables and records history, while reordering the same
// units is not a modification.
func TestIntroducedByUpdateReplacesUnitList(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sidA := e.session("architect-a")
	sidB := e.session("architect-b")
	unit := e.item(KindUnit, 0, "Target unit", 70)
	originA := e.item(KindUnit, 0, "Origin A", 15)
	originB := e.item(KindUnit, 0, "Origin B", 16)
	originC := e.item(KindUnit, 0, "Origin C", 17)
	seedAt := e.f.clock.Now()
	ibuSeedOrigin(t, e, unit, introducedByValue{items: []ItemID{originA, originB}}, seedAt, sidA)
	baseline := e.lastSeq()
	dumpBeforeReorder := dbtest.Dump(t, e.f.db)
	e.f.clock.Advance(time.Hour)

	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#16", "#15"}},
	}))
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("reordered unit list changed sequence to %d, want %d", seq, baseline)
	}
	if after := dbtest.Dump(t, e.f.db); after != dumpBeforeReorder {
		t.Errorf("reordered unit list changed the database")
	}
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{originA, originB}, Unknown: "", At: seedAt, By: sidA,
	})

	e.f.clock.Advance(time.Hour)
	at := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#16", "#17"}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after unit list replacement = %d, want 1: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit, sidB, at)
	data := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, data,
		&ibTestSnapshot{Items: []ItemID{originA, originB}, Unknown: "", At: seedAt, By: sidA},
		&ibTestSnapshot{Items: []ItemID{originB, originC}, Unknown: "", At: at, By: sidB},
	)
	ibTestRequireOrigin(t, e.f, unit, DefectOrigin{
		Items: []ItemID{originB, originC}, Unknown: "", At: at, By: sidB,
	})
	var origins []defectOriginRow
	if err := e.f.db.Where("item_id = ?", unit).Find(&origins).Error; err != nil {
		t.Fatalf("reading defect_origins: %v", err)
	}
	if len(origins) != 1 || origins[0].ItemID != unit || origins[0].Unknown != "" ||
		!origins[0].At.UTC().Equal(at) || origins[0].By == nil || *origins[0].By != sidB {
		t.Errorf("defect_origins rows = %+v, want one row with empty unknown at %v by %d", origins, at, sidB)
	}
	var originUnits []defectOriginUnitRow
	if err := e.f.db.Where("item_id = ?", unit).Order("origin_item_id ASC").Find(&originUnits).Error; err != nil {
		t.Fatalf("reading defect_origin_units: %v", err)
	}
	wantOriginUnits := []defectOriginUnitRow{
		{ItemID: unit, OriginItemID: originB},
		{ItemID: unit, OriginItemID: originC},
	}
	if !reflect.DeepEqual(originUnits, wantOriginUnits) {
		t.Errorf("defect_origin_units rows = %+v, want %+v", originUnits, wantOriginUnits)
	}
	wantHistory := []ibTestSnapshot{
		{Items: []ItemID{originA, originB}, Unknown: "", At: seedAt, By: sidA},
	}
	if history := ibuHistory(t, e, unit); !reflect.DeepEqual(history, wantHistory) {
		t.Errorf("history = %+v, want %+v", history, wantHistory)
	}
	shown := huShow(t, e, "architect-a", unit)
	if shown.IntroducedBy == nil {
		t.Fatalf("show response has no introduced_by")
	}
	gotCurrent := make([]ItemID, len(shown.IntroducedBy.Items))
	for i, item := range shown.IntroducedBy.Items {
		gotCurrent[i] = ItemID(item.ID)
	}
	if !slices.Equal(gotCurrent, []ItemID{originB, originC}) || shown.IntroducedBy.Unknown != "" ||
		!shown.IntroducedBy.At.Equal(at) || shown.IntroducedBy.By != "architect-b" {
		t.Errorf("show introduced_by = %+v, want items %v by architect-b at %v", shown.IntroducedBy, []ItemID{originB, originC}, at)
	}
	if len(shown.IntroducedBy.History) != 1 {
		t.Fatalf("show history = %+v, want 1 entry", shown.IntroducedBy.History)
	}
	gotHistory := make([]ItemID, len(shown.IntroducedBy.History[0].Items))
	for i, item := range shown.IntroducedBy.History[0].Items {
		gotHistory[i] = ItemID(item.ID)
	}
	if !slices.Equal(gotHistory, []ItemID{originA, originB}) || shown.IntroducedBy.History[0].Unknown != "" ||
		!shown.IntroducedBy.History[0].At.Equal(seedAt) || shown.IntroducedBy.History[0].By != "architect-a" {
		t.Errorf("show history[0] = %+v, want items %v by architect-a at %v", shown.IntroducedBy.History[0], []ItemID{originA, originB}, seedAt)
	}
}

type ibuRollbackClock struct {
	now time.Time
}

func (c *ibuRollbackClock) Now() time.Time {
	return c.now
}

func (c *ibuRollbackClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

// TestIntroducedByHistoryOrdersBySequence checks history follows change sequence
// when recorded times run opposite to it in both changes and snapshots.
func TestIntroducedByHistoryOrdersBySequence(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sidA := e.session("architect-a")
	sidB := e.session("architect-b")
	originA := e.item(KindUnit, 0, "Origin A", 15)
	originB := e.item(KindUnit, 0, "Origin B", 16)
	originC := e.item(KindUnit, 0, "Origin C", 17)
	base := e.f.clock.Now()
	initialAt := base.Add(4 * time.Hour)
	firstUpdateAt := base.Add(3 * time.Hour)
	secondUpdateAt := base.Add(time.Hour)
	clk := &ibuRollbackClock{now: initialAt}
	e.f.svc.clock = clk

	res := e.f.call(t, "architect-a", "create", ibTestCreateBody(ibTestCreateItem("unit", "Target unit", map[string]any{
		"issue":         70,
		"introduced_by": map[string]any{"items": []string{"#15"}},
	})))
	if res.Status != http.StatusOK {
		t.Fatalf("create status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var created createWireOutput
	if err := json.Unmarshal(res.Body, &created); err != nil {
		t.Fatalf("decoding create: %v", err)
	}
	unit := ItemID(created.Items[0].ID)
	baseline := e.lastSeq()

	clk.now = firstUpdateAt
	utDecodeItem(t, e.update("architect-b", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#16"}},
	}))
	clk.now = secondUpdateAt
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{"#17"}},
	}))

	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after updates = %d, want 2: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit, sidB, firstUpdateAt)
	huRequireChangeMeta(t, changes[1], e.project, unit, sidA, secondUpdateAt)
	first := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, first,
		&ibTestSnapshot{Items: []ItemID{originA}, Unknown: "", At: initialAt, By: sidA},
		&ibTestSnapshot{Items: []ItemID{originB}, Unknown: "", At: firstUpdateAt, By: sidB},
	)
	second := huRequireUpdated(t, changes[1], []string{"introduced_by"})
	ibuRequireIntroSnapshots(t, second,
		&ibTestSnapshot{Items: []ItemID{originB}, Unknown: "", At: firstUpdateAt, By: sidB},
		&ibTestSnapshot{Items: []ItemID{originC}, Unknown: "", At: secondUpdateAt, By: sidA},
	)

	wantHistory := []ibTestSnapshot{
		{Items: []ItemID{originA}, Unknown: "", At: initialAt, By: sidA},
		{Items: []ItemID{originB}, Unknown: "", At: firstUpdateAt, By: sidB},
	}
	if history := ibuHistory(t, e, unit); !reflect.DeepEqual(history, wantHistory) {
		t.Errorf("introducedByHistory = %+v, want %+v", history, wantHistory)
	}
	shown := huShow(t, e, "architect-a", unit)
	if shown.IntroducedBy == nil {
		t.Fatalf("show response has no introduced_by")
	}
	if len(shown.IntroducedBy.History) != 2 {
		t.Fatalf("show history = %+v, want 2 entries", shown.IntroducedBy.History)
	}
	wantNames := []string{"architect-a", "architect-b"}
	for i, want := range wantHistory {
		entry := shown.IntroducedBy.History[i]
		gotItems := make([]ItemID, len(entry.Items))
		for j, item := range entry.Items {
			gotItems[j] = ItemID(item.ID)
		}
		if !slices.Equal(gotItems, want.Items) || entry.Unknown != want.Unknown ||
			!entry.At.Equal(want.At) || entry.By != wantNames[i] {
			t.Errorf("show history[%d] = %+v, want items %v unknown %q at %v by %q",
				i, entry, want.Items, want.Unknown, want.At, wantNames[i])
		}
	}
	gotCurrent := make([]ItemID, len(shown.IntroducedBy.Items))
	for i, item := range shown.IntroducedBy.Items {
		gotCurrent[i] = ItemID(item.ID)
	}
	if !slices.Equal(gotCurrent, []ItemID{originC}) || shown.IntroducedBy.Unknown != "" ||
		!shown.IntroducedBy.At.Equal(secondUpdateAt) || shown.IntroducedBy.By != "architect-a" {
		t.Errorf("show introduced_by = %+v, want items %v by architect-a at %v",
			shown.IntroducedBy, []ItemID{originC}, secondUpdateAt)
	}
}
