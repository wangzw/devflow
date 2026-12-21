package dashboard

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

type pageWaitLine struct {
	Project string `json:"project"`
	Text    string `json:"text"`
}

type waitsWriteResponse struct {
	Wait struct {
		ID        int64      `json:"id"`
		Kind      string     `json:"kind"`
		StartedAt time.Time  `json:"started_at"`
		EndedAt   *time.Time `json:"ended_at"`
	} `json:"wait"`
	Duplicate bool `json:"duplicate"`
}

type waitsFixture struct {
	h            *testkit.Harness
	architect    *testkit.FakeSession
	engineer     *testkit.FakeSession
	itemless     *testkit.FakeSession
	webArchitect *testkit.FakeSession
	webItemless  *testkit.FakeSession

	task     int64
	unit     int64
	workItem int64
	webUnit  int64

	base          time.Time
	loadID        int64
	unitAnswerID  int64
	conflictID    int64
	externalID    int64
	workAnswerID  int64
	taskAnswerID  int64
	itemlessID    int64
	webItemlessID int64
	loadAt        time.Time
	unitAnswerAt  time.Time
	conflictAt    time.Time
	externalAt    time.Time
	workAnswerAt  time.Time
	taskAnswerAt  time.Time
	itemlessAt    time.Time
	webItemlessAt time.Time
}

func waitsStart(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, args map[string]any) (int64, time.Time) {
	t.Helper()
	at := h.Clock().Now()
	var out waitsWriteResponse
	dataDoJSON(t, s, "ledger.start_wait", args, &out)
	if out.Duplicate || out.Wait.ID == 0 {
		t.Fatalf("ledger.start_wait %v returned %+v, want a new wait", args, out)
	}
	if !out.Wait.StartedAt.Equal(at) {
		t.Fatalf("ledger.start_wait %v started_at = %s, want %s", args, out.Wait.StartedAt, at)
	}
	return out.Wait.ID, at
}

func waitsEnd(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, id int64) time.Time {
	t.Helper()
	at := h.Clock().Now()
	var out waitsWriteResponse
	dataDoJSON(t, s, "ledger.end_wait", map[string]any{"wait": id}, &out)
	if out.Duplicate || out.Wait.ID != id || out.Wait.EndedAt == nil || !out.Wait.EndedAt.Equal(at) {
		t.Fatalf("ledger.end_wait %d returned %+v, want ended at %s", id, out, at)
	}
	return at
}

