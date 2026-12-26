package host_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/train"
)

func trainConfigLoad(t *testing.T, dir, name, trainBlock string) (host.Config, error) {
	t.Helper()
	rules := configTestRules(t, dir)
	content := fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules))
	if trainBlock != "" {
		content += trainBlock
	}
	configPath := configTestWriteFile(t, filepath.Join(dir, name+".yaml"), content)
	return host.LoadConfig(configPath)
}

func trainConfigEffective(t *testing.T, c host.Config, project external.Project) train.Config {
	t.Helper()
	got, err := c.EffectiveTrainConfig(project)
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(%+v): %v", project, err)
	}
	return got
}

func trainConfigWantConfigError(t *testing.T, err error, key string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want *apperr.Error with Code apperr.ConfigError for %s", key)
	}
	var configErr *apperr.Error
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Fatalf("error = %T %v, want *apperr.Error with Code apperr.ConfigError", err, err)
	}
	gotKey, _, _, ok := configErr.ConfigParts()
	if !ok {
		t.Fatalf("ConfigError %v has no ConfigParts", configErr)
	}
	if gotKey != key {
		t.Errorf("ConfigParts key = %q, want %q", gotKey, key)
	}
	return configErr
}

// TestTrainConfigDefaultsAndEffective checks that a minimal configuration has
// no train section, uses the documented train defaults, takes the project target
// as the default and allowed target, and does not touch the data directory.
func TestTrainConfigDefaultsAndEffective(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	got, err := trainConfigLoad(t, dir, "config", "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got.BackupKeep != 5 {
		t.Errorf("BackupKeep = %d, want 5", got.BackupKeep)
	}
	if !got.TrainEnabled {
		t.Error("TrainEnabled = false, want default true")
	}
	project := external.Project{Name: "Owner/Repo", Target: "main"}
	effective := trainConfigEffective(t, got, project)
	want := train.DefaultConfig()
	want.DefaultTarget = "main"
	want.AllowedTargets = []string{"main"}
	if !reflect.DeepEqual(effective, want) {
		t.Errorf("EffectiveTrainConfig = %+v, want %+v", effective, want)
	}
	if !effective.AllowsTarget("main") || effective.AllowsTarget("release") {
		t.Errorf("AllowsTarget with default allowed targets = %v", effective.AllowedTargets)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".local", "share", "devflow")); !os.IsNotExist(statErr) {
		t.Errorf("LoadConfig created the data directory: %v", statErr)
	}
}

// TestTrainConfigAllKeysGlobalAndProject checks every supported train key can
// be set globally and overridden per project, including nullable jobs.
func TestTrainConfigAllKeysGlobalAndProject(t *testing.T) {
	dir := t.TempDir()
	block := `train:
  allowed-targets: [main, "release/*"]
  max-targets: 1000
  train-capacity: 12
  poll-interval: 2m
  failure-timeout: 45m
  submit-window-timeout: 7m
  max-concurrent-jobs: 3
  self-hosted-labels: [linux, gpu]
  history-retention: 720h
  event-retention: 2160h
  cleanup-interval: 1m
  projects:
    Owner/Repo:
      allowed-targets: ["release/*"]
      max-targets: 1
      train-capacity: 1
      poll-interval: 500ms
      failure-timeout: 1m
      submit-window-timeout: 90s
      max-concurrent-jobs: 1
      self-hosted-labels: [linux]
      history-retention: 720h
      event-retention: 720h
      cleanup-interval: 90s
    other/repo:
      max-targets: 7
`
	cfg, err := trainConfigLoad(t, dir, "config", block)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	global := trainConfigEffective(t, cfg, external.Project{Name: "none/repo", Target: "main"})
	wantGlobal := train.Config{
		DefaultTarget:       "main",
		AllowedTargets:      []string{"main", "release/*"},
		MaxTargets:          1000,
		TrainCapacity:       12,
		PollInterval:        2 * time.Minute,
		FailureTimeout:      45 * time.Minute,
		SubmitWindowTimeout: 7 * time.Minute,
		MaxConcurrentJobs:   intPointer(3),
		SelfHostedLabels:    []string{"linux", "gpu"},
		HistoryRetention:    720 * time.Hour,
		EventRetention:      2160 * time.Hour,
		CleanupInterval:     time.Minute,
	}
	if !reflect.DeepEqual(global, wantGlobal) {
		t.Errorf("global effective = %+v, want %+v", global, wantGlobal)
	}

	project := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "release/v1"})
	wantProject := train.Config{
		DefaultTarget:       "release/v1",
		AllowedTargets:      []string{"release/*"},
		MaxTargets:          1,
		TrainCapacity:       1,
		PollInterval:        500 * time.Millisecond,
		FailureTimeout:      time.Minute,
		SubmitWindowTimeout: 90 * time.Second,
		MaxConcurrentJobs:   intPointer(1),
		SelfHostedLabels:    []string{"linux"},
		HistoryRetention:    720 * time.Hour,
		EventRetention:      720 * time.Hour,
		CleanupInterval:     90 * time.Second,
	}
	if !reflect.DeepEqual(project, wantProject) {
		t.Errorf("project effective = %+v, want %+v", project, wantProject)
	}

	other := trainConfigEffective(t, cfg, external.Project{Name: "other/repo", Target: "main"})
	if other.MaxTargets != 7 {
		t.Errorf("other/repo MaxTargets = %d, want 7", other.MaxTargets)
	}
	if other.PollInterval != 2*time.Minute {
		t.Errorf("other/repo PollInterval = %s, want global 2m", other.PollInterval)
	}
}

