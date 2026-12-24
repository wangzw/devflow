package notices

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

func TestNoticeSubscriptionWrittenReport(t *testing.T) {
	recorder := &subscriptionMetricRecorder{}
	h, architect, commit := setupNotificationHarness(t, testkit.WithRecorder(recorder))
	const recipient = "engineer-subscription-written-report"
	engineer := h.Session(project, recipient)

	ids := createAndLand(t, architect, recipient, []string{"subscription written report"}, commit)
	h.Settle()
	number1 := latestNotificationNumber(t, h)
	createdAt1 := notificationCreatedAt(t, h, number1)
	if want := number1; want <= 0 {
		t.Fatalf("notification number = %d, want positive", want)
	}

	h.Clock().Advance(2 * time.Second)
	writtenAt1 := h.Clock().Now().UTC()
	readsBefore := notifyStateTableRows(t, h.DB(), "notify_reads", "session_id")

	sub1, stop1 := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader1 := newSubscriptionReader(t, sub1)
	active1 := reader1.requireActive(t, subscriptionReadTimeout)
	if active1.Cursor != "0" || active1.Truncated {
		t.Fatalf("first Active = %+v, want cursor 0 not truncated", active1)
	}
	event1 := reader1.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event1, strconv.FormatInt(number1, 10))
	notice1 := decodeEventNotice(t, event1)
	if notice1.Number != number1 || notice1.Event != "unit-landed" ||
		notice1.Item == nil || notice1.Item.ID != ids[0] {
		t.Fatalf("first event = %+v, want unit-landed notification %d for item %d", notice1, number1, ids[0])
	}

	subscriptionSamples := waitDeliverySampleCount(t, h, recorder, "subscription", 1)
	sample1 := subscriptionSamples[0]
	requireDeliveryMetricLabels(t, sample1, project, "subscription")
	delivered1 := notificationDeliveredAt(t, h, recipient, number1)
	if delivered1 == nil || !delivered1.Equal(writtenAt1) {
		t.Fatalf("first delivered_at = %v, want written time %v", delivered1, writtenAt1)
	}
	wantLatency1 := delivered1.Sub(createdAt1).Seconds()
	if math.Abs(sample1.seconds-wantLatency1) > 1e-9 || math.Abs(sample1.seconds-2) > 1e-6 {
		t.Fatalf("first sample seconds = %v, want %v (2 seconds)", sample1.seconds, wantLatency1)
	}
	readsAfter := notifyStateTableRows(t, h.DB(), "notify_reads", "session_id")
	if !reflect.DeepEqual(readsAfter, readsBefore) {
		t.Errorf("subscription push changed notify_reads:\nbefore %+v\nafter  %+v", readsBefore, readsAfter)
	}
	stopSubscriptionAndWait(t, h, stop1)

	number2 := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "second subscription notice",
		Recipients: []string{recipient},
	})
	createdAt2 := notificationCreatedAt(t, h, number2)
	h.Clock().Advance(time.Second)
	writtenAt2 := h.Clock().Now().UTC()

	sub2, stop2 := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader2 := newSubscriptionReader(t, sub2)
	active2 := reader2.requireActive(t, subscriptionReadTimeout)
	if active2.Cursor != "0" || active2.Truncated {
		t.Fatalf("resubscribed Active = %+v, want cursor 0 not truncated", active2)
	}
	events2 := reader2.collectEvents(t, 2, subscriptionReadTimeout)
	numbers2 := requireEventNumberSequence(t, events2, number1)
	if !slices.Equal(numbers2, []int64{number1, number2}) {
		t.Fatalf("resubscribed event numbers = %v, want [%d %d]", numbers2, number1, number2)
	}

	subscriptionSamples = waitDeliverySampleCount(t, h, recorder, "subscription", 2)
	sample2 := subscriptionSamples[1]
	requireDeliveryMetricLabels(t, sample2, project, "subscription")
	if got := notificationDeliveredAt(t, h, recipient, number1); got == nil || !got.Equal(*delivered1) {
		t.Fatalf("resubscribed delivered_at for %d = %v, want unchanged %v", number1, got, *delivered1)
	}
	delivered2 := notificationDeliveredAt(t, h, recipient, number2)
	if delivered2 == nil || !delivered2.Equal(writtenAt2) {
		t.Fatalf("second delivered_at = %v, want written time %v", delivered2, writtenAt2)
	}
	wantLatency2 := delivered2.Sub(createdAt2).Seconds()
	if math.Abs(sample2.seconds-wantLatency2) > 1e-9 || math.Abs(sample2.seconds-1) > 1e-6 {
		t.Fatalf("second sample seconds = %v, want %v (1 second)", sample2.seconds, wantLatency2)
	}
	stopSubscriptionAndWait(t, h, stop2)

	number3 := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "query delivered notice",
		Recipients: []string{recipient},
	})
	createdAt3 := notificationCreatedAt(t, h, number3)
	h.Clock().Advance(2 * time.Second)
	queryAt := h.Clock().Now().UTC()
	_, _, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	if len(page.Notifications) != 3 {
		t.Fatalf("notify.events returned %d notifications, want 3", len(page.Notifications))
	}
	delivered3 := notificationDeliveredAt(t, h, recipient, number3)
	if delivered3 == nil || !delivered3.Equal(queryAt) {
		t.Fatalf("query delivered_at for %d = %v, want %v", number3, delivered3, queryAt)
	}
	pollSamples := waitDeliverySampleCount(t, h, recorder, "poll", 1)
	if got := recorder.deliverySamples(); len(got) != 3 {
		t.Fatalf("delivery samples after query = %+v, want 2 subscription and 1 poll", got)
	}
	sample3 := pollSamples[0]
	requireDeliveryMetricLabels(t, sample3, project, "poll")
	wantLatency3 := queryAt.Sub(createdAt3).Seconds()
	if math.Abs(sample3.seconds-wantLatency3) > 1e-9 || math.Abs(sample3.seconds-2) > 1e-6 {
		t.Fatalf("query sample seconds = %v, want %v (2 seconds)", sample3.seconds, wantLatency3)
	}

	number4 := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "replayed delivered notice",
		Recipients: []string{recipient},
	})
	createdAt4 := notificationCreatedAt(t, h, number4)
	h.Clock().Advance(time.Second)
	writtenAt4 := h.Clock().Now().UTC()

	sub3, stop3 := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader3 := newSubscriptionReader(t, sub3)
	active3 := reader3.requireActive(t, subscriptionReadTimeout)
	if active3.Cursor != "0" || active3.Truncated {
		t.Fatalf("replay Active = %+v, want cursor 0 not truncated", active3)
	}
	events3 := reader3.collectEvents(t, 4, subscriptionReadTimeout)
	numbers3 := requireEventNumberSequence(t, events3, number1)
	if !slices.Equal(numbers3, []int64{number1, number2, number3, number4}) {
		t.Fatalf("replayed event numbers = %v, want [%d %d %d %d]",
			numbers3, number1, number2, number3, number4)
	}
	subscriptionSamples = waitDeliverySampleCount(t, h, recorder, "subscription", 3)
	sample4 := subscriptionSamples[2]
	requireDeliveryMetricLabels(t, sample4, project, "subscription")
	if got := notificationDeliveredAt(t, h, recipient, number3); got == nil || !got.Equal(*delivered3) {
		t.Fatalf("replayed delivered_at for %d = %v, want unchanged %v", number3, got, *delivered3)
	}
	if got := deliverySamplesByChannel(recorder.snapshot(), "poll"); len(got) != 1 {
		t.Fatalf("poll samples after replay = %+v, want still 1", got)
	}
	delivered4 := notificationDeliveredAt(t, h, recipient, number4)
	if delivered4 == nil || !delivered4.Equal(writtenAt4) {
		t.Fatalf("fourth delivered_at = %v, want written time %v", delivered4, writtenAt4)
	}
	wantLatency4 := delivered4.Sub(createdAt4).Seconds()
	if math.Abs(sample4.seconds-wantLatency4) > 1e-9 || math.Abs(sample4.seconds-1) > 1e-6 {
		t.Fatalf("fourth sample seconds = %v, want %v (1 second)", sample4.seconds, wantLatency4)
	}
	stopSubscriptionAndWait(t, h, stop3)

	number5 := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "future created notice",
		Recipients: []string{recipient},
	})
	futureCreatedAt := notificationCreatedAt(t, h, number5).Add(time.Hour)
	if err := h.DB().Exec(
		`UPDATE notifications SET created_at = ? WHERE number = ?`,
		futureCreatedAt, number5,
	).Error; err != nil {
		t.Fatalf("updating notification %d created_at: %v", number5, err)
	}
	createdAt5 := notificationCreatedAt(t, h, number5)
	if !createdAt5.Equal(futureCreatedAt) {
		t.Fatalf("notification %d created_at = %v, want %v", number5, createdAt5, futureCreatedAt)
	}
	if got := notificationDeliveredAt(t, h, recipient, number5); got != nil {
		t.Fatalf("notification %d delivered_at before subscription = %v, want NULL", number5, got)
	}

	cursor5 := strconv.FormatInt(number4, 10)
	sub4, stop4 := subscribe(t, engineer, notifyStreamRequest(cursorString(cursor5)))
	reader4 := newSubscriptionReader(t, sub4)
	active4 := reader4.requireActive(t, subscriptionReadTimeout)
	if active4.Cursor != cursor5 || active4.Truncated {
		t.Fatalf("fifth Active = %+v, want cursor %q not truncated", active4, cursor5)
	}
	event5 := reader4.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event5, strconv.FormatInt(number5, 10))
	notice5 := decodeEventNotice(t, event5)
	if notice5.Number != number5 || notice5.Text != "future created notice" {
		t.Fatalf("fifth event = %+v, want notification %d", notice5, number5)
	}
	subscriptionSamples = waitDeliverySampleCount(t, h, recorder, "subscription", 4)
	sample5 := subscriptionSamples[3]
	requireDeliveryMetricLabels(t, sample5, project, "subscription")
	delivered5 := notificationDeliveredAt(t, h, recipient, number5)
	if delivered5 == nil {
		t.Fatalf("notification %d delivered_at = NULL, want a time", number5)
	}
	if !delivered5.Before(futureCreatedAt) {
		t.Fatalf("notification %d delivered_at = %v, want before future created_at %v",
			number5, delivered5, futureCreatedAt)
	}
	if sample5.seconds != 0 {
		t.Fatalf("negative latency sample seconds = %v, want 0", sample5.seconds)
	}
	if got := deliverySamplesByChannel(recorder.snapshot(), "poll"); len(got) != 1 {
		t.Fatalf("poll samples after negative latency = %+v, want still 1", got)
	}
	stopSubscriptionAndWait(t, h, stop4)
}

