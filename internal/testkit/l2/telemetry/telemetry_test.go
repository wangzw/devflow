package telemetry

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestTelemetryReceiveHTTP checks OTLP response codes, gzip decoding, partial
// success for missing session keys, and not-kept accounting over HTTP.
func TestTelemetryReceiveHTTP(t *testing.T) {
	h := newTelemetryHarness(t)
	defer stopHarnessWithClock(t, h)
	base := h.Clock().Now()

	t.Run("wrong content type", func(t *testing.T) {
		response := rawPost(t, h, otelLogsPath, map[string]string{"Content-Type": "application/json"}, userPromptLogs(t, 1, 1, base))
		decodeOTLPStatus(t, response, http.StatusUnsupportedMediaType, "unsupported Content-Type")
	})
	t.Run("oversized body", func(t *testing.T) {
		body := make([]byte, (4<<20)+1)
		response := rawPost(t, h, otelLogsPath, map[string]string{"Content-Type": "application/x-protobuf"}, body)
		decodeOTLPStatus(t, response, http.StatusRequestEntityTooLarge, "request body too large")
	})
	t.Run("unparseable protobuf", func(t *testing.T) {
		noKey := h.Connect("")
		result := noKey.Export("logs", []byte{0xff, 0xff, 0xff}, false)
		if result.Err != nil || result.Status != http.StatusBadRequest {
			t.Fatalf("export = %+v, want status 400", result)
		}
	})
	t.Run("invalid protobuf payload", func(t *testing.T) {
		response := rawPost(t, h, otelLogsPath, map[string]string{"Content-Type": "application/x-protobuf"}, []byte{0xff, 0xff, 0xff})
		decodeOTLPStatus(t, response, http.StatusBadRequest, "invalid request payload")
	})
	t.Run("invalid gzip body", func(t *testing.T) {
		response := rawPost(t, h, otelLogsPath, map[string]string{
			"Content-Type":     "application/x-protobuf",
			"Content-Encoding": "gzip",
		}, []byte("not gzip"))
		decodeOTLPStatus(t, response, http.StatusBadRequest, "invalid request payload")
	})

	registered := h.Session("", "engineer-http")
	sessionID := sessionIDByName(t, h.DB(), "engineer-http")
	at := base.Add(-time.Minute)

	t.Run("gzip success", func(t *testing.T) {
		result := registered.Export("logs", userPromptLogs(t, 2, 1, at), true)
		if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
			t.Fatalf("export = %+v, want 200 without partial success", result)
		}
	})

	t.Run("no session key partial success", func(t *testing.T) {
		noKey := h.Connect("")
		metrics := noKey.Export("metrics", commitMetrics(t, base, at, 2), false)
		if metrics.Err != nil || metrics.Status != http.StatusOK || metrics.PartialSuccess == nil {
			t.Fatalf("metrics export = %+v, want 200 with partial success", metrics)
		}
		if metrics.PartialSuccess.Rejected != 2 || !strings.Contains(metrics.PartialSuccess.Message, "no-session-key") {
			t.Errorf("metrics partial success = %+v, want 2 no-session-key", metrics.PartialSuccess)
		}
		logs := noKey.Export("logs", userPromptLogs(t, 1, 1, at), false)
		if logs.Err != nil || logs.Status != http.StatusOK || logs.PartialSuccess == nil {
			t.Fatalf("logs export = %+v, want 200 with partial success", logs)
		}
		if logs.PartialSuccess.Rejected != 1 || !strings.Contains(logs.PartialSuccess.Message, "no-session-key") {
			t.Errorf("logs partial success = %+v, want 1 no-session-key", logs.PartialSuccess)
		}
	})

	t.Run("not kept accepted and recorded", func(t *testing.T) {
		body := logsBody(t, resourceLogs(nil,
			logRecord("user_prompt", 3, at, nil),
			logRecord("safety_event", 4, at, nil),
		))
		result := registered.Export("logs", body, false)
		if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
			t.Fatalf("export = %+v, want 200 without partial success", result)
		}
	})

	flushTelemetry(t, h)

	events := telemetryEvents(t, h.DB(), sessionID)
	if len(events) != 3 {
		t.Fatalf("stored events = %+v, want 3 user_prompt events", events)
	}
	for _, event := range events {
		if !event.ReceivedAt.Equal(base) {
			t.Errorf("event %d received_at = %v, want arrival %v", event.ID, event.ReceivedAt, base)
		}
		if !event.At.Equal(at) {
			t.Errorf("event %d at = %v, want %v", event.ID, event.At, at)
		}
	}
	for _, event := range telemetryEvents(t, h.DB(), 0) {
		if event.Sequence == 4 {
			t.Fatalf("safety_event was stored: %+v", event)
		}
	}
	drops := telemetryDropCounts(t, h.DB())
	if drops["no-session-key"] != 3 {
		t.Errorf("no-session-key drops = %d, want 3", drops["no-session-key"])
	}
	if drops["not-kept"] != 1 {
		t.Errorf("not-kept drops = %d, want 1", drops["not-kept"])
	}
}

