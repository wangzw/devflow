package notices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/testkit"
)

func TestNotifyEventRecognizesSubscriberAndPayload(t *testing.T) {
	t.Run("each-subscriber-gets-own-payload", func(t *testing.T) {
		h, architect, _ := setupNotificationHarness(t)
		const (
			recipient1 = "engineer-1-subscribe"
			recipient2 = "engineer-2-subscribe"
		)
		engineer1 := h.Session(project, recipient1)
		engineer2 := h.Session(project, recipient2)
		setAnomalyStates(h, &testAnomalyStates{closed: []int64{9}})

		items := createItems(t, architect, []map[string]any{{"kind": "unit", "title": "subscription payload unit"}})
		itemID := ledger.ItemID(items.Items[0].ID)

		sub1, _ := subscribe(t, engineer1, notifyStreamRequest(cursorString("0")))
		sub2, _ := subscribe(t, engineer2, notifyStreamRequest(cursorString("0")))
		reader1 := newSubscriptionReader(t, sub1)
		reader2 := newSubscriptionReader(t, sub2)
		active1 := reader1.requireActive(t, subscriptionReadTimeout)
		if active1.Cursor != "0" || active1.Truncated {
			t.Fatalf("engineer-1 Active = %+v, want cursor 0 not truncated", active1)
		}
		active2 := reader2.requireActive(t, subscriptionReadTimeout)
		if active2.Cursor != "0" || active2.Truncated {
			t.Fatalf("engineer-2 Active = %+v, want cursor 0 not truncated", active2)
		}

		number1 := publishDirect(t, h, directNotice{
			Project:    project,
			Item:       itemID,
			Event:      "unit-landed",
			Text:       "direct landed notice",
			Recipients: []string{recipient1},
		})
		event1 := reader1.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, event1, strconv.FormatInt(number1, 10))
		notice1 := decodeEventNotice(t, event1)
		if notice1.Number != number1 || notice1.Event != "unit-landed" || notice1.Text != "direct landed notice" {
			t.Fatalf("engineer-1 event payload = %+v, want number %d unit-landed text", notice1, number1)
		}
		if notice1.DetailsOmitted {
			t.Fatal("engineer-1 event payload has details_omitted")
		}
		if notice1.Project == nil || *notice1.Project != project {
			t.Fatalf("engineer-1 event project = %v, want %q", notice1.Project, project)
		}
		if notice1.Item == nil || notice1.Item.ID != int64(itemID) {
			t.Fatalf("engineer-1 event item = %+v, want item %d", notice1.Item, itemID)
		}
		if !slices.Equal(notice1.Recipients, []string{recipient1}) {
			t.Fatalf("engineer-1 event recipients = %v, want [%s]", notice1.Recipients, recipient1)
		}
		obs1 := reader2.observe(t, subscriptionNoEventWait)
		requireNoEvents(t, "engineer-2 after engineer-1 notice", obs1)
		requireNoDBConditionErrors(t, obs1)

		number2 := publishDirect(t, h, directNotice{
			Event:      notify.EventAnomaly,
			Text:       "direct anomaly notice",
			Recipients: []string{recipient2},
			Anomalies:  []int64{4, 9},
		})
		event2 := reader2.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, event2, strconv.FormatInt(number2, 10))
		notice2 := decodeEventNotice(t, event2)
		if notice2.Number != number2 || notice2.Event != notify.EventAnomaly || notice2.Text != "direct anomaly notice" {
			t.Fatalf("engineer-2 event payload = %+v, want number %d anomaly notice", notice2, number2)
		}
		if notice2.DetailsOmitted {
			t.Fatal("engineer-2 event payload has details_omitted")
		}
		if !slices.Equal(notice2.Anomalies, []int64{4, 9}) || !slices.Equal(notice2.ClosedAnomalies, []int64{9}) {
			t.Fatalf("engineer-2 anomalies = %v closed = %v, want [4 9] and [9]", notice2.Anomalies, notice2.ClosedAnomalies)
		}
		if !slices.Equal(notice2.Recipients, []string{recipient2}) {
			t.Fatalf("engineer-2 event recipients = %v, want [%s]", notice2.Recipients, recipient2)
		}
		obs2 := reader1.observe(t, subscriptionNoEventWait)
		requireNoEvents(t, "engineer-1 after engineer-2 notice", obs2)
		requireNoDBConditionErrors(t, obs2)

		_, body1, page1 := notifyRaw(t, engineer1, nil)
		if len(page1.Notifications) != 1 || page1.Notifications[0].Number != number1 {
			t.Fatalf("engineer-1 notify.events = %+v, want one notification number %d", page1, number1)
		}
		requireSameNotification(t, page1.Notifications[0], noticeWire{
			Number: notice1.Number, At: notice1.At, Project: notice1.Project, Event: notice1.Event,
			Item: notice1.Item, Text: notice1.Text, Recipients: notice1.Recipients,
		})
		requireEventMatchesNotification(t, event1, rawNotificationObjects(t, body1)[0])

		_, body2, page2 := notifyRaw(t, engineer2, nil)
		if len(page2.Notifications) != 1 || page2.Notifications[0].Number != number2 {
			t.Fatalf("engineer-2 notify.events = %+v, want one notification number %d", page2, number2)
		}
		requireSameNotification(t, page2.Notifications[0], noticeWire{
			Number: notice2.Number, At: notice2.At, Event: notice2.Event, Text: notice2.Text,
			Recipients: notice2.Recipients, Anomalies: notice2.Anomalies, ClosedAnomalies: notice2.ClosedAnomalies,
		})
		requireEventMatchesNotification(t, event2, rawNotificationObjects(t, body2)[0])
	})

	t.Run("no-cursor-starts-after-latest", func(t *testing.T) {
		h, architect, commit := setupNotificationHarness(t)
		const recipient = "engineer-no-cursor"
		engineer := h.Session(project, recipient)

		preOpenIDs := createAndLand(t, architect, recipient, []string{"before subscription opens"}, commit)
		h.Settle()
		const preOpen = int64(1)
		sub, _ := subscribe(t, engineer, notifyStreamRequest(nil))
		reader := newSubscriptionReader(t, sub)
		active := reader.requireActive(t, subscriptionReadTimeout)
		if want := strconv.FormatInt(preOpen, 10); active.Cursor != want || active.Truncated {
			t.Fatalf("no-cursor Active = %+v, want cursor %q not truncated", active, want)
		}

		afterOpenIDs := createAndLand(t, architect, recipient, []string{"after subscription opens"}, commit)
		h.Settle()
		const afterOpen = int64(2)
		event := reader.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, event, strconv.FormatInt(afterOpen, 10))
		notice := decodeEventNotice(t, event)
		if notice.Number != afterOpen || notice.Event != "unit-landed" ||
			notice.Item == nil || notice.Item.ID != afterOpenIDs[0] {
			t.Fatalf("event = %+v, want only post-open notification %d for item %d", notice, afterOpen, afterOpenIDs[0])
		}
		obs := reader.observe(t, subscriptionShortWait)
		requireNoEvents(t, "no-cursor subscription after post-open event", obs)
		requireNoDBConditionErrors(t, obs)

		page := listNotifications(t, engineer, nil)
		if len(page.Notifications) != 2 {
			t.Fatalf("query after open returned %d notifications, want 2", len(page.Notifications))
		}
		var sawPreOpen bool
		for _, notification := range page.Notifications {
			if notification.Number == preOpen && notification.Item != nil && notification.Item.ID == preOpenIDs[0] {
				sawPreOpen = true
			}
			if notification.Number == afterOpen && (notification.Item == nil || notification.Item.ID != afterOpenIDs[0]) {
				t.Fatalf("post-open notification = %+v, want item %d", notification, afterOpenIDs[0])
			}
		}
		if !sawPreOpen {
			t.Fatalf("query after open returned notifications %+v, want pre-open notification %d for item %d",
				page.Notifications, preOpen, preOpenIDs[0])
		}
	})
}

