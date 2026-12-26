package l3

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

const (
	wi445Alpha  = "acme/alpha"
	wi445Beta   = "acme/beta"
	wi445Target = "main"

	wi445ValidTrainConfig = `train:
  enabled: true
  max-targets: 64
  train-capacity: 8
  poll-interval: 1h0m0s
  failure-timeout: 1h0m0s
  history-retention: 720h0m0s
  event-retention: 720h0m0s
  cleanup-interval: 1h0m0s
`
)

type wi445ConfigCase struct {
	name   string
	mutate func(t *testing.T, f *trainFixture) string
	want   []string
}

// TestTrainHostConfigErrorsMatrix checks that invalid host and train
// configuration exits 2 with keyed diagnostics and leaves durable files and
// GitHub untouched.
func TestTrainHostConfigErrorsMatrix(t *testing.T) {
	f := newTrainFixture(t)
	baseData, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config %s: %v", f.configPath, err)
	}
	baseHost := wi445HostConfig(t, string(baseData))
	t.Cleanup(func() { wi445WriteFile(t, f.configPath, string(baseData)) })

	dataDirLine := "  data-dir: " + strconv.Quote(f.dataDir)
	addressLine := "  address: " + strconv.Quote(f.address)
	githubLine := "  github-api: " + strconv.Quote(f.GitHub().URL())
	rulesLine := "  rules: " + strconv.Quote(f.config.Rules)
	pollLine := "  poll-interval: " + f.config.PollInterval.String()
	intervalLine := "  interval: " + f.config.ReconcileInterval.String()
	graceLine := "  grace: " + f.config.ReconcileGrace.String()
	retentionLine := "  retention: " + f.config.Retention.String()
	writeTimeoutLine := "      write-timeout: " + f.config.WriteTimeout.String()
	drainTimeoutLine := "      drain-timeout: " + f.config.DrainTimeout.String()
	levelLine := "  level: " + strconv.Quote(f.config.LogLevel)
	notifyBlock := "notify:\n" + retentionLine
	withTrain := func(block string) string { return baseHost + "\n" + block }

	cases := []wi445ConfigCase{
		{
			name: "malformed YAML",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\ntrain: [unclosed\n"
			},
		},
		{
			name: "train section not mapping",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\ntrain: []\n"
			},
			want: []string{"train: invalid value []", "must be a mapping"},
		},
		{
			name: "relative data dir",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, dataDirLine, `  data-dir: "relative/data"`)
			},
			want: []string{`host.data-dir: invalid value "relative/data"`, "must be an absolute path or start with ~/"},
		},
		{
			name: "backup keep zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, dataDirLine+"\n", dataDirLine+"\n  backup-keep: 0\n")
			},
			want: []string{"host.backup-keep: invalid value 0", "must be at least 1"},
		},
		{
			name: "daemon key rejected",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, dataDirLine+"\n", dataDirLine+"\n  daemon: \"systemd\"\n")
			},
			want: []string{`unknown key "host.daemon"`, "systemd"},
		},
		{
			name: "external poll interval zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, pollLine, "  poll-interval: 0s")
			},
			want: []string{`external.poll-interval: invalid value "0s"`, "must be greater than zero"},
		},
		{
			name: "github api non-loopback",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, githubLine, `  github-api: "http://192.0.2.10:8080"`)
			},
			want: []string{"external.github-api", "127.0.0.0/8, ::1, localhost"},
		},
		{
			name: "missing rules file",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				missing := filepath.Join(f.dir, "missing-rules-445.yaml")
				return wi445ReplaceOnce(t, baseHost, rulesLine, "  rules: "+strconv.Quote(missing))
			},
			want: []string{"reconcile.rules", "missing-rules-445.yaml", "file does not exist"},
		},
		{
			name: "reconcile interval zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, intervalLine, "  interval: 0s")
			},
			want: []string{`reconcile.interval: invalid value "0s"`, "must be greater than zero"},
		},
		{
			name: "reconcile grace zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, graceLine, "  grace: 0s")
			},
			want: []string{`reconcile.grace: invalid value "0s"`, "must be greater than zero"},
		},
		{
			name: "notify retention zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, notifyBlock, "notify:\n  retention: 0s")
			},
			want: []string{`notify.retention: invalid value "0s"`, "must be greater than zero"},
		},
		{
			name: "notify retention days syntax",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, notifyBlock, "notify:\n  retention: 30d")
			},
			want: []string{"notify.retention", `"30d"`, "days are not supported"},
		},
		{
			name: "telemetry retention below minimum",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\ntelemetry:\n  retention: 23h\n"
			},
			want: []string{`telemetry.retention: invalid value "23h"`, "must be at least 24h"},
		},
		{
			name: "observe page size zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\nobserve:\n  enabled: true\n  page-size: 0\n"
			},
			want: []string{"observe.page-size: invalid value 0", "must be an integer between 1 and 1000"},
		},
		{
			name: "observe report window below minimum",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\nobserve:\n  enabled: true\n  report-window: 59m\n"
			},
			want: []string{`observe.report-window: invalid value "59m"`, "must be between 1h and 696h"},
		},
		{
			name: "observe metrics with observe disabled",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\nobserve:\n  enabled: false\n  metrics: true\n"
			},
			want: []string{"observe.metrics: invalid value true", "requires observe.enabled=true"},
		},
		{
			name: "observe default enabled with train disabled",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\ntrain:\n  enabled: false\n"
			},
			want: []string{"observe.enabled: invalid value true", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
		},
		{
			name: "observe explicit enabled with train disabled",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\ntrain:\n  enabled: false\nobserve:\n  enabled: true\n"
			},
			want: []string{"observe.enabled: invalid value true", "requires train.enabled=true", "set observe.enabled: false when disabling train"},
		},
		{
			name: "observe metrics timeout zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\nobserve:\n  enabled: true\n  metrics-timeout: 0s\n"
			},
			want: []string{`observe.metrics-timeout: invalid value "0s"`, "must be greater than zero"},
		},
		{
			name: "log level unknown",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, levelLine, `  level: "trace"`)
			},
			want: []string{`log.level: invalid value "trace"`, "must be one of debug, info, warn, error"},
		},
		{
			name: "listener host invalid",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, addressLine, `  address: "not-this-host.invalid:40700"`)
			},
			want: []string{"http.listeners.main.address", "the host must be an IP address, localhost, or the local hostname"},
		},
		{
			name: "listener port zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, addressLine, `  address: "127.0.0.1:0"`)
			},
			want: []string{"http.listeners.main.address", "port must be an integer from 1 to 65535"},
		},
		{
			name: "listener missing fields",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				withoutWrite := wi445RemoveLine(t, baseHost, writeTimeoutLine+"\n")
				return wi445RemoveLine(t, withoutWrite, drainTimeoutLine+"\n")
			},
			want: []string{
				"http.listeners.main.write-timeout: missing; when http.listeners is written, address, write-timeout and drain-timeout under main are all required",
				"http.listeners.main.drain-timeout: missing; when http.listeners is written, address, write-timeout and drain-timeout under main are all required",
			},
		},
		{
			name: "listener unknown name",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				block := "    other:\n      address: \"127.0.0.1:40701\"\n      write-timeout: 1s\n      drain-timeout: 1s\n    main:\n"
				return wi445ReplaceOnce(t, baseHost, "    main:\n", block)
			},
			want: []string{"http.listeners.other", "unknown listener; only main is accepted"},
		},
		{
			name: "listener unknown key",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, addressLine+"\n", addressLine+"\n      extra: \"x\"\n")
			},
			want: []string{"http.listeners.main.extra", "unknown key; only address, write-timeout, drain-timeout are accepted"},
		},
		{
			name: "unknown top-level key",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return baseHost + "\nunknown-key: sentinel-937\n"
			},
			want: []string{`unknown key "unknown-key" with value "sentinel-937"`},
		},
		{
			name: "section not mapping",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return wi445ReplaceOnce(t, baseHost, notifyBlock, "notify: []")
			},
			want: []string{"notify: invalid value []", "must be a mapping"},
		},
		{
			name: "train enabled wrong type",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true", `  enabled: "true"`))
			},
			want: []string{`train.enabled: invalid value "true"`, "must be true or false"},
		},
		{
			name: "train max targets zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  max-targets: 64", "  max-targets: 0"))
			},
			want: []string{"train.max-targets: invalid value 0", "must be between 1 and 1000"},
		},
		{
			name: "train capacity zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  train-capacity: 8", "  train-capacity: 0"))
			},
			want: []string{"train.train-capacity: invalid value 0", "must be at least 1"},
		},
		{
			name: "train poll interval zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  poll-interval: 1h0m0s", "  poll-interval: 0s"))
			},
			want: []string{`train.poll-interval: invalid value "0s"`, "must be greater than 0"},
		},
		{
			name: "train failure timeout zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  failure-timeout: 1h0m0s", "  failure-timeout: 0s"))
			},
			want: []string{`train.failure-timeout: invalid value "0s"`, "must be greater than 0"},
		},
		{
			name: "train max concurrent jobs zero",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  max-concurrent-jobs: 0\n"))
			},
			want: []string{"train.max-concurrent-jobs: invalid value 0", "must be at least 1"},
		},
		{
			name: "train allowed targets empty",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  allowed-targets: [\"\"]\n"))
			},
			want: []string{"train.allowed-targets", "pattern must be non-empty"},
		},
		{
			name: "train self hosted labels hosted",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  self-hosted-labels: [\"hosted\"]\n"))
			},
			want: []string{"train.self-hosted-labels", "must not contain the hosted pool"},
		},
		{
			name: "train history retention below minimum",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  history-retention: 720h0m0s", "  history-retention: 719h"))
			},
			want: []string{`train.history-retention: invalid value "719h"`, "must be at least 720h"},
		},
		{
			name: "train event retention below minimum",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  event-retention: 720h0m0s", "  event-retention: 719h"))
			},
			want: []string{`train.event-retention: invalid value "719h"`, "must be at least 720h"},
		},
		{
			name: "train cleanup interval below minimum",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  cleanup-interval: 1h0m0s", "  cleanup-interval: 59s"))
			},
			want: []string{`train.cleanup-interval: invalid value "59s"`, "must be at least 1m"},
		},
		{
			name: "train default target rejected",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  default-target: \"main\"\n"))
			},
			want: []string{`train.default-target: invalid value "main"`, "default-target is not supported and the effective default target is the project target branch"},
		},
		{
			name: "train unknown global key",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  github: \"acme\"\n"))
			},
			want: []string{`train.github: invalid value "acme"`, "unknown key; only allowed-targets"},
		},
		{
			name: "train projects wrong type",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain(wi445ReplaceOnce(t, wi445ValidTrainConfig, "  enabled: true\n", "  enabled: true\n  projects: []\n"))
			},
			want: []string{"train.projects: invalid value []", "must be a mapping of owner/repo to train settings"},
		},
		{
			name: "train project wrong type",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"acme/alpha\": []\n")
			},
			want: []string{"train.projects.acme/alpha: invalid value []", "must be a mapping of train settings"},
		},
		{
			name: "train project enabled rejected",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"acme/alpha\":\n      enabled: true\n")
			},
			want: []string{"train.projects.acme/alpha.enabled: invalid value true", "unknown key; only allowed-targets"},
		},
		{
			name: "train nested projects rejected",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"acme/alpha\":\n      projects: []\n")
			},
			want: []string{"train.projects.acme/alpha.projects", "nested projects are not supported"},
		},
		{
			name: "train project key invalid",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"not-a-project\":\n      max-targets: 8\n")
			},
			want: []string{"train.projects.not-a-project", "project key must be a valid owner/repo name"},
		},
		{
			name: "train duplicate project keys",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"Acme/Alpha\":\n      max-targets: 10\n    \"acme/alpha\":\n      max-targets: 10\n")
			},
			want: []string{`train.projects: duplicate project key "acme/alpha" conflicts with "Acme/Alpha"`, "project keys are case-insensitive"},
		},
		{
			name: "train project override invalid",
			mutate: func(t *testing.T, f *trainFixture) string {
				t.Helper()
				return withTrain("train:\n  enabled: true\n  projects:\n    \"acme/alpha\":\n      max-targets: 0\n")
			},
			want: []string{"train.projects.acme/alpha.max-targets: invalid value 0", "must be between 1 and 1000"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := tc.mutate(t, f)
			wi445WriteFile(t, f.configPath, content)
			res := f.run(t, "serve", "--config", f.configPath)
			if res.Code != 2 || res.Signal != 0 {
				t.Fatalf("devflow serve exited %s, want exit code 2; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
			}
			if res.Stdout != "" {
				t.Errorf("devflow serve stdout = %q, want empty", res.Stdout)
			}
			if prefix := "invalid configuration file " + f.configPath + ":"; !strings.Contains(res.Stderr, prefix) {
				t.Errorf("stderr %q does not contain %q", res.Stderr, prefix)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("stderr %q does not contain %q", res.Stderr, want)
				}
			}
			after, err := os.ReadFile(f.configPath)
			if err != nil {
				t.Fatalf("read config after failed start: %v", err)
			}
			if string(after) != content {
				t.Errorf("failed devflow serve changed config %s", f.configPath)
			}
			wi445AssertNoDurableState(t, f.dataDir)
		})
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("FakeGitHub requests after rejected configs = %+v, want none", requests)
	}
}

