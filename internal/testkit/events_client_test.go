package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	eventsClientTestTimeout      = 2 * time.Minute
	eventsClientTestShortTimeout = 5 * time.Second
)

type eventsClientTestRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type eventsClientTestFrameCommand struct {
	data  []byte
	final bool
}

func newEventsClientTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func newEventsClientTestSession(t *testing.T, server *httptest.Server, key string) *FakeSession {
	t.Helper()
	session := Connect(t, server.URL, key)
	t.Cleanup(session.Exit)
	return session
}

func eventsClientTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), eventsClientTestTimeout)
	t.Cleanup(cancel)
	return ctx
}

func eventsClientTestShortContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), eventsClientTestShortTimeout)
	t.Cleanup(cancel)
	return ctx
}

func eventsClientTestWait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(eventsClientTestTimeout):
		var zero T
		t.Fatalf("timed out waiting for %s", what)
		return zero
	}
}

func eventsClientTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(eventsClientTestShortTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func eventsClientTestReadRequest(r *http.Request) (eventsClientTestRequest, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return eventsClientTestRequest{}, err
	}
	_ = r.Body.Close()
	return eventsClientTestRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Header: r.Header.Clone(),
		Body:   body,
	}, nil
}

func eventsClientTestRequestID(body []byte) (string, bool) {
	var envelope struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.ID == "" {
		return "", false
	}
	return envelope.ID, true
}

func eventsClientTestReadAndID(r *http.Request) (eventsClientTestRequest, string, error) {
	req, err := eventsClientTestReadRequest(r)
	if err != nil {
		return eventsClientTestRequest{}, "", err
	}
	id, ok := eventsClientTestRequestID(req.Body)
	if !ok {
		return req, "", errors.New("request body has no string id")
	}
	return req, id, nil
}

func eventsClientTestStartSSE(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	return flusher
}

func eventsClientTestWriteFrame(w io.Writer, flusher http.Flusher, frame []byte) error {
	if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

func eventsClientTestDecodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decoding request body %q: %v", body, err)
	}
	return value
}

func eventsClientTestAssertHeaders(t *testing.T, req eventsClientTestRequest, method, name string) {
	t.Helper()
	if req.Method != http.MethodPost {
		t.Errorf("request method = %q, want POST", req.Method)
	}
	if req.Path != "/mcp" {
		t.Errorf("request path = %q, want /mcp", req.Path)
	}
	wantHeaders := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"Mcp-Protocol-Version": "2026-07-28",
		"Mcp-Method":           method,
	}
	if name != "" {
		wantHeaders["Mcp-Name"] = name
	} else if got := req.Header.Get("Mcp-Name"); got != "" {
		t.Errorf("request Mcp-Name = %q, want absent", got)
	}
	for header, want := range wantHeaders {
		if got := req.Header.Get(header); got != want {
			t.Errorf("request %s = %q, want %q", header, got, want)
		}
	}
}

func eventsClientTestAssertMeta(t *testing.T, meta map[string]any) {
	t.Helper()
	if len(meta) != 3 {
		t.Errorf("_meta = %v, want exactly 3 fields", meta)
	}
	if got := meta["io.modelcontextprotocol/protocolVersion"]; got != "2026-07-28" {
		t.Errorf("_meta protocolVersion = %v, want 2026-07-28", got)
	}
	wantCapabilities := map[string]any{
		"extensions": map[string]any{
			"io.modelcontextprotocol/events": map[string]any{},
		},
	}
	if got := meta["io.modelcontextprotocol/clientCapabilities"]; !reflect.DeepEqual(got, wantCapabilities) {
		t.Errorf("_meta clientCapabilities = %v, want %v", got, wantCapabilities)
	}
	wantInfo := map[string]any{"name": "devflow-testkit", "version": "1"}
	if got := meta["io.modelcontextprotocol/clientInfo"]; !reflect.DeepEqual(got, wantInfo) {
		t.Errorf("_meta clientInfo = %v, want %v", got, wantInfo)
	}
}

func eventsClientTestAssertEnvelope(t *testing.T, req eventsClientTestRequest, method, wantID string) map[string]any {
	t.Helper()
	body := eventsClientTestDecodeBody(t, req.Body)
	if body["jsonrpc"] != "2.0" {
		t.Errorf("request jsonrpc = %v, want 2.0", body["jsonrpc"])
	}
	if body["method"] != method {
		t.Errorf("request method = %v, want %s", body["method"], method)
	}
	if body["id"] != wantID {
		t.Errorf("request id = %v, want %s", body["id"], wantID)
	}
	params, ok := body["params"].(map[string]any)
	if !ok {
		t.Fatalf("request params = %v, want object", body["params"])
	}
	meta, ok := params["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("request params._meta = %v, want object", params["_meta"])
	}
	eventsClientTestAssertMeta(t, meta)
	return params
}

func eventsClientTestMustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func eventsClientTestJSONEqual(t *testing.T, what string, got, want []byte) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("decoding %s got JSON %q: %v", what, got, err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("decoding %s want JSON %q: %v", what, want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func eventsClientTestFrameMeta(subscriptionID string) map[string]any {
	return map[string]any{"io.modelcontextprotocol/subscriptionId": subscriptionID}
}

func eventsClientTestActiveFrame(subscriptionID, cursor string, truncated bool, heartbeatMs int64) []byte {
	return eventsClientTestMustJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/events/active",
		"params": map[string]any{
			"cursor":      cursor,
			"truncated":   truncated,
			"heartbeatMs": heartbeatMs,
			"_meta":       eventsClientTestFrameMeta(subscriptionID),
		},
	})
}

func eventsClientTestEventFrame(subscriptionID, eventID, cursor, timestamp string, data map[string]any) []byte {
	return eventsClientTestMustJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/events/event",
		"params": map[string]any{
			"eventId":   eventID,
			"name":      "train.event",
			"timestamp": timestamp,
			"data":      data,
			"cursor":    cursor,
			"_meta":     eventsClientTestFrameMeta(subscriptionID),
		},
	})
}

func eventsClientTestHeartbeatFrame(subscriptionID, cursor string) []byte {
	return eventsClientTestMustJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/events/heartbeat",
		"params": map[string]any{
			"cursor": cursor,
			"_meta":  eventsClientTestFrameMeta(subscriptionID),
		},
	})
}

func eventsClientTestErrorFrame(method, subscriptionID string, code int64, message string) []byte {
	return eventsClientTestMustJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params": map[string]any{
			"error": map[string]any{"code": code, "message": message},
			"_meta": eventsClientTestFrameMeta(subscriptionID),
		},
	})
}

