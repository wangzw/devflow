package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type trainHarness struct {
	t       *testing.T
	train   *Train
	session *mcpsdk.ClientSession
	schemas map[string]*jsonschema.Resolved
	decls   map[string]trainToolDeclaration
}

type trainCallResult struct {
	raw     []byte
	data    map[string]any
	isError bool
}

var (
	trainTestSchemasOnce sync.Once
	trainTestSchemas     map[string]*jsonschema.Resolved
	trainTestDecls       map[string]trainToolDeclaration
	trainTestSchemasErr  error
)

func loadTrainTestSchemas() (map[string]*jsonschema.Resolved, map[string]trainToolDeclaration, error) {
	data, err := os.ReadFile("testdata/train-tools.json")
	if err != nil {
		return nil, nil, fmt.Errorf("reading testdata: %w", err)
	}
	var doc trainToolsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("decoding testdata: %w", err)
	}
	schemas := make(map[string]*jsonschema.Resolved, len(doc.Tools))
	declMap := make(map[string]trainToolDeclaration, len(doc.Tools))
	for _, decl := range doc.Tools {
		var schema jsonschema.Schema
		if err := json.Unmarshal(decl.OutputSchema, &schema); err != nil {
			return nil, nil, fmt.Errorf("decoding output schema of %s: %w", decl.Name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return nil, nil, fmt.Errorf("resolving output schema of %s: %w", decl.Name, err)
		}
		schemas[decl.Name] = resolved
		declMap[decl.Name] = decl
	}
	return schemas, declMap, nil
}

func trainTestToolSchemas(t *testing.T) (map[string]*jsonschema.Resolved, map[string]trainToolDeclaration) {
	t.Helper()
	trainTestSchemasOnce.Do(func() {
		trainTestSchemas, trainTestDecls, trainTestSchemasErr = loadTrainTestSchemas()
	})
	if trainTestSchemasErr != nil {
		t.Fatalf("loading train test schemas: %v", trainTestSchemasErr)
	}
	return trainTestSchemas, trainTestDecls
}

func newTrainHarness(t *testing.T, opts *TrainOptions) *trainHarness {
	t.Helper()
	train, err := NewTrain(opts)
	if err != nil {
		t.Fatalf("NewTrain: %v", err)
	}
	t.Cleanup(func() { _ = train.Close() })
	schemas, declMap := trainTestToolSchemas(t)
	client := mcpsdk.NewClient(
		&mcpsdk.Implementation{Name: "evals-train-test", Version: "1"},
		&mcpsdk.ClientOptions{},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             train.URL(),
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connecting to train double: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return &trainHarness{t: t, train: train, session: session, schemas: schemas, decls: declMap}
}

func (h *trainHarness) call(name string, args any) trainCallResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := h.session.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("calling %s: %v", name, err)
	}
	var text string
	for _, content := range res.Content {
		if tc, ok := content.(*mcpsdk.TextContent); ok {
			text = tc.Text
			break
		}
	}
	if text == "" {
		h.t.Fatalf("calling %s: no text content", name)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		h.t.Fatalf("calling %s: invalid JSON %q: %v", name, text, err)
	}
	if res.IsError {
		return trainCallResult{raw: []byte(text), data: data, isError: true}
	}
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		h.t.Fatalf("calling %s: decoding for validation: %v", name, err)
	}
	if err := h.schemas[name].Validate(value); err != nil {
		h.t.Fatalf("%s response violates output schema: %v\nbody: %s", name, err, text)
	}
	return trainCallResult{raw: []byte(text), data: data}
}

func (h *trainHarness) ok(name string, args any) trainCallResult {
	h.t.Helper()
	result := h.call(name, args)
	if result.isError {
		h.t.Fatalf("%s returned error: %s", name, result.raw)
	}
	return result
}

func (h *trainHarness) problem(name string, args any, wantStatus int, wantType string) trainCallResult {
	h.t.Helper()
	result := h.call(name, args)
	if !result.isError {
		h.t.Fatalf("%s succeeded, want problem %s", name, result.raw)
	}
	typ, _ := result.data["type"].(string)
	if !strings.HasPrefix(typ, "urn:devflow:") || typ != "urn:devflow:"+wantType {
		h.t.Fatalf("%s problem type = %q, want urn:devflow:%s; body %s", name, typ, wantType, result.raw)
	}
	if status := int(intValue(h.t, result.data["status"])); status != wantStatus {
		h.t.Fatalf("%s problem status = %d, want %d; body %s", name, status, wantStatus, result.raw)
	}
	if title, _ := result.data["title"].(string); title == "" {
		h.t.Fatalf("%s problem lacks title: %s", name, result.raw)
	}
	return result
}

func intValue(t *testing.T, v any) int64 {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("value %#v is not a number", v)
	}
	return int64(f)
}

func sliceValue(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("value %#v is not an array", v)
	}
	return s
}

func mapValue(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("value %#v is not an object", v)
	}
	return m
}

