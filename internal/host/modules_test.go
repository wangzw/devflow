package host

import (
	"io/fs"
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
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestDefaultModulesOrder checks that the production module list follows the
// startup order external, session, telemetry, ledger, notify, reconcile,
// dashboard and webui.
func TestDefaultModulesOrder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	modules := DefaultModules(Config{}, clk)
	want := []string{
		external.ModuleName,
		session.ModuleName,
		telemetry.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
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
	var gotTelemetry telemetry.Options
	var gotLedger ledger.Options
	var gotNotify notify.Options
	var gotReconcile reconcile.Options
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
		telemetry.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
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
