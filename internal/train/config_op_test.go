package train

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

func configOpTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	return cfg
}

func configOpTestService(t *testing.T, cfg Config) (*Service, *engineTestGitHub) {
	t.Helper()
	db := newStoreTestDB(t)
	gh := newEngineTestGitHub(map[string]string{"main": "head-main"})
	svc := eventsTestNewService(t, db, actorTestProject(7, "acme/app"), cfg, gh, reportTestClock())
	return svc, gh
}

func configOpTestSeedTarget(t *testing.T, svc *Service, target string, invalidAt *time.Time) {
	t.Helper()
	row := targetRow{
		Repo:           svc.repoKey(),
		Target:         target,
		TargetHead:     "seed-head",
		NextBase:       "seed-head",
		LastLandedHead: "seed-head",
		InvalidAt:      invalidAt,
		Updated:        reportTestNow,
	}
	if err := svc.store.createTarget(svc.db, row); err != nil {
		t.Fatalf("seeding target %q: %v", target, err)
	}
}

func configOpTestJSON(t *testing.T, value any) (string, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding config response: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding config response %s: %v", raw, err)
	}
	return string(raw), decoded
}

// TestConfigResponseEffectiveConfig checks the effective config fields,
// duration formatting, nullable hosted limit, and empty labels array.
func TestConfigResponseEffectiveConfig(t *testing.T) {
	t.Run("parsed defaults", func(t *testing.T) {
		svc, _ := configOpTestService(t, configOpTestConfig())
		resp, err := svc.Config(context.Background())
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if resp.DefaultTarget != "main" || resp.MaxTargets != 64 || resp.TrainCapacity != 8 {
			t.Errorf("config fields = %+v", resp)
		}
		if !reflect.DeepEqual(resp.AllowedTargets, []string{"main"}) {
			t.Errorf("allowed_targets = %#v, want [main]", resp.AllowedTargets)
		}
		if resp.PollInterval != "20s" || resp.FailureTimeout != "30m0s" || resp.SubmitWindowTimeout != "5m0s" {
			t.Errorf("poll/failure/submit window = %q/%q/%q, want 20s/30m0s/5m0s", resp.PollInterval, resp.FailureTimeout, resp.SubmitWindowTimeout)
		}
		if resp.HistoryRetention != "2160h0m0s" || resp.EventRetention != "2160h0m0s" || resp.CleanupInterval != "1h0m0s" {
			t.Errorf("retention/cleanup = %q/%q/%q, want 2160h0m0s/2160h0m0s/1h0m0s", resp.HistoryRetention, resp.EventRetention, resp.CleanupInterval)
		}
		if resp.MaxConcurrentJobs != nil {
			t.Errorf("max_concurrent_jobs = %v, want nil", *resp.MaxConcurrentJobs)
		}
		if resp.SelfHostedLabels == nil || len(resp.SelfHostedLabels) != 0 {
			t.Errorf("self_hosted_labels = %#v, want empty non-nil slice", resp.SelfHostedLabels)
		}
		wantTargets := []TargetConfig{{Name: "main", Source: "configured"}}
		if !reflect.DeepEqual(resp.Targets, wantTargets) {
			t.Errorf("targets = %+v, want %+v", resp.Targets, wantTargets)
		}

		raw, decoded := configOpTestJSON(t, resp)
		wantKeys := map[string]bool{
			"default_target": true, "allowed_targets": true, "max_targets": true,
			"targets": true, "train_capacity": true, "poll_interval": true,
			"failure_timeout": true, "submit_window_timeout": true, "max_concurrent_jobs": true, "self_hosted_labels": true,
			"history_retention": true, "event_retention": true, "cleanup_interval": true,
		}
		if len(decoded) != len(wantKeys) {
			t.Errorf("config JSON keys = %#v, want %d keys", decoded, len(wantKeys))
		}
		for key := range wantKeys {
			if _, ok := decoded[key]; !ok {
				t.Errorf("config JSON missing %q: %#v", key, decoded)
			}
		}
		if value, ok := decoded["max_concurrent_jobs"]; !ok || value != nil {
			t.Errorf("max_concurrent_jobs JSON = %#v, want null", decoded["max_concurrent_jobs"])
		}
		labels, ok := decoded["self_hosted_labels"].([]any)
		if !ok || labels == nil || len(labels) != 0 {
			t.Errorf("self_hosted_labels JSON = %#v, want []", decoded["self_hosted_labels"])
		}
		if decoded["poll_interval"] != "20s" || decoded["failure_timeout"] != "30m0s" ||
			decoded["submit_window_timeout"] != "5m0s" ||
			decoded["history_retention"] != "2160h0m0s" || decoded["event_retention"] != "2160h0m0s" ||
			decoded["cleanup_interval"] != "1h0m0s" {
			t.Errorf("duration JSON values = %#v", decoded)
		}
		for _, secret := range []string{"SecretOwnerXYZ", "SecretRepoXYZ", "https://secret-base-url.invalid", "github", "token", "owner", "repo", "base_url", "base-url"} {
			if strings.Contains(raw, secret) {
				t.Errorf("config JSON leaks %q: %s", secret, raw)
			}
		}
	})

	t.Run("configured hosted limit and labels", func(t *testing.T) {
		cfg := configOpTestConfig()
		limit := 20
		cfg.MaxConcurrentJobs = &limit
		cfg.SelfHostedLabels = []string{"self-hosted-linux"}
		svc, _ := configOpTestService(t, cfg)
		resp, err := svc.Config(context.Background())
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if resp.MaxConcurrentJobs == nil || *resp.MaxConcurrentJobs != 20 {
			t.Errorf("max_concurrent_jobs = %v, want 20", resp.MaxConcurrentJobs)
		}
		if !reflect.DeepEqual(resp.SelfHostedLabels, []string{"self-hosted-linux"}) {
			t.Errorf("self_hosted_labels = %#v, want [self-hosted-linux]", resp.SelfHostedLabels)
		}
		_, decoded := configOpTestJSON(t, resp)
		if decoded["max_concurrent_jobs"] != float64(20) {
			t.Errorf("max_concurrent_jobs JSON = %#v, want 20", decoded["max_concurrent_jobs"])
		}
		labels, ok := decoded["self_hosted_labels"].([]any)
		if !ok || len(labels) != 1 || labels[0] != "self-hosted-linux" {
			t.Errorf("self_hosted_labels JSON = %#v, want [self-hosted-linux]", decoded["self_hosted_labels"])
		}
	})

	t.Run("poll interval and retention Go durations", func(t *testing.T) {
		cfg := configOpTestConfig()
		cfg.PollInterval = 45 * time.Second
		cfg.HistoryRetention = 720 * time.Hour
		svc, _ := configOpTestService(t, cfg)
		resp, err := svc.Config(context.Background())
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if resp.PollInterval != "45s" || resp.HistoryRetention != "720h0m0s" {
			t.Errorf("poll/retention = %q/%q, want 45s/720h0m0s", resp.PollInterval, resp.HistoryRetention)
		}
		_, decoded := configOpTestJSON(t, resp)
		if decoded["poll_interval"] != "45s" || decoded["history_retention"] != "720h0m0s" {
			t.Errorf("duration JSON = poll %#v history %#v", decoded["poll_interval"], decoded["history_retention"])
		}
	})
}

