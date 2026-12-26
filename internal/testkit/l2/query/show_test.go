package query

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

// TestShowProjectOverview checks REQ-ledger-035 through ledger.show without an item.
func TestShowProjectOverview(t *testing.T) {
	h := startQueryHarness(t, appProject, webProject, oldProject)
	architect := h.Session(appProject, "architect-035")
	engineer := h.Session(appProject, "engineer-035")
	webArchitect := h.Session(webProject, "web-architect-035")

	unit101 := createItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Open unit 101", "issue": 101},
	}).Items[0].ID
	engineerItems := createItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "Open unit 102", "issue": 102},
		{"kind": "unit", "title": "Ended unit 103", "issue": 103},
	})
	unit102 := engineerItems.Items[0].ID
	unit103 := engineerItems.Items[1].ID

	webItems := createItemsInProject(t, engineer, webProject, []map[string]any{
		{"kind": "unit", "title": "Open web unit 202", "issue": 202},
		{"kind": "unit", "title": "Ended web unit 203", "issue": 203},
	})
	webUnit202 := webItems.Items[0].ID
	webUnit203 := webItems.Items[1].ID
	webUnit201 := createItems(t, webArchitect, []map[string]any{
		{"kind": "unit", "title": "Open web unit 201", "issue": 201},
	}).Items[0].ID

	oldUnit := createItemsInProject(t, engineer, oldProject, []map[string]any{
		{"kind": "unit", "title": "Ended old unit 301", "issue": 301},
	}).Items[0].ID

	recordEvents(t, architect, "dispatched", []int64{unit101}, map[string]any{"assignee": "engineer-035"})
	recordEvents(t, webArchitect, "dispatched", []int64{webUnit201}, map[string]any{"assignee": "engineer-035"})
	recordEvents(t, engineer, "withdrawn", []int64{unit103, webUnit203, oldUnit}, map[string]any{"note": "Dropped no longer needed"})

	results := callOKConcurrent(t,
		toolCall{engineer, "ledger.show", nil},
		toolCall{architect, "ledger.show", nil},
	)
	var show showProjectResponse
	decodeResult(t, results[0], &show)
	requireLocalTimestamps(t, "ledger.show project", show)
	raw := results[0].Body
	root := assertKeys(t, "ledger.show project response", raw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	if show.Project != appProject {
		t.Fatalf("ledger.show project = %q, want %q", show.Project, appProject)
	}
	if len(show.Items) != 2 {
		t.Fatalf("ledger.show items = %+v, want 2 unfinished items", show.Items)
	}
	wantItemIDs := map[int64]bool{unit101: true, unit102: true}
	for _, item := range show.Items {
		if !wantItemIDs[item.ID] {
			t.Fatalf("ledger.show items = %+v, want only items %d and %d", show.Items, unit101, unit102)
		}
		delete(wantItemIDs, item.ID)
	}
	if len(wantItemIDs) != 0 {
		t.Fatalf("ledger.show items = %+v, missing items %v", show.Items, wantItemIDs)
	}
	if hasItemID(show.Items, unit103) || hasItemID(show.Items, webUnit201) || hasItemID(show.Items, webUnit202) || hasItemID(show.Items, oldUnit) {
		t.Fatalf("ledger.show items = %+v, want neither ended nor other-project items", show.Items)
	}

	rawItems := rawArray(t, root["items"])
	rawByID := make(map[int64]map[string]json.RawMessage, len(rawItems))
	for _, rawItem := range rawItems {
		obj := rawObject(t, rawItem)
		assertKeysInObject(t, "ledger.show items[]", obj,
			"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
		id, err := strconv.ParseInt(string(obj["id"]), 10, 64)
		if err != nil {
			t.Fatalf("ledger.show item id %s: %v", obj["id"], err)
		}
		if _, duplicate := rawByID[id]; duplicate {
			t.Fatalf("ledger.show item %d appears twice", id)
		}
		rawByID[id] = obj
	}
	obj102, ok := rawByID[unit102]
	if !ok {
		t.Fatalf("ledger.show raw items missing item %d", unit102)
	}
	for _, key := range []string{"parent", "assignee", "branch", "blocked"} {
		assertNull(t, "ledger.show items[unit102]."+key, obj102[key])
	}
	item101 := findListItem(t, show.Items, unit101)
	if item101.Kind != "unit" || item101.Title != "Open unit 101" || item101.Status != "Dispatched" {
		t.Fatalf("item 101 = %+v, want dispatched unit Open unit 101", item101)
	}
	requireStringPtr(t, "item 101 issue", item101.Issue, "example/app#101")
	requireStringPtr(t, "item 101 owner", item101.Owner, "architect-035")
	requireStringPtr(t, "item 101 assignee", item101.Assignee, "engineer-035")
	requireSameLocalTime(t, "item 101 status_at", item101.StatusAt, h.Clock().Now())
	if item101.Parent != nil || item101.Branch != nil || item101.Blocked != nil {
		t.Fatalf("item 101 = %+v, want null parent, branch and blocked", item101)
	}
	item102 := findListItem(t, show.Items, unit102)
	if item102.Kind != "unit" || item102.Title != "Open unit 102" || item102.Status != "Created" {
		t.Fatalf("item 102 = %+v, want created unit Open unit 102", item102)
	}
	requireStringPtr(t, "item 102 issue", item102.Issue, "example/app#102")
	requireStringPtr(t, "item 102 owner", item102.Owner, "engineer-035")
	if item102.Assignee != nil || item102.Parent != nil || item102.Branch != nil || item102.Blocked != nil {
		t.Fatalf("item 102 = %+v, want null assignee, parent, branch and blocked", item102)
	}
	requireSameLocalTime(t, "item 102 status_at", item102.StatusAt, h.Clock().Now())

	assertEmptyArray(t, "ledger.show pendings", root["pendings"])
	assertEmptyArray(t, "ledger.show decisions", root["decisions"])
	assertEmptyArray(t, "ledger.show waits", root["waits"])
	if len(show.Pendings) != 0 || len(show.Decisions) != 0 {
		t.Fatalf("ledger.show pendings=%+v decisions=%+v, want empty", show.Pendings, show.Decisions)
	}
	if len(show.OtherProjects) != 2 {
		t.Fatalf("ledger.show other_projects = %+v, want old and web projects", show.OtherProjects)
	}
	gotOther := make(map[string]int, len(show.OtherProjects))
	for _, other := range show.OtherProjects {
		if _, duplicate := gotOther[other.Project]; duplicate {
			t.Fatalf("ledger.show other_projects repeats project %q: %+v", other.Project, show.OtherProjects)
		}
		gotOther[other.Project] = other.Open
	}
	wantOther := map[string]int{oldProject: 0, webProject: 2}
	if len(gotOther) != len(wantOther) {
		t.Fatalf("ledger.show other_projects = %+v, want %v", show.OtherProjects, wantOther)
	}
	for project, open := range wantOther {
		got, ok := gotOther[project]
		if !ok || got != open {
			t.Fatalf("ledger.show other_projects = %+v, want %v", show.OtherProjects, wantOther)
		}
	}
	for _, rawOther := range rawArray(t, root["other_projects"]) {
		assertKeysInObject(t, "other_projects[]", rawObject(t, rawOther), "project", "open")
	}

	var architectShow showProjectResponse
	decodeResult(t, results[1], &architectShow)
	requireLocalTimestamps(t, "architect ledger.show", architectShow)
	architectRoot := rawObject(t, results[1].Body)
	assertEmptyArray(t, "architect other_projects", architectRoot["other_projects"])
	if len(architectShow.OtherProjects) != 0 {
		t.Fatalf("architect other_projects = %+v, want empty", architectShow.OtherProjects)
	}
}

// TestShowProjectWaits checks REQ-ledger-079 and REQ-ledger-080 through real
// wait records: an item query returns all its waits including a service-ended
// one, while a project query returns only open waits including itemless ones.
func TestShowProjectWaits(t *testing.T) {
	h := startQueryHarness(t, appProject)
	architect := h.Session(appProject, "architect-079")
	engineer := h.Session(appProject, "engineer-079")
	unit := createItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Load and answer unit", "issue": 15},
	}).Items[0].ID
	recordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-079"})

	tLoadStart := advanceShowClock(t, h)
	loadStarted := callWaitWrite(t, engineer, "ledger.start_wait", map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "load", "reason": "Waiting for local load",
	})
	if loadStarted.Duplicate || loadStarted.Wait.ID == 0 || loadStarted.Wait.Kind != "load" {
		t.Fatalf("started load wait = %+v, want new load wait", loadStarted)
	}
	assertSampledHostLoad(t, "started load wait", loadStarted.Wait.HostLoad1, loadStarted.Wait.HostCPUs, loadStarted.Wait.HostMemRatio)
	tLoadEnd := advanceShowClock(t, h)
	recordEvents(t, engineer, "started", []int64{unit}, map[string]any{"branch": "work/waits-079"})

	tAnswerStart := advanceShowClock(t, h)
	answerStarted := callWaitWrite(t, engineer, "ledger.start_wait", map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "answer",
		"waited_session": "architect-079", "reason": "Waiting for delivery decision",
	})
	if answerStarted.Duplicate || answerStarted.Wait.ID == 0 || answerStarted.Wait.Kind != "answer" {
		t.Fatalf("started item answer wait = %+v, want new answer wait", answerStarted)
	}
	tItemlessStart := advanceShowClock(t, h)
	itemlessStarted := callWaitWrite(t, engineer, "ledger.start_wait", map[string]any{
		"kind": "answer", "waited_session": "architect-079", "reason": "Waiting for project answer",
	})
	if itemlessStarted.Duplicate || itemlessStarted.Wait.ID == 0 || itemlessStarted.Wait.Item != nil {
		t.Fatalf("started itemless wait = %+v, want new itemless answer wait", itemlessStarted)
	}

	projectShow, projectRaw := showProject(t, architect)
	root := assertKeys(t, "ledger.show project response", projectRaw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	if len(projectShow.Waits) != 2 {
		t.Fatalf("ledger.show project waits = %+v, want 2 open waits", projectShow.Waits)
	}
	if projectShow.Waits[0].ID != answerStarted.Wait.ID || projectShow.Waits[1].ID != itemlessStarted.Wait.ID {
		t.Fatalf("ledger.show project waits = %+v, want open waits %d and %d",
			projectShow.Waits, answerStarted.Wait.ID, itemlessStarted.Wait.ID)
	}
	projectWaitsRaw := rawArray(t, root["waits"])
	assertWaitKeys(t, "ledgerWait item answer", projectWaitsRaw[0])
	assertWaitKeys(t, "ledgerWait itemless answer", projectWaitsRaw[1])

	itemAnswer := projectShow.Waits[0]
	if itemAnswer.Item == nil || itemAnswer.Item.ID != unit || itemAnswer.Item.Kind != "unit" ||
		itemAnswer.Item.Title != "Load and answer unit" || itemAnswer.Item.Status != "In progress" {
		t.Fatalf("item answer wait item = %+v, want unit %d", itemAnswer.Item, unit)
	}
	requireStringPtr(t, "item answer item issue", itemAnswer.Item.Issue, "example/app#15")
	if itemAnswer.Kind != "answer" || itemAnswer.Reason != "Waiting for delivery decision" ||
		itemAnswer.StartedBy != "engineer-079" || itemAnswer.WaitedItem != nil ||
		itemAnswer.StartOccurredAt != nil || itemAnswer.EndedAt != nil || itemAnswer.EndedBy != nil ||
		itemAnswer.EndedHow != nil || itemAnswer.EndOccurredAt != nil {
		t.Errorf("item answer wait = %+v, want open answer by engineer-079 with no end fields", itemAnswer)
	}
	requireStringPtr(t, "item answer waited_session", itemAnswer.WaitedSession, "architect-079")
	requireSameLocalTime(t, "item answer started_at", itemAnswer.StartedAt, tAnswerStart)
	itemAnswerObj := rawObject(t, projectWaitsRaw[0])
	assertKeys(t, "ledgerWait item answer item", itemAnswerObj["item"], "id", "kind", "title", "issue", "status")
	for _, key := range []string{
		"waited_item", "start_occurred_at", "ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio",
	} {
		assertNull(t, "item answer wait."+key, itemAnswerObj[key])
	}

	itemless := projectShow.Waits[1]
	if itemless.Item != nil || itemless.Kind != "answer" || itemless.Reason != "Waiting for project answer" ||
		itemless.StartedBy != "engineer-079" || itemless.WaitedItem != nil ||
		itemless.StartOccurredAt != nil || itemless.EndedAt != nil || itemless.EndedBy != nil ||
		itemless.EndedHow != nil || itemless.EndOccurredAt != nil {
		t.Errorf("itemless wait = %+v, want open itemless answer by engineer-079", itemless)
	}
	requireStringPtr(t, "itemless waited_session", itemless.WaitedSession, "architect-079")
	requireSameLocalTime(t, "itemless answer started_at", itemless.StartedAt, tItemlessStart)
	itemlessObj := rawObject(t, projectWaitsRaw[1])
	for _, key := range []string{
		"item", "waited_item", "start_occurred_at", "ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio",
	} {
		assertNull(t, "itemless wait."+key, itemlessObj[key])
	}
	for _, wait := range projectShow.Waits {
		if wait.ID == loadStarted.Wait.ID {
			t.Fatalf("project waits include service-ended load wait %d: %+v", loadStarted.Wait.ID, projectShow.Waits)
		}
	}

	tItemlessEnd := advanceShowClock(t, h)
	itemlessEnded := callWaitWrite(t, architect, "ledger.end_wait", map[string]any{"wait": itemlessStarted.Wait.ID})
	if itemlessEnded.Duplicate || itemlessEnded.Wait.EndedAt == nil ||
		!itemlessEnded.Wait.EndedAt.Equal(tItemlessEnd) ||
		itemlessEnded.Wait.EndedBy == nil || *itemlessEnded.Wait.EndedBy != "architect-079" ||
		itemlessEnded.Wait.EndedHow == nil || *itemlessEnded.Wait.EndedHow != "other" {
		t.Errorf("ended itemless wait = %+v, want other by architect-079 at %v", itemlessEnded.Wait, tItemlessEnd)
	}
	afterShow, afterRaw := showProject(t, architect)
	if len(afterShow.Waits) != 1 || afterShow.Waits[0].ID != answerStarted.Wait.ID {
		t.Fatalf("ledger.show project waits after ending itemless = %+v, want only open wait %d",
			afterShow.Waits, answerStarted.Wait.ID)
	}
	afterRoot := rawObject(t, afterRaw)
	if got := len(rawArray(t, afterRoot["waits"])); got != 1 {
		t.Fatalf("ledger.show project raw waits after ending itemless = %d, want 1", got)
	}

	itemShow, itemRaw := showItem(t, architect, strconv.FormatInt(unit, 10))
	if len(itemShow.Waits) != 2 {
		t.Fatalf("ledger.show item waits = %+v, want load and answer waits", itemShow.Waits)
	}
	if itemShow.Waits[0].ID != loadStarted.Wait.ID || itemShow.Waits[1].ID != answerStarted.Wait.ID {
		t.Fatalf("ledger.show item waits = %+v, want waits %d and %d by ID",
			itemShow.Waits, loadStarted.Wait.ID, answerStarted.Wait.ID)
	}
	itemWaitsRaw := rawArray(t, rawObject(t, itemRaw)["waits"])
	assertWaitKeys(t, "ledgerWait item load", itemWaitsRaw[0])
	assertWaitKeys(t, "ledgerWait item open answer", itemWaitsRaw[1])

	loadWait := itemShow.Waits[0]
	if loadWait.Item == nil || loadWait.Item.ID != unit || loadWait.Kind != "load" ||
		loadWait.Reason != "Waiting for local load" || loadWait.StartedBy != "engineer-079" ||
		loadWait.WaitedSession != nil || loadWait.WaitedItem != nil || loadWait.StartOccurredAt != nil ||
		loadWait.EndOccurredAt != nil || loadWait.EndedBy != nil ||
		loadWait.EndedHow == nil || *loadWait.EndedHow != "service" || loadWait.EndedAt == nil ||
		!loadWait.EndedAt.Equal(tLoadEnd) {
		t.Errorf("item load wait = %+v, want service-ended at %v", loadWait, tLoadEnd)
	}
	requireSameLocalTime(t, "item load started_at", loadWait.StartedAt, tLoadStart)
	assertSampledHostLoad(t, "item load wait", loadWait.HostLoad1, loadWait.HostCPUs, loadWait.HostMemRatio)
	loadObj := rawObject(t, itemWaitsRaw[0])
	assertNull(t, "service-ended load wait ended_by", loadObj["ended_by"])
	if got := strings.TrimSpace(string(loadObj["ended_how"])); got != `"service"` {
		t.Errorf("service-ended load wait ended_how = %s, want \"service\"", got)
	}

	openAnswer := itemShow.Waits[1]
	if openAnswer.Item == nil || openAnswer.Item.ID != unit || openAnswer.Kind != "answer" ||
		openAnswer.Reason != "Waiting for delivery decision" || openAnswer.StartedBy != "engineer-079" ||
		openAnswer.WaitedItem != nil || openAnswer.StartOccurredAt != nil || openAnswer.EndedAt != nil ||
		openAnswer.EndedBy != nil || openAnswer.EndedHow != nil || openAnswer.EndOccurredAt != nil {
		t.Errorf("item open answer wait = %+v, want open answer", openAnswer)
	}
	requireStringPtr(t, "item open answer waited_session", openAnswer.WaitedSession, "architect-079")
	requireSameLocalTime(t, "item open answer started_at", openAnswer.StartedAt, tAnswerStart)
	answerObj := rawObject(t, itemWaitsRaw[1])
	for _, key := range []string{"host_load1", "host_cpus", "host_mem_available_ratio"} {
		assertNull(t, "item open answer wait."+key, answerObj[key])
	}
}

