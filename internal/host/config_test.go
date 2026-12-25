package host_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
)

func configTestQuote(value string) string { return strconv.Quote(value) }

func configTestWriteFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create directory for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func configTestRules(t *testing.T, dir string) string {
	t.Helper()
	return configTestWriteFile(t, filepath.Join(dir, "rules.yaml"), "version: 1\n")
}

func configTestAssertError(t *testing.T, err error, filePath string, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want a failure naming %s", filePath)
	}
	message := err.Error()
	if !strings.Contains(message, filePath) {
		t.Errorf("error %q does not name the file %q", message, filePath)
	}
	for _, want := range wants {
		if !strings.Contains(message, want) {
			t.Errorf("error %q does not contain %q", message, want)
		}
	}
}

func configTestTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel != "." {
			entries = append(entries, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(entries)
	return entries
}

// TestConfigDefaultsOnlyRules checks that a file naming only the rules file
// yields every default the host design lists and creates no data directory.
func TestConfigDefaultsOnlyRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules)))

	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := host.Config{
		Path:         configPath,
		DataDir:      filepath.Join(home, ".local", "share", "devflow"),
		LogLevel:     "info",
		Address:      "127.0.0.1:40700",
		WriteTimeout: 5 * time.Minute,
		Drain:        10 * time.Second,
		BackupKeep:   5,
	}
	want.External.PollInterval = time.Minute
	want.External.GitHubAPI = "https://api.github.com"
	want.Reconcile.Rules = rules
	want.Reconcile.Interval = time.Minute
	want.Reconcile.Grace = 20 * time.Minute
	want.Notify.Retention = 720 * time.Hour
	want.Session.OfflineAfter = 30 * time.Minute
	want.Telemetry.Retention = 2160 * time.Hour
	want.Observe.Enabled = true
	want.Observe.PageSize = 200
	want.Observe.ReportWindow = 24 * time.Hour
	want.Observe.MetricsTimeout = 2 * time.Second
	want.Peers.Enabled = true
	want.TrainEnabled = true
	if got != want {
		t.Errorf("LoadConfig = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(got.DataDir); !os.IsNotExist(err) {
		t.Errorf("LoadConfig created data directory %s: %v", got.DataDir, err)
	}
}

// TestConfigTelemetryRetentionMinimum checks that exactly 24h is accepted and
// values below it are rejected with the design's 24h wording.
func TestConfigTelemetryRetentionMinimum(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: 24h\n", configTestQuote(rules)))
	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig with 24h retention: %v", err)
	}
	if got.Telemetry.Retention != 24*time.Hour {
		t.Errorf("telemetry retention = %s, want 24h", got.Telemetry.Retention)
	}

	for _, value := range []string{"23h59m59s", "23h", "0s", "-1h"} {
		t.Run(value, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "invalid.yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: %s\n", configTestQuote(rules), value))
			_, err := host.LoadConfig(path)
			if err == nil {
				t.Fatalf("LoadConfig accepted telemetry retention %s", value)
			}
			message := err.Error()
			if !strings.Contains(message, "telemetry.retention") || !strings.Contains(message, "at least 24h") {
				t.Errorf("error %q does not name telemetry.retention and 24h", message)
			}
			if strings.Contains(message, "24h0m0s") {
				t.Errorf("error %q spells the minimum as 24h0m0s", message)
			}
		})
	}
}

// TestConfigEveryKeyTakesEffect checks that writing every key replaces its
// default and appears in the returned Config.
func TestConfigEveryKeyTakesEffect(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	dataDir := filepath.Join(t.TempDir(), "data")
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`host:
  data-dir: %s
  backup-keep: 7
external:
  poll-interval: 5m
  github-api: http://127.0.0.1:9000
reconcile:
  rules: %s
  interval: 2m
  grace: 25m
notify:
  retention: 48h
session:
  offline-after: 45m
telemetry:
  retention: 30h
observe:
  enabled: true
  page-size: 500
  report-window: 48h
  metrics: true
  metrics-timeout: 5s
peers:
  enabled: false
http:
  listeners:
    main:
      address: 127.0.0.1:40800
      write-timeout: 30s
      drain-timeout: 15s
log:
  level: debug
`, configTestQuote(dataDir), configTestQuote(rules)))

	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := host.Config{
		Path:         configPath,
		DataDir:      dataDir,
		LogLevel:     "debug",
		Address:      "127.0.0.1:40800",
		WriteTimeout: 30 * time.Second,
		Drain:        15 * time.Second,
		BackupKeep:   7,
	}
	want.External.PollInterval = 5 * time.Minute
	want.External.GitHubAPI = "http://127.0.0.1:9000"
	want.Reconcile.Rules = rules
	want.Reconcile.Interval = 2 * time.Minute
	want.Reconcile.Grace = 25 * time.Minute
	want.Notify.Retention = 48 * time.Hour
	want.Session.OfflineAfter = 45 * time.Minute
	want.Telemetry.Retention = 30 * time.Hour
	want.Observe.Enabled = true
	want.Observe.PageSize = 500
	want.Observe.ReportWindow = 48 * time.Hour
	want.Observe.Metrics = true
	want.Observe.MetricsTimeout = 5 * time.Second
	want.Peers.Enabled = false
	want.TrainEnabled = true
	if got != want {
		t.Errorf("LoadConfig = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Errorf("LoadConfig created data directory %s: %v", dataDir, err)
	}
}

