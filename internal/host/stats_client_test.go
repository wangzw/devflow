package host

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

const statsClientSuccessBody = "{\n  \"z\": 1,\n  \"project\": \"acme/repo\",\n  \"from\": \"2026-12-01\",\n  \"to\": \"2026-12-07\",\n  \"note\": \"<raw>&\",\n  \"a\": [3, 2, 1]\n}\n"

type statsClientCapturedRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Query         url.Values
	Host          string
	Header        http.Header
	Body          []byte
	ContentLength int64
}

func statsClientCapturingServer(t *testing.T, body []byte) (string, <-chan statsClientCapturedRequest) {
	t.Helper()
	captured := make(chan statsClientCapturedRequest, 1)
	addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
		requestBody, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		captured <- statsClientCapturedRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			RawQuery:      r.URL.RawQuery,
			Query:         r.URL.Query(),
			Host:          r.Host,
			Header:        r.Header.Clone(),
			Body:          requestBody,
			ContentLength: r.ContentLength,
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	return addr, captured
}

// TestStatsClientRequests checks the method, path, query encoding, absent session
// and Origin headers, empty body, and verbatim 200 reply for both endpoints.
func TestStatsClientRequests(t *testing.T) {
	t.Parallel()
	type statsGetter func(context.Context, string, string, string, string) ([]byte, error)
	cases := []struct {
		name      string
		get       statsGetter
		project   string
		from      string
		to        string
		wantPath  string
		wantQuery string
	}{
		{
			name:      "stats defaults",
			get:       getStats,
			project:   "acme/repo",
			wantPath:  "/api/v1/stats",
			wantQuery: "project=acme%2Frepo",
		},
		{
			name:      "stats special project and dates",
			get:       getStats,
			project:   "acme/my repo & stats?#+",
			from:      "2026-12-01",
			to:        "2026-12-07",
			wantPath:  "/api/v1/stats",
			wantQuery: "from=2026-12-01&project=acme%2Fmy+repo+%26+stats%3F%23%2B&to=2026-12-07",
		},
		{
			name:      "stats from only",
			get:       getStats,
			project:   "acme/repo",
			from:      "2026-12-01",
			wantPath:  "/api/v1/stats",
			wantQuery: "from=2026-12-01&project=acme%2Frepo",
		},
		{
			name:      "stats to only",
			get:       getStats,
			project:   "acme/repo",
			to:        "2026-12-07",
			wantPath:  "/api/v1/stats",
			wantQuery: "project=acme%2Frepo&to=2026-12-07",
		},
		{
			name:      "origins defaults",
			get:       getStatsOrigins,
			project:   "acme/repo",
			wantPath:  "/api/v1/stats/origins",
			wantQuery: "project=acme%2Frepo",
		},
		{
			name:      "origins special project and dates",
			get:       getStatsOrigins,
			project:   "acme/my repo & stats?#+",
			from:      "2026-12-01",
			to:        "2026-12-07",
			wantPath:  "/api/v1/stats/origins",
			wantQuery: "from=2026-12-01&project=acme%2Fmy+repo+%26+stats%3F%23%2B&to=2026-12-07",
		},
		{
			name:      "origins from and to encoded",
			get:       getStatsOrigins,
			project:   "acme/repo",
			from:      "2026-12-01 00:00",
			to:        "2026-12-07+08:00",
			wantPath:  "/api/v1/stats/origins",
			wantQuery: "from=2026-12-01+00%3A00&project=acme%2Frepo&to=2026-12-07%2B08%3A00",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr, captured := statsClientCapturingServer(t, []byte(statsClientSuccessBody))
			got, err := tc.get(context.Background(), addr, tc.project, tc.from, tc.to)
			if err != nil {
				t.Fatalf("get error = %v", err)
			}
			if string(got) != statsClientSuccessBody {
				t.Errorf("body = %q, want verbatim %q", got, statsClientSuccessBody)
			}

			req := <-captured
			if req.Method != http.MethodGet {
				t.Errorf("method = %q, want %q", req.Method, http.MethodGet)
			}
			if req.Path != tc.wantPath {
				t.Errorf("path = %q, want %q", req.Path, tc.wantPath)
			}
			if req.RawQuery != tc.wantQuery {
				t.Errorf("raw query = %q, want %q", req.RawQuery, tc.wantQuery)
			}
			wantQuery := url.Values{}
			wantQuery.Set("project", tc.project)
			if tc.from != "" {
				wantQuery.Set("from", tc.from)
			}
			if tc.to != "" {
				wantQuery.Set("to", tc.to)
			}
			if !reflect.DeepEqual(req.Query, wantQuery) {
				t.Errorf("query = %v, want %v", req.Query, wantQuery)
			}
			if got := req.Query.Get("project"); got != tc.project {
				t.Errorf("project = %q, want %q", got, tc.project)
			}
			if _, ok := req.Query["from"]; ok != (tc.from != "") {
				t.Errorf("from present = %v, want %v", ok, tc.from != "")
			}
			if _, ok := req.Query["to"]; ok != (tc.to != "") {
				t.Errorf("to present = %v, want %v", ok, tc.to != "")
			}
			if req.Host != addr {
				t.Errorf("Host = %q, want configured address %q", req.Host, addr)
			}
			if _, ok := req.Header["Devflow-Session"]; ok {
				t.Errorf("Devflow-Session header present: %q", req.Header.Get("Devflow-Session"))
			}
			if _, ok := req.Header["Origin"]; ok {
				t.Errorf("Origin header present: %q", req.Header.Get("Origin"))
			}
			if len(req.Body) != 0 {
				t.Errorf("request body = %q, want empty", req.Body)
			}
			if req.ContentLength != 0 {
				t.Errorf("request Content-Length = %d, want 0", req.ContentLength)
			}
		})
	}
}

