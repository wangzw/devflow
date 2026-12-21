package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/observability"
	"github.com/vislake/speed/pkg/observability/otel"
	"github.com/vislake/speed/pkg/observability/stdout"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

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

	observeIntegrationTrainObserveEnabled = observeIntegrationTrainEnabled +
		"observe:\n  enabled: true\n"

	observeIntegrationTrainObserveMetrics = observeIntegrationTrainEnabled +
		"observe:\n  enabled: true\n  metrics: true\n"

	observeIntegrationTrainWildcardObserveMetrics = "train:\n  enabled: true\n  allowed-targets: [\"*\"]\n" +
		"observe:\n  enabled: true\n  metrics: true\n"

	observeIntegrationObserveJSONContentType    = "application/json; charset=utf-8"
	observeIntegrationObserveMetricsContentType = "text/plain; version=0.0.4; charset=utf-8"
	observeIntegrationObserveACCEPTMedia        = "application/vnd.devflow.observe+json"
	observeIntegrationObserveAPIHeader          = "X-Devflow-Observe-Schema"
	observeIntegrationObserveAPISchema          = "devflow.observe/v1"
)

func observeIntegrationStartWithModules(
	t *testing.T,
	f *trainIntegrationFixture,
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

func observeIntegrationAssertProblem(t *testing.T, res trainIntegrationResponse, wantCode apperr.Code, wantStatus int) observeIntegrationProblemBody {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("status = %d, want %d; body %s", res.status, wantStatus, res.body)
	}
	if got := trainIntegrationMediaType(res.header.Get("Content-Type")); got != "application/problem+json" {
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
	for _, forbidden := range []string{"urn:merge-train", "dependency-unavailable", "invalid-request", "supported_schemas"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("problem body contains legacy %q: %s", forbidden, raw)
		}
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

func observeIntegrationAssertJSONSuccess(t *testing.T, res trainIntegrationResponse, wantSchema string) map[string]any {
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

func observeIntegrationAssertMetricsSuccess(t *testing.T, res trainIntegrationResponse) string {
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

func observeIntegrationAssertNoObserveExport(t *testing.T, f *trainIntegrationFixture) {
	t.Helper()
	doc := trainIntegrationExpectSuccess(t, f.request(http.MethodGet, "/openapi.json", nil, nil))
	paths, _ := doc["paths"].(map[string]any)
	for path := range paths {
		if strings.Contains(strings.ToLower(path), "observe") {
			t.Errorf("OpenAPI declares observe path %s", path)
		}
	}
	for id := range trainIntegrationOpenAPIOperations(t, doc) {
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
}

func TestObserveIntegrationDefaultDisabledNoObserveSurface(t *testing.T) {
	f := newTrainIntegrationFixtureWithSandbox(t, "", false)
	f.start()

	observeIntegrationAssertModulesAbsent(t, f.inst,
		append([]string{observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)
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
		"start " + external.ModuleName,
		"start " + session.ModuleName,
		"start " + ledger.ModuleName,
		"start " + notify.ModuleName,
		"start " + reconcile.ModuleName,
		"start " + telemetry.ModuleName,
	}
	cases := []struct {
		name      string
		config    string
		sandbox   bool
		wantStart []string
		wantStop  []string
	}{
		{
			name:   "default config",
			config: "",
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
			},
		},
		{
			name:   "train enabled",
			config: observeIntegrationTrainEnabled,
			wantStart: append(slices.Clone(begin),
				"start "+dashboard.ModuleName,
				"start "+stats.ModuleName,
				"start "+train.ModuleName,
			),
			wantStop: []string{
				"stop " + train.ModuleName,
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrainIntegrationFixtureWithSandbox(t, tc.config, tc.sandbox)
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
			observeIntegrationAssertModulesAbsent(t, f.inst,
				append([]string{observe.ModuleName, metrics.ModuleName}, allObservabilityModuleNames...)...)

			if got := businessLifecycleEvents(recorder.snapshot(), "start", false); !slices.Equal(got, tc.wantStart) {
				t.Fatalf("baseline module start order = %v, want %v", got, tc.wantStart)
			}
			startTestAssertHealthy(t, f.client, f.inst)
			stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := f.inst.Stop(stopCtx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := businessLifecycleEvents(recorder.snapshot(), "stop", false); !slices.Equal(got, tc.wantStop) {
				t.Fatalf("baseline module stop order = %v, want %v", got, tc.wantStop)
			}
		})
	}
}

func TestObserveIntegrationEnabledJSONRoutesWithoutMetrics(t *testing.T) {
	f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
	f.start()
	observeIntegrationAssertModulesPresent(t, f.inst, observe.ModuleName)
	observeIntegrationAssertModulesAbsent(t, f.inst,
		append([]string{metrics.ModuleName}, allObservabilityModuleNames...)...)
	observeIntegrationAssertMissingProvider[metrics.Recorder](t, f.inst, "Recorder")
	observeIntegrationAssertMissingProvider[metrics.Reader](t, f.inst, "Reader")
	observeIntegrationAssertMissingProvider[observability.MeterProvider](t, f.inst, "MeterProvider")
	observeIntegrationAssertMissingProvider[observability.TracerProvider](t, f.inst, "TracerProvider")

	f.registerProject(trainIntegrationAlpha)
	accept := map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=1"}
	routes := []struct {
		name       string
		path       string
		wantSchema string
	}{
		{"trains", "/api/v1/observe/trains?project=" + trainIntegrationAlpha, "devflow.observe.fleet/v1"},
		{"train", "/api/v1/observe/trains/main?project=" + trainIntegrationAlpha, "devflow.observe.train/v1"},
		{"changes", "/api/v1/observe/trains/main/changes?project=" + trainIntegrationAlpha, "devflow.observe.changes/v1"},
		{"report", "/api/v1/observe/report?project=" + trainIntegrationAlpha, "devflow.observe.report/v1"},
	}
	bodyByRoute := map[string]map[string]any{}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			res := f.request(http.MethodGet, route.path, accept, nil)
			body := observeIntegrationAssertJSONSuccess(t, res, route.wantSchema)
			bodyByRoute[route.name] = body
			if route.name == "trains" {
				targets, ok := body["targets"].([]any)
				if !ok || len(targets) == 0 {
					t.Fatalf("trains targets = %#v, want at least one target", body["targets"])
				}
				first, _ := targets[0].(map[string]any)
				if first["target"] != "main" || first["phase"] != "unknown" {
					t.Errorf("first fleet entry = %#v, want target main phase unknown", first)
				}
			}
			if route.name == "train" {
				if body["target"] != "main" || body["phase"] != "unknown" {
					t.Errorf("train view target/phase = %v/%v, want main/unknown", body["target"], body["phase"])
				}
				if segments, ok := body["segments"].([]any); !ok || len(segments) != 0 {
					t.Errorf("train view segments = %#v, want empty array", body["segments"])
				}
				if resources, ok := body["resources"].([]any); !ok || len(resources) != 0 {
					t.Errorf("train view resources = %#v, want empty array", body["resources"])
				}
				if got := res.header.Get("X-Devflow-Observe-Cursor"); got == "" {
					t.Error("train view has no X-Devflow-Observe-Cursor header")
				}
				if etag := res.header.Get("ETag"); !strings.HasPrefix(etag, `W/"`) {
					t.Errorf("train view ETag = %q, want weak ETag", etag)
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
		"/api/v1/observe/metrics?project=" + trainIntegrationAlpha,
		"/api/v1/observe/metrics?project=acme/missing",
	} {
		res := f.request(http.MethodGet, path, nil, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404 while metrics disabled; body %s", path, res.status, res.body)
		}
	}
	observeIntegrationAssertNoObserveExport(t, f)
}

func TestObserveIntegrationMetricsDisabledNoOTelOrCollection(t *testing.T) {
	provider := newObserveIntegrationMeterProvider()
	f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveEnabled, false)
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
		"/api/v1/observe/metrics?project=" + trainIntegrationAlpha,
	} {
		res := f.request(http.MethodGet, path, nil, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404; body %s", path, res.status, res.body)
		}
	}
	res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, nil, nil)
	observeIntegrationAssertProblem(t, res, apperr.UnknownProject, http.StatusNotFound)
	if after := provider.snapshot(); after.registerCalls != 0 || len(after.gauges) != 0 || len(after.counters) != 0 {
		t.Errorf("MeterProvider was used while metrics disabled after JSON route: %+v", after)
	}
}

func TestObserveIntegrationEnabledWithMetrics(t *testing.T) {
	t.Run("empty and real recorder reader pipeline", func(t *testing.T) {
		f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveMetrics)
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

		f.registerProject(trainIntegrationAlpha)
		recorder, err := core.Resolve[metrics.Recorder](f.inst.registry)
		if err != nil {
			t.Fatalf("Resolve Recorder: %v", err)
		}
		recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{
			"project": trainIntegrationAlpha,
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

		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+trainIntegrationAlpha, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		if !strings.Contains(body, "devflow_tick_duration_seconds") {
			t.Errorf("metrics body lacks recorded tick histogram:\n%s", body)
		}
		if !strings.Contains(body, `project="`+trainIntegrationAlpha+`"`) {
			t.Errorf("metrics body lacks project label %q:\n%s", trainIntegrationAlpha, body)
		}
		if !strings.Contains(body, "devflow_open_segments") {
			t.Errorf("metrics body lacks status gauge devflow_open_segments:\n%s", body)
		}
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "devflow_") && !strings.Contains(line, "#") && !strings.Contains(line, `project="`+trainIntegrationAlpha+`"`) {
				t.Errorf("metrics sample lacks project label: %s", line)
			}
		}

		for _, route := range []struct {
			path       string
			wantSchema string
		}{
			{"/api/v1/observe/trains?project=" + trainIntegrationAlpha, "devflow.observe.fleet/v1"},
			{"/api/v1/observe/trains/main?project=" + trainIntegrationAlpha, "devflow.observe.train/v1"},
			{"/api/v1/observe/trains/main/changes?project=" + trainIntegrationAlpha, "devflow.observe.changes/v1"},
			{"/api/v1/observe/report?project=" + trainIntegrationAlpha, "devflow.observe.report/v1"},
		} {
			res := f.request(http.MethodGet, route.path, nil, nil)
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
		f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveMetrics)
		f.start()
		f.registerProject(trainIntegrationAlpha)
		f.github.Fail(fakegithub.Fault{Kind: "server-error"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.ExternalUnavailable, http.StatusBadGateway)
	})
}

func TestObserveIntegrationRoutesAndProjectRequirements(t *testing.T) {
	f := newTrainIntegrationFixture(t, observeIntegrationTrainWildcardObserveMetrics)
	f.start()
	f.registerProject(trainIntegrationAlpha)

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
		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha,
			map[string]string{"Accept": observeIntegrationObserveACCEPTMedia + "; version=2"}, nil)
		body := observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "unsupported observe API version") {
			t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
		}
	})

	t.Run("etag conditional requests", func(t *testing.T) {
		path := "/api/v1/observe/trains/main?project=" + trainIntegrationAlpha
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
		base := "/api/v1/observe/trains/main/changes?project=" + trainIntegrationAlpha
		for _, suffix := range []string{"&cursor=abc", "&cursor=-1", "&wait=-1", "&wait=31", "&wait=abc"} {
			res := f.request(http.MethodGet, base+suffix, nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		}
		res := f.request(http.MethodGet, base+"&wait=0", nil, nil)
		observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.changes/v1")
	})

	t.Run("report since and target validation", func(t *testing.T) {
		base := "/api/v1/observe/report?project=" + trainIntegrationAlpha
		for _, suffix := range []string{"&since=bad", "&since=2020-01-01T00:00:00Z"} {
			res := f.request(http.MethodGet, base+suffix, nil, nil)
			observeIntegrationAssertProblem(t, res, apperr.InvalidArgument, http.StatusBadRequest)
		}
		res := f.request(http.MethodGet, base+"&target=missing", nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.NotFound, http.StatusNotFound)
	})

	t.Run("target tilde decoding", func(t *testing.T) {
		res := f.request(http.MethodGet, "/api/v1/observe/trains/feature~missing?project="+trainIntegrationAlpha, nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.NotFound, http.StatusNotFound)
	})
}

