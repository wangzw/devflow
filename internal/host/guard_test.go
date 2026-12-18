package host

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	filesource "github.com/vislake/speed/pkg/config/source/file"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
)

const guardTestHostname = "devbox-test"

const guardTestDocument = `{
  "http": {
    "listeners": {
      "main": {"address": "127.0.0.1:0"}
    },
    "endpoints": {
      "api": {"listener": "main", "prefixes": ["/api", "/mcp"]},
      "ops": {"listener": "main", "prefixes": ["/health", "/ready", "/openapi.json"]},
      "otel": {"listener": "main", "prefixes": ["/otel"]},
      "dashboard": {"listener": "main", "prefixes": ["/"]}
    }
  }
}`

type guardAssembly struct {
	dispatcher speedhttp.Dispatcher
	logFile    string
}

type guardResponse struct {
	status int
	header http.Header
	body   []byte
}

type guardProblem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func newGuardAssembly(t *testing.T, hostname string) *guardAssembly {
	t.Helper()
	logFile := filepath.Join(t.TempDir(), "guard.log")

	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Supply(guardTestReader(t), speedconfig.ModuleName)
	reg.Register(guardTestLoggerModule(t, logFile))
	reg.Register(speedhttp.Module())

	served := make(chan struct{})
	reg.Register(core.Module{
		Name:     "guard-test-registrant",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			guard := hostGuard(hostname)
			for _, name := range []string{"api", "ops", "otel", "dashboard"} {
				endpoint, endpointErr := router.Endpoint(name)
				if endpointErr != nil {
					return endpointErr
				}
				endpoint.Use(speedhttp.Middleware{
					Name:    "host-guard",
					Stage:   speedhttp.StageGuard,
					Handler: guard,
				})
			}
			api, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			api.Route(http.MethodGet, "/api/v1/guard-probe", guardProbe)
			ops, err := router.Endpoint("ops")
			if err != nil {
				return err
			}
			ops.Route(http.MethodGet, "/health", guardProbe)
			otel, err := router.Endpoint("otel")
			if err != nil {
				return err
			}
			otel.Route(http.MethodPost, "/otel/v1/logs", guardProbe)
			dashboard, err := router.Endpoint("dashboard")
			if err != nil {
				return err
			}
			dashboard.Route(http.MethodGet, "/", guardProbe)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(served)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()

	select {
	case <-served:
	case err := <-result:
		cancel()
		t.Fatalf("the assembly stopped before serving: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the assembly did not reach Serve within 5s")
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
				t.Errorf("the assembly stopped with an error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the assembly did not stop within 5s")
		}
	})

	return &guardAssembly{dispatcher: dispatcher, logFile: logFile}
}

func guardTestReader(t *testing.T) speedconfig.Reader {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(guardTestDocument), 0o600); err != nil {
		t.Fatalf("writing the config document: %v", err)
	}
	reg := core.New()
	reg.Register(jsonformat.Module())
	reg.Register(filesource.Module())
	reg.Register(core.Module{
		Name:      "host",
		Resources: []any{speedconfig.HostIdentity{DefaultLocator: "file:" + path}},
	})
	reg.Register(core.Module{Name: speedhttp.ModuleName, Resources: speedhttp.Module().Resources})
	reader, err := speedconfig.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("loading the config document: %v", err)
	}
	return reader
}

func guardTestLoggerModule(t *testing.T, path string) core.Module {
	return core.Module{
		Name:     "guard-test-logger",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		New: func(context.Context, *core.Registry) (any, error) {
			file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() { _ = file.Close() })
			logger := slog.New(slog.NewJSONHandler(file, &slog.HandlerOptions{Level: slog.LevelDebug}))
			return guardTestLogger{logger: logger}, nil
		},
	}
}

type guardTestLogger struct {
	logger *slog.Logger
}

func (l guardTestLogger) Named(name string) *slog.Logger { return l.logger.With("module", name) }
func (l guardTestLogger) Redaction() speedlog.Redaction  { return guardTestRedaction{} }

type guardTestRedaction struct{}

func (guardTestRedaction) AddKeys(...string)                   {}
func (guardTestRedaction) AddPattern(string, speedlog.Matcher) {}

var _ speedlog.Logger = guardTestLogger{}

func guardProbe(c *gin.Context) {
	c.Status(http.StatusNoContent)
}

func (a *guardAssembly) request(t *testing.T, endpoint, path, host string) guardResponse {
	t.Helper()
	return a.requestMethod(t, endpoint, http.MethodGet, path, host)
}

func (a *guardAssembly) requestMethod(t *testing.T, endpoint, method, path, host string) guardResponse {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	recorder := httptest.NewRecorder()
	if err := a.dispatcher.Dispatch(req.Context(), endpoint, recorder, req); err != nil {
		t.Fatalf("dispatching %s with Host %q: %v", path, host, err)
	}
	return guardResponse{status: recorder.Code, header: recorder.Header(), body: recorder.Body.Bytes()}
}

