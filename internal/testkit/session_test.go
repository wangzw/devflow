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
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const sessionTestTimeout = 10 * time.Second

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

func (s *sessionTestMCP) start(t testing.TB, addr string) *httptest.Server {
	t.Helper()
	s.mu.Lock()
	adds := append([]func(*mcp.Server){}, s.tools...)
	s.mu.Unlock()

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(&mcp.Implementation{Name: "fake-devflow", Version: "1"}, nil)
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
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	srv := httptest.NewUnstartedServer(root)
	if addr != "" {
		_ = srv.Listener.Close()
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("testkit test: listen on %s: %v", addr, err)
			return nil
		}
		srv.Listener = ln
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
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
	const problem = `{"type":"urn:devflow:taken-over","title":"Conflict","status":409,"detail":"taken over"}`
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
		if r.Status != http.StatusConflict || r.Code != "taken-over" || r.Err != nil {
			t.Fatalf("Call = status %d code %q err %v, want 409 taken-over", r.Status, r.Code, r.Err)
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
		port := Port(t)
		refused := Connect(t, fmt.Sprintf("http://127.0.0.1:%d", port), "refused-key")
		t.Cleanup(refused.Exit)
		r := sessionTestCallWithin(t, refused, "test.ok", nil)
		if r.Status != 0 || r.Code != "" || r.Body != nil {
			t.Fatalf("Call = status %d code %q body %s, want status 0 with no code or body", r.Status, r.Code, r.Body)
		}
		if r.Err == nil || !errors.Is(r.Err, syscall.ECONNREFUSED) {
			t.Fatalf("Err = %v, want a connection refused error", r.Err)
		}
	})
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

// TestFakeSessionCallTimeout checks that Call returns an error within a fixed
// limit when the service does not answer, both during the handshake and while
// a tool call is pending, and that a timed-out tool is not called twice.
func TestFakeSessionCallTimeout(t *testing.T) {
	t.Parallel()

	t.Run("handshake", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(srv.Close)
		s := Connect(t, srv.URL, "timeout-handshake-key")
		t.Cleanup(s.Exit)
		t.Cleanup(func() { close(release) })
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

// TestFakeSessionReconnectsAfterRestart checks that the same FakeSession calls
// the service before and after it restarts on the same port, including after a
// call while the service is down.
func TestFakeSessionReconnectsAfterRestart(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("test.ping", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return sessionTestText(`{"pong":true}`), nil
	})
	addr := fmt.Sprintf("127.0.0.1:%d", Port(t))
	first := state.start(t, addr)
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
	addr := fmt.Sprintf("127.0.0.1:%d", Port(t))
	firstServer := first.start(t, addr)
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
	addr := fmt.Sprintf("127.0.0.1:%d", Port(t))
	firstServer := first.start(t, addr)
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

// TestFakeSessionNotifications checks notify.list decoding for empty and
// non-empty responses and that after is omitted when zero.
func TestFakeSessionNotifications(t *testing.T) {
	t.Parallel()
	const fullResponse = `{"notifications":[{"number":61,"at":"2026-12-16T15:02:10+08:00","project":"example/app","event":"unit-landed","item":{"id":12,"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"text":"Unit 12 landed","recipients":["engineer-1"],"anomalies":[4,5]}],"last":61,"more":true}`
	state := &sessionTestMCP{}
	seen := make(chan map[string]json.RawMessage, 4)
	state.add("notify.list", map[string]any{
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
			return sessionTestText(`{"notifications":[]}`), nil
		}
		var after int64
		if err := json.Unmarshal(rawAfter, &after); err != nil {
			return sessionTestError(err.Error()), nil
		}
		if after == 55 {
			return sessionTestText(fullResponse), nil
		}
		return sessionTestText(`{"notifications":[]}`), nil
	})
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "notify-key")
	t.Cleanup(s.Exit)

	empty := s.Notifications(0)
	if len(empty.Notifications) != 0 || empty.Last != 0 || empty.More {
		t.Fatalf("Notifications(0) = %+v, want empty list, last 0, more false", empty)
	}
	select {
	case args := <-seen:
		if _, ok := args["after"]; ok {
			t.Errorf("Notifications(0) sent after argument %s, want it omitted", args["after"])
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("notify.list handler was not called for after 0")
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
		t.Fatal("notify.list handler was not called for after 55")
	}
	if list.Last != 61 || !list.More || len(list.Notifications) != 1 {
		t.Fatalf("Notifications(55) = %+v, want last 61, more true and one notification", list)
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
}

// TestFakeSessionNotificationsErrorFailsTest checks that an error response to
// notify.list fails the test with the status and error code.
func TestFakeSessionNotificationsErrorFailsTest(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{}
	state.add("notify.list", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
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
	if !strings.Contains(joined, "401") || !strings.Contains(joined, "not-registered") {
		t.Errorf("failure output = %q, want status 401 and code not-registered", joined)
	}
}

// TestFakeSessionNotificationsMalformedResponseFailsTest checks that a
// notify.list response without an array notifications field fails the test.
func TestFakeSessionNotificationsMalformedResponseFailsTest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "missing notifications", body: `{"last":61,"more":true}`},
		{name: "empty object", body: `{}`},
		{name: "null notifications", body: `{"notifications":null}`},
		{name: "object notifications", body: `{"notifications":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &sessionTestMCP{}
			state.add("notify.list", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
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
			if !strings.Contains(joined, "notifications") {
				t.Errorf("failure output = %q, want it to mention notifications", joined)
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
		return sessionTestError(`{"type":"urn:devflow:taken-over","title":"Conflict","status":409,"detail":"taken over"}`), nil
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
		if !strings.Contains(joined, "409") || !strings.Contains(joined, "taken-over") {
			t.Errorf("failure output = %q, want status 409 and code taken-over", joined)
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
