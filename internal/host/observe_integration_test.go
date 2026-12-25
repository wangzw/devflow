package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/observability"
	"github.com/vislake/speed/pkg/observability/otel"
	"github.com/vislake/speed/pkg/observability/stdout"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/observe"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

const (
	observeIntegrationTrainEnabled = "train:\n  enabled: true\n"

	observeIntegrationDisabledConfig = "train:\n  enabled: false\nobserve:\n  enabled: false\n"

	observeIntegrationTrainObserveEnabled = observeIntegrationTrainEnabled +
		"observe:\n  enabled: true\n"

	observeIntegrationTrainObserveMetrics = observeIntegrationTrainEnabled +
		"observe:\n  enabled: true\n  metrics: true\n"

	observeIntegrationTrainWildcardObserveMetrics = "train:\n  enabled: true\n  allowed-targets: [\"*\"]\n" +
		"observe:\n  enabled: true\n  metrics: true\n"

	observeIntegrationTrainReportTargets = "train:\n  enabled: true\n  allowed-targets: [\"main\", \"release\"]\n" +
		"observe:\n  enabled: true\n"

	observeIntegrationTrainReportMetrics = "train:\n  enabled: true\n  allowed-targets: [\"main\"]\n" +
		"observe:\n  enabled: true\n  metrics: true\n"

	observeIntegrationObserveChangesPageTwo = "train:\n  enabled: true\n  allowed-targets: [\"*\"]\n" +
		"observe:\n  enabled: true\n  metrics: true\n  page-size: 2\n"

	observeIntegrationObserveJSONContentType    = "application/json; charset=utf-8"
	observeIntegrationObserveMetricsContentType = "text/plain; version=0.0.4; charset=utf-8"
	observeIntegrationObserveACCEPTMedia        = "application/vnd.devflow.observe+json"
	observeIntegrationObserveAPIHeader          = "X-Devflow-Observe-Schema"
	observeIntegrationObserveAPISchema          = "devflow.observe/v1"
)

func observeIntegrationStartWithModules(
	t *testing.T,
	f *observeIntegrationFixture,
	clk *testclock.Clock,
	modules func(Config) []core.Module,
) {
	t.Helper()
	c, err := LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", f.configPath, err)
	}
	c.Address = "127.0.0.1:0"
	c.WriteTimeout = 5 * time.Second
	c.Drain = 2 * time.Second
	if clk == nil {
		clk = testclock.New(startTestFixedTime)
	}
	f.config = c
	f.clk = clk
	if modules == nil {
		modules = func(loaded Config) []core.Module {
			return DefaultModules(loaded, clk)
		}
	}
	inst := startTestStart(t, context.Background(), StartOptions{
		DataDir: f.dataDir,
		Clock:   clk,
		Load:    func() (Config, error) { return c, nil },
		Modules: modules,
		Stderr:  &f.diag,
	})
	f.inst = inst
	f.client = startTestHTTPClient(t)
}

func observeIntegrationAssertModulesAbsent(t *testing.T, inst *Instance, names ...string) {
	t.Helper()
	registered := moduleNames(inst.registry)
	for _, name := range names {
		if _, present := inst.registry.Lookup(name); present {
			t.Errorf("registry contains module %s: %v", name, registered)
		}
		if inst.registry.Participating(name) {
			t.Errorf("drive includes module %s as a participant", name)
		}
	}
}

func observeIntegrationAssertModulesPresent(t *testing.T, inst *Instance, names ...string) {
	t.Helper()
	registered := moduleNames(inst.registry)
	for _, name := range names {
		if _, present := inst.registry.Lookup(name); !present {
			t.Errorf("registry lacks module %s: %v", name, registered)
		}
		if !inst.registry.Participating(name) {
			t.Errorf("drive does not include module %s as a participant", name)
		}
	}
}

func observeIntegrationAssertMissingProvider[T any](t *testing.T, inst *Instance, what string) {
	t.Helper()
	if value, err := core.Resolve[T](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve %s = %v, %v; want ErrMissingProvider", what, value, err)
	}
}

type observeIntegrationProblemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func observeIntegrationAssertProblem(t *testing.T, res observeIntegrationResponse, wantCode apperr.Code, wantStatus int) observeIntegrationProblemBody {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("status = %d, want %d; body %s", res.status, wantStatus, res.body)
	}
	if got := observeIntegrationMediaType(res.header.Get("Content-Type")); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", res.header.Get("Content-Type"))
	}
	var body observeIntegrationProblemBody
	if err := json.Unmarshal(res.body, &body); err != nil {
		t.Fatalf("decode problem body %s: %v", res.body, err)
	}
	wantType := apperr.ProblemTypePrefix + string(wantCode)
	if body.Type != wantType {
		t.Errorf("problem type = %q, want %q; body %s", body.Type, wantType, res.body)
	}
	if body.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", body.Status, wantStatus)
	}
	if strings.TrimSpace(body.Detail) == "" {
		t.Errorf("problem detail is empty: %s", res.body)
	}
	if got := res.header.Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q, want none", got)
	}
	for _, header := range []string{observeIntegrationObserveAPIHeader, "Cache-Control"} {
		if got := res.header.Get(header); got != "" {
			t.Errorf("error response carries %s = %q, want none", header, got)
		}
	}
	raw := string(res.body)
	for _, forbidden := range []string{"dependency-unavailable", "invalid-request", "supported_schemas"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("problem body contains legacy %q: %s", forbidden, raw)
		}
	}
	if stripped := strings.ReplaceAll(raw, apperr.ProblemTypePrefix, ""); strings.Contains(stripped, "urn:") {
		t.Errorf("problem body contains a non-devflow URN: %s", raw)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &fields); err != nil {
		t.Fatalf("decode problem fields %s: %v", res.body, err)
	}
	for key := range fields {
		switch key {
		case "type", "title", "status", "detail", "instance":
		default:
			t.Errorf("problem body carries unexpected extension %q: %s", key, res.body)
		}
	}
	return body
}

func observeIntegrationAssertJSONSuccess(t *testing.T, res observeIntegrationResponse, wantSchema string) map[string]any {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.status, res.body)
	}
	if got := res.header.Get("Content-Type"); got != observeIntegrationObserveJSONContentType {
		t.Errorf("Content-Type = %q, want %q", got, observeIntegrationObserveJSONContentType)
	}
	if got := res.header.Get(observeIntegrationObserveAPIHeader); got != observeIntegrationObserveAPISchema {
		t.Errorf("%s = %q, want %q", observeIntegrationObserveAPIHeader, got, observeIntegrationObserveAPISchema)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var body map[string]any
	if err := json.Unmarshal(res.body, &body); err != nil {
		t.Fatalf("decode JSON body %s: %v", res.body, err)
	}
	if body["schema"] != wantSchema {
		t.Errorf("body schema = %v, want %q; body %s", body["schema"], wantSchema, res.body)
	}
	if _, present := body["project"]; present {
		t.Errorf("response body contains project: %s", res.body)
	}
	return body
}

func observeIntegrationAssertMetricsSuccess(t *testing.T, res observeIntegrationResponse) string {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.status, res.body)
	}
	if got := res.header.Get("Content-Type"); got != observeIntegrationObserveMetricsContentType {
		t.Errorf("Content-Type = %q, want %q", got, observeIntegrationObserveMetricsContentType)
	}
	if got := res.header.Get(observeIntegrationObserveAPIHeader); got != observeIntegrationObserveAPISchema {
		t.Errorf("%s = %q, want %q", observeIntegrationObserveAPIHeader, got, observeIntegrationObserveAPISchema)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := res.header.Get("X-Devflow-Observe-Cursor"); got != "" {
		t.Errorf("metrics response carries cursor %q, want none", got)
	}
	return string(res.body)
}

func observeIntegrationAssertNoObserveExport(t *testing.T, f *observeIntegrationFixture) {
	t.Helper()
	doc := observeIntegrationExpectSuccess(t, f.request(http.MethodGet, "/openapi.json", nil, nil))
	paths, _ := doc["paths"].(map[string]any)
	for path := range paths {
		if strings.Contains(strings.ToLower(path), "observe") {
			t.Errorf("OpenAPI declares observe path %s", path)
		}
	}
	for id := range observeIntegrationOpenAPIOperations(t, doc) {
		if strings.HasPrefix(id, "observe.") {
			t.Errorf("OpenAPI declares observe operation %s", id)
		}
	}
	for _, tool := range f.toolsList() {
		if strings.Contains(strings.ToLower(tool.Name), "observe") {
			t.Errorf("MCP tools/list exposes observe tool %q", tool.Name)
		}
	}
	for _, resource := range core.Resources[speedhttp.Operations](f.inst.registry) {
		for _, operation := range resource.Value {
			if strings.HasPrefix(operation.Descriptor().ID, "observe.") {
				t.Errorf("registry declares observe operations resource %s", operation.Descriptor().ID)
			}
		}
	}
	opsMetrics := f.request(http.MethodGet, "/metrics", nil, nil)
	if got := opsMetrics.header.Get("Content-Type"); got == observeIntegrationObserveMetricsContentType {
		t.Errorf("ops /metrics has observe metrics content type %q", got)
	}
	if got := opsMetrics.header.Get(observeIntegrationObserveAPIHeader); got != "" {
		t.Errorf("ops /metrics carries %s = %q, want none", observeIntegrationObserveAPIHeader, got)
	}
	if strings.Contains(string(opsMetrics.body), "devflow_") {
		t.Errorf("ops /metrics exposes devflow metrics: status %d body %s", opsMetrics.status, opsMetrics.body)
	}
}

func observeIntegrationDecodeChangePage(t *testing.T, res observeIntegrationResponse) observe.ChangePage {
	t.Helper()
	observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.changes/v1")
	var page observe.ChangePage
	if err := json.Unmarshal(res.body, &page); err != nil {
		t.Fatalf("decode changes page %s: %v", res.body, err)
	}
	if page.SupportedSchema != "devflow.observe.event/v1" {
		t.Errorf("supported_schema = %q, want devflow.observe.event/v1", page.SupportedSchema)
	}
	if page.Events == nil {
		t.Errorf("changes events = null, want array; body %s", res.body)
	}
	if got, want := res.header.Get("X-Devflow-Observe-Cursor"), strconv.FormatInt(int64(page.NextCursor), 10); got != want {
		t.Errorf("X-Devflow-Observe-Cursor = %q, want next cursor %q", got, want)
	}
	return page
}

type observeIntegrationEventSeed struct {
	Type    string
	At      time.Time
	Payload map[string]any
}

