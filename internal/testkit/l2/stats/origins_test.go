package stats

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"testing"

	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func TestStatsOriginsData(t *testing.T) {
	const project = "example/stats-origins"
	h := newQuietHarness(t, localTime(2026, 11, 30, 9, 0))
	h.Register(project)
	owner := h.Session(project, "architect-origins")
	engineer := h.Session(project, "engineer-origins")

	// Writer unit supplies the traced lines. It has no issue, so it gets no trace itself.
	writer := createUnit(t, owner, project, "Writer unit", 0, nil)
	writerCommit, writerBase := branchFromTarget(t, h, project, "feature/writer", map[string]string{
		"shared.txt": "one\ntwo\nthree\nfour\n",
	})
	landBranch(t, h, project, "feature/writer")
	recordEvent(t, owner, writer, "landed", map[string]any{"commit": writerCommit, "base": writerBase})

	// Pre-upgrade unit is at origins-from, so it must never be listed.
	preIssueCreated := localTime(2026, 11, 19, 8, 0)
	setGitHubIssue(t, h, project, 71, "Pre-upgrade bug fix", "Bug", preIssueCreated)
	refreshProject(t, h, project)
	preUpgrade := createUnit(t, owner, project, "Pre-upgrade bug fix", 71, nil)
	setOriginsFrom(t, h, preUpgrade)

	fixIssueCreated := localTime(2026, 11, 20, 9, 30)
	setGitHubIssue(t, h, project, 72, "Fix writer text", "Bug", fixIssueCreated)
	taskIssueCreated := localTime(2026, 11, 21, 9, 30)
	setGitHubIssue(t, h, project, 73, "Task issue", "Task", taskIssueCreated)
	refreshProject(t, h, project)

	fixUnit := createUnit(t, owner, project, "Fix writer text", 72, map[string]any{
		"introduced_by": map[string]any{"items": []string{strconv.FormatInt(writer, 10)}},
	})
	taskUnit := createUnit(t, owner, project, "Task issue", 73, nil)
	missingUnit := createUnit(t, owner, project, "Missing issue snapshot", 999, nil)

	preFixCommit, preFixBase := branchFromTarget(t, h, project, "feature/fix", map[string]string{
		"shared.txt": "one\nTWO\nthree\nfour\n",
	})
	h.AdvanceTo(localTime(2026, 12, 2, 10, 0))
	recordEvent(t, owner, preUpgrade, "landed", map[string]any{"commit": writerCommit, "base": writerBase})
	h.AdvanceTo(localTime(2026, 12, 2, 10, 5))
	recordEvent(t, engineer, fixUnit, "landed", map[string]any{"commit": preFixCommit, "base": preFixBase})
	landedAt := h.Clock().Now()
	h.AdvanceTo(localTime(2026, 12, 2, 10, 10))
	recordEvent(t, engineer, taskUnit, "landed", map[string]any{"commit": preFixCommit, "base": preFixBase})
	h.AdvanceTo(localTime(2026, 12, 2, 10, 15))
	recordEvent(t, engineer, missingUnit, "landed", map[string]any{"commit": preFixCommit, "base": preFixBase})
	h.Settle()
	show := waitTraceReady(t, h, owner, fixUnit)
	if len(show.OriginTraces) != 1 || !show.OriginTraces[0].Current ||
		len(show.OriginTraces[0].Units) != 1 || show.OriginTraces[0].Units[0].Item.ID != writer {
		t.Fatalf("fix trace = %+v, want ready current trace for writer unit %d", show.OriginTraces, writer)
	}

	query := statsQuery(project, "2026-12-01", "2026-12-07")
	h.Settle()
	beforeTables := tableCounts(t, h)
	report, raw := getOriginsReport(t, h, query)
	if report.Project != project || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Fatalf("origins header = %q %s..%s", report.Project, report.From, report.To)
	}
	if len(report.Units) != 1 {
		t.Fatalf("origins units = %d, want 1: %s", len(report.Units), raw)
	}
	row := report.Units[0]
	if int64(row.Item.ID) != fixUnit || row.Item.Kind != "unit" || row.Item.Title != "Fix writer text" ||
		row.Item.Issue == nil || *row.Item.Issue != project+"#72" || row.Item.Status != "Landed" {
		t.Errorf("origin item = %+v", row.Item)
	}
	if row.Issue.Number != 72 || row.Issue.Title != "Fix writer text" || !row.Issue.CreatedAt.Equal(fixIssueCreated) {
		t.Errorf("origin issue = %+v, want 72 Fix writer text at %s", row.Issue, fixIssueCreated)
	}
	if !row.LandedAt.Equal(landedAt) {
		t.Errorf("origin landed_at = %s, want %s", row.LandedAt, landedAt)
	}
	if row.IntroducedBy.State != "units" || len(row.IntroducedBy.Items) != 1 || int64(row.IntroducedBy.Items[0].ID) != writer ||
		row.IntroducedBy.Unknown != nil {
		t.Errorf("origin introduced_by = %+v, want writer unit %d", row.IntroducedBy, writer)
	}
	if row.Trace.State != "ready" || row.Trace.Detail != "" || row.Trace.TracedAt == nil {
		t.Errorf("origin trace header = %+v, want ready with traced_at", row.Trace)
	}
	if len(row.Trace.Fixes) != 1 || !strings.EqualFold(row.Trace.Fixes[0].Commit, preFixCommit) || row.Trace.Fixes[0].State != "ready" {
		t.Errorf("origin trace fixes = %+v, want ready fix %s", row.Trace.Fixes, preFixCommit)
	}
	if len(row.Trace.Units) != 1 || int64(row.Trace.Units[0].Item.ID) != writer || row.Trace.Units[0].Lines <= 0 {
		t.Errorf("origin trace units = %+v, want writer unit %d with lines", row.Trace.Units, writer)
	}
	if len(row.Trace.Unmatched) != 0 {
		t.Errorf("origin trace unmatched = %+v, want empty", row.Trace.Unmatched)
	}
	if row.Status != "agree" || len(row.Common) != 1 || int64(row.Common[0].ID) != writer {
		t.Errorf("origin status/common = %q %+v, want agree shared unit %d", row.Status, row.Common, writer)
	}
	if row.Dismissal != nil {
		t.Errorf("origin dismissal = %+v, want nil for agree", row.Dismissal)
	}
	afterTables := tableCounts(t, h)
	for name, count := range beforeTables {
		if got := afterTables[name]; got != count {
			t.Errorf("table %s changed from %d to %d during origins request", name, count, got)
		}
	}

	checkOriginsRendering(t, report, writer, fixUnit, preFixCommit)

	// Disconnect GitHub, the sandbox remote, and observe git; origins must stay identical.
	requestsBefore := len(h.GitHub().Requests())
	repo := h.Repo(project)
	repo.Break()
	h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
	shim := installGitShim(t)
	callsBefore := len(shim.calls())
	status, header, disabledRaw := h.httpGet(originsPath + "?" + query)
	if status != http.StatusOK {
		t.Fatalf("origins status with external sources disconnected = %d: %s", status, disabledRaw)
	}
	requireNoStore(t, header)
	if string(disabledRaw) != string(raw) {
		t.Errorf("origins response changed while external sources were disconnected:\nbefore: %s\nafter:  %s", raw, disabledRaw)
	}
	if got := len(shim.calls()); got != callsBefore {
		t.Errorf("stats origins invoked git %d times while served: %v", got-callsBefore, shim.calls()[callsBefore:])
	}
	if got := len(h.GitHub().Requests()); got != requestsBefore {
		t.Errorf("stats origins sent %d GitHub requests while served", got-requestsBefore)
	}
	repo.Break()
	h.GitHub().Fail(fakegithub.Fault{})
}

