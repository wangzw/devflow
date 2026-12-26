package train

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

func validConfigForTest() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func intPtrForTest(v int) *int { return &v }

// TestConfigDefaults checks the module name and every documented default value.
func TestConfigDefaults(t *testing.T) {
	if ModuleName != "train" {
		t.Errorf("ModuleName = %q, want %q", ModuleName, "train")
	}
	got := DefaultConfig()
	want := Config{
		MaxTargets:          64,
		TrainCapacity:       8,
		PollInterval:        20 * time.Second,
		FailureTimeout:      30 * time.Minute,
		SubmitWindowTimeout: 5 * time.Minute,
		HistoryRetention:    90 * 24 * time.Hour,
		EventRetention:      90 * 24 * time.Hour,
		CleanupInterval:     time.Hour,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DefaultConfig() = %+v, want %+v", got, want)
	}
	if got.DefaultTarget != "" {
		t.Errorf("DefaultConfig().DefaultTarget = %q, want empty", got.DefaultTarget)
	}
	if got.AllowedTargets != nil {
		t.Errorf("DefaultConfig().AllowedTargets = %v, want nil", got.AllowedTargets)
	}
	if got.MaxConcurrentJobs != nil {
		t.Errorf("DefaultConfig().MaxConcurrentJobs = %v, want nil", *got.MaxConcurrentJobs)
	}
	if got.SelfHostedLabels != nil {
		t.Errorf("DefaultConfig().SelfHostedLabels = %v, want nil", got.SelfHostedLabels)
	}
}

// TestConfigDurationSyntax checks that durations follow Go syntax, default to 2160h, and reject day suffixes.
func TestConfigDurationSyntax(t *testing.T) {
	defaults := DefaultConfig()
	if defaults.HistoryRetention != 2160*time.Hour || defaults.EventRetention != 2160*time.Hour {
		t.Errorf("default retentions = %v/%v, want 2160h", defaults.HistoryRetention, defaults.EventRetention)
	}
	parsed, err := time.ParseDuration("2160h")
	if err != nil {
		t.Fatalf("time.ParseDuration(%q) error = %v", "2160h", err)
	}
	if parsed != defaults.HistoryRetention {
		t.Errorf("parsed 2160h = %v, want default %v", parsed, defaults.HistoryRetention)
	}
	if _, err = time.ParseDuration("90d"); err == nil {
		t.Error(`time.ParseDuration("90d") error = nil, want rejected day suffix`)
	}
	if _, err = time.ParseDuration("30d"); err == nil {
		t.Error(`time.ParseDuration("30d") error = nil, want rejected day suffix`)
	}

	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.HistoryRetention = 29 * 24 * time.Hour
	err = cfg.ValidateValues()
	var configErr *apperr.Error
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Fatalf("ValidateValues() error = %v, want *apperr.Error with code %q", err, apperr.ConfigError)
	}
	key, value, reason, ok := configErr.ConfigParts()
	if !ok {
		t.Fatalf("ConfigParts() ok = false for %v", configErr)
	}
	if key != "train.history-retention" {
		t.Errorf("ConfigError.Key = %q, want %q", key, "train.history-retention")
	}
	if value != "696h0m0s" {
		t.Errorf("ConfigError.Value = %q, want %q", value, "696h0m0s")
	}
	if !strings.Contains(reason, "720h") {
		t.Errorf("ConfigError.Detail = %q, want minimum 720h", reason)
	}
}

