package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func userPromptLogs(t *testing.T, key string, count int, startSequence int64, at time.Time) []byte {
	t.Helper()
	records := make([]*logsv1.LogRecord, count)
	for i := range records {
		records[i] = testLogRecord("user_prompt", startSequence+int64(i), at, map[string]*commonv1.AnyValue{
			"prompt_length": anyInt(int64(10 + i)),
		})
	}
	var resource *logsv1.ResourceLogs
	if key == "" {
		resource = resourceLogs(resourceWithAttrs(nil), records...)
	} else {
		resource = resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString(key),
		}), records...)
	}
	return logsRequestBytes(t, resource)
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buffer.Bytes()
}

func stateCounts(r *receiver) (queue, staging int, drops map[string]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	drops = make(map[string]int)
	for _, entry := range r.state.drops.entries {
		drops[entry.reason] += entry.count
	}
	return len(r.state.queue), r.state.stagingRecords, drops
}

func TestReceiveContentTypeBodyLimitsAndDecoding(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	r, _ := newTestReceiver(t, clk, newFakeLookup())
	dispatcher := newTelemetryDispatcher(t, r)

	key := "secret-session-key"
	valid := userPromptLogs(t, key, 1, 1, clk.Now())
	metrics := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString(key),
	}), gaugeMetric("claude_code.commit.count", numberDataPoint(clk.Now(), clk.Now(), 1, nil))))
	checkError := func(t *testing.T, recorder *httptest.ResponseRecorder, status int, message string) {
		t.Helper()
		assertOTLPStatus(t, recorder, status, message)
		assertNoResponseText(t, recorder, key)
	}
	t.Run("wrong content type", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, valid, map[string]string{"Content-Type": "application/json"})
		checkError(t, recorder, http.StatusUnsupportedMediaType, "unsupported Content-Type")
	})
	t.Run("missing content type", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, valid, map[string]string{"Content-Type": ""})
		checkError(t, recorder, http.StatusUnsupportedMediaType, "unsupported Content-Type")
	})
	t.Run("content type parameters accepted", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, valid, map[string]string{"Content-Type": "application/x-protobuf; charset=utf-8"})
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body.String())
		}
	})
	t.Run("invalid protobuf", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, []byte{0xff, 0xff, 0xff}, nil)
		checkError(t, recorder, http.StatusBadRequest, "invalid request payload")
	})
	t.Run("raw body over 4 MiB", func(t *testing.T) {
		body := bytes.Repeat([]byte{'a'}, maxRequestBodyBytes+1)
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, body, nil)
		checkError(t, recorder, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("declared content length over 4 MiB", func(t *testing.T) {
		req := newOTLPRequest(otelLogsPath, []byte("small"), nil)
		req.ContentLength = maxRequestBodyBytes + 1
		recorder := dispatchRequest(t, dispatcher, req)
		checkError(t, recorder, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("body rejected by max bytes reader", func(t *testing.T) {
		body := bytes.Repeat([]byte{'a'}, 64)
		req := newOTLPRequest(otelLogsPath, body, nil)
		req.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(bytes.NewReader(body)), 16)
		recorder := dispatchRequest(t, dispatcher, req)
		checkError(t, recorder, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("invalid gzip", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, []byte("not gzip"), map[string]string{"Content-Encoding": "gzip"})
		checkError(t, recorder, http.StatusBadRequest, "invalid request payload")
	})
	t.Run("unknown content encoding", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, valid, map[string]string{"Content-Encoding": "br"})
		checkError(t, recorder, http.StatusBadRequest, "invalid request payload")
	})
	t.Run("gzip body decompressed over 16 MiB", func(t *testing.T) {
		var raw bytes.Buffer
		writer := gzip.NewWriter(&raw)
		chunk := bytes.Repeat([]byte{0}, 1<<20)
		for range 17 {
			if _, err := writer.Write(chunk); err != nil {
				t.Fatalf("gzip write: %v", err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		if raw.Len() > maxRequestBodyBytes {
			t.Fatalf("compressed test body is %d bytes, over the 4 MiB request limit", raw.Len())
		}
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, raw.Bytes(), map[string]string{"Content-Encoding": "gzip"})
		checkError(t, recorder, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("metrics wrong content type", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelMetricsPath, metrics, map[string]string{"Content-Type": "application/json"})
		checkError(t, recorder, http.StatusUnsupportedMediaType, "unsupported Content-Type")
	})
	t.Run("metrics body over 4 MiB", func(t *testing.T) {
		body := bytes.Repeat([]byte{'a'}, maxRequestBodyBytes+1)
		recorder := dispatchOTLP(t, dispatcher, otelMetricsPath, body, nil)
		checkError(t, recorder, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("valid gzip", func(t *testing.T) {
		recorder := dispatchOTLP(t, dispatcher, otelLogsPath, gzipBytes(t, valid), map[string]string{"Content-Encoding": "gzip"})
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", recorder.Code, recorder.Body.String())
		}
	})
}

func TestReceiveSuccessGzipAndNoDatabaseWrites(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-1", 5)
	r, handle := newTestReceiver(t, clk, lookup)

	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)
	body := userPromptLogs(t, "key-1", 2, 1, at)
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, gzipBytes(t, body), map[string]string{"Content-Encoding": "gzip"})
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 || info.message != "" {
		t.Fatalf("response = %+v, want 200 without partial success", info)
	}
	if info.contentType != otelContentType {
		t.Errorf("Content-Type = %q, want %q", info.contentType, otelContentType)
	}
	if bytes.Contains(info.body, []byte("key-1")) {
		t.Errorf("response body contains session key: %x", info.body)
	}
	if lookup.callCount("key-1") != 1 {
		t.Errorf("ByKey calls = %d, want 1", lookup.callCount("key-1"))
	}

	r.mu.Lock()
	if len(r.state.queue) != 2 {
		r.mu.Unlock()
		t.Fatalf("queue = %d, want 2", len(r.state.queue))
	}
	first := r.state.queue[0]
	r.mu.Unlock()
	if first.key != "key-1" || first.sessionID != 5 || !first.receivedAt.Equal(clk.Now()) {
		t.Errorf("queued record = key %q sid %d received %v", first.key, first.sessionID, first.receivedAt)
	}
	if first.event.Name != "user_prompt" || first.event.Sequence != 1 || !first.event.At.Equal(at) {
		t.Errorf("queued event = %+v", first.event)
	}
	if !strings.Contains(first.event.Attrs, `"prompt_length":10`) {
		t.Errorf("queued event attrs = %q", first.event.Attrs)
	}

	for _, table := range []string{"telemetry_runs", "telemetry_events", "telemetry_points", "telemetry_sessions", "telemetry_drops"} {
		if count := rowCount(t, handle, table); count != 0 {
			t.Errorf("handler wrote %d rows to %s", count, table)
		}
	}
}

func TestReceiveMetricsParsingAndWhitelist(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-m", 8)
	r, _ := newTestReceiver(t, clk, lookup)
	start := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	at := start.Add(time.Hour)
	metrics := metricsRequestBytes(t,
		resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-m"),
			"service.name":    anyString("claude-code"),
		}),
			gaugeMetric("claude_code.token.usage",
				numberDataPoint(start, at, 250, map[string]*commonv1.AnyValue{
					"model":      anyString("claude-sonnet-5"),
					"type":       anyString("input"),
					"cost_usd":   anyDouble(1.2),
					"skill.name": anyString("secret-skill"),
				}),
			),
			gaugeMetric("claude_code.cost.usage", numberDataPoint(start, at, 1, nil)),
		),
	)
	recorder := postOTLP(t, r, otelMetricsPath, signalMetrics, metrics, nil)
	info := decodeMetricsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("metrics response = %+v, want 200 without partial success", info)
	}
	if bytes.Contains(info.body, []byte("key-m")) {
		t.Fatal("metrics response contains session key")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.state.queue) != 1 {
		t.Fatalf("queue = %d, want 1 kept metric point", len(r.state.queue))
	}
	point := r.state.queue[0]
	if point.kind != recordPoint || point.sessionID != 8 || point.point.Metric != "claude_code.token.usage" {
		t.Fatalf("queued point = %+v", point)
	}
	if point.point.Value != 250 || !point.point.StartAt.Equal(start) || !point.point.At.Equal(at) {
		t.Errorf("queued point values = %+v", point.point)
	}
	if strings.Contains(point.point.Attrs, "cost_usd") || strings.Contains(point.point.Attrs, "skill.name") || strings.Contains(point.point.Attrs, "secret-skill") {
		t.Errorf("point attrs kept denied values: %s", point.point.Attrs)
	}
	if !strings.Contains(point.point.Attrs, `"model":"claude-sonnet-5"`) {
		t.Errorf("point attrs = %s", point.point.Attrs)
	}
	if drops := r.state.drops.entries; len(drops) != 1 {
		t.Fatalf("pending drops = %d entries, want 1 not-kept", len(drops))
	} else {
		for _, entry := range drops {
			if entry.reason != dropNotKept || entry.count != 1 {
				t.Errorf("pending drop = %+v, want not-kept 1", entry)
			}
		}
	}
}

func TestReceiveNoSessionKeyAndNotKept(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-1", 3)
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	noKey := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("${DEVFLOW_SESSION}"),
	}), testLogRecord("user_prompt", 1, at, nil), testLogRecord("api_request", 2, at, nil)))
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, noKey, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 2 {
		t.Fatalf("no-key response = %+v, want rejected 2", info)
	}
	if !strings.Contains(info.message, dropNoSessionKey) {
		t.Errorf("no-key message = %q, want %q", info.message, dropNoSessionKey)
	}

	mixed := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("key-1"),
	}), testLogRecord("user_prompt", 3, at, nil), testLogRecord("safety_event", 4, at, nil)))
	recorder = postOTLP(t, r, otelLogsPath, signalLogs, mixed, nil)
	info = decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 || info.message != "" {
		t.Fatalf("not-kept response = %+v, want 200 without partial success", info)
	}
	if bytes.Contains(info.body, []byte("key-1")) {
		t.Error("response contains session key")
	}

	metrics := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("key-1"),
	}), gaugeMetric("claude_code.cost.usage", numberDataPoint(at, at, 1, nil))))
	recorder = postOTLP(t, r, otelMetricsPath, signalMetrics, metrics, nil)
	info = decodeMetricsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("not-kept metric response = %+v, want 200 without partial success", info)
	}

	queue, staging, drops := stateCounts(r)
	if queue != 1 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 1/0", queue, staging)
	}
	if drops[dropNoSessionKey] != 2 {
		t.Errorf("no-session-key drops = %d, want 2", drops[dropNoSessionKey])
	}
	if drops[dropNotKept] != 2 {
		t.Errorf("not-kept drops = %d, want 2", drops[dropNotKept])
	}
}

