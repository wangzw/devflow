package train

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type targetRoutesProbe struct {
	Operation string `json:"operation"`
	Target    string `json:"target"`
	ID        string `json:"id"`
}

type targetRoutesResolver func(context.Context, string) (*Service, error)

func (f targetRoutesResolver) Resolve(ctx context.Context, project string) (*Service, error) {
	return f(ctx, project)
}

func newTargetRoutesProbeEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		operationID := descriptor.ID
		engine.Handle(descriptor.Method, trainSpec.ResolvePath(descriptor.Path), func(c *gin.Context) {
			c.JSON(http.StatusOK, targetRoutesProbe{
				Operation: operationID,
				Target:    c.Param("target"),
				ID:        c.Param("id"),
			})
		})
	}
	return engine
}

func targetRoutesProbeRequest(t *testing.T, engine *gin.Engine, method, path string) (int, targetRoutesProbe) {
	t.Helper()
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
	var probe targetRoutesProbe
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &probe); err != nil {
			t.Fatalf("decoding probe response for %s %s: %v: %s", method, path, err, recorder.Body.String())
		}
	}
	return recorder.Code, probe
}

// TestTargetRoutesReservedTargetNamesMatchFixedRoutes checks reserved words in
// target names still match every moved target route and train.segment through
// real Gin routes, and legacy target paths are no longer registered.
func TestTargetRoutesReservedTargetNamesMatchFixedRoutes(t *testing.T) {
	engine := newTargetRoutesProbeEngine(t)
	targetRoutes := []struct {
		operation string
		method    string
		leaf      string
	}{
		{"train.status", http.MethodGet, "status"},
		{"train.report", http.MethodGet, "report"},
		{"train.sync", http.MethodPost, "sync"},
		{"train.pause", http.MethodPost, "pause"},
		{"train.resume", http.MethodPost, "resume"},
		{"train.claim", http.MethodPost, "claim"},
		{"train.release", http.MethodPost, "release"},
	}
	reservedTargets := []string{"segments", "submit", "config", "targets"}
	for _, target := range reservedTargets {
		for _, route := range targetRoutes {
			path := "/api/v1/trains/targets/" + target + "/" + route.leaf
			code, probe := targetRoutesProbeRequest(t, engine, route.method, path)
			if code != http.StatusOK {
				t.Errorf("%s %s answered %d, want 200", route.method, path, code)
				continue
			}
			if probe.Operation != route.operation {
				t.Errorf("%s %s matched %q, want %q", route.method, path, probe.Operation, route.operation)
			}
			if probe.Target != target {
				t.Errorf("%s %s bound target %q, want %q", route.method, path, probe.Target, target)
			}
			if probe.ID != "" {
				t.Errorf("%s %s bound segment id %q, want empty", route.method, path, probe.ID)
			}
		}
	}

	for _, id := range []string{"1", "segments", "submit", "config", "targets"} {
		path := "/api/v1/trains/segments/" + id
		code, probe := targetRoutesProbeRequest(t, engine, http.MethodGet, path)
		if code != http.StatusOK {
			t.Errorf("GET %s answered %d, want 200", path, code)
			continue
		}
		if probe.Operation != "train.segment" {
			t.Errorf("GET %s matched %q, want train.segment", path, probe.Operation)
		}
		if probe.ID != id {
			t.Errorf("GET %s bound id %q, want %q", path, probe.ID, id)
		}
		if probe.Target != "" {
			t.Errorf("GET %s bound target %q, want empty", path, probe.Target)
		}
	}

	legacyRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/trains/main/status"},
		{http.MethodGet, "/api/v1/trains/main/report"},
		{http.MethodPost, "/api/v1/trains/main/sync"},
		{http.MethodPost, "/api/v1/trains/main/pause"},
		{http.MethodPost, "/api/v1/trains/main/resume"},
		{http.MethodPost, "/api/v1/trains/main/claim"},
		{http.MethodPost, "/api/v1/trains/main/release"},
	}
	for _, legacy := range legacyRoutes {
		code, _ := targetRoutesProbeRequest(t, engine, legacy.method, legacy.path)
		if code != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404 for removed legacy target route", legacy.method, legacy.path, code)
		}
	}
}

// TestTargetRoutesDecodeTildeTarget checks moved target routes decode ~ back to
// / in the target name and reach the named target through real Gin routes.
func TestTargetRoutesDecodeTildeTarget(t *testing.T) {
	env := wi1NewEnv(t, func(cfg *Config) {
		cfg.AllowedTargets = []string{"main", "integ/*"}
	})
	env.start()
	wi1SeedTarget(t, env, "integ/v1", func(row *targetRow) {
		row.ObservedAt = wi1TimePtr(env.now())
	})

	ops := newHTTPOperations(targetRoutesResolver(func(context.Context, string) (*Service, error) {
		return env.svc, nil
	}))
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Handle(trainStatusOperation.Method, trainSpec.ResolvePath(trainStatusOperation.Path), trainStatusOperation.Handle(ops.status))
	engine.Handle(trainReportOperation.Method, trainSpec.ResolvePath(trainReportOperation.Path), trainReportOperation.Handle(ops.report))
	engine.Handle(trainSyncOperation.Method, trainSpec.ResolvePath(trainSyncOperation.Path), trainSyncOperation.Handle(ops.sync))
	engine.Handle(trainPauseOperation.Method, trainSpec.ResolvePath(trainPauseOperation.Path), trainPauseOperation.Handle(ops.pause))
	engine.Handle(trainResumeOperation.Method, trainSpec.ResolvePath(trainResumeOperation.Path), trainResumeOperation.Handle(ops.resume))

	t.Run("status", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/trains/targets/integ~v1/status", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		var response StatusResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decoding status response: %v: %s", err, recorder.Body.String())
		}
		if response.Target != "integ/v1" {
			t.Errorf("status target = %q, want integ/v1", response.Target)
		}
	})

	t.Run("report", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/trains/targets/integ~v1/report", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("report answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		var response ReportResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decoding report response: %v: %s", err, recorder.Body.String())
		}
		if response.Target != "integ/v1" {
			t.Errorf("report target = %q, want integ/v1", response.Target)
		}
	})

	t.Run("pause and resume", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		pauseRequest := httptest.NewRequest(http.MethodPost, "/api/v1/trains/targets/integ~v1/pause", strings.NewReader(`{"reason":"hold","requested_by":"tester"}`))
		pauseRequest.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, pauseRequest)
		if recorder.Code != http.StatusOK {
			t.Fatalf("pause answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), `"state":"paused"`) {
			t.Errorf("pause response = %s, want paused state", recorder.Body.String())
		}

		recorder = httptest.NewRecorder()
		resumeRequest := httptest.NewRequest(http.MethodPost, "/api/v1/trains/targets/integ~v1/resume", strings.NewReader(`{"reason":"go","requested_by":"tester"}`))
		resumeRequest.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, resumeRequest)
		if recorder.Code != http.StatusOK {
			t.Fatalf("resume answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), `"state":"running"`) {
			t.Errorf("resume response = %s, want running state", recorder.Body.String())
		}
	})

	t.Run("raw slash and legacy path do not match", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/trains/targets/integ/v1/status",
			"/api/v1/trains/integ~v1/status",
		} {
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusNotFound {
				t.Errorf("GET %s answered %d, want 404", path, recorder.Code)
			}
		}
	})
}
