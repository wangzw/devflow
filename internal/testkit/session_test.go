package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vislake/speed/pkg/core/coretest"
)

const (
	sessionTestTimeout            = 10 * time.Second
	sessionTestStartTimeout       = 10 * time.Second
	sessionTestRetryInterval      = 25 * time.Millisecond
	sessionTestRefusedCallTimeout = 2 * time.Second
	competingSessionPortEnv       = "DEVFLOW_TESTKIT_COMPETING_SESSION_PORT"
	restartableListenerLeakEnv    = "DEVFLOW_TESTKIT_RESTARTABLE_LEAK_CHECK"
	sessionTestStartAttempts      = 5
)

type sessionTestRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type sessionTestMCP struct {
	mu       sync.Mutex
	requests []sessionTestRequest
	tools    []func(*mcp.Server)
	wrapper  func(http.ResponseWriter, []byte) http.ResponseWriter
	stateful bool
	pageSize int
}

func (s *sessionTestMCP) add(name string, schema map[string]any, handler mcp.ToolHandler) {
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = append(s.tools, func(server *mcp.Server) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: schema}, handler)
	})
}

func (s *sessionTestMCP) handler() http.Handler {
	s.mu.Lock()
	adds := append([]func(*mcp.Server){}, s.tools...)
	pageSize := s.pageSize
	s.mu.Unlock()

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		var serverOpts *mcp.ServerOptions
		if pageSize > 0 {
			serverOpts = &mcp.ServerOptions{PageSize: pageSize}
		}
		server := mcp.NewServer(&mcp.Implementation{Name: "fake-devflow", Version: "1"}, serverOpts)
		for _, add := range adds {
			add(server)
		}
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    !s.stateful,
		JSONResponse:                 true,
		PropagateRequestCancellation: true,
		DisableLocalhostProtection:   true,
	})
	mux := http.NewServeMux()
	mux.Handle(mcpEndpointPath, handler)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.record(r, body)
		if s.wrapper != nil {
			w = s.wrapper(w, body)
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *sessionTestMCP) start(t testing.TB, addr string) *httptest.Server {
	t.Helper()
	root := s.handler()
	srv := httptest.NewUnstartedServer(root)
	if addr != "" {
		_ = srv.Listener.Close()
		srv.Listener = listenSessionTestAddress(t, addr)
	}
	srv.Start()
	t.Cleanup(srv.Close)
	assertCompetingSessionPortHeld(t, srv.Listener.Addr().String())
	return srv
}

func (s *sessionTestMCP) startRestartable(t testing.TB) *httptest.Server {
	t.Helper()
	var listener net.Listener
	for attempt := 1; attempt <= sessionTestStartAttempts; attempt++ {
		addr := fmt.Sprintf("127.0.0.1:%d", Port(t))
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			listener = ln
			break
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("testkit test: listen on %s: %v", addr, err)
			return nil
		}
		if attempt == sessionTestStartAttempts {
			t.Fatalf("testkit test: restart port %s is in use after %d attempts", addr, attempt)
			return nil
		}
		t.Logf("testkit test: restart port %s is in use (attempt %d/%d); retrying on another port",
			addr, attempt, sessionTestStartAttempts)
	}
	assertSessionTestNonEphemeralPort(t, listener.Addr().String())
	srv := httptest.NewUnstartedServer(s.handler())
	_ = srv.Listener.Close()
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	assertCompetingSessionPortHeld(t, listener.Addr().String())
	return srv
}

func assertSessionTestNonEphemeralPort(t testing.TB, addr string) {
	t.Helper()
	low, high, ok := readEphemeralPortRange()
	if !ok {
		return
	}
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("testkit test: listen address %q: %v", addr, err)
		return
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("testkit test: listen port in %q: %v", addr, err)
		return
	}
	if port >= low && port <= high {
		t.Fatalf("testkit test: restart port %s is inside the OS ephemeral range %d..%d", addr, low, high)
	}
}

func listenSessionTestAddress(t testing.TB, addr string) net.Listener {
	t.Helper()
	deadline := time.Now().Add(sessionTestStartTimeout)
	retryLogged := false
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			return ln
		}
		if !errors.Is(err, syscall.EADDRINUSE) || !time.Now().Before(deadline) {
			t.Fatalf("testkit test: listen on %s: %v", addr, err)
			return nil
		}
		if !retryLogged {
			t.Logf("testkit test: listening on %s while the port is in use; retrying", addr)
			retryLogged = true
		}
		time.Sleep(sessionTestRetryInterval)
	}
}

func assertCompetingSessionPortHeld(t testing.TB, addr string) {
	t.Helper()
	if os.Getenv(competingSessionPortEnv) != "1" {
		return
	}
	competitor, err := net.Listen("tcp", addr)
	if err == nil {
		_ = competitor.Close()
		t.Fatalf("competing session listener bound %s while the test server holds it", addr)
		return
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("competing session listener on %s: %v", addr, err)
		return
	}
	t.Logf("competing session listener found %s already in use", addr)
}

func sessionTestCloseAccepted(t testing.TB, holder net.Listener) {
	t.Helper()
	t.Cleanup(func() { _ = holder.Close() })
	go func() {
		for {
			conn, err := holder.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
}

func sessionTestOccupyRefusedAddress(t testing.TB) string {
	t.Helper()
	for attempt := 1; attempt <= sessionTestStartAttempts; attempt++ {
		address := fmt.Sprintf("127.0.0.1:%d", Port(t))
		holder, err := net.Listen("tcp", address)
		if err == nil {
			t.Logf("competing session refused listener occupied %s", address)
			sessionTestCloseAccepted(t, holder)
			return address
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("competing session refused listener on %s: %v", address, err)
			return ""
		}
		if attempt == sessionTestStartAttempts {
			t.Fatalf("competing session refused listener could not occupy a free port after %d attempts (last %s: %v)",
				sessionTestStartAttempts, address, err)
			return ""
		}
		t.Logf("competing session refused listener candidate %s is already in use (attempt %d/%d); trying another port",
			address, attempt, sessionTestStartAttempts)
	}
	return ""
}

func sessionTestCompetingDialError(err error) bool {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func sessionTestRefusedAddress(t testing.TB, occupy bool) (string, bool) {
	t.Helper()
	if occupy && os.Getenv(competingSessionPortEnv) == "1" {
		return sessionTestOccupyRefusedAddress(t), false
	}
	address := fmt.Sprintf("127.0.0.1:%d", Port(t))
	conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return address, false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return address, true
	}
	if sessionTestCompetingDialError(err) {
		t.Logf("connection refused address %s could not be checked because a competing listener is present: %v", address, err)
		return address, false
	}
	t.Fatalf("checking connection refused address %s: %v", address, err)
	return "", false
}

func sessionTestCompetingRefused(r Result) bool {
	if errors.Is(r.Err, syscall.ECONNREFUSED) {
		return false
	}
	return r.Err != nil || r.Status != 0 || r.Code != "" || len(r.Body) > 0
}

type sessionTestAbortWriter struct {
	http.ResponseWriter
}

func (w sessionTestAbortWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w sessionTestAbortWriter) WriteHeader(int) { w.abort() }

func (w sessionTestAbortWriter) Write([]byte) (int, error) {
	w.abort()
	return 0, errors.New("testkit test: connection aborted")
}

func (w sessionTestAbortWriter) abort() {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		panic("testkit test: response writer does not support hijacking")
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	_ = conn.Close()
}

func (s *sessionTestMCP) record(r *http.Request, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, sessionTestRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Header: r.Header.Clone(),
		Body:   append([]byte(nil), body...),
	})
}

func (s *sessionTestMCP) recorded() []sessionTestRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]sessionTestRequest, len(s.requests))
	for i, r := range s.requests {
		r.Header = r.Header.Clone()
		r.Body = append([]byte(nil), r.Body...)
		out[i] = r
	}
	return out
}

