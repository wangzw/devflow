package host

import (
	"context"
	"errors"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
)

// hostNotifyAnomalyStatesModuleName is the internal Init-only module that
// binds reconcile's anomaly state implementation into notify and, when session
// and ledger are assembled, the hand-over steps of ledger and notify into
// session.
const hostNotifyAnomalyStatesModuleName = "host-notify-anomaly-states"

// reconcile.Service already includes Closed with the exact signature notify's
// AnomalyStates declares, and ledger.Service and notify.Service include the
// HandOver session's HandoverStep declares, so the host passes the resolved
// services directly.
var (
	_ notify.AnomalyStates = reconcile.Service(nil)
	_ session.HandoverStep = ledger.Service(nil)
	_ session.HandoverStep = notify.Service(nil)
)

func lateBindModule() core.Module {
	return core.Module{
		Name: hostNotifyAnomalyStatesModuleName,
		Requires: []core.Requirement{
			{Token: (*notify.Service)(nil)},
			{Token: (*reconcile.Service)(nil)},
			{Token: (*session.Service)(nil), Optional: true},
			{Token: (*ledger.Service)(nil), Optional: true},
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			notifyService, err := core.Resolve[notify.Service](reg)
			if err != nil {
				return err
			}
			reconcileService, err := core.Resolve[reconcile.Service](reg)
			if err != nil {
				return err
			}
			notifyService.SetAnomalyStates(reconcileService)
			return bindHandoverSteps(reg, notifyService)
		},
	}
}

func bindHandoverSteps(reg *core.Registry, notifyService notify.Service) error {
	sessionService, err := core.Resolve[session.Service](reg)
	if errors.Is(err, core.ErrMissingProvider) {
		return nil
	}
	if err != nil {
		return err
	}
	ledgerService, err := core.Resolve[ledger.Service](reg)
	if errors.Is(err, core.ErrMissingProvider) {
		return nil
	}
	if err != nil {
		return err
	}
	sessionService.SetHandoverSteps(ledgerService, notifyService)
	return nil
}

func modulesProvide(modules []core.Module, token any) bool {
	for _, module := range modules {
		for _, provision := range module.Provides {
			if provision.Token == token {
				return true
			}
		}
	}
	return false
}

func lateBindNeeded(modules []core.Module) bool {
	return modulesProvide(modules, any((*notify.Service)(nil))) &&
		modulesProvide(modules, any((*reconcile.Service)(nil)))
}

func registerLateBind(reg *core.Registry, modules []core.Module) {
	if lateBindNeeded(modules) {
		reg.Register(lateBindModule())
	}
}
