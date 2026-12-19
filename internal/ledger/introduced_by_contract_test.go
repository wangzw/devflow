package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type ibcValue struct {
	Items   []ItemID
	Unknown string
	At      time.Time
	By      session.SessionID
}

func ibcEqual(a, b ibcValue) bool {
	return slices.Equal(a.Items, b.Items) && a.Unknown == b.Unknown &&
		a.At.Equal(b.At) && a.By == b.By
}

func ibcRequireEqual(t *testing.T, label string, got, want ibcValue) {
	t.Helper()
	if !ibcEqual(got, want) {
		t.Errorf("%s = %+v, want %+v", label, got, want)
	}
}

func ibcSnapshot(t *testing.T, label string, raw json.RawMessage) ibcValue {
	t.Helper()
	showAssertKeys(t, label, raw, "items", "unknown", "at", "by")
	fields := showObject(t, raw)
	if got := strings.TrimSpace(string(fields["items"])); got == "null" {
		t.Errorf("%s items = null, want array", label)
	}
	var snapshot DefectOriginSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decoding %s: %v", label, err)
	}
	return ibcValue{Items: snapshot.Items, Unknown: snapshot.Unknown, At: snapshot.At.UTC(), By: snapshot.By}
}

type ibcShownEntry struct {
	Items   []ledgerItem `json:"items"`
	Unknown string       `json:"unknown"`
	At      time.Time    `json:"at"`
	By      string       `json:"by"`
}

type ibcShown struct {
	Items   []ledgerItem
	Unknown string
	At      time.Time
	By      string
	History []ibcShownEntry
}

func ibcSessionID(t *testing.T, e *showEnv, name string) session.SessionID {
	t.Helper()
	if name == "service" {
		return 0
	}
	s, err := e.f.sessions.ByName(nil, name)
	if err != nil {
		t.Fatalf("looking up session %q: %v", name, err)
	}
	return s.ID
}

func ibcValueFromItems(t *testing.T, e *showEnv, items []ledgerItem, unknown string, at time.Time, by string) ibcValue {
	t.Helper()
	ids := make([]ItemID, len(items))
	for i, item := range items {
		ids[i] = ItemID(item.ID)
	}
	return ibcValue{Items: ids, Unknown: unknown, At: at.UTC(), By: ibcSessionID(t, e, by)}
}

func ibcShow(t *testing.T, e *showEnv, raw json.RawMessage) (ibcValue, []ibcValue) {
	t.Helper()
	introRaw, ok := showObject(t, raw)["introduced_by"]
	if !ok {
		t.Fatalf("response has no introduced_by: %s", raw)
	}
	showAssertKeys(t, "introduced_by", introRaw, "items", "unknown", "at", "by", "history")
	fields := showObject(t, introRaw)
	if got := strings.TrimSpace(string(fields["items"])); got == "null" {
		t.Errorf("introduced_by items = null, want array")
	}
	var shown ibcShown
	if err := json.Unmarshal(introRaw, &shown); err != nil {
		t.Fatalf("decoding introduced_by %s: %v", introRaw, err)
	}
	current := ibcValueFromItems(t, e, shown.Items, shown.Unknown, shown.At, shown.By)
	historyRaw := showArray(t, fields["history"])
	history := make([]ibcValue, 0, len(historyRaw))
	for i, rawEntry := range historyRaw {
		label := fmt.Sprintf("introduced_by.history[%d]", i)
		showAssertKeys(t, label, rawEntry, "items", "unknown", "at", "by")
		var entry ibcShownEntry
		if err := json.Unmarshal(rawEntry, &entry); err != nil {
			t.Fatalf("decoding %s: %v", label, err)
		}
		history = append(history, ibcValueFromItems(t, e, entry.Items, entry.Unknown, entry.At, entry.By))
	}
	return current, history
}

func ibcChangeSnapshots(t *testing.T, data ItemUpdatedData) (ibcValue, ibcValue) {
	t.Helper()
	beforeRaw, ok := data.Before["introduced_by"]
	if !ok {
		t.Fatalf("item-updated before is missing introduced_by")
	}
	afterRaw, ok := data.After["introduced_by"]
	if !ok {
		t.Fatalf("item-updated after is missing introduced_by")
	}
	return ibcSnapshot(t, "item-updated before introduced_by", beforeRaw),
		ibcSnapshot(t, "item-updated after introduced_by", afterRaw)
}