func sessionTestText(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func sessionTestError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func sessionTestCallWithin(t *testing.T, s *FakeSession, tool string, args any) Result {
	t.Helper()
	ch := make(chan Result, 1)
	go func() {
		ch <- s.Call(tool, args)
	}()
	select {
	case r := <-ch:
		return r
	case <-time.After(sessionTestTimeout):
		t.Fatalf("testkit test: Call(%q) did not return within %s", tool, sessionTestTimeout)
		return Result{}
	}
}

func sessionTestCallDeadline(t *testing.T, s *FakeSession, tool string, args any, limit time.Duration) Result {
	t.Helper()
	ch := make(chan Result, 1)
	go func() {
		ch <- s.Call(tool, args)
	}()
	select {
	case r := <-ch:
		return r
	case <-time.After(limit):
		t.Fatalf("testkit test: Call(%q) did not return within %s", tool, limit)
		return Result{}
	}
}

func sessionTestJSONEqual(t *testing.T, got, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("decode got JSON %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("decode want JSON %q: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

// TestFakeSessionSendSessionHeader checks that every HTTP request carries the
// session key when one is set and no Devflow-Session header when the key is empty.
func TestFakeSessionSendSessionHeader(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"session-key-1", ""} {
		name := key
		if name == "" {
			name = "empty-key"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := &sessionTestMCP{}
			state.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return sessionTestText(`{"pong":true}`), nil
			})
			srv := state.start(t, "")
			s := Connect(t, srv.URL, key)
			t.Cleanup(s.Exit)
			if s.Key() != key {
				t.Fatalf("Key() = %q, want %q", s.Key(), key)
			}
			r := s.Call("test.ping", nil)
			if r.Status != http.StatusOK || r.Err != nil {
				t.Fatalf("Call returned status %d err %v, want 200", r.Status, r.Err)
			}
			requests := state.recorded()
			if len(requests) < 2 {
				t.Fatalf("fake MCP server received %d requests, want at least 2", len(requests))
			}
			for i, req := range requests {
				values, present := req.Header[sessionHeader]
				if key == "" {
					if present || len(values) != 0 {
						t.Errorf("request %d carries %s%v with an empty key", i, sessionHeader, values)
					}
					continue
				}
				if !present || len(values) != 1 || values[0] != key {
					t.Errorf("request %d has %s %v, want [%s]", i, sessionHeader, values, key)
				}
			}
		})
	}
}

// TestFakeSessionWrapsPostArguments checks that Call wraps arguments in body
// for tools whose schema declares body and passes arguments unchanged otherwise.
func TestFakeSessionWrapsPostArguments(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	postArgs := make(chan string, 4)
	getArgs := make(chan string, 4)
	bodySchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"body": map[string]any{"type": "object"},
		},
	}
	state.add("test.post", bodySchema, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		postArgs <- string(req.Params.Arguments)
		return sessionTestText(`{"ok":true}`), nil
	})
	state.add("test.get", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"after": map[string]any{"type": "integer"},
		},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		getArgs <- string(req.Params.Arguments)
		return sessionTestText(`{"ok":true}`), nil
	})

	srv := state.start(t, "")
	s := Connect(t, srv.URL, "body-key")
	t.Cleanup(s.Exit)

	type postRequest struct {
		Message string `json:"message"`
		Count   int    `json:"count"`
	}
	if r := s.Call("test.post", postRequest{Message: "hello", Count: 2}); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call(test.post) = %+v, want success", r)
	}
	select {
	case got := <-postArgs:
		if !sessionTestJSONEqual(t, got, `{"body":{"message":"hello","count":2}}`) {
			t.Errorf("test.post arguments = %s, want message and count inside body", got)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.post handler was not called")
	}

	if r := s.Call("test.get", map[string]any{"after": 42}); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call(test.get) = %+v, want success", r)
	}
	select {
	case got := <-getArgs:
		if !sessionTestJSONEqual(t, got, `{"after":42}`) {
			t.Errorf("test.get arguments = %s, want {\"after\":42}", got)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.get handler was not called")
	}

	if r := s.Call("test.post", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call(test.post, nil) = %+v, want success", r)
	}
	select {
	case got := <-postArgs:
		if !sessionTestJSONEqual(t, got, `{"body":{}}`) {
			t.Errorf("test.post arguments with nil args = %s, want {\"body\":{}}", got)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.post handler was not called for nil args")
	}
}

// TestFakeSessionCallRawSendsArgumentsAsIs checks that CallRaw sends the
// supplied arguments without wrapping them in body.
func TestFakeSessionCallRawSendsArgumentsAsIs(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	got := make(chan string, 1)
	state.add("test.post", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"body":  map[string]any{"type": "object"},
			"extra": map[string]any{"type": "boolean"},
		},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		got <- string(req.Params.Arguments)
		return sessionTestText(`{"ok":true}`), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "raw-key")
	t.Cleanup(s.Exit)

	r := s.CallRaw("test.post", map[string]any{
		"body":  map[string]any{"message": "hello"},
		"extra": true,
	})
	if r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("CallRaw = %+v, want success", r)
	}
	select {
	case args := <-got:
		if !sessionTestJSONEqual(t, args, `{"body":{"message":"hello"},"extra":true}`) {
			t.Errorf("CallRaw arguments = %s, want the map unchanged", args)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.post handler was not called")
	}
}

