package train

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
)

type serviceTestPanicClock struct{}

func (serviceTestPanicClock) Now() time.Time {
	panic("service_test: clock.Now called during New")
}

func (serviceTestPanicClock) After(time.Duration) <-chan time.Time {
	panic("service_test: clock.After called during New")
}

type serviceTestClock struct {
	now time.Time
}

func (c *serviceTestClock) Now() time.Time {
	return c.now
}

func (*serviceTestClock) After(time.Duration) <-chan time.Time {
	return nil
}

type serviceTestRecorder struct {
	names   []string
	labels  []map[string]string
	seconds []float64
}

func (r *serviceTestRecorder) RecordHistogram(name string, labels map[string]string, seconds float64) {
	r.names = append(r.names, name)
	r.labels = append(r.labels, labels)
	r.seconds = append(r.seconds, seconds)
}

var _ metrics.Recorder = (*serviceTestRecorder)(nil)

type serviceTestProjectRecorder struct {
	metrics.Recorder
	project string
}

func (r *serviceTestProjectRecorder) RecordHistogram(name string, labels map[string]string, seconds float64) {
	cloned := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		cloned[k] = v
	}
	cloned["project"] = r.project
	r.Recorder.RecordHistogram(name, cloned, seconds)
}

func serviceTestRequireMetricsNoop(t *testing.T, rec metrics.Recorder) metrics.Reader {
	t.Helper()
	if rec == nil {
		t.Fatal("recorder = nil, want metrics noop")
	}
	reader, ok := rec.(metrics.Reader)
	if !ok {
		t.Fatalf("recorder %T does not implement metrics.Reader", rec)
	}
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("initial histograms = %v, want empty slice", got)
	}
	rec.RecordHistogram("devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.25)
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("histograms after record = %v, want empty slice", got)
	}
	return reader
}

type serviceTestPanicExternal struct {
	external.Service
}

type serviceTestBackground struct {
	name string
}

func (*serviceTestBackground) Start(context.Context) error    { return nil }
func (*serviceTestBackground) Stop(context.Context) error     { return nil }
func (*serviceTestBackground) WaitIdle(context.Context) error { return nil }

type githubForTestClient struct {
	github.Client
}

type githubForTestFactory struct {
	views   map[string]github.Client
	targets []string
}

func (f *githubForTestFactory) View(target string) github.Client {
	f.targets = append(f.targets, target)
	if f.views == nil {
		return nil
	}
	return f.views[target]
}

func serviceTestValidConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	return cfg
}

func serviceTestProject() external.Project {
	return external.Project{ID: 7, Name: "acme/app", Target: "main"}
}

