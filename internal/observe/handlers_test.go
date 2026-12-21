package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/train"
)

type observeHandlersTestProblemBody struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func observeHandlersTestNewHandlers(reader trainReader, now time.Time, mutate ...func(*config)) *observeHandlers {
	cfg := defaultConfig()
	cfg.Enabled = true
	for _, fn := range mutate {
		fn(&cfg)
	}
	return &observeHandlers{
		cfg:    cfg,
		train:  reader,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:    func() time.Time { return now },
	}
}

func observeHandlersTestEngine(h *observeHandlers) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET(observeTrainsPath, trainsOperation.Handle(h.handleTrains))
	engine.GET(observeTrainPath, trainOperation.Handle(h.handleTrain))
	engine.GET(observeChangesPath, changesOperation.Handle(h.handleChanges))
	engine.GET(observeReportPath, reportOperation.Handle(h.handleReport))
	return engine
}

func observeHandlersTestDo(engine *gin.Engine, path string, query url.Values, headers map[string]string) *httptest.ResponseRecorder {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder
}

func observeHandlersTestAssertProblem(t *testing.T, recorder *httptest.ResponseRecorder,
	wantCode apperr.Code, wantStatus int,
) observeHandlersTestProblemBody {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", recorder.Code, wantStatus, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	var body observeHandlersTestProblemBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode problem body %q: %v", recorder.Body.String(), err)
	}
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
	for _, forbidden := range []string{"dependency-unavailable", "invalid-request", "supported_schemas"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("problem body contains legacy %q: %s", forbidden, raw)
		}
	}
	observeTestRequireOnlyDevflowURNs(t, "problem body", raw)
	return body
}

func observeHandlersTestAssertSuccessHeaders(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if got := recorder.Header().Get("Content-Type"); got != observeJSONMediaType {
		t.Errorf("Content-Type = %q, want %q", got, observeJSONMediaType)
	}
	if got := recorder.Header().Get(observeHeaderSchema); got != observeSchema {
		t.Errorf("%s = %q, want %q", observeHeaderSchema, got, observeSchema)
	}
	if got := recorder.Header().Get(observeHeaderCacheControl); got != observeCacheControlValue {
		t.Errorf("%s = %q, want %q", observeHeaderCacheControl, got, observeCacheControlValue)
	}
}

func observeHandlersTestReaderWithErr(err error, configCall bool) *collectTestTrainReader {
	reader := &collectTestTrainReader{}
	if configCall {
		reader.configFn = func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{}, err
		}
	} else {
		reader.statusFn = func(context.Context, string, string) (train.StatusResponse, error) {
			return train.StatusResponse{}, err
		}
	}
	return reader
}

// TestObserveRoutesRequireExplicitValidProject checks that every JSON route
// rejects missing, empty and malformed project query values without touching
// the train reader.
func TestObserveRoutesRequireExplicitValidProject(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reader := &collectTestTrainReader{}
	engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))

	routes := []struct {
		name string
		path string
	}{
		{"trains", observeTrainsPath},
		{"train", "/api/v1/observe/trains/main"},
		{"changes", "/api/v1/observe/trains/main/changes"},
		{"report", observeReportPath},
	}
	queries := []struct {
		name   string
		values url.Values
	}{
		{"missing", nil},
		{"empty", url.Values{"project": {""}}},
		{"invalid", url.Values{"project": {"bad"}}},
		{"empty_repo", url.Values{"project": {"acme/"}}},
		{"extra_slash", url.Values{"project": {"acme/a/b"}}},
		{"whitespace", url.Values{"project": {"   "}}},
	}
	for _, route := range routes {
		for _, query := range queries {
			t.Run(route.name+"/"+query.name, func(t *testing.T) {
				recorder := observeHandlersTestDo(engine, route.path, query.values, nil)
				body := observeHandlersTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
				if !strings.Contains(body.Detail, "owner/repo") && !strings.Contains(body.Detail, "project") {
					t.Errorf("detail = %q, want project owner/repo explanation", body.Detail)
				}
			})
		}
	}
	if calls := reader.configSnapshot(); len(calls) != 0 {
		t.Errorf("Config calls = %+v, want none", calls)
	}
	if calls := reader.statusSnapshot(); len(calls) != 0 {
		t.Errorf("Status calls = %+v, want none", calls)
	}
	if calls := reader.reportSnapshot(); len(calls) != 0 {
		t.Errorf("Report calls = %+v, want none", calls)
	}
	if calls := reader.eventsCallCount(); calls != 0 {
		t.Errorf("Events calls = %d, want 0", calls)
	}
}

// TestObserveRoutesResolveProjectMapErrors checks that reader errors become
// apperr values with devflow URNs, including legacy downstream problems and
// credential redaction.
func TestObserveRoutesResolveProjectMapErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}

	cases := []struct {
		name          string
		path          string
		configCall    bool
		err           error
		wantCode      apperr.Code
		wantStatus    int
		wantDetail    string
		forbidden     []string
		checkRedacted bool
	}{
		{
			name:       "apperr_unknown_project_config",
			path:       observeTrainsPath,
			configCall: true,
			err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "apperr_unknown_project_status",
			path:       "/api/v1/observe/trains/main",
			err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_not_found_config_becomes_unknown_project",
			path:       observeReportPath,
			configCall: true,
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "project missing"},
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_not_found_status_remains_not_found",
			path:       "/api/v1/observe/trains/main/changes",
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "target missing"},
			wantCode:   apperr.NotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_dependency_unavailable_config",
			path:       observeTrainsPath,
			configCall: true,
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "train dependency down"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			wantDetail: "train dependency down",
		},
		{
			name:       "legacy_dependency_unavailable_status",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "train dependency down"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			wantDetail: "train dependency down",
		},
		{
			name:       "legacy_invalid_request_config",
			path:       observeReportPath,
			configCall: true,
			err:        collectTestLegacyProblem{status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request", detail: "bad request"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "legacy_invalid_request_status",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request", detail: "bad request"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "stopping_detail",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusInternalServerError, problemType: observeTestProblemPrefix + "internal", detail: "train is stopping"},
			wantCode:   apperr.Stopping,
			wantStatus: http.StatusServiceUnavailable,
			wantDetail: "train is stopping",
		},
		{
			name:       "plain_error_becomes_internal_without_cause",
			path:       "/api/v1/observe/trains/main",
			err:        errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
			wantCode:   apperr.Internal,
			wantStatus: http.StatusInternalServerError,
			forbidden:  []string{"secret-token", "127.0.0.1"},
		},
		{
			name:       "credentials_redacted",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			wantDetail: "https://example.test/api",
			forbidden:  []string{"alice", "secret@", "token=abc", "tok123"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := observeHandlersTestReaderWithErr(tc.err, tc.configCall)
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			recorder := observeHandlersTestDo(engine, tc.path, projectQuery, nil)
			body := observeHandlersTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
			if tc.wantDetail != "" && !strings.Contains(body.Detail, tc.wantDetail) {
				t.Errorf("detail = %q, want substring %q", body.Detail, tc.wantDetail)
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(recorder.Body.String(), forbidden) {
					t.Errorf("problem body leaked %q: %s", forbidden, recorder.Body.String())
				}
			}
		})
	}

	t.Run("canceled_context_maps_to_external_unavailable", func(t *testing.T) {
		reader := &collectTestTrainReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, errors.New("upstream read failed")
			},
		}
		handlers := observeHandlersTestNewHandlers(reader, now)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := handlers.handleTrain(ctx, TrainRequest{Project: "acme/app", Target: "main"}, nil)
		mapped := requireObserveAppErr(t, err, apperr.ExternalUnavailable)
		if mapped.Detail == "" {
			t.Error("mapped detail is empty, want cancellation explanation")
		}
	})
}

// TestObserveRoutesPreserveCursorExpiredAndTimeout checks every observe JSON
// route returns 410 cursor-expired and 504 timeout problems with sanitized detail.
func TestObserveRoutesPreserveCursorExpiredAndTimeout(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}
	routes := []struct {
		name       string
		path       string
		configCall bool
	}{
		{"trains", observeTrainsPath, true},
		{"train", "/api/v1/observe/trains/main", false},
		{"changes", "/api/v1/observe/trains/main/changes", false},
		{"report", observeReportPath, true},
	}
	errors := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		wantDetail string
		forbidden  []string
	}{
		{
			name:       "cursor_expired",
			err:        apperr.New(apperr.CursorExpired, "cursor expired token=abc"),
			wantCode:   apperr.CursorExpired,
			wantStatus: http.StatusGone,
			wantDetail: "cursor expired token=[redacted]",
			forbidden:  []string{"token=abc"},
		},
		{
			name:       "timeout",
			err:        apperr.New(apperr.Timeout, "sync timed out Authorization: Bearer abc"),
			wantCode:   apperr.Timeout,
			wantStatus: http.StatusGatewayTimeout,
			wantDetail: "sync timed out Authorization=[redacted]",
			forbidden:  []string{"Bearer abc"},
		},
	}
	for _, route := range routes {
		for _, tc := range errors {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				reader := observeHandlersTestReaderWithErr(tc.err, route.configCall)
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				recorder := observeHandlersTestDo(engine, route.path, projectQuery, nil)
				body := observeHandlersTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
				if body.Detail != tc.wantDetail {
					t.Errorf("detail = %q, want %q", body.Detail, tc.wantDetail)
				}
				raw := recorder.Body.String()
				if strings.Contains(raw, "about:blank") || strings.Contains(raw, apperr.ProblemType(apperr.Internal)) {
					t.Errorf("problem body fell back to internal/about:blank: %s", raw)
				}
				for _, secret := range tc.forbidden {
					if strings.Contains(raw, secret) {
						t.Errorf("problem body leaked %q: %s", secret, raw)
					}
				}
			})
		}
	}
}

