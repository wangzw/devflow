package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/ops"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const projectsConfigLocator = "projects:config"

type projectsConfigSource struct {
	document []byte
}

func (projectsConfigSource) Scheme() string { return "projects" }

func (s projectsConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

type projectsRegisterCall struct {
	path   string
	target string
}

type projectsFakeExternal struct {
	external.Service
	mu      sync.Mutex
	project external.Project
	err     error
	calls   []projectsRegisterCall
}

func (f *projectsFakeExternal) Register(_ context.Context, path, target string) (external.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, projectsRegisterCall{path: path, target: target})
	return f.project, f.err
}

func (f *projectsFakeExternal) setResult(project external.Project, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.project = project
	f.err = err
}

func (f *projectsFakeExternal) registerCalls() []projectsRegisterCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]projectsRegisterCall(nil), f.calls...)
}

func projectsExternalModule(fake external.Service) core.Module {
	return core.Module{
		Name:     "projects-external",
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
		New:      func(context.Context, *core.Registry) (any, error) { return fake, nil },
	}
}

func projectsTestModule(document []byte, ready chan<- struct{}) core.Module {
	return core.Module{
		Name:      "projects-test",
		Requires:  []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Resources: []any{projectsConfigSource{document: document}},
		Serve: func(context.Context, *core.Registry, any) error {
			if ready != nil {
				close(ready)
			}
			return nil
		},
	}
}

type projectsAssembly struct {
	dispatcher speedhttp.Dispatcher
	fake       *projectsFakeExternal
}

type projectsResponse struct {
	status int
	header http.Header
	body   []byte
}

type projectsProblem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

type projectsSuccessBody struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

func newProjectsAssembly(t *testing.T, fake *projectsFakeExternal) *projectsAssembly {
	t.Helper()
	document, err := json.Marshal(httpSections("127.0.0.1:0", 5*time.Minute, 5*time.Second))
	if err != nil {
		t.Fatalf("marshalling the speed config sections: %v", err)
	}
	logFile := filepath.Join(t.TempDir(), "projects.log")
	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(guardTestLoggerModule(t, logFile))
	reg.Register(speedhttp.Module())
	reg.Register(mcp.Module())
	reg.Register(ops.Module())
	reg.Register(webModule())
	if fake != nil {
		reg.Register(projectsExternalModule(fake))
	}
	reg.Register(projectsTestModule(document, ready))

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", projectsConfigLocator})
	if err != nil {
		t.Fatalf("loading the projects config document: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the projects assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the projects assembly did not reach Serve within 5s")
	}

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		cancel()
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("the projects assembly stopped with an error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the projects assembly did not stop within 5s")
		}
	})
	return &projectsAssembly{dispatcher: dispatcher, fake: fake}
}

func (a *projectsAssembly) request(t *testing.T, method, path string, headers map[string]string, body []byte) projectsResponse {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = "127.0.0.1"
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	if err := a.dispatcher.Dispatch(t.Context(), endpointAPIName, recorder, req); err != nil {
		t.Fatalf("dispatching %s %s: %v", method, path, err)
	}
	return projectsResponse{status: recorder.Code, header: recorder.Header(), body: recorder.Body.Bytes()}
}

func (a *projectsAssembly) postProjects(t *testing.T, headers map[string]string, body string) projectsResponse {
	t.Helper()
	merged := map[string]string{"Content-Type": "application/json"}
	for name, value := range headers {
		merged[name] = value
	}
	return a.request(t, http.MethodPost, projectRoutePath, merged, []byte(body))
}

func projectsDecodeProblem(t *testing.T, response projectsResponse) projectsProblem {
	t.Helper()
	if contentType := response.header.Get("Content-Type"); contentType != "application/problem+json" {
		t.Fatalf("Content-Type is %q, want application/problem+json; body %s", contentType, response.body)
	}
	var problem projectsProblem
	if err := json.Unmarshal(response.body, &problem); err != nil {
		t.Fatalf("decoding the problem response: %v; body %s", err, response.body)
	}
	return problem
}

func projectsAssertProblem(t *testing.T, response projectsResponse, status int, problemType, detail string) {
	t.Helper()
	if response.status != status {
		t.Fatalf("status is %d, want %d; body %s", response.status, status, response.body)
	}
	problem := projectsDecodeProblem(t, response)
	if problem.Type != problemType {
		t.Errorf("problem type is %q, want %q", problem.Type, problemType)
	}
	if problem.Status != status {
		t.Errorf("problem status is %d, want %d", problem.Status, status)
	}
	if problem.Title != http.StatusText(status) {
		t.Errorf("problem title is %q, want %q", problem.Title, http.StatusText(status))
	}
	if problem.Detail == "" {
		t.Errorf("problem detail is empty")
	}
	if detail != "" && problem.Detail != detail {
		t.Errorf("problem detail is %q, want %q", problem.Detail, detail)
	}
}

