package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	speedconfig "github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedwebui "github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/observe"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

// TestDefaultModulesOrder checks that the production module list matches the
// pre-train baseline order when train and observe are explicitly disabled
// (zero-value Config and baseline-off testkit Harness semantics), inserts
// train between session and ledger when train.enabled is true, and inserts
// observe between stats and dashboard only when observe.enabled is true.
func TestDefaultModulesOrder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	baseline := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	withTrain := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	withObserve := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		observe.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	withTrainAndObserve := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		observe.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	withPeers := func(names []string) []string {
		return append([]string{peers.ModuleName}, names...)
	}
	peersOnly := Config{}
	peersOnly.Peers.Enabled = true
	peersTrain := Config{TrainEnabled: true}
	peersTrain.Peers.Enabled = true
	peersObserve := Config{}
	peersObserve.Peers.Enabled = true
	peersObserve.Observe.Enabled = true
	allEnabled := Config{TrainEnabled: true}
	allEnabled.Peers.Enabled = true
	allEnabled.Observe.Enabled = true
	observeOnly := Config{}
	observeOnly.Observe.Enabled = true
	observeMetrics := Config{TrainEnabled: true}
	observeMetrics.Observe.Enabled = true
	observeMetrics.Observe.Metrics = true
	observeMetricsOff := Config{TrainEnabled: true}
	observeMetricsOff.Observe.Enabled = true
	cases := []struct {
		name string
		c    Config
		want []string
	}{
		{name: "disabled default", c: Config{}, want: baseline},
		{name: "peers enabled", c: peersOnly, want: withPeers(baseline)},
		{name: "enabled train", c: Config{TrainEnabled: true}, want: withTrain},
		{name: "peers and train enabled", c: peersTrain, want: withPeers(withTrain)},
		{name: "observe enabled", c: observeOnly, want: withObserve},
		{name: "peers and observe enabled", c: peersObserve, want: withPeers(withObserve)},
		{name: "observe enabled metrics false", c: observeMetricsOff, want: withTrainAndObserve},
		{name: "observe enabled metrics true", c: observeMetrics, want: withTrainAndObserve},
		{name: "all enabled", c: allEnabled, want: withPeers(withTrainAndObserve)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			modules := DefaultModules(tc.c, clk)
			if len(modules) != len(tc.want) {
				t.Fatalf("module count = %d, want %d", len(modules), len(tc.want))
			}
			for i, module := range modules {
				if module.Name != tc.want[i] {
					t.Errorf("module %d name = %q, want %q", i, module.Name, tc.want[i])
				}
				if module.New == nil {
					t.Errorf("module %s has no New", tc.want[i])
				}
			}
		})
	}
}

// TestDefaultModulesChangelogDBAlwaysAssembled checks that changelog.db is
// assembled exactly once between ledger and notify for every switch
// combination, keeps its speed descriptor with the config schema and migration
// resources, and adds no changelog section to the runtime configuration.
func TestDefaultModulesChangelogDBAlwaysAssembled(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	peersOn := Config{DataDir: filepath.Join(t.TempDir(), "peers")}
	peersOn.Peers.Enabled = true
	trainOn := Config{TrainEnabled: true}
	observeOn := Config{TrainEnabled: true}
	observeOn.Observe.Enabled = true
	metricsOn := Config{TrainEnabled: true}
	metricsOn.Observe.Enabled = true
	metricsOn.Observe.Metrics = true
	allOn := Config{TrainEnabled: true}
	allOn.Peers.Enabled = true
	allOn.Observe.Enabled = true
	allOn.Observe.Metrics = true
	allOn.Notify.Retention = 720 * time.Hour
	cases := []struct {
		name string
		c    Config
	}{
		{name: "zero config", c: Config{}},
		{name: "peers enabled", c: peersOn},
		{name: "train enabled", c: trainOn},
		{name: "observe enabled", c: observeOn},
		{name: "metrics enabled", c: metricsOn},
		{name: "all enabled", c: allOn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			modules := DefaultModules(tc.c, clk)
			ledgerIndex := slices.IndexFunc(modules, func(module core.Module) bool {
				return module.Name == ledger.ModuleName
			})
			notifyIndex := slices.IndexFunc(modules, func(module core.Module) bool {
				return module.Name == notify.ModuleName
			})
			changelogIndexes := []int{}
			for i, module := range modules {
				if module.Name == changelogdb.ModuleName {
					changelogIndexes = append(changelogIndexes, i)
				}
			}
			if len(changelogIndexes) != 1 {
				t.Fatalf("changelog.db modules = %d at %v, want 1: %v", len(changelogIndexes), changelogIndexes, moduleNamesOf(modules))
			}
			changelogIndex := changelogIndexes[0]
			if ledgerIndex < 0 || notifyIndex < 0 || changelogIndex != ledgerIndex+1 || changelogIndex+1 != notifyIndex {
				t.Errorf("changelog.db index = %d, ledger = %d, notify = %d: want directly between ledger and notify: %v",
					changelogIndex, ledgerIndex, notifyIndex, moduleNamesOf(modules))
			}
			module := modules[changelogIndex]
			if module.New == nil {
				t.Error("changelog.db has no New")
			}
			hasSchema := false
			hasMigrations := false
			for _, resource := range module.Resources {
				switch resource := resource.(type) {
				case speedconfig.Schema:
					if resource.Namespace != changelogdb.ConfigNamespace {
						t.Errorf("changelog.db schema namespace = %q, want %q", resource.Namespace, changelogdb.ConfigNamespace)
					}
					for _, item := range []string{"poll-interval", "retire-every"} {
						if _, ok := resource.Items[item]; !ok {
							t.Errorf("changelog.db schema has no %q item", item)
						}
					}
					hasSchema = true
				case speeddb.Migrations:
					if resource.FS == nil {
						t.Error("changelog.db migrations FS is nil")
					} else if _, err := fs.Stat(resource.FS, "sqlite/0001_changelog.sql"); err != nil {
						t.Errorf("changelog.db migrations lack sqlite/0001_changelog.sql: %v", err)
					}
					hasMigrations = true
				}
			}
			if !hasSchema {
				t.Error("changelog.db declares no config schema resource")
			}
			if !hasMigrations {
				t.Error("changelog.db declares no migrations resource")
			}

			paths := pathsOf(t.TempDir())
			for key := range runtimeDataSections(tc.c, paths) {
				if key == "changelog" || key == changelogdb.ConfigNamespace {
					t.Errorf("runtimeDataSections contains changelog key %q", key)
				}
			}
			document, err := speedConfigDocument(tc.c, paths, modules)
			if err != nil {
				t.Fatalf("speedConfigDocument: %v", err)
			}
			var tree map[string]any
			if err := json.Unmarshal(document, &tree); err != nil {
				t.Fatalf("decode document %s: %v", document, err)
			}
			for _, key := range []string{"changelog", changelogdb.ConfigNamespace} {
				if _, present := tree[key]; present {
					t.Errorf("speed configuration document contains changelog section %q: %s", key, document)
				}
			}
		})
	}
}

