package observe

import (
	"context"
	"errors"
	nethttp "net/http"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// MetricsRequest is the typed input for GET /api/v1/observe/metrics.
type MetricsRequest struct {
	// Project is the project full name owner/repo; omitted covers all registered projects.
	Project string `query:"project" description:"Project full name owner/repo; omitted covers all registered projects."`
	// Target is the target branch name; omitted means every configured target.
	Target string `query:"target" description:"The target branch name; omitted means every configured target."`
	// Accept is the observe API media type and version the caller requests.
	Accept string `header:"Accept" description:"The observe API media type and version"`
}

func (s *metricsService) handleMetrics(ctx context.Context, in MetricsRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if s == nil {
		return nil, errInternal(errors.New("observe: metrics service is nil"))
	}
	if !s.cfg.Enabled || !s.cfg.Metrics {
		return nil, errNotFound("metrics endpoint is disabled")
	}
	if acceptErr := negotiateObserveAccept(in.Accept); acceptErr != nil {
		return nil, acceptErr
	}
	result := s.collect(ctx, in.Project, in.Target)
	if result.immediateError != nil {
		return nil, result.immediateError
	}
	if result.targetCount == 0 {
		return speedhttp.BytesReply(nethttp.StatusOK, observeMetricsMediaType, []byte{}), nil
	}
	if result.succeeded == 0 {
		return nil, errExternalUnavailable("metrics collection failed for all targets")
	}
	samples := metricsFilterSamplesByProject(
		metricsFilterSamplesByTarget(result.samples, in.Target),
		in.Project,
	)
	metricsSortSamples(samples)
	body := renderPrometheus(samples)
	return speedhttp.BytesReply(nethttp.StatusOK, observeMetricsMediaType, body), nil
}
