package stats

import (
	"bytes"
	"encoding/csv"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

var renderTestZone = time.FixedZone("UTC+8", 8*3600)

func renderTestLocal(t *testing.T) {
	t.Helper()
	old := time.Local
	time.Local = renderTestZone
	t.Cleanup(func() { time.Local = old })
}

func renderTestInt(v int) *int              { return &v }
func renderTestFloat(v float64) *float64    { return &v }
func renderTestString(v string) *string     { return &v }
func renderTestBool(v bool) *bool           { return &v }
func renderTestTime(v time.Time) *time.Time { return &v }
func renderTestStat(median, total *float64) Stat {
	return Stat{Median: median, Total: total}
}

func renderTestReport(t *testing.T) Report {
	t.Helper()
	renderTestLocal(t)
	loc := renderTestZone
	issue15 := "example/app#60"
	ended15 := time.Date(2026, 12, 5, 14, 30, 15, 0, loc)
	ended16 := time.Date(2026, 12, 7, 9, 0, 0, 0, loc)
	return Report{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []UnitRow{
			{
				Item: ItemView{
					ID:     15,
					Kind:   ledger.KindUnit,
					Title:  "Fix report",
					Issue:  &issue15,
					Status: "Landed",
				},
				Ended:   "landed",
				EndedAt: ended15,
				Plan: Plan{
					WorkItems:     renderTestInt(7),
					LongestChain:  renderTestInt(3),
					DeclaredItems: renderTestInt(7),
					CodeLines:     renderTestInt(1000),
				},
				Submitted: &Size{
					State:       ledger.SizeReady,
					Commits:     renderTestInt(2),
					Base:        renderTestString("abc123"),
					BaseDerived: renderTestBool(true),
					Code:        &SizeLines{Files: 12, Added: 820, Deleted: 160},
					Test:        &SizeLines{Files: 4, Added: 300, Deleted: 20},
					Docs:        &SizeLines{Files: 2, Added: 30, Deleted: 5},
					Generated:   &SizeLines{Files: 1, Added: 100, Deleted: 0},
				},
				Landed: &Size{
					State:       ledger.SizeReady,
					Commits:     renderTestInt(3),
					Base:        renderTestString("def456"),
					BaseDerived: renderTestBool(false),
					Code:        &SizeLines{Files: 13, Added: 850, Deleted: 170},
					Test:        &SizeLines{Files: 5, Added: 310, Deleted: 25},
					Docs:        &SizeLines{Files: 3, Added: 35, Deleted: 8},
					Generated:   &SizeLines{Files: 2, Added: 120, Deleted: 0},
				},
				Review: Review{Rounds: 2, ReturnedItems: 4, HandledItems: 4},
				Phases: []Phase{
					{Name: "submitted..approved", Seconds: 1.5, Count: 1},
					{Name: "started..submitted", Seconds: 14400, Count: 2},
				},
				Waits: Waits{
					Answer:   Wait{Seconds: 2400, Count: 1},
					Load:     Wait{Seconds: 1500.5, Count: 2},
					Conflict: Wait{Seconds: 0, Count: 0},
					External: Wait{Seconds: 0.25, Count: 1},
				},
				Blocked: Blocked{Start: 7200, Board: 0, Pending: 3600},
				Tokens: UnitTokens{
					Input:         1000,
					Output:        200,
					CacheRead:     300,
					CacheCreation: 400,
					Links:         2,
				},
			},
			{
				Item: ItemView{
					ID:     16,
					Kind:   ledger.KindUnit,
					Title:  `Wide, "quoted"`,
					Status: "Withdrawn",
				},
				Ended:     "withdrawn",
				EndedAt:   ended16,
				Submitted: nil,
				Landed: &Size{
					State: ledger.SizePending,
				},
			},
		},
		Summary: Summary{
			Counts: SummaryCounts{Landed: 3, Completed: 2, Withdrawn: 1},
			Plan: SummaryPlan{
				WorkItems:     renderTestStat(renderTestFloat(7), renderTestFloat(14)),
				LongestChain:  renderTestStat(renderTestFloat(3), renderTestFloat(6)),
				FirstBatch:    renderTestStat(renderTestFloat(4), renderTestFloat(8)),
				DeclaredItems: renderTestStat(renderTestFloat(7.5), renderTestFloat(15)),
				CodeLines:     renderTestStat(renderTestFloat(1000), renderTestFloat(2000)),
				Files:         renderTestStat(nil, nil),
			},
			Submitted: SizeSummary{
				Commits: renderTestStat(renderTestFloat(2), renderTestFloat(4)),
				Code: FileSummary{
					Files:   renderTestStat(renderTestFloat(10), renderTestFloat(20)),
					Added:   renderTestStat(renderTestFloat(400.5), renderTestFloat(801)),
					Deleted: renderTestStat(renderTestFloat(80), renderTestFloat(160)),
				},
				Test: FileSummary{
					Files:   renderTestStat(renderTestFloat(4), renderTestFloat(8)),
					Added:   renderTestStat(renderTestFloat(200), renderTestFloat(400)),
					Deleted: renderTestStat(renderTestFloat(20), renderTestFloat(40)),
				},
				Docs: FileSummary{
					Files:   renderTestStat(renderTestFloat(2), renderTestFloat(4)),
					Added:   renderTestStat(renderTestFloat(30), renderTestFloat(60)),
					Deleted: renderTestStat(renderTestFloat(5), renderTestFloat(10)),
				},
				Generated: FileSummary{
					Files:   renderTestStat(renderTestFloat(1), renderTestFloat(2)),
					Added:   renderTestStat(renderTestFloat(100), renderTestFloat(200)),
					Deleted: renderTestStat(renderTestFloat(0), renderTestFloat(0)),
				},
			},
			Landed: SizeSummary{
				Commits: renderTestStat(renderTestFloat(3), renderTestFloat(6)),
				Code: FileSummary{
					Files:   renderTestStat(renderTestFloat(11), renderTestFloat(22)),
					Added:   renderTestStat(renderTestFloat(450), renderTestFloat(900)),
					Deleted: renderTestStat(renderTestFloat(90), renderTestFloat(180)),
				},
				Test: FileSummary{
					Files:   renderTestStat(renderTestFloat(5), renderTestFloat(10)),
					Added:   renderTestStat(renderTestFloat(250), renderTestFloat(500)),
					Deleted: renderTestStat(renderTestFloat(25), renderTestFloat(50)),
				},
				Docs: FileSummary{
					Files:   renderTestStat(renderTestFloat(3), renderTestFloat(6)),
					Added:   renderTestStat(renderTestFloat(35), renderTestFloat(70)),
					Deleted: renderTestStat(renderTestFloat(8), renderTestFloat(16)),
				},
				Generated: FileSummary{
					Files:   renderTestStat(renderTestFloat(2), renderTestFloat(4)),
					Added:   renderTestStat(renderTestFloat(120), renderTestFloat(240)),
					Deleted: renderTestStat(renderTestFloat(0), renderTestFloat(0)),
				},
			},
			Review: SummaryReview{
				Rounds:        renderTestStat(renderTestFloat(2), renderTestFloat(4)),
				ReturnedItems: renderTestStat(renderTestFloat(4), renderTestFloat(8)),
				HandledItems:  renderTestStat(renderTestFloat(4), renderTestFloat(8)),
			},
			Phases: map[string]PhaseSummary{
				"zeta..omega": {
					Seconds: renderTestStat(renderTestFloat(10.5), renderTestFloat(21)),
					Count:   renderTestStat(renderTestFloat(1), renderTestFloat(2)),
				},
				"started..submitted": {
					Seconds: renderTestStat(renderTestFloat(14400), renderTestFloat(28800)),
					Count:   renderTestStat(renderTestFloat(2), renderTestFloat(4)),
				},
				"alpha..beta": {
					Seconds: renderTestStat(renderTestFloat(0.25), renderTestFloat(0.5)),
					Count:   renderTestStat(renderTestFloat(1), renderTestFloat(1)),
				},
			},
			Waits: SummaryWaits{
				Answer: WaitSummary{
					Seconds: renderTestStat(renderTestFloat(2400), renderTestFloat(4800)),
					Count:   renderTestStat(renderTestFloat(1), renderTestFloat(2)),
				},
				Load: WaitSummary{
					Seconds: renderTestStat(renderTestFloat(1500.5), renderTestFloat(3001)),
					Count:   renderTestStat(renderTestFloat(2), renderTestFloat(4)),
				},
				Conflict: WaitSummary{
					Seconds: renderTestStat(renderTestFloat(0), renderTestFloat(0)),
					Count:   renderTestStat(renderTestFloat(0), renderTestFloat(0)),
				},
				External: WaitSummary{
					Seconds: renderTestStat(renderTestFloat(0.25), renderTestFloat(0.5)),
					Count:   renderTestStat(renderTestFloat(1), renderTestFloat(2)),
				},
			},
			Blocked: SummaryBlocked{
				Start:   renderTestStat(renderTestFloat(7200), renderTestFloat(14400)),
				Board:   renderTestStat(renderTestFloat(0), renderTestFloat(0)),
				Pending: renderTestStat(renderTestFloat(3600), renderTestFloat(7200)),
			},
			Tokens: SummaryTokens{
				Input:         renderTestStat(renderTestFloat(1000), renderTestFloat(2000)),
				Output:        renderTestStat(renderTestFloat(200), renderTestFloat(400)),
				CacheRead:     renderTestStat(renderTestFloat(300), renderTestFloat(600)),
				CacheCreation: renderTestStat(renderTestFloat(400), renderTestFloat(800)),
				Links:         renderTestStat(renderTestFloat(2), renderTestFloat(4)),
			},
		},
		Sessions: []SessionRow{
			{
				Session: "alice",
				Retired: true,
				Tokens: SessionTokens{
					Total: TokenGroup{
						Input: 1100, Output: 220, CacheRead: 330, CacheCreation: 440, Total: 2090,
					},
					Overhead: TokenGroup{
						Input: 100, Output: 20, CacheRead: 30, CacheCreation: 40, Total: 190,
					},
					Attributed: TokenGroup{
						Input: 600, Output: 100, CacheRead: 200, CacheCreation: 300, Total: 1200,
					},
					Unattributed: TokenGroup{
						Input: 400, Output: 100, CacheRead: 100, CacheCreation: 100, Total: 700,
					},
				},
				Requests: 7,
				Tools: []ToolUse{
					{Name: "Zed", Calls: 2, Failures: 1},
					{Name: "Bash", Calls: 10, Failures: 0},
				},
			},
			{
				Session:  "bob",
				Requests: 0,
			},
		},
	}
}

func renderTestUnitsHeader() []string {
	return []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"ended", "ended_at",
		"plan_work_items", "plan_longest_chain", "plan_first_batch",
		"plan_declared_items", "plan_code_lines", "plan_files",
		"submitted_state", "submitted_commits", "submitted_base", "submitted_base_derived",
		"submitted_code_files", "submitted_code_added", "submitted_code_deleted",
		"submitted_test_files", "submitted_test_added", "submitted_test_deleted",
		"submitted_docs_files", "submitted_docs_added", "submitted_docs_deleted",
		"submitted_generated_files", "submitted_generated_added", "submitted_generated_deleted",
		"landed_state", "landed_commits", "landed_base", "landed_base_derived",
		"landed_code_files", "landed_code_added", "landed_code_deleted",
		"landed_test_files", "landed_test_added", "landed_test_deleted",
		"landed_docs_files", "landed_docs_added", "landed_docs_deleted",
		"landed_generated_files", "landed_generated_added", "landed_generated_deleted",
		"review_rounds", "review_returned_items", "review_handled_items",
		"phases",
		"waits_answer_seconds", "waits_answer_count",
		"waits_load_seconds", "waits_load_count",
		"waits_conflict_seconds", "waits_conflict_count",
		"waits_external_seconds", "waits_external_count",
		"blocked_start", "blocked_board", "blocked_pending",
		"tokens_input", "tokens_output", "tokens_cache_read",
		"tokens_cache_creation", "tokens_links",
	}
}