// TestFakeSessionCallResults checks success, problem documents, plain tool
// errors and connection refusal results, plus Decode and Do.
func TestFakeSessionCallResults(t *testing.T) {
	t.Parallel()
	const problem = `{"type":"urn:devflow:taken-over","title":"Gone","status":410,"detail":"taken over"}`
	const plain = "the argument \"extra\" is not declared by the tool"
	state := &sessionTestMCP{}
	state.add("test.ok", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"value":7,"name":"alpha"}`), nil
	})
	state.add("test.problem", map[string]any{
		"type":       "object",
		"properties": map[string]any{"body": map[string]any{"type": "object"}},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(problem), nil
	})
	state.add("test.plain", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(plain), nil
	})
	state.add("test.blank", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(`{"type":"about:blank","title":"Forbidden","status":403}`), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "result-key")
	t.Cleanup(s.Exit)

	t.Run("success", func(t *testing.T) {
		r := s.Call("test.ok", nil)
		if r.Status != http.StatusOK || r.Code != "" || r.Err != nil {
			t.Fatalf("Call = status %d code %q err %v, want 200 with no code or error", r.Status, r.Code, r.Err)
		}
		if string(r.Body) != `{"value":7,"name":"alpha"}` {
			t.Errorf("Body = %s, want the raw tool text", r.Body)
		}
		var out struct {
			Value int    `json:"value"`
			Name  string `json:"name"`
		}
		r.Decode(t, &out)
		if out.Value != 7 || out.Name != "alpha" {
			t.Errorf("decoded = %+v, want value 7 and name alpha", out)
		}
		s.Do(t, "test.ok", map[string]any{}, nil)
		var viaDo struct {
			Value int `json:"value"`
		}
		s.Do(t, "test.ok", nil, &viaDo)
		if viaDo.Value != 7 {
			t.Errorf("Do decoded value = %d, want 7", viaDo.Value)
		}
	})

	t.Run("problem document", func(t *testing.T) {
		r := s.Call("test.problem", map[string]any{"name": "x"})
		if r.Status != http.StatusGone || r.Code != "taken-over" || r.Err != nil {
			t.Fatalf("Call = status %d code %q err %v, want 410 taken-over", r.Status, r.Code, r.Err)
		}
		if string(r.Body) != problem {
			t.Errorf("Body = %s, want the original problem document", r.Body)
		}
	})

	t.Run("uncoded problem document", func(t *testing.T) {
		r := s.Call("test.blank", nil)
		if r.Status != http.StatusForbidden || r.Code != "" || r.Err != nil {
			t.Fatalf("Call = status %d code %q err %v, want 403 with no code", r.Status, r.Code, r.Err)
		}
		if string(r.Body) != `{"type":"about:blank","title":"Forbidden","status":403}` {
			t.Errorf("Body = %s, want the raw problem document", r.Body)
		}
	})

	t.Run("plain error", func(t *testing.T) {
		r := s.Call("test.plain", nil)
		if r.Status != 0 || r.Code != "" || r.Body != nil {
			t.Fatalf("Call = status %d code %q body %s, want status 0 with no code or body", r.Status, r.Code, r.Body)
		}
		if r.Err == nil || !strings.Contains(r.Err.Error(), plain) {
			t.Fatalf("Err = %v, want an error containing %q", r.Err, plain)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		r := sessionTestRunConnectionRefused(t, nil)
		assertSessionTestRefusedResult(t, r)
	})
}

// TestFakeSessionProblemDocuments checks that Call decodes problem documents with
// extensions, preserves the status and type of unknown codes, and treats
// incomplete or malformed documents as plain tool errors.
func TestFakeSessionProblemDocuments(t *testing.T) {
	t.Parallel()
	const tool = "test.problem"
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
		wantErr    bool
	}{
		{
			name:       "valid with extensions",
			body:       `{"type":"urn:devflow:taken-over","title":"Gone","status":410,"detail":"taken over","retry_after":5,"errors":[{"field":"name"}]}`,
			wantStatus: http.StatusGone,
			wantCode:   "taken-over",
		},
		{
			name:       "unknown code",
			body:       `{"type":"urn:devflow:future-code","title":"Teapot","status":418,"detail":"future code"}`,
			wantStatus: http.StatusTeapot,
			wantCode:   "",
		},
		{
			name:    "missing type",
			body:    `{"title":"Conflict","status":409,"detail":"missing type"}`,
			wantErr: true,
		},
		{
			name:    "missing status",
			body:    `{"type":"urn:devflow:taken-over","title":"Conflict","detail":"missing status"}`,
			wantErr: true,
		},
		{
			name:    "malformed JSON",
			body:    `{"type":"urn:devflow:taken-over",`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &sessionTestMCP{}
			state.add(tool, nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return sessionTestError(tc.body), nil
			})
			srv := state.start(t, "")
			s := Connect(t, srv.URL, "problem-document-key")
			t.Cleanup(s.Exit)

			r := s.Call(tool, nil)
			if tc.wantErr {
				wantErr := fmt.Sprintf("testkit: tool %s: %s", tool, tc.body)
				if r.Status != 0 || r.Code != "" || r.Body != nil || r.Err == nil || r.Err.Error() != wantErr {
					t.Fatalf("Call = status %d code %q body %s err %v, want error %q", r.Status, r.Code, r.Body, r.Err, wantErr)
				}
				return
			}
			if r.Status != tc.wantStatus || r.Code != tc.wantCode || r.Err != nil {
				t.Fatalf("Call = status %d code %q err %v, want %d and code %q", r.Status, r.Code, r.Err, tc.wantStatus, tc.wantCode)
			}
			if string(r.Body) != tc.body {
				t.Errorf("Body = %s, want the original problem document", r.Body)
			}
		})
	}
}

func assertSessionTestRefusedResult(t *testing.T, r Result) {
	t.Helper()
	if r.Status != 0 || r.Code != "" || r.Body != nil {
		t.Fatalf("Call = status %d code %q body %s, want status 0 with no code or body", r.Status, r.Code, r.Body)
	}
	if r.Err == nil || !errors.Is(r.Err, syscall.ECONNREFUSED) {
		t.Fatalf("Err = %v, want a connection refused error", r.Err)
	}
}

func sessionTestRunConnectionRefused(t *testing.T, beforeConnect func(attempt int, address string)) Result {
	t.Helper()
	var (
		address string
		r       Result
	)
	for attempt := 1; attempt <= sessionTestStartAttempts; attempt++ {
		var available bool
		address, available = sessionTestRefusedAddress(t, attempt == 1)
		if !available {
			if attempt == sessionTestStartAttempts {
				t.Fatalf("connection refused address %s is held by a competing listener after %d attempts", address, attempt)
			}
			t.Logf("connection refused address %s reached a competing listener (attempt %d/%d); retrying on another address",
				address, attempt, sessionTestStartAttempts)
			continue
		}
		if beforeConnect != nil {
			beforeConnect(attempt, address)
		}
		refused := Connect(t, "http://"+address, "refused-key")
		refused.callTimeout = sessionTestRefusedCallTimeout
		t.Cleanup(refused.Exit)
		r = sessionTestCallWithin(t, refused, "test.ok", nil)
		refusedOK := r.Status == 0 && r.Code == "" && r.Body == nil &&
			r.Err != nil && errors.Is(r.Err, syscall.ECONNREFUSED)
		if refusedOK || attempt == sessionTestStartAttempts || !sessionTestCompetingRefused(r) {
			break
		}
		t.Logf("connection refused address %s reached a competing listener (attempt %d/%d); retrying on another address",
			address, attempt, sessionTestStartAttempts)
	}
	return r
}

// TestFakeSessionConnectionRefusedRetriesHTTPCompetitor checks that a competing listener answering HTTP after the precheck is retried.
func TestFakeSessionConnectionRefusedRetriesHTTPCompetitor(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	var installed atomic.Bool
	r := sessionTestRunConnectionRefused(t, func(attempt int, address string) {
		if !installed.CompareAndSwap(false, true) {
			return
		}
		ln, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatalf("competing session HTTP listener on %s: %v", address, err)
			return
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<html>not devflow</html>")
		})}
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
	})
	if !installed.Load() || hits.Load() == 0 {
		t.Fatalf("competing session HTTP listener did not receive a request (installed=%v result %+v)", installed.Load(), r)
	}
	assertSessionTestRefusedResult(t, r)
}

// TestSessionCompetingRefusedMatchesResponses checks the session competing classifier against non-refused responses and errors.
func TestSessionCompetingRefusedMatchesResponses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		r    Result
		want bool
	}{
		{name: "eof", r: Result{Err: io.EOF}, want: true},
		{name: "reset", r: Result{Err: syscall.ECONNRESET}, want: true},
		{name: "broken pipe", r: Result{Err: syscall.EPIPE}, want: true},
		{name: "timeout", r: Result{Err: context.DeadlineExceeded}, want: true},
		{name: "http status error", r: Result{Err: fmt.Errorf("testkit: connecting to http://127.0.0.1:1: unexpected status 404")}, want: true},
		{name: "non-devflow response", r: Result{Err: fmt.Errorf("testkit: connecting to http://127.0.0.1:1: %s", "is not the devflow service")}, want: true},
		{name: "error response", r: Result{Status: http.StatusBadGateway}, want: true},
		{name: "problem response", r: Result{Code: "broken", Body: json.RawMessage(`{"status":500}`)}, want: true},
		{name: "refused", r: Result{Err: &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}, want: false},
		{name: "refused wrapped", r: Result{Err: fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED)}, want: false},
		{name: "empty result", r: Result{}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionTestCompetingRefused(tc.r); got != tc.want {
				t.Fatalf("sessionTestCompetingRefused(%+v) = %v, want %v", tc.r, got, tc.want)
			}
		})
	}
}

// newUnresponsiveSessionServer starts an HTTP server that holds MCP requests
// other than cancellation notifications until the request context ends. The
// cancellation notification is acknowledged immediately so client shutdown does
// not wait for the SDK cancellation notification timeout after a timed-out
// handshake or tool listing.
func newUnresponsiveSessionServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"notifications/cancelled"`)) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

// TestFakeSessionExitCancelsPendingCall checks that Exit closes connections,
// cancels the server-side handler context, returns Err from the pending Call,
// and sends no MCP cancellation notification.
func TestFakeSessionExitCancelsPendingCall(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	state.add("test.block", nil, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(canceled)
			return nil, ctx.Err()
		case <-release:
			return nil, errors.New("test released blocked tool")
		}
	})
	srv := state.start(t, "")
	t.Cleanup(func() { close(release) })
	s := Connect(t, srv.URL, "exit-key")
	t.Cleanup(s.Exit)

	resultCh := make(chan Result, 1)
	go func() {
		resultCh <- s.Call("test.block", nil)
	}()
	select {
	case <-started:
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.block handler did not start")
	}
	s.Exit()
	select {
	case <-canceled:
	case <-time.After(sessionTestTimeout):
		t.Fatal("server handler context was not canceled after Exit")
	}
	var r Result
	select {
	case r = <-resultCh:
	case <-time.After(sessionTestTimeout):
		t.Fatal("Call did not return after Exit")
	}
	if r.Status != 0 || r.Err == nil {
		t.Fatalf("Call after Exit = status %d err %v, want status 0 with an error", r.Status, r.Err)
	}
	for i, req := range state.recorded() {
		if bytes.Contains(req.Body, []byte("notifications/cancelled")) {
			t.Errorf("request %d is an MCP cancellation message: %s", i, req.Body)
		}
	}
}

// TestFakeSessionDisconnectDoesNotRetryCall checks that a connection that
// receives tools/call and then closes does not make Call send the request a
// second time.
func TestFakeSessionDisconnectDoesNotRetryCall(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	state := &sessionTestMCP{}
	state.add("test.write", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		return sessionTestText(`{"ok":true}`), nil
	})
	state.wrapper = func(w http.ResponseWriter, body []byte) http.ResponseWriter {
		if bytes.Contains(body, []byte("test.write")) {
			return sessionTestAbortWriter{ResponseWriter: w}
		}
		return w
	}
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "disconnect-key")
	t.Cleanup(s.Exit)

	r := sessionTestCallWithin(t, s, "test.write", nil)
	if got := calls.Load(); got != 1 {
		t.Fatalf("test.write handler executed %d times, want 1", got)
	}
	if r.Status != 0 || r.Code != "" || r.Body != nil || r.Err == nil {
		t.Fatalf("Call = status %d code %q body %s err %v, want status 0 and an error", r.Status, r.Code, r.Body, r.Err)
	}
}