func intPointer(v int) *int { return &v }

// TestTrainConfigEnabledDefaultAndExplicit checks train.enabled and
// observe.enabled default to true when their sections are absent, empty or
// null, explicit YAML booleans are preserved, and effective observe enabled
// with train disabled is rejected.
func TestTrainConfigEnabledDefaultAndExplicit(t *testing.T) {
	cases := []struct {
		name        string
		block       string
		wantTrain   bool
		wantObserve bool
		wantsError  []string
	}{
		{name: "no train or observe section", block: "", wantTrain: true, wantObserve: true},
		{name: "empty train section", block: "train: {}\n", wantTrain: true, wantObserve: true},
		{name: "empty observe section", block: "observe: {}\n", wantTrain: true, wantObserve: true},
		{name: "null train section", block: "train: null\n", wantTrain: true, wantObserve: true},
		{name: "null observe section", block: "observe: null\n", wantTrain: true, wantObserve: true},
		{name: "train enabled false with observe false", block: "train:\n  enabled: false\nobserve:\n  enabled: false\n", wantTrain: false, wantObserve: false},
		{name: "observe enabled false with default train", block: "observe:\n  enabled: false\n", wantTrain: true, wantObserve: false},
		{name: "train enabled true", block: "train:\n  enabled: true\n", wantTrain: true, wantObserve: true},
		{name: "both explicit true", block: "train:\n  enabled: true\nobserve:\n  enabled: true\n", wantTrain: true, wantObserve: true},
		{
			name:       "train false with default observe",
			block:      "train:\n  enabled: false\n",
			wantsError: []string{"observe.enabled", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
		},
		{
			name:       "train false with explicit observe true",
			block:      "train:\n  enabled: false\nobserve:\n  enabled: true\n",
			wantsError: []string{"observe.enabled", "true", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg, err := trainConfigLoad(t, dir, "config", tc.block)
			if len(tc.wantsError) > 0 {
				configTestAssertError(t, err, filepath.Join(dir, "config.yaml"), tc.wantsError...)
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if cfg.TrainEnabled != tc.wantTrain {
				t.Errorf("TrainEnabled = %v, want %v", cfg.TrainEnabled, tc.wantTrain)
			}
			if cfg.Observe.Enabled != tc.wantObserve {
				t.Errorf("Observe.Enabled = %v, want %v", cfg.Observe.Enabled, tc.wantObserve)
			}
		})
	}
	var zero host.Config
	if zero.TrainEnabled {
		t.Error("zero Config.TrainEnabled = true, want false")
	}
	if zero.Observe.Enabled {
		t.Error("zero Config.Observe.Enabled = true, want false")
	}
}

// TestTrainConfigEnabledInvalidValues checks non-boolean train.enabled values
// fail with the existing per-key config error format and sorted error order.
func TestTrainConfigEnabledInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		value string
		wants []string
	}{
		{name: "null", value: "null", wants: []string{"train.enabled: invalid value null, has the wrong type; must be true or false"}},
		{name: "string", value: `"true"`, wants: []string{`train.enabled: invalid value "true", has the wrong type; must be true or false`}},
		{name: "number", value: "1", wants: []string{"train.enabled: invalid value 1, has the wrong type; must be true or false"}},
		{name: "list", value: "[true]", wants: []string{"train.enabled: invalid value [true], has the wrong type; must be true or false"}},
		{name: "mapping", value: "{a: true}", wants: []string{"train.enabled: invalid value", "has the wrong type; must be true or false"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\ntrain:\n  enabled: %s\n", configTestQuote(rules), tc.value))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, append([]string{"train.enabled"}, tc.wants...)...)
		})
	}

	dir := t.TempDir()
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`reconcile:
  rules: %s
train:
  enabled: maybe
  max-targets: 0
  projects:
    owner/repo:
      enabled: true
`, configTestQuote(rules)))
	var first string
	for i := 0; i < 5; i++ {
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath,
			"train.enabled: invalid value \"maybe\", has the wrong type; must be true or false",
			"train.max-targets: invalid value 0, must be between 1 and 1000",
			"train.projects.owner/repo.enabled")
		if i == 0 {
			first = err.Error()
			continue
		}
		if err.Error() != first {
			t.Fatalf("error order changed between runs:\nfirst:\n%s\nlater:\n%s", first, err.Error())
		}
	}
	enabledAt := strings.Index(first, "train.enabled:")
	maxTargetsAt := strings.Index(first, "train.max-targets:")
	projectEnabledAt := strings.Index(first, "train.projects.owner/repo.enabled:")
	if enabledAt < 0 || maxTargetsAt < 0 || projectEnabledAt < 0 ||
		enabledAt >= maxTargetsAt || maxTargetsAt >= projectEnabledAt {
		t.Errorf("train error lines are not in sorted order:\n%s", first)
	}
}

