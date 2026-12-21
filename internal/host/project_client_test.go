package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

type projectClientCapturedRequest struct {
	Method string
	Path   string
	Host   string
	Header http.Header
	Body   []byte
}

func projectClientServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// TestProjectClientRequest checks the request method, path, body, headers, and the decoded success reply.
func TestProjectClientRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		target     string
		reply      string
		wantName   string
		wantTarget string
		wantKeys   []string
	}{
		{
			name:       "with target",
			target:     "main",
			reply:      `{"name":"owner/repo","target":"main"}`,
			wantName:   "owner/repo",
			wantTarget: "main",
			wantKeys:   []string{"path", "target"},
		},
		{
			name:       "without target",
			target:     "",
			reply:      `{"name":"owner/repo","target":"trunk"}`,
			wantName:   "owner/repo",
			wantTarget: "trunk",
			wantKeys:   []string{"path"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			captured := make(chan projectClientCapturedRequest, 1)
			addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				captured <- projectClientCapturedRequest{
					Method: r.Method,
					Path:   r.URL.Path,
					Host:   r.Host,
					Header: r.Header.Clone(),
					Body:   body,
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.reply)
			})

			name, target, err := addProject(context.Background(), addr, "/work/example", tc.target)
			if err != nil {
				t.Fatalf("addProject() error = %v", err)
			}
			if name != tc.wantName || target != tc.wantTarget {
				t.Errorf("addProject() = (%q, %q), want (%q, %q)", name, target, tc.wantName, tc.wantTarget)
			}

			req := <-captured
			if req.Method != http.MethodPost {
				t.Errorf("method = %q, want %q", req.Method, http.MethodPost)
			}
			if req.Path != "/api/v1/projects" {
				t.Errorf("path = %q, want %q", req.Path, "/api/v1/projects")
			}
			if req.Host != addr {
				t.Errorf("Host = %q, want the configured address %q", req.Host, addr)
			}
			if got := req.Header.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want %q", got, "application/json")
			}
			if _, ok := req.Header["Origin"]; ok {
				t.Errorf("Origin header present: %q", req.Header.Get("Origin"))
			}

			var fields map[string]json.RawMessage
			if err := json.Unmarshal(req.Body, &fields); err != nil {
				t.Fatalf("request body %q is not a JSON object: %v", req.Body, err)
			}
			if len(fields) != len(tc.wantKeys) {
				t.Errorf("request body fields = %v, want keys %v", fields, tc.wantKeys)
			}
			var gotPath string
			if err := json.Unmarshal(fields["path"], &gotPath); err != nil {
				t.Fatalf("path field %q is not a string: %v", fields["path"], err)
			}
			if gotPath != "/work/example" {
				t.Errorf("request path = %q, want %q", gotPath, "/work/example")
			}
			if tc.target == "" {
				if _, ok := fields["target"]; ok {
					t.Errorf("request body has target field %q, want it omitted", fields["target"])
				}
				return
			}
			var gotTarget string
			if err := json.Unmarshal(fields["target"], &gotTarget); err != nil {
				t.Fatalf("target field %q is not a string: %v", fields["target"], err)
			}
			if gotTarget != tc.target {
				t.Errorf("request target = %q, want %q", gotTarget, tc.target)
			}
		})
	}
}

