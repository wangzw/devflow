package testkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/observability"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/observe"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

var harnessObservePaths = []string{
	"/api/v1/observe/trains",
	"/api/v1/observe/trains/main",
	"/api/v1/observe/trains/main/changes",
	"/api/v1/observe/report",
	"/api/v1/observe/metrics",
}

func TestMain(m *testing.M) {
	// The production host configures otel.service-name to devflow by default.
	// The SDK MeterProvider the Harness creates reads its default resource from
	// the environment, so pin the same default before any test builds one.
	if err := os.Setenv("OTEL_SERVICE_NAME", "devflow"); err != nil {
		fmt.Fprintf(os.Stderr, "testkit: setting OTEL_SERVICE_NAME: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type harnessHistogramPoint struct {
	Attributes   map[string]string
	Bounds       []float64
	BucketCounts []uint64
	Count        uint64
	Sum          float64
}

type harnessMetricSnapshot struct {
	Histograms map[string][]harnessHistogramPoint
	Points     map[string][]map[string]string
	Names      map[string]bool
}

func newHarnessMetricSnapshot() *harnessMetricSnapshot {
	return &harnessMetricSnapshot{
		Histograms: make(map[string][]harnessHistogramPoint),
		Points:     make(map[string][]map[string]string),
		Names:      make(map[string]bool),
	}
}

func (s *harnessMetricSnapshot) validatePoint(t *testing.T, seen map[string]struct{}, name string, def metrics.MetricDefinition, attrs map[string]string, allowedProjects []string) {
	t.Helper()
	if !metrics.ValidLabels(def, attrs) {
		t.Errorf("metric %s attributes = %v, want valid catalog labels %+v", name, attrs, def.Labels)
	}
	if len(allowedProjects) > 0 && !slices.Contains(allowedProjects, attrs["project"]) {
		t.Errorf("metric %s project = %q, want one of %v", name, attrs["project"], allowedProjects)
	}
	key := name + "\x00" + harnessAttributesKey(attrs)
	if _, duplicate := seen[key]; duplicate {
		t.Errorf("metric %s series %v collected more than once", name, attrs)
	}
	seen[key] = struct{}{}
	s.Names[name] = true
	s.Points[name] = append(s.Points[name], attrs)
}

func (s *harnessMetricSnapshot) hasPoint(name string, want map[string]string) bool {
	for _, attrs := range s.Points[name] {
		if maps.Equal(attrs, want) {
			return true
		}
	}
	return false
}

func (s *harnessMetricSnapshot) histogramPoint(name string, want map[string]string) (harnessHistogramPoint, bool) {
	for _, point := range s.Histograms[name] {
		if maps.Equal(point.Attributes, want) {
			return point, true
		}
	}
	return harnessHistogramPoint{}, false
}

func harnessAttributesKey(attrs map[string]string) string {
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, key := range keys {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(attrs[key])
		b.WriteByte('\x00')
	}
	return b.String()
}

func assertHarnessResourceServiceName(t *testing.T, collected metricdata.ResourceMetrics, want string) {
	t.Helper()
	got := ""
	if collected.Resource != nil {
		for _, kv := range collected.Resource.Attributes() {
			if string(kv.Key) == "service.name" {
				got = kv.Value.AsString()
			}
		}
	}
	if got != want {
		t.Errorf("collected resource service.name = %q, want %q", got, want)
	}
}

func assertHarnessCollectedMetrics(t *testing.T, collected metricdata.ResourceMetrics, serviceName string, allowedProjects ...string) *harnessMetricSnapshot {
	t.Helper()
	assertHarnessResourceServiceName(t, collected, serviceName)
	if len(collected.ScopeMetrics) != 1 {
		t.Errorf("collected scopes = %d, want 1 scope %q", len(collected.ScopeMetrics), metrics.MeterScopeName)
	}
	snapshot := newHarnessMetricSnapshot()
	seen := make(map[string]struct{})
	seenNames := make(map[string]bool)
	for _, scope := range collected.ScopeMetrics {
		if scope.Scope.Name != metrics.MeterScopeName {
			t.Errorf("scope name = %q, want %q", scope.Scope.Name, metrics.MeterScopeName)
		}
		for _, item := range scope.Metrics {
			if seenNames[item.Name] {
				t.Errorf("metric %q appears more than once in the collection", item.Name)
			}
			seenNames[item.Name] = true
			def, ok := metrics.LookupMetric(item.Name)
			if !ok {
				t.Errorf("collected metric %q is not in the catalog", item.Name)
				continue
			}
			switch def.Type {
			case metrics.MetricTypeHistogram:
				hist, ok := item.Data.(metricdata.Histogram[float64])
				if !ok {
					t.Errorf("metric %s data type = %T, want float64 histogram", item.Name, item.Data)
					continue
				}
				if len(hist.DataPoints) == 0 {
					t.Errorf("histogram %s has no data points", item.Name)
				}
				for _, point := range hist.DataPoints {
					attrs := harnessOTelAttributes(t, point.Attributes)
					snapshot.validatePoint(t, seen, item.Name, def, attrs, allowedProjects)
					if !slices.Equal(point.Bounds, def.Bounds) {
						t.Errorf("histogram %s bounds = %v, want catalog bounds %v", item.Name, point.Bounds, def.Bounds)
					}
					if len(point.BucketCounts) != len(def.Bounds)+1 {
						t.Errorf("histogram %s bucket counts = %d, want %d", item.Name, len(point.BucketCounts), len(def.Bounds)+1)
					} else {
						var buckets uint64
						for _, count := range point.BucketCounts {
							buckets += count
						}
						if buckets != point.Count {
							t.Errorf("histogram %s bucket counts %v sum = %d, want count %d", item.Name, point.BucketCounts, buckets, point.Count)
						}
					}
					if point.Count == 0 {
						t.Errorf("histogram %s series %v has zero count", item.Name, attrs)
					}
					if math.IsNaN(point.Sum) || math.IsInf(point.Sum, 0) || point.Sum < 0 {
						t.Errorf("histogram %s series %v has invalid sum %v", item.Name, attrs, point.Sum)
					}
					snapshot.Histograms[item.Name] = append(snapshot.Histograms[item.Name], harnessHistogramPoint{
						Attributes:   attrs,
						Bounds:       slices.Clone(point.Bounds),
						BucketCounts: slices.Clone(point.BucketCounts),
						Count:        point.Count,
						Sum:          point.Sum,
					})
				}
			case metrics.MetricTypeGauge:
				gauge, ok := item.Data.(metricdata.Gauge[float64])
				if !ok {
					t.Errorf("metric %s data type = %T, want float64 gauge", item.Name, item.Data)
					continue
				}
				for _, point := range gauge.DataPoints {
					attrs := harnessOTelAttributes(t, point.Attributes)
					snapshot.validatePoint(t, seen, item.Name, def, attrs, allowedProjects)
					if math.IsNaN(point.Value) || math.IsInf(point.Value, 0) {
						t.Errorf("gauge %s series %v has invalid value %v", item.Name, attrs, point.Value)
					}
				}
			case metrics.MetricTypeCounter:
				switch data := item.Data.(type) {
				case metricdata.Sum[int64]:
					for _, point := range data.DataPoints {
						attrs := harnessOTelAttributes(t, point.Attributes)
						snapshot.validatePoint(t, seen, item.Name, def, attrs, allowedProjects)
						if point.Value < 0 {
							t.Errorf("counter %s series %v has negative value %d", item.Name, attrs, point.Value)
						}
					}
				case metricdata.Sum[float64]:
					for _, point := range data.DataPoints {
						attrs := harnessOTelAttributes(t, point.Attributes)
						snapshot.validatePoint(t, seen, item.Name, def, attrs, allowedProjects)
						if math.IsNaN(point.Value) || math.IsInf(point.Value, 0) || point.Value < 0 {
							t.Errorf("counter %s series %v has invalid value %v", item.Name, attrs, point.Value)
						}
					}
				default:
					t.Errorf("metric %s data type = %T, want counter sum", item.Name, item.Data)
				}
			default:
				t.Errorf("metric %s has unsupported catalog type %q", item.Name, def.Type)
			}
		}
	}
	return snapshot
}

func requireHarnessHistogram(t *testing.T, snapshot *harnessMetricSnapshot, name string, wantAttributes map[string]string, minCount uint64, minSum float64) harnessHistogramPoint {
	t.Helper()
	point, ok := snapshot.histogramPoint(name, wantAttributes)
	if !ok {
		t.Fatalf("collected %s lacks series %v; series: %+v", name, wantAttributes, snapshot.Histograms[name])
	}
	if point.Count < minCount {
		t.Errorf("%s series %v count = %d, want at least %d", name, wantAttributes, point.Count, minCount)
	}
	if point.Sum < minSum {
		t.Errorf("%s series %v sum = %v, want at least %v", name, wantAttributes, point.Sum, minSum)
	}
	return point
}

func harnessRegistry(t *testing.T, h *Harness) *core.Registry {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.registry == nil {
		t.Fatal("testkit: Harness registry is unavailable before Start")
	}
	return h.registry
}

func assertHarnessMetricsModuleAbsent(t *testing.T, reg *core.Registry) {
	t.Helper()
	if _, present := reg.Lookup(metrics.ModuleName); present {
		t.Errorf("registry contains metrics module %q while metrics are disabled", metrics.ModuleName)
	}
	if reg.Participating(metrics.ModuleName) {
		t.Errorf("drive includes metrics module %q while metrics are disabled", metrics.ModuleName)
	}
	if recorder, err := core.Resolve[metrics.Recorder](reg); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve Recorder = %v, %v; want ErrMissingProvider", recorder, err)
	}
	if reader, err := core.Resolve[metrics.Reader](reg); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve Reader = %v, %v; want ErrMissingProvider", reader, err)
	}
}