func observeIntegrationSeedEvents(
	t *testing.T, dataDir, project, target, head string, events []observeIntegrationEventSeed,
) []int64 {
	t.Helper()
	repo := observeIntegrationReportRepoKey(t, dataDir, project)
	if head == "" {
		head = "head-" + strings.ReplaceAll(target, "/", "-")
	}
	conn := backupTestOpen(t, pathsOf(dataDir).Database, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close seeded event database: %v", err)
		}
	}()
	if _, err := conn.Exec(`INSERT OR IGNORE INTO train_targets
		(repo, target, target_head, next_base, last_landed_head, observed_at, updated)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		repo, target, head, head, head, startTestFixedTime.UTC(), startTestFixedTime.UTC()); err != nil {
		t.Fatalf("seed target %s/%s: %v", project, target, err)
	}
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		payload := event.Payload
		if payload == nil {
			payload = map[string]any{}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode seeded event %s payload: %v", event.Type, err)
		}
		at := event.At
		if at.IsZero() {
			at = startTestFixedTime
		}
		result, err := conn.Exec(`INSERT INTO train_events (repo, target, at, type, payload)
			VALUES (?, ?, ?, ?, ?)`, repo, target, at.UTC(), event.Type, string(raw))
		if err != nil {
			t.Fatalf("insert seeded event %s: %v", event.Type, err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatalf("seeded event %s id: %v", event.Type, err)
		}
		ids = append(ids, id)
	}
	if _, err := conn.Exec(`UPDATE train_targets
		SET last_cursor = (SELECT COALESCE(MAX(id), 0) FROM train_events WHERE repo = ? AND target = ?),
		    updated = ?
		WHERE repo = ? AND target = ?`,
		repo, target, startTestFixedTime.UTC(), repo, target); err != nil {
		t.Fatalf("update seeded target cursor %s/%s: %v", project, target, err)
	}
	return ids
}

type observeIntegrationAsyncResult struct {
	res observeIntegrationResponse
	err error
}

func (f *observeIntegrationFixture) asyncGet(ctx context.Context, path string, headers map[string]string) observeIntegrationAsyncResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url()+path, nil)
	if err != nil {
		return observeIntegrationAsyncResult{err: err}
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return observeIntegrationAsyncResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return observeIntegrationAsyncResult{err: err}
	}
	header := make(http.Header, len(resp.Header))
	for name, values := range resp.Header {
		header[name] = slices.Clone(values)
	}
	return observeIntegrationAsyncResult{res: observeIntegrationResponse{
		status: resp.StatusCode,
		header: header,
		body:   raw,
	}}
}

type observeIntegrationClockWaiterBaseline struct {
	wait       time.Duration
	deadline   time.Time
	byDuration int
	byDeadline int
}

func observeIntegrationClockWaiters(clk *testclock.Clock, wait time.Duration) observeIntegrationClockWaiterBaseline {
	deadline := clk.Now().Add(wait)
	return observeIntegrationClockWaiterBaseline{
		wait:       wait,
		deadline:   deadline,
		byDuration: clk.WaitersFor(wait),
		byDeadline: clk.WaitersAt(deadline),
	}
}

func (b observeIntegrationClockWaiterBaseline) ready(clk *testclock.Clock) bool {
	return clk.WaitersFor(b.wait) > b.byDuration &&
		clk.WaitersAt(b.deadline) > b.byDeadline
}

func observeIntegrationWaitForClockWaiter(
	t *testing.T, clk *testclock.Clock, baseline observeIntegrationClockWaiterBaseline,
) {
	t.Helper()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		changed := clk.Changed()
		if baseline.ready(clk) {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			t.Fatalf("clock waiters for %s at %s: by duration %d (baseline %d), by deadline %d (baseline %d)",
				baseline.wait, baseline.deadline.Format(time.RFC3339Nano),
				clk.WaitersFor(baseline.wait), baseline.byDuration,
				clk.WaitersAt(baseline.deadline), baseline.byDeadline)
		}
	}
}

func observeIntegrationEndpointChains(t *testing.T, dataDir string) map[string]string {
	t.Helper()
	chains := map[string]string{}
	for _, record := range startTestLogRecords(t, dataDir) {
		message, _ := record["msg"].(string)
		if !strings.Contains(message, "chain is assembled") {
			continue
		}
		endpoint, _ := record["endpoint"].(string)
		chain, _ := record["chain"].(string)
		if endpoint != "" && chain != "" {
			chains[endpoint] = chain
		}
	}
	return chains
}

func observeIntegrationChainHasObserveMiddleware(chain string) bool {
	for _, part := range strings.Split(chain, " -> ") {
		part = strings.TrimSpace(part)
		part = strings.TrimPrefix(part, "[observe] ")
		if part == "observe" {
			return true
		}
	}
	return false
}

type observeIntegrationOTelCounter struct {
	name  string
	attrs map[string]string
	value int64
}

func observeIntegrationCollectOTelCounters(
	t *testing.T, reader *sdkmetric.ManualReader,
) ([]string, []observeIntegrationOTelCounter) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect OTel metrics: %v", err)
	}
	scopes := make([]string, 0, len(rm.ScopeMetrics))
	var counters []observeIntegrationOTelCounter
	for _, scope := range rm.ScopeMetrics {
		scopes = append(scopes, scope.Scope.Name)
		for _, metric := range scope.Metrics {
			if !strings.HasPrefix(metric.Name, "devflow_observe_") {
				continue
			}
			sum, ok := metric.Data.(metricdata.Sum[int64])
			if !ok {
				t.Errorf("OTel metric %s data type = %T, want Sum[int64]", metric.Name, metric.Data)
				continue
			}
			for _, point := range sum.DataPoints {
				attrs := make(map[string]string)
				for _, kv := range point.Attributes.ToSlice() {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				counters = append(counters, observeIntegrationOTelCounter{
					name:  metric.Name,
					attrs: attrs,
					value: point.Value,
				})
			}
		}
	}
	return scopes, counters
}

func observeIntegrationFindOTelCounter(
	counters []observeIntegrationOTelCounter, name string, want map[string]string,
) (int64, bool) {
	for _, counter := range counters {
		if counter.name != name || len(counter.attrs) != len(want) {
			continue
		}
		matched := true
		for key, value := range want {
			if counter.attrs[key] != value {
				matched = false
				break
			}
		}
		if matched {
			return counter.value, true
		}
	}
	return 0, false
}

func observeIntegrationWaitMetricsBody(
	t *testing.T, f *observeIntegrationFixture, path, want string,
) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		res := f.request(http.MethodGet, path, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		if strings.Contains(body, want) {
			return body
		}
		if time.Now().After(deadline) {
			t.Fatalf("metrics body lacks %q:\n%s", want, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestObserveIntegrationViewsDefaultDisabledNoObserveSurface(t *testing.T) {
	f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationDisabledConfig, false)
	f.start()
	if f.config.TrainEnabled || f.config.Observe.Enabled {
		t.Fatalf("explicit disabled config loaded train=%v observe=%v, want false/false", f.config.TrainEnabled, f.config.Observe.Enabled)
	}

	observeIntegrationAssertModulesAbsent(t, f.inst,
		append([]string{train.ModuleName, observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)
	observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
	observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
	observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
	observeIntegrationAssertMissingProvider[observability.TracerProvider](t, f.inst, "TracerProvider")

	paths := []string{
		"/api/v1/observe/trains",
		"/api/v1/observe/trains?project=acme/alpha",
		"/api/v1/observe/trains/main",
		"/api/v1/observe/trains/main?project=acme/alpha",
		"/api/v1/observe/trains/main/changes",
		"/api/v1/observe/trains/main/changes?project=acme/alpha",
		"/api/v1/observe/report",
		"/api/v1/observe/report?project=acme/alpha",
		"/api/v1/observe/metrics",
		"/api/v1/observe/metrics?project=acme/alpha",
	}
	for _, path := range paths {
		for _, headers := range []map[string]string{nil, {"Accept": observeIntegrationObserveACCEPTMedia}} {
			res := f.request(http.MethodGet, path, headers, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404; body %s", path, res.status, res.body)
			}
		}
	}

	startTestAssertHealthy(t, f.client, f.inst)
	for _, record := range startTestLogRecords(t, f.dataDir) {
		message, _ := record["msg"].(string)
		if !strings.Contains(message, "chain is assembled") {
			continue
		}
		chain, _ := record["chain"].(string)
		lower := strings.ToLower(chain)
		// Observe has no module and registers no middleware when disabled, so
		// the baseline chain must not carry observability or otel layers.
		for _, forbidden := range []string{"observability.", "otel"} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("endpoint chain %q includes %q without observe enabled", chain, forbidden)
			}
		}
	}
	observeIntegrationAssertNoObserveExport(t, f)
}

func TestObserveIntegrationBaselineModulesAndLifecycleUnchanged(t *testing.T) {
	begin := []string{
		"start " + changelogdb.ModuleName,
		"start " + external.ModuleName,
		"start " + session.ModuleName,
		"start " + ledger.ModuleName,
		"start " + notify.ModuleName,
		"start " + reconcile.ModuleName,
		"start " + telemetry.ModuleName,
	}
	cases := []struct {
		name           string
		config         string
		sandbox        bool
		trainEnabled   bool
		observeEnabled bool
		wantStart      []string
		wantStop       []string
	}{
		{
			name:   "explicitly disabled baseline",
			config: observeIntegrationDisabledConfig,
			wantStart: append(slices.Clone(begin),
				"start "+dashboard.ModuleName,
				"start "+stats.ModuleName,
			),
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:           "default config enables train and observe",
			config:         "",
			trainEnabled:   true,
			observeEnabled: true,
			wantStart: append(slices.Clone(begin[:4]),
				"start "+telemetry.ModuleName,
				"start "+train.ModuleName,
				"start "+notify.ModuleName,
				"start "+observe.ModuleName,
				"start "+reconcile.ModuleName,
				"start "+dashboard.ModuleName,
				"start "+stats.ModuleName,
			),
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + observe.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:         "explicit observe disabled keeps default train",
			config:       "observe:\n  enabled: false\n",
			trainEnabled: true,
			wantStart: append(slices.Clone(begin[:4]),
				"start "+telemetry.ModuleName,
				"start "+train.ModuleName,
				"start "+notify.ModuleName,
				"start "+reconcile.ModuleName,
				"start "+dashboard.ModuleName,
				"start "+stats.ModuleName,
			),
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newObserveIntegrationFixtureWithSandbox(t, tc.config, tc.sandbox)
			clk := testclock.New(startTestFixedTime)
			recorder := &startTestRecorder{}
			modules := func(c Config) []core.Module {
				list := DefaultModules(c, clk)
				for i := range list {
					name := list[i].Name
					start, stop := list[i].Start, list[i].Stop
					list[i].Start = func(ctx context.Context, reg *core.Registry, instance any) error {
						recorder.add("start " + name)
						if start != nil {
							return start(ctx, reg, instance)
						}
						return nil
					}
					list[i].Stop = func(ctx context.Context, reg *core.Registry, instance any) error {
						recorder.add("stop " + name)
						if stop != nil {
							return stop(ctx, reg, instance)
						}
						return nil
					}
				}
				return list
			}
			observeIntegrationStartWithModules(t, f, clk, modules)
			if f.config.TrainEnabled != tc.trainEnabled || f.config.Observe.Enabled != tc.observeEnabled || f.config.Observe.Metrics {
				t.Fatalf("loaded config train=%v observe=%v metrics=%v, want %v/%v false",
					f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics, tc.trainEnabled, tc.observeEnabled)
			}
			observeIntegrationAssertModulesAbsent(t, f.inst,
				append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
			if tc.trainEnabled {
				observeIntegrationAssertModulesPresent(t, f.inst, train.ModuleName)
			} else {
				observeIntegrationAssertModulesAbsent(t, f.inst, train.ModuleName)
			}
			if tc.observeEnabled {
				observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName)
			} else {
				observeIntegrationAssertModulesAbsent(t, f.inst, observe.ModuleName)
			}

			if got := businessLifecycleEvents(recorder.snapshot(), "start", tc.observeEnabled); !slices.Equal(got, tc.wantStart) {
				t.Fatalf("baseline module start order = %v, want %v", got, tc.wantStart)
			}
			startTestAssertHealthy(t, f.client, f.inst)
			stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := f.inst.Stop(stopCtx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := businessLifecycleEvents(recorder.snapshot(), "stop", tc.observeEnabled); !slices.Equal(got, tc.wantStop) {
				t.Fatalf("baseline module stop order = %v, want %v", got, tc.wantStop)
			}
		})
	}
}

func TestObserveIntegrationEnabledJSONRoutesWithoutMetrics(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
	f.start()
	observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName)
	observeIntegrationAssertModulesAbsent(t, f.inst,
		append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
	observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
	observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
	observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
	observeIntegrationAssertMissingProvider[observability.TracerProvider](t, f.inst, "TracerProvider")

	f.registerProject(observeIntegrationAlpha)
	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
	routes := []struct {
		name       string
		path       string
		wantSchema string
	}{
		{"trains", "/api/v1/observe/trains?project=" + observeIntegrationAlpha, "devflow.observe.fleet/v1"},
		{"train", "/api/v1/observe/trains/main?project=" + observeIntegrationAlpha, "devflow.observe.train/v1"},
		{"changes", "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha, "devflow.observe.changes/v1"},
		{"report", "/api/v1/observe/report?project=" + observeIntegrationAlpha, "devflow.observe.report/v1"},
	}
	bodyByRoute := map[string]map[string]any{}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			res := f.request(http.MethodGet, route.path, accept, nil)
			body := observeIntegrationAssertJSONSuccess(t, res, route.wantSchema)
			bodyByRoute[route.name] = body
			if route.name == "trains" {
				targets, ok := body["targets"].([]any)
				if !ok || len(targets) != 1 {
					t.Fatalf("trains targets = %#v, want one target", body["targets"])
				}
				first, _ := targets[0].(map[string]any)
				if first["target"] != "main" || first["source"] != "configured" || first["phase"] != "idle" {
					t.Errorf("first fleet entry = %#v, want target main configured phase idle", first)
				}
				if first["open_segments"] != float64(0) || first["failed_segments"] != float64(0) ||
					first["broken"] != false || first["paused"] != false {
					t.Errorf("idle fleet entry counts = %#v, want zero/false flags", first)
				}
				if head, _ := first["head"].(string); head == "" {
					t.Errorf("idle fleet entry head = %#v, want non-empty target head", first["head"])
				}
				if first["next_base"] != first["head"] {
					t.Errorf("idle fleet entry next_base = %v, want head %v", first["next_base"], first["head"])
				}
				if _, present := first["observed_at"]; !present {
					t.Errorf("fleet entry lacks observed_at: %#v", first)
				}
			}
			if route.name == "train" {
				if body["target"] != "main" || body["phase"] != "idle" {
					t.Errorf("train view target/phase = %v/%v, want main/idle", body["target"], body["phase"])
				}
				if segments, ok := body["segments"].([]any); !ok || len(segments) != 0 {
					t.Errorf("train view segments = %#v, want empty array", body["segments"])
				}
				resources, ok := body["resources"].([]any)
				if !ok || len(resources) != 1 {
					t.Errorf("train view resources = %#v, want one hosted pool", body["resources"])
				} else if pool, _ := resources[0].(map[string]any); pool["pool"] != "hosted" || pool["kind"] != "hosted" {
					t.Errorf("train view resource = %#v, want hosted pool", resources[0])
				}
				if body["breakage"] != nil || body["paused"] != nil {
					t.Errorf("idle train view breakage/paused = %v/%v, want null/null", body["breakage"], body["paused"])
				}
				cursor, _ := body["cursor"].(float64)
				if got := res.header.Get("X-Devflow-Observe-Cursor"); got != strconv.FormatInt(int64(cursor), 10) {
					t.Errorf("train view cursor header = %q, want %d", got, int64(cursor))
				}
				etag := res.header.Get("ETag")
				if !strings.HasPrefix(etag, `W/"`) || len(etag) != len(`W/"`)+64+1 {
					t.Errorf("train view ETag = %q, want weak 64-hex ETag", etag)
				}
			}
			if route.name == "changes" {
				if body["supported_schema"] != "devflow.observe.event/v1" {
					t.Errorf("changes supported_schema = %v, want devflow.observe.event/v1", body["supported_schema"])
				}
				if events, ok := body["events"].([]any); !ok || len(events) != 0 {
					t.Errorf("changes events = %#v, want empty array", body["events"])
				}
				if got := res.header.Get("X-Devflow-Observe-Cursor"); got == "" {
					t.Error("changes response has no X-Devflow-Observe-Cursor header")
				}
			}
			if route.name == "report" {
				var view observe.ReportView
				if err := json.Unmarshal(res.body, &view); err != nil {
					t.Fatalf("decode report view %s: %v", res.body, err)
				}
				if view.Schema != "devflow.observe.report/v1" ||
					!view.From.Equal(startTestFixedTime.Add(-24*time.Hour)) ||
					!view.To.Equal(startTestFixedTime) {
					t.Errorf("empty report schema/bounds = %+v, want v1 and 24h window", view)
				}
				if len(view.Targets) != 1 || view.Targets[0].Target != "main" ||
					len(view.Targets[0].Landed) != 0 || len(view.Targets[0].Voided) != 0 ||
					len(view.Targets[0].Breakages) != 0 || view.Targets[0].Retries != 0 ||
					view.Targets[0].UrgentInserts != 0 || view.Targets[0].Rates.FirstPass != nil {
					t.Errorf("empty report targets = %+v, want one empty main target", view.Targets)
				}
				if len(view.Errors) != 0 || view.Total.Landed != 0 ||
					view.Total.VoidedByReason == nil || len(view.Total.VoidedByReason) != 0 ||
					view.Total.FirstPass != nil {
					t.Errorf("empty report totals/errors = %+v/%+v, want empty", view.Total, view.Errors)
				}
				if targets, ok := body["targets"].([]any); !ok || len(targets) != 1 {
					t.Errorf("report targets = %#v, want one target", body["targets"])
				}
				if reportErrors, ok := body["errors"].([]any); !ok || len(reportErrors) != 0 {
					t.Errorf("report errors = %#v, want empty array", body["errors"])
				}
				total, ok := body["total"].(map[string]any)
				if !ok {
					t.Fatalf("report total = %#v, want object", body["total"])
				}
				if voided, ok := total["voided_by_reason"].(map[string]any); !ok || len(voided) != 0 {
					t.Errorf("report voided_by_reason = %#v, want empty object", total["voided_by_reason"])
				}
			}
		})
	}
	if len(bodyByRoute) != len(routes) {
		t.Errorf("successful routes = %d, want %d", len(bodyByRoute), len(routes))
	}

	for _, route := range routes {
		t.Run(route.name+" project requirements", func(t *testing.T) {
			base := strings.SplitN(route.path, "?", 2)[0]
			res := f.request(http.MethodGet, base, nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
			res = f.request(http.MethodGet, base+"?project=acme/missing", nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)
		})
	}

	for _, path := range []string{
		"/api/v1/observe/metrics",
		"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
		"/api/v1/observe/metrics?project=acme/missing",
	} {
		res := f.request(http.MethodGet, path, nil, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404 while metrics disabled; body %s", path, res.status, res.body)
		}
	}
	observeIntegrationAssertNoObserveExport(t, f)
}

type observeIntegrationSegmentSeed struct {
	Branch      string
	Kind        string
	Base        string
	Head        string
	Tag         string
	RequestedBy string
	State       string
	AcceptedAt  time.Time
}

func observeIntegrationExec(t *testing.T, dataDir, query string, args ...any) {
	t.Helper()
	dbPath := pathsOf(dataDir).Database
	conn := backupTestOpen(t, dbPath, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close %s: %v", dbPath, err)
		}
	}()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func observeIntegrationSeedTargetState(
	t *testing.T,
	dataDir string,
	targetHead string,
	nextBase string,
	cursor int64,
	brokenAt *time.Time,
	brokenLastPassed string,
	segments []observeIntegrationSegmentSeed,
) []int64 {
	t.Helper()
	dbPath := pathsOf(dataDir).Database
	conn := backupTestOpen(t, dbPath, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close %s: %v", dbPath, err)
		}
	}()
	var repo string
	if err := conn.QueryRow(`SELECT repo FROM train_targets WHERE target = ? AND target_head = ?`,
		"main", targetHead).Scan(&repo); err != nil {
		t.Fatalf("look up train target repo for head %s: %v", targetHead, err)
	}
	var brokenValue any
	brokenHead := ""
	if brokenAt != nil {
		brokenValue = brokenAt.UTC()
		brokenHead = targetHead
	}
	if _, err := conn.Exec(`UPDATE train_targets
		SET next_base = ?, last_cursor = ?, broken_at = ?, broken_head = ?, broken_last_passed = ?
		WHERE repo = ? AND target = ?`,
		nextBase, cursor, brokenValue, brokenHead, brokenLastPassed, repo, "main"); err != nil {
		t.Fatalf("update train target %s: %v", targetHead, err)
	}
	ids := make([]int64, 0, len(segments))
	for _, segment := range segments {
		result, err := conn.Exec(`INSERT INTO train_segments
			(repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repo, "main", segment.Branch, segment.Kind, segment.Base, segment.Head,
			segment.Tag, segment.RequestedBy, segment.State, segment.AcceptedAt.UTC())
		if err != nil {
			t.Fatalf("insert train segment %s: %v", segment.Branch, err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatalf("segment id %s: %v", segment.Branch, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func observeIntegrationReportRepoKey(t *testing.T, dataDir, project string) string {
	t.Helper()
	conn := backupTestOpen(t, pathsOf(dataDir).Database, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close report fixture database: %v", err)
		}
	}()
	var id int64
	if err := conn.QueryRow(`SELECT id FROM projects WHERE name = ?`, project).Scan(&id); err != nil {
		t.Fatalf("look up project %s: %v", project, err)
	}
	return "project:" + strconv.FormatInt(id, 10)
}

func observeIntegrationSeedReportTarget(t *testing.T, dataDir, repo, target string) {
	t.Helper()
	head := "report-head-" + target
	observeIntegrationExec(t, dataDir, `INSERT OR IGNORE INTO train_targets
		(repo, target, target_head, next_base, last_landed_head, observed_at, updated)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		repo, target, head, head, head, startTestFixedTime.UTC(), startTestFixedTime.UTC())
}

type observeIntegrationReportSegmentSeed struct {
	Repo        string
	Target      string
	Branch      string
	Kind        string
	Base        string
	Head        string
	Tag         string
	RequestedBy string
	State       string
	AcceptedAt  time.Time
	Ended       time.Time
}

func observeIntegrationInsertReportSegment(t *testing.T, dataDir string, seed observeIntegrationReportSegmentSeed) int64 {
	t.Helper()
	conn := backupTestOpen(t, pathsOf(dataDir).Database, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close report segment database: %v", err)
		}
	}()
	result, err := conn.Exec(`INSERT INTO train_segments
		(repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		seed.Repo, seed.Target, seed.Branch, seed.Kind, seed.Base, seed.Head, seed.Tag,
		seed.RequestedBy, seed.State, seed.AcceptedAt.UTC(), seed.Ended.UTC())
	if err != nil {
		t.Fatalf("insert report segment %s: %v", seed.Branch, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("report segment %s id: %v", seed.Branch, err)
	}
	return id
}

func observeIntegrationInsertReportRun(
	t *testing.T, dataDir, repo string, segmentID, githubRunID int64,
	verdict string, started, ended time.Time,
) {
	t.Helper()
	observeIntegrationExec(t, dataDir, `INSERT INTO train_runs
		(repo, segment_id, github_run_id, run_attempt, verdict, started, ended)
		VALUES (?, ?, ?, 1, ?, ?, ?)`,
		repo, segmentID, githubRunID, verdict, started.UTC(), ended.UTC())
}

func observeIntegrationInsertReportEvent(
	t *testing.T, dataDir, repo, target, eventType string, at time.Time, payload map[string]any,
) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode report event %s payload: %v", eventType, err)
	}
	observeIntegrationExec(t, dataDir, `INSERT INTO train_events (repo, target, at, type, payload)
		VALUES (?, ?, ?, ?, ?)`, repo, target, at.UTC(), eventType, string(raw))
}

func observeIntegrationDecodeReportView(t *testing.T, res observeIntegrationResponse) observe.ReportView {
	t.Helper()
	observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.report/v1")
	var view observe.ReportView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decode report view %s: %v", res.body, err)
	}
	return view
}

func observeIntegrationDecodeFleetView(t *testing.T, res observeIntegrationResponse) observe.FleetView {
	t.Helper()
	observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.fleet/v1")
	var view observe.FleetView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decode fleet view %s: %v", res.body, err)
	}
	return view
}

func observeIntegrationDecodeTrainView(t *testing.T, res observeIntegrationResponse) observe.TrainView {
	t.Helper()
	observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.train/v1")
	var view observe.TrainView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decode train view %s: %v", res.body, err)
	}
	return view
}

func observeIntegrationAssertWeakETag(t *testing.T, etag string) {
	t.Helper()
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) || len(etag) != len(`W/"`)+64+1 {
		t.Errorf("ETag = %q, want weak 64-hex ETag", etag)
	}
}

func observeIntegrationAssertHostedResources(t *testing.T, resources []observe.ResourceView) {
	t.Helper()
	if len(resources) != 1 {
		t.Fatalf("resources = %+v, want one hosted pool", resources)
	}
	resource := resources[0]
	if resource.Pool != "hosted" || resource.Kind != "hosted" ||
		resource.Online != 0 || resource.Busy != 0 || resource.Pending != 0 ||
		resource.MaxConcurrentJobs != nil || resource.InProgress != 0 || resource.Available != nil {
		t.Errorf("resource = %+v, want default hosted pool", resource)
	}
}

func observeIntegrationRawJSONString(t *testing.T, raw json.RawMessage, field string) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("%s raw JSON %s is not a string: %v", field, raw, err)
	}
	return value
}

func observeIntegrationAssertRawNull(t *testing.T, raw json.RawMessage, field string) {
	t.Helper()
	if strings.TrimSpace(string(raw)) != "null" {
		t.Errorf("%s = %s, want null", field, raw)
	}
}

