package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func huRequireUpdated(t *testing.T, c Change, fields []string) ItemUpdatedData {
	t.Helper()
	if c.Kind != ChangeItemUpdated {
		t.Fatalf("change kind = %q, want %q; change = %+v", c.Kind, ChangeItemUpdated, c)
	}
	data := utDecodeItemUpdated(t, c)
	if !utEqualStrings(data.Fields, fields) {
		t.Errorf("item-updated fields = %v, want %v", data.Fields, fields)
	}
	for _, side := range []struct {
		name   string
		values map[string]json.RawMessage
	}{
		{name: "before", values: data.Before},
		{name: "after", values: data.After},
	} {
		if len(side.values) != len(fields) {
			t.Errorf("%s has %d fields, want %d: %v", side.name, len(side.values), len(fields), side.values)
		}
		for _, field := range fields {
			if _, ok := side.values[field]; !ok {
				t.Errorf("%s is missing field %q", side.name, field)
			}
		}
	}
	return data
}

func huRequireValue(t *testing.T, data ItemUpdatedData, field string, wantBefore, wantAfter any) {
	t.Helper()
	for _, side := range []struct {
		name string
		raw  map[string]json.RawMessage
		want any
	}{
		{name: "before", raw: data.Before, want: wantBefore},
		{name: "after", raw: data.After, want: wantAfter},
	} {
		value, ok := side.raw[field]
		if !ok {
			t.Errorf("%s is missing field %q", side.name, field)
			continue
		}
		got := historyJSONValue(t, value)
		want := historyJSONOf(t, side.want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s[%s] = %#v, want %#v", side.name, field, got, want)
		}
	}
}

func huRequireDependencies(t *testing.T, data ItemUpdatedData, wantBefore, wantAfter []DependencySnapshot) {
	t.Helper()
	for _, side := range []struct {
		name string
		raw  map[string]json.RawMessage
		want []DependencySnapshot
	}{
		{name: "before", raw: data.Before, want: wantBefore},
		{name: "after", raw: data.After, want: wantAfter},
	} {
		value, ok := side.raw["dependencies"]
		if !ok {
			t.Errorf("%s is missing field dependencies", side.name)
			continue
		}
		if string(value) == "null" {
			t.Errorf("%s dependencies = null, want JSON array", side.name)
			continue
		}
		var got []DependencySnapshot
		if err := json.Unmarshal(value, &got); err != nil {
			t.Errorf("decoding %s dependencies %s: %v", side.name, value, err)
			continue
		}
		if !slices.Equal(got, side.want) {
			t.Errorf("%s dependencies = %#v, want %#v", side.name, got, side.want)
		}
		if len(side.want) == 0 && string(value) != "[]" {
			t.Errorf("%s empty dependencies = %s, want []", side.name, value)
		}
	}
}

func huRequireChangeMeta(t *testing.T, c Change, project external.ProjectID, item ItemID, by session.SessionID, at time.Time) {
	t.Helper()
	if c.Project != project || c.Item != item || c.By != by || c.Ref != 0 || !c.At.Equal(at) {
		t.Errorf("change metadata = {project:%d item:%d by:%d ref:%d at:%v}, want {project:%d item:%d by:%d ref:0 at:%v}",
			c.Project, c.Item, c.By, c.Ref, c.At, project, item, by, at)
	}
}

func huShow(t *testing.T, e *utEnv, as string, id ItemID) ledgerShowOutput {
	t.Helper()
	res := e.f.call(t, as, "show", map[string]any{"item": strconv.Itoa(int(id))})
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.show status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerShowOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.show response %s: %v", res.Body, err)
	}
	return out
}

func huRawString(t *testing.T, values map[string]json.RawMessage, field string) string {
	t.Helper()
	raw, ok := values[field]
	if !ok {
		t.Fatalf("missing field %q", field)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("decoding %s %s: %v", field, raw, err)
	}
	return text
}

func huRequireStringPointer(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = null, want %q", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %q, want %q", label, *got, want)
	}
}

func huSetOwner(t *testing.T, e *utEnv, id ItemID, owner session.SessionID) {
	t.Helper()
	if err := e.f.db.Model(&itemRow{}).Where("id = ?", id).Update("owner", owner).Error; err != nil {
		t.Fatalf("setting item %d owner: %v", id, err)
	}
}

func huStoredDependencies(t *testing.T, e *utEnv, id ItemID) []DependencySnapshot {
	t.Helper()
	rows := e.deps(id)
	out := make([]DependencySnapshot, 0, len(rows))
	for _, row := range rows {
		out = append(out, DependencySnapshot{
			On:     row.DependsOn,
			Until:  row.Until,
			Blocks: row.Blocks,
			Reason: row.Reason,
		})
	}
	return out
}

