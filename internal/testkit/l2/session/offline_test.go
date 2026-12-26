package session

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	sessionpkg "github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	offlineAfter           = 30 * time.Minute
	offlineStep            = 10 * time.Minute
	offlineEngineerKey     = "offline-engineer-1-key"
	offlineEngineerAddress = "engineer-1@local#offline"
	offlineIdleAddress     = "engineer-3@local#offline"
	offlineComeBack        = "It will come back"
	offlineHandOver        = "It will not come back; hand its work over to "
	offlineRetire          = "It will not come back; retire it without a hand-over"
)

var offlineUnreadLine = regexp.MustCompile(`(?m)^- Unread notifications: \d+$`)

type offlinePendingWire struct {
	pendingWire
	Session *string `json:"session"`
}

type offlineShowResponse struct {
	showResponse
	Pendings []offlinePendingWire `json:"pendings"`
}

type offlineDashboardSession map[string]json.RawMessage

// TestOfflineSessionQuestion checks, through MCP and the Dashboard API, that a
// session is marked offline, asked about once per stretch of offline time and
// cleared when it returns, and that a session holding only an ended unit, whose
// peers address is not in the topic, is asked with the address unreachable and
// the retire-only option.
func TestOfflineSessionQuestion(t *testing.T) {
	fake := &testkit.FakePeers{}
	h := startOfflineHarness(t, testkit.WithPeers(fake))
	dir := repoDir(h, project)

	architect := h.Connect("offline-architect-a-key")
	registerGood(t, architect, "architect-a", project, dir, false)
	engineer := h.Connect(offlineEngineerKey)
	args := registerArgs("engineer-1", project, dir, false)
	args["peers_address"] = offlineEngineerAddress
	callOK(t, engineer, "session.register", args)
	idle := h.Connect("offline-engineer-3-key")
	idleArgs := registerArgs("engineer-3", project, dir, false)
	idleArgs["peers_address"] = offlineIdleAddress
	callOK(t, idle, "session.register", idleArgs)
	withdrawn := createUnit(t, idle, "withdrawn unit")
	recordEvents(t, idle, "withdrawn", []int64{withdrawn}, map[string]any{"note": "no longer needed"})
	fake.SetMembers(offlineEngineerAddress)
	fake.SetRegistered(true)

	unit := createUnit(t, architect, "offline unit")
	dispatchUnits(t, architect, []int64{unit}, "engineer-1")
	recordEvents(t, engineer, "started", []int64{unit}, nil)
	if status := showItem(t, architect, unit).Item.Status; status != "In progress" {
		t.Fatalf("unit %d status = %q, want In progress", unit, status)
	}
	lastCall := h.Clock().Now()

	elapseActive(t, h, offlineAfter-time.Minute, architect)
	requireOnline(t, h, "engineer-1")
	if asked := offlineQuestions(t, architect, "engineer-1"); len(asked) != 0 {
		t.Fatalf("questions about engineer-1 after 29 minutes = %+v, want none", asked)
	}
	elapseActive(t, h, time.Minute, architect)
	offlineSince := lastCall.Add(offlineAfter)
	requireOffline(t, h, "engineer-1", offlineSince, lastCall)

	elapseActive(t, h, time.Minute, architect)
	asked := offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 1 {
		t.Fatalf("questions about engineer-1 = %+v, want one", asked)
	}
	first := asked[0]
	requireOfflineQuestion(t, first, "engineer-1", lastCall, offlineSince)
	requireUnresolved(t, first)
	for _, want := range []string{
		"Open units assigned to it: 1 (offline unit)",
		"Open items it owns: 0",
		"- architect-a: owner of 1 open item, assignee of 0 open units",
	} {
		if !strings.Contains(first.Context, want) {
			t.Fatalf("question context %q does not contain %q", first.Context, want)
		}
	}
	if !strings.Contains(first.Context, "Peers address: reachable") ||
		!strings.Contains(first.Context, "the process may only be stuck") {
		t.Fatalf("question context %q does not say the peers address is reachable and the process may only be stuck", first.Context)
	}
	wantOptions := []string{offlineComeBack, offlineHandOver + "architect-a", offlineRetire}
	if !slices.Equal(first.Options, wantOptions) {
		t.Fatalf("question options = %q, want %q", first.Options, wantOptions)
	}
	idleAsked := offlineQuestions(t, architect, "engineer-3")
	if len(idleAsked) != 1 {
		t.Fatalf("questions about engineer-3 = %+v, want one", idleAsked)
	}
	requireOfflineQuestion(t, idleAsked[0], "engineer-3", lastCall, offlineSince)
	for _, want := range []string{
		"Open items it owns: 0",
		"Open units assigned to it: 0",
		"Peers address: unreachable: its saved peers address is not in the dedicated topic",
	} {
		if !strings.Contains(idleAsked[0].Context, want) {
			t.Fatalf("engineer-3 question context %q does not contain %q", idleAsked[0].Context, want)
		}
	}
	if strings.Contains(idleAsked[0].Context, offlineIdleAddress) {
		t.Fatalf("engineer-3 question context %q contains its peers address", idleAsked[0].Context)
	}
	if !slices.Equal(idleAsked[0].Options, wantOptions) {
		t.Fatalf("engineer-3 question options = %q, want %q", idleAsked[0].Options, wantOptions)
	}

	sessions := offlineDashboardSessions(t, h)
	requireDashboardTime(t, sessions, "engineer-1", "offline_since", offlineSince)
	requireDashboardTime(t, sessions, "engineer-1", "last_call_at", lastCall)
	requireDashboardTime(t, sessions, "architect-a", "offline_since", time.Time{})
	requireDashboardUnit(t, sessions, "engineer-1", unit)

	h.Restart()
	fake.SetRegistered(true)
	elapseRounds(t, h, 3, architect)
	requireOffline(t, h, "engineer-1", offlineSince, lastCall)
	asked = offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 1 || asked[0].ID != first.ID {
		t.Fatalf("questions about engineer-1 after restart = %+v, want only question %d", asked, first.ID)
	}
	requireUnresolved(t, asked[0])
	requireDashboardTime(t, offlineDashboardSessions(t, h), "engineer-1", "offline_since", offlineSince)

	backAt := returnOnline(t, h, engineer, "engineer-1")
	elapseActive(t, h, time.Minute, architect)
	asked = offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 1 || asked[0].ID != first.ID {
		t.Fatalf("questions about engineer-1 after its return = %+v, want only question %d", asked, first.ID)
	}
	requireResolved(t, asked[0], "service", localRFC3339(backAt))
	if !strings.Contains(*asked[0].Resolution, "engineer-1 called devflow again") {
		t.Fatalf("question resolution = %q, want it to say engineer-1 called devflow again", *asked[0].Resolution)
	}
	requireDashboardTime(t, offlineDashboardSessions(t, h), "engineer-1", "offline_since", time.Time{})

	elapseActive(t, h, offlineAfter, architect)
	secondSince := backAt.Add(offlineAfter)
	requireOffline(t, h, "engineer-1", secondSince, backAt)
	elapseActive(t, h, time.Minute, architect)
	asked = offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 2 || asked[0].ID != first.ID {
		t.Fatalf("questions about engineer-1 after it went offline again = %+v, want question %d and a new one", asked, first.ID)
	}
	second := asked[1]
	requireOfflineQuestion(t, second, "engineer-1", backAt, secondSince)
	requireUnresolved(t, second)

	callOK(t, architect, "ledger.resolve", map[string]any{"pending": second.ID, "resolution": offlineComeBack})
	elapseRounds(t, h, 3, architect)
	requireOffline(t, h, "engineer-1", secondSince, backAt)
	asked = offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 2 || asked[0].ID != first.ID || asked[1].ID != second.ID {
		t.Fatalf("questions about engineer-1 after the answer = %+v, want only questions %d and %d", asked, first.ID, second.ID)
	}
	requireResolved(t, asked[1], "architect-a", offlineComeBack)

	returnedAt := returnOnline(t, h, engineer, "engineer-1")
	elapseActive(t, h, offlineAfter, architect)
	thirdSince := returnedAt.Add(offlineAfter)
	requireOffline(t, h, "engineer-1", thirdSince, returnedAt)
	elapseActive(t, h, time.Minute, architect)
	asked = offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 3 || asked[0].ID != first.ID || asked[1].ID != second.ID {
		t.Fatalf("questions about engineer-1 after it came back and went offline = %+v, want questions %d, %d and a new one",
			asked, first.ID, second.ID)
	}
	requireOfflineQuestion(t, asked[2], "engineer-1", returnedAt, thirdSince)
	requireUnresolved(t, asked[2])
}

