package observe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestObservabilityEventsIncrementalPagination drives real train events and
// checks cursor chaining, page-size truncation, payload projection and
// incremental reads from the latest cursor.
func TestObservabilityEventsIncrementalPagination(t *testing.T) {
	f := startObserveL2FixtureWithConfig(t,
		func(c *host.Config) {
			c.Observe.PageSize = 2
		},
		observabilityTrainConfig(nil),
	)

	excludedKeys := []string{"id", "type", "at", "segment_id", "target"}
	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	times := make([]time.Time, 0, 7)

	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "first")
	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "r1")
	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "second")
	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "r2")

	branch := "train/main/events-incremental"
	head, submitBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch,
		map[string]string{"events/incremental.txt": "events\n"})
	if submitBase != base {
		t.Fatalf("observe l2: event segment base = %q, want %q", submitBase, base)
	}
	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	segmentID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "events-tag")
	f.H.WaitTrainIdle()
	f.Advance(time.Second)
	times = append(times, f.H.Clock().Now().UTC())
	observabilityCancelSegment(t, f, f.A.Name, segmentID, "cleanup", observabilityRequestsBy)

	wantTypes := []string{
		"target_paused", "target_resumed",
		"target_paused", "target_resumed",
		"segment_accepted", "segment_voided",
	}
	dbEvents := observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)
	if len(dbEvents) != len(wantTypes) {
		t.Fatalf("observe l2: stored events = %d, want %d: %+v", len(dbEvents), len(wantTypes), dbEvents)
	}

	var collected []observeL2Change
	var pageCount int
	since := int64(0)
	for {
		page, resp := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(since, "0")...)
		pageCount++
		if page.Cursor != since {
			t.Fatalf("observe l2: page %d cursor = %d, want %d", pageCount, page.Cursor, since)
		}
		if page.Schema != observeL2ChangesSchema ||
			page.SupportedSchema != observeL2EventSchema ||
			page.EventSchema != nil || page.UnsupportedEventID != nil {
			t.Errorf("observe l2: page %d schema fields = %+v", pageCount, page)
		}
		if len(page.Events) != 2 {
			t.Fatalf("observe l2: page %d events = %d, want 2: %s", pageCount, len(page.Events), resp.Text())
		}
		if len(collected)+len(page.Events) > len(wantTypes) {
			t.Fatalf("observe l2: pagination returned more events than stored")
		}
		collected = append(collected, page.Events...)
		since = page.NextCursor
		if !page.HasMore {
			if since != dbEvents[len(dbEvents)-1].ID {
				t.Fatalf("observe l2: final cursor = %d, want stored latest %d", since, dbEvents[len(dbEvents)-1].ID)
			}
			break
		}
		if pageCount > 10 {
			t.Fatal("observe l2: pagination did not terminate")
		}
	}
	if pageCount != 3 {
		t.Errorf("observe l2: page count = %d, want 3", pageCount)
	}
	if len(collected) != len(wantTypes) {
		t.Fatalf("observe l2: collected events = %d, want %d", len(collected), len(wantTypes))
	}
	for index, event := range collected {
		if event.Cursor != dbEvents[index].ID || event.Type != dbEvents[index].Type {
			t.Errorf("observe l2: event %d = (%d,%q), want (%d,%q)",
				index, event.Cursor, event.Type, dbEvents[index].ID, dbEvents[index].Type)
		}
		if event.Type != wantTypes[index] {
			t.Errorf("observe l2: event %d type = %q, want %q", index, event.Type, wantTypes[index])
		}
		if event.Target != observeL2TargetMain || !event.Known || event.Schema != observeL2EventSchema {
			t.Errorf("observe l2: event %d envelope = %+v, want main known event/v1", index, event)
		}
		if !event.At.Equal(times[index]) {
			t.Errorf("observe l2: event %d at = %v, want %v", index, event.At, times[index])
		}
		if event.Payload["schema_version"] != float64(1) {
			t.Errorf("observe l2: event %d payload schema_version = %#v, want 1",
				index, event.Payload["schema_version"])
		}
		observeL2RequireNoKeys(t, event.Payload, excludedKeys...)
	}

	if reason := collected[0].Payload["reason"]; reason != "first" {
		t.Errorf("observe l2: first pause reason = %#v, want first", reason)
	}
	if reason := collected[1].Payload["reason"]; reason != "r1" {
		t.Errorf("observe l2: first resume reason = %#v, want r1", reason)
	}
	if reason := collected[2].Payload["reason"]; reason != "second" {
		t.Errorf("observe l2: second pause reason = %#v, want second", reason)
	}
	if reason := collected[3].Payload["reason"]; reason != "r2" {
		t.Errorf("observe l2: second resume reason = %#v, want r2", reason)
	}
	accepted := collected[4]
	if accepted.SegmentID == nil || *accepted.SegmentID != segmentID {
		t.Errorf("observe l2: accepted segment_id = %v, want %d", accepted.SegmentID, segmentID)
	}
	if accepted.Payload["kind"] != "segment" ||
		accepted.Payload["branch"] != branch ||
		accepted.Payload["base"] != base ||
		accepted.Payload["head"] != head ||
		accepted.Payload["tag"] != "events-tag" ||
		accepted.Payload["requested_by"] != observabilityRequestsBy {
		t.Errorf("observe l2: accepted payload = %#v, want submitted segment fields", accepted.Payload)
	}
	voided := collected[5]
	if voided.SegmentID == nil || *voided.SegmentID != segmentID {
		t.Errorf("observe l2: voided segment_id = %v, want %d", voided.SegmentID, segmentID)
	}
	if voided.Payload["reason"] != "cancelled" ||
		voided.Payload["reason_detail"] != "cleanup" ||
		voided.Payload["by"] != observabilityRequestsBy ||
		voided.Payload["branch"] != branch ||
		voided.Payload["head"] != head {
		t.Errorf("observe l2: voided payload = %#v, want cancellation fields", voided.Payload)
	}

	latest := dbEvents[len(dbEvents)-1].ID
	f.Advance(2 * time.Second)
	incrementalAt := f.H.Clock().Now().UTC()
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "incremental")
	dbEvents = observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)
	if len(dbEvents) != len(wantTypes)+1 {
		t.Fatalf("observe l2: stored events after incremental pause = %d, want %d", len(dbEvents), len(wantTypes)+1)
	}
	newID := dbEvents[len(dbEvents)-1].ID
	if newID <= latest {
		t.Fatalf("observe l2: new event id = %d, want > %d", newID, latest)
	}
	incremental, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(latest, "0")...)
	if incremental.Cursor != latest || incremental.NextCursor != newID ||
		incremental.HasMore || len(incremental.Events) != 1 {
		t.Fatalf("observe l2: incremental page = %+v, want one event at %d after %d", incremental, newID, latest)
	}
	event := incremental.Events[0]
	if event.Cursor != newID || event.Type != "target_paused" ||
		event.Payload["reason"] != "incremental" || !event.At.Equal(incrementalAt) {
		t.Errorf("observe l2: incremental event = %+v, want target_paused at %v", event, incrementalAt)
	}
	empty, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(newID, "0")...)
	if empty.Cursor != newID || empty.NextCursor != newID || empty.HasMore || len(empty.Events) != 0 {
		t.Errorf("observe l2: incremental terminal page = %+v, want empty at %d", empty, newID)
	}
	view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, view, "cursor"); got != newID {
		t.Errorf("observe l2: train cursor after incremental event = %d, want %d", got, newID)
	}
}

