package train

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

type l2UnknownSegment struct {
	ID     int64
	Base   string
	Head   string
	Branch string
	PR     int
}

type l2UnknownAbortStats struct {
	SyncStatus     int
	PatchCalls     int32
	HeadBadGateway int
}

func l2UnknownCount(t *testing.T, h *testkit.Harness, query string, args ...any) int64 {
	t.Helper()
	return l2RetCount(t, h, query, args...)
}

// l2UnknownPendingLandCount reads the internal train_actions table through
// read-only SQL to verify pending land persistence; it is an internal storage
// contract assertion, not a session wait.
func l2UnknownPendingLandCount(t *testing.T, h *testkit.Harness, target string) int64 {
	t.Helper()
	return l2UnknownCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE target = ? AND kind = ? AND status = ?", target, "land", "pending")
}

func l2UnknownPRForSegment(t *testing.T, h *testkit.Harness, target string, id int64) int {
	t.Helper()
	view := l2TrainGetStatus(t, h, target)
	segment := l2TrainFindSegment(t, view, id)
	if segment.CheckPR == nil || *segment.CheckPR <= 0 {
		t.Fatalf("segment %d check_pr = %v, want positive", id, segment.CheckPR)
	}
	return *segment.CheckPR
}

func l2UnknownTriggerAbort(t *testing.T, h *testkit.Harness, target string, seg l2UnknownSegment) l2UnknownAbortStats {
	t.Helper()
	headRefPath := fmt.Sprintf("/repos/%s/git/ref/heads/%s", l2TrainProject, target)
	var abortActive atomic.Bool
	abortActive.Store(true)
	var patchCalls atomic.Int32
	patchStarted := make(chan struct{})
	var patchStartedOnce sync.Once
	h.GitHub().AbortAt("PATCH /repos/{owner}/{repo}/git/refs/heads/{branch}", fakegithub.HookAfter, func() bool {
		if !abortActive.Load() {
			return false
		}
		n := patchCalls.Add(1)
		if n == 1 {
			h.GitHub().Inject(fakegithub.Fault{
				Endpoint: "GET " + headRefPath,
				Status:   http.StatusBadGateway,
				Times:    1,
			})
			h.GitHub().Inject(fakegithub.Fault{
				Endpoint: "GET " + headRefPath,
				Status:   http.StatusForbidden,
				Body:     `{"message":"Forbidden"}`,
				Times:    1,
			})
			patchStartedOnce.Do(func() { close(patchStarted) })
		}
		return n <= 3
	})
	defer func() {
		abortActive.Store(false)
		h.GitHub().ClearFaults()
	}()

	result, _ := l2TrainStartRequest(t, h, http.MethodPost, l2TrainTargetPath(target, "/sync"), "")
	select {
	case <-patchStarted:
	case <-time.After(l2TrainHangTimeout):
		t.Fatal("timed out waiting for PATCH hook")
	}
	clockStart := h.Clock().Now()
	advanceLimit := clockStart.Add(16 * time.Second)
	var initial l2TrainHTTPResult
	h.WaitFor("initial train.sync result", func() bool {
		select {
		case initial = <-result:
			return true
		default:
		}
		inFlight := false
		for _, request := range h.GitHub().Requests() {
			if request.Status == 0 {
				inFlight = true
				break
			}
		}
		if !inFlight && h.Clock().Now().Before(advanceLimit) {
			h.Clock().Advance(100 * time.Millisecond)
		}
		return false
	})
	if initial.err != nil {
		t.Fatalf("initial train.sync transport error: %v", initial.err)
	}
	if initial.status != http.StatusOK && initial.status != http.StatusGatewayTimeout {
		t.Fatalf("initial train.sync status = %d, body=%s, want 200 or 504", initial.status, initial.body)
	}
	h.WaitTrainIdle()

	requests := h.GitHub().Requests()
	badGateways := 0
	for _, request := range requests {
		if request.Method == http.MethodGet && request.Path == headRefPath && request.Status == http.StatusBadGateway {
			badGateways++
		}
	}
	if patchCalls.Load() == 0 {
		t.Errorf("interrupted PATCH requests = %d, want at least 1", patchCalls.Load())
	}
	if badGateways == 0 {
		t.Errorf("502 GET head requests = %d, want at least 1", badGateways)
	}
	if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
		t.Fatalf("segment state after broken push = %q, want passed", state)
	}
	if pending := l2UnknownPendingLandCount(t, h, target); pending != 1 {
		t.Fatalf("pending land intents after broken push = %d, want 1", pending)
	}
	return l2UnknownAbortStats{SyncStatus: initial.status, PatchCalls: patchCalls.Load(), HeadBadGateway: badGateways}
}