// TestObserveTrainsFullFleetView checks that the fleet view calls Status for
// every configured target in name order and projects all FleetEntry fields.
func TestObserveTrainsFullFleetView(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	observed := time.Date(2026, 12, 20, 10, 59, 0, 0, time.UTC)
	broken := &train.BreakageStatus{Since: observed.Add(-time.Hour), Failing: []train.FailureCheck{}}
	reader := &collectTestTrainReader{
		configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
			if project != "acme/app" {
				t.Errorf("Config project = %q, want acme/app", project)
			}
			return train.ConfigResponse{
				Targets: []train.TargetConfig{
					{Name: "side", Source: "implicit"},
					{Name: "main", Source: "configured"},
					{Name: "alpha", Source: "configured"},
				},
			}, nil
		},
		statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
			if project != "acme/app" {
				t.Errorf("Status project = %q, want acme/app", project)
			}
			switch target {
			case "alpha":
				return train.StatusResponse{
					Target:     target,
					TargetHead: "alpha-head",
					NextBase:   "alpha-base",
					Cursor:     7,
					ObservedAt: observed,
				}, nil
			case "main":
				return train.StatusResponse{
					Target:     target,
					TargetHead: "main-head",
					NextBase:   "main-base",
					Cursor:     42,
					ObservedAt: observed,
					Segments: []train.SegmentStatus{
						{SegmentID: 1, State: "passed", BlockedBy: "none"},
						{SegmentID: 2, State: "failed", BlockedBy: "failure_pending"},
						{SegmentID: 3, State: "failed", BlockedBy: "failure_pending"},
					},
					Broken: broken,
					Paused: train.PausedStatus{Paused: true, Since: observed.Add(-time.Minute), Reason: "maintenance"},
				}, nil
			case "side":
				return train.StatusResponse{
					Target:     target,
					TargetHead: "side-head",
					NextBase:   "side-base",
					Cursor:     9,
					ObservedAt: observed,
					Segments: []train.SegmentStatus{
						{SegmentID: 4, State: "failed", BlockedBy: "failure_pending"},
						{SegmentID: 5, State: "checking", BlockedBy: "waiting_for_check"},
					},
					Broken: broken,
				}, nil
			default:
				t.Errorf("unexpected Status target %q", target)
				return train.StatusResponse{}, nil
			}
		},
	}
	engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
	recorder := observeHandlersTestDo(engine, observeTrainsPath, url.Values{"project": {"acme/app"}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)

	var view FleetView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode FleetView: %v; body=%s", err, recorder.Body.String())
	}
	want := FleetView{
		Schema: fleetViewSchema,
		Targets: []FleetEntry{
			{
				Target: "alpha", Source: "configured", Phase: "idle",
				Cursor: 7, Head: "alpha-head", NextBase: "alpha-base", ObservedAt: observed,
			},
			{
				Target: "main", Source: "configured", Phase: "paused",
				Cursor: 42, Head: "main-head", NextBase: "main-base",
				OpenSegments: 3, FailedSegments: 2, Broken: true, Paused: true, ObservedAt: observed,
			},
			{
				Target: "side", Source: "implicit", Phase: "broken",
				Cursor: 9, Head: "side-head", NextBase: "side-base",
				OpenSegments: 2, FailedSegments: 1, Broken: true, ObservedAt: observed,
			},
		},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("FleetView = %+v, want %+v", view, want)
	}
	statusCalls := reader.statusSnapshot()
	wantOrder := []string{"alpha", "main", "side"}
	if len(statusCalls) != len(wantOrder) {
		t.Fatalf("Status calls = %+v, want %v", statusCalls, wantOrder)
	}
	for index, call := range statusCalls {
		if call.project != "acme/app" || call.target != wantOrder[index] {
			t.Errorf("Status call %d = %+v, want project acme/app target %s", index, call, wantOrder[index])
		}
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw body: %v", err)
	}
	if _, ok := raw["project"]; ok {
		t.Error("FleetView body contains project")
	}
	targets, ok := raw["targets"].([]any)
	if !ok || len(targets) != 3 {
		t.Fatalf("targets = %#v, want 3 entries", raw["targets"])
	}
	if entry, ok := targets[0].(map[string]any); !ok || entry["target"] != "alpha" {
		t.Errorf("targets[0] = %#v, want alpha", targets[0])
	}

	t.Run("empty_targets_array", func(t *testing.T) {
		emptyReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, nil
			},
		}
		emptyEngine := observeHandlersTestEngine(observeHandlersTestNewHandlers(emptyReader, now))
		recorder := observeHandlersTestDo(emptyEngine, observeTrainsPath, url.Values{"project": {"acme/app"}}, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		var raw map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw body: %v", err)
		}
		targets, ok := raw["targets"].([]any)
		if !ok || len(targets) != 0 {
			t.Errorf("targets = %#v, want empty array", raw["targets"])
		}
		if len(emptyReader.statusSnapshot()) != 0 {
			t.Errorf("Status calls = %+v, want none", emptyReader.statusSnapshot())
		}
	})

	t.Run("same_target_names_isolated_by_project", func(t *testing.T) {
		isolated := &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				if project != "acme/one" && project != "acme/two" {
					t.Errorf("Config project = %q, want acme/one or acme/two", project)
				}
				return train.ConfigResponse{
					Targets: []train.TargetConfig{{Name: "main", Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if target != "main" {
					t.Errorf("Status target = %q, want main", target)
				}
				switch project {
				case "acme/one":
					return train.StatusResponse{Target: target, Cursor: 11, TargetHead: "one-head", ObservedAt: observed}, nil
				case "acme/two":
					return train.StatusResponse{Target: target, Cursor: 22, TargetHead: "two-head", ObservedAt: observed}, nil
				default:
					t.Errorf("Status project = %q, want acme/one or acme/two", project)
					return train.StatusResponse{}, nil
				}
			},
		}
		isolatedEngine := observeHandlersTestEngine(observeHandlersTestNewHandlers(isolated, now))
		for project, wantCursor := range map[string]int64{"acme/one": 11, "acme/two": 22} {
			rec := observeHandlersTestDo(isolatedEngine, observeTrainsPath, url.Values{"project": {project}}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("project %s status = %d, want 200: %s", project, rec.Code, rec.Body.String())
			}
			var got FleetView
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode FleetView: %v", err)
			}
			if len(got.Targets) != 1 || got.Targets[0].Target != "main" || got.Targets[0].Cursor != wantCursor {
				t.Errorf("project %s FleetView = %+v, want main cursor %d", project, got.Targets, wantCursor)
			}
		}
	})
}

// TestObserveTrainsPartialFailureUnknownEntry checks that one target's failure
// produces an unknown entry and a redacted log without failing the fleet view.
func TestObserveTrainsPartialFailureUnknownEntry(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 30, 0, 0, time.UTC)
	observed := time.Date(2026, 12, 20, 11, 29, 0, 0, time.UTC)
	reader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{
				Targets: []train.TargetConfig{
					{Name: "side", Source: "implicit"},
					{Name: "main", Source: "configured"},
				},
			}, nil
		},
		statusFn: func(_ context.Context, _ string, target string) (train.StatusResponse, error) {
			switch target {
			case "main":
				return train.StatusResponse{
					Target:     target,
					TargetHead: "main-head",
					NextBase:   "main-base",
					Cursor:     17,
					ObservedAt: observed,
					Segments:   []train.SegmentStatus{{SegmentID: 1, State: "passed", BlockedBy: "none"}},
				}, nil
			case "side":
				return train.StatusResponse{}, collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed",
				}
			default:
				t.Errorf("unexpected Status target %q", target)
				return train.StatusResponse{}, nil
			}
		},
	}
	var logBuf bytes.Buffer
	handlers := observeHandlersTestNewHandlers(reader, now)
	handlers.logger = slog.New(slog.NewJSONHandler(&logBuf, nil))
	engine := observeHandlersTestEngine(handlers)
	recorder := observeHandlersTestDo(engine, observeTrainsPath, url.Values{"project": {"acme/app"}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)

	var view FleetView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode FleetView: %v; body=%s", err, recorder.Body.String())
	}
	want := FleetView{
		Schema: fleetViewSchema,
		Targets: []FleetEntry{
			{
				Target: "main", Source: "configured", Phase: "running",
				Cursor: 17, Head: "main-head", NextBase: "main-base",
				OpenSegments: 1, ObservedAt: observed,
			},
			{Target: "side", Source: "implicit", Phase: "unknown"},
		},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("FleetView = %+v, want %+v", view, want)
	}
	if len(reader.statusSnapshot()) != 2 {
		t.Errorf("Status calls = %+v, want 2", reader.statusSnapshot())
	}
	rawBody := recorder.Body.String()
	for _, forbidden := range []string{"alice", "secret@", "token=abc", "tok123", "dependency-unavailable", observeTestProblemPrefix, "example.test"} {
		if strings.Contains(rawBody, forbidden) {
			t.Errorf("FleetView body leaked %q: %s", forbidden, rawBody)
		}
	}
	var foundLog bool
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] != "observe.train_read_failed" {
			continue
		}
		foundLog = true
		if entry["operation"] != "observe.trains" {
			t.Errorf("log operation = %v, want observe.trains", entry["operation"])
		}
		if entry["target"] != "side" {
			t.Errorf("log target = %v, want side", entry["target"])
		}
		if entry["project"] != "acme/app" {
			t.Errorf("log project = %v, want acme/app", entry["project"])
		}
		cause, _ := entry["cause"].(string)
		if cause == "" || !strings.Contains(cause, "[redacted]") {
			t.Errorf("log cause = %q, want redacted cause", cause)
		}
		for _, secret := range []string{"alice", "secret@", "token=abc", "tok123"} {
			if strings.Contains(cause, secret) {
				t.Errorf("log cause leaked %q: %q", secret, cause)
			}
		}
	}
	if !foundLog {
		t.Errorf("no observe.train_read_failed log found: %s", logBuf.String())
	}
}

// TestObserveTrainsAllFailedAndConfigErrors checks whole-fleet failures,
// stopping propagation, cancellation and Config error mapping.
func TestObserveTrainsAllFailedAndConfigErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}
	allFailReader := func(statusErr error) *collectTestTrainReader {
		return &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					Targets: []train.TargetConfig{
						{Name: "side", Source: "implicit"},
						{Name: "main", Source: "configured"},
					},
				}, nil
			},
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, statusErr
			},
		}
	}

	t.Run("all_targets_fail", func(t *testing.T) {
		reader := allFailReader(errors.New("upstream failed Authorization: Bearer abc.def token=xyz"))
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeTrainsPath, projectQuery, nil)
		body := observeHandlersTestAssertProblem(t, recorder, apperr.ExternalUnavailable, http.StatusBadGateway)
		if body.Detail == "" {
			t.Error("detail is empty, want safe text")
		}
		for _, forbidden := range []string{"abc.def", "token=xyz", "Authorization"} {
			if strings.Contains(recorder.Body.String(), forbidden) {
				t.Errorf("problem body leaked %q: %s", forbidden, recorder.Body.String())
			}
		}
		if len(reader.statusSnapshot()) != 2 {
			t.Errorf("Status calls = %+v, want 2", reader.statusSnapshot())
		}
	})

	t.Run("all_targets_stopping", func(t *testing.T) {
		reader := allFailReader(collectTestLegacyProblem{
			status:      http.StatusServiceUnavailable,
			problemType: observeTestProblemPrefix + "stopping",
			detail:      "train is stopping",
		})
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeTrainsPath, projectQuery, nil)
		body := observeHandlersTestAssertProblem(t, recorder, apperr.Stopping, http.StatusServiceUnavailable)
		if !strings.Contains(body.Detail, "train is stopping") {
			t.Errorf("detail = %q, want train is stopping", body.Detail)
		}
		if len(reader.statusSnapshot()) != 2 {
			t.Errorf("Status calls = %+v, want 2", reader.statusSnapshot())
		}
	})

	t.Run("partial_success_with_stopping_target", func(t *testing.T) {
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					Targets: []train.TargetConfig{{Name: "main"}, {Name: "side"}},
				}, nil
			},
			statusFn: func(_ context.Context, _ string, target string) (train.StatusResponse, error) {
				if target == "main" {
					return train.StatusResponse{Target: target, Cursor: 4, ObservedAt: now}, nil
				}
				return train.StatusResponse{}, apperr.New(apperr.Stopping, "train is stopping")
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeTrainsPath, projectQuery, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		var view FleetView
		if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode FleetView: %v", err)
		}
		if len(view.Targets) != 2 || view.Targets[1].Target != "side" || view.Targets[1].Phase != "unknown" {
			t.Errorf("FleetView targets = %+v, want side unknown", view.Targets)
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		reader := allFailReader(errors.New("upstream read failed"))
		handlers := observeHandlersTestNewHandlers(reader, now)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := handlers.handleTrains(ctx, TrainsRequest{Project: "acme/app"}, nil)
		mapped := requireObserveAppErr(t, err, apperr.ExternalUnavailable)
		if mapped.Detail == "" {
			t.Error("mapped detail is empty, want cancellation explanation")
		}
	})

	configCases := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		forbidden  []string
	}{
		{
			name:       "apperr_unknown_project",
			err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_not_found_becomes_unknown_project",
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "project missing"},
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "apperr_external_unavailable",
			err:        apperr.New(apperr.ExternalUnavailable, "train unavailable"),
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "legacy_dependency_unavailable",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "train dependency down token=secret"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			forbidden:  []string{"token=secret", "dependency-unavailable", observeTestProblemPrefix},
		},
		{
			name:       "apperr_stopping",
			err:        apperr.New(apperr.Stopping, "train is stopping"),
			wantCode:   apperr.Stopping,
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "legacy_stopping",
			err:        collectTestLegacyProblem{status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "stopping", detail: "service is stopping"},
			wantCode:   apperr.Stopping,
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "legacy_invalid_request",
			err:        collectTestLegacyProblem{status: http.StatusBadRequest, problemType: observeTestProblemPrefix + "invalid-request", detail: "bad request"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "plain_error_is_internal",
			err:        errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
			wantCode:   apperr.Internal,
			wantStatus: http.StatusInternalServerError,
			forbidden:  []string{"secret-token", "127.0.0.1"},
		},
		{
			name:       "canceled_context_maps_external_unavailable",
			err:        context.Canceled,
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
		},
	}
	for _, tc := range configCases {
		t.Run("config_"+tc.name, func(t *testing.T) {
			reader := observeHandlersTestReaderWithErr(tc.err, true)
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			recorder := observeHandlersTestDo(engine, observeTrainsPath, projectQuery, nil)
			body := observeHandlersTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
			if tc.wantCode != apperr.Internal && body.Detail == "" {
				t.Error("detail is empty, want safe explanation")
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(recorder.Body.String(), forbidden) {
					t.Errorf("problem body leaked %q: %s", forbidden, recorder.Body.String())
				}
			}
			if len(reader.statusSnapshot()) != 0 {
				t.Errorf("Config failure called Status: %+v", reader.statusSnapshot())
			}
		})
	}
}