// TestTrainConfigEnabledWithOverrides checks explicit false with valid
// overrides stores them and keeps EffectiveTrainConfig callable, enabled with
// no train settings uses train defaults, and validation still fails invalid
// train settings while disabled.
func TestTrainConfigEnabledWithOverrides(t *testing.T) {
	dir := t.TempDir()
	block := `train:
  enabled: false
  max-targets: 12
  poll-interval: 30s
  projects:
    owner/repo:
      max-targets: 4
      self-hosted-labels: [linux]
observe:
  enabled: false
`
	cfg, err := trainConfigLoad(t, dir, "disabled-with-overrides", block)
	if err != nil {
		t.Fatalf("LoadConfig disabled with overrides: %v", err)
	}
	if cfg.TrainEnabled {
		t.Error("TrainEnabled = true, want false")
	}
	project := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "release/1"})
	if project.MaxTargets != 4 || project.PollInterval != 30*time.Second ||
		!reflect.DeepEqual(project.SelfHostedLabels, []string{"linux"}) {
		t.Errorf("disabled EffectiveTrainConfig = %+v, want stored overrides", project)
	}
	if !reflect.DeepEqual(project.AllowedTargets, []string{"release/1"}) {
		t.Errorf("disabled EffectiveTrainConfig AllowedTargets = %v, want project target", project.AllowedTargets)
	}

	enabledDefaults, err := trainConfigLoad(t, dir, "enabled-defaults", "train:\n  enabled: true\n")
	if err != nil {
		t.Fatalf("LoadConfig enabled defaults: %v", err)
	}
	if !enabledDefaults.TrainEnabled {
		t.Error("TrainEnabled = false, want true")
	}
	defaults := trainConfigEffective(t, enabledDefaults, external.Project{Name: "owner/repo", Target: "main"})
	wantDefaults := train.DefaultConfig()
	wantDefaults.DefaultTarget = "main"
	wantDefaults.AllowedTargets = []string{"main"}
	if !reflect.DeepEqual(defaults, wantDefaults) {
		t.Errorf("enabled defaults EffectiveTrainConfig = %+v, want %+v", defaults, wantDefaults)
	}

	enabledOverrides, err := trainConfigLoad(t, dir, "enabled-with-overrides", `train:
  enabled: true
  max-targets: 9
  projects:
    owner/repo:
      allowed-targets: [main, develop]
`)
	if err != nil {
		t.Fatalf("LoadConfig enabled with overrides: %v", err)
	}
	if !enabledOverrides.TrainEnabled {
		t.Error("TrainEnabled = false, want true")
	}
	effective := trainConfigEffective(t, enabledOverrides, external.Project{Name: "owner/repo", Target: "develop"})
	if effective.MaxTargets != 9 || !reflect.DeepEqual(effective.AllowedTargets, []string{"main", "develop"}) {
		t.Errorf("enabled EffectiveTrainConfig = %+v, want global max-targets 9 and project allowed-targets", effective)
	}

	for _, tc := range []struct {
		name  string
		block string
		wants []string
	}{
		{
			name:  "disabled invalid value",
			block: "train:\n  enabled: false\n  max-targets: 0\nobserve:\n  enabled: false\n",
			wants: []string{"train.max-targets", "between 1 and 1000"},
		},
		{
			name:  "disabled unknown key",
			block: "train:\n  enabled: false\n  bogus: 1\nobserve:\n  enabled: false\n",
			wants: []string{"train.bogus", "unknown key"},
		},
		{
			name:  "disabled invalid project override",
			block: "train:\n  enabled: false\n  projects:\n    owner/repo:\n      poll-interval: 90d\nobserve:\n  enabled: false\n",
			wants: []string{"train.projects.owner/repo.poll-interval", "days are not supported"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), tc.block))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
		})
	}
}