// TestFakeSessionExitReclaimsGoroutines checks that goroutines created for 20
// sessions are gone within two seconds after Exit returns their pending calls,
// without sending MCP cancellations.
func TestFakeSessionExitReclaimsGoroutines(t *testing.T) {
	const sessionCount = 20
	state := &sessionTestMCP{}
	started := make(chan struct{}, sessionCount)
	release := make(chan struct{})
	state.add("test.block", nil, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return sessionTestText(`{"ok":true}`), nil
		}
	})
	srv := state.start(t, "")
	t.Cleanup(func() { close(release) })

	baseline := runtime.NumGoroutine()
	sessions := make([]*FakeSession, 0, sessionCount)
	results := make([]chan Result, 0, sessionCount)
	for i := range sessionCount {
		s := Connect(t, srv.URL, fmt.Sprintf("exit-goroutine-%d", i))
		sessions = append(sessions, s)
		resultCh := make(chan Result, 1)
		results = append(results, resultCh)
		go func() {
			resultCh <- s.Call("test.block", nil)
		}()
		select {
		case <-started:
		case <-time.After(sessionTestTimeout):
			t.Fatalf("test.block handler did not start for session %d", i)
		}
	}

	for _, s := range sessions {
		s.Exit()
	}
	for i, resultCh := range results {
		select {
		case r := <-resultCh:
			if r.Status != 0 || r.Err == nil {
				t.Errorf("pending Call %d = status %d err %v, want status 0 with an error", i, r.Status, r.Err)
			}
		case <-time.After(sessionTestTimeout):
			t.Fatalf("pending Call %d did not return after Exit", i)
		}
	}

	const grace = 2 * time.Second
	deadline := time.Now().Add(grace)
	for {
		if got := runtime.NumGoroutine(); got <= baseline+2 {
			break
		} else if !time.Now().Before(deadline) {
			t.Fatalf("goroutines after Exit = %d, want at most %d (baseline %d) within %s", got, baseline+2, baseline, grace)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, req := range state.recorded() {
		if bytes.Contains(req.Body, []byte("notifications/cancelled")) {
			t.Errorf("request %d is an MCP cancellation message after Exit: %s", i, req.Body)
		}
	}
}

type sessionTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f sessionTestRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestFakeSessionDefaultCallTimeoutScalesWithCoretest checks that a new
// FakeSession's default call timeout follows coretest.Scale, an explicit
// callTimeout is used without scaling, and Tools falls back to the scaled
// default when callTimeout is non-positive.
func TestFakeSessionDefaultCallTimeoutScalesWithCoretest(t *testing.T) {
	t.Run("DefaultScales", func(t *testing.T) {
		t.Setenv("GATE_TIME_SCALE", "2")
		s := Connect(t, "http://127.0.0.1:1", "")
		t.Cleanup(s.Exit)
		if want := coretest.Scale(defaultCallTimeout); s.callTimeout != want {
			t.Fatalf("callTimeout = %s, want %s", s.callTimeout, want)
		}

		t.Setenv("GATE_TIME_SCALE", "1")
		s = Connect(t, "http://127.0.0.1:1", "")
		t.Cleanup(s.Exit)
		want := coretest.Scale(defaultCallTimeout)
		if s.callTimeout != want {
			t.Fatalf("callTimeout = %s, want %s", s.callTimeout, want)
		}
		if s.callTimeout < defaultCallTimeout {
			t.Fatalf("callTimeout = %s, want at least %s", s.callTimeout, defaultCallTimeout)
		}
	})

	t.Run("ExplicitUnscaled", func(t *testing.T) {
		t.Setenv("GATE_TIME_SCALE", "2")
		const explicit = 200 * time.Millisecond
		srv := newUnresponsiveSessionServer(t)
		s := Connect(t, srv.URL, "explicit-timeout-key")
		t.Cleanup(s.Exit)
		s.callTimeout = explicit
		if s.callTimeout != explicit {
			t.Fatalf("callTimeout after assignment = %s, want %s", s.callTimeout, explicit)
		}

		start := time.Now()
		r := sessionTestCallDeadline(t, s, "test.any", nil, 3*time.Second)
		elapsed := time.Since(start)
		if r.Status != 0 || r.Err == nil {
			t.Fatalf("Call = status %d err %v, want status 0 with an error", r.Status, r.Err)
		}
		if elapsed < explicit*3/4 || elapsed >= 2*explicit {
			t.Fatalf("Call with explicit %s callTimeout returned after %s, want about %s without coretest scaling", explicit, elapsed, explicit)
		}
	})

	t.Run("ToolsFallbackScalesDefault", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			scale   string
			timeout time.Duration
		}{
			{name: "ZeroAtScaleTwo", scale: "2", timeout: 0},
			{name: "NegativeAtScaleTwo", scale: "2", timeout: -time.Second},
			{name: "ZeroAtScaleOne", scale: "1", timeout: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("GATE_TIME_SCALE", tc.scale)
				s := Connect(t, "http://127.0.0.1:1", "tools-fallback-key")
				t.Cleanup(s.Exit)
				s.callTimeout = tc.timeout
				var mu sync.Mutex
				var captured time.Time
				var capturedOK bool
				s.client.Transport = sessionTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if deadline, ok := callDeadline(req.Context()); ok {
						mu.Lock()
						if !capturedOK {
							captured = deadline
							capturedOK = true
						}
						mu.Unlock()
					}
					return nil, errors.New("tools fallback request stopped")
				})
				start := time.Now()
				if _, err := s.Tools(); err == nil {
					t.Fatalf("Tools with callTimeout=%s succeeded, want an error", tc.timeout)
				}
				mu.Lock()
				deadline, ok := captured, capturedOK
				mu.Unlock()
				if !ok {
					t.Fatal("Tools did not issue a request with a call deadline")
				}
				want := coretest.Scale(defaultCallTimeout)
				if got := deadline.Sub(start); got < want-2*time.Second || got > want+2*time.Second {
					t.Fatalf("Tools with callTimeout=%s issued deadline in %s, want about %s", tc.timeout, got, want)
				}
			})
		}
	})
}

// TestFakeSessionCallTimeout checks that Call returns an error within a fixed
// limit when the service does not answer, both during the handshake and while
// a tool call is pending, and that a timed-out tool is not called twice.
func TestFakeSessionCallTimeout(t *testing.T) {
	t.Parallel()

	t.Run("handshake", func(t *testing.T) {
		srv := newUnresponsiveSessionServer(t)
		s := Connect(t, srv.URL, "timeout-handshake-key")
		t.Cleanup(s.Exit)
		s.callTimeout = 200 * time.Millisecond

		start := time.Now()
		r := sessionTestCallDeadline(t, s, "test.any", nil, 3*time.Second)
		if r.Status != 0 || r.Err == nil {
			t.Fatalf("Call = status %d err %v, want status 0 with an error", r.Status, r.Err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("Call took %s, want it to return soon after the %s timeout", elapsed, s.callTimeout)
		}
	})

	t.Run("tool", func(t *testing.T) {
		var calls atomic.Int64
		release := make(chan struct{})
		state := &sessionTestMCP{}
		state.add("test.hang", nil, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return sessionTestText(`{"ok":true}`), nil
			}
		})
		srv := state.start(t, "")
		s := Connect(t, srv.URL, "timeout-tool-key")
		t.Cleanup(s.Exit)
		t.Cleanup(func() { close(release) })
		s.callTimeout = 200 * time.Millisecond

		start := time.Now()
		r := sessionTestCallDeadline(t, s, "test.hang", nil, 3*time.Second)
		if r.Status != 0 || r.Err == nil {
			t.Fatalf("Call = status %d err %v, want status 0 with an error", r.Status, r.Err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("Call took %s, want it to return soon after the %s timeout", elapsed, s.callTimeout)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("test.hang handler executed %d times, want 1", got)
		}
	})
}