func eventsClientTestFinalFrame(subscriptionID, resultType string) []byte {
	return eventsClientTestMustJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      subscriptionID,
		"result": map[string]any{
			"resultType": resultType,
			"_meta":      eventsClientTestFrameMeta(subscriptionID),
		},
	})
}

type eventsClientTestControlledBody struct {
	data          []byte
	release       <-chan struct{}
	closed        chan struct{}
	closeUnblocks bool
	blocked       chan struct{}
	blockedOnce   sync.Once
	closeOnce     sync.Once
	mu            sync.Mutex
	offset        int
}

func newEventsClientTestControlledBody(data []byte, release <-chan struct{}, closeUnblocks bool) *eventsClientTestControlledBody {
	return &eventsClientTestControlledBody{
		data:          data,
		release:       release,
		closed:        make(chan struct{}),
		closeUnblocks: closeUnblocks,
		blocked:       make(chan struct{}),
	}
}

func (b *eventsClientTestControlledBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.offset < len(b.data) {
		n := copy(p, b.data[b.offset:])
		b.offset += n
		b.mu.Unlock()
		return n, nil
	}
	b.mu.Unlock()
	b.blockedOnce.Do(func() { close(b.blocked) })
	select {
	case <-b.release:
		return 0, io.EOF
	case <-b.closed:
		return 0, io.EOF
	}
}

func (b *eventsClientTestControlledBody) Close() error {
	b.closeOnce.Do(func() {
		if b.closeUnblocks {
			close(b.closed)
		}
	})
	return nil
}

type eventsClientTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f eventsClientTestRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newEventsClientTestControlledSession(t *testing.T, body io.ReadCloser, ctxDone chan<- <-chan struct{}) *FakeSession {
	t.Helper()
	session := Connect(t, "http://events.test", "")
	session.client = &http.Client{Transport: eventsClientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		ctxDone <- req.Context().Done()
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       body,
			Request:    req,
		}, nil
	})}
	t.Cleanup(session.Exit)
	return session
}

// TestMCPEventsListRequestAndDecode checks events/list headers, metadata, JSON
// and SSE response decoding, pagination fields and the raw result.
func TestMCPEventsListRequestAndDecode(t *testing.T) {
	inputSchema := json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"},"target":{"type":"string"}},"required":["project","target"],"additionalProperties":false}`)
	payloadSchema := json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"},"type":{"type":"string"}},"required":["id","type"]}`)
	result := map[string]any{
		"events": []any{
			map[string]any{
				"name":          "train.event",
				"title":         "Train event",
				"description":   "Events from a merge train target.",
				"delivery":      []string{"push"},
				"inputSchema":   inputSchema,
				"payloadSchema": payloadSchema,
			},
		},
		"resultType": "complete",
		"nextCursor": "events-2",
	}
	for _, format := range []string{"json", "sse"} {
		t.Run(format, func(t *testing.T) {
			requests := make(chan eventsClientTestRequest, 8)
			server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				req, id, err := eventsClientTestReadAndID(r)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				requests <- req
				body := map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  result,
				}
				if format == "sse" {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, ": keepalive\n\n")
					fmt.Fprintf(w, "data: %s\n\n", eventsClientTestMustJSON(body))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(eventsClientTestMustJSON(body))
			})
			session := newEventsClientTestSession(t, server, "events-key")
			got, err := session.ListEvents(eventsClientTestContext(t))
			if err != nil {
				t.Fatalf("ListEvents: %v", err)
			}
			req := eventsClientTestWait(t, requests, "events/list request")
			eventsClientTestAssertHeaders(t, req, "events/list", "")
			if got := req.Header.Get(sessionHeader); got != "events-key" {
				t.Errorf("Devflow-Session = %q, want events-key", got)
			}
			params := eventsClientTestAssertEnvelope(t, req, "events/list", "events-1")
			if _, present := params["cursor"]; present {
				t.Errorf("events/list params carry cursor: %v", params)
			}
			if got.ResultType != "complete" {
				t.Errorf("resultType = %q, want complete", got.ResultType)
			}
			if got.NextCursor != "events-2" {
				t.Errorf("nextCursor = %q, want events-2", got.NextCursor)
			}
			if len(got.Events) != 1 {
				t.Fatalf("events = %d, want 1", len(got.Events))
			}
			event := got.Events[0]
			if event.Name != "train.event" || event.Title != "Train event" {
				t.Errorf("event = %+v", event)
			}
			if event.Description != "Events from a merge train target." {
				t.Errorf("event description = %q", event.Description)
			}
			if !reflect.DeepEqual(event.Delivery, []string{"push"}) {
				t.Errorf("event delivery = %v, want [push]", event.Delivery)
			}
			eventsClientTestJSONEqual(t, "inputSchema", event.InputSchema, inputSchema)
			eventsClientTestJSONEqual(t, "payloadSchema", event.PayloadSchema, payloadSchema)
			var rawResult map[string]any
			if err := json.Unmarshal(got.Raw, &rawResult); err != nil {
				t.Fatalf("decoding result.Raw %q: %v", got.Raw, err)
			}
			if rawResult["nextCursor"] != "events-2" {
				t.Errorf("result.Raw nextCursor = %v, want events-2", rawResult["nextCursor"])
			}
		})
	}
}