// TestProjectClientWildcardAddress checks the listen-address rewrites and requests made through wildcard addresses.
func TestProjectClientWildcardAddress(t *testing.T) {
	t.Parallel()
	normalizeCases := []struct {
		name    string
		address string
		want    string
	}{
		{"ipv4 wildcard", "0.0.0.0:40700", "127.0.0.1:40700"},
		{"ipv6 wildcard", "[::]:40700", "[::1]:40700"},
		{"ipv4 loopback", "127.0.0.1:40700", "127.0.0.1:40700"},
		{"ipv6 loopback", "[::1]:40700", "[::1]:40700"},
		{"hostname", "localhost:40700", "localhost:40700"},
		{"specific address", "192.168.1.10:40700", "192.168.1.10:40700"},
	}
	for _, tc := range normalizeCases {
		t.Run("normalize/"+tc.name, func(t *testing.T) {
			got, err := normalizeProjectAddress(tc.address)
			if err != nil {
				t.Fatalf("normalizeProjectAddress(%q) error = %v", tc.address, err)
			}
			if got != tc.want {
				t.Errorf("normalizeProjectAddress(%q) = %q, want %q", tc.address, got, tc.want)
			}
		})
	}

	t.Run("dial ipv4 wildcard", func(t *testing.T) {
		t.Parallel()
		addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"owner/repo","target":"main"}`)
		})
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("SplitHostPort(%q) error = %v", addr, err)
		}
		name, target, err := addProject(context.Background(), net.JoinHostPort("0.0.0.0", port), "/work/example", "main")
		if err != nil {
			t.Fatalf("addProject() error = %v", err)
		}
		if name != "owner/repo" || target != "main" {
			t.Errorf("addProject() = (%q, %q), want (%q, %q)", name, target, "owner/repo", "main")
		}
	})

	t.Run("dial ipv6 wildcard", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback is unavailable: %v", err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"owner/repo","target":"main"}`)
		}))
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			t.Fatalf("SplitHostPort(%q) error = %v", ln.Addr().String(), err)
		}
		name, target, err := addProject(context.Background(), net.JoinHostPort("::", port), "/work/example", "main")
		if err != nil {
			t.Fatalf("addProject() error = %v", err)
		}
		if name != "owner/repo" || target != "main" {
			t.Errorf("addProject() = (%q, %q), want (%q, %q)", name, target, "owner/repo", "main")
		}
	})

	t.Run("invalid address", func(t *testing.T) {
		_, _, err := addProject(context.Background(), "127.0.0.1", "/work/example", "main")
		if err == nil {
			t.Fatal("addProject() succeeded, want error")
		}
		if !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("error %q does not contain the address", err)
		}
	})
}

// TestProjectClientFailures checks how problem documents and replies outside the agreed format are reported.
func TestProjectClientFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		status         int
		contentType    string
		body           string
		wantCode       apperr.Code
		wantCodeFound  bool
		wantDetail     string
		wantNotDevflow bool
	}{
		{
			name:          "coded problem document",
			status:        http.StatusBadRequest,
			contentType:   "application/problem+json",
			body:          `{"type":"urn:devflow:invalid-argument","title":"Bad Request","status":400,"detail":"path is not a git repository"}`,
			wantCode:      apperr.InvalidArgument,
			wantCodeFound: true,
			wantDetail:    "path is not a git repository",
		},
		{
			name:          "ordinary forbidden problem document",
			status:        http.StatusForbidden,
			contentType:   "application/problem+json; charset=utf-8",
			body:          `{"type":"about:blank","title":"Forbidden","status":403,"detail":"request has an Origin header"}`,
			wantCodeFound: false,
			wantDetail:    "request has an Origin header",
		},
		{
			name:          "unrecognized problem type",
			status:        http.StatusBadRequest,
			contentType:   "application/problem+json",
			body:          `{"type":"urn:devflow:no-such-code","status":400,"detail":"service returned an unknown error code"}`,
			wantCodeFound: false,
			wantDetail:    "service returned an unknown error code",
		},
		{
			name:          "converged conflict problem document",
			status:        http.StatusConflict,
			contentType:   "Application/Problem+JSON; charset=utf-8",
			body:          `{"type":"urn:devflow:conflict","title":"conflict","status":409,"detail":"target moved"}`,
			wantCode:      apperr.Conflict,
			wantCodeFound: true,
			wantDetail:    "target moved",
		},
		{
			name:           "non-problem error response",
			status:         http.StatusBadGateway,
			contentType:    "text/html; charset=utf-8",
			body:           "<html>bad gateway</html>",
			wantNotDevflow: true,
		},
		{
			name:           "plain text success response",
			status:         http.StatusOK,
			contentType:    "text/plain",
			body:           "OK",
			wantNotDevflow: true,
		},
		{
			name:           "success response missing fields",
			status:         http.StatusOK,
			contentType:    "application/json",
			body:           `{"unexpected":true}`,
			wantNotDevflow: true,
		},
		{
			name:           "success response with empty object",
			status:         http.StatusOK,
			contentType:    "application/json",
			body:           `{}`,
			wantNotDevflow: true,
		},
		{
			name:           "success response with empty name",
			status:         http.StatusOK,
			contentType:    "application/json",
			body:           `{"name":"","target":"main"}`,
			wantNotDevflow: true,
		},
		{
			name:           "success response with empty target",
			status:         http.StatusOK,
			contentType:    "application/json",
			body:           `{"name":"owner/repo","target":""}`,
			wantNotDevflow: true,
		},
		{
			name:           "malformed problem document",
			status:         http.StatusInternalServerError,
			contentType:    "application/problem+json",
			body:           "not json",
			wantNotDevflow: true,
		},
		{
			name:           "empty problem document",
			status:         http.StatusForbidden,
			contentType:    "application/problem+json",
			body:           `{}`,
			wantNotDevflow: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})

			name, target, err := addProject(context.Background(), addr, "/work/example", "main")
			if err == nil {
				t.Fatal("addProject() succeeded, want error")
			}
			if name != "" || target != "" {
				t.Errorf("addProject() = (%q, %q) on error, want empty values", name, target)
			}

			code, ok := apperr.CodeOf(err)
			if ok != tc.wantCodeFound {
				t.Errorf("apperr.CodeOf(%v) found = %v, want %v", err, ok, tc.wantCodeFound)
			}
			if ok && code != tc.wantCode {
				t.Errorf("apperr.CodeOf(%v) = %q, want %q", err, code, tc.wantCode)
			}
			var appErr *apperr.Error
			if errors.As(err, &appErr) != tc.wantCodeFound {
				t.Errorf("errors.As(%v, *apperr.Error) = %v, want %v", err, appErr != nil, tc.wantCodeFound)
			}
			if tc.wantCodeFound && appErr.Detail != tc.wantDetail {
				t.Errorf("appErr.Detail = %q, want %q", appErr.Detail, tc.wantDetail)
			}
			if tc.wantDetail != "" && !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("error %q does not contain detail %q", err, tc.wantDetail)
			}
			if tc.wantNotDevflow {
				if !strings.Contains(err.Error(), "is not the devflow service") {
					t.Errorf("error %q does not say the reply is not from a devflow service", err)
				}
				if !strings.Contains(err.Error(), addr) {
					t.Errorf("error %q does not contain address %q", err, addr)
				}
			}
		})
	}
}

