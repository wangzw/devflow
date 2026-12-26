package observe

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const observeViewsZeroTime = "0001-01-01T00:00:00Z"

var (
	observeViewsFleetEntryKeys = []string{
		"target", "source", "phase", "cursor", "head", "next_base",
		"open_segments", "failed_segments", "broken", "paused", "observed_at",
	}
	observeViewsTrainViewKeys = []string{
		"schema", "target", "cursor", "observed_at", "head", "next_base",
		"phase", "segments", "breakage", "paused", "resources",
	}
	observeViewsSegmentKeys = []string{
		"id", "position", "kind", "branch", "base", "head", "state", "phase",
		"tag", "check_pr", "requested_by", "accepted_at", "age_seconds", "blocker", "failure",
	}
	observeViewsBlockerKeys  = []string{"reason", "detail"}
	observeViewsResourceKeys = []string{
		"pool", "kind", "online", "busy", "pending",
		"max_concurrent_jobs", "in_progress", "available",
	}
	observeViewsBreakageKeys = []string{"since", "failing", "last_passed"}
	observeViewsPausedKeys   = []string{"since", "reason"}
)

func observeViewsTrainConfig(defaultTarget string, allowed ...string) testkit.Option {
	return testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = observeL2PollInterval
		c.DefaultTarget = defaultTarget
		c.AllowedTargets = append([]string(nil), allowed...)
	})
}

func observeViewsObject(t testing.TB, value any, label string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("observe l2: %s = %#v, want object", label, value)
		return nil
	}
	return object
}

func observeViewsArray(t testing.TB, object map[string]any, key string) []any {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("observe l2: object lacks %q: %v", key, object)
	}
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("observe l2: %s = %#v, want array", key, value)
	}
	return items
}

func observeViewsArrayObject(t testing.TB, items []any, index int, label string) map[string]any {
	t.Helper()
	if index < 0 || index >= len(items) {
		t.Fatalf("observe l2: %s index %d out of range %d", label, index, len(items))
		return nil
	}
	return observeViewsObject(t, items[index], label)
}

func observeViewsString(t testing.TB, object map[string]any, key string) string {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("observe l2: object lacks string field %q: %v", key, object)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("observe l2: %s = %#v, want string", key, value)
	}
	return text
}

func observeViewsInt(t testing.TB, object map[string]any, key string) int64 {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("observe l2: object lacks integer field %q: %v", key, object)
	}
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("observe l2: %s = %#v, want number", key, value)
	}
	parsed, err := number.Int64()
	if err != nil {
		t.Fatalf("observe l2: %s = %v, want integer", key, number)
	}
	return parsed
}

func observeViewsBool(t testing.TB, object map[string]any, key string) bool {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("observe l2: object lacks boolean field %q: %v", key, object)
	}
	flag, ok := value.(bool)
	if !ok {
		t.Fatalf("observe l2: %s = %#v, want boolean", key, value)
	}
	return flag
}

func observeViewsNull(t testing.TB, object map[string]any, key string) {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("observe l2: object lacks nullable field %q: %v", key, object)
	}
	if value != nil {
		t.Errorf("observe l2: %s = %#v, want null", key, value)
	}
}

func observeViewsTime(t testing.TB, object map[string]any, key string) time.Time {
	t.Helper()
	raw := observeViewsString(t, object, key)
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("observe l2: %s = %q, want RFC 3339 timestamp: %v", key, raw, err)
	}
	return parsed
}

