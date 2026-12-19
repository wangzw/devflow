//go:build perf

package perf

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	replayPerfOneDayLimit  = 500 * time.Millisecond
	replayPerfMonthLimit   = 2 * time.Second
	replayPerfStatsLimit   = time.Second
	replayPerfOriginsLimit = 500 * time.Millisecond

	replayPerfStatsDays     = 30
	replayPerfMaxEvents     = 2000
	replayPerfMaxSessions   = 20
	replayPerfMaxPageBytes  = 1 << 20
	replayPerfMaxPages      = 10_000
	replayPerfClientTimeout = 30 * time.Second
)

var (
	replayPerfFirstPageKeys = []string{
		"now", "from", "to", "projects", "bucket_seconds", "raw_since", "items", "initial",
		"events", "next", "waits", "pendings", "decisions", "anomalies", "gaps",
		"sessions", "sessions_next", "drops",
	}
	replayPerfEventPageKeys   = []string{"now", "from", "to", "events", "next"}
	replayPerfSessionPageKeys = []string{"now", "from", "to", "sessions", "sessions_next"}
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

// TestReplayStats measures replay paging, statistics and defect-origin
// responses on the full ledger with seeded telemetry and Bug fix units.
func TestReplayStats(t *testing.T) {
	totalStart := time.Now()
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	book := Build(t, Full)
	seedStart := time.Now()
	res := seedFullReplayStats(t, book)
	t.Logf("perf: replay stats seed: project=%s sessions=%d telemetry_days=%d telemetry_rows=%d point_rows=%d bug_units=%d now=%s took=%s",
		res.Project, len(res.Sessions), len(res.Days), res.TelemetryRows, res.PointRows,
		len(res.BugUnits), res.Now.UTC().Format(time.RFC3339), time.Since(seedStart))
	if book.Projects[0] != res.Project {
		t.Fatalf("perf: seeded project = %q, want largest Full project %q", res.Project, book.Projects[0])
	}

	client := &http.Client{Timeout: replayPerfClientTimeout}
	baseURL := book.H.URL()
	project := book.Projects[0]
	now := res.Now

	for _, tc := range []struct {
		label string
		span  time.Duration
		limit time.Duration
	}{
		{label: "1d", span: 24 * time.Hour, limit: replayPerfOneDayLimit},
		{label: "31d", span: 31 * 24 * time.Hour, limit: replayPerfMonthLimit},
	} {
		t.Run("replay "+tc.label, func(t *testing.T) {
			measureReplayWindow(t, client, baseURL, project, now.Add(-tc.span), now, tc.label, tc.limit)
		})
	}

	fromDay, toDay := replayPerfStatsWindow(now)
	statsWant := replayPerfStatsExpectation(t, book, res, fromDay, toDay)
	t.Run("stats 30d", func(t *testing.T) {
		params := url.Values{}
		params.Set("project", project)
		params.Set("from", fromDay)
		params.Set("to", toDay)
		target := baseURL + "/api/v1/stats?" + params.Encode()
		body := replayPerfGet(t, client, target)
		var report statsapi.Report
		if err := json.Unmarshal(body, &report); err != nil {
			t.Fatalf("perf: decoding stats response: %v", err)
		}
		if report.Project != project || report.From != fromDay || report.To != toDay {
			t.Fatalf("perf: stats header = %q %s..%s, want %q %s..%s",
				report.Project, report.From, report.To, project, fromDay, toDay)
		}
		if len(report.Units) != statsWant.units {
			t.Fatalf("perf: stats units = %d, want %d (%d seeded bug units and %d existing in window)",
				len(report.Units), statsWant.units, len(res.BugUnits), statsWant.units-len(res.BugUnits))
		}
		if len(report.Sessions) != len(res.Sessions) {
			t.Fatalf("perf: stats sessions = %d, want %d", len(report.Sessions), len(res.Sessions))
		}
		if counts := report.Summary.Counts; counts.Landed != statsWant.landed ||
			counts.Completed != statsWant.completed || counts.Withdrawn != statsWant.withdrawn {
			t.Fatalf("perf: stats counts = %+v, want landed=%d completed=%d withdrawn=%d",
				counts, statsWant.landed, statsWant.completed, statsWant.withdrawn)
		}
		replayPerfCheckStatsBugUnits(t, report, res)
		t.Logf("perf: stats %d-day project=%s window=%s..%s response: %d bytes, sessions=%d, units=%d (seeded=%d existing=%d)",
			replayPerfStatsDays, project, fromDay, toDay, len(body), len(report.Sessions), len(report.Units),
			len(res.BugUnits), statsWant.units-len(res.BugUnits))
		t.Logf("perf: stats %d-day target: P95 <= %s", replayPerfStatsDays, replayPerfStatsLimit)
		Measure(t, "stats 30d", replayPerfStatsLimit, func() error {
			return replayPerfRequest(client, target)
		})
	})

	t.Run("origins 30d", func(t *testing.T) {
		params := url.Values{}
		params.Set("project", project)
		params.Set("from", fromDay)
		params.Set("to", toDay)
		target := baseURL + "/api/v1/stats/origins?" + params.Encode()
		body := replayPerfGet(t, client, target)
		var report statsapi.OriginsReport
		if err := json.Unmarshal(body, &report); err != nil {
			t.Fatalf("perf: decoding origins response: %v", err)
		}
		if report.Project != project || report.From != fromDay || report.To != toDay {
			t.Fatalf("perf: origins header = %q %s..%s, want %q %s..%s",
				report.Project, report.From, report.To, project, fromDay, toDay)
		}
		if len(report.Units) != len(res.BugUnits) {
			t.Fatalf("perf: origins units = %d, want %d", len(report.Units), len(res.BugUnits))
		}
		ready := replayPerfCheckOriginsBugUnits(t, report, res)
		t.Logf("perf: origins %d-day project=%s window=%s..%s response: %d bytes, units=%d, ready=%d",
			replayPerfStatsDays, project, fromDay, toDay, len(body), len(report.Units), ready)
		t.Logf("perf: origins %d-day target: P95 <= %s", replayPerfStatsDays, replayPerfOriginsLimit)
		Measure(t, "origins 30d", replayPerfOriginsLimit, func() error {
			return replayPerfRequest(client, target)
		})
	})

	t.Logf("perf: replay stats total wall time: %s", time.Since(totalStart))
}

func measureReplayWindow(t *testing.T, client *http.Client, baseURL, project string, from, to time.Time, label string, limit time.Duration) {
	t.Helper()
	params := url.Values{}
	params.Set("project", project)
	params.Set("from", from.UTC().Format(time.RFC3339Nano))
	params.Set("to", to.UTC().Format(time.RFC3339Nano))
	target := baseURL + "/api/v1/replay?" + params.Encode()
	body := replayPerfGet(t, client, target)
	first := replayPerfDecodeFirstPage(t, body)
	if len(first.events) == 0 {
		t.Fatal("perf: replay first page has no events")
	}
	if len(first.sessions) == 0 {
		t.Fatal("perf: replay first page has no sessions")
	}
	t.Logf("perf: replay %s request: project=%s from=%s to=%s url_bytes=%d",
		label, project, params.Get("from"), params.Get("to"), len(target))
	t.Logf("perf: replay %s first page response: project=%s events=%d sessions=%d response_bytes=%d",
		label, project, len(first.events), len(first.sessions), len(body))
	t.Logf("perf: replay %s target: P95 <= %s", label, limit)

	walkReplayPerfEvents(t, client, baseURL, params, first, label)
	walkReplayPerfSessions(t, client, baseURL, params, first, label)

	Measure(t, "replay "+label+" first page", limit, func() error {
		return replayPerfRequest(client, target)
	})
}

func walkReplayPerfEvents(t *testing.T, client *http.Client, baseURL string, params url.Values, first replayPerfPage, label string) {
	t.Helper()
	page := first
	pageNo := 1
	continuations := 0
	seen := make(map[int64]bool)
	var (
		lastAt          time.Time
		lastID          int64
		maxEventsBytes  int
		maxResponseSize int
	)
	for {
		if len(page.events) == 0 {
			t.Fatalf("perf: replay %s events page %d is empty", label, pageNo)
		}
		if len(page.events) > replayPerfMaxEvents {
			t.Fatalf("perf: replay %s events page %d has %d events, limit %d",
				label, pageNo, len(page.events), replayPerfMaxEvents)
		}
		eventsBytes := len(page.raw["events"])
		if eventsBytes > replayPerfMaxPageBytes {
			t.Fatalf("perf: replay %s events page %d serialized events = %d bytes, limit %d",
				label, pageNo, eventsBytes, replayPerfMaxPageBytes)
		}
		if eventsBytes > maxEventsBytes {
			maxEventsBytes = eventsBytes
		}
		if page.bodyBytes > maxResponseSize {
			maxResponseSize = page.bodyBytes
		}
		for _, event := range page.events {
			if seen[event.ID] {
				t.Fatalf("perf: replay %s events page %d repeats event %d", label, pageNo, event.ID)
			}
			seen[event.ID] = true
			at := event.DisplayAt.UTC()
			if !lastAt.IsZero() && (at.Before(lastAt) || (at.Equal(lastAt) && event.ID <= lastID)) {
				t.Fatalf("perf: replay %s events are not strictly ordered at page %d event %d", label, pageNo, event.ID)
			}
			lastAt = at
			lastID = event.ID
		}
		t.Logf("perf: replay %s events page %d: events=%d events_bytes=%d response_bytes=%d next=%t",
			label, pageNo, len(page.events), eventsBytes, page.bodyBytes, page.next != nil)
		if page.next == nil {
			break
		}
		if page.next.ID != lastID || !page.next.DisplayAt.Equal(lastAt) {
			t.Fatalf("perf: replay %s events page %d next cursor = %+v, want display_at %s id %d",
				label, pageNo, *page.next, lastAt, lastID)
		}
		if pageNo >= replayPerfMaxPages {
			t.Fatalf("perf: replay %s events pagination exceeded %d pages", label, replayPerfMaxPages)
		}
		continuations++
		page = replayPerfNextEventPage(t, client, baseURL, params, string(page.raw["next"]), label, pageNo+1)
		pageNo++
	}
	t.Logf("perf: replay %s events summary: pages=%d continuation_pages=%d total_events=%d max_events_bytes=%d max_response_bytes=%d limits=events<=%d bytes<=%d",
		label, pageNo, continuations, len(seen), maxEventsBytes, maxResponseSize,
		replayPerfMaxEvents, replayPerfMaxPageBytes)
}

func walkReplayPerfSessions(t *testing.T, client *http.Client, baseURL string, params url.Values, first replayPerfPage, label string) {
	t.Helper()
	page := first
	pageNo := 1
	continuations := 0
	seen := make(map[string]bool)
	var (
		lastName         string
		maxSessionsBytes int
		maxResponseSize  int
	)
	for {
		if len(page.sessions) == 0 {
			t.Fatalf("perf: replay %s sessions page %d is empty", label, pageNo)
		}
		if len(page.sessions) > replayPerfMaxSessions {
			t.Fatalf("perf: replay %s sessions page %d has %d sessions, limit %d",
				label, pageNo, len(page.sessions), replayPerfMaxSessions)
		}
		sessionsBytes := len(page.raw["sessions"])
		if sessionsBytes > replayPerfMaxPageBytes {
			t.Fatalf("perf: replay %s sessions page %d serialized sessions = %d bytes, limit %d",
				label, pageNo, sessionsBytes, replayPerfMaxPageBytes)
		}
		if sessionsBytes > maxSessionsBytes {
			maxSessionsBytes = sessionsBytes
		}
		if page.bodyBytes > maxResponseSize {
			maxResponseSize = page.bodyBytes
		}
		for _, session := range page.sessions {
			if seen[session.Session] {
				t.Fatalf("perf: replay %s sessions page %d repeats session %q", label, pageNo, session.Session)
			}
			seen[session.Session] = true
			if lastName != "" && session.Session <= lastName {
				t.Fatalf("perf: replay %s sessions are not strictly ordered at page %d session %q after %q",
					label, pageNo, session.Session, lastName)
			}
			lastName = session.Session
		}
		t.Logf("perf: replay %s sessions page %d: sessions=%d sessions_bytes=%d response_bytes=%d sessions_next=%t",
			label, pageNo, len(page.sessions), sessionsBytes, page.bodyBytes, page.sessionsNext != nil)
		if page.sessionsNext == nil {
			break
		}
		if *page.sessionsNext <= lastName {
			t.Fatalf("perf: replay %s sessions page %d sessions_next = %q, want after %q",
				label, pageNo, *page.sessionsNext, lastName)
		}
		if pageNo >= replayPerfMaxPages {
			t.Fatalf("perf: replay %s sessions pagination exceeded %d pages", label, replayPerfMaxPages)
		}
		continuations++
		page = replayPerfNextSessionPage(t, client, baseURL, params, *page.sessionsNext, label, pageNo+1)
		pageNo++
	}
	t.Logf("perf: replay %s sessions summary: pages=%d continuation_pages=%d total_sessions=%d max_sessions_bytes=%d max_response_bytes=%d limits=sessions<=%d bytes<=%d",
		label, pageNo, continuations, len(seen), maxSessionsBytes, maxResponseSize,
		replayPerfMaxSessions, replayPerfMaxPageBytes)
}

func replayPerfNextEventPage(t *testing.T, client *http.Client, baseURL string, params url.Values, cursor, label string, pageNo int) replayPerfPage {
	t.Helper()
	next := replayPerfCloneValues(params)
	next.Set("after", cursor)
	target := baseURL + "/api/v1/replay?" + next.Encode()
	body := replayPerfGet(t, client, target)
	raw := replayPerfDecodeJSON(t, body)
	replayPerfCheckKeys(t, raw, replayPerfEventPageKeys...)
	page := replayPerfPage{raw: raw, bodyBytes: len(body)}
	if err := json.Unmarshal(raw["events"], &page.events); err != nil {
		t.Fatalf("perf: replay %s events page %d decoding events: %v", label, pageNo, err)
	}
	if err := json.Unmarshal(raw["next"], &page.next); err != nil {
		t.Fatalf("perf: replay %s events page %d decoding next: %v", label, pageNo, err)
	}
	return page
}

func replayPerfNextSessionPage(t *testing.T, client *http.Client, baseURL string, params url.Values, after, label string, pageNo int) replayPerfPage {
	t.Helper()
	next := replayPerfCloneValues(params)
	next.Set("sessions_after", after)
	target := baseURL + "/api/v1/replay?" + next.Encode()
	body := replayPerfGet(t, client, target)
	raw := replayPerfDecodeJSON(t, body)
	replayPerfCheckKeys(t, raw, replayPerfSessionPageKeys...)
	page := replayPerfPage{raw: raw, bodyBytes: len(body)}
	if err := json.Unmarshal(raw["sessions"], &page.sessions); err != nil {
		t.Fatalf("perf: replay %s sessions page %d decoding sessions: %v", label, pageNo, err)
	}
	if err := json.Unmarshal(raw["sessions_next"], &page.sessionsNext); err != nil {
		t.Fatalf("perf: replay %s sessions page %d decoding sessions_next: %v", label, pageNo, err)
	}
	return page
}

func replayPerfDecodeFirstPage(t *testing.T, body []byte) replayPerfPage {
	t.Helper()
	raw := replayPerfDecodeJSON(t, body)
	replayPerfCheckKeys(t, raw, replayPerfFirstPageKeys...)
	page := replayPerfPage{raw: raw, bodyBytes: len(body)}
	if err := json.Unmarshal(raw["events"], &page.events); err != nil {
		t.Fatalf("perf: decoding replay events: %v", err)
	}
	if err := json.Unmarshal(raw["next"], &page.next); err != nil {
		t.Fatalf("perf: decoding replay next: %v", err)
	}
	if err := json.Unmarshal(raw["sessions"], &page.sessions); err != nil {
		t.Fatalf("perf: decoding replay sessions: %v", err)
	}
	if err := json.Unmarshal(raw["sessions_next"], &page.sessionsNext); err != nil {
		t.Fatalf("perf: decoding replay sessions_next: %v", err)
	}
	return page
}

func replayPerfDecodeJSON(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("perf: decoding JSON response: %v", err)
	}
	if raw == nil {
		t.Fatal("perf: JSON response is not an object")
	}
	return raw
}

