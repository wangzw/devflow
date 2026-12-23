package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const (
	mcpEventsRefusalTimeout = 10 * time.Second
	mcpEventsNextTimeout    = 10 * time.Second
	mcpEventsOpenedLog      = "mcp: an event subscription has opened"
	mcpEventsEndedLog       = "mcp: an event subscription has ended"
)

func mcpEventsAllowedTargets() testkit.Option {
	return testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = trainL2PollInterval
		c.AllowedTargets = []string{trainL2Target, "integ/*"}
	})
}

func mcpEventsSession(t *testing.T, f *trainL2Fixture) *testkit.FakeSession {
	t.Helper()
	return f.AnonymousSession()
}

func mcpEventsOpen(t *testing.T, session *testkit.FakeSession, opts testkit.EventsStreamOptions) *testkit.EventStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	t.Cleanup(cancel)
	stream, err := session.OpenEventStream(ctx, opts)
	if err != nil {
		t.Fatalf("OpenEventStream(%+v): %v", opts, err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

func mcpEventsNext(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), mcpEventsNextTimeout)
	defer cancel()
	frame, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("event stream Next: %v", err)
	}
	return frame
}

func mcpEventsNextNonHeartbeat(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	for range 100 {
		frame := mcpEventsNext(t, stream)
		if frame.Kind == testkit.EventFrameHeartbeat {
			continue
		}
		return frame
	}
	t.Fatal("event stream sent only heartbeat frames")
	return testkit.EventFrame{}
}

func mcpEventsExpectEOF(t *testing.T, stream *testkit.EventStream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("event stream Next after final result = %v, want io.EOF", err)
	}
}

func mcpEventsExpectActive(t *testing.T, stream *testkit.EventStream, wantCursor string, wantTruncated bool) testkit.EventFrame {
	t.Helper()
	frame := mcpEventsNextNonHeartbeat(t, stream)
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

func mcpEventsRequireEventFrame(t *testing.T, stream *testkit.EventStream) testkit.EventFrame {
	t.Helper()
	frame := mcpEventsNextNonHeartbeat(t, stream)
	if frame.Kind != testkit.EventFrameEvent || frame.Event == nil {
		t.Fatalf("frame = %+v, want an event frame", frame)
	}
	if frame.SubscriptionID == "" {
		t.Fatal("event frame has an empty subscription id")
	}
	return frame
}

func mcpEventsDecodePayload(t *testing.T, frame testkit.EventFrame, label string) map[string]any {
	t.Helper()
	if frame.Event == nil {
		t.Fatalf("%s frame has no Event", label)
	}
	return trainL2DecodeMap(t, frame.Event.Data, label+" event data")
}

func mcpEventsOpenRefusal(t *testing.T, session *testkit.FakeSession, opts testkit.EventsStreamOptions, wantStatus int, wantCode int64) *testkit.EventsRefusalError {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), mcpEventsRefusalTimeout)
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
		t.Errorf("refusal HTTPStatus = %d, want %d", refusal.HTTPStatus, wantStatus)
	}
	if refusal.JSONRPCError.Code != wantCode {
		t.Errorf("refusal JSON-RPC code = %d, want %d", refusal.JSONRPCError.Code, wantCode)
	}
	if strings.TrimSpace(refusal.JSONRPCError.Message) == "" {
		t.Error("refusal message is empty")
	}
	return refusal
}

func mcpEventsTrainEvents(t *testing.T, f *trainL2Fixture) []map[string]any {
	t.Helper()
	response := f.HTTPFor(f.Project).Get(
		trainL2TargetPath(f.Target, "/events"),
		trainL2WithQuery("since", "0"),
		trainL2WithQuery("limit", "1000"),
	)
	if response.Status != http.StatusOK {
		t.Fatalf("GET train.events status = %d, body=%s", response.Status, response.Text())
	}
	document := response.JSON(t)
	rawEvents, ok := document["events"].([]any)
	if !ok {
		t.Fatalf("train.events events = %#v, want array", document["events"])
	}
	events := make([]map[string]any, 0, len(rawEvents))
	for _, item := range rawEvents {
		event, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("train.events event = %#v, want object", item)
		}
		events = append(events, event)
	}
	return events
}

func mcpEventsIntValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case float64:
		return int64(typed), typed == float64(int64(typed))
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	default:
		return 0, false
	}
}

func mcpEventsIntField(t *testing.T, object map[string]any, key string) int64 {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("event field %q is missing in %#v", key, object)
	}
	parsed, ok := mcpEventsIntValue(value)
	if !ok {
		t.Fatalf("event field %q = %#v, want integer", key, value)
	}
	return parsed
}

func mcpEventsStringField(t *testing.T, object map[string]any, key string) string {
	t.Helper()
	value, ok := object[key]
	if !ok {
		t.Fatalf("event field %q is missing in %#v", key, object)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("event field %q = %#v, want string", key, value)
	}
	return text
}

func mcpEventsEventIDString(t *testing.T, event map[string]any) string {
	t.Helper()
	return strconv.FormatInt(mcpEventsIntField(t, event, "id"), 10)
}

func mcpEventsEventAt(t *testing.T, event map[string]any) time.Time {
	t.Helper()
	text := mcpEventsStringField(t, event, "at")
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("parsing event at %q: %v", text, err)
	}
	return parsed.UTC()
}

func mcpEventsEventsOfType(t *testing.T, events []map[string]any, typ string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, event := range events {
		if event["type"] == typ {
			out = append(out, event)
		}
	}
	return out
}

func mcpEventsLastEventOfType(t *testing.T, events []map[string]any, typ string) map[string]any {
	t.Helper()
	matching := mcpEventsEventsOfType(t, events, typ)
	if len(matching) == 0 {
		t.Fatalf("train.events has no %s event: %v", typ, events)
	}
	return matching[len(matching)-1]
}

func mcpEventsFindSegmentEvent(t *testing.T, events []map[string]any, typ string, segmentID int64) map[string]any {
	t.Helper()
	for _, event := range events {
		if event["type"] != typ {
			continue
		}
		id, ok := mcpEventsIntValue(event["segment_id"])
		if ok && id == segmentID {
			return event
		}
	}
	t.Fatalf("train.events has no %s event for segment %d: %v", typ, segmentID, events)
	return nil
}

func mcpEventsEventRawJSON(t *testing.T, event map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encoding train.events event: %v", err)
	}
	return raw
}