// TestConfigSessionOfflineAfter checks the offline limit: the default, a value
// above the minimum, and the rejection of a value of 10m or less or one that
// is not a duration.
func TestConfigSessionOfflineAfter(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	load := func(t *testing.T, section string) (host.Config, error) {
		t.Helper()
		path := configTestWriteFile(t, filepath.Join(dir, "session.yaml"),
			fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), section))
		got, err := host.LoadConfig(path)
		if err != nil {
			configTestAssertError(t, err, path)
		}
		return got, err
	}

	t.Run("default", func(t *testing.T) {
		got, err := load(t, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if got.Session.OfflineAfter != 30*time.Minute {
			t.Errorf("session offline limit = %s, want 30m", got.Session.OfflineAfter)
		}
	})
	for _, value := range []string{"45m", "10m1s", "24h"} {
		t.Run("accepts "+value, func(t *testing.T) {
			got, err := load(t, "session:\n  offline-after: "+value+"\n")
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			want, _ := time.ParseDuration(value)
			if got.Session.OfflineAfter != want {
				t.Errorf("session offline limit = %s, want %s", got.Session.OfflineAfter, want)
			}
		})
	}
	for _, value := range []string{"10m", "9m59s", "1m", "0s", "-45m"} {
		t.Run("rejects "+value, func(t *testing.T) {
			_, err := load(t, "session:\n  offline-after: "+value+"\n")
			if err == nil {
				t.Fatalf("LoadConfig accepted session.offline-after %s", value)
			}
			for _, want := range []string{"session.offline-after", value, "greater than 10m"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
	for _, value := range []string{`"45"`, "abc", "30d"} {
		t.Run("rejects format "+value, func(t *testing.T) {
			_, err := load(t, "session:\n  offline-after: "+value+"\n")
			if err == nil {
				t.Fatalf("LoadConfig accepted session.offline-after %s", value)
			}
			if !strings.Contains(err.Error(), "session.offline-after") {
				t.Errorf("error %q does not name session.offline-after", err)
			}
		})
	}
}

// TestConfigHomePaths checks that leading ~/ expands for both the data
// directory and the rules path.
func TestConfigHomePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rules := configTestWriteFile(t, filepath.Join(home, "rules.yaml"), "version: 1\n")
	dir := t.TempDir()
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		"host:\n  data-dir: ~/data\nreconcile:\n  rules: ~/rules.yaml\n")
	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if want := filepath.Join(home, "data"); got.DataDir != want {
		t.Errorf("DataDir = %q, want %q", got.DataDir, want)
	}
	if got.Reconcile.Rules != rules {
		t.Errorf("Reconcile.Rules = %q, want %q", got.Reconcile.Rules, rules)
	}
}

// TestConfigDottedKeys checks that dotted keys at the top level are read the
// same way as their nested form.
func TestConfigDottedKeys(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	dataDir := filepath.Join(t.TempDir(), "data")
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`reconcile.rules: %s
reconcile.interval: 3m
external.poll-interval: 4m
host.data-dir: %s
log.level: warn
`, configTestQuote(rules), configTestQuote(dataDir)))

	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got.Reconcile.Rules != rules || got.Reconcile.Interval != 3*time.Minute ||
		got.External.PollInterval != 4*time.Minute || got.DataDir != dataDir || got.LogLevel != "warn" {
		t.Errorf("LoadConfig with dotted keys = %+v", got)
	}
}

// TestConfigNullValues checks that null leaves act as if not written and that a
// null required rules key is reported as missing.
func TestConfigNullValues(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`host:
  data-dir: null
  backup-keep: null
external:
  poll-interval: null
  github-api: null
reconcile:
  rules: %s
  interval: null
  grace: null
notify:
  retention: null
session:
  offline-after: null
telemetry:
  retention: null
observe:
  enabled: null
  page-size: null
  report-window: null
  metrics: null
  metrics-timeout: null
peers:
  enabled: null
http:
  listeners: null
log:
  level: null
`, configTestQuote(rules)))

	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := host.Config{
		Path:         configPath,
		DataDir:      filepath.Join(home, ".local", "share", "devflow"),
		LogLevel:     "info",
		Address:      "127.0.0.1:40700",
		WriteTimeout: 5 * time.Minute,
		Drain:        10 * time.Second,
		BackupKeep:   5,
	}
	want.External.PollInterval = time.Minute
	want.External.GitHubAPI = "https://api.github.com"
	want.Reconcile.Rules = rules
	want.Reconcile.Interval = time.Minute
	want.Reconcile.Grace = 20 * time.Minute
	want.Notify.Retention = 720 * time.Hour
	want.Session.OfflineAfter = 30 * time.Minute
	want.Telemetry.Retention = 2160 * time.Hour
	want.Observe.Enabled = true
	want.Observe.PageSize = 200
	want.Observe.ReportWindow = 24 * time.Hour
	want.Observe.MetricsTimeout = 2 * time.Second
	want.Peers.Enabled = true
	want.TrainEnabled = true
	if got != want {
		t.Errorf("LoadConfig with nulls = %+v, want %+v", got, want)
	}

	nullRulesPath := configTestWriteFile(t, filepath.Join(dir, "null-rules.yaml"),
		"reconcile:\n  rules: null\n")
	_, err = host.LoadConfig(nullRulesPath)
	configTestAssertError(t, err, nullRulesPath, "reconcile.rules", "missing")
}