// TestObserveTrainsRequiresExplicitProjectAndAccept checks explicit project
// and Accept validation happen before any train reader call.
func TestObserveTrainsRequiresExplicitProjectAndAccept(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	newReader := func() *collectTestTrainReader {
		return &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					Targets: []train.TargetConfig{{Name: "main", Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, _ string, target string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: target, Cursor: 3, ObservedAt: now}, nil
			},
		}
	}

	invalidProjects := []struct {
		name  string
		query url.Values
	}{
		{"missing", nil},
		{"empty", url.Values{"project": {""}}},
		{"invalid", url.Values{"project": {"bad"}}},
		{"empty_repo", url.Values{"project": {"acme/"}}},
		{"extra_slash", url.Values{"project": {"acme/a/b"}}},
		{"whitespace", url.Values{"project": {"   "}}},
	}
	for _, tc := range invalidProjects {
		t.Run("project_"+tc.name, func(t *testing.T) {
			reader := newReader()
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			recorder := observeHandlersTestDo(engine, observeTrainsPath, tc.query, nil)
			body := observeHandlersTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
			if !strings.Contains(body.Detail, "project") {
				t.Errorf("detail = %q, want project explanation", body.Detail)
			}
			if len(reader.configSnapshot()) != 0 || len(reader.statusSnapshot()) != 0 {
				t.Errorf("invalid project called train: config=%+v status=%+v", reader.configSnapshot(), reader.statusSnapshot())
			}
		})
	}

	t.Run("unsupported_accept_version", func(t *testing.T) {
		reader := newReader()
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeTrainsPath, url.Values{"project": {"acme/app"}}, map[string]string{
			"Accept": observeAcceptMediaType + "; version=2",
		})
		body := observeHandlersTestAssertProblem(t, recorder, apperr.InvalidArgument, http.StatusBadRequest)
		if !strings.Contains(body.Detail, "unsupported observe API version") {
			t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
		}
		if len(reader.configSnapshot()) != 0 || len(reader.statusSnapshot()) != 0 {
			t.Errorf("unsupported Accept called train: config=%+v status=%+v", reader.configSnapshot(), reader.statusSnapshot())
		}
	})

	t.Run("accepted_accept_versions", func(t *testing.T) {
		for _, accept := range []string{"", "application/json", "*/*", observeAcceptMediaType, observeAcceptMediaType + "; version=1"} {
			reader := newReader()
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			recorder := observeHandlersTestDo(engine, observeTrainsPath, url.Values{"project": {"acme/app"}}, map[string]string{
				"Accept": accept,
			})
			if recorder.Code != http.StatusOK {
				t.Fatalf("Accept %q status = %d, want 200: %s", accept, recorder.Code, recorder.Body.String())
			}
			observeHandlersTestAssertSuccessHeaders(t, recorder)
			configCalls := reader.configSnapshot()
			if len(configCalls) != 1 || configCalls[0].project != "acme/app" {
				t.Errorf("Accept %q Config calls = %+v, want acme/app", accept, configCalls)
			}
			statusCalls := reader.statusSnapshot()
			if len(statusCalls) != 1 || statusCalls[0].project != "acme/app" || statusCalls[0].target != "main" {
				t.Errorf("Accept %q Status calls = %+v, want acme/app main", accept, statusCalls)
			}
		}
	})
}

// TestObserveTrainFullViewAndETag checks that GET /trains/:target projects the
// complete TrainView with weak ETag, cursor and schema headers, and that only
// segment age is excluded from the ETag hash.
func TestObserveTrainFullViewAndETag(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	observedAt := time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC)
	blockedDetail := "waiting for predecessor"
	maxJobs := 4
	inProgress := 2
	online := 3
	busy := 1
	available := 2
	head := "headsha"
	statusFor := func() train.StatusResponse {
		return train.StatusResponse{
			Target:     "feature/foo",
			TargetHead: head,
			NextBase:   "basesha",
			Cursor:     42,
			ObservedAt: observedAt,
			Segments: []train.SegmentStatus{
				{
					SegmentID:     7,
					Kind:          "segment",
					Branch:        "train/feature~foo/one",
					Base:          "base1",
					Head:          "head1",
					State:         "accepted",
					Tag:           "tag-one",
					RequestedBy:   "alice",
					AcceptedAt:    now.Add(-90 * time.Second),
					BlockedBy:     "predecessor_not_landed",
					BlockedDetail: &blockedDetail,
				},
				{
					SegmentID:   8,
					Kind:        "urgent",
					Branch:      "train/feature~foo/two",
					Base:        "base2",
					Head:        "head2",
					State:       "failed",
					Tag:         "tag-two",
					RequestedBy: "bob",
					AcceptedAt:  now.Add(15 * time.Second),
					BlockedBy:   "failure_pending",
					Failure: &train.FailureEvidence{
						Checks:        []train.FailureCheck{},
						DiffFiles:     []string{"a.go"},
						DiffFileCount: 1,
						Attempts:      2,
					},
				},
			},
			Broken: &train.BreakageStatus{
				Since:      now.Add(-time.Hour),
				Failing:    []train.FailureCheck{{Check: "ci"}},
				LastPassed: "last-passed",
			},
			Paused: train.PausedStatus{
				Paused: true,
				Since:  now.Add(-time.Minute),
				Reason: "maintenance",
			},
			Resources: map[string]train.ResourceStatus{
				"ubuntu": {
					Online:    &online,
					Busy:      &busy,
					Pending:   0,
					Available: nil,
				},
				"hosted": {
					MaxConcurrentJobs: &maxJobs,
					InProgress:        &inProgress,
					Pending:           1,
					Available:         &available,
				},
			},
		}
	}
	current := now
	reader := &collectTestTrainReader{
		statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
			if project != "acme/app" || target != "feature/foo" {
				t.Errorf("Status(%q, %q), want (acme/app, feature/foo)", project, target)
			}
			return statusFor(), nil
		},
	}
	handlers := observeHandlersTestNewHandlers(reader, now)
	handlers.now = func() time.Time { return current }
	engine := observeHandlersTestEngine(handlers)
	path := "/api/v1/observe/trains/feature~foo"
	query := url.Values{"project": {"acme/app"}}
	recorder := observeHandlersTestDo(engine, path, query, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)
	if got := recorder.Header().Get(observeHeaderCursor); got != "42" {
		t.Errorf("%s = %q, want 42", observeHeaderCursor, got)
	}
	etag := recorder.Header().Get(observeHeaderETag)
	weakETagPattern := regexp.MustCompile(`^W/"[0-9a-f]{64}"$`)
	if !weakETagPattern.MatchString(etag) {
		t.Fatalf("ETag = %q, want weak sha256 ETag", etag)
	}
	var view TrainView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode TrainView: %v; body=%s", err, recorder.Body.String())
	}
	want := projectTrainView(statusFor(), now)
	if !reflect.DeepEqual(view, want) {
		t.Errorf("TrainView = %+v, want %+v", view, want)
	}
	if view.Schema != trainViewSchema || view.Target != "feature/foo" || view.Cursor != 42 ||
		!view.ObservedAt.Equal(observedAt) || view.Head != "headsha" || view.NextBase != "basesha" ||
		view.Phase != "paused" {
		t.Errorf("TrainView header fields = %+v", view)
	}
	if len(view.Segments) != 2 {
		t.Fatalf("segments = %+v, want 2", view.Segments)
	}
	first, second := view.Segments[0], view.Segments[1]
	if first.Position != 1 || first.Phase != "queued" || first.AgeSeconds != 90 ||
		first.Blocker.Reason != "predecessor_not_landed" ||
		string(first.Blocker.Detail) != `"waiting for predecessor"` || string(first.Failure) != "null" {
		t.Errorf("first segment = %+v", first)
	}
	if second.Position != 2 || second.Phase != "failed" || second.AgeSeconds != 0 ||
		second.Blocker.Reason != "failure_pending" || string(second.Blocker.Detail) != "null" ||
		!strings.Contains(string(second.Failure), `"a.go"`) {
		t.Errorf("second segment = %+v", second)
	}
	if view.Breakage == nil || !view.Breakage.Since.Equal(now.Add(-time.Hour)) ||
		!strings.Contains(string(view.Breakage.Failing), `"ci"`) ||
		view.Breakage.LastPassed == nil || *view.Breakage.LastPassed != "last-passed" {
		t.Errorf("breakage = %+v", view.Breakage)
	}
	if view.Paused == nil || !view.Paused.Since.Equal(now.Add(-time.Minute)) || view.Paused.Reason != "maintenance" {
		t.Errorf("paused = %+v", view.Paused)
	}
	if len(view.Resources) != 2 || view.Resources[0].Kind != "hosted" || view.Resources[0].Pool != "hosted" ||
		view.Resources[1].Kind != "self-hosted" || view.Resources[1].Pool != "ubuntu" {
		t.Errorf("resources = %+v", view.Resources)
	}
	if view.Resources[0].MaxConcurrentJobs == nil || *view.Resources[0].MaxConcurrentJobs != 4 ||
		view.Resources[0].InProgress != 2 || view.Resources[0].Available == nil || *view.Resources[0].Available != 2 ||
		view.Resources[1].Online != 3 || view.Resources[1].Busy != 1 || view.Resources[1].Available != nil {
		t.Errorf("resource fields = %+v", view.Resources)
	}
	rawBody := recorder.Body.String()
	for _, forbidden := range []string{`"project"`, "urn:", "supported_schemas"} {
		if strings.Contains(rawBody, forbidden) {
			t.Errorf("TrainView body contains legacy %q: %s", forbidden, rawBody)
		}
	}
	for name := range recorder.Header() {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "merge-train") || strings.HasPrefix(lower, "x-merge") {
			t.Errorf("TrainView response contains legacy header %q", name)
		}
	}

	current = now.Add(30 * time.Second)
	advanced := observeHandlersTestDo(engine, path, query, nil)
	if advanced.Code != http.StatusOK {
		t.Fatalf("advanced status = %d, want 200: %s", advanced.Code, advanced.Body.String())
	}
	if got := advanced.Header().Get(observeHeaderETag); got != etag {
		t.Errorf("ETag after age change = %q, want %q", got, etag)
	}
	var aged TrainView
	if err := json.Unmarshal(advanced.Body.Bytes(), &aged); err != nil {
		t.Fatalf("decode aged TrainView: %v", err)
	}
	if aged.Segments[0].AgeSeconds != 120 || aged.Segments[1].AgeSeconds != 15 {
		t.Errorf("aged segment ages = %+v, want 120 and 15", aged.Segments)
	}

	head = "changed-head"
	changed := observeHandlersTestDo(engine, path, query, nil)
	if changed.Code != http.StatusOK {
		t.Fatalf("changed status = %d, want 200: %s", changed.Code, changed.Body.String())
	}
	changedETag := changed.Header().Get(observeHeaderETag)
	if changedETag == etag {
		t.Errorf("ETag after content change = %q, want different", changedETag)
	}
	if !weakETagPattern.MatchString(changedETag) {
		t.Errorf("changed ETag = %q, want weak sha256 ETag", changedETag)
	}
}

