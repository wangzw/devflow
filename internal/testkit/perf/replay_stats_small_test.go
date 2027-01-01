//go:build !race

package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	replayStatsSmallProject     = "perf/project-1"
	replayStatsSmallBaseSession = "architect"
	replayStatsSmallRetention   = 24 * time.Hour
	replayStatsSmallAdvance     = 60 * 24 * time.Hour

	replayStatsSmallBucketSeconds = 300
)

var (
	replayStatsSmallSize = Size{Projects: 1, Items: 20, Events: 100}

	replayStatsFirstPageKeys = []string{
		"now", "from", "to", "projects", "bucket_seconds", "raw_since", "items", "initial",
		"events", "next", "waits", "pendings", "decisions", "anomalies", "gaps",
		"sessions", "sessions_next", "drops",
	}
)

type replayStatsSmallTokens struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
	Sum           int64 `json:"sum"`
}

type replayStatsSmallBucket struct {
	Start         time.Time              `json:"start"`
	ActiveSeconds float64                `json:"active_seconds"`
	Requests      int                    `json:"requests"`
	Errors        int                    `json:"errors"`
	ToolCalls     int                    `json:"tool_calls"`
	ToolFailures  int                    `json:"tool_failures"`
	Compactions   int                    `json:"compactions"`
	Subagents     int                    `json:"subagents"`
	Tokens        replayStatsSmallTokens `json:"tokens"`
}

type replayStatsSmallDay struct {
	Day           string                 `json:"day"`
	ActiveSeconds float64                `json:"active_seconds"`
	Requests      int                    `json:"requests"`
	Errors        int                    `json:"errors"`
	ToolCalls     int                    `json:"tool_calls"`
	ToolFailures  int                    `json:"tool_failures"`
	Compactions   int                    `json:"compactions"`
	Subagents     int                    `json:"subagents"`
	Tokens        replayStatsSmallTokens `json:"tokens"`
}

type replayStatsSmallSession struct {
	Session string                   `json:"session"`
	Buckets []replayStatsSmallBucket `json:"buckets"`
	Days    []replayStatsSmallDay    `json:"days"`
}

type replayStatsSmallEventItem struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type replayStatsSmallEvent struct {
	ID        int64                     `json:"id"`
	At        time.Time                 `json:"at"`
	DisplayAt time.Time                 `json:"display_at"`
	By        string                    `json:"by"`
	Item      replayStatsSmallEventItem `json:"item"`
	Event     string                    `json:"event"`
	Commit    string                    `json:"commit"`
	Note      string                    `json:"note"`
	Reason    string                    `json:"reason"`
	Backfill  bool                      `json:"backfilled"`
}

type replayStatsSmallFirst struct {
	Now           time.Time                 `json:"now"`
	From          time.Time                 `json:"from"`
	To            time.Time                 `json:"to"`
	Projects      []string                  `json:"projects"`
	BucketSeconds int                       `json:"bucket_seconds"`
	RawSince      time.Time                 `json:"raw_since"`
	Items         []json.RawMessage         `json:"items"`
	Initial       []json.RawMessage         `json:"initial"`
	Events        []replayStatsSmallEvent   `json:"events"`
	Next          json.RawMessage           `json:"next"`
	Waits         []json.RawMessage         `json:"waits"`
	Pendings      []json.RawMessage         `json:"pendings"`
	Decisions     []json.RawMessage         `json:"decisions"`
	Anomalies     []json.RawMessage         `json:"anomalies"`
	Gaps          []json.RawMessage         `json:"gaps"`
	Sessions      []replayStatsSmallSession `json:"sessions"`
	SessionsNext  *string                   `json:"sessions_next"`
	Drops         []json.RawMessage         `json:"drops"`
}

type replayStatsSmallRun struct {
	signature []string
	replay    []byte
	stats     []byte
	origins   []byte
}

// TestReplayStatsSeedSmall checks that two small seeds produce identical
// tables and expected replay, stats and origins responses over the real HTTP
// endpoints.
func TestReplayStatsSeedSmall(t *testing.T) {
	if fullReplayStatsSeedConfig != (replayStatsSeedConfig{
		Sessions:        30,
		TelemetryDays:   30,
		TelemetryPerDay: 30_000,
		BugUnits:        200,
	}) {
		t.Fatalf("full seed config = %+v, want 30 sessions, 30 days, 30000 events per day and 200 bug units", fullReplayStatsSeedConfig)
	}
	if smallReplayStatsSeedConfig != (replayStatsSeedConfig{
		Sessions:        3,
		TelemetryDays:   3,
		TelemetryPerDay: 30,
		BugUnits:        6,
	}) {
		t.Fatalf("small seed config = %+v, want 3 sessions, 3 days, 30 events per day and 6 bug units", smallReplayStatsSeedConfig)
	}
	fullActiveDays := make([]int, fullReplayStatsSeedConfig.Sessions)
	for day := 0; day < fullReplayStatsSeedConfig.TelemetryDays; day++ {
		total, active := 0, 0
		for session := range fullActiveDays {
			count := seedEventCount(fullReplayStatsSeedConfig, session, day)
			total += count
			if count > 0 {
				active++
				fullActiveDays[session]++
				if count != 10_000 {
					t.Errorf("full seed day %d session %d events = %d, want 10000", day, session, count)
				}
			}
		}
		if total != 30_000 || active != 3 {
			t.Errorf("full seed day %d events = %d from %d sessions, want 30000 from 3", day, total, active)
		}
	}
	for session, days := range fullActiveDays {
		if days != 3 {
			t.Errorf("full seed session %d active days = %d, want 3", session, days)
		}
	}
	if replayStatsSmallSize != (Size{Projects: 1, Items: 20, Events: 100}) {
		t.Fatalf("small size = %+v, want Projects=1 Items=20 Events=100", replayStatsSmallSize)
	}
	var runs [2]replayStatsSmallRun
	for i, name := range []string{"first", "second"} {
		i, name := i, name
		t.Run(name, func(t *testing.T) {
			book := newReplayStatsSmallBook(t)
			res := seedReplayStats(t, book, smallReplayStatsSeedConfig)
			runs[i] = validateReplayStatsSmall(t, book, res, smallReplayStatsSeedConfig)
		})
	}
	if len(runs[0].signature) != len(runs[1].signature) {
		t.Fatalf("two seed runs differ in signature length: first %d, second %d", len(runs[0].signature), len(runs[1].signature))
	}
	for i := range runs[0].signature {
		if runs[0].signature[i] != runs[1].signature[i] {
			t.Fatalf("two seed runs differ at signature line %d:\nfirst:  %s\nsecond: %s",
				i+1, runs[0].signature[i], runs[1].signature[i])
		}
	}
	for _, response := range []struct {
		name  string
		first []byte
		last  []byte
	}{
		{"replay", runs[0].replay, runs[1].replay},
		{"stats", runs[0].stats, runs[1].stats},
		{"origins", runs[0].origins, runs[1].origins},
	} {
		if !bytes.Equal(response.first, response.last) {
			t.Fatalf("two seed runs returned different %s responses:\nfirst:  %s\nsecond: %s",
				response.name, response.first, response.last)
		}
	}
}

// TestReplayStatsSeedLocalMidnight checks that a seed starting at local
// midnight keeps every seeded time before now, replays every seeded Bug event
// and preserves positive active-time coverage for complete days.
func TestReplayStatsSeedLocalMidnight(t *testing.T) {
	originalLocal := time.Local
	t.Cleanup(func() {
		time.Local = originalLocal
	})
	time.Local = time.FixedZone("UTC-1", -60*60)

	book := newReplayStatsSmallBook(t)
	res := seedReplayStats(t, book, smallReplayStatsSeedConfig)
	localNow := res.Now.In(time.Local)
	if localNow.Hour() != 0 || localNow.Minute() != 0 || localNow.Second() != 0 || localNow.Nanosecond() != 0 {
		t.Fatalf("seed clock local time = %s, want local midnight", localNow)
	}
	run := validateReplayStatsSmall(t, book, res, smallReplayStatsSeedConfig)
	var replay replayStatsSmallFirst
	if err := json.Unmarshal(run.replay, &replay); err != nil {
		t.Fatalf("decoding midnight replay response: %v", err)
	}
	wantEvents := smallReplayStatsSeedConfig.BugUnits * replayStatsBugEventCount
	if len(replay.Events) != wantEvents {
		t.Fatalf("midnight replay events = %d, want %d", len(replay.Events), wantEvents)
	}
}

// TestReplayStatsSeedRefreshesBugIssuesAfterEarlierRefresh checks that seeding
// replay stats refreshes seeded Bug issue types after an earlier refresh
// advanced external facts.
func TestReplayStatsSeedRefreshesBugIssuesAfterEarlierRefresh(t *testing.T) {
	book := newReplayStatsSmallBook(t)
	previousAt := book.H.Clock().Now()
	book.H.GitHub().SetIssue(replayStatsSmallProject, fakegithub.Issue{
		Number:    99,
		Title:     "previous issue",
		State:     "open",
		CreatedAt: previousAt,
		UpdatedAt: previousAt,
	})
	ext := testkit.Resolve[external.Service](book.H)
	project, err := ext.Find(book.H.DB(), replayStatsSmallProject)
	if err != nil {
		t.Fatalf("finding small project: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	if err = ext.Refresh(ctx, project.ID); err != nil {
		cancel()
		t.Fatalf("refreshing previous issue: %v", err)
	}
	cancel()
	book.H.Settle()
	book.H.Clock().Advance(31 * time.Minute)

	res := seedReplayStats(t, book, smallReplayStatsSeedConfig)
	facts, err := ext.Facts(book.H.DB(), project.ID)
	if err != nil {
		t.Fatalf("reading external facts after seed: %v", err)
	}
	issues := make(map[int]external.Issue, len(facts.Issues))
	for _, issue := range facts.Issues {
		issues[issue.Number] = issue
	}
	for _, bug := range res.BugUnits {
		issue, ok := issues[bug.Issue]
		if !ok {
			t.Errorf("seeded bug issue %d is missing from external facts after incremental refresh", bug.Issue)
			continue
		}
		if issue.Type != "Bug" {
			t.Errorf("seeded bug issue %d type = %q, want Bug", bug.Issue, issue.Type)
		}
	}
}

func newReplayStatsSmallBook(t *testing.T) *Book {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithTimeout(60*time.Second),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 365 * 24 * time.Hour
			c.Reconcile.Interval = 365 * 24 * time.Hour
			c.Telemetry.Retention = replayStatsSmallRetention
		}),
	)
	h.Start()
	h.Register(replayStatsSmallProject)
	session := h.Session(replayStatsSmallProject, replayStatsSmallBaseSession)
	h.Settle()

	items := make([]map[string]any, replayStatsSmallSize.Items)
	for i := range items {
		items[i] = map[string]any{"kind": "unit", "title": fmt.Sprintf("base unit %02d", i+1)}
	}
	var created struct {
		Items []struct {
			ID        int64 `json:"id"`
			Duplicate bool  `json:"duplicate"`
		} `json:"items"`
	}
	createResult := session.Call("ledger.create", map[string]any{
		"project": replayStatsSmallProject,
		"items":   items,
	})
	replayStatsRequireOK(t, "ledger.create base items", createResult)
	createResult.Decode(t, &created)
	if len(created.Items) != replayStatsSmallSize.Items {
		t.Fatalf("base ledger.create returned %d items, want %d", len(created.Items), replayStatsSmallSize.Items)
	}
	refs := make([]string, len(created.Items))
	for i, item := range created.Items {
		if item.ID == 0 || item.Duplicate {
			t.Fatalf("base item %d = %+v, want a fresh item with an ID", i, item)
		}
		refs[i] = fmt.Sprintf("%d", item.ID)
	}
	recordBatches := []struct {
		event  string
		fields map[string]any
	}{
		{"dispatched", map[string]any{"assignee": replayStatsSmallBaseSession}},
		{"started", map[string]any{"branch": "feature/base"}},
		{"replanned", map[string]any{"note": "plan adjusted 1"}},
		{"replanned", map[string]any{"note": "plan adjusted 2"}},
	}
	for _, batch := range recordBatches {
		args := map[string]any{"items": refs, "event": batch.event}
		for key, value := range batch.fields {
			args[key] = value
		}
		res := session.Call("ledger.record", args)
		replayStatsRequireOK(t, "ledger.record base "+batch.event, res)
		var recorded struct {
			Records []struct {
				EventID   int64 `json:"event_id"`
				Duplicate bool  `json:"duplicate"`
			} `json:"records"`
		}
		res.Decode(t, &recorded)
		if len(recorded.Records) != len(refs) {
			t.Fatalf("ledger.record %s returned %d records, want %d", batch.event, len(recorded.Records), len(refs))
		}
		for i, row := range recorded.Records {
			if row.EventID == 0 || row.Duplicate {
				t.Fatalf("ledger.record %s record %d = %+v, want a fresh event", batch.event, i, row)
			}
		}
	}
	h.Clock().Advance(replayStatsSmallAdvance)
	h.Settle()

	var itemCount, eventCount int64
	if err := h.DB().Raw(`SELECT COUNT(*) FROM items`).Scan(&itemCount).Error; err != nil {
		t.Fatalf("counting base items: %v", err)
	}
	if err := h.DB().Raw(`SELECT COUNT(*) FROM events`).Scan(&eventCount).Error; err != nil {
		t.Fatalf("counting base events: %v", err)
	}
	if itemCount != int64(replayStatsSmallSize.Items) {
		t.Fatalf("base items = %d, want %d", itemCount, replayStatsSmallSize.Items)
	}
	if eventCount != int64(replayStatsSmallSize.Events) {
		t.Fatalf("base events = %d, want %d", eventCount, replayStatsSmallSize.Events)
	}
	return &Book{
		H:        h,
		Projects: []string{replayStatsSmallProject},
		Sessions: []*testkit.FakeSession{session},
		Unit:     refs[0],
	}
}