// TestConfigResponseTargetSourcesAndOrder checks configured and implicit target
// provenance, ordering, deduplication, and SQLite-only reads.
func TestConfigResponseTargetSourcesAndOrder(t *testing.T) {
	cfg := configOpTestConfig()
	cfg.AllowedTargets = []string{"integ/*", "release", "main", "release", "qa/[0-9]", "ghost", "canary?"}
	svc, gh := configOpTestService(t, cfg)

	before, err := svc.Config(context.Background())
	if err != nil {
		t.Fatalf("config before registrations: %v", err)
	}
	wantConfiguredOnly := []TargetConfig{
		{Name: "main", Source: "configured"},
		{Name: "release", Source: "configured"},
		{Name: "ghost", Source: "configured"},
	}
	if !reflect.DeepEqual(before.Targets, wantConfiguredOnly) {
		t.Errorf("configured targets = %+v, want %+v", before.Targets, wantConfiguredOnly)
	}

	invalidAt := reportTestTimePtr(time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC))
	for _, target := range []string{"main", "release", "ghost", "integ/release-1", "integ/a", "integ/m"} {
		configOpTestSeedTarget(t, svc, target, nil)
	}
	configOpTestSeedTarget(t, svc, "integ/old", invalidAt)

	resp, err := svc.Config(context.Background())
	if err != nil {
		t.Fatalf("config with registered targets: %v", err)
	}
	wantTargets := []TargetConfig{
		{Name: "main", Source: "configured"},
		{Name: "release", Source: "configured"},
		{Name: "ghost", Source: "configured"},
		{Name: "integ/a", Source: "implicit"},
		{Name: "integ/m", Source: "implicit"},
		{Name: "integ/old", Source: "implicit"},
		{Name: "integ/release-1", Source: "implicit"},
	}
	if !reflect.DeepEqual(resp.Targets, wantTargets) {
		t.Errorf("targets = %+v, want %+v", resp.Targets, wantTargets)
	}
	if calls := gh.totalCalls(); calls != 0 {
		t.Errorf("config accessed GitHub %d times, want 0", calls)
	}
	_, decoded := configOpTestJSON(t, resp)
	targetsJSON, ok := decoded["targets"].([]any)
	if !ok || len(targetsJSON) != len(wantTargets) {
		t.Fatalf("targets JSON = %#v, want %d entries", decoded["targets"], len(wantTargets))
	}
	for i, entry := range targetsJSON {
		obj, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("targets JSON[%d] = %#v", i, entry)
		}
		if obj["name"] != wantTargets[i].Name || obj["source"] != wantTargets[i].Source {
			t.Errorf("targets JSON[%d] = %#v, want %+v", i, obj, wantTargets[i])
		}
	}
}