// TestObserveTrainIfNoneMatch304AndHeaders checks weak If-None-Match
// matching, empty 304 bodies with preserved headers and 200 responses with the
// new ETag when content changes.
func TestObserveTrainIfNoneMatch304AndHeaders(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	observedAt := time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC)
	head := "headsha"
	reader := &collectTestTrainReader{
		statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
			if project != "acme/app" || target != "main" {
				t.Errorf("Status(%q, %q), want (acme/app, main)", project, target)
			}
			return train.StatusResponse{
				Target:     target,
				Cursor:     42,
				ObservedAt: observedAt,
				TargetHead: head,
				NextBase:   "basesha",
				Segments: []train.SegmentStatus{{
					SegmentID:  7,
					State:      "passed",
					BlockedBy:  "none",
					AcceptedAt: now.Add(-time.Minute),
				}},
			}, nil
		},
	}
	engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
	path := "/api/v1/observe/trains/main"
	query := url.Values{"project": {"acme/app"}}
	first := observeHandlersTestDo(engine, path, query, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", first.Code, first.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, first)
	etag := first.Header().Get(observeHeaderETag)
	if !regexp.MustCompile(`^W/"[0-9a-f]{64}"$`).MatchString(etag) {
		t.Fatalf("ETag = %q, want weak sha256 ETag", etag)
	}
	cursor := first.Header().Get(observeHeaderCursor)
	if cursor != "42" {
		t.Errorf("%s = %q, want 42", observeHeaderCursor, cursor)
	}

	for _, tc := range []struct {
		name        string
		ifNoneMatch string
		wantStatus  int
	}{
		{"same", etag, http.StatusNotModified},
		{"strong_equivalent", strings.TrimPrefix(etag, "W/"), http.StatusNotModified},
		{"lowercase_weak", "w/" + strings.TrimPrefix(etag, "W/"), http.StatusNotModified},
		{"list", `"other", ` + etag, http.StatusNotModified},
		{"padded", "  " + etag + "  ", http.StatusNotModified},
		{"wildcard", "*", http.StatusNotModified},
		{"empty", "", http.StatusOK},
		{"mismatch", `"other"`, http.StatusOK},
	} {
		t.Run("if_none_match_"+tc.name, func(t *testing.T) {
			rec := observeHandlersTestDo(engine, path, query, map[string]string{
				"If-None-Match": tc.ifNoneMatch,
			})
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get(observeHeaderETag); got != etag {
				t.Errorf("ETag = %q, want %q", got, etag)
			}
			if got := rec.Header().Get(observeHeaderCursor); got != cursor {
				t.Errorf("%s = %q, want %q", observeHeaderCursor, got, cursor)
			}
			if got := rec.Header().Get(observeHeaderSchema); got != observeSchema {
				t.Errorf("%s = %q, want %q", observeHeaderSchema, got, observeSchema)
			}
			if got := rec.Header().Get(observeHeaderCacheControl); got != observeCacheControlValue {
				t.Errorf("%s = %q, want %q", observeHeaderCacheControl, got, observeCacheControlValue)
			}
			if tc.wantStatus == http.StatusNotModified {
				if rec.Body.Len() != 0 {
					t.Errorf("304 body = %q, want empty", rec.Body.String())
				}
				return
			}
			if got := rec.Header().Get("Content-Type"); got != observeJSONMediaType {
				t.Errorf("Content-Type = %q, want %q", got, observeJSONMediaType)
			}
			var view TrainView
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatalf("decode TrainView: %v", err)
			}
			if view.Schema != trainViewSchema || view.Target != "main" {
				t.Errorf("TrainView = %+v, want main view", view)
			}
		})
	}

	t.Run("content_changed_returns_new_etag", func(t *testing.T) {
		head = "new-head"
		rec := observeHandlersTestDo(engine, path, query, map[string]string{"If-None-Match": etag})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		newETag := rec.Header().Get(observeHeaderETag)
		if newETag == "" || newETag == etag {
			t.Errorf("ETag = %q, want new ETag different from %q", newETag, etag)
		}
		if got := rec.Header().Get(observeHeaderCursor); got != cursor {
			t.Errorf("%s = %q, want %q", observeHeaderCursor, got, cursor)
		}
		var view TrainView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode TrainView: %v", err)
		}
		if view.Head != "new-head" {
			t.Errorf("head = %q, want new-head", view.Head)
		}
	})
}

// TestObserveTrainTargetDecodeAndErrors checks tilde decoding, explicit
// project and Accept validation, apperr mapping for read failures and
// redacted failure logs.
func TestObserveTrainTargetDecodeAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	observedAt := time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}

	t.Run("target_tilde_decoded", func(t *testing.T) {
		reader := &collectTestTrainReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				return train.StatusResponse{Target: target, Cursor: 3, ObservedAt: observedAt}, nil
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/feature~foo", projectQuery, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, rec)
		var got TrainView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode TrainView: %v", err)
		}
		if got.Target != "feature/foo" {
			t.Errorf("target = %q, want feature/foo", got.Target)
		}
		calls := reader.statusSnapshot()
		if len(calls) != 1 || calls[0].project != "acme/app" || calls[0].target != "feature/foo" {
			t.Errorf("Status calls = %+v, want acme/app feature/foo", calls)
		}
	})

	t.Run("project_and_accept_rejected_without_reader", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			path   string
			query  url.Values
			header map[string]string
		}{
			{"missing_project", "/api/v1/observe/trains/main", nil, nil},
			{"invalid_project", "/api/v1/observe/trains/main", url.Values{"project": {"bad"}}, nil},
			{"unsupported_accept", "/api/v1/observe/trains/main", projectQuery, map[string]string{
				"Accept": observeAcceptMediaType + "; version=2",
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reader := &collectTestTrainReader{}
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				rec := observeHandlersTestDo(engine, tc.path, tc.query, tc.header)
				observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
				if len(reader.statusSnapshot()) != 0 || len(reader.configSnapshot()) != 0 {
					t.Errorf("rejected request called reader: status=%+v config=%+v",
						reader.statusSnapshot(), reader.configSnapshot())
				}
			})
		}
	})

	cases := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		forbidden  []string
	}{
		{
			name:       "apperr_not_found",
			err:        apperr.New(apperr.NotFound, "target main is not registered"),
			wantCode:   apperr.NotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_not_found",
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "target missing"},
			wantCode:   apperr.NotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "apperr_unknown_project",
			err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "apperr_external_unavailable",
			err:        apperr.New(apperr.ExternalUnavailable, "train dependency is unavailable"),
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "legacy_dependency_unavailable",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "train dependency down token=secret"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			forbidden:  []string{"token=secret", "dependency-unavailable", observeTestProblemPrefix},
		},
		{
			name:       "legacy_stopping",
			err:        collectTestLegacyProblem{status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "stopping", detail: "train is stopping"},
			wantCode:   apperr.Stopping,
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "deadline_exceeded",
			err:        context.DeadlineExceeded,
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "plain_error_is_internal",
			err:        errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
			wantCode:   apperr.Internal,
			wantStatus: http.StatusInternalServerError,
			forbidden:  []string{"secret-token", "127.0.0.1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := observeHandlersTestReaderWithErr(tc.err, false)
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main", projectQuery, nil)
			body := observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
			for _, forbidden := range tc.forbidden {
				if strings.Contains(rec.Body.String(), forbidden) {
					t.Errorf("problem body leaked %q: %s", forbidden, rec.Body.String())
				}
			}
			if tc.wantCode != apperr.Internal && body.Detail == "" {
				t.Error("detail is empty, want safe explanation")
			}
			calls := reader.statusSnapshot()
			if len(calls) != 1 || calls[0].project != "acme/app" || calls[0].target != "main" {
				t.Errorf("Status calls = %+v, want one acme/app main call", calls)
			}
		})
	}

	t.Run("read_failure_logged_redacted", func(t *testing.T) {
		reader := &collectTestTrainReader{
			statusFn: func(context.Context, string, string) (train.StatusResponse, error) {
				return train.StatusResponse{}, collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed",
				}
			},
		}
		var logBuf bytes.Buffer
		handlers := observeHandlersTestNewHandlers(reader, now)
		handlers.logger = slog.New(slog.NewJSONHandler(&logBuf, nil))
		engine := observeHandlersTestEngine(handlers)
		rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main", projectQuery, nil)
		observeHandlersTestAssertProblem(t, rec, apperr.ExternalUnavailable, http.StatusBadGateway)
		var found bool
		for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
			if line == "" {
				continue
			}
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("decode log line %q: %v", line, err)
			}
			if entry["msg"] != "observe.train_read_failed" {
				continue
			}
			found = true
			if entry["operation"] != "observe.train" || entry["project"] != "acme/app" || entry["target"] != "main" {
				t.Errorf("log entry = %+v, want observe.train/acme/app/main", entry)
			}
			cause, _ := entry["cause"].(string)
			if cause == "" || !strings.Contains(cause, "[redacted]") {
				t.Errorf("log cause = %q, want redacted cause", cause)
			}
			for _, secret := range []string{"alice", "secret@", "token=abc", "tok123"} {
				if strings.Contains(cause, secret) {
					t.Errorf("log cause leaked %q: %q", secret, cause)
				}
			}
		}
		if !found {
			t.Errorf("no observe.train_read_failed log found: %s", logBuf.String())
		}
	})
}

// TestObserveChangesMinimalContractAndParsing checks the minimal change page
// and cursor/wait validation without calling Events.
func TestObserveChangesMinimalContractAndParsing(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}

	newEngine := func() (*gin.Engine, *collectTestTrainReader) {
		reader := &collectTestTrainReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" || target != "main" {
					t.Errorf("Status(%q, %q), want (acme/app, main)", project, target)
				}
				return train.StatusResponse{Target: target, Cursor: 10}, nil
			},
		}
		return observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now)), reader
	}

	engine, reader := newEngine()
	recorder := observeHandlersTestDo(engine, "/api/v1/observe/trains/main/changes", projectQuery, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)
	if got := recorder.Header().Get(observeHeaderCursor); got != "10" {
		t.Errorf("%s = %q, want 10", observeHeaderCursor, got)
	}
	var page ChangePage
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode ChangePage: %v; body=%s", err, recorder.Body.String())
	}
	want := ChangePage{
		Schema:             observeChangesSchema,
		Cursor:             10,
		NextCursor:         10,
		HasMore:            false,
		EventSchema:        nil,
		SupportedSchema:    observeEventSchema,
		UnsupportedEventID: nil,
		Events:             []Change{},
	}
	if !reflect.DeepEqual(page, want) {
		t.Errorf("ChangePage = %+v, want %+v", page, want)
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw page: %v", err)
	}
	if events, ok := raw["events"].([]any); !ok || len(events) != 0 {
		t.Errorf("events = %#v, want empty array", raw["events"])
	}
	if raw["event_schema"] != nil || raw["unsupported_event_id"] != nil {
		t.Errorf("nullable fields = %v/%v, want null", raw["event_schema"], raw["unsupported_event_id"])
	}
	if raw["supported_schema"] != observeEventSchema {
		t.Errorf("supported_schema = %v, want %q", raw["supported_schema"], observeEventSchema)
	}
	if reader.eventsCallCount() != 0 {
		t.Errorf("Events calls = %d, want 0", reader.eventsCallCount())
	}

	valid := []struct {
		name       string
		cursor     string
		wait       string
		wantCursor Cursor
	}{
		{"cursor_4", "4", "", 4},
		{"cursor_0", "0", "", 0},
		{"cursor_latest", "10", "", 10},
		{"wait_0", "4", "0", 4},
		{"wait_30", "4", "30", 4},
		{"wait_1", "", "1", 10},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			engine, reader := newEngine()
			query := url.Values{"project": {"acme/app"}}
			if tc.cursor != "" {
				query.Set("cursor", tc.cursor)
			}
			if tc.wait != "" {
				query.Set("wait", tc.wait)
			}
			rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main/changes", query, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			var got ChangePage
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode ChangePage: %v", err)
			}
			if got.Cursor != tc.wantCursor || got.NextCursor != 10 {
				t.Errorf("cursor/next = %d/%d, want %d/10", got.Cursor, got.NextCursor, tc.wantCursor)
			}
			if gotEvents := reader.eventsCallCount(); gotEvents != 0 {
				t.Errorf("Events calls = %d, want 0", gotEvents)
			}
		})
	}

	invalid := []struct {
		name   string
		cursor string
		wait   string
	}{
		{"cursor_negative", "-1", ""},
		{"cursor_nonnumeric", "abc", ""},
		{"cursor_out_of_range", "11", ""},
		{"cursor_decimal", "1.5", ""},
		{"wait_negative", "", "-1"},
		{"wait_over_max", "", "31"},
		{"wait_nonnumeric", "", "abc"},
		{"wait_decimal", "", "1.5"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			engine, reader := newEngine()
			query := url.Values{"project": {"acme/app"}}
			if tc.cursor != "" {
				query.Set("cursor", tc.cursor)
			}
			if tc.wait != "" {
				query.Set("wait", tc.wait)
			}
			rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main/changes", query, nil)
			observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
			if gotEvents := reader.eventsCallCount(); gotEvents != 0 {
				t.Errorf("Events calls = %d, want 0", gotEvents)
			}
		})
	}

	t.Run("target_tilde_decoded", func(t *testing.T) {
		decodeReader := &collectTestTrainReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" || target != "feature/foo" {
					t.Errorf("Status(%q, %q), want (acme/app, feature/foo)", project, target)
				}
				return train.StatusResponse{Target: target, Cursor: 2}, nil
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(decodeReader, now))
		rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/feature~foo/changes", projectQuery, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(observeHeaderCursor); got != "2" {
			t.Errorf("%s = %q, want 2", observeHeaderCursor, got)
		}
	})
}

