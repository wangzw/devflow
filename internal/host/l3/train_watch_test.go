// HTTP watch failure handling, drain, metrics exclusion, idle wake-ups and
// host write-timeout behavior for the train event surfaces.

package l3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

func trainMCPWatchAccessCount(t *testing.T, f *trainFixture) int {
	t.Helper()
	count := 0
	for _, line := range trainMCPLogLines(t, f) {
		var record struct {
			Msg   string `json:"msg"`
			Route string `json:"route"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		if record.Msg == "an HTTP request was served" && record.Route == "/api/v1/trains/:target/watch" {
			count++
		}
	}
	return count
}

func trainMCPWaitUntil(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	startupWait(t, timeout, what, func() (bool, string) {
		if cond() {
			return true, ""
		}
		return false, "condition not satisfied"
	})
}

// TestHTTPWatchCloseCancelUnregistersWatchers checks closing a watcher, its
// request context and two watchers together closes server connections and
// unregisters each handler, and later watchers and subscriptions still work.
func TestHTTPWatchCloseCancelUnregistersWatchers(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	pid := trainMCPRuntimePID(t, f)
	accessBefore := trainMCPWatchAccessCount(t, f)

	firstWatch := trainMCPOpenRecordedWatch(t, f, project, "main")
	if firstWatch.Ready.Target != "main" {
		t.Fatalf("first watch ready target = %q, want main", firstWatch.Ready.Target)
	}
	firstInode := firstWatch.conns.requireServerInodeOpen(t, pid, "first watch before close")
	firstWatch.close()
	trainMCPRequireServerConnectionClosedFor(t, pid, firstInode, "after client close", trainMCPWriteFailureBound)
	trainMCPWaitUntil(t, "first watch handler access log", trainMCPWriteFailureBound, func() bool {
		return trainMCPWatchAccessCount(t, f) >= accessBefore+1
	})
	trainMCPPause(t, f, project, "main", "after-watch-close")
	f.WaitTrainIdle()

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelWatch := trainMCPOpenRecordedWatchWithContext(t, f, project, "main", cancelCtx, cancel)
	if cancelWatch.Ready.Target != "main" {
		t.Fatalf("cancel watch ready target = %q, want main", cancelWatch.Ready.Target)
	}
	cancelInode := cancelWatch.conns.requireServerInodeOpen(t, pid, "cancel watch before cancel")
	cancelWatch.cancel()
	trainMCPRequireServerConnectionClosedFor(t, pid, cancelInode, "after context cancellation", trainMCPWriteFailureBound)
	trainMCPWaitUntil(t, "canceled watch handler access log", trainMCPWriteFailureBound, func() bool {
		return trainMCPWatchAccessCount(t, f) >= accessBefore+2
	})
	trainMCPResume(t, f, project, "main", "after-watch-cancel")
	f.WaitTrainIdle()

	secondWatchOne := trainMCPOpenRecordedWatch(t, f, project, "main")
	secondWatchTwo := trainMCPOpenRecordedWatch(t, f, project, "main")
	if secondWatchOne.Ready.Target != "main" || secondWatchTwo.Ready.Target != "main" {
		t.Fatalf("two-watch ready targets = %q/%q, want main/main", secondWatchOne.Ready.Target, secondWatchTwo.Ready.Target)
	}
	secondInodes := []string{
		secondWatchOne.conns.requireServerInodeOpen(t, pid, "two-watch first before close"),
		secondWatchTwo.conns.requireServerInodeOpen(t, pid, "two-watch second before close"),
	}
	secondWatchOne.close()
	secondWatchTwo.close()
	for _, inode := range secondInodes {
		trainMCPRequireServerConnectionClosedFor(t, pid, inode, "after two-watcher close", trainMCPWriteFailureBound)
	}
	trainMCPWaitUntil(t, "two watcher handler access logs", trainMCPWriteFailureBound, func() bool {
		return trainMCPWatchAccessCount(t, f) >= accessBefore+4
	})
	trainMCPPause(t, f, project, "main", "after-two-watch-close")
	f.WaitTrainIdle()

	// A fresh watcher and MCP subscription still receive the same live event.
	finalCursor := f.Status(project, "main").Cursor
	watchConn, watchResponse, watchReader, finalReady := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	if finalReady.Cursor != finalCursor {
		t.Fatalf("final watch ready cursor = %d, want %d", finalReady.Cursor, finalCursor)
	}
	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, strconv.FormatInt(finalCursor, 10), false)
	trainMCPResume(t, f, project, "main", "after-watcher-failures")
	resumeCursor := f.Status(project, "main").Cursor
	if resumeCursor <= finalCursor {
		t.Fatalf("cursor after resume = %d, want after %d", resumeCursor, finalCursor)
	}
	if err := watchConn.SetReadDeadline(time.Now().Add(trainMCPWriteFailureBound)); err != nil {
		t.Fatalf("setting final watch read deadline: %v", err)
	}
	watchFrame, err := trainMCPReadSSEFrame(watchReader)
	if err != nil {
		t.Fatalf("reading final watcher event: %v", err)
	}
	_ = watchResponse.Body.Close()
	_ = watchConn.Close()
	watchEvent := trainMCPDecodeRawEvent(t, json.RawMessage(watchFrame.Data))
	if watchEvent.Type != "target_resumed" {
		t.Fatalf("final watcher event = %+v, want target_resumed", watchEvent)
	}
	frame := trainMCPNextEvent(t, stream)
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	_, raw := trainMCPFindRawByID(t, raws, resumeCursor)
	subscriptionEvent := trainMCPFrameMatchesRaw(t, frame, raw, active.SubscriptionID, "event after HTTP watch close cases")
	if subscriptionEvent.Type != "target_resumed" {
		t.Fatalf("new subscription event = %+v, want target_resumed", subscriptionEvent)
	}
	if watchEvent.ID != subscriptionEvent.ID {
		t.Fatalf("final watcher event id = %d, subscription event id = %d, want equal", watchEvent.ID, subscriptionEvent.ID)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing subscription after HTTP watch close cases: %v", err)
	}
}

// TestHTTPWatchWriteFailureUnregistersWatcher checks a reset raw SSE watcher
// unregisters so its server connection closes and the service keeps serving
// later events.
func TestHTTPWatchWriteFailureUnregistersWatcher(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	pid := trainMCPRuntimePID(t, f)
	accessBefore := trainMCPWatchAccessCount(t, f)
	logBaseline := len(trainMCPLogLines(t, f))

	rawConn, rawResponse, _, ready := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	if ready.Target != "main" {
		t.Fatalf("raw watch ready target = %q, want main", ready.Target)
	}
	serverPort := rawConn.RemoteAddr().(*net.TCPAddr).Port
	clientPort := rawConn.LocalAddr().(*net.TCPAddr).Port
	inode, open := trainMCPServerConnectionInode(t, pid, serverPort, clientPort)
	if !open {
		t.Fatalf("raw watch connection %d -> %d was not open on the server before reset", serverPort, clientPort)
	}
	trainMCPCloseReset(t, rawConn)
	_ = rawResponse.Body.Close()
	trainMCPPause(t, f, project, "main", "after-watch-write-failure")
	trainMCPResume(t, f, project, "main", "after-watch-write-failure-resume")
	trainMCPRequireServerConnectionClosedFor(t, pid, inode, "after raw watch reset", trainMCPWriteFailureBound)
	trainMCPWaitUntil(t, "reset watcher handler access log", trainMCPWriteFailureBound, func() bool {
		return trainMCPWatchAccessCount(t, f) >= accessBefore+1
	})
	f.WaitTrainIdle()
	trainMCPRequireNoWarnOrError(t, f, logBaseline)

	// A later watcher still receives new events.
	nextConn, nextResponse, nextReader, nextReady := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	current := f.Status(project, "main").Cursor
	if nextReady.Cursor != current {
		t.Fatalf("later watch ready cursor = %d, want %d", nextReady.Cursor, current)
	}
	trainMCPPause(t, f, project, "main", "after-watch-write-failure-later")
	if err := nextConn.SetReadDeadline(time.Now().Add(trainMCPWriteFailureBound)); err != nil {
		t.Fatalf("setting later watch read deadline: %v", err)
	}
	frame, err := trainMCPReadSSEFrame(nextReader)
	if err != nil {
		t.Fatalf("reading later watch event: %v", err)
	}
	_ = nextResponse.Body.Close()
	_ = nextConn.Close()
	if event := trainMCPDecodeRawEvent(t, json.RawMessage(frame.Data)); event.Type != "target_paused" {
		t.Fatalf("later watch event = %+v, want target_paused", event)
	}
}

// TestHTTPWatchEventStreamWriteFailureUnregisters checks a reset raw event
// stream ends and unregisters its subscription quickly, logs no WARN or ERROR,
// and does not block a fresh subscription.
func TestHTTPWatchEventStreamWriteFailureUnregisters(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	logBaseline := len(trainMCPLogLines(t, f))
	endedBefore := trainMCPLogCount(t, f, "INFO", trainMCPEndedLog)

	rawConn, rawResponse, _, active := trainMCPDialRawStream(t, f, project, "main", nil, 4096)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("raw event stream active = %+v, want cursor 0 not truncated", active)
	}
	pid := trainMCPRuntimePID(t, f)
	serverPort := rawConn.RemoteAddr().(*net.TCPAddr).Port
	clientPort := rawConn.LocalAddr().(*net.TCPAddr).Port
	inode, open := trainMCPServerConnectionInode(t, pid, serverPort, clientPort)
	if !open {
		t.Fatalf("raw event stream connection %d -> %d was not open before reset", serverPort, clientPort)
	}
	trainMCPCloseReset(t, rawConn)
	_ = rawResponse.Body.Close()
	trainMCPPause(t, f, project, "main", "after-raw-reset")
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, endedBefore+1)
	trainMCPRequireServerConnectionClosedFor(t, pid, inode, "after raw event stream reset", trainMCPWriteFailureBound)
	records := trainMCPLogRecords(t, f)
	foundReason := ""
	for i := len(records) - 1; i >= 0; i-- {
		if strings.EqualFold(records[i].Level, "INFO") && records[i].Msg == trainMCPEndedLog {
			foundReason = records[i].Reason
			break
		}
	}
	if foundReason != "write_failed" && foundReason != "disconnected" {
		t.Fatalf("ended subscription reason = %q, want write_failed or disconnected", foundReason)
	}
	f.WaitTrainIdle()
	trainMCPRequireNoWarnOrError(t, f, logBaseline)

	session := trainMCPConnect(t, f)
	freshStream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	pausedCursor := f.Status(project, "main").Cursor
	freshActive := trainMCPExpectActive(t, freshStream, strconv.FormatInt(pausedCursor, 10), false)
	trainMCPResume(t, f, project, "main", "after-write-failure-resume")
	resumeCursor := f.Status(project, "main").Cursor
	frame := trainMCPNextEvent(t, freshStream)
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	_, raw := trainMCPFindRawByID(t, raws, resumeCursor)
	event := trainMCPFrameMatchesRaw(t, frame, raw, freshActive.SubscriptionID, "event after write failure")
	if event.Type != "target_resumed" {
		t.Fatalf("event after write failure = %+v, want target_resumed", event)
	}
	if err := freshStream.Close(); err != nil {
		t.Fatalf("closing fresh stream after write failure: %v", err)
	}
}

// TestHTTPWatchEventStreamStopDrainWithinFiveSeconds checks stopping the
// service drains an active subscription to the final result within five
// seconds without sending a terminated frame.
func TestHTTPWatchEventStreamStopDrainWithinFiveSeconds(t *testing.T) {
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
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, "0", false)
	trainMCPPause(t, f, project, "main", "before-stop")
	cursor := f.Status(project, "main").Cursor
	preStop := trainMCPNextEvent(t, stream)
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	_, raw := trainMCPFindRawByID(t, raws, cursor)
	preStopEvent := trainMCPFrameMatchesRaw(t, preStop, raw, active.SubscriptionID, "event before stop")
	if preStopEvent.Type != "target_paused" {
		t.Fatalf("event before stop = %+v, want target_paused", preStopEvent)
	}

	started := time.Now()
	f.Stop()
	elapsed := time.Since(started)
	if elapsed >= 7*time.Second {
		t.Fatalf("Stop with an active subscription took %s, want less than 5s plus 2s margin", elapsed)
	}

	sawResult := false
readDrain:
	for {
		frame, err := trainMCPNextResult(t, stream)
		if err != nil {
			if errors.Is(err, io.EOF) && sawResult {
				break
			}
			t.Fatalf("reading subscription during drain: %v", err)
		}
		switch frame.Kind {
		case testkit.EventFrameHeartbeat:
			continue
		case testkit.EventFrameTerminated:
			t.Fatalf("drain wrote a terminated frame: %+v", frame)
		case testkit.EventFrameResult:
			if frame.Result == nil || frame.Result.ResultType != "complete" {
				t.Fatalf("drain final result = %+v, want complete", frame)
			}
			if frame.SubscriptionID != active.SubscriptionID {
				t.Errorf("drain final result subscription id = %q, want %q", frame.SubscriptionID, active.SubscriptionID)
			}
			sawResult = true
			break readDrain
		default:
			t.Fatalf("unexpected frame during drain: %+v", frame)
		}
	}
	if !sawResult {
		t.Fatal("drain did not write a final result")
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing drained stream: %v", err)
	}
}

// TestMCPWatchMetricsExcludeWatch checks the HTTP watch route never appears in
// operation duration metrics while normal train operations still do.
func TestMCPWatchMetricsExcludeWatch(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	wi436EnableObserve(t, f)
	trainMCPStartProject(t, f, project, "main")
	accessBefore := trainMCPWatchAccessCount(t, f)
	watch := trainMCPOpenRecordedWatch(t, f, project, "main")
	if watch.Ready.Target != "main" {
		t.Fatalf("metrics watch ready target = %q, want main", watch.Ready.Target)
	}
	watch.close()
	trainMCPWaitUntil(t, "metrics watch handler access log", trainMCPWriteFailureBound, func() bool {
		return trainMCPWatchAccessCount(t, f) >= accessBefore+1
	})
	f.Status(project, "main")
	trainMCPWaitUntil(t, "train.status operation metric", trainMCPWriteFailureBound, func() bool {
		_, samples := trainMCPMetricsResponse(t, f)
		_, ok := trainMCPOperationLabels(samples)["train.status"]
		return ok
	})
	text := trainMCPMetricsText(t, f)
	if strings.Contains(text, "train.watch") {
		t.Fatalf("metrics contain a train.watch record:\n%s", text)
	}
	_, samples := trainMCPMetricsResponse(t, f)
	labels := trainMCPOperationLabels(samples)
	if _, found := labels["train.status"]; !found {
		t.Fatalf("metrics lack train.status operation duration samples:\n%s", text)
	}
	for operation := range labels {
		if strings.EqualFold(operation, "train.watch") || strings.Contains(strings.ToLower(operation), "watch") {
			t.Errorf("metrics contain watch operation label %q", operation)
		}
	}
}

// TestMCPWatchMetricsExcludeSubscription checks a subscription's Guard replay
// adds one train.status sample while historical event delivery adds no
// operation samples and no watch/subscription labels.
func TestMCPWatchMetricsExcludeSubscription(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	wi436EnableObserve(t, f)
	trainMCPStartProject(t, f, project, "main")
	trainMCPPause(t, f, project, "main", "metrics-event-1")
	trainMCPResume(t, f, project, "main", "metrics-event-2")
	latest := f.Status(project, "main").Cursor
	raws := trainMCPAllEventsRaw(t, f, project, "main")
	if len(raws) != 2 {
		t.Fatalf("pre-subscription events = %d, want 2", len(raws))
	}

	_, baselineSamples := trainMCPMetricsResponse(t, f)
	baselineCounts := trainMCPOperationCounts(baselineSamples)
	endedBefore := trainMCPLogCount(t, f, "INFO", trainMCPEndedLog)

	session := trainMCPConnect(t, f)
	cursor := "0"
	stream := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &cursor,
	})
	active := trainMCPExpectActive(t, stream, "0", false)
	frames := trainMCPReadUntilEventID(t, stream, strconv.FormatInt(latest, 10), active.SubscriptionID)
	if len(frames) != len(raws) {
		t.Fatalf("subscription delivered %d historical events, want %d", len(frames), len(raws))
	}
	for i, raw := range raws {
		trainMCPFrameMatchesRaw(t, frames[i], raw, active.SubscriptionID, fmt.Sprintf("metrics historical event %d", i))
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing metrics subscription: %v", err)
	}
	trainMCPWaitLogAtLeast(t, f, "INFO", trainMCPEndedLog, endedBefore+1)

	afterText := trainMCPMetricsText(t, f)
	afterSamples := wi436ParseMetrics(t, []byte(afterText))
	afterCounts := trainMCPOperationCounts(afterSamples)
	for _, line := range strings.Split(afterText, "\n") {
		if strings.Contains(line, `operation="train.watch"`) {
			t.Errorf("metrics contain train.watch operation label: %s", line)
		}
	}
	for operation := range trainMCPOperationLabels(afterSamples) {
		lower := strings.ToLower(operation)
		if operation == "train.watch" || strings.Contains(lower, "mcp") ||
			strings.Contains(lower, "subscription") || strings.Contains(lower, "events/stream") ||
			strings.Contains(lower, "events/list") {
			t.Errorf("metrics contain subscription operation label %q", operation)
		}
	}
	keys := make(map[string]struct{}, len(baselineCounts)+len(afterCounts))
	for key := range baselineCounts {
		keys[key] = struct{}{}
	}
	for key := range afterCounts {
		keys[key] = struct{}{}
	}
	const trainStatusKey = "train.status\x00200"
	if got := afterCounts[trainStatusKey] - baselineCounts[trainStatusKey]; got != 1 {
		t.Fatalf("train.status status 200 sample delta = %v, want 1", got)
	}
	for key := range keys {
		if key == trainStatusKey {
			continue
		}
		operation, status, _ := strings.Cut(key, "\x00")
		delta := afterCounts[key] - baselineCounts[key]
		if operation == "observe.metrics" {
			if delta < 0 || delta > 1 {
				t.Errorf("observe.metrics status %s delta = %v, want 0 or 1 from metrics sampling", status, delta)
			}
			continue
		}
		if delta != 0 {
			t.Errorf("operation %q status %q sample delta = %v, want 0", operation, status, delta)
		}
	}
}

// TestEventStreamIdleWakesOnSubmitCancelLand checks a filtered subscription
// wakes on submit, cancel and landing without polling.
func TestEventStreamIdleWakesOnSubmitCancelLand(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	base := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(project, base, fakegithub.CheckRun{
		ID: 9101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 9102, HeadSHA: base,
	})
	trainMCPStartProject(t, f, project, "main")
	f.SyncTrain(project, "main")
	status := f.Status(project, "main")

	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name: trainMCPEventName,
		Arguments: map[string]any{
			"project": project,
			"target":  "main",
			"types":   []string{"segment_accepted", "segment_voided", "segment_landed"},
		},
	})
	active := trainMCPExpectActive(t, stream, strconv.FormatInt(status.Cursor, 10), false)

	decodeFrameEvent := func(label string, frame testkit.EventFrame) train.Event {
		t.Helper()
		if frame.SubscriptionID != active.SubscriptionID {
			t.Errorf("%s subscription id = %q, want %q", label, frame.SubscriptionID, active.SubscriptionID)
		}
		var event train.Event
		if err := json.Unmarshal(frame.Event.Data, &event); err != nil {
			t.Fatalf("decoding %s event payload %s: %v", label, frame.Event.Data, err)
		}
		return event
	}

	branchA := "train/main/events-idle-a"
	headA := wi436CreateBranch(t, f, project, base, branchA, map[string]string{"events-idle/a.txt": "a\n"})
	submitA := trainMCPSubmit(t, f, project, map[string]any{
		"target": "main", "branch": branchA, "head": headA, "base": base,
		"tag": "events-idle-a", "requested_by": trainMCPRequestedBy,
	})
	if submitA.SegmentID <= 0 || submitA.State != "accepted" {
		t.Fatalf("submit A = %+v, want accepted", submitA)
	}
	acceptedA := trainMCPNextEvent(t, stream)
	acceptedAPayload := decodeFrameEvent("accepted A", acceptedA)
	if acceptedAPayload.Type != "segment_accepted" || acceptedAPayload.SegmentID != submitA.SegmentID {
		t.Fatalf("accepted A event = %+v, want segment_accepted for segment %d", acceptedAPayload, submitA.SegmentID)
	}
	wi436WaitChecking(t, f, project, "main", submitA.SegmentID)
	trainMCPCancelSegment(t, f, project, submitA.SegmentID, "events-idle-cancel")
	f.WaitTrainIdle()

	voidedA := trainMCPNextEvent(t, stream)
	voidedAPayload := decodeFrameEvent("voided A", voidedA)
	if voidedAPayload.Type != "segment_voided" || voidedAPayload.SegmentID != submitA.SegmentID {
		t.Fatalf("voided A event = %+v, want segment_voided for segment %d", voidedAPayload, submitA.SegmentID)
	}

	nextBase := f.Status(project, "main").NextBase
	if nextBase != base {
		t.Fatalf("next_base after cancel A = %s, want %s", nextBase, base)
	}
	branchB := "train/main/events-idle-b"
	headB := wi436CreateBranch(t, f, project, nextBase, branchB, map[string]string{"events-idle/b.txt": "b\n"})
	submitB := trainMCPSubmit(t, f, project, map[string]any{
		"target": "main", "branch": branchB, "head": headB, "base": nextBase,
		"tag": "events-idle-b", "requested_by": trainMCPRequestedBy,
	})
	if submitB.SegmentID <= 0 || submitB.State != "accepted" {
		t.Fatalf("submit B = %+v, want accepted", submitB)
	}
	acceptedB := trainMCPNextEvent(t, stream)
	acceptedBPayload := decodeFrameEvent("accepted B", acceptedB)
	if acceptedBPayload.Type != "segment_accepted" || acceptedBPayload.SegmentID != submitB.SegmentID {
		t.Fatalf("accepted B event = %+v, want segment_accepted for segment %d", acceptedBPayload, submitB.SegmentID)
	}
	wi436WaitChecking(t, f, project, "main", submitB.SegmentID)
	f.GitHub().SetChecks(project, headB, fakegithub.CheckRun{
		ID: 9103, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 9104, HeadSHA: headB,
	})
	f.SyncTrain(project, "main")
	wi436WaitStatus(t, f, project, "main", func(status train.StatusResponse) bool {
		return status.TargetHead == headB && len(status.Segments) == 0
	})
	landedB := trainMCPNextEvent(t, stream)
	landedBPayload := decodeFrameEvent("landed B", landedB)
	if landedBPayload.Type != "segment_landed" || landedBPayload.SegmentID != submitB.SegmentID {
		t.Fatalf("landed B event = %+v, want segment_landed for segment %d", landedBPayload, submitB.SegmentID)
	}

	raws := trainMCPAllEventsRaw(t, f, project, "main")
	rawByID := make(map[string]json.RawMessage, len(raws))
	for _, raw := range raws {
		event := trainMCPDecodeRawEvent(t, raw)
		rawByID[strconv.FormatInt(event.ID, 10)] = raw
	}
	expected := []struct {
		frame     testkit.EventFrame
		eventType string
		segmentID int64
	}{
		{frame: acceptedA, eventType: "segment_accepted", segmentID: submitA.SegmentID},
		{frame: voidedA, eventType: "segment_voided", segmentID: submitA.SegmentID},
		{frame: acceptedB, eventType: "segment_accepted", segmentID: submitB.SegmentID},
		{frame: landedB, eventType: "segment_landed", segmentID: submitB.SegmentID},
	}
	var previousID int64
	for i, item := range expected {
		raw, ok := rawByID[item.frame.Event.EventID]
		if !ok {
			t.Fatalf("event %d id %q is absent from train.events", i, item.frame.Event.EventID)
		}
		event := trainMCPFrameMatchesRaw(t, item.frame, raw, active.SubscriptionID, fmt.Sprintf("idle flow event %d", i))
		if event.Type != item.eventType {
			t.Errorf("idle flow event %d type = %q, want %q", i, event.Type, item.eventType)
		}
		if event.SegmentID != item.segmentID {
			t.Errorf("idle flow event %d segment id = %d, want %d", i, event.SegmentID, item.segmentID)
		}
		if i > 0 && event.ID <= previousID {
			t.Errorf("idle flow event %d id = %d is not after previous %d", i, event.ID, previousID)
		}
		previousID = event.ID
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing idle flow subscription: %v", err)
	}
}

// TestWriteTimeoutWatchAndLongPoll documents how the host global
// http.listeners.main.write-timeout interacts with the three long-lived
// surfaces. The MCP event stream clears the listener deadline when it opens
// and applies its own per-message timeout, so it survives events arriving
// after write-timeout. The HTTP watch and train.events long-poll do not clear
// that deadline: after write-timeout elapses, the watch's next event write
// fails and its stream closes without delivering the event, and a long-poll
// that waits longer than write-timeout cannot deliver its response.
func TestWriteTimeoutWatchAndLongPoll(t *testing.T) {
	const (
		project      = "example/project"
		writeTimeout = 300 * time.Millisecond
		waitSeconds  = 2
	)
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainProcessConfig(func(c *processConfig) {
			c.WriteTimeout = writeTimeout
		}),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	active := trainMCPExpectActive(t, stream, "0", false)

	rawConn, rawResponse, rawReader, ready := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	if ready.Cursor != 0 || ready.Target != "main" {
		t.Fatalf("watch ready = %+v, want cursor 0 target main", ready)
	}
	watchReadyAt := time.Now()
	startupWait(t, writeTimeout+trainMCPWriteFailureBound, "HTTP watch response write deadline to expire", func() (bool, string) {
		elapsed := time.Since(watchReadyAt)
		if elapsed < writeTimeout {
			return false, fmt.Sprintf("elapsed %s since watch ready, want at least %s", elapsed, writeTimeout)
		}
		return true, ""
	})

	trainMCPPause(t, f, project, "main", "after-write-timeout")
	frame := trainMCPNextEvent(t, stream)
	frameID, err := strconv.ParseInt(frame.Event.EventID, 10, 64)
	if err != nil {
		t.Fatalf("parsing event id %q: %v", frame.Event.EventID, err)
	}
	pauseRaw := trainMCPAllEventsRaw(t, f, project, "main")
	_, raw := trainMCPFindRawByID(t, pauseRaw, frameID)
	event := trainMCPFrameMatchesRaw(t, frame, raw, active.SubscriptionID, "event after host write timeout")
	if event.Type != "target_paused" {
		t.Fatalf("MCP event stream event after host write timeout = %+v, want target_paused", event)
	}

	watchFrames := trainMCPWatchDrainRaw(t, rawConn, rawResponse, rawReader, 5*time.Second)
	if len(watchFrames) != 0 {
		t.Fatalf("HTTP watch delivered %d frames after write-timeout expired, want none: %+v", len(watchFrames), watchFrames)
	}

	latest := f.Status(project, "main").Cursor
	query := trainMCPEventsQuery(project, latest, 0, 10)
	query.Set("wait", strconv.Itoa(waitSeconds))
	started := time.Now()
	longPoll, err := f.DoRequest(http.MethodGet, trainMCPEventsPath("main", query), nil, nil)
	elapsed := time.Since(started)
	if err == nil && longPoll.Status == http.StatusOK {
		var body train.EventsResponse
		if decodeErr := json.Unmarshal(longPoll.Body, &body); decodeErr != nil {
			t.Fatalf("decoding long-poll response %s: %v", longPoll.Body, decodeErr)
		}
		t.Fatalf("train.events long-poll wait=%d with write-timeout=%s answered %d after %s; "+
			"documented behavior expects the response write to expire after the wait",
			waitSeconds, writeTimeout, longPoll.Status, elapsed)
	}
	if elapsed < time.Duration(waitSeconds)*time.Second {
		t.Fatalf("train.events long-poll failed after %s, want at least wait=%ds before the expired write", elapsed, waitSeconds)
	}

	// The MCP stream and ordinary HTTP calls remain usable after the watch and
	// long-poll were cut by the global write timeout.
	f.Status(project, "main")
	trainMCPResume(t, f, project, "main", "after-write-timeout-resume")
	resumeCursor := f.Status(project, "main").Cursor
	resumeFrame := trainMCPNextEvent(t, stream)
	resumeRaw := trainMCPAllEventsRaw(t, f, project, "main")
	_, resumeRawEvent := trainMCPFindRawByID(t, resumeRaw, resumeCursor)
	resumeEvent := trainMCPFrameMatchesRaw(t, resumeFrame, resumeRawEvent, active.SubscriptionID, "event after long-poll timeout")
	if resumeEvent.Type != "target_resumed" {
		t.Fatalf("MCP event stream after long-poll timeout = %+v, want target_resumed", resumeEvent)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing stream after host write timeout checks: %v", err)
	}
}
