package testkit

import (
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/observability"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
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
	clockStart       time.Time
	train            bool
	peers            *FakePeers
	peersSet         bool
	modules          func(host.Config, clock.Clock) []core.Module
	timeout          time.Duration
	writableProjects map[string]struct{}
	trainConfig      func(*train.Config)
	recorder         metrics.Recorder
	meterProvider    observability.MeterProvider
	manualReader     *sdkmetric.ManualReader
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

// WithConfig adjusts the configuration after the Harness baseline defaults are
// filled in, including TrainEnabled and Observe.Enabled set to false.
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

// WithClockStart sets the manual clock's initial time, keeping the location of
// start. Without it the manual clock starts at 2026-01-05 01:00:00 UTC. It has
// no effect with WithRealClock.
func WithClockStart(start time.Time) Option {
	return func(o *options) { o.clockStart = start }
}

// WithTimeout sets the real-time limit for Settle, WaitFor, WaitNotify and
// WaitPeersMessage. A positive duration is used as given, without scaling; a
// non-positive duration keeps the default of ten seconds widened at call time
// by coretest.Scale.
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

// WithPeers injects p as the peers.Service provided to the modules assembled
// by the Harness and enables peers semantics without touching the real Broker.
// The Harness baseline has peers disabled. WithPeers(nil) explicitly disables
// peers and removes the fake, while Restart without WithPeers preserves the
// previous fake and option.
func WithPeers(p *FakePeers) Option {
	return func(o *options) {
		o.peers = p
		o.peersSet = true
	}
}

// WithTrain enables the train module through the production train.enabled
// configuration gate. Production LoadConfig defaults TrainEnabled and
// Observe.Enabled to true, but the Harness builds its Config explicitly
// baseline-off (TrainEnabled and Observe.Enabled false) for fixture isolation,
// so DefaultModules omits train unless opted in; WithTrain sets TrainEnabled
// true after WithConfig and keeps it enabled across Restart.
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

// WithRecorder injects recorder as the metrics recorder of the assembled
// service. It takes precedence over the production metrics module: the
// Harness sets observe.metrics false after WithConfig, so host does not
// register the production module, and provides recorder through a testkit
// module as metrics.Recorder and, when recorder also implements
// metrics.Reader, as metrics.Reader. WithRecorder does not record to an
// injected MeterProvider on its own; tests that also need ManualReader
// collection record through their own recorder bridge or use one provider
// option. A later WithRecorder replaces an earlier one, Restart preserves it,
// and nil leaves the current choice unchanged.
func WithRecorder(recorder metrics.Recorder) Option {
	return func(o *options) {
		if recorder != nil {
			o.recorder = recorder
		}
	}
}

// WithMeterProvider injects provider as the observability MeterProvider
// available to modules assembled by the Harness. The caller owns provider and
// the Harness does not shut it down. A later WithMeterProvider replaces an
// earlier one, Restart preserves it, and nil leaves the current choice
// unchanged. WithMeterProvider and WithManualReader cannot both be in effect:
// Start and Restart fail the test when both are set.
func WithMeterProvider(provider observability.MeterProvider) Option {
	return func(o *options) {
		if provider != nil {
			o.meterProvider = provider
		}
	}
}

// WithManualReader injects reader into a MeterProvider the Harness creates
// with sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)) and provides to
// modules assembled by the Harness. The Harness shuts down that provider, which
// also shuts down reader, during cleanup and when Restart replaces the option
// with a different reader. While the same reader stays in effect, Restart
// reuses the provider so reader remains collectable. A later WithManualReader
// replaces an earlier one, and nil leaves the current choice unchanged.
// WithManualReader and WithMeterProvider cannot both be in effect: Start and
// Restart fail the test when both are set.
func WithManualReader(reader *sdkmetric.ManualReader) Option {
	return func(o *options) {
		if reader != nil {
			o.manualReader = reader
		}
	}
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
