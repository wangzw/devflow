package stats

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit"
)

func newQuietHarness(t *testing.T, start time.Time) *statsHarness {
	t.Helper()
	return startStatsHarness(t, start, func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	})
}

func TestStatsDateRangeAndErrors(t *testing.T) {
	const project = "example/stats-range"
	h := newQuietHarness(t, localTime(2026, 12, 1, 9, 0))
	h.Register(project)
	owner := h.Session(project, "architect-range")
	assignee := h.Session(project, "engineer-range")

	early := createUnit(t, owner, project, "Early completed unit", 0, nil)
	recordEvent(t, assignee, early, "started", nil)
	h.AdvanceTo(localTime(2026, 12, 5, 12, 0))
	recordEvent(t, owner, early, "completed", nil)

	late := createUnit(t, owner, project, "Late completed unit", 0, nil)
	recordEvent(t, assignee, late, "started", nil)
	h.AdvanceTo(localTime(2026, 12, 30, 13, 0))
	recordEvent(t, owner, late, "completed", nil)

	t.Run("default completes thirty calendar days", func(t *testing.T) {
		report, _ := getReport(t, h, statsQuery(project, "", ""))
		if report.From != "2026-12-01" || report.To != "2026-12-30" {
			t.Fatalf("default range = %s..%s, want 2026-12-01..2026-12-30", report.From, report.To)
		}
		requireUnitIDs(t, report, early, late)
	})

	t.Run("from only completes to", func(t *testing.T) {
		report, _ := getReport(t, h, statsQuery(project, "2026-12-01", ""))
		if report.From != "2026-12-01" || report.To != "2026-12-30" {
			t.Fatalf("from-only range = %s..%s, want 2026-12-01..2026-12-30", report.From, report.To)
		}
		leap, _ := getReport(t, h, statsQuery(project, "2024-02-28", ""))
		if leap.From != "2024-02-28" || leap.To != "2024-03-28" {
			t.Fatalf("leap from-only range = %s..%s, want 2024-02-28..2024-03-28", leap.From, leap.To)
		}
	})

	t.Run("to only completes from", func(t *testing.T) {
		report, _ := getReport(t, h, statsQuery(project, "", "2026-12-30"))
		if report.From != "2026-12-01" || report.To != "2026-12-30" {
			t.Fatalf("to-only range = %s..%s, want 2026-12-01..2026-12-30", report.From, report.To)
		}
	})

	t.Run("both bounds are used as given", func(t *testing.T) {
		report, _ := getReport(t, h, statsQuery(project, "2026-12-05", "2026-12-05"))
		if report.From != "2026-12-05" || report.To != "2026-12-05" {
			t.Fatalf("single-day range = %s..%s, want 2026-12-05..2026-12-05", report.From, report.To)
		}
		requireUnitIDs(t, report, early)

		empty, _ := getReport(t, h, statsQuery(project, "2026-12-06", "2026-12-29"))
		requireUnitIDs(t, empty)
	})

	t.Run("empty range JSON has all-null summary and empty lists", func(t *testing.T) {
		report, raw := getReport(t, h, statsQuery(project, "2026-12-06", "2026-12-29"))
		if len(report.Units) != 0 || report.Units == nil {
			t.Errorf("empty range units = %#v, want empty non-nil", report.Units)
		}
		if len(report.Sessions) != 0 || report.Sessions == nil {
			t.Errorf("empty range sessions = %#v, want empty non-nil", report.Sessions)
		}
		if report.From != "2026-12-06" || report.To != "2026-12-29" {
			t.Fatalf("empty range = %s..%s, want 2026-12-06..2026-12-29", report.From, report.To)
		}
		var root map[string]json.RawMessage
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatalf("decoding empty report %s: %v", raw, err)
		}
		for _, key := range []string{"units", "sessions"} {
			if got := strings.TrimSpace(string(root[key])); got != "[]" {
				t.Errorf("empty report %s = %s, want []", key, got)
			}
		}
		var summary map[string]json.RawMessage
		if err := json.Unmarshal(root["summary"], &summary); err != nil {
			t.Fatalf("decoding empty summary %s: %v", root["summary"], err)
		}
		var counts map[string]json.RawMessage
		if err := json.Unmarshal(summary["counts"], &counts); err != nil {
			t.Fatalf("decoding empty counts %s: %v", summary["counts"], err)
		}
		for _, key := range []string{"landed", "completed", "withdrawn"} {
			if got := strings.TrimSpace(string(counts[key])); got != "0" {
				t.Errorf("empty summary counts.%s = %s, want 0", key, got)
			}
		}
		if got := strings.TrimSpace(string(summary["phases"])); got != "{}" {
			t.Errorf("empty summary phases = %s, want {}", got)
		}
		for _, key := range []string{"plan", "submitted", "landed", "review", "waits", "blocked", "tokens"} {
			requireNullSummaryStats(t, summary[key], "summary."+key)
		}
	})

	t.Run("origins uses the same range rules", func(t *testing.T) {
		origins, _ := getOriginsReport(t, h, statsQuery(project, "", ""))
		if origins.From != "2026-12-01" || origins.To != "2026-12-30" {
			t.Fatalf("origins default range = %s..%s, want 2026-12-01..2026-12-30", origins.From, origins.To)
		}
		if origins.Units == nil || len(origins.Units) != 0 {
			t.Fatalf("origins units = %#v, want empty non-nil slice", origins.Units)
		}
	})

	t.Run("invalid parameters and unknown project", func(t *testing.T) {
		cases := []struct {
			name       string
			query      string
			wantStatus int
			wantType   string
			detail     []string
		}{
			{"missing project", statsQuery("", "2026-12-01", "2026-12-07"), http.StatusBadRequest, "urn:devflow:invalid-argument", []string{"project"}},
			{"bad from format", statsQuery(project, "2026-1-2", "2026-12-07"), http.StatusBadRequest, "urn:devflow:invalid-argument", []string{"from", "2026-1-2"}},
			{"bad to calendar date", statsQuery(project, "2026-12-01", "2026-02-30"), http.StatusBadRequest, "urn:devflow:invalid-argument", []string{"to", "2026-02-30"}},
			{"from after to", statsQuery(project, "2026-12-07", "2026-12-01"), http.StatusBadRequest, "urn:devflow:invalid-argument", []string{"from", "to"}},
			{"unknown project", statsQuery("example/missing", "2026-12-01", "2026-12-07"), http.StatusNotFound, "urn:devflow:unknown-project", []string{"registered projects", "example/stats-range"}},
		}
		for _, tc := range cases {
			for _, path := range []string{statsPath, originsPath} {
				t.Run(tc.name+" "+path, func(t *testing.T) {
					status, header, raw := h.httpGet(path + "?" + tc.query)
					requireProblem(t, status, header, raw, tc.wantStatus, tc.wantType, tc.detail...)
				})
			}
		}
	})
}

