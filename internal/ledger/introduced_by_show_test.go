package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type ibsTestEntry struct {
	Items   []ledgerItem `json:"items"`
	Unknown string       `json:"unknown"`
	At      time.Time    `json:"at"`
	By      string       `json:"by"`
}

type ibsTestIntroducedBy struct {
	Items   []ledgerItem   `json:"items"`
	Unknown string         `json:"unknown"`
	At      time.Time      `json:"at"`
	By      string         `json:"by"`
	History []ibsTestEntry `json:"history"`
}

func ibsRequireItemKeys(t *testing.T, label string, raw json.RawMessage) []ledgerItem {
	t.Helper()
	rawItems := showArray(t, raw)
	out := make([]ledgerItem, 0, len(rawItems))
	for i, itemRaw := range rawItems {
		itemLabel := fmt.Sprintf("%s[%d]", label, i)
		showAssertKeys(t, itemLabel, itemRaw, "id", "kind", "title", "issue", "status")
		var item ledgerItem
		if err := json.Unmarshal(itemRaw, &item); err != nil {
			t.Fatalf("decoding %s: %v", itemLabel, err)
		}
		out = append(out, item)
	}
	return out
}

func ibsRequireItems(t *testing.T, label string, raw json.RawMessage, want []ledgerItem) {
	t.Helper()
	got := ibsRequireItemKeys(t, label, raw)
	if len(want) == 0 && len(got) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %+v, want %+v", label, got, want)
	}
}

func ibsRequireEntry(t *testing.T, label string, raw json.RawMessage, want ibsTestEntry) {
	t.Helper()
	showAssertKeys(t, label, raw, "items", "unknown", "at", "by")
	var got ibsTestEntry
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decoding %s: %v", label, err)
	}
	ibsRequireItems(t, label+".items", showObject(t, raw)["items"], want.Items)
	if got.Unknown != want.Unknown || got.By != want.By || !got.At.Equal(want.At) {
		t.Errorf("%s = {unknown:%q at:%v by:%q}, want {unknown:%q at:%v by:%q}",
			label, got.Unknown, got.At, got.By, want.Unknown, want.At, want.By)
	}
	_, offset := got.At.Zone()
	wantOffset := want.At.In(time.Local).Format("-07:00")
	if offset != 8*60*60 || got.At.Format("-07:00") != wantOffset {
		t.Errorf("%s at = %s, want local offset %s", label, got.At.Format(time.RFC3339), wantOffset)
	}
}

func ibsRequireIntroducedBy(t *testing.T, label string, raw json.RawMessage, want ibsTestIntroducedBy) {
	t.Helper()
	showAssertKeys(t, label, raw, "items", "unknown", "at", "by", "history")
	fields := showObject(t, raw)
	ibsRequireItems(t, label+".items", fields["items"], want.Items)
	var got ibsTestIntroducedBy
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decoding %s: %v", label, err)
	}
	if got.Unknown != want.Unknown || got.By != want.By || !got.At.Equal(want.At) {
		t.Errorf("%s = {unknown:%q at:%v by:%q}, want {unknown:%q at:%v by:%q}",
			label, got.Unknown, got.At, got.By, want.Unknown, want.At, want.By)
	}
	_, offset := got.At.Zone()
	wantOffset := want.At.In(time.Local).Format("-07:00")
	if offset != 8*60*60 || got.At.Format("-07:00") != wantOffset {
		t.Errorf("%s at = %s, want local offset %s", label, got.At.Format(time.RFC3339), wantOffset)
	}
	rawHistory := showArray(t, fields["history"])
	if len(rawHistory) != len(want.History) {
		t.Fatalf("%s history = %s, want %d entries", label, fields["history"], len(want.History))
	}
	for i, rawEntry := range rawHistory {
		ibsRequireEntry(t, fmt.Sprintf("%s.history[%d]", label, i), rawEntry, want.History[i])
	}
}