// TestStatsClientWildcardAddress checks wildcard listen addresses are dialed
// through loopback and an invalid address is rejected with its configured value.
func TestStatsClientWildcardAddress(t *testing.T) {
	t.Parallel()

	t.Run("ipv4 wildcard", func(t *testing.T) {
		t.Parallel()
		addr, captured := statsClientCapturingServer(t, []byte(statsClientSuccessBody))
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("SplitHostPort(%q) error = %v", addr, err)
		}
		got, err := getStats(context.Background(), net.JoinHostPort("0.0.0.0", port), "acme/repo", "", "")
		if err != nil {
			t.Fatalf("getStats() error = %v", err)
		}
		if string(got) != statsClientSuccessBody {
			t.Errorf("body = %q, want %q", got, statsClientSuccessBody)
		}
		req := <-captured
		if req.Host != addr {
			t.Errorf("Host = %q, want dialed address %q", req.Host, addr)
		}
	})

	t.Run("ipv6 wildcard", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback is unavailable: %v", err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, statsClientSuccessBody)
		}))
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			t.Fatalf("SplitHostPort(%q) error = %v", ln.Addr().String(), err)
		}
		got, err := getStatsOrigins(context.Background(), net.JoinHostPort("::", port), "acme/repo", "", "")
		if err != nil {
			t.Fatalf("getStatsOrigins() error = %v", err)
		}
		if string(got) != statsClientSuccessBody {
			t.Errorf("body = %q, want %q", got, statsClientSuccessBody)
		}
	})

	t.Run("invalid address", func(t *testing.T) {
		t.Parallel()
		got, err := getStats(context.Background(), "127.0.0.1", "acme/repo", "", "")
		if err == nil {
			t.Fatalf("getStats() = %q, want error", got)
		}
		if len(got) != 0 {
			t.Errorf("getStats() body = %q on error, want empty", got)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
		}
		if !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("error %q does not contain the configured address", err)
		}
	})
}

