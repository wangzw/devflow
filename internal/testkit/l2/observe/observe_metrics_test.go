package observe

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

func startObserveMetricsFixture(t *testing.T, configure func(*host.Config), opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2FixtureWithConfig(t, func(c *host.Config) {
		observeL2EnableConfig(c)
		c.Observe.Metrics = true
		if configure != nil {
			configure(c)
		}
	}, opts...)
}

func startObserveMetricsTwoProjectFixture(t *testing.T, configure func(*host.Config), opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2TwoProjectFixtureWithConfig(t, func(c *host.Config) {
		observeL2EnableConfig(c)
		c.Observe.Metrics = true
		if configure != nil {
			configure(c)
		}
	}, opts...)
}

func requireObserveMetricsTargetExcludes(t testing.TB, doc *observeMetricsDocument, target string) {
	t.Helper()
	for _, family := range doc.Families {
		for _, sample := range family.Samples {
			if sample.Labels["target"] == target {
				t.Errorf("observe l2: metric %q emitted filtered target %q: %q", family.Name, target, sample.Line)
			}
		}
	}
}

// TestObserveMetricsEndpointContract checks the enabled metrics endpoint: the
// Prometheus media type and success headers, optional project and target
// filters, all-projects collection, empty bodies, partial and all-target
// failures, collection timeouts, the default-off and metrics-off surface, and
// the absence of an ops /metrics endpoint.
func TestObserveMetricsEndpointContract(t *testing.T) {
	t.Run("prometheus_text_and_headers", func(t *testing.T) {
		f := startObserveMetricsFixture(t, nil)
		resp := observeMetricsGet(t, f.HTTP, observeL2WithoutProject())
		doc := requireObserveMetricsSuccess(t, resp)
		requireObserveMetricsCatalogOnly(t, doc)
		requireObserveMetricsSorted(t, doc)

		if _, ok := doc.ByName["devflow_queue_depth"]; !ok {
			t.Fatalf("observe l2: metrics output lacks devflow_queue_depth: %s", doc.Body)
		}
		for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
			labels := map[string]string{"project": f.A.Name, "target": target}
			for _, name := range []string{
				"devflow_queue_depth",
				"devflow_target_broken",
				"devflow_target_paused",
				"devflow_last_observed_timestamp_seconds",
				"devflow_landed_30d",
				"devflow_retries_30d",
				"devflow_urgent_inserts_30d",
			} {
				requireObserveMetricsLabels(t, doc.scalar(t, name, labels), labels)
			}
			for _, state := range []string{"accepted", "checking", "passed", "failed"} {
				stateLabels := map[string]string{"project": f.A.Name, "target": target, "state": state}
				requireObserveMetricsLabels(t, doc.scalar(t, "devflow_open_segments", stateLabels), stateLabels)
				requireObserveMetricsLabels(t, doc.scalar(t, "devflow_oldest_segment_age_seconds", stateLabels), stateLabels)
			}
			for _, reason := range []string{
				"failure_pending", "branch_protected", "breakage", "paused",
				"resources", "predecessor_not_landed", "waiting_for_check", "none",
			} {
				reasonLabels := map[string]string{"project": f.A.Name, "target": target, "reason": reason}
				requireObserveMetricsLabels(t, doc.scalar(t, "devflow_blocked_segments", reasonLabels), reasonLabels)
			}
			for _, result := range []string{"passed", "failed", "other"} {
				resultLabels := map[string]string{"project": f.A.Name, "target": target, "result": result}
				requireObserveMetricsLabels(t, doc.scalar(t, "devflow_check_runs_30d", resultLabels), resultLabels)
			}
		}
		projects := observeMetricsProjectLabels(doc)
		if _, ok := projects[f.A.Name]; !ok || len(projects) != 1 {
			t.Errorf("observe l2: all-projects metric labels = %v, want only %q", projects, f.A.Name)
		}

		explicit := observeMetricsGet(t, f.HTTP,
			observeL2WithProject(f.A.Name),
			observeL2WithAccept(observeL2AcceptMediaType+"; version=1"))
		explicitDoc := requireObserveMetricsSuccess(t, explicit)
		requireObserveMetricsCatalogOnly(t, explicitDoc)
		requireObserveMetricsSorted(t, explicitDoc)
		for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
			allDepth := doc.scalar(t, "devflow_queue_depth", map[string]string{"project": f.A.Name, "target": target})
			explicitDepth := explicitDoc.scalar(t, "devflow_queue_depth", map[string]string{"project": f.A.Name, "target": target})
			if allDepth.Value != explicitDepth.Value {
				t.Errorf("observe l2: queue depth for %s = %v (all projects) vs %v (explicit), want equal",
					target, allDepth.Value, explicitDepth.Value)
			}
		}
	})

	t.Run("project_and_target_filters", func(t *testing.T) {
		f := startObserveMetricsTwoProjectFixture(t, nil)

		all := observeMetricsGet(t, f.HTTP, observeL2WithoutProject())
		allDoc := requireObserveMetricsSuccess(t, all)
		requireObserveMetricsCatalogOnly(t, allDoc)
		requireObserveMetricsSorted(t, allDoc)
		projects := observeMetricsProjectLabels(allDoc)
		for _, project := range []string{f.A.Name, f.B.Name} {
			if _, ok := projects[project]; !ok {
				t.Errorf("observe l2: all-projects output lacks project %q: %v", project, projects)
			}
		}
		queueSamples := allDoc.findScalars("devflow_queue_depth", nil)
		if len(queueSamples) != 4 {
			t.Errorf("observe l2: all-projects devflow_queue_depth samples = %d, want 4 (2 projects x 2 targets)", len(queueSamples))
		}

		filtered := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
		filteredDoc := requireObserveMetricsSuccess(t, filtered)
		requireObserveMetricsCatalogOnly(t, filteredDoc)
		filteredProjects := observeMetricsProjectLabels(filteredDoc)
		if len(filteredProjects) != 1 {
			t.Errorf("observe l2: project-filtered labels = %v, want only %q", filteredProjects, f.A.Name)
		}
		if _, ok := filteredProjects[f.A.Name]; !ok {
			t.Errorf("observe l2: project-filtered labels = %v, want %q", filteredProjects, f.A.Name)
		}
		for _, sample := range filteredDoc.findScalars("devflow_queue_depth", nil) {
			if sample.Labels["project"] != f.A.Name {
				t.Errorf("observe l2: project-filtered queue depth leaked %q: %q", sample.Labels["project"], sample.Line)
			}
		}

		targetFiltered := observeMetricsGet(t, f.HTTP,
			observeL2WithProject(f.A.Name),
			observeL2WithQuery("target", observeL2TargetMain))
		targetDoc := requireObserveMetricsSuccess(t, targetFiltered)
		requireObserveMetricsCatalogOnly(t, targetDoc)
		requireObserveMetricsSorted(t, targetDoc)
		requireObserveMetricsTargetExcludes(t, targetDoc, observeL2TargetRelease)
		mainDepth := targetDoc.scalar(t, "devflow_queue_depth", map[string]string{
			"project": f.A.Name, "target": observeL2TargetMain,
		})
		requireObserveMetricsFloat(t, mainDepth, 0)

		bTarget := observeMetricsGet(t, f.HTTP,
			observeL2WithProject(f.B.Name),
			observeL2WithQuery("target", observeL2TargetRelease))
		bDoc := requireObserveMetricsSuccess(t, bTarget)
		requireObserveMetricsCatalogOnly(t, bDoc)
		requireObserveMetricsTargetExcludes(t, bDoc, observeL2TargetMain)
		if samples := bDoc.findScalars("devflow_queue_depth", nil); len(samples) != 1 ||
			samples[0].Labels["project"] != f.B.Name || samples[0].Labels["target"] != observeL2TargetRelease {
			t.Errorf("observe l2: B release queue depth = %v, want one sample", samples)
		}

		validation := []struct {
			name       string
			project    string
			opts       []observeL2RequestOption
			wantStatus int
			wantCode   apperr.Code
		}{
			{
				name:       "malformed project",
				project:    "not-a-project",
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "unknown project",
				project:    "example/missing",
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.UnknownProject,
			},
			{
				name:       "disallowed target",
				project:    f.A.Name,
				opts:       []observeL2RequestOption{observeL2WithQuery("target", "feature/x")},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "unregistered allowed target",
				project:    f.A.Name,
				opts:       []observeL2RequestOption{observeL2WithQuery("target", observeL2TargetInteg)},
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.NotFound,
			},
			{
				name:       "unsupported accept version",
				project:    f.A.Name,
				opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
		}
		for _, tc := range validation {
			t.Run(tc.name, func(t *testing.T) {
				opts := append([]observeL2RequestOption{observeL2WithProject(tc.project)}, tc.opts...)
				resp := observeMetricsGet(t, f.HTTP, opts...)
				requireObserveProblem(t, resp, tc.wantStatus, tc.wantCode)
			})
		}
	})

	t.Run("empty_when_no_projects", func(t *testing.T) {
		h := startObserveL2Harness(t, observeMetricsEnableConfig)
		client := newObserveL2HTTP(t, h)
		resp := observeMetricsGet(t, client, observeL2WithoutProject())
		doc := requireObserveMetricsSuccess(t, resp)
		if len(resp.Body) != 0 || len(doc.Families) != 0 {
			t.Errorf("observe l2: no-project metrics body = %q, want empty 200", resp.Text())
		}
	})

	t.Run("partial_failure", func(t *testing.T) {
		f := startObserveMetricsFixture(t, nil,
			observeViewsTrainConfig(observeL2TargetMain, observeL2TargetMain, observeL2TargetRelease, "ghost"))
		resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
		doc := requireObserveMetricsSuccess(t, resp)
		requireObserveMetricsCatalogOnly(t, doc)
		requireObserveMetricsSorted(t, doc)
		requireObserveMetricsTargetExcludes(t, doc, "ghost")
		for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
			depth := doc.scalar(t, "devflow_queue_depth", map[string]string{
				"project": f.A.Name, "target": target,
			})
			requireObserveMetricsFloat(t, depth, 0)
		}
	})

	t.Run("all_failed_502", func(t *testing.T) {
		h := startObserveL2Harness(t, func(c *host.Config) {
			observeL2EnableConfig(c)
			c.Observe.Metrics = true
		}, observeViewsTrainConfig("ghost", "ghost", "phantom"))
		h.Register(observeL2ProjectA, observeL2TargetMain)
		client := newObserveL2HTTP(t, h)

		for _, opts := range [][]observeL2RequestOption{
			{observeL2WithoutProject()},
			{observeL2WithProject(observeL2ProjectA)},
		} {
			resp := observeMetricsGet(t, client, opts...)
			document := requireObserveProblem(t, resp, http.StatusBadGateway, apperr.ExternalUnavailable)
			if strings.TrimSpace(document.Detail) == "" {
				t.Error("observe l2: all-failed metrics detail is empty, want safe text")
			}
			lower := strings.ToLower(resp.Text())
			for _, forbidden := range []string{"github", "ghost", "phantom", "not found", "bearer ", "token=", "access_token", "authorization"} {
				if strings.Contains(lower, forbidden) {
					t.Errorf("observe l2: all-failed metrics problem leaks %q: %s", forbidden, resp.Text())
				}
			}
		}
	})

	t.Run("timeout_502", func(t *testing.T) {
		f := startObserveMetricsFixture(t, func(c *host.Config) {
			c.Observe.MetricsTimeout = time.Nanosecond
		})
		resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
		requireObserveProblem(t, resp, http.StatusBadGateway, apperr.ExternalUnavailable)
		lower := strings.ToLower(resp.Text())
		for _, forbidden := range []string{"bearer ", "token=", "access_token", "github", "example/app"} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("observe l2: timeout metrics problem leaks %q: %s", forbidden, resp.Text())
			}
		}
	})

	t.Run("baseline_off", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		h := startObserveL2DefaultOffHarness(t, testkit.WithManualReader(reader))
		h.Register(observeL2ProjectA, observeL2TargetMain)
		client := newObserveL2HTTP(t, h)
		cfg := h.Config()
		if cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("observe l2: baseline-off Harness observe = enabled %v metrics %v, want false/false",
				cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
		for _, opts := range [][]observeL2RequestOption{
			{observeL2WithoutProject()},
			{observeL2WithProject(observeL2ProjectA)},
		} {
			observeMetricsGet(t, client, opts...).RequireStatus(t, http.StatusNotFound)
		}
		requireObserveMetricsNoOTel(t, h)
	})

	t.Run("metrics_off", func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		f := startObserveL2Fixture(t, testkit.WithManualReader(reader))
		offCfg := f.H.Config()
		if !offCfg.Observe.Enabled || offCfg.Observe.Metrics {
			t.Fatalf("observe l2: metrics-off observe config = enabled %v metrics %v, want true/false",
				offCfg.Observe.Enabled, offCfg.Observe.Metrics)
		}
		f.Get(f.A.Name, observeL2TrainsPath).RequireOK(t)
		for _, opts := range [][]observeL2RequestOption{
			{observeL2WithoutProject()},
			{observeL2WithProject(f.A.Name)},
		} {
			observeMetricsGet(t, f.HTTP, opts...).RequireStatus(t, http.StatusNotFound)
		}
		requireObserveMetricsNoOTel(t, f.H)
	})

	t.Run("no_ops_metrics", func(t *testing.T) {
		f := startObserveMetricsFixture(t, nil)
		resp := f.HTTP.MustDo(t, http.MethodGet, "", "/metrics", nil, observeL2WithoutProject())
		if got := resp.Header.Get(observeL2HeaderSchema); got != "" {
			t.Errorf("observe l2: ops /metrics carries %s = %q, want absent", observeL2HeaderSchema, got)
		}
		if resp.Status == http.StatusOK {
			if strings.Contains(resp.Text(), "devflow_") {
				t.Errorf("observe l2: ops /metrics exposes devflow metrics: %s", strings.TrimSpace(resp.Text()))
			}
		}
		if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, observeMetricsMediaType) {
			t.Errorf("observe l2: ops /metrics serves Prometheus metrics media type %q", ct)
		}
	})
}

