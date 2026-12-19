package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func asDecodeLinks(t *testing.T, raw json.RawMessage) []atLink {
	t.Helper()
	var links []atLink
	if err := json.Unmarshal(raw, &links); err != nil {
		t.Fatalf("decoding agents %s: %v", raw, err)
	}
	return links
}

func asRawAgentByID(t *testing.T, raw json.RawMessage, id int64) map[string]json.RawMessage {
	t.Helper()
	for _, entry := range showArray(t, raw) {
		obj := showObject(t, entry)
		var got int64
		if err := json.Unmarshal(obj["id"], &got); err != nil {
			t.Fatalf("decoding agent id from %s: %v", entry, err)
		}
		if got == id {
			return obj
		}
	}
	t.Fatalf("agent %d not found in %s", id, raw)
	return nil
}

func asAgentIDs(links []atLink) []int64 {
	ids := make([]int64, len(links))
	for i, link := range links {
		ids[i] = link.ID
	}
	return ids
}

// TestShowItemAgents checks REQ-ledger-087: an item query lists all its links, including removed ones, and project queries omit agents.
func TestShowItemAgents(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	task := e.create("engineer-1", "", map[string]any{
		"kind": "task", "title": "Task 10", "issue": 10,
	})[0]
	unit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15, "parent": fmt.Sprint(task),
	})[0]
	work := e.create("engineer-1", "", map[string]any{
		"kind": "work-item", "title": "Work item 41", "parent": fmt.Sprint(unit),
	})[0]
	otherUnit := e.create("engineer-1", "", map[string]any{
		"kind": "unit", "title": "Other unit", "parent": fmt.Sprint(task),
	})[0]
	emptyUnit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Empty unit"})[0]

	e.f.clock.Advance(time.Minute)
	linkAt := e.f.clock.Now()
	workflowLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": LinkWorkflow, "ref": "wf_3a9c",
	})
	e.f.clock.Advance(time.Minute)
	subagentLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": LinkAgent, "ref": "a7f20e",
	})
	e.f.clock.Advance(time.Minute)
	removeAt := e.f.clock.Now()
	removed, _ := atUnlinkOK(t, e, "architect", map[string]any{
		"link": subagentLink.Link.ID, "reason": "registered on the wrong item",
	})
	e.f.clock.Advance(time.Minute)
	workLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(work), "kind": LinkAgent, "ref": "a_work_child",
	})
	e.f.clock.Advance(time.Minute)
	otherLink, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(otherUnit), "kind": LinkWorkflow, "ref": "wf_other_unit",
	})

	wtRenameSession(t, e, "engineer-1", "engineer-renamed")
	wtRenameSession(t, e, "architect", "architect-renamed")

	unitRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(unit)})
	showAssertKeys(t, "unit item response", unitRaw,
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
	unitMap := showObject(t, unitRaw)
	showAssertEmptyArray(t, "unit origin_traces", unitMap["origin_traces"])
	unitAgents := showArray(t, unitMap["agents"])
	if len(unitAgents) != 2 {
		t.Fatalf("unit agents = %d, want 2: %s", len(unitAgents), unitMap["agents"])
	}
	unitLinks := asDecodeLinks(t, unitMap["agents"])
	if got := asAgentIDs(unitLinks); !reflect.DeepEqual(got, []int64{workflowLink.Link.ID, subagentLink.Link.ID}) {
		t.Errorf("unit agent IDs = %v, want [%d %d] in ID order", got, workflowLink.Link.ID, subagentLink.Link.ID)
	}
	if len(unitLinks) != 2 {
		t.Fatalf("unit decoded links = %+v, want 2", unitLinks)
	}
	active := unitLinks[0]
	if active.ID != workflowLink.Link.ID || active.Item.ID != int64(unit) ||
		active.Item.Kind != KindUnit || active.Item.Title != "Unit 15" ||
		active.Item.Issue == nil || *active.Item.Issue != "example/app#15" ||
		active.Item.Status != EventCreated.Label() || active.Kind != LinkWorkflow ||
		active.Ref != "wf_3a9c" || active.By != "engineer-renamed" ||
		!active.At.Equal(linkAt) || active.RemovedAt != nil || active.RemovedBy != nil || active.RemoveReason != nil {
		t.Errorf("active unit agent = %+v, want workflow link by renamed session", active)
	}
	removedLink := unitLinks[1]
	if removedLink.ID != subagentLink.Link.ID || removedLink.Item.ID != int64(unit) ||
		removedLink.Kind != LinkAgent || removedLink.Ref != "a7f20e" ||
		removedLink.By != "engineer-renamed" || !removedLink.At.Equal(subagentLink.Link.At) ||
		removedLink.RemovedAt == nil || !removedLink.RemovedAt.Equal(removeAt) ||
		removedLink.RemovedBy == nil || *removedLink.RemovedBy != "architect-renamed" ||
		removedLink.RemoveReason == nil || *removedLink.RemoveReason != "registered on the wrong item" {
		t.Errorf("removed unit agent = %+v, want removed subagent with rename and reason", removedLink)
	}
	junk := 0
	for _, entry := range unitAgents {
		for _, unwanted := range []int64{workLink.Link.ID, otherLink.Link.ID} {
			var got int64
			if err := json.Unmarshal(showObject(t, entry)["id"], &got); err == nil && got == unwanted {
				junk++
			}
		}
	}
	if junk != 0 {
		t.Errorf("unit agents contain links from other items: %s", unitMap["agents"])
	}
	activeRaw := asRawAgentByID(t, unitMap["agents"], workflowLink.Link.ID)
	atAssertLinkKeys(t, "unit active agent", mustMarshalJSON(t, activeRaw))
	showAssertNull(t, "unit active removed_at", activeRaw["removed_at"])
	showAssertNull(t, "unit active removed_by", activeRaw["removed_by"])
	showAssertNull(t, "unit active remove_reason", activeRaw["remove_reason"])
	removedRaw := asRawAgentByID(t, unitMap["agents"], subagentLink.Link.ID)
	atAssertLinkKeys(t, "unit removed agent", mustMarshalJSON(t, removedRaw))
	atAssertLocalTime(t, "unit removed_at", removedRaw["removed_at"], removeAt)
	if string(removedRaw["removed_by"]) != `"architect-renamed"` ||
		string(removedRaw["remove_reason"]) != `"registered on the wrong item"` {
		t.Errorf("removed agent fields = %s", mustMarshalJSON(t, removedRaw))
	}
	if removed.Link.ID != subagentLink.Link.ID {
		t.Errorf("unlink result link ID = %d, want %d", removed.Link.ID, subagentLink.Link.ID)
	}

	workRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(work)})
	showAssertKeys(t, "work item response", workRaw,
		"item", "parent", "start_met", "dependencies", "dependents", "events", "decisions",
		"pendings", "metrics", "waits", "agents")
	workMap := showObject(t, workRaw)
	workLinks := asDecodeLinks(t, workMap["agents"])
	if len(workLinks) != 1 || workLinks[0].ID != workLink.Link.ID ||
		workLinks[0].Item.ID != int64(work) || workLinks[0].Ref != "a_work_child" {
		t.Errorf("work item agents = %+v, want only its own link %d", workLinks, workLink.Link.ID)
	}

	taskRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(task)})
	showAssertKeys(t, "task response", taskRaw,
		"item", "children", "summary", "dependencies", "dependents", "events", "decisions",
		"pendings", "metrics", "waits", "agents")
	taskMap := showObject(t, taskRaw)
	showAssertEmptyArray(t, "task.agents", taskMap["agents"])

	emptyRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(emptyUnit)})
	emptyMap := showObject(t, emptyRaw)
	showAssertEmptyArray(t, "empty item agents", emptyMap["agents"])

	otherRaw := e.rawOK("engineer-2", map[string]string{"item": fmt.Sprint(otherUnit)})
	otherMap := showObject(t, otherRaw)
	otherLinks := asDecodeLinks(t, otherMap["agents"])
	if len(otherLinks) != 1 || otherLinks[0].ID != otherLink.Link.ID ||
		otherLinks[0].Item.ID != int64(otherUnit) {
		t.Errorf("other unit agents = %+v, want only %d", otherLinks, otherLink.Link.ID)
	}

	projectRaw := e.rawOK("engineer-2", map[string]string{})
	projectMap := showObject(t, projectRaw)
	showAssertKeys(t, "project response", projectRaw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	if _, ok := projectMap["agents"]; ok {
		t.Errorf("project response has agents: %s", projectRaw)
	}

	forms := []map[string]string{
		{"item": fmt.Sprint(unit)},
		{"item": "#15"},
		{"item": "example/app#15"},
	}
	var firstAgents string
	for i, args := range forms {
		raw := e.rawOK("engineer-2", args)
		m := showObject(t, raw)
		agentsRaw, ok := m["agents"]
		if !ok {
			t.Fatalf("item reference form %v lacks agents: %s", args, raw)
		}
		if i == 0 {
			firstAgents = string(agentsRaw)
			continue
		}
		if string(agentsRaw) != firstAgents {
			t.Errorf("item reference form %v agents = %s, want %s", args, agentsRaw, firstAgents)
		}
	}
}