func TestReceiveInvalidSequenceDrop(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	t.Run("missing and invalid sequences are dropped and counted", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
		lookup := newFakeLookup()
		lookup.set("key-1", 3)
		r, _ := newTestReceiver(t, clk, lookup)
		body := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-1"),
		}),
			logRecordWithoutSequence("user_prompt", at),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("oops")}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyBool(true)}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("9223372036854775808")}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("1.5")}),
		))
		recorder := postOTLP(t, r, otelLogsPath, signalLogs, body, nil)
		info := decodeLogsPartial(t, recorder)
		if info.status != http.StatusOK || info.rejected != 5 {
			t.Fatalf("response = %+v, want 200 rejected 5", info)
		}
		if !strings.Contains(info.message, dropInvalidSequence+"=5") {
			t.Errorf("message = %q, want %s=5", info.message, dropInvalidSequence)
		}
		queue, staging, drops := stateCounts(r)
		if queue != 0 || staging != 0 {
			t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
		}
		if drops[dropInvalidSequence] != 5 || len(drops) != 1 {
			t.Fatalf("drops = %+v, want invalid-sequence 5 only", drops)
		}
	})

	t.Run("valid sequences and duplicates are kept", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
		lookup := newFakeLookup()
		lookup.set("key-1", 3)
		r, _ := newTestReceiver(t, clk, lookup)
		body := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-1"),
		}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"prompt_length": anyInt(5)}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"prompt_length": anyInt(6)}),
			testLogRecord("user_prompt", -1, at, map[string]*commonv1.AnyValue{"prompt_length": anyInt(7)}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{
				"event.sequence": anyDouble(3.9),
				"prompt_length":  anyInt(8),
			}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{
				"event.sequence": anyString("9"),
				"prompt_length":  anyInt(9),
			}),
		))
		recorder := postOTLP(t, r, otelLogsPath, signalLogs, body, nil)
		info := decodeLogsPartial(t, recorder)
		if info.status != http.StatusOK || info.rejected != 0 || info.message != "" {
			t.Fatalf("response = %+v, want 200 without partial success", info)
		}
		queue, staging, drops := stateCounts(r)
		if queue != 5 || staging != 0 {
			t.Fatalf("queue/staging = %d/%d, want 5/0", queue, staging)
		}
		if len(drops) != 0 {
			t.Fatalf("drops = %+v, want none", drops)
		}
	})

	t.Run("unsaved events and metrics are unaffected", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
		lookup := newFakeLookup()
		lookup.set("key-1", 3)
		r, _ := newTestReceiver(t, clk, lookup)
		body := logsRequestBytes(t, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-1"),
		}),
			testLogRecord("safety_event", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("bad")}),
			logRecordWithoutSequence("safety_event", at),
			logRecordWithoutSequence("user_prompt", at),
		))
		recorder := postOTLP(t, r, otelLogsPath, signalLogs, body, nil)
		info := decodeLogsPartial(t, recorder)
		if info.status != http.StatusOK || info.rejected != 1 {
			t.Fatalf("response = %+v, want 200 rejected 1", info)
		}
		if !strings.Contains(info.message, dropInvalidSequence+"=1") {
			t.Errorf("message = %q, want %s=1", info.message, dropInvalidSequence)
		}

		metrics := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key-1"),
		}), gaugeMetric("claude_code.active_time.total", numberDataPoint(at, at, 1, map[string]*commonv1.AnyValue{
			"type":           anyString("user"),
			"event.sequence": anyBool(true),
		}))))
		recorder = postOTLP(t, r, otelMetricsPath, signalMetrics, metrics, nil)
		info = decodeMetricsPartial(t, recorder)
		if info.status != http.StatusOK || info.rejected != 0 {
			t.Fatalf("metrics response = %+v, want 200 without partial success", info)
		}

		queue, staging, drops := stateCounts(r)
		if queue != 1 || staging != 0 {
			t.Fatalf("queue/staging = %d/%d, want 1/0", queue, staging)
		}
		if drops[dropNotKept] != 2 || drops[dropInvalidSequence] != 1 || len(drops) != 2 {
			t.Fatalf("drops = %+v, want not-kept 2 and invalid-sequence 1", drops)
		}
	})

	t.Run("no session key takes precedence", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
		r, _ := newTestReceiver(t, clk, newFakeLookup())
		body := logsRequestBytes(t, resourceLogs(resourceWithAttrs(nil),
			logRecordWithoutSequence("user_prompt", at),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("oops")}),
		))
		recorder := postOTLP(t, r, otelLogsPath, signalLogs, body, nil)
		info := decodeLogsPartial(t, recorder)
		if info.status != http.StatusOK || info.rejected != 2 {
			t.Fatalf("response = %+v, want 200 rejected 2", info)
		}
		if !strings.Contains(info.message, dropNoSessionKey+"=2") || strings.Contains(info.message, dropInvalidSequence) {
			t.Errorf("message = %q, want %s=2 without %s", info.message, dropNoSessionKey, dropInvalidSequence)
		}
		queue, staging, drops := stateCounts(r)
		if queue != 0 || staging != 0 {
			t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
		}
		if drops[dropNoSessionKey] != 2 || len(drops) != 1 {
			t.Fatalf("drops = %+v, want no-session-key 2 only", drops)
		}
	})
}

