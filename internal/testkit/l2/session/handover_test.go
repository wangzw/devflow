package session

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

type handoverResponse struct {
	From          string    `json:"from"`
	To            string    `json:"to"`
	By            string    `json:"by"`
	RetiredAt     time.Time `json:"retired_at"`
	Owned         int       `json:"owned"`
	Assigned      int       `json:"assigned"`
	Waits         int       `json:"waits"`
	WaitsEnded    int       `json:"waits_ended"`
	Pending       int       `json:"pending"`
	Notifications int       `json:"notifications"`
}

type retireResponse struct {
	Name      string    `json:"name"`
	By        string    `json:"by"`
	RetiredAt time.Time `json:"retired_at"`
	Ended     int       `json:"ended"`
	Unread    int       `json:"unread"`
}

type handoverWaitWire struct {
	ID            int64      `json:"id"`
	Kind          string     `json:"kind"`
	WaitedSession *string    `json:"waited_session"`
	StartedAt     time.Time  `json:"started_at"`
	StartedBy     string     `json:"started_by"`
	EndedAt       *time.Time `json:"ended_at"`
}

type handoverAnomalyWire struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Item *struct {
		ID int64 `json:"id"`
	} `json:"item"`
	Recipients []string `json:"recipients"`
}

// handoverFixture holds the ledger built for the hand-over scenario: architect-a
// owns a task with a landed and an active unit dispatched to engineer-1, is the
// assignee of a unit architect-b owns, waits for engineer-1's answer, has an
// open pending item without an item and three unread notifications, one of
// which also went to architect-b; engineer-2 holds two units of architect-b,
// engineer-4 only a landed unit and engineer-5 an active unit.
type handoverFixture struct {
	h *testkit.Harness

	architectA *testkit.FakeSession
	architectB *testkit.FakeSession
	engineer1  *testkit.FakeSession
	engineer2  *testkit.FakeSession
	engineer3  *testkit.FakeSession
	engineer4  *testkit.FakeSession
	engineer5  *testkit.FakeSession

	task            int64
	landedUnit      int64
	activeUnit      int64
	reviewUnit      int64
	engineer2Active int64
	engineer2Landed int64
	engineer4Landed int64
	engineer5Active int64

	answerWait  handoverWaitWire
	openPending int64

	architectANotices []noticeWire
	architectBLast    int64
}

