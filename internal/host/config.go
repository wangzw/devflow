package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/config"
	configyaml "github.com/vislake/speed/pkg/config/format/yaml"
	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/train"
)

const (
	configDefaultDataDir      = "~/.local/share/devflow"
	configDefaultPollInterval = time.Minute
	configDefaultGitHubAPI    = external.DefaultGitHubAPI
	configDefaultInterval     = time.Minute
	configDefaultGrace        = 20 * time.Minute
	configDefaultRetention    = 720 * time.Hour
	configDefaultOfflineAfter = 30 * time.Minute
	configMinOfflineAfter     = 10 * time.Minute
	configMinOfflineAfterText = "10m"
	configDefaultTelemetry    = 2160 * time.Hour
	configMinTelemetry        = 24 * time.Hour
	configMinTelemetryText    = "24h"
	configDefaultAddress      = "127.0.0.1:40700"
	configDefaultWriteTimeout = 5 * time.Minute
	configDefaultDrain        = 10 * time.Second
	configDefaultLogLevel     = "info"
	configDefaultBackupKeep   = 5

	configDefaultObservePageSize       = 200
	configDefaultObserveReportWindow   = 24 * time.Hour
	configDefaultObserveMetricsTimeout = 2 * time.Second
	configObservePageSizeMin           = 1
	configObservePageSizeMax           = 1000
	configObserveReportWindowMin       = time.Hour
	configObserveReportWindowMax       = 696 * time.Hour
	configObserveReportWindowMinText   = "1h"
	configObserveReportWindowMaxText   = "696h"
)

const (
	configSourceScheme  = "devflow"
	configSourceLocator = "devflow:config"
)

var errConfigPathNotAbsolute = errors.New("must be an absolute path or start with ~/")

var configLocalHostname = os.Hostname

var configDurationSyntax = regexp.MustCompile(`^[+-]?(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$`)

const configDurationRequirement = "durations use Go syntax with a unit, for example 5m or 720h; days are not supported"

// Config is the validated configuration loaded from one YAML file. Paths are
// absolute; a value written with a leading ~/ is expanded before it is stored.
type Config struct {
	Path         string
	DataDir      string
	LogLevel     string
	Address      string        // http.listeners.main.address
	WriteTimeout time.Duration // http.listeners.main.write-timeout
	Drain        time.Duration // http.listeners.main.drain-timeout
	BackupKeep   int           // host.backup-keep, default 5, minimum 1
	External     struct {
		PollInterval time.Duration // external.poll-interval
		GitHubAPI    string        // external.github-api
	}
	Reconcile struct {
		Rules    string        // reconcile.rules
		Interval time.Duration // reconcile.interval
		Grace    time.Duration // reconcile.grace
	}
	Notify struct {
		Retention time.Duration // notify.retention
	}
	Session struct {
		OfflineAfter time.Duration // session.offline-after
	}
	Telemetry struct {
		Retention time.Duration // telemetry.retention
	}
	Observe struct {
		Enabled        bool          // observe.enabled, default true; requires TrainEnabled
		PageSize       int           // observe.page-size, default 200, 1..1000
		ReportWindow   time.Duration // observe.report-window, default 24h, 1h..696h
		Metrics        bool          // observe.metrics, default false; requires Enabled
		MetricsTimeout time.Duration // observe.metrics-timeout, default 2s, >0
	}
	// Peers is peers.enabled: the peers module switch, default true in a
	// loaded config; the zero value of Config is false. The host assembles
	// the peers module only when it is true.
	Peers struct {
		Enabled bool // peers.enabled, default true
	}
	// TrainEnabled is train.enabled: the global train module switch, default
	// true in a loaded config; the zero value of Config is false. The host
	// assembles the train module only when it is true. Train settings and
	// project overrides are still parsed and validated when it is false, and
	// EffectiveTrainConfig remains callable.
	TrainEnabled bool
	// train holds the raw global and per-project train settings with their
	// presence flags. It is a pointer so Config stays comparable.
	train *configTrainSettings
	// observability holds the selected speed observability modules and a raw
	// copy of their settings. It is a pointer so Config stays comparable.
	observability *configObservability
}

// LoadConfig reads and validates the configuration file at path, filling
// defaults and resolving paths to absolute form. host.backup-keep defaults to
// 5 and must be at least 1. The optional train section accepts global train
// settings, the global boolean train.enabled (default true) and
// train.projects.<owner/repo> overrides; its keys are validated at the
// train.ValidateValues level only, without reading the database or requiring a
// default target. Train validation runs regardless of train.enabled, so
// invalid train settings fail configuration loading even while disabled.
// The optional observe section validates its keys even while disabled; its
// enabled key defaults to true, observe.metrics defaults to false,
// observe.metrics=true requires observe.enabled=true, and observe.enabled=true
// requires train.enabled=true (set observe.enabled: false when disabling
// train).
// The optional observability section accepts only the otel, otlp and stdout
// mappings; otlp and stdout imply otel, and each selected module's nested keys
// and types are validated by its speed schema.
// The optional peers section accepts only peers.enabled, the global peers
// module switch, which defaults to true.
// Errors are in English and name the file; validation errors of host keys list
// each offending key on its own line with its value and the requirement.
// LoadConfig writes no files and creates no directories. The diagnostics that
// speed writes while loading go to os.Stderr.
func LoadConfig(path string) (Config, error) {
	return loadConfig(path, nil)
}

// loadConfig is LoadConfig with the diagnostics written to configDiagnostics,
// only before it returns; os.Stderr when nil.
func loadConfig(path string, configDiagnostics io.Writer) (Config, error) {
	filePath, err := configAbsolutePath(path)
	if err != nil {
		return Config{}, err
	}
	//nolint:gosec // G304: the configuration path is the user-supplied input of this function.
	data, err := os.ReadFile(filePath)
	if err != nil {
		return Config{}, configReadError(filePath, err)
	}
	tree, err := parseConfigYAML(data)
	if err != nil {
		return Config{}, fmt.Errorf("invalid configuration file %s: %w", filePath, err)
	}
	normalized := normalizeConfigTree(tree)
	observability, observabilityProblems := parseConfigObservability(&normalized)
	if len(observabilityProblems) > 0 {
		problems := append(append([]string(nil), normalized.structural...), observabilityProblems...)
		return Config{}, configInvalidError(filePath, strings.Join(problems, "\n"))
	}
	payload := data
	if normalized.modified {
		payload, err = json.Marshal(normalized.tree)
		if err != nil {
			return Config{}, fmt.Errorf("invalid configuration file %s: %w", filePath, err)
		}
	}

	reg := core.New()
	reg.Register(core.Module{Name: "host", Resources: []any{configSchema()}})
	registerObservabilityConfigModules(reg, observability)
	reg.Register(configyaml.Module())
	reg.Register(core.Module{
		Name:      "host-config-source",
		Resources: []any{config.Source(configBytesSource{data: payload})},
	})
	reader, err := config.LoadWith(context.Background(), reg, []string{"--config", configSourceLocator}, config.LoadOptions{Stderr: configDiagnostics})
	if err != nil {
		return Config{}, configLoadError(filePath, normalized.tree, err)
	}
	if err = validateObservabilityConfigSchemas(reader, observability); err != nil {
		return Config{}, configLoadError(filePath, normalized.tree, err)
	}
	var raw configCarrier
	if err = reader.Decode("", &raw); err != nil {
		return Config{}, configLoadError(filePath, normalized.tree, err)
	}
	loaded, err := validateLoadedConfig(filePath, raw, normalized)
	if err != nil {
		return Config{}, err
	}
	loaded.observability = observability
	return loaded, nil
}

