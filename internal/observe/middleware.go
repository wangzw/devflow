package observe

import (
	"context"
	nethttp "net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

// observeMiddlewareOrder places the observe layer inside the session layer,
// which registers at the zero order in StageObserve.
const observeMiddlewareOrder = 100

type middlewareOptions struct {
	Operations map[routeKey]string
	Recorder   metrics.Recorder
	Clock      clock.Clock
	Counters   counterRecorder
	SkipPath   func(path string) bool
	Project    func(ctx context.Context) (string, bool)
}

func newObserveMiddleware(opts middlewareOptions) speedhttp.Middleware {
	clk := opts.Clock
	if clk == nil {
		clk = clock.Real()
	}
	projectFromContext := opts.Project
	if projectFromContext == nil {
		projectFromContext = session.ProjectFromContext
	}
	return speedhttp.Middleware{
		Name:  "observe",
		Stage: speedhttp.StageObserve,
		Order: observeMiddlewareOrder,
		Handler: func(c *gin.Context) {
			request := c.Request
			if opts.SkipPath != nil && opts.SkipPath(request.URL.Path) {
				c.Next()
				return
			}
			operation, ok := opts.Operations[routeKey{
				Method: strings.ToUpper(request.Method),
				Route:  c.FullPath(),
			}]
			if !ok || operation == "" || operation == "train.watch" {
				c.Next()
				return
			}

			meter := metrics.NewWaitMeter()
			c.Request = request.WithContext(metrics.WithWaitMeter(request.Context(), meter))
			start := clk.Now()
			c.Next()
			elapsed := clk.Now().Sub(start)

			wait := meter.Total()
			if wait < 0 {
				wait = 0
			}
			duration := elapsed - wait
			if duration < 0 {
				duration = 0
			}
			status := c.Writer.Status()
			if status == 0 {
				status = nethttp.StatusOK
			}
			project := observeMiddlewareProject(c, projectFromContext)

			if project != "" && opts.Recorder != nil {
				opts.Recorder.RecordHistogram(
					metricsNameOperationDuration,
					metrics.Labels{
						"project":   project,
						"operation": operation,
						"status":    strconv.Itoa(status),
					},
					duration.Seconds(),
				)
				if operation == "train.events" || operation == "observe.changes" {
					opts.Recorder.RecordHistogram(
						metricsNameEventsWait,
						metrics.Labels{
							"project":   project,
							"operation": operation,
						},
						wait.Seconds(),
					)
				}
			}
			if project != "" && strings.HasPrefix(operation, "observe.") && opts.Counters != nil {
				opts.Counters.addRequest(project, operation, status)
			}
		},
	}
}

func observeMiddlewareProject(c *gin.Context, projectFromContext func(context.Context) (string, bool)) string {
	ctx := context.Background()
	if c.Request != nil {
		ctx = c.Request.Context()
		if c.Request.URL != nil {
			if explicit := c.Request.URL.Query().Get("project"); metrics.ValidProject(explicit) {
				return explicit
			}
		}
	}
	if projectFromContext == nil {
		return ""
	}
	if project, ok := projectFromContext(ctx); ok && metrics.ValidProject(project) {
		return project
	}
	return ""
}