// TestFakeSessionConcurrentCallAfterExit checks that concurrent Call calls
// after Exit all return an error without failing the test from other
// goroutines.
func TestFakeSessionConcurrentCallAfterExit(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("test.ok", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"ok":true}`), nil
	})
	srv := state.start(t, "")
	capture := &sessionTestCaptureTB{TB: t}
	s := newFakeSession(capture, srv.URL, "concurrent-after-exit-key")
	s.Exit()

	const callers = 8
	results := make(chan Result, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- s.Call("test.ok", nil)
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(sessionTestTimeout):
		t.Fatal("concurrent Calls after Exit did not return")
	}
	close(results)

	count := 0
	for r := range results {
		count++
		if r.Status != 0 || r.Err == nil {
			t.Errorf("Call after Exit = status %d err %v, want status 0 with an error", r.Status, r.Err)
		}
	}
	if count != callers {
		t.Errorf("got %d Call results after Exit, want %d", count, callers)
	}
	if capture.Failed() {
		t.Fatalf("concurrent Call after Exit failed the test: %s", strings.Join(capture.messagesCopy(), "\n"))
	}
}

// TestFakeSessionConnectionRefusedWithCompetingListener checks that a refused
// connection still reports ECONNREFUSED when a competing listener holds the
// first address.
func TestFakeSessionConnectionRefusedWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runTestkitChildTest(t, "^TestFakeSessionCallResults$", competingSessionPortEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestFakeSessionCallResults",
		"competing session refused listener occupied",
		"retrying on another address",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestFakeSessionRestartsWithCompetingListener checks that the restart tests
// retry their initial non-ephemeral port when the port hook occupies it.
func TestFakeSessionRestartsWithCompetingListener(t *testing.T) {
	t.Parallel()

	const pattern = "^(TestFakeSessionReconnectsAfterRestart|TestFakeSessionReconnectsWhenSessionMissing|TestFakeSessionRefreshesToolSchemasAfterSilentRestart)$"
	out := runTestkitChildTest(t, pattern, competingSessionPortEnv+"=1", competingPortHookEnv+"=1")
	for _, want := range []string{
		"--- PASS: TestFakeSessionReconnectsAfterRestart",
		"--- PASS: TestFakeSessionReconnectsWhenSessionMissing",
		"--- PASS: TestFakeSessionRefreshesToolSchemasAfterSilentRestart",
		"competing session listener found",
		"competing port hook occupied",
		"retrying on another port",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestFakeSessionStartRestartableClosesDefaultListener checks that
// startRestartable does not leave httptest's initial listener open.
func TestFakeSessionStartRestartableClosesDefaultListener(t *testing.T) {
	if os.Getenv(restartableListenerLeakEnv) == "1" {
		checkStartRestartableListenerLeak(t)
		return
	}
	t.Parallel()
	runTestkitChildTest(t, "^TestFakeSessionStartRestartableClosesDefaultListener$", restartableListenerLeakEnv+"=1")
}

func checkStartRestartableListenerLeak(t *testing.T) {
	t.Helper()
	oldGC := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(oldGC)
	runtime.GC()
	before := sessionTestOpenSocketCount(t)
	for i := range 3 {
		t.Run(fmt.Sprintf("restart-%d", i), func(t *testing.T) {
			state := &sessionTestMCP{}
			state.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return sessionTestText(`{"pong":true}`), nil
			})
			_ = state.startRestartable(t)
		})
	}
	after := sessionTestOpenSocketCount(t)
	if after != before {
		t.Fatalf("open socket descriptors before %d, after %d; restart servers leaked listeners", before, after)
	}
}

func sessionTestOpenSocketCount(t testing.TB) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("testkit test: reading open socket descriptors: %v", err)
		return 0
	}
	count := 0
	for _, entry := range entries {
		target, linkErr := os.Readlink("/proc/self/fd/" + entry.Name())
		if linkErr != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") {
			count++
		}
	}
	return count
}

// TestFakeSessionReconnectsAfterRestart checks that the same FakeSession calls
// the service before and after it restarts on the same port, including after a
// call while the service is down.
func TestFakeSessionReconnectsAfterRestart(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"pong":true}`), nil
	})
	first := state.startRestartable(t)
	addr := first.Listener.Addr().String()
	s := Connect(t, first.URL, "restart-key")
	t.Cleanup(s.Exit)

	if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("first Call = %+v, want success", r)
	}
	first.Close()

	if r := sessionTestCallWithin(t, s, "test.ping", nil); r.Err == nil || r.Status != 0 {
		t.Fatalf("Call while service is down = %+v, want an error with status 0", r)
	}

	second := state.start(t, addr)
	if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call after restart = %+v, want success", r)
	}
	second.Close()

	state.start(t, addr)
	if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call after silent restart = %+v, want success", r)
	}

	requests := state.recorded()
	if len(requests) == 0 {
		t.Fatal("fake MCP server received no requests")
	}
	for i, req := range requests {
		values := req.Header[sessionHeader]
		if len(values) != 1 || values[0] != "restart-key" {
			t.Errorf("request %d has %s %v, want [restart-key]", i, sessionHeader, values)
		}
	}
}

// TestFakeSessionReconnectsWhenSessionMissing checks that a Call whose session
// ID the restarted service no longer knows reconnects and executes once.
func TestFakeSessionReconnectsWhenSessionMissing(t *testing.T) {
	t.Parallel()
	var firstCalls, secondCalls atomic.Int64
	first := &sessionTestMCP{stateful: true}
	first.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		firstCalls.Add(1)
		return sessionTestText(`{"pong":true}`), nil
	})
	firstServer := first.startRestartable(t)
	addr := firstServer.Listener.Addr().String()
	s := Connect(t, firstServer.URL, "session-missing-key")
	t.Cleanup(s.Exit)

	if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("first Call = %+v, want success", r)
	}
	if got := firstCalls.Load(); got != 1 {
		t.Fatalf("first server handler executed %d times, want 1", got)
	}
	firstServer.Close()

	second := &sessionTestMCP{stateful: true}
	second.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		secondCalls.Add(1)
		return sessionTestText(`{"pong":true}`), nil
	})
	second.start(t, addr)

	if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call after stateful restart = %+v, want success", r)
	}
	if got := secondCalls.Load(); got != 1 {
		t.Fatalf("second server handler executed %d times, want 1", got)
	}
	if got := firstCalls.Load(); got != 1 {
		t.Fatalf("first server handler executed %d times, want 1", got)
	}
}

