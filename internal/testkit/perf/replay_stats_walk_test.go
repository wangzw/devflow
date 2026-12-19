package perf

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	replayPerfMaxEvents    = 2000
	replayPerfMaxSessions  = 20
	replayPerfMaxPageBytes = 1 << 20
	replayPerfMaxPages     = 10_000
)

type replayPerfEvent struct {
	ID        int64     `json:"id"`
	DisplayAt time.Time `json:"display_at"`
}

type replayPerfCursor struct {
	DisplayAt time.Time `json:"display_at"`
	ID        int64     `json:"id"`
}

type replayPerfSession struct {
	Session string `json:"session"`
}

type replayPerfPage struct {
	raw          map[string]json.RawMessage
	bodyBytes    int
	events       []replayPerfEvent
	next         *replayPerfCursor
	sessions     []replayPerfSession
	sessionsNext *string
}

type replayExpectedEvent struct {
	ID        int64
	DisplayAt time.Time
}

type replayEventTie struct {
	Start  int
	Length int
}

type replayEventTieSummary struct {
	Groups     int
	Events     int
	Boundaries int
}

type replayEventWalkResult struct {
	Pages            int
	Continuations    int
	Events           []replayExpectedEvent
	MaxEventsBytes   int
	MaxResponseBytes int
	Ties             replayEventTieSummary
}

type replaySessionWalkResult struct {
	Pages            int
	Continuations    int
	Sessions         []string
	MaxSessionsBytes int
	MaxResponseBytes int
}

type replayEventPageFetch func(rawCursor string, pageNo int) (replayPerfPage, error)

type replaySessionPageFetch func(after string, pageNo int) (replayPerfPage, error)

