package notices

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	deliveryMetricsName       = "devflow_notification_delivery_seconds"
	deliveryMetricsMediaType  = "text/plain; version=0.0.4; charset=utf-8"
	deliveryMetricsHTTPPeriod = 30 * time.Second
)

func deliveryMetricsEnabledConfig(c *host.Config) {
	c.Observe.Enabled = true
	c.Observe.Metrics = true
}

func notifyEventsCall(t *testing.T, s *testkit.FakeSession, args map[string]any) (testkit.Result, map[string]json.RawMessage, noticeListWire) {
	t.Helper()
	r := callOK(t, s, "notify.events", args)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("decoding notify.events body %s: %v", r.Body, err)
	}
	var out noticeListWire
	decodeStrict(t, r.Body, &out)
	requireNoticeListShape(t, body, len(out.Notifications), r.Body)
	return r, body, out
}

func notificationDeliveredAt(t *testing.T, h *testkit.Harness, recipient string, number int64) *time.Time {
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
	if len(rows) != 1 {
		t.Fatalf("recipient rows for %q notification %d = %d, want 1", recipient, number, len(rows))
	}
	return rows[0].DeliveredAt
}

func notificationCreatedAt(t *testing.T, h *testkit.Harness, number int64) time.Time {
	t.Helper()
	var rows []struct {
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	if err := h.DB().Raw(
		`SELECT created_at FROM notifications WHERE number = ?`,
		number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading created_at for notification %d: %v", number, err)
	}
	if len(rows) != 1 {
		t.Fatalf("notification rows for %d = %d, want 1", number, len(rows))
	}
	return rows[0].CreatedAt.UTC()
}

func getObserveMetrics(t *testing.T, h *testkit.Harness, projectFilter string) (int, http.Header, []byte) {
	t.Helper()
	address := h.URL() + "/api/v1/observe/metrics"
	if projectFilter != "" {
		address += "?project=" + url.QueryEscape(projectFilter)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatalf("building observe metrics request %q: %v", address, err)
	}
	client := &http.Client{
		Timeout: deliveryMetricsHTTPPeriod,
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", address, err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Errorf("closing observe metrics response: %v", closeErr)
		}
	}()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("reading observe metrics response: %v", err)
	}
	return response.StatusCode, response.Header.Clone(), body
}

func requireObserveMetricsOK(t *testing.T, h *testkit.Harness) []byte {
	t.Helper()
	status, header, body := getObserveMetrics(t, h, project)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/observe/metrics?project=%s status = %d, want 200; body %s",
			project, status, strings.TrimSpace(string(body)))
	}
	if got := header.Get("Content-Type"); got != deliveryMetricsMediaType {
		t.Fatalf("observe metrics Content-Type = %q, want %q", got, deliveryMetricsMediaType)
	}
	return body
}

type deliveryMetricsSample struct {
	name   string
	labels map[string]string
	value  float64
}

type deliveryMetricsFamily struct {
	help    string
	typ     string
	samples []deliveryMetricsSample
}

func parseDeliveryMetricsFamily(t *testing.T, body []byte) deliveryMetricsFamily {
	t.Helper()
	text := string(body)
	var family deliveryMetricsFamily
	if text == "" {
		return family
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("observe metrics body does not end with a newline:\n%s", text)
	}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "# HELP "+deliveryMetricsName+" "):
			family.help = strings.TrimPrefix(line, "# HELP "+deliveryMetricsName+" ")
		case strings.HasPrefix(line, "# TYPE "+deliveryMetricsName+" "):
			family.typ = strings.TrimPrefix(line, "# TYPE "+deliveryMetricsName+" ")
		case strings.HasPrefix(line, deliveryMetricsName):
			family.samples = append(family.samples, parseDeliveryMetricsSample(t, line))
		}
	}
	return family
}