func requireObserveViewsKeys(t testing.TB, object map[string]any, label string, want ...string) {
	t.Helper()
	got := make([]string, 0, len(object))
	for key := range object {
		got = append(got, key)
	}
	slices.Sort(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	if !slices.Equal(got, sortedWant) {
		t.Errorf("observe l2: %s keys = %v, want %v", label, got, sortedWant)
	}
}

func requireObserveViewsHostedResource(t testing.TB, resources []any) map[string]any {
	t.Helper()
	if len(resources) != 1 {
		t.Fatalf("observe l2: resources = %#v, want one hosted pool", resources)
	}
	hosted := observeViewsArrayObject(t, resources, 0, "resources[0]")
	requireObserveViewsKeys(t, hosted, "resource", observeViewsResourceKeys...)
	if observeViewsString(t, hosted, "pool") != "hosted" || observeViewsString(t, hosted, "kind") != "hosted" {
		t.Errorf("observe l2: hosted resource = %v, want hosted/hosted", hosted)
	}
	if observeViewsInt(t, hosted, "online") != 0 || observeViewsInt(t, hosted, "busy") != 0 ||
		observeViewsInt(t, hosted, "pending") != 0 || observeViewsInt(t, hosted, "in_progress") != 0 {
		t.Errorf("observe l2: hosted resource counts = %v, want zero", hosted)
	}
	observeViewsNull(t, hosted, "max_concurrent_jobs")
	observeViewsNull(t, hosted, "available")
	return hosted
}

func requireObserveViewsNoExport(t *testing.T, client *observeL2HTTP) {
	t.Helper()

	openapi := client.MustDo(t, http.MethodGet, "", "/openapi.json", nil, observeL2WithoutProject())
	openapi.RequireOK(t)
	doc := openapi.JSON(t)
	paths, ok := doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Fatalf("observe l2: OpenAPI document has no paths: %v", doc["paths"])
	}
	operations := 0
	for path, rawItem := range paths {
		if strings.Contains(strings.ToLower(path), "observe") {
			t.Errorf("observe l2: OpenAPI declares observe path %q", path)
		}
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		for method, rawOp := range item {
			op, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			if id == "" {
				continue
			}
			operations++
			if strings.Contains(strings.ToLower(id), "observe") {
				t.Errorf("observe l2: OpenAPI declares observe operation %q (%s %s)", id, method, path)
			}
		}
	}
	if operations == 0 {
		t.Fatal("observe l2: OpenAPI document declares no operations")
	}

	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	toolsResp := client.MustDo(t, http.MethodPost, "", "/mcp", payload,
		observeL2WithoutProject(),
		observeL2WithContentType("application/json"),
		observeL2WithHeader("Accept", "application/json, text/event-stream"),
		observeL2WithHeader("MCP-Protocol-Version", "2025-11-25"),
	)
	toolsResp.RequireOK(t)
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(toolsResp.Body, &envelope); err != nil {
		t.Fatalf("observe l2: decoding tools/list response %s: %v", toolsResp.Text(), err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("observe l2: tools/list returned error %s", envelope.Error)
	}
	if len(envelope.Result.Tools) == 0 {
		t.Fatal("observe l2: tools/list returned no tools")
	}
	for _, tool := range envelope.Result.Tools {
		if strings.Contains(strings.ToLower(tool.Name), "observe") {
			t.Errorf("observe l2: MCP tools/list exposes observe tool %q", tool.Name)
		}
	}

	opsMetrics := client.MustDo(t, http.MethodGet, "", "/metrics", nil, observeL2WithoutProject())
	if got := opsMetrics.Header.Get(observeL2HeaderSchema); got != "" {
		t.Errorf("observe l2: ops /metrics carries %s = %q, want absent", observeL2HeaderSchema, got)
	}
	if opsMetrics.Status == http.StatusOK {
		if strings.Contains(string(opsMetrics.Body), "devflow_") {
			t.Errorf("observe l2: ops /metrics exposes devflow metrics: %s", strings.TrimSpace(opsMetrics.Text()))
		}
		if ct := opsMetrics.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/plain") {
			t.Errorf("observe l2: ops /metrics serves Prometheus text %q", ct)
		}
	}
}

// TestObserveViewsDefaultDisabled checks the explicitly baseline-off Harness
// observation-off baseline: every observe route is absent and no observe
// metrics, OTel collection, OpenAPI paths or MCP tools are exposed. Production
// LoadConfig defaults observe.enabled to true.
func TestObserveViewsDefaultDisabled(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	h := startObserveL2DefaultOffHarness(t, testkit.WithManualReader(reader))
	cfg := h.Config()
	if cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("observe l2: baseline-off Harness observe.enabled=%v observe.metrics=%v, want false/false",
			cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	if !cfg.TrainEnabled {
		t.Fatal("observe l2: baseline-off harness did not enable train")
	}
	h.Register(observeL2ProjectA, observeL2TargetMain)
	client := newObserveL2HTTP(t, h)

	for _, path := range observeL2ObservePaths() {
		for _, opts := range [][]observeL2RequestOption{
			{observeL2WithoutProject()},
			{observeL2WithProject(observeL2ProjectA)},
			{observeL2WithProject(observeL2ProjectA), observeL2WithAccept(observeL2AcceptMediaType)},
		} {
			resp := client.MustDo(t, http.MethodGet, "", path, nil, opts...)
			resp.RequireStatus(t, http.StatusNotFound)
			for _, header := range []string{observeL2HeaderSchema, observeL2HeaderCursor, observeL2HeaderETag} {
				if got := resp.Header.Get(header); got != "" {
					t.Errorf("observe l2: disabled GET %s carries %s = %q, want absent", path, header, got)
				}
			}
		}
	}

	for name := range h.CollectMetrics() {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "observe") || strings.HasPrefix(lower, "devflow_") {
			t.Errorf("observe l2: baseline-off host exports metric %q", name)
		}
	}
	requireObserveViewsNoExport(t, client)
}

// TestObserveViewsEnabledSurface checks that observe.enabled=true with
// observe.metrics=false serves only the four JSON routes and still exposes no
// metrics route, ops /metrics, observe MCP tools or OpenAPI paths.
func TestObserveViewsEnabledSurface(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	f := startObserveL2Fixture(t, testkit.WithManualReader(reader))
	cfg := f.H.Config()
	if !cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("observe l2: fixture observe.enabled=%v observe.metrics=%v, want true/false",
			cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	for _, opts := range [][]observeL2RequestOption{
		{observeL2WithoutProject()},
		{observeL2WithProject(observeL2ProjectA)},
	} {
		resp := f.HTTP.MustDo(t, http.MethodGet, "", observeL2MetricsPath, nil, opts...)
		resp.RequireStatus(t, http.StatusNotFound)
	}
	resp := f.Get(f.A.Name, observeL2TrainsPath)
	requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
	for name := range f.H.CollectMetrics() {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "observe") || strings.HasPrefix(lower, "devflow_observe_") {
			t.Errorf("observe l2: metrics-disabled observe host exports metric %q", name)
		}
	}
	requireObserveViewsNoExport(t, f.HTTP)
}

