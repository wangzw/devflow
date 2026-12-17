package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

const (
	configDefaultDataDir      = "~/.local/share/devflow"
	configDefaultPollInterval = time.Minute
	configDefaultGitHubAPI    = "https://api.github.com"
	configDefaultInterval     = time.Minute
	configDefaultGrace        = 20 * time.Minute
	configDefaultRetention    = 720 * time.Hour
	configDefaultAddress      = "127.0.0.1:40700"
	configDefaultWriteTimeout = 5 * time.Minute
	configDefaultDrain        = 10 * time.Second
	configDefaultLogLevel     = "info"
)

const (
	configSourceScheme  = "devflow"
	configSourceLocator = "devflow:config"
)

var errConfigPathNotAbsolute = errors.New("必须是绝对路径或以 ~/ 开头")

var configLocalHostname = os.Hostname

var configDurationSyntax = regexp.MustCompile(`^[+-]?(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$`)

const configDurationRequirement = "时长要用 Go 的写法并带单位，例如 5m 或 720h，不支持天"

// Config is the validated configuration loaded from one YAML file. Paths are
// absolute; a value written with a leading ~/ is expanded before it is stored.
type Config struct {
	Path         string
	DataDir      string
	LogLevel     string
	Address      string        // http.listeners.main.address
	WriteTimeout time.Duration // http.listeners.main.write-timeout
	Drain        time.Duration // http.listeners.main.drain-timeout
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
}

// LoadConfig reads and validates the configuration file at path, filling
// defaults and resolving paths to absolute form. Errors are in Chinese and
// name the file; validation errors of host keys list each offending key on its
// own line with its value and the requirement. LoadConfig writes no files and
// creates no directories.
func LoadConfig(path string) (Config, error) {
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
		return Config{}, fmt.Errorf("配置文件 %s 不合法：%w", filePath, err)
	}
	normalized := normalizeConfigTree(tree)
	payload := data
	if normalized.modified {
		payload, err = json.Marshal(normalized.tree)
		if err != nil {
			return Config{}, fmt.Errorf("配置文件 %s 不合法：%w", filePath, err)
		}
	}

	reg := core.New()
	reg.Register(core.Module{Name: "host", Resources: []any{configSchema()}})
	reg.Register(configyaml.Module())
	reg.Register(core.Module{
		Name:      "host-config-source",
		Resources: []any{config.Source(configBytesSource{data: payload})},
	})
	reader, err := config.Load(context.Background(), reg, []string{"--config", configSourceLocator})
	if err != nil {
		return Config{}, configLoadError(filePath, normalized.tree, err)
	}
	var raw configCarrier
	if err := reader.Decode("", &raw); err != nil {
		return Config{}, configLoadError(filePath, normalized.tree, err)
	}
	return validateLoadedConfig(filePath, raw, normalized)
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
		return "", fmt.Errorf("配置文件 %s 不合法：%w", filePath, err)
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
			return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir：值 %q 不合法，%v", configDefaultDataDir, expandErr))
		}
		return resolved, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir：值 %s 不合法，必须是路径字符串", configValueText(value)))
	}
	resolved, err := configExpandPath(text)
	if err != nil {
		return "", configInvalidError(filePath, fmt.Sprintf("host.data-dir：值 %q 不合法，%v", text, err))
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
		DataDir string `config:"data-dir"`
	} `config:"host"`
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
	c.External.PollInterval = configDefaultPollInterval
	c.External.GitHubAPI = configDefaultGitHubAPI
	c.Reconcile.Interval = configDefaultInterval
	c.Reconcile.Grace = configDefaultGrace
	c.Notify.Retention = configDefaultRetention
	c.Log.Level = configDefaultLogLevel
	return c
}

func configSchema() config.Schema {
	proto := defaultConfigCarrier()
	paths := []string{
		"host.data-dir",
		"external.poll-interval",
		"external.github-api",
		"reconcile.rules",
		"reconcile.interval",
		"reconcile.grace",
		"notify.retention",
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
	return nil, errors.New("speed 的 YAML 格式没有提供解析器")
}

func configAbsolutePath(path string) (string, error) {
	expanded, err := configExpandHome(path)
	if err != nil {
		return "", fmt.Errorf("配置文件路径 %q 不合法：%w", path, err)
	}
	absolute, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("无法确定配置文件 %q 的绝对路径：%w", path, err)
	}
	return filepath.Clean(absolute), nil
}

func configExpandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法取得主目录：%w", err)
	}
	return filepath.Join(home, path[2:]), nil
}

func configExpandPath(value string) (string, error) {
	expanded := value
	if strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("无法取得主目录：%w", err)
		}
		expanded = filepath.Join(home, value[2:])
	}
	if value == "" || !filepath.IsAbs(expanded) {
		return "", errConfigPathNotAbsolute
	}
	return filepath.Clean(expanded), nil
}

func configReadError(filePath string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("配置文件 %s 不存在：%w", filePath, err)
	}
	return fmt.Errorf("读取配置文件 %s 失败：%w", filePath, err)
}

func configInvalidError(filePath, line string) error {
	return fmt.Errorf("配置文件 %s 不合法：\n%s", filePath, line)
}

var configSections = []string{"host", "external", "reconcile", "notify", "http", "log"}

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
		duplicates = append(duplicates, fmt.Sprintf("%s：同一个键写了两次，只能写一次", key))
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
	return fmt.Sprintf("%s：值 %s 不合法，必须是映射", section, configValueText(value))
}

func configLoadError(filePath string, tree map[string]any, err error) error {
	detail := ""
	switch {
	case errors.Is(err, config.ErrUnknownKey):
		detail = configUnknownKeyDetail(tree, err)
	case errors.Is(err, config.ErrTypeMismatch):
		detail = configTypeMismatchDetail(tree)
	}
	if detail != "" {
		return fmt.Errorf("配置文件 %s 不合法：%s；%w", filePath, detail, err)
	}
	return fmt.Errorf("配置文件 %s 不合法：%w", filePath, err)
}