// TestSessionHandoverAndRetire walks the four completion criteria of #1040 on a
// running service through MCP: a session not marked offline is refused, an
// offline session's responsibility is handed over in one call while its
// history stays its own, a session holding only finished items is retired
// without a hand-over, and either way its record ends up retired. Offline marks
// are written to the database directly.
func TestSessionHandoverAndRetire(t *testing.T) {
	f := newHandoverFixture(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"refuses-a-session-not-marked-offline", f.refuseNotOffline},
		{"hands-over-an-offline-session", f.handOverArchitect},
		{"moves-responsibility-and-keeps-history", f.checkLedgerAfterHandover},
		{"republishes-unread-notifications", f.checkRepublished},
		{"retired-identifier-and-name", f.checkRetiredIdentity},
		{"redirects-writes-notices-and-dashboard", f.checkRedirects},
		{"hands-over-assignees-without-new-anomalies", f.handOverEngineer},
		{"retires-without-a-hand-over", f.retireWithoutHandover},
	} {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

func newHandoverFixture(t *testing.T) *handoverFixture {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.Reconcile.Grace = 0
	}))
	h.Start()
	h.Register(project)
	h.Settle()
	commit := h.Repo(project).RemoteHeads()["main"]
	if commit == "" {
		t.Fatalf("project %q has no main commit", project)
	}
	f := &handoverFixture{h: h}
	f.architectA = h.Session(project, "architect-a")
	f.architectB = h.Session(project, "architect-b")
	f.engineer1 = h.Session(project, "engineer-1")
	f.engineer2 = h.Session(project, "engineer-2")
	f.engineer3 = h.Session(project, "engineer-3")
	f.engineer4 = h.Session(project, "engineer-4")
	f.engineer5 = h.Session(project, "engineer-5")
	landed := map[string]any{"commit": commit}

	f.task = createItems(t, f.architectA, []map[string]any{{"kind": "task", "title": "Hand-over task"}}).Items[0].ID
	parent := strconv.FormatInt(f.task, 10)
	units := createItems(t, f.architectA, []map[string]any{
		{"kind": "unit", "title": "Landed unit of the hand-over task", "parent": parent},
		{"kind": "unit", "title": "Active unit of the hand-over task", "parent": parent},
	})
	f.landedUnit, f.activeUnit = units.Items[0].ID, units.Items[1].ID
	dispatchUnits(t, f.architectA, []int64{f.landedUnit, f.activeUnit}, "engineer-1")
	recordEvents(t, f.engineer1, "started", []int64{f.landedUnit, f.activeUnit}, nil)
	recordEvents(t, f.architectA, "landed", []int64{f.landedUnit}, landed)

	f.reviewUnit = createUnit(t, f.architectB, "Review requested from architect-a")
	dispatchUnits(t, f.architectB, []int64{f.reviewUnit}, "architect-a")

	f.answerWait = startAnswerWait(t, f.architectA, "engineer-1")
	for _, question := range []string{"First question of architect-a", "Second question of architect-a"} {
		resolvePending(t, f.engineer1, raisePending(t, f.architectA, question, 0))
	}
	resolvePending(t, f.engineer1, raisePending(t, f.architectA, "Question on the review unit", f.reviewUnit))
	f.openPending = raisePending(t, f.architectA, "Open question of architect-a", 0)

	engineer2Units := createItems(t, f.architectB, []map[string]any{
		{"kind": "unit", "title": "Active unit of engineer-2"},
		{"kind": "unit", "title": "Landed unit of engineer-2"},
	})
	f.engineer2Active, f.engineer2Landed = engineer2Units.Items[0].ID, engineer2Units.Items[1].ID
	dispatchUnits(t, f.architectB, []int64{f.engineer2Active, f.engineer2Landed}, "engineer-2")
	recordEvents(t, f.engineer2, "started", []int64{f.engineer2Active, f.engineer2Landed}, nil)
	recordEvents(t, f.architectB, "landed", []int64{f.engineer2Landed}, landed)

	f.engineer4Landed = createUnit(t, f.architectB, "Landed unit of engineer-4")
	dispatchUnits(t, f.architectB, []int64{f.engineer4Landed}, "engineer-4")
	recordEvents(t, f.engineer4, "started", []int64{f.engineer4Landed}, nil)
	recordEvents(t, f.architectB, "landed", []int64{f.engineer4Landed}, landed)

	f.engineer5Active = createUnit(t, f.architectB, "Active unit of engineer-5")
	dispatchUnits(t, f.architectB, []int64{f.engineer5Active}, "engineer-5")
	recordEvents(t, f.engineer5, "started", []int64{f.engineer5Active}, nil)
	h.Settle()

	b := listNotices(t, f.architectB, nil)
	if len(b.Notifications) != 1 || b.Last == nil {
		t.Fatalf("architect-b notifications = %+v, want only the one shared with architect-a", b)
	}
	f.architectBLast = *b.Last

	// A query without after leaves the read position where it is, so the three stay unread.
	a := listNotices(t, f.architectA, nil)
	if len(a.Notifications) != 3 {
		t.Fatalf("architect-a notifications = %+v, want three", a.Notifications)
	}
	for i, notice := range a.Notifications {
		want := []string{"architect-a"}
		if i == 2 {
			want = []string{"architect-a", "architect-b"}
		}
		if notice.Event != "pending-resolved" || !slices.Equal(slices.Sorted(slices.Values(notice.Recipients)), want) {
			t.Fatalf("architect-a notification %d = %+v, want pending-resolved for %v", i, notice, want)
		}
	}
	if a.Notifications[2].Number != f.architectBLast {
		t.Fatalf("shared notification number = %d, want architect-b's last %d", a.Notifications[2].Number, f.architectBLast)
	}
	f.architectANotices = a.Notifications
	return f
}

func (f *handoverFixture) refuseNotOffline(t *testing.T) {
	problem := callProblem(t, f.engineer1, "session.handover",
		map[string]any{"from": "architect-a", "to": "architect-b"}, http.StatusConflict, "invalid-state")
	requireDetailContains(t, problem, "architect-a", "not marked offline", "cannot be skipped")
	if row := requireSession(t, f.h, "architect-a", 0); !row.RetiredAt.IsZero() {
		t.Fatalf("architect-a retired at %v after a refused hand-over", row.RetiredAt)
	}
	if show := showItem(t, f.architectB, f.task); !equalString(show.Item.Owner, "architect-a") {
		t.Fatalf("task owner = %v after a refused hand-over, want architect-a", show.Item.Owner)
	}
}