func ibcCallUpdate(t *testing.T, e *showEnv, as string, args map[string]any) toolResult {
	t.Helper()
	return e.f.call(t, as, "update", args)
}

// TestIntroducedByContractLifecycle checks the cross-project history case
// matches item-updated changes and invalid writes are rejected unchanged.
func TestIntroducedByContractLifecycle(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.sessions.add("lib-architect", e.lib)
	unit15 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 15", "issue": 15})[0]
	unit8 := e.create("lib-architect", "other/lib", map[string]any{"kind": "unit", "title": "Unit 8", "issue": 8})[0]
	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task 9", "issue": 9})[0]
	createAt := e.f.clock.Now()
	unit70 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 70", "issue": 70,
		"introduced_by": map[string]any{"items": []string{"#15", "other/lib#8"}},
	})[0]
	work := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work 41", "parent": strconv.Itoa(int(unit70)),
	})[0]
	baseline := hcLastSeq(t, e.f)

	e.f.clock.Advance(time.Hour)
	update1At := e.f.clock.Now()
	res := ibcCallUpdate(t, e, "engineer-1", map[string]any{
		"item":          strconv.Itoa(int(unit70)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("first update status = %d, body = %s", res.Status, res.Body)
	}
	e.f.clock.Advance(time.Hour)
	update2At := e.f.clock.Now()
	res = ibcCallUpdate(t, e, "architect", map[string]any{
		"item":          strconv.Itoa(int(unit70)),
		"introduced_by": map[string]any{"items": []string{"other/lib#8"}},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("second update status = %d, body = %s", res.Status, res.Body)
	}

	changes := hcChanges(t, e.f, baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after two updates = %d, want 2: %+v", len(changes), changes)
	}
	data1 := huRequireUpdated(t, changes[0], []string{"introduced_by"})
	data2 := huRequireUpdated(t, changes[1], []string{"introduced_by"})
	before1, after1 := ibcChangeSnapshots(t, data1)
	before2, after2 := ibcChangeSnapshots(t, data2)
	wantInitial := ibcValue{Items: []ItemID{unit15, unit8}, Unknown: "", At: createAt, By: e.architect}
	if unit8 < unit15 {
		wantInitial.Items = []ItemID{unit8, unit15}
	}
	wantUnknown := ibcValue{Items: []ItemID{}, Unknown: "日志不全", At: update1At, By: e.engineer1}
	wantCross := ibcValue{Items: []ItemID{unit8}, Unknown: "", At: update2At, By: e.architect}
	ibcRequireEqual(t, "first update before", before1, wantInitial)
	ibcRequireEqual(t, "first update after", after1, wantUnknown)
	ibcRequireEqual(t, "second update before", before2, wantUnknown)
	ibcRequireEqual(t, "second update after", after2, wantCross)

	rawShow := e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(unit70))})
	current, history := ibcShow(t, e, rawShow)
	ibcRequireEqual(t, "show current", current, wantCross)
	if len(history) != 2 {
		t.Fatalf("show history = %d, want 2: %+v", len(history), history)
	}
	ibcRequireEqual(t, "show history[0]", history[0], before1)
	ibcRequireEqual(t, "show history[1]", history[1], before2)
	ibcRequireEqual(t, "show history[1] after", history[1], after1)
	ibcRequireEqual(t, "show history before", history[0], wantInitial)
	showMap := showObject(t, showObject(t, rawShow)["introduced_by"])
	if got := string(showMap["items"]); !strings.Contains(got, `"issue":"other/lib#8"`) || !strings.Contains(got, `"id":`+strconv.Itoa(int(unit8))) {
		t.Errorf("show current items = %s, want cross-project unit 8 summary", got)
	}

	rejections := []struct {
		name    string
		item    ItemID
		value   any
		details []string
	}{
		{name: "task", item: task, value: map[string]any{"items": []string{strconv.Itoa(int(unit15))}}, details: []string{"unit", "Task 9"}},
		{name: "work item", item: work, value: map[string]any{"items": []string{strconv.Itoa(int(unit15))}}, details: []string{"unit", "Work 41"}},
		{name: "self", item: unit70, value: map[string]any{"items": []string{"#70"}}, details: []string{"itself"}},
		{name: "unknown without reason", item: unit70, value: map[string]any{"unknown": " \t"}, details: []string{"items", "unknown"}},
		{name: "both", item: unit70, value: map[string]any{"items": []string{strconv.Itoa(int(unit15))}, "unknown": "日志不全"}, details: []string{"both"}},
	}
	dumpBeforeRejections := dbtest.Dump(t, e.f.db)
	seqBeforeRejections := hcLastSeq(t, e.f)
	for _, tc := range rejections {
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			res := ibcCallUpdate(t, e, "architect", map[string]any{
				"item":          strconv.Itoa(int(tc.item)),
				"introduced_by": tc.value,
			})
			if res.Status == http.StatusOK {
				t.Fatalf("update succeeded, want invalid-argument; body = %s", res.Body)
			}
			if res.Code != apperr.InvalidArgument {
				t.Fatalf("update code = %q, want %q; body = %s", res.Code, apperr.InvalidArgument, res.Body)
			}
			var problem struct {
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(res.Body, &problem); err != nil {
				t.Fatalf("decoding problem %s: %v", res.Body, err)
			}
			for _, part := range tc.details {
				if !strings.Contains(problem.Detail, part) {
					t.Errorf("detail = %q, does not contain %q", problem.Detail, part)
				}
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Errorf("rejected update changed the database")
			}
		})
	}
	if after := dbtest.Dump(t, e.f.db); after != dumpBeforeRejections {
		t.Errorf("rejected updates changed the database")
	}
	if seq := hcLastSeq(t, e.f); seq != seqBeforeRejections {
		t.Errorf("rejected updates last sequence = %d, want %d", seq, seqBeforeRejections)
	}
	currentAfter, historyAfter := ibcShow(t, e, e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(unit70))}))
	ibcRequireEqual(t, "current after rejections", currentAfter, wantCross)
	if len(historyAfter) != 2 {
		t.Errorf("history after rejections = %d, want 2", len(historyAfter))
	}
}