func l2UnknownCreateUnknownLanding(t *testing.T, h *testkit.Harness, target string) l2UnknownSegment {
	t.Helper()
	base := l2TrainPrepareTarget(t, h, target)
	branch := "train/main/unknown-landing"
	seg := l2UnknownSegment{Base: base, Branch: branch}
	seg.ID, seg.Head, seg.PR = l2TrainCreateCheckingSegment(t, h, target, branch, base, "unknown-landing", nil)
	l2TrainScriptPassedRun(t, h, seg.Head, seg.PR, 5101, 5102, 5103)
	l2UnknownTriggerAbort(t, h, target, seg)
	return seg
}

func l2UnknownSubmitUrgent(t *testing.T, h *testkit.Harness, target, branch, head, base, reason string) (l2TrainHTTPResult, map[string]any, []byte) {
	t.Helper()
	return l2TrainDoJSONResult(t, h, http.MethodPost, "/api/v1/trains/submit", map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"requested_by": "tester",
		"mode":         "urgent",
		"reason":       reason,
	})
}

func l2UnknownAssertProblem(t *testing.T, res l2TrainHTTPResult, document map[string]any, body []byte, wantStatus int, wantTitle string) {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("problem status = %d, want %d; body=%s", res.status, wantStatus, body)
	}
	if got := res.header.Get("Content-Type"); !strings.HasPrefix(got, "application/problem+json") {
		t.Fatalf("problem Content-Type = %q, want application/problem+json; body=%s", got, body)
	}
	if got, _ := document["type"].(string); got != "urn:devflow:invalid-state" {
		t.Fatalf("problem type = %q, want urn:devflow:invalid-state; body=%s", got, body)
	}
	if got, _ := document["title"].(string); got != wantTitle {
		t.Fatalf("problem title = %q, want %q; body=%s", got, wantTitle, body)
	}
	if got := l2TrainRequireIntField(t, document, "status"); got != int64(wantStatus) {
		t.Fatalf("problem document status = %d, want %d; body=%s", got, wantStatus, body)
	}
}

// l2UnknownEventsSince reads public event content through observe.changes from
// the given cursor, following pages until the response is complete.
func l2UnknownEventsSince(t *testing.T, h *testkit.Harness, target string, cursor int64) []trainapi.Event {
	t.Helper()
	events := make([]trainapi.Event, 0)
	for {
		page := l2TrainObserveChangesPage(t, h, l2TrainProject, target, cursor)
		for _, change := range page.Events {
			events = append(events, change.event(t))
		}
		if !page.HasMore {
			return events
		}
		if page.NextCursor <= cursor && len(page.Events) == 0 {
			t.Fatalf("train l2: observe.changes cursor %d did not advance for %s", cursor, target)
		}
		cursor = page.NextCursor
	}
}

func l2UnknownRequireEventTypes(t *testing.T, events []trainapi.Event, want ...string) {
	t.Helper()
	if len(events) != len(want) {
		t.Fatalf("observe.changes events = %+v, want types %v", events, want)
	}
	for i, event := range events {
		if event.Type != want[i] {
			t.Fatalf("observe.changes event %d type = %q, want %q; events=%+v", i, event.Type, want[i], events)
		}
		if i > 0 && event.ID <= events[i-1].ID {
			t.Fatalf("observe.changes event ids not strictly increasing: %+v", events)
		}
	}
}

func l2UnknownCompareRequests(h *testkit.Harness) int {
	count := 0
	for _, request := range h.GitHub().Requests() {
		if request.Method == http.MethodGet && strings.Contains(request.Path, "/compare/") {
			count++
		}
	}
	return count
}