// TestObserveTrainsContract checks the complete FleetView projection,
// target sorting, implicit targets after tilde decoding and pause state.
func TestObserveTrainsContract(t *testing.T) {
	f := startObserveL2Fixture(t)
	f.EnsureIntegTarget()

	for _, accept := range []string{
		"",
		"application/json",
		"*/*",
		observeL2AcceptMediaType,
		observeL2AcceptMediaType + "; version=1",
	} {
		opts := []observeL2RequestOption{}
		if accept != "" {
			opts = append(opts, observeL2WithAccept(accept))
		}
		resp := f.Get(f.A.Name, observeL2TrainsPath, opts...)
		requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
	}

	resp := f.Get(f.A.Name, observeL2TrainsPath, observeL2WithAccept(observeL2AcceptMediaType+"; version=1"))
	document := requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
	requireObserveViewsKeys(t, document, "FleetView", "schema", "targets")
	requireObserveNoProjectField(t, resp)
	entries := observeViewsArray(t, document, "targets")
	if len(entries) != 2 {
		t.Fatalf("observe l2: fleet targets = %#v, want 2 configured targets", entries)
	}

	mainEntry := observeViewsArrayObject(t, entries, 0, "fleet[0]")
	requireObserveViewsKeys(t, mainEntry, "fleet[0]", observeViewsFleetEntryKeys...)
	mainHead := f.TargetHead(f.A.Name, observeL2TargetMain)
	if observeViewsString(t, mainEntry, "target") != observeL2TargetMain ||
		observeViewsString(t, mainEntry, "source") != "configured" ||
		observeViewsString(t, mainEntry, "phase") != "idle" ||
		observeViewsInt(t, mainEntry, "cursor") != 0 ||
		observeViewsString(t, mainEntry, "head") != mainHead ||
		observeViewsString(t, mainEntry, "next_base") != mainHead ||
		observeViewsInt(t, mainEntry, "open_segments") != 0 ||
		observeViewsInt(t, mainEntry, "failed_segments") != 0 ||
		observeViewsBool(t, mainEntry, "broken") ||
		observeViewsBool(t, mainEntry, "paused") {
		t.Errorf("observe l2: main fleet entry = %v, want idle configured main at head %s", mainEntry, mainHead)
	}
	if observed := observeViewsTime(t, mainEntry, "observed_at"); !observed.Equal(f.H.Clock().Now().UTC()) {
		t.Errorf("observe l2: main observed_at = %v, want clock time %v", observed, f.H.Clock().Now().UTC())
	}

	releaseEntry := observeViewsArrayObject(t, entries, 1, "fleet[1]")
	requireObserveViewsKeys(t, releaseEntry, "fleet[1]", observeViewsFleetEntryKeys...)
	releaseHead := f.TargetHead(f.A.Name, observeL2TargetRelease)
	if observeViewsString(t, releaseEntry, "target") != observeL2TargetRelease ||
		observeViewsString(t, releaseEntry, "source") != "configured" ||
		observeViewsString(t, releaseEntry, "phase") != "idle" ||
		observeViewsString(t, releaseEntry, "head") != releaseHead ||
		observeViewsString(t, releaseEntry, "next_base") != releaseHead {
		t.Errorf("observe l2: release fleet entry = %v, want idle configured release at head %s", releaseEntry, releaseHead)
	}

	integResp := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetInteg))
	integDocument := requireObserveSuccessHeaders(t, integResp, observeL2TrainSchema)
	if !strings.Contains(integResp.URL, "integ~next") {
		t.Errorf("observe l2: tilde target request URL = %q, want integ~next", integResp.URL)
	}
	if observeViewsString(t, integDocument, "target") != observeL2TargetInteg ||
		observeViewsString(t, integDocument, "head") != f.TargetHead(f.A.Name, observeL2TargetInteg) {
		t.Errorf("observe l2: tilde train view target/head = %v/%v, want %q/%q",
			integDocument["target"], integDocument["head"], observeL2TargetInteg, f.TargetHead(f.A.Name, observeL2TargetInteg))
	}

	fleetWithImplicit := f.Get(f.A.Name, observeL2TrainsPath)
	implicitDoc := requireObserveSuccessHeaders(t, fleetWithImplicit, observeL2FleetSchema)
	implicitEntries := observeViewsArray(t, implicitDoc, "targets")
	if len(implicitEntries) != 3 {
		t.Fatalf("observe l2: fleet targets with implicit = %d, want 3", len(implicitEntries))
	}
	names := make([]string, 0, len(implicitEntries))
	for index := range implicitEntries {
		entry := observeViewsArrayObject(t, implicitEntries, index, "fleet")
		names = append(names, observeViewsString(t, entry, "target"))
	}
	if !slices.Equal(names, []string{observeL2TargetInteg, observeL2TargetMain, observeL2TargetRelease}) {
		t.Errorf("observe l2: fleet target order = %v, want sorted [integ/next main release]", names)
	}
	implicitEntry := observeViewsArrayObject(t, implicitEntries, 0, "fleet[0]")
	if observeViewsString(t, implicitEntry, "source") != "implicit" ||
		observeViewsString(t, implicitEntry, "phase") != "idle" ||
		observeViewsString(t, implicitEntry, "head") != f.TargetHead(f.A.Name, observeL2TargetInteg) {
		t.Errorf("observe l2: implicit fleet entry = %v, want implicit idle target", implicitEntry)
	}

	pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetRelease, "/pause"),
		map[string]any{"reason": "observe hold", "requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	pause.RequireOK(t)
	f.H.WaitTrainIdle()
	pausedFleet := f.Get(f.A.Name, observeL2TrainsPath)
	pausedDoc := requireObserveSuccessHeaders(t, pausedFleet, observeL2FleetSchema)
	pausedEntries := observeViewsArray(t, pausedDoc, "targets")
	if len(pausedEntries) != 3 {
		t.Fatalf("observe l2: paused fleet targets = %d, want 3", len(pausedEntries))
	}
	pausedRelease := observeViewsArrayObject(t, pausedEntries, 2, "fleet[2]")
	if observeViewsString(t, pausedRelease, "target") != observeL2TargetRelease ||
		observeViewsString(t, pausedRelease, "phase") != "paused" ||
		!observeViewsBool(t, pausedRelease, "paused") ||
		observeViewsBool(t, pausedRelease, "broken") {
		t.Errorf("observe l2: paused release entry = %v, want paused true phase paused", pausedRelease)
	}
	if pausedAt := observeViewsTime(t, pausedRelease, "observed_at"); !pausedAt.Equal(f.H.Clock().Now().UTC()) {
		t.Errorf("observe l2: paused release observed_at = %v, want unchanged clock time", pausedAt)
	}
}