func walkReplayEventPages(
	first replayPerfPage,
	expected []replayExpectedEvent,
	label string,
	logf func(string, ...any),
	fetch replayEventPageFetch,
) (replayEventWalkResult, error) {
	res := replayEventWalkResult{Events: make([]replayExpectedEvent, 0, len(expected))}
	page := first
	pageNo := 1
	pageStarts := []int{0}
	seen := make(map[int64]bool, len(expected))
	var (
		lastAt time.Time
		lastID int64
	)
	for {
		if len(page.events) == 0 {
			return res, fmt.Errorf("perf: replay %s events page %d is empty", label, pageNo)
		}
		if len(page.events) > replayPerfMaxEvents {
			return res, fmt.Errorf("perf: replay %s events page %d has %d events, limit %d",
				label, pageNo, len(page.events), replayPerfMaxEvents)
		}
		eventsBytes := len(page.raw["events"])
		if eventsBytes > replayPerfMaxPageBytes {
			return res, fmt.Errorf("perf: replay %s events page %d serialized events = %d bytes, limit %d",
				label, pageNo, eventsBytes, replayPerfMaxPageBytes)
		}
		if pageNo == 1 {
			if len(expected) > replayPerfMaxEvents && page.next == nil {
				return res, fmt.Errorf("perf: replay %s first page next is null, want continuation: %d expected events exceed page capacity %d",
					label, len(expected), replayPerfMaxEvents)
			}
			if page.next == nil && len(page.events) < len(expected) {
				return res, fmt.Errorf("perf: replay %s first page next is null, want continuation: page has %d of %d expected events",
					label, len(page.events), len(expected))
			}
			if page.next != nil && len(page.events) == len(expected) {
				return res, fmt.Errorf("perf: replay %s first page next is non-null, want nil: page has all %d expected events",
					label, len(expected))
			}
		}
		if pageNo > 1 {
			pageStarts = append(pageStarts, len(res.Events))
		}
		if eventsBytes > res.MaxEventsBytes {
			res.MaxEventsBytes = eventsBytes
		}
		if page.bodyBytes > res.MaxResponseBytes {
			res.MaxResponseBytes = page.bodyBytes
		}
		for _, event := range page.events {
			if seen[event.ID] {
				return res, fmt.Errorf("perf: replay %s events page %d repeats event %d", label, pageNo, event.ID)
			}
			seen[event.ID] = true
			at := event.DisplayAt.UTC()
			if !lastAt.IsZero() && (at.Before(lastAt) || (at.Equal(lastAt) && event.ID <= lastID)) {
				return res, fmt.Errorf("perf: replay %s events are not strictly ordered at page %d event %d", label, pageNo, event.ID)
			}
			lastAt = at
			lastID = event.ID
			res.Events = append(res.Events, replayExpectedEvent{ID: event.ID, DisplayAt: at})
		}
		res.Pages = pageNo
		replayLogf(logf, "perf: replay %s events page %d: events=%d events_bytes=%d response_bytes=%d next=%t",
			label, pageNo, len(page.events), eventsBytes, page.bodyBytes, page.next != nil)
		if page.next == nil {
			if err := replayCompareEvents(expected, res.Events); err != nil {
				return res, fmt.Errorf("perf: replay %s events pagination ended at page %d: %w", label, pageNo, err)
			}
			res.Ties = replayEventTieSummaryOf(expected, pageStarts)
			replayLogf(logf, "perf: replay %s events summary: pages=%d continuation_pages=%d total_events=%d expected_events=%d tie_groups=%d tie_events=%d tie_page_boundaries=%d max_events_bytes=%d max_response_bytes=%d limits=events<=%d bytes<=%d",
				label, res.Pages, res.Continuations, len(res.Events), len(expected),
				res.Ties.Groups, res.Ties.Events, res.Ties.Boundaries,
				res.MaxEventsBytes, res.MaxResponseBytes, replayPerfMaxEvents, replayPerfMaxPageBytes)
			return res, nil
		}
		if page.next.ID != lastID || !page.next.DisplayAt.Equal(lastAt) {
			return res, fmt.Errorf("perf: replay %s events page %d next cursor = %+v, want display_at %s id %d",
				label, pageNo, *page.next, lastAt, lastID)
		}
		if pageNo >= replayPerfMaxPages {
			return res, fmt.Errorf("perf: replay %s events pagination exceeded %d pages", label, replayPerfMaxPages)
		}
		res.Continuations++
		nextPage, err := fetch(replayPageNextRaw(page), pageNo+1)
		if err != nil {
			return res, fmt.Errorf("perf: replay %s events page %d: %w", label, pageNo+1, err)
		}
		page = nextPage
		pageNo++
	}
}