// DataDirOf reads only host.data-dir from the configuration file at path,
// applying its default and resolving it to an absolute path. Every other key,
// including unknown or invalid ones, is ignored. It returns an error when the
// file cannot be read or parsed, or when the data directory value is invalid;
// it writes no files and creates no directories.
func DataDirOf(path string) (string, error) {
	filePath, err := configAbsolutePath(path)
	if err != nil {
		return "", err
	}
	//nolint:gosec // G304: the configuration path is the user-supplied input of this function.
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", configReadError(filePath, err)
	}
	tree, err := parseConfigYAML(data)
	if err != nil {
		return "", fmt.Errorf("invalid configuration file %s: %w", filePath, err)
	}
	value, found := tree["host.data-dir"]
	if !found {
		if hostRaw, ok := tree["host"]; ok && hostRaw != nil {
			hostMap, isMap := hostRaw.(map[string]any)
			if !isMap {
				return "", configInvalidError(filePath, configSectionMappingProblem("host", hostRaw))
			}
			value, found = hostMap["data-dir"]
		}
	}
	if !found || value == nil {
		resolved, expandErr := configExpandPath(configDefaultDataDir)
		if expandErr != nil {
			return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir: invalid value %q: %v", configDefaultDataDir, expandErr))
		}
		return resolved, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir: invalid value %s, must be a path string", configValueText(value)))
	}
	resolved, err := configExpandPath(text)
	if err != nil {
		return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir: invalid value %q: %v", text, err))
	}
	return resolved, nil
}

type configListener struct {
	Address      string        `config:"address"`
	WriteTimeout time.Duration `config:"write-timeout"`
	DrainTimeout time.Duration `config:"drain-timeout"`
	// Remain collects keys the schema does not declare so validation can name them.
	Remain map[string]any `config:",remain"`
}

type configCarrier struct {
	Host struct {
		DataDir    string `config:"data-dir"`
		BackupKeep int    `config:"backup-keep"`
	} `config:"host"`
	// Train is a container leaf: its keys are parsed from the raw tree so
	// train.projects.<owner/repo> can be validated here.
	Train    map[string]any `config:"train"`
	External struct {
		PollInterval time.Duration `config:"poll-interval"`
		GitHubAPI    string        `config:"github-api"`
	} `config:"external"`
	Reconcile struct {
		Rules    string        `config:"rules"`
		Interval time.Duration `config:"interval"`
		Grace    time.Duration `config:"grace"`
	} `config:"reconcile"`
	Notify struct {
		Retention time.Duration `config:"retention"`
	} `config:"notify"`
	Session struct {
		OfflineAfter time.Duration `config:"offline-after"`
	} `config:"session"`
	Telemetry struct {
		Retention time.Duration `config:"retention"`
	} `config:"telemetry"`
	Observe struct {
		Enabled        bool          `config:"enabled"`
		PageSize       int           `config:"page-size"`
		ReportWindow   time.Duration `config:"report-window"`
		Metrics        bool          `config:"metrics"`
		MetricsTimeout time.Duration `config:"metrics-timeout"`
	} `config:"observe"`
	Peers struct {
		Enabled bool `config:"enabled"`
	} `config:"peers"`
	HTTP struct {
		Listeners map[string]configListener `config:"listeners"`
	} `config:"http"`
	Log struct {
		Level string `config:"level"`
	} `config:"log"`
}

func defaultConfigCarrier() configCarrier {
	var c configCarrier
	c.Host.DataDir = configDefaultDataDir
	c.Host.BackupKeep = configDefaultBackupKeep
	c.External.PollInterval = configDefaultPollInterval
	c.External.GitHubAPI = configDefaultGitHubAPI
	c.Reconcile.Interval = configDefaultInterval
	c.Reconcile.Grace = configDefaultGrace
	c.Notify.Retention = configDefaultRetention
	c.Session.OfflineAfter = configDefaultOfflineAfter
	c.Telemetry.Retention = configDefaultTelemetry
	c.Observe.Enabled = true
	c.Observe.PageSize = configDefaultObservePageSize
	c.Observe.ReportWindow = configDefaultObserveReportWindow
	c.Observe.MetricsTimeout = configDefaultObserveMetricsTimeout
	c.Peers.Enabled = true
	c.Log.Level = configDefaultLogLevel
	return c
}

func configSchema() config.Schema {
	proto := defaultConfigCarrier()
	paths := []string{
		"host.data-dir",
		"host.backup-keep",
		"train",
		"external.poll-interval",
		"external.github-api",
		"reconcile.rules",
		"reconcile.interval",
		"reconcile.grace",
		"notify.retention",
		"session.offline-after",
		"telemetry.retention",
		"observe.enabled",
		"observe.page-size",
		"observe.report-window",
		"observe.metrics",
		"observe.metrics-timeout",
		"peers.enabled",
		"http.listeners",
		"log.level",
	}
	items := make(map[string]config.Item, len(paths))
	for _, path := range paths {
		items[path] = config.Item{Origins: config.OriginPrimary}
	}
	return config.Schema{
		Mounts: []config.Mount{{Value: &proto}},
		Items:  items,
	}
}

type configBytesSource struct{ data []byte }

func (configBytesSource) Scheme() string { return configSourceScheme }

func (s configBytesSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return s.data, "yaml", nil
}

func parseConfigYAML(data []byte) (map[string]any, error) {
	for _, res := range configyaml.Module().Resources {
		if format, ok := res.(config.Format); ok {
			return format.Unmarshal(data)
		}
	}
	return nil, errors.New("the speed YAML format provides no parser")
}