// TestMCPEventsListRefusals checks that events/list JSON-RPC errors become
// EventsRefusalError and that mismatched ids, plain HTTP errors and invalid
// bodies fail without a retry.
func TestMCPEventsListRefusals(t *testing.T) {
	t.Run("jsonrpc errors", func(t *testing.T) {
		cases := []struct {
			name    string
			status  int
			code    int64
			message string
			data    string
		}{
			{
				name:    "http 400 invalid params",
				status:  http.StatusBadRequest,
				code:    -32602,
				message: "the events request is invalid",
				data:    `{"field":"params"}`,
			},
			{
				name:    "http 200 internal error",
				status:  http.StatusOK,
				code:    -32603,
				message: "the event registry could not be read",
				data:    `{"kind":"event"}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var count atomic.Int32
				requests := make(chan eventsClientTestRequest, 8)
				server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					count.Add(1)
					req, id, err := eventsClientTestReadAndID(r)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					requests <- req
					body := eventsClientTestMustJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"error": map[string]any{
							"code":    tc.code,
							"message": tc.message,
							"data":    json.RawMessage(tc.data),
						},
					})
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write(body)
				})
				session := newEventsClientTestSession(t, server, "")
				result, err := session.ListEvents(eventsClientTestContext(t))
				if result != nil {
					t.Errorf("ListEvents result = %+v, want nil", result)
				}
				if err == nil {
					t.Fatal("ListEvents returned no error")
				}
				var refusal *EventsRefusalError
				if !errors.As(err, &refusal) {
					t.Fatalf("ListEvents error = %T %v, want *EventsRefusalError", err, err)
				}
				if refusal.HTTPStatus != tc.status {
					t.Errorf("refusal HTTPStatus = %d, want %d", refusal.HTTPStatus, tc.status)
				}
				if refusal.JSONRPCError.Code != tc.code || refusal.JSONRPCError.Message != tc.message {
					t.Errorf("refusal JSONRPCError = %+v", refusal.JSONRPCError)
				}
				eventsClientTestJSONEqual(t, "refusal data", refusal.JSONRPCError.Data, []byte(tc.data))
				if !strings.Contains(err.Error(), tc.message) {
					t.Errorf("error text %q does not contain %q", err, tc.message)
				}
				req := eventsClientTestWait(t, requests, "events/list error request")
				eventsClientTestAssertHeaders(t, req, "events/list", "")
				eventsClientTestAssertEnvelope(t, req, "events/list", "events-1")
				if got := count.Load(); got != 1 {
					t.Errorf("request count = %d, want 1", got)
				}
			})
		}
	})

	t.Run("plain http errors and invalid bodies", func(t *testing.T) {
		cases := []struct {
			name        string
			status      int
			contentType string
			body        string
			want        string
		}{
			{
				name:        "http 400 plain text",
				status:      http.StatusBadRequest,
				contentType: "text/plain; charset=utf-8",
				body:        "the events endpoint refused the request\n",
				want:        "refused the request",
			},
			{
				name:        "http 500 plain text",
				status:      http.StatusInternalServerError,
				contentType: "text/plain; charset=utf-8",
				body:        "the events endpoint is unavailable\n",
				want:        "unavailable",
			},
			{
				name:        "http 200 invalid json",
				status:      http.StatusOK,
				contentType: "application/json",
				body:        "not json",
				want:        "invalid JSON response",
			},
			{
				name:        "http 200 missing result",
				status:      http.StatusOK,
				contentType: "application/json",
				body:        `{"jsonrpc":"2.0","id":"{{ID}}"}`,
				want:        "no result",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					_, id, err := eventsClientTestReadAndID(r)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					body := strings.ReplaceAll(tc.body, "{{ID}}", id)
					w.Header().Set("Content-Type", tc.contentType)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, body)
				})
				session := newEventsClientTestSession(t, server, "")
				result, err := session.ListEvents(eventsClientTestContext(t))
				if result != nil {
					t.Errorf("ListEvents result = %+v, want nil", result)
				}
				if err == nil {
					t.Fatal("ListEvents returned no error")
				}
				var refusal *EventsRefusalError
				if errors.As(err, &refusal) {
					t.Fatalf("error decoded as EventsRefusalError: %v", err)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error text %q does not contain %q", err, tc.want)
				}
				if tc.status != http.StatusOK && !strings.Contains(err.Error(), fmt.Sprintf("%d", tc.status)) {
					t.Errorf("error text %q does not contain status %d", err, tc.status)
				}
			})
		}
	})

	t.Run("mismatched response id", func(t *testing.T) {
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if _, _, err := eventsClientTestReadAndID(r); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body := eventsClientTestMustJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      "events-9",
				"result": map[string]any{
					"events":     []any{},
					"resultType": "complete",
				},
			})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		})
		session := newEventsClientTestSession(t, server, "")
		result, err := session.ListEvents(eventsClientTestContext(t))
		if result != nil || err == nil {
			t.Fatalf("ListEvents = %+v, %v; want nil result and error", result, err)
		}
		if !strings.Contains(err.Error(), `id = "events-9", want "events-1"`) {
			t.Errorf("ListEvents error = %v, want mismatched response id", err)
		}
	})
}

// TestMCPEventsStreamRequestAndFrames checks the events/stream request and all
// frame kinds in arrival order, including subscription ids and raw JSON.
func TestMCPEventsStreamRequestAndFrames(t *testing.T) {
	requests := make(chan eventsClientTestRequest, 8)
	send := make(chan eventsClientTestFrameCommand)
	t.Cleanup(func() { close(send) })
	server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		req, err := eventsClientTestReadRequest(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- req
		flusher := eventsClientTestStartSSE(w)
		for {
			select {
			case cmd, ok := <-send:
				if !ok {
					return
				}
				if err := eventsClientTestWriteFrame(w, flusher, cmd.data); err != nil {
					return
				}
				if cmd.final {
					return
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	session := newEventsClientTestSession(t, server, "stream-key")
	ctx := eventsClientTestContext(t)
	stream, err := session.OpenEventStream(ctx, EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": "acme/widget", "target": "main"},
	})
	if err != nil {
		t.Fatalf("OpenEventStream: %v", err)
	}
	defer func() {
		if err := stream.Close(); err != nil {
			t.Errorf("stream.Close: %v", err)
		}
	}()
	req := eventsClientTestWait(t, requests, "events/stream request")
	eventsClientTestAssertHeaders(t, req, "events/stream", "train.event")
	if got := req.Header.Get(sessionHeader); got != "stream-key" {
		t.Errorf("Devflow-Session = %q, want stream-key", got)
	}
	params := eventsClientTestAssertEnvelope(t, req, "events/stream", "events-1")
	if params["name"] != "train.event" {
		t.Errorf("params.name = %v, want train.event", params["name"])
	}
	wantArguments := map[string]any{"project": "acme/widget", "target": "main"}
	if !reflect.DeepEqual(params["arguments"], wantArguments) {
		t.Errorf("params.arguments = %v, want %v", params["arguments"], wantArguments)
	}
	if _, present := params["cursor"]; present {
		t.Errorf("params carry cursor without Cursor option: %v", params)
	}
	if _, present := params["maxAgeMs"]; present {
		t.Errorf("params carry maxAgeMs without MaxAgeMs option: %v", params)
	}

	data1 := map[string]any{
		"id":             1,
		"type":           "target_paused",
		"at":             "2026-12-17T13:00:00Z",
		"target":         "main",
		"schema_version": 1,
	}
	data2 := map[string]any{
		"id":             2,
		"type":           "target_resumed",
		"at":             "2026-12-17T13:00:05Z",
		"target":         "main",
		"schema_version": 1,
	}
	frames := []struct {
		name  string
		frame []byte
		check func(t *testing.T, got EventFrame)
	}{
		{
			name:  "active",
			frame: eventsClientTestActiveFrame("events-1", "0", true, 30000),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameActive || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want active events-1", got)
				}
				if got.Active == nil {
					t.Fatal("active frame has nil Active")
				}
				want := EventActive{Cursor: "0", Truncated: true, HeartbeatMs: 30000}
				if *got.Active != want {
					t.Errorf("active = %+v, want %+v", *got.Active, want)
				}
				if got.Event != nil || got.Heartbeat != nil || got.Error != nil || got.Terminated != nil || got.Result != nil {
					t.Errorf("active frame carries other payloads: %+v", got)
				}
			},
		},
		{
			name:  "event 1",
			frame: eventsClientTestEventFrame("events-1", "1", "1", "2026-12-17T13:00:00Z", data1),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameEvent || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want event events-1", got)
				}
				if got.Event == nil {
					t.Fatal("event frame has nil Event")
				}
				if got.Event.EventID != "1" || got.Event.Name != "train.event" ||
					got.Event.Timestamp != "2026-12-17T13:00:00Z" || got.Event.Cursor != "1" {
					t.Errorf("event = %+v", *got.Event)
				}
				eventsClientTestJSONEqual(t, "event data", got.Event.Data, eventsClientTestMustJSON(data1))
			},
		},
		{
			name:  "heartbeat",
			frame: eventsClientTestHeartbeatFrame("events-1", "1"),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameHeartbeat || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want heartbeat events-1", got)
				}
				if got.Heartbeat == nil || got.Heartbeat.Cursor != "1" {
					t.Errorf("heartbeat = %+v, want cursor 1", got.Heartbeat)
				}
			},
		},
		{
			name:  "error",
			frame: eventsClientTestErrorFrame("notifications/events/error", "events-1", -32603, "the event source could not be read"),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameError || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want error events-1", got)
				}
				if got.Error == nil || got.Error.Code != -32603 ||
					got.Error.Message != "the event source could not be read" {
					t.Errorf("error = %+v", got.Error)
				}
				if got.Terminated != nil {
					t.Errorf("error frame has Terminated: %+v", got.Terminated)
				}
			},
		},
		{
			name:  "event 2",
			frame: eventsClientTestEventFrame("events-1", "2", "2", "2026-12-17T13:00:05Z", data2),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameEvent || got.Event == nil {
					t.Fatalf("frame = %+v, want event", got)
				}
				if got.Event.EventID != "2" || got.Event.Cursor != "2" {
					t.Errorf("event = %+v, want eventId and cursor 2", *got.Event)
				}
				eventsClientTestJSONEqual(t, "second event data", got.Event.Data, eventsClientTestMustJSON(data2))
			},
		},
		{
			name:  "terminated",
			frame: eventsClientTestErrorFrame("notifications/events/terminated", "events-1", -32023, "the event source has ended"),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameTerminated || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want terminated events-1", got)
				}
				if got.Error == nil || got.Error.Code != -32023 || got.Error.Message != "the event source has ended" {
					t.Errorf("terminated error = %+v", got.Error)
				}
				if got.Terminated == nil || got.Terminated.Error.Code != -32023 ||
					got.Terminated.Error.Message != "the event source has ended" {
					t.Errorf("terminated = %+v", got.Terminated)
				}
			},
		},
		{
			name:  "final result",
			frame: eventsClientTestFinalFrame("events-1", "complete"),
			check: func(t *testing.T, got EventFrame) {
				if got.Kind != EventFrameResult || got.SubscriptionID != "events-1" {
					t.Errorf("frame = %+v, want result events-1", got)
				}
				if got.Result == nil || got.Result.ResultType != "complete" {
					t.Errorf("result = %+v, want resultType complete", got.Result)
				}
			},
		},
	}
	for _, tc := range frames {
		select {
		case send <- eventsClientTestFrameCommand{data: tc.frame, final: tc.name == "final result"}:
		case <-ctx.Done():
			t.Fatalf("sending %s frame: %v", tc.name, ctx.Err())
		}
		got, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("Next after %s frame: %v", tc.name, err)
		}
		if !json.Valid(got.Raw) {
			t.Errorf("%s frame Raw is not valid JSON: %s", tc.name, got.Raw)
		}
		tc.check(t, got)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after final result = %v, want io.EOF", err)
	}
}

// TestMCPEventsStreamCursorAndMaxAge checks cursor and maxAgeMs framing and
// that nil arguments are sent as an empty object.
func TestMCPEventsStreamCursorAndMaxAge(t *testing.T) {
	requests := make(chan eventsClientTestRequest, 8)
	canceled := make(chan string, 8)
	server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		req, id, err := eventsClientTestReadAndID(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- req
		eventsClientTestStartSSE(w)
		<-r.Context().Done()
		canceled <- id
	})
	session := newEventsClientTestSession(t, server, "")
	ctx := eventsClientTestContext(t)

	stream1, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
	if err != nil {
		t.Fatalf("OpenEventStream without optional options: %v", err)
	}
	req1 := eventsClientTestWait(t, requests, "first events/stream request")
	eventsClientTestAssertHeaders(t, req1, "events/stream", "train.event")
	params1 := eventsClientTestAssertEnvelope(t, req1, "events/stream", "events-1")
	if params1["name"] != "train.event" {
		t.Errorf("params.name = %v, want train.event", params1["name"])
	}
	arguments1, ok := params1["arguments"].(map[string]any)
	if !ok || len(arguments1) != 0 {
		t.Errorf("params.arguments = %v, want {}", params1["arguments"])
	}
	if _, present := params1["cursor"]; present {
		t.Errorf("params carry cursor when Cursor is nil: %v", params1)
	}
	if _, present := params1["maxAgeMs"]; present {
		t.Errorf("params carry maxAgeMs when MaxAgeMs is nil: %v", params1)
	}
	if closeErr := stream1.Close(); closeErr != nil {
		t.Fatalf("stream1.Close: %v", closeErr)
	}
	if id := eventsClientTestWait(t, canceled, "first stream cancellation"); id != "events-1" {
		t.Errorf("canceled stream = %q, want events-1", id)
	}

	emptyCursor := ""
	zeroMaxAge := int64(0)
	stream2, err := session.OpenEventStream(ctx, EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": "acme/widget", "target": "main"},
		Cursor:    &emptyCursor,
		MaxAgeMs:  &zeroMaxAge,
	})
	if err != nil {
		t.Fatalf("OpenEventStream with explicit empty cursor and zero maxAgeMs: %v", err)
	}
	req2 := eventsClientTestWait(t, requests, "second events/stream request")
	eventsClientTestAssertHeaders(t, req2, "events/stream", "train.event")
	params2 := eventsClientTestAssertEnvelope(t, req2, "events/stream", "events-2")
	if !reflect.DeepEqual(params2["arguments"], map[string]any{"project": "acme/widget", "target": "main"}) {
		t.Errorf("params.arguments = %v", params2["arguments"])
	}
	cursorValue, present := params2["cursor"]
	if !present {
		t.Error("params omit cursor when Cursor points to empty string")
	} else if cursorValue != "" {
		t.Errorf("params.cursor = %v, want empty string", cursorValue)
	}
	maxAgeValue, present := params2["maxAgeMs"]
	if !present {
		t.Error("params omit maxAgeMs when MaxAgeMs points to 0")
	} else if number, ok := maxAgeValue.(json.Number); !ok || number.String() != "0" {
		t.Errorf("params.maxAgeMs = %v, want 0", maxAgeValue)
	}
	if err := stream2.Close(); err != nil {
		t.Fatalf("stream2.Close: %v", err)
	}
	if id := eventsClientTestWait(t, canceled, "second stream cancellation"); id != "events-2" {
		t.Errorf("canceled stream = %q, want events-2", id)
	}
}

// TestMCPEventsStreamRefusals checks JSON-RPC refusal errors, plain HTTP errors
// and non-SSE success responses for events/stream.
func TestMCPEventsStreamRefusals(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
		wantRefusal bool
		wantCode    int64
		wantMessage string
		wantData    string
	}{
		{
			name:        "http 400 invalid params",
			status:      http.StatusBadRequest,
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":"{{ID}}","error":{"code":-32602,"message":"the subscription arguments do not satisfy the event type's schema","data":{"kind":"arguments"}}}`,
			wantRefusal: true,
			wantCode:    -32602,
			wantMessage: "the subscription arguments do not satisfy the event type's schema",
			wantData:    `{"kind":"arguments"}`,
		},
		{
			name:        "http 200 forbidden target",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":"{{ID}}","error":{"code":-32024,"message":"the target is not allowed","data":{"kind":"target"}}}`,
			wantRefusal: true,
			wantCode:    -32024,
			wantMessage: "the target is not allowed",
			wantData:    `{"kind":"target"}`,
		},
		{
			name:        "http 200 internal error",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":"{{ID}}","error":{"code":-32603,"message":"the event type has no argument schema"}}`,
			wantRefusal: true,
			wantCode:    -32603,
			wantMessage: "the event type has no argument schema",
		},
		{
			name:        "http 400 plain text",
			status:      http.StatusBadRequest,
			contentType: "text/plain; charset=utf-8",
			body:        "Content-Type must be 'application/json'\n",
		},
		{
			name:        "http 500 plain text",
			status:      http.StatusInternalServerError,
			contentType: "text/plain; charset=utf-8",
			body:        "the events endpoint is unavailable\n",
		},
		{
			name:        "http 200 json result",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":"{{ID}}","result":{"resultType":"complete","_meta":{"io.modelcontextprotocol/subscriptionId":"{{ID}}"}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int32
			requests := make(chan eventsClientTestRequest, 8)
			server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				req, id, err := eventsClientTestReadAndID(r)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				requests <- req
				body := strings.ReplaceAll(tc.body, "{{ID}}", id)
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, body)
			})
			session := newEventsClientTestSession(t, server, "")
			stream, err := session.OpenEventStream(eventsClientTestContext(t), EventsStreamOptions{
				Name:      "train.event",
				Arguments: map[string]any{"project": "acme/widget", "target": "main"},
			})
			if stream != nil {
				t.Errorf("OpenEventStream returned stream %#v, want nil", stream)
				_ = stream.Close()
			}
			if err == nil {
				t.Fatal("OpenEventStream returned no error")
			}
			req := eventsClientTestWait(t, requests, "events/stream refusal request")
			eventsClientTestAssertHeaders(t, req, "events/stream", "train.event")
			eventsClientTestAssertEnvelope(t, req, "events/stream", "events-1")
			if got := count.Load(); got != 1 {
				t.Errorf("request count = %d, want 1", got)
			}
			if tc.wantRefusal {
				var refusal *EventsRefusalError
				if !errors.As(err, &refusal) {
					t.Fatalf("OpenEventStream error = %T %v, want *EventsRefusalError", err, err)
				}
				if refusal.HTTPStatus != tc.status {
					t.Errorf("refusal HTTPStatus = %d, want %d", refusal.HTTPStatus, tc.status)
				}
				if refusal.JSONRPCError.Code != tc.wantCode || refusal.JSONRPCError.Message != tc.wantMessage {
					t.Errorf("refusal JSONRPCError = %+v", refusal.JSONRPCError)
				}
				if tc.wantData != "" {
					eventsClientTestJSONEqual(t, "refusal data", refusal.JSONRPCError.Data, []byte(tc.wantData))
				} else if len(refusal.JSONRPCError.Data) != 0 {
					t.Errorf("refusal data = %s, want absent", refusal.JSONRPCError.Data)
				}
				if !strings.Contains(err.Error(), tc.wantMessage) {
					t.Errorf("error text %q does not contain %q", err, tc.wantMessage)
				}
				return
			}
			var refusal *EventsRefusalError
			if errors.As(err, &refusal) {
				t.Errorf("non-JSON-RPC error decoded as EventsRefusalError: %v", err)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%d", tc.status)) {
				t.Errorf("error text %q does not contain status %d", err, tc.status)
			}
			if tc.status != http.StatusOK {
				if wantBody := strings.TrimSpace(tc.body); !strings.Contains(err.Error(), wantBody) {
					t.Errorf("error text %q does not contain body %q", err, wantBody)
				}
			}
		})
	}
}

