package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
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

func wtStartOK(t *testing.T, e *showEnv, as string, args map[string]any) (ledgerStartWaitOutput, json.RawMessage) {
	t.Helper()
	res := e.f.call(t, as, "ledger.start_wait", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.start_wait status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerStartWaitOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.start_wait response %s: %v", res.Body, err)
	}
	return out, res.Body
}

func wtEndOK(t *testing.T, e *showEnv, as string, args map[string]any) (ledgerEndWaitOutput, json.RawMessage) {
	t.Helper()
	res := e.f.call(t, as, "ledger.end_wait", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.end_wait status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerEndWaitOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.end_wait response %s: %v", res.Body, err)
	}
	return out, res.Body
}

func wtFail(
	t *testing.T,
	e *showEnv,
	as, tool string,
	args any,
	want apperr.Code,
	contains ...string,
) string {
	t.Helper()
	res := e.f.call(t, as, tool, args)
	if res.Status == http.StatusOK {
		t.Fatalf("%s succeeded, want code %q; body = %s", tool, want, res.Body)
	}
	if res.Code != want {
		t.Fatalf("%s status = %d, code = %q, want %q; body = %s", tool, res.Status, res.Code, want, res.Body)
	}
	if res.Status != apperr.Status(want) {
		t.Errorf("%s HTTP status = %d, want %d for code %q", tool, res.Status, apperr.Status(want), want)
	}
	var problem struct {
		Detail string `json:"detail"`
	}
	if len(res.Body) > 0 {
		if err := json.Unmarshal(res.Body, &problem); err != nil {
			t.Fatalf("%s error body %s is not a problem document: %v", tool, res.Body, err)
		}
	}
	for _, text := range contains {
		if !strings.Contains(problem.Detail, text) {
			t.Errorf("%s detail %q does not contain %q", tool, problem.Detail, text)
		}
	}
	return problem.Detail
}

func wtWaitCount(t *testing.T, e *showEnv) int {
	t.Helper()
	return len(waitsQuery(t, e.f, WaitFilter{}))
}

func wtChangeCount(t *testing.T, e *showEnv) int {
	t.Helper()
	var count int64
	if err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Raw("SELECT COUNT(*) FROM ledger_changes").Scan(&count).Error
	}); err != nil {
		t.Fatalf("counting ledger changes: %v", err)
	}
	return int(count)
}

func mustMarshalJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %+v: %v", value, err)
	}
	return raw
}

func wtAssertWaitKeys(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	showAssertKeys(t, label, raw,
		"id", "item", "kind", "waited_session", "waited_item", "reason",
		"started_at", "started_by", "start_occurred_at",
		"ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio")
}

func wtAssertItemKeys(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	showAssertKeys(t, label, raw, "id", "kind", "title", "issue", "status")
}

func wtUnit(t *testing.T, e *showEnv, as, title string, events ...Event) ItemID {
	t.Helper()
	id := e.create(as, "", map[string]any{"kind": "unit", "title": title})[0]
	wtAddEvents(t, e, as, id, events...)
	return id
}

func wtWorkItem(t *testing.T, e *showEnv, as, title string, parent ItemID, events ...Event) ItemID {
	t.Helper()
	id := e.create(as, "", map[string]any{
		"kind": "work-item", "title": title, "parent": fmt.Sprint(parent),
	})[0]
	wtAddEvents(t, e, as, id, events...)
	return id
}

func wtAddEvents(t *testing.T, e *showEnv, as string, id ItemID, events ...Event) {
	t.Helper()
	for _, event := range events {
		evt := newEvent{Item: id, Event: event}
		if event == EventSubmitted || event == EventLanded {
			evt.Commit = "c1"
		}
		e.event(as, evt)
	}
}

func wtWaitByID(t *testing.T, e *showEnv, id int64) Wait {
	t.Helper()
	waits := waitsQuery(t, e.f, WaitFilter{})
	for _, wait := range waits {
		if int64(wait.ID) == id {
			return wait
		}
	}
	t.Fatalf("wait %d not found in %+v", id, waits)
	return Wait{}
}

func wtWaitIDsFromRaw(t *testing.T, raw json.RawMessage) []int64 {
	t.Helper()
	var waits []ledgerWait
	if err := json.Unmarshal(raw, &waits); err != nil {
		t.Fatalf("decoding waits %s: %v", raw, err)
	}
	ids := make([]int64, len(waits))
	for i, wait := range waits {
		ids[i] = wait.ID
	}
	return ids
}

func wtRawWaitByID(t *testing.T, raw json.RawMessage, id int64) map[string]json.RawMessage {
	t.Helper()
	for _, entry := range showArray(t, raw) {
		obj := showObject(t, entry)
		var got int64
		if err := json.Unmarshal(obj["id"], &got); err != nil {
			t.Fatalf("decoding wait id from %s: %v", entry, err)
		}
		if got == id {
			return obj
		}
	}
	t.Fatalf("wait %d not found in %s", id, raw)
	return nil
}

func wtRenameSession(t *testing.T, e *showEnv, oldName, newName string) {
	t.Helper()
	e.f.sessions.mu.Lock()
	defer e.f.sessions.mu.Unlock()
	current, ok := e.f.sessions.byName[oldName]
	if !ok {
		t.Fatalf("session %q is not registered", oldName)
	}
	delete(e.f.sessions.byName, oldName)
	current.Name = newName
	e.f.sessions.byID[current.ID] = current
	e.f.sessions.byName[newName] = current
}

