package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	speedmcp "github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/observability"
	"github.com/vislake/speed/pkg/observability/otel"
	"github.com/vislake/speed/pkg/observability/otlp"
	"github.com/vislake/speed/pkg/observability/stdout"
	speedops "github.com/vislake/speed/pkg/ops"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/observe"
	"github.com/wangzw/devflow/internal/peers"
)

var allObservabilityModuleNames = []string{
	otel.ModuleName,
	otlp.ModuleName,
	stdout.ModuleName,
}

func observabilityAssemblyLoadedConfig(t *testing.T, body string) Config {
	t.Helper()
	cfg, path, err := observabilityTestLoad(t, body)
	if err != nil {
		t.Fatalf("LoadConfig %s: %v", path, err)
	}
	return cfg
}

func observabilityAssemblyDefaultModules(c Config) []core.Module {
	return DefaultModules(c, clock.Real())
}

func redirectObservabilityStdout(t *testing.T) {
	t.Helper()
	saved := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	os.Stdout = writer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, reader)
		_ = reader.Close()
	}()
	t.Cleanup(func() {
		os.Stdout = saved
		_ = writer.Close()
		<-done
	})
}

func observabilityAssemblyOTLPEndpoint(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" && r.URL.Path != "/v1/metrics" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func observabilityAssemblyStart(t *testing.T, cfg Config, modules func(Config) []core.Module) (*Instance, string) {
	t.Helper()
	dir := t.TempDir()
	cfg.DataDir = dir
	// Production LoadConfig enables peers by default; assembly tests isolate
	// from a real Broker by keeping peers off on the in-process copy.
	cfg.Peers.Enabled = false
	cfg.Address = "127.0.0.1:0"
	cfg.WriteTimeout = 5 * time.Second
	cfg.Drain = 2 * time.Second
	if cfg.LogLevel == "" {
		cfg.LogLevel = "info"
	}
	// Register the restore cleanup before the instance stop cleanup so the stop
	// cleanup runs first and any exporter output lands in the discard pipe.
	redirectObservabilityStdout(t)
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, modules))
	if _, present := inst.registry.Lookup(peers.ModuleName); present {
		t.Errorf("peers module registered while fixture keeps peers disabled")
	}
	if inst.registry.Participating(peers.ModuleName) {
		t.Errorf("peers module participating while fixture keeps peers disabled")
	}
	if service, err := core.Resolve[peers.Service](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve peers.Service = %v, %v; want ErrMissingProvider", service, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "peers.topic")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("fixture created peers.topic while peers disabled: %v", err)
	}
	return inst, dir
}