// TestConfigValidationRejectsInvalidValues checks each invalid value yields a keyed ConfigError.
func TestConfigValidationRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*Config)
		wantKey   string
		wantValue string
	}{
		{
			name:      "allowed target empty pattern",
			mutate:    func(c *Config) { c.AllowedTargets = []string{""} },
			wantKey:   "train.allowed-targets",
			wantValue: "",
		},
		{
			name:      "allowed target malformed pattern",
			mutate:    func(c *Config) { c.AllowedTargets = []string{"["} },
			wantKey:   "train.allowed-targets",
			wantValue: "[",
		},
		{
			name:      "allowed target malformed nested pattern",
			mutate:    func(c *Config) { c.AllowedTargets = []string{"main", "integ/["} },
			wantKey:   "train.allowed-targets",
			wantValue: "integ/[",
		},
		{
			name:      "max targets zero",
			mutate:    func(c *Config) { c.MaxTargets = 0 },
			wantKey:   "train.max-targets",
			wantValue: "0",
		},
		{
			name:      "max targets over limit",
			mutate:    func(c *Config) { c.MaxTargets = 1001 },
			wantKey:   "train.max-targets",
			wantValue: "1001",
		},
		{
			name:      "max targets negative",
			mutate:    func(c *Config) { c.MaxTargets = -1 },
			wantKey:   "train.max-targets",
			wantValue: "-1",
		},
		{
			name:      "train capacity zero",
			mutate:    func(c *Config) { c.TrainCapacity = 0 },
			wantKey:   "train.train-capacity",
			wantValue: "0",
		},
		{
			name:      "train capacity negative",
			mutate:    func(c *Config) { c.TrainCapacity = -2 },
			wantKey:   "train.train-capacity",
			wantValue: "-2",
		},
		{
			name:      "poll interval zero",
			mutate:    func(c *Config) { c.PollInterval = 0 },
			wantKey:   "train.poll-interval",
			wantValue: "0s",
		},
		{
			name:      "poll interval negative",
			mutate:    func(c *Config) { c.PollInterval = -5 * time.Second },
			wantKey:   "train.poll-interval",
			wantValue: "-5s",
		},
		{
			name:      "failure timeout zero",
			mutate:    func(c *Config) { c.FailureTimeout = 0 },
			wantKey:   "train.failure-timeout",
			wantValue: "0s",
		},
		{
			name:      "failure timeout negative",
			mutate:    func(c *Config) { c.FailureTimeout = -time.Minute },
			wantKey:   "train.failure-timeout",
			wantValue: "-1m0s",
		},
		{
			name:      "submit window timeout zero",
			mutate:    func(c *Config) { c.SubmitWindowTimeout = 0 },
			wantKey:   "train.submit-window-timeout",
			wantValue: "0s",
		},
		{
			name:      "submit window timeout negative",
			mutate:    func(c *Config) { c.SubmitWindowTimeout = -time.Minute },
			wantKey:   "train.submit-window-timeout",
			wantValue: "-1m0s",
		},
		{
			name:      "max concurrent jobs zero",
			mutate:    func(c *Config) { c.MaxConcurrentJobs = intPtrForTest(0) },
			wantKey:   "train.max-concurrent-jobs",
			wantValue: "0",
		},
		{
			name:      "max concurrent jobs negative",
			mutate:    func(c *Config) { c.MaxConcurrentJobs = intPtrForTest(-3) },
			wantKey:   "train.max-concurrent-jobs",
			wantValue: "-3",
		},
		{
			name:      "self hosted empty label",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{""} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "",
		},
		{
			name:      "self hosted whitespace label",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{"   "} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "   ",
		},
		{
			name:      "self hosted reserved hosted",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{"hosted"} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "hosted",
		},
		{
			name:      "self hosted reserved hosted capitalized",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{"Hosted"} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "Hosted",
		},
		{
			name:      "self hosted reserved hosted uppercase",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{"HOSTED"} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "HOSTED",
		},
		{
			name:      "self hosted reserved hosted padded",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{" hosted "} },
			wantKey:   "train.self-hosted-labels",
			wantValue: " hosted ",
		},
		{
			name:      "self hosted duplicate label",
			mutate:    func(c *Config) { c.SelfHostedLabels = []string{"gpu", "gpu"} },
			wantKey:   "train.self-hosted-labels",
			wantValue: "gpu",
		},
		{
			name:      "history retention below minimum",
			mutate:    func(c *Config) { c.HistoryRetention = 29 * 24 * time.Hour },
			wantKey:   "train.history-retention",
			wantValue: "696h0m0s",
		},
		{
			name:      "history retention one hour below minimum",
			mutate:    func(c *Config) { c.HistoryRetention = 719 * time.Hour },
			wantKey:   "train.history-retention",
			wantValue: "719h0m0s",
		},
		{
			name:      "history retention zero",
			mutate:    func(c *Config) { c.HistoryRetention = 0 },
			wantKey:   "train.history-retention",
			wantValue: "0s",
		},
		{
			name:      "event retention below minimum",
			mutate:    func(c *Config) { c.EventRetention = 29 * 24 * time.Hour },
			wantKey:   "train.event-retention",
			wantValue: "696h0m0s",
		},
		{
			name:      "event retention negative",
			mutate:    func(c *Config) { c.EventRetention = -time.Hour },
			wantKey:   "train.event-retention",
			wantValue: "-1h0m0s",
		},
		{
			name:      "cleanup interval below minimum",
			mutate:    func(c *Config) { c.CleanupInterval = 59 * time.Second },
			wantKey:   "train.cleanup-interval",
			wantValue: "59s",
		},
		{
			name:      "cleanup interval zero",
			mutate:    func(c *Config) { c.CleanupInterval = 0 },
			wantKey:   "train.cleanup-interval",
			wantValue: "0s",
		},
		{
			name:      "cleanup interval negative",
			mutate:    func(c *Config) { c.CleanupInterval = -time.Minute },
			wantKey:   "train.cleanup-interval",
			wantValue: "-1m0s",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			for _, check := range []struct {
				name string
				err  error
			}{
				{name: "Validate", err: cfg.Validate()},
				{name: "ValidateValues", err: cfg.ValidateValues()},
			} {
				if check.err == nil {
					t.Errorf("%s() error = nil, want *apperr.Error with code %q", check.name, apperr.ConfigError)
					continue
				}
				var configErr *apperr.Error
				if !errors.As(check.err, &configErr) || configErr.Code != apperr.ConfigError {
					t.Errorf("%s() error = %T %v, want *apperr.Error with code %q", check.name, check.err, check.err, apperr.ConfigError)
					continue
				}
				key, value, reason, ok := configErr.ConfigParts()
				if !ok {
					t.Errorf("%s() ConfigParts() ok = false", check.name)
					continue
				}
				if key != tc.wantKey {
					t.Errorf("%s() ConfigError.Key = %q, want %q", check.name, key, tc.wantKey)
				}
				if value != tc.wantValue {
					t.Errorf("%s() ConfigError.Value = %q, want %q", check.name, value, tc.wantValue)
				}
				if strings.TrimSpace(reason) == "" {
					t.Errorf("%s() ConfigError.Detail is empty, want a reason", check.name)
				}
			}
		})
	}
}

