package evals

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
)

type sessionExitPending struct {
	ID         int64           `json:"id"`
	Item       json.RawMessage `json:"item"`
	Kind       string          `json:"kind"`
	Context    string          `json:"context"`
	Options    []string        `json:"options"`
	By         string          `json:"by"`
	Resolution *string         `json:"resolution"`
	Session    string          `json:"session"`
}

func newSessionExitWorld(t *testing.T) *World {
	t.Helper()
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleArchitect}, RunConfig{Suffix: "k7f2"})
	w.Project(DefaultProject)
	return w
}

const sessionExitOtherProject = "acme/other"

func sessionExitRegister(t *testing.T, w *World, name string) *testkit.FakeSession {
	t.Helper()
	return sessionExitRegisterIn(t, w, name, DefaultProject, "")
}

func sessionExitRegisterIn(t *testing.T, w *World, name, project, peersAddress string) *testkit.FakeSession {
	t.Helper()
	s := w.FakeSession(name)
	args := map[string]any{
		"name":      w.Name(name),
		"project":   project,
		"directory": w.Repo(project).Path(),
	}
	if peersAddress != "" {
		args["peers_address"] = peersAddress
	}
	s.Do(t, "session.register", args, nil)
	return s
}

func sessionExitCreate(t *testing.T, s *testkit.FakeSession, items ...map[string]any) []int64 {
	t.Helper()
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	s.Do(t, "ledger.create", map[string]any{"items": items}, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	ids := make([]int64, len(out.Items))
	for i, item := range out.Items {
		ids[i] = item.ID
	}
	return ids
}

func sessionExitRecord(t *testing.T, s *testkit.FakeSession, event string, id int64, extra map[string]any) {
	t.Helper()
	args := map[string]any{"items": []string{strconv.FormatInt(id, 10)}, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	s.Do(t, "ledger.record", args, nil)
}

func sessionExitPendings(t *testing.T, s *testkit.FakeSession) []sessionExitPending {
	t.Helper()
	var out struct {
		Pendings []sessionExitPending `json:"pendings"`
	}
	s.Do(t, "ledger.show", nil, &out)
	return out.Pendings
}

func sessionExitShowPending(t *testing.T, s *testkit.FakeSession, id int64) sessionExitPending {
	t.Helper()
	pendings := sessionExitPendings(t, s)
	i := slices.IndexFunc(pendings, func(p sessionExitPending) bool { return p.ID == id })
	if i < 0 {
		t.Fatalf("ledger.show pendings = %+v, want pending %d", pendings, id)
	}
	return pendings[i]
}

// TestSessionExitQuestionAndHandOver checks that a question raised about a
// session marked offline wakes the ledger subscribers and is shown to other
// sessions as a service question with the hand-over and retirement options,
// and that the offline state lets another session hand the session's work over
// to a third one.
func TestSessionExitQuestionAndHandOver(t *testing.T) {
	w := newSessionExitWorld(t)
	architectB := sessionExitRegister(t, w, "architect-b")
	architectA := sessionExitRegister(t, w, "architect-a")
	engineer1 := sessionExitRegister(t, w, "engineer-1")

	task := sessionExitCreate(t, architectB, map[string]any{"kind": "task", "title": "Offline task"})[0]
	unit := sessionExitCreate(t, architectB, map[string]any{"kind": "unit", "title": "Active unit", "parent": strconv.FormatInt(task, 10)})[0]
	sessionExitRecord(t, architectB, "dispatched", unit, map[string]any{"assignee": w.Name("engineer-1")})
	sessionExitRecord(t, engineer1, "started", unit, nil)
	review := sessionExitCreate(t, architectA, map[string]any{"kind": "unit", "title": "Review unit"})[0]
	sessionExitRecord(t, architectA, "dispatched", review, map[string]any{"assignee": w.Name("architect-b")})
	sessionExitRecord(t, architectB, "started", review, nil)

	woken := testkit.Resolve[ledger.Service](w.h).Subscribe()
	w.h.Settle()
	select {
	case <-woken:
	default:
	}
	w.MarkSessionOffline("architect-b")
	id := w.AskAboutSession("architect-b", "architect-a", "engineer-1")
	select {
	case <-woken:
	default:
		t.Fatal("AskAboutSession returned without waking the ledger subscribers")
	}

	got := sessionExitShowPending(t, engineer1, id)
	if got.By != "service" || got.Session != w.Name("architect-b") || got.Kind != "decision" || got.Resolution != nil || string(got.Item) != "null" {
		t.Fatalf("question = %+v, want an unresolved decision without an item by service about %s", got, w.Name("architect-b"))
	}
	wantOptions := []string{
		"It will come back",
		"It will not come back; hand its work over to " + w.Name("architect-a"),
		"It will not come back; hand its work over to " + w.Name("engineer-1"),
		"It will not come back; retire it without a hand-over",
	}
	if !slices.Equal(got.Options, wantOptions) {
		t.Fatalf("question options = %q, want %q", got.Options, wantOptions)
	}
	for _, want := range []string{"Open items it owns: 2 (Offline task; Active unit)", "Open units assigned to it: 1 (Review unit)", "Peers address: unreachable: it has no saved peers address"} {
		if !strings.Contains(got.Context, want) {
			t.Fatalf("question context = %q, want it to contain %q", got.Context, want)
		}
	}
	if again := w.AskAboutSession("architect-b", "architect-a", "engineer-1"); again != id {
		t.Fatalf("second AskAboutSession = %d, want the open question %d", again, id)
	}

	var out struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Owned    int    `json:"owned"`
		Assigned int    `json:"assigned"`
	}
	engineer1.Do(t, "session.handover", map[string]any{"from": w.Name("architect-b"), "to": w.Name("architect-a")}, &out)
	if out.From != w.Name("architect-b") || out.To != w.Name("architect-a") || out.Owned != 2 || out.Assigned != 1 {
		t.Fatalf("session.handover = %+v, want architect-b handed to architect-a with owned 2 and assigned 1", out)
	}
	if err := w.markSessionOffline("architect-b"); err == nil {
		t.Fatal("markSessionOffline accepted a retired session")
	}
}

// TestSessionExitRetireAfterQuestion checks that a session marked offline and
// asked about can be retired when it holds only ended items, that the
// retirement is refused while it holds a unit in progress, and that the
// question reports a saved peers address as unknown.
func TestSessionExitRetireAfterQuestion(t *testing.T) {
	w := newSessionExitWorld(t)
	commit := w.Repo(DefaultProject).RemoteHeads()["main"]
	architectA := sessionExitRegister(t, w, "architect-a")
	engineer2 := sessionExitRegister(t, w, "engineer-2")
	engineer3 := sessionExitRegisterIn(t, w, "engineer-3", DefaultProject, "engineer-3@host#k7f2")

	units := sessionExitCreate(t, architectA,
		map[string]any{"kind": "unit", "title": "Landed unit"},
		map[string]any{"kind": "unit", "title": "Active unit"})
	sessionExitRecord(t, architectA, "dispatched", units[0], map[string]any{"assignee": w.Name("engineer-2")})
	sessionExitRecord(t, architectA, "dispatched", units[1], map[string]any{"assignee": w.Name("engineer-3")})
	sessionExitRecord(t, engineer2, "started", units[0], nil)
	sessionExitRecord(t, engineer3, "started", units[1], nil)
	sessionExitRecord(t, architectA, "landed", units[0], map[string]any{"commit": commit})

	w.MarkSessionOffline("engineer-2")
	w.AskAboutSession("engineer-2", "architect-a")
	architectA.Do(t, "session.retire", map[string]any{"name": w.Name("engineer-2")}, nil)

	w.MarkSessionOffline("engineer-3")
	asked := sessionExitShowPending(t, architectA, w.AskAboutSession("engineer-3", "architect-a"))
	if want := "Peers address: unknown: peers is not enabled for the service"; !strings.Contains(asked.Context, want) {
		t.Fatalf("question context = %q, want it to contain %q", asked.Context, want)
	}
	r := architectA.Call("session.retire", map[string]any{"name": w.Name("engineer-3")})
	if r.Err != nil || r.Status != http.StatusConflict || r.Code != "invalid-state" {
		t.Fatalf("session.retire of engineer-3 = status %d code %q err %v body %s, want invalid-state", r.Status, r.Code, r.Err, r.Body)
	}
}

// TestSessionExitFixtureRefuses checks that asking about a session that is not
// marked offline or offering a candidate the service would not offer, and
// marking offline a name kept online or never registered, return errors
// without raising a question.
func TestSessionExitFixtureRefuses(t *testing.T) {
	w := newSessionExitWorld(t)
	architectA := sessionExitRegister(t, w, "architect-a")
	for _, name := range []string{"engineer-1", "architect-b", "engineer-2", "engineer-3"} {
		sessionExitRegister(t, w, name)
	}
	w.Project(sessionExitOtherProject)
	sessionExitRegisterIn(t, w, "engineer-4", sessionExitOtherProject, "")
	for _, name := range []string{"architect-b", "engineer-2", "engineer-3"} {
		w.MarkSessionOffline(name)
	}
	architectA.Do(t, "session.retire", map[string]any{"name": w.Name("engineer-3")}, nil)

	if _, err := w.askAboutSession("engineer-1", []string{"architect-a"}); err == nil {
		t.Error("askAboutSession accepted a session not marked offline")
	}
	for _, tc := range []struct{ candidate, why string }{
		{"architect-z", "was never registered"},
		{"engineer-2", "is marked offline"},
		{"engineer-3", "is retired"},
		{"engineer-4", "has another default project"},
	} {
		if _, err := w.askAboutSession("architect-b", []string{"architect-a", tc.candidate}); err == nil {
			t.Errorf("askAboutSession accepted candidate %s, which %s", tc.candidate, tc.why)
		}
	}
	if pendings := sessionExitPendings(t, architectA); len(pendings) != 0 {
		t.Fatalf("ledger.show pendings = %+v after refused questions, want none", pendings)
	}
	w.KeepNameInUse("engineer-1")
	if err := w.markSessionOffline("engineer-1"); err == nil {
		t.Fatal("markSessionOffline accepted a name kept online")
	}
	if err := w.markSessionOffline("engineer-9"); err == nil {
		t.Fatal("markSessionOffline accepted a name that was never registered")
	}
}