func (f *handoverFixture) handOverArchitect(t *testing.T) {
	markOffline(t, f.h, "architect-a")
	r := callOK(t, f.engineer1, "session.handover", map[string]any{"from": "architect-a", "to": "architect-b"})
	var out handoverResponse
	decodeStrict(t, r.Body, &out)
	now := f.h.Clock().Now()
	if !out.RetiredAt.Equal(now) {
		t.Fatalf("retired_at = %v, want %v", out.RetiredAt, now)
	}
	out.RetiredAt = time.Time{}
	want := handoverResponse{
		From: "architect-a", To: "architect-b", By: "engineer-1",
		Owned: 3, Assigned: 1, Waits: 1, WaitsEnded: 0, Pending: 1, Notifications: 2,
	}
	if out != want {
		t.Fatalf("session.handover = %+v, want %+v", out, want)
	}

	retired := requireSession(t, f.h, "architect-a", 0)
	receiver := requireSession(t, f.h, "architect-b", 0)
	caller := requireSession(t, f.h, "engineer-1", 0)
	if !retired.RetiredAt.Equal(now) || retired.HandedOverTo != receiver.ID || retired.RetiredBy != caller.ID {
		t.Fatalf("architect-a record = %+v, want retired at %v by %d and handed over to %d", retired, now, caller.ID, receiver.ID)
	}
	if retired.PeersAddress != "" {
		t.Fatalf("architect-a peers address = %q, want cleared", retired.PeersAddress)
	}
}

func (f *handoverFixture) checkLedgerAfterHandover(t *testing.T) {
	task := showItem(t, f.architectB, f.task)
	if !equalString(task.Item.Owner, "architect-b") {
		t.Fatalf("task owner = %v, want architect-b", task.Item.Owner)
	}
	requireEventsBy(t, "task", task.Events, "architect-a")

	for _, id := range []int64{f.landedUnit, f.activeUnit} {
		unit := showItem(t, f.architectB, id)
		requireOwnerAssignee(t, unit.Item, "architect-b", "engineer-1")
		dispatched := eventsBy(unit.Events, "dispatched")
		if len(dispatched) != 1 || dispatched[0].By != "architect-a" || !equalString(dispatched[0].Assignee, "engineer-1") {
			t.Fatalf("unit %d dispatches = %+v, want only architect-a's dispatch to engineer-1", id, dispatched)
		}
	}

	review := showItem(t, f.architectB, f.reviewUnit)
	requireOwnerAssignee(t, review.Item, "architect-b", "architect-b")
	dispatched := eventsBy(review.Events, "dispatched")
	if len(dispatched) != 2 ||
		dispatched[0].By != "architect-b" || !equalString(dispatched[0].Assignee, "architect-a") ||
		dispatched[1].By != "service" || !equalString(dispatched[1].Assignee, "architect-b") {
		t.Fatalf("review unit dispatches = %+v, want architect-b's dispatch to architect-a, then the service's to architect-b", dispatched)
	}
	if want := "Handed over from architect-a to architect-b by engineer-1"; dispatched[1].Note != want {
		t.Fatalf("service dispatch note = %q, want %q", dispatched[1].Note, want)
	}

	show := showProject(t, f.architectB)
	var pending *pendingWire
	for i := range show.Pendings {
		if show.Pendings[i].ID == f.openPending {
			pending = &show.Pendings[i]
		}
	}
	if pending == nil || pending.By != "architect-a" || pending.Resolution != nil {
		t.Fatalf("open pending %d = %+v, want it unresolved and raised by architect-a", f.openPending, pending)
	}
	var wait *handoverWaitWire
	for _, raw := range show.Waits {
		var candidate handoverWaitWire
		decodeJSON(t, raw, &candidate)
		if candidate.ID == f.answerWait.ID {
			wait = &candidate
		}
	}
	if wait == nil || wait.StartedBy != "architect-b" || !equalString(wait.WaitedSession, "engineer-1") ||
		!wait.StartedAt.Equal(f.answerWait.StartedAt) || wait.EndedAt != nil {
		t.Fatalf("answer wait = %+v, want the open wait %d on engineer-1 recorded by architect-b since %v",
			wait, f.answerWait.ID, f.answerWait.StartedAt)
	}
}