func mcpEventsAssertEventPayload(t *testing.T, frame testkit.EventFrame, event map[string]any, label string) {
	t.Helper()
	if frame.Event == nil {
		t.Fatalf("%s frame has no Event", label)
	}
	got := trainL2CanonicalJSON(t, frame.Event.Data, label+" frame data")
	want := trainL2CanonicalJSON(t, mcpEventsEventRawJSON(t, event), label+" train.events event")
	if got != want {
		t.Errorf("%s event payload = %s, train.events = %s", label, got, want)
	}
}

func mcpEventsCountRows(t *testing.T, h *testkit.Harness, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := h.DB().Raw(query, args...).Scan(&count).Error; err != nil {
		t.Fatalf("query %q args %v: %v", query, args, err)
	}
	return count
}

func mcpEventsTargetRow(t *testing.T, h *testkit.Harness, project, target string) (targetHead, nextBase, lastLanded string, invalid, found bool) {
	t.Helper()
	var projectRow struct {
		ID int64 `gorm:"column:id"`
	}
	if err := h.DB().Table("projects").Select("id").Where("name = ?", project).Take(&projectRow).Error; err != nil {
		t.Fatalf("reading project %q row: %v", project, err)
	}
	var row struct {
		TargetHead     string     `gorm:"column:target_head"`
		NextBase       string     `gorm:"column:next_base"`
		LastLandedHead string     `gorm:"column:last_landed_head"`
		InvalidAt      *time.Time `gorm:"column:invalid_at"`
	}
	err := h.DB().Table("train_targets").
		Select("target_head, next_base, last_landed_head, invalid_at").
		Where("repo = ? AND target = ?", fmt.Sprintf("project:%d", projectRow.ID), target).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", "", false, false
	}
	if err != nil {
		t.Fatalf("reading target %q row: %v", target, err)
	}
	return row.TargetHead, row.NextBase, row.LastLandedHead, row.InvalidAt != nil, true
}

func mcpEventsLogCount(t *testing.T, f *trainL2Fixture, msg string) int {
	t.Helper()
	count := 0
	for _, record := range f.LogRecords() {
		if record.Level == "INFO" && record.Msg == msg {
			count++
		}
	}
	return count
}

func mcpEventsWaitLogAtLeast(t *testing.T, f *trainL2Fixture, msg string, want int) {
	t.Helper()
	f.H.WaitFor(fmt.Sprintf("at least %d %q log records", want, msg), func() bool {
		return mcpEventsLogCount(t, f, msg) >= want
	})
}

func mcpEventsRequireGuardToolLog(t *testing.T, f *trainL2Fixture, mark int) {
	t.Helper()
	record := f.WaitForLog(mark, "train.status guard tool call log", func(record trainL2LogRecord) bool {
		return record.Msg == "tool call"
	})
	if tool := record.StringField("tool"); tool != "train.status" {
		t.Errorf("event subscription tool call log tool = %q, want train.status, not a route path: %s", tool, record.Line)
	}
	if status := trainL2LogIntField(t, record, "status"); status != http.StatusOK {
		t.Errorf("event subscription tool call log status = %d, want 200: %s", status, record.Line)
	}
	if code := record.StringField("code"); code != "" {
		t.Errorf("event subscription tool call log code = %q, want empty: %s", code, record.Line)
	}
	toolCalls := 0
	for _, record := range f.LogRecordsSince(mark) {
		if record.Msg != "tool call" {
			continue
		}
		toolCalls++
		if record.StringField("tool") != "train.status" {
			t.Errorf("event subscription wrote tool call log tool = %q, want only train.status: %s",
				record.StringField("tool"), record.Line)
		}
	}
	if toolCalls != 1 {
		t.Errorf("event subscription wrote %d tool call logs, want 1", toolCalls)
	}
}

func mcpEventsRequireProblem(t *testing.T, response *trainL2Response, wantStatus int) apperr.Document {
	t.Helper()
	if response.Status != wantStatus {
		t.Fatalf("status = %d, want %d, body=%s", response.Status, wantStatus, response.Text())
	}
	if contentType := response.Header.Get("Content-Type"); !apperr.IsProblemMediaType(contentType) {
		t.Errorf("Content-Type = %q, want %q", contentType, apperr.MediaType)
	}
	document, ok := apperr.DecodeDocument(response.Body)
	if !ok {
		t.Fatalf("response is not a problem document: %s", response.Text())
	}
	if document.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", document.Status, wantStatus)
	}
	if !strings.HasPrefix(document.Type, apperr.ProblemTypePrefix) {
		t.Errorf("problem type = %q, want %q prefix", document.Type, apperr.ProblemTypePrefix)
	}
	return document
}

func mcpEventsPause(t *testing.T, f *trainL2Fixture, target, reason string) {
	t.Helper()
	response := f.HTTPFor(f.Project).Post(trainL2TargetPath(target, "/pause"), map[string]any{
		"requested_by": "ops",
		"reason":       reason,
	})
	response.RequireOK(t)
}

func mcpEventsResume(t *testing.T, f *trainL2Fixture, target string) {
	t.Helper()
	response := f.HTTPFor(f.Project).Post(trainL2TargetPath(target, "/resume"), map[string]any{
		"requested_by": "ops",
		"reason":       "resume",
	})
	response.RequireOK(t)
}

func mcpEventsSubmitSegment(t *testing.T, f *trainL2Fixture, target, branch, head, base, tag string) int64 {
	t.Helper()
	response := f.Submit(f.Project, map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": "tester",
	})
	response.RequireOK(t)
	var submitted struct {
		SegmentID int64 `json:"segment_id"`
	}
	if err := json.Unmarshal(response.Body, &submitted); err != nil {
		t.Fatalf("decoding train.submit response %s: %v", response.Text(), err)
	}
	if submitted.SegmentID <= 0 {
		t.Fatalf("train.submit segment_id = %d, want positive", submitted.SegmentID)
	}
	return submitted.SegmentID
}

func mcpEventsCancelSegment(t *testing.T, f *trainL2Fixture, segmentID int64, reason string) {
	t.Helper()
	response := f.HTTPFor(f.Project).Post(
		fmt.Sprintf("/api/v1/trains/segments/%d/cancel", segmentID),
		map[string]any{
			"requested_by": "ops",
			"reason":       reason,
		},
	)
	response.RequireOK(t)
}