func ibsRequireUnitIntroducedBy(t *testing.T, e *showEnv, as string, id ItemID) json.RawMessage {
	t.Helper()
	raw := e.rawOK(as, map[string]string{"item": strconv.Itoa(int(id))})
	fields := showObject(t, raw)
	intro, ok := fields["introduced_by"]
	if !ok {
		t.Fatalf("unit %d response has no introduced_by: %s", id, raw)
	}
	return intro
}

func ibsTestCallOK(t *testing.T, e *showEnv, as, name string, args any) {
	t.Helper()
	res := e.f.call(t, as, name, args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.%s as %s: status = %d, code = %q, body = %s", name, as, res.Status, res.Code, res.Body)
	}
}

func ibsTestUpdateIntroducedBy(t *testing.T, e *showEnv, as string, id ItemID, value map[string]any) {
	t.Helper()
	ibsTestCallOK(t, e, as, "update", map[string]any{
		"item":          strconv.Itoa(int(id)),
		"introduced_by": value,
	})
}

func ibsUnitSummary(id ItemID, title string, issue int, project string, status string) ledgerItem {
	return ledgerItem{
		ID:     int64(id),
		Kind:   KindUnit,
		Title:  title,
		Issue:  createString(fmt.Sprintf("%s#%d", project, issue)),
		Status: status,
	}
}

// TestIntroducedByShowRegistrationAndHistory checks ledger.show reports the
// current introduced_by and earlier values in change order with local times and
// current session names.
func TestIntroducedByShowRegistrationAndHistory(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.sessions.add("lib-architect", e.lib)
	unit15 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 15", "issue": 15})[0]
	unit8 := e.create("lib-architect", "other/lib", map[string]any{"kind": "unit", "title": "Unit 8", "issue": 8})[0]
	unit12 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 12", "issue": 12})[0]
	createAt := e.f.clock.Now()
	unit70 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 70", "issue": 70,
		"introduced_by": map[string]any{"items": []string{"#15", "other/lib#8"}},
	})[0]
	work := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 70", "parent": strconv.Itoa(int(unit70)),
	})[0]

	summary15 := ibsUnitSummary(unit15, "Unit 15", 15, "example/app", EventCreated.Label())
	summary8 := ibsUnitSummary(unit8, "Unit 8", 8, "other/lib", EventCreated.Label())
	summary12 := ibsUnitSummary(unit12, "Unit 12", 12, "example/app", EventCreated.Label())
	wantInitialItems := []ledgerItem{summary15, summary8}
	if unit15 > unit8 {
		wantInitialItems = []ledgerItem{summary8, summary15}
	}

	e.f.clock.Advance(time.Hour)
	update1At := e.f.clock.Now()
	ibsTestUpdateIntroducedBy(t, e, "engineer-1", unit70, map[string]any{"unknown": "日志不全"})
	rawAfter1 := ibsRequireUnitIntroducedBy(t, e, "engineer-2", unit70)
	ibsRequireIntroducedBy(t, "introduced_by after first update", rawAfter1, ibsTestIntroducedBy{
		Items:   []ledgerItem{},
		Unknown: "日志不全",
		At:      update1At,
		By:      "engineer-1",
		History: []ibsTestEntry{{
			Items:   wantInitialItems,
			Unknown: "",
			At:      createAt,
			By:      "architect",
		}},
	})

	e.f.clock.Advance(time.Hour)
	update2At := e.f.clock.Now()
	ibsTestUpdateIntroducedBy(t, e, "architect", unit70, map[string]any{"items": []string{"#12"}})
	e.f.clock.Advance(time.Hour)
	update3At := e.f.clock.Now()
	ibsTestUpdateIntroducedBy(t, e, "engineer-1", unit70, map[string]any{"unknown": "日志不全"})
	e.event("architect", newEvent{Item: unit70, Event: EventCompleted})

	wantBeforeRename := ibsTestIntroducedBy{
		Items:   []ledgerItem{},
		Unknown: "日志不全",
		At:      update3At,
		By:      "engineer-1",
		History: []ibsTestEntry{
			{Items: wantInitialItems, Unknown: "", At: createAt, By: "architect"},
			{Items: []ledgerItem{}, Unknown: "日志不全", At: update1At, By: "engineer-1"},
			{Items: []ledgerItem{summary12}, Unknown: "", At: update2At, By: "architect"},
		},
	}
	rawFinal := ibsRequireUnitIntroducedBy(t, e, "engineer-2", unit70)
	ibsRequireIntroducedBy(t, "introduced_by after three updates", rawFinal, wantBeforeRename)
	if got := showDecode(t, e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(unit70))})); got.Item.Status != EventCompleted.Label() {
		t.Errorf("unit 70 status = %q, want %q", got.Item.Status, EventCompleted.Label())
	}
	if detail := e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(unit70))}); !strings.Contains(string(detail), `"introduced_by"`) {
		t.Errorf("ended unit response lost introduced_by: %s", detail)
	}
	if workRaw := e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(work))}); strings.Contains(string(workRaw), `"introduced_by"`) {
		t.Errorf("work item response has introduced_by: %s", workRaw)
	}

	wtRenameSession(t, e, "architect", "architect-renamed")
	wtRenameSession(t, e, "engineer-1", "engineer-renamed")
	wantAfterRename := ibsTestIntroducedBy{
		Items:   []ledgerItem{},
		Unknown: "日志不全",
		At:      update3At,
		By:      "engineer-renamed",
		History: []ibsTestEntry{
			{Items: wantInitialItems, Unknown: "", At: createAt, By: "architect-renamed"},
			{Items: []ledgerItem{}, Unknown: "日志不全", At: update1At, By: "engineer-renamed"},
			{Items: []ledgerItem{summary12}, Unknown: "", At: update2At, By: "architect-renamed"},
		},
	}
	rawRenamed := ibsRequireUnitIntroducedBy(t, e, "engineer-2", unit70)
	ibsRequireIntroducedBy(t, "introduced_by after session rename", rawRenamed, wantAfterRename)
}