// TestTrainConfigEnabledProjectRejected checks project-level enabled is
// rejected as an unknown project key while remaining valid globally.
func TestTrainConfigEnabledProjectRejected(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{name: "true", value: "true"},
		{name: "false", value: "false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			block := fmt.Sprintf(`train:
  enabled: true
  projects:
    owner/repo:
      enabled: %s
`, tc.value)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), block))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath,
				"train.projects.owner/repo.enabled",
				"unknown key",
				"only allowed-targets, cleanup-interval, event-retention, failure-timeout, history-retention, max-concurrent-jobs, max-targets, poll-interval, self-hosted-labels, submit-window-timeout, train-capacity are accepted")
		})
	}
}

// TestEffectiveTrainConfigPrecedenceAndIsolation checks project overrides win
// over global settings, unmatched overrides are ignored, project names match
// case-insensitively, and returned slices/pointers cannot mutate Config.
func TestEffectiveTrainConfigPrecedenceAndIsolation(t *testing.T) {
	dir := t.TempDir()
	block := `train:
  max-targets: 50
  poll-interval: 1m
  max-concurrent-jobs: 5
  self-hosted-labels: [global-a, global-b]
  allowed-targets: [main, "release/*"]
  projects:
    Owner/Repo:
      max-targets: 7
      self-hosted-labels: [project-a]
    other/repo:
      allowed-targets: [main]
      max-targets: 9
`
	cfg, err := trainConfigLoad(t, dir, "config", block)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	project := trainConfigEffective(t, cfg, external.Project{Name: "OWNER/repo", Target: "main"})
	if project.MaxTargets != 7 {
		t.Errorf("project MaxTargets = %d, want 7", project.MaxTargets)
	}
	if project.PollInterval != time.Minute {
		t.Errorf("project PollInterval = %s, want global 1m", project.PollInterval)
	}
	if project.MaxConcurrentJobs == nil || *project.MaxConcurrentJobs != 5 {
		t.Errorf("project MaxConcurrentJobs = %v, want global 5", project.MaxConcurrentJobs)
	}
	if !reflect.DeepEqual(project.SelfHostedLabels, []string{"project-a"}) {
		t.Errorf("project SelfHostedLabels = %v, want [project-a]", project.SelfHostedLabels)
	}
	if !reflect.DeepEqual(project.AllowedTargets, []string{"main", "release/*"}) {
		t.Errorf("project AllowedTargets = %v, want global patterns", project.AllowedTargets)
	}

	// The project allowed-targets override makes a project target match.
	other := trainConfigEffective(t, cfg, external.Project{Name: "other/repo", Target: "main"})
	if !reflect.DeepEqual(other.AllowedTargets, []string{"main"}) {
		t.Errorf("other AllowedTargets = %v, want [main]", other.AllowedTargets)
	}
	if other.MaxTargets != 9 {
		t.Errorf("other MaxTargets = %d, want 9", other.MaxTargets)
	}

	// Unmatched project overrides are ignored; the global settings apply.
	unmatched := trainConfigEffective(t, cfg, external.Project{Name: "unknown/repo", Target: "main"})
	if unmatched.MaxTargets != 50 || unmatched.PollInterval != time.Minute {
		t.Errorf("unmatched effective = %+v, want global values", unmatched)
	}

	// Mutating the returned config must not affect later calls.
	project.AllowedTargets[0] = "changed"
	project.SelfHostedLabels[0] = "changed"
	*project.MaxConcurrentJobs = 99
	project.MaxTargets = 123
	again := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "main"})
	if again.AllowedTargets[0] != "main" || again.SelfHostedLabels[0] != "project-a" ||
		*again.MaxConcurrentJobs != 5 || again.MaxTargets != 7 {
		t.Errorf("EffectiveTrainConfig result mutated Config: %+v", again)
	}
	if again.MaxConcurrentJobs == project.MaxConcurrentJobs {
		t.Error("EffectiveTrainConfig returned a shared MaxConcurrentJobs pointer")
	}
}

// TestEffectiveTrainConfigUnmatchedOverrideIgnored checks a project override
// with allowed-targets does not affect a different project.
func TestEffectiveTrainConfigUnmatchedOverrideIgnored(t *testing.T) {
	dir := t.TempDir()
	cfg, err := trainConfigLoad(t, dir, "config", `train:
  projects:
    Some/Other:
      allowed-targets: ["release/*"]
      max-targets: 2
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	got := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "main"})
	if !reflect.DeepEqual(got.AllowedTargets, []string{"main"}) {
		t.Errorf("AllowedTargets = %v, want [main]", got.AllowedTargets)
	}
	if got.MaxTargets != 64 {
		t.Errorf("MaxTargets = %d, want default 64", got.MaxTargets)
	}
}

// TestEffectiveTrainConfigAllowedTargetsDefault checks allowed targets default
// to the project target when neither global nor project config sets them.
func TestEffectiveTrainConfigAllowedTargetsDefault(t *testing.T) {
	dir := t.TempDir()
	cfg, err := trainConfigLoad(t, dir, "config", `train:
  max-targets: 10
  projects:
    owner/repo:
      train-capacity: 2
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	got := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "release/1"})
	if !reflect.DeepEqual(got.AllowedTargets, []string{"release/1"}) {
		t.Errorf("AllowedTargets = %v, want [release/1]", got.AllowedTargets)
	}
	// An explicit empty allowed-targets list also normalizes to the project target.
	cfg, err = trainConfigLoad(t, dir, "empty-allowed", `train:
  allowed-targets: []
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	got = trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "develop"})
	if !reflect.DeepEqual(got.AllowedTargets, []string{"develop"}) {
		t.Errorf("AllowedTargets = %v, want [develop]", got.AllowedTargets)
	}
}

