package host_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
)

func TestConfigObserveDefaults(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	configPath := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("reconcile:\n  rules: %s\n", configTestQuote(rules)))

	got, err := host.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !got.Observe.Enabled {
		t.Errorf("Observe.Enabled = false, want default true")
	}
	if got.Observe.PageSize != 200 {
		t.Errorf("Observe.PageSize = %d, want 200", got.Observe.PageSize)
	}
	if got.Observe.ReportWindow != 24*time.Hour {
		t.Errorf("Observe.ReportWindow = %s, want 24h", got.Observe.ReportWindow)
	}
	if got.Observe.Metrics {
		t.Errorf("Observe.Metrics = true, want false")
	}
	if got.Observe.MetricsTimeout != 2*time.Second {
		t.Errorf("Observe.MetricsTimeout = %s, want 2s", got.Observe.MetricsTimeout)
	}

	t.Run("null section", func(t *testing.T) {
		path := configTestWriteFile(t, filepath.Join(dir, "null-observe.yaml"),
			fmt.Sprintf("observe: null\nreconcile:\n  rules: %s\n", configTestQuote(rules)))
		loaded, err := host.LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if loaded.Observe != got.Observe {
			t.Errorf("Observe with null section = %+v, want %+v", loaded.Observe, got.Observe)
		}
	})
}

func TestConfigObserveExplicitValues(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name    string
		block   string
		want    func(t *testing.T, got host.Config)
		wantErr bool
	}{
		{
			name:  "enabled only",
			block: "  enabled: true\n",
			want: func(t *testing.T, got host.Config) {
				if !got.Observe.Enabled {
					t.Errorf("Observe.Enabled = false, want true")
				}
				if got.Observe.Metrics {
					t.Errorf("Observe.Metrics = true, want false")
				}
				if got.Observe.PageSize != 200 || got.Observe.ReportWindow != 24*time.Hour || got.Observe.MetricsTimeout != 2*time.Second {
					t.Errorf("Observe defaults changed: %+v", got.Observe)
				}
			},
		},
		{
			name:  "enabled and metrics",
			block: "  enabled: true\n  metrics: true\n",
			want: func(t *testing.T, got host.Config) {
				if !got.Observe.Enabled || !got.Observe.Metrics {
					t.Errorf("Observe.Enabled = %v, Observe.Metrics = %v, want both true", got.Observe.Enabled, got.Observe.Metrics)
				}
			},
		},
		{
			name:  "enabled metrics false",
			block: "  enabled: true\n  metrics: false\n",
			want: func(t *testing.T, got host.Config) {
				if !got.Observe.Enabled || got.Observe.Metrics {
					t.Errorf("Observe.Enabled = %v, Observe.Metrics = %v, want true and false", got.Observe.Enabled, got.Observe.Metrics)
				}
			},
		},
		{
			name:  "page-size minimum",
			block: "  page-size: 1\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.PageSize != 1 {
					t.Errorf("Observe.PageSize = %d, want 1", got.Observe.PageSize)
				}
			},
		},
		{
			name:  "page-size maximum",
			block: "  page-size: 1000\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.PageSize != 1000 {
					t.Errorf("Observe.PageSize = %d, want 1000", got.Observe.PageSize)
				}
			},
		},
		{
			name:  "report-window minimum",
			block: "  report-window: 1h\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.ReportWindow != time.Hour {
					t.Errorf("Observe.ReportWindow = %s, want 1h", got.Observe.ReportWindow)
				}
			},
		},
		{
			name:  "report-window maximum",
			block: "  report-window: 696h\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.ReportWindow != 696*time.Hour {
					t.Errorf("Observe.ReportWindow = %s, want 696h", got.Observe.ReportWindow)
				}
			},
		},
		{
			name:  "metrics-timeout explicit",
			block: "  metrics-timeout: 1ns\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.MetricsTimeout != time.Nanosecond {
					t.Errorf("Observe.MetricsTimeout = %s, want 1ns", got.Observe.MetricsTimeout)
				}
			},
		},
		{
			name:  "disabled still sets other fields",
			block: "  enabled: false\n  page-size: 50\n  report-window: 48h\n  metrics-timeout: 3s\n",
			want: func(t *testing.T, got host.Config) {
				if got.Observe.Enabled || got.Observe.Metrics {
					t.Errorf("Observe.Enabled = %v, Observe.Metrics = %v, want both false", got.Observe.Enabled, got.Observe.Metrics)
				}
				if got.Observe.PageSize != 50 || got.Observe.ReportWindow != 48*time.Hour || got.Observe.MetricsTimeout != 3*time.Second {
					t.Errorf("Observe = %+v, want page-size 50, report-window 48h, metrics-timeout 3s", got.Observe)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "observe-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("observe:\n%sreconcile:\n  rules: %s\n", tc.block, configTestQuote(rules)))
			got, err := host.LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			tc.want(t, got)
		})
	}
}