// TestObservabilityEventsLongPoll checks long polling against the manual
// clock: a real event wakes the waiter before the 30-second bound and an empty
// poll returns only after the virtual clock reaches the maximum wait.
func TestObservabilityEventsLongPoll(t *testing.T) {
	f := startObserveL2Fixture(t)
	initial, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	latest := observeViewsInt(t, initial, "cursor")
	immediate, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(latest, "0")...)
	if len(immediate.Events) != 0 || immediate.NextCursor != latest || immediate.HasMore {
		t.Fatalf("observe l2: wait 0 latest page = %+v, want empty at %d", immediate, latest)
	}

	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	branch := "train/main/events-long-poll"
	head := observabilityCreateBranchAt(t, f, f.A.Name, branch, base,
		map[string]string{"events/long-poll.txt": "long poll\n"})
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/{owner}/{repo}/pulls",
		Status:   http.StatusUnauthorized,
		Body:     `{"message":"Bad credentials"}`,
		Times:    1,
	})

	targetPath := observeL2ChangesTargetPath(observeL2TargetMain)
	baseline := observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
		observeL2WithQuery("cursor", strconv.FormatInt(latest, 10)),
		observeL2WithQuery("wait", "30"),
		observeL2WithAccept(observeL2AcceptMediaType))
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	select {
	case result := <-results:
		t.Fatalf("observe l2: long poll returned before any event or clock advance: %+v %v", result.Resp, result.Err)
	default:
	}
	f.H.Clock().Advance(10 * time.Second)
	select {
	case early := <-results:
		t.Fatalf("observe l2: long poll returned at 10s without an event: %+v %v", early.Resp, early.Err)
	default:
	}

	submittedAt := f.H.Clock().Now().UTC()
	segmentID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "long-poll")
	result := observeL2AwaitResult(t, results, "long poll event wake-up")
	if result.Err != nil {
		t.Fatalf("observe l2: long poll wake-up request: %v", result.Err)
	}
	requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
	requireObserveNoProjectField(t, result.Resp)
	page := observeL2DecodeChangePage(t, result.Resp)
	observeL2RequireChangeCursorHeader(t, result.Resp, page)
	if page.Cursor != latest || page.HasMore || len(page.Events) != 1 ||
		page.EventSchema != nil || page.UnsupportedEventID != nil ||
		page.SupportedSchema != observeL2EventSchema {
		t.Fatalf("observe l2: wake-up page = %+v, want one segment_accepted after %d", page, latest)
	}
	event := page.Events[0]
	if event.Type != "segment_accepted" || event.Cursor <= latest ||
		page.NextCursor != event.Cursor || event.SegmentID == nil || *event.SegmentID != segmentID ||
		event.Target != observeL2TargetMain || !event.Known || !event.At.Equal(submittedAt) {
		t.Errorf("observe l2: wake-up event = %+v, want segment_accepted %d at %v", event, segmentID, submittedAt)
	}
	if event.Payload["tag"] != "long-poll" || event.Payload["branch"] != branch ||
		event.Payload["head"] != head || event.Payload["base"] != base {
		t.Errorf("observe l2: wake-up payload = %#v, want submitted segment fields", event.Payload)
	}
	f.H.WaitTrainIdle()
	if got := f.H.Clock().Now().UTC(); !got.Equal(submittedAt) {
		t.Errorf("observe l2: wake-up advanced clock to %v, want %v", got, submittedAt)
	}
	newLatest := page.NextCursor

	baseline = observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results = observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
		observeL2WithQuery("cursor", strconv.FormatInt(newLatest, 10)),
		observeL2WithQuery("wait", "30"),
		observeL2WithAccept(observeL2AcceptMediaType))
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	select {
	case early := <-results:
		t.Fatalf("observe l2: empty long poll returned immediately: %+v %v", early.Resp, early.Err)
	default:
	}
	before := f.H.Clock().Now().UTC()
	f.H.Clock().Advance(29 * time.Second)
	select {
	case early := <-results:
		t.Fatalf("observe l2: empty long poll returned before 30s: %+v %v", early.Resp, early.Err)
	default:
	}
	f.H.Clock().Advance(time.Second)
	result = observeL2AwaitResult(t, results, "long poll 30 second timeout")
	if result.Err != nil {
		t.Fatalf("observe l2: long poll timeout request: %v", result.Err)
	}
	requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
	timeoutPage := observeL2DecodeChangePage(t, result.Resp)
	observeL2RequireChangeCursorHeader(t, result.Resp, timeoutPage)
	if timeoutPage.Cursor != newLatest || timeoutPage.NextCursor != newLatest ||
		timeoutPage.HasMore || len(timeoutPage.Events) != 0 ||
		timeoutPage.EventSchema != nil || timeoutPage.UnsupportedEventID != nil ||
		timeoutPage.SupportedSchema != observeL2EventSchema {
		t.Errorf("observe l2: timeout page = %+v, want empty page at %d", timeoutPage, newLatest)
	}
	if advanced := f.H.Clock().Now().UTC().Sub(before); advanced != 30*time.Second {
		t.Errorf("observe l2: timeout completed after advancing %s, want exactly 30s", advanced)
	}
}

