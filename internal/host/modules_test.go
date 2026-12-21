package host

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedwebui "github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

// TestDefaultModulesOrder checks that the production module list follows the
// business dependency order external, session, train, ledger, notify,
// reconcile, telemetry, stats and dashboard, followed by webui.
func TestDefaultModulesOrder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	modules := DefaultModules(Config{}, clk)
	want := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	if len(modules) != len(want) {
		t.Fatalf("module count = %d, want %d", len(modules), len(want))
	}
	for i, module := range modules {
		if module.Name != want[i] {
			t.Errorf("module %d name = %q, want %q", i, module.Name, want[i])
		}
		if module.New == nil {
			t.Errorf("module %s has no New", want[i])
		}
	}
}

// TestDefaultModulesOptions checks through DefaultModules that every module
// Options field comes from the matching Config field and receives the clock.
func TestDefaultModulesOptions(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	wantPollInterval := 17 * time.Second
	wantGitHubAPI := "http://127.0.0.1:4567"
	wantRules := "/etc/devflow/rules.yaml"
	wantInterval := 23 * time.Second
	wantGrace := 29 * time.Minute
	wantRetention := 31 * time.Hour
	wantTelemetryRetention := 43 * time.Hour

	c := Config{}
	c.External.PollInterval = wantPollInterval
	c.External.GitHubAPI = wantGitHubAPI
	c.Reconcile.Rules = wantRules
	c.Reconcile.Interval = wantInterval
	c.Reconcile.Grace = wantGrace
	c.Notify.Retention = wantRetention
	c.Telemetry.Retention = wantTelemetryRetention

	var gotExternal external.Options
	var gotSession session.Options
	var gotTrain train.ModuleOptions
	var gotTelemetry telemetry.Options
	var gotLedger ledger.Options
	var gotNotify notify.Options
	var gotReconcile reconcile.Options
	var gotStats stats.Options
	var gotDashboard dashboard.Options
	var gotWebUIFS fs.FS
	calls := map[string]int{}
	ctors := moduleConstructors{
		external: func(o external.Options) core.Module {
			calls["external"]++
			gotExternal = o
			return core.Module{Name: external.ModuleName}
		},
		session: func(o session.Options) core.Module {
			calls["session"]++
			gotSession = o
			return core.Module{Name: session.ModuleName}
		},
		train: func(o train.ModuleOptions) core.Module {
			calls["train"]++
			gotTrain = o
			return core.Module{Name: train.ModuleName}
		},
		telemetry: func(o telemetry.Options) core.Module {
			calls["telemetry"]++
			gotTelemetry = o
			return core.Module{Name: telemetry.ModuleName}
		},
		ledger: func(o ledger.Options) core.Module {
			calls["ledger"]++
			gotLedger = o
			return core.Module{Name: ledger.ModuleName}
		},
		notify: func(o notify.Options) core.Module {
			calls["notify"]++
			gotNotify = o
			return core.Module{Name: notify.ModuleName}
		},
		reconcile: func(o reconcile.Options) core.Module {
			calls["reconcile"]++
			gotReconcile = o
			return core.Module{Name: reconcile.ModuleName}
		},
		stats: func(o stats.Options) core.Module {
			calls["stats"]++
			gotStats = o
			return core.Module{Name: stats.ModuleName}
		},
		dashboard: func(o dashboard.Options) core.Module {
			calls["dashboard"]++
			gotDashboard = o
			return core.Module{Name: dashboard.ModuleName}
		},
		webui: func(assets fs.FS) core.Module {
			calls[speedwebui.ModuleName]++
			gotWebUIFS = assets
			return core.Module{Name: speedwebui.ModuleName}
		},
	}

	original := defaultModuleConstructors
	defaultModuleConstructors = ctors
	t.Cleanup(func() { defaultModuleConstructors = original })

	modules := DefaultModules(c, clk)
	wantNames := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	if len(modules) != len(wantNames) {
		t.Fatalf("module count = %d, want %d", len(modules), len(wantNames))
	}
	for i, module := range modules {
		if module.Name != wantNames[i] {
			t.Errorf("module %d name = %q, want %q", i, module.Name, wantNames[i])
		}
		if calls[wantNames[i]] != 1 {
			t.Errorf("module %s constructor called %d times, want 1", wantNames[i], calls[wantNames[i]])
		}
	}

	if gotExternal.Clock != clock.Clock(clk) {
		t.Errorf("external.Clock is not the supplied clock")
	}
	if gotExternal.PollInterval != wantPollInterval {
		t.Errorf("external.PollInterval = %s, want %s", gotExternal.PollInterval, wantPollInterval)
	}
	if gotExternal.GitHubAPI != wantGitHubAPI {
		t.Errorf("external.GitHubAPI = %q, want %q", gotExternal.GitHubAPI, wantGitHubAPI)
	}
	if gotExternal.GH != "" || gotExternal.Git != "" {
		t.Errorf("external.GH = %q, external.Git = %q, want both empty to look them up from PATH", gotExternal.GH, gotExternal.Git)
	}

	if gotSession.Clock != clock.Clock(clk) {
		t.Errorf("session.Clock is not the supplied clock")
	}
	if gotTrain.Clock != clock.Clock(clk) {
		t.Errorf("train.Clock is not the supplied clock")
	}
	if gotTrain.GitHubAPI != wantGitHubAPI {
		t.Errorf("train.GitHubAPI = %q, want %q", gotTrain.GitHubAPI, wantGitHubAPI)
	}
	if gotTrain.ProjectSyncInterval != 0 {
		t.Errorf("train.ProjectSyncInterval = %s, want 0 for the default", gotTrain.ProjectSyncInterval)
	}
	if gotTrain.ConfigFor == nil {
		t.Fatal("train.ConfigFor = nil, want the effective config method")
	}
	project := external.Project{ID: 7, Name: "owner/repo", Target: "main"}
	gotTrainConfig, err := gotTrain.ConfigFor(project)
	if err != nil {
		t.Fatalf("train.ConfigFor: %v", err)
	}
	wantTrainConfig, err := c.EffectiveTrainConfig(project)
	if err != nil {
		t.Fatalf("EffectiveTrainConfig: %v", err)
	}
	if !reflect.DeepEqual(gotTrainConfig, wantTrainConfig) {
		t.Errorf("train.ConfigFor = %+v, want %+v", gotTrainConfig, wantTrainConfig)
	}
	if gotTelemetry.Clock != clock.Clock(clk) {
		t.Errorf("telemetry.Clock is not the supplied clock")
	}
	if gotTelemetry.Retention != wantTelemetryRetention {
		t.Errorf("telemetry.Retention = %s, want %s", gotTelemetry.Retention, wantTelemetryRetention)
	}
	if gotLedger.Clock != clock.Clock(clk) {
		t.Errorf("ledger.Clock is not the supplied clock")
	}
	if gotNotify.Clock != clock.Clock(clk) {
		t.Errorf("notify.Clock is not the supplied clock")
	}
	if gotNotify.Retention != wantRetention {
		t.Errorf("notify.Retention = %s, want %s", gotNotify.Retention, wantRetention)
	}
	if gotReconcile.Clock != clock.Clock(clk) {
		t.Errorf("reconcile.Clock is not the supplied clock")
	}
	if gotReconcile.Rules != wantRules {
		t.Errorf("reconcile.Rules = %q, want %q", gotReconcile.Rules, wantRules)
	}
	if gotReconcile.Interval != wantInterval {
		t.Errorf("reconcile.Interval = %s, want %s", gotReconcile.Interval, wantInterval)
	}
	if gotReconcile.Grace != wantGrace {
		t.Errorf("reconcile.Grace = %s, want %s", gotReconcile.Grace, wantGrace)
	}
	if gotStats.Clock != clock.Clock(clk) {
		t.Errorf("stats.Clock is not the supplied clock")
	}
	if gotDashboard.Clock != clock.Clock(clk) {
		t.Errorf("dashboard.Clock is not the supplied clock")
	}
	if gotWebUIFS == nil {
		t.Fatal("webui constructor received no file system")
	}
	gotIndex, err := fs.ReadFile(gotWebUIFS, "index.html")
	if err != nil {
		t.Fatalf("webui file system has no index.html at its root: %v", err)
	}
	wantIndex, err := fs.ReadFile(dashboard.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("dashboard.WebFS has no index.html: %v", err)
	}
	if string(gotIndex) != string(wantIndex) {
		t.Error("webui file system does not serve dashboard.WebFS content")
	}
}