func replayStatsRequireOK(t *testing.T, what string, res testkit.Result) {
	t.Helper()
	if res.Err != nil {
		t.Fatalf("%s: %v", what, res.Err)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("%s: status %d, code %q, body %s", what, res.Status, res.Code, res.Body)
	}
}

func validateReplayStatsSmall(t *testing.T, book *Book, res *replayStatsSeedResult, cfg replayStatsSeedConfig) replayStatsSmallRun {
	t.Helper()
	validateReplayStatsSeedTables(t, book.H.DB(), res, cfg)
	validateReplayStatsMinutes(t, book.H.DB(), res)
	raw := analyzeReplayStatsRawTelemetry(t, book.H.DB(), res, cfg)
	validateReplayStatsDailyTables(t, book.H.DB(), res, raw)
	validateReplayStatsRuns(t, book.H.DB(), res, raw)
	validateReplayStatsSmallCoverage(t, book.H.DB(), raw, res, cfg)

	replayBody, replay := getReplayStatsReplay(t, book.H, res)
	validateReplayStatsReplay(t, replay, raw, res, cfg)
	statsBody, report := getReplayStatsReport(t, book.H, res)
	validateReplayStatsReport(t, report, raw, res, cfg)
	originsBody, origins := getReplayStatsOrigins(t, book.H, res)
	validateReplayStatsOrigins(t, origins, res, cfg)
	assertReplayStatsSessionsVisible(t, book, res, res.WindowStart, res.WindowEnd, "seed window")
	assertReplayStatsSessionsVisible(t, book, res, res.Now.Add(-30*24*time.Hour), res.Now, "30d")
	assertReplayStatsSessionsVisible(t, book, res, res.Now.Add(-replayStatsReplayWindow), res.Now, "31d")

	run := replayStatsSmallRun{
		signature: replayStatsSeedSignature(t, book.H.DB()),
		replay:    replayBody,
		stats:     statsBody,
		origins:   originsBody,
	}
	assertReplayStatsDashboardTelemetry(t, book, res)
	return run
}

// validateReplayStatsMinutes checks telemetry_minutes against the raw rows for
// the number of session-minutes and against the seed's daily tables for the
// column totals.
func validateReplayStatsMinutes(t *testing.T, db *gorm.DB, res *replayStatsSeedResult) {
	t.Helper()
	var wantRows int64
	if err := db.Raw(`SELECT COUNT(*) FROM (
		SELECT session_id, unixepoch(at) / 60 FROM telemetry_events
		UNION
		SELECT session_id, unixepoch(at) / 60 FROM telemetry_points)`).Scan(&wantRows).Error; err != nil {
		t.Fatalf("counting raw session-minutes: %v", err)
	}
	var gotRows int64
	if err := db.Raw(`SELECT COUNT(*) FROM telemetry_minutes`).Scan(&gotRows).Error; err != nil {
		t.Fatalf("counting telemetry_minutes: %v", err)
	}
	if gotRows == 0 || gotRows != wantRows {
		t.Errorf("telemetry_minutes rows = %d, want %d (distinct raw session-minutes)", gotRows, wantRows)
	}

	type totals struct {
		Records, Requests, Errors, ToolCalls, ToolFailures, Compactions, Subagents int64
		Input, Output, CacheRead, CacheCreation                                    int64
		Active                                                                     float64
	}
	var got totals
	if err := db.Raw(`SELECT SUM(records) AS records, SUM(requests) AS requests, SUM(errors) AS errors,
		SUM(tool_calls) AS tool_calls, SUM(tool_failures) AS tool_failures,
		SUM(compactions) AS compactions, SUM(subagents) AS subagents,
		SUM(input_tokens) AS input, SUM(output_tokens) AS output,
		SUM(cache_read_tokens) AS cache_read, SUM(cache_creation_tokens) AS cache_creation,
		SUM(active_seconds) AS active FROM telemetry_minutes`).Scan(&got).Error; err != nil {
		t.Fatalf("summing telemetry_minutes: %v", err)
	}
	var want totals
	if err := db.Raw(`SELECT SUM(api_requests) AS requests, SUM(api_errors) AS errors,
		SUM(tool_calls) AS tool_calls, SUM(tool_failures) AS tool_failures,
		SUM(compactions) AS compactions, SUM(subagents) AS subagents,
		SUM(active_user_seconds + active_cli_seconds) AS active FROM telemetry_daily`).Scan(&want).Error; err != nil {
		t.Fatalf("summing telemetry_daily: %v", err)
	}
	want.Records = int64(res.TelemetryRows + res.PointRows)
	for _, tc := range []struct {
		column string
		dest   *int64
	}{
		{"input", &want.Input},
		{"output", &want.Output},
		{"cache_read", &want.CacheRead},
		{"cache_creation", &want.CacheCreation},
	} {
		if err := db.Raw(`SELECT COALESCE(SUM(tokens), 0) FROM telemetry_daily_tokens WHERE "type" = ?`, tc.column).
			Scan(tc.dest).Error; err != nil {
			t.Fatalf("summing telemetry_daily_tokens %s: %v", tc.column, err)
		}
	}
	for _, c := range []struct {
		name      string
		got, want int64
	}{
		{"records", got.Records, want.Records},
		{"requests", got.Requests, want.Requests},
		{"errors", got.Errors, want.Errors},
		{"tool_calls", got.ToolCalls, want.ToolCalls},
		{"tool_failures", got.ToolFailures, want.ToolFailures},
		{"compactions", got.Compactions, want.Compactions},
		{"subagents", got.Subagents, want.Subagents},
		{"input_tokens", got.Input, want.Input},
		{"output_tokens", got.Output, want.Output},
		{"cache_read_tokens", got.CacheRead, want.CacheRead},
		{"cache_creation_tokens", got.CacheCreation, want.CacheCreation},
	} {
		if c.got != c.want {
			t.Errorf("telemetry_minutes %s total = %d, want %d", c.name, c.got, c.want)
		}
	}
	if diff := got.Active - want.Active; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("telemetry_minutes active_seconds total = %v, want %v", got.Active, want.Active)
	}
}

func validateReplayStatsSeedTables(t *testing.T, db *gorm.DB, res *replayStatsSeedResult, cfg replayStatsSeedConfig) {
	t.Helper()
	type tableWant struct {
		table string
		want  int64
	}
	counts := []tableWant{
		{"sessions", int64(cfg.Sessions)},
		{"telemetry_runs", int64(cfg.Sessions)},
		{"telemetry_events", int64(res.TelemetryRows)},
		{"telemetry_points", int64(res.PointRows)},
		{"telemetry_daily", int64(seedActiveSessionDays(cfg))},
		{"telemetry_sessions", int64(cfg.Sessions)},
		{"defect_origins", int64(cfg.BugUnits)},
		{"defect_origin_units", int64(cfg.BugUnits)},
		{"origin_traces", int64(cfg.BugUnits)},
		{"origin_trace_fixes", int64(cfg.BugUnits)},
		{"origin_trace_lines", int64(cfg.BugUnits)},
		{"agent_links", int64(cfg.BugUnits)},
		{"items", int64(replayStatsSmallSize.Items + 1 + cfg.Sessions + cfg.BugUnits)},
		{"events", int64(replayStatsSmallSize.Events + 2 + cfg.Sessions + cfg.BugUnits*replayStatsBugEventCount)},
	}
	for _, tc := range counts {
		var got int64
		if err := db.Raw(`SELECT COUNT(*) FROM ` + tc.table).Scan(&got).Error; err != nil {
			t.Fatalf("counting %s: %v", tc.table, err)
		}
		if got != tc.want {
			t.Errorf("%s rows = %d, want %d", tc.table, got, tc.want)
		}
	}
	for _, table := range []string{
		"telemetry_daily_tokens", "telemetry_daily_tools", "telemetry_daily_split",
		"telemetry_link_tokens", "telemetry_agents",
	} {
		var got int64
		if err := db.Raw(`SELECT COUNT(*) FROM ` + table).Scan(&got).Error; err != nil {
			t.Fatalf("counting %s: %v", table, err)
		}
		if got == 0 {
			t.Errorf("%s has no rows, want seeded attribution or tool data", table)
		}
	}
	var originsFrom int64
	if err := db.Raw(`SELECT seq FROM ledger_positions WHERE name = 'origins-from'`).Scan(&originsFrom).Error; err != nil {
		t.Fatalf("reading origins-from: %v", err)
	}
	bugIDs := make([]int64, 0, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		if bug.ID <= originsFrom {
			t.Errorf("bug unit %d is not above origins-from %d", bug.ID, originsFrom)
		}
		if !bug.LandedAt.Before(res.Now) {
			t.Errorf("bug unit %d landed_at %s is not before seed now %s", bug.ID, bug.LandedAt, res.Now)
		}
		if !bug.IssueCreatedAt.Before(res.Now) {
			t.Errorf("bug unit %d issue created_at %s is not before seed now %s", bug.ID, bug.IssueCreatedAt, res.Now)
		}
		if !bug.TraceAt.Before(res.Now) {
			t.Errorf("bug unit %d traced_at %s is not before seed now %s", bug.ID, bug.TraceAt, res.Now)
		}
		bugIDs = append(bugIDs, bug.ID)
	}
	var bugEvents []struct {
		ItemID int64     `gorm:"column:item_id"`
		At     time.Time `gorm:"column:at"`
	}
	if err := db.Raw(`SELECT item_id, at FROM events WHERE item_id IN ?`, bugIDs).Scan(&bugEvents).Error; err != nil {
		t.Fatalf("loading seeded bug event times: %v", err)
	}
	if len(bugEvents) != cfg.BugUnits*replayStatsBugEventCount {
		t.Errorf("seeded bug events = %d, want %d", len(bugEvents), cfg.BugUnits*replayStatsBugEventCount)
	}
	for _, event := range bugEvents {
		if !event.At.Before(res.Now) {
			t.Errorf("seeded bug event for item %d at %s is not before seed now %s", event.ItemID, event.At, res.Now)
		}
	}
	validateReplayStatsOriginsOrder(t, db, res)
	validateReplayStatsVisibility(t, db, res)
	validateReplayStatsSessionRegistration(t, db, res)
	validateReplayStatsAgentLinks(t, db, cfg)
	if len(res.Days) > 1 {
		var state struct {
			CleanedUntil *time.Time `gorm:"column:cleaned_until"`
		}
		if err := db.Raw(`SELECT cleaned_until FROM telemetry_state LIMIT 1`).Scan(&state).Error; err != nil {
			t.Fatalf("loading telemetry state watermark: %v", err)
		}
		want := res.Days[1].Start
		if state.CleanedUntil == nil || !state.CleanedUntil.Equal(want) {
			t.Errorf("telemetry_state cleaned_until = %v, want replay raw-since watermark %s", state.CleanedUntil, want)
		}
	}
}

func validateReplayStatsOriginsOrder(t *testing.T, db *gorm.DB, res *replayStatsSeedResult) {
	t.Helper()
	originIDs := make(map[int64]bool, len(res.BugUnits)+1)
	originIDs[res.Origin.ID] = true
	for _, bug := range res.BugUnits {
		if bug.OriginUnitID <= 0 || bug.OriginUnitID >= bug.ID {
			t.Errorf("bug unit %d origin_item_id %d is not earlier", bug.ID, bug.OriginUnitID)
		}
		if !bug.CreatedAt.Before(bug.LandedAt) {
			t.Errorf("bug unit %d created_at %s is not before landed_at %s", bug.ID, bug.CreatedAt, bug.LandedAt)
		}
		originIDs[bug.OriginUnitID] = true
	}
	ids := make([]int64, 0, len(originIDs))
	for id := range originIDs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var rows []struct {
		ItemID int64     `gorm:"column:item_id"`
		Event  string    `gorm:"column:event"`
		At     time.Time `gorm:"column:at"`
	}
	if err := db.Raw(`SELECT item_id, event, at FROM events
		WHERE item_id IN ? AND event IN ('created', 'landed') AND deleted_at IS NULL
		ORDER BY item_id, event`, ids).Scan(&rows).Error; err != nil {
		t.Fatalf("loading origin unit events: %v", err)
	}
	created := make(map[int64]time.Time)
	landed := make(map[int64]time.Time)
	for _, row := range rows {
		switch row.Event {
		case "created":
			if cur, ok := created[row.ItemID]; !ok || row.At.Before(cur) {
				created[row.ItemID] = row.At
			}
		case "landed":
			if cur, ok := landed[row.ItemID]; !ok || row.At.Before(cur) {
				landed[row.ItemID] = row.At
			}
		}
	}
	if !res.Origin.CreatedAt.Equal(created[res.Origin.ID]) || !res.Origin.LandedAt.Equal(landed[res.Origin.ID]) {
		t.Errorf("replay origin baseline events = created %s landed %s, want %s and %s",
			created[res.Origin.ID], landed[res.Origin.ID], res.Origin.CreatedAt, res.Origin.LandedAt)
	}
	for _, bug := range res.BugUnits {
		originCreated, okCreated := created[bug.OriginUnitID]
		originLanded, okLanded := landed[bug.OriginUnitID]
		if !okCreated || !okLanded {
			t.Errorf("origin unit %d for bug %d has created=%t landed=%t, want both", bug.OriginUnitID, bug.ID, okCreated, okLanded)
			continue
		}
		if originCreated.After(bug.CreatedAt) {
			t.Errorf("origin unit %d created_at %s is after bug %d created_at %s",
				bug.OriginUnitID, originCreated, bug.ID, bug.CreatedAt)
		}
		if originLanded.After(bug.CreatedAt) {
			t.Errorf("origin unit %d landed_at %s is after bug %d created_at %s",
				bug.OriginUnitID, originLanded, bug.ID, bug.CreatedAt)
		}
	}
}