func harnessObserveHTTP(t *testing.T, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("build GET %s: %v", rawURL, err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", rawURL, err)
	}
	return resp.StatusCode, resp.Header, body
}

func assertHarnessObservePathsNotFound(t *testing.T, baseURL string) {
	t.Helper()
	for _, path := range harnessObservePaths {
		status, _, body := harnessObserveHTTP(t, baseURL+path)
		if status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404; body %s", path, status, body)
		}
	}
}

func runMetricsTrainLanding(t *testing.T, loop *TrainLoop, branch, tag string) string {
	t.Helper()
	head, base := loop.CreateSegmentBranch(branch, map[string]string{tag + ".txt": tag + "\n"})
	check := loop.ScriptRequiredCheck("ci/unit", head, branch)
	result := loop.Submit(TrainLoopSubmit{
		Project:     loop.Project,
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         tag,
		RequestedBy: loop.SessionName,
	})
	body := requireTrainOK(t, result, "train.submit")
	submit := decodeLoopJSON[train.SubmitResponse](t, "train.submit", body)
	if submit.SegmentID <= 0 || submit.State != "accepted" {
		t.Fatalf("train.submit = %+v, want accepted segment", submit)
	}
	loop.Sync()
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check, "success")
	loop.Advance(20 * time.Second)
	loop.Sync()
	status, _ := trainLoopStatus(t, loop)
	if status.TargetHead != head || len(status.Segments) != 0 {
		t.Fatalf("status after landing = %+v, want target head %q with no open segments", status, head)
	}
	return head
}