func walkReplaySessionPages(
	first replayPerfPage,
	expected []string,
	label string,
	logf func(string, ...any),
	fetch replaySessionPageFetch,
) (replaySessionWalkResult, error) {
	res := replaySessionWalkResult{Sessions: make([]string, 0, len(expected))}
	page := first
	pageNo := 1
	seen := make(map[string]bool, len(expected))
	var lastName string
	for {
		if len(page.sessions) == 0 {
			return res, fmt.Errorf("perf: replay %s sessions page %d is empty", label, pageNo)
		}
		if len(page.sessions) > replayPerfMaxSessions {
			return res, fmt.Errorf("perf: replay %s sessions page %d has %d sessions, limit %d",
				label, pageNo, len(page.sessions), replayPerfMaxSessions)
		}
		sessionsBytes := len(page.raw["sessions"])
		if sessionsBytes > replayPerfMaxPageBytes {
			return res, fmt.Errorf("perf: replay %s sessions page %d serialized sessions = %d bytes, limit %d",
				label, pageNo, sessionsBytes, replayPerfMaxPageBytes)
		}
		if pageNo == 1 {
			if len(expected) > replayPerfMaxSessions && page.sessionsNext == nil {
				return res, fmt.Errorf("perf: replay %s first page sessions_next is null, want continuation: %d expected sessions exceed page capacity %d",
					label, len(expected), replayPerfMaxSessions)
			}
			if page.sessionsNext == nil && len(page.sessions) < len(expected) {
				return res, fmt.Errorf("perf: replay %s first page sessions_next is null, want continuation: page has %d of %d expected sessions",
					label, len(page.sessions), len(expected))
			}
			if page.sessionsNext != nil && len(page.sessions) == len(expected) {
				return res, fmt.Errorf("perf: replay %s first page sessions_next is non-null, want nil: page has all %d expected sessions",
					label, len(expected))
			}
		}
		if sessionsBytes > res.MaxSessionsBytes {
			res.MaxSessionsBytes = sessionsBytes
		}
		if page.bodyBytes > res.MaxResponseBytes {
			res.MaxResponseBytes = page.bodyBytes
		}
		for _, session := range page.sessions {
			if seen[session.Session] {
				return res, fmt.Errorf("perf: replay %s sessions page %d repeats session %q", label, pageNo, session.Session)
			}
			seen[session.Session] = true
			if lastName != "" && session.Session <= lastName {
				return res, fmt.Errorf("perf: replay %s sessions are not strictly ordered at page %d session %q after %q",
					label, pageNo, session.Session, lastName)
			}
			lastName = session.Session
			res.Sessions = append(res.Sessions, session.Session)
		}
		res.Pages = pageNo
		replayLogf(logf, "perf: replay %s sessions page %d: sessions=%d sessions_bytes=%d response_bytes=%d sessions_next=%t",
			label, pageNo, len(page.sessions), sessionsBytes, page.bodyBytes, page.sessionsNext != nil)
		if page.sessionsNext == nil {
			if err := replayCompareSessions(expected, res.Sessions); err != nil {
				return res, fmt.Errorf("perf: replay %s sessions pagination ended at page %d: %w", label, pageNo, err)
			}
			replayLogf(logf, "perf: replay %s sessions summary: pages=%d continuation_pages=%d total_sessions=%d expected_sessions=%d max_sessions_bytes=%d max_response_bytes=%d limits=sessions<=%d bytes<=%d",
				label, res.Pages, res.Continuations, len(res.Sessions), len(expected),
				res.MaxSessionsBytes, res.MaxResponseBytes, replayPerfMaxSessions, replayPerfMaxPageBytes)
			return res, nil
		}
		if *page.sessionsNext <= lastName {
			return res, fmt.Errorf("perf: replay %s sessions page %d sessions_next = %q, want after %q",
				label, pageNo, *page.sessionsNext, lastName)
		}
		if pageNo >= replayPerfMaxPages {
			return res, fmt.Errorf("perf: replay %s sessions pagination exceeded %d pages", label, replayPerfMaxPages)
		}
		res.Continuations++
		nextPage, err := fetch(*page.sessionsNext, pageNo+1)
		if err != nil {
			return res, fmt.Errorf("perf: replay %s sessions page %d: %w", label, pageNo+1, err)
		}
		page = nextPage
		pageNo++
	}
}

func replayLogf(logf func(string, ...any), format string, args ...any) {
	if logf != nil {
		logf(format, args...)
	}
}

