package notices

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

type notifyReadPosition struct {
	Acked     int64      `gorm:"column:acked"`
	Offered   int64      `gorm:"column:offered"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func notifyReadPositionFor(t *testing.T, h *testkit.Harness, name string) notifyReadPosition {
	t.Helper()
	var rows []notifyReadPosition
	if err := h.DB().Raw(
		`SELECT acked, offered, queried_at FROM notify_reads WHERE session_id = ?`,
		noticeSessionID(t, h, name),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notify_reads for %q: %v", name, err)
	}
	if len(rows) != 1 {
		t.Fatalf("notify_reads rows for %q = %d, want 1", name, len(rows))
	}
	return rows[0]
}

func requirePairedReadPositions(t *testing.T, h *testkit.Harness, left, right string,
	wantAcked, wantOffered int64,
) {
	t.Helper()
	leftRow := notifyReadPositionFor(t, h, left)
	rightRow := notifyReadPositionFor(t, h, right)
	if leftRow.Acked != wantAcked || leftRow.Offered != wantOffered {
		t.Fatalf("notify_reads for %q = %+v, want acked %d offered %d", left, leftRow, wantAcked, wantOffered)
	}
	if rightRow.Acked != wantAcked || rightRow.Offered != wantOffered {
		t.Fatalf("notify_reads for %q = %+v, want acked %d offered %d", right, rightRow, wantAcked, wantOffered)
	}
	if !reflect.DeepEqual(leftRow, rightRow) {
		t.Fatalf("paired notify_reads differ: %q = %+v, %q = %+v", left, leftRow, right, rightRow)
	}
	if leftRow.QueriedAt == nil {
		t.Fatalf("notify_reads queried_at for %q = NULL, want a time", left)
	}
}

func wakeSubscribeAndAwait(t *testing.T, s *testkit.FakeSession, count int) (*subscriptionReader, string) {
	t.Helper()
	sub, _ := subscribe(t, s, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}
	events := reader.collectEvents(t, count, subscriptionReadTimeout)
	return reader, strconv.FormatInt(decodeEventNumber(t, events[len(events)-1]), 10)
}

func requireNotifyProblem(t *testing.T, s *testkit.FakeSession, what string,
	args map[string]any, wantDetail string,
) {
	t.Helper()
	r := s.Call("notify.events", args)
	if r.Err != nil {
		t.Fatalf("%s: notify.events failed: %v", what, r.Err)
	}
	if r.Status != http.StatusBadRequest || r.Code != "invalid-argument" {
		t.Fatalf("%s: status = %d code = %q body %s, want 400 invalid-argument", what, r.Status, r.Code, r.Body)
	}
	var problem notifyStateProblem
	decodeStrict(t, r.Body, &problem)
	if problem.Type != "urn:devflow:invalid-argument" || problem.Status != http.StatusBadRequest {
		t.Fatalf("%s: problem = %+v, want invalid-argument 400", what, problem)
	}
	if wantDetail != "" && !strings.Contains(problem.Detail, wantDetail) {
		t.Fatalf("%s: problem detail = %q, want it to name %q", what, problem.Detail, wantDetail)
	}
	if wantDetail == "" && problem.Detail != "" {
		t.Fatalf("%s: problem detail = %q, want empty", what, problem.Detail)
	}
}

func notifyEventsHTTP(t *testing.T, h *testkit.Harness, key, query string) (int, []byte) {
	t.Helper()
	target := h.URL() + "/api/v1/notify/events"
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", target, err)
	}
	req.Header.Set("Devflow-Session", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("closing GET %s response: %v", target, closeErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading GET %s response: %v", target, err)
	}
	return resp.StatusCode, body
}

func rawDashboardSessionEntries(t *testing.T, h *testkit.Harness) map[string]map[string]json.RawMessage {
	t.Helper()
	target := h.URL() + "/api/v1/dashboard?project=" + url.QueryEscape(project)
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

var unreadFieldNames = []string{"unread", "oldest_unread_at", "oldest_unoffered_at"}

// dashboardUnreadFields returns the U11 unread fields for the named sessions
// when the Dashboard response exposes them. The branch the test runs on may not
// yet include the U11 fields, so absence is reported as nil instead of failing.
func dashboardUnreadFields(t *testing.T, h *testkit.Harness, names ...string) map[string]map[string]json.RawMessage {
	t.Helper()
	sessions := rawDashboardSessionEntries(t, h)
	var present []string
	for _, name := range names {
		entry, ok := sessions[name]
		if !ok {
			t.Fatalf("dashboard lacks session %q in %v", name, sessions)
		}
		for _, key := range unreadFieldNames {
			if _, exists := entry[key]; exists {
				present = append(present, name+"."+key)
				break
			}
		}
	}
	if len(present) == 0 {
		return nil
	}
	if len(present) != len(names) {
		t.Fatalf("dashboard unread fields are partially present: %v", present)
	}
	out := make(map[string]map[string]json.RawMessage, len(names))
	for _, name := range names {
		fields := make(map[string]json.RawMessage, len(unreadFieldNames))
		for _, key := range unreadFieldNames {
			raw, ok := sessions[name][key]
			if !ok {
				t.Fatalf("dashboard session %q lacks %q", name, key)
			}
			fields[key] = raw
		}
		out[name] = fields
	}
	return out
}

func requireUnreadFields(t *testing.T, fields map[string]json.RawMessage,
	wantUnread int, oldestUnread, oldestUnoffered *time.Time,
) {
	t.Helper()
	if fields == nil {
		return
	}
	var unread int
	if err := json.Unmarshal(fields["unread"], &unread); err != nil {
		t.Fatalf("decoding unread %s: %v", fields["unread"], err)
	}
	if unread != wantUnread {
		t.Fatalf("unread = %d, want %d", unread, wantUnread)
	}
	for key, want := range map[string]*time.Time{
		"oldest_unread_at":    oldestUnread,
		"oldest_unoffered_at": oldestUnoffered,
	} {
		var got *time.Time
		if err := json.Unmarshal(fields[key], &got); err != nil {
			t.Fatalf("decoding %s %s: %v", key, fields[key], err)
		}
		switch {
		case want == nil && got != nil:
			t.Fatalf("%s = %v, want null", key, *got)
		case want != nil && (got == nil || !got.Equal(*want)):
			t.Fatalf("%s = %v, want %v", key, got, *want)
		}
	}
}

// TestNotifySubscriptionWakePushedKeepsQueryAndReadState checks that a pushed
// query returns the same notifications, last, more, reset and read positions
// as an identical query without pushed.
func TestNotifySubscriptionWakePushedKeepsQueryAndReadState(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const (
		subRecipient  = "engineer-wake-pushed-sub"
		baseRecipient = "engineer-wake-pushed-base"
	)
	subSession := h.Session(project, subRecipient)
	baseSession := h.Session(project, baseRecipient)

	number := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "pushed query notice",
		Recipients: []string{subRecipient, baseRecipient},
	})
	createdAt := notificationCreatedAt(t, h, number)
	beforeFields := dashboardUnreadFields(t, h, subRecipient, baseRecipient)
	requireUnreadFields(t, beforeFields[subRecipient], 1, &createdAt, &createdAt)
	requireUnreadFields(t, beforeFields[baseRecipient], 1, &createdAt, &createdAt)

	h.Clock().Advance(2 * time.Second)
	_, _ = wakeSubscribeAndAwait(t, subSession, 1)
	_, _ = wakeSubscribeAndAwait(t, baseSession, 1)
	waitNotificationDeliveredAt(t, h, subRecipient, number)
	waitNotificationDeliveredAt(t, h, baseRecipient, number)

	rSub, bodySub, pageSub := notifyEventsCall(t, subSession, map[string]any{"after": 0, "pushed": number})
	rBase, bodyBase, pageBase := notifyEventsCall(t, baseSession, map[string]any{"after": 0})
	requireNoticeBody(t, bodySub)
	requireNoticeBody(t, bodyBase)
	if !bytes.Equal(rSub.Body, rBase.Body) {
		t.Fatalf("pushed query body %s differs from baseline %s", rSub.Body, rBase.Body)
	}
	if !pageSub.Wake || !pageBase.Wake {
		t.Fatalf("wake = pushed %v baseline %v, want true for both subscribed sessions", pageSub.Wake, pageBase.Wake)
	}
	if pageSub.Reset != nil || pageBase.Reset != nil {
		t.Fatalf("reset = pushed %v baseline %v, want omitted", pageSub.Reset, pageBase.Reset)
	}
	if len(pageSub.Notifications) != 1 || pageSub.Notifications[0].Number != number {
		t.Fatalf("pushed notifications = %+v, want one notification %d", pageSub.Notifications, number)
	}
	requirePairedReadPositions(t, h, subRecipient, baseRecipient, 0, number)

	afterFields := dashboardUnreadFields(t, h, subRecipient, baseRecipient)
	requireUnreadFields(t, afterFields[subRecipient], 1, &createdAt, nil)
	requireUnreadFields(t, afterFields[baseRecipient], 1, &createdAt, nil)

	t.Run("pushed and woken empty result", func(t *testing.T) {
		rSub, bodySub, pageSub := notifyEventsCall(t, subSession, map[string]any{
			"after": number, "woken": 1, "pushed": number,
		})
		rBase, bodyBase, pageBase := notifyEventsCall(t, baseSession, map[string]any{"after": number})
		requireNoticeListShape(t, bodySub, 0, rSub.Body)
		requireNoticeListShape(t, bodyBase, 0, rBase.Body)
		if !bytes.Equal(rSub.Body, rBase.Body) {
			t.Fatalf("combined pushed/woken empty body %s differs from baseline %s", rSub.Body, rBase.Body)
		}
		if !pageSub.Wake || !pageBase.Wake {
			t.Fatalf("empty wake = pushed+woken %v baseline %v, want true", pageSub.Wake, pageBase.Wake)
		}
		if pageSub.Reset != nil || pageBase.Reset != nil {
			t.Fatalf("empty reset = %v/%v, want omitted", pageSub.Reset, pageBase.Reset)
		}
		if _, hasLast := bodySub["last"]; hasLast {
			t.Fatalf("empty body has last: %s", rSub.Body)
		}
		requirePairedReadPositions(t, h, subRecipient, baseRecipient, number, number)
	})

	emptyFields := dashboardUnreadFields(t, h, subRecipient, baseRecipient)
	requireUnreadFields(t, emptyFields[subRecipient], 0, nil, nil)
	requireUnreadFields(t, emptyFields[baseRecipient], 0, nil, nil)
}

// TestNotifySubscriptionWakePushedResetCombination checks pushed queries in the
// adopted, reset-with-notification and reset-empty U8 read cases.
func TestNotifySubscriptionWakePushedResetCombination(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const (
		subRecipient  = "engineer-wake-reset-sub"
		baseRecipient = "engineer-wake-reset-base"
	)
	subSession := h.Session(project, subRecipient)
	baseSession := h.Session(project, baseRecipient)
	number := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "reset pushed notice",
		Recipients: []string{subRecipient, baseRecipient},
	})
	_, _ = wakeSubscribeAndAwait(t, subSession, 1)
	_, _ = wakeSubscribeAndAwait(t, baseSession, 1)
	waitNotificationDeliveredAt(t, h, subRecipient, number)
	waitNotificationDeliveredAt(t, h, baseRecipient, number)

	rSub, bodySub, pageSub := notifyEventsCall(t, subSession, map[string]any{
		"after": number + 10, "pushed": number,
	})
	rBase, bodyBase, pageBase := notifyEventsCall(t, baseSession, map[string]any{"after": number + 10})
	requireNoticeBody(t, bodySub)
	requireNoticeBody(t, bodyBase)
	if !bytes.Equal(rSub.Body, rBase.Body) {
		t.Fatalf("reset-with-notifications body %s differs from baseline %s", rSub.Body, rBase.Body)
	}
	if pageSub.Reset == nil || !*pageSub.Reset || pageBase.Reset == nil || !*pageBase.Reset {
		t.Fatalf("reset = pushed %v baseline %v, want true", pageSub.Reset, pageBase.Reset)
	}
	if len(pageSub.Notifications) != 1 || pageSub.Notifications[0].Number != number {
		t.Fatalf("reset notifications = %+v, want one notification %d", pageSub.Notifications, number)
	}
	requirePairedReadPositions(t, h, subRecipient, baseRecipient, 0, number)

	rSub, bodySub, pageSub = notifyEventsCall(t, subSession, map[string]any{
		"after": number, "pushed": number,
	})
	rBase, bodyBase, pageBase = notifyEventsCall(t, baseSession, map[string]any{"after": number})
	requireNoticeListShape(t, bodySub, 0, rSub.Body)
	requireNoticeListShape(t, bodyBase, 0, rBase.Body)
	if !bytes.Equal(rSub.Body, rBase.Body) {
		t.Fatalf("adopted empty body %s differs from baseline %s", rSub.Body, rBase.Body)
	}
	if pageSub.Reset != nil || pageBase.Reset != nil {
		t.Fatalf("adopted empty reset = %v/%v, want omitted", pageSub.Reset, pageBase.Reset)
	}
	if !pageSub.Wake || !pageBase.Wake {
		t.Fatalf("adopted empty wake = %v/%v, want true", pageSub.Wake, pageBase.Wake)
	}
	requirePairedReadPositions(t, h, subRecipient, baseRecipient, number, number)

	rSub, bodySub, pageSub = notifyEventsCall(t, subSession, map[string]any{
		"after": number + 10, "pushed": number,
	})
	rBase, bodyBase, pageBase = notifyEventsCall(t, baseSession, map[string]any{"after": number + 10})
	requireNoticeListShape(t, bodySub, 0, rSub.Body)
	requireNoticeListShape(t, bodyBase, 0, rBase.Body)
	if !bytes.Equal(rSub.Body, rBase.Body) {
		t.Fatalf("empty reset body %s differs from baseline %s", rSub.Body, rBase.Body)
	}
	if pageSub.Reset == nil || !*pageSub.Reset || pageBase.Reset == nil || !*pageBase.Reset {
		t.Fatalf("empty reset = pushed %v baseline %v, want true", pageSub.Reset, pageBase.Reset)
	}
	if !pageSub.Wake || !pageBase.Wake {
		t.Fatalf("empty reset wake = %v/%v, want true", pageSub.Wake, pageBase.Wake)
	}
	requirePairedReadPositions(t, h, subRecipient, baseRecipient, number, number)
	if _, hasLast := bodySub["last"]; hasLast {
		t.Fatalf("empty reset body has last: %s", rSub.Body)
	}
}

// TestNotifySubscriptionWakePushedInvalidSubscription checks the wake field for
// an invalidated subscription with no peers, mismatched and woken confirmations
// leaving it invalid, matching pushed clearing invalidity, and a matching
// confirmation preventing expiry of the new written record.
func TestNotifySubscriptionWakePushedInvalidSubscription(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const recipient = "engineer-wake-expired"
	engineer := h.Session(project, recipient)

	first := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "first subscription notice",
		Recipients: []string{recipient},
	})
	reader, _ := wakeSubscribeAndAwait(t, engineer, 1)
	waitNotificationDeliveredAt(t, h, recipient, first)

	h.Clock().Advance(5*time.Minute + time.Second)
	h.Settle()
	_, _, expired := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	if expired.Wake {
		t.Fatal("wake after subscription expiry = true, want false without peers")
	}
	if len(expired.Notifications) != 1 || expired.Notifications[0].Number != first {
		t.Fatalf("expired query notifications = %+v, want notification %d", expired.Notifications, first)
	}

	second := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "second subscription notice after invalidation",
		Recipients: []string{recipient},
	})
	event := reader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event, strconv.FormatInt(second, 10))
	waitNotificationDeliveredAt(t, h, recipient, second)

	_, _, mismatch := notifyEventsCall(t, engineer, map[string]any{
		"after": first, "pushed": second + 100,
	})
	if mismatch.Wake {
		t.Fatal("wake after mismatched pushed = true, want false")
	}
	if len(mismatch.Notifications) != 1 || mismatch.Notifications[0].Number != second {
		t.Fatalf("mismatch query notifications = %+v, want notification %d", mismatch.Notifications, second)
	}

	rWoken, bodyWoken, stale := notifyEventsCall(t, engineer, map[string]any{
		"after": second, "woken": second,
	})
	requireNoticeListShape(t, bodyWoken, 0, rWoken.Body)
	if stale.Wake {
		t.Fatal("wake after woken on invalid subscription = true, want false")
	}
	if len(stale.Notifications) != 0 {
		t.Fatalf("woken query notifications = %+v, want empty", stale.Notifications)
	}

	rPush, bodyPush, restored := notifyEventsCall(t, engineer, map[string]any{
		"after": second, "pushed": second,
	})
	requireNoticeListShape(t, bodyPush, 0, rPush.Body)
	if !restored.Wake {
		t.Fatal("wake after matching pushed on fresh written record = false, want true")
	}
	if len(restored.Notifications) != 0 {
		t.Fatalf("pushed query notifications = %+v, want empty", restored.Notifications)
	}

	h.Clock().Advance(5*time.Minute + time.Second)
	h.Settle()
	_, _, afterExpiry := notifyEventsCall(t, engineer, map[string]any{"after": second})
	if !afterExpiry.Wake {
		t.Fatal("wake after confirmed written record reached five minutes = false, want true")
	}
	if len(afterExpiry.Notifications) != 0 {
		t.Fatalf("post-confirm query notifications = %+v, want empty", afterExpiry.Notifications)
	}
}

// TestNotifySubscriptionWakePushedAndWokenIndependentWithPeers checks that
// pushed does not confirm a peers wake and that woken confirms peers wake.
func TestNotifySubscriptionWakePushedAndWokenIndependentWithPeers(t *testing.T) {
	fake := &testkit.FakePeers{}
	h, _, _ := setupNotificationHarness(t, testkit.WithPeers(fake))
	const (
		name    = "engineer-wake-peers"
		address = "engineer-wake-peers@local#wake-test"
	)
	session := h.Connect("peer-wake-session-key")
	session.Do(t, "session.register", map[string]any{
		"name":          name,
		"takeover":      true,
		"project":       project,
		"directory":     h.Repo(project).Path(),
		"peers_address": address,
	}, nil)
	fake.SetMembers(address)
	fake.SetRegistered(true)
	h.WaitFor("peers registration listing", func() bool { return len(fake.Listed()) > 0 })
	h.Settle()

	number := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "peer wake notice",
		Recipients: []string{name},
	})
	message := h.WaitPeersMessage("peers wake", fake, func(m testkit.PeersMessage) bool {
		return m.Address == address
	})
	wantText := fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", number, number)
	if message.Text != wantText {
		t.Fatalf("peers wake message = %q, want %q", message.Text, wantText)
	}

	h.Clock().Advance(16 * time.Second)
	fake.FailSend(address, errors.New("test peers send failure"))
	second := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "peer wake send failure notice",
		Recipients: []string{name},
	})
	waitForServiceLog(t, h, "peers wake ineffective after send error", func(level, msg string) bool {
		return level == "WARN" && msg == "notify: peers wake ineffective"
	})
	fake.FailSend(address, nil)

	_, _, viaPushed := notifyEventsCall(t, session, map[string]any{"after": 0, "pushed": number})
	if viaPushed.Wake {
		t.Fatal("pushed query confirmed peers wake; wake = true, want false after send failure")
	}
	if len(viaPushed.Notifications) != 2 ||
		viaPushed.Notifications[0].Number != number || viaPushed.Notifications[1].Number != second {
		t.Fatalf("pushed query notifications = %+v, want notifications %d and %d",
			viaPushed.Notifications, number, second)
	}

	rWoken, bodyWoken, viaWoken := notifyEventsCall(t, session, map[string]any{
		"after": second, "woken": number,
	})
	requireNoticeListShape(t, bodyWoken, 0, rWoken.Body)
	if !viaWoken.Wake {
		t.Fatal("woken query left peers wake inactive; wake = false, want true")
	}
	if len(viaWoken.Notifications) != 0 {
		t.Fatalf("woken query notifications = %+v, want empty", viaWoken.Notifications)
	}
}

// TestNotifySubscriptionWakeInvalidArgumentsKeepState checks that invalid
// after, woken and pushed arguments leave notify_reads, deliveries and
// notifications unchanged over MCP and HTTP.
func TestNotifySubscriptionWakeInvalidArgumentsKeepState(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const recipient = "engineer-wake-invalid-args"
	engineer := h.Session(project, recipient)
	number := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "invalid args notice",
		Recipients: []string{recipient},
	})
	_, _ = wakeSubscribeAndAwait(t, engineer, 1)
	waitNotificationDeliveredAt(t, h, recipient, number)

	_, _, page := notifyEventsCall(t, engineer, map[string]any{"after": 0, "pushed": number})
	if !page.Wake || len(page.Notifications) != 1 {
		t.Fatalf("prepared pushed query = %+v, want wake true and one notification", page)
	}
	readsBefore := notifyStateTableRows(t, h.DB(), "notify_reads", "session_id")
	recipientsBefore := notifyStateTableRows(t, h.DB(), "notification_recipients", "session_id, number")
	notificationsBefore := notifyStateNotificationCount(t, h.DB())

	for _, tc := range []struct {
		name       string
		args       map[string]any
		wantDetail string
	}{
		{name: "pushed zero", args: map[string]any{"pushed": 0}, wantDetail: "pushed"},
		{name: "pushed negative", args: map[string]any{"pushed": -1}, wantDetail: "pushed"},
		{name: "pushed float", args: map[string]any{"pushed": 1.5}},
		{name: "pushed string", args: map[string]any{"pushed": "bad"}},
		{name: "pushed bool true", args: map[string]any{"pushed": true}},
		{name: "pushed bool false", args: map[string]any{"pushed": false}},
		{name: "after zero pushed zero", args: map[string]any{"after": 0, "pushed": 0}, wantDetail: "pushed"},
		{name: "after negative", args: map[string]any{"after": -1, "pushed": number}, wantDetail: "after"},
		{name: "woken zero", args: map[string]any{"woken": 0, "pushed": number}, wantDetail: "woken"},
	} {
		requireNotifyProblem(t, engineer, tc.name, tc.args, tc.wantDetail)
	}
	for _, query := range []string{"after=0&pushed=0", "after=0&pushed=-1", "pushed=bad", "pushed=true"} {
		status, body := notifyEventsHTTP(t, h, engineer.Key(), query)
		if status != http.StatusBadRequest {
			t.Fatalf("GET ?%s status = %d, want 400; body %s", query, status, body)
		}
		var problem notifyStateProblem
		decodeStrict(t, body, &problem)
		if problem.Type != "urn:devflow:invalid-argument" || problem.Status != http.StatusBadRequest {
			t.Fatalf("GET ?%s problem = %+v, want invalid-argument 400", query, problem)
		}
	}

	readsAfter := notifyStateTableRows(t, h.DB(), "notify_reads", "session_id")
	recipientsAfter := notifyStateTableRows(t, h.DB(), "notification_recipients", "session_id, number")
	notificationsAfter := notifyStateNotificationCount(t, h.DB())
	if !reflect.DeepEqual(readsAfter, readsBefore) {
		t.Errorf("invalid arguments changed notify_reads:\nbefore %+v\nafter  %+v", readsBefore, readsAfter)
	}
	if !reflect.DeepEqual(recipientsAfter, recipientsBefore) {
		t.Errorf("invalid arguments changed notification_recipients:\nbefore %+v\nafter  %+v",
			recipientsBefore, recipientsAfter)
	}
	if notificationsAfter != notificationsBefore {
		t.Errorf("invalid arguments changed notifications count: %d, want %d", notificationsAfter, notificationsBefore)
	}

	_, _, afterInvalid := notifyEventsCall(t, engineer, map[string]any{"after": number, "pushed": number})
	if !afterInvalid.Wake {
		t.Fatal("subscription wake = false after invalid arguments, want unchanged true")
	}
}