func TestReceiveTooMany(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	keys := []string{"k1", "k2", "k3", "k4"}
	for i, key := range keys {
		lookup.set(key, session.SessionID(i+1))
	}
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)
	resources := make([]*logsv1.ResourceLogs, 0, 5)
	for i, key := range keys {
		resources = append(resources, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString(key),
		}), recordRange(int64(i*2500), 2500, at)...))
	}
	resources = append(resources, resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("k1"),
	}), testLogRecord("user_prompt", 10001, at, nil)))
	body := logsRequestBytes(t, resources...)
	if len(body) > maxRequestBodyBytes {
		t.Fatalf("test request is %d bytes, over 4 MiB", len(body))
	}
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, body, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 1 {
		t.Fatalf("too-many response = %+v, want rejected 1", info)
	}
	if !strings.Contains(info.message, dropTooMany) {
		t.Errorf("too-many message = %q", info.message)
	}
	queue, _, drops := stateCounts(r)
	if queue != maxRequestRecords {
		t.Errorf("queue = %d, want %d", queue, maxRequestRecords)
	}
	if drops[dropTooMany] != 1 {
		t.Errorf("too-many drops = %d, want 1", drops[dropTooMany])
	}
}

func recordRange(start, count int64, at time.Time) []*logsv1.LogRecord {
	out := make([]*logsv1.LogRecord, count)
	for i := range out {
		out[i] = testLogRecord("user_prompt", start+int64(i), at, nil)
	}
	return out
}