// TestProjectsWithoutExternal checks that the service starts without external
// and answers 404 for the registration route.
func TestProjectsWithoutExternal(t *testing.T) {
	t.Parallel()
	assembly := newProjectsAssembly(t, nil)
	response := assembly.postProjects(t, nil, `{"path":"/srv/checkout"}`)
	if response.status != http.StatusNotFound {
		t.Fatalf("POST %s answered %d, want 404; body %s", projectRoutePath, response.status, response.body)
	}
}

// TestProjectsSuccess checks the success response and the arguments passed to Register.
func TestProjectsSuccess(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	assembly := newProjectsAssembly(t, fake)

	cases := []struct {
		name           string
		body           string
		result         external.Project
		wantName       string
		wantTarget     string
		wantPath       string
		wantTargetSent string
	}{
		{
			name:           "target provided",
			body:           `{"path":"/srv/checkout","target":"develop"}`,
			result:         external.Project{Name: "Octo/Hello-World", Target: "release"},
			wantName:       "Octo/Hello-World",
			wantTarget:     "release",
			wantPath:       "/srv/checkout",
			wantTargetSent: "develop",
		},
		{
			name:           "target omitted",
			body:           `{"path":"/srv/other"}`,
			result:         external.Project{Name: "owner/repo", Target: "main"},
			wantName:       "owner/repo",
			wantTarget:     "main",
			wantPath:       "/srv/other",
			wantTargetSent: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake.setResult(tc.result, nil)
			before := len(fake.registerCalls())
			response := assembly.postProjects(t, nil, tc.body)
			if response.status != http.StatusOK {
				t.Fatalf("POST %s answered %d, want 200; body %s", projectRoutePath, response.status, response.body)
			}
			if contentType := response.header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("Content-Type is %q, want application/json", contentType)
			}
			var body projectsSuccessBody
			if err := json.Unmarshal(response.body, &body); err != nil {
				t.Fatalf("decoding the success response: %v; body %s", err, response.body)
			}
			if body.Name != tc.wantName {
				t.Errorf("name is %q, want %q", body.Name, tc.wantName)
			}
			if body.Target != tc.wantTarget {
				t.Errorf("target is %q, want %q", body.Target, tc.wantTarget)
			}
			calls := fake.registerCalls()
			if len(calls) != before+1 {
				t.Fatalf("Register was called %d times, want %d", len(calls)-before, 1)
			}
			call := calls[len(calls)-1]
			if call.path != tc.wantPath {
				t.Errorf("Register received path %q, want %q", call.path, tc.wantPath)
			}
			if call.target != tc.wantTargetSent {
				t.Errorf("Register received target %q, want %q", call.target, tc.wantTargetSent)
			}
		})
	}
}

// TestProjectsNoSessionRequired checks that registration succeeds without a Devflow-Session header.
func TestProjectsNoSessionRequired(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	fake.setResult(external.Project{Name: "owner/repo", Target: "main"}, nil)
	assembly := newProjectsAssembly(t, fake)

	response := assembly.request(t, http.MethodPost, projectRoutePath,
		map[string]string{"Content-Type": "application/json"},
		[]byte(`{"path":"/srv/checkout"}`))
	if response.status != http.StatusOK {
		t.Fatalf("POST %s without Devflow-Session answered %d, want 200; body %s", projectRoutePath, response.status, response.body)
	}
}

// TestProjectsRegisterErrors checks how Register error codes and ordinary errors are answered.
func TestProjectsRegisterErrors(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	assembly := newProjectsAssembly(t, fake)

	cases := []struct {
		name        string
		err         error
		status      int
		problemType string
		detail      string
		forbidden   string
	}{
		{
			name:        "invalid argument",
			err:         apperr.New(apperr.InvalidArgument, "目录不在仓库里"),
			status:      http.StatusBadRequest,
			problemType: "urn:devflow:invalid-argument",
			detail:      "目录不在仓库里",
		},
		{
			name:        "external unavailable",
			err:         apperr.New(apperr.ExternalUnavailable, "读不到 GitHub"),
			status:      http.StatusBadGateway,
			problemType: "urn:devflow:external-unavailable",
			detail:      "读不到 GitHub",
		},
		{
			name:        "ordinary error",
			err:         errors.New("upstream secret reason"),
			status:      http.StatusInternalServerError,
			problemType: "urn:devflow:internal",
			forbidden:   "upstream secret reason",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake.setResult(external.Project{}, tc.err)
			before := len(fake.registerCalls())
			response := assembly.postProjects(t, nil, `{"path":"/srv/checkout"}`)
			projectsAssertProblem(t, response, tc.status, tc.problemType, tc.detail)
			if tc.forbidden != "" && strings.Contains(string(response.body), tc.forbidden) {
				t.Errorf("response leaks the cause %q: %s", tc.forbidden, response.body)
			}
			if calls := fake.registerCalls(); len(calls) != before+1 {
				t.Fatalf("Register was called %d times, want %d", len(calls)-before, 1)
			}
		})
	}
}