// TestConfigInvalidCases checks that each invalid value is rejected with an
// error naming the file, key, current value and requirement.
func TestConfigInvalidCases(t *testing.T) {
	type invalidCase struct {
		name    string
		content func(t *testing.T, dir, rules string) string
		wants   []string
		forbid  []string
	}
	cases := []invalidCase{
		{
			name: "missing listener address",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "missing"},
		},
		{
			name: "missing write timeout",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.write-timeout", "missing"},
		},
		{
			name: "null write timeout",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: null, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.write-timeout", "missing"},
		},
		{
			name: "missing drain timeout",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: 5m}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.drain-timeout", "missing"},
		},
		{
			name: "write timeout zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: 0s, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.write-timeout", "0s", "greater than zero"},
		},
		{
			name: "write timeout negative",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: -5s, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.write-timeout", "-5s", "greater than zero"},
		},
		{
			name: "port zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:0', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.1:0", "1", "65535"},
		},
		{
			name: "port too large",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:65536', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.1:65536", "65535"},
		},
		{
			name: "empty listener host",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: ':40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", ":40700", "host"},
		},
		{
			name: "invalid listener host",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: 'bad host:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "bad host:40700", "host"},
		},
		{
			name: "listener address without port",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.1", "host:port"},
		},
		{
			name: "listener host with all-digit last label 999",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.256:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.256:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener host with short numeric last label",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.0.1:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.0.1:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener host with missing last octet",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener host with zero-padded octet",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.01:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.01:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener host numeric only",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '0:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "0:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener host not the local hostname",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: 'not-this-host.invalid:40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "not-this-host.invalid:40700", "IP address", "localhost", "local hostname"},
		},
		{
			name: "listener port with plus sign",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:+40700', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.address", "127.0.0.1:+40700", "1 to 65535"},
		},
		{
			name: "drain timeout zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: 5m, drain-timeout: 0s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.drain-timeout", "0s", "greater than zero"},
		},
		{
			name: "duration zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\n  interval: 0s\n", configTestQuote(rules))
			},
			wants: []string{"reconcile.interval", "0s", "greater than zero"},
		},
		{
			name: "duration negative",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\n  grace: -90s\n", configTestQuote(rules))
			},
			wants: []string{"reconcile.grace", "-90s", "greater than zero"},
		},
		{
			name: "duration without unit number",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  poll-interval: 60\n", configTestQuote(rules))
			},
			wants: []string{"external.poll-interval", "60", "5m"},
		},
		{
			name: "duration without unit string",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nnotify:\n  retention: \"10\"\n", configTestQuote(rules))
			},
			wants: []string{"notify.retention", "10", "5m"},
		},
		{
			name: "telemetry retention below minimum",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: 23h\n", configTestQuote(rules))
			},
			wants:  []string{"telemetry.retention", "23h", "at least 24h"},
			forbid: []string{"24h0m0s"},
		},
		{
			name: "telemetry retention zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: 0s\n", configTestQuote(rules))
			},
			wants:  []string{"telemetry.retention", "0s", "at least 24h"},
			forbid: []string{"24h0m0s"},
		},
		{
			name: "telemetry retention negative",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: -25h\n", configTestQuote(rules))
			},
			wants:  []string{"telemetry.retention", "-25h", "at least 24h"},
			forbid: []string{"24h0m0s"},
		},
		{
			name: "telemetry retention wrong type",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\ntelemetry:\n  retention: 24\n", configTestQuote(rules))
			},
			wants: []string{"telemetry.retention", "24", "5m"},
		},
		{
			name: "duration zero without unit",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\n  interval: 0\n", configTestQuote(rules))
			},
			wants: []string{"reconcile.interval", "0", "5m"},
		},
		{
			name: "relative data directory",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("host:\n  data-dir: relative/data\nreconcile:\n  rules: %s\n", configTestQuote(rules))
			},
			wants: []string{"host.data-dir", "relative/data", "absolute path"},
		},
		{
			name: "bare tilde data directory",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("host:\n  data-dir: '~'\nreconcile:\n  rules: %s\n", configTestQuote(rules))
			},
			wants: []string{"host.data-dir", `"~"`, "absolute path"},
		},
		{
			name: "empty data directory",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("host:\n  data-dir: \"\"\nreconcile:\n  rules: %s\n", configTestQuote(rules))
			},
			wants: []string{"host.data-dir", `""`, "absolute path"},
		},
		{
			name: "data directory wrong type",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("host:\n  data-dir: 123\nreconcile:\n  rules: %s\n", configTestQuote(rules))
			},
			wants: []string{"host.data-dir", "123", "wrong type"},
		},
		{
			name: "relative rules path",
			content: func(_ *testing.T, _, _ string) string {
				return "reconcile:\n  rules: rules.yaml\n"
			},
			wants: []string{"reconcile.rules", "rules.yaml", "absolute path"},
		},
		{
			name: "empty rules path",
			content: func(_ *testing.T, _, _ string) string {
				return "reconcile:\n  rules: \"\"\n"
			},
			wants: []string{"reconcile.rules", `""`, "absolute path"},
		},
		{
			name: "rules file missing",
			content: func(_ *testing.T, dir, _ string) string {
				missing := filepath.Join(dir, "missing.yaml")
				return fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(missing))
			},
			wants: []string{"reconcile.rules", "missing.yaml", "does not exist"},
		},
		{
			name: "rules path is directory",
			content: func(_ *testing.T, dir, _ string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(dir))
			},
			wants: []string{"reconcile.rules", "directory"},
		},
		{
			name: "invalid github api scheme",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: ftp://example.com\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "ftp://example.com", "http"},
		},
		{
			name: "invalid github api host",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://", "http"},
		},
		{
			name: "github api port zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://example.com:0/api\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://example.com:0/api", "1 to 65535"},
		},
		{
			name: "github api loopback port zero",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://127.0.0.1:0/api\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://127.0.0.1:0/api", "1 to 65535"},
		},
		{
			name: "github api port too large",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://example.com:99999/api\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://example.com:99999/api", "1 to 65535"},
		},
		{
			name: "github api userinfo",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://user:hunter2-secret@example.com/api\n", configTestQuote(rules))
			},
			wants:  []string{"external.github-api", "https://xxxxx@example.com/api", "user information"},
			forbid: []string{"hunter2-secret"},
		},
		{
			name: "github api host not allowed",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://ghe.example.test/api/v3\n", configTestQuote(rules))
			},
			wants:  []string{"external.github-api", "https://ghe.example.test/api/v3", "api.github.com", "https", "loopback address", "127.0.0.0/8", "::1", "localhost"},
			forbid: []string{},
		},
		{
			name: "github api http on github host",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: http://api.github.com\n", configTestQuote(rules))
			},
			wants:  []string{"external.github-api", "http://api.github.com", "https://api.github.com", "loopback address"},
			forbid: []string{},
		},
		{
			name: "github api query",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://example.com/api?token=abc\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://example.com/api?token=abc", "query"},
		},
		{
			name: "github api fragment",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: https://example.com/api#section\n", configTestQuote(rules))
			},
			wants: []string{"external.github-api", "https://example.com/api#section", "fragment"},
		},
		{
			name: "invalid log level",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nlog:\n  level: trace\n", configTestQuote(rules))
			},
			wants: []string{"log.level", "trace", "debug"},
		},
		{
			name: "unknown top-level key",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nunknown: 1\n", configTestQuote(rules))
			},
			wants: []string{"unknown", "1", "unknown key"},
		},
		{
			name: "unknown section key",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  extra: 1\n", configTestQuote(rules))
			},
			wants: []string{"http.extra", "1", "unknown key"},
		},
		{
			name: "unknown listener",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: 5m, drain-timeout: 10s}\n    other: {address: '127.0.0.1:40801', write-timeout: 5m, drain-timeout: 10s}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.other", "unknown listener", "main"},
		},
		{
			name: "unknown listener key",
			content: func(_ *testing.T, _, rules string) string {
				return fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: '127.0.0.1:40800', write-timeout: 5m, drain-timeout: 10s, extra: x}\n", configTestQuote(rules))
			},
			wants: []string{"http.listeners.main.extra", `"x"`, "unknown key"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			configPath := filepath.Join(dir, "config.yaml")
			configTestWriteFile(t, configPath, tc.content(t, dir, rules))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
			if err != nil {
				for _, forbidden := range tc.forbid {
					if strings.Contains(err.Error(), forbidden) {
						t.Errorf("error %q contains forbidden %q", err, forbidden)
					}
				}
			}
		})
	}
}

