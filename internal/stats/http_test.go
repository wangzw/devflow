package stats

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

func init() {
	gin.SetMode(gin.TestMode)
}

const (
	moduleStatsTarget   = statsPath + "?project=example%2Fapp&from=2026-12-01&to=2026-12-07"
	moduleOriginsTarget = originsPath + "?project=example%2Fapp&from=2026-12-01&to=2026-12-07"
)

type moduleProblemBody struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func moduleEngine(m *module) *gin.Engine {
	engine := gin.New()
	engine.GET(statsPath, m.handleStats)
	engine.GET(originsPath, m.handleOrigins)
	return engine
}

func moduleGet(t *testing.T, engine *gin.Engine, target string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func moduleAssertNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
}

func moduleAssertOK(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
}

func moduleDecodeBody[T any](t *testing.T, body string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	return out
}

func moduleDecode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	return moduleDecodeBody[T](t, rec.Body.String())
}

func moduleDecodeRaw(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode body %q: %v", string(body), err)
	}
	return raw
}

func moduleAssertKeys(t *testing.T, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	if len(obj) != len(want) {
		t.Errorf("keys = %d, want %d: %v", len(obj), len(want), obj)
	}
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Errorf("key %q is missing from %v", key, obj)
		}
	}
}

func moduleAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code apperr.Code) moduleProblemBody {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	moduleAssertNoStore(t, rec)
	var problem moduleProblemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	if problem.Type != "urn:devflow:"+string(code) {
		t.Errorf("problem type = %q, want urn:devflow:%s", problem.Type, code)
	}
	if problem.Status != status {
		t.Errorf("problem status = %d, want %d", problem.Status, status)
	}
	return problem
}

func moduleAssertNoReportKeys(t *testing.T, body []byte) {
	t.Helper()
	raw := moduleDecodeRaw(t, body)
	for _, key := range []string{"project", "from", "to", "units", "summary", "sessions"} {
		if _, ok := raw[key]; ok {
			t.Errorf("problem response contains report key %q: %s", key, string(body))
		}
	}
}

func moduleCreateProbe(t *testing.T, handle *gorm.DB) {
	t.Helper()
	if err := handle.Exec("CREATE TABLE module_read_only_probe (id INTEGER PRIMARY KEY, body TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create probe table: %v", err)
	}
}

func moduleProbeCount(t *testing.T, handle *gorm.DB) int {
	t.Helper()
	var count int
	if err := handle.Raw("SELECT count(*) FROM module_read_only_probe").Scan(&count).Error; err != nil {
		t.Fatalf("count probe rows: %v", err)
	}
	return count
}

func moduleProbeBody(t *testing.T, handle *gorm.DB) string {
	t.Helper()
	var body string
	if err := handle.Raw("SELECT body FROM module_read_only_probe ORDER BY id LIMIT 1").Scan(&body).Error; err != nil {
		t.Fatalf("read probe row: %v", err)
	}
	return body
}

func moduleTables(t *testing.T, handle *gorm.DB) []string {
	t.Helper()
	var names []string
	if err := handle.Raw("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name").Scan(&names).Error; err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return names
}

