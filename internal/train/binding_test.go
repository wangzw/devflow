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

func serveTrainBinding(t *testing.T, method, route string, handler gin.HandlerFunc, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Handle(method, route, handler)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

// TestBindingProjectQuery checks every request binds project from the query string and omits it as the empty string.
func TestBindingProjectQuery(t *testing.T) {
	t.Run("GET status binds project query", func(t *testing.T) {
		var seen StatusRequest
		handler := trainStatusOperation.Handle(func(_ context.Context, in StatusRequest) (StatusResponse, error) {
			seen = in
			return StatusResponse{Target: in.Target}, nil
		})
		recorder := serveTrainBinding(t, http.MethodGet, pathStatus, handler,
			httptest.NewRequest(http.MethodGet, "/trains/main/status?project=owner%2Frepo", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if seen.Target != "main" || seen.Project != "owner/repo" {
			t.Errorf("bound request = %+v, want target main and project owner/repo", seen)
		}

		recorder = serveTrainBinding(t, http.MethodGet, pathStatus, handler,
			httptest.NewRequest(http.MethodGet, "/trains/main/status", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status without project answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if seen.Target != "main" || seen.Project != "" {
			t.Errorf("bound request without project = %+v, want target main and empty project", seen)
		}
	})

	t.Run("POST submit accepts project only from query", func(t *testing.T) {
		var seen SubmitRequest
		handler := trainSubmitOperation.Handle(func(_ context.Context, in SubmitRequest) (SubmitResponse, error) {
			seen = in
			return SubmitResponse{SegmentID: 1, State: "accepted", Position: 1}, nil
		})
		body := `{"target":"main","branch":"train/main/x","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","base":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","requested_by":"dev"}`
		request := httptest.NewRequest(http.MethodPost, "/trains/submit?project=owner%2Frepo", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := serveTrainBinding(t, http.MethodPost, pathSubmit, handler, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("submit answered %d, want 200: %s", recorder.Code, recorder.Body.String())
		}
		if seen.Project != "owner/repo" || seen.Target != "main" || seen.RequestedBy != "dev" {
			t.Errorf("bound request = %+v, want project owner/repo, target main and requested_by dev", seen)
		}
	})

	t.Run("POST submit rejects project in JSON body", func(t *testing.T) {
		called := false
		handler := trainSubmitOperation.Handle(func(_ context.Context, in SubmitRequest) (SubmitResponse, error) {
			called = true
			return SubmitResponse{}, nil
		})
		body := `{"target":"main","branch":"train/main/x","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","base":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","requested_by":"dev","project":"owner/repo"}`
		request := httptest.NewRequest(http.MethodPost, "/trains/submit", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := serveTrainBinding(t, http.MethodPost, pathSubmit, handler, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("submit with project in JSON body answered %d, want 400: %s", recorder.Code, recorder.Body.String())
		}
		if called {
			t.Error("handler ran with a request body member the declaration does not carry")
		}
		var problem map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
			t.Fatalf("response is not a problem document: %v: %s", err, recorder.Body.String())
		}
		if problem["status"] != float64(http.StatusBadRequest) {
			t.Errorf("problem status = %v, want 400", problem["status"])
		}
		if problem["type"] != problemTypeInvalidArgument {
			t.Errorf("problem type = %v, want %q", problem["type"], problemTypeInvalidArgument)
		}
	})
}