// TestConfigValidationAcceptsBoundaries checks inclusive limits and optional values.
func TestConfigValidationAcceptsBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "defaults with default target"},
		{
			name: "minimum max targets and capacity",
			mutate: func(c *Config) {
				c.MaxTargets = 1
				c.TrainCapacity = 1
			},
		},
		{
			name:   "maximum max targets",
			mutate: func(c *Config) { c.MaxTargets = 1000 },
		},
		{
			name: "minimum intervals",
			mutate: func(c *Config) {
				c.PollInterval = time.Millisecond
				c.FailureTimeout = time.Second
			},
		},
		{
			name: "maximum concurrent jobs at minimum",
			mutate: func(c *Config) {
				c.MaxConcurrentJobs = intPtrForTest(1)
			},
		},
		{
			name: "unlimited concurrent jobs",
			mutate: func(c *Config) {
				c.MaxConcurrentJobs = nil
			},
		},
		{
			name: "empty self hosted labels",
			mutate: func(c *Config) {
				c.SelfHostedLabels = []string{}
			},
		},
		{
			name: "self hosted labels",
			mutate: func(c *Config) {
				c.SelfHostedLabels = []string{"self-hosted-linux", "gpu"}
			},
		},
		{
			name: "minimum retentions and cleanup",
			mutate: func(c *Config) {
				c.HistoryRetention = 720 * time.Hour
				c.EventRetention = 30 * 24 * time.Hour
				c.CleanupInterval = time.Minute
			},
		},
		{
			name: "default target matches pattern",
			mutate: func(c *Config) {
				c.DefaultTarget = "integ/release-1"
				c.AllowedTargets = []string{"integ/*"}
			},
		},
		{
			name: "star matches slash target",
			mutate: func(c *Config) {
				c.DefaultTarget = "a/b/c"
				c.AllowedTargets = []string{"*"}
			},
		},
		{
			name: "allowed targets empty defaults to target",
			mutate: func(c *Config) {
				c.DefaultTarget = "release/1"
				c.AllowedTargets = nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate() error = %v, want nil", err)
			}
			if err := cfg.ValidateValues(); err != nil {
				t.Errorf("ValidateValues() error = %v, want nil", err)
			}
		})
	}
}

