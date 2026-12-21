package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

var entryEquivalenceClockStart = time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)

func entryEquivalenceMCP(t testing.TB, session *testkit.FakeSession, tool string, arguments map[string]any) testkit.Result {
	t.Helper()
	result := session.CallRaw(tool, arguments)
	return trainL2ResultOK(t, result, "MCP "+tool)
}

func entryEquivalenceRequireMCPMatchesHTTP(t testing.TB, label string, result testkit.Result, httpBody []byte) {
	t.Helper()
	trainL2ResultOK(t, result, "MCP "+label)
	if len(bytes.TrimSpace(result.Body)) == 0 {
		t.Fatalf("train l2: MCP %s returned no body", label)
	}
	got := trainL2CanonicalJSON(t, result.Body, "MCP "+label)
	want := trainL2CanonicalJSON(t, httpBody, "HTTP "+label)
	if got != want {
		t.Errorf("train l2: MCP %s body = %s, want HTTP body %s", label, got, want)
	}
}

func entryEquivalenceRequireHTTPJSON(t testing.TB, response *trainL2Response, label string) []byte {
	t.Helper()
	response.RequireOK(t)
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Errorf("train l2: %s Content-Type = %q, want application/json", label, contentType)
	}
	return response.Body
}

func entryEquivalenceStatusDocument(t testing.TB, httpClient *trainL2HTTP, target string) map[string]any {
	t.Helper()
	response := httpClient.Get(trainL2TargetPath(target, "/status"))
	response.RequireOK(t)
	return response.JSON(t)
}

func entryEquivalenceStatusSegmentAcceptedAt(t testing.TB, status map[string]any, segmentID int64) string {
	t.Helper()
	rawSegments, ok := status["segments"].([]any)
	if !ok {
		t.Fatalf("train l2: train.status segments = %#v, want array", status["segments"])
	}
	for _, rawSegment := range rawSegments {
		segment, ok := rawSegment.(map[string]any)
		if !ok {
			t.Fatalf("train l2: train.status segment = %#v, want object", rawSegment)
		}
		if trainL2FieldInt(t, segment, "segment_id") != segmentID {
			continue
		}
		acceptedAt := trainL2FieldString(t, segment, "accepted_at")
		if acceptedAt == "" {
			t.Fatalf("train l2: train.status segment %d has empty accepted_at", segmentID)
		}
		return acceptedAt
	}
	t.Fatalf("train l2: train.status lacks segment %d: %v", segmentID, status["segments"])
	return ""
}

func entryEquivalenceResponseEvents(t testing.TB, httpClient *trainL2HTTP, target string) trainsvc.EventsResponse {
	t.Helper()
	response := httpClient.Get(trainL2TargetPath(target, "/events"),
		trainL2WithQuery("since", "0"), trainL2WithQuery("limit", "1000"))
	response.RequireOK(t)
	return trainL2DecodeJSON[trainsvc.EventsResponse](t, response.Body, "train.events")
}

func entryEquivalenceRequireEvent(t testing.TB, events trainsvc.EventsResponse, eventType string, wantFields map[string]any) trainsvc.Event {
	t.Helper()
	for _, event := range events.Events {
		if event.Type != eventType {
			continue
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("train l2: encoding %s event: %v", eventType, err)
		}
		fields := trainL2DecodeMap(t, encoded, eventType+" event")
		for key, want := range wantFields {
			if got := fields[key]; got != want {
				t.Errorf("train l2: %s event field %s = %#v, want %#v", eventType, key, got, want)
			}
		}
		return event
	}
	t.Fatalf("train l2: train.events lacks %s event: %+v", eventType, events.Events)
	return trainsvc.Event{}
}

func entryEquivalenceNextEventFrame(t testing.TB, stream *testkit.EventStream, ctx context.Context) testkit.EventFrame {
	t.Helper()
	for {
		frame, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("train l2: reading MCP event stream: %v", err)
		}
		if frame.Kind == testkit.EventFrameHeartbeat {
			continue
		}
		return frame
	}
}

func entryEquivalenceResultObject(t testing.TB, raw json.RawMessage, label string) map[string]any {
	t.Helper()
	envelope := trainL2DecodeMap(t, raw, label+" envelope")
	resultObject, ok := envelope["result"].(map[string]any)
	if !ok {
		t.Fatalf("train l2: %s has no result object: %s", label, raw)
	}
	return resultObject
}

// TestEntryEquivalenceOperationsMatch checks read operations and train.sync
// return identical normalized JSON through HTTP and MCP.
func TestEntryEquivalenceOperationsMatch(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	readCases := []struct {
		name      string
		path      string
		options   []trainL2RequestOption
		tool      string
		arguments map[string]any
	}{
		{
			name:      "train.status",
			path:      trainL2TargetPath(trainL2Target, "/status"),
			tool:      "train.status",
			arguments: map[string]any{"target": trainL2Target},
		},
		{
			name:      "train.config",
			path:      "/api/v1/trains/config",
			tool:      "train.config",
			arguments: map[string]any{},
		},
		{
			name:      "train.report",
			path:      trainL2TargetPath(trainL2Target, "/report"),
			options:   []trainL2RequestOption{trainL2WithQuery("limit", "5")},
			tool:      "train.report",
			arguments: map[string]any{"target": trainL2Target, "limit": 5},
		},
		{
			name:    "train.events",
			path:    trainL2TargetPath(trainL2Target, "/events"),
			options: []trainL2RequestOption{trainL2WithQuery("since", "0"), trainL2WithQuery("limit", "5")},
			tool:    "train.events",
			arguments: map[string]any{
				"target": trainL2Target, "since": 0, "limit": 5,
			},
		},
	}
	for _, testCase := range readCases {
		t.Run(testCase.name, func(t *testing.T) {
			response := f.HTTP.Get(testCase.path, testCase.options...)
			httpBody := entryEquivalenceRequireHTTPJSON(t, response, "HTTP "+testCase.name)
			result := f.Session.CallRaw(testCase.tool, testCase.arguments)
			entryEquivalenceRequireMCPMatchesHTTP(t, testCase.name, result, httpBody)
		})
	}

	t.Run("train.sync", func(t *testing.T) {
		httpResponse := f.HTTP.Post(trainL2TargetPath(trainL2Target, "/sync"), nil)
		httpBody := entryEquivalenceRequireHTTPJSON(t, httpResponse, "HTTP train.sync")
		requestsBefore := len(f.H.GitHub().Requests())
		result := f.Session.CallRaw("train.sync", map[string]any{"target": trainL2Target})
		if len(f.H.GitHub().Requests()) <= requestsBefore {
			t.Errorf("train l2: MCP train.sync made no fake GitHub request, want the shared HTTP handler path")
		}
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.sync", result, httpBody)
		document := trainL2DecodeMap(t, httpBody, "sync response")
		if _, ok := document["cursor"]; !ok {
			t.Errorf("train l2: sync response lacks cursor: %s", httpBody)
		}
		if _, ok := document["observed_at"]; !ok {
			t.Errorf("train l2: sync response lacks observed_at: %s", httpBody)
		}
	})
}

