package testkit

import (
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
)

// Option configures a Harness created by NewHarness or an option change passed to Restart.
type Option func(*options)

type options struct {
	upTo      string
	rules     string
	rulesSet  bool
	config    func(*host.Config)
	plugins   []speeddb.Plugin
	realClock bool
	train     bool
	modules   func(host.Config, clock.Clock) []core.Module
	timeout   time.Duration
}

// UpTo limits assembly to the business modules up to and including module; an
// empty string assembles every module.
func UpTo(module string) Option {
	return func(o *options) { o.upTo = module }
}

// WithRules sets the reconcile rules file. The default is the repository's
// skills/devflow-workflow/rules.yaml.
func WithRules(path string) Option {
	return func(o *options) {
		o.rules = path
		o.rulesSet = true
	}
}

// WithConfig adjusts the configuration after the Harness defaults are filled in.
func WithConfig(f func(*host.Config)) Option {
	return func(o *options) { o.config = f }
}

// WithPlugins sets the GORM plugins installed on every database handle the
// service opens. A later WithPlugins replaces the earlier list.
func WithPlugins(plugins ...speeddb.Plugin) Option {
	return func(o *options) {
		o.plugins = dedupePlugins(plugins)
	}
}

func dedupePlugins(plugins []speeddb.Plugin) []speeddb.Plugin {
	seen := make(map[string]struct{}, len(plugins))
	out := make([]speeddb.Plugin, 0, len(plugins))
	for _, plugin := range plugins {
		if plugin.Plugin == nil {
			out = append(out, plugin)
			continue
		}
		name := plugin.Plugin.Name()
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, plugin)
	}
	return out
}

// WithRealClock uses the system clock instead of the manual clock. Clock and
// Elapse fail the test on such a Harness; Settle remains available.
func WithRealClock() Option {
	return func(o *options) { o.realClock = true }
}

// WithTimeout sets the real-time limit for Settle and WaitFor. The default is
// ten seconds; a non-positive duration keeps the default.
func WithTimeout(limit time.Duration) Option {
	return func(o *options) { o.timeout = limit }
}

// WithTrain includes the production train module in the default module
// assembly. The default Harness excludes train because its background project
// sync and GitHub bootstrap are out of scope for most scenarios.
func WithTrain() Option {
	return func(o *options) { o.train = true }
}

// WithoutModule returns modules without entries named name, preserving order.
// The input slice is not modified.
func WithoutModule(modules []core.Module, name string) []core.Module {
	out := make([]core.Module, 0, len(modules))
	for _, module := range modules {
		if module.Name == name {
			continue
		}
		out = append(out, module)
	}
	return out
}

// withModules replaces the production business modules with modules supplied
// by tests in this package.
func withModules(f func(host.Config, clock.Clock) []core.Module) Option {
	return func(o *options) { o.modules = f }
}

func (o options) clone() options {
	o.plugins = append([]speeddb.Plugin(nil), o.plugins...)
	return o
}