func TestObserveIntegrationAppErrResponses(t *testing.T) {
	t.Run("real host errors use devflow apperr", func(t *testing.T) {
		f := newTrainIntegrationFixture(t, observeIntegrationTrainWildcardObserveMetrics)
		f.start()
		f.registerProject(trainIntegrationAlpha)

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
				path:       "/api/v1/observe/trains?project=" + trainIntegrationAlpha,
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
				path:       "/api/v1/observe/trains/missing?project=" + trainIntegrationAlpha,
				wantCode:   apperr.NotFound,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "invalid cursor",
				path:       "/api/v1/observe/trains/main/changes?project=" + trainIntegrationAlpha + "&cursor=abc",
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
						problemType: "urn:merge-train:dependency-unavailable",
						detail:      "train dependency down Authorization: Bearer secret-token",
					}
				case "acme/invalid":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusBadRequest,
						problemType: "urn:merge-train:invalid-request",
						detail:      "bad request",
					}
				case "acme/notfound":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusNotFound,
						problemType: "urn:merge-train:not-found",
						detail:      "project missing",
					}
				default:
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusInternalServerError,
						problemType: "urn:merge-train:internal",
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

		f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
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
				forbid:     []string{"secret-token", "Bearer secret-token", "urn:merge-train", "dependency-unavailable"},
			},
			{
				name:       "dependency unavailable on metrics",
				path:       "/api/v1/observe/metrics?project=acme/dep",
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbid:     []string{"secret-token", "urn:merge-train", "dependency-unavailable"},
			},
			{
				name:       "invalid request",
				path:       "/api/v1/observe/trains?project=acme/invalid",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
				forbid:     []string{"urn:merge-train", "invalid-request"},
			},
			{
				name:       "not found resolves to unknown project",
				path:       "/api/v1/observe/trains?project=acme/notfound",
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
				forbid:     []string{"urn:merge-train", "not-found"},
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
		f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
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
		inst, startErr := Start(context.Background(), opts)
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

	t.Run("metrics true requires observe enabled", func(t *testing.T) {
		for _, body := range []string{
			"observe:\n  metrics: true\n",
			"observe:\n  enabled: false\n  metrics: true\n",
		} {
			_, path, err := observabilityTestLoad(t, body)
			observabilityTestAssertError(t, err, path, "observe.metrics", "requires observe.enabled=true")
		}
	})
}