func guardAssertRefusal(t *testing.T, response guardResponse, rawHost string, withHostname bool) {
	t.Helper()
	if response.status != http.StatusForbidden {
		t.Fatalf("status is %d, want 403; body %s", response.status, response.body)
	}
	if contentType := response.header.Get("Content-Type"); contentType != "application/problem+json" {
		t.Errorf("Content-Type is %q, want application/problem+json", contentType)
	}
	var problem guardProblem
	if err := json.Unmarshal(response.body, &problem); err != nil {
		t.Fatalf("decoding the problem response: %v; body %s", err, response.body)
	}
	if problem.Type != "about:blank" {
		t.Errorf("problem type is %q, want about:blank", problem.Type)
	}
	if problem.Status != http.StatusForbidden {
		t.Errorf("problem status is %d, want 403", problem.Status)
	}
	if problem.Title != http.StatusText(http.StatusForbidden) {
		t.Errorf("problem title is %q, want %q", problem.Title, http.StatusText(http.StatusForbidden))
	}
	wants := []string{
		"Host " + strconv.Quote(rawHost),
		"IP addresses",
		"localhost",
	}
	if withHostname {
		wants = append(wants, "local hostname")
	}
	for _, want := range wants {
		if !strings.Contains(problem.Detail, want) {
			t.Errorf("detail %q does not mention %q", problem.Detail, want)
		}
	}
	if !withHostname && strings.Contains(problem.Detail, "local hostname") {
		t.Errorf("detail %q mentions local hostname although no hostname is available", problem.Detail)
	}
}

// TestGuardAcceptsLocalHosts checks that IP addresses, localhost and the local
// hostname pass with or without a port, in any case, and with one trailing dot.
func TestGuardAcceptsLocalHosts(t *testing.T) {
	t.Parallel()
	assembly := newGuardAssembly(t, guardTestHostname)

	cases := []struct {
		name string
		host string
	}{
		{"ipv4", "127.0.0.1"},
		{"ipv4 with port", "127.0.0.1:8080"},
		{"ipv4 another address", "192.168.10.20"},
		{"ipv4 maximum port", "127.0.0.1:65535"},
		{"ipv4 trailing dot", "127.0.0.1."},
		{"ipv4 trailing dot with port", "127.0.0.1.:8080"},
		{"ipv6 loopback", "[::1]"},
		{"ipv6 loopback with port", "[::1]:8080"},
		{"ipv6 global", "[2001:db8::1]"},
		{"ipv6 uppercase with port", "[2001:DB8::1]:443"},
		{"ipv6 bare", "::1"},
		{"localhost", "localhost"},
		{"localhost with port", "localhost:3000"},
		{"localhost uppercase", "LOCALHOST"},
		{"localhost mixed case with port", "LocalHost:8080"},
		{"localhost trailing dot", "localhost."},
		{"localhost trailing dot with port", "LOCALHOST.:8080"},
		{"hostname", guardTestHostname},
		{"hostname with port", guardTestHostname + ":9000"},
		{"hostname uppercase", "DEVBOX-TEST"},
		{"hostname mixed case with port", "DevBox-Test:443"},
		{"hostname trailing dot", guardTestHostname + "."},
		{"hostname trailing dot with port", guardTestHostname + ".:9000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := assembly.request(t, "api", "/api/v1/guard-probe", tc.host)
			if response.status != http.StatusNoContent {
				t.Fatalf("Host %q: status is %d, want 204; body %s", tc.host, response.status, response.body)
			}
		})
	}
}

// TestGuardRefusesForeignAndMalformedHosts checks that foreign names, missing
// hosts and malformed authority forms are refused with a problem response.
func TestGuardRefusesForeignAndMalformedHosts(t *testing.T) {
	t.Parallel()
	assembly := newGuardAssembly(t, guardTestHostname)

	cases := []struct {
		name string
		host string
	}{
		{"foreign name", "evil.example"},
		{"foreign name with port", "evil.example:8080"},
		{"foreign name uppercase", "EVIL.EXAMPLE"},
		{"foreign name trailing dot", "evil.example."},
		{"ipv4 prefix spoof", "127.0.0.1.evil.example"},
		{"ipv4 prefix spoof with port", "127.0.0.1.evil.example:80"},
		{"localhost prefix spoof", "localhost.evil.example"},
		{"localhost prefix spoof with port", "localhost.evil.example:80"},
		{"hostname prefix spoof", "devbox-test.evil.example"},
		{"hostname suffix spoof", "evil.devbox-test"},
		{"hostname subdomain", "sub.devbox-test"},
		{"empty", ""},
		{"whitespace", "   "},
		{"bare colon", ":"},
		{"empty host with port", ":8080"},
		{"empty port", "localhost:"},
		{"non-numeric port", "localhost:abc"},
		{"out of range port", "localhost:65536"},
		{"negative port", "localhost:-1"},
		{"two ports", "localhost:80:90"},
		{"unopened bracket", "[::1"},
		{"unclosed bracket", "::1]"},
		{"trailing text after bracket", "[::1]extra"},
		{"empty bracket", "[]"},
		{"empty bracket with port", "[]:80"},
		{"ipv4 in brackets", "[127.0.0.1]"},
		{"name in brackets", "[localhost]"},
		{"foreign name in brackets", "[evil.example]"},
		{"bracket non-numeric port", "[::1]:abc"},
		{"bracket out of range port", "[::1]:65536"},
		{"bracket empty port", "[::1]:"},
		{"two trailing dots", "localhost.."},
		{"hostname two trailing dots", guardTestHostname + ".."},
		{"only dot", "."},
		{"user info", "user@localhost"},
		{"path in host", "localhost/path"},
		{"scheme in host", "http://localhost"},
		{"ipv4 invalid port", "127.0.0.1:abc"},
		{"invalid ipv6", "evil::1"},
		{"escaped null", "localhost%00"},
		{"ipv4 out of range port", "127.0.0.1:65536"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := assembly.request(t, "api", "/api/v1/guard-probe", tc.host)
			guardAssertRefusal(t, response, tc.host, true)
		})
	}
}