// TestObserveTrainsPartialFailure checks that one failed configured target
// becomes a zero-valued phase=unknown entry while successful targets remain.
func TestObserveTrainsPartialFailure(t *testing.T) {
	f := startObserveL2Fixture(t,
		observeViewsTrainConfig(observeL2TargetMain, observeL2TargetMain, observeL2TargetRelease, "ghost"))

	resp := f.Get(f.A.Name, observeL2TrainsPath)
	document := requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
	requireObserveNoProjectField(t, resp)
	entries := observeViewsArray(t, document, "targets")
	if len(entries) != 3 {
		t.Fatalf("observe l2: partial fleet targets = %d, want 3", len(entries))
	}

	ghost := observeViewsArrayObject(t, entries, 0, "fleet[0]")
	requireObserveViewsKeys(t, ghost, "fleet[0]", observeViewsFleetEntryKeys...)
	if observeViewsString(t, ghost, "target") != "ghost" ||
		observeViewsString(t, ghost, "source") != "configured" ||
		observeViewsString(t, ghost, "phase") != "unknown" ||
		observeViewsInt(t, ghost, "cursor") != 0 ||
		observeViewsString(t, ghost, "head") != "" ||
		observeViewsString(t, ghost, "next_base") != "" ||
		observeViewsInt(t, ghost, "open_segments") != 0 ||
		observeViewsInt(t, ghost, "failed_segments") != 0 ||
		observeViewsBool(t, ghost, "broken") ||
		observeViewsBool(t, ghost, "paused") ||
		observeViewsString(t, ghost, "observed_at") != observeViewsZeroTime {
		t.Errorf("observe l2: failed fleet entry = %v, want zero-valued phase unknown entry", ghost)
	}

	mainEntry := observeViewsArrayObject(t, entries, 1, "fleet[1]")
	if observeViewsString(t, mainEntry, "target") != observeL2TargetMain ||
		observeViewsString(t, mainEntry, "phase") != "idle" ||
		observeViewsString(t, mainEntry, "head") != f.TargetHead(f.A.Name, observeL2TargetMain) {
		t.Errorf("observe l2: main fleet entry = %v, want healthy idle main", mainEntry)
	}
	releaseEntry := observeViewsArrayObject(t, entries, 2, "fleet[2]")
	if observeViewsString(t, releaseEntry, "target") != observeL2TargetRelease ||
		observeViewsString(t, releaseEntry, "phase") != "idle" ||
		observeViewsString(t, releaseEntry, "head") != f.TargetHead(f.A.Name, observeL2TargetRelease) {
		t.Errorf("observe l2: release fleet entry = %v, want healthy idle release", releaseEntry)
	}
	for _, forbidden := range []string{"not-found", "github", "cause", "detail"} {
		if strings.Contains(strings.ToLower(resp.Text()), forbidden) {
			t.Errorf("observe l2: partial failure body leaks %q: %s", forbidden, resp.Text())
		}
	}

	direct := f.Get(f.A.Name, observeL2TrainTargetPath("ghost"))
	requireObserveProblem(t, direct, http.StatusNotFound, apperr.NotFound)
}

// TestObserveTrainsAllFailed checks that a fleet whose configured targets all
// fail, and a fleet whose only configured target cannot be read, map to
// external-unavailable 502.
func TestObserveTrainsAllFailed(t *testing.T) {
	cases := []struct {
		name          string
		defaultTarget string
		allowed       []string
	}{
		{
			name:          "all targets fail",
			defaultTarget: "ghost",
			allowed:       []string{"ghost", "phantom"},
		},
		{
			name:          "only configured target fails",
			defaultTarget: "ghost",
			allowed:       []string{"ghost"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startObserveL2Harness(t, func(c *host.Config) {
				observeL2EnableConfig(c)
			}, observeViewsTrainConfig(tc.defaultTarget, tc.allowed...))
			h.Register(observeL2ProjectA, observeL2TargetMain)
			client := newObserveL2HTTP(t, h)

			resp := client.Get(observeL2ProjectA, observeL2TrainsPath)
			document := requireObserveProblem(t, resp, http.StatusBadGateway, apperr.ExternalUnavailable)
			if strings.TrimSpace(document.Detail) == "" {
				t.Error("observe l2: all-failed problem detail is empty, want safe text")
			}
			raw := strings.ToLower(resp.Text())
			for _, forbidden := range []string{"github", "ghost", "phantom", "not found"} {
				if strings.Contains(raw, forbidden) {
					t.Errorf("observe l2: all-failed problem leaks %q: %s", forbidden, resp.Text())
				}
			}
		})
	}
}

