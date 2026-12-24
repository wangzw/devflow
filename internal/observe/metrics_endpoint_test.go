package observe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

var metricsEndpointTestOperation = speedhttp.NewReplyOperation[MetricsRequest](
	"observe.metrics",
	http.MethodGet,
	"/observe/metrics",
	"Render the current Prometheus metrics",
	"Collects observe metrics and renders Prometheus text format.",
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "The current metrics in Prometheus text format",
		Headers: []speedhttp.Header{
			{Name: observeHeaderSchema, Description: "The observe API schema version.", Value: observeSchema},
			{Name: observeHeaderCacheControl, Description: "Always no-store.", Value: observeCacheControlValue},
		},
		Body: &speedhttp.Body{MediaType: observeMetricsMediaType},
	}),
)

func metricsEndpointTestRequest(t *testing.T, svc *metricsService, query url.Values, accept string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/api/v1/observe/metrics", metricsEndpointTestOperation.Handle(svc.handleMetrics))
	target := "/api/v1/observe/metrics"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

type metricsEndpointTestProblemBody struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func metricsEndpointTestDecodeProblem(t *testing.T, recorder *httptest.ResponseRecorder) metricsEndpointTestProblemBody {
	t.Helper()
	var body metricsEndpointTestProblemBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode problem body %q: %v", recorder.Body.String(), err)
	}
	return body
}

func metricsEndpointTestAssertProblem(t *testing.T, recorder *httptest.ResponseRecorder, wantCode apperr.Code, wantStatus int) metricsEndpointTestProblemBody {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", recorder.Code, wantStatus, recorder.Body.String())
	}
	body := metricsEndpointTestDecodeProblem(t, recorder)
	wantType := apperr.ProblemTypePrefix + string(wantCode)
	if body.Type != wantType {
		t.Errorf("problem type = %q, want %q", body.Type, wantType)
	}
	if body.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", body.Status, wantStatus)
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q, want none", got)
	}
	if got := recorder.Header().Get(observeHeaderSchema); got != "" {
		t.Errorf("%s on error = %q, want none", observeHeaderSchema, got)
	}
	if got := recorder.Header().Get(observeHeaderCacheControl); got != "" {
		t.Errorf("%s on error = %q, want none", observeHeaderCacheControl, got)
	}
	raw := recorder.Body.String()
	for _, forbidden := range []string{"dependency-unavailable", "invalid-request"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("problem body contains legacy %q: %s", forbidden, raw)
		}
	}
	observeTestRequireOnlyDevflowURNs(t, "problem body", raw)
	return body
}

func metricsEndpointTestAssertSuccessHeaders(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if got := recorder.Header().Get("Content-Type"); got != observeMetricsMediaType {
		t.Errorf("Content-Type = %q, want %q", got, observeMetricsMediaType)
	}
	if got := recorder.Header().Get(observeHeaderSchema); got != observeSchema {
		t.Errorf("%s = %q, want %q", observeHeaderSchema, got, observeSchema)
	}
	if got := recorder.Header().Get(observeHeaderCacheControl); got != observeCacheControlValue {
		t.Errorf("%s = %q, want %q", observeHeaderCacheControl, got, observeCacheControlValue)
	}
}

func metricsEndpointTestNewService(t *testing.T, projects projectLister, trainReader trainReader,
	metricsReader metrics.Reader, now time.Time, counters ...*observeCounters,
) *metricsService {
	t.Helper()
	return collectTestNewService(collectTestDefaultConfig(), trainReader, projects, metricsReader, nil, now, counters...)
}