// TestMCPEventsOpenActiveAndLiveEvent checks events/list exposes train.event,
// an uncursored subscription starts at the current cursor and receives a live event.
func TestMCPEventsOpenActiveAndLiveEvent(t *testing.T) {
	f := startTrainFixture(t)
	session := mcpEventsSession(t, f)

	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()
	listed, err := session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	eventType := mcpEventsTypeByName(listed.Events, "train.event")
	if eventType == nil {
		t.Fatalf("events/list = %+v, want train.event", listed.Events)
	}
	schema := trainL2DecodeMap(t, eventType.InputSchema, "train.event input schema")
	requiredRaw, ok := schema["required"].([]any)
	if !ok {
		t.Fatalf("train.event input schema required = %#v, want array", schema["required"])
	}
	for _, name := range []string{"project", "target"} {
		if !mcpEventsContainsString(requiredRaw, name) {
			t.Errorf("train.event input schema required = %v, want %q", requiredRaw, name)
		}
	}

	f.Status(f.Project, f.Target)
	mcpEventsPause(t, f, f.Target, "baseline")
	baseline := mcpEventsLastEventOfType(t, mcpEventsTrainEvents(t, f), "target_paused")
	baselineID := mcpEventsIntField(t, baseline, "id")
	status := f.Status(f.Project, f.Target)
	if status.Cursor != baselineID {
		t.Fatalf("train.status cursor = %d, want baseline event id %d", status.Cursor, baselineID)
	}

	mark := f.MarkLogs()
	stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	active := mcpEventsExpectActive(t, stream, strconv.FormatInt(status.Cursor, 10), false)
	mcpEventsRequireGuardToolLog(t, f, mark)

	mcpEventsResume(t, f, f.Target)
	events := mcpEventsTrainEvents(t, f)
	live := mcpEventsLastEventOfType(t, events, "target_resumed")
	if got := mcpEventsIntField(t, live, "schema_version"); got != 1 {
		t.Errorf("event schema_version = %d, want 1", got)
	}
	liveID := mcpEventsIntField(t, live, "id")
	if liveID <= baselineID {
		t.Fatalf("live event id = %d, want greater than baseline id %d", liveID, baselineID)
	}
	liveIDText := mcpEventsEventIDString(t, live)

	frame := mcpEventsRequireEventFrame(t, stream)
	if frame.SubscriptionID != active.SubscriptionID {
		t.Errorf("event subscription id = %q, want %q", frame.SubscriptionID, active.SubscriptionID)
	}
	if frame.Event.Name != "train.event" {
		t.Errorf("event name = %q, want train.event", frame.Event.Name)
	}
	if frame.Event.EventID != liveIDText {
		t.Errorf("eventId = %q, want %q", frame.Event.EventID, liveIDText)
	}
	if frame.Event.Cursor != liveIDText {
		t.Errorf("event cursor = %q, want %q", frame.Event.Cursor, liveIDText)
	}
	at := mcpEventsEventAt(t, live)
	parsedTimestamp, err := time.Parse(time.RFC3339Nano, frame.Event.Timestamp)
	if err != nil {
		t.Fatalf("parsing frame timestamp %q: %v", frame.Event.Timestamp, err)
	}
	if !parsedTimestamp.Equal(at) || parsedTimestamp.Location() != time.UTC {
		t.Errorf("event timestamp = %q, want UTC time %v", frame.Event.Timestamp, at)
	}
	if want := at.UTC().Format(time.RFC3339Nano); frame.Event.Timestamp != want {
		t.Errorf("event timestamp = %q, want %q", frame.Event.Timestamp, want)
	}
	mcpEventsAssertEventPayload(t, frame, live, "live event")
}

func mcpEventsTypeByName(types []testkit.EventType, name string) *testkit.EventType {
	for i := range types {
		if types[i].Name == name {
			return &types[i]
		}
	}
	return nil
}

func mcpEventsContainsString(values []any, want string) bool {
	for _, value := range values {
		if text, ok := value.(string); ok && text == want {
			return true
		}
	}
	return false
}

