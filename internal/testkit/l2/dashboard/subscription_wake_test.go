package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	dashboardSubscriptionWait = 10 * time.Second
	dashboardWakeEventName    = "notify.event"
)

func startDashboardWakeHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	base := []testkit.Option{
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	}
	h := testkit.NewHarness(t, append(base, opts...)...)
	h.Start()
	h.Register(dataApp)
	h.Settle()
	return h
}

func dashboardOpenSubscription(t *testing.T, s *testkit.FakeSession) (*eventsclient.Subscription, func()) {
	t.Helper()
	cursor := "0"
	ctx, cancel := context.WithTimeout(context.Background(), dashboardSubscriptionWait)
	sub, err := s.Subscribe(ctx, eventsclient.StreamRequest{
		Name:   dashboardWakeEventName,
		Cursor: &cursor,
	})
	if err != nil {
		cancel()
		t.Fatalf("opening %s subscription: %v", dashboardWakeEventName, err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = sub.Close()
			cancel()
		})
	}
	t.Cleanup(stop)
	dashboardWaitActive(t, sub)
	return sub, stop
}

func dashboardWaitActive(t *testing.T, sub *eventsclient.Subscription) eventsclient.Active {
	t.Helper()
	type result struct {
		frame eventsclient.Frame
		err   error
	}
	results := make(chan result, 1)
	go func() {
		for {
			frame, err := sub.Next()
			if err != nil {
				results <- result{err: err}
				return
			}
			switch frame.(type) {
			case eventsclient.Heartbeat:
				continue
			default:
				results <- result{frame: frame}
				return
			}
		}
	}()
	timer := time.NewTimer(dashboardSubscriptionWait)
	defer timer.Stop()
	select {
	case res := <-results:
		if res.err != nil {
			t.Fatalf("reading %s while waiting for Active: %v", dashboardWakeEventName, res.err)
		}
		active, ok := res.frame.(eventsclient.Active)
		if !ok {
			t.Fatalf("received %T before Active", res.frame)
		}
		if active.Cursor != "0" || active.Truncated {
			t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
		}
		return active
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for Active", dashboardSubscriptionWait)
		return eventsclient.Active{}
	}
}

func dashboardAwaitSubscriptionEvent(t *testing.T, sub *eventsclient.Subscription) eventsclient.Event {
	t.Helper()
	type result struct {
		frame eventsclient.Frame
		err   error
	}
	results := make(chan result, 1)
	go func() {
		for {
			frame, err := sub.Next()
			if err != nil {
				results <- result{err: err}
				return
			}
			switch frame.(type) {
			case eventsclient.Active, eventsclient.Heartbeat:
				continue
			default:
				results <- result{frame: frame}
				return
			}
		}
	}()
	timer := time.NewTimer(dashboardSubscriptionWait)
	defer timer.Stop()
	select {
	case res := <-results:
		if res.err != nil {
			t.Fatalf("reading %s subscription: %v", dashboardWakeEventName, res.err)
		}
		event, ok := res.frame.(eventsclient.Event)
		if !ok {
			t.Fatalf("received %T while waiting for %s Event", res.frame, dashboardWakeEventName)
		}
		if event.Name != dashboardWakeEventName {
			t.Fatalf("event name = %q, want %q", event.Name, dashboardWakeEventName)
		}
		return event
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for %s Event", dashboardSubscriptionWait, dashboardWakeEventName)
		return eventsclient.Event{}
	}
}