// TestObservabilityEventsLongPollWaitsForOwnTimer covers the race where an
// unrelated fake-clock waiter registers after baseline before the long-poll
// handler registers its own 30-second timer.
func TestObservabilityEventsLongPollWaitsForOwnTimer(t *testing.T) {
	t.Run("ignores unrelated waiter after baseline", func(t *testing.T) {
		start := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
		clk := testclock.New(start)
		baseline := observeL2ClockWaiters(clk, 30*time.Second)
		clk.After(20 * time.Second)
		if baseline.ready(clk) {
			t.Fatal("unrelated 20s waiter satisfied the 30s long-poll baseline")
		}

		shifted := testclock.New(start)
		shiftedBaseline := observeL2ClockWaiters(shifted, 30*time.Second)
		shifted.Advance(5 * time.Second)
		shifted.After(30 * time.Second)
		if shiftedBaseline.ready(shifted) {
			t.Fatal("30s waiter at a different deadline satisfied the baseline")
		}

		clk.After(30 * time.Second)
		if !baseline.ready(clk) {
			t.Fatal("30s long-poll waiter did not satisfy the baseline")
		}
	})

	t.Run("empty long poll advances only after its own timer", func(t *testing.T) {
		f := startObserveL2Fixture(t)
		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		latest := observeViewsInt(t, view, "cursor")
		targetPath := observeL2ChangesTargetPath(observeL2TargetMain)
		baseline := observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
		_ = f.H.Clock().After(20 * time.Second)
		results := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
			observeL2WithQuery("cursor", strconv.FormatInt(latest, 10)),
			observeL2WithQuery("wait", "30"),
			observeL2WithAccept(observeL2AcceptMediaType))
		observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
		if got := f.H.Clock().WaitersFor(30 * time.Second); got <= baseline.byDuration {
			t.Fatalf("observe l2: long poll 30s waiters = %d, want more than baseline %d", got, baseline.byDuration)
		}
		f.H.Clock().Advance(29 * time.Second)
		select {
		case early := <-results:
			t.Fatalf("observe l2: empty long poll returned before 30s: %+v %v", early.Resp, early.Err)
		default:
		}
		f.H.Clock().Advance(time.Second)
		result := observeL2AwaitResult(t, results, "long poll 30 second timeout")
		if result.Err != nil {
			t.Fatalf("observe l2: long poll timeout request: %v", result.Err)
		}
		requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
		page := observeL2DecodeChangePage(t, result.Resp)
		observeL2RequireChangeCursorHeader(t, result.Resp, page)
		if page.Cursor != latest || page.NextCursor != latest || page.HasMore || len(page.Events) != 0 {
			t.Errorf("observe l2: timeout page = %+v, want empty page at %d", page, latest)
		}
	})
}