// TestWaitToolsDeclarationAndOpenAPI checks both wait tools are registered, named and exported with consistent fragments.
func TestWaitToolsDeclarationAndOpenAPI(t *testing.T) {
	t.Parallel()
	byID := make(map[string]tool)
	for _, tl := range tools() {
		if tl.implemented() {
			byID[tl.operation.Descriptor().ID] = tl
		}
	}
	for _, spec := range []struct {
		id, path, summaryPart     string
		inputSchema, outputSchema string
	}{
		{"ledger.start_wait", "/ledger/start_wait", "wait", "ledgerStartWaitBody", "ledgerStartWaitOutput"},
		{"ledger.end_wait", "/ledger/end_wait", "wait", "ledgerEndWaitBody", "ledgerEndWaitOutput"},
	} {
		tl, ok := byID[spec.id]
		if !ok {
			t.Fatalf("tools() lacks implemented tool %s", spec.id)
		}
		desc := tl.operation.Descriptor()
		if desc.Method != http.MethodPost || desc.Path != spec.path {
			t.Errorf("%s method/path = %s %s, want POST %s", spec.id, desc.Method, desc.Path, spec.path)
		}
		if tl.spec.Endpoint != apiEndpoint || tl.spec.Prefix != "api" || tl.spec.Version != "v1" {
			t.Errorf("%s spec = %+v", spec.id, tl.spec)
		}
		if !strings.Contains(strings.ToLower(desc.Summary), spec.summaryPart) ||
			strings.TrimSpace(desc.Description) == "" {
			t.Errorf("%s summary/description = %q / %q", spec.id, desc.Summary, desc.Description)
		}

		var document struct {
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(tl.spec.Document, &document); err != nil {
			t.Fatalf("decoding %s fragment: %v", spec.id, err)
		}
		if _, ok := document.Paths[spec.path]["post"]; !ok {
			t.Errorf("%s fragment lacks POST %s", spec.id, spec.path)
		}
		if _, ok := document.Components.Schemas[spec.inputSchema]; !ok {
			t.Errorf("%s fragment lacks %s", spec.id, spec.inputSchema)
		}
		if _, ok := document.Components.Schemas[spec.outputSchema]; !ok {
			t.Errorf("%s fragment lacks %s", spec.id, spec.outputSchema)
		}
		if _, ok := document.Components.Schemas["ledgerWait"]; !ok {
			t.Errorf("%s fragment lacks ledgerWait", spec.id)
		}
	}

	var startDoc, endDoc, showDoc struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	for label, raw := range map[string][]byte{
		"start": ledgerStartWaitDocument,
		"end":   ledgerEndWaitDocument,
		"show":  ledgerShowDocument,
	} {
		var decoded struct {
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decoding %s fragment: %v", label, err)
		}
		switch label {
		case "start":
			startDoc.Components.Schemas = decoded.Components.Schemas
		case "end":
			endDoc.Components.Schemas = decoded.Components.Schemas
		case "show":
			showDoc.Components.Schemas = decoded.Components.Schemas
		}
	}

	type schemaShape struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
		Type                 json.RawMessage            `json:"type"`
		AnyOf                []json.RawMessage          `json:"anyOf"`
		Format               string                     `json:"format"`
		Items                json.RawMessage            `json:"items"`
	}
	decodeSchema := func(label string, raw json.RawMessage) schemaShape {
		t.Helper()
		var shape schemaShape
		if err := json.Unmarshal(raw, &shape); err != nil {
			t.Fatalf("decoding schema %s: %v", label, err)
		}
		return shape
	}
	typeAllowsNull := func(raw json.RawMessage) bool {
		var single string
		if err := json.Unmarshal(raw, &single); err == nil {
			return single == "null"
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err == nil {
			for _, name := range list {
				if name == "null" {
					return true
				}
			}
		}
		return false
	}
	schemaIsNullable := func(label string, raw json.RawMessage) bool {
		t.Helper()
		shape := decodeSchema(label, raw)
		if typeAllowsNull(shape.Type) {
			return true
		}
		for _, alternative := range shape.AnyOf {
			alt := decodeSchema(label+" anyOf", alternative)
			if typeAllowsNull(alt.Type) {
				return true
			}
		}
		return false
	}
	assertProperties := func(label string, got map[string]json.RawMessage, want ...string) {
		t.Helper()
		keys := make([]string, 0, len(got))
		for key := range got {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		expected := append([]string(nil), want...)
		sort.Strings(expected)
		if strings.Join(keys, ",") != strings.Join(expected, ",") {
			t.Errorf("%s properties = %v, want %v", label, keys, expected)
		}
	}
	assertRequired := func(label string, got []string, want ...string) {
		t.Helper()
		sortedGot := append([]string(nil), got...)
		sort.Strings(sortedGot)
		sortedWant := append([]string(nil), want...)
		sort.Strings(sortedWant)
		if strings.Join(sortedGot, ",") != strings.Join(sortedWant, ",") {
			t.Errorf("%s required = %v, want %v", label, got, want)
		}
	}

	startBody := decodeSchema("ledgerStartWaitBody", startDoc.Components.Schemas["ledgerStartWaitBody"])
	assertProperties("ledgerStartWaitBody", startBody.Properties,
		"project", "item", "kind", "waited_session", "waited_item", "reason", "occurred_at")
	assertRequired("ledgerStartWaitBody", startBody.Required, "kind", "reason")
	if startBody.AdditionalProperties == nil || *startBody.AdditionalProperties {
		t.Errorf("ledgerStartWaitBody additionalProperties = %v, want false", startBody.AdditionalProperties)
	}

	endBody := decodeSchema("ledgerEndWaitBody", endDoc.Components.Schemas["ledgerEndWaitBody"])
	assertProperties("ledgerEndWaitBody", endBody.Properties, "wait", "occurred_at")
	assertRequired("ledgerEndWaitBody", endBody.Required, "wait")
	if endBody.AdditionalProperties == nil || *endBody.AdditionalProperties {
		t.Errorf("ledgerEndWaitBody additionalProperties = %v, want false", endBody.AdditionalProperties)
	}

	startOutput := decodeSchema("ledgerStartWaitOutput", startDoc.Components.Schemas["ledgerStartWaitOutput"])
	assertProperties("ledgerStartWaitOutput", startOutput.Properties, "wait", "duplicate")
	endOutput := decodeSchema("ledgerEndWaitOutput", endDoc.Components.Schemas["ledgerEndWaitOutput"])
	assertProperties("ledgerEndWaitOutput", endOutput.Properties, "wait", "duplicate")

	waitSchema := startDoc.Components.Schemas["ledgerWait"]
	if len(waitSchema) == 0 {
		t.Fatal("ledger_start_wait.json lacks ledgerWait")
	}
	if string(endDoc.Components.Schemas["ledgerWait"]) != string(waitSchema) ||
		string(showDoc.Components.Schemas["ledgerWait"]) != string(waitSchema) {
		t.Error("ledgerWait schema differs between start_wait, end_wait and show fragments")
	}
	waitShape := decodeSchema("ledgerWait", waitSchema)
	assertProperties("ledgerWait", waitShape.Properties,
		"id", "item", "kind", "waited_session", "waited_item", "reason",
		"started_at", "started_by", "start_occurred_at",
		"ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio")
	for _, field := range []string{"started_at", "start_occurred_at", "ended_at", "end_occurred_at"} {
		shape := decodeSchema("ledgerWait."+field, waitShape.Properties[field])
		if shape.Format != "date-time" {
			t.Errorf("ledgerWait.%s format = %q, want date-time", field, shape.Format)
		}
	}
	for _, field := range []string{"item", "waited_item"} {
		raw := waitShape.Properties[field]
		if !schemaIsNullable("ledgerWait."+field, raw) ||
			!strings.Contains(string(raw), `"$ref": "#/components/schemas/ledgerItem"`) {
			t.Errorf("ledgerWait.%s schema = %s, want nullable ledgerItem ref", field, raw)
		}
	}
	for _, field := range []string{
		"waited_session", "start_occurred_at", "ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio",
	} {
		if !schemaIsNullable("ledgerWait."+field, waitShape.Properties[field]) {
			t.Errorf("ledgerWait.%s schema = %s, want type containing null", field, waitShape.Properties[field])
		}
	}

	showOutput := decodeSchema("ledgerShowOutput", showDoc.Components.Schemas["ledgerShowOutput"])
	if _, ok := showOutput.Properties["waits"]; !ok {
		t.Error("ledgerShowOutput lacks waits")
	}
	if !strings.Contains(string(showOutput.Properties["waits"]), "ledgerWait") {
		t.Errorf("ledgerShowOutput.waits schema = %s, want ledgerWait ref", showOutput.Properties["waits"])
	}
}

// TestStartWaitKindsAndResponseShape checks each wait kind, its fields and the wait response shape.
func TestStartWaitKindsAndResponseShape(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	webUnit := e.create("web-architect", "example/web", map[string]any{
		"kind": "unit", "title": "Web unit", "issue": 21,
	})[0]
	changes := wtChangeCount(t, e)
	startAt := e.f.clock.Now()
	occurred := startAt.Add(-35 * time.Minute).In(time.FixedZone("UTC+8", 8*3600))

	answer, answerRaw := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "architect", "reason": "need a decision",
	})
	if answer.Duplicate {
		t.Error("first answer wait reported duplicate")
	}
	wtAssertWaitKeys(t, "start_wait wait", showObject(t, answerRaw)["wait"])
	showAssertKeys(t, "start_wait response", answerRaw, "wait", "duplicate")
	if answer.Wait.ID == 0 || answer.Wait.Kind != WaitAnswer || answer.Wait.Reason != "need a decision" ||
		answer.Wait.StartedBy != "engineer-1" || answer.Wait.StartedAt.IsZero() ||
		!answer.Wait.StartedAt.Equal(startAt) || answer.Wait.StartOccurredAt != nil ||
		answer.Wait.EndedAt != nil || answer.Wait.EndedBy != nil || answer.Wait.EndedHow != nil ||
		answer.Wait.EndOccurredAt != nil {
		t.Errorf("answer wait = %+v, want open answered wait by engineer-1 at %v", answer.Wait, startAt)
	}
	if answer.Wait.Item == nil || answer.Wait.Item.ID != int64(unit) || answer.Wait.Item.Kind != KindUnit ||
		answer.Wait.Item.Title != "Unit 15" || answer.Wait.Item.Issue == nil ||
		*answer.Wait.Item.Issue != "example/app#15" || answer.Wait.Item.Status != EventCreated.Label() {
		t.Errorf("answer wait item = %+v, want unit %d", answer.Wait.Item, unit)
	}
	answerMap := showObject(t, showObject(t, answerRaw)["wait"])
	wtAssertItemKeys(t, "wait.item", answerMap["item"])
	if answer.Wait.WaitedSession == nil || *answer.Wait.WaitedSession != "architect" {
		t.Errorf("answer waited_session = %v, want architect", answer.Wait.WaitedSession)
	}
	showAssertNull(t, "answer.waited_item", answerMap["waited_item"])
	showAssertNull(t, "answer.start_occurred_at", answerMap["start_occurred_at"])
	showAssertNull(t, "answer.ended_at", answerMap["ended_at"])
	showAssertNull(t, "answer.ended_by", answerMap["ended_by"])
	showAssertNull(t, "answer.ended_how", answerMap["ended_how"])
	showAssertNull(t, "answer.end_occurred_at", answerMap["end_occurred_at"])

	unattached, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "no item needed",
	})
	if unattached.Wait.Item != nil || unattached.Wait.WaitedSession == nil ||
		*unattached.Wait.WaitedSession != "architect" || unattached.Wait.WaitedItem != nil {
		t.Errorf("unattached answer = %+v, want no item and waited session architect", unattached.Wait)
	}
	unattachedStored := wtWaitByID(t, e, unattached.Wait.ID)
	if unattachedStored.Project != e.app {
		t.Errorf("unattached answer project = %d, want default project %d", unattachedStored.Project, e.app)
	}

	load, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": "#15", "kind": "load", "reason": "tests use all cores",
		"occurred_at": occurred.Format(time.RFC3339),
	})
	if load.Wait.Item == nil || load.Wait.Item.ID != int64(unit) || load.Wait.WaitedSession != nil ||
		load.Wait.WaitedItem != nil || load.Wait.StartOccurredAt == nil || !load.Wait.StartOccurredAt.Equal(occurred) {
		t.Errorf("load wait = %+v, want unit %d with start occurred %v", load.Wait, unit, occurred)
	}

	conflict, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": "example/web#21",
		"reason": "same export format",
	})
	if conflict.Wait.WaitedItem == nil || conflict.Wait.WaitedItem.ID != int64(webUnit) ||
		conflict.Wait.WaitedItem.Issue == nil || *conflict.Wait.WaitedItem.Issue != "example/web#21" ||
		conflict.Wait.WaitedSession != nil {
		t.Errorf("conflict wait = %+v, want waited item %d", conflict.Wait, webUnit)
	}

	external, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "external", "reason": "waiting for CI",
	})
	if external.Wait.WaitedSession != nil || external.Wait.WaitedItem != nil ||
		external.Wait.Item == nil || external.Wait.Item.ID != int64(unit) {
		t.Errorf("external wait = %+v", external.Wait)
	}

	if got := wtWaitCount(t, e); got != 5 {
		t.Errorf("wait count = %d, want 5", got)
	}
	if got := wtChangeCount(t, e); got != changes+5 {
		t.Errorf("start_wait ledger_changes count = %d, want %d after five new waits", got, changes+5)
	}
	waits := waitsQuery(t, e.f, WaitFilter{})
	for i := 1; i < len(waits); i++ {
		if waits[i-1].ID >= waits[i].ID {
			t.Errorf("waits not ordered by ID: %+v", waits)
		}
	}
	if recorded := waitsLastRecorded(t, e.f, e.sid("engineer-1")); !recorded.Equal(startAt) {
		t.Errorf("LastRecorded(engineer-1) = %v, want %v", recorded, startAt)
	}
}