func waitTrainCondition(t *testing.T, train *Train, timeout time.Duration, what string, cond func(*Train) bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		train.mu.Lock()
		ok := cond(train)
		train.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitTrainEvent(t *testing.T, train *Train, target, eventType string, count int) {
	t.Helper()
	waitTrainCondition(t, train, 2*time.Second, "train event "+eventType, func(tr *Train) bool {
		tg := tr.targets[target]
		if tg == nil {
			return false
		}
		found := 0
		for _, ev := range tg.events {
			if ev.Type == eventType {
				found++
			}
		}
		return found >= count
	})
}

func waitTrainSegmentState(t *testing.T, train *Train, id int64, state string) {
	t.Helper()
	waitTrainCondition(t, train, 2*time.Second, "segment "+state, func(tr *Train) bool {
		_, seg := tr.findSegmentLocked(id)
		return seg != nil && seg.state == state
	})
}

func eventTypes(t *testing.T, data map[string]any) []string {
	t.Helper()
	events := sliceValue(t, data["events"])
	types := make([]string, 0, len(events))
	for _, entry := range events {
		ev := mapValue(t, entry)
		typ, _ := ev["type"].(string)
		types = append(types, typ)
	}
	return types
}

func eventsOf(data map[string]any) []map[string]any {
	out := make([]map[string]any, 0)
	events, _ := data["events"].([]any)
	for _, entry := range events {
		if m, ok := entry.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// TestTrainToolDeclarations checks that the double serves the copied tool declarations unchanged.
func TestTrainToolDeclarations(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{})
	if init := h.session.InitializeResult(); init == nil || init.ServerInfo == nil || init.ServerInfo.Name != "merge-train" {
		t.Fatalf("server info = %+v, want name merge-train", init)
	}
	result, err := h.session.ListTools(context.Background(), &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(result.Tools) != len(trainToolNames) {
		t.Fatalf("tools count = %d, want %d", len(result.Tools), len(trainToolNames))
	}
	for _, tool := range result.Tools {
		decl, ok := h.decls[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		if tool.Title != decl.Title || tool.Description != decl.Description {
			t.Errorf("%s title/description differ from the copied declaration", tool.Name)
		}
		if tool.Annotations == nil ||
			tool.Annotations.ReadOnlyHint != decl.Annotations.ReadOnlyHint ||
			tool.Annotations.IdempotentHint != decl.Annotations.IdempotentHint ||
			!reflect.DeepEqual(tool.Annotations.DestructiveHint, decl.Annotations.DestructiveHint) {
			t.Errorf("%s annotations differ from the copied declaration: %+v", tool.Name, tool.Annotations)
		}
		wantInput := any(nil)
		if err := json.Unmarshal(decl.InputSchema, &wantInput); err != nil {
			t.Fatalf("decoding %s input schema: %v", tool.Name, err)
		}
		if !reflect.DeepEqual(tool.InputSchema, wantInput) {
			t.Errorf("%s input schema differs from the copied declaration", tool.Name)
		}
		wantOutput := any(nil)
		if err := json.Unmarshal(decl.OutputSchema, &wantOutput); err != nil {
			t.Fatalf("decoding %s output schema: %v", tool.Name, err)
		}
		if !reflect.DeepEqual(tool.OutputSchema, wantOutput) {
			t.Errorf("%s output schema differs from the copied declaration", tool.Name)
		}
	}

	before := len(h.train.Actions())
	unknownRes, unknownErr := h.session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name:      "train.unknown",
		Arguments: map[string]any{},
	})
	if unknownErr == nil {
		t.Fatalf("unknown tool call succeeded: %+v", unknownRes)
	}
	if !strings.Contains(unknownErr.Error(), `unknown tool "train.unknown"`) {
		t.Errorf("unknown tool error = %v, want unknown tool rejection", unknownErr)
	}
	if after := len(h.train.Actions()); after != before {
		t.Errorf("unknown tool recorded %d actions", after-before)
	}
}

// TestTrainLandingAndEvents checks a successful submission, its event sequence, and every read tool's schema.
func TestTrainLandingAndEvents(t *testing.T) {
	t.Parallel()
	delay := 80 * time.Millisecond
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: delay})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")

	config := h.ok("train.config", map[string]any{})
	if config.data["default_target"] != "main" || config.data["max_targets"] != float64(100) ||
		config.data["train_capacity"] != float64(20) || config.data["poll_interval"] != "5s" ||
		config.data["failure_timeout"] != "30m" || config.data["history_retention"] != "720h" ||
		config.data["event_retention"] != "168h" || config.data["cleanup_interval"] != "1h" ||
		config.data["max_concurrent_jobs"] != nil {
		t.Fatalf("train.config fields = %s", config.raw)
	}
	if allowed := sliceValue(t, config.data["allowed_targets"]); len(allowed) != 1 || allowed[0] != "main" {
		t.Fatalf("train.config allowed_targets = %v", allowed)
	}
	if labels := sliceValue(t, config.data["self_hosted_labels"]); len(labels) != 0 {
		t.Fatalf("train.config self_hosted_labels = %v", labels)
	}
	targets := sliceValue(t, config.data["targets"])
	if len(targets) != 1 || mapValue(t, targets[0])["name"] != "main" || mapValue(t, targets[0])["source"] != "configured" {
		t.Fatalf("train.config targets = %v", targets)
	}
	h.ok("train.status", map[string]any{"target": "main"})
	emptyEvents := h.ok("train.events", map[string]any{"target": "main"})
	if len(eventTypes(t, emptyEvents.data)) != 0 {
		t.Fatalf("initial events = %v, want empty", eventTypes(t, emptyEvents.data))
	}
	emptyReport := h.ok("train.report", map[string]any{"target": "main"})
	if landed := sliceValue(t, emptyReport.data["landed"]); len(landed) != 0 {
		t.Fatalf("initial landed = %v", landed)
	}

	submit := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#41", "requested_by": "engineer-1",
	}})
	segID := intValue(t, submit.data["segment_id"])
	cursor := intValue(t, submit.data["cursor"])
	if submit.data["state"] != "accepted" || intValue(t, submit.data["position"]) != 1 {
		t.Fatalf("submit response = %s", submit.raw)
	}
	if len(sliceValue(t, submit.data["voided_segments"])) != 0 {
		t.Fatalf("normal submit voided = %v", submit.data["voided_segments"])
	}
	if got := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#41", "requested_by": "engineer-1",
	}}); intValue(t, got.data["segment_id"]) != segID {
		t.Fatalf("idempotent submit = %s, want segment %d", got.raw, segID)
	}

	fromCursor := h.ok("train.events", map[string]any{"target": "main", "since": intString(cursor)})
	for _, ev := range eventsOf(fromCursor.data) {
		if intValue(t, ev["id"]) == cursor {
			t.Fatalf("reading from submit cursor returned the accepted event: %s", fromCursor.raw)
		}
		if ev["type"] == "segment_accepted" && intValue(t, ev["segment_id"]) == segID {
			t.Fatalf("reading from submit cursor returned its own accepted event: %s", fromCursor.raw)
		}
	}

	waitTrainEvent(t, h.train, "main", "segment_landed", 1)
	if heads := h.train.snapshotHeads(); heads["train/main/a"] != "" || heads["main"] != "A1" {
		t.Fatalf("heads after landing = %v, want main A1 and no segment branch", heads)
	}
	all := h.ok("train.events", map[string]any{"target": "main", "since": "0"})
	gotTypes := eventTypes(t, all.data)
	wantTypes := []string{"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed"}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("event types = %v, want %v", gotTypes, wantTypes)
	}
	events := eventsOf(all.data)
	accepted := events[0]
	if accepted["kind"] != "segment" || accepted["branch"] != "train/main/a" || accepted["base"] != "T0" || accepted["head"] != "A1" || accepted["tag"] != "#41" || accepted["requested_by"] != "engineer-1" {
		t.Fatalf("segment_accepted = %v", accepted)
	}
	if accepted["target"] != "main" || intValue(t, accepted["schema_version"]) != 1 || accepted["at"] == "" {
		t.Fatalf("segment_accepted envelope = %v", accepted)
	}
	if events[1]["type"] != "run_started" || events[1]["trigger"] != "initial" || events[1]["run_id"] == nil || events[1]["started_at"] == "" {
		t.Fatalf("run_started = %v", events[1])
	}
	if events[2]["verdict"] != "passed" || events[2]["conclusion"] != "success" || len(sliceValue(t, events[2]["failed_jobs"])) != 0 || len(sliceValue(t, events[2]["failed_tests"])) != 0 {
		t.Fatalf("run_finished = %v", events[2])
	}
	if events[3]["accepted_failure"] != false || events[3]["reason"] != "" {
		t.Fatalf("segment_passed = %v", events[3])
	}
	if events[4]["base"] != "T0" || events[4]["head"] != "A1" || events[4]["landed_at"] == "" || events[4]["duration_seconds"] == nil {
		t.Fatalf("segment_landed = %v", events[4])
	}
	for i := 1; i < len(events); i++ {
		if intValue(t, events[i]["id"]) <= intValue(t, events[i-1]["id"]) {
			t.Fatalf("event ids not ascending: %v", events)
		}
	}

	afterCursor := h.ok("train.events", map[string]any{"target": "main", "since": intString(cursor)})
	if got := eventTypes(t, afterCursor.data); !reflect.DeepEqual(got, wantTypes[1:]) {
		t.Fatalf("events after submit cursor = %v, want %v", got, wantTypes[1:])
	}

	page := h.ok("train.events", map[string]any{"target": "main", "since": "0", "limit": "2"})
	if !page.data["has_more"].(bool) || len(eventTypes(t, page.data)) != 2 || intValue(t, page.data["next_cursor"]) != 2 {
		t.Fatalf("limited events page = %s", page.raw)
	}
	latestOnly := h.ok("train.events", map[string]any{"target": "main"})
	if len(eventTypes(t, latestOnly.data)) != 0 || intValue(t, latestOnly.data["next_cursor"]) != 5 || latestOnly.data["has_more"].(bool) {
		t.Fatalf("events without since replayed history: %s", latestOnly.raw)
	}
	untilPage := h.ok("train.events", map[string]any{"target": "main", "since": "0", "until": "3", "limit": "2"})
	if len(eventTypes(t, untilPage.data)) != 2 || !untilPage.data["has_more"].(bool) || intValue(t, untilPage.data["next_cursor"]) != 2 {
		t.Fatalf("events until page 1 = %s", untilPage.raw)
	}
	untilRest := h.ok("train.events", map[string]any{"target": "main", "since": "2", "until": "3", "limit": "2"})
	if len(eventTypes(t, untilRest.data)) != 1 || untilRest.data["has_more"].(bool) || intValue(t, untilRest.data["next_cursor"]) != 3 {
		t.Fatalf("events until page 2 = %s", untilRest.raw)
	}
	untilAll := h.ok("train.events", map[string]any{"target": "main", "since": "0", "until": "3"})
	if got := eventTypes(t, untilAll.data); !reflect.DeepEqual(got, wantTypes[:3]) {
		t.Fatalf("events until 3 = %v, want %v", got, wantTypes[:3])
	}

	status := h.ok("train.status", map[string]any{"target": "main"})
	if status.data["target_head"] != "A1" || status.data["next_base"] != "A1" || len(sliceValue(t, status.data["segments"])) != 0 || intValue(t, status.data["cursor"]) != 5 {
		t.Fatalf("status after landing = %s", status.raw)
	}
	report := h.ok("train.report", map[string]any{"target": "main"})
	landed := sliceValue(t, report.data["landed"])
	if len(landed) != 1 {
		t.Fatalf("landed = %v", landed)
	}
	entry := mapValue(t, landed[0])
	if intValue(t, entry["segment_id"]) != segID || entry["tag"] != "#41" || entry["base"] != "T0" || entry["head"] != "A1" {
		t.Fatalf("report landed entry = %v", entry)
	}
	if intValue(t, report.data["retries"]) != 0 || intValue(t, report.data["urgent_inserts"]) != 0 {
		t.Fatalf("report counters = %s", report.raw)
	}
}

func intString(v int64) string {
	return strconv.FormatInt(v, 10)
}

// TestTrainFailureRetryAccept checks failure evidence, retry after failure, accepting a failure, and report tags.
func TestTrainFailureRetryAccept(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 20 * time.Millisecond})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("train/main/b", "B1")
	h.train.Queue(
		TrainOutcome{Kind: TrainFail, FailedJobs: []string{"build", "test"}, FailedTests: []string{"TestBroken"}},
		TrainOutcome{Kind: TrainLand},
		TrainOutcome{Kind: TrainFail, FailedTests: []string{"TestFlaky"}},
	)

	first := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#41", "requested_by": "engineer-1",
	}})
	seg1 := intValue(t, first.data["segment_id"])
	waitTrainEvent(t, h.train, "main", "segment_failed", 1)

	status := h.ok("train.status", map[string]any{"target": "main"})
	segments := sliceValue(t, status.data["segments"])
	if len(segments) != 1 {
		t.Fatalf("status segments = %s", status.raw)
	}
	failedSeg := mapValue(t, segments[0])
	if failedSeg["state"] != "failed" || failedSeg["blocked_by"] != "failure_pending" {
		t.Fatalf("failed segment status = %v", failedSeg)
	}
	failure := mapValue(t, failedSeg["failure"])
	checks := sliceValue(t, failure["checks"])
	if len(checks) != 2 {
		t.Fatalf("failure checks = %v", checks)
	}
	if len(sliceValue(t, failure["diff_files"])) != 0 || intValue(t, failure["attempts"]) != 1 {
		t.Fatalf("failure evidence = %v", failure)
	}
	firstCheck := mapValue(t, checks[0])
	if firstCheck["check"] != "build" || firstCheck["job"] != "build" || len(sliceValue(t, firstCheck["tests"])) != 1 {
		t.Fatalf("failure check = %v", firstCheck)
	}

	events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	if got := eventTypes(t, map[string]any{"events": anySlice(events)}); !reflect.DeepEqual(got, []string{"segment_accepted", "run_started", "run_finished", "segment_failed"}) {
		t.Fatalf("failure event order = %v", got)
	}
	runFinished := events[2]
	if runFinished["verdict"] != "failed" || len(sliceValue(t, runFinished["failed_jobs"])) != 2 || len(sliceValue(t, runFinished["failed_tests"])) != 1 {
		t.Fatalf("run_finished = %v", runFinished)
	}
	failedEvent := events[3]
	failedFailure := mapValue(t, failedEvent["failure"])
	if len(sliceValue(t, failedFailure["checks"])) != 2 || intValue(t, failedFailure["attempts"]) != 1 {
		t.Fatalf("segment_failed = %v", failedEvent)
	}

	retry := h.ok("train.retry", map[string]any{"id": seg1, "body": map[string]any{"requested_by": "engineer-1"}})
	if retry.data["state"] != "checking" {
		t.Fatalf("retry response = %s", retry.raw)
	}
	waitTrainEvent(t, h.train, "main", "segment_landed", 1)
	retryCursor := intValue(t, retry.data["cursor"])
	afterRetry := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": intString(retryCursor)}).data)
	if got := eventTypes(t, map[string]any{"events": anySlice(afterRetry)}); !reflect.DeepEqual(got, []string{"run_started", "run_finished", "segment_passed", "segment_landed"}) {
		t.Fatalf("retry event order = %v", got)
	}
	if afterRetry[0]["trigger"] != "retry" {
		t.Fatalf("retry run_started = %v", afterRetry[0])
	}
	fullEvents := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	foundRetryRequested := false
	for _, ev := range fullEvents {
		if ev["type"] == "segment_retry_requested" {
			foundRetryRequested = true
			if ev["requested_by"] != "engineer-1" {
				t.Fatalf("segment_retry_requested = %v", ev)
			}
		}
	}
	if !foundRetryRequested {
		t.Fatalf("missing segment_retry_requested in %v", fullEvents)
	}

	second := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/b", "head": "B1", "base": "A1",
		"tag": "#42", "requested_by": "engineer-1",
	}})
	seg2 := intValue(t, second.data["segment_id"])
	waitTrainEvent(t, h.train, "main", "segment_failed", 2)
	accepted := h.ok("train.accept", map[string]any{
		"id":   seg2,
		"body": map[string]any{"reason": "known flaky test", "requested_by": "engineer-1"},
	})
	if accepted.data["state"] != "passed" {
		t.Fatalf("accept response = %s", accepted.raw)
	}
	waitTrainEvent(t, h.train, "main", "segment_landed", 2)
	events = eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	foundAccepted := false
	for _, ev := range events {
		if ev["type"] == "segment_passed" && intValue(t, ev["segment_id"]) == seg2 {
			foundAccepted = true
			if ev["accepted_failure"] != true || ev["reason"] != "known flaky test" {
				t.Fatalf("accepted segment_passed = %v", ev)
			}
		}
	}
	if !foundAccepted {
		t.Fatalf("missing accepted segment_passed")
	}

	report := h.ok("train.report", map[string]any{"target": "main", "limit": "1"})
	if !report.data["has_more"].(map[string]any)["landed"].(bool) {
		t.Fatalf("report limit did not set has_more.landed: %s", report.raw)
	}
	landed := sliceValue(t, report.data["landed"])
	if len(landed) != 1 || mapValue(t, landed[0])["tag"] != "#42" {
		t.Fatalf("report latest landed = %v", landed)
	}
	reportAll := h.ok("train.report", map[string]any{"target": "main"})
	if landed := sliceValue(t, reportAll.data["landed"]); len(landed) != 2 {
		t.Fatalf("report landed = %v", landed)
	}
	checksReport := mapValue(t, reportAll.data["checks"])
	if intValue(t, checksReport["runs"]) != 3 || intValue(t, checksReport["passed"]) != 1 || intValue(t, checksReport["failed"]) != 2 {
		t.Fatalf("report checks = %v", checksReport)
	}
	if intValue(t, reportAll.data["retries"]) != 1 {
		t.Fatalf("report retries = %v", reportAll.data["retries"])
	}
}