// TestObservabilityEventsPageBudget generates large failure events through
// real failed segments and checks that observe change pages follow the 512 KiB
// event page budget with intact, cursor-continuing large events.
func TestObservabilityEventsPageBudget(t *testing.T) {
	f := startObserveL2FixtureWithConfig(t,
		func(c *host.Config) {
			c.Observe.PageSize = 1000
		},
		observabilityTrainConfig(nil),
	)
	const (
		pageBudget    = 512 * 1024
		maxEventBytes = 256 * 1024
		nearMaxBytes  = 200 * 1024
	)
	observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
	ids := newObservabilityIDs()

	largeFiles := make(map[string]string, 100)
	for index := 0; index < 100; index++ {
		largeFiles[fmt.Sprintf("big/f%03d.txt", index)] = fmt.Sprintf("file %d\n", index)
	}
	var logBuilder strings.Builder
	for index := 0; index < 50; index++ {
		fmt.Fprintf(&logBuilder, "FAIL: Test%02d-%s\n", index, strings.Repeat("x", 4500))
	}
	largeLog := logBuilder.String()

	firstID, firstHead, _, firstPR := observabilityStartChecking(t, f, f.A.Name, observeL2TargetMain,
		"train/main/budget-1", "budget-1", largeFiles)
	now := f.H.Clock().Now().UTC()
	observabilityFailSegment(t, f, f.A.Name, observeL2TargetMain, firstID, firstHead, firstPR,
		now.Add(-3*time.Minute), now.Add(-2*time.Minute), largeLog, ids)

	secondBranch := "train/main/budget-2"
	secondHead := observabilityCreateBranchAt(t, f, f.A.Name, secondBranch, firstHead,
		map[string]string{"small.txt": "2\n"})
	secondID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, secondBranch, secondHead, firstHead, "budget-2")
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	secondPR := observabilityWaitCheckingWithPR(t, f, secondID)
	now = f.H.Clock().Now().UTC()
	observabilityFailSegment(t, f, f.A.Name, observeL2TargetMain, secondID, secondHead, secondPR,
		now.Add(-3*time.Minute), now.Add(-2*time.Minute), largeLog, ids)

	type budgetPage struct {
		page      observeL2ChangePage
		rawSizes  []int
		usedBytes int
	}
	var pages []budgetPage
	var allEvents []observeL2Change
	var allIDs []int64
	var allRaw [][]byte
	since := int64(0)
	for {
		page, resp := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(since, "0")...)
		rawEvents := observabilityRawPageEvents(t, resp)
		if len(rawEvents) != len(page.Events) {
			t.Fatalf("observe l2: page raw events = %d, decoded events = %d", len(rawEvents), len(page.Events))
		}
		if len(page.Events) == 0 {
			t.Fatalf("observe l2: budget page from %d is empty while more events remain", since)
		}
		if len(page.Events) >= 1000 {
			t.Fatalf("observe l2: budget page from %d reached page-size limit 1000 before budget", since)
		}
		used := 0
		sizes := make([]int, len(rawEvents))
		for index, raw := range rawEvents {
			sizes[index] = observabilityCompactLen(t, raw)
			if index > 0 {
				used++
			}
			used += sizes[index]
		}
		if used > pageBudget+len(rawEvents)*128+256 {
			t.Fatalf("observe l2: page from %d uses %d bytes, want at most %d plus wrapper overhead",
				since, used, pageBudget)
		}
		pageIDs := make([]int64, len(page.Events))
		for index, event := range page.Events {
			pageIDs[index] = event.Cursor
			if index > 0 && event.Cursor <= pageIDs[index-1] {
				t.Fatalf("observe l2: page cursors are not strictly ascending: %v", pageIDs)
			}
			if event.Cursor <= since {
				t.Fatalf("observe l2: page from %d returned non-advancing cursor %d", since, event.Cursor)
			}
			allEvents = append(allEvents, event)
			allIDs = append(allIDs, event.Cursor)
			allRaw = append(allRaw, rawEvents[index])
		}
		if page.NextCursor != pageIDs[len(pageIDs)-1] {
			t.Fatalf("observe l2: page next_cursor = %d, want last event %d", page.NextCursor, pageIDs[len(pageIDs)-1])
		}
		pages = append(pages, budgetPage{page: page, rawSizes: sizes, usedBytes: used})
		since = page.NextCursor
		if !page.HasMore {
			break
		}
		if len(pages) > 20 {
			t.Fatal("observe l2: budget pagination did not terminate")
		}
	}
	if len(pages) < 2 {
		t.Fatalf("observe l2: budget pagination returned %d page(s), want at least 2", len(pages))
	}
	if !pages[0].page.HasMore {
		t.Fatalf("observe l2: first budget page has_more = false, want true")
	}
	dbEvents := observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)
	if len(allEvents) != len(dbEvents) {
		t.Fatalf("observe l2: collected %d events, want %d from state database", len(allEvents), len(dbEvents))
	}
	for index, event := range allEvents {
		if event.Cursor != dbEvents[index].ID || event.Type != dbEvents[index].Type {
			t.Errorf("observe l2: event %d = (%d,%q), want (%d,%q)",
				index, event.Cursor, event.Type, dbEvents[index].ID, dbEvents[index].Type)
		}
	}

	largeCount := 0
	runFinishedLarge := 0
	segmentFailedLarge := 0
	for index, raw := range allRaw {
		size := observabilityCompactLen(t, raw)
		if size > maxEventBytes {
			t.Fatalf("observe l2: event %d size = %d bytes, want at most %d", allIDs[index], size, maxEventBytes)
		}
		if size >= nearMaxBytes {
			largeCount++
		}
		event := allEvents[index]
		switch event.Type {
		case "run_finished":
			tests, ok := event.Payload["failed_tests"].([]any)
			if !ok || len(tests) != 50 {
				t.Errorf("observe l2: run_finished failed_tests length = %d, want 50", len(tests))
				continue
			}
			for testIndex, rawTest := range tests {
				name, _ := rawTest.(string)
				if !strings.HasPrefix(name, fmt.Sprintf("Test%02d-", testIndex)) || len(name) < 4000 {
					t.Errorf("observe l2: run_finished failed_tests[%d] = %q..., want intact long test name",
						testIndex, truncateForFailure(name, 32))
					break
				}
			}
			runFinishedLarge++
		case "segment_failed":
			failure := observeViewsObject(t, event.Payload["failure"], "segment_failed failure")
			checks := observeViewsArray(t, failure, "checks")
			if len(checks) == 0 {
				t.Errorf("observe l2: segment_failed checks empty")
				continue
			}
			first := observeViewsArrayObject(t, checks, 0, "failure check")
			tests := observeViewsArray(t, first, "tests")
			if len(tests) != 50 {
				t.Errorf("observe l2: segment_failed tests length = %d, want 50", len(tests))
				continue
			}
			segmentFailedLarge++
		}
	}
	if largeCount < 2 {
		t.Errorf("observe l2: large events = %d, want at least 2 near %d bytes", largeCount, nearMaxBytes)
	}
	if runFinishedLarge != 2 || segmentFailedLarge != 2 {
		t.Errorf("observe l2: large event counts run_finished=%d segment_failed=%d, want 2 and 2",
			runFinishedLarge, segmentFailedLarge)
	}

	sizesByID := make(map[int64]int, len(allIDs))
	for index, id := range allIDs {
		sizesByID[id] = observabilityCompactLen(t, allRaw[index])
	}
	for pageIndex, meta := range pages {
		if !meta.page.HasMore {
			continue
		}
		lastID := meta.page.Events[len(meta.page.Events)-1].Cursor
		nextIndex := -1
		for index, id := range allIDs {
			if id == lastID {
				nextIndex = index + 1
				break
			}
		}
		if nextIndex < 0 || nextIndex >= len(allIDs) {
			t.Fatalf("observe l2: page %d last id %d has no next event", pageIndex, lastID)
		}
		nextSize := sizesByID[allIDs[nextIndex]]
		if meta.usedBytes+1+nextSize <= pageBudget-4096 {
			t.Fatalf("observe l2: page %d used %d bytes with has_more, yet next event %d (%d bytes) fits within %d",
				pageIndex, meta.usedBytes, allIDs[nextIndex], nextSize, pageBudget)
		}
	}
}

