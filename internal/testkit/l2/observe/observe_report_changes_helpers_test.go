package observe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit"
)

type observeL2EventSeed struct {
	Type    string
	At      time.Time
	Payload map[string]any
}

type observeL2SegmentSeed struct {
	Target      string
	Branch      string
	Kind        string
	Base        string
	Head        string
	Tag         string
	RequestedBy string
	State       string
	AcceptedAt  time.Time
	Ended       time.Time
	CheckPR     *int
}

func observeL2RepoKey(t testing.TB, h *testkit.Harness, project string) string {
	t.Helper()
	var id int64
	if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, project).Scan(&id).Error; err != nil {
		t.Fatalf("observe l2: looking up project %q: %v", project, err)
	}
	if id == 0 {
		t.Fatalf("observe l2: project %q has no database row", project)
	}
	return "project:" + strconv.FormatInt(id, 10)
}

func observeL2Exec(t testing.TB, h *testkit.Harness, query string, args ...any) {
	t.Helper()
	if err := h.DB().Exec(query, args...).Error; err != nil {
		t.Fatalf("observe l2: exec %q: %v", query, err)
	}
}

func observeL2EnsureTarget(t testing.TB, h *testkit.Harness, project, target, head string) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	now := h.Clock().Now().UTC()
	observeL2Exec(t, h, `INSERT OR IGNORE INTO train_targets
		(repo, target, target_head, next_base, last_landed_head, observed_at, updated)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		repo, target, head, head, head, now, now)
}

func observeL2SeedEvents(t testing.TB, h *testkit.Harness, project, target string, seeds []observeL2EventSeed) []int64 {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	now := h.Clock().Now().UTC()
	ids := make([]int64, len(seeds))
	err := h.DB().Transaction(func(tx *gorm.DB) error {
		for index, seed := range seeds {
			payload := seed.Payload
			if payload == nil {
				payload = map[string]any{}
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				return fmt.Errorf("encoding event %s payload: %w", seed.Type, err)
			}
			at := seed.At
			if at.IsZero() {
				at = now
			}
			if err := tx.Exec(`INSERT INTO train_events (repo, target, at, type, payload)
				VALUES (?, ?, ?, ?, ?)`,
				repo, target, at.UTC(), seed.Type, string(raw)).Error; err != nil {
				return fmt.Errorf("inserting event %s: %w", seed.Type, err)
			}
			if err := tx.Raw(`SELECT last_insert_rowid()`).Scan(&ids[index]).Error; err != nil {
				return fmt.Errorf("reading event %s id: %w", seed.Type, err)
			}
		}
		result := tx.Exec(`UPDATE train_targets
			SET last_cursor = (SELECT COALESCE(MAX(id), 0) FROM train_events WHERE repo = ? AND target = ?),
			    updated = ?
			WHERE repo = ? AND target = ?`,
			repo, target, now, repo, target)
		if result.Error != nil {
			return fmt.Errorf("updating target cursor: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return fmt.Errorf("target %q of %q has no train_targets row", target, project)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("observe l2: seeding events for %s %s: %v", project, target, err)
	}
	return ids
}

func observeL2IntPtr(value int) *int { return &value }

func observeL2InsertSegment(t testing.TB, h *testkit.Harness, project string, seed observeL2SegmentSeed) int64 {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	if seed.Target == "" {
		seed.Target = observeL2TargetMain
	}
	if seed.Kind == "" {
		seed.Kind = "segment"
	}
	var id int64
	err := h.DB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO train_segments
			(repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended, check_pr)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repo, seed.Target, seed.Branch, seed.Kind, seed.Base, seed.Head, seed.Tag,
			seed.RequestedBy, seed.State, seed.AcceptedAt.UTC(), seed.Ended.UTC(), seed.CheckPR).Error; err != nil {
			return err
		}
		return tx.Raw(`SELECT last_insert_rowid()`).Scan(&id).Error
	})
	if err != nil {
		t.Fatalf("observe l2: inserting segment %s: %v", seed.Branch, err)
	}
	return id
}

func observeL2InsertRun(
	t testing.TB,
	h *testkit.Harness,
	project string,
	segmentID, githubRunID int64,
	verdict string,
	started, ended time.Time,
) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	err := h.DB().Exec(`INSERT INTO train_runs
		(repo, segment_id, github_run_id, run_attempt, verdict, started, ended)
		VALUES (?, ?, ?, 1, ?, ?, ?)`,
		repo, segmentID, githubRunID, verdict, started.UTC(), ended.UTC()).Error
	if err != nil {
		t.Fatalf("observe l2: inserting run %d: %v", githubRunID, err)
	}
}

func observeL2InvalidateTarget(t testing.TB, h *testkit.Harness, project, target string) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	observeL2Exec(t, h, `UPDATE train_targets SET invalid_at = ?, updated = ? WHERE repo = ? AND target = ?`,
		h.Clock().Now().UTC(), h.Clock().Now().UTC(), repo, target)
}

func observeL2SetCleanedEventID(t testing.TB, h *testkit.Harness, project, target string, workID int64) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	observeL2Exec(t, h, `UPDATE train_targets SET cleaned_event_id = ? WHERE repo = ? AND target = ?`,
		workID, repo, target)
}

type observeL2AsyncResult struct {
	Resp *observeL2Response
	Err  error
}

func observeL2AsyncGet(client *observeL2HTTP, project, path string, opts ...observeL2RequestOption) <-chan observeL2AsyncResult {
	results := make(chan observeL2AsyncResult, 1)
	go func() {
		resp, err := client.Do(http.MethodGet, project, path, nil, opts...)
		results <- observeL2AsyncResult{Resp: resp, Err: err}
	}()
	return results
}

func observeL2AwaitResult(t testing.TB, results <-chan observeL2AsyncResult, what string) observeL2AsyncResult {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(15 * time.Second):
		t.Fatalf("observe l2: timed out waiting for %s", what)
		return observeL2AsyncResult{}
	}
}

type observeL2ClockWaiterBaseline struct {
	wait       time.Duration
	deadline   time.Time
	byDuration int
	byDeadline int
}

func observeL2ClockWaiters(clock *testkit.ManualClock, wait time.Duration) observeL2ClockWaiterBaseline {
	deadline := clock.Now().Add(wait)
	return observeL2ClockWaiterBaseline{
		wait:       wait,
		deadline:   deadline,
		byDuration: clock.WaitersFor(wait),
		byDeadline: clock.WaitersAt(deadline),
	}
}

func (b observeL2ClockWaiterBaseline) ready(clock *testkit.ManualClock) bool {
	return clock.WaitersFor(b.wait) > b.byDuration &&
		clock.WaitersAt(b.deadline) > b.byDeadline
}

func observeL2WaitForClockWaiter(t testing.TB, clock *testkit.ManualClock, baseline observeL2ClockWaiterBaseline) {
	t.Helper()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		changed := clock.Changed()
		if baseline.ready(clock) {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			t.Fatalf(
				"observe l2: timed out waiting for clock waiter for %s at %s (baseline by duration %d, by deadline %d; now by duration %d, by deadline %d)",
				baseline.wait, baseline.deadline.Format(time.RFC3339Nano),
				baseline.byDuration, baseline.byDeadline,
				clock.WaitersFor(baseline.wait), clock.WaitersAt(baseline.deadline),
			)
		}
	}
}

type observeL2Change struct {
	Cursor    int64          `json:"cursor"`
	Schema    string         `json:"schema"`
	Type      string         `json:"type"`
	At        time.Time      `json:"at"`
	Target    string         `json:"target"`
	SegmentID *int64         `json:"segment_id"`
	Known     bool           `json:"known"`
	Payload   map[string]any `json:"payload"`
}

type observeL2ChangePage struct {
	Schema             string            `json:"schema"`
	Cursor             int64             `json:"cursor"`
	NextCursor         int64             `json:"next_cursor"`
	HasMore            bool              `json:"has_more"`
	EventSchema        *string           `json:"event_schema"`
	SupportedSchema    string            `json:"supported_schema"`
	UnsupportedEventID *int64            `json:"unsupported_event_id"`
	Events             []observeL2Change `json:"events"`
}

func observeL2DecodeChangePage(t testing.TB, resp *observeL2Response) observeL2ChangePage {
	t.Helper()
	raw := resp.JSON(t)
	observeL2RequireKeys(t, raw, "schema", "cursor", "next_cursor", "has_more", "event_schema", "supported_schema", "unsupported_event_id", "events")
	var page observeL2ChangePage
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatalf("observe l2: decoding ChangePage %s: %v", resp.Text(), err)
	}
	if page.Events == nil {
		t.Fatalf("observe l2: ChangePage events = null, want array: %s", resp.Text())
	}
	if events, ok := raw["events"].([]any); !ok || len(events) != len(page.Events) {
		t.Fatalf("observe l2: ChangePage raw events = %#v, want %d entries", raw["events"], len(page.Events))
	}
	for index, event := range page.Events {
		entry, ok := raw["events"].([]any)[index].(map[string]any)
		if !ok {
			t.Fatalf("observe l2: ChangePage event %d = %#v, want object", index, raw["events"].([]any)[index])
		}
		observeL2RequireKeys(t, entry, "cursor", "schema", "type", "at", "target", "segment_id", "known", "payload")
		if event.Payload == nil {
			t.Fatalf("observe l2: ChangePage event %d payload = null, want object", index)
		}
	}
	return page
}

type observeL2ReportLanded struct {
	SegmentID       int64     `json:"segment_id"`
	Tag             string    `json:"tag"`
	Base            string    `json:"base"`
	Head            string    `json:"head"`
	LandedAt        time.Time `json:"landed_at"`
	DurationSeconds int64     `json:"duration_seconds"`
	CheckPR         *int64    `json:"check_pr"`
}

type observeL2ReportVoided struct {
	SegmentID    int64     `json:"segment_id"`
	Tag          string    `json:"tag"`
	Reason       string    `json:"reason"`
	ReasonDetail string    `json:"reason_detail"`
	VoidedAt     time.Time `json:"voided_at"`
}

type observeL2ReportChecks struct {
	Runs             int   `json:"runs"`
	Passed           int   `json:"passed"`
	Failed           int   `json:"failed"`
	MedianRunSeconds int64 `json:"median_run_seconds"`
}

type observeL2ReportRates struct {
	FirstPass               *float64 `json:"first_pass"`
	FirstPassNumerator      int      `json:"first_pass_numerator"`
	FirstPassDenominator    int      `json:"first_pass_denominator"`
	MedianTimeToLandSeconds int64    `json:"median_time_to_land_seconds"`
}

type observeL2ReportBreakage struct {
	Since    time.Time       `json:"since"`
	Failing  json.RawMessage `json:"failing"`
	ClosedAt *time.Time      `json:"closed_at"`
}

type observeL2TargetReport struct {
	Target        string                    `json:"target"`
	Landed        []observeL2ReportLanded   `json:"landed"`
	Voided        []observeL2ReportVoided   `json:"voided"`
	Checks        observeL2ReportChecks     `json:"checks"`
	Rates         observeL2ReportRates      `json:"rates"`
	Breakages     []observeL2ReportBreakage `json:"breakages"`
	Retries       int                       `json:"retries"`
	UrgentInserts int                       `json:"urgent_inserts"`
	Performance   json.RawMessage           `json:"performance"`
	HasMore       json.RawMessage           `json:"has_more"`
}

type observeL2ReportTotals struct {
	Landed                  int            `json:"landed"`
	VoidedByReason          map[string]int `json:"voided_by_reason"`
	CheckRuns               int            `json:"check_runs"`
	CheckPassed             int            `json:"check_passed"`
	CheckFailed             int            `json:"check_failed"`
	FirstPass               *float64       `json:"first_pass"`
	FirstPassNumerator      int            `json:"first_pass_numerator"`
	FirstPassDenominator    int            `json:"first_pass_denominator"`
	MedianTimeToLandSeconds int64          `json:"median_time_to_land_seconds"`
	OpenBreakages           int            `json:"open_breakages"`
	BreakageSeconds         int64          `json:"breakage_seconds"`
	Retries                 int            `json:"retries"`
	UrgentInserts           int            `json:"urgent_inserts"`
}

type observeL2ReportError struct {
	Target string `json:"target"`
	Cause  string `json:"cause"`
}

type observeL2ReportResponse struct {
	Schema  string                  `json:"schema"`
	From    time.Time               `json:"from"`
	To      time.Time               `json:"to"`
	Targets []observeL2TargetReport `json:"targets"`
	Total   observeL2ReportTotals   `json:"total"`
	Errors  []observeL2ReportError  `json:"errors"`
}

func observeL2DecodeReport(t testing.TB, resp *observeL2Response) observeL2ReportResponse {
	t.Helper()
	raw := resp.JSON(t)
	observeL2RequireKeys(t, raw, "schema", "from", "to", "targets", "total", "errors")
	var report observeL2ReportResponse
	if err := json.Unmarshal(resp.Body, &report); err != nil {
		t.Fatalf("observe l2: decoding ReportView %s: %v", resp.Text(), err)
	}
	if targets, ok := raw["targets"].([]any); !ok || len(targets) != len(report.Targets) {
		t.Fatalf("observe l2: ReportView raw targets = %#v, want %d entries", raw["targets"], len(report.Targets))
	}
	if errorsList, ok := raw["errors"].([]any); !ok || len(errorsList) != len(report.Errors) {
		t.Fatalf("observe l2: ReportView raw errors = %#v, want %d entries", raw["errors"], len(report.Errors))
	}
	for index, rawTarget := range raw["targets"].([]any) {
		entry, ok := rawTarget.(map[string]any)
		if !ok {
			t.Fatalf("observe l2: ReportView target %d = %#v, want object", index, rawTarget)
		}
		observeL2RequireKeys(t, entry,
			"target", "landed", "voided", "checks", "rates", "breakages",
			"retries", "urgent_inserts", "performance", "has_more")
	}
	total, ok := raw["total"].(map[string]any)
	if !ok {
		t.Fatalf("observe l2: ReportView total = %#v, want object", raw["total"])
	}
	observeL2RequireKeys(t, total,
		"landed", "voided_by_reason", "check_runs", "check_passed", "check_failed",
		"first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds",
		"open_breakages", "breakage_seconds", "retries", "urgent_inserts")
	return report
}

func observeL2RequireKeys(t testing.TB, object map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, present := object[key]; !present {
			t.Errorf("observe l2: object lacks required key %q: %#v", key, object)
		}
	}
}

func observeL2RequireNoKeys(t testing.TB, object map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, present := object[key]; present {
			t.Errorf("observe l2: object contains forbidden key %q: %#v", key, object)
		}
	}
}

func observeL2RequireChangeCursorHeader(t testing.TB, resp *observeL2Response, page observeL2ChangePage) {
	t.Helper()
	if got := observeL2CursorHeader(t, resp); got != page.NextCursor {
		t.Errorf("observe l2: %s %s %s = %d, want next_cursor %d",
			resp.Method, resp.URL, observeL2HeaderCursor, got, page.NextCursor)
	}
}
