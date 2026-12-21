package testkit

import (
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/train"
)

// Option configures a Harness created by NewHarness or an option change passed to Restart.
type Option func(*options)

type options struct {
	upTo             string
	rules            string
	rulesSet         bool
	config           func(*host.Config)
	plugins          []speeddb.Plugin
	realClock        bool
	train            bool
	modules          func(host.Config, clock.Clock) []core.Module
	timeout          time.Duration
	writableProjects map[string]struct{}
	trainConfig      func(*train.Config)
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

// WithWritableProjects enables writes for the named projects in the fake GitHub
// server and links each sandbox repository as its remote bridge. Projects not
// named stay read-only. Repeated options add projects.
func WithWritableProjects(projects ...string) Option {
	return func(o *options) {
		if o.writableProjects == nil {
			o.writableProjects = make(map[string]struct{}, len(projects))
		}
		for _, project := range projects {
			o.writableProjects[project] = struct{}{}
		}
	}
}

// WithTrain enables the train module through the production train.enabled
// configuration gate. The default Harness leaves TrainEnabled false, so
// DefaultModules omits train exactly as production does; WithTrain sets
// TrainEnabled true after WithConfig and keeps it enabled across Restart.
func WithTrain() Option {
	return func(o *options) { o.train = true }
}

// WithTrainConfig adjusts each project's effective train configuration after
// the host train defaults and any host config train section have been applied.
// host.Config keeps its raw train section unexported, so this option is the
// testkit way to shorten poll intervals or change capacity and allowed targets.
// The update must leave a valid configuration; invalid values fail when the
// project's train runtime is created. A later WithTrainConfig replaces the
// earlier one, and Restart preserves it. The option has no effect when the
// train module is not enabled.
func WithTrainConfig(update func(*train.Config)) Option {
	return func(o *options) { o.trainConfig = update }
}

// withModules replaces the production business modules with modules supplied
// by tests in this package.
func withModules(f func(host.Config, clock.Clock) []core.Module) Option {
	return func(o *options) { o.modules = f }
}

func (o options) clone() options {
	o.plugins = append([]speeddb.Plugin(nil), o.plugins...)
	if o.writableProjects != nil {
		writable := make(map[string]struct{}, len(o.writableProjects))
		for project := range o.writableProjects {
			writable[project] = struct{}{}
		}
		o.writableProjects = writable
	}
	return o
}