func TestNotifyEventPushAndGuardKeepReadState(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const recipient = "engineer-read-state"
	engineer := h.Session(project, recipient)

	deliveredNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "existing notice for read state",
		Recipients: []string{recipient},
	})
	queryTime := h.Clock().Now().UTC()
	page := listNotifications(t, engineer, nil)
	if len(page.Notifications) != 1 || page.Notifications[0].Number != deliveredNumber {
		t.Fatalf("prepared notify.events = %+v, want one notification number %d", page, deliveredNumber)
	}
	// freshNumber is never queried through notify.events, so its delivered_at
	// is NULL until the subscription's Written report records written events at
	// the write time.
	freshNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "unqueried notice for read state",
		Recipients: []string{recipient},
	})
	h.Settle()
	h.Clock().Advance(time.Minute)
	h.Settle()
	writeTime := h.Clock().Now().UTC()

	db := h.DB()
	withoutDeliveredAt := func(rows []notifyStateRow) []notifyStateRow {
		out := make([]notifyStateRow, len(rows))
		for i, row := range rows {
			cloned := make(notifyStateRow, len(row))
			for key, value := range row {
				if key == "delivered_at" {
					continue
				}
				cloned[key] = value
			}
			out[i] = cloned
		}
		return out
	}
	readsBefore := notifyStateTableRows(t, db, "notify_reads", "session_id")
	recipientsBefore := withoutDeliveredAt(notifyStateTableRows(t, db, "notification_recipients", "session_id, number"))
	notificationsBefore := notifyStateTableRows(t, db, "notifications", "number")
	if len(readsBefore) == 0 {
		t.Fatal("prepared notify_reads is empty")
	}
	if len(recipientsBefore) == 0 {
		t.Fatal("prepared notification_recipients is empty")
	}
	if len(notificationsBefore) == 0 {
		t.Fatal("prepared notifications is empty")
	}
	var sessionID int64
	if err := db.Raw(`SELECT id FROM sessions WHERE name = ?`, recipient).Scan(&sessionID).Error; err != nil || sessionID == 0 {
		t.Fatalf("resolve session id for %q: id %d err %v", recipient, sessionID, err)
	}
	readDeliveredAt := func(number int64) *time.Time {
		t.Helper()
		var rows []struct {
			DeliveredAt *time.Time `gorm:"column:delivered_at"`
		}
		if err := db.Raw(
			`SELECT delivered_at FROM notification_recipients WHERE session_id = ? AND number = ?`,
			sessionID, number,
		).Scan(&rows).Error; err != nil {
			t.Fatalf("read delivered_at for notification %d: %v", number, err)
		}
		if len(rows) != 1 {
			t.Fatalf("delivered_at rows for notification %d = %d, want 1", number, len(rows))
		}
		return rows[0].DeliveredAt
	}
	if got := readDeliveredAt(deliveredNumber); got == nil || !got.Equal(queryTime) {
		t.Fatalf("prepared notification %d delivered_at = %v, want query time %v", deliveredNumber, got, queryTime)
	}
	if got := readDeliveredAt(freshNumber); got != nil {
		t.Fatalf("prepared unqueried notification %d delivered_at = %v, want NULL", freshNumber, got)
	}

	sub, stop := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}
	events := reader.collectEvents(t, 2, subscriptionReadTimeout)
	numbers := requireEventNumberSequence(t, events, deliveredNumber)
	if !slices.Equal(numbers, []int64{deliveredNumber, freshNumber}) {
		t.Fatalf("pushed event numbers = %v, want [%d %d]", numbers, deliveredNumber, freshNumber)
	}
	waitNotificationDeliveredAt(t, h, recipient, freshNumber)

	readsAfter := notifyStateTableRows(t, db, "notify_reads", "session_id")
	recipientsAfter := withoutDeliveredAt(notifyStateTableRows(t, db, "notification_recipients", "session_id, number"))
	notificationsAfter := notifyStateTableRows(t, db, "notifications", "number")
	if !reflect.DeepEqual(readsAfter, readsBefore) {
		t.Errorf("subscription open/push changed notify_reads:\nbefore %+v\nafter  %+v", readsBefore, readsAfter)
	}
	if !reflect.DeepEqual(recipientsAfter, recipientsBefore) {
		t.Errorf("subscription open/push changed notification_recipients:\nbefore %+v\nafter  %+v", recipientsBefore, recipientsAfter)
	}
	if !reflect.DeepEqual(notificationsAfter, notificationsBefore) {
		t.Errorf("subscription open/push changed notifications:\nbefore %+v\nafter  %+v", notificationsBefore, notificationsAfter)
	}
	if got := readDeliveredAt(freshNumber); got == nil || !got.Equal(writeTime) {
		t.Errorf("subscription write recorded notification %d delivered_at = %v, want write time %v", freshNumber, got, writeTime)
	}
	if got := readDeliveredAt(deliveredNumber); got == nil || !got.Equal(queryTime) {
		t.Errorf("subscription open/push changed notification %d delivered_at = %v, want query time %v", deliveredNumber, got, queryTime)
	}
	stopSubscriptionAndWait(t, h, stop)
}