func configAbsolutePath(path string) (string, error) {
	expanded, err := configExpandHome(path)
	if err != nil {
		return "", fmt.Errorf("invalid configuration file path %q: %w", path, err)
	}
	absolute, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("cannot determine the absolute path of configuration file %q: %w", path, err)
	}
	return filepath.Clean(absolute), nil
}

func configExpandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, path[2:]), nil
}

func configExpandPath(value string) (string, error) {
	expanded, err := configExpandHome(value)
	if err != nil {
		return "", err
	}
	if expanded == "" || !filepath.IsAbs(expanded) {
		return "", errConfigPathNotAbsolute
	}
	return filepath.Clean(expanded), nil
}

func configReadError(filePath string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("configuration file %s does not exist: %w", filePath, err)
	}
	return fmt.Errorf("cannot read configuration file %s: %w", filePath, err)
}

func configInvalidError(filePath, line string) error {
	return fmt.Errorf("invalid configuration file %s:\n%s", filePath, line)
}

var configSections = []string{"host", "train", "external", "reconcile", "notify", "session", "telemetry", "observe", "observability", "peers", "http", "log"}

var configListenerDottedKeys = []string{
	"http.listeners.main",
	"http.listeners.main.address",
	"http.listeners.main.write-timeout",
	"http.listeners.main.drain-timeout",
}

type configNormalizedTree struct {
	tree       map[string]any
	structural []string
	invalid    map[string]bool
	modified   bool
}

func normalizeConfigTree(tree map[string]any) configNormalizedTree {
	out := configNormalizedTree{tree: map[string]any{}, invalid: map[string]bool{}}
	for key, value := range tree {
		out.tree[key] = value
	}
	for _, section := range configSections {
		value, ok := out.tree[section]
		if !ok {
			continue
		}
		if value == nil {
			delete(out.tree, section)
			out.modified = true
			continue
		}
		if _, isMap := value.(map[string]any); !isMap {
			out.structural = append(out.structural, configSectionMappingProblem(section, value))
			out.invalid[section] = true
			delete(out.tree, section)
			out.modified = true
		}
	}
	if modified, duplicates := normalizeConfigListenerDotted(out.tree); modified {
		out.modified = true
		out.structural = append(out.structural, duplicates...)
	}
	return out
}

