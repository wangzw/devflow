// Reconnect, overflow, cursor-expiry and slow-consumer coverage for the train
// event stream and HTTP watch route. These tests drive the real devflow
// process and use its persisted SQLite state only to simulate cleanup.

package l3

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

const (
	// Each control byte becomes six JSON bytes in the stored event, so a
	// 1024-byte reason and requested_by yield a payload near 12 KiB while
	// staying below train.event's 16 KiB trim threshold.
	trainMCPBurstFieldBytes = 1024
	// trainMCPBurstEvents is the total stored event count in the watch overflow
	// test: one prefix pause read synchronously, then the remaining 239 events
	// delivered in one commit.
	trainMCPBurstEvents = 240
	// trainMCPSlowConsumerBurstEvents is a small even burst whose encoded bytes
	// far exceed the shrunk server send buffer, leaving the target running.
	trainMCPSlowConsumerBurstEvents = 64
	trainMCPSlowConsumerSendBuffer  = 4096
	// trainMCPBurstPath is the l3test-build-only bulk burst route. The L3
	// binary is built with -tags l3test, so the route exists only there.
	trainMCPBurstPath = "/api/v1/l3test/trains/burst"
	// trainMCPSocketSndBufPath is the l3test-build-only route that shrinks the
	// listening socket's SO_SNDBUF so speed's MCP write timeout triggers.
	trainMCPSocketSndBufPath = "/api/v1/l3test/trains/socket-sndbuf"
	// trainMCPBurstHTTPTimeout bounds the fixture HTTP call that appends a large
	// bulk burst; the precommit can run longer than the fixture's default timeout.
	trainMCPBurstHTTPTimeout = 2 * time.Minute
	// trainMCPSubscriptionWriteTimeout is speed mcp's fixed per-message
	// streamMessageWriteTimeout, which ends a blocked MCP event write.
	trainMCPSubscriptionWriteTimeout = 30 * time.Second
)