// TestHTTPStatsEndpoint checks GET /api/v1/stats returns the report JSON over
// one read transaction with the computation fields and headers.
func TestHTTPStatsEndpoint(t *testing.T) {
	f := newModuleFixture(t)
	f.seedStats()
	engine := moduleEngine(f.m)
	rec := moduleGet(t, engine, moduleStatsTarget, nil)

	moduleAssertOK(t, rec)
	raw := moduleDecodeRaw(t, rec.Body.Bytes())
	moduleAssertKeys(t, raw, "project", "from", "to", "units", "summary", "sessions")
	report := moduleDecode[Report](t, rec)
	if report.Project != "example/app" || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Errorf("report header = %q %q %q", report.Project, report.From, report.To)
	}
	if len(report.Units) != 1 {
		t.Fatalf("units len = %d, want 1", len(report.Units))
	}
	row := report.Units[0]
	if row.Item.ID != 15 || row.Item.Kind != ledger.KindUnit || row.Item.Title != "Build stats" ||
		row.Item.Status != "Landed" || row.Item.Issue == nil || *row.Item.Issue != "example/app#60" {
		t.Errorf("unit item = %+v", row.Item)
	}
	if row.Ended != "landed" || !row.EndedAt.Equal(f.local(2026, 12, 5, 15, 0)) {
		t.Errorf("ended = %q at %v, want landed at %v", row.Ended, row.EndedAt, f.local(2026, 12, 5, 15, 0))
	}
	for label, pair := range map[string][2]*int{
		"work_items":     {row.Plan.WorkItems, reportPtr(6)},
		"longest_chain":  {row.Plan.LongestChain, reportPtr(3)},
		"first_batch":    {row.Plan.FirstBatch, reportPtr(3)},
		"declared_items": {row.Plan.DeclaredItems, reportPtr(6)},
		"code_lines":     {row.Plan.CodeLines, reportPtr(900)},
		"files":          {row.Plan.Files, reportPtr(14)},
	} {
		if pair[0] == nil || *pair[0] != *pair[1] {
			t.Errorf("plan.%s = %v, want %d", label, pair[0], *pair[1])
		}
	}
	if row.Submitted == nil || row.Submitted.State != ledger.SizeReady || row.Submitted.Commits == nil || *row.Submitted.Commits != 2 ||
		row.Submitted.Base == nil || *row.Submitted.Base != "base-sub" || row.Submitted.BaseDerived == nil || !*row.Submitted.BaseDerived ||
		row.Submitted.Code == nil || *row.Submitted.Code != (SizeLines{Files: 2, Added: 80, Deleted: 10}) ||
		row.Submitted.Test == nil || *row.Submitted.Test != (SizeLines{Files: 2, Added: 40, Deleted: 5}) ||
		row.Submitted.Docs == nil || *row.Submitted.Docs != (SizeLines{Files: 1, Added: 3, Deleted: 0}) ||
		row.Submitted.Generated == nil || *row.Submitted.Generated != (SizeLines{}) {
		t.Errorf("submitted = %+v", row.Submitted)
	}
	if row.Landed == nil || row.Landed.State != ledger.SizeReady || row.Landed.Commits == nil || *row.Landed.Commits != 3 ||
		row.Landed.Base == nil || *row.Landed.Base != "base-land" || row.Landed.BaseDerived == nil || *row.Landed.BaseDerived ||
		row.Landed.Code == nil || *row.Landed.Code != (SizeLines{Files: 3, Added: 120, Deleted: 15}) ||
		row.Landed.Test == nil || *row.Landed.Test != (SizeLines{Files: 2, Added: 60, Deleted: 8}) ||
		row.Landed.Docs == nil || *row.Landed.Docs != (SizeLines{Files: 1, Added: 5, Deleted: 0}) ||
		row.Landed.Generated == nil || *row.Landed.Generated != (SizeLines{Files: 1, Added: 30, Deleted: 0}) {
		t.Errorf("landed = %+v", row.Landed)
	}
	if row.Review != (Review{Rounds: 1, ReturnedItems: 1, HandledItems: 3}) {
		t.Errorf("review = %+v", row.Review)
	}
	if len(row.Phases) != 2 ||
		row.Phases[0] != (Phase{Name: "started..submitted", Seconds: 3600, Count: 1}) ||
		row.Phases[1] != (Phase{Name: "submitted..landed", Seconds: 1800, Count: 1}) {
		t.Errorf("phases = %+v", row.Phases)
	}
	if row.Waits.Answer != (Wait{Seconds: 2400, Count: 1}) || row.Waits.Load != (Wait{Seconds: 1500, Count: 1}) ||
		row.Waits.Conflict != (Wait{}) || row.Waits.External != (Wait{}) {
		t.Errorf("waits = %+v", row.Waits)
	}
	if row.Blocked != (Blocked{Start: 7200, Board: 0, Pending: 3600}) {
		t.Errorf("blocked = %+v", row.Blocked)
	}
	if row.Tokens != (UnitTokens{Input: 150, Output: 30, CacheRead: 7, CacheCreation: 1, Links: 2}) {
		t.Errorf("tokens = %+v", row.Tokens)
	}

	summary := report.Summary
	if summary.Counts != (SummaryCounts{Landed: 1}) {
		t.Errorf("summary counts = %+v", summary.Counts)
	}
	if summary.Plan.WorkItems.Median == nil || *summary.Plan.WorkItems.Median != 6 ||
		summary.Plan.WorkItems.Total == nil || *summary.Plan.WorkItems.Total != 6 {
		t.Errorf("summary plan work_items = %+v", summary.Plan.WorkItems)
	}
	if summary.Submitted.Code.Added.Total == nil || *summary.Submitted.Code.Added.Total != 80 ||
		summary.Landed.Code.Files.Total == nil || *summary.Landed.Code.Files.Total != 3 {
		t.Errorf("summary size = %+v / %+v", summary.Submitted, summary.Landed)
	}
	if summary.Review.HandledItems.Total == nil || *summary.Review.HandledItems.Total != 3 {
		t.Errorf("summary review = %+v", summary.Review)
	}
	if got := summary.Phases["started..submitted"]; got.Seconds.Total == nil || *got.Seconds.Total != 3600 ||
		got.Count.Total == nil || *got.Count.Total != 1 {
		t.Errorf("summary phase started..submitted = %+v", got)
	}
	if summary.Waits.Load.Seconds.Total == nil || *summary.Waits.Load.Seconds.Total != 1500 ||
		summary.Waits.Conflict.Seconds.Total == nil || *summary.Waits.Conflict.Seconds.Total != 0 {
		t.Errorf("summary waits = %+v", summary.Waits)
	}
	if summary.Blocked.Start.Total == nil || *summary.Blocked.Start.Total != 7200 ||
		summary.Tokens.Input.Total == nil || *summary.Tokens.Input.Total != 150 ||
		summary.Tokens.Links.Total == nil || *summary.Tokens.Links.Total != 2 {
		t.Errorf("summary blocked/tokens = %+v / %+v", summary.Blocked, summary.Tokens)
	}

	if len(report.Sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(report.Sessions))
	}
	alice := report.Sessions[0]
	if alice.Session != "alice" || alice.Requests != 1 ||
		alice.Tokens.Total != (TokenGroup{Input: 7, Output: 3, Total: 10}) ||
		alice.Tokens.Overhead != (TokenGroup{}) || alice.Tokens.Unattributed != (TokenGroup{}) ||
		len(alice.Tools) != 0 {
		t.Errorf("alice session = %+v", alice)
	}
	zoe := report.Sessions[1]
	if zoe.Session != "zoe" || zoe.Requests != 3 ||
		zoe.Tokens.Overhead != (TokenGroup{Input: 10, Output: 5, CacheRead: 2, CacheCreation: 1, Total: 18}) ||
		zoe.Tokens.Attributed != (TokenGroup{Input: 100, Output: 20, CacheRead: 5, CacheCreation: 1, Total: 126}) ||
		zoe.Tokens.Unattributed != (TokenGroup{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4, Total: 10}) ||
		zoe.Tokens.Total != (TokenGroup{Input: 111, Output: 27, CacheRead: 10, CacheCreation: 6, Total: 154}) {
		t.Errorf("zoe tokens = %+v", zoe.Tokens)
	}
	if len(zoe.Tools) != 2 || zoe.Tools[0] != (ToolUse{Name: "Bash", Calls: 2}) ||
		zoe.Tools[1] != (ToolUse{Name: "Read", Calls: 4, Failures: 1}) {
		t.Errorf("zoe tools = %+v", zoe.Tools)
	}

	moduleAssertSingleTx(t, f)
	calls := moduleAllCalls(f)
	metricsCalls := 0
	for _, call := range calls {
		if call.name == "Facts" || call.name == "Get" || call.name == "OriginConflicts" {
			t.Errorf("stats request called %s, want stats reads only", call.name)
		}
		if call.name == "Metrics" {
			metricsCalls++
		}
	}
	if metricsCalls != 1 {
		t.Errorf("stats request called Metrics %d times, want 1", metricsCalls)
	}
	if len(f.external.findNames) != 1 || f.external.findNames[0] != "example/app" {
		t.Errorf("Find names = %v, want [example/app]", f.external.findNames)
	}
}