func validateReplayStatsVisibility(t *testing.T, db *gorm.DB, res *replayStatsSeedResult) {
	t.Helper()
	if len(res.VisibilityItems) != len(res.Sessions) {
		t.Fatalf("visibility items = %d, want %d", len(res.VisibilityItems), len(res.Sessions))
	}
	sessionNames := make(map[int64]string, len(res.SessionIDs))
	for i, id := range res.SessionIDs {
		sessionNames[id] = res.Sessions[i]
	}
	seenSessions := make(map[int64]bool, len(res.VisibilityItems))
	for _, visibility := range res.VisibilityItems {
		if visibility.ID <= 0 {
			t.Errorf("visibility item %+v has no positive ID", visibility)
		}
		if !visibility.CreatedAt.Before(res.WindowStart) || !visibility.CreatedAt.Before(res.Now.Add(-replayStatsReplayWindow)) {
			t.Errorf("visibility item %d created_at %s is not before both replay windows (%s, %s)",
				visibility.ID, visibility.CreatedAt, res.WindowStart, res.Now.Add(-replayStatsReplayWindow))
		}
		if sessionNames[visibility.SessionID] != visibility.Session {
			t.Errorf("visibility item %d session %d name = %q, want %q",
				visibility.ID, visibility.SessionID, sessionNames[visibility.SessionID], visibility.Session)
		}
		if seenSessions[visibility.SessionID] {
			t.Errorf("session %d has more than one visibility item", visibility.SessionID)
		}
		seenSessions[visibility.SessionID] = true
		var item struct {
			Kind     string `gorm:"column:kind"`
			Owner    int64  `gorm:"column:owner"`
			Assignee int64  `gorm:"column:assignee"`
		}
		if err := db.Raw(`SELECT kind, owner, assignee FROM items WHERE id = ?`, visibility.ID).Scan(&item).Error; err != nil {
			t.Fatalf("loading visibility item %d: %v", visibility.ID, err)
		}
		if item.Kind != "unit" || item.Owner != visibility.SessionID || item.Assignee != visibility.SessionID {
			t.Errorf("visibility item %d = %+v, want open unit owned and assigned to session %d",
				visibility.ID, item, visibility.SessionID)
		}
		var events []struct {
			Event string    `gorm:"column:event"`
			At    time.Time `gorm:"column:at"`
		}
		if err := db.Raw(`SELECT event, at FROM events WHERE item_id = ? AND deleted_at IS NULL ORDER BY position`, visibility.ID).Scan(&events).Error; err != nil {
			t.Fatalf("loading visibility item %d events: %v", visibility.ID, err)
		}
		if len(events) != 1 || events[0].Event != "created" || !events[0].At.Equal(visibility.CreatedAt) {
			t.Errorf("visibility item %d events = %+v, want one created event at %s", visibility.ID, events, visibility.CreatedAt)
		}
	}
	if len(seenSessions) != len(res.SessionIDs) {
		t.Errorf("sessions with visibility items = %d, want %d", len(seenSessions), len(res.SessionIDs))
	}
}

func validateReplayStatsSessionRegistration(t *testing.T, db *gorm.DB, res *replayStatsSeedResult) {
	t.Helper()
	for i, sessionID := range res.SessionIDs {
		var row struct {
			RegisteredAt time.Time `gorm:"column:registered_at"`
		}
		if err := db.Raw(`SELECT registered_at FROM sessions WHERE id = ?`, sessionID).Scan(&row).Error; err != nil {
			t.Fatalf("loading session %d registration: %v", sessionID, err)
		}
		if !row.RegisteredAt.Equal(res.SessionRegisteredAt[i]) {
			t.Errorf("session %d registered_at = %s, result holds %s", sessionID, row.RegisteredAt, res.SessionRegisteredAt[i])
		}
		if row.RegisteredAt.After(res.WindowStart) {
			t.Errorf("session %d registered_at %s is after window start %s", sessionID, row.RegisteredAt, res.WindowStart)
		}
		var earliestEvent struct {
			At time.Time `gorm:"column:at"`
		}
		if err := db.Raw(`SELECT e.at AS at FROM events e JOIN items i ON i.id = e.item_id
			WHERE i.project_id = ? AND (i.owner = ? OR i.assignee = ?) AND e.deleted_at IS NULL
			ORDER BY e.at ASC LIMIT 1`,
			res.ProjectID, sessionID, sessionID).Scan(&earliestEvent).Error; err != nil {
			t.Fatalf("loading earliest seed event for session %d: %v", sessionID, err)
		}
		var earliestReceived struct {
			At time.Time `gorm:"column:received_at"`
		}
		if err := db.Raw(`SELECT received_at FROM telemetry_events WHERE session_id = ?
			ORDER BY received_at ASC LIMIT 1`, sessionID).Scan(&earliestReceived).Error; err != nil {
			t.Fatalf("loading earliest telemetry receive for session %d: %v", sessionID, err)
		}
		if earliestEvent.At.IsZero() || earliestReceived.At.IsZero() {
			t.Errorf("session %d seed bounds = event %s received %s, want both", sessionID, earliestEvent.At, earliestReceived.At)
			continue
		}
		if row.RegisteredAt.After(earliestEvent.At) {
			t.Errorf("session %d registered_at %s is after its earliest seed event %s",
				sessionID, row.RegisteredAt, earliestEvent.At)
		}
		if row.RegisteredAt.After(earliestReceived.At) {
			t.Errorf("session %d registered_at %s is after its earliest telemetry receive %s",
				sessionID, row.RegisteredAt, earliestReceived.At)
		}
	}
}

func validateReplayStatsAgentLinks(t *testing.T, db *gorm.DB, cfg replayStatsSeedConfig) {
	t.Helper()
	var links []struct {
		ID     int64  `gorm:"column:id"`
		ItemID int64  `gorm:"column:item_id"`
		Kind   string `gorm:"column:kind"`
		Ref    string `gorm:"column:ref"`
	}
	if err := db.Raw(`SELECT id, item_id, kind, ref FROM agent_links ORDER BY id`).Scan(&links).Error; err != nil {
		t.Fatalf("loading agent links: %v", err)
	}
	if len(links) != cfg.BugUnits {
		t.Fatalf("agent links = %d, want %d", len(links), cfg.BugUnits)
	}
	for _, link := range links {
		if link.Kind != "agent" || !replayStatsValidAgentRef(link.Kind, link.Ref) {
			t.Errorf("agent link %d = %+v, want kind agent with a valid ref", link.ID, link)
		}
		var events int64
		if err := db.Raw(`SELECT COUNT(*) FROM telemetry_events WHERE agent_id = ? AND attributed = 'link' AND link_id = ?`,
			link.Ref, link.ID).Scan(&events).Error; err != nil {
			t.Fatalf("counting link telemetry events for %q: %v", link.Ref, err)
		}
		if events == 0 {
			t.Errorf("agent link %d ref %q has no attributed telemetry events", link.ID, link.Ref)
		}
		var agents int64
		if err := db.Raw(`SELECT COUNT(*) FROM telemetry_agents WHERE agent_id = ?`, link.Ref).Scan(&agents).Error; err != nil {
			t.Fatalf("counting telemetry agents for %q: %v", link.Ref, err)
		}
		if agents == 0 {
			t.Errorf("agent link %d ref %q has no telemetry_agents row", link.ID, link.Ref)
		}
	}
}

type replayStatsSmallRawEvent struct {
	ID         int64     `gorm:"column:id"`
	RunID      int64     `gorm:"column:run_id"`
	SessionID  int64     `gorm:"column:session_id"`
	Name       string    `gorm:"column:name"`
	Sequence   int64     `gorm:"column:sequence"`
	At         time.Time `gorm:"column:at"`
	ReceivedAt time.Time `gorm:"column:received_at"`
	Attrs      string    `gorm:"column:attrs"`
	AgentID    string    `gorm:"column:agent_id"`
	Attributed string    `gorm:"column:attributed"`
	LinkID     int64     `gorm:"column:link_id"`
}

type replayStatsSmallRawPoint struct {
	ID        int64     `gorm:"column:id"`
	RunID     int64     `gorm:"column:run_id"`
	SessionID int64     `gorm:"column:session_id"`
	Metric    string    `gorm:"column:metric"`
	At        time.Time `gorm:"column:at"`
	Value     float64   `gorm:"column:value"`
	Attrs     string    `gorm:"column:attrs"`
	AttrsHash string    `gorm:"column:attrs_hash"`
}