// TestProjectClientConnectionFailure checks the error when no service listens at the address.
func TestProjectClientConnectionFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	addr := ln.Addr().String()
	if closeErr := ln.Close(); closeErr != nil {
		t.Fatalf("listener Close() error = %v", closeErr)
	}

	name, target, err := addProject(context.Background(), addr, "/work/example", "main")
	if err == nil {
		t.Fatal("addProject() succeeded, want error")
	}
	if name != "" || target != "" {
		t.Errorf("addProject() = (%q, %q) on error, want empty values", name, target)
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
	}
	for _, want := range []string{addr, "is not running"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// TestProjectClientNoProxyAndTimeouts checks that a normal addProject call
// builds a client with the documented connect and request timeouts and no proxy.
func TestProjectClientNoProxyAndTimeouts(t *testing.T) {
	original := projectHTTPClient
	var gotConnect, gotRequest time.Duration
	var client *http.Client
	projectHTTPClient = func(connectTimeout, requestTimeout time.Duration) *http.Client {
		gotConnect = connectTimeout
		gotRequest = requestTimeout
		client = newProjectClientWithTimeouts(connectTimeout, requestTimeout)
		return client
	}
	t.Cleanup(func() { projectHTTPClient = original })

	addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"owner/repo","target":"main"}`)
	})
	if _, _, err := addProject(context.Background(), addr, "/work/example", "main"); err != nil {
		t.Fatalf("addProject() error = %v", err)
	}
	if gotConnect != 5*time.Second {
		t.Errorf("addProject connect timeout = %s, want 5s", gotConnect)
	}
	if gotRequest != 2*time.Minute {
		t.Errorf("addProject request timeout = %s, want 2m", gotRequest)
	}
	if client == nil {
		t.Fatal("addProject did not build an HTTP client")
	}
	defer client.CloseIdleConnections()
	if client.Timeout != 2*time.Minute {
		t.Errorf("client.Timeout = %s, want 2m", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", client.Transport)
	}
	if transport.Proxy != nil {
		t.Error("transport.Proxy is set, want no proxy from the environment")
	}
}

func projectClientRawServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return ln.Addr().String()
}

func projectClientReadRequest(conn net.Conn) {
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
}

// TestProjectClientFailurePhases checks that non-HTTP replies and disconnects after the request are distinguished from a service that is not running.
func TestProjectClientFailurePhases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		serve func(net.Conn)
		wants []string
	}{
		{
			name: "non-http response",
			serve: func(conn net.Conn) {
				_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n"))
			},
			wants: []string{"is not the devflow service"},
		},
		{
			name: "eof after request",
			serve: func(conn net.Conn) {
				projectClientReadRequest(conn)
			},
			wants: []string{"disconnected", "registration result is unknown"},
		},
		{
			name: "reset after request",
			serve: func(conn net.Conn) {
				projectClientReadRequest(conn)
				if tcp, ok := conn.(*net.TCPConn); ok {
					_ = tcp.SetLinger(0)
				}
			},
			wants: []string{"disconnected", "registration result is unknown"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := projectClientRawServer(t, tc.serve)
			name, target, err := addProject(context.Background(), addr, "/work/example", "main")
			if err == nil {
				t.Fatalf("addProject() succeeded, want error")
			}
			if name != "" || target != "" {
				t.Errorf("addProject() = (%q, %q) on error, want empty values", name, target)
			}
			message := err.Error()
			if !strings.Contains(message, addr) {
				t.Errorf("error %q does not contain address %q", message, addr)
			}
			if strings.Contains(message, "is not running") {
				t.Errorf("error %q says the service is not running", message)
			}
			for _, want := range tc.wants {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not contain %q", message, want)
				}
			}
		})
	}
}

// TestProjectClientNoRedirect checks that a redirect is answered as a reply not from a devflow service and is never followed.
func TestProjectClientNoRedirect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"name":"owner/repo","target":"main"}`)
			}))
			t.Cleanup(target.Close)
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL+"/steal")
				w.WriteHeader(status)
			}))
			t.Cleanup(first.Close)
			addr := first.Listener.Addr().String()

			name, targetBranch, err := addProject(context.Background(), addr, "/work/example", "main")
			if err == nil {
				t.Fatalf("addProject() = (%q, %q), want error", name, targetBranch)
			}
			if hits.Load() != 0 {
				t.Errorf("redirect target received %d requests, want none", hits.Load())
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
			}
			message := err.Error()
			if !strings.Contains(message, addr) {
				t.Errorf("error %q does not contain address %q", message, addr)
			}
			if !strings.Contains(message, "is not the devflow service") {
				t.Errorf("error %q does not say the reply is not from a devflow service", message)
			}
		})
	}
}