// TestHTTPOriginsEndpoint checks GET /api/v1/stats/origins returns the defect
// origin report JSON over one read transaction without external sources.
func TestHTTPOriginsEndpoint(t *testing.T) {
	f := newModuleFixture(t)
	f.seedOrigins()
	engine := moduleEngine(f.m)
	rec := moduleGet(t, engine, moduleOriginsTarget, nil)

	moduleAssertOK(t, rec)
	raw := moduleDecodeRaw(t, rec.Body.Bytes())
	moduleAssertKeys(t, raw, "project", "from", "to", "units")
	report := moduleDecode[OriginsReport](t, rec)
	if report.Project != "example/app" || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Errorf("report header = %q %q %q", report.Project, report.From, report.To)
	}
	if len(report.Units) != 1 {
		t.Fatalf("units len = %d, want 1", len(report.Units))
	}
	row := report.Units[0]
	if row.Item.ID != 70 || row.Item.Title != "Fix stats bug" || row.Item.Issue == nil || *row.Item.Issue != "example/app#60" ||
		row.Item.Status != "Landed" {
		t.Errorf("origin item = %+v", row.Item)
	}
	if row.Issue.Number != 60 || row.Issue.Title != "Stats bug" || !row.Issue.CreatedAt.Equal(f.local(2026, 11, 20, 9, 0)) {
		t.Errorf("issue = %+v", row.Issue)
	}
	if !row.LandedAt.Equal(f.local(2026, 12, 3, 12, 0)) {
		t.Errorf("landed_at = %v, want %v", row.LandedAt, f.local(2026, 12, 3, 12, 0))
	}
	if row.IntroducedBy.State != "units" || len(row.IntroducedBy.Items) != 1 || row.IntroducedBy.Items[0].ID != 15 ||
		row.IntroducedBy.Unknown != nil {
		t.Errorf("introduced_by = %+v", row.IntroducedBy)
	}
	if row.Trace.State != ledger.TraceReady || row.Trace.Detail != "" ||
		row.Trace.TracedAt == nil || !row.Trace.TracedAt.Equal(f.local(2026, 12, 5, 12, 0)) {
		t.Errorf("trace header = %+v", row.Trace)
	}
	if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != "9c1" || row.Trace.Fixes[0].State != ledger.TraceReady {
		t.Errorf("trace fixes = %+v", row.Trace.Fixes)
	}
	if len(row.Trace.Units) != 1 || row.Trace.Units[0].Item.ID != 15 || row.Trace.Units[0].Lines != 12 ||
		len(row.Trace.Units[0].Commits) != 1 ||
		row.Trace.Units[0].Commits[0] != (TraceLine{Fix: "9c1", Commit: "write111", Lines: 12}) {
		t.Errorf("trace units = %+v", row.Trace.Units)
	}
	if len(row.Trace.Unmatched) != 1 || row.Trace.Unmatched[0] != (TraceLine{Fix: "9c1", Commit: "push222", Lines: 2}) {
		t.Errorf("trace unmatched = %+v", row.Trace.Unmatched)
	}
	if row.Status != "agree" || len(row.Common) != 1 || row.Common[0].ID != 15 || row.Dismissal != nil {
		t.Errorf("status/common/dismissal = %q / %+v / %+v", row.Status, row.Common, row.Dismissal)
	}

	var rawUnits []map[string]json.RawMessage
	if err := json.Unmarshal(raw["units"], &rawUnits); err != nil {
		t.Fatalf("decode raw units: %v", err)
	}
	if _, ok := rawUnits[0]["dismissal"]; ok {
		t.Errorf("non-conflict row has dismissal: %s", string(raw["units"]))
	}
	var rawTrace map[string]json.RawMessage
	if err := json.Unmarshal(rawUnits[0]["trace"], &rawTrace); err != nil {
		t.Fatalf("decode raw trace: %v", err)
	}
	moduleAssertKeys(t, rawTrace, "state", "detail", "traced_at", "fixes", "units", "unmatched")

	moduleAssertSingleTx(t, f)
	for _, call := range moduleAllCalls(f) {
		switch call.name {
		case "Find", "Facts", "EventsSince", "OriginsFrom", "GetMany", "Origins", "Traces":
		default:
			t.Errorf("origins request called unexpected lower method %s", call.name)
		}
	}
}