func parseDeliveryMetricsSample(t *testing.T, line string) deliveryMetricsSample {
	t.Helper()
	head, rawValue, ok := strings.Cut(line, " ")
	if !ok || head == "" || rawValue == "" || strings.ContainsAny(rawValue, " \t") {
		t.Fatalf("malformed delivery metrics sample %q", line)
	}
	value, err := strconv.ParseFloat(rawValue, 64)
	if err != nil {
		t.Fatalf("parsing delivery metrics sample value %q: %v", line, err)
	}
	sample := deliveryMetricsSample{name: head, labels: map[string]string{}, value: value}
	if open := strings.IndexByte(head, '{'); open >= 0 {
		if !strings.HasSuffix(head, "}") {
			t.Fatalf("malformed delivery metrics label block in %q", line)
		}
		sample.name = head[:open]
		labelText := head[open+1 : len(head)-1]
		if labelText == "" {
			return sample
		}
		for _, pair := range strings.Split(labelText, ",") {
			key, rawLabel, found := strings.Cut(pair, "=")
			if !found || key == "" {
				t.Fatalf("malformed delivery metrics label pair %q in %q", pair, line)
			}
			label, err := strconv.Unquote(rawLabel)
			if err != nil {
				t.Fatalf("unquoting delivery metrics label %q in %q: %v", rawLabel, line, err)
			}
			if _, duplicate := sample.labels[key]; duplicate {
				t.Fatalf("duplicate delivery metrics label %q in %q", key, line)
			}
			sample.labels[key] = label
		}
	}
	return sample
}

type deliveryMetricsHistogram struct {
	bounds   []float64
	counts   []uint64
	infCount uint64
	sum      float64
	count    uint64
}

func (f deliveryMetricsFamily) histogram(t *testing.T, baseLabels map[string]string) deliveryMetricsHistogram {
	t.Helper()
	result := deliveryMetricsHistogram{}
	var sawSum, sawCount, sawInf bool
	for _, sample := range f.samples {
		if !deliveryMetricsSameLabels(deliveryMetricsLabelsWithout(sample.labels, "le"), baseLabels) {
			continue
		}
		switch sample.name {
		case deliveryMetricsName + "_bucket":
			rawLE, ok := sample.labels["le"]
			if !ok {
				t.Fatalf("delivery histogram bucket %v lacks le", sample.labels)
			}
			if rawLE == "+Inf" {
				result.infCount = uint64(sample.value)
				sawInf = true
				continue
			}
			bound, err := strconv.ParseFloat(rawLE, 64)
			if err != nil {
				t.Fatalf("delivery histogram bucket le %q is not numeric", rawLE)
			}
			result.bounds = append(result.bounds, bound)
			result.counts = append(result.counts, uint64(sample.value))
		case deliveryMetricsName + "_sum":
			result.sum = sample.value
			sawSum = true
		case deliveryMetricsName + "_count":
			result.count = uint64(sample.value)
			sawCount = true
		default:
			t.Fatalf("unexpected delivery metrics sample %q", sample.name)
		}
	}
	if !sawSum || !sawCount || !sawInf {
		t.Fatalf("delivery histogram %v lacks sum/count/+Inf; bounds=%v counts=%v sum=%v count=%d inf=%d",
			baseLabels, result.bounds, result.counts, result.sum, result.count, result.infCount)
	}
	if result.infCount != result.count {
		t.Fatalf("delivery histogram %v +Inf bucket = %d, want count %d", baseLabels, result.infCount, result.count)
	}
	if len(result.bounds) == 0 {
		t.Fatalf("delivery histogram %v has no finite buckets", baseLabels)
	}
	for i := range result.bounds {
		if i > 0 && result.bounds[i] <= result.bounds[i-1] {
			t.Fatalf("delivery histogram %v bounds not ascending: %v", baseLabels, result.bounds)
		}
		if result.counts[i] > result.count {
			t.Fatalf("delivery histogram %v bucket %d count = %d, want at most %d",
				baseLabels, i, result.counts[i], result.count)
		}
		if i > 0 && result.counts[i] < result.counts[i-1] {
			t.Fatalf("delivery histogram %v bucket counts not cumulative: %v", baseLabels, result.counts)
		}
	}
	return result
}