// TestObserveTrainContract checks the complete TrainView projection, cursor
// headers, segment fields, pause state and weak ETag behavior over HTTP.
func TestObserveTrainContract(t *testing.T) {
	f := startObserveL2Fixture(t)
	path := observeL2TrainTargetPath(observeL2TargetMain)

	idleResp := f.Get(f.A.Name, path, observeL2WithAccept(observeL2AcceptMediaType+"; version=1"))
	idle := requireObserveSuccessHeaders(t, idleResp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, idle)
	requireObserveNoProjectField(t, idleResp)
	mainHead := f.TargetHead(f.A.Name, observeL2TargetMain)
	if observeViewsString(t, idle, "target") != observeL2TargetMain ||
		observeViewsString(t, idle, "phase") != "idle" ||
		observeViewsString(t, idle, "head") != mainHead ||
		observeViewsString(t, idle, "next_base") != mainHead {
		t.Errorf("observe l2: idle train view = %v, want idle main at head %s", idle, mainHead)
	}
	if segments := observeViewsArray(t, idle, "segments"); len(segments) != 0 {
		t.Errorf("observe l2: idle train segments = %#v, want empty array", segments)
	}
	observeViewsNull(t, idle, "breakage")
	observeViewsNull(t, idle, "paused")
	requireObserveViewsHostedResource(t, observeViewsArray(t, idle, "resources"))
	idleCursor := observeViewsInt(t, idle, "cursor")
	requireObserveCursorHeader(t, idleResp, idleCursor)
	idleETag := observeL2ETagHeader(t, idleResp)
	if observed := observeViewsTime(t, idle, "observed_at"); !observed.Equal(f.H.Clock().Now().UTC()) {
		t.Errorf("observe l2: idle observed_at = %v, want clock time", observed)
	}

	branch := "train/main/observe-contract"
	head, base := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch, map[string]string{"contract.txt": "v1\n"})
	submit := f.Post(f.A.Name, "/api/v1/trains/submit", map[string]any{
		"target":       observeL2TargetMain,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          "observe-contract",
		"requested_by": "observe-l2",
	}, observeL2WithContentType("application/json"))
	submit.RequireOK(t)
	submitDoc := submit.JSON(t)
	segmentID := observeViewsInt(t, submitDoc, "segment_id")
	f.H.WaitTrainIdle()

	activeResp := f.Get(f.A.Name, path)
	active := requireObserveSuccessHeaders(t, activeResp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, active)
	requireObserveNoProjectField(t, activeResp)
	if observeViewsString(t, active, "phase") != "running" {
		t.Errorf("observe l2: active train phase = %v, want running", active["phase"])
	}
	segments := observeViewsArray(t, active, "segments")
	if len(segments) != 1 {
		t.Fatalf("observe l2: active train segments = %#v, want one", segments)
	}
	segment := observeViewsArrayObject(t, segments, 0, "segments[0]")
	requireObserveViewsKeys(t, segment, "segments[0]", observeViewsSegmentKeys...)
	if observeViewsInt(t, segment, "id") != segmentID ||
		observeViewsInt(t, segment, "position") != 1 ||
		observeViewsString(t, segment, "kind") != "segment" ||
		observeViewsString(t, segment, "branch") != branch ||
		observeViewsString(t, segment, "base") != base ||
		observeViewsString(t, segment, "head") != head ||
		observeViewsString(t, segment, "state") != "checking" ||
		observeViewsString(t, segment, "phase") != "checking" ||
		observeViewsString(t, segment, "tag") != "observe-contract" ||
		observeViewsString(t, segment, "requested_by") != "observe-l2" ||
		observeViewsInt(t, segment, "age_seconds") != 0 {
		t.Errorf("observe l2: checking segment = %v, want checking segment %d", segment, segmentID)
	}
	if _, storedPR, err := observabilityReadSegmentState(f.H, segmentID); err != nil || !storedPR.Valid || storedPR.Int64 <= 0 ||
		observeViewsInt(t, segment, "check_pr") != storedPR.Int64 {
		t.Errorf("observe l2: checking segment check_pr = %v, want stored pull request %v (err %v)", segment["check_pr"], storedPR, err)
	}
	acceptedAt := observeViewsTime(t, segment, "accepted_at")
	if acceptedAt.IsZero() {
		t.Error("observe l2: accepted segment accepted_at is zero")
	}
	blocker := observeViewsObject(t, segment["blocker"], "segment blocker")
	requireObserveViewsKeys(t, blocker, "blocker", observeViewsBlockerKeys...)
	if observeViewsString(t, blocker, "reason") != "waiting_for_check" {
		t.Errorf("observe l2: checking blocker reason = %v, want waiting_for_check", blocker["reason"])
	}
	if detail := observeViewsString(t, blocker, "detail"); detail != "required checks pending" {
		t.Errorf("observe l2: checking blocker detail = %q, want required checks pending", detail)
	}
	observeViewsNull(t, segment, "failure")
	requireObserveViewsHostedResource(t, observeViewsArray(t, active, "resources"))

	activeCursor := observeViewsInt(t, active, "cursor")
	if activeCursor <= idleCursor {
		t.Errorf("observe l2: cursor after submit = %d, want > %d", activeCursor, idleCursor)
	}
	requireObserveCursorHeader(t, activeResp, activeCursor)
	activeETag := observeL2ETagHeader(t, activeResp)
	if activeETag == idleETag {
		t.Errorf("observe l2: ETag after submit = %q, want different from idle ETag", activeETag)
	}

	f.Advance(7 * time.Second)
	agedResp := f.Get(f.A.Name, path)
	aged := requireObserveSuccessHeaders(t, agedResp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, aged)
	agedSegment := observeViewsArrayObject(t, observeViewsArray(t, aged, "segments"), 0, "aged segments[0]")
	if got := observeViewsInt(t, agedSegment, "age_seconds"); got != 7 {
		t.Errorf("observe l2: age_seconds after 7s = %d, want 7", got)
	}
	if got := observeL2ETagHeader(t, agedResp); got != activeETag {
		t.Errorf("observe l2: ETag after age-only change = %q, want %q", got, activeETag)
	}
	requireObserveCursorHeader(t, agedResp, activeCursor)

	notModified := f.Get(f.A.Name, path, observeL2WithIfNoneMatch(activeETag))
	etag304, cursor304 := requireObserveNotModifiedHeaders(t, notModified)
	if etag304 != activeETag || cursor304 != activeCursor {
		t.Errorf("observe l2: 304 headers = etag %q cursor %d, want %q/%d",
			etag304, cursor304, activeETag, activeCursor)
	}

	pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/pause"),
		map[string]any{"reason": "observe contract", "requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	pause.RequireOK(t)
	f.H.WaitTrainIdle()

	pausedResp := f.Get(f.A.Name, path)
	paused := requireObserveSuccessHeaders(t, pausedResp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, paused)
	requireObserveNoProjectField(t, pausedResp)
	if observeViewsString(t, paused, "phase") != "paused" {
		t.Errorf("observe l2: paused train phase = %v, want paused", paused["phase"])
	}
	pausedObject := observeViewsObject(t, paused["paused"], "paused")
	requireObserveViewsKeys(t, pausedObject, "paused", observeViewsPausedKeys...)
	if got := observeViewsString(t, pausedObject, "reason"); got != "observe contract" {
		t.Errorf("observe l2: paused reason = %q, want observe contract", got)
	}
	if since := observeViewsTime(t, pausedObject, "since"); since.IsZero() || since.After(f.H.Clock().Now().UTC()) {
		t.Errorf("observe l2: paused since = %v, want between accepted_at and now", since)
	}
	observeViewsNull(t, paused, "breakage")
	pausedSegment := observeViewsArrayObject(t, observeViewsArray(t, paused, "segments"), 0, "paused segments[0]")
	pausedBlocker := observeViewsObject(t, pausedSegment["blocker"], "paused segment blocker")
	if observeViewsString(t, pausedBlocker, "reason") != "paused" {
		t.Errorf("observe l2: paused segment blocker = %v, want paused", pausedBlocker)
	}
	if detail, ok := pausedBlocker["detail"].(string); !ok || !strings.Contains(detail, "observe contract") {
		t.Errorf("observe l2: paused segment blocker detail = %#v, want observe contract detail", pausedBlocker["detail"])
	}
	pausedETag := observeL2ETagHeader(t, pausedResp)
	if pausedETag == activeETag {
		t.Errorf("observe l2: ETag after content change = %q, want different from %q", pausedETag, activeETag)
	}
	stale := f.Get(f.A.Name, path, observeL2WithIfNoneMatch(activeETag))
	stale.RequireOK(t)
	if got := observeL2ETagHeader(t, stale); got != pausedETag {
		t.Errorf("observe l2: stale conditional ETag = %q, want %q", got, pausedETag)
	}

	resume := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/resume"),
		map[string]any{"requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	resume.RequireOK(t)
	f.H.WaitTrainIdle()

	resumedResp := f.Get(f.A.Name, path)
	resumed := requireObserveSuccessHeaders(t, resumedResp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, resumed)
	if observeViewsString(t, resumed, "phase") != "running" {
		t.Errorf("observe l2: resumed phase = %v, want running", resumed["phase"])
	}
	observeViewsNull(t, resumed, "paused")
	if got := observeL2ETagHeader(t, resumedResp); got == pausedETag {
		t.Errorf("observe l2: resumed ETag = %q, want different from paused ETag", got)
	}
}

func requireObserveKeysForTrainView(t testing.TB, document map[string]any) {
	t.Helper()
	requireObserveViewsKeys(t, document, "TrainView", observeViewsTrainViewKeys...)
}

// TestObserveTrainBreakageView checks the open breakage projection and the
// paused-over-broken phase priority in both train and fleet views.
func TestObserveTrainBreakageView(t *testing.T) {
	f := startObserveL2Fixture(t)
	mainHead := f.TargetHead(f.A.Name, observeL2TargetMain)
	f.H.GitHub().SetProtection(f.A.Name, observeL2TargetMain, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.H.GitHub().SetChecks(f.A.Name, mainHead, fakegithub.CheckRun{
		ID:           9001,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: 9101,
	})
	f.SyncTarget(f.A.Name, observeL2TargetMain)

	resp := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain))
	document := requireObserveSuccessHeaders(t, resp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, document)
	requireObserveNoProjectField(t, resp)
	if observeViewsString(t, document, "phase") != "broken" {
		t.Fatalf("observe l2: broken train phase = %v, want broken; body %s",
			document["phase"], strings.TrimSpace(resp.Text()))
	}
	breakage := observeViewsObject(t, document["breakage"], "breakage")
	requireObserveViewsKeys(t, breakage, "breakage", observeViewsBreakageKeys...)
	since := observeViewsTime(t, breakage, "since")
	if since.IsZero() || since.After(f.H.Clock().Now().UTC()) {
		t.Errorf("observe l2: breakage since = %v, want at or before now", since)
	}
	failing, ok := breakage["failing"].([]any)
	if !ok || len(failing) == 0 {
		t.Errorf("observe l2: breakage failing = %#v, want non-empty array", breakage["failing"])
	}
	observeViewsNull(t, breakage, "last_passed")
	observeViewsNull(t, document, "paused")

	fleetResp := f.Get(f.A.Name, observeL2TrainsPath)
	fleet := requireObserveSuccessHeaders(t, fleetResp, observeL2FleetSchema)
	entries := observeViewsArray(t, fleet, "targets")
	mainEntry := observeViewsArrayObject(t, entries, 0, "fleet[0]")
	if observeViewsString(t, mainEntry, "target") != observeL2TargetMain ||
		observeViewsString(t, mainEntry, "phase") != "broken" ||
		!observeViewsBool(t, mainEntry, "broken") ||
		observeViewsBool(t, mainEntry, "paused") {
		t.Errorf("observe l2: broken fleet entry = %v, want broken main", mainEntry)
	}

	pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/pause"),
		map[string]any{"reason": "pause broken", "requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	pause.RequireOK(t)
	f.H.WaitTrainIdle()
	pausedResp := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain))
	paused := requireObserveSuccessHeaders(t, pausedResp, observeL2TrainSchema)
	if observeViewsString(t, paused, "phase") != "paused" || paused["breakage"] == nil || paused["paused"] == nil {
		t.Errorf("observe l2: paused-over-broken view phase=%v breakage=%v paused=%v, want paused with breakage and pause",
			paused["phase"], paused["breakage"], paused["paused"])
	}
}