// TestFakeSessionRefreshesToolSchemasAfterSilentRestart checks that the same
// FakeSession wraps new and changed POST tools after a stateless service is
// silently restarted on the same port.
func TestFakeSessionRefreshesToolSchemasAfterSilentRestart(t *testing.T) {
	t.Parallel()
	first := &sessionTestMCP{}
	first.add("test.get", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"message": map[string]any{"type": "string"},
		},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"ok":true}`), nil
	})
	firstServer := first.startRestartable(t)
	addr := firstServer.Listener.Addr().String()
	s := Connect(t, firstServer.URL, "schema-restart-key")
	t.Cleanup(s.Exit)

	if r := s.Call("test.get", map[string]any{"message": "before"}); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("first Call = %+v, want success", r)
	}
	firstServer.Close()

	second := &sessionTestMCP{}
	postArgs := make(chan string, 2)
	getArgs := make(chan string, 2)
	bodySchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"body": map[string]any{"type": "object"},
		},
	}
	second.add("test.post", bodySchema, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		postArgs <- string(req.Params.Arguments)
		return sessionTestText(`{"ok":true}`), nil
	})
	second.add("test.get", bodySchema, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		getArgs <- string(req.Params.Arguments)
		return sessionTestText(`{"ok":true}`), nil
	})
	second.start(t, addr)

	if r := s.Call("test.post", map[string]any{"message": "new"}); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call of new tool after restart = %+v, want success", r)
	}
	select {
	case args := <-postArgs:
		if !sessionTestJSONEqual(t, args, `{"body":{"message":"new"}}`) {
			t.Errorf("new POST tool arguments = %s, want message wrapped in body", args)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.post handler was not called after restart")
	}

	if r := s.Call("test.get", map[string]any{"message": "changed"}); r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("Call of changed tool after restart = %+v, want success", r)
	}
	select {
	case args := <-getArgs:
		if !sessionTestJSONEqual(t, args, `{"body":{"message":"changed"}}`) {
			t.Errorf("changed tool arguments = %s, want message wrapped in body", args)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("test.get handler was not called after restart")
	}
}

// TestFakeSessionReleasesClosedConnections checks that connections closed by
// the client do not stay tracked until Exit.
func TestFakeSessionReleasesClosedConnections(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"pong":true}`), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "tracked-conn-key")
	t.Cleanup(s.Exit)

	for i := range 20 {
		if r := s.Call("test.ping", nil); r.Status != http.StatusOK || r.Err != nil {
			t.Fatalf("Call %d = %+v, want success", i, r)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.connsMu.Lock()
		tracked := len(s.conns)
		s.connsMu.Unlock()
		if tracked == 0 {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("FakeSession still tracks %d closed connections after 20 calls", tracked)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestFakeSessionNotifications checks notify.events decoding for empty and
// non-empty responses and that after is omitted when zero.
func TestFakeSessionNotifications(t *testing.T) {
	t.Parallel()
	const fullResponse = `{"notifications":[{"number":61,"at":"2026-12-16T15:02:10+08:00","project":"example/app","event":"unit-landed","item":{"id":12,"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"text":"Unit 12 landed","recipients":["engineer-1"],"anomalies":[4,5],"closed_anomalies":[3],"train":{"target":"main","event_id":12,"segment_id":7},"delayed":true},{"number":62,"at":"2026-12-16T15:03:10+08:00","project":"","event":"train-segment","item":null,"text":"Segment 7","recipients":["engineer-2"],"train":{"target":"dev","event_id":13}}],"last":62,"more":true,"wake":true,"report_peers_address":true}`
	state := &sessionTestMCP{}
	seen := make(chan map[string]json.RawMessage, 4)
	state.add("notify.events", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"after": map[string]any{"type": "integer"},
		},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]json.RawMessage{}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return sessionTestError(err.Error()), nil
			}
		}
		seen <- args
		rawAfter, hasAfter := args["after"]
		if !hasAfter {
			return sessionTestText(`{"notifications":[],"wake":false}`), nil
		}
		var after int64
		if err := json.Unmarshal(rawAfter, &after); err != nil {
			return sessionTestError(err.Error()), nil
		}
		if after == 55 {
			return sessionTestText(fullResponse), nil
		}
		return sessionTestText(`{"notifications":[],"wake":false}`), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "notify-key")
	t.Cleanup(s.Exit)

	empty := s.Notifications(0)
	if len(empty.Notifications) != 0 || empty.Last != 0 || empty.More || empty.Wake || empty.ReportPeersAddress {
		t.Fatalf("Notifications(0) = %+v, want empty list, last 0, more/wake/report false", empty)
	}
	select {
	case args := <-seen:
		if _, ok := args["after"]; ok {
			t.Errorf("Notifications(0) sent after argument %s, want it omitted", args["after"])
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("notify.events handler was not called for after 0")
	}

	list := s.Notifications(55)
	select {
	case args := <-seen:
		raw, ok := args["after"]
		if !ok {
			t.Fatal("Notifications(55) omitted the after argument")
		}
		var after int64
		if err := json.Unmarshal(raw, &after); err != nil || after != 55 {
			t.Errorf("after argument = %s (err %v), want 55", raw, err)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("notify.events handler was not called for after 55")
	}
	if list.Last != 62 || !list.More || !list.Wake || !list.ReportPeersAddress || len(list.Notifications) != 2 {
		t.Fatalf("Notifications(55) = %+v, want last 62, more, wake, report_peers_address and two notifications", list)
	}
	n := list.Notifications[0]
	if n.Number != 61 || n.Project != "example/app" || n.Event != "unit-landed" || n.Text != "Unit 12 landed" {
		t.Errorf("notification = %+v", n)
	}
	wantAt, err := time.Parse(time.RFC3339, "2026-12-16T15:02:10+08:00")
	if err != nil {
		t.Fatalf("parse timestamp: %v", err)
	}
	if !n.At.Equal(wantAt) {
		t.Errorf("At = %v, want %v", n.At, wantAt)
	}
	if n.Item == nil || n.Item.ID != 12 || n.Item.Kind != "unit" || n.Item.Title != "Use default on truncation" || n.Item.Issue != "example/app#41" || n.Item.Status != "Landed" {
		t.Errorf("Item = %+v", n.Item)
	}
	if !reflect.DeepEqual(n.Recipients, []string{"engineer-1"}) {
		t.Errorf("Recipients = %v, want [engineer-1]", n.Recipients)
	}
	if !reflect.DeepEqual(n.Anomalies, []int64{4, 5}) {
		t.Errorf("Anomalies = %v, want [4 5]", n.Anomalies)
	}
	if !reflect.DeepEqual(n.ClosedAnomalies, []int64{3}) {
		t.Errorf("ClosedAnomalies = %v, want [3]", n.ClosedAnomalies)
	}
	if n.Train == nil || n.Train.Target != "main" || n.Train.EventID != 12 || n.Train.SegmentID == nil || *n.Train.SegmentID != 7 {
		t.Errorf("Train = %+v, want target main event 12 segment 7", n.Train)
	}
	if !n.Delayed {
		t.Error("Delayed = false, want true")
	}
	second := list.Notifications[1]
	if second.Number != 62 || second.Item != nil || second.Delayed || len(second.ClosedAnomalies) != 0 {
		t.Errorf("second notification = %+v, want item nil, delayed false, no closed anomalies", second)
	}
	if second.Train == nil || second.Train.Target != "dev" || second.Train.EventID != 13 || second.Train.SegmentID != nil {
		t.Errorf("second Train = %+v, want target dev event 13 without segment_id", second.Train)
	}
}

// TestFakeSessionNotificationsOptionalNull checks that optional notification
// fields accept null values without failing strict decoding.
func TestFakeSessionNotificationsOptionalNull(t *testing.T) {
	t.Parallel()
	const body = `{"notifications":[{"number":1,"at":"2026-12-16T15:02:10+08:00","project":"","event":"test","item":null,"text":"text","recipients":[],"anomalies":null,"closed_anomalies":null,"train":null,"delayed":null}],"last":1,"wake":false}`
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(body), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "notify-null-key")
	t.Cleanup(s.Exit)
	list := s.Notifications(0)
	if len(list.Notifications) != 1 {
		t.Fatalf("Notifications(0) = %+v, want one notification", list)
	}
	n := list.Notifications[0]
	if n.Number != 1 || n.Item != nil || n.Anomalies != nil || n.ClosedAnomalies != nil || n.Train != nil || n.Delayed {
		t.Fatalf("notification = %+v, want optional fields nil/false", n)
	}
}

// TestFakeSessionNotificationsReset checks that reset responses decode under
// the strict notify.events response rules and that reset is accepted only as
// an optional true boolean.
func TestFakeSessionNotificationsReset(t *testing.T) {
	t.Parallel()

	t.Run("reset empty list omits after for zero", func(t *testing.T) {
		t.Parallel()
		state := &sessionTestMCP{}
		seen := make(chan map[string]json.RawMessage, 1)
		state.add("notify.events", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"after": map[string]any{"type": "integer"},
			},
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := map[string]json.RawMessage{}
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return sessionTestError(err.Error()), nil
				}
			}
			seen <- args
			return sessionTestText(`{"notifications":[],"reset":true,"wake":false}`), nil
		})
		srv := state.start(t, "")
		s := Connect(t, srv.URL, "notify-reset-empty-key")
		t.Cleanup(s.Exit)
		list := s.Notifications(0)
		if !list.Reset || len(list.Notifications) != 0 || list.Last != 0 || list.More || list.Wake || list.ReportPeersAddress {
			t.Fatalf("Notifications(0) = %+v, want reset with empty list, last 0, more/wake/report false", list)
		}
		select {
		case args := <-seen:
			if _, ok := args["after"]; ok {
				t.Errorf("Notifications(0) sent after argument %s, want it omitted", args["after"])
			}
		case <-time.After(sessionTestTimeout):
			t.Fatal("notify.events handler was not called for after 0")
		}
	})

	t.Run("reset with notifications", func(t *testing.T) {
		t.Parallel()
		const body = `{"notifications":[{"number":9,"at":"2026-12-16T15:02:10+08:00","project":"","event":"unit-landed","item":null,"text":"reset","recipients":["engineer-1"]}],"last":9,"reset":true,"more":true,"wake":true}`
		state := &sessionTestMCP{}
		state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return sessionTestText(body), nil
		})
		srv := state.start(t, "")
		s := Connect(t, srv.URL, "notify-reset-notifications-key")
		t.Cleanup(s.Exit)
		list := s.Notifications(5)
		if !list.Reset || !list.More || !list.Wake || list.Last != 9 || len(list.Notifications) != 1 || list.Notifications[0].Number != 9 {
			t.Fatalf("Notifications(5) = %+v, want reset, more, wake, last 9 and notification 9", list)
		}
	})

	for _, tc := range []struct {
		name   string
		body   string
		substr string
	}{
		{name: "reset false", body: `{"notifications":[],"reset":false,"wake":false}`, substr: "reset"},
		{name: "reset string", body: `{"notifications":[],"reset":"true","wake":false}`, substr: "reset"},
		{name: "reset number", body: `{"notifications":[],"reset":1,"wake":false}`, substr: "reset"},
		{name: "reset null", body: `{"notifications":[],"reset":null,"wake":false}`, substr: "reset"},
		{name: "reset with unknown field", body: `{"notifications":[],"reset":true,"wake":false,"extra":true}`, substr: "extra"},
		{name: "reset empty with last", body: `{"notifications":[],"reset":true,"last":9,"wake":false}`, substr: "last"},
		{name: "reset notifications without last", body: `{"notifications":[{}],"reset":true,"wake":false}`, substr: "last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &sessionTestMCP{}
			state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return sessionTestText(tc.body), nil
			})
			srv := state.start(t, "")
			capture := sessionTestRunCaptured(t, func(tb testing.TB) {
				s := newFakeSession(tb, srv.URL, "malformed-notify-reset-key")
				tb.Cleanup(s.Exit)
				s.Notifications(0)
			})
			if !capture.Failed() {
				t.Fatalf("Notifications did not fail for response %s", tc.body)
			}
			joined := strings.Join(capture.messagesCopy(), "\n")
			if !strings.Contains(joined, tc.substr) {
				t.Errorf("failure output = %q, want it to mention %q", joined, tc.substr)
			}
		})
	}
}

