// Event-stream, HTTP watch and host observation helpers built on the shared
// trainFixture process fixture. They drive the real devflow process over MCP
// events/list, events/stream and the raw SSE watch route.

package l3

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainMCPEventName            = "train.event"
	trainMCPProtocolVersion      = "2026-07-28"
	trainMCPEventsExtension      = "io.modelcontextprotocol/events"
	trainMCPSubscriptionIDKey    = "io.modelcontextprotocol/subscriptionId"
	trainMCPOpenedLog            = "mcp: an event subscription has opened"
	trainMCPEndedLog             = "mcp: an event subscription has ended"
	trainMCPRequestedBy          = "train-mcp-l3"
	trainMCPOperationTimeout     = 30 * time.Second
	trainMCPStreamLifetime       = 2 * time.Minute
	trainMCPNextTimeout          = 10 * time.Second
	trainMCPWriteFailureBound    = 5 * time.Second
	trainMCPWatchBufferCapacity  = 64
	trainMCPHeaderMismatchCode   = -32020
	trainMCPNotFoundCode         = -32023
	trainMCPForbiddenCode        = -32024
	trainMCPInvalidParamsCode    = -32602
	trainMCPMetricsOperationName = "devflow_operation_duration_seconds"
	trainMCPEventsWaitMetricName = "devflow_events_wait_seconds"
)

// trainMCPBurstFields returns the maximum-size control-byte reason and
// requested_by strings for bulk burst events. JSON escaping turns each control
// byte into six bytes, keeping each stored event near 12 KiB below train.event's
// 16 KiB trim threshold.
func trainMCPBurstFields() (string, string) {
	reason := "r" + strings.Repeat("\x01", trainMCPBurstFieldBytes-1)
	requestedBy := "b" + strings.Repeat("\x01", trainMCPBurstFieldBytes-1)
	return reason, requestedBy
}

// trainMCPWatchReadRawFrame reads one raw watch SSE frame within timeout.
func trainMCPWatchReadRawFrame(t *testing.T, conn net.Conn, reader *bufio.Reader, timeout time.Duration) trainMCPSSEFrame {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatalf("setting raw watch frame read deadline: %v", err)
	}
	frame, err := trainMCPReadSSEFrame(reader)
	if err != nil {
		t.Fatalf("reading raw watch frame within %s: %v", timeout, err)
	}
	if frame.Event != "message" {
		t.Fatalf("raw watch frame event = %q, want message", frame.Event)
	}
	if frame.ID != "" {
		t.Fatalf("raw watch frame id = %q, want empty", frame.ID)
	}
	return frame
}

// trainMCPTargetArg encodes a target branch for train.event arguments and
// train HTTP paths: a slash is written as ~.
func trainMCPTargetArg(target string) string {
	return strings.ReplaceAll(target, "/", "~")
}

// trainMCPStreamOptions returns train.event subscription options for project
// and target without a cursor or filters.
func trainMCPStreamOptions(project, target string) testkit.EventsStreamOptions {
	return testkit.EventsStreamOptions{
		Name: trainMCPEventName,
		Arguments: map[string]any{
			"project": project,
			"target":  trainMCPTargetArg(target),
		},
	}
}

// trainMCPStartProject starts the fixture, registers project with target and
// ensures the target row exists through train.status without creating events.
func trainMCPStartProject(t *testing.T, f *trainFixture, project, target string) {
	t.Helper()
	f.Start()
	f.Register(project, target)
	f.Status(project, target)
}

// trainMCPConnect opens an anonymous FakeSession against the running process.
func trainMCPConnect(t *testing.T, f *trainFixture) *testkit.FakeSession {
	t.Helper()
	return f.Connect("")
}

// trainMCPListEvents calls events/list and checks that train.event is offered.
func trainMCPListEvents(t *testing.T, session *testkit.FakeSession) *testkit.EventsListResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), trainMCPOperationTimeout)
	defer cancel()
	listed, err := session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("events/list: %v", err)
	}
	if listed.ResultType != "complete" {
		t.Errorf("events/list resultType = %q, want complete", listed.ResultType)
	}
	if listed.NextCursor != "" {
		t.Errorf("events/list nextCursor = %q, want empty", listed.NextCursor)
	}
	if trainMCPEventType(listed.Events, trainMCPEventName) == nil {
		t.Fatalf("events/list = %+v, want %s", listed.Events, trainMCPEventName)
	}
	return listed
}

func trainMCPEventType(types []testkit.EventType, name string) *testkit.EventType {
	for i := range types {
		if types[i].Name == name {
			return &types[i]
		}
	}
	return nil
}

// trainMCPEventsSchemaRequired decodes the required argument names of an event
// type input schema.
func trainMCPEventsSchemaRequired(t *testing.T, eventType *testkit.EventType) []string {
	t.Helper()
	if eventType == nil {
		t.Fatal("event type is nil")
	}
	if len(eventType.InputSchema) == 0 {
		t.Fatal("event type input schema is empty")
	}
	var schema map[string]any
	if err := json.Unmarshal(eventType.InputSchema, &schema); err != nil {
		t.Fatalf("decoding %s input schema: %v", eventType.Name, err)
	}
	raw, _ := schema["required"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// trainMCPOpenStream opens one events/stream subscription and registers its
// cleanup. The returned stream remains open until closed or test cleanup.
func trainMCPOpenStream(t *testing.T, session *testkit.FakeSession, opts testkit.EventsStreamOptions) *testkit.EventStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), trainMCPStreamLifetime)
	t.Cleanup(cancel)
	stream, err := session.OpenEventStream(ctx, opts)
	if err != nil {
		t.Fatalf("events/stream %+v: %v", opts, err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// trainMCPNextResult returns the next frame or error without failing the test.
func trainMCPNextResult(t *testing.T, stream *testkit.EventStream) (testkit.EventFrame, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), trainMCPNextTimeout)
	defer cancel()
	return stream.Next(ctx)
}

func trainMCPNext(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	frame, err := trainMCPNextResult(t, stream)
	if err != nil {
		t.Fatalf("events/stream Next: %v", err)
	}
	return frame
}

func trainMCPNextNonHeartbeat(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	for range 100 {
		frame := trainMCPNext(t, stream)
		if frame.Kind == testkit.EventFrameHeartbeat {
			continue
		}
		return frame
	}
	t.Fatal("events/stream sent only heartbeat frames")
	return testkit.EventFrame{}
}