func truncateForFailure(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

// TestObservabilityEventsWithoutPush paginates all retained events through
// observe changes with a page size of two; observe changes is the polling
// path after the removed train.event subscription API.
func TestObservabilityEventsWithoutPush(t *testing.T) {
	f := startObserveL2FixtureWithConfig(t,
		func(c *host.Config) {
			c.Observe.PageSize = 2
		},
		observabilityTrainConfig(nil),
	)
	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	f.Advance(time.Second)
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "first")
	f.Advance(time.Second)
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "r1")

	branch := "train/main/events-no-push"
	head := observabilityCreateBranchAt(t, f, f.A.Name, branch, base,
		map[string]string{"events/no-push.txt": "no push\n"})
	segmentID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "no-push")
	f.H.WaitTrainIdle()
	f.Advance(time.Second)
	observabilityCancelSegment(t, f, f.A.Name, segmentID, "audit", observabilityRequestsBy)

	dbEvents := observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)
	if len(dbEvents) != 4 {
		t.Fatalf("observe l2: stored events = %d, want 4: %+v", len(dbEvents), dbEvents)
	}
	latest := dbEvents[len(dbEvents)-1].ID

	var collected []observeL2Change
	since := int64(0)
	for {
		page, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(since, "0")...)
		collected = append(collected, page.Events...)
		since = page.NextCursor
		if !page.HasMore {
			break
		}
		if len(collected) > 20 {
			t.Fatal("observe l2: observe changes pagination did not terminate")
		}
	}
	f.H.WaitTrainIdle()
	if since != latest {
		t.Errorf("observe l2: final polling cursor = %d, want %d", since, latest)
	}
	if len(collected) != len(dbEvents) {
		t.Fatalf("observe l2: polling collected %d events, want %d retained", len(collected), len(dbEvents))
	}
	wantTypes := []string{"target_paused", "target_resumed", "segment_accepted", "segment_voided"}
	for index, event := range collected {
		if event.Cursor != dbEvents[index].ID || event.Type != dbEvents[index].Type || event.Type != wantTypes[index] {
			t.Errorf("observe l2: retained event %d = (%d,%q), want (%d,%q)",
				index, event.Cursor, event.Type, dbEvents[index].ID, wantTypes[index])
		}
	}
	voided := collected[3]
	if voided.SegmentID == nil || *voided.SegmentID != segmentID ||
		voided.Payload["reason"] != "cancelled" ||
		voided.Payload["reason_detail"] != "audit" ||
		voided.Payload["by"] != observabilityRequestsBy {
		t.Errorf("observe l2: voided polling event = %+v, want cancelled segment %d by audit", voided, segmentID)
	}
}

