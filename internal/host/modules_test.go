package host

import (
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestDefaultModulesOrder checks that the production module list follows the
// startup order external, session, ledger, notify and reconcile.
func TestDefaultModulesOrder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	modules := DefaultModules(Config{}, clk)
	want := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
	}
	if len(modules) != len(want) {
		t.Fatalf("模块数量 = %d，想要 %d", len(modules), len(want))
	}
	for i, module := range modules {
		if module.Name != want[i] {
			t.Errorf("模块 %d 的名字 = %q，想要 %q", i, module.Name, want[i])
		}
		if module.New == nil {
			t.Errorf("模块 %s 没有 New", want[i])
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

	c := Config{}
	c.External.PollInterval = wantPollInterval
	c.External.GitHubAPI = wantGitHubAPI
	c.Reconcile.Rules = wantRules
	c.Reconcile.Interval = wantInterval
	c.Reconcile.Grace = wantGrace
	c.Notify.Retention = wantRetention

	var gotExternal external.Options
	var gotSession session.Options
	var gotLedger ledger.Options
	var gotNotify notify.Options
	var gotReconcile reconcile.Options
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
	}

	original := defaultModuleConstructors
	defaultModuleConstructors = ctors
	t.Cleanup(func() { defaultModuleConstructors = original })

	modules := DefaultModules(c, clk)
	wantNames := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
	}
	if len(modules) != len(wantNames) {
		t.Fatalf("模块数量 = %d，想要 %d", len(modules), len(wantNames))
	}
	for i, module := range modules {
		if module.Name != wantNames[i] {
			t.Errorf("模块 %d 的名字 = %q，想要 %q", i, module.Name, wantNames[i])
		}
		if calls[wantNames[i]] != 1 {
			t.Errorf("模块 %s 的构造函数调用了 %d 次，想要 1 次", wantNames[i], calls[wantNames[i]])
		}
	}

	if gotExternal.Clock != clock.Clock(clk) {
		t.Errorf("external.Clock 不是传入的时钟")
	}
	if gotExternal.PollInterval != wantPollInterval {
		t.Errorf("external.PollInterval = %s，想要 %s", gotExternal.PollInterval, wantPollInterval)
	}
	if gotExternal.GitHubAPI != wantGitHubAPI {
		t.Errorf("external.GitHubAPI = %q，想要 %q", gotExternal.GitHubAPI, wantGitHubAPI)
	}
	if gotExternal.GH != "" || gotExternal.Git != "" {
		t.Errorf("external.GH = %q，external.Git = %q，想要都为空以从 PATH 查找", gotExternal.GH, gotExternal.Git)
	}

	if gotSession.Clock != clock.Clock(clk) {
		t.Errorf("session.Clock 不是传入的时钟")
	}
	if gotLedger.Clock != clock.Clock(clk) {
		t.Errorf("ledger.Clock 不是传入的时钟")
	}
	if gotNotify.Clock != clock.Clock(clk) {
		t.Errorf("notify.Clock 不是传入的时钟")
	}
	if gotNotify.Retention != wantRetention {
		t.Errorf("notify.Retention = %s，想要 %s", gotNotify.Retention, wantRetention)
	}
	if gotReconcile.Clock != clock.Clock(clk) {
		t.Errorf("reconcile.Clock 不是传入的时钟")
	}
	if gotReconcile.Rules != wantRules {
		t.Errorf("reconcile.Rules = %q，想要 %q", gotReconcile.Rules, wantRules)
	}
	if gotReconcile.Interval != wantInterval {
		t.Errorf("reconcile.Interval = %s，想要 %s", gotReconcile.Interval, wantInterval)
	}
	if gotReconcile.Grace != wantGrace {
		t.Errorf("reconcile.Grace = %s，想要 %s", gotReconcile.Grace, wantGrace)
	}
}
