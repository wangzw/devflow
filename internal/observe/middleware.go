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
	Recorder       metrics.Recorder
	Clock          clock.Clock
	Counters       counterRecorder
	SkipPath       func(path string) bool
	Project        func(ctx context.Context) (string, bool)
	ResolveProject func(ctx context.Context, name string) (string, error)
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
			meter := metrics.NewWaitMeter()
			c.Request = request.WithContext(metrics.WithWaitMeter(request.Context(), meter))
			start := clk.Now()
			c.Next()
			elapsed := clk.Now().Sub(start)

			operation, ok := speedhttp.OperationOf(c.Request.Context())
			if !ok || operation == "" || operation == "train.watch" ||
				(!strings.HasPrefix(operation, "train.") && !strings.HasPrefix(operation, "observe.")) {
				return
			}

			recordHistogram := opts.Recorder != nil
			recordCounter := opts.Counters != nil && strings.HasPrefix(operation, "observe.")
			if !recordHistogram && !recordCounter {
				return
			}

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
			project := observeMiddlewareProject(c, operation, projectFromContext, opts.ResolveProject)
			if project == "" {
				return
			}

			if recordHistogram {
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
			if recordCounter {
				opts.Counters.addRequest(project, operation, status)
			}
		},
	}
}

func observeMiddlewareProject(c *gin.Context, operation string,
	projectFromContext func(context.Context) (string, bool),
	resolveProject func(context.Context, string) (string, error),
) string {
	ctx := context.Background()
	if c.Request != nil {
		requestCtx := c.Request.Context()
		if requestCtx == nil {
			requestCtx = context.Background()
		}
		// The response may already be written when recording runs; a client
		// closing its side cancels the request context after a successful reply.
		ctx = context.WithoutCancel(requestCtx)
		if c.Request.URL != nil {
			if values, present := c.Request.URL.Query()["project"]; present {
				candidate := ""
				if len(values) > 0 {
					candidate = values[0]
				}
				return registeredProject(ctx, candidate, resolveProject)
			}
		}
	}
	if !strings.HasPrefix(operation, "train.") || projectFromContext == nil {
		return ""
	}
	project, ok := projectFromContext(ctx)
	if !ok || project == "" {
		return ""
	}
	return registeredProject(ctx, project, resolveProject)
}

func registeredProject(ctx context.Context, name string,
	resolveProject func(context.Context, string) (string, error),
) string {
	if resolveProject == nil || !metrics.ValidProject(name) {
		return ""
	}
	canonical, err := resolveProject(ctx, name)
	if err != nil || !metrics.ValidProject(canonical) {
		return ""
	}
	return canonical
}