// TestConfigValidateRequiresDefaultTargetAndMatch checks Validate requires and matches the default target.
func TestConfigValidateRequiresDefaultTargetAndMatch(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantKey    string
		wantValue  string
		wantDetail string
	}{
		{
			name:       "empty default target",
			mutate:     func(c *Config) { c.DefaultTarget = ""; c.AllowedTargets = nil },
			wantKey:    "train.default-target",
			wantValue:  "",
			wantDetail: "non-empty",
		},
		{
			name:       "whitespace default target",
			mutate:     func(c *Config) { c.DefaultTarget = "   "; c.AllowedTargets = nil },
			wantKey:    "train.default-target",
			wantValue:  "   ",
			wantDetail: "non-empty",
		},
		{
			name:       "default target does not match",
			mutate:     func(c *Config) { c.DefaultTarget = "main"; c.AllowedTargets = []string{"integ/*"} },
			wantKey:    "train.default-target",
			wantValue:  "main",
			wantDetail: "allowed-targets",
		},
		{
			name:       "default target nested slash does not match",
			mutate:     func(c *Config) { c.DefaultTarget = "integ/a/b"; c.AllowedTargets = []string{"integ/*"} },
			wantKey:    "train.default-target",
			wantValue:  "integ/a/b",
			wantDetail: "allowed-targets",
		},
		{
			name:       "malformed allowed pattern reported first",
			mutate:     func(c *Config) { c.DefaultTarget = "main"; c.AllowedTargets = []string{"["} },
			wantKey:    "train.allowed-targets",
			wantValue:  "[",
			wantDetail: "path.Match",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(&cfg)
			err := cfg.Validate()
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
				t.Fatalf("Validate() error = %T %v, want *apperr.Error with code %q", err, err, apperr.ConfigError)
			}
			key, value, reason, ok := configErr.ConfigParts()
			if !ok {
				t.Fatalf("ConfigParts() ok = false for %v", configErr)
			}
			if key != tc.wantKey {
				t.Errorf("ConfigError.Key = %q, want %q", key, tc.wantKey)
			}
			if value != tc.wantValue {
				t.Errorf("ConfigError.Value = %q, want %q", value, tc.wantValue)
			}
			if !strings.Contains(reason, tc.wantDetail) {
				t.Errorf("ConfigError.Detail = %q, want containing %q", reason, tc.wantDetail)
			}
		})
	}

	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() with default target and no allowed targets error = %v, want nil", err)
	}
	if cfg.AllowedTargets != nil {
		t.Errorf("Validate() mutated AllowedTargets to %v, want nil", cfg.AllowedTargets)
	}
}

// TestConfigValidateValuesDoesNotRequireDefaultTarget checks field-only validation.
func TestConfigValidateValuesDoesNotRequireDefaultTarget(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.ValidateValues(); err != nil {
		t.Errorf("ValidateValues() with empty default target error = %v, want nil", err)
	}
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() with empty default target error = nil, want error")
	}

	cfg.AllowedTargets = []string{"main"}
	if err := cfg.ValidateValues(); err != nil {
		t.Errorf("ValidateValues() with patterns and empty default target error = %v, want nil", err)
	}

	cfg.DefaultTarget = "other"
	if err := cfg.ValidateValues(); err != nil {
		t.Errorf("ValidateValues() with unmatched default target error = %v, want nil", err)
	}

	cfg.DefaultTarget = ""
	cfg.MaxTargets = 0
	err := cfg.ValidateValues()
	var configErr *apperr.Error
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Errorf("ValidateValues() with invalid max-targets error = %v, want ConfigError", err)
	} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != "train.max-targets" {
		t.Errorf("ValidateValues() with invalid max-targets key = %q, want train.max-targets", key)
	}
	err = cfg.Validate()
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Errorf("Validate() with invalid max-targets and empty default target error = %v, want ConfigError", err)
	} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != "train.default-target" {
		t.Errorf("Validate() with invalid max-targets and empty default target key = %q, want train.default-target", key)
	}

	cfg = DefaultConfig()
	cfg.AllowedTargets = []string{"["}
	err = cfg.ValidateValues()
	if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
		t.Errorf("ValidateValues() with malformed pattern error = %v, want ConfigError", err)
	} else if key, _, _, ok := configErr.ConfigParts(); !ok || key != "train.allowed-targets" {
		t.Errorf("ValidateValues() with malformed pattern key = %q, want train.allowed-targets", key)
	}
}