type defaultModulesOptionsCapture struct {
	calls       map[string]int
	peers       peers.Options
	external    external.Options
	session     session.Options
	train       train.ModuleOptions
	telemetry   telemetry.Options
	ledger      ledger.Options
	notify      notify.Options
	reconcile   reconcile.Options
	stats       stats.Options
	observe     observe.Options
	dashboard   dashboard.Options
	webuiAssets fs.FS
}

func installDefaultModulesOptionsCapture(t *testing.T) *defaultModulesOptionsCapture {
	t.Helper()
	captured := &defaultModulesOptionsCapture{calls: map[string]int{}}
	ctors := moduleConstructors{
		peers: func(o peers.Options) core.Module {
			captured.calls[peers.ModuleName]++
			captured.peers = o
			return core.Module{Name: peers.ModuleName}
		},
		external: func(o external.Options) core.Module {
			captured.calls["external"]++
			captured.external = o
			return core.Module{Name: external.ModuleName}
		},
		session: func(o session.Options) core.Module {
			captured.calls["session"]++
			captured.session = o
			return core.Module{Name: session.ModuleName}
		},
		train: func(o train.ModuleOptions) core.Module {
			captured.calls["train"]++
			captured.train = o
			return core.Module{Name: train.ModuleName}
		},
		telemetry: func(o telemetry.Options) core.Module {
			captured.calls["telemetry"]++
			captured.telemetry = o
			return core.Module{Name: telemetry.ModuleName}
		},
		ledger: func(o ledger.Options) core.Module {
			captured.calls["ledger"]++
			captured.ledger = o
			return core.Module{Name: ledger.ModuleName}
		},
		changelogDB: func() core.Module {
			captured.calls[changelogdb.ModuleName]++
			return core.Module{Name: changelogdb.ModuleName}
		},
		notify: func(o notify.Options) core.Module {
			captured.calls["notify"]++
			captured.notify = o
			return core.Module{Name: notify.ModuleName}
		},
		reconcile: func(o reconcile.Options) core.Module {
			captured.calls["reconcile"]++
			captured.reconcile = o
			return core.Module{Name: reconcile.ModuleName}
		},
		stats: func(o stats.Options) core.Module {
			captured.calls["stats"]++
			captured.stats = o
			return core.Module{Name: stats.ModuleName}
		},
		observe: func(o observe.Options) core.Module {
			captured.calls["observe"]++
			captured.observe = o
			return core.Module{Name: observe.ModuleName}
		},
		dashboard: func(o dashboard.Options) core.Module {
			captured.calls["dashboard"]++
			captured.dashboard = o
			return core.Module{Name: dashboard.ModuleName}
		},
		webui: func(assets fs.FS) core.Module {
			captured.calls[speedwebui.ModuleName]++
			captured.webuiAssets = assets
			return core.Module{Name: speedwebui.ModuleName}
		},
	}
	original := defaultModuleConstructors
	defaultModuleConstructors = ctors
	t.Cleanup(func() { defaultModuleConstructors = original })
	return captured
}