func TestReceiveRateLimited(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-r", 4)
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	recorder := postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, "key-r", 3005, 1, at), nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 5 || !strings.Contains(info.message, dropRateLimited) {
		t.Fatalf("first response = %+v, want rejected 5 rate-limited", info)
	}
	queue, _, _ := stateCounts(r)
	if queue != 3000 {
		t.Fatalf("queue after burst = %d, want 3000", queue)
	}

	clk.Advance(time.Second)
	recorder = postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, "key-r", 60, 10000, at), nil)
	info = decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 10 || !strings.Contains(info.message, dropRateLimited) {
		t.Fatalf("second response = %+v, want rejected 10 rate-limited", info)
	}
	queue, _, _ = stateCounts(r)
	if queue != 3050 {
		t.Fatalf("queue after refill = %d, want 3050", queue)
	}
}

func TestReceiveBufferFullAndQueueFull(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	first := resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("u1"),
	}), recordRange(1, 2503, at)...)
	second := resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("u2"),
	}), recordRange(1, 2502, at)...)
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, logsRequestBytes(t, first, second), nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 5 || !strings.Contains(info.message, dropBufferFull) {
		t.Fatalf("buffer-full response = %+v, want rejected 5 buffer-full", info)
	}
	if bytes.Contains(info.body, []byte("u1")) || bytes.Contains(info.body, []byte("u2")) {
		t.Error("response contains session key")
	}
	queue, staging, drops := stateCounts(r)
	if queue != 0 || staging != stagingMaxRecords {
		t.Fatalf("queue/staging = %d/%d, want 0/%d", queue, staging, stagingMaxRecords)
	}
	if drops[dropBufferFull] != 5 {
		t.Errorf("buffer-full drops = %d, want 5", drops[dropBufferFull])
	}

	// Fill the queue to have the handler report queue-full on a registered key.
	lookup.set("key-q", 6)
	r.mu.Lock()
	for i := 0; i < queueMaxRecords; i++ {
		r.state.enqueueLocked(eventQueuedRecord("filler", 1, clk.Now(), Event{Name: "user_prompt", Attrs: "{}"}))
	}
	r.mu.Unlock()
	recorder = postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, "key-q", 1, 1, at), nil)
	info = decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 1 || !strings.Contains(info.message, dropQueueFull) {
		t.Fatalf("queue-full response = %+v, want rejected 1 queue-full", info)
	}
	_, _, drops = stateCounts(r)
	if drops[dropQueueFull] != 1 {
		t.Errorf("queue-full drops = %d, want 1", drops[dropQueueFull])
	}
}