// trainMCPBurstPause appends one normal pause with the burst's maximum-size
// payload fields, matching the first event of trainMCPBurstPauseResume.
func trainMCPBurstPause(t *testing.T, f *trainFixture, project, target string) {
	t.Helper()
	reason, requestedBy := trainMCPBurstFields()
	path := trainFixtureProjectPath("/api/v1/trains/"+trainFixtureTargetPath(target)+"/pause", project)
	res := f.Request(http.MethodPost, path, nil, map[string]any{
		"reason":       reason,
		"requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("burst pause answered %d: %s", res.Status, res.Body)
	}
}

// trainMCPBurstPauseResume appends count alternating pause and resume events in
// one actor commit through the l3test-only bulk route.
func trainMCPBurstPauseResume(t *testing.T, f *trainFixture, project, target string, count int) {
	t.Helper()
	reason, requestedBy := trainMCPBurstFields()
	path := trainFixtureProjectPath(trainMCPBurstPath, project)
	originalTimeout := f.client.Timeout
	f.client.Timeout = trainMCPBurstHTTPTimeout
	res := f.Request(http.MethodPost, path, nil, map[string]any{
		"project":      project,
		"target":       target,
		"count":        count,
		"reason":       reason,
		"requested_by": requestedBy,
	})
	f.client.Timeout = originalTimeout
	if res.Status != http.StatusOK {
		t.Fatalf("burst %d events answered %d: %s", count, res.Status, res.Body)
	}
	var reply struct {
		Count  int   `json:"count"`
		Cursor int64 `json:"cursor"`
	}
	res.DecodeJSON(t, &reply)
	if reply.Count != count {
		t.Fatalf("burst recorded %d events, want %d", reply.Count, count)
	}
}

// trainMCPShrinkServerSendBuffer sets SO_SNDBUF on the fixture process's
// listening socket so accepted connections inherit the tiny send buffer.
func trainMCPShrinkServerSendBuffer(t *testing.T, f *trainFixture, bytes int) {
	t.Helper()
	res := f.Request(http.MethodPost, trainMCPSocketSndBufPath, nil, map[string]any{
		"port":  f.port,
		"bytes": bytes,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("shrinking server send buffer to %d answered %d: %s", bytes, res.Status, res.Body)
	}
	var reply struct {
		Inode      string `json:"inode"`
		FD         int    `json:"fd"`
		SendBuffer int    `json:"send_buffer"`
	}
	res.DecodeJSON(t, &reply)
	if reply.Inode == "" || reply.FD <= 0 {
		t.Fatalf("shrink server send buffer reply = %+v, want inode and positive fd", reply)
	}
	if reply.SendBuffer <= 0 || reply.SendBuffer > bytes*2 {
		t.Fatalf("server send buffer after requesting %d = %d (inode %s), want positive at most %d", bytes, reply.SendBuffer, reply.Inode, bytes*2)
	}
}

func trainMCPAllEventsPaged(t *testing.T, f *trainFixture, project, target string, since int64, limit int) ([]json.RawMessage, int) {
	t.Helper()
	var all []json.RawMessage
	cursor := since
	pages := 0
	for {
		page := trainMCPEventsPage(t, f, project, target, cursor, 0, limit)
		pages++
		if len(page.Events) > limit {
			t.Fatalf("train.events page %d returned %d events, want at most %d", pages, len(page.Events), limit)
		}
		for _, raw := range page.Events {
			event := trainMCPDecodeRawEvent(t, raw)
			if event.ID <= cursor {
				t.Fatalf("train.events page %d event id %d is not after cursor %d", pages, event.ID, cursor)
			}
			cursor = event.ID
			all = append(all, raw)
		}
		if page.NextCursor != cursor {
			t.Fatalf("train.events page %d next_cursor = %d, want %d", pages, page.NextCursor, cursor)
		}
		if !page.HasMore {
			return all, pages
		}
		if len(page.Events) == 0 {
			t.Fatalf("train.events page %d reports has_more without events", pages)
		}
		if pages > 100 {
			t.Fatalf("train.events paging did not finish after %d pages", pages)
		}
	}
}

// TestMCPReconnectOverflowTailLoss checks a full watch buffer ends the stream
// without silent loss and a reconnect reads back the complete tail.
func TestMCPReconnectOverflowTailLoss(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")

	rawConn, rawResponse, rawReader, ready := trainMCPWatchDialRaw(t, f, project, "main", 4096)
	if ready.Cursor != 0 {
		t.Fatalf("slow watcher ready cursor = %d, want 0", ready.Cursor)
	}

	const burst = trainMCPBurstEvents
	trainMCPBurstPause(t, f, project, "main")
	prefix := trainMCPWatchReadRawFrame(t, rawConn, rawReader, 15*time.Second)
	trainMCPBurstPauseResume(t, f, project, "main", burst-1)

	frames := append([]trainMCPSSEFrame{prefix}, trainMCPWatchDrainRaw(t, rawConn, rawResponse, rawReader, 15*time.Second)...)
	received := make([]json.RawMessage, 0, len(frames))
	receivedIDs := make([]int64, 0, len(frames))
	var previousID int64
	for i, frame := range frames {
		event := trainMCPDecodeRawEvent(t, json.RawMessage(frame.Data))
		if i > 0 && event.ID <= previousID {
			t.Fatalf("slow watcher frame %d id = %d is not after previous %d", i, event.ID, previousID)
		}
		previousID = event.ID
		receivedIDs = append(receivedIDs, event.ID)
		received = append(received, json.RawMessage(frame.Data))
	}
	if len(received) >= burst {
		t.Fatalf("slow watcher received all %d events, want overflow to drop tail frames", len(received))
	}
	if len(received) == 0 {
		t.Fatal("slow watcher received no frames before overflow")
	}

	all, pages := trainMCPAllEventsPaged(t, f, project, "main", ready.Cursor, 100)
	if len(all) != burst {
		t.Fatalf("stored events after ready = %d, want %d", len(all), burst)
	}
	if pages < 2 {
		t.Fatalf("train.events paging returned %d pages for %d events at limit 100, want at least 2", pages, burst)
	}
	for i, frameRaw := range received {
		if i >= len(all) {
			t.Fatalf("slow watcher received frame %d beyond %d stored events", i, len(all))
		}
		event := trainMCPDecodeRawEvent(t, frameRaw)
		stored := trainMCPDecodeRawEvent(t, all[i])
		if event.ID != stored.ID {
			t.Fatalf("slow watcher frame %d id = %d, want prefix id %d", i, event.ID, stored.ID)
		}
		if got, want := trainMCPCanonicalJSON(t, frameRaw, fmt.Sprintf("slow watcher frame %d", i)),
			trainMCPCanonicalJSON(t, all[i], fmt.Sprintf("stored event %d", i)); got != want {
			t.Errorf("slow watcher frame %d data = %s, want %s", i, got, want)
		}
	}
	lastStored := trainMCPDecodeRawEvent(t, all[len(all)-1])
	lastReceived := receivedIDs[len(receivedIDs)-1]
	if lastReceived == lastStored.ID {
		t.Fatalf("slow watcher received tail event %d, want tail loss", lastStored.ID)
	}

	tail, tailPages := trainMCPAllEventsPaged(t, f, project, "main", lastReceived, 100)
	if len(tail) != len(all)-len(received) {
		t.Fatalf("tail readback events = %d, want %d (pages=%d)", len(tail), len(all)-len(received), tailPages)
	}
	seen := make(map[int64]int, len(received)+len(tail))
	for _, id := range receivedIDs {
		seen[id]++
	}
	for i, raw := range tail {
		event := trainMCPDecodeRawEvent(t, raw)
		if event.ID <= lastReceived {
			t.Errorf("tail readback event %d id = %d is not after last received %d", i, event.ID, lastReceived)
		}
		want := trainMCPDecodeRawEvent(t, all[len(received)+i])
		if event.ID != want.ID {
			t.Errorf("tail readback event %d id = %d, want %d", i, event.ID, want.ID)
		}
		seen[event.ID]++
		if seen[event.ID] != 1 {
			t.Errorf("tail readback event %d delivered %d times, want once", event.ID, seen[event.ID])
		}
	}
	tailLast := trainMCPDecodeRawEvent(t, tail[len(tail)-1])
	if tailLast.ID != lastStored.ID {
		t.Fatalf("tail readback ends at %d, want generated tail %d", tailLast.ID, lastStored.ID)
	}

	latest := f.Status(project, "main").Cursor
	if latest != lastStored.ID {
		t.Fatalf("latest cursor = %d, want last generated event %d", latest, lastStored.ID)
	}
}

// TestMCPEventStreamReconnectMissedOnce checks reconnecting with the last
// cursor replays each missed event once in order before live events and
// train.events returns the same sequence.
func TestMCPEventStreamReconnectMissedOnce(t *testing.T) {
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

	trainMCPPause(t, f, project, "main", "first-1")
	trainMCPResume(t, f, project, "main", "first-2")
	firstCursor := f.Status(project, "main").Cursor
	if firstCursor <= 0 {
		t.Fatalf("first cursor = %d, want positive", firstCursor)
	}
	firstPage := trainMCPEventsPage(t, f, project, "main", 0, firstCursor, 100)
	if len(firstPage.Events) != 2 || firstPage.HasMore {
		t.Fatalf("first events = %d (has_more=%v), want 2", len(firstPage.Events), firstPage.HasMore)
	}
	firstFrames := trainMCPReadUntilEventID(t, stream, strconv.FormatInt(firstCursor, 10), active.SubscriptionID)
	if len(firstFrames) != len(firstPage.Events) {
		t.Fatalf("first subscription delivered %d events, want %d", len(firstFrames), len(firstPage.Events))
	}
	for i, raw := range firstPage.Events {
		trainMCPFrameMatchesRaw(t, firstFrames[i], raw, active.SubscriptionID, fmt.Sprintf("first event %d", i))
	}
	lastSeen := firstCursor
	if err := stream.Close(); err != nil {
		t.Fatalf("closing first subscription: %v", err)
	}

	trainMCPPause(t, f, project, "main", "missed-1")
	trainMCPResume(t, f, project, "main", "missed-2")
	trainMCPPause(t, f, project, "main", "missed-3")
	trainMCPResume(t, f, project, "main", "missed-4")
	latest := f.Status(project, "main").Cursor
	if latest <= lastSeen {
		t.Fatalf("latest cursor = %d, want after last seen %d", latest, lastSeen)
	}
	missedPage := trainMCPEventsPage(t, f, project, "main", lastSeen, latest, 100)
	if len(missedPage.Events) != 4 || missedPage.HasMore {
		t.Fatalf("missed events = %d (has_more=%v), want 4", len(missedPage.Events), missedPage.HasMore)
	}

	lastSeenText := strconv.FormatInt(lastSeen, 10)
	reconnect := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &lastSeenText,
	})
	reconnectActive := trainMCPExpectActive(t, reconnect, lastSeenText, false)
	missedFrames := trainMCPReadUntilEventID(t, reconnect, strconv.FormatInt(latest, 10), reconnectActive.SubscriptionID)
	if len(missedFrames) != len(missedPage.Events) {
		t.Fatalf("reconnected subscription delivered %d missed events, want %d", len(missedFrames), len(missedPage.Events))
	}
	seen := make(map[int64]int, len(missedPage.Events)+1)
	previousID := lastSeen
	receivedIDs := make([]int64, 0, len(missedPage.Events)+1)
	for i, raw := range missedPage.Events {
		event := trainMCPFrameMatchesRaw(t, missedFrames[i], raw, reconnectActive.SubscriptionID, fmt.Sprintf("missed event %d", i))
		if event.ID <= previousID {
			t.Errorf("missed event %d id = %d is not after previous %d", i, event.ID, previousID)
		}
		if event.ID <= lastSeen {
			t.Errorf("missed event %d id = %d is not after last seen %d", i, event.ID, lastSeen)
		}
		previousID = event.ID
		seen[event.ID]++
		if seen[event.ID] != 1 {
			t.Errorf("missed event %d delivered %d times, want once", event.ID, seen[event.ID])
		}
		receivedIDs = append(receivedIDs, event.ID)
	}

	trainMCPPause(t, f, project, "main", "live-after-reconnect")
	liveID := f.Status(project, "main").Cursor
	if liveID <= latest {
		t.Fatalf("live cursor = %d, want after replayed cursor %d", liveID, latest)
	}
	liveFrame := trainMCPNextEvent(t, reconnect)
	livePage := trainMCPEventsPage(t, f, project, "main", latest, liveID, 100)
	if len(livePage.Events) != 1 || livePage.HasMore {
		t.Fatalf("live events = %d (has_more=%v), want 1", len(livePage.Events), livePage.HasMore)
	}
	liveEvent := trainMCPFrameMatchesRaw(t, liveFrame, livePage.Events[0], reconnectActive.SubscriptionID, "live event after reconnect")
	if liveEvent.ID != liveID || liveEvent.Type != "target_paused" {
		t.Fatalf("live event = %+v, want target_paused id %d", liveEvent, liveID)
	}
	seen[liveID]++
	if seen[liveID] != 1 {
		t.Errorf("live event %d delivered %d times, want once", liveID, seen[liveID])
	}
	receivedIDs = append(receivedIDs, liveID)

	tail, pages := trainMCPAllEventsPaged(t, f, project, "main", lastSeen, 2)
	if len(tail) != len(receivedIDs) {
		t.Fatalf("train.events tail = %d events, want %d (pages=%d)", len(tail), len(receivedIDs), pages)
	}
	if pages < 2 {
		t.Fatalf("train.events tail pages = %d, want at least 2 at limit 2", pages)
	}
	wantRaw := make([]json.RawMessage, 0, len(missedPage.Events)+1)
	wantRaw = append(wantRaw, missedPage.Events...)
	wantRaw = append(wantRaw, livePage.Events...)
	for i, raw := range tail {
		event := trainMCPDecodeRawEvent(t, raw)
		if event.ID <= lastSeen {
			t.Errorf("train.events tail event %d id = %d is not after last seen %d", i, event.ID, lastSeen)
		}
		if event.ID != receivedIDs[i] {
			t.Errorf("train.events tail event %d id = %d, want delivered id %d", i, event.ID, receivedIDs[i])
		}
		if got, want := trainMCPCanonicalJSON(t, raw, "train.events tail raw"),
			trainMCPCanonicalJSON(t, wantRaw[i], "delivered raw"); got != want {
			t.Errorf("train.events tail event %d payload = %s, want %s", i, got, want)
		}
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("event %d was delivered %d times, want once", id, count)
		}
	}
	if err := reconnect.Close(); err != nil {
		t.Fatalf("closing reconnected stream: %v", err)
	}
}