// TestIntroducedByContractShowKeySets checks exact detail keys for units, tasks
// and work items and the nested introduced_by and item summary key sets.
func TestIntroducedByContractShowKeySets(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Task", "issue": 10})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit", "issue": 11, "parent": strconv.Itoa(int(task)),
		"introduced_by": map[string]any{"unknown": "日志不全"},
	})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work", "parent": strconv.Itoa(int(unit)),
	})[0]
	unregistered := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Plain", "issue": 12, "parent": strconv.Itoa(int(task)),
	})[0]
	e.f.clock.Advance(time.Minute)
	res := ibcCallUpdate(t, e, "engineer-1", map[string]any{
		"item":          strconv.Itoa(int(unit)),
		"introduced_by": map[string]any{"items": []string{strconv.Itoa(int(unregistered))}},
	})
	if res.Status != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", res.Status, res.Body)
	}

	unitRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(unit))})
	showAssertKeys(t, "unit response", unitRaw,
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
	unitMap := showObject(t, unitRaw)
	showAssertEmptyArray(t, "unit origin_traces", unitMap["origin_traces"])
	introMap := showObject(t, unitMap["introduced_by"])
	showAssertKeys(t, "introduced_by", unitMap["introduced_by"], "items", "unknown", "at", "by", "history")
	history := showArray(t, introMap["history"])
	if len(history) != 1 {
		t.Fatalf("introduced_by history = %d, want 1", len(history))
	}
	showAssertKeys(t, "introduced_by.history[0]", history[0], "items", "unknown", "at", "by")
	for label, rawItems := range map[string]json.RawMessage{
		"introduced_by.items":            introMap["items"],
		"introduced_by.history[0].items": showObject(t, history[0])["items"],
	} {
		for i, raw := range showArray(t, rawItems) {
			showAssertKeys(t, fmt.Sprintf("%s[%d]", label, i), raw, "id", "kind", "title", "issue", "status")
		}
	}

	plainRaw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(unregistered))})
	showAssertKeys(t, "plain unit response", plainRaw,
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
	showAssertNull(t, "plain unit introduced_by", showObject(t, plainRaw)["introduced_by"])
	showAssertEmptyArray(t, "plain unit origin_traces", showObject(t, plainRaw)["origin_traces"])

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
}