func (f *handoverFixture) checkRepublished(t *testing.T) {
	page := listNotices(t, f.architectB, &f.architectBLast)
	if page.Reset != nil && *page.Reset {
		t.Fatalf("architect-b query after %d was reset: %+v", f.architectBLast, page)
	}
	if len(page.Notifications) != 2 || page.Last == nil {
		t.Fatalf("architect-b notifications after %d = %+v, want the two republished ones", f.architectBLast, page.Notifications)
	}
	previous := f.architectANotices[len(f.architectANotices)-1].Number
	for i, got := range page.Notifications {
		original := f.architectANotices[i]
		if got.Number <= previous {
			t.Fatalf("republished notification %d number = %d, want above %d", i, got.Number, previous)
		}
		previous = got.Number
		if got.HandedOver == nil || got.HandedOver.From != "architect-a" || got.HandedOver.Number != original.Number {
			t.Fatalf("republished notification %d handed_over = %+v, want architect-a's %d", i, got.HandedOver, original.Number)
		}
		if !got.At.Equal(original.At) || got.Event != original.Event || got.Text != original.Text ||
			!sameOptionalString(got.Project, original.Project) || !sameNoticeItem(got.Item, original.Item) {
			t.Fatalf("republished notification %d = %+v, want the content of %+v", i, got, original)
		}
		if !slices.Equal(got.Recipients, []string{"architect-b"}) {
			t.Fatalf("republished notification %d recipients = %v, want only architect-b", i, got.Recipients)
		}
	}
	f.architectBLast = *page.Last
}

func (f *handoverFixture) checkRetiredIdentity(t *testing.T) {
	problem := callProblem(t, f.architectA, "notify.events", nil, http.StatusGone, "taken-over")
	requireDetailContains(t, problem, "architect-b")

	fresh := f.h.Connect("handover-fresh-key-architect-a")
	defer fresh.Exit()
	problem = callProblem(t, fresh, "session.register",
		registerArgs("architect-a", project, repoDir(f.h, project), true), http.StatusConflict, "name-in-use")
	requireDetailContains(t, problem, "architect-a", "retired")
}

func (f *handoverFixture) checkRedirects(t *testing.T) {
	active := strconv.FormatInt(f.activeUnit, 10)
	for _, tc := range []struct {
		session *testkit.FakeSession
		tool    string
		args    map[string]any
	}{
		{f.architectB, "ledger.update", map[string]any{"item": active, "owner": "architect-a"}},
		{f.architectB, "ledger.record", map[string]any{"items": []string{active}, "event": "dispatched", "assignee": "architect-a"}},
		{f.engineer1, "ledger.start_wait", map[string]any{"kind": "answer", "waited_session": "architect-a", "reason": "Waiting for the retired architect"}},
	} {
		problem := callProblem(t, tc.session, tc.tool, tc.args, http.StatusConflict, "invalid-state")
		requireDetailContains(t, problem, "architect-a")
	}
	requireOwnerAssignee(t, showItem(t, f.architectB, f.activeUnit).Item, "architect-b", "engineer-1")

	resolvePending(t, f.engineer1, f.openPending)
	f.h.Settle()
	page := listNotices(t, f.architectB, &f.architectBLast)
	if len(page.Notifications) != 1 || page.Last == nil {
		t.Fatalf("architect-b notifications after resolving architect-a's pending item = %+v, want one", page.Notifications)
	}
	notice := page.Notifications[0]
	if notice.Event != "pending-resolved" || !slices.Equal(notice.Recipients, []string{"architect-b"}) || notice.HandedOver != nil {
		t.Fatalf("pending-resolved notification = %+v, want a new one for architect-b only", notice)
	}
	f.architectBLast = *page.Last

	names := dashboardSessionNames(t, f.h)
	if slices.Contains(names, "architect-a") || !slices.Contains(names, "architect-b") {
		t.Fatalf("Dashboard sessions = %v, want architect-b and not the retired architect-a", names)
	}
}