func observabilityAssemblyDocumentTree(t *testing.T, cfg Config) map[string]any {
	t.Helper()
	document, err := speedConfigDocument(cfg, pathsOf(t.TempDir()), nil)
	if err != nil {
		t.Fatalf("speedConfigDocument: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(document, &tree); err != nil {
		t.Fatalf("decode document %s: %v", document, err)
	}
	return tree
}

func observabilityAssemblySection(t *testing.T, tree map[string]any) map[string]any {
	t.Helper()
	section, ok := tree["observability"].(map[string]any)
	if !ok {
		t.Fatalf("document observability section = %#v, want an object", tree["observability"])
	}
	return section
}

func observabilityAssemblyOtel(t *testing.T, section map[string]any) map[string]any {
	t.Helper()
	child, ok := section["otel"].(map[string]any)
	if !ok {
		t.Fatalf("observability.otel = %#v, want an object", section["otel"])
	}
	return child
}

func TestObservabilityDocumentIncludesRuntimeSection(t *testing.T) {
	t.Run("unconfigured omits section", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t, "")
		tree := observabilityAssemblyDocumentTree(t, cfg)
		if _, present := tree["observability"]; present {
			t.Errorf("document carries observability without configuration: %#v", tree["observability"])
		}
	})

	cases := []struct {
		name  string
		body  string
		check func(t *testing.T, section map[string]any)
	}{
		{
			name: "otel only gets default service name",
			body: "observability:\n  otel: {}\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := observabilityAssemblyOtel(t, section)
				if otelSection["service-name"] != configDefaultObservabilityService {
					t.Errorf("observability.otel.service-name = %v, want %q", otelSection["service-name"], configDefaultObservabilityService)
				}
				if len(otelSection) != 1 {
					t.Errorf("observability.otel = %#v, want only service-name", otelSection)
				}
				if _, present := section["otlp"]; present {
					t.Errorf("observability section has unconfigured otlp: %#v", section)
				}
				if _, present := section["stdout"]; present {
					t.Errorf("observability section has unconfigured stdout: %#v", section)
				}
			},
		},
		{
			name: "explicit service name is preserved",
			body: "observability:\n  otel:\n    service-name: custom-devflow\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := observabilityAssemblyOtel(t, section)
				if otelSection["service-name"] != "custom-devflow" {
					t.Errorf("observability.otel.service-name = %v, want custom-devflow", otelSection["service-name"])
				}
			},
		},
		{
			name: "otlp implies otel",
			body: "observability:\n  otlp:\n    endpoint: collector:4317\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := observabilityAssemblyOtel(t, section)
				if otelSection["service-name"] != configDefaultObservabilityService {
					t.Errorf("observability.otel.service-name = %v, want %q", otelSection["service-name"], configDefaultObservabilityService)
				}
				otlpSection, ok := section["otlp"].(map[string]any)
				if !ok {
					t.Fatalf("observability.otlp = %#v, want an object", section["otlp"])
				}
				if otlpSection["endpoint"] != "collector:4317" {
					t.Errorf("observability.otlp.endpoint = %v, want collector:4317", otlpSection["endpoint"])
				}
				if _, present := section["stdout"]; present {
					t.Errorf("observability section has unconfigured stdout: %#v", section)
				}
			},
		},
		{
			name: "stdout implies otel",
			body: "observability:\n  stdout:\n    pretty: true\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := observabilityAssemblyOtel(t, section)
				if otelSection["service-name"] != configDefaultObservabilityService {
					t.Errorf("observability.otel.service-name = %v, want %q", otelSection["service-name"], configDefaultObservabilityService)
				}
				stdoutSection, ok := section["stdout"].(map[string]any)
				if !ok {
					t.Fatalf("observability.stdout = %#v, want an object", section["stdout"])
				}
				if stdoutSection["pretty"] != true {
					t.Errorf("observability.stdout.pretty = %v, want true", stdoutSection["pretty"])
				}
				if _, present := section["otlp"]; present {
					t.Errorf("observability section has unconfigured otlp: %#v", section)
				}
			},
		},
		{
			name: "all sections",
			body: "observability:\n  otel: {}\n  otlp:\n    endpoint: collector:4317\n  stdout: {}\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := observabilityAssemblyOtel(t, section)
				if otelSection["service-name"] != configDefaultObservabilityService {
					t.Errorf("observability.otel.service-name = %v, want %q", otelSection["service-name"], configDefaultObservabilityService)
				}
				for _, key := range []string{"otlp", "stdout"} {
					if _, ok := section[key].(map[string]any); !ok {
						t.Errorf("observability.%s = %#v, want an object", key, section[key])
					}
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := observabilityAssemblyLoadedConfig(t, tc.body)
			tree := observabilityAssemblyDocumentTree(t, cfg)
			section := observabilityAssemblySection(t, tree)
			tc.check(t, section)
		})
	}
}