// TestIntroducedByShowUnregisteredAndKinds checks unregistered units report
// null, tasks and work items omit the key, and list responses stay unchanged.
func TestIntroducedByShowUnregisteredAndKinds(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task 9", "issue": 9})[0]
	plain := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Plain unit", "issue": 71, "parent": strconv.Itoa(int(task)),
	})[0]
	work := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 71", "parent": strconv.Itoa(int(plain)),
	})[0]
	registered := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unknown unit", "issue": 72, "parent": strconv.Itoa(int(task)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	})[0]
	crossUnit := e.create("web-architect", "example/web", map[string]any{
		"kind": "unit", "title": "Web unit", "issue": 5,
	})[0]
	crossWork := e.create("web-architect", "example/web", map[string]any{
		"kind": "work-item", "title": "Web work", "parent": strconv.Itoa(int(crossUnit)),
	})[0]

	plainRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(plain))})
	showAssertKeys(t, "plain unit response", plainRaw,
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
	plainMap := showObject(t, plainRaw)
	showAssertNull(t, "plain unit introduced_by", plainMap["introduced_by"])
	showAssertEmptyArray(t, "plain unit origin_traces", plainMap["origin_traces"])

	regRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(registered))})
	ibsRequireIntroducedBy(t, "registered unit introduced_by", showObject(t, regRaw)["introduced_by"],
		ibsTestIntroducedBy{
			Items:   []ledgerItem{},
			Unknown: "日志不全",
			At:      e.f.clock.Now(),
			By:      "architect",
			History: []ibsTestEntry{},
		})
	if got := string(showObject(t, showObject(t, regRaw)["introduced_by"])["history"]); got != "[]" {
		t.Errorf("registered unit history = %s, want []", got)
	}
	if got := string(showObject(t, showObject(t, regRaw)["introduced_by"])["items"]); got != "[]" {
		t.Errorf("registered unit items = %s, want []", got)
	}

	taskRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(task))})
	showAssertKeys(t, "task response", taskRaw,
		"item", "children", "summary", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
	if _, ok := showObject(t, taskRaw)["introduced_by"]; ok {
		t.Errorf("task response includes introduced_by: %s", taskRaw)
	}

	workRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(work))})
	showAssertKeys(t, "work response", workRaw,
		"item", "parent", "start_met", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
	if _, ok := showObject(t, workRaw)["introduced_by"]; ok {
		t.Errorf("work item response includes introduced_by: %s", workRaw)
	}
	workMap := showObject(t, workRaw)
	showAssertKeys(t, "work parent", workMap["parent"], "id", "kind", "title", "issue", "status")

	crossUnitRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(crossUnit))})
	showAssertNull(t, "cross-project unit introduced_by", showObject(t, crossUnitRaw)["introduced_by"])
	crossChildren := showArray(t, showObject(t, crossUnitRaw)["children"])
	if len(crossChildren) != 1 {
		t.Fatalf("cross-project unit children = %d, want 1", len(crossChildren))
	}
	var crossWorkSummary ledgerItem
	if err := json.Unmarshal(crossChildren[0], &crossWorkSummary); err != nil {
		t.Fatalf("decoding cross-project work summary: %v", err)
	}
	if crossWorkSummary.ID != int64(crossWork) || crossWorkSummary.Kind != KindWorkItem ||
		crossWorkSummary.Title != "Web work" || crossWorkSummary.Status != EventCreated.Label() {
		t.Errorf("cross-project work summary = %+v, want item %d Web work", crossWorkSummary, crossWork)
	}

	listRaw := e.rawOK("engineer-1", map[string]string{})
	showAssertKeys(t, "project list response", listRaw, hcShowProjectKeys...)
	if strings.Contains(string(listRaw), `"introduced_by"`) {
		t.Errorf("project list response includes introduced_by")
	}
	items := showArray(t, showObject(t, listRaw)["items"])
	for i, raw := range items {
		showAssertKeys(t, fmt.Sprintf("list item %d", i), raw, hcListItemKeys...)
	}
}