// TestMCPEventsArgumentFilters checks types and segment_id filtering advance the cursor past filtered events.
func TestMCPEventsArgumentFilters(t *testing.T) {
	t.Run("types filter", func(t *testing.T) {
		f := startTrainFixture(t)
		f.Status(f.Project, f.Target)
		mcpEventsPause(t, f, f.Target, "first")
		mcpEventsResume(t, f, f.Target)
		mcpEventsPause(t, f, f.Target, "second")
		events := mcpEventsTrainEvents(t, f)
		pauses := mcpEventsEventsOfType(t, events, "target_paused")
		if len(pauses) != 2 {
			t.Fatalf("train.events target_paused count = %d, want 2: %v", len(pauses), events)
		}
		p1, p2 := pauses[0], pauses[1]
		resumed := mcpEventsLastEventOfType(t, events, "target_resumed")
		p1ID := mcpEventsIntField(t, p1, "id")
		resumedID := mcpEventsIntField(t, resumed, "id")
		p2ID := mcpEventsIntField(t, p2, "id")
		if p1ID >= resumedID || resumedID >= p2ID {
			t.Fatalf("event ids = P1 %d, R %d, P2 %d, want P1 < R < P2", p1ID, resumedID, p2ID)
		}
		p1Text := mcpEventsEventIDString(t, p1)
		p2Text := mcpEventsEventIDString(t, p2)
		resumedText := mcpEventsEventIDString(t, resumed)

		session := mcpEventsSession(t, f)
		cursor := "0"
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name: "train.event",
			Arguments: map[string]any{
				"project": f.Project,
				"target":  f.Target,
				"types":   []string{"target_paused"},
			},
			Cursor: &cursor,
		})
		mcpEventsExpectActive(t, stream, "0", false)

		var got []testkit.EventFrame
		for {
			frame := mcpEventsRequireEventFrame(t, stream)
			payload := mcpEventsDecodePayload(t, frame, "type-filtered event")
			if payload["type"] != "target_paused" {
				t.Errorf("event type = %v, want target_paused", payload["type"])
			}
			got = append(got, frame)
			if frame.Event.EventID == p2Text {
				break
			}
			if len(got) > 10 {
				t.Fatalf("type-filtered stream did not reach P2 %s: %+v", p2Text, got)
			}
		}
		if len(got) != 2 {
			t.Fatalf("type-filtered events = %d, want 2", len(got))
		}
		if got[0].Event.EventID != p1Text {
			t.Errorf("first filtered eventId = %q, want %q", got[0].Event.EventID, p1Text)
		}
		if got[1].Event.EventID != p2Text {
			t.Errorf("second filtered eventId = %q, want %q", got[1].Event.EventID, p2Text)
		}
		if got[1].Event.Cursor != p2Text {
			t.Errorf("second event cursor = %q, want %q", got[1].Event.Cursor, p2Text)
		}
		for _, frame := range got {
			if frame.Event.EventID == resumedText {
				t.Errorf("type-filtered stream delivered filtered target_resumed event %s", resumedText)
			}
		}
	})

	t.Run("segment filter", func(t *testing.T) {
		f := startTrainFixture(t)
		base := f.PrepareTarget(f.Project, f.Target)
		branchA := "train/main/events-filter-a"
		branchB := "train/main/events-filter-b"
		wt := f.Repo.Worktree(f.Repo.Path(), branchA)
		headA := f.Repo.Commit(wt, map[string]string{"filter/a.txt": "a\n"})
		f.Repo.Push(wt, branchA)
		segmentA := mcpEventsSubmitSegment(t, f, f.Target, branchA, headA, base, "filter-a")
		if _, err := f.Repo.Git(wt, "checkout", "-q", "-b", branchB, headA); err != nil {
			t.Fatalf("creating segment branch %s from %s: %v", branchB, headA, err)
		}
		headB := f.Repo.Commit(wt, map[string]string{"filter/b.txt": "b\n"})
		f.Repo.Push(wt, branchB)
		segmentB := mcpEventsSubmitSegment(t, f, f.Target, branchB, headB, headA, "filter-b")
		mcpEventsCancelSegment(t, f, segmentA, "filter-cancel")
		f.H.WaitTrainIdle()

		events := mcpEventsTrainEvents(t, f)
		a1 := mcpEventsFindSegmentEvent(t, events, "segment_accepted", segmentA)
		b1 := mcpEventsFindSegmentEvent(t, events, "segment_accepted", segmentB)
		a2 := mcpEventsFindSegmentEvent(t, events, "segment_voided", segmentA)
		a1ID := mcpEventsIntField(t, a1, "id")
		b1ID := mcpEventsIntField(t, b1, "id")
		a2ID := mcpEventsIntField(t, a2, "id")
		if a1ID >= b1ID || b1ID >= a2ID {
			t.Fatalf("event ids = A1 %d, B1 %d, A2 %d, want A1 < B1 < A2", a1ID, b1ID, a2ID)
		}
		a1Text := mcpEventsEventIDString(t, a1)
		b1Text := mcpEventsEventIDString(t, b1)
		a2Text := mcpEventsEventIDString(t, a2)

		session := mcpEventsSession(t, f)
		cursor := "0"
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name: "train.event",
			Arguments: map[string]any{
				"project":    f.Project,
				"target":     f.Target,
				"segment_id": segmentA,
			},
			Cursor: &cursor,
		})
		mcpEventsExpectActive(t, stream, "0", false)

		var receivedIDs []string
		for {
			frame := mcpEventsRequireEventFrame(t, stream)
			payload := mcpEventsDecodePayload(t, frame, "segment-filtered event")
			segmentID, ok := mcpEventsIntValue(payload["segment_id"])
			if !ok || segmentID != segmentA {
				t.Errorf("segment-filtered event segment_id = %#v, want %d (payload %v)", payload["segment_id"], segmentA, payload)
			}
			receivedIDs = append(receivedIDs, frame.Event.EventID)
			if frame.Event.EventID == a2Text {
				if frame.Event.Cursor != a2Text {
					t.Errorf("A2 event cursor = %q, want %q", frame.Event.Cursor, a2Text)
				}
				break
			}
			if len(receivedIDs) > 20 {
				t.Fatalf("segment-filtered stream did not reach A2 %s: %v", a2Text, receivedIDs)
			}
		}
		seen := make(map[string]bool, len(receivedIDs))
		for _, id := range receivedIDs {
			if seen[id] {
				t.Errorf("segment-filtered stream repeated event %s", id)
			}
			seen[id] = true
		}
		if !seen[a1Text] {
			t.Errorf("segment-filtered stream lacked A1 %s: %v", a1Text, receivedIDs)
		}
		if !seen[a2Text] {
			t.Errorf("segment-filtered stream lacked A2 %s: %v", a2Text, receivedIDs)
		}
		if seen[b1Text] {
			t.Errorf("segment-filtered stream delivered B1 %s: %v", b1Text, receivedIDs)
		}
		if a2ID <= b1ID {
			t.Errorf("A2 id %d does not skip B1 id %d", a2ID, b1ID)
		}
	})
}