func huRequireEventIDs(t *testing.T, before, after []ledgerEvent) {
	t.Helper()
	if len(after) != len(before) {
		t.Errorf("event count after update = %d, want %d", len(after), len(before))
		return
	}
	for i := range before {
		if after[i].ID != before[i].ID || after[i].Event != before[i].Event {
			t.Errorf("event %d changed: before %+v, after %+v", i, before[i], after[i])
		}
	}
}

// TestHistoryUpdateTitle checks a title-only update records the old and new title.
func TestHistoryUpdateTitle(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	unit := e.item(KindUnit, 0, "old title", 0)
	huSetOwner(t, e, unit, owner)
	baseline := e.lastSeq()
	at := e.f.clock.Now()

	res := e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"title": "new title",
	})
	item := utDecodeItem(t, res)
	if item.Title != "new title" {
		t.Fatalf("updated title = %q, want new title", item.Title)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after title update = %d, want 1: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit, owner, at)
	data := huRequireUpdated(t, changes[0], []string{"title"})
	huRequireValue(t, data, "title", "old title", "new title")
	if row := e.row(unit); row.Title != "new title" {
		t.Errorf("stored title = %q, want new title", row.Title)
	}
}

// TestHistoryUpdateIssue checks setting, changing, and removing an issue records null for no issue.
func TestHistoryUpdateIssue(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)

	baseline := e.lastSeq()
	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 7,
	}))
	if item.Issue == nil || *item.Issue != "example/app#7" {
		t.Fatalf("set issue response = %v, want example/app#7", item.Issue)
	}
	if row := e.row(unit); row.Issue == nil || *row.Issue != 7 {
		t.Fatalf("stored issue = %v, want 7", row.Issue)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after setting issue = %d, want 1: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"issue"})
	huRequireValue(t, data, "issue", nil, 7)
	if got := string(data.Before["issue"]); got != "null" {
		t.Errorf("before issue = %s, want null", got)
	}
	if got := string(data.After["issue"]); got != "7" {
		t.Errorf("after issue = %s, want 7", got)
	}

	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 9,
	}))
	if item.Issue == nil || *item.Issue != "example/app#9" {
		t.Fatalf("changed issue response = %v, want example/app#9", item.Issue)
	}
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after changing issue = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"issue"})
	huRequireValue(t, data, "issue", 7, 9)

	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"issue": 0,
	}))
	if item.Issue != nil {
		t.Fatalf("removed issue response = %v, want nil", item.Issue)
	}
	if row := e.row(unit); row.Issue != nil {
		t.Fatalf("stored issue after removal = %v, want nil", row.Issue)
	}
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after removing issue = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"issue"})
	huRequireValue(t, data, "issue", 9, nil)
	if got := string(data.After["issue"]); got != "null" {
		t.Errorf("after removed issue = %s, want null", got)
	}
	at := e.f.clock.Now()
	huRequireChangeMeta(t, changes[0], e.project, unit, owner, at)
}

// TestHistoryUpdateParent checks setting, moving, and removing a unit's parent.
func TestHistoryUpdateParent(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	e.session("architect-a")
	taskA := e.item(KindTask, 0, "task a", 0)
	taskB := e.item(KindTask, 0, "task b", 0)
	e.item(KindUnit, taskA, "keep a", 0)
	e.item(KindUnit, taskB, "keep b", 0)
	unit := e.item(KindUnit, 0, "unit", 0)

	baseline := e.lastSeq()
	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"parent": strconv.Itoa(int(taskA)),
	}))
	if item.Parent == nil || *item.Parent != int64(taskA) {
		t.Fatalf("set parent response = %v, want %d", item.Parent, taskA)
	}
	if row := e.row(unit); row.Parent == nil || *row.Parent != taskA {
		t.Fatalf("stored parent = %v, want %d", row.Parent, taskA)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after setting parent = %d, want 1: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"parent"})
	huRequireValue(t, data, "parent", nil, int64(taskA))

	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"parent": strconv.Itoa(int(taskB)),
	}))
	if item.Parent == nil || *item.Parent != int64(taskB) {
		t.Fatalf("moved parent response = %v, want %d", item.Parent, taskB)
	}
	if row := e.row(unit); row.Parent == nil || *row.Parent != taskB {
		t.Fatalf("stored moved parent = %v, want %d", row.Parent, taskB)
	}
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after moving parent = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"parent"})
	huRequireValue(t, data, "parent", int64(taskA), int64(taskB))

	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"parent": "",
	}))
	if item.Parent != nil {
		t.Fatalf("removed parent response = %v, want nil", item.Parent)
	}
	if row := e.row(unit); row.Parent != nil {
		t.Fatalf("stored parent after removal = %v, want nil", row.Parent)
	}
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after removing parent = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"parent"})
	huRequireValue(t, data, "parent", int64(taskB), nil)
	if got := string(data.After["parent"]); got != "null" {
		t.Errorf("after removed parent = %s, want null", got)
	}
}

