package train

import (
	"context"

	speedhttp "github.com/vislake/speed/pkg/http"
)

func registerOperation[In, Out any](
	endpoint speedhttp.Endpoint,
	spec speedhttp.Spec,
	op speedhttp.Operation[In, Out],
	handle func(context.Context, In) (Out, error),
) {
	endpoint.Route(op.Method, spec.ResolvePath(op.Path), op.Handle(handle))
}

// registerRoutes registers every train operation on the API endpoint through
// its declared operation handler.
func registerRoutes(endpoint speedhttp.Endpoint, spec speedhttp.Spec, m *Manager) {
	ops := newHTTPOperations(m)
	registerOperation(endpoint, spec, trainStatusOperation, ops.status)
	registerOperation(endpoint, spec, trainSubmitOperation, ops.submit)
	registerOperation(endpoint, spec, trainCancelOperation, ops.cancel)
	registerOperation(endpoint, spec, trainRetryOperation, ops.retry)
	registerOperation(endpoint, spec, trainAcceptOperation, ops.accept)
	registerOperation(endpoint, spec, trainSegmentsOperation, ops.segment)
	registerOperation(endpoint, spec, trainEventsOperation, ops.events)
	endpoint.Route(trainWatchOperation.Method, spec.ResolvePath(trainWatchOperation.Path), trainWatchOperation.Handle(watchHandler(m, speedhttp.Draining)))
	registerOperation(endpoint, spec, trainReportOperation, ops.report)
	registerOperation(endpoint, spec, trainSyncOperation, ops.sync)
	registerOperation(endpoint, spec, trainPauseOperation, ops.pause)
	registerOperation(endpoint, spec, trainResumeOperation, ops.resume)
	registerOperation(endpoint, spec, trainConfigOperation, ops.config)
	registerL3TestRoutes(endpoint, spec, m)
}