func renderTestUnitsRows() [][]string {
	return [][]string{
		{
			"15", "unit", "Fix report", "example/app#60", "Landed",
			"landed", "2026-12-05T14:30:15+08:00",
			"7", "3", "", "7", "1000", "",
			"ready", "2", "abc123", "true",
			"12", "820", "160",
			"4", "300", "20",
			"2", "30", "5",
			"1", "100", "0",
			"ready", "3", "def456", "false",
			"13", "850", "170",
			"5", "310", "25",
			"3", "35", "8",
			"2", "120", "0",
			"2", "4", "4",
			"started..submitted:14400:2 submitted..approved:1.5:1",
			"2400", "1",
			"1500.5", "2",
			"0", "0",
			"0.25", "1",
			"7200", "0", "3600",
			"1000", "200", "300", "400", "2",
		},
		{
			"16", "unit", `Wide, "quoted"`, "", "Withdrawn",
			"withdrawn", "2026-12-07T09:00:00+08:00",
			"", "", "", "", "", "",
			"", "", "", "",
			"", "", "",
			"", "", "",
			"", "", "",
			"", "", "",
			"pending", "", "", "",
			"", "", "",
			"", "", "",
			"", "", "",
			"", "", "",
			"0", "0", "0",
			"",
			"0", "0",
			"0", "0",
			"0", "0",
			"0", "0",
			"0", "0", "0",
			"0", "0", "0", "0", "0",
		},
	}
}