// TestUnknownLandingEndToEnd checks a lost PATCH response leaves the landing
// unknown, refuses cancel, and train.sync verifies it.
func TestUnknownLandingEndToEnd(t *testing.T) {
	h := l2TrainStart(t, nil)
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	base := l2TrainPrepareTarget(t, h, "main")
	branch := "train/main/unknown-landing"
	seg := l2UnknownSegment{Base: base, Branch: branch}
	seg.ID, seg.Head, seg.PR = l2TrainCreateCheckingSegment(t, h, "main", branch, base, "unknown-landing", nil)
	l2TrainScriptPassedRun(t, h, seg.Head, seg.PR, 5101, 5102, 5103)
	l2UnknownTriggerAbort(t, h, "main", seg)

	res, document, body := l2TrainDoJSONResult(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", seg.ID), map[string]any{
		"reason": "stop", "requested_by": "tester",
	})
	l2UnknownAssertProblem(t, res, document, body, http.StatusConflict, "landing result is unknown")
	if got := l2TrainRequireIntField(t, document, "landing_segment_id"); got != seg.ID {
		t.Errorf("cancel landing_segment_id = %d, want %d", got, seg.ID)
	}
	detail, _ := document["detail"].(string)
	if !strings.Contains(detail, "the segment was not cancelled") || !strings.Contains(detail, "Call train.sync") ||
		!strings.Contains(detail, "call train.pause") || !strings.Contains(detail, "about 45 seconds") {
		t.Errorf("cancel detail = %q, want explanation with sync and 45 second pause instructions", detail)
	}
	if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
		t.Fatalf("segment state after refused cancel = %q, want passed", state)
	}

	urgentBranch := "train/main/unknown-landing-urgent"
	urgentHead := l2TrainCreateBranch(t, h, urgentBranch, base, map[string]string{"src/unknown-landing-urgent.txt": "urgent\n"})
	res, document, body = l2UnknownSubmitUrgent(t, h, "main", urgentBranch, urgentHead, base, "urgent during unknown landing")
	l2UnknownAssertProblem(t, res, document, body, http.StatusConflict, "landing result is unknown")
	if got := l2TrainRequireIntField(t, document, "landing_segment_id"); got != seg.ID {
		t.Errorf("urgent landing_segment_id = %d, want %d", got, seg.ID)
	}
	detail, _ = document["detail"].(string)
	if !strings.Contains(detail, "the submission was not accepted") || !strings.Contains(detail, "wait about 45 seconds") ||
		!strings.Contains(detail, "cancel the segment") {
		t.Errorf("urgent detail = %q, want explanation with 45 second pause and cancel instructions", detail)
	}
	if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
		t.Fatalf("segment state after refused urgent submit = %q, want passed", state)
	}

	status, document, body := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/pause"), map[string]any{
		"reason": "maintenance", "requested_by": "tester",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.pause while unknown status = %d, body=%s, want 200", status, body)
	}
	if state, _ := document["state"].(string); state != "paused" {
		t.Errorf("pause state = %q, want paused; body=%s", state, body)
	}
	if got := l2TrainRequireIntField(t, document, "landing_segment_id"); got != seg.ID {
		t.Errorf("pause landing_segment_id = %d, want %d", got, seg.ID)
	}
	pausedNotice := l2TrainWaitNotification(t, h, observer, "target-paused", l2TrainProject, "main", nil)
	status, document, body = l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/resume"), map[string]any{
		"reason": "verification", "requested_by": "tester",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.resume after pause status = %d, body=%s, want 200", status, body)
	}
	if state, _ := document["state"].(string); state != "running" {
		t.Errorf("resume state = %q, want running; body=%s", state, body)
	}
	resumedNotice := l2TrainWaitNotification(t, h, observer, "target-resumed", l2TrainProject, "main", nil)

	h.Clock().Advance(20 * time.Second)
	l2TrainSync(t, h, "main")
	l2TrainWaitSegmentState(t, h, seg.ID, "landed")
	events := l2TrainTargetEvents(t, h, "main")
	landedEvents := 0
	var pausedEventID, resumedEventID int64
	for _, event := range events {
		switch event.Type {
		case "segment_landed":
			if event.SegmentID == seg.ID {
				landedEvents++
			}
		case "target_paused":
			pausedEventID = event.ID
		case "target_resumed":
			resumedEventID = event.ID
		case "segment_voided", "target_changed_externally":
			t.Errorf("unexpected %s event: %+v", event.Type, event)
		}
	}
	if landedEvents != 1 {
		t.Errorf("segment_landed events for %d = %d, want 1", seg.ID, landedEvents)
	}
	if pausedEventID <= 0 || pausedNotice.Train == nil || pausedNotice.Train.EventID != pausedEventID {
		t.Errorf("target_paused event id %d and target-paused notification = %+v, want matching event_id", pausedEventID, pausedNotice.Train)
	}
	if resumedEventID <= 0 || resumedNotice.Train == nil || resumedNotice.Train.EventID != resumedEventID {
		t.Errorf("target_resumed event id %d and target-resumed notification = %+v, want matching event_id", resumedEventID, resumedNotice.Train)
	}

	res, document, body = l2TrainDoJSONResult(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", seg.ID), map[string]any{
		"reason": "stop again", "requested_by": "tester",
	})
	l2UnknownAssertProblem(t, res, document, body, http.StatusConflict, "segment already landed")
	if _, ok := document["landing_segment_id"]; ok {
		t.Errorf("second cancel response unexpectedly carries landing_segment_id: %s", body)
	}
}