// TestMCPEventsCursorReplayAndReconnect checks replay from zero, reconnect from the last cursor and live delivery.
func TestMCPEventsCursorReplayAndReconnect(t *testing.T) {
	f := startTrainFixture(t)
	f.Status(f.Project, f.Target)
	session := mcpEventsSession(t, f)
	mcpEventsPause(t, f, f.Target, "e1")
	mcpEventsResume(t, f, f.Target)
	events := mcpEventsTrainEvents(t, f)
	e1 := mcpEventsLastEventOfType(t, events, "target_paused")
	e2 := mcpEventsLastEventOfType(t, events, "target_resumed")
	e1Text := mcpEventsEventIDString(t, e1)
	e2Text := mcpEventsEventIDString(t, e2)

	endedBefore := mcpEventsLogCount(t, f, mcpEventsEndedLog)
	zero := "0"
	stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
		Cursor:    &zero,
	})
	active := mcpEventsExpectActive(t, stream, "0", false)
	first := mcpEventsRequireEventFrame(t, stream)
	if first.Event.EventID != e1Text || first.Event.Cursor != e1Text {
		t.Errorf("first replayed event = id %q cursor %q, want %s", first.Event.EventID, first.Event.Cursor, e1Text)
	}
	mcpEventsAssertEventPayload(t, first, e1, "E1")
	second := mcpEventsRequireEventFrame(t, stream)
	if second.Event.EventID != e2Text || second.Event.Cursor != e2Text {
		t.Errorf("second replayed event = id %q cursor %q, want %s", second.Event.EventID, second.Event.Cursor, e2Text)
	}
	mcpEventsAssertEventPayload(t, second, e2, "E2")
	if first.SubscriptionID != active.SubscriptionID || second.SubscriptionID != active.SubscriptionID {
		t.Errorf("replayed frames subscriptions = %q/%q, want %q", first.SubscriptionID, second.SubscriptionID, active.SubscriptionID)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("stream.Close: %v", err)
	}
	mcpEventsWaitLogAtLeast(t, f, mcpEventsEndedLog, endedBefore+1)

	mcpEventsPause(t, f, f.Target, "e3")
	events = mcpEventsTrainEvents(t, f)
	e3 := mcpEventsLastEventOfType(t, events, "target_paused")
	e3ID := mcpEventsIntField(t, e3, "id")
	e2ID := mcpEventsIntField(t, e2, "id")
	if e3ID <= e2ID {
		t.Fatalf("E3 id = %d, want greater than E2 id %d", e3ID, e2ID)
	}
	e3Text := mcpEventsEventIDString(t, e3)

	reconnectCursor := e2Text
	stream2 := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
		Cursor:    &reconnectCursor,
	})
	mcpEventsExpectActive(t, stream2, e2Text, false)
	third := mcpEventsRequireEventFrame(t, stream2)
	if third.Event.EventID != e3Text || third.Event.Cursor != e3Text {
		t.Errorf("reconnected first event = id %q cursor %q, want %s", third.Event.EventID, third.Event.Cursor, e3Text)
	}
	mcpEventsAssertEventPayload(t, third, e3, "E3")

	mcpEventsResume(t, f, f.Target)
	events = mcpEventsTrainEvents(t, f)
	e4 := mcpEventsLastEventOfType(t, events, "target_resumed")
	e4ID := mcpEventsIntField(t, e4, "id")
	if e4ID <= e3ID {
		t.Fatalf("E4 id = %d, want greater than E3 id %d", e4ID, e3ID)
	}
	e4Text := mcpEventsEventIDString(t, e4)
	fourth := mcpEventsRequireEventFrame(t, stream2)
	if fourth.Event.EventID != e4Text || fourth.Event.Cursor != e4Text {
		t.Errorf("live reconnected event = id %q cursor %q, want %s", fourth.Event.EventID, fourth.Event.Cursor, e4Text)
	}
	mcpEventsAssertEventPayload(t, fourth, e4, "E4")
	if err := stream2.Close(); err != nil {
		t.Fatalf("stream2.Close: %v", err)
	}
	mcpEventsWaitLogAtLeast(t, f, mcpEventsEndedLog, endedBefore+2)

	mcpEventsPause(t, f, f.Target, "e5")
	mcpEventsResume(t, f, f.Target)
	events = mcpEventsTrainEvents(t, f)
	pauses := mcpEventsEventsOfType(t, events, "target_paused")
	resumes := mcpEventsEventsOfType(t, events, "target_resumed")
	if len(pauses) != 3 || len(resumes) != 3 {
		t.Fatalf("event counts after next batch = %d pauses, %d resumes, want 3 and 3", len(pauses), len(resumes))
	}
	e5 := pauses[2]
	e6 := resumes[2]
	e4Cursor := e4Text
	stream3 := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
		Cursor:    &e4Cursor,
	})
	mcpEventsExpectActive(t, stream3, e4Text, false)
	for _, want := range []map[string]any{e5, e6} {
		frame := mcpEventsRequireEventFrame(t, stream3)
		if frame.Event.EventID != mcpEventsEventIDString(t, want) {
			t.Errorf("next batch eventId = %q, want %q", frame.Event.EventID, mcpEventsEventIDString(t, want))
		}
		mcpEventsAssertEventPayload(t, frame, want, "next batch event")
	}
	if err := stream3.Close(); err != nil {
		t.Fatalf("stream3.Close: %v", err)
	}
	mcpEventsWaitLogAtLeast(t, f, mcpEventsEndedLog, endedBefore+3)
}

// TestMCPEventsMaxAgeTruncated checks maxAgeMs truncation with the injected clock anchored to real time.
func TestMCPEventsMaxAgeTruncated(t *testing.T) {
	t.Run("all events older than max age", func(t *testing.T) {
		clockStart := time.Now().UTC().Add(-20 * time.Second)
		f := startTrainFixtureAtClock(t, &clockStart)
		f.Status(f.Project, f.Target)
		mcpEventsPause(t, f, f.Target, "e1")
		f.H.Clock().Advance(time.Second)
		mcpEventsResume(t, f, f.Target)
		f.H.Clock().Advance(19 * time.Second)

		events := mcpEventsTrainEvents(t, f)
		e1 := mcpEventsLastEventOfType(t, events, "target_paused")
		e2 := mcpEventsLastEventOfType(t, events, "target_resumed")
		if e1ID := mcpEventsIntField(t, e1, "id"); e1ID != 1 {
			t.Fatalf("E1 id = %d, want 1", e1ID)
		}
		if e2ID := mcpEventsIntField(t, e2, "id"); e2ID != 2 {
			t.Fatalf("E2 id = %d, want 2", e2ID)
		}

		session := mcpEventsSession(t, f)
		cursor := "0"
		maxAge := int64(1000)
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
			Cursor:    &cursor,
			MaxAgeMs:  &maxAge,
		})
		mcpEventsExpectActive(t, stream, "2", true)

		f.H.Clock().Advance(5 * time.Second)
		mcpEventsPause(t, f, f.Target, "e3")
		events = mcpEventsTrainEvents(t, f)
		e3 := mcpEventsLastEventOfType(t, events, "target_paused")
		e3Text := mcpEventsEventIDString(t, e3)
		if e3ID := mcpEventsIntField(t, e3, "id"); e3ID != 3 {
			t.Fatalf("E3 id = %d, want 3", e3ID)
		}
		frame := mcpEventsRequireEventFrame(t, stream)
		if frame.Event.EventID != e3Text || frame.Event.Cursor != e3Text {
			t.Errorf("event after max-age truncation = id %q cursor %q, want %s", frame.Event.EventID, frame.Event.Cursor, e3Text)
		}
		mcpEventsAssertEventPayload(t, frame, e3, "E3")
	})

	t.Run("only older events truncated", func(t *testing.T) {
		clockStart := time.Now().UTC().Add(-20 * time.Second)
		f := startTrainFixtureAtClock(t, &clockStart)
		f.Status(f.Project, f.Target)
		mcpEventsPause(t, f, f.Target, "e1")
		f.H.Clock().Advance(10 * time.Second)
		mcpEventsResume(t, f, f.Target)
		f.H.Clock().Advance(10 * time.Second)

		events := mcpEventsTrainEvents(t, f)
		e1 := mcpEventsLastEventOfType(t, events, "target_paused")
		e2 := mcpEventsLastEventOfType(t, events, "target_resumed")
		if e1ID := mcpEventsIntField(t, e1, "id"); e1ID != 1 {
			t.Fatalf("E1 id = %d, want 1", e1ID)
		}
		if e2ID := mcpEventsIntField(t, e2, "id"); e2ID != 2 {
			t.Fatalf("E2 id = %d, want 2", e2ID)
		}

		session := mcpEventsSession(t, f)
		cursor := "0"
		maxAge := int64(15000)
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
			Cursor:    &cursor,
			MaxAgeMs:  &maxAge,
		})
		mcpEventsExpectActive(t, stream, "1", true)

		frame := mcpEventsRequireEventFrame(t, stream)
		e2Text := mcpEventsEventIDString(t, e2)
		if frame.Event.EventID != e2Text || frame.Event.Cursor != e2Text {
			t.Errorf("event after partial max-age truncation = id %q cursor %q, want %s", frame.Event.EventID, frame.Event.Cursor, e2Text)
		}
		mcpEventsAssertEventPayload(t, frame, e2, "E2")
	})
}

