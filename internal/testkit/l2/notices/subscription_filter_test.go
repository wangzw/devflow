package notices

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vislake/speed/pkg/mcp/eventsclient"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/testkit"
)

func TestNotifyEventSkipsDeletedNotificationRow(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const recipient = "engineer-deleted-row"
	engineer := h.Session(project, recipient)

	deletedNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "deleted row notice",
		Recipients: []string{recipient},
	})
	if err := dbtx.Write(context.Background(), l2StreamServiceDB(t, h), func(tx *gorm.DB) error {
		return tx.Exec(`DELETE FROM notifications WHERE number = ?`, deletedNumber).Error
	}); err != nil {
		t.Fatalf("delete notification row %d: %v", deletedNumber, err)
	}
	var remaining int64
	if err := h.DB().Raw(`SELECT count(*) FROM notifications WHERE number = ?`, deletedNumber).Scan(&remaining).Error; err != nil {
		t.Fatalf("count deleted notification row: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("notification row %d still exists after delete", deletedNumber)
	}

	sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}
	obs := reader.observe(t, subscriptionNoEventWait)
	requireNoEvents(t, "deleted notification row", obs)
	requireNoDBConditionErrors(t, obs)

	nextNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "next notice after deleted row",
		Recipients: []string{recipient},
	})
	event := reader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event, fmt.Sprintf("%d", nextNumber))
	notice := decodeEventNotice(t, event)
	if notice.Number != nextNumber || notice.Text != "next notice after deleted row" {
		t.Fatalf("event after deleted row = %+v, want number %d with next text", notice, nextNumber)
	}
}