// TestMCPEventStreamTrimmedEventAndEventsPages checks an oversized tag is
// omitted from a trimmed subscription event while train.events pages return
// the full tag and reconnect still delivers live events.
func TestMCPEventStreamTrimmedEventAndEventsPages(t *testing.T) {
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
	branch := "train/main/events-large"
	head := wi436CreateBranch(t, f, project, base, branch, map[string]string{"events-large/large.txt": "large\n"})
	largeTag := "large-trim-" + strings.Repeat("x", 20*1024)
	submitted := trainMCPSubmit(t, f, project, map[string]any{
		"target": "main", "branch": branch, "head": head, "base": base,
		"tag": largeTag, "requested_by": trainMCPRequestedBy,
	})
	if submitted.SegmentID <= 0 || (submitted.State != "accepted" && submitted.State != "checking") {
		t.Fatalf("large submit = %+v, want accepted or checking", submitted)
	}
	trainMCPPause(t, f, project, "main", "trimmed-pause")
	trainMCPResume(t, f, project, "main", "trimmed-resume")
	latest := f.Status(project, "main").Cursor

	raws := trainMCPAllEventsRaw(t, f, project, "main")
	if len(raws) != 3 {
		t.Fatalf("events before subscription = %d, want 3", len(raws))
	}
	largeEvent, largeRaw := trainMCPFindRawByID(t, raws, submitted.Cursor)
	if largeEvent.Type != "segment_accepted" || largeEvent.SegmentID != submitted.SegmentID {
		t.Fatalf("large event = %+v, want segment_accepted for segment %d", largeEvent, submitted.SegmentID)
	}
	if len(largeRaw) <= 16*1024 {
		t.Fatalf("large stored event size = %d, want more than 16 KiB", len(largeRaw))
	}
	if largeEvent.Tag != largeTag {
		t.Fatalf("large stored tag length = %d, want %d", len(largeEvent.Tag), len(largeTag))
	}
	largeStoredMap := trainMCPDecodeEventMap(t, largeRaw, "large stored event")
	if _, present := largeStoredMap["details_omitted"]; present {
		t.Fatal("large stored event carries details_omitted, want absent")
	}

	cursor := "0"
	stream := trainMCPOpenStream(t, trainMCPConnect(t, f), testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &cursor,
	})
	active := trainMCPExpectActive(t, stream, "0", false)
	frames := trainMCPReadUntilEventID(t, stream, strconv.FormatInt(latest, 10), active.SubscriptionID)
	if len(frames) != len(raws) {
		t.Fatalf("subscription delivered %d events, want %d", len(frames), len(raws))
	}
	rawByID := make(map[string]json.RawMessage, len(raws))
	for _, raw := range raws {
		event := trainMCPDecodeRawEvent(t, raw)
		rawByID[strconv.FormatInt(event.ID, 10)] = raw
	}
	allowedTrimmed := map[string]bool{
		"id": true, "type": true, "at": true, "target": true, "schema_version": true,
		"segment_id": true, "kind": true, "branch": true, "head": true, "reason": true,
		"next_base": true, "landed_at": true, "duration_seconds": true,
		"accepted_failure": true, "fixed_by": true, "details_omitted": true,
	}
	largeDelivered := false
	for i, frame := range frames {
		if frame.SubscriptionID != active.SubscriptionID {
			t.Errorf("trimmed event %d subscription id = %q, want %q", i, frame.SubscriptionID, active.SubscriptionID)
		}
		raw, ok := rawByID[frame.Event.EventID]
		if !ok {
			t.Fatalf("subscription event %d id %q is absent from train.events", i, frame.Event.EventID)
		}
		if frame.Event.EventID == strconv.FormatInt(largeEvent.ID, 10) {
			largeDelivered = true
			if len(frame.Event.Data) >= 16*1024 {
				t.Errorf("trimmed event size = %d, want below 16 KiB", len(frame.Event.Data))
			}
			if frame.Event.Cursor != strconv.FormatInt(largeEvent.ID, 10) {
				t.Errorf("trimmed event cursor = %q, want %d", frame.Event.Cursor, largeEvent.ID)
			}
			payload := trainMCPDecodeEventMap(t, frame.Event.Data, "trimmed event")
			omitted, ok := payload["details_omitted"].(bool)
			if !ok || !omitted {
				t.Errorf("trimmed event details_omitted = %#v, want true", payload["details_omitted"])
			}
			if _, present := payload["tag"]; present {
				t.Errorf("trimmed event still carries tag: %s", frame.Event.Data)
			}
			for key := range payload {
				if !allowedTrimmed[key] {
					t.Errorf("trimmed event carries disallowed field %q: %s", key, frame.Event.Data)
				}
			}
			for _, required := range []string{"id", "type", "at", "target", "schema_version"} {
				if _, present := payload[required]; !present {
					t.Errorf("trimmed event lacks required field %q: %s", required, frame.Event.Data)
				}
			}
			continue
		}
		trainMCPFrameMatchesRaw(t, frame, raw, active.SubscriptionID, fmt.Sprintf("trimmed-page event %d", i))
	}
	if !largeDelivered {
		t.Fatal("subscription did not deliver the large segment_accepted event")
	}

	var pages []trainMCPEventPage
	var pageRaws []json.RawMessage
	cursorID := int64(0)
	for cursorID < latest {
		page := trainMCPEventsPage(t, f, project, "main", cursorID, latest, 1)
		if len(page.Events) != 1 {
			t.Fatalf("train.events page %d returned %d events, want 1", len(pages)+1, len(page.Events))
		}
		event := trainMCPDecodeRawEvent(t, page.Events[0])
		if event.ID <= cursorID {
			t.Fatalf("train.events page %d event id %d is not after cursor %d", len(pages)+1, event.ID, cursorID)
		}
		if page.NextCursor != event.ID {
			t.Fatalf("train.events page %d next_cursor = %d, want %d", len(pages)+1, page.NextCursor, event.ID)
		}
		cursorID = page.NextCursor
		pages = append(pages, page)
		pageRaws = append(pageRaws, page.Events[0])
		if len(pages) > 10 {
			t.Fatalf("train.events paging did not finish after %d pages", len(pages))
		}
	}
	if len(pages) != 3 {
		t.Fatalf("train.events pages = %d, want 3 at limit 1", len(pages))
	}
	if !pages[0].HasMore || !pages[1].HasMore || pages[2].HasMore {
		t.Fatalf("train.events has_more = [%v %v %v], want [true true false]", pages[0].HasMore, pages[1].HasMore, pages[2].HasMore)
	}
	fullEvent := trainMCPDecodeRawEvent(t, pageRaws[0])
	if fullEvent.ID != largeEvent.ID {
		t.Fatalf("first train.events page event id = %d, want large event %d", fullEvent.ID, largeEvent.ID)
	}
	if fullEvent.Tag != largeTag {
		t.Fatalf("first train.events page tag length = %d, want %d", len(fullEvent.Tag), len(largeTag))
	}
	firstPageMap := trainMCPDecodeEventMap(t, pageRaws[0], "first train.events page")
	if _, present := firstPageMap["details_omitted"]; present {
		t.Fatal("first train.events page carries details_omitted, want absent")
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing trimmed stream: %v", err)
	}

	reconnectCursor := strconv.FormatInt(latest, 10)
	reconnect := trainMCPOpenStream(t, trainMCPConnect(t, f), testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &reconnectCursor,
	})
	reconnectActive := trainMCPExpectActive(t, reconnect, reconnectCursor, false)
	trainMCPPause(t, f, project, "main", "trimmed-after-reconnect")
	liveID := f.Status(project, "main").Cursor
	if liveID <= latest {
		t.Fatalf("live cursor after trimmed reconnect = %d, want after %d", liveID, latest)
	}
	liveFrame := trainMCPNextEvent(t, reconnect)
	liveRawEvents := trainMCPAllEventsRaw(t, f, project, "main")
	_, liveRaw := trainMCPFindRawByID(t, liveRawEvents, liveID)
	liveEvent := trainMCPFrameMatchesRaw(t, liveFrame, liveRaw, reconnectActive.SubscriptionID, "live event after trimmed reconnect")
	if liveEvent.Type != "target_paused" {
		t.Fatalf("live event after trimmed reconnect = %+v, want target_paused", liveEvent)
	}
	if err := reconnect.Close(); err != nil {
		t.Fatalf("closing trimmed reconnect stream: %v", err)
	}
}

