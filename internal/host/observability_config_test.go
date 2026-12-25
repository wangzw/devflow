package host

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func observabilityTestLoad(t *testing.T, body string) (Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rules, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	path := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf("%sreconcile:\n  rules: %s\n", body, strconv.Quote(rules))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	var diagnostics bytes.Buffer
	cfg, err := loadConfig(path, &diagnostics)
	startTestLogDiagnostics(t, &diagnostics)
	return cfg, path, err
}

func observabilityTestAssertError(t *testing.T, err error, path string, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("LoadConfig succeeded, want an error naming %s", path)
	}
	message := err.Error()
	if !strings.Contains(message, path) {
		t.Errorf("error %q does not name the file %q", message, path)
	}
	for _, want := range wants {
		if !strings.Contains(message, want) {
			t.Errorf("error %q does not contain %q", message, want)
		}
	}
}

func TestObservabilityConfigSelection(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		modules  []string
		wantOTel bool
		wantOTLP bool
		wantOut  bool
	}{
		{
			name: "omitted",
		},
		{
			name: "empty section",
			body: "observability: {}\n",
		},
		{
			name: "null section",
			body: "observability: null\n",
		},
		{
			name:     "otel only",
			body:     "observability:\n  otel: {}\n",
			modules:  []string{"observability.otel"},
			wantOTel: true,
		},
		{
			name:     "otlp implies otel",
			body:     "observability:\n  otlp:\n    endpoint: collector:4317\n",
			modules:  []string{"observability.otel", "observability.otlp"},
			wantOTel: true,
			wantOTLP: true,
		},
		{
			name:     "stdout implies otel",
			body:     "observability:\n  stdout: {}\n",
			modules:  []string{"observability.otel", "observability.stdout"},
			wantOTel: true,
			wantOut:  true,
		},
		{
			name:     "all three",
			body:     "observability:\n  otel: {}\n  otlp:\n    endpoint: collector:4317\n  stdout: {}\n",
			modules:  []string{"observability.otel", "observability.otlp", "observability.stdout"},
			wantOTel: true,
			wantOTLP: true,
			wantOut:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path, err := observabilityTestLoad(t, tc.body)
			if err != nil {
				t.Fatalf("LoadConfig %s: %v", path, err)
			}
			got := cfg.observabilityModules()
			if !slices.Equal(got, tc.modules) {
				t.Errorf("observabilityModules() = %v, want %v", got, tc.modules)
			}
			if enabled := cfg.observabilityEnabled(); enabled != (len(tc.modules) > 0) {
				t.Errorf("observabilityEnabled() = %v, want %v", enabled, len(tc.modules) > 0)
			}
			if len(tc.modules) == 0 {
				if cfg.observability != nil {
					t.Errorf("observability = %+v, want nil", cfg.observability)
				}
				return
			}
			if cfg.observability == nil {
				t.Fatal("observability = nil, want a configured selection")
			}
			if cfg.observability.otel != tc.wantOTel || cfg.observability.otlp != tc.wantOTLP || cfg.observability.stdout != tc.wantOut {
				t.Errorf("flags = otel %v, otlp %v, stdout %v; want otel %v, otlp %v, stdout %v",
					cfg.observability.otel, cfg.observability.otlp, cfg.observability.stdout,
					tc.wantOTel, tc.wantOTLP, tc.wantOut)
			}
		})
	}
}

func TestObservabilityConfigSectionMappingErrors(t *testing.T) {
	forms := []struct {
		name      string
		value     string
		valueText string
	}{
		{name: "list", value: "[]", valueText: "[]"},
		{name: "scalar", value: "x", valueText: `"x"`},
		{name: "null", value: "null", valueText: "null"},
	}
	for _, form := range forms[:2] {
		t.Run("section/"+form.name, func(t *testing.T) {
			_, path, err := observabilityTestLoad(t, fmt.Sprintf("observability: %s\n", form.value))
			observabilityTestAssertError(t, err, path, "observability", form.valueText, "must be a mapping")
			if err != nil && strings.Contains(err.Error(), "unknown key") {
				t.Errorf("error %q reports the section as an unknown key", err)
			}
		})
	}
	for _, key := range []string{"otel", "otlp", "stdout"} {
		for _, form := range forms {
			t.Run(key+"/"+form.name, func(t *testing.T) {
				_, path, err := observabilityTestLoad(t, fmt.Sprintf("observability:\n  %s: %s\n", key, form.value))
				observabilityTestAssertError(t, err, path, "observability."+key, form.valueText, "must be a mapping")
				if err != nil && strings.Contains(err.Error(), "unknown key") {
					t.Errorf("error %q reports the nested mapping as an unknown key", err)
				}
			})
		}
	}
}