// TestEffectiveTrainConfigMaxConcurrentJobsNull checks null explicitly means
// unlimited and is distinct from absent and from a global value.
func TestEffectiveTrainConfigMaxConcurrentJobsNull(t *testing.T) {
	dir := t.TempDir()
	cfg, err := trainConfigLoad(t, dir, "global-value", `train:
  max-concurrent-jobs: 4
  projects:
    a/omitted: {}
    a/null:
      max-concurrent-jobs: null
    a/two:
      max-concurrent-jobs: 2
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cases := []struct {
		name    string
		project string
		want    *int
	}{
		{name: "global value for omitted project", project: "a/omitted", want: intPointer(4)},
		{name: "project override value", project: "a/two", want: intPointer(2)},
		{name: "project null overrides global", project: "a/null", want: nil},
		{name: "unmatched uses global", project: "z/other", want: intPointer(4)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := trainConfigEffective(t, cfg, external.Project{Name: tc.project, Target: "main"})
			if !reflect.DeepEqual(got.MaxConcurrentJobs, tc.want) {
				t.Errorf("MaxConcurrentJobs = %v, want %v", got.MaxConcurrentJobs, tc.want)
			}
		})
	}

	t.Run("absent both is unlimited", func(t *testing.T) {
		cfg, err := trainConfigLoad(t, dir, "absent", "train:\n  poll-interval: 10s\n")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		got := trainConfigEffective(t, cfg, external.Project{Name: "a/b", Target: "main"})
		if got.MaxConcurrentJobs != nil {
			t.Errorf("MaxConcurrentJobs = %v, want nil", *got.MaxConcurrentJobs)
		}
	})

	t.Run("global null explicit unlimited", func(t *testing.T) {
		cfg, err := trainConfigLoad(t, dir, "global-null", "train:\n  max-concurrent-jobs: null\n")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		got := trainConfigEffective(t, cfg, external.Project{Name: "a/b", Target: "main"})
		if got.MaxConcurrentJobs != nil {
			t.Errorf("MaxConcurrentJobs = %v, want nil", *got.MaxConcurrentJobs)
		}
	})

	t.Run("project value overrides global null", func(t *testing.T) {
		cfg, err := trainConfigLoad(t, dir, "global-null-project-value", `train:
  max-concurrent-jobs: null
  projects:
    a/b:
      max-concurrent-jobs: 3
`)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		got := trainConfigEffective(t, cfg, external.Project{Name: "a/b", Target: "main"})
		if !reflect.DeepEqual(got.MaxConcurrentJobs, intPointer(3)) {
			t.Errorf("MaxConcurrentJobs = %v, want 3", got.MaxConcurrentJobs)
		}
	})
}

// TestEffectiveTrainConfigErrors checks effective validation errors are
// returned as *apperr.Error values with Code apperr.ConfigError and
// train.<field> keys.
func TestEffectiveTrainConfigErrors(t *testing.T) {
	dir := t.TempDir()
	cfg, err := trainConfigLoad(t, dir, "config", `train:
  allowed-targets: ["release/*"]
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	_, err = cfg.EffectiveTrainConfig(external.Project{Name: "owner/repo", Target: "main"})
	configErr := trainConfigWantConfigError(t, err, "train.default-target")
	key, value, reason, ok := configErr.ConfigParts()
	if !ok || key != "train.default-target" || value != "main" || !strings.Contains(reason, "allowed-targets") {
		t.Errorf("ConfigParts = (%q, %q, %q, %v), want key train.default-target, value main, reason matching allowed-targets", key, value, reason, ok)
	}
	if got := configErr.Error(); !strings.HasPrefix(got, "config-error: train.default-target (main): ") {
		t.Errorf("ConfigError.Error() = %q, want config-error prefix with key and value", got)
	}

	_, err = cfg.EffectiveTrainConfig(external.Project{Name: "owner/repo", Target: "   "})
	configErr = trainConfigWantConfigError(t, err, "train.default-target")
	_, _, reason, ok = configErr.ConfigParts()
	if !ok || !strings.Contains(reason, "non-empty") {
		t.Errorf("ConfigParts reason = %q (ok %v), want non-empty", reason, ok)
	}

	// LoadConfig accepts patterns without a default target: ValidateValues only.
	if _, err := trainConfigLoad(t, dir, "values-only", `train:
  allowed-targets: ["release/*"]
  max-targets: 1
`); err != nil {
		t.Fatalf("LoadConfig rejected a valid template with no default target: %v", err)
	}
}

// TestTrainConfigInvalidKeys checks unsupported and unknown keys are rejected
// globally and in project overrides.
func TestTrainConfigInvalidKeys(t *testing.T) {
	cases := []struct {
		name  string
		block string
		wants []string
	}{
		{
			name:  "global default-target",
			block: "train:\n  default-target: main\n",
			wants: []string{"train.default-target", `"main"`, "default-target", "not supported"},
		},
		{
			name:  "project default-target",
			block: "train:\n  projects:\n    owner/repo:\n      default-target: main\n",
			wants: []string{"train.projects.owner/repo.default-target", `"main"`, "default-target", "not supported"},
		},
		{
			name:  "global github mapping",
			block: "train:\n  github:\n    owner: octo\n",
			wants: []string{"train.github", "unknown key"},
		},
		{
			name:  "global github dotted key",
			block: "train:\n  github.owner: octo\n",
			wants: []string{"train.github.owner", `"octo"`, "unknown key"},
		},
		{
			name:  "project github mapping",
			block: "train:\n  projects:\n    owner/repo:\n      github:\n        repo: x\n",
			wants: []string{"train.projects.owner/repo.github", "unknown key"},
		},
		{
			name:  "global observe mapping",
			block: "train:\n  observe:\n    metrics: true\n",
			wants: []string{"train.observe", "unknown key"},
		},
		{
			name:  "global observe dotted key",
			block: "train:\n  observe.metrics: true\n",
			wants: []string{"train.observe.metrics", "true", "unknown key"},
		},
		{
			name:  "project observe mapping",
			block: "train:\n  projects:\n    owner/repo:\n      observe:\n        metrics: false\n",
			wants: []string{"train.projects.owner/repo.observe", "unknown key"},
		},
		{
			name:  "global unknown key",
			block: "train:\n  bogus: 1\n",
			wants: []string{"train.bogus", "1", "unknown key", "allowed-targets"},
		},
		{
			name:  "project unknown key",
			block: "train:\n  projects:\n    owner/repo:\n      bogus: x\n",
			wants: []string{"train.projects.owner/repo.bogus", `"x"`, "unknown key"},
		},
		{
			name:  "project nested projects",
			block: "train:\n  projects:\n    owner/repo:\n      projects:\n        other/repo:\n          max-targets: 1\n",
			wants: []string{"train.projects.owner/repo.projects", "nested projects", "not supported"},
		},
		{
			name:  "project nested projects list",
			block: "train:\n  projects:\n    owner/repo:\n      projects: []\n",
			wants: []string{"train.projects.owner/repo.projects", "nested projects", "not supported"},
		},
		{
			name:  "train projects wrong type",
			block: "train:\n  projects: []\n",
			wants: []string{"train.projects", "[]", "wrong type", "mapping"},
		},
		{
			name:  "project mapping wrong type",
			block: "train:\n  projects:\n    owner/repo: []\n",
			wants: []string{"train.projects.owner/repo", "[]", "wrong type", "mapping"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), tc.block))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
		})
	}
}