func deliveryMetricsLabelsWithout(labels map[string]string, omitted string) map[string]string {
	out := make(map[string]string, len(labels))
	for key, value := range labels {
		if key == omitted {
			continue
		}
		out[key] = value
	}
	return out
}

func deliveryMetricsSameLabels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func requireDeliveryHistogramValue(t *testing.T, hist deliveryMetricsHistogram, wantLatency float64, wantCount uint64) {
	t.Helper()
	if hist.count != wantCount {
		t.Fatalf("delivery histogram count = %d, want %d", hist.count, wantCount)
	}
	if math.Abs(hist.sum-wantLatency*float64(wantCount)) > 1e-6 {
		t.Fatalf("delivery histogram sum = %v, want %v", hist.sum, wantLatency*float64(wantCount))
	}
	for i, bound := range hist.bounds {
		want := uint64(0)
		if wantLatency <= bound {
			want = wantCount
		}
		if hist.counts[i] != want {
			t.Fatalf("delivery histogram bucket le=%v count = %d, want %d", bound, hist.counts[i], want)
		}
	}
}

func TestNotificationDeliveryMetricsPollAndNoRepeat(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t,
		testkit.WithTrain(),
		testkit.WithConfig(deliveryMetricsEnabledConfig),
	)
	cfg := h.Config()
	if !cfg.TrainEnabled || !cfg.Observe.Enabled || !cfg.Observe.Metrics {
		t.Fatalf("config train=%v observe.enabled=%v observe.metrics=%v, want true/true/true",
			cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
	}

	const recipient = "engineer-delivery-poll"
	engineer := h.Session(project, recipient)
	ids := createAndLand(t, architect, recipient, []string{"delivery poll unit"}, commit)
	h.Settle()
	h.Elapse(2 * time.Second)
	queryAt := h.Clock().Now().UTC()

	r, body, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	requireNoticeBody(t, body)
	if page.Reset != nil {
		t.Fatalf("first notify.events reset = %v, want omitted; body %s", *page.Reset, r.Body)
	}
	notice := requireOneNotification(t, page, 0, "unit-landed", ids[0], recipient)
	if strings.Contains(string(r.Body), "delivered_at") {
		t.Fatalf("notify.events exposes delivered_at: %s", r.Body)
	}

	deliveredAt := notificationDeliveredAt(t, h, recipient, notice.Number)
	if deliveredAt == nil || !deliveredAt.Equal(queryAt) {
		t.Fatalf("delivered_at = %v, want query time %v", deliveredAt, queryAt)
	}
	createdAt := notificationCreatedAt(t, h, notice.Number)
	latency := deliveredAt.Sub(createdAt).Seconds()
	if math.Abs(latency-2) > 1e-6 {
		t.Fatalf("delivery latency = %v seconds, want 2", latency)
	}

	raw := requireObserveMetricsOK(t, h)
	family := parseDeliveryMetricsFamily(t, raw)
	if family.typ != "histogram" {
		t.Fatalf("delivery metrics TYPE = %q, want histogram; body:\n%s", family.typ, raw)
	}
	pollLabels := map[string]string{"project": project, "channel": "poll"}
	pollHist := family.histogram(t, pollLabels)
	if len(pollHist.bounds) != 13 {
		t.Fatalf("delivery histogram bounds = %v, want 13 bounds", pollHist.bounds)
	}
	requireDeliveryHistogramValue(t, pollHist, latency, 1)

	r, body, page = notifyEventsCall(t, engineer, map[string]any{"after": 0})
	requireNoticeBody(t, body)
	again := requireOneNotification(t, page, notice.Number, "unit-landed", ids[0], recipient)
	if again.Number != notice.Number {
		t.Fatalf("repeated query notification number = %d, want %d", again.Number, notice.Number)
	}
	deliveredAfterRepeat := notificationDeliveredAt(t, h, recipient, notice.Number)
	if deliveredAfterRepeat == nil || !deliveredAfterRepeat.Equal(*deliveredAt) {
		t.Fatalf("delivered_at after repeated query = %v, want unchanged %v", deliveredAfterRepeat, *deliveredAt)
	}

	repeatFamily := parseDeliveryMetricsFamily(t, requireObserveMetricsOK(t, h))
	repeatHist := repeatFamily.histogram(t, pollLabels)
	requireDeliveryHistogramValue(t, repeatHist, latency, 1)
}