// TestMetricsTrainHarnessRealFlowEnabled runs the minimal real train loop with
// observe.enabled and observe.metrics explicitly enabled and a Harness
// ManualReader, then verifies the finalized process histograms, OTel scope,
// service.name, full owner/repo project labels, not_declared outcome, observe
// gauges, Prometheus agreement and shutdown safety.
func TestMetricsTrainHarnessRealFlowEnabled(t *testing.T) {
	const project = "acme/metric-flow"
	reader := sdkmetric.NewManualReader()
	loop := NewTrainLoop(t, project,
		WithManualReader(reader),
		WithConfig(enableHarnessObserveMetrics),
	)
	var advanced atomic.Bool
	loop.Harness.GitHub().AbortAt("GET /repos/{owner}/{repo}/branches/{branch}/protection", fakegithub.HookBefore, func() bool {
		if advanced.CompareAndSwap(false, true) {
			loop.Harness.Clock().Advance(250 * time.Millisecond)
		}
		return false
	})
	loop.Start()
	if got := loop.Harness.ManualReader(); got != reader {
		t.Fatalf("ManualReader() = %p, want %p", got, reader)
	}
	runMetricsTrainLanding(t, loop, "train/main/seg-metrics", "metrics-happy")

	collected := loop.Harness.CollectResourceMetrics()
	snapshot := assertHarnessCollectedMetrics(t, collected, "devflow", project)
	tick := requireHarnessHistogram(t, snapshot, "devflow_tick_duration_seconds", map[string]string{
		"project": project,
		"target":  "main",
	}, 1, 0.25)
	requireHarnessHistogram(t, snapshot, "devflow_github_request_duration_seconds", map[string]string{
		"project": project,
		"method":  "RequiredChecks",
		"outcome": "not_declared",
	}, 1, 0.25)
	requireHarnessHistogram(t, snapshot, "devflow_github_request_duration_seconds", map[string]string{
		"project": project,
		"method":  "UpdateRef",
		"outcome": "ok",
	}, 1, 0)
	if !snapshot.hasPoint("devflow_queue_depth", map[string]string{
		"project": project,
		"target":  "main",
	}) {
		t.Errorf("collected metrics lack observe gauge devflow_queue_depth for %s main", project)
	}

	again := assertHarnessCollectedMetrics(t, loop.Harness.CollectResourceMetrics(), "devflow", project)
	tickAgain := requireHarnessHistogram(t, again, "devflow_tick_duration_seconds", map[string]string{
		"project": project,
		"target":  "main",
	}, 1, 0.25)
	if tickAgain.Count != tick.Count || tickAgain.Sum != tick.Sum {
		t.Errorf("second collection changed tick histogram: first count=%d sum=%v, second count=%d sum=%v",
			tick.Count, tick.Sum, tickAgain.Count, tickAgain.Sum)
	}

	status, header, body := harnessObserveHTTP(t, loop.Harness.URL()+"/api/v1/observe/metrics?project="+url.QueryEscape(project))
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/observe/metrics = %d, want 200; body %s", status, body)
	}
	if got := header.Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("observe metrics Content-Type = %q, want Prometheus text", got)
	}
	if got := header.Get("X-Devflow-Observe-Schema"); got != "devflow.observe/v1" {
		t.Errorf("observe metrics X-Devflow-Observe-Schema = %q, want devflow.observe/v1", got)
	}
	text := string(body)
	for _, want := range []string{
		`devflow_tick_duration_seconds_count{project="` + project + `",target="main"}`,
		`devflow_github_request_duration_seconds_count{method="RequiredChecks",outcome="not_declared",project="` + project + `"}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("observe metrics body lacks %s:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "devflow_") && !strings.HasPrefix(line, "#") && !strings.Contains(line, `project="`+project+`"`) {
			t.Errorf("observe metrics line lacks project label %q: %s", project, line)
		}
	}

	opsStatus, _, opsBody := harnessObserveHTTP(t, loop.Harness.URL()+"/metrics")
	if strings.Contains(string(opsBody), "devflow_") {
		t.Errorf("non-API GET /metrics (status %d) exposes devflow metrics: %s", opsStatus, opsBody)
	}

	loop.Stop()
	afterStop := assertHarnessCollectedMetrics(t, collectHarnessReader(t, reader), "devflow", project)
	tickAfter := requireHarnessHistogram(t, afterStop, "devflow_tick_duration_seconds", map[string]string{
		"project": project,
		"target":  "main",
	}, 1, 0.25)
	if tickAfter.Count != tick.Count || tickAfter.Sum != tick.Sum {
		t.Errorf("collect after Stop changed tick histogram: before count=%d sum=%v, after count=%d sum=%v",
			tick.Count, tick.Sum, tickAfter.Count, tickAfter.Sum)
	}
}

// TestMetricsTrainHarnessCallerMeterProvider drives the same real train/rest
// flow through WithMeterProvider with a caller-owned SDK provider and checks
// resource service.name, scope, project labels and explicit provider shutdown.
func TestMetricsTrainHarnessCallerMeterProvider(t *testing.T) {
	const project = "acme/metric-provider"
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	loop := NewTrainLoop(t, project,
		WithMeterProvider(provider),
		WithConfig(enableHarnessObserveMetrics),
	)
	loop.Start()
	runMetricsTrainLanding(t, loop, "train/main/seg-provider", "provider-happy")

	snapshot := assertHarnessCollectedMetrics(t, collectHarnessReader(t, reader), "devflow", project)
	requireHarnessHistogram(t, snapshot, "devflow_tick_duration_seconds", map[string]string{
		"project": project,
		"target":  "main",
	}, 1, 0)
	requireHarnessHistogram(t, snapshot, "devflow_github_request_duration_seconds", map[string]string{
		"project": project,
		"method":  "UpdateRef",
		"outcome": "ok",
	}, 1, 0)

	loop.Stop()
	if collected := collectHarnessReader(t, reader); len(collected.ScopeMetrics) == 0 {
		t.Fatal("caller-owned provider became unreadable after Harness Stop; Harness must not shut it down")
	}
	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown caller-owned MeterProvider: %v", err)
	}
	var afterShutdown metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &afterShutdown); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
		t.Fatalf("Collect after provider shutdown = %v, want ErrReaderShutdown", err)
	}
}

// TestMetricsTrainHarnessObserveDisabled verifies the explicitly baseline-off
// Harness, with observe disabled while production LoadConfig defaults it on,
// and observe.enabled=true, observe.metrics=false configurations keep the
// metrics module, recorder and histograms absent while real train/rest work
// still runs.
func TestMetricsTrainHarnessObserveDisabled(t *testing.T) {
	t.Run("baseline-off without injection", func(t *testing.T) {
		const project = "acme/metrics-default-off"
		loop := NewTrainLoop(t, project).Start()
		runMetricsTrainLanding(t, loop, "train/main/seg-default-off", "default-off")
		cfg := loop.Harness.Config()
		if cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("baseline-off Harness Config observe = enabled %v metrics %v, want both false", cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
		reg := harnessRegistry(t, loop.Harness)
		assertHarnessMetricsModuleAbsent(t, reg)
		if _, present := reg.Lookup(observe.ModuleName); present || reg.Participating(observe.ModuleName) {
			t.Errorf("registry or drive contains observe module %q with observe disabled", observe.ModuleName)
		}
		if provider, err := core.Resolve[observability.MeterProvider](reg); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("Resolve MeterProvider = %v, %v; want ErrMissingProvider", provider, err)
		}
		assertHarnessObservePathsNotFound(t, loop.Harness.URL())
	})

	t.Run("baseline-off with manual reader", func(t *testing.T) {
		const project = "acme/metrics-default-reader"
		reader := sdkmetric.NewManualReader()
		loop := NewTrainLoop(t, project, WithManualReader(reader)).Start()
		runMetricsTrainLanding(t, loop, "train/main/seg-default-reader", "default-reader")
		if got := loop.Harness.ManualReader(); got != reader {
			t.Fatalf("ManualReader() = %p, want %p", got, reader)
		}
		reg := harnessRegistry(t, loop.Harness)
		assertHarnessMetricsModuleAbsent(t, reg)
		if _, present := reg.Lookup(observe.ModuleName); present || reg.Participating(observe.ModuleName) {
			t.Errorf("registry or drive contains observe module %q with observe disabled", observe.ModuleName)
		}
		if collected := collectHarnessReader(t, reader); len(collected.ScopeMetrics) != 0 {
			t.Errorf("ManualReader collected metrics while disabled: %+v", collected.ScopeMetrics)
		}
		assertHarnessObservePathsNotFound(t, loop.Harness.URL())
	})

	t.Run("observe enabled metrics disabled", func(t *testing.T) {
		const project = "acme/metrics-observe-only"
		reader := sdkmetric.NewManualReader()
		loop := NewTrainLoop(t, project,
			WithManualReader(reader),
			WithConfig(func(c *host.Config) {
				c.Observe.Enabled = true
				c.Observe.Metrics = false
			}),
		).Start()
		runMetricsTrainLanding(t, loop, "train/main/seg-observe-only", "observe-only")
		cfg := loop.Harness.Config()
		if !cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("Config observe = enabled %v metrics %v, want enabled true metrics false", cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
		reg := harnessRegistry(t, loop.Harness)
		if _, present := reg.Lookup(observe.ModuleName); !present || !reg.Participating(observe.ModuleName) {
			t.Errorf("observe module %q missing from registry or drive with observe enabled", observe.ModuleName)
		}
		assertHarnessMetricsModuleAbsent(t, reg)
		if collected := collectHarnessReader(t, reader); len(collected.ScopeMetrics) != 0 {
			t.Errorf("ManualReader collected metrics with observe.metrics=false: %+v", collected.ScopeMetrics)
		}
		status, _, body := harnessObserveHTTP(t, loop.Harness.URL()+"/api/v1/observe/metrics?project="+url.QueryEscape(project))
		if status != http.StatusNotFound {
			t.Errorf("GET /api/v1/observe/metrics with metrics=false = %d, want 404; body %s", status, body)
		}
		trainsStatus, _, trainsBody := harnessObserveHTTP(t, loop.Harness.URL()+"/api/v1/observe/trains?project="+url.QueryEscape(project))
		if trainsStatus != http.StatusOK {
			t.Errorf("GET /api/v1/observe/trains with observe enabled = %d, want 200; body %s", trainsStatus, trainsBody)
		}
	})
}

// TestMetricsTrainHarnessTwoProjectIsolation runs real train/rest work for a
// writable landing project and a read-only second project and verifies project
// labels, distinct series, no cross-project leaks and per-project observe
// gauges.
func TestMetricsTrainHarnessTwoProjectIsolation(t *testing.T) {
	const alpha = "acme/metrics-alpha"
	const beta = "acme/metrics-beta"
	reader := sdkmetric.NewManualReader()
	loop := NewTrainLoop(t, alpha,
		WithManualReader(reader),
		WithConfig(enableHarnessObserveMetrics),
	).Start()
	loop.Harness.Register(beta, loop.Target)
	loop.Harness.SyncTrain(beta, loop.Target)
	runMetricsTrainLanding(t, loop, "train/main/seg-metrics-iso", "iso")

	snapshot := assertHarnessCollectedMetrics(t, loop.Harness.CollectResourceMetrics(), "devflow", alpha, beta)
	for _, project := range []string{alpha, beta} {
		requireHarnessHistogram(t, snapshot, "devflow_tick_duration_seconds", map[string]string{
			"project": project,
			"target":  "main",
		}, 1, 0)
		if !snapshot.hasPoint("devflow_queue_depth", map[string]string{
			"project": project,
			"target":  "main",
		}) {
			t.Errorf("collected metrics lack observe gauge devflow_queue_depth for %s main", project)
		}
	}
	requireHarnessHistogram(t, snapshot, "devflow_github_request_duration_seconds", map[string]string{
		"project": alpha,
		"method":  "UpdateRef",
		"outcome": "ok",
	}, 1, 0)
	requireHarnessHistogram(t, snapshot, "devflow_github_request_duration_seconds", map[string]string{
		"project": beta,
		"method":  "RequiredChecks",
		"outcome": "not_declared",
	}, 1, 0)
	if snapshot.hasPoint("devflow_github_request_duration_seconds", map[string]string{
		"project": beta,
		"method":  "UpdateRef",
		"outcome": "ok",
	}) {
		t.Errorf("read-only project %s received landing write metrics from %s", beta, alpha)
	}
}