func ibcReadSchemas(t *testing.T, name string) map[string]map[string]json.RawMessage {
	t.Helper()
	path := filepath.Join("openapi", name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var document struct {
		Components struct {
			Schemas map[string]map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	return document.Components.Schemas
}

func ibcRequireProperty(t *testing.T, schemas map[string]map[string]json.RawMessage, schemaName, property, refPart string) {
	t.Helper()
	schema, ok := schemas[schemaName]
	if !ok {
		t.Fatalf("missing schema %s", schemaName)
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(schema["properties"], &properties); err != nil {
		t.Fatalf("decoding properties of %s: %v", schemaName, err)
	}
	raw, ok := properties[property]
	if !ok {
		t.Fatalf("schema %s is missing property %s", schemaName, property)
	}
	if refPart != "" && !strings.Contains(string(raw), refPart) {
		t.Errorf("%s.%s = %s, want reference to %s", schemaName, property, raw, refPart)
	}
}

func ibcRequireNullableRefProperty(t *testing.T, schemas map[string]map[string]json.RawMessage, schemaName, property, wantRef string) {
	t.Helper()
	schema, ok := schemas[schemaName]
	if !ok {
		t.Fatalf("missing schema %s", schemaName)
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(schema["properties"], &properties); err != nil {
		t.Fatalf("decoding properties of %s: %v", schemaName, err)
	}
	raw, ok := properties[property]
	if !ok {
		t.Fatalf("schema %s is missing property %s", schemaName, property)
	}
	var shown struct {
		Ref   string `json:"$ref"`
		AnyOf []struct {
			Type string `json:"type"`
			Ref  string `json:"$ref"`
		} `json:"anyOf"`
	}
	if err := json.Unmarshal(raw, &shown); err != nil {
		t.Fatalf("decoding %s.%s schema: %v", schemaName, property, err)
	}
	if shown.Ref != "" {
		t.Errorf("%s.%s = %s, want a nullable anyOf instead of a bare $ref", schemaName, property, raw)
	}
	nullAllowed := false
	refFound := false
	for _, alternative := range shown.AnyOf {
		switch {
		case alternative.Type == "null":
			nullAllowed = true
		case alternative.Ref == wantRef:
			refFound = true
		default:
			t.Errorf("%s.%s has unexpected anyOf alternative %+v", schemaName, property, alternative)
		}
	}
	if !nullAllowed {
		t.Errorf("%s.%s = %s, want anyOf to allow null", schemaName, property, raw)
	}
	if !refFound {
		t.Errorf("%s.%s = %s, want anyOf to reference %s", schemaName, property, raw, wantRef)
	}
	var required []string
	if err := json.Unmarshal(schema["required"], &required); err == nil {
		for _, name := range required {
			if name == property {
				t.Errorf("schema %s requires %s, but tasks and work items omit it", schemaName, property)
			}
		}
	}
}

// TestIntroducedByContractFragments checks the generated OpenAPI fragments
// publish the introduced_by input and output schemas.
func TestIntroducedByContractFragments(t *testing.T) {
	t.Parallel()
	create := ibcReadSchemas(t, "ledger_create.json")
	for _, name := range []string{"ledgerIntroducedByInput"} {
		if _, ok := create[name]; !ok {
			t.Errorf("ledger_create.json is missing schema %s", name)
		}
	}
	ibcRequireProperty(t, create, "ledgerIntroducedByInput", "items", "")
	ibcRequireProperty(t, create, "ledgerIntroducedByInput", "unknown", "")
	ibcRequireProperty(t, create, "ledgerCreateItemInput", "introduced_by", "ledgerIntroducedByInput")

	update := ibcReadSchemas(t, "ledger_update.json")
	if _, ok := update["ledgerIntroducedByInput"]; !ok {
		t.Errorf("ledger_update.json is missing schema ledgerIntroducedByInput")
	}
	ibcRequireProperty(t, update, "ledgerUpdateBody", "introduced_by", "ledgerIntroducedByInput")

	show := ibcReadSchemas(t, "ledger_show.json")
	for _, name := range []string{"ledgerIntroducedBy", "ledgerIntroducedByHistory"} {
		if _, ok := show[name]; !ok {
			t.Errorf("ledger_show.json is missing schema %s", name)
		}
	}
	ibcRequireProperty(t, show, "ledgerIntroducedByHistory", "items", "")
	ibcRequireProperty(t, show, "ledgerIntroducedByHistory", "unknown", "")
	ibcRequireProperty(t, show, "ledgerIntroducedByHistory", "at", "")
	ibcRequireProperty(t, show, "ledgerIntroducedByHistory", "by", "")
	ibcRequireProperty(t, show, "ledgerIntroducedBy", "history", "ledgerIntroducedByHistory")
	ibcRequireNullableRefProperty(t, show, "ledgerShowOutput", "introduced_by", "#/components/schemas/ledgerIntroducedBy")
}