func renderTestStatRow(path, median, total string) []string {
	return []string{path, median, total, ""}
}

func renderTestCountRow(path, count string) []string {
	return []string{path, "", "", count}
}

func renderTestSummaryRows() [][]string {
	return [][]string{
		renderTestCountRow("counts.landed", "3"),
		renderTestCountRow("counts.completed", "2"),
		renderTestCountRow("counts.withdrawn", "1"),
		renderTestStatRow("plan.work_items", "7", "14"),
		renderTestStatRow("plan.longest_chain", "3", "6"),
		renderTestStatRow("plan.first_batch", "4", "8"),
		renderTestStatRow("plan.declared_items", "7.5", "15"),
		renderTestStatRow("plan.code_lines", "1000", "2000"),
		renderTestStatRow("plan.files", "", ""),
		renderTestStatRow("submitted.commits", "2", "4"),
		renderTestStatRow("submitted.code.files", "10", "20"),
		renderTestStatRow("submitted.code.added", "400.5", "801"),
		renderTestStatRow("submitted.code.deleted", "80", "160"),
		renderTestStatRow("submitted.test.files", "4", "8"),
		renderTestStatRow("submitted.test.added", "200", "400"),
		renderTestStatRow("submitted.test.deleted", "20", "40"),
		renderTestStatRow("submitted.docs.files", "2", "4"),
		renderTestStatRow("submitted.docs.added", "30", "60"),
		renderTestStatRow("submitted.docs.deleted", "5", "10"),
		renderTestStatRow("submitted.generated.files", "1", "2"),
		renderTestStatRow("submitted.generated.added", "100", "200"),
		renderTestStatRow("submitted.generated.deleted", "0", "0"),
		renderTestStatRow("landed.commits", "3", "6"),
		renderTestStatRow("landed.code.files", "11", "22"),
		renderTestStatRow("landed.code.added", "450", "900"),
		renderTestStatRow("landed.code.deleted", "90", "180"),
		renderTestStatRow("landed.test.files", "5", "10"),
		renderTestStatRow("landed.test.added", "250", "500"),
		renderTestStatRow("landed.test.deleted", "25", "50"),
		renderTestStatRow("landed.docs.files", "3", "6"),
		renderTestStatRow("landed.docs.added", "35", "70"),
		renderTestStatRow("landed.docs.deleted", "8", "16"),
		renderTestStatRow("landed.generated.files", "2", "4"),
		renderTestStatRow("landed.generated.added", "120", "240"),
		renderTestStatRow("landed.generated.deleted", "0", "0"),
		renderTestStatRow("review.rounds", "2", "4"),
		renderTestStatRow("review.returned_items", "4", "8"),
		renderTestStatRow("review.handled_items", "4", "8"),
		renderTestStatRow("phases.alpha..beta.seconds", "0.25", "0.5"),
		renderTestStatRow("phases.alpha..beta.count", "1", "1"),
		renderTestStatRow("phases.started..submitted.seconds", "14400", "28800"),
		renderTestStatRow("phases.started..submitted.count", "2", "4"),
		renderTestStatRow("phases.zeta..omega.seconds", "10.5", "21"),
		renderTestStatRow("phases.zeta..omega.count", "1", "2"),
		renderTestStatRow("waits.answer.seconds", "2400", "4800"),
		renderTestStatRow("waits.answer.count", "1", "2"),
		renderTestStatRow("waits.load.seconds", "1500.5", "3001"),
		renderTestStatRow("waits.load.count", "2", "4"),
		renderTestStatRow("waits.conflict.seconds", "0", "0"),
		renderTestStatRow("waits.conflict.count", "0", "0"),
		renderTestStatRow("waits.external.seconds", "0.25", "0.5"),
		renderTestStatRow("waits.external.count", "1", "2"),
		renderTestStatRow("blocked.start", "7200", "14400"),
		renderTestStatRow("blocked.board", "0", "0"),
		renderTestStatRow("blocked.pending", "3600", "7200"),
		renderTestStatRow("tokens.input", "1000", "2000"),
		renderTestStatRow("tokens.output", "200", "400"),
		renderTestStatRow("tokens.cache_read", "300", "600"),
		renderTestStatRow("tokens.cache_creation", "400", "800"),
		renderTestStatRow("tokens.links", "2", "4"),
	}
}

