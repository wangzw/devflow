package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/observability"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/wangzw/devflow/internal/metrics"
)

func moduleResolveCapabilities(reg *core.Registry) (metrics.Recorder, metrics.Reader, error) {
	recAny, err := reg.Resolve((*metrics.Recorder)(nil))
	if err != nil {
		return nil, nil, fmt.Errorf("resolve Recorder: %w", err)
	}
	rec, ok := recAny.(metrics.Recorder)
	if !ok {
		return nil, nil, fmt.Errorf("resolved Recorder has type %T", recAny)
	}
	rdAny, err := reg.Resolve((*metrics.Reader)(nil))
	if err != nil {
		return nil, nil, fmt.Errorf("resolve Reader: %w", err)
	}
	rd, ok := rdAny.(metrics.Reader)
	if !ok {
		return nil, nil, fmt.Errorf("resolved Reader has type %T", rdAny)
	}
	return rec, rd, nil
}

type moduleMeterProvider struct {
	metric.MeterProvider
	mu       sync.Mutex
	scopes   []string
	failures map[string]error
}

func (p *moduleMeterProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	p.mu.Lock()
	p.scopes = append(p.scopes, name)
	p.mu.Unlock()
	return &moduleMeter{Meter: p.MeterProvider.Meter(name, opts...), provider: p}
}

func (p *moduleMeterProvider) failMetric(name string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failures == nil {
		p.failures = make(map[string]error)
	}
	p.failures[name] = err
}

func (p *moduleMeterProvider) meterScopes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.scopes)
}

type moduleMeter struct {
	metric.Meter
	provider *moduleMeterProvider
}

func (m *moduleMeter) Float64Histogram(name string, opts ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	m.provider.mu.Lock()
	err := m.provider.failures[name]
	m.provider.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return m.Meter.Float64Histogram(name, opts...)
}

type moduleTestLogger struct {
	logger *slog.Logger
	mu     sync.Mutex
	named  []string
}

func (l *moduleTestLogger) Named(name string) *slog.Logger {
	l.mu.Lock()
	l.named = append(l.named, name)
	l.mu.Unlock()
	if l.logger == nil {
		return nil
	}
	return l.logger.With(speedlog.ModuleAttrKey, name)
}

func (l *moduleTestLogger) Redaction() speedlog.Redaction { return nil }

func (l *moduleTestLogger) namedNames() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.named)
}

// TestMetricsModuleDescriptorProvidesRecorderAndReader checks the module name,
// optional MeterProvider and speed Logger requirements, and non-exclusive
// Recorder and Reader provisions.
func TestMetricsModuleDescriptorProvidesRecorderAndReader(t *testing.T) {
	t.Parallel()

	if metrics.ModuleName != "metrics" {
		t.Fatalf("ModuleName = %q, want %q", metrics.ModuleName, "metrics")
	}
	desc := metrics.Module()
	if desc.Name != metrics.ModuleName {
		t.Errorf("Name = %q, want %q", desc.Name, metrics.ModuleName)
	}
	wantRequires := []core.Requirement{
		{Token: (*observability.MeterProvider)(nil), Optional: true},
		{Token: (*speedlog.Logger)(nil), Optional: true},
	}
	if !reflect.DeepEqual(desc.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", desc.Requires, wantRequires)
	}
	wantProvides := []core.Provision{
		{Token: (*metrics.Recorder)(nil)},
		{Token: (*metrics.Reader)(nil)},
	}
	if !reflect.DeepEqual(desc.Provides, wantProvides) {
		t.Errorf("Provides = %#v, want %#v", desc.Provides, wantProvides)
	}
	if len(desc.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty", desc.Resources)
	}
	if desc.New == nil {
		t.Fatal("New is nil")
	}
}