func dashboardPublishNotice(t *testing.T, h *testkit.Harness, architect *testkit.FakeSession, recipient, title string) int64 {
	t.Helper()
	id := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": title})
	dataRecord(t, architect, "dispatched", []int64{id}, map[string]any{"assignee": recipient})
	commit := h.Repo(dataApp).RemoteHeads()["main"]
	if commit == "" {
		t.Fatal("project has no main commit")
	}
	dataRecord(t, architect, "landed", []int64{id}, map[string]any{"commit": commit})
	h.Settle()
	var number int64
	if err := h.DB().Raw(
		`SELECT COALESCE(MAX(n.number), 0)
		FROM notifications n
		JOIN notification_recipients r ON r.number = n.number
		JOIN sessions s ON s.id = r.session_id
		WHERE s.name = ?`,
		recipient,
	).Scan(&number).Error; err != nil {
		t.Fatalf("reading latest notification for %q: %v", recipient, err)
	}
	if number <= 0 {
		t.Fatalf("latest notification number for %q = %d, want positive", recipient, number)
	}
	return number
}

func dashboardWaitDelivered(t *testing.T, h *testkit.Harness, recipient string, number int64) {
	t.Helper()
	h.WaitFor(fmt.Sprintf("delivered_at for %q notification %d", recipient, number), func() bool {
		var count int64
		if err := h.DB().Raw(
			`SELECT COUNT(*)
			FROM notification_recipients r
			JOIN sessions s ON s.id = r.session_id
			WHERE s.name = ? AND r.number = ? AND r.delivered_at IS NOT NULL`,
			recipient, number,
		).Scan(&count).Error; err != nil {
			return false
		}
		return count == 1
	})
}

func dashboardRequireWake(t *testing.T, h *testkit.Harness, name, want string) dataSessionEntry {
	t.Helper()
	resp := dataGetDashboard(t, h.URL(), dataApp)
	entry := dataFindSession(t, resp.Sessions, name)
	if entry.Wake != want {
		t.Fatalf("dashboard session %q wake = %q, want %q", name, entry.Wake, want)
	}
	dashboardRequireSessionWire(t, h, name, want)
	return entry
}

func dashboardWaitWake(t *testing.T, h *testkit.Harness, name, want string) {
	t.Helper()
	var last string
	h.WaitFor(fmt.Sprintf("dashboard session %q wake %q", name, want), func() bool {
		wake, ok := dashboardRawWake(t, h, name)
		if !ok {
			return false
		}
		last = wake
		return wake == want
	})
	dashboardRequireWake(t, h, name, want)
	if last != want {
		t.Fatalf("dashboard session %q wake transitioned through %q, want %q", name, last, want)
	}
}

func dashboardRawSessions(t *testing.T, h *testkit.Harness) map[string]map[string]json.RawMessage {
	t.Helper()
	target := h.URL() + "/api/v1/dashboard?project=" + url.QueryEscape(dataApp)
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("closing %s response: %v", target, closeErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, body)
	}
	var document struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&document); err != nil {
		t.Fatalf("decoding %s: %v", target, err)
	}
	out := make(map[string]map[string]json.RawMessage, len(document.Sessions))
	for _, entry := range document.Sessions {
		var name string
		if err := json.Unmarshal(entry["name"], &name); err != nil {
			t.Fatalf("decoding session name from %v: %v", entry, err)
		}
		out[name] = entry
	}
	return out
}

func dashboardRawWake(t *testing.T, h *testkit.Harness, name string) (string, bool) {
	t.Helper()
	sessions := dashboardRawSessions(t, h)
	entry, ok := sessions[name]
	if !ok {
		return "", false
	}
	var wake string
	if err := json.Unmarshal(entry["wake"], &wake); err != nil {
		t.Fatalf("decoding wake for %q: %v", name, err)
	}
	return wake, true
}

