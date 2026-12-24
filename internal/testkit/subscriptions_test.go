package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/mcp/eventsclient"
)

const subscriptionsTestTimeout = 10 * time.Second

type subscriptionsTestRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Cursor    *string         `json:"cursor"`
	} `json:"params"`
}

func readSubscriptionsTestRequest(t *testing.T, r *http.Request) subscriptionsTestRequest {
	t.Helper()
	if r.Method != http.MethodPost {
		t.Errorf("request method = %q, want POST", r.Method)
	}
	if r.URL.Path != mcpEndpointPath {
		t.Errorf("request path = %q, want %s", r.URL.Path, mcpEndpointPath)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("reading request body: %v", err)
		return subscriptionsTestRequest{}
	}
	var req subscriptionsTestRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Errorf("decoding request body %q: %v", body, err)
	}
	return req
}

func assertSubscriptionsTestHeaders(t *testing.T, r *http.Request, key, method string) {
	t.Helper()
	if got := r.Header.Get(sessionHeader); got != key {
		t.Errorf("request %s header = %q, want %q", sessionHeader, got, key)
	}
	if got := r.Header.Get(eventsclient.HeaderMethod); got != method {
		t.Errorf("request %s header = %q, want %q", eventsclient.HeaderMethod, got, method)
	}
	if got := r.Header.Get(eventsclient.HeaderProtocolVersion); got != eventsclient.ProtocolVersion {
		t.Errorf("request %s header = %q, want %q", eventsclient.HeaderProtocolVersion, got, eventsclient.ProtocolVersion)
	}
	if got := r.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("request Content-Type = %q, want application/json", got)
	}
	if got := r.Header.Get("Accept"); !strings.Contains(got, "text/event-stream") {
		t.Errorf("request Accept = %q, want text/event-stream", got)
	}
}

func writeSubscriptionsTestJSON(t *testing.T, w http.ResponseWriter, status int, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Errorf("encoding JSON response: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

func subscriptionsTestRPCError(id string, code int, message string, data map[string]any) map[string]any {
	rpcErr := map[string]any{
		"code":    code,
		"message": message,
	}
	if data != nil {
		rpcErr["data"] = data
	}
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   rpcErr,
	}
}

func startSubscriptionsTestSSE(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	return flusher
}

func writeSubscriptionsTestFrame(t *testing.T, w io.Writer, flusher http.Flusher, frame any) {
	t.Helper()
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Errorf("encoding SSE frame: %v", err)
		return
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", encoded)
	if flusher != nil {
		flusher.Flush()
	}
}

func subscriptionsTestNotification(id, method string, params map[string]any) map[string]any {
	params["_meta"] = map[string]any{eventsclient.MetaSubscriptionID: id}
	return map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
}

func startSubscriptionsTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func newSubscriptionsTestSession(t *testing.T, server *httptest.Server, key string) *FakeSession {
	t.Helper()
	session := Connect(t, server.URL, key)
	t.Cleanup(session.Exit)
	return session
}

func subscriptionsTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), subscriptionsTestTimeout)
	t.Cleanup(cancel)
	return ctx
}