func trainMCPExpectEOF(t *testing.T, stream *testkit.EventStream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("events/stream Next after final result = %v, want io.EOF", err)
	}
}

func trainMCPExpectActive(t *testing.T, stream *testkit.EventStream, wantCursor string, wantTruncated bool) testkit.EventFrame {
	t.Helper()
	frame := trainMCPNextNonHeartbeat(t, stream)
	if frame.Kind != testkit.EventFrameActive || frame.Active == nil {
		t.Fatalf("first frame = %+v, want active frame", frame)
	}
	if frame.SubscriptionID == "" {
		t.Fatal("active frame has an empty subscription id")
	}
	if frame.Active.Cursor != wantCursor {
		t.Errorf("active cursor = %q, want %q", frame.Active.Cursor, wantCursor)
	}
	if frame.Active.Truncated != wantTruncated {
		t.Errorf("active truncated = %v, want %v", frame.Active.Truncated, wantTruncated)
	}
	if frame.Active.HeartbeatMs <= 0 {
		t.Errorf("active heartbeatMs = %d, want positive", frame.Active.HeartbeatMs)
	}
	return frame
}

func trainMCPNextEvent(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	frame := trainMCPNextNonHeartbeat(t, stream)
	if frame.Kind != testkit.EventFrameEvent || frame.Event == nil {
		t.Fatalf("frame = %+v, want event frame", frame)
	}
	if frame.SubscriptionID == "" {
		t.Fatal("event frame has an empty subscription id")
	}
	return frame
}

func trainMCPOpenRefusal(t *testing.T, session *testkit.FakeSession, opts testkit.EventsStreamOptions, wantStatus int, wantCode int64) *testkit.EventsRefusalError {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), trainMCPOperationTimeout)
	defer cancel()
	stream, err := session.OpenEventStream(ctx, opts)
	if stream != nil {
		t.Errorf("OpenEventStream returned stream %#v, want refusal", stream)
		_ = stream.Close()
	}
	if err == nil {
		t.Fatal("OpenEventStream returned no error, want refusal")
	}
	var refusal *testkit.EventsRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("OpenEventStream error = %T %v, want *EventsRefusalError", err, err)
	}
	if refusal.HTTPStatus != wantStatus {
		t.Errorf("refusal HTTP status = %d, want %d", refusal.HTTPStatus, wantStatus)
	}
	if refusal.JSONRPCError.Code != wantCode {
		t.Errorf("refusal JSON-RPC code = %d, want %d", refusal.JSONRPCError.Code, wantCode)
	}
	if strings.TrimSpace(refusal.JSONRPCError.Message) == "" {
		t.Error("refusal message is empty")
	}
	return refusal
}

func trainMCPCanonicalJSON(t *testing.T, raw []byte, label string) string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decoding %s: %v", label, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("re-encoding %s: %v", label, err)
	}
	return string(encoded)
}

func trainMCPDecodeRawEvent(t *testing.T, raw json.RawMessage) train.Event {
	t.Helper()
	var event train.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decoding raw event %s: %v", raw, err)
	}
	if event.ID <= 0 || event.Type == "" || event.Target == "" {
		t.Fatalf("decoded raw event = %+v, want id, type and target", event)
	}
	return event
}

func trainMCPDecodeEventMap(t *testing.T, raw json.RawMessage, label string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decoding %s payload %s: %v", label, raw, err)
	}
	return payload
}

// trainMCPFrameMatchesRaw checks that a subscribed event frame carries the
// same event metadata and payload as a raw train.events event.
func trainMCPFrameMatchesRaw(t *testing.T, frame testkit.EventFrame, raw json.RawMessage, subscriptionID, label string) train.Event {
	t.Helper()
	if frame.Event == nil {
		t.Fatalf("%s frame has no Event: %+v", label, frame)
	}
	if subscriptionID != "" && frame.SubscriptionID != subscriptionID {
		t.Errorf("%s subscription id = %q, want %q", label, frame.SubscriptionID, subscriptionID)
	}
	event := trainMCPDecodeRawEvent(t, raw)
	id := strconv.FormatInt(event.ID, 10)
	if frame.Event.Name != trainMCPEventName {
		t.Errorf("%s event name = %q, want %q", label, frame.Event.Name, trainMCPEventName)
	}
	if frame.Event.EventID != id {
		t.Errorf("%s eventId = %q, want %q", label, frame.Event.EventID, id)
	}
	if frame.Event.Cursor != id {
		t.Errorf("%s cursor = %q, want %q", label, frame.Event.Cursor, id)
	}
	parsed, err := time.Parse(time.RFC3339Nano, frame.Event.Timestamp)
	if err != nil {
		t.Fatalf("parsing %s timestamp %q: %v", label, frame.Event.Timestamp, err)
	}
	wantAt := event.At.UTC()
	if !parsed.Equal(wantAt) || parsed.Location() != time.UTC {
		t.Errorf("%s timestamp = %q, want UTC time %v", label, frame.Event.Timestamp, wantAt)
	}
	if want := wantAt.Format(time.RFC3339Nano); frame.Event.Timestamp != want {
		t.Errorf("%s timestamp = %q, want %q", label, frame.Event.Timestamp, want)
	}
	if got, want := trainMCPCanonicalJSON(t, frame.Event.Data, label+" frame data"),
		trainMCPCanonicalJSON(t, raw, label+" train.events event"); got != want {
		t.Errorf("%s event payload = %s, train.events = %s", label, got, want)
	}
	return event
}

func trainMCPEventsPath(target string, query url.Values) string {
	return "/api/v1/trains/" + trainFixtureTargetPath(target) + "/events?" + query.Encode()
}

type trainMCPEventPage struct {
	Events     []json.RawMessage `json:"events"`
	NextCursor int64             `json:"next_cursor"`
	HasMore    bool              `json:"has_more"`
}

