package host

import (
	"context"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
)

// hostNotifyAnomalyStatesModuleName is the internal Init-only module that
// binds reconcile's anomaly state implementation into notify.
const hostNotifyAnomalyStatesModuleName = "host-notify-anomaly-states"

// reconcile.Service already includes Closed with the exact signature notify's
// AnomalyStates declares, so the host passes the resolved service directly.
var _ notify.AnomalyStates = reconcile.Service(nil)

func lateBindModule() core.Module {
	return core.Module{
		Name: hostNotifyAnomalyStatesModuleName,
		Requires: []core.Requirement{
			{Token: (*notify.Service)(nil)},
			{Token: (*reconcile.Service)(nil)},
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
			return nil
		},
	}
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