func TestFakeSessionListEvents(t *testing.T) {
	t.Run("returns speed result with session header", func(t *testing.T) {
		const key = "list-session-key"
		var requests atomic.Int32
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			assertSubscriptionsTestHeaders(t, r, key, eventsclient.MethodList)
			req := readSubscriptionsTestRequest(t, r)
			if req.JSONRPC != "2.0" || req.ID == "" {
				t.Errorf("events/list request = %+v, want jsonrpc 2.0 with an id", req)
			}
			writeSubscriptionsTestJSON(t, w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"events": []any{
						map[string]any{
							"name":          "notify.event",
							"title":         "Notify event",
							"description":   "A notification for the subscribed session.",
							"delivery":      []string{"push"},
							"inputSchema":   map[string]any{"type": "object", "properties": map[string]any{}},
							"payloadSchema": map[string]any{"type": "object"},
						},
					},
					"resultType": "complete",
				},
			})
		})
		session := newSubscriptionsTestSession(t, server, key)
		ctx := subscriptionsTestContext(t)

		result, err := session.ListEvents(ctx)
		if err != nil {
			t.Fatalf("ListEvents: %v", err)
		}
		if result.ResultType != eventsclient.ResultTypeComplete {
			t.Errorf("ResultType = %q, want %q", result.ResultType, eventsclient.ResultTypeComplete)
		}
		if result.NextCursor != "" {
			t.Errorf("NextCursor = %q, want empty", result.NextCursor)
		}
		if len(result.Events) != 1 {
			t.Fatalf("events = %+v, want one event", result.Events)
		}
		event := result.Events[0]
		if event.Name != "notify.event" || event.Title != "Notify event" ||
			event.Description != "A notification for the subscribed session." {
			t.Errorf("event = %+v", event)
		}
		if len(event.Delivery) != 1 || event.Delivery[0] != "push" {
			t.Errorf("event delivery = %v, want [push]", event.Delivery)
		}
		for name, raw := range map[string]json.RawMessage{"inputSchema": event.InputSchema, "payloadSchema": event.PayloadSchema} {
			var schema map[string]any
			if decodeErr := json.Unmarshal(raw, &schema); decodeErr != nil || schema["type"] != "object" {
				t.Errorf("%s = %s, want an object schema", name, raw)
			}
		}

		var nilCtx context.Context
		nilResult, err := session.ListEvents(nilCtx)
		if err != nil {
			t.Fatalf("ListEvents(nil): %v", err)
		}
		if len(nilResult.Events) != 1 || nilResult.Events[0].Name != "notify.event" {
			t.Errorf("ListEvents(nil) events = %+v, want notify.event", nilResult.Events)
		}
		if got := requests.Load(); got != 2 {
			t.Errorf("requests = %d, want 2", got)
		}

		session.Exit()
		if _, err := session.ListEvents(ctx); !errors.Is(err, errSessionExited) {
			t.Errorf("ListEvents after Exit error = %v, want errSessionExited", err)
		}
	})

	t.Run("returns speed rpc error unchanged", func(t *testing.T) {
		const key = "list-rpc-key"
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			assertSubscriptionsTestHeaders(t, r, key, eventsclient.MethodList)
			req := readSubscriptionsTestRequest(t, r)
			writeSubscriptionsTestJSON(t, w, http.StatusForbidden, subscriptionsTestRPCError(
				req.ID, eventsclient.CodeForbidden, "taken over", map[string]any{"reason": "urn:devflow:taken-over"}))
		})
		session := newSubscriptionsTestSession(t, server, key)

		result, err := session.ListEvents(subscriptionsTestContext(t))
		if len(result.Events) != 0 || result.NextCursor != "" || result.ResultType != "" {
			t.Errorf("ListEvents result = %+v, want zero result", result)
		}
		var rpcErr *eventsclient.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("ListEvents error = %T %v, want *eventsclient.RPCError", err, err)
		}
		var httpErr *eventsclient.HTTPError
		if errors.As(err, &httpErr) {
			t.Errorf("ListEvents error = %T, want only *eventsclient.RPCError", err)
		}
		if rpcErr.Status != http.StatusForbidden || rpcErr.Code != eventsclient.CodeForbidden || rpcErr.Message != "taken over" {
			t.Errorf("RPCError = %+v", rpcErr)
		}
		if !strings.Contains(string(rpcErr.Data), `"reason":"urn:devflow:taken-over"`) {
			t.Errorf("RPCError data = %s, want taken-over reason", rpcErr.Data)
		}
	})

	t.Run("returns speed http error unchanged", func(t *testing.T) {
		const key = "list-http-key"
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			assertSubscriptionsTestHeaders(t, r, key, eventsclient.MethodList)
			_ = readSubscriptionsTestRequest(t, r)
			http.Error(w, "upstream failed", http.StatusBadGateway)
		})
		session := newSubscriptionsTestSession(t, server, key)

		result, err := session.ListEvents(subscriptionsTestContext(t))
		if len(result.Events) != 0 {
			t.Errorf("ListEvents result = %+v, want zero result", result)
		}
		var httpErr *eventsclient.HTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("ListEvents error = %T %v, want *eventsclient.HTTPError", err, err)
		}
		if httpErr.Status != http.StatusBadGateway || !strings.Contains(string(httpErr.Body), "upstream failed") {
			t.Errorf("HTTPError = %+v, want status 502 and upstream body", httpErr)
		}
	})

	t.Run("returns speed malformed error unchanged", func(t *testing.T) {
		const key = "list-malformed-key"
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			assertSubscriptionsTestHeaders(t, r, key, eventsclient.MethodList)
			_ = readSubscriptionsTestRequest(t, r)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		})
		session := newSubscriptionsTestSession(t, server, key)

		if _, err := session.ListEvents(subscriptionsTestContext(t)); !errors.Is(err, eventsclient.ErrMalformed) {
			t.Errorf("ListEvents error = %v, want an error wrapping eventsclient.ErrMalformed", err)
		}
	})
}