// TestEventStreamCloseAndEndSemantics checks Close idempotency, close/end
// error distinction, request cancellation, parent context cancellation and
// per-call Next timeouts.
func TestEventStreamCloseAndEndSemantics(t *testing.T) {
	t.Run("close cancels and unblocks", func(t *testing.T) {
		requests := make(chan eventsClientTestRequest, 8)
		canceled := make(chan string, 8)
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			req, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			requests <- req
			flusher := eventsClientTestStartSSE(w)
			if err := eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000)); err != nil {
				return
			}
			<-r.Context().Done()
			canceled <- id
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		req := eventsClientTestWait(t, requests, "events/stream request")
		eventsClientTestAssertEnvelope(t, req, "events/stream", "events-1")
		frame, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if frame.Kind != EventFrameActive || frame.SubscriptionID != "events-1" {
			t.Fatalf("frame = %+v, want active events-1", frame)
		}
		started := make(chan struct{})
		nextDone := make(chan error, 1)
		go func() {
			close(started)
			_, err := stream.Next(ctx)
			nextDone <- err
		}()
		<-started
		select {
		case err := <-nextDone:
			t.Fatalf("Next returned before Close: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close: %v", err)
		}
		if id := eventsClientTestWait(t, canceled, "stream cancellation"); id != "events-1" {
			t.Errorf("canceled stream = %q, want events-1", id)
		}
		if _, err := stream.Next(ctx); !errors.Is(err, ErrEventStreamClosed) {
			t.Fatalf("Next after Close = %v, want ErrEventStreamClosed", err)
		}
		select {
		case err := <-nextDone:
			if !errors.Is(err, ErrEventStreamClosed) {
				t.Fatalf("waiting Next after Close = %v, want ErrEventStreamClosed", err)
			}
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("Close did not unblock the waiting Next")
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("second stream.Close: %v", err)
		}
		eventsClientTestWaitFor(t, "connection cleanup after Close", func() bool {
			session.streamsMu.Lock()
			streams := len(session.streams)
			session.streamsMu.Unlock()
			session.connsMu.Lock()
			conns := len(session.conns)
			session.connsMu.Unlock()
			return streams == 0 && conns == 0
		})
	})

	t.Run("unexpected end", func(t *testing.T) {
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			flusher := eventsClientTestStartSSE(w)
			_ = eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000))
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		defer func() { _ = stream.Close() }()
		if _, nextErr := stream.Next(ctx); nextErr != nil {
			t.Fatalf("Next active: %v", nextErr)
		}
		_, err = stream.Next(ctx)
		if err == nil || !errors.Is(err, ErrEventStreamEnded) || errors.Is(err, io.EOF) {
			t.Fatalf("Next after unexpected end = %v, want ErrEventStreamEnded without io.EOF", err)
		}
	})

	t.Run("close waits for read loop", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseBody := func() { releaseOnce.Do(func() { close(release) }) }

		body := newEventsClientTestControlledBody(nil, release, false)
		ctxDoneCh := make(chan (<-chan struct{}), 1)
		session := newEventsClientTestControlledSession(t, body, ctxDoneCh)
		t.Cleanup(releaseBody)

		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		requestCtxDone := eventsClientTestWait(t, ctxDoneCh, "captured request context")
		select {
		case <-body.blocked:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("readLoop did not block reading the response body")
		}

		closeDone := make(chan error, 1)
		go func() { closeDone <- stream.Close() }()

		select {
		case <-requestCtxDone:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("Close did not cancel the events request context")
		}
		select {
		case err := <-closeDone:
			t.Fatalf("Close returned before the reader goroutine exited: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		releaseBody()
		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close after releasing the reader: %v", err)
			}
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("Close did not return after the reader goroutine exited")
		}
	})

	t.Run("natural end cancels request", func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseBody := func() { releaseOnce.Do(func() { close(release) }) }

		var bodyData bytes.Buffer
		for _, frame := range [][]byte{
			eventsClientTestActiveFrame("events-1", "0", false, 30000),
			eventsClientTestFinalFrame("events-1", "complete"),
		} {
			fmt.Fprintf(&bodyData, "data: %s\n\n", frame)
		}
		body := newEventsClientTestControlledBody(bodyData.Bytes(), release, true)
		ctxDoneCh := make(chan (<-chan struct{}), 1)
		session := newEventsClientTestControlledSession(t, body, ctxDoneCh)
		t.Cleanup(releaseBody)

		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		requestCtxDone := eventsClientTestWait(t, ctxDoneCh, "captured request context")

		active, err := stream.Next(ctx)
		if err != nil || active.Kind != EventFrameActive {
			t.Fatalf("Next active = %+v, %v", active, err)
		}
		result, err := stream.Next(ctx)
		if err != nil || result.Kind != EventFrameResult {
			t.Fatalf("Next result = %+v, %v", result, err)
		}
		if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
			t.Fatalf("Next after final result = %v, want io.EOF", err)
		}
		select {
		case <-stream.done:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("readLoop did not exit after the final result")
		}
		select {
		case <-requestCtxDone:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("readLoop did not cancel the request context after ending without Close")
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close after natural end: %v", err)
		}
	})

	t.Run("parent context cancel ends with ErrEventStreamEnded", func(t *testing.T) {
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			flusher := eventsClientTestStartSSE(w)
			if err := eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000)); err != nil {
				return
			}
			<-r.Context().Done()
		})
		session := newEventsClientTestSession(t, server, "")
		parent, cancel := context.WithCancel(eventsClientTestContext(t))
		defer cancel()
		stream, err := session.OpenEventStream(parent, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		defer func() { _ = stream.Close() }()
		if active, nextErr := stream.Next(parent); nextErr != nil || active.Kind != EventFrameActive {
			t.Fatalf("Next active = %+v, %v", active, nextErr)
		}
		cancel()
		_, err = stream.Next(eventsClientTestShortContext(t))
		if err == nil || !errors.Is(err, ErrEventStreamEnded) || errors.Is(err, io.EOF) {
			t.Fatalf("Next after canceling the OpenEventStream context = %v, want ErrEventStreamEnded", err)
		}
	})

	t.Run("Next context timeout keeps stream open", func(t *testing.T) {
		requests := make(chan eventsClientTestRequest, 8)
		release := make(chan struct{}, 1)
		t.Cleanup(func() {
			select {
			case release <- struct{}{}:
			default:
			}
		})
		data := map[string]any{
			"id":             1,
			"type":           "target_paused",
			"at":             "2026-12-17T13:00:00Z",
			"target":         "main",
			"schema_version": 1,
		}
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			req, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			requests <- req
			flusher := eventsClientTestStartSSE(w)
			if err := eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000)); err != nil {
				return
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			frame := eventsClientTestEventFrame(id, "1", "1", "2026-12-17T13:00:01Z", data)
			if err := eventsClientTestWriteFrame(w, flusher, frame); err != nil {
				return
			}
			<-r.Context().Done()
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": "acme/widget", "target": "main"},
		})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		eventsClientTestWait(t, requests, "events/stream request")
		active, err := stream.Next(ctx)
		if err != nil || active.Kind != EventFrameActive {
			t.Fatalf("Next active = %+v, %v", active, err)
		}
		waitCtx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		_, err = stream.Next(waitCtx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Next error = %v, want context.DeadlineExceeded", err)
		}
		release <- struct{}{}
		event, err := stream.Next(eventsClientTestShortContext(t))
		if err != nil {
			t.Fatalf("Next after release: %v", err)
		}
		if event.Kind != EventFrameEvent || event.Event == nil || event.Event.EventID != "1" {
			t.Fatalf("event frame = %+v", event)
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close: %v", err)
		}
	})
}

