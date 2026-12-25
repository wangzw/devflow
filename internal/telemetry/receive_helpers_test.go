package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type fakeLookup struct {
	mu       sync.Mutex
	sessions map[string]session.SessionID
	calls    map[string]int
	err      error
	onCall   func(tx *gorm.DB, key string)
}

func newFakeLookup() *fakeLookup {
	return &fakeLookup{
		sessions: make(map[string]session.SessionID),
		calls:    make(map[string]int),
	}
}

func (f *fakeLookup) set(key string, id session.SessionID) {
	f.mu.Lock()
	f.sessions[key] = id
	f.mu.Unlock()
}

func (f *fakeLookup) setError(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeLookup) ByKey(tx *gorm.DB, key string) (session.SessionID, bool, error) {
	f.mu.Lock()
	f.calls[key]++
	err := f.err
	onCall := f.onCall
	id, ok := f.sessions[key]
	f.mu.Unlock()
	if onCall != nil {
		onCall(tx, key)
	}
	if err != nil {
		return 0, false, err
	}
	return id, ok, nil
}

func (f *fakeLookup) callCount(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeLookup) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, count := range f.calls {
		total += count
	}
	return total
}

func newTestReceiver(t *testing.T, clk *testclock.Clock, lookup sessionLookup) (*receiver, *gorm.DB) {
	t.Helper()
	handle := openTelemetryTestDB(t)
	return newReceiver(handle, lookup, clk, slog.New(slog.NewTextHandler(io.Discard, nil))), handle
}

func anyString(value string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: value}}
}

func anyInt(value int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: value}}
}

func anyDouble(value float64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_DoubleValue{DoubleValue: value}}
}

func anyBool(value bool) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_BoolValue{BoolValue: value}}
}

func keyValues(attrs map[string]*commonv1.AnyValue) []*commonv1.KeyValue {
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*commonv1.KeyValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, &commonv1.KeyValue{Key: key, Value: attrs[key]})
	}
	return out
}

func resourceWithAttrs(attrs map[string]*commonv1.AnyValue) *resourcev1.Resource {
	return &resourcev1.Resource{Attributes: keyValues(attrs)}
}

func testLogRecord(eventName string, sequence int64, at time.Time, attrs map[string]*commonv1.AnyValue) *logsv1.LogRecord {
	all := map[string]*commonv1.AnyValue{
		"event.name":      anyString(eventName),
		"event.sequence":  anyInt(sequence),
		"event.timestamp": anyString(at.UTC().Format(time.RFC3339Nano)),
	}
	for key, value := range attrs {
		all[key] = value
	}
	return &logsv1.LogRecord{
		TimeUnixNano: uint64(at.UTC().UnixNano()),
		Attributes:   keyValues(all),
	}
}

func resourceLogs(resource *resourcev1.Resource, records ...*logsv1.LogRecord) *logsv1.ResourceLogs {
	return &logsv1.ResourceLogs{
		Resource: resource,
		ScopeLogs: []*logsv1.ScopeLogs{{
			LogRecords: records,
		}},
	}
}

func logsRequestBytes(t *testing.T, resources ...*logsv1.ResourceLogs) []byte {
	t.Helper()
	data, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{ResourceLogs: resources})
	if err != nil {
		t.Fatalf("marshal logs request: %v", err)
	}
	return data
}

func numberDataPoint(start, at time.Time, value float64, attrs map[string]*commonv1.AnyValue) *metricsv1.NumberDataPoint {
	return &metricsv1.NumberDataPoint{
		StartTimeUnixNano: uint64(start.UTC().UnixNano()),
		TimeUnixNano:      uint64(at.UTC().UnixNano()),
		Value:             &metricsv1.NumberDataPoint_AsDouble{AsDouble: value},
		Attributes:        keyValues(attrs),
	}
}

func gaugeMetric(name string, points ...*metricsv1.NumberDataPoint) *metricsv1.Metric {
	return &metricsv1.Metric{
		Name: name,
		Data: &metricsv1.Metric_Gauge{Gauge: &metricsv1.Gauge{DataPoints: points}},
	}
}

func resourceMetrics(resource *resourcev1.Resource, metrics ...*metricsv1.Metric) *metricsv1.ResourceMetrics {
	return &metricsv1.ResourceMetrics{
		Resource: resource,
		ScopeMetrics: []*metricsv1.ScopeMetrics{{
			Metrics: metrics,
		}},
	}
}

func metricsRequestBytes(t *testing.T, resources ...*metricsv1.ResourceMetrics) []byte {
	t.Helper()
	data, err := proto.Marshal(&collectormetrics.ExportMetricsServiceRequest{ResourceMetrics: resources})
	if err != nil {
		t.Fatalf("marshal metrics request: %v", err)
	}
	return data
}

func paddedProtobufBody(t *testing.T, base []byte, target int) []byte {
	t.Helper()
	if len(base) > target {
		t.Fatalf("base body is %d bytes, over target %d", len(base), target)
	}
	remaining := target - len(base)
	header := protowire.AppendTag(nil, 1000, protowire.BytesType)
	padLen := remaining - len(header)
	for i := 0; i < 16; i++ {
		encoded := protowire.AppendVarint(append([]byte(nil), header...), uint64(padLen))
		if len(encoded)+padLen == remaining {
			out := make([]byte, 0, target)
			out = append(out, base...)
			out = append(out, encoded...)
			out = append(out, make([]byte, padLen)...)
			if len(out) != target {
				t.Fatalf("padded body length = %d, want %d", len(out), target)
			}
			return out
		}
		padLen = remaining - len(encoded)
	}
	t.Fatalf("could not pad protobuf body to %d bytes", target)
	return nil
}

func postOTLP(t *testing.T, r *receiver, path string, signal signalKind, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return serveWithBareContext(r, newOTLPRequest(path, body, headers), signal)
}