// dashboardRequireSessionWire checks the wake wire string and the presence and
// nullability rules of the session entry's fields, including the U11 fields
// when the service exposes them.
func dashboardRequireSessionWire(t *testing.T, h *testkit.Harness, name, wantWake string) {
	t.Helper()
	sessions := dashboardRawSessions(t, h)
	entry, ok := sessions[name]
	if !ok {
		t.Fatalf("dashboard lacks session %q in %v", name, sessions)
	}
	rawWake, ok := entry["wake"]
	if !ok {
		t.Fatalf("dashboard session %q lacks wake", name)
	}
	var wake string
	if err := json.Unmarshal(rawWake, &wake); err != nil {
		t.Fatalf("decoding wake %s for %q: %v", rawWake, name, err)
	}
	if wake != wantWake {
		t.Fatalf("raw session %q wake = %q, want %q", name, wake, wantWake)
	}
	for _, key := range []string{
		"name", "owner_units", "assignee_units", "waits", "last_recorded",
		"registered_at", "last_received", "no_telemetry_received", "last_queried_at", "wake",
	} {
		if _, exists := entry[key]; !exists {
			t.Errorf("dashboard session %q lacks required field %q", name, key)
		}
	}
	for _, key := range []string{"owner_units", "assignee_units", "waits"} {
		raw := string(entry[key])
		if raw == "null" || raw[0] != '[' {
			t.Errorf("dashboard session %q %s = %s, want array", name, key, raw)
		}
	}
	for _, key := range []string{"last_recorded", "last_received", "last_queried_at"} {
		var value *time.Time
		if err := json.Unmarshal(entry[key], &value); err != nil {
			t.Errorf("dashboard session %q %s = %s, want null or time: %v", name, key, entry[key], err)
		}
	}
	var noTelemetry bool
	if err := json.Unmarshal(entry["no_telemetry_received"], &noTelemetry); err != nil {
		t.Errorf("dashboard session %q no_telemetry_received = %s, want boolean: %v",
			name, entry["no_telemetry_received"], err)
	}

	// U11 unread fields are optional for this branch: when present they must
	// follow the same optional-integer/optional-time wire rules.
	if raw, exists := entry["unread"]; exists {
		var unread int
		if err := json.Unmarshal(raw, &unread); err != nil || unread < 0 {
			t.Errorf("dashboard session %q unread = %s, want non-negative integer: %v", name, raw, err)
		}
	}
	for _, key := range []string{"oldest_unread_at", "oldest_unoffered_at"} {
		if raw, exists := entry[key]; exists {
			var value *time.Time
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Errorf("dashboard session %q %s = %s, want null or time: %v", name, key, raw, err)
			}
		}
	}
}

func dashboardRegisterPeerSession(t *testing.T, h *testkit.Harness, key, name, address string) *testkit.FakeSession {
	t.Helper()
	session := h.Connect(key)
	args := map[string]any{
		"name":      name,
		"takeover":  true,
		"project":   dataApp,
		"directory": h.Repo(dataApp).Path(),
	}
	if address != "" {
		args["peers_address"] = address
	}
	session.Do(t, "session.register", args, nil)
	return session
}

