package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func seedLinkTokenRows(t testing.TB, handle *gorm.DB, rows []linkTokenRow) {
	t.Helper()
	for _, row := range rows {
		if err := handle.Exec(
			`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(row.LinkID), int64(row.SessionID), row.Day, row.Type, row.Tokens, row.Requests,
		).Error; err != nil {
			t.Fatalf("insert link token row %+v: %v", row, err)
		}
	}
}

func seedDailySplitRows(t testing.TB, handle *gorm.DB, rows []dailySplitRow) {
	t.Helper()
	for _, row := range rows {
		if err := handle.Exec(
			`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(row.SessionID), row.Day, row.Attributed, row.Type, row.Tokens, row.Requests,
		).Error; err != nil {
			t.Fatalf("insert daily split row %+v: %v", row, err)
		}
	}
}

func seedDailyRequests(t testing.TB, handle *gorm.DB, sid session.SessionID, day string, requests int64) {
	t.Helper()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := handle.Exec(
		`INSERT INTO telemetry_daily (session_id, day, first_at, last_at, api_requests) VALUES (?, ?, ?, ?, ?)`,
		int64(sid), day, at, at, requests,
	).Error; err != nil {
		t.Fatalf("insert daily row for session %d day %s: %v", sid, day, err)
	}
}