func TestNotifyEventReadErrorRetries(t *testing.T) {
	fake := &testkit.FakePeers{}
	h, _, _ := setupNotificationHarness(t, testkit.WithPeers(fake))
	const (
		recipient = "engineer-read-error"
		address   = "engineer-read-error@local#read-error"
	)
	engineer := h.Connect("read-error-session-key")
	engineer.Do(t, "session.register", map[string]any{
		"name":          recipient,
		"takeover":      true,
		"project":       project,
		"directory":     h.Repo(project).Path(),
		"peers_address": address,
	}, nil)
	fake.SetMembers(address)
	listed := len(fake.Listed())
	fake.SetRegistered(true)
	h.WaitFor("peers registration listing for read error", func() bool {
		return len(fake.Listed()) > listed
	})
	h.Settle()
	coalesceBaseline := h.Clock().WaitersFor(15 * time.Second)

	sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}

	firstNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "before read failure",
		Recipients: []string{recipient},
	})
	firstEvent := reader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, firstEvent, fmt.Sprintf("%d", firstNumber))
	if got := decodeEventNumber(t, firstEvent); got != firstNumber {
		t.Fatalf("first event number = %d, want %d", got, firstNumber)
	}

	states := &testAnomalyStates{err: errTestAnomalyStates}
	setAnomalyStates(h, states)

	failingNumber := publishDirect(t, h, directNotice{
		Event:      notify.EventAnomaly,
		Text:       "during read failure",
		Recipients: []string{recipient},
		Anomalies:  []int64{7},
	})
	streamErr := reader.awaitStreamError(t, subscriptionRecordTimeout)
	if streamErr.Code != eventsclient.CodeInternalError {
		t.Fatalf("StreamError code = %d, want %d (-32603); %+v",
			streamErr.Code, eventsclient.CodeInternalError, streamErr)
	}
	if streamErr.Message == "" {
		t.Fatal("StreamError message is empty")
	}

	h.WaitFor("read-error coalescing timer", func() bool {
		return h.Clock().WaitersFor(15*time.Second) > coalesceBaseline
	})
	if got := len(fake.Sent()); got != 0 {
		t.Fatalf("peers sent before read-error coalescing expiry = %d, want 0: %+v", got, fake.Sent())
	}
	h.Clock().Advance(15 * time.Second)
	h.Settle()
	wantWake := fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.",
		failingNumber, failingNumber)
	message := h.WaitPeersMessage("peers wake for failing notice", fake, func(m testkit.PeersMessage) bool {
		return m.Address == address && m.Text == wantWake
	})
	if message.Address != address || message.Text != wantWake {
		t.Fatalf("peers wake message = %+v, want address %q text %q", message, address, wantWake)
	}
	if got := len(fake.Sent()); got != 1 {
		t.Fatalf("peers sent after read-error coalescing expiry = %d, want 1: %+v", got, fake.Sent())
	}
	postWakeBaseline := h.Clock().WaitersFor(15 * time.Second)

	lastNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "after read failure",
		Recipients: []string{recipient},
	})
	if lastNumber != failingNumber+1 {
		t.Fatalf("surrounding numbers = %d, %d, want contiguous", failingNumber, lastNumber)
	}
	h.WaitFor("post-failure coalescing timer", func() bool {
		return h.Clock().WaitersFor(15*time.Second) > postWakeBaseline
	})
	obs := reader.observe(t, subscriptionShortWait)
	requireNoEvents(t, "during read failure", obs)

	states.setError(nil)
	events := reader.collectEvents(t, 2, subscriptionRecordTimeout)
	numbers := requireEventNumberSequence(t, events, failingNumber)
	if !slices.Equal(numbers, []int64{failingNumber, lastNumber}) {
		t.Fatalf("recovered event numbers = %v, want [%d %d]", numbers, failingNumber, lastNumber)
	}
	failingNotice := decodeEventNotice(t, events[0])
	if failingNotice.Event != notify.EventAnomaly || !slices.Equal(failingNotice.Anomalies, []int64{7}) {
		t.Fatalf("recovered anomaly payload = %+v, want anomaly [7]", failingNotice)
	}
	lastNotice := decodeEventNotice(t, events[1])
	if lastNotice.Text != "after read failure" {
		t.Fatalf("recovered second payload = %+v, want after-failure text", lastNotice)
	}
	waitNotificationDeliveredAt(t, h, recipient, failingNumber)
	waitNotificationDeliveredAt(t, h, recipient, lastNumber)
	trailing := reader.observe(t, subscriptionShortWait)
	requireNoEvents(t, "after retry recovery", trailing)
	requireNoDBConditionErrors(t, trailing)
	h.Clock().Advance(15 * time.Second)
	h.Settle()
	if got := len(fake.Sent()); got != 1 {
		t.Fatalf("peers sent after recovery coalescing expiry = %d, want 1: %+v", got, fake.Sent())
	}
}