// TestMCPEventsUnknownAndAheadCursor checks unknown, malformed and ahead cursors truncate to zero and known cursors resume.
func TestMCPEventsUnknownAndAheadCursor(t *testing.T) {
	f := startTrainFixture(t)
	f.Status(f.Project, f.Target)
	mcpEventsPause(t, f, f.Target, "e1")
	mcpEventsResume(t, f, f.Target)
	events := mcpEventsTrainEvents(t, f)
	e1 := mcpEventsLastEventOfType(t, events, "target_paused")
	e2 := mcpEventsLastEventOfType(t, events, "target_resumed")
	e1Text := mcpEventsEventIDString(t, e1)
	e2Text := mcpEventsEventIDString(t, e2)
	session := mcpEventsSession(t, f)

	unknown := []string{"abc", "00", "-1", "", "3", "999"}
	for _, cursorValue := range unknown {
		t.Run("truncated cursor "+strconv.Quote(cursorValue), func(t *testing.T) {
			cursor := cursorValue
			stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
				Name:      "train.event",
				Arguments: map[string]any{"project": f.Project, "target": f.Target},
				Cursor:    &cursor,
			})
			mcpEventsExpectActive(t, stream, "0", true)
			for _, want := range []map[string]any{e1, e2} {
				frame := mcpEventsRequireEventFrame(t, stream)
				if frame.Event.EventID != mcpEventsEventIDString(t, want) {
					t.Errorf("replayed eventId = %q, want %q", frame.Event.EventID, mcpEventsEventIDString(t, want))
				}
				mcpEventsAssertEventPayload(t, frame, want, "replayed event")
			}
			if err := stream.Close(); err != nil {
				t.Fatalf("stream.Close: %v", err)
			}
		})
	}

	t.Run("known cursor zero", func(t *testing.T) {
		cursor := "0"
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
			Cursor:    &cursor,
		})
		mcpEventsExpectActive(t, stream, "0", false)
		first := mcpEventsRequireEventFrame(t, stream)
		if first.Event.EventID != e1Text {
			t.Errorf("first eventId = %q, want %q", first.Event.EventID, e1Text)
		}
		second := mcpEventsRequireEventFrame(t, stream)
		if second.Event.EventID != e2Text {
			t.Errorf("second eventId = %q, want %q", second.Event.EventID, e2Text)
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close: %v", err)
		}
	})

	t.Run("known cursor one", func(t *testing.T) {
		cursor := e1Text
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
			Cursor:    &cursor,
		})
		mcpEventsExpectActive(t, stream, e1Text, false)
		frame := mcpEventsRequireEventFrame(t, stream)
		if frame.Event.EventID != e2Text {
			t.Errorf("first eventId after cursor %s = %q, want %q", e1Text, frame.Event.EventID, e2Text)
		}
		mcpEventsAssertEventPayload(t, frame, e2, "event after cursor one")
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close: %v", err)
		}
	})

	t.Run("known cursor two", func(t *testing.T) {
		cursor := e2Text
		stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
			Name:      "train.event",
			Arguments: map[string]any{"project": f.Project, "target": f.Target},
			Cursor:    &cursor,
		})
		mcpEventsExpectActive(t, stream, e2Text, false)

		mcpEventsPause(t, f, f.Target, "e3")
		events := mcpEventsTrainEvents(t, f)
		e3 := mcpEventsLastEventOfType(t, events, "target_paused")
		e3Text := mcpEventsEventIDString(t, e3)
		frame := mcpEventsRequireEventFrame(t, stream)
		if frame.Event.EventID != e3Text {
			t.Errorf("first eventId after cursor %s = %q, want %q", e2Text, frame.Event.EventID, e3Text)
		}
		mcpEventsAssertEventPayload(t, frame, e3, "event after cursor two")
		if err := stream.Close(); err != nil {
			t.Fatalf("stream.Close: %v", err)
		}
	})
}

// TestMCPEventsInvalidArgumentsBeforeGuard checks schema and source-invalid arguments are refused before Guard or GitHub access.
func TestMCPEventsInvalidArgumentsBeforeGuard(t *testing.T) {
	f := startTrainFixture(t, mcpEventsAllowedTargets())
	session := mcpEventsSession(t, f)
	beforeRequests := len(f.H.GitHub().Requests())
	beforeTargets := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets")

	cases := []struct {
		name string
		args map[string]any
	}{
		{name: "missing project", args: map[string]any{"target": f.Target}},
		{name: "empty project", args: map[string]any{"project": "", "target": f.Target}},
		{name: "malformed project", args: map[string]any{"project": "example", "target": f.Target}},
		{name: "missing target", args: map[string]any{"project": f.Project}},
		{name: "undeclared argument", args: map[string]any{"project": f.Project, "target": "integ~unregistered", "extra": true}},
		{name: "segment id zero", args: map[string]any{"project": f.Project, "target": f.Target, "segment_id": 0}},
		{name: "segment id negative", args: map[string]any{"project": f.Project, "target": f.Target, "segment_id": -1}},
		{name: "segment id fractional", args: map[string]any{"project": f.Project, "target": f.Target, "segment_id": 1.5}},
		{name: "empty types", args: map[string]any{"project": f.Project, "target": f.Target, "types": []any{}}},
		{name: "duplicate types", args: map[string]any{"project": f.Project, "target": f.Target, "types": []any{"target_paused", "target_paused"}}},
		{name: "unknown event type", args: map[string]any{"project": f.Project, "target": f.Target, "types": []any{"unknown_event"}}},
		{name: "types not array", args: map[string]any{"project": f.Project, "target": f.Target, "types": "target_paused"}},
		{name: "empty target", args: map[string]any{"project": f.Project, "target": ""}},
		{name: "dot target", args: map[string]any{"project": f.Project, "target": "."}},
		{name: "dot dot target", args: map[string]any{"project": f.Project, "target": ".."}},
		{name: "slash target", args: map[string]any{"project": f.Project, "target": "integ/release-1"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requestsBefore := len(f.H.GitHub().Requests())
			targetsBefore := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets")
			mcpEventsOpenRefusal(t, session, testkit.EventsStreamOptions{
				Name:      "train.event",
				Arguments: testCase.args,
			}, http.StatusBadRequest, -32602)
			if got := len(f.H.GitHub().Requests()); got != requestsBefore {
				t.Errorf("GitHub requests changed from %d to %d for invalid arguments", requestsBefore, got)
			}
			if got := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets"); got != targetsBefore {
				t.Errorf("train_targets rows changed from %d to %d for invalid arguments", targetsBefore, got)
			}
		})
	}
	if got := len(f.H.GitHub().Requests()); got != beforeRequests {
		t.Errorf("GitHub requests changed from %d to %d during invalid argument cases", beforeRequests, got)
	}
	if got := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets"); got != beforeTargets {
		t.Errorf("train_targets rows changed from %d to %d during invalid argument cases", beforeTargets, got)
	}
}

