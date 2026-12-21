package host

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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

// TestDefaultModulesOrder checks that the production module list matches the
// pre-train baseline order when train is disabled by default and inserts train
// between session and ledger when train.enabled is true.
func TestDefaultModulesOrder(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	baseline := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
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
		notify.ModuleName,
		reconcile.ModuleName,
		telemetry.ModuleName,
		stats.ModuleName,
		dashboard.ModuleName,
		speedwebui.ModuleName,
	}
	cases := []struct {
		name string
		c    Config
		want []string
	}{
		{name: "disabled default", c: Config{}, want: baseline},
		{name: "enabled", c: Config{TrainEnabled: true}, want: withTrain},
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

	c := Config{TrainEnabled: true}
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
	cases := []struct {
		name      string
		train     bool
		wantStart []string
		wantStop  []string
	}{
		{
			name:  "disabled baseline",
			train: false,
			wantStart: []string{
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
			},
		},
		{
			name:  "enabled train",
			train: true,
			wantStart: []string{
				"start " + external.ModuleName,
				"start " + session.ModuleName,
				"start " + ledger.ModuleName,
				"start " + notify.ModuleName,
				"start " + reconcile.ModuleName,
				"start " + telemetry.ModuleName,
				"start " + dashboard.ModuleName,
				"start " + stats.ModuleName,
				"start " + train.ModuleName,
			},
			wantStop: []string{
				"stop " + train.ModuleName,
				"stop " + stats.ModuleName,
				"stop " + dashboard.ModuleName,
				"stop " + telemetry.ModuleName,
				"stop " + reconcile.ModuleName,
				"stop " + notify.ModuleName,
				"stop " + ledger.ModuleName,
				"stop " + session.ModuleName,
				"stop " + external.ModuleName,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := startTestConfig(dir)
			cfg.TrainEnabled = tc.train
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

			if got := businessLifecycleEvents(recorder.snapshot(), "start"); !slices.Equal(got, tc.wantStart) {
				t.Fatalf("module start order = %v, want %v", got, tc.wantStart)
			}

			stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := inst.Stop(stopCtx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := businessLifecycleEvents(recorder.snapshot(), "stop"); !slices.Equal(got, tc.wantStop) {
				t.Fatalf("module stop order = %v, want %v", got, tc.wantStop)
			}
		})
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
		external.ModuleName,
		session.ModuleName,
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
// schema fingerprints and offline migration follow train.enabled: disabled
// modules contribute no train migrations and keep the baseline fingerprint,
// while enabling train adds train migrations, changes the fingerprint and
// takes a safety backup before migrating an existing baseline database.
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
		if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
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

	disabledConfig := writeConfig("")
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
}