// TestObservabilityReportHistory drives landed, accepted-failure, voided and
// breakage history through real flows and checks the configured report window,
// history fields, aggregates, exact rates and explicit since override.
func TestObservabilityReportHistory(t *testing.T) {
	f := startObserveL2FixtureWithConfig(t,
		func(c *host.Config) {
			c.Observe.ReportWindow = 2 * time.Hour
		},
		observabilityTrainConfig(nil),
	)
	t0 := f.H.Clock().Now().UTC()
	base := observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
	ids := newObservabilityIDs()

	f.Advance(10 * time.Second)
	t1 := f.H.Clock().Now().UTC()
	firstBranch := "train/main/report-1"
	firstHead, firstBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, firstBranch,
		map[string]string{"report/one.txt": "one\n"})
	if firstBase != base {
		t.Fatalf("observe l2: first report base = %q, want %q", firstBase, base)
	}
	firstID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, firstBranch, firstHead, firstBase, "report-it-1")
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	firstPR := observabilityWaitCheckingWithPR(t, f, firstID)
	observabilityScriptOutcome(t, f, f.A.Name, firstHead, firstPR, "success",
		t1.Add(5*time.Second), t1.Add(65*time.Second), "", ids)
	f.Advance(80 * time.Second)
	t2 := f.H.Clock().Now().UTC()
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	observabilityWaitState(t, f, firstID, "landed")

	f.Advance(5 * time.Second)
	t3 := f.H.Clock().Now().UTC()
	secondBranch := "train/main/report-2"
	secondHead, secondBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, secondBranch,
		map[string]string{"report/two.txt": "two\n"})
	if secondBase != firstHead {
		t.Fatalf("observe l2: second report base = %q, want %q", secondBase, firstHead)
	}
	secondID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, secondBranch, secondHead, secondBase, "report-it-2")
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	secondPR := observabilityWaitCheckingWithPR(t, f, secondID)
	f.Advance(135 * time.Second)
	observabilityFailSegment(t, f, f.A.Name, observeL2TargetMain, secondID, secondHead, secondPR,
		t3.Add(5*time.Second), t3.Add(125*time.Second), "--- FAIL: TestReportFailure (0.01s)\n", ids)
	accepted := observabilityAcceptSegment(t, f, f.A.Name, secondID, "known flaky", "lead")
	if accepted["state"] != "passed" {
		t.Fatalf("observe l2: accept response state = %#v, want passed", accepted["state"])
	}
	f.H.GitHub().SetChecks(f.A.Name, secondHead, fakegithub.CheckRun{
		ID:           610001,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 610002,
		HeadSHA:      secondHead,
		StartedAt:    t3.Add(126 * time.Second),
		CompletedAt:  t3.Add(130 * time.Second),
	})
	f.Advance(10 * time.Second)
	t5 := f.H.Clock().Now().UTC()
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	observabilityWaitState(t, f, secondID, "landed")

	f.Advance(5 * time.Second)
	thirdBranch := "train/main/report-3"
	thirdHead, thirdBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, thirdBranch,
		map[string]string{"report/three.txt": "three\n"})
	if thirdBase != secondHead {
		t.Fatalf("observe l2: third report base = %q, want %q", thirdBase, secondHead)
	}
	thirdID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, thirdBranch, thirdHead, thirdBase, "report-it-3")
	f.H.WaitTrainIdle()
	f.Advance(5 * time.Second)
	t8 := f.H.Clock().Now().UTC()
	observabilityCancelSegment(t, f, f.A.Name, thirdID, "not needed", "operator")

	f.H.GitHub().SetChecks(f.A.Name, secondHead, fakegithub.CheckRun{
		ID:           610003,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: 610004,
		HeadSHA:      secondHead,
		StartedAt:    t8,
		CompletedAt:  t8,
	})
	f.Advance(45 * time.Second)
	t9 := f.H.Clock().Now().UTC()
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)

	report, _ := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, &t0)...)
	if report.Schema != observeL2ReportSchema || !report.From.Equal(t0) || !report.To.Equal(t9) {
		t.Errorf("observe l2: report schema/bounds = %q/[%v,%v], want report/v1/[%v,%v]",
			report.Schema, report.From, report.To, t0, t9)
	}
	if len(report.Targets) != 1 || len(report.Errors) != 0 {
		t.Fatalf("observe l2: report targets/errors = %d/%d, want 1/0", len(report.Targets), len(report.Errors))
	}
	target := report.Targets[0]
	if target.Target != observeL2TargetMain {
		t.Fatalf("observe l2: report target = %q, want main", target.Target)
	}
	if len(target.Landed) != 2 || target.Landed[0].SegmentID != secondID || target.Landed[1].SegmentID != firstID {
		t.Fatalf("observe l2: landed = %+v, want segments %d then %d", target.Landed, secondID, firstID)
	}
	if target.Landed[0].Tag != "report-it-2" || target.Landed[0].Base != firstHead ||
		target.Landed[0].Head != secondHead || !target.Landed[0].LandedAt.Equal(t5) ||
		target.Landed[0].DurationSeconds != 145 {
		t.Errorf("observe l2: recent landed = %+v, want tag report-it-2 landed %v duration 145", target.Landed[0], t5)
	}
	if target.Landed[1].Tag != "report-it-1" || target.Landed[1].Base != base ||
		target.Landed[1].Head != firstHead || !target.Landed[1].LandedAt.Equal(t2) ||
		target.Landed[1].DurationSeconds != 80 {
		t.Errorf("observe l2: earlier landed = %+v, want tag report-it-1 landed %v duration 80", target.Landed[1], t2)
	}
	if len(target.Voided) != 1 {
		t.Fatalf("observe l2: voided = %+v, want 1 entry", target.Voided)
	}
	voided := target.Voided[0]
	if voided.SegmentID != thirdID || voided.Tag != "report-it-3" ||
		voided.Reason != "cancelled" || voided.ReasonDetail != "not needed" ||
		!voided.VoidedAt.Equal(t8) {
		t.Errorf("observe l2: voided = %+v, want cancelled segment %d at %v", voided, thirdID, t8)
	}
	if target.Checks.Runs != 2 || target.Checks.Passed != 1 || target.Checks.Failed != 1 ||
		target.Checks.MedianRunSeconds != 90 {
		t.Errorf("observe l2: checks = %+v, want runs 2 passed 1 failed 1 median 90", target.Checks)
	}
	if target.Rates.FirstPass == nil || *target.Rates.FirstPass != 0.5 ||
		target.Rates.FirstPassNumerator != 1 || target.Rates.FirstPassDenominator != 2 ||
		target.Rates.MedianTimeToLandSeconds != 112 {
		t.Errorf("observe l2: rates = %+v, want first_pass 1/2 median 112", target.Rates)
	}
	if len(target.Breakages) != 1 {
		t.Fatalf("observe l2: breakages = %+v, want 1 open breakage", target.Breakages)
	}
	breakage := target.Breakages[0]
	if !breakage.Since.Equal(t9) || breakage.ClosedAt != nil {
		t.Errorf("observe l2: breakage = %+v, want open since %v", breakage, t9)
	}
	var failing []struct {
		Check      string  `json:"check"`
		AppID      int64   `json:"app_id"`
		Source     string  `json:"source"`
		Conclusion *string `json:"conclusion"`
	}
	if err := json.Unmarshal(breakage.Failing, &failing); err != nil {
		t.Fatalf("observe l2: decoding breakage failing %s: %v", breakage.Failing, err)
	}
	if len(failing) != 1 || failing[0].Check != "unit" || failing[0].AppID != 1 ||
		failing[0].Source != "check_run" || failing[0].Conclusion == nil || *failing[0].Conclusion != "failure" {
		t.Errorf("observe l2: breakage failing = %+v, want unit failure check_run", failing)
	}
	if target.Retries != 0 || target.UrgentInserts != 0 {
		t.Errorf("observe l2: retries/urgent = %d/%d, want 0/0", target.Retries, target.UrgentInserts)
	}
	observabilityRequireReportHasMoreFalse(t, target.HasMore, "has_more")
	var performance map[string]any
	if err := json.Unmarshal(target.Performance, &performance); err != nil {
		t.Fatalf("observe l2: decoding performance %s: %v", target.Performance, err)
	}
	if _, ok := performance["histograms"].([]any); !ok {
		t.Errorf("observe l2: performance = %s, want histograms array", target.Performance)
	}
	if _, ok := performance["jobs"].([]any); !ok {
		t.Errorf("observe l2: performance = %s, want jobs array", target.Performance)
	}
	totals := report.Total
	if totals.Landed != 2 || totals.VoidedByReason["cancelled"] != 1 ||
		totals.CheckRuns != 2 || totals.CheckPassed != 1 || totals.CheckFailed != 1 ||
		totals.FirstPass == nil || *totals.FirstPass != 0.5 ||
		totals.FirstPassNumerator != 1 || totals.FirstPassDenominator != 2 ||
		totals.MedianTimeToLandSeconds != 112 ||
		totals.OpenBreakages != 1 || totals.Retries != 0 || totals.UrgentInserts != 0 {
		t.Errorf("observe l2: totals = %+v, want landed 2 voided cancelled 1 checks 2/1/1 rates 1/2 median 112 open 1", totals)
	}

	f.Advance(3 * time.Hour)
	windowNow := f.H.Clock().Now().UTC()
	windowed, _ := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, nil)...)
	if !windowed.From.Equal(windowNow.Add(-2*time.Hour)) || !windowed.To.Equal(windowNow) {
		t.Errorf("observe l2: default window bounds = [%v,%v], want [%v,%v]",
			windowed.From, windowed.To, windowNow.Add(-2*time.Hour), windowNow)
	}
	if len(windowed.Targets) != 1 {
		t.Fatalf("observe l2: windowed targets = %d, want 1", len(windowed.Targets))
	}
	if len(windowed.Targets[0].Landed) != 0 || len(windowed.Targets[0].Voided) != 0 ||
		windowed.Total.Landed != 0 || len(windowed.Total.VoidedByReason) != 0 {
		t.Errorf("observe l2: default window included old history: %+v totals %+v",
			windowed.Targets[0], windowed.Total)
	}

	explicit, _ := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, &t0)...)
	if !explicit.From.Equal(t0) || !explicit.To.Equal(windowNow) {
		t.Errorf("observe l2: explicit since bounds = [%v,%v], want [%v,%v]",
			explicit.From, explicit.To, t0, windowNow)
	}
	if len(explicit.Targets) != 1 ||
		len(explicit.Targets[0].Landed) != 2 || len(explicit.Targets[0].Voided) != 1 {
		t.Errorf("observe l2: explicit since history = %+v, want landed 2 and voided 1", explicit.Targets)
	}
}