func serviceTestDefaultSeams() runtimeHooks {
	return runtimeHooks{
		stages:           noopTickStages{},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

func serviceTestSetSeams(t *testing.T, seams runtimeHooks) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

// TestServiceNewValidAndDefaults checks construction, normalized config, default
// dependencies and initialized runtime state without external I/O.
func TestServiceNewValidAndDefaults(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	clk := serviceTestPanicClock{}
	project := serviceTestProject()
	svc, err := New(Options{
		Project:  project,
		Config:   serviceTestValidConfig(),
		External: serviceTestPanicExternal{},
		Clock:    clk,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)

	if svc.project != project {
		t.Errorf("project = %+v, want %+v", svc.project, project)
	}
	if svc.cfg.DefaultTarget != "main" || len(svc.cfg.AllowedTargets) != 1 || svc.cfg.AllowedTargets[0] != "main" {
		t.Errorf("normalized config = %+v, want AllowedTargets [main]", svc.cfg)
	}
	if svc.logger != slog.Default() {
		t.Error("logger is not slog.Default()")
	}
	if svc.clock != clk {
		t.Errorf("clock = %#v, want injected clock", svc.clock)
	}
	serviceTestRequireMetricsNoop(t, svc.recorder)

	if svc.db != nil || svc.store != nil {
		t.Errorf("db/store = %v/%v, want nil without Options.DB", svc.db, svc.store)
	}
	if svc.external == nil {
		t.Error("external = nil, want injected service preserved")
	}
	if svc.githubClient != nil || svc.githubFactory != nil {
		t.Error("github client/factory initialized without options")
	}
	if svc.regLocks == nil || svc.reservedTargets == nil || svc.actors == nil || svc.retiring == nil || svc.workLocks == nil {
		t.Error("runtime maps are not all initialized")
	}
	if svc.workCtx == nil || svc.workCtx.Err() != nil {
		t.Errorf("workCtx = %v, want live context", svc.workCtx)
	}
	if svc.workCancel == nil {
		t.Error("workCancel = nil, want cancel function")
	}
	if svc.pushTimeout != 30*time.Second || svc.judgmentTimeout != 15*time.Second ||
		svc.landingWait != 45*time.Second || svc.submitTimeout != 60*time.Second {
		t.Errorf("timeouts = %s/%s/%s/%s", svc.pushTimeout, svc.judgmentTimeout, svc.landingWait, svc.submitTimeout)
	}
	if len(svc.extensions) != 0 || len(svc.startedExtensions) != 0 {
		t.Errorf("extensions = %d/%d, want 0/0", len(svc.extensions), len(svc.startedExtensions))
	}
	if _, ok := svc.tickExtension.(noopTickExtension); !ok {
		t.Errorf("tickExtension = %T, want noopTickExtension", svc.tickExtension)
	}
	if _, ok := svc.stages().(noopTickStages); !ok {
		t.Errorf("stages() = %T, want noopTickStages", svc.stages())
	}
	if svc.arb != nil || svc.act != nil || svc.statusSource != nil {
		t.Error("runtime hooks initialized arbiter/action/status without providers")
	}
	if svc.voidSegmentHook != nil || svc.pendingActionHook != nil || svc.targetMissingHook != nil || svc.landedHook != nil {
		t.Error("post-commit hooks initialized without a provider")
	}
	if svc.failureArbiter() != nil || svc.failureActionExecutor() != nil {
		t.Error("hook accessors returned non-nil without providers")
	}

	defaultSvc, err := New(Options{Project: project, Config: serviceTestValidConfig()})
	if err != nil {
		t.Fatalf("New() with default clock error = %v", err)
	}
	t.Cleanup(defaultSvc.workCancel)
	if defaultSvc.clock == nil {
		t.Fatal("default clock = nil")
	}
	now := defaultSvc.clock.Now()
	if now.IsZero() || now.Location() != time.UTC {
		t.Errorf("default clock Now() = %v, want non-zero UTC", now)
	}
}

// TestServiceDefaultRecorderUsesMetricsNoop checks a directly constructed
// Service discards metrics through the shared no-op recorder and reader.
func TestServiceDefaultRecorderUsesMetricsNoop(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	svc, err := New(Options{Project: serviceTestProject(), Config: serviceTestValidConfig()})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	serviceTestRequireMetricsNoop(t, svc.recorder)
}

// TestServiceMetricsNoopRecorderInjectedFromSharedMetrics checks
// metrics.NewNoop can be injected directly into Options.Recorder and discards
// tick samples through both the Service and Reader paths.
func TestServiceMetricsNoopRecorderInjectedFromSharedMetrics(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	noop, reader := metrics.NewNoop()
	shared := noop
	restRecorder := shared
	back := restRecorder
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	clk := &serviceTestClock{now: base}
	svc, err := New(Options{
		Project:  serviceTestProject(),
		Config:   serviceTestValidConfig(),
		Clock:    clk,
		Recorder: back,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	if svc.recorder != noop {
		t.Fatalf("service recorder = %#v, want injected metrics.NewNoop recorder", svc.recorder)
	}
	clk.now = base.Add(250 * time.Millisecond)
	svc.recordTickDuration("main", base)
	svc.recordTickDuration("main", base.Add(time.Second))
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("histograms = %v, want empty slice", got)
	}
	serviceTestRequireMetricsNoop(t, svc.recorder)
}

// TestServiceTickRecordsWithMetricsRecorder checks tick duration recording
// keeps the target label when the Service uses a metrics.Recorder.
func TestServiceTickRecordsWithMetricsRecorder(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	clk := &serviceTestClock{now: base}
	rec := &serviceTestRecorder{}
	svc, err := New(Options{
		Project:  serviceTestProject(),
		Config:   serviceTestValidConfig(),
		Clock:    clk,
		Recorder: rec,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	clk.now = base.Add(250 * time.Millisecond)
	svc.recordTickDuration("main", base)
	if len(rec.names) != 1 || rec.names[0] != "devflow_tick_duration_seconds" {
		t.Fatalf("recorded names = %v, want [devflow_tick_duration_seconds]", rec.names)
	}
	if len(rec.labels) != 1 || len(rec.labels[0]) != 1 || rec.labels[0]["target"] != "main" {
		t.Fatalf("recorded labels = %v, want target=main only", rec.labels)
	}
	if len(rec.seconds) != 1 || rec.seconds[0] != 0.25 {
		t.Fatalf("recorded seconds = %v, want [0.25]", rec.seconds)
	}

	realRecorder, reader := metrics.NewWithMeterProvider(nil, nil)
	wrapped := &serviceTestProjectRecorder{Recorder: realRecorder, project: serviceTestProject().Name}
	recordedSvc, err := New(Options{
		Project:  serviceTestProject(),
		Config:   serviceTestValidConfig(),
		Clock:    clk,
		Recorder: wrapped,
	})
	if err != nil {
		t.Fatalf("New() with metrics recorder error = %v", err)
	}
	t.Cleanup(recordedSvc.workCancel)
	recordedSvc.recordTickDuration("main", base)
	histograms := reader.Histograms()
	if len(histograms) != 1 {
		t.Fatalf("histograms = %+v, want one tick histogram", histograms)
	}
	got := histograms[0]
	if got.Name != "devflow_tick_duration_seconds" || got.Count != 1 || got.Sum != 0.25 {
		t.Fatalf("tick histogram name=%q count=%d sum=%v, want devflow_tick_duration_seconds 1 0.25", got.Name, got.Count, got.Sum)
	}
	if !reflect.DeepEqual(got.Labels, map[string]string{"target": "main", "project": "acme/app"}) {
		t.Fatalf("tick histogram labels = %v, want target=main project=acme/app", got.Labels)
	}
}

// TestServiceWithoutMetricsRecorderRecordsNoHistogramsAndBehaviorUnchanged
// checks a Service with the default no-op recorder produces no readable
// histograms and returns the same status and events as a recording Service.
func TestServiceWithoutMetricsRecorderRecordsNoHistogramsAndBehaviorUnchanged(t *testing.T) {
	defaultEnv := newEventsTestEnv(t, nil)
	reader := serviceTestRequireMetricsNoop(t, defaultEnv.svc.recorder)
	defaultStatus, err := defaultEnv.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status() with default recorder error = %v", err)
	}
	defaultEvents, err := defaultEnv.svc.ReadEvents(context.Background(), EventsQuery{Target: "main"})
	if err != nil {
		t.Fatalf("ReadEvents() with default recorder error = %v", err)
	}
	defaultEnv.svc.recordTickDuration("main", defaultEnv.clk.Now())
	if got := reader.Histograms(); len(got) != 0 {
		t.Fatalf("histograms after tick = %v, want none", got)
	}

	recordedEnv := newEventsTestEnv(t, nil)
	rec := &serviceTestRecorder{}
	recordedEnv.svc.recorder = rec
	recordedStatus, err := recordedEnv.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status() with recorder error = %v", err)
	}
	recordedEvents, err := recordedEnv.svc.ReadEvents(context.Background(), EventsQuery{Target: "main"})
	if err != nil {
		t.Fatalf("ReadEvents() with recorder error = %v", err)
	}
	if !reflect.DeepEqual(defaultStatus, recordedStatus) {
		t.Errorf("status changed without recorder: default=%+v recorded=%+v", defaultStatus, recordedStatus)
	}
	if !reflect.DeepEqual(defaultEvents, recordedEvents) {
		t.Errorf("events changed without recorder: default=%+v recorded=%+v", defaultEvents, recordedEvents)
	}
}

// TestServiceOptionsConfigValidation checks invalid Config values return
// apperr config errors naming the offending key.
func TestServiceOptionsConfigValidation(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	zero := 0
	cases := []struct {
		name    string
		config  func() Config
		wantKey string
	}{
		{name: "missing default target", config: func() Config { return Config{} }, wantKey: "train.default-target"},
		{name: "default target not allowed", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.AllowedTargets = []string{"main"}
			cfg.DefaultTarget = "release"
			return cfg
		}, wantKey: "train.default-target"},
		{name: "poll interval", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.PollInterval = 0
			return cfg
		}, wantKey: "train.poll-interval"},
		{name: "max targets", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.MaxTargets = 0
			return cfg
		}, wantKey: "train.max-targets"},
		{name: "train capacity", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.TrainCapacity = 0
			return cfg
		}, wantKey: "train.train-capacity"},
		{name: "max concurrent jobs", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.MaxConcurrentJobs = &zero
			return cfg
		}, wantKey: "train.max-concurrent-jobs"},
		{name: "history retention", config: func() Config {
			cfg := serviceTestValidConfig()
			cfg.HistoryRetention = time.Hour
			return cfg
		}, wantKey: "train.history-retention"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := New(Options{Project: serviceTestProject(), Config: tc.config()})
			if svc != nil {
				t.Errorf("New() service = %v, want nil", svc)
			}
			if err == nil {
				t.Fatal("New() error = nil, want apperr config-error")
			}
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
				t.Fatalf("New() error = %T %v, want *apperr.Error config-error", err, err)
			}
			key, _, _, ok := configErr.ConfigParts()
			if !ok || key != tc.wantKey {
				t.Errorf("ConfigParts key = %q (ok=%v), want %q", key, ok, tc.wantKey)
			}
		})
	}
}