// TestIntroducedByShowQueryCountIndependentOfHistory checks the query count of
// a unit detail is the same with no history entries and with four.
func TestIntroducedByShowQueryCountIndependentOfHistory(t *testing.T) {
	t.Parallel()
	build := func(updates int) (*showEnv, ItemID) {
		e := newShowEnv(t)
		e.create("architect", "", map[string]any{"kind": "unit", "title": "Origin 15", "issue": 15})
		e.create("architect", "other/lib", map[string]any{"kind": "unit", "title": "Origin 8", "issue": 8})
		unit := e.create("architect", "", map[string]any{
			"kind": "unit", "title": "Target", "issue": 70,
			"introduced_by": map[string]any{"items": []string{"#15", "other/lib#8"}},
		})[0]
		for i := 0; i < updates; i++ {
			e.f.clock.Advance(time.Minute)
			value := map[string]any{"unknown": fmt.Sprintf("unknown %d", i)}
			if i%2 == 1 {
				value = map[string]any{"items": []string{"#15"}}
			}
			ibsTestUpdateIntroducedBy(t, e, "architect", unit, value)
		}
		return e, unit
	}
	shortEnv, shortUnit := build(0)
	longEnv, longUnit := build(4)

	shortCount := loadTestCountQueries(t, shortEnv.f.db, func() {
		_ = shortEnv.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(shortUnit))})
	})
	longCount := loadTestCountQueries(t, longEnv.f.db, func() {
		_ = longEnv.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(longUnit))})
	})
	if shortCount == 0 || shortCount != longCount {
		t.Errorf("show unit queries with 0 history entries = %d, with 4 = %d, want equal and positive", shortCount, longCount)
	}
}