// TestTrainCommitStatusRetry checks that a failure caused only by commit
// statuses cannot be retried.
func TestTrainCommitStatusRetry(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.Queue(TrainOutcome{Kind: TrainFail, CommitStatusOnly: true, FailedTests: []string{"TestStatus"}})
	submitted := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"requested_by": "engineer-1",
	}})
	id := intValue(t, submitted.data["segment_id"])
	waitTrainEvent(t, h.train, "main", "segment_failed", 1)
	status := h.ok("train.status", map[string]any{"target": "main"})
	segments := sliceValue(t, status.data["segments"])
	if len(segments) != 1 {
		t.Fatalf("status after commit status failure = %s", status.raw)
	}
	failure := mapValue(t, mapValue(t, segments[0])["failure"])
	checks := sliceValue(t, failure["checks"])
	if len(checks) != 1 {
		t.Fatalf("commit status failure checks = %v", checks)
	}
	check := mapValue(t, checks[0])
	if check["source"] != "commit_status" || check["state"] != "failure" {
		t.Fatalf("commit status check = %v", check)
	}
	retry := h.problem("train.retry", map[string]any{"id": id, "body": map[string]any{"requested_by": "engineer-1"}}, 409, "invalid-state")
	if retry.data["title"] != "failure cannot be retried" {
		t.Fatalf("commit status retry problem = %s", retry.raw)
	}
}

// TestTrainOutcomeAfterDelay checks that TrainOutcome.After delays the result.
func TestTrainOutcomeAfterDelay(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 10 * time.Millisecond})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.Queue(TrainOutcome{Kind: TrainLand, After: 150 * time.Millisecond})
	h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"requested_by": "engineer-1",
	}})
	time.Sleep(60 * time.Millisecond)
	status := h.ok("train.status", map[string]any{"target": "main"})
	segments := sliceValue(t, status.data["segments"])
	if len(segments) != 1 || mapValue(t, segments[0])["state"] != "accepted" {
		t.Fatalf("segment landed before After elapsed: %s", status.raw)
	}
	waitTrainEvent(t, h.train, "main", "segment_landed", 1)
}

func anySlice[T any](in []T) []any {
	out := make([]any, len(in))
	for i := range in {
		out[i] = in[i]
	}
	return out
}

// TestTrainCancelAndVoidCascade checks cancellation, cascade voiding, timeout voiding, and their events.
func TestTrainCancelAndVoidCascade(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("train/main/b", "B1")
	h.train.Queue(TrainOutcome{Kind: TrainChecking}, TrainOutcome{Kind: TrainChecking})

	first := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#41", "requested_by": "engineer-1",
	}})
	seg1 := intValue(t, first.data["segment_id"])
	waitTrainSegmentState(t, h.train, seg1, "checking")
	second := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/b", "head": "B1", "base": "A1",
		"tag": "#42", "requested_by": "engineer-1",
	}})
	seg2 := intValue(t, second.data["segment_id"])
	waitTrainSegmentState(t, h.train, seg2, "checking")

	cancelled := h.ok("train.cancel", map[string]any{
		"id":   seg1,
		"body": map[string]any{"reason": "withdrawn", "requested_by": "architect-1"},
	})
	voided := sliceValue(t, cancelled.data["voided_segments"])
	if len(voided) != 2 || intValue(t, voided[0]) != seg1 || intValue(t, voided[1]) != seg2 {
		t.Fatalf("cancel voided = %v", voided)
	}
	if cancelled.data["next_base"] != "T0" {
		t.Fatalf("cancel next_base = %v", cancelled.data["next_base"])
	}
	events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	var voidEvents []map[string]any
	for _, ev := range events {
		if ev["type"] == "segment_voided" {
			voidEvents = append(voidEvents, ev)
		}
	}
	if len(voidEvents) != 2 {
		t.Fatalf("void events = %v", voidEvents)
	}
	if intValue(t, voidEvents[0]["segment_id"]) != seg1 || voidEvents[0]["reason"] != "cancelled" ||
		voidEvents[0]["reason_detail"] != "withdrawn" || voidEvents[0]["by"] != "architect-1" ||
		voidEvents[0]["next_base"] != "T0" || voidEvents[0]["branch"] != "train/main/a" || voidEvents[0]["head"] != "A1" {
		t.Fatalf("cancelled void event = %v", voidEvents[0])
	}
	if intValue(t, voidEvents[1]["segment_id"]) != seg2 || voidEvents[1]["reason"] != "superseded" ||
		voidEvents[1]["reason_detail"] != "withdrawn" || voidEvents[1]["by"] != "architect-1" ||
		voidEvents[1]["next_base"] != "T0" || voidEvents[1]["branch"] != "train/main/b" || voidEvents[1]["head"] != "B1" {
		t.Fatalf("superseded void event = %v", voidEvents[1])
	}
	if intValue(t, voidEvents[1]["id"]) != intValue(t, cancelled.data["cursor"]) {
		t.Fatalf("cancel cursor %v, want last void event id %v", cancelled.data["cursor"], voidEvents[1]["id"])
	}

	h.problem("train.cancel", map[string]any{
		"id":   seg1,
		"body": map[string]any{"reason": "again", "requested_by": "architect-1"},
	}, 409, "invalid-state")

	status := h.ok("train.status", map[string]any{"target": "main"})
	if len(sliceValue(t, status.data["segments"])) != 0 || status.data["next_base"] != "T0" {
		t.Fatalf("status after cancel = %s", status.raw)
	}
	report := h.ok("train.report", map[string]any{"target": "main"})
	voidedList := sliceValue(t, report.data["voided"])
	if len(voidedList) != 2 {
		t.Fatalf("report voided = %v", voidedList)
	}
	reasons := map[string]bool{}
	for _, entry := range voidedList {
		m := mapValue(t, entry)
		reasons[m["reason"].(string)] = true
		if m["tag"] == "" {
			t.Fatalf("report voided entry lacks tag: %v", m)
		}
	}
	if !reasons["cancelled"] || !reasons["superseded"] {
		t.Fatalf("report voided reasons = %v", reasons)
	}
	limited := h.ok("train.report", map[string]any{"target": "main", "limit": "1"})
	if !limited.data["has_more"].(map[string]any)["voided"].(bool) || len(sliceValue(t, limited.data["voided"])) != 1 {
		t.Fatalf("report limited voided = %s", limited.raw)
	}

	t.Run("timeout cascade", func(t *testing.T) {
		v := newTrainHarness(t, &TrainOptions{DefaultDelay: 150 * time.Millisecond})
		v.train.SetHead("main", "T0")
		v.train.SetHead("train/main/a", "A1")
		v.train.SetHead("train/main/b", "B1")
		v.train.Queue(
			TrainOutcome{Kind: TrainVoid, Reason: "timeout", ReasonDetail: "checks failed"},
			TrainOutcome{Kind: TrainChecking},
		)
		first := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"tag": "#51", "requested_by": "engineer-1",
		}})
		second := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/b", "head": "B1", "base": "A1",
			"tag": "#52", "requested_by": "engineer-1",
		}})
		waitTrainEvent(t, v.train, "main", "segment_voided", 2)
		events := eventsOf(v.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		var voided []map[string]any
		for _, ev := range events {
			if ev["type"] == "segment_voided" {
				voided = append(voided, ev)
			}
		}
		if len(voided) != 2 || intValue(t, voided[0]["segment_id"]) != intValue(t, first.data["segment_id"]) ||
			intValue(t, voided[1]["segment_id"]) != intValue(t, second.data["segment_id"]) {
			t.Fatalf("timeout void events = %v", voided)
		}
		for _, ev := range voided {
			if ev["reason"] != "timeout" || ev["reason_detail"] != "checks failed" || ev["by"] != "system" || ev["next_base"] != "T0" {
				t.Fatalf("timeout void event = %v", ev)
			}
		}
		status := v.ok("train.status", map[string]any{"target": "main"})
		if len(sliceValue(t, status.data["segments"])) != 0 {
			t.Fatalf("status after timeout = %s", status.raw)
		}
	})

	t.Run("cancel failed segment", func(t *testing.T) {
		v := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		v.train.SetHead("main", "T0")
		v.train.SetHead("train/main/a", "A1")
		v.train.Queue(TrainOutcome{Kind: TrainFail, FailedTests: []string{"TestX"}})
		submitted := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"tag": "#53", "requested_by": "engineer-1",
		}})
		id := intValue(t, submitted.data["segment_id"])
		waitTrainEvent(t, v.train, "main", "segment_failed", 1)
		cancelled := v.ok("train.cancel", map[string]any{
			"id":   id,
			"body": map[string]any{"reason": "withdrawn after failure", "requested_by": "architect-1"},
		})
		voided := sliceValue(t, cancelled.data["voided_segments"])
		if len(voided) != 1 || intValue(t, voided[0]) != id || cancelled.data["next_base"] != "T0" {
			t.Fatalf("cancel failed response = %s", cancelled.raw)
		}
		events := eventsOf(v.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		found := false
		for _, ev := range events {
			if ev["type"] == "segment_voided" && intValue(t, ev["segment_id"]) == id && ev["reason"] == "cancelled" {
				found = true
			}
		}
		if !found {
			t.Fatalf("events after cancelling failed segment = %v", events)
		}
	})
}