// TestOfflineDowntimeNotCounted checks that the time the service is stopped does
// not count as time without calls, that without peers the question gives the
// peers address as unknown, and that an offline session registered more than 7
// days earlier that holds nothing is not asked about.
func TestOfflineDowntimeNotCounted(t *testing.T) {
	h := startOfflineHarness(t)
	dir := repoDir(h, project)
	engineer := h.Connect("offline-engineer-2-key")
	registerGood(t, engineer, "engineer-2", project, dir, false)
	lastCall := h.Clock().Now()

	h.Elapse(25 * time.Minute)
	h.Stop()
	h.Clock().Advance(8 * 24 * time.Hour)
	h.Start()
	restartedAt := h.Clock().Now()
	reader := h.Connect("offline-engineer-3-key")
	args := registerArgs("engineer-3", project, dir, false)
	args["peers_address"] = offlineIdleAddress
	callOK(t, reader, "session.register", args)

	h.Elapse(offlineAfter - time.Minute)
	if got := requireOnline(t, h, "engineer-2"); !got.LastCallAt.Equal(lastCall) {
		t.Fatalf("engineer-2 last call = %v, want %v", got.LastCallAt, lastCall)
	}
	h.Elapse(time.Minute)
	requireOffline(t, h, "engineer-2", restartedAt.Add(offlineAfter), lastCall)
	requireOffline(t, h, "engineer-3", restartedAt.Add(offlineAfter), restartedAt)

	h.Elapse(time.Minute)
	asked := offlineQuestions(t, reader, "engineer-3")
	if len(asked) != 1 {
		t.Fatalf("questions about engineer-3 = %+v, want one", asked)
	}
	requireOfflineQuestion(t, asked[0], "engineer-3", restartedAt, restartedAt.Add(offlineAfter))
	if want := "Peers address: unknown: peers is not enabled for the service"; !strings.Contains(asked[0].Context, want) {
		t.Fatalf("engineer-3 question context %q does not contain %q", asked[0].Context, want)
	}
	const noCandidates = "Sessions that can take over its work (same default project, not retired, not offline): none"
	if !strings.Contains(asked[0].Context, noCandidates) {
		t.Fatalf("engineer-3 question context %q does not contain %q", asked[0].Context, noCandidates)
	}
	if want := []string{offlineComeBack, offlineRetire}; !slices.Equal(asked[0].Options, want) {
		t.Fatalf("engineer-3 question options = %q, want %q", asked[0].Options, want)
	}
	if inactive := offlineQuestions(t, reader, "engineer-2"); len(inactive) != 0 {
		t.Fatalf("questions about engineer-2 = %+v, want none for a session registered 8 days ago that holds nothing", inactive)
	}
}