func renderTestSessionsTableHeader() []string {
	return []string{
		"session", "retired", "tokens_total", "tokens_overhead", "tokens_attributed",
		"tokens_unattributed", "requests", "tools",
	}
}

func renderTestSessionsTableRows() [][]string {
	return [][]string{
		{"alice", "true", "2090", "190", "1200", "700", "7", "Bash:10:0 Zed:2:1"},
		{"bob", "false", "0", "0", "0", "0", "0", ""},
	}
}

func renderTestSessionsCSVHeader() []string {
	return []string{
		"session", "retired",
		"tokens_total_input", "tokens_total_output", "tokens_total_cache_read",
		"tokens_total_cache_creation", "tokens_total_total",
		"tokens_overhead_input", "tokens_overhead_output", "tokens_overhead_cache_read",
		"tokens_overhead_cache_creation", "tokens_overhead_total",
		"tokens_attributed_input", "tokens_attributed_output", "tokens_attributed_cache_read",
		"tokens_attributed_cache_creation", "tokens_attributed_total",
		"tokens_unattributed_input", "tokens_unattributed_output", "tokens_unattributed_cache_read",
		"tokens_unattributed_cache_creation", "tokens_unattributed_total",
		"requests", "tools",
	}
}

func renderTestSessionsCSVRows() [][]string {
	return [][]string{
		{
			"alice", "true",
			"1100", "220", "330", "440", "2090",
			"100", "20", "30", "40", "190",
			"600", "100", "200", "300", "1200",
			"400", "100", "100", "100", "700",
			"7", "Bash:10:0 Zed:2:1",
		},
		{
			"bob", "false",
			"0", "0", "0", "0", "0",
			"0", "0", "0", "0", "0",
			"0", "0", "0", "0", "0",
			"0", "0", "0", "0", "0",
			"0", "",
		},
	}
}

