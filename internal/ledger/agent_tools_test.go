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
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type atLinkItem struct {
	ID     int64   `json:"id"`
	Kind   Kind    `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type atLink struct {
	ID           int64      `json:"id"`
	Item         atLinkItem `json:"item"`
	Kind         string     `json:"kind"`
	Ref          string     `json:"ref"`
	At           time.Time  `json:"at"`
	By           string     `json:"by"`
	RemovedAt    *time.Time `json:"removed_at"`
	RemovedBy    *string    `json:"removed_by"`
	RemoveReason *string    `json:"remove_reason"`
}

type atOutput struct {
	Link      atLink `json:"link"`
	Duplicate bool   `json:"duplicate"`
}

func atLinkOK(t *testing.T, e *showEnv, as string, args map[string]any) (atOutput, json.RawMessage) {
	t.Helper()
	res := e.f.call(t, as, "ledger.link_agent", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.link_agent status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out atOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.link_agent response %s: %v", res.Body, err)
	}
	return out, res.Body
}

func atUnlinkOK(t *testing.T, e *showEnv, as string, args map[string]any) (atOutput, json.RawMessage) {
	t.Helper()
	res := e.f.call(t, as, "ledger.unlink_agent", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.unlink_agent status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out atOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.unlink_agent response %s: %v", res.Body, err)
	}
	return out, res.Body
}

func atChanges(t *testing.T, e *showEnv) []Change {
	t.Helper()
	var out []Change
	if err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, 0, 0)
		return err
	}); err != nil {
		t.Fatalf("reading ledger changes: %v", err)
	}
	return out
}

func atAgentRows(t *testing.T, e *showEnv) []AgentLink {
	t.Helper()
	return agentLinksQuery(t, e.f, LinkFilter{})
}

func atAssertLinkKeys(t *testing.T, label string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	showAssertKeys(t, label, raw,
		"id", "item", "kind", "ref", "at", "by", "removed_at", "removed_by", "remove_reason")
	link := showObject(t, raw)
	showAssertKeys(t, label+".item", link["item"], "id", "kind", "title", "issue", "status")
	return link
}

func atAssertLocalTime(t *testing.T, label string, raw json.RawMessage, want time.Time) {
	t.Helper()
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("decoding %s %s: %v", label, raw, err)
	}
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("parsing %s %q: %v", label, text, err)
	}
	if !got.Equal(want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
	_, wantOffset := want.In(time.Local).Zone()
	_, gotOffset := got.Zone()
	if gotOffset != wantOffset {
		t.Errorf("%s offset = %d, want local offset %d", label, gotOffset, wantOffset)
	}
}

func atDecodeFragment(t *testing.T, label string, raw []byte) (map[string]json.RawMessage, map[string]map[string]json.RawMessage) {
	t.Helper()
	var doc struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decoding %s fragment: %v", label, err)
	}
	return doc.Components.Schemas, doc.Paths
}

type atSchema struct {
	Properties           map[string]json.RawMessage `json:"properties"`
	Required             []string                   `json:"required"`
	AdditionalProperties *bool                      `json:"additionalProperties"`
	Type                 json.RawMessage            `json:"type"`
	Format               string                     `json:"format"`
	AnyOf                []json.RawMessage          `json:"anyOf"`
}

func atDecodeSchema(t *testing.T, label string, raw json.RawMessage) atSchema {
	t.Helper()
	var shape atSchema
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatalf("decoding schema %s: %v", label, err)
	}
	return shape
}

func atAssertProperties(t *testing.T, label string, got map[string]json.RawMessage, want ...string) {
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

func atAssertRequired(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	sortedGot := append([]string(nil), got...)
	sort.Strings(sortedGot)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(sortedGot, ",") != strings.Join(sortedWant, ",") {
		t.Errorf("%s required = %v, want %v", label, got, want)
	}
}

func atAllowsNull(t *testing.T, label string, raw json.RawMessage) bool {
	t.Helper()
	shape := atDecodeSchema(t, label, raw)
	var single string
	if err := json.Unmarshal(shape.Type, &single); err == nil && single == "null" {
		return true
	}
	var list []string
	if err := json.Unmarshal(shape.Type, &list); err == nil {
		for _, name := range list {
			if name == "null" {
				return true
			}
		}
	}
	for _, altRaw := range shape.AnyOf {
		alt := atDecodeSchema(t, label+" anyOf", altRaw)
		var altSingle string
		if err := json.Unmarshal(alt.Type, &altSingle); err == nil && altSingle == "null" {
			return true
		}
	}
	return false
}

// TestAgentToolsDeclarationAndOpenAPI checks both agent link tools are registered and their fragments match the declared contract.
func TestAgentToolsDeclarationAndOpenAPI(t *testing.T) {
	t.Parallel()
	byID := make(map[string]tool)
	for _, tl := range tools() {
		if tl.implemented() {
			byID[tl.operation.Descriptor().ID] = tl
		}
	}
	for _, spec := range []struct {
		id, path, inputSchema, outputSchema string
	}{
		{"ledger.link_agent", "/ledger/link_agent", "ledgerLinkAgentBody", "ledgerLinkAgentOutput"},
		{"ledger.unlink_agent", "/ledger/unlink_agent", "ledgerUnlinkAgentBody", "ledgerUnlinkAgentOutput"},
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
		if !strings.Contains(strings.ToLower(desc.Summary), "agent") ||
			!strings.Contains(strings.ToLower(desc.Summary), "link") ||
			strings.TrimSpace(desc.Description) == "" {
			t.Errorf("%s summary/description = %q / %q", spec.id, desc.Summary, desc.Description)
		}
		schemas, paths := atDecodeFragment(t, spec.id, tl.spec.Document)
		if _, ok := paths[spec.path]["post"]; !ok {
			t.Errorf("%s fragment lacks POST %s", spec.id, spec.path)
		}
		if _, ok := schemas[spec.inputSchema]; !ok {
			t.Errorf("%s fragment lacks %s", spec.id, spec.inputSchema)
		}
		if _, ok := schemas[spec.outputSchema]; !ok {
			t.Errorf("%s fragment lacks %s", spec.id, spec.outputSchema)
		}
		if _, ok := schemas["ledgerAgent"]; !ok {
			t.Errorf("%s fragment lacks ledgerAgent", spec.id)
		}
	}

	linkSchemas, _ := atDecodeFragment(t, "ledger.link_agent", byID["ledger.link_agent"].spec.Document)
	unlinkSchemas, _ := atDecodeFragment(t, "ledger.unlink_agent", byID["ledger.unlink_agent"].spec.Document)

	linkBody := atDecodeSchema(t, "ledgerLinkAgentBody", linkSchemas["ledgerLinkAgentBody"])
	atAssertProperties(t, "ledgerLinkAgentBody", linkBody.Properties, "item", "kind", "ref")
	atAssertRequired(t, "ledgerLinkAgentBody", linkBody.Required, "item", "kind", "ref")
	if linkBody.AdditionalProperties == nil || *linkBody.AdditionalProperties {
		t.Errorf("ledgerLinkAgentBody additionalProperties = %v, want false", linkBody.AdditionalProperties)
	}
	linkOutput := atDecodeSchema(t, "ledgerLinkAgentOutput", linkSchemas["ledgerLinkAgentOutput"])
	atAssertProperties(t, "ledgerLinkAgentOutput", linkOutput.Properties, "link", "duplicate")
	if !strings.Contains(string(linkOutput.Properties["link"]), "ledgerAgent") {
		t.Errorf("ledgerLinkAgentOutput.link schema = %s, want ledgerAgent ref", linkOutput.Properties["link"])
	}

	unlinkBody := atDecodeSchema(t, "ledgerUnlinkAgentBody", unlinkSchemas["ledgerUnlinkAgentBody"])
	atAssertProperties(t, "ledgerUnlinkAgentBody", unlinkBody.Properties, "link", "reason")
	atAssertRequired(t, "ledgerUnlinkAgentBody", unlinkBody.Required, "link", "reason")
	if unlinkBody.AdditionalProperties == nil || *unlinkBody.AdditionalProperties {
		t.Errorf("ledgerUnlinkAgentBody additionalProperties = %v, want false", unlinkBody.AdditionalProperties)
	}
	unlinkOutput := atDecodeSchema(t, "ledgerUnlinkAgentOutput", unlinkSchemas["ledgerUnlinkAgentOutput"])
	atAssertProperties(t, "ledgerUnlinkAgentOutput", unlinkOutput.Properties, "link", "duplicate")
	if !strings.Contains(string(unlinkOutput.Properties["link"]), "ledgerAgent") {
		t.Errorf("ledgerUnlinkAgentOutput.link schema = %s, want ledgerAgent ref", unlinkOutput.Properties["link"])
	}

	linkAgentSchema := linkSchemas["ledgerAgent"]
	if string(unlinkSchemas["ledgerAgent"]) != string(linkAgentSchema) {
		t.Error("ledgerAgent schema differs between ledger.link_agent and ledger.unlink_agent fragments")
	}
	agentShape := atDecodeSchema(t, "ledgerAgent", linkAgentSchema)
	atAssertProperties(t, "ledgerAgent", agentShape.Properties,
		"id", "item", "kind", "ref", "at", "by", "removed_at", "removed_by", "remove_reason")
	if !strings.Contains(string(agentShape.Properties["item"]), `"$ref": "#/components/schemas/ledgerItem"`) {
		t.Errorf("ledgerAgent.item schema = %s, want ledgerItem ref", agentShape.Properties["item"])
	}
	if atAllowsNull(t, "ledgerAgent.item", agentShape.Properties["item"]) {
		t.Errorf("ledgerAgent.item schema = %s, want non-null ledgerItem", agentShape.Properties["item"])
	}
	for _, field := range []string{"at"} {
		shape := atDecodeSchema(t, "ledgerAgent."+field, agentShape.Properties[field])
		if shape.Format != "date-time" {
			t.Errorf("ledgerAgent.%s format = %q, want date-time", field, shape.Format)
		}
	}
	for _, field := range []string{"removed_at", "removed_by", "remove_reason"} {
		if !atAllowsNull(t, "ledgerAgent."+field, agentShape.Properties[field]) {
			t.Errorf("ledgerAgent.%s schema = %s, want null allowed", field, agentShape.Properties[field])
		}
	}
	removedAtShape := atDecodeSchema(t, "ledgerAgent.removed_at", agentShape.Properties["removed_at"])
	if removedAtShape.Format != "date-time" {
		t.Errorf("ledgerAgent.removed_at format = %q, want date-time", removedAtShape.Format)
	}
	idShape := atDecodeSchema(t, "ledgerAgent.id", agentShape.Properties["id"])
	var idType string
	if err := json.Unmarshal(idShape.Type, &idType); err != nil || idType != "integer" {
		t.Errorf("ledgerAgent.id type = %s, want integer", idShape.Type)
	}
	if idShape.Format != "int64" {
		t.Errorf("ledgerAgent.id format = %q, want int64", idShape.Format)
	}

	itemDesc := linkBody.Properties["item"]
	for _, want := range []string{"12", "#41", "example/app#41", "default project", "unit", "work item"} {
		if !strings.Contains(string(itemDesc), want) {
			t.Errorf("ledgerLinkAgentBody.item description = %s, does not contain %q", itemDesc, want)
		}
	}
	kindDesc := string(linkBody.Properties["kind"])
	for _, want := range []string{"workflow", "agent"} {
		if !strings.Contains(kindDesc, want) {
			t.Errorf("ledgerLinkAgentBody.kind description = %s, does not contain %q", kindDesc, want)
		}
	}
	refDesc := string(linkBody.Properties["ref"])
	for _, want := range []string{"wf_", "64", "Claude Code"} {
		if !strings.Contains(refDesc, want) {
			t.Errorf("ledgerLinkAgentBody.ref description = %s, does not contain %q", refDesc, want)
		}
	}
}

// TestLinkAgentAcceptanceAndChanges checks the link_agent acceptances, response fields, changes and ended items.
func TestLinkAgentAcceptanceAndChanges(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 41", "parent": fmt.Sprint(unit),
	})[0]

	ch := e.f.svc.Subscribe()
	baseline := len(atChanges(t, e))
	linkAt := e.f.clock.Now()
	first, raw := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_3a9c",
	})
	if first.Duplicate {
		t.Error("first link_agent reported duplicate")
	}
	showAssertKeys(t, "link_agent response", raw, "link", "duplicate")
	linkObj := atAssertLinkKeys(t, "link_agent link", showObject(t, raw)["link"])
	showAssertNull(t, "active link removed_at", linkObj["removed_at"])
	showAssertNull(t, "active link removed_by", linkObj["removed_by"])
	showAssertNull(t, "active link remove_reason", linkObj["remove_reason"])
	atAssertLocalTime(t, "link_agent at", linkObj["at"], linkAt)
	if first.Link.ID <= 0 || first.Link.Kind != LinkWorkflow || first.Link.Ref != "wf_3a9c" ||
		first.Link.By != "engineer-1" || !first.Link.At.Equal(linkAt) ||
		first.Link.RemovedAt != nil || first.Link.RemovedBy != nil || first.Link.RemoveReason != nil {
		t.Errorf("first link = %+v, want active workflow link by engineer-1 at %v", first.Link, linkAt)
	}
	if first.Link.Item.ID != int64(unit) || first.Link.Item.Kind != KindUnit ||
		first.Link.Item.Title != "Unit 15" || first.Link.Item.Issue == nil ||
		*first.Link.Item.Issue != "example/app#15" || first.Link.Item.Status != EventCreated.Label() {
		t.Errorf("first link item = %+v, want unit %d with issue example/app#15", first.Link.Item, unit)
	}
	wtSignal(t, ch)

	changes := atChanges(t, e)
	if len(changes) != baseline+1 {
		t.Fatalf("changes after link = %d, want %d", len(changes), baseline+1)
	}
	chg := changes[baseline]
	if chg.Kind != ChangeAgentLinked || chg.Project != e.app || chg.Item != unit ||
		chg.Ref != first.Link.ID || !chg.At.Equal(linkAt) || chg.By != e.sid("engineer-1") {
		t.Errorf("link change = %+v, want agent-linked for item %d ref %d by engineer-1 at %v",
			chg, unit, first.Link.ID, linkAt)
	}
	showAssertKeys(t, "agent-linked data", chg.Data, "kind", "ref")
	dataMap := showObject(t, chg.Data)
	if string(dataMap["kind"]) != `"workflow"` || string(dataMap["ref"]) != `"wf_3a9c"` {
		t.Errorf("agent-linked data = %s", chg.Data)
	}

	e.f.clock.Advance(time.Minute)
	lastOfEngineer := waitsLastRecorded(t, e.f, e.sid("engineer-1"))
	duplicate, duplicateRaw := atLinkOK(t, e, "engineer-2", map[string]any{
		"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_3a9c",
	})
	if !duplicate.Duplicate || duplicate.Link.ID != first.Link.ID ||
		duplicate.Link.By != "engineer-1" || !duplicate.Link.At.Equal(linkAt) {
		t.Errorf("duplicate link = %+v, want original link %d by engineer-1 at %v",
			duplicate, first.Link.ID, linkAt)
	}
	atAssertLinkKeys(t, "duplicate link", showObject(t, duplicateRaw)["link"])
	wtNoSignal(t, ch)
	if got := len(atChanges(t, e)); got != baseline+1 {
		t.Errorf("duplicate link added changes: %d, want %d", got, baseline+1)
	}
	if got := waitsLastRecorded(t, e.f, e.sid("engineer-1")); !got.Equal(lastOfEngineer) {
		t.Errorf("duplicate link changed LastRecorded(engineer-1) to %v, want %v", got, lastOfEngineer)
	}
	if got := waitsLastRecorded(t, e.f, e.sid("engineer-2")); !got.IsZero() {
		t.Errorf("duplicate link set LastRecorded(engineer-2) = %v, want zero", got)
	}
	if rows := atAgentRows(t, e); len(rows) != 1 || int64(rows[0].ID) != first.Link.ID {
		t.Fatalf("agent rows after duplicate = %+v, want only %d", rows, first.Link.ID)
	}

	e.f.clock.Advance(time.Minute)
	second, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work), "kind": LinkAgent, "ref": "a7f20e",
	})
	if second.Duplicate || second.Link.Item.ID != int64(work) ||
		second.Link.Item.Kind != KindWorkItem || second.Link.Item.Issue != nil ||
		second.Link.Kind != LinkAgent ||
		second.Link.Ref != "a7f20e" || second.Link.By != "engineer-1" {
		t.Errorf("subagent link = %+v, want agent a7f20e on work item %d", second.Link, work)
	}
	wtSignal(t, ch)
	if got := len(atChanges(t, e)); got != baseline+2 {
		t.Errorf("changes after second link = %d, want %d", got, baseline+2)
	}
	unitRows := agentLinksQuery(t, e.f, LinkFilter{Items: []ItemID{unit}})
	if len(unitRows) != 1 || int64(unitRows[0].ID) != first.Link.ID || unitRows[0].Project != e.app {
		t.Errorf("unit links = %+v, want only %d in project %d", unitRows, first.Link.ID, e.app)
	}
	workRows := agentLinksQuery(t, e.f, LinkFilter{Items: []ItemID{work}})
	if len(workRows) != 1 || int64(workRows[0].ID) != second.Link.ID || workRows[0].Project != e.app {
		t.Errorf("work links = %+v, want only %d in project %d", workRows, second.Link.ID, e.app)
	}

	endedUnit := wtUnit(t, e, "engineer-1", "Ended unit")
	wtAddEvents(t, e, "engineer-1", endedUnit, EventLanded)
	endedUnitLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(endedUnit), "kind": LinkWorkflow, "ref": "wf_ended_unit",
	})
	if endedUnitLink.Link.Item.Status != EventLanded.Label() {
		t.Errorf("ended unit link status = %q, want %q", endedUnitLink.Link.Item.Status, EventLanded.Label())
	}
	endedWork := wtWorkItem(t, e, "engineer-1", "Ended work", unit)
	wtAddEvents(t, e, "engineer-1", endedWork, EventCompleted)
	endedWorkLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(endedWork), "kind": LinkAgent, "ref": "a_ended_work",
	})
	if endedWorkLink.Link.Item.Status != EventCompleted.Label() {
		t.Errorf("ended work link status = %q, want %q", endedWorkLink.Link.Item.Status, EventCompleted.Label())
	}
}

// TestLinkAgentValidationAndErrors checks every rejection rule, error code and untouched ledger.
func TestLinkAgentValidationAndErrors(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("engineer-1", "", map[string]any{
		"kind": "task", "title": "Task 9", "issue": 9,
	})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work 41", "parent": fmt.Sprint(unit),
	})
	e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work 42", "parent": fmt.Sprint(unit),
	})
	e.f.sessions.add("no-project", 0)
	baselineChanges := len(atChanges(t, e))

	cases := []struct {
		label    string
		as       string
		args     map[string]any
		want     apperr.Code
		contains []string
	}{
		{"missing item", "engineer-1", map[string]any{"kind": LinkWorkflow, "ref": "wf_abc"}, apperr.InvalidArgument, []string{"item"}},
		{"empty item", "engineer-1", map[string]any{"item": "", "kind": LinkWorkflow, "ref": "wf_abc"}, apperr.InvalidArgument, []string{"item"}},
		{"blank item", "engineer-1", map[string]any{"item": "   ", "kind": LinkWorkflow, "ref": "wf_abc"}, apperr.InvalidArgument, []string{"item"}},
		{"missing kind", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "ref": "wf_abc"}, apperr.InvalidArgument, []string{"kind"}},
		{"empty kind", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": "", "ref": "wf_abc"}, apperr.InvalidArgument, []string{"kind"}},
		{"blank kind", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": "  ", "ref": "wf_abc"}, apperr.InvalidArgument, []string{"kind"}},
		{"missing ref", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow}, apperr.InvalidArgument, []string{"ref"}},
		{"empty ref", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": ""}, apperr.InvalidArgument, []string{"ref"}},
		{"blank ref", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "   "}, apperr.InvalidArgument, []string{"ref"}},
		{"unknown kind", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": "deploy", "ref": "wf_abc"}, apperr.InvalidArgument, []string{"kind", "deploy", "workflow", "agent"}},
		{"workflow wrong prefix", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "a7f20e"}, apperr.InvalidArgument, []string{"ref", "wf_"}},
		{"agent wrong prefix", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "wf_3a9c"}, apperr.InvalidArgument, []string{"ref", "a"}},
		{"workflow prefix only", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_"}, apperr.InvalidArgument, []string{"ref"}},
		{"agent prefix only", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "a"}, apperr.InvalidArgument, []string{"ref"}},
		{"workflow bad character", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_bad.ref"}, apperr.InvalidArgument, []string{"ref"}},
		{"agent bad character", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "a bad/ref"}, apperr.InvalidArgument, []string{"ref"}},
		{"agent non ascii", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "aé"}, apperr.InvalidArgument, []string{"ref"}},
		{"workflow too long", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_" + strings.Repeat("x", 62)}, apperr.InvalidArgument, []string{"ref"}},
		{"agent too long", "engineer-1", map[string]any{"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "a" + strings.Repeat("x", 64)}, apperr.InvalidArgument, []string{"ref"}},
		{"task and unknown kind", "engineer-1", map[string]any{"item": fmt.Sprint(task), "kind": "deploy", "ref": "wf_abc"}, apperr.InvalidArgument, []string{"kind", "deploy"}},
		{"task and invalid ref", "engineer-1", map[string]any{"item": fmt.Sprint(task), "kind": LinkWorkflow, "ref": "a_bad"}, apperr.InvalidArgument, []string{"ref", "wf_"}},
		{"task rejected", "engineer-1", map[string]any{"item": fmt.Sprint(task), "kind": LinkWorkflow, "ref": "wf_task9"}, apperr.InvalidArgument, []string{"task", "unit or work item"}},
		{"missing item id", "engineer-1", map[string]any{"item": "99999", "kind": LinkWorkflow, "ref": "wf_missing"}, apperr.NotFound, []string{"99999"}},
		{"missing issue", "engineer-1", map[string]any{"item": "#99999", "kind": LinkWorkflow, "ref": "wf_issue"}, apperr.NotRecorded, []string{"#99999"}},
		{"missing project issue", "engineer-1", map[string]any{"item": "example/app#99999", "kind": LinkWorkflow, "ref": "wf_pissue"}, apperr.NotRecorded, []string{"example/app#99999"}},
		{"unknown project", "engineer-1", map[string]any{"item": "unknown/project#1", "kind": LinkWorkflow, "ref": "wf_unknown"}, apperr.UnknownProject, []string{"unknown/project"}},
		{"no default project", "no-project", map[string]any{"item": "#15", "kind": LinkWorkflow, "ref": "wf_noproj"}, apperr.InvalidArgument, []string{"default project"}},
		{"missing session", "", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_nosession"}, apperr.NoSessionKey, nil},
		{"missing session and fields", "", map[string]any{}, apperr.NoSessionKey, nil},
		{"unregistered session", "nobody", map[string]any{"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_nobody"}, apperr.NotRegistered, nil},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.label, func(t *testing.T) {
			wtFail(t, e, tc.as, "ledger.link_agent", tc.args, tc.want, tc.contains...)
			if got := len(atChanges(t, e)); got != baselineChanges {
				t.Errorf("failed %s added changes: %d, want %d", tc.label, got, baselineChanges)
			}
			if got := len(atAgentRows(t, e)); got != 0 {
				t.Errorf("failed %s left %d agent rows, want 0", tc.label, got)
			}
		})
	}

	res := e.f.call(t, "engineer-1", "ledger.link_agent", map[string]any{
		"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_project",
		"project": "example/app",
	})
	if res.Status != http.StatusBadRequest || res.Code != apperr.InvalidArgument {
		t.Errorf("project field response = %d code %q body %s, want 400 invalid-argument", res.Status, res.Code, res.Body)
	}
	if got := len(atAgentRows(t, e)); got != 0 {
		t.Errorf("project field call left %d agent rows, want 0", got)
	}

	maxWorkflow := "wf_" + strings.Repeat("a", 61)
	maxAgent := "a" + strings.Repeat("b", 63)
	if len(maxWorkflow) != 64 || len(maxAgent) != 64 {
		t.Fatalf("test references have lengths %d and %d, want 64", len(maxWorkflow), len(maxAgent))
	}
	for _, valid := range []struct {
		item ItemID
		kind string
		ref  string
	}{
		{unit, LinkWorkflow, maxWorkflow},
		{unit, LinkWorkflow, "wf_A1_b-c"},
		{unit, LinkAgent, maxAgent},
		{unit, LinkAgent, "aZ0_-"},
	} {
		out, _ := atLinkOK(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(valid.item), "kind": valid.kind, "ref": valid.ref,
		})
		if out.Duplicate || out.Link.Kind != valid.kind || out.Link.Ref != valid.ref {
			t.Errorf("valid link %s %q = %+v", valid.kind, valid.ref, out)
		}
	}

	explicit, _ := atLinkOK(t, e, "no-project", map[string]any{
		"item": "example/app#15", "kind": LinkWorkflow, "ref": "wf_explicit",
	})
	if explicit.Link.Item.ID != int64(unit) {
		t.Errorf("explicit project reference item = %+v, want unit %d", explicit.Link.Item, unit)
	}
	otherDefault, _ := atLinkOK(t, e, "web-architect", map[string]any{
		"item": "example/app#15", "kind": LinkWorkflow, "ref": "wf_other_default",
	})
	if otherDefault.Link.Item.ID != int64(unit) {
		t.Errorf("explicit project reference with another default project item = %+v, want unit %d", otherDefault.Link.Item, unit)
	}
	defaultRef, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": "#15", "kind": LinkWorkflow, "ref": "wf_session_default",
	})
	if defaultRef.Link.Item.ID != int64(unit) {
		t.Errorf("session default project reference item = %+v, want unit %d", defaultRef.Link.Item, unit)
	}
}

// TestLinkAgentConflictNamesOriginalItem checks REQ-ledger-083: a ref active on another item is rejected and names that item.
func TestLinkAgentConflictNamesOriginalItem(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("engineer-1", "", map[string]any{
		"kind": "task", "title": "Task 9", "issue": 9,
	})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	work41 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 41", "parent": fmt.Sprint(unit),
	})[0]
	work42 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 42", "parent": fmt.Sprint(unit),
	})[0]
	libUnit := queryAddItem(t, e.f, itemRow{ProjectID: e.lib, Kind: KindUnit, Title: "Lib unit"})
	first, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work41), "kind": LinkAgent, "ref": "a7f20e",
	})
	baseline := len(atChanges(t, e))
	detail := wtFail(t, e, "engineer-1", "ledger.link_agent", map[string]any{
		"item": fmt.Sprint(work42), "kind": LinkAgent, "ref": "a7f20e",
	}, apperr.InvalidArgument, fmt.Sprint(work41), "Work item")
	for _, want := range []string{"a7f20e", "Work item 41"} {
		if !strings.Contains(detail, want) {
			t.Errorf("conflict detail %q does not contain %q", detail, want)
		}
	}
	taskDetail := wtFail(t, e, "engineer-1", "ledger.link_agent", map[string]any{
		"item": fmt.Sprint(task), "kind": LinkAgent, "ref": "a7f20e",
	}, apperr.InvalidArgument, "task")
	if strings.Contains(taskDetail, "a7f20e") || strings.Contains(taskDetail, "Work item 41") {
		t.Errorf("task item error %q reports the active link conflict before rejecting the task", taskDetail)
	}
	crossDetail := wtFail(t, e, "web-architect", "ledger.link_agent", map[string]any{
		"item": fmt.Sprint(libUnit), "kind": LinkAgent, "ref": "a7f20e",
	}, apperr.InvalidArgument, fmt.Sprint(work41), "Work item")
	for _, want := range []string{"a7f20e", "Work item 41"} {
		if !strings.Contains(crossDetail, want) {
			t.Errorf("cross-project conflict detail %q does not contain %q", crossDetail, want)
		}
	}
	if got := len(atChanges(t, e)); got != baseline {
		t.Errorf("conflicts added changes: %d, want %d", got, baseline)
	}
	rows := agentLinksQuery(t, e.f, LinkFilter{Ref: "a7f20e"})
	if len(rows) != 1 || int64(rows[0].ID) != first.Link.ID || rows[0].Item != work41 ||
		rows[0].Project != e.app || !rows[0].RemovedAt.IsZero() {
		t.Errorf("conflicts changed agent rows: %+v", rows)
	}
	active := agentLinksQuery(t, e.f, LinkFilter{Kind: LinkAgent, Ref: "a7f20e", Active: true})
	if len(active) != 1 || int64(active[0].ID) != first.Link.ID || active[0].Item != work41 ||
		active[0].Project != e.app {
		t.Errorf("active links for a7f20e after cross-project conflict = %+v, want only %d on %d in project %d",
			active, first.Link.ID, work41, e.app)
	}
}

// TestUnlinkAgentLifecycleAndReuse checks unlink acceptance, duplicate repeats with an empty reason, reuse, current names, changes and LastRecorded.
func TestUnlinkAgentLifecycleAndReuse(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	work41 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 41", "parent": fmt.Sprint(unit),
	})[0]
	work42 := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 42", "parent": fmt.Sprint(unit),
	})[0]
	ch := e.f.svc.Subscribe()
	baseline := len(atChanges(t, e))

	linkAt := e.f.clock.Now()
	first, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work42), "kind": LinkAgent, "ref": "a7f20e",
	})
	wtSignal(t, ch)
	if got := waitsLastRecorded(t, e.f, e.sid("engineer-1")); !got.Equal(linkAt) {
		t.Errorf("LastRecorded(engineer-1) after link = %v, want %v", got, linkAt)
	}
	changes := atChanges(t, e)
	if len(changes) != baseline+1 || changes[baseline].Kind != ChangeAgentLinked ||
		changes[baseline].Item != work42 || changes[baseline].Ref != first.Link.ID ||
		changes[baseline].By != e.sid("engineer-1") {
		t.Fatalf("changes after link = %+v", changes[baseline:])
	}

	wtRenameSession(t, e, "engineer-1", "engineer-renamed")
	wtRenameSession(t, e, "architect", "architect-renamed")

	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"reason": "wrong"}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"reason": "   "}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": 0, "reason": "wrong"}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": 0, "reason": "   "}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": -3, "reason": "wrong"}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": -3, "reason": "   "}, apperr.InvalidArgument, "link")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": 99999, "reason": "wrong"}, apperr.NotFound, "99999")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": 99999, "reason": "   "}, apperr.NotFound, "99999")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": first.Link.ID, "reason": "   "}, apperr.InvalidArgument, "reason")
	wtFail(t, e, "architect-renamed", "ledger.unlink_agent", map[string]any{"link": first.Link.ID}, apperr.InvalidArgument, "reason")
	wtFail(t, e, "", "ledger.unlink_agent", map[string]any{"link": first.Link.ID, "reason": "wrong"}, apperr.NoSessionKey)
	wtFail(t, e, "", "ledger.unlink_agent", map[string]any{}, apperr.NoSessionKey)
	wtFail(t, e, "", "ledger.unlink_agent", map[string]any{"link": 0, "reason": "   "}, apperr.NoSessionKey)
	if got := len(atChanges(t, e)); got != baseline+1 {
		t.Errorf("failed unlink added changes: %d, want %d", got, baseline+1)
	}
	if got := waitsLastRecorded(t, e.f, e.sid("architect-renamed")); !got.IsZero() {
		t.Errorf("failed unlink set LastRecorded(architect) = %v, want zero", got)
	}

	e.f.clock.Advance(time.Minute)
	endAt := e.f.clock.Now()
	removed, raw := atUnlinkOK(t, e, "architect-renamed", map[string]any{
		"link": first.Link.ID, "reason": "  registered on the wrong work item  ",
	})
	wtSignal(t, ch)
	if removed.Duplicate {
		t.Error("first unlink reported duplicate")
	}
	showAssertKeys(t, "unlink_agent response", raw, "link", "duplicate")
	removedObj := atAssertLinkKeys(t, "unlink_agent link", showObject(t, raw)["link"])
	atAssertLocalTime(t, "unlink_agent removed_at", removedObj["removed_at"], endAt)
	if removed.Link.ID != first.Link.ID || removed.Link.Kind != LinkAgent || removed.Link.Ref != "a7f20e" ||
		removed.Link.Item.ID != int64(work42) || removed.Link.By != "engineer-renamed" ||
		!removed.Link.At.Equal(linkAt) || removed.Link.RemovedAt == nil ||
		!removed.Link.RemovedAt.Equal(endAt) || removed.Link.RemovedBy == nil ||
		*removed.Link.RemovedBy != "architect-renamed" || removed.Link.RemoveReason == nil ||
		*removed.Link.RemoveReason != "  registered on the wrong work item  " {
		t.Errorf("removed link = %+v, want current names and reason", removed.Link)
	}
	if got := waitsLastRecorded(t, e.f, e.sid("architect-renamed")); !got.Equal(endAt) {
		t.Errorf("LastRecorded(architect) after unlink = %v, want %v", got, endAt)
	}
	changes = atChanges(t, e)
	if len(changes) != baseline+2 {
		t.Fatalf("changes after unlink = %d, want %d", len(changes), baseline+2)
	}
	unlinked := changes[baseline+1]
	if unlinked.Kind != ChangeAgentUnlinked || unlinked.Project != e.app || unlinked.Item != work42 ||
		unlinked.Ref != first.Link.ID || !unlinked.At.Equal(endAt) || unlinked.By != e.sid("architect-renamed") {
		t.Errorf("unlink change = %+v", unlinked)
	}
	showAssertKeys(t, "agent-unlinked data", unlinked.Data, "kind", "ref")
	dataMap := showObject(t, unlinked.Data)
	if string(dataMap["kind"]) != `"agent"` || string(dataMap["ref"]) != `"a7f20e"` {
		t.Errorf("agent-unlinked data = %s", unlinked.Data)
	}

	rows := atAgentRows(t, e)
	if len(rows) != 1 {
		t.Fatalf("agent rows after unlink = %+v, want one", rows)
	}
	stored := rows[0]
	if int64(stored.ID) != first.Link.ID || stored.Project != e.app || stored.Item != work42 ||
		stored.Kind != LinkAgent || stored.Ref != "a7f20e" || !stored.At.Equal(linkAt) ||
		stored.By != e.sid("engineer-renamed") || !stored.RemovedAt.Equal(endAt) ||
		stored.RemovedBy != e.sid("architect-renamed") ||
		stored.RemoveReason != "  registered on the wrong work item  " {
		t.Errorf("stored row after unlink = %+v", stored)
	}

	e.f.clock.Advance(time.Minute)
	lastSequences := len(atChanges(t, e))
	again, againRaw := atUnlinkOK(t, e, "engineer-renamed", map[string]any{
		"link": first.Link.ID, "reason": "",
	})
	wtNoSignal(t, ch)
	if !again.Duplicate || again.Link.ID != first.Link.ID ||
		again.Link.RemovedAt == nil || !again.Link.RemovedAt.Equal(endAt) ||
		again.Link.RemovedBy == nil || *again.Link.RemovedBy != "architect-renamed" ||
		again.Link.RemoveReason == nil ||
		*again.Link.RemoveReason != "  registered on the wrong work item  " {
		t.Errorf("duplicate unlink = %+v, want original removed link", again)
	}
	atAssertLocalTime(t, "duplicate removed_at", showObject(t, showObject(t, againRaw)["link"])["removed_at"], endAt)
	if got := len(atChanges(t, e)); got != lastSequences {
		t.Errorf("duplicate unlink added changes: %d, want %d", got, lastSequences)
	}
	if got := waitsLastRecorded(t, e.f, e.sid("engineer-renamed")); !got.Equal(linkAt) {
		t.Errorf("duplicate unlink changed LastRecorded(engineer) to %v, want %v", got, linkAt)
	}

	e.f.clock.Advance(time.Minute)
	relinkAt := e.f.clock.Now()
	relinked, _ := atLinkOK(t, e, "engineer-renamed", map[string]any{
		"item": fmt.Sprint(work41), "kind": LinkAgent, "ref": "a7f20e",
	})
	wtSignal(t, ch)
	if relinked.Duplicate || relinked.Link.ID == first.Link.ID ||
		relinked.Link.Item.ID != int64(work41) || relinked.Link.RemovedAt != nil ||
		!relinked.Link.At.Equal(relinkAt) {
		t.Errorf("relinked agent = %+v, want new active link on work item %d", relinked, work41)
	}
	active := agentLinksQuery(t, e.f, LinkFilter{Kind: LinkAgent, Ref: "a7f20e", Active: true})
	if len(active) != 1 || int64(active[0].ID) != relinked.Link.ID || active[0].Item != work41 {
		t.Errorf("active links for a7f20e = %+v, want only %d on %d", active, relinked.Link.ID, work41)
	}
	all := agentLinksQuery(t, e.f, LinkFilter{Kind: LinkAgent, Ref: "a7f20e"})
	if len(all) != 2 || int64(all[0].ID) != first.Link.ID || int64(all[1].ID) != relinked.Link.ID {
		t.Errorf("all links for a7f20e = %+v, want removed %d then active %d", all, first.Link.ID, relinked.Link.ID)
	}

	e.f.clock.Advance(time.Minute)
	removedAgain, _ := atUnlinkOK(t, e, "engineer-2", map[string]any{
		"link": relinked.Link.ID, "reason": "moved",
	})
	if removedAgain.Link.ID != relinked.Link.ID || removedAgain.Link.RemovedBy == nil ||
		*removedAgain.Link.RemovedBy != "engineer-2" || removedAgain.Link.RemoveReason == nil ||
		*removedAgain.Link.RemoveReason != "moved" {
		t.Errorf("unlink by another session = %+v", removedAgain)
	}
}

// TestAgentToolsConcurrentLinks checks concurrent links to the same and to different items.
func TestAgentToolsConcurrentLinks(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	if _, ok := e.f.lookupTool("ledger.link_agent"); !ok {
		t.Fatal("ledger.link_agent is not implemented")
	}
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other unit"})[0]
	baseline := len(atChanges(t, e))

	const workers = 4
	start := make(chan struct{})
	type result struct {
		res toolResult
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		as := "engineer-1"
		if i%2 == 1 {
			as = "engineer-2"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- result{res: e.f.call(t, as, "ledger.link_agent", map[string]any{
				"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_concurrent_same",
			})}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	ids := make(map[int64]bool)
	fresh := 0
	for entry := range results {
		if entry.res.Status != http.StatusOK {
			t.Fatalf("concurrent same-item link status = %d, code = %q, body = %s",
				entry.res.Status, entry.res.Code, entry.res.Body)
		}
		var out atOutput
		if err := json.Unmarshal(entry.res.Body, &out); err != nil {
			t.Fatalf("decoding concurrent same-item response %s: %v", entry.res.Body, err)
		}
		ids[out.Link.ID] = true
		if !out.Duplicate {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Errorf("concurrent same-item results = %d links, %d fresh; want one link and one fresh", len(ids), fresh)
	}
	if rows := agentLinksQuery(t, e.f, LinkFilter{Kind: LinkWorkflow, Ref: "wf_concurrent_same"}); len(rows) != 1 {
		t.Errorf("rows for concurrent same-item ref = %d, want 1", len(rows))
	}
	if got := len(atChanges(t, e)); got != baseline+1 {
		t.Errorf("changes after concurrent same-item links = %d, want %d", got, baseline+1)
	}

	startDifferent := make(chan struct{})
	type diffResult struct {
		as  string
		res toolResult
	}
	diffResults := make(chan diffResult, 2)
	for _, worker := range []struct {
		as   string
		item ItemID
	}{
		{"engineer-1", unit},
		{"engineer-2", other},
	} {
		worker := worker
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startDifferent
			diffResults <- diffResult{as: worker.as, res: e.f.call(t, worker.as, "ledger.link_agent", map[string]any{
				"item": fmt.Sprint(worker.item), "kind": LinkWorkflow, "ref": "wf_concurrent_diff",
			})}
		}()
	}
	close(startDifferent)
	wg.Wait()
	close(diffResults)
	okCount, conflictCount := 0, 0
	var winner ItemID
	var conflictBody json.RawMessage
	for entry := range diffResults {
		switch entry.res.Status {
		case http.StatusOK:
			okCount++
			var out atOutput
			if err := json.Unmarshal(entry.res.Body, &out); err != nil {
				t.Fatalf("decoding concurrent different-item success %s: %v", entry.res.Body, err)
			}
			winner = ItemID(out.Link.Item.ID)
		case http.StatusBadRequest:
			conflictCount++
			conflictBody = entry.res.Body
			if entry.res.Code != apperr.InvalidArgument {
				t.Errorf("concurrent different-item conflict code = %q, want invalid-argument", entry.res.Code)
			}
		default:
			t.Errorf("concurrent different-item status = %d, code = %q, body = %s",
				entry.res.Status, entry.res.Code, entry.res.Body)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Errorf("concurrent different-item outcomes = %d ok, %d conflict; want one each", okCount, conflictCount)
	}
	if winner == 0 {
		t.Errorf("concurrent different-item success returned no winning item; conflict = %s", conflictBody)
	} else {
		var problem struct {
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(conflictBody, &problem); err != nil {
			t.Errorf("decoding conflict problem %s: %v", conflictBody, err)
		}
		if !strings.Contains(problem.Detail, fmt.Sprint(winner)) {
			t.Errorf("conflict detail %q does not name winning item %d", problem.Detail, winner)
		}
	}
	if rows := agentLinksQuery(t, e.f, LinkFilter{Kind: LinkWorkflow, Ref: "wf_concurrent_diff"}); len(rows) != 1 {
		t.Errorf("rows for concurrent different-item ref = %d, want 1", len(rows))
	}
	if got := len(atChanges(t, e)); got != baseline+2 {
		t.Errorf("changes after concurrent different-item links = %d, want %d", got, baseline+2)
	}
}

// TestAgentToolsFailEachWrite checks link and unlink each commit atomically under every injected write failure.
func TestAgentToolsFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	baseline := len(atChanges(t, e))

	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.f.call(t, "engineer-1", "ledger.link_agent", map[string]any{
			"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_fail_each",
		})
		if res.Status != http.StatusOK {
			return fmt.Errorf("ledger.link_agent status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		return nil
	})
	if rows := agentLinksQuery(t, e.f, LinkFilter{Ref: "wf_fail_each"}); len(rows) != 1 {
		t.Fatalf("link rows after FailEachWrite = %d, want 1: %+v", len(rows), rows)
	}
	linkID := agentLinksQuery(t, e.f, LinkFilter{Ref: "wf_fail_each"})[0].ID
	changes := atChanges(t, e)
	if len(changes) != baseline+1 || changes[baseline].Kind != ChangeAgentLinked {
		t.Fatalf("changes after link FailEachWrite = %+v, want one agent-linked", changes[baseline:])
	}

	unlinkBaseline := len(changes)
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.f.call(t, "architect", "ledger.unlink_agent", map[string]any{
			"link": linkID, "reason": "failed each write",
		})
		if res.Status != http.StatusOK {
			return fmt.Errorf("ledger.unlink_agent status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		return nil
	})
	rows := agentLinksQuery(t, e.f, LinkFilter{Ref: "wf_fail_each"})
	if len(rows) != 1 || rows[0].ID != linkID || rows[0].RemovedAt.IsZero() ||
		rows[0].RemovedBy != e.sid("architect") || rows[0].RemoveReason != "failed each write" {
		t.Fatalf("link row after unlink FailEachWrite = %+v", rows)
	}
	changes = atChanges(t, e)
	if len(changes) != unlinkBaseline+1 || changes[unlinkBaseline].Kind != ChangeAgentUnlinked {
		t.Fatalf("changes after unlink FailEachWrite = %+v, want one agent-unlinked", changes[unlinkBaseline:])
	}
}
