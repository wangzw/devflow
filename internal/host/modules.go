package host

import (
	"io/fs"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/observe"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/train"
)

// moduleConstructors holds the constructors DefaultModules calls. Every
// constructor except changelogDB takes devflow options; changelogDB takes none,
// is always assembled, and uses speed's changelog.db defaults (poll-interval
// 1s, retire-every 1h) with no new devflow configuration key.
type moduleConstructors struct {
	peers       func(peers.Options) core.Module
	external    func(external.Options) core.Module
	session     func(session.Options) core.Module
	train       func(train.ModuleOptions) core.Module
	telemetry   func(telemetry.Options) core.Module
	ledger      func(ledger.Options) core.Module
	changelogDB func() core.Module
	notify      func(notify.Options) core.Module
	reconcile   func(reconcile.Options) core.Module
	stats       func(stats.Options) core.Module
	observe     func(observe.Options) core.Module
	dashboard   func(dashboard.Options) core.Module
	webui       func(fs.FS) core.Module
}

var defaultModuleConstructors = moduleConstructors{
	peers:       peers.Module,
	external:    external.Module,
	session:     session.Module,
	train:       train.Module,
	telemetry:   telemetry.Module,
	ledger:      ledger.Module,
	changelogDB: changelogdb.Module,
	notify:      notify.Module,
	reconcile:   reconcile.Module,
	stats:       stats.Module,
	observe:     observe.Module,
	dashboard:   dashboard.Module,
	webui:       webui.New,
}

// DefaultModules returns the production modules. The assembly order is peers
// (when enabled), external, session, train (when enabled), ledger, changelog.db,
// notify, reconcile, telemetry, stats, observe (when enabled), dashboard and
// webui; speed derives the actual startup and stop order from each module's
// Requires. changelog.db is always assembled between ledger and notify,
// regardless of the peers, train, observe, metrics or retention settings. It
// uses speed's own defaults (poll-interval 1s, retire-every 1h); devflow adds
// no changelog configuration key and writes no changelog section in its
// runtime configuration document.
// When train.enabled is true (the loaded-config default), the train module is
// assembled between session and ledger and serves all registered projects,
// with its startup GitHub bootstrap running asynchronously so module start
// does not wait on GitHub. When train.enabled is false, the train constructor
// is not called and the list is the pre-train baseline order; a database that
// already records shipped train migrations keeps that schema dormant for
// migration checks and fingerprinting without the train runtime module. When
// observe.enabled is true (the loaded-config default and requiring
// train.enabled), the observe module is assembled between stats and
// dashboard; when it is false, the observe constructor is not called, no
// observe or metrics surface is registered and the baseline module list,
// startup order and stop order are unchanged. When peers.enabled is true (the
// loaded-config default), the peers module is assembled first with the data
// directory and clock; when it is false, the peers constructor is not called
// and an existing peers.topic file is left untouched. A zero Config leaves
// peers, train and observe false; only LoadConfig applies the production
// defaults. session.offline-after goes to both the session and the notify
// module; a zero value leaves the session module without offline marking and
// the notify module without its offline-question work.
func DefaultModules(c Config, clk clock.Clock) []core.Module {
	return buildDefaultModules(c, clk, defaultModuleConstructors)
}

func buildDefaultModules(c Config, clk clock.Clock, ctors moduleConstructors) []core.Module {
	var modules []core.Module
	if c.Peers.Enabled {
		modules = append(modules, ctors.peers(peers.Options{
			DataDir: c.DataDir,
			Clock:   clk,
		}))
	}
	modules = append(modules,
		ctors.external(external.Options{
			Clock:        clk,
			PollInterval: c.External.PollInterval,
			GitHubAPI:    c.External.GitHubAPI,
		}),
		ctors.session(session.Options{
			Clock:        clk,
			OfflineAfter: c.Session.OfflineAfter,
		}),
	)
	if c.TrainEnabled {
		modules = append(modules, ctors.train(train.ModuleOptions{
			Clock:     clk,
			GitHubAPI: c.External.GitHubAPI,
			ConfigFor: c.EffectiveTrainConfig,
		}))
	}
	hostLoad := hostload.System()
	modules = append(modules,
		ctors.ledger(ledger.Options{
			Clock:    clk,
			HostLoad: hostLoad,
		}),
		ctors.changelogDB(),
		ctors.notify(notify.Options{
			Clock:        clk,
			Retention:    c.Notify.Retention,
			OfflineAfter: c.Session.OfflineAfter,
		}),
		ctors.reconcile(reconcile.Options{
			Clock:    clk,
			Rules:    c.Reconcile.Rules,
			Interval: c.Reconcile.Interval,
			Grace:    c.Reconcile.Grace,
			HostLoad: hostLoad,
		}),
		ctors.telemetry(telemetry.Options{
			Clock:     clk,
			Retention: c.Telemetry.Retention,
		}),
		ctors.stats(stats.Options{
			Clock: clk,
		}),
	)
	if c.Observe.Enabled {
		modules = append(modules, ctors.observe(observe.Options{
			Enabled:        c.Observe.Enabled,
			PageSize:       c.Observe.PageSize,
			ReportWindow:   c.Observe.ReportWindow,
			Metrics:        c.Observe.Metrics,
			MetricsTimeout: c.Observe.MetricsTimeout,
			Clock:          clk,
		}))
	}
	modules = append(modules,
		ctors.dashboard(dashboard.Options{
			Clock: clk,
		}),
		ctors.webui(dashboard.WebFS()),
	)
	return modules
}