// TestTrainCancelNextBaseAfterTargetAdvances checks that voiding the first segment after the target advanced uses the current target head.
func TestTrainCancelNextBaseAfterTargetAdvances(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, secondOutcome TrainOutcome) (*trainHarness, int64) {
		t.Helper()
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 10 * time.Second})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		h.train.Queue(
			TrainOutcome{Kind: TrainLand, After: 5 * time.Millisecond},
			secondOutcome,
		)
		first := h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"tag": "#71", "requested_by": "engineer-1",
		}})
		waitTrainSegmentState(t, h.train, intValue(t, first.data["segment_id"]), "landed")
		h.train.SetHead("main", "T1")
		h.train.SetHead("train/main/b", "B1")
		before := h.ok("train.status", map[string]any{"target": "main"})
		if before.data["target_head"] != "T1" || before.data["next_base"] != "T1" {
			t.Fatalf("status before second segment = %s", before.raw)
		}
		second := h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/b", "head": "B1", "base": "T1",
			"tag": "#72", "requested_by": "engineer-1",
		}})
		return h, intValue(t, second.data["segment_id"])
	}
	voidNextBase := func(t *testing.T, h *trainHarness, segID int64) any {
		t.Helper()
		events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		for _, ev := range events {
			if ev["type"] == "segment_voided" && intValue(t, ev["segment_id"]) == segID {
				return ev["next_base"]
			}
		}
		t.Fatalf("no segment_voided event for segment %d: %v", segID, events)
		return nil
	}
	checkStatus := func(t *testing.T, h *trainHarness) {
		t.Helper()
		status := h.ok("train.status", map[string]any{"target": "main"})
		if status.data["target_head"] != "T1" || status.data["next_base"] != "T1" {
			t.Fatalf("status after void = %s, want target_head T1 and next_base T1", status.raw)
		}
	}

	t.Run("cancel tool", func(t *testing.T) {
		t.Parallel()
		h, segB := setup(t, TrainOutcome{Kind: TrainChecking, After: 5 * time.Second})
		cancelled := h.ok("train.cancel", map[string]any{
			"id":   segB,
			"body": map[string]any{"reason": "withdrawn", "requested_by": "architect-1"},
		})
		if cancelled.data["next_base"] != "T1" {
			t.Fatalf("cancel next_base = %v, want T1", cancelled.data["next_base"])
		}
		if got := voidNextBase(t, h, segB); got != "T1" {
			t.Fatalf("cancel void event next_base = %v, want T1", got)
		}
		checkStatus(t, h)
	})

	t.Run("CancelSegment", func(t *testing.T) {
		t.Parallel()
		h, segB := setup(t, TrainOutcome{Kind: TrainChecking, After: 5 * time.Second})
		if err := h.train.CancelSegment(segB, "architect-1", "withdrawn"); err != nil {
			t.Fatalf("CancelSegment: %v", err)
		}
		if got := voidNextBase(t, h, segB); got != "T1" {
			t.Fatalf("CancelSegment void event next_base = %v, want T1", got)
		}
		checkStatus(t, h)
	})

	t.Run("VoidSegment", func(t *testing.T) {
		t.Parallel()
		h, segB := setup(t, TrainOutcome{Kind: TrainChecking, After: 5 * time.Second})
		if err := h.train.VoidSegment(segB, "target_changed", "moved", "system"); err != nil {
			t.Fatalf("VoidSegment: %v", err)
		}
		if got := voidNextBase(t, h, segB); got != "T1" {
			t.Fatalf("VoidSegment void event next_base = %v, want T1", got)
		}
		checkStatus(t, h)
	})

	t.Run("void outcome", func(t *testing.T) {
		t.Parallel()
		h, segB := setup(t, TrainOutcome{Kind: TrainVoid, Reason: "timeout", ReasonDetail: "checks failed", After: 10 * time.Millisecond})
		waitTrainEvent(t, h.train, "main", "segment_voided", 1)
		if got := voidNextBase(t, h, segB); got != "T1" {
			t.Fatalf("void outcome event next_base = %v, want T1", got)
		}
		checkStatus(t, h)
	})
}

// TestTrainBrokenAndUrgent checks rejection while broken, urgent submission, urgent insertion, and breakage status.
func TestTrainBrokenAndUrgent(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("train/main/b", "B1")
	h.train.SetHead("train/main/fix", "F1")
	h.train.Queue(TrainOutcome{Kind: TrainChecking, After: 5 * time.Second})

	first := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#61", "requested_by": "engineer-1",
	}})
	seg1 := intValue(t, first.data["segment_id"])

	h.train.SetBroken("main", []string{"ci", "lint"})
	brokenStatus := h.ok("train.status", map[string]any{"target": "main"})
	broken := mapValue(t, brokenStatus.data["broken"])
	if len(sliceValue(t, broken["failing"])) != 2 || broken["since"] == "" {
		t.Fatalf("broken status = %v", broken)
	}
	segments := sliceValue(t, brokenStatus.data["segments"])
	if mapValue(t, segments[0])["blocked_by"] != "breakage" {
		t.Fatalf("normal segment blocked_by = %v", mapValue(t, segments[0])["blocked_by"])
	}

	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/b", "head": "B1", "base": "A1",
		"tag": "#62", "requested_by": "engineer-1",
	}}, 409, "invalid-state")

	urgent := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/fix", "head": "F1", "base": "T0",
		"tag": "#63", "requested_by": "architect-1", "mode": "urgent", "reason": "fix breakage",
	}})
	if urgent.data["state"] != "accepted" {
		t.Fatalf("urgent submit = %s", urgent.raw)
	}
	urgentID := intValue(t, urgent.data["segment_id"])
	voided := sliceValue(t, urgent.data["voided_segments"])
	if len(voided) != 1 || intValue(t, voided[0]) != seg1 {
		t.Fatalf("urgent submit voided = %v, want [%d]", voided, seg1)
	}
	if intValue(t, urgent.data["position"]) != 1 {
		t.Fatalf("urgent position = %v", urgent.data["position"])
	}
	events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	var insertVoid, urgentAccepted map[string]any
	for _, ev := range events {
		if ev["type"] == "segment_voided" && intValue(t, ev["segment_id"]) == seg1 {
			insertVoid = ev
		}
		if ev["type"] == "segment_accepted" && intValue(t, ev["segment_id"]) == urgentID {
			urgentAccepted = ev
		}
	}
	if insertVoid == nil || insertVoid["reason"] != "urgent_insert" || insertVoid["reason_detail"] != "fix breakage" ||
		insertVoid["by"] != "architect-1" || insertVoid["next_base"] != "F1" {
		t.Fatalf("urgent_insert void event = %v", insertVoid)
	}
	if urgentAccepted == nil || urgentAccepted["kind"] != "urgent" || urgentAccepted["reason"] != "fix breakage" {
		t.Fatalf("urgent accepted event = %v", urgentAccepted)
	}
	if got := sliceValue(t, urgentAccepted["voided_segments"]); len(got) != 1 || intValue(t, got[0]) != seg1 {
		t.Fatalf("urgent accepted voided_segments = %v", urgentAccepted["voided_segments"])
	}

	h.train.ClearBroken("main")
	healthy := h.ok("train.status", map[string]any{"target": "main"})
	if healthy.data["broken"] != nil {
		t.Fatalf("broken after clear = %v", healthy.data["broken"])
	}
	report := h.ok("train.report", map[string]any{"target": "main"})
	if len(sliceValue(t, report.data["breakages"])) != 1 {
		t.Fatalf("report breakages = %v", report.data["breakages"])
	}

	t.Run("retry rejected while broken", func(t *testing.T) {
		v := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		v.train.SetHead("main", "T0")
		v.train.SetHead("train/main/a", "A1")
		v.train.Queue(TrainOutcome{Kind: TrainFail, FailedTests: []string{"TestX"}}, TrainOutcome{Kind: TrainChecking})
		submitted := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"requested_by": "engineer-1",
		}})
		id := intValue(t, submitted.data["segment_id"])
		waitTrainSegmentState(t, v.train, id, "failed")
		v.train.SetBroken("main", []string{"ci"})
		v.problem("train.retry", map[string]any{"id": id, "body": map[string]any{"requested_by": "engineer-1"}}, 409, "invalid-state")
		v.train.ClearBroken("main")
		v.ok("train.retry", map[string]any{"id": id, "body": map[string]any{"requested_by": "engineer-1"}})
		waitTrainSegmentState(t, v.train, id, "checking")
	})
}