func TestNotificationDeliveryMetricsWokenChannel(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t,
		testkit.WithTrain(),
		testkit.WithConfig(deliveryMetricsEnabledConfig),
	)

	const recipient = "engineer-delivery-woken"
	engineer := h.Session(project, recipient)

	firstIDs := createAndLand(t, architect, recipient, []string{"delivery woken first"}, commit)
	h.Settle()
	h.Elapse(2 * time.Second)
	firstQueryAt := h.Clock().Now().UTC()

	r, body, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	requireNoticeBody(t, body)
	first := requireOneNotification(t, page, 0, "unit-landed", firstIDs[0], recipient)
	if strings.Contains(string(r.Body), "delivered_at") {
		t.Fatalf("notify.events exposes delivered_at: %s", r.Body)
	}
	firstDelivered := notificationDeliveredAt(t, h, recipient, first.Number)
	if firstDelivered == nil || !firstDelivered.Equal(firstQueryAt) {
		t.Fatalf("first delivered_at = %v, want %v", firstDelivered, firstQueryAt)
	}

	secondIDs := createAndLand(t, architect, recipient, []string{"delivery woken second"}, commit)
	h.Settle()
	h.Elapse(3 * time.Second)
	secondQueryAt := h.Clock().Now().UTC()

	r, body, page = notifyEventsCall(t, engineer, map[string]any{
		"after": first.Number,
		"woken": 1,
	})
	requireNoticeBody(t, body)
	if page.Reset != nil {
		t.Fatalf("woken query reset = %v, want omitted; body %s", *page.Reset, r.Body)
	}
	second := requireOneNotification(t, page, 0, "unit-landed", secondIDs[0], recipient)
	if second.Number <= first.Number {
		t.Fatalf("second notification number = %d, want greater than %d", second.Number, first.Number)
	}
	if page.Wake {
		t.Fatalf("woken query wake = true without peers; body %s", r.Body)
	}
	secondDelivered := notificationDeliveredAt(t, h, recipient, second.Number)
	if secondDelivered == nil || !secondDelivered.Equal(secondQueryAt) {
		t.Fatalf("second delivered_at = %v, want %v", secondDelivered, secondQueryAt)
	}
	firstDeliveredAfter := notificationDeliveredAt(t, h, recipient, first.Number)
	if firstDeliveredAfter == nil || !firstDeliveredAfter.Equal(*firstDelivered) {
		t.Fatalf("first delivered_at after woken query = %v, want unchanged %v", firstDeliveredAfter, *firstDelivered)
	}

	family := parseDeliveryMetricsFamily(t, requireObserveMetricsOK(t, h))
	firstLatency := firstDelivered.Sub(notificationCreatedAt(t, h, first.Number)).Seconds()
	secondLatency := secondDelivered.Sub(notificationCreatedAt(t, h, second.Number)).Seconds()
	if math.Abs(firstLatency-2) > 1e-6 || math.Abs(secondLatency-3) > 1e-6 {
		t.Fatalf("latencies = %v and %v seconds, want 2 and 3", firstLatency, secondLatency)
	}
	pollHist := family.histogram(t, map[string]string{"project": project, "channel": "poll"})
	requireDeliveryHistogramValue(t, pollHist, firstLatency, 1)
	wokenHist := family.histogram(t, map[string]string{"project": project, "channel": "poll_after_wake"})
	requireDeliveryHistogramValue(t, wokenHist, secondLatency, 1)
}