// TestConfigRulesSymlink checks that a rules symlink is followed: a link to a
// file is accepted and a link to a directory is rejected.
func TestConfigRulesSymlink(t *testing.T) {
	dir := t.TempDir()
	targetRules := configTestRules(t, dir)
	linkToFile := filepath.Join(dir, "rules-link.yaml")
	if err := os.Symlink(targetRules, linkToFile); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(linkToFile)))
	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig with symlink to file: %v", err)
	}
	if got.Reconcile.Rules != linkToFile {
		t.Errorf("Reconcile.Rules = %q, want %q", got.Reconcile.Rules, linkToFile)
	}

	targetDir := filepath.Join(dir, "target-dir")
	if mkdirErr := os.Mkdir(targetDir, 0o755); mkdirErr != nil {
		t.Fatalf("mkdir: %v", mkdirErr)
	}
	linkToDir := filepath.Join(dir, "rules-dir-link.yaml")
	if symlinkErr := os.Symlink(targetDir, linkToDir); symlinkErr != nil {
		t.Skipf("symlinks unavailable: %v", symlinkErr)
	}
	badPath := configTestWriteFile(t, filepath.Join(dir, "bad-config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(linkToDir)))
	_, err = host.LoadConfig(badPath)
	configTestAssertError(t, err, badPath, "reconcile.rules", linkToDir, "directory")
}

// TestConfigMultipleInvalidListed checks that all invalid host keys are listed
// together, each on its own line.
func TestConfigMultipleInvalidListed(t *testing.T) {
	dir := t.TempDir()
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), `host:
  data-dir: relative/data
external:
  poll-interval: 0s
  github-api: ftp://example.com
reconcile:
  interval: -1m
  grace: 0s
notify:
  retention: -1h
telemetry:
  retention: 12h
http:
  listeners:
    main:
      address: '127.0.0.1:0'
      write-timeout: 0s
      drain-timeout: 0s
log:
  level: trace
`)
	_, err := host.LoadConfig(configPath)
	configTestAssertError(t, err, configPath)
	lines := strings.Split(err.Error(), "\n")
	wantLines := []string{
		"host.data-dir:",
		"external.poll-interval:",
		"external.github-api:",
		"reconcile.rules:",
		"reconcile.interval:",
		"reconcile.grace:",
		"notify.retention:",
		"telemetry.retention:",
		"log.level:",
		"http.listeners.main.address:",
		"http.listeners.main.write-timeout:",
		"http.listeners.main.drain-timeout:",
	}
	if len(lines) != len(wantLines)+1 {
		t.Fatalf("error has %d lines, want %d:\n%s", len(lines), len(wantLines)+1, err)
	}
	for i, prefix := range wantLines {
		if !strings.HasPrefix(lines[i+1], prefix) {
			t.Errorf("line %d = %q, want prefix %q", i+1, lines[i+1], prefix)
		}
	}
	for _, want := range []string{
		"relative/data", "0s", "ftp://example.com",
		"-1m", "-1h", "12h", "127.0.0.1:0", "trace", "missing",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// TestConfigEnvironmentIgnored checks that the listed environment variables do
// not change values taken from the file or from the defaults.
func TestConfigEnvironmentIgnored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DEVFLOW_SESSION", "session-from-env")
	t.Setenv("RECONCILE_INTERVAL", "9m")
	t.Setenv("HTTP_LISTENERS", `{"main":{"address":"127.0.0.1:42222","write-timeout":"5m","drain-timeout":"10s"}}`)
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	fileDataDir := filepath.Join(t.TempDir(), "file-data")
	t.Setenv("HOST_DATA_DIR", filepath.Join(t.TempDir(), "env-data"))
	t.Setenv("DEVFLOW_HOST__DATA_DIR", filepath.Join(t.TempDir(), "env-derived-data"))
	t.Setenv("DEVFLOW_RECONCILE__INTERVAL", "13m")
	t.Setenv("DEVFLOW_HTTP__LISTENERS", `{"main":{"address":"127.0.0.1:43333","write-timeout":"7m","drain-timeout":"20s"}}`)

	fileConfig := configTestWriteFile(t, filepath.Join(dir, "file-config.yaml"), fmt.Sprintf(`host:
  data-dir: %s
reconcile:
  rules: %s
  interval: 7m
http:
  listeners:
    main: {address: '127.0.0.1:41111', write-timeout: 5m, drain-timeout: 10s}
`, configTestQuote(fileDataDir), configTestQuote(rules)))
	got, err := host.LoadConfig(fileConfig)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got.DataDir != fileDataDir {
		t.Errorf("DataDir = %q, want file value %q", got.DataDir, fileDataDir)
	}
	if got.Reconcile.Interval != 7*time.Minute {
		t.Errorf("Reconcile.Interval = %s, want file value 7m", got.Reconcile.Interval)
	}
	if got.Address != "127.0.0.1:41111" {
		t.Errorf("Address = %q, want file value 127.0.0.1:41111", got.Address)
	}

	minimalConfig := configTestWriteFile(t, filepath.Join(dir, "minimal-config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules)))
	got, err = host.LoadConfig(minimalConfig)
	if err != nil {
		t.Fatalf("LoadConfig minimal: %v", err)
	}
	if got.DataDir != filepath.Join(home, ".local", "share", "devflow") {
		t.Errorf("default DataDir = %q, want the home default", got.DataDir)
	}
	if got.Reconcile.Interval != time.Minute {
		t.Errorf("default Reconcile.Interval = %s, want 1m", got.Reconcile.Interval)
	}
	if got.Address != "127.0.0.1:40700" {
		t.Errorf("default Address = %q, want 127.0.0.1:40700", got.Address)
	}
}

// TestConfigDataDirOf checks that DataDirOf reads both key forms, expands
// paths, matches LoadConfig, ignores other invalid keys and reports its own
// errors.
func TestConfigDataDirOf(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	dataDir := filepath.Join(t.TempDir(), "data")

	validCases := []struct {
		name     string
		content  string
		wantData string
	}{
		{
			name:     "nested",
			content:  fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n", configTestQuote(dataDir+"/"), configTestQuote(rules)),
			wantData: dataDir,
		},
		{
			name:     "dotted",
			content:  fmt.Sprintf("host.data-dir: %s\nreconcile:\n  rules: %s\n", configTestQuote(dataDir), configTestQuote(rules)),
			wantData: dataDir,
		},
		{
			name:     "tilde",
			content:  fmt.Sprintf("host:\n  data-dir: ~/data\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wantData: filepath.Join(home, "data"),
		},
		{
			name:     "default absent",
			content:  fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules)),
			wantData: filepath.Join(home, ".local", "share", "devflow"),
		},
		{
			name:     "default null",
			content:  fmt.Sprintf("host:\n  data-dir: null\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wantData: filepath.Join(home, ".local", "share", "devflow"),
		},
		{
			name:     "section null",
			content:  fmt.Sprintf("host: null\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wantData: filepath.Join(home, ".local", "share", "devflow"),
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, tc.name+".yaml"), tc.content)
			got, err := host.DataDirOf(path)
			if err != nil {
				t.Fatalf("DataDirOf: %v", err)
			}
			if got != tc.wantData {
				t.Errorf("DataDirOf = %q, want %q", got, tc.wantData)
			}
			loaded, err := host.LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if loaded.DataDir != got {
				t.Errorf("LoadConfig DataDir = %q, DataDirOf = %q", loaded.DataDir, got)
			}
		})
	}

	t.Run("ignores invalid other keys", func(t *testing.T) {
		path := configTestWriteFile(t, filepath.Join(dir, "invalid-others.yaml"), fmt.Sprintf(`host:
  data-dir: %s
unknown: 1
reconcile:
  interval: 0s
http:
  listeners:
    main:
      address: '127.0.0.1:0'
      write-timeout: 0s
      drain-timeout: 0s
log:
  level: bogus
`, configTestQuote(dataDir)))
		got, err := host.DataDirOf(path)
		if err != nil {
			t.Fatalf("DataDirOf: %v", err)
		}
		if got != dataDir {
			t.Errorf("DataDirOf = %q, want %q", got, dataDir)
		}
		if _, err := host.LoadConfig(path); err == nil {
			t.Fatal("LoadConfig accepted a file with invalid keys")
		}
	})

	t.Run("errors", func(t *testing.T) {
		missingPath := filepath.Join(dir, "does-not-exist.yaml")
		_, err := host.DataDirOf(missingPath)
		configTestAssertError(t, err, missingPath, "does not exist")

		errorCases := []struct {
			name    string
			content string
			wants   []string
		}{
			{
				name:    "invalid yaml",
				content: "host: [\n",
				wants:   []string{"invalid"},
			},
			{
				name:    "top level list",
				content: "- a\n",
				wants:   []string{"invalid"},
			},
			{
				name:    "relative nested",
				content: "host:\n  data-dir: relative/data\n",
				wants:   []string{"host.data-dir", "relative/data", "absolute path"},
			},
			{
				name:    "relative dotted",
				content: "host.data-dir: relative/data\n",
				wants:   []string{"host.data-dir", "relative/data", "absolute path"},
			},
			{
				name:    "empty",
				content: "host:\n  data-dir: \"\"\n",
				wants:   []string{"host.data-dir", `""`, "absolute path"},
			},
			{
				name:    "wrong type",
				content: "host:\n  data-dir: 123\n",
				wants:   []string{"host.data-dir", "123", "path string"},
			},
			{
				name:    "host section scalar",
				content: fmt.Sprintf("host: /data/devflow\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
				wants:   []string{"host", "/data/devflow", "must be a mapping"},
			},
			{
				name:    "host section list",
				content: fmt.Sprintf("host: [/data/devflow]\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
				wants:   []string{"host", "[/data/devflow]", "must be a mapping"},
			},
			{
				name:    "duplicate key",
				content: "host:\n  data-dir: /a\n  data-dir: /b\n",
				wants:   []string{"data-dir"},
			},
		}
		for _, tc := range errorCases {
			t.Run(tc.name, func(t *testing.T) {
				path := configTestWriteFile(t, filepath.Join(dir, "error-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"), tc.content)
				_, err := host.DataDirOf(path)
				configTestAssertError(t, err, path, tc.wants...)
			})
		}

		for _, tc := range []struct {
			name    string
			content string
		}{
			{
				name:    "host section scalar",
				content: fmt.Sprintf("host: /data/devflow\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			},
			{
				name:    "host section list",
				content: fmt.Sprintf("host: [/data/devflow]\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			},
		} {
			t.Run("matches LoadConfig/"+tc.name, func(t *testing.T) {
				path := configTestWriteFile(t, filepath.Join(dir, "match-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"), tc.content)
				_, err := host.LoadConfig(path)
				configTestAssertError(t, err, path, "host", "must be a mapping")
				if err != nil && strings.Contains(err.Error(), "unknown key") {
					t.Errorf("error %q reports the section as an unknown key", err)
				}
			})
		}
	})
}

// TestConfigNullSections checks that a section set to null is treated as not written.
func TestConfigNullSections(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	for _, section := range []string{"host", "train", "external", "notify", "session", "telemetry", "observe", "observability", "peers", "http", "log"} {
		t.Run(section, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "null-"+section+".yaml"),
				fmt.Sprintf("%s: null\nreconcile:\n  rules: %s\n", section, configTestQuote(rules)))
			got, err := host.LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			want := host.Config{
				Path:         configPath,
				DataDir:      filepath.Join(home, ".local", "share", "devflow"),
				LogLevel:     "info",
				Address:      "127.0.0.1:40700",
				WriteTimeout: 5 * time.Minute,
				Drain:        10 * time.Second,
				BackupKeep:   5,
			}
			want.External.PollInterval = time.Minute
			want.External.GitHubAPI = "https://api.github.com"
			want.Reconcile.Rules = rules
			want.Reconcile.Interval = time.Minute
			want.Reconcile.Grace = 20 * time.Minute
			want.Notify.Retention = 720 * time.Hour
			want.Session.OfflineAfter = 30 * time.Minute
			want.Telemetry.Retention = 2160 * time.Hour
			want.Observe.Enabled = true
			want.Observe.PageSize = 200
			want.Observe.ReportWindow = 24 * time.Hour
			want.Observe.MetricsTimeout = 2 * time.Second
			want.Peers.Enabled = true
			want.TrainEnabled = true
			if got != want {
				t.Errorf("LoadConfig with %s: null = %+v, want %+v", section, got, want)
			}
		})
	}
	t.Run("reconcile null", func(t *testing.T) {
		configPath := configTestWriteFile(t, filepath.Join(dir, "null-reconcile.yaml"), "reconcile: null\n")
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath, "reconcile.rules", "missing")
	})
}

// TestConfigSectionMappings checks that a scalar or list at a section is reported as a mapping error.
func TestConfigSectionMappings(t *testing.T) {
	for _, section := range []string{"host", "train", "external", "reconcile", "notify", "session", "telemetry", "observe", "observability", "peers", "http", "log"} {
		for _, form := range []struct {
			name  string
			value string
		}{
			{name: "scalar", value: "x"},
			{name: "list", value: "[]"},
		} {
			t.Run(section+"/"+form.name, func(t *testing.T) {
				dir := t.TempDir()
				rules := configTestRules(t, dir)
				var content string
				if section == "reconcile" {
					content = fmt.Sprintf("reconcile: %s\n", form.value)
				} else {
					content = fmt.Sprintf("%s: %s\nreconcile:\n  rules: %s\n", section, form.value, configTestQuote(rules))
				}
				configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), content)
				_, err := host.LoadConfig(configPath)
				configTestAssertError(t, err, configPath, section, "must be a mapping")
				if err != nil {
					valueText := `"x"`
					if form.name == "list" {
						valueText = "[]"
					}
					if !strings.Contains(err.Error(), valueText) {
						t.Errorf("error %q does not contain the value %q", err, valueText)
					}
					if strings.Contains(err.Error(), "unknown key") {
						t.Errorf("error %q reports the section as an unknown key", err)
					}
				}
			})
		}
	}
}