func TestObservabilityModuleSelectionAndParticipants(t *testing.T) {
	otlpEndpoint := observabilityAssemblyOTLPEndpoint(t)
	cases := []struct {
		name string
		body string
		want []string
	}{
		{name: "absent"},
		{name: "otel only", body: "observability:\n  otel: {}\n", want: []string{otel.ModuleName}},
		{
			name: "otlp implies otel",
			body: fmt.Sprintf("observability:\n  otlp:\n    protocol: http\n    endpoint: %s\n  otel:\n    shutdown-timeout: 2s\n    metric:\n      timeout: 2s\n", otlpEndpoint),
			want: []string{otel.ModuleName, otlp.ModuleName},
		},
		{
			name: "stdout implies otel",
			body: "observability:\n  stdout: {}\n  otel:\n    shutdown-timeout: 100ms\n",
			want: []string{otel.ModuleName, stdout.ModuleName},
		},
		{
			name: "all three",
			body: fmt.Sprintf("observability:\n  otel:\n    shutdown-timeout: 2s\n    metric:\n      timeout: 2s\n  otlp:\n    protocol: http\n    endpoint: %s\n  stdout: {}\n", otlpEndpoint),
			want: []string{otel.ModuleName, otlp.ModuleName, stdout.ModuleName},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := observabilityAssemblyLoadedConfig(t, tc.body)
			inst, _ := observabilityAssemblyStart(t, cfg, observabilityAssemblyDefaultModules)
			registered := moduleNames(inst.registry)
			for _, name := range allObservabilityModuleNames {
				want := slices.Contains(tc.want, name)
				_, present := inst.registry.Lookup(name)
				if present != want {
					t.Errorf("module %s registered = %v, want %v (modules %v)", name, present, want, registered)
				}
				if inst.registry.Participating(name) != want {
					t.Errorf("module %s participating = %v, want %v", name, inst.registry.Participating(name), want)
				}
			}
			if _, present := inst.registry.Lookup(metrics.ModuleName); present {
				t.Errorf("module %s registered without observe.metrics enabled", metrics.ModuleName)
			}
			if inst.registry.Participating(metrics.ModuleName) {
				t.Errorf("module %s participating without observe.metrics enabled", metrics.ModuleName)
			}
			if _, present := inst.registry.Lookup(observe.ModuleName); !present {
				t.Errorf("module %s not registered for default loaded observe config: %v", observe.ModuleName, registered)
			}
			if !inst.registry.Participating(observe.ModuleName) {
				t.Errorf("module %s not participating for default loaded observe config", observe.ModuleName)
			}
		})
	}
}