func TestReceiveSessionCacheEviction(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	for i, key := range []string{"a", "b", "c"} {
		lookup.set(key, session.SessionID(i+1))
	}
	r, _ := newTestReceiver(t, clk, lookup)
	r.mu.Lock()
	r.state.sessions = newLRUCache[session.SessionID](2)
	r.mu.Unlock()
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	send := func(key string, seq int64) {
		recorder := postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, key, 1, seq, at), nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("send %s status = %d", key, recorder.Code)
		}
	}
	send("a", 1)
	send("a", 2)
	if lookup.callCount("a") != 1 {
		t.Fatalf("a lookup calls = %d, want 1", lookup.callCount("a"))
	}
	send("b", 3)
	send("a", 4) // refresh a, so b becomes least recently used
	send("c", 5) // evicts b
	if lookup.callCount("b") != 1 {
		t.Fatalf("b lookup calls before eviction = %d, want 1", lookup.callCount("b"))
	}
	send("b", 6)
	if lookup.callCount("b") != 2 {
		t.Fatalf("b lookup calls after eviction = %d, want 2", lookup.callCount("b"))
	}
	if lookup.callCount("a") != 1 {
		t.Fatalf("a lookup calls = %d, want 1", lookup.callCount("a"))
	}
}

func TestReceiveUsesReadOnlySessionLookup(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-ro", 9)
	wrote := false
	lookup.onCall = func(tx *gorm.DB, key string) {
		if err := tx.Exec("INSERT INTO telemetry_drops (day, reason, records) VALUES ('2026-12-18', 'leak', 1)").Error; err == nil {
			wrote = true
		}
	}
	r, handle := newTestReceiver(t, clk, lookup)
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, "key-ro", 1, 1, clk.Now()), nil)
	if wrote && recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d after lookup write, want 500", recorder.Code)
	}
	if !wrote && recorder.Code != http.StatusOK {
		t.Fatalf("status = %d when SQLite rejected lookup write, want 200; body %s", recorder.Code, recorder.Body.String())
	}
	var leaks int64
	if err := handle.Table("telemetry_drops").Where("reason = ?", "leak").Count(&leaks).Error; err != nil {
		t.Fatalf("count leak rows: %v", err)
	}
	if leaks != 0 {
		t.Fatal("lookup write persisted outside the read-only transaction")
	}
	queue, staging, _ := stateCounts(r)
	if wrote && (queue != 0 || staging != 0) {
		t.Fatalf("queue/staging = %d/%d after rejected lookup write, want 0/0", queue, staging)
	}
}

func TestReceiveLookupError(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.setError(fmt.Errorf("lookup for secret-key failed"))
	var logBuffer bytes.Buffer
	handle := openTelemetryTestDB(t)
	r := newReceiver(handle, lookup, clk, slog.New(slog.NewTextHandler(&logBuffer, nil)))
	dispatcher := newTelemetryDispatcher(t, r)
	recorder := dispatchOTLP(t, dispatcher, otelLogsPath, userPromptLogs(t, "secret-key", 1, 1, clk.Now()), nil)
	assertOTLPStatus(t, recorder, http.StatusInternalServerError, "internal service error")
	assertNoResponseText(t, recorder, "secret-key", "lookup for")
	logs := logBuffer.String()
	if strings.Contains(logs, "secret-key") {
		t.Errorf("log contains session key: %s", logs)
	}
	if !strings.Contains(logs, "[session]") || !strings.Contains(logs, "telemetry session lookup failed") {
		t.Errorf("log missing redacted lookup failure: %s", logs)
	}
	queue, staging, _ := stateCounts(r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d after lookup error, want 0/0", queue, staging)
	}
}

func TestReceiveStopping(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("secret-session-key", 1)
	r, _ := newTestReceiver(t, clk, lookup)
	r.markStopping()
	dispatcher := newTelemetryDispatcher(t, r)
	at := clk.Now()
	for _, tc := range []struct {
		name string
		path string
		body []byte
	}{
		{"logs", otelLogsPath, userPromptLogs(t, "secret-session-key", 1, 1, at)},
		{"metrics", otelMetricsPath, metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("secret-session-key"),
		}), gaugeMetric("claude_code.commit.count", numberDataPoint(at, at, 1, nil))))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := dispatchOTLP(t, dispatcher, tc.path, tc.body, nil)
			assertOTLPStatus(t, recorder, http.StatusServiceUnavailable, "the service is stopping")
			assertNoResponseText(t, recorder, "secret-session-key")
		})
	}
	if lookup.totalCalls() != 0 {
		t.Errorf("lookup called %d times while stopping", lookup.totalCalls())
	}
	queue, staging, _ := stateCounts(r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d while stopping, want 0/0", queue, staging)
	}
}

type fakeRouteEndpoint struct {
	routes map[string]gin.HandlerFunc
}

func (e *fakeRouteEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes[method+" "+path] = handlers[len(handlers)-1]
}

func (*fakeRouteEndpoint) Use(speedhttp.Middleware) {}

func (*fakeRouteEndpoint) Accepting() bool { return true }

type fakeRouteRouter struct {
	endpoint *fakeRouteEndpoint
}

func (r fakeRouteRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	if name != otelEndpointName {
		return nil, fmt.Errorf("unexpected endpoint %q", name)
	}
	return r.endpoint, nil
}

func (fakeRouteRouter) Endpoints() []string { return []string{otelEndpointName} }

func TestRegisterRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key", 1)
	r, _ := newTestReceiver(t, clk, lookup)
	endpoint := &fakeRouteEndpoint{routes: map[string]gin.HandlerFunc{}}
	if err := r.registerRoutes(fakeRouteRouter{endpoint: endpoint}); err != nil {
		t.Fatalf("registerRoutes: %v", err)
	}
	engine := gin.New()
	for route, handler := range endpoint.routes {
		method, path, _ := strings.Cut(route, " ")
		engine.Handle(method, path, handler)
	}
	for _, tc := range []struct {
		path   string
		signal signalKind
		body   []byte
	}{
		{otelLogsPath, signalLogs, userPromptLogs(t, "key", 1, 1, clk.Now())},
		{otelMetricsPath, signalMetrics, metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("key"),
		}), gaugeMetric("claude_code.commit.count", numberDataPoint(clk.Now(), clk.Now(), 1, nil))))},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
		req.Header.Set("Content-Type", otelContentType)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Errorf("POST %s status = %d, want 200; body %s", tc.path, recorder.Code, recorder.Body.String())
		}
	}
	if _, ok := endpoint.routes["POST "+otelLogsPath]; !ok {
		t.Error("logs route not registered as POST")
	}
	if _, ok := endpoint.routes["POST "+otelMetricsPath]; !ok {
		t.Error("metrics route not registered as POST")
	}
}

type advancingBody struct {
	reader  *bytes.Reader
	clk     *testclock.Clock
	advance time.Duration
	read    bool
}

func (b *advancingBody) Read(p []byte) (int, error) {
	if !b.read {
		b.read = true
		b.clk.Advance(b.advance)
	}
	return b.reader.Read(p)
}

func (*advancingBody) Close() error { return nil }

func TestReceiveRecordsArrivalTimeBeforeReadingBody(t *testing.T) {
	t.Parallel()
	arrival := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	clk := testclock.New(arrival)
	lookup := newFakeLookup()
	lookup.set("key-arrival", 6)
	r, _ := newTestReceiver(t, clk, lookup)
	body := userPromptLogs(t, "key-arrival", 1, 1, arrival)
	req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", otelContentType)
	req.Body = &advancingBody{reader: bytes.NewReader(body), clk: clk, advance: 2 * time.Second}
	recorder := serveWithBareContext(r, req, signalLogs)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := clk.Now(); !got.Equal(arrival.Add(2 * time.Second)) {
		t.Fatalf("clock = %v, want body read to advance it to %v", got, arrival.Add(2*time.Second))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.state.queue) != 1 {
		t.Fatalf("queue = %d, want 1", len(r.state.queue))
	}
	if got := r.state.queue[0].receivedAt; !got.Equal(arrival) {
		t.Fatalf("receivedAt = %v, want request arrival %v", got, arrival)
	}
}

// TestReceiveExactBodyLimits checks that bodies exactly at the 4 MiB raw and
// 16 MiB decompressed bounds are accepted.
func TestReceiveExactBodyLimits(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("key-exact", 5)
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)
	base := userPromptLogs(t, "key-exact", 1, 1, at)

	raw := paddedProtobufBody(t, base, maxRequestBodyBytes)
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, raw, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("exact 4 MiB response = %+v, want 200 without partial success", info)
	}

	decompressed := paddedProtobufBody(t, base, maxDecompressedBytes)
	compressed := gzipBytes(t, decompressed)
	if len(compressed) > maxRequestBodyBytes {
		t.Fatalf("compressed exact 16 MiB body is %d bytes, over 4 MiB", len(compressed))
	}
	recorder = postOTLP(t, r, otelLogsPath, signalLogs, compressed, map[string]string{"Content-Encoding": "gzip"})
	info = decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("exact 16 MiB decompressed response = %+v, want 200 without partial success", info)
	}
	queue, staging, _ := stateCounts(r)
	if queue != 2 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 2/0", queue, staging)
	}
}

// TestReceiveStatusPriorityIndependentOfContentLength checks that 503 comes
// before 415 and 415 before 413 for both Content-Length and chunked requests,
// each written as an OTLP Status.
func TestReceiveStatusPriorityIndependentOfContentLength(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	oversized := make([]byte, maxRequestBodyBytes+1)
	cases := []struct {
		name        string
		stopping    bool
		contentType string
		chunked     bool
		smallBody   bool
		want        int
	}{
		{"stopping wins with content length", true, otelContentType, false, false, http.StatusServiceUnavailable},
		{"stopping wins chunked", true, "application/json", true, false, http.StatusServiceUnavailable},
		{"content type wins with content length", false, "application/json", false, false, http.StatusUnsupportedMediaType},
		{"content type wins chunked", false, "application/json", true, false, http.StatusUnsupportedMediaType},
		{"size rejected with content length", false, otelContentType, false, false, http.StatusRequestEntityTooLarge},
		{"declared size rejected with content length", false, otelContentType, false, true, http.StatusRequestEntityTooLarge},
		{"size rejected chunked", false, otelContentType, true, false, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newTestReceiver(t, clk, newFakeLookup())
			if tc.stopping {
				r.markStopping()
			}
			dispatcher := newTelemetryDispatcher(t, r)
			body := oversized
			if tc.smallBody {
				body = []byte("small")
			}
			req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.smallBody {
				req.ContentLength = int64(len(oversized))
			}
			if tc.chunked {
				req.ContentLength = -1
				req.TransferEncoding = []string{"chunked"}
			}
			recorder := dispatchRequest(t, dispatcher, req)
			wantMessage := "request body too large"
			switch tc.want {
			case http.StatusServiceUnavailable:
				wantMessage = "the service is stopping"
			case http.StatusUnsupportedMediaType:
				wantMessage = "unsupported Content-Type"
			}
			assertOTLPStatus(t, recorder, tc.want, wantMessage)
		})
	}
}