// TestConfigAllowsTarget checks exact, pattern, wildcard and malformed target matching.
func TestConfigAllowsTarget(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		target   string
		want     bool
	}{
		{name: "exact match", patterns: []string{"main"}, target: "main", want: true},
		{name: "exact mismatch", patterns: []string{"main"}, target: "Main", want: false},
		{name: "exact different", patterns: []string{"main"}, target: "release", want: false},
		{name: "pattern match", patterns: []string{"integ/*"}, target: "integ/release-1", want: true},
		{name: "pattern does not match nested slash", patterns: []string{"integ/*"}, target: "integ/a/b", want: false},
		{name: "pattern does not match other prefix", patterns: []string{"integ/*"}, target: "feature/x", want: false},
		{name: "prefix without slash", patterns: []string{"integ*"}, target: "integration", want: true},
		{name: "prefix does not cross slash", patterns: []string{"integ*"}, target: "integ/release-1", want: false},
		{name: "multiple patterns exact", patterns: []string{"feature/*", "main"}, target: "main", want: true},
		{name: "multiple patterns wildcard", patterns: []string{"feature/*", "main"}, target: "feature/a", want: true},
		{name: "multiple patterns nested mismatch", patterns: []string{"feature/*", "main"}, target: "feature/a/b", want: false},
		{name: "star matches simple", patterns: []string{"*"}, target: "main", want: true},
		{name: "star matches slash", patterns: []string{"*"}, target: "integ/release-1", want: true},
		{name: "star matches nested slash", patterns: []string{"*"}, target: "a/b/c", want: true},
		{name: "star matches empty", patterns: []string{"*"}, target: "", want: true},
		{name: "nil patterns", patterns: nil, target: "main", want: false},
		{name: "empty patterns", patterns: []string{}, target: "main", want: false},
		{name: "malformed pattern only", patterns: []string{"["}, target: "main", want: false},
		{name: "malformed pattern followed by match", patterns: []string{"[", "main"}, target: "main", want: true},
		{name: "empty pattern matches empty target", patterns: []string{""}, target: "", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{AllowedTargets: tc.patterns}
			if got := cfg.AllowsTarget(tc.target); got != tc.want {
				t.Errorf("AllowsTarget(%q) with patterns %v = %v, want %v", tc.target, tc.patterns, got, tc.want)
			}
		})
	}
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	if cfg.AllowsTarget("main") {
		t.Error("AllowsTarget() before Normalize matched unnormalized default target, want false")
	}
	if !cfg.Normalize().AllowsTarget("main") {
		t.Error("Normalize().AllowsTarget(main) = false, want true")
	}
}