func (f *handoverFixture) handOverEngineer(t *testing.T) {
	runReconcileRound(f.h)
	before := listAnomalies(t, f.architectB)
	redirected := false
	for _, anomaly := range before {
		if slices.Contains(anomaly.Recipients, "architect-a") {
			t.Fatalf("anomaly %+v lists the retired architect-a", anomaly)
		}
		if anomaly.Kind == "content-incorrect" && anomaly.Item != nil && anomaly.Item.ID == f.activeUnit {
			if !slices.Equal(anomaly.Recipients, []string{"architect-b"}) {
				t.Fatalf("content anomaly on architect-a's dispatch = %+v, want it redirected to architect-b only", anomaly)
			}
			redirected = true
		}
	}
	if !redirected {
		t.Fatalf("anomalies = %+v, want a content anomaly on unit %d recorded by architect-a", before, f.activeUnit)
	}

	units := []int64{f.engineer2Active, f.engineer2Landed}
	statuses := map[int64]string{f.engineer2Active: "In progress", f.engineer2Landed: "Landed"}
	for _, id := range units {
		if got := showItem(t, f.architectB, id).Item.Status; got != statuses[id] {
			t.Fatalf("unit %d status = %q before the hand-over, want %q", id, got, statuses[id])
		}
	}
	unread := len(listNotices(t, f.engineer2, nil).Notifications)
	markOffline(t, f.h, "engineer-2")
	r := callOK(t, f.architectB, "session.handover", map[string]any{"from": "engineer-2", "to": "engineer-3"})
	var out handoverResponse
	decodeStrict(t, r.Body, &out)
	out.RetiredAt = time.Time{}
	want := handoverResponse{From: "engineer-2", To: "engineer-3", By: "architect-b", Assigned: 2, Notifications: unread}
	if out != want {
		t.Fatalf("session.handover = %+v, want %+v", out, want)
	}
	for _, id := range units {
		unit := showItem(t, f.architectB, id)
		requireOwnerAssignee(t, unit.Item, "architect-b", "engineer-3")
		if unit.Item.Status != statuses[id] {
			t.Fatalf("unit %d status = %q after the hand-over, want %q", id, unit.Item.Status, statuses[id])
		}
		dispatched := eventsBy(unit.Events, "dispatched")
		if len(dispatched) != 2 ||
			dispatched[0].By != "architect-b" || !equalString(dispatched[0].Assignee, "engineer-2") ||
			dispatched[1].By != "service" || !equalString(dispatched[1].Assignee, "engineer-3") {
			t.Fatalf("unit %d dispatches = %+v, want architect-b's dispatch to engineer-2, then the service's to engineer-3", id, dispatched)
		}
		if want := "Handed over from engineer-2 to engineer-3 by architect-b"; dispatched[1].Note != want {
			t.Fatalf("unit %d service dispatch note = %q, want %q", id, dispatched[1].Note, want)
		}
	}

	runReconcileRound(f.h)
	seen := make(map[int64]bool, len(before))
	for _, anomaly := range before {
		seen[anomaly.ID] = true
	}
	for _, anomaly := range listAnomalies(t, f.architectB) {
		switch anomaly.Kind {
		case "previous-mismatch", "overdue", "content-incorrect":
			if !seen[anomaly.ID] {
				t.Fatalf("hand-over raised anomaly %+v", anomaly)
			}
		}
	}
}

func (f *handoverFixture) retireWithoutHandover(t *testing.T) {
	names := dashboardSessionNames(t, f.h)
	if !slices.Contains(names, "engineer-4") || !slices.Contains(names, "engineer-5") {
		t.Fatalf("Dashboard sessions = %v, want engineer-4 and engineer-5 before retiring", names)
	}
	unread := len(listNotices(t, f.engineer4, nil).Notifications)
	markOffline(t, f.h, "engineer-4")
	markOffline(t, f.h, "engineer-5")

	r := callOK(t, f.architectB, "session.retire", map[string]any{"name": "engineer-4"})
	var out retireResponse
	decodeStrict(t, r.Body, &out)
	now := f.h.Clock().Now()
	if !out.RetiredAt.Equal(now) {
		t.Fatalf("retired_at = %v, want %v", out.RetiredAt, now)
	}
	out.RetiredAt = time.Time{}
	if want := (retireResponse{Name: "engineer-4", By: "architect-b", Ended: 1, Unread: unread}); out != want {
		t.Fatalf("session.retire = %+v, want %+v", out, want)
	}
	retired := requireSession(t, f.h, "engineer-4", 0)
	caller := requireSession(t, f.h, "architect-b", 0)
	if !retired.RetiredAt.Equal(now) || retired.RetiredBy != caller.ID || retired.HandedOverTo != 0 {
		t.Fatalf("engineer-4 record = %+v, want retired at %v by %d without a hand-over", retired, now, caller.ID)
	}
	requireOwnerAssignee(t, showItem(t, f.architectB, f.engineer4Landed).Item, "architect-b", "engineer-4")
	if names := dashboardSessionNames(t, f.h); slices.Contains(names, "engineer-4") {
		t.Fatalf("Dashboard sessions = %v, want no retired engineer-4", names)
	}

	problem := callProblem(t, f.architectB, "session.retire", map[string]any{"name": "engineer-5"}, http.StatusConflict, "invalid-state")
	requireDetailContains(t, problem, "engineer-5", "hand it over")
	if row := requireSession(t, f.h, "engineer-5", 0); !row.RetiredAt.IsZero() {
		t.Fatalf("engineer-5 retired at %v after a refused retirement", row.RetiredAt)
	}
	requireOwnerAssignee(t, showItem(t, f.architectB, f.engineer5Active).Item, "architect-b", "engineer-5")
	if names := dashboardSessionNames(t, f.h); !slices.Contains(names, "engineer-5") {
		t.Fatalf("Dashboard sessions = %v, want engineer-5 after a refused retirement", names)
	}
}

