package host

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/external"
)

const (
	webModuleName             = "host-web"
	mainListenerName          = "main"
	endpointAPIName           = "api"
	endpointOpsName           = "ops"
	endpointOtelName          = apperr.OTLPEndpointName
	endpointDashboardName     = "dashboard"
	mcpServerName             = "devflow"
	mcpServerPath             = "/mcp"
	hostGuardLayerName        = "host-guard"
	dashboardHeadersLayerName = "dashboard-headers"
	// Zero disables speed's default 1 MiB endpoint limit so the telemetry
	// handler can check stopping and content type before its own 4 MiB limit.
	otelMaxBodyBytes = int64(0)
)

// httpSections takes writeTimeout and drain from host.Config.WriteTimeout and host.Config.Drain.
func httpSections(address string, writeTimeout, drain time.Duration) map[string]any {
	return map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				mainListenerName: map[string]any{
					"address":       address,
					"write-timeout": writeTimeout.String(),
					"drain-timeout": drain.String(),
				},
			},
			"endpoints": map[string]any{
				endpointAPIName: map[string]any{
					"listener": mainListenerName,
					"prefixes": []string{"/api", mcpServerPath},
				},
				endpointOpsName: map[string]any{
					"listener": mainListenerName,
					"prefixes": []string{"/health", "/ready", "/openapi.json"},
				},
				endpointOtelName: map[string]any{
					"listener":       mainListenerName,
					"prefixes":       []string{"/otel"},
					"max-body-bytes": otelMaxBodyBytes,
				},
				endpointDashboardName: map[string]any{
					"listener": mainListenerName,
					"prefixes": []string{"/"},
				},
			},
		},
		"mcp": map[string]any{
			"servers": map[string]any{
				mcpServerName: map[string]any{
					"endpoint": endpointAPIName,
					"path":     mcpServerPath,
				},
			},
		},
		"ops": map[string]any{
			"endpoint": endpointOpsName,
			"title":    "devflow",
			"version":  "v1",
		},
	}
}

func webModule(withDashboardHeaders bool) core.Module {
	return core.Module{
		Name: webModuleName,
		Requires: []core.Requirement{
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*external.Service)(nil), Optional: true},
			{Token: (*log.Logger)(nil), Optional: true},
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			hostname, err := os.Hostname()
			if err != nil {
				hostname = ""
				logger, resolveErr := core.Resolve[log.Logger](reg)
				if resolveErr == nil {
					logger.Named(webModuleName).Warn("could not read the local hostname", "error", err)
				} else if !errors.Is(resolveErr, core.ErrMissingProvider) {
					return resolveErr
				}
			}
			guard := hostGuard(hostname)
			var api speedhttp.Endpoint
			for _, name := range []string{endpointAPIName, endpointOpsName, endpointOtelName, endpointDashboardName} {
				endpoint, endpointErr := router.Endpoint(name)
				if endpointErr != nil {
					return endpointErr
				}
				if name == endpointAPIName {
					api = endpoint
				}
				endpoint.Use(speedhttp.Middleware{
					Name:    hostGuardLayerName,
					Stage:   speedhttp.StageGuard,
					Handler: guard,
				})
				if name == endpointDashboardName && withDashboardHeaders {
					endpoint.Use(speedhttp.Middleware{
						Name:    dashboardHeadersLayerName,
						Stage:   speedhttp.StageGuard,
						Handler: dashboard.PageHeaders,
					})
					replayHandler, replayErr := replayPageMiddleware()
					if replayErr != nil {
						return replayErr
					}
					endpoint.Use(speedhttp.Middleware{
						Name:    replayPageLayerName,
						Stage:   speedhttp.StageGuard,
						Handler: replayHandler,
					})
					redesignHandler, redesignErr := redesignPageMiddleware()
					if redesignErr != nil {
						return redesignErr
					}
					endpoint.Use(speedhttp.Middleware{
						Name:    redesignPageLayerName,
						Stage:   speedhttp.StageGuard,
						Handler: redesignHandler,
					})
				}
			}
			projects, err := core.Resolve[external.Service](reg)
			if err != nil && !errors.Is(err, core.ErrMissingProvider) {
				return err
			}
			if err == nil {
				registerProjectRoute(api, projects)
			}
			return nil
		},
	}
}