// TestDefaultModulesOptions checks through DefaultModules that every module
// Options field comes from the matching Config field and receives the clock,
// and that observe is constructed only when observe.enabled is true.
func TestDefaultModulesOptions(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	wantPollInterval := 17 * time.Second
	wantGitHubAPI := "http://127.0.0.1:4567"
	wantRules := "/etc/devflow/rules.yaml"
	wantInterval := 23 * time.Second
	wantGrace := 29 * time.Minute
	wantRetention := 31 * time.Hour
	wantTelemetryRetention := 43 * time.Hour
	wantOfflineAfter := 47 * time.Minute
	wantObservePageSize := 123
	wantObserveReportWindow := 56 * time.Hour
	wantObserveMetricsTimeout := 4 * time.Second

	t.Run("default config omits observe", func(t *testing.T) {
		captured := installDefaultModulesOptionsCapture(t)
		modules := DefaultModules(Config{}, clk)
		wantNames := []string{
			external.ModuleName,
			session.ModuleName,
			ledger.ModuleName,
			changelogdb.ModuleName,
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
			if captured.calls[wantNames[i]] != 1 {
				t.Errorf("module %s constructor called %d times, want 1", wantNames[i], captured.calls[wantNames[i]])
			}
		}
		if captured.calls[observe.ModuleName] != 0 {
			t.Errorf("observe constructor called %d times while disabled, want 0", captured.calls[observe.ModuleName])
		}
		if captured.calls[train.ModuleName] != 0 {
			t.Errorf("train constructor called %d times while disabled, want 0", captured.calls[train.ModuleName])
		}
		if captured.calls[peers.ModuleName] != 0 {
			t.Errorf("peers constructor called %d times while disabled, want 0", captured.calls[peers.ModuleName])
		}
	})

	t.Run("zero config leaves the offline limit unset", func(t *testing.T) {
		captured := installDefaultModulesOptionsCapture(t)
		DefaultModules(Config{}, clk)
		if captured.session.OfflineAfter != 0 || captured.notify.OfflineAfter != 0 {
			t.Errorf("offline limit = session %s, notify %s, want zero for both",
				captured.session.OfflineAfter, captured.notify.OfflineAfter)
		}
	})

	t.Run("enabled maps all options", func(t *testing.T) {
		wantDataDir := filepath.Join(t.TempDir(), "data")
		c := Config{TrainEnabled: true}
		c.Peers.Enabled = true
		c.DataDir = wantDataDir
		c.External.PollInterval = wantPollInterval
		c.External.GitHubAPI = wantGitHubAPI
		c.Reconcile.Rules = wantRules
		c.Reconcile.Interval = wantInterval
		c.Reconcile.Grace = wantGrace
		c.Notify.Retention = wantRetention
		c.Session.OfflineAfter = wantOfflineAfter
		c.Telemetry.Retention = wantTelemetryRetention
		c.Observe.Enabled = true
		c.Observe.PageSize = wantObservePageSize
		c.Observe.ReportWindow = wantObserveReportWindow
		c.Observe.Metrics = true
		c.Observe.MetricsTimeout = wantObserveMetricsTimeout

		captured := installDefaultModulesOptionsCapture(t)
		modules := DefaultModules(c, clk)
		wantNames := []string{
			peers.ModuleName,
			external.ModuleName,
			session.ModuleName,
			train.ModuleName,
			ledger.ModuleName,
			changelogdb.ModuleName,
			notify.ModuleName,
			reconcile.ModuleName,
			telemetry.ModuleName,
			stats.ModuleName,
			observe.ModuleName,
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
			if captured.calls[wantNames[i]] != 1 {
				t.Errorf("module %s constructor called %d times, want 1", wantNames[i], captured.calls[wantNames[i]])
			}
		}

		wantPeers := peers.Options{DataDir: wantDataDir, Clock: clk}
		if !reflect.DeepEqual(captured.peers, wantPeers) {
			t.Errorf("peers options = %+v, want %+v", captured.peers, wantPeers)
		}
		if captured.external.Clock != clock.Clock(clk) {
			t.Errorf("external.Clock is not the supplied clock")
		}
		if captured.external.PollInterval != wantPollInterval {
			t.Errorf("external.PollInterval = %s, want %s", captured.external.PollInterval, wantPollInterval)
		}
		if captured.external.GitHubAPI != wantGitHubAPI {
			t.Errorf("external.GitHubAPI = %q, want %q", captured.external.GitHubAPI, wantGitHubAPI)
		}
		if captured.external.GH != "" || captured.external.Git != "" {
			t.Errorf("external.GH = %q, external.Git = %q, want both empty to look them up from PATH", captured.external.GH, captured.external.Git)
		}

		if captured.session.Clock != clock.Clock(clk) {
			t.Errorf("session.Clock is not the supplied clock")
		}
		if captured.train.Clock != clock.Clock(clk) {
			t.Errorf("train.Clock is not the supplied clock")
		}
		if captured.train.GitHubAPI != wantGitHubAPI {
			t.Errorf("train.GitHubAPI = %q, want %q", captured.train.GitHubAPI, wantGitHubAPI)
		}
		if captured.train.ProjectSyncInterval != 0 {
			t.Errorf("train.ProjectSyncInterval = %s, want 0 for the default", captured.train.ProjectSyncInterval)
		}
		if captured.train.ConfigFor == nil {
			t.Fatal("train.ConfigFor = nil, want the effective config method")
		}
		project := external.Project{ID: 7, Name: "owner/repo", Target: "main"}
		gotTrainConfig, err := captured.train.ConfigFor(project)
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
		if captured.telemetry.Clock != clock.Clock(clk) {
			t.Errorf("telemetry.Clock is not the supplied clock")
		}
		if captured.telemetry.Retention != wantTelemetryRetention {
			t.Errorf("telemetry.Retention = %s, want %s", captured.telemetry.Retention, wantTelemetryRetention)
		}
		if captured.ledger.Clock != clock.Clock(clk) {
			t.Errorf("ledger.Clock is not the supplied clock")
		}
		if captured.notify.Clock != clock.Clock(clk) {
			t.Errorf("notify.Clock is not the supplied clock")
		}
		if captured.notify.Retention != wantRetention {
			t.Errorf("notify.Retention = %s, want %s", captured.notify.Retention, wantRetention)
		}
		if captured.session.OfflineAfter != wantOfflineAfter {
			t.Errorf("session.OfflineAfter = %s, want %s", captured.session.OfflineAfter, wantOfflineAfter)
		}
		if captured.notify.OfflineAfter != wantOfflineAfter {
			t.Errorf("notify.OfflineAfter = %s, want %s", captured.notify.OfflineAfter, wantOfflineAfter)
		}
		if captured.reconcile.Clock != clock.Clock(clk) {
			t.Errorf("reconcile.Clock is not the supplied clock")
		}
		if captured.reconcile.Rules != wantRules {
			t.Errorf("reconcile.Rules = %q, want %q", captured.reconcile.Rules, wantRules)
		}
		if captured.reconcile.Interval != wantInterval {
			t.Errorf("reconcile.Interval = %s, want %s", captured.reconcile.Interval, wantInterval)
		}
		if captured.reconcile.Grace != wantGrace {
			t.Errorf("reconcile.Grace = %s, want %s", captured.reconcile.Grace, wantGrace)
		}
		if captured.ledger.HostLoad == nil {
			t.Fatal("ledger.HostLoad = nil, want a host load sampler")
		}
		if captured.reconcile.HostLoad == nil {
			t.Fatal("reconcile.HostLoad = nil, want a host load sampler")
		}
		if captured.stats.Clock != clock.Clock(clk) {
			t.Errorf("stats.Clock is not the supplied clock")
		}
		if captured.dashboard.Clock != clock.Clock(clk) {
			t.Errorf("dashboard.Clock is not the supplied clock")
		}
		wantObserve := observe.Options{
			Enabled:        true,
			PageSize:       wantObservePageSize,
			ReportWindow:   wantObserveReportWindow,
			Metrics:        true,
			MetricsTimeout: wantObserveMetricsTimeout,
			Clock:          clk,
		}
		if !reflect.DeepEqual(captured.observe, wantObserve) {
			t.Errorf("observe options = %+v, want %+v", captured.observe, wantObserve)
		}
		if captured.webuiAssets == nil {
			t.Fatal("webui constructor received no file system")
		}
		gotIndex, err := fs.ReadFile(captured.webuiAssets, "index.html")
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
	})

	t.Run("observe metrics false maps enabled", func(t *testing.T) {
		c := Config{TrainEnabled: true}
		c.Observe.Enabled = true
		c.Observe.PageSize = wantObservePageSize
		c.Observe.ReportWindow = wantObserveReportWindow
		c.Observe.Metrics = false
		c.Observe.MetricsTimeout = wantObserveMetricsTimeout

		captured := installDefaultModulesOptionsCapture(t)
		DefaultModules(c, clk)
		if captured.calls[observe.ModuleName] != 1 {
			t.Fatalf("observe constructor called %d times while enabled, want 1", captured.calls[observe.ModuleName])
		}
		wantObserve := observe.Options{
			Enabled:        true,
			PageSize:       wantObservePageSize,
			ReportWindow:   wantObserveReportWindow,
			Metrics:        false,
			MetricsTimeout: wantObserveMetricsTimeout,
			Clock:          clk,
		}
		if !reflect.DeepEqual(captured.observe, wantObserve) {
			t.Errorf("observe options = %+v, want %+v", captured.observe, wantObserve)
		}
	})
}