func replayPageNextRaw(page replayPerfPage) string {
	if raw, ok := page.raw["next"]; ok && len(raw) > 0 && string(raw) != "null" {
		return string(raw)
	}
	if page.next == nil {
		return ""
	}
	encoded, err := json.Marshal(page.next)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func replayCompareEvents(expected, walked []replayExpectedEvent) error {
	if len(walked) != len(expected) {
		missing, missingCount, extra, extraCount := replayEventSetDiff(expected, walked)
		return fmt.Errorf("collected %d events, want %d; missing %d %v, extra %d %v",
			len(walked), len(expected), missingCount, missing, extraCount, extra)
	}
	for i := range expected {
		if walked[i].ID != expected[i].ID || !walked[i].DisplayAt.Equal(expected[i].DisplayAt) {
			return fmt.Errorf("event %d = id %d at %s, want id %d at %s",
				i, walked[i].ID, walked[i].DisplayAt.UTC(), expected[i].ID, expected[i].DisplayAt.UTC())
		}
	}
	return nil
}

func replayEventSetDiff(expected, walked []replayExpectedEvent) (missing []int64, missingCount int, extra []int64, extraCount int) {
	want := make(map[int64]bool, len(expected))
	for _, event := range expected {
		want[event.ID] = true
	}
	got := make(map[int64]bool, len(walked))
	for _, event := range walked {
		got[event.ID] = true
	}
	for _, event := range expected {
		if got[event.ID] {
			continue
		}
		missingCount++
		if len(missing) < 10 {
			missing = append(missing, event.ID)
		}
	}
	for _, event := range walked {
		if want[event.ID] {
			continue
		}
		extraCount++
		if len(extra) < 10 {
			extra = append(extra, event.ID)
		}
	}
	return missing, missingCount, extra, extraCount
}

func replayCompareSessions(expected, walked []string) error {
	want := make(map[string]bool, len(expected))
	for _, name := range expected {
		want[name] = true
	}
	got := make(map[string]bool, len(walked))
	var (
		extra        []string
		extraCount   int
		missing      []string
		missingCount int
	)
	for _, name := range walked {
		got[name] = true
		if want[name] {
			continue
		}
		extraCount++
		if len(extra) < 10 {
			extra = append(extra, name)
		}
	}
	for _, name := range expected {
		if got[name] {
			continue
		}
		missingCount++
		if len(missing) < 10 {
			missing = append(missing, name)
		}
	}
	if len(walked) != len(expected) || missingCount != 0 || extraCount != 0 {
		return fmt.Errorf("collected %d sessions, want %d; missing %d %v, unexpected %d %v",
			len(walked), len(expected), missingCount, missing, extraCount, extra)
	}
	return nil
}

func replayEventTies(expected []replayExpectedEvent) []replayEventTie {
	var ties []replayEventTie
	for i := 0; i < len(expected); {
		j := i + 1
		for j < len(expected) && expected[j].DisplayAt.Equal(expected[i].DisplayAt) {
			j++
		}
		if j-i > 1 {
			ties = append(ties, replayEventTie{Start: i, Length: j - i})
		}
		i = j
	}
	return ties
}

func replayEventTieSummaryOf(expected []replayExpectedEvent, pageStarts []int) replayEventTieSummary {
	ties := replayEventTies(expected)
	summary := replayEventTieSummary{Groups: len(ties)}
	for _, tie := range ties {
		summary.Events += tie.Length
	}
	for _, start := range pageStarts {
		if start <= 0 || start >= len(expected) {
			continue
		}
		if expected[start].DisplayAt.Equal(expected[start-1].DisplayAt) {
			summary.Boundaries++
		}
	}
	return summary
}

// TestReplayEventWalkCompletesTieBoundary checks that walking event pages
// across a same-display_at tie follows the continuation cursor and collects
// every event.
func TestReplayEventWalkCompletesTieBoundary(t *testing.T) {
	base := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	expected := []replayExpectedEvent{
		{ID: 10, DisplayAt: base},
		{ID: 11, DisplayAt: base.Add(time.Minute)},
		{ID: 12, DisplayAt: base.Add(time.Minute)},
		{ID: 13, DisplayAt: base.Add(2 * time.Minute)},
		{ID: 14, DisplayAt: base.Add(2 * time.Minute)},
	}
	first := replayWalkTestEventPage(t, []replayPerfEvent{
		{ID: 10, DisplayAt: expected[0].DisplayAt},
		{ID: 11, DisplayAt: expected[1].DisplayAt},
	}, &replayPerfCursor{DisplayAt: expected[1].DisplayAt, ID: 11})
	var gotCursor string
	fetch := func(rawCursor string, pageNo int) (replayPerfPage, error) {
		gotCursor = rawCursor
		if pageNo != 2 {
			return replayPerfPage{}, fmt.Errorf("unexpected page %d", pageNo)
		}
		return replayWalkTestEventPage(t, []replayPerfEvent{
			{ID: 12, DisplayAt: expected[2].DisplayAt},
			{ID: 13, DisplayAt: expected[3].DisplayAt},
			{ID: 14, DisplayAt: expected[4].DisplayAt},
		}, nil), nil
	}
	res, err := walkReplayEventPages(first, expected, "unit", nil, fetch)
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	var cursor replayPerfCursor
	if err := json.Unmarshal([]byte(gotCursor), &cursor); err != nil {
		t.Fatalf("decoding fetched cursor %q: %v", gotCursor, err)
	}
	if cursor.ID != 11 || !cursor.DisplayAt.Equal(expected[1].DisplayAt) {
		t.Errorf("fetched cursor = %+v, want display_at %s id 11", cursor, expected[1].DisplayAt)
	}
	if res.Pages != 2 || res.Continuations != 1 || len(res.Events) != len(expected) {
		t.Errorf("walk result = pages %d continuations %d events %d, want 2 1 %d",
			res.Pages, res.Continuations, len(res.Events), len(expected))
	}
	if res.Ties.Groups != 2 || res.Ties.Events != 4 || res.Ties.Boundaries != 1 {
		t.Errorf("tie summary = %+v, want groups 2 events 4 boundaries 1", res.Ties)
	}
}

// TestReplayEventWalkRejectsIncompleteTraversal checks that event page walks
// reject an early null continuation, dropped events and repeated events.
func TestReplayEventWalkRejectsIncompleteTraversal(t *testing.T) {
	base := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	expected := []replayExpectedEvent{
		{ID: 10, DisplayAt: base},
		{ID: 11, DisplayAt: base.Add(time.Minute)},
		{ID: 12, DisplayAt: base.Add(time.Minute)},
		{ID: 13, DisplayAt: base.Add(2 * time.Minute)},
		{ID: 14, DisplayAt: base.Add(2 * time.Minute)},
	}
	cursor11 := &replayPerfCursor{DisplayAt: expected[1].DisplayAt, ID: 11}
	tests := []struct {
		name    string
		first   replayPerfPage
		next    replayPerfPage
		fetches int
		want    string
	}{
		{
			name: "early null next on first page",
			first: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 10, DisplayAt: expected[0].DisplayAt},
				{ID: 11, DisplayAt: expected[1].DisplayAt},
			}, nil),
			want: "first page next is null, want continuation: page has 2 of 5 expected events",
		},
		{
			name: "early null next after tie continuation",
			first: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 10, DisplayAt: expected[0].DisplayAt},
				{ID: 11, DisplayAt: expected[1].DisplayAt},
			}, cursor11),
			next: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 12, DisplayAt: expected[2].DisplayAt},
				{ID: 13, DisplayAt: expected[3].DisplayAt},
			}, nil),
			fetches: 1,
			want:    "pagination ended at page 2: collected 4 events, want 5; missing 1 [14]",
		},
		{
			name: "dropped event in same display_at group",
			first: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 10, DisplayAt: expected[0].DisplayAt},
				{ID: 11, DisplayAt: expected[1].DisplayAt},
			}, cursor11),
			next: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 13, DisplayAt: expected[3].DisplayAt},
				{ID: 14, DisplayAt: expected[4].DisplayAt},
			}, nil),
			fetches: 1,
			want:    "pagination ended at page 2: collected 4 events, want 5; missing 1 [12]",
		},
		{
			name: "duplicated event in same display_at group",
			first: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 10, DisplayAt: expected[0].DisplayAt},
				{ID: 11, DisplayAt: expected[1].DisplayAt},
			}, cursor11),
			next: replayWalkTestEventPage(t, []replayPerfEvent{
				{ID: 12, DisplayAt: expected[2].DisplayAt},
				{ID: 11, DisplayAt: expected[1].DisplayAt},
			}, nil),
			fetches: 1,
			want:    "events page 2 repeats event 11",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fetches := 0
			fetch := func(rawCursor string, pageNo int) (replayPerfPage, error) {
				fetches++
				if pageNo != 2 || tc.next.raw == nil {
					return replayPerfPage{}, fmt.Errorf("unexpected fetch on page %d", pageNo)
				}
				return tc.next, nil
			}
			_, err := walkReplayEventPages(tc.first, expected, "unit", nil, fetch)
			if err == nil {
				t.Fatal("walk succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("walk error = %q, want it to contain %q", err.Error(), tc.want)
			}
			if fetches != tc.fetches {
				t.Errorf("fetches = %d, want %d", fetches, tc.fetches)
			}
		})
	}
}