func requireNullSummaryStats(t *testing.T, raw json.RawMessage, path string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("decoding %s = %s: %v", path, raw, err)
	}
	if _, isStat := obj["median"]; isStat {
		if len(obj) != 2 {
			t.Errorf("%s stat keys = %v, want median and total", path, obj)
		}
		for _, key := range []string{"median", "total"} {
			if got := strings.TrimSpace(string(obj[key])); got != "null" {
				t.Errorf("%s.%s = %s, want null", path, key, got)
			}
		}
		return
	}
	if len(obj) == 0 {
		t.Errorf("%s = %s, want summary object", path, raw)
		return
	}
	for key, value := range obj {
		requireNullSummaryStats(t, value, path+"."+key)
	}
}

func requireUnitIDs(t *testing.T, report statsapi.Report, want ...int64) {
	t.Helper()
	if len(report.Units) != len(want) {
		t.Fatalf("report units = %d, want %d: %+v", len(report.Units), len(want), report.Units)
	}
	for i, id := range want {
		if got := int64(report.Units[i].Item.ID); got != id {
			t.Errorf("report unit %d = %d, want %d", i, got, id)
		}
	}
}

func (h *statsHarness) renameSession(s *testkit.FakeSession, name string) {
	h.t.Helper()
	var out struct {
		Name string `json:"name"`
	}
	callTool(h.t, s, "session.rename", map[string]any{"to": name}, &out)
	if out.Name != name {
		h.t.Fatalf("session.rename = %q, want %q", out.Name, name)
	}
}