// TestHostObserveModuleGatedInDefaultModules checks that observe is constructed
// and placed between stats and dashboard only when observe.enabled is true.
func TestHostObserveModuleGatedInDefaultModules(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	cases := []struct {
		name        string
		metrics     bool
		wantObserve bool
	}{
		{name: "default disabled"},
		{name: "enabled metrics false", wantObserve: true},
		{name: "enabled metrics true", metrics: true, wantObserve: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{}
			if tc.wantObserve {
				cfg.Observe.Enabled = true
				cfg.Observe.Metrics = tc.metrics
				cfg.Observe.PageSize = 321
				cfg.Observe.ReportWindow = 12 * time.Hour
				cfg.Observe.MetricsTimeout = 750 * time.Millisecond
			}
			captured := installDefaultModulesOptionsCapture(t)
			modules := DefaultModules(cfg, clk)
			index := slices.IndexFunc(modules, func(module core.Module) bool {
				return module.Name == observe.ModuleName
			})
			if !tc.wantObserve {
				if index != -1 {
					t.Fatalf("default modules include observe at index %d: %v", index, moduleNamesOf(modules))
				}
				if captured.calls[observe.ModuleName] != 0 {
					t.Errorf("observe constructor called %d times while disabled, want 0", captured.calls[observe.ModuleName])
				}
				return
			}
			if index == -1 {
				t.Fatalf("enabled modules do not include observe: %v", moduleNamesOf(modules))
			}
			if index == 0 || modules[index-1].Name != stats.ModuleName {
				t.Errorf("observe is not directly after stats: %v", moduleNamesOf(modules))
			}
			if index+1 >= len(modules) || modules[index+1].Name != dashboard.ModuleName {
				t.Errorf("observe is not directly before dashboard: %v", moduleNamesOf(modules))
			}
			if captured.calls[observe.ModuleName] != 1 {
				t.Errorf("observe constructor called %d times while enabled, want 1", captured.calls[observe.ModuleName])
			}
			want := observe.Options{
				Enabled:        true,
				PageSize:       321,
				ReportWindow:   12 * time.Hour,
				Metrics:        tc.metrics,
				MetricsTimeout: 750 * time.Millisecond,
				Clock:          clk,
			}
			if !reflect.DeepEqual(captured.observe, want) {
				t.Errorf("observe options = %+v, want %+v", captured.observe, want)
			}
		})
	}
}

func moduleNamesOf(modules []core.Module) []string {
	names := make([]string, len(modules))
	for i, module := range modules {
		names[i] = module.Name
	}
	return names
}