// TestEntryEquivalenceWriteOperationsMatch checks successful write operations
// return identical normalized JSON through HTTP and MCP.
func TestEntryEquivalenceWriteOperationsMatch(t *testing.T) {
	for _, testCase := range []struct {
		name          string
		slug          string
		tag           string
		mode          string
		reason        string
		extraFileBody string
	}{
		{name: "train.submit", slug: "entry-submit", tag: "entry-equivalence", extraFileBody: "submit\n"},
		{
			name: "train.submit urgent", slug: "entry-urgent", tag: "entry-equivalence-urgent",
			mode: "urgent", reason: "urgent equivalence", extraFileBody: "urgent\n",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			type submitCapture struct {
				submit           []byte
				replay           []byte
				statusAcceptedAt string
				replayAcceptedAt string
			}
			run := func(t *testing.T, useMCP bool) submitCapture {
				t.Helper()
				f := startTrainFixture(t)
				f.Sync()
				branch := "train/main/" + testCase.slug
				files := map[string]string{testCase.slug + ".txt": testCase.extraFileBody}
				head, base := f.CreateSegmentBranch(f.Project, f.Target, branch, files)
				body := map[string]any{
					"target": trainL2Target, "branch": branch, "head": head, "base": base,
					"tag": testCase.tag, "requested_by": "session-a",
				}
				if testCase.mode != "" {
					body["mode"] = testCase.mode
					body["reason"] = testCase.reason
				}
				var submitBody []byte
				if useMCP {
					result := entryEquivalenceMCP(t, f.Session, "train.submit", map[string]any{"body": body})
					submitBody = append([]byte(nil), result.Body...)
				} else {
					response := f.Submit(f.Project, body)
					submitBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.submit")...)
				}
				f.H.WaitTrainIdle()
				decoded := trainL2DecodeMap(t, submitBody, "submit response")
				if decoded["state"] != "accepted" {
					t.Errorf("train l2: submit state = %v, want accepted", decoded["state"])
				}
				if position, ok := decoded["position"].(json.Number); !ok || position.String() != "1" {
					t.Errorf("train l2: submit position = %v, want 1", decoded["position"])
				}
				acceptedAt := trainL2FieldString(t, decoded, "accepted_at")
				if acceptedAt == "" {
					t.Fatalf("train l2: submit accepted_at is empty: %s", submitBody)
				}
				if voided, ok := decoded["voided_segments"].([]any); !ok || len(voided) != 0 {
					t.Errorf("train l2: submit voided_segments = %v, want empty array", decoded["voided_segments"])
				}
				segmentID := trainL2FieldInt(t, decoded, "segment_id")
				statusAcceptedAt := entryEquivalenceStatusSegmentAcceptedAt(t,
					entryEquivalenceStatusDocument(t, f.HTTP, trainL2Target), segmentID)
				if statusAcceptedAt != acceptedAt {
					t.Errorf("train l2: submit accepted_at = %q, train.status accepted_at = %q", acceptedAt, statusAcceptedAt)
				}

				f.H.Clock().Advance(time.Minute)
				f.H.WaitTrainIdle()
				var replayBody []byte
				if useMCP {
					result := entryEquivalenceMCP(t, f.Session, "train.submit", map[string]any{"body": body})
					replayBody = append([]byte(nil), result.Body...)
				} else {
					response := f.Submit(f.Project, body)
					replayBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.submit replay")...)
				}
				replayDecoded := trainL2DecodeMap(t, replayBody, "submit replay response")
				if replayDecoded["accepted_at"] != acceptedAt {
					t.Errorf("train l2: idempotent submit accepted_at = %v, want original %q", replayDecoded["accepted_at"], acceptedAt)
				}
				replayAcceptedAt := trainL2FieldString(t, replayDecoded, "accepted_at")
				return submitCapture{
					submit: submitBody, replay: replayBody,
					statusAcceptedAt: statusAcceptedAt, replayAcceptedAt: replayAcceptedAt,
				}
			}
			var httpCapture, mcpCapture submitCapture
			t.Run("http", func(t *testing.T) { httpCapture = run(t, false) })
			t.Run("mcp", func(t *testing.T) { mcpCapture = run(t, true) })
			if got, want := trainL2CanonicalJSON(t, mcpCapture.submit, "MCP submit"),
				trainL2CanonicalJSON(t, httpCapture.submit, "HTTP submit"); got != want {
				t.Errorf("train l2: MCP submit body = %s, want HTTP body %s", got, want)
			}
			if httpCapture.statusAcceptedAt != mcpCapture.statusAcceptedAt ||
				httpCapture.statusAcceptedAt != httpCapture.replayAcceptedAt ||
				mcpCapture.statusAcceptedAt != mcpCapture.replayAcceptedAt {
				t.Errorf("train l2: accepted_at HTTP=%q status=%q replay=%q; MCP=%q status=%q replay=%q",
					httpCapture.statusAcceptedAt, httpCapture.statusAcceptedAt, httpCapture.replayAcceptedAt,
					mcpCapture.statusAcceptedAt, mcpCapture.statusAcceptedAt, mcpCapture.replayAcceptedAt)
			}
			if got, want := trainL2CanonicalJSON(t, mcpCapture.replay, "MCP submit replay"),
				trainL2CanonicalJSON(t, httpCapture.replay, "HTTP submit replay"); got != want {
				t.Errorf("train l2: MCP submit replay body = %s, want HTTP body %s", got, want)
			}
		})
	}

	t.Run("train.cancel", func(t *testing.T) {
		type cancelCapture struct {
			submit []byte
			cancel []byte
			id     int64
			base   string
			head   string
		}
		run := func(t *testing.T, useMCP bool) cancelCapture {
			t.Helper()
			f := startTrainFixture(t)
			f.Sync()
			const branch = "train/main/entry-cancel"
			files := map[string]string{"entry-cancel.txt": "cancel\n"}
			head, base := f.CreateSegmentBranch(f.Project, f.Target, branch, files)
			submitBody := map[string]any{
				"target": trainL2Target, "branch": branch, "head": head, "base": base,
				"tag": "entry-cancel", "requested_by": "session-a",
			}
			var submitResponse []byte
			if useMCP {
				result := entryEquivalenceMCP(t, f.Session, "train.submit", map[string]any{"body": submitBody})
				submitResponse = append([]byte(nil), result.Body...)
			} else {
				response := f.Submit(f.Project, submitBody)
				submitResponse = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP submit before cancel")...)
			}
			submitDoc := trainL2DecodeMap(t, submitResponse, "submit response")
			id := trainL2FieldInt(t, submitDoc, "segment_id")
			f.H.WaitTrainIdle()

			payload := map[string]any{"reason": "entry cancel", "requested_by": "ops"}
			var cancelResponse []byte
			if useMCP {
				result := entryEquivalenceMCP(t, f.Session, "train.cancel", map[string]any{"id": id, "body": payload})
				cancelResponse = append([]byte(nil), result.Body...)
			} else {
				response := f.HTTPFor(f.Project).Post(
					"/api/v1/trains/segments/"+strconv.FormatInt(id, 10)+"/cancel", payload)
				cancelResponse = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.cancel")...)
			}
			f.H.WaitTrainIdle()
			decoded := trainL2DecodeMap(t, cancelResponse, "cancel response")
			voided, ok := decoded["voided_segments"].([]any)
			if !ok || len(voided) != 1 || voided[0] != json.Number(strconv.FormatInt(id, 10)) {
				t.Errorf("train l2: cancel voided_segments = %v, want [%d]", decoded["voided_segments"], id)
			}
			if decoded["next_base"] != base {
				t.Errorf("train l2: cancel next_base = %v, want %s", decoded["next_base"], base)
			}
			events := entryEquivalenceResponseEvents(t, f.HTTP, trainL2Target)
			voidedEvent := entryEquivalenceRequireEvent(t, events, "segment_voided", map[string]any{
				"reason": "cancelled", "by": "ops", "reason_detail": "entry cancel",
			})
			if voidedEvent.SegmentID != id {
				t.Errorf("train l2: segment_voided segment_id = %d, want %d", voidedEvent.SegmentID, id)
			}
			return cancelCapture{submit: submitResponse, cancel: cancelResponse, id: id, base: base, head: head}
		}
		var httpCapture, mcpCapture cancelCapture
		t.Run("http", func(t *testing.T) { httpCapture = run(t, false) })
		t.Run("mcp", func(t *testing.T) { mcpCapture = run(t, true) })
		if httpCapture.id != mcpCapture.id || httpCapture.base != mcpCapture.base || httpCapture.head != mcpCapture.head {
			t.Fatalf("train l2: cancel fixtures differ: HTTP %d/%s/%s, MCP %d/%s/%s",
				httpCapture.id, httpCapture.base, httpCapture.head, mcpCapture.id, mcpCapture.base, mcpCapture.head)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.submit, "MCP submit"),
			trainL2CanonicalJSON(t, httpCapture.submit, "HTTP submit"); got != want {
			t.Errorf("train l2: MCP submit body = %s, want HTTP body %s", got, want)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.cancel, "MCP cancel"),
			trainL2CanonicalJSON(t, httpCapture.cancel, "HTTP cancel"); got != want {
			t.Errorf("train l2: MCP cancel body = %s, want HTTP body %s", got, want)
		}
	})

	t.Run("train.retry", func(t *testing.T) {
		type failureCapture struct {
			response []byte
			id       int64
			head     string
		}
		run := func(t *testing.T, useMCP bool) failureCapture {
			t.Helper()
			loop := testkit.NewTrainLoop(t, trainL2ProjectA).Start()
			id, head := entryEquivalenceFailedLoopSegment(t, loop, "entry-retry")
			payload := map[string]any{"requested_by": "ops"}
			var responseBody []byte
			if useMCP {
				result := entryEquivalenceMCP(t, loop.Session, "train.retry", map[string]any{"id": id, "body": payload})
				responseBody = append([]byte(nil), result.Body...)
			} else {
				httpClient := newTrainL2HTTP(t, loop.Harness, loop.Project)
				response := httpClient.Post("/api/v1/trains/segments/"+strconv.FormatInt(id, 10)+"/retry", payload)
				responseBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.retry")...)
			}
			decoded := trainL2DecodeMap(t, responseBody, "retry response")
			if decoded["state"] != "checking" {
				t.Errorf("train l2: retry state = %v, want checking", decoded["state"])
			}
			loop.Harness.WaitTrainIdle()
			httpClient := newTrainL2HTTP(t, loop.Harness, loop.Project)
			events := entryEquivalenceResponseEvents(t, httpClient, trainL2Target)
			retried := entryEquivalenceRequireEvent(t, events, "segment_retry_requested", map[string]any{"requested_by": "ops"})
			if retried.SegmentID != id {
				t.Errorf("train l2: segment_retry_requested segment_id = %d, want %d", retried.SegmentID, id)
			}
			return failureCapture{response: responseBody, id: id, head: head}
		}
		var httpCapture, mcpCapture failureCapture
		t.Run("http", func(t *testing.T) { httpCapture = run(t, false) })
		t.Run("mcp", func(t *testing.T) { mcpCapture = run(t, true) })
		if httpCapture.id != mcpCapture.id || httpCapture.head != mcpCapture.head {
			t.Fatalf("train l2: retry fixtures differ: HTTP %d/%s, MCP %d/%s",
				httpCapture.id, httpCapture.head, mcpCapture.id, mcpCapture.head)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.response, "MCP retry"),
			trainL2CanonicalJSON(t, httpCapture.response, "HTTP retry"); got != want {
			t.Errorf("train l2: MCP retry body = %s, want HTTP body %s", got, want)
		}
	})

	t.Run("train.accept", func(t *testing.T) {
		type failureCapture struct {
			response []byte
			id       int64
			head     string
		}
		run := func(t *testing.T, useMCP bool) failureCapture {
			t.Helper()
			loop := testkit.NewTrainLoop(t, trainL2ProjectA).Start()
			id, head := entryEquivalenceFailedLoopSegment(t, loop, "entry-accept")
			payload := map[string]any{"reason": "accepted failure", "requested_by": "ops"}
			var responseBody []byte
			if useMCP {
				result := entryEquivalenceMCP(t, loop.Session, "train.accept", map[string]any{"id": id, "body": payload})
				responseBody = append([]byte(nil), result.Body...)
			} else {
				httpClient := newTrainL2HTTP(t, loop.Harness, loop.Project)
				response := httpClient.Post("/api/v1/trains/segments/"+strconv.FormatInt(id, 10)+"/accept", payload)
				responseBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.accept")...)
			}
			decoded := trainL2DecodeMap(t, responseBody, "accept response")
			if decoded["state"] != "passed" {
				t.Errorf("train l2: accept state = %v, want passed", decoded["state"])
			}
			httpClient := newTrainL2HTTP(t, loop.Harness, loop.Project)
			events := entryEquivalenceResponseEvents(t, httpClient, trainL2Target)
			accepted := entryEquivalenceRequireEvent(t, events, "segment_passed", map[string]any{
				"accepted_failure": true, "reason": "accepted failure",
			})
			if accepted.SegmentID != id {
				t.Errorf("train l2: segment_passed segment_id = %d, want %d", accepted.SegmentID, id)
			}
			return failureCapture{response: responseBody, id: id, head: head}
		}
		var httpCapture, mcpCapture failureCapture
		t.Run("http", func(t *testing.T) { httpCapture = run(t, false) })
		t.Run("mcp", func(t *testing.T) { mcpCapture = run(t, true) })
		if httpCapture.id != mcpCapture.id || httpCapture.head != mcpCapture.head {
			t.Fatalf("train l2: accept fixtures differ: HTTP %d/%s, MCP %d/%s",
				httpCapture.id, httpCapture.head, mcpCapture.id, mcpCapture.head)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.response, "MCP accept"),
			trainL2CanonicalJSON(t, httpCapture.response, "HTTP accept"); got != want {
			t.Errorf("train l2: MCP accept body = %s, want HTTP body %s", got, want)
		}
	})

	t.Run("train.pause and train.resume", func(t *testing.T) {
		type pauseCapture struct {
			pause        []byte
			resume       []byte
			pausedAfter  bool
			pausedReason string
			unpausedDone bool
		}
		run := func(t *testing.T, useMCP bool) pauseCapture {
			t.Helper()
			f := startTrainFixture(t)
			f.Sync()
			pausePayload := map[string]any{"reason": "maintenance", "requested_by": "ops"}
			var pauseBody []byte
			if useMCP {
				result := entryEquivalenceMCP(t, f.Session, "train.pause", map[string]any{
					"target": trainL2Target, "body": pausePayload,
				})
				pauseBody = append([]byte(nil), result.Body...)
			} else {
				response := f.HTTPFor(f.Project).Post(trainL2TargetPath(trainL2Target, "/pause"), pausePayload)
				pauseBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.pause")...)
			}
			paused := trainL2DecodeMap(t, pauseBody, "pause response")
			if paused["state"] != "paused" || paused["reason"] != "maintenance" {
				t.Errorf("train l2: pause response = %v, want paused maintenance", paused)
			}
			statusPaused := f.Status(f.Project, f.Target)
			if !statusPaused.Paused.Paused || statusPaused.Paused.Reason != "maintenance" {
				t.Errorf("train l2: pause status paused=%v reason=%q, want true maintenance",
					statusPaused.Paused.Paused, statusPaused.Paused.Reason)
			}

			resumePayload := map[string]any{"reason": "done", "requested_by": "ops"}
			var resumeBody []byte
			if useMCP {
				result := entryEquivalenceMCP(t, f.Session, "train.resume", map[string]any{
					"target": trainL2Target, "body": resumePayload,
				})
				resumeBody = append([]byte(nil), result.Body...)
			} else {
				response := f.HTTPFor(f.Project).Post(trainL2TargetPath(trainL2Target, "/resume"), resumePayload)
				resumeBody = append([]byte(nil), entryEquivalenceRequireHTTPJSON(t, response, "HTTP train.resume")...)
			}
			resumed := trainL2DecodeMap(t, resumeBody, "resume response")
			if resumed["state"] != "running" {
				t.Errorf("train l2: resume state = %v, want running", resumed["state"])
			}
			statusResumed := f.Status(f.Project, f.Target)
			if statusResumed.Paused.Paused {
				t.Errorf("train l2: resume status paused = %v, want false", statusResumed.Paused.Paused)
			}
			events := entryEquivalenceResponseEvents(t, f.HTTP, trainL2Target)
			entryEquivalenceRequireEvent(t, events, "target_paused", map[string]any{
				"target": trainL2Target, "reason": "maintenance", "requested_by": "ops",
			})
			entryEquivalenceRequireEvent(t, events, "target_resumed", map[string]any{
				"target": trainL2Target, "reason": "done", "requested_by": "ops",
			})
			return pauseCapture{
				pause: pauseBody, resume: resumeBody,
				pausedAfter: statusPaused.Paused.Paused, pausedReason: statusPaused.Paused.Reason,
				unpausedDone: !statusResumed.Paused.Paused,
			}
		}
		var httpCapture, mcpCapture pauseCapture
		t.Run("http", func(t *testing.T) { httpCapture = run(t, false) })
		t.Run("mcp", func(t *testing.T) { mcpCapture = run(t, true) })
		if !httpCapture.pausedAfter || !mcpCapture.pausedAfter ||
			httpCapture.pausedReason != mcpCapture.pausedReason ||
			!httpCapture.unpausedDone || !mcpCapture.unpausedDone {
			t.Errorf("train l2: pause/resume statuses differ: HTTP %+v, MCP %+v", httpCapture, mcpCapture)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.pause, "MCP pause"),
			trainL2CanonicalJSON(t, httpCapture.pause, "HTTP pause"); got != want {
			t.Errorf("train l2: MCP pause body = %s, want HTTP body %s", got, want)
		}
		if got, want := trainL2CanonicalJSON(t, mcpCapture.resume, "MCP resume"),
			trainL2CanonicalJSON(t, httpCapture.resume, "HTTP resume"); got != want {
			t.Errorf("train l2: MCP resume body = %s, want HTTP body %s", got, want)
		}
	})
}

