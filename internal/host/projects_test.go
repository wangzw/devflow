package host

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
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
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

type drainingProjectsExternal struct {
	external.Service
	entered  chan struct{}
	canceled chan struct{}
	release  chan struct{}
}

func (f *drainingProjectsExternal) Register(ctx context.Context, _, _ string) (external.Project, error) {
	close(f.entered)
	<-ctx.Done()
	close(f.canceled)
	<-f.release
	return external.Project{}, ctx.Err()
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
	if fake == nil {
		return newProjectsAssemblyWithExternal(t, nil)
	}
	return newProjectsAssemblyWithExternal(t, fake)
}

func newProjectsAssemblyWithExternal(t *testing.T, service external.Service) *projectsAssembly {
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
	reg.Register(webModule(false))
	if service != nil {
		reg.Register(projectsExternalModule(service))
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
	return &projectsAssembly{dispatcher: dispatcher}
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
			err:         apperr.New(apperr.InvalidArgument, "directory is not in the repository"),
			status:      http.StatusBadRequest,
			problemType: "urn:devflow:invalid-argument",
			detail:      "directory is not in the repository",
		},
		{
			name:        "external unavailable",
			err:         apperr.New(apperr.ExternalUnavailable, "cannot read GitHub"),
			status:      http.StatusBadGateway,
			problemType: "urn:devflow:external-unavailable",
			detail:      "cannot read GitHub",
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
		{"relative path", `{"path":"relative/repo"}`, `path must be an absolute path; got "relative/repo"`},
		{"dot relative path", `{"path":"./repo"}`, `path must be an absolute path; got "./repo"`},
		{"missing path", `{"target":"main"}`, "path was not provided"},
		{"empty path", `{"path":""}`, "path was not provided"},
		{"missing all fields", `{}`, "path was not provided"},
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

// TestStartProjectRegistrationReturnsStoppingWhenDraining checks that a
// registration waiting on external gets stopping and loses its context when
// the service begins to stop.
func TestStartProjectRegistrationReturnsStoppingWhenDraining(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fake := &drainingProjectsExternal{
		entered:  make(chan struct{}),
		canceled: make(chan struct{}),
		release:  make(chan struct{}),
	}
	t.Cleanup(func() { close(fake.release) })
	modules := func(Config) []core.Module {
		return []core.Module{projectsExternalModule(fake)}
	}
	cfg := startTestConfig(dir)
	cfg.Drain = 30 * time.Second
	inst := startTestStart(t, context.Background(), startTestOptions(dir, cfg, modules))
	client := startTestHTTPClient(t)

	type result struct {
		status int
		header http.Header
		body   []byte
		err    error
	}
	responses := make(chan result, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, "http://"+inst.Addr()+projectRoutePath,
			strings.NewReader(`{"path":"/tmp/draining-project"}`))
		if err != nil {
			responses <- result{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			responses <- result{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, readErr := io.ReadAll(resp.Body)
		responses <- result{status: resp.StatusCode, header: resp.Header, body: body, err: readErr}
	}()
	startTestWait(t, fake.entered, "Register called")
	stopDone := make(chan error, 1)
	go func() { stopDone <- inst.Stop(context.Background()) }()
	startTestWait(t, fake.canceled, "draining cancels registration context")
	res := startTestWait(t, responses, "registration request returns after drain starts")
	if res.err != nil {
		t.Fatalf("POST %s: %v", projectRoutePath, res.err)
	}
	projectsAssertProblem(t, projectsResponse{status: res.status, header: res.header, body: res.body},
		http.StatusServiceUnavailable, "urn:devflow:"+string(apperr.Stopping), "the service is stopping")
	if err := startTestWait(t, stopDone, "Stop returns"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// TestProjectsRegistrationResultWhileDraining checks that results received
// from Register are returned unchanged while draining, and only context
// cancellation becomes stopping.
func TestProjectsRegistrationResultWhileDraining(t *testing.T) {
	t.Parallel()
	invalid := apperr.New(apperr.InvalidArgument, "directory is not in the repository")
	cases := []struct {
		name       string
		draining   bool
		result     registeredProject
		wantOutput registerProjectOutput
		wantErr    error
		wantCode   apperr.Code
	}{
		{
			name:       "success while draining",
			draining:   true,
			result:     registeredProject{project: external.Project{Name: "owner/repo", Target: "main"}},
			wantOutput: registerProjectOutput{Name: "owner/repo", Target: "main"},
		},
		{
			name:     "invalid argument while draining",
			draining: true,
			result:   registeredProject{err: invalid},
			wantErr:  invalid,
			wantCode: apperr.InvalidArgument,
		},
		{
			name:     "canceled while draining",
			draining: true,
			result:   registeredProject{err: context.Canceled},
			wantCode: apperr.Stopping,
		},
		{
			name:     "canceled while running",
			draining: false,
			result:   registeredProject{err: context.Canceled},
			wantErr:  context.Canceled,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for range 20 {
				signal := make(chan struct{})
				if tc.draining {
					close(signal)
				}
				done := make(chan registeredProject, 1)
				done <- tc.result
				canceled := false
				cancel := func() { canceled = true }
				output, err := awaitRegistration(context.Background(), signal, cancel, done)
				if !canceled {
					t.Fatal("awaitRegistration did not cancel the registration context")
				}
				if output != tc.wantOutput {
					t.Errorf("output = %+v, want %+v", output, tc.wantOutput)
				}
				switch {
				case tc.wantErr != nil:
					if !errors.Is(err, tc.wantErr) {
						t.Errorf("err = %v, want %v", err, tc.wantErr)
					}
				case tc.wantCode != "":
					var appErr *apperr.Error
					if !errors.As(err, &appErr) || appErr.Code != tc.wantCode {
						t.Errorf("err = %v, want apperr code %q", err, tc.wantCode)
					}
				case err != nil:
					t.Errorf("err = %v, want nil", err)
				}
			}
		})
	}
	t.Run("drain with no result answers stopping", func(t *testing.T) {
		t.Parallel()
		signal := make(chan struct{})
		close(signal)
		done := make(chan registeredProject, 1)
		canceled := false
		result := make(chan error, 1)
		go func() {
			_, err := awaitRegistration(context.Background(), signal, func() { canceled = true }, done)
			result <- err
		}()
		err := startTestWait(t, result, "awaitRegistration returns with no result")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr.Code != apperr.Stopping {
			t.Errorf("err = %v, want apperr code %q", err, apperr.Stopping)
		}
		if !canceled {
			t.Error("awaitRegistration did not cancel the registration context")
		}
	})
	t.Run("drain with no result cancels on request context", func(t *testing.T) {
		t.Parallel()
		ctx, cancelRequest := context.WithCancel(context.Background())
		canceled := false
		result := make(chan error, 1)
		go func() {
			_, err := awaitRegistration(ctx, nil, func() { canceled = true }, make(chan registeredProject, 1))
			result <- err
		}()
		cancelRequest()
		err := startTestWait(t, result, "awaitRegistration returns when request context is canceled")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if !canceled {
			t.Error("awaitRegistration did not cancel the registration context")
		}
	})
}

type blockingProjectsExternal struct {
	external.Service
	entered chan struct{}
	release chan struct{}
}

func (f *blockingProjectsExternal) Register(context.Context, string, string) (external.Project, error) {
	close(f.entered)
	<-f.release
	return external.Project{Name: "owner/repo", Target: "main"}, nil
}

// TestProjectsHandlerStopsWhenRequestContextCanceled checks that cancelling
// the request context returns the handler even when Register ignores it.
func TestProjectsHandlerStopsWhenRequestContextCanceled(t *testing.T) {
	t.Parallel()
	fake := &blockingProjectsExternal{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(fake.release) }) })
	assembly := newProjectsAssemblyWithExternal(t, fake)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, projectRoutePath,
			strings.NewReader(`{"path":"/tmp/ignoring-context"}`)).WithContext(ctx)
		req.Host = "127.0.0.1"
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		result <- assembly.dispatcher.Dispatch(ctx, endpointAPIName, recorder, req)
	}()
	startTestWait(t, fake.entered, "Register called")
	cancel()
	startTestWait(t, result, "handler returns after request context is canceled")
}