// TestEventStreamConcurrentNextAndClose checks that concurrent Next calls
// deliver every frame once and that concurrent Close calls unblock them.
func TestEventStreamConcurrentNextAndClose(t *testing.T) {
	t.Run("concurrent Next delivers every frame once", func(t *testing.T) {
		const eventCount = 24
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			flusher := eventsClientTestStartSSE(w)
			frames := [][]byte{eventsClientTestActiveFrame(id, "0", false, 30000)}
			for i := 1; i <= eventCount; i++ {
				frames = append(frames, eventsClientTestEventFrame(
					id, fmt.Sprintf("%d", i), fmt.Sprintf("%d", i),
					"2026-12-17T13:00:00Z", map[string]any{"id": i}))
			}
			frames = append(frames, eventsClientTestFinalFrame(id, "complete"))
			for _, frame := range frames {
				if err := eventsClientTestWriteFrame(w, flusher, frame); err != nil {
					return
				}
			}
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		defer func() { _ = stream.Close() }()

		const waiters = 5
		var wg sync.WaitGroup
		var mu sync.Mutex
		var got []EventFrame
		errCh := make(chan error, waiters)
		for range waiters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					frame, err := stream.Next(ctx)
					if errors.Is(err, io.EOF) {
						return
					}
					if err != nil {
						errCh <- err
						return
					}
					mu.Lock()
					got = append(got, frame)
					mu.Unlock()
				}
			}()
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("concurrent Next calls did not finish")
		}
		select {
		case err := <-errCh:
			t.Fatalf("Next error: %v", err)
		default:
		}
		if len(got) != eventCount+2 {
			t.Fatalf("received %d frames, want %d", len(got), eventCount+2)
		}
		seenEvents := make(map[string]bool)
		activeCount, resultCount := 0, 0
		for _, frame := range got {
			switch frame.Kind {
			case EventFrameActive:
				activeCount++
			case EventFrameEvent:
				if frame.Event == nil {
					t.Fatal("event frame has nil Event")
				}
				if seenEvents[frame.Event.EventID] {
					t.Fatalf("event %s delivered twice", frame.Event.EventID)
				}
				seenEvents[frame.Event.EventID] = true
			case EventFrameResult:
				resultCount++
			default:
				t.Errorf("unexpected frame kind %q", frame.Kind)
			}
		}
		if activeCount != 1 || resultCount != 1 || len(seenEvents) != eventCount {
			t.Errorf("active=%d result=%d events=%d, want 1, 1 and %d",
				activeCount, resultCount, len(seenEvents), eventCount)
		}
	})

	t.Run("concurrent Close unblocks concurrent Next", func(t *testing.T) {
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, id, err := eventsClientTestReadAndID(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			flusher := eventsClientTestStartSSE(w)
			if err := eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000)); err != nil {
				return
			}
			<-r.Context().Done()
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		if active, err := stream.Next(ctx); err != nil || active.Kind != EventFrameActive {
			t.Fatalf("Next active = %+v, %v", active, err)
		}
		const waiters = 4
		var nextWG sync.WaitGroup
		nextErr := make(chan error, waiters)
		started := make(chan struct{}, waiters)
		for range waiters {
			nextWG.Add(1)
			go func() {
				defer nextWG.Done()
				started <- struct{}{}
				_, err := stream.Next(ctx)
				nextErr <- err
			}()
		}
		for range waiters {
			<-started
		}
		time.Sleep(20 * time.Millisecond)
		var closeWG sync.WaitGroup
		closeErrs := make(chan error, waiters)
		for range waiters {
			closeWG.Add(1)
			go func() {
				defer closeWG.Done()
				closeErrs <- stream.Close()
			}()
		}
		closeWG.Wait()
		close(closeErrs)
		for err := range closeErrs {
			if err != nil {
				t.Errorf("Close error = %v", err)
			}
		}
		nextDone := make(chan struct{})
		go func() {
			nextWG.Wait()
			close(nextDone)
		}()
		select {
		case <-nextDone:
		case <-time.After(eventsClientTestShortTimeout):
			t.Fatal("concurrent Next calls did not unblock after Close")
		}
		close(nextErr)
		for err := range nextErr {
			if !errors.Is(err, ErrEventStreamClosed) {
				t.Errorf("Next error = %v, want ErrEventStreamClosed", err)
			}
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("Close after concurrent closes: %v", err)
		}
	})
}