// TestReceiveRejectsOverlongSessionKey checks that an oversized session key is
// treated as missing and never kept in staging, the session cache or a bucket.
func TestReceiveRejectsOverlongSessionKey(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	r, _ := newTestReceiver(t, clk, lookup)
	key := strings.Repeat("k", 1<<20)
	recorder := postOTLP(t, r, otelLogsPath, signalLogs, userPromptLogs(t, key, 1, 1, clk.Now()), nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 1 || !strings.Contains(info.message, dropNoSessionKey) {
		t.Fatalf("response = %+v, want 200 with one no-session-key drop", info)
	}
	queue, staging, drops := stateCounts(r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
	}
	if drops[dropNoSessionKey] != 1 {
		t.Fatalf("no-session-key drops = %d, want 1", drops[dropNoSessionKey])
	}
	r.mu.Lock()
	buckets := len(r.state.limiter.buckets)
	cached := len(r.state.sessions.snapshot())
	r.mu.Unlock()
	if buckets != 0 || cached != 0 {
		t.Fatalf("buckets/cached = %d/%d, want 0/0", buckets, cached)
	}
}

// TestReceiveRateLimiterBucketsBoundedUnderConcurrentRequests checks that
// concurrent requests with 18000 distinct session keys keep the token bucket
// count and key bytes bounded, both when records queue and when staging is full
// and records are rejected as buffer-full.
func TestReceiveRateLimiterBucketsBoundedUnderConcurrentRequests(t *testing.T) {
	t.Parallel()
	const (
		requests   = 3
		perRequest = 6000
		totalKeys  = requests * perRequest
		maxBuckets = 4096
		maxKeyLen  = 256
	)
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)
	keyAt := func(request, index int) string {
		return fmt.Sprintf("bulk-%d-%d", request, index)
	}
	bodies := make([][]byte, requests)
	for r := 0; r < requests; r++ {
		resources := make([]*logsv1.ResourceLogs, perRequest)
		for i := 0; i < perRequest; i++ {
			resources[i] = resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
				"devflow.session": anyString(keyAt(r, i)),
			}), testLogRecord("user_prompt", int64(i+1), at, nil))
		}
		bodies[r] = logsRequestBytes(t, resources...)
	}
	send := func(r *receiver) []*httptest.ResponseRecorder {
		recorders := make([]*httptest.ResponseRecorder, requests)
		var wg sync.WaitGroup
		for i := range bodies {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(bodies[index]))
				req.Header.Set("Content-Type", otelContentType)
				recorders[index] = serveWithBareContext(r, req, signalLogs)
			}(i)
		}
		wg.Wait()
		return recorders
	}
	checkBuckets := func(t *testing.T, r *receiver) {
		t.Helper()
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.state.limiter.buckets) > maxBuckets {
			t.Fatalf("bucket count = %d, want at most %d", len(r.state.limiter.buckets), maxBuckets)
		}
		if r.state.limiter.order.Len() != len(r.state.limiter.buckets) {
			t.Fatalf("bucket order length = %d, want %d", r.state.limiter.order.Len(), len(r.state.limiter.buckets))
		}
		totalKeyBytes := 0
		for key := range r.state.limiter.buckets {
			totalKeyBytes += len(key)
			if len(key) > maxKeyLen {
				t.Fatalf("bucket key length = %d, want at most %d", len(key), maxKeyLen)
			}
		}
		if totalKeyBytes > maxBuckets*maxKeyLen {
			t.Fatalf("bucket key bytes = %d, want at most %d", totalKeyBytes, maxBuckets*maxKeyLen)
		}
	}

	t.Run("registered keys queue", func(t *testing.T) {
		lookup := newFakeLookup()
		nextID := session.SessionID(1)
		for r := 0; r < requests; r++ {
			for i := 0; i < perRequest; i++ {
				lookup.set(keyAt(r, i), nextID)
				nextID++
			}
		}
		r, _ := newTestReceiver(t, clk, lookup)
		recorders := send(r)
		for i, recorder := range recorders {
			if info := decodeLogsPartial(t, recorder); info.status != http.StatusOK || info.rejected != 0 {
				t.Fatalf("request %d response = %+v, want 200 without partial success", i, info)
			}
		}
		queue, staging, _ := stateCounts(r)
		if queue != totalKeys || staging != 0 {
			t.Fatalf("queue/staging = %d/%d, want %d/0", queue, staging, totalKeys)
		}
		checkBuckets(t, r)
	})

	t.Run("unregistered keys buffer full", func(t *testing.T) {
		r, _ := newTestReceiver(t, clk, newFakeLookup())
		recorders := send(r)
		rejected := int64(0)
		for i, recorder := range recorders {
			info := decodeLogsPartial(t, recorder)
			if info.status != http.StatusOK {
				t.Fatalf("request %d status = %d, want 200; body %s", i, info.status, info.body)
			}
			if !strings.Contains(info.message, dropBufferFull) {
				t.Errorf("request %d message = %q, want %s", i, info.message, dropBufferFull)
			}
			rejected += info.rejected
		}
		wantRejected := int64(totalKeys - stagingMaxRecords)
		if rejected != wantRejected {
			t.Fatalf("buffer-full rejected = %d, want %d", rejected, wantRejected)
		}
		queue, staging, drops := stateCounts(r)
		if queue != 0 || staging != stagingMaxRecords {
			t.Fatalf("queue/staging = %d/%d, want 0/%d", queue, staging, stagingMaxRecords)
		}
		if drops[dropBufferFull] != int(totalKeys-stagingMaxRecords) {
			t.Fatalf("pending buffer-full drops = %d, want %d; all %+v",
				drops[dropBufferFull], totalKeys-stagingMaxRecords, drops)
		}
		checkBuckets(t, r)
	})
}