// TestShowItemAgentsEndedAndOpenAPI checks ended items still expose agents and the show fragment includes ledgerAgent.
func TestShowItemAgentsEndedAndOpenAPI(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	ended := wtUnit(t, e, "engineer-1", "Ended unit")
	wtAddEvents(t, e, "engineer-1", ended, EventLanded)
	linkAt := e.f.clock.Now()
	link, _ := atLinkOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(ended), "kind": LinkAgent, "ref": "a_after_end",
	})
	raw := e.rawOK("engineer-1", map[string]string{"item": fmt.Sprint(ended)})
	m := showObject(t, raw)
	links := asDecodeLinks(t, m["agents"])
	if len(links) != 1 || links[0].ID != link.Link.ID || links[0].Item.Status != EventLanded.Label() ||
		links[0].By != "engineer-1" || !links[0].At.Equal(linkAt) {
		t.Errorf("ended item agents = %+v, want link %d with status Landed", links, link.Link.ID)
	}

	schemas, _ := atDecodeFragment(t, "ledger.show", ledgerShowDocument)
	agentSchema, ok := schemas["ledgerAgent"]
	if !ok {
		t.Fatal("ledger_show.json lacks ledgerAgent schema")
	}
	linkSchemas, _ := atDecodeFragment(t, "ledger.link_agent", ledgerLinkAgentDocument)
	if string(linkSchemas["ledgerAgent"]) != string(agentSchema) {
		t.Error("ledgerAgent schema differs between ledger.show and ledger.link_agent fragments")
	}
	showSchema, ok := schemas["ledgerShowOutput"]
	if !ok {
		t.Fatal("ledger_show.json lacks ledgerShowOutput schema")
	}
	output := atDecodeSchema(t, "ledgerShowOutput", showSchema)
	atAssertProperties(t, "ledgerShowOutput", output.Properties,
		"project", "items", "pendings", "decisions", "waits", "other_projects",
		"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
		"dependents", "events", "metrics", "agents", "introduced_by", "origin_traces")
	agentsRaw, ok := output.Properties["agents"]
	if !ok {
		t.Fatal("ledgerShowOutput lacks agents")
	}
	if !strings.Contains(string(agentsRaw), `"$ref": "#/components/schemas/ledgerAgent"`) {
		t.Errorf("ledgerShowOutput.agents schema = %s, want ledgerAgent ref", agentsRaw)
	}
	if atAllowsNull(t, "ledgerShowOutput.agents", agentsRaw) {
		t.Errorf("ledgerShowOutput.agents schema = %s, want non-null array", agentsRaw)
	}
}