// TestHTTPDateRanges checks the four date range forms through both GET paths
// using the injected clock for today's local date.
func TestHTTPDateRanges(t *testing.T) {
	f := newModuleFixture(t)
	f.seedStats()
	f.seedOrigins()
	engine := moduleEngine(f.m)
	cases := []struct {
		name             string
		query            string
		wantFrom, wantTo string
	}{
		{"neither", "", "2026-11-11", "2026-12-10"},
		{"from only", "&from=2026-12-01", "2026-12-01", "2026-12-30"},
		{"to only", "&to=2026-12-05", "2026-11-06", "2026-12-05"},
		{"both", "&from=2026-12-01&to=2026-12-07", "2026-12-01", "2026-12-07"},
	}
	for _, path := range []string{statsPath, originsPath} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				rec := moduleGet(t, engine, path+"?project=example%2Fapp"+tc.query, nil)
				moduleAssertOK(t, rec)
				body := moduleDecodeBody[struct {
					Project string            `json:"project"`
					From    string            `json:"from"`
					To      string            `json:"to"`
					Units   []json.RawMessage `json:"units"`
				}](t, rec.Body.String())
				if body.Project != "example/app" || body.From != tc.wantFrom || body.To != tc.wantTo {
					t.Errorf("range = %q %s..%s, want example/app %s..%s",
						body.Project, body.From, body.To, tc.wantFrom, tc.wantTo)
				}
				if len(body.Units) != 1 {
					t.Errorf("units len = %d, want 1 for range %s..%s", len(body.Units), body.From, body.To)
				}
			})
		}
	}
}

// TestHTTPInvalidArguments checks missing project and malformed or inverted
// dates return invalid-argument with a detail naming the parameter.
func TestHTTPInvalidArguments(t *testing.T) {
	cases := []struct {
		name      string
		query     string
		wantParam string
	}{
		{"missing project", "?from=2026-12-01&to=2026-12-07", "project"},
		{"empty project", "?project=&from=2026-12-01&to=2026-12-07", "project"},
		{"malformed from", "?project=example%2Fapp&from=2026-12-1", "from"},
		{"nonexistent from", "?project=example%2Fapp&from=2026-02-30", "from"},
		{"malformed to", "?project=example%2Fapp&to=2026%2F12%2F07", "to"},
		{"nonexistent to", "?project=example%2Fapp&to=2027-02-29", "to"},
		{"from after to", "?project=example%2Fapp&from=2026-12-10&to=2026-12-01", "from"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newModuleFixture(t)
			engine := moduleEngine(f.m)
			for _, path := range []string{statsPath, originsPath} {
				rec := moduleGet(t, engine, path+tc.query, nil)
				problem := moduleAssertProblem(t, rec, http.StatusBadRequest, apperr.InvalidArgument)
				if !strings.Contains(problem.Detail, tc.wantParam) {
					t.Errorf("detail = %q, want it to name %q", problem.Detail, tc.wantParam)
				}
				moduleAssertNoReportKeys(t, rec.Body.Bytes())
			}
			moduleAssertNoLowerCalls(t, f)
		})
	}
}