func newWaitsFixture(t *testing.T) *waitsFixture {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	f := &waitsFixture{
		h:            h,
		architect:    h.Session(dataApp, "architect-waits"),
		engineer:     h.Session(dataApp, "engineer-waits"),
		itemless:     h.Session(dataApp, "engineer-itemless"),
		webArchitect: h.Session(dataWeb, "architect-web-waits"),
		webItemless:  h.Session(dataWeb, "engineer-web-itemless"),
	}

	f.task = dataCreateItem(t, f.architect, map[string]any{"kind": "task", "title": "Waiting task"})
	f.unit = dataCreateItem(t, f.architect, map[string]any{
		"kind": "unit", "title": "Waiting unit", "parent": strconv.FormatInt(f.task, 10),
	})
	f.workItem = dataCreateItem(t, f.architect, map[string]any{
		"kind": "work-item", "title": "Waiting work item", "parent": strconv.FormatInt(f.unit, 10),
	})
	f.webUnit = dataCreateItem(t, f.webArchitect, map[string]any{"kind": "unit", "title": "Web conflict target"})
	dataRecord(t, f.architect, "dispatched", []int64{f.unit}, map[string]any{"assignee": "engineer-waits"})

	unitRef := strconv.FormatInt(f.unit, 10)
	workRef := strconv.FormatInt(f.workItem, 10)
	taskRef := strconv.FormatInt(f.task, 10)
	webRef := strconv.FormatInt(f.webUnit, 10)

	f.base = h.Clock().Now()
	f.loadID, f.loadAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": unitRef, "kind": "load", "reason": "two end-to-end test runs use all cores",
	})
	dataAdvance(t, h, time.Minute)
	f.unitAnswerID, f.unitAnswerAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": unitRef, "kind": "answer", "waited_session": "architect-waits", "reason": "Which API shape?",
	})
	dataAdvance(t, h, time.Minute)
	f.conflictID, f.conflictAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": unitRef, "kind": "conflict", "waited_item": webRef, "reason": "Conflicts with web unit",
	})
	dataAdvance(t, h, time.Minute)
	f.externalID, f.externalAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": unitRef, "kind": "external", "reason": "Waiting for CI window",
	})
	dataAdvance(t, h, time.Minute)
	f.workAnswerID, f.workAnswerAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": workRef, "kind": "answer", "waited_session": "architect-waits", "reason": "Which columns for the checklist?",
	})
	dataAdvance(t, h, time.Minute)
	f.taskAnswerID, f.taskAnswerAt = waitsStart(t, h, f.engineer, map[string]any{
		"item": taskRef, "kind": "answer", "waited_session": "architect-waits", "reason": "Which deployment environment?",
	})
	dataAdvance(t, h, time.Minute)
	f.itemlessID, f.itemlessAt = waitsStart(t, h, f.itemless, map[string]any{
		"kind": "answer", "waited_session": "architect-waits", "reason": "Itemless project question",
	})
	dataAdvance(t, h, time.Minute)
	f.webItemlessID, f.webItemlessAt = waitsStart(t, h, f.webItemless, map[string]any{
		"kind": "answer", "waited_session": "architect-web-waits", "reason": "Web project question",
	})
	dataAdvance(t, h, 13*time.Minute)
	return f
}

func waitsFindEntry(entries []dataWaitEntry, id int64) (dataWaitEntry, bool) {
	for _, entry := range entries {
		if entry.ID == id {
			return entry, true
		}
	}
	return dataWaitEntry{}, false
}

func waitsEntryIDs(entries []dataWaitEntry) []int64 {
	out := make([]int64, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.ID)
	}
	return out
}

func waitsFindSession(entries []dataSessionEntry, name string) (dataSessionEntry, bool) {
	for _, entry := range entries {
		if entry.Name == name {
			return entry, true
		}
	}
	return dataSessionEntry{}, false
}

func waitsRequireDuration(t *testing.T, what string, resp dataDashboard, entry dataWaitEntry, want time.Duration) {
	t.Helper()
	if got := resp.Now.Sub(entry.StartedAt); got != want {
		t.Errorf("%s duration from started_at = %s, want %s", what, got, want)
	}
}