// TestTelemetryReceiveSessionAttribution checks delayed registration and that
// displaced session keys stay attributed to the same session.
func TestTelemetryReceiveSessionAttribution(t *testing.T) {
	h := newTelemetryHarness(t)
	defer stopHarnessWithClock(t, h)
	base := h.Clock().Now()

	t.Run("registration after export attributes original arrival", func(t *testing.T) {
		ghost := h.Connect("late-key")
		result := ghost.Export("logs", userPromptLogs(t, 1, 1, base.Add(-time.Minute)), false)
		if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
			t.Fatalf("export before registration = %+v", result)
		}
		advanceTelemetry(t, h, 2*time.Minute)
		if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
			t.Fatalf("events written before registration: %+v", events)
		}
		ghost.Do(t, "session.register", map[string]any{
			"name":     "engineer-late",
			"takeover": true,
		}, nil)
		flushTelemetry(t, h)
		lateID := sessionIDByName(t, h.DB(), "engineer-late")
		events := telemetryEvents(t, h.DB(), lateID)
		if len(events) != 1 || events[0].Sequence != 1 {
			t.Fatalf("events after registration = %+v, want one sequence 1", events)
		}
		if !events[0].ReceivedAt.Equal(base) {
			t.Errorf("received_at = %v, want original arrival %v", events[0].ReceivedAt, base)
		}
	})

	t.Run("displaced key stays with same session", func(t *testing.T) {
		first := h.Session("", "engineer-displaced")
		oldKey := first.Key()
		second := h.Session("", "engineer-displaced")
		if oldKey == second.Key() {
			t.Fatalf("takeover kept the same key %q", oldKey)
		}
		at := h.Clock().Now().Add(-time.Minute)
		if result := first.Export("logs", userPromptLogs(t, 1, 2, at), false); result.Err != nil || result.Status != http.StatusOK {
			t.Fatalf("export with displaced key = %+v", result)
		}
		if result := second.Export("logs", userPromptLogs(t, 1, 3, at), false); result.Err != nil || result.Status != http.StatusOK {
			t.Fatalf("export with current key = %+v", result)
		}
		flushTelemetry(t, h)
		sessionID := sessionIDByName(t, h.DB(), "engineer-displaced")
		events := telemetryEvents(t, h.DB(), sessionID)
		if len(events) != 2 || events[0].Sequence != 2 || events[1].Sequence != 3 {
			t.Fatalf("events for displaced/current keys = %+v, want sequences 2 and 3", events)
		}
	})
}

// TestTelemetryReceiveUnregisteredExpiry checks that staged telemetry for a
// never-registered key expires as unregistered drops.
func TestTelemetryReceiveUnregisteredExpiry(t *testing.T) {
	h := newTelemetryHarness(t)
	defer stopHarnessWithClock(t, h)
	base := h.Clock().Now()
	ghost := h.Connect("never-registered")
	result := ghost.Export("logs", userPromptLogs(t, 2, 1, base.Add(-time.Minute)), false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("export = %+v, want 200 without partial success", result)
	}
	advanceTelemetry(t, h, 10*time.Minute)
	if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
		t.Fatalf("expired staging created events: %+v", events)
	}
	runs := telemetryRunCount(t, h)
	if runs != 0 {
		t.Fatalf("expired staging created %d runs, want 0", runs)
	}
	drops := telemetryDropCounts(t, h.DB())
	if drops["unregistered"] != 2 {
		t.Fatalf("unregistered drops = %+v, want 2", drops)
	}
}