// TestObserveTrainETag checks weak ETag format, conditional request variants
// and the 304 header set.
func TestObserveTrainETag(t *testing.T) {
	f := startObserveL2Fixture(t)
	path := observeL2TrainTargetPath(observeL2TargetMain)
	first := f.Get(f.A.Name, path)
	requireObserveSuccessHeaders(t, first, observeL2TrainSchema)
	etag := observeL2ETagHeader(t, first)
	if len(etag) != len(`W/"`)+64+1 {
		t.Errorf("observe l2: ETag = %q, want weak 64-hex ETag", etag)
	}
	cursor := observeL2CursorHeader(t, first)
	weakBody := strings.TrimPrefix(etag, "W/")

	for _, condition := range []string{etag, weakBody, "w/" + weakBody, `"other", ` + etag, "*"} {
		resp := f.Get(f.A.Name, path, observeL2WithIfNoneMatch(condition))
		gotETag, gotCursor := requireObserveNotModifiedHeaders(t, resp)
		if gotETag != etag || gotCursor != cursor {
			t.Errorf("observe l2: If-None-Match %q returned etag %q cursor %d, want %q/%d",
				condition, gotETag, gotCursor, etag, cursor)
		}
		if got := resp.Header.Get("Content-Type"); got != "" {
			t.Errorf("observe l2: 304 Content-Type = %q, want absent", got)
		}
	}
	mismatch := f.Get(f.A.Name, path, observeL2WithIfNoneMatch(`"other"`))
	mismatch.RequireOK(t)
	_ = requireObserveSuccessHeaders(t, mismatch, observeL2TrainSchema)
}