// TestMCPEventsDisallowedAndMissingTarget checks Guard refusal codes and that neither refusal opens a source.
func TestMCPEventsDisallowedAndMissingTarget(t *testing.T) {
	f := startTrainFixture(t, mcpEventsAllowedTargets())
	session := mcpEventsSession(t, f)
	openedBefore := mcpEventsLogCount(t, f, mcpEventsOpenedLog)

	requestsBefore := len(f.H.GitHub().Requests())
	mcpEventsOpenRefusal(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": "example/unknown", "target": f.Target},
	}, http.StatusOK, -32024)
	for _, request := range f.H.GitHub().Requests()[requestsBefore:] {
		if strings.Contains(request.Path, "unknown") || strings.Contains(request.Route, "unknown") {
			t.Errorf("unknown project reached GitHub: %s %s (%s)", request.Method, request.Path, request.Route)
		}
	}

	requestsBefore = len(f.H.GitHub().Requests())
	mcpEventsOpenRefusal(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": "forbidden"},
	}, http.StatusBadRequest, -32602)
	for _, request := range f.H.GitHub().Requests()[requestsBefore:] {
		if strings.Contains(request.Path, "forbidden") || strings.Contains(request.Route, "forbidden") {
			t.Errorf("disallowed target reached GitHub: %s %s (%s)", request.Method, request.Path, request.Route)
		}
	}
	if got := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets WHERE target = ?", "forbidden"); got != 0 {
		t.Errorf("disallowed target inserted %d train_targets rows, want 0", got)
	}

	missingBefore := len(f.H.GitHub().Requests())
	mcpEventsOpenRefusal(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": "integ~missing"},
	}, http.StatusOK, -32024)
	missingRequests := f.H.GitHub().Requests()[missingBefore:]
	branchReads := 0
	for _, request := range missingRequests {
		if request.Method == http.MethodGet && strings.Contains(request.Route, "git/ref/heads") {
			branchReads++
			continue
		}
		if request.Method != http.MethodGet {
			t.Errorf("missing allowed target issued non-read GitHub request %s %s", request.Method, request.Path)
		}
	}
	if branchReads != 1 {
		t.Errorf("missing allowed target branch head reads = %d, want 1: %+v", branchReads, missingRequests)
	}
	if got := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets WHERE target = ?", "integ/missing"); got != 0 {
		t.Errorf("missing allowed target inserted %d train_targets rows, want 0", got)
	}
	if got := mcpEventsLogCount(t, f, mcpEventsOpenedLog); got != openedBefore {
		t.Errorf("refused subscriptions logged %d opened records, want %d", got, openedBefore)
	}
}

// TestMCPEventsAutoRegistersTarget checks the Guard's train.status replay registers a new target before active arrives.
func TestMCPEventsAutoRegistersTarget(t *testing.T) {
	f := startTrainFixture(t, mcpEventsAllowedTargets())
	branch := "integ/release-1"
	head, _ := f.CreateBranch(f.Project, f.Target, branch, map[string]string{"release.txt": "release\n"})
	if count := mcpEventsCountRows(t, f.H, "SELECT COUNT(*) FROM train_targets WHERE target = ?", branch); count != 0 {
		t.Fatalf("target %s already registered: %d rows", branch, count)
	}

	session := mcpEventsSession(t, f)
	beforeRequests := len(f.H.GitHub().Requests())
	mark := f.MarkLogs()
	stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": "integ~release-1"},
	})
	active := mcpEventsExpectActive(t, stream, "0", false)
	mcpEventsRequireGuardToolLog(t, f, mark)
	requestsAfterOpen := f.H.GitHub().Requests()
	newRequests := requestsAfterOpen[beforeRequests:]
	if len(newRequests) != 1 {
		t.Fatalf("subscription GitHub requests = %d, want 1 branch head read: %+v", len(newRequests), newRequests)
	}
	if newRequests[0].Method != http.MethodGet || !strings.Contains(newRequests[0].Route, "git/ref/heads") {
		t.Errorf("subscription GitHub request = %s %s (%s), want a branch head read",
			newRequests[0].Method, newRequests[0].Path, newRequests[0].Route)
	}

	targetHead, nextBase, lastLanded, invalid, found := mcpEventsTargetRow(t, f.H, f.Project, branch)
	if !found {
		t.Fatalf("train_targets row for %s was not inserted before active", branch)
	}
	if targetHead != head || nextBase != head || lastLanded != head {
		t.Errorf("target %s = target_head %q next_base %q last_landed_head %q, want all %q",
			branch, targetHead, nextBase, lastLanded, head)
	}
	if invalid {
		t.Errorf("target %s invalid_at is set, want null", branch)
	}

	mcpEventsPause(t, f, branch, "autoreg")
	frame := mcpEventsRequireEventFrame(t, stream)
	payload := mcpEventsDecodePayload(t, frame, "auto-registered target event")
	if frame.SubscriptionID != active.SubscriptionID {
		t.Errorf("event subscription id = %q, want %q", frame.SubscriptionID, active.SubscriptionID)
	}
	if payload["type"] != "target_paused" || payload["target"] != branch {
		t.Errorf("auto-registered event = %v, want target_paused for %s", payload, branch)
	}
	if got := len(f.H.GitHub().Requests()); got != len(requestsAfterOpen) {
		t.Errorf("event delivery added %d GitHub requests, want 0", got-len(requestsAfterOpen))
	}
}