// TestHTTPUnknownProject checks an unregistered project returns unknown-project
// from external.Find inside the read transaction on both paths.
func TestHTTPUnknownProject(t *testing.T) {
	for _, path := range []string{statsPath, originsPath} {
		t.Run(path, func(t *testing.T) {
			f := newModuleFixture(t)
			f.seedStats()
			f.seedOrigins()
			engine := moduleEngine(f.m)
			rec := moduleGet(t, engine, path+"?project=missing%2Frepo&from=2026-12-01&to=2026-12-07", nil)
			problem := moduleAssertProblem(t, rec, http.StatusNotFound, apperr.UnknownProject)
			if !strings.Contains(problem.Detail, "example/app") {
				t.Errorf("detail = %q, want the registered project named", problem.Detail)
			}
			moduleAssertNoReportKeys(t, rec.Body.Bytes())
			moduleAssertSingleTx(t, f)
			calls := moduleAllCalls(f)
			if len(calls) != 1 || calls[0].name != "Find" {
				t.Errorf("lower calls = %v, want only external.Find", calls)
			}
			if len(f.external.findNames) != 1 || f.external.findNames[0] != "missing/repo" {
				t.Errorf("Find names = %v, want [missing/repo]", f.external.findNames)
			}
		})
	}
}

// TestHTTPCanonicalProjectName checks that both GET paths echo the registered
// canonical project name even when the request uses different letter case.
func TestHTTPCanonicalProjectName(t *testing.T) {
	for _, path := range []string{statsPath, originsPath} {
		t.Run(path, func(t *testing.T) {
			f := newModuleFixture(t)
			f.seedStats()
			f.seedOrigins()
			engine := moduleEngine(f.m)
			rec := moduleGet(t, engine, path+"?project=EXAMPLE%2FAPP&from=2026-12-01&to=2026-12-07", nil)
			moduleAssertOK(t, rec)
			body := moduleDecodeBody[struct {
				Project string            `json:"project"`
				Units   []json.RawMessage `json:"units"`
			}](t, rec.Body.String())
			if body.Project != "example/app" {
				t.Errorf("project = %q, want registered canonical example/app", body.Project)
			}
			if len(body.Units) != 1 {
				t.Errorf("units len = %d, want 1", len(body.Units))
			}
			if len(f.external.findNames) != 1 || f.external.findNames[0] != "EXAMPLE/APP" {
				t.Errorf("Find names = %v, want [EXAMPLE/APP]", f.external.findNames)
			}
			moduleAssertSingleTx(t, f)
		})
	}
}

// TestHTTPNoSessionHeader checks both GET paths succeed without a session
// header or session identity in the request context.
func TestHTTPNoSessionHeader(t *testing.T) {
	f := newModuleFixture(t)
	f.seedStats()
	f.seedOrigins()
	engine := moduleEngine(f.m)
	for _, path := range []string{statsPath, originsPath} {
		req := httptest.NewRequest(http.MethodGet, path+"?project=example%2Fapp&from=2026-12-01&to=2026-12-07", nil)
		if got := req.Header.Get("Devflow-Session"); got != "" {
			t.Fatalf("request carries Devflow-Session %q, want none", got)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		moduleAssertOK(t, rec)
		body := moduleDecodeBody[struct {
			Units []json.RawMessage `json:"units"`
		}](t, rec.Body.String())
		if len(body.Units) != 1 {
			t.Errorf("%s returned %d units, want 1", path, len(body.Units))
		}
	}
}

type moduleDrainingContext struct {
	context.Context
	draining <-chan struct{}
}

func (c moduleDrainingContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.draining
}

// TestStoppingFlagAndDraining checks the module stop flag and a closed speed
// HTTP drain signal answer stopping, while an open drain signal serves requests.
func TestStoppingFlagAndDraining(t *testing.T) {
	targets := []string{moduleStatsTarget, moduleOriginsTarget}

	t.Run("stop flag", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedStats()
		f.seedOrigins()
		engine := moduleEngine(f.m)
		desc := Module(Options{Clock: f.clock})
		if err := desc.Stop(t.Context(), nil, f.m); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		for _, target := range targets {
			rec := moduleGet(t, engine, target, nil)
			problem := moduleAssertProblem(t, rec, http.StatusServiceUnavailable, apperr.Stopping)
			if problem.Detail != "the service is stopping" {
				t.Errorf("detail = %q, want the service is stopping", problem.Detail)
			}
			moduleAssertNoReportKeys(t, rec.Body.Bytes())
		}
		moduleAssertNoLowerCalls(t, f)
	})

	t.Run("closed draining signal", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedStats()
		f.seedOrigins()
		engine := moduleEngine(f.m)
		draining := make(chan struct{})
		close(draining)
		ctx := moduleDrainingContext{Context: context.Background(), draining: draining}
		for _, target := range targets {
			rec := moduleGet(t, engine, target, ctx)
			problem := moduleAssertProblem(t, rec, http.StatusServiceUnavailable, apperr.Stopping)
			if problem.Detail != "the service is stopping" {
				t.Errorf("detail = %q, want the service is stopping", problem.Detail)
			}
			moduleAssertNoReportKeys(t, rec.Body.Bytes())
		}
		moduleAssertNoLowerCalls(t, f)
	})

	t.Run("open draining signal", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedStats()
		f.seedOrigins()
		engine := moduleEngine(f.m)
		draining := make(chan struct{})
		ctx := moduleDrainingContext{Context: context.Background(), draining: draining}
		for _, target := range targets {
			rec := moduleGet(t, engine, target, ctx)
			moduleAssertOK(t, rec)
			body := moduleDecodeBody[struct {
				Units []json.RawMessage `json:"units"`
			}](t, rec.Body.String())
			if len(body.Units) != 1 {
				t.Errorf("%s returned %d units with an open drain signal, want 1", target, len(body.Units))
			}
		}
		if len(moduleAllCalls(f)) == 0 {
			t.Error("no lower service calls with an open drain signal")
		}
	})
}

