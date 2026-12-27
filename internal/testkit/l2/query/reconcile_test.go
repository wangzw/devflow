package query

import (
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func requireRecipientSet(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if !equalStrings(sortedCopy(got), sortedCopy(want)) {
		t.Fatalf("%s recipients = %v, want %v", label, got, want)
	}
}

func equalStrings(a, b []string) bool {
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

// TestReconcileList checks REQ-reconcile-034 for project and item queries.
func TestReconcileList(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.Reconcile.Grace = 0
		c.External.PollInterval = time.Hour
	}))
	h.Repo(reconcileAppProject)
	h.Repo(reconcileWebProject)
	h.Start()
	h.Settle()
	h.GitHub().SetIssue(reconcileAppProject, fakegithub.Issue{Number: 51, Title: "Export loses time zone", State: "open"})
	h.GitHub().SetIssue(reconcileWebProject, fakegithub.Issue{Number: 61, Title: "Web issue without item", State: "open"})
	h.Register(reconcileAppProject)
	h.Register(reconcileWebProject)
	h.Settle()

	architect := h.Session(reconcileAppProject, "architect-034")
	engineer := h.Session(reconcileAppProject, "engineer-034")
	webEngineer := h.Session(reconcileWebProject, "web-engineer-034")

	t0 := h.Clock().Now()
	created := createItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Reconcile task 034", "issue": 40},
		{"kind": "unit", "title": "Approved unit 034", "issue": 41, "parent": "#40"},
		{"kind": "unit", "title": "Returned unit 034", "issue": 42, "parent": "#40"},
	})
	unit41 := created.Items[1].ID
	unit42 := created.Items[2].ID
	workItems := createItems(t, architect, []map[string]any{
		{"kind": "work-item", "title": "Work item for approved unit 034", "parent": strconv.FormatInt(unit41, 10)},
		{"kind": "work-item", "title": "Work item for returned unit 034", "parent": strconv.FormatInt(unit42, 10)},
	})
	recordEvents(t, architect, "dispatched", []int64{unit41}, map[string]any{"assignee": "engineer-034"})
	recordEvents(t, architect, "dispatched", []int64{unit42}, map[string]any{"assignee": "engineer-034"})
	recordEvents(t, engineer, "started", []int64{workItems.Items[0].ID}, nil)
	recordEvents(t, engineer, "completed", []int64{workItems.Items[0].ID}, nil)

	h.Elapse(time.Minute)
	t1 := h.Clock().Now()
	if !t1.Equal(t0.Add(time.Minute)) {
		t.Fatalf("first elapsed time = %v, want %v", t1, t0.Add(time.Minute))
	}

	itemEvents := callOKConcurrent(t,
		toolCall{architect, "ledger.record", map[string]any{
			"items": []string{"#41"}, "event": "approved", "reason": "Looks good",
		}},
		toolCall{architect, "ledger.record", map[string]any{
			"items": []string{"#42"}, "event": "returned", "note": "Revise the implementation",
			"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
		}},
	)
	for _, r := range itemEvents {
		var out recordResponse
		decodeResult(t, r, &out)
		requireLocalTimestamps(t, "ledger.record", out)
	}
	h.Elapse(time.Minute)
	t2 := h.Clock().Now()
	if !t2.Equal(t1.Add(time.Minute)) {
		t.Fatalf("second elapsed time = %v, want %v", t2, t1.Add(time.Minute))
	}

	queries := callOKConcurrent(t,
		toolCall{architect, "reconcile.list", nil},
		toolCall{engineer, "reconcile.list", map[string]any{"item": "#41"}},
		toolCall{engineer, "reconcile.list", map[string]any{"item": "example/reconcile-app#42"}},
		toolCall{engineer, "reconcile.list", map[string]any{"item": "#40"}},
		toolCall{architect, "reconcile.list", map[string]any{"project": reconcileWebProject}},
		toolCall{engineer, "reconcile.list", map[string]any{"item": strconv.FormatInt(unit41, 10)}},
		toolCall{webEngineer, "reconcile.list", map[string]any{"item": reconcileAppProject + "#42"}},
	)
	var appList, itemList, itemList42, taskList, webList, itemListNumber, itemList42Web reconcileListResponse
	decodeResult(t, queries[0], &appList)
	decodeResult(t, queries[1], &itemList)
	decodeResult(t, queries[2], &itemList42)
	decodeResult(t, queries[3], &taskList)
	decodeResult(t, queries[4], &webList)
	decodeResult(t, queries[5], &itemListNumber)
	decodeResult(t, queries[6], &itemList42Web)
	requireLocalTimestamps(t, "reconcile.list app", appList)
	requireLocalTimestamps(t, "reconcile.list item", itemList)
	requireLocalTimestamps(t, "reconcile.list item 42", itemList42)
	requireLocalTimestamps(t, "reconcile.list task", taskList)
	requireLocalTimestamps(t, "reconcile.list web", webList)
	requireLocalTimestamps(t, "reconcile.list item number", itemListNumber)
	requireLocalTimestamps(t, "reconcile.list item 42 other default", itemList42Web)
	appRaw := queries[0].Body
	itemRaw := queries[1].Body
	taskRaw := queries[3].Body
	webRaw := queries[4].Body

	appRoot := assertKeys(t, "reconcile.list project", appRaw, "anomalies")
	if len(appList.Anomalies) != 3 {
		t.Fatalf("app reconcile.list anomalies = %d, want 3: %+v", len(appList.Anomalies), appList.Anomalies)
	}
	rawAnomalies := rawArray(t, appRoot["anomalies"])
	for i, raw := range rawAnomalies {
		assertKeys(t, "reconcile anomaly", raw, "id", "since", "kind", "item", "text", "recipients")
		if i > 0 && appList.Anomalies[i].Since.Before(appList.Anomalies[i-1].Since) {
			t.Fatalf("anomalies are not ordered by since: %+v", appList.Anomalies)
		}
	}
	var issueAnomaly, unit41Anomaly, unit42Anomaly *anomalyWire
	for i := range appList.Anomalies {
		anomaly := &appList.Anomalies[i]
		switch {
		case anomaly.Item == nil:
			issueAnomaly = anomaly
		case anomaly.Item.ID == unit41:
			unit41Anomaly = anomaly
		case anomaly.Item.ID == unit42:
			unit42Anomaly = anomaly
		}
	}
	if issueAnomaly == nil || unit41Anomaly == nil || unit42Anomaly == nil {
		t.Fatalf("app anomalies = %+v, want issue and both unit anomalies", appList.Anomalies)
	}
	issueIndex := anomalyIndex(appList.Anomalies, issueAnomaly.ID)
	rawIssue := rawObject(t, rawAnomalies[issueIndex])
	if issueAnomaly.ID == 0 || issueAnomaly.Kind != "issue-unrecorded" {
		t.Fatalf("issue anomaly = %+v, want issue-unrecorded", *issueAnomaly)
	}
	assertNull(t, "issue anomaly item raw", rawIssue["item"])
	requireSameLocalTime(t, "issue anomaly since", issueAnomaly.Since, t1)
	requireDetailContains(t, problemDocument{Detail: issueAnomaly.Text}, "issue example/reconcile-app#51", "Export loses time zone")
	requireRecipientSet(t, "issue anomaly", issueAnomaly.Recipients, "architect-034")

	if unit41Anomaly.ID == 0 || unit41Anomaly.Kind != "previous-mismatch" {
		t.Fatalf("unit 41 anomaly = %+v, want previous-mismatch", *unit41Anomaly)
	}
	if unit41Anomaly.Item.Kind != "unit" || unit41Anomaly.Item.Title != "Approved unit 034" || unit41Anomaly.Item.Status != "Approved" {
		t.Fatalf("unit 41 anomaly item = %+v, want approved unit %d", unit41Anomaly.Item, unit41)
	}
	requireStringPtr(t, "unit 41 anomaly issue", unit41Anomaly.Item.Issue, "example/reconcile-app#41")
	requireSameLocalTime(t, "unit 41 anomaly since", unit41Anomaly.Since, t2)
	requireDetailContains(t, problemDocument{Detail: unit41Anomaly.Text}, "example/reconcile-app#41", "Approved")
	requireRecipientSet(t, "unit 41 anomaly", unit41Anomaly.Recipients, "architect-034", "engineer-034")
	rawUnit41 := rawObject(t, rawAnomalies[anomalyIndex(appList.Anomalies, unit41Anomaly.ID)])
	assertKeys(t, "reconcile anomaly item", rawUnit41["item"], "id", "kind", "title", "issue", "status")

	if unit42Anomaly.ID == 0 || unit42Anomaly.Kind != "previous-mismatch" {
		t.Fatalf("unit 42 anomaly = %+v, want previous-mismatch", *unit42Anomaly)
	}
	if unit42Anomaly.Item.Kind != "unit" || unit42Anomaly.Item.Title != "Returned unit 034" || unit42Anomaly.Item.Status != "Returned" {
		t.Fatalf("unit 42 anomaly item = %+v, want returned unit %d", unit42Anomaly.Item, unit42)
	}
	requireStringPtr(t, "unit 42 anomaly issue", unit42Anomaly.Item.Issue, "example/reconcile-app#42")
	requireSameLocalTime(t, "unit 42 anomaly since", unit42Anomaly.Since, t2)
	requireDetailContains(t, problemDocument{Detail: unit42Anomaly.Text}, "example/reconcile-app#42", "Returned")
	requireRecipientSet(t, "unit 42 anomaly", unit42Anomaly.Recipients, "architect-034", "engineer-034")
	if !issueAnomaly.Since.Before(unit41Anomaly.Since) {
		t.Fatalf("issue anomaly since %v is not before unit anomaly since %v", issueAnomaly.Since, unit41Anomaly.Since)
	}

	assertKeys(t, "reconcile.list item", itemRaw, "anomalies")
	if len(itemList.Anomalies) != 1 || itemList.Anomalies[0].ID != unit41Anomaly.ID {
		t.Fatalf("reconcile.list #41 anomalies = %+v, want only anomaly %d", itemList.Anomalies, unit41Anomaly.ID)
	}
	if itemList.Anomalies[0].Item == nil || itemList.Anomalies[0].Item.ID != unit41 {
		t.Fatalf("reconcile.list #41 item = %+v, want %d", itemList.Anomalies[0].Item, unit41)
	}
	requireDetailContains(t, problemDocument{Detail: itemList.Anomalies[0].Text}, "example/reconcile-app#41")

	if len(itemList42.Anomalies) != 1 || itemList42.Anomalies[0].Item == nil || itemList42.Anomalies[0].Item.ID != unit42 {
		t.Fatalf("reconcile.list project-issue anomalies = %+v, want only unit %d", itemList42.Anomalies, unit42)
	}
	if len(itemListNumber.Anomalies) != 1 || itemListNumber.Anomalies[0].ID != unit41Anomaly.ID {
		t.Fatalf("reconcile.list number anomalies = %+v, want only anomaly %d", itemListNumber.Anomalies, unit41Anomaly.ID)
	}
	if itemListNumber.Anomalies[0].Item == nil || itemListNumber.Anomalies[0].Item.ID != unit41 {
		t.Fatalf("reconcile.list number item = %+v, want %d", itemListNumber.Anomalies[0].Item, unit41)
	}
	if len(itemList42Web.Anomalies) != 1 || itemList42Web.Anomalies[0].Item == nil || itemList42Web.Anomalies[0].Item.ID != unit42 {
		t.Fatalf("reconcile.list project-issue from other default = %+v, want only unit %d", itemList42Web.Anomalies, unit42)
	}

	if len(taskList.Anomalies) != 0 {
		t.Fatalf("reconcile.list #40 anomalies = %+v, want children excluded", taskList.Anomalies)
	}
	assertEmptyArray(t, "task anomalies", rawObject(t, taskRaw)["anomalies"])

	assertKeys(t, "reconcile.list web", webRaw, "anomalies")
	if len(webList.Anomalies) != 1 {
		t.Fatalf("web reconcile.list anomalies = %d, want 1: %+v", len(webList.Anomalies), webList.Anomalies)
	}
	webAnomaly := webList.Anomalies[0]
	rawWeb := rawObject(t, rawArray(t, rawObject(t, webRaw)["anomalies"])[0])
	if webAnomaly.ID == 0 || webAnomaly.ID == issueAnomaly.ID || webAnomaly.Kind != "issue-unrecorded" || webAnomaly.Item != nil {
		t.Fatalf("web anomaly = %+v, want separate issue-unrecorded for web", webAnomaly)
	}
	assertNull(t, "web anomaly item raw", rawWeb["item"])
	requireSameLocalTime(t, "web anomaly since", webAnomaly.Since, t1)
	requireDetailContains(t, problemDocument{Detail: webAnomaly.Text}, "issue example/reconcile-web#61", "Web issue without item")
	if webAnomaly.Recipients == nil || len(webAnomaly.Recipients) != 0 {
		t.Fatalf("web anomaly recipients = %v, want non-nil empty list", webAnomaly.Recipients)
	}
	assertEmptyArray(t, "web anomaly recipients raw", rawWeb["recipients"])
	for _, anomaly := range appList.Anomalies {
		if strings.Contains(anomaly.Text, "example/reconcile-web#61") {
			t.Fatalf("app reconcile.list includes web anomaly: %+v", anomaly)
		}
	}
}

func anomalyIndex(anomalies []anomalyWire, id int64) int {
	for i, anomaly := range anomalies {
		if anomaly.ID == id {
			return i
		}
	}
	return -1
}