func normalizeConfigListenerDotted(tree map[string]any) (bool, []string) {
	hasDotted := false
	for _, key := range configListenerDottedKeys {
		if _, ok := tree[key]; ok {
			hasDotted = true
			break
		}
	}
	if !hasDotted {
		return false, nil
	}
	if raw, ok := tree["http.listeners"]; ok && raw != nil {
		if _, isMap := raw.(map[string]any); !isMap {
			return false, nil
		}
	}

	var duplicates []string
	addDuplicate := func(key string) {
		duplicates = append(duplicates, fmt.Sprintf("%s: key written twice; write it only once", key))
	}

	listeners := map[string]any{}
	mainProvided := false
	mainFromDotted := false
	var mainValue any
	var mainMap map[string]any

	mergeMainContainer := func(value any) {
		if value == nil {
			return
		}
		if mainProvided {
			addDuplicate("http.listeners.main")
			if incoming, isMap := value.(map[string]any); isMap && mainMap != nil {
				keys := make([]string, 0, len(incoming))
				for key, inner := range incoming {
					if inner != nil {
						keys = append(keys, key)
					}
				}
				sort.Strings(keys)
				for _, key := range keys {
					if existing, exists := mainMap[key]; exists && existing != nil {
						addDuplicate("http.listeners.main." + key)
					}
				}
			}
			return
		}
		mainProvided = true
		if existing, isMap := value.(map[string]any); isMap {
			mainMap = make(map[string]any, len(existing))
			for key, inner := range existing {
				mainMap[key] = inner
			}
			return
		}
		mainValue = value
	}
	mergeMainField := func(key string, value any) {
		if value == nil {
			return
		}
		if mainMap == nil {
			if mainProvided {
				addDuplicate("http.listeners.main." + key)
				return
			}
			mainProvided = true
			mainMap = map[string]any{}
		}
		if existing, exists := mainMap[key]; exists && existing != nil {
			addDuplicate("http.listeners.main." + key)
			return
		}
		mainMap[key] = value
	}
	sawListenersContainer := false
	mergeListeners := func(source map[string]any) {
		if sawListenersContainer {
			addDuplicate("http.listeners")
		}
		sawListenersContainer = true
		names := make([]string, 0, len(source))
		for name, value := range source {
			if value != nil {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			value := source[name]
			if name == "main" {
				mergeMainContainer(value)
				continue
			}
			if _, exists := listeners[name]; exists {
				addDuplicate("http.listeners." + name)
				continue
			}
			listeners[name] = value
		}
	}

	if existing, ok := tree["http.listeners"].(map[string]any); ok {
		mergeListeners(existing)
	}
	if httpRaw, ok := tree["http"].(map[string]any); ok {
		if raw, exists := httpRaw["listeners"]; exists {
			switch nested := raw.(type) {
			case nil:
				delete(httpRaw, "listeners")
			case map[string]any:
				mergeListeners(nested)
				delete(httpRaw, "listeners")
			}
			if len(httpRaw) == 0 {
				delete(tree, "http")
			}
		}
	}

	if value, ok := tree["http.listeners.main"]; ok {
		delete(tree, "http.listeners.main")
		if value != nil {
			mainFromDotted = true
			mergeMainContainer(value)
		}
	}
	for _, key := range configListenerDottedKeys[1:] {
		value, ok := tree[key]
		if !ok {
			continue
		}
		delete(tree, key)
		if value == nil {
			continue
		}
		mainFromDotted = true
		mergeMainField(strings.TrimPrefix(key, "http.listeners.main."), value)
	}
	if mainProvided {
		if mainMap != nil {
			listeners["main"] = mainMap
		} else if mainFromDotted || mainValue != nil {
			listeners["main"] = mainValue
		}
	}
	if len(listeners) > 0 {
		tree["http.listeners"] = listeners
	}
	return true, duplicates
}

func configSectionMappingProblem(section string, value any) string {
	return fmt.Sprintf("%s: invalid value %s, must be a mapping", section, configValueText(value))
}

const configTypeMismatchFallback = "a value in the configuration has the wrong type"

func configLoadError(filePath string, tree map[string]any, err error) error {
	detail := ""
	switch {
	case errors.Is(err, config.ErrUnknownKey):
		detail = configUnknownKeyDetail(tree, err)
	case errors.Is(err, config.ErrTypeMismatch):
		detail = configTypeMismatchDetail(tree)
		if detail == configTypeMismatchFallback {
			if observabilityDetail := configObservabilityTypeMismatchDetail(tree, err); observabilityDetail != "" {
				detail = observabilityDetail
			}
		}
	case errors.Is(err, config.ErrMissingRequired):
		detail = configObservabilityMissingRequiredDetail(err)
	}
	if detail != "" {
		return fmt.Errorf("invalid configuration file %s: %s; %w", filePath, detail, err)
	}
	return fmt.Errorf("invalid configuration file %s: %w", filePath, err)
}

func configTypeMismatchDetail(tree map[string]any) string {
	type expectedKind int
	const (
		expectString expectedKind = iota
		expectDuration
		expectInt
		expectBool
	)
	ordered := []struct {
		path        string
		kind        expectedKind
		requirement string
	}{
		{path: "host.data-dir", kind: expectString},
		{path: "host.backup-keep", kind: expectInt, requirement: "must be an integer at least 1"},
		{path: "external.poll-interval", kind: expectDuration},
		{path: "external.github-api", kind: expectString},
		{path: "reconcile.rules", kind: expectString},
		{path: "reconcile.interval", kind: expectDuration},
		{path: "reconcile.grace", kind: expectDuration},
		{path: "notify.retention", kind: expectDuration},
		{path: "session.offline-after", kind: expectDuration},
		{path: "telemetry.retention", kind: expectDuration},
		{path: "observe.enabled", kind: expectBool},
		{path: "observe.page-size", kind: expectInt, requirement: "must be an integer between 1 and 1000"},
		{path: "observe.report-window", kind: expectDuration},
		{path: "observe.metrics", kind: expectBool},
		{path: "observe.metrics-timeout", kind: expectDuration},
		{path: "peers.enabled", kind: expectBool},
	}
	for _, item := range ordered {
		value, found := configLookupRaw(tree, item.path)
		if !found || value == nil {
			continue
		}
		switch item.kind {
		case expectString:
			if _, ok := value.(string); !ok {
				return fmt.Sprintf("key %q: value %s has the wrong type", item.path, configValueText(value))
			}
		case expectDuration:
			if detail := configDurationMismatchDetail(item.path, value); detail != "" {
				return detail
			}
		case expectInt:
			if _, isInt := configIntegerValue(value); !isInt {
				return fmt.Sprintf("key %q: value %s has the wrong type; %s", item.path, configValueText(value), item.requirement)
			}
		case expectBool:
			if _, isBool := value.(bool); !isBool {
				return fmt.Sprintf("key %q: value %s has the wrong type; must be true or false", item.path, configValueText(value))
			}
		}
	}
	if listenersRaw, found := configLookupRaw(tree, "http.listeners"); found && listenersRaw != nil {
		listeners, ok := listenersRaw.(map[string]any)
		if !ok {
			return fmt.Sprintf("key %q: value %s has the wrong type", "http.listeners", configValueText(listenersRaw))
		}
		names := make([]string, 0, len(listeners))
		for name := range listeners {
			names = append(names, name)
		}
		sort.Strings(names)
		if mainRaw, hasMain := listeners["main"]; hasMain && mainRaw != nil {
			mainMap, isMap := mainRaw.(map[string]any)
			if !isMap {
				return fmt.Sprintf("key %q: value %s has the wrong type", "http.listeners.main", configValueText(mainRaw))
			}
			if value, ok := mainMap["address"]; ok && value != nil {
				if _, isString := value.(string); !isString {
					return fmt.Sprintf("key %q: value %s has the wrong type", "http.listeners.main.address", configValueText(value))
				}
			}
			for _, key := range []string{"write-timeout", "drain-timeout"} {
				if value, ok := mainMap[key]; ok && value != nil {
					path := "http.listeners.main." + key
					if detail := configDurationMismatchDetail(path, value); detail != "" {
						return detail
					}
				}
			}
		}
		for _, name := range names {
			if name == "main" {
				continue
			}
			value := listeners[name]
			if value == nil {
				continue
			}
			listenerMap, isMap := value.(map[string]any)
			if !isMap {
				return fmt.Sprintf("key %q: value %s has the wrong type", "http.listeners."+name, configValueText(value))
			}
			if address, ok := listenerMap["address"]; ok && address != nil {
				if _, isString := address.(string); !isString {
					return fmt.Sprintf("key %q: value %s has the wrong type", "http.listeners."+name+".address", configValueText(address))
				}
			}
			for _, key := range []string{"write-timeout", "drain-timeout"} {
				if fieldValue, ok := listenerMap[key]; ok && fieldValue != nil {
					if detail := configDurationMismatchDetail("http.listeners."+name+"."+key, fieldValue); detail != "" {
						return detail
					}
				}
			}
		}
	}
	if logRaw, found := configLookupRaw(tree, "log.level"); found && logRaw != nil {
		if _, ok := logRaw.(string); !ok {
			return fmt.Sprintf("key %q: value %s has the wrong type", "log.level", configValueText(logRaw))
		}
	}
	return configTypeMismatchFallback
}

func configDurationMismatchDetail(path string, value any) string {
	text, isString := value.(string)
	if !isString {
		return fmt.Sprintf("key %q: value %s has invalid syntax; %s", path, configValueText(value), configDurationRequirement)
	}
	if _, err := time.ParseDuration(text); err == nil {
		return ""
	}
	if configDurationSyntax.MatchString(text) {
		return fmt.Sprintf("key %q: value %s is outside the representable duration range; %s", path, configValueText(value), configDurationRequirement)
	}
	return fmt.Sprintf("key %q: value %s has invalid syntax; %s", path, configValueText(value), configDurationRequirement)
}

func configUnknownKeyDetail(tree map[string]any, err error) string {
	msg := err.Error()
	key := ""
	for _, marker := range []string{`gives "`, `gives a value at "`} {
		at := strings.Index(msg, marker)
		if at < 0 {
			continue
		}
		rest := msg[at+len(marker):]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			key = rest[:end]
			break
		}
	}
	if key == "" {
		return ""
	}
	value, found := configLookupRaw(tree, key)
	if !found {
		return fmt.Sprintf("unknown key %q", key)
	}
	return fmt.Sprintf("unknown key %q with value %s", key, configValueText(value))
}

