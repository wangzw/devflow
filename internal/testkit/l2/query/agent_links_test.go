package query

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit"
)

// TestShowItemAgentLinks checks REQ-ledger-087 through real agent links: an item
// query returns its active and removed links with removal fields, while other
// items and project queries do not expose them.
func TestShowItemAgentLinks(t *testing.T) {
	h := startQueryHarness(t, appProject)
	architect := h.Session(appProject, "architect-087")
	engineer := h.Session(appProject, "engineer-087")

	created := createItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Agent link task", "issue": 87},
		{"kind": "unit", "title": "Unit with agent links", "issue": 15, "parent": "#87"},
		{"kind": "work-item", "title": "Child work item", "parent": "#15"},
		{"kind": "work-item", "title": "Linked child work item", "parent": "#15"},
		{"kind": "unit", "title": "Other unit with link", "issue": 16, "parent": "#87"},
	})
	task := created.Items[0].ID
	unit := created.Items[1].ID
	child := created.Items[2].ID
	linkedChild := created.Items[3].ID
	otherUnit := created.Items[4].ID

	tWorkflow := advanceShowClock(t, h)
	workflow := callAgentWrite(t, engineer, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "workflow", "ref": "wf_3a9c",
	})
	if workflow.Duplicate || workflow.Link.ID == 0 {
		t.Fatalf("workflow link = %+v, want new link", workflow)
	}

	tSubagent := advanceShowClock(t, h)
	subagent := callAgentWrite(t, engineer, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "agent", "ref": "a7f20e",
	})
	if subagent.Duplicate || subagent.Link.ID == 0 || subagent.Link.ID == workflow.Link.ID {
		t.Fatalf("subagent link = %+v, want second link", subagent)
	}

	advanceShowClock(t, h)
	childLink := callAgentWrite(t, engineer, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(linkedChild, 10), "kind": "agent", "ref": "a_child",
	})
	if childLink.Duplicate || childLink.Link.ID == 0 {
		t.Fatalf("child link = %+v, want new link", childLink)
	}

	advanceShowClock(t, h)
	otherLink := callAgentWrite(t, engineer, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(otherUnit, 10), "kind": "workflow", "ref": "wf_other",
	})
	if otherLink.Duplicate || otherLink.Link.ID == 0 {
		t.Fatalf("other unit link = %+v, want new link", otherLink)
	}

	tRemove := advanceShowClock(t, h)
	removed := callAgentWrite(t, architect, "ledger.unlink_agent", map[string]any{
		"link": subagent.Link.ID, "reason": "registered on the wrong item",
	})
	if removed.Duplicate || removed.Link.ID != subagent.Link.ID {
		t.Fatalf("removed link = %+v, want removed link %d", removed, subagent.Link.ID)
	}

	unitShow, unitRaw := showItem(t, engineer, strconv.FormatInt(unit, 10))
	unitRoot := rawObject(t, unitRaw)
	agentsRaw, ok := unitRoot["agents"]
	if !ok {
		t.Fatalf("ledger.show unit response lacks agents: %s", unitRaw)
	}
	if len(unitShow.Agents) != 2 {
		t.Fatalf("ledger.show unit agents = %+v, want 2", unitShow.Agents)
	}
	if unitShow.Agents[0].ID != workflow.Link.ID || unitShow.Agents[1].ID != subagent.Link.ID {
		t.Fatalf("ledger.show unit agent IDs = %d, %d, want %d, %d",
			unitShow.Agents[0].ID, unitShow.Agents[1].ID, workflow.Link.ID, subagent.Link.ID)
	}

	active := unitShow.Agents[0]
	if active.Kind != "workflow" || active.Ref != "wf_3a9c" || active.By != "engineer-087" ||
		!active.At.Equal(tWorkflow) || active.RemovedAt != nil || active.RemovedBy != nil || active.RemoveReason != nil {
		t.Errorf("active agent = %+v, want workflow wf_3a9c by engineer-087 at %v", active, tWorkflow)
	}
	if active.Item.ID != unit || active.Item.Kind != "unit" || active.Item.Title != "Unit with agent links" ||
		active.Item.Status != "Created" {
		t.Errorf("active agent item = %+v, want unit %d", active.Item, unit)
	}
	requireStringPtr(t, "active agent item issue", active.Item.Issue, "example/app#15")

	removedLink := unitShow.Agents[1]
	if removedLink.Kind != "agent" || removedLink.Ref != "a7f20e" || removedLink.By != "engineer-087" ||
		!removedLink.At.Equal(tSubagent) || removedLink.RemovedAt == nil ||
		!removedLink.RemovedAt.Equal(tRemove) || removedLink.RemovedBy == nil ||
		*removedLink.RemovedBy != "architect-087" || removedLink.RemoveReason == nil ||
		*removedLink.RemoveReason != "registered on the wrong item" {
		t.Errorf("removed agent = %+v, want subagent a7f20e removed by architect-087 at %v", removedLink, tRemove)
	}
	if removedLink.Item.ID != unit || removedLink.Item.Kind != "unit" || removedLink.Item.Title != "Unit with agent links" {
		t.Errorf("removed agent item = %+v, want unit %d", removedLink.Item, unit)
	}

	rawAgents := rawArray(t, agentsRaw)
	activeObj := assertAgentKeys(t, "unit active agent", rawAgents[0])
	assertKeys(t, "unit active agent.item", activeObj["item"], "id", "kind", "title", "issue", "status")
	for _, key := range []string{"removed_at", "removed_by", "remove_reason"} {
		assertNull(t, "unit active agent."+key, activeObj[key])
	}
	removedObj := assertAgentKeys(t, "unit removed agent", rawAgents[1])
	assertKeys(t, "unit removed agent.item", removedObj["item"], "id", "kind", "title", "issue", "status")
	if got := strings.TrimSpace(string(removedObj["removed_at"])); got == "null" {
		t.Error("unit removed agent.removed_at = null, want time")
	}
	if got := strings.TrimSpace(string(removedObj["removed_by"])); got != `"architect-087"` {
		t.Errorf("unit removed agent.removed_by = %s, want \"architect-087\"", got)
	}
	if got := strings.TrimSpace(string(removedObj["remove_reason"])); got != `"registered on the wrong item"` {
		t.Errorf("unit removed agent.remove_reason = %s, want reason", got)
	}

	childShow, childRaw := showItem(t, engineer, strconv.FormatInt(child, 10))
	if len(childShow.Agents) != 0 {
		t.Fatalf("child agents = %+v, want none from parent unit", childShow.Agents)
	}
	assertEmptyArray(t, "child agents", rawObject(t, childRaw)["agents"])

	linkedChildShow, _ := showItem(t, engineer, strconv.FormatInt(linkedChild, 10))
	if len(linkedChildShow.Agents) != 1 || linkedChildShow.Agents[0].ID != childLink.Link.ID ||
		linkedChildShow.Agents[0].Ref != "a_child" || linkedChildShow.Agents[0].Item.ID != linkedChild {
		t.Fatalf("linked child agents = %+v, want only its own link %d", linkedChildShow.Agents, childLink.Link.ID)
	}

	taskShow, taskRaw := showItem(t, engineer, strconv.FormatInt(task, 10))
	if len(taskShow.Agents) != 0 {
		t.Fatalf("task agents = %+v, want none from children", taskShow.Agents)
	}
	assertEmptyArray(t, "task agents", rawObject(t, taskRaw)["agents"])

	otherShow, _ := showItem(t, engineer, strconv.FormatInt(otherUnit, 10))
	if len(otherShow.Agents) != 1 || otherShow.Agents[0].ID != otherLink.Link.ID ||
		otherShow.Agents[0].Item.ID != otherUnit {
		t.Fatalf("other unit agents = %+v, want only its own link %d", otherShow.Agents, otherLink.Link.ID)
	}

	projectShow, projectRaw := showProject(t, engineer)
	projectRoot := assertKeys(t, "ledger.show project response", projectRaw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	if _, ok := projectRoot["agents"]; ok {
		t.Errorf("ledger.show project response contains agents: %s", projectRaw)
	}
	for _, rawItem := range rawArray(t, projectRoot["items"]) {
		assertKeysInObject(t, "ledger.show project items[]", rawObject(t, rawItem),
			"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
	}
	if len(projectShow.Items) == 0 {
		t.Fatal("ledger.show project response has no items")
	}
}

func callAgentWrite(t *testing.T, s *testkit.FakeSession, tool string, args map[string]any) agentWriteResponse {
	t.Helper()
	r := callOK(t, s, tool, args)
	var out agentWriteResponse
	decodeResult(t, r, &out)
	return out
}

func assertAgentKeys(t *testing.T, label string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	return assertKeys(t, label, raw,
		"id", "item", "kind", "ref", "at", "by", "removed_at", "removed_by", "remove_reason")
}