// TestObserveViewsTwoProjectIsolation checks that project-scoped fleet and
// train views share target names without leaking state across projects.
func TestObserveViewsTwoProjectIsolation(t *testing.T) {
	f := startObserveL2TwoProjectFixture(t)
	pause := f.Post(f.B.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/pause"),
		map[string]any{"reason": "project B hold", "requested_by": "observe-l2"},
		observeL2WithContentType("application/json"))
	pause.RequireOK(t)
	f.H.WaitTrainIdle()

	fleetA := f.Get(f.A.Name, observeL2TrainsPath)
	docA := requireObserveSuccessHeaders(t, fleetA, observeL2FleetSchema)
	requireObserveNoProjectField(t, fleetA)
	requireObserveIsolated(t, fleetA, f.B)
	entriesA := observeViewsArray(t, docA, "targets")
	if len(entriesA) != 2 {
		t.Fatalf("observe l2: project A fleet targets = %d, want 2", len(entriesA))
	}
	mainA := observeViewsArrayObject(t, entriesA, 0, "fleetA[0]")
	if observeViewsString(t, mainA, "target") != observeL2TargetMain ||
		observeViewsString(t, mainA, "phase") != "idle" ||
		observeViewsBool(t, mainA, "paused") ||
		observeViewsString(t, mainA, "head") != f.TargetHead(f.A.Name, observeL2TargetMain) {
		t.Errorf("observe l2: project A main fleet entry = %v, want idle A main", mainA)
	}

	fleetB := f.Get(f.B.Name, observeL2TrainsPath)
	docB := requireObserveSuccessHeaders(t, fleetB, observeL2FleetSchema)
	requireObserveNoProjectField(t, fleetB)
	requireObserveIsolated(t, fleetB, f.A)
	entriesB := observeViewsArray(t, docB, "targets")
	if len(entriesB) != 2 {
		t.Fatalf("observe l2: project B fleet targets = %d, want 2", len(entriesB))
	}
	mainB := observeViewsArrayObject(t, entriesB, 0, "fleetB[0]")
	if observeViewsString(t, mainB, "target") != observeL2TargetMain ||
		observeViewsString(t, mainB, "phase") != "paused" ||
		!observeViewsBool(t, mainB, "paused") ||
		observeViewsString(t, mainB, "head") != f.TargetHead(f.B.Name, observeL2TargetMain) {
		t.Errorf("observe l2: project B main fleet entry = %v, want paused B main", mainB)
	}

	trainA := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain))
	viewA := requireObserveSuccessHeaders(t, trainA, observeL2TrainSchema)
	requireObserveNoProjectField(t, trainA)
	requireObserveIsolated(t, trainA, f.B)
	if observeViewsString(t, viewA, "phase") != "idle" ||
		observeViewsString(t, viewA, "head") != f.TargetHead(f.A.Name, observeL2TargetMain) {
		t.Errorf("observe l2: project A train view = %v, want idle A main", viewA)
	}
	observeViewsNull(t, viewA, "paused")

	trainB := f.Get(f.B.Name, observeL2TrainTargetPath(observeL2TargetMain))
	viewB := requireObserveSuccessHeaders(t, trainB, observeL2TrainSchema)
	requireObserveNoProjectField(t, trainB)
	requireObserveIsolated(t, trainB, f.A)
	if observeViewsString(t, viewB, "phase") != "paused" ||
		observeViewsString(t, viewB, "head") != f.TargetHead(f.B.Name, observeL2TargetMain) {
		t.Errorf("observe l2: project B train view = %v, want paused B main", viewB)
	}
	pausedB := observeViewsObject(t, viewB["paused"], "project B paused")
	if observeViewsString(t, pausedB, "reason") != "project B hold" {
		t.Errorf("observe l2: project B paused reason = %v, want project B hold", pausedB["reason"])
	}
	if observeL2ETagHeader(t, trainA) == observeL2ETagHeader(t, trainB) {
		t.Error("observe l2: project A and B train views share an ETag")
	}
}