func configValueText(value any) string {
	switch v := value.(type) {
	case string:
		return strconv.Quote(v)
	case nil:
		return "null"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func configRawOr(tree map[string]any, path, fallback string) string {
	value, found := configLookupRaw(tree, path)
	if found && value != nil {
		return configValueText(value)
	}
	return fallback
}

func configLookupRaw(tree map[string]any, path string) (any, bool) {
	if tree == nil {
		return nil, false
	}
	if value, ok := tree[path]; ok {
		return value, true
	}
	for at := 0; at < len(path); at++ {
		if path[at] != '.' {
			continue
		}
		section, ok := tree[path[:at]].(map[string]any)
		if !ok {
			continue
		}
		if value, found := configLookupRaw(section, path[at+1:]); found {
			return value, true
		}
	}
	return nil, false
}

func validateLoadedConfig(filePath string, c configCarrier, normalized configNormalizedTree) (Config, error) {
	tree := normalized.tree
	problems := append([]string(nil), normalized.structural...)
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	out := Config{Path: filePath, LogLevel: c.Log.Level, BackupKeep: configDefaultBackupKeep}
	out.External.PollInterval = c.External.PollInterval
	out.External.GitHubAPI = c.External.GitHubAPI
	out.Reconcile.Interval = c.Reconcile.Interval
	out.Reconcile.Grace = c.Reconcile.Grace
	out.Notify.Retention = c.Notify.Retention
	out.Session.OfflineAfter = c.Session.OfflineAfter
	out.Telemetry.Retention = c.Telemetry.Retention
	out.Observe.PageSize = c.Observe.PageSize
	out.Observe.ReportWindow = c.Observe.ReportWindow
	out.Observe.MetricsTimeout = c.Observe.MetricsTimeout

	if !normalized.invalid["host"] {
		if resolved, err := configExpandPath(c.Host.DataDir); err != nil {
			add("host.data-dir: invalid value %q: %v", c.Host.DataDir, err)
		} else {
			out.DataDir = resolved
		}
		if raw, found := configLookupRaw(tree, "host.backup-keep"); found && raw != nil {
			if value, isInt := configIntegerValue(raw); !isInt {
				add("host.backup-keep: invalid value %s, has the wrong type; must be an integer at least 1", configValueText(raw))
			} else if value < 1 {
				add("host.backup-keep: invalid value %s, must be at least 1", configValueText(raw))
			} else {
				out.BackupKeep = value
			}
		}
	}
	if !normalized.invalid["train"] {
		settings, enabled, trainProblems := parseConfigTrain(tree)
		out.train = settings
		out.TrainEnabled = enabled
		for _, problem := range trainProblems {
			problems = append(problems, problem.line)
		}
	}

	if !normalized.invalid["external"] {
		if c.External.PollInterval <= 0 {
			add("external.poll-interval: invalid value %s, must be greater than zero", configRawOr(tree, "external.poll-interval", c.External.PollInterval.String()))
		}
		redacted := configRedactedURL(c.External.GitHubAPI)
		if err := external.ValidateGitHubAPI(c.External.GitHubAPI); err != nil {
			add("external.github-api: invalid value %q: %v", redacted, err)
		}
	}

	if !normalized.invalid["reconcile"] {
		rulesRaw, rulesFound := configLookupRaw(tree, "reconcile.rules")
		switch {
		case !rulesFound || rulesRaw == nil:
			add("reconcile.rules: missing key, must give the path of the rules file")
		default:
			rules, ok := rulesRaw.(string)
			if !ok {
				add("reconcile.rules: invalid value %s, must give the path of the rules file", configValueText(rulesRaw))
				break
			}
			resolved, err := configExpandPath(rules)
			if err != nil {
				add("reconcile.rules: invalid value %q: %v", rules, err)
				break
			}
			if err := checkConfigRulesFile(resolved); err != nil {
				add("reconcile.rules: invalid value %q: %v", rules, err)
				break
			}
			out.Reconcile.Rules = resolved
		}

		if c.Reconcile.Interval <= 0 {
			add("reconcile.interval: invalid value %s, must be greater than zero", configRawOr(tree, "reconcile.interval", c.Reconcile.Interval.String()))
		}
		if c.Reconcile.Grace <= 0 {
			add("reconcile.grace: invalid value %s, must be greater than zero", configRawOr(tree, "reconcile.grace", c.Reconcile.Grace.String()))
		}
	}
	if !normalized.invalid["notify"] && c.Notify.Retention <= 0 {
		add("notify.retention: invalid value %s, must be greater than zero", configRawOr(tree, "notify.retention", c.Notify.Retention.String()))
	}
	if !normalized.invalid["session"] && c.Session.OfflineAfter <= configMinOfflineAfter {
		add("session.offline-after: invalid value %s, must be greater than %s", configRawOr(tree, "session.offline-after", c.Session.OfflineAfter.String()), configMinOfflineAfterText)
	}
	if !normalized.invalid["telemetry"] && c.Telemetry.Retention < configMinTelemetry {
		add("telemetry.retention: invalid value %s, must be at least %s", configRawOr(tree, "telemetry.retention", c.Telemetry.Retention.String()), configMinTelemetryText)
	}

	if !normalized.invalid["observe"] {
		out.Observe.Enabled = c.Observe.Enabled
		out.Observe.Metrics = c.Observe.Metrics
		if c.Observe.PageSize < configObservePageSizeMin || c.Observe.PageSize > configObservePageSizeMax {
			add("observe.page-size: invalid value %s, must be an integer between %d and %d", configRawOr(tree, "observe.page-size", strconv.Itoa(c.Observe.PageSize)), configObservePageSizeMin, configObservePageSizeMax)
		}
		if c.Observe.ReportWindow < configObserveReportWindowMin || c.Observe.ReportWindow > configObserveReportWindowMax {
			add("observe.report-window: invalid value %s, must be between %s and %s", configRawOr(tree, "observe.report-window", c.Observe.ReportWindow.String()), configObserveReportWindowMinText, configObserveReportWindowMaxText)
		}
		if c.Observe.MetricsTimeout <= 0 {
			add("observe.metrics-timeout: invalid value %s, must be greater than zero", configRawOr(tree, "observe.metrics-timeout", c.Observe.MetricsTimeout.String()))
		}
		if c.Observe.Metrics && !c.Observe.Enabled {
			add("observe.metrics: invalid value %s, requires observe.enabled=true", configRawOr(tree, "observe.metrics", "true"))
		}
	}

	if !normalized.invalid["observe"] && !normalized.invalid["train"] &&
		out.Observe.Enabled && !out.TrainEnabled {
		add("observe.enabled: invalid value %s, requires train.enabled=true; set observe.enabled: false when disabling train", configRawOr(tree, "observe.enabled", "true"))
	}

	if !normalized.invalid["peers"] {
		out.Peers.Enabled = c.Peers.Enabled
	}

	if !normalized.invalid["log"] {
		switch c.Log.Level {
		case "debug", "info", "warn", "error":
		default:
			add("log.level: invalid value %q, must be one of debug, info, warn, error", c.Log.Level)
		}
	}

	if !normalized.invalid["http"] {
		validateConfigListeners(tree, c, &out, add)
	}

	if len(problems) > 0 {
		return Config{}, configInvalidError(filePath, strings.Join(problems, "\n"))
	}
	return out, nil
}

func validateConfigListeners(tree map[string]any, c configCarrier, out *Config, add func(string, ...any)) {
	listenersRaw, found := configLookupRaw(tree, "http.listeners")
	if !found || listenersRaw == nil {
		out.Address = configDefaultAddress
		out.WriteTimeout = configDefaultWriteTimeout
		out.Drain = configDefaultDrain
		return
	}
	rawMap, ok := listenersRaw.(map[string]any)
	if !ok {
		add("http.listeners: invalid value %s, must be a mapping that only contains main", configValueText(listenersRaw))
		return
	}

	var unknownListeners []string
	for name := range rawMap {
		if name != "main" {
			unknownListeners = append(unknownListeners, name)
		}
	}
	sort.Strings(unknownListeners)
	for _, name := range unknownListeners {
		add("http.listeners.%s: invalid value %s, unknown listener; only main is accepted", name, configValueText(rawMap[name]))
	}

	mainRaw, hasMain := rawMap["main"]
	mainMap, mainIsMap := mainRaw.(map[string]any)
	if hasMain && mainRaw != nil && !mainIsMap {
		add("http.listeners.main: invalid value %s, must be a mapping with address, write-timeout, drain-timeout", configValueText(mainRaw))
	}
	typedMain := c.HTTP.Listeners["main"]

	if mainMap != nil {
		var unknownKeys []string
		for key := range typedMain.Remain {
			unknownKeys = append(unknownKeys, key)
		}
		sort.Strings(unknownKeys)
		for _, key := range unknownKeys {
			add("http.listeners.main.%s: invalid value %s, unknown key; only address, write-timeout, drain-timeout are accepted", key, configValueText(typedMain.Remain[key]))
		}
	}

	present := func(key string) bool {
		if mainMap == nil {
			return false
		}
		value, ok := mainMap[key]
		return ok && value != nil
	}
	const missing = "missing; when http.listeners is written, address, write-timeout and drain-timeout under main are all required"

	if !present("address") {
		add("http.listeners.main.address: %s", missing)
	} else if err := validateConfigAddress(typedMain.Address, configMachineHostname()); err != nil {
		add("http.listeners.main.address: invalid value %q: %v", typedMain.Address, err)
	} else {
		out.Address = typedMain.Address
	}

	if !present("write-timeout") {
		add("http.listeners.main.write-timeout: %s", missing)
	} else if typedMain.WriteTimeout <= 0 {
		add("http.listeners.main.write-timeout: invalid value %s, must be greater than zero", configRawOr(tree, "http.listeners.main.write-timeout", typedMain.WriteTimeout.String()))
	} else {
		out.WriteTimeout = typedMain.WriteTimeout
	}

	if !present("drain-timeout") {
		add("http.listeners.main.drain-timeout: %s", missing)
	} else if typedMain.DrainTimeout <= 0 {
		add("http.listeners.main.drain-timeout: invalid value %s, must be greater than zero", configRawOr(tree, "http.listeners.main.drain-timeout", typedMain.DrainTimeout.String()))
	} else {
		out.Drain = typedMain.DrainTimeout
	}
}

func checkConfigRulesFile(path string) error {
	//nolint:gosec // G304: the rules path comes from the configuration file being validated.
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("file does not exist")
		}
		return fmt.Errorf("cannot read: %w", err)
	}
	if info.IsDir() {
		return errors.New("must be a file, not a directory")
	}
	return nil
}