// TestStartWaitItemStateRules checks status and ended restrictions for every wait kind.
func TestStartWaitItemStateRules(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unitCreated := wtUnit(t, e, "engineer-1", "Created unit")
	unitDispatched := wtUnit(t, e, "engineer-1", "Dispatched unit", EventDispatched)
	unitReturned := wtUnit(t, e, "engineer-1", "Returned unit", EventStarted, EventSubmitted, EventReturned)
	unitReopened := wtUnit(t, e, "engineer-1", "Reopened unit", EventLanded, EventReopened)
	unitUnboarded := wtUnit(t, e, "engineer-1", "Unboarded unit",
		EventStarted, EventSubmitted, EventApproved, EventBoarded, EventUnboarded)
	unitInProgress := wtUnit(t, e, "engineer-1", "Started unit", EventStarted)
	unitSubmitted := wtUnit(t, e, "engineer-1", "Submitted unit", EventStarted, EventSubmitted)
	unitApproved := wtUnit(t, e, "engineer-1", "Approved unit", EventStarted, EventSubmitted, EventApproved)
	unitBoarded := wtUnit(t, e, "engineer-1", "Boarded unit",
		EventStarted, EventSubmitted, EventApproved, EventBoarded)
	unitLanded := wtUnit(t, e, "engineer-1", "Landed unit", EventLanded)
	unitCompleted := wtUnit(t, e, "engineer-1", "Completed unit", EventCompleted)
	unitWithdrawn := wtUnit(t, e, "engineer-1", "Withdrawn unit", EventWithdrawn)
	taskCreated := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Task"})[0]
	taskEnded := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Ended task"})[0]
	wtAddEvents(t, e, "engineer-1", taskEnded, EventCompleted)
	workCreated := wtWorkItem(t, e, "engineer-1", "Created work", unitCreated)
	workReopened := wtWorkItem(t, e, "engineer-1", "Reopened work", unitCreated, EventCompleted, EventReopened)
	workInProgress := wtWorkItem(t, e, "engineer-1", "Started work", unitCreated, EventStarted)
	workUnderEnded := wtWorkItem(t, e, "engineer-1", "Work under ended unit", unitLanded)
	otherUnit := wtUnit(t, e, "engineer-1", "Other unit")

	argsFor := func(kind string, item ItemID) map[string]any {
		args := map[string]any{"item": fmt.Sprint(item), "kind": kind, "reason": "state rule probe"}
		switch kind {
		case WaitAnswer:
			args["waited_session"] = "architect"
		case WaitConflict:
			args["waited_item"] = fmt.Sprint(otherUnit)
		}
		return args
	}

	allowedUnits := []struct {
		name string
		id   ItemID
	}{
		{"Created", unitCreated},
		{"Dispatched", unitDispatched},
		{"Returned", unitReturned},
		{"Reopened", unitReopened},
		{"Unboarded", unitUnboarded},
	}
	for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
		for _, tc := range allowedUnits {
			wtStartOK(t, e, "engineer-1", argsFor(kind, tc.id))
		}
		// Work items allow Created and Reopened.
		wtStartOK(t, e, "engineer-1", argsFor(kind, workCreated))
		wtStartOK(t, e, "engineer-1", argsFor(kind, workReopened))

		taskArgs := argsFor(kind, taskCreated)
		wtFail(t, e, "engineer-1", "ledger.start_wait", taskArgs, apperr.InvalidArgument, "task", "Created")
		statusCases := []struct {
			item   ItemID
			status string
		}{
			{unitInProgress, "In progress"},
			{unitSubmitted, "Submitted"},
			{unitApproved, "Approved"},
			{unitBoarded, "Boarded"},
			{workInProgress, "In progress"},
		}
		for _, tc := range statusCases {
			wtFail(t, e, "engineer-1", "ledger.start_wait", argsFor(kind, tc.item),
				apperr.InvalidArgument, tc.status)
		}
	}

	// All four kinds reject an ended item and a work item whose unit has ended.
	for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
		for _, item := range []ItemID{unitLanded, unitCompleted, unitWithdrawn, taskEnded, workUnderEnded} {
			wtFail(t, e, "engineer-1", "ledger.start_wait", argsFor(kind, item),
				apperr.InvalidArgument, "has ended")
		}
	}

	// Answer waits are allowed on any unfinished item, including tasks and started units.
	wtStartOK(t, e, "engineer-1", argsFor(WaitAnswer, taskCreated))
	wtStartOK(t, e, "engineer-1", argsFor(WaitAnswer, unitInProgress))
	wtStartOK(t, e, "engineer-1", argsFor(WaitAnswer, workCreated))

	// A conflict target may already be ended.
	conflictEnded := map[string]any{
		"item": fmt.Sprint(unitCreated), "kind": WaitConflict,
		"waited_item": fmt.Sprint(unitLanded), "reason": "conflict with landed item",
	}
	wtStartOK(t, e, "engineer-1", conflictEnded)
}

