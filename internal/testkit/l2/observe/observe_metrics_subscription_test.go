package observe

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/mcp/eventsclient"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	observeSubscriptionEventName = "notify.event"
	observeSubscriptionMetric    = "devflow_notification_delivery_seconds"
)

func openObserveSubscription(t *testing.T, s *testkit.FakeSession) (*eventsclient.Subscription, func()) {
	t.Helper()
	cursor := "0"
	ctx, cancel := context.WithTimeout(context.Background(), observeL2Timeout)
	sub, err := s.Subscribe(ctx, eventsclient.StreamRequest{
		Name:   observeSubscriptionEventName,
		Cursor: &cursor,
	})
	if err != nil {
		cancel()
		t.Fatalf("opening %s subscription: %v", observeSubscriptionEventName, err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = sub.Close()
			cancel()
		})
	}
	t.Cleanup(stop)
	return sub, stop
}

func awaitObserveSubscriptionEvent(t *testing.T, sub *eventsclient.Subscription, timeout time.Duration) eventsclient.Event {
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
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-results:
		if res.err != nil {
			t.Fatalf("reading %s subscription frame: %v", observeSubscriptionEventName, res.err)
		}
		event, ok := res.frame.(eventsclient.Event)
		if !ok {
			t.Fatalf("received %T while waiting for %s Event", res.frame, observeSubscriptionEventName)
		}
		if event.Name != observeSubscriptionEventName {
			t.Fatalf("event name = %q, want %q", event.Name, observeSubscriptionEventName)
		}
		return event
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for %s Event", timeout, observeSubscriptionEventName)
		return eventsclient.Event{}
	}
}

func publishObserveSubscriptionNotice(t *testing.T, h *testkit.Harness, projectName, recipient, text string) int64 {
	t.Helper()
	sessions := testkit.Resolve[session.Service](h)
	ext := testkit.Resolve[external.Service](h)
	svc := testkit.Resolve[notify.Service](h)
	db := testkit.Resolve[speeddb.Database](h).DB()

	var projectID external.ProjectID
	var recipientID session.SessionID
	err := dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		project, findErr := ext.Find(tx, projectName)
		if findErr != nil {
			return findErr
		}
		projectID = project.ID
		sessionRow, byNameErr := sessions.ByName(tx, recipient)
		if byNameErr != nil {
			return byNameErr
		}
		recipientID = sessionRow.ID
		return nil
	})
	if err != nil {
		t.Fatalf("resolving project %q or recipient %q: %v", projectName, recipient, err)
	}

	var number int64
	err = dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = svc.Publish(tx, notify.Notice{
			Project:    projectID,
			Event:      "dependency-met",
			Text:       text,
			Recipients: []session.SessionID{recipientID},
		})
		return publishErr
	})
	if err != nil {
		t.Fatalf("publishing subscription notice for %q: %v", recipient, err)
	}
	if number <= 0 {
		t.Fatalf("published notification number = %d, want positive", number)
	}
	return number
}