// TestFakeSessionWoken checks that Woken passes both after and woken,
// including zero values, without modifying the decoded notification set.
func TestFakeSessionWoken(t *testing.T) {
	t.Parallel()
	const response = `{"notifications":[{"number":7,"at":"2026-12-16T15:02:10+08:00","project":"","event":"unit-landed","item":null,"text":"wake","recipients":["architect"]}],"last":7,"wake":true}`
	state := &sessionTestMCP{}
	seen := make(chan map[string]json.RawMessage, 3)
	state.add("notify.events", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"after": map[string]any{"type": "integer"},
			"woken": map[string]any{"type": "integer"},
		},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]json.RawMessage{}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return sessionTestError(err.Error()), nil
			}
		}
		seen <- args
		return sessionTestText(response), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "woken-key")
	t.Cleanup(s.Exit)
	check := func(call func() NotificationList, wantAfter, wantWoken int64) {
		t.Helper()
		got := call()
		if len(got.Notifications) != 1 || got.Notifications[0].Number != 7 || got.Last != 7 || !got.Wake {
			t.Fatalf("Woken result = %+v, want notification 7, last 7, wake true", got)
		}
		select {
		case args := <-seen:
			for key, want := range map[string]int64{"after": wantAfter, "woken": wantWoken} {
				raw, ok := args[key]
				if !ok {
					t.Errorf("Woken omitted %s argument: %v", key, args)
					continue
				}
				var value int64
				if err := json.Unmarshal(raw, &value); err != nil || value != want {
					t.Errorf("%s argument = %s (err %v), want %d", key, raw, err, want)
				}
			}
			if len(args) != 2 {
				t.Errorf("Woken arguments = %v, want only after and woken", args)
			}
		case <-time.After(sessionTestTimeout):
			t.Fatal("notify.events handler was not called for Woken")
		}
	}
	check(func() NotificationList { return s.Woken(4, 6) }, 4, 6)
	check(func() NotificationList { return s.Woken(0, 6) }, 0, 6)
	check(func() NotificationList { return s.Woken(4, 0) }, 4, 0)
}

// TestFakeSessionWokenErrorFailsTest checks that an error response to Woken
// fails the test with notify.events, the status and the error code.
func TestFakeSessionWokenErrorFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(`{"type":"urn:devflow:invalid-argument","title":"Bad Request","status":400,"detail":"woken must be positive"}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "woken-error-key")
		tb.Cleanup(s.Exit)
		s.Woken(4, 0)
	})
	if !capture.Failed() {
		t.Fatal("Woken did not fail the test on an error response")
	}
	joined := strings.Join(capture.messagesCopy(), "\n")
	for _, want := range []string{"notify.events", "400", "invalid-argument"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failure output = %q, want it to mention %q", joined, want)
		}
	}
}

// TestFakeSessionWokenAfterExitFailsTest checks that Woken fails the test after Exit.
func TestFakeSessionWokenAfterExitFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"notifications":[],"wake":false}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "woken-exit-key")
		s.Exit()
		s.Woken(0, 0)
	})
	if !capture.Failed() {
		t.Fatal("Woken after Exit did not fail the test")
	}
}

// TestFakeSessionPushed checks that Pushed passes both after and pushed,
// including zero values, without modifying the decoded notification set.
func TestFakeSessionPushed(t *testing.T) {
	t.Parallel()
	const response = `{"notifications":[{"number":7,"at":"2026-12-16T15:02:10+08:00","project":"","event":"unit-landed","item":null,"text":"pushed","recipients":["engineer-1"]}],"last":7,"wake":true}`
	state := &sessionTestMCP{}
	seen := make(chan map[string]json.RawMessage, 3)
	state.add("notify.events", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"after":  map[string]any{"type": "integer"},
			"pushed": map[string]any{"type": "integer"},
		},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]json.RawMessage{}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return sessionTestError(err.Error()), nil
			}
		}
		seen <- args
		return sessionTestText(response), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "pushed-key")
	t.Cleanup(s.Exit)
	check := func(call func() NotificationList, wantAfter, wantPushed int64) {
		t.Helper()
		got := call()
		if len(got.Notifications) != 1 || got.Notifications[0].Number != 7 || got.Last != 7 || !got.Wake {
			t.Fatalf("Pushed result = %+v, want notification 7, last 7, wake true", got)
		}
		select {
		case args := <-seen:
			for key, want := range map[string]int64{"after": wantAfter, "pushed": wantPushed} {
				raw, ok := args[key]
				if !ok {
					t.Errorf("Pushed omitted %s argument: %v", key, args)
					continue
				}
				var value int64
				if err := json.Unmarshal(raw, &value); err != nil || value != want {
					t.Errorf("%s argument = %s (err %v), want %d", key, raw, err, want)
				}
			}
			if len(args) != 2 {
				t.Errorf("Pushed arguments = %v, want only after and pushed", args)
			}
		case <-time.After(sessionTestTimeout):
			t.Fatal("notify.events handler was not called for Pushed")
		}
	}
	check(func() NotificationList { return s.Pushed(4, 6) }, 4, 6)
	check(func() NotificationList { return s.Pushed(0, 6) }, 0, 6)
	check(func() NotificationList { return s.Pushed(4, 0) }, 4, 0)
}

// TestFakeSessionPushedErrorFailsTest checks that an error response to Pushed
// fails the test with notify.events, the status and the error code.
func TestFakeSessionPushedErrorFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(`{"type":"urn:devflow:invalid-argument","title":"Bad Request","status":400,"detail":"pushed must be positive"}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "pushed-error-key")
		tb.Cleanup(s.Exit)
		s.Pushed(4, 0)
	})
	if !capture.Failed() {
		t.Fatal("Pushed did not fail the test on an error response")
	}
	joined := strings.Join(capture.messagesCopy(), "\n")
	for _, want := range []string{"notify.events", "400", "invalid-argument"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failure output = %q, want it to mention %q", joined, want)
		}
	}
}

// TestFakeSessionPushedAfterExitFailsTest checks that Pushed fails the test after Exit.
func TestFakeSessionPushedAfterExitFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"notifications":[],"wake":false}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "pushed-exit-key")
		s.Exit()
		s.Pushed(0, 0)
	})
	if !capture.Failed() {
		t.Fatal("Pushed after Exit did not fail the test")
	}
}

// TestFakeSessionNotificationsAfterExitFailsTest checks that Notifications fails the test after Exit.
func TestFakeSessionNotificationsAfterExitFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"notifications":[],"wake":false}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "notifications-exit-key")
		s.Exit()
		s.Notifications(0)
	})
	if !capture.Failed() {
		t.Fatal("Notifications after Exit did not fail the test")
	}
}

// TestFakeSessionNotificationsErrorFailsTest checks that an error response to
// notify.events fails the test with the status and error code.
func TestFakeSessionNotificationsErrorFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(`{"type":"urn:devflow:not-registered","title":"Unauthorized","status":401,"detail":"session is not registered"}`), nil
	})
	srv := state.start(t, "")
	capture := sessionTestRunCaptured(t, func(tb testing.TB) {
		s := newFakeSession(tb, srv.URL, "unknown-key")
		tb.Cleanup(s.Exit)
		s.Notifications(0)
	})
	if !capture.Failed() {
		t.Fatal("Notifications did not fail the test on an error response")
	}
	joined := strings.Join(capture.messagesCopy(), "\n")
	if !strings.Contains(joined, "notify.events") || !strings.Contains(joined, "401") || !strings.Contains(joined, "not-registered") {
		t.Errorf("failure output = %q, want notify.events, status 401 and code not-registered", joined)
	}
}