// TestEventStreamSSEParsing checks multi-line data frames and that malformed
// frames or mismatched subscription ids fail Next with a decoding error.
func TestEventStreamSSEParsing(t *testing.T) {
	t.Run("multi-line data", func(t *testing.T) {
		server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if _, _, err := eventsClientTestReadAndID(r); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			flusher := eventsClientTestStartSSE(w)
			frame := ": comment\n" +
				"event: message\n" +
				"data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/events/heartbeat\",\r\n" +
				"data: \"params\":{\"cursor\":\"7\",\"_meta\":{\"io.modelcontextprotocol/subscriptionId\":\"events-1\"}}}\r\n\r\n"
			if _, err := io.WriteString(w, frame); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		})
		session := newEventsClientTestSession(t, server, "")
		ctx := eventsClientTestContext(t)
		stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
		if err != nil {
			t.Fatalf("OpenEventStream: %v", err)
		}
		defer func() { _ = stream.Close() }()
		got, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if got.Kind != EventFrameHeartbeat || got.SubscriptionID != "events-1" ||
			got.Heartbeat == nil || got.Heartbeat.Cursor != "7" {
			t.Fatalf("frame = %+v, want heartbeat cursor 7", got)
		}
	})

	t.Run("invalid frames", func(t *testing.T) {
		cases := []struct {
			name          string
			frame         string
			wantSubstring string
		}{
			{
				name:          "mismatched subscription id",
				frame:         string(eventsClientTestActiveFrame("events-9", "0", false, 30000)),
				wantSubstring: "subscription id",
			},
			{
				name:          "missing active field",
				frame:         `{"jsonrpc":"2.0","method":"notifications/events/active","params":{"cursor":"0","truncated":false,"_meta":{"io.modelcontextprotocol/subscriptionId":"events-1"}}}`,
				wantSubstring: "heartbeatMs",
			},
			{
				name:          "malformed json",
				frame:         `{"jsonrpc":"2.0","method":`,
				wantSubstring: "invalid JSON",
			},
			{
				name:          "unknown notification",
				frame:         `{"jsonrpc":"2.0","method":"notifications/events/unknown","params":{"_meta":{"io.modelcontextprotocol/subscriptionId":"events-1"}}}`,
				wantSubstring: "unknown notification",
			},
			{
				name:          "wrong final id",
				frame:         `{"jsonrpc":"2.0","id":"events-9","result":{"resultType":"complete","_meta":{"io.modelcontextprotocol/subscriptionId":"events-1"}}}`,
				wantSubstring: "id =",
			},
			{
				name:          "mismatched final subscription id",
				frame:         `{"jsonrpc":"2.0","id":"events-1","result":{"resultType":"complete","_meta":{"io.modelcontextprotocol/subscriptionId":"events-9"}}}`,
				wantSubstring: "subscription id",
			},
			{
				name:          "missing event data",
				frame:         `{"jsonrpc":"2.0","method":"notifications/events/event","params":{"eventId":"1","name":"train.event","timestamp":"2026-12-17T13:00:00Z","cursor":"1","_meta":{"io.modelcontextprotocol/subscriptionId":"events-1"}}}`,
				wantSubstring: "data",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
					if _, _, err := eventsClientTestReadAndID(r); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					flusher := eventsClientTestStartSSE(w)
					_ = eventsClientTestWriteFrame(w, flusher, []byte(tc.frame))
				})
				session := newEventsClientTestSession(t, server, "")
				ctx := eventsClientTestContext(t)
				stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
				if err != nil {
					t.Fatalf("OpenEventStream: %v", err)
				}
				defer func() { _ = stream.Close() }()
				_, err = stream.Next(ctx)
				if err == nil {
					t.Fatal("Next on invalid frame returned no error")
				}
				if !strings.Contains(err.Error(), tc.wantSubstring) {
					t.Fatalf("Next error = %v, want substring %q", err, tc.wantSubstring)
				}
				if errors.Is(err, io.EOF) || errors.Is(err, ErrEventStreamClosed) || errors.Is(err, ErrEventStreamEnded) {
					t.Fatalf("Next error = %v, want a frame decoding error", err)
				}
			})
		}
	})
}