type replayStatsSmallEventAttrs struct {
	AgentID             string  `json:"agent_id"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	ToolName            string  `json:"tool_name"`
	Success             *bool   `json:"success"`
	DurationMS          float64 `json:"duration_ms"`
	PreTokens           int64   `json:"pre_tokens"`
	PostTokens          int64   `json:"post_tokens"`
}

type replayStatsSmallPointAttrs struct {
	Model string `json:"model"`
	Type  string `json:"type"`
}

type replayStatsSmallTokenCounts struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
}

func (c *replayStatsSmallTokenCounts) add(other replayStatsSmallTokenCounts) {
	c.Input += other.Input
	c.Output += other.Output
	c.CacheRead += other.CacheRead
	c.CacheCreation += other.CacheCreation
}

func (c replayStatsSmallTokenCounts) total() int64 {
	return c.Input + c.Output + c.CacheRead + c.CacheCreation
}

func (c replayStatsSmallTokenCounts) view() replayStatsSmallTokens {
	return replayStatsSmallTokens{
		Input:         c.Input,
		Output:        c.Output,
		CacheRead:     c.CacheRead,
		CacheCreation: c.CacheCreation,
		Sum:           c.total(),
	}
}

type replayStatsSmallTool struct {
	Calls      int64
	Failures   int64
	DurationMS float64
}

type replayStatsSmallSplit struct {
	Tokens   replayStatsSmallTokenCounts
	Requests int64
}

type replayStatsSmallExpectedDay struct {
	FirstAt              time.Time
	LastAt               time.Time
	ActiveSeconds        float64
	ActiveUserSeconds    float64
	ActiveCLISeconds     float64
	ActivePoints         int
	Requests             int64
	Errors               int64
	ToolCalls            int64
	ToolFailures         int64
	Compactions          int64
	CompactionPreTokens  int64
	CompactionPostTokens int64
	Subagents            int64
	SubagentDurationMS   float64
	Tokens               replayStatsSmallTokenCounts
	PointTokens          replayStatsSmallTokenCounts
	Tools                map[string]*replayStatsSmallTool
	Split                map[string]*replayStatsSmallSplit
	Links                map[int64]*replayStatsSmallSplit
	EventNames           map[string]int64
}

func newReplayStatsSmallExpectedDay() *replayStatsSmallExpectedDay {
	return &replayStatsSmallExpectedDay{
		Tools:      make(map[string]*replayStatsSmallTool),
		Split:      make(map[string]*replayStatsSmallSplit),
		Links:      make(map[int64]*replayStatsSmallSplit),
		EventNames: make(map[string]int64),
	}
}

func (d *replayStatsSmallExpectedDay) note(at time.Time) {
	at = at.UTC()
	if d.FirstAt.IsZero() || at.Before(d.FirstAt) {
		d.FirstAt = at
	}
	if d.LastAt.IsZero() || at.After(d.LastAt) {
		d.LastAt = at
	}
}

func (d *replayStatsSmallExpectedDay) tool(name string) *replayStatsSmallTool {
	tool := d.Tools[name]
	if tool == nil {
		tool = &replayStatsSmallTool{}
		d.Tools[name] = tool
	}
	return tool
}

func (d *replayStatsSmallExpectedDay) split(attributed string) *replayStatsSmallSplit {
	entry := d.Split[attributed]
	if entry == nil {
		entry = &replayStatsSmallSplit{}
		d.Split[attributed] = entry
	}
	return entry
}

func (d *replayStatsSmallExpectedDay) link(linkID int64) *replayStatsSmallSplit {
	entry := d.Links[linkID]
	if entry == nil {
		entry = &replayStatsSmallSplit{}
		d.Links[linkID] = entry
	}
	return entry
}

type replayStatsSmallExpectedBucket struct {
	ActiveSeconds float64
	Requests      int64
	Errors        int64
	ToolCalls     int64
	ToolFailures  int64
	Compactions   int64
	Subagents     int64
	Tokens        replayStatsSmallTokenCounts
}

type replayStatsSmallExpectedSession struct {
	Requests     int64
	Tools        map[string]*replayStatsSmallTool
	Total        replayStatsSmallTokenCounts
	Overhead     replayStatsSmallTokenCounts
	Attributed   replayStatsSmallTokenCounts
	Unattributed replayStatsSmallTokenCounts
}

func newReplayStatsSmallExpectedSession() *replayStatsSmallExpectedSession {
	return &replayStatsSmallExpectedSession{Tools: make(map[string]*replayStatsSmallTool)}
}

func (s *replayStatsSmallExpectedSession) tool(name string) *replayStatsSmallTool {
	tool := s.Tools[name]
	if tool == nil {
		tool = &replayStatsSmallTool{}
		s.Tools[name] = tool
	}
	return tool
}

type replayStatsSmallRawExpectation struct {
	linkByRef    map[string]int64
	linkTokens   map[int64]replayStatsSmallTokenCounts
	sessionUsage map[int64]*replayStatsSmallExpectedSession
	days         map[int64]map[string]*replayStatsSmallExpectedDay
	eventCounts  map[int64]map[string]int
	buckets      map[int64]map[int64]*replayStatsSmallExpectedBucket
	runFirst     map[int64]time.Time
	runLast      map[int64]time.Time
}

func (e *replayStatsSmallRawExpectation) day(sessionID int64, day string) *replayStatsSmallExpectedDay {
	byDay := e.days[sessionID]
	if byDay == nil {
		byDay = make(map[string]*replayStatsSmallExpectedDay)
		e.days[sessionID] = byDay
	}
	entry := byDay[day]
	if entry == nil {
		entry = newReplayStatsSmallExpectedDay()
		byDay[day] = entry
	}
	return entry
}

func (e *replayStatsSmallRawExpectation) bucket(sessionID, index int64) *replayStatsSmallExpectedBucket {
	byIndex := e.buckets[sessionID]
	if byIndex == nil {
		byIndex = make(map[int64]*replayStatsSmallExpectedBucket)
		e.buckets[sessionID] = byIndex
	}
	entry := byIndex[index]
	if entry == nil {
		entry = &replayStatsSmallExpectedBucket{}
		byIndex[index] = entry
	}
	return entry
}

func (e *replayStatsSmallRawExpectation) noteRun(sessionID int64, at time.Time) {
	at = at.UTC()
	first, ok := e.runFirst[sessionID]
	if !ok || at.Before(first) {
		e.runFirst[sessionID] = at
	}
	last, ok := e.runLast[sessionID]
	if !ok || at.After(last) {
		e.runLast[sessionID] = at
	}
}

func analyzeReplayStatsRawTelemetry(t *testing.T, db *gorm.DB, res *replayStatsSeedResult, cfg replayStatsSeedConfig) *replayStatsSmallRawExpectation {
	t.Helper()
	raw := &replayStatsSmallRawExpectation{
		linkByRef:    make(map[string]int64),
		linkTokens:   make(map[int64]replayStatsSmallTokenCounts),
		sessionUsage: make(map[int64]*replayStatsSmallExpectedSession),
		days:         make(map[int64]map[string]*replayStatsSmallExpectedDay),
		eventCounts:  make(map[int64]map[string]int),
		buckets:      make(map[int64]map[int64]*replayStatsSmallExpectedBucket),
		runFirst:     make(map[int64]time.Time),
		runLast:      make(map[int64]time.Time),
	}
	var links []struct {
		ID     int64  `gorm:"column:id"`
		ItemID int64  `gorm:"column:item_id"`
		Kind   string `gorm:"column:kind"`
		Ref    string `gorm:"column:ref"`
	}
	if err := db.Raw(`SELECT id, item_id, kind, ref FROM agent_links ORDER BY id`).Scan(&links).Error; err != nil {
		t.Fatalf("loading seeded agent links: %v", err)
	}
	if len(links) != cfg.BugUnits {
		t.Fatalf("agent_links = %d, want %d", len(links), cfg.BugUnits)
	}
	for _, link := range links {
		if link.Kind != "agent" || link.Ref == "" || link.ItemID == 0 {
			t.Fatalf("agent link = %+v, want an agent link with an item and ref", link)
		}
		if !replayStatsValidAgentRef(link.Kind, link.Ref) {
			t.Errorf("agent link %d ref %q is not a valid agent ref", link.ID, link.Ref)
		}
		if _, exists := raw.linkByRef[link.Ref]; exists {
			t.Fatalf("duplicate agent link ref %q", link.Ref)
		}
		raw.linkByRef[link.Ref] = link.ID
	}

	var runs []struct {
		ID        int64 `gorm:"column:id"`
		SessionID int64 `gorm:"column:session_id"`
	}
	if err := db.Raw(`SELECT id, session_id FROM telemetry_runs ORDER BY id`).Scan(&runs).Error; err != nil {
		t.Fatalf("loading telemetry runs: %v", err)
	}
	runSession := make(map[int64]int64, len(runs))
	sessionRun := make(map[int64]int64, len(runs))
	for _, run := range runs {
		if _, exists := sessionRun[run.SessionID]; exists {
			t.Fatalf("session %d has more than one telemetry run", run.SessionID)
		}
		runSession[run.ID] = run.SessionID
		sessionRun[run.SessionID] = run.ID
	}

	var events []replayStatsSmallRawEvent
	if err := db.Raw(`SELECT id, run_id, session_id, name, sequence, at, received_at, attrs, agent_id, attributed, link_id
		FROM telemetry_events ORDER BY id`).Scan(&events).Error; err != nil {
		t.Fatalf("loading raw telemetry events: %v", err)
	}
	var points []replayStatsSmallRawPoint
	if err := db.Raw(`SELECT id, run_id, session_id, metric, at, value, attrs, attrs_hash
		FROM telemetry_points ORDER BY id`).Scan(&points).Error; err != nil {
		t.Fatalf("loading raw telemetry points: %v", err)
	}
	if len(events) != res.TelemetryRows {
		t.Fatalf("raw telemetry events = %d, want %d", len(events), res.TelemetryRows)
	}
	if len(points) != res.PointRows {
		t.Fatalf("raw telemetry points = %d, want %d", len(points), res.PointRows)
	}

	rangeStart := res.Now.Add(-replayStatsSmallRetention).UTC()
	rangeEnd := res.Now.UTC()
	bucketWidth := time.Duration(replayStatsSmallBucketSeconds) * time.Second
	nextSequence := make(map[int64]int64, len(res.SessionIDs))
	activeAttrs := make(map[string]bool)
	linkEvents := make(map[int64]bool, len(links))
	eventAgents := make(map[int64]map[string]bool, len(runs))

	for _, event := range events {
		if runSession[event.RunID] != event.SessionID || sessionRun[event.SessionID] != event.RunID {
			t.Fatalf("telemetry event %d run %d does not belong to session %d", event.ID, event.RunID, event.SessionID)
		}
		if !event.ReceivedAt.Equal(event.At) {
			t.Fatalf("telemetry event %d received_at %s differs from at %s", event.ID, event.ReceivedAt, event.At)
		}
		if !event.At.Before(res.Now) {
			t.Errorf("telemetry event %d at %s is not before seed now %s", event.ID, event.At, res.Now)
		}
		nextSequence[event.SessionID]++
		if event.Sequence != nextSequence[event.SessionID] {
			t.Fatalf("telemetry event %d sequence = %d, want %d", event.ID, event.Sequence, nextSequence[event.SessionID])
		}
		var attrs replayStatsSmallEventAttrs
		if err := json.Unmarshal([]byte(event.Attrs), &attrs); err != nil {
			t.Fatalf("decoding attrs of telemetry event %d (%s): %v", event.ID, event.Name, err)
		}
		dayKey := event.At.In(time.Local).Format("2006-01-02")
		day := raw.day(event.SessionID, dayKey)
		day.note(event.At)
		day.EventNames[event.Name]++
		raw.noteRun(event.SessionID, event.At)
		if event.AgentID != "" {
			if eventAgents[event.RunID] == nil {
				eventAgents[event.RunID] = make(map[string]bool)
			}
			eventAgents[event.RunID][event.AgentID] = true
		}
		if raw.eventCounts[event.SessionID] == nil {
			raw.eventCounts[event.SessionID] = make(map[string]int)
		}
		raw.eventCounts[event.SessionID][dayKey]++
		session := raw.sessionUsage[event.SessionID]
		if session == nil {
			session = newReplayStatsSmallExpectedSession()
			raw.sessionUsage[event.SessionID] = session
		}
		inRange := !event.At.Before(rangeStart) && event.At.Before(rangeEnd)
		var bucket *replayStatsSmallExpectedBucket
		if inRange {
			index := int64(event.At.Sub(rangeStart) / bucketWidth)
			bucket = raw.bucket(event.SessionID, index)
		}

		switch event.Name {
		case "api_request":
			tokens := replayStatsSmallTokenCounts{
				Input:         attrs.InputTokens,
				Output:        attrs.OutputTokens,
				CacheRead:     attrs.CacheReadTokens,
				CacheCreation: attrs.CacheCreationTokens,
			}
			if tokens.total() <= 0 {
				t.Fatalf("api_request event %d has non-positive tokens %+v", event.ID, tokens)
			}
			category, linkID := replayStatsSmallAttribution(t, event, attrs, raw.linkByRef)
			day.Requests++
			day.Tokens.add(tokens)
			split := day.split(category)
			split.Requests++
			split.Tokens.add(tokens)
			session.Requests++
			session.Total.add(tokens)
			switch category {
			case "overhead":
				session.Overhead.add(tokens)
			case "link":
				session.Attributed.add(tokens)
			case "unattributed":
				session.Unattributed.add(tokens)
			}
			if linkID != 0 {
				link := day.link(linkID)
				link.Requests++
				link.Tokens.add(tokens)
				value := raw.linkTokens[linkID]
				value.add(tokens)
				raw.linkTokens[linkID] = value
				linkEvents[linkID] = true
			}
			if bucket != nil {
				bucket.Requests++
				bucket.Tokens.add(tokens)
			}
		case "tool_result":
			if attrs.ToolName == "" || attrs.Success == nil {
				t.Fatalf("tool_result event %d attrs = %s, want tool_name and success", event.ID, event.Attrs)
			}
			day.ToolCalls++
			if !*attrs.Success {
				day.ToolFailures++
			}
			tool := day.tool(attrs.ToolName)
			tool.Calls++
			if !*attrs.Success {
				tool.Failures++
			}
			tool.DurationMS += attrs.DurationMS
			st := session.tool(attrs.ToolName)
			st.Calls++
			if !*attrs.Success {
				st.Failures++
			}
			if bucket != nil {
				bucket.ToolCalls++
				if !*attrs.Success {
					bucket.ToolFailures++
				}
			}
		case "api_error":
			day.Errors++
			if bucket != nil {
				bucket.Errors++
			}
		case "compaction":
			day.Compactions++
			day.CompactionPreTokens += attrs.PreTokens
			day.CompactionPostTokens += attrs.PostTokens
			if bucket != nil {
				bucket.Compactions++
			}
		case "subagent_completed":
			day.Subagents++
			day.SubagentDurationMS += attrs.DurationMS
			if bucket != nil {
				bucket.Subagents++
			}
		default:
			t.Fatalf("unexpected telemetry event name %q", event.Name)
		}
	}

	for _, point := range points {
		if runSession[point.RunID] != point.SessionID || sessionRun[point.SessionID] != point.RunID {
			t.Fatalf("telemetry point %d run %d does not belong to session %d", point.ID, point.RunID, point.SessionID)
		}
		if !point.At.Before(res.Now) {
			t.Errorf("telemetry point %d at %s is not before seed now %s", point.ID, point.At, res.Now)
		}
		if point.AttrsHash != seedAttrsHash(point.Attrs) {
			t.Fatalf("telemetry point %d attrs_hash = %q, want %q", point.ID, point.AttrsHash, seedAttrsHash(point.Attrs))
		}
		var attrs replayStatsSmallPointAttrs
		if err := json.Unmarshal([]byte(point.Attrs), &attrs); err != nil {
			t.Fatalf("decoding attrs of telemetry point %d (%s): %v", point.ID, point.Metric, err)
		}
		dayKey := point.At.In(time.Local).Format("2006-01-02")
		day := raw.day(point.SessionID, dayKey)
		day.note(point.At)
		raw.noteRun(point.SessionID, point.At)
		inRange := !point.At.Before(rangeStart) && point.At.Before(rangeEnd)
		var bucket *replayStatsSmallExpectedBucket
		if inRange {
			index := int64(point.At.Sub(rangeStart) / bucketWidth)
			bucket = raw.bucket(point.SessionID, index)
		}
		switch point.Metric {
		case "claude_code.active_time.total":
			if point.Value <= 0 {
				t.Fatalf("active_time point %d has non-positive value %v", point.ID, point.Value)
			}
			day.ActivePoints++
			day.ActiveSeconds += point.Value
			switch attrs.Type {
			case "user":
				day.ActiveUserSeconds += point.Value
				activeAttrs["user"] = true
			case "cli":
				day.ActiveCLISeconds += point.Value
				activeAttrs["cli"] = true
			default:
				t.Fatalf("active_time point %d attrs = %s, want type user or cli", point.ID, point.Attrs)
			}
			if bucket != nil {
				bucket.ActiveSeconds += point.Value
			}
		case "claude_code.token.usage":
			if attrs.Model != replayStatsModel {
				t.Fatalf("token usage point %d model = %q, want %q", point.ID, attrs.Model, replayStatsModel)
			}
			if point.Value <= 0 {
				t.Fatalf("token usage point %d has non-positive value %v", point.ID, point.Value)
			}
			switch attrs.Type {
			case "input":
				day.PointTokens.Input += int64(point.Value)
			case "output":
				day.PointTokens.Output += int64(point.Value)
			case "cache_read":
				day.PointTokens.CacheRead += int64(point.Value)
			case "cache_creation":
				day.PointTokens.CacheCreation += int64(point.Value)
			default:
				t.Fatalf("token usage point %d attrs = %s, want a known type", point.ID, point.Attrs)
			}
		default:
			t.Fatalf("unexpected telemetry metric %q", point.Metric)
		}
	}

	sessionIndex := make(map[int64]int, len(res.SessionIDs))
	for i, id := range res.SessionIDs {
		sessionIndex[id] = i
	}
	activeByDay := make(map[string]int, len(res.Days))
	for _, day := range res.Days {
		activeByDay[day.Day] = day.ActivePoints
	}
	for _, kind := range []string{"user", "cli"} {
		if !activeAttrs[kind] {
			t.Errorf("telemetry_points has no claude_code.active_time.total rows with type %q", kind)
		}
	}
	var agentRows []struct {
		RunID   int64  `gorm:"column:run_id"`
		AgentID string `gorm:"column:agent_id"`
	}
	if err := db.Raw(`SELECT run_id, agent_id FROM telemetry_agents ORDER BY run_id, agent_id`).Scan(&agentRows).Error; err != nil {
		t.Fatalf("loading telemetry agents: %v", err)
	}
	agentByRun := make(map[int64]map[string]bool, len(runs))
	for _, row := range agentRows {
		if !replayStatsValidAgentRef("agent", row.AgentID) {
			t.Errorf("telemetry_agents run %d agent_id %q is not a valid agent ref", row.RunID, row.AgentID)
		}
		if agentByRun[row.RunID] == nil {
			agentByRun[row.RunID] = make(map[string]bool)
		}
		agentByRun[row.RunID][row.AgentID] = true
	}
	for runID, agents := range eventAgents {
		for agentID := range agents {
			if !agentByRun[runID][agentID] {
				t.Errorf("telemetry_agents run %d is missing event agent_id %q", runID, agentID)
			}
		}
	}
	for runID, agents := range agentByRun {
		for agentID := range agents {
			if !eventAgents[runID][agentID] {
				t.Errorf("telemetry_agents run %d agent_id %q has no telemetry event", runID, agentID)
			}
		}
	}
	for _, link := range links {
		if !linkEvents[link.ID] {
			t.Errorf("agent link %d ref %q has no attributed telemetry event", link.ID, link.Ref)
		}
		foundEvent := false
		for runID, agents := range eventAgents {
			if agents[link.Ref] && agentByRun[runID][link.Ref] {
				foundEvent = true
				break
			}
		}
		if !foundEvent {
			t.Errorf("agent link %d ref %q does not correspond to a telemetry event and agent row", link.ID, link.Ref)
		}
	}
	nowLocalDay := res.Now.In(time.Local).Format("2006-01-02")
	for _, day := range res.Days {
		if day.Day >= nowLocalDay {
			continue
		}
		if activeByDay[day.Day] <= 0 {
			t.Errorf("expected active points for full day %s = %d, want positive", day.Day, activeByDay[day.Day])
		}
		if day.End.Sub(day.Start) == 24*time.Hour && activeByDay[day.Day] != 24 {
			t.Errorf("expected active points for full 24h day %s = %d, want 24", day.Day, activeByDay[day.Day])
		}
	}
	for _, sessionID := range res.SessionIDs {
		idx := sessionIndex[sessionID]
		for dayIdx, day := range res.Days {
			want := seedEventCount(cfg, idx, dayIdx)
			if got := raw.eventCounts[sessionID][day.Day]; got != want {
				t.Errorf("telemetry events for session %d on %s = %d, want %d", sessionID, day.Day, got, want)
			}
			if want == 0 {
				continue
			}
			entry := raw.day(sessionID, day.Day)
			wantKind := func(residue int) int64 {
				if want <= residue {
					return 0
				}
				return int64((want - residue + 4) / 5)
			}
			if entry.Requests != wantKind(0) || entry.ToolCalls != wantKind(1) ||
				entry.Errors != wantKind(2) || entry.Compactions != wantKind(3) ||
				entry.Subagents != wantKind(4) {
				t.Errorf("telemetry event kinds for session %d on %s = requests %d tools %d errors %d compactions %d subagents %d, want %d %d %d %d %d",
					sessionID, day.Day, entry.Requests, entry.ToolCalls, entry.Errors, entry.Compactions, entry.Subagents,
					wantKind(0), wantKind(1), wantKind(2), wantKind(3), wantKind(4))
			}
			if entry.ActivePoints != activeByDay[day.Day] {
				t.Errorf("active points for session %d on %s = %d, want %d",
					sessionID, day.Day, entry.ActivePoints, activeByDay[day.Day])
			}
			if day.Day < nowLocalDay && entry.ActiveSeconds <= 0 {
				t.Errorf("active seconds for session %d on full day %s = %v, want positive",
					sessionID, day.Day, entry.ActiveSeconds)
			}
			if entry.Tokens != entry.PointTokens {
				t.Errorf("token points for session %d on %s = %+v, want event tokens %+v",
					sessionID, day.Day, entry.PointTokens, entry.Tokens)
			}
		}
	}
	return raw
}

func replayStatsSmallAttribution(t *testing.T, event replayStatsSmallRawEvent, attrs replayStatsSmallEventAttrs, links map[string]int64) (string, int64) {
	t.Helper()
	if event.AgentID != attrs.AgentID {
		t.Fatalf("api_request event %d agent_id column %q differs from attrs %q", event.ID, event.AgentID, attrs.AgentID)
	}
	agent := attrs.AgentID
	switch {
	case agent == "":
		if event.Attributed != "overhead" || event.LinkID != 0 {
			t.Fatalf("overhead api_request event %d attributed=%q link_id=%d", event.ID, event.Attributed, event.LinkID)
		}
		return "overhead", 0
	case strings.HasPrefix(agent, "areplay-"):
		linkID, ok := links[agent]
		if !ok {
			t.Fatalf("api_request event %d names unknown link ref %q", event.ID, agent)
		}
		if event.Attributed != "link" || event.LinkID != linkID {
			t.Fatalf("link api_request event %d attributed=%q link_id=%d, want link %d",
				event.ID, event.Attributed, event.LinkID, linkID)
		}
		return "link", linkID
	case strings.HasPrefix(agent, "aunlinked-"):
		if event.Attributed != "unattributed" || event.LinkID != 0 {
			t.Fatalf("unattributed api_request event %d attributed=%q link_id=%d", event.ID, event.Attributed, event.LinkID)
		}
		return "unattributed", 0
	default:
		t.Fatalf("api_request event %d has unexpected agent_id %q", event.ID, agent)
		return "", 0
	}
}

func validateReplayStatsDailyTables(t *testing.T, db *gorm.DB, res *replayStatsSeedResult, raw *replayStatsSmallRawExpectation) {
	t.Helper()
	var dailyRows []struct {
		SessionID            int64     `gorm:"column:session_id"`
		Day                  string    `gorm:"column:day"`
		FirstAt              time.Time `gorm:"column:first_at"`
		LastAt               time.Time `gorm:"column:last_at"`
		ActiveUserSeconds    float64   `gorm:"column:active_user_seconds"`
		ActiveCLISeconds     float64   `gorm:"column:active_cli_seconds"`
		APIRequests          int64     `gorm:"column:api_requests"`
		APIErrors            int64     `gorm:"column:api_errors"`
		ToolCalls            int64     `gorm:"column:tool_calls"`
		ToolFailures         int64     `gorm:"column:tool_failures"`
		Compactions          int64     `gorm:"column:compactions"`
		CompactionPreTokens  int64     `gorm:"column:compaction_pre_tokens"`
		CompactionPostTokens int64     `gorm:"column:compaction_post_tokens"`
		Subagents            int64     `gorm:"column:subagents"`
		SubagentDurationMS   float64   `gorm:"column:subagent_duration_ms"`
	}
	if err := db.Raw(`SELECT session_id, day, first_at, last_at, active_user_seconds, active_cli_seconds,
		api_requests, api_errors, tool_calls, tool_failures, compactions, compaction_pre_tokens,
		compaction_post_tokens, subagents, subagent_duration_ms
		FROM telemetry_daily ORDER BY session_id, day`).Scan(&dailyRows).Error; err != nil {
		t.Fatalf("loading telemetry_daily: %v", err)
	}
	want := 0
	for _, days := range raw.days {
		want += len(days)
	}
	if len(dailyRows) != want {
		t.Fatalf("telemetry_daily rows = %d, want %d", len(dailyRows), want)
	}
	nowLocalDay := res.Now.In(time.Local).Format("2006-01-02")
	for _, row := range dailyRows {
		want := raw.days[row.SessionID][row.Day]
		if want == nil {
			t.Errorf("unexpected telemetry_daily row for session %d on %s", row.SessionID, row.Day)
			continue
		}
		if !row.FirstAt.Equal(want.FirstAt) || !row.LastAt.Equal(want.LastAt) {
			t.Errorf("telemetry_daily session %d %s first/last = %s/%s, want %s/%s",
				row.SessionID, row.Day, row.FirstAt, row.LastAt, want.FirstAt, want.LastAt)
		}
		if row.ActiveUserSeconds != want.ActiveUserSeconds || row.ActiveCLISeconds != want.ActiveCLISeconds ||
			row.ActiveUserSeconds+row.ActiveCLISeconds != want.ActiveSeconds {
			t.Errorf("telemetry_daily session %d %s active = %v+%v, want %v+%v",
				row.SessionID, row.Day, row.ActiveUserSeconds, row.ActiveCLISeconds,
				want.ActiveUserSeconds, want.ActiveCLISeconds)
		}
		if row.Day < nowLocalDay && row.ActiveUserSeconds+row.ActiveCLISeconds <= 0 {
			t.Errorf("telemetry_daily session %d on full day %s active seconds = %v, want positive",
				row.SessionID, row.Day, row.ActiveUserSeconds+row.ActiveCLISeconds)
		}
		if row.APIRequests != want.Requests || row.APIErrors != want.Errors ||
			row.ToolCalls != want.ToolCalls || row.ToolFailures != want.ToolFailures ||
			row.Compactions != want.Compactions || row.Subagents != want.Subagents ||
			row.CompactionPreTokens != want.CompactionPreTokens ||
			row.CompactionPostTokens != want.CompactionPostTokens ||
			row.SubagentDurationMS != want.SubagentDurationMS {
			t.Errorf("telemetry_daily session %d %s counts = %+v, want %+v", row.SessionID, row.Day, row, want)
		}
		if row.APIRequests <= 0 || row.APIErrors <= 0 || row.ToolCalls <= row.ToolFailures || row.ToolFailures <= 0 ||
			row.Compactions <= 0 || row.CompactionPreTokens <= 0 || row.CompactionPostTokens <= 0 ||
			row.Subagents <= 0 || row.SubagentDurationMS <= 0 {
			t.Errorf("telemetry_daily session %d %s lacks seeded coverage: %+v", row.SessionID, row.Day, row)
		}
	}

	var tokenRows []struct {
		SessionID int64  `gorm:"column:session_id"`
		Day       string `gorm:"column:day"`
		Model     string `gorm:"column:model"`
		Type      string `gorm:"column:type"`
		Tokens    int64  `gorm:"column:tokens"`
	}
	if err := db.Raw(`SELECT session_id, day, model, "type", tokens FROM telemetry_daily_tokens
		ORDER BY session_id, day, model, "type"`).Scan(&tokenRows).Error; err != nil {
		t.Fatalf("loading telemetry_daily_tokens: %v", err)
	}
	wantTokens := make(map[string]int64)
	for _, sessionID := range res.SessionIDs {
		for _, day := range res.Days {
			entry := raw.days[sessionID][day.Day]
			for _, pair := range []struct {
				name  string
				value int64
			}{
				{"input", entry.Tokens.Input},
				{"output", entry.Tokens.Output},
				{"cache_read", entry.Tokens.CacheRead},
				{"cache_creation", entry.Tokens.CacheCreation},
			} {
				if pair.value != 0 {
					wantTokens[fmt.Sprintf("%d|%s|%s", sessionID, day.Day, pair.name)] = pair.value
				}
			}
		}
	}
	gotTokens := make(map[string]int64, len(tokenRows))
	for _, row := range tokenRows {
		if row.Model != replayStatsModel {
			t.Errorf("telemetry_daily_tokens model = %q, want %q", row.Model, replayStatsModel)
		}
		key := fmt.Sprintf("%d|%s|%s", row.SessionID, row.Day, row.Type)
		if _, exists := gotTokens[key]; exists {
			t.Errorf("duplicate telemetry_daily_tokens row for %s", key)
		}
		gotTokens[key] = row.Tokens
	}
	if !reflect.DeepEqual(gotTokens, wantTokens) {
		t.Errorf("telemetry_daily_tokens = %v, want %v", gotTokens, wantTokens)
	}

	var toolRows []struct {
		SessionID  int64   `gorm:"column:session_id"`
		Day        string  `gorm:"column:day"`
		ToolName   string  `gorm:"column:tool_name"`
		Calls      int64   `gorm:"column:calls"`
		Failures   int64   `gorm:"column:failures"`
		DurationMS float64 `gorm:"column:duration_ms"`
	}
	if err := db.Raw(`SELECT session_id, day, tool_name, calls, failures, duration_ms
		FROM telemetry_daily_tools ORDER BY session_id, day, tool_name`).Scan(&toolRows).Error; err != nil {
		t.Fatalf("loading telemetry_daily_tools: %v", err)
	}
	wantTools := make(map[string]replayStatsSmallTool)
	for _, sessionID := range res.SessionIDs {
		for _, day := range res.Days {
			for name, tool := range raw.days[sessionID][day.Day].Tools {
				wantTools[fmt.Sprintf("%d|%s|%s", sessionID, day.Day, name)] = *tool
			}
		}
	}
	gotTools := make(map[string]replayStatsSmallTool, len(toolRows))
	var toolCalls, toolFailures int64
	for _, row := range toolRows {
		gotTools[fmt.Sprintf("%d|%s|%s", row.SessionID, row.Day, row.ToolName)] = replayStatsSmallTool{
			Calls: row.Calls, Failures: row.Failures, DurationMS: row.DurationMS,
		}
		toolCalls += row.Calls
		toolFailures += row.Failures
	}
	if !reflect.DeepEqual(gotTools, wantTools) {
		t.Errorf("telemetry_daily_tools = %+v, want %+v", gotTools, wantTools)
	}
	if toolCalls <= toolFailures || toolFailures <= 0 {
		t.Errorf("telemetry_daily_tools calls=%d failures=%d, want successes and failures", toolCalls, toolFailures)
	}

	validateReplayStatsSplitTables(t, db, res, raw)
}

func validateReplayStatsSplitTables(t *testing.T, db *gorm.DB, res *replayStatsSeedResult, raw *replayStatsSmallRawExpectation) {
	t.Helper()
	type tokenRowAmount struct {
		tokens   int64
		requests int64
	}
	type expectedTokenRow struct {
		name     string
		tokens   int64
		requests int64
	}
	expectedRows := func(requests int64, tokens replayStatsSmallTokenCounts) []expectedTokenRow {
		rows := []expectedTokenRow{{"input", tokens.Input, requests}}
		for _, tokenType := range []struct {
			name  string
			value int64
		}{
			{"output", tokens.Output},
			{"cache_read", tokens.CacheRead},
			{"cache_creation", tokens.CacheCreation},
		} {
			if tokenType.value != 0 {
				rows = append(rows, expectedTokenRow{tokenType.name, tokenType.value, 0})
			}
		}
		return rows
	}

	type splitKey struct {
		SessionID  int64
		Day        string
		Attributed string
		Type       string
	}
	type splitRow struct {
		SessionID  int64  `gorm:"column:session_id"`
		Day        string `gorm:"column:day"`
		Attributed string `gorm:"column:attributed"`
		Type       string `gorm:"column:type"`
		Tokens     int64  `gorm:"column:tokens"`
		Requests   int64  `gorm:"column:requests"`
	}
	var rows []splitRow
	if err := db.Raw(`SELECT session_id, day, attributed, "type", tokens, requests
		FROM telemetry_daily_split ORDER BY session_id, day, attributed, "type"`).Scan(&rows).Error; err != nil {
		t.Fatalf("loading telemetry_daily_split: %v", err)
	}
	want := make(map[splitKey]tokenRowAmount)
	for _, sessionID := range res.SessionIDs {
		for _, day := range res.Days {
			for attributed, split := range raw.days[sessionID][day.Day].Split {
				if split.Requests == 0 {
					continue
				}
				for _, row := range expectedRows(split.Requests, split.Tokens) {
					want[splitKey{sessionID, day.Day, attributed, row.name}] = tokenRowAmount{row.tokens, row.requests}
				}
			}
		}
	}
	got := make(map[splitKey]tokenRowAmount, len(rows))
	for _, row := range rows {
		key := splitKey{row.SessionID, row.Day, row.Attributed, row.Type}
		got[key] = tokenRowAmount{row.Tokens, row.Requests}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("telemetry_daily_split = %+v, want %+v", got, want)
	}

	type linkKey struct {
		LinkID    int64
		SessionID int64
		Day       string
		Type      string
	}
	type linkRow struct {
		LinkID    int64  `gorm:"column:link_id"`
		SessionID int64  `gorm:"column:session_id"`
		Day       string `gorm:"column:day"`
		Type      string `gorm:"column:type"`
		Tokens    int64  `gorm:"column:tokens"`
		Requests  int64  `gorm:"column:requests"`
	}
	var linkRows []linkRow
	if err := db.Raw(`SELECT link_id, session_id, day, "type", tokens, requests
		FROM telemetry_link_tokens ORDER BY link_id, session_id, day, "type"`).Scan(&linkRows).Error; err != nil {
		t.Fatalf("loading telemetry_link_tokens: %v", err)
	}
	wantLinks := make(map[linkKey]tokenRowAmount)
	for _, sessionID := range res.SessionIDs {
		for _, day := range res.Days {
			for linkID, link := range raw.days[sessionID][day.Day].Links {
				if link.Requests == 0 {
					continue
				}
				for _, row := range expectedRows(link.Requests, link.Tokens) {
					wantLinks[linkKey{linkID, sessionID, day.Day, row.name}] = tokenRowAmount{row.tokens, row.requests}
				}
			}
		}
	}
	gotLinks := make(map[linkKey]tokenRowAmount, len(linkRows))
	for _, row := range linkRows {
		key := linkKey{row.LinkID, row.SessionID, row.Day, row.Type}
		gotLinks[key] = tokenRowAmount{row.Tokens, row.Requests}
	}
	if !reflect.DeepEqual(gotLinks, wantLinks) {
		t.Errorf("telemetry_link_tokens = %+v, want %+v", gotLinks, wantLinks)
	}
}

func validateReplayStatsRuns(t *testing.T, db *gorm.DB, res *replayStatsSeedResult, raw *replayStatsSmallRawExpectation) {
	t.Helper()
	var runs []struct {
		ID              int64     `gorm:"column:id"`
		SessionID       int64     `gorm:"column:session_id"`
		FirstReceivedAt time.Time `gorm:"column:first_received_at"`
		LastReceivedAt  time.Time `gorm:"column:last_received_at"`
	}
	if err := db.Raw(`SELECT id, session_id, first_received_at, last_received_at
		FROM telemetry_runs ORDER BY id`).Scan(&runs).Error; err != nil {
		t.Fatalf("loading telemetry_runs: %v", err)
	}
	if len(runs) != len(res.SessionIDs) {
		t.Fatalf("telemetry_runs = %d, want %d", len(runs), len(res.SessionIDs))
	}
	lastBySession := make(map[int64]time.Time, len(runs))
	for _, run := range runs {
		if !run.FirstReceivedAt.Equal(raw.runFirst[run.SessionID]) || !run.LastReceivedAt.Equal(raw.runLast[run.SessionID]) {
			t.Errorf("run %d session %d first/last = %s/%s, want %s/%s",
				run.ID, run.SessionID, run.FirstReceivedAt, run.LastReceivedAt,
				raw.runFirst[run.SessionID], raw.runLast[run.SessionID])
		}
		lastBySession[run.SessionID] = run.LastReceivedAt
	}
	var sessions []struct {
		SessionID      int64     `gorm:"column:session_id"`
		LastReceivedAt time.Time `gorm:"column:last_received_at"`
	}
	if err := db.Raw(`SELECT session_id, last_received_at FROM telemetry_sessions ORDER BY session_id`).Scan(&sessions).Error; err != nil {
		t.Fatalf("loading telemetry_sessions: %v", err)
	}
	if len(sessions) != len(res.SessionIDs) {
		t.Fatalf("telemetry_sessions = %d, want %d", len(sessions), len(res.SessionIDs))
	}
	for _, row := range sessions {
		if !row.LastReceivedAt.Equal(lastBySession[row.SessionID]) {
			t.Errorf("telemetry_sessions session %d last_received_at = %s, want %s",
				row.SessionID, row.LastReceivedAt, lastBySession[row.SessionID])
		}
	}
}

func validateReplayStatsSmallCoverage(t *testing.T, db *gorm.DB, raw *replayStatsSmallRawExpectation, res *replayStatsSeedResult, cfg replayStatsSeedConfig) {
	t.Helper()
	eventNames := []string{"api_request", "tool_result", "api_error", "compaction", "subagent_completed"}
	var nameRows []struct {
		Name  string `gorm:"column:name"`
		Count int64  `gorm:"column:count"`
	}
	if err := db.Raw(`SELECT name, COUNT(*) AS count FROM telemetry_events GROUP BY name`).Scan(&nameRows).Error; err != nil {
		t.Fatalf("counting telemetry event names: %v", err)
	}
	dbNames := make(map[string]int64, len(nameRows))
	for _, row := range nameRows {
		dbNames[row.Name] = row.Count
	}
	for _, name := range eventNames {
		if dbNames[name] <= 0 {
			t.Errorf("telemetry_events name %q count = %d, want positive", name, dbNames[name])
		}
	}
	for _, sessionID := range res.SessionIDs {
		categoryRequests := map[string]int64{}
		for _, day := range res.Days {
			entry := raw.days[sessionID][day.Day]
			if entry == nil {
				t.Fatalf("no raw expectation for session %d on %s", sessionID, day.Day)
			}
			for _, name := range eventNames {
				if entry.EventNames[name] <= 0 {
					t.Errorf("session %d on %s has %d %s events, want positive", sessionID, day.Day, entry.EventNames[name], name)
				}
			}
			if entry.ToolCalls <= entry.ToolFailures || entry.ToolFailures <= 0 {
				t.Errorf("session %d on %s tool calls=%d failures=%d, want success and failure",
					sessionID, day.Day, entry.ToolCalls, entry.ToolFailures)
			}
			if entry.Errors <= 0 || entry.Compactions <= 0 || entry.CompactionPreTokens <= 0 ||
				entry.CompactionPostTokens <= 0 || entry.Subagents <= 0 || entry.SubagentDurationMS <= 0 ||
				entry.Tokens.total() <= 0 {
				t.Errorf("session %d on %s raw daily coverage = %+v, want all event branches populated", sessionID, day.Day, entry)
			}
			for category, split := range entry.Split {
				categoryRequests[category] += split.Requests
			}
		}
		for _, category := range []string{"link", "overhead", "unattributed"} {
			if categoryRequests[category] <= 0 {
				t.Errorf("session %d has %d %s requests, want positive", sessionID, categoryRequests[category], category)
			}
		}
	}
	var linkSums []struct {
		LinkID int64 `gorm:"column:link_id"`
		Tokens int64 `gorm:"column:tokens"`
	}
	if err := db.Raw(`SELECT link_id, COALESCE(SUM(tokens), 0) AS tokens FROM telemetry_link_tokens GROUP BY link_id`).Scan(&linkSums).Error; err != nil {
		t.Fatalf("summing telemetry link tokens: %v", err)
	}
	linkTokens := make(map[int64]int64, len(linkSums))
	for _, row := range linkSums {
		linkTokens[row.LinkID] = row.Tokens
	}
	for _, bug := range res.BugUnits {
		if bug.LinkID <= 0 {
			t.Errorf("bug unit %d has no agent link", bug.ID)
			continue
		}
		if raw.linkTokens[bug.LinkID].total() <= 0 || linkTokens[bug.LinkID] <= 0 {
			t.Errorf("bug unit %d link %d (%s) tokens = raw %d table %d, want positive",
				bug.ID, bug.LinkID, bug.LinkRef, raw.linkTokens[bug.LinkID].total(), linkTokens[bug.LinkID])
		}
	}
	if cfg.BugUnits >= 2*cfg.Sessions {
		var ownerLinks []struct {
			Owner int64 `gorm:"column:owner"`
			Count int64 `gorm:"column:count"`
		}
		if err := db.Raw(`SELECT i.owner AS owner, COUNT(*) AS count
			FROM items i JOIN agent_links l ON l.item_id = i.id AND l.kind = 'agent'
			WHERE i.id IN ? GROUP BY i.owner ORDER BY i.owner`,
			replayStatsBugIDs(res)).Scan(&ownerLinks).Error; err != nil {
			t.Fatalf("counting agent links per session: %v", err)
		}
		owners := make(map[int64]int64, len(ownerLinks))
		for _, row := range ownerLinks {
			owners[row.Owner] = row.Count
		}
		for _, sessionID := range res.SessionIDs {
			if owners[sessionID] < 2 {
				t.Errorf("session %d owns %d agent links, want at least 2", sessionID, owners[sessionID])
			}
		}
	}
}

func replayStatsBugIDs(res *replayStatsSeedResult) []int64 {
	ids := make([]int64, len(res.BugUnits))
	for i, bug := range res.BugUnits {
		ids[i] = bug.ID
	}
	return ids
}

func assertReplayStatsDashboardTelemetry(t *testing.T, book *Book, res *replayStatsSeedResult) {
	t.Helper()
	book.H.Clock().Advance(10 * time.Minute)
	params := url.Values{}
	params.Set("project", res.Project)
	rawURL := book.H.URL() + "/api/v1/dashboard?" + params.Encode()
	status, _, body := replayStatsSeedGet(t, rawURL)
	if status != http.StatusOK {
		t.Fatalf("perf: GET %s status = %d, want 200: %s", rawURL, status, body)
	}
	var dashboard struct {
		Sessions []struct {
			Name                string    `json:"name"`
			RegisteredAt        time.Time `json:"registered_at"`
			NoTelemetryReceived bool      `json:"no_telemetry_received"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(body, &dashboard); err != nil {
		t.Fatalf("perf: decoding dashboard response %s: %v", body, err)
	}
	byName := make(map[string]struct {
		registered  time.Time
		noTelemetry bool
	}, len(dashboard.Sessions))
	for _, row := range dashboard.Sessions {
		byName[row.Name] = struct {
			registered  time.Time
			noTelemetry bool
		}{row.RegisteredAt, row.NoTelemetryReceived}
	}
	for _, name := range res.Sessions {
		row, ok := byName[name]
		if !ok {
			t.Errorf("dashboard after advancing 10m is missing seeded session %q", name)
			continue
		}
		if row.noTelemetry {
			t.Errorf("dashboard after advancing 10m reports seeded session %q with no_telemetry_received", name)
		}
		if row.registered.After(res.WindowStart) {
			t.Errorf("dashboard registered_at for session %q = %s, want no later than %s", name, row.registered, res.WindowStart)
		}
	}
}