// TestTrainConfigProjectKeyValidation checks owner/repo key syntax and
// case-insensitive duplicate detection.
func TestTrainConfigProjectKeyValidation(t *testing.T) {
	invalid := []string{
		"noslash",
		"/repo",
		"owner/",
		"owner/repo/extra",
		"owner/re po",
		"owner/repo!",
		"owner/..",
		"../repo",
		"owner/.",
		"acme/app@41",
		"acme//app",
		"./app",
		"../app",
		"acme/.",
		"acme/..",
	}
	for _, key := range invalid {
		t.Run("invalid/"+key, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\ntrain:\n  projects:\n    %s:\n      max-targets: 1\n", configTestQuote(rules), configTestQuote(key)))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, "train.projects", key, "owner/repo")
		})
	}

	valid := []string{"owner/repo", "my-org/my_repo.v2", "A/B", ".hidden/app", "acme/..."}
	for _, key := range valid {
		t.Run("valid/"+key, func(t *testing.T) {
			dir := t.TempDir()
			cfg, err := trainConfigLoad(t, dir, "config", fmt.Sprintf("train:\n  projects:\n    %s:\n      max-targets: 1\n", configTestQuote(key)))
			if err != nil {
				t.Fatalf("LoadConfig rejected %q: %v", key, err)
			}
			got := trainConfigEffective(t, cfg, external.Project{Name: key, Target: "main"})
			if got.MaxTargets != 1 {
				t.Errorf("MaxTargets = %d, want 1", got.MaxTargets)
			}
		})
	}

	for _, pair := range [][2]string{
		{"Owner/Repo", "owner/repo"},
		{"owner/REPO", "Owner/Repo"},
		{"A/B", "a/b"},
	} {
		t.Run("duplicate/"+pair[0]+"/"+pair[1], func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\ntrain:\n  projects:\n    %s:\n      max-targets: 1\n    %s:\n      max-targets: 2\n", configTestQuote(rules), configTestQuote(pair[0]), configTestQuote(pair[1])))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, "train.projects", "duplicate", "case-insensitive", pair[0], pair[1])
		})
	}
}

