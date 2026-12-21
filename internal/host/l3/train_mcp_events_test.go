// Event-stream lifecycle coverage for the train MCP subscription surface,
// including cursor replay, concurrent submission, filtering and isolation.

package l3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

func TestMCPEventStreamProtocolHeadersAndRefusals(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	openedBefore := trainMCPLogCount(t, f, "INFO", trainMCPOpenedLog)

	baseHeaders := func() map[string]string {
		return map[string]string{
			"Content-Type":         "application/json",
			"Accept":               "application/json, text/event-stream",
			"Mcp-Protocol-Version": trainMCPProtocolVersion,
			"Mcp-Method":           "events/stream",
			"Mcp-Name":             trainMCPEventName,
		}
	}
	modernBody := trainMCPRawStreamBody(t, project, "main", trainMCPProtocolVersion)
	oldBody := trainMCPRawStreamBody(t, project, "main", "2025-11-25")
	missingName := baseHeaders()
	delete(missingName, "Mcp-Name")
	missingMethod := baseHeaders()
	delete(missingMethod, "Mcp-Method")
	mismatchHeaders := baseHeaders()
	oldHeaders := baseHeaders()
	oldHeaders["Mcp-Protocol-Version"] = "2025-11-25"

	cases := []struct {
		name       string
		headers    map[string]string
		body       []byte
		wantStatus int
		wantCode   int64
	}{
		{name: "missing Mcp-Name", headers: missingName, body: modernBody, wantStatus: http.StatusBadRequest, wantCode: trainMCPHeaderMismatchCode},
		{name: "missing Mcp-Method", headers: missingMethod, body: modernBody, wantStatus: http.StatusBadRequest, wantCode: trainMCPHeaderMismatchCode},
		{name: "header and meta version mismatch", headers: mismatchHeaders, body: oldBody, wantStatus: http.StatusBadRequest, wantCode: trainMCPHeaderMismatchCode},
		{name: "old protocol header with modern meta mismatch", headers: oldHeaders, body: modernBody, wantStatus: http.StatusBadRequest, wantCode: trainMCPHeaderMismatchCode},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			status, headers, body := trainMCPRawPost(t, f, testCase.headers, testCase.body)
			if contentType := headers.Get("Content-Type"); strings.HasPrefix(contentType, "text/event-stream") {
				t.Errorf("Content-Type = %q, want JSON refusal", contentType)
			}
			if bytes.Contains(body, []byte("data:")) {
				t.Errorf("refusal carries SSE bytes: %s", body)
			}
			if status != testCase.wantStatus {
				t.Errorf("status = %d, want %d; body=%s", status, testCase.wantStatus, body)
			}
			var envelope struct {
				JSONRPC string `json:"jsonrpc"`
				Error   *struct {
					Code    int64  `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				t.Fatalf("decoding refusal %s: %v", body, err)
			}
			if envelope.JSONRPC != "2.0" || envelope.Error == nil {
				t.Fatalf("refusal = %s, want JSON-RPC error", body)
			}
			if envelope.Error.Code != testCase.wantCode {
				t.Errorf("JSON-RPC error code = %d, want %d (message %q)", envelope.Error.Code, testCase.wantCode, envelope.Error.Message)
			}
			if strings.TrimSpace(envelope.Error.Message) == "" {
				t.Error("JSON-RPC error message is empty")
			}
		})
	}
	t.Run("consistent old protocol", func(t *testing.T) {
		status, headers, body := trainMCPRawPostTimeout(t, f, oldHeaders, oldBody, trainMCPWriteFailureBound)
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d; body=%s", status, http.StatusBadRequest, body)
		}
		if contentType := headers.Get("Content-Type"); strings.HasPrefix(contentType, "text/event-stream") {
			t.Fatalf("Content-Type = %q, want not text/event-stream", contentType)
		}
		if bytes.Contains(body, []byte("data:")) {
			t.Fatalf("refusal carries SSE bytes: %s", body)
		}
	})
	if got := trainMCPLogCount(t, f, "INFO", trainMCPOpenedLog); got != openedBefore {
		t.Errorf("opened subscription log count = %d, want %d after refused requests", got, openedBefore)
	}
}

// TestMCPEventStreamActiveAndEventCursor checks a subscription starts at its
// active baseline and delivers later events in train.events order with UTC
// timestamps and matching payloads.
func TestMCPEventStreamActiveAndEventCursor(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	trainMCPPause(t, f, project, "main", "before-subscription")
	baseline := f.Status(project, "main").Cursor
	if baseline <= 0 {
		t.Fatalf("baseline cursor = %d, want positive", baseline)
	}

	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, strconv.FormatInt(baseline, 10), false)

	trainMCPResume(t, f, project, "main", "after-ready-1")
	trainMCPPause(t, f, project, "main", "after-ready-2")
	trainMCPResume(t, f, project, "main", "after-ready-3")
	latest := f.Status(project, "main").Cursor
	page := trainMCPEventsPage(t, f, project, "main", baseline, latest, 100)
	if len(page.Events) != 3 || page.HasMore {
		t.Fatalf("events after active = %d (has_more=%v), want 3", len(page.Events), page.HasMore)
	}
	wantTypes := []string{"target_resumed", "target_paused", "target_resumed"}
	var delivered []train.Event
	for i, raw := range page.Events {
		frame := trainMCPNextEvent(t, stream)
		event := trainMCPFrameMatchesRaw(t, frame, raw, active.SubscriptionID, fmt.Sprintf("live event %d", i))
		if event.Type != wantTypes[i] {
			t.Errorf("live event %d type = %q, want %q", i, event.Type, wantTypes[i])
		}
		if event.ID <= baseline {
			t.Errorf("live event %d id = %d, want after baseline %d", i, event.ID, baseline)
		}
		delivered = append(delivered, event)
	}
	if len(delivered) != len(wantTypes) {
		t.Fatalf("delivered events = %d, want %d", len(delivered), len(wantTypes))
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing event stream: %v", err)
	}
}

// TestMCPEventStreamConcurrentSubmitArrivesOnce checks four concurrent
// submissions deliver one segment_accepted event in train.events order and
// three apperr conflict refusals, and an idempotent repeat adds no event.
func TestMCPEventStreamConcurrentSubmitArrivesOnce(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	base := wi436RemoteHead(t, f, project, "main")

	type branchSpec struct {
		branch string
		head   string
	}
	branches := make([]branchSpec, 4)
	for i := range branches {
		branch := fmt.Sprintf("train/main/events-race-%d", i)
		head := wi436CreateBranch(t, f, project, base, branch, map[string]string{
			fmt.Sprintf("events-race/%d.txt", i): fmt.Sprintf("race %d\n", i),
		})
		branches[i] = branchSpec{branch: branch, head: head}
	}
	trainMCPStartProject(t, f, project, "main")
	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, "0", false)

	type submitResult struct {
		branch string
		head   string
		res    trainFixtureResponse
		err    error
	}
	start := make(chan struct{})
	results := make(chan submitResult, len(branches))
	submitPath := trainFixtureProjectPath("/api/v1/trains/submit", project)
	for _, spec := range branches {
		go func(spec branchSpec) {
			<-start
			res, err := f.DoRequest(http.MethodPost, submitPath, nil, map[string]any{
				"target":       "main",
				"branch":       spec.branch,
				"head":         spec.head,
				"base":         base,
				"tag":          spec.branch,
				"requested_by": trainMCPRequestedBy,
			})
			results <- submitResult{branch: spec.branch, head: spec.head, res: res, err: err}
		}(spec)
	}
	close(start)

	collected := make([]submitResult, 0, len(branches))
	for range branches {
		result := <-results
		if result.err != nil {
			t.Fatalf("concurrent submit %s: %v", result.branch, result.err)
		}
		if result.res.Status != http.StatusOK && result.res.Status != http.StatusConflict {
			t.Fatalf("concurrent submit %s status = %d, want 200 or 409; body=%s", result.branch, result.res.Status, result.res.Body)
		}
		collected = append(collected, result)
	}

	var winner train.SubmitResponse
	var winnerBranch, winnerHead string
	winners, losers := 0, 0
	for _, result := range collected {
		if result.res.Status != http.StatusOK {
			continue
		}
		winners++
		if winners > 1 {
			t.Fatalf("concurrent submits returned more than one 200 response; extra branch %s body=%s", result.branch, result.res.Body)
		}
		if err := json.Unmarshal(result.res.Body, &winner); err != nil {
			t.Fatalf("decoding winning submit response %s: %v", result.res.Body, err)
		}
		winnerBranch, winnerHead = result.branch, result.head
	}
	if winners != 1 {
		t.Fatalf("concurrent submits: winners=%d, want 1 of %d", winners, len(branches))
	}
	for _, result := range collected {
		if result.res.Status != http.StatusConflict {
			continue
		}
		losers++
		doc := wi436RequireProblemDocument(t, result.res, apperr.Conflict)
		if doc.Title != "base is stale" || doc.Detail != "base must equal next_base" {
			t.Errorf("conflict problem = %+v, want base is stale", doc)
		}
		if got := doc.Ext["next_base"]; got != winnerHead {
			t.Errorf("conflict next_base = %v, want winner head %s", got, winnerHead)
		}
		if got := doc.Ext["current_target_head"]; got != base {
			t.Errorf("conflict current_target_head = %v, want %s", got, base)
		}
	}
	if losers != len(branches)-1 {
		t.Fatalf("concurrent submits: losers=%d, want %d", losers, len(branches)-1)
	}
	if winner.State != "accepted" || winner.SegmentID == 0 || winner.Position != 1 {
		t.Fatalf("winning submit response = %+v, want accepted position 1", winner)
	}

	duplicate := trainMCPSubmit(t, f, project, map[string]any{
		"target":       "main",
		"branch":       winnerBranch,
		"head":         winnerHead,
		"base":         base,
		"tag":          winnerBranch,
		"requested_by": trainMCPRequestedBy,
	})
	if duplicate.SegmentID != winner.SegmentID || duplicate.Position != winner.Position {
		t.Fatalf("idempotent duplicate submit = %+v, want segment %d position %d", duplicate, winner.SegmentID, winner.Position)
	}
	if duplicate.State != winner.State && duplicate.State != "checking" {
		t.Fatalf("idempotent duplicate submit state = %q, want %q or checking", duplicate.State, winner.State)
	}

	trainMCPPause(t, f, project, "main", "after-concurrent-submits")
	sentinel := f.Status(project, "main").Cursor
	page := trainMCPEventsPage(t, f, project, "main", 0, sentinel, 100)
	if len(page.Events) != 2 {
		t.Fatalf("train.events after concurrent submits = %d events, want 2", len(page.Events))
	}
	acceptedEvent, acceptedRaw := trainMCPDecodeRawEvent(t, page.Events[0]), page.Events[0]
	pauseEvent, pauseRaw := trainMCPDecodeRawEvent(t, page.Events[1]), page.Events[1]
	if acceptedEvent.Type != "segment_accepted" || pauseEvent.Type != "target_paused" {
		t.Fatalf("event types = %q, %q, want segment_accepted, target_paused", acceptedEvent.Type, pauseEvent.Type)
	}
	if acceptedEvent.ID != winner.Cursor || acceptedEvent.SegmentID != winner.SegmentID {
		t.Errorf("accepted event = %+v, want id %d segment %d", acceptedEvent, winner.Cursor, winner.SegmentID)
	}
	if acceptedEvent.Branch != winnerBranch || acceptedEvent.Head != winnerHead {
		t.Errorf("accepted event branch/head = %q/%q, want %q/%q", acceptedEvent.Branch, acceptedEvent.Head, winnerBranch, winnerHead)
	}
	if pauseEvent.ID != sentinel || pauseEvent.ID <= acceptedEvent.ID {
		t.Errorf("target_paused id = %d, want sentinel %d after accepted %d", pauseEvent.ID, sentinel, acceptedEvent.ID)
	}

	frames := trainMCPReadUntilEventID(t, stream, strconv.FormatInt(sentinel, 10), active.SubscriptionID)
	if len(frames) != 2 {
		t.Fatalf("subscription delivered %d events, want 2", len(frames))
	}
	trainMCPFrameMatchesRaw(t, frames[0], acceptedRaw, active.SubscriptionID, "concurrent submit winner")
	trainMCPFrameMatchesRaw(t, frames[1], pauseRaw, active.SubscriptionID, "concurrent submit sentinel")
	if got := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_segments WHERE target = ? AND state NOT IN ('landed', 'voided')", "main"); got != 1 {
		t.Fatalf("open main segments = %d, want 1", got)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing concurrent submit stream: %v", err)
	}
}

// TestMCPEventStreamAutoRegisterDeletionAndIsolation checks Guard registration
// before active, per-target and per-project subscriber isolation, client close
// leaving other subscribers intact, and deletion ending a subscription with
// target_missing, terminated -32023 and a complete result.
func TestMCPEventStreamAutoRegisterDeletionAndIsolation(t *testing.T) {
	const (
		project = "example/project"
		other   = "example/other"
		integ   = "integ/release-1"
	)
	f := newTrainFixture(t,
		withTrainWritable(project, other),
		withTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "integ/*"}
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	base := wi436RemoteHead(t, f, project, "main")
	integHead := wi436CreateBranch(t, f, project, base, integ, map[string]string{"events/integ.txt": "integ\n"})
	trainMCPStartProject(t, f, project, "main")
	f.Register(other, "main")
	f.Status(other, "main")

	if _, _, _, _, found := trainMCPTargetRow(t, f, integ); found {
		t.Fatalf("target %s row exists before subscription", integ)
	}
	session := trainMCPConnect(t, f)
	requestsBefore := len(f.GitHub().Requests())
	integStream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, integ))
	integActive := trainMCPExpectActive(t, integStream, "0", false)
	newRequests := f.GitHub().Requests()[requestsBefore:]
	if len(newRequests) == 0 {
		t.Fatal("opening subscription for a new target made no FakeGitHub requests")
	}
	headReads := 0
	for _, request := range newRequests {
		if request.Method != http.MethodGet {
			t.Errorf("new target subscription made non-GET GitHub request %s %s", request.Method, request.Path)
		}
		if strings.Contains(request.Path, "/git/ref/heads/"+integ) {
			headReads++
		}
	}
	if headReads == 0 {
		t.Fatalf("new target subscription made no branch head read for %s: %+v", integ, newRequests)
	}
	head, nextBase, lastLanded, valid, found := trainMCPTargetRow(t, f, integ)
	if !found || !valid || head != integHead || nextBase != integHead || lastLanded != integHead {
		t.Errorf("integ target row = head %q next %q landed %q valid=%t found=%t, want all %q valid",
			head, nextBase, lastLanded, valid, found, integHead)
	}

	mainStreamOne := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	mainActiveOne := trainMCPExpectActive(t, mainStreamOne, "0", false)
	mainStreamTwo := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	mainActiveTwo := trainMCPExpectActive(t, mainStreamTwo, "0", false)
	if mainActiveOne.SubscriptionID == mainActiveTwo.SubscriptionID {
		t.Fatalf("two subscriptions share subscription id %q", mainActiveOne.SubscriptionID)
	}
	otherStream := trainMCPOpenStream(t, session, trainMCPStreamOptions(other, "main"))
	otherActive := trainMCPExpectActive(t, otherStream, "0", false)

	// Interleave all targets so a scope leak shows up between a subscriber's
	// own first and last events.
	trainMCPPause(t, f, project, integ, "integ-pause")
	trainMCPPause(t, f, other, "main", "other-pause")
	trainMCPPause(t, f, project, "main", "main-pause")
	trainMCPResume(t, f, project, integ, "integ-resume")
	trainMCPResume(t, f, other, "main", "other-resume")
	trainMCPResume(t, f, project, "main", "main-resume")

	mainCursor := f.Status(project, "main").Cursor
	integCursor := f.Status(project, integ).Cursor
	otherCursor := f.Status(other, "main").Cursor
	if mainCursor == 0 || integCursor == 0 || otherCursor == 0 {
		t.Fatalf("cursors main=%d integ=%d other=%d, want positive", mainCursor, integCursor, otherCursor)
	}
	mainPage := trainMCPEventsPage(t, f, project, "main", 0, mainCursor, 100)
	integPage := trainMCPEventsPage(t, f, project, integ, 0, integCursor, 100)
	otherPage := trainMCPEventsPage(t, f, other, "main", 0, otherCursor, 100)
	if len(mainPage.Events) != 2 || len(integPage.Events) != 2 || len(otherPage.Events) != 2 {
		t.Fatalf("scoped event counts main=%d integ=%d other=%d, want 2 each",
			len(mainPage.Events), len(integPage.Events), len(otherPage.Events))
	}
	mainOneFrames := trainMCPReadUntilEventID(t, mainStreamOne, strconv.FormatInt(mainCursor, 10), mainActiveOne.SubscriptionID)
	mainTwoFrames := trainMCPReadUntilEventID(t, mainStreamTwo, strconv.FormatInt(mainCursor, 10), mainActiveTwo.SubscriptionID)
	integFrames := trainMCPReadUntilEventID(t, integStream, strconv.FormatInt(integCursor, 10), integActive.SubscriptionID)
	otherFrames := trainMCPReadUntilEventID(t, otherStream, strconv.FormatInt(otherCursor, 10), otherActive.SubscriptionID)

	assertFrames := func(label string, frames []testkit.EventFrame, rawEvents []json.RawMessage, subscriptionID, wantTarget string, wantTypes []string) {
		t.Helper()
		if len(frames) != len(rawEvents) {
			t.Fatalf("%s delivered %d events, want %d", label, len(frames), len(rawEvents))
		}
		for i, raw := range rawEvents {
			event := trainMCPFrameMatchesRaw(t, frames[i], raw, subscriptionID, fmt.Sprintf("%s event %d", label, i))
			if event.Target != wantTarget {
				t.Errorf("%s event %d target = %q, want %q", label, i, event.Target, wantTarget)
			}
			if event.Type != wantTypes[i] {
				t.Errorf("%s event %d type = %q, want %q", label, i, event.Type, wantTypes[i])
			}
		}
	}
	assertFrames("main subscriber one", mainOneFrames, mainPage.Events, mainActiveOne.SubscriptionID, "main", []string{"target_paused", "target_resumed"})
	assertFrames("main subscriber two", mainTwoFrames, mainPage.Events, mainActiveTwo.SubscriptionID, "main", []string{"target_paused", "target_resumed"})
	assertFrames("integ subscriber", integFrames, integPage.Events, integActive.SubscriptionID, integ, []string{"target_paused", "target_resumed"})
	assertFrames("other subscriber", otherFrames, otherPage.Events, otherActive.SubscriptionID, "main", []string{"target_paused", "target_resumed"})

	if err := mainStreamOne.Close(); err != nil {
		t.Fatalf("closing first main subscription: %v", err)
	}
	if _, err := trainMCPNextResult(t, mainStreamOne); !errors.Is(err, testkit.ErrEventStreamClosed) {
		t.Fatalf("Next after closing first main subscription = %v, want ErrEventStreamClosed", err)
	}
	trainMCPPause(t, f, project, "main", "main-after-close")
	afterCloseCursor := f.Status(project, "main").Cursor
	afterCloseFrames := trainMCPReadUntilEventID(t, mainStreamTwo, strconv.FormatInt(afterCloseCursor, 10), mainActiveTwo.SubscriptionID)
	afterClosePage := trainMCPEventsPage(t, f, project, "main", afterCloseCursor-1, afterCloseCursor, 100)
	if len(afterCloseFrames) != 1 || len(afterClosePage.Events) != 1 {
		t.Fatalf("remaining main subscriber events = %d, train.events = %d, want 1", len(afterCloseFrames), len(afterClosePage.Events))
	}
	afterCloseEvent := trainMCPFrameMatchesRaw(t, afterCloseFrames[0], afterClosePage.Events[0], mainActiveTwo.SubscriptionID, "main after close")
	if afterCloseEvent.Type != "target_paused" || afterCloseEvent.Target != "main" {
		t.Fatalf("remaining main subscriber after close = %+v, want target_paused on main", afterCloseEvent)
	}

	if err := f.Repo(project).DeleteRemoteRef(integ); err != nil {
		t.Fatalf("deleting remote %s: %v", integ, err)
	}
	syncRes := wi436SyncResult(f, project, integ)
	wi436RequireProblemDocument(t, syncRes, apperr.NotFound)
	f.WaitTrainIdle()

	missingFrame := trainMCPNextEvent(t, integStream)
	if missingFrame.SubscriptionID != integActive.SubscriptionID {
		t.Errorf("target_missing subscription id = %q, want %q", missingFrame.SubscriptionID, integActive.SubscriptionID)
	}
	missing := trainMCPDecodeEventMap(t, missingFrame.Event.Data, "target_missing")
	if missing["type"] != "target_missing" {
		t.Errorf("target_missing type = %v, want target_missing", missing["type"])
	}
	if missing["last_head"] != integHead {
		t.Errorf("target_missing last_head = %v, want %q", missing["last_head"], integHead)
	}
	if voided, ok := missing["voided_segments"].([]any); !ok || len(voided) != 0 {
		t.Errorf("target_missing voided_segments = %v, want empty array", missing["voided_segments"])
	}
	terminated := trainMCPNextNonHeartbeat(t, integStream)
	if terminated.Kind != testkit.EventFrameTerminated || terminated.Error == nil {
		t.Fatalf("frame after target_missing = %+v, want terminated frame", terminated)
	}
	if terminated.SubscriptionID != integActive.SubscriptionID {
		t.Errorf("terminated subscription id = %q, want %q", terminated.SubscriptionID, integActive.SubscriptionID)
	}
	if terminated.Error.Code != trainMCPNotFoundCode {
		t.Errorf("terminated error code = %d, want %d", terminated.Error.Code, trainMCPNotFoundCode)
	}
	result := trainMCPNextNonHeartbeat(t, integStream)
	if result.Kind != testkit.EventFrameResult || result.Result == nil {
		t.Fatalf("frame after terminated = %+v, want final result", result)
	}
	if result.Result.ResultType != "complete" {
		t.Errorf("final result type = %q, want complete", result.Result.ResultType)
	}
	trainMCPExpectEOF(t, integStream)

	head, _, _, valid, found = trainMCPTargetRow(t, f, integ)
	if !found || valid || head != integHead {
		t.Fatalf("invalid target row = found=%t valid=%t head=%q, want found invalid at %q", found, valid, head, integHead)
	}
	trainMCPOpenRefusal(t, session, trainMCPStreamOptions(project, integ), http.StatusOK, trainMCPForbiddenCode)

	trainMCPResume(t, f, project, "main", "main-after-delete")
	finalCursor := f.Status(project, "main").Cursor
	finalFrames := trainMCPReadUntilEventID(t, mainStreamTwo, strconv.FormatInt(finalCursor, 10), mainActiveTwo.SubscriptionID)
	finalPage := trainMCPEventsPage(t, f, project, "main", finalCursor-1, finalCursor, 100)
	if len(finalFrames) != 1 || len(finalPage.Events) != 1 {
		t.Fatalf("main after integ deletion events = %d, train.events = %d, want 1", len(finalFrames), len(finalPage.Events))
	}
	finalEvent := trainMCPFrameMatchesRaw(t, finalFrames[0], finalPage.Events[0], mainActiveTwo.SubscriptionID, "main after integ deletion")
	if finalEvent.Type != "target_resumed" || finalEvent.Target != "main" {
		t.Fatalf("main subscriber after integ deletion = %+v, want target_resumed on main", finalEvent)
	}

	// An event on another project stays invisible to the project's subscribers.
	trainMCPPause(t, f, other, "main", "other-after-delete")
	otherAfterCursor := f.Status(other, "main").Cursor
	otherAfterFrames := trainMCPReadUntilEventID(t, otherStream, strconv.FormatInt(otherAfterCursor, 10), otherActive.SubscriptionID)
	otherAfterPage := trainMCPEventsPage(t, f, other, "main", otherAfterCursor-1, otherAfterCursor, 100)
	if len(otherAfterFrames) != 1 || len(otherAfterPage.Events) != 1 {
		t.Fatalf("other project after delete events = %d, train.events = %d, want 1", len(otherAfterFrames), len(otherAfterPage.Events))
	}
	trainMCPFrameMatchesRaw(t, otherAfterFrames[0], otherAfterPage.Events[0], otherActive.SubscriptionID, "other project after delete")
	trainMCPPause(t, f, project, "main", "main-after-other-pause")
	finalCursor = f.Status(project, "main").Cursor
	lastFrames := trainMCPReadUntilEventID(t, mainStreamTwo, strconv.FormatInt(finalCursor, 10), mainActiveTwo.SubscriptionID)
	lastPage := trainMCPEventsPage(t, f, project, "main", finalCursor-1, finalCursor, 100)
	if len(lastFrames) != 1 || len(lastPage.Events) != 1 {
		t.Fatalf("main after other project event = %d, train.events = %d, want 1", len(lastFrames), len(lastPage.Events))
	}
	lastEvent := trainMCPFrameMatchesRaw(t, lastFrames[0], lastPage.Events[0], mainActiveTwo.SubscriptionID, "main after other project event")
	if lastEvent.Type != "target_paused" || lastEvent.Target != "main" {
		t.Fatalf("main subscriber after other project event = %+v, want target_paused on main", lastEvent)
	}
	if err := otherStream.Close(); err != nil {
		t.Fatalf("closing other project stream: %v", err)
	}
	if err := mainStreamTwo.Close(); err != nil {
		t.Fatalf("closing second main stream: %v", err)
	}
}

// TestMCPEventStreamSegmentFilter checks a segment_id subscription receives
// only that segment's events and advances past filtered events from another
// segment and target-level events.
func TestMCPEventStreamSegmentFilter(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	base := wi436RemoteHead(t, f, project, "main")
	trainMCPStartProject(t, f, project, "main")

	branchA := "train/main/events-filter-a"
	branchB := "train/main/events-filter-b"
	headA := wi436CreateBranch(t, f, project, base, branchA, map[string]string{"events-filter/a.txt": "a\n"})
	submitA := trainMCPSubmit(t, f, project, map[string]any{
		"target": "main", "branch": branchA, "head": headA, "base": base,
		"tag": "events-filter-a", "requested_by": trainMCPRequestedBy,
	})
	if submitA.SegmentID <= 0 || submitA.State != "accepted" {
		t.Fatalf("submit A = %+v, want accepted", submitA)
	}
	headB := wi436CreateBranch(t, f, project, headA, branchB, map[string]string{"events-filter/b.txt": "b\n"})
	submitB := trainMCPSubmit(t, f, project, map[string]any{
		"target": "main", "branch": branchB, "head": headB, "base": headA,
		"tag": "events-filter-b", "requested_by": trainMCPRequestedBy,
	})
	if submitB.SegmentID <= 0 || submitB.State != "accepted" {
		t.Fatalf("submit B = %+v, want accepted", submitB)
	}
	trainMCPCancelSegment(t, f, project, submitA.SegmentID, "filter-cancel")
	f.WaitTrainIdle()

	raws := trainMCPAllEventsRaw(t, f, project, "main")
	find := func(label string, match func(train.Event) bool) (train.Event, json.RawMessage) {
		t.Helper()
		for _, raw := range raws {
			event := trainMCPDecodeRawEvent(t, raw)
			if match(event) {
				return event, raw
			}
		}
		t.Fatalf("%s not found among %d train.events events", label, len(raws))
		return train.Event{}, nil
	}
	a1, a1Raw := find("A1 segment_accepted", func(event train.Event) bool {
		return event.Type == "segment_accepted" && event.SegmentID == submitA.SegmentID
	})
	b1, b1Raw := find("B1 segment_accepted", func(event train.Event) bool {
		return event.Type == "segment_accepted" && event.SegmentID == submitB.SegmentID
	})
	a2, a2Raw := find("A2 segment_voided", func(event train.Event) bool {
		return event.Type == "segment_voided" && event.SegmentID == submitA.SegmentID
	})
	if !(a1.ID < b1.ID && b1.ID < a2.ID) {
		t.Fatalf("event ids = A1 %d, B1 %d, A2 %d, want A1 < B1 < A2", a1.ID, b1.ID, a2.ID)
	}
	rawByID := map[int64]json.RawMessage{a1.ID: a1Raw, b1.ID: b1Raw, a2.ID: a2Raw}
	for _, raw := range raws {
		event := trainMCPDecodeRawEvent(t, raw)
		rawByID[event.ID] = raw
	}
	a1Text := strconv.FormatInt(a1.ID, 10)
	b1Text := strconv.FormatInt(b1.ID, 10)
	a2Text := strconv.FormatInt(a2.ID, 10)

	session := trainMCPConnect(t, f)
	cursor := "0"
	stream := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name: trainMCPEventName,
		Arguments: map[string]any{
			"project":    project,
			"target":     "main",
			"segment_id": submitA.SegmentID,
		},
		Cursor: &cursor,
	})
	active := trainMCPExpectActive(t, stream, "0", false)

	var receivedIDs []string
	var received []testkit.EventFrame
	for {
		frame := trainMCPNextEvent(t, stream)
		if frame.SubscriptionID != active.SubscriptionID {
			t.Errorf("segment-filtered subscription id = %q, want %q", frame.SubscriptionID, active.SubscriptionID)
		}
		var event train.Event
		if err := json.Unmarshal(frame.Event.Data, &event); err != nil {
			t.Fatalf("decoding segment-filtered event %s: %v", frame.Event.Data, err)
		}
		if event.SegmentID != submitA.SegmentID {
			t.Errorf("segment-filtered event segment_id = %d, want %d (payload %s)", event.SegmentID, submitA.SegmentID, frame.Event.Data)
		}
		if event.Type == "target_paused" || event.Type == "target_resumed" || event.Type == "target_missing" {
			t.Errorf("segment-filtered stream delivered target-level event %q", event.Type)
		}
		raw, ok := rawByID[event.ID]
		if !ok {
			t.Errorf("segment-filtered event id %d is absent from train.events", event.ID)
		} else if got, want := trainMCPCanonicalJSON(t, frame.Event.Data, "segment-filtered frame data"),
			trainMCPCanonicalJSON(t, raw, "segment-filtered train.events event"); got != want {
			t.Errorf("segment-filtered event %d payload = %s, train.events = %s", event.ID, got, want)
		}
		receivedIDs = append(receivedIDs, frame.Event.EventID)
		received = append(received, frame)
		if frame.Event.EventID == a2Text {
			if frame.Event.Cursor != a2Text {
				t.Errorf("A2 event cursor = %q, want %q", frame.Event.Cursor, a2Text)
			}
			break
		}
		if len(receivedIDs) > 10 {
			t.Fatalf("segment-filtered stream did not reach A2 %s: %v", a2Text, receivedIDs)
		}
	}
	seen := make(map[string]int, len(receivedIDs))
	for _, id := range receivedIDs {
		seen[id]++
		if seen[id] != 1 {
			t.Errorf("segment-filtered stream delivered event %s %d times, want once", id, seen[id])
		}
	}
	if seen[a1Text] != 1 || seen[a2Text] != 1 {
		t.Errorf("segment-filtered stream ids = %v, want A1 %s and A2 %s once", receivedIDs, a1Text, a2Text)
	}
	if seen[b1Text] != 0 {
		t.Errorf("segment-filtered stream delivered B1 %s: %v", b1Text, receivedIDs)
	}
	if len(received) >= 2 {
		last := received[len(received)-1]
		if last.Event.EventID != a2Text || last.Event.Cursor != a2Text {
			t.Errorf("last filtered event = %s cursor %s, want A2 %s", last.Event.EventID, last.Event.Cursor, a2Text)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing segment-filtered stream: %v", err)
	}
}

// TestMCPEventStreamRestartKeepsCursor checks an event written before a
// restart and a cursor from before it are both persisted, so reconnecting
// replays the missed event once and continues with live events.
func TestMCPEventStreamRestartKeepsCursor(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	sessionOne := trainMCPConnect(t, f)
	streamOne := trainMCPOpenStream(t, sessionOne, trainMCPStreamOptions(project, "main"))
	trainMCPExpectActive(t, streamOne, "0", false)

	trainMCPPause(t, f, project, "main", "before-restart-1")
	e1ID := f.Status(project, "main").Cursor
	e1Frame := trainMCPNextEvent(t, streamOne)
	e1Event, e1Raw := trainMCPFindRawByID(t, trainMCPAllEventsRaw(t, f, project, "main"), e1ID)
	trainMCPFrameMatchesRaw(t, e1Frame, e1Raw, "", "pre-restart E1")
	if e1Event.Type != "target_paused" {
		t.Fatalf("pre-restart E1 type = %q, want target_paused", e1Event.Type)
	}
	e1Cursor := strconv.FormatInt(e1ID, 10)
	if e1Frame.Event.Cursor != e1Cursor {
		t.Fatalf("pre-restart E1 cursor = %q, want %q", e1Frame.Event.Cursor, e1Cursor)
	}
	if err := streamOne.Close(); err != nil {
		t.Fatalf("closing first stream before restart: %v", err)
	}
	sessionOne.Exit()

	trainMCPResume(t, f, project, "main", "before-restart-2")
	e2ID := f.Status(project, "main").Cursor
	if e2ID <= e1ID {
		t.Fatalf("E2 id = %d, want after E1 id %d", e2ID, e1ID)
	}
	if got := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_events WHERE id = ? AND type = 'target_resumed'", e2ID); got != 1 {
		t.Fatalf("target_resumed E2 %d rows in SQLite before restart = %d, want 1", e2ID, got)
	}

	f.Restart()
	if got := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_events WHERE id = ? AND type = 'target_resumed'", e2ID); got != 1 {
		t.Fatalf("target_resumed E2 %d rows in SQLite after restart = %d, want 1", e2ID, got)
	}

	sessionTwo := trainMCPConnect(t, f)
	streamTwo := trainMCPOpenStream(t, sessionTwo, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &e1Cursor,
	})
	active := trainMCPExpectActive(t, streamTwo, e1Cursor, false)

	trainMCPPause(t, f, project, "main", "after-restart-3")
	e3ID := f.Status(project, "main").Cursor
	if e3ID <= e2ID {
		t.Fatalf("E3 id = %d, want after E2 id %d", e3ID, e2ID)
	}
	page := trainMCPEventsPage(t, f, project, "main", e1ID, e3ID, 100)
	if len(page.Events) != 2 || page.HasMore {
		t.Fatalf("events after E1 through E3 = %d (has_more=%v), want 2", len(page.Events), page.HasMore)
	}
	e2Frame := trainMCPNextEvent(t, streamTwo)
	e2Event := trainMCPFrameMatchesRaw(t, e2Frame, page.Events[0], active.SubscriptionID, "post-restart E2")
	if e2Event.ID != e2ID || e2Event.Type != "target_resumed" {
		t.Fatalf("post-restart first event = %+v, want target_resumed id %d", e2Event, e2ID)
	}
	if e2Frame.Event.EventID == e1Cursor {
		t.Fatalf("post-restart stream resent E1 %s", e1Cursor)
	}
	e3Frame := trainMCPNextEvent(t, streamTwo)
	e3Event := trainMCPFrameMatchesRaw(t, e3Frame, page.Events[1], active.SubscriptionID, "post-restart E3")
	if e3Event.ID != e3ID || e3Event.Type != "target_paused" {
		t.Fatalf("post-restart second event = %+v, want target_paused id %d", e3Event, e3ID)
	}
	if err := streamTwo.Close(); err != nil {
		t.Fatalf("closing restart stream: %v", err)
	}
}

// TestMCPEventStreamCloseCancel checks client close, context cancellation and
// session close end subscriptions cleanly without WARN or ERROR logs and a
// fresh subscription still works.
func TestMCPEventStreamCloseCancel(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	session := trainMCPConnect(t, f)
	logBaseline := len(trainMCPLogLines(t, f))
	openedBefore := trainMCPLogCount(t, f, "INFO", trainMCPOpenedLog)
	endedBefore := trainMCPLogCount(t, f, "INFO", trainMCPEndedLog)

	closeStart := strconv.FormatInt(f.Status(project, "main").Cursor, 10)
	closeStream := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &closeStart,
	})
	closeActive := trainMCPExpectActive(t, closeStream, closeStart, false)
	openedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPOpenedLog, openedBefore)
	if err := closeStream.Close(); err != nil {
		t.Fatalf("closing subscription stream: %v", err)
	}
	if _, err := trainMCPNextResult(t, closeStream); !errors.Is(err, testkit.ErrEventStreamClosed) {
		t.Fatalf("Next after closing subscription = %v, want ErrEventStreamClosed", err)
	}
	endedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, endedBefore)

	cancelStart := strconv.FormatInt(f.Status(project, "main").Cursor, 10)
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelStream, err := session.OpenEventStream(cancelCtx, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &cancelStart,
	})
	if err != nil {
		cancel()
		t.Fatalf("opening cancellation subscription: %v", err)
	}
	cancelActive := trainMCPExpectActive(t, cancelStream, cancelStart, false)
	if cancelActive.SubscriptionID == closeActive.SubscriptionID {
		t.Errorf("cancellation subscription reused subscription id %q", cancelActive.SubscriptionID)
	}
	openedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPOpenedLog, openedBefore)
	cancel()
	if frame, err := trainMCPNextResult(t, cancelStream); err == nil {
		t.Fatalf("Next after canceling OpenEventStream context returned frame %+v, want error", frame)
	} else {
		if !errors.Is(err, testkit.ErrEventStreamEnded) {
			t.Fatalf("Next after canceling OpenEventStream context = %v, want wrapping ErrEventStreamEnded", err)
		}
		if errors.Is(err, io.EOF) {
			t.Fatalf("Next after canceling OpenEventStream context = %v, want not io.EOF", err)
		}
	}
	_ = cancelStream.Close()
	endedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, endedBefore)

	sessionTwo := trainMCPConnect(t, f)
	sessionStart := strconv.FormatInt(f.Status(project, "main").Cursor, 10)
	sessionStream := trainMCPOpenStream(t, sessionTwo, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &sessionStart,
	})
	sessionActive := trainMCPExpectActive(t, sessionStream, sessionStart, false)
	if sessionActive.SubscriptionID == cancelActive.SubscriptionID {
		t.Errorf("session-close subscription reused subscription id %q", sessionActive.SubscriptionID)
	}
	openedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPOpenedLog, openedBefore)
	sessionTwo.Exit()
	if _, err := trainMCPNextResult(t, sessionStream); !errors.Is(err, testkit.ErrEventStreamClosed) {
		t.Fatalf("Next after closing session = %v, want ErrEventStreamClosed", err)
	}
	endedBefore++
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, endedBefore)
	f.WaitTrainIdle()
	trainMCPRequireNoWarnOrError(t, f, logBaseline)

	freshStart := strconv.FormatInt(f.Status(project, "main").Cursor, 10)
	freshStream := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &freshStart,
	})
	freshActive := trainMCPExpectActive(t, freshStream, freshStart, false)
	trainMCPPause(t, f, project, "main", "after-close-cancel-cases")
	cursor := f.Status(project, "main").Cursor
	frame := trainMCPNextEvent(t, freshStream)
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	_, raw := trainMCPFindRawByID(t, raws, cursor)
	event := trainMCPFrameMatchesRaw(t, frame, raw, freshActive.SubscriptionID, "event after canceled subscriptions")
	if event.Type != "target_paused" {
		t.Fatalf("event after canceled subscriptions = %+v, want target_paused", event)
	}
	if err := freshStream.Close(); err != nil {
		t.Fatalf("closing fresh subscription: %v", err)
	}
}