// TestServiceOptionsProjectValidation checks missing or invalid project fields
// are rejected with an error naming the field.
func TestServiceOptionsProjectValidation(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	cases := []struct {
		name  string
		proj  external.Project
		field string
	}{
		{name: "zero ID", proj: external.Project{ID: 0, Name: "acme/app", Target: "main"}, field: "project.ID"},
		{name: "negative ID", proj: external.Project{ID: -1, Name: "acme/app", Target: "main"}, field: "project.ID"},
		{name: "empty name", proj: external.Project{ID: 7, Name: "", Target: "main"}, field: "project.Name"},
		{name: "blank name", proj: external.Project{ID: 7, Name: " \t", Target: "main"}, field: "project.Name"},
		{name: "empty target", proj: external.Project{ID: 7, Name: "acme/app", Target: ""}, field: "project.Target"},
		{name: "blank target", proj: external.Project{ID: 7, Name: "acme/app", Target: " \n"}, field: "project.Target"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := New(Options{Project: tc.proj, Config: serviceTestValidConfig()})
			if svc != nil {
				t.Errorf("New() service = %v, want nil", svc)
			}
			if err == nil {
				t.Fatal("New() error = nil")
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("New() error = %q, want field %q", err, tc.field)
			}
		})
	}
}

// TestServiceOptionsOverridesAndNormalize checks injected options are preserved
// and normalized config values are copied from the caller.
func TestServiceOptionsOverridesAndNormalize(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	db := newStoreTestDB(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := &serviceTestClock{now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	rec := &serviceTestRecorder{}
	client := &githubForTestClient{}
	factory := &githubForTestFactory{}
	maxJobs := 3
	cfg := serviceTestValidConfig()
	cfg.AllowedTargets = []string{"main", "release/*"}
	cfg.SelfHostedLabels = []string{"linux"}
	cfg.MaxConcurrentJobs = &maxJobs
	project := external.Project{ID: 11, Name: "acme/override", Target: "main"}

	svc, err := New(Options{
		Project:       project,
		Config:        cfg,
		DB:            db,
		External:      serviceTestPanicExternal{},
		Logger:        logger,
		Clock:         clk,
		Recorder:      rec,
		GitHub:        client,
		GitHubFactory: factory,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)

	maxJobs = 99
	cfg.AllowedTargets[0] = "changed"
	cfg.SelfHostedLabels[0] = "changed"
	if svc.cfg.MaxConcurrentJobs == nil || *svc.cfg.MaxConcurrentJobs != 3 {
		t.Errorf("MaxConcurrentJobs = %v, want isolated copy of 3", svc.cfg.MaxConcurrentJobs)
	}
	if svc.cfg.AllowedTargets[0] != "main" || svc.cfg.SelfHostedLabels[0] != "linux" {
		t.Errorf("config slices mutated through options: AllowedTargets=%v SelfHostedLabels=%v", svc.cfg.AllowedTargets, svc.cfg.SelfHostedLabels)
	}
	if svc.project != project || svc.db != db {
		t.Errorf("project/db not preserved: %+v/%v", svc.project, svc.db)
	}
	if svc.store == nil || svc.store.db != db {
		t.Errorf("store = %#v, want store wrapping DB", svc.store)
	}
	if svc.external == nil {
		t.Error("external = nil, want injected service preserved")
	}
	if svc.logger != logger {
		t.Error("logger not preserved")
	}
	if svc.clock != clk {
		t.Error("clock not preserved")
	}
	if svc.recorder != rec {
		t.Error("recorder not preserved")
	}
	rec.RecordHistogram("sample", map[string]string{"target": "main"}, 1.5)
	if len(rec.names) != 1 || rec.names[0] != "sample" || rec.labels[0]["target"] != "main" || rec.seconds[0] != 1.5 {
		t.Errorf("recorded sample = %v %v %v", rec.names, rec.labels, rec.seconds)
	}
	if svc.githubClient != client || svc.githubFactory != factory {
		t.Error("GitHub client/factory not preserved")
	}
	if got := svc.githubFor("feature"); got != client {
		t.Errorf("githubFor with both client and factory = %v, want injected client", got)
	}
}

// TestRuntimeStateWireRuntimeHooks checks hook construction order, installed
// runtime fields and fixed extension order.
func TestRuntimeStateWireRuntimeHooks(t *testing.T) {
	arb := &seamTestArbiter{}
	act := &seamTestAction{}
	tickExt := seamTestExtension{}
	status := seamTestStatus{}
	voidHook := seamTestVoidedHook{}
	pendingHook := seamTestPendingHook{}
	targetMissing := seamTestTargetMissingHook{}
	landed := seamTestLandedHook{}
	cleanup := &serviceTestBackground{name: "cleanup"}
	poller := &serviceTestBackground{name: "capacity"}
	follower := &serviceTestBackground{name: "follower"}
	var order []string
	var bootstrapSvc *Service
	seams := runtimeHooks{
		stages: seamTestStages{},
		runTick: func(*targetActor, context.Context) error {
			return nil
		},
		tryTick: func(*targetActor, context.Context) (bool, error) {
			return false, nil
		},
		bootstrapRuntime: func(s *Service, _ context.Context) {
			bootstrapSvc = s
		},
		newArbiter: func(s *Service) failureArbiterRuntime {
			order = append(order, "arbiter")
			if s == nil {
				t.Error("newArbiter received nil service")
			}
			return arb
		},
		newActionExecutor: func(s *Service) actionRuntime {
			order = append(order, "action")
			if s == nil {
				t.Error("newActionExecutor received nil service")
			}
			return act
		},
		registerCheckActions: func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) {
			order = append(order, "checks")
			if s == nil || gotArb != arb || gotAct != act {
				t.Errorf("registerCheckActions args = %v/%v/%v", s, gotArb, gotAct)
			}
		},
		newTickExtension: func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) tickExtension {
			order = append(order, "tick-extension")
			if s == nil || gotArb != arb || gotAct != act {
				t.Errorf("newTickExtension args = %v/%v/%v", s, gotArb, gotAct)
			}
			return tickExt
		},
		newPostCommitHooks: func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) runtimePostCommitHooks {
			order = append(order, "post-commit")
			if s == nil || gotArb != arb || gotAct != act {
				t.Errorf("newPostCommitHooks args = %v/%v/%v", s, gotArb, gotAct)
			}
			return runtimePostCommitHooks{
				Voided:        voidHook,
				Pending:       pendingHook,
				TargetMissing: targetMissing,
				Landed:        landed,
			}
		},
		newStatusSource: func(s *Service) statusSource {
			order = append(order, "status")
			if s == nil {
				t.Error("newStatusSource received nil service")
			}
			return status
		},
		newCleanupLoop: func(s *Service) backgroundService {
			order = append(order, "cleanup")
			if s == nil {
				t.Error("newCleanupLoop received nil service")
			}
			return cleanup
		},
		newCapacityPoller: func(s *Service, gotArb failureArbiterRuntime) backgroundService {
			order = append(order, "capacity")
			if s == nil || gotArb != arb {
				t.Errorf("newCapacityPoller args = %v/%v", s, gotArb)
			}
			return poller
		},
		newRunFollower: func(s *Service) backgroundService {
			order = append(order, "follower")
			if s == nil {
				t.Error("newRunFollower received nil service")
			}
			return follower
		},
	}
	serviceTestSetSeams(t, seams)

	svc, err := New(Options{Project: serviceTestProject(), Config: serviceTestValidConfig()})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)

	wantOrder := "arbiter,action,checks,tick-extension,post-commit,status,cleanup,capacity,follower"
	if got := strings.Join(order, ","); got != wantOrder {
		t.Errorf("hook order = %s, want %s", got, wantOrder)
	}
	if svc.arb != arb || svc.act != act || svc.failureArbiter() != arb || svc.failureActionExecutor() != act {
		t.Error("arbiter/action fields or accessors do not match hook results")
	}
	if svc.tickExtension != tickExt {
		t.Errorf("tickExtension = %v, want hook extension", svc.tickExtension)
	}
	if svc.statusSource != status {
		t.Errorf("statusSource = %v, want hook status source", svc.statusSource)
	}
	if svc.voidSegmentHook != voidHook || svc.pendingActionHook != pendingHook ||
		svc.targetMissingHook != targetMissing || svc.landedHook != landed {
		t.Error("post-commit hook fields do not match hook results")
	}
	if len(svc.extensions) != 4 {
		t.Fatalf("extensions len = %d, want 4", len(svc.extensions))
	}
	if svc.extensions[0] != cleanup || svc.extensions[1] != act || svc.extensions[2] != poller || svc.extensions[3] != follower {
		t.Errorf("extensions order = %#v, want cleanup, action, capacity, follower", svc.extensions)
	}
	if _, ok := svc.stages().(seamTestStages); !ok {
		t.Errorf("stages() = %T, want seamTestStages", svc.stages())
	}
	svc.bootstrapRuntime(context.Background())
	if bootstrapSvc != svc {
		t.Error("bootstrapRuntime hook did not receive service")
	}
}