// TestObserveIntegrationFleetAndTrainViews checks the complete FleetView and
// TrainView projections through a real host with two projects sharing the same
// target and segment branch names.
func TestObserveIntegrationFleetAndTrainViews(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
	alphaRepo := f.repo(observeIntegrationAlpha)
	betaRepo := f.repo(observeIntegrationBeta)
	betaClone := betaRepo.Path()
	betaHead := betaRepo.Commit(betaClone, map[string]string{"beta.txt": "beta\n"})
	betaRepo.Push(betaClone, "main")
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" || betaHead == "" || alphaHead == betaHead {
		t.Fatalf("project main heads = alpha %q beta %q, want distinct non-empty heads", alphaHead, betaHead)
	}
	f.start()
	f.registerProject(observeIntegrationAlpha)
	f.registerProject(observeIntegrationBeta)

	for _, project := range []string{observeIntegrationAlpha, observeIntegrationBeta} {
		res := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+project, nil, nil)
		observeIntegrationDecodeTrainView(t, res)
	}
	pauseRes := f.request(http.MethodPost, observeIntegrationProjectPath("/api/v1/trains/targets/main/pause", observeIntegrationBeta), nil,
		map[string]any{"reason": "beta hold", "requested_by": "tester-beta"})
	if pauseRes.status != http.StatusOK {
		t.Fatalf("pause beta: status %d, body %s", pauseRes.status, pauseRes.body)
	}

	brokenSince := startTestFixedTime.Add(-2 * time.Hour)
	alphaSeg1Head := strings.Repeat("1", 40)
	alphaSeg2Head := strings.Repeat("2", 40)
	alphaSeg3Head := strings.Repeat("3", 40)
	alphaIDs := observeIntegrationSeedTargetState(t, f.dataDir, alphaHead, alphaSeg3Head, 17, &brokenSince, "alpha-last-passed",
		[]observeIntegrationSegmentSeed{
			{
				Branch: "train/main/feature", Kind: "segment", Base: alphaHead, Head: alphaSeg1Head,
				Tag: "alpha-tag-1", RequestedBy: "tester-alpha", State: "accepted",
				AcceptedAt: startTestFixedTime.Add(-25 * time.Second),
			},
			{
				Branch: "train/main/second", Kind: "segment", Base: alphaSeg1Head, Head: alphaSeg2Head,
				Tag: "alpha-tag-2", RequestedBy: "tester-alpha", State: "passed",
				AcceptedAt: startTestFixedTime.Add(-13 * time.Second),
			},
			{
				Branch: "train/main/third", Kind: "urgent", Base: alphaSeg2Head, Head: alphaSeg3Head,
				Tag: "alpha-tag-3", RequestedBy: "tester-alpha", State: "failed",
				AcceptedAt: startTestFixedTime.Add(-3 * time.Second),
			},
		})
	betaSegHead := strings.Repeat("4", 40)
	betaIDs := observeIntegrationSeedTargetState(t, f.dataDir, betaHead, betaSegHead, 9, nil, "",
		[]observeIntegrationSegmentSeed{{
			Branch: "train/main/feature", Kind: "segment", Base: betaHead, Head: betaSegHead,
			Tag: "beta-tag-1", RequestedBy: "tester-beta", State: "accepted",
			AcceptedAt: startTestFixedTime.Add(-15 * time.Second),
		}})

	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}

	alphaFleetRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, accept, nil)
	alphaFleet := observeIntegrationDecodeFleetView(t, alphaFleetRes)
	if len(alphaFleet.Targets) != 1 {
		t.Fatalf("alpha fleet targets = %+v, want one", alphaFleet.Targets)
	}
	alphaEntry := alphaFleet.Targets[0]
	if alphaEntry.Target != "main" || alphaEntry.Source != "configured" || alphaEntry.Phase != "broken" ||
		alphaEntry.Cursor != 17 || alphaEntry.Head != alphaHead || alphaEntry.NextBase != alphaSeg3Head ||
		alphaEntry.OpenSegments != 3 || alphaEntry.FailedSegments != 1 ||
		!alphaEntry.Broken || alphaEntry.Paused || !alphaEntry.ObservedAt.Equal(startTestFixedTime) {
		t.Errorf("alpha fleet entry = %+v, want broken main with three open segments", alphaEntry)
	}

	betaFleetRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationBeta, accept, nil)
	betaFleet := observeIntegrationDecodeFleetView(t, betaFleetRes)
	if len(betaFleet.Targets) != 1 {
		t.Fatalf("beta fleet targets = %+v, want one", betaFleet.Targets)
	}
	betaEntry := betaFleet.Targets[0]
	if betaEntry.Target != "main" || betaEntry.Source != "configured" || betaEntry.Phase != "paused" ||
		betaEntry.Cursor != 9 || betaEntry.Head != betaHead || betaEntry.NextBase != betaSegHead ||
		betaEntry.OpenSegments != 1 || betaEntry.FailedSegments != 0 ||
		betaEntry.Broken || !betaEntry.Paused || !betaEntry.ObservedAt.Equal(startTestFixedTime) {
		t.Errorf("beta fleet entry = %+v, want paused main with one open segment", betaEntry)
	}

	alphaRes := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+observeIntegrationAlpha, accept, nil)
	alphaView := observeIntegrationDecodeTrainView(t, alphaRes)
	if alphaView.Target != "main" || alphaView.Phase != "broken" || alphaView.Cursor != 17 ||
		alphaView.Head != alphaHead || alphaView.NextBase != alphaSeg3Head ||
		!alphaView.ObservedAt.Equal(startTestFixedTime) {
		t.Errorf("alpha train view summary = %+v, want broken main at cursor 17", alphaView)
	}
	if len(alphaView.Segments) != 3 {
		t.Fatalf("alpha train view segments = %+v, want three", alphaView.Segments)
	}
	alphaSeg0 := alphaView.Segments[0]
	if alphaSeg0.ID != alphaIDs[0] || alphaSeg0.Position != 1 || alphaSeg0.Kind != "segment" ||
		alphaSeg0.Branch != "train/main/feature" || alphaSeg0.Base != alphaHead || alphaSeg0.Head != alphaSeg1Head ||
		alphaSeg0.State != "accepted" || alphaSeg0.Phase != "queued" || alphaSeg0.Tag != "alpha-tag-1" ||
		alphaSeg0.RequestedBy != "tester-alpha" || alphaSeg0.AgeSeconds != 25 ||
		alphaSeg0.Blocker.Reason != "breakage" {
		t.Errorf("alpha segment 0 = %+v, want queued segment blocked by breakage", alphaSeg0)
	}
	if got, want := observeIntegrationRawJSONString(t, alphaSeg0.Blocker.Detail, "segment 0 blocker detail"),
		"broken since "+brokenSince.Format(time.RFC3339); got != want {
		t.Errorf("segment 0 blocker detail = %q, want %q", got, want)
	}
	observeIntegrationAssertRawNull(t, alphaSeg0.Failure, "segment 0 failure")
	alphaSeg1 := alphaView.Segments[1]
	if alphaSeg1.ID != alphaIDs[1] || alphaSeg1.Position != 2 || alphaSeg1.Branch != "train/main/second" ||
		alphaSeg1.State != "passed" || alphaSeg1.Phase != "waiting" || alphaSeg1.Tag != "alpha-tag-2" ||
		alphaSeg1.AgeSeconds != 13 || alphaSeg1.Blocker.Reason != "predecessor_not_landed" {
		t.Errorf("alpha segment 1 = %+v, want waiting passed segment", alphaSeg1)
	}
	if got := observeIntegrationRawJSONString(t, alphaSeg1.Blocker.Detail, "segment 1 blocker detail"); got != "1" {
		t.Errorf("segment 1 blocker detail = %q, want 1", got)
	}
	observeIntegrationAssertRawNull(t, alphaSeg1.Failure, "segment 1 failure")
	alphaSeg2 := alphaView.Segments[2]
	if alphaSeg2.ID != alphaIDs[2] || alphaSeg2.Position != 3 || alphaSeg2.Kind != "urgent" ||
		alphaSeg2.Branch != "train/main/third" || alphaSeg2.State != "failed" || alphaSeg2.Phase != "failed" ||
		alphaSeg2.Tag != "alpha-tag-3" || alphaSeg2.AgeSeconds != 3 || alphaSeg2.Blocker.Reason != "failure_pending" {
		t.Errorf("alpha segment 2 = %+v, want failed urgent segment", alphaSeg2)
	}
	observeIntegrationAssertRawNull(t, alphaSeg2.Blocker.Detail, "segment 2 blocker detail")
	observeIntegrationAssertRawNull(t, alphaSeg2.Failure, "segment 2 failure")
	if alphaView.Breakage == nil || !alphaView.Breakage.Since.Equal(brokenSince) ||
		strings.TrimSpace(string(alphaView.Breakage.Failing)) != "[]" ||
		alphaView.Breakage.LastPassed == nil || *alphaView.Breakage.LastPassed != "alpha-last-passed" {
		t.Errorf("alpha breakage = %+v, want open breakage since %v with no last-passed mismatch", alphaView.Breakage, brokenSince)
	}
	if alphaView.Paused != nil {
		t.Errorf("alpha paused = %+v, want nil", alphaView.Paused)
	}
	observeIntegrationAssertHostedResources(t, alphaView.Resources)
	observeIntegrationAssertWeakETag(t, alphaRes.header.Get("ETag"))
	if got := alphaRes.header.Get("X-Devflow-Observe-Cursor"); got != "17" {
		t.Errorf("alpha cursor header = %q, want 17", got)
	}

	betaRes := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+observeIntegrationBeta, accept, nil)
	betaView := observeIntegrationDecodeTrainView(t, betaRes)
	if betaView.Target != "main" || betaView.Phase != "paused" || betaView.Cursor != 9 ||
		betaView.Head != betaHead || betaView.NextBase != betaSegHead ||
		!betaView.ObservedAt.Equal(startTestFixedTime) {
		t.Errorf("beta train view summary = %+v, want paused main at cursor 9", betaView)
	}
	if len(betaView.Segments) != 1 {
		t.Fatalf("beta train view segments = %+v, want one", betaView.Segments)
	}
	betaSeg := betaView.Segments[0]
	if betaSeg.ID != betaIDs[0] || betaSeg.Position != 1 || betaSeg.Branch != "train/main/feature" ||
		betaSeg.Base != betaHead || betaSeg.Head != betaSegHead || betaSeg.State != "accepted" ||
		betaSeg.Phase != "queued" || betaSeg.Tag != "beta-tag-1" || betaSeg.RequestedBy != "tester-beta" ||
		betaSeg.AgeSeconds != 15 || betaSeg.Blocker.Reason != "paused" {
		t.Errorf("beta segment = %+v, want queued segment blocked by pause", betaSeg)
	}
	wantPausedDetail := "paused since " + startTestFixedTime.Format(time.RFC3339) + ": beta hold"
	if got := observeIntegrationRawJSONString(t, betaSeg.Blocker.Detail, "beta blocker detail"); got != wantPausedDetail {
		t.Errorf("beta blocker detail = %q, want %q", got, wantPausedDetail)
	}
	observeIntegrationAssertRawNull(t, betaSeg.Failure, "beta segment failure")
	if betaView.Breakage != nil {
		t.Errorf("beta breakage = %+v, want nil", betaView.Breakage)
	}
	if betaView.Paused == nil || !betaView.Paused.Since.Equal(startTestFixedTime) || betaView.Paused.Reason != "beta hold" {
		t.Errorf("beta paused = %+v, want beta hold since fixed time", betaView.Paused)
	}
	observeIntegrationAssertHostedResources(t, betaView.Resources)
	observeIntegrationAssertWeakETag(t, betaRes.header.Get("ETag"))
	if got := betaRes.header.Get("X-Devflow-Observe-Cursor"); got != "9" {
		t.Errorf("beta cursor header = %q, want 9", got)
	}
	if strings.Contains(string(alphaRes.body), "beta-tag-1") || strings.Contains(string(betaRes.body), "alpha-tag-1") {
		t.Error("train views leak state across projects")
	}
}