func businessLifecycleEvents(events []string, stage string, observeEnabled bool) []string {
	business := []string{
		peers.ModuleName,
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
	}
	if observeEnabled {
		business = append(business, observe.ModuleName)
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
// production modules through Start and Stop, derived from their Requires and
// speed's Kahn ordering: external starts before peers, peers before session and
// notify, and Stop runs in reverse. Observe requires the train manager service,
// so it starts after train and stops before train without changing the baseline
// order when disabled.
func TestDefaultModulesStartAndStopOrder(t *testing.T) {
	original := defaultModuleConstructors
	fakeCtors := original
	fakeCtors.peers = func(peers.Options) core.Module {
		return core.Module{
			Name:     peers.ModuleName,
			Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
			New: func(context.Context, *core.Registry) (any, error) {
				return startTestFakePeersService{}, nil
			},
		}
	}
	defaultModuleConstructors = fakeCtors
	t.Cleanup(func() { defaultModuleConstructors = original })

	cases := []struct {
		name           string
		peers          bool
		train          bool
		observeEnabled bool
		observeMetrics bool
		wantStart      []string
		wantStop       []string
	}{
		{
			name:  "disabled baseline",
			train: false,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + notify.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:  "peers enabled",
			peers: true,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + peers.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + notify.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + peers.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:  "enabled train",
			train: true,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + train.ModuleName,
				"start " + notify.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:           "observe enabled metrics false",
			train:          true,
			observeEnabled: true,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + train.ModuleName,
				"start " + notify.ModuleName,
				"start " + observe.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + observe.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:           "observe enabled metrics true",
			train:          true,
			observeEnabled: true,
			observeMetrics: true,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + train.ModuleName,
				"start " + notify.ModuleName,
				"start " + observe.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + observe.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
		{
			name:           "all enabled",
			peers:          true,
			train:          true,
			observeEnabled: true,
			wantStart: []string{
				"start " + changelogdb.ModuleName,
				"start " + external.ModuleName,
				"start " + peers.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + train.ModuleName,
				"start " + notify.ModuleName,
				"start " + observe.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
			},
			wantStop: []string{
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + observe.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + train.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + peers.ModuleName,
				"stop " + external.ModuleName,
				"stop " + changelogdb.ModuleName,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := startTestConfig(dir)
			cfg.Peers.Enabled = tc.peers
			cfg.TrainEnabled = tc.train
			cfg.Observe.Enabled = tc.observeEnabled
			cfg.Observe.Metrics = tc.observeMetrics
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

			if got := businessLifecycleEvents(recorder.snapshot(), "start", tc.observeEnabled); !slices.Equal(got, tc.wantStart) {
				t.Fatalf("module start order = %v, want %v", got, tc.wantStart)
			}
			if !tc.observeEnabled {
				for _, event := range recorder.snapshot() {
					if event == "start "+observe.ModuleName {
						t.Errorf("disabled observe module started: %q", event)
					}
				}
			}
			if !tc.peers {
				for _, event := range recorder.snapshot() {
					if event == "start "+peers.ModuleName {
						t.Errorf("disabled peers module started: %q", event)
					}
				}
			}

			stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := inst.Stop(stopCtx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := businessLifecycleEvents(recorder.snapshot(), "stop", tc.observeEnabled); !slices.Equal(got, tc.wantStop) {
				t.Fatalf("module stop order = %v, want %v", got, tc.wantStop)
			}
			if !tc.observeEnabled {
				for _, event := range recorder.snapshot() {
					if event == "stop "+observe.ModuleName {
						t.Errorf("disabled observe module stopped: %q", event)
					}
				}
			}
			if !tc.peers {
				for _, event := range recorder.snapshot() {
					if event == "stop "+peers.ModuleName {
						t.Errorf("disabled peers module stopped: %q", event)
					}
				}
			}
		})
	}
}

type startTestFakePeersService struct{}

func (startTestFakePeersService) Topic() string                             { return "" }
func (startTestFakePeersService) Registered() bool                          { return false }
func (startTestFakePeersService) OnRegistered(func())                       {}
func (startTestFakePeersService) Members(context.Context) ([]string, error) { return nil, nil }
func (startTestFakePeersService) Send(context.Context, string, string) error {
	return nil
}

// TestDefaultModulesPeersDisabled checks that an explicit peers.enabled false
// and the zero Config omit the peers module, call no peers constructor and
// leave an existing peers.topic untouched.
func TestDefaultModulesPeersDisabled(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	dir := t.TempDir()
	topic := filepath.Join(dir, "peers.topic")
	const content = "devflow-0123456789abcdef\n"
	if err := os.WriteFile(topic, []byte(content), 0o644); err != nil {
		t.Fatalf("write peers.topic: %v", err)
	}
	if err := os.Chmod(topic, 0o644); err != nil {
		t.Fatalf("chmod peers.topic: %v", err)
	}

	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{name: "zero config", cfg: Config{}},
		{name: "explicit false", cfg: func() Config {
			c := Config{DataDir: dir}
			c.Peers.Enabled = false
			return c
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := installDefaultModulesOptionsCapture(t)
			modules := DefaultModules(tc.cfg, clk)
			if index := slices.IndexFunc(modules, func(module core.Module) bool {
				return module.Name == peers.ModuleName
			}); index != -1 {
				t.Fatalf("disabled modules include peers at index %d: %v", index, moduleNamesOf(modules))
			}
			if captured.calls[peers.ModuleName] != 0 {
				t.Errorf("peers constructor called %d times while disabled, want 0", captured.calls[peers.ModuleName])
			}
		})
	}
	dataDirTestCheckFile(t, topic, 0o644, content)
}

func hasRequirement(module core.Module, token any, optional bool) int {
	count := 0
	for _, req := range module.Requires {
		if req.Token == token && req.Optional == optional {
			count++
		}
	}
	return count
}

type moduleSurfaceResources struct {
	operations []speedhttp.OperationDescriptor
	specs      []speedhttp.Spec
}

func surfaceResourcesOf(module core.Module) moduleSurfaceResources {
	var out moduleSurfaceResources
	for _, resource := range module.Resources {
		switch resource := resource.(type) {
		case speedhttp.Operations:
			for _, declared := range resource {
				out.operations = append(out.operations, declared.Descriptor())
			}
		case speedhttp.Spec:
			out.specs = append(out.specs, resource)
		}
	}
	return out
}

// TestDefaultModulesPeersDescriptor checks that peers is the first enabled
// module with its frozen descriptor, that enabling it changes no other module
// list or their HTTP/MCP/OpenAPI resource lists, and that session and notify
// declare optional peers/train requirements.
func TestDefaultModulesPeersDescriptor(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	cfg := Config{DataDir: filepath.Join(t.TempDir(), "data")}
	cfg.Peers.Enabled = true
	modules := DefaultModules(cfg, clk)
	disabled := DefaultModules(Config{}, clk)

	wantNames := append([]string{peers.ModuleName}, moduleNamesOf(disabled)...)
	if got := moduleNamesOf(modules); !slices.Equal(got, wantNames) {
		t.Fatalf("enabled module order = %v, want %v", got, wantNames)
	}
	peerModule := modules[0]
	if peerModule.Name != peers.ModuleName {
		t.Fatalf("first module = %q, want peers", peerModule.Name)
	}
	if len(peerModule.Resources) != 0 {
		t.Errorf("peers descriptor declares resources: %#v", peerModule.Resources)
	}
	if peerModule.New == nil {
		t.Error("peers descriptor has no New")
	}
	providesService := false
	for _, provision := range peerModule.Provides {
		if provision.Token == any((*peers.Service)(nil)) {
			providesService = true
		}
	}
	if !providesService {
		t.Errorf("peers descriptor provides = %#v, want (*peers.Service)(nil)", peerModule.Provides)
	}

	var sessionModule, notifyModule core.Module
	for _, module := range modules {
		switch module.Name {
		case session.ModuleName:
			sessionModule = module
		case notify.ModuleName:
			notifyModule = module
		}
	}
	if got := hasRequirement(sessionModule, any((*peers.Service)(nil)), true); got != 1 {
		t.Errorf("session declares optional peers.Service %d times, want once", got)
	}
	if got := hasRequirement(notifyModule, any((*peers.Service)(nil)), true); got != 1 {
		t.Errorf("notify declares optional peers.Service %d times, want once", got)
	}
	if got := hasRequirement(notifyModule, any((*train.ManagerService)(nil)), true); got != 1 {
		t.Errorf("notify declares optional train.ManagerService %d times, want once", got)
	}

	baselineSurfaces := make(map[string]moduleSurfaceResources, len(disabled))
	for _, module := range disabled {
		baselineSurfaces[module.Name] = surfaceResourcesOf(module)
	}
	for _, module := range modules {
		if module.Name == peers.ModuleName {
			continue
		}
		want, ok := baselineSurfaces[module.Name]
		if !ok {
			t.Fatalf("module %s has no baseline surface", module.Name)
		}
		if got := surfaceResourcesOf(module); !reflect.DeepEqual(got, want) {
			t.Errorf("module %s HTTP/MCP/OpenAPI resources changed with peers enabled: got %+v, want %+v", module.Name, got, want)
		}
	}
}

// TestDefaultModulesNotifyDeclaresOptionalMetricsRecorder checks that notify
// declares metrics.Recorder as an optional requirement and that DefaultModules
// never registers the metrics module itself, leaving assembly gated on
// observe.enabled and observe.metrics in the host registry.
func TestDefaultModulesNotifyDeclaresOptionalMetricsRecorder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	observeMetrics := Config{TrainEnabled: true}
	observeMetrics.Observe.Enabled = true
	observeMetrics.Observe.Metrics = true
	cases := []struct {
		name string
		cfg  Config
	}{
		{name: "zero config", cfg: Config{}},
		{name: "observe metrics enabled", cfg: observeMetrics},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			modules := DefaultModules(tc.cfg, clk)
			var notifyModule core.Module
			foundNotify := false
			for _, module := range modules {
				if module.Name == metrics.ModuleName {
					t.Errorf("DefaultModules registered metrics module %q", module.Name)
				}
				if module.Name == notify.ModuleName {
					notifyModule = module
					foundNotify = true
				}
			}
			if !foundNotify {
				t.Fatal("DefaultModules did not include notify module")
			}
			if got := hasRequirement(notifyModule, any((*metrics.Recorder)(nil)), true); got != 1 {
				t.Errorf("notify declares optional metrics.Recorder %d times, want once", got)
			}
			if got := hasRequirement(notifyModule, any((*metrics.Recorder)(nil)), false); got != 0 {
				t.Errorf("notify declares required metrics.Recorder %d times, want zero", got)
			}
		})
	}
}