// TestMetricsModuleWithoutMeterProvider checks New succeeds without a provider
// and returns one instance providing a recording, readable Recorder and Reader.
func TestMetricsModuleWithoutMeterProvider(t *testing.T) {
	t.Parallel()

	reg := core.New()
	reg.Register(metrics.Module())
	labels := metrics.Labels{"target": "main", "project": "acme/app"}
	err := reg.Drive(context.Background(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{metrics.ModuleName},
		Action: func(_ context.Context, reg *core.Registry) error {
			rec, rd, err := moduleResolveCapabilities(reg)
			if err != nil {
				return err
			}
			if reflect.TypeOf(rec) != reflect.TypeOf(rd) {
				return fmt.Errorf("Recorder and Reader have types %T and %T, want one instance type", rec, rd)
			}
			if reflect.ValueOf(rec).Pointer() != reflect.ValueOf(rd).Pointer() {
				return fmt.Errorf("Recorder and Reader wrap different instances")
			}
			if got := rd.Histograms(); len(got) != 0 {
				return fmt.Errorf("new reader has %d histograms, want 0", len(got))
			}
			rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
			rec.RecordHistogram("devflow_tick_duration_seconds", labels, -1)
			rec.RecordHistogram("devflow_queue_depth", labels, 0.5)
			got := rd.Histograms()
			if len(got) != 1 {
				return fmt.Errorf("got %d histograms, want 1", len(got))
			}
			if got[0].Name != "devflow_tick_duration_seconds" || got[0].Count != 1 || got[0].Sum != 0.5 {
				return fmt.Errorf("unexpected histogram %+v", got[0])
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
}

// TestMetricsModuleUsesMeterProvider checks optional provider and logger
// modules build before metrics, the logger is named metrics, warnings route
// through it or the fallback logger, and samples reach both the provider and
// the in-process reader.
func TestMetricsModuleUsesMeterProvider(t *testing.T) {
	if scenario := os.Getenv(moduleFallbackScenarioEnv); scenario != "" {
		runModuleFallbackScenario(t, scenario)
		return
	}
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	sdkMP := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := sdkMP.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown meter provider: %v", err)
		}
	})
	tracker := &moduleMeterProvider{MeterProvider: sdkMP}
	const providerName = "z-meter-provider"
	const logProviderName = "z-log-provider"
	for _, name := range []string{providerName, logProviderName} {
		if name <= metrics.ModuleName {
			t.Fatalf("test provider name %q must sort after %q", name, metrics.ModuleName)
		}
	}
	logCapture := newOTelLogCapture()
	testLogger := &moduleTestLogger{logger: slog.New(logCapture)}
	if logProviderName >= providerName {
		t.Fatalf("test log provider name %q must sort before %q", logProviderName, providerName)
	}
	reg := core.New()
	var order []string
	reg.Register(core.Module{
		Name:     providerName,
		Provides: []core.Provision{{Token: (*observability.MeterProvider)(nil)}},
		New: func(_ context.Context, _ *core.Registry) (any, error) {
			order = append(order, providerName)
			return tracker, nil
		},
	})
	reg.Register(core.Module{
		Name:     logProviderName,
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		New: func(_ context.Context, _ *core.Registry) (any, error) {
			order = append(order, logProviderName)
			return testLogger, nil
		},
	})
	desc := metrics.Module()
	innerNew := desc.New
	desc.New = func(ctx context.Context, reg *core.Registry) (any, error) {
		order = append(order, metrics.ModuleName)
		return innerNew(ctx, reg)
	}
	reg.Register(desc)
	labels := metrics.Labels{"target": "main", "project": "acme/app"}
	failingName := moduleFallbackFailingMetric
	tracker.failMetric(failingName, errors.New("instrument creation failed"))
	err := reg.Drive(context.Background(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{metrics.ModuleName, providerName, logProviderName},
		Action: func(_ context.Context, reg *core.Registry) error {
			rec, rd, err := moduleResolveCapabilities(reg)
			if err != nil {
				return err
			}
			rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
			rec.RecordHistogram(failingName, labels, 0.25)
			got := rd.Histograms()
			if len(got) != 2 {
				return fmt.Errorf("in-process histograms = %+v, want two samples", got)
			}
			tick, ok := findRecorderHistogramSafe(got, "devflow_tick_duration_seconds", labels)
			if !ok || tick.Count != 1 || tick.Sum != 0.5 {
				return fmt.Errorf("in-process tick histogram = %+v (found %v), want count 1 sum 0.5", tick, ok)
			}
			failed, ok := findRecorderHistogramSafe(got, failingName, labels)
			if !ok || failed.Count != 1 || failed.Sum != 0.25 {
				return fmt.Errorf("in-process failure histogram = %+v (found %v), want count 1 sum 0.25", failed, ok)
			}
			rm := collectResourceMetrics(t, reader)
			hist, ok := findOTelHistogram(t, rm, "devflow_tick_duration_seconds")
			if !ok {
				return fmt.Errorf("provider did not receive tick histogram")
			}
			if len(hist.DataPoints) != 1 || hist.DataPoints[0].Count != 1 || hist.DataPoints[0].Sum != 0.5 {
				return fmt.Errorf("provider histogram points = %+v, want one with count 1 and sum 0.5", hist.DataPoints)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
	if metrics.MeterScopeName != "devflow" {
		t.Errorf("MeterScopeName = %q, want %q", metrics.MeterScopeName, "devflow")
	}
	if got := tracker.meterScopes(); !slices.Equal(got, []string{"devflow"}) {
		t.Errorf("Meter scopes = %v, want [%q]", got, "devflow")
	}
	wantOrder := []string{logProviderName, providerName, metrics.ModuleName}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("construction order = %v, want %v", order, wantOrder)
	}
	if got := testLogger.namedNames(); !slices.Equal(got, []string{metrics.ModuleName}) {
		t.Errorf("Named calls = %v, want [%q]", got, metrics.ModuleName)
	}
	records := logCapture.recordsSnapshot()
	if len(records) != 1 {
		t.Fatalf("captured log records = %d, want 1", len(records))
	}
	warning := records[0]
	if warning.level != slog.LevelWarn {
		t.Errorf("warning level = %v, want %v", warning.level, slog.LevelWarn)
	}
	if warning.message != "OTel histogram instrument creation failed; recording in-process only" {
		t.Errorf("warning message = %q, want instrument creation failure", warning.message)
	}
	if got := warning.attrs["metric"].String(); got != failingName {
		t.Errorf("warning metric = %q, want %q", got, failingName)
	}
	if got := warning.attrs["error"].String(); got != "instrument creation failed" {
		t.Errorf("warning error = %q, want %q", got, "instrument creation failed")
	}
	if got := warning.attrs["module"].String(); got != metrics.ModuleName {
		t.Errorf("warning module = %q, want %q", got, metrics.ModuleName)
	}
	t.Run("fallback-named-returns-nil", func(t *testing.T) {
		output := runModuleFallbackChild(t, "named-nil")
		assertModuleFallbackWarning(t, output, failingName)
	})
	t.Run("fallback-without-log-provider", func(t *testing.T) {
		output := runModuleFallbackChild(t, "no-log-provider")
		assertModuleFallbackWarning(t, output, failingName)
	})
}

const (
	moduleFallbackScenarioEnv   = "DEVFLOW_TEST_METRICS_FALLBACK_SCENARIO"
	moduleFallbackFailingMetric = "devflow_land_wait_seconds"
)

func runModuleFallbackChild(t *testing.T, scenario string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMetricsModuleUsesMeterProvider$")
	cmd.Env = append(os.Environ(), moduleFallbackScenarioEnv+"="+scenario)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fallback scenario %q subprocess failed: %v\n%s", scenario, err, output)
	}
	return string(output)
}

func runModuleFallbackScenario(t *testing.T, scenario string) {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{
		Name:     "failing-meter-provider",
		Provides: []core.Provision{{Token: (*observability.MeterProvider)(nil)}},
		New: func(_ context.Context, _ *core.Registry) (any, error) {
			return otelFailingMeterProvider{}, nil
		},
	})
	participants := []string{metrics.ModuleName, "failing-meter-provider"}
	var nilLogger *moduleTestLogger
	switch scenario {
	case "named-nil":
		nilLogger = &moduleTestLogger{}
		reg.Register(core.Module{
			Name:     "nil-log-provider",
			Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
			New: func(_ context.Context, _ *core.Registry) (any, error) {
				return nilLogger, nil
			},
		})
		participants = append(participants, "nil-log-provider")
	case "no-log-provider":
	default:
		t.Fatalf("unknown fallback scenario %q", scenario)
	}
	reg.Register(metrics.Module())
	labels := metrics.Labels{"target": "main", "project": "acme/app"}
	err := reg.Drive(context.Background(), core.Drive{
		Depth:        core.StageNew,
		Participants: participants,
		Action: func(_ context.Context, reg *core.Registry) error {
			rec, rd, err := moduleResolveCapabilities(reg)
			if err != nil {
				return err
			}
			rec.RecordHistogram(moduleFallbackFailingMetric, labels, 0.25)
			got := rd.Histograms()
			if len(got) != 1 || got[0].Name != moduleFallbackFailingMetric || got[0].Count != 1 || got[0].Sum != 0.25 {
				return fmt.Errorf("in-process histograms = %+v, want one fallback sample", got)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
	if nilLogger != nil {
		if got := nilLogger.namedNames(); !slices.Equal(got, []string{metrics.ModuleName}) {
			t.Fatalf("Named calls = %v, want [%q]", got, metrics.ModuleName)
		}
	}
}

func assertModuleFallbackWarning(t *testing.T, output, metricName string) {
	t.Helper()
	const message = "OTel histogram instrument creation failed; recording in-process only"
	for _, want := range []string{
		"level=WARN",
		message,
		"module=metrics",
		"metric=" + metricName,
		`error="instrument creation failed"`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("fallback warning output missing %q:\n%s", want, output)
		}
	}
	if got := strings.Count(output, message); got != 1 {
		t.Errorf("fallback warning occurrences = %d, want 1:\n%s", got, output)
	}
}

// TestMetricsModuleNotInProcessRegistry checks the package registers nothing
// implicitly and the descriptor works only after explicit registration.
func TestMetricsModuleNotInProcessRegistry(t *testing.T) {
	t.Parallel()

	if desc, ok := core.ProcessRegistry.Lookup(metrics.ModuleName); ok {
		t.Fatalf("ProcessRegistry contains module %q: %+v", metrics.ModuleName, desc)
	}
	for _, m := range core.ProcessRegistry.Modules() {
		if m.Name == metrics.ModuleName {
			t.Fatalf("ProcessRegistry modules include %q", metrics.ModuleName)
		}
	}
	if desc := metrics.Module(); desc.Name != metrics.ModuleName {
		t.Fatalf("Module().Name = %q, want %q", desc.Name, metrics.ModuleName)
	}
	if _, ok := core.ProcessRegistry.Lookup(metrics.ModuleName); ok {
		t.Fatalf("calling Module registered %q in ProcessRegistry", metrics.ModuleName)
	}

	reg := core.New()
	if _, ok := reg.Lookup(metrics.ModuleName); ok {
		t.Fatalf("fresh registry contains module %q before Register", metrics.ModuleName)
	}
	reg.Register(metrics.Module())
	if desc, ok := reg.Lookup(metrics.ModuleName); !ok || desc.Name != metrics.ModuleName {
		t.Fatalf("explicit Register lookup = (%+v, %v), want module %q", desc, ok, metrics.ModuleName)
	}

	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate module_test.go")
	}
	moduleDir := filepath.Dir(filename)
	entries, err := os.ReadDir(moduleDir)
	if err != nil {
		t.Fatalf("read metrics package directory: %v", err)
	}
	sawModule := false
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if name == "module.go" {
			sawModule = true
		}
		file, err := parser.ParseFile(fset, filepath.Join(moduleDir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			if isFunc && fn.Recv == nil && fn.Name.Name == "init" {
				t.Errorf("%s declares init()", name)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			sel, isSel := node.(*ast.SelectorExpr)
			if isSel && sel.Sel.Name == "ProcessRegistry" {
				t.Errorf("%s references ProcessRegistry", name)
			}
			return true
		})
	}
	if !sawModule {
		t.Fatal("module.go not found in metrics package directory")
	}
}