func renderTestOrigins(t *testing.T) OriginsReport {
	t.Helper()
	renderTestLocal(t)
	loc := renderTestZone
	issue70 := "example/app#60"
	issue71 := "example/app#61"
	issue72 := "example/app#62"
	issue74 := "example/app#64"
	issue75 := "example/app#65"
	issue76 := "example/app#66"
	return OriginsReport{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []OriginRow{
			{
				Item: ItemView{
					ID: 70, Kind: ledger.KindUnit, Title: "Fix origin",
					Issue: &issue70, Status: "Landed",
				},
				Issue: IssueView{
					Number:    60,
					Title:     `Origin bug, quoted "yes"`,
					CreatedAt: time.Date(2026, 11, 20, 8, 0, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 5, 14, 30, 15, 0, loc),
				IntroducedBy: IntroducedBy{
					State: "units",
					Items: []ItemView{{ID: 15}, {ID: 8}},
				},
				Trace: Trace{
					State:    "ready",
					TracedAt: renderTestTime(time.Date(2026, 12, 5, 14, 35, 0, 0, loc)),
					Fixes: []TraceFix{
						{Commit: "9c1", State: "ready", TracedAt: renderTestTime(time.Date(2026, 12, 5, 14, 35, 0, 0, loc))},
						{Commit: "1d0", State: "unavailable", Detail: "merge commit"},
					},
					Units: []TraceUnit{
						{Item: ItemView{ID: 15}, Lines: 10, Commits: []TraceLine{{Fix: "9c1", Commit: "a11", Lines: 10}}},
						{Item: ItemView{ID: 12}, Lines: 4, Commits: []TraceLine{{Fix: "9c1", Commit: "b22", Lines: 4}}},
					},
					Unmatched: []TraceLine{
						{Fix: "9c1", Commit: "5e2", Lines: 2},
						{Fix: "1d0", Commit: "7f3", Lines: 1},
					},
				},
				Status: "agree",
				Common: []ItemView{{ID: 15}},
			},
			{
				Item: ItemView{
					ID: 71, Kind: ledger.KindUnit, Title: "Trace pending",
					Issue: &issue71, Status: "Landed",
				},
				Issue: IssueView{
					Number:    61,
					Title:     "Pending origin",
					CreatedAt: time.Date(2026, 11, 21, 9, 15, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, loc),
				IntroducedBy: IntroducedBy{
					State:   "unknown",
					Unknown: renderTestString("logs incomplete"),
				},
				Trace: Trace{
					State:  "pending",
					Detail: "fix commits not known yet",
				},
				Status: "traced-only",
			},
			{
				Item: ItemView{
					ID: 72, Kind: ledger.KindUnit, Title: "No origin yet",
					Issue: &issue72, Status: "Landed",
				},
				Issue: IssueView{
					Number:    62,
					Title:     "Unrecorded origin",
					CreatedAt: time.Date(2026, 11, 22, 10, 0, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, loc),
				IntroducedBy: IntroducedBy{
					State: "unrecorded",
				},
				Trace: Trace{
					State:  "pending",
					Detail: "fix commits not known yet",
				},
				Status: "none",
			},
			{
				Item: ItemView{
					ID: 74, Kind: ledger.KindUnit, Title: "Trace unavailable",
					Issue: &issue74, Status: "Landed",
				},
				Issue: IssueView{
					Number:    64,
					Title:     "Merge commit origin",
					CreatedAt: time.Date(2026, 11, 23, 11, 0, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 6, 14, 0, 0, 0, loc),
				IntroducedBy: IntroducedBy{
					State: "units",
					Items: []ItemView{{ID: 15}},
				},
				Trace: Trace{
					State:    "unavailable",
					Detail:   "merge commit",
					TracedAt: renderTestTime(time.Date(2026, 12, 6, 14, 5, 0, 0, loc)),
					Fixes:    []TraceFix{{Commit: "9c1", State: "unavailable", Detail: "merge commit"}},
				},
				Status: "recorded-only",
			},
			{
				Item: ItemView{
					ID: 75, Kind: ledger.KindUnit, Title: "Conflict dismissed",
					Issue: &issue75, Status: "Landed",
				},
				Issue: IssueView{
					Number:    65,
					Title:     "Dismissed conflict origin",
					CreatedAt: time.Date(2026, 11, 24, 12, 0, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 7, 8, 30, 0, 0, loc),
				IntroducedBy: IntroducedBy{
					State: "units",
					Items: []ItemView{{ID: 18}},
				},
				Trace: Trace{
					State:    "ready",
					TracedAt: renderTestTime(time.Date(2026, 12, 7, 8, 35, 0, 0, loc)),
					Fixes:    []TraceFix{{Commit: "1d0", State: "ready"}},
					Units: []TraceUnit{
						{Item: ItemView{ID: 12}, Lines: 6, Commits: []TraceLine{{Fix: "1d0", Commit: "c33", Lines: 6}}},
					},
				},
				Status: "conflict",
				Dismissal: &Dismissal{
					Dismissed: true,
					Reason:    renderTestString("reviewed: wrong unit"),
					At:        renderTestTime(time.Date(2026, 12, 7, 9, 0, 0, 0, loc)),
				},
			},
			{
				Item: ItemView{
					ID: 76, Kind: ledger.KindUnit, Title: "Conflict open",
					Issue: &issue76, Status: "Landed",
				},
				Issue: IssueView{
					Number:    66,
					Title:     "Open conflict origin",
					CreatedAt: time.Date(2026, 11, 25, 13, 0, 0, 0, loc),
				},
				LandedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, loc),
				IntroducedBy: IntroducedBy{
					State: "units",
					Items: []ItemView{{ID: 15}},
				},
				Trace: Trace{
					State:    "ready",
					TracedAt: renderTestTime(time.Date(2026, 12, 7, 10, 5, 0, 0, loc)),
					Fixes:    []TraceFix{{Commit: "1d0", State: "ready"}},
					Units: []TraceUnit{
						{Item: ItemView{ID: 12}, Lines: 3, Commits: []TraceLine{{Fix: "1d0", Commit: "d44", Lines: 3}}},
					},
					Unmatched: []TraceLine{{Fix: "1d0", Commit: "5e2", Lines: 1}},
				},
				Status: "conflict",
				Dismissal: &Dismissal{
					Dismissed: false,
				},
			},
		},
	}
}

func renderTestOriginsHeader() []string {
	return []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"issue_number", "issue_title", "issue_created_at", "landed_at",
		"introduced_by_state", "introduced_by_items", "introduced_by_unknown",
		"trace_state", "trace_detail", "trace_traced_at",
		"trace_fixes", "trace_units", "trace_unmatched",
		"status", "common",
		"dismissal_dismissed", "dismissal_reason", "dismissal_at",
	}
}

func renderTestOriginsRows() [][]string {
	return [][]string{
		{
			"70", "unit", "Fix origin", "example/app#60", "Landed",
			"60", `Origin bug, quoted "yes"`, "2026-11-20T08:00:00+08:00", "2026-12-05T14:30:15+08:00",
			"units", "15 8", "",
			"ready", "", "2026-12-05T14:35:00+08:00",
			"9c1 1d0", "15 12", "5e2 7f3",
			"agree", "15",
			"", "", "",
		},
		{
			"71", "unit", "Trace pending", "example/app#61", "Landed",
			"61", "Pending origin", "2026-11-21T09:15:00+08:00", "2026-12-06T10:00:00+08:00",
			"unknown", "", "logs incomplete",
			"pending", "fix commits not known yet", "",
			"", "", "",
			"traced-only", "",
			"", "", "",
		},
		{
			"72", "unit", "No origin yet", "example/app#62", "Landed",
			"62", "Unrecorded origin", "2026-11-22T10:00:00+08:00", "2026-12-06T12:00:00+08:00",
			"unrecorded", "", "",
			"pending", "fix commits not known yet", "",
			"", "", "",
			"none", "",
			"", "", "",
		},
		{
			"74", "unit", "Trace unavailable", "example/app#64", "Landed",
			"64", "Merge commit origin", "2026-11-23T11:00:00+08:00", "2026-12-06T14:00:00+08:00",
			"units", "15", "",
			"unavailable", "merge commit", "2026-12-06T14:05:00+08:00",
			"9c1", "", "",
			"recorded-only", "",
			"", "", "",
		},
		{
			"75", "unit", "Conflict dismissed", "example/app#65", "Landed",
			"65", "Dismissed conflict origin", "2026-11-24T12:00:00+08:00", "2026-12-07T08:30:00+08:00",
			"units", "18", "",
			"ready", "", "2026-12-07T08:35:00+08:00",
			"1d0", "12", "",
			"conflict", "",
			"true", "reviewed: wrong unit", "2026-12-07T09:00:00+08:00",
		},
		{
			"76", "unit", "Conflict open", "example/app#66", "Landed",
			"66", "Open conflict origin", "2026-11-25T13:00:00+08:00", "2026-12-07T10:00:00+08:00",
			"units", "15", "",
			"ready", "", "2026-12-07T10:05:00+08:00",
			"1d0", "12", "5e2",
			"conflict", "",
			"false", "", "",
		},
	}
}

func renderTestParseTable(t *testing.T, block string) ([]string, [][]string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(block, "\n"), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("table is empty")
	}
	headerLine := lines[0]
	var starts []int
	inToken := false
	for i := 0; i < len(headerLine); i++ {
		if headerLine[i] != ' ' {
			if !inToken {
				starts = append(starts, i)
				inToken = true
			}
			continue
		}
		inToken = false
	}
	if len(starts) == 0 {
		t.Fatalf("table header has no columns: %q", headerLine)
	}
	parse := func(line string) []string {
		cells := make([]string, len(starts))
		for i, start := range starts {
			if start >= len(line) {
				continue
			}
			end := len(line)
			if i+1 < len(starts) && starts[i+1] < end {
				end = starts[i+1]
			}
			cells[i] = strings.TrimSpace(line[start:end])
		}
		return cells
	}
	header := parse(headerLine)
	rows := make([][]string, 0, len(lines)-1)
	for _, line := range lines[1:] {
		if line == "" {
			t.Fatalf("unexpected blank line inside table")
		}
		rows = append(rows, parse(line))
	}
	return header, rows
}

func renderTestReadCSV(t *testing.T, data string) [][]string {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	return records
}

func renderTestAssertRows(t *testing.T, label string, got, want [][]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s rows = %d, want %d\n got: %#v", label, len(got), len(want), got)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("%s row %d = %#v, want %#v", label, i, got[i], want[i])
		}
	}
}