// TestTrainHostConfigBoundaryValues checks that accepted host and train
// boundary values migrate successfully and create the expected private layout.
func TestTrainHostConfigBoundaryValues(t *testing.T) {
	concurrencyOne := 1
	concurrencyMax := 1000
	f := newTrainFixture(t,
		withTrainConfig(func(c *train.Config) {
			c.MaxTargets = 1
			c.TrainCapacity = 1
			c.PollInterval = time.Nanosecond
			c.FailureTimeout = time.Nanosecond
			c.MaxConcurrentJobs = &concurrencyOne
			c.HistoryRetention = 720 * time.Hour
			c.EventRetention = 720 * time.Hour
			c.CleanupInterval = time.Minute
		}),
		withTrainProjectConfig(wi445Alpha, func(c *train.Config) {
			c.AllowedTargets = []string{"main", "release/*"}
			c.MaxTargets = 1000
			c.TrainCapacity = 100
			c.PollInterval = time.Hour
			c.FailureTimeout = time.Hour
			c.MaxConcurrentJobs = &concurrencyMax
			c.HistoryRetention = 2160 * time.Hour
			c.EventRetention = 2160 * time.Hour
			c.CleanupInterval = time.Hour
		}),
		withTrainProcessConfig(func(c *processConfig) {
			c.Address = "127.0.0.1:1"
			c.WriteTimeout = time.Nanosecond
			c.DrainTimeout = time.Nanosecond
			c.PollInterval = time.Nanosecond
			c.ReconcileInterval = time.Nanosecond
			c.ReconcileGrace = time.Nanosecond
			c.Retention = time.Nanosecond
			c.LogLevel = "debug"
		}),
	)
	wi445AddHostBackupKeep(t, f, "1")
	wi445AppendConfig(t, f, `
telemetry:
  retention: 24h
observe:
  enabled: true
  page-size: 1000
  report-window: 696h
  metrics: true
  metrics-timeout: 1ns
`)

	res := f.run(t, "migrate", "--config", f.configPath)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow migrate exited %s, want exit code 0; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	wi445AssertMigrateSuccess(t, res, "fresh migrate")

	wi445AssertMode(t, f.dataDir, 0o700)
	wi445AssertMode(t, filepath.Join(f.dataDir, "logs"), 0o700)
	for _, name := range []string{"devflow.lock", "state.db", "schema.fingerprint"} {
		wi445AssertMode(t, filepath.Join(f.dataDir, name), 0o600)
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("fresh migrate created backups directory: %v", err)
	}
	fingerprint, err := os.ReadFile(filepath.Join(f.dataDir, "schema.fingerprint"))
	if err != nil {
		t.Fatalf("read schema fingerprint: %v", err)
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}\n$`).MatchString(string(fingerprint)) {
		t.Errorf("schema fingerprint = %q, want sha256:<64 hex> newline", fingerprint)
	}
	if logInfo, statErr := os.Stat(filepath.Join(f.dataDir, "logs", "devflow.log")); statErr == nil {
		if logInfo.Mode().Perm() != 0o600 {
			t.Errorf("log file mode = %o, want 600", logInfo.Mode().Perm())
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stat log file: %v", statErr)
	}

	db := wi445OpenReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
	for _, table := range []string{
		"train_targets", "train_segments", "train_runs", "train_check_runs",
		"train_failures", "train_actions", "train_events", "train_submit_windows",
		"train_target_unavailable",
	} {
		if got := wi445QueryInt(t, db, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table); got != 1 {
			t.Errorf("table %s count = %d, want 1", table, got)
		}
	}
	if got := wi445QueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, "0001_train_schema.sql"); got != 1 {
		t.Errorf("train migration record count = %d, want 1", got)
	}

	second := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, second, "second migrate")
	afterFingerprint, err := os.ReadFile(filepath.Join(f.dataDir, "schema.fingerprint"))
	if err != nil {
		t.Fatalf("read schema fingerprint after second migrate: %v", err)
	}
	if string(afterFingerprint) != string(fingerprint) {
		t.Errorf("schema fingerprint after second migrate = %q, want unchanged %q", afterFingerprint, fingerprint)
	}
}

// TestTrainHostDaemonManagedAndLayout checks the single-service layout and
// confirms legacy daemon setup commands are rejected.
func TestTrainHostDaemonManagedAndLayout(t *testing.T) {
	f := newTrainFixture(t, withTrainWritable(wi445Alpha), withTrainFixtureTimeout(20*time.Second))
	repo := f.Repo(wi445Alpha)
	initialHeads := repo.RemoteHeads()
	initialConfig, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	xdgDir := os.Getenv("XDG_CONFIG_HOME")
	xdgBefore := wi445TreeSnapshot(t, xdgDir)

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "setup command rejected", args: []string{"setup"}, want: []string{"invalid command-line arguments", "setup"}},
		{name: "serve daemon flag rejected", args: []string{"serve", "--daemon", "--config", f.configPath}, want: []string{"invalid command-line arguments", "daemon"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.run(t, tc.args...)
			if res.Code != 2 || res.Signal != 0 {
				t.Fatalf("devflow %v exited %s, want exit code 2; stderr:\n%s", tc.args, exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
			}
			if res.Stdout != "" {
				t.Errorf("devflow %v stdout = %q, want empty", tc.args, res.Stdout)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("devflow %v stderr %q does not contain %q", tc.args, res.Stderr, want)
				}
			}
		})
	}
	wi445AssertNoDurableState(t, f.dataDir)

	f.Start()
	f.Register(wi445Alpha, wi445Target)
	f.SyncTrain(wi445Alpha, wi445Target)
	watcher := f.NotifySession(wi445Alpha)
	var notifyAfter int64
	pauseRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Alpha), nil, map[string]any{
		"reason":       "layout hold",
		"requested_by": "operator-445",
	})
	if pauseRes.Status != http.StatusOK {
		t.Fatalf("pause answered %d: %s", pauseRes.Status, pauseRes.Body)
	}
	pauseNotif := f.WaitNotification(watcher, &notifyAfter, "target paused layout hold", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-paused")
	})
	pauseEvent := f.EventForNotification(wi445Alpha, pauseNotif)
	if pauseEvent.Type != "target_paused" || pauseEvent.Reason != "layout hold" {
		t.Fatalf("layout paused event = %+v, want reason layout hold", pauseEvent)
	}
	resumeRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/resume", wi445Alpha), nil, map[string]any{
		"reason":       "layout go",
		"requested_by": "operator-445",
	})
	if resumeRes.Status != http.StatusOK {
		t.Fatalf("resume answered %d: %s", resumeRes.Status, resumeRes.Body)
	}
	resumeNotif := f.WaitNotification(watcher, &notifyAfter, "target resumed layout go", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-resumed")
	})
	resumeEvent := f.EventForNotification(wi445Alpha, resumeNotif)
	if resumeEvent.Type != "target_resumed" || resumeEvent.Reason != "layout go" {
		t.Fatalf("layout resumed event = %+v, want reason layout go", resumeEvent)
	}

	proc := f.Process()
	lock := f.waitStartupLock(t, proc.cmd.Process.Pid)
	if lock.PID != proc.cmd.Process.Pid || lock.Address != f.address || lock.StartedAt.IsZero() {
		t.Errorf("lock file = %+v, want pid %d address %s and start time", lock, proc.cmd.Process.Pid, f.address)
	}
	wi445AssertMode(t, f.dataDir, 0o700)
	wi445AssertMode(t, filepath.Join(f.dataDir, "logs"), 0o700)
	for _, name := range []string{"devflow.lock", "state.db", "schema.fingerprint", "logs/devflow.log"} {
		wi445AssertMode(t, filepath.Join(f.dataDir, name), 0o600)
	}
	entries, err := os.ReadDir(f.dataDir)
	if err != nil {
		t.Fatalf("read data dir %s: %v", f.dataDir, err)
	}
	allowedData := map[string]bool{
		"devflow.lock": true, "logs": true, "schema.fingerprint": true,
		"state.db": true, "state.db-wal": true, "state.db-shm": true,
	}
	for _, entry := range entries {
		if !allowedData[entry.Name()] {
			t.Errorf("unexpected data dir entry %q", entry.Name())
		}
	}
	for _, name := range []string{"state.db", "schema.fingerprint", "logs/devflow.log"} {
		if _, statErr := os.Stat(filepath.Join(f.dataDir, name)); statErr != nil {
			t.Errorf("missing expected data file %s: %v", name, statErr)
		}
	}
	if f.LogText() == "" {
		t.Errorf("service log %s is empty after train activity", f.logPath)
	}

	homeEntries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatalf("read HOME %s: %v", f.dir, err)
	}
	var homeNames []string
	for _, entry := range homeEntries {
		homeNames = append(homeNames, entry.Name())
	}
	sort.Strings(homeNames)
	if strings.Join(homeNames, ",") != "config.yaml,data" {
		t.Errorf("HOME entries = %v, want [config.yaml data]", homeNames)
	}
	wi445AssertNoManagedPaths(t, f.dir)
	wi445AssertNoManagedPaths(t, repo.Path())

	f.AssertNoCredentialLeak(pauseRes.Body, resumeRes.Body)
	f.Stop()
	wi445WriteFile(t, f.configPath, string(initialConfig))
	migrateRes := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, migrateRes, "post-stop migrate")
	wi445WriteFile(t, f.configPath, string(initialConfig))
	if xdgAfter := wi445TreeSnapshot(t, xdgDir); !wi445SnapshotsEqual(xdgBefore, xdgAfter) {
		t.Errorf("XDG_CONFIG_HOME changed during service lifecycle: before=%v after=%v", xdgBefore, xdgAfter)
	}
	if headsAfter := repo.RemoteHeads(); !wi445HeadsEqual(initialHeads, headsAfter) {
		t.Errorf("remote heads changed: before=%v after=%v", initialHeads, headsAfter)
	}
	f.AssertCloneClean(wi445Alpha)
}

// TestTrainHostVersion checks that the version command prints one line and
// ignores legacy merge-train environment variables without creating files.
func TestTrainHostVersion(t *testing.T) {
	f := newTrainFixture(t)
	initialConfig, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	xdgDir := os.Getenv("XDG_CONFIG_HOME")
	xdgBefore := wi445TreeSnapshot(t, xdgDir)
	homeBefore := wi445TreeSnapshot(t, f.dir)
	extraEnv := []string{
		"MERGE_TRAIN_GITHUB_TOKEN=legacy-merge-train-token-445",
		"MERGE_TRAIN_CONFIG_DIR=" + filepath.Join(f.dir, "legacy-train-dir"),
	}

	res := f.runWithEnv(t, extraEnv, "version")
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow version exited %s, want exit code 0; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stderr != "" {
		t.Errorf("devflow version stderr = %q, want empty", res.Stderr)
	}
	lines := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n")
	if len(lines) != 1 || strings.TrimSpace(lines[0]) == "" {
		t.Errorf("devflow version stdout = %q, want one non-empty line", res.Stdout)
	}
	if strings.Contains(strings.ToLower(res.Stdout), "merge-train") || strings.Contains(res.Stdout, "legacy-merge-train-token-445") {
		t.Errorf("devflow version stdout = %q, want no legacy train name or token", res.Stdout)
	}
	afterConfig, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config after version: %v", err)
	}
	if string(afterConfig) != string(initialConfig) {
		t.Errorf("devflow version changed config %s", f.configPath)
	}
	if _, err := os.Stat(f.dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("devflow version created data dir %s: %v", f.dataDir, err)
	}
	if after := wi445TreeSnapshot(t, f.dir); !wi445SnapshotsEqual(homeBefore, after) {
		t.Errorf("HOME changed after version: before=%v after=%v", homeBefore, after)
	}
	if after := wi445TreeSnapshot(t, xdgDir); !wi445SnapshotsEqual(xdgBefore, after) {
		t.Errorf("XDG_CONFIG_HOME changed after version: before=%v after=%v", xdgBefore, after)
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("devflow version sent FakeGitHub requests: %+v", requests)
	}
	f.AssertNoCredentialLeak([]byte(res.Stdout), []byte(res.Stderr))
}

// TestTrainHostLockAndMigrate checks that train state persists across an
// offline migrate and restart while a running service blocks other startups.
func TestTrainHostLockAndMigrate(t *testing.T) {
	f := newTrainFixture(t, withTrainWritable(wi445Alpha), withTrainFixtureTimeout(20*time.Second))
	wi445AddHostBackupKeep(t, f, "5")
	configBytes, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}

	startBefore := time.Now()
	f.Start()
	startAfter := time.Now()
	first := f.Process()
	firstLock := f.waitStartupLock(t, first.cmd.Process.Pid)
	f.Register(wi445Alpha, wi445Target)
	f.SyncTrain(wi445Alpha, wi445Target)
	watcher := f.NotifySession(wi445Alpha)
	var notifyAfter int64
	pausePath := trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Alpha)
	pauseRes := f.Request(http.MethodPost, pausePath, nil, map[string]any{
		"reason":       "lock hold",
		"requested_by": "operator-445",
	})
	if pauseRes.Status != http.StatusOK {
		t.Fatalf("pause answered %d: %s", pauseRes.Status, pauseRes.Body)
	}
	pauseNotif := f.WaitNotification(watcher, &notifyAfter, "target paused lock hold", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-paused")
	})
	pauseEvent := f.EventForNotification(wi445Alpha, pauseNotif)
	if pauseEvent.Type != "target_paused" || pauseEvent.Reason != "lock hold" {
		t.Fatalf("lock paused event = %+v, want reason lock hold", pauseEvent)
	}
	fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
	fingerprintBefore, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint: %v", err)
	}
	lockPath := filepath.Join(f.dataDir, "devflow.lock")

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "serve blocked", args: []string{"serve", "--config", f.configPath}},
		{name: "migrate blocked", args: []string{"migrate", "--config", f.configPath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.runWithEnv(t, startupFixedEnv(), tc.args...)
			if res.Code != 1 || res.Signal != 0 {
				t.Fatalf("locked devflow %v exited %s, want exit code 1; stderr:\n%s",
					tc.args[0], exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
			}
			if res.Stdout != "" {
				t.Errorf("locked devflow %v stdout = %q, want empty", tc.args[0], res.Stdout)
			}
			for _, want := range []string{
				"data directory is in use by another service",
				lockPath,
				fmt.Sprintf("process %d", first.cmd.Process.Pid),
				"listening on " + f.address,
			} {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("locked devflow %v stderr %q does not contain %q", tc.args[0], res.Stderr, want)
				}
			}
			startupAssertLockStartTime(t, res.Stderr, startBefore, startAfter)
		})
	}
	if currentLock := f.waitStartupLock(t, first.cmd.Process.Pid); currentLock != firstLock {
		t.Errorf("lock changed while blocked starts failed: before=%+v after=%+v", firstLock, currentLock)
	}
	if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != string(fingerprintBefore) {
		t.Errorf("schema fingerprint changed by blocked starts: %q err=%v, want %q", after, err, fingerprintBefore)
	}
	if after, err := os.ReadFile(f.configPath); err != nil || string(after) != string(configBytes) {
		t.Errorf("config changed by blocked starts: err=%v", err)
	}
	if status := f.Status(wi445Alpha, wi445Target); !status.Paused.Paused || status.Paused.Reason != "lock hold" {
		t.Errorf("status while blocked = %+v, want paused lock hold", status.Paused)
	}
	if status, _, body := startupHTTPGet(t, f.URL()+"/ready", ""); status != http.StatusOK {
		t.Errorf("GET /ready while running = HTTP %d, want 200; body %s", status, body)
	}

	f.AssertNoCredentialLeak(pauseRes.Body)
	f.Stop()
	migrateRes := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, migrateRes, "offline migrate after stop")
	if _, err := os.Stat(filepath.Join(f.dataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unchanged offline migrate created backups directory: %v", err)
	}
	if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != string(fingerprintBefore) {
		t.Errorf("schema fingerprint changed by offline migrate: %q err=%v, want %q", after, err, fingerprintBefore)
	}

	f.Restart()
	if status := f.Status(wi445Alpha, wi445Target); !status.Paused.Paused || status.Paused.Reason != "lock hold" {
		t.Errorf("status after restart = %+v, want paused lock hold persisted", status.Paused)
	}
	resumeRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/resume", wi445Alpha), nil, map[string]any{
		"reason":       "lock clear",
		"requested_by": "operator-445",
	})
	if resumeRes.Status != http.StatusOK {
		t.Fatalf("resume after restart answered %d: %s", resumeRes.Status, resumeRes.Body)
	}
	resumeNotif := f.WaitNotification(watcher, &notifyAfter, "target resumed lock clear", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-resumed")
	})
	resumeEvent := f.EventForNotification(wi445Alpha, resumeNotif)
	if resumeEvent.Type != "target_resumed" || resumeEvent.Reason != "lock clear" {
		t.Fatalf("lock resumed event = %+v, want reason lock clear", resumeEvent)
	}
	if status := f.Status(wi445Alpha, wi445Target); status.Paused.Paused {
		t.Errorf("status after resume = %+v, want not paused", status.Paused)
	}
	f.AssertNoCredentialLeak(resumeRes.Body)
	f.Stop()
	f.AssertCloneClean(wi445Alpha)
}

// TestTrainHostMigrateBackupAndFailure checks backup retention on migration,
// migration failure rollback with a safety backup, and backup pruning failure.
func TestTrainHostMigrateBackupAndFailure(t *testing.T) {
	t.Run("backup pruned to keep", func(t *testing.T) {
		f := newTrainFixture(t)
		_, ghMarker := trainIntegrationInstallFailingGH(t)
		wi445AddHostBackupKeep(t, f, "2")
		fresh := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, fresh, "fresh migrate")
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("fresh migrate invoked gh %d times, want none", count)
		}
		backupDir := filepath.Join(f.dataDir, "backups")
		if _, err := os.Stat(backupDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fresh migrate created backups dir %s: %v", backupDir, err)
		}
		dbPath := filepath.Join(f.dataDir, "state.db")
		trainIntegrationAssertTrainTables(t, dbPath)
		freshDB := wi445OpenReadOnlyDB(t, dbPath)
		if got := wi445QueryInt(t, freshDB, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, "0001_train_schema.sql"); got != 1 {
			t.Errorf("fresh train migration record count = %d, want 1", got)
		}
		wi445InitSQLite(t, dbPath,
			"CREATE TABLE wi445_marker (id INTEGER PRIMARY KEY, note TEXT)",
			"INSERT INTO wi445_marker (id, note) VALUES (7, 'backup-marker')",
		)
		fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
		wi445WriteFile(t, fingerprintPath, "sha256:"+strings.Repeat("0", 64)+"\n")
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatalf("create backup dir: %v", err)
		}
		if err := os.Chmod(backupDir, 0o700); err != nil {
			t.Fatalf("chmod backup dir: %v", err)
		}
		for _, stamp := range []string{"20200101T000000Z", "20200102T000000Z", "20200103T000000Z"} {
			wi445WriteFile(t, filepath.Join(backupDir, "state-"+stamp+".db"), "old backup\n")
		}
		wi445WriteFile(t, filepath.Join(backupDir, "notes.txt"), "keep notes\n")

		migrated := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, migrated, "migrate with changed fingerprint")
		wi445AssertMode(t, backupDir, 0o700)
		names := wi445BackupNames(t, backupDir)
		if len(names) != 3 {
			t.Fatalf("backup dir entries = %v, want notes.txt, state-20200103T000000Z.db and one new backup", names)
		}
		var keptOld, newBackup string
		for _, name := range names {
			if name == "state-20200103T000000Z.db" {
				keptOld = name
			}
			if name != "notes.txt" && name != keptOld && strings.HasPrefix(name, "state-") && strings.HasSuffix(name, ".db") {
				newBackup = filepath.Join(backupDir, name)
			}
		}
		if keptOld == "" {
			t.Errorf("backup dir entries = %v, want oldest retained backup state-20200103T000000Z.db", names)
		}
		if !regexp.MustCompile(`^state-\d{8}T\d{6}Z\.db$`).MatchString(filepath.Base(newBackup)) {
			t.Fatalf("new backup path = %q, want state-<UTC>.db", newBackup)
		}
		if _, err := os.Stat(filepath.Join(backupDir, "notes.txt")); err != nil {
			t.Errorf("non-backup notes.txt missing: %v", err)
		}
		wi445AssertMode(t, newBackup, 0o600)
		backupDB := wi445OpenReadOnlyDB(t, newBackup)
		if got := wi445QueryString(t, backupDB, "PRAGMA integrity_check"); got != "ok" {
			t.Errorf("new backup integrity_check = %q, want ok", got)
		}
		if got := wi445QueryString(t, backupDB, "SELECT note FROM wi445_marker WHERE id = 7"); got != "backup-marker" {
			t.Errorf("new backup marker = %q, want backup-marker", got)
		}
		for _, table := range []string{"train_targets", "train_segments", "train_events"} {
			if got := wi445QueryInt(t, backupDB, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table); got != 1 {
				t.Errorf("new backup table %s count = %d, want 1", table, got)
			}
		}
		if got := wi445QueryInt(t, backupDB, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, "0001_train_schema.sql"); got != 1 {
			t.Errorf("new backup train migration record count = %d, want 1", got)
		}
		trainIntegrationAssertTrainTables(t, newBackup)
		currentDB := wi445OpenReadOnlyDB(t, dbPath)
		if got := wi445QueryString(t, currentDB, "SELECT note FROM wi445_marker WHERE id = 7"); got != "backup-marker" {
			t.Errorf("current marker after migrate = %q, want backup-marker", got)
		}
		if got := wi445QueryInt(t, currentDB, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, "0001_train_schema.sql"); got != 1 {
			t.Errorf("train migration record count = %d, want 1", got)
		}
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("changed-fingerprint migrate invoked gh %d times, want none", count)
		}
		fingerprintAfter, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read fingerprint after migrate: %v", err)
		}
		if !trainIntegrationFingerprintPattern.Match(fingerprintAfter) {
			t.Errorf("fingerprint after migrate = %q, want sha256:<64 hex> newline", fingerprintAfter)
		}
		if string(fingerprintAfter) == "sha256:"+strings.Repeat("0", 64)+"\n" {
			t.Errorf("fingerprint was not replaced after migrate")
		}
		wi445AssertMode(t, fingerprintPath, 0o600)

		unchanged := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, unchanged, "second unchanged migrate")
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("unchanged migrate invoked gh %d times, want none", count)
		}
		if again := wi445BackupNames(t, backupDir); strings.Join(again, ",") != strings.Join(names, ",") {
			t.Errorf("second migrate changed backups: before=%v after=%v", names, again)
		}
		if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != string(fingerprintAfter) {
			t.Errorf("second migrate changed fingerprint: before=%q after=%q err=%v", fingerprintAfter, after, err)
		}
	})

	t.Run("migration failure keeps safety backup", func(t *testing.T) {
		f := newTrainFixture(t)
		dbPath := filepath.Join(f.dataDir, "state.db")
		if err := os.MkdirAll(f.dataDir, 0o700); err != nil {
			t.Fatalf("create data dir: %v", err)
		}
		wi445InitSQLite(t, dbPath,
			"CREATE TABLE train_targets (id INTEGER PRIMARY KEY)",
			"INSERT INTO train_targets (id) VALUES (42)",
		)
		fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
		oldFingerprint := "sha256:" + strings.Repeat("a", 64) + "\n"
		wi445WriteFile(t, fingerprintPath, oldFingerprint)
		configBefore, err := os.ReadFile(f.configPath)
		if err != nil {
			t.Fatalf("read config: %v", err)
		}

		res := f.run(t, "migrate", "--config", f.configPath)
		if res.Code != 1 || res.Signal != 0 {
			t.Fatalf("failing migrate exited %s, want exit code 1; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		if res.Stdout != "" {
			t.Errorf("failing migrate stdout = %q, want empty", res.Stdout)
		}
		backupDir := filepath.Join(f.dataDir, "backups")
		names := wi445BackupNames(t, backupDir)
		if len(names) != 1 || !regexp.MustCompile(`^state-\d{8}T\d{6}Z\.db$`).MatchString(names[0]) {
			t.Fatalf("backup dir entries = %v, want one state-<UTC>.db", names)
		}
		backupPath := filepath.Join(backupDir, names[0])
		for _, want := range []string{
			"database migration failed",
			"train",
			"0001_train_schema.sql",
			"backup available at " + backupPath,
		} {
			if !strings.Contains(res.Stderr, want) {
				t.Errorf("failing migrate stderr %q does not contain %q", res.Stderr, want)
			}
		}
		wi445AssertMode(t, backupPath, 0o600)
		backupDB := wi445OpenReadOnlyDB(t, backupPath)
		if got := wi445QueryString(t, backupDB, "PRAGMA integrity_check"); got != "ok" {
			t.Errorf("backup integrity_check = %q, want ok", got)
		}
		if got := wi445QueryInt(t, backupDB, "SELECT id FROM train_targets WHERE id = 42"); got != 42 {
			t.Errorf("backup train_targets id = %d, want 42", got)
		}
		currentDB := wi445OpenReadOnlyDB(t, dbPath)
		if got := wi445QueryInt(t, currentDB, "SELECT id FROM train_targets WHERE id = 42"); got != 42 {
			t.Errorf("current database marker id = %d, want 42 preserved", got)
		}
		if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != oldFingerprint {
			t.Errorf("fingerprint after failed migration = %q err=%v, want unchanged %q", after, err, oldFingerprint)
		}
		if after, err := os.ReadFile(f.configPath); err != nil || string(after) != string(configBefore) {
			t.Errorf("config after failed migration changed: err=%v", err)
		}
	})

	t.Run("backup prune failure reports backup failed", func(t *testing.T) {
		f := newTrainFixture(t)
		wi445AddHostBackupKeep(t, f, "1")
		dbPath := filepath.Join(f.dataDir, "state.db")
		backupDir := filepath.Join(f.dataDir, "backups")
		if err := os.MkdirAll(filepath.Join(backupDir, "state-20200101T000000Z.db"), 0o700); err != nil {
			t.Fatalf("create blocking backup directory: %v", err)
		}
		wi445WriteFile(t, filepath.Join(backupDir, "state-20200101T000000Z.db", "keep"), "keep\n")
		wi445InitSQLite(t, dbPath,
			"CREATE TABLE wi445_failure_marker (id INTEGER PRIMARY KEY, note TEXT)",
			"INSERT INTO wi445_failure_marker (id, note) VALUES (9, 'before-prune-failure')",
		)
		fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
		oldFingerprint := "sha256:" + strings.Repeat("b", 64) + "\n"
		wi445WriteFile(t, fingerprintPath, oldFingerprint)
		configBefore, err := os.ReadFile(f.configPath)
		if err != nil {
			t.Fatalf("read config: %v", err)
		}

		res := f.run(t, "migrate", "--config", f.configPath)
		if res.Code != 1 || res.Signal != 0 {
			t.Fatalf("prune-failing migrate exited %s, want exit code 1; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		if res.Stdout != "" {
			t.Errorf("prune-failing migrate stdout = %q, want empty", res.Stdout)
		}
		for _, want := range []string{"backup-failed", "pruning backups", "state-20200101T000000Z.db"} {
			if !strings.Contains(res.Stderr, want) {
				t.Errorf("prune-failing migrate stderr %q does not contain %q", res.Stderr, want)
			}
		}
		currentDB := wi445OpenReadOnlyDB(t, dbPath)
		if got := wi445QueryString(t, currentDB, "SELECT note FROM wi445_failure_marker WHERE id = 9"); got != "before-prune-failure" {
			t.Errorf("marker after prune failure = %q, want before-prune-failure", got)
		}
		if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != oldFingerprint {
			t.Errorf("fingerprint after prune failure = %q err=%v, want unchanged %q", after, err, oldFingerprint)
		}
		if after, err := os.ReadFile(f.configPath); err != nil || string(after) != string(configBefore) {
			t.Errorf("config after prune failure changed: err=%v", err)
		}
	})
}

// TestTrainHostGracefulShutdownAndSecondSignal checks in-flight train request
// draining on SIGTERM and immediate exit code 130 on a second stop signal.
func TestTrainHostGracefulShutdownAndSecondSignal(t *testing.T) {
	t.Run("SIGTERM drains in-flight train sync", func(t *testing.T) {
		f := newTrainFixture(t,
			withTrainWritable(wi445Alpha),
			withTrainProcessConfig(func(c *processConfig) {
				c.DrainTimeout = 30 * time.Second
			}),
			withTrainFixtureTimeout(30*time.Second),
		)
		f.Start()
		f.Register(wi445Alpha, wi445Target)

		reached := make(chan struct{})
		release := make(chan struct{})
		var reachedOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		f.GitHub().KillOn("GET /repos/"+wi445Alpha+"/git/ref/heads/main", func() {
			reachedOnce.Do(func() {
				close(reached)
				<-release
			})
		})

		type wi445SyncOutcome struct {
			res trainFixtureResponse
			err error
		}
		resultCh := make(chan wi445SyncOutcome, 1)
		go func() {
			res, err := f.DoRequest(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/sync", wi445Alpha), nil, nil)
			resultCh <- wi445SyncOutcome{res: res, err: err}
		}()
		select {
		case <-reached:
		case <-time.After(f.wait):
			t.Fatalf("timed out after %s waiting for train sync to reach FakeGitHub", f.wait)
		}

		proc := f.Process()
		proc.signal(t, syscall.SIGTERM)
		startupWait(t, 5*time.Second, "listening port to close while draining", func() (bool, string) {
			conn, err := net.DialTimeout("tcp", f.address, 100*time.Millisecond)
			if err != nil {
				return true, ""
			}
			_ = conn.Close()
			return false, "connection still accepted"
		})
		if proc.isDone() {
			t.Fatalf("devflow serve exited before the in-flight sync was released; stderr:\n%s", strings.TrimRight(proc.exitResult().Stderr, "\n"))
		}
		select {
		case outcome := <-resultCh:
			t.Fatalf("in-flight sync returned before release: status=%d err=%v body=%s", outcome.res.Status, outcome.err, outcome.res.Body)
		default:
		}

		unblock()
		var outcome wi445SyncOutcome
		select {
		case outcome = <-resultCh:
		case <-time.After(f.wait):
			t.Fatal("timed out waiting for drained sync response")
		}
		if outcome.err != nil || outcome.res.Status != http.StatusOK {
			t.Fatalf("drained sync = status %d err=%v body=%s, want 200", outcome.res.Status, outcome.err, outcome.res.Body)
		}
		res := proc.waitExit(t, processExitTimeout)
		if res.Code != 0 || res.Signal != 0 {
			t.Fatalf("devflow serve exited %s after drain, want exit code 0; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		assertServeOutputClean(t, res)

		f.Restart()
		if status := f.Status(wi445Alpha, wi445Target); status.Target != wi445Target {
			t.Errorf("status after restart target = %q, want %q", status.Target, wi445Target)
		}
		f.AssertNoCredentialLeak(outcome.res.Body)
		f.Stop()
		f.AssertCloneClean(wi445Alpha)
	})

	t.Run("second signal exits 130", func(t *testing.T) {
		f := newTrainFixture(t,
			withTrainWritable(wi445Alpha),
			withTrainProcessConfig(func(c *processConfig) {
				c.DrainTimeout = 30 * time.Second
			}),
			withTrainFixtureTimeout(30*time.Second),
		)
		f.Start()
		f.Register(wi445Alpha, wi445Target)
		fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
		fingerprintBefore, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read fingerprint: %v", err)
		}

		reached := make(chan struct{})
		release := make(chan struct{})
		var reachedOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		f.GitHub().KillOn("GET /repos/"+wi445Alpha+"/git/ref/heads/main", func() {
			reachedOnce.Do(func() {
				close(reached)
				<-release
			})
		})
		resultCh := make(chan error, 1)
		go func() {
			_, err := f.DoRequest(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/sync", wi445Alpha), nil, nil)
			resultCh <- err
		}()
		select {
		case <-reached:
		case <-time.After(f.wait):
			t.Fatalf("timed out after %s waiting for train sync to reach FakeGitHub", f.wait)
		}

		proc := f.Process()
		proc.signal(t, syscall.SIGTERM)
		startupWait(t, 5*time.Second, "listening port to close while draining", func() (bool, string) {
			conn, err := net.DialTimeout("tcp", f.address, 100*time.Millisecond)
			if err != nil {
				return true, ""
			}
			_ = conn.Close()
			return false, "connection still accepted"
		})
		secondAt := time.Now()
		proc.signal(t, syscall.SIGINT)
		res := proc.waitExit(t, processExitTimeout)
		elapsed := time.Since(secondAt)
		if res.Code != 130 || res.Signal != 0 {
			t.Fatalf("second signal exited %s, want exit code 130; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		if elapsed >= 5*time.Second {
			t.Fatalf("second signal took %s to exit, want immediate exit 130", elapsed)
		}
		assertServeOutputClean(t, res)

		unblock()
		select {
		case <-resultCh:
		case <-time.After(f.wait):
			t.Fatal("timed out waiting for interrupted sync request to return")
		}
		migrateRes := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, migrateRes, "migrate after second signal")
		if after, err := os.ReadFile(fingerprintPath); err != nil || string(after) != string(fingerprintBefore) {
			t.Errorf("fingerprint after second signal = %q err=%v, want unchanged %q", after, err, fingerprintBefore)
		}
		if _, err := os.Stat(filepath.Join(f.dataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unchanged migrate after second signal created backups: %v", err)
		}
		f.AssertNoCredentialLeak()
		f.AssertCloneClean(wi445Alpha)
	})
}

// TestTrainProjectIsolation checks that train state, landings, events and
// reports stay scoped to their project across two writable repositories.
func TestTrainProjectIsolation(t *testing.T) {
	maxJobs := 3
	f := newTrainFixture(t,
		withTrainWritable(wi445Alpha, wi445Beta),
		withTrainProjectConfig(wi445Beta, func(c *train.Config) {
			c.MaxTargets = 9
			c.TrainCapacity = 3
			c.PollInterval = 2 * time.Hour
			c.FailureTimeout = 2 * time.Hour
			c.MaxConcurrentJobs = &maxJobs
			c.HistoryRetention = 1000 * time.Hour
			c.EventRetention = 1100 * time.Hour
			c.CleanupInterval = 2 * time.Hour
		}),
		withTrainFixtureTimeout(30*time.Second),
	)
	alphaRepo := f.Repo(wi445Alpha)
	betaRepo := f.Repo(wi445Beta)
	alphaBase, ok := alphaRepo.RemoteHead(wi445Target)
	if !ok {
		t.Fatal("alpha sandbox remote has no main branch")
	}
	betaBase, ok := betaRepo.RemoteHead(wi445Target)
	if !ok {
		t.Fatal("beta sandbox remote has no main branch")
	}
	f.GitHub().SetProtection(wi445Alpha, wi445Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetProtection(wi445Beta, wi445Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(wi445Alpha, alphaBase, fakegithub.CheckRun{ID: 9445101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9445501})
	f.GitHub().SetChecks(wi445Beta, betaBase, fakegithub.CheckRun{ID: 9445201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9445502})

	sharedBranch := "train/main/shared"
	sharedTag := "shared-tag"
	alphaHead := wi445CreateBranch(t, alphaRepo, alphaBase, sharedBranch, map[string]string{"alpha.txt": "alpha\n"})
	betaHead := wi445CreateBranch(t, betaRepo, betaBase, sharedBranch, map[string]string{"beta.txt": "beta\n"})
	if alphaHead == betaHead {
		t.Fatalf("alpha and beta branch heads are identical: %s", alphaHead)
	}

	f.Start()
	f.Register(wi445Alpha, wi445Target)
	f.Register(wi445Beta, wi445Target)
	alphaFirst := f.SyncTrain(wi445Alpha, wi445Target)
	betaFirst := f.SyncTrain(wi445Beta, wi445Target)
	if alphaFirst.ObservedAt.IsZero() || betaFirst.ObservedAt.IsZero() {
		t.Errorf("initial sync replies = %+v/%+v, want observed times", alphaFirst, betaFirst)
	}

	alphaCfg := f.Config(wi445Alpha)
	betaCfg := f.Config(wi445Beta)
	if alphaCfg.MaxTargets != 64 || alphaCfg.TrainCapacity != 8 || alphaCfg.MaxConcurrentJobs != nil {
		t.Errorf("alpha config = %+v, want global defaults", alphaCfg)
	}
	if betaCfg.MaxTargets != 9 || betaCfg.TrainCapacity != 3 || betaCfg.MaxConcurrentJobs == nil || *betaCfg.MaxConcurrentJobs != 3 {
		t.Errorf("beta config = %+v, want override max-targets 9 capacity 3 max-concurrent-jobs 3", betaCfg)
	}
	if betaCfg.PollInterval == alphaCfg.PollInterval || betaCfg.FailureTimeout == alphaCfg.FailureTimeout ||
		betaCfg.HistoryRetention == alphaCfg.HistoryRetention || betaCfg.EventRetention == alphaCfg.EventRetention {
		t.Errorf("beta config durations %+v match alpha %+v, want distinct overrides", betaCfg, alphaCfg)
	}
	for _, item := range []struct {
		project string
		cfg     train.ConfigResponse
	}{
		{wi445Alpha, alphaCfg},
		{wi445Beta, betaCfg},
	} {
		if item.cfg.DefaultTarget != "main" {
			t.Errorf("%s config default_target = %q, want main", item.project, item.cfg.DefaultTarget)
		}
		if len(item.cfg.Targets) != 1 || item.cfg.Targets[0].Name != "main" || item.cfg.Targets[0].Source != "configured" {
			t.Errorf("%s config targets = %+v, want only main configured", item.project, item.cfg.Targets)
		}
	}

	pausePath := trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Alpha)
	pauseRes := f.Request(http.MethodPost, pausePath, nil, map[string]any{
		"reason": "alpha hold", "requested_by": "tester-alpha",
	})
	if pauseRes.Status != http.StatusOK {
		t.Fatalf("pause alpha answered %d: %s", pauseRes.Status, pauseRes.Body)
	}
	var alphaPause train.PauseResponse
	pauseRes.DecodeJSON(t, &alphaPause)
	if alphaPause.State != "paused" || alphaPause.Reason != "alpha hold" {
		t.Errorf("pause alpha response = %+v, want paused alpha hold", alphaPause)
	}
	if st := f.Status(wi445Alpha, wi445Target); !st.Paused.Paused || st.Paused.Reason != "alpha hold" {
		t.Errorf("alpha paused after pause = %+v, want alpha hold", st.Paused)
	}
	if st := f.Status(wi445Beta, wi445Target); st.Paused.Paused || st.Paused.Reason != "" {
		t.Errorf("beta paused after alpha pause = %+v, want false", st.Paused)
	}

	pauseBetaRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Beta), nil, map[string]any{
		"reason": "beta hold", "requested_by": "tester-beta",
	})
	if pauseBetaRes.Status != http.StatusOK {
		t.Fatalf("pause beta answered %d: %s", pauseBetaRes.Status, pauseBetaRes.Body)
	}
	if st := f.Status(wi445Alpha, wi445Target); !st.Paused.Paused || st.Paused.Reason != "alpha hold" {
		t.Errorf("alpha paused after beta pause = %+v, want alpha hold", st.Paused)
	}
	if st := f.Status(wi445Beta, wi445Target); !st.Paused.Paused || st.Paused.Reason != "beta hold" {
		t.Errorf("beta paused after beta pause = %+v, want beta hold", st.Paused)
	}

	eventReasons := func(events []train.Event, typ string) []string {
		var reasons []string
		for _, event := range events {
			if event.Type == typ {
				reasons = append(reasons, event.Reason)
			}
		}
		return reasons
	}
	alphaEvents := f.Events(wi445Alpha, wi445Target, 0, 1000).Events
	betaEvents := f.Events(wi445Beta, wi445Target, 0, 1000).Events
	if got := eventReasons(alphaEvents, "target_paused"); !slices.Equal(got, []string{"alpha hold"}) {
		t.Errorf("alpha paused event reasons = %v, want [alpha hold]", got)
	}
	if got := eventReasons(betaEvents, "target_paused"); !slices.Equal(got, []string{"beta hold"}) {
		t.Errorf("beta paused event reasons = %v, want [beta hold]", got)
	}
	if got := eventReasons(alphaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("alpha resumed event reasons before resume = %v, want none", got)
	}
	if got := eventReasons(betaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("beta resumed event reasons before resume = %v, want none", got)
	}
	alphaIDs := map[int64]bool{}
	for _, event := range alphaEvents {
		alphaIDs[event.ID] = true
		if event.Target != "main" {
			t.Errorf("alpha event target = %q, want main", event.Target)
		}
		if event.RequestedBy == "tester-beta" || event.Reason == "beta hold" {
			t.Errorf("alpha events leak beta state: %+v", event)
		}
	}
	for _, event := range betaEvents {
		if alphaIDs[event.ID] {
			t.Errorf("beta event id %d also appears in alpha events", event.ID)
		}
		if event.Target != "main" {
			t.Errorf("beta event target = %q, want main", event.Target)
		}
		if event.RequestedBy == "tester-alpha" || event.Reason == "alpha hold" {
			t.Errorf("beta events leak alpha state: %+v", event)
		}
	}

	resumeAlphaRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/resume", wi445Alpha), nil, map[string]any{
		"reason": "alpha go", "requested_by": "tester-alpha",
	})
	if resumeAlphaRes.Status != http.StatusOK {
		t.Fatalf("resume alpha answered %d: %s", resumeAlphaRes.Status, resumeAlphaRes.Body)
	}
	var alphaResume train.ResumeResponse
	resumeAlphaRes.DecodeJSON(t, &alphaResume)
	if alphaResume.State != "running" {
		t.Errorf("resume alpha state = %q, want running", alphaResume.State)
	}
	if st := f.Status(wi445Alpha, wi445Target); st.Paused.Paused || st.Paused.Reason != "" {
		t.Errorf("alpha paused after resume = %+v, want false", st.Paused)
	}
	if st := f.Status(wi445Beta, wi445Target); !st.Paused.Paused || st.Paused.Reason != "beta hold" {
		t.Errorf("beta paused after alpha resume = %+v, want beta hold", st.Paused)
	}
	alphaEvents = f.Events(wi445Alpha, wi445Target, 0, 1000).Events
	betaEvents = f.Events(wi445Beta, wi445Target, 0, 1000).Events
	if got := eventReasons(alphaEvents, "target_paused"); !slices.Equal(got, []string{"alpha hold"}) {
		t.Errorf("alpha paused event reasons after resume = %v, want [alpha hold]", got)
	}
	if got := eventReasons(alphaEvents, "target_resumed"); !slices.Equal(got, []string{"alpha go"}) {
		t.Errorf("alpha resumed event reasons = %v, want [alpha go]", got)
	}
	if got := eventReasons(betaEvents, "target_paused"); !slices.Equal(got, []string{"beta hold"}) {
		t.Errorf("beta paused event reasons after alpha resume = %v, want [beta hold]", got)
	}
	if got := eventReasons(betaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("beta resumed event reasons after alpha resume = %v, want none", got)
	}

	resumeBetaRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/resume", wi445Beta), nil, map[string]any{
		"reason": "beta go", "requested_by": "tester-beta",
	})
	if resumeBetaRes.Status != http.StatusOK {
		t.Fatalf("resume beta answered %d: %s", resumeBetaRes.Status, resumeBetaRes.Body)
	}
	if st := f.Status(wi445Beta, wi445Target); st.Paused.Paused || st.Paused.Reason != "" {
		t.Errorf("beta paused after resume = %+v, want false", st.Paused)
	}
	if got := eventReasons(f.Events(wi445Beta, wi445Target, 0, 1000).Events, "target_resumed"); !slices.Equal(got, []string{"beta go"}) {
		t.Errorf("beta resumed event reasons = %v, want [beta go]", got)
	}

	submit := func(t *testing.T, project, branch, head, base, tag, requestedBy string) train.SubmitResponse {
		t.Helper()
		res := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/submit", project), nil, map[string]any{
			"target": wi445Target, "branch": branch, "head": head, "base": base, "tag": tag, "requested_by": requestedBy,
		})
		if res.Status != http.StatusOK {
			t.Fatalf("submit %s %s answered %d: %s", project, branch, res.Status, res.Body)
		}
		var out train.SubmitResponse
		res.DecodeJSON(t, &out)
		return out
	}
	alphaSubmitted := submit(t, wi445Alpha, sharedBranch, alphaHead, alphaBase, sharedTag, "alpha-dev")
	betaSubmitted := submit(t, wi445Beta, sharedBranch, betaHead, betaBase, sharedTag, "beta-dev")
	if alphaSubmitted.SegmentID == betaSubmitted.SegmentID {
		t.Fatalf("alpha and beta share segment id %d", alphaSubmitted.SegmentID)
	}
	if alphaSubmitted.Position != 1 || betaSubmitted.Position != 1 {
		t.Errorf("submit positions = %d/%d, want 1/1 in each project", alphaSubmitted.Position, betaSubmitted.Position)
	}
	if alphaSubmitted.State != "accepted" || betaSubmitted.State != "accepted" {
		t.Errorf("submit states = %q/%q, want accepted/accepted", alphaSubmitted.State, betaSubmitted.State)
	}

	alphaStatus := f.Status(wi445Alpha, wi445Target)
	betaStatus := f.Status(wi445Beta, wi445Target)
	if alphaStatus.TargetHead != alphaBase || alphaStatus.NextBase != alphaHead || len(alphaStatus.Segments) != 1 ||
		alphaStatus.Segments[0].SegmentID != alphaSubmitted.SegmentID || alphaStatus.Segments[0].RequestedBy != "alpha-dev" {
		t.Errorf("alpha status after submit = %+v, want only alpha segment %d", alphaStatus, alphaSubmitted.SegmentID)
	}
	if betaStatus.TargetHead != betaBase || betaStatus.NextBase != betaHead || len(betaStatus.Segments) != 1 ||
		betaStatus.Segments[0].SegmentID != betaSubmitted.SegmentID || betaStatus.Segments[0].RequestedBy != "beta-dev" {
		t.Errorf("beta status after submit = %+v, want only beta segment %d", betaStatus, betaSubmitted.SegmentID)
	}
	wi445AssertEventsOnly(t, f.Events(wi445Alpha, wi445Target, 0, 1000).Events, alphaSubmitted.SegmentID, betaSubmitted.SegmentID)
	wi445AssertEventsOnly(t, f.Events(wi445Beta, wi445Target, 0, 1000).Events, betaSubmitted.SegmentID, alphaSubmitted.SegmentID)

	missingPausePath := "/api/v1/trains/targets/main/pause"
	missingResumePath := "/api/v1/trains/targets/main/resume"
	pauseBody := map[string]any{"reason": "scope check", "requested_by": "operator-445"}
	wi445RequireAppProblem(t, f.Request(http.MethodPost, missingPausePath, nil, pauseBody), apperr.InvalidArgument)
	wi445RequireAppProblem(t, f.Request(http.MethodPost, trainFixtureProjectPath(missingPausePath, "acme/unknown"), nil, pauseBody), apperr.NotFound)
	wi445RequireAppProblem(t, f.Request(http.MethodPost, missingResumePath, nil, pauseBody), apperr.InvalidArgument)
	wi445RequireAppProblem(t, f.Request(http.MethodPost, trainFixtureProjectPath(missingResumePath, "acme/unknown"), nil, pauseBody), apperr.NotFound)
	wi445RequireAppProblem(t, f.Request(http.MethodPost, trainFixtureProjectPath(missingPausePath, wi445Alpha), nil, map[string]any{
		"reason": "scope check", "requested_by": "",
	}), apperr.InvalidArgument)
	if st := f.Status(wi445Alpha, wi445Target); st.Paused.Paused {
		t.Errorf("alpha paused by invalid pause request: %+v", st.Paused)
	}

	crossCancel := f.Request(http.MethodPost, trainFixtureProjectPath(fmt.Sprintf("/api/v1/trains/segments/%d/cancel", betaSubmitted.SegmentID), wi445Alpha), nil, map[string]any{
		"reason": "cross project cancel", "requested_by": "alpha-dev",
	})
	wi445RequireAppProblem(t, crossCancel, apperr.NotFound)
	if alphaAfter := f.Status(wi445Alpha, wi445Target); len(alphaAfter.Segments) != 1 || alphaAfter.Segments[0].SegmentID != alphaSubmitted.SegmentID || alphaAfter.Segments[0].State == "voided" {
		t.Errorf("alpha status after cross-project cancel = %+v, want alpha segment open", alphaAfter)
	}
	if betaAfter := f.Status(wi445Beta, wi445Target); len(betaAfter.Segments) != 1 || betaAfter.Segments[0].SegmentID != betaSubmitted.SegmentID || betaAfter.Segments[0].State == "voided" {
		t.Errorf("beta status after cross-project cancel = %+v, want beta segment open", betaAfter)
	}

	f.SyncTrain(wi445Alpha, wi445Target)
	f.SyncTrain(wi445Beta, wi445Target)
	alphaChecking := wi445WaitChecking(t, f, wi445Alpha, alphaSubmitted.SegmentID)
	betaChecking := wi445WaitChecking(t, f, wi445Beta, betaSubmitted.SegmentID)
	if alphaChecking.CheckPR == nil || betaChecking.CheckPR == nil {
		t.Fatalf("check PRs missing: alpha=%v beta=%v", alphaChecking.CheckPR, betaChecking.CheckPR)
	}

	f.GitHub().SetChecks(wi445Alpha, alphaHead, fakegithub.CheckRun{ID: 9445102, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9445501})
	f.GitHub().SetChecks(wi445Beta, betaHead, fakegithub.CheckRun{ID: 9445202, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9445502})
	betaPatchesBeforeAlphaLand := wi445RequestCount(f, http.MethodPatch, "/repos/"+wi445Beta+"/git/refs/heads/"+wi445Target)
	f.SyncTrain(wi445Alpha, wi445Target)
	wi445WaitSegmentState(t, f, wi445Alpha, alphaSubmitted.SegmentID, "landed")
	if got := wi445RequestCount(f, http.MethodPatch, "/repos/"+wi445Beta+"/git/refs/heads/"+wi445Target); got != betaPatchesBeforeAlphaLand {
		t.Errorf("beta main patch requests changed from %d to %d while landing alpha", betaPatchesBeforeAlphaLand, got)
	}
	if head, ok := alphaRepo.RemoteHead(wi445Target); !ok || head != alphaHead {
		t.Errorf("alpha remote main = %s (ok=%v), want alpha head %s", head, ok, alphaHead)
	}
	if head, ok := betaRepo.RemoteHead(wi445Target); !ok || head != betaBase {
		t.Errorf("beta remote main after alpha landing = %s (ok=%v), want untouched base %s", head, ok, betaBase)
	}
	if head, ok := betaRepo.RemoteHead(sharedBranch); !ok || head != betaHead {
		t.Errorf("beta shared branch after alpha landing = %s (ok=%v), want %s", head, ok, betaHead)
	}
	if head, ok := alphaRepo.RemoteHead(sharedBranch); ok {
		t.Errorf("alpha shared branch still exists at %s after landing", head)
	}
	if betaStatus := f.Status(wi445Beta, wi445Target); len(betaStatus.Segments) != 1 || betaStatus.Segments[0].SegmentID != betaSubmitted.SegmentID || betaStatus.Segments[0].State != "checking" {
		t.Errorf("beta status after alpha landing = %+v, want beta segment still checking", betaStatus)
	}
	if betaEvent := wi445FindEvents(f.Events(wi445Beta, wi445Target, 0, 1000).Events, "segment_landed"); len(betaEvent) != 0 {
		t.Errorf("beta has landed events after alpha landing: %+v", betaEvent)
	}
	for number, pull := range f.GitHub().PullRequests(wi445Beta) {
		if pull.State != "open" {
			t.Errorf("beta fake pull %d state = %q before beta landing, want open", number, pull.State)
		}
	}

	f.SyncTrain(wi445Beta, wi445Target)
	wi445WaitSegmentState(t, f, wi445Beta, betaSubmitted.SegmentID, "landed")
	if head, ok := betaRepo.RemoteHead(wi445Target); !ok || head != betaHead {
		t.Errorf("beta remote main = %s (ok=%v), want beta head %s", head, ok, betaHead)
	}
	if head, ok := alphaRepo.RemoteHead(wi445Target); !ok || head != alphaHead {
		t.Errorf("alpha remote main after beta landing = %s (ok=%v), want unchanged alpha head %s", head, ok, alphaHead)
	}
	if head, ok := betaRepo.RemoteHead(sharedBranch); ok {
		t.Errorf("beta shared branch still exists at %s after landing", head)
	}
	for _, project := range []string{wi445Alpha, wi445Beta} {
		for number, pull := range f.GitHub().PullRequests(project) {
			if pull.State != "closed" {
				t.Errorf("%s fake pull %d state = %q, want closed", project, number, pull.State)
			}
		}
		if got := wi445RequestCount(f, http.MethodDelete, "/repos/"+project+"/git/refs/heads/"+sharedBranch); got < 1 {
			t.Errorf("%s branch delete requests = %d, want at least 1", project, got)
		}
	}

	alphaFinal := f.Status(wi445Alpha, wi445Target)
	betaFinal := f.Status(wi445Beta, wi445Target)
	if alphaFinal.TargetHead != alphaHead || len(alphaFinal.Segments) != 0 {
		t.Errorf("alpha final status = %+v, want head %s and empty queue", alphaFinal, alphaHead)
	}
	if betaFinal.TargetHead != betaHead || len(betaFinal.Segments) != 0 {
		t.Errorf("beta final status = %+v, want head %s and empty queue", betaFinal, betaHead)
	}
	alphaEvents = f.Events(wi445Alpha, wi445Target, 0, 1000).Events
	betaEvents = f.Events(wi445Beta, wi445Target, 0, 1000).Events
	wi445AssertEventsOnly(t, alphaEvents, alphaSubmitted.SegmentID, betaSubmitted.SegmentID)
	wi445AssertEventsOnly(t, betaEvents, betaSubmitted.SegmentID, alphaSubmitted.SegmentID)
	if landed := wi445FindEvents(alphaEvents, "segment_landed"); len(landed) != 1 || landed[0].SegmentID != alphaSubmitted.SegmentID || landed[0].Head != alphaHead {
		t.Errorf("alpha landed events = %+v, want one for %d head %s", landed, alphaSubmitted.SegmentID, alphaHead)
	}
	if landed := wi445FindEvents(betaEvents, "segment_landed"); len(landed) != 1 || landed[0].SegmentID != betaSubmitted.SegmentID || landed[0].Head != betaHead {
		t.Errorf("beta landed events = %+v, want one for %d head %s", landed, betaSubmitted.SegmentID, betaHead)
	}
	alphaReport := f.Request(http.MethodGet, trainFixtureProjectPath("/api/v1/trains/targets/main/report", wi445Alpha), nil, nil)
	betaReport := f.Request(http.MethodGet, trainFixtureProjectPath("/api/v1/trains/targets/main/report", wi445Beta), nil, nil)
	for _, item := range []struct {
		project string
		res     trainFixtureResponse
		ownID   int64
		otherID int64
	}{
		{wi445Alpha, alphaReport, alphaSubmitted.SegmentID, betaSubmitted.SegmentID},
		{wi445Beta, betaReport, betaSubmitted.SegmentID, alphaSubmitted.SegmentID},
	} {
		if item.res.Status != http.StatusOK {
			t.Fatalf("%s report answered %d: %s", item.project, item.res.Status, item.res.Body)
		}
		var report train.ReportResponse
		item.res.DecodeJSON(t, &report)
		if len(report.Landed) != 1 || report.Landed[0].SegmentID != item.ownID {
			t.Errorf("%s report landed = %+v, want only segment %d", item.project, report.Landed, item.ownID)
		}
		for _, landed := range report.Landed {
			if landed.SegmentID == item.otherID {
				t.Errorf("%s report leaked other project segment %d", item.project, item.otherID)
			}
		}
	}

	f.AssertNoCredentialLeak(alphaReport.Body, betaReport.Body)
	f.Stop()
	f.AssertCloneClean(wi445Alpha)
	f.AssertCloneClean(wi445Beta)
}

func wi445AssertMigrateSuccess(t *testing.T, res exitResult, what string) {
	t.Helper()
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("%s exited %s, want exit code 0; stderr:\n%s", what, exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stdout != "" {
		t.Errorf("%s stdout = %q, want empty", what, res.Stdout)
	}
	assertServeStderrAllowed(t, res.Stderr)
}

func wi445HostConfig(t *testing.T, config string) string {
	t.Helper()
	at := strings.Index(config, "\ntrain:\n")
	if at < 0 {
		t.Fatalf("generated config has no train section:\n%s", config)
	}
	return config[:at] + "\n"
}

func wi445WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func wi445ReplaceOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if count := strings.Count(text, old); count != 1 {
		t.Fatalf("content contains %q %d times, want 1:\n%s", old, count, text)
	}
	return strings.Replace(text, old, replacement, 1)
}

func wi445RemoveLine(t *testing.T, text, line string) string {
	t.Helper()
	return wi445ReplaceOnce(t, text, line, "")
}

func wi445AddHostBackupKeep(t *testing.T, f *trainFixture, value string) {
	t.Helper()
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config %s: %v", f.configPath, err)
	}
	line := "  data-dir: " + strconv.Quote(f.dataDir)
	updated := wi445ReplaceOnce(t, string(data), line+"\n", line+"\n  backup-keep: "+value+"\n")
	wi445WriteFile(t, f.configPath, updated)
}

func wi445AppendConfig(t *testing.T, f *trainFixture, extra string) {
	t.Helper()
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config %s: %v", f.configPath, err)
	}
	wi445WriteFile(t, f.configPath, string(data)+extra)
}

func wi445AssertNoDurableState(t *testing.T, dataDir string) {
	t.Helper()
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "schema.fingerprint", "backups", "logs"} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("failed startup left %s in data dir %s: %v", name, dataDir, err)
		}
	}
	entries, err := os.ReadDir(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read data dir %s: %v", dataDir, err)
	}
	for _, entry := range entries {
		if entry.Name() != "devflow.lock" {
			t.Errorf("failed startup left unexpected data dir entry %q", entry.Name())
		}
	}
}

func wi445AssertMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Errorf("stat %s: %v", path, err)
		return
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

func wi445AssertNoManagedPaths(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch entry.Name() {
		case ".mcp.json", ".merge-train":
			t.Errorf("unexpected managed path %s", path)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("walk %s: %v", root, err)
	}
}

type wi445TreeValue struct {
	kind string
	mode fs.FileMode
	body string
}

func wi445TreeSnapshot(t *testing.T, root string) map[string]wi445TreeValue {
	t.Helper()
	out := map[string]wi445TreeValue{}
	if root == "" {
		return out
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		value := wi445TreeValue{kind: "file", mode: info.Mode().Perm()}
		if entry.IsDir() {
			value.kind = "dir"
		} else {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			value.body = string(data)
		}
		out[rel] = value
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot tree %s: %v", root, err)
	}
	return out
}

func wi445SnapshotsEqual(a, b map[string]wi445TreeValue) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		other, ok := b[key]
		if !ok || other != value {
			return false
		}
	}
	return true
}

func wi445HeadsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}

func wi445BackupNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read backup dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func wi445InitSQLite(t *testing.T, path string, statements ...string) {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: path}).String() + "?_pragma=busy_timeout(5000)&_timezone=UTC"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", path, err)
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatalf("execute %q on %s: %v", statement, path, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite %s: %v", path, err)
	}
}

func wi445OpenReadOnlyDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		t.Fatalf("open read-only sqlite %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func wi445QueryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func wi445QueryString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var value string
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func wi445RequireAppProblem(t *testing.T, res trainFixtureResponse, wantCode apperr.Code) {
	t.Helper()
	wantStatus := apperr.Status(wantCode)
	if res.Status != wantStatus {
		t.Fatalf("problem status = %d body=%s, want %d for code %s", res.Status, res.Body, wantStatus, wantCode)
	}
	if !apperr.IsProblemMediaType(res.Header.Get("Content-Type")) {
		t.Fatalf("problem Content-Type = %q, want %s; body=%s", res.Header.Get("Content-Type"), apperr.MediaType, res.Body)
	}
	doc, ok := apperr.DecodeDocument(res.Body)
	if !ok {
		t.Fatalf("problem body is not a problem document: %s", res.Body)
	}
	if !apperr.InNamespace(doc.Type) {
		t.Fatalf("problem type = %q, want urn:devflow namespace; body=%s", doc.Type, res.Body)
	}
	code, ok := apperr.FromType(doc.Type)
	if !ok || code != wantCode {
		t.Fatalf("problem type = %q (code %q ok=%v), want code %s; body=%s", doc.Type, code, ok, wantCode, res.Body)
	}
	if doc.Status != res.Status {
		t.Errorf("problem status member = %d, HTTP status = %d", doc.Status, res.Status)
	}
	if strings.TrimSpace(doc.Title) == "" {
		t.Errorf("problem title is empty; body=%s", res.Body)
	}
}

func wi445CreateBranch(t *testing.T, repo *sandbox.Repo, base, branch string, files map[string]string) string {
	t.Helper()
	clone := repo.Clone("wi445-" + strings.NewReplacer("/", "-", "~", "-").Replace(branch))
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("create branch %s from %s: %v", branch, base, err)
	}
	head := repo.Commit(clone, files)
	repo.Push(clone, branch)
	return head
}

func wi445WaitChecking(t *testing.T, f *trainFixture, project string, id int64) train.SegmentStatus {
	t.Helper()
	f.WaitFor(fmt.Sprintf("%s segment %d checking", project, id), func() bool {
		status := f.Status(project, wi445Target)
		for _, segment := range status.Segments {
			if segment.SegmentID == id {
				return segment.State == "checking" && segment.CheckPR != nil
			}
		}
		return false
	})
	status := f.Status(project, wi445Target)
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("%s segment %d not present after reaching checking", project, id)
	return train.SegmentStatus{}
}

func wi445WaitSegmentState(t *testing.T, f *trainFixture, project string, id int64, want string) {
	t.Helper()
	f.WaitSegment(project, id, "state "+want, func(segment train.SegmentResponse) bool {
		return segment.State == want
	})
}

func wi445AssertEventsOnly(t *testing.T, events []train.Event, ownID, otherID int64) {
	t.Helper()
	for _, event := range events {
		if event.SegmentID == otherID {
			t.Errorf("events contain other project segment %d: %+v", otherID, event)
		}
		if event.SegmentID != 0 && event.SegmentID != ownID {
			t.Errorf("event references unexpected segment %d, want only %d: %+v", event.SegmentID, ownID, event)
		}
	}
}

func wi445FindEvents(events []train.Event, typ string) []train.Event {
	out := make([]train.Event, 0)
	for _, event := range events {
		if event.Type == typ {
			out = append(out, event)
		}
	}
	return out
}

func wi445RequestCount(f *trainFixture, method, path string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}