func requireObserveMetricsNoOTel(t testing.TB, h *testkit.Harness) {
	t.Helper()
	for name, metric := range h.CollectMetrics() {
		if strings.HasPrefix(name, "devflow_") || strings.Contains(strings.ToLower(name), "observe") {
			t.Errorf("observe l2: disabled observe host exported OTel metric %q (%+v)", name, metric)
		}
	}
}

// TestObserveMetricsPrometheusFormat checks HELP/TYPE rendering, sorted
// families, sorted label keys, sorted series, escaped label values, histogram
// bucket ordering with +Inf and deterministic output.
func TestObserveMetricsPrometheusFormat(t *testing.T) {
	f := startObserveMetricsTwoProjectFixture(t, nil)
	weirdType := "bad\"type\\path\nline"
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{{
		Type: weirdType,
		At:   f.H.Clock().Now().UTC(),
		Payload: map[string]any{
			"schema_version": 2,
			"segment_id":     901,
		},
	}})
	changes := f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"),
		observeL2WithQuery("wait", "0"))
	requireObserveSuccessHeaders(t, changes, observeL2ChangesSchema)

	resp := observeMetricsGet(t, f.HTTP, observeL2WithProject(f.A.Name))
	doc := requireObserveMetricsSuccess(t, resp)
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)

	incompatible := doc.scalar(t, "devflow_observe_schema_incompatible_total", map[string]string{
		"project":    f.A.Name,
		"target":     observeL2TargetMain,
		"event_type": weirdType,
	})
	requireObserveMetricsFloat(t, incompatible, 1)
	const rawEscapedLabel = `event_type="bad\"type\\path\nline"`
	if !strings.Contains(doc.Body, rawEscapedLabel) {
		t.Errorf("observe l2: Prometheus body lacks escaped label %s:\n%s", rawEscapedLabel, doc.Body)
	}
	if got := doc.scalar(t, "devflow_observe_requests_total", map[string]string{
		"project":   f.A.Name,
		"operation": "observe.changes",
		"status":    "200",
	}); got.Value < 1 {
		t.Errorf("observe l2: observe.changes counter = %v, want >= 1", got.Value)
	}

	firstAll := observeMetricsGet(t, f.HTTP, observeL2WithoutProject())
	firstDoc := requireObserveMetricsSuccess(t, firstAll)
	requireObserveMetricsCatalogOnly(t, firstDoc)
	requireObserveMetricsSorted(t, firstDoc)
	secondAll := observeMetricsGet(t, f.HTTP, observeL2WithoutProject())
	secondDoc := requireObserveMetricsSuccess(t, secondAll)
	if got, want := observeMetricsStableBody(t, secondDoc), observeMetricsStableBody(t, firstDoc); got != want {
		t.Errorf("observe l2: all-projects Prometheus output is not deterministic\n--- first ---\n%s--- second ---\n%s",
			want, got)
	}
	if bytes.Equal([]byte(firstDoc.Body), []byte{}) {
		t.Fatal("observe l2: all-projects Prometheus output is empty")
	}
	shortBounds := []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}
	histogram := firstDoc.histogram(t, "devflow_check_wait_seconds", map[string]string{
		"project": f.A.Name, "target": observeL2TargetMain, "kind": "segment",
	})
	if len(histogram.Bounds) != len(shortBounds) {
		t.Fatalf("observe l2: devflow_check_wait_seconds bounds = %v, want %v", histogram.Bounds, shortBounds)
	}
	for index, bound := range shortBounds {
		if histogram.Bounds[index] != bound {
			t.Errorf("observe l2: devflow_check_wait_seconds bound[%d] = %v, want %v",
				index, histogram.Bounds[index], bound)
		}
	}
	if histogram.Count != 0 || histogram.Sum != 0 {
		t.Errorf("observe l2: empty check wait histogram count/sum = %d/%v, want 0/0", histogram.Count, histogram.Sum)
	}
}