// TestHistoryUpdateOwner checks setting and changing an item's owner records session IDs.
func TestHistoryUpdateOwner(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	unit := e.item(KindUnit, 0, "unit", 0)
	huSetOwner(t, e, unit, ownerA)

	baseline := e.lastSeq()
	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"owner": "architect-b",
	}))
	if item.Owner == nil || *item.Owner != "architect-b" {
		t.Fatalf("changed owner response = %v, want architect-b", item.Owner)
	}
	if row := e.row(unit); row.Owner == nil || *row.Owner != ownerB {
		t.Fatalf("stored owner = %v, want %d", row.Owner, ownerB)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after owner change = %d, want 1: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"owner"})
	huRequireValue(t, data, "owner", ownerA, ownerB)

	fresh := e.item(KindUnit, 0, "fresh", 0)
	baseline = e.lastSeq()
	item = utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(fresh)),
		"owner": "architect-a",
	}))
	if item.Owner == nil || *item.Owner != "architect-a" {
		t.Fatalf("set owner response = %v, want architect-a", item.Owner)
	}
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after setting owner = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"owner"})
	huRequireValue(t, data, "owner", nil, ownerA)
	if got := string(data.Before["owner"]); got != "null" {
		t.Errorf("before owner = %s, want null", got)
	}
}

// TestHistoryUpdateDependencies checks complete sorted dependency before and after values.
func TestHistoryUpdateDependencies(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	by := e.session("architect-a")
	target1 := e.item(KindUnit, 0, "target 1", 0)
	target2 := e.item(KindUnit, 0, "target 2", 0)
	target3 := e.item(KindUnit, 0, "target 3", 0)
	target4 := e.item(KindUnit, 0, "target 4", 0)
	waiter := e.item(KindUnit, 0, "waiter", 0)
	e.dep(waiter, target3, EventCompleted, StepStart, "existing later target")
	e.dep(waiter, target2, EventStarted, StepStart, "existing middle start")
	e.dep(waiter, target1, EventSubmitted, StepStart, "existing first")
	e.dep(waiter, target2, EventStarted, StepBoard, "existing middle board")

	beforeAdd := []DependencySnapshot{
		{On: target1, Until: EventSubmitted, Blocks: StepStart, Reason: "existing first"},
		{On: target2, Until: EventStarted, Blocks: StepBoard, Reason: "existing middle board"},
		{On: target2, Until: EventStarted, Blocks: StepStart, Reason: "existing middle start"},
		{On: target3, Until: EventCompleted, Blocks: StepStart, Reason: "existing later target"},
	}
	afterAdd := []DependencySnapshot{
		{On: target1, Until: EventSubmitted, Blocks: StepStart, Reason: "existing first"},
		{On: target2, Until: EventCompleted, Blocks: StepBoard, Reason: "added board"},
		{On: target2, Until: EventStarted, Blocks: StepBoard, Reason: "existing middle board"},
		{On: target2, Until: EventStarted, Blocks: StepStart, Reason: "existing middle start"},
		{On: target3, Until: EventCompleted, Blocks: StepStart, Reason: "existing later target"},
	}
	baseline := e.lastSeq()
	at := e.f.clock.Now()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item": strconv.Itoa(int(waiter)),
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target2)), "until": "completed", "blocks": "board", "reason": "added board",
		}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after adding dependency = %d, want 1: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, waiter, by, at)
	data := huRequireUpdated(t, changes[0], []string{"dependencies"})
	huRequireDependencies(t, data, beforeAdd, afterAdd)
	if got := huStoredDependencies(t, e, waiter); !slices.Equal(got, afterAdd) {
		t.Errorf("stored dependencies after add = %#v, want %#v", got, afterAdd)
	}

	afterReason := []DependencySnapshot{
		{On: target1, Until: EventSubmitted, Blocks: StepStart, Reason: "existing first"},
		{On: target2, Until: EventCompleted, Blocks: StepBoard, Reason: "added board"},
		{On: target2, Until: EventStarted, Blocks: StepBoard, Reason: "existing middle board"},
		{On: target2, Until: EventStarted, Blocks: StepStart, Reason: "existing middle start"},
		{On: target3, Until: EventCompleted, Blocks: StepStart, Reason: "revised later target"},
	}
	baseline = e.lastSeq()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item": strconv.Itoa(int(waiter)),
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target3)), "until": "completed", "blocks": "start", "reason": "revised later target",
		}},
	}))
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after reason update = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"dependencies"})
	huRequireDependencies(t, data, afterAdd, afterReason)
	if got := huStoredDependencies(t, e, waiter); !slices.Equal(got, afterReason) {
		t.Errorf("stored dependencies after reason update = %#v, want %#v", got, afterReason)
	}

	afterRemove := []DependencySnapshot{
		{On: target2, Until: EventCompleted, Blocks: StepBoard, Reason: "added board"},
		{On: target2, Until: EventStarted, Blocks: StepBoard, Reason: "existing middle board"},
		{On: target2, Until: EventStarted, Blocks: StepStart, Reason: "existing middle start"},
		{On: target3, Until: EventCompleted, Blocks: StepStart, Reason: "revised later target"},
	}
	baseline = e.lastSeq()
	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":                strconv.Itoa(int(waiter)),
		"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target1))}},
	}))
	changes = e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after removing dependency = %d, want 1: %+v", len(changes), changes)
	}
	data = huRequireUpdated(t, changes[0], []string{"dependencies"})
	huRequireDependencies(t, data, afterReason, afterRemove)
	if got := huStoredDependencies(t, e, waiter); !slices.Equal(got, afterRemove) {
		t.Errorf("stored dependencies after removal = %#v, want %#v", got, afterRemove)
	}

	baseline = e.lastSeq()
	noChangeCalls := []map[string]any{
		{"item": strconv.Itoa(int(waiter))},
		{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target2)), "until": "completed", "blocks": "board", "reason": "added board",
			}},
		},
		{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target4))}},
		},
		{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target2)), "until": "started", "blocks": "board"}},
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target2)), "until": "started", "blocks": "board", "reason": "existing middle board",
			}},
		},
		{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{
				{"on": strconv.Itoa(int(target2)), "until": "started", "blocks": "board", "reason": "existing middle board"},
				{"on": strconv.Itoa(int(target2)), "until": "started", "blocks": "board", "reason": "existing middle board"},
			},
		},
	}
	for i, args := range noChangeCalls {
		utDecodeItem(t, e.update("architect-a", args))
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("no-change call %d appended changes up to %d, want %d", i, seq, baseline)
		}
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("no-change dependency calls appended changes: %+v", changes)
	}
	if got := huStoredDependencies(t, e, waiter); !slices.Equal(got, afterRemove) {
		t.Errorf("stored dependencies after no-change calls = %#v, want %#v", got, afterRemove)
	}
}