func configTypeMismatchDetail(tree map[string]any) string {
	type expectedKind int
	const (
		expectString expectedKind = iota
		expectDuration
	)
	ordered := []struct {
		path string
		kind expectedKind
	}{
		{"host.data-dir", expectString},
		{"external.poll-interval", expectDuration},
		{"external.github-api", expectString},
		{"reconcile.rules", expectString},
		{"reconcile.interval", expectDuration},
		{"reconcile.grace", expectDuration},
		{"notify.retention", expectDuration},
	}
	for _, item := range ordered {
		value, found := configLookupRaw(tree, item.path)
		if !found || value == nil {
			continue
		}
		switch item.kind {
		case expectString:
			if _, ok := value.(string); !ok {
				return fmt.Sprintf("键 %q 的值 %s 类型不合法", item.path, configValueText(value))
			}
		case expectDuration:
			if detail := configDurationMismatchDetail(item.path, value); detail != "" {
				return detail
			}
		}
	}
	if listenersRaw, found := configLookupRaw(tree, "http.listeners"); found && listenersRaw != nil {
		listeners, ok := listenersRaw.(map[string]any)
		if !ok {
			return fmt.Sprintf("键 %q 的值 %s 类型不合法", "http.listeners", configValueText(listenersRaw))
		}
		names := make([]string, 0, len(listeners))
		for name := range listeners {
			names = append(names, name)
		}
		sort.Strings(names)
		if mainRaw, hasMain := listeners["main"]; hasMain && mainRaw != nil {
			mainMap, isMap := mainRaw.(map[string]any)
			if !isMap {
				return fmt.Sprintf("键 %q 的值 %s 类型不合法", "http.listeners.main", configValueText(mainRaw))
			}
			if value, ok := mainMap["address"]; ok && value != nil {
				if _, isString := value.(string); !isString {
					return fmt.Sprintf("键 %q 的值 %s 类型不合法", "http.listeners.main.address", configValueText(value))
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
				return fmt.Sprintf("键 %q 的值 %s 类型不合法", "http.listeners."+name, configValueText(value))
			}
			if address, ok := listenerMap["address"]; ok && address != nil {
				if _, isString := address.(string); !isString {
					return fmt.Sprintf("键 %q 的值 %s 类型不合法", "http.listeners."+name+".address", configValueText(address))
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
			return fmt.Sprintf("键 %q 的值 %s 类型不合法", "log.level", configValueText(logRaw))
		}
	}
	return "配置中某个值的类型不合法"
}

func configDurationMismatchDetail(path string, value any) string {
	text, isString := value.(string)
	if !isString {
		return fmt.Sprintf("键 %q 的值 %s 写法不合法，%s", path, configValueText(value), configDurationRequirement)
	}
	if _, err := time.ParseDuration(text); err == nil {
		return ""
	}
	if configDurationSyntax.MatchString(text) {
		return fmt.Sprintf("键 %q 的值 %s 超出时长可表示的范围，%s", path, configValueText(value), configDurationRequirement)
	}
	return fmt.Sprintf("键 %q 的值 %s 写法不合法，%s", path, configValueText(value), configDurationRequirement)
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
		return fmt.Sprintf("不认识的键 %q", key)
	}
	return fmt.Sprintf("不认识的键 %q，值 %s", key, configValueText(value))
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

	out := Config{Path: filePath, LogLevel: c.Log.Level}
	out.External.PollInterval = c.External.PollInterval
	out.External.GitHubAPI = c.External.GitHubAPI
	out.Reconcile.Interval = c.Reconcile.Interval
	out.Reconcile.Grace = c.Reconcile.Grace
	out.Notify.Retention = c.Notify.Retention

	if !normalized.invalid["host"] {
		if resolved, err := configExpandPath(c.Host.DataDir); err != nil {
			add("host.data-dir：值 %q 不合法，%v", c.Host.DataDir, err)
		} else {
			out.DataDir = resolved
		}
	}

	if !normalized.invalid["external"] {
		if c.External.PollInterval <= 0 {
			add("external.poll-interval：值 %s 不合法，必须大于零", configRawOr(tree, "external.poll-interval", c.External.PollInterval.String()))
		}
		redacted := configRedactedURL(c.External.GitHubAPI)
		if err := validateConfigGitHubAPI(c.External.GitHubAPI); err != nil {
			add("external.github-api：值 %q 不合法，%v", redacted, err)
		}
	}

	if !normalized.invalid["reconcile"] {
		rulesRaw, rulesFound := configLookupRaw(tree, "reconcile.rules")
		switch {
		case !rulesFound || rulesRaw == nil:
			add("reconcile.rules：缺少这个键，必须给出规则文件的路径")
		default:
			rules, ok := rulesRaw.(string)
			if !ok {
				add("reconcile.rules：值 %s 不合法，必须给出规则文件的路径", configValueText(rulesRaw))
				break
			}
			resolved, err := configExpandPath(rules)
			if err != nil {
				add("reconcile.rules：值 %q 不合法，%v", rules, err)
				break
			}
			if err := checkConfigRulesFile(resolved); err != nil {
				add("reconcile.rules：值 %q 不合法，%v", rules, err)
				break
			}
			out.Reconcile.Rules = resolved
		}

		if c.Reconcile.Interval <= 0 {
			add("reconcile.interval：值 %s 不合法，必须大于零", configRawOr(tree, "reconcile.interval", c.Reconcile.Interval.String()))
		}
		if c.Reconcile.Grace <= 0 {
			add("reconcile.grace：值 %s 不合法，必须大于零", configRawOr(tree, "reconcile.grace", c.Reconcile.Grace.String()))
		}
	}
	if !normalized.invalid["notify"] && c.Notify.Retention <= 0 {
		add("notify.retention：值 %s 不合法，必须大于零", configRawOr(tree, "notify.retention", c.Notify.Retention.String()))
	}

	if !normalized.invalid["log"] {
		switch c.Log.Level {
		case "debug", "info", "warn", "error":
		default:
			add("log.level：值 %q 不合法，必须是 debug、info、warn、error 之一", c.Log.Level)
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
		add("http.listeners：值 %s 不合法，必须是一个映射，只能写 main", configValueText(listenersRaw))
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
		add("http.listeners.%s：值 %s 不合法，不认识的监听，只接受 main", name, configValueText(rawMap[name]))
	}

	mainRaw, hasMain := rawMap["main"]
	mainMap, mainIsMap := mainRaw.(map[string]any)
	if hasMain && mainRaw != nil && !mainIsMap {
		add("http.listeners.main：值 %s 不合法，必须是一个映射，包含 address、write-timeout、drain-timeout", configValueText(mainRaw))
	}
	typedMain := c.HTTP.Listeners["main"]

	if mainMap != nil {
		var unknownKeys []string
		for key := range typedMain.Remain {
			unknownKeys = append(unknownKeys, key)
		}
		sort.Strings(unknownKeys)
		for _, key := range unknownKeys {
			add("http.listeners.main.%s：值 %s 不合法，不认识的键，只接受 address、write-timeout、drain-timeout", key, configValueText(typedMain.Remain[key]))
		}
	}

	present := func(key string) bool {
		if mainMap == nil {
			return false
		}
		value, ok := mainMap[key]
		return ok && value != nil
	}
	const missing = "缺少这一项，写了 http.listeners 时 main 下的 address、write-timeout、drain-timeout 都要写出"

	if !present("address") {
		add("http.listeners.main.address：%s", missing)
	} else if err := validateConfigAddress(typedMain.Address, configMachineHostname()); err != nil {
		add("http.listeners.main.address：值 %q 不合法，%v", typedMain.Address, err)
	} else {
		out.Address = typedMain.Address
	}

	if !present("write-timeout") {
		add("http.listeners.main.write-timeout：%s", missing)
	} else if typedMain.WriteTimeout <= 0 {
		add("http.listeners.main.write-timeout：值 %s 不合法，必须大于零", configRawOr(tree, "http.listeners.main.write-timeout", typedMain.WriteTimeout.String()))
	} else {
		out.WriteTimeout = typedMain.WriteTimeout
	}

	if !present("drain-timeout") {
		add("http.listeners.main.drain-timeout：%s", missing)
	} else if typedMain.DrainTimeout <= 0 {
		add("http.listeners.main.drain-timeout：值 %s 不合法，必须大于零", configRawOr(tree, "http.listeners.main.drain-timeout", typedMain.DrainTimeout.String()))
	} else {
		out.Drain = typedMain.DrainTimeout
	}
}

func checkConfigRulesFile(path string) error {
	//nolint:gosec // G304: the rules path comes from the configuration file being validated.
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("文件不存在")
		}
		return fmt.Errorf("无法读取：%w", err)
	}
	if info.IsDir() {
		return errors.New("不能是目录，必须是一个文件")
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

const configGitHubAPIRequirement = "只接受 https://api.github.com，或主机是本机回环地址（127.0.0.0/8、::1、localhost）的 http 或 https 地址"

func validateConfigGitHubAPI(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("必须是 http 或 https 的地址")
	}
	if parsed.User != nil {
		return errors.New("不能包含用户信息")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return errors.New("不能包含查询参数")
	}
	if parsed.Fragment != "" {
		return errors.New("不能包含片段")
	}
	if portText := parsed.Port(); portText != "" {
		if !configAllASCIIDigits(portText) {
			return errors.New("端口必须是 1 至 65535 的整数")
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("端口必须是 1 至 65535 的整数")
		}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "api.github.com" {
		if parsed.Scheme != "https" {
			return errors.New(configGitHubAPIRequirement)
		}
		return nil
	}
	if configLoopbackHost(host) {
		return nil
	}
	return errors.New(configGitHubAPIRequirement)
}

func configLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func configMachineHostname() string {
	name, err := configLocalHostname()
	if err != nil {
		return ""
	}
	return name
}

const configHostRequirement = "主机部分必须是 IP 地址、localhost 或本机主机名"

func validateConfigAddress(address, localHostname string) error {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("必须是 主机:端口 形式的监听地址")
	}
	if host == "" {
		return errors.New("主机部分不能为空，必须是 IP 地址、localhost 或本机主机名")
	}
	if !validConfigHost(host, localHostname) {
		return errors.New(configHostRequirement)
	}
	if !configAllASCIIDigits(portText) {
		return errors.New("端口必须是 1 至 65535 的整数")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("端口必须是 1 至 65535 的整数")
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