func TestStatsReportData(t *testing.T) {
	const project = l2Project
	h := newQuietHarness(t, localTime(2026, 11, 30, 9, 0))
	h.Register(project)
	architect1 := h.Session(project, "architect-1")
	engineer1 := h.Session(project, "engineer-1")
	engineer2 := h.Session(project, "engineer-2")
	architect2 := h.Session(project, "architect-2")
	h.renameSession(architect2, "architect-2-final")

	// Gate unit ends before the report period and supplies both dependency steps.
	gate := createUnit(t, architect1, project, "Gate unit", 0, nil)
	gateCommit, gateBase := branchFromTarget(t, h, project, "feature/gate", map[string]string{
		"gate.txt": "gate\n",
	})

	h.AdvanceTo(localTime(2026, 11, 30, 9, 30))
	// U2: completed at the period's starting boundary.
	u2 := createUnit(t, architect1, project, "Completed unit", 0, nil)
	createWorkItems(t, architect1, u2, "completed-item-1")
	h.AdvanceTo(localTime(2026, 11, 30, 10, 0))
	// U1: rich landed unit with three work items.
	u1 := createUnit(t, architect1, project, "Rich landed unit", 0, map[string]any{
		"depends_on": []map[string]any{
			{"on": strconv.FormatInt(gate, 10), "until": "started", "blocks": "start", "reason": "wait for gate start"},
			{"on": strconv.FormatInt(gate, 10), "until": "landed", "blocks": "board", "reason": "wait for gate landing"},
		},
	})
	u1Items := createWorkItems(t, architect1, u1, "u1-work-1", "u1-work-2", "u1-work-3")
	u1Commit, u1Base := branchFromTarget(t, h, project, "feature/rich", map[string]string{
		"src/main.go":      "line1\nline2\nline3\nline4\nline5\n",
		"src/main_test.go": "test1\ntest2\n",
		"docs/guide.md":    "doc1\ndoc2\ndoc3\n",
		"go.sum":           "checksum\n",
	})

	h.AdvanceTo(localTime(2026, 11, 30, 10, 30))
	recordEvent(t, architect1, gate, "started", map[string]any{"branch": "feature/gate"})
	h.AdvanceTo(localTime(2026, 11, 30, 11, 0))
	recordEvent(t, architect1, u2, "dispatched", map[string]any{
		"assignee": "engineer-2",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 2},
			{"name": "plan-code-lines", "value": 300},
			{"name": "plan-review-lines", "value": 0},
			{"name": "plan-files", "value": 3},
		},
	})
	h.AdvanceTo(localTime(2026, 11, 30, 11, 30))
	recordEvent(t, engineer2, u2, "started", nil)
	h.AdvanceTo(localTime(2026, 11, 30, 12, 0))
	recordEvent(t, architect1, gate, "landed", map[string]any{"commit": gateCommit, "base": gateBase})
	h.AdvanceTo(localTime(2026, 11, 30, 13, 30))
	recordEvent(t, engineer2, u2, "submitted", map[string]any{"note": "no commits submitted"})
	h.AdvanceTo(localTime(2026, 11, 30, 14, 30))
	recordEvent(t, architect1, u2, "approved", map[string]any{"reason": "approved by test"})
	h.AdvanceTo(localTime(2026, 12, 1, 0, 0))
	recordEvent(t, architect1, u2, "completed", nil)

	h.AdvanceTo(localTime(2026, 12, 1, 1, 0))
	// U1 is created early on December 1 so all of its events fall in December 1-7.
	h.AdvanceTo(localTime(2026, 12, 1, 1, 30))
	recordEvent(t, architect1, u1, "dispatched", map[string]any{
		"assignee": "engineer-1",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 6},
			{"name": "plan-code-lines", "value": 900},
			{"name": "plan-review-lines", "value": 0},
			{"name": "plan-files", "value": 14},
		},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 1, 40))
	loadWait := startWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(u1, 10), "kind": "load", "reason": "waiting for local load",
		"occurred_at": localTime(2026, 12, 1, 1, 35).Format(time.RFC3339),
	})
	h.AdvanceTo(localTime(2026, 12, 1, 2, 5))
	endWait(t, engineer1, loadWait, map[string]any{
		"occurred_at": localTime(2026, 12, 1, 1, 45).Format(time.RFC3339),
	})
	h.AdvanceTo(localTime(2026, 12, 1, 2, 10))
	conflictWait := startWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(u1, 10), "kind": "conflict",
		"waited_item": strconv.FormatInt(u2, 10), "reason": "waiting for conflicting unit",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 2, 15))
	endWait(t, engineer1, conflictWait, nil)
	h.AdvanceTo(localTime(2026, 12, 1, 2, 20))
	pending := raisePending(t, architect1, map[string]any{
		"item": strconv.FormatInt(u1, 10), "kind": "decision",
		"question": "Which storage format?", "context": "Choose the format for the fixture",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 2, 50))
	resolvePending(t, architect1, pending, "json")
	h.AdvanceTo(localTime(2026, 12, 1, 2, 55))
	recordEvent(t, architect1, u1, "replanned", map[string]any{
		"note": "plan changed",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 7},
			{"name": "plan-code-lines", "value": 1000},
			{"name": "plan-review-lines", "value": 0},
			{"name": "plan-files", "value": 15},
		},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 3, 10))
	recordEvent(t, engineer1, u1, "started", map[string]any{"branch": "feature/rich"})
	h.AdvanceTo(localTime(2026, 12, 1, 3, 15))
	answerWait := startWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(u1Items[0], 10), "kind": "answer",
		"waited_session": "architect-1", "reason": "waiting for answer on work item",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 3, 55))
	endWait(t, engineer1, answerWait, nil)
	h.AdvanceTo(localTime(2026, 12, 1, 4, 0))
	externalWait := startWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(u1Items[1], 10), "kind": "external",
		"reason": "waiting for external deployment",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 4, 20))
	endWait(t, engineer1, externalWait, nil)
	h.AdvanceTo(localTime(2026, 12, 1, 6, 10))
	recordEvent(t, engineer1, u1, "submitted", map[string]any{
		"commit": u1Commit, "base": u1Base, "reason": "first submission",
	})
	h.AdvanceTo(localTime(2026, 12, 1, 6, 20))
	recordEvent(t, architect1, u1, "returned", map[string]any{
		"note":    "three issues",
		"metrics": []map[string]any{{"name": "returned-items", "value": 3}},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 6, 30))
	recordEvent(t, engineer1, u1, "started", nil)
	h.AdvanceTo(localTime(2026, 12, 1, 7, 30))
	recordEvent(t, engineer1, u1, "submitted", map[string]any{
		"commit": u1Commit, "base": u1Base, "reason": "second submission",
		"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 7, 40))
	recordEvent(t, architect1, u1, "returned", map[string]any{
		"note":    "one issue",
		"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 7, 50))
	recordEvent(t, engineer1, u1, "submitted", map[string]any{
		"commit": u1Commit, "base": u1Base, "reason": "third submission",
		"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 8, 0))
	recordEvent(t, architect1, u1, "approved", map[string]any{"reason": "approved by test", "commit": u1Commit})
	h.AdvanceTo(localTime(2026, 12, 1, 8, 10))
	recordEvent(t, engineer1, u1, "boarded", map[string]any{"branch": "feature/rich", "commit": u1Commit, "base": u1Base})
	h.AdvanceTo(localTime(2026, 12, 1, 8, 20))
	recordEvent(t, architect1, u1, "landed", map[string]any{"commit": u1Commit, "base": u1Base})
	h.Settle()

	h.AdvanceTo(localTime(2026, 12, 1, 9, 0))
	u3 := createUnit(t, architect2, project, "Withdrawn unit", 0, nil)
	h.AdvanceTo(localTime(2026, 12, 1, 9, 10))
	recordEvent(t, architect2, u3, "dispatched", map[string]any{
		"assignee": "engineer-2",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 999},
			{"name": "plan-code-lines", "value": 50000},
			{"name": "plan-review-lines", "value": 0},
			{"name": "plan-files", "value": 700},
		},
	})
	h.AdvanceTo(localTime(2026, 12, 1, 10, 0))
	recordEvent(t, architect2, u3, "withdrawn", map[string]any{"note": "withdrawn in period"})

	h.AdvanceTo(localTime(2026, 12, 1, 10, 30))
	u4 := createUnit(t, architect1, project, "Open unit", 0, nil)
	recordEvent(t, architect1, u4, "dispatched", map[string]any{"assignee": "engineer-1"})

	// Links and telemetry on U1 and its work items.
	h.AdvanceTo(localTime(2026, 12, 1, 11, 0))
	workflowLink := linkAgent(t, engineer1, u1, "workflow", "wf_stats_l2")
	agentLink := linkAgent(t, engineer1, u1Items[0], "agent", "a_stats_l2")
	revokedLink := linkAgent(t, engineer1, u1Items[1], "agent", "a_revoked")
	unlinkAgent(t, engineer1, revokedLink, "registered by mistake")
	_ = workflowLink
	_ = agentLink
	flushTelemetryLedger(t, h)

	at := h.Clock().Now()
	exportLogRecords(t, engineer1,
		apiRequestRecord(1, at, 1000, 100, 200, 50, "", "", "wf_stats_l2"),
		apiRequestRecord(2, at, 2000, 200, 300, 100, "a_stats_l2", "", ""),
		apiRequestRecord(3, at, 300, 30, 40, 10, "", "", ""),
		apiRequestRecord(4, at, 40, 4, 5, 1, "a_unregistered", "", ""),
		toolResultRecord(5, at, "Bash", true),
		toolResultRecord(6, at, "Bash", false),
		toolResultRecord(7, at, "Bash", true),
		toolResultRecord(8, at, "Read", true),
	)
	flushTelemetryUntil(t, h, "stats telemetry events", 8)

	query := statsQuery(project, "2026-12-01", "2026-12-07")
	report, raw := getReport(t, h, query)
	if report.Project != project || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Fatalf("report header = %q %s..%s", report.Project, report.From, report.To)
	}
	if len(report.Units) != 3 {
		t.Fatalf("units = %d, want 3: %s", len(report.Units), raw)
	}
	if got := []int64{int64(report.Units[0].Item.ID), int64(report.Units[1].Item.ID), int64(report.Units[2].Item.ID)}; !sameIDs(got, []int64{u2, u1, u3}) {
		t.Fatalf("unit order = %v, want [%d %d %d]", got, u2, u1, u3)
	}
	if got := []string{report.Units[0].Ended, report.Units[1].Ended, report.Units[2].Ended}; !sameStrings(got, []string{"completed", "landed", "withdrawn"}) {
		t.Fatalf("ended values = %v", got)
	}

	u2Row := report.Units[0]
	if u2Row.Item.Kind != "unit" || u2Row.Item.Title != "Completed unit" || u2Row.Item.Issue != nil || u2Row.Item.Status != "Completed" {
		t.Errorf("U2 item = %+v", u2Row.Item)
	}
	if !u2Row.EndedAt.Equal(localTime(2026, 12, 1, 0, 0)) {
		t.Errorf("U2 ended_at = %s, want %s", u2Row.EndedAt, localTime(2026, 12, 1, 0, 0))
	}
	requireIntPtr(t, "U2 plan work_items", u2Row.Plan.WorkItems, 1)
	requireIntPtr(t, "U2 plan longest_chain", u2Row.Plan.LongestChain, 1)
	requireIntPtr(t, "U2 plan first_batch", u2Row.Plan.FirstBatch, 1)
	requireIntPtr(t, "U2 plan declared_items", u2Row.Plan.DeclaredItems, 2)
	requireIntPtr(t, "U2 plan code_lines", u2Row.Plan.CodeLines, 300)
	requireIntPtr(t, "U2 plan files", u2Row.Plan.Files, 3)
	if u2Row.Submitted == nil || u2Row.Submitted.State != "no-commits" || u2Row.Submitted.Commits != nil ||
		u2Row.Submitted.Base != nil || u2Row.Submitted.BaseDerived != nil || u2Row.Submitted.Code != nil ||
		u2Row.Submitted.Test != nil || u2Row.Submitted.Docs != nil || u2Row.Submitted.Generated != nil {
		t.Errorf("U2 submitted = %+v, want state no-commits with null numbers", u2Row.Submitted)
	}
	if u2Row.Landed != nil {
		t.Errorf("U2 landed = %+v, want null", u2Row.Landed)
	}
	if u2Row.Review != (statsapi.Review{}) {
		t.Errorf("U2 review = %+v, want zero", u2Row.Review)
	}
	requirePhases(t, "U2 phases", u2Row.Phases, map[string]phaseWant{
		"approved..completed": {34200, 1},
		"created..dispatched": {5400, 1},
		"dispatched..started": {1800, 1},
		"started..submitted":  {7200, 1},
		"submitted..approved": {3600, 1},
	})
	if u2Row.Waits != (statsapi.Waits{}) || u2Row.Blocked != (statsapi.Blocked{}) || u2Row.Tokens != (statsapi.UnitTokens{}) {
		t.Errorf("U2 waits/blocked/tokens = %+v / %+v / %+v, want zeros", u2Row.Waits, u2Row.Blocked, u2Row.Tokens)
	}

	u1Row := report.Units[1]
	if u1Row.Item.Title != "Rich landed unit" || u1Row.Item.Issue != nil || u1Row.Item.Status != "Landed" {
		t.Errorf("U1 item = %+v", u1Row.Item)
	}
	if !u1Row.EndedAt.Equal(localTime(2026, 12, 1, 8, 20)) {
		t.Errorf("U1 ended_at = %s", u1Row.EndedAt)
	}
	requireIntPtr(t, "U1 plan work_items", u1Row.Plan.WorkItems, 3)
	requireIntPtr(t, "U1 plan longest_chain", u1Row.Plan.LongestChain, 1)
	requireIntPtr(t, "U1 plan first_batch", u1Row.Plan.FirstBatch, 3)
	requireIntPtr(t, "U1 plan declared_items", u1Row.Plan.DeclaredItems, 7)
	requireIntPtr(t, "U1 plan code_lines", u1Row.Plan.CodeLines, 1000)
	requireIntPtr(t, "U1 plan files", u1Row.Plan.Files, 15)
	requireReadySize(t, "U1 submitted", u1Row.Submitted, 1, u1Base, [3]int{1, 5, 0}, [3]int{1, 2, 0}, [3]int{1, 3, 0}, [3]int{1, 1, 0})
	requireReadySize(t, "U1 landed", u1Row.Landed, 1, u1Base, [3]int{1, 5, 0}, [3]int{1, 2, 0}, [3]int{1, 3, 0}, [3]int{1, 1, 0})
	if u1Row.Review.Rounds != 2 || u1Row.Review.ReturnedItems != 4 || u1Row.Review.HandledItems != 4 {
		t.Errorf("U1 review = %+v, want 2/4/4", u1Row.Review)
	}
	requirePhases(t, "U1 phases", u1Row.Phases, map[string]phaseWant{
		"approved..boarded":   {600, 1},
		"boarded..landed":     {600, 1},
		"created..dispatched": {55800, 1},
		"dispatched..started": {6000, 1},
		"returned..started":   {600, 1},
		"returned..submitted": {600, 1},
		"started..submitted":  {14400, 2},
		"submitted..approved": {600, 1},
		"submitted..returned": {1200, 2},
	})
	if u1Row.Waits.Answer != (statsapi.Wait{Seconds: 2400, Count: 1}) ||
		u1Row.Waits.Load != (statsapi.Wait{Seconds: 1500, Count: 1}) ||
		u1Row.Waits.Conflict != (statsapi.Wait{Seconds: 300, Count: 1}) ||
		u1Row.Waits.External != (statsapi.Wait{Seconds: 1200, Count: 1}) {
		t.Errorf("U1 waits = %+v, want answer/load/conflict/external 2400/1500/300/1200 each once", u1Row.Waits)
	}
	if u1Row.Blocked != (statsapi.Blocked{Start: 1800, Board: 7200, Pending: 1800}) {
		t.Errorf("U1 blocked = %+v, want 1800/7200/1800", u1Row.Blocked)
	}
	if u1Row.Tokens != (statsapi.UnitTokens{Input: 3000, Output: 300, CacheRead: 500, CacheCreation: 150, Links: 2}) {
		t.Errorf("U1 tokens = %+v, want 3000/300/500/150 with 2 active links", u1Row.Tokens)
	}

	u3Row := report.Units[2]
	if u3Row.Item.Title != "Withdrawn unit" || u3Row.Ended != "withdrawn" || !u3Row.EndedAt.Equal(localTime(2026, 12, 1, 10, 0)) {
		t.Errorf("U3 header = %+v ended=%s at=%s", u3Row.Item, u3Row.Ended, u3Row.EndedAt)
	}
	requireIntPtr(t, "U3 plan declared_items", u3Row.Plan.DeclaredItems, 999)
	requireIntPtr(t, "U3 plan code_lines", u3Row.Plan.CodeLines, 50000)
	requireIntPtr(t, "U3 plan files", u3Row.Plan.Files, 700)
	if u3Row.Submitted != nil || u3Row.Landed != nil {
		t.Errorf("U3 sizes = %+v / %+v, want null", u3Row.Submitted, u3Row.Landed)
	}

	summary := report.Summary
	if summary.Counts != (statsapi.SummaryCounts{Landed: 1, Completed: 1, Withdrawn: 1}) {
		t.Errorf("summary counts = %+v, want 1/1/1", summary.Counts)
	}
	requireStat(t, "plan.work_items", summary.Plan.WorkItems, 2, 4)
	requireStat(t, "plan.longest_chain", summary.Plan.LongestChain, 1, 2)
	requireStat(t, "plan.first_batch", summary.Plan.FirstBatch, 2, 4)
	requireStat(t, "plan.declared_items", summary.Plan.DeclaredItems, 4.5, 9)
	requireStat(t, "plan.code_lines", summary.Plan.CodeLines, 650, 1300)
	requireStat(t, "plan.files", summary.Plan.Files, 9, 18)
	requireStat(t, "submitted.commits", summary.Submitted.Commits, 1, 1)
	requireStat(t, "submitted.code.files", summary.Submitted.Code.Files, 1, 1)
	requireStat(t, "submitted.code.added", summary.Submitted.Code.Added, 5, 5)
	requireStat(t, "submitted.code.deleted", summary.Submitted.Code.Deleted, 0, 0)
	requireStat(t, "submitted.test.added", summary.Submitted.Test.Added, 2, 2)
	requireStat(t, "submitted.docs.added", summary.Submitted.Docs.Added, 3, 3)
	requireStat(t, "submitted.generated.added", summary.Submitted.Generated.Added, 1, 1)
	requireStat(t, "landed.commits", summary.Landed.Commits, 1, 1)
	requireStat(t, "landed.code.added", summary.Landed.Code.Added, 5, 5)
	requireStat(t, "landed.code.deleted", summary.Landed.Code.Deleted, 0, 0)
	requireStat(t, "review.rounds", summary.Review.Rounds, 1, 2)
	requireStat(t, "review.returned_items", summary.Review.ReturnedItems, 2, 4)
	requireStat(t, "review.handled_items", summary.Review.HandledItems, 2, 4)
	requireStat(t, "waits.answer.seconds", summary.Waits.Answer.Seconds, 1200, 2400)
	requireStat(t, "waits.answer.count", summary.Waits.Answer.Count, 0.5, 1)
	requireStat(t, "waits.load.seconds", summary.Waits.Load.Seconds, 750, 1500)
	requireStat(t, "waits.conflict.seconds", summary.Waits.Conflict.Seconds, 150, 300)
	requireStat(t, "waits.external.seconds", summary.Waits.External.Seconds, 600, 1200)
	requireStat(t, "blocked.start", summary.Blocked.Start, 900, 1800)
	requireStat(t, "blocked.board", summary.Blocked.Board, 3600, 7200)
	requireStat(t, "blocked.pending", summary.Blocked.Pending, 900, 1800)
	requireStat(t, "tokens.input", summary.Tokens.Input, 1500, 3000)
	requireStat(t, "tokens.output", summary.Tokens.Output, 150, 300)
	requireStat(t, "tokens.cache_read", summary.Tokens.CacheRead, 250, 500)
	requireStat(t, "tokens.cache_creation", summary.Tokens.CacheCreation, 75, 150)
	requireStat(t, "tokens.links", summary.Tokens.Links, 1, 2)
	requirePhaseSummary(t, summary.Phases, "started..submitted", 10800, 21600, 1.5, 3)
	requirePhaseSummary(t, summary.Phases, "created..dispatched", 30600, 61200, 1, 2)
	requirePhaseSummary(t, summary.Phases, "submitted..approved", 2100, 4200, 1, 2)
	requirePhaseSummary(t, summary.Phases, "approved..completed", 34200, 34200, 1, 1)
	requirePhaseSummary(t, summary.Phases, "submitted..returned", 1200, 1200, 2, 2)
	requirePhaseSummary(t, summary.Phases, "returned..started", 600, 600, 1, 1)
	if len(summary.Phases) != 10 {
		t.Errorf("summary phases = %d entries, want 10: %+v", len(summary.Phases), summary.Phases)
	}

	if len(report.Sessions) != 4 {
		t.Fatalf("sessions = %d, want 4: %+v", len(report.Sessions), report.Sessions)
	}
	wantSessions := []string{"architect-1", "architect-2-final", "engineer-1", "engineer-2"}
	for i, name := range wantSessions {
		if report.Sessions[i].Session != name {
			t.Errorf("session %d = %q, want %q", i, report.Sessions[i].Session, name)
		}
	}
	eng := report.Sessions[2]
	wantOverhead := statsapi.TokenGroup{Input: 300, Output: 30, CacheRead: 40, CacheCreation: 10, Total: 380}
	wantAttributed := statsapi.TokenGroup{Input: 3000, Output: 300, CacheRead: 500, CacheCreation: 150, Total: 3950}
	wantUnattributed := statsapi.TokenGroup{Input: 40, Output: 4, CacheRead: 5, CacheCreation: 1, Total: 50}
	wantTotal := statsapi.TokenGroup{Input: 3340, Output: 334, CacheRead: 545, CacheCreation: 161, Total: 4380}
	if eng.Tokens.Overhead != wantOverhead || eng.Tokens.Attributed != wantAttributed ||
		eng.Tokens.Unattributed != wantUnattributed || eng.Tokens.Total != wantTotal {
		t.Errorf("engineer-1 tokens = %+v, want total=%+v overhead=%+v attributed=%+v unattributed=%+v",
			eng.Tokens, wantTotal, wantOverhead, wantAttributed, wantUnattributed)
	}
	if eng.Requests != 4 {
		t.Errorf("engineer-1 requests = %d, want 4", eng.Requests)
	}
	wantTools := []statsapi.ToolUse{{Name: "Bash", Calls: 3, Failures: 1}, {Name: "Read", Calls: 1, Failures: 0}}
	if len(eng.Tools) != len(wantTools) || eng.Tools[0] != wantTools[0] || eng.Tools[1] != wantTools[1] {
		t.Errorf("engineer-1 tools = %+v, want %+v", eng.Tools, wantTools)
	}
	for i, row := range report.Sessions {
		if i == 2 {
			continue
		}
		if row.Tokens != (statsapi.SessionTokens{}) || row.Requests != 0 || row.Tools == nil || len(row.Tools) != 0 {
			t.Errorf("session %s = %+v, want zero tokens, zero requests and empty tools", row.Session, row)
		}
	}

	// Repeated requests return the same report without caching stale data.
	again, rawAgain := getReport(t, h, query)
	if string(rawAgain) != string(raw) {
		t.Errorf("repeated report body changed:\nfirst: %s\nsecond: %s", raw, rawAgain)
	}
	if len(again.Units) != 3 {
		t.Errorf("repeated report units = %d, want 3", len(again.Units))
	}

	checkReportRendering(t, report)
}

// TestStatsRetiredSessions checks strictly decoded reports list retired project sessions with usage in range, mark them retired and still list current owners and assignees with zero usage.
func TestStatsRetiredSessions(t *testing.T) {
	const project = l2Project
	const otherProject = "example/stats-l2-other"
	h := newQuietHarness(t, localTime(2026, 12, 1, 9, 0))
	h.Register(project)
	h.Register(otherProject)
	owner := h.Session(project, "owner-a")
	assignee := h.Session(project, "assignee-a")
	retired := h.Session(project, "retired-a")
	h.Session(project, "idle-a")
	other := h.Session(otherProject, "other-b")

	h.AdvanceTo(localTime(2026, 12, 2, 10, 0))
	at := h.Clock().Now()
	exportLogRecords(t, retired,
		apiRequestRecord(1, at, 100, 20, 30, 10, "", "", ""),
		toolResultRecord(2, at, "Bash", true),
		toolResultRecord(3, at, "Bash", false),
		toolResultRecord(4, at, "Read", true),
	)
	exportLogRecords(t, other,
		apiRequestRecord(1, at, 50, 5, 0, 0, "", "", ""),
	)
	flushTelemetryUntil(t, h, "retired session telemetry", 5)

	if result := h.DB().Exec(`UPDATE sessions SET offline_since = ? WHERE name = ?`, h.Clock().Now().UTC(), "retired-a"); result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("marking retired-a offline: %d rows, %v", result.RowsAffected, result.Error)
	}
	callTool(t, owner, "session.retire", map[string]any{"name": "retired-a"}, nil)
	h.Settle()

	h.AdvanceTo(localTime(2026, 12, 5, 10, 0))
	unit := createUnit(t, owner, project, "Unit with other owner and assignee", 0, nil)
	recordEvent(t, owner, unit, "dispatched", map[string]any{"assignee": "assignee-a"})
	h.AdvanceTo(localTime(2026, 12, 5, 11, 0))
	recordEvent(t, assignee, unit, "started", nil)
	h.AdvanceTo(localTime(2026, 12, 5, 12, 0))
	recordEvent(t, owner, unit, "completed", nil)
	h.Settle()

	report, _ := getReport(t, h, statsQuery(project, "2026-12-01", "2026-12-07"))
	if len(report.Units) != 1 || int64(report.Units[0].Item.ID) != unit {
		t.Fatalf("report units = %+v, want only unit %d", report.Units, unit)
	}
	wantNames := []string{"assignee-a", "owner-a", "retired-a"}
	if len(report.Sessions) != len(wantNames) {
		t.Fatalf("report sessions = %+v, want %v", report.Sessions, wantNames)
	}
	byName := make(map[string]statsapi.SessionRow, len(report.Sessions))
	for i, name := range wantNames {
		if report.Sessions[i].Session != name {
			t.Errorf("session %d = %q, want %q", i, report.Sessions[i].Session, name)
		}
		byName[report.Sessions[i].Session] = report.Sessions[i]
	}
	for _, name := range []string{"owner-a", "assignee-a"} {
		row := byName[name]
		if row.Retired || row.Tokens != (statsapi.SessionTokens{}) || row.Requests != 0 || row.Tools == nil || len(row.Tools) != 0 {
			t.Errorf("session %s = %+v, want active with zero usage", name, row)
		}
	}
	retiredRow := byName["retired-a"]
	wantOverhead := statsapi.TokenGroup{Input: 100, Output: 20, CacheRead: 30, CacheCreation: 10, Total: 160}
	if !retiredRow.Retired || retiredRow.Requests != 1 ||
		retiredRow.Tokens.Overhead != wantOverhead || retiredRow.Tokens.Total != wantOverhead ||
		retiredRow.Tokens.Attributed != (statsapi.TokenGroup{}) || retiredRow.Tokens.Unattributed != (statsapi.TokenGroup{}) {
		t.Errorf("retired session = %+v, want retired with overhead and total %+v and 1 request", retiredRow, wantOverhead)
	}
	wantTools := []statsapi.ToolUse{{Name: "Bash", Calls: 2, Failures: 1}, {Name: "Read", Calls: 1, Failures: 0}}
	if len(retiredRow.Tools) != len(wantTools) || retiredRow.Tools[0] != wantTools[0] || retiredRow.Tools[1] != wantTools[1] {
		t.Errorf("retired session tools = %+v, want %+v", retiredRow.Tools, wantTools)
	}

	later, _ := getReport(t, h, statsQuery(project, "2026-12-04", "2026-12-07"))
	if len(later.Units) != 1 || int64(later.Units[0].Item.ID) != unit {
		t.Fatalf("second report units = %+v, want only unit %d", later.Units, unit)
	}
	wantOtherNames := []string{"assignee-a", "owner-a"}
	if len(later.Sessions) != len(wantOtherNames) {
		t.Fatalf("second report sessions = %+v, want %v", later.Sessions, wantOtherNames)
	}
	for i, name := range wantOtherNames {
		row := later.Sessions[i]
		if row.Session != name || row.Retired || row.Tokens != (statsapi.SessionTokens{}) || row.Requests != 0 ||
			row.Tools == nil || len(row.Tools) != 0 {
			t.Errorf("second report session %d = %+v, want %s active with zero usage", i, row, name)
		}
	}
}

type phaseWant struct {
	seconds float64
	count   int
}

func sameIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func requireIntPtr(t *testing.T, label string, got *int, want int) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %d", label, got, want)
	}
}