// TestStartWaitValidationAndErrors checks argument validation, reference errors, self waits and occurred_at.
func TestStartWaitValidationAndErrors(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	other := wtUnit(t, e, "engineer-1", "Other unit")
	webUnit := e.create("engineer-1", "example/web", map[string]any{
		"kind": "unit", "title": "Web unit", "issue": 31,
	})[0]
	e.f.sessions.add("no-project", 0)
	baseline := wtWaitCount(t, e)
	now := e.f.clock.Now()
	later := now.Add(time.Hour).Format(time.RFC3339)
	validItem := fmt.Sprint(unit)
	validOther := fmt.Sprint(other)

	cases := []struct {
		name      string
		as        string
		args      any
		want      apperr.Code
		detailHas []string
	}{
		{"unregistered session first", "nobody", map[string]any{}, apperr.NotRegistered, nil},
		{"missing kind", "engineer-1", map[string]any{"item": validItem, "reason": "r"}, apperr.InvalidArgument, []string{"kind"}},
		{"blank kind", "engineer-1", map[string]any{"item": validItem, "kind": "   ", "reason": "r"}, apperr.InvalidArgument, []string{"kind"}},
		{"unknown kind", "engineer-1", map[string]any{"item": validItem, "kind": "nap", "reason": "r"}, apperr.InvalidArgument, []string{"kind", "nap"}},
		{"missing reason", "engineer-1", map[string]any{"item": validItem, "kind": "load"}, apperr.InvalidArgument, []string{"reason"}},
		{"blank reason", "engineer-1", map[string]any{"item": validItem, "kind": "load", "reason": "  "}, apperr.InvalidArgument, []string{"reason"}},
		{"answer missing waited_session", "engineer-1", map[string]any{"item": validItem, "kind": "answer", "reason": "r"}, apperr.InvalidArgument, []string{"waited_session"}},
		{"answer blank waited_session", "engineer-1", map[string]any{"item": validItem, "kind": "answer", "waited_session": " ", "reason": "r"}, apperr.InvalidArgument, []string{"waited_session"}},
		{"answer with waited_item", "engineer-1", map[string]any{"kind": "answer", "waited_session": "architect", "waited_item": validOther, "reason": "r"}, apperr.InvalidArgument, []string{"waited_item", "answer"}},
		{"load missing item", "engineer-1", map[string]any{"kind": "load", "reason": "r"}, apperr.InvalidArgument, []string{"item"}},
		{"load with waited_session", "engineer-1", map[string]any{"item": validItem, "kind": "load", "waited_session": "architect", "reason": "r"}, apperr.InvalidArgument, []string{"waited_session", "load"}},
		{"load with waited_item", "engineer-1", map[string]any{"item": validItem, "kind": "load", "waited_item": validOther, "reason": "r"}, apperr.InvalidArgument, []string{"waited_item", "load"}},
		{"external missing item", "engineer-1", map[string]any{"kind": "external", "reason": "r"}, apperr.InvalidArgument, []string{"item"}},
		{"external with waited_session", "engineer-1", map[string]any{"item": validItem, "kind": "external", "waited_session": "architect", "reason": "r"}, apperr.InvalidArgument, []string{"waited_session"}},
		{"external with waited_item", "engineer-1", map[string]any{"item": validItem, "kind": "external", "waited_item": validOther, "reason": "r"}, apperr.InvalidArgument, []string{"waited_item"}},
		{"conflict missing item", "engineer-1", map[string]any{"kind": "conflict", "waited_item": validOther, "reason": "r"}, apperr.InvalidArgument, []string{"item"}},
		{"conflict missing waited_item", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "reason": "r"}, apperr.InvalidArgument, []string{"waited_item"}},
		{"conflict with waited_session", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "waited_item": validOther, "waited_session": "architect", "reason": "r"}, apperr.InvalidArgument, []string{"waited_session"}},
		{"malformed item ref", "engineer-1", map[string]any{"item": "not-a-ref", "kind": "load", "reason": "r"}, apperr.InvalidArgument, []string{"malformed"}},
		{"malformed waited item ref", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "waited_item": "not-a-ref", "reason": "r"}, apperr.InvalidArgument, []string{"malformed"}},
		{"unknown waited session", "engineer-1", map[string]any{"kind": "answer", "waited_session": "nobody", "reason": "r"}, apperr.UnknownSession, []string{"nobody"}},
		{"answer waits on self", "engineer-1", map[string]any{"kind": "answer", "waited_session": "engineer-1", "reason": "r"}, apperr.InvalidArgument, []string{"engineer-1", "own"}},
		{"answer with item waits on self", "engineer-1", map[string]any{"item": validItem, "kind": "answer", "waited_session": "engineer-1", "reason": "r"}, apperr.InvalidArgument, []string{"own"}},
		{"conflict waits on self", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "waited_item": validItem, "reason": "r"}, apperr.InvalidArgument, []string{"itself"}},
		{"item not found", "engineer-1", map[string]any{"item": "999999", "kind": "load", "reason": "r"}, apperr.NotFound, []string{"999999"}},
		{"item issue not recorded", "engineer-1", map[string]any{"item": "#999", "kind": "load", "reason": "r"}, apperr.NotRecorded, []string{"999"}},
		{"waited item not found", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "waited_item": "999999", "reason": "r"}, apperr.NotFound, []string{"999999"}},
		{"waited item issue not recorded", "engineer-1", map[string]any{"item": validItem, "kind": "conflict", "waited_item": "#999", "reason": "r"}, apperr.NotRecorded, []string{"999"}},
		{"unknown project without item", "engineer-1", map[string]any{"kind": "answer", "waited_session": "architect", "reason": "r", "project": "example/missing"}, apperr.UnknownProject, []string{"example/missing"}},
		{"no default project", "no-project", map[string]any{"kind": "answer", "waited_session": "architect", "reason": "r"}, apperr.InvalidArgument, []string{"project"}},
		{"project mismatch with item", "engineer-1", map[string]any{"item": fmt.Sprint(webUnit), "kind": "load", "reason": "r", "project": "example/app"}, apperr.InvalidArgument, []string{"project"}},
		{"malformed occurred_at", "engineer-1", map[string]any{"item": validItem, "kind": "load", "reason": "r", "occurred_at": "yesterday"}, apperr.InvalidArgument, []string{"occurred_at", "RFC 3339"}},
		{"occurred_at without zone", "engineer-1", map[string]any{"item": validItem, "kind": "load", "reason": "r", "occurred_at": "2026-01-02T03:00:00"}, apperr.InvalidArgument, []string{"occurred_at", "RFC 3339"}},
		{"occurred_at later than recording", "engineer-1", map[string]any{"item": validItem, "kind": "load", "reason": "r", "occurred_at": later}, apperr.InvalidArgument, []string{"occurred_at", "recording time"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			wtFail(t, e, tc.as, "ledger.start_wait", tc.args, tc.want, tc.detailHas...)
			if got := wtWaitCount(t, e); got != baseline {
				t.Fatalf("failed start_wait changed wait count from %d to %d", baseline, got)
			}
		})
	}

	// A valid project selection for an itemless answer wait stores the wait in that project.
	out, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "in web", "project": "example/web",
	})
	stored := wtWaitByID(t, e, out.Wait.ID)
	if stored.Project != e.web || stored.Item != 0 {
		t.Errorf("itemless answer wait = %+v, want project %d and no item", stored, e.web)
	}

	// Occurred time equal to the recording time is accepted.
	equal := e.f.clock.Now().Format(time.RFC3339)
	wtStartOK(t, e, "engineer-1", map[string]any{
		"item": validItem, "kind": "load", "reason": "equal occurred", "occurred_at": equal,
	})
}