func seedDailyTools(t testing.TB, handle *gorm.DB, rows []dailyToolRow) {
	t.Helper()
	for _, row := range rows {
		if err := handle.Exec(
			`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(row.SessionID), row.Day, row.ToolName, row.Calls, row.Failures, row.DurationMS,
		).Error; err != nil {
			t.Fatalf("insert daily tool row %+v: %v", row, err)
		}
	}
}

func queryLinkTokens(t testing.TB, handle *gorm.DB, links []ledger.LinkID) map[ledger.LinkID]Tokens {
	t.Helper()
	svc := newService()
	var got map[ledger.LinkID]Tokens
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LinkTokens(tx, links)
		return queryErr
	})
	if err != nil {
		t.Fatalf("LinkTokens: %v", err)
	}
	return got
}

func queryLinkTokensByDay(t testing.TB, handle *gorm.DB, links []ledger.LinkID, from, to Day) map[Day]Tokens {
	t.Helper()
	svc := newService()
	var got map[Day]Tokens
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LinkTokensByDay(tx, links, from, to)
		return queryErr
	})
	if err != nil {
		t.Fatalf("LinkTokensByDay: %v", err)
	}
	return got
}

func querySessionUsage(t testing.TB, handle *gorm.DB, sessions []session.SessionID, from, to Day) map[session.SessionID]Usage {
	t.Helper()
	svc := newService()
	var got map[session.SessionID]Usage
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.SessionUsage(tx, sessions, from, to)
		return queryErr
	})
	if err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}
	return got
}

func querySessionTokensByDay(t testing.TB, handle *gorm.DB, sessions []session.SessionID, from, to Day) map[Day]AttributionTokens {
	t.Helper()
	svc := newService()
	var got map[Day]AttributionTokens
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.SessionTokensByDay(tx, sessions, from, to)
		return queryErr
	})
	if err != nil {
		t.Fatalf("SessionTokensByDay: %v", err)
	}
	return got
}

// TestReadsEmptyInputsAndInvertedRanges checks that empty input and inverted ranges return empty maps without querying.
func TestReadsEmptyInputsAndInvertedRanges(t *testing.T) {
	t.Parallel()
	empty := dbtest.Open(t)
	svc := newService()

	err := dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		checkEmpty := func(name string, got any, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			value := reflect.ValueOf(got)
			if value.IsNil() || value.Len() != 0 {
				t.Fatalf("%s = %v, want non-nil empty map", name, got)
			}
		}
		var err error

		var links map[ledger.LinkID]Tokens
		links, err = svc.LinkTokens(tx, nil)
		checkEmpty("LinkTokens(nil)", links, err)
		links, err = svc.LinkTokens(tx, []ledger.LinkID{})
		checkEmpty("LinkTokens(empty)", links, err)

		var byDay map[Day]Tokens
		byDay, err = svc.LinkTokensByDay(tx, nil, "", "")
		checkEmpty("LinkTokensByDay(nil)", byDay, err)
		byDay, err = svc.LinkTokensByDay(tx, []ledger.LinkID{}, "", "")
		checkEmpty("LinkTokensByDay(empty)", byDay, err)
		byDay, err = svc.LinkTokensByDay(tx, []ledger.LinkID{1}, "2026-12-18", "2026-12-17")
		checkEmpty("LinkTokensByDay(inverted)", byDay, err)

		var usage map[session.SessionID]Usage
		usage, err = svc.SessionUsage(tx, nil, "", "")
		checkEmpty("SessionUsage(nil)", usage, err)
		usage, err = svc.SessionUsage(tx, []session.SessionID{}, "", "")
		checkEmpty("SessionUsage(empty)", usage, err)
		usage, err = svc.SessionUsage(tx, []session.SessionID{1}, "2026-12-18", "2026-12-17")
		checkEmpty("SessionUsage(inverted)", usage, err)

		var tokensByDay map[Day]AttributionTokens
		tokensByDay, err = svc.SessionTokensByDay(tx, nil, "", "")
		checkEmpty("SessionTokensByDay(nil)", tokensByDay, err)
		tokensByDay, err = svc.SessionTokensByDay(tx, []session.SessionID{}, "", "")
		checkEmpty("SessionTokensByDay(empty)", tokensByDay, err)
		tokensByDay, err = svc.SessionTokensByDay(tx, []session.SessionID{1}, "2026-12-18", "2026-12-17")
		checkEmpty("SessionTokensByDay(inverted)", tokensByDay, err)
		return nil
	})
	if err != nil {
		t.Fatalf("read transaction: %v", err)
	}
}

// TestReadsLinkTokensAndByDay checks token sums, zero values, duplicate links, day ranges and zero-token request days.
func TestReadsLinkTokensAndByDay(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-16", 1, Tokens{Input: 5}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-17", 1, Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 2, "2026-12-17", 2, Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-18", 1, Tokens{Input: 100, Output: 200, CacheCreation: 400}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-19", 1, Tokens{Input: 7, Output: 8}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(8, 1, "2026-12-17", 3, Tokens{Input: 1000}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(11, 1, "2026-12-20", 1, Tokens{}))

	gotTokens := queryLinkTokens(t, handle, []ledger.LinkID{7, 8, 9, 7, 11})
	wantTokens := map[ledger.LinkID]Tokens{
		7:  {Input: 123, Output: 230, CacheRead: 33, CacheCreation: 444},
		8:  {Input: 1000},
		9:  {},
		11: {},
	}
	if !reflect.DeepEqual(gotTokens, wantTokens) {
		t.Fatalf("LinkTokens = %+v, want %+v", gotTokens, wantTokens)
	}

	ranges := []struct {
		name  string
		links []ledger.LinkID
		from  Day
		to    Day
		want  map[Day]Tokens
	}{
		{
			name:  "inclusive both ends",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-17",
			to:    "2026-12-18",
			want: map[Day]Tokens{
				"2026-12-17": {Input: 1011, Output: 22, CacheRead: 33, CacheCreation: 44},
				"2026-12-18": {Input: 100, Output: 200, CacheCreation: 400},
			},
		},
		{
			name:  "single day inclusive",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-18",
			to:    "2026-12-18",
			want:  map[Day]Tokens{"2026-12-18": {Input: 100, Output: 200, CacheCreation: 400}},
		},
		{
			name:  "unbounded lower",
			links: []ledger.LinkID{7, 8},
			from:  "",
			to:    "2026-12-17",
			want: map[Day]Tokens{
				"2026-12-16": {Input: 5},
				"2026-12-17": {Input: 1011, Output: 22, CacheRead: 33, CacheCreation: 44},
			},
		},
		{
			name:  "unbounded upper",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-18",
			to:    "",
			want: map[Day]Tokens{
				"2026-12-18": {Input: 100, Output: 200, CacheCreation: 400},
				"2026-12-19": {Input: 7, Output: 8},
			},
		},
		{
			name:  "no bounds",
			links: []ledger.LinkID{7, 8},
			from:  "",
			to:    "",
			want: map[Day]Tokens{
				"2026-12-16": {Input: 5},
				"2026-12-17": {Input: 1011, Output: 22, CacheRead: 33, CacheCreation: 44},
				"2026-12-18": {Input: 100, Output: 200, CacheCreation: 400},
				"2026-12-19": {Input: 7, Output: 8},
			},
		},
		{
			name:  "outside stored days",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-20",
			to:    "2026-12-21",
			want:  map[Day]Tokens{},
		},
		{
			name:  "before stored days",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-01",
			to:    "2026-12-15",
			want:  map[Day]Tokens{},
		},
		{
			name:  "inverted range",
			links: []ledger.LinkID{7, 8},
			from:  "2026-12-18",
			to:    "2026-12-17",
			want:  map[Day]Tokens{},
		},
		{
			name:  "duplicate links not doubled",
			links: []ledger.LinkID{7, 7},
			from:  "",
			to:    "",
			want: map[Day]Tokens{
				"2026-12-16": {Input: 5},
				"2026-12-17": {Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44},
				"2026-12-18": {Input: 100, Output: 200, CacheCreation: 400},
				"2026-12-19": {Input: 7, Output: 8},
			},
		},
		{
			name:  "only requested link day appears",
			links: []ledger.LinkID{8},
			from:  "",
			to:    "",
			want:  map[Day]Tokens{"2026-12-17": {Input: 1000}},
		},
		{
			name:  "zero token request day appears",
			links: []ledger.LinkID{11},
			from:  "",
			to:    "",
			want:  map[Day]Tokens{"2026-12-20": {}},
		},
		{
			name:  "link without rows has no days",
			links: []ledger.LinkID{9},
			from:  "",
			to:    "",
			want:  map[Day]Tokens{},
		},
	}
	for _, tc := range ranges {
		t.Run(tc.name, func(t *testing.T) {
			if got := queryLinkTokensByDay(t, handle, tc.links, tc.from, tc.to); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("LinkTokensByDay(%v, %q, %q) = %+v, want %+v", tc.links, tc.from, tc.to, got, tc.want)
			}
		})
	}
}

// TestReadsRevokedLinkTokensRemain checks that tokens of a revoked link are still read.
func TestReadsRevokedLinkTokensRemain(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-17", 1, Tokens{Input: 10}))
	seedLinkTokenRows(t, handle, linkTokenRowsFor(8, 1, "2026-12-17", 1, Tokens{Input: 100}))

	table := linkTableFromLinks([]ledger.AgentLink{
		{ID: 7, Kind: ledger.LinkAgent, Ref: "a7"},
		{ID: 8, Kind: ledger.LinkAgent, Ref: "a8"},
	})
	data, err := json.Marshal(ledger.AgentLinkData{Kind: ledger.LinkAgent, Ref: "a8"})
	if err != nil {
		t.Fatalf("marshal link data: %v", err)
	}
	if err := applyLinkChange(table, ledger.Change{Kind: ledger.ChangeAgentUnlinked, Ref: 8, Data: data}); err != nil {
		t.Fatalf("apply unlink: %v", err)
	}
	if _, ok := table[linkKey{kind: ledger.LinkAgent, ref: "a8"}]; ok {
		t.Fatal("revoked link remains in the link table")
	}

	wantTokens := map[ledger.LinkID]Tokens{
		7: {Input: 10},
		8: {Input: 100},
	}
	if got := queryLinkTokens(t, handle, []ledger.LinkID{7, 8}); !reflect.DeepEqual(got, wantTokens) {
		t.Fatalf("LinkTokens = %+v, want %+v", got, wantTokens)
	}
	wantByDay := map[Day]Tokens{"2026-12-17": {Input: 110}}
	if got := queryLinkTokensByDay(t, handle, []ledger.LinkID{7, 8}, "2026-12-17", "2026-12-17"); !reflect.DeepEqual(got, wantByDay) {
		t.Fatalf("LinkTokensByDay = %+v, want %+v", got, wantByDay)
	}
	wantRevoked := map[Day]Tokens{"2026-12-17": {Input: 100}}
	if got := queryLinkTokensByDay(t, handle, []ledger.LinkID{8}, "", ""); !reflect.DeepEqual(got, wantRevoked) {
		t.Fatalf("LinkTokensByDay for revoked link = %+v, want %+v", got, wantRevoked)
	}
}

func seedSessionUsageData(t *testing.T, handle *gorm.DB) {
	t.Helper()
	seedDailyRequests(t, handle, 1, "2026-12-16", 1)
	seedDailyRequests(t, handle, 1, "2026-12-17", 2)
	seedDailyRequests(t, handle, 1, "2026-12-18", 3)
	seedDailyRequests(t, handle, 1, "2026-12-19", 4)
	seedDailyRequests(t, handle, 2, "2026-12-17", 7)
	seedDailyRequests(t, handle, 2, "2026-12-18", 1)

	splitRows := make([]dailySplitRow, 0)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-16", overhead, 10, Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-17", overhead, 10, Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-17", link, 10, Tokens{Input: 100, Output: 200, CacheRead: 300, CacheCreation: 400})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-17", unattributed, 10, Tokens{Input: 1000, Output: 2000, CacheRead: 3000, CacheCreation: 4000})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-18", overhead, 10, Tokens{})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-18", link, 10, Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8})...)
	splitRows = append(splitRows, dailySplitRowsFor(1, "2026-12-19", unattributed, 10, Tokens{Input: 9, Output: 10, CacheRead: 11, CacheCreation: 12})...)
	splitRows = append(splitRows, dailySplitRowsFor(2, "2026-12-17", link, 10, Tokens{Input: 50, Output: 60, CacheRead: 70, CacheCreation: 80})...)
	splitRows = append(splitRows, dailySplitRowsFor(2, "2026-12-17", unattributed, 10, Tokens{})...)
	seedDailySplitRows(t, handle, splitRows)

	seedDailyTools(t, handle, []dailyToolRow{
		{SessionID: 1, Day: "2026-12-17", ToolName: "Bash", Calls: 2, Failures: 1},
		{SessionID: 1, Day: "2026-12-17", ToolName: "Read", Calls: 1, Failures: 0},
		{SessionID: 1, Day: "2026-12-18", ToolName: "Bash", Calls: 3, Failures: 0},
		{SessionID: 1, Day: "2026-12-18", ToolName: "Write", Calls: 2, Failures: 1},
		{SessionID: 1, Day: "2026-12-19", ToolName: "Edit", Calls: 9, Failures: 9},
		{SessionID: 2, Day: "2026-12-17", ToolName: "Write", Calls: 4, Failures: 2},
		{SessionID: 2, Day: "2026-12-18", ToolName: "Bash", Calls: 1, Failures: 1},
	})

	seedLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, "2026-12-17", 10, Tokens{Input: 9999}))

	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	runID := insertRunRow(t, handle, 1, base)
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(runID), int64(1), "api_request", 1, base, base, `{}`,
	).Error; err != nil {
		t.Fatalf("insert raw api_request event: %v", err)
	}
}

// TestReadsSessionUsage checks session token buckets, request source, tool merging and missing sessions.
func TestReadsSessionUsage(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	seedSessionUsageData(t, handle)

	got := querySessionUsage(t, handle, []session.SessionID{1, 2, 3, 1}, "2026-12-17", "2026-12-18")
	want := map[session.SessionID]Usage{
		1: {
			Overhead:     Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
			Attributed:   Tokens{Input: 105, Output: 206, CacheRead: 307, CacheCreation: 408},
			Unattributed: Tokens{Input: 1000, Output: 2000, CacheRead: 3000, CacheCreation: 4000},
			Requests:     5,
			Tools: []ToolUse{
				{Name: "Bash", Calls: 5, Failures: 1},
				{Name: "Read", Calls: 1, Failures: 0},
				{Name: "Write", Calls: 2, Failures: 1},
			},
		},
		2: {
			Attributed: Tokens{Input: 50, Output: 60, CacheRead: 70, CacheCreation: 80},
			Requests:   8,
			Tools: []ToolUse{
				{Name: "Bash", Calls: 1, Failures: 1},
				{Name: "Write", Calls: 4, Failures: 2},
			},
		},
		3: {Tools: []ToolUse{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SessionUsage = %+v, want %+v", got, want)
	}
	if missing, ok := got[3]; !ok || missing.Tools == nil || len(missing.Tools) != 0 {
		t.Fatalf("session 3 usage = %+v (present=%v), want zero usage with non-nil empty tools", missing, ok)
	}

	day := Day("2026-12-17")
	groupInputs := map[string]int64{}
	groupTotals := map[string]int64{}
	for _, row := range readDailySplitRows(t, handle) {
		if row.SessionID != 1 || row.Day != string(day) {
			continue
		}
		groupTotals[row.Attributed] += row.Requests
		if row.Type == tokenTypeInput {
			groupInputs[row.Attributed] = row.Requests
			continue
		}
		if row.Requests != 0 {
			t.Fatalf("non-input split row carries requests: %+v", row)
		}
	}
	for _, attributed := range []string{overhead, link, unattributed} {
		if groupInputs[attributed] != 10 || groupTotals[attributed] != 10 {
			t.Fatalf("session 1 %s split requests on %s = input %d total %d, want 10 and 10",
				attributed, day, groupInputs[attributed], groupTotals[attributed])
		}
	}
	dayUsage := querySessionUsage(t, handle, []session.SessionID{1}, day, day)
	if dayUsage[1].Requests != 2 {
		t.Fatalf("session 1 requests on %s = %d, want 2 from telemetry_daily.api_requests, not the split requests",
			day, dayUsage[1].Requests)
	}
}

// TestReadsSessionUsageDateRanges checks inclusive day bounds, open bounds, inverted and empty ranges.
func TestReadsSessionUsageDateRanges(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	seedSessionUsageData(t, handle)

	cases := []struct {
		name string
		from Day
		to   Day
		want map[session.SessionID]Usage
	}{
		{
			name: "unbounded lower",
			from: "",
			to:   "2026-12-17",
			want: map[session.SessionID]Usage{
				1: {
					Overhead:     Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44},
					Attributed:   Tokens{Input: 100, Output: 200, CacheRead: 300, CacheCreation: 400},
					Unattributed: Tokens{Input: 1000, Output: 2000, CacheRead: 3000, CacheCreation: 4000},
					Requests:     3,
					Tools: []ToolUse{
						{Name: "Bash", Calls: 2, Failures: 1},
						{Name: "Read", Calls: 1, Failures: 0},
					},
				},
			},
		},
		{
			name: "unbounded upper",
			from: "2026-12-18",
			to:   "",
			want: map[session.SessionID]Usage{
				1: {
					Attributed:   Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8},
					Unattributed: Tokens{Input: 9, Output: 10, CacheRead: 11, CacheCreation: 12},
					Requests:     7,
					Tools: []ToolUse{
						{Name: "Bash", Calls: 3, Failures: 0},
						{Name: "Edit", Calls: 9, Failures: 9},
						{Name: "Write", Calls: 2, Failures: 1},
					},
				},
			},
		},
		{
			name: "no bounds",
			from: "",
			to:   "",
			want: map[session.SessionID]Usage{
				1: {
					Overhead:     Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44},
					Attributed:   Tokens{Input: 105, Output: 206, CacheRead: 307, CacheCreation: 408},
					Unattributed: Tokens{Input: 1009, Output: 2010, CacheRead: 3011, CacheCreation: 4012},
					Requests:     10,
					Tools: []ToolUse{
						{Name: "Bash", Calls: 5, Failures: 1},
						{Name: "Edit", Calls: 9, Failures: 9},
						{Name: "Read", Calls: 1, Failures: 0},
						{Name: "Write", Calls: 2, Failures: 1},
					},
				},
			},
		},
		{
			name: "inverted range",
			from: "2026-12-18",
			to:   "2026-12-17",
			want: map[session.SessionID]Usage{},
		},
		{
			name: "outside data",
			from: "2026-12-20",
			to:   "2026-12-21",
			want: map[session.SessionID]Usage{
				1: {Tools: []ToolUse{}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := querySessionUsage(t, handle, []session.SessionID{1}, tc.from, tc.to)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("SessionUsage(%q, %q) = %+v, want %+v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

// TestReadsSessionTokensByDay checks per-day attribution totals merged across sessions, unknown categories and day bounds.
func TestReadsSessionTokensByDay(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	var rows []dailySplitRow
	rows = append(rows, dailySplitRowsFor(1, "2026-12-16", overhead, 10, Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})...)
	rows = append(rows, dailySplitRowsFor(1, "2026-12-17", link, 10, Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40})...)
	rows = append(rows, dailySplitRowsFor(1, "2026-12-17", unattributed, 10, Tokens{Input: 100, Output: 200, CacheRead: 300, CacheCreation: 400})...)
	rows = append(rows, dailySplitRowsFor(2, "2026-12-16", unattributed, 10, Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8})...)
	rows = append(rows, dailySplitRowsFor(2, "2026-12-17", overhead, 10, Tokens{Input: 50, Output: 60, CacheRead: 70, CacheCreation: 80})...)
	rows = append(rows, dailySplitRowsFor(2, "2026-12-18", link, 10, Tokens{Input: 500, Output: 600, CacheRead: 700, CacheCreation: 800})...)
	rows = append(rows, dailySplitRowsFor(3, "2026-12-17", overhead, 10, Tokens{Input: 7777})...)
	rows = append(rows, dailySplitRowsFor(1, "2026-12-19", "unknown", 10, Tokens{Input: 9999, Output: 9999, CacheRead: 9999, CacheCreation: 9999})...)
	seedDailySplitRows(t, handle, rows)

	full := map[Day]AttributionTokens{
		"2026-12-16": {
			Overhead:     Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
			Unattributed: Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8},
		},
		"2026-12-17": {
			Overhead:     Tokens{Input: 50, Output: 60, CacheRead: 70, CacheCreation: 80},
			Attributed:   Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
			Unattributed: Tokens{Input: 100, Output: 200, CacheRead: 300, CacheCreation: 400},
		},
		"2026-12-18": {
			Attributed: Tokens{Input: 500, Output: 600, CacheRead: 700, CacheCreation: 800},
		},
	}

	cases := []struct {
		name     string
		sessions []session.SessionID
		from     Day
		to       Day
		want     map[Day]AttributionTokens
	}{
		{
			name:     "inclusive both ends with duplicate session",
			sessions: []session.SessionID{1, 2, 1},
			from:     "2026-12-16",
			to:       "2026-12-18",
			want:     full,
		},
		{
			name:     "unbounded lower",
			sessions: []session.SessionID{1, 2},
			from:     "",
			to:       "2026-12-17",
			want: map[Day]AttributionTokens{
				"2026-12-16": full["2026-12-16"],
				"2026-12-17": full["2026-12-17"],
			},
		},
		{
			name:     "unbounded upper",
			sessions: []session.SessionID{1, 2},
			from:     "2026-12-17",
			to:       "",
			want: map[Day]AttributionTokens{
				"2026-12-17": full["2026-12-17"],
				"2026-12-18": full["2026-12-18"],
			},
		},
		{
			name:     "no bounds omits unknown category and missing days",
			sessions: []session.SessionID{1, 2},
			from:     "",
			to:       "",
			want:     full,
		},
		{
			name:     "single requested session",
			sessions: []session.SessionID{2},
			from:     "",
			to:       "",
			want: map[Day]AttributionTokens{
				"2026-12-16": {Unattributed: Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8}},
				"2026-12-17": {Overhead: Tokens{Input: 50, Output: 60, CacheRead: 70, CacheCreation: 80}},
				"2026-12-18": {Attributed: Tokens{Input: 500, Output: 600, CacheRead: 700, CacheCreation: 800}},
			},
		},
		{
			name:     "inverted range",
			sessions: []session.SessionID{1, 2},
			from:     "2026-12-18",
			to:       "2026-12-16",
			want:     map[Day]AttributionTokens{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := querySessionTokensByDay(t, handle, tc.sessions, tc.from, tc.to)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("SessionTokensByDay(%v, %q, %q) = %+v, want %+v", tc.sessions, tc.from, tc.to, got, tc.want)
			}
		})
	}
}

// TestReadsRawTelemetryDeleted checks that the three reads are unchanged after raw telemetry tables are emptied.
func TestReadsRawTelemetryDeleted(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	day := Day(base.Format("2006-01-02"))
	links := linkTable{
		{kind: ledger.LinkAgent, ref: "a1"}:     7,
		{kind: ledger.LinkWorkflow, ref: "wf1"}: 8,
	}
	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, base, "api_request", 1, base.Add(time.Minute), attributionRequestAttrs("ok", "a1", "", "", Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40})),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 2, base.Add(2*time.Minute), attributionRequestAttrs("ok", "", "", "wf1", Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 3, base.Add(3*time.Minute), attributionRequestAttrs("ok", "", "", "", Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8})),
			makeBatchEvent(t, "key-1", 1, base, "api_request", 4, base.Add(4*time.Minute), attributionRequestAttrs("ok", "a_unknown", "", "", Tokens{Input: 9, Output: 10, CacheRead: 11, CacheCreation: 12})),
			makeBatchEvent(t, "key-1", 1, base, "tool_result", 5, base.Add(5*time.Minute), map[string]AttributeValue{
				"tool_name": StringValue("Bash"), "success": BoolValue(true), "duration_ms": DoubleValue(5),
			}),
		},
		Links: links,
	}
	mustStoreBatch(t, handle, batch, nil)

	wantLinkTokens := map[ledger.LinkID]Tokens{
		7: {Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
		8: {Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
	}
	wantByDay := map[Day]Tokens{day: {Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44}}
	wantUsage := map[session.SessionID]Usage{
		1: {
			Overhead:     Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8},
			Attributed:   Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44},
			Unattributed: Tokens{Input: 9, Output: 10, CacheRead: 11, CacheCreation: 12},
			Requests:     4,
			Tools:        []ToolUse{{Name: "Bash", Calls: 1, Failures: 0}},
		},
	}
	beforeLinkTokens := queryLinkTokens(t, handle, []ledger.LinkID{7, 8})
	beforeByDay := queryLinkTokensByDay(t, handle, []ledger.LinkID{7, 8}, day, day)
	beforeUsage := querySessionUsage(t, handle, []session.SessionID{1}, day, day)
	if !reflect.DeepEqual(beforeLinkTokens, wantLinkTokens) {
		t.Fatalf("LinkTokens before delete = %+v, want %+v", beforeLinkTokens, wantLinkTokens)
	}
	if !reflect.DeepEqual(beforeByDay, wantByDay) {
		t.Fatalf("LinkTokensByDay before delete = %+v, want %+v", beforeByDay, wantByDay)
	}
	if !reflect.DeepEqual(beforeUsage, wantUsage) {
		t.Fatalf("SessionUsage before delete = %+v, want %+v", beforeUsage, wantUsage)
	}
	if len(readEvents(t, handle)) != len(batch.Events) || len(readRuns(t, handle)) != 1 || len(readAgentRows(t, handle)) != 2 {
		t.Fatal("raw telemetry rows were not stored before deletion")
	}

	for _, table := range []string{"telemetry_events", "telemetry_points", "telemetry_agents", "telemetry_runs"} {
		if err := handle.Exec("DELETE FROM " + table).Error; err != nil {
			t.Fatalf("delete raw table %s: %v", table, err)
		}
	}
	if len(readEvents(t, handle)) != 0 || len(readRuns(t, handle)) != 0 || len(readAgentRows(t, handle)) != 0 {
		t.Fatal("raw telemetry rows remain after deletion")
	}

	afterLinkTokens := queryLinkTokens(t, handle, []ledger.LinkID{7, 8})
	afterByDay := queryLinkTokensByDay(t, handle, []ledger.LinkID{7, 8}, day, day)
	afterUsage := querySessionUsage(t, handle, []session.SessionID{1}, day, day)
	if !reflect.DeepEqual(afterLinkTokens, beforeLinkTokens) {
		t.Fatalf("LinkTokens after delete = %+v, want %+v", afterLinkTokens, beforeLinkTokens)
	}
	if !reflect.DeepEqual(afterByDay, beforeByDay) {
		t.Fatalf("LinkTokensByDay after delete = %+v, want %+v", afterByDay, beforeByDay)
	}
	if !reflect.DeepEqual(afterUsage, beforeUsage) {
		t.Fatalf("SessionUsage after delete = %+v, want %+v", afterUsage, beforeUsage)
	}
}

// TestReadsQueryFailure checks that query failures return errors for all three reads.
func TestReadsQueryFailure(t *testing.T) {
	t.Parallel()
	empty := dbtest.Open(t)
	svc := newService()

	var gotLinks map[ledger.LinkID]Tokens
	err := dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		gotLinks, queryErr = svc.LinkTokens(tx, []ledger.LinkID{1})
		return queryErr
	})
	if err == nil || gotLinks != nil {
		t.Fatalf("LinkTokens failure = (%v, %v), want nil result and error", gotLinks, err)
	}

	var gotByDay map[Day]Tokens
	err = dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		gotByDay, queryErr = svc.LinkTokensByDay(tx, []ledger.LinkID{1}, "2026-12-17", "2026-12-17")
		return queryErr
	})
	if err == nil || gotByDay != nil {
		t.Fatalf("LinkTokensByDay failure = (%v, %v), want nil result and error", gotByDay, err)
	}

	var gotUsage map[session.SessionID]Usage
	err = dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		gotUsage, queryErr = svc.SessionUsage(tx, []session.SessionID{1}, "2026-12-17", "2026-12-17")
		return queryErr
	})
	if err == nil || gotUsage != nil {
		t.Fatalf("SessionUsage failure = (%v, %v), want nil result and error", gotUsage, err)
	}

	var gotTokensByDay map[Day]AttributionTokens
	err = dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		gotTokensByDay, queryErr = svc.SessionTokensByDay(tx, []session.SessionID{1}, "2026-12-17", "2026-12-17")
		return queryErr
	})
	if err == nil || gotTokensByDay != nil {
		t.Fatalf("SessionTokensByDay failure = (%v, %v), want nil result and error", gotTokensByDay, err)
	}
}

// TestReadsCallerTransaction checks that reads see uncommitted rows in the caller transaction and never commit it.
func TestReadsCallerTransaction(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	svc := newService()
	day := Day("2026-12-17")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	sentinel := errors.New("rollback reads transaction")

	var gotLinks map[ledger.LinkID]Tokens
	var gotByDay map[Day]Tokens
	var gotUsage map[session.SessionID]Usage
	var gotTokensByDay map[Day]AttributionTokens
	err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		if err := tx.Exec(
			`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(7), int64(1), string(day), "input", 11, 1,
		).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(1), string(day), link, "input", 22, 1,
		).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO telemetry_daily (session_id, day, first_at, last_at, api_requests) VALUES (?, ?, ?, ?, ?)`,
			int64(1), string(day), at, at, 3,
		).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(1), string(day), "Bash", 2, 1, 0,
		).Error; err != nil {
			return err
		}

		var queryErr error
		gotLinks, queryErr = svc.LinkTokens(tx, []ledger.LinkID{7})
		if queryErr != nil {
			return queryErr
		}
		gotByDay, queryErr = svc.LinkTokensByDay(tx, []ledger.LinkID{7}, day, day)
		if queryErr != nil {
			return queryErr
		}
		gotUsage, queryErr = svc.SessionUsage(tx, []session.SessionID{1}, day, day)
		if queryErr != nil {
			return queryErr
		}
		gotTokensByDay, queryErr = svc.SessionTokensByDay(tx, []session.SessionID{1}, day, day)
		if queryErr != nil {
			return queryErr
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("write transaction error = %v, want %v", err, sentinel)
	}
	if want := map[ledger.LinkID]Tokens{7: {Input: 11}}; !reflect.DeepEqual(gotLinks, want) {
		t.Fatalf("LinkTokens in transaction = %+v, want %+v", gotLinks, want)
	}
	if want := map[Day]Tokens{day: {Input: 11}}; !reflect.DeepEqual(gotByDay, want) {
		t.Fatalf("LinkTokensByDay in transaction = %+v, want %+v", gotByDay, want)
	}
	wantUsage := map[session.SessionID]Usage{
		1: {
			Attributed: Tokens{Input: 22},
			Requests:   3,
			Tools:      []ToolUse{{Name: "Bash", Calls: 2, Failures: 1}},
		},
	}
	if !reflect.DeepEqual(gotUsage, wantUsage) {
		t.Fatalf("SessionUsage in transaction = %+v, want %+v", gotUsage, wantUsage)
	}
	wantTokensByDay := map[Day]AttributionTokens{day: {Attributed: Tokens{Input: 22}}}
	if !reflect.DeepEqual(gotTokensByDay, wantTokensByDay) {
		t.Fatalf("SessionTokensByDay in transaction = %+v, want %+v", gotTokensByDay, wantTokensByDay)
	}
	for _, table := range []string{"telemetry_link_tokens", "telemetry_daily_split", "telemetry_daily", "telemetry_daily_tools"} {
		if count := rowCount(t, handle, table); count != 0 {
			t.Fatalf("%s has %d rows after rollback, want 0", table, count)
		}
	}
}