func TestNotifyEventPayloadTrim(t *testing.T) {
	h, architect, _ := setupNotificationHarness(t)
	const recipient = "engineer-payload-trim"
	engineer := h.Session(project, recipient)
	setAnomalyStates(h, &testAnomalyStates{})

	sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}

	bigText := strings.Repeat("<", 4096) + strings.Repeat("\x01", 4096)
	if len(bigText) != 8192 {
		t.Fatalf("big test text length = %d, want 8192", len(bigText))
	}
	bigNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       bigText,
		Recipients: []string{recipient},
	})
	bigEvent := reader.awaitEvent(t, subscriptionReadTimeout)
	if len(bigEvent.Data) > subscriptionPayloadLimit {
		t.Fatalf("trimmed escaped payload length = %d, want <= %d", len(bigEvent.Data), subscriptionPayloadLimit)
	}
	bigFields := eventFields(t, bigEvent)
	requireDetailsOmitted(t, bigFields)
	bigNotice := decodeEventNotice(t, bigEvent)
	if bigNotice.Number != bigNumber || bigNotice.Event != "dependency-met" {
		t.Fatalf("trimmed escaped payload = %+v, want number %d dependency-met", bigNotice, bigNumber)
	}
	if !utf8.ValidString(bigNotice.Text) {
		t.Fatal("trimmed escaped payload text is not valid UTF-8")
	}
	if !strings.HasPrefix(bigText, bigNotice.Text) {
		t.Fatal("trimmed escaped payload text is not a prefix of the original text")
	}
	if len(bigNotice.Text) == 0 || len(bigNotice.Text) >= len(bigText) {
		t.Fatalf("trimmed escaped payload text length = %d, want between 0 and %d", len(bigNotice.Text), len(bigText))
	}

	const shortText = "short body"
	shortNumber := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       shortText,
		Recipients: []string{recipient},
	})
	shortEvent := reader.awaitEvent(t, subscriptionReadTimeout)
	if len(shortEvent.Data) > subscriptionPayloadLimit {
		t.Fatalf("short payload length = %d, want <= %d", len(shortEvent.Data), subscriptionPayloadLimit)
	}
	shortFields := eventFields(t, shortEvent)
	requireNoDetailsOmitted(t, shortFields)
	shortNotice := decodeEventNotice(t, shortEvent)
	if shortNotice.Number != shortNumber || shortNotice.Text != shortText || shortNotice.DetailsOmitted {
		t.Fatalf("short payload = %+v, want unchanged number %d text %q without details_omitted", shortNotice, shortNumber, shortText)
	}

	anomalies := make([]int64, 0, 5000)
	for i := range 5000 {
		anomalies = append(anomalies, int64(100000+i))
	}
	const anomalyText = "short anomaly text"
	anomalyNumber := publishDirect(t, h, directNotice{
		Event:      notify.EventAnomaly,
		Text:       anomalyText,
		Recipients: []string{recipient},
		Anomalies:  anomalies,
	})
	anomalyEvent := reader.awaitEvent(t, subscriptionReadTimeout)
	if len(anomalyEvent.Data) > subscriptionPayloadLimit {
		t.Fatalf("anomaly-heavy payload length = %d, want <= %d", len(anomalyEvent.Data), subscriptionPayloadLimit)
	}
	anomalyFields := eventFields(t, anomalyEvent)
	requireDetailsOmitted(t, anomalyFields)
	for _, key := range []string{"anomalies", "closed_anomalies"} {
		if _, ok := anomalyFields[key]; ok {
			t.Fatalf("anomaly-heavy trimmed payload still carries %q: %s", key, anomalyEvent.Data)
		}
	}
	anomalyNotice := decodeEventNotice(t, anomalyEvent)
	if anomalyNotice.Number != anomalyNumber || anomalyNotice.Text != anomalyText || anomalyNotice.Event != notify.EventAnomaly {
		t.Fatalf("anomaly-heavy payload = %+v, want number %d anomaly text %q", anomalyNotice, anomalyNumber, anomalyText)
	}
	if len(anomalyNotice.Anomalies) != 0 || len(anomalyNotice.ClosedAnomalies) != 0 {
		t.Fatalf("anomaly-heavy payload anomalies = %v closed = %v, want both omitted", anomalyNotice.Anomalies, anomalyNotice.ClosedAnomalies)
	}

	hugeTitle := strings.Repeat("T", 20000)
	hugeItems := createItems(t, architect, []map[string]any{{"kind": "unit", "title": "huge"}})
	if err := dbtx.Write(context.Background(), l2StreamServiceDB(t, h), func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE items SET title = ? WHERE id = ?`, hugeTitle, hugeItems.Items[0].ID).Error
	}); err != nil {
		t.Fatalf("write oversized title directly: %v", err)
	}
	hugeNumber := publishDirect(t, h, directNotice{
		Project:    project,
		Item:       ledger.ItemID(hugeItems.Items[0].ID),
		Event:      "unit-landed",
		Text:       "",
		Recipients: []string{recipient},
	})
	hugeEvent := reader.awaitEvent(t, subscriptionReadTimeout)
	if len(hugeEvent.Data) > subscriptionPayloadLimit {
		t.Fatalf("minimal payload length = %d, want <= %d", len(hugeEvent.Data), subscriptionPayloadLimit)
	}
	hugeFields := eventFields(t, hugeEvent)
	requireDetailsOmitted(t, hugeFields)
	keys := make([]string, 0, len(hugeFields))
	for key := range hugeFields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"at", "details_omitted", "event", "number"}; !slices.Equal(keys, want) {
		t.Fatalf("minimal payload keys = %v, want %v; data %s", keys, want, hugeEvent.Data)
	}
	hugeNotice := decodeEventNotice(t, hugeEvent)
	if hugeNotice.Number != hugeNumber || hugeNotice.Event != "unit-landed" || hugeNotice.Text != "" ||
		hugeNotice.Project != nil || hugeNotice.Item != nil || len(hugeNotice.Recipients) != 0 {
		t.Fatalf("minimal payload = %+v, want only number %d, at, event and details_omitted", hugeNotice, hugeNumber)
	}

	_, body, page := notifyRaw(t, engineer, nil)
	rawObjects := rawNotificationObjects(t, body)
	if len(page.Notifications) != 4 || len(rawObjects) != 4 {
		t.Fatalf("notify.events returned %d notifications, want 4", len(page.Notifications))
	}
	wantNumbers := []int64{bigNumber, shortNumber, anomalyNumber, hugeNumber}
	for i, notification := range page.Notifications {
		if notification.Number != wantNumbers[i] {
			t.Fatalf("notify.events notification %d number = %d, want %d", i, notification.Number, wantNumbers[i])
		}
		if _, ok := rawObjects[i][subscriptionDetailsOmit]; ok {
			t.Fatalf("notify.events notification %d carries %s", i, subscriptionDetailsOmit)
		}
	}
	if got := page.Notifications[0].Text; got != bigText {
		t.Fatalf("notify.events escaped text length = %d, want full %d", len(got), len(bigText))
	}
	if got := page.Notifications[1].Text; got != shortText {
		t.Fatalf("notify.events short text = %q, want %q", got, shortText)
	}
	if got := page.Notifications[2].Anomalies; len(got) != len(anomalies) || got[0] != anomalies[0] || got[len(got)-1] != anomalies[len(anomalies)-1] {
		t.Fatalf("notify.events anomaly list length = %d, want %d intact", len(got), len(anomalies))
	}
	if item := page.Notifications[3].Item; item == nil || item.Title != hugeTitle {
		t.Fatalf("notify.events huge item = %+v, want full title of length %d", item, len(hugeTitle))
	}
	var rawAnomaly struct {
		Anomalies []int64 `json:"anomalies"`
	}
	if err := json.Unmarshal(rawObjects[2]["anomalies"], &rawAnomaly.Anomalies); err != nil {
		t.Fatalf("decode raw anomaly list: %v", err)
	}
	if len(rawAnomaly.Anomalies) != len(anomalies) {
		t.Fatalf("raw notify.events anomaly list length = %d, want %d", len(rawAnomaly.Anomalies), len(anomalies))
	}
}

func TestNotifyEventPaginationNoHoles(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const (
		recipient = "engineer-pagination"
		total     = 105
	)
	engineer := h.Session(project, recipient)
	for i := range total {
		publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       fmt.Sprintf("pagination notice %03d", i+1),
			Recipients: []string{recipient},
		})
	}

	sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}
	events := reader.collectEvents(t, total, subscriptionCollectTimeout)
	numbers := requireEventNumberSequence(t, events, 1)
	if len(numbers) != total || numbers[0] != 1 || numbers[len(numbers)-1] != total {
		t.Fatalf("paginated numbers = first %d last %d count %d, want 1..%d", numbers[0], numbers[len(numbers)-1], len(numbers), total)
	}
	obs := reader.observe(t, subscriptionShortWait)
	requireNoEvents(t, "after pagination completion", obs)
	requireNoDBConditionErrors(t, obs)
}