// TestObserveMetricsProjectLabel checks that observe middleware, counters and
// OTel only retain canonical registered project labels and skip ghost,
// malformed or unregistered projects.
func TestObserveMetricsProjectLabel(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	f := startObserveMetricsTwoProjectFixture(t, nil, testkit.WithManualReader(reader))

	ghostRequests := []struct {
		path string
		opts []observeL2RequestOption
	}{
		{path: observeL2TrainsPath},
		{path: observeL2ReportPath},
		{
			path: observeL2ChangesTargetPath(observeL2TargetMain),
			opts: []observeL2RequestOption{observeL2WithQuery("cursor", "0"), observeL2WithQuery("wait", "0")},
		},
		{path: observeL2MetricsPath},
	}
	for _, project := range []string{"ghost/one", "GHOST/TWO", "ghost/three", "ghost/four"} {
		for _, request := range ghostRequests {
			f.Get(project, request.path, request.opts...).RequireStatus(t, http.StatusNotFound)
		}
	}
	f.Get("bad", observeL2TrainsPath).RequireStatus(t, http.StatusBadRequest)

	canonical := strings.ToUpper(f.A.Name)
	if canonical == f.A.Name {
		t.Fatalf("observe l2: fixture project %q is not lowercase", f.A.Name)
	}
	f.Get(canonical, observeL2TrainsPath).RequireOK(t)
	f.Get(canonical, observeL2TrainTargetPath("integ/missing")).RequireStatus(t, http.StatusNotFound)
	f.Get(canonical, observeL2TrainsPath,
		observeL2WithAccept(observeL2AcceptMediaType+"; version=2")).RequireStatus(t, http.StatusBadRequest)

	now := f.H.Clock().Now().UTC()
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "segment_accepted", At: now.Add(-2 * time.Minute),
			Payload: map[string]any{"schema_version": 1, "segment_id": 701, "kind": "segment"},
		},
		{
			Type: "run_finished", At: now.Add(-time.Minute),
			Payload: map[string]any{"schema_version": 2, "segment_id": 701},
		},
	})
	changes := f.Get(canonical, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "0"), observeL2WithQuery("wait", "0"))
	requireObserveSuccessHeaders(t, changes, observeL2ChangesSchema)

	doc := requireObserveMetricsSuccess(t, observeMetricsGet(t, f.HTTP, observeL2WithoutProject()))
	requireObserveMetricsCatalogOnly(t, doc)
	requireObserveMetricsSorted(t, doc)
	allowed := map[string]bool{f.A.Name: true, f.B.Name: true}
	for _, family := range doc.Families {
		for _, sample := range family.Samples {
			project, ok := sample.Labels["project"]
			if ok && !allowed[project] {
				t.Errorf("observe l2: Prometheus sample has non-canonical project %q: %q", project, sample.Line)
			}
		}
	}
	for _, want := range []struct {
		name   string
		labels map[string]string
		value  float64
	}{
		{
			name:   "devflow_observe_requests_total",
			labels: map[string]string{"project": f.A.Name, "operation": "observe.trains", "status": "200"},
			value:  1,
		},
		{
			name:   "devflow_observe_requests_total",
			labels: map[string]string{"project": f.A.Name, "operation": "observe.trains", "status": "400"},
			value:  1,
		},
		{
			name:   "devflow_observe_requests_total",
			labels: map[string]string{"project": f.A.Name, "operation": "observe.train", "status": "404"},
			value:  1,
		},
		{
			name:   "devflow_observe_requests_total",
			labels: map[string]string{"project": f.A.Name, "operation": "observe.changes", "status": "200"},
			value:  1,
		},
		{
			name:   "devflow_observe_events_delivered_total",
			labels: map[string]string{"project": f.A.Name, "type": "segment_accepted"},
			value:  1,
		},
		{
			name:   "devflow_observe_schema_incompatible_total",
			labels: map[string]string{"project": f.A.Name, "target": observeL2TargetMain, "event_type": "run_finished"},
			value:  1,
		},
	} {
		sample := doc.scalar(t, want.name, want.labels)
		requireObserveMetricsFloat(t, sample, want.value)
	}

	entries := observeOtelMetricEntries(t, observeOtelCollect(t, reader))
	requireObserveOtelCatalogShapes(t, entries)
	requireObserveOtelNoDuplicatePoints(t, entries)
	for name := range entries {
		points, _ := observeOtelPoints(t, entries, name)
		for _, point := range points {
			project, ok := point.Attributes["project"]
			if ok && !allowed[project] {
				t.Errorf("observe l2: OTel metric %q has non-canonical project %q: %+v", name, project, point.Attributes)
			}
		}
	}
	requestPoints, ok := observeOtelPoints(t, entries, "devflow_observe_requests_total")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_observe_requests_total")
	}
	requestPoint := observeOtelFindPoint(t, requestPoints, map[string]string{
		"project": f.A.Name, "operation": "observe.changes", "status": "200",
	})
	if requestPoint.Int != 1 {
		t.Errorf("observe l2: OTel observe.changes request count = %d, want 1", requestPoint.Int)
	}
	deliveredPoints, ok := observeOtelPoints(t, entries, "devflow_observe_events_delivered_total")
	if !ok {
		t.Fatal("observe l2: OTel output lacks devflow_observe_events_delivered_total")
	}
	deliveredPoint := observeOtelFindPoint(t, deliveredPoints, map[string]string{
		"project": f.A.Name, "type": "segment_accepted",
	})
	if deliveredPoint.Int != 1 {
		t.Errorf("observe l2: OTel delivered segment_accepted = %d, want 1", deliveredPoint.Int)
	}
}
