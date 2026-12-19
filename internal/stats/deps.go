package stats

import (
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

// readerDeps holds the five lower services shared by computation and the module.
type readerDeps struct {
	external  external.Service
	session   session.Service
	ledger    ledger.Service
	reconcile reconcile.Service
	telemetry telemetry.Service
}