func TestObservabilityConfigUnknownKeys(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "top-level unknown",
			body: "observability:\n  bogus: 1\n",
			want: "observability.bogus",
		},
		{
			name: "top-level unknown beside otel",
			body: "observability:\n  otel: {}\n  bogus: true\n",
			want: "observability.bogus",
		},
		{
			name: "nested otel unknown",
			body: "observability:\n  otel:\n    bogus: 1\n",
			want: "observability.otel.bogus",
		},
		{
			name: "nested otel batch unknown",
			body: "observability:\n  otel:\n    batch:\n      bogus: 1\n",
			want: "observability.otel.batch.bogus",
		},
		{
			name: "nested otlp unknown",
			body: "observability:\n  otlp:\n    endpoint: collector:4317\n    bogus: 1\n",
			want: "observability.otlp.bogus",
		},
		{
			name: "nested stdout unknown",
			body: "observability:\n  stdout:\n    bogus: 1\n",
			want: "observability.stdout.bogus",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, path, err := observabilityTestLoad(t, tc.body)
			observabilityTestAssertError(t, err, path, tc.want, "unknown key")
		})
	}
}

func TestObservabilityConfigNestedSchemaValidation(t *testing.T) {
	t.Run("valid nested values", func(t *testing.T) {
		body := `observability:
  otel:
    service-name: my-service
    sample-ratio: 0.5
    shutdown-timeout: 15s
    endpoints:
      - api
    batch:
      max-queue-size: 10
      max-export-batch-size: 5
      batch-timeout: 1s
      export-timeout: 2s
    metric:
      interval: 30s
      timeout: 5s
  otlp:
    endpoint: collector:4317
    protocol: http
    insecure: true
    headers:
      - Authorization=secret
    probe-at-startup: true
    probe-timeout: 2s
  stdout:
    pretty: true
`
		cfg, path, err := observabilityTestLoad(t, body)
		if err != nil {
			t.Fatalf("LoadConfig %s: %v", path, err)
		}
		if want := []string{"observability.otel", "observability.otlp", "observability.stdout"}; !slices.Equal(cfg.observabilityModules(), want) {
			t.Errorf("observabilityModules() = %v, want %v", cfg.observabilityModules(), want)
		}
	})

	invalid := []struct {
		name   string
		body   string
		wants  []string
		forbid []string
	}{
		{
			name:  "otel sample-ratio type",
			body:  "observability:\n  otel:\n    sample-ratio: not-a-number\n",
			wants: []string{"observability.otel.sample-ratio", "wrong type", `"not-a-number"`},
		},
		{
			name:  "otel shutdown-timeout type",
			body:  "observability:\n  otel:\n    shutdown-timeout: 5\n",
			wants: []string{"observability.otel.shutdown-timeout", "wrong type"},
		},
		{
			name:  "otel service-name type",
			body:  "observability:\n  otel:\n    service-name:\n      - service\n",
			wants: []string{"observability.otel.service-name", "wrong type"},
		},
		{
			name:  "otlp endpoint type",
			body:  "observability:\n  otlp:\n    endpoint:\n      - collector:4317\n",
			wants: []string{"observability.otlp.endpoint", "wrong type"},
		},
		{
			name:  "otlp protocol type",
			body:  "observability:\n  otlp:\n    endpoint: collector:4317\n    protocol:\n      - grpc\n",
			wants: []string{"observability.otlp.protocol", "wrong type"},
		},
		{
			name:  "otlp insecure type",
			body:  "observability:\n  otlp:\n    endpoint: collector:4317\n    insecure:\n      - true\n",
			wants: []string{"observability.otlp.insecure", "wrong type"},
		},
		{
			name:  "otlp probe-timeout type",
			body:  "observability:\n  otlp:\n    endpoint: collector:4317\n    probe-timeout: 5\n",
			wants: []string{"observability.otlp.probe-timeout", "wrong type"},
		},
		{
			name:  "stdout pretty type",
			body:  "observability:\n  stdout:\n    pretty:\n      - true\n",
			wants: []string{"observability.stdout.pretty", "wrong type"},
		},
		{
			name:   "sensitive headers wrong type",
			body:   "observability:\n  otlp:\n    endpoint: collector:4317\n    headers:\n      Authorization: supersecret-token\n",
			wants:  []string{"observability.otlp.headers", "wrong type", "sensitive"},
			forbid: []string{"supersecret-token"},
		},
		{
			name:  "otlp endpoint required",
			body:  "observability:\n  otlp: {}\n",
			wants: []string{"observability.otlp.endpoint", "missing", "required"},
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, path, err := observabilityTestLoad(t, tc.body)
			observabilityTestAssertError(t, err, path, tc.wants...)
			if err != nil {
				message := err.Error()
				for _, forbidden := range tc.forbid {
					if strings.Contains(message, forbidden) {
						t.Errorf("error %q contains forbidden value %q", message, forbidden)
					}
				}
			}
		})
	}
}

