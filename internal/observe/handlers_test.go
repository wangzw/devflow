package observe

import (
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
	for _, forbidden := range []string{"urn:merge-train", "dependency-unavailable", "invalid-request", "supported_schemas"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("problem body contains legacy %q: %s", forbidden, raw)
		}
	}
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
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: "urn:merge-train:not-found", detail: "project missing"},
			wantCode:   apperr.UnknownProject,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_not_found_status_remains_not_found",
			path:       "/api/v1/observe/trains/main/changes",
			err:        collectTestLegacyProblem{status: http.StatusNotFound, problemType: "urn:merge-train:not-found", detail: "target missing"},
			wantCode:   apperr.NotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "legacy_dependency_unavailable_config",
			path:       observeTrainsPath,
			configCall: true,
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: "urn:merge-train:dependency-unavailable", detail: "train dependency down"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			wantDetail: "train dependency down",
		},
		{
			name:       "legacy_dependency_unavailable_status",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: "urn:merge-train:dependency-unavailable", detail: "train dependency down"},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: http.StatusBadGateway,
			wantDetail: "train dependency down",
		},
		{
			name:       "legacy_invalid_request_config",
			path:       observeReportPath,
			configCall: true,
			err:        collectTestLegacyProblem{status: http.StatusBadRequest, problemType: "urn:merge-train:invalid-request", detail: "bad request"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "legacy_invalid_request_status",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadRequest, problemType: "urn:merge-train:invalid-request", detail: "bad request"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "stopping_detail",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusInternalServerError, problemType: "urn:merge-train:internal", detail: "train is stopping"},
			wantCode:   apperr.Stopping,
			wantStatus: http.StatusServiceUnavailable,
			wantDetail: "train is stopping",
		},
		{
			name:       "plain_error_becomes_internal_without_cause",
			path:       "/api/v1/observe/trains/main",
			err:        errors.New("dial tcp 127.0.0.1:1 with secret-token"),
			wantCode:   apperr.Internal,
			wantStatus: http.StatusInternalServerError,
			forbidden:  []string{"secret-token", "127.0.0.1"},
		},
		{
			name:       "credentials_redacted",
			path:       "/api/v1/observe/trains/main",
			err:        collectTestLegacyProblem{status: http.StatusBadGateway, problemType: "urn:merge-train:dependency-unavailable", detail: "fetch https://alice:secret@example.test/api?token=abc Authorization: Bearer tok123 failed"},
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

// TestObserveTrainsMinimalFleetEnvelope checks the sorted minimal fleet view
// built from Config targets without calling Status.
func TestObserveTrainsMinimalFleetEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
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
			{Target: "alpha", Source: "configured", Phase: "unknown"},
			{Target: "main", Source: "configured", Phase: "unknown"},
			{Target: "side", Source: "implicit", Phase: "unknown"},
		},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("FleetView = %+v, want %+v", view, want)
	}
	if len(reader.statusSnapshot()) != 0 {
		t.Errorf("Status calls = %v, want none", reader.statusSnapshot())
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw body: %v", err)
	}
	if _, ok := raw["project"]; ok {
		t.Error("FleetView body contains project")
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
	})
}