// TestReceiveLookupErrorKeepsRequestDrops checks that request-time drop counts
// are stored even when the session lookup returns 500.
func TestReceiveLookupErrorKeepsRequestDrops(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.setError(fmt.Errorf("lookup failed"))
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	keyed := make([]*logsv1.LogRecord, 0, 9999)
	for i := 0; i < 9998; i++ {
		keyed = append(keyed, testLogRecord("user_prompt", int64(i+1), at, nil))
	}
	keyed = append(keyed, testLogRecord("safety_event", 9999, at, nil))
	tail := []*logsv1.LogRecord{
		testLogRecord("user_prompt", 10001, at, nil),
		testLogRecord("user_prompt", 10002, at, nil),
		testLogRecord("user_prompt", 10003, at, nil),
	}
	body := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("secret-key"),
		}), keyed...),
		resourceLogs(resourceWithAttrs(nil), testLogRecord("user_prompt", 10000, at, nil)),
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("secret-key"),
		}), tail...),
	)
	dispatcher := newTelemetryDispatcher(t, r)
	recorder := dispatchOTLP(t, dispatcher, otelLogsPath, body, nil)
	assertOTLPStatus(t, recorder, http.StatusInternalServerError, "internal service error")
	assertNoResponseText(t, recorder, "secret-key", "lookup failed")
	queue, staging, drops := stateCounts(r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
	}
	want := map[string]int{dropTooMany: 3, dropNoSessionKey: 1, dropNotKept: 1}
	if len(drops) != len(want) {
		t.Fatalf("pending drops = %+v, want %+v", drops, want)
	}
	for reason, count := range want {
		if drops[reason] != count {
			t.Errorf("pending drop %s = %d, want %d", reason, drops[reason], count)
		}
	}
}

// TestReceiveCanceledLookupKeepsRequestDrops checks that request-time drop
// counts are stored when the request context is canceled during the session
// lookup and the handler answers 500.
func TestReceiveCanceledLookupKeepsRequestDrops(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	lookup.set("cancel-key", 9)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lookup.onCall = func(*gorm.DB, string) { cancel() }
	r, _ := newTestReceiver(t, clk, lookup)
	at := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)
	body := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("cancel-key"),
		}), testLogRecord("user_prompt", 1, at, nil), testLogRecord("safety_event", 2, at, nil)),
		resourceLogs(resourceWithAttrs(nil), testLogRecord("user_prompt", 3, at, nil)),
	)
	dispatcher := newTelemetryDispatcher(t, r)
	req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", otelContentType)
	req = req.WithContext(ctx)
	recorder := dispatchRequest(t, dispatcher, req)
	assertOTLPStatus(t, recorder, http.StatusInternalServerError, "internal service error")
	assertNoResponseText(t, recorder, "cancel-key")
	queue, staging, drops := stateCounts(r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
	}
	if drops[dropNotKept] != 1 || drops[dropNoSessionKey] != 1 {
		t.Fatalf("pending drops = %+v, want not-kept 1 and no-session-key 1", drops)
	}
}

func TestReceiveMetricsPartialSuccessField(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	lookup := newFakeLookup()
	r, _ := newTestReceiver(t, clk, lookup)
	at := clk.Now()
	body := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(nil),
		gaugeMetric("claude_code.commit.count", numberDataPoint(at, at, 1, nil), numberDataPoint(at, at, 2, nil))))
	recorder := postOTLP(t, r, otelMetricsPath, signalMetrics, body, nil)
	info := decodeMetricsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 2 || !strings.Contains(info.message, dropNoSessionKey) {
		t.Fatalf("response = %+v, want 200 with 2 rejected data points", info)
	}
	if info.contentType != otelContentType {
		t.Errorf("Content-Type = %q", info.contentType)
	}
}