// TestHistoryUpdateDependencyEmptyList checks empty dependency lists encode as [] on both sides.
func TestHistoryUpdateDependencyEmptyList(t *testing.T) {
	t.Parallel()
	t.Run("add to empty", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		target := e.item(KindUnit, 0, "target", 0)
		waiter := e.item(KindUnit, 0, "waiter", 0)
		baseline := e.lastSeq()

		utDecodeItem(t, e.update("architect-a", map[string]any{
			"item": strconv.Itoa(int(waiter)),
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "only",
			}},
		}))
		changes := e.changes(baseline)
		if len(changes) != 2 {
			t.Fatalf("changes after adding first dependency = %d, want 2: %+v", len(changes), changes)
		}
		data := huRequireUpdated(t, changes[0], []string{"dependencies"})
		huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
			{On: target, Until: EventStarted, Blocks: StepStart, Reason: "only"},
		})
		if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != waiter || changes[1].Seq <= changes[0].Seq {
			t.Errorf("change after item-updated = %+v, want dependency-unmet for item %d after seq %d",
				changes[1], waiter, changes[0].Seq)
		}
	})

	t.Run("remove last", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		target := e.item(KindUnit, 0, "target", 0)
		waiter := e.item(KindUnit, 0, "waiter", 0)
		e.dep(waiter, target, EventStarted, StepStart, "only")
		baseline := e.lastSeq()

		utDecodeItem(t, e.update("architect-a", map[string]any{
			"item":                strconv.Itoa(int(waiter)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target))}},
		}))
		changes := e.changes(baseline)
		if len(changes) != 2 {
			t.Fatalf("changes after removing last dependency = %d, want 2: %+v", len(changes), changes)
		}
		data := huRequireUpdated(t, changes[0], []string{"dependencies"})
		huRequireDependencies(t, data, []DependencySnapshot{
			{On: target, Until: EventStarted, Blocks: StepStart, Reason: "only"},
		}, []DependencySnapshot{})
		if got := string(data.After["dependencies"]); got != "[]" {
			t.Errorf("after dependencies = %s, want []", got)
		}
		if changes[1].Kind != ChangeDependencyMet || changes[1].Item != waiter || changes[1].Seq <= changes[0].Seq {
			t.Errorf("change after item-updated = %+v, want dependency-met for item %d after seq %d",
				changes[1], waiter, changes[0].Seq)
		}
		if deps := huStoredDependencies(t, e, waiter); len(deps) != 0 {
			t.Errorf("stored dependencies after removing last = %#v, want none", deps)
		}
	})
}

