package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/train"
)

const (
	// ModuleName is the dashboard module's name in the speed registry.
	ModuleName = "dashboard"

	dashboardPath       = "/api/v1/dashboard"
	replayPath          = "/api/v1/replay"
	replayTelemetryPath = "/api/v1/replay/telemetry"
	apiEndpoint         = "api"
)

// Options configures the dashboard module.
type Options struct {
	// Clock reads the time of a request; nil uses the real clock.
	Clock clock.Clock
}

type module struct {
	db     *gorm.DB
	reader *reader
	clock  clock.Clock
}

// Module returns the dashboard module descriptor. It requires the database,
// the API router and the six lower services, optionally reads merge segment check
// durations from train, and provides no capability.
func Module(o Options) core.Module {
	return core.Module{
		Name: ModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil)},
			{Token: (*session.Service)(nil)},
			{Token: (*ledger.Service)(nil)},
			{Token: (*reconcile.Service)(nil)},
			{Token: (*telemetry.Service)(nil)},
			{Token: (*notify.Service)(nil)},
			{Token: (*train.CheckDurationReader)(nil), Optional: true},
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			return newModule(o, reg)
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			return initModule(reg, instance)
		},
	}
}

func newModule(o Options, reg *core.Registry) (*module, error) {
	database, err := core.Resolve[db.Database](reg)
	if err != nil {
		return nil, err
	}
	ext, err := core.Resolve[external.Service](reg)
	if err != nil {
		return nil, err
	}
	sess, err := core.Resolve[session.Service](reg)
	if err != nil {
		return nil, err
	}
	led, err := core.Resolve[ledger.Service](reg)
	if err != nil {
		return nil, err
	}
	rec, err := core.Resolve[reconcile.Service](reg)
	if err != nil {
		return nil, err
	}
	tel, err := core.Resolve[telemetry.Service](reg)
	if err != nil {
		return nil, err
	}
	notif, err := core.Resolve[notify.Service](reg)
	if err != nil {
		return nil, err
	}
	var checks train.CheckDurationReader
	if reader, readerErr := core.Resolve[train.CheckDurationReader](reg); readerErr == nil {
		checks = reader
	} else if !errors.Is(readerErr, core.ErrMissingProvider) {
		return nil, readerErr
	}
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &module{
		db: database.DB(),
		reader: &reader{
			external:  ext,
			session:   sess,
			ledger:    led,
			reconcile: rec,
			telemetry: tel,
			notify:    notif,
			checks:    checks,
			loc:       time.Local,
		},
		clock: clk,
	}, nil
}

func initModule(reg *core.Registry, instance any) error {
	m, ok := instance.(*module)
	if !ok || m == nil {
		return fmt.Errorf("dashboard: Init received %T, want *module", instance)
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return err
	}
	endpoint, err := router.Endpoint(apiEndpoint)
	if err != nil {
		return err
	}
	endpoint.Route(http.MethodGet, dashboardPath, m.handle)
	endpoint.Route(http.MethodGet, replayPath, m.handleReplay)
	endpoint.Route(http.MethodGet, replayTelemetryPath, m.handleReplayTelemetry)
	return nil
}

func (m *module) handle(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	now := m.clock.Now()
	project := c.Query("project")
	var resp response
	err := dbtx.Read(c.Request.Context(), m.db, func(tx *gorm.DB) error {
		var readErr error
		resp, readErr = m.reader.read(tx, project, now)
		return readErr
	})
	if err != nil {
		apperr.Fail(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