// TestProjectClientProblemDocumentMessages checks the address prefix and wording of problem documents without a devflow code.
func TestProjectClientProblemDocumentMessages(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		wants  []string
		forbid []string
	}{
		{
			name:   "not found without code",
			status: http.StatusNotFound,
			body:   `{"type":"about:blank","title":"Not Found","status":404}`,
			wants:  []string{"may not be the devflow service", "Not Found"},
		},
		{
			name:   "method not allowed without code",
			status: http.StatusMethodNotAllowed,
			body:   `{"type":"about:blank","title":"Method Not Allowed","status":405,"detail":"request method not supported"}`,
			wants:  []string{"may not be the devflow service", "request method not supported"},
		},
		{
			name:   "forbidden keeps detail",
			status: http.StatusForbidden,
			body:   `{"type":"about:blank","title":"Forbidden","status":403,"detail":"request has an Origin header"}`,
			wants:  []string{"request has an Origin header"},
			forbid: []string{"may not be the devflow service"},
		},
		{
			name:   "english detail",
			status: http.StatusRequestEntityTooLarge,
			body:   `{"type":"about:blank","title":"Payload Too Large","status":413,"detail":"request body too large"}`,
			wants:  []string{"request body too large"},
			forbid: []string{"may not be the devflow service"},
		},
		{
			name:   "not found outside devflow namespace",
			status: http.StatusNotFound,
			body:   `{"type":"urn:other:not-found","title":"Not Found","status":404,"detail":"no such route"}`,
			wants:  []string{"may not be the devflow service", "no such route"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, _, err := addProject(context.Background(), addr, "/work/example", "main")
			if err == nil {
				t.Fatal("addProject() succeeded, want error")
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
			}
			message := err.Error()
			if !strings.HasPrefix(message, addr) {
				t.Errorf("error %q does not start with address %q", message, addr)
			}
			for _, want := range tc.wants {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not contain %q", message, want)
				}
			}
			for _, forbidden := range tc.forbid {
				if strings.Contains(message, forbidden) {
					t.Errorf("error %q contains forbidden %q", message, forbidden)
				}
			}
		})
	}
}