func TestDashboardSubscriptionWakeEffectiveSubscription(t *testing.T) {
	t.Run("without_peers", func(t *testing.T) {
		h := startDashboardWakeHarness(t)
		const name = "engineer-dashboard-no-peers"
		engineer := h.Session(dataApp, name)
		_, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		entry := dashboardRequireWake(t, h, name, "subscription")
		if entry.LastQueriedAt != nil {
			t.Errorf("last_queried_at = %v before any query, want null", entry.LastQueriedAt)
		}
		if entry.OwnerUnits == nil || len(entry.OwnerUnits) != 0 ||
			entry.AssigneeUnits == nil || len(entry.AssigneeUnits) != 0 ||
			entry.Waits == nil || len(entry.Waits) != 0 {
			t.Errorf("empty session arrays = owner %+v assignee %+v waits %+v, want empty non-nil",
				entry.OwnerUnits, entry.AssigneeUnits, entry.Waits)
		}
	})

	t.Run("peers_disabled", func(t *testing.T) {
		h := startDashboardWakeHarness(t, testkit.WithPeers(nil))
		const name = "engineer-dashboard-peers-disabled"
		engineer := h.Session(dataApp, name)
		_, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		dashboardRequireWake(t, h, name, "subscription")
	})

	t.Run("peers_unregistered", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const name = "engineer-dashboard-peers-unregistered"
		engineer := dashboardRegisterPeerSession(t, h, "dashboard-peers-unregistered-key", name, name+"@local#dashboard")
		_, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		dashboardRequireWake(t, h, name, "subscription")
	})

	t.Run("peers_registered", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const (
			nameNoAddr = "engineer-dashboard-no-address"
			nameAddr   = "engineer-dashboard-with-address"
			address    = "engineer-dashboard-with-address@local#dashboard"
		)
		noAddr := h.Session(dataApp, nameNoAddr)
		withAddr := dashboardRegisterPeerSession(t, h, "dashboard-with-address-key", nameAddr, address)
		fake.SetMembers(address)
		fake.SetRegistered(true)
		h.WaitFor("peers registration listing", func() bool { return len(fake.Listed()) > 0 })
		h.Settle()

		_, stopNoAddr := dashboardOpenSubscription(t, noAddr)
		defer stopNoAddr()
		_, stopAddr := dashboardOpenSubscription(t, withAddr)
		defer stopAddr()
		dashboardRequireWake(t, h, nameNoAddr, "subscription")
		dashboardRequireWake(t, h, nameAddr, "subscription")
	})
}

func TestDashboardSubscriptionWakeInvalidFallsBack(t *testing.T) {
	t.Run("no_peers_to_none", func(t *testing.T) {
		h := startDashboardWakeHarness(t)
		const (
			name      = "engineer-dashboard-invalid-none"
			architect = "architect-dashboard-invalid-none"
		)
		arch := h.Session(dataApp, architect)
		engineer := h.Session(dataApp, name)
		sub, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		dashboardRequireWake(t, h, name, "subscription")

		number := dashboardPublishNotice(t, h, arch, name, "dashboard invalid none notice")
		event := dashboardAwaitSubscriptionEvent(t, sub)
		if event.Cursor != strconv.FormatInt(number, 10) {
			t.Fatalf("subscription event cursor = %q, want %d", event.Cursor, number)
		}
		dashboardWaitDelivered(t, h, name, number)
		r := engineer.Call("notify.events", map[string]any{"after": 0})
		if r.Err != nil || r.Status != http.StatusOK {
			t.Fatalf("notify.events = status %d code %q err %v body %s", r.Status, r.Code, r.Err, r.Body)
		}
		entry := dashboardRequireWake(t, h, name, "subscription")
		if entry.LastQueriedAt == nil {
			t.Fatal("last_queried_at = nil after notify.events query, want a time")
		}

		h.Clock().Advance(5*time.Minute + time.Second)
		h.Settle()
		dashboardRequireWake(t, h, name, "none")
	})

	t.Run("unregistered_peers_to_ineffective", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const (
			name      = "engineer-dashboard-invalid-ineffective"
			architect = "architect-dashboard-invalid-ineffective"
			address   = "engineer-dashboard-invalid-ineffective@local#dashboard"
		)
		arch := h.Session(dataApp, architect)
		engineer := dashboardRegisterPeerSession(t, h, "dashboard-invalid-ineffective-key", name, address)
		sub, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		dashboardRequireWake(t, h, name, "subscription")

		number := dashboardPublishNotice(t, h, arch, name, "dashboard invalid ineffective notice")
		event := dashboardAwaitSubscriptionEvent(t, sub)
		if event.Cursor != strconv.FormatInt(number, 10) {
			t.Fatalf("subscription event cursor = %q, want %d", event.Cursor, number)
		}
		dashboardWaitDelivered(t, h, name, number)

		h.Clock().Advance(5*time.Minute + time.Second)
		h.Settle()
		dashboardRequireWake(t, h, name, "ineffective")
	})

	t.Run("registered_peers_to_peers", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const (
			name      = "engineer-dashboard-invalid-peers"
			architect = "architect-dashboard-invalid-peers"
			address   = "engineer-dashboard-invalid-peers@local#dashboard"
		)
		arch := h.Session(dataApp, architect)
		engineer := dashboardRegisterPeerSession(t, h, "dashboard-invalid-peers-key", name, address)
		fake.SetMembers(address)
		fake.SetRegistered(true)
		h.WaitFor("peers registration listing", func() bool { return len(fake.Listed()) > 0 })
		h.Settle()
		sub, stop := dashboardOpenSubscription(t, engineer)
		defer stop()
		dashboardRequireWake(t, h, name, "subscription")

		number := dashboardPublishNotice(t, h, arch, name, "dashboard invalid peers notice")
		event := dashboardAwaitSubscriptionEvent(t, sub)
		if event.Cursor != strconv.FormatInt(number, 10) {
			t.Fatalf("subscription event cursor = %q, want %d", event.Cursor, number)
		}
		dashboardWaitDelivered(t, h, name, number)

		h.Clock().Advance(5*time.Minute + time.Second)
		h.Settle()
		dashboardRequireWake(t, h, name, "peers")
	})
}