func TestObserveIntegrationViewsETagAndPartialFailures(t *testing.T) {
	t.Run("weak etag ignores age and reflects content changes", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		f.start()
		alphaRepo := f.registerProject(observeIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		path := "/api/v1/observe/trains/main?project=" + observeIntegrationAlpha
		observeIntegrationDecodeTrainView(t, f.request(http.MethodGet, path, nil, nil))
		segmentHead := strings.Repeat("5", 40)
		segmentIDs := observeIntegrationSeedTargetState(t, f.dataDir, alphaHead, segmentHead, 5, nil, "",
			[]observeIntegrationSegmentSeed{{
				Branch: "train/main/etag", Kind: "segment", Base: alphaHead, Head: segmentHead,
				Tag: "etag-tag", RequestedBy: "tester-alpha", State: "accepted",
				AcceptedAt: startTestFixedTime.Add(-10 * time.Second),
			}})

		first := f.request(http.MethodGet, path, nil, nil)
		firstView := observeIntegrationDecodeTrainView(t, first)
		etag := first.header.Get("ETag")
		observeIntegrationAssertWeakETag(t, etag)
		if firstView.Cursor != 5 || len(firstView.Segments) != 1 || firstView.Segments[0].AgeSeconds != 10 {
			t.Fatalf("first train view = %+v, want cursor 5 with age 10", firstView)
		}
		if got := first.header.Get("X-Devflow-Observe-Cursor"); got != "5" {
			t.Errorf("cursor header = %q, want 5", got)
		}

		f.clk.Advance(7 * time.Second)
		second := f.request(http.MethodGet, path, nil, nil)
		secondView := observeIntegrationDecodeTrainView(t, second)
		if secondView.Segments[0].AgeSeconds != 17 {
			t.Fatalf("second train view age = %d, want 17", secondView.Segments[0].AgeSeconds)
		}
		if got := second.header.Get("ETag"); got != etag {
			t.Errorf("ETag after age change = %q, want %q", got, etag)
		}
		weakTag := strings.TrimPrefix(etag, "W/")
		for _, condition := range []string{etag, weakTag, "w/" + weakTag, `"other", ` + etag, "*"} {
			res := f.request(http.MethodGet, path, map[string]string{"If-None-Match": condition}, nil)
			if res.status != http.StatusNotModified {
				t.Errorf("If-None-Match %q status = %d, want 304; body %s", condition, res.status, res.body)
				continue
			}
			if len(res.body) != 0 {
				t.Errorf("If-None-Match %q body = %q, want empty", condition, res.body)
			}
			if got := res.header.Get(observeIntegrationObserveAPIHeader); got != observeIntegrationObserveAPISchema {
				t.Errorf("304 %s = %q, want %q", observeIntegrationObserveAPIHeader, got, observeIntegrationObserveAPISchema)
			}
			if got := res.header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("304 Cache-Control = %q, want no-store", got)
			}
			if got := res.header.Get("ETag"); got != etag {
				t.Errorf("304 ETag = %q, want %q", got, etag)
			}
			if got := res.header.Get("X-Devflow-Observe-Cursor"); got != "5" {
				t.Errorf("304 cursor = %q, want 5", got)
			}
		}
		mismatch := f.request(http.MethodGet, path, map[string]string{"If-None-Match": `"other"`}, nil)
		if mismatch.status != http.StatusOK {
			t.Errorf("mismatched If-None-Match status = %d, want 200", mismatch.status)
		}

		observeIntegrationExec(t, f.dataDir, `UPDATE train_segments SET tag = ? WHERE id = ?`, "changed-tag", segmentIDs[0])
		changed := f.request(http.MethodGet, path, map[string]string{"If-None-Match": etag}, nil)
		if changed.status != http.StatusOK {
			t.Fatalf("changed content status = %d, want 200; body %s", changed.status, changed.body)
		}
		changedView := observeIntegrationDecodeTrainView(t, changed)
		changedETag := changed.header.Get("ETag")
		observeIntegrationAssertWeakETag(t, changedETag)
		if changedETag == etag {
			t.Errorf("ETag after content change = %q, want different from %q", changedETag, etag)
		}
		if changedView.Segments[0].Tag != "changed-tag" {
			t.Errorf("changed segment tag = %q, want changed-tag", changedView.Segments[0].Tag)
		}
	})

	t.Run("partial target failure yields unknown entry", func(t *testing.T) {
		config := "train:\n  enabled: true\n  allowed-targets: [\"main\", \"release\"]\nobserve:\n  enabled: true\n"
		f := newObserveIntegrationFixture(t, config)
		f.start()
		f.registerProject(observeIntegrationAlpha)
		observeIntegrationDecodeTrainView(t, f.request(http.MethodGet,
			"/api/v1/observe/trains/main?project="+observeIntegrationAlpha, nil, nil))
		f.github.Fail(fakegithub.Fault{Kind: "auth"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
		fleet := observeIntegrationDecodeFleetView(t, res)
		if len(fleet.Targets) != 2 {
			t.Fatalf("fleet targets = %+v, want main and release", fleet.Targets)
		}
		main := fleet.Targets[0]
		if main.Target != "main" || main.Source != "configured" || main.Phase != "idle" ||
			main.OpenSegments != 0 || main.Broken || main.Paused {
			t.Errorf("main fleet entry = %+v, want healthy idle entry", main)
		}
		release := fleet.Targets[1]
		if release.Target != "release" || release.Source != "configured" || release.Phase != "unknown" ||
			release.Cursor != 0 || release.Head != "" || release.NextBase != "" ||
			release.OpenSegments != 0 || release.FailedSegments != 0 ||
			release.Broken || release.Paused || !release.ObservedAt.IsZero() {
			t.Errorf("release fleet entry = %+v, want zero-valued unknown entry", release)
		}
		raw := strings.ToLower(string(res.body))
		if strings.Contains(raw, "cause") || strings.Contains(raw, "github") {
			t.Errorf("partial failure response leaks failure cause: %s", res.body)
		}

		found := false
		for _, record := range startTestLogRecords(t, f.dataDir) {
			msg, _ := record["msg"].(string)
			if msg != "observe.train_read_failed" {
				continue
			}
			if record["operation"] != "observe.trains" || record["target"] != "release" ||
				record["project"] != observeIntegrationAlpha {
				continue
			}
			if cause, _ := record["cause"].(string); strings.TrimSpace(cause) == "" {
				t.Errorf("observe.train_read_failed record lacks cause: %v", record)
			}
			found = true
		}
		if !found {
			t.Errorf("log lacks observe.train_read_failed record for release; log %s", f.logText())
		}
	})

	t.Run("all target failures map to external unavailable", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		f.start()
		alphaRepo := f.registerProject(observeIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		observeIntegrationDecodeTrainView(t, f.request(http.MethodGet,
			"/api/v1/observe/trains/main?project="+observeIntegrationAlpha, nil, nil))
		observeIntegrationExec(t, f.dataDir,
			`UPDATE train_targets SET invalid_at = ?, updated = ? WHERE target_head = ?`,
			startTestFixedTime, startTestFixedTime, alphaHead)
		f.github.Fail(fakegithub.Fault{Kind: "auth"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.ExternalUnavailable, http.StatusBadGateway)
		raw := strings.ToLower(string(res.body))
		if strings.Contains(raw, "github") {
			t.Errorf("all-failure response leaks failure cause: %s", res.body)
		}
	})
}

// TestObserveIntegrationReportViewsAndErrors checks the complete ReportView
// projection, partial and total failures, validation errors and log redaction
// through a real host and train service.
func TestObserveIntegrationReportViewsAndErrors(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainReportTargets)
	f.start()
	f.registerProject(observeIntegrationAlpha)
	f.registerProject(observeIntegrationBeta)
	alphaRepo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationAlpha)
	observeIntegrationSeedReportTarget(t, f.dataDir, alphaRepo, "main")

	now := startTestFixedTime
	seg1Accepted := now.Add(-10*time.Minute - 20*time.Second)
	seg1Ended := now.Add(-10 * time.Minute)
	seg1 := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/report-landed-1", Kind: "segment",
		Base: "base-alpha-1", Head: "head-alpha-1", Tag: "alpha-landed-1", RequestedBy: "tester-alpha",
		State: "landed", AcceptedAt: seg1Accepted, Ended: seg1Ended,
	})
	seg2Accepted := now.Add(-5*time.Minute - 41*time.Second)
	seg2Ended := now.Add(-5 * time.Minute)
	seg2 := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/report-landed-2", Kind: "urgent",
		Base: "base-alpha-2", Head: "head-alpha-2", Tag: "alpha-landed-2", RequestedBy: "tester-alpha",
		State: "landed", AcceptedAt: seg2Accepted, Ended: seg2Ended,
	})
	seg3 := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/report-voided", Kind: "segment",
		Base: "base-alpha-3", Head: "head-alpha-3", Tag: "alpha-voided-1", RequestedBy: "tester-alpha",
		State: "voided", AcceptedAt: now.Add(-20 * time.Minute), Ended: now.Add(-15 * time.Minute),
	})
	observeIntegrationInsertReportRun(t, f.dataDir, alphaRepo, seg1, 7001, "passed",
		seg1Ended.Add(-15*time.Second), seg1Ended.Add(-10*time.Second))
	observeIntegrationInsertReportRun(t, f.dataDir, alphaRepo, seg2, 7002, "failed",
		seg2Ended.Add(-20*time.Second), seg2Ended.Add(-10*time.Second))

	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_accepted", seg1Accepted,
		map[string]any{"segment_id": seg1, "kind": "segment"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_accepted", seg2Accepted,
		map[string]any{"segment_id": seg2, "kind": "urgent"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_retry_requested", now.Add(-4*time.Minute),
		map[string]any{"segment_id": seg3, "requested_by": "tester-alpha"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_voided", now.Add(-15*time.Minute),
		map[string]any{"segment_id": seg3, "reason": "cancelled", "reason_detail": "cancelled by test", "by": "tester-alpha"})
	closedSince := now.Add(-40 * time.Minute)
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "target_breakage_opened", closedSince,
		map[string]any{"since": closedSince, "failing": []any{}})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "target_breakage_closed", now.Add(-20*time.Minute),
		map[string]any{"since": closedSince, "closed_at": now.Add(-20 * time.Minute), "failing": []any{}})
	openSince := now.Add(-30 * time.Minute)
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "target_breakage_opened", openSince,
		map[string]any{"since": openSince, "failing": []any{}})

	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
	base := "/api/v1/observe/report?project=" + observeIntegrationAlpha

	allRes := f.request(http.MethodGet, base, accept, nil)
	view := observeIntegrationDecodeReportView(t, allRes)
	if len(view.Targets) != 1 || view.Targets[0].Target != "main" {
		t.Fatalf("cross-target report targets = %+v, want only main", view.Targets)
	}
	if len(view.Errors) != 1 || view.Errors[0].Target != "release" || strings.TrimSpace(view.Errors[0].Cause) == "" {
		t.Fatalf("cross-target report errors = %+v, want sanitized release failure", view.Errors)
	}
	if strings.Contains(strings.ToLower(view.Errors[0].Cause), "http") ||
		strings.Contains(view.Errors[0].Cause, "secret") {
		t.Errorf("report error cause leaks details: %q", view.Errors[0].Cause)
	}
	if !view.From.Equal(now.Add(-24*time.Hour)) || !view.To.Equal(now) {
		t.Errorf("report bounds = %v/%v, want %v/%v", view.From, view.To, now.Add(-24*time.Hour), now)
	}
	target := view.Targets[0]
	if len(target.Landed) != 2 || target.Landed[0].SegmentID != seg2 || target.Landed[0].DurationSeconds != 41 ||
		target.Landed[0].Tag != "alpha-landed-2" ||
		target.Landed[1].SegmentID != seg1 || target.Landed[1].DurationSeconds != 20 ||
		target.Landed[1].Tag != "alpha-landed-1" {
		t.Errorf("landed = %+v, want seg %d then %d with durations 41/20", target.Landed, seg2, seg1)
	}
	if len(target.Voided) != 1 || target.Voided[0].SegmentID != seg3 ||
		target.Voided[0].Reason != "cancelled" || target.Voided[0].Tag != "alpha-voided-1" ||
		target.Voided[0].ReasonDetail != "cancelled by test" {
		t.Errorf("voided = %+v, want cancelled seg %d", target.Voided, seg3)
	}
	if target.Checks.Runs != 2 || target.Checks.Passed != 1 || target.Checks.Failed != 1 ||
		target.Checks.MedianRunSeconds != 7 {
		t.Errorf("checks = %+v, want runs 2 passed 1 failed 1 median 7", target.Checks)
	}
	if target.Rates.FirstPass == nil || *target.Rates.FirstPass != 0.5 ||
		target.Rates.FirstPassNumerator != 1 || target.Rates.FirstPassDenominator != 2 ||
		target.Rates.MedianTimeToLandSeconds != 30 {
		t.Errorf("rates = %+v, want 0.5 (1/2) and median 30", target.Rates)
	}
	if len(target.Breakages) != 2 {
		t.Fatalf("breakages = %+v, want one closed and one open", target.Breakages)
	}
	closedCount := 0
	for _, breakage := range target.Breakages {
		if breakage.ClosedAt != nil {
			closedCount++
		}
		if len(breakage.Failing) == 0 || strings.TrimSpace(string(breakage.Failing)) != "[]" {
			t.Errorf("breakage failing = %s, want []", breakage.Failing)
		}
	}
	if closedCount != 1 {
		t.Errorf("closed breakages = %d, want 1 in %+v", closedCount, target.Breakages)
	}
	if target.Retries != 1 || target.UrgentInserts != 1 {
		t.Errorf("retries/urgent = %d/%d, want 1/1", target.Retries, target.UrgentInserts)
	}
	var performance map[string]any
	if err := json.Unmarshal(target.Performance, &performance); err != nil {
		t.Fatalf("performance raw JSON %s: %v", target.Performance, err)
	}
	if histograms, ok := performance["histograms"].([]any); !ok || len(histograms) == 0 {
		t.Errorf("performance = %s, want histograms array", target.Performance)
	}
	var hasMore map[string]any
	if err := json.Unmarshal(target.HasMore, &hasMore); err != nil {
		t.Fatalf("has_more raw JSON %s: %v", target.HasMore, err)
	}
	for _, key := range []string{"landed", "voided", "breakages"} {
		if hasMore[key] != false {
			t.Errorf("has_more[%q] = %v, want false", key, hasMore[key])
		}
	}
	if view.Total.Landed != 2 || view.Total.VoidedByReason["cancelled"] != 1 || len(view.Total.VoidedByReason) != 1 ||
		view.Total.CheckRuns != 2 || view.Total.CheckPassed != 1 || view.Total.CheckFailed != 1 ||
		view.Total.FirstPass == nil || *view.Total.FirstPass != 0.5 ||
		view.Total.FirstPassNumerator != 1 || view.Total.FirstPassDenominator != 2 ||
		view.Total.MedianTimeToLandSeconds != 30 || view.Total.OpenBreakages != 1 ||
		view.Total.BreakageSeconds != 1200 || view.Total.Retries != 1 || view.Total.UrgentInserts != 1 {
		t.Errorf("totals = %+v, want complete aggregate", view.Total)
	}

	foundTargetLog := false
	for _, record := range startTestLogRecords(t, f.dataDir) {
		msg, _ := record["msg"].(string)
		if msg != "observe.report_target_failed" {
			continue
		}
		if record["target"] != "release" {
			continue
		}
		cause, _ := record["cause"].(string)
		if strings.TrimSpace(cause) == "" || strings.Contains(cause, "http") {
			t.Errorf("observe.report_target_failed cause = %q, want sanitized text", cause)
		}
		foundTargetLog = true
	}
	if !foundTargetLog {
		t.Errorf("log lacks observe.report_target_failed for release: %s", f.logText())
	}

	t.Run("single target main success", func(t *testing.T) {
		res := f.request(http.MethodGet, base+"&target=main", accept, nil)
		view := observeIntegrationDecodeReportView(t, res)
		if len(view.Targets) != 1 || view.Targets[0].Target != "main" ||
			len(view.Errors) != 0 || view.Total.Landed != 2 {
			t.Errorf("single-target report = %+v, want main with two landed and no errors", view)
		}
	})

	t.Run("single target failure returns mapped apperr", func(t *testing.T) {
		res := f.request(http.MethodGet, base+"&target=release", accept, nil)
		observeIntegrationAssertProblem(t, res, apperr.NotFound, http.StatusNotFound)
	})

	t.Run("target project and accept validation", func(t *testing.T) {
		res := f.request(http.MethodGet, base+"&target=missing", accept, nil)
		observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		res = f.request(http.MethodGet, "/api/v1/observe/report?project=acme/missing", accept, nil)
		observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)
		res = f.request(http.MethodGet, base, map[string]string{
			"Accept": observeIntegrationObserveACCEPTMedia + "; version=2",
		}, nil)
		body := observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "unsupported observe API version") {
			t.Errorf("accept detail = %q, want unsupported observe API version", body.Detail)
		}
	})

	t.Run("since validation and explicit window", func(t *testing.T) {
		for _, suffix := range []string{
			"&since=bad",
			"&since=" + now.Add(-30*24*time.Hour-time.Second).Format(time.RFC3339Nano),
			"&since=" + now.Add(time.Second).Format(time.RFC3339Nano),
		} {
			res := f.request(http.MethodGet, base+suffix, accept, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		}
		explicit := now.Add(-time.Hour)
		res := f.request(http.MethodGet, base+"&target=main&since="+explicit.Format(time.RFC3339Nano), accept, nil)
		view := observeIntegrationDecodeReportView(t, res)
		if !view.From.Equal(explicit) || !view.To.Equal(now) {
			t.Errorf("explicit since bounds = %v/%v, want %v/%v", view.From, view.To, explicit, now)
		}
	})

	t.Run("all target failures map to external unavailable", func(t *testing.T) {
		betaRepo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationBeta)
		observeIntegrationSeedReportTarget(t, f.dataDir, betaRepo, "main")
		observeIntegrationSeedReportTarget(t, f.dataDir, betaRepo, "release")
		observeIntegrationExec(t, f.dataDir,
			`UPDATE train_targets SET invalid_at = ?, updated = ? WHERE repo = ?`,
			now.UTC(), now.UTC(), betaRepo)
		res := f.request(http.MethodGet, "/api/v1/observe/report?project="+observeIntegrationBeta, accept, nil)
		observeIntegrationAssertProblem(t, res, apperr.ExternalUnavailable, http.StatusBadGateway)
	})

	t.Run("target with empty report data", func(t *testing.T) {
		empty := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		empty.start()
		empty.registerProject(observeIntegrationAlpha)
		repo := observeIntegrationReportRepoKey(t, empty.dataDir, observeIntegrationAlpha)
		observeIntegrationSeedReportTarget(t, empty.dataDir, repo, "main")
		res := empty.request(http.MethodGet, "/api/v1/observe/report?project="+observeIntegrationAlpha+"&target=main", accept, nil)
		view := observeIntegrationDecodeReportView(t, res)
		if !view.From.Equal(now.Add(-24*time.Hour)) || !view.To.Equal(now) ||
			len(view.Targets) != 1 || view.Targets[0].Target != "main" ||
			len(view.Targets[0].Landed) != 0 || len(view.Targets[0].Voided) != 0 ||
			len(view.Targets[0].Breakages) != 0 || view.Targets[0].Rates.FirstPass != nil ||
			len(view.Errors) != 0 || view.Total.Landed != 0 || len(view.Total.VoidedByReason) != 0 ||
			view.Total.FirstPass != nil {
			t.Errorf("empty-target report = %+v, want empty main target and totals", view)
		}
	})
}