func trainMCPEventsQuery(project string, since, until int64, limit int) url.Values {
	query := url.Values{}
	if project != "" {
		query.Set("project", project)
	}
	query.Set("since", strconv.FormatInt(since, 10))
	if until > 0 {
		query.Set("until", strconv.FormatInt(until, 10))
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	return query
}

func trainMCPTryEventsPage(f *trainFixture, project, target string, since, until int64, limit int) (trainMCPEventPage, int, []byte) {
	path := trainMCPEventsPath(target, trainMCPEventsQuery(project, since, until, limit))
	//nolint:bodyclose // DoRequest reads and closes the response body.
	res, err := f.DoRequest(http.MethodGet, path, nil, nil)
	if err != nil {
		return trainMCPEventPage{}, 0, []byte(err.Error())
	}
	if res.Status != http.StatusOK {
		return trainMCPEventPage{}, res.Status, res.Body
	}
	var page trainMCPEventPage
	if err := json.Unmarshal(res.Body, &page); err != nil {
		return trainMCPEventPage{}, res.Status, res.Body
	}
	return page, res.Status, res.Body
}

func trainMCPEventsPage(t *testing.T, f *trainFixture, project, target string, since, until int64, limit int) trainMCPEventPage {
	t.Helper()
	page, status, body := trainMCPTryEventsPage(f, project, target, since, until, limit)
	if status != http.StatusOK {
		t.Fatalf("train.events %s/%s since=%d until=%d limit=%d status = %d, body=%s",
			project, target, since, until, limit, status, body)
	}
	return page
}

func trainMCPAllEventsRaw(t *testing.T, f *trainFixture, project, target string) []json.RawMessage {
	t.Helper()
	page := trainMCPEventsPage(t, f, project, target, 0, 0, 1000)
	if page.HasMore {
		t.Fatalf("train.events returned has_more with limit 1000 for %s/%s", project, target)
	}
	return page.Events
}

func trainMCPFindRawByID(t *testing.T, raws []json.RawMessage, id int64) (train.Event, json.RawMessage) {
	t.Helper()
	for _, raw := range raws {
		event := trainMCPDecodeRawEvent(t, raw)
		if event.ID == id {
			return event, raw
		}
	}
	t.Fatalf("train.events has no event id %d among %d events", id, len(raws))
	return train.Event{}, nil
}

func trainMCPReadUntilEventID(t *testing.T, stream *testkit.EventStream, wantID, subscriptionID string) []testkit.EventFrame {
	t.Helper()
	var frames []testkit.EventFrame
	for {
		frame := trainMCPNextEvent(t, stream)
		if subscriptionID != "" && frame.SubscriptionID != subscriptionID {
			t.Errorf("event subscription id = %q, want %q", frame.SubscriptionID, subscriptionID)
		}
		frames = append(frames, frame)
		if frame.Event.EventID == wantID {
			return frames
		}
		if len(frames) > 1000 {
			t.Fatalf("subscription did not reach event %s after %d events", wantID, len(frames))
		}
	}
}

func trainMCPPause(t *testing.T, f *trainFixture, project, target, reason string) {
	t.Helper()
	if len(reason) > 1024 {
		t.Fatalf("pause reason is %d bytes, want at most 1024", len(reason))
	}
	path := trainFixtureProjectPath("/api/v1/trains/"+trainFixtureTargetPath(target)+"/pause", project)
	res := f.Request(http.MethodPost, path, nil, map[string]any{
		"reason":       reason,
		"requested_by": trainMCPRequestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.pause %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
}

func trainMCPResume(t *testing.T, f *trainFixture, project, target, reason string) {
	t.Helper()
	path := trainFixtureProjectPath("/api/v1/trains/"+trainFixtureTargetPath(target)+"/resume", project)
	res := f.Request(http.MethodPost, path, nil, map[string]any{
		"reason":       reason,
		"requested_by": trainMCPRequestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.resume %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
}

func trainMCPCancelSegment(t *testing.T, f *trainFixture, project string, segmentID int64, reason string) train.CancelResponse {
	t.Helper()
	path := trainFixtureProjectPath("/api/v1/trains/segments/"+strconv.FormatInt(segmentID, 10)+"/cancel", project)
	res := f.Request(http.MethodPost, path, nil, map[string]any{
		"reason":       reason,
		"requested_by": trainMCPRequestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.cancel segment %d answered %d: %s", segmentID, res.Status, res.Body)
	}
	var out train.CancelResponse
	res.DecodeJSON(t, &out)
	return out
}

func trainMCPSubmitResult(t *testing.T, f *trainFixture, project string, body map[string]any) trainFixtureResponse {
	t.Helper()
	if _, ok := body["target"]; !ok {
		body["target"] = f.Target(project)
	}
	path := trainFixtureProjectPath("/api/v1/trains/submit", project)
	return f.Request(http.MethodPost, path, nil, body)
}

func trainMCPSubmit(t *testing.T, f *trainFixture, project string, body map[string]any) train.SubmitResponse {
	t.Helper()
	res := trainMCPSubmitResult(t, f, project, body)
	if res.Status != http.StatusOK {
		t.Fatalf("train.submit %+v answered %d: %s", body, res.Status, res.Body)
	}
	var out train.SubmitResponse
	res.DecodeJSON(t, &out)
	return out
}

func trainMCPTargetRow(t *testing.T, f *trainFixture, target string) (targetHead, nextBase, lastLanded string, valid, found bool) {
	t.Helper()
	var count int
	if err := f.DB().QueryRow(`SELECT COUNT(*) FROM train_targets WHERE target = ?`, target).Scan(&count); err != nil {
		t.Fatalf("counting train_targets for %q: %v", target, err)
	}
	if count == 0 {
		return "", "", "", false, false
	}
	var validInt int
	if err := f.DB().QueryRow(
		`SELECT target_head, next_base, last_landed_head, (invalid_at IS NULL) FROM train_targets WHERE target = ?`,
		target,
	).Scan(&targetHead, &nextBase, &lastLanded, &validInt); err != nil {
		t.Fatalf("reading train_targets row for %q: %v", target, err)
	}
	return targetHead, nextBase, lastLanded, validInt == 1, true
}

type trainMCPSSEFrame struct {
	Event string
	ID    string
	Data  string
}

func trainMCPReadSSEFrame(reader *bufio.Reader) (trainMCPSSEFrame, error) {
	var frame trainMCPSSEFrame
	var data []string
	sawField := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return trainMCPSSEFrame{}, err
		}
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if !sawField {
				continue
			}
			frame.Data = strings.Join(data, "\n")
			return frame, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, ok := strings.Cut(line, ":")
		if !ok {
			return trainMCPSSEFrame{}, fmt.Errorf("malformed SSE line %q", line)
		}
		value = strings.TrimPrefix(value, " ")
		sawField = true
		switch field {
		case "event":
			frame.Event = value
		case "id":
			frame.ID = value
		case "data":
			data = append(data, value)
		default:
			return trainMCPSSEFrame{}, fmt.Errorf("unexpected SSE field %q", field)
		}
	}
}

type trainMCPRawActive struct {
	SubscriptionID string
	Cursor         string
	Truncated      bool
	HeartbeatMs    int64
}

func trainMCPRawStreamParams(project, target string, cursor *string) map[string]any {
	params := map[string]any{
		"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion": trainMCPProtocolVersion,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{
				"extensions": map[string]any{trainMCPEventsExtension: map[string]any{}},
			},
			"io.modelcontextprotocol/clientInfo": map[string]any{
				"name":    "devflow-testkit",
				"version": "1",
			},
		},
		"name": trainMCPEventName,
		"arguments": map[string]any{
			"project": project,
			"target":  trainMCPTargetArg(target),
		},
	}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	return params
}

func trainMCPDialRawStream(t *testing.T, f *trainFixture, project, target string, cursor *string, rcvbuf int) (net.Conn, *http.Response, *bufio.Reader, trainMCPRawActive) {
	t.Helper()
	address := strings.TrimPrefix(f.URL(), "http://")
	dialer := net.Dialer{Timeout: trainMCPOperationTimeout}
	if rcvbuf > 0 {
		dialer.Control = func(_, _ string, raw syscall.RawConn) error {
			var optionErr error
			if err := raw.Control(func(fd uintptr) {
				optionErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, rcvbuf)
			}); err != nil {
				return err
			}
			return optionErr
		}
	}
	conn, err := dialer.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dialing raw event stream client: %v", err)
	}
	closeConn := func() { _ = conn.Close() }
	if deadlineErr := conn.SetWriteDeadline(time.Now().Add(trainMCPOperationTimeout)); deadlineErr != nil {
		closeConn()
		t.Fatalf("setting raw event stream write deadline: %v", deadlineErr)
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "events-1",
		"method":  "events/stream",
		"params":  trainMCPRawStreamParams(project, target, cursor),
	})
	if err != nil {
		closeConn()
		t.Fatalf("encoding raw event stream request: %v", err)
	}
	requestText := fmt.Sprintf(
		"POST /mcp HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"+
			"Accept: application/json, text/event-stream\r\nMcp-Protocol-Version: %s\r\n"+
			"Mcp-Method: events/stream\r\nMcp-Name: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
		address, trainMCPProtocolVersion, trainMCPEventName, len(payload))
	if _, writeErr := io.WriteString(conn, requestText); writeErr != nil {
		closeConn()
		t.Fatalf("writing raw event stream request headers: %v", writeErr)
	}
	if _, writeErr := conn.Write(payload); writeErr != nil {
		closeConn()
		t.Fatalf("writing raw event stream request body: %v", writeErr)
	}
	if deadlineErr := conn.SetWriteDeadline(time.Time{}); deadlineErr != nil {
		closeConn()
		t.Fatalf("clearing raw event stream write deadline: %v", deadlineErr)
	}
	if deadlineErr := conn.SetReadDeadline(time.Now().Add(trainMCPOperationTimeout)); deadlineErr != nil {
		closeConn()
		t.Fatalf("setting raw event stream read deadline: %v", deadlineErr)
	}
	headerReader := bufio.NewReader(conn)
	request, err := http.NewRequest(http.MethodPost, f.URL()+"/mcp", nil)
	if err != nil {
		closeConn()
		t.Fatalf("building raw event stream request: %v", err)
	}
	response, err := http.ReadResponse(headerReader, request)
	if err != nil {
		closeConn()
		t.Fatalf("reading raw event stream response headers: %v", err)
	}
	fail := func(format string, args ...any) {
		_ = response.Body.Close()
		closeConn()
		t.Fatalf(format, args...)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		fail("raw event stream status = %d, body=%s", response.StatusCode, body)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		fail("raw event stream Content-Type = %q, want text/event-stream", contentType)
	}
	if cacheControl := response.Header.Get("Cache-Control"); cacheControl != "no-cache, no-transform" {
		fail("raw event stream Cache-Control = %q, want no-cache, no-transform", cacheControl)
	}
	if buffering := response.Header.Get("X-Accel-Buffering"); buffering != "no" {
		fail("raw event stream X-Accel-Buffering = %q, want no", buffering)
	}
	bodyReader := bufio.NewReader(response.Body)
	frame, err := trainMCPReadSSEFrame(bodyReader)
	if err != nil {
		fail("reading raw event stream active frame: %v", err)
	}
	if frame.Event != "" || frame.ID != "" {
		fail("raw active frame event/id = %q/%q, want empty", frame.Event, frame.ID)
	}
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  struct {
			Cursor      string         `json:"cursor"`
			Truncated   bool           `json:"truncated"`
			HeartbeatMs int64          `json:"heartbeatMs"`
			Meta        map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if decodeErr := json.Unmarshal([]byte(frame.Data), &envelope); decodeErr != nil {
		fail("decoding raw active frame %q: %v", frame.Data, decodeErr)
	}
	if envelope.JSONRPC != "2.0" || envelope.Method != "notifications/events/active" {
		fail("raw active frame = %+v, want jsonrpc 2.0 notifications/events/active", envelope)
	}
	subscriptionID, _ := envelope.Params.Meta[trainMCPSubscriptionIDKey].(string)
	if subscriptionID != "events-1" {
		fail("raw active subscription id = %q, want events-1", subscriptionID)
	}
	if envelope.Params.HeartbeatMs <= 0 {
		t.Errorf("raw active heartbeatMs = %d, want positive", envelope.Params.HeartbeatMs)
	}
	if deadlineErr := conn.SetReadDeadline(time.Time{}); deadlineErr != nil {
		fail("clearing raw event stream read deadline: %v", deadlineErr)
	}
	t.Cleanup(func() {
		_ = response.Body.Close()
		_ = conn.Close()
	})
	return conn, response, bodyReader, trainMCPRawActive{
		SubscriptionID: subscriptionID,
		Cursor:         envelope.Params.Cursor,
		Truncated:      envelope.Params.Truncated,
		HeartbeatMs:    envelope.Params.HeartbeatMs,
	}
}

func trainMCPRawStreamBody(t *testing.T, project, target, metaVersion string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "events-1",
		"method":  "events/stream",
		"params":  trainMCPRawStreamParams(project, target, nil),
	})
	if err != nil {
		t.Fatalf("encoding raw events/stream request: %v", err)
	}
	// Replace the protocol version in _meta when testing header/meta mismatches.
	var decoded map[string]any
	if decodeErr := json.Unmarshal(body, &decoded); decodeErr != nil {
		t.Fatalf("decoding raw events/stream request: %v", decodeErr)
	}
	params, _ := decoded["params"].(map[string]any)
	meta, _ := params["_meta"].(map[string]any)
	meta["io.modelcontextprotocol/protocolVersion"] = metaVersion
	updated, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("re-encoding raw events/stream request: %v", err)
	}
	return updated
}