// TestObserveTrainsValidation checks explicit project, unknown project, Accept
// version, target decoding and apperr error shapes for fleet and train views.
func TestObserveTrainsValidation(t *testing.T) {
	f := startObserveL2Fixture(t)
	cases := []struct {
		name       string
		project    string
		path       string
		opts       []observeL2RequestOption
		wantStatus int
		wantCode   apperr.Code
	}{
		{
			name:       "fleet missing project",
			path:       observeL2TrainsPath,
			opts:       []observeL2RequestOption{observeL2WithoutProject()},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "fleet empty project",
			project:    observeL2ProjectA,
			path:       observeL2TrainsPath,
			opts:       []observeL2RequestOption{observeL2WithProject("")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "fleet malformed project",
			project:    "bad",
			path:       observeL2TrainsPath,
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "fleet unknown project",
			project:    "example/missing",
			path:       observeL2TrainsPath,
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.UnknownProject,
		},
		{
			name:       "train missing project",
			path:       observeL2TrainTargetPath(observeL2TargetMain),
			opts:       []observeL2RequestOption{observeL2WithoutProject()},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "train unknown project",
			project:    "example/missing",
			path:       observeL2TrainTargetPath(observeL2TargetMain),
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.UnknownProject,
		},
		{
			name:       "fleet unsupported accept version",
			project:    observeL2ProjectA,
			path:       observeL2TrainsPath,
			opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "train unsupported accept version",
			project:    observeL2ProjectA,
			path:       observeL2TrainTargetPath(observeL2TargetMain),
			opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "train disallowed target",
			project:    observeL2ProjectA,
			path:       observeL2TrainTargetPath("other"),
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "train missing allowed tilde target",
			project:    observeL2ProjectA,
			path:       observeL2TrainTargetPath("integ/missing"),
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.NotFound,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.Get(tc.project, tc.path, tc.opts...)
			document := requireObserveProblem(t, resp, tc.wantStatus, tc.wantCode)
			if document.Status != tc.wantStatus || document.Type != apperr.ProblemType(tc.wantCode) {
				t.Errorf("observe l2: problem = %+v, want status %d type %s",
					document, tc.wantStatus, apperr.ProblemType(tc.wantCode))
			}
		})
	}
}