// TestObserveIntegrationReportMetricsAndIsolation checks report gauges and
// real seeded report histograms in the Prometheus text output, project/target
// labels, absence of collection failure logs and two-project isolation through
// a real host and train service.
func TestObserveIntegrationReportMetricsAndIsolation(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainReportMetrics)
	f.start()
	f.registerProject(observeIntegrationAlpha)
	f.registerProject(observeIntegrationBeta)
	alphaRepo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationAlpha)
	betaRepo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationBeta)
	now := startTestFixedTime

	observeIntegrationSeedReportTarget(t, f.dataDir, alphaRepo, "main")
	alphaSeg1 := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/metrics-landed-1", Kind: "segment",
		Base: "base-alpha-m1", Head: "head-alpha-m1", Tag: "alpha-landed-1", RequestedBy: "tester-alpha",
		State: "landed", AcceptedAt: now.Add(-10*time.Minute - 20*time.Second), Ended: now.Add(-10 * time.Minute),
	})
	alphaSeg2 := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/metrics-landed-2", Kind: "segment",
		Base: "base-alpha-m2", Head: "head-alpha-m2", Tag: "alpha-landed-2", RequestedBy: "tester-alpha",
		State: "landed", AcceptedAt: now.Add(-5*time.Minute - 41*time.Second), Ended: now.Add(-5 * time.Minute),
	})
	alphaVoided := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepo, Target: "main", Branch: "train/main/metrics-voided", Kind: "segment",
		Base: "base-alpha-m3", Head: "head-alpha-m3", Tag: "alpha-voided-1", RequestedBy: "tester-alpha",
		State: "voided", AcceptedAt: now.Add(-20 * time.Minute), Ended: now.Add(-15 * time.Minute),
	})
	observeIntegrationInsertReportRun(t, f.dataDir, alphaRepo, alphaSeg1, 7101, "passed",
		now.Add(-10*time.Minute-15*time.Second), now.Add(-10*time.Minute-10*time.Second))
	observeIntegrationInsertReportRun(t, f.dataDir, alphaRepo, alphaSeg2, 7102, "failed",
		now.Add(-5*time.Minute-20*time.Second), now.Add(-5*time.Minute-10*time.Second))
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_accepted", now.Add(-11*time.Minute),
		map[string]any{"segment_id": alphaSeg1, "kind": "segment"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_accepted", now.Add(-6*time.Minute),
		map[string]any{"segment_id": alphaSeg2, "kind": "urgent"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_retry_requested", now.Add(-4*time.Minute),
		map[string]any{"segment_id": alphaVoided, "requested_by": "tester-alpha"})
	observeIntegrationInsertReportEvent(t, f.dataDir, alphaRepo, "main", "segment_voided", now.Add(-15*time.Minute),
		map[string]any{"segment_id": alphaVoided, "reason": "cancelled", "reason_detail": "by test", "by": "tester-alpha"})

	observeIntegrationSeedReportTarget(t, f.dataDir, betaRepo, "main")
	betaSeg := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: betaRepo, Target: "main", Branch: "train/main/metrics-landed", Kind: "segment",
		Base: "base-beta-m1", Head: "head-beta-m1", Tag: "beta-landed-1", RequestedBy: "tester-beta",
		State: "landed", AcceptedAt: now.Add(-2*time.Minute - 100*time.Second), Ended: now.Add(-2 * time.Minute),
	})
	observeIntegrationInsertReportRun(t, f.dataDir, betaRepo, betaSeg, 7201, "passed",
		now.Add(-2*time.Minute-10*time.Second), now.Add(-2*time.Minute-5*time.Second))
	observeIntegrationInsertReportEvent(t, f.dataDir, betaRepo, "main", "segment_voided", now.Add(-3*time.Minute),
		map[string]any{"segment_id": betaSeg + 1, "reason": "timeout", "reason_detail": "timed out", "by": "tester-beta"})

	t.Run("alpha project metrics text and seeded histograms", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		for _, want := range []string{
			"# TYPE devflow_first_pass_ratio gauge",
			`devflow_first_pass_ratio{project="acme/alpha",target="main"} 0.5`,
			`devflow_time_to_land_seconds{project="acme/alpha",target="main"} 30`,
			`devflow_landed_30d{project="acme/alpha",target="main"} 2`,
			`devflow_voided_30d{project="acme/alpha",reason="cancelled",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/alpha",result="passed",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/alpha",result="failed",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/alpha",result="other",target="main"} 0`,
			`devflow_retries_30d{project="acme/alpha",target="main"} 1`,
			`devflow_urgent_inserts_30d{project="acme/alpha",target="main"} 1`,
			"# TYPE devflow_check_run_duration_seconds histogram",
			`devflow_check_run_duration_seconds_bucket{project="acme/alpha",result="passed",target="main",le="+Inf"} 1`,
			`devflow_check_run_duration_seconds_sum{project="acme/alpha",result="passed",target="main"} 5`,
			`devflow_check_run_duration_seconds_count{project="acme/alpha",result="passed",target="main"} 1`,
			`devflow_check_run_duration_seconds_bucket{project="acme/alpha",result="failed",target="main",le="+Inf"} 1`,
			`devflow_check_run_duration_seconds_sum{project="acme/alpha",result="failed",target="main"} 10`,
			`devflow_check_run_duration_seconds_count{project="acme/alpha",result="failed",target="main"} 1`,
			"# TYPE devflow_check_wait_seconds histogram",
			`devflow_check_wait_seconds_bucket{kind="segment",project="acme/alpha",target="main",le="+Inf"} 2`,
			`devflow_check_wait_seconds_sum{kind="segment",project="acme/alpha",target="main"} 26`,
			`devflow_check_wait_seconds_count{kind="segment",project="acme/alpha",target="main"} 2`,
			"# TYPE devflow_segment_duration_seconds histogram",
			`devflow_segment_duration_seconds_bucket{kind="segment",outcome="landed",project="acme/alpha",target="main",le="+Inf"} 2`,
			`devflow_segment_duration_seconds_sum{kind="segment",outcome="landed",project="acme/alpha",target="main"} 61`,
			`devflow_segment_duration_seconds_count{kind="segment",outcome="landed",project="acme/alpha",target="main"} 2`,
			`devflow_segment_duration_seconds_bucket{kind="segment",outcome="voided",project="acme/alpha",target="main",le="+Inf"} 1`,
			`devflow_segment_duration_seconds_sum{kind="segment",outcome="voided",project="acme/alpha",target="main"} 300`,
			`devflow_segment_duration_seconds_count{kind="segment",outcome="voided",project="acme/alpha",target="main"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("metrics body missing %q:\n%s", want, body)
			}
		}
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "devflow_") {
				continue
			}
			if !strings.Contains(line, `project="acme/alpha"`) {
				t.Errorf("metrics sample lacks project label: %s", line)
			}
		}
		for _, forbidden := range []string{observeIntegrationBeta, "merge_train", "devflow_observe_"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("metrics body contains %q:\n%s", forbidden, body)
			}
		}
		for _, record := range startTestLogRecords(t, f.dataDir) {
			msg, _ := record["msg"].(string)
			if msg == "observe.metrics_collect_failed" {
				t.Errorf("real seeded report logged collection failure: %v", record)
			}
		}
	})

	t.Run("all projects and project filter isolate metrics", func(t *testing.T) {
		all := f.request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, all)
		for _, want := range []string{
			`devflow_landed_30d{project="acme/alpha",target="main"} 2`,
			`devflow_landed_30d{project="acme/beta",target="main"} 1`,
			`devflow_first_pass_ratio{project="acme/beta",target="main"} 1`,
			`devflow_time_to_land_seconds{project="acme/beta",target="main"} 100`,
			`devflow_voided_30d{project="acme/beta",reason="timeout",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/beta",result="passed",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/beta",result="failed",target="main"} 0`,
			`devflow_check_runs_30d{project="acme/beta",result="other",target="main"} 0`,
			`devflow_retries_30d{project="acme/beta",target="main"} 0`,
			`devflow_urgent_inserts_30d{project="acme/beta",target="main"} 0`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("all-project metrics body missing %q:\n%s", want, body)
			}
		}
		filtered := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationBeta, nil, nil)
		filteredBody := observeIntegrationAssertMetricsSuccess(t, filtered)
		for _, want := range []string{
			`devflow_landed_30d{project="acme/beta",target="main"} 1`,
			`devflow_check_wait_seconds_sum{kind="segment",project="acme/beta",target="main"} 90`,
			`devflow_check_wait_seconds_count{kind="segment",project="acme/beta",target="main"} 1`,
			`devflow_segment_duration_seconds_sum{kind="segment",outcome="landed",project="acme/beta",target="main"} 100`,
			`devflow_segment_duration_seconds_count{kind="segment",outcome="landed",project="acme/beta",target="main"} 1`,
		} {
			if !strings.Contains(filteredBody, want) {
				t.Errorf("beta metrics body missing %q:\n%s", want, filteredBody)
			}
		}
		for _, forbidden := range []string{observeIntegrationAlpha, "merge_train", "devflow_observe_"} {
			if strings.Contains(filteredBody, forbidden) {
				t.Errorf("beta metrics body contains %q:\n%s", forbidden, filteredBody)
			}
		}
	})

	t.Run("report views stay isolated by project", func(t *testing.T) {
		alphaRes := f.request(http.MethodGet, "/api/v1/observe/report?project="+observeIntegrationAlpha, nil, nil)
		alpha := observeIntegrationDecodeReportView(t, alphaRes)
		if len(alpha.Targets) != 1 || len(alpha.Targets[0].Landed) != 2 ||
			alpha.Targets[0].Landed[0].Tag != "alpha-landed-2" ||
			alpha.Targets[0].Landed[1].Tag != "alpha-landed-1" {
			t.Errorf("alpha report landed = %+v, want alpha tags", alpha.Targets)
		}
		betaRes := f.request(http.MethodGet, "/api/v1/observe/report?project="+observeIntegrationBeta, nil, nil)
		beta := observeIntegrationDecodeReportView(t, betaRes)
		if len(beta.Targets) != 1 || len(beta.Targets[0].Landed) != 1 ||
			beta.Targets[0].Landed[0].Tag != "beta-landed-1" ||
			len(beta.Targets[0].Voided) != 1 || beta.Targets[0].Voided[0].Reason != "timeout" {
			t.Errorf("beta report = %+v, want one beta landed and timeout voided", beta.Targets)
		}
		if strings.Contains(string(alphaRes.body), "beta-") || strings.Contains(string(betaRes.body), "alpha-") {
			t.Error("report views leak state across projects")
		}
	})
}

// TestObserveIntegrationReportDefaultDisabledAndMetricsGate checks the
// explicitly disabled baseline and the observe.enabled=true, metrics=false gate.
func TestObserveIntegrationReportDefaultDisabledAndMetricsGate(t *testing.T) {
	t.Run("explicitly disabled config has no observe report or metrics surface", func(t *testing.T) {
		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationDisabledConfig, false)
		f.start()
		if f.config.TrainEnabled || f.config.Observe.Enabled {
			t.Fatalf("explicit disabled config loaded train=%v observe=%v, want false/false", f.config.TrainEnabled, f.config.Observe.Enabled)
		}
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{train.ModuleName, observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)
		observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
		observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
		observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
		for _, path := range []string{
			"/api/v1/observe/report",
			"/api/v1/observe/report?project=" + observeIntegrationAlpha,
			"/api/v1/observe/report?project=" + observeIntegrationAlpha + "&target=main",
			"/api/v1/observe/metrics",
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
		} {
			res := f.request(http.MethodGet, path, nil, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404; body %s", path, res.status, res.body)
			}
		}
		for _, record := range startTestLogRecords(t, f.dataDir) {
			msg, _ := record["msg"].(string)
			switch msg {
			case "observe.metrics_collect_failed", "observe.report_target_failed", "observe.train_read_failed":
				t.Errorf("explicitly disabled host logged observe activity: %v", record)
			}
		}
		observeIntegrationAssertNoObserveExport(t, f)
	})

	t.Run("enabled without metrics serves report but disables metrics collection", func(t *testing.T) {
		provider := newObserveIntegrationMeterProvider()
		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveEnabled, true)
		clk := testclock.New(startTestFixedTime)
		modules := func(c Config) []core.Module {
			return append(DefaultModules(c, clk), observeIntegrationMeterProviderModule(provider))
		}
		observeIntegrationStartWithModules(t, f, clk, modules)
		observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName)
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
		observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
		observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
		if got, err := core.Resolve[observability.MeterProvider](f.inst.registry); err != nil || got == nil {
			t.Fatalf("Resolve test MeterProvider = %v, %v; want the test provider", got, err)
		}
		if snapshot := provider.snapshot(); len(snapshot.scopes) != 0 || len(snapshot.gauges) != 0 ||
			len(snapshot.counters) != 0 || snapshot.registerCalls != 0 || snapshot.histogramCalls != 0 {
			t.Errorf("MeterProvider was used while observe.metrics=false: %+v", snapshot)
		}

		f.registerProject(observeIntegrationAlpha)
		repo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationAlpha)
		observeIntegrationSeedReportTarget(t, f.dataDir, repo, "main")
		reportRes := f.request(http.MethodGet, "/api/v1/observe/report?project="+observeIntegrationAlpha, nil, nil)
		view := observeIntegrationDecodeReportView(t, reportRes)
		if len(view.Targets) != 1 || view.Targets[0].Target != "main" || len(view.Errors) != 0 ||
			view.Total.VoidedByReason == nil {
			t.Errorf("report while metrics disabled = %+v, want one empty main target", view)
		}
		for _, path := range []string{
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha + "&target=main",
		} {
			res := f.request(http.MethodGet, path, nil, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 while metrics disabled; body %s", path, res.status, res.body)
			}
		}
		if snapshot := provider.snapshot(); len(snapshot.scopes) != 0 || len(snapshot.gauges) != 0 ||
			len(snapshot.counters) != 0 || snapshot.registerCalls != 0 || snapshot.histogramCalls != 0 {
			t.Errorf("MeterProvider was used after report while metrics disabled: %+v", snapshot)
		}
		for _, record := range startTestLogRecords(t, f.dataDir) {
			msg, _ := record["msg"].(string)
			if msg == "observe.metrics_collect_failed" {
				t.Errorf("metrics collection ran while metrics disabled: %v", record)
			}
		}
	})
}

func TestObserveIntegrationMetricsDisabledNoOTelOrCollection(t *testing.T) {
	provider := newObserveIntegrationMeterProvider()
	f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveEnabled, false)
	clk := testclock.New(startTestFixedTime)
	modules := func(c Config) []core.Module {
		return append(DefaultModules(c, clk), observeIntegrationMeterProviderModule(provider))
	}
	observeIntegrationStartWithModules(t, f, clk, modules)

	observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName)
	observeIntegrationAssertModulesAbsent(t, f.inst,
		append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
	observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
	observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
	if got, err := core.Resolve[observability.MeterProvider](f.inst.registry); err != nil || got == nil {
		t.Fatalf("Resolve test MeterProvider = %v, %v; want the test provider", got, err)
	}

	snapshot := provider.snapshot()
	if len(snapshot.scopes) != 0 || len(snapshot.gauges) != 0 || len(snapshot.counters) != 0 ||
		snapshot.registerCalls != 0 || snapshot.histogramCalls != 0 {
		t.Errorf("MeterProvider was used while observe.metrics=false: %+v", snapshot)
	}
	for _, path := range []string{
		"/api/v1/observe/metrics",
		"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
	} {
		res := f.request(http.MethodGet, path, nil, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404; body %s", path, res.status, res.body)
		}
	}
	res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
	observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)
	if after := provider.snapshot(); after.registerCalls != 0 || len(after.gauges) != 0 || len(after.counters) != 0 {
		t.Errorf("MeterProvider was used while metrics disabled after JSON route: %+v", after)
	}
}

func TestObserveIntegrationEnabledWithMetrics(t *testing.T) {
	t.Run("empty and real recorder reader pipeline", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveMetrics)
		f.start()
		observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName, metrics.ModuleName)
		observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
		observeIntegrationAssertModulesAbsent(t, f.inst, allObservabilityModuleNames...)
		if rec, err := core.Resolve[metrics.Recorder](f.inst.registry); err != nil || rec == nil {
			t.Fatalf("Resolve Recorder = %v, %v; want a recorder", rec, err)
		}
		if reader, err := core.Resolve[metrics.Reader](f.inst.registry); err != nil || reader == nil {
			t.Fatalf("Resolve Reader = %v, %v; want a reader", reader, err)
		}

		empty := f.request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
		if body := observeIntegrationAssertMetricsSuccess(t, empty); body != "" {
			t.Errorf("metrics with no registered projects body = %q, want empty", body)
		}

		f.registerProject(observeIntegrationAlpha)
		recorder, err := core.Resolve[metrics.Recorder](f.inst.registry)
		if err != nil {
			t.Fatalf("Resolve Recorder: %v", err)
		}
		recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
			"project": observeIntegrationAlpha,
			"target":  "main",
		}, 0.5)
		reader, err := core.Resolve[metrics.Reader](f.inst.registry)
		if err != nil {
			t.Fatalf("Resolve Reader: %v", err)
		}
		histograms := reader.Histograms()
		if len(histograms) != 1 || histograms[0].Name != "devflow_tick_duration_seconds" || histograms[0].Count != 1 {
			t.Fatalf("Reader histograms = %+v, want one devflow_tick_duration_seconds sample", histograms)
		}

		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		if !strings.Contains(body, "devflow_tick_duration_seconds") {
			t.Errorf("metrics body lacks recorded tick histogram:\n%s", body)
		}
		if !strings.Contains(body, `project="`+observeIntegrationAlpha+`"`) {
			t.Errorf("metrics body lacks project label %q:\n%s", observeIntegrationAlpha, body)
		}
		if !strings.Contains(body, "devflow_open_segments") {
			t.Errorf("metrics body lacks status gauge devflow_open_segments:\n%s", body)
		}
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "devflow_") && !strings.Contains(line, "#") && !strings.Contains(line, `project="`+observeIntegrationAlpha+`"`) {
				t.Errorf("metrics sample lacks project label: %s", line)
			}
		}

		for _, route := range []struct {
			path       string
			wantSchema string
		}{
			{"/api/v1/observe/trains?project=" + observeIntegrationAlpha, "devflow.observe.fleet/v1"},
			{"/api/v1/observe/trains/main?project=" + observeIntegrationAlpha, "devflow.observe.train/v1"},
			{"/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha, "devflow.observe.changes/v1"},
			{"/api/v1/observe/report?project=" + observeIntegrationAlpha, "devflow.observe.report/v1"},
		} {
			res := f.request(http.MethodGet, route.path, nil, nil)
			if route.wantSchema == "devflow.observe.report/v1" {
				view := observeIntegrationDecodeReportView(t, res)
				if len(view.Targets) != 1 || view.Targets[0].Target != "main" ||
					len(view.Errors) != 0 || view.Total.VoidedByReason == nil {
					t.Errorf("metrics-enabled report = %+v, want one empty main target", view)
				}
				continue
			}
			observeIntegrationAssertJSONSuccess(t, res, route.wantSchema)
		}

		// The ops endpoint does not claim /metrics; the listener falls back to
		// the dashboard root, which must never serve Prometheus observe metrics.
		rootMetrics := f.request(http.MethodGet, "/metrics", nil, nil)
		if rootMetrics.status != http.StatusNotFound &&
			rootMetrics.header.Get("Content-Type") == observeIntegrationObserveMetricsContentType {
			t.Errorf("non-API GET /metrics has Prometheus content type: status %d body %s", rootMetrics.status, rootMetrics.body)
		}
		if strings.Contains(string(rootMetrics.body), "devflow_") {
			t.Errorf("non-API GET /metrics exposes observe metrics: status %d body %s", rootMetrics.status, rootMetrics.body)
		}
	})

	t.Run("all failure maps to external unavailable", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveMetrics)
		f.start()
		f.registerProject(observeIntegrationAlpha)
		f.github.Fail(fakegithub.Fault{Kind: "server-error"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.ExternalUnavailable, http.StatusBadGateway)
	})
}

func TestObserveIntegrationRoutesAndProjectRequirements(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainWildcardObserveMetrics)
	f.start()
	f.registerProject(observeIntegrationAlpha)

	jsonRoutes := []string{
		"/api/v1/observe/trains",
		"/api/v1/observe/trains/main",
		"/api/v1/observe/trains/main/changes",
		"/api/v1/observe/report",
	}
	invalidQueries := []string{"", "?project=", "?project=bad", "?project=acme%2F", "?project=acme%2Fa%2Fb", "?project=%20%20"}
	for _, route := range jsonRoutes {
		for _, query := range invalidQueries {
			t.Run(route+query, func(t *testing.T) {
				res := f.request(http.MethodGet, route+query, nil, nil)
				observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
			})
		}
		t.Run(route+" unknown project", func(t *testing.T) {
			res := f.request(http.MethodGet, route+"?project=acme/missing", nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)
		})
	}
	for _, query := range []string{"?project=bad", "?project=acme%2F"} {
		res := f.request(http.MethodGet, "/api/v1/observe/metrics"+query, nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
	}
	res := f.request(http.MethodGet, "/api/v1/observe/metrics?project=acme/missing", nil, nil)
	observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)

	t.Run("accept version rejected", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha,
			map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=2"}, nil)
		body := observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "unsupported observe API version") {
			t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
		}
	})

	t.Run("etag conditional requests", func(t *testing.T) {
		path := "/api/v1/observe/trains/main?project=" + observeIntegrationAlpha
		first := f.request(http.MethodGet, path, nil, nil)
		observeIntegrationAssertJSONSuccess(t, first, "devflow.observe.train/v1")
		etag := first.header.Get("ETag")
		if etag == "" {
			t.Fatal("train view has no ETag")
		}
		cursor := first.header.Get("X-Devflow-Observe-Cursor")
		if cursor == "" {
			t.Fatal("train view has no cursor")
		}
		for _, ifNoneMatch := range []string{etag, strings.TrimPrefix(etag, "W/"), "*"} {
			res := f.request(http.MethodGet, path, map[string]string{"If-None-Match": ifNoneMatch}, nil)
			if res.status != http.StatusNotModified {
				t.Errorf("If-None-Match %q status = %d, want 304; body %s", ifNoneMatch, res.status, res.body)
			}
			if len(res.body) != 0 {
				t.Errorf("304 body = %q, want empty", res.body)
			}
			if got := res.header.Get(observeIntegrationObserveAPIHeader); got != observeIntegrationObserveAPISchema {
				t.Errorf("304 %s = %q, want %q", observeIntegrationObserveAPIHeader, got, observeIntegrationObserveAPISchema)
			}
			if got := res.header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("304 Cache-Control = %q, want no-store", got)
			}
			if got := res.header.Get("ETag"); got != etag {
				t.Errorf("304 ETag = %q, want %q", got, etag)
			}
			if got := res.header.Get("X-Devflow-Observe-Cursor"); got != cursor {
				t.Errorf("304 cursor = %q, want %q", got, cursor)
			}
		}
		miss := f.request(http.MethodGet, path, map[string]string{"If-None-Match": `"other"`}, nil)
		if miss.status != http.StatusOK {
			t.Errorf("mismatched If-None-Match status = %d, want 200", miss.status)
		}
	})

	t.Run("changes cursor and wait validation", func(t *testing.T) {
		base := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha
		for _, suffix := range []string{"&cursor=abc", "&cursor=-1", "&wait=-1", "&wait=31", "&wait=abc"} {
			res := f.request(http.MethodGet, base+suffix, nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		}
		res := f.request(http.MethodGet, base+"&wait=0", nil, nil)
		observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.changes/v1")
	})

	t.Run("report since and target validation", func(t *testing.T) {
		base := "/api/v1/observe/report?project=" + observeIntegrationAlpha
		for _, suffix := range []string{"&since=bad", "&since=2020-01-01T00:00:00Z"} {
			res := f.request(http.MethodGet, base+suffix, nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		}
		res := f.request(http.MethodGet, base+"&target=missing", nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.NotFound, http.StatusNotFound)
	})

	t.Run("target tilde decoding", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/v1/observe/trains/feature~missing?project="+observeIntegrationAlpha, nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.NotFound, http.StatusNotFound)
	})
}

func TestObserveIntegrationAppErrResponses(t *testing.T) {
	t.Run("real host errors use devflow apperr", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainWildcardObserveMetrics)
		f.start()
		f.registerProject(observeIntegrationAlpha)

		cases := []struct {
			name       string
			path       string
			headers    map[string]string
			wantCode   apperr.Code
			wantStatus int
		}{
			{
				name:       "missing project",
				path:       "/api/v1/observe/trains",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "invalid project",
				path:       "/api/v1/observe/report?project=bad",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "unsupported accept version",
				path:       "/api/v1/observe/trains?project=" + observeIntegrationAlpha,
				headers:    map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=2"},
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "unknown project",
				path:       "/api/v1/observe/trains?project=acme/missing",
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "unknown project on metrics",
				path:       "/api/v1/observe/metrics?project=acme/missing",
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "missing target",
				path:       "/api/v1/observe/trains/missing?project=" + observeIntegrationAlpha,
				wantCode:   apperr.NotFound,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "invalid cursor",
				path:       "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha + "&cursor=abc",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := f.request(http.MethodGet, tc.path, tc.headers, nil)
				observeIntegrationAssertProblem(t, res, tc.wantCode, tc.wantStatus)
			})
		}
	})

	t.Run("legacy downstream codes map to devflow apperr", func(t *testing.T) {
		manager := &observeIntegrationFakeManager{
			resolve: func(_ context.Context, project string) (*train.Service, error) {
				switch project {
				case "acme/dep":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusBadGateway,
						problemType: observeIntegrationTestProblemPrefix + "dependency-unavailable",
						detail:      "train dependency down Authorization: Bearer secret-token",
					}
				case "acme/invalid":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusBadRequest,
						problemType: observeIntegrationTestProblemPrefix + "invalid-request",
						detail:      "bad request",
					}
				case "acme/notfound":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusNotFound,
						problemType: observeIntegrationTestProblemPrefix + "not-found",
						detail:      "project missing",
					}
				default:
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusInternalServerError,
						problemType: observeIntegrationTestProblemPrefix + "internal",
						detail:      "unexpected",
					}
				}
			},
		}
		original := defaultModuleConstructors
		ctors := original
		ctors.train = func(train.ModuleOptions) core.Module {
			return core.Module{
				Name: train.ModuleName,
				Provides: []core.Provision{
					{Token: (*train.ManagerService)(nil)},
				},
				New: func(context.Context, *core.Registry) (any, error) {
					return manager, nil
				},
			}
		}
		defaultModuleConstructors = ctors
		t.Cleanup(func() { defaultModuleConstructors = original })

		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
		f.start()

		cases := []struct {
			name       string
			path       string
			wantCode   apperr.Code
			wantStatus int
			forbid     []string
		}{
			{
				name:       "dependency unavailable",
				path:       "/api/v1/observe/trains?project=acme/dep",
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbid:     []string{"secret-token", "Bearer secret-token", observeIntegrationTestProblemPrefix, "dependency-unavailable"},
			},
			{
				name:       "dependency unavailable on metrics",
				path:       "/api/v1/observe/metrics?project=acme/dep",
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbid:     []string{"secret-token", observeIntegrationTestProblemPrefix, "dependency-unavailable"},
			},
			{
				name:       "invalid request",
				path:       "/api/v1/observe/trains?project=acme/invalid",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
				forbid:     []string{observeIntegrationTestProblemPrefix, "invalid-request"},
			},
			{
				name:       "not found resolves to unknown project",
				path:       "/api/v1/observe/trains?project=acme/notfound",
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
				forbid:     []string{observeIntegrationTestProblemPrefix, "not-found"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := f.request(http.MethodGet, tc.path, nil, nil)
				observeIntegrationAssertProblem(t, res, tc.wantCode, tc.wantStatus)
				raw := string(res.body)
				for _, forbidden := range tc.forbid {
					if strings.Contains(raw, forbidden) {
						t.Errorf("problem body leaks %q: %s", forbidden, raw)
					}
				}
			})
		}
	})
}

func TestObserveIntegrationObserveRequiresTrainManagerService(t *testing.T) {
	t.Run("missing train manager provider fails start", func(t *testing.T) {
		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
		c, err := LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		c.Address = "127.0.0.1:0"
		c.WriteTimeout = 5 * time.Second
		c.Drain = 2 * time.Second
		modules := func(loaded Config) []core.Module {
			list := DefaultModules(loaded, testclock.New(startTestFixedTime))
			return slices.DeleteFunc(list, func(module core.Module) bool {
				return module.Name == train.ModuleName
			})
		}
		opts := startTestOptions(f.dataDir, c, modules)
		opts.Stderr = &f.diag
		inst, startErr := startTestTry(t, context.Background(), opts)
		if startErr == nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = inst.Stop(stopCtx)
			t.Fatal("Start succeeded without a train.ManagerService provider, want missing-provider failure")
		}
		startErrValue := startTestExpectStartError(t, startErr, StartModule)
		detail := strings.ToLower(startErrValue.Detail)
		if !strings.Contains(detail, "missing") && !strings.Contains(detail, "provider") {
			t.Errorf("StartError.Detail = %q, want missing provider detail", startErrValue.Detail)
		}
	})

	t.Run("config matrix for observe, metrics and train dependencies", func(t *testing.T) {
		invalid := []struct {
			name  string
			body  string
			wants []string
		}{
			{
				name:  "metrics true with explicit observe disabled",
				body:  "observe:\n  enabled: false\n  metrics: true\n",
				wants: []string{"observe.metrics", "requires observe.enabled=true"},
			},
			{
				name:  "train disabled with default observe enabled",
				body:  "train:\n  enabled: false\n",
				wants: []string{"observe.enabled", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
			},
			{
				name:  "train disabled with explicit observe enabled",
				body:  "train:\n  enabled: false\nobserve:\n  enabled: true\n",
				wants: []string{"observe.enabled", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
			},
		}
		for _, tc := range invalid {
			_, path, err := observabilityTestLoad(t, tc.body)
			observabilityTestAssertError(t, err, path, tc.wants...)
		}
		cfg, path, err := observabilityTestLoad(t, "observe:\n  metrics: true\n")
		if err != nil {
			t.Fatalf("LoadConfig metrics true with default observe enabled: %v", err)
		}
		if !cfg.TrainEnabled || !cfg.Observe.Enabled || !cfg.Observe.Metrics {
			t.Errorf("metrics true with default observe loaded train=%v observe=%v metrics=%v, want all true; %s",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics, path)
		}
	})
}

// TestObserveIntegrationChangesLongPollAndCursors checks the full changes
// contract through a real host and train service: latest empty pages, cursor
// increments, page-size truncation, incompatible schema handling, tilde target
// paths, long-poll timeout and wake-up, headers and sanitized logs.
func TestObserveIntegrationChangesLongPollAndCursors(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationObserveChangesPageTwo)
	alphaRepo := f.repo(observeIntegrationAlpha)
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" {
		t.Fatal("alpha repository has no main head")
	}
	f.start()
	f.registerProject(observeIntegrationAlpha)

	mainIDs := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "main", alphaHead,
		[]observeIntegrationEventSeed{
			{
				Type: "segment_accepted",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 101, "kind": "segment",
					"branch": "train/main/feature", "head": "head-1",
					"tag": "alpha-tag-1", "requested_by": "tester-alpha",
				},
			},
			{
				Type:    "segment_passed",
				Payload: map[string]any{"schema_version": 1, "segment_id": 101},
			},
			{
				Type: "segment_landed",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 101, "branch": "train/main/feature",
					"head": "head-3", "tag": "alpha-tag-3",
					"landed_at": startTestFixedTime, "duration_seconds": 42,
				},
			},
		})
	if len(mainIDs) != 3 {
		t.Fatalf("seeded main events = %d, want 3", len(mainIDs))
	}
	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
	base := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha

	latestRes := f.request(http.MethodGet, base, accept, nil)
	latest := observeIntegrationDecodeChangePage(t, latestRes)
	if latest.Cursor != observe.Cursor(mainIDs[2]) || latest.NextCursor != observe.Cursor(mainIDs[2]) ||
		latest.HasMore || len(latest.Events) != 0 || latest.EventSchema != nil || latest.UnsupportedEventID != nil {
		t.Errorf("latest page = %+v, want empty page at cursor %d", latest, mainIDs[2])
	}
	if got := latestRes.header.Get("X-Devflow-Observe-Cursor"); got != strconv.FormatInt(mainIDs[2], 10) {
		t.Errorf("latest cursor header = %q, want %d", got, mainIDs[2])
	}

	firstRes := f.request(http.MethodGet, base+"&cursor=0&wait=0", accept, nil)
	first := observeIntegrationDecodeChangePage(t, firstRes)
	if first.Cursor != 0 || first.NextCursor != observe.Cursor(mainIDs[1]) || !first.HasMore ||
		len(first.Events) != 2 || first.EventSchema != nil || first.UnsupportedEventID != nil {
		t.Fatalf("first page = %+v, want truncated page at cursor %d", first, mainIDs[1])
	}
	if got := firstRes.header.Get("X-Devflow-Observe-Cursor"); got != strconv.FormatInt(mainIDs[1], 10) {
		t.Errorf("first page cursor header = %q, want %d", got, mainIDs[1])
	}
	event0 := first.Events[0]
	if event0.Cursor != observe.Cursor(mainIDs[0]) || event0.Type != "segment_accepted" ||
		event0.Schema != "devflow.observe.event/v1" || event0.Target != "main" || !event0.Known ||
		event0.SegmentID == nil || *event0.SegmentID != 101 {
		t.Errorf("first event = %+v, want segment_accepted cursor %d", event0, mainIDs[0])
	}
	for _, excluded := range []string{"id", "type", "at", "segment_id", "target"} {
		if _, present := event0.Payload[excluded]; present {
			t.Errorf("first event payload contains excluded %q: %v", excluded, event0.Payload)
		}
	}
	if event0.Payload["schema_version"] != float64(1) ||
		event0.Payload["branch"] != "train/main/feature" ||
		event0.Payload["tag"] != "alpha-tag-1" ||
		event0.Payload["requested_by"] != "tester-alpha" {
		t.Errorf("first event payload = %#v, want schema_version 1 and projected fields", event0.Payload)
	}
	if first.Events[1].Cursor != observe.Cursor(mainIDs[1]) || first.Events[1].Type != "segment_passed" {
		t.Errorf("second event = %+v, want segment_passed cursor %d", first.Events[1], mainIDs[1])
	}

	secondRes := f.request(http.MethodGet, base+"&cursor="+strconv.FormatInt(mainIDs[1], 10), accept, nil)
	second := observeIntegrationDecodeChangePage(t, secondRes)
	if second.Cursor != observe.Cursor(mainIDs[1]) || second.NextCursor != observe.Cursor(mainIDs[2]) ||
		second.HasMore || len(second.Events) != 1 || second.Events[0].Type != "segment_landed" ||
		second.Events[0].Cursor != observe.Cursor(mainIDs[2]) {
		t.Errorf("second page = %+v, want landing cursor %d", second, mainIDs[2])
	}

	featureIDs := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "feature/x", "",
		[]observeIntegrationEventSeed{
			{
				Type: "segment_accepted",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 201, "kind": "segment",
					"branch": "train/feature/x/feature", "head": "feature-head-1",
					"tag": "feature-tag", "requested_by": "feature-requester",
				},
			},
			{
				Type:    "run_finished",
				Payload: map[string]any{"schema_version": 2, "segment_id": 201, "verdict": "passed"},
			},
			{
				Type: "segment_landed",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 201, "branch": "train/feature/x/feature",
					"landed_at": startTestFixedTime, "duration_seconds": 1,
				},
			},
		})
	if len(featureIDs) != 3 {
		t.Fatalf("seeded feature/x events = %d, want 3", len(featureIDs))
	}
	featureBase := "/api/v1/observe/trains/feature~x/changes?project=" + observeIntegrationAlpha
	incompatibleRes := f.request(http.MethodGet, featureBase+"&cursor=0", accept, nil)
	incompatible := observeIntegrationDecodeChangePage(t, incompatibleRes)
	if incompatible.Cursor != 0 || incompatible.NextCursor != observe.Cursor(featureIDs[0]) ||
		!incompatible.HasMore || len(incompatible.Events) != 1 ||
		incompatible.Events[0].Type != "segment_accepted" || incompatible.Events[0].Target != "feature/x" ||
		incompatible.Events[0].Payload["branch"] != "train/feature/x/feature" ||
		incompatible.UnsupportedEventID == nil || *incompatible.UnsupportedEventID != featureIDs[1] ||
		incompatible.EventSchema == nil || *incompatible.EventSchema != "devflow.observe.event/v2" {
		t.Errorf("feature/x incompatible page = %+v, want one event then unsupported id %d v2", incompatible, featureIDs[1])
	}
	if got := incompatibleRes.header.Get("X-Devflow-Observe-Cursor"); got != strconv.FormatInt(featureIDs[0], 10) {
		t.Errorf("incompatible cursor header = %q, want %d", got, featureIDs[0])
	}
	foundIncompatibleLog := false
	for _, record := range startTestLogRecords(t, f.dataDir) {
		msg, _ := record["msg"].(string)
		if msg != "observe.schema_incompatible" {
			continue
		}
		if record["target"] == "feature/x" && record["event_type"] == "run_finished" &&
			record["event_schema"] == "devflow.observe.event/v2" {
			foundIncompatibleLog = true
		}
	}
	if !foundIncompatibleLog {
		t.Errorf("log lacks observe.schema_incompatible for feature/x run_finished v2: %s", f.logText())
	}

	baseline := observeIntegrationClockWaiters(f.clk, 2*time.Second)
	timeoutCh := make(chan observeIntegrationAsyncResult, 1)
	go func() {
		timeoutCh <- f.asyncGet(context.Background(),
			featureBase+"&cursor="+strconv.FormatInt(featureIDs[2], 10)+"&wait=2", accept)
	}()
	observeIntegrationWaitForClockWaiter(t, f.clk, baseline)
	f.clk.Advance(2 * time.Second)
	timeoutResult := <-timeoutCh
	if timeoutResult.err != nil {
		t.Fatalf("long-poll timeout GET: %v", timeoutResult.err)
	}
	timeoutPage := observeIntegrationDecodeChangePage(t, timeoutResult.res)
	if timeoutPage.Cursor != observe.Cursor(featureIDs[2]) || timeoutPage.NextCursor != observe.Cursor(featureIDs[2]) ||
		timeoutPage.HasMore || len(timeoutPage.Events) != 0 {
		t.Errorf("long-poll timeout page = %+v, want empty page at cursor %d", timeoutPage, featureIDs[2])
	}

	baseline = observeIntegrationClockWaiters(f.clk, 5*time.Second)
	wakeCh := make(chan observeIntegrationAsyncResult, 1)
	go func() {
		wakeCh <- f.asyncGet(context.Background(),
			base+"&cursor="+strconv.FormatInt(mainIDs[2], 10)+"&wait=5", accept)
	}()
	observeIntegrationWaitForClockWaiter(t, f.clk, baseline)
	pauseRes := f.request(http.MethodPost,
		observeIntegrationProjectPath("/api/v1/trains/targets/main/pause", observeIntegrationAlpha), nil,
		map[string]any{"reason": "hold changes", "requested_by": "tester-alpha"})
	if pauseRes.status != http.StatusOK {
		t.Fatalf("pause alpha main: status %d, body %s", pauseRes.status, pauseRes.body)
	}
	wakeResult := <-wakeCh
	if wakeResult.err != nil {
		t.Fatalf("long-poll wake-up GET: %v", wakeResult.err)
	}
	wakePage := observeIntegrationDecodeChangePage(t, wakeResult.res)
	if wakePage.Cursor != observe.Cursor(mainIDs[2]) || wakePage.HasMore || len(wakePage.Events) != 1 ||
		wakePage.Events[0].Type != "target_paused" || wakePage.Events[0].Target != "main" ||
		!wakePage.Events[0].Known || wakePage.Events[0].Payload["reason"] != "hold changes" ||
		wakePage.Events[0].Payload["requested_by"] != "tester-alpha" ||
		wakePage.NextCursor <= observe.Cursor(mainIDs[2]) {
		t.Errorf("long-poll wake-up page = %+v, want target_paused after cursor %d", wakePage, mainIDs[2])
	}
}

// TestObserveIntegrationWaitForClockWaiterIgnoresUnrelatedWaiter covers the
// race where a background clock waiter registers after baseline before the
// long-poll timer; only the long-poll's own duration and deadline may advance.
func TestObserveIntegrationWaitForClockWaiterIgnoresUnrelatedWaiter(t *testing.T) {
	t.Run("predicate ignores unrelated waiters", func(t *testing.T) {
		clk := testclock.New(startTestFixedTime)
		baseline := observeIntegrationClockWaiters(clk, 2*time.Second)
		clk.After(20 * time.Second)
		if baseline.ready(clk) {
			t.Fatal("unrelated 20s waiter satisfied the 2s long-poll baseline")
		}
		clk.After(2 * time.Second)
		if !baseline.ready(clk) {
			t.Fatal("long-poll 2s waiter did not satisfy the baseline")
		}
	})

	t.Run("long poll advances only after its own timer", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		f.start()
		alphaRepo := f.registerProject(observeIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		ids := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "main", alphaHead,
			[]observeIntegrationEventSeed{
				{
					Type: "segment_accepted",
					Payload: map[string]any{
						"schema_version": 1, "segment_id": 101, "kind": "segment",
						"branch": "train/main/feature", "head": "head-1",
						"tag": "alpha-tag-1", "requested_by": "tester-alpha",
					},
				},
			})
		if len(ids) != 1 {
			t.Fatalf("seeded events = %d, want 1", len(ids))
		}
		accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
		base := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha
		observeIntegrationDecodeChangePage(t, f.request(http.MethodGet, base+"&cursor=0&wait=0", accept, nil))

		baseline := observeIntegrationClockWaiters(f.clk, 2*time.Second)
		f.clk.After(20 * time.Second)
		longPollCh := make(chan observeIntegrationAsyncResult, 1)
		go func() {
			longPollCh <- f.asyncGet(context.Background(),
				base+"&cursor="+strconv.FormatInt(ids[0], 10)+"&wait=2", accept)
		}()
		observeIntegrationWaitForClockWaiter(t, f.clk, baseline)
		f.clk.Advance(2 * time.Second)
		result := <-longPollCh
		if result.err != nil {
			t.Fatalf("long-poll GET: %v", result.err)
		}
		page := observeIntegrationDecodeChangePage(t, result.res)
		if len(page.Events) != 0 || page.HasMore ||
			page.Cursor != observe.Cursor(ids[0]) || page.NextCursor != observe.Cursor(ids[0]) {
			t.Errorf("long-poll page = %+v, want empty page at cursor %d", page, ids[0])
		}
	})
}

// TestObserveIntegrationObserveCountersAndMiddleware checks Prometheus counter
// families, operation/events-wait histograms, OTel counter observations and
// observe middleware attribution through a real host with metrics enabled.
func TestObserveIntegrationObserveCountersAndMiddleware(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := meterProvider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown meter provider: %v", err)
		}
	})
	f := newObserveIntegrationFixture(t, observeIntegrationObserveChangesPageTwo)
	clk := testclock.New(startTestFixedTime)
	modules := func(c Config) []core.Module {
		return append(DefaultModules(c, clk), observeIntegrationMeterProviderModule(meterProvider))
	}
	observeIntegrationStartWithModules(t, f, clk, modules)
	alphaRepo := f.registerProject(observeIntegrationAlpha)
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" {
		t.Fatal("alpha repository has no main head")
	}

	ids := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "main", alphaHead,
		[]observeIntegrationEventSeed{
			{
				Type: "segment_accepted",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 101, "kind": "segment",
					"branch": "train/main/feature", "head": "head-1",
					"tag": "alpha-tag-1", "requested_by": "tester-alpha",
				},
			},
			{
				Type:    "segment_passed",
				Payload: map[string]any{"schema_version": 1, "segment_id": 101},
			},
			{
				Type:    "run_finished",
				Payload: map[string]any{"schema_version": 2, "segment_id": 101, "verdict": "passed"},
			},
		})
	if len(ids) != 3 {
		t.Fatalf("seeded events = %d, want 3", len(ids))
	}
	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}

	trainRes := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+observeIntegrationAlpha, accept, nil)
	observeIntegrationDecodeTrainView(t, trainRes)

	base := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha
	pageOneRes := f.request(http.MethodGet, base+"&cursor=0&wait=0", accept, nil)
	pageOne := observeIntegrationDecodeChangePage(t, pageOneRes)
	if len(pageOne.Events) != 2 || !pageOne.HasMore || pageOne.NextCursor != observe.Cursor(ids[1]) {
		t.Fatalf("page one = %+v, want two events with has_more true", pageOne)
	}
	pageTwoRes := f.request(http.MethodGet, base+"&cursor="+strconv.FormatInt(ids[1], 10)+"&wait=0", accept, nil)
	pageTwo := observeIntegrationDecodeChangePage(t, pageTwoRes)
	if len(pageTwo.Events) != 0 || !pageTwo.HasMore ||
		pageTwo.UnsupportedEventID == nil || *pageTwo.UnsupportedEventID != ids[2] ||
		pageTwo.EventSchema == nil || *pageTwo.EventSchema != "devflow.observe.event/v2" ||
		pageTwo.NextCursor != observe.Cursor(ids[1]) {
		t.Fatalf("page two = %+v, want incompatible event %d schema v2", pageTwo, ids[2])
	}

	baseline := observeIntegrationClockWaiters(f.clk, 2*time.Second)
	longPollCh := make(chan observeIntegrationAsyncResult, 1)
	go func() {
		longPollCh <- f.asyncGet(context.Background(),
			base+"&cursor="+strconv.FormatInt(ids[2], 10)+"&wait=2", accept)
	}()
	observeIntegrationWaitForClockWaiter(t, f.clk, baseline)
	f.clk.Advance(2 * time.Second)
	longPoll := <-longPollCh
	if longPoll.err != nil {
		t.Fatalf("long-poll GET: %v", longPoll.err)
	}
	longPollPage := observeIntegrationDecodeChangePage(t, longPoll.res)
	if len(longPollPage.Events) != 0 || longPollPage.HasMore ||
		longPollPage.Cursor != observe.Cursor(ids[2]) || longPollPage.NextCursor != observe.Cursor(ids[2]) {
		t.Fatalf("long-poll page = %+v, want empty page at cursor %d", longPollPage, ids[2])
	}

	sessionKey := f.registerSession("observe-metrics-alpha", observeIntegrationAlpha)
	alphaRepoKey := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationAlpha)
	segmentID := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: alphaRepoKey, Target: "main", Branch: "train/main/metrics-segment", Kind: "segment",
		Base: alphaHead, Head: strings.Repeat("6", 40), Tag: "alpha-metrics-segment",
		RequestedBy: "tester-alpha", State: "landed",
		AcceptedAt: startTestFixedTime.Add(-2 * time.Minute), Ended: startTestFixedTime.Add(-time.Minute),
	})
	trainSegmentRes := f.request(http.MethodGet, "/api/v1/trains/segments/"+strconv.FormatInt(segmentID, 10),
		map[string]string{"Devflow-Session": sessionKey}, nil)
	observeIntegrationExpectSuccess(t, trainSegmentRes)

	chains := observeIntegrationEndpointChains(t, f.dataDir)
	if !observeIntegrationChainHasObserveMiddleware(chains["api"]) {
		t.Errorf("api endpoint chain = %q, want observe middleware", chains["api"])
	}

	scopes, otelCounters := observeIntegrationCollectOTelCounters(t, reader)
	if len(scopes) == 0 {
		t.Fatal("OTel collection has no scopes")
	}
	for _, scope := range scopes {
		if scope != metrics.MeterScopeName {
			t.Errorf("OTel scope = %q, want %q", scope, metrics.MeterScopeName)
		}
	}
	for _, want := range []struct {
		name  string
		attrs map[string]string
		value int64
	}{
		{
			name: "devflow_observe_requests_total",
			attrs: map[string]string{
				"project": observeIntegrationAlpha, "operation": "observe.changes", "status": "200",
			},
			value: 3,
		},
		{
			name: "devflow_observe_requests_total",
			attrs: map[string]string{
				"project": observeIntegrationAlpha, "operation": "observe.train", "status": "200",
			},
			value: 1,
		},
		{
			name: "devflow_observe_events_delivered_total",
			attrs: map[string]string{
				"project": observeIntegrationAlpha, "type": "segment_accepted",
			},
			value: 1,
		},
		{
			name: "devflow_observe_events_delivered_total",
			attrs: map[string]string{
				"project": observeIntegrationAlpha, "type": "segment_passed",
			},
			value: 1,
		},
		{
			name: "devflow_observe_schema_incompatible_total",
			attrs: map[string]string{
				"project": observeIntegrationAlpha, "target": "main", "event_type": "run_finished",
			},
			value: 1,
		},
	} {
		value, found := observeIntegrationFindOTelCounter(otelCounters, want.name, want.attrs)
		if !found {
			t.Errorf("OTel counters lack %s %v", want.name, want.attrs)
			continue
		}
		if value != want.value {
			t.Errorf("OTel counter %s %v = %d, want %d", want.name, want.attrs, value, want.value)
		}
	}

	metricsRes := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
	body := observeIntegrationAssertMetricsSuccess(t, metricsRes)
	for _, want := range []string{
		"# TYPE devflow_observe_requests_total counter",
		`devflow_observe_requests_total{operation="observe.changes",project="acme/alpha",status="200"} 3`,
		`devflow_observe_requests_total{operation="observe.train",project="acme/alpha",status="200"} 1`,
		"# TYPE devflow_observe_events_delivered_total counter",
		`devflow_observe_events_delivered_total{project="acme/alpha",type="segment_accepted"} 1`,
		`devflow_observe_events_delivered_total{project="acme/alpha",type="segment_passed"} 1`,
		"# TYPE devflow_observe_schema_incompatible_total counter",
		`devflow_observe_schema_incompatible_total{event_type="run_finished",project="acme/alpha",target="main"} 1`,
		"# TYPE devflow_operation_duration_seconds histogram",
		`devflow_operation_duration_seconds_count{operation="observe.changes",project="acme/alpha",status="200"} 3`,
		`devflow_operation_duration_seconds_count{operation="observe.train",project="acme/alpha",status="200"} 1`,
		`devflow_operation_duration_seconds_count{operation="train.segment",project="acme/alpha",status="200"} 1`,
		"# TYPE devflow_events_wait_seconds histogram",
		`devflow_events_wait_seconds_count{operation="observe.changes",project="acme/alpha"} 3`,
		`devflow_events_wait_seconds_sum{operation="observe.changes",project="acme/alpha"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics body missing %q:\n%s", want, body)
		}
	}
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "devflow_") || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, `project="`+observeIntegrationAlpha+`"`) {
			t.Errorf("metrics sample lacks project label: %s", line)
		}
		if strings.HasPrefix(line, "devflow_observe_requests_total{") &&
			strings.Contains(line, `operation="train.segment"`) {
			t.Errorf("train segment request counted as observe request: %s", line)
		}
		if (strings.HasPrefix(line, "devflow_events_wait_seconds_count{") ||
			strings.HasPrefix(line, "devflow_events_wait_seconds_sum{")) &&
			!strings.Contains(line, `operation="observe.changes"`) {
			t.Errorf("events wait sample is not observe.changes: %s", line)
		}
	}
	foundLog := false
	for _, record := range startTestLogRecords(t, f.dataDir) {
		msg, _ := record["msg"].(string)
		if msg == "observe.schema_incompatible" && record["target"] == "main" &&
			record["event_type"] == "run_finished" {
			foundLog = true
		}
	}
	if !foundLog {
		t.Errorf("log lacks observe.schema_incompatible for main run_finished: %s", f.logText())
	}
}