// TestOfflineAwaitedSessionAsked checks that an offline session registered more
// than 7 days earlier, holding nothing and with no record in the last 7 days, is
// asked about when another session has an open wait for its answer.
func TestOfflineAwaitedSessionAsked(t *testing.T) {
	h := startOfflineHarness(t)
	dir := repoDir(h, project)
	awaited := h.Connect("offline-engineer-2-key")
	registerGood(t, awaited, "engineer-2", project, dir, false)
	lastCall := h.Clock().Now()

	h.Elapse(25 * time.Minute)
	h.Stop()
	h.Clock().Advance(8 * 24 * time.Hour)
	h.Start()
	waiter := h.Connect("offline-engineer-3-key")
	registerGood(t, waiter, "engineer-3", project, dir, false)
	restartedAt := h.Clock().Now()
	callOK(t, waiter, "ledger.start_wait", map[string]any{
		"kind": "answer", "waited_session": "engineer-2", "reason": "Waiting for engineer-2 to answer",
	})

	elapseActive(t, h, offlineAfter, waiter)
	requireOffline(t, h, "engineer-2", restartedAt.Add(offlineAfter), lastCall)
	elapseActive(t, h, time.Minute, waiter)
	asked := offlineQuestions(t, waiter, "engineer-2")
	if len(asked) != 1 {
		t.Fatalf("questions about engineer-2 = %+v, want one for a session others are waiting for", asked)
	}
	q := asked[0]
	if q.Kind != "decision" || q.By != "service" {
		t.Fatalf("question = %+v, want a decision raised by service", q)
	}
	for _, want := range []string{
		"Open waits it recorded: 0",
		"Open waits for its answer: 1",
		"Open items it owns: 0",
		"Open units assigned to it: 0",
	} {
		if !strings.Contains(q.Context, want) {
			t.Fatalf("question context %q does not contain %q", q.Context, want)
		}
	}
}

func startOfflineHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	opts = append([]testkit.Option{testkit.WithConfig(func(c *host.Config) {
		c.Session.OfflineAfter = offlineAfter
		c.External.PollInterval = offlineStep
		c.Reconcile.Interval = offlineStep
	})}, opts...)
	h := testkit.NewHarness(t, opts...)
	h.Start()
	h.Register(project)
	h.Settle()
	return h
}

// elapseActive advances the clock by d while each active session keeps calling the service.
func elapseActive(t *testing.T, h *testkit.Harness, d time.Duration, active ...*testkit.FakeSession) {
	t.Helper()
	for d > 0 {
		step := min(d, offlineStep)
		h.Elapse(step)
		for _, s := range active {
			callOK(t, s, "notify.events", nil)
		}
		d -= step
	}
}

// elapseRounds runs n rounds of the minute-long background work; one longer Elapse runs only one.
func elapseRounds(t *testing.T, h *testkit.Harness, n int, active ...*testkit.FakeSession) {
	t.Helper()
	for range n {
		elapseActive(t, h, time.Minute, active...)
	}
}

func returnOnline(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, name string) time.Time {
	t.Helper()
	callOK(t, s, "notify.events", nil)
	at := h.Clock().Now()
	h.WaitFor(name+" offline mark cleared", func() bool {
		return requireSession(t, h, name, 0).OfflineSince.IsZero()
	})
	if got := requireSession(t, h, name, 0); !got.LastCallAt.Equal(at) {
		t.Fatalf("%s last call after its return = %v, want %v", name, got.LastCallAt, at)
	}
	return at
}

func requireOnline(t *testing.T, h *testkit.Harness, name string) sessionpkg.Session {
	t.Helper()
	got := requireSession(t, h, name, 0)
	if !got.OfflineSince.IsZero() {
		t.Fatalf("%s offline since %v, want not offline", name, got.OfflineSince)
	}
	return got
}

func requireOffline(t *testing.T, h *testkit.Harness, name string, since, lastCall time.Time) {
	t.Helper()
	got := requireSession(t, h, name, 0)
	if !got.OfflineSince.Equal(since) {
		t.Fatalf("%s offline since = %v, want %v", name, got.OfflineSince, since)
	}
	if !got.LastCallAt.Equal(lastCall) {
		t.Fatalf("%s last call = %v, want %v", name, got.LastCallAt, lastCall)
	}
}

func offlineQuestions(t *testing.T, s *testkit.FakeSession, name string) []offlinePendingWire {
	t.Helper()
	r := callOK(t, s, "ledger.show", nil)
	var show offlineShowResponse
	decodeStrict(t, r.Body, &show)
	var out []offlinePendingWire
	for _, pending := range show.Pendings {
		if pending.Session != nil && *pending.Session == name {
			out = append(out, pending)
		}
	}
	return out
}