func configRedactedURL(raw string) string {
	const schemeSeparator = "://"
	start := strings.Index(raw, schemeSeparator)
	if start < 0 {
		if colon := strings.IndexByte(raw, ':'); colon >= 0 {
			if at := strings.IndexByte(raw[colon+1:], '@'); at >= 0 {
				return raw[:colon+1] + "xxxxx" + raw[colon+1+at:]
			}
		}
		return raw
	}
	start += len(schemeSeparator)
	end := len(raw)
	if offset := strings.IndexAny(raw[start:], "/?#"); offset >= 0 {
		end = start + offset
	}
	authority := raw[start:end]
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return raw
	}
	return raw[:start] + "xxxxx" + authority[at:] + raw[end:]
}

func configMachineHostname() string {
	name, err := configLocalHostname()
	if err != nil {
		return ""
	}
	return name
}

const configHostRequirement = "the host must be an IP address, localhost, or the local hostname"

func validateConfigAddress(address, localHostname string) error {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("must be a listen address in host:port form")
	}
	if host == "" {
		return errors.New("host must not be empty; it must be an IP address, localhost, or the local hostname")
	}
	if !validConfigHost(host, localHostname) {
		return errors.New(configHostRequirement)
	}
	if !configAllASCIIDigits(portText) {
		return errors.New("port must be an integer from 1 to 65535")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("port must be an integer from 1 to 65535")
	}
	return nil
}

func validConfigHost(host, localHostname string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	trimmed := strings.TrimSuffix(host, ".")
	if trimmed == "" {
		return false
	}
	labels := strings.Split(trimmed, ".")
	if configAllASCIIDigits(labels[len(labels)-1]) {
		return false
	}
	if strings.EqualFold(trimmed, "localhost") {
		return true
	}
	local := strings.TrimSuffix(localHostname, ".")
	return local != "" && strings.EqualFold(trimmed, local)
}