// TestHTTPReadFailures checks lower read errors return internal without
// leaking the cause or changing the database.
func TestHTTPReadFailures(t *testing.T) {
	cases := []struct {
		name   string
		target string
		setup  func(f *moduleFixture, err error)
	}{
		{"stats find", moduleStatsTarget, func(f *moduleFixture, err error) { f.external.findErr = err }},
		{"stats list", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errListUnits = err }},
		{"stats events", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errEvents = err }},
		{"stats metrics", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errMetrics = err }},
		{"stats sizes", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errSizes = err }},
		{"stats waits", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errWaits = err }},
		{"stats agent links", moduleStatsTarget, func(f *moduleFixture, err error) { f.ledger.report.errAgentLinks = err }},
		{"stats link tokens", moduleStatsTarget, func(f *moduleFixture, err error) { f.telemetry.report.errLinkTokens = err }},
		{"stats session usage", moduleStatsTarget, func(f *moduleFixture, err error) { f.telemetry.report.errUsage = err }},
		{"stats session names", moduleStatsTarget, func(f *moduleFixture, err error) { f.session.report.errNames = err }},
		{"origins find", moduleOriginsTarget, func(f *moduleFixture, err error) { f.external.findErr = err }},
		{"origins events since", moduleOriginsTarget, func(f *moduleFixture, err error) { f.ledger.origins.eventsSinceErr = err }},
		{"origins get many", moduleOriginsTarget, func(f *moduleFixture, err error) { f.ledger.origins.getManyErr = err }},
		{"origins facts", moduleOriginsTarget, func(f *moduleFixture, err error) { f.external.factsErr = err }},
		{"origins origins", moduleOriginsTarget, func(f *moduleFixture, err error) { f.ledger.origins.originsErr = err }},
		{"origins traces", moduleOriginsTarget, func(f *moduleFixture, err error) { f.ledger.origins.tracesErr = err }},
		{"origins reconcile", moduleOriginsTarget, func(f *moduleFixture, err error) {
			f.ledger.origins.items[18] = originsUnitItem(18, 1, 0, "Intro", ledger.EventLanded)
			f.ledger.origins.items[12] = originsUnitItem(12, 1, 0, "Writer", ledger.EventLanded)
			f.ledger.origins.originsMap[70] = ledger.DefectOrigin{Item: 70, Items: []ledger.ItemID{18}}
			f.ledger.origins.tracesMap[70] = []ledger.OriginTrace{{
				Event:    701,
				Item:     70,
				Current:  true,
				State:    ledger.TraceReady,
				TracedAt: f.local(2026, 12, 5, 12, 0),
				Lines:    []ledger.TraceLine{{Fix: "9c1", Commit: "write", Unit: 12, Lines: 3}},
			}}
			f.reconcile.origins.err = err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newModuleFixture(t)
			f.seedStats()
			f.seedOrigins()
			moduleCreateProbe(t, f.db)
			if err := f.db.Exec("INSERT INTO module_read_only_probe (id, body) VALUES (1, 'before')").Error; err != nil {
				t.Fatalf("seed probe row: %v", err)
			}
			sentinel := errors.New("sentinel cause " + tc.name)
			tc.setup(f, sentinel)
			engine := moduleEngine(f.m)
			rec := moduleGet(t, engine, tc.target, nil)

			problem := moduleAssertProblem(t, rec, http.StatusInternalServerError, apperr.Internal)
			if want := apperr.Problem(sentinel).Detail; problem.Detail != want {
				t.Errorf("detail = %q, want %q", problem.Detail, want)
			}
			if strings.Contains(rec.Body.String(), sentinel.Error()) {
				t.Errorf("response leaked cause %q: %s", sentinel.Error(), rec.Body.String())
			}
			moduleAssertNoReportKeys(t, rec.Body.Bytes())
			if got := moduleProbeCount(t, f.db); got != 1 {
				t.Errorf("probe rows = %d, want 1", got)
			}
			if got := moduleProbeBody(t, f.db); got != "before" {
				t.Errorf("probe body = %q, want before", got)
			}
			moduleAssertSingleTx(t, f)
		})
	}
}