func TestObservabilityRuntimeSectionDefaultServiceName(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		check func(t *testing.T, section map[string]any)
	}{
		{
			name: "otel empty",
			body: "observability:\n  otel: {}\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
				if len(otelSection) != 1 {
					t.Errorf("otel section = %#v, want only service-name", otelSection)
				}
				if _, present := section["otlp"]; present {
					t.Errorf("runtime section has unconfigured otlp: %#v", section)
				}
				if _, present := section["stdout"]; present {
					t.Errorf("runtime section has unconfigured stdout: %#v", section)
				}
			},
		},
		{
			name: "otel empty string service-name",
			body: "observability:\n  otel:\n    service-name: \"\"\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
			},
		},
		{
			name: "otel null service-name",
			body: "observability:\n  otel:\n    service-name: null\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
			},
		},
		{
			name: "otlp only injects otel",
			body: "observability:\n  otlp:\n    endpoint: collector:4317\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
				otlpSection := section["otlp"].(map[string]any)
				if otlpSection["endpoint"] != "collector:4317" {
					t.Errorf("otlp.endpoint = %v, want collector:4317", otlpSection["endpoint"])
				}
			},
		},
		{
			name: "stdout only injects otel",
			body: "observability:\n  stdout:\n    pretty: true\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
				stdoutSection := section["stdout"].(map[string]any)
				if stdoutSection["pretty"] != true {
					t.Errorf("stdout.pretty = %v, want true", stdoutSection["pretty"])
				}
			},
		},
		{
			name: "otlp and stdout inject otel",
			body: "observability:\n  otlp:\n    endpoint: collector:4317\n  stdout: {}\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
			},
		},
		{
			name: "other settings preserved and no endpoints injected",
			body: "observability:\n  otel:\n    sample-ratio: 0.25\n    endpoints:\n      - api\n",
			check: func(t *testing.T, section map[string]any) {
				otelSection := section["otel"].(map[string]any)
				if otelSection["service-name"] != "devflow" {
					t.Errorf("otel.service-name = %v, want devflow", otelSection["service-name"])
				}
				if otelSection["sample-ratio"] != 0.25 {
					t.Errorf("otel.sample-ratio = %v, want 0.25", otelSection["sample-ratio"])
				}
				endpoints, ok := otelSection["endpoints"].([]any)
				if !ok || !slices.Equal(endpoints, []any{"api"}) {
					t.Errorf("otel.endpoints = %#v, want [api]", otelSection["endpoints"])
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path, err := observabilityTestLoad(t, tc.body)
			if err != nil {
				t.Fatalf("LoadConfig %s: %v", path, err)
			}
			section, ok := cfg.observabilityRuntimeSection()
			if !ok {
				t.Fatalf("observabilityRuntimeSection() not present")
			}
			tc.check(t, section)
		})
	}

	t.Run("returns fresh copies", func(t *testing.T) {
		body := "observability:\n  otel:\n    endpoints:\n      - api\n  otlp:\n    endpoint: collector:4317\n    headers:\n      - Authorization=secret\n"
		cfg, path, err := observabilityTestLoad(t, body)
		if err != nil {
			t.Fatalf("LoadConfig %s: %v", path, err)
		}
		first, ok := cfg.observabilityRuntimeSection()
		if !ok {
			t.Fatal("observabilityRuntimeSection() not present")
		}
		if storedOtel := cfg.observability.section["otel"].(map[string]any); storedOtel["service-name"] != nil {
			t.Errorf("runtime helper mutated stored section: %#v", storedOtel)
		}
		firstOtel := first["otel"].(map[string]any)
		firstOtel["service-name"] = "changed"
		firstOtel["endpoints"].([]any)[0] = "changed"
		first["otlp"].(map[string]any)["headers"].([]any)[0] = "changed"
		first["extra"] = true

		second, ok := cfg.observabilityRuntimeSection()
		if !ok {
			t.Fatal("second observabilityRuntimeSection() not present")
		}
		if second["otel"].(map[string]any)["service-name"] != "devflow" {
			t.Errorf("second call service-name = %v, want devflow", second["otel"].(map[string]any)["service-name"])
		}
		if endpoints := second["otel"].(map[string]any)["endpoints"].([]any); !slices.Equal(endpoints, []any{"api"}) {
			t.Errorf("second call endpoints = %#v, want [api]", endpoints)
		}
		if headers := second["otlp"].(map[string]any)["headers"].([]any); !slices.Equal(headers, []any{"Authorization=secret"}) {
			t.Errorf("second call headers = %#v, want [Authorization=secret]", headers)
		}
		if _, present := second["extra"]; present {
			t.Errorf("second call has caller-added key: %#v", second)
		}
	})
}