// TestMCPEventsTargetRemoved checks a removed target ends its subscription and later opens are refused.
func TestMCPEventsTargetRemoved(t *testing.T) {
	f := startTrainFixture(t)
	f.Status(f.Project, f.Target)
	mainHead, ok := f.Repo.RemoteHead(f.Target)
	if !ok || mainHead == "" {
		t.Fatalf("remote head of %s is missing", f.Target)
	}
	session := mcpEventsSession(t, f)
	stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	active := mcpEventsExpectActive(t, stream, "0", false)

	if err := f.Repo.DeleteRemoteRef(f.Target); err != nil {
		t.Fatalf("deleting remote target %s: %v", f.Target, err)
	}
	syncResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/sync"), nil)
	syncResponse.RequireStatus(t, http.StatusNotFound)

	missingFrame := mcpEventsRequireEventFrame(t, stream)
	if missingFrame.SubscriptionID != active.SubscriptionID {
		t.Errorf("target_missing subscription id = %q, want %q", missingFrame.SubscriptionID, active.SubscriptionID)
	}
	missing := mcpEventsDecodePayload(t, missingFrame, "target_missing")
	if missing["type"] != "target_missing" {
		t.Errorf("target_missing event type = %v, want target_missing", missing["type"])
	}
	if missing["last_head"] != mainHead {
		t.Errorf("target_missing last_head = %v, want %s", missing["last_head"], mainHead)
	}
	if voided, ok := missing["voided_segments"].([]any); !ok || len(voided) != 0 {
		t.Errorf("target_missing voided_segments = %v, want empty array", missing["voided_segments"])
	}

	terminated := mcpEventsNextNonHeartbeat(t, stream)
	if terminated.Kind != testkit.EventFrameTerminated || terminated.Error == nil {
		t.Fatalf("frame after target_missing = %+v, want terminated frame", terminated)
	}
	if terminated.Error.Code != -32023 {
		t.Errorf("terminated error code = %d, want -32023", terminated.Error.Code)
	}
	result := mcpEventsNextNonHeartbeat(t, stream)
	if result.Kind != testkit.EventFrameResult || result.Result == nil {
		t.Fatalf("frame after terminated = %+v, want final result", result)
	}
	if result.Result.ResultType != "complete" {
		t.Errorf("final result type = %q, want complete", result.Result.ResultType)
	}
	mcpEventsExpectEOF(t, stream)

	statusResponse := f.HTTPFor(f.Project).Get(trainL2TargetPath(f.Target, "/status"))
	if statusResponse.Status != http.StatusNotFound {
		t.Errorf("train.status after target removal = %d, want 404, body=%s", statusResponse.Status, statusResponse.Text())
	}
	mcpEventsOpenRefusal(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	}, http.StatusOK, -32024)
}

// TestMCPEventsHTTPWatchRemains checks the HTTP watch SSE route remains alongside events/stream.
func TestMCPEventsHTTPWatchRemains(t *testing.T) {
	f := startTrainFixture(t, mcpEventsAllowedTargets())
	watch := f.OpenWatch(f.Project, f.Target)
	t.Cleanup(watch.Close)
	readyFrame := watch.Next(t)
	if readyFrame.Event != "message" {
		t.Errorf("watch SSE event name = %q, want message", readyFrame.Event)
	}
	ready := trainL2DecodeMap(t, []byte(readyFrame.Data), "HTTP watch ready")
	if ready["type"] != "ready" || ready["target"] != f.Target {
		t.Fatalf("HTTP watch ready = %v, want type ready and target %s", ready, f.Target)
	}
	readyCursor, ok := ready["cursor"].(json.Number)
	if !ok {
		t.Fatalf("HTTP watch ready cursor = %#v, want number", ready["cursor"])
	}

	session := mcpEventsSession(t, f)
	stream := mcpEventsOpen(t, session, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	mcpEventsExpectActive(t, stream, readyCursor.String(), false)

	mcpEventsPause(t, f, f.Target, "watch-compare")
	watchFrame := watch.Next(t)
	if watchFrame.Event != "message" {
		t.Errorf("watch event name = %q, want message", watchFrame.Event)
	}
	watchPayloadRaw := []byte(watchFrame.Data)
	watchPayload := trainL2DecodeMap(t, watchPayloadRaw, "HTTP watch event")
	if watchPayload["type"] != "target_paused" {
		t.Errorf("HTTP watch event type = %v, want target_paused", watchPayload["type"])
	}
	eventFrame := mcpEventsRequireEventFrame(t, stream)
	mcpPayload := mcpEventsDecodePayload(t, eventFrame, "MCP watch comparison")
	if mcpPayload["type"] != "target_paused" {
		t.Errorf("MCP event type = %v, want target_paused", mcpPayload["type"])
	}
	if got, want := trainL2CanonicalJSON(t, watchPayloadRaw, "HTTP watch payload"),
		trainL2CanonicalJSON(t, eventFrame.Event.Data, "MCP event payload"); got != want {
		t.Errorf("HTTP watch payload = %s, MCP event payload = %s", got, want)
	}

	disallowedResponse := f.HTTPFor(f.Project).Get(trainL2TargetPath("forbidden", "/watch"))
	mcpEventsRequireProblem(t, disallowedResponse, http.StatusBadRequest)
	missingResponse := f.HTTPFor(f.Project).Get(trainL2TargetPath("integ~missing", "/watch"))
	mcpEventsRequireProblem(t, missingResponse, http.StatusNotFound)
}

// TestMCPEventsToolsListOmitsWatch checks train.watch is absent from tools/list and tools.json and is an unknown tool.
func TestMCPEventsToolsListOmitsWatch(t *testing.T) {
	manifestBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "train", "mcp", "tools.json"))
	if err != nil {
		t.Fatalf("reading tools.json: %v", err)
	}
	var manifest struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err = json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("decoding tools.json: %v", err)
	}
	manifestNames := make(map[string]bool, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		if tool.Name == "train.watch" || tool.Name == "train.event" {
			t.Errorf("tools.json contains %s", tool.Name)
		}
		manifestNames[tool.Name] = true
	}

	f := startTrainFixture(t)
	session := mcpEventsSession(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()
	listed, err := session.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	listedNames := make(map[string]bool, len(listed))
	for _, tool := range listed {
		if tool.Name == "train.watch" || tool.Name == "train.event" {
			t.Errorf("tools/list contains %s", tool.Name)
		}
		if listedNames[tool.Name] {
			t.Errorf("tools/list repeats tool %q", tool.Name)
		}
		listedNames[tool.Name] = true
	}
	for name := range manifestNames {
		if !listedNames[name] {
			t.Errorf("tools/list lacks manifest tool %q", name)
		}
	}

	result := session.CallRaw("train.watch", map[string]any{"project": f.Project, "target": f.Target})
	if result.Err == nil {
		t.Fatalf("calling train.watch succeeded with status %d body %s, want a protocol error", result.Status, result.Body)
	}
	if want := `unknown tool "train.watch"`; !strings.Contains(result.Err.Error(), want) {
		t.Errorf("train.watch error = %v, want unknown tool protocol error", result.Err)
	}
	if result.Status != 0 || len(result.Body) != 0 {
		t.Errorf("train.watch refused call = status %d body %s, want no replayed response", result.Status, result.Body)
	}
	if strings.Contains(result.Err.Error(), apperr.ProblemTypePrefix) {
		t.Errorf("train.watch error carries a problem URN: %v", result.Err)
	}
}