func trainMCPWritableDB(t *testing.T, f *trainFixture) *sql.DB {
	t.Helper()
	path := filepath.Join(f.dataDir, "state.db")
	db, err := sql.Open("sqlite", dbtx.DSN(path))
	if err != nil {
		t.Fatalf("opening writable database %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("closing writable database: %v", err)
		}
	})
	return db
}

// TestMCPEventStreamCursorExpiredAndCleanedPosition checks a cleaned cursor is
// reported truncated at the cleaned position, resuming there is not truncated,
// and train.events still reports cursor-expired for the old cursor.
func TestMCPEventStreamCursorExpiredAndCleanedPosition(t *testing.T) {
	const project = "example/project"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.PollInterval = time.Hour
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	trainMCPStartProject(t, f, project, "main")
	trainMCPPause(t, f, project, "main", "cursor-before-retention")
	lastSeen := f.Status(project, "main").Cursor
	if lastSeen <= 0 {
		t.Fatalf("first event cursor = %d, want positive", lastSeen)
	}
	trainMCPResume(t, f, project, "main", "cursor-missed-before-cleanup")
	latestBeforeCleanup := f.Status(project, "main").Cursor
	if latestBeforeCleanup <= lastSeen {
		t.Fatalf("latest cursor before cleanup = %d, want after first event %d", latestBeforeCleanup, lastSeen)
	}

	// Cleanup runs on the real clock in the L3 process, so persist the same
	// state a cleanup round leaves: old events removed and the cleaned cursor
	// raised to the highest removed id.
	var repo string
	if err := f.DB().QueryRow(`SELECT repo FROM train_targets WHERE target = ?`, "main").Scan(&repo); err != nil {
		t.Fatalf("reading repo key for main: %v", err)
	}
	db := trainMCPWritableDB(t, f)
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("starting cleanup simulation transaction: %v", err)
	}
	if _, err := tx.Exec(`DELETE FROM train_events WHERE repo = ? AND target = ? AND id <= ?`, repo, "main", latestBeforeCleanup); err != nil {
		_ = tx.Rollback()
		t.Fatalf("deleting cleaned events: %v", err)
	}
	if _, err := tx.Exec(`UPDATE train_targets SET cleaned_event_id = ? WHERE repo = ? AND target = ?`, latestBeforeCleanup, repo, "main"); err != nil {
		_ = tx.Rollback()
		t.Fatalf("raising cleaned_event_id: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("committing cleanup simulation: %v", err)
	}
	if remaining := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_events"); remaining != 0 {
		t.Fatalf("events after cleanup simulation = %d, want 0", remaining)
	}
	var cleanedEventID, lastCursor int64
	if err := f.DB().QueryRow(`SELECT cleaned_event_id, last_cursor FROM train_targets WHERE repo = ? AND target = ?`, repo, "main").Scan(&cleanedEventID, &lastCursor); err != nil {
		t.Fatalf("reading cleaned cursor state: %v", err)
	}
	if cleanedEventID != latestBeforeCleanup || lastCursor != latestBeforeCleanup {
		t.Fatalf("target cleaned_event_id=%d last_cursor=%d, want both %d", cleanedEventID, lastCursor, latestBeforeCleanup)
	}
	C := cleanedEventID

	expiredPath := trainMCPEventsPath("main", trainMCPEventsQuery(project, lastSeen, 0, 10))
	expiredRes := f.Request(http.MethodGet, expiredPath, nil, nil)
	doc := wi436RequireProblemDocument(t, expiredRes, apperr.CursorExpired)
	var expiredBody struct {
		OldestSupportedCursor int64 `json:"oldest_supported_cursor"`
		LatestCursor          int64 `json:"latest_cursor"`
	}
	if err := json.Unmarshal(expiredRes.Body, &expiredBody); err != nil {
		t.Fatalf("decoding cursor-expired problem %s: %v", expiredRes.Body, err)
	}
	if expiredBody.OldestSupportedCursor != C || expiredBody.LatestCursor != latestBeforeCleanup {
		t.Fatalf("cursor-expired oldest=%d latest=%d, want %d and %d",
			expiredBody.OldestSupportedCursor, expiredBody.LatestCursor, C, latestBeforeCleanup)
	}
	if doc.Detail == "" {
		t.Error("cursor-expired problem detail is empty")
	}

	session := trainMCPConnect(t, f)
	staleText := strconv.FormatInt(lastSeen, 10)
	stale := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &staleText,
	})
	staleActive := trainMCPExpectActive(t, stale, strconv.FormatInt(C, 10), true)

	cText := strconv.FormatInt(C, 10)
	resumed := trainMCPOpenStream(t, session, testkit.EventsStreamOptions{
		Name:      trainMCPEventName,
		Arguments: map[string]any{"project": project, "target": "main"},
		Cursor:    &cText,
	})
	resumedActive := trainMCPExpectActive(t, resumed, cText, false)

	trainMCPPause(t, f, project, "main", "cursor-after-cleanup")
	newID := f.Status(project, "main").Cursor
	if newID <= C {
		t.Fatalf("event after cleanup id = %d, want after %d", newID, C)
	}
	newPage := trainMCPEventsPage(t, f, project, "main", C, newID, 10)
	if len(newPage.Events) != 1 || newPage.HasMore {
		t.Fatalf("train.events after cleaned position = %d (has_more=%v), want 1", len(newPage.Events), newPage.HasMore)
	}
	newIDText := strconv.FormatInt(newID, 10)
	staleFrames := trainMCPReadUntilEventID(t, stale, newIDText, staleActive.SubscriptionID)
	if len(staleFrames) != 1 {
		t.Fatalf("stale subscription received %d events after resume, want 1", len(staleFrames))
	}
	staleEvent := trainMCPFrameMatchesRaw(t, staleFrames[0], newPage.Events[0], staleActive.SubscriptionID, "event after cleaned cursor")
	if staleEvent.ID != newID || staleEvent.Type != "target_paused" {
		t.Fatalf("event after cleaned cursor = %+v, want target_paused id %d", staleEvent, newID)
	}
	resumedFrames := trainMCPReadUntilEventID(t, resumed, newIDText, resumedActive.SubscriptionID)
	if len(resumedFrames) != 1 {
		t.Fatalf("resumed subscription received %d events, want 1", len(resumedFrames))
	}
	trainMCPFrameMatchesRaw(t, resumedFrames[0], newPage.Events[0], resumedActive.SubscriptionID, "event after resumed cleaned cursor")
	if err := stale.Close(); err != nil {
		t.Fatalf("closing stale cursor stream: %v", err)
	}
}

