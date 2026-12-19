package stats

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

const (
	statsPath   = "/api/v1/stats"
	originsPath = "/api/v1/stats/origins"

	cacheControlHeader  = "Cache-Control"
	cacheControlNoStore = "no-store"
)

func (m *module) handleStats(c *gin.Context) {
	serveReport(m, c, computeReport)
}

func (m *module) handleOrigins(c *gin.Context) {
	serveReport(m, c, computeOrigins)
}

func serveReport[T any](m *module, c *gin.Context, compute func(*gorm.DB, readerDeps, external.Project, dateRange) (T, error)) {
	c.Header(cacheControlHeader, cacheControlNoStore)
	ctx := c.Request.Context()
	if m.isStopping(ctx) {
		apperr.Fail(c, apperr.New(apperr.Stopping, "the service is stopping"))
		return
	}
	projectName, rng, err := parseQuery(c.Query("project"), c.Query("from"), c.Query("to"), m.clock.Now())
	if err != nil {
		apperr.Fail(c, err)
		return
	}
	var report T
	err = dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		project, findErr := m.deps.external.Find(tx, projectName)
		if findErr != nil {
			return findErr
		}
		var computeErr error
		report, computeErr = compute(tx, m.deps, project, rng)
		return computeErr
	})
	if err != nil {
		apperr.Fail(c, err)
		return
	}
	c.JSON(http.StatusOK, report)
}

func (m *module) isStopping(ctx context.Context) bool {
	if m.stopping.Load() {
		return true
	}
	if draining := speedhttp.Draining(ctx); draining != nil {
		select {
		case <-draining:
			return true
		default:
		}
	}
	return false
}