// TestReplayEventWalkRequiresFirstPageContinuationForLargeWindow checks that a
// first page for more events than one page holds requires a continuation
// cursor.
func TestReplayEventWalkRequiresFirstPageContinuationForLargeWindow(t *testing.T) {
	base := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	expected := make([]replayExpectedEvent, replayPerfMaxEvents+1)
	for i := range expected {
		expected[i] = replayExpectedEvent{ID: int64(i + 1), DisplayAt: base.Add(time.Duration(i) * time.Second)}
	}
	first := replayWalkTestEventPage(t, []replayPerfEvent{{ID: 1, DisplayAt: expected[0].DisplayAt}}, nil)
	fetch := func(rawCursor string, pageNo int) (replayPerfPage, error) {
		return replayPerfPage{}, fmt.Errorf("unexpected fetch on page %d", pageNo)
	}
	_, err := walkReplayEventPages(first, expected, "unit", nil, fetch)
	if err == nil {
		t.Fatal("walk succeeded, want an error")
	}
	want := "first page next is null, want continuation: 2001 expected events exceed page capacity 2000"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("walk error = %q, want it to contain %q", err.Error(), want)
	}
}

// TestReplaySessionWalkRequiresExactSessionSet checks that session page walks
// follow sessions_next and collect exactly the expected session set.
func TestReplaySessionWalkRequiresExactSessionSet(t *testing.T) {
	expected := make([]string, 30)
	for i := range expected {
		expected[i] = fmt.Sprintf("session-%02d", i+1)
	}
	firstSessions := make([]replayPerfSession, 20)
	for i := range firstSessions {
		firstSessions[i] = replayPerfSession{Session: expected[i]}
	}
	next := expected[20]
	first := replayWalkTestSessionPage(t, firstSessions, &next)
	var gotAfter string
	fetch := func(after string, pageNo int) (replayPerfPage, error) {
		gotAfter = after
		if pageNo != 2 {
			return replayPerfPage{}, fmt.Errorf("unexpected page %d", pageNo)
		}
		rest := make([]replayPerfSession, 0, len(expected)-20)
		for _, name := range expected[20:] {
			rest = append(rest, replayPerfSession{Session: name})
		}
		return replayWalkTestSessionPage(t, rest, nil), nil
	}
	res, err := walkReplaySessionPages(first, expected, "unit", nil, fetch)
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if gotAfter != next {
		t.Errorf("fetched sessions_after = %q, want %q", gotAfter, next)
	}
	if res.Pages != 2 || res.Continuations != 1 || len(res.Sessions) != len(expected) {
		t.Errorf("walk result = pages %d continuations %d sessions %d, want 2 1 %d",
			res.Pages, res.Continuations, len(res.Sessions), len(expected))
	}
	for i, name := range expected {
		if res.Sessions[i] != name {
			t.Errorf("session %d = %q, want %q", i, res.Sessions[i], name)
		}
	}
}