// TestHTTPReadOnlyTransaction checks requests do not write and that a write
// attempted inside the module's transaction is rolled back as internal.
func TestHTTPReadOnlyTransaction(t *testing.T) {
	t.Run("requests leave the database unchanged", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedStats()
		f.seedOrigins()
		moduleCreateProbe(t, f.db)
		if err := f.db.Exec("INSERT INTO module_read_only_probe (id, body) VALUES (1, 'before')").Error; err != nil {
			t.Fatalf("seed probe row: %v", err)
		}
		beforeTables := moduleTables(t, f.db)
		engine := moduleEngine(f.m)
		for _, target := range []string{moduleStatsTarget, moduleOriginsTarget} {
			moduleAssertOK(t, moduleGet(t, engine, target, nil))
		}
		if got := moduleProbeCount(t, f.db); got != 1 {
			t.Errorf("probe rows = %d, want 1", got)
		}
		if got := moduleProbeBody(t, f.db); got != "before" {
			t.Errorf("probe body = %q, want before", got)
		}
		if got := moduleTables(t, f.db); len(got) != len(beforeTables) {
			t.Errorf("tables = %v, want %v", got, beforeTables)
		} else {
			for i := range beforeTables {
				if got[i] != beforeTables[i] {
					t.Errorf("tables = %v, want %v", got, beforeTables)
					break
				}
			}
		}
	})

	for _, tc := range []struct {
		name   string
		target string
	}{
		{"stats write rejected", moduleStatsTarget},
		{"origins write rejected", moduleOriginsTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newModuleFixture(t)
			f.seedStats()
			f.seedOrigins()
			moduleCreateProbe(t, f.db)
			f.external.onFind = func(tx *gorm.DB) error {
				return tx.Exec("INSERT INTO module_read_only_probe (id, body) VALUES (1, 'changed')").Error
			}
			engine := moduleEngine(f.m)
			rec := moduleGet(t, engine, tc.target, nil)
			problem := moduleAssertProblem(t, rec, http.StatusInternalServerError, apperr.Internal)
			if problem.Detail == "" {
				t.Error("problem detail is empty, want the read-only failure explanation")
			}
			if got := moduleProbeCount(t, f.db); got != 0 {
				t.Errorf("probe rows = %d, want 0 after rollback", got)
			}
		})
	}
}