func getReplayStatsReplay(t *testing.T, h *testkit.Harness, res *replayStatsSeedResult) ([]byte, replayStatsSmallFirst) {
	t.Helper()
	params := url.Values{}
	params.Set("project", res.Project)
	params.Set("from", res.Days[0].Start.UTC().Format(time.RFC3339Nano))
	params.Set("to", res.Now.UTC().Format(time.RFC3339Nano))
	rawURL := h.URL() + "/api/v1/replay?" + params.Encode()
	status, header, body := replayStatsGet(t, rawURL)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200: %s", rawURL, status, body)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", rawURL, got)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET %s Content-Type = %q, want application/json", rawURL, got)
	}
	replayStatsRequireKeys(t, body, replayStatsFirstPageKeys...)
	var decoded replayStatsSmallFirst
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decoding replay response %s: %v", body, err)
	}
	return body, decoded
}

func replayStatsGet(t *testing.T, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", rawURL, err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", rawURL, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing GET %s: %v", rawURL, closeErr)
	}
	return response.StatusCode, response.Header.Clone(), body
}

func replayStatsRequireKeys(t *testing.T, body []byte, keys ...string) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decoding JSON object %s: %v", body, err)
	}
	if len(raw) != len(keys) {
		got := make([]string, 0, len(raw))
		for key := range raw {
			got = append(got, key)
		}
		sort.Strings(got)
		want := append([]string(nil), keys...)
		sort.Strings(want)
		t.Fatalf("response keys = %v, want %v", got, want)
	}
	for _, key := range keys {
		if _, ok := raw[key]; !ok {
			t.Errorf("response is missing key %q", key)
		}
	}
	return raw
}

