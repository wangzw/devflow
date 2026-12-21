package observe

import (
	"maps"
	"net/http"
	"testing"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/train"
)

type operationMapTestDeclared struct {
	descriptor speedhttp.OperationDescriptor
}

func (d operationMapTestDeclared) Descriptor() speedhttp.OperationDescriptor {
	return d.descriptor
}

func operationMapTestSpec() speedhttp.Spec {
	return speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
	}
}

func operationMapTestTrainOperations() speedhttp.Operations {
	return speedhttp.Operations{
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.status", Method: "get", Path: "/trains/{target}/status",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.events", Method: "GET", Path: "/trains/{target}/events",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.config", Method: "GET", Path: "/trains/config",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.cancel", Method: "POST", Path: "/trains/segments/{id}/cancel",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.watch", Method: "GET", Path: "/trains/{target}/watch",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.stream", Method: "GET", Path: "/trains/{target}/stream",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "", Method: "GET", Path: "/trains/empty-id",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.empty-method", Method: "", Path: "/trains/empty-method",
		}},
		operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
			ID: "train.empty-path", Method: "GET", Path: "",
		}},
		nil,
	}
}

func operationMapTestForeignModules() []core.Module {
	spec := operationMapTestSpec()
	return []core.Module{
		{
			Name: "session",
			Resources: []any{
				speedhttp.Operations{
					operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
						ID: "session.register", Method: http.MethodPost, Path: "/session/register",
					}},
					operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
						ID: "session.rename", Method: http.MethodPost, Path: "/session/rename",
					}},
				},
				spec,
			},
		},
		{
			Name: "notify",
			Resources: []any{
				speedhttp.Operations{
					operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
						ID: "notify.list", Method: http.MethodGet, Path: "/notify/list",
					}},
				},
				spec,
			},
		},
		{
			Name: "reconcile",
			Resources: []any{
				speedhttp.Operations{
					operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
						ID: "reconcile.list", Method: http.MethodGet, Path: "/reconcile/list",
					}},
					operationMapTestDeclared{descriptor: speedhttp.OperationDescriptor{
						ID: "reconcile.dismiss", Method: http.MethodPost, Path: "/reconcile/dismiss",
					}},
				},
				spec,
			},
		},
	}
}

func operationMapTestForeignRoutes() []routeKey {
	return []routeKey{
		{Method: http.MethodPost, Route: "/api/v1/session/register"},
		{Method: http.MethodPost, Route: "/api/v1/session/rename"},
		{Method: http.MethodGet, Route: "/api/v1/notify/list"},
		{Method: http.MethodGet, Route: "/api/v1/reconcile/list"},
		{Method: http.MethodPost, Route: "/api/v1/reconcile/dismiss"},
	}
}

// TestOperationMapObserveAndTrainRoutes checks the local observe routes and the
// train operation/spec route map, including normalization and watch skipping.
func TestOperationMapObserveAndTrainRoutes(t *testing.T) {
	t.Run("observe routes by metrics switch", func(t *testing.T) {
		disabled := observeRouteOperations(false)
		wantDisabled := map[routeKey]string{
			{Method: http.MethodGet, Route: observeTrainsPath}:  "observe.trains",
			{Method: http.MethodGet, Route: observeTrainPath}:   "observe.train",
			{Method: http.MethodGet, Route: observeChangesPath}: "observe.changes",
			{Method: http.MethodGet, Route: observeReportPath}:  "observe.report",
		}
		if !maps.Equal(disabled, wantDisabled) {
			t.Fatalf("observeRouteOperations(false) = %v, want %v", disabled, wantDisabled)
		}
		if _, ok := disabled[routeKey{Method: http.MethodGet, Route: observeMetricsPath}]; ok {
			t.Fatalf("observeRouteOperations(false) includes metrics route: %v", disabled)
		}

		enabled := observeRouteOperations(true)
		wantEnabled := maps.Clone(wantDisabled)
		wantEnabled[routeKey{Method: http.MethodGet, Route: observeMetricsPath}] = "observe.metrics"
		if !maps.Equal(enabled, wantEnabled) {
			t.Fatalf("observeRouteOperations(true) = %v, want %v", enabled, wantEnabled)
		}
	})

	t.Run("train operations and spec", func(t *testing.T) {
		ops := []core.Resource[speedhttp.Operations]{
			{Module: "train", Value: operationMapTestTrainOperations()},
		}
		specs := []core.Resource[speedhttp.Spec]{
			{Module: "train", Value: operationMapTestSpec()},
		}
		got := buildOperationMap(ops, specs)
		want := map[routeKey]string{
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/status"}:       "train.status",
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/events"}:       "train.events",
			{Method: http.MethodGet, Route: "/api/v1/trains/config"}:               "train.config",
			{Method: http.MethodPost, Route: "/api/v1/trains/segments/:id/cancel"}: "train.cancel",
		}
		if !maps.Equal(got, want) {
			t.Fatalf("buildOperationMap = %v, want %v", got, want)
		}
		for _, key := range []routeKey{
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/watch"},
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/stream"},
			{Method: http.MethodGet, Route: "/api/v1/trains/empty-id"},
			{Method: http.MethodGet, Route: "/api/v1/trains/empty-method"},
			{Method: http.MethodPost, Route: "/api/v1/trains/:target/events"},
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/unknown"},
		} {
			if operation, ok := got[key]; ok {
				t.Errorf("route %v mapped to %q, want absent", key, operation)
			}
		}
	})

	t.Run("registry routes combine observe and train", func(t *testing.T) {
		reg := core.New()
		reg.Register(core.Module{
			Name: train.ModuleName,
			Resources: []any{
				operationMapTestTrainOperations(),
				operationMapTestSpec(),
			},
		})
		for _, module := range operationMapTestForeignModules() {
			reg.Register(module)
		}
		got := buildObserveOperationMap(true, reg)
		for _, key := range operationMapTestForeignRoutes() {
			if operation, ok := got[key]; ok {
				t.Errorf("foreign module route %v mapped to %q, want absent", key, operation)
			}
		}
		want := map[routeKey]string{
			{Method: http.MethodGet, Route: observeTrainsPath}:                     "observe.trains",
			{Method: http.MethodGet, Route: observeTrainPath}:                      "observe.train",
			{Method: http.MethodGet, Route: observeChangesPath}:                    "observe.changes",
			{Method: http.MethodGet, Route: observeReportPath}:                     "observe.report",
			{Method: http.MethodGet, Route: observeMetricsPath}:                    "observe.metrics",
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/status"}:       "train.status",
			{Method: http.MethodGet, Route: "/api/v1/trains/:target/events"}:       "train.events",
			{Method: http.MethodGet, Route: "/api/v1/trains/config"}:               "train.config",
			{Method: http.MethodPost, Route: "/api/v1/trains/segments/:id/cancel"}: "train.cancel",
		}
		if !maps.Equal(got, want) {
			t.Fatalf("buildObserveOperationMap(true, reg) = %v, want %v", got, want)
		}

		withoutMetrics := buildObserveOperationMap(false, reg)
		delete(want, routeKey{Method: http.MethodGet, Route: observeMetricsPath})
		if !maps.Equal(withoutMetrics, want) {
			t.Fatalf("buildObserveOperationMap(false, reg) = %v, want %v", withoutMetrics, want)
		}

		empty := buildObserveOperationMap(false, nil)
		wantLocal := observeRouteOperations(false)
		if !maps.Equal(empty, wantLocal) {
			t.Fatalf("buildObserveOperationMap(false, nil) = %v, want %v", empty, wantLocal)
		}
	})
}