func TestConfigObserveValidationErrors(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name   string
		block  string
		wants  []string
		forbid []string
	}{
		{
			name:   "page-size zero",
			block:  "  page-size: 0\n",
			wants:  []string{"observe.page-size", "0", "between 1 and 1000"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "page-size above maximum",
			block:  "  page-size: 1001\n",
			wants:  []string{"observe.page-size", "1001", "between 1 and 1000"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "page-size negative",
			block:  "  page-size: -1\n",
			wants:  []string{"observe.page-size", "-1", "between 1 and 1000"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "page-size wrong type",
			block:  "  page-size: abc\n",
			wants:  []string{"observe.page-size", `"abc"`, "has the wrong type", "between 1 and 1000"},
			forbid: []string{"invalid value"},
		},
		{
			name:   "page-size fractional",
			block:  "  page-size: 200.5\n",
			wants:  []string{"observe.page-size", "200.5", "has the wrong type", "between 1 and 1000"},
			forbid: []string{"invalid value"},
		},
		{
			name:   "report-window below minimum",
			block:  "  report-window: 59m\n",
			wants:  []string{"observe.report-window", `"59m"`, "between 1h and 696h"},
			forbid: []string{"has the wrong type", "invalid syntax"},
		},
		{
			name:   "report-window above maximum",
			block:  "  report-window: 697h\n",
			wants:  []string{"observe.report-window", `"697h"`, "between 1h and 696h"},
			forbid: []string{"has the wrong type", "invalid syntax"},
		},
		{
			name:   "report-window wrong type",
			block:  "  report-window: 24\n",
			wants:  []string{`key "observe.report-window"`, "24", "invalid syntax", "days are not supported"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "metrics-timeout zero",
			block:  "  metrics-timeout: 0s\n",
			wants:  []string{"observe.metrics-timeout", `"0s"`, "greater than zero"},
			forbid: []string{"has the wrong type", "invalid syntax"},
		},
		{
			name:   "metrics-timeout negative",
			block:  "  metrics-timeout: -1s\n",
			wants:  []string{"observe.metrics-timeout", `"-1s"`, "greater than zero"},
			forbid: []string{"has the wrong type", "invalid syntax"},
		},
		{
			name:   "metrics-timeout wrong type",
			block:  "  metrics-timeout: 2\n",
			wants:  []string{`key "observe.metrics-timeout"`, "2", "invalid syntax", "days are not supported"},
			forbid: []string{"has the wrong type"},
		},
		{
			name:   "enabled wrong type",
			block:  "  enabled: 1\n",
			wants:  []string{`key "observe.enabled"`, "1", "has the wrong type", "true or false"},
			forbid: []string{"invalid value"},
		},
		{
			name:   "metrics wrong type",
			block:  "  metrics: yes\n",
			wants:  []string{`key "observe.metrics"`, `"yes"`, "has the wrong type", "true or false"},
			forbid: []string{"invalid value"},
		},
		{
			name:   "disabled retains range validation",
			block:  "  enabled: false\n  page-size: 0\n",
			wants:  []string{"observe.page-size", "0", "between 1 and 1000"},
			forbid: []string{},
		},
		{
			name:   "disabled retains duration validation",
			block:  "  enabled: false\n  metrics-timeout: 0s\n",
			wants:  []string{"observe.metrics-timeout", `"0s"`, "greater than zero"},
			forbid: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "invalid-observe-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("observe:\n%sreconcile:\n  rules: %s\n", tc.block, configTestQuote(rules)))
			_, err := host.LoadConfig(path)
			configTestAssertError(t, err, path, tc.wants...)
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

func TestConfigObserveMetricsRequiresEnabled(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)
	cases := []struct {
		name        string
		block       string
		wantEnabled bool
		wantMetrics bool
		wantsError  []string
	}{
		{
			name:        "metrics omitted with default observe",
			block:       "",
			wantEnabled: true,
			wantMetrics: false,
		},
		{
			name:        "metrics true with default observe",
			block:       "  metrics: true\n",
			wantEnabled: true,
			wantMetrics: true,
		},
		{
			name:        "metrics true with explicit observe true",
			block:       "  enabled: true\n  metrics: true\n",
			wantEnabled: true,
			wantMetrics: true,
		},
		{
			name:       "metrics true with explicit observe false",
			block:      "  enabled: false\n  metrics: true\n",
			wantsError: []string{"observe.metrics", "true", "requires observe.enabled=true"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "metrics-requires-enabled-"+strings.ReplaceAll(tc.name, " ", "-")+".yaml"),
				fmt.Sprintf("observe:\n%sreconcile:\n  rules: %s\n", tc.block, configTestQuote(rules)))
			got, err := host.LoadConfig(path)
			if len(tc.wantsError) > 0 {
				configTestAssertError(t, err, path, tc.wantsError...)
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got.Observe.Enabled != tc.wantEnabled || got.Observe.Metrics != tc.wantMetrics {
				t.Errorf("Observe.Enabled = %v, Observe.Metrics = %v, want %v and %v", got.Observe.Enabled, got.Observe.Metrics, tc.wantEnabled, tc.wantMetrics)
			}
		})
	}
}

func TestConfigObserveUnknownKeysAndSectionMapping(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)

	t.Run("unknown key", func(t *testing.T) {
		path := configTestWriteFile(t, filepath.Join(dir, "unknown-observe-key.yaml"),
			fmt.Sprintf("observe:\n  foo: 1\nreconcile:\n  rules: %s\n", configTestQuote(rules)))
		_, err := host.LoadConfig(path)
		configTestAssertError(t, err, path, "observe.foo", "1", "unknown key")
	})
	t.Run("train-endpoint rejected", func(t *testing.T) {
		path := configTestWriteFile(t, filepath.Join(dir, "observe-train-endpoint.yaml"),
			fmt.Sprintf("observe:\n  train-endpoint: http://127.0.0.1:40700\nreconcile:\n  rules: %s\n", configTestQuote(rules)))
		_, err := host.LoadConfig(path)
		configTestAssertError(t, err, path, "observe.train-endpoint", `"http://127.0.0.1:40700"`, "unknown key")
	})
	for _, form := range []struct {
		name  string
		value string
	}{
		{name: "list", value: "[]"},
		{name: "scalar", value: "x"},
	} {
		t.Run("section "+form.name, func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "observe-section-"+form.name+".yaml"),
				fmt.Sprintf("observe: %s\nreconcile:\n  rules: %s\n", form.value, configTestQuote(rules)))
			_, err := host.LoadConfig(path)
			configTestAssertError(t, err, path, "observe", "must be a mapping")
			if err != nil {
				valueText := form.value
				if form.name == "scalar" {
					valueText = `"x"`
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

func TestConfigObserveDurationSyntax(t *testing.T) {
	dir := t.TempDir()
	rules := configTestRules(t, dir)

	t.Run("24h accepted", func(t *testing.T) {
		path := configTestWriteFile(t, filepath.Join(dir, "observe-duration-24h.yaml"),
			fmt.Sprintf("observe:\n  report-window: 24h\n  metrics-timeout: 1500ms\nreconcile:\n  rules: %s\n", configTestQuote(rules)))
		got, err := host.LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if got.Observe.ReportWindow != 24*time.Hour {
			t.Errorf("Observe.ReportWindow = %s, want 24h", got.Observe.ReportWindow)
		}
		if got.Observe.MetricsTimeout != 1500*time.Millisecond {
			t.Errorf("Observe.MetricsTimeout = %s, want 1500ms", got.Observe.MetricsTimeout)
		}
	})

	for _, field := range []string{"report-window", "metrics-timeout"} {
		t.Run(field+" rejects days", func(t *testing.T) {
			path := configTestWriteFile(t, filepath.Join(dir, "observe-duration-1d-"+field+".yaml"),
				fmt.Sprintf("observe:\n  %s: 1d\nreconcile:\n  rules: %s\n", field, configTestQuote(rules)))
			_, err := host.LoadConfig(path)
			configTestAssertError(t, err, path,
				`key "observe.`+field+`"`, `"1d"`, "invalid syntax", "Go syntax with a unit", "days are not supported")
			if err != nil && strings.Contains(err.Error(), "has the wrong type") {
				t.Errorf("error %q reports the duration syntax error as a wrong type", err)
			}
		})
	}
}