// TestUnknownLandingUrgentSubmitResponses checks urgent inserts relative to an
// unknown landing segment.
func TestUnknownLandingUrgentSubmitResponses(t *testing.T) {
	t.Run("insertion after unknown landing returns 409 without voiding", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		seg := l2UnknownCreateUnknownLanding(t, h, "main")
		urgentBranch := "train/main/unknown-urgent-before"
		urgentHead := l2TrainCreateBranch(t, h, urgentBranch, seg.Base, map[string]string{"urgent/before.txt": "urgent\n"})
		res, document, body := l2UnknownSubmitUrgent(t, h, "main", urgentBranch, urgentHead, seg.Base, "hotfix")
		l2UnknownAssertProblem(t, res, document, body, http.StatusConflict, "landing result is unknown")
		if got := l2TrainRequireIntField(t, document, "landing_segment_id"); got != seg.ID {
			t.Errorf("urgent landing_segment_id = %d, want %d", got, seg.ID)
		}
		if detail, _ := document["detail"].(string); !strings.Contains(detail, "the submission was not accepted") {
			t.Errorf("urgent detail = %q, want refusal detail", detail)
		}
		if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
			t.Errorf("unknown landing segment = state %q, want passed", state)
		}
		view := l2TrainGetStatus(t, h, "main")
		if len(view.Segments) != 1 || view.Segments[0].SegmentID != seg.ID || view.Segments[0].State != "passed" {
			t.Errorf("open segments = %+v, want only the unknown landing segment", view.Segments)
		}
		if pending := l2UnknownPendingLandCount(t, h, "main"); pending != 1 {
			t.Errorf("pending land actions = %d, want one", pending)
		}
		// Read-only SQL verifies the internal train_segments row count; no
		// second segment row was persisted for the rejected urgent insert.
		if total := l2UnknownCount(t, h, "SELECT COUNT(*) FROM train_segments"); total != 1 {
			t.Errorf("segments = %d, want 1", total)
		}
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type == "segment_voided" {
				t.Errorf("unexpected segment_voided event: %+v", event)
			}
		}
	})

	t.Run("insertion at unknown segment head is accepted and idempotent", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		seg := l2UnknownCreateUnknownLanding(t, h, "main")
		urgentBranch := "train/main/unknown-urgent-after"
		urgentHead := l2TrainCreateBranch(t, h, urgentBranch, seg.Head, map[string]string{"urgent/after.txt": "urgent\n"})
		res, document, body := l2UnknownSubmitUrgent(t, h, "main", urgentBranch, urgentHead, seg.Head, "hotfix")
		if res.status != http.StatusOK {
			t.Fatalf("urgent submit status = %d, want 200; body=%s", res.status, body)
		}
		firstID := l2TrainRequireIntField(t, document, "segment_id")
		if state, _ := document["state"].(string); state != "accepted" {
			t.Fatalf("urgent submit state = %q, want accepted; body=%s", state, body)
		}
		state := l2TrainGetSegment(t, h, firstID).State
		if state != "accepted" && state != "checking" {
			t.Fatalf("urgent segment state = %q, want accepted or checking", state)
		}
		if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
			t.Errorf("unknown landing segment = state %q, want passed", state)
		}
		if pending := l2UnknownPendingLandCount(t, h, "main"); pending != 1 {
			t.Errorf("pending land actions = %d, want one", pending)
		}
		countAccepted := func() int {
			count := 0
			for _, event := range l2TrainTargetEvents(t, h, "main") {
				if event.Type == "segment_voided" {
					t.Errorf("unexpected segment_voided event: %+v", event)
				}
				if event.Type == "segment_accepted" && event.SegmentID == firstID {
					count++
				}
			}
			return count
		}
		if count := countAccepted(); count != 1 {
			t.Fatalf("segment_accepted events for %d = %d, want 1", firstID, count)
		}
		res, document, body = l2UnknownSubmitUrgent(t, h, "main", urgentBranch, urgentHead, seg.Head, "hotfix")
		if res.status != http.StatusOK {
			t.Fatalf("idempotent urgent submit status = %d, want 200; body=%s", res.status, body)
		}
		if replayID := l2TrainRequireIntField(t, document, "segment_id"); replayID != firstID {
			t.Errorf("idempotent response segment_id = %d, want %d", replayID, firstID)
		}
		if voided, ok := document["voided_segments"].([]any); !ok || len(voided) != 0 {
			t.Errorf("idempotent response voided_segments = %#v, want empty", document["voided_segments"])
		}
		if count := countAccepted(); count != 1 {
			t.Errorf("segment_accepted events after idempotent submit = %d, want 1", count)
		}
	})
}