// TestReplaySessionWalkRejectsIncompleteTraversal checks that session page
// walks reject missing or extra continuations and unexpected sessions.
func TestReplaySessionWalkRejectsIncompleteTraversal(t *testing.T) {
	expected := make([]string, 30)
	for i := range expected {
		expected[i] = fmt.Sprintf("session-%02d", i+1)
	}
	firstPage := make([]replayPerfSession, 20)
	for i := range firstPage {
		firstPage[i] = replayPerfSession{Session: expected[i]}
	}
	next := expected[20]
	tests := []struct {
		name    string
		want    []string
		first   replayPerfPage
		next    replayPerfPage
		fetches int
		errWant string
	}{
		{
			name:    "null sessions_next with prefix under page cap",
			want:    expected[:3],
			first:   replayWalkTestSessionPage(t, firstPage[:2], nil),
			fetches: 0,
			errWant: "first page sessions_next is null, want continuation: page has 2 of 3 expected sessions",
		},
		{
			name:    "null sessions_next for 30-session window",
			want:    expected,
			first:   replayWalkTestSessionPage(t, firstPage, nil),
			fetches: 0,
			errWant: "first page sessions_next is null, want continuation: 30 expected sessions exceed page capacity 20",
		},
		{
			name:  "early null next after continuation",
			want:  expected,
			first: replayWalkTestSessionPage(t, firstPage, &next),
			next: replayWalkTestSessionPage(t, []replayPerfSession{
				{Session: expected[20]}, {Session: expected[21]},
			}, nil),
			fetches: 1,
			errWant: "sessions pagination ended at page 2: collected 22 sessions, want 30",
		},
		{
			name:    "non-null next after all expected sessions",
			want:    expected[:2],
			first:   replayWalkTestSessionPage(t, firstPage[:2], &expected[2]),
			fetches: 0,
			errWant: "first page sessions_next is non-null, want nil: page has all 2 expected sessions",
		},
		{
			name: "unexpected session with equal count",
			want: expected[:3],
			first: replayWalkTestSessionPage(t, []replayPerfSession{
				{Session: expected[0]}, {Session: expected[1]},
			}, &expected[2]),
			next: replayWalkTestSessionPage(t, []replayPerfSession{
				{Session: "session-99"},
			}, nil),
			fetches: 1,
			errWant: "collected 3 sessions, want 3; missing 1 [session-03], unexpected 1 [session-99]",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fetches := 0
			fetch := func(after string, pageNo int) (replayPerfPage, error) {
				fetches++
				if pageNo != 2 || tc.next.raw == nil {
					return replayPerfPage{}, fmt.Errorf("unexpected fetch on page %d", pageNo)
				}
				return tc.next, nil
			}
			_, err := walkReplaySessionPages(tc.first, tc.want, "unit", nil, fetch)
			if err == nil {
				t.Fatal("walk succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tc.errWant) {
				t.Errorf("walk error = %q, want it to contain %q", err.Error(), tc.errWant)
			}
			if fetches != tc.fetches {
				t.Errorf("fetches = %d, want %d", fetches, tc.fetches)
			}
		})
	}
}