func businessLifecycleEvents(events []string, stage string) []string {
	business := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
	}
	out := make([]string, 0, len(business))
	for _, event := range events {
		for _, name := range business {
			if event == stage+" "+name {
				out = append(out, event)
				break
			}
		}
	}
	return out
}

// TestDefaultModulesStartAndStopOrder checks the order speed drives the real
// production modules through Start and Stop, derived from their Requires.
func TestDefaultModulesStartAndStopOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := startTestConfig(dir)
	cfg.External.PollInterval = 24 * time.Hour
	cfg.External.GitHubAPI = "http://127.0.0.1:1"
	rulesPath := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rulesPath, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
	cfg.Reconcile.Rules = rulesPath
	cfg.Reconcile.Interval = 24 * time.Hour
	cfg.Reconcile.Grace = 20 * time.Minute
	cfg.Notify.Retention = 720 * time.Hour
	cfg.Telemetry.Retention = 2160 * time.Hour

	recorder := &startTestRecorder{}
	clk := testclock.New(startTestFixedTime)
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
	opts := startTestOptions(dir, cfg, modules)
	opts.Clock = clk
	inst := startTestStart(t, context.Background(), opts)

	wantStart := []string{
		"start " + external.ModuleName,
		"start " + session.ModuleName,
		"start " + ledger.ModuleName,
		"start " + notify.ModuleName,
		"start " + reconcile.ModuleName,
		"start " + telemetry.ModuleName,
		"start " + dashboard.ModuleName,
		"start " + stats.ModuleName,
		"start " + train.ModuleName,
	}
	if got := businessLifecycleEvents(recorder.snapshot(), "start"); !slices.Equal(got, wantStart) {
		t.Fatalf("module start order = %v, want %v", got, wantStart)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	wantStop := []string{
		"stop " + train.ModuleName,
		"stop " + stats.ModuleName,
		"stop " + dashboard.ModuleName,
		"stop " + telemetry.ModuleName,
		"stop " + reconcile.ModuleName,
		"stop " + notify.ModuleName,
		"stop " + ledger.ModuleName,
		"stop " + session.ModuleName,
		"stop " + external.ModuleName,
	}
	if got := businessLifecycleEvents(recorder.snapshot(), "stop"); !slices.Equal(got, wantStop) {
		t.Fatalf("module stop order = %v, want %v", got, wantStop)
	}
}