// TestConfigNormalize checks allowed-target defaults and isolation of slices and pointers.
func TestConfigNormalize(t *testing.T) {
	defaults := DefaultConfig()
	normalizedDefaults := defaults.Normalize()
	if !reflect.DeepEqual(normalizedDefaults, defaults) {
		t.Errorf("DefaultConfig().Normalize() = %+v, want %+v", normalizedDefaults, defaults)
	}
	if normalizedDefaults.AllowedTargets != nil || normalizedDefaults.SelfHostedLabels != nil || normalizedDefaults.MaxConcurrentJobs != nil {
		t.Errorf("DefaultConfig().Normalize() = %+v, want nil slices and pointer", normalizedDefaults)
	}

	cfg := Config{DefaultTarget: "main"}
	normalized := cfg.Normalize()
	if !reflect.DeepEqual(normalized.AllowedTargets, []string{"main"}) {
		t.Errorf("Normalize() AllowedTargets = %v, want [main]", normalized.AllowedTargets)
	}
	if cfg.AllowedTargets != nil {
		t.Errorf("Normalize() mutated receiver AllowedTargets = %v, want nil", cfg.AllowedTargets)
	}

	cfg = Config{DefaultTarget: "main", AllowedTargets: []string{}}
	normalized = cfg.Normalize()
	if !reflect.DeepEqual(normalized.AllowedTargets, []string{"main"}) {
		t.Errorf("Normalize() with empty AllowedTargets = %v, want [main]", normalized.AllowedTargets)
	}

	normalized = (Config{}).Normalize()
	if len(normalized.AllowedTargets) != 0 {
		t.Errorf("Normalize() empty config AllowedTargets = %v, want empty", normalized.AllowedTargets)
	}

	cfg = Config{DefaultTarget: "main", AllowedTargets: []string{"integ/*"}}
	normalized = cfg.Normalize()
	if !reflect.DeepEqual(normalized.AllowedTargets, []string{"integ/*"}) {
		t.Errorf("Normalize() existing AllowedTargets = %v, want [integ/*]", normalized.AllowedTargets)
	}

	allowed := []string{"main", "integ/*"}
	labels := []string{"self-hosted-linux", "gpu"}
	jobs := 4
	original := validConfigForTest()
	original.AllowedTargets = allowed
	original.SelfHostedLabels = labels
	original.MaxConcurrentJobs = &jobs
	cloned := original.Normalize()

	allowed[0] = "changed-allowed"
	labels[0] = "changed-label"
	jobs = 9

	if !reflect.DeepEqual(cloned.AllowedTargets, []string{"main", "integ/*"}) {
		t.Errorf("normalized AllowedTargets changed with input = %v", cloned.AllowedTargets)
	}
	if !reflect.DeepEqual(cloned.SelfHostedLabels, []string{"self-hosted-linux", "gpu"}) {
		t.Errorf("normalized SelfHostedLabels changed with input = %v", cloned.SelfHostedLabels)
	}
	if cloned.MaxConcurrentJobs == nil || *cloned.MaxConcurrentJobs != 4 {
		t.Errorf("normalized MaxConcurrentJobs changed with input = %v", cloned.MaxConcurrentJobs)
	}

	cloned.AllowedTargets[0] = "mutated-allowed"
	cloned.SelfHostedLabels[0] = "mutated-label"
	*cloned.MaxConcurrentJobs = 10

	if original.AllowedTargets[0] != "changed-allowed" {
		t.Errorf("normalize share AllowedTargets backing array: original = %v", original.AllowedTargets)
	}
	if original.SelfHostedLabels[0] != "changed-label" {
		t.Errorf("normalize share SelfHostedLabels backing array: original = %v", original.SelfHostedLabels)
	}
	if jobs != 9 {
		t.Errorf("normalize share MaxConcurrentJobs pointer: original value = %d, want 9", jobs)
	}
	if original.MaxConcurrentJobs == cloned.MaxConcurrentJobs {
		t.Error("normalize reused MaxConcurrentJobs pointer, want clone")
	}
}

// TestConfigDurationErrorValues checks ConfigError.Value uses Go time.Duration.String formatting without day suffixes.
func TestConfigDurationErrorValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{name: "poll interval", mutate: func(c *Config) { c.PollInterval = -90 * time.Minute }, want: "-1h30m0s"},
		{name: "failure timeout", mutate: func(c *Config) { c.FailureTimeout = -30 * time.Minute }, want: "-30m0s"},
		{name: "history retention", mutate: func(c *Config) { c.HistoryRetention = 29*24*time.Hour + 30*time.Minute }, want: "696h30m0s"},
		{name: "event retention", mutate: func(c *Config) { c.EventRetention = -1500 * time.Millisecond }, want: "-1.5s"},
		{name: "cleanup interval", mutate: func(c *Config) { c.CleanupInterval = 30 * time.Second }, want: "30s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			err := cfg.ValidateValues()
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr.Code != apperr.ConfigError {
				t.Fatalf("ValidateValues() error = %v, want *apperr.Error with code %q", err, apperr.ConfigError)
			}
			_, value, _, ok := configErr.ConfigParts()
			if !ok {
				t.Fatalf("ConfigParts() ok = false for %v", configErr)
			}
			if value != tc.want {
				t.Errorf("ConfigError.Value = %q, want %q", value, tc.want)
			}
			if strings.HasSuffix(value, "d") {
				t.Errorf("ConfigError.Value = %q, want Go duration syntax without day suffix", value)
			}
		})
	}
}