// TestTrainSeedAndActions checks seeded segments, their events, and recorded tool-call actions.
func TestTrainSeedAndActions(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
	h.train.SetHead("main", "T0")

	checkingID, err := h.train.Seed(TrainSeed{
		Target: "main", Branch: "train/main/a", Base: "T0", Head: "A1",
		Tag: "#71", RequestedBy: "engineer-1", State: "checking",
	})
	if err != nil {
		t.Fatalf("Seed checking: %v", err)
	}
	failedID, err := h.train.Seed(TrainSeed{
		Target: "main", Branch: "train/main/b", Base: "A1", Head: "B1",
		Tag: "#72", RequestedBy: "engineer-1", State: "failed",
		FailedJobs: []string{"unit"}, FailedTests: []string{"TestSeeded"},
	})
	if err != nil {
		t.Fatalf("Seed failed: %v", err)
	}

	status := h.ok("train.status", map[string]any{"target": "main"})
	segments := sliceValue(t, status.data["segments"])
	if len(segments) != 2 {
		t.Fatalf("seeded status = %s", status.raw)
	}
	if mapValue(t, segments[0])["state"] != "checking" || intValue(t, mapValue(t, segments[0])["segment_id"]) != checkingID {
		t.Fatalf("checking seed status = %v", segments[0])
	}
	failed := mapValue(t, segments[1])
	if failed["state"] != "failed" || intValue(t, failed["segment_id"]) != failedID || failed["failure"] == nil {
		t.Fatalf("failed seed status = %v", failed)
	}
	seededFailure := mapValue(t, failed["failure"])
	if len(sliceValue(t, seededFailure["checks"])) != 1 {
		t.Fatalf("seeded failure = %v", seededFailure)
	}
	events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	gotTypes := eventTypes(t, map[string]any{"events": anySlice(events)})
	wantTypes := []string{"segment_accepted", "run_started", "segment_accepted", "run_started", "run_finished", "segment_failed"}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("seeded event types = %v, want %v", gotTypes, wantTypes)
	}

	h.ok("train.status", map[string]any{"target": "main"})
	h.problem("train.status", map[string]any{"target": "main", "extra": true}, 400, "invalid-argument")
	actions := h.train.Actions()
	if len(actions) != 4 {
		t.Fatalf("recorded actions = %d, want 4", len(actions))
	}
	wantNames := []string{"train.status", "train.events", "train.status", "train.status"}
	for i, action := range actions {
		if action.Seq != i || action.Kind != KindTrain || action.Name != wantNames[i] || len(action.Args) == 0 || len(action.Result) == 0 || action.End.Before(action.Start) {
			t.Fatalf("action %d = %+v", i, action)
		}
	}
	if !actions[0].OK || !actions[1].OK || !actions[2].OK || actions[3].OK {
		t.Fatalf("action OK flags = %v, %v, %v, %v", actions[0].OK, actions[1].OK, actions[2].OK, actions[3].OK)
	}
	var problem map[string]any
	if err := json.Unmarshal(actions[3].Result, &problem); err != nil || problem["type"] != "urn:devflow:invalid-argument" {
		t.Fatalf("error action result = %s", actions[3].Result)
	}
}

// TestTrainValidationProblems checks input validation and every problem-document error shape.
func TestTrainValidationProblems(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{Targets: []string{"main", "dev"}})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("feature/x", "X1")

	disallowed := h.problem("train.status", map[string]any{"target": "other"}, 400, "invalid-argument")
	if disallowed.data["target"] != "other" || len(sliceValue(t, disallowed.data["allowed_targets"])) != 2 {
		t.Fatalf("disallowed target problem = %s", disallowed.raw)
	}
	h.problem("train.status", map[string]any{"target": "dev"}, 404, "not-found")
	h.problem("train.events", map[string]any{"target": "main", "since": "5"}, 400, "invalid-argument")
	h.problem("train.events", map[string]any{"target": "main", "wait": "31"}, 400, "invalid-argument")
	h.problem("train.report", map[string]any{"target": "main", "since": "not-a-time"}, 400, "invalid-argument")
	h.problem("train.report", map[string]any{"target": "main", "limit": "0"}, 400, "invalid-argument")
	h.problem("train.config", map[string]any{"extra": true}, 400, "invalid-argument")
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
	}}, 400, "invalid-argument")
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
	}, "extra": true}, 400, "invalid-argument")
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		"extra": true,
	}}, 400, "invalid-argument")
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/missing", "head": "A1", "base": "T0", "requested_by": "e",
	}}, 404, "not-found")
	mismatch := h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "OTHER", "base": "T0", "requested_by": "e",
	}}, 409, "conflict")
	if mismatch.data["actual_head"] != "A1" {
		t.Fatalf("head mismatch problem = %s", mismatch.raw)
	}
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "feature/x", "head": "X1", "base": "T0", "requested_by": "e",
	}}, 400, "invalid-argument")
	stale := h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "STALE", "requested_by": "e",
	}}, 409, "conflict")
	if stale.data["next_base"] != "T0" || stale.data["current_target_head"] != "T0" {
		t.Fatalf("stale base problem = %s", stale.raw)
	}
	h.problem("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"requested_by": "e", "mode": "urgent",
	}}, 400, "invalid-argument")
	h.problem("train.retry", map[string]any{"id": 999, "body": map[string]any{"requested_by": "e"}}, 404, "not-found")
	h.problem("train.accept", map[string]any{"id": 999, "body": map[string]any{"reason": "r", "requested_by": "e"}}, 404, "not-found")
	h.problem("train.cancel", map[string]any{"id": 999, "body": map[string]any{"reason": "r", "requested_by": "e"}}, 404, "not-found")

	submitted := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"requested_by": "e",
	}})
	id := intValue(t, submitted.data["segment_id"])
	h.problem("train.retry", map[string]any{"id": id, "body": map[string]any{"requested_by": "e"}}, 409, "invalid-state")
	h.problem("train.accept", map[string]any{"id": id, "body": map[string]any{"reason": "r", "requested_by": "e"}}, 409, "invalid-state")

	t.Run("branch in flight and urgent conflict fields", func(t *testing.T) {
		v := newTrainHarness(t, &TrainOptions{DefaultDelay: 10 * time.Second})
		v.train.SetHead("main", "T0")
		v.train.SetHead("train/main/a", "A1")
		v.train.SetHead("train/main/u", "U1")
		v.train.SetHead("feature/x", "X1")
		first := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}})
		segA := intValue(t, first.data["segment_id"])
		waitTrainSegmentState(t, v.train, segA, "accepted")

		v.train.SetHead("train/main/a", "A2")
		moved := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}}, 409, "conflict")
		if moved.data["actual_head"] != "A2" || intValue(t, moved.data["branch_in_flight"]) != segA {
			t.Fatalf("moved head conflict = %s, want actual_head A2 and branch_in_flight %d", moved.raw, segA)
		}

		v.train.SetHead("train/main/a", "")
		missing := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}}, 404, "not-found")
		if intValue(t, missing.data["branch_in_flight"]) != segA {
			t.Fatalf("missing branch problem = %s, want branch_in_flight %d", missing.raw, segA)
		}

		v.train.SetHead("main", "")
		ghost := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}}, 404, "not-found")
		if _, present := ghost.data["branch_in_flight"]; present {
			t.Fatalf("missing target problem carries branch_in_flight: %s", ghost.raw)
		}
		v.train.SetHead("main", "T0")

		v.train.SetHead("train/main/a", "A2")
		urgentMoved := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"requested_by": "e", "mode": "urgent", "reason": "fix",
		}}, 409, "conflict")
		if urgentMoved.data["actual_head"] != "A2" || intValue(t, urgentMoved.data["branch_in_flight"]) != segA ||
			urgentMoved.data["next_base"] != "A1" || !reflect.DeepEqual(urgentMoved.data["insert_points"], []any{"T0", "A1"}) {
			t.Fatalf("urgent moved head conflict = %s", urgentMoved.raw)
		}

		v.train.SetHead("train/main/u", "U2")
		urgentOther := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/u", "head": "U1", "base": "T0",
			"requested_by": "e", "mode": "urgent", "reason": "fix",
		}}, 409, "conflict")
		if _, present := urgentOther.data["branch_in_flight"]; present {
			t.Fatalf("urgent conflict on unused branch carries branch_in_flight: %s", urgentOther.raw)
		}
		if urgentOther.data["actual_head"] != "U2" || urgentOther.data["next_base"] != "A1" ||
			!reflect.DeepEqual(urgentOther.data["insert_points"], []any{"T0", "A1"}) {
			t.Fatalf("urgent other branch conflict = %s", urgentOther.raw)
		}

		v.train.SetHead("train/main/u", "U1")
		invalidInsert := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/u", "head": "U1", "base": "NOPE",
			"requested_by": "e", "mode": "urgent", "reason": "fix",
		}}, 409, "conflict")
		if invalidInsert.data["next_base"] != "A1" || !reflect.DeepEqual(invalidInsert.data["insert_points"], []any{"T0", "A1"}) {
			t.Fatalf("invalid insert point problem = %s, want next_base A1 and insert_points [T0 A1]", invalidInsert.raw)
		}

		segX, err := v.train.Seed(TrainSeed{
			Target: "main", Branch: "feature/x", Base: "T0", Head: "X1", RequestedBy: "e", State: "accepted",
		})
		if err != nil {
			t.Fatalf("Seed feature/x: %v", err)
		}
		prefix := v.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "feature/x", "head": "X1", "base": "T0", "requested_by": "e",
		}}, 400, "invalid-argument")
		if intValue(t, prefix.data["branch_in_flight"]) != segX {
			t.Fatalf("prefix rejection problem = %s, want branch_in_flight %d", prefix.raw, segX)
		}
		if _, present := prefix.data["next_base"]; present {
			t.Fatalf("prefix rejection carries next_base: %s", prefix.raw)
		}
	})

	t.Run("scalar path and query arguments", func(t *testing.T) {
		v := newTrainHarness(t, &TrainOptions{Targets: []string{"main", "123"}, DefaultDelay: time.Minute})
		v.train.SetHead("main", "T0")
		v.train.SetHead("123", "T123")
		v.train.SetHead("train/main/a", "A1")

		numericEvents := v.ok("train.events", map[string]any{
			"target": "main", "since": 0, "wait": 0, "limit": 2, "until": 10,
		})
		if len(eventTypes(t, numericEvents.data)) != 0 {
			t.Fatalf("numeric events = %s", numericEvents.raw)
		}
		stringEvents := v.ok("train.events", map[string]any{
			"target": "main", "since": "0", "wait": "0", "limit": "2", "until": "10",
		})
		if len(eventTypes(t, stringEvents.data)) != 0 {
			t.Fatalf("string events = %s", stringEvents.raw)
		}
		boolSince := v.problem("train.events", map[string]any{"target": "main", "since": true}, 400, "invalid-argument")
		if intValue(t, boolSince.data["latest_cursor"]) != 0 {
			t.Fatalf("boolean since problem = %s, want literal text validation", boolSince.raw)
		}
		v.problem("train.events", map[string]any{"target": "main", "since": map[string]any{"x": 1}}, 400, "invalid-argument")

		numericStatus := v.ok("train.status", map[string]any{"target": 123})
		if numericStatus.data["target"] != "123" || numericStatus.data["target_head"] != "T123" {
			t.Fatalf("numeric target status = %s", numericStatus.raw)
		}
		badTarget := v.problem("train.status", map[string]any{"target": 456}, 400, "invalid-argument")
		if badTarget.data["target"] != "456" {
			t.Fatalf("numeric disallowed target problem = %s", badTarget.raw)
		}

		submitted := v.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}})
		segID := intValue(t, submitted.data["segment_id"])
		numericReport := v.ok("train.report", map[string]any{"target": "main", "limit": 2})
		if numericReport.data["target"] != "main" {
			t.Fatalf("numeric report limit = %s", numericReport.raw)
		}
		v.problem("train.retry", map[string]any{"id": 999, "body": map[string]any{"requested_by": "e"}}, 404, "not-found")
		v.problem("train.retry", map[string]any{"id": "999", "body": map[string]any{"requested_by": "e"}}, 404, "not-found")
		v.problem("train.retry", map[string]any{"id": "abc", "body": map[string]any{"requested_by": "e"}}, 400, "invalid-argument")
		v.problem("train.accept", map[string]any{"id": segID, "body": map[string]any{"reason": "r", "requested_by": "e"}}, 409, "invalid-state")
		cancelled := v.ok("train.cancel", map[string]any{"id": strconv.FormatInt(segID, 10), "body": map[string]any{"reason": "r", "requested_by": "e"}})
		if cancelled.data["next_base"] != "T0" || len(sliceValue(t, cancelled.data["voided_segments"])) != 1 {
			t.Fatalf("string id cancel = %s", cancelled.raw)
		}
	})

	t.Run("cancel reason required", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body map[string]any
		}{
			{name: "missing", body: map[string]any{"requested_by": "e"}},
			{name: "empty", body: map[string]any{"reason": "", "requested_by": "e"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v := newTrainHarness(t, &TrainOptions{DefaultDelay: time.Minute})
				v.train.SetHead("main", "T0")
				v.train.SetHead("train/main/a", "A1")
				submitted := v.ok("train.submit", map[string]any{"body": map[string]any{
					"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
				}})
				segID := intValue(t, submitted.data["segment_id"])
				v.problem("train.cancel", map[string]any{"id": segID, "body": tc.body}, 400, "invalid-argument")
				status := v.ok("train.status", map[string]any{"target": "main"})
				if len(sliceValue(t, status.data["segments"])) != 1 {
					t.Fatalf("status after malformed cancel = %s, want segment still open", status.raw)
				}
				cancelled := v.ok("train.cancel", map[string]any{
					"id":   segID,
					"body": map[string]any{"reason": "withdrawn", "requested_by": "e"},
				})
				if len(sliceValue(t, cancelled.data["voided_segments"])) != 1 {
					t.Fatalf("cancel with reason = %s", cancelled.raw)
				}
			})
		}
	})
}