func TestNoticeSubscriptionWrittenFailure(t *testing.T) {
	recorder := &subscriptionMetricRecorder{}
	fault := &notificationRecipientFault{}
	h, _, _ := setupNotificationHarness(t,
		testkit.WithRecorder(recorder),
		testkit.WithPlugins(fault.Plugin()),
	)
	const recipient = "engineer-subscription-written-failure"
	engineer := h.Session(project, recipient)

	number := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "subscription written failure",
		Recipients: []string{recipient},
	})
	createdAt := notificationCreatedAt(t, h, number)
	h.Clock().Advance(2 * time.Second)
	writtenAt := h.Clock().Now().UTC()

	fault.SetActive(true)
	sub, stop := subscribe(t, engineer, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, sub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
	}
	event := reader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event, strconv.FormatInt(number, 10))
	notice := decodeEventNotice(t, event)
	if notice.Number != number || notice.Text != "subscription written failure" {
		t.Fatalf("event = %+v, want notification %d", notice, number)
	}

	h.WaitFor("notification_recipients update failure", func() bool { return fault.Failed() > 0 })
	waitForServiceLog(t, h, "write subscription delivery failed", func(level, msg string) bool {
		return strings.EqualFold(level, "WARN") && msg == "notify: write subscription delivery failed"
	})
	if got := notificationDeliveredAt(t, h, recipient, number); got != nil {
		t.Fatalf("delivered_at after failed Written = %v, want NULL", got)
	}
	if got := recorder.deliverySamples(); len(got) != 0 {
		t.Fatalf("delivery samples after failed Written = %+v, want none", got)
	}
	stopSubscriptionAndWait(t, h, stop)
	fault.SetActive(false)

	_, _, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	if len(page.Notifications) != 1 || page.Notifications[0].Number != number {
		t.Fatalf("notify.events after failed Written = %+v, want notification %d", page, number)
	}
	delivered := notificationDeliveredAt(t, h, recipient, number)
	if delivered == nil || !delivered.Equal(writtenAt) {
		t.Fatalf("delivered_at after query = %v, want query time %v", delivered, writtenAt)
	}
	pollSamples := waitDeliverySampleCount(t, h, recorder, "poll", 1)
	if got := recorder.deliverySamples(); len(got) != 1 {
		t.Fatalf("delivery samples after query = %+v, want only the poll sample", got)
	}
	requireDeliveryMetricLabels(t, pollSamples[0], project, "poll")
	wantLatency := writtenAt.Sub(createdAt).Seconds()
	if math.Abs(pollSamples[0].seconds-wantLatency) > 1e-9 || math.Abs(pollSamples[0].seconds-2) > 1e-6 {
		t.Fatalf("query sample seconds = %v, want %v (2 seconds)", pollSamples[0].seconds, wantLatency)
	}
}