func requireFloatPtr(t *testing.T, label string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %g", label, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %g, want %g", label, *got, want)
	}
}

func requireStat(t *testing.T, label string, got statsapi.Stat, wantMedian, wantTotal float64) {
	t.Helper()
	requireFloatPtr(t, label+".median", got.Median, wantMedian)
	requireFloatPtr(t, label+".total", got.Total, wantTotal)
}

func requirePhaseSummary(t *testing.T, phases map[string]statsapi.PhaseSummary, name string, wantSecondsMedian, wantSecondsTotal, wantCountMedian, wantCountTotal float64) {
	t.Helper()
	phase, ok := phases[name]
	if !ok {
		t.Errorf("summary phase %q missing", name)
		return
	}
	requireStat(t, "summary phase "+name+" seconds", phase.Seconds, wantSecondsMedian, wantSecondsTotal)
	requireStat(t, "summary phase "+name+" count", phase.Count, wantCountMedian, wantCountTotal)
}

func requirePhases(t *testing.T, label string, got []statsapi.Phase, want map[string]phaseWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s has %d entries, want %d: %+v", label, len(got), len(want), got)
	}
	seen := make(map[string]bool, len(got))
	for _, phase := range got {
		expected, ok := want[phase.Name]
		if !ok {
			t.Errorf("%s has unexpected phase %q", label, phase.Name)
			continue
		}
		seen[phase.Name] = true
		if phase.Seconds != expected.seconds || phase.Count != expected.count {
			t.Errorf("%s phase %s = %g/%d, want %g/%d", label, phase.Name, phase.Seconds, phase.Count, expected.seconds, expected.count)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s is missing phase %q", label, name)
		}
	}
}