// TestObserveReportMinimalContractAndSinceValidation checks the minimal report
// shape, since window validation and target validation.
func TestObserveReportMinimalContractAndSinceValidation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	newReader := func(cfgResponse train.ConfigResponse, configErr error) *collectTestTrainReader {
		return &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return cfgResponse, configErr
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, errors.New("unexpected Report call")
			},
		}
	}

	reader := newReader(train.ConfigResponse{
		AllowedTargets: []string{"*"},
	}, nil)
	engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
	recorder := observeHandlersTestDo(engine, observeReportPath, url.Values{"project": {"acme/app"}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)
	var view ReportView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode ReportView: %v; body=%s", err, recorder.Body.String())
	}
	want := ReportView{
		Schema:  observeReportSchema,
		From:    now.Add(-defaultReportWindow),
		To:      now,
		Targets: []TargetReport{},
		Total:   ReportTotals{VoidedByReason: map[string]int{}},
		Errors:  []ReportError{},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("ReportView = %+v, want %+v", view, want)
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw report: %v", err)
	}
	total, ok := raw["total"].(map[string]any)
	if !ok {
		t.Fatalf("total = %T, want object", raw["total"])
	}
	if voided, ok := total["voided_by_reason"].(map[string]any); !ok || len(voided) != 0 {
		t.Errorf("voided_by_reason = %#v, want empty object", total["voided_by_reason"])
	}
	if _, ok := total["first_pass"]; ok {
		t.Error("total.first_pass present, want omitted")
	}
	if reports := reader.reportSnapshot(); len(reports) != 0 {
		t.Errorf("Report calls = %+v, want none", reports)
	}
	if events := reader.eventsCallCount(); events != 0 {
		t.Errorf("Events calls = %d, want 0", events)
	}
	if calls := reader.configSnapshot(); len(calls) != 1 || calls[0].project != "acme/app" {
		t.Errorf("Config calls = %+v, want one for acme/app", calls)
	}

	t.Run("explicit_since", func(t *testing.T) {
		since := now.Add(-2 * time.Hour)
		query := url.Values{"project": {"acme/app"}, "since": {since.Format(time.RFC3339Nano)}}
		rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var got ReportView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode ReportView: %v", err)
		}
		if !got.From.Equal(since) || !got.To.Equal(now) {
			t.Errorf("from/to = %v/%v, want %v/%v", got.From, got.To, since, now)
		}
	})

	t.Run("custom_report_window", func(t *testing.T) {
		windowReader := newReader(train.ConfigResponse{AllowedTargets: []string{"*"}}, nil)
		windowEngine := observeHandlersTestEngine(observeHandlersTestNewHandlers(windowReader, now, func(cfg *config) {
			cfg.ReportWindow = 48 * time.Hour
		}))
		rec := observeHandlersTestDo(windowEngine, observeReportPath, url.Values{"project": {"acme/app"}}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var got ReportView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode ReportView: %v", err)
		}
		if !got.From.Equal(now.Add(-48 * time.Hour)) {
			t.Errorf("from = %v, want %v", got.From, now.Add(-48*time.Hour))
		}
	})

	for _, tc := range []struct {
		name  string
		since string
	}{
		{"too_old", now.Add(-reportMaxSinceAge - time.Second).Format(time.RFC3339Nano)},
		{"future", now.Add(time.Second).Format(time.RFC3339Nano)},
		{"bad_format", "not-a-time"},
		{"date_only", "2026-12-20"},
	} {
		t.Run("invalid_since_"+tc.name, func(t *testing.T) {
			reader := newReader(train.ConfigResponse{AllowedTargets: []string{"*"}}, nil)
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			query := url.Values{"project": {"acme/app"}, "since": {tc.since}}
			rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
			observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
			if calls := reader.configSnapshot(); len(calls) != 0 {
				t.Errorf("invalid since called Config: %+v", calls)
			}
		})
	}

	targetCases := []struct {
		name       string
		cfg        train.ConfigResponse
		configErr  error
		target     string
		wantStatus int
		wantCode   apperr.Code
	}{
		{
			name:       "valid",
			cfg:        train.ConfigResponse{AllowedTargets: []string{"main"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:     "main",
			wantStatus: http.StatusOK,
		},
		{
			name:       "not_allowed",
			cfg:        train.ConfigResponse{AllowedTargets: []string{"main"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:     "side",
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "allowed_but_not_registered",
			cfg:        train.ConfigResponse{AllowedTargets: []string{"*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:     "side",
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.NotFound,
		},
		{
			name:       "pattern_allowed_but_not_registered",
			cfg:        train.ConfigResponse{AllowedTargets: []string{"integ/*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:     "integ/foo",
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.NotFound,
		},
		{
			name:       "tilde_not_decoded_in_query",
			cfg:        train.ConfigResponse{AllowedTargets: []string{"*"}, Targets: []train.TargetConfig{{Name: "feature/foo", Source: "configured"}}},
			target:     "feature~foo",
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.NotFound,
		},
		{
			name:       "unknown_project",
			configErr:  apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
			target:     "main",
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.UnknownProject,
		},
	}
	for _, tc := range targetCases {
		t.Run("target_"+tc.name, func(t *testing.T) {
			reader := &collectTestTrainReader{
				configFn: func(context.Context, string) (train.ConfigResponse, error) {
					return tc.cfg, tc.configErr
				},
				reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
					return train.ReportResponse{Target: in.Target, From: now.Add(-time.Hour), To: now}, nil
				},
			}
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			query := url.Values{"project": {"acme/app"}, "target": {tc.target}}
			rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
			wantCalls := 0
			if tc.wantStatus == http.StatusOK {
				wantCalls = 1
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
				}
			} else {
				observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
			}
			if calls := reader.reportSnapshot(); len(calls) != wantCalls {
				t.Errorf("Report calls = %+v, want %d", calls, wantCalls)
			}
		})
	}
}

// TestObserveRoutesAcceptNegotiationAndHeaders checks Accept version refusal,
// accepted media types, success headers and schema values for all JSON routes.
func TestObserveRoutesAcceptNegotiationAndHeaders(t *testing.T) {
	now := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	observedAt := now.Add(-time.Minute)
	newEngine := func(t *testing.T) (*gin.Engine, *collectTestTrainReader) {
		t.Helper()
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: "main", Source: "configured"}},
				}, nil
			},
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" {
					t.Errorf("Status project = %q, want acme/app", project)
				}
				return train.StatusResponse{
					Target:     target,
					Cursor:     5,
					ObservedAt: observedAt,
					TargetHead: "head",
					NextBase:   "base",
				}, nil
			},
		}
		return observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now)), reader
	}
	query := url.Values{"project": {"acme/app"}}
	routes := []struct {
		name       string
		path       string
		wantSchema string
	}{
		{"trains", observeTrainsPath, fleetViewSchema},
		{"train", "/api/v1/observe/trains/main", trainViewSchema},
		{"changes", "/api/v1/observe/trains/main/changes", observeChangesSchema},
		{"report", observeReportPath, observeReportSchema},
	}

	for _, route := range routes {
		t.Run(route.name+"/unsupported_version", func(t *testing.T) {
			engine, reader := newEngine(t)
			rec := observeHandlersTestDo(engine, route.path, query, map[string]string{
				"Accept": observeAcceptMediaType + "; version=2",
			})
			body := observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
			if !strings.Contains(body.Detail, "unsupported observe API version") {
				t.Errorf("detail = %q, want unsupported observe API version", body.Detail)
			}
			if rec.Code == http.StatusNotAcceptable || strings.Contains(rec.Body.String(), "supported_schemas") {
				t.Errorf("response kept legacy 406/extensions: code=%d body=%s", rec.Code, rec.Body.String())
			}
			if len(reader.configSnapshot()) != 0 || len(reader.statusSnapshot()) != 0 {
				t.Errorf("refused Accept called train")
			}
		})
		t.Run(route.name+"/accepted_and_headers", func(t *testing.T) {
			for _, accept := range []string{"", "application/json", "*/*", observeAcceptMediaType, observeAcceptMediaType + "; version=1"} {
				engine, _ := newEngine(t)
				rec := observeHandlersTestDo(engine, route.path, query, map[string]string{"Accept": accept})
				if rec.Code != http.StatusOK {
					t.Fatalf("Accept %q status = %d, want 200: %s", accept, rec.Code, rec.Body.String())
				}
				observeHandlersTestAssertSuccessHeaders(t, rec)
				var raw map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
					t.Fatalf("decode body: %v; body=%s", err, rec.Body.String())
				}
				if raw["schema"] != route.wantSchema {
					t.Errorf("Accept %q schema = %v, want %q", accept, raw["schema"], route.wantSchema)
				}
				if _, ok := raw["project"]; ok {
					t.Errorf("Accept %q body contains project", accept)
				}
			}
		})
	}

	t.Run("changes_supports_event_schema", func(t *testing.T) {
		engine, _ := newEngine(t)
		rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main/changes", query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if raw["supported_schema"] != observeEventSchema {
			t.Errorf("supported_schema = %v, want %q", raw["supported_schema"], observeEventSchema)
		}
	})
}

// TestObserveNoMCPToolsOrOperationsResources checks that observe declares no
// operations or spec resources and exports no MCP tools.
func TestObserveNoMCPToolsOrOperationsResources(t *testing.T) {
	desc := Module(Options{Enabled: true})
	if desc.Name != ModuleName {
		t.Fatalf("Name = %q, want %q", desc.Name, ModuleName)
	}
	if len(desc.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty", desc.Resources)
	}
	if len(desc.Provides) != 0 {
		t.Errorf("Provides = %#v, want empty", desc.Provides)
	}
	reg := core.New()
	reg.Register(desc)
	if found := core.Resources[speedhttp.Operations](reg); len(found) != 0 {
		t.Errorf("registered Operations resources = %d, want 0", len(found))
	}
	if found := core.Resources[speedhttp.Spec](reg); len(found) != 0 {
		t.Errorf("registered Spec resources = %d, want 0", len(found))
	}
	operations := []struct {
		name string
		desc speedhttp.OperationDescriptor
	}{
		{"observe.trains", trainsOperation.Descriptor()},
		{"observe.train", trainOperation.Descriptor()},
		{"observe.changes", changesOperation.Descriptor()},
		{"observe.report", reportOperation.Descriptor()},
		{"observe.metrics", metricsOperation.Descriptor()},
	}
	for _, op := range operations {
		if op.desc.ID != op.name {
			t.Errorf("operation ID = %q, want %q", op.desc.ID, op.name)
		}
		if op.desc.Tool != nil {
			t.Errorf("%s exports MCP tool %+v, want none", op.name, op.desc.Tool)
		}
	}
}