// TestConfigDurationConversionErrors checks that duration conversion failures explain the Go duration requirement in English.
func TestConfigDurationConversionErrors(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name   string
		value  string
		wants  []string
		forbid []string
	}{
		{
			name:   "days notation",
			value:  "30d",
			wants:  []string{`key "notify.retention"`, `"30d"`, "720h", "days are not supported", "invalid syntax"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "out of range",
			value:  "9999999h",
			wants:  []string{`key "notify.retention"`, `"9999999h"`, "outside the representable duration range", "720h", "days are not supported"},
			forbid: []string{"has the wrong type", "invalid syntax"},
		},
		{
			name:   "empty",
			value:  `""`,
			wants:  []string{`key "notify.retention"`, `""`, "720h", "days are not supported", "invalid syntax"},
			forbid: []string{"has the wrong type"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "duration-"+tc.name+".yaml"),
				fmt.Sprintf("notify:\n  retention: %s\nreconcile:\n  rules: %s\n", tc.value, configTestQuote(rules)))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
			if err != nil {
				for _, forbidden := range tc.forbid {
					if strings.Contains(err.Error(), forbidden) {
						t.Errorf("error %q contains forbidden %q", err, forbidden)
					}
				}
			}
		})
	}
}

// TestConfigListTypeErrors checks that list values report the exact key and value without a trailing dot.
func TestConfigListTypeErrors(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name    string
		content string
		wants   []string
		forbid  []string
	}{
		{
			name:    "reconcile rules list",
			content: "reconcile:\n  rules: [a]\n",
			wants:   []string{`key "reconcile.rules": value [a]`, "has the wrong type"},
			forbid:  []string{"reconcile.rules."},
		},
		{
			name:    "notify retention list",
			content: fmt.Sprintf("notify:\n  retention: [1m]\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wants:   []string{`key "notify.retention": value [1m]`, "invalid syntax"},
			forbid:  []string{"notify.retention.", "has the wrong type"},
		},
		{
			name:    "telemetry retention list",
			content: fmt.Sprintf("telemetry:\n  retention: [1m]\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wants:   []string{`key "telemetry.retention": value [1m]`, "invalid syntax"},
			forbid:  []string{"telemetry.retention.", "has the wrong type"},
		},
		{
			name:    "host data dir list",
			content: "host:\n  data-dir: [/a]\nreconcile:\n  rules: " + configTestQuote(rules) + "\n",
			wants:   []string{`key "host.data-dir": value [/a]`, "has the wrong type"},
			forbid:  []string{"host.data-dir."},
		},
		{
			name:    "http listeners list",
			content: fmt.Sprintf("http:\n  listeners: []\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wants:   []string{`key "http.listeners": value []`, "has the wrong type"},
			forbid:  []string{"http.listeners."},
		},
		{
			name:    "http main address list",
			content: fmt.Sprintf("http:\n  listeners:\n    main:\n      address: [a]\n      write-timeout: 5m\n      drain-timeout: 10s\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wants:   []string{`key "http.listeners.main.address": value [a]`, "has the wrong type"},
			forbid:  []string{"http.listeners.main.address."},
		},
		{
			name:    "http other address number",
			content: fmt.Sprintf("http:\n  listeners:\n    other:\n      address: 5\nreconcile:\n  rules: %s\n", configTestQuote(rules)),
			wants:   []string{`key "http.listeners.other.address": value 5`, "has the wrong type"},
			forbid:  []string{"http.listeners.other.address."},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "list-"+tc.name+".yaml"), tc.content)
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
			if err != nil {
				for _, forbidden := range tc.forbid {
					if strings.Contains(err.Error(), forbidden) {
						t.Errorf("error %q contains forbidden %q", err, forbidden)
					}
				}
			}
		})
	}
}