// TestRenderTableStats checks that the report table has units, summary, and sessions in order with the documented columns and cells.
func TestRenderTableStats(t *testing.T) {
	r := renderTestReport(t)
	var buf bytes.Buffer
	if err := RenderTable(&buf, r); err != nil {
		t.Fatalf("RenderTable error = %v", err)
	}
	out := buf.String()
	if strings.ContainsRune(out, '\t') {
		t.Errorf("table output contains unexpanded tabs:\n%s", out)
	}
	if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Errorf("table output ends with %q, want one trailing newline", out[len(out)-min(len(out), 3):])
	}
	blocks := strings.Split(strings.TrimSuffix(out, "\n"), "\n\n")
	if len(blocks) != 3 {
		t.Fatalf("table blocks = %d, want 3:\n%s", len(blocks), out)
	}
	unitsHeader, unitsRows := renderTestParseTable(t, blocks[0])
	if !slices.Equal(unitsHeader, renderTestUnitsHeader()) {
		t.Errorf("units table header = %#v, want %#v", unitsHeader, renderTestUnitsHeader())
	}
	renderTestAssertRows(t, "units table", unitsRows, renderTestUnitsRows())
	summaryHeader, summaryRows := renderTestParseTable(t, blocks[1])
	if want := []string{"metric", "median", "total", "count"}; !slices.Equal(summaryHeader, want) {
		t.Errorf("summary table header = %#v, want %#v", summaryHeader, want)
	}
	renderTestAssertRows(t, "summary table", summaryRows, renderTestSummaryRows())
	sessionsHeader, sessionsRows := renderTestParseTable(t, blocks[2])
	if !slices.Equal(sessionsHeader, renderTestSessionsTableHeader()) {
		t.Errorf("sessions table header = %#v, want %#v", sessionsHeader, renderTestSessionsTableHeader())
	}
	renderTestAssertRows(t, "sessions table", sessionsRows, renderTestSessionsTableRows())
}

// TestRenderCSVUnits checks the units CSV header, column order, row count, and every cell including blanks.
func TestRenderCSVUnits(t *testing.T) {
	r := renderTestReport(t)
	var buf bytes.Buffer
	if err := RenderCSV(&buf, r, "units"); err != nil {
		t.Fatalf("RenderCSV units error = %v", err)
	}
	records := renderTestReadCSV(t, buf.String())
	if len(records) != len(renderTestUnitsRows())+1 {
		t.Fatalf("CSV records = %d, want %d", len(records), len(renderTestUnitsRows())+1)
	}
	if !slices.Equal(records[0], renderTestUnitsHeader()) {
		t.Errorf("units CSV header = %#v, want %#v", records[0], renderTestUnitsHeader())
	}
	for i, record := range records[1:] {
		if len(record) != len(renderTestUnitsHeader()) {
			t.Errorf("units CSV row %d has %d cells, want %d", i, len(record), len(renderTestUnitsHeader()))
		}
	}
	renderTestAssertRows(t, "units CSV", records[1:], renderTestUnitsRows())
	if want := len(renderTestUnitsHeader()); want != 65 {
		t.Fatalf("units header has %d columns, want 65", want)
	}
}

// TestRenderCSVSummary checks the summary CSV row paths, order, medians, totals, and count-only rows.
func TestRenderCSVSummary(t *testing.T) {
	r := renderTestReport(t)
	var buf bytes.Buffer
	if err := RenderCSV(&buf, r, "summary"); err != nil {
		t.Fatalf("RenderCSV summary error = %v", err)
	}
	records := renderTestReadCSV(t, buf.String())
	if !slices.Equal(records[0], []string{"metric", "median", "total", "count"}) {
		t.Errorf("summary CSV header = %#v", records[0])
	}
	renderTestAssertRows(t, "summary CSV", records[1:], renderTestSummaryRows())
}