func requireReadySize(t *testing.T, label string, size *statsapi.Size, commits int, base string, code, test, docs, generated [3]int) {
	t.Helper()
	if size == nil {
		t.Errorf("%s = nil, want ready size", label)
		return
	}
	if size.State != "ready" {
		t.Errorf("%s state = %q, want ready", label, size.State)
	}
	requireIntPtr(t, label+" commits", size.Commits, commits)
	if size.Base == nil || *size.Base != base {
		t.Errorf("%s base = %v, want %q", label, size.Base, base)
	}
	if size.BaseDerived == nil || *size.BaseDerived {
		t.Errorf("%s base_derived = %v, want false", label, size.BaseDerived)
	}
	categories := []struct {
		name string
		got  *statsapi.SizeLines
		want [3]int
	}{
		{"code", size.Code, code},
		{"test", size.Test, test},
		{"docs", size.Docs, docs},
		{"generated", size.Generated, generated},
	}
	for _, category := range categories {
		if category.got == nil {
			t.Errorf("%s %s = nil, want %v", label, category.name, category.want)
			continue
		}
		if category.got.Files != category.want[0] || category.got.Added != category.want[1] || category.got.Deleted != category.want[2] {
			t.Errorf("%s %s = %+v, want files=%d added=%d deleted=%d",
				label, category.name, category.got, category.want[0], category.want[1], category.want[2])
		}
	}
}

