package contract

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/wangzw/devflow/internal/testkit"
)

type opsSession struct {
	name    string
	project string
	key     string
	dir     string
	session *testkit.FakeSession
}

func itemIDs(items []listItemWire) []int64 {
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func sameIDSet(got []int64, want ...int64) bool {
	if len(got) != len(want) {
		return false
	}
	seen := make(map[int64]bool, len(got))
	for _, id := range got {
		if seen[id] {
			return false
		}
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			return false
		}
		delete(seen, id)
	}
	return len(seen) == 0
}

func requireProjectShow(t *testing.T, name string, show showResponse, project string, wantIDs []int64, other []otherProjectWire) {
	t.Helper()
	if show.Project != project {
		t.Fatalf("%s ledger.show project = %q, want %q", name, show.Project, project)
	}
	got := itemIDs(show.Items)
	if !sameIDSet(got, wantIDs...) {
		t.Fatalf("%s ledger.show items = %v, want %v", name, got, wantIDs)
	}
	gotOther := make(map[string]int, len(show.OtherProjects))
	for _, item := range show.OtherProjects {
		if _, duplicate := gotOther[item.Project]; duplicate {
			t.Fatalf("%s ledger.show other_projects repeats %q: %+v", name, item.Project, show.OtherProjects)
		}
		gotOther[item.Project] = item.Open
	}
	wantOther := make(map[string]int, len(other))
	for _, item := range other {
		if _, duplicate := wantOther[item.Project]; duplicate {
			t.Fatalf("%s expected other_projects repeats %q: %+v", name, item.Project, other)
		}
		wantOther[item.Project] = item.Open
	}
	if len(gotOther) != len(wantOther) {
		t.Fatalf("%s ledger.show other_projects = %+v, want %+v", name, show.OtherProjects, other)
	}
	for project, open := range wantOther {
		if got, ok := gotOther[project]; !ok || got != open {
			t.Fatalf("%s ledger.show other_projects = %+v, want %+v", name, show.OtherProjects, other)
		}
	}
}

func requireOneDependencyNotice(t *testing.T, name string, page noticeListWire, project string, itemID int64, recipient string) noticeWire {
	t.Helper()
	if len(page.Notifications) != 1 {
		t.Fatalf("%s notifications = %d, want 1: %+v", name, len(page.Notifications), page.Notifications)
	}
	notice := page.Notifications[0]
	if notice.Number <= 0 {
		t.Fatalf("%s notification number = %d, want positive", name, notice.Number)
	}
	if notice.Event != "dependency-met" {
		t.Fatalf("%s notification event = %q, want dependency-met", name, notice.Event)
	}
	if notice.Project == nil || *notice.Project != project {
		t.Fatalf("%s notification project = %v, want %q", name, notice.Project, project)
	}
	if notice.Item == nil || notice.Item.ID != itemID {
		t.Fatalf("%s notification item = %+v, want item %d", name, notice.Item, itemID)
	}
	if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
		t.Fatalf("%s notification recipients = %v, want [%s]", name, notice.Recipients, recipient)
	}
	if notice.Text == "" {
		t.Fatalf("%s notification text is empty", name)
	}
	return notice
}