// TestL0TargetPatternMatching locks the missing path.Match boundary cases for
// target globs: empty segments, literal suffixes, escapes, classes and
// malformed patterns that do not stop later patterns from matching.
func TestL0TargetPatternMatching(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		target   string
		want     bool
	}{
		{name: "bare star dotted", patterns: []string{"*"}, target: "release.v1", want: true},
		{name: "exact prefix only", patterns: []string{"main"}, target: "main2", want: false},
		{name: "exact with suffix path", patterns: []string{"main"}, target: "main/x", want: false},
		{name: "path star empty segment boundary", patterns: []string{"integ/*"}, target: "integ/", want: true},
		{name: "path star requires slash", patterns: []string{"integ/*"}, target: "integ", want: false},
		{name: "path star prefix boundary", patterns: []string{"integ/*"}, target: "integration/x", want: false},
		{name: "suffix star empty boundary", patterns: []string{"integ*"}, target: "integ", want: true},
		{name: "question mark one char", patterns: []string{"release-?"}, target: "release-1", want: true},
		{name: "question mark rejects two chars", patterns: []string{"release-?"}, target: "release-12", want: false},
		{name: "question mark rejects empty", patterns: []string{"release-?"}, target: "release-", want: false},
		{name: "question mark rejects slash", patterns: []string{"release-?"}, target: "release-/", want: false},
		{name: "character class hit one", patterns: []string{"v[12]"}, target: "v1", want: true},
		{name: "character class hit two", patterns: []string{"v[12]"}, target: "v2", want: true},
		{name: "character class miss", patterns: []string{"v[12]"}, target: "v3", want: false},
		{name: "star with literal suffix", patterns: []string{"*.md"}, target: "a.md", want: true},
		{name: "star with suffix no slash", patterns: []string{"*.md"}, target: "docs/a.md", want: false},
		{name: "escaped star literal", patterns: []string{`a\*b`}, target: "a*b", want: true},
		{name: "escaped star rejects other", patterns: []string{`a\*b`}, target: "aXb", want: false},
		{name: "invalid pattern target itself", patterns: []string{"["}, target: "[", want: false},
		{name: "invalid pattern does not block later star", patterns: []string{"[", "*"}, target: "any/x", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := targetAllowed(tc.patterns, tc.target); got != tc.want {
				t.Fatalf("targetAllowed(%v, %q) = %v, want %v", tc.patterns, tc.target, got, tc.want)
			}
			cfg := Config{AllowedTargets: tc.patterns}
			if got := cfg.AllowsTarget(tc.target); got != tc.want {
				t.Fatalf("AllowsTarget(%q) with patterns %v = %v, want %v", tc.target, tc.patterns, got, tc.want)
			}
		})
	}
}

// TestL0RetentionParsingBoundaries checks retention boundaries under Go
// duration syntax: exact minimum, one second and one nanosecond below, and the
// largest day count representable without overflow.
func TestL0RetentionParsingBoundaries(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantValue  string
		wantDetail string
	}{
		{name: "exact minimum days", mutate: func(c *Config) { c.HistoryRetention = 30 * 24 * time.Hour }},
		{name: "large days boundary", mutate: func(c *Config) { c.HistoryRetention = 106751 * 24 * time.Hour }},
		{name: "event exact minimum days", mutate: func(c *Config) { c.EventRetention = 30 * 24 * time.Hour }},
		{name: "event large days boundary", mutate: func(c *Config) { c.EventRetention = 106751 * 24 * time.Hour }},
		{
			name:       "below minimum compound",
			mutate:     func(c *Config) { c.HistoryRetention = 30*24*time.Hour - time.Second },
			wantValue:  "719h59m59s",
			wantDetail: "must be at least 720h",
		},
		{
			name:       "one nanosecond below minimum",
			mutate:     func(c *Config) { c.HistoryRetention = 30*24*time.Hour - time.Nanosecond },
			wantValue:  "719h59m59.999999999s",
			wantDetail: "must be at least 720h",
		},
		{
			name:       "event one nanosecond below minimum",
			mutate:     func(c *Config) { c.EventRetention = 30*24*time.Hour - time.Nanosecond },
			wantValue:  "719h59m59.999999999s",
			wantDetail: "must be at least 720h",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			err := cfg.ValidateValues()
			if tc.wantDetail == "" {
				if err != nil {
					t.Fatalf("ValidateValues() error = %v, want nil", err)
				}
				return
			}
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr == nil || configErr.Code != apperr.ConfigError {
				t.Fatalf("ValidateValues() error = %T %v, want *apperr.Error with code %q", err, err, apperr.ConfigError)
			}
			key, value, reason, ok := configErr.ConfigParts()
			if !ok {
				t.Fatalf("ConfigParts() ok = false for %v", configErr)
			}
			if key != "train.history-retention" && key != "train.event-retention" {
				t.Errorf("ConfigError.Key = %q, want retention key", key)
			}
			if value != tc.wantValue {
				t.Errorf("ConfigError.Value = %q, want %q", value, tc.wantValue)
			}
			if reason != tc.wantDetail {
				t.Errorf("ConfigError.Detail = %q, want %q", reason, tc.wantDetail)
			}
		})
	}
}