// TestObserveIntegrationChangesCancelAndIsolation checks canceled long polls,
// two-project isolation with identical target and branch names, and
// project-filtered counters.
func TestObserveIntegrationChangesCancelAndIsolation(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainWildcardObserveMetrics)
	alphaRepo := f.repo(observeIntegrationAlpha)
	betaRepo := f.repo(observeIntegrationBeta)
	alphaHead := alphaRepo.RemoteHeads()["main"]
	betaHead := betaRepo.RemoteHeads()["main"]
	if alphaHead == "" || betaHead == "" {
		t.Fatalf("project heads = alpha %q beta %q, want non-empty", alphaHead, betaHead)
	}
	f.start()
	f.registerProject(observeIntegrationAlpha)
	f.registerProject(observeIntegrationBeta)

	alphaIDs := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "main", alphaHead,
		[]observeIntegrationEventSeed{
			{
				Type: "segment_accepted",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 111, "kind": "segment",
					"branch": "train/main/feature", "head": "alpha-head-1",
					"tag": "alpha-tag-1", "requested_by": "tester-alpha",
				},
			},
			{
				Type:    "segment_passed",
				Payload: map[string]any{"schema_version": 1, "segment_id": 111},
			},
		})
	betaIDs := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationBeta, "main", betaHead,
		[]observeIntegrationEventSeed{
			{
				Type: "segment_accepted",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 222, "kind": "segment",
					"branch": "train/main/feature", "head": "beta-head-1",
					"tag": "beta-tag-1", "requested_by": "tester-beta",
				},
			},
			{
				Type:    "segment_passed",
				Payload: map[string]any{"schema_version": 1, "segment_id": 222},
			},
		})
	if len(alphaIDs) != 2 || len(betaIDs) != 2 {
		t.Fatalf("seeded event counts = alpha %d beta %d, want 2 each", len(alphaIDs), len(betaIDs))
	}
	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
	alphaBase := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha
	betaBase := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationBeta

	alphaLatestRes := f.request(http.MethodGet, alphaBase, accept, nil)
	alphaLatest := observeIntegrationDecodeChangePage(t, alphaLatestRes)
	if alphaLatest.Cursor != observe.Cursor(alphaIDs[1]) || alphaLatest.NextCursor != observe.Cursor(alphaIDs[1]) ||
		len(alphaLatest.Events) != 0 {
		t.Errorf("alpha latest page = %+v, want empty cursor %d", alphaLatest, alphaIDs[1])
	}
	alphaRes := f.request(http.MethodGet, alphaBase+"&cursor=0", accept, nil)
	alphaPage := observeIntegrationDecodeChangePage(t, alphaRes)
	if alphaPage.NextCursor != observe.Cursor(alphaIDs[1]) || len(alphaPage.Events) != 2 ||
		alphaPage.Events[0].Cursor != observe.Cursor(alphaIDs[0]) ||
		alphaPage.Events[1].Cursor != observe.Cursor(alphaIDs[1]) {
		t.Fatalf("alpha page = %+v, want alpha cursors %v", alphaPage, alphaIDs)
	}
	if strings.Contains(string(alphaRes.body), "beta-tag-1") || strings.Contains(string(alphaRes.body), "tester-beta") {
		t.Errorf("alpha changes leak beta events: %s", alphaRes.body)
	}
	betaRes := f.request(http.MethodGet, betaBase+"&cursor=0", accept, nil)
	betaPage := observeIntegrationDecodeChangePage(t, betaRes)
	if betaPage.NextCursor != observe.Cursor(betaIDs[1]) || len(betaPage.Events) != 2 ||
		betaPage.Events[0].Cursor != observe.Cursor(betaIDs[0]) ||
		betaPage.Events[1].Cursor != observe.Cursor(betaIDs[1]) {
		t.Fatalf("beta page = %+v, want beta cursors %v", betaPage, betaIDs)
	}
	if strings.Contains(string(betaRes.body), "alpha-tag-1") || strings.Contains(string(betaRes.body), "tester-alpha") {
		t.Errorf("beta changes leak alpha events: %s", betaRes.body)
	}

	baseline := observeIntegrationClockWaiters(f.clk, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelCh := make(chan observeIntegrationAsyncResult, 1)
	go func() {
		cancelCh <- f.asyncGet(ctx,
			alphaBase+"&cursor="+strconv.FormatInt(alphaIDs[1], 10)+"&wait=5", accept)
	}()
	observeIntegrationWaitForClockWaiter(t, f.clk, baseline)
	cancel()
	canceledResult := <-cancelCh
	if canceledResult.err == nil {
		t.Errorf("canceled long poll returned status %d, want client context cancellation", canceledResult.res.status)
	} else if !errors.Is(canceledResult.err, context.Canceled) {
		t.Errorf("canceled long poll error = %v, want context.Canceled", canceledResult.err)
	}

	alphaMetricsPath := "/api/v1/observe/metrics?project=" + observeIntegrationAlpha
	alphaBody := observeIntegrationWaitMetricsBody(t, f,
		alphaMetricsPath,
		`devflow_observe_requests_total{operation="observe.changes",project="acme/alpha",status="200"} 3`)
	if strings.Contains(alphaBody, observeIntegrationBeta) {
		t.Errorf("alpha metrics body leaks beta project:\n%s", alphaBody)
	}
	betaResMetrics := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationBeta, nil, nil)
	betaBody := observeIntegrationAssertMetricsSuccess(t, betaResMetrics)
	for _, want := range []string{
		`devflow_observe_requests_total{operation="observe.changes",project="acme/beta",status="200"} 1`,
		`devflow_observe_events_delivered_total{project="acme/beta",type="segment_accepted"} 1`,
		`devflow_observe_events_delivered_total{project="acme/beta",type="segment_passed"} 1`,
	} {
		if !strings.Contains(betaBody, want) {
			t.Errorf("beta metrics body missing %q:\n%s", want, betaBody)
		}
	}
	if strings.Contains(betaBody, observeIntegrationAlpha) {
		t.Errorf("beta metrics body leaks alpha project:\n%s", betaBody)
	}
	for _, record := range startTestLogRecords(t, f.dataDir) {
		msg, _ := record["msg"].(string)
		if msg == "observe.train_read_failed" && record["operation"] == "observe.changes" {
			t.Errorf("canceled changes request logged read failure: %v", record)
		}
	}
}