// TestTrainCallbacksAndDefaults checks the default options, the remote-head callback, and the landing callback.
func TestTrainCallbacksAndDefaults(t *testing.T) {
	t.Parallel()
	defaults, err := NewTrain(nil)
	if err != nil {
		t.Fatalf("NewTrain(nil): %v", err)
	}
	defer func() { _ = defaults.Close() }()
	if defaults.opts.DefaultDelay != 2*time.Second {
		t.Fatalf("default delay = %v, want 2s", defaults.opts.DefaultDelay)
	}
	if defaults.opts.DefaultTarget != "main" || !reflect.DeepEqual(defaults.opts.Targets, []string{"main"}) || defaults.opts.Now == nil {
		t.Fatalf("default options = %+v", defaults.opts)
	}
	defaults.mu.Lock()
	outcome := defaults.popOutcomeLocked()
	defaults.mu.Unlock()
	if outcome.Kind != TrainLand {
		t.Fatalf("default outcome = %+v, want TrainLand", outcome)
	}

	t.Run("heads and land callback", func(t *testing.T) {
		var mu sync.Mutex
		heads := map[string]string{"main": "T0", "train/main/a": "A1"}
		landed := make(chan string, 2)
		deleted := make(chan string, 2)
		h := newTrainHarness(t, &TrainOptions{
			DefaultDelay: 15 * time.Millisecond,
			Heads: func() map[string]string {
				mu.Lock()
				defer mu.Unlock()
				return maps.Clone(heads)
			},
			Land: func(branch string) {
				mu.Lock()
				heads["main"] = "A1"
				mu.Unlock()
				landed <- branch
			},
			DeleteBranch: func(branch string) {
				mu.Lock()
				delete(heads, branch)
				mu.Unlock()
				deleted <- branch
			},
		})
		h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"requested_by": "engineer-1",
		}})
		select {
		case branch := <-landed:
			if branch != "train/main/a" {
				t.Fatalf("landed branch = %q", branch)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("land callback was not called")
		}
		waitTrainEvent(t, h.train, "main", "segment_landed", 1)
		select {
		case branch := <-deleted:
			if branch != "train/main/a" {
				t.Fatalf("deleted branch = %q, want train/main/a", branch)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("delete callback was not called")
		}
		mu.Lock()
		_, branchStillThere := heads["train/main/a"]
		mu.Unlock()
		if branchStillThere {
			t.Fatalf("remote segment branch still present after landing")
		}
		select {
		case extra := <-landed:
			t.Fatalf("land callback called twice: %q", extra)
		default:
		}
		status := h.ok("train.status", map[string]any{"target": "main"})
		if status.data["target_head"] != "A1" || status.data["next_base"] != "A1" {
			t.Fatalf("status after callback landing = %s", status.raw)
		}
	})

	t.Run("land callback updates internal heads", func(t *testing.T) {
		landed := make(chan string, 1)
		h := newTrainHarness(t, &TrainOptions{
			DefaultDelay: time.Millisecond,
			Land: func(branch string) {
				landed <- branch
			},
		})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		submitted := h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"requested_by": "engineer-1",
		}})
		id := intValue(t, submitted.data["segment_id"])
		waitTrainSegmentState(t, h.train, id, "landed")
		select {
		case branch := <-landed:
			if branch != "train/main/a" {
				t.Fatalf("land callback branch = %q, want train/main/a", branch)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("land callback was not called")
		}
		status := h.ok("train.status", map[string]any{"target": "main"})
		if status.data["target_head"] != "A1" || status.data["next_base"] != "A1" {
			t.Fatalf("status after land callback = %s, want target_head and next_base A1", status.raw)
		}
		h.train.SetHead("train/main/b", "B1")
		h.problem("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/b", "head": "B1", "base": "T0",
			"requested_by": "engineer-1",
		}}, 409, "conflict")
	})
}

type trainRawCall struct {
	raw []byte
	err error
}

// TestTrainLoggingWait checks long-polling events returns as soon as a matching event arrives.
func TestTrainLoggingWait(t *testing.T) {
	t.Parallel()
	var ticks atomic.Int64
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	h := newTrainHarness(t, &TrainOptions{
		DefaultDelay: 40 * time.Millisecond,
		Now: func() time.Time {
			return base.Add(time.Duration(ticks.Add(1)) * time.Second)
		},
	})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	events := h.ok("train.events", map[string]any{"target": "main"})
	cursor := intValue(t, events.data["next_cursor"])

	done := make(chan trainRawCall, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := h.session.CallTool(ctx, &mcpsdk.CallToolParams{
			Name:      "train.events",
			Arguments: map[string]any{"target": "main", "since": intString(cursor), "wait": "2"},
		})
		if err != nil {
			done <- trainRawCall{err: err}
			return
		}
		var text string
		for _, content := range res.Content {
			if tc, ok := content.(*mcpsdk.TextContent); ok {
				text = tc.Text
				break
			}
		}
		if res.IsError {
			done <- trainRawCall{raw: []byte(text), err: errors.New("tool returned an error")}
			return
		}
		done <- trainRawCall{raw: []byte(text)}
	}()
	time.Sleep(20 * time.Millisecond)
	h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"requested_by": "engineer-1",
	}})
	var result trainRawCall
	select {
	case result = <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("long-poll events did not return after submit")
	}
	if result.err != nil {
		t.Fatalf("long-poll events failed: %v (%s)", result.err, result.raw)
	}
	var data map[string]any
	if err := json.Unmarshal(result.raw, &data); err != nil {
		t.Fatalf("long-poll events JSON: %v", err)
	}
	types := eventTypes(t, data)
	if len(types) == 0 || types[0] != "segment_accepted" {
		t.Fatalf("long-poll events = %v", types)
	}

	var eventsAction, submitAction Action
	for _, action := range h.train.Actions() {
		switch action.Name {
		case "train.events":
			eventsAction = action
		case "train.submit":
			submitAction = action
		}
	}
	if eventsAction.Start.IsZero() || submitAction.Start.IsZero() {
		t.Fatalf("missing recorded actions: events=%+v submit=%+v", eventsAction, submitAction)
	}
	if !eventsAction.Start.Before(submitAction.Start) {
		t.Errorf("events action Start = %v, want before submit Start %v", eventsAction.Start, submitAction.Start)
	}
	if !eventsAction.End.After(submitAction.Start) {
		t.Errorf("events action End = %v, want after submit Start %v", eventsAction.End, submitAction.Start)
	}
	if !eventsAction.End.After(eventsAction.Start) {
		t.Errorf("events action End = %v, want after Start %v", eventsAction.End, eventsAction.Start)
	}
}

