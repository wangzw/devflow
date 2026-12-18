package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

type moduleTestDatabase struct{ handle *gorm.DB }

func (d moduleTestDatabase) DB() *gorm.DB { return d.handle }

func (moduleTestDatabase) Dialect() speeddb.Dialect { return speeddb.SQLite }

func (moduleTestDatabase) BlindIndex(string) string { return "" }

func (moduleTestDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("moduleTestDatabase.Open is not used")
}

type moduleTestSession struct {
	session.Service
	lookup *fakeLookup
}

func (s moduleTestSession) ByKey(tx *gorm.DB, key string) (session.SessionID, bool, error) {
	return s.lookup.ByKey(tx, key)
}

// TestModuleInitRegistersRoutesThroughRegistry checks that Module.New and
// Module.Init resolve the router and register both OTLP POST routes.
func TestModuleInitRegistersRoutesThroughRegistry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handle := openTelemetryTestDB(t)
	lookup := newFakeLookup()
	lookup.set("key-route", 9)
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	endpoint := &fakeRouteEndpoint{routes: map[string]gin.HandlerFunc{}}

	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-telemetry-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-telemetry-session",
		Provides: []core.Provision{{Token: (*session.Service)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-telemetry-router",
		Provides: []core.Provision{{Token: (*speedhttp.Router)(nil)}},
	})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-telemetry-db")
	reg.Supply(moduleTestSession{lookup: lookup}, "test-telemetry-session")
	reg.Supply(fakeRouteRouter{endpoint: endpoint}, "test-telemetry-router")

	mod := Module(Options{Clock: clk, Retention: time.Hour})
	instance, err := mod.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	if idler, ok := instance.(worker.Idler); !ok {
		t.Fatalf("module instance %T does not implement worker.Idler", instance)
	} else if !idler.Idle() {
		t.Error("module instance is not idle before Start")
	}
	if err := mod.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Module.Init: %v", err)
	}
	logsRoute, hasLogs := endpoint.routes["POST "+otelLogsPath]
	metricsRoute, hasMetrics := endpoint.routes["POST "+otelMetricsPath]
	if !hasLogs || !hasMetrics {
		t.Fatalf("registered routes = %v, want both OTLP paths", endpoint.routes)
	}
	engine := gin.New()
	engine.POST(otelLogsPath, logsRoute)
	engine.POST(otelMetricsPath, metricsRoute)
	at := clk.Now()
	for _, tc := range []struct {
		path string
		body []byte
	}{
		{otelLogsPath, userPromptLogs(t, "key-route", 1, 1, at)},
		{otelMetricsPath, metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-route"),
		}), gaugeMetric("claude_code.commit.count", numberDataPoint(at, at, 1, nil))))},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
		req.Header.Set("Content-Type", otelContentType)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Errorf("POST %s answered %d, want 200; body %s", tc.path, recorder.Code, recorder.Body.String())
		}
	}
}

type drainConfigSource struct{ data []byte }

func (drainConfigSource) Scheme() string { return "drain" }

func (s drainConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return s.data, "json", nil
}

// TestReceiveReturns503WhileDraining checks that a request whose speed HTTP
// context starts draining receives 503 from the OTLP handler.
func TestReceiveReturns503WhileDraining(t *testing.T) {
	t.Parallel()
	port := freeLocalPort(t)
	document := []byte(fmt.Sprintf(
		`{"http":{"listeners":{"main":{"address":"127.0.0.1:%d","drain-timeout":"5s"}},"endpoints":{"otel":{"listener":"main","prefixes":["/otel"]}}}}`,
		port,
	))
	address := fmt.Sprintf("127.0.0.1:%d", port)
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	r, _ := newTestReceiver(t, clk, newFakeLookup())
	entered := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(core.Module{
		Name:      "drain-test-config-source",
		Resources: []any{speedconfig.Source(drainConfigSource{data: document})},
	})
	reg.Register(speedhttp.Module())
	reg.Register(core.Module{
		Name:     "drain-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint(otelEndpointName)
			if err != nil {
				return err
			}
			endpoint.Route(http.MethodPost, otelLogsPath, func(c *gin.Context) {
				close(entered)
				if draining := speedhttp.Draining(c.Request.Context()); draining != nil {
					<-draining
				}
				r.serve(c.Writer, c.Request, signalLogs)
			})
			return nil
		},
	})
	loaderCtx, loadCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer loadCancel()
	reader, err := speedconfig.Load(loaderCtx, reg, []string{"--config", "drain:config"})
	if err != nil {
		t.Fatalf("loading drain test config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	runCtx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-result:
		case <-time.After(5 * time.Second):
		}
	})
	waitForTCP(t, address, result)

	body := userPromptLogs(t, "key", 1, 1, clk.Now())
	responseCh := make(chan int, 1)
	errCh := make(chan error, 1)
	go func() {
		req, reqErr := http.NewRequest(http.MethodPost, "http://"+address+otelLogsPath, bytes.NewReader(body))
		if reqErr != nil {
			errCh <- reqErr
			return
		}
		req.Header.Set("Content-Type", otelContentType)
		client := &http.Client{Timeout: 10 * time.Second}
		resp, doErr := client.Do(req)
		if doErr != nil {
			errCh <- doErr
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		responseCh <- resp.StatusCode
	}()
	select {
	case <-entered:
	case err := <-errCh:
		t.Fatalf("draining request failed before reaching the handler: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("draining request did not reach the handler")
	}
	cancel()
	select {
	case status := <-responseCh:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("status during draining = %d, want 503", status)
		}
	case err := <-errCh:
		t.Fatalf("draining request failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("draining request did not finish")
	}
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("close port probe: %v", err)
	}
	return port
}

func waitForTCP(t *testing.T, address string, result <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-result:
			t.Fatalf("listener assembly stopped before serving: %v", err)
		default:
		}
		conn, err := net.DialTimeout("tcp", address, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("listener %s did not accept connections", address)
}