// TestOperations002 checks independent ledgers and notifications for two projects with four concurrent sessions, including other_projects.
func TestOperations002(t *testing.T) {
	h := startHarness(t, projectA, projectB)
	appDir := h.Repo(projectA).Path()
	webDir := h.Repo(projectB).Path()

	sessions := map[string]*opsSession{
		"architect-a": {name: "architect-a", project: projectA, key: "ops002-architect-a-key", dir: appDir},
		"engineer-a":  {name: "engineer-a", project: projectA, key: "ops002-engineer-a-key", dir: appDir},
		"architect-b": {name: "architect-b", project: projectB, key: "ops002-architect-b-key", dir: webDir},
		"engineer-b":  {name: "engineer-b", project: projectB, key: "ops002-engineer-b-key", dir: webDir},
	}
	order := []string{"architect-a", "engineer-a", "architect-b", "engineer-b"}
	for _, name := range order {
		s := sessions[name]
		s.session = h.Connect(s.key)
	}

	type registerOutcome struct {
		name string
		r    testkit.Result
	}
	registerCh := make(chan registerOutcome, len(order))
	for _, name := range order {
		s := sessions[name]
		go func() {
			r := s.session.Call("session.register", registerArgs(s.name, s.project, s.dir, false))
			registerCh <- registerOutcome{name: s.name, r: r}
		}()
	}
	for range order {
		outcome := <-registerCh
		if outcome.r.Err != nil {
			t.Fatalf("session.register %s failed: %v", outcome.name, outcome.r.Err)
		}
		if outcome.r.Status != http.StatusOK {
			t.Fatalf("session.register %s answered status %d, code %q, body %s",
				outcome.name, outcome.r.Status, outcome.r.Code, outcome.r.Body)
		}
		var reply sessionResponse
		decodeStrict(t, outcome.r.Body, &reply)
		if reply.Name != outcome.name {
			t.Fatalf("session.register %s name = %q", outcome.name, reply.Name)
		}
	}

	architectA := sessions["architect-a"].session
	engineerA := sessions["engineer-a"].session
	architectB := sessions["architect-b"].session
	engineerB := sessions["engineer-b"].session

	createdA := createItems(t, engineerA, []map[string]any{
		{"kind": "unit", "title": "trigger A", "issue": 501},
		{"kind": "unit", "title": "waiting A", "depends_on": []map[string]any{{
			"on": "#501", "until": "approved", "blocks": "start", "reason": "need approval A",
		}}},
	})
	triggerA, waitA := createdA.Items[0].ID, createdA.Items[1].ID
	recordEvents(t, architectA, "approved", []int64{triggerA}, nil)

	createdB := createItems(t, engineerB, []map[string]any{
		{"kind": "unit", "title": "trigger B", "issue": 601},
		{"kind": "unit", "title": "waiting B", "depends_on": []map[string]any{{
			"on": "#601", "until": "approved", "blocks": "start", "reason": "need approval B",
		}}},
	})
	triggerB, waitB := createdB.Items[0].ID, createdB.Items[1].ID
	recordEvents(t, architectB, "approved", []int64{triggerB}, nil)

	crossResult := callOK(t, architectA, "ledger.create", map[string]any{
		"project": projectB,
		"items":   []map[string]any{{"kind": "unit", "title": "cross project unit"}},
	})
	var crossCreated createResponse
	decodeStrict(t, crossResult.Body, &crossCreated)
	crossItem := crossCreated.Items[0].ID

	h.Settle()

	expectedItemsA := []int64{triggerA, waitA}
	expectedItemsB := []int64{triggerB, waitB, crossItem}
	otherB := []otherProjectWire{{Project: projectB, Open: 1}}

	type queryOutcome struct {
		name     string
		show     testkit.Result
		notifies testkit.Result
	}
	queryCh := make(chan queryOutcome, len(order))
	for _, name := range order {
		s := sessions[name]
		go func() {
			show := s.session.Call("ledger.show", nil)
			notifies := s.session.Call("notify.events", nil)
			queryCh <- queryOutcome{name: s.name, show: show, notifies: notifies}
		}()
	}
	var archAShow showResponse
	var noticeA, noticeB noticeWire
	for range order {
		outcome := <-queryCh
		if outcome.show.Err != nil {
			t.Fatalf("%s ledger.show failed: %v", outcome.name, outcome.show.Err)
		}
		if outcome.show.Status != http.StatusOK {
			t.Fatalf("%s ledger.show answered status %d, code %q, body %s",
				outcome.name, outcome.show.Status, outcome.show.Code, outcome.show.Body)
		}
		var show showResponse
		decodeStrict(t, outcome.show.Body, &show)
		switch outcome.name {
		case "architect-a":
			requireProjectShow(t, outcome.name, show, projectA, expectedItemsA, otherB)
			archAShow = show
		case "engineer-a":
			requireProjectShow(t, outcome.name, show, projectA, expectedItemsA, nil)
		case "architect-b":
			requireProjectShow(t, outcome.name, show, projectB, expectedItemsB, nil)
		case "engineer-b":
			requireProjectShow(t, outcome.name, show, projectB, expectedItemsB, nil)
		}
		if outcome.notifies.Err != nil {
			t.Fatalf("%s notify.events failed: %v", outcome.name, outcome.notifies.Err)
		}
		if outcome.notifies.Status != http.StatusOK {
			t.Fatalf("%s notify.events answered status %d, code %q, body %s",
				outcome.name, outcome.notifies.Status, outcome.notifies.Code, outcome.notifies.Body)
		}
		var page noticeListWire
		decodeStrict(t, outcome.notifies.Body, &page)
		if page.Notifications == nil {
			page.Notifications = []noticeWire{}
		}
		switch outcome.name {
		case "engineer-a":
			noticeA = requireOneDependencyNotice(t, outcome.name, page, projectA, waitA, "engineer-a")
		case "engineer-b":
			noticeB = requireOneDependencyNotice(t, outcome.name, page, projectB, waitB, "engineer-b")
		default:
			if len(page.Notifications) != 0 {
				t.Fatalf("%s notifications = %+v, want none", outcome.name, page.Notifications)
			}
		}
	}

	afterA := showProject(t, architectA, "")
	if !showEquals(archAShow, afterA) {
		t.Fatalf("architect-a ledger.show changed after queries:\nbefore=%+v\nafter=%+v", archAShow, afterA)
	}
	repeatA := requireOneDependencyNotice(t, "engineer-a repeat", listNotices(t, engineerA, nil), projectA, waitA, "engineer-a")
	if repeatA.Number != noticeA.Number {
		t.Fatalf("engineer-a notification number changed from %d to %d", noticeA.Number, repeatA.Number)
	}
	repeatB := requireOneDependencyNotice(t, "engineer-b repeat", listNotices(t, engineerB, nil), projectB, waitB, "engineer-b")
	if repeatB.Number != noticeB.Number {
		t.Fatalf("engineer-b notification number changed from %d to %d", noticeB.Number, repeatB.Number)
	}
}