func requireOfflineQuestion(t *testing.T, q offlinePendingWire, name string, lastCall, since time.Time) {
	t.Helper()
	if q.Kind != "decision" || q.Item != nil || q.By != "service" || q.Recommendation != "" {
		t.Fatalf("question = %+v, want a decision without item, raised by service, without recommendation", q)
	}
	if q.At.Before(since) {
		t.Fatalf("question raised at %v, before %s went offline at %v", q.At, name, since)
	}
	if !strings.Contains(q.Question, "Session "+name+" made no call to devflow for 30 minutes") ||
		!strings.Contains(q.Question, "Will it come back?") {
		t.Fatalf("question text %q does not ask whether %s will come back after 30 minutes", q.Question, name)
	}
	for _, want := range []string{
		"Last successful call: " + localRFC3339(lastCall),
		"Marked offline at: " + localRFC3339(since),
		"Open waits it recorded: 0",
		"Open waits for its answer: 0",
	} {
		if !strings.Contains(q.Context, want) {
			t.Fatalf("question context %q does not contain %q", q.Context, want)
		}
	}
	if !offlineUnreadLine.MatchString(q.Context) {
		t.Fatalf("question context %q does not give the unread notification count", q.Context)
	}
	text := q.Question + q.Context + strings.Join(q.Options, "\n")
	for _, secret := range []string{offlineEngineerKey, offlineEngineerAddress} {
		if strings.Contains(text, secret) {
			t.Fatalf("question text %q contains %q", text, secret)
		}
	}
}

func requireUnresolved(t *testing.T, q offlinePendingWire) {
	t.Helper()
	if q.Resolution != nil || q.ResolvedBy != nil || q.ResolvedAt != nil {
		t.Fatalf("question %d = %+v, want unresolved", q.ID, q)
	}
}

func requireResolved(t *testing.T, q offlinePendingWire, by, resolution string) {
	t.Helper()
	if q.Resolution == nil || q.ResolvedBy == nil || q.ResolvedAt == nil {
		t.Fatalf("question %d = %+v, want resolved", q.ID, q)
	}
	if *q.ResolvedBy != by {
		t.Fatalf("question %d resolved by %q, want %q", q.ID, *q.ResolvedBy, by)
	}
	if !strings.Contains(*q.Resolution, resolution) {
		t.Fatalf("question %d resolution %q does not contain %q", q.ID, *q.Resolution, resolution)
	}
}

func offlineDashboardSessions(t *testing.T, h *testkit.Harness) map[string]offlineDashboardSession {
	t.Helper()
	target := h.URL() + "/api/v1/dashboard"
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out struct {
		Sessions []offlineDashboardSession `json:"sessions"`
	}
	if decodeErr := json.Unmarshal(raw, &out); decodeErr != nil {
		t.Fatalf("decoding %s: %v", target, decodeErr)
	}
	byName := make(map[string]offlineDashboardSession, len(out.Sessions))
	for _, entry := range out.Sessions {
		var name string
		if nameErr := json.Unmarshal(entry["name"], &name); nameErr != nil {
			t.Fatalf("decoding dashboard session name in %v: %v", entry, nameErr)
		}
		byName[name] = entry
	}
	return byName
}

func dashboardSession(t *testing.T, sessions map[string]offlineDashboardSession, name string) offlineDashboardSession {
	t.Helper()
	entry, ok := sessions[name]
	if !ok {
		t.Fatalf("dashboard sessions do not list %s", name)
	}
	return entry
}

func requireDashboardTime(t *testing.T, sessions map[string]offlineDashboardSession, name, key string, want time.Time) {
	t.Helper()
	raw, ok := dashboardSession(t, sessions, name)[key]
	if !ok {
		t.Fatalf("dashboard session %s has no %s", name, key)
	}
	if want.IsZero() {
		if string(raw) != "null" {
			t.Fatalf("dashboard session %s %s = %s, want null", name, key, raw)
		}
		return
	}
	var got time.Time
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decoding dashboard session %s %s %s: %v", name, key, raw, err)
	}
	if !got.Equal(want) {
		t.Fatalf("dashboard session %s %s = %v, want %v", name, key, got, want)
	}
}

func requireDashboardUnit(t *testing.T, sessions map[string]offlineDashboardSession, name string, unit int64) {
	t.Helper()
	entry := dashboardSession(t, sessions, name)
	var units []struct {
		Item struct {
			ID int64 `json:"id"`
		} `json:"item"`
	}
	if err := json.Unmarshal(entry["assignee_units"], &units); err != nil {
		t.Fatalf("decoding dashboard session %s assignee_units %s: %v", name, entry["assignee_units"], err)
	}
	if len(units) != 1 || units[0].Item.ID != unit {
		t.Fatalf("dashboard session %s assignee_units = %s, want unit %d", name, entry["assignee_units"], unit)
	}
	if _, ok := entry["unread"]; !ok {
		t.Fatalf("dashboard session %s has no unread", name)
	}
}