func assertWaitKeys(t *testing.T, label string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	return assertKeys(t, label, raw,
		"id", "item", "kind", "waited_session", "waited_item", "reason",
		"started_at", "started_by", "start_occurred_at",
		"ended_at", "ended_by", "ended_how", "end_occurred_at",
		"host_load1", "host_cpus", "host_mem_available_ratio")
}

func assertSampledHostLoad(t *testing.T, label string, load1 *float64, cpus *int, ratio *float64) {
	t.Helper()
	if load1 == nil || cpus == nil || ratio == nil {
		t.Fatalf("%s host load = load1 %v, cpus %v, ratio %v, want all sampled", label, load1, cpus, ratio)
	}
	if *cpus <= 0 {
		t.Errorf("%s host_cpus = %d, want positive", label, *cpus)
	}
	if *ratio < 0 || *ratio > 1 {
		t.Errorf("%s host_mem_available_ratio = %v, want between 0 and 1", label, *ratio)
	}
}

func callWaitWrite(t *testing.T, s *testkit.FakeSession, tool string, args map[string]any) waitWriteResponse {
	t.Helper()
	r := callOK(t, s, tool, args)
	var out waitWriteResponse
	decodeResult(t, r, &out)
	return out
}

func hasItemID(items []listItemWire, id int64) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}