// TestObservabilityReportTagPassThrough checks report landed and voided tags
// preserve the exact bytes submitted, including surrounding whitespace,
// newlines and multibyte text.
func TestObservabilityReportTagPassThrough(t *testing.T) {
	f := startObserveL2Fixture(t, observabilityTrainConfig(nil))
	t0 := f.H.Clock().Now().UTC()
	observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
	ids := newObservabilityIDs()
	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	long := strings.Repeat("标签", 200)
	landedTag := " \tissue-458 中文标签 " + long + " \n"
	voidedTag := "\t issue-458 作废标签 " + long + "  \n"

	firstBranch := "train/main/tag-1"
	firstHead, firstBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, firstBranch,
		map[string]string{"tag/one.txt": "one\n"})
	if firstBase != base {
		t.Fatalf("observe l2: tag segment base = %q, want %q", firstBase, base)
	}
	firstID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, firstBranch, firstHead, firstBase, landedTag)
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	firstPR := observabilityWaitCheckingWithPR(t, f, firstID)
	now := f.H.Clock().Now().UTC()
	observabilityScriptOutcome(t, f, f.A.Name, firstHead, firstPR, "success",
		now.Add(5*time.Second), now.Add(65*time.Second), "", ids)
	f.Advance(80 * time.Second)
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	observabilityWaitState(t, f, firstID, "landed")

	secondBranch := "train/main/tag-2"
	secondHead, secondBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, secondBranch,
		map[string]string{"tag/two.txt": "two\n"})
	secondID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, secondBranch, secondHead, secondBase, voidedTag)
	f.H.WaitTrainIdle()
	f.Advance(5 * time.Second)
	observabilityCancelSegment(t, f, f.A.Name, secondID, "done", observabilityRequestsBy)

	report, _ := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, &t0)...)
	if len(report.Targets) != 1 {
		t.Fatalf("observe l2: target report count = %d, want 1", len(report.Targets))
	}
	target := report.Targets[0]
	if len(target.Landed) != 1 || target.Landed[0].SegmentID != firstID {
		t.Fatalf("observe l2: landed = %+v, want segment %d", target.Landed, firstID)
	}
	if target.Landed[0].Tag != landedTag {
		t.Errorf("observe l2: landed tag = %q (%d bytes), want %q (%d bytes)",
			target.Landed[0].Tag, len(target.Landed[0].Tag), landedTag, len(landedTag))
	}
	if len(target.Voided) != 1 || target.Voided[0].SegmentID != secondID {
		t.Fatalf("observe l2: voided = %+v, want segment %d", target.Voided, secondID)
	}
	if target.Voided[0].Tag != voidedTag {
		t.Errorf("observe l2: voided tag = %q (%d bytes), want %q (%d bytes)",
			target.Voided[0].Tag, len(target.Voided[0].Tag), voidedTag, len(voidedTag))
	}
}