// TestObserveIntegrationDefaultDisabledAndMetricsOffGating checks the
// explicitly disabled baseline and the default loaded observe.enabled=true,
// metrics=false gate for changes behavior, middleware, counters, histograms
// and OTel.
func TestObserveIntegrationDefaultDisabledAndMetricsOffGating(t *testing.T) {
	t.Run("explicitly disabled baseline has no observe surface or middleware", func(t *testing.T) {
		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationDisabledConfig, false)
		f.start()
		if f.config.TrainEnabled || f.config.Observe.Enabled {
			t.Fatalf("explicit disabled config loaded train=%v observe=%v, want false/false", f.config.TrainEnabled, f.config.Observe.Enabled)
		}
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{train.ModuleName, observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)
		observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
		observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
		observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
		observeIntegrationAssertMissingProvider[observability.TracerProvider](t, f.inst, "TracerProvider")

		for _, path := range []string{
			"/api/v1/observe/trains?project=" + observeIntegrationAlpha,
			"/api/v1/observe/trains/main?project=" + observeIntegrationAlpha,
			"/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha,
			"/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha + "&cursor=0&wait=1",
			"/api/v1/observe/trains/feature~x/changes?project=" + observeIntegrationAlpha + "&cursor=0",
			"/api/v1/observe/report?project=" + observeIntegrationAlpha,
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
		} {
			res := f.request(http.MethodGet, path, nil, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404; body %s", path, res.status, res.body)
			}
		}
		startTestAssertHealthy(t, f.client, f.inst)
		chains := observeIntegrationEndpointChains(t, f.dataDir)
		apiChain := strings.ToLower(chains["api"])
		if apiChain == "" {
			t.Fatal("api endpoint chain was not logged")
		}
		if observeIntegrationChainHasObserveMiddleware(chains["api"]) {
			t.Errorf("default api endpoint chain %q includes observe middleware", chains["api"])
		}
		for _, forbidden := range []string{"observability.", "otel"} {
			if strings.Contains(apiChain, forbidden) {
				t.Errorf("default api endpoint chain %q includes %q", chains["api"], forbidden)
			}
		}
		router, err := core.Resolve[speedhttp.Router](f.inst.registry)
		if err != nil {
			t.Fatalf("Resolve Router: %v", err)
		}
		wantEndpoints := []string{endpointAPIName, endpointDashboardName, endpointOpsName, endpointOtelName}
		if got := router.Endpoints(); !slices.Equal(got, wantEndpoints) {
			t.Errorf("endpoints = %v, want %v", got, wantEndpoints)
		}
		for _, module := range DefaultModules(Config{}, testclock.New(startTestFixedTime)) {
			if module.Name == observe.ModuleName || module.Name == metrics.ModuleName ||
				slices.Contains(allObservabilityModuleNames, module.Name) {
				t.Errorf("default modules include %s", module.Name)
			}
		}
		observeIntegrationAssertNoObserveExport(t, f)
	})

	t.Run("default observe with metrics off serves changes without middleware or collection", func(t *testing.T) {
		provider := newObserveIntegrationMeterProvider()
		f := newObserveIntegrationFixtureWithSandbox(t, "", true)
		clk := testclock.New(startTestFixedTime)
		modules := func(c Config) []core.Module {
			return append(DefaultModules(c, clk), observeIntegrationMeterProviderModule(provider))
		}
		observeIntegrationStartWithModules(t, f, clk, modules)
		if !f.config.TrainEnabled || !f.config.Observe.Enabled || f.config.Observe.Metrics {
			t.Fatalf("default config train=%v observe=%v metrics=%v, want true/true/false",
				f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics)
		}
		observeIntegrationAssertModulesPresent(t, f.inst, train.ModuleName, observe.ModuleName)
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
		observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
		observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
		if got, err := core.Resolve[observability.MeterProvider](f.inst.registry); err != nil || got == nil {
			t.Fatalf("Resolve test MeterProvider = %v, %v; want the test provider", got, err)
		}
		alphaRepo := f.registerProject(observeIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		ids := observeIntegrationSeedEvents(t, f.dataDir, observeIntegrationAlpha, "main", alphaHead,
			[]observeIntegrationEventSeed{
				{
					Type: "segment_accepted",
					Payload: map[string]any{
						"schema_version": 1, "segment_id": 101, "kind": "segment",
						"branch": "train/main/feature", "head": "head-1",
						"tag": "alpha-tag-1", "requested_by": "tester-alpha",
					},
				},
				{
					Type:    "segment_passed",
					Payload: map[string]any{"schema_version": 1, "segment_id": 101},
				},
			})
		if len(ids) != 2 {
			t.Fatalf("seeded events = %d, want 2", len(ids))
		}
		accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
		base := "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha
		latestRes := f.request(http.MethodGet, base, accept, nil)
		latest := observeIntegrationDecodeChangePage(t, latestRes)
		if latest.Cursor != observe.Cursor(ids[1]) || latest.NextCursor != observe.Cursor(ids[1]) ||
			len(latest.Events) != 0 {
			t.Errorf("metrics-off latest page = %+v, want empty cursor %d", latest, ids[1])
		}
		pageRes := f.request(http.MethodGet, base+"&cursor=0", accept, nil)
		page := observeIntegrationDecodeChangePage(t, pageRes)
		if page.Cursor != 0 || page.NextCursor != observe.Cursor(ids[1]) || page.HasMore ||
			len(page.Events) != 2 || page.Events[0].Type != "segment_accepted" ||
			page.Events[1].Type != "segment_passed" {
			t.Errorf("metrics-off cursor page = %+v, want two events", page)
		}
		for _, path := range []string{
			"/api/v1/observe/metrics",
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha + "&target=main",
		} {
			res := f.request(http.MethodGet, path, nil, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 while metrics off; body %s", path, res.status, res.body)
			}
		}
		snapshot := provider.snapshot()
		if len(snapshot.scopes) != 0 || len(snapshot.gauges) != 0 || len(snapshot.counters) != 0 ||
			snapshot.registerCalls != 0 || snapshot.histogramCalls != 0 {
			t.Errorf("MeterProvider was used while metrics off: %+v", snapshot)
		}
		chains := observeIntegrationEndpointChains(t, f.dataDir)
		if chains["api"] == "" {
			t.Fatal("api endpoint chain was not logged")
		}
		if observeIntegrationChainHasObserveMiddleware(chains["api"]) {
			t.Errorf("metrics-off api endpoint chain %q includes observe middleware", chains["api"])
		}
		for _, record := range startTestLogRecords(t, f.dataDir) {
			msg, _ := record["msg"].(string)
			if msg == "observe.metrics_collect_failed" {
				t.Errorf("metrics collection ran while metrics off: %v", record)
			}
		}
		observeIntegrationAssertNoObserveExport(t, f)
	})
}

