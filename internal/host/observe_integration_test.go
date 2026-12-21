package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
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
	legacyPrefix := "urn:merge" + "-train:"
	for _, forbidden := range []string{legacyPrefix, "dependency-unavailable", "invalid-request", "supported_schemas"} {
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

func TestObserveIntegrationViewsDefaultDisabledNoObserveSurface(t *testing.T) {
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

func observeIntegrationDecodeFleetView(t *testing.T, res trainIntegrationResponse) observe.FleetView {
	t.Helper()
	observeIntegrationAssertJSONSuccess(t, res, "devflow.observe.fleet/v1")
	var view observe.FleetView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decode fleet view %s: %v", res.body, err)
	}
	return view
}

func observeIntegrationDecodeTrainView(t *testing.T, res trainIntegrationResponse) observe.TrainView {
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
	f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
	alphaRepo := f.repo(trainIntegrationAlpha)
	betaRepo := f.repo(trainIntegrationBeta)
	betaClone := betaRepo.Path()
	betaHead := betaRepo.Commit(betaClone, map[string]string{"beta.txt": "beta\n"})
	betaRepo.Push(betaClone, "main")
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" || betaHead == "" || alphaHead == betaHead {
		t.Fatalf("project main heads = alpha %q beta %q, want distinct non-empty heads", alphaHead, betaHead)
	}
	f.start()
	f.registerProject(trainIntegrationAlpha)
	f.registerProject(trainIntegrationBeta)

	for _, project := range []string{trainIntegrationAlpha, trainIntegrationBeta} {
		res := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+project, nil, nil)
		observeIntegrationDecodeTrainView(t, res)
	}
	pauseRes := f.request(http.MethodPost, trainIntegrationProjectPath("/api/v1/trains/main/pause", trainIntegrationBeta), nil,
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

	alphaFleetRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, accept, nil)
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

	betaFleetRes := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationBeta, accept, nil)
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

	alphaRes := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+trainIntegrationAlpha, accept, nil)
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

	betaRes := f.request(http.MethodGet, "/api/v1/observe/trains/main?project="+trainIntegrationBeta, accept, nil)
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
		f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		f.start()
		alphaRepo := f.registerProject(trainIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		path := "/api/v1/observe/trains/main?project=" + trainIntegrationAlpha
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
		f := newTrainIntegrationFixture(t, config)
		f.start()
		f.registerProject(trainIntegrationAlpha)
		observeIntegrationDecodeTrainView(t, f.request(http.MethodGet,
			"/api/v1/observe/trains/main?project="+trainIntegrationAlpha, nil, nil))
		f.github.Fail(fakegithub.Fault{Kind: "auth"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, nil, nil)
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
				record["project"] != trainIntegrationAlpha {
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
		f := newTrainIntegrationFixture(t, observeIntegrationTrainObserveEnabled)
		f.start()
		alphaRepo := f.registerProject(trainIntegrationAlpha)
		alphaHead := alphaRepo.RemoteHeads()["main"]
		if alphaHead == "" {
			t.Fatal("alpha repository has no main head")
		}
		observeIntegrationDecodeTrainView(t, f.request(http.MethodGet,
			"/api/v1/observe/trains/main?project="+trainIntegrationAlpha, nil, nil))
		observeIntegrationExec(t, f.dataDir,
			`UPDATE train_targets SET invalid_at = ?, updated = ? WHERE target_head = ?`,
			startTestFixedTime, startTestFixedTime, alphaHead)
		f.github.Fail(fakegithub.Fault{Kind: "auth"})
		t.Cleanup(func() { f.github.Fail(fakegithub.Fault{}) })

		res := f.request(http.MethodGet, "/api/v1/observe/trains?project="+trainIntegrationAlpha, nil, nil)
		observeIntegrationAssertProblem(t, res, apperr.ExternalUnavailable, http.StatusBadGateway)
		raw := strings.ToLower(string(res.body))
		if strings.Contains(raw, "github") {
			t.Errorf("all-failure response leaks failure cause: %s", res.body)
		}
	})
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
		legacyPrefix := "urn:merge" + "-train:"
		manager := &observeIntegrationFakeManager{
			resolve: func(_ context.Context, project string) (*train.Service, error) {
				switch project {
				case "acme/dep":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusBadGateway,
						problemType: legacyPrefix + "dependency-unavailable",
						detail:      "train dependency down Authorization: Bearer secret-token",
					}
				case "acme/invalid":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusBadRequest,
						problemType: legacyPrefix + "invalid-request",
						detail:      "bad request",
					}
				case "acme/notfound":
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusNotFound,
						problemType: legacyPrefix + "not-found",
						detail:      "project missing",
					}
				default:
					return nil, observeIntegrationLegacyProblem{
						status:      http.StatusInternalServerError,
						problemType: legacyPrefix + "internal",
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
				forbid:     []string{"secret-token", "Bearer secret-token", legacyPrefix, "dependency-unavailable"},
			},
			{
				name:       "dependency unavailable on metrics",
				path:       "/api/v1/observe/metrics?project=acme/dep",
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbid:     []string{"secret-token", legacyPrefix, "dependency-unavailable"},
			},
			{
				name:       "invalid request",
				path:       "/api/v1/observe/trains?project=acme/invalid",
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
				forbid:     []string{legacyPrefix, "invalid-request"},
			},
			{
				name:       "not found resolves to unknown project",
				path:       "/api/v1/observe/trains?project=acme/notfound",
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
				forbid:     []string{legacyPrefix, "not-found"},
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

func TestObserveIntegrationNoObserveMCPOrOpenAPI(t *testing.T) {
	f := newTrainIntegrationFixtureWithSandbox(t, observeIntegrationTrainObserveMetrics, false)
	f.start()
	startTestAssertHealthy(t, f.client, f.inst)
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