func checkReportRendering(t *testing.T, report statsapi.Report) {
	t.Helper()
	var table bytes.Buffer
	if err := statsapi.RenderTable(&table, report); err != nil {
		t.Fatalf("RenderTable: %v", err)
	}
	sections := strings.Split(strings.TrimSuffix(table.String(), "\n"), "\n\n")
	if len(sections) != 3 {
		t.Fatalf("table has %d sections, want 3:\n%s", len(sections), table.String())
	}
	if !strings.HasPrefix(sections[0], "item_id") || !strings.Contains(sections[0], "plan_work_items") {
		t.Errorf("first table is not units:\n%s", sections[0])
	}
	if !strings.HasPrefix(sections[1], "metric") || !strings.Contains(sections[1], "counts.landed") {
		t.Errorf("second table is not summary:\n%s", sections[1])
	}
	if !strings.HasPrefix(sections[2], "session") {
		t.Errorf("third table is not sessions:\n%s", sections[2])
	}
	sessionHeader := strings.Fields(strings.SplitN(sections[2], "\n", 2)[0])
	wantSessionHeader := []string{"session", "retired", "tokens_total", "tokens_overhead", "tokens_attributed", "tokens_unattributed", "requests", "tools"}
	if !sameStrings(sessionHeader, wantSessionHeader) {
		t.Errorf("session table header = %v, want %v", sessionHeader, wantSessionHeader)
	}
	if strings.Contains(sections[2], "tokens_total_input") {
		t.Errorf("session table exposes token classes:\n%s", sections[2])
	}
	if !strings.Contains(sections[2], "engineer-1") || !strings.Contains(sections[2], "4380") ||
		!strings.Contains(sections[2], "3950") || !strings.Contains(sections[2], "Bash:3:1 Read:1:0") ||
		!strings.Contains(sections[2], "false") {
		t.Errorf("session table lacks engineer-1 totals, retired value or tools:\n%s", sections[2])
	}

	unitsCSV := readCSV(t, report, "units")
	wantUnitsHeader := []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"ended", "ended_at",
		"plan_work_items", "plan_longest_chain", "plan_first_batch",
		"plan_declared_items", "plan_code_lines", "plan_files",
	}
	wantUnitsHeader = append(wantUnitsHeader, sizeCSVHeader("submitted")...)
	wantUnitsHeader = append(wantUnitsHeader, sizeCSVHeader("landed")...)
	wantUnitsHeader = append(wantUnitsHeader,
		"review_rounds", "review_returned_items", "review_handled_items",
		"phases",
		"waits_answer_seconds", "waits_answer_count",
		"waits_load_seconds", "waits_load_count",
		"waits_conflict_seconds", "waits_conflict_count",
		"waits_external_seconds", "waits_external_count",
		"blocked_start", "blocked_board", "blocked_pending",
		"tokens_input", "tokens_output", "tokens_cache_read",
		"tokens_cache_creation", "tokens_links",
	)
	if !sameStrings(unitsCSV[0], wantUnitsHeader) {
		t.Fatalf("units CSV header = %v, want %v", unitsCSV[0], wantUnitsHeader)
	}
	if len(unitsCSV) != 4 {
		t.Fatalf("units CSV rows = %d, want 4 including header", len(unitsCSV))
	}
	col := headerIndex(unitsCSV[0])
	u1CSV := findRowByID(t, unitsCSV, col, int64(report.Units[1].Item.ID))
	checks := map[string]string{
		"item_kind": "unit", "item_title": "Rich landed unit", "item_issue": "", "item_status": "Landed",
		"ended": "landed", "plan_work_items": "3", "plan_longest_chain": "1", "plan_first_batch": "3",
		"plan_declared_items": "7", "plan_code_lines": "1000", "plan_files": "15",
		"submitted_state": "ready", "submitted_commits": "1", "submitted_base_derived": "false",
		"submitted_code_files": "1", "submitted_code_added": "5", "submitted_code_deleted": "0",
		"submitted_test_files": "1", "submitted_test_added": "2", "submitted_test_deleted": "0",
		"submitted_docs_files": "1", "submitted_docs_added": "3", "submitted_docs_deleted": "0",
		"submitted_generated_files": "1", "submitted_generated_added": "1", "submitted_generated_deleted": "0",
		"landed_state": "ready", "landed_commits": "1", "landed_code_added": "5",
		"review_rounds": "2", "review_returned_items": "4", "review_handled_items": "4",
		"waits_answer_seconds": "2400", "waits_answer_count": "1",
		"waits_load_seconds": "1500", "waits_load_count": "1",
		"waits_conflict_seconds": "300", "waits_conflict_count": "1",
		"waits_external_seconds": "1200", "waits_external_count": "1",
		"blocked_start": "1800", "blocked_board": "7200", "blocked_pending": "1800",
		"tokens_input": "3000", "tokens_output": "300", "tokens_cache_read": "500",
		"tokens_cache_creation": "150", "tokens_links": "2",
	}
	for header, want := range checks {
		if got := u1CSV[col[header]]; got != want {
			t.Errorf("units CSV %s = %q, want %q", header, got, want)
		}
	}
	wantPhasesCell := "approved..boarded:600:1 boarded..landed:600:1 created..dispatched:55800:1 dispatched..started:6000:1 returned..started:600:1 returned..submitted:600:1 started..submitted:14400:2 submitted..approved:600:1 submitted..returned:1200:2"
	if got := u1CSV[col["phases"]]; got != wantPhasesCell {
		t.Errorf("units CSV phases = %q, want %q", got, wantPhasesCell)
	}
	u2CSV := findRowByID(t, unitsCSV, col, int64(report.Units[0].Item.ID))
	for header, want := range map[string]string{
		"item_title": "Completed unit", "item_issue": "", "ended": "completed",
		"submitted_state": "no-commits", "submitted_commits": "", "submitted_base": "",
		"submitted_base_derived": "", "submitted_code_files": "", "submitted_code_added": "",
		"landed_state": "", "landed_commits": "", "landed_code_added": "",
		"review_rounds": "0", "waits_answer_seconds": "0", "blocked_start": "0", "tokens_input": "0",
	} {
		if got := u2CSV[col[header]]; got != want {
			t.Errorf("U2 CSV %s = %q, want %q", header, got, want)
		}
	}

	summaryCSV := readCSV(t, report, "summary")
	if !sameStrings(summaryCSV[0], []string{"metric", "median", "total", "count"}) {
		t.Fatalf("summary CSV header = %v", summaryCSV[0])
	}
	if len(summaryCSV) != 75 {
		t.Errorf("summary CSV rows = %d, want 75 including header", len(summaryCSV))
	}
	summaryRows := make(map[string][]string, len(summaryCSV))
	metricOrder := make([]string, 0, len(summaryCSV)-1)
	for _, row := range summaryCSV[1:] {
		summaryRows[row[0]] = row
		metricOrder = append(metricOrder, row[0])
	}
	for metric, want := range map[string][]string{
		"counts.landed":                      {"counts.landed", "", "", "1"},
		"counts.withdrawn":                   {"counts.withdrawn", "", "", "1"},
		"plan.code_lines":                    {"plan.code_lines", "650", "1300", ""},
		"plan.declared_items":                {"plan.declared_items", "4.5", "9", ""},
		"submitted.code.added":               {"submitted.code.added", "5", "5", ""},
		"phases.started..submitted.seconds":  {"phases.started..submitted.seconds", "10800", "21600", ""},
		"phases.started..submitted.count":    {"phases.started..submitted.count", "1.5", "3", ""},
		"phases.approved..completed.seconds": {"phases.approved..completed.seconds", "34200", "34200", ""},
		"waits.answer.seconds":               {"waits.answer.seconds", "1200", "2400", ""},
		"tokens.input":                       {"tokens.input", "1500", "3000", ""},
	} {
		got, ok := summaryRows[metric]
		if !ok {
			t.Errorf("summary CSV missing row %q", metric)
			continue
		}
		if !sameStrings(got, want) {
			t.Errorf("summary CSV %s = %v, want %v", metric, got, want)
		}
	}
	if metricOrder[0] != "counts.landed" || metricOrder[len(metricOrder)-1] != "tokens.links" {
		t.Errorf("summary CSV metric order first=%q last=%q", metricOrder[0], metricOrder[len(metricOrder)-1])
	}
	approvedIndex := indexOf(metricOrder, "phases.approved..boarded.seconds")
	startedIndex := indexOf(metricOrder, "phases.started..submitted.seconds")
	if approvedIndex < 0 || startedIndex < 0 || approvedIndex >= startedIndex {
		t.Errorf("summary phase order approved=%d started=%d, want approved first", approvedIndex, startedIndex)
	}

	sessionsCSV := readCSV(t, report, "sessions")
	wantSessionsHeader := []string{"session", "retired"}
	for _, prefix := range []string{"tokens_total", "tokens_overhead", "tokens_attributed", "tokens_unattributed"} {
		for _, suffix := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			wantSessionsHeader = append(wantSessionsHeader, prefix+"_"+suffix)
		}
	}
	wantSessionsHeader = append(wantSessionsHeader, "requests", "tools")
	if len(wantSessionsHeader) != 24 {
		t.Fatalf("sessions CSV header has %d columns, want 24", len(wantSessionsHeader))
	}
	if !sameStrings(sessionsCSV[0], wantSessionsHeader) {
		t.Fatalf("sessions CSV header = %v, want %v", sessionsCSV[0], wantSessionsHeader)
	}
	if len(sessionsCSV) != 5 {
		t.Fatalf("sessions CSV rows = %d, want 5 including header", len(sessionsCSV))
	}
	sessionCol := headerIndex(sessionsCSV[0])
	wantEngineerRow := []string{
		"engineer-1", "false",
		"3340", "334", "545", "161", "4380",
		"300", "30", "40", "10", "380",
		"3000", "300", "500", "150", "3950",
		"40", "4", "5", "1", "50",
		"4", "Bash:3:1 Read:1:0",
	}
	engineerRow := findRowByColumn(t, sessionsCSV, sessionCol["session"], "engineer-1")
	if !sameStrings(engineerRow, wantEngineerRow) {
		t.Errorf("engineer-1 sessions CSV = %v, want %v", engineerRow, wantEngineerRow)
	}
	for _, name := range []string{"architect-1", "architect-2-final", "engineer-2"} {
		row := findRowByColumn(t, sessionsCSV, sessionCol["session"], name)
		if got := row[sessionCol["retired"]]; got != "false" {
			t.Errorf("session %s CSV retired = %q, want false", name, got)
		}
		for i := 2; i < len(row)-1; i++ {
			if row[i] != "0" {
				t.Errorf("session %s CSV column %d = %q, want 0", name, i, row[i])
			}
		}
		if got := row[sessionCol["tools"]]; got != "" {
			t.Errorf("session %s CSV tools = %q, want empty", name, got)
		}
	}

	var bad bytes.Buffer
	if err := statsapi.RenderCSV(&bad, report, "bogus"); err == nil {
		t.Error("RenderCSV with bogus table returned nil error")
	}
	if bad.Len() != 0 {
		t.Errorf("RenderCSV with bogus table wrote %q before failing", bad.String())
	}
}