func TestFakeSessionSubscribeAndExit(t *testing.T) {
	t.Run("streams frames and exit closes open subscription", func(t *testing.T) {
		const key = "stream-session-key"
		const eventTime = "2026-02-19T15:30:00.123456789Z"
		blockedDone := make(chan struct{})
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			req := readSubscriptionsTestRequest(t, r)
			assertSubscriptionsTestHeaders(t, r, key, req.Method)
			if req.Method != eventsclient.MethodStream {
				t.Errorf("method = %q, want %q", req.Method, eventsclient.MethodStream)
				return
			}
			if got := r.Header.Get(eventsclient.HeaderName); got != req.Params.Name {
				t.Errorf("request %s header = %q, want %q", eventsclient.HeaderName, got, req.Params.Name)
			}
			switch req.Params.Name {
			case "notify.event":
				if got := string(req.Params.Arguments); got != `{"project":"p"}` {
					t.Errorf("stream arguments = %s, want {\"project\":\"p\"}", got)
				}
				flusher := startSubscriptionsTestSSE(w)
				writeSubscriptionsTestFrame(t, w, flusher, subscriptionsTestNotification(req.ID, eventsclient.MethodActive, map[string]any{
					"cursor":      "0",
					"truncated":   false,
					"heartbeatMs": 15000,
				}))
				writeSubscriptionsTestFrame(t, w, flusher, subscriptionsTestNotification(req.ID, eventsclient.MethodEvent, map[string]any{
					"eventId":   "1-1700000000000000000",
					"name":      "notify.event",
					"timestamp": eventTime,
					"data":      map[string]any{"number": 1, "event": "item.done"},
					"cursor":    "1",
				}))
				writeSubscriptionsTestFrame(t, w, flusher, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"resultType": eventsclient.ResultTypeComplete,
						"_meta":      map[string]any{eventsclient.MetaSubscriptionID: req.ID},
					},
				})
			case "blocked":
				flusher := startSubscriptionsTestSSE(w)
				writeSubscriptionsTestFrame(t, w, flusher, subscriptionsTestNotification(req.ID, eventsclient.MethodActive, map[string]any{
					"cursor":      "0",
					"truncated":   false,
					"heartbeatMs": 15000,
				}))
				<-r.Context().Done()
				close(blockedDone)
			default:
				t.Errorf("unexpected stream name %q", req.Params.Name)
			}
		})
		session := newSubscriptionsTestSession(t, server, key)
		ctx := subscriptionsTestContext(t)

		var nilCtx context.Context
		sub, err := session.Subscribe(nilCtx, eventsclient.StreamRequest{
			Name:      "notify.event",
			Arguments: json.RawMessage(`{"project":"p"}`),
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		frame, err := sub.Next()
		if err != nil {
			t.Fatalf("Next for Active: %v", err)
		}
		active, ok := frame.(eventsclient.Active)
		if !ok || active.Cursor != "0" || active.Truncated || active.Heartbeat != 15*time.Second {
			t.Fatalf("first frame = %#v, want Active cursor 0 heartbeat 15s", frame)
		}
		frame, err = sub.Next()
		if err != nil {
			t.Fatalf("Next for Event: %v", err)
		}
		event, ok := frame.(eventsclient.Event)
		if !ok {
			t.Fatalf("second frame = %T, want Event", frame)
		}
		wantTime, err := time.Parse(time.RFC3339Nano, eventTime)
		if err != nil {
			t.Fatalf("parsing event time: %v", err)
		}
		if event.ID != "1-1700000000000000000" || event.Name != "notify.event" || event.Cursor != "1" ||
			!event.Time.Equal(wantTime) || event.Time.Location() != time.UTC {
			t.Errorf("Event = %+v, want id 1-1700000000000000000 cursor 1 time %s", event, wantTime)
		}
		var data map[string]any
		if dataErr := json.Unmarshal(event.Data, &data); dataErr != nil || data["event"] != "item.done" {
			t.Errorf("Event.Data = %s, want item.done payload", event.Data)
		}
		frame, err = sub.Next()
		if err != nil {
			t.Fatalf("Next for Final: %v", err)
		}
		final, ok := frame.(eventsclient.Final)
		if !ok || final.ResultType != eventsclient.ResultTypeComplete {
			t.Fatalf("third frame = %#v, want Final complete", frame)
		}
		if nextFrame, nextErr := sub.Next(); nextFrame != nil || !errors.Is(nextErr, io.EOF) {
			t.Errorf("Next after Final = %#v, %v, want nil and io.EOF", nextFrame, nextErr)
		}
		if closeErr := sub.Close(); closeErr != nil {
			t.Errorf("closing finished subscription: %v", closeErr)
		}

		openSub, err := session.Subscribe(ctx, eventsclient.StreamRequest{Name: "blocked"})
		if err != nil {
			t.Fatalf("Subscribe blocked: %v", err)
		}
		frame, err = openSub.Next()
		if err != nil {
			t.Fatalf("Next for blocked Active: %v", err)
		}
		if _, ok := frame.(eventsclient.Active); !ok {
			t.Fatalf("blocked first frame = %T, want Active", frame)
		}

		session.Exit()
		select {
		case <-blockedDone:
		case <-time.After(subscriptionsTestTimeout):
			t.Fatal("timed out waiting for Exit to close the open stream")
		}
		if frame, err := openSub.Next(); frame != nil || !errors.Is(err, eventsclient.ErrClosed) {
			t.Errorf("Next after Exit = %#v, %v, want nil and eventsclient.ErrClosed", frame, err)
		}
		if _, err := session.ListEvents(ctx); !errors.Is(err, errSessionExited) {
			t.Errorf("ListEvents after Exit error = %v, want errSessionExited", err)
		}
		if sub, err := session.Subscribe(ctx, eventsclient.StreamRequest{Name: "blocked"}); sub != nil || !errors.Is(err, errSessionExited) {
			t.Errorf("Subscribe after Exit = %v, %v, want nil and errSessionExited", sub, err)
		}

		var exitWG sync.WaitGroup
		for range 4 {
			exitWG.Add(1)
			go func() {
				defer exitWG.Done()
				session.Exit()
			}()
		}
		exitWG.Wait()
		if _, err := session.ListEvents(ctx); !errors.Is(err, errSessionExited) {
			t.Errorf("ListEvents after repeated Exit error = %v, want errSessionExited", err)
		}
	})

	t.Run("returns speed refusal errors unchanged", func(t *testing.T) {
		const key = "refusal-session-key"
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			req := readSubscriptionsTestRequest(t, r)
			assertSubscriptionsTestHeaders(t, r, key, req.Method)
			if req.Method != eventsclient.MethodStream {
				t.Errorf("method = %q, want %q", req.Method, eventsclient.MethodStream)
				return
			}
			if got := r.Header.Get(eventsclient.HeaderName); got != req.Params.Name {
				t.Errorf("request %s header = %q, want %q", eventsclient.HeaderName, got, req.Params.Name)
			}
			switch req.Params.Name {
			case "rpc-error":
				writeSubscriptionsTestJSON(t, w, http.StatusForbidden, subscriptionsTestRPCError(
					req.ID, eventsclient.CodeForbidden, "taken over", map[string]any{"reason": "urn:devflow:taken-over"}))
			case "http-error":
				http.Error(w, "bad gateway", http.StatusBadGateway)
			case "malformed":
				writeSubscriptionsTestJSON(t, w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{},
				})
			default:
				t.Errorf("unexpected stream name %q", req.Params.Name)
			}
		})
		session := newSubscriptionsTestSession(t, server, key)
		ctx := subscriptionsTestContext(t)

		sub, err := session.Subscribe(ctx, eventsclient.StreamRequest{Name: "rpc-error"})
		if sub != nil {
			t.Errorf("Subscribe rpc-error subscription = %v, want nil", sub)
		}
		var rpcErr *eventsclient.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("Subscribe rpc-error error = %T %v, want *eventsclient.RPCError", err, err)
		}
		var httpErr *eventsclient.HTTPError
		if errors.As(err, &httpErr) {
			t.Errorf("Subscribe rpc-error error = %T, want only *eventsclient.RPCError", err)
		}
		if rpcErr.Status != http.StatusForbidden || rpcErr.Code != eventsclient.CodeForbidden || rpcErr.Message != "taken over" {
			t.Errorf("RPCError = %+v", rpcErr)
		}
		if !strings.Contains(string(rpcErr.Data), `"reason":"urn:devflow:taken-over"`) {
			t.Errorf("RPCError data = %s, want taken-over reason", rpcErr.Data)
		}

		sub, err = session.Subscribe(ctx, eventsclient.StreamRequest{Name: "http-error"})
		if sub != nil {
			t.Errorf("Subscribe http-error subscription = %v, want nil", sub)
		}
		httpErr = nil
		if !errors.As(err, &httpErr) {
			t.Fatalf("Subscribe http-error error = %T %v, want *eventsclient.HTTPError", err, err)
		}
		if httpErr.Status != http.StatusBadGateway || !strings.Contains(string(httpErr.Body), "bad gateway") {
			t.Errorf("HTTPError = %+v, want status 502 and bad gateway body", httpErr)
		}

		sub, err = session.Subscribe(ctx, eventsclient.StreamRequest{Name: "malformed"})
		if sub != nil {
			t.Errorf("Subscribe malformed subscription = %v, want nil", sub)
		}
		if !errors.Is(err, eventsclient.ErrMalformed) {
			t.Errorf("Subscribe malformed error = %v, want an error wrapping eventsclient.ErrMalformed", err)
		}
	})

	t.Run("concurrent subscribe and exit are race safe", func(t *testing.T) {
		const key = "concurrent-session-key"
		const subscribers = 4
		blockedDone := make(chan struct{}, subscribers)
		server := startSubscriptionsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			req := readSubscriptionsTestRequest(t, r)
			assertSubscriptionsTestHeaders(t, r, key, req.Method)
			switch req.Method {
			case eventsclient.MethodList:
				writeSubscriptionsTestJSON(t, w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"events":     []any{},
						"resultType": eventsclient.ResultTypeComplete,
					},
				})
			case eventsclient.MethodStream:
				if req.Params.Name != "blocked" {
					t.Errorf("unexpected stream name %q", req.Params.Name)
					return
				}
				flusher := startSubscriptionsTestSSE(w)
				writeSubscriptionsTestFrame(t, w, flusher, subscriptionsTestNotification(req.ID, eventsclient.MethodActive, map[string]any{
					"cursor":      "0",
					"truncated":   false,
					"heartbeatMs": 15000,
				}))
				<-r.Context().Done()
				blockedDone <- struct{}{}
			default:
				t.Errorf("unexpected method %q", req.Method)
			}
		})
		session := newSubscriptionsTestSession(t, server, key)
		ctx := subscriptionsTestContext(t)

		subs := make([]*eventsclient.Subscription, subscribers)
		errs := make([]error, subscribers)
		var openWG sync.WaitGroup
		for i := range subscribers {
			openWG.Add(1)
			go func(i int) {
				defer openWG.Done()
				subs[i], errs[i] = session.Subscribe(ctx, eventsclient.StreamRequest{Name: "blocked"})
			}(i)
		}
		openWG.Wait()
		for i, sub := range subs {
			if errs[i] != nil || sub == nil {
				t.Fatalf("Subscribe %d = %v, %v, want an open subscription", i, sub, errs[i])
			}
		}

		var raceWG sync.WaitGroup
		for range 4 {
			raceWG.Add(1)
			go func() {
				defer raceWG.Done()
				session.Exit()
			}()
		}
		for range 4 {
			raceWG.Add(1)
			go func() {
				defer raceWG.Done()
				_, _ = session.ListEvents(ctx)
			}()
		}
		raceWG.Wait()

		for range subscribers {
			select {
			case <-blockedDone:
			case <-time.After(subscriptionsTestTimeout):
				t.Fatal("timed out waiting for Exit to close a concurrent subscription")
			}
		}
		for i, sub := range subs {
			if frame, err := sub.Next(); frame != nil || !errors.Is(err, eventsclient.ErrClosed) {
				t.Errorf("subscription %d Next after Exit = %#v, %v, want nil and eventsclient.ErrClosed", i, frame, err)
			}
		}
		if _, err := session.ListEvents(ctx); !errors.Is(err, errSessionExited) {
			t.Errorf("ListEvents after Exit error = %v, want errSessionExited", err)
		}
		if sub, err := session.Subscribe(ctx, eventsclient.StreamRequest{Name: "blocked"}); sub != nil || !errors.Is(err, errSessionExited) {
			t.Errorf("Subscribe after Exit = %v, %v, want nil and errSessionExited", sub, err)
		}
	})

	t.Run("subscription tracker rejects exited sessions", func(t *testing.T) {
		var tracker subscriptionTracker
		var exited atomic.Bool
		exited.Store(true)
		if err := tracker.track(&eventsclient.Subscription{}, &exited); !errors.Is(err, errSessionExited) {
			t.Errorf("track on exited session error = %v, want errSessionExited", err)
		}
		tracker.closeAll()
		tracker.closeAll()
	})
}