// TestLedgerShowPendingItem checks strict ledger.show decoding of a pending attached to an item.
func TestLedgerShowPendingItem(t *testing.T) {
	h := startHarness(t, projectA)
	architect := h.Session(projectA, "architect-pending")
	created := createItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "unit with pending"},
	})
	itemID := created.Items[0].ID
	r := callOK(t, architect, "ledger.raise", map[string]any{
		"item":           strconv.FormatInt(itemID, 10),
		"kind":           "decision",
		"question":       "Which path for the pending unit?",
		"context":        "Two options",
		"options":        []string{"one", "two"},
		"recommendation": "one",
	})
	var raised struct {
		ID int64 `json:"id"`
	}
	decodeStrict(t, r.Body, &raised)
	if raised.ID == 0 {
		t.Fatal("ledger.raise returned zero ID")
	}

	r = callOK(t, architect, "ledger.show", nil)
	var show showResponse
	decodeStrict(t, r.Body, &show)
	if len(show.Pendings) != 1 {
		t.Fatalf("ledger.show pendings = %+v, want 1", show.Pendings)
	}
	pending := show.Pendings[0]
	if pending.ID != raised.ID || pending.Item == nil || pending.Item.ID != itemID ||
		pending.Item.Kind != "unit" || pending.Item.Title != "unit with pending" ||
		pending.Item.Status != "Created" || pending.Item.Issue != nil {
		t.Fatalf("ledger.show pending = %+v, want pending %d attached to item %d", pending, raised.ID, itemID)
	}
	var rawShow struct {
		Pendings []map[string]json.RawMessage `json:"pendings"`
	}
	if err := json.Unmarshal(r.Body, &rawShow); err != nil {
		t.Fatalf("decoding ledger.show pendings: %v", err)
	}
	if len(rawShow.Pendings) != 1 {
		t.Fatalf("ledger.show raw pendings = %s, want 1", r.Body)
	}
	if session, present := rawShow.Pendings[0]["session"]; present {
		t.Fatalf("ledger.show pending raised by a session has session %s, want it omitted", session)
	}

	itemShow := showItem(t, architect, itemID)
	if len(itemShow.Pendings) != 1 || itemShow.Pendings[0].Item == nil || itemShow.Pendings[0].Item.ID != itemID ||
		itemShow.Pendings[0].Session != nil {
		t.Fatalf("ledger.show item pendings = %+v, want pending attached to item %d without session", itemShow.Pendings, itemID)
	}
}