func TestNotifyEventOpenRejections(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)

	expectForbidden := func(name string, s *testkit.FakeSession) *eventsclient.RPCError {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), subscriptionReadTimeout)
		defer cancel()
		sub, err := s.Subscribe(ctx, notifyStreamRequest(cursorString("0")))
		if sub != nil {
			_ = sub.Close()
			t.Fatalf("%s: Subscribe returned non-nil subscription with error %v", name, err)
		}
		var rpcErr *eventsclient.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("%s: Subscribe error = %T %v, want *eventsclient.RPCError", name, err, err)
		}
		var httpErr *eventsclient.HTTPError
		if errors.As(err, &httpErr) {
			t.Fatalf("%s: Subscribe error = %T, want only *eventsclient.RPCError", name, err)
		}
		if rpcErr.Code != eventsclient.CodeForbidden {
			t.Fatalf("%s: RPCError code = %d, want -32024 (CodeForbidden), not -32603; error %v", name, rpcErr.Code, rpcErr)
		}
		return rpcErr
	}

	t.Run("no-session-key", func(t *testing.T) {
		anonymous := testkit.Connect(t, h.URL(), "")
		t.Cleanup(anonymous.Exit)
		expectForbidden("no session key", anonymous)
	})

	t.Run("unregistered-key", func(t *testing.T) {
		unregistered := h.Connect("notify-event-unregistered-key")
		expectForbidden("unregistered key", unregistered)
	})

	t.Run("taken-over-key", func(t *testing.T) {
		const name = "engineer-open-taken-over"
		old := h.Session(project, name)
		replacement := h.Session(project, name)
		rpcErr := expectForbidden("taken-over key", old)
		var data struct {
			Reason string `json:"reason"`
		}
		if len(rpcErr.Data) == 0 {
			t.Fatal("taken-over RPCError has no data")
		}
		if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
			t.Fatalf("decode taken-over RPCError data %s: %v", rpcErr.Data, err)
		}
		if data.Reason != "urn:devflow:taken-over" {
			t.Fatalf("taken-over reason = %q, want urn:devflow:taken-over; data %s", data.Reason, rpcErr.Data)
		}

		tools, err := replacement.Tools()
		if err != nil {
			t.Fatalf("tools/list: %v", err)
		}
		for _, tool := range tools {
			if tool.Name == "notify.state" || tool.Name == "notify.event" {
				t.Errorf("tools/list lists %q, want event types and guards outside tools", tool.Name)
			}
		}
	})
}