// TestConfigDottedListenerKeys checks that dotted listener keys produce the same result as the nested form.
func TestConfigDottedListenerKeys(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	forms := []struct {
		name  string
		block string
	}{
		{
			name: "dotted leaves",
			block: `http.listeners.main.address: 127.0.0.1:40801
http.listeners.main.write-timeout: 45s
http.listeners.main.drain-timeout: 12s
`,
		},
		{
			name: "dotted main mapping",
			block: `http.listeners.main:
  address: 127.0.0.1:40801
  write-timeout: 45s
  drain-timeout: 12s
`,
		},
		{
			name: "nested",
			block: `http:
  listeners:
    main:
      address: 127.0.0.1:40801
      write-timeout: 45s
      drain-timeout: 12s
`,
		},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "listeners-"+strings.ReplaceAll(form.name, " ", "-")+".yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), form.block))
			got, err := host.LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got.Address != "127.0.0.1:40801" || got.WriteTimeout != 45*time.Second || got.Drain != 12*time.Second {
				t.Errorf("listener settings = (%q, %s, %s), want (127.0.0.1:40801, 45s, 12s)", got.Address, got.WriteTimeout, got.Drain)
			}
		})
	}
}

// TestConfigDuplicateListenerKeys checks that writing one listener key in both
// the nested and the dotted form is rejected and names the repeated key.
func TestConfigDuplicateListenerKeys(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name    string
		block   string
		wants   []string
		forbids []string
	}{
		{
			name: "dotted mapping and dotted leaf",
			block: `http.listeners.main:
  address: 127.0.0.1:40801
  write-timeout: 45s
  drain-timeout: 12s
http.listeners.main.address: 0.0.0.0:40900
`,
			wants:   []string{"http.listeners.main.address", "twice"},
			forbids: []string{"0.0.0.0:40900"},
		},
		{
			name: "nested and dotted leaf",
			block: `http:
  listeners:
    main:
      address: 127.0.0.1:40801
      write-timeout: 45s
      drain-timeout: 12s
http.listeners.main.address: 0.0.0.0:40900
`,
			wants:   []string{"http.listeners.main.address", "twice"},
			forbids: []string{"0.0.0.0:40900"},
		},
		{
			name: "nested and dotted main mapping",
			block: `http:
  listeners:
    main:
      address: 127.0.0.1:40801
      write-timeout: 45s
      drain-timeout: 12s
http.listeners.main:
  address: 0.0.0.0:40900
`,
			wants:   []string{"http.listeners.main", "http.listeners.main.address", "twice"},
			forbids: []string{"0.0.0.0:40900"},
		},
		{
			name: "nested and dotted write timeout",
			block: `http:
  listeners:
    main:
      address: 127.0.0.1:40801
      write-timeout: 45s
      drain-timeout: 12s
http.listeners.main.write-timeout: 20s
`,
			wants:   []string{"http.listeners.main.write-timeout", "twice"},
			forbids: []string{"20s"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "duplicate-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\n%s", configTestQuote(rules), tc.block))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
			if err != nil {
				for _, forbid := range tc.forbids {
					if strings.Contains(err.Error(), forbid) {
						t.Errorf("error %q contains the ignored duplicate value %q", err, forbid)
					}
				}
			}
		})
	}
}