func observeSubscriptionDeliveryLatency(t *testing.T, h *testkit.Harness, recipient string, number int64) float64 {
	t.Helper()
	var rows []struct {
		CreatedAt   time.Time  `gorm:"column:created_at"`
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := h.DB().Raw(
		`SELECT n.created_at, r.delivered_at
		FROM notifications n
		JOIN notification_recipients r ON r.number = n.number
		JOIN sessions s ON s.id = r.session_id
		WHERE s.name = ? AND r.number = ?`,
		recipient, number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading delivery times for %q notification %d: %v", recipient, number, err)
	}
	if len(rows) != 1 {
		t.Fatalf("delivery time rows for %q notification %d = %d, want 1", recipient, number, len(rows))
	}
	if rows[0].DeliveredAt == nil {
		t.Fatalf("delivered_at for %q notification %d = NULL, want a time", recipient, number)
	}
	seconds := rows[0].DeliveredAt.Sub(rows[0].CreatedAt).Seconds()
	if seconds < 0 {
		seconds = 0
	}
	return seconds
}

func observeSubscriptionHistogramFromDoc(t *testing.T, doc *observeMetricsDocument, project string) (observeMetricsHistogram, bool) {
	t.Helper()
	family, ok := doc.ByName[observeSubscriptionMetric]
	if !ok {
		return observeMetricsHistogram{}, false
	}
	labels := map[string]string{"project": project, "channel": "subscription"}
	for _, sample := range family.Samples {
		if observeMetricsSameLabels(observeMetricsLabelsWithout(sample.Labels, "le"), labels) {
			return doc.histogram(t, observeSubscriptionMetric, labels), true
		}
	}
	return observeMetricsHistogram{}, false
}

func waitObserveSubscriptionHistogram(
	t *testing.T, f *observeL2Fixture, project string,
) (*observeMetricsDocument, observeMetricsHistogram) {
	t.Helper()
	deadline := time.Now().Add(observeL2Timeout)
	for {
		resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(project))
		doc := requireObserveMetricsSuccess(t, resp)
		if histogram, ok := observeSubscriptionHistogramFromDoc(t, doc, project); ok {
			return doc, histogram
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for %s subscription histogram; body:\n%s",
				observeL2Timeout, observeSubscriptionMetric, doc.Body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func requireObserveSubscriptionHistogramValue(t *testing.T, histogram observeMetricsHistogram,
	wantLatency float64, wantCount uint64,
) {
	t.Helper()
	wantBounds := []float64{0.1, 0.5, 1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 14400}
	if !slices.Equal(histogram.Bounds, wantBounds) {
		t.Fatalf("delivery histogram bounds = %v, want %v", histogram.Bounds, wantBounds)
	}
	if histogram.Count != wantCount {
		t.Fatalf("delivery histogram count = %d, want %d", histogram.Count, wantCount)
	}
	if math.Abs(histogram.Sum-wantLatency*float64(wantCount)) > 1e-9 {
		t.Fatalf("delivery histogram sum = %v, want %v", histogram.Sum, wantLatency*float64(wantCount))
	}
	for index, bound := range histogram.Bounds {
		want := uint64(0)
		if wantLatency <= bound {
			want = wantCount
		}
		if histogram.Counts[index] != want {
			t.Fatalf("delivery histogram bucket le=%v count = %d, want %d",
				bound, histogram.Counts[index], want)
		}
	}
}

func requireObserveMetricsProjectOnly(t *testing.T, doc *observeMetricsDocument, project string) {
	t.Helper()
	for _, family := range doc.Families {
		for _, sample := range family.Samples {
			if got, ok := sample.Labels["project"]; ok && got != project {
				t.Errorf("metric %q leaked project %q, want only %q: %q",
					family.Name, got, project, sample.Line)
			}
		}
	}
	projects := observeMetricsProjectLabels(doc)
	if len(projects) != 1 {
		t.Errorf("metrics project labels = %v, want only %q", projects, project)
	}
	if _, ok := projects[project]; !ok {
		t.Errorf("metrics project labels = %v, want %q", projects, project)
	}
}

func TestObserveMetricsNotificationDeliverySubscription(t *testing.T) {
	f := startObserveMetricsFixture(t, nil)
	f.addProject(observeL2ProjectB)

	const recipient = "engineer-observe-subscription"
	engineer := f.H.Session(f.A.Name, recipient)
	sub, stop := openObserveSubscription(t, engineer)
	defer stop()

	const noticeText = "observe subscription delivery notice"
	number := publishObserveSubscriptionNotice(t, f.H, f.A.Name, recipient, noticeText)
	event := awaitObserveSubscriptionEvent(t, sub, observeL2Timeout)
	if want := strconv.FormatInt(number, 10); event.Cursor != want {
		t.Fatalf("subscription event cursor = %q, want %q", event.Cursor, want)
	}
	var payload struct {
		Number int64  `json:"number"`
		Event  string `json:"event"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatalf("decoding subscription event data %s: %v", event.Data, err)
	}
	if payload.Number != number || payload.Event != "dependency-met" || payload.Text != noticeText {
		t.Fatalf("subscription event payload = %+v, want number %d dependency-met text", payload, number)
	}

	doc, histogram := waitObserveSubscriptionHistogram(t, f, f.A.Name)
	latency := observeSubscriptionDeliveryLatency(t, f.H, recipient, number)
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)
	requireObserveSubscriptionHistogramValue(t, histogram, latency, 1)

	family := doc.ByName[observeSubscriptionMetric]
	if family == nil {
		t.Fatalf("metrics output lacks %s", observeSubscriptionMetric)
	}
	for _, sample := range family.Samples {
		base := observeMetricsLabelsWithout(sample.Labels, "le")
		if base["project"] != f.A.Name || base["channel"] != "subscription" {
			continue
		}
		if len(base) != 2 {
			t.Errorf("subscription delivery sample has extra labels %v: %q", base, sample.Line)
		}
	}
	requireObserveMetricsProjectOnly(t, doc, f.A.Name)

	allDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithoutProject()))
	requireObserveMetricsCatalogOnly(t, allDoc)
	requireObserveMetricsSorted(t, allDoc)
	allProjects := observeMetricsProjectLabels(allDoc)
	for _, project := range []string{f.A.Name, observeL2ProjectB} {
		if _, ok := allProjects[project]; !ok {
			t.Errorf("all-projects metrics labels = %v, lack %q", allProjects, project)
		}
	}
	allHistogram, ok := observeSubscriptionHistogramFromDoc(t, allDoc, f.A.Name)
	if !ok {
		t.Fatalf("all-projects metrics output lacks %s subscription series for %q", observeSubscriptionMetric, f.A.Name)
	}
	requireObserveSubscriptionHistogramValue(t, allHistogram, latency, 1)

	bDoc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithProject(observeL2ProjectB)))
	requireObserveMetricsCatalogOnly(t, bDoc)
	requireObserveMetricsSorted(t, bDoc)
	requireObserveMetricsProjectOnly(t, bDoc, observeL2ProjectB)
	if _, ok := observeSubscriptionHistogramFromDoc(t, bDoc, f.A.Name); ok {
		t.Fatalf("project %q filter leaked subscription histogram for %q", observeL2ProjectB, f.A.Name)
	}
	if family, ok := bDoc.ByName[observeSubscriptionMetric]; ok {
		for _, sample := range family.Samples {
			if sample.Labels["project"] == f.A.Name {
				t.Errorf("project %q filter leaked sample %q", observeL2ProjectB, sample.Line)
			}
		}
	}
}