// TestDataWaits covers REQ-dashboard-020 and REQ-dashboard-021 through the
// dashboard data API: waits on tasks, units, work items and itemless waits,
// every wait kind, a cross-project waited item, project filtering, and ended
// waits disappearing.
func TestDataWaits(t *testing.T) {
	f := newWaitsFixture(t)
	h := f.h

	resp := dataGetDashboard(t, h.URL(), dataApp)
	dataRequireTime(t, "now", resp.Now, f.base.Add(20*time.Minute))
	dataAssertOnlyProject(t, resp, dataApp)

	task := dataFindTask(t, resp.Active, f.task)
	if !reflect.DeepEqual(waitsEntryIDs(task.Waits), []int64{f.taskAnswerID}) {
		t.Fatalf("task waits = %+v, want [%d]", task.Waits, f.taskAnswerID)
	}
	taskWait := task.Waits[0]
	if taskWait.Project != dataApp || taskWait.Kind != "answer" || taskWait.Reason != "Which deployment environment?" ||
		taskWait.WaitedItem != nil || taskWait.WorkItem != nil {
		t.Errorf("task wait = %+v", taskWait)
	}
	dataRequireStringPtr(t, "task wait waited_session", taskWait.WaitedSession, "architect-waits")
	dataRequireTime(t, "task wait started_at", taskWait.StartedAt, f.taskAnswerAt)
	waitsRequireDuration(t, "task wait", resp, taskWait, 15*time.Minute)

	unit := dataFindUnit(t, resp.Active, f.unit)
	wantUnitIDs := []int64{f.loadID, f.unitAnswerID, f.conflictID, f.externalID, f.workAnswerID}
	if !reflect.DeepEqual(waitsEntryIDs(unit.Waits), wantUnitIDs) {
		t.Fatalf("unit waits = %v, want %v", waitsEntryIDs(unit.Waits), wantUnitIDs)
	}
	loadWait, _ := waitsFindEntry(unit.Waits, f.loadID)
	if loadWait.Project != dataApp || loadWait.Kind != "load" ||
		loadWait.Reason != "two end-to-end test runs use all cores" ||
		loadWait.WaitedSession != nil || loadWait.WaitedItem != nil || loadWait.WorkItem != nil {
		t.Errorf("load wait = %+v", loadWait)
	}
	dataRequireTime(t, "load wait started_at", loadWait.StartedAt, f.loadAt)
	waitsRequireDuration(t, "load wait", resp, loadWait, 20*time.Minute)

	answerWait, _ := waitsFindEntry(unit.Waits, f.unitAnswerID)
	if answerWait.Project != dataApp || answerWait.Kind != "answer" || answerWait.Reason != "Which API shape?" ||
		answerWait.WaitedItem != nil || answerWait.WorkItem != nil {
		t.Errorf("unit answer wait = %+v", answerWait)
	}
	dataRequireStringPtr(t, "unit answer waited_session", answerWait.WaitedSession, "architect-waits")
	waitsRequireDuration(t, "unit answer wait", resp, answerWait, 19*time.Minute)

	conflictWait, _ := waitsFindEntry(unit.Waits, f.conflictID)
	if conflictWait.Project != dataApp || conflictWait.Kind != "conflict" || conflictWait.Reason != "Conflicts with web unit" ||
		conflictWait.WaitedSession != nil || conflictWait.WorkItem != nil || conflictWait.WaitedItem == nil {
		t.Errorf("conflict wait = %+v", conflictWait)
	}
	if got := *conflictWait.WaitedItem; got.ID != f.webUnit || got.Kind != "unit" || got.Title != "Web conflict target" ||
		got.Issue != nil || got.Status != "Created" {
		t.Errorf("conflict waited item = %+v, want web unit %d", got, f.webUnit)
	}
	waitsRequireDuration(t, "conflict wait", resp, conflictWait, 18*time.Minute)

	externalWait, _ := waitsFindEntry(unit.Waits, f.externalID)
	if externalWait.Project != dataApp || externalWait.Kind != "external" || externalWait.Reason != "Waiting for CI window" ||
		externalWait.WaitedSession != nil || externalWait.WaitedItem != nil || externalWait.WorkItem != nil {
		t.Errorf("external wait = %+v", externalWait)
	}
	waitsRequireDuration(t, "external wait", resp, externalWait, 17*time.Minute)

	workWait, _ := waitsFindEntry(unit.Waits, f.workAnswerID)
	if workWait.Project != dataApp || workWait.Kind != "answer" || workWait.Reason != "Which columns for the checklist?" ||
		workWait.WaitedItem != nil || workWait.WorkItem == nil {
		t.Errorf("work item wait = %+v", workWait)
	}
	dataRequireStringPtr(t, "work item wait waited_session", workWait.WaitedSession, "architect-waits")
	if got := *workWait.WorkItem; got.ID != f.workItem || got.Kind != "work-item" ||
		got.Title != "Waiting work item" || got.Issue != nil || got.Status != "Created" {
		t.Errorf("work item wait work_item = %+v, want work item %d", got, f.workItem)
	}
	waitsRequireDuration(t, "work item wait", resp, workWait, 16*time.Minute)

	itemlessSession := dataFindSession(t, resp.Sessions, "engineer-itemless")
	if len(itemlessSession.OwnerUnits) != 0 || len(itemlessSession.AssigneeUnits) != 0 {
		t.Errorf("itemless session units = %+v / %+v, want none", itemlessSession.OwnerUnits, itemlessSession.AssigneeUnits)
	}
	if len(itemlessSession.Waits) != 1 {
		t.Fatalf("itemless session waits = %+v, want one", itemlessSession.Waits)
	}
	itemlessWait := itemlessSession.Waits[0]
	if itemlessWait.ID != f.itemlessID || itemlessWait.Project != dataApp || itemlessWait.Kind != "answer" ||
		itemlessWait.Reason != "Itemless project question" || itemlessWait.WaitedItem != nil || itemlessWait.WorkItem != nil {
		t.Errorf("itemless wait = %+v", itemlessWait)
	}
	dataRequireStringPtr(t, "itemless waited_session", itemlessWait.WaitedSession, "architect-waits")
	dataRequireTime(t, "itemless started_at", itemlessWait.StartedAt, f.itemlessAt)
	waitsRequireDuration(t, "itemless wait", resp, itemlessWait, 14*time.Minute)

	engineerSession := dataFindSession(t, resp.Sessions, "engineer-waits")
	if len(engineerSession.Waits) != 0 {
		t.Errorf("engineer session waits = %+v, want none", engineerSession.Waits)
	}
	if _, found := waitsFindSession(resp.Sessions, "engineer-web-itemless"); found {
		t.Errorf("filtered sessions include web itemless session: %+v", resp.Sessions)
	}
	if _, found := waitsFindSession(resp.Sessions, "architect-web-waits"); found {
		t.Errorf("filtered sessions include web architect: %+v", resp.Sessions)
	}

	all := dataGetDashboard(t, h.URL(), "")
	dataRequireTime(t, "all-project now", all.Now, f.base.Add(20*time.Minute))
	if !reflect.DeepEqual(all.Projects, []string{dataApp, dataWeb}) {
		t.Fatalf("all projects = %v, want [%s %s]", all.Projects, dataApp, dataWeb)
	}
	allUnit := dataFindUnit(t, all.Active, f.unit)
	if !reflect.DeepEqual(waitsEntryIDs(allUnit.Waits), wantUnitIDs) {
		t.Errorf("all-project unit waits = %v, want %v", waitsEntryIDs(allUnit.Waits), wantUnitIDs)
	}
	allConflict, _ := waitsFindEntry(allUnit.Waits, f.conflictID)
	if allConflict.WaitedItem == nil || allConflict.WaitedItem.ID != f.webUnit || allConflict.Project != dataApp {
		t.Errorf("all-project conflict wait = %+v, want app wait showing web unit %d", allConflict, f.webUnit)
	}
	webUnit := dataFindUnit(t, all.Active, f.webUnit)
	if webUnit.Project != dataWeb || len(webUnit.Waits) != 0 {
		t.Errorf("web unit = %+v, want no waits", webUnit)
	}
	webSession := dataFindSession(t, all.Sessions, "engineer-web-itemless")
	if len(webSession.OwnerUnits) != 0 || len(webSession.AssigneeUnits) != 0 || len(webSession.Waits) != 1 {
		t.Fatalf("web itemless session = %+v, want no units and one wait", webSession)
	}
	webWait := webSession.Waits[0]
	if webWait.ID != f.webItemlessID || webWait.Project != dataWeb || webWait.Kind != "answer" ||
		webWait.Reason != "Web project question" || webWait.WaitedItem != nil || webWait.WorkItem != nil {
		t.Errorf("web itemless wait = %+v", webWait)
	}
	dataRequireStringPtr(t, "web itemless waited_session", webWait.WaitedSession, "architect-web-waits")
	dataRequireTime(t, "web itemless started_at", webWait.StartedAt, f.webItemlessAt)
	waitsRequireDuration(t, "web itemless wait", all, webWait, 13*time.Minute)

	waitsEnd(t, h, f.engineer, f.loadID)
	waitsEnd(t, h, f.itemless, f.itemlessID)

	after := dataGetDashboard(t, h.URL(), dataApp)
	afterUnit := dataFindUnit(t, after.Active, f.unit)
	wantAfterIDs := []int64{f.unitAnswerID, f.conflictID, f.externalID, f.workAnswerID}
	if !reflect.DeepEqual(waitsEntryIDs(afterUnit.Waits), wantAfterIDs) {
		t.Errorf("unit waits after ending load = %v, want %v", waitsEntryIDs(afterUnit.Waits), wantAfterIDs)
	}
	if _, found := waitsFindEntry(afterUnit.Waits, f.loadID); found {
		t.Errorf("ended load wait %d still on unit: %+v", f.loadID, afterUnit.Waits)
	}
	afterTask := dataFindTask(t, after.Active, f.task)
	if _, found := waitsFindEntry(afterTask.Waits, f.taskAnswerID); !found {
		t.Errorf("task wait %d disappeared after ending other waits: %+v", f.taskAnswerID, afterTask.Waits)
	}
	if itemlessSession, found := waitsFindSession(after.Sessions, "engineer-itemless"); !found {
		t.Errorf("filtered sessions omits recently named session after its wait ended: %+v", after.Sessions)
	} else if len(itemlessSession.Waits) != 0 {
		t.Errorf("itemless session waits after ending = %+v, want none", itemlessSession.Waits)
	}
	for _, session := range after.Sessions {
		if _, found := waitsFindEntry(session.Waits, f.itemlessID); found {
			t.Errorf("ended itemless wait %d still under session %q: %+v", f.itemlessID, session.Name, session.Waits)
		}
	}

	afterAll := dataGetDashboard(t, h.URL(), "")
	recentItemless, found := waitsFindSession(afterAll.Sessions, "engineer-itemless")
	if !found {
		t.Fatalf("all-project sessions after ending itemless wait = %+v, want recent session listed", afterAll.Sessions)
	}
	if len(recentItemless.Waits) != 0 {
		t.Errorf("recent itemless session waits after ending = %+v, want none", recentItemless.Waits)
	}
}