func entryEquivalenceFailedLoopSegment(t *testing.T, loop *testkit.TrainLoop, slug string) (int64, string) {
	t.Helper()
	branch := "train/" + loop.Target + "/" + slug
	head, base := loop.CreateSegmentBranch(branch, map[string]string{slug + ".txt": slug + "\n"})
	check := loop.ScriptRequiredCheck("unit", head, branch)
	submitResult := loop.Submit(testkit.TrainLoopSubmit{
		Project: loop.Project, Branch: branch, Head: head, Base: base,
		Tag: slug, RequestedBy: "ops",
	})
	submitResult = trainL2ResultOK(t, submitResult, "submit for "+slug)
	submit := trainL2DecodeJSON[trainsvc.SubmitResponse](t, submitResult.Body, "submit")
	loop.Sync()
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check, "failure")
	loop.Advance(20 * time.Second)
	loop.Sync()

	httpClient := newTrainL2HTTP(t, loop.Harness, loop.Project)
	for attempt := range 5 {
		response := httpClient.Get(trainL2TargetPath(loop.Target, "/status"))
		response.RequireOK(t)
		status := trainL2DecodeJSON[trainsvc.StatusResponse](t, response.Body, "status")
		for _, segment := range status.Segments {
			if segment.SegmentID == submit.SegmentID && segment.State == "failed" {
				return submit.SegmentID, head
			}
		}
		if attempt == 4 {
			t.Fatalf("train l2: segment %d did not reach failed: %+v", submit.SegmentID, status.Segments)
		}
		loop.Advance(20 * time.Second)
		loop.Sync()
	}
	return submit.SegmentID, head
}