func TestObservabilityRuntimeSectionExplicitServiceName(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "otel explicit",
			body: "observability:\n  otel:\n    service-name: my-devflow\n",
		},
		{
			name: "otel explicit with otlp",
			body: "observability:\n  otel:\n    service-name: my-devflow\n  otlp:\n    endpoint: collector:4317\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path, err := observabilityTestLoad(t, tc.body)
			if err != nil {
				t.Fatalf("LoadConfig %s: %v", path, err)
			}
			section, ok := cfg.observabilityRuntimeSection()
			if !ok {
				t.Fatal("observabilityRuntimeSection() not present")
			}
			otelSection := section["otel"].(map[string]any)
			if otelSection["service-name"] != "my-devflow" {
				t.Errorf("otel.service-name = %v, want my-devflow", otelSection["service-name"])
			}
			if otelSection["service-name"] == "devflow" {
				t.Errorf("explicit service-name was overwritten with the default")
			}
		})
	}
}

func TestObservabilityRuntimeSectionOmittedWhenUnconfigured(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "omitted", body: ""},
		{name: "null section", body: "observability: null\n"},
		{name: "empty section", body: "observability: {}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path, err := observabilityTestLoad(t, tc.body)
			if err != nil {
				t.Fatalf("LoadConfig %s: %v", path, err)
			}
			if cfg.observability != nil {
				t.Errorf("observability = %+v, want nil", cfg.observability)
			}
			if cfg.observabilityEnabled() {
				t.Error("observabilityEnabled() = true, want false")
			}
			if modules := cfg.observabilityModules(); len(modules) != 0 {
				t.Errorf("observabilityModules() = %v, want none", modules)
			}
			section, ok := cfg.observabilityRuntimeSection()
			if ok || section != nil {
				t.Errorf("observabilityRuntimeSection() = %#v, %v; want nil, false", section, ok)
			}
		})
	}
}

func TestObservabilityConfigKeepsConfigComparable(t *testing.T) {
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(rules, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	plainPath := filepath.Join(dir, "plain.yaml")
	if err := os.WriteFile(plainPath, []byte(fmt.Sprintf("reconcile:\n  rules: %s\n", strconv.Quote(rules))), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	first, err := LoadConfig(plainPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	second, err := LoadConfig(plainPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !reflect.TypeOf(first).Comparable() {
		t.Fatal("Config type is not comparable")
	}
	if first != second {
		t.Errorf("two loads of the same config are not equal")
	}

	observedPath := filepath.Join(dir, "observed.yaml")
	observedBody := fmt.Sprintf("observability:\n  otel: {}\nreconcile:\n  rules: %s\n", strconv.Quote(rules))
	if writeErr := os.WriteFile(observedPath, []byte(observedBody), 0o644); writeErr != nil {
		t.Fatalf("write config: %v", writeErr)
	}
	observed, err := LoadConfig(observedPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	copyOfObserved := observed
	if observed != copyOfObserved {
		t.Error("Config with observability is not equal to its own copy")
	}
	if !observed.observabilityEnabled() {
		t.Fatal("observed config has no observability selection")
	}
}