// TestStartWaitDuplicateRules checks duplicate detection, project separation and reuse after ending.
func TestStartWaitDuplicateRules(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	other := wtUnit(t, e, "engineer-1", "Other unit")
	webUnit := e.create("web-architect", "example/web", map[string]any{
		"kind": "unit", "title": "Web unit", "issue": 41,
	})[0]
	firstAt := e.f.clock.Now()
	occurred := firstAt.Add(-10 * time.Minute).Format(time.RFC3339)

	first, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "first reason", "occurred_at": occurred,
	})
	e.f.clock.Advance(5 * time.Minute)
	second, secondRaw := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "different reason", "occurred_at": firstAt.Format(time.RFC3339),
	})
	if !second.Duplicate || second.Wait.ID != first.Wait.ID {
		t.Fatalf("duplicate load = %+v, want duplicate of %d", second, first.Wait.ID)
	}
	wtAssertWaitKeys(t, "duplicate wait", showObject(t, secondRaw)["wait"])
	if second.Wait.Reason != "first reason" || second.Wait.StartOccurredAt == nil ||
		!second.Wait.StartOccurredAt.Equal(firstAt.Add(-10*time.Minute)) ||
		second.Wait.StartedAt.IsZero() || !second.Wait.StartedAt.Equal(firstAt) {
		t.Errorf("duplicate wait = %+v, want original reason and start times unchanged", second.Wait)
	}
	if got := wtWaitCount(t, e); got != 1 {
		t.Fatalf("wait count after duplicate = %d, want 1", got)
	}

	// A different starter creates a separate wait.
	otherStarter, _ := wtStartOK(t, e, "architect", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "architect load",
	})
	if otherStarter.Duplicate || otherStarter.Wait.ID == first.Wait.ID {
		t.Errorf("different starter wait = %+v, want new wait", otherStarter)
	}

	// Different kind and different conflict targets are distinct.
	kindOther, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "external", "reason": "different kind",
	})
	if kindOther.Duplicate || kindOther.Wait.ID == first.Wait.ID {
		t.Errorf("different kind wait = %+v, want new wait", kindOther)
	}
	conflict1, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": fmt.Sprint(other), "reason": "conflict one",
	})
	conflict2, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": fmt.Sprint(webUnit), "reason": "conflict two",
	})
	if conflict1.Duplicate || conflict2.Duplicate || conflict1.Wait.ID == conflict2.Wait.ID {
		t.Errorf("conflict waits = %+v / %+v, want distinct new waits", conflict1, conflict2)
	}
	conflictDup, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": fmt.Sprint(other), "reason": "retry",
	})
	if !conflictDup.Duplicate || conflictDup.Wait.ID != conflict1.Wait.ID {
		t.Errorf("duplicate conflict = %+v, want duplicate of %d", conflictDup, conflict1.Wait.ID)
	}

	// Answer waits compare item, waited session and project.
	answerItem1, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "architect", "reason": "answer one",
	})
	answerItemDup, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "architect", "reason": "retry",
	})
	if !answerItemDup.Duplicate || answerItemDup.Wait.ID != answerItem1.Wait.ID {
		t.Errorf("duplicate item answer = %+v, want %d", answerItemDup, answerItem1.Wait.ID)
	}
	answerOtherWaited, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "engineer-2", "reason": "ask engineer-2",
	})
	if answerOtherWaited.Duplicate || answerOtherWaited.Wait.ID == answerItem1.Wait.ID {
		t.Errorf("different waited session = %+v, want new wait", answerOtherWaited)
	}
	answerOtherItem, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(other), "kind": "answer", "waited_session": "architect", "reason": "other item",
	})
	if answerOtherItem.Duplicate || answerOtherItem.Wait.ID == answerItem1.Wait.ID {
		t.Errorf("different item answer = %+v, want new wait", answerOtherItem)
	}

	appAnswer, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "app itemless",
	})
	webAnswer, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "web itemless", "project": "example/web",
	})
	if appAnswer.Duplicate || webAnswer.Duplicate || appAnswer.Wait.ID == webAnswer.Wait.ID {
		t.Errorf("itemless answers across projects = %+v / %+v, want two waits", appAnswer, webAnswer)
	}
	appAgain, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "app retry",
	})
	webAgain, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "web retry", "project": "example/web",
	})
	if !appAgain.Duplicate || appAgain.Wait.ID != appAnswer.Wait.ID ||
		!webAgain.Duplicate || webAgain.Wait.ID != webAnswer.Wait.ID {
		t.Errorf("itemless duplicates = %+v / %+v, want %d / %d",
			appAgain, webAgain, appAnswer.Wait.ID, webAnswer.Wait.ID)
	}

	// An ended wait does not satisfy a later start; a new wait is created.
	wtEndOK(t, e, "engineer-1", map[string]any{"wait": first.Wait.ID})
	e.f.clock.Advance(time.Minute)
	recreated, recreatedRaw := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "after ending",
	})
	if recreated.Duplicate || recreated.Wait.ID == first.Wait.ID {
		t.Fatalf("restarted wait = %+v, want new wait after %d ended", recreated, first.Wait.ID)
	}
	wtAssertWaitKeys(t, "restarted wait", showObject(t, recreatedRaw)["wait"])
	if recreated.Wait.Reason != "after ending" || recreated.Wait.EndedAt != nil {
		t.Errorf("restarted wait = %+v, want open with new reason", recreated.Wait)
	}
	if old := wtWaitByID(t, e, first.Wait.ID); old.EndedAt.IsZero() || old.EndedHow != "self" {
		t.Errorf("original wait after restart = %+v, want still ended by self", old)
	}
}

// TestEndWaitPermissionsAndEndedHow checks every allowed caller and the ended_how value.
func TestEndWaitPermissionsAndEndedHow(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Owned unit"})[0]
	e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	work := wtWorkItem(t, e, "architect", "Work item", unit)
	changes := wtChangeCount(t, e)
	advance := func() { e.f.clock.Advance(time.Minute) }

	loadWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "load by engineer-1",
	})
	advance()
	ended, raw := wtEndOK(t, e, "engineer-1", map[string]any{"wait": loadWait.Wait.ID})
	if ended.Duplicate || ended.Wait.ID != loadWait.Wait.ID || ended.Wait.EndedHow == nil ||
		*ended.Wait.EndedHow != "self" || ended.Wait.EndedBy == nil || *ended.Wait.EndedBy != "engineer-1" ||
		ended.Wait.EndedAt == nil || !ended.Wait.EndedAt.Equal(e.f.clock.Now()) ||
		ended.Wait.EndOccurredAt != nil {
		t.Errorf("self-ended wait = %+v, want self by engineer-1", ended.Wait)
	}
	wtAssertWaitKeys(t, "end_wait wait", showObject(t, raw)["wait"])
	showAssertKeys(t, "end_wait response", raw, "wait", "duplicate")
	showAssertNull(t, "self end_occurred_at", showObject(t, showObject(t, raw)["wait"])["end_occurred_at"])

	// Current assignee ends a load wait started by another session.
	loadAssignee, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "external", "reason": "assignee ends",
	})
	advance()
	byAssignee, _ := wtEndOK(t, e, "engineer-2", map[string]any{"wait": loadAssignee.Wait.ID})
	if byAssignee.Duplicate || byAssignee.Wait.EndedHow == nil || *byAssignee.Wait.EndedHow != "other" ||
		byAssignee.Wait.EndedBy == nil || *byAssignee.Wait.EndedBy != "engineer-2" {
		t.Errorf("assignee-ended wait = %+v, want other by engineer-2", byAssignee.Wait)
	}

	// Current owner ends a wait on a work item.
	workWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work), "kind": "load", "reason": "work item wait",
	})
	advance()
	byOwner, _ := wtEndOK(t, e, "architect", map[string]any{"wait": workWait.Wait.ID})
	if byOwner.Wait.EndedHow == nil || *byOwner.Wait.EndedHow != "other" ||
		byOwner.Wait.EndedBy == nil || *byOwner.Wait.EndedBy != "architect" {
		t.Errorf("owner-ended work wait = %+v, want other by architect", byOwner.Wait)
	}
	workByAssignee, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work), "kind": "external", "reason": "work item assignee",
	})
	advance()
	workEnded, _ := wtEndOK(t, e, "engineer-2", map[string]any{"wait": workByAssignee.Wait.ID})
	if workEnded.Wait.EndedHow == nil || *workEnded.Wait.EndedHow != "other" ||
		workEnded.Wait.EndedBy == nil || *workEnded.Wait.EndedBy != "engineer-2" {
		t.Errorf("assignee-ended work wait = %+v, want other by engineer-2", workEnded.Wait)
	}

	// An answer wait can be ended by the waited session or the item owner.
	answerWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "engineer-2", "reason": "answer from engineer-2",
	})
	advance()
	byWaited, _ := wtEndOK(t, e, "engineer-2", map[string]any{"wait": answerWait.Wait.ID})
	if byWaited.Wait.EndedHow == nil || *byWaited.Wait.EndedHow != "other" ||
		byWaited.Wait.EndedBy == nil || *byWaited.Wait.EndedBy != "engineer-2" {
		t.Errorf("waited-session-ended answer = %+v, want other by engineer-2", byWaited.Wait)
	}
	answerOwner, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "web-architect", "reason": "answer from web-architect",
	})
	advance()
	ownerEnded, _ := wtEndOK(t, e, "architect", map[string]any{"wait": answerOwner.Wait.ID})
	if ownerEnded.Wait.EndedHow == nil || *ownerEnded.Wait.EndedHow != "other" ||
		ownerEnded.Wait.EndedBy == nil || *ownerEnded.Wait.EndedBy != "architect" {
		t.Errorf("owner-ended answer = %+v, want other by architect", ownerEnded.Wait)
	}

	// Itemless answer waits can be ended by the recorder or the waited session.
	unattached, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "itemless answer",
	})
	advance()
	unattachedEnded, _ := wtEndOK(t, e, "architect", map[string]any{"wait": unattached.Wait.ID})
	if unattachedEnded.Wait.EndedHow == nil || *unattachedEnded.Wait.EndedHow != "other" ||
		unattachedEnded.Wait.EndedBy == nil || *unattachedEnded.Wait.EndedBy != "architect" {
		t.Errorf("unattached answer end = %+v, want other by architect", unattachedEnded.Wait)
	}

	// Conflict waits are ended by the recorder only unless the item gives another right.
	conflictWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": fmt.Sprint(work), "reason": "conflict",
	})
	advance()
	conflictEnded, _ := wtEndOK(t, e, "engineer-1", map[string]any{"wait": conflictWait.Wait.ID})
	if conflictEnded.Wait.EndedHow == nil || *conflictEnded.Wait.EndedHow != "self" {
		t.Errorf("conflict end = %+v, want self", conflictEnded.Wait)
	}

	// An unrelated session is refused with the eligible sessions named.
	refused, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "architect", "reason": "permission detail",
	})
	detail := wtFail(t, e, "web-architect", "ledger.end_wait", map[string]any{"wait": refused.Wait.ID},
		apperr.InvalidArgument, "web-architect", "recorder", "engineer-1", "waited session", "architect",
		"owner", "assignee", "engineer-2")
	if !strings.Contains(detail, "cannot end wait") {
		t.Errorf("forbidden detail = %q, want explanation", detail)
	}
	if got := wtWaitByID(t, e, refused.Wait.ID); !got.EndedAt.IsZero() {
		t.Errorf("forbidden end changed wait: %+v", got)
	}
	unattachedRefused, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "itemless permission",
	})
	wtFail(t, e, "engineer-2", "ledger.end_wait", map[string]any{"wait": unattachedRefused.Wait.ID},
		apperr.InvalidArgument, "recorder", "engineer-1", "waited session", "architect")
	refusedConflict, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "conflict", "waited_item": fmt.Sprint(work),
		"reason": "conflict permission",
	})
	wtFail(t, e, "web-architect", "ledger.end_wait", map[string]any{"wait": refusedConflict.Wait.ID},
		apperr.InvalidArgument, "recorder", "engineer-1", "owner", "architect", "assignee", "engineer-2")

	if got := wtChangeCount(t, e); got != changes+11 {
		t.Errorf("wait start/end ledger_changes count = %d, want %d after eleven new waits and their ends", got, changes+11)
	}
}