// TestStatsClientProblemDocuments checks that known devflow problem codes return
// apperr errors carrying the code and detail on both endpoints.
func TestStatsClientProblemDocuments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		code   apperr.Code
		detail string
	}{
		{
			name:   "invalid argument",
			status: http.StatusBadRequest,
			body:   `{"type":"urn:devflow:invalid-argument","title":"Bad Request","status":400,"detail":"from is later than to"}`,
			code:   apperr.InvalidArgument,
			detail: "from is later than to",
		},
		{
			name:   "unknown project",
			status: http.StatusNotFound,
			body:   `{"type":"urn:devflow:unknown-project","title":"Not Found","status":404,"detail":"project acme/missing is not registered"}`,
			code:   apperr.UnknownProject,
			detail: "project acme/missing is not registered",
		},
		{
			name:   "stopping",
			status: http.StatusServiceUnavailable,
			body:   `{"type":"urn:devflow:stopping","title":"Service Unavailable","status":503,"detail":"the service is stopping"}`,
			code:   apperr.Stopping,
			detail: "the service is stopping",
		},
		{
			name:   "not found",
			status: http.StatusNotFound,
			body:   `{"type":"urn:devflow:not-found","title":"Not Found","status":404,"detail":"no such target"}`,
			code:   apperr.NotFound,
			detail: "no such target",
		},
		{
			name:   "cursor expired",
			status: http.StatusGone,
			body:   `{"type":"urn:devflow:cursor-expired","title":"cursor expired","status":410,"detail":"cursor is too old"}`,
			code:   apperr.CursorExpired,
			detail: "cursor is too old",
		},
	}
	getters := []struct {
		name string
		get  func(context.Context, string, string, string, string) ([]byte, error)
	}{
		{"stats", getStats},
		{"origins", getStatsOrigins},
	}
	for _, tc := range cases {
		for _, getter := range getters {
			t.Run(tc.name+"/"+getter.name, func(t *testing.T) {
				t.Parallel()
				addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				})
				got, err := getter.get(context.Background(), addr, "acme/repo", "", "")
				if err == nil {
					t.Fatalf("%s() = %q, want error", getter.name, got)
				}
				if len(got) != 0 {
					t.Errorf("%s() body = %q on error, want empty", getter.name, got)
				}
				var appErr *apperr.Error
				if !errors.As(err, &appErr) {
					t.Fatalf("error %v is not *apperr.Error", err)
				}
				if appErr.Code != tc.code {
					t.Errorf("Code = %q, want %q", appErr.Code, tc.code)
				}
				if appErr.Detail != tc.detail {
					t.Errorf("Detail = %q, want %q", appErr.Detail, tc.detail)
				}
				if code, ok := apperr.CodeOf(err); !ok || code != tc.code {
					t.Errorf("apperr.CodeOf(%v) = (%q, %v), want (%q, true)", err, code, ok, tc.code)
				}
			})
		}
	}
}