func validateReplayStatsReplay(t *testing.T, replay replayStatsSmallFirst, raw *replayStatsSmallRawExpectation, res *replayStatsSeedResult, cfg replayStatsSeedConfig) {
	t.Helper()
	if !replay.Now.Equal(res.Now) || !replay.From.Equal(res.WindowStart) || !replay.To.Equal(res.WindowEnd) ||
		!res.WindowEnd.Equal(res.Now) {
		t.Errorf("replay window now/from/to = %s/%s/%s, want %s/%s/%s",
			replay.Now, replay.From, replay.To, res.Now, res.WindowStart, res.WindowEnd)
	}
	if len(replay.Projects) != 1 || replay.Projects[0] != res.Project {
		t.Errorf("replay projects = %v, want [%s]", replay.Projects, res.Project)
	}
	if replay.BucketSeconds != replayStatsSmallBucketSeconds {
		t.Errorf("replay bucket_seconds = %d, want %d", replay.BucketSeconds, replayStatsSmallBucketSeconds)
	}
	wantRawSince := res.Now.Add(-replayStatsSmallRetention)
	if !replay.RawSince.Equal(wantRawSince) {
		t.Errorf("replay raw_since = %s, want %s", replay.RawSince, wantRawSince)
	}
	if string(replay.Next) != "null" {
		t.Errorf("replay next = %s, want null", replay.Next)
	}
	if replay.SessionsNext != nil {
		t.Errorf("replay sessions_next = %q, want nil", *replay.SessionsNext)
	}
	if len(replay.Sessions) != cfg.Sessions {
		t.Fatalf("replay sessions = %d, want %d", len(replay.Sessions), cfg.Sessions)
	}
	sessionByID := make(map[int64]string, len(res.SessionIDs))
	for i, id := range res.SessionIDs {
		sessionByID[id] = res.Sessions[i]
	}
	bucketStarts := make(map[int64][]int64, len(raw.buckets))
	for sessionID, list := range raw.buckets {
		indexes := make([]int64, 0, len(list))
		for index := range list {
			indexes = append(indexes, index)
		}
		sort.Slice(indexes, func(i, j int) bool { return indexes[i] < indexes[j] })
		bucketStarts[sessionID] = indexes
	}
	firstDay := replay.From.In(time.Local).Format("2006-01-02")
	lastDay := replay.To.Add(-time.Nanosecond).In(time.Local).Format("2006-01-02")
	if !replay.RawSince.IsZero() {
		capDay := replay.RawSince.In(time.Local).AddDate(0, 0, -1).Format("2006-01-02")
		if capDay < lastDay {
			lastDay = capDay
		}
	}
	wantDays := make([]replayStatsSeedDay, 0, len(res.Days))
	for _, day := range res.Days {
		if day.Day >= firstDay && day.Day <= lastDay {
			wantDays = append(wantDays, day)
		}
	}
	if len(wantDays) == 0 {
		t.Fatalf("no expected replay daily summaries in [%s, %s]", firstDay, lastDay)
	}
	sortedNames := append([]string(nil), res.Sessions...)
	sort.Strings(sortedNames)
	for i, view := range replay.Sessions {
		if view.Session != sortedNames[i] {
			t.Errorf("replay session %d = %q, want %q", i, view.Session, sortedNames[i])
		}
		var sessionID int64
		for id, name := range sessionByID {
			if name == view.Session {
				sessionID = id
				break
			}
		}
		if sessionID == 0 {
			t.Fatalf("replay session %q is not a seeded session", view.Session)
		}
		wantIndexes := bucketStarts[sessionID]
		if len(view.Buckets) != len(wantIndexes) {
			t.Fatalf("replay session %q buckets = %d, want %d", view.Session, len(view.Buckets), len(wantIndexes))
		}
		bucketFrom := res.Now.Add(-replayStatsSmallRetention).UTC()
		var bucketErrors, bucketCompactions, bucketSubagents, bucketToolCalls, bucketToolFailures int64
		var bucketTokens replayStatsSmallTokens
		for j, wantIndex := range wantIndexes {
			bucket := view.Buckets[j]
			wantStart := bucketFrom.Add(time.Duration(wantIndex) * replayStatsSmallBucketSeconds * time.Second)
			if !bucket.Start.Equal(wantStart) {
				t.Errorf("replay session %q bucket %d start = %s, want %s", view.Session, j, bucket.Start, wantStart)
			}
			want := raw.buckets[sessionID][wantIndex]
			if bucket.ActiveSeconds != want.ActiveSeconds || int64(bucket.Requests) != want.Requests ||
				int64(bucket.Errors) != want.Errors || int64(bucket.ToolCalls) != want.ToolCalls ||
				int64(bucket.ToolFailures) != want.ToolFailures || int64(bucket.Compactions) != want.Compactions ||
				int64(bucket.Subagents) != want.Subagents || bucket.Tokens != want.Tokens.view() {
				t.Errorf("replay session %q bucket %d = %+v, want %+v", view.Session, j, bucket, want)
			}
			bucketErrors += int64(bucket.Errors)
			bucketCompactions += int64(bucket.Compactions)
			bucketSubagents += int64(bucket.Subagents)
			bucketToolCalls += int64(bucket.ToolCalls)
			bucketToolFailures += int64(bucket.ToolFailures)
			bucketTokens.Input += bucket.Tokens.Input
			bucketTokens.Output += bucket.Tokens.Output
			bucketTokens.CacheRead += bucket.Tokens.CacheRead
			bucketTokens.CacheCreation += bucket.Tokens.CacheCreation
			bucketTokens.Sum += bucket.Tokens.Sum
		}
		if bucketErrors <= 0 || bucketCompactions <= 0 || bucketSubagents <= 0 ||
			bucketToolCalls <= bucketToolFailures || bucketToolFailures <= 0 || bucketTokens.Sum <= 0 {
			t.Errorf("replay session %q bucket totals = errors %d compactions %d subagents %d tool calls %d failures %d tokens %+v, want all populated",
				view.Session, bucketErrors, bucketCompactions, bucketSubagents, bucketToolCalls, bucketToolFailures, bucketTokens)
		}
		if len(view.Days) != len(wantDays) {
			t.Fatalf("replay session %q days = %d, want %d", view.Session, len(view.Days), len(wantDays))
		}
		for j, expectedDay := range wantDays {
			gotDay := view.Days[j]
			if gotDay.Day != expectedDay.Day {
				t.Errorf("replay session %q day[%d] = %q, want %q", view.Session, j, gotDay.Day, expectedDay.Day)
			}
			wantDay := raw.days[sessionID][expectedDay.Day]
			if wantDay == nil {
				t.Fatalf("no raw expectation for %s session %d", expectedDay.Day, sessionID)
			}
			if gotDay.ActiveSeconds <= 0 {
				t.Errorf("replay session %q day %s active seconds = %v, want positive", view.Session, expectedDay.Day, gotDay.ActiveSeconds)
			}
			if gotDay.ActiveSeconds != wantDay.ActiveSeconds || int64(gotDay.Requests) != wantDay.Requests ||
				int64(gotDay.Errors) != wantDay.Errors || int64(gotDay.ToolCalls) != wantDay.ToolCalls ||
				int64(gotDay.ToolFailures) != wantDay.ToolFailures || int64(gotDay.Compactions) != wantDay.Compactions ||
				int64(gotDay.Subagents) != wantDay.Subagents || gotDay.Tokens != wantDay.Tokens.view() {
				t.Errorf("replay session %q day %s = %+v, want %+v", view.Session, expectedDay.Day, gotDay, wantDay)
			}
			if gotDay.Errors <= 0 || gotDay.Compactions <= 0 || gotDay.Subagents <= 0 ||
				gotDay.ToolCalls <= gotDay.ToolFailures || gotDay.ToolFailures <= 0 || gotDay.Tokens.Sum <= 0 {
				t.Errorf("replay session %q day %s lacks seeded coverage: %+v", view.Session, expectedDay.Day, gotDay)
			}
		}
	}

	bugIDs := make(map[int64]bool, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		bugIDs[bug.ID] = true
	}
	wantInitial := replayStatsSmallSize.Items + cfg.Sessions
	if len(replay.Initial) != wantInitial {
		t.Errorf("replay initial = %d, want %d base open items and visibility items", len(replay.Initial), wantInitial)
	}
	wantItems := replayStatsSmallSize.Items + cfg.Sessions + cfg.BugUnits
	if len(replay.Items) != wantItems {
		t.Errorf("replay items = %d, want %d base, visibility and bug units", len(replay.Items), wantItems)
	}
	itemIDs := make(map[int64]string, len(replay.Items))
	for _, rawItem := range replay.Items {
		var item struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(rawItem, &item); err != nil {
			t.Fatalf("decoding replay item %s: %v", rawItem, err)
		}
		itemIDs[item.ID] = item.Title
	}
	for _, visibility := range res.VisibilityItems {
		if title, ok := itemIDs[visibility.ID]; !ok || title != visibility.Title {
			t.Errorf("replay items missing visibility item %d (%q), got %q (present %t)",
				visibility.ID, visibility.Title, title, ok)
		}
	}
	if len(replay.Events) != cfg.BugUnits*replayStatsBugEventCount {
		t.Fatalf("replay events = %d, want %d", len(replay.Events), cfg.BugUnits*replayStatsBugEventCount)
	}
	eventCounts := make(map[string]int)
	sessionNames := make(map[string]bool, len(res.Sessions))
	for _, name := range res.Sessions {
		sessionNames[name] = true
	}
	for i, event := range replay.Events {
		if !bugIDs[event.Item.ID] {
			t.Errorf("replay event %d belongs to item %d, want a seeded bug unit", event.ID, event.Item.ID)
		}
		if event.Item.Kind != "unit" || event.Item.Status != "Landed" || event.Item.Issue == nil {
			t.Errorf("replay event %d item = %+v, want a landed unit with issue", event.ID, event.Item)
		}
		if event.By == "" || !sessionNames[event.By] {
			t.Errorf("replay event %d by = %q, want a seeded session", event.ID, event.By)
		}
		if event.DisplayAt.Before(replay.From) || !event.DisplayAt.Before(replay.To) {
			t.Errorf("replay event %d display_at = %s outside [%s, %s)", event.ID, event.DisplayAt, replay.From, replay.To)
		}
		eventCounts[event.Event]++
		if i > 0 && event.DisplayAt.Before(replay.Events[i-1].DisplayAt) {
			t.Errorf("replay events are not sorted at %d: %s before %s", i, event.DisplayAt, replay.Events[i-1].DisplayAt)
		}
	}
	for _, name := range []string{"created", "dispatched", "started", "submitted", "approved", "landed"} {
		if eventCounts[name] != cfg.BugUnits {
			t.Errorf("replay %s events = %d, want %d", name, eventCounts[name], cfg.BugUnits)
		}
	}
}