func TestStartRegistryDefaultNoMetricsOrObservabilityModules(t *testing.T) {
	cfg := observabilityAssemblyLoadedConfig(t, "")
	if !cfg.TrainEnabled || !cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("default loaded train/observe = %v/%v metrics %v, want true/true false",
			cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	inst, _ := observabilityAssemblyStart(t, cfg, observabilityAssemblyDefaultModules)

	registered := moduleNames(inst.registry)
	if _, present := inst.registry.Lookup(observe.ModuleName); !present {
		t.Errorf("default registry lacks module %s: %v", observe.ModuleName, registered)
	}
	if !inst.registry.Participating(observe.ModuleName) {
		t.Errorf("default drive does not include module %s as a participant", observe.ModuleName)
	}
	for _, name := range append([]string{metrics.ModuleName}, allObservabilityModuleNames...) {
		if _, present := inst.registry.Lookup(name); present {
			t.Errorf("default registry contains module %s: %v", name, registered)
		}
		if inst.registry.Participating(name) {
			t.Errorf("default drive includes module %s as a participant", name)
		}
	}
	if recorder, err := core.Resolve[metrics.Recorder](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve Recorder = %v, %v; want ErrMissingProvider", recorder, err)
	}
	if reader, err := core.Resolve[metrics.Reader](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve Reader = %v, %v; want ErrMissingProvider", reader, err)
	}
	if provider, err := core.Resolve[observability.MeterProvider](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve MeterProvider = %v, %v; want ErrMissingProvider", provider, err)
	}
	if provider, err := core.Resolve[observability.TracerProvider](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve TracerProvider = %v, %v; want ErrMissingProvider", provider, err)
	}

	client := startTestHTTPClient(t)
	for _, tc := range []struct {
		path string
		want int
	}{
		{path: "/api/v1/observe/trains", want: http.StatusBadRequest},
		{path: "/api/v1/observe/metrics", want: http.StatusNotFound},
	} {
		resp := startTestDo(client, http.MethodGet, "http://"+inst.Addr()+tc.path, nil)
		if resp.err != nil {
			t.Fatalf("GET %s: %v", tc.path, resp.err)
		}
		if resp.status != tc.want {
			t.Errorf("GET %s status = %d, want %d; body %q", tc.path, resp.status, tc.want, resp.body)
		}
	}
}

func TestStartRegistryDefaultModuleOrderAndStopOrderUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfg := startTestConfig(dir)
	recorder := &startTestRecorder{}
	modules := func(Config) []core.Module {
		return []core.Module{
			newStartTestModule(startTestModuleSpec{
				name:     "start-baseline-a",
				provides: []core.Provision{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb:       startTestRecordingCallbacks(recorder),
			}),
			newStartTestModule(startTestModuleSpec{
				name:     "start-baseline-b",
				requires: []core.Requirement{{Token: (*startTestTokenA)(nil)}},
				instance: &startTestChainInstance{},
				recorder: recorder,
				cb:       startTestRecordingCallbacks(recorder),
			}),
		}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, modules))

	wantModules := []string{
		speedconfig.ModuleName,
		jsonformat.ModuleName,
		startConfigSourceModule,
		speedlog.ModuleName,
		sqlite.ModuleName,
		apperr.ModuleName,
		speedhttp.ModuleName,
		speedmcp.ModuleName,
		speedops.ModuleName,
		webModuleName,
		"start-baseline-a",
		"start-baseline-b",
	}
	if got := moduleNames(inst.registry); !slices.Equal(got, wantModules) {
		t.Fatalf("registry module order = %v, want %v", got, wantModules)
	}
	for _, name := range wantModules {
		if !inst.registry.Participating(name) {
			t.Errorf("module %s is not participating in the default drive", name)
		}
	}
	wantBeforeStop := []string{
		"new start-baseline-a", "new start-baseline-b",
		"init start-baseline-a", "init start-baseline-b",
		"start start-baseline-a", "start start-baseline-b",
	}
	if got := recorder.snapshot(); !slices.Equal(got, wantBeforeStop) {
		t.Fatalf("default startup events = %v, want %v", got, wantBeforeStop)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	wantAll := append(slices.Clone(wantBeforeStop),
		"stop start-baseline-b", "stop start-baseline-a",
		"close start-baseline-b", "close start-baseline-a",
	)
	if got := recorder.snapshot(); !slices.Equal(got, wantAll) {
		t.Errorf("default stop events = %v, want %v", got, wantAll)
	}
}

func TestStartRegistryMetricsEnabledResolvesRecorder(t *testing.T) {
	t.Run("in-process without observability", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t, "observe:\n  enabled: true\n  metrics: true\n")
		var probe metricsConsumerProbe
		inst, _ := observabilityAssemblyStart(t, cfg, func(Config) []core.Module {
			return []core.Module{metricsRequiredConsumerModule(&probe)}
		})
		if probe.recorderErr != nil {
			t.Fatalf("consumer resolve Recorder: %v", probe.recorderErr)
		}
		if probe.readerErr != nil {
			t.Fatalf("consumer resolve Reader: %v", probe.readerErr)
		}
		if _, present := inst.registry.Lookup(metrics.ModuleName); !present {
			t.Fatal("metrics module is not registered when observe.enabled and observe.metrics are true")
		}
		if !inst.registry.Participating(metrics.ModuleName) {
			t.Fatal("metrics module is not participating when observe.enabled and observe.metrics are true")
		}
		if got := probe.histograms; len(got) != 1 || got[0].Name != "devflow_tick_duration_seconds" || got[0].Count != 2 || got[0].Sum != 0.75 {
			t.Errorf("histograms read through resolved Reader = %+v, want one devflow_tick_duration_seconds count 2 sum 0.75", got)
		}
		if _, err := core.Resolve[metrics.Recorder](inst.registry); err != nil {
			t.Errorf("Resolve Recorder after startup: %v", err)
		}
		if _, err := core.Resolve[metrics.Reader](inst.registry); err != nil {
			t.Errorf("Resolve Reader after startup: %v", err)
		}
		if provider, err := core.Resolve[observability.MeterProvider](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("Resolve MeterProvider = %v, %v; want ErrMissingProvider without observability", provider, err)
		}
	})

	t.Run("with observability provider", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t,
			"observe:\n  enabled: true\n  metrics: true\nobservability:\n  otel: {}\n")
		var probe metricsConsumerProbe
		inst, _ := observabilityAssemblyStart(t, cfg, func(Config) []core.Module {
			return []core.Module{metricsRequiredConsumerModule(&probe)}
		})
		if !inst.registry.Participating(metrics.ModuleName) {
			t.Fatal("metrics module is not participating when observe.enabled and observe.metrics are true")
		}
		if !inst.registry.Participating(otel.ModuleName) {
			t.Fatal("observability.otel is not participating")
		}
		if provider, err := core.Resolve[observability.MeterProvider](inst.registry); err != nil || provider == nil {
			t.Errorf("Resolve MeterProvider = %v, %v; want a provider", provider, err)
		}
		if got := probe.histograms; len(got) != 1 || got[0].Name != "devflow_tick_duration_seconds" || got[0].Count != 2 || got[0].Sum != 0.75 {
			t.Errorf("histograms read through resolved Reader = %+v, want one devflow_tick_duration_seconds count 2 sum 0.75", got)
		}
	})
}