func TestNotificationDeliveryMetricsDisabledStillDelivers(t *testing.T) {
	t.Run("baseline_off", func(t *testing.T) {
		h, architect, commit := setupNotificationHarness(t)
		cfg := h.Config()
		if cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("baseline config observe.enabled=%v observe.metrics=%v, want false/false",
				cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
		requireDeliveryWithoutMetrics(t, h, architect, commit, "engineer-delivery-disabled-baseline")
	})
	t.Run("observe_enabled_metrics_disabled", func(t *testing.T) {
		h, architect, commit := setupNotificationHarness(t,
			testkit.WithTrain(),
			testkit.WithConfig(func(c *host.Config) {
				c.Observe.Enabled = true
				c.Observe.Metrics = false
			}),
		)
		cfg := h.Config()
		if !cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("config observe.enabled=%v observe.metrics=%v, want true/false",
				cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
		requireDeliveryWithoutMetrics(t, h, architect, commit, "engineer-delivery-disabled-metrics")
	})
}

func requireDeliveryWithoutMetrics(t *testing.T, h *testkit.Harness, architect *testkit.FakeSession, commit, recipient string) {
	t.Helper()
	engineer := h.Session(project, recipient)
	ids := createAndLand(t, architect, recipient, []string{"delivery disabled unit"}, commit)
	h.Settle()
	h.Elapse(2 * time.Second)
	queryAt := h.Clock().Now().UTC()

	r, body, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	requireNoticeBody(t, body)
	notice := requireOneNotification(t, page, 0, "unit-landed", ids[0], recipient)
	if strings.Contains(string(r.Body), "delivered_at") {
		t.Fatalf("notify.events exposes delivered_at: %s", r.Body)
	}
	deliveredAt := notificationDeliveredAt(t, h, recipient, notice.Number)
	if deliveredAt == nil || !deliveredAt.Equal(queryAt) {
		t.Fatalf("delivered_at = %v, want query time %v", deliveredAt, queryAt)
	}

	status, _, raw := getObserveMetrics(t, h, project)
	if status != http.StatusNotFound {
		t.Fatalf("GET /api/v1/observe/metrics with metrics disabled status = %d, want 404; body %s",
			status, strings.TrimSpace(string(raw)))
	}
}

func TestNotificationDeliveryMetricsCatalogOutput(t *testing.T) {
	catalog := metrics.Catalog()
	if len(catalog) != 30 {
		t.Fatalf("metrics catalog has %d definitions, want 30", len(catalog))
	}
	def, ok := metrics.LookupMetric(deliveryMetricsName)
	if !ok {
		t.Fatalf("metrics catalog lacks %s", deliveryMetricsName)
	}
	if def.Type != metrics.MetricTypeHistogram {
		t.Fatalf("%s type = %q, want histogram", deliveryMetricsName, def.Type)
	}
	if def.Unit != "s" {
		t.Fatalf("%s unit = %q, want s", deliveryMetricsName, def.Unit)
	}
	const wantHelp = "Seconds from notification creation to first delivery to a recipient session by channel."
	if def.Help != wantHelp {
		t.Fatalf("%s help = %q, want %q", deliveryMetricsName, def.Help, wantHelp)
	}
	wantBounds := []float64{0.1, 0.5, 1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 14400}
	if !slices.Equal(def.Bounds, wantBounds) {
		t.Fatalf("%s bounds = %v, want %v", deliveryMetricsName, def.Bounds, wantBounds)
	}
	if len(def.Labels) != 2 {
		t.Fatalf("%s labels = %+v, want channel and project", deliveryMetricsName, def.Labels)
	}
	channelLabel := def.Labels[0]
	if channelLabel.Name != "channel" || channelLabel.Kind != metrics.LabelKindEnum ||
		!slices.Equal(channelLabel.Values, []string{"subscription", "poll_after_wake", "poll"}) {
		t.Fatalf("%s channel label = %+v, want enum subscription/poll_after_wake/poll", deliveryMetricsName, channelLabel)
	}
	projectLabel := def.Labels[1]
	if projectLabel.Name != "project" || projectLabel.Kind != metrics.LabelKindProject {
		t.Fatalf("%s project label = %+v, want project kind", deliveryMetricsName, projectLabel)
	}

	h, architect, commit := setupNotificationHarness(t,
		testkit.WithTrain(),
		testkit.WithConfig(deliveryMetricsEnabledConfig),
	)
	const recipient = "engineer-delivery-catalog"
	engineer := h.Session(project, recipient)
	createAndLand(t, architect, recipient, []string{"delivery catalog unit"}, commit)
	h.Settle()
	h.Elapse(2 * time.Second)
	_, body, page := notifyEventsCall(t, engineer, map[string]any{"after": 0})
	requireNoticeBody(t, body)
	if len(page.Notifications) != 1 {
		t.Fatalf("notify.events returned %d notifications, want 1", len(page.Notifications))
	}

	raw := requireObserveMetricsOK(t, h)
	family := parseDeliveryMetricsFamily(t, raw)
	if family.help != def.Help {
		t.Fatalf("delivery metrics HELP = %q, want %q; body:\n%s", family.help, def.Help, raw)
	}
	if family.typ != string(def.Type) {
		t.Fatalf("delivery metrics TYPE = %q, want %q; body:\n%s", family.typ, def.Type, raw)
	}
	if !strings.Contains(string(raw), "# HELP "+deliveryMetricsName+" "+def.Help+"\n") {
		t.Fatalf("delivery metrics body lacks HELP line; body:\n%s", raw)
	}
	if !strings.Contains(string(raw), "# TYPE "+deliveryMetricsName+" histogram\n") {
		t.Fatalf("delivery metrics body lacks TYPE line; body:\n%s", raw)
	}

	baseLabels := map[string]string{"channel": "poll", "project": project}
	hist := family.histogram(t, baseLabels)
	if !slices.Equal(hist.bounds, wantBounds) {
		t.Fatalf("delivery histogram bucket bounds = %v, want %v; body:\n%s", hist.bounds, wantBounds, raw)
	}
	if len(hist.bounds) != 13 {
		t.Fatalf("delivery histogram has %d finite buckets, want 13", len(hist.bounds))
	}
	if hist.count != 1 {
		t.Fatalf("delivery histogram count = %d, want 1", hist.count)
	}
	if hist.infCount != 1 {
		t.Fatalf("delivery histogram +Inf bucket = %d, want 1", hist.infCount)
	}
	if math.Abs(hist.sum-2) > 1e-6 {
		t.Fatalf("delivery histogram sum = %v, want 2", hist.sum)
	}
	for _, sample := range family.samples {
		base := deliveryMetricsLabelsWithout(sample.labels, "le")
		if !deliveryMetricsSameLabels(base, baseLabels) {
			t.Fatalf("delivery metrics sample %q has labels %v, want only channel and project; body:\n%s",
				sample.name, sample.labels, raw)
		}
		switch sample.name {
		case deliveryMetricsName + "_bucket":
			if _, ok := sample.labels["le"]; !ok {
				t.Fatalf("delivery metrics bucket lacks le: %q", sample.name)
			}
		case deliveryMetricsName + "_sum", deliveryMetricsName + "_count":
			if _, ok := sample.labels["le"]; ok {
				t.Fatalf("delivery metrics %s carries le", sample.name)
			}
		default:
			t.Fatalf("delivery metrics emitted unexpected sample %q", sample.name)
		}
	}
}