// TestL0DurationParsingBoundaries checks one-nanosecond positive durations and
// the cleanup interval boundary one nanosecond below one minute.
func TestL0DurationParsingBoundaries(t *testing.T) {
	acceptCases := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "poll interval one nanosecond", mutate: func(c *Config) { c.PollInterval = time.Nanosecond }},
		{name: "failure timeout one nanosecond", mutate: func(c *Config) { c.FailureTimeout = time.Nanosecond }},
		{name: "cleanup exact minimum", mutate: func(c *Config) { c.CleanupInterval = time.Minute }},
	}
	for _, tc := range acceptCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			if err := cfg.ValidateValues(); err != nil {
				t.Fatalf("ValidateValues() error = %v, want nil", err)
			}
		})
	}

	rejectCases := []struct {
		name       string
		mutate     func(*Config)
		wantKey    string
		wantValue  string
		wantDetail string
	}{
		{
			name:       "cleanup one nanosecond below minimum",
			mutate:     func(c *Config) { c.CleanupInterval = time.Minute - time.Nanosecond },
			wantKey:    "train.cleanup-interval",
			wantValue:  "59.999999999s",
			wantDetail: "must be at least 1m",
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			err := cfg.ValidateValues()
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr == nil || configErr.Code != apperr.ConfigError {
				t.Fatalf("ValidateValues() error = %v, want *apperr.Error with code %q", err, apperr.ConfigError)
			}
			key, value, reason, ok := configErr.ConfigParts()
			if !ok {
				t.Fatalf("ConfigParts() ok = false for %v", configErr)
			}
			if key != tc.wantKey || value != tc.wantValue || reason != tc.wantDetail {
				t.Fatalf("ConfigError = {Key:%q Value:%q Detail:%q}, want {%q %q %q}",
					key, value, reason, tc.wantKey, tc.wantValue, tc.wantDetail)
			}
		})
	}
}

// TestL0ResourceConfigValidation checks the remaining resource boundary cases
// not covered by the existing config validation tables.
func TestL0ResourceConfigValidation(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantKey    string
		wantValue  string
		wantDetail string
	}{
		{name: "poll interval minimum positive", mutate: func(c *Config) { c.PollInterval = time.Nanosecond }},
		{name: "failure timeout minimum positive", mutate: func(c *Config) { c.FailureTimeout = time.Nanosecond }},
		{
			name:       "history retention just below minimum",
			mutate:     func(c *Config) { c.HistoryRetention = 30*24*time.Hour - time.Nanosecond },
			wantKey:    "train.history-retention",
			wantValue:  "719h59m59.999999999s",
			wantDetail: "must be at least 720h",
		},
		{
			name:       "event retention just below minimum",
			mutate:     func(c *Config) { c.EventRetention = 30*24*time.Hour - time.Nanosecond },
			wantKey:    "train.event-retention",
			wantValue:  "719h59m59.999999999s",
			wantDetail: "must be at least 720h",
		},
		{
			name:       "cleanup interval just below minimum",
			mutate:     func(c *Config) { c.CleanupInterval = time.Minute - time.Nanosecond },
			wantKey:    "train.cleanup-interval",
			wantValue:  "59.999999999s",
			wantDetail: "must be at least 1m",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfigForTest()
			tc.mutate(&cfg)
			err := cfg.ValidateValues()
			if tc.wantKey == "" {
				if err != nil {
					t.Fatalf("ValidateValues() error = %v, want nil", err)
				}
				return
			}
			var configErr *apperr.Error
			if !errors.As(err, &configErr) || configErr == nil || configErr.Code != apperr.ConfigError {
				t.Fatalf("ValidateValues() error = %T %v, want *apperr.Error with code %q", err, err, apperr.ConfigError)
			}
			key, value, reason, ok := configErr.ConfigParts()
			if !ok {
				t.Fatalf("ConfigParts() ok = false for %v", configErr)
			}
			if key != tc.wantKey || value != tc.wantValue || reason != tc.wantDetail {
				t.Fatalf("ConfigError = {Key:%q Value:%q Detail:%q}, want {%q %q %q}",
					key, value, reason, tc.wantKey, tc.wantValue, tc.wantDetail)
			}
		})
	}
}