func trainMCPRawPostTimeout(t *testing.T, f *trainFixture, headers map[string]string, body []byte, timeout time.Duration) (int, http.Header, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.URL()+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building raw MCP POST: %v", err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("raw MCP POST: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("reading raw MCP POST response: %v", err)
	}
	return response.StatusCode, response.Header.Clone(), data
}

func trainMCPRawPost(t *testing.T, f *trainFixture, headers map[string]string, body []byte) (int, http.Header, []byte) {
	t.Helper()
	return trainMCPRawPostTimeout(t, f, headers, body, trainMCPOperationTimeout)
}

type trainMCPWatchReadyFrame struct {
	Type       string    `json:"type"`
	Target     string    `json:"target"`
	Cursor     int64     `json:"cursor"`
	ObservedAt time.Time `json:"observed_at"`
}

func trainMCPWatchPath(project, target string) string {
	return trainFixtureProjectPath("/api/v1/trains/"+trainFixtureTargetPath(target)+"/watch", project)
}

func trainMCPWatchDialRaw(t *testing.T, f *trainFixture, project, target string, rcvbuf int) (net.Conn, *http.Response, *bufio.Reader, trainMCPWatchReadyFrame) {
	t.Helper()
	address := strings.TrimPrefix(f.URL(), "http://")
	dialer := net.Dialer{Timeout: trainMCPOperationTimeout}
	if rcvbuf > 0 {
		dialer.Control = func(_, _ string, raw syscall.RawConn) error {
			var optionErr error
			if err := raw.Control(func(fd uintptr) {
				optionErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, rcvbuf)
			}); err != nil {
				return err
			}
			return optionErr
		}
	}
	conn, err := dialer.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dialing raw watch client: %v", err)
	}
	fail := func(format string, args ...any) {
		_ = conn.Close()
		t.Fatalf(format, args...)
	}
	if deadlineErr := conn.SetWriteDeadline(time.Now().Add(trainMCPOperationTimeout)); deadlineErr != nil {
		fail("setting raw watch write deadline: %v", deadlineErr)
	}
	path := trainMCPWatchPath(project, target)
	if _, writeErr := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nAccept: text/event-stream\r\nConnection: close\r\n\r\n", path, address); writeErr != nil {
		fail("writing raw watch request: %v", writeErr)
	}
	if deadlineErr := conn.SetWriteDeadline(time.Time{}); deadlineErr != nil {
		fail("clearing raw watch write deadline: %v", deadlineErr)
	}
	if deadlineErr := conn.SetReadDeadline(time.Now().Add(trainMCPOperationTimeout)); deadlineErr != nil {
		fail("setting raw watch header deadline: %v", deadlineErr)
	}
	request, err := http.NewRequest(http.MethodGet, f.URL()+path, nil)
	if err != nil {
		fail("building raw watch request: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		fail("reading raw watch response headers: %v", err)
	}
	fail = func(format string, args ...any) {
		_ = response.Body.Close()
		_ = conn.Close()
		t.Fatalf(format, args...)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		fail("raw watch status = %d, body=%s", response.StatusCode, body)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		fail("raw watch Content-Type = %q, want text/event-stream", contentType)
	}
	if cacheControl := response.Header.Get("Cache-Control"); cacheControl != "no-store" {
		fail("raw watch Cache-Control = %q, want no-store", cacheControl)
	}
	bodyReader := bufio.NewReader(response.Body)
	frame, err := trainMCPReadSSEFrame(bodyReader)
	if err != nil {
		fail("reading raw watch ready frame: %v", err)
	}
	if frame.Event != "message" || frame.ID != "" {
		fail("raw watch ready frame = %+v, want message without id", frame)
	}
	var ready trainMCPWatchReadyFrame
	if decodeErr := json.Unmarshal([]byte(frame.Data), &ready); decodeErr != nil {
		fail("decoding raw watch ready frame %q: %v", frame.Data, decodeErr)
	}
	if ready.Type != "ready" || ready.Target != target {
		fail("raw watch ready = %+v, want ready for %s", ready, target)
	}
	if deadlineErr := conn.SetReadDeadline(time.Time{}); deadlineErr != nil {
		fail("clearing raw watch ready deadline: %v", deadlineErr)
	}
	t.Cleanup(func() {
		_ = response.Body.Close()
		_ = conn.Close()
	})
	return conn, response, bodyReader, ready
}

