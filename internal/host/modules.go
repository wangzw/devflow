package host

import (
	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
)

type moduleConstructors struct {
	external  func(external.Options) core.Module
	session   func(session.Options) core.Module
	ledger    func(ledger.Options) core.Module
	notify    func(notify.Options) core.Module
	reconcile func(reconcile.Options) core.Module
}

var defaultModuleConstructors = moduleConstructors{
	external:  external.Module,
	session:   session.Module,
	ledger:    ledger.Module,
	notify:    notify.Module,
	reconcile: reconcile.Module,
}

// DefaultModules returns the production modules in startup order: external,
// session, ledger, notify and reconcile.
func DefaultModules(c Config, clk clock.Clock) []core.Module {
	return buildDefaultModules(c, clk, defaultModuleConstructors)
}

func buildDefaultModules(c Config, clk clock.Clock, ctors moduleConstructors) []core.Module {
	return []core.Module{
		ctors.external(external.Options{
			Clock:        clk,
			PollInterval: c.External.PollInterval,
			GitHubAPI:    c.External.GitHubAPI,
		}),
		ctors.session(session.Options{
			Clock: clk,
		}),
		ctors.ledger(ledger.Options{
			Clock: clk,
		}),
		ctors.notify(notify.Options{
			Clock:     clk,
			Retention: c.Notify.Retention,
		}),
		ctors.reconcile(reconcile.Options{
			Clock:    clk,
			Rules:    c.Reconcile.Rules,
			Interval: c.Reconcile.Interval,
			Grace:    c.Reconcile.Grace,
		}),
	}
}