// TestMCPEventsExitCleanup checks that Exit closes open streams, cancels their
// requests and rejects further events calls.
func TestMCPEventsExitCleanup(t *testing.T) {
	requests := make(chan eventsClientTestRequest, 8)
	canceled := make(chan string, 8)
	server := newEventsClientTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		req, id, err := eventsClientTestReadAndID(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- req
		flusher := eventsClientTestStartSSE(w)
		if err := eventsClientTestWriteFrame(w, flusher, eventsClientTestActiveFrame(id, "0", false, 30000)); err != nil {
			return
		}
		<-r.Context().Done()
		canceled <- id
	})
	session := Connect(t, server.URL, "exit-key")
	t.Cleanup(session.Exit)
	ctx := eventsClientTestContext(t)
	stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"})
	if err != nil {
		t.Fatalf("OpenEventStream: %v", err)
	}
	eventsClientTestWait(t, requests, "events/stream request")
	if active, err := stream.Next(ctx); err != nil || active.Kind != EventFrameActive {
		t.Fatalf("Next active = %+v, %v", active, err)
	}
	session.Exit()
	if id := eventsClientTestWait(t, canceled, "stream cancellation after Exit"); id != "events-1" {
		t.Errorf("canceled stream = %q, want events-1", id)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, ErrEventStreamClosed) {
		t.Fatalf("Next after Exit = %v, want ErrEventStreamClosed", err)
	}
	eventsClientTestWaitFor(t, "stream and connection cleanup after Exit", func() bool {
		session.streamsMu.Lock()
		streams := len(session.streams)
		session.streamsMu.Unlock()
		session.connsMu.Lock()
		conns := len(session.conns)
		session.connsMu.Unlock()
		return streams == 0 && conns == 0
	})
	if _, err := session.ListEvents(ctx); !errors.Is(err, errSessionExited) {
		t.Fatalf("ListEvents after Exit = %v, want errSessionExited", err)
	}
	if stream, err := session.OpenEventStream(ctx, EventsStreamOptions{Name: "train.event"}); err == nil || stream != nil {
		t.Fatalf("OpenEventStream after Exit = %+v, %v; want nil stream and error", stream, err)
	} else if !errors.Is(err, errSessionExited) {
		t.Fatalf("OpenEventStream after Exit error = %v, want errSessionExited", err)
	}
	session.Exit()
}