// TestFakeSessionNotificationsMalformedResponseFailsTest checks that
// notify.events responses with missing fields, wrong field types or values,
// null wake or last, or unexpected fields fail the test.
func TestFakeSessionNotificationsMalformedResponseFailsTest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		body   string
		substr string
	}{
		{name: "missing notifications", body: `{"last":61,"more":true,"wake":false}`, substr: "notifications"},
		{name: "empty object", body: `{}`, substr: "notifications"},
		{name: "null notifications", body: `{"notifications":null,"wake":false}`, substr: "notifications"},
		{name: "object notifications", body: `{"notifications":{},"wake":false}`, substr: "notifications"},
		{name: "null notification", body: `{"notifications":[null],"wake":false}`, substr: "null notification"},
		{name: "non-object notification", body: `{"notifications":[1],"wake":false}`, substr: "notifications"},
		{name: "missing wake", body: `{"notifications":[]}`, substr: "wake"},
		{name: "non-boolean wake", body: `{"notifications":[],"wake":"yes"}`, substr: "wake"},
		{name: "null wake", body: `{"notifications":[],"wake":null}`, substr: "wake"},
		{name: "more false", body: `{"notifications":[],"wake":false,"more":false}`, substr: "more"},
		{name: "more without notifications", body: `{"notifications":[],"wake":false,"more":true}`, substr: "more"},
		{name: "last without notifications", body: `{"notifications":[],"wake":false,"last":61}`, substr: "last"},
		{name: "notifications without last", body: `{"notifications":[{}],"wake":false}`, substr: "last"},
		{name: "non-integer last", body: `{"notifications":[{}],"wake":false,"last":"61"}`, substr: "last"},
		{name: "null last", body: `{"notifications":[{}],"wake":false,"last":null}`, substr: "last"},
		{name: "unexpected field", body: `{"notifications":[],"wake":false,"extra":true}`, substr: "extra"},
		{name: "wrong report peers address type", body: `{"notifications":[],"wake":false,"report_peers_address":"yes"}`, substr: "report_peers_address"},
		{name: "unknown notification field", body: `{"notifications":[{"unknown":1}],"wake":false}`, substr: "unknown"},
		{name: "wrong item type", body: `{"notifications":[{"item":"x"}],"wake":false}`, substr: "item"},
		{name: "unknown train field", body: `{"notifications":[{"train":{"target":"main","event_id":1,"extra":2}}],"wake":false}`, substr: "extra"},
		{name: "wrong train type", body: `{"notifications":[{"train":"main"}],"wake":false}`, substr: "train"},
		{name: "wrong segment id type", body: `{"notifications":[{"train":{"target":"main","event_id":1,"segment_id":"7"}}],"wake":false}`, substr: "segment_id"},
		{name: "wrong closed anomalies type", body: `{"notifications":[{"closed_anomalies":"3"}],"wake":false}`, substr: "closed_anomalies"},
		{name: "wrong delayed type", body: `{"notifications":[{"delayed":"yes"}],"wake":false}`, substr: "delayed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &sessionTestMCP{}
			state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return sessionTestText(tc.body), nil
			})
			srv := state.start(t, "")
			capture := sessionTestRunCaptured(t, func(tb testing.TB) {
				s := newFakeSession(tb, srv.URL, "malformed-notify-key")
				tb.Cleanup(s.Exit)
				s.Notifications(0)
			})
			if !capture.Failed() {
				t.Fatalf("Notifications did not fail for response %s", tc.body)
			}
			joined := strings.Join(capture.messagesCopy(), "\n")
			if !strings.Contains(joined, tc.substr) {
				t.Errorf("failure output = %q, want it to mention %q", joined, tc.substr)
			}
		})
	}
}

// TestFakeSessionFailuresStopTests checks that Do and Notifications fail the
// test on errors or after Exit, and Decode fails on an invalid body.
func TestFakeSessionFailuresStopTests(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("test.ok", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"ok":true}`), nil
	})
	state.add("test.problem", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestError(`{"type":"urn:devflow:taken-over","title":"Gone","status":410,"detail":"taken over"}`), nil
	})
	state.add("test.badjson", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`not JSON`), nil
	})
	srv := state.start(t, "")

	t.Run("Do on problem document", func(t *testing.T) {
		capture := sessionTestRunCaptured(t, func(tb testing.TB) {
			s := newFakeSession(tb, srv.URL, "do-key")
			tb.Cleanup(s.Exit)
			s.Do(tb, "test.problem", nil, nil)
		})
		if !capture.Failed() {
			t.Fatal("Do did not fail on a problem document")
		}
		joined := strings.Join(capture.messagesCopy(), "\n")
		if !strings.Contains(joined, "410") || !strings.Contains(joined, "taken-over") {
			t.Errorf("failure output = %q, want status 410 and code taken-over", joined)
		}
	})

	t.Run("Decode invalid body", func(t *testing.T) {
		capture := sessionTestRunCaptured(t, func(tb testing.TB) {
			r := Result{Status: http.StatusOK, Body: json.RawMessage("{")}
			var out struct{}
			r.Decode(tb, &out)
		})
		if !capture.Failed() {
			t.Fatal("Decode did not fail on an invalid body")
		}
	})

	t.Run("Do on undecodable success body", func(t *testing.T) {
		capture := sessionTestRunCaptured(t, func(tb testing.TB) {
			s := newFakeSession(tb, srv.URL, "decode-key")
			tb.Cleanup(s.Exit)
			var out struct{}
			s.Do(tb, "test.badjson", nil, &out)
		})
		if !capture.Failed() {
			t.Fatal("Do did not fail when decoding failed")
		}
	})

	t.Run("Do after Exit", func(t *testing.T) {
		capture := sessionTestRunCaptured(t, func(tb testing.TB) {
			s := newFakeSession(tb, srv.URL, "do-after-key")
			s.Exit()
			s.Do(tb, "test.ok", nil, nil)
		})
		if !capture.Failed() {
			t.Fatal("Do after Exit did not fail the test")
		}
		joined := strings.Join(capture.messagesCopy(), "\n")
		if !strings.Contains(joined, "after Exit") {
			t.Errorf("failure output = %q, want an after Exit failure", joined)
		}
	})

	t.Run("Notifications after Exit", func(t *testing.T) {
		capture := sessionTestRunCaptured(t, func(tb testing.TB) {
			s := newFakeSession(tb, srv.URL, "listen-after-key")
			s.Exit()
			s.Notifications(0)
		})
		if !capture.Failed() {
			t.Fatal("Notifications after Exit did not fail the test")
		}
	})
}

type sessionTestCaptureTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func (c *sessionTestCaptureTB) record(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
	c.messages = append(c.messages, fmt.Sprintf(format, args...))
}

func (c *sessionTestCaptureTB) Error(args ...any) {
	c.record("%s", fmt.Sprint(args...))
}

func (c *sessionTestCaptureTB) Errorf(format string, args ...any) {
	c.record(format, args...)
}

func (c *sessionTestCaptureTB) Fail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
}

func (c *sessionTestCaptureTB) FailNow() {
	c.Fail()
	runtime.Goexit()
}

func (c *sessionTestCaptureTB) Fatal(args ...any) {
	c.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (c *sessionTestCaptureTB) Fatalf(format string, args ...any) {
	c.record(format, args...)
	runtime.Goexit()
}

func (c *sessionTestCaptureTB) Failed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

func (c *sessionTestCaptureTB) Cleanup(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanups = append(c.cleanups, f)
}

func (c *sessionTestCaptureTB) messagesCopy() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.messages...)
}

func sessionTestRunCaptured(t *testing.T, fn func(testing.TB)) *sessionTestCaptureTB {
	t.Helper()
	capture := &sessionTestCaptureTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				capture.record("panic: %v", recovered)
			}
		}()
		fn(capture)
	}()
	select {
	case <-done:
	case <-time.After(sessionTestTimeout):
		t.Fatal("captured operation did not return")
	}
	capture.mu.Lock()
	cleanups := append([]func(){}, capture.cleanups...)
	capture.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
	return capture
}