// TestObserveIntegrationDefaultConfigEnablesTrainAndObserve checks production
// defaults through LoadConfig and a real host startup: omitted sections enable
// train and observe without metrics, observe routes and the dashboard trains
// data path answer, observe.metrics=true works without repeating enabled, and
// explicit observe.enabled=false keeps the default train module.
func TestObserveIntegrationDefaultConfigEnablesTrainAndObserve(t *testing.T) {
	t.Run("omitted sections enable train and observe without metrics", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, "")
		f.start()
		if !f.config.TrainEnabled || !f.config.Observe.Enabled || f.config.Observe.Metrics {
			t.Fatalf("default config train=%v observe=%v metrics=%v, want true/true/false",
				f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics)
		}
		observeIntegrationAssertModulesPresent(t, f.inst, train.ModuleName, observe.ModuleName)
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
		observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
		observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
		observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")

		f.registerProject(observeIntegrationAlpha)
		for _, route := range []struct {
			path       string
			wantSchema string
		}{
			{path: "/api/v1/observe/trains?project=" + observeIntegrationAlpha, wantSchema: "devflow.observe.fleet/v1"},
			{path: "/api/v1/observe/trains/main?project=" + observeIntegrationAlpha, wantSchema: "devflow.observe.train/v1"},
			{path: "/api/v1/observe/trains/main/changes?project=" + observeIntegrationAlpha, wantSchema: "devflow.observe.changes/v1"},
			{path: "/api/v1/observe/report?project=" + observeIntegrationAlpha, wantSchema: "devflow.observe.report/v1"},
		} {
			res := f.request(http.MethodGet, route.path, nil, nil)
			observeIntegrationAssertJSONSuccess(t, res, route.wantSchema)
		}
		metricsRes := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
		if metricsRes.status != http.StatusNotFound {
			t.Errorf("GET observe metrics status = %d, want 404 while metrics defaults false; body %s", metricsRes.status, metricsRes.body)
		}
		statusRes := f.request(http.MethodGet, "/api/v1/trains/targets/main/status?project="+observeIntegrationAlpha, nil, nil)
		if statusRes.status != http.StatusOK {
			t.Errorf("GET train status status = %d, want 200 with default train enabled; body %s", statusRes.status, statusRes.body)
		}
		dashboardRes := f.request(http.MethodGet, "/api/v1/dashboard", nil, nil)
		if dashboardRes.status != http.StatusOK {
			t.Errorf("GET /api/v1/dashboard status = %d, want 200; body %s", dashboardRes.status, dashboardRes.body)
		}
		if got := observeIntegrationMediaType(dashboardRes.header.Get("Content-Type")); got != "application/json" {
			t.Errorf("dashboard Content-Type = %q, want application/json", got)
		}
		rootRes := f.request(http.MethodGet, "/", nil, nil)
		if rootRes.status != http.StatusOK {
			t.Errorf("GET / status = %d, want 200; body %s", rootRes.status, rootRes.body)
		}
	})

	t.Run("observe metrics true valid with default observe", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, "observe:\n  metrics: true\n")
		f.start()
		if !f.config.TrainEnabled || !f.config.Observe.Enabled || !f.config.Observe.Metrics {
			t.Fatalf("config train=%v observe=%v metrics=%v, want true/true/true",
				f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics)
		}
		observeIntegrationAssertModulesPresent(t, f.inst, train.ModuleName, observe.ModuleName, metrics.ModuleName)
		observeIntegrationAssertModulesAbsent(t, f.inst, allObservabilityModuleNames...)
		f.registerProject(observeIntegrationAlpha)
		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
		observeIntegrationAssertMetricsSuccess(t, res)
		fleetRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
		observeIntegrationAssertJSONSuccess(t, fleetRes, "devflow.observe.fleet/v1")
	})

	t.Run("explicit observe disabled keeps default train", func(t *testing.T) {
		f := newObserveIntegrationFixture(t, "observe:\n  enabled: false\n")
		f.start()
		if !f.config.TrainEnabled || f.config.Observe.Enabled || f.config.Observe.Metrics {
			t.Fatalf("config train=%v observe=%v metrics=%v, want true/false/false",
				f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics)
		}
		observeIntegrationAssertModulesPresent(t, f.inst, train.ModuleName)
		observeIntegrationAssertModulesAbsent(t, f.inst,
			append([]string{observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)
		f.registerProject(observeIntegrationAlpha)
		for _, path := range []string{
			"/api/v1/observe/trains?project=" + observeIntegrationAlpha,
			"/api/v1/observe/metrics?project=" + observeIntegrationAlpha,
		} {
			res := f.request(http.MethodGet, path, nil, nil)
			if res.status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 while observe disabled; body %s", path, res.status, res.body)
			}
		}
		statusRes := f.request(http.MethodGet, "/api/v1/trains/targets/main/status?project="+observeIntegrationAlpha, nil, nil)
		if statusRes.status != http.StatusOK {
			t.Errorf("GET train status status = %d, want 200 with default train enabled; body %s", statusRes.status, statusRes.body)
		}
	})
}

func TestObserveIntegrationNoObserveMCPOrOpenAPI(t *testing.T) {
	f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
	f.start()
	startTestAssertHealthy(t, f.client, f.inst)
	observeIntegrationAssertNoObserveExport(t, f)
}

func TestObserveIntegrationLegacyTrainStatsDashboardSmoke(t *testing.T) {
	f := newObserveIntegrationFixture(t, "")
	f.start()
	if !f.config.TrainEnabled || !f.config.Observe.Enabled || f.config.Observe.Metrics {
		t.Fatalf("default config train=%v observe=%v metrics=%v, want true/true/false",
			f.config.TrainEnabled, f.config.Observe.Enabled, f.config.Observe.Metrics)
	}
	f.registerProject(observeIntegrationAlpha)
	startTestAssertHealthy(t, f.client, f.inst)

	statusRes := f.request(http.MethodGet, "/api/v1/trains/targets/main/status?project="+observeIntegrationAlpha, nil, nil)
	if statusRes.status != http.StatusOK {
		t.Fatalf("train status status = %d, want 200; body %s", statusRes.status, statusRes.body)
	}
	statsRes := f.request(http.MethodGet, "/api/v1/stats?project="+observeIntegrationAlpha, nil, nil)
	if statsRes.status != http.StatusOK {
		t.Fatalf("stats status = %d, want 200; body %s", statsRes.status, statsRes.body)
	}
	if got := statsRes.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("stats Cache-Control = %q, want no-store", got)
	}
	dashboardRes := f.request(http.MethodGet, "/api/v1/dashboard", nil, nil)
	if dashboardRes.status != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200; body %s", dashboardRes.status, dashboardRes.body)
	}
	if got := observeIntegrationMediaType(dashboardRes.header.Get("Content-Type")); got != "application/json" {
		t.Errorf("dashboard Content-Type = %q, want application/json", dashboardRes.header.Get("Content-Type"))
	}
	rootRes := f.request(http.MethodGet, "/", nil, nil)
	if rootRes.status != http.StatusOK {
		t.Fatalf("dashboard root status = %d, want 200; body %s", rootRes.status, rootRes.body)
	}
	observeRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
	observeIntegrationAssertJSONSuccess(t, observeRes, "devflow.observe.fleet/v1")
}

func TestObserveIntegrationObservabilityWiring(t *testing.T) {
	t.Run("stdout observability startup and real pipeline", func(t *testing.T) {
		redirectObservabilityStdout(t)
		f := newObserveIntegrationFixture(t, `train:
  enabled: true
observe:
  enabled: true
  metrics: true
observability:
  stdout: {}
  otel:
    shutdown-timeout: 100ms
`)
		f.start()
		observeIntegrationAssertModulesPresent(t, f.inst,
			observe.ModuleName, metrics.ModuleName, otel.ModuleName, stdout.ModuleName)
		if provider, err := core.Resolve[observability.MeterProvider](f.inst.registry); err != nil || provider == nil {
			t.Fatalf("Resolve MeterProvider = %v, %v; want a provider", provider, err)
		}
		if provider, err := core.Resolve[observability.TracerProvider](f.inst.registry); err != nil || provider == nil {
			t.Fatalf("Resolve TracerProvider = %v, %v; want a provider", provider, err)
		}
		f.registerProject(observeIntegrationAlpha)
		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+observeIntegrationAlpha, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		if len(body) > 0 && !strings.Contains(body, `project="`+observeIntegrationAlpha+`"`) {
			t.Errorf("metrics body lacks project label %q:\n%s", observeIntegrationAlpha, body)
		}
		jsonRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+observeIntegrationAlpha, nil, nil)
		observeIntegrationAssertJSONSuccess(t, jsonRes, "devflow.observe.fleet/v1")
	})

	t.Run("observe registers OTel callback on supplied provider", func(t *testing.T) {
		provider := newObserveIntegrationMeterProvider()
		f := newObserveIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
		clk := testclock.New(startTestFixedTime)
		modules := func(c Config) []core.Module {
			return append(DefaultModules(c, clk), observeIntegrationMeterProviderModule(provider))
		}
		observeIntegrationStartWithModules(t, f, clk, modules)
		observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName, metrics.ModuleName)

		snapshot := provider.snapshot()
		if len(snapshot.scopes) == 0 {
			t.Fatal("MeterProvider.Meter was not called")
		}
		for _, scope := range snapshot.scopes {
			if scope != metrics.MeterScopeName {
				t.Errorf("Meter scope = %q, want %q", scope, metrics.MeterScopeName)
			}
		}
		if snapshot.registerCalls != 1 {
			t.Errorf("RegisterCallback calls = %d, want 1", snapshot.registerCalls)
		}
		var wantGauges, wantCounters []string
		for _, def := range metrics.Catalog() {
			switch def.Type {
			case metrics.MetricTypeGauge:
				wantGauges = append(wantGauges, def.Name)
			case metrics.MetricTypeCounter:
				wantCounters = append(wantCounters, def.Name)
			}
		}
		sort.Strings(wantGauges)
		sort.Strings(wantCounters)
		if !slices.Equal(snapshot.gauges, wantGauges) {
			t.Errorf("observable gauges = %v, want %v", snapshot.gauges, wantGauges)
		}
		if !slices.Equal(snapshot.counters, wantCounters) {
			t.Errorf("observable counters = %v, want %v", snapshot.counters, wantCounters)
		}
		if snapshot.registeredInstruments != len(wantGauges)+len(wantCounters) {
			t.Errorf("registered instruments = %d, want %d", snapshot.registeredInstruments, len(wantGauges)+len(wantCounters))
		}
		if snapshot.histogramCalls != 0 {
			t.Errorf("observable registration created %d histograms, want 0", snapshot.histogramCalls)
		}
	})
}

const observeIntegrationTestProblemPrefix = "urn:example:"

type observeIntegrationLegacyProblem struct {
	status      int
	problemType string
	detail      string
}

func (e observeIntegrationLegacyProblem) Error() string {
	if e.detail != "" {
		return e.detail
	}
	return e.problemType
}

func (e observeIntegrationLegacyProblem) StatusCode() int { return e.status }

func (e observeIntegrationLegacyProblem) Problem() speedhttp.Problem {
	return speedhttp.Problem{Type: e.problemType, Status: e.status, Detail: e.detail}
}

type observeIntegrationFakeManager struct {
	resolve func(context.Context, string) (*train.Service, error)
}

func (m *observeIntegrationFakeManager) Start(context.Context) error { return nil }
func (m *observeIntegrationFakeManager) Stop(context.Context) error  { return nil }
func (m *observeIntegrationFakeManager) Resolve(ctx context.Context, project string) (*train.Service, error) {
	if m.resolve != nil {
		return m.resolve(ctx, project)
	}
	return nil, errors.New("observe integration fake manager: unexpected resolve")
}

func (m *observeIntegrationFakeManager) SourceEvents(*gorm.DB, int64, int) ([]train.SourceEvent, error) {
	return []train.SourceEvent{}, nil
}

func (m *observeIntegrationFakeManager) SourceBounds(*gorm.DB) (int64, int64, error) {
	return 0, 0, nil
}

func (m *observeIntegrationFakeManager) Subscribe() <-chan struct{} { return nil }

type observeIntegrationMeterProviderSnapshot struct {
	scopes                []string
	gauges                []string
	counters              []string
	registerCalls         int
	registeredInstruments int
	histogramCalls        int
}

type observeIntegrationMeterProvider struct {
	metric.MeterProvider

	mu                    sync.Mutex
	scopes                []string
	gauges                []string
	counters              []string
	registerCalls         int
	registeredInstruments int
	histogramCalls        int
}

func newObserveIntegrationMeterProvider() *observeIntegrationMeterProvider {
	return &observeIntegrationMeterProvider{MeterProvider: metricnoop.NewMeterProvider()}
}

func (p *observeIntegrationMeterProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	p.mu.Lock()
	p.scopes = append(p.scopes, name)
	p.mu.Unlock()
	return &observeIntegrationMeter{Meter: p.MeterProvider.Meter(name, opts...), provider: p}
}

func (p *observeIntegrationMeterProvider) snapshot() observeIntegrationMeterProviderSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	gauges := slices.Clone(p.gauges)
	counters := slices.Clone(p.counters)
	sort.Strings(gauges)
	sort.Strings(counters)
	return observeIntegrationMeterProviderSnapshot{
		scopes:                slices.Clone(p.scopes),
		gauges:                gauges,
		counters:              counters,
		registerCalls:         p.registerCalls,
		registeredInstruments: p.registeredInstruments,
		histogramCalls:        p.histogramCalls,
	}
}

type observeIntegrationMeter struct {
	metric.Meter
	provider *observeIntegrationMeterProvider
}

func (m *observeIntegrationMeter) Float64ObservableGauge(name string, opts ...metric.Float64ObservableGaugeOption) (metric.Float64ObservableGauge, error) {
	m.provider.mu.Lock()
	m.provider.gauges = append(m.provider.gauges, name)
	m.provider.mu.Unlock()
	return m.Meter.Float64ObservableGauge(name, opts...)
}

func (m *observeIntegrationMeter) Int64ObservableCounter(name string, opts ...metric.Int64ObservableCounterOption) (metric.Int64ObservableCounter, error) {
	m.provider.mu.Lock()
	m.provider.counters = append(m.provider.counters, name)
	m.provider.mu.Unlock()
	return m.Meter.Int64ObservableCounter(name, opts...)
}

func (m *observeIntegrationMeter) RegisterCallback(callback metric.Callback, instruments ...metric.Observable) (metric.Registration, error) {
	m.provider.mu.Lock()
	m.provider.registerCalls++
	m.provider.registeredInstruments = len(instruments)
	m.provider.mu.Unlock()
	return m.Meter.RegisterCallback(callback, instruments...)
}

func (m *observeIntegrationMeter) Float64Histogram(name string, opts ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	m.provider.mu.Lock()
	m.provider.histogramCalls++
	m.provider.mu.Unlock()
	return m.Meter.Float64Histogram(name, opts...)
}

func observeIntegrationMeterProviderModule(provider observability.MeterProvider) core.Module {
	return core.Module{
		Name: "host-test-meter-provider",
		Provides: []core.Provision{
			{Token: (*observability.MeterProvider)(nil)},
		},
		New: func(context.Context, *core.Registry) (any, error) {
			return provider, nil
		},
	}
}