func replayWalkTestEventPage(t *testing.T, events []replayPerfEvent, next *replayPerfCursor) replayPerfPage {
	t.Helper()
	rawEvents, err := json.Marshal(events)
	if err != nil {
		t.Fatalf("marshaling synthetic events: %v", err)
	}
	raw := map[string]json.RawMessage{"events": rawEvents}
	if next != nil {
		rawNext, err := json.Marshal(next)
		if err != nil {
			t.Fatalf("marshaling synthetic next cursor: %v", err)
		}
		raw["next"] = rawNext
	} else {
		raw["next"] = json.RawMessage("null")
	}
	return replayPerfPage{raw: raw, bodyBytes: len(rawEvents) + 2, events: events, next: next}
}

func replayWalkTestSessionPage(t *testing.T, sessions []replayPerfSession, next *string) replayPerfPage {
	t.Helper()
	rawSessions, err := json.Marshal(sessions)
	if err != nil {
		t.Fatalf("marshaling synthetic sessions: %v", err)
	}
	raw := map[string]json.RawMessage{"sessions": rawSessions}
	if next != nil {
		rawNext, err := json.Marshal(*next)
		if err != nil {
			t.Fatalf("marshaling synthetic sessions_next: %v", err)
		}
		raw["sessions_next"] = rawNext
	} else {
		raw["sessions_next"] = json.RawMessage("null")
	}
	return replayPerfPage{raw: raw, bodyBytes: len(rawSessions) + 2, sessions: sessions, sessionsNext: next}
}