// TestObserveTrainMinimalViewETagAndCursor checks the minimal train view,
// weak ETag, conditional 304 and cursor header.
func TestObserveTrainMinimalViewETagAndCursor(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	observedAt := time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC)
	reader := &collectTestTrainReader{
		statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
			if project != "acme/app" || target != "main" {
				t.Errorf("Status(%q, %q), want (acme/app, main)", project, target)
			}
			return train.StatusResponse{
				Target:     target,
				Cursor:     42,
				ObservedAt: observedAt,
				TargetHead: "headsha",
				NextBase:   "basesha",
				Segments:   []train.SegmentStatus{{SegmentID: 7, State: "failed"}},
			}, nil
		},
	}
	engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
	query := url.Values{"project": {"acme/app"}}
	recorder := observeHandlersTestDo(engine, "/api/v1/observe/trains/main", query, nil)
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
	want := TrainView{
		Schema:     trainViewSchema,
		Target:     "main",
		Cursor:     42,
		ObservedAt: observedAt,
		Head:       "headsha",
		NextBase:   "basesha",
		Phase:      "unknown",
		Segments:   []SegmentView{},
		Breakage:   nil,
		Paused:     nil,
		Resources:  []ResourceView{},
	}
	if !reflect.DeepEqual(view, want) {
		t.Errorf("TrainView = %+v, want %+v", view, want)
	}
	for _, field := range []string{"segments", "resources"} {
		var raw map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw body: %v", err)
		}
		if values, ok := raw[field].([]any); !ok || len(values) != 0 {
			t.Errorf("%s = %#v, want empty array", field, raw[field])
		}
	}
	if _, ok := func() (any, bool) {
		var raw map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &raw)
		value, ok := raw["project"]
		return value, ok
	}(); ok {
		t.Error("TrainView body contains project")
	}

	for _, tc := range []struct {
		name        string
		ifNoneMatch string
		wantStatus  int
	}{
		{"same", etag, http.StatusNotModified},
		{"strong_equivalent", strings.TrimPrefix(etag, "W/"), http.StatusNotModified},
		{"list", `"other", ` + etag, http.StatusNotModified},
		{"wildcard", "*", http.StatusNotModified},
		{"mismatch", `"other"`, http.StatusOK},
	} {
		t.Run("if_none_match_"+tc.name, func(t *testing.T) {
			rec := observeHandlersTestDo(engine, "/api/v1/observe/trains/main", query, map[string]string{
				"If-None-Match": tc.ifNoneMatch,
			})
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get(observeHeaderETag); got != etag {
				t.Errorf("ETag = %q, want %q", got, etag)
			}
			if tc.wantStatus == http.StatusNotModified {
				if rec.Body.Len() != 0 {
					t.Errorf("304 body = %q, want empty", rec.Body.String())
				}
				if got := rec.Header().Get(observeHeaderCursor); got != "42" {
					t.Errorf("%s = %q, want 42", observeHeaderCursor, got)
				}
				if got := rec.Header().Get(observeHeaderSchema); got != observeSchema {
					t.Errorf("%s = %q, want %q", observeHeaderSchema, got, observeSchema)
				}
				if got := rec.Header().Get(observeHeaderCacheControl); got != observeCacheControlValue {
					t.Errorf("%s = %q, want %q", observeHeaderCacheControl, got, observeCacheControlValue)
				}
			}
		})
	}

	t.Run("target_tilde_decoded", func(t *testing.T) {
		decodeReader := &collectTestTrainReader{
			statusFn: func(_ context.Context, project, target string) (train.StatusResponse, error) {
				if project != "acme/app" || target != "feature/foo" {
					t.Errorf("Status(%q, %q), want (acme/app, feature/foo)", project, target)
				}
				return train.StatusResponse{Target: target, Cursor: 3, ObservedAt: observedAt}, nil
			},
		}
		decodeEngine := observeHandlersTestEngine(observeHandlersTestNewHandlers(decodeReader, now))
		rec := observeHandlersTestDo(decodeEngine, "/api/v1/observe/trains/feature~foo", query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var got TrainView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode TrainView: %v", err)
		}
		if got.Target != "feature/foo" {
			t.Errorf("target = %q, want feature/foo", got.Target)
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
		Targets: []train.TargetConfig{
			{Name: "main", Source: "configured"},
			{Name: "side", Source: "implicit"},
		},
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
			reader := newReader(tc.cfg, tc.configErr)
			engine := observeHandlersTestEngine(observeHandlersTestNewHandlers(reader, now))
			query := url.Values{"project": {"acme/app"}, "target": {tc.target}}
			rec := observeHandlersTestDo(engine, observeReportPath, query, nil)
			if tc.wantStatus == http.StatusOK {
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
				}
			} else {
				observeHandlersTestAssertProblem(t, rec, tc.wantCode, tc.wantStatus)
			}
			if calls := reader.reportSnapshot(); len(calls) != 0 {
				t.Errorf("Report calls = %+v, want none", calls)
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