// TestHistoryUpdateMultipleFields checks combined changes include only the changed fields.
func TestHistoryUpdateMultipleFields(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	target := e.item(KindUnit, 0, "target", 0)
	unit := e.item(KindUnit, 0, "old title", 5)
	huSetOwner(t, e, unit, ownerA)
	baseline := e.lastSeq()
	at := e.f.clock.Now()

	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(unit)),
		"title": "new title",
		"owner": "architect-b",
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
		}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after combined update = %d, want 2: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit, ownerA, at)
	data := huRequireUpdated(t, changes[0], []string{"title", "owner", "dependencies"})
	huRequireValue(t, data, "title", "old title", "new title")
	huRequireValue(t, data, "owner", ownerA, ownerB)
	huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
		{On: target, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
	})
	for _, field := range []string{"issue", "parent"} {
		if _, ok := data.Before[field]; ok {
			t.Errorf("before unexpectedly contains unchanged field %q", field)
		}
		if _, ok := data.After[field]; ok {
			t.Errorf("after unexpectedly contains unchanged field %q", field)
		}
	}
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != unit || changes[1].Seq <= changes[0].Seq {
		t.Errorf("change after item-updated = %+v, want dependency-unmet for item %d after seq %d",
			changes[1], unit, changes[0].Seq)
	}
	row := e.row(unit)
	if row.Title != "new title" || row.Owner == nil || *row.Owner != ownerB {
		t.Errorf("stored item after combined update = %+v", row)
	}
	if row.Issue == nil || *row.Issue != 5 || row.Parent != nil {
		t.Errorf("unchanged fields after combined update = {issue:%v parent:%v}", row.Issue, row.Parent)
	}
}

// TestHistoryUpdateAllFieldsOrder checks changing all five fields records them in the fixed field order.
func TestHistoryUpdateAllFieldsOrder(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	taskA := e.item(KindTask, 0, "task a", 0)
	taskB := e.item(KindTask, 0, "task b", 0)
	target := e.item(KindUnit, 0, "target", 0)
	unit := e.item(KindUnit, taskA, "old title", 5)
	huSetOwner(t, e, unit, ownerA)
	baseline := e.lastSeq()

	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"title":  "new title",
		"issue":  6,
		"parent": strconv.Itoa(int(taskB)),
		"owner":  "architect-b",
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
		}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after all-field update = %d, want 2: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"title", "issue", "parent", "owner", "dependencies"})
	huRequireValue(t, data, "title", "old title", "new title")
	huRequireValue(t, data, "issue", 5, 6)
	huRequireValue(t, data, "parent", int64(taskA), int64(taskB))
	huRequireValue(t, data, "owner", ownerA, ownerB)
	huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
		{On: target, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
	})
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != unit || changes[1].Seq <= changes[0].Seq {
		t.Errorf("change after item-updated = %+v, want dependency-unmet for item %d after seq %d",
			changes[1], unit, changes[0].Seq)
	}
}

// TestHistoryUpdateNoChange checks updates with no effective change append nothing.
func TestHistoryUpdateNoChange(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	target := e.item(KindUnit, 0, "target", 0)
	other := e.item(KindUnit, 0, "other", 0)
	unit := e.item(KindUnit, task, "unit", 5)
	huSetOwner(t, e, unit, owner)
	e.dep(unit, target, EventStarted, StepStart, "wait")
	baseline := e.lastSeq()
	before := dbtest.Dump(t, e.f.db)

	calls := []map[string]any{
		{"item": strconv.Itoa(int(unit))},
		{
			"item":   strconv.Itoa(int(unit)),
			"title":  "unit",
			"issue":  5,
			"parent": strconv.Itoa(int(task)),
			"owner":  "architect-a",
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
			}},
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(other))}},
		},
		{
			"item":                strconv.Itoa(int(unit)),
			"remove_dependencies": []map[string]any{{"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start"}},
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
			}},
		},
		{
			"item": strconv.Itoa(int(unit)),
			"add_dependencies": []map[string]any{
				{"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait"},
				{"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait"},
			},
		},
	}
	for i, args := range calls {
		utDecodeItem(t, e.update("architect-a", args))
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("no-change call %d appended changes up to %d, want %d", i, seq, baseline)
		}
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("no-change calls appended changes: %+v", changes)
	}
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Errorf("no-change calls changed the database")
	}
}