func configAllASCIIDigits(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

// EffectiveTrainConfig returns the effective train configuration for project.
// It starts from train.DefaultConfig, sets DefaultTarget to project.Target,
// applies the global train settings and then the train.projects override whose
// key matches project.Name case-insensitively, normalizes, and validates the
// result. Unmatched project overrides have no effect. Returned slices and
// pointers are copies, so changing the result cannot change c. Validation
// errors are *apperr.Error values with Code apperr.ConfigError and
// train.<field> keys. The method is pure and independent of TrainEnabled; the
// host passes it to the train module only when train.enabled is true.
func (c Config) EffectiveTrainConfig(project external.Project) (train.Config, error) {
	cfg := train.DefaultConfig()
	cfg.DefaultTarget = project.Target
	if c.train != nil {
		applyConfigTrainOverride(&cfg, c.train.global)
		for _, override := range c.train.projects {
			if strings.EqualFold(override.name, project.Name) {
				applyConfigTrainOverride(&cfg, override.override)
				break
			}
		}
	}
	normalized := cfg.Normalize()
	if err := normalized.Validate(); err != nil {
		return train.Config{}, err
	}
	return normalized, nil
}

type configTrainOverride struct {
	allowedTargetsSet      bool
	allowedTargets         []string
	maxTargetsSet          bool
	maxTargets             int
	trainCapacitySet       bool
	trainCapacity          int
	pollIntervalSet        bool
	pollInterval           time.Duration
	failureTimeoutSet      bool
	failureTimeout         time.Duration
	submitWindowTimeoutSet bool
	submitWindowTimeout    time.Duration
	maxConcurrentJobsSet   bool
	maxConcurrentJobs      *int
	selfHostedLabelsSet    bool
	selfHostedLabels       []string
	historyRetentionSet    bool
	historyRetention       time.Duration
	eventRetentionSet      bool
	eventRetention         time.Duration
	cleanupIntervalSet     bool
	cleanupInterval        time.Duration
}

func (o configTrainOverride) empty() bool {
	return !o.allowedTargetsSet && !o.maxTargetsSet && !o.trainCapacitySet &&
		!o.pollIntervalSet && !o.failureTimeoutSet && !o.submitWindowTimeoutSet &&
		!o.maxConcurrentJobsSet && !o.selfHostedLabelsSet && !o.historyRetentionSet &&
		!o.eventRetentionSet && !o.cleanupIntervalSet
}

type configTrainProject struct {
	name     string
	override configTrainOverride
}

type configTrainSettings struct {
	global   configTrainOverride
	projects []configTrainProject
}

type configTrainProblem struct {
	key  string
	line string
}

var configTrainGlobalKeys = []string{
	"allowed-targets",
	"cleanup-interval",
	"enabled",
	"event-retention",
	"failure-timeout",
	"history-retention",
	"max-concurrent-jobs",
	"max-targets",
	"poll-interval",
	"projects",
	"self-hosted-labels",
	"submit-window-timeout",
	"train-capacity",
}

var configTrainProjectKeys = []string{
	"allowed-targets",
	"cleanup-interval",
	"event-retention",
	"failure-timeout",
	"history-retention",
	"max-concurrent-jobs",
	"max-targets",
	"poll-interval",
	"self-hosted-labels",
	"submit-window-timeout",
	"train-capacity",
}

func parseConfigTrain(tree map[string]any) (*configTrainSettings, bool, []configTrainProblem) {
	raw, found := configLookupRaw(tree, "train")
	if !found || raw == nil {
		return nil, true, nil
	}
	section, ok := raw.(map[string]any)
	if !ok {
		return nil, false, nil
	}
	var problems []configTrainProblem
	enabled := true
	global, projects := parseConfigTrainSection("train", section, true, &enabled, &problems)
	settings := &configTrainSettings{global: global, projects: projects}
	if global.empty() && len(projects) == 0 {
		settings = nil
	}
	return settings, enabled, sortConfigTrainProblems(problems)
}

func parseConfigTrainSection(prefix string, section map[string]any, allowProjects bool, enabled *bool, problems *[]configTrainProblem) (configTrainOverride, []configTrainProject) {
	var override configTrainOverride
	var projects []configTrainProject
	keys := make([]string, 0, len(section))
	for key := range section {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		raw := section[key]
		fullKey := prefix + "." + key
		switch key {
		case "enabled":
			if !allowProjects {
				configTrainAddUnknownKeyProblem(problems, fullKey, key, raw, allowProjects)
				continue
			}
			value, ok := raw.(bool)
			if !ok {
				configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be true or false", configValueText(raw))
				continue
			}
			if enabled != nil {
				*enabled = value
			}
		case "allowed-targets":
			if raw == nil {
				continue
			}
			list, ok := parseConfigTrainStringList(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.allowedTargetsSet = true
			override.allowedTargets = list
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.AllowedTargets = configCloneStrings(list)
			}, problems)
		case "max-targets":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainInt(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.maxTargetsSet = true
			override.maxTargets = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.MaxTargets = value
			}, problems)
		case "train-capacity":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainInt(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.trainCapacitySet = true
			override.trainCapacity = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.TrainCapacity = value
			}, problems)
		case "poll-interval":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.pollIntervalSet = true
			override.pollInterval = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.PollInterval = value
			}, problems)
		case "failure-timeout":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.failureTimeoutSet = true
			override.failureTimeout = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.FailureTimeout = value
			}, problems)
		case "submit-window-timeout":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.submitWindowTimeoutSet = true
			override.submitWindowTimeout = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.SubmitWindowTimeout = value
			}, problems)
		case "max-concurrent-jobs":
			if raw == nil {
				override.maxConcurrentJobsSet = true
				override.maxConcurrentJobs = nil
				continue
			}
			value, ok := parseConfigTrainInt(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.maxConcurrentJobsSet = true
			override.maxConcurrentJobs = &value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				copied := value
				c.MaxConcurrentJobs = &copied
			}, problems)
		case "self-hosted-labels":
			if raw == nil {
				continue
			}
			list, ok := parseConfigTrainStringList(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.selfHostedLabelsSet = true
			override.selfHostedLabels = list
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.SelfHostedLabels = configCloneStrings(list)
			}, problems)
		case "history-retention":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.historyRetentionSet = true
			override.historyRetention = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.HistoryRetention = value
			}, problems)
		case "event-retention":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.eventRetentionSet = true
			override.eventRetention = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.EventRetention = value
			}, problems)
		case "cleanup-interval":
			if raw == nil {
				continue
			}
			value, ok := parseConfigTrainDuration(fullKey, raw, problems)
			if !ok {
				continue
			}
			override.cleanupIntervalSet = true
			override.cleanupInterval = value
			configTrainValidate(prefix, key, raw, func(c *train.Config) {
				c.CleanupInterval = value
			}, problems)
		case "projects":
			if !allowProjects {
				configTrainAddProblem(problems, fullKey, "invalid value %s, unknown key; nested projects are not supported", configValueText(raw))
				continue
			}
			if raw == nil {
				continue
			}
			mapping, ok := raw.(map[string]any)
			if !ok {
				configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be a mapping of owner/repo to train settings", configValueText(raw))
				continue
			}
			projects = parseConfigTrainProjects(mapping, problems)
		default:
			configTrainAddUnknownKeyProblem(problems, fullKey, key, raw, allowProjects)
		}
	}
	return override, projects
}