type panickingProjectsExternal struct {
	external.Service
}

func (*panickingProjectsExternal) Register(context.Context, string, string) (external.Project, error) {
	panic("boom in Register")
}

// TestProjectsRegisterPanicAnswersInternalAndStaysAlive checks that a panic in
// Register answers 500, logs the panicking stack, and keeps the service alive.
func TestProjectsRegisterPanicAnswersInternalAndStaysAlive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	modules := func(Config) []core.Module {
		return []core.Module{projectsExternalModule(&panickingProjectsExternal{})}
	}
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), modules))
	client := startTestHTTPClient(t)
	req, err := http.NewRequest(http.MethodPost, "http://"+inst.Addr()+projectRoutePath,
		strings.NewReader(`{"path":"/tmp/panicking-project"}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", projectRoutePath, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read response: %v", readErr)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", resp.StatusCode, body)
	}
	var problem projectsProblem
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decode problem: %v; body %s", err, body)
	}
	if problem.Type != "urn:devflow:internal" || problem.Status != http.StatusInternalServerError {
		t.Errorf("problem = %+v, want urn:devflow:internal 500", problem)
	}
	startTestAssertHealthy(t, client, inst)
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := inst.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	found := false
	for _, record := range startTestLogRecords(t, dir) {
		stack, _ := record["stack"].(string)
		if strings.Contains(stack, "panickingProjectsExternal") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("log has no stack trace for registration panic: %+v", startTestLogRecords(t, dir))
	}
}

type delayedPanicProjectsExternal struct {
	external.Service
	entered chan struct{}
	release chan struct{}
}

func (f *delayedPanicProjectsExternal) Register(context.Context, string, string) (external.Project, error) {
	close(f.entered)
	<-f.release
	panic("boom after handler left")
}

type projectsPanicLogHandler struct {
	records chan map[string]any
}

func (h *projectsPanicLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *projectsPanicLogHandler) Handle(_ context.Context, record slog.Record) error {
	captured := map[string]any{
		"msg":   record.Message,
		"level": record.Level.String(),
	}
	record.Attrs(func(attr slog.Attr) bool {
		captured[attr.Key] = attr.Value.Any()
		return true
	})
	select {
	case h.records <- captured:
	default:
	}
	return nil
}

func (h *projectsPanicLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *projectsPanicLogHandler) WithGroup(string) slog.Handler { return h }

// TestProjectsRegisterPanicAfterHandlerLeftIsLogged checks that a panic after
// the handler has left is still logged with its stack and does not crash.
func TestProjectsRegisterPanicAfterHandlerLeftIsLogged(t *testing.T) {
	t.Parallel()
	fake := &delayedPanicProjectsExternal{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(fake.release) }) })
	records := make(chan map[string]any, 4)
	logger := slog.New(&projectsPanicLogHandler{records: records})
	ctx, cancel := context.WithCancel(speedlog.WithLogger(context.Background(), logger))
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := registerProject(fake)(ctx, registerProjectInput{Path: "/tmp/late-panic"})
		result <- err
	}()
	startTestWait(t, fake.entered, "Register called")
	cancel()
	if err := startTestWait(t, result, "handler returns after request context is canceled"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	releaseOnce.Do(func() { close(fake.release) })
	record := startTestWait(t, records, "registration panic log")
	stack, _ := record["stack"].(string)
	if !strings.Contains(stack, "delayedPanicProjectsExternal") {
		t.Errorf("stack = %q, does not include the goroutine where the panic occurred", stack)
	}
}