// TestHistoryUpdateFailuresRollBack checks failed updates leave no item-updated change.
func TestHistoryUpdateFailuresRollBack(t *testing.T) {
	t.Parallel()
	t.Run("validation failure", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 0)
		target := e.item(KindUnit, 0, "target", 0)
		baseline := e.lastSeq()
		before := dbtest.Dump(t, e.f.db)

		res := e.update("architect-a", map[string]any{
			"item":  strconv.Itoa(int(unit)),
			"title": "   ",
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
			}},
		})
		utRequireError(t, res, apperr.InvalidArgument)
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("validation failure changed the database")
		}
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("validation failure appended changes up to %d, want %d", seq, baseline)
		}
		if changes := e.changes(baseline); len(changes) != 0 {
			t.Errorf("validation failure wrote changes: %+v", changes)
		}
	})

	t.Run("issue taken", func(t *testing.T) {
		t.Parallel()
		e := newUTEnv(t)
		e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 5)
		other := e.item(KindUnit, 0, "other", 7)
		baseline := e.lastSeq()
		before := dbtest.Dump(t, e.f.db)

		res := e.update("architect-a", map[string]any{
			"item":  strconv.Itoa(int(unit)),
			"title": "changed title",
			"issue": 7,
		})
		utRequireError(t, res, apperr.IssueTaken)
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("issue-taken update changed the database")
		}
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("issue-taken update appended changes up to %d, want %d", seq, baseline)
		}
		if changes := e.changes(baseline); len(changes) != 0 {
			t.Errorf("issue-taken update wrote changes: %+v", changes)
		}
		if row := e.row(unit); row.Issue == nil || *row.Issue != 5 || row.Title != "unit" {
			t.Errorf("stored item after issue-taken update = %+v", row)
		}
		if other == 0 {
			t.Fatal("other item ID is zero")
		}
	})

	t.Run("dependency cycle", func(t *testing.T) {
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
			"item":  strconv.Itoa(int(u12)),
			"title": "changed title",
			"add_dependencies": []map[string]any{{
				"on": strconv.Itoa(int(u14)), "until": "landed", "blocks": "start", "reason": "wait for unit 14 landing",
			}},
		})
		utRequireError(t, res, apperr.DependencyCycle)
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Errorf("dependency-cycle update changed the database")
		}
		if seq := e.lastSeq(); seq != baseline {
			t.Errorf("dependency-cycle update appended changes up to %d, want %d", seq, baseline)
		}
		if changes := e.changes(baseline); len(changes) != 0 {
			t.Errorf("dependency-cycle update wrote changes: %+v", changes)
		}
	})
}

// TestHistoryUpdateConcurrentChain checks concurrent updates on one item chain by sequence.
func TestHistoryUpdateConcurrentChain(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	unit := e.item(KindUnit, 0, "base", 0)
	baseline := e.lastSeq()

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, title := range []string{"one", "two"} {
		title := title
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := e.f.svc.updateItem(withSession(t.Context(), "architect-a"), ledgerUpdateInput{
				Item:  strconv.Itoa(int(unit)),
				Title: &title,
			})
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
	for i, change := range changes {
		if change.Project != e.project || change.Item != unit || change.By != owner {
			t.Errorf("concurrent change %d metadata = %+v, want project %d item %d by %d",
				i, change, e.project, unit, owner)
		}
	}
	if changes[0].Seq >= changes[1].Seq {
		t.Fatalf("concurrent change sequences are not ascending: %d, %d", changes[0].Seq, changes[1].Seq)
	}
	first := huRequireUpdated(t, changes[0], []string{"title"})
	second := huRequireUpdated(t, changes[1], []string{"title"})
	firstBefore := huRawString(t, first.Before, "title")
	firstAfter := huRawString(t, first.After, "title")
	secondBefore := huRawString(t, second.Before, "title")
	secondAfter := huRawString(t, second.After, "title")
	if firstBefore != "base" {
		t.Errorf("first before title = %q, want base", firstBefore)
	}
	if firstAfter != secondBefore {
		t.Errorf("concurrent updates do not chain: %q -> %q then %q -> %q",
			firstBefore, firstAfter, secondBefore, secondAfter)
	}
	if firstAfter == secondAfter || firstAfter == "base" || secondAfter == "base" {
		t.Errorf("concurrent title changes = %q then %q, want both updates recorded", firstAfter, secondAfter)
	}
	switch {
	case firstAfter == "one" && secondAfter == "two", firstAfter == "two" && secondAfter == "one":
	default:
		t.Errorf("concurrent title results = %q then %q, want one and two", firstAfter, secondAfter)
	}
	if row := e.row(unit); row.Title != secondAfter {
		t.Errorf("stored title = %q, want last change title %q", row.Title, secondAfter)
	}
}

// TestHistoryUpdateShowUnit checks ledger.show reflects updated unit fields and dependencies.
func TestHistoryUpdateShowUnit(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	engineer := e.session("engineer-1")
	task := e.item(KindTask, 0, "task", 0)
	target := e.item(KindUnit, 0, "target", 0)
	unit := e.item(KindUnit, 0, "old unit", 0)
	huSetOwner(t, e, unit, owner)
	e.event(unit, newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	beforeShow := huShow(t, e, "architect-a", unit)
	if beforeShow.Item.Owner == nil || *beforeShow.Item.Owner != "architect-a" ||
		beforeShow.Item.Assignee == nil || *beforeShow.Item.Assignee != "engineer-1" {
		t.Fatalf("show before update = {owner:%v assignee:%v}, want architect-a and engineer-1",
			beforeShow.Item.Owner, beforeShow.Item.Assignee)
	}
	baseline := e.lastSeq()
	at := e.f.clock.Now()

	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(unit)),
		"title":  "new unit",
		"issue":  88,
		"parent": strconv.Itoa(int(task)),
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target)), "until": "completed", "blocks": "start", "reason": "wait target",
		}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after unit update = %d, want 2: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, unit, owner, at)
	data := huRequireUpdated(t, changes[0], []string{"title", "issue", "parent", "dependencies"})
	huRequireValue(t, data, "title", "old unit", "new unit")
	huRequireValue(t, data, "issue", nil, 88)
	huRequireValue(t, data, "parent", nil, int64(task))
	huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
		{On: target, Until: EventCompleted, Blocks: StepStart, Reason: "wait target"},
	})
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != unit || changes[1].Seq <= changes[0].Seq {
		t.Errorf("change after item-updated = %+v, want dependency-unmet after seq %d", changes[1], changes[0].Seq)
	}

	afterShow := huShow(t, e, "architect-a", unit)
	if afterShow.Item.Title != "new unit" {
		t.Errorf("show title = %q, want new unit", afterShow.Item.Title)
	}
	huRequireStringPointer(t, "show issue", afterShow.Item.Issue, "example/app#88")
	if afterShow.Item.Parent == nil || *afterShow.Item.Parent != int64(task) {
		t.Errorf("show parent = %v, want %d", afterShow.Item.Parent, task)
	}
	huRequireStringPointer(t, "show owner", afterShow.Item.Owner, "architect-a")
	huRequireStringPointer(t, "show assignee", afterShow.Item.Assignee, "engineer-1")
	if len(afterShow.Dependencies) != 1 {
		t.Fatalf("show dependencies = %+v, want 1", afterShow.Dependencies)
	}
	dep := afterShow.Dependencies[0]
	if dep.On.ID != int64(target) || dep.Until != EventCompleted || dep.Blocks != StepStart ||
		dep.Reason != "wait target" || dep.Met {
		t.Errorf("show dependency = %+v, want unmet target %d", dep, target)
	}
	huRequireEventIDs(t, beforeShow.Events, afterShow.Events)
}