// TestConfigResponseImplicitTargetsFilterByRepo checks that implicit targets include only registered targets of this service's project.
func TestConfigResponseImplicitTargetsFilterByRepo(t *testing.T) {
	svc, _ := configOpTestService(t, configOpTestConfig())
	configOpTestSeedTarget(t, svc, "integ/same-repo", nil)
	foreign := targetRow{
		Repo:           "other/repo",
		Target:         "integ/foreign",
		TargetHead:     "foreign-head",
		NextBase:       "foreign-head",
		LastLandedHead: "foreign-head",
		Updated:        reportTestNow,
	}
	if err := svc.store.createTarget(svc.db, foreign); err != nil {
		t.Fatalf("seeding foreign target: %v", err)
	}
	resp, err := svc.Config(context.Background())
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	want := []TargetConfig{
		{Name: "main", Source: "configured"},
		{Name: "integ/same-repo", Source: "implicit"},
	}
	if !reflect.DeepEqual(resp.Targets, want) {
		t.Errorf("targets = %+v, want %+v", resp.Targets, want)
	}
}

// TestConfigResponseNoCredentials checks that config responses never include
// GitHub coordinates or tokens.
func TestConfigResponseNoCredentials(t *testing.T) {
	db := newStoreTestDB(t)
	svc := eventsTestNewService(t, db, actorTestProject(7, "SecretOwnerXYZ/SecretRepoXYZ"), configOpTestConfig(), newEngineTestGitHub(map[string]string{"main": "head-main"}), reportTestClock())
	resp, err := svc.Config(context.Background())
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	raw, _ := configOpTestJSON(t, resp)
	for _, secret := range []string{"SecretOwnerXYZ", "SecretRepoXYZ", "https://secret-base-url.invalid", "token", "owner", "repo", "github", "base-url", "base_url"} {
		if strings.Contains(raw, secret) {
			t.Errorf("config JSON contains forbidden %q: %s", secret, raw)
		}
	}
}

// TestConfigContextEndedReturnsBase500 checks that a canceled or expired context returns the base 500 problem.
func TestConfigContextEndedReturnsBase500(t *testing.T) {
	cases := []struct {
		name  string
		ctx   func() (context.Context, context.CancelFunc)
		level slog.Level
		msg   string
		want  string
	}{
		{
			name: "canceled",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			level: slog.LevelInfo,
			msg:   "train request canceled by caller",
			want:  "context canceled",
		},
		{
			name: "deadline exceeded",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				return ctx, cancel
			},
			level: slog.LevelError,
			msg:   "train request context ended",
			want:  "context deadline exceeded",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := configOpTestService(t, configOpTestConfig())
			capture := &runtimeErrorsTestHandler{}
			svc.logger = slog.New(capture)
			ctx, cancel := tc.ctx()
			defer cancel()
			_, err := svc.Config(ctx)
			eventsTestRequireBaseProblem(t, err)
			eventsTestRequireLog(t, capture, tc.level, tc.msg, tc.want)
		})
	}
	t.Run("nil service", func(t *testing.T) {
		var svc *Service
		_, err := svc.Config(context.Background())
		eventsTestRequireBaseProblem(t, err)
	})
}