// TestObserveMetricsEndpointPrometheusContentTypeAndEmpty checks Prometheus
// content type, success headers, rendered gauge/report/process samples and the
// empty-response paths.
func TestObserveMetricsEndpointPrometheusContentTypeAndEmpty(t *testing.T) {
	const (
		project = "acme/app"
		target  = "main"
	)
	observedAt := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	t.Run("content_type_and_body", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(_ context.Context, gotProject string) (train.ConfigResponse, error) {
				if gotProject != project {
					t.Errorf("Config project = %q, want %q", gotProject, project)
				}
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, gotProject, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{
					Target: gotTarget,
					Segments: []train.SegmentStatus{
						{State: "accepted", AcceptedAt: observedAt.Add(-10 * time.Second), BlockedBy: "none"},
					},
					ObservedAt: observedAt,
				}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target: in.Target,
					Landed: []train.ReportLanded{{SegmentID: 1}},
					Checks: train.ReportChecks{Runs: 1, Passed: 1},
					Rates:  train.ReportRates{FirstPass: collectTestFloatPtr(1), FirstPassDenominator: 1, MedianTimeToLandSeconds: 60},
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{
						collectTestReportHistogram(t, "devflow_check_run_duration_seconds",
							map[string]string{"result": "passed"},
							collectTestFlatCounts(t, "devflow_check_run_duration_seconds", 1),
							6),
					}},
				}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				collectTestLabels(project, target),
				collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.05),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"project": project, "operation": "observe.metrics", "status": "200"},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.1),
		}}
		svc := metricsEndpointTestNewService(t, projects, trainReader, reader, observedAt)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		body := recorder.Body.String()
		for _, want := range []string{
			"# HELP devflow_open_segments Number of open merge segments by state.",
			"# TYPE devflow_open_segments gauge",
			`devflow_open_segments{project="acme/app",state="accepted",target="main"} 1`,
			`devflow_open_segments{project="acme/app",state="passed",target="main"} 0`,
			`devflow_queue_depth{project="acme/app",target="main"} 1`,
			`devflow_check_run_duration_seconds_count{project="acme/app",result="passed",target="main"} 1`,
			`devflow_check_run_duration_seconds_bucket{project="acme/app",result="passed",target="main",le="+Inf"} 1`,
			`devflow_tick_duration_seconds_count{project="acme/app",target="main"} 1`,
			`devflow_operation_duration_seconds_count{operation="observe.metrics",project="acme/app",status="200"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		if strings.Contains(body, "merge_train") || strings.Contains(body, "devflow_observe_requests_total") {
			t.Errorf("body contains unexpected metrics:\n%s", body)
		}
		if calls := trainReader.configSnapshot(); len(calls) != 1 {
			t.Errorf("Config calls = %d, want 1", len(calls))
		}
	})

	t.Run("empty_targets", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{AllowedTargets: []string{"*"}}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				collectTestLabels(project, target),
				collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.05),
		}}
		svc := metricsEndpointTestNewService(t, projects, trainReader, reader, observedAt)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		if recorder.Body.Len() != 0 {
			t.Errorf("body = %q, want empty", recorder.Body.String())
		}
		if len(trainReader.statusSnapshot()) != 0 || len(trainReader.reportSnapshot()) != 0 {
			t.Errorf("empty targets called status/report")
		}
		if reader.callCount() != 0 {
			t.Errorf("reader calls = %d, want 0", reader.callCount())
		}
	})

	t.Run("no_projects", func(t *testing.T) {
		projects := &collectTestProjectLister{}
		trainReader := &collectTestTrainReader{}
		svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		if recorder.Body.Len() != 0 {
			t.Errorf("body = %q, want empty", recorder.Body.String())
		}
		if len(trainReader.configSnapshot()) != 0 {
			t.Errorf("no projects called Config")
		}
	})
}

// TestObserveMetricsEndpointNotificationDeliveryHistogram checks the
// notification delivery histogram renders HELP/TYPE, buckets, sum and count
// with channel and project labels, drops invalid channels and filters by project.
func TestObserveMetricsEndpointNotificationDeliveryHistogram(t *testing.T) {
	const (
		projectA = "acme/app"
		projectB = "beta/repo"
		target   = "main"
	)
	observedAt := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	trainReader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			if project != projectA && project != projectB {
				return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project %s not registered", project)
			}
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
			}, nil
		},
		statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
		},
		reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
			return train.ReportResponse{Target: in.Target}, nil
		},
	}
	projects := &collectTestProjectLister{projects: []external.Project{
		{ID: 1, Name: projectA},
		{ID: 2, Name: projectB},
	}}
	reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
		collectTestProcessHistogram(t, metricsNameNotificationDelivery,
			metrics.Labels{"channel": "poll", "project": projectA},
			[]uint64{0, 0, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}, 3.25),
		collectTestProcessHistogram(t, metricsNameNotificationDelivery,
			metrics.Labels{"channel": "subscription", "project": projectB},
			[]uint64{0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 20),
		collectTestProcessHistogram(t, metricsNameNotificationDelivery,
			metrics.Labels{"channel": "invalid_channel", "project": projectA},
			collectTestFlatCounts(t, metricsNameNotificationDelivery, 1), 1),
	}}
	svc := metricsEndpointTestNewService(t, projects, trainReader, reader, observedAt)
	def, ok := metrics.LookupMetric(metricsNameNotificationDelivery)
	if !ok {
		t.Fatalf("catalog lacks %s", metricsNameNotificationDelivery)
	}

	t.Run("all_projects", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		body := recorder.Body.String()
		for _, want := range []string{
			"# HELP devflow_notification_delivery_seconds " + def.Help,
			"# TYPE devflow_notification_delivery_seconds histogram",
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="0.1"} 0`,
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="0.5"} 0`,
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="1"} 1`,
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="5"} 2`,
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="14400"} 2`,
			`devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="+Inf"} 2`,
			`devflow_notification_delivery_seconds_sum{channel="poll",project="acme/app"} 3.25`,
			`devflow_notification_delivery_seconds_count{channel="poll",project="acme/app"} 2`,
			`devflow_notification_delivery_seconds_bucket{channel="subscription",project="beta/repo",le="15"} 0`,
			`devflow_notification_delivery_seconds_bucket{channel="subscription",project="beta/repo",le="30"} 1`,
			`devflow_notification_delivery_seconds_bucket{channel="subscription",project="beta/repo",le="+Inf"} 1`,
			`devflow_notification_delivery_seconds_sum{channel="subscription",project="beta/repo"} 20`,
			`devflow_notification_delivery_seconds_count{channel="subscription",project="beta/repo"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		for _, bound := range def.Bounds {
			want := `devflow_notification_delivery_seconds_bucket{channel="poll",project="acme/app",le="` +
				promFormatFloat(bound) + `"}`
			if !strings.Contains(body, want) {
				t.Errorf("body missing bucket %q\n%s", want, body)
			}
		}
		if strings.Contains(body, "invalid_channel") {
			t.Errorf("body contains invalid channel sample:\n%s", body)
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {projectA}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `devflow_notification_delivery_seconds_count{channel="poll",project="acme/app"} 2`) {
			t.Errorf("body missing acme/app delivery histogram:\n%s", body)
		}
		if strings.Contains(body, projectB) {
			t.Errorf("body leaked beta/repo delivery histogram:\n%s", body)
		}
		if strings.Contains(body, "invalid_channel") {
			t.Errorf("body contains invalid channel sample:\n%s", body)
		}
	})
}

