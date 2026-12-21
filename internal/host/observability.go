package host

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	speedconfig "github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/observability/otel"
	"github.com/vislake/speed/pkg/observability/otlp"
	"github.com/vislake/speed/pkg/observability/stdout"
)

const (
	configObservabilityKeyOTel        = "otel"
	configObservabilityKeyOTLP        = "otlp"
	configObservabilityKeyStdout      = "stdout"
	configDefaultObservabilityService = "devflow"
	configObservabilityServiceNameKey = "service-name"
	configObservabilityUnknownKeyHint = "only otel, otlp, stdout are accepted"
)

// configObservability carries the validated observability flags and a private
// copy of the configured subtree. It is held by pointer so Config stays
// comparable.
type configObservability struct {
	otel    bool
	otlp    bool
	stdout  bool
	section map[string]any
}

func (o *configObservability) enabled() bool {
	return o != nil && (o.otel || o.otlp || o.stdout)
}

// parseConfigObservability validates the optional observability section and
// returns its selection plus a deep copy of the configured subtree. An empty
// section selects nothing and is treated as absent.
func parseConfigObservability(normalized *configNormalizedTree) (*configObservability, []string) {
	raw, found := normalized.tree["observability"]
	if !found || raw == nil {
		return nil, nil
	}
	section, ok := raw.(map[string]any)
	if !ok {
		return nil, []string{configSectionMappingProblem("observability", raw)}
	}
	keys := make([]string, 0, len(section))
	for key := range section {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	obs := &configObservability{}
	var problems []string
	accepted := make(map[string]any, len(section))
	for _, key := range keys {
		value := section[key]
		switch key {
		case configObservabilityKeyOTel, configObservabilityKeyOTLP, configObservabilityKeyStdout:
			child, isMap := value.(map[string]any)
			if !isMap {
				problems = append(problems, fmt.Sprintf("observability.%s: invalid value %s, must be a mapping", key, configValueText(value)))
				continue
			}
			accepted[key] = configCloneObservabilityValue(child)
			switch key {
			case configObservabilityKeyOTel:
				obs.otel = true
			case configObservabilityKeyOTLP:
				obs.otlp = true
				obs.otel = true
			case configObservabilityKeyStdout:
				obs.stdout = true
				obs.otel = true
			}
		default:
			problems = append(problems, fmt.Sprintf("observability.%s: invalid value %s, unknown key; %s", key, configValueText(value), configObservabilityUnknownKeyHint))
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	if len(accepted) == 0 {
		delete(normalized.tree, "observability")
		normalized.modified = true
		return nil, nil
	}
	obs.section = accepted
	return obs, nil
}

func configCloneObservabilityValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = configCloneObservabilityValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = configCloneObservabilityValue(item)
		}
		return out
	case []string:
		out := make([]string, len(v))
		copy(out, v)
		return out
	default:
		return v
	}
}

func configCloneObservabilitySection(section map[string]any) map[string]any {
	if section == nil {
		return nil
	}
	cloned, ok := configCloneObservabilityValue(section).(map[string]any)
	if !ok {
		return nil
	}
	return cloned
}

func registerObservabilityConfigModules(reg *core.Registry, obs *configObservability) {
	if obs == nil {
		return
	}
	if obs.otel {
		reg.Register(otel.Module())
	}
	if obs.otlp {
		reg.Register(otlp.Module())
	}
	if obs.stdout {
		reg.Register(stdout.Module())
	}
}

// validateObservabilityConfigSchemas decodes each selected module's schema so
// unknown nested keys, wrong nested types and missing required nested values
// are judged by the speed module that owns them.
func validateObservabilityConfigSchemas(reader speedconfig.Reader, obs *configObservability) error {
	if obs == nil {
		return nil
	}
	if obs.otel {
		var cfg otel.Config
		if err := reader.Decode(otel.ModuleName, &cfg); err != nil {
			return err
		}
	}
	if obs.otlp {
		var cfg otlp.Config
		if err := reader.Decode(otlp.ModuleName, &cfg); err != nil {
			return err
		}
	}
	if obs.stdout {
		var cfg stdout.Config
		if err := reader.Decode(stdout.ModuleName, &cfg); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) observabilityEnabled() bool {
	return c.observability.enabled()
}

// observabilityModules returns the selected speed observability module names
// in the order otel, otlp, stdout. An implicit otel comes first.
func (c Config) observabilityModules() []string {
	if !c.observability.enabled() {
		return nil
	}
	modules := make([]string, 0, 3)
	if c.observability.otel {
		modules = append(modules, otel.ModuleName)
	}
	if c.observability.otlp {
		modules = append(modules, otlp.ModuleName)
	}
	if c.observability.stdout {
		modules = append(modules, stdout.ModuleName)
	}
	return modules
}

// observabilityRuntimeSection returns a fresh copy of the runtime
// observability configuration document. It injects otel.service-name as
// devflow when missing or empty and leaves every other speed default alone.
func (c Config) observabilityRuntimeSection() (map[string]any, bool) {
	if !c.observability.enabled() {
		return nil, false
	}
	section := configCloneObservabilitySection(c.observability.section)
	otelSection, ok := section[configObservabilityKeyOTel].(map[string]any)
	if !ok {
		otelSection = map[string]any{}
		section[configObservabilityKeyOTel] = otelSection
	}
	serviceName, hasServiceName := otelSection[configObservabilityServiceNameKey]
	keep := false
	if text, isString := serviceName.(string); hasServiceName && isString && text != "" {
		keep = true
	}
	if !keep {
		otelSection[configObservabilityServiceNameKey] = configDefaultObservabilityService
	}
	return section, true
}

var configObservabilityPathPattern = regexp.MustCompile(`"(observability(?:\.[a-z0-9-]+)+)"`)

func configObservabilityErrorPath(err error) string {
	if err == nil {
		return ""
	}
	match := configObservabilityPathPattern.FindStringSubmatch(err.Error())
	if len(match) > 1 {
		return match[1]
	}
	return ""
}

func configObservabilitySensitivePath(path string) bool {
	headers := otlp.ModuleName + ".headers"
	return path == headers || strings.HasPrefix(path, headers+".")
}

func configObservabilityTypeMismatchDetail(tree map[string]any, err error) string {
	path := configObservabilityErrorPath(err)
	if path == "" {
		return ""
	}
	if configObservabilitySensitivePath(path) {
		return fmt.Sprintf("key %q: value has the wrong type; the value is not repeated because it is sensitive", path)
	}
	if value, found := configLookupRaw(tree, path); found && value != nil {
		return fmt.Sprintf("key %q: value %s has the wrong type", path, configValueText(value))
	}
	return fmt.Sprintf("key %q: value has the wrong type", path)
}

func configObservabilityMissingRequiredDetail(err error) string {
	path := configObservabilityErrorPath(err)
	if path == "" {
		return ""
	}
	return fmt.Sprintf("key %q: missing required value", path)
}