func TestNoticeSubscriptionRecheckImmediateEnd(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const name = "engineer-subscription-recheck"
	old := h.Session(project, name)

	oldSub, _ := subscribe(t, old, notifyStreamRequest(cursorString("0")))
	reader := newSubscriptionReader(t, oldSub)
	active := reader.requireActive(t, subscriptionReadTimeout)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("old Active = %+v, want cursor 0 not truncated", active)
	}

	replacement := h.Session(project, name)
	if replacement == nil {
		t.Fatal("replacement session is nil")
	}
	terminated := reader.awaitTerminated(t, subscriptionReadTimeout)
	requireTakenOverTerminated(t, terminated)
}

func TestNoticeSubscriptionNoPushAfterTakeover(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const name = "engineer-subscription-no-push"
	old := h.Session(project, name)

	oldSub, _ := subscribe(t, old, notifyStreamRequest(cursorString("0")))
	oldReader := newSubscriptionReader(t, oldSub)
	oldActive := oldReader.requireActive(t, subscriptionReadTimeout)
	if oldActive.Cursor != "0" || oldActive.Truncated {
		t.Fatalf("old Active = %+v, want cursor 0 not truncated", oldActive)
	}

	preNumber := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "notice before takeover",
		Recipients: []string{name},
	})
	preEvent := oldReader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, preEvent, strconv.FormatInt(preNumber, 10))
	preNotice := decodeEventNotice(t, preEvent)
	if preNotice.Number != preNumber || preNotice.Text != "notice before takeover" {
		t.Fatalf("pre-takeover event = %+v, want notification %d", preNotice, preNumber)
	}
	_ = waitNotificationDeliveredAt(t, h, name, preNumber)

	replacement := h.Session(project, name)
	requireTakenOverSubscriptionOpen(t, old)

	preCursor := strconv.FormatInt(preNumber, 10)
	newSub, _ := subscribe(t, replacement, notifyStreamRequest(cursorString(preCursor)))
	newReader := newSubscriptionReader(t, newSub)
	newActive := newReader.requireActive(t, subscriptionReadTimeout)
	if newActive.Cursor != preCursor || newActive.Truncated {
		t.Fatalf("new Active = %+v, want cursor %q not truncated", newActive, preCursor)
	}

	newNumber := publishDirect(t, h, directNotice{
		Project:    project,
		Event:      "dependency-met",
		Text:       "notice after takeover",
		Recipients: []string{name},
	})
	newEvent := newReader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, newEvent, strconv.FormatInt(newNumber, 10))
	newNotice := decodeEventNotice(t, newEvent)
	if newNotice.Number != newNumber || newNotice.Text != "notice after takeover" {
		t.Fatalf("post-takeover event = %+v, want notification %d", newNotice, newNumber)
	}

	obs := oldReader.observe(t, subscriptionNoEventWait)
	requireNoEvents(t, "old subscription after takeover", obs)
	if obs.terminated != nil {
		requireTakenOverTerminated(t, *obs.terminated)
	}
}