// TestTelemetryReceiveTooManyAndRateLimited checks request-time too-many and
// rate-limited partial success counts and stored drops.
func TestTelemetryReceiveTooManyAndRateLimited(t *testing.T) {
	h := newTelemetryHarness(t)
	defer stopHarnessWithClock(t, h)
	base := h.Clock().Now()
	session := h.Session("", "engineer-drops")
	key := session.Key()
	result := session.Export("logs", userPromptLogs(t, 10001, 1, base.Add(-time.Minute)), false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess == nil {
		t.Fatalf("export = %+v, want 200 with partial success", result)
	}
	if result.PartialSuccess.Rejected != 7001 {
		t.Fatalf("rejected = %d, want 7001", result.PartialSuccess.Rejected)
	}
	message := result.PartialSuccess.Message
	for _, want := range []string{"too-many=1", "rate-limited=7000"} {
		if !strings.Contains(message, want) {
			t.Errorf("partial success message %q does not contain %q", message, want)
		}
	}
	if strings.Contains(message, key) {
		t.Errorf("partial success message contains session key: %q", message)
	}
	stopHarnessWithClock(t, h)
	drops := telemetryDropCounts(t, h.DB())
	if drops["too-many"] != 1 || drops["rate-limited"] != 7000 {
		t.Fatalf("drops = %+v, want too-many 1 and rate-limited 7000", drops)
	}
}

// TestTelemetryReceiveBufferFullAndStopped checks staging overflow in partial
// success and stopped accounting of staged records at shutdown.
func TestTelemetryReceiveBufferFullAndStopped(t *testing.T) {
	h := newTelemetryHarness(t)
	base := h.Clock().Now()
	ghostOne := h.Connect("ghost-buffer-one")
	ghostTwo := h.Connect("ghost-buffer-two")
	at := base.Add(-time.Minute)
	first := ghostOne.Export("logs", userPromptLogs(t, 3000, 1, at), false)
	if first.Err != nil || first.Status != http.StatusOK || first.PartialSuccess != nil {
		t.Fatalf("first staged export = %+v, want 200 without partial success", first)
	}
	second := ghostTwo.Export("logs", userPromptLogs(t, 3000, 1, at), false)
	if second.Err != nil || second.Status != http.StatusOK || second.PartialSuccess == nil {
		t.Fatalf("second staged export = %+v, want 200 with partial success", second)
	}
	if second.PartialSuccess.Rejected != 1000 {
		t.Fatalf("buffer-full rejected = %d, want 1000", second.PartialSuccess.Rejected)
	}
	if !strings.Contains(second.PartialSuccess.Message, "buffer-full=1000") {
		t.Errorf("partial success message = %q, want buffer-full=1000", second.PartialSuccess.Message)
	}
	if strings.Contains(second.PartialSuccess.Message, ghostOne.Key()) ||
		strings.Contains(second.PartialSuccess.Message, ghostTwo.Key()) {
		t.Errorf("partial success message contains session key: %q", second.PartialSuccess.Message)
	}
	stopHarnessWithClock(t, h)
	drops := telemetryDropCounts(t, h.DB())
	if drops["buffer-full"] != 1000 || drops["stopped"] != 5000 {
		t.Fatalf("drops = %+v, want buffer-full 1000 and stopped 5000", drops)
	}
}

// TestTelemetryReceiveQueueFull checks that requests beyond the queue limit
// report queue-full and persist the matching drops.
func TestTelemetryReceiveQueueFull(t *testing.T) {
	h := newTelemetryHarness(t)
	base := h.Clock().Now()
	at := base.Add(-time.Minute)
	const keys = 17
	const recordsPerKey = 3000
	totalRejected := int64(0)
	for i := 0; i < keys; i++ {
		session := h.Session("", fmt.Sprintf("engineer-queue-%d", i))
		result := session.Export("logs", userPromptLogs(t, recordsPerKey, 1, at), false)
		if result.Err != nil || result.Status != http.StatusOK {
			t.Fatalf("key %d export = %+v", i, result)
		}
		if i < keys-1 {
			if result.PartialSuccess != nil {
				t.Fatalf("key %d unexpected partial success: %+v", i, result.PartialSuccess)
			}
			continue
		}
		if result.PartialSuccess == nil {
			t.Fatalf("last key export = %+v, want partial success", result)
		}
		if result.PartialSuccess.Rejected < 800 || result.PartialSuccess.Rejected > 1000 {
			t.Fatalf("queue-full rejected = %d, want between 800 and 1000", result.PartialSuccess.Rejected)
		}
		if !strings.Contains(result.PartialSuccess.Message, "queue-full=") {
			t.Errorf("partial success message = %q, want queue-full", result.PartialSuccess.Message)
		}
		if strings.Contains(result.PartialSuccess.Message, session.Key()) {
			t.Errorf("partial success message contains session key: %q", result.PartialSuccess.Message)
		}
		totalRejected = result.PartialSuccess.Rejected
	}
	late := h.Session("", "engineer-queue-registration")
	_ = late.Notifications(0)
	lateResult := late.Export("logs", userPromptLogs(t, 1, 1, at), false)
	if lateResult.Err != nil || lateResult.Status != http.StatusOK || lateResult.PartialSuccess == nil {
		t.Fatalf("late export while queue full = %+v, want 200 with partial success", lateResult)
	}
	if lateResult.PartialSuccess.Rejected != 1 || !strings.Contains(lateResult.PartialSuccess.Message, "queue-full=1") {
		t.Fatalf("late partial success = %+v, want queue-full=1", lateResult.PartialSuccess)
	}
	if strings.Contains(lateResult.PartialSuccess.Message, late.Key()) {
		t.Errorf("partial success message contains session key: %q", lateResult.PartialSuccess.Message)
	}
	totalRejected += lateResult.PartialSuccess.Rejected
	stopHarnessWithClock(t, h)
	drops := telemetryDropCounts(t, h.DB())
	if drops["queue-full"] != totalRejected {
		t.Fatalf("stored queue-full = %d, want %d; all drops %+v", drops["queue-full"], totalRejected, drops)
	}
}

// TestTelemetryReceiveWriteFailedInBackground checks that a failed telemetry
// write reports nothing in the export response and counts write-failed drops.
func TestTelemetryReceiveWriteFailedInBackground(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := newTelemetryHarness(t, testkit.WithPlugins(fault.Plugin()))
	defer stopHarnessWithClock(t, h)
	session := h.Session("", "engineer-write-fail")
	h.Settle()
	base := h.Clock().Now()
	fault.Arm(1)
	result := session.Export("logs", userPromptLogs(t, 2, 1, base.Add(-time.Minute)), false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("export = %+v, want 200 without partial success", result)
	}
	flushTelemetry(t, h)
	if !fault.Fired() {
		t.Fatal("injected write fault did not fire on the telemetry batch")
	}
	flushTelemetry(t, h)
	if events := telemetryEvents(t, h.DB(), 0); len(events) != 0 {
		t.Fatalf("failed batch left events: %+v", events)
	}
	if runs := telemetryRunCount(t, h); runs != 0 {
		t.Fatalf("failed batch left %d runs, want 0", runs)
	}
	drops := telemetryDropCounts(t, h.DB())
	if drops["write-failed"] != 2 {
		t.Fatalf("write-failed drops = %+v, want 2", drops)
	}
}

func decodeOTLPStatus(t *testing.T, response rawResponse, wantStatus int, wantMessage string) *statuspb.Status {
	t.Helper()
	if response.status != wantStatus {
		t.Fatalf("status = %d, want %d; body %x", response.status, wantStatus, response.body)
	}
	if got := response.header.Get("Content-Type"); got != "application/x-protobuf" {
		t.Errorf("Content-Type = %q, want application/x-protobuf", got)
	}
	var decoded statuspb.Status
	if err := proto.Unmarshal(response.body, &decoded); err != nil {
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

func telemetryRunCount(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var count int64
	if err := h.DB().Table("telemetry_runs").Count(&count).Error; err != nil {
		t.Fatalf("count telemetry runs: %v", err)
	}
	return count
}