func trainMCPCloseReset(t *testing.T, conn net.Conn) {
	t.Helper()
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetLinger(0); err != nil {
			t.Fatalf("setting linger 0 on raw connection: %v", err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("closing raw connection: %v", err)
	}
}

func trainMCPWatchDrainRaw(t *testing.T, conn net.Conn, response *http.Response, reader *bufio.Reader, timeout time.Duration) []trainMCPSSEFrame {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatalf("setting raw watch read deadline: %v", err)
	}
	var frames []trainMCPSSEFrame
	for {
		frame, err := trainMCPReadSSEFrame(reader)
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				t.Fatalf("raw watch stream did not end within %s; received %d frames", timeout, len(frames))
			}
			break
		}
		if frame.Event != "message" {
			t.Fatalf("raw watch frame event = %q, want message", frame.Event)
		}
		if frame.ID != "" {
			t.Fatalf("raw watch frame id = %q, want empty", frame.ID)
		}
		frames = append(frames, frame)
	}
	_ = response.Body.Close()
	_ = conn.Close()
	return frames
}

type trainMCPConnRecorder struct {
	mu         sync.Mutex
	serverPort int
	clientPort int
}

func (r *trainMCPConnRecorder) setPorts(serverPort, clientPort int) {
	r.mu.Lock()
	r.serverPort = serverPort
	r.clientPort = clientPort
	r.mu.Unlock()
}