// TestTrainActionAgentFromStream checks that a train action gets its agent and
// message number from the matching output-stream tool call.
func TestTrainActionAgentFromStream(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, nil)
	h.train.SetHead("main", "T0")
	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_subagent","message":{"id":"msg_train","role":"assistant","content":[{"type":"tool_use","id":"toolu_status","name":"mcp__merge-train__train_status","input":{"target":"main"}}]}}`), testBaseTime)
	h.ok("train.status", map[string]any{"target": "main"})

	actions := h.train.Actions()
	if len(actions) != 1 {
		t.Fatalf("recorded actions = %d, want 1", len(actions))
	}
	annotated := tr.AnnotateTrainActions(actions)
	if annotated[0].Agent != "toolu_subagent" {
		t.Errorf("Agent = %q, want toolu_subagent", annotated[0].Agent)
	}
	if annotated[0].Message != 1 {
		t.Errorf("Message = %d, want 1", annotated[0].Message)
	}
}

// TestTrainLinearHistory checks that non-linear segment history is refused
// with 409 conflict and no accepted event.
func TestTrainLinearHistory(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var validationErr error
	var checkedBase, checkedHead string
	h := newTrainHarness(t, &TrainOptions{
		DefaultDelay: 15 * time.Millisecond,
		ValidateLinear: func(base, head string) error {
			mu.Lock()
			defer mu.Unlock()
			checkedBase, checkedHead = base, head
			return validationErr
		},
	})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("train/main/fix", "F1")

	assertNoEvents := func() {
		t.Helper()
		events := h.ok("train.events", map[string]any{"target": "main", "since": "0"})
		if len(eventsOf(events.data)) != 0 {
			t.Fatalf("events after refused submit = %s", events.raw)
		}
		status := h.ok("train.status", map[string]any{"target": "main"})
		if len(sliceValue(t, status.data["segments"])) != 0 {
			t.Fatalf("segments after refused submit = %s", status.raw)
		}
	}

	normal := map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
		"tag": "#41", "requested_by": "engineer-1",
	}}
	urgent := map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/fix", "head": "F1", "base": "T0",
		"tag": "#42", "requested_by": "architect-1", "mode": "urgent", "reason": "fix",
	}}

	mu.Lock()
	validationErr = ErrNotDescendant
	mu.Unlock()
	h.problem("train.submit", normal, 409, "conflict")
	if checkedBase != "T0" || checkedHead != "A1" {
		t.Fatalf("validated %s..%s, want T0..A1", checkedBase, checkedHead)
	}
	assertNoEvents()

	urgentConflict := h.problem("train.submit", urgent, 409, "conflict")
	if urgentConflict.data["next_base"] != "T0" || !reflect.DeepEqual(urgentConflict.data["insert_points"], []any{"T0"}) {
		t.Fatalf("urgent linear conflict = %s, want next_base T0 and insert_points [T0]", urgentConflict.raw)
	}
	assertNoEvents()

	mu.Lock()
	validationErr = ErrMergeCommit
	mu.Unlock()
	h.problem("train.submit", normal, 409, "conflict")
	assertNoEvents()

	mu.Lock()
	validationErr = errors.New("cannot read history")
	mu.Unlock()
	generic := h.problem("train.submit", normal, 502, "github-error")
	if generic.data["title"] != "linear validation failed" || generic.data["detail"] != "could not validate linear history" {
		t.Fatalf("generic linear validation problem = %s", generic.raw)
	}
	for _, key := range []string{"next_base", "current_target_head", "insert_points", "actual_head", "branch_in_flight"} {
		if _, present := generic.data[key]; present {
			t.Errorf("generic linear validation problem carries %s: %s", key, generic.raw)
		}
	}
	assertNoEvents()

	mu.Lock()
	validationErr = nil
	mu.Unlock()
	accepted := h.ok("train.submit", normal)
	if accepted.data["state"] != "accepted" {
		t.Fatalf("accepted submit = %s", accepted.raw)
	}
}

// TestTrainBrokenHoldsNormalSegments checks that normal segments neither start
// checking nor land while the target is broken, and land after ClearBroken.
func TestTrainBrokenHoldsNormalSegments(t *testing.T) {
	t.Parallel()
	t.Run("outcome and landing wait", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 30 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		submitted := h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0",
			"requested_by": "engineer-1",
		}})
		id := intValue(t, submitted.data["segment_id"])
		h.train.SetBroken("main", []string{"ci"})

		time.Sleep(80 * time.Millisecond)
		if heads := h.train.snapshotHeads(); heads["main"] != "T0" {
			t.Fatalf("target head while broken = %q, want T0", heads["main"])
		}
		status := h.ok("train.status", map[string]any{"target": "main"})
		segments := sliceValue(t, status.data["segments"])
		if len(segments) != 1 || mapValue(t, segments[0])["state"] != "accepted" {
			t.Fatalf("status while broken = %s, want accepted segment", status.raw)
		}
		events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		for _, ev := range events {
			if ev["type"] == "run_started" || ev["type"] == "segment_landed" {
				t.Fatalf("normal segment ran while broken: %v", events)
			}
		}

		h.train.ClearBroken("main")
		waitTrainEvent(t, h.train, "main", "segment_landed", 1)
		waitTrainSegmentState(t, h.train, id, "landed")
		if heads := h.train.snapshotHeads(); heads["main"] != "A1" {
			t.Fatalf("target head after ClearBroken = %q, want A1", heads["main"])
		}
	})

	t.Run("passed segment landing waits", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		if _, err := h.train.Seed(TrainSeed{
			Target: "main", Branch: "train/main/a", Base: "T0", Head: "A1",
			RequestedBy: "engineer-1", State: "passed",
		}); err != nil {
			t.Fatalf("Seed: %v", err)
		}
		h.train.SetBroken("main", []string{"ci"})
		h.train.tryLandNext("main")
		time.Sleep(30 * time.Millisecond)
		if heads := h.train.snapshotHeads(); heads["main"] != "T0" {
			t.Fatalf("passed segment landed while broken: %v", heads)
		}
		h.train.ClearBroken("main")
		waitTrainEvent(t, h.train, "main", "segment_landed", 1)
	})

	t.Run("passed segments report breakage", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		h.train.SetHead("train/main/b", "B1")
		if _, err := h.train.Seed(TrainSeed{
			Target: "main", Branch: "train/main/a", Base: "T0", Head: "A1",
			RequestedBy: "engineer-1", State: "passed",
		}); err != nil {
			t.Fatalf("Seed first passed: %v", err)
		}
		if _, err := h.train.Seed(TrainSeed{
			Target: "main", Branch: "train/main/b", Base: "A1", Head: "B1",
			RequestedBy: "engineer-2", State: "passed",
		}); err != nil {
			t.Fatalf("Seed second passed: %v", err)
		}
		h.train.SetBroken("main", []string{"ci"})
		status := h.ok("train.status", map[string]any{"target": "main"})
		segments := sliceValue(t, status.data["segments"])
		if len(segments) != 2 {
			t.Fatalf("passed status = %s, want two segments", status.raw)
		}
		for i, entry := range segments {
			seg := mapValue(t, entry)
			if seg["state"] != "passed" || seg["blocked_by"] != "breakage" {
				t.Fatalf("passed segment %d = %v, want state passed and blocked_by breakage", i, seg)
			}
		}
	})

	t.Run("urgent passed segment not blocked by breakage", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/fix", "F1")
		if _, err := h.train.Seed(TrainSeed{
			Target: "main", Branch: "train/main/fix", Base: "T0", Head: "F1",
			Kind: "urgent", Reason: "fix breakage", RequestedBy: "architect-1", State: "passed",
		}); err != nil {
			t.Fatalf("Seed urgent passed: %v", err)
		}
		h.train.SetBroken("main", []string{"ci"})
		status := h.ok("train.status", map[string]any{"target": "main"})
		segments := sliceValue(t, status.data["segments"])
		if len(segments) != 1 || mapValue(t, segments[0])["blocked_by"] != "none" {
			t.Fatalf("urgent passed status = %s, want blocked_by none", status.raw)
		}
	})
}

// TestTrainUrgentMiddleInsert checks an urgent insert after an earlier open
// segment voids only later segments and reports the insertion position.
func TestTrainUrgentMiddleInsert(t *testing.T) {
	t.Parallel()
	h := newTrainHarness(t, &TrainOptions{DefaultDelay: 10 * time.Second})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.SetHead("train/main/b", "B1")
	h.train.SetHead("train/main/fix", "F1")
	first := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
	}})
	segA := intValue(t, first.data["segment_id"])
	second := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/b", "head": "B1", "base": "A1", "requested_by": "e",
	}})
	segB := intValue(t, second.data["segment_id"])
	urgent := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/fix", "head": "F1", "base": "A1",
		"requested_by": "architect-1", "mode": "urgent", "reason": "repair",
	}})
	urgentID := intValue(t, urgent.data["segment_id"])
	voided := sliceValue(t, urgent.data["voided_segments"])
	if len(voided) != 1 || intValue(t, voided[0]) != segB || intValue(t, urgent.data["position"]) != 2 {
		t.Fatalf("urgent middle insert = %s, want position 2 and voided [%d]", urgent.raw, segB)
	}
	status := h.ok("train.status", map[string]any{"target": "main"})
	segments := sliceValue(t, status.data["segments"])
	if len(segments) != 2 || intValue(t, mapValue(t, segments[0])["segment_id"]) != segA ||
		intValue(t, mapValue(t, segments[1])["segment_id"]) != urgentID || status.data["next_base"] != "F1" {
		t.Fatalf("status after middle insert = %s", status.raw)
	}
	events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	foundVoid := false
	for _, ev := range events {
		if ev["type"] == "segment_voided" && intValue(t, ev["segment_id"]) == segB {
			foundVoid = true
			if ev["reason"] != "urgent_insert" || ev["next_base"] != "F1" {
				t.Fatalf("urgent middle void event = %v", ev)
			}
		}
	}
	if !foundVoid {
		t.Fatalf("missing urgent insert void event in %v", events)
	}
	report := h.ok("train.report", map[string]any{"target": "main"})
	if intValue(t, report.data["urgent_inserts"]) != 1 || len(sliceValue(t, report.data["voided"])) != 1 {
		t.Fatalf("report after urgent middle insert = %s", report.raw)
	}
}