type metricsConsumerProbe struct {
	recorderErr error
	readerErr   error
	histograms  []metrics.Histogram
}

func metricsRequiredConsumerModule(probe *metricsConsumerProbe) core.Module {
	return core.Module{
		Name: "host-test-metrics-consumer",
		Requires: []core.Requirement{
			{Token: (*metrics.Recorder)(nil)},
			{Token: (*metrics.Reader)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			recorder, err := core.Resolve[metrics.Recorder](reg)
			probe.recorderErr = err
			if err != nil {
				return nil, err
			}
			reader, err := core.Resolve[metrics.Reader](reg)
			probe.readerErr = err
			if err != nil {
				return nil, err
			}
			labels := metrics.Labels{"target": "main", "project": "acme/app"}
			recorder.RecordHistogram("devflow_tick_duration_seconds", labels, 0.25)
			recorder.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
			probe.histograms = reader.Histograms()
			return &struct{}{}, nil
		},
	}
}

type optionalMetricsProbe struct {
	recorderErr error
	readerErr   error
	providerErr error
	histograms  []metrics.Histogram
	recorder    metrics.Recorder
}

func optionalMetricsConsumerModule(probe *optionalMetricsProbe) core.Module {
	return core.Module{
		Name: "host-test-optional-metrics-consumer",
		Requires: []core.Requirement{
			{Token: (*metrics.Recorder)(nil), Optional: true},
			{Token: (*metrics.Reader)(nil), Optional: true},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			recorder, recorderErr := core.Resolve[metrics.Recorder](reg)
			probe.recorderErr = recorderErr
			reader, readerErr := core.Resolve[metrics.Reader](reg)
			probe.readerErr = readerErr
			_, providerErr := core.Resolve[observability.MeterProvider](reg)
			probe.providerErr = providerErr
			if recorderErr != nil || readerErr != nil {
				recorder, reader = metrics.NewNoop()
			}
			probe.recorder = recorder
			recorder.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5)
			probe.histograms = reader.Histograms()
			return &struct{}{}, nil
		},
	}
}

func assertOptionalMetricsSkipped(t *testing.T, inst *Instance, probe *optionalMetricsProbe) {
	t.Helper()
	registered := moduleNames(inst.registry)
	if _, present := inst.registry.Lookup(metrics.ModuleName); present {
		t.Errorf("metrics module registered while disabled: %v", registered)
	}
	if inst.registry.Participating(metrics.ModuleName) {
		t.Error("metrics module participating while disabled")
	}
	for _, name := range allObservabilityModuleNames {
		if _, present := inst.registry.Lookup(name); present {
			t.Errorf("observability module %s registered while unconfigured", name)
		}
		if inst.registry.Participating(name) {
			t.Errorf("observability module %s participating while unconfigured", name)
		}
	}
	if probe.recorder == nil {
		t.Fatal("consumer did not record with a fallback Recorder")
	}
	if !errors.Is(probe.recorderErr, core.ErrMissingProvider) {
		t.Errorf("consumer Resolve Recorder error = %v, want ErrMissingProvider", probe.recorderErr)
	}
	if !errors.Is(probe.readerErr, core.ErrMissingProvider) {
		t.Errorf("consumer Resolve Reader error = %v, want ErrMissingProvider", probe.readerErr)
	}
	if !errors.Is(probe.providerErr, core.ErrMissingProvider) {
		t.Errorf("consumer Resolve MeterProvider error = %v, want ErrMissingProvider", probe.providerErr)
	}
	if len(probe.histograms) != 0 {
		t.Errorf("consumer fallback noop Reader returned %d histograms, want 0", len(probe.histograms))
	}
	if recorder, err := core.Resolve[metrics.Recorder](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("registry Resolve Recorder = %v, %v; want ErrMissingProvider", recorder, err)
	}
	if reader, err := core.Resolve[metrics.Reader](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("registry Resolve Reader = %v, %v; want ErrMissingProvider", reader, err)
	}
	if provider, err := core.Resolve[observability.MeterProvider](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("registry Resolve MeterProvider = %v, %v; want ErrMissingProvider", provider, err)
	}
}