// TestEntryEquivalenceProblemDocuments checks replayed non-2xx error responses
// from HTTP and MCP carry identical problem document bytes, with shared-error
// operations reporting apperr problem types in the urn:devflow: namespace.
func TestEntryEquivalenceProblemDocuments(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	appErrCases := []struct {
		name        string
		method      string
		path        string
		body        any
		tool        string
		arguments   map[string]any
		wantStatus  int
		wantCode    apperr.Code
		checkFields map[string]any
	}{
		{
			name: "disallowed target pause", method: http.MethodPost,
			path: trainL2TargetPath("not-allowed", "/pause"),
			body: map[string]any{"reason": "hold", "requested_by": "ops"},
			tool: "train.pause",
			arguments: map[string]any{
				"target": "not-allowed",
				"body":   map[string]any{"reason": "hold", "requested_by": "ops"},
			},
			wantStatus:  http.StatusBadRequest,
			wantCode:    apperr.InvalidArgument,
			checkFields: map[string]any{"target": "not-allowed"},
		},
		{
			name: "pause missing requested_by", method: http.MethodPost,
			path: trainL2TargetPath(trainL2Target, "/pause"),
			body: map[string]any{"reason": "hold"},
			tool: "train.pause",
			arguments: map[string]any{
				"target": trainL2Target,
				"body":   map[string]any{"reason": "hold"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name: "resume while running", method: http.MethodPost,
			path: trainL2TargetPath(trainL2Target, "/resume"),
			body: map[string]any{"requested_by": "ops"},
			tool: "train.resume",
			arguments: map[string]any{
				"target": trainL2Target,
				"body":   map[string]any{"requested_by": "ops"},
			},
			wantStatus: http.StatusConflict,
			wantCode:   apperr.InvalidState,
		},
	}
	for _, testCase := range appErrCases {
		t.Run("apperr/"+testCase.name, func(t *testing.T) {
			httpResponse := f.HTTP.MustDo(t, testCase.method, testCase.path, testCase.body)
			httpDoc := httpResponse.RequireAppError(t, testCase.wantStatus, testCase.wantCode)
			result := f.Session.CallRaw(testCase.tool, testCase.arguments)
			mcpDoc := trainL2ResultAppError(t, result, "MCP "+testCase.tool, testCase.wantStatus, testCase.wantCode)
			if got, want := trainL2CanonicalJSON(t, result.Body, "MCP problem"),
				trainL2CanonicalJSON(t, httpResponse.Body, "HTTP problem"); got != want {
				t.Errorf("train l2: MCP problem body = %s, want HTTP body %s", got, want)
			}
			for _, document := range []apperr.Document{httpDoc, mcpDoc} {
				for key, want := range testCase.checkFields {
					got, exists := document.Ext[key]
					if !exists {
						t.Errorf("train l2: %s problem lacks extension %q: %+v", testCase.name, key, document.Ext)
						continue
					}
					if got != want {
						t.Errorf("train l2: %s problem extension %q = %#v, want %#v", testCase.name, key, got, want)
					}
				}
				if testCase.name == "disallowed target pause" {
					rawTargets, ok := document.Ext["allowed_targets"].([]any)
					if !ok || len(rawTargets) != 1 || rawTargets[0] != trainL2Target {
						t.Errorf("train l2: %s problem allowed_targets = %#v, want [%s]",
							testCase.name, document.Ext["allowed_targets"], trainL2Target)
					}
				}
			}
		})
	}

	otherCases := []struct {
		name        string
		method      string
		path        string
		body        any
		options     []trainL2RequestOption
		tool        string
		arguments   map[string]any
		wantStatus  int
		wantCode    apperr.Code
		checkFields map[string]any
	}{
		{
			name: "disallowed target status", method: http.MethodGet,
			path: trainL2TargetPath("not-allowed", "/status"),
			tool: "train.status", arguments: map[string]any{"target": "not-allowed"},
			wantStatus:  http.StatusBadRequest,
			wantCode:    apperr.InvalidArgument,
			checkFields: map[string]any{"target": "not-allowed"},
		},
		{
			name: "missing segment accept", method: http.MethodPost,
			path: "/api/v1/trains/segments/999999/accept",
			body: map[string]any{"reason": "missing", "requested_by": "ops"},
			tool: "train.accept",
			arguments: map[string]any{
				"id":   999999,
				"body": map[string]any{"reason": "missing", "requested_by": "ops"},
			},
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.NotFound,
		},
		{
			name: "events invalid limit", method: http.MethodGet,
			path:    trainL2TargetPath(trainL2Target, "/events"),
			options: []trainL2RequestOption{trainL2WithQuery("limit", "abc")},
			tool:    "train.events",
			arguments: map[string]any{
				"target": trainL2Target, "limit": "abc",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
	}
	for _, testCase := range otherCases {
		t.Run("replay/"+testCase.name, func(t *testing.T) {
			httpResponse := f.HTTP.MustDo(t, testCase.method, testCase.path, testCase.body, testCase.options...)
			httpDocument := httpResponse.RequireAppError(t, testCase.wantStatus, testCase.wantCode)
			for key, want := range testCase.checkFields {
				if got := httpDocument.Ext[key]; got != want {
					t.Errorf("train l2: HTTP %s problem extension %q = %#v, want %#v", testCase.name, key, got, want)
				}
			}
			result := f.Session.CallRaw(testCase.tool, testCase.arguments)
			mcpDocument := trainL2ResultAppError(t, result, "MCP "+testCase.tool, testCase.wantStatus, testCase.wantCode)
			for key, want := range testCase.checkFields {
				if got := mcpDocument.Ext[key]; got != want {
					t.Errorf("train l2: MCP %s problem extension %q = %#v, want %#v", testCase.name, key, got, want)
				}
			}
			if got, want := trainL2CanonicalJSON(t, result.Body, "MCP problem"),
				trainL2CanonicalJSON(t, httpResponse.Body, "HTTP problem"); got != want {
				t.Errorf("train l2: MCP %s problem body = %s, want HTTP body %s", testCase.name, got, want)
			}
		})
	}
}

// TestEntryEquivalenceWatchStream checks HTTP SSE watch and MCP events/stream
// deliver the same events in order and both end after target removal.
func TestEntryEquivalenceWatchStream(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	watch := f.OpenWatch(f.Project, f.Target)
	t.Cleanup(watch.Close)
	readyFrame := watch.Next(t)
	if readyFrame.Event != "message" {
		t.Fatalf("train l2: watch ready event = %q, want message", readyFrame.Event)
	}
	ready := trainL2DecodeMap(t, []byte(readyFrame.Data), "watch ready")
	if ready["type"] != "ready" || ready["target"] != trainL2Target {
		t.Errorf("train l2: watch ready = %v, want type ready target %q", ready, trainL2Target)
	}
	readyCursor := trainL2FieldInt(t, ready, "cursor")
	if readyCursor != 0 {
		t.Errorf("train l2: watch ready cursor = %d, want 0", readyCursor)
	}
	if observedAt := trainL2FieldString(t, ready, "observed_at"); observedAt != entryEquivalenceClockStart.Format(time.RFC3339) {
		t.Errorf("train l2: watch ready observed_at = %q, want %v", observedAt, entryEquivalenceClockStart)
	}

	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()
	stream, err := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	if err != nil {
		t.Fatalf("train l2: OpenEventStream: %v", err)
	}
	defer func() { _ = stream.Close() }()
	active := entryEquivalenceNextEventFrame(t, stream, ctx)
	if active.Kind != testkit.EventFrameActive || active.Active == nil {
		t.Fatalf("train l2: first MCP event frame = %+v, want active", active)
	}
	if active.Active.Cursor != strconv.FormatInt(readyCursor, 10) {
		t.Errorf("train l2: MCP active cursor = %q, want %d", active.Active.Cursor, readyCursor)
	}
	if active.Active.Truncated {
		t.Errorf("train l2: MCP active frame truncated without requested cursor")
	}
	if active.SubscriptionID == "" {
		t.Errorf("train l2: MCP active frame has empty subscription id")
	}

	pauseResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/pause"),
		map[string]any{"reason": "maintenance", "requested_by": "ops"})
	pauseResponse.RequireOK(t)
	resumeResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/resume"),
		map[string]any{"reason": "done", "requested_by": "ops"})
	resumeResponse.RequireOK(t)

	nextHTTPFrame := func(wantType string) (map[string]any, []byte) {
		t.Helper()
		frame := watch.Next(t)
		if frame.Event != "message" {
			t.Errorf("train l2: watch event name = %q, want message", frame.Event)
		}
		raw := []byte(frame.Data)
		payload := trainL2DecodeMap(t, raw, "watch "+wantType)
		if payload["type"] != wantType {
			t.Errorf("train l2: watch event type = %v, want %q", payload["type"], wantType)
		}
		if payload["target"] != trainL2Target {
			t.Errorf("train l2: watch event target = %v, want %q", payload["target"], trainL2Target)
		}
		return payload, raw
	}

	for _, wantType := range []string{"target_paused", "target_resumed"} {
		payload, watchRaw := nextHTTPFrame(wantType)
		if version, ok := payload["schema_version"].(json.Number); !ok || version.String() != "1" {
			t.Errorf("train l2: %s schema_version = %v, want 1", wantType, payload["schema_version"])
		}
		switch wantType {
		case "target_paused":
			if payload["reason"] != "maintenance" || payload["requested_by"] != "ops" {
				t.Errorf("train l2: target_paused payload = %v", payload)
			}
		case "target_resumed":
			if payload["reason"] != "done" || payload["requested_by"] != "ops" {
				t.Errorf("train l2: target_resumed payload = %v", payload)
			}
		}
		eventFrame := entryEquivalenceNextEventFrame(t, stream, ctx)
		if eventFrame.Kind != testkit.EventFrameEvent || eventFrame.Event == nil {
			t.Fatalf("train l2: MCP event frame for %s = %+v, want event", wantType, eventFrame)
		}
		if eventFrame.Event.Name != "train.event" {
			t.Errorf("train l2: MCP %s event name = %q, want train.event", wantType, eventFrame.Event.Name)
		}
		if got, want := trainL2CanonicalJSON(t, eventFrame.Event.Data, "MCP "+wantType),
			trainL2CanonicalJSON(t, watchRaw, "HTTP watch "+wantType); got != want {
			t.Errorf("train l2: %s MCP payload = %s, HTTP watch payload = %s", wantType, got, want)
		}
	}

	mainHead, ok := f.Repo.RemoteHead(f.Target)
	if !ok || mainHead == "" {
		t.Fatalf("train l2: target %q has no remote head before removal", f.Target)
	}
	entryEquivalenceDeleteTargetAndSync(t, f)

	missing, missingRaw := nextHTTPFrame("target_missing")
	if missing["last_head"] != mainHead {
		t.Errorf("train l2: target_missing last_head = %v, want %s", missing["last_head"], mainHead)
	}
	if voided, ok := missing["voided_segments"].([]any); !ok || len(voided) != 0 {
		t.Errorf("train l2: target_missing voided_segments = %v, want empty array", missing["voided_segments"])
	}
	watch.ExpectEnd(t)

	missingFrame := entryEquivalenceNextEventFrame(t, stream, ctx)
	if missingFrame.Kind != testkit.EventFrameEvent || missingFrame.Event == nil {
		t.Fatalf("train l2: MCP frame after target removal = %+v, want event", missingFrame)
	}
	missingPayload := trainL2DecodeMap(t, missingFrame.Event.Data, "MCP target_missing")
	if missingPayload["type"] != "target_missing" {
		t.Errorf("train l2: MCP target_missing type = %v, want target_missing", missingPayload["type"])
	}
	if got, want := trainL2CanonicalJSON(t, missingFrame.Event.Data, "MCP target_missing"),
		trainL2CanonicalJSON(t, missingRaw, "HTTP watch target_missing"); got != want {
		t.Errorf("train l2: target_missing MCP payload = %s, HTTP watch payload = %s", got, want)
	}
	terminated := entryEquivalenceNextEventFrame(t, stream, ctx)
	if terminated.Kind != testkit.EventFrameTerminated || terminated.Error == nil {
		t.Fatalf("train l2: frame after target_missing = %+v, want terminated", terminated)
	}
	if terminated.Error.Code != -32023 {
		t.Errorf("train l2: terminated error code = %d, want -32023", terminated.Error.Code)
	}
	resultFrame := entryEquivalenceNextEventFrame(t, stream, ctx)
	if resultFrame.Kind != testkit.EventFrameResult || resultFrame.Result == nil {
		t.Fatalf("train l2: frame after terminated = %+v, want final result", resultFrame)
	}
	if resultFrame.Result.ResultType != "complete" {
		t.Errorf("train l2: final result type = %q, want complete", resultFrame.Result.ResultType)
	}
	resultObject := entryEquivalenceResultObject(t, resultFrame.Raw, "final result")
	if _, present := resultObject["events"]; present {
		t.Errorf("train l2: final result carries events: %s", resultFrame.Raw)
	}
	if len(resultObject) != 2 {
		t.Errorf("train l2: final result fields = %v, want resultType and _meta only", resultObject)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Errorf("train l2: Next after final result = %v, want io.EOF", err)
	}
}

// TestEntryEquivalenceEmptyResultsAcrossSubscriptions checks two concurrent
// subscriptions both receive target_missing, terminated and an empty final
// result without mixing frames.
func TestEntryEquivalenceEmptyResultsAcrossSubscriptions(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()
	openStream := func() (*testkit.EventStream, testkit.EventFrame) {
		t.Helper()
		stream, err := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
		})
		if err != nil {
			t.Fatalf("train l2: OpenEventStream: %v", err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		active := entryEquivalenceNextEventFrame(t, stream, ctx)
		if active.Kind != testkit.EventFrameActive || active.Active == nil {
			t.Fatalf("train l2: first event frame = %+v, want active", active)
		}
		if active.Active.Cursor != "0" {
			t.Errorf("train l2: active cursor = %q, want 0", active.Active.Cursor)
		}
		return stream, active
	}
	streamA, activeA := openStream()
	streamB, activeB := openStream()
	if activeA.SubscriptionID == "" || activeB.SubscriptionID == "" {
		t.Fatalf("train l2: subscription ids = %q and %q, want non-empty", activeA.SubscriptionID, activeB.SubscriptionID)
	}
	if activeA.SubscriptionID == activeB.SubscriptionID {
		t.Fatalf("train l2: two subscriptions share subscription id %q", activeA.SubscriptionID)
	}

	mainHead, ok := f.Repo.RemoteHead(f.Target)
	if !ok || mainHead == "" {
		t.Fatalf("train l2: target %q has no remote head before removal", f.Target)
	}
	entryEquivalenceDeleteTargetAndSync(t, f)

	readMissing := func(label string, stream *testkit.EventStream, wantSubscription string) {
		t.Helper()
		frame := entryEquivalenceNextEventFrame(t, stream, ctx)
		if frame.Kind != testkit.EventFrameEvent || frame.Event == nil {
			t.Fatalf("train l2: %s frame after target removal = %+v, want event", label, frame)
		}
		if frame.SubscriptionID != wantSubscription {
			t.Errorf("train l2: %s target_missing subscription id = %q, want %q", label, frame.SubscriptionID, wantSubscription)
		}
		payload := trainL2DecodeMap(t, frame.Event.Data, label+" target_missing")
		if payload["type"] != "target_missing" {
			t.Errorf("train l2: %s event type = %v, want target_missing", label, payload["type"])
		}
		if payload["last_head"] != mainHead {
			t.Errorf("train l2: %s target_missing last_head = %v, want %s", label, payload["last_head"], mainHead)
		}
		if voided, ok := payload["voided_segments"].([]any); !ok || len(voided) != 0 {
			t.Errorf("train l2: %s target_missing voided_segments = %v, want empty array", label, payload["voided_segments"])
		}
	}
	readMissing("first", streamA, activeA.SubscriptionID)
	readMissing("second", streamB, activeB.SubscriptionID)

	readTerminated := func(label string, stream *testkit.EventStream, wantSubscription string) {
		t.Helper()
		frame := entryEquivalenceNextEventFrame(t, stream, ctx)
		if frame.Kind != testkit.EventFrameTerminated || frame.Error == nil {
			t.Fatalf("train l2: %s frame after target_missing = %+v, want terminated", label, frame)
		}
		if frame.SubscriptionID != wantSubscription {
			t.Errorf("train l2: %s terminated subscription id = %q, want %q", label, frame.SubscriptionID, wantSubscription)
		}
		if frame.Error.Code != -32023 {
			t.Errorf("train l2: %s terminated error code = %d, want -32023", label, frame.Error.Code)
		}
	}
	readTerminated("first", streamA, activeA.SubscriptionID)
	readTerminated("second", streamB, activeB.SubscriptionID)

	readResult := func(label string, stream *testkit.EventStream, wantSubscription string) {
		t.Helper()
		frame := entryEquivalenceNextEventFrame(t, stream, ctx)
		if frame.Kind != testkit.EventFrameResult || frame.Result == nil {
			t.Fatalf("train l2: %s frame after terminated = %+v, want final result", label, frame)
		}
		if frame.SubscriptionID != wantSubscription {
			t.Errorf("train l2: %s result subscription id = %q, want %q", label, frame.SubscriptionID, wantSubscription)
		}
		if frame.Result.ResultType != "complete" {
			t.Errorf("train l2: %s final result type = %q, want complete", label, frame.Result.ResultType)
		}
		resultObject := entryEquivalenceResultObject(t, frame.Raw, label+" final result")
		if _, present := resultObject["events"]; present {
			t.Errorf("train l2: %s final result carries events: %s", label, frame.Raw)
		}
		if len(resultObject) != 2 {
			t.Errorf("train l2: %s final result fields = %v, want resultType and _meta only", label, resultObject)
		}
		if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
			t.Errorf("train l2: %s Next after final result = %v, want io.EOF", label, err)
		}
	}
	readResult("first", streamA, activeA.SubscriptionID)
	readResult("second", streamB, activeB.SubscriptionID)
}

func entryEquivalenceDeleteTargetAndSync(t testing.TB, f *trainL2Fixture) {
	t.Helper()
	if err := f.Repo.DeleteRemoteRef(f.Target); err != nil {
		t.Fatalf("train l2: deleting remote target %q: %v", f.Target, err)
	}
	response := f.HTTP.Post(trainL2TargetPath(f.Target, "/sync"), nil)
	response.RequireAppError(t, http.StatusNotFound, apperr.NotFound)
	f.H.WaitTrainIdle()
}

// TestEntryEquivalenceScalarLiteralsAndProjectRules checks scalar literal path
// and query arguments and project resolution rules produce equivalent HTTP and
// MCP results and event scoping.
func TestEntryEquivalenceScalarLiteralsAndProjectRules(t *testing.T) {
	f := startTwoProjectFixture(t)
	f.SyncTarget(f.A.Name, f.A.Target)
	f.SyncTarget(f.B.Name, f.B.Target)

	t.Run("scalar query arguments", func(t *testing.T) {
		response := f.HTTPFor(f.A.Name).Get(trainL2TargetPath(f.A.Target, "/events"),
			trainL2WithQuery("since", "0"), trainL2WithQuery("limit", "5"))
		httpBody := entryEquivalenceRequireHTTPJSON(t, response, "HTTP events")
		for _, arguments := range []map[string]any{
			{"target": f.A.Target, "since": 0, "limit": 5},
			{"target": f.A.Target, "since": "0", "limit": "5"},
		} {
			result := f.A.Session.CallRaw("train.events", arguments)
			entryEquivalenceRequireMCPMatchesHTTP(t, "train.events scalar query", result, httpBody)
		}
		reportResponse := f.HTTPFor(f.A.Name).Get(trainL2TargetPath(f.A.Target, "/report"),
			trainL2WithQuery("limit", "5"))
		reportHTTPBody := entryEquivalenceRequireHTTPJSON(t, reportResponse, "HTTP report")
		for _, limit := range []any{5, "5"} {
			result := f.A.Session.CallRaw("train.report", map[string]any{"target": f.A.Target, "limit": limit})
			entryEquivalenceRequireMCPMatchesHTTP(t, "train.report scalar query", result, reportHTTPBody)
		}
	})

	t.Run("scalar path arguments", func(t *testing.T) {
		payload := map[string]any{"reason": "missing", "requested_by": "ops"}
		httpResponse := f.HTTPFor(f.A.Name).Post("/api/v1/trains/segments/999999/accept", payload)
		if httpResponse.Status != http.StatusNotFound {
			t.Fatalf("train l2: HTTP missing accept status = %d, want 404; body %s",
				httpResponse.Status, strings.TrimSpace(httpResponse.Text()))
		}
		httpCanonical := trainL2CanonicalJSON(t, httpResponse.Body, "HTTP missing accept")
		for _, id := range []any{json.Number("999999"), "999999"} {
			result := f.A.Session.CallRaw("train.accept", map[string]any{"id": id, "body": payload})
			if result.Err != nil {
				t.Fatalf("train l2: MCP train.accept id %#v failed: %v", id, result.Err)
			}
			if result.Status != http.StatusNotFound {
				t.Fatalf("train l2: MCP train.accept id %#v status = %d, want 404; body %s",
					id, result.Status, result.Body)
			}
			if got := trainL2CanonicalJSON(t, result.Body, "MCP missing accept"); got != httpCanonical {
				t.Errorf("train l2: MCP train.accept id %#v body = %s, want HTTP body %s", id, got, httpCanonical)
			}
		}
		boolHTTP := f.HTTPFor(f.A.Name).Get(trainL2TargetPath("true", "/status"))
		if boolHTTP.Status != http.StatusBadRequest {
			t.Fatalf("train l2: HTTP status true status = %d, want 400; body %s",
				boolHTTP.Status, strings.TrimSpace(boolHTTP.Text()))
		}
		boolCanonical := trainL2CanonicalJSON(t, boolHTTP.Body, "HTTP status true")
		boolResult := f.A.Session.CallRaw("train.status", map[string]any{"target": true})
		if boolResult.Err != nil {
			t.Fatalf("train l2: MCP train.status target true failed: %v", boolResult.Err)
		}
		if boolResult.Status != http.StatusBadRequest {
			t.Fatalf("train l2: MCP train.status target true status = %d, want 400; body %s",
				boolResult.Status, boolResult.Body)
		}
		if got := trainL2CanonicalJSON(t, boolResult.Body, "MCP status true"); got != boolCanonical {
			t.Errorf("train l2: MCP train.status target true body = %s, want HTTP body %s", got, boolCanonical)
		}
	})

	t.Run("project resolution", func(t *testing.T) {
		sessionConfig := f.HTTP.MustDo(t, http.MethodGet, "/api/v1/trains/config", nil,
			trainL2WithoutProject(), trainL2WithSessionKey(f.A.Session.Key()))
		sessionConfigBody := entryEquivalenceRequireHTTPJSON(t, sessionConfig, "HTTP session config")
		explicitConfig := f.HTTPFor(f.B.Name).Get("/api/v1/trains/config")
		explicitConfigBody := entryEquivalenceRequireHTTPJSON(t, explicitConfig, "HTTP explicit config B")

		entryEquivalenceRequireMCPMatchesHTTP(t, "train.config session default",
			f.A.Session.CallRaw("train.config", map[string]any{}), sessionConfigBody)
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.config explicit override",
			f.A.Session.CallRaw("train.config", map[string]any{"project": f.B.Name}), explicitConfigBody)

		anonymous := f.AnonymousSession()
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.config anonymous explicit project",
			anonymous.CallRaw("train.config", map[string]any{"project": f.B.Name}), explicitConfigBody)
		missingProject := anonymous.CallRaw("train.pause", map[string]any{
			"target": f.A.Target,
			"body":   map[string]any{"reason": "hold", "requested_by": "ops"},
		})
		trainL2ResultAppError(t, missingProject, "train.pause anonymous missing project",
			http.StatusBadRequest, apperr.InvalidArgument)

		pauseResult := entryEquivalenceMCP(t, f.A.Session, "train.pause", map[string]any{
			"project": f.B.Name,
			"target":  f.B.Target,
			"body":    map[string]any{"reason": "beta-hold", "requested_by": "ops"},
		})
		if document := trainL2DecodeMap(t, pauseResult.Body, "pause response"); document["state"] != "paused" || document["reason"] != "beta-hold" {
			t.Errorf("train l2: MCP project B pause = %v, want paused beta-hold", document)
		}
		statusA := f.Status(f.A.Name, f.A.Target)
		statusB := f.Status(f.B.Name, f.B.Target)
		if statusA.Paused.Paused || !statusB.Paused.Paused || statusB.Paused.Reason != "beta-hold" {
			t.Errorf("train l2: statuses after MCP project B pause: A paused=%v, B paused=%v reason=%q",
				statusA.Paused.Paused, statusB.Paused.Paused, statusB.Paused.Reason)
		}

		httpStatusA := f.HTTPFor(f.A.Name).Get(trainL2TargetPath(f.A.Target, "/status"))
		httpStatusABody := entryEquivalenceRequireHTTPJSON(t, httpStatusA, "HTTP status A")
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.status session default",
			f.A.Session.CallRaw("train.status", map[string]any{"target": f.A.Target}), httpStatusABody)
		httpStatusB := f.HTTPFor(f.B.Name).Get(trainL2TargetPath(f.B.Target, "/status"))
		httpStatusBBody := entryEquivalenceRequireHTTPJSON(t, httpStatusB, "HTTP status B")
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.status explicit override",
			f.A.Session.CallRaw("train.status", map[string]any{"project": f.B.Name, "target": f.B.Target}), httpStatusBBody)

		eventsA := f.HTTPFor(f.A.Name).Get(trainL2TargetPath(f.A.Target, "/events"),
			trainL2WithQuery("since", "0"), trainL2WithQuery("limit", "1000"))
		eventsABody := entryEquivalenceRequireHTTPJSON(t, eventsA, "HTTP events A")
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.events session default",
			f.A.Session.CallRaw("train.events", map[string]any{"target": f.A.Target, "since": 0, "limit": 1000}), eventsABody)
		eventsB := f.HTTPFor(f.B.Name).Get(trainL2TargetPath(f.B.Target, "/events"),
			trainL2WithQuery("since", "0"), trainL2WithQuery("limit", "1000"))
		eventsBBody := entryEquivalenceRequireHTTPJSON(t, eventsB, "HTTP events B")
		entryEquivalenceRequireMCPMatchesHTTP(t, "train.events explicit override",
			f.A.Session.CallRaw("train.events", map[string]any{"project": f.B.Name, "target": f.B.Target, "since": 0, "limit": 1000}), eventsBBody)
		eventsADoc := trainL2DecodeJSON[trainsvc.EventsResponse](t, eventsABody, "events A")
		if len(eventsADoc.Events) != 0 {
			t.Errorf("train l2: project A events = %+v, want none after project B pause", eventsADoc.Events)
		}
		eventsBDoc := trainL2DecodeJSON[trainsvc.EventsResponse](t, eventsBBody, "events B")
		if len(eventsBDoc.Events) != 1 || eventsBDoc.Events[0].Type != "target_paused" || eventsBDoc.Events[0].Target != f.B.Target {
			t.Errorf("train l2: project B events = %+v, want one target_paused", eventsBDoc.Events)
		}
	})

	t.Run("event project rule", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
		defer cancel()
		stream, err := f.A.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"target": f.A.Target},
		})
		if stream != nil {
			_ = stream.Close()
			t.Fatalf("train l2: missing project returned a stream: %#v", stream)
		}
		var refusal *testkit.EventsRefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("train l2: missing project error = %T %v, want *EventsRefusalError", err, err)
		}
		if refusal.HTTPStatus != http.StatusBadRequest || refusal.JSONRPCError.Code != -32602 ||
			!strings.Contains(strings.ToLower(refusal.JSONRPCError.Message), "schema") {
			t.Errorf("train l2: missing project refusal = HTTP %d code %d message %q, want 400 -32602 schema",
				refusal.HTTPStatus, refusal.JSONRPCError.Code, refusal.JSONRPCError.Message)
		}
		stream, err = f.A.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.A.Name, "target": f.A.Target},
		})
		if err != nil {
			t.Fatalf("train l2: OpenEventStream with explicit project: %v", err)
		}
		defer func() { _ = stream.Close() }()
		frame := entryEquivalenceNextEventFrame(t, stream, ctx)
		if frame.Kind != testkit.EventFrameActive || frame.Active == nil || frame.SubscriptionID == "" {
			t.Errorf("train l2: explicit project event frame = %+v, want active with subscription id", frame)
		}
	})
}