// TestHTTPNoCacheBetweenRequests checks repeated requests agree and changes to
// stored ledger and telemetry show up in the next request.
func TestHTTPNoCacheBetweenRequests(t *testing.T) {
	t.Run("stats", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedStats()
		engine := moduleEngine(f.m)
		first := moduleGet(t, engine, moduleStatsTarget, nil)
		moduleAssertOK(t, first)
		second := moduleGet(t, engine, moduleStatsTarget, nil)
		moduleAssertOK(t, second)
		if first.Body.String() != second.Body.String() {
			t.Fatalf("repeated requests differ:\nfirst:  %s\nsecond: %s", first.Body.String(), second.Body.String())
		}
		report := moduleDecode[Report](t, first)
		if len(report.Units) != 1 || report.Units[0].Tokens.Input != 150 {
			t.Fatalf("first report units = %d, input = %d, want 1 and 150", len(report.Units), report.Units[0].Tokens.Input)
		}

		f.ledger.report.units = append(f.ledger.report.units,
			reportUnitItem(16, ledger.EventCompleted, f.local(2026, 12, 6, 10, 0), "Second unit", 61, 2, 2))
		linkTokens := f.telemetry.report.linkTokens[1]
		linkTokens.Input += 50
		f.telemetry.report.linkTokens[1] = linkTokens
		usage := f.telemetry.report.usage[1]
		usage.Requests = 9
		f.telemetry.report.usage[1] = usage

		third := moduleGet(t, engine, moduleStatsTarget, nil)
		moduleAssertOK(t, third)
		if third.Body.String() == first.Body.String() {
			t.Fatal("response did not change after ledger and telemetry changed")
		}
		updated := moduleDecode[Report](t, third)
		if len(updated.Units) != 2 {
			t.Fatalf("updated units len = %d, want 2", len(updated.Units))
		}
		if updated.Units[0].Item.ID != 15 || updated.Units[0].Tokens.Input != 200 {
			t.Errorf("updated unit 15 tokens input = %d, want 200", updated.Units[0].Tokens.Input)
		}
		var zoeRequests int
		for _, row := range updated.Sessions {
			if row.Session == "zoe" {
				zoeRequests = row.Requests
			}
		}
		if zoeRequests != 9 {
			t.Errorf("updated zoe requests = %d, want 9", zoeRequests)
		}
	})

	t.Run("origins", func(t *testing.T) {
		f := newModuleFixture(t)
		f.seedOrigins()
		engine := moduleEngine(f.m)
		first := moduleGet(t, engine, moduleOriginsTarget, nil)
		moduleAssertOK(t, first)
		second := moduleGet(t, engine, moduleOriginsTarget, nil)
		moduleAssertOK(t, second)
		if first.Body.String() != second.Body.String() {
			t.Fatalf("repeated requests differ:\nfirst:  %s\nsecond: %s", first.Body.String(), second.Body.String())
		}
		report := moduleDecode[OriginsReport](t, first)
		if len(report.Units) != 1 || report.Units[0].Item.ID != 70 {
			t.Fatalf("first origins units = %+v, want only unit 70", report.Units)
		}

		f.ledger.origins.items[71] = originsUnitItem(71, 1, 61, "Second fix", ledger.EventLanded)
		f.ledger.origins.eventsSinceRecords = append(f.ledger.origins.eventsSinceRecords,
			originsLanding(702, 71, 1, f.local(2026, 12, 4, 12, 0)))
		f.external.facts.Issues = append(f.external.facts.Issues, external.Issue{
			Number:    61,
			Title:     "Second bug",
			Type:      "Bug",
			CreatedAt: f.local(2026, 11, 21, 9, 0),
		})

		third := moduleGet(t, engine, moduleOriginsTarget, nil)
		moduleAssertOK(t, third)
		if third.Body.String() == first.Body.String() {
			t.Fatal("origins response did not change after ledger and snapshot changed")
		}
		updated := moduleDecode[OriginsReport](t, third)
		if len(updated.Units) != 2 || updated.Units[0].Item.ID != 70 || updated.Units[1].Item.ID != 71 {
			t.Errorf("updated origins units = %+v, want units 70 and 71", updated.Units)
		}
		if updated.Units[1].Status != "none" {
			t.Errorf("unit 71 status = %q, want none", updated.Units[1].Status)
		}
	})
}

// TestHTTPConcurrentRequests checks concurrent requests for different ranges
// keep their own results and match sequential responses.
func TestHTTPConcurrentRequests(t *testing.T) {
	f := newModuleFixture(t)
	f.seedStats()
	f.seedOrigins()
	engine := moduleEngine(f.m)
	targets := []string{
		statsPath + "?project=example%2Fapp&from=2026-12-01&to=2026-12-07",
		statsPath + "?project=example%2Fapp&from=2026-12-06&to=2026-12-10",
		originsPath + "?project=example%2Fapp&from=2026-12-01&to=2026-12-07",
		originsPath + "?project=example%2Fapp&from=2026-12-06&to=2026-12-10",
	}
	baselines := make(map[string]string, len(targets))
	wantUnits := []int{1, 0, 1, 0}
	for i, target := range targets {
		rec := moduleGet(t, engine, target, nil)
		moduleAssertOK(t, rec)
		body := moduleDecodeBody[struct {
			Units []json.RawMessage `json:"units"`
		}](t, rec.Body.String())
		if len(body.Units) != wantUnits[i] {
			t.Fatalf("%s units len = %d, want %d", target, len(body.Units), wantUnits[i])
		}
		baselines[target] = rec.Body.String()
	}

	const workers = 16
	type result struct {
		target       string
		status       int
		body         string
		cacheControl string
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			target := targets[i%len(targets)]
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			results[i] = result{
				target:       target,
				status:       rec.Code,
				body:         rec.Body.String(),
				cacheControl: rec.Header().Get("Cache-Control"),
			}
		}(i)
	}
	wg.Wait()
	for i, got := range results {
		if got.status != http.StatusOK {
			t.Errorf("request %d status = %d, want 200", i, got.status)
		}
		if got.cacheControl != "no-store" {
			t.Errorf("request %d Cache-Control = %q, want no-store", i, got.cacheControl)
		}
		if want := baselines[got.target]; got.body != want {
			t.Errorf("request %d for %s differs from baseline:\ngot:  %s\nwant: %s", i, got.target, got.body, want)
		}
	}
}