func TestStartRegistryMetricsDisabledWithoutObserveSkipsModule(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		modify func(*Config)
	}{
		{name: "explicit observe disabled", body: "observe:\n  enabled: false\n"},
		{name: "metrics true with observe disabled", body: "observe:\n  enabled: false\n", modify: func(c *Config) {
			c.Observe.Metrics = true
		}},
		{name: "observe settings with explicit disabled", body: "observe:\n  enabled: false\n  page-size: 50\n  report-window: 48h\n  metrics-timeout: 3s\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := observabilityAssemblyLoadedConfig(t, tc.body)
			if tc.modify != nil {
				tc.modify(&cfg)
			}
			if cfg.Observe.Enabled {
				t.Fatal("test config has observe enabled")
			}
			var probe optionalMetricsProbe
			inst, _ := observabilityAssemblyStart(t, cfg, func(c Config) []core.Module {
				return append(observabilityAssemblyDefaultModules(c), optionalMetricsConsumerModule(&probe))
			})
			assertOptionalMetricsSkipped(t, inst, &probe)
			if _, present := inst.registry.Lookup(observe.ModuleName); present {
				t.Errorf("observe module registered with observe disabled")
			}
		})
	}
}

func TestStartRegistryObserveEnabledMetricsDisabledSkipsMetricsModule(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantPageSize int
	}{
		{name: "default observe enabled", body: "", wantPageSize: 200},
		{name: "explicit observe enabled metrics false", body: "observe:\n  enabled: true\n  metrics: false\n  page-size: 100\n", wantPageSize: 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := observabilityAssemblyLoadedConfig(t, tc.body)
			if !cfg.Observe.Enabled || cfg.Observe.Metrics || cfg.Observe.PageSize != tc.wantPageSize {
				t.Fatalf("Observe = %+v, want enabled true, metrics false and page-size %d", cfg.Observe, tc.wantPageSize)
			}
			var probe optionalMetricsProbe
			inst, _ := observabilityAssemblyStart(t, cfg, func(c Config) []core.Module {
				return append(observabilityAssemblyDefaultModules(c), optionalMetricsConsumerModule(&probe))
			})
			assertOptionalMetricsSkipped(t, inst, &probe)
			if _, present := inst.registry.Lookup(observe.ModuleName); !present {
				t.Errorf("observe module not registered with observe enabled and metrics false")
			}
		})
	}
}

type providerConsumerProbe struct {
	tracer observability.TracerProvider
	meter  observability.MeterProvider
}

func providerConsumerModule(probe *providerConsumerProbe) core.Module {
	return core.Module{
		Name: "host-test-provider-consumer",
		Requires: []core.Requirement{
			{Token: (*observability.TracerProvider)(nil)},
			{Token: (*observability.MeterProvider)(nil)},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			tracer, err := core.Resolve[observability.TracerProvider](reg)
			if err != nil {
				return nil, err
			}
			meter, err := core.Resolve[observability.MeterProvider](reg)
			if err != nil {
				return nil, err
			}
			probe.tracer = tracer
			probe.meter = meter
			return &struct{}{}, nil
		},
	}
}