func replayPerfCheckKeys(t *testing.T, raw map[string]json.RawMessage, want ...string) {
	t.Helper()
	if len(raw) != len(want) {
		got := make([]string, 0, len(raw))
		for key := range raw {
			got = append(got, key)
		}
		sort.Strings(got)
		expected := append([]string(nil), want...)
		sort.Strings(expected)
		t.Fatalf("perf: response keys = %v, want %v", got, expected)
	}
	for _, key := range want {
		if _, ok := raw[key]; !ok {
			t.Errorf("perf: response is missing key %q", key)
		}
	}
}

func replayPerfGet(t *testing.T, client *http.Client, target string) []byte {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("perf: building GET %s: %v", target, err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("perf: GET %s: %v", target, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("perf: reading GET %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("perf: closing GET %s: %v", target, closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("perf: GET %s status = %d, want 200: %s", target, response.StatusCode, body)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("perf: GET %s Cache-Control = %q, want no-store", target, got)
	}
	if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("perf: GET %s Content-Type = %q, want application/json", target, got)
	}
	return body
}

func replayPerfRequest(client *http.Client, target string) error {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if copyErr != nil {
		return fmt.Errorf("reading body: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("closing body: %w", closeErr)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", response.StatusCode)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		return fmt.Errorf("Cache-Control = %q, want no-store", got)
	}
	if written == 0 {
		return fmt.Errorf("empty response")
	}
	return nil
}

type replayPerfStatsWindowExpectation struct {
	units     int
	landed    int
	completed int
	withdrawn int
}

func replayPerfStatsExpectation(t *testing.T, book *Book, res *replayStatsSeedResult, fromDay, toDay string) replayPerfStatsWindowExpectation {
	t.Helper()
	from, err := time.ParseInLocation("2006-01-02", fromDay, time.Local)
	if err != nil {
		t.Fatalf("perf: parsing stats from day %q: %v", fromDay, err)
	}
	to, err := time.ParseInLocation("2006-01-02", toDay, time.Local)
	if err != nil {
		t.Fatalf("perf: parsing stats to day %q: %v", toDay, err)
	}
	ended := true
	led := testkit.Resolve[ledger.Service](book.H)
	items, err := led.List(book.H.DB(), ledger.Filter{
		Project:    external.ProjectID(res.ProjectID),
		Kinds:      []ledger.Kind{ledger.KindUnit},
		Ended:      &ended,
		EndedSince: from,
		EndedUntil: to.AddDate(0, 0, 1),
	})
	if err != nil {
		t.Fatalf("perf: listing ended units in stats window: %v", err)
	}
	seeded := make(map[ledger.ItemID]bool, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		seeded[ledger.ItemID(bug.ID)] = true
	}
	want := replayPerfStatsWindowExpectation{units: len(res.BugUnits), landed: len(res.BugUnits)}
	for _, item := range items {
		if seeded[item.ID] {
			continue
		}
		want.units++
		switch item.Status {
		case ledger.EventLanded:
			want.landed++
		case ledger.EventCompleted:
			want.completed++
		case ledger.EventWithdrawn:
			want.withdrawn++
		}
	}
	return want
}

func replayPerfCheckStatsBugUnits(t *testing.T, report statsapi.Report, res *replayStatsSeedResult) {
	t.Helper()
	bugs := make(map[ledger.ItemID]replayStatsSeedBug, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		bugs[ledger.ItemID(bug.ID)] = bug
	}
	seen := make(map[ledger.ItemID]bool, len(res.BugUnits))
	for _, row := range report.Units {
		bug, ok := bugs[row.Item.ID]
		if !ok {
			continue
		}
		if seen[row.Item.ID] {
			t.Errorf("perf: stats bug unit %d is listed twice", row.Item.ID)
			continue
		}
		seen[row.Item.ID] = true
		if row.Ended != "landed" || !row.EndedAt.Equal(bug.LandedAt) {
			t.Errorf("perf: stats bug unit %d ended = %q at %s, want landed at %s",
				row.Item.ID, row.Ended, row.EndedAt, bug.LandedAt)
		}
		if row.Submitted == nil || row.Submitted.State != ledger.SizeReady ||
			row.Landed == nil || row.Landed.State != ledger.SizeReady {
			t.Errorf("perf: stats bug unit %d submitted/landed sizes = %+v / %+v, want ready sizes",
				row.Item.ID, row.Submitted, row.Landed)
		}
	}
	if len(seen) != len(res.BugUnits) {
		t.Fatalf("perf: stats seeded bug units = %d, want %d", len(seen), len(res.BugUnits))
	}
}

func replayPerfCheckOriginsBugUnits(t *testing.T, report statsapi.OriginsReport, res *replayStatsSeedResult) int {
	t.Helper()
	bugs := make(map[ledger.ItemID]bool, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		bugs[ledger.ItemID(bug.ID)] = true
	}
	seen := make(map[ledger.ItemID]bool, len(res.BugUnits))
	ready := 0
	for _, row := range report.Units {
		if !bugs[row.Item.ID] {
			t.Errorf("perf: origin unit %d is not a seeded bug unit", row.Item.ID)
		} else {
			if seen[row.Item.ID] {
				t.Errorf("perf: origin unit %d is listed twice", row.Item.ID)
			}
			seen[row.Item.ID] = true
		}
		if row.Trace.State != "ready" {
			t.Errorf("perf: origin unit %d trace state = %q, want ready", row.Item.ID, row.Trace.State)
		}
		if row.Trace.State == "ready" {
			ready++
		}
	}
	if len(seen) != len(res.BugUnits) {
		t.Fatalf("perf: origins seeded bug units = %d, want %d", len(seen), len(res.BugUnits))
	}
	if ready != len(res.BugUnits) {
		t.Fatalf("perf: origins ready traces = %d, want %d", ready, len(res.BugUnits))
	}
	return ready
}

func replayPerfStatsWindow(now time.Time) (from, to string) {
	local := now.In(time.Local)
	year, month, day := local.Date()
	toDay := time.Date(year, month, day, 0, 0, 0, 0, time.Local)
	fromDay := toDay.AddDate(0, 0, -(replayPerfStatsDays - 1))
	return fromDay.Format("2006-01-02"), toDay.Format("2006-01-02")
}

func replayPerfCloneValues(values url.Values) url.Values {
	out := make(url.Values, len(values))
	for key, list := range values {
		out[key] = append([]string(nil), list...)
	}
	return out
}
