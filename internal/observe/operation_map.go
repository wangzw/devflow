package observe

import (
	"net/http"
	"strings"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/train"
)

type routeKey struct {
	Method string
	Route  string
}

func buildOperationMap(ops []core.Resource[speedhttp.Operations], specs []core.Resource[speedhttp.Spec]) map[routeKey]string {
	routes := make(map[routeKey]string)
	specsByModule := make(map[string][]speedhttp.Spec, len(specs))
	for _, resource := range specs {
		specsByModule[resource.Module] = append(specsByModule[resource.Module], resource.Value)
	}
	for index, resource := range ops {
		spec, ok := operationSpecFor(resource.Module, index, specsByModule, specs)
		if !ok {
			continue
		}
		for _, declared := range resource.Value {
			if declared == nil {
				continue
			}
			descriptor := declared.Descriptor()
			if descriptor.ID == "" || descriptor.Method == "" || descriptor.Path == "" || descriptor.ID == "train.watch" {
				continue
			}
			route := normalizeRoutePattern(spec.ResolvePath(descriptor.Path))
			if isWatchOrStreamPath(route) {
				continue
			}
			routes[routeKey{
				Method: strings.ToUpper(descriptor.Method),
				Route:  route,
			}] = descriptor.ID
		}
	}
	return routes
}

func buildObserveOperationMap(metricsEnabled bool, reg *core.Registry) map[routeKey]string {
	routes := make(map[routeKey]string)
	if reg != nil {
		routes = buildOperationMap(
			resourcesFromModule(core.Resources[speedhttp.Operations](reg), train.ModuleName),
			resourcesFromModule(core.Resources[speedhttp.Spec](reg), train.ModuleName),
		)
	}
	for key, operation := range observeRouteOperations(metricsEnabled) {
		routes[key] = operation
	}
	return routes
}

func resourcesFromModule[T any](resources []core.Resource[T], module string) []core.Resource[T] {
	filtered := make([]core.Resource[T], 0, len(resources))
	for _, resource := range resources {
		if resource.Module == module {
			filtered = append(filtered, resource)
		}
	}
	return filtered
}

func observeRouteOperations(metricsEnabled bool) map[routeKey]string {
	routes := map[routeKey]string{
		{Method: http.MethodGet, Route: observeTrainsPath}:  trainsOperation.ID,
		{Method: http.MethodGet, Route: observeTrainPath}:   trainOperation.ID,
		{Method: http.MethodGet, Route: observeChangesPath}: changesOperation.ID,
		{Method: http.MethodGet, Route: observeReportPath}:  reportOperation.ID,
	}
	if metricsEnabled {
		routes[routeKey{Method: http.MethodGet, Route: observeMetricsPath}] = metricsOperation.ID
	}
	return routes
}

func operationSpecFor(module string, index int, byModule map[string][]speedhttp.Spec, all []core.Resource[speedhttp.Spec]) (speedhttp.Spec, bool) {
	candidates := byModule[module]
	switch len(candidates) {
	case 1:
		return candidates[0], true
	case 0:
		if module != "" {
			return speedhttp.Spec{}, false
		}
		if len(all) == 1 {
			return all[0].Value, true
		}
		if index < len(all) && all[index].Module == "" {
			return all[index].Value, true
		}
		return speedhttp.Spec{}, false
	default:
		if module == "" && index < len(candidates) {
			return candidates[index], true
		}
		return candidates[0], true
	}
}

func normalizeRoutePattern(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		if len(segment) >= 2 && segment[0] == '{' && segment[len(segment)-1] == '}' {
			segments[i] = ":" + segment[1:len(segment)-1]
		}
	}
	return strings.Join(segments, "/")
}

func isWatchOrStreamPath(route string) bool {
	for _, segment := range strings.Split(route, "/") {
		if segment == "watch" || segment == "stream" {
			return true
		}
	}
	return false
}