func TestNotifyEventIDsCursorsAndRebuild(t *testing.T) {
	t.Run("id-cursor-reopen-and-append-time", func(t *testing.T) {
		start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
		h, _, _ := setupNotificationHarness(t, testkit.WithClockStart(start))
		const recipient = "engineer-ids"
		engineer := h.Session(project, recipient)

		realBefore := time.Now().UTC()
		number := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "id and cursor",
			Recipients: []string{recipient},
		})
		realAfter := time.Now().UTC()
		if number != 1 {
			t.Fatalf("first Publish returned number %d, want 1", number)
		}

		sub, stop := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
		reader := newSubscriptionReader(t, sub)
		active := reader.requireActive(t, subscriptionReadTimeout)
		if active.Cursor != "0" || active.Truncated {
			t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
		}
		event := reader.awaitEvent(t, subscriptionReadTimeout)
		if want := strconv.FormatInt(number, 10); event.Cursor != want {
			t.Fatalf("event cursor = %q, want decimal notification number %q", event.Cursor, want)
		}
		wantID := fmt.Sprintf("%d-%d", number, start.UTC().UnixNano())
		if event.ID != wantID {
			t.Fatalf("event ID = %q, want %q", event.ID, wantID)
		}
		payload := decodeEventNotice(t, event)
		if !payload.At.Equal(start) {
			t.Fatalf("event payload at = %v, want manual clock time %v", payload.At, start)
		}
		if event.Time.Before(realBefore.Add(-2*time.Second)) || event.Time.After(realAfter.Add(2*time.Second)) {
			t.Fatalf("event Time = %v, want log append time near real [%v, %v]", event.Time, realBefore, realAfter)
		}
		clockGap := event.Time.Sub(start)
		if clockGap < 0 {
			clockGap = -clockGap
		}
		if clockGap <= 24*time.Hour {
			t.Fatalf("event Time = %v is not distinct from manual created_at %v", event.Time, start)
		}

		stop()
		reopenedSub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
		reopenedReader := newSubscriptionReader(t, reopenedSub)
		reopenedActive := reopenedReader.requireActive(t, subscriptionReadTimeout)
		if reopenedActive.Cursor != "0" || reopenedActive.Truncated {
			t.Fatalf("reopened Active = %+v, want cursor 0 not truncated", reopenedActive)
		}
		reopened := reopenedReader.awaitEvent(t, subscriptionReadTimeout)
		if reopened.ID != event.ID || reopened.Cursor != event.Cursor {
			t.Fatalf("reopened event ID/cursor = %q/%q, want %q/%q", reopened.ID, reopened.Cursor, event.ID, event.Cursor)
		}
	})

	t.Run("rebuild-different-created-at", func(t *testing.T) {
		type rebuildResult struct {
			number    int64
			eventID   string
			cursor    string
			createdAt string
		}
		readFirst := func(t *testing.T, start time.Time, recipient string) rebuildResult {
			t.Helper()
			h, _, _ := setupNotificationHarness(t, testkit.WithClockStart(start))
			engineer := h.Session(project, recipient)
			number := publishDirect(t, h, directNotice{
				Event:      "dependency-met",
				Text:       "rebuilt database notice",
				Recipients: []string{recipient},
			})
			sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
			reader := newSubscriptionReader(t, sub)
			active := reader.requireActive(t, subscriptionReadTimeout)
			if active.Cursor != "0" || active.Truncated {
				t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
			}
			event := reader.awaitEvent(t, subscriptionReadTimeout)
			prefix, createdAt, ok := strings.Cut(event.ID, "-")
			if !ok {
				t.Fatalf("event ID = %q, want <number>-<created_at>", event.ID)
			}
			if prefix != strconv.FormatInt(number, 10) {
				t.Fatalf("event ID prefix = %q, want %d", prefix, number)
			}
			if want := start.UTC().UnixNano(); createdAt != strconv.FormatInt(want, 10) {
				t.Fatalf("event ID created_at = %q, want %d", createdAt, want)
			}
			if want := strconv.FormatInt(number, 10); event.Cursor != want {
				t.Fatalf("event cursor = %q, want %q", event.Cursor, want)
			}
			return rebuildResult{number: number, eventID: event.ID, cursor: event.Cursor, createdAt: createdAt}
		}

		var first, second rebuildResult
		t.Run("first-database", func(t *testing.T) {
			first = readFirst(t, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), "engineer-rebuild-a")
		})
		t.Run("second-database", func(t *testing.T) {
			second = readFirst(t, time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC), "engineer-rebuild-b")
		})
		if first.number != 1 || second.number != 1 {
			t.Fatalf("rebuilt notification numbers = %d/%d, want both 1", first.number, second.number)
		}
		if first.cursor != "1" || second.cursor != "1" {
			t.Fatalf("rebuilt cursors = %q/%q, want both 1", first.cursor, second.cursor)
		}
		if first.createdAt == second.createdAt {
			t.Fatalf("rebuilt created_at suffix = %q/%q, want different for different clocks", first.createdAt, second.createdAt)
		}
		if first.eventID == second.eventID {
			t.Fatalf("rebuilt event IDs = %q/%q, want different when created_at differs", first.eventID, second.eventID)
		}
	})
}