func (r *trainMCPConnRecorder) ports() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serverPort, r.clientPort
}

func (r *trainMCPConnRecorder) requireServerInodeOpen(t *testing.T, pid int, what string) string {
	t.Helper()
	serverPort, clientPort := r.ports()
	if serverPort == 0 || clientPort == 0 {
		t.Fatalf("%s recorded no HTTP watch connection", what)
	}
	inode, open := trainMCPServerConnectionInode(t, pid, serverPort, clientPort)
	if !open {
		t.Fatalf("%s connection %d -> %d was not open on the server", what, serverPort, clientPort)
	}
	return inode
}

// trainMCPRecordedWatch is an HTTP watch connection whose client and server
// ports were recorded for server-side connection close checks.
type trainMCPRecordedWatch struct {
	response  *http.Response
	cancel    context.CancelFunc
	conns     *trainMCPConnRecorder
	transport *http.Transport
	Ready     trainMCPWatchReadyFrame
	closed    sync.Once
}

func newTrainMCPWatchClient() (*http.Client, *http.Transport, *trainMCPConnRecorder) {
	recorder := &trainMCPConnRecorder{}
	dialer := &net.Dialer{Timeout: trainMCPOperationTimeout}
	transport := &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: trainMCPOperationTimeout,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			remote, remoteOK := conn.RemoteAddr().(*net.TCPAddr)
			local, localOK := conn.LocalAddr().(*net.TCPAddr)
			if remoteOK && localOK {
				recorder.setPorts(remote.Port, local.Port)
			}
			return conn, nil
		},
	}
	return &http.Client{Transport: transport}, transport, recorder
}

func trainMCPOpenRecordedWatch(t *testing.T, f *trainFixture, project, target string) *trainMCPRecordedWatch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return trainMCPOpenRecordedWatchWithContext(t, f, project, target, ctx, cancel)
}

func trainMCPOpenRecordedWatchWithContext(t *testing.T, f *trainFixture, project, target string, ctx context.Context, cancel context.CancelFunc) *trainMCPRecordedWatch {
	t.Helper()
	client, transport, conns := newTrainMCPWatchClient()
	path := trainMCPWatchPath(project, target)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL()+path, nil)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		transport.CloseIdleConnections()
		t.Fatalf("building recorded watch request %s: %v", path, err)
	}
	response, err := client.Do(request)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		transport.CloseIdleConnections()
		t.Fatalf("opening recorded watch %s: %v", path, err)
	}
	watch := &trainMCPRecordedWatch{response: response, cancel: cancel, conns: conns, transport: transport}
	t.Cleanup(func() {
		watch.close()
		transport.CloseIdleConnections()
	})
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("recorded watch %s status = %d, body=%s", path, response.StatusCode, body)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Fatalf("recorded watch %s Content-Type = %q, want text/event-stream", path, contentType)
	}
	if cacheControl := response.Header.Get("Cache-Control"); cacheControl != "no-store" {
		t.Fatalf("recorded watch %s Cache-Control = %q, want no-store", path, cacheControl)
	}
	frame, err := trainMCPReadSSEFrame(bufio.NewReader(response.Body))
	if err != nil {
		t.Fatalf("reading recorded watch ready frame: %v", err)
	}
	if frame.Event != "message" || frame.ID != "" {
		t.Fatalf("recorded watch ready frame = %+v, want message without id", frame)
	}
	var ready trainMCPWatchReadyFrame
	if err := json.Unmarshal([]byte(frame.Data), &ready); err != nil {
		t.Fatalf("decoding recorded watch ready frame %q: %v", frame.Data, err)
	}
	if ready.Type != "ready" || ready.Target != target {
		t.Fatalf("recorded watch ready = %+v, want ready for %s", ready, target)
	}
	watch.Ready = ready
	return watch
}

func (w *trainMCPRecordedWatch) close() {
	if w == nil {
		return
	}
	w.closed.Do(func() {
		if w.cancel != nil {
			w.cancel()
		}
		if w.response != nil && w.response.Body != nil {
			_ = w.response.Body.Close()
		}
		if w.transport != nil {
			w.transport.CloseIdleConnections()
		}
	})
}

func trainMCPRuntimePID(t *testing.T, f *trainFixture) int {
	t.Helper()
	p := f.Process()
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		t.Fatal("devflow process is not running")
	}
	if p.isDone() {
		t.Fatal("devflow process exited")
	}
	return p.cmd.Process.Pid
}

func trainMCPHexPort(address string) int {
	index := strings.LastIndexByte(address, ':')
	if index < 0 {
		return -1
	}
	port, err := strconv.ParseInt(address[index+1:], 16, 32)
	if err != nil {
		return -1
	}
	return int(port)
}

func trainMCPServerFDInodes(t *testing.T, pid int) map[string]struct{} {
	t.Helper()
	fdDir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		t.Fatalf("reading server file descriptors: %v", err)
	}
	inodes := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		target, err := os.Readlink(fdDir + "/" + entry.Name())
		if err != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
			inodes[inode] = struct{}{}
		}
	}
	return inodes
}

func trainMCPServerConnectionInode(t *testing.T, pid, serverPort, clientPort int) (string, bool) {
	t.Helper()
	inodes := trainMCPServerFDInodes(t, pid)
	for _, name := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			t.Fatalf("reading server %s sockets: %v", name, err)
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			if trainMCPHexPort(fields[1]) != serverPort || trainMCPHexPort(fields[2]) != clientPort {
				continue
			}
			if _, ok := inodes[fields[9]]; ok {
				return fields[9], true
			}
		}
	}
	return "", false
}

func trainMCPRequireServerConnectionClosed(t *testing.T, pid int, inode string, timeout time.Duration) {
	t.Helper()
	trainMCPRequireServerConnectionClosedFor(t, pid, inode, "after close", timeout)
}