// TestMCPEventsHarnessTrainEventSource checks events/list and events/stream
// refusal behavior against the real devflow MCP endpoint with train enabled.
func TestMCPEventsHarnessTrainEventSource(t *testing.T) {
	h := NewHarness(t, WithTrain())
	h.Start()
	session := Connect(t, h.URL(), "events-harness-key")
	t.Cleanup(session.Exit)
	ctx := eventsClientTestContext(t)

	result, err := session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if result.ResultType != "complete" {
		t.Errorf("resultType = %q, want complete", result.ResultType)
	}
	var trainEvent *EventType
	for i := range result.Events {
		if result.Events[i].Name == "train.event" {
			if trainEvent != nil {
				t.Fatal("events/list lists train.event more than once")
			}
			trainEvent = &result.Events[i]
		}
	}
	if trainEvent == nil {
		t.Fatalf("events/list does not include train.event: %+v", result.Events)
	}
	if !reflect.DeepEqual(trainEvent.Delivery, []string{"push"}) {
		t.Errorf("train.event delivery = %v, want [push]", trainEvent.Delivery)
	}
	var inputSchema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if unmarshalErr := json.Unmarshal(trainEvent.InputSchema, &inputSchema); unmarshalErr != nil {
		t.Fatalf("decode train.event inputSchema %s: %v", trainEvent.InputSchema, unmarshalErr)
	}
	for _, name := range []string{"project", "target"} {
		found := false
		for _, required := range inputSchema.Required {
			if required == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("train.event required = %v, want %q", inputSchema.Required, name)
		}
	}
	if inputSchema.Properties["project"].Type != "string" {
		t.Errorf("train.event project property = %+v, want string", inputSchema.Properties["project"])
	}

	stream, err := session.OpenEventStream(ctx, EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"target": "main"},
	})
	if stream != nil {
		_ = stream.Close()
		t.Fatalf("OpenEventStream without project returned stream %+v, want nil", stream)
	}
	var refusal *EventsRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("OpenEventStream error = %T %v, want *EventsRefusalError", err, err)
	}
	if refusal.JSONRPCError.Message == "" {
		t.Errorf("refusal JSON-RPC error = %+v, want a message", refusal.JSONRPCError)
	}

	h.Register("acme/widget", "main")
	stream, err = session.OpenEventStream(ctx, EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": "acme/widget", "target": "main"},
	})
	if err != nil {
		t.Fatalf("OpenEventStream for registered target: %v", err)
	}
	frame, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("Next active: %v", err)
	}
	if frame.Kind != EventFrameActive || frame.SubscriptionID == "" {
		t.Fatalf("first frame = %+v, want active frame with subscription id", frame)
	}
	if frame.Active == nil || frame.Active.HeartbeatMs <= 0 {
		t.Errorf("active frame = %+v, want positive heartbeat", frame.Active)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("stream.Close: %v", err)
	}
	h.Stop()
}