// TestConfigGitHubAPIErrorsHideCredentials checks that invalid GitHub API URLs
// never echo the password or the username position token.
func TestConfigGitHubAPIErrorsHideCredentials(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name   string
		api    string
		secret string
		want   string
	}{
		{
			name:   "unparseable port with password",
			api:    "https://u:SECRET@h:99x",
			secret: "SECRET",
			want:   "https://xxxxx@h:99x",
		},
		{
			name:   "bad escape in password",
			api:    "https://u:a%ZZ@h",
			secret: "a%ZZ",
			want:   "https://xxxxx@h",
		},
		{
			name:   "token in username",
			api:    "https://ghp_SECRET@h/api",
			secret: "ghp_SECRET",
			want:   "https://xxxxx@h/api",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "secret-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("reconcile:\n  rules: %s\nexternal:\n  github-api: %s\n", configTestQuote(rules), configTestQuote(tc.api)))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, "external.github-api", tc.want)
			if err != nil && strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error %q contains secret %q", err, tc.secret)
			}
		})
	}
}

// TestConfigGitHubAPIAccepted checks that a GitHub API base URL with a path prefix or trailing slash is accepted.
func TestConfigGitHubAPIAccepted(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	for _, api := range []string{
		"http://127.0.0.1:9000/api/v3/",
		"http://127.0.0.1:9000",
		"http://127.0.0.2:9000/api",
		"https://127.0.0.1:9000",
		"http://[::1]:9000",
		"https://localhost:9000",
		"https://api.github.com/",
		"https://api.github.com/api/v3/",
		"https://api.github.com",
	} {
		t.Run(api, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "github-api-"+strings.ReplaceAll(api, "/", "_")+".yaml"),
				fmt.Sprintf("external:\n  github-api: %s\nreconcile:\n  rules: %s\n", configTestQuote(api), configTestQuote(rules)))
			got, err := host.LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got.External.GitHubAPI != api {
				t.Errorf("GitHubAPI = %q, want %q", got.External.GitHubAPI, api)
			}
		})
	}
}