func advanceShowClock(t *testing.T, h *testkit.Harness) time.Time {
	t.Helper()
	h.Clock().Advance(time.Second)
	h.Settle()
	return h.Clock().Now()
}

func runShowProjectPendingsAndDecisions(t *testing.T, h *testkit.Harness) {
	architect := h.Session(decisionsProject, "architect-043")
	engineer := h.Session(decisionsProject, "engineer-043")
	now := h.Clock().Now()

	raise := callOK(t, architect, "ledger.raise", map[string]any{
		"kind":           "decision",
		"question":       "Which release channel?",
		"context":        "Users asked for a choice",
		"options":        []string{"stable", "beta"},
		"recommendation": "stable",
	})
	var raised idResponse
	decodeStrict(t, raise.Body, &raised)
	if raised.ID == 0 {
		t.Fatalf("ledger.raise ID = %d, want positive", raised.ID)
	}
	decide := callOK(t, architect, "ledger.decide", map[string]any{
		"question": "Which database layout?",
		"options":  []string{"single", "split"},
		"choice":   "single",
		"reason":   "Simpler operations",
		"undo":     "Merge the tables",
	})
	var decided idResponse
	decodeStrict(t, decide.Body, &decided)
	if decided.ID == 0 {
		t.Fatalf("ledger.decide ID = %d, want positive", decided.ID)
	}

	show, raw := showProject(t, engineer)
	root := assertKeys(t, "ledger.show project response", raw,
		"project", "items", "pendings", "decisions", "waits", "other_projects")
	assertEmptyArray(t, "ledger.show items", root["items"])
	assertEmptyArray(t, "ledger.show waits", root["waits"])
	assertEmptyArray(t, "ledger.show other_projects", root["other_projects"])
	if len(show.Pendings) != 1 {
		t.Fatalf("ledger.show pendings = %+v, want 1", show.Pendings)
	}
	pendingRaw := rawArray(t, root["pendings"])[0]
	pendingRawObj := assertKeys(t, "ledgerPending", pendingRaw,
		"id", "item", "kind", "question", "context", "options", "recommendation",
		"by", "at", "resolution", "resolved_by", "resolved_at")
	for _, key := range []string{"item", "resolution", "resolved_by", "resolved_at"} {
		assertNull(t, "ledgerPending."+key, pendingRawObj[key])
	}
	pending := show.Pendings[0]
	if pending.ID != raised.ID || pending.Kind != "decision" ||
		pending.Question != "Which release channel?" ||
		pending.Context != "Users asked for a choice" ||
		len(pending.Options) != 2 || pending.Options[0] != "stable" || pending.Options[1] != "beta" ||
		pending.Recommendation != "stable" || pending.By != "architect-043" {
		t.Fatalf("ledger.show pending = %+v, want raised project-level decision", pending)
	}
	if pending.Item != nil || pending.Resolution != nil || pending.ResolvedBy != nil || pending.ResolvedAt != nil {
		t.Fatalf("unresolved pending = %+v, want null item and resolution fields", pending)
	}
	requireSameLocalTime(t, "pending.at", pending.At, now)

	if len(show.Decisions) != 1 {
		t.Fatalf("ledger.show decisions = %+v, want 1", show.Decisions)
	}
	decisionRaw := rawArray(t, root["decisions"])[0]
	assertKeys(t, "ledgerDecision", decisionRaw,
		"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
	decision := show.Decisions[0]
	if decision.ID != decided.ID || decision.Question != "Which database layout?" ||
		len(decision.Options) != 2 || decision.Options[0] != "single" || decision.Options[1] != "split" ||
		decision.Choice != "single" || decision.Reason != "Simpler operations" ||
		decision.Undo != "Merge the tables" || decision.By != "architect-043" {
		t.Fatalf("ledger.show decision = %+v, want raised project-level decision", decision)
	}
	requireSameLocalTime(t, "decision.at", decision.At, now)

	resolve := callOK(t, engineer, "ledger.resolve", map[string]any{
		"pending":    raised.ID,
		"resolution": "Offer both channels at launch",
	})
	var resolved resolveResponse
	decodeStrict(t, resolve.Body, &resolved)
	if resolved.ID != raised.ID {
		t.Fatalf("ledger.resolve ID = %d, want %d", resolved.ID, raised.ID)
	}
	requireSameLocalTime(t, "resolved_at", resolved.ResolvedAt, now)

	after, afterRaw := showProject(t, engineer)
	afterRoot := rawObject(t, afterRaw)
	afterPendings := rawArray(t, afterRoot["pendings"])
	if len(afterPendings) != 1 {
		t.Fatalf("ledger.show pendings after resolve = %d, want 1", len(afterPendings))
	}
	afterObj := rawObject(t, afterPendings[0])
	assertNull(t, "resolved pending.item", afterObj["item"])
	resolvedPending := after.Pendings[0]
	if resolvedPending.ID != raised.ID || resolvedPending.Item != nil {
		t.Fatalf("resolved pending = %+v, want pending %d without item", resolvedPending, raised.ID)
	}
	requireStringPtr(t, "resolved pending.resolution", resolvedPending.Resolution, "Offer both channels at launch")
	requireStringPtr(t, "resolved pending.resolved_by", resolvedPending.ResolvedBy, "engineer-043")
	if resolvedPending.ResolvedAt == nil {
		t.Fatal("resolved pending.resolved_at is null")
	}
	requireSameLocalTime(t, "resolved pending.resolved_at", *resolvedPending.ResolvedAt, now)
	if len(after.Decisions) != 1 || after.Decisions[0].ID != decided.ID {
		t.Fatalf("ledger.show decisions after resolve = %+v, want decision %d", after.Decisions, decided.ID)
	}
}

func runShowItemDetails(t *testing.T, h *testkit.Harness) {
	architect := h.Session(showCaseProject, "architect-036")
	engineer := h.Session(showCaseProject, "engineer-036")
	t0 := h.Clock().Now()

	items := createItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Task for show", "issue": 41},
		{"kind": "unit", "title": "Dependency target D", "issue": 42, "parent": "#41"},
		{"kind": "unit", "title": "Ended target E", "issue": 45, "parent": "#41"},
		{"kind": "unit", "title": "Started target M", "issue": 46, "parent": "#41"},
		{
			"kind": "unit", "title": "Main unit", "issue": 43, "parent": "#41",
			"depends_on": []map[string]any{
				{"on": "#46", "until": "started", "blocks": "start", "reason": "Wait for M start"},
				{"on": "#42", "until": "approved", "blocks": "start", "reason": "Wait for D approval"},
				{"on": "#45", "until": "landed", "blocks": "board", "reason": "Wait for E landing"},
			},
		},
		{
			"kind": "unit", "title": "Dependent unit", "issue": 44, "parent": "#41",
			"depends_on": []map[string]any{
				{"on": "#43", "until": "landed", "blocks": "board", "reason": "Wait for main unit landing"},
			},
		},
		{"kind": "work-item", "title": "Work item under main unit", "parent": "#43"},
		{"kind": "unit", "title": "Standalone unit", "issue": 47},
	})
	task := items.Items[0].ID
	depTarget := items.Items[1].ID
	endedTarget := items.Items[2].ID
	startedTarget := items.Items[3].ID
	unit := items.Items[4].ID
	dependent := items.Items[5].ID
	work := items.Items[6].ID
	standalone := items.Items[7].ID

	tDispatch := advanceShowClock(t, h)
	recordEvents(t, architect, "withdrawn", []int64{endedTarget}, map[string]any{"note": "Ended target is cancelled"})
	recordEvents(t, architect, "dispatched", []int64{unit, dependent}, map[string]any{"assignee": "engineer-036"})
	tStart := advanceShowClock(t, h)
	recordEvents(t, engineer, "started", []int64{startedTarget, unit, dependent}, map[string]any{"branch": "work/show"})
	tSubmit := advanceShowClock(t, h)
	submitted := recordEvents(t, engineer, "submitted", []int64{unit, dependent}, map[string]any{"note": "Submitted work"})
	var submittedID int64
	for _, rec := range submitted.Records {
		if rec.Item.ID == unit {
			submittedID = rec.EventID
		}
	}
	if submittedID == 0 {
		t.Fatalf("no submitted record for unit %d in %+v", unit, submitted.Records)
	}
	tApprove := advanceShowClock(t, h)
	recordEvents(t, architect, "approved", []int64{dependent}, nil)

	tDelete := advanceShowClock(t, h)
	deleted := callOK(t, engineer, "ledger.delete", map[string]any{
		"event":  submittedID,
		"reason": "Recorded by mistake",
	})
	var deleteOut deleteResponse
	decodeStrict(t, deleted.Body, &deleteOut)
	if deleteOut.Duplicate {
		t.Fatalf("ledger.delete returned duplicate=true for first deletion")
	}
	if deleteOut.Item.ID != unit || deleteOut.Item.Status != "In progress" {
		t.Fatalf("ledger.delete item = %+v, want item %d In progress", deleteOut.Item, unit)
	}
	requireSameLocalTime(t, "delete item status_at", deleteOut.Item.StatusAt, tStart)
	tReplan := advanceShowClock(t, h)
	replanned := recordEvents(t, engineer, "replanned", []int64{unit}, map[string]any{
		"note":    "Plan adjusted",
		"metrics": []map[string]any{{"name": "tokens", "value": 42}},
	})
	replannedID := replanned.Records[0].EventID

	tLater := advanceShowClock(t, h)
	pendingCalls := callOKConcurrent(t,
		toolCall{architect, "ledger.decide", map[string]any{
			"item":     strconv.FormatInt(unit, 10),
			"question": "Which approach for main unit?",
			"options":  []string{"one", "two"},
			"choice":   "one",
			"reason":   "Simpler",
			"undo":     "Revert to two",
		}},
		toolCall{architect, "ledger.raise", map[string]any{
			"item":           strconv.FormatInt(unit, 10),
			"kind":           "decision",
			"question":       "Need user choice on main unit?",
			"context":        "Two options",
			"options":        []string{"one", "two"},
			"recommendation": "one",
		}},
	)
	var decisionOut, pendingOut idResponse
	decodeResult(t, pendingCalls[0], &decisionOut)
	decodeResult(t, pendingCalls[1], &pendingOut)

	showCalls := callOKConcurrent(t,
		toolCall{engineer, "ledger.show", map[string]any{"item": "#41"}},
		toolCall{engineer, "ledger.show", map[string]any{"item": "#43"}},
		toolCall{engineer, "ledger.show", map[string]any{"item": strconv.FormatInt(work, 10)}},
		toolCall{engineer, "ledger.show", map[string]any{"item": strconv.FormatInt(dependent, 10)}},
		toolCall{engineer, "ledger.show", map[string]any{"item": strconv.FormatInt(standalone, 10)}},
	)
	var taskShow, unitShow, workShow, depShow, standaloneShow showItemResponse
	decodeResult(t, showCalls[0], &taskShow)
	decodeResult(t, showCalls[1], &unitShow)
	decodeResult(t, showCalls[2], &workShow)
	decodeResult(t, showCalls[3], &depShow)
	decodeResult(t, showCalls[4], &standaloneShow)
	requireLocalTimestamps(t, "task show", taskShow)
	requireLocalTimestamps(t, "unit show", unitShow)
	requireLocalTimestamps(t, "work show", workShow)
	requireLocalTimestamps(t, "dependent show", depShow)
	requireLocalTimestamps(t, "standalone show", standaloneShow)
	taskRaw := showCalls[0].Body
	unitRaw := showCalls[1].Body
	workRaw := showCalls[2].Body
	depRaw := showCalls[3].Body
	standaloneRaw := showCalls[4].Body

	t.Run("REQ-ledger-036/unit", func(t *testing.T) {
		show := unitShow
		raw := unitRaw
		root := assertKeys(t, "ledger.show unit response", raw,
			"item", "parent", "children", "summary", "dependencies", "start_met", "board_met",
			"dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "introduced_by", "origin_traces")
		assertNull(t, "unit introduced_by", root["introduced_by"])
		assertEmptyArray(t, "unit origin_traces", root["origin_traces"])
		itemRaw := assertKeys(t, "ledgerListItem", root["item"],
			"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
		assertEmptyArray(t, "unit waits", root["waits"])
		assertEmptyArray(t, "unit agents", root["agents"])
		if show.Item.ID != unit || show.Item.Kind != "unit" || show.Item.Title != "Main unit" || show.Item.Status != "In progress" {
			t.Fatalf("unit = %+v, want main unit In progress", show.Item)
		}
		requireStringPtr(t, "unit issue", show.Item.Issue, "example/show#43")
		requireStringPtr(t, "unit owner", show.Item.Owner, "architect-036")
		requireStringPtr(t, "unit assignee", show.Item.Assignee, "engineer-036")
		requireStringPtr(t, "unit branch", show.Item.Branch, "work/show")
		requireInt64Ptr(t, "unit parent", show.Item.Parent, task)
		requireSameLocalTime(t, "unit status_at", show.Item.StatusAt, tStart)
		if show.Item.Blocked != nil {
			t.Fatalf("unit blocked = %+v, want null", show.Item.Blocked)
		}
		assertNull(t, "unit blocked raw", itemRaw["blocked"])

		assertKeys(t, "unit parent", root["parent"], "id", "kind", "title", "issue", "status")
		if show.Parent == nil {
			t.Fatal("unit parent is nil")
		}
		if show.Parent.ID != task || show.Parent.Kind != "task" || show.Parent.Title != "Task for show" {
			t.Fatalf("unit parent = %+v, want task %d", show.Parent, task)
		}
		requireStringPtr(t, "parent issue", show.Parent.Issue, "example/show#41")
		if show.Parent.Status != "Created" {
			t.Fatalf("parent status = %q, want Created", show.Parent.Status)
		}

		if len(show.Children) != 1 || show.Children[0].ID != work {
			t.Fatalf("unit children = %+v, want work item %d", show.Children, work)
		}
		child := show.Children[0]
		if child.Kind != "work-item" || child.Title != "Work item under main unit" || child.Status != "Created" {
			t.Fatalf("unit child = %+v, want created work item", child)
		}
		if child.Issue != nil {
			t.Fatalf("work item issue = %q, want null", *child.Issue)
		}
		requireInt64Ptr(t, "work item parent", child.Parent, unit)
		requireStringPtr(t, "work item owner", child.Owner, "architect-036")
		requireStringPtr(t, "work item assignee", child.Assignee, "engineer-036")
		if child.Branch != nil || child.Blocked != nil {
			t.Fatalf("work item = %+v, want null branch and blocked", child)
		}
		requireSameLocalTime(t, "work item status_at", child.StatusAt, t0)
		childrenRaw := rawArray(t, root["children"])
		assertKeysInObject(t, "unit children[0]", rawObject(t, childrenRaw[0]),
			"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
		if show.Summary != "1 work item" {
			t.Fatalf("unit summary = %q, want 1 work item", show.Summary)
		}

		if len(show.Dependencies) != 3 {
			t.Fatalf("unit dependencies = %+v, want 3", show.Dependencies)
		}
		depsByOn := make(map[int64]dependencyWire, len(show.Dependencies))
		for _, dep := range show.Dependencies {
			depsByOn[dep.On.ID] = dep
		}
		depM := depsByOn[startedTarget]
		if depM.Until != "started" || depM.Blocks != "start" || depM.Reason != "Wait for M start" || !depM.Met || depM.NeverMet ||
			depM.On.Kind != "unit" || depM.On.Title != "Started target M" || depM.On.Status != "In progress" {
			t.Fatalf("dependency on M = %+v, want met start dependency", depM)
		}
		requireStringPtr(t, "dependency M issue", depM.On.Issue, "example/show#46")
		depD := depsByOn[depTarget]
		if depD.Until != "approved" || depD.Blocks != "start" || depD.Reason != "Wait for D approval" || depD.Met || depD.NeverMet ||
			depD.On.Status != "Created" {
			t.Fatalf("dependency on D = %+v, want unmet start dependency", depD)
		}
		requireStringPtr(t, "dependency D issue", depD.On.Issue, "example/show#42")
		depE := depsByOn[endedTarget]
		if depE.Until != "landed" || depE.Blocks != "board" || depE.Reason != "Wait for E landing" || depE.Met || !depE.NeverMet ||
			depE.On.Status != "Withdrawn" {
			t.Fatalf("dependency on E = %+v, want never met board dependency", depE)
		}
		requireStringPtr(t, "dependency E issue", depE.On.Issue, "example/show#45")
		for _, rawDep := range rawArray(t, root["dependencies"]) {
			depObj := assertKeys(t, "unit dependencies[]", rawDep, "on", "until", "blocks", "reason", "met", "never_met")
			assertKeysInObject(t, "dependency.on", rawObject(t, depObj["on"]), "id", "kind", "title", "issue", "status")
		}
		if show.StartMet == nil || *show.StartMet {
			t.Fatalf("unit start_met = %v, want false", show.StartMet)
		}
		if show.BoardMet == nil || *show.BoardMet {
			t.Fatalf("unit board_met = %v, want false", show.BoardMet)
		}

		if len(show.Dependents) != 1 || show.Dependents[0].Item.ID != dependent {
			t.Fatalf("unit dependents = %+v, want item %d", show.Dependents, dependent)
		}
		dep := show.Dependents[0]
		if dep.Until != "landed" || dep.Blocks != "board" || dep.Met ||
			dep.Item.Kind != "unit" || dep.Item.Title != "Dependent unit" || dep.Item.Status != "Approved" {
			t.Fatalf("unit dependent = %+v, want approved dependent waiting for landing", dep)
		}
		requireStringPtr(t, "dependent issue", dep.Item.Issue, "example/show#44")
		for _, rawDep := range rawArray(t, root["dependents"]) {
			depObj := assertKeys(t, "unit dependents[]", rawDep, "item", "until", "blocks", "met")
			assertKeysInObject(t, "dependent.item", rawObject(t, depObj["item"]), "id", "kind", "title", "issue", "status")
		}

		if len(show.Events) != 5 {
			t.Fatalf("unit events = %+v, want 5", show.Events)
		}
		wantEvents := []string{"created", "dispatched", "started", "submitted", "replanned"}
		for i, evt := range show.Events {
			if evt.Event != wantEvents[i] || evt.ID == 0 {
				t.Fatalf("unit event %d = %+v, want %s", i, evt, wantEvents[i])
			}
		}
		eventsRaw := rawArray(t, root["events"])
		for i, rawEvt := range eventsRaw {
			evtObj := assertKeys(t, "unit events[]", rawEvt,
				"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
				"reason", "causes", "occurred_at", "commit_at", "metrics", "corrections",
				"backfilled", "deleted")
			if i != 3 {
				assertNull(t, "live event.deleted", evtObj["deleted"])
			}
		}
		createdEvt := show.Events[0]
		if createdEvt.By != "architect-036" || createdEvt.Commit != "" || createdEvt.Base != "" || createdEvt.Branch != "" ||
			createdEvt.Assignee != nil || createdEvt.Note != "" || createdEvt.Backfilled || createdEvt.Deleted != nil {
			t.Fatalf("created event = %+v, want clean created event", createdEvt)
		}
		requireSameLocalTime(t, "created event.at", createdEvt.At, t0)
		dispatchedEvt := show.Events[1]
		requireStringPtr(t, "dispatched event.assignee", dispatchedEvt.Assignee, "engineer-036")
		if dispatchedEvt.By != "architect-036" || dispatchedEvt.Deleted != nil {
			t.Fatalf("dispatched event = %+v, want dispatcher architect and live event", dispatchedEvt)
		}
		requireSameLocalTime(t, "dispatched event.at", dispatchedEvt.At, tDispatch)
		startedEvt := show.Events[2]
		if startedEvt.By != "engineer-036" || startedEvt.Branch != "work/show" || startedEvt.Assignee != nil {
			t.Fatalf("started event = %+v, want branch work/show", startedEvt)
		}
		requireSameLocalTime(t, "started event.at", startedEvt.At, tStart)
		submittedEvt := show.Events[3]
		if submittedEvt.By != "engineer-036" || submittedEvt.Note != "Submitted work" || submittedEvt.Deleted == nil {
			t.Fatalf("submitted event = %+v, want deleted submitted event", submittedEvt)
		}
		deletedRaw := assertKeys(t, "deleted event", eventsRaw[3],
			"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
			"reason", "causes", "occurred_at", "commit_at", "metrics", "corrections",
			"backfilled", "deleted")
		assertKeys(t, "deleted object", deletedRaw["deleted"], "at", "by", "reason")
		if submittedEvt.Deleted.By != "engineer-036" || submittedEvt.Deleted.Reason != "Recorded by mistake" {
			t.Fatalf("deleted record = %+v, want engineer-036 and reason", submittedEvt.Deleted)
		}
		requireSameLocalTime(t, "deleted event at", submittedEvt.At, tSubmit)
		requireSameLocalTime(t, "deleted record at", submittedEvt.Deleted.At, tDelete)
		replannedEvt := show.Events[4]
		if replannedEvt.By != "engineer-036" || replannedEvt.Note != "Plan adjusted" || replannedEvt.Deleted != nil {
			t.Fatalf("replanned event = %+v, want live replanned event", replannedEvt)
		}
		requireSameLocalTime(t, "replanned event.at", replannedEvt.At, tReplan)

		if len(show.Decisions) != 1 || show.Decisions[0].ID != decisionOut.ID {
			t.Fatalf("unit decisions = %+v, want %d", show.Decisions, decisionOut.ID)
		}
		decisionRaw := rawArray(t, root["decisions"])[0]
		assertKeys(t, "ledgerDecision", decisionRaw,
			"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections")
		decision := show.Decisions[0]
		if decision.Question != "Which approach for main unit?" || len(decision.Options) != 2 ||
			decision.Options[0] != "one" || decision.Options[1] != "two" ||
			decision.Choice != "one" || decision.Reason != "Simpler" || decision.Undo != "Revert to two" ||
			decision.By != "architect-036" {
			t.Fatalf("unit decision = %+v, want recorded decision", decision)
		}
		requireSameLocalTime(t, "decision.at", decision.At, tLater)

		if len(show.Pendings) != 1 || show.Pendings[0].ID != pendingOut.ID {
			t.Fatalf("unit pendings = %+v, want %d", show.Pendings, pendingOut.ID)
		}
		pendingRaw := rawArray(t, root["pendings"])[0]
		pendingObj := assertKeys(t, "ledgerPending", pendingRaw,
			"id", "item", "kind", "question", "context", "options", "recommendation",
			"by", "at", "resolution", "resolved_by", "resolved_at")
		for _, key := range []string{"resolution", "resolved_by", "resolved_at"} {
			assertNull(t, "pending."+key, pendingObj[key])
		}
		pending := show.Pendings[0]
		if pending.Item == nil || pending.Item.ID != unit || pending.Item.Kind != "unit" ||
			pending.Item.Title != "Main unit" || pending.Item.Status != "In progress" {
			t.Fatalf("unit pending.item = %+v, want main unit", pending.Item)
		}
		requireStringPtr(t, "pending item issue", pending.Item.Issue, "example/show#43")
		if pending.Kind != "decision" || pending.Question != "Need user choice on main unit?" ||
			pending.Context != "Two options" || len(pending.Options) != 2 ||
			pending.Options[0] != "one" || pending.Options[1] != "two" ||
			pending.Recommendation != "one" || pending.By != "architect-036" {
			t.Fatalf("unit pending = %+v, want recorded pending", pending)
		}
		if pending.Resolution != nil || pending.ResolvedBy != nil || pending.ResolvedAt != nil {
			t.Fatalf("unresolved pending = %+v, want null resolution fields", pending)
		}
		requireSameLocalTime(t, "pending.at", pending.At, tLater)

		foundTokens := false
		foundTiming := false
		for i, metric := range show.Metrics {
			rawMetric := rawArray(t, root["metrics"])[i]
			metricObj := assertKeys(t, "ledgerMetric", rawMetric, "name", "value", "event_id", "at")
			switch metric.Name {
			case "tokens":
				foundTokens = true
				if metric.Value != 42 {
					t.Fatalf("tokens metric value = %v, want 42", metric.Value)
				}
				requireInt64Ptr(t, "tokens metric event_id", metric.EventID, replannedID)
				requireSameLocalTime(t, "tokens metric at", metric.At, tReplan)
				if strings.TrimSpace(string(metricObj["event_id"])) != strconv.FormatInt(replannedID, 10) {
					t.Fatalf("tokens metric raw event_id = %s, want %d", metricObj["event_id"], replannedID)
				}
			case "dispatched..started":
				foundTiming = true
				if metric.EventID != nil {
					t.Fatalf("timing metric event_id = %v, want null", *metric.EventID)
				}
				assertNull(t, "timing metric event_id raw", metricObj["event_id"])
				requireSameLocalTime(t, "timing metric at", metric.At, tStart)
			}
		}
		if !foundTokens || !foundTiming {
			t.Fatalf("unit metrics = %+v, want tokens and dispatched..started", show.Metrics)
		}
	})

	t.Run("REQ-ledger-037/task-by-issue", func(t *testing.T) {
		show := taskShow
		root := rawObject(t, taskRaw)
		assertRequiredKeys(t, "task response", root,
			"item", "children", "summary", "dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
		assertAbsentOrNull(t, "task parent", root, "parent")
		assertAbsentOrNull(t, "task start_met", root, "start_met")
		assertAbsentOrNull(t, "task board_met", root, "board_met")
		if _, ok := root["origin_traces"]; ok {
			t.Fatalf("task response includes origin_traces: %s", taskRaw)
		}
		if show.Item.ID != task || show.Item.Kind != "task" || show.Item.Title != "Task for show" || show.Item.Status != "Created" {
			t.Fatalf("task by issue = %+v, want task %d", show.Item, task)
		}
		requireStringPtr(t, "task issue", show.Item.Issue, "example/show#41")
		if len(show.Children) != 5 {
			t.Fatalf("task children = %+v, want 5 units", show.Children)
		}
		wantChildren := map[int64]bool{depTarget: true, endedTarget: true, startedTarget: true, unit: true, dependent: true}
		for _, child := range show.Children {
			if !wantChildren[child.ID] || child.Kind != "unit" {
				t.Fatalf("task child = %+v, want one of the five units", child)
			}
			delete(wantChildren, child.ID)
		}
		if len(wantChildren) != 0 {
			t.Fatalf("task children missing units %v", wantChildren)
		}
		if show.Summary != "5 units, 1 withdrawn" {
			t.Fatalf("task summary = %q, want 5 units, 1 withdrawn", show.Summary)
		}
		assertEmptyArray(t, "task dependencies", root["dependencies"])
		assertEmptyArray(t, "task dependents", root["dependents"])
		assertEmptyArray(t, "task decisions", root["decisions"])
		assertEmptyArray(t, "task pendings", root["pendings"])
		assertEmptyArray(t, "task metrics", root["metrics"])
		assertEmptyArray(t, "task waits", root["waits"])
		assertEmptyArray(t, "task agents", root["agents"])
	})

	t.Run("REQ-ledger-037/unit-by-issue", func(t *testing.T) {
		if unitShow.Item.ID != unit || unitShow.Item.Kind != "unit" {
			t.Fatalf("unit by issue = %+v, want unit %d", unitShow.Item, unit)
		}
		if len(unitShow.Children) != 1 || unitShow.Children[0].ID != work || unitShow.Children[0].Kind != "work-item" {
			t.Fatalf("unit by issue children = %+v, want work item %d", unitShow.Children, work)
		}
		if unitShow.Summary != "1 work item" {
			t.Fatalf("unit by issue summary = %q, want 1 work item", unitShow.Summary)
		}
	})

	t.Run("REQ-ledger-036/work-item-and-blocked-and-empty", func(t *testing.T) {
		workRoot := rawObject(t, workRaw)
		assertRequiredKeys(t, "work item response", workRoot, "item", "parent", "start_met",
			"dependencies", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents")
		assertAbsentOrNull(t, "work item children", workRoot, "children")
		assertAbsentOrNull(t, "work item summary", workRoot, "summary")
		assertAbsentOrNull(t, "work item board_met", workRoot, "board_met")
		if _, ok := workRoot["origin_traces"]; ok {
			t.Fatalf("work item response includes origin_traces: %s", workRaw)
		}
		if workShow.Parent == nil || workShow.Parent.ID != unit || workShow.Parent.Kind != "unit" ||
			workShow.Parent.Title != "Main unit" || workShow.Parent.Status != "In progress" {
			t.Fatalf("work item parent = %+v, want unit %d", workShow.Parent, unit)
		}
		requireStringPtr(t, "work item parent issue", workShow.Parent.Issue, "example/show#43")
		if workShow.Item.ID != work || workShow.Item.Kind != "work-item" || workShow.Item.Status != "Created" {
			t.Fatalf("work item = %+v, want item %d Created", workShow.Item, work)
		}
		requireStringPtr(t, "work item owner", workShow.Item.Owner, "architect-036")
		requireStringPtr(t, "work item assignee", workShow.Item.Assignee, "engineer-036")
		if workShow.Item.Issue != nil || workShow.Item.Branch != nil || workShow.Item.Blocked != nil {
			t.Fatalf("work item = %+v, want null issue, branch and blocked", workShow.Item)
		}
		if workShow.StartMet == nil || !*workShow.StartMet {
			t.Fatalf("work item start_met = %v, want true", workShow.StartMet)
		}
		if workShow.BoardMet != nil {
			t.Fatalf("work item board_met = %v, want absent or null", *workShow.BoardMet)
		}
		assertEmptyArray(t, "work item dependencies", workRoot["dependencies"])
		assertEmptyArray(t, "work item dependents", workRoot["dependents"])
		assertEmptyArray(t, "work item decisions", workRoot["decisions"])
		assertEmptyArray(t, "work item pendings", workRoot["pendings"])
		assertEmptyArray(t, "work item metrics", workRoot["metrics"])
		assertEmptyArray(t, "work item waits", workRoot["waits"])
		assertEmptyArray(t, "work item agents", workRoot["agents"])

		if depShow.Item.Status != "Approved" {
			t.Fatalf("dependent status = %q, want Approved", depShow.Item.Status)
		}
		requireStringPtr(t, "dependent branch", depShow.Item.Branch, "work/show")
		if depShow.Item.Blocked == nil {
			t.Fatal("approved dependent blocked = nil, want board block")
		}
		if depShow.Item.Blocked.Step != "board" {
			t.Fatalf("dependent blocked step = %q, want board", depShow.Item.Blocked.Step)
		}
		requireSameLocalTime(t, "dependent status_at", depShow.Item.StatusAt, tApprove)
		requireSameLocalTime(t, "dependent blocked.since", depShow.Item.Blocked.Since, tApprove)
		depRoot := rawObject(t, depRaw)
		depEventsRaw := rawEventObjects(t, "dependent show", depRaw, len(depShow.Events))
		wantDepEvents := []struct {
			kind   string
			change string
		}{
			{"created", "none"},
			{"dispatched", "none"},
			{"started", "none"},
			{"submitted", "no-commits"},
			{"approved", "no-commits"},
		}
		if len(depShow.Events) != len(wantDepEvents) {
			t.Fatalf("dependent events = %+v, want %d", depShow.Events, len(wantDepEvents))
		}
		for i, want := range wantDepEvents {
			event := depShow.Events[i]
			if event.Event != want.kind {
				t.Fatalf("dependent event %d = %q, want %q", i, event.Event, want.kind)
			}
			label := "dependent " + want.kind + " event"
			switch want.change {
			case "none":
				assertNoEventChange(t, label, event, depEventsRaw[i])
			case "no-commits":
				assertEventChangeStateOnly(t, label, event, depEventsRaw[i], "no-commits")
			}
		}
		blockedRaw := rawObject(t, depRoot["item"])["blocked"]
		assertKeys(t, "blocked", blockedRaw, "step", "since")
		if len(depShow.Dependencies) != 1 || depShow.Dependencies[0].On.ID != unit ||
			depShow.Dependencies[0].Until != "landed" || depShow.Dependencies[0].Blocks != "board" ||
			depShow.Dependencies[0].Reason != "Wait for main unit landing" ||
			depShow.Dependencies[0].Met || depShow.Dependencies[0].NeverMet {
			t.Fatalf("dependent dependencies = %+v, want unmet dependency on main unit", depShow.Dependencies)
		}
		if depShow.StartMet == nil || !*depShow.StartMet {
			t.Fatalf("dependent start_met = %v, want true", depShow.StartMet)
		}
		if depShow.BoardMet == nil || *depShow.BoardMet {
			t.Fatalf("dependent board_met = %v, want false", depShow.BoardMet)
		}
		assertEmptyArray(t, "dependent dependents", depRoot["dependents"])

		standaloneRoot := rawObject(t, standaloneRaw)
		assertRequiredKeys(t, "standalone response", standaloneRoot, "item", "children", "summary",
			"dependencies", "start_met", "board_met", "dependents", "events", "decisions", "pendings", "metrics", "waits", "agents", "origin_traces")
		assertEmptyArray(t, "standalone origin_traces", standaloneRoot["origin_traces"])
		assertAbsentOrNull(t, "standalone parent", standaloneRoot, "parent")
		standaloneItemObj := assertKeys(t, "standalone item", rawObject(t, standaloneRaw)["item"],
			"id", "kind", "title", "issue", "status", "parent", "owner", "assignee", "branch", "status_at", "blocked")
		if standaloneShow.Item.ID != standalone || standaloneShow.Item.Status != "Created" {
			t.Fatalf("standalone item = %+v, want Created", standaloneShow.Item)
		}
		for _, key := range []string{"parent", "assignee", "branch", "blocked"} {
			assertNull(t, "standalone item."+key, standaloneItemObj[key])
		}
		if standaloneShow.Parent != nil || standaloneShow.Item.Assignee != nil || standaloneShow.Item.Branch != nil || standaloneShow.Item.Blocked != nil {
			t.Fatalf("standalone item = %+v, want null parent, assignee, branch and blocked", standaloneShow.Item)
		}
		assertEmptyArray(t, "standalone children", standaloneRoot["children"])
		assertEmptyArray(t, "standalone dependencies", standaloneRoot["dependencies"])
		assertEmptyArray(t, "standalone dependents", standaloneRoot["dependents"])
		assertEmptyArray(t, "standalone decisions", standaloneRoot["decisions"])
		assertEmptyArray(t, "standalone pendings", standaloneRoot["pendings"])
		assertEmptyArray(t, "standalone metrics", standaloneRoot["metrics"])
		assertEmptyArray(t, "standalone waits", standaloneRoot["waits"])
		assertEmptyArray(t, "standalone agents", standaloneRoot["agents"])
		if standaloneShow.Summary != "0 work items" {
			t.Fatalf("standalone summary = %q, want 0 work items", standaloneShow.Summary)
		}
		if standaloneShow.StartMet == nil || !*standaloneShow.StartMet || standaloneShow.BoardMet == nil || !*standaloneShow.BoardMet {
			t.Fatalf("standalone start_met=%v board_met=%v, want true and true", standaloneShow.StartMet, standaloneShow.BoardMet)
		}
		if len(standaloneShow.Events) != 1 {
			t.Fatalf("standalone events = %+v, want 1", standaloneShow.Events)
		}
		standaloneEvtRaw := rawArray(t, standaloneRoot["events"])[0]
		standaloneEvtObj := assertKeys(t, "standalone event", standaloneEvtRaw,
			"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
			"reason", "causes", "occurred_at", "commit_at", "metrics", "corrections",
			"backfilled", "deleted")
		assertNull(t, "standalone event.assignee", standaloneEvtObj["assignee"])
		assertNull(t, "standalone event.deleted", standaloneEvtObj["deleted"])
	})
}