func sizeCSVHeader(prefix string) []string {
	return []string{
		prefix + "_state", prefix + "_commits", prefix + "_base", prefix + "_base_derived",
		prefix + "_code_files", prefix + "_code_added", prefix + "_code_deleted",
		prefix + "_test_files", prefix + "_test_added", prefix + "_test_deleted",
		prefix + "_docs_files", prefix + "_docs_added", prefix + "_docs_deleted",
		prefix + "_generated_files", prefix + "_generated_added", prefix + "_generated_deleted",
	}
}

func readCSV(t *testing.T, report statsapi.Report, table string) [][]string {
	t.Helper()
	var buf bytes.Buffer
	if err := statsapi.RenderCSV(&buf, report, table); err != nil {
		t.Fatalf("RenderCSV %s: %v", table, err)
	}
	rows, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("parsing %s CSV: %v", table, err)
	}
	return rows
}

func headerIndex(header []string) map[string]int {
	out := make(map[string]int, len(header))
	for i, name := range header {
		out[name] = i
	}
	return out
}

func findRowByID(t *testing.T, rows [][]string, col map[string]int, id int64) []string {
	t.Helper()
	return findRowByColumn(t, rows, col["item_id"], strconv.FormatInt(id, 10))
}

func findRowByColumn(t *testing.T, rows [][]string, column int, value string) []string {
	t.Helper()
	for _, row := range rows[1:] {
		if row[column] == value {
			return row
		}
	}
	t.Fatalf("no CSV row with column %d = %q in %v", column, value, rows)
	return nil
}