func trainMCPRequireServerConnectionClosedFor(t *testing.T, pid int, inode, detail string, timeout time.Duration) {
	t.Helper()
	startupWait(t, timeout, fmt.Sprintf("devflow serve to release connection socket inode %s %s", inode, detail), func() (bool, string) {
		if _, open := trainMCPServerFDInodes(t, pid)[inode]; !open {
			return true, ""
		}
		return false, fmt.Sprintf("connection socket inode %s still open", inode)
	})
}

type trainMCPLogRecord struct {
	Level  string `json:"level"`
	Msg    string `json:"msg"`
	Module string `json:"module"`
	Reason string `json:"reason"`
	Event  string `json:"event"`
	Server string `json:"server"`
}

func trainMCPLogLines(t *testing.T, f *trainFixture) []string {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(f.LogText(), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func trainMCPLogRecords(t *testing.T, f *trainFixture) []trainMCPLogRecord {
	t.Helper()
	lines := trainMCPLogLines(t, f)
	records := make([]trainMCPLogRecord, 0, len(lines))
	for i, line := range lines {
		var record trainMCPLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			if i == len(lines)-1 {
				break
			}
			t.Fatalf("decoding devflow log line %d %q: %v", i+1, line, err)
		}
		records = append(records, record)
	}
	return records
}

func trainMCPLogCount(t *testing.T, f *trainFixture, level, msg string) int {
	t.Helper()
	count := 0
	for _, record := range trainMCPLogRecords(t, f) {
		if strings.EqualFold(record.Level, level) && record.Msg == msg {
			count++
		}
	}
	return count
}

func trainMCPWaitLogAtLeast(t *testing.T, f *trainFixture, level, msg string, want int) {
	t.Helper()
	f.WaitFor(fmt.Sprintf("log record %s %q count >= %d", level, msg, want), func() bool {
		return trainMCPLogCount(t, f, level, msg) >= want
	})
}

// trainMCPIsEnvironmentalSlowStatementWarn reports whether record is speed's
// db.sqlite slow-statement timing diagnostic. Only this exact triple is ignored;
// production log levels and other WARN/ERROR assertions remain unchanged.
func trainMCPIsEnvironmentalSlowStatementWarn(record trainMCPLogRecord) bool {
	return strings.EqualFold(record.Level, "WARN") && record.Module == "db.sqlite" && record.Msg == "slow statement"
}

func trainMCPRequireNoWarnOrError(t *testing.T, f *trainFixture, since int) {
	t.Helper()
	lines := trainMCPLogLines(t, f)
	if since > len(lines) {
		since = len(lines)
	}
	var bad []string
	for _, line := range lines[since:] {
		var record trainMCPLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		if strings.EqualFold(record.Level, "WARN") || strings.EqualFold(record.Level, "ERROR") {
			if trainMCPIsEnvironmentalSlowStatementWarn(record) {
				continue
			}
			bad = append(bad, line)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("devflow log wrote %d WARN or ERROR records:\n%s", len(bad), strings.Join(bad, "\n"))
	}
}

func trainMCPMetricsResponse(t *testing.T, f *trainFixture) (trainFixtureResponse, []wi436PromSample) {
	t.Helper()
	res := f.Request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("observe.metrics answered %d: %s", res.Status, res.Body)
	}
	if contentType := res.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("observe.metrics Content-Type = %q, want text/plain", contentType)
	}
	return res, wi436ParseMetrics(t, res.Body)
}

func trainMCPMetricsText(t *testing.T, f *trainFixture) string {
	t.Helper()
	res, _ := trainMCPMetricsResponse(t, f)
	return string(res.Body)
}

func trainMCPOperationCounts(samples []wi436PromSample) map[string]float64 {
	counts := make(map[string]float64)
	for _, sample := range samples {
		if sample.Name != trainMCPMetricsOperationName+"_count" {
			continue
		}
		counts[sample.Labels["operation"]+"\x00"+sample.Labels["status"]] = sample.Value
	}
	return counts
}

func trainMCPOperationLabels(samples []wi436PromSample) map[string]struct{} {
	labels := make(map[string]struct{})
	for _, sample := range samples {
		if sample.Name == trainMCPMetricsOperationName || strings.HasPrefix(sample.Name, trainMCPMetricsOperationName+"_") {
			if operation := sample.Labels["operation"]; operation != "" {
				labels[operation] = struct{}{}
			}
		}
	}
	return labels
}