// TestUnknownLandingCancelLaterSegmentSucceeds checks cancelling a segment after
// an unknown landing segment succeeds.
func TestUnknownLandingCancelLaterSegmentSucceeds(t *testing.T) {
	h := l2TrainStart(t, nil)
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	seg := l2UnknownCreateUnknownLanding(t, h, "main")
	laterBranch := "train/main/unknown-later"
	laterHead := l2TrainCreateBranch(t, h, laterBranch, seg.Head, map[string]string{"later/file.txt": "later\n"})
	laterID := l2TrainSubmitSegment(t, h, "main", laterBranch, laterHead, seg.Head, "later")

	status, document, body := l2TrainDoJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", laterID), map[string]any{
		"reason": "drop later", "requested_by": "tester",
	})
	if status != http.StatusOK {
		t.Fatalf("cancel later segment status = %d, want 200; body=%s", status, body)
	}
	rawVoided, ok := document["voided_segments"].([]any)
	if !ok || len(rawVoided) != 1 {
		t.Fatalf("voided_segments = %#v, want [%d]", document["voided_segments"], laterID)
	}
	if gotID, ok := rawVoided[0].(json.Number); !ok || gotID.String() != fmt.Sprintf("%d", laterID) {
		t.Fatalf("voided_segments = %#v, want [%d]", document["voided_segments"], laterID)
	}
	if got := l2TrainStringField(t, document, "next_base"); got != seg.Head {
		t.Errorf("next_base = %q, want unknown segment head %q", got, seg.Head)
	}
	voidedNotice := l2TrainWaitNotification(t, h, observer, "segment-voided", l2TrainProject, "main", &laterID)
	l2TrainWaitSegmentState(t, h, laterID, "voided")
	if state := l2TrainGetSegment(t, h, seg.ID).State; state != "passed" {
		t.Errorf("unknown landing segment = state %q, want passed", state)
	}
	if state := l2TrainGetSegment(t, h, laterID).State; state != "voided" {
		t.Errorf("later segment = state %q, want voided", state)
	}
	events := l2TrainTargetEvents(t, h, "main")
	voidedEventID := int64(0)
	for _, event := range events {
		if event.Type == "segment_voided" && event.SegmentID == laterID {
			voidedEventID = event.ID
		}
	}
	if voidedEventID <= 0 || voidedNotice.Train == nil || voidedNotice.Train.EventID != voidedEventID {
		t.Errorf("segment_voided event id %d and segment-voided notification = %+v, want matching event_id", voidedEventID, voidedNotice.Train)
	}
	// Read-only SQL verifies internal cancellation persistence columns and
	// pending land intent retention; these are internal storage assertions.
	if ended := l2UnknownCount(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND ended IS NOT NULL", laterID); ended != 1 {
		t.Errorf("later segment ended rows = %d, want 1", ended)
	}
	if pending := l2UnknownPendingLandCount(t, h, "main"); pending != 1 {
		t.Errorf("pending land actions after later cancel = %d, want one", pending)
	}
}