func observeHandlersTestReportFixtures(now time.Time) (train.ReportResponse, train.ReportResponse) {
	closedA := now.Add(-90 * time.Minute)
	closedB := now.Add(-20 * time.Minute)
	mainReport := train.ReportResponse{
		Target: "main",
		From:   now.Add(-20 * time.Hour),
		To:     now.Add(-time.Hour),
		Landed: []train.ReportLanded{{
			SegmentID:       1,
			Tag:             "tag-landed",
			Base:            "base-1",
			Head:            "head-1",
			LandedAt:        now.Add(-3 * time.Hour),
			DurationSeconds: 10,
		}},
		Voided: []train.ReportVoided{{
			SegmentID:    2,
			Tag:          "tag-voided",
			Reason:       "cancelled",
			ReasonDetail: "cancelled by caller",
			VoidedAt:     now.Add(-4 * time.Hour),
		}},
		Checks: train.ReportChecks{Runs: 2, Passed: 1, Failed: 1, MedianRunSeconds: 5},
		Rates: train.ReportRates{
			FirstPass:               reportFloatPtr(0.5),
			FirstPassNumerator:      1,
			FirstPassDenominator:    2,
			MedianTimeToLandSeconds: 10,
		},
		Breakages: []train.ReportBreakage{
			{
				Since:    now.Add(-2 * time.Hour),
				Failing:  []train.FailureCheck{{Check: "ci"}},
				ClosedAt: &closedA,
			},
			{
				Since:   now.Add(-time.Hour),
				Failing: []train.FailureCheck{},
			},
		},
		Retries:       1,
		UrgentInserts: 2,
		Performance: train.ReportPerformance{
			Histograms: []train.ReportHistogram{{
				Name:       "devflow_check_run_duration_seconds",
				Labels:     map[string]string{"result": "passed"},
				Bounds:     []float64{1, 5},
				Counts:     []uint64{1, 2, 2},
				SumSeconds: 1.5,
				Count:      2,
				P50Seconds: 1,
				P90Seconds: 5,
				P99Seconds: 5,
			}},
			Jobs: []train.ReportJob{{
				Name:          "ci",
				Runs:          2,
				Passed:        1,
				Failed:        1,
				MedianSeconds: 5,
				P90Seconds:    6,
			}},
		},
		HasMore: train.ReportHasMore{Landed: true},
	}
	sideReport := train.ReportResponse{
		Target: "side",
		From:   now.Add(-22 * time.Hour),
		To:     now.Add(-30 * time.Minute),
		Landed: []train.ReportLanded{
			{SegmentID: 3, LandedAt: now.Add(-5 * time.Hour), DurationSeconds: 40},
			{SegmentID: 4, LandedAt: now.Add(-4 * time.Hour), DurationSeconds: 20},
		},
		Voided: []train.ReportVoided{{
			SegmentID: 5,
			Reason:    "superseded",
			VoidedAt:  now.Add(-3 * time.Hour),
		}},
		Checks: train.ReportChecks{Runs: 3, Passed: 3, MedianRunSeconds: 15},
		Rates: train.ReportRates{
			FirstPass:               reportFloatPtr(1),
			FirstPassNumerator:      3,
			FirstPassDenominator:    3,
			MedianTimeToLandSeconds: 30,
		},
		Breakages: []train.ReportBreakage{{
			Since:    now.Add(-time.Hour),
			Failing:  []train.FailureCheck{},
			ClosedAt: &closedB,
		}},
		Retries:     2,
		Performance: train.ReportPerformance{Histograms: []train.ReportHistogram{}, Jobs: []train.ReportJob{}},
		HasMore:     train.ReportHasMore{},
	}
	return mainReport, sideReport
}

func observeHandlersTestExpectedMainTarget(now time.Time) TargetReport {
	closedA := now.Add(-90 * time.Minute)
	failing, err := json.Marshal([]train.FailureCheck{{Check: "ci"}})
	if err != nil {
		panic(err)
	}
	performance, err := json.Marshal(train.ReportPerformance{
		Histograms: []train.ReportHistogram{{
			Name:       "devflow_check_run_duration_seconds",
			Labels:     map[string]string{"result": "passed"},
			Bounds:     []float64{1, 5},
			Counts:     []uint64{1, 2, 2},
			SumSeconds: 1.5,
			Count:      2,
			P50Seconds: 1,
			P90Seconds: 5,
			P99Seconds: 5,
		}},
		Jobs: []train.ReportJob{{
			Name:          "ci",
			Runs:          2,
			Passed:        1,
			Failed:        1,
			MedianSeconds: 5,
			P90Seconds:    6,
		}},
	})
	if err != nil {
		panic(err)
	}
	hasMore, err := json.Marshal(train.ReportHasMore{Landed: true})
	if err != nil {
		panic(err)
	}
	return TargetReport{
		Target: "main",
		Landed: []reportLanded{{
			SegmentID:       1,
			Tag:             "tag-landed",
			Base:            "base-1",
			Head:            "head-1",
			LandedAt:        now.Add(-3 * time.Hour),
			DurationSeconds: 10,
		}},
		Voided: []reportVoided{{
			SegmentID:    2,
			Tag:          "tag-voided",
			Reason:       "cancelled",
			ReasonDetail: "cancelled by caller",
			VoidedAt:     now.Add(-4 * time.Hour),
		}},
		Checks: reportChecks{Runs: 2, Passed: 1, Failed: 1, MedianRunSeconds: 5},
		Rates: reportRates{
			FirstPass:               reportFloatPtr(0.5),
			FirstPassNumerator:      1,
			FirstPassDenominator:    2,
			MedianTimeToLandSeconds: 10,
		},
		Breakages: []reportBreakage{
			{Since: now.Add(-2 * time.Hour), Failing: failing, ClosedAt: &closedA},
			{Since: now.Add(-time.Hour), Failing: json.RawMessage(`[]`)},
		},
		Retries:       1,
		UrgentInserts: 2,
		Performance:   performance,
		HasMore:       hasMore,
	}
}

func observeHandlersTestExpectedSideTarget(now time.Time) TargetReport {
	closedB := now.Add(-20 * time.Minute)
	performance, err := json.Marshal(train.ReportPerformance{
		Histograms: []train.ReportHistogram{},
		Jobs:       []train.ReportJob{},
	})
	if err != nil {
		panic(err)
	}
	hasMore, err := json.Marshal(train.ReportHasMore{})
	if err != nil {
		panic(err)
	}
	return TargetReport{
		Target: "side",
		Landed: []reportLanded{
			{SegmentID: 3, LandedAt: now.Add(-5 * time.Hour), DurationSeconds: 40},
			{SegmentID: 4, LandedAt: now.Add(-4 * time.Hour), DurationSeconds: 20},
		},
		Voided: []reportVoided{{
			SegmentID: 5,
			Reason:    "superseded",
			VoidedAt:  now.Add(-3 * time.Hour),
		}},
		Checks: reportChecks{Runs: 3, Passed: 3, Failed: 0, MedianRunSeconds: 15},
		Rates: reportRates{
			FirstPass:               reportFloatPtr(1),
			FirstPassNumerator:      3,
			FirstPassDenominator:    3,
			MedianTimeToLandSeconds: 30,
		},
		Breakages: []reportBreakage{{
			Since:    now.Add(-time.Hour),
			Failing:  json.RawMessage(`[]`),
			ClosedAt: &closedB,
		}},
		Retries:     2,
		Performance: performance,
		HasMore:     hasMore,
	}
}

func observeHandlersTestExpectedMainTotals() ReportTotals {
	return ReportTotals{
		Landed:                  1,
		VoidedByReason:          map[string]int{"cancelled": 1},
		CheckRuns:               2,
		CheckPassed:             1,
		CheckFailed:             1,
		FirstPass:               reportFloatPtr(0.5),
		FirstPassNumerator:      1,
		FirstPassDenominator:    2,
		MedianTimeToLandSeconds: 10,
		OpenBreakages:           1,
		BreakageSeconds:         1800,
		Retries:                 1,
		UrgentInserts:           2,
	}
}

func observeHandlersTestExpectedCombinedTotals() ReportTotals {
	return ReportTotals{
		Landed:                  3,
		VoidedByReason:          map[string]int{"cancelled": 1, "superseded": 1},
		CheckRuns:               5,
		CheckPassed:             4,
		CheckFailed:             1,
		FirstPass:               reportFloatPtr(0.8),
		FirstPassNumerator:      4,
		FirstPassDenominator:    5,
		MedianTimeToLandSeconds: 20,
		OpenBreakages:           1,
		BreakageSeconds:         4200,
		Retries:                 3,
		UrgentInserts:           2,
	}
}

// TestObserveReportFullViewSingleAndCrossTarget checks complete single-target
// and cross-target report views, bound aggregation, empty targets and project
// isolation.
func TestObserveReportFullViewSingleAndCrossTarget(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	defaultSince := now.Add(-defaultReportWindow)
	mainReport, sideReport := observeHandlersTestReportFixtures(now)
	reports := map[string]train.ReportResponse{"main": mainReport, "side": sideReport}
	newReader := func() *collectTestTrainReader {
		return &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				if project != "acme/app" {
					t.Errorf("Config project = %q, want acme/app", project)
				}
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets: []train.TargetConfig{
						{Name: "side", Source: "implicit"},
						{Name: "main", Source: "configured"},
					},
				}, nil
			},
			reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
				if project != "acme/app" {
					t.Errorf("Report project = %q, want acme/app", project)
				}
				if in.Project != "" {
					t.Errorf("Report request project = %q, want empty", in.Project)
				}
				report, ok := reports[in.Target]
				if !ok {
					t.Errorf("unexpected Report target %q", in.Target)
					return train.ReportResponse{}, errors.New("unexpected target")
				}
				return report, nil
			},
		}
	}
	projectQuery := url.Values{"project": {"acme/app"}}

	t.Run("single_target_full_projection", func(t *testing.T) {
		reader := newReader()
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		query := url.Values{"project": {"acme/app"}, "target": {"main"}}
		recorder := observeHandlersTestDo(engine, observeReportPath, query, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, recorder)
		var view ReportView
		if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode ReportView: %v; body=%s", err, recorder.Body.String())
		}
		want := ReportView{
			Schema: observeReportSchema,
			From:   mainReport.From,
			To:     mainReport.To,
			Targets: []TargetReport{
				observeHandlersTestExpectedMainTarget(now),
			},
			Total:  observeHandlersTestExpectedMainTotals(),
			Errors: []ReportError{},
		}
		if !reflect.DeepEqual(view, want) {
			t.Errorf("ReportView = %+v, want %+v", view, want)
		}
		if view.Targets[0].Rates.FirstPass == nil || *view.Targets[0].Rates.FirstPass != 0.5 {
			t.Errorf("single target first_pass = %v, want 0.5", view.Targets[0].Rates.FirstPass)
		}
		var raw map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw body: %v", err)
		}
		if _, ok := raw["project"]; ok {
			t.Error("ReportView body contains project")
		}
		if raw["schema"] != observeReportSchema {
			t.Errorf("schema = %v, want %q", raw["schema"], observeReportSchema)
		}
		if reportErrors, ok := raw["errors"].([]any); !ok || len(reportErrors) != 0 {
			t.Errorf("errors = %#v, want empty array", raw["errors"])
		}
		targets, ok := raw["targets"].([]any)
		if !ok || len(targets) != 1 {
			t.Fatalf("targets = %#v, want one target", raw["targets"])
		}
		first, ok := targets[0].(map[string]any)
		if !ok {
			t.Fatalf("targets[0] = %#v, want object", targets[0])
		}
		for _, key := range []string{"landed", "voided", "checks", "rates", "breakages", "retries", "urgent_inserts", "performance", "has_more"} {
			if _, present := first[key]; !present {
				t.Errorf("target report lacks %q: %#v", key, first)
			}
		}
		total, ok := raw["total"].(map[string]any)
		if !ok {
			t.Fatalf("total = %#v, want object", raw["total"])
		}
		if _, present := total["voided_by_reason"]; !present {
			t.Errorf("total lacks voided_by_reason: %#v", total)
		}
		if _, present := total["first_pass"]; !present {
			t.Errorf("total lacks first_pass: %#v", total)
		}
		calls := reader.reportSnapshot()
		if len(calls) != 1 || calls[0].project != "acme/app" || calls[0].request.Target != "main" ||
			calls[0].request.Since != defaultSince.Format(time.RFC3339Nano) || calls[0].request.Limit != "" {
			t.Errorf("Report calls = %+v, want one main default-window call", calls)
		}
		if calls := reader.eventsCallCount(); calls != 0 {
			t.Errorf("events calls = %d, want 0", calls)
		}
	})

	t.Run("cross_target_projection_and_bounds", func(t *testing.T) {
		reader := newReader()
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, recorder)
		var view ReportView
		if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode ReportView: %v; body=%s", err, recorder.Body.String())
		}
		want := ReportView{
			Schema: observeReportSchema,
			From:   sideReport.From,
			To:     sideReport.To,
			Targets: []TargetReport{
				observeHandlersTestExpectedMainTarget(now),
				observeHandlersTestExpectedSideTarget(now),
			},
			Total:  observeHandlersTestExpectedCombinedTotals(),
			Errors: []ReportError{},
		}
		if !reflect.DeepEqual(view, want) {
			t.Errorf("ReportView = %+v, want %+v", view, want)
		}
		if view.Total.Landed != 3 || view.Total.Retries != 3 || view.Total.UrgentInserts != 2 {
			t.Errorf("totals = %+v, want landed 3 retries 3 urgent 2", view.Total)
		}
		if view.Total.MedianTimeToLandSeconds != 20 {
			t.Errorf("median_time_to_land_seconds = %d, want 20", view.Total.MedianTimeToLandSeconds)
		}
		calls := reader.reportSnapshot()
		if len(calls) != 2 {
			t.Fatalf("Report calls = %+v, want 2", calls)
		}
		for index, target := range []string{"main", "side"} {
			if calls[index].project != "acme/app" || calls[index].request.Target != target ||
				calls[index].request.Since != defaultSince.Format(time.RFC3339Nano) ||
				calls[index].request.Project != "" {
				t.Errorf("Report call %d = %+v, want acme/app %s default since", index, calls[index], target)
			}
		}
	})

	t.Run("empty_targets_yield_empty_view", func(t *testing.T) {
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{AllowedTargets: []string{"*"}}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, errors.New("unexpected Report call")
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		observeHandlersTestAssertSuccessHeaders(t, recorder)
		var view ReportView
		if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode ReportView: %v; body=%s", err, recorder.Body.String())
		}
		want := ReportView{
			Schema:  observeReportSchema,
			From:    defaultSince,
			To:      now,
			Targets: []TargetReport{},
			Total:   ReportTotals{VoidedByReason: map[string]int{}},
			Errors:  []ReportError{},
		}
		if !reflect.DeepEqual(view, want) {
			t.Errorf("ReportView = %+v, want %+v", view, want)
		}
		var raw map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw body: %v", err)
		}
		if targets, ok := raw["targets"].([]any); !ok || len(targets) != 0 {
			t.Errorf("targets = %#v, want empty array", raw["targets"])
		}
		if reportErrors, ok := raw["errors"].([]any); !ok || len(reportErrors) != 0 {
			t.Errorf("errors = %#v, want empty array", raw["errors"])
		}
		if len(reader.reportSnapshot()) != 0 {
			t.Errorf("Report calls = %+v, want none", reader.reportSnapshot())
		}
	})

	t.Run("same_target_isolated_by_project", func(t *testing.T) {
		reader := &collectTestTrainReader{
			configFn: func(_ context.Context, project string) (train.ConfigResponse, error) {
				if project != "acme/one" && project != "acme/two" {
					t.Errorf("Config project = %q, want acme/one or acme/two", project)
				}
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: "main", Source: "configured"}},
				}, nil
			},
			reportFn: func(_ context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
				if in.Target != "main" || in.Project != "" {
					t.Errorf("Report request = %+v, want main with empty project", in)
				}
				segmentID := int64(11)
				if project == "acme/two" {
					segmentID = 22
				} else if project != "acme/one" {
					t.Errorf("Report project = %q, want acme/one or acme/two", project)
				}
				return train.ReportResponse{
					Target: "main",
					From:   now.Add(-time.Hour),
					To:     now,
					Landed: []train.ReportLanded{{SegmentID: segmentID, LandedAt: now.Add(-time.Minute), DurationSeconds: 5}},
				}, nil
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		for project, wantSegment := range map[string]int64{"acme/one": 11, "acme/two": 22} {
			rec := observeHandlersTestDo(engine, observeReportPath, url.Values{"project": {project}}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("project %s status = %d, want 200: %s", project, rec.Code, rec.Body.String())
			}
			var view ReportView
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatalf("decode ReportView: %v", err)
			}
			if len(view.Targets) != 1 || len(view.Targets[0].Landed) != 1 ||
				view.Targets[0].Landed[0].SegmentID != wantSegment {
				t.Errorf("project %s view = %+v, want landed segment %d", project, view.Targets, wantSegment)
			}
		}
		for _, call := range reader.reportSnapshot() {
			if call.project != "acme/one" && call.project != "acme/two" {
				t.Errorf("Report call project = %q, want explicit project", call.project)
			}
			if call.request.Project != "" {
				t.Errorf("Report call request project = %q, want empty", call.request.Project)
			}
		}
	})
}