// TestRenderCSVSessions checks the retired column, the twenty token columns, group totals matching their classes, and tool lists.
func TestRenderCSVSessions(t *testing.T) {
	r := renderTestReport(t)
	var buf bytes.Buffer
	if err := RenderCSV(&buf, r, "sessions"); err != nil {
		t.Fatalf("RenderCSV sessions error = %v", err)
	}
	records := renderTestReadCSV(t, buf.String())
	if !slices.Equal(records[0], renderTestSessionsCSVHeader()) {
		t.Errorf("sessions CSV header = %#v, want %#v", records[0], renderTestSessionsCSVHeader())
	}
	if len(records[0]) != 24 {
		t.Fatalf("sessions CSV header has %d columns, want 24 (session, retired and 20 token columns)", len(records[0]))
	}
	renderTestAssertRows(t, "sessions CSV", records[1:], renderTestSessionsCSVRows())
	for i, record := range records[1:] {
		if len(record) != len(records[0]) {
			t.Fatalf("sessions row %d has %d cells, want %d", i, len(record), len(records[0]))
		}
		for group := 0; group < 4; group++ {
			base := 2 + group*5
			var values [5]int64
			for j := 0; j < 5; j++ {
				value, err := strconv.ParseInt(record[base+j], 10, 64)
				if err != nil {
					t.Fatalf("session %d token cell %d = %q: %v", i, base+j, record[base+j], err)
				}
				values[j] = value
			}
			if sum := values[0] + values[1] + values[2] + values[3]; sum != values[4] {
				t.Errorf("session %d group %d class sum = %d, total = %d", i, group, sum, values[4])
			}
		}
		for class := 0; class < 5; class++ {
			total, _ := strconv.ParseInt(record[2+class], 10, 64)
			overhead, _ := strconv.ParseInt(record[7+class], 10, 64)
			attributed, _ := strconv.ParseInt(record[12+class], 10, 64)
			unattributed, _ := strconv.ParseInt(record[17+class], 10, 64)
			if total != overhead+attributed+unattributed {
				t.Errorf("session %d class %d total = %d, want %d", i, class, total, overhead+attributed+unattributed)
			}
		}
	}
}

// TestRenderOriginsTable checks that the origins table has one aligned units table with lists and dismissal cells.
func TestRenderOriginsTable(t *testing.T) {
	o := renderTestOrigins(t)
	var buf bytes.Buffer
	if err := RenderOriginsTable(&buf, o); err != nil {
		t.Fatalf("RenderOriginsTable error = %v", err)
	}
	out := buf.String()
	if strings.ContainsRune(out, '\t') {
		t.Errorf("origins table contains unexpanded tabs:\n%s", out)
	}
	if strings.Contains(out, "\n\n") {
		t.Errorf("origins table has a blank line:\n%s", out)
	}
	header, rows := renderTestParseTable(t, out)
	if !slices.Equal(header, renderTestOriginsHeader()) {
		t.Errorf("origins table header = %#v, want %#v", header, renderTestOriginsHeader())
	}
	renderTestAssertRows(t, "origins table", rows, renderTestOriginsRows())

	var empty bytes.Buffer
	if err := RenderOriginsTable(&empty, OriginsReport{Project: "example/app"}); err != nil {
		t.Fatalf("RenderOriginsTable empty error = %v", err)
	}
	emptyHeader, emptyRows := renderTestParseTable(t, empty.String())
	if !slices.Equal(emptyHeader, renderTestOriginsHeader()) || len(emptyRows) != 0 {
		t.Errorf("empty origins table header/rows = %#v/%#v", emptyHeader, emptyRows)
	}
}

// TestRenderOriginsCSV checks the origins CSV header, every cell, space-separated lists, and dismissal blanks.
func TestRenderOriginsCSV(t *testing.T) {
	o := renderTestOrigins(t)
	var buf bytes.Buffer
	if err := RenderOriginsCSV(&buf, o); err != nil {
		t.Fatalf("RenderOriginsCSV error = %v", err)
	}
	records := renderTestReadCSV(t, buf.String())
	if len(records) != len(renderTestOriginsRows())+1 {
		t.Fatalf("origins CSV records = %d, want %d", len(records), len(renderTestOriginsRows())+1)
	}
	if !slices.Equal(records[0], renderTestOriginsHeader()) {
		t.Errorf("origins CSV header = %#v, want %#v", records[0], renderTestOriginsHeader())
	}
	for i, record := range records[1:] {
		if len(record) != len(renderTestOriginsHeader()) {
			t.Errorf("origins CSV row %d has %d cells, want %d", i, len(record), len(renderTestOriginsHeader()))
		}
	}
	renderTestAssertRows(t, "origins CSV", records[1:], renderTestOriginsRows())

	var empty bytes.Buffer
	if err := RenderOriginsCSV(&empty, OriginsReport{Project: "example/app"}); err != nil {
		t.Fatalf("RenderOriginsCSV empty error = %v", err)
	}
	emptyRecords := renderTestReadCSV(t, empty.String())
	if len(emptyRecords) != 1 || !slices.Equal(emptyRecords[0], renderTestOriginsHeader()) {
		t.Errorf("empty origins CSV = %#v, want header only", emptyRecords)
	}
}