// TestEndWaitAfterReassignment checks REQ-ledger-070: the new assignee can end
// a wait recorded before the item was reassigned, while the same session is
// refused before reassignment.
func TestEndWaitAfterReassignment(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "architect", "Reassigned unit")
	e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.sid("engineer-1")})
	wait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "started before reassignment",
	})
	e.f.clock.Advance(time.Minute)

	wtFail(t, e, "engineer-2", "ledger.end_wait", map[string]any{"wait": wait.Wait.ID},
		apperr.InvalidArgument, "cannot end wait", "engineer-1", "architect")
	if got := wtWaitByID(t, e, wait.Wait.ID); !got.EndedAt.IsZero() {
		t.Fatalf("refused end before reassignment changed wait: %+v", got)
	}

	e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.sid("engineer-2")})
	e.f.clock.Advance(time.Minute)
	endAt := e.f.clock.Now()
	ended, _ := wtEndOK(t, e, "engineer-2", map[string]any{"wait": wait.Wait.ID})
	if ended.Duplicate || ended.Wait.EndedAt == nil || !ended.Wait.EndedAt.Equal(endAt) ||
		ended.Wait.EndedBy == nil || *ended.Wait.EndedBy != "engineer-2" ||
		ended.Wait.EndedHow == nil || *ended.Wait.EndedHow != "other" {
		t.Errorf("new assignee ended wait = %+v, want other by engineer-2 at %v", ended.Wait, endAt)
	}
	got := wtWaitByID(t, e, wait.Wait.ID)
	if got.EndedBy != e.sid("engineer-2") || got.EndedHow != "other" || !got.EndedAt.Equal(endAt) {
		t.Errorf("stored wait after reassignment end = %+v, want other by engineer-2 at %v", got, endAt)
	}
}

// TestEndWaitTimeRulesAndDuplicates checks occurred_at rules, time comparison and idempotent repeat ends.
func TestEndWaitTimeRulesAndDuplicates(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	recorded := e.f.clock.Now()
	startOccurred := recorded.Add(-35 * time.Minute)
	wait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "time rules",
		"occurred_at": startOccurred.Format(time.RFC3339),
	})
	baseline := wtWaitByID(t, e, wait.Wait.ID)

	e.f.clock.Advance(10 * time.Minute)
	future := e.f.clock.Now().Add(time.Minute).Format(time.RFC3339)

	wtFail(t, e, "engineer-1", "ledger.end_wait",
		map[string]any{"wait": wait.Wait.ID, "occurred_at": future},
		apperr.InvalidArgument, "occurred_at", "recording time")
	wtFail(t, e, "engineer-1", "ledger.end_wait",
		map[string]any{"wait": wait.Wait.ID, "occurred_at": "not-a-time"},
		apperr.InvalidArgument, "occurred_at", "RFC 3339")
	wtFail(t, e, "engineer-1", "ledger.end_wait",
		map[string]any{"wait": wait.Wait.ID, "occurred_at": "2026-01-02T03:00:00"},
		apperr.InvalidArgument, "occurred_at", "RFC 3339")
	// End occurrence 36 minutes before the registration is earlier than the start occurrence at 35 minutes before.
	tooEarly := startOccurred.Add(-time.Minute).Format(time.RFC3339)
	wtFail(t, e, "engineer-1", "ledger.end_wait",
		map[string]any{"wait": wait.Wait.ID, "occurred_at": tooEarly},
		apperr.InvalidArgument, "earlier than the start")
	if got := wtWaitByID(t, e, wait.Wait.ID); !got.EndedAt.IsZero() || !sameWaitForTest(got, baseline) {
		t.Errorf("failed end_wait changed wait: got %+v, want %+v", got, baseline)
	}

	// End occurrence between the start occurrence and the registration time is accepted.
	between := recorded.Add(-10 * time.Minute)
	ended, raw := wtEndOK(t, e, "engineer-1", map[string]any{
		"wait": wait.Wait.ID, "occurred_at": between.Format(time.RFC3339),
	})
	if ended.Duplicate || ended.Wait.EndOccurredAt == nil || !ended.Wait.EndOccurredAt.Equal(between) ||
		ended.Wait.EndedHow == nil || *ended.Wait.EndedHow != "self" {
		t.Errorf("end between occurrence and registration = %+v", ended.Wait)
	}
	endedMap := showObject(t, showObject(t, raw)["wait"])
	if string(endedMap["end_occurred_at"]) == "null" || string(endedMap["ended_by"]) == "null" {
		t.Errorf("ended wait JSON = %s, want ended_by and end_occurred_at", raw)
	}

	// The second call, even from an unrelated session with an invalid or future occurred_at, returns the original result.
	e.f.clock.Advance(20 * time.Minute)
	for _, args := range []map[string]any{
		{"wait": wait.Wait.ID},
		{"wait": wait.Wait.ID, "occurred_at": future},
		{"wait": wait.Wait.ID, "occurred_at": "not-a-time"},
	} {
		again, _ := wtEndOK(t, e, "web-architect", args)
		if !again.Duplicate || again.Wait.EndedAt == nil || !again.Wait.EndedAt.Equal(*ended.Wait.EndedAt) ||
			again.Wait.EndedBy == nil || *again.Wait.EndedBy != "engineer-1" ||
			again.Wait.EndedHow == nil || *again.Wait.EndedHow != "self" ||
			again.Wait.EndOccurredAt == nil || !again.Wait.EndOccurredAt.Equal(between) {
			t.Errorf("repeated end = %+v, want original %+v", again.Wait, ended.Wait)
		}
	}

	// A wait without a start occurrence compares end occurrence against the registration time.
	second, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "external", "reason": "no start occurrence",
	})
	secondRecorded := e.f.clock.Now()
	wtFail(t, e, "engineer-1", "ledger.end_wait",
		map[string]any{"wait": second.Wait.ID, "occurred_at": secondRecorded.Add(-time.Minute).Format(time.RFC3339)},
		apperr.InvalidArgument, "earlier than the start")
	equalEnd, _ := wtEndOK(t, e, "engineer-1", map[string]any{
		"wait": second.Wait.ID, "occurred_at": secondRecorded.Format(time.RFC3339),
	})
	if equalEnd.Duplicate || equalEnd.Wait.EndOccurredAt == nil ||
		!equalEnd.Wait.EndOccurredAt.Equal(secondRecorded) {
		t.Errorf("end at exactly start time = %+v, want accepted", equalEnd.Wait)
	}

	// A service-ended wait is returned unchanged as duplicate.
	serviceWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "service ended",
	})
	serviceEnd := e.f.clock.Now().Add(time.Minute)
	waitsEnd(t, e.f, WaitID(serviceWait.Wait.ID), serviceEnd, 0, "service", time.Time{})
	serviceAgain, _ := wtEndOK(t, e, "engineer-2", map[string]any{
		"wait": serviceWait.Wait.ID, "occurred_at": "not-a-time",
	})
	if !serviceAgain.Duplicate || serviceAgain.Wait.EndedBy != nil ||
		serviceAgain.Wait.EndedHow == nil || *serviceAgain.Wait.EndedHow != "service" ||
		serviceAgain.Wait.EndedAt == nil || !serviceAgain.Wait.EndedAt.Equal(serviceEnd) {
		t.Errorf("repeated end of service-ended wait = %+v, want original service end", serviceAgain.Wait)
	}

	// Wait id validation and missing ids.
	wtFail(t, e, "engineer-1", "ledger.end_wait", map[string]any{}, apperr.InvalidArgument, "wait")
	wtFail(t, e, "engineer-1", "ledger.end_wait", map[string]any{"wait": -1}, apperr.InvalidArgument, "wait")
	wtFail(t, e, "engineer-1", "ledger.end_wait", map[string]any{"wait": 999999}, apperr.NotFound, "999999")
}