// TestProjectsOriginRefused checks that any Origin header is refused before Register runs.
func TestProjectsOriginRefused(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	fake.setResult(external.Project{Name: "owner/repo", Target: "main"}, nil)
	assembly := newProjectsAssembly(t, fake)

	for _, tc := range []struct {
		name  string
		value string
	}{
		{"website origin", "http://evil.example"},
		{"null origin", "null"},
		{"empty origin", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(fake.registerCalls())
			response := assembly.postProjects(t, map[string]string{"Origin": tc.value}, `{"path":"/srv/checkout"}`)
			if response.status != http.StatusForbidden {
				t.Fatalf("status is %d, want 403; body %s", response.status, response.body)
			}
			problem := projectsDecodeProblem(t, response)
			if problem.Type != "about:blank" {
				t.Errorf("problem type is %q, want about:blank", problem.Type)
			}
			if problem.Status != http.StatusForbidden {
				t.Errorf("problem status is %d, want 403", problem.Status)
			}
			if problem.Title != http.StatusText(http.StatusForbidden) {
				t.Errorf("problem title is %q, want %q", problem.Title, http.StatusText(http.StatusForbidden))
			}
			if !strings.Contains(problem.Detail, "Origin") {
				t.Errorf("detail %q does not mention Origin", problem.Detail)
			}
			if calls := fake.registerCalls(); len(calls) != before {
				t.Fatalf("Register was called %d times, want none", len(calls)-before)
			}
		})
	}
}

// TestProjectsInvalidPath checks that missing and relative paths are refused without calling Register.
func TestProjectsInvalidPath(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	assembly := newProjectsAssembly(t, fake)

	for _, tc := range []struct {
		name       string
		body       string
		wantDetail string
	}{
		{"relative path", `{"path":"relative/repo"}`, `path 必须是绝对路径，收到的是 "relative/repo"`},
		{"dot relative path", `{"path":"./repo"}`, `path 必须是绝对路径，收到的是 "./repo"`},
		{"missing path", `{"target":"main"}`, "没有提供 path"},
		{"empty path", `{"path":""}`, "没有提供 path"},
		{"missing all fields", `{}`, "没有提供 path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(fake.registerCalls())
			response := assembly.postProjects(t, nil, tc.body)
			projectsAssertProblem(t, response, http.StatusBadRequest, "urn:devflow:invalid-argument", tc.wantDetail)
			if calls := fake.registerCalls(); len(calls) != before {
				t.Fatalf("Register was called %d times, want none", len(calls)-before)
			}
		})
	}
}

// TestProjectsMethodNotAllowed checks that GET on the registration route is refused with 405.
func TestProjectsMethodNotAllowed(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	assembly := newProjectsAssembly(t, fake)

	response := assembly.request(t, http.MethodGet, projectRoutePath, nil, nil)
	if response.status != http.StatusMethodNotAllowed {
		t.Fatalf("GET %s answered %d, want 405; body %s", projectRoutePath, response.status, response.body)
	}
	if calls := fake.registerCalls(); len(calls) != 0 {
		t.Fatalf("Register was called %d times, want none", len(calls))
	}
}

// TestProjectsNotExportedAsTool checks that the project registration endpoint is absent from tools/list.
func TestProjectsNotExportedAsTool(t *testing.T) {
	t.Parallel()
	fake := &projectsFakeExternal{}
	assembly := newProjectsAssembly(t, fake)

	response := assembly.request(t, http.MethodPost, mcpServerPath, map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-11-25",
	}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if response.status != http.StatusOK {
		t.Fatalf("POST /mcp tools/list answered %d, want 200; body %s", response.status, response.body)
	}
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(response.body, &envelope); err != nil {
		t.Fatalf("decoding the JSON-RPC answer: %v; body %s", err, response.body)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("the JSON-RPC answer carries error %s", envelope.Error)
	}
	for _, tool := range envelope.Result.Tools {
		if tool.Name == registerProjectOperation.ID || strings.Contains(strings.ToLower(tool.Name), "project") {
			t.Fatalf("tools/list includes the project registration endpoint as %q", tool.Name)
		}
	}
}