func TestObserveIntegrationNoMCPOrOpenAPIExport(t *testing.T) {
	f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
	f.start()
	observeIntegrationAssertNoObserveExport(t, f)
}

func TestObserveIntegrationLegacyTrainStatsDashboardSmoke(t *testing.T) {
	f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveMetrics)
	f.start()
	f.registerProject(trainIntegrationAlpha)
	startTestAssertHealthy(t, f.client, f.inst)

	statusRes := f.request(http.MethodGet, "/api/v1/trains/main/status?project="+trainIntegrationAlpha, nil, nil)
	if statusRes.status != http.StatusOK {
		t.Fatalf("train status status = %d, want 200; body %s", statusRes.status, statusRes.body)
	}
	statsRes := f.request(http.MethodGet, "/api/v1/stats?project="+trainIntegrationAlpha, nil, nil)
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
	if got := trainIntegrationMediaType(dashboardRes.header.Get("Content-Type")); got != "application/json" {
		t.Errorf("dashboard Content-Type = %q, want application/json", dashboardRes.header.Get("Content-Type"))
	}
	rootRes := f.request(http.MethodGet, "/", nil, nil)
	if rootRes.status != http.StatusOK {
		t.Fatalf("dashboard root status = %d, want 200; body %s", rootRes.status, rootRes.body)
	}
	observeRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, nil, nil)
	observeIntegrationAssertJSONSuccess(t, observeRes, "devflow.observe.fleet/v1")
}

func TestObserveIntegrationObservabilityWiring(t *testing.T) {
	t.Run("stdout observability startup and real pipeline", func(t *testing.T) {
		redirectObservabilityStdout(t)
		f := newTrainIntegrationFixture(t, `train:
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
		f.registerProject(trainIntegrationAlpha)
		res := f.request(http.MethodGet, "/api/v1/observe/metrics?project="+trainIntegrationAlpha, nil, nil)
		body := observeIntegrationAssertMetricsSuccess(t, res)
		if len(body) > 0 && !strings.Contains(body, `project="`+trainIntegrationAlpha+`"`) {
			t.Errorf("metrics body lacks project label %q:\n%s", trainIntegrationAlpha, body)
		}
		jsonRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, nil, nil)
		observeIntegrationAssertJSONSuccess(t, jsonRes, "devflow.observe.fleet/v1")
	})

	t.Run("observe registers OTel callback on supplied provider", func(t *testing.T) {
		provider := newObserveIntegrationMeterProvider()
		f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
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

func observeIntegrationMeterProviderModule(provider *observeIntegrationMeterProvider) core.Module {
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