func markOffline(t *testing.T, h *testkit.Harness, name string) {
	t.Helper()
	result := h.DB().Exec(`UPDATE sessions SET offline_since = ? WHERE name = ?`, h.Clock().Now().UTC(), name)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("marking %q offline: %d rows, %v", name, result.RowsAffected, result.Error)
	}
}

func runReconcileRound(h *testkit.Harness) {
	h.Elapse(h.Config().Reconcile.Interval)
}

func raisePending(t *testing.T, s *testkit.FakeSession, question string, item int64) int64 {
	t.Helper()
	args := map[string]any{"kind": "decision", "question": question, "context": "Raised in the hand-over scenario"}
	if item != 0 {
		args["item"] = strconv.FormatInt(item, 10)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	decodeStrict(t, callOK(t, s, "ledger.raise", args).Body, &out)
	return out.ID
}

func resolvePending(t *testing.T, s *testkit.FakeSession, id int64) {
	t.Helper()
	callOK(t, s, "ledger.resolve", map[string]any{"pending": id, "resolution": "Resolved by the user"})
}

func startAnswerWait(t *testing.T, s *testkit.FakeSession, waited string) handoverWaitWire {
	t.Helper()
	r := callOK(t, s, "ledger.start_wait", map[string]any{
		"kind": "answer", "waited_session": waited, "reason": "Waiting for " + waited + " to confirm the schema",
	})
	var out struct {
		Wait handoverWaitWire `json:"wait"`
	}
	decodeJSON(t, r.Body, &out)
	if out.Wait.ID == 0 {
		t.Fatalf("ledger.start_wait returned no wait: %s", r.Body)
	}
	return out.Wait
}

func listAnomalies(t *testing.T, s *testkit.FakeSession) []handoverAnomalyWire {
	t.Helper()
	var out struct {
		Anomalies []handoverAnomalyWire `json:"anomalies"`
	}
	decodeJSON(t, callOK(t, s, "reconcile.list", nil).Body, &out)
	return out.Anomalies
}

func dashboardSessionNames(t *testing.T, h *testkit.Harness) []string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.URL()+"/api/v1/dashboard", nil)
	if err != nil {
		t.Fatalf("building the Dashboard request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/dashboard: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("closing the Dashboard response: %v", closeErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/dashboard = %d, %v: %s", resp.StatusCode, err, body)
	}
	var data struct {
		Sessions []struct {
			Name string `json:"name"`
		} `json:"sessions"`
	}
	decodeJSON(t, body, &data)
	names := make([]string, len(data.Sessions))
	for i, s := range data.Sessions {
		names[i] = s.Name
	}
	return names
}

func requireEventsBy(t *testing.T, what string, events []eventWire, by string) {
	t.Helper()
	if len(events) == 0 {
		t.Fatalf("%s has no events", what)
	}
	for _, e := range events {
		if e.By != by {
			t.Fatalf("%s event %+v recorded by %q, want %q", what, e, e.By, by)
		}
	}
}

func decodeJSON(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
}

func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameNoticeItem(a, b *noticeItemWire) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID
}