func sameWaitForTest(a, b Wait) bool {
	return a.ID == b.ID && a.Project == b.Project && a.Item == b.Item && a.Kind == b.Kind &&
		a.WaitedSession == b.WaitedSession && a.WaitedItem == b.WaitedItem && a.Reason == b.Reason &&
		a.StartedAt.Equal(b.StartedAt) && a.StartedBy == b.StartedBy &&
		a.StartOccurredAt.Equal(b.StartOccurredAt) && a.EndedAt.Equal(b.EndedAt) &&
		a.EndedBy == b.EndedBy && a.EndedHow == b.EndedHow && a.EndOccurredAt.Equal(b.EndOccurredAt)
}

// TestShowWaitsProjectItemAndRenames checks both show shapes, ordering, ended and itemless waits, and current names.
func TestShowWaitsProjectItemAndRenames(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unitA := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit A", "issue": 51})[0]
	unitB := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit B", "issue": 52})[0]
	task := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Task"})[0]
	work := wtWorkItem(t, e, "engineer-1", "Work", unitA)
	e.create("web-architect", "example/web", map[string]any{
		"kind": "unit", "title": "Web unit", "issue": 61,
	})

	startOccurred := e.f.clock.Now().Add(-5 * time.Minute)
	w1, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitA), "kind": "load", "reason": "load on A",
	})
	e.f.clock.Advance(time.Minute)
	w2, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitA), "kind": "answer", "waited_session": "architect",
		"reason": "answer on A", "occurred_at": startOccurred.Format(time.RFC3339),
	})
	e.f.clock.Advance(time.Minute)
	w3, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitA), "kind": "external", "reason": "service ended wait",
	})
	serviceEndedAt := e.f.clock.Now().Add(time.Minute)
	waitsEnd(t, e.f, WaitID(w3.Wait.ID), serviceEndedAt, 0, "service", time.Time{})
	e.f.clock.Advance(time.Minute)
	w4, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": "answer", "waited_session": "architect", "reason": "itemless answer",
	})
	e.f.clock.Advance(time.Minute)
	w5, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitB), "kind": "load", "reason": "load on B",
	})
	e.f.clock.Advance(time.Minute)
	w6, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work), "kind": "answer", "waited_session": "architect", "reason": "answer on work",
	})
	e.f.clock.Advance(time.Minute)
	w7, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitA), "kind": "external", "reason": "ended self wait",
	})
	e.f.clock.Advance(time.Minute)
	wtEndOK(t, e, "engineer-1", map[string]any{"wait": w7.Wait.ID})
	e.f.clock.Advance(time.Minute)
	w8, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unitA), "kind": "conflict", "waited_item": "example/web#61", "reason": "conflict on A",
	})
	e.f.clock.Advance(time.Minute)
	w9, _ := wtStartOK(t, e, "web-architect", map[string]any{
		"kind": "answer", "waited_session": "engineer-1", "reason": "web itemless",
	})
	e.f.clock.Advance(time.Minute)
	w10, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(task), "kind": "answer", "waited_session": "architect", "reason": "answer on task",
	})

	projectRaw := e.rawOK("engineer-1", map[string]string{})
	projectMap := showObject(t, projectRaw)
	showAssertKeys(t, "project response", projectRaw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	wantProjectIDs := []int64{w1.Wait.ID, w2.Wait.ID, w4.Wait.ID, w5.Wait.ID, w6.Wait.ID, w8.Wait.ID, w10.Wait.ID}
	if got := wtWaitIDsFromRaw(t, projectMap["waits"]); !equalInt64s(got, wantProjectIDs) {
		t.Errorf("project waits = %v, want %v", got, wantProjectIDs)
	}

	openWait := wtRawWaitByID(t, projectMap["waits"], w4.Wait.ID)
	showAssertNull(t, "itemless.item", openWait["item"])
	if got := string(openWait["kind"]); got != `"answer"` {
		t.Errorf("itemless kind = %s", got)
	}
	if got := string(openWait["waited_session"]); got != `"architect"` {
		t.Errorf("itemless waited_session = %s, want architect", got)
	}
	showAssertNull(t, "itemless.waited_item", openWait["waited_item"])
	showAssertNull(t, "itemless.start_occurred_at", openWait["start_occurred_at"])
	showAssertNull(t, "itemless.ended_at", openWait["ended_at"])
	showAssertNull(t, "itemless.ended_by", openWait["ended_by"])
	showAssertNull(t, "itemless.ended_how", openWait["ended_how"])
	showAssertNull(t, "itemless.end_occurred_at", openWait["end_occurred_at"])
	if got := string(openWait["started_by"]); got != `"engineer-1"` {
		t.Errorf("itemless started_by = %s", got)
	}

	attachedWait := wtRawWaitByID(t, projectMap["waits"], w2.Wait.ID)
	wtAssertItemKeys(t, "attached wait item", attachedWait["item"])
	if string(attachedWait["start_occurred_at"]) == "null" {
		t.Error("attached wait start_occurred_at is null, want recorded time")
	}
	conflictWait := wtRawWaitByID(t, projectMap["waits"], w8.Wait.ID)
	showAssertNull(t, "conflict.waited_session", conflictWait["waited_session"])
	wtAssertItemKeys(t, "conflict waited_item", conflictWait["waited_item"])
	if !strings.Contains(string(conflictWait["waited_item"]), `"example/web#61"`) {
		t.Errorf("conflict waited_item = %s, want web issue", conflictWait["waited_item"])
	}

	unitARaw := e.rawOK("engineer-1", map[string]string{"item": fmt.Sprint(unitA)})
	unitAMap := showObject(t, unitARaw)
	unitAOut := showDecode(t, unitARaw)
	if got := wtWaitIDsFromRaw(t, unitAMap["waits"]); !equalInt64s(got, []int64{w1.Wait.ID, w2.Wait.ID, w3.Wait.ID, w7.Wait.ID, w8.Wait.ID}) {
		t.Errorf("unit A waits = %v, want w1,w2,w3,w7,w8", got)
	}
	if len(unitAOut.Waits) != 5 {
		t.Fatalf("unit A decoded waits = %+v, want 5", unitAOut.Waits)
	}
	serviceWait := wtRawWaitByID(t, unitAMap["waits"], w3.Wait.ID)
	if string(serviceWait["ended_at"]) == "null" || string(serviceWait["ended_how"]) != `"service"` {
		t.Errorf("service-ended wait = %s", serviceWait)
	}
	showAssertNull(t, "service ended_by", serviceWait["ended_by"])
	showAssertNull(t, "service end_occurred_at", serviceWait["end_occurred_at"])
	selfWait := wtRawWaitByID(t, unitAMap["waits"], w7.Wait.ID)
	if string(selfWait["ended_by"]) != `"engineer-1"` || string(selfWait["ended_how"]) != `"self"` ||
		string(selfWait["end_occurred_at"]) != "null" {
		t.Errorf("self-ended wait = %s", selfWait)
	}
	openOnItem := wtRawWaitByID(t, unitAMap["waits"], w1.Wait.ID)
	showAssertNull(t, "open item ended_at", openOnItem["ended_at"])
	showAssertNull(t, "open item ended_by", openOnItem["ended_by"])
	showAssertNull(t, "open item ended_how", openOnItem["ended_how"])
	showAssertNull(t, "open item end_occurred_at", openOnItem["end_occurred_at"])
	for _, entry := range showArray(t, unitAMap["waits"]) {
		var wait ledgerWait
		if err := json.Unmarshal(entry, &wait); err != nil {
			t.Fatalf("decoding unit wait %s: %v", entry, err)
		}
		if wait.ID == w6.Wait.ID || wait.ID == w5.Wait.ID || wait.ID == w10.Wait.ID {
			t.Errorf("unit A waits contains unrelated wait %d", wait.ID)
		}
		if wait.Item == nil || wait.Item.ID != int64(unitA) {
			t.Errorf("unit A wait item = %+v, want %d", wait.Item, unitA)
		}
	}

	unitBOut := e.callOK("engineer-1", map[string]string{"item": fmt.Sprint(unitB)})
	if len(unitBOut.Waits) != 1 || unitBOut.Waits[0].ID != w5.Wait.ID {
		t.Errorf("unit B waits = %+v, want only %d", unitBOut.Waits, w5.Wait.ID)
	}
	workOut := e.callOK("engineer-1", map[string]string{"item": fmt.Sprint(work)})
	if len(workOut.Waits) != 1 || workOut.Waits[0].ID != w6.Wait.ID {
		t.Errorf("work item waits = %+v, want only %d", workOut.Waits, w6.Wait.ID)
	}
	taskOut := e.callOK("engineer-1", map[string]string{"item": fmt.Sprint(task)})
	if len(taskOut.Waits) != 1 || taskOut.Waits[0].ID != w10.Wait.ID {
		t.Errorf("task waits = %+v, want only %d", taskOut.Waits, w10.Wait.ID)
	}
	emptyWork := wtWorkItem(t, e, "engineer-1", "Empty work", unitB)
	emptyWorkRaw := e.rawOK("engineer-1", map[string]string{"item": fmt.Sprint(emptyWork)})
	emptyWorkMap := showObject(t, emptyWorkRaw)
	showAssertEmptyArray(t, "empty work item waits", emptyWorkMap["waits"])

	webRaw := e.rawOK("engineer-1", map[string]string{"project": "example/web"})
	webMap := showObject(t, webRaw)
	if got := wtWaitIDsFromRaw(t, webMap["waits"]); !equalInt64s(got, []int64{w9.Wait.ID}) {
		t.Errorf("web project waits = %v, want %v", got, []int64{w9.Wait.ID})
	}
	webWait := wtRawWaitByID(t, webMap["waits"], w9.Wait.ID)
	if string(webWait["started_by"]) != `"web-architect"` || string(webWait["waited_session"]) != `"engineer-1"` {
		t.Errorf("web wait names = %s", webWait)
	}

	// Renamed sessions are shown with their current names everywhere.
	wtRenameSession(t, e, "engineer-1", "engineer-renamed")
	wtRenameSession(t, e, "architect", "architect-renamed")
	renamedProjectRaw := e.rawOK("engineer-2", map[string]string{})
	renamedProject := showObject(t, renamedProjectRaw)
	renamedOpen := wtRawWaitByID(t, renamedProject["waits"], w4.Wait.ID)
	if string(renamedOpen["started_by"]) != `"engineer-renamed"` ||
		string(renamedOpen["waited_session"]) != `"architect-renamed"` {
		t.Errorf("renamed itemless wait = %s", renamedOpen)
	}
	renamedUnitRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(unitA)})
	renamedUnit := showObject(t, renamedUnitRaw)
	renamedSelf := wtRawWaitByID(t, renamedUnit["waits"], w7.Wait.ID)
	if string(renamedSelf["started_by"]) != `"engineer-renamed"` ||
		string(renamedSelf["ended_by"]) != `"engineer-renamed"` {
		t.Errorf("renamed self wait = %s", renamedSelf)
	}
	renamedAnswer := wtRawWaitByID(t, renamedUnit["waits"], w2.Wait.ID)
	if string(renamedAnswer["started_by"]) != `"engineer-renamed"` ||
		string(renamedAnswer["waited_session"]) != `"architect-renamed"` {
		t.Errorf("renamed answer wait = %s", renamedAnswer)
	}
	wtAssertWaitKeys(t, "renamed answer wait", mustMarshalJSON(t, renamedAnswer))
}