func newOTLPRequest(path string, body []byte, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", otelContentType)
	for name, value := range headers {
		if value == "" {
			req.Header.Del(name)
		} else {
			req.Header.Set(name, value)
		}
	}
	return req
}

const ginModeChildEnv = "DEVFLOW_GIN_MODE_CHILD"

// TestGinMode checks that a test running alone, with GIN_MODE unset, builds a gin engine without gin's debug-mode warning.
func TestGinMode(t *testing.T) {
	if os.Getenv(ginModeChildEnv) == "1" {
		clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
		lookup := newFakeLookup()
		lookup.set("key-gin-mode", 1)
		r, _ := newTestReceiver(t, clk, lookup)
		postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, "key-gin-mode", 1, 1, clk.Now()), nil)
		return
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIN_MODE=") || strings.HasPrefix(entry, ginModeChildEnv+"=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, ginModeChildEnv+"=1")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child test timed out:\n%s", out)
	}
	if err != nil {
		t.Fatalf("child test failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("child test did not run %s:\n%s", t.Name(), out)
	}
	if strings.Contains(string(out), "[GIN-debug]") {
		t.Fatalf("gin printed a debug-mode warning:\n%s", out)
	}
}

func serveWithBareContext(r *receiver, req *http.Request, signal signalKind) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = req
	r.serve(c, signal)
	return recorder
}

type telemetryConfigSource struct {
	document []byte
}

func (telemetryConfigSource) Scheme() string { return "telemetrytest" }

func (s telemetryConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

func newTelemetryDispatcher(t *testing.T, r *receiver) speedhttp.Dispatcher {
	t.Helper()
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{"address": "127.0.0.1:0"},
			},
			"endpoints": map[string]any{
				apperr.OTLPEndpointName: map[string]any{
					"listener":       "main",
					"prefixes":       []string{"/otel"},
					"max-body-bytes": 0,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshaling the speed config: %v", err)
	}
	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "telemetry-test-config",
		Resources: []any{telemetryConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name:     "telemetry-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			return r.registerRoutes(router)
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})
	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "telemetrytest:config"})
	if err != nil {
		t.Fatalf("loading the speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the assembly did not reach Serve within 5s")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case runErr := <-result:
			if runErr != nil {
				t.Errorf("the assembly stopped with an error: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the assembly did not stop within 5s")
		}
	})
	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	return dispatcher
}

func dispatchRequest(t *testing.T, dispatcher speedhttp.Dispatcher, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), apperr.OTLPEndpointName, recorder, req); err != nil {
		t.Fatalf("dispatching %s %s: %v", req.Method, req.URL.Path, err)
	}
	return recorder
}

func dispatchOTLP(t *testing.T, dispatcher speedhttp.Dispatcher, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, dispatcher, newOTLPRequest(path, body, headers))
}

func assertOTLPStatus(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantMessage string) *statuspb.Status {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Errorf("status = %d, want %d; body %x", recorder.Code, wantStatus, recorder.Body.Bytes())
	}
	if got := recorder.Header().Get("Content-Type"); got != otelContentType {
		t.Errorf("Content-Type = %q, want %q", got, otelContentType)
	}
	var decoded statuspb.Status
	if err := proto.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("body is not a google.rpc.Status protobuf: %v", err)
	}
	if decoded.GetCode() != 0 {
		t.Errorf("Status.code = %d, want 0", decoded.GetCode())
	}
	if len(decoded.GetDetails()) != 0 {
		t.Errorf("Status.details = %v, want empty", decoded.GetDetails())
	}
	if decoded.GetMessage() != wantMessage {
		t.Errorf("Status.message = %q, want %q", decoded.GetMessage(), wantMessage)
	}
	return &decoded
}

func assertNoResponseText(t *testing.T, recorder *httptest.ResponseRecorder, forbidden ...string) {
	t.Helper()
	body := recorder.Body.Bytes()
	for _, text := range forbidden {
		if bytes.Contains(body, []byte(text)) {
			t.Errorf("response body contains %q: %x", text, body)
		}
	}
}

type partialInfo struct {
	status      int
	rejected    int64
	message     string
	contentType string
	body        []byte
}

func decodeMetricsPartial(t *testing.T, recorder *httptest.ResponseRecorder) partialInfo {
	t.Helper()
	info := partialInfo{
		status:      recorder.Code,
		contentType: recorder.Header().Get("Content-Type"),
		body:        recorder.Body.Bytes(),
	}
	if recorder.Code != http.StatusOK {
		return info
	}
	var response collectormetrics.ExportMetricsServiceResponse
	if err := proto.Unmarshal(info.body, &response); err != nil {
		t.Fatalf("unmarshal metrics response %x: %v", info.body, err)
	}
	if response.GetPartialSuccess() != nil {
		info.rejected = response.GetPartialSuccess().GetRejectedDataPoints()
		info.message = response.GetPartialSuccess().GetErrorMessage()
	}
	return info
}

func decodeLogsPartial(t *testing.T, recorder *httptest.ResponseRecorder) partialInfo {
	t.Helper()
	info := partialInfo{
		status:      recorder.Code,
		contentType: recorder.Header().Get("Content-Type"),
		body:        recorder.Body.Bytes(),
	}
	if recorder.Code != http.StatusOK {
		return info
	}
	var response collectorlogs.ExportLogsServiceResponse
	if err := proto.Unmarshal(info.body, &response); err != nil {
		t.Fatalf("unmarshal logs response %x: %v", info.body, err)
	}
	if response.GetPartialSuccess() != nil {
		info.rejected = response.GetPartialSuccess().GetRejectedLogRecords()
		info.message = response.GetPartialSuccess().GetErrorMessage()
	}
	return info
}