// TestTrainMCPEventStreamFixtureHelpers checks the event-stream, watch and
// observation helpers against one real devflow process, including slash target
// arguments, raw stream headers, raw watch ready frames and restart reconnect.
func TestTrainMCPEventStreamFixtureHelpers(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "integ/*"}
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	base := wi436RemoteHead(t, f, project, "main")
	integHead := wi436CreateBranch(t, f, project, base, "integ/release-1", map[string]string{"fixture/integ.txt": "integ\n"})
	trainMCPStartProject(t, f, project, "main")

	session := trainMCPConnect(t, f)
	listed := trainMCPListEvents(t, session)
	eventType := trainMCPEventType(listed.Events, trainMCPEventName)
	required := trainMCPEventsSchemaRequired(t, eventType)
	if strings.Join(required, ",") != "project,target" {
		t.Errorf("train.event required arguments = %v, want project,target", required)
	}

	baseline := f.Status(project, "main")
	if baseline.Cursor != 0 {
		t.Fatalf("fresh target cursor = %d, want 0", baseline.Cursor)
	}
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, "0", false)

	trainMCPPause(t, f, project, "main", "fixture-pause")
	trainMCPResume(t, f, project, "main", "fixture-resume")
	latest := f.Status(project, "main").Cursor
	if latest < 2 {
		t.Fatalf("cursor after pause/resume = %d, want at least 2", latest)
	}
	page := trainMCPEventsPage(t, f, project, "main", 0, latest, 100)
	if len(page.Events) != 2 || page.HasMore || page.NextCursor != latest {
		t.Fatalf("train.events page = %d events next=%d more=%v, want 2 events next=%d",
			len(page.Events), page.NextCursor, page.HasMore, latest)
	}
	frames := trainMCPReadUntilEventID(t, stream, strconv.FormatInt(latest, 10), active.SubscriptionID)
	if len(frames) != len(page.Events) {
		t.Fatalf("subscription delivered %d events, want %d", len(frames), len(page.Events))
	}
	for i, raw := range page.Events {
		trainMCPFrameMatchesRaw(t, frames[i], raw, active.SubscriptionID, fmt.Sprintf("fixture event %d", i))
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing fixture stream: %v", err)
	}
	if _, err := trainMCPNextResult(t, stream); !errors.Is(err, testkit.ErrEventStreamClosed) {
		t.Fatalf("Next after close = %v, want ErrEventStreamClosed", err)
	}
	if got := trainMCPLogCount(t, f, "INFO", trainMCPOpenedLog); got < 1 {
		t.Errorf("opened subscription log count = %d, want at least 1", got)
	}
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, 1)

	// Slash target arguments are written with ~ and the target auto-registers
	// before the active frame.
	if _, _, _, _, found := trainMCPTargetRow(t, f, "integ/release-1"); found {
		t.Fatal("integ/release-1 target row exists before subscription")
	}
	integStream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "integ/release-1"))
	integActive := trainMCPExpectActive(t, integStream, "0", false)
	head, nextBase, lastLanded, valid, found := trainMCPTargetRow(t, f, "integ/release-1")
	if !found || !valid || head != integHead || nextBase != integHead || lastLanded != integHead {
		t.Errorf("integ target row = head %q next %q landed %q valid=%t found=%t, want all %q valid",
			head, nextBase, lastLanded, valid, found, integHead)
	}
	trainMCPPause(t, f, project, "integ/release-1", "fixture-integ-pause")
	integCursor := f.Status(project, "integ/release-1").Cursor
	integPages := trainMCPEventsPage(t, f, project, "integ/release-1", 0, integCursor, 10)
	if len(integPages.Events) != 1 {
		t.Fatalf("integ events = %d, want 1", len(integPages.Events))
	}
	integFrame := trainMCPNextEvent(t, integStream)
	integEvent := trainMCPFrameMatchesRaw(t, integFrame, integPages.Events[0], integActive.SubscriptionID, "integ event")
	if integEvent.Target != "integ/release-1" || integEvent.Type != "target_paused" {
		t.Errorf("integ event = %+v, want target_paused for integ/release-1", integEvent)
	}
	if err := integStream.Close(); err != nil {
		t.Fatalf("closing integ stream: %v", err)
	}

	// Raw MCP stream helper verifies protocol headers, _meta subscription id,
	// and the slow-consumer socket buffer dialer.
	cursor := "0"
	rawConn, rawResponse, _, rawActive := trainMCPDialRawStream(t, f, project, "main", &cursor, 4096)
	if rawActive.SubscriptionID != "events-1" || rawActive.Cursor != "0" || rawActive.Truncated {
		t.Errorf("raw active = %+v, want subscription events-1 cursor 0 not truncated", rawActive)
	}
	trainMCPCloseReset(t, rawConn)
	_ = rawResponse.Body.Close()

	// Raw HTTP watch helper verifies the raw SSE ready frame and headers.
	watchConn, watchResponse, _, ready := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	if ready.Type != "ready" || ready.Target != "main" || ready.Cursor != latest {
		t.Errorf("watch ready = %+v, want ready for main at cursor %d", ready, latest)
	}
	trainMCPCloseReset(t, watchConn)
	_ = watchResponse.Body.Close()

	// Reconnect across a process restart replays events after the given cursor
	// and continues with live events.
	preRestart := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	trainMCPExpectActive(t, preRestart, strconv.FormatInt(latest, 10), false)
	trainMCPPause(t, f, project, "main", "fixture-before-restart")
	beforeRestartCursor := f.Status(project, "main").Cursor
	if beforeRestartCursor <= latest {
		t.Fatalf("cursor before restart = %d, want after %d", beforeRestartCursor, latest)
	}
	preFrames := trainMCPReadUntilEventID(t, preRestart, strconv.FormatInt(beforeRestartCursor, 10), "")
	if len(preFrames) != 1 {
		t.Fatalf("pre-restart frames = %d, want 1", len(preFrames))
	}
	if err := preRestart.Close(); err != nil {
		t.Fatalf("closing pre-restart stream: %v", err)
	}
	f.Restart()

	afterSession := trainMCPConnect(t, f)
	reconnectCursor := strconv.FormatInt(beforeRestartCursor-1, 10)
	reconnect := trainMCPOpenStream(t, afterSession, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &reconnectCursor,
	})
	reconnectActive := trainMCPExpectActive(t, reconnect, reconnectCursor, false)
	trainMCPResume(t, f, project, "main", "fixture-after-restart")
	afterRestartCursor := f.Status(project, "main").Cursor
	frames = trainMCPReadUntilEventID(t, reconnect, strconv.FormatInt(afterRestartCursor, 10), reconnectActive.SubscriptionID)
	if len(frames) != 2 {
		t.Fatalf("post-restart frames = %d, want replayed and live events", len(frames))
	}
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	replayed, replayedRaw := trainMCPFindRawByID(t, raws, beforeRestartCursor)
	live, liveRaw := trainMCPFindRawByID(t, raws, afterRestartCursor)
	if replayed.ID != beforeRestartCursor || replayed.Type != "target_paused" {
		t.Errorf("replayed event = %+v, want target_paused id %d", replayed, beforeRestartCursor)
	}
	if live.ID != afterRestartCursor || live.Type != "target_resumed" {
		t.Errorf("live event = %+v, want target_resumed id %d", live, afterRestartCursor)
	}
	trainMCPFrameMatchesRaw(t, frames[0], replayedRaw, reconnectActive.SubscriptionID, "replayed post-restart event")
	trainMCPFrameMatchesRaw(t, frames[1], liveRaw, reconnectActive.SubscriptionID, "live post-restart event")
	if err := reconnect.Close(); err != nil {
		t.Fatalf("closing reconnect stream: %v", err)
	}

	// The recorded watch helper intercepts the client ports and reads the read
	// SSE frame through a separate client.
	recorded := trainMCPOpenRecordedWatch(t, f, project, "main")
	if recorded.Ready.Target != "main" {
		t.Errorf("recorded watch ready = %+v, want target main", recorded.Ready)
	}
	recorded.close()
}