func getReplayStatsReport(t *testing.T, h *testkit.Harness, res *replayStatsSeedResult) ([]byte, statsapi.Report) {
	t.Helper()
	from, to := res.DateRange()
	params := url.Values{}
	params.Set("project", res.Project)
	params.Set("from", from)
	params.Set("to", to)
	rawURL := h.URL() + "/api/v1/stats?" + params.Encode()
	status, header, body := replayStatsGet(t, rawURL)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200: %s", rawURL, status, body)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", rawURL, got)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET %s Content-Type = %q, want application/json", rawURL, got)
	}
	replayStatsRequireKeys(t, body, "project", "from", "to", "units", "summary", "sessions")
	var report statsapi.Report
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("decoding stats response %s: %v", body, err)
	}
	return body, report
}

func validateReplayStatsReport(t *testing.T, report statsapi.Report, raw *replayStatsSmallRawExpectation, res *replayStatsSeedResult, cfg replayStatsSeedConfig) {
	t.Helper()
	from, to := res.DateRange()
	if report.Project != res.Project || report.From != from || report.To != to {
		t.Errorf("stats header = %q %s..%s, want %q %s..%s", report.Project, report.From, report.To, res.Project, from, to)
	}
	if len(report.Units) != cfg.BugUnits {
		t.Fatalf("stats units = %d, want %d", len(report.Units), cfg.BugUnits)
	}
	bugs := make(map[int64]replayStatsSeedBug, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		bugs[bug.ID] = bug
	}
	seen := make(map[int64]bool, len(report.Units))
	for i, row := range report.Units {
		id := int64(row.Item.ID)
		bug, ok := bugs[id]
		if !ok {
			t.Fatalf("stats unit %d is not a seeded bug unit", id)
		}
		if seen[id] {
			t.Errorf("stats unit %d is listed twice", id)
		}
		seen[id] = true
		if row.Item.Kind != "unit" || row.Item.Title != bug.Title || row.Item.Status != "Landed" ||
			row.Item.Issue == nil || *row.Item.Issue != fmt.Sprintf("%s#%d", res.Project, bug.Issue) {
			t.Errorf("stats unit %d item = %+v, want landed bug issue %d", id, row.Item, bug.Issue)
		}
		if row.Ended != "landed" || !row.EndedAt.Equal(bug.LandedAt) {
			t.Errorf("stats unit %d ended = %q at %s, want landed at %s", id, row.Ended, row.EndedAt, bug.LandedAt)
		}
		if row.Submitted == nil || row.Submitted.State != "ready" || row.Landed == nil || row.Landed.State != "ready" {
			t.Errorf("stats unit %d submitted/landed sizes = %+v / %+v, want ready sizes", id, row.Submitted, row.Landed)
		} else if row.Landed.Code == nil || row.Landed.Code.Files <= 0 {
			t.Errorf("stats unit %d landed code size = %+v, want a populated file count", id, row.Landed.Code)
		}
		wantTokens := raw.linkTokens[bug.LinkID]
		if row.Tokens.Input != wantTokens.Input || row.Tokens.Output != wantTokens.Output ||
			row.Tokens.CacheRead != wantTokens.CacheRead || row.Tokens.CacheCreation != wantTokens.CacheCreation ||
			row.Tokens.Links != 1 {
			t.Errorf("stats unit %d tokens = %+v, want %+v with 1 link", id, row.Tokens, wantTokens)
		}
		if wantTokens.total() <= 0 || row.Tokens.Input+row.Tokens.Output+row.Tokens.CacheRead+row.Tokens.CacheCreation <= 0 {
			t.Errorf("stats unit %d tokens = %+v (raw link %+v), want positive tokens", id, row.Tokens, wantTokens)
		}
		if i > 0 && report.Units[i].EndedAt.Before(report.Units[i-1].EndedAt) {
			t.Errorf("stats units are not sorted by end time at %d: %s before %s",
				i, report.Units[i].EndedAt, report.Units[i-1].EndedAt)
		}
	}
	if len(seen) != cfg.BugUnits {
		t.Errorf("stats unique units = %d, want %d", len(seen), cfg.BugUnits)
	}
	if report.Summary.Counts.Landed != cfg.BugUnits ||
		report.Summary.Counts.Completed != 0 || report.Summary.Counts.Withdrawn != 0 {
		t.Errorf("stats summary counts = %+v, want %d landed", report.Summary.Counts, cfg.BugUnits)
	}

	if len(report.Sessions) != cfg.Sessions {
		t.Fatalf("stats sessions = %d, want %d", len(report.Sessions), cfg.Sessions)
	}
	sessionIDByName := make(map[string]int64, len(res.Sessions))
	for i, name := range res.Sessions {
		sessionIDByName[name] = res.SessionIDs[i]
	}
	sortedNames := append([]string(nil), res.Sessions...)
	sort.Strings(sortedNames)
	for i, row := range report.Sessions {
		if row.Session != sortedNames[i] {
			t.Errorf("stats session %d = %q, want %q", i, row.Session, sortedNames[i])
		}
		sessionID := sessionIDByName[row.Session]
		want := raw.sessionUsage[sessionID]
		if want == nil {
			t.Fatalf("no raw usage expectation for session %q (%d)", row.Session, sessionID)
		}
		if row.Requests != int(want.Requests) {
			t.Errorf("stats session %q requests = %d, want %d", row.Session, row.Requests, want.Requests)
		}
		if want.Requests <= 0 || want.Total.total() <= 0 {
			t.Errorf("stats session %q raw usage requests=%d tokens=%d, want positive", row.Session, want.Requests, want.Total.total())
		}
		if row.Tokens.Total != replayStatsWantTokenGroup(want.Total) ||
			row.Tokens.Overhead != replayStatsWantTokenGroup(want.Overhead) ||
			row.Tokens.Attributed != replayStatsWantTokenGroup(want.Attributed) ||
			row.Tokens.Unattributed != replayStatsWantTokenGroup(want.Unattributed) {
			t.Errorf("stats session %q tokens = %+v, want total=%+v overhead=%+v attributed=%+v unattributed=%+v",
				row.Session, row.Tokens, want.Total.view(), want.Overhead.view(), want.Attributed.view(), want.Unattributed.view())
		}
		wantTools := make([]statsapi.ToolUse, 0, len(want.Tools))
		for name, tool := range want.Tools {
			wantTools = append(wantTools, statsapi.ToolUse{Name: name, Calls: int(tool.Calls), Failures: int(tool.Failures)})
		}
		sort.Slice(wantTools, func(i, j int) bool { return wantTools[i].Name < wantTools[j].Name })
		if !reflect.DeepEqual(row.Tools, wantTools) {
			t.Errorf("stats session %q tools = %+v, want %+v", row.Session, row.Tools, wantTools)
		}
	}
}