// TestObserveMetricsEndpointProjectAndTargetFilters checks project and target
// filtering, ordering of project collection and validation failures.
func TestObserveMetricsEndpointProjectAndTargetFilters(t *testing.T) {
	const (
		projectA = "acme/app"
		projectB = "beta/repo"
		targetA  = "main"
		targetB  = "side"
	)
	observedAt := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	newFixtures := func(allowed []string, targets ...string) (*metricsService, *collectTestTrainReader) {
		configTargets := make([]train.TargetConfig, 0, len(targets))
		for _, name := range targets {
			configTargets = append(configTargets, train.TargetConfig{Name: name, Source: "configured"})
		}
		trainReader := &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				switch project {
				case projectA, projectB:
					return train.ConfigResponse{
						AllowedTargets: allowed,
						Targets:        configTargets,
					}, nil
				default:
					return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project %s not registered", project)
				}
			},
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				segments := 1
				if project == projectB {
					segments = 2
				}
				if target == targetB {
					segments = 0
				}
				status := train.StatusResponse{Target: target, ObservedAt: observedAt}
				for index := 0; index < segments; index++ {
					status.Segments = append(status.Segments, train.SegmentStatus{
						State: "accepted", AcceptedAt: observedAt.Add(-time.Duration(index+1) * time.Second), BlockedBy: "none",
					})
				}
				return status, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{
			{ID: 1, Name: projectB},
			{ID: 2, Name: projectA},
		}}
		reader := &collectTestMetricsReader{histograms: []metrics.Histogram{
			collectTestProcessHistogram(t, metricsNameTickDuration,
				collectTestLabels(projectA, targetA), collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameTickDuration,
				collectTestLabels(projectA, targetB), collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameTickDuration,
				collectTestLabels(projectB, targetA), collectTestFlatCounts(t, metricsNameTickDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"project": projectA, "operation": "observe.metrics", "status": "200"},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.1),
			collectTestProcessHistogram(t, metricsNameOperationDuration,
				metrics.Labels{"project": projectB, "operation": "observe.metrics", "status": "200"},
				collectTestFlatCounts(t, metricsNameOperationDuration, 1), 0.1),
		}}
		return metricsEndpointTestNewService(t, projects, trainReader, reader, observedAt), trainReader
	}

	t.Run("all_projects", func(t *testing.T) {
		svc, _ := newFixtures([]string{"*"}, targetA, targetB)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`devflow_queue_depth{project="acme/app",target="main"} 1`,
			`devflow_queue_depth{project="acme/app",target="side"} 0`,
			`devflow_queue_depth{project="beta/repo",target="main"} 2`,
			`devflow_tick_duration_seconds_count{project="acme/app",target="main"} 1`,
			`devflow_tick_duration_seconds_count{project="beta/repo",target="main"} 1`,
			`devflow_operation_duration_seconds_count{operation="observe.metrics",project="acme/app",status="200"} 1`,
			`devflow_operation_duration_seconds_count{operation="observe.metrics",project="beta/repo",status="200"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		if strings.Index(body, `project="acme/app"`) > strings.Index(body, `project="beta/repo"`) {
			t.Errorf("projects are not ordered by name:\n%s", body)
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		svc, trainReader := newFixtures([]string{"*"}, targetA, targetB)
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {projectA}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `devflow_queue_depth{project="acme/app",target="main"} 1`) ||
			!strings.Contains(body, `devflow_tick_duration_seconds_count{project="acme/app",target="main"} 1`) ||
			!strings.Contains(body, `devflow_operation_duration_seconds_count{operation="observe.metrics",project="acme/app",status="200"} 1`) {
			t.Errorf("body missing acme/app samples:\n%s", body)
		}
		if strings.Contains(body, projectB) {
			t.Errorf("body leaked beta/repo samples:\n%s", body)
		}
		for _, call := range trainReader.configSnapshot() {
			if call.project != projectA {
				t.Errorf("Config called for %q, want only %q", call.project, projectA)
			}
		}
	})

	t.Run("target_filter", func(t *testing.T) {
		svc, _ := newFixtures([]string{"*"}, targetA, targetB)
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"target": {targetA}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`devflow_queue_depth{project="acme/app",target="main"} 1`,
			`devflow_queue_depth{project="beta/repo",target="main"} 2`,
			`devflow_tick_duration_seconds_count{project="acme/app",target="main"} 1`,
			`devflow_tick_duration_seconds_count{project="beta/repo",target="main"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		if strings.Contains(body, `target="side"`) {
			t.Errorf("body leaked side target samples:\n%s", body)
		}
		for _, want := range []string{
			`devflow_operation_duration_seconds_count{operation="observe.metrics",project="acme/app",status="200"} 1`,
			`devflow_operation_duration_seconds_count{operation="observe.metrics",project="beta/repo",status="200"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing untargeted process histogram %q\n%s", want, body)
			}
		}
	})

	t.Run("project_and_target_filter", func(t *testing.T) {
		svc, _ := newFixtures([]string{"*"}, targetA, targetB)
		query := url.Values{"project": {projectA}, "target": {targetA}}
		recorder := metricsEndpointTestRequest(t, svc, query, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `devflow_queue_depth{project="acme/app",target="main"} 1`) {
			t.Errorf("body missing selected sample:\n%s", body)
		}
		if !strings.Contains(body, `devflow_operation_duration_seconds_count{operation="observe.metrics",project="acme/app",status="200"} 1`) {
			t.Errorf("body missing untargeted process histogram for acme/app:\n%s", body)
		}
		for _, forbidden := range []string{projectB, `target="side"`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("body contains %q:\n%s", forbidden, body)
			}
		}
	})

	t.Run("invalid_project", func(t *testing.T) {
		svc, trainReader := newFixtures([]string{"*"}, targetA, targetB)
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {"bad"}}, "")
		body := metricsEndpointTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "owner/repo") {
			t.Errorf("detail = %q, want owner/repo explanation", body.Detail)
		}
		if len(trainReader.configSnapshot()) != 0 || len(trainReader.statusSnapshot()) != 0 {
			t.Errorf("invalid project called train")
		}
	})

	t.Run("unknown_project", func(t *testing.T) {
		svc, _ := newFixtures([]string{"*"}, targetA, targetB)
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {"acme/missing"}}, "")
		metricsEndpointTestAssertProblem(t, recorder, apperr.UnknownProject, http.StatusNotFound)
	})

	t.Run("target_not_allowed_and_not_registered", func(t *testing.T) {
		svc, _ := newFixtures([]string{"main"}, targetA)
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {projectA}, "target": {"other"}}, "")
		metricsEndpointTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
		if len(trainReaderStatusCalls(svc)) != 0 {
			t.Errorf("rejected target called Status")
		}

		wildcardSvc, _ := newFixtures([]string{"*"}, targetA)
		recorder = metricsEndpointTestRequest(t, wildcardSvc, url.Values{"project": {projectA}, "target": {"other"}}, "")
		metricsEndpointTestAssertProblem(t, recorder, apperr.NotFound, http.StatusNotFound)
	})
}

func trainReaderStatusCalls(svc *metricsService) []collectTestStatusCall {
	reader, ok := svc.train.(*collectTestTrainReader)
	if !ok {
		return nil
	}
	return reader.statusSnapshot()
}

// TestObserveMetricsEndpointFailureAndDisabled checks disabled endpoints,
// all-target and partial failures, and explicit project error mapping.
func TestObserveMetricsEndpointFailureAndDisabled(t *testing.T) {
	const (
		project = "acme/app"
		target  = "main"
	)
	observedAt := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	t.Run("disabled", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*config)
		}{
			{name: "metrics_false", mutate: func(cfg *config) { cfg.Metrics = false }},
			{name: "enabled_false", mutate: func(cfg *config) { cfg.Enabled = false }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := collectTestDefaultConfig()
				tc.mutate(&cfg)
				trainReader := &collectTestTrainReader{}
				svc := collectTestNewService(cfg, trainReader, nil, nil, nil, observedAt)
				recorder := metricsEndpointTestRequest(t, svc, nil, observeAcceptMediaType+"; version=2")
				metricsEndpointTestAssertProblem(t, recorder, apperr.NotFound, http.StatusNotFound)
				if len(trainReader.configSnapshot()) != 0 {
					t.Errorf("disabled metrics endpoint called Config")
				}
			})
		}
	})

	t.Run("all_targets_fail", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets: []train.TargetConfig{
						{Name: "a", Source: "configured"},
						{Name: "b", Source: "configured"},
					},
				}, nil
			},
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, collectTestLegacyProblem{
					status:      502,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      "train dependency down",
				}
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		body := metricsEndpointTestAssertProblem(t, recorder, apperr.ExternalUnavailable, http.StatusBadGateway)
		if body.Detail != "metrics collection failed for all targets" {
			t.Errorf("detail = %q, want all-targets failure detail", body.Detail)
		}
	})

	t.Run("partial_failure", func(t *testing.T) {
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets: []train.TargetConfig{
						{Name: "good", Source: "configured"},
						{Name: "bad", Source: "configured"},
					},
				}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				if gotTarget == "bad" {
					return train.StatusResponse{}, errors.New("bad target unavailable")
				}
				return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt)
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `devflow_queue_depth{project="acme/app",target="good"} 0`) {
			t.Errorf("body missing good target:\n%s", body)
		}
		if strings.Contains(body, `target="bad"`) {
			t.Errorf("body contains failed target:\n%s", body)
		}
	})

	t.Run("explicit_project_error_mapping", func(t *testing.T) {
		cases := []struct {
			name           string
			query          url.Values
			configErr      error
			statusErr      error
			wantCode       apperr.Code
			wantStatus     int
			forbidden      []string
			wantDetailPart string
		}{
			{
				name:       "legacy_dependency_unavailable",
				query:      url.Values{"project": {project}},
				configErr:  collectTestLegacyProblem{status: 502, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "token=supersecret target unavailable"},
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbidden:  []string{"supersecret", "token=supersecret"},
			},
			{
				name:       "legacy_invalid_request",
				query:      url.Values{"project": {project}},
				configErr:  collectTestLegacyProblem{status: 400, problemType: observeTestProblemPrefix + "invalid-request", detail: "bad target"},
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "legacy_stopping",
				query:      url.Values{"project": {project}},
				configErr:  collectTestLegacyProblem{status: 503, problemType: observeTestProblemPrefix + "stopping", detail: "train is stopping"},
				wantCode:   apperr.Stopping,
				wantStatus: http.StatusServiceUnavailable,
			},
			{
				name:       "plain_error_internal_no_leak",
				query:      url.Values{"project": {project}},
				configErr:  errors.New("dial tcp secret internal detail"),
				wantCode:   apperr.Internal,
				wantStatus: http.StatusInternalServerError,
				forbidden:  []string{"dial tcp", "secret internal detail"},
			},
			{
				name:       "status_not_found_read_mapping",
				query:      url.Values{"project": {project}, "target": {target}},
				statusErr:  collectTestLegacyProblem{status: 404, problemType: observeTestProblemPrefix + "not-found", detail: "target missing"},
				wantCode:   apperr.NotFound,
				wantStatus: http.StatusNotFound,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				trainReader := &collectTestTrainReader{
					configFn: func(context.Context, string) (train.ConfigResponse, error) {
						if tc.configErr != nil {
							return train.ConfigResponse{}, tc.configErr
						}
						return train.ConfigResponse{
							AllowedTargets: []string{"*"},
							Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
						}, nil
					},
					statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
						if tc.statusErr != nil {
							return train.StatusResponse{}, tc.statusErr
						}
						return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
					},
					reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
						return train.ReportResponse{Target: in.Target}, nil
					},
				}
				projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
				svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt)
				recorder := metricsEndpointTestRequest(t, svc, tc.query, "")
				body := metricsEndpointTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
				for _, forbidden := range tc.forbidden {
					if strings.Contains(body.Detail, forbidden) || strings.Contains(recorder.Body.String(), forbidden) {
						t.Errorf("response leaks %q: %s", forbidden, recorder.Body.String())
					}
				}
				if tc.wantDetailPart != "" && !strings.Contains(body.Detail, tc.wantDetailPart) {
					t.Errorf("detail = %q, want %q", body.Detail, tc.wantDetailPart)
				}
			})
		}
	})
}

// TestObserveMetricsEndpointAcceptNegotiation checks supported and unsupported
// Accept media types and versions without calling train on refusal.
func TestObserveMetricsEndpointAcceptNegotiation(t *testing.T) {
	const (
		project = "acme/app"
		target  = "main"
	)
	observedAt := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	newService := func(t *testing.T) (*metricsService, *collectTestTrainReader) {
		t.Helper()
		trainReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: target, Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{Target: in.Target}, nil
			},
		}
		projects := &collectTestProjectLister{projects: []external.Project{{ID: 1, Name: project}}}
		return metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt), trainReader
	}

	accepted := []string{
		"",
		"application/json",
		"*/*",
		observeAcceptMediaType,
		observeAcceptMediaType + "; version=1",
		observeAcceptMediaType + `; version="1"`,
		observeAcceptMediaType + "; version=2; q=0",
		"application/vnd.other+json; version=2",
	}
	for _, accept := range accepted {
		t.Run("accepted:"+accept, func(t *testing.T) {
			svc, _ := newService(t)
			recorder := metricsEndpointTestRequest(t, svc, nil, accept)
			if recorder.Code != http.StatusOK {
				t.Fatalf("Accept %q status = %d, want 200: %s", accept, recorder.Code, recorder.Body.String())
			}
			metricsEndpointTestAssertSuccessHeaders(t, recorder)
		})
	}

	for _, accept := range []string{
		observeAcceptMediaType + "; version=2",
		observeAcceptMediaType + "; version=999",
	} {
		t.Run("refused:"+accept, func(t *testing.T) {
			svc, trainReader := newService(t)
			recorder := metricsEndpointTestRequest(t, svc, nil, accept)
			body := metricsEndpointTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
			if !strings.Contains(body.Detail, "unsupported observe API version") {
				t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
			}
			if strings.Contains(recorder.Body.String(), "supported_schemas") || recorder.Code == http.StatusNotAcceptable {
				t.Errorf("response kept legacy 406 extensions: code=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if len(trainReader.configSnapshot()) != 0 || len(trainReader.statusSnapshot()) != 0 {
				t.Errorf("refused Accept called train")
			}
		})
	}
}

// TestObserveMetricsReportSamplesPrometheusAndFilters checks report gauges and
// validated report histograms in Prometheus text with sorted labels, HELP/TYPE
// lines, histogram buckets, project/target filtering, project isolation and no
// observe counter samples.
func TestObserveMetricsReportSamplesPrometheusAndFilters(t *testing.T) {
	const (
		projectA   = "acme/app"
		projectB   = "beta/repo"
		targetMain = "main"
		targetSide = "side"
	)
	observedAt := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	countsA := []uint64{0, 1, 2, 3, 3, 4, 4, 4, 4, 4, 4, 4}
	countsB := []uint64{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}

	trainReader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			if project != projectA && project != projectB {
				return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project %s not registered", project)
			}
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets: []train.TargetConfig{
					{Name: targetMain, Source: "configured"},
					{Name: targetSide, Source: "configured"},
				},
			}, nil
		},
		statusFn: func(_ context.Context, _, target string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: target, ObservedAt: observedAt}, nil
		},
		reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
			validHistogram := collectTestReportHistogram(t, "devflow_check_run_duration_seconds",
				map[string]string{"result": "passed"}, countsA, 42.5)
			switch {
			case project == projectA && in.Target == targetMain:
				invalidHistogram := collectTestReportHistogram(t, "devflow_check_run_duration_seconds",
					map[string]string{"result": "passed"}, countsA, 42.5)
				invalidHistogram.Name = "devflow_unknown_histogram"
				return train.ReportResponse{
					Target: in.Target,
					Landed: []train.ReportLanded{{SegmentID: 1}, {SegmentID: 2}},
					Voided: []train.ReportVoided{{SegmentID: 3, Reason: "cancelled"}},
					Checks: train.ReportChecks{Runs: 4, Passed: 3, Failed: 1},
					Rates: train.ReportRates{
						FirstPass:               collectTestFloatPtr(0.5),
						FirstPassDenominator:    2,
						MedianTimeToLandSeconds: 120,
					},
					Retries:       1,
					UrgentInserts: 2,
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{
						validHistogram, invalidHistogram,
					}},
				}, nil
			case project == projectA && in.Target == targetSide:
				return train.ReportResponse{
					Target: in.Target,
					Landed: []train.ReportLanded{{SegmentID: 4}},
					Rates: train.ReportRates{
						FirstPass:               collectTestFloatPtr(1),
						FirstPassDenominator:    1,
						MedianTimeToLandSeconds: 30,
					},
				}, nil
			default:
				betaHistogram := validHistogram
				betaHistogram.Counts = slices.Clone(countsB)
				betaHistogram.Count = int64(countsB[len(countsB)-1])
				betaHistogram.SumSeconds = 7.5
				return train.ReportResponse{
					Target: in.Target,
					Landed: []train.ReportLanded{{SegmentID: 5}},
					Checks: train.ReportChecks{Runs: 1, Passed: 1},
					Rates: train.ReportRates{
						FirstPass:               collectTestFloatPtr(1),
						FirstPassDenominator:    1,
						MedianTimeToLandSeconds: 60,
					},
					Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{
						betaHistogram,
					}},
				}, nil
			}
		},
	}
	projects := &collectTestProjectLister{projects: []external.Project{
		{ID: 1, Name: projectB},
		{ID: 2, Name: projectA},
	}}
	svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt)
	histDef, _ := metrics.LookupMetric("devflow_check_run_duration_seconds")

	t.Run("all_projects_prometheus_text", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		body := recorder.Body.String()
		for _, want := range []string{
			"# HELP devflow_first_pass_ratio First-pass success ratio over the 30-day window.",
			"# TYPE devflow_first_pass_ratio gauge",
			`devflow_first_pass_ratio{project="acme/app",target="main"} 0.5`,
			`devflow_time_to_land_seconds{project="acme/app",target="main"} 120`,
			`devflow_landed_30d{project="acme/app",target="main"} 2`,
			`devflow_landed_30d{project="beta/repo",target="main"} 1`,
			`devflow_voided_30d{project="acme/app",reason="cancelled",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/app",result="failed",target="main"} 1`,
			`devflow_check_runs_30d{project="acme/app",result="other",target="main"} 0`,
			`devflow_check_runs_30d{project="acme/app",result="passed",target="main"} 3`,
			`devflow_check_runs_30d{project="beta/repo",result="passed",target="main"} 1`,
			`devflow_retries_30d{project="acme/app",target="main"} 1`,
			`devflow_urgent_inserts_30d{project="acme/app",target="main"} 2`,
			"# HELP devflow_check_run_duration_seconds " + histDef.Help,
			"# TYPE devflow_check_run_duration_seconds histogram",
			`devflow_check_run_duration_seconds_bucket{project="acme/app",result="passed",target="main",le="5"} 0`,
			`devflow_check_run_duration_seconds_bucket{project="acme/app",result="passed",target="main",le="15"} 1`,
			`devflow_check_run_duration_seconds_bucket{project="acme/app",result="passed",target="main",le="60"} 3`,
			`devflow_check_run_duration_seconds_bucket{project="acme/app",result="passed",target="main",le="+Inf"} 4`,
			`devflow_check_run_duration_seconds_sum{project="acme/app",result="passed",target="main"} 42.5`,
			`devflow_check_run_duration_seconds_count{project="acme/app",result="passed",target="main"} 4`,
			`devflow_check_run_duration_seconds_bucket{project="beta/repo",result="passed",target="main",le="+Inf"} 1`,
			`devflow_check_run_duration_seconds_sum{project="beta/repo",result="passed",target="main"} 7.5`,
			`devflow_check_run_duration_seconds_count{project="beta/repo",result="passed",target="main"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		for _, forbidden := range []string{"devflow_unknown_histogram", "devflow_observe_", "merge_train"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("body contains %q:\n%s", forbidden, body)
			}
		}
		if strings.Index(body, `project="acme/app"`) > strings.Index(body, `project="beta/repo"`) {
			t.Errorf("projects are not ordered by name:\n%s", body)
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		before := len(trainReader.configSnapshot())
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {projectA}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`devflow_landed_30d{project="acme/app",target="main"} 2`,
			`devflow_landed_30d{project="acme/app",target="side"} 1`,
			`devflow_check_run_duration_seconds_count{project="acme/app",result="passed",target="main"} 4`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		if strings.Contains(body, projectB) {
			t.Errorf("body leaked %s:\n%s", projectB, body)
		}
		calls := trainReader.configSnapshot()[before:]
		if len(calls) != 1 || calls[0].project != projectA {
			t.Errorf("Config calls = %+v, want only %s", calls, projectA)
		}
	})

	t.Run("target_filter", func(t *testing.T) {
		before := len(trainReader.reportSnapshot())
		query := url.Values{"project": {projectA}, "target": {targetSide}}
		recorder := metricsEndpointTestRequest(t, svc, query, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`devflow_first_pass_ratio{project="acme/app",target="side"} 1`,
			`devflow_time_to_land_seconds{project="acme/app",target="side"} 30`,
			`devflow_landed_30d{project="acme/app",target="side"} 1`,
			`devflow_check_runs_30d{project="acme/app",result="passed",target="side"} 0`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		for _, forbidden := range []string{`target="main"`, projectB, "devflow_check_run_duration_seconds"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("body contains %q:\n%s", forbidden, body)
			}
		}
		calls := trainReader.reportSnapshot()[before:]
		if len(calls) != 1 || calls[0].project != projectA || calls[0].request.Target != targetSide {
			t.Errorf("Report calls = %+v, want one for %s/%s", calls, projectA, targetSide)
		}
	})
}

// TestObserveMetricsEndpointObserveCounters checks the metrics endpoint renders
// the three observe counter families with project labels and applies project
// and target filters, retaining untargeted request/delivery counters.
func TestObserveMetricsEndpointObserveCounters(t *testing.T) {
	const (
		projectA   = "acme/app"
		projectB   = "beta/repo"
		targetMain = "main"
		targetSide = "side"
	)
	observedAt := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	trainReader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			if project != projectA && project != projectB {
				return train.ConfigResponse{}, apperr.New(apperr.UnknownProject, "project %s not registered", project)
			}
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets: []train.TargetConfig{
					{Name: targetMain, Source: "configured"},
					{Name: targetSide, Source: "configured"},
				},
			}, nil
		},
		statusFn: func(_ context.Context, _, gotTarget string) (train.StatusResponse, error) {
			return train.StatusResponse{Target: gotTarget, ObservedAt: observedAt}, nil
		},
		reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
			return train.ReportResponse{Target: in.Target}, nil
		},
	}
	projects := &collectTestProjectLister{projects: []external.Project{
		{ID: 2, Name: projectB},
		{ID: 1, Name: projectA},
	}}
	counters := newObserveCounters()
	for _, project := range []string{projectA, projectB} {
		counters.addRequest(project, "observe.trains", 200)
		counters.addDelivered(project, "run_started")
		counters.addIncompatible(project, targetMain, "segment_landed")
		counters.addIncompatible(project, targetSide, "target_paused")
	}
	svc := metricsEndpointTestNewService(t, projects, trainReader, nil, observedAt, counters)

	t.Run("all_projects", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, nil, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		metricsEndpointTestAssertSuccessHeaders(t, recorder)
		body := recorder.Body.String()
		for _, want := range []string{
			"# HELP devflow_observe_events_delivered_total Total number of events delivered in change pages by this process.",
			"# TYPE devflow_observe_events_delivered_total counter",
			`devflow_observe_events_delivered_total{project="acme/app",type="run_started"} 1`,
			"# HELP devflow_observe_requests_total Total number of observe requests handled by this process.",
			"# TYPE devflow_observe_requests_total counter",
			`devflow_observe_requests_total{operation="observe.trains",project="acme/app",status="200"} 1`,
			`devflow_observe_requests_total{operation="observe.trains",project="beta/repo",status="200"} 1`,
			"# HELP devflow_observe_schema_incompatible_total Total number of events with an unsupported schema major version encountered by this process.",
			"# TYPE devflow_observe_schema_incompatible_total counter",
			`devflow_observe_schema_incompatible_total{event_type="segment_landed",project="acme/app",target="main"} 1`,
			`devflow_observe_schema_incompatible_total{event_type="target_paused",project="beta/repo",target="side"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
	})

	t.Run("project_filter", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"project": {projectA}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `devflow_observe_requests_total{operation="observe.trains",project="acme/app",status="200"} 1`) {
			t.Errorf("body missing acme/app counter:\n%s", body)
		}
		if strings.Contains(body, projectB) {
			t.Errorf("body leaked beta/repo counters:\n%s", body)
		}
	})

	t.Run("target_filter", func(t *testing.T) {
		recorder := metricsEndpointTestRequest(t, svc, url.Values{"target": {targetMain}}, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`devflow_observe_requests_total{operation="observe.trains",project="acme/app",status="200"} 1`,
			`devflow_observe_events_delivered_total{project="acme/app",type="run_started"} 1`,
			`devflow_observe_schema_incompatible_total{event_type="segment_landed",project="acme/app",target="main"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body missing %q\n%s", want, body)
			}
		}
		if strings.Contains(body, `target="side"`) {
			t.Errorf("body leaked side target counter:\n%s", body)
		}
	})
}