// TestConfigLoadFileErrors checks file-level failures reported by LoadConfig.
func TestConfigLoadFileErrors(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	t.Run("duplicate key", func(t *testing.T) {
		configPath := configTestWriteFile(t, filepath.Join(dir, "duplicate.yaml"),
			fmt.Sprintf("reconcile:\n  rules: %s\nlog:\n  level: debug\n  level: warn\n", configTestQuote(rules)))
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath, "level", "invalid")
	})
	t.Run("malformed yaml", func(t *testing.T) {
		configPath := configTestWriteFile(t, filepath.Join(dir, "malformed.yaml"), "reconcile:\n  rules: [\n")
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath, "invalid")
	})
	for _, content := range []string{"", "# only a comment\n"} {
		name := "empty file"
		if content != "" {
			name = "comment only"
		}
		t.Run(name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, name+".yaml"), content)
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, "reconcile.rules", "missing")
		})
	}
	t.Run("directory path", func(t *testing.T) {
		configPath := t.TempDir()
		_, err := host.LoadConfig(configPath)
		configTestAssertError(t, err, configPath, "read configuration file")
		if err != nil && strings.Contains(err.Error(), "does not exist") {
			t.Errorf("error %q says the directory does not exist", err)
		}
	})
}

// TestConfigBackupKeep checks host.backup-keep accepts positive integers,
// defaults to 5, and rejects values below 1 and wrong types.
func TestConfigBackupKeep(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	for _, value := range []string{"1", "5", "17"} {
		t.Run("valid/"+value, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "backup-keep-"+value+".yaml"),
				fmt.Sprintf("host:\n  backup-keep: %s\nreconcile:\n  rules: %s\n", value, configTestQuote(rules)))
			got, err := host.LoadConfig(configPath)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			want, _ := strconv.Atoi(value)
			if got.BackupKeep != want {
				t.Errorf("BackupKeep = %d, want %d", got.BackupKeep, want)
			}
		})
	}
	cases := []struct {
		name  string
		value string
		wants []string
	}{
		{
			name:  "zero",
			value: "0",
			wants: []string{"host.backup-keep", "0", "at least 1"},
		},
		{
			name:  "negative",
			value: "-3",
			wants: []string{"host.backup-keep", "-3", "at least 1"},
		},
		{
			name:  "numeric string",
			value: `"5"`,
			wants: []string{"host.backup-keep", `"5"`, "wrong type", "integer"},
		},
		{
			name:  "fraction",
			value: "2.5",
			wants: []string{"host.backup-keep", "2.5", "wrong type", "integer"},
		},
		{
			name:  "boolean",
			value: "true",
			wants: []string{"host.backup-keep", "true", "wrong type", "integer"},
		},
		{
			name:  "list",
			value: "[5]",
			wants: []string{"host.backup-keep", "[5]", "wrong type", "integer"},
		},
	}
	for _, tc := range cases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			configPath := configTestWriteFile(t, filepath.Join(dir, "backup-keep-invalid-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("host:\n  backup-keep: %s\nreconcile:\n  rules: %s\n", tc.value, configTestQuote(rules)))
			_, err := host.LoadConfig(configPath)
			configTestAssertError(t, err, configPath, tc.wants...)
		})
	}
}

// TestConfigDoesNotWriteFiles checks that LoadConfig and DataDirOf leave the
// file tree unchanged and create no directories.
func TestConfigDoesNotWriteFiles(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	dir := filepath.Join(base, "config")
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules)))
	before := configTestTree(t, base)

	if _, err := host.LoadConfig(configPath); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, err := host.DataDirOf(configPath); err != nil {
		t.Fatalf("DataDirOf: %v", err)
	}
	after := configTestTree(t, base)
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Errorf("file tree changed:\nbefore: %v\nafter:  %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "devflow")); !os.IsNotExist(err) {
		t.Errorf("data directory was created: %v", err)
	}
}