// TestTrainBreakageFields checks last_passed and fixed_by on breakage events.
func TestTrainBreakageFields(t *testing.T) {
	t.Parallel()
	t.Run("head transition saved as last passed", func(t *testing.T) {
		h := newTrainHarness(t, nil)
		h.train.SetHead("main", "P")
		h.train.SetHead("main", "B")
		h.train.SetBroken("main", []string{"ci"})
		status := h.ok("train.status", map[string]any{"target": "main"})
		broken := mapValue(t, status.data["broken"])
		if broken["last_passed"] != "P" {
			t.Fatalf("broken last_passed = %v, want P", broken["last_passed"])
		}
		events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		if len(events) != 1 || events[0]["type"] != "target_breakage_opened" || events[0]["last_passed"] != "P" {
			t.Fatalf("breakage opened event = %v, want last_passed P", events)
		}
	})

	t.Run("no landing after breakage leaves fixed_by empty", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/a", "A1")
		h.train.Queue(TrainOutcome{Kind: TrainLand})
		h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
		}})
		waitTrainEvent(t, h.train, "main", "segment_landed", 1)
		h.train.SetBroken("main", []string{"ci"})
		status := h.ok("train.status", map[string]any{"target": "main"})
		broken := mapValue(t, status.data["broken"])
		if broken["last_passed"] != "T0" {
			t.Fatalf("broken last_passed = %v, want T0", broken["last_passed"])
		}
		h.train.ClearBroken("main")
		events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		var opened, closed map[string]any
		for _, ev := range events {
			switch ev["type"] {
			case "target_breakage_opened":
				opened = ev
			case "target_breakage_closed":
				closed = ev
			}
		}
		if opened == nil || opened["last_passed"] != "T0" || opened["since"] == "" || len(sliceValue(t, opened["failing"])) != 1 {
			t.Fatalf("target_breakage_opened = %v", opened)
		}
		if closed == nil || closed["since"] != opened["since"] || closed["closed_at"] == "" {
			t.Fatalf("target_breakage_closed = %v", closed)
		}
		fixedBy := mapValue(t, closed["fixed_by"])
		if intValue(t, fixedBy["segment_id"]) != 0 || fixedBy["head"] != "" {
			t.Fatalf("target_breakage_closed fixed_by = %v, want empty", fixedBy)
		}
		report := h.ok("train.report", map[string]any{"target": "main"})
		breakages := sliceValue(t, report.data["breakages"])
		if len(breakages) != 1 {
			t.Fatalf("report breakages = %v", breakages)
		}
		entry := mapValue(t, breakages[0])
		if entry["since"] != opened["since"] || entry["closed_at"] == nil || len(sliceValue(t, entry["failing"])) != 1 {
			t.Fatalf("report breakage entry = %v", entry)
		}
	})

	t.Run("urgent landing fills fixed_by", func(t *testing.T) {
		h := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
		h.train.SetHead("main", "T0")
		h.train.SetHead("train/main/fix", "F1")
		h.train.SetBroken("main", []string{"ci"})
		urgent := h.ok("train.submit", map[string]any{"body": map[string]any{
			"target": "main", "branch": "train/main/fix", "head": "F1", "base": "T0",
			"requested_by": "architect-1", "mode": "urgent", "reason": "repair",
		}})
		urgentID := intValue(t, urgent.data["segment_id"])
		waitTrainEvent(t, h.train, "main", "segment_landed", 1)
		h.train.ClearBroken("main")
		events := eventsOf(h.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
		var closed map[string]any
		for _, ev := range events {
			if ev["type"] == "target_breakage_closed" {
				closed = ev
			}
		}
		if closed == nil {
			t.Fatalf("missing target_breakage_closed in %v", events)
		}
		fixedBy := mapValue(t, closed["fixed_by"])
		if intValue(t, fixedBy["segment_id"]) != urgentID || fixedBy["head"] != "F1" {
			t.Fatalf("target_breakage_closed fixed_by = %v, want segment %d head F1", fixedBy, urgentID)
		}
		report := h.ok("train.report", map[string]any{"target": "main"})
		breakages := sliceValue(t, report.data["breakages"])
		if len(breakages) != 1 || mapValue(t, breakages[0])["closed_at"] == nil {
			t.Fatalf("report breakages after urgent fix = %v", breakages)
		}
	})
}

// TestTrainVoidReasons checks that every void path accepts only the enum
// values in the report output schema and rejects other reasons.
func TestTrainVoidReasons(t *testing.T) {
	t.Parallel()
	reasons := []string{"cancelled", "superseded", "timeout", "target_changed", "urgent_insert", "branch_changed", "target_missing"}
	seeded := newTrainHarness(t, nil)
	seeded.train.SetHead("main", "T0")
	for i, reason := range reasons {
		id, err := seeded.train.Seed(TrainSeed{
			Target: "main", Branch: "train/main/s" + strconv.Itoa(i), Base: "T0", Head: "H" + strconv.Itoa(i),
			State: "voided", Reason: reason, ReasonDetail: "detail",
		})
		if err != nil {
			t.Fatalf("Seed voided %q: %v", reason, err)
		}
		if id == 0 {
			t.Fatalf("Seed voided %q returned zero id", reason)
		}
	}
	seededReport := seeded.ok("train.report", map[string]any{"target": "main"})
	seededVoided := sliceValue(t, seededReport.data["voided"])
	if len(seededVoided) != len(reasons) {
		t.Fatalf("seeded report voided = %v, want %d entries", seededVoided, len(reasons))
	}
	seen := map[string]bool{}
	for _, raw := range seededVoided {
		entry := mapValue(t, raw)
		seen[entry["reason"].(string)] = true
	}
	for _, reason := range reasons {
		if !seen[reason] {
			t.Errorf("seeded report lacks reason %q", reason)
		}
	}
	if _, err := seeded.train.Seed(TrainSeed{
		Target: "main", Branch: "train/main/bad", Base: "T0", Head: "BAD",
		State: "voided", Reason: "content failure",
	}); err == nil {
		t.Fatal("Seed accepted an invalid void reason")
	}

	queued := newTrainHarness(t, &TrainOptions{DefaultDelay: 15 * time.Millisecond})
	queued.train.SetHead("main", "T0")
	queued.train.SetHead("train/main/a", "A1")
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Queue accepted an invalid void reason")
			}
		}()
		queued.train.Queue(TrainOutcome{Kind: TrainVoid, Reason: "content failure"})
	}()
	queued.train.Queue(TrainOutcome{Kind: TrainVoid, Reason: "branch_changed", ReasonDetail: "detail"})
	queued.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "e",
	}})
	waitTrainEvent(t, queued.train, "main", "segment_voided", 1)
	queuedReport := queued.ok("train.report", map[string]any{"target": "main"})
	queuedVoided := sliceValue(t, queuedReport.data["voided"])
	if len(queuedVoided) != 1 || mapValue(t, queuedVoided[0])["reason"] != "branch_changed" {
		t.Fatalf("queued report voided = %v, want branch_changed", queuedVoided)
	}
	queuedEvents := eventsOf(queued.ok("train.events", map[string]any{"target": "main", "since": "0"}).data)
	foundVoidEvent := false
	for _, ev := range queuedEvents {
		if ev["type"] == "segment_voided" && ev["reason"] == "branch_changed" {
			foundVoidEvent = true
		}
	}
	if !foundVoidEvent {
		t.Fatalf("queued void event missing branch_changed in %v", queuedEvents)
	}

	segment := newTrainHarness(t, nil)
	segment.train.SetHead("main", "T0")
	id, err := segment.train.Seed(TrainSeed{
		Target: "main", Branch: "train/main/a", Base: "T0", Head: "A1", State: "checking",
	})
	if err != nil {
		t.Fatalf("Seed checking: %v", err)
	}
	if voidErr := segment.train.VoidSegment(id, "target_changed", "moved", "system"); voidErr != nil {
		t.Fatalf("VoidSegment valid reason: %v", voidErr)
	}
	segmentReport := segment.ok("train.report", map[string]any{"target": "main"})
	segmentVoided := sliceValue(t, segmentReport.data["voided"])
	if len(segmentVoided) != 1 || mapValue(t, segmentVoided[0])["reason"] != "target_changed" {
		t.Fatalf("VoidSegment report voided = %v, want target_changed", segmentVoided)
	}
	id2, err := segment.train.Seed(TrainSeed{
		Target: "main", Branch: "train/main/b", Base: "T0", Head: "B1", State: "checking",
	})
	if err != nil {
		t.Fatalf("Seed checking second: %v", err)
	}
	if err := segment.train.VoidSegment(id2, "content failure", "bad", "system"); err == nil {
		t.Fatal("VoidSegment accepted an invalid reason")
	}
}

// TestTrainAcceptFrozenClock checks that accepting a failed segment lands it
// even when the configured clock never advances.
func TestTrainAcceptFrozenClock(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	h := newTrainHarness(t, &TrainOptions{
		DefaultDelay: 60 * time.Millisecond,
		Now:          func() time.Time { return fixed },
	})
	h.train.SetHead("main", "T0")
	h.train.SetHead("train/main/a", "A1")
	h.train.Queue(TrainOutcome{Kind: TrainFail, FailedTests: []string{"TestFlaky"}})
	submitted := h.ok("train.submit", map[string]any{"body": map[string]any{
		"target": "main", "branch": "train/main/a", "head": "A1", "base": "T0", "requested_by": "engineer-1",
	}})
	segID := intValue(t, submitted.data["segment_id"])
	waitTrainEvent(t, h.train, "main", "segment_failed", 1)
	accepted := h.ok("train.accept", map[string]any{
		"id":   segID,
		"body": map[string]any{"reason": "known flaky", "requested_by": "engineer-1"},
	})
	if accepted.data["state"] != "passed" {
		t.Fatalf("accept response = %s", accepted.raw)
	}
	waitTrainEvent(t, h.train, "main", "segment_landed", 1)
	status := h.ok("train.status", map[string]any{"target": "main"})
	if status.data["target_head"] != "A1" || len(sliceValue(t, status.data["segments"])) != 0 {
		t.Fatalf("status after frozen clock accept = %s", status.raw)
	}
	report := h.ok("train.report", map[string]any{"target": "main"})
	landed := sliceValue(t, report.data["landed"])
	if len(landed) != 1 || intValue(t, mapValue(t, landed[0])["segment_id"]) != segID {
		t.Fatalf("report landed after frozen clock accept = %v", landed)
	}
}