func configTrainAddUnknownKeyProblem(problems *[]configTrainProblem, fullKey, key string, raw any, allowProjects bool) {
	allowed := configTrainProjectKeys
	if allowProjects {
		allowed = configTrainGlobalKeys
	}
	detail := fmt.Sprintf("unknown key; only %s are accepted", strings.Join(allowed, ", "))
	if key == "default-target" {
		detail = "unknown key; default-target is not supported and the effective default target is the project target branch"
	}
	configTrainAddProblem(problems, fullKey, "invalid value %s, %s", configValueText(raw), detail)
}

func parseConfigTrainProjects(section map[string]any, problems *[]configTrainProblem) []configTrainProject {
	names := make([]string, 0, len(section))
	for name := range section {
		names = append(names, name)
	}
	sort.Strings(names)
	seen := make(map[string]string, len(names))
	projects := make([]configTrainProject, 0, len(names))
	for _, name := range names {
		raw := section[name]
		fullKey := "train.projects." + name
		if !external.ValidProjectName(name) {
			configTrainAddProblem(problems, fullKey, "invalid value %s, project key must be a valid owner/repo name", configValueText(name))
			continue
		}
		lower := strings.ToLower(name)
		if first, duplicate := seen[lower]; duplicate {
			configTrainAddProblem(problems, "train.projects", "duplicate project key %s conflicts with %s; project keys are case-insensitive", configValueText(name), configValueText(first))
			continue
		}
		seen[lower] = name
		if raw == nil {
			projects = append(projects, configTrainProject{name: name})
			continue
		}
		mapping, ok := raw.(map[string]any)
		if !ok {
			configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be a mapping of train settings", configValueText(raw))
			continue
		}
		override, _ := parseConfigTrainSection(fullKey, mapping, false, nil, problems)
		projects = append(projects, configTrainProject{name: name, override: override})
	}
	return projects
}

func parseConfigTrainStringList(fullKey string, raw any, problems *[]configTrainProblem) ([]string, bool) {
	switch values := raw.(type) {
	case []any:
		list := make([]string, 0, len(values))
		for _, item := range values {
			text, ok := item.(string)
			if !ok {
				configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be a list of strings", configValueText(raw))
				return nil, false
			}
			list = append(list, text)
		}
		return list, true
	case []string:
		return configCloneStrings(values), true
	default:
		configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be a list of strings", configValueText(raw))
		return nil, false
	}
}

func parseConfigTrainInt(fullKey string, raw any, problems *[]configTrainProblem) (int, bool) {
	value, ok := configIntegerValue(raw)
	if !ok {
		configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be an integer", configValueText(raw))
		return 0, false
	}
	return value, true
}

func parseConfigTrainDuration(fullKey string, raw any, problems *[]configTrainProblem) (time.Duration, bool) {
	text, ok := raw.(string)
	if !ok {
		configTrainAddProblem(problems, fullKey, "invalid value %s, has the wrong type; must be a Go duration such as 20s", configValueText(raw))
		return 0, false
	}
	value, err := time.ParseDuration(text)
	if err != nil {
		configTrainAddProblem(problems, fullKey, "invalid value %s, %s", configValueText(raw), configDurationRequirement)
		return 0, false
	}
	return value, true
}

func configTrainValidate(prefix, field string, raw any, set func(*train.Config), problems *[]configTrainProblem) {
	cfg := train.DefaultConfig()
	set(&cfg)
	err := cfg.ValidateValues()
	if err == nil {
		return
	}
	fullKey := prefix + "." + field
	var configErr *apperr.Error
	if errors.As(err, &configErr) && configErr.Code == apperr.ConfigError {
		_, _, reason, ok := configErr.ConfigParts()
		if !ok {
			reason = configErr.Detail
		}
		configTrainAddProblem(problems, fullKey, "invalid value %s, %s", configValueText(raw), reason)
		return
	}
	configTrainAddProblem(problems, fullKey, "invalid value %s, %v", configValueText(raw), err)
}

func configTrainAddProblem(problems *[]configTrainProblem, key, format string, args ...any) {
	*problems = append(*problems, configTrainProblem{key: key, line: fmt.Sprintf("%s: %s", key, fmt.Sprintf(format, args...))})
}

func sortConfigTrainProblems(problems []configTrainProblem) []configTrainProblem {
	sort.SliceStable(problems, func(i, j int) bool {
		if problems[i].key != problems[j].key {
			return problems[i].key < problems[j].key
		}
		return problems[i].line < problems[j].line
	})
	return problems
}

func configIntegerValue(value any) (int, bool) {
	const maxInt = int64(^uint(0) >> 1)
	switch v := value.(type) {
	case int:
		return v, true
	case int8:
		return int(v), true
	case int16:
		return int(v), true
	case int32:
		return int(v), true
	case int64:
		if v < -maxInt-1 || v > maxInt {
			return 0, false
		}
		return int(v), true
	case uint:
		if uint64(v) > uint64(maxInt) {
			return 0, false
		}
		return int(v), true
	case uint8:
		return int(v), true
	case uint16:
		return int(v), true
	case uint32:
		return int(v), true
	case uint64:
		if v > uint64(maxInt) {
			return 0, false
		}
		return int(v), true
	}
	return 0, false
}

func configCloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	copied := make([]string, len(values))
	copy(copied, values)
	return copied
}

func applyConfigTrainOverride(cfg *train.Config, o configTrainOverride) {
	if o.allowedTargetsSet {
		cfg.AllowedTargets = configCloneStrings(o.allowedTargets)
	}
	if o.maxTargetsSet {
		cfg.MaxTargets = o.maxTargets
	}
	if o.trainCapacitySet {
		cfg.TrainCapacity = o.trainCapacity
	}
	if o.pollIntervalSet {
		cfg.PollInterval = o.pollInterval
	}
	if o.failureTimeoutSet {
		cfg.FailureTimeout = o.failureTimeout
	}
	if o.submitWindowTimeoutSet {
		cfg.SubmitWindowTimeout = o.submitWindowTimeout
	}
	if o.maxConcurrentJobsSet {
		if o.maxConcurrentJobs == nil {
			cfg.MaxConcurrentJobs = nil
		} else {
			copied := *o.maxConcurrentJobs
			cfg.MaxConcurrentJobs = &copied
		}
	}
	if o.selfHostedLabelsSet {
		cfg.SelfHostedLabels = configCloneStrings(o.selfHostedLabels)
	}
	if o.historyRetentionSet {
		cfg.HistoryRetention = o.historyRetention
	}
	if o.eventRetentionSet {
		cfg.EventRetention = o.eventRetention
	}
	if o.cleanupIntervalSet {
		cfg.CleanupInterval = o.cleanupInterval
	}
}
