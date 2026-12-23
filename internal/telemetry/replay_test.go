package telemetry

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func newReplayTestService(handle *gorm.DB, now time.Time, retention time.Duration) service {
	return service{db: handle, clk: testclock.New(now), retention: retention}
}

func queryBuckets(t testing.TB, handle *gorm.DB, svc service, sessions []session.SessionID, from, to time.Time, width time.Duration) map[session.SessionID][]Bucket {
	t.Helper()
	var got map[session.SessionID][]Bucket
	err := dbtx.Read(t.Context(), handle, func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.Buckets(tx, sessions, from, to, width)
		return readErr
	})
	if err != nil {
		t.Fatalf("Buckets: %v", err)
	}
	return got
}

func queryDaily(t testing.TB, handle *gorm.DB, svc service, sessions []session.SessionID, from, to Day) map[session.SessionID][]DaySummary {
	t.Helper()
	var got map[session.SessionID][]DaySummary
	err := dbtx.Read(t.Context(), handle, func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.Daily(tx, sessions, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("Daily: %v", err)
	}
	return got
}

func queryDetails(t testing.TB, handle *gorm.DB, svc service, sid session.SessionID, from, to time.Time, after *Cursor, limit int) ([]Record, *Cursor, error) {
	t.Helper()
	var (
		records []Record
		next    *Cursor
	)
	var err error
	readErr := dbtx.Read(t.Context(), handle, func(tx *gorm.DB) error {
		records, next, err = svc.Details(tx, sid, from, to, after, limit)
		return err
	})
	if readErr != nil && err == nil {
		return nil, nil, readErr
	}
	return records, next, err
}

func queryDrops(t testing.TB, handle *gorm.DB, svc service, from, to Day) []DayDrops {
	t.Helper()
	var got []DayDrops
	err := dbtx.Read(t.Context(), handle, func(tx *gorm.DB) error {
		var readErr error
		got, readErr = svc.Drops(tx, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("Drops: %v", err)
	}
	return got
}

func insertReplayEvent(t testing.TB, handle *gorm.DB, runID RunID, sid session.SessionID, seq int64, name string, at, receivedAt time.Time, attrs string) int64 {
	t.Helper()
	var id int64
	if err := handle.Raw(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		int64(runID), int64(sid), name, seq, normalizeTime(at), normalizeTime(receivedAt), attrs,
	).Scan(&id).Error; err != nil {
		t.Fatalf("insert replay event: %v", err)
	}
	return id
}

func insertReplayEventWithID(t testing.TB, handle *gorm.DB, id int64, runID RunID, sid session.SessionID, seq int64, name string, at, receivedAt time.Time, attrs string) int64 {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_events (id, run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, int64(runID), int64(sid), name, seq, normalizeTime(at), normalizeTime(receivedAt), attrs,
	).Error; err != nil {
		t.Fatalf("insert replay event %d: %v", id, err)
	}
	return id
}

func insertReplayPoint(t testing.TB, handle *gorm.DB, runID RunID, sid session.SessionID, metric string, startAt, at time.Time, value float64, attrs string) int64 {
	t.Helper()
	hash := attrsHash(metric + "|" + attrs + "|" + normalizeTime(startAt).Format(time.RFC3339Nano) + "|" + normalizeTime(at).Format(time.RFC3339Nano))
	var id int64
	if err := handle.Raw(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		int64(runID), int64(sid), metric, normalizeTime(startAt), normalizeTime(at), value, attrs, hash,
	).Scan(&id).Error; err != nil {
		t.Fatalf("insert replay point: %v", err)
	}
	return id
}

func replayRecordIDs(records []Record) []int64 {
	ids := make([]int64, len(records))
	for i, record := range records {
		ids[i] = record.ID
	}
	return ids
}

func insertReplayDaily(t testing.TB, handle *gorm.DB, row dailyRow) {
	t.Helper()
	at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if err := handle.Exec(
		`INSERT INTO telemetry_daily (
			session_id, day, first_at, last_at, active_user_seconds, active_cli_seconds,
			api_requests, api_errors, api_refusals, tool_calls, tool_failures, compactions, subagents
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(row.SessionID), row.Day, at, at, row.ActiveUserSeconds, row.ActiveCLISeconds,
		row.APIRequests, row.APIErrors, row.APIRefusals, row.ToolCalls, row.ToolFailures, row.Compactions, row.Subagents,
	).Error; err != nil {
		t.Fatalf("insert replay daily row %+v: %v", row, err)
	}
}

func insertReplayToken(t testing.TB, handle *gorm.DB, sid session.SessionID, day, model, tokenType string, tokens int64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?)`,
		int64(sid), day, model, tokenType, tokens,
	).Error; err != nil {
		t.Fatalf("insert replay token row: %v", err)
	}
}

func insertReplayDrop(t testing.TB, handle *gorm.DB, day, reason string, records int64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)`,
		day, reason, records,
	).Error; err != nil {
		t.Fatalf("insert replay drop row: %v", err)
	}
}

// TestBucketsAlignmentCountsAndTokens checks bucket alignment, event and point
// counts, tokens, per-session grouping and the from and to boundaries.
func TestBucketsAlignmentCountsAndTokens(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	from := time.Date(2026, 12, 17, 10, 0, 30, 0, time.UTC)
	to := from.Add(3 * time.Minute)
	width := time.Minute
	svc := newReplayTestService(handle, from.Add(2*time.Hour), 24*time.Hour)
	runID := insertRunRow(t, handle, 1, from)
	received := from.Add(4 * time.Hour)

	insertReplayEvent(t, handle, runID, 1, 1, "api_request", from, received, `{"input_tokens":10,"output_tokens":20,"cache_read_tokens":30,"cache_creation_tokens":40}`)
	insertReplayEvent(t, handle, runID, 1, 2, "tool_result", from.Add(10*time.Second), received, `{"tool_name":"Bash","success":false}`)
	insertReplayEvent(t, handle, runID, 1, 3, "api_error", from.Add(20*time.Second), received, `{"status_code":500}`)
	insertReplayEvent(t, handle, runID, 1, 4, "compaction", from.Add(30*time.Second), received, `{"trigger":"auto"}`)
	insertReplayEvent(t, handle, runID, 1, 5, "subagent_completed", from.Add(40*time.Second), received, `{"agent_type":"general"}`)
	insertReplayEvent(t, handle, runID, 1, 6, "tool_result", from.Add(50*time.Second), received, `{"tool_name":"Read","success":true}`)
	insertReplayEvent(t, handle, runID, 1, 7, "api_request", from.Add(70*time.Second), received, `{"input_tokens":1,"output_tokens":2,"cache_read_tokens":3,"cache_creation_tokens":4}`)
	insertReplayEvent(t, handle, runID, 1, 8, "experimental_event", from.Add(130*time.Second), received, `{}`)
	insertReplayEvent(t, handle, runID, 1, 9, "api_request", to, received, `{"input_tokens":99}`)
	insertReplayEvent(t, handle, runID, 1, 10, "api_refusal", from.Add(5*time.Second), received, `{}`)
	insertReplayEvent(t, handle, runID, 1, 11, "api_request", from.Add(-time.Minute), received, `{"input_tokens":111}`)
	insertReplayEvent(t, handle, runID, 1, 12, "api_request", from.Add(-10*time.Minute), received, `{"input_tokens":222}`)

	insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from.Add(-time.Hour), from.Add(-30*time.Second), 50, `{"type":"user"}`)
	insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from.Add(-time.Hour), from, 0.5, `{"type":"user"}`)
	insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from.Add(-time.Hour), from.Add(5*time.Second), 12.5, `{"type":"user"}`)
	insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from.Add(-time.Hour), from.Add(55*time.Second), 7.5, `{"type":"cli"}`)
	insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from.Add(-time.Hour), from.Add(65*time.Second), 3.25, `{"type":"user"}`)
	insertReplayPoint(t, handle, runID, 1, "claude_code.cost.usage", from, from.Add(125*time.Second), 5, `{}`)
	run2 := insertRunRow(t, handle, 2, from)
	insertReplayPoint(t, handle, run2, 2, "unknown.metric", from, from.Add(130*time.Second), 1, `{}`)

	got := queryBuckets(t, handle, svc, []session.SessionID{1, 1, 2, 3}, from, to, width)
	want1 := []Bucket{
		{
			Start:         from,
			ActiveSeconds: 20.5,
			Requests:      1,
			Errors:        1,
			ToolCalls:     2,
			ToolFailures:  1,
			Compactions:   1,
			Subagents:     1,
			Tokens:        Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
		},
		{
			Start:         from.Add(time.Minute),
			ActiveSeconds: 3.25,
			Requests:      1,
			Tokens:        Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
		},
		{Start: from.Add(2 * time.Minute)},
	}
	if !reflect.DeepEqual(got[1], want1) {
		t.Fatalf("session 1 buckets = %+v, want %+v", got[1], want1)
	}
	want2 := []Bucket{{Start: from.Add(2 * time.Minute)}}
	if !reflect.DeepEqual(got[2], want2) {
		t.Fatalf("session 2 buckets = %+v, want %+v", got[2], want2)
	}
	if _, ok := got[3]; ok {
		t.Fatalf("session 3 without records appeared in buckets: %+v", got[3])
	}
	if len(got) != 2 {
		t.Fatalf("bucket sessions = %v, want sessions 1 and 2 only", got)
	}
	for sid, list := range got {
		for _, bucket := range list {
			if bucket.Start.Location() != time.UTC {
				t.Errorf("session %d bucket start location = %v, want UTC", sid, bucket.Start.Location())
			}
		}
	}
}

// TestBucketsRawSinceAndEdgeCases checks that Buckets excludes rows before
// RawSince and handles empty, inverted and non-positive inputs.
func TestBucketsRawSinceAndEdgeCases(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	from := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	to := from.Add(5 * time.Minute)
	now := from.Add(2 * time.Hour)
	// The cleanup watermark falls inside a bucket anchored at from.
	watermark := from.Add(80 * time.Second)
	seedWatermarkRow(t, handle, watermark)
	svc := newReplayTestService(handle, now, 24*time.Hour)
	runID := insertRunRow(t, handle, 1, from)
	insertReplayEvent(t, handle, runID, 1, 1, "api_request", from.Add(60*time.Second), from, `{}`)
	insertReplayEvent(t, handle, runID, 1, 2, "api_request", from.Add(85*time.Second), from, `{"input_tokens":5}`)
	insertReplayEvent(t, handle, runID, 1, 3, "api_request", from.Add(150*time.Second), from, `{"input_tokens":7}`)

	got := queryBuckets(t, handle, svc, []session.SessionID{1}, from, to, time.Minute)
	want := []Bucket{
		{Start: from.Add(time.Minute), Requests: 1, Tokens: Tokens{Input: 5}},
		{Start: from.Add(2 * time.Minute), Requests: 1, Tokens: Tokens{Input: 7}},
	}
	if !reflect.DeepEqual(got[1], want) {
		t.Fatalf("buckets after watermark = %+v, want %+v", got[1], want)
	}

	if empty := queryBuckets(t, handle, svc, nil, from, to, time.Minute); empty == nil || len(empty) != 0 {
		t.Fatalf("empty session list = %v, want non-nil empty map", empty)
	}
	if empty := queryBuckets(t, handle, svc, []session.SessionID{1}, to, from, time.Minute); empty == nil || len(empty) != 0 {
		t.Fatalf("inverted range = %v, want non-nil empty map", empty)
	}
	if empty := queryBuckets(t, handle, svc, []session.SessionID{1}, from, from, time.Minute); empty == nil || len(empty) != 0 {
		t.Fatalf("equal range = %v, want non-nil empty map", empty)
	}
	for _, width := range []time.Duration{0, -time.Second} {
		if _, err := svc.Buckets(handle, []session.SessionID{1}, from, to, width); err == nil {
			t.Fatalf("Buckets width %s succeeded, want invalid-argument", width)
		} else if code, ok := apperr.CodeOf(err); !ok || code != apperr.InvalidArgument {
			t.Fatalf("Buckets width %s error = %v, want invalid-argument", width, err)
		}
	}
}

// TestBucketsWithRawSinceUsesExplicitCutoff checks that BucketsWithRawSince
// applies the supplied cutoff instead of the stored cleanup watermark.
func TestBucketsWithRawSinceUsesExplicitCutoff(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	from := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	to := from.Add(5 * time.Minute)
	now := from.Add(2 * time.Hour)
	seedWatermarkRow(t, handle, from.Add(80*time.Second))
	svc := newReplayTestService(handle, now, 24*time.Hour)
	runID := insertRunRow(t, handle, 1, from)
	insertReplayEvent(t, handle, runID, 1, 1, "api_request", from.Add(60*time.Second), from, `{}`)
	insertReplayEvent(t, handle, runID, 1, 2, "api_request", from.Add(85*time.Second), from, `{"input_tokens":5}`)
	insertReplayEvent(t, handle, runID, 1, 3, "api_request", from.Add(150*time.Second), from, `{"input_tokens":7}`)

	got, err := svc.BucketsWithRawSince(handle, []session.SessionID{1}, from, to, time.Minute, from)
	if err != nil {
		t.Fatalf("BucketsWithRawSince: %v", err)
	}
	want := []Bucket{
		{Start: from.Add(time.Minute), Requests: 2, Tokens: Tokens{Input: 5}},
		{Start: from.Add(2 * time.Minute), Requests: 1, Tokens: Tokens{Input: 7}},
	}
	if !reflect.DeepEqual(got[1], want) {
		t.Fatalf("buckets with cutoff from = %+v, want %+v", got[1], want)
	}

	got, err = svc.BucketsWithRawSince(handle, []session.SessionID{1}, from, to, time.Minute, from.Add(90*time.Second))
	if err != nil {
		t.Fatalf("BucketsWithRawSince later cutoff: %v", err)
	}
	wantLater := []Bucket{
		{Start: from.Add(2 * time.Minute), Requests: 1, Tokens: Tokens{Input: 7}},
	}
	if !reflect.DeepEqual(got[1], wantLater) {
		t.Fatalf("buckets with later cutoff = %+v, want %+v", got[1], wantLater)
	}
}

// TestBucketsDecodeErrors checks that undecodable event or point attributes
// return an error naming the offending record.
func TestBucketsDecodeErrors(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	now := from.Add(2 * time.Hour)

	t.Run("event attrs", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, from)
		insertReplayEvent(t, handle, runID, 1, 1, "api_request", from.Add(30*time.Second), from, `{"model":"ok"}`)
		corruptID := insertReplayEvent(t, handle, runID, 1, 2, "api_request", from.Add(time.Minute), from, `{`)
		svc := newReplayTestService(handle, now, 24*time.Hour)
		_, err := svc.Buckets(handle, []session.SessionID{1}, from, to, time.Minute)
		if err == nil {
			t.Fatal("Buckets with invalid event attrs succeeded, want error")
		}
		if want := fmt.Sprintf("event %d", corruptID); !strings.Contains(err.Error(), want) {
			t.Fatalf("Buckets invalid event attrs error = %v, want %q", err, want)
		}
	})

	t.Run("point attrs", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, from)
		insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from, from.Add(30*time.Second), 1, `{"type":"user"}`)
		corruptID := insertReplayPoint(t, handle, runID, 1, "claude_code.active_time.total", from, from.Add(time.Minute), 2, `{`)
		svc := newReplayTestService(handle, now, 24*time.Hour)
		_, err := svc.Buckets(handle, []session.SessionID{1}, from, to, time.Minute)
		if err == nil {
			t.Fatal("Buckets with invalid point attrs succeeded, want error")
		}
		if want := fmt.Sprintf("point %d", corruptID); !strings.Contains(err.Error(), want) {
			t.Fatalf("Buckets invalid point attrs error = %v, want %q", err, want)
		}
	})
}

// TestDailySummariesTokensAndRanges checks that Daily aggregates counts and
// token types over inclusive, unbounded and inverted day ranges.
func TestDailySummariesTokensAndRanges(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	svc := newReplayTestService(handle, now, 24*time.Hour)

	insertReplayDaily(t, handle, dailyRow{
		SessionID: 1, Day: "2026-12-17", ActiveUserSeconds: 10.5, ActiveCLISeconds: 4.5,
		APIRequests: 3, APIErrors: 1, APIRefusals: 9, ToolCalls: 5, ToolFailures: 2, Compactions: 1, Subagents: 2,
	})
	insertReplayDaily(t, handle, dailyRow{
		SessionID: 1, Day: "2026-12-16", ActiveUserSeconds: 1, ActiveCLISeconds: 2,
		APIRequests: 1, ToolCalls: 1,
	})
	insertReplayDaily(t, handle, dailyRow{SessionID: 1, Day: "2026-12-18", APIRequests: 7})
	insertReplayDaily(t, handle, dailyRow{SessionID: 2, Day: "2026-12-17", APIRequests: 4})

	insertReplayToken(t, handle, 1, "2026-12-17", "model-a", "input", 10)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-a", "output", 20)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-a", "cache_read", 30)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-a", "cache_creation", 40)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-b", "input", 1)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-b", "output", 2)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-b", "cacheRead", 50)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-b", "cacheCreation", 60)
	insertReplayToken(t, handle, 1, "2026-12-17", "model-c", "unknown", 999)

	got := queryDaily(t, handle, svc, []session.SessionID{1, 1, 2, 3}, "2026-12-16", "2026-12-17")
	want := map[session.SessionID][]DaySummary{
		1: {
			{Day: "2026-12-16", ActiveSeconds: 3, Requests: 1, ToolCalls: 1},
			{
				Day:           "2026-12-17",
				ActiveSeconds: 15,
				Requests:      3,
				Errors:        1,
				ToolCalls:     5,
				ToolFailures:  2,
				Compactions:   1,
				Subagents:     2,
				Tokens:        Tokens{Input: 11, Output: 22, CacheRead: 80, CacheCreation: 100},
			},
		},
		2: {{Day: "2026-12-17", Requests: 4}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Daily = %+v, want %+v", got, want)
	}

	cases := []struct {
		name      string
		from, to  Day
		sessions  []session.SessionID
		wantDays  []Day
		wantEmpty bool
	}{
		{name: "unbounded upper", from: "2026-12-17", to: "", sessions: []session.SessionID{1}, wantDays: []Day{"2026-12-17", "2026-12-18"}},
		{name: "unbounded lower", from: "", to: "2026-12-16", sessions: []session.SessionID{1}, wantDays: []Day{"2026-12-16"}},
		{name: "both unbounded", from: "", to: "", sessions: []session.SessionID{1}, wantDays: []Day{"2026-12-16", "2026-12-17", "2026-12-18"}},
		{name: "single day", from: "2026-12-17", to: "2026-12-17", sessions: []session.SessionID{1}, wantDays: []Day{"2026-12-17"}},
		{name: "inverted", from: "2026-12-18", to: "2026-12-16", sessions: []session.SessionID{1}, wantEmpty: true},
		{name: "empty sessions", from: "", to: "", sessions: nil, wantEmpty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := queryDaily(t, handle, svc, tc.sessions, tc.from, tc.to)
			if result == nil {
				t.Fatal("Daily returned nil map")
			}
			if tc.wantEmpty {
				if len(result) != 0 {
					t.Fatalf("Daily = %+v, want empty map", result)
				}
				return
			}
			days := make([]Day, 0)
			for _, summary := range result[1] {
				days = append(days, summary.Day)
			}
			if !reflect.DeepEqual(days, tc.wantDays) {
				t.Fatalf("Daily days = %v, want %v", days, tc.wantDays)
			}
		})
	}
}

// TestDetailsFilteringOrderingAndPaging checks that Details keeps only replay
// events, decodes attributes and continues with the returned cursor.
func TestDetailsFilteringOrderingAndPaging(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(6 * time.Second)
	svc := newReplayTestService(handle, base.Add(24*time.Hour), 24*time.Hour)
	runID := insertRunRow(t, handle, 1, base)
	received := base.Add(time.Hour)

	insertReplayEvent(t, handle, runID, 1, 1, "compaction", base, received, `{}`)
	id2 := insertReplayEvent(t, handle, runID, 1, 2, "api_request", base, received, `{"model":"m","input_tokens":7}`)
	id3 := insertReplayEvent(t, handle, runID, 1, 3, "tool_result", base, received, `{"tool_name":"Bash","success":false}`)
	insertReplayEvent(t, handle, runID, 1, 4, "api_refusal", base.Add(time.Second), received, `{}`)
	id5 := insertReplayEvent(t, handle, runID, 1, 5, "api_error", base.Add(2*time.Second), received, `{"status_code":500}`)
	id6 := insertReplayEvent(t, handle, runID, 1, 6, "tool_result", base.Add(3*time.Second), received, `{"tool_name":"Read","success":true}`)
	id7 := insertReplayEvent(t, handle, runID, 1, 7, "api_request", base.Add(4*time.Second), received, `{"model":"m2"}`)
	insertReplayEvent(t, handle, runID, 1, 8, "api_request", to, received, `{"model":"boundary"}`)

	first, next, err := queryDetails(t, handle, svc, 1, from, to, nil, 2)
	if err != nil {
		t.Fatalf("Details page 1: %v", err)
	}
	if len(first) != 2 || first[0].ID != id2 || first[1].ID != id3 {
		t.Fatalf("page 1 = %+v, want ids %d,%d", first, id2, id3)
	}
	if next == nil || !next.At.Equal(base) || next.ID != id3 {
		t.Fatalf("page 1 next = %+v, want {%v %d}", next, base, id3)
	}
	if first[0].Name != "api_request" || first[0].Attrs["model"] != "m" || first[0].Attrs["input_tokens"] != float64(7) {
		t.Fatalf("page 1 record = %+v, want decoded attrs", first[0])
	}
	if success, ok := first[1].Attrs["success"].(bool); !ok || success {
		t.Fatalf("tool_result attrs = %+v, want success false", first[1].Attrs)
	}

	second, next, err := queryDetails(t, handle, svc, 1, from, to, next, 2)
	if err != nil {
		t.Fatalf("Details page 2: %v", err)
	}
	if len(second) != 2 || second[0].ID != id5 || second[1].ID != id6 {
		t.Fatalf("page 2 = %+v, want ids %d,%d", second, id5, id6)
	}
	if next == nil || !next.At.Equal(base.Add(3*time.Second)) || next.ID != id6 {
		t.Fatalf("page 2 next = %+v", next)
	}

	third, next, err := queryDetails(t, handle, svc, 1, from, to, next, 2)
	if err != nil {
		t.Fatalf("Details page 3: %v", err)
	}
	if len(third) != 1 || third[0].ID != id7 || next != nil {
		t.Fatalf("page 3 = (%+v, %+v), want id %d and nil next", third, next, id7)
	}
	for _, record := range append(append(first, second...), third...) {
		if record.Name == "compaction" || record.Name == "api_refusal" || record.Name == "unknown" {
			t.Fatalf("unexpected detail record: %+v", record)
		}
		if record.At.Location() != time.UTC {
			t.Errorf("record at location = %v, want UTC", record.At.Location())
		}
	}

	_, nilNext, err := queryDetails(t, handle, svc, 1, from, to, nil, 10)
	if err != nil || nilNext != nil {
		t.Fatalf("single page = (next %+v, err %v), want nil next", nilNext, err)
	}
	empty, emptyNext, err := queryDetails(t, handle, svc, 99, from, to, nil, 10)
	if err != nil || empty == nil || len(empty) != 0 || emptyNext != nil {
		t.Fatalf("empty Details = (%#v, %+v, %v), want non-nil empty slice", empty, emptyNext, err)
	}
}

// TestDetailsOrderingTiesAndCursorPaging checks Details ordering by at then event
// ID, strictly-after cursor paging across equal timestamps, and the next cursor
// only when more rows remain.
func TestDetailsOrderingTiesAndCursorPaging(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	from := base
	to := base.Add(10 * time.Second)
	svc := newReplayTestService(handle, base.Add(24*time.Hour), 24*time.Hour)
	runID := insertRunRow(t, handle, 1, base)
	received := base.Add(time.Hour)

	insertReplayEventWithID(t, handle, 20, runID, 1, 1, "api_request", base, received, `{}`)
	insertReplayEventWithID(t, handle, 10, runID, 1, 2, "api_error", base, received, `{}`)
	insertReplayEventWithID(t, handle, 40, runID, 1, 3, "tool_result", base.Add(time.Second), received, `{}`)
	insertReplayEventWithID(t, handle, 30, runID, 1, 4, "api_request", base.Add(time.Second), received, `{}`)
	insertReplayEventWithID(t, handle, 5, runID, 1, 5, "api_error", base.Add(2*time.Second), received, `{}`)

	all, next, err := queryDetails(t, handle, svc, 1, from, to, nil, 10)
	if err != nil {
		t.Fatalf("Details all: %v", err)
	}
	if want := []int64{10, 20, 30, 40, 5}; !reflect.DeepEqual(replayRecordIDs(all), want) {
		t.Fatalf("Details IDs = %v, want %v", replayRecordIDs(all), want)
	}
	if next != nil {
		t.Fatalf("Details next for complete result = %+v, want nil", next)
	}

	afterTie, afterNext, err := queryDetails(t, handle, svc, 1, from, to, &Cursor{At: base, ID: 10}, 10)
	if err != nil {
		t.Fatalf("Details after tie cursor: %v", err)
	}
	if want := []int64{20, 30, 40, 5}; !reflect.DeepEqual(replayRecordIDs(afterTie), want) {
		t.Fatalf("Details after cursor {base,10} IDs = %v, want %v", replayRecordIDs(afterTie), want)
	}
	if afterNext != nil {
		t.Fatalf("Details after tie cursor next = %+v, want nil", afterNext)
	}

	first, cursor1, err := queryDetails(t, handle, svc, 1, from, to, nil, 3)
	if err != nil {
		t.Fatalf("Details page 1: %v", err)
	}
	if want := []int64{10, 20, 30}; !reflect.DeepEqual(replayRecordIDs(first), want) {
		t.Fatalf("page 1 IDs = %v, want %v", replayRecordIDs(first), want)
	}
	if cursor1 == nil || !cursor1.At.Equal(base.Add(time.Second)) || cursor1.ID != 30 {
		t.Fatalf("page 1 cursor = %+v, want {%v 30}", cursor1, base.Add(time.Second))
	}
	second, cursor2, err := queryDetails(t, handle, svc, 1, from, to, cursor1, 3)
	if err != nil {
		t.Fatalf("Details page 2: %v", err)
	}
	if want := []int64{40, 5}; !reflect.DeepEqual(replayRecordIDs(second), want) {
		t.Fatalf("page 2 IDs = %v, want %v", replayRecordIDs(second), want)
	}
	if cursor2 != nil {
		t.Fatalf("page 2 cursor = %+v, want nil", cursor2)
	}

	exact, exactCursor, err := queryDetails(t, handle, svc, 1, base, base.Add(time.Second), nil, 2)
	if err != nil {
		t.Fatalf("Details exact limit: %v", err)
	}
	if want := []int64{10, 20}; !reflect.DeepEqual(replayRecordIDs(exact), want) {
		t.Fatalf("exact-limit IDs = %v, want %v", replayRecordIDs(exact), want)
	}
	if exactCursor != nil {
		t.Fatalf("exact-limit cursor = %+v, want nil", exactCursor)
	}

	more, moreCursor, err := queryDetails(t, handle, svc, 1, base, base.Add(time.Second), nil, 1)
	if err != nil {
		t.Fatalf("Details exact limit with more rows: %v", err)
	}
	if want := []int64{10}; !reflect.DeepEqual(replayRecordIDs(more), want) {
		t.Fatalf("one-row page IDs = %v, want %v", replayRecordIDs(more), want)
	}
	if moreCursor == nil || !moreCursor.At.Equal(base) || moreCursor.ID != 10 {
		t.Fatalf("one-row page cursor = %+v, want {%v 10}", moreCursor, base)
	}
}

// TestDetailsFromBoundary checks that Details excludes matching rows between
// RawSince and from and includes rows exactly at from.
func TestDetailsFromBoundary(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(time.Hour)
	now := base.Add(2 * time.Hour)
	svc := newReplayTestService(handle, now, 6*time.Hour)
	runID := insertRunRow(t, handle, 1, base)
	received := base
	insertReplayEvent(t, handle, runID, 1, 1, "api_request", from.Add(-2*time.Hour), received, `{"model":"before-raw-lower"}`)
	insertReplayEvent(t, handle, runID, 1, 2, "api_request", from.Add(-30*time.Minute), received, `{"model":"before-from"}`)
	boundary := insertReplayEvent(t, handle, runID, 1, 3, "api_request", from, received, `{"model":"at-from"}`)
	inside := insertReplayEvent(t, handle, runID, 1, 4, "api_error", base, received, `{"status_code":500}`)
	insertReplayEvent(t, handle, runID, 1, 5, "api_request", to, received, `{"model":"at-to"}`)

	got, next, err := queryDetails(t, handle, svc, 1, from, to, nil, 10)
	if err != nil {
		t.Fatalf("Details from boundary: %v", err)
	}
	if want := []int64{boundary, inside}; !reflect.DeepEqual(replayRecordIDs(got), want) {
		t.Fatalf("Details IDs = %v, want %v", replayRecordIDs(got), want)
	}
	if next != nil {
		t.Fatalf("Details next = %+v, want nil", next)
	}
}

// TestDetailsRawSinceValidationAndAttrsErrors checks watermark truncation, range
// and limit validation, and attribute decode errors in Details.
func TestDetailsRawSinceValidationAndAttrsErrors(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	to := base.Add(time.Minute)
	now := base.Add(24 * time.Hour)
	seedWatermarkRow(t, handle, base.Add(20*time.Second))
	svc := newReplayTestService(handle, now, 24*time.Hour)
	runID := insertRunRow(t, handle, 1, base)
	insertReplayEvent(t, handle, runID, 1, 1, "api_request", base.Add(10*time.Second), base, `{"model":"old"}`)
	id2 := insertReplayEvent(t, handle, runID, 1, 2, "api_request", base.Add(20*time.Second), base, `{"model":"cutoff"}`)
	id3 := insertReplayEvent(t, handle, runID, 1, 3, "api_request", base.Add(30*time.Second), base, `{"model":"new"}`)
	got, next, err := queryDetails(t, handle, svc, 1, base, to, nil, 10)
	if err != nil || next != nil || len(got) != 2 || got[0].ID != id2 || got[1].ID != id3 {
		t.Fatalf("Details after watermark = (%+v, %+v, %v), want ids %d,%d", got, next, err, id2, id3)
	}

	empty, next, err := queryDetails(t, handle, svc, 1, to, base, nil, 10)
	if err != nil || empty == nil || len(empty) != 0 || next != nil {
		t.Fatalf("inverted Details = (%#v, %+v, %v), want non-nil empty slice", empty, next, err)
	}
	for _, limit := range []int{0, -1} {
		_, _, limitErr := queryDetails(t, handle, svc, 1, base, to, nil, limit)
		if code, ok := apperr.CodeOf(limitErr); !ok || code != apperr.InvalidArgument {
			t.Fatalf("Details limit %d error = %v, want invalid-argument", limit, limitErr)
		}
	}

	t.Run("attrs decode failure", func(t *testing.T) {
		badHandle := openTelemetryTestDB(t)
		badRun := insertRunRow(t, badHandle, 1, base)
		insertReplayEvent(t, badHandle, badRun, 1, 1, "api_request", base.Add(30*time.Second), base, `not-json`)
		badSvc := newReplayTestService(badHandle, now, 24*time.Hour)
		if _, _, err := badSvc.Details(badHandle, 1, base, to, nil, 10); err == nil {
			t.Fatal("Details with invalid attrs succeeded, want error")
		}
	})
}

// TestDropsRangeAndOrdering checks that Drops applies inclusive, unbounded and
// inverted day ranges and orders results by day and reason.
func TestDropsRangeAndOrdering(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	svc := newReplayTestService(handle, time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC), 24*time.Hour)
	insertReplayDrop(t, handle, "2026-12-17", "write-failed", 3)
	insertReplayDrop(t, handle, "2026-12-17", "queue-full", 2)
	insertReplayDrop(t, handle, "2026-12-16", "rate-limited", 1)
	insertReplayDrop(t, handle, "2026-12-18", "queue-full", 4)

	got := queryDrops(t, handle, svc, "2026-12-16", "2026-12-17")
	want := []DayDrops{
		{Day: "2026-12-16", Reason: "rate-limited", Count: 1},
		{Day: "2026-12-17", Reason: "queue-full", Count: 2},
		{Day: "2026-12-17", Reason: "write-failed", Count: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Drops = %+v, want %+v", got, want)
	}
	if got := queryDrops(t, handle, svc, "", ""); len(got) != 4 || got[3].Day != "2026-12-18" {
		t.Fatalf("unbounded Drops = %+v, want all four sorted", got)
	}
	if got := queryDrops(t, handle, svc, "2026-12-18", "2026-12-16"); got == nil || len(got) != 0 {
		t.Fatalf("inverted Drops = %#v, want non-nil empty slice", got)
	}
	if got := queryDrops(t, handle, svc, "2026-12-20", "2026-12-21"); got == nil || len(got) != 0 {
		t.Fatalf("empty Drops = %#v, want non-nil empty slice", got)
	}
}

// TestReplayReadsEmptyInputsAndCallerTransaction checks empty replay read
// results and that reads run inside the caller's transaction without committing.
func TestReplayReadsEmptyInputsAndCallerTransaction(t *testing.T) {
	t.Parallel()
	empty := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	svc := newReplayTestService(empty, base.Add(time.Hour), 24*time.Hour)

	if got := queryBuckets(t, empty, svc, nil, base, base.Add(time.Hour), time.Minute); got == nil || len(got) != 0 {
		t.Fatalf("Buckets empty input = %#v, want non-nil empty map", got)
	}
	if got := queryDaily(t, empty, svc, nil, "", ""); got == nil || len(got) != 0 {
		t.Fatalf("Daily empty input = %#v, want non-nil empty map", got)
	}
	records, next, err := queryDetails(t, empty, svc, 1, base, base.Add(time.Hour), nil, 10)
	if err != nil || records == nil || len(records) != 0 || next != nil {
		t.Fatalf("Details empty database = (%#v, %+v, %v), want non-nil empty slice", records, next, err)
	}
	if got := queryDrops(t, empty, svc, "", ""); got == nil || len(got) != 0 {
		t.Fatalf("Drops empty database = %#v, want non-nil empty slice", got)
	}

	handle := openTelemetryTestDB(t)
	txSvc := newReplayTestService(handle, base.Add(time.Hour), 24*time.Hour)
	sentinel := errors.New("rollback replay reads")
	unexpected := errors.New("unexpected replay read result")
	err = dbtx.Write(t.Context(), handle, func(tx *gorm.DB) error {
		runID := insertRunRow(t, tx, 1, base)
		insertReplayEvent(t, tx, runID, 1, 1, "api_request", base.Add(time.Minute), base, `{"input_tokens":4}`)
		insertReplayPoint(t, tx, runID, 1, "claude_code.active_time.total", base, base.Add(time.Minute), 2, `{}`)
		insertReplayDaily(t, tx, dailyRow{SessionID: 1, Day: "2026-12-17", APIRequests: 2})
		insertReplayToken(t, tx, 1, "2026-12-17", "m", "input", 5)
		insertReplayDrop(t, tx, "2026-12-17", "queue-full", 1)

		buckets, readErr := txSvc.Buckets(tx, []session.SessionID{1}, base, base.Add(time.Hour), time.Minute)
		if readErr != nil || len(buckets[1]) != 1 || buckets[1][0].Requests != 1 || buckets[1][0].ActiveSeconds != 2 {
			return unexpected
		}
		days, readErr := txSvc.Daily(tx, []session.SessionID{1}, "2026-12-17", "2026-12-17")
		if readErr != nil || len(days[1]) != 1 || days[1][0].Tokens.Input != 5 {
			return unexpected
		}
		details, _, readErr := txSvc.Details(tx, 1, base, base.Add(time.Hour), nil, 10)
		if readErr != nil || len(details) != 1 || details[0].Attrs["input_tokens"] != float64(4) {
			return unexpected
		}
		drops, readErr := txSvc.Drops(tx, "2026-12-17", "2026-12-17")
		if readErr != nil || len(drops) != 1 || drops[0].Count != 1 {
			return unexpected
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("caller transaction error = %v, want %v", err, sentinel)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 0 {
		t.Fatalf("events after rollback = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_drops"); got != 0 {
		t.Fatalf("drops after rollback = %d, want 0", got)
	}
}

// TestBucketsFractionalBoundariesAndWholeSecondWidths checks exact per-bucket
// counts and tokens around fractional from times, including width-1ns in
// bucket 0 and width in bucket 1, widths not dividing a day, sub-second widths,
// cached attribute values shared by different event names, and string token
// attributes remaining ignored in bucket token sums.
func TestBucketsFractionalBoundariesAndWholeSecondWidths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		width time.Duration
	}{
		{name: "minute", width: time.Minute},
		{name: "five minutes", width: 5 * time.Minute},
		{name: "hour", width: time.Hour},
		{name: "seven seconds", width: 7 * time.Second},
		{name: "half second", width: 500 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handle := openTelemetryTestDB(t)
			from := time.Date(2026, 12, 17, 10, 0, 30, 500_000_000, time.UTC)
			to := from.Add(3 * tc.width)
			svc := newReplayTestService(handle, to.Add(time.Hour), 24*time.Hour)
			runID := insertRunRow(t, handle, 1, from)
			type sample struct {
				offset     time.Duration
				name       string
				attrs      string
				wantBucket int64
			}
			attrs := `{"input_tokens":"10","output_tokens":true,"cache_read_tokens":2.5,"cache_creation_tokens":3.5,"success":false}`
			samples := []sample{
				{offset: 0, name: "api_request", attrs: attrs, wantBucket: 0},
				{offset: time.Nanosecond, name: "tool_result", attrs: attrs, wantBucket: 0},
				{offset: tc.width - time.Nanosecond, name: "api_request", attrs: attrs, wantBucket: 0},
				{offset: tc.width, name: "api_request", attrs: `{"input_tokens":1,"output_tokens":2,"cache_read_tokens":3,"cache_creation_tokens":4}`, wantBucket: 1},
				{offset: 2*tc.width + tc.width/4, name: "api_request", attrs: attrs, wantBucket: 2},
				{offset: 2*tc.width + tc.width/2 - time.Nanosecond, name: "tool_result", attrs: attrs, wantBucket: 2},
			}
			if samples[2].offset != tc.width-time.Nanosecond || samples[2].wantBucket != 0 ||
				samples[3].offset != tc.width || samples[3].wantBucket != 1 {
				t.Fatalf("boundary samples = %+v, want width-1ns in bucket 0 and width in bucket 1", samples[2:4])
			}
			for i, s := range samples {
				insertReplayEvent(t, handle, runID, 1, int64(i+1), s.name, from.Add(s.offset), from, s.attrs)
				if index := replayBucketIndex(from.Add(s.offset), from, tc.width); index != s.wantBucket {
					t.Errorf("sample %d offset %s index = %d, want %d", i, s.offset, index, s.wantBucket)
				}
			}
			got := queryBuckets(t, handle, svc, []session.SessionID{1}, from, to, tc.width)
			want := []Bucket{
				{
					Start: from, Requests: 2, ToolCalls: 1, ToolFailures: 1,
					Tokens: Tokens{CacheRead: 6, CacheCreation: 8},
				},
				{
					Start: from.Add(tc.width), Requests: 1,
					Tokens: Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
				},
				{
					Start: from.Add(2 * tc.width), Requests: 1, ToolCalls: 1, ToolFailures: 1,
					Tokens: Tokens{CacheRead: 3, CacheCreation: 4},
				},
			}
			if !reflect.DeepEqual(got[1], want) {
				t.Fatalf("buckets = %+v, want %+v", got[1], want)
			}
		})
	}
}

// TestBucketsWholeSecondFromBoundaries checks the simplified bucket
// expression for whole-second starts against replayBucketIndex at exact and
// fractional bucket boundaries.
func TestBucketsWholeSecondFromBoundaries(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	from := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	width := time.Minute
	to := from.Add(3 * width)
	svc := newReplayTestService(handle, to.Add(time.Hour), 24*time.Hour)
	runID := insertRunRow(t, handle, 1, from)
	offsets := []time.Duration{
		0,
		time.Nanosecond,
		width - time.Nanosecond,
		width,
		width + time.Nanosecond,
		2*width - time.Nanosecond,
		2 * width,
	}
	attrs := `{"input_tokens":1,"output_tokens":2,"cache_read_tokens":3,"cache_creation_tokens":4}`
	for i, offset := range offsets {
		insertReplayEvent(t, handle, runID, 1, int64(i+1), "api_request", from.Add(offset), from, attrs)
	}
	got := queryBuckets(t, handle, svc, []session.SessionID{1}, from, to, width)
	wantCounts := make(map[int64]int)
	for _, offset := range offsets {
		wantCounts[replayBucketIndex(from.Add(offset), from, width)]++
	}
	byIndex := make(map[int64]Bucket)
	for _, bucket := range got[1] {
		index := replayBucketIndex(bucket.Start, from, width)
		if byIndex[index].Requests != 0 {
			t.Fatalf("bucket index %d appears twice in %+v", index, got[1])
		}
		byIndex[index] = bucket
		if wantStart := from.Add(time.Duration(index) * width); !bucket.Start.Equal(wantStart) {
			t.Errorf("bucket index %d start = %s, want %s", index, bucket.Start, wantStart)
		}
	}
	if len(byIndex) != len(wantCounts) {
		t.Fatalf("buckets = %+v, want %d buckets", got[1], len(wantCounts))
	}
	for index, count := range wantCounts {
		bucket, ok := byIndex[index]
		if !ok {
			t.Errorf("missing bucket %d in %+v", index, got[1])
			continue
		}
		if bucket.Requests != count {
			t.Errorf("bucket %d requests = %d, want %d", index, bucket.Requests, count)
		}
		if bucket.Tokens.Input != int64(count) || bucket.Tokens.Output != int64(2*count) ||
			bucket.Tokens.CacheRead != int64(3*count) || bucket.Tokens.CacheCreation != int64(4*count) {
			t.Errorf("bucket %d tokens = %+v, want %d requests worth", index, bucket.Tokens, count)
		}
	}
}

// TestReplayToolSuccessParsing checks that replay buckets and daily summaries
// count failures for both boolean false and string "false" tool results and
// ignore missing or invalid success values.
func TestReplayToolSuccessParsing(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	day := Day(localDay(base))
	svc := newReplayTestService(handle, base.Add(2*time.Hour), 48*time.Hour)

	attrsList := []map[string]AttributeValue{
		{"tool_name": StringValue("Read"), "success": StringValue("true")},
		{"tool_name": StringValue("Read"), "success": StringValue("false")},
		{"tool_name": StringValue("Read")},
		{"tool_name": StringValue("Read"), "success": StringValue("TRUE")},
		{"tool_name": StringValue("Read"), "success": StringValue(" true ")},
		{"tool_name": StringValue("Read"), "success": StringValue("yes")},
		{"tool_name": StringValue("Read"), "success": StringValue("1")},
		{"tool_name": StringValue("Bash"), "success": BoolValue(true)},
		{"tool_name": StringValue("Bash"), "success": BoolValue(false)},
		{"tool_name": StringValue("Bash"), "success": StringValue("")},
	}
	events := make([]BatchEvent, 0, len(attrsList))
	for i, attrs := range attrsList {
		at := base.Add(time.Duration(i+1) * time.Second)
		events = append(events, makeBatchEvent(t, "key-1", 1, at, "tool_result", int64(i+1), at, attrs))
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)

	buckets := queryBuckets(t, handle, svc, []session.SessionID{1}, base, base.Add(time.Minute), time.Minute)
	if len(buckets[1]) != 1 {
		t.Fatalf("buckets = %+v, want 1 bucket", buckets[1])
	}
	if buckets[1][0].ToolCalls != 10 || buckets[1][0].ToolFailures != 2 {
		t.Fatalf("bucket tool calls/failures = (%d, %d), want (10, 2)", buckets[1][0].ToolCalls, buckets[1][0].ToolFailures)
	}
	days := queryDaily(t, handle, svc, []session.SessionID{1}, day, day)
	if len(days[1]) != 1 {
		t.Fatalf("daily summaries = %+v, want 1 day", days[1])
	}
	if days[1][0].ToolCalls != 10 || days[1][0].ToolFailures != 2 {
		t.Fatalf("day tool calls/failures = (%d, %d), want (10, 2)", days[1][0].ToolCalls, days[1][0].ToolFailures)
	}
}