// TestRenderLocalTimeZoneFromUTC checks that rendered times from UTC inputs use the local RFC 3339 offset.
func TestRenderLocalTimeZoneFromUTC(t *testing.T) {
	renderTestLocal(t)
	endedUTC := time.Date(2026, 12, 5, 6, 30, 15, 0, time.UTC)
	wantEnded := "2026-12-05T14:30:15+08:00"
	issueUTC := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	wantIssue := "2026-11-20T08:00:00+08:00"
	landedUTC := time.Date(2026, 12, 5, 6, 30, 15, 0, time.UTC)
	wantLanded := "2026-12-05T14:30:15+08:00"
	dismissedUTC := time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC)
	wantDismissed := "2026-12-05T15:00:00+08:00"
	reason := "formatting commit only"

	report := Report{
		Project: "example/app", From: "2026-12-01", To: "2026-12-07",
		Units: []UnitRow{{
			Item:    ItemView{ID: 15, Kind: ledger.KindUnit, Title: "UTC unit", Status: "Landed"},
			Ended:   "landed",
			EndedAt: endedUTC,
		}},
	}
	var unitsCSV bytes.Buffer
	if err := RenderCSV(&unitsCSV, report, "units"); err != nil {
		t.Fatalf("RenderCSV units error = %v", err)
	}
	records := renderTestReadCSV(t, unitsCSV.String())
	endedCol := slices.Index(records[0], "ended_at")
	if endedCol < 0 {
		t.Fatalf("units CSV lacks ended_at column: %v", records[0])
	}
	if got := records[1][endedCol]; got != wantEnded {
		t.Errorf("units CSV ended_at = %q, want %q", got, wantEnded)
	}
	var unitsTable bytes.Buffer
	if err := RenderTable(&unitsTable, report); err != nil {
		t.Fatalf("RenderTable error = %v", err)
	}
	if !strings.Contains(unitsTable.String(), wantEnded) {
		t.Errorf("units table lacks local ended_at %q:\n%s", wantEnded, unitsTable.String())
	}

	origins := OriginsReport{
		Project: "example/app", From: "2026-12-01", To: "2026-12-07",
		Units: []OriginRow{{
			Item:         ItemView{ID: 70, Kind: ledger.KindUnit, Title: "UTC fix", Status: "Landed"},
			Issue:        IssueView{Number: 60, Title: "UTC bug", CreatedAt: issueUTC},
			LandedAt:     landedUTC,
			IntroducedBy: IntroducedBy{State: "units", Items: []ItemView{}},
			Trace: Trace{
				State: "pending", Detail: "not traced yet",
				Fixes: []TraceFix{}, Units: []TraceUnit{}, Unmatched: []TraceLine{},
			},
			Status:    "conflict",
			Common:    []ItemView{},
			Dismissal: &Dismissal{Dismissed: true, Reason: &reason, At: &dismissedUTC},
		}},
	}
	var originsCSV bytes.Buffer
	if err := RenderOriginsCSV(&originsCSV, origins); err != nil {
		t.Fatalf("RenderOriginsCSV error = %v", err)
	}
	originRecords := renderTestReadCSV(t, originsCSV.String())
	for _, tc := range []struct {
		column string
		want   string
	}{
		{"issue_created_at", wantIssue},
		{"landed_at", wantLanded},
		{"dismissal_at", wantDismissed},
	} {
		col := slices.Index(originRecords[0], tc.column)
		if col < 0 {
			t.Fatalf("origins CSV lacks column %q", tc.column)
		}
		if got := originRecords[1][col]; got != tc.want {
			t.Errorf("origins CSV %s = %q, want %q", tc.column, got, tc.want)
		}
	}
	var originsTable bytes.Buffer
	if err := RenderOriginsTable(&originsTable, origins); err != nil {
		t.Fatalf("RenderOriginsTable error = %v", err)
	}
	for _, want := range []string{wantIssue, wantLanded, wantDismissed} {
		if !strings.Contains(originsTable.String(), want) {
			t.Errorf("origins table lacks local time %q:\n%s", want, originsTable.String())
		}
	}
}

// TestRenderCSVInvalidTable checks that an unknown table returns an error without writing anything.
func TestRenderCSVInvalidTable(t *testing.T) {
	r := renderTestReport(t)
	for _, table := range []string{"", "unit", "Units", "sessions ", "origins", "summary,units"} {
		t.Run(table, func(t *testing.T) {
			var buf bytes.Buffer
			err := RenderCSV(&buf, r, table)
			if err == nil {
				t.Fatal("RenderCSV returned nil error")
			}
			if buf.Len() != 0 {
				t.Errorf("RenderCSV wrote %d bytes for invalid table %q: %q", buf.Len(), table, buf.String())
			}
		})
	}
}

type renderTestFailWriter struct {
	err error
}

func (w renderTestFailWriter) Write([]byte) (int, error) {
	return 0, w.err
}

// TestRenderWriterErrors checks that every render function returns a writer failure unchanged.
func TestRenderWriterErrors(t *testing.T) {
	r := renderTestReport(t)
	o := renderTestOrigins(t)
	sentinel := errors.New("render write failed")
	cases := []struct {
		name string
		run  func() error
	}{
		{name: "table stats", run: func() error { return RenderTable(renderTestFailWriter{err: sentinel}, r) }},
		{name: "csv units", run: func() error { return RenderCSV(renderTestFailWriter{err: sentinel}, r, "units") }},
		{name: "csv summary", run: func() error { return RenderCSV(renderTestFailWriter{err: sentinel}, r, "summary") }},
		{name: "csv sessions", run: func() error { return RenderCSV(renderTestFailWriter{err: sentinel}, r, "sessions") }},
		{name: "origins table", run: func() error { return RenderOriginsTable(renderTestFailWriter{err: sentinel}, o) }},
		{name: "origins csv", run: func() error { return RenderOriginsCSV(renderTestFailWriter{err: sentinel}, o) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || err.Error() != sentinel.Error() {
				t.Fatalf("error = %v (%T), want the writer error unchanged", err, err)
			}
			var wrapped interface{ Unwrap() error }
			if errors.As(err, &wrapped) {
				t.Fatalf("error = %v, want the writer error unchanged without wrapping", err)
			}
		})
	}
}
