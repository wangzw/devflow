package telemetry

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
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

func (moduleTestSession) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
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
	reg.Register(core.Module{
		Name:     "test-telemetry-ledger",
		Provides: []core.Provision{{Token: (*ledger.Service)(nil)}},
	})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-telemetry-db")
	reg.Supply(moduleTestSession{lookup: lookup}, "test-telemetry-session")
	reg.Supply(fakeRouteRouter{endpoint: endpoint}, "test-telemetry-router")
	reg.Supply(newFakeLedger(), "test-telemetry-ledger")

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

type drainingContext struct {
	context.Context
	draining <-chan struct{}
}

func (c drainingContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.draining
}

// TestReceiveReturns503WhileDraining checks that a closed speed HTTP drain
// signal makes the OTLP handler return 503 before reading the body, while an
// open signal leaves handling unchanged.
func TestReceiveReturns503WhileDraining(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	r, _ := newTestReceiver(t, clk, newFakeLookup())
	body := userPromptLogs(t, "key", 1, 1, clk.Now())

	t.Run("closed drain signal", func(t *testing.T) {
		draining := make(chan struct{})
		close(draining)
		req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(body))
		req.Header.Set("Content-Type", otelContentType)
		req = req.WithContext(drainingContext{Context: req.Context(), draining: draining})
		recorder := serveWithBareContext(r, req, signalLogs)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status during draining = %d, want 503; body %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("open drain signal", func(t *testing.T) {
		draining := make(chan struct{})
		req := httptest.NewRequest(http.MethodPost, otelLogsPath, nil)
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(drainingContext{Context: req.Context(), draining: draining})
		recorder := serveWithBareContext(r, req, signalLogs)
		if recorder.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status with open drain signal = %d, want 415; body %s", recorder.Code, recorder.Body.String())
		}
	})
}

// TestModuleRequiresLedgerServiceAndPassesItToWriter checks the ledger dependency and service injection.
func TestModuleRequiresLedgerServiceAndPassesItToWriter(t *testing.T) {
	handle := openTelemetryTestDB(t)
	lookup := newFakeLookup()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	led := newFakeLedger()
	mod := Module(Options{Clock: clk})

	foundRequirement := false
	for _, req := range mod.Requires {
		if req.Token == (*ledger.Service)(nil) {
			foundRequirement = true
		}
	}
	if !foundRequirement {
		t.Fatalf("Module.Requires = %+v, want ledger.Service requirement", mod.Requires)
	}

	reg := core.New()
	reg.Register(core.Module{Name: "test-db", Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}}})
	reg.Register(core.Module{Name: "test-session", Provides: []core.Provision{{Token: (*session.Service)(nil)}}})
	reg.Register(core.Module{Name: "test-ledger", Provides: []core.Provision{{Token: (*ledger.Service)(nil)}}})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-db")
	reg.Supply(moduleTestSession{lookup: lookup}, "test-session")
	reg.Supply(led, "test-ledger")

	instance, err := mod.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil || m.writer == nil {
		t.Fatalf("Module.New instance = %T, want *module with writer", instance)
	}
	if m.writer.ledger != led {
		t.Errorf("writer ledger service was not the registered service")
	}

	missing := core.New()
	missing.Register(core.Module{Name: "test-db", Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}}})
	missing.Register(core.Module{Name: "test-session", Provides: []core.Provision{{Token: (*session.Service)(nil)}}})
	missing.Supply(moduleTestDatabase{handle: handle}, "test-db")
	missing.Supply(moduleTestSession{lookup: lookup}, "test-session")
	if _, err := mod.New(context.Background(), missing); err == nil {
		t.Fatal("Module.New succeeded without a ledger service")
	}
}