// TestObserveReportPartialFailureErrors checks that one failing target in a
// cross-target report yields a sanitized errors entry while other targets
// still succeed and aggregate.
func TestObserveReportPartialFailureErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	mainReport, sideReport := observeHandlersTestReportFixtures(now)
	secretDetail := "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed"
	reader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return train.ConfigResponse{
				AllowedTargets: []string{"*"},
				Targets: []train.TargetConfig{
					{Name: "side", Source: "implicit"},
					{Name: "alpha", Source: "implicit"},
					{Name: "main", Source: "configured"},
				},
			}, nil
		},
		reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
			switch in.Target {
			case "alpha":
				return train.ReportResponse{}, collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      secretDetail,
				}
			case "main":
				return mainReport, nil
			case "side":
				return sideReport, nil
			default:
				t.Errorf("unexpected Report target %q", in.Target)
				return train.ReportResponse{}, errors.New("unexpected target")
			}
		},
	}
	logger, logBuf := collectTestNewLogCapture()
	handlers := observeHandlersTestNewHandlers(reader, now)
	handlers.logger = logger
	engine := observeHandlersTestEngine(handlers)
	recorder := observeHandlersTestDo(engine, observeReportPath, url.Values{"project": {"acme/app"}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	observeHandlersTestAssertSuccessHeaders(t, recorder)
	var view ReportView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode ReportView: %v; body=%s", err, recorder.Body.String())
	}
	if len(view.Errors) != 1 || view.Errors[0].Target != "alpha" {
		t.Fatalf("errors = %+v, want one alpha failure", view.Errors)
	}
	errorCause := view.Errors[0].Cause
	view.Errors = []ReportError{}
	want := ReportView{
		Schema: observeReportSchema,
		From:   sideReport.From,
		To:     sideReport.To,
		Targets: []TargetReport{
			observeHandlersTestExpectedMainTarget(now),
			observeHandlersTestExpectedSideTarget(now),
		},
		Total:  observeHandlersTestExpectedCombinedTotals(),
		Errors: []ReportError{},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("ReportView = %+v, want %+v", view, want)
	}
	if errorCause == "" || strings.Contains(errorCause, "alice") {
		t.Errorf("error cause = %q, want sanitized cause", errorCause)
	}
	collectTestRequireNoSecrets(t, recorder.Body.String(), "alice", "secret@", "token=abc", "tok123", observeTestProblemPrefix, "dependency-unavailable")
	calls := reader.reportSnapshot()
	if len(calls) != 3 {
		t.Fatalf("Report calls = %+v, want 3", calls)
	}
	for index, target := range []string{"alpha", "main", "side"} {
		if calls[index].project != "acme/app" || calls[index].request.Target != target {
			t.Errorf("Report call %d = %+v, want acme/app %s", index, calls[index], target)
		}
	}
	records := collectTestLogRecords(t, logBuf)
	var failedRecords int
	for _, record := range records {
		if record["msg"] != "observe.report_target_failed" {
			continue
		}
		failedRecords++
		if record["target"] != "alpha" {
			t.Errorf("log target = %v, want alpha", record["target"])
		}
		cause, _ := record["cause"].(string)
		if !strings.Contains(cause, "example.test") || !strings.Contains(cause, "[redacted]") {
			t.Errorf("log cause = %q, want sanitized cause", cause)
		}
	}
	if failedRecords != 1 {
		t.Errorf("observe.report_target_failed records = %d, want 1: %s", failedRecords, logBuf.String())
	}
	collectTestRequireNoSecrets(t, logBuf.String(), "alice", "secret@", "token=abc", "tok123")
}

// TestObserveReportAllFailedAndConfigErrors checks all-target failures,
// single-target error mapping, Config failures and cancellation.
func TestObserveReportAllFailedAndConfigErrors(t *testing.T) {
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	projectQuery := url.Values{"project": {"acme/app"}}

	t.Run("all_targets_fail", func(t *testing.T) {
		secretDetail := "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed"
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets: []train.TargetConfig{
						{Name: "side", Source: "implicit"},
						{Name: "main", Source: "configured"},
					},
				}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, collectTestLegacyProblem{
					status:      http.StatusBadGateway,
					problemType: observeTestProblemPrefix + "dependency-unavailable",
					detail:      secretDetail,
				}
			},
		}
		logger, logBuf := collectTestNewLogCapture()
		handlers := observeHandlersTestNewHandlers(reader, now)
		handlers.logger = logger
		engine := observeHandlersTestEngine(handlers)
		recorder := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
		body := observeHandlersTestAssertProblem(t, recorder, apperr.ExternalUnavailable, http.StatusBadGateway)
		if body.Detail == "" {
			t.Error("detail is empty, want safe text")
		}
		collectTestRequireNoSecrets(t, recorder.Body.String(), "alice", "secret@", "token=abc", "tok123", "example.test")
		var raw map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode problem body: %v", err)
		}
		if _, present := raw["errors"]; present {
			t.Errorf("problem body contains errors extension: %v", raw)
		}
		if len(reader.reportSnapshot()) != 2 {
			t.Errorf("Report calls = %+v, want 2", reader.reportSnapshot())
		}
		records := collectTestLogRecords(t, logBuf)
		var warnCount int
		for _, record := range records {
			if record["msg"] == "observe.report_target_failed" {
				warnCount++
			}
		}
		if warnCount != 2 {
			t.Errorf("observe.report_target_failed records = %d, want 2: %s", warnCount, logBuf.String())
		}
		collectTestRequireNoSecrets(t, logBuf.String(), "alice", "secret@", "token=abc", "tok123")
	})

	t.Run("all_targets_stopping_maps_external_unavailable", func(t *testing.T) {
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: "main"}, {Name: "side"}},
				}, nil
			},
			reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{}, apperr.New(apperr.Stopping, "train is stopping")
			},
		}
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
		recorder := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
		observeHandlersTestAssertProblem(t, recorder, apperr.ExternalUnavailable, http.StatusBadGateway)
		if len(reader.reportSnapshot()) != 2 {
			t.Errorf("Report calls = %+v, want 2", reader.reportSnapshot())
		}
	})

	t.Run("single_target_direct_error_mapping", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantCode   apperr.Code
			wantStatus int
			wantDetail string
			forbidden  []string
		}{
			{
				name:       "apperr_not_found",
				err:        apperr.New(apperr.NotFound, "target main is not registered"),
				wantCode:   apperr.NotFound,
				wantStatus: http.StatusNotFound,
				wantDetail: "not registered",
			},
			{
				name:       "legacy_not_found",
				err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "target missing"},
				wantCode:   apperr.NotFound,
				wantStatus: http.StatusNotFound,
				wantDetail: "target missing",
			},
			{
				name:       "apperr_unknown_project",
				err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "apperr_external_unavailable",
				err:        apperr.New(apperr.ExternalUnavailable, "train dependency is unavailable"),
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				wantDetail: "unavailable",
			},
			{
				name:       "legacy_dependency_unavailable",
				err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "train dependency down token=secret"},
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				wantDetail: "train dependency down",
				forbidden:  []string{"token=secret", "dependency-unavailable", observeTestProblemPrefix},
			},
			{
				name:       "apperr_stopping",
				err:        apperr.New(apperr.Stopping, "train is stopping"),
				wantCode:   apperr.Stopping,
				wantStatus: http.StatusServiceUnavailable,
				wantDetail: "train is stopping",
			},
			{
				name:       "legacy_stopping",
				err:        collectTestLegacyProblem{status: http.StatusServiceUnavailable, problemType: observeTestProblemPrefix + "stopping", detail: "service is stopping"},
				wantCode:   apperr.Stopping,
				wantStatus: http.StatusServiceUnavailable,
			},
			{
				name:       "apperr_invalid_argument",
				err:        apperr.New(apperr.InvalidArgument, "target is invalid"),
				wantCode:   apperr.InvalidArgument,
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "deadline_exceeded",
				err:        context.DeadlineExceeded,
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
			},
			{
				name:       "plain_error_is_internal",
				err:        errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
				wantCode:   apperr.Internal,
				wantStatus: http.StatusInternalServerError,
				forbidden:  []string{"secret-token", "127.0.0.1"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := &collectTestTrainReader{
					configFn: func(context.Context, string) (train.ConfigResponse, error) {
						return train.ConfigResponse{
							AllowedTargets: []string{"*"},
							Targets:        []train.TargetConfig{{Name: "main", Source: "configured"}},
						}, nil
					},
					reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
						return train.ReportResponse{}, tc.err
					},
				}
				logger, logBuf := collectTestNewLogCapture()
				handlers := observeHandlersTestNewHandlers(reader, now)
				handlers.logger = logger
				engine := observeHandlersTestEngine(handlers)
				query := url.Values{"project": {"acme/app"}, "target": {"main"}}
				recorder := observeHandlersTestDo(engine, observeReportPath, query, nil)
				body := observeHandlersTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
				if tc.wantDetail != "" && !strings.Contains(body.Detail, tc.wantDetail) {
					t.Errorf("detail = %q, want substring %q", body.Detail, tc.wantDetail)
				}
				for _, forbidden := range tc.forbidden {
					if strings.Contains(recorder.Body.String(), forbidden) {
						t.Errorf("problem body leaked %q: %s", forbidden, recorder.Body.String())
					}
				}
				var raw map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
					t.Fatalf("decode problem body: %v", err)
				}
				if _, present := raw["errors"]; present {
					t.Errorf("problem body contains errors extension: %v", raw)
				}
				calls := reader.reportSnapshot()
				if len(calls) != 1 || calls[0].project != "acme/app" || calls[0].request.Target != "main" {
					t.Errorf("Report calls = %+v, want one acme/app main call", calls)
				}
				records := collectTestLogRecords(t, logBuf)
				var readFailed bool
				for _, record := range records {
					if record["msg"] != "observe.train_read_failed" {
						continue
					}
					readFailed = true
					if record["operation"] != "observe.report" || record["project"] != "acme/app" || record["target"] != "main" {
						t.Errorf("log = %+v, want observe.report/acme/app/main", record)
					}
				}
				if !readFailed {
					t.Errorf("no observe.train_read_failed log: %s", logBuf.String())
				}
				collectTestRequireNoSecrets(t, logBuf.String(), "secret-token", "token=secret")
			})
		}
	})

	t.Run("config_errors", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantCode   apperr.Code
			wantStatus int
			forbidden  []string
		}{
			{
				name:       "apperr_unknown_project",
				err:        apperr.New(apperr.UnknownProject, "project acme/app is not registered"),
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "legacy_not_found_becomes_unknown_project",
				err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: observeTestProblemPrefix + "not-found", detail: "project missing"},
				wantCode:   apperr.UnknownProject,
				wantStatus: http.StatusNotFound,
			},
			{
				name:       "legacy_dependency_unavailable",
				err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: observeTestProblemPrefix + "dependency-unavailable", detail: "fetch https://alice:secret@example.test/api?token=abc failed"},
				wantCode:   apperr.ExternalUnavailable,
				wantStatus: http.StatusBadGateway,
				forbidden:  []string{"alice", "secret@", "token=abc"},
			},
			{
				name:       "apperr_stopping",
				err:        apperr.New(apperr.Stopping, "train is stopping"),
				wantCode:   apperr.Stopping,
				wantStatus: http.StatusServiceUnavailable,
			},
			{
				name:       "plain_error_is_internal",
				err:        errors.New("dial tcp 127.0.0.1:1 with password=secret-token"),
				wantCode:   apperr.Internal,
				wantStatus: http.StatusInternalServerError,
				forbidden:  []string{"secret-token", "127.0.0.1"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := &collectTestTrainReader{
					configFn: func(context.Context, string) (train.ConfigResponse, error) {
						return train.ConfigResponse{}, tc.err
					},
					reportFn: func(context.Context, string, train.ReportRequest) (train.ReportResponse, error) {
						return train.ReportResponse{}, errors.New("unexpected Report call")
					},
				}
				logger, logBuf := collectTestNewLogCapture()
				handlers := observeHandlersTestNewHandlers(reader, now)
				handlers.logger = logger
				engine := observeHandlersTestEngine(handlers)
				recorder := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
				observeHandlersTestAssertProblem(t, recorder, tc.wantCode, tc.wantStatus)
				for _, forbidden := range tc.forbidden {
					if strings.Contains(recorder.Body.String(), forbidden) {
						t.Errorf("problem body leaked %q: %s", forbidden, recorder.Body.String())
					}
				}
				if len(reader.reportSnapshot()) != 0 {
					t.Errorf("Report calls = %+v, want none", reader.reportSnapshot())
				}
				records := collectTestLogRecords(t, logBuf)
				var logged bool
				for _, record := range records {
					if record["msg"] != "observe.train_read_failed" {
						continue
					}
					logged = true
					if record["operation"] != "observe.report" {
						t.Errorf("log operation = %v, want observe.report", record["operation"])
					}
				}
				if !logged {
					t.Errorf("no observe.train_read_failed log: %s", logBuf.String())
				}
				collectTestRequireNoSecrets(t, logBuf.String(), "alice", "secret@", "token=abc", "secret-token")
			})
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		reader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{
					AllowedTargets: []string{"*"},
					Targets:        []train.TargetConfig{{Name: "main", Source: "configured"}},
				}, nil
			},
		}
		handlers := observeHandlersTestNewHandlers(reader, now)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := handlers.handleReport(ctx, ReportRequest{Project: "acme/app"}, nil)
		mapped := requireObserveAppErr(t, err, apperr.ExternalUnavailable)
		if mapped.Detail == "" {
			t.Error("mapped detail is empty, want cancellation explanation")
		}
		if len(reader.reportSnapshot()) != 0 {
			t.Errorf("Report calls = %+v, want none", reader.reportSnapshot())
		}
	})
}