func indexOf(values []string, target string) int {
	for i, value := range values {
		if value == target {
			return i
		}
	}
	return -1
}

func tableCounts(t *testing.T, h *statsHarness) map[string]int64 {
	t.Helper()
	var tables []string
	if err := h.DB().Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables).Error; err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	out := make(map[string]int64, len(tables))
	for _, name := range tables {
		var count int64
		if err := h.DB().Raw(fmt.Sprintf(`SELECT count(*) FROM "%s"`, strings.ReplaceAll(name, `"`, `""`))).Scan(&count).Error; err != nil {
			t.Fatalf("counting %s: %v", name, err)
		}
		out[name] = count
	}
	return out
}

// TestStatsNotExposedAsMCPTools checks REQ-stats-013: the session-visible devflow
// tool list contains neither statistics nor defect-origin tools.
func TestStatsNotExposedAsMCPTools(t *testing.T) {
	h := newQuietHarness(t, localTime(2026, 12, 1, 9, 0))
	names := mcpToolNames(t, h)
	if len(names) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	hasLedger := false
	for _, name := range names {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "stats") || strings.Contains(lower, "origins") {
			t.Errorf("tools/list exposes stats tool %q", name)
		}
		if name == "ledger.create" {
			hasLedger = true
		}
	}
	if !hasLedger {
		t.Errorf("tools/list = %v, want ledger.create present so the catalog is populated", names)
	}
}

func TestStatsNoCacheAndNoWrites(t *testing.T) {
	const project = "example/stats-cache"
	h := newQuietHarness(t, localTime(2026, 12, 1, 10, 0))
	h.Register(project)
	owner := h.Session(project, "architect-cache")
	assignee := h.Session(project, "engineer-cache")

	createCompleted := func(title string) int64 {
		unit := createUnit(t, owner, project, title, 0, nil)
		recordEvent(t, assignee, unit, "started", nil)
		recordEvent(t, owner, unit, "completed", nil)
		return unit
	}
	first := createCompleted("First cached unit")
	query := statsQuery(project, "2026-12-01", "2026-12-07")
	h.Settle()

	before := tableCounts(t, h)
	report1, raw1 := getReport(t, h, query)
	if len(report1.Units) != 1 || int64(report1.Units[0].Item.ID) != first {
		t.Fatalf("first report units = %+v, want only unit %d", report1.Units, first)
	}
	status, header, raw := h.httpGet(statsPath + "?" + statsQuery("", "2026-12-01", "2026-12-07"))
	requireProblem(t, status, header, raw, http.StatusBadRequest, "urn:devflow:invalid-argument", "project")
	if len(tableCounts(t, h)) != len(before) {
		t.Fatalf("table set changed during read requests")
	}
	for name, count := range before {
		if got := tableCounts(t, h)[name]; got != count {
			t.Errorf("table %s changed from %d to %d after read-only stats requests", name, count, got)
		}
	}

	second := createCompleted("Second cached unit")
	report2, raw2 := getReport(t, h, query)
	if len(report2.Units) != 2 || int64(report2.Units[0].Item.ID) != first || int64(report2.Units[1].Item.ID) != second {
		t.Fatalf("second report units = %+v, want units %d and %d", report2.Units, first, second)
	}
	if string(raw2) == string(raw1) {
		t.Errorf("report did not change after new unit completed; body stayed %s", raw2)
	}
	after := tableCounts(t, h)
	if after["items"] != before["items"]+1 || after["events"] != before["events"]+3 {
		t.Errorf("expected only the new unit writes between reports, before=%v after=%v", before, after)
	}
}