// TestStatsClientFailureReplies checks how problem documents without devflow codes,
// empty replies, non-JSON bodies, non-200 statuses, and non-devflow servers are reported.
func TestStatsClientFailureReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		status           int
		contentType      string
		body             string
		wants            []string
		forbidNotDevflow bool
	}{
		{
			name:             "ordinary 403 problem document",
			status:           http.StatusForbidden,
			contentType:      "application/problem+json; charset=utf-8",
			body:             `{"type":"about:blank","title":"Forbidden","status":403,"detail":"request has an Origin header"}`,
			wants:            []string{"403", "request has an Origin header"},
			forbidNotDevflow: true,
		},
		{
			name:             "unknown error code",
			status:           http.StatusBadRequest,
			contentType:      "application/problem+json",
			body:             `{"type":"urn:devflow:no-such-code","status":400,"detail":"service returned an unknown error code"}`,
			wants:            []string{"400", "service returned an unknown error code"},
			forbidNotDevflow: true,
		},
		{
			name:        "non-json problem response",
			status:      http.StatusInternalServerError,
			contentType: "application/problem+json",
			body:        "not json",
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "empty problem document",
			status:      http.StatusForbidden,
			contentType: "application/problem+json",
			body:        `{}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "empty success response",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        "",
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "non-json success response",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        "not json",
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "json non-object success response",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `[1,2,3]`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "empty json object success response",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "success response missing project",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"from":"2026-12-01","to":"2026-12-07"}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "success response missing from date",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"project":"acme/repo","to":"2026-12-07"}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "success response missing to date",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"project":"acme/repo","from":"2026-12-01"}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "non-200 status",
			status:      http.StatusCreated,
			contentType: "application/json",
			body:        `{"project":"acme/repo"}`,
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "non-devflow html response",
			status:      http.StatusBadGateway,
			contentType: "text/html; charset=utf-8",
			body:        "<html>bad gateway</html>",
			wants:       []string{"is not the devflow service"},
		},
		{
			name:        "unknown json error response",
			status:      http.StatusInternalServerError,
			contentType: "application/json",
			body:        `{"error":"boom"}`,
			wants:       []string{"is not the devflow service"},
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
			got, err := getStats(context.Background(), addr, "acme/repo", "", "")
			if err == nil {
				t.Fatalf("getStats() = %q, want error", got)
			}
			if len(got) != 0 {
				t.Errorf("getStats() body = %q on error, want empty", got)
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
			}
			message := err.Error()
			if !strings.Contains(message, addr) {
				t.Errorf("error %q does not contain address %q", message, addr)
			}
			for _, want := range tc.wants {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not contain %q", message, want)
				}
			}
			if tc.forbidNotDevflow && strings.Contains(message, "is not the devflow service") {
				t.Errorf("error %q unexpectedly says the reply is not from a devflow service", message)
			}
		})
	}
}

// TestStatsClientConnectionFailure checks that a refused connection reports the
// configured address and that the service is not running, including both the
// configured and dialed addresses for wildcard listeners.
func TestStatsClientConnectionFailure(t *testing.T) {
	closedAddress := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen() error = %v", err)
		}
		addr := ln.Addr().String()
		if closeErr := ln.Close(); closeErr != nil {
			t.Fatalf("listener Close() error = %v", closeErr)
		}
		return addr
	}

	t.Run("specific address", func(t *testing.T) {
		addr := closedAddress(t)
		got, err := getStats(context.Background(), addr, "acme/repo", "", "")
		if err == nil {
			t.Fatalf("getStats() = %q, want error", got)
		}
		if len(got) != 0 {
			t.Errorf("getStats() body = %q on error, want empty", got)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
		}
		for _, want := range []string{addr, "not running"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("ipv4 wildcard", func(t *testing.T) {
		dialAddr := closedAddress(t)
		_, port, err := net.SplitHostPort(dialAddr)
		if err != nil {
			t.Fatalf("SplitHostPort(%q) error = %v", dialAddr, err)
		}
		configured := net.JoinHostPort("0.0.0.0", port)
		got, err := getStatsOrigins(context.Background(), configured, "acme/repo", "", "")
		if err == nil {
			t.Fatalf("getStatsOrigins() = %q, want error", got)
		}
		if len(got) != 0 {
			t.Errorf("getStatsOrigins() body = %q on error, want empty", got)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
		}
		for _, want := range []string{configured, dialAddr, "not running"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})
}

// TestStatsClientTimeout checks that a reply that never arrives reports a timeout containing the address.
func TestStatsClientTimeout(t *testing.T) {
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
	got, err := getStatsWithTimeouts(context.Background(), addr, "acme/repo", "", "", 2*time.Second, 200*time.Millisecond)
	if err == nil {
		t.Fatalf("getStatsWithTimeouts() = %q, want timeout error", got)
	}
	if len(got) != 0 {
		t.Errorf("getStatsWithTimeouts() body = %q on error, want empty", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("getStatsWithTimeouts() took %s, want a short request timeout", elapsed)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the request")
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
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

// TestStatsClientReadFailure checks that a reply cut off mid-body is reported as a disconnect with the address.
func TestStatsClientReadFailure(t *testing.T) {
	t.Parallel()
	addr := projectClientRawServer(t, func(conn net.Conn) {
		projectClientReadRequest(conn)
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"project\":"))
	})
	got, err := getStats(context.Background(), addr, "acme/repo", "", "")
	if err == nil {
		t.Fatalf("getStats() = %q, want error", got)
	}
	if len(got) != 0 {
		t.Errorf("getStats() body = %q on error, want empty", got)
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
	}
	message := err.Error()
	if !strings.Contains(message, addr) {
		t.Errorf("error %q does not contain address %q", message, addr)
	}
	if !strings.Contains(message, "disconnected") {
		t.Errorf("error %q does not report a disconnect", message)
	}
	if strings.Contains(message, "is not running") {
		t.Errorf("error %q says the service is not running", message)
	}
}

// TestStatsClientTransportFailures checks that non-HTTP replies and connections
// closed before a response are distinguished from a service that is not running.
func TestStatsClientTransportFailures(t *testing.T) {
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
			name: "eof before response",
			serve: func(conn net.Conn) {
				projectClientReadRequest(conn)
			},
			wants: []string{"disconnected"},
		},
		{
			name: "reset before response",
			serve: func(conn net.Conn) {
				projectClientReadRequest(conn)
				if tcp, ok := conn.(*net.TCPConn); ok {
					_ = tcp.SetLinger(0)
				}
			},
			wants: []string{"disconnected"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := projectClientRawServer(t, tc.serve)
			got, err := getStats(context.Background(), addr, "acme/repo", "", "")
			if err == nil {
				t.Fatalf("getStats() = %q, want error", got)
			}
			if len(got) != 0 {
				t.Errorf("getStats() body = %q on error, want empty", got)
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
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

// TestStatsClientContextCancel checks that cancellation before and during a call
// returns promptly with context.Canceled and the address, and that a context
// deadline is reported as a timeout.
func TestStatsClientContextCancel(t *testing.T) {
	t.Run("canceled before call", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		got, err := getStats(ctx, "127.0.0.1:1", "acme/repo", "", "")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("getStats() error = %v, want context.Canceled", err)
		}
		if len(got) != 0 {
			t.Errorf("getStats() body = %q on error, want empty", got)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
		}
		message := err.Error()
		if !strings.Contains(message, "127.0.0.1:1") {
			t.Errorf("error %q does not contain address", message)
		}
		if strings.Contains(message, "is not running") {
			t.Errorf("error %q says the service is not running", message)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("getStats() took %s after cancellation", elapsed)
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
		addr := srv.Listener.Addr().String()

		result := make(chan error, 1)
		go func() {
			_, err := getStats(ctx, addr, "acme/repo", "", "")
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
				t.Fatalf("getStats() error = %v, want context.Canceled", err)
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
			}
			if !strings.Contains(err.Error(), addr) {
				t.Errorf("error %q does not contain address %q", err, addr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("getStats() did not return promptly after context cancellation")
		}
	})

	t.Run("deadline in flight", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()
		addr := srv.Listener.Addr().String()
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()

		result := make(chan error, 1)
		go func() {
			_, err := getStats(ctx, addr, "acme/repo", "", "")
			result <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server did not receive the request")
		}
		select {
		case err := <-result:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("getStats() error = %v, want context.DeadlineExceeded", err)
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("apperr.CodeOf(%v) = %q, want no code", err, code)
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
		case <-time.After(2 * time.Second):
			t.Fatal("getStats() did not return promptly after the context deadline")
		}
	})
}

// TestStatsClientNoRedirect checks that redirects are answered as non-devflow replies and never followed.
func TestStatsClientNoRedirect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			var stealHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/steal" {
					stealHits.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, statsClientSuccessBody)
			}))
			t.Cleanup(target.Close)
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL+"/steal")
				w.WriteHeader(status)
			}))
			t.Cleanup(first.Close)
			addr := first.Listener.Addr().String()

			got, err := getStats(context.Background(), addr, "acme/repo", "", "")
			if err == nil {
				t.Fatalf("getStats() = %q, want error", got)
			}
			if len(got) != 0 {
				t.Errorf("getStats() body = %q on error, want empty", got)
			}
			if stealHits.Load() != 0 {
				t.Errorf("redirect target received %d /steal requests, want none", stealHits.Load())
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

// TestStatsClientClientSettings checks that getStats uses the project add timeouts and no proxy.
func TestStatsClientClientSettings(t *testing.T) {
	original := statsHTTPClient
	var gotConnect, gotRequest time.Duration
	var client *http.Client
	statsHTTPClient = func(connectTimeout, requestTimeout time.Duration) *http.Client {
		gotConnect = connectTimeout
		gotRequest = requestTimeout
		client = newProjectClientWithTimeouts(connectTimeout, requestTimeout)
		return client
	}
	t.Cleanup(func() { statsHTTPClient = original })

	addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, statsClientSuccessBody)
	})
	if _, err := getStats(context.Background(), addr, "acme/repo", "", ""); err != nil {
		t.Fatalf("getStats() error = %v", err)
	}
	if gotConnect != 5*time.Second {
		t.Errorf("connect timeout = %s, want 5s", gotConnect)
	}
	if gotRequest != 2*time.Minute {
		t.Errorf("request timeout = %s, want 2m", gotRequest)
	}
	if client == nil {
		t.Fatal("getStats did not build an HTTP client")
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

// TestStatsClientIgnoresProxyEnvironment checks that proxy environment variables
// are not used and the request goes directly to the configured address.
func TestStatsClientIgnoresProxyEnvironment(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "proxy should not be used", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	original := statsHTTPClient
	var client *http.Client
	statsHTTPClient = func(connectTimeout, requestTimeout time.Duration) *http.Client {
		client = newProjectClientWithTimeouts(connectTimeout, requestTimeout)
		return client
	}
	t.Cleanup(func() { statsHTTPClient = original })

	addr := projectClientServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, statsClientSuccessBody)
	})
	got, err := getStats(context.Background(), addr, "acme/repo", "", "")
	if err != nil {
		t.Fatalf("getStats() error = %v", err)
	}
	if string(got) != statsClientSuccessBody {
		t.Errorf("body = %q, want %q", got, statsClientSuccessBody)
	}
	if proxyHits.Load() != 0 {
		t.Errorf("proxy received %d requests, want none", proxyHits.Load())
	}
	if client == nil {
		t.Fatal("getStats did not build an HTTP client")
	}
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport = %T, want *http.Transport", client.Transport)
	}
	if transport.Proxy != nil {
		t.Error("transport.Proxy is set, want nil so the proxy environment is not read")
	}
}