// TestMCPEventStreamSlowConsumer checks a blocked raw consumer keeps the
// service responsive, ends around the 30-second write timeout, logs no ERROR
// after startup and does not block later subscriptions.
func TestMCPEventStreamSlowConsumer(t *testing.T) {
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
	trainMCPShrinkServerSendBuffer(t, f, trainMCPSlowConsumerSendBuffer)
	burst := trainMCPSlowConsumerBurstEvents
	trainMCPBurstPauseResume(t, f, project, "main", burst)
	latest := f.Status(project, "main").Cursor
	if latest < int64(burst) {
		t.Fatalf("latest cursor after burst = %d, want at least %d", latest, burst)
	}

	started := time.Now()
	slowCursor := "0"
	rawConn, rawResponse, _, active := trainMCPDialRawStream(t, f, project, "main", &slowCursor, 4096)
	if active.Cursor != "0" || active.Truncated {
		t.Fatalf("slow consumer active = %+v, want cursor 0 not truncated", active)
	}
	pid := trainMCPRuntimePID(t, f)
	serverPort := rawConn.RemoteAddr().(*net.TCPAddr).Port
	clientPort := rawConn.LocalAddr().(*net.TCPAddr).Port
	inode, open := trainMCPServerConnectionInode(t, pid, serverPort, clientPort)
	if !open {
		t.Fatalf("slow consumer connection %d -> %d was not open on the server", serverPort, clientPort)
	}
	t.Cleanup(func() {
		_ = rawResponse.Body.Close()
		_ = rawConn.Close()
	})

	stopStatus := make(chan struct{})
	statusDone := make(chan struct{})
	var stopOnce sync.Once
	var statusMu sync.Mutex
	statusChecks := 0
	var statusFailures []string
	go func() {
		defer close(statusDone)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopStatus:
				return
			case <-ticker.C:
			}
			startedCheck := time.Now()
			path := trainFixtureProjectPath("/api/v1/trains/main/status", project)
			res, err := f.DoRequest(http.MethodGet, path, nil, nil)
			elapsed := time.Since(startedCheck)
			statusMu.Lock()
			statusChecks++
			switch {
			case err != nil:
				statusFailures = append(statusFailures, fmt.Sprintf("train.status error: %v", err))
			case res.Status != http.StatusOK:
				statusFailures = append(statusFailures, fmt.Sprintf("train.status code = %d body=%s", res.Status, res.Body))
			case elapsed > 5*time.Second:
				statusFailures = append(statusFailures, fmt.Sprintf("train.status took %s", elapsed))
			default:
				var decoded train.StatusResponse
				if err := json.Unmarshal(res.Body, &decoded); err != nil || decoded.Target != "main" {
					statusFailures = append(statusFailures, fmt.Sprintf("train.status body = %s (err %v)", res.Body, err))
				}
			}
			statusMu.Unlock()
		}
	}()
	stopStatusPolling := func() {
		stopOnce.Do(func() {
			close(stopStatus)
			<-statusDone
		})
	}
	defer stopStatusPolling()

	lowerBound := trainMCPSubscriptionWriteTimeout - 10*time.Second
	upperBound := trainMCPSubscriptionWriteTimeout + 15*time.Second
	trainMCPRequireServerConnectionClosed(t, pid, inode, upperBound)
	elapsed := time.Since(started)
	stopStatusPolling()
	if elapsed < lowerBound || elapsed >= upperBound {
		t.Fatalf("slow consumer subscription ended after %s, want around %s between %s and %s",
			elapsed, trainMCPSubscriptionWriteTimeout, lowerBound, upperBound)
	}
	statusMu.Lock()
	checks := statusChecks
	failures := append([]string(nil), statusFailures...)
	statusMu.Unlock()
	if checks == 0 {
		t.Fatal("train.status was never polled while the slow consumer was blocked")
	}
	if len(failures) > 0 {
		t.Fatalf("train.status failures while slow consumer was blocked:\n%s", strings.Join(failures, "\n"))
	}

	lines := trainMCPLogLines(t, f)
	for _, line := range lines {
		var record trainMCPLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		if strings.EqualFold(record.Level, "ERROR") {
			t.Errorf("devflow.log wrote ERROR during slow consumer: %s", line)
		}
	}
	if got := trainMCPLogCount(t, f, "INFO", trainMCPEndedLog); got <= endedBefore {
		t.Fatalf("slow consumer did not log subscription end: ended=%d, baseline=%d", got, endedBefore)
	}
	foundWriteFailure := false
	start := min(logBaseline, len(lines))
	for _, line := range lines[start:] {
		var record trainMCPLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		if strings.EqualFold(record.Level, "INFO") && record.Msg == trainMCPEndedLog && record.Reason == "write_failed" {
			foundWriteFailure = true
			break
		}
	}
	if !foundWriteFailure {
		t.Fatalf("devflow.log lacks an INFO subscription end with write_failed after slow consumer; lines:\n%s", strings.Join(lines[start:], "\n"))
	}

	session := trainMCPConnect(t, f)
	stream := trainMCPOpenStream(t, session, trainMCPStreamOptions(project, "main"))
	freshActive := trainMCPExpectActive(t, stream, strconv.FormatInt(latest, 10), false)
	trainMCPPause(t, f, project, "main", "after-slow-consumer")
	newCursor := f.Status(project, "main").Cursor
	if newCursor <= latest {
		t.Fatalf("new cursor after slow consumer = %d, want after %d", newCursor, latest)
	}
	frame := trainMCPNextEvent(t, stream)
	newPage := trainMCPEventsPage(t, f, project, "main", latest, newCursor, 10)
	if len(newPage.Events) != 1 || newPage.HasMore {
		t.Fatalf("train.events after slow consumer = %d events (has_more=%v), want 1", len(newPage.Events), newPage.HasMore)
	}
	event := trainMCPFrameMatchesRaw(t, frame, newPage.Events[0], freshActive.SubscriptionID, "event after slow consumer")
	if event.Type != "target_paused" {
		t.Fatalf("event after slow consumer = %+v, want target_paused", event)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("closing stream after slow consumer: %v", err)
	}
}