// TestHistoryUpdateShowWorkItemInheritance checks work items show updated fields with inherited owner and assignee.
func TestHistoryUpdateShowWorkItemInheritance(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	owner := e.session("architect-a")
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	target := e.item(KindUnit, 0, "target", 0)
	work := e.item(KindWorkItem, unit, "old work", 0)
	huSetOwner(t, e, unit, owner)
	e.event(unit, newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	beforeShow := huShow(t, e, "architect-a", work)
	huRequireStringPointer(t, "show before owner", beforeShow.Item.Owner, "architect-a")
	huRequireStringPointer(t, "show before assignee", beforeShow.Item.Assignee, "engineer-1")
	baseline := e.lastSeq()

	utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":  strconv.Itoa(int(work)),
		"title": "new work",
		"add_dependencies": []map[string]any{{
			"on": strconv.Itoa(int(target)), "until": "started", "blocks": "start", "reason": "wait",
		}},
	}))
	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after work item update = %d, want 2: %+v", len(changes), changes)
	}
	data := huRequireUpdated(t, changes[0], []string{"title", "dependencies"})
	huRequireValue(t, data, "title", "old work", "new work")
	huRequireDependencies(t, data, []DependencySnapshot{}, []DependencySnapshot{
		{On: target, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
	})
	if changes[1].Kind != ChangeDependencyUnmet || changes[1].Item != work || changes[1].Seq <= changes[0].Seq {
		t.Errorf("change after item-updated = %+v, want dependency-unmet after seq %d", changes[1], changes[0].Seq)
	}

	afterShow := huShow(t, e, "architect-a", work)
	if afterShow.Item.Title != "new work" {
		t.Errorf("show title = %q, want new work", afterShow.Item.Title)
	}
	if afterShow.Item.Parent == nil || *afterShow.Item.Parent != int64(unit) {
		t.Errorf("show parent = %v, want %d", afterShow.Item.Parent, unit)
	}
	huRequireStringPointer(t, "show owner", afterShow.Item.Owner, "architect-a")
	huRequireStringPointer(t, "show assignee", afterShow.Item.Assignee, "engineer-1")
	if len(afterShow.Dependencies) != 1 || afterShow.Dependencies[0].On.ID != int64(target) {
		t.Errorf("show dependencies = %+v, want target %d", afterShow.Dependencies, target)
	}
	huRequireEventIDs(t, beforeShow.Events, afterShow.Events)
}