// TestRuntimeStateNilHooksAreSafe checks zero or nil-returning runtime hooks
// leave a usable Service without arbiter, action or extension state.
func TestRuntimeStateNilHooksAreSafe(t *testing.T) {
	serviceTestSetSeams(t, runtimeHooks{})
	svc, err := New(Options{Project: serviceTestProject(), Config: serviceTestValidConfig()})
	if err != nil {
		t.Fatalf("New() with zero hooks error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	if svc.arb != nil || svc.act != nil || svc.statusSource != nil {
		t.Error("zero hooks produced runtime providers")
	}
	if svc.failureArbiter() != nil || svc.failureActionExecutor() != nil {
		t.Error("zero hooks produced arbiter/action accessors")
	}
	if svc.tickExtension == nil {
		t.Fatal("tickExtension = nil with zero hooks, want noop")
	}
	if _, ok := svc.tickExtension.(noopTickExtension); !ok {
		t.Errorf("tickExtension = %T, want noopTickExtension", svc.tickExtension)
	}
	if len(svc.extensions) != 0 {
		t.Errorf("extensions = %d, want 0", len(svc.extensions))
	}
	if _, ok := svc.stages().(noopTickStages); !ok {
		t.Errorf("stages() = %T, want noopTickStages", svc.stages())
	}
	svc.bootstrapRuntime(context.Background())
	actor := &targetActor{s: svc}
	if runErr := actor.runTick(context.Background()); runErr != nil {
		t.Errorf("runTick with zero hooks = %v, want nil", runErr)
	}
	if ran, tickErr := actor.tryTick(context.Background()); tickErr != nil || ran {
		t.Errorf("tryTick with zero hooks = (%v, %v), want (false, nil)", ran, tickErr)
	}

	serviceTestSetSeams(t, runtimeHooks{
		newArbiter:        func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor: func(*Service) actionRuntime { return nil },
		newTickExtension:  func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil },
		newCleanupLoop:    func(*Service) backgroundService { return nil },
		newCapacityPoller: func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:    func(*Service) backgroundService { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
	})
	svc2, err := New(Options{Project: serviceTestProject(), Config: serviceTestValidConfig()})
	if err != nil {
		t.Fatalf("New() with nil-returning hooks error = %v", err)
	}
	t.Cleanup(svc2.workCancel)
	if len(svc2.extensions) != 0 {
		t.Errorf("extensions = %d, want nil-returning hooks skipped", len(svc2.extensions))
	}
	if _, ok := svc2.tickExtension.(noopTickExtension); !ok {
		t.Errorf("tickExtension = %T, want noop fallback", svc2.tickExtension)
	}
}

// TestRepoKeyUsesProjectID checks the project repository key is stable by ID
// and nil-safe.
func TestRepoKeyUsesProjectID(t *testing.T) {
	serviceTestSetSeams(t, serviceTestDefaultSeams())
	first, err := New(Options{
		Project: external.Project{ID: 42, Name: "acme/first", Target: "main"},
		Config:  serviceTestValidConfig(),
	})
	if err != nil {
		t.Fatalf("New() first error = %v", err)
	}
	t.Cleanup(first.workCancel)
	if got := first.repoKey(); got != "project:42" {
		t.Errorf("repoKey() = %q, want project:42", got)
	}
	renamed, err := New(Options{
		Project: external.Project{ID: 42, Name: "acme/renamed", Target: "release"},
		Config:  serviceTestValidConfig(),
	})
	if err != nil {
		t.Fatalf("New() renamed error = %v", err)
	}
	t.Cleanup(renamed.workCancel)
	if renamed.repoKey() != first.repoKey() {
		t.Errorf("repoKey changed on rename: %q vs %q", renamed.repoKey(), first.repoKey())
	}
	other, err := New(Options{
		Project: external.Project{ID: 43, Name: "acme/first", Target: "main"},
		Config:  serviceTestValidConfig(),
	})
	if err != nil {
		t.Fatalf("New() other error = %v", err)
	}
	t.Cleanup(other.workCancel)
	if other.repoKey() == first.repoKey() || other.repoKey() != "project:43" {
		t.Errorf("repoKey() other = %q, want project:43", other.repoKey())
	}
	var nilSvc *Service
	if got := nilSvc.repoKey(); got != "" {
		t.Errorf("nil repoKey() = %q, want empty", got)
	}
}

// TestGitHubForTargetSelection checks client override, per-target factory
// views, config/project target fallback and absent client behavior.
func TestGitHubForTargetSelection(t *testing.T) {
	var nilSvc *Service
	if got := nilSvc.githubFor("main"); got != nil {
		t.Errorf("nil service githubFor = %v, want nil", got)
	}
	if got := (&Service{}).githubFor("main"); got != nil {
		t.Errorf("empty service githubFor = %v, want nil", got)
	}

	client := &githubForTestClient{}
	factory := &githubForTestFactory{}
	both := &Service{
		project:       external.Project{Target: "release"},
		cfg:           Config{DefaultTarget: "main"},
		githubClient:  client,
		githubFactory: factory,
	}
	for _, target := range []string{"main", "feature/x", ""} {
		if got := both.githubFor(target); got != client {
			t.Errorf("githubFor(%q) = %v, want injected client", target, got)
		}
	}
	if len(factory.targets) != 0 {
		t.Errorf("factory called %v times despite injected client", len(factory.targets))
	}

	viewMain := &githubForTestClient{}
	viewFeature := &githubForTestClient{}
	viewRelease := &githubForTestClient{}
	factory.views = map[string]github.Client{
		"main":      viewMain,
		"feature/x": viewFeature,
		"release":   viewRelease,
	}
	fromConfig := &Service{
		project:       external.Project{Target: "release"},
		cfg:           Config{DefaultTarget: "main"},
		githubFactory: factory,
	}
	if got := fromConfig.githubFor("feature/x"); got != viewFeature {
		t.Errorf("githubFor(feature/x) = %v, want viewFeature", got)
	}
	if got := fromConfig.githubFor(""); got != viewMain {
		t.Errorf("githubFor(\"\") = %v, want config default target view", got)
	}
	factory.targets = nil
	fromProject := &Service{
		project:       external.Project{Target: "release"},
		githubFactory: factory,
	}
	if got := fromProject.githubFor(""); got != viewRelease {
		t.Errorf("githubFor(\"\") with project target = %v, want viewRelease", got)
	}
	if got := strings.Join(factory.targets, ","); got != "release" {
		t.Errorf("factory target = %q, want release", got)
	}

	serviceTestSetSeams(t, serviceTestDefaultSeams())
	newSvc, err := New(Options{
		Project:       serviceTestProject(),
		Config:        serviceTestValidConfig(),
		GitHubFactory: factory,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(newSvc.workCancel)
	if got := newSvc.githubFor(""); got != viewMain {
		t.Errorf("New service githubFor(\"\") = %v, want viewMain", got)
	}
}