// TestDefaultModulesDisabledTrainReconcileWithoutReader checks that disabling
// train leaves reconcile's TargetUnavailableReader dependency optional: the
// disabled module list declares no train runtime or reader provider, reconcile
// marks the reader optional, and the production modules start with reconcile
// available and no reader in the registry.
func TestDefaultModulesDisabledTrainReconcileWithoutReader(t *testing.T) {
	clk := testclock.New(startTestFixedTime)
	disabled := DefaultModules(Config{}, clk)
	readerToken := any((*train.TargetUnavailableReader)(nil))
	reconcileIndex := slices.IndexFunc(disabled, func(module core.Module) bool {
		return module.Name == reconcile.ModuleName
	})
	if reconcileIndex < 0 {
		t.Fatalf("disabled modules do not include reconcile: %v", moduleNamesOf(disabled))
	}
	wantRequirement := core.Requirement{Token: readerToken, Optional: true}
	if !slices.ContainsFunc(disabled[reconcileIndex].Requires, func(req core.Requirement) bool {
		return reflect.DeepEqual(req, wantRequirement)
	}) {
		t.Errorf("reconcile requires = %#v, want optional train.TargetUnavailableReader", disabled[reconcileIndex].Requires)
	}
	for _, module := range disabled {
		if module.Name == train.ModuleName {
			t.Errorf("disabled modules include train: %v", moduleNamesOf(disabled))
		}
		for _, provision := range module.Provides {
			if reflect.DeepEqual(provision.Token, readerToken) {
				t.Errorf("disabled module %s provides train.TargetUnavailableReader", module.Name)
			}
		}
	}
	enabledProvidesReader := false
	for _, module := range DefaultModules(Config{TrainEnabled: true}, clk) {
		if module.Name != train.ModuleName {
			continue
		}
		for _, provision := range module.Provides {
			if reflect.DeepEqual(provision.Token, readerToken) {
				enabledProvidesReader = true
			}
		}
	}
	if !enabledProvidesReader {
		t.Error("enabled train module does not provide train.TargetUnavailableReader")
	}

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
	opts := startTestOptions(dir, cfg, func(Config) []core.Module {
		return DefaultModules(Config{}, clk)
	})
	opts.Clock = clk
	inst := startTestStart(t, context.Background(), opts)
	if _, err := core.Resolve[reconcile.Service](inst.registry); err != nil {
		t.Errorf("Resolve[reconcile.Service] while train disabled: %v", err)
	}
	if _, err := core.Resolve[train.TargetUnavailableReader](inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("Resolve[train.TargetUnavailableReader] while train disabled = %v, want ErrMissingProvider", err)
	}
}