// TestHistoryUpdateShowWorkItemParentMove checks moving a work item records only parent while show inherits the new unit.
func TestHistoryUpdateShowWorkItemParentMove(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	engineer1 := e.session("engineer-1")
	engineer2 := e.session("engineer-2")
	unitA := e.item(KindUnit, 0, "unit a", 0)
	unitB := e.item(KindUnit, 0, "unit b", 0)
	work := e.item(KindWorkItem, unitA, "work", 0)
	huSetOwner(t, e, unitA, ownerA)
	huSetOwner(t, e, unitB, ownerB)
	e.event(unitA, newEvent{Item: unitA, Event: EventDispatched, Assignee: engineer1})
	e.event(unitB, newEvent{Item: unitB, Event: EventDispatched, Assignee: engineer2})
	beforeShow := huShow(t, e, "architect-a", work)
	if beforeShow.Item.Parent == nil || *beforeShow.Item.Parent != int64(unitA) {
		t.Fatalf("show before parent = %v, want %d", beforeShow.Item.Parent, unitA)
	}
	huRequireStringPointer(t, "show before owner", beforeShow.Item.Owner, "architect-a")
	huRequireStringPointer(t, "show before assignee", beforeShow.Item.Assignee, "engineer-1")
	baseline := e.lastSeq()
	at := e.f.clock.Now()

	item := utDecodeItem(t, e.update("architect-a", map[string]any{
		"item":   strconv.Itoa(int(work)),
		"parent": strconv.Itoa(int(unitB)),
	}))
	if item.Parent == nil || *item.Parent != int64(unitB) {
		t.Fatalf("update response parent = %v, want %d", item.Parent, unitB)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after moving work item = %d, want 1: %+v", len(changes), changes)
	}
	huRequireChangeMeta(t, changes[0], e.project, work, ownerA, at)
	data := huRequireUpdated(t, changes[0], []string{"parent"})
	huRequireValue(t, data, "parent", int64(unitA), int64(unitB))
	for _, field := range []string{"owner", "assignee"} {
		if _, ok := data.Before[field]; ok {
			t.Errorf("before unexpectedly contains field %q", field)
		}
		if _, ok := data.After[field]; ok {
			t.Errorf("after unexpectedly contains field %q", field)
		}
	}

	afterShow := huShow(t, e, "architect-a", work)
	if afterShow.Item.Title != "work" {
		t.Errorf("show title = %q, want work", afterShow.Item.Title)
	}
	if afterShow.Item.Parent == nil || *afterShow.Item.Parent != int64(unitB) {
		t.Errorf("show parent = %v, want %d", afterShow.Item.Parent, unitB)
	}
	huRequireStringPointer(t, "show owner", afterShow.Item.Owner, "architect-b")
	huRequireStringPointer(t, "show assignee", afterShow.Item.Assignee, "engineer-2")
	huRequireEventIDs(t, beforeShow.Events, afterShow.Events)
}

// TestHistoryUpdateFailEachWrite checks failing any write rolls back the item-updated change too.
func TestHistoryUpdateFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	ownerA := e.session("architect-a")
	ownerB := e.session("architect-b")
	waiter := e.item(KindUnit, 0, "waiter", 0)
	oldTarget := e.item(KindUnit, 0, "old target", 0)
	e.event(oldTarget, newEvent{Item: oldTarget, Event: EventStarted})
	newTarget := e.item(KindUnit, 0, "new target", 0)
	huSetOwner(t, e, waiter, ownerA)
	e.dep(waiter, oldTarget, EventStarted, StepStart, "old")
	baseline := e.lastSeq()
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
		if res.Status < http.StatusOK || res.Status >= http.StatusMultipleChoices {
			return fmt.Errorf("update status %d code %q", res.Status, res.Code)
		}
		return nil
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

	row := e.row(waiter)
	if row.Title != "new title" || row.Owner == nil || *row.Owner != ownerB {
		t.Fatalf("stored item after FailEachWrite = %+v", row)
	}
	deps := huStoredDependencies(t, e, waiter)
	wantDeps := []DependencySnapshot{
		{On: newTarget, Until: EventStarted, Blocks: StepStart, Reason: "new"},
	}
	if !slices.Equal(deps, wantDeps) {
		t.Fatalf("stored dependencies after FailEachWrite = %#v, want %#v", deps, wantDeps)
	}
	changes := e.changes(baseline)
	var updated []Change
	for _, change := range changes {
		if change.Kind == ChangeItemUpdated {
			updated = append(updated, change)
		}
	}
	if len(updated) != 1 {
		t.Fatalf("item-updated changes after FailEachWrite = %d, want 1: %+v", len(updated), changes)
	}
	if updated[0].Seq != changes[0].Seq {
		t.Errorf("item-updated seq = %d, want first change seq %d", updated[0].Seq, changes[0].Seq)
	}
	data := huRequireUpdated(t, updated[0], []string{"title", "owner", "dependencies"})
	huRequireValue(t, data, "title", "waiter", "new title")
	huRequireValue(t, data, "owner", ownerA, ownerB)
	huRequireDependencies(t, data, []DependencySnapshot{
		{On: oldTarget, Until: EventStarted, Blocks: StepStart, Reason: "old"},
	}, wantDeps)
}