func equalInt64s(a, b []int64) bool {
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

// TestWaitToolsConcurrentDuplicateAndEnd checks concurrent starts collapse to one wait and concurrent ends return one result.
func TestWaitToolsConcurrentDuplicateAndEnd(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	ctx := withSession(t.Context(), "engineer-1")

	const workers = 8
	start := make(chan struct{})
	type startResult struct {
		out ledgerStartWaitOutput
		err error
	}
	startResults := make(chan startResult, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out, err := e.f.svc.startWait(ctx, ledgerStartWaitInput{
				Item: fmt.Sprint(unit), Kind: WaitLoad, Reason: "concurrent start",
			})
			startResults <- startResult{out: out, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(startResults)
	ids := make(map[int64]bool)
	fresh := 0
	for res := range startResults {
		if res.err != nil {
			t.Fatalf("concurrent start_wait: %v", res.err)
		}
		ids[res.out.Wait.ID] = true
		if !res.out.Duplicate {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("concurrent starts = %d waits, %d fresh; want 1 wait and 1 fresh", len(ids), fresh)
	}
	if got := wtWaitCount(t, e); got != 1 {
		t.Fatalf("concurrent start rows = %d, want 1", got)
	}

	wait := waitsQuery(t, e.f, WaitFilter{})[0]
	endStart := make(chan struct{})
	type endResult struct {
		out ledgerEndWaitOutput
		err error
	}
	endResults := make(chan endResult, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-endStart
			out, err := e.f.svc.endWait(ctx, ledgerEndWaitInput{Wait: int64(wait.ID)})
			endResults <- endResult{out: out, err: err}
		}()
	}
	close(endStart)
	wg.Wait()
	close(endResults)
	ended := 0
	for res := range endResults {
		if res.err != nil {
			t.Fatalf("concurrent end_wait: %v", res.err)
		}
		if !res.out.Duplicate {
			ended++
		}
		if res.out.Wait.EndedHow == nil || *res.out.Wait.EndedHow != "self" ||
			res.out.Wait.EndedBy == nil || *res.out.Wait.EndedBy != "engineer-1" {
			t.Errorf("concurrent end result = %+v, want self by engineer-1", res.out.Wait)
		}
	}
	if ended != 1 {
		t.Fatalf("concurrent ends reported %d fresh ends, want 1", ended)
	}
	endedRows := waitsQuery(t, e.f, WaitFilter{Open: waitsBoolPtr(false)})
	if len(endedRows) != 1 {
		t.Fatalf("ended wait rows = %d, want 1", len(endedRows))
	}
}

// TestWaitStartEndLastRecordedAndChanges checks tool writes count toward LastRecorded, start appends one wait-started change and end adds none.
func TestWaitStartEndLastRecordedAndChanges(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "architect", "Unit")
	e.f.clock.Advance(time.Minute)
	changes := wtChangeCount(t, e)
	startAt := e.f.clock.Now()
	started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": "load", "reason": "last recorded",
	})
	if recorded := waitsLastRecorded(t, e.f, e.sid("engineer-1")); !recorded.Equal(startAt) {
		t.Errorf("LastRecorded after start = %v, want %v", recorded, startAt)
	}
	if got := wtChangeCount(t, e); got != changes+1 {
		t.Errorf("start wait ledger_changes count = %d, want %d", got, changes+1)
	}
	e.f.clock.Advance(time.Minute)
	endAt := e.f.clock.Now()
	wtEndOK(t, e, "architect", map[string]any{"wait": started.Wait.ID})
	if recorded := waitsLastRecorded(t, e.f, e.sid("architect")); !recorded.Equal(endAt) {
		t.Errorf("LastRecorded after owner end = %v, want %v", recorded, endAt)
	}
	if recorded := waitsLastRecorded(t, e.f, e.sid("engineer-1")); !recorded.Equal(startAt) {
		t.Errorf("LastRecorded of starter after other end = %v, want %v", recorded, startAt)
	}
	if got := wtChangeCount(t, e); got != changes+1 {
		t.Errorf("end wait ledger_changes count = %d, want unchanged %d", got, changes+1)
	}
}

// TestStartWaitRetiredWaitedSession checks that ledger.start_wait refuses a
// retired session as the waited session, also one retired between the read and
// the write, names the session that took over its work and writes nothing.
func TestStartWaitRetiredWaitedSession(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		handOver  bool
		afterRead bool
		detailHas []string
	}{
		{name: "handed over", handOver: true, detailHas: []string{"waited_session", "reviewer-old", "retired", "reviewer-new"}},
		{name: "retired without hand-over", detailHas: []string{"waited_session", "reviewer-old", "retired", "without a hand-over"}},
		{
			name: "retired between read and write", handOver: true, afterRead: true,
			detailHas: []string{"waited_session", "reviewer-old", "retired", "reviewer-new"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newShowEnv(t)
			unit := wtUnit(t, e, "engineer-1", "Unit")
			e.f.sessions.add("reviewer-old", e.app)
			successor := e.f.sessions.add("reviewer-new", e.app)
			var handedOverTo session.SessionID
			if tc.handOver {
				handedOverTo = successor
			}
			retire := func() {
				retireFakeSession(t, e.f.sessions, "reviewer-old", e.f.clock.Now(), e.architect, handedOverTo)
			}
			if tc.afterRead {
				e.f.sessions.onceAfterByName("reviewer-old", retire)
			} else {
				retire()
			}
			before := dbtest.Dump(t, e.f.db)

			detail := wtFail(t, e, "engineer-1", "ledger.start_wait", map[string]any{
				"item": fmt.Sprint(unit), "kind": "answer", "waited_session": "reviewer-old", "reason": "needs a review",
			}, apperr.InvalidState, tc.detailHas...)
			if !tc.handOver && strings.Contains(detail, "reviewer-new") {
				t.Errorf("detail %q names reviewer-new for a retirement without a hand-over", detail)
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Fatalf("refused start_wait changed the database\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