// TestTrainConfigInvalidValues checks invalid types, syntax and ranges for
// every train key, both globally and in project overrides.
func TestTrainConfigInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		field string
		value string
		wants []string
	}{
		{name: "max targets zero", field: "max-targets", value: "0", wants: []string{"0", "between 1 and 1000"}},
		{name: "max targets over limit", field: "max-targets", value: "1001", wants: []string{"1001", "between 1 and 1000"}},
		{name: "max targets negative", field: "max-targets", value: "-1", wants: []string{"-1", "between 1 and 1000"}},
		{name: "max targets numeric string", field: "max-targets", value: `"10"`, wants: []string{`"10"`, "wrong type", "integer"}},
		{name: "max targets fraction", field: "max-targets", value: "1.5", wants: []string{"1.5", "wrong type", "integer"}},
		{name: "max targets list", field: "max-targets", value: "[1]", wants: []string{"[1]", "wrong type", "integer"}},
		{name: "max targets bool", field: "max-targets", value: "true", wants: []string{"true", "wrong type", "integer"}},
		{name: "train capacity zero", field: "train-capacity", value: "0", wants: []string{"0", "at least 1"}},
		{name: "train capacity negative", field: "train-capacity", value: "-2", wants: []string{"-2", "at least 1"}},
		{name: "train capacity wrong type", field: "train-capacity", value: `"2"`, wants: []string{`"2"`, "wrong type", "integer"}},
		{name: "poll interval zero", field: "poll-interval", value: "0s", wants: []string{"0s", "greater than 0"}},
		{name: "poll interval negative", field: "poll-interval", value: "-5s", wants: []string{"-5s", "greater than 0"}},
		{name: "poll interval day suffix", field: "poll-interval", value: "90d", wants: []string{"90d", "days are not supported", "invalid"}},
		{name: "poll interval bad string", field: "poll-interval", value: `"soon"`, wants: []string{`"soon"`, "days are not supported", "invalid"}},
		{name: "poll interval number", field: "poll-interval", value: "20", wants: []string{"20", "wrong type", "Go duration"}},
		{name: "poll interval list", field: "poll-interval", value: "[1m]", wants: []string{"[1m]", "wrong type", "Go duration"}},
		{name: "poll interval out of range", field: "poll-interval", value: "9999999h", wants: []string{"9999999h", "days are not supported"}},
		{name: "failure timeout zero", field: "failure-timeout", value: "0s", wants: []string{"0s", "greater than 0"}},
		{name: "failure timeout negative", field: "failure-timeout", value: "-1m", wants: []string{"-1m", "greater than 0"}},
		{name: "failure timeout day suffix", field: "failure-timeout", value: "90d", wants: []string{"90d", "days are not supported"}},
		{name: "submit window timeout zero", field: "submit-window-timeout", value: "0s", wants: []string{"0s", "greater than 0"}},
		{name: "submit window timeout negative", field: "submit-window-timeout", value: "-1m", wants: []string{"-1m", "greater than 0"}},
		{name: "submit window timeout day suffix", field: "submit-window-timeout", value: "90d", wants: []string{"90d", "days are not supported"}},
		{name: "max concurrent jobs zero", field: "max-concurrent-jobs", value: "0", wants: []string{"0", "at least 1"}},
		{name: "max concurrent jobs negative", field: "max-concurrent-jobs", value: "-3", wants: []string{"-3", "at least 1"}},
		{name: "max concurrent jobs numeric string", field: "max-concurrent-jobs", value: `"4"`, wants: []string{`"4"`, "wrong type", "integer"}},
		{name: "max concurrent jobs bool", field: "max-concurrent-jobs", value: "false", wants: []string{"false", "wrong type", "integer"}},
		{name: "self hosted label empty", field: "self-hosted-labels", value: `[""]`, wants: []string{"non-empty"}},
		{name: "self hosted label whitespace", field: "self-hosted-labels", value: `["   "]`, wants: []string{"non-empty"}},
		{name: "self hosted label hosted", field: "self-hosted-labels", value: "[hosted]", wants: []string{"hosted", "hosted pool"}},
		{name: "self hosted label hosted case", field: "self-hosted-labels", value: "[Hosted]", wants: []string{"Hosted", "hosted pool"}},
		{name: "self hosted label hosted padded", field: "self-hosted-labels", value: `[" hosted "]`, wants: []string{"hosted pool"}},
		{name: "self hosted label duplicate", field: "self-hosted-labels", value: "[gpu, gpu]", wants: []string{"gpu", "unique"}},
		{name: "self hosted labels string", field: "self-hosted-labels", value: `"gpu"`, wants: []string{`"gpu"`, "wrong type", "list of strings"}},
		{name: "self hosted labels number element", field: "self-hosted-labels", value: "[1]", wants: []string{"[1]", "wrong type", "list of strings"}},
		{name: "allowed target empty", field: "allowed-targets", value: `[""]`, wants: []string{"non-empty"}},
		{name: "allowed target bad pattern", field: "allowed-targets", value: `["["]`, wants: []string{"path.Match"}},
		{name: "allowed target bad nested pattern", field: "allowed-targets", value: `[main, "integ/["]`, wants: []string{"path.Match"}},
		{name: "allowed targets string", field: "allowed-targets", value: `"main"`, wants: []string{`"main"`, "wrong type", "list of strings"}},
		{name: "allowed targets number element", field: "allowed-targets", value: "[1]", wants: []string{"[1]", "wrong type", "list of strings"}},
		{name: "history retention below minimum", field: "history-retention", value: "719h", wants: []string{"719h", "at least 720h"}},
		{name: "history retention day suffix", field: "history-retention", value: "90d", wants: []string{"90d", "days are not supported"}},
		{name: "history retention zero", field: "history-retention", value: "0s", wants: []string{"0s", "at least 720h"}},
		{name: "history retention negative", field: "history-retention", value: "-1h", wants: []string{"-1h", "at least 720h"}},
		{name: "history retention number", field: "history-retention", value: "720", wants: []string{"720", "wrong type", "Go duration"}},
		{name: "event retention below minimum", field: "event-retention", value: "719h", wants: []string{"719h", "at least 720h"}},
		{name: "event retention day suffix", field: "event-retention", value: "90d", wants: []string{"90d", "days are not supported"}},
		{name: "event retention zero", field: "event-retention", value: "0s", wants: []string{"0s", "at least 720h"}},
		{name: "cleanup interval below minimum", field: "cleanup-interval", value: "59s", wants: []string{"59s", "at least 1m"}},
		{name: "cleanup interval day suffix", field: "cleanup-interval", value: "90d", wants: []string{"90d", "days are not supported"}},
		{name: "cleanup interval zero", field: "cleanup-interval", value: "0s", wants: []string{"0s", "at least 1m"}},
		{name: "cleanup interval negative", field: "cleanup-interval", value: "-1m", wants: []string{"-1m", "at least 1m"}},
	}
	for _, tc := range cases {
		for _, scope := range []string{"global", "project"} {
			t.Run(tc.name+"/"+scope, func(t *testing.T) {
				dir := t.TempDir()
				rules := configTestRules(t, dir)
				var block string
				var wantKey string
				if scope == "global" {
					block = fmt.Sprintf("train:\n  %s: %s\n", tc.field, tc.value)
					wantKey = "train." + tc.field
				} else {
					block = fmt.Sprintf("train:\n  projects:\n    owner/repo:\n      %s: %s\n", tc.field, tc.value)
					wantKey = "train.projects.owner/repo." + tc.field
				}
				configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
					fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), block))
				_, err := host.LoadConfig(configPath)
				configTestAssertError(t, err, configPath, append([]string{wantKey}, tc.wants...)...)
			})
		}
	}
}