func replayStatsWantTokenGroup(counts replayStatsSmallTokenCounts) statsapi.TokenGroup {
	return statsapi.TokenGroup{
		Input:         counts.Input,
		Output:        counts.Output,
		CacheRead:     counts.CacheRead,
		CacheCreation: counts.CacheCreation,
		Total:         counts.total(),
	}
}

func getReplayStatsOrigins(t *testing.T, h *testkit.Harness, res *replayStatsSeedResult) ([]byte, statsapi.OriginsReport) {
	t.Helper()
	from, to := res.DateRange()
	params := url.Values{}
	params.Set("project", res.Project)
	params.Set("from", from)
	params.Set("to", to)
	rawURL := h.URL() + "/api/v1/stats/origins?" + params.Encode()
	status, header, body := replayStatsGet(t, rawURL)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200: %s", rawURL, status, body)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", rawURL, got)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET %s Content-Type = %q, want application/json", rawURL, got)
	}
	replayStatsRequireKeys(t, body, "project", "from", "to", "units")
	var report statsapi.OriginsReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("decoding origins response %s: %v", body, err)
	}
	return body, report
}

func validateReplayStatsOrigins(t *testing.T, report statsapi.OriginsReport, res *replayStatsSeedResult, cfg replayStatsSeedConfig) {
	t.Helper()
	from, to := res.DateRange()
	if report.Project != res.Project || report.From != from || report.To != to {
		t.Errorf("origins header = %q %s..%s, want %q %s..%s", report.Project, report.From, report.To, res.Project, from, to)
	}
	if len(report.Units) != cfg.BugUnits {
		t.Fatalf("origins units = %d, want %d", len(report.Units), cfg.BugUnits)
	}
	bugs := make(map[int64]replayStatsSeedBug, len(res.BugUnits))
	for _, bug := range res.BugUnits {
		bugs[bug.ID] = bug
	}
	seen := make(map[int64]bool, cfg.BugUnits)
	for i, row := range report.Units {
		id := int64(row.Item.ID)
		bug, ok := bugs[id]
		if !ok {
			t.Fatalf("origin row %d item %d is not a seeded bug unit", i, id)
		}
		if seen[id] {
			t.Errorf("origin unit %d is listed twice", id)
		}
		seen[id] = true
		if i > 0 && row.LandedAt.Before(report.Units[i-1].LandedAt) {
			t.Errorf("origins units are not sorted by landing at %d: %s before %s",
				i, row.LandedAt, report.Units[i-1].LandedAt)
		}
		if row.Item.Kind != "unit" || row.Item.Title != bug.Title || row.Item.Status != "Landed" ||
			row.Item.Issue == nil || *row.Item.Issue != fmt.Sprintf("%s#%d", res.Project, bug.Issue) {
			t.Errorf("origin unit %d item = %+v", id, row.Item)
		}
		if row.Issue.Number != bug.Issue || row.Issue.Title != bug.Title || !row.Issue.CreatedAt.Equal(bug.IssueCreatedAt) {
			t.Errorf("origin unit %d issue = %+v, want %d %q at %s",
				id, row.Issue, bug.Issue, bug.Title, bug.IssueCreatedAt)
		}
		if !row.LandedAt.Equal(bug.LandedAt) {
			t.Errorf("origin unit %d landed_at = %s, want %s", id, row.LandedAt, bug.LandedAt)
		}
		if row.IntroducedBy.State != "units" || len(row.IntroducedBy.Items) != 1 ||
			int64(row.IntroducedBy.Items[0].ID) != bug.OriginUnitID || row.IntroducedBy.Unknown != nil {
			t.Errorf("origin unit %d introduced_by = %+v, want origin unit %d", id, row.IntroducedBy, bug.OriginUnitID)
		}
		if row.Trace.State != "ready" || row.Trace.Detail != "" || row.Trace.TracedAt == nil ||
			!row.Trace.TracedAt.Equal(bug.TraceAt) {
			t.Errorf("origin unit %d trace header = %+v, want ready at %s", id, row.Trace, bug.TraceAt)
		}
		if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != bug.FixCommit ||
			row.Trace.Fixes[0].State != "ready" || row.Trace.Fixes[0].TracedAt == nil ||
			!row.Trace.Fixes[0].TracedAt.Equal(bug.TraceAt) {
			t.Errorf("origin unit %d trace fixes = %+v, want ready fix %s", id, row.Trace.Fixes, bug.FixCommit)
		}
		if len(row.Trace.Units) != 1 || int64(row.Trace.Units[0].Item.ID) != bug.OriginUnitID ||
			row.Trace.Units[0].Lines != bug.StaleLines || len(row.Trace.Units[0].Commits) != 1 ||
			row.Trace.Units[0].Commits[0].Fix != bug.FixCommit ||
			row.Trace.Units[0].Commits[0].Commit != bug.OriginCommit ||
			row.Trace.Units[0].Commits[0].Lines != bug.StaleLines {
			t.Errorf("origin unit %d trace units = %+v, want origin unit %d commit %s with %d lines",
				id, row.Trace.Units, bug.OriginUnitID, bug.OriginCommit, bug.StaleLines)
		}
		if len(row.Trace.Unmatched) != 0 {
			t.Errorf("origin unit %d trace unmatched = %+v, want empty", id, row.Trace.Unmatched)
		}
		if row.Status != "agree" || len(row.Common) != 1 || int64(row.Common[0].ID) != bug.OriginUnitID {
			t.Errorf("origin unit %d status/common = %q %+v, want agree with unit %d", id, row.Status, row.Common, bug.OriginUnitID)
		}
		if row.Dismissal != nil {
			t.Errorf("origin unit %d dismissal = %+v, want nil", id, row.Dismissal)
		}
	}
	if len(seen) != cfg.BugUnits {
		t.Errorf("origins unique units = %d, want %d", len(seen), cfg.BugUnits)
	}
}

func replayStatsSeedSignature(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	queries := []struct {
		name  string
		query string
	}{
		{"sessions", `SELECT id, name, project_id, registered_at FROM sessions ORDER BY id`},
		{"items", `SELECT id, project_id, kind, parent, title, issue, branch, owner, assignee FROM items ORDER BY id`},
		{"events", `SELECT id, item_id, position, at, "by", event, "commit", base, branch, assignee, note, reason, backfilled FROM events ORDER BY id`},
		{"event_sizes", `SELECT event_id, state, base, commits, code_files, code_added, code_deleted FROM event_sizes ORDER BY event_id`},
		{"agent_links", `SELECT id, project_id, item_id, kind, ref, at, "by" FROM agent_links ORDER BY id`},
		{"defect_origins", `SELECT item_id, unknown, at, "by" FROM defect_origins ORDER BY item_id`},
		{"defect_origin_units", `SELECT item_id, origin_item_id FROM defect_origin_units ORDER BY item_id, origin_item_id`},
		{"origin_traces", `SELECT event_id, item_id, state, detail, traced_at FROM origin_traces ORDER BY event_id`},
		{"origin_trace_fixes", `SELECT event_id, fix_commit, state, detail, timeouts, traced_at FROM origin_trace_fixes ORDER BY event_id, fix_commit`},
		{"origin_trace_lines", `SELECT event_id, fix_commit, "commit", origin_item_id, lines FROM origin_trace_lines ORDER BY event_id, fix_commit, "commit"`},
		{"telemetry_runs", `SELECT id, session_id, first_received_at, last_received_at FROM telemetry_runs ORDER BY id`},
		{"telemetry_events", `SELECT id, run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id FROM telemetry_events ORDER BY id`},
		{"telemetry_points", `SELECT id, run_id, session_id, metric, start_at, at, value, attrs, attrs_hash FROM telemetry_points ORDER BY id`},
		{"telemetry_daily", `SELECT session_id, day, first_at, last_at, active_user_seconds, active_cli_seconds, api_requests, api_errors, tool_calls, tool_failures, compactions, compaction_pre_tokens, compaction_post_tokens, subagents, subagent_duration_ms FROM telemetry_daily ORDER BY session_id, day`},
		{"telemetry_daily_tokens", `SELECT session_id, day, model, "type", tokens FROM telemetry_daily_tokens ORDER BY session_id, day, model, "type"`},
		{"telemetry_daily_tools", `SELECT session_id, day, tool_name, calls, failures, duration_ms FROM telemetry_daily_tools ORDER BY session_id, day, tool_name`},
		{"telemetry_daily_split", `SELECT session_id, day, attributed, "type", tokens, requests FROM telemetry_daily_split ORDER BY session_id, day, attributed, "type"`},
		{"telemetry_link_tokens", `SELECT link_id, session_id, day, "type", tokens, requests FROM telemetry_link_tokens ORDER BY link_id, session_id, day, "type"`},
		{"telemetry_sessions", `SELECT session_id, last_received_at FROM telemetry_sessions ORDER BY session_id`},
		{"telemetry_agents", `SELECT run_id, agent_id, parent_agent_id, workflow_run_id FROM telemetry_agents ORDER BY run_id, agent_id`},
	}
	var lines []string
	for _, spec := range queries {
		rows, err := db.Raw(spec.query).Rows()
		if err != nil {
			t.Fatalf("reading %s signature: %v", spec.name, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			t.Fatalf("reading %s signature columns: %v", spec.name, err)
		}
		lines = append(lines, spec.name+"|"+strings.Join(cols, ","))
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				_ = rows.Close()
				t.Fatalf("scanning %s signature: %v", spec.name, err)
			}
			parts := make([]string, len(values))
			for i, value := range values {
				parts[i] = replayStatsSignatureValue(value)
			}
			lines = append(lines, spec.name+"|"+strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatalf("reading %s signature rows: %v", spec.name, err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("closing %s signature rows: %v", spec.name, err)
		}
	}
	return lines
}

func replayStatsSignatureValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "<nil>"
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	case []byte:
		return "bytes:" + string(typed)
	default:
		return fmt.Sprintf("%T:%v", value, value)
	}
}