// TestProjectClientRequestTimeout checks that a reply that never arrives reports a timeout containing the address.
func TestProjectClientRequestTimeout(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	addr := srv.Listener.Addr().String()

	start := time.Now()
	name, target, err := addProjectWithTimeouts(context.Background(), addr, "/work/example", "main", 2*time.Second, 200*time.Millisecond)
	if err == nil {
		t.Fatalf("addProject() = (%q, %q), want timeout error", name, target)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("addProject() took %s, want a short request timeout", elapsed)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the request")
	}
	message := err.Error()
	if !strings.Contains(message, addr) {
		t.Errorf("error %q does not contain address %q", message, addr)
	}
	if !strings.Contains(message, "timed out") {
		t.Errorf("error %q does not report a timeout", message)
	}
	if strings.Contains(message, "is not running") {
		t.Errorf("error %q says the service is not running", message)
	}
}

func projectTestBlockedDialAddress(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if bindErr := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); bindErr != nil {
		t.Fatalf("bind: %v", bindErr)
	}
	if listenErr := syscall.Listen(fd, 1); listenErr != nil {
		t.Fatalf("listen: %v", listenErr)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("getsockname: %v", err)
	}
	sockaddr, ok := name.(*syscall.SockaddrInet4)
	if !ok {
		t.Fatalf("getsockname returned %T, want *syscall.SockaddrInet4", name)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(sockaddr.Port))
	var filled []net.Conn
	t.Cleanup(func() {
		for _, conn := range filled {
			_ = conn.Close()
		}
	})
	full := false
	for i := 0; i < 32; i++ {
		conn, dialErr := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if dialErr != nil {
			var netErr net.Error
			if !errors.As(dialErr, &netErr) || !netErr.Timeout() {
				t.Fatalf("filling dial error = %v, want timeout", dialErr)
			}
			full = true
			break
		}
		filled = append(filled, conn)
	}
	if !full {
		t.Fatal("could not fill the listen backlog")
	}
	return addr
}

// TestProjectClientDialContextBounded checks that the transport's own DialContext honors the injected connect timeout.
func TestProjectClientDialContextBounded(t *testing.T) {
	t.Parallel()
	addr := projectTestBlockedDialAddress(t)
	client := newProjectClientWithTimeouts(100*time.Millisecond, 5*time.Second)
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", client.Transport)
	}
	if transport.DialContext == nil {
		t.Fatal("transport.DialContext is nil, want the bounded dialer")
	}
	start := time.Now()
	result := make(chan error, 1)
	go func() {
		_, err := transport.DialContext(context.Background(), "tcp", addr)
		result <- err
	}()
	select {
	case err := <-result:
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("dial succeeded, want timeout")
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Errorf("dial error = %v, want timeout", err)
		}
		if elapsed > time.Second {
			t.Errorf("dial took %s, want bounded near 100ms", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Transport.DialContext did not honor the injected connect timeout")
	}
}

// TestProjectClientContextCancel checks that a canceled context returns promptly with context.Canceled.
func TestProjectClientContextCancel(t *testing.T) {
	t.Run("canceled before call", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		name, target, err := addProject(ctx, "127.0.0.1:1", "/work/example", "main")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("addProject() error = %v, want context.Canceled", err)
		}
		if name != "" || target != "" {
			t.Errorf("addProject() = (%q, %q) on error, want empty values", name, target)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("addProject() took %s after cancellation", elapsed)
		}
	})

	t.Run("canceled in flight", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		ctx, cancel := context.WithCancel(context.Background())
		defer func() {
			cancel()
			close(release)
			srv.Close()
		}()

		result := make(chan error, 1)
		go func() {
			_, _, err := addProject(ctx, srv.Listener.Addr().String(), "/work/example", "main")
			result <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server did not receive the request")
		}
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("addProject() error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("addProject() did not return promptly after context cancellation")
		}
	})
}