func TestDashboardSubscriptionWakeClosedFallsBack(t *testing.T) {
	t.Run("no_peers_to_none", func(t *testing.T) {
		h := startDashboardWakeHarness(t)
		const name = "engineer-dashboard-closed-none"
		engineer := h.Session(dataApp, name)
		_, stop := dashboardOpenSubscription(t, engineer)
		dashboardRequireWake(t, h, name, "subscription")
		stop()
		dashboardWaitWake(t, h, name, "none")
	})

	t.Run("registered_peers_to_peers", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const (
			name    = "engineer-dashboard-closed-peers"
			address = "engineer-dashboard-closed-peers@local#dashboard"
		)
		engineer := dashboardRegisterPeerSession(t, h, "dashboard-closed-peers-key", name, address)
		fake.SetMembers(address)
		fake.SetRegistered(true)
		h.WaitFor("peers registration listing", func() bool { return len(fake.Listed()) > 0 })
		h.Settle()
		_, stop := dashboardOpenSubscription(t, engineer)
		dashboardRequireWake(t, h, name, "subscription")
		stop()
		dashboardWaitWake(t, h, name, "peers")
	})

	t.Run("unregistered_peers_to_ineffective", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
		const (
			name    = "engineer-dashboard-closed-ineffective"
			address = "engineer-dashboard-closed-ineffective@local#dashboard"
		)
		engineer := dashboardRegisterPeerSession(t, h, "dashboard-closed-ineffective-key", name, address)
		_, stop := dashboardOpenSubscription(t, engineer)
		dashboardRequireWake(t, h, name, "subscription")
		stop()
		dashboardWaitWake(t, h, name, "ineffective")
	})
}

func TestDashboardSubscriptionWakeTakeover(t *testing.T) {
	fake := &testkit.FakePeers{}
	h := startDashboardWakeHarness(t, testkit.WithPeers(fake))
	const (
		name    = "engineer-dashboard-takeover"
		address = "engineer-dashboard-takeover@local#dashboard"
	)
	original := dashboardRegisterPeerSession(t, h, "dashboard-takeover-old-key", name, address)
	fake.SetMembers(address)
	fake.SetRegistered(true)
	h.WaitFor("peers registration listing", func() bool { return len(fake.Listed()) > 0 })
	h.Settle()
	_, stopOld := dashboardOpenSubscription(t, original)
	defer stopOld()
	dashboardRequireWake(t, h, name, "subscription")

	replacement := dashboardRegisterPeerSession(t, h, "dashboard-takeover-new-key", name, address)
	h.Settle()
	dashboardWaitWake(t, h, name, "peers")

	_, stopNew := dashboardOpenSubscription(t, replacement)
	defer stopNew()
	dashboardRequireWake(t, h, name, "subscription")
}
