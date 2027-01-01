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

	"gorm.io/gorm"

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

// TestReplayStats measures replay paging, statistics and defect-origin
// responses on the full ledger with seeded telemetry and Bug fix units.
func TestReplayStats(t *testing.T) {
	totalStart := time.Now()
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	book := sharedFullBook(t)
	seedStart := time.Now()
	res := seedFullReplayStats(t, book)
	t.Logf("perf: replay stats seed: project=%s sessions=%d telemetry_days=%d telemetry_rows=%d point_rows=%d bug_units=%d now=%s took=%s",
		res.Project, len(res.Sessions), len(res.Days), res.TelemetryRows, res.PointRows,
		len(res.BugUnits), res.Now.UTC().Format(time.RFC3339), time.Since(seedStart))
	if book.Projects[0] != res.Project {
		t.Fatalf("perf: seeded project = %q, want largest Full project %q", res.Project, book.Projects[0])
	}
	if len(res.Sessions) != replayStatsFullSessions {
		t.Fatalf("perf: seeded sessions = %d, want %d", len(res.Sessions), replayStatsFullSessions)
	}

	client := &http.Client{Timeout: replayPerfClientTimeout}
	baseURL := book.H.URL()
	project := book.Projects[0]
	now := res.Now

	// Each seeded day has exactly three active sessions, so the one-day window
	// is the latest complete seeded day whose active sessions are on the first
	// page of sessions rather than the trailing 24 hours.
	activeDay, err := res.firstPageActiveDay()
	if err != nil {
		t.Fatal(err)
	}
	replayPerfCheckActiveOnFirstPage(t, client, baseURL, project, res, activeDay)
	for _, tc := range []struct {
		label string
		from  time.Time
		to    time.Time
		limit time.Duration
	}{
		{label: "1d", from: activeDay.Start, to: activeDay.End, limit: replayPerfOneDayLimit},
		{label: "31d", from: now.Add(-31 * 24 * time.Hour), to: now, limit: replayPerfMonthLimit},
	} {
		t.Run("replay "+tc.label, func(t *testing.T) {
			measureReplayWindow(
				t, client, baseURL, project, res.ProjectID, book.H.DB(), res.Sessions,
				tc.from, tc.to, tc.label, tc.limit,
			)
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

func replayPerfCheckActiveOnFirstPage(t *testing.T, client *http.Client, baseURL, project string, res *replayStatsSeedResult, day replayStatsSeedDay) {
	t.Helper()
	active := res.activeSessionNames(day.Day)
	if len(active) != seedActivePerDay {
		t.Fatalf("perf: seeded day %s has %d active sessions, want %d", day.Day, len(active), seedActivePerDay)
	}
	params := url.Values{}
	params.Set("project", project)
	params.Set("from", day.Start.UTC().Format(time.RFC3339Nano))
	params.Set("to", day.End.UTC().Format(time.RFC3339Nano))
	first := replayPerfDecodeFirstPage(t, replayPerfGet(t, client, baseURL+"/api/v1/replay?"+params.Encode()))
	onPage := make(map[string]bool, len(first.sessions))
	for _, view := range first.sessions {
		onPage[view.Session] = true
	}
	for _, name := range active {
		if !onPage[name] {
			t.Fatalf("perf: replay first page of day %s lacks active session %q, it has %d sessions", day.Day, name, len(first.sessions))
		}
	}
}

func measureReplayWindow(t *testing.T, client *http.Client, baseURL, project string, projectID int64, db *gorm.DB, expectedSessions []string, from, to time.Time, label string, limit time.Duration) {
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

	expectedEvents := replayPerfExpectedEvents(t, db, projectID, from, to)
	eventWalk := walkReplayPerfEvents(t, client, baseURL, params, first, label, expectedEvents)
	if label == "31d" && eventWalk.Ties.Boundaries == 0 {
		t.Fatalf("perf: replay %s event walk has no same-display_at page boundary, want at least one", label)
	}
	replayPerfCheckEventTieBoundary(t, client, baseURL, params, expectedEvents, label)
	walkReplayPerfSessions(t, client, baseURL, params, first, label, expectedSessions)

	MeasureFailFast(t, "replay "+label+" first page", limit, func() error {
		return replayPerfRequest(client, target)
	})
}

func replayPerfExpectedEvents(t *testing.T, db *gorm.DB, projectID int64, from, to time.Time) []replayExpectedEvent {
	t.Helper()
	var rows []struct {
		ID         int64      `gorm:"column:id"`
		At         time.Time  `gorm:"column:at"`
		OccurredAt *time.Time `gorm:"column:occurred_at"`
	}
	err := db.Raw(
		`SELECT events.id, events.at, events.occurred_at
		 FROM events
		 JOIN items ON items.id = events.item_id
		 WHERE items.project_id = ?
		   AND events.deleted_at IS NULL
		   AND COALESCE(events.occurred_at, events.at) >= ?
		   AND COALESCE(events.occurred_at, events.at) < ?`,
		projectID, from.UTC(), to.UTC(),
	).Scan(&rows).Error
	if err != nil {
		t.Fatalf("perf: loading expected events for window %s..%s: %v", from, to, err)
	}
	expected := make([]replayExpectedEvent, 0, len(rows))
	for _, row := range rows {
		displayAt := row.At.UTC()
		if row.OccurredAt != nil && !row.OccurredAt.IsZero() {
			displayAt = row.OccurredAt.UTC()
		}
		expected = append(expected, replayExpectedEvent{ID: row.ID, DisplayAt: displayAt})
	}
	sort.Slice(expected, func(i, j int) bool {
		if !expected[i].DisplayAt.Equal(expected[j].DisplayAt) {
			return expected[i].DisplayAt.Before(expected[j].DisplayAt)
		}
		return expected[i].ID < expected[j].ID
	})
	return expected
}

func walkReplayPerfEvents(t *testing.T, client *http.Client, baseURL string, params url.Values, first replayPerfPage, label string, expected []replayExpectedEvent) replayEventWalkResult {
	t.Helper()
	fetch := func(rawCursor string, pageNo int) (replayPerfPage, error) {
		return replayPerfNextEventPage(t, client, baseURL, params, rawCursor, label, pageNo), nil
	}
	res, err := walkReplayEventPages(first, expected, label, t.Logf, fetch)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return res
}

func walkReplayPerfSessions(t *testing.T, client *http.Client, baseURL string, params url.Values, first replayPerfPage, label string, expected []string) replaySessionWalkResult {
	t.Helper()
	fetch := func(after string, pageNo int) (replayPerfPage, error) {
		return replayPerfNextSessionPage(t, client, baseURL, params, after, label, pageNo), nil
	}
	res, err := walkReplaySessionPages(first, expected, label, t.Logf, fetch)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return res
}

func replayPerfCheckEventTieBoundary(t *testing.T, client *http.Client, baseURL string, params url.Values, expected []replayExpectedEvent, label string) {
	t.Helper()
	ties := replayEventTies(expected)
	if len(ties) == 0 {
		t.Fatalf("perf: replay %s expected events have no same-display_at groups", label)
	}
	tie := ties[len(ties)-1]
	cursor := replayPerfCursor{DisplayAt: expected[tie.Start].DisplayAt, ID: expected[tie.Start].ID}
	cursorRaw, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("perf: replay %s encoding tie cursor: %v", label, err)
	}
	suffix := expected[tie.Start+1:]
	if len(suffix) == 0 {
		t.Fatalf("perf: replay %s tie group at event %d has no events after the cursor", label, expected[tie.Start].ID)
	}
	tieLabel := label + " tie"
	first := replayPerfNextEventPage(t, client, baseURL, params, string(cursorRaw), tieLabel, 1)
	fetch := func(rawCursor string, pageNo int) (replayPerfPage, error) {
		return replayPerfNextEventPage(t, client, baseURL, params, rawCursor, tieLabel, pageNo), nil
	}
	res, walkErr := walkReplayEventPages(first, suffix, tieLabel, nil, fetch)
	if walkErr != nil {
		t.Fatalf("%v", walkErr)
	}
	t.Logf("perf: replay %s tie boundary: cursor display_at=%s id=%d group_events=%d suffix_events=%d pages=%d",
		label, expected[tie.Start].DisplayAt.UTC().Format(time.RFC3339Nano), expected[tie.Start].ID,
		tie.Length, len(suffix), res.Pages)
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

// replayFirstPageSessions is the number of sessions the replay first page
// returns, internal/dashboard replayMaxSessions.
const replayFirstPageSessions = 20

// firstPageActiveDay returns the latest complete seeded day whose active
// sessions all rank within the first replayFirstPageSessions sessions in the
// replay order: session name, then ID. A window of that day holds a subset of
// the seeded sessions, and a subset ranks no later than the full list.
func (r *replayStatsSeedResult) firstPageActiveDay() (replayStatsSeedDay, error) {
	order := make([]int, len(r.Sessions))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		i, j := order[a], order[b]
		if r.Sessions[i] != r.Sessions[j] {
			return r.Sessions[i] < r.Sessions[j]
		}
		return r.SessionIDs[i] < r.SessionIDs[j]
	})
	rank := make([]int, len(order))
	for pos, idx := range order {
		rank[idx] = pos
	}
	for dayIdx := len(r.Days) - 2; dayIdx >= 0; dayIdx-- {
		onFirstPage := true
		for s := range r.Sessions {
			if seedSessionActive(r.Config, s, dayIdx) && rank[s] >= replayFirstPageSessions {
				onFirstPage = false
				break
			}
		}
		if onFirstPage {
			return r.Days[dayIdx], nil
		}
	}
	return replayStatsSeedDay{}, fmt.Errorf("perf: no complete seeded day has all its active sessions among the first %d of %d sessions",
		replayFirstPageSessions, len(r.Sessions))
}

// activeSessionNames returns the names of the sessions that emit telemetry on
// the seeded day with the given Day label.
func (r *replayStatsSeedResult) activeSessionNames(day string) []string {
	var names []string
	for dayIdx, d := range r.Days {
		if d.Day != day {
			continue
		}
		for s, name := range r.Sessions {
			if seedSessionActive(r.Config, s, dayIdx) {
				names = append(names, name)
			}
		}
	}
	return names
}