func waitsInsertAnomaly(t *testing.T, h *testkit.Harness, project, kind string, since time.Time) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Exec(
			`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at)
			 VALUES ((SELECT id FROM projects WHERE name = ?), ?, ?, ?, ?, '[]', '{"basis":"","tips":[]}', ?)`,
			project, kind, "waits-label/"+kind, since, "wait anomaly label test", since,
		).Error
	})
	if err != nil {
		t.Fatalf("inserting anomaly %q: %v", kind, err)
	}
}

// TestPageWaits checks the real Dashboard page for wait lines on tasks, units,
// work items and sessions, and for readable labels of the three wait anomaly
// kinds instead of their raw names.
func TestPageWaits(t *testing.T) {
	f := newWaitsFixture(t)
	h := f.h
	since := f.base.Add(10 * time.Minute)
	for _, kind := range []string{"wait-conflict-ended", "wait-load-idle", "wait-overdue"} {
		waitsInsertAnomaly(t, h, dataApp, kind, since)
	}

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(dataApp))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")

	taskSelector := fmt.Sprintf(`#tasks details.task-row[data-id="%d"]`, f.task)
	taskWaitSelector := taskSelector + " .task-waits .waits > .wait"
	const wantTaskWait = "Waiting for an answer from architect-waits: Which deployment environment?, 15 minutes"
	pageWaitTextContains(t, ctx, 10*time.Second, "task wait", taskWaitSelector, wantTaskWait)
	if got := strings.TrimSpace(pageText(t, ctx, taskWaitSelector)); got != wantTaskWait {
		t.Errorf("task wait line = %q, want %q", got, wantTaskWait)
	}

	unitSelector := fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, f.unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "unit waits", unitSelector+" .waits .wait", "Waiting for machine load")
	unitLine := strings.TrimSpace(pageText(t, ctx, fmt.Sprintf(`#tasks .task-unit[data-id="%d"] .line`, f.unit)))
	if !strings.HasPrefix(unitLine, "Dispatched, engineer-waits") || strings.Contains(unitLine, "Waiting") {
		t.Errorf("unit line = %q, want status and time without waits", unitLine)
	}
	unitWaits := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(unitSelector+" .waits .wait"),
	))
	wantUnitWaits := []string{
		"Waiting for machine load: two end-to-end test runs use all cores, 20 minutes",
		"Waiting for an answer from architect-waits: Which API shape?, 19 minutes",
		fmt.Sprintf("Waiting because of a conflict with Unit %d Web conflict target: Conflicts with web unit, 18 minutes", f.webUnit),
		"Waiting for an external condition: Waiting for CI window, 17 minutes",
		"Waiting work item: Waiting for an answer from architect-waits: Which columns for the checklist?, 16 minutes",
	}
	if !slices.Equal(unitWaits, wantUnitWaits) {
		t.Errorf("unit wait lines = %v, want %v", unitWaits, wantUnitWaits)
	}

	sessionSelector := `#sessions article.item.session[data-name="engineer-itemless"]`
	pageWaitTextContains(t, ctx, 10*time.Second, "itemless session", sessionSelector, "engineer-itemless")
	sessionText := pageText(t, ctx, sessionSelector)
	for _, want := range []string{"owner of 0", "assignee of 0", "Waiting"} {
		if !strings.Contains(sessionText, want) {
			t.Errorf("itemless session should contain %q: %q", want, sessionText)
		}
	}
	const wantSessionWait = "Waiting for an answer from architect-waits: Itemless project question, 14 minutes"
	if got := strings.TrimSpace(pageText(t, ctx, sessionSelector+" .session-waits .wait")); got != wantSessionWait {
		t.Errorf("itemless session wait = %q, want %q", got, wantSessionWait)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll('#sessions article.item.session[data-name="engineer-web-itemless"]').length`); n != 0 {
		t.Errorf("filtered page lists %d web itemless sessions, want 0", n)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll(".wait > .project").length`); n != 0 {
		t.Errorf("single-project page shows %d project labels on wait lines, want 0", n)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll("main > section .project").length`); n != 0 {
		t.Errorf("single-project page shows %d project badges, want 0", n)
	}
	pageWait(t, ctx, 10*time.Second, "session grouping matches overview", `(() => {
		const flagged = document.querySelectorAll('#sessions .sessions-flagged article.session-card').length;
		const healthy = document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card').length;
		const count = document.querySelector('#overview [data-overview-key="sessions-flagged"] .overview-count');
		const itemless = document.querySelector('#sessions .sessions-flagged article.session-card[data-name="engineer-itemless"]');
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		return Boolean(count && Number(count.textContent) === flagged && flagged > 0 && healthy === 0 &&
			!details && itemless && itemless.checkVisibility());
	})()`)

	pageWait(t, ctx, 10*time.Second, "wait anomaly labels", `document.querySelectorAll("#anomalies article.anomaly .kind-tag").length >= 3`)
	labels := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#anomalies article.anomaly .kind-tag")).map((node) => (node.textContent || "").trim())`)
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#needs article.anomaly").length`); n != 0 {
		t.Errorf("Needs you shows %d anomaly cards, want 0", n)
	}
	wantLabels := []string{
		"Anomaly: waiting for a conflicting item that has ended",
		"Anomaly: waiting for machine load with nothing in progress",
		"Anomaly: waiting longer than the time limit",
	}
	for _, kind := range []string{"wait-conflict-ended", "wait-load-idle", "wait-overdue"} {
		if slices.Contains(labels, "Anomaly: "+kind) {
			t.Errorf("anomaly label for %s is the raw kind name: %v", kind, labels)
		}
	}
	for _, want := range wantLabels {
		if !slices.Contains(labels, want) {
			t.Errorf("anomaly labels = %v, want %q", labels, want)
		}
	}

	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "all-project web itemless session wait",
		`document.querySelectorAll('#sessions article.item.session[data-name="engineer-web-itemless"] .session-waits .wait').length === 1`)

	allWaitLines := pageEval[[]pageWaitLine](t, ctx, `Array.from(document.querySelectorAll('#tasks .waits > .wait, #units .waits > .wait, #sessions .session-waits .wait')).map((node) => {
		const project = node.querySelector(':scope > .project');
		return { project: project ? (project.textContent || '').trim() : '', text: (node.textContent || '').trim() };
	})`)
	if len(allWaitLines) == 0 {
		t.Fatal("all-project page shows no wait lines")
	}
	for _, line := range allWaitLines {
		if line.Project != dataApp && line.Project != dataWeb {
			t.Errorf("all-project wait line has project label %q: %q", line.Project, line.Text)
		}
	}

	allTaskWaitSelector := taskSelector + " .task-waits .waits > .wait"
	const wantAllTaskWait = dataApp + " " + wantTaskWait
	pageWaitTextContains(t, ctx, 10*time.Second, "all-project task wait", allTaskWaitSelector, wantAllTaskWait)
	if got := strings.TrimSpace(pageText(t, ctx, allTaskWaitSelector+" > .project")); got != dataApp {
		t.Errorf("all-project task wait project label = %q, want %q", got, dataApp)
	}
	if got := strings.TrimSpace(pageText(t, ctx, allTaskWaitSelector)); got != wantAllTaskWait {
		t.Errorf("all-project task wait line = %q, want %q", got, wantAllTaskWait)
	}

	allUnitWaits := pageEval[[]pageWaitLine](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => {
			const project = node.querySelector(':scope > .project');
			return { project: project ? (project.textContent || '').trim() : '', text: (node.textContent || '').trim() };
		})`,
		pageJS(unitSelector+" > .unit-card-details > .waits > .wait"),
	))
	if len(allUnitWaits) != len(wantUnitWaits) {
		t.Fatalf("all-project unit wait line count = %d, want %d", len(allUnitWaits), len(wantUnitWaits))
	}
	for i, line := range allUnitWaits {
		if line.Project != dataApp {
			t.Errorf("all-project unit wait %d project label = %q, want %q", i, line.Project, dataApp)
		}
		want := dataApp + " " + wantUnitWaits[i]
		if line.Text != want {
			t.Errorf("all-project unit wait %d = %q, want %q", i, line.Text, want)
		}
	}

	allItemlessSelector := sessionSelector + " .session-waits .wait"
	const wantAllItemlessWait = dataApp + " " + wantSessionWait
	if got := strings.TrimSpace(pageText(t, ctx, allItemlessSelector+" > .project")); got != dataApp {
		t.Errorf("all-project itemless session wait project label = %q, want %q", got, dataApp)
	}
	if got := strings.TrimSpace(pageText(t, ctx, allItemlessSelector)); got != wantAllItemlessWait {
		t.Errorf("all-project itemless session wait = %q, want %q", got, wantAllItemlessWait)
	}

	const webSessionSelector = `#sessions article.item.session[data-name="engineer-web-itemless"]`
	const webSessionWaitSelector = webSessionSelector + " .session-waits .wait"
	const wantWebSessionWait = "Waiting for an answer from architect-web-waits: Web project question, 13 minutes"
	if got := strings.TrimSpace(pageText(t, ctx, webSessionWaitSelector+" > .project")); got != dataWeb {
		t.Errorf("all-project web itemless session wait project label = %q, want %q", got, dataWeb)
	}
	if got := strings.TrimSpace(pageText(t, ctx, webSessionWaitSelector)); got != dataWeb+" "+wantWebSessionWait {
		t.Errorf("all-project web itemless session wait = %q, want %q", got, dataWeb+" "+wantWebSessionWait)
	}
}
