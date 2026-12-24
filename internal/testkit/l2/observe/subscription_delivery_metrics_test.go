package observe

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

func observeDeliveryHistogramFromDoc(t *testing.T, doc *observeMetricsDocument,
	project, channel string,
) (observeMetricsHistogram, bool) {
	t.Helper()
	family, ok := doc.ByName[observeSubscriptionMetric]
	if !ok {
		return observeMetricsHistogram{}, false
	}
	labels := map[string]string{"project": project, "channel": channel}
	for _, sample := range family.Samples {
		if observeMetricsSameLabels(observeMetricsLabelsWithout(sample.Labels, "le"), labels) {
			return doc.histogram(t, observeSubscriptionMetric, labels), true
		}
	}
	return observeMetricsHistogram{}, false
}

func waitObserveDeliveryHistogram(t *testing.T, f *observeL2Fixture, project, channel string,
) (*observeMetricsDocument, observeMetricsHistogram) {
	t.Helper()
	deadline := time.Now().Add(observeL2Timeout)
	for {
		resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(project))
		doc := requireObserveMetricsSuccess(t, resp)
		if histogram, ok := observeDeliveryHistogramFromDoc(t, doc, project, channel); ok {
			return doc, histogram
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for %s %s histogram; body:\n%s",
				observeL2Timeout, observeSubscriptionMetric, channel, doc.Body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func observeNotifyEventsCall(t *testing.T, s *testkit.FakeSession, args map[string]any) testkit.NotificationList {
	t.Helper()
	r := s.Call("notify.events", args)
	if r.Err != nil {
		t.Fatalf("notify.events failed: %v", r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("notify.events status = %d code = %q body %s, want 200", r.Status, r.Code, r.Body)
	}
	var list testkit.NotificationList
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatalf("decoding notify.events body %s: %v", r.Body, err)
	}
	return list
}

func requireObserveListHasNumber(t *testing.T, what string, list testkit.NotificationList, number int64) {
	t.Helper()
	for _, notification := range list.Notifications {
		if notification.Number == number {
			return
		}
	}
	t.Fatalf("%s notifications = %+v, want notification %d", what, list.Notifications, number)
}

func observeRecipientDeliveredAt(t *testing.T, h *testkit.Harness, recipient string, number int64) time.Time {
	t.Helper()
	var rows []struct {
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := h.DB().Raw(
		`SELECT r.delivered_at
		FROM notification_recipients r
		JOIN sessions s ON s.id = r.session_id
		WHERE s.name = ? AND r.number = ?`,
		recipient, number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading delivered_at for %q notification %d: %v", recipient, number, err)
	}
	if len(rows) != 1 || rows[0].DeliveredAt == nil {
		t.Fatalf("delivered_at for %q notification %d = %+v, want a time", recipient, number, rows)
	}
	return *rows[0].DeliveredAt
}

// TestObserveSubscriptionDeliveryMetricsChannels checks the metrics endpoint
// output for the poll, poll_after_wake and subscription delivery channels, that
// repeated deliveries add no samples, and that a pushed query after a
// subscription write records no new sample.
func TestObserveSubscriptionDeliveryMetricsChannels(t *testing.T) {
	f := startObserveMetricsFixture(t, nil)
	const (
		pollRecipient = "engineer-observe-delivery-poll"
		wakeRecipient = "engineer-observe-delivery-woken"
		subRecipient  = "engineer-observe-delivery-subscription"
	)
	pollSession := f.H.Session(f.A.Name, pollRecipient)
	wakeSession := f.H.Session(f.A.Name, wakeRecipient)
	subSession := f.H.Session(f.A.Name, subRecipient)

	pollNumber := publishObserveSubscriptionNotice(t, f.H, f.A.Name, pollRecipient, "observe poll delivery notice")
	f.H.Clock().Advance(2 * time.Second)
	pollList := observeNotifyEventsCall(t, pollSession, map[string]any{"after": 0})
	requireObserveListHasNumber(t, "poll query", pollList, pollNumber)
	pollLatency := observeSubscriptionDeliveryLatency(t, f.H, pollRecipient, pollNumber)
	if math.Abs(pollLatency-2) > 1e-6 {
		t.Fatalf("poll delivery latency = %v seconds, want 2", pollLatency)
	}
	_, pollHistogram := waitObserveDeliveryHistogram(t, f, f.A.Name, "poll")
	requireObserveSubscriptionHistogramValue(t, pollHistogram, pollLatency, 1)

	wakeNumber := publishObserveSubscriptionNotice(t, f.H, f.A.Name, wakeRecipient, "observe poll after wake notice")
	f.H.Clock().Advance(3 * time.Second)
	wokenList := observeNotifyEventsCall(t, wakeSession, map[string]any{"after": 0, "woken": 1})
	requireObserveListHasNumber(t, "poll_after_wake query", wokenList, wakeNumber)
	wakeLatency := observeSubscriptionDeliveryLatency(t, f.H, wakeRecipient, wakeNumber)
	if math.Abs(wakeLatency-3) > 1e-6 {
		t.Fatalf("poll_after_wake delivery latency = %v seconds, want 3", wakeLatency)
	}
	_, wakeHistogram := waitObserveDeliveryHistogram(t, f, f.A.Name, "poll_after_wake")
	requireObserveSubscriptionHistogramValue(t, wakeHistogram, wakeLatency, 1)

	subNumber := publishObserveSubscriptionNotice(t, f.H, f.A.Name, subRecipient, "observe subscription delivery notice")
	f.H.Clock().Advance(4 * time.Second)
	sub, stop := openObserveSubscription(t, subSession)
	defer stop()
	event := awaitObserveSubscriptionEvent(t, sub, observeL2Timeout)
	if want := strconv.FormatInt(subNumber, 10); event.Cursor != want {
		t.Fatalf("subscription event cursor = %q, want %q", event.Cursor, want)
	}
	_, subHistogram := waitObserveDeliveryHistogram(t, f, f.A.Name, "subscription")
	subLatency := observeSubscriptionDeliveryLatency(t, f.H, subRecipient, subNumber)
	if math.Abs(subLatency-4) > 1e-6 {
		t.Fatalf("subscription delivery latency = %v seconds, want 4", subLatency)
	}
	requireObserveSubscriptionHistogramValue(t, subHistogram, subLatency, 1)

	expected := map[string]float64{
		"poll":            pollLatency,
		"poll_after_wake": wakeLatency,
		"subscription":    subLatency,
	}
	requireObserveDeliveryChannels := func(doc *observeMetricsDocument) {
		t.Helper()
		requireObserveMetricsCatalogOnly(t, doc)
		requireObserveMetricsSorted(t, doc)
		requireObserveMetricsProjectOnly(t, doc, f.A.Name)
		family := doc.ByName[observeSubscriptionMetric]
		if family == nil {
			t.Fatalf("metrics output lacks %s", observeSubscriptionMetric)
		}
		if family.Type != "histogram" {
			t.Fatalf("%s TYPE = %q, want histogram", observeSubscriptionMetric, family.Type)
		}
		seenChannels := make(map[string]bool)
		for _, sample := range family.Samples {
			base := observeMetricsLabelsWithout(sample.Labels, "le")
			if len(base) != 2 {
				t.Errorf("%s sample has labels %v, want project and channel only: %q",
					observeSubscriptionMetric, base, sample.Line)
				continue
			}
			if base["project"] != f.A.Name {
				t.Errorf("%s sample project = %q, want %q: %q",
					observeSubscriptionMetric, base["project"], f.A.Name, sample.Line)
			}
			if _, ok := expected[base["channel"]]; !ok {
				t.Errorf("%s sample channel = %q, want one of poll, poll_after_wake, subscription: %q",
					observeSubscriptionMetric, base["channel"], sample.Line)
				continue
			}
			seenChannels[base["channel"]] = true
		}
		for channel, latency := range expected {
			if !seenChannels[channel] {
				t.Errorf("%s lacks %q channel samples for project %q", observeSubscriptionMetric, channel, f.A.Name)
				continue
			}
			histogram := doc.histogram(t, observeSubscriptionMetric,
				map[string]string{"project": f.A.Name, "channel": channel})
			requireObserveSubscriptionHistogramValue(t, histogram, latency, 1)
		}
	}

	baselineDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name)))
	requireObserveDeliveryChannels(baselineDoc)

	// Repeated poll and poll_after_wake deliveries return the same notification
	// but must not add another sample.
	pollAgain := observeNotifyEventsCall(t, pollSession, map[string]any{"after": 0})
	requireObserveListHasNumber(t, "repeated poll query", pollAgain, pollNumber)
	wokenAgain := observeNotifyEventsCall(t, wakeSession, map[string]any{"after": 0, "woken": 1})
	requireObserveListHasNumber(t, "repeated poll_after_wake query", wokenAgain, wakeNumber)
	repeatedDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name)))
	requireObserveDeliveryChannels(repeatedDoc)

	// The subscription already wrote this notification. A pushed query can
	// query it again through poll_after_wake but must not add a sample.
	deliveredBeforePushed := observeRecipientDeliveredAt(t, f.H, subRecipient, subNumber)
	pushedList := observeNotifyEventsCall(t, subSession, map[string]any{
		"after": 0, "pushed": subNumber,
	})
	requireObserveListHasNumber(t, "pushed query after subscription write", pushedList, subNumber)
	deliveredAfterPushed := observeRecipientDeliveredAt(t, f.H, subRecipient, subNumber)
	if !deliveredAfterPushed.Equal(deliveredBeforePushed) {
		t.Fatalf("delivered_at after pushed query = %v, want unchanged %v",
			deliveredAfterPushed, deliveredBeforePushed)
	}
	pushedDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name)))
	requireObserveDeliveryChannels(pushedDoc)
}