// TestObserveReportSinceTargetAndProjectValidation checks request validation,
// since resolution, report windows, target selection and no-reader rejects.
func TestObserveReportSinceTargetAndProjectValidation(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	defaultSince := now.Add(-defaultReportWindow)
	projectQuery := url.Values{"project": {"acme/app"}}
	newReader := func(cfg train.ConfigResponse) *collectTestTrainReader {
		return &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return cfg, nil
			},
			reportFn: func(_ context.Context, _ string, in train.ReportRequest) (train.ReportResponse, error) {
				return train.ReportResponse{
					Target: in.Target,
					From:   now.Add(-time.Hour),
					To:     now,
				}, nil
			},
		}
	}
	singleTargetConfig := train.ConfigResponse{
		AllowedTargets: []string{"*"},
		Targets:        []train.TargetConfig{{Name: "main", Source: "configured"}},
	}

	t.Run("request_rejections_without_reader", func(t *testing.T) {
		cases := []struct {
			name   string
			query  url.Values
			header map[string]string
			detail string
		}{
			{"missing_project", nil, nil, "project"},
			{"empty_project", url.Values{"project": {""}}, nil, "project"},
			{"invalid_project", url.Values{"project": {"bad"}}, nil, "owner/repo"},
			{"unsupported_accept", projectQuery, map[string]string{
				"Accept": observeAcceptMediaType + "; version=2",
			}, "unsupported observe API version"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := newReader(singleTargetConfig)
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				rec := observeHandlersTestDo(engine, observeReportPath, tc.query, tc.header)
				body := observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
				if !strings.Contains(body.Detail, tc.detail) {
					t.Errorf("detail = %q, want substring %q", body.Detail, tc.detail)
				}
				if len(reader.configSnapshot()) != 0 || len(reader.reportSnapshot()) != 0 {
					t.Errorf("rejected request called reader: config=%+v report=%+v",
						reader.configSnapshot(), reader.reportSnapshot())
				}
			})
		}
	})

	t.Run("since_default_explicit_and_boundaries", func(t *testing.T) {
		cases := []struct {
			name     string
			raw      string
			want     string
			wantFrom time.Time
		}{
			{"default", "", defaultSince.Format(time.RFC3339Nano), now.Add(-time.Hour)},
			{"explicit_utc", now.Add(-2 * time.Hour).Format(time.RFC3339Nano), now.Add(-2 * time.Hour).Format(time.RFC3339Nano), now.Add(-time.Hour)},
			{"explicit_offset", "2026-12-20T14:00:00+01:00", "2026-12-20T14:00:00+01:00", now.Add(-time.Hour)},
			{"exact_30_days", now.Add(-reportMaxSinceAge).Format(time.RFC3339Nano), now.Add(-reportMaxSinceAge).Format(time.RFC3339Nano), now.Add(-time.Hour)},
			{"exact_now", now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), now.Add(-time.Hour)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := newReader(singleTargetConfig)
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				query := url.Values{"project": {"acme/app"}}
				if tc.raw != "" {
					query.Set("since", tc.raw)
				}
				rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
				}
				observeHandlersTestAssertSuccessHeaders(t, rec)
				var view ReportView
				if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
					t.Fatalf("decode ReportView: %v; body=%s", err, rec.Body.String())
				}
				if !view.From.Equal(tc.wantFrom) || !view.To.Equal(now) {
					t.Errorf("from/to = %v/%v, want %v/%v", view.From, view.To, tc.wantFrom, now)
				}
				calls := reader.reportSnapshot()
				if len(calls) != 1 || calls[0].project != "acme/app" ||
					calls[0].request.Target != "main" || calls[0].request.Since != tc.want ||
					calls[0].request.Project != "" {
					t.Errorf("Report calls = %+v, want since %q", calls, tc.want)
				}
			})
		}
	})

	t.Run("custom_report_window", func(t *testing.T) {
		reader := newReader(singleTargetConfig)
		engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now, func(cfg *config) {
			cfg.ReportWindow = 48 * time.Hour
		}))
		rec := observeHandlersTestDo(engine, observeReportPath, projectQuery, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		calls := reader.reportSnapshot()
		want := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
		if len(calls) != 1 || calls[0].request.Since != want {
			t.Errorf("Report calls = %+v, want since %q", calls, want)
		}
	})

	t.Run("invalid_since_rejected_before_reader", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{"one_nanosecond_too_old", now.Add(-reportMaxSinceAge - time.Nanosecond).Format(time.RFC3339Nano)},
			{"future", now.Add(time.Nanosecond).Format(time.RFC3339Nano)},
			{"bad_format", "not-a-time"},
			{"date_only", "2026-12-20"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := newReader(singleTargetConfig)
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				query := url.Values{"project": {"acme/app"}, "since": {tc.raw}}
				rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
				body := observeHandlersTestAssertProblem(t, rec, apperr.InvalidArgument, http.StatusBadRequest)
				if !strings.Contains(body.Detail, "since") {
					t.Errorf("detail = %q, want since explanation", body.Detail)
				}
				if len(reader.configSnapshot()) != 0 || len(reader.reportSnapshot()) != 0 {
					t.Errorf("invalid since called reader: config=%+v report=%+v",
						reader.configSnapshot(), reader.reportSnapshot())
				}
			})
		}
	})

	t.Run("target_validation", func(t *testing.T) {
		cases := []struct {
			name       string
			cfg        train.ConfigResponse
			target     string
			wantStatus int
			wantCode   apperr.Code
			wantCalls  int
		}{
			{
				name:       "valid",
				cfg:        singleTargetConfig,
				target:     "main",
				wantStatus: http.StatusOK,
				wantCalls:  1,
			},
			{
				name:       "not_allowed",
				cfg:        train.ConfigResponse{AllowedTargets: []string{"main"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
				target:     "side",
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "allowed_but_not_registered",
				cfg:        singleTargetConfig,
				target:     "side",
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.NotFound,
			},
			{
				name:       "pattern_allowed_but_not_registered",
				cfg:        train.ConfigResponse{AllowedTargets: []string{"integ/*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
				target:     "integ/foo",
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.NotFound,
			},
			{
				name:       "invalid_format_whitespace",
				cfg:        singleTargetConfig,
				target:     " ",
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "invalid_format_inner_space",
				cfg:        singleTargetConfig,
				target:     "bad target",
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reader := newReader(tc.cfg)
				engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
				query := url.Values{"project": {"acme/app"}, "target": {tc.target}}
				rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
				if tc.wantStatus == http.StatusOK {
					if rec.Code != http.StatusOK {
						t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
					}
					observeHandlersTestAssertSuccessHeaders(t, rec)
					var raw map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
						t.Fatalf("decode body: %v", err)
					}
					if raw["schema"] != observeReportSchema {
						t.Errorf("schema = %v, want %q", raw["schema"], observeReportSchema)
					}
					if _, present := raw["project"]; present {
						t.Error("ReportView body contains project")
					}
				} else {
					observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
				}
				if calls := reader.configSnapshot(); len(calls) != 1 || calls[0].project != "acme/app" {
					t.Errorf("Config calls = %+v, want one acme/app", calls)
				}
				if calls := reader.reportSnapshot(); len(calls) != tc.wantCalls {
					t.Errorf("Report calls = %+v, want %d", calls, tc.wantCalls)
				}
			})
		}
	})
}