func TestStartRegistryObservabilityModulesWired(t *testing.T) {
	t.Run("otel resolves providers", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t, "observability:\n  otel: {}\n")
		var probe providerConsumerProbe
		inst, _ := observabilityAssemblyStart(t, cfg, func(Config) []core.Module {
			return []core.Module{providerConsumerModule(&probe)}
		})
		if probe.tracer == nil || probe.meter == nil {
			t.Errorf("resolved providers = tracer %v, meter %v; want both non-nil", probe.tracer, probe.meter)
		}
		for _, name := range []string{otel.ModuleName} {
			if _, present := inst.registry.Lookup(name); !present {
				t.Errorf("module %s is not registered", name)
			}
			if !inst.registry.Participating(name) {
				t.Errorf("module %s is not participating", name)
			}
		}
		for _, name := range []string{otlp.ModuleName, stdout.ModuleName, metrics.ModuleName} {
			if _, present := inst.registry.Lookup(name); present {
				t.Errorf("unrequested module %s is registered", name)
			}
		}
	})

	t.Run("stdout backend wired", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t, "observability:\n  stdout:\n    pretty: true\n")
		var probe providerConsumerProbe
		inst, _ := observabilityAssemblyStart(t, cfg, func(Config) []core.Module {
			return []core.Module{providerConsumerModule(&probe)}
		})
		if probe.tracer == nil || probe.meter == nil {
			t.Errorf("resolved providers = tracer %v, meter %v; want both non-nil", probe.tracer, probe.meter)
		}
		for _, name := range []string{otel.ModuleName, stdout.ModuleName} {
			if _, present := inst.registry.Lookup(name); !present {
				t.Errorf("module %s is not registered", name)
			}
			if !inst.registry.Participating(name) {
				t.Errorf("module %s is not participating", name)
			}
		}
		if _, present := inst.registry.Lookup(otlp.ModuleName); present {
			t.Errorf("unrequested module %s is registered", otlp.ModuleName)
		}
		if got := core.ResolveAll[observability.SpanExporter](inst.registry); len(got) != 1 {
			t.Errorf("SpanExporter providers = %d, want 1 from stdout", len(got))
		}
		if got := core.ResolveAll[observability.MetricExporter](inst.registry); len(got) != 1 {
			t.Errorf("MetricExporter providers = %d, want 1 from stdout", len(got))
		}
	})

	t.Run("metrics module with otel provider", func(t *testing.T) {
		cfg := observabilityAssemblyLoadedConfig(t,
			"observe:\n  enabled: true\n  metrics: true\nobservability:\n  otel: {}\n")
		var metricsProbe metricsConsumerProbe
		var providerProbe providerConsumerProbe
		inst, _ := observabilityAssemblyStart(t, cfg, func(Config) []core.Module {
			return []core.Module{
				metricsRequiredConsumerModule(&metricsProbe),
				providerConsumerModule(&providerProbe),
			}
		})
		if providerProbe.meter == nil || providerProbe.tracer == nil {
			t.Errorf("resolved providers = tracer %v, meter %v; want both non-nil", providerProbe.tracer, providerProbe.meter)
		}
		for _, name := range []string{metrics.ModuleName, otel.ModuleName} {
			if !inst.registry.Participating(name) {
				t.Errorf("module %s is not participating", name)
			}
		}
		if got := metricsProbe.histograms; len(got) != 1 || got[0].Name != "devflow_tick_duration_seconds" || got[0].Count != 2 || got[0].Sum != 0.75 {
			t.Errorf("histograms = %+v, want one devflow_tick_duration_seconds count 2 sum 0.75", got)
		}
	})
}

func TestStartRegistryNoObservabilityUnchanged(t *testing.T) {
	cfg := observabilityAssemblyLoadedConfig(t, "observe:\n  enabled: false\n")
	if !cfg.TrainEnabled || cfg.Observe.Enabled {
		t.Fatalf("loaded train/observe = %v/%v, want train default true and observe explicitly false", cfg.TrainEnabled, cfg.Observe.Enabled)
	}
	inst, dir := observabilityAssemblyStart(t, cfg, observabilityAssemblyDefaultModules)

	client := startTestHTTPClient(t)
	startTestAssertHealthy(t, client, inst)
	for _, path := range []string{
		"/api/v1/observe/trains",
		"/api/v1/observe/trains/main/changes",
		"/api/v1/observe/report",
		"/api/v1/observe/metrics",
	} {
		resp := startTestDo(client, http.MethodGet, "http://"+inst.Addr()+path, nil)
		if resp.err != nil {
			t.Fatalf("GET %s: %v", path, resp.err)
		}
		if resp.status != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want %d; body %q", path, resp.status, http.StatusNotFound, resp.body)
		}
	}

	for _, record := range startTestLogRecords(t, dir) {
		message, _ := record["msg"].(string)
		if !strings.Contains(message, "chain is assembled") {
			continue
		}
		chain, _ := record["chain"].(string)
		if strings.Contains(chain, "observability.") || strings.Contains(chain, "otel") {
			t.Errorf("endpoint chain includes observability middleware without configuration: %q", chain)
		}
	}
}