// TestDefaultModulesDisabledExcludesTrain checks that disabled train settings
// are still validated and stored, EffectiveTrainConfig remains callable, and
// DefaultModules omits train without calling its constructor.
func TestDefaultModulesDisabledExcludesTrain(t *testing.T) {
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rulesPath, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	content := "reconcile:\n  rules: " + strconv.Quote(rulesPath) + `
train:
  enabled: false
  max-targets: 7
  projects:
    owner/repo:
      max-targets: 3
observe:
  enabled: false
`
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false for explicit train.enabled: false")
	}
	project := external.Project{Name: "owner/repo", Target: "main"}
	effective, err := cfg.EffectiveTrainConfig(project)
	if err != nil {
		t.Fatalf("EffectiveTrainConfig while disabled: %v", err)
	}
	if effective.MaxTargets != 3 {
		t.Errorf("EffectiveTrainConfig MaxTargets = %d, want stored override 3", effective.MaxTargets)
	}
	global, err := cfg.EffectiveTrainConfig(external.Project{Name: "other/repo", Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig other project: %v", err)
	}
	if global.MaxTargets != 7 {
		t.Errorf("EffectiveTrainConfig global MaxTargets = %d, want 7", global.MaxTargets)
	}

	original := defaultModuleConstructors
	trainCalls := 0
	ctors := original
	ctors.train = func(train.ModuleOptions) core.Module {
		trainCalls++
		return core.Module{Name: train.ModuleName}
	}
	defaultModuleConstructors = ctors
	t.Cleanup(func() { defaultModuleConstructors = original })

	modules := DefaultModules(cfg, testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
	want := []string{
		peers.ModuleName,
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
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
		if module.Name == train.ModuleName {
			t.Error("disabled DefaultModules includes train")
		}
	}
	if trainCalls != 0 {
		t.Errorf("train constructor called %d times while disabled, want 0", trainCalls)
	}
}

// TestDefaultModulesEnabledIncludesTrain checks train.enabled true assembles
// the train module at the session/ledger position through its constructor.
func TestDefaultModulesEnabledIncludesTrain(t *testing.T) {
	original := defaultModuleConstructors
	trainCalls := 0
	var gotOptions train.ModuleOptions
	ctors := original
	ctors.train = func(o train.ModuleOptions) core.Module {
		trainCalls++
		gotOptions = o
		return core.Module{Name: train.ModuleName}
	}
	defaultModuleConstructors = ctors
	t.Cleanup(func() { defaultModuleConstructors = original })

	cfg := Config{TrainEnabled: true}
	cfg.External.GitHubAPI = "http://127.0.0.1:4567"
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	modules := DefaultModules(cfg, clk)
	want := []string{
		external.ModuleName,
		session.ModuleName,
		train.ModuleName,
		ledger.ModuleName,
		changelogdb.ModuleName,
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
	}
	if trainCalls != 1 {
		t.Fatalf("train constructor called %d times while enabled, want 1", trainCalls)
	}
	if gotOptions.Clock != clock.Clock(clk) {
		t.Error("train.Clock is not the supplied clock")
	}
	if gotOptions.GitHubAPI != cfg.External.GitHubAPI {
		t.Errorf("train.GitHubAPI = %q, want %q", gotOptions.GitHubAPI, cfg.External.GitHubAPI)
	}
	if gotOptions.ConfigFor == nil {
		t.Fatal("train.ConfigFor = nil, want the effective config method")
	}
}

// TestDefaultModulesTrainMigrationsFollowGate checks migration declarations,
// schema fingerprints and offline migration follow train.enabled on fresh and
// baseline databases: disabled modules contribute no train migrations and keep
// the baseline fingerprint, while enabling train adds train migrations, changes
// the fingerprint and takes a safety backup before migrating an existing
// baseline database. Disabling train again after its migrations exist keeps the
// dormant train schema and fingerprint without a new backup.
func TestDefaultModulesTrainMigrationsFollowGate(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	disabled := DefaultModules(Config{}, clk)
	enabled := DefaultModules(Config{TrainEnabled: true}, clk)

	migrationModules := func(modules []core.Module) []string {
		var names []string
		for _, module := range modules {
			if moduleDeclaresMigrations(module) {
				names = append(names, module.Name)
			}
		}
		slices.Sort(names)
		return names
	}
	disabledMigrations := migrationModules(disabled)
	if slices.Contains(disabledMigrations, train.ModuleName) {
		t.Errorf("disabled migration modules = %v, want no train", disabledMigrations)
	}
	enabledMigrations := migrationModules(enabled)
	if !slices.Contains(enabledMigrations, train.ModuleName) {
		t.Errorf("enabled migration modules = %v, want train", enabledMigrations)
	}

	withoutTrain := slices.DeleteFunc(slices.Clone(enabled), func(module core.Module) bool {
		return module.Name == train.ModuleName
	})
	disabledFingerprint := migrateTestFingerprint(t, disabled)
	baselineFingerprint := migrateTestFingerprint(t, withoutTrain)
	if disabledFingerprint != baselineFingerprint {
		t.Errorf("disabled fingerprint = %s, want pre-train baseline fingerprint %s", disabledFingerprint, baselineFingerprint)
	}
	enabledFingerprint := migrateTestFingerprint(t, enabled)
	if enabledFingerprint == disabledFingerprint {
		t.Errorf("enabled fingerprint = %s, want a fingerprint that includes train migrations", enabledFingerprint)
	}

	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rulesPath, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
	dataDir := filepath.Join(dir, "data")
	writeConfig := func(trainBlock string) string {
		configPath := filepath.Join(dir, "config.yaml")
		content := "host:\n  data-dir: " + strconv.Quote(dataDir) + "\n" +
			"reconcile:\n  rules: " + strconv.Quote(rulesPath) + "\n" + trainBlock
		if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write config file: %v", err)
		}
		return configPath
	}
	runMigrate := func(configPath string) {
		t.Helper()
		if err := migrateTestRunModules(t, configPath, DefaultModules); err != nil {
			t.Fatalf("migrate %s: %v", configPath, err)
		}
	}
	tableCount := func(name string) int {
		t.Helper()
		return startTestQueryInt(t, pathsOf(dataDir).Database,
			"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name)
	}
	trainMigrationRows := func() int {
		t.Helper()
		return startTestQueryInt(t, pathsOf(dataDir).Database,
			"SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName)
	}
	trainTables := func() int {
		t.Helper()
		return startTestQueryInt(t, pathsOf(dataDir).Database,
			"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'train_%'")
	}

	disabledConfig := writeConfig("train:\n  enabled: false\nobserve:\n  enabled: false\n")
	if _, err := LoadConfig(disabledConfig); err != nil {
		t.Fatalf("LoadConfig disabled: %v", err)
	}
	runMigrate(disabledConfig)
	if got := tableCount("train_targets"); got != 0 {
		t.Errorf("disabled migrate created train_targets: count %d", got)
	}
	if got := trainMigrationRows(); got != 0 {
		t.Errorf("disabled migrate recorded %d train migrations, want 0", got)
	}
	if got := trainTables(); got != 0 {
		t.Errorf("disabled migrate created %d train tables, want 0", got)
	}
	stored, exists, err := readFingerprint(pathsOf(dataDir).Fingerprint)
	if err != nil || !exists {
		t.Fatalf("readFingerprint after disabled migrate: exists=%v err=%v", exists, err)
	}
	if stored != disabledFingerprint {
		t.Errorf("disabled stored fingerprint = %s, want %s", stored, disabledFingerprint)
	}
	if backups := migrateTestBackupNames(t, pathsOf(dataDir).Backups); len(backups) != 0 {
		t.Errorf("disabled migrate created backups %v, want none", backups)
	}

	enabledConfig := writeConfig("train:\n  enabled: true\n")
	if _, loadErr := LoadConfig(enabledConfig); loadErr != nil {
		t.Fatalf("LoadConfig enabled: %v", loadErr)
	}
	runMigrate(enabledConfig)
	if got := tableCount("train_targets"); got != 1 {
		t.Errorf("enabled migrate train_targets count = %d, want 1", got)
	}
	if got := trainMigrationRows(); got == 0 {
		t.Error("enabled migrate recorded no train migrations")
	}
	if got := trainTables(); got == 0 {
		t.Error("enabled migrate created no train tables")
	}
	stored, exists, err = readFingerprint(pathsOf(dataDir).Fingerprint)
	if err != nil || !exists {
		t.Fatalf("readFingerprint after enabled migrate: exists=%v err=%v", exists, err)
	}
	if stored != enabledFingerprint {
		t.Errorf("enabled stored fingerprint = %s, want %s", stored, enabledFingerprint)
	}
	if backups := migrateTestBackupNames(t, pathsOf(dataDir).Backups); len(backups) != 1 {
		t.Errorf("enabling train backup count = %d, want exactly 1: %v", len(backups), backups)
	}

	writeConfig("train:\n  enabled: false\nobserve:\n  enabled: false\n")
	runMigrate(disabledConfig)
	if got := tableCount("train_targets"); got != 1 {
		t.Errorf("dormant migrate train_targets count = %d, want retained 1", got)
	}
	if got := trainTables(); got == 0 {
		t.Error("dormant migrate dropped train tables")
	}
	if got := trainMigrationRows(); got == 0 {
		t.Error("dormant migrate dropped train migration records")
	}
	stored, exists, err = readFingerprint(pathsOf(dataDir).Fingerprint)
	if err != nil || !exists {
		t.Fatalf("readFingerprint after dormant migrate: exists=%v err=%v", exists, err)
	}
	if stored != enabledFingerprint {
		t.Errorf("dormant stored fingerprint = %s, want enabled %s", stored, enabledFingerprint)
	}
	if backups := migrateTestBackupNames(t, pathsOf(dataDir).Backups); len(backups) != 1 {
		t.Errorf("dormant migrate backup count = %d, want unchanged 1: %v", len(backups), backups)
	}
}