// TestGuardAppliesToAllEndpoints checks that each endpoint refuses a foreign
// Host on both a registered and an unregistered path.
func TestGuardAppliesToAllEndpoints(t *testing.T) {
	t.Parallel()
	assembly := newGuardAssembly(t, guardTestHostname)

	cases := []struct {
		name          string
		endpoint      string
		method        string
		path          string
		allowedStatus int
	}{
		{"api route", "api", http.MethodGet, "/api/v1/guard-probe", http.StatusNoContent},
		{"ops route", "ops", http.MethodGet, "/health", http.StatusNoContent},
		{"otel route", "otel", http.MethodPost, "/otel/v1/logs", http.StatusNoContent},
		{"dashboard route", "dashboard", http.MethodGet, "/", http.StatusNoContent},
		{"api unmatched", "api", http.MethodGet, "/api/v1/missing", http.StatusNotFound},
		{"ops unmatched", "ops", http.MethodGet, "/ready", http.StatusNotFound},
		{"otel unmatched", "otel", http.MethodPost, "/otel/v1/missing", http.StatusNotFound},
		{"dashboard unmatched", "dashboard", http.MethodGet, "/missing", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refused := assembly.requestMethod(t, tc.endpoint, tc.method, tc.path, "evil.example")
			guardAssertRefusal(t, refused, "evil.example", true)

			allowed := assembly.requestMethod(t, tc.endpoint, tc.method, tc.path, "127.0.0.1")
			if allowed.status != tc.allowedStatus {
				t.Fatalf("with an accepted Host the status is %d, want %d; body %s",
					allowed.status, tc.allowedStatus, allowed.body)
			}
		})
	}
}

// TestGuardWithoutHostname checks that without a local hostname only IP
// addresses and localhost pass, the refusal names only those, and a single
// warning is logged.
func TestGuardWithoutHostname(t *testing.T) {
	t.Parallel()
	assembly := newGuardAssembly(t, "")

	for _, host := range []string{"127.0.0.1", "[::1]:8080", "localhost:3000"} {
		response := assembly.request(t, "api", "/api/v1/guard-probe", host)
		if response.status != http.StatusNoContent {
			t.Fatalf("Host %q: status is %d, want 204; body %s", host, response.status, response.body)
		}
	}

	hostnameResponse := assembly.request(t, "api", "/api/v1/guard-probe", guardTestHostname)
	guardAssertRefusal(t, hostnameResponse, guardTestHostname, false)

	for _, endpoint := range []string{"ops", "otel", "dashboard"} {
		method, path := http.MethodGet, "/health"
		switch endpoint {
		case "otel":
			method, path = http.MethodPost, "/otel/v1/logs"
		case "dashboard":
			path = "/"
		}
		response := assembly.requestMethod(t, endpoint, method, path, "localhost")
		if response.status != http.StatusNoContent {
			t.Fatalf("%s with Host localhost: status is %d, want 204", endpoint, response.status)
		}
	}

	data, err := os.ReadFile(assembly.logFile)
	if err != nil {
		t.Fatalf("reading the log file: %v", err)
	}
	var hostnameWarnings []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decoding a log record %q: %v", line, err)
		}
		message, _ := record["msg"].(string)
		if strings.Contains(strings.ToLower(message), "hostname") {
			hostnameWarnings = append(hostnameWarnings, record)
		}
	}
	if len(hostnameWarnings) != 1 {
		t.Fatalf("found %d hostname warnings, want 1: %s", len(hostnameWarnings), data)
	}
	if level, _ := hostnameWarnings[0]["level"].(string); !strings.EqualFold(level, "WARN") {
		t.Errorf("the hostname warning level is %q, want WARN", level)
	}
}