// TestUnknownLandingPauseReportsSegmentID checks pause reports the unknown
// landing segment until resolution.
func TestUnknownLandingPauseReportsSegmentID(t *testing.T) {
	h := l2TrainStart(t, nil)
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	seg := l2UnknownCreateUnknownLanding(t, h, "main")
	pausePayload := map[string]any{"reason": "maintenance", "requested_by": "ops"}

	pause := func() (int, map[string]any, []byte) {
		return l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/pause"), pausePayload)
	}
	status, first, body := pause()
	if status != http.StatusOK {
		t.Fatalf("first pause status = %d, want 200; body=%s", status, body)
	}
	if state, _ := first["state"].(string); state != "paused" {
		t.Errorf("first pause state = %q, want paused", state)
	}
	if got := l2TrainRequireIntField(t, first, "landing_segment_id"); got != seg.ID {
		t.Errorf("first pause landing_segment_id = %d, want %d", got, seg.ID)
	}
	pausedNotice := l2TrainWaitNotification(t, h, observer, "target-paused", l2TrainProject, "main", nil)
	status, repeated, body := pause()
	if status != http.StatusOK {
		t.Fatalf("second pause status = %d, want 200; body=%s", status, body)
	}
	if got := l2TrainRequireIntField(t, repeated, "landing_segment_id"); got != seg.ID {
		t.Errorf("repeated pause landing_segment_id = %d, want %d", got, seg.ID)
	}
	pausedEvents := 0
	for _, event := range l2TrainTargetEvents(t, h, "main") {
		if event.Type == "target_paused" {
			pausedEvents++
		}
	}
	if pausedEvents != 1 {
		t.Fatalf("target_paused events after repeated pause = %d, want 1", pausedEvents)
	}

	h.Clock().Advance(20 * time.Second)
	l2TrainSync(t, h, "main")
	l2TrainWaitSegmentState(t, h, seg.ID, "landed")
	status, resolved, body := pause()
	if status != http.StatusOK {
		t.Fatalf("pause after resolution status = %d, want 200; body=%s", status, body)
	}
	if _, ok := resolved["landing_segment_id"]; ok {
		t.Errorf("resolved pause response = %s, want landing_segment_id absent", body)
	}
	events := l2TrainTargetEvents(t, h, "main")
	pausedIndex := -1
	landedIndex := -1
	pausedEventID := int64(0)
	for i, event := range events {
		switch event.Type {
		case "target_paused":
			pausedIndex = i
			pausedEventID = event.ID
		case "segment_landed":
			landedIndex = i
		case "segment_voided", "target_changed_externally":
			t.Errorf("unexpected event %s", event.Type)
		}
	}
	if pausedIndex < 0 || landedIndex < 0 || pausedIndex > landedIndex {
		t.Errorf("events = %+v, want target_paused before segment_landed", events)
	}
	if pausedNotice.Train == nil || pausedNotice.Train.EventID != pausedEventID {
		t.Errorf("target-paused notification train metadata = %+v, want event_id %d", pausedNotice.Train, pausedEventID)
	}
	// Read-only SQL verifies the internal event sequence has exactly one
	// target_paused row after the repeated pause; it is not a session wait.
	if pausedEvents := l2UnknownCount(t, h, "SELECT COUNT(*) FROM train_events WHERE type = ?", "target_paused"); pausedEvents != 1 {
		t.Errorf("target_paused rows = %d, want 1", pausedEvents)
	}
	if notices := l2TrainNotificationsFor(observer, "target-paused", l2TrainProject, "main", nil); len(notices) != 1 {
		t.Errorf("target-paused notifications after repeated pause = %+v, want 1", notices)
	}
}