func checkOriginsRendering(t *testing.T, report statsapi.OriginsReport, writer, fixUnit int64, fixCommit string) {
	t.Helper()
	var table bytes.Buffer
	if err := statsapi.RenderOriginsTable(&table, report); err != nil {
		t.Fatalf("RenderOriginsTable: %v", err)
	}
	text := table.String()
	if !strings.HasPrefix(text, "item_id") || !strings.Contains(text, "introduced_by_state") || !strings.Contains(text, "dismissal_dismissed") {
		t.Errorf("origins table header missing expected columns:\n%s", text)
	}
	if !strings.Contains(text, "Fix writer text") || !strings.Contains(text, fixCommit) ||
		!strings.Contains(text, strconv.FormatInt(writer, 10)) || !strings.Contains(text, "agree") {
		t.Errorf("origins table row missing values:\n%s", text)
	}

	var csvBuf bytes.Buffer
	if err := statsapi.RenderOriginsCSV(&csvBuf, report); err != nil {
		t.Fatalf("RenderOriginsCSV: %v", err)
	}
	rows, err := csv.NewReader(strings.NewReader(csvBuf.String())).ReadAll()
	if err != nil {
		t.Fatalf("parsing origins CSV: %v", err)
	}
	wantHeader := []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"issue_number", "issue_title", "issue_created_at", "landed_at",
		"introduced_by_state", "introduced_by_items", "introduced_by_unknown",
		"trace_state", "trace_detail", "trace_traced_at",
		"trace_fixes", "trace_units", "trace_unmatched",
		"status", "common",
		"dismissal_dismissed", "dismissal_reason", "dismissal_at",
	}
	if len(rows) != 2 {
		t.Fatalf("origins CSV rows = %d, want 2", len(rows))
	}
	if !sameStrings(rows[0], wantHeader) {
		t.Fatalf("origins CSV header = %v, want %v", rows[0], wantHeader)
	}
	data := rows[1]
	col := headerIndex(rows[0])
	checks := map[string]string{
		"item_id": strconv.FormatInt(fixUnit, 10), "item_kind": "unit", "item_title": "Fix writer text",
		"item_issue": "example/stats-origins#72", "item_status": "Landed", "issue_number": "72",
		"issue_title": "Fix writer text", "introduced_by_state": "units",
		"introduced_by_items": strconv.FormatInt(writer, 10), "introduced_by_unknown": "",
		"trace_state": "ready", "trace_detail": "", "trace_fixes": fixCommit,
		"trace_units": strconv.FormatInt(writer, 10), "trace_unmatched": "",
		"status": "agree", "common": strconv.FormatInt(writer, 10),
		"dismissal_dismissed": "", "dismissal_reason": "", "dismissal_at": "",
	}
	for header, want := range checks {
		if got := data[col[header]]; got != want {
			t.Errorf("origins CSV %s = %q, want %q", header, got, want)
		}
	}
}