// TestTrainConfigValidBoundaries checks inclusive minimum/maximum boundaries.
func TestTrainConfigValidBoundaries(t *testing.T) {
	dir := t.TempDir()
	cfg, err := trainConfigLoad(t, dir, "config", `train:
  allowed-targets: ["*"]
  max-targets: 1
  train-capacity: 1
  poll-interval: 1ns
  failure-timeout: 1ns
  max-concurrent-jobs: 1
  self-hosted-labels: []
  history-retention: 720h
  event-retention: 720h
  cleanup-interval: 1m
  projects:
    owner/repo:
      max-targets: 1000
      train-capacity: 100
      poll-interval: 1h
      failure-timeout: 1h
      max-concurrent-jobs: 1000
      self-hosted-labels: [linux, gpu]
      history-retention: 2160h
      event-retention: 2160h
      cleanup-interval: 1h
`)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	global := trainConfigEffective(t, cfg, external.Project{Name: "none/other", Target: "a/b/c"})
	if global.MaxTargets != 1 || global.TrainCapacity != 1 || global.PollInterval != time.Nanosecond ||
		global.FailureTimeout != time.Nanosecond || *global.MaxConcurrentJobs != 1 ||
		global.HistoryRetention != 720*time.Hour || global.EventRetention != 720*time.Hour ||
		global.CleanupInterval != time.Minute {
		t.Errorf("global boundary effective = %+v", global)
	}
	if len(global.SelfHostedLabels) != 0 {
		t.Errorf("SelfHostedLabels = %v, want empty", global.SelfHostedLabels)
	}
	project := trainConfigEffective(t, cfg, external.Project{Name: "owner/repo", Target: "main"})
	if project.MaxTargets != 1000 || project.TrainCapacity != 100 || *project.MaxConcurrentJobs != 1000 ||
		project.HistoryRetention != 2160*time.Hour || project.EventRetention != 2160*time.Hour ||
		project.CleanupInterval != time.Hour {
		t.Errorf("project boundary effective = %+v", project)
	}
}

// TestTrainConfigErrorOrdering checks multiple train errors are reported in a
// deterministic sorted order, with the existing per-key line format.
func TestTrainConfigErrorOrdering(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	block := `train:
  poll-interval: 90d
  max-targets: 0
  unknown-key: 1
  projects:
    owner/repo:
      poll-interval: 90d
      max-targets: 0
      bogus: 2
`
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), block))
	var first string
	for i := 0; i < 5; i++ {
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath, "train.max-targets", "train.poll-interval",
			"train.unknown-key", "train.projects.owner/repo.max-targets",
			"train.projects.owner/repo.poll-interval", "train.projects.owner/repo.bogus")
		if i == 0 {
			first = err.Error()
			continue
		}
		if err.Error() != first {
			t.Fatalf("error order changed between runs:\nfirst:\n%s\nlater:\n%s", first, err.Error())
		}
	}
	lines := strings.Split(first, "\n")
	if len(lines) != 7 {
		t.Fatalf("error has %d lines, want 7:\n%s", len(lines), first)
	}
	wantPrefixes := []string{
		"train.max-targets:",
		"train.poll-interval:",
		"train.projects.owner/repo.bogus:",
		"train.projects.owner/repo.max-targets:",
		"train.projects.owner/repo.poll-interval:",
		"train.unknown-key:",
	}
	for i, prefix := range wantPrefixes {
		if !strings.HasPrefix(lines[i+1], prefix) {
			t.Errorf("line %d = %q, want prefix %q\nfull error:\n%s", i+1, lines[i+1], prefix, first)
		}
	}
}