// TestUnknownLandingLocalGitAncestry checks ancestry judgment prefers local git
// and falls back to GitHub compare when local commits are missing.
func TestUnknownLandingLocalGitAncestry(t *testing.T) {
	t.Run("local git ahead relation does not call compare", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		observer := l2TrainObserverFor(t, h, l2TrainProject)
		seg := l2UnknownCreateUnknownLanding(t, h, "main")
		observedBranch := "train/main/local-ahead-observed"
		observed := l2TrainCreateBranch(t, h, observedBranch, seg.Head, map[string]string{"local/ahead-observed.txt": "observed\n"})

		repo := h.Repo(l2TrainProject)
		h.WaitTrainIdle()
		if err := repo.UpdateRemoteRef("main", observed); err != nil {
			t.Fatalf("UpdateRemoteRef main to observed %s: %v", observed, err)
		}
		oldCursor := l2TrainObserveCursor(t, h, "main")
		compareBefore := l2UnknownCompareRequests(h)
		l2TrainSync(t, h, "main")

		if calls := l2UnknownCompareRequests(h) - compareBefore; calls != 0 {
			t.Errorf("CompareCommits calls = %d, want 0 when both commits are local", calls)
		}
		l2TrainWaitSegmentState(t, h, seg.ID, "landed")
		events := l2UnknownEventsSince(t, h, "main", oldCursor)
		l2UnknownRequireEventTypes(t, events, "segment_landed", "target_changed_externally")
		changed := events[1]
		if changed.Target != "main" || changed.PreviousHead != seg.Head || changed.NewHead != observed {
			t.Errorf("target_changed_externally event = %+v, want main head %s -> %s", changed, seg.Head, observed)
		}
		changedNotice := l2TrainWaitNotification(t, h, observer, "target-changed-externally", l2TrainProject, "main", nil)
		if changedNotice.Train == nil || changedNotice.Train.EventID != changed.ID {
			t.Errorf("target-changed-externally notification train metadata = %+v, want event_id %d", changedNotice.Train, changed.ID)
		}
		view := l2TrainGetStatus(t, h, "main")
		if view.TargetHead != observed || view.NextBase != observed || len(view.Segments) != 0 {
			t.Errorf("status after local ahead = head %s next_base %s segments %+v, want head %s", view.TargetHead, view.NextBase, view.Segments, observed)
		}
	})

	t.Run("local git behind relation stops within wait", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		base := l2TrainPrepareTarget(t, h, "main")
		repo := h.Repo(l2TrainProject)
		h.WaitTrainIdle()
		observedBranch := "train/main/local-behind-observed"
		observed := l2TrainCreateBranch(t, h, observedBranch, base, map[string]string{"local/behind-observed.txt": "observed\n"})
		segBranch := "train/main/local-behind"
		segHead := l2TrainCreateBranch(t, h, segBranch, observed, map[string]string{"local/behind-seg.txt": "segment\n"})
		id := l2TrainSubmitSegment(t, h, "main", segBranch, segHead, base, "local-behind")
		l2TrainSync(t, h, "main")
		l2TrainWaitCheckingWithPR(t, h, "main", id)
		pr := l2UnknownPRForSegment(t, h, "main", id)
		l2TrainScriptPassedRun(t, h, segHead, pr, 5201, 5202, 5203)
		seg := l2UnknownSegment{ID: id, Base: base, Head: segHead, Branch: segBranch, PR: pr}
		l2UnknownTriggerAbort(t, h, "main", seg)

		repo.ResetTarget(observed)
		oldCursor := l2TrainObserveCursor(t, h, "main")
		compareBefore := l2UnknownCompareRequests(h)
		l2TrainSync(t, h, "main")

		if calls := l2UnknownCompareRequests(h) - compareBefore; calls != 0 {
			t.Errorf("CompareCommits calls = %d, want 0", calls)
		}
		if state := l2TrainGetSegment(t, h, id).State; state != "passed" {
			t.Errorf("segment = %q, want passed", state)
		}
		if events := l2UnknownEventsSince(t, h, "main", oldCursor); len(events) != 0 {
			t.Errorf("observe.changes events = %+v, want none", events)
		}
	})

	t.Run("missing local commits fall back to compare", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		observer := l2TrainObserverFor(t, h, l2TrainProject)
		base := l2TrainPrepareTarget(t, h, "main")
		repo := h.Repo(l2TrainProject)
		other := repo.Clone("other")
		missingBranch := "train/main/missing-local"
		if _, err := repo.Git(other, "checkout", "-q", "-b", missingBranch, base); err != nil {
			t.Fatalf("creating missing branch in other clone: %v", err)
		}
		segHead := repo.Commit(other, map[string]string{"missing/segment.txt": "segment\n"})
		repo.Push(other, missingBranch)
		observedBranch := "missing-observed"
		if _, err := repo.Git(other, "checkout", "-q", "-b", observedBranch, base); err != nil {
			t.Fatalf("creating observed branch in other clone: %v", err)
		}
		observed := repo.Commit(other, map[string]string{"missing/observed.txt": "observed\n"})
		repo.Push(other, observedBranch)
		repo.ResetTarget(observed)

		// Seed the internal pending land state directly to exercise the missing
		// local commits fallback; these writes construct the fixture and do not
		// wait for or replace public event observation.
		var repoKey string
		if err := h.DB().Raw("SELECT repo FROM train_targets WHERE target = ? LIMIT 1", "main").Row().Scan(&repoKey); err != nil {
			t.Fatalf("querying repo key: %v", err)
		}
		now := h.Clock().Now().UTC()
		unknownAt := now.Add(-10 * time.Second)
		if err := h.DB().Exec(`INSERT INTO train_segments
			(repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repoKey, "main", missingBranch, "segment", base, segHead, "", "tester", "passed", now).Error; err != nil {
			t.Fatalf("seeding passed segment: %v", err)
		}
		var id int64
		if err := h.DB().Raw("SELECT id FROM train_segments WHERE repo = ? AND branch = ? AND ended IS NULL", repoKey, missingBranch).Row().Scan(&id); err != nil {
			t.Fatalf("loading seeded segment id: %v", err)
		}
		intent, err := json.Marshal(map[string]any{
			"target":     "main",
			"segment_id": id,
			"branch":     missingBranch,
			"base":       base,
			"head":       segHead,
			"sha":        segHead,
		})
		if err != nil {
			t.Fatalf("encoding land intent: %v", err)
		}
		result := fmt.Sprintf(`{"unknown_at":%q}`, unknownAt.Format(time.RFC3339Nano))
		if err := h.DB().Exec(`INSERT INTO train_actions
			(repo, target, kind, intent, result, status, created)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			repoKey, "main", "land", string(intent), result, "pending", unknownAt).Error; err != nil {
			t.Fatalf("seeding pending land action: %v", err)
		}
		if err := h.DB().Exec("UPDATE train_targets SET next_base = ? WHERE repo = ? AND target = ?", segHead, repoKey, "main").Error; err != nil {
			t.Fatalf("updating target next_base: %v", err)
		}

		oldCursor := l2TrainObserveCursor(t, h, "main")
		compareBefore := l2UnknownCompareRequests(h)
		l2TrainSync(t, h, "main")

		if calls := l2UnknownCompareRequests(h) - compareBefore; calls != 1 {
			t.Errorf("CompareCommits calls = %d, want 1", calls)
		}
		l2TrainWaitSegmentState(t, h, id, "voided")
		events := l2UnknownEventsSince(t, h, "main", oldCursor)
		l2UnknownRequireEventTypes(t, events, "segment_voided", "target_changed_externally")
		if events[0].SegmentID != id || events[0].Reason != "target_changed" {
			t.Errorf("segment_voided event = %+v, want segment %d reason target_changed", events[0], id)
		}
		changed := events[1]
		if changed.Target != "main" || changed.NewHead != observed || len(changed.VoidedSegments) != 1 || changed.VoidedSegments[0] != id {
			t.Errorf("target_changed_externally event = %+v, want main new head %s voiding segment %d", changed, observed, id)
		}
		changedNotice := l2TrainWaitNotification(t, h, observer, "target-changed-externally", l2TrainProject, "main", nil)
		if changedNotice.Train == nil || changedNotice.Train.EventID != changed.ID {
			t.Errorf("target-changed-externally notification train metadata = %+v, want event_id %d", changedNotice.Train, changed.ID)
		}
		// Read-only SQL verifies the internal failed land action row; it is a
		// persistence assertion rather than a session wait.
		if failed := l2UnknownCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE kind = ? AND status = ? AND result LIKE ?", "land", "failed", "%unconfirmed%"); failed != 1 {
			t.Errorf("unconfirmed failed land actions = %d, want 1", failed)
		}
		view := l2TrainGetStatus(t, h, "main")
		if view.TargetHead != observed || view.NextBase != observed {
			t.Errorf("target after fallback = head %s next_base %s, want %s", view.TargetHead, view.NextBase, observed)
		}
	})
}
