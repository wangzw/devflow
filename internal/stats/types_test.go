package stats

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

func typesPtr[T any](v T) *T { return &v }

func typesDecodeMap(t *testing.T, data []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return obj
}

func typesObject(t *testing.T, raw any, label string) map[string]any {
	t.Helper()
	obj, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("%s = %T, want object", label, raw)
	}
	return obj
}

func typesArray(t *testing.T, raw any, label string) []any {
	t.Helper()
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("%s = %T, want array", label, raw)
	}
	return arr
}

func typesString(t *testing.T, raw any, label string) string {
	t.Helper()
	s, ok := raw.(string)
	if !ok {
		t.Fatalf("%s = %T, want string", label, raw)
	}
	return s
}

func typesNumber(t *testing.T, raw any, label string) string {
	t.Helper()
	n, ok := raw.(json.Number)
	if !ok {
		t.Fatalf("%s = %T, want number", label, raw)
	}
	return n.String()
}

func typesTruth(t *testing.T, raw any, label string) bool {
	t.Helper()
	b, ok := raw.(bool)
	if !ok {
		t.Fatalf("%s = %T, want bool", label, raw)
	}
	return b
}

func typesAssertKeys(t *testing.T, obj map[string]any, label string, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obj))
	for key := range obj {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s keys = %v, want %v", label, got, want)
	}
}

func typesRequireNull(t *testing.T, obj map[string]any, key, label string) {
	t.Helper()
	value, ok := obj[key]
	if !ok {
		t.Fatalf("%s.%s is missing", label, key)
	}
	if value != nil {
		t.Errorf("%s.%s = %#v, want null", label, key, value)
	}
}

func typesRequireString(t *testing.T, obj map[string]any, key, label, want string) {
	t.Helper()
	if got := typesString(t, obj[key], label+"."+key); got != want {
		t.Errorf("%s.%s = %q, want %q", label, key, got, want)
	}
}

func typesRequireNumber(t *testing.T, obj map[string]any, key, label, want string) {
	t.Helper()
	if got := typesNumber(t, obj[key], label+"."+key); got != want {
		t.Errorf("%s.%s = %s, want %s", label, key, got, want)
	}
}

func typesRequireBool(t *testing.T, obj map[string]any, key, label string, want bool) {
	t.Helper()
	if got := typesTruth(t, obj[key], label+"."+key); got != want {
		t.Errorf("%s.%s = %t, want %t", label, key, got, want)
	}
}

func typesRequireStat(t *testing.T, obj map[string]any, label, wantMedian, wantTotal string) {
	t.Helper()
	typesRequireNumber(t, obj, "median", label, wantMedian)
	typesRequireNumber(t, obj, "total", label, wantTotal)
}

// TestTypesReaderDeps checks that readerDeps carries the five lower service fields.
func TestTypesReaderDeps(t *testing.T) {
	var deps readerDeps
	if deps.external != nil || deps.session != nil || deps.ledger != nil || deps.reconcile != nil || deps.telemetry != nil {
		t.Errorf("zero readerDeps = %+v, want nil services", deps)
	}
}

// TestItemViewJSON checks item views with and without issues, their kind and status labels, and JSON shape.
func TestItemViewJSON(t *testing.T) {
	names := map[external.ProjectID]string{1: "example/app", 2: "example/lib"}
	view := newItemView(ledger.Item{
		ID:      15,
		Project: 1,
		Kind:    ledger.KindUnit,
		Title:   "Build stats",
		Issue:   60,
		Status:  ledger.EventLanded,
	}, names)
	if view.ID != 15 || view.Kind != ledger.KindUnit || view.Title != "Build stats" || view.Status != "Landed" {
		t.Fatalf("newItemView = %+v, want unit 15 Build stats Landed", view)
	}
	if view.Issue == nil || *view.Issue != "example/app#60" {
		t.Fatalf("issue = %v, want example/app#60", view.Issue)
	}

	data, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal issue item: %v", err)
	}
	obj := typesDecodeMap(t, data)
	typesAssertKeys(t, obj, "item", "id", "kind", "title", "issue", "status")
	if got := typesNumber(t, obj["id"], "item.id"); got != "15" {
		t.Errorf("item.id = %s, want 15", got)
	}
	if got := typesString(t, obj["kind"], "item.kind"); got != "unit" {
		t.Errorf("item.kind = %q, want unit", got)
	}
	if got := typesString(t, obj["issue"], "item.issue"); got != "example/app#60" {
		t.Errorf("item.issue = %q, want example/app#60", got)
	}
	if got := typesString(t, obj["status"], "item.status"); got != "Landed" {
		t.Errorf("item.status = %q, want Landed", got)
	}

	noIssue := newItemView(ledger.Item{
		ID:      41,
		Project: 1,
		Kind:    ledger.KindWorkItem,
		Title:   "Write tests",
		Status:  ledger.EventCreated,
	}, names)
	if noIssue.Issue != nil {
		t.Fatalf("no-issue item issue = %v, want nil", noIssue.Issue)
	}
	if noIssue.Kind != ledger.KindWorkItem || noIssue.Status != "Created" {
		t.Errorf("no-issue item = %+v, want work item Created", noIssue)
	}
	noIssueData, err := json.Marshal(noIssue)
	if err != nil {
		t.Fatalf("marshal no-issue item: %v", err)
	}
	noIssueObj := typesDecodeMap(t, noIssueData)
	typesRequireNull(t, noIssueObj, "issue", "no-issue item")
	if got := typesString(t, noIssueObj["kind"], "no-issue item.kind"); got != "work-item" {
		t.Errorf("no-issue item.kind = %q, want work-item", got)
	}

	cross := newItemView(ledger.Item{
		ID:      8,
		Project: 2,
		Kind:    ledger.KindUnit,
		Title:   "Library fix",
		Issue:   5,
		Status:  ledger.EventCompleted,
	}, names)
	if cross.Issue == nil || *cross.Issue != "example/lib#5" {
		t.Fatalf("cross-project issue = %v, want example/lib#5", cross.Issue)
	}
	if cross.Status != "Completed" {
		t.Errorf("cross-project status = %q, want Completed", cross.Status)
	}
}

// TestTypesReportJSONRoundTrip checks the full statistics report JSON keys, values, and round trip.
func TestTypesReportJSONRoundTrip(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	endedAt := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	report := Report{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []UnitRow{{
			Item: ItemView{
				ID:     15,
				Kind:   ledger.KindUnit,
				Title:  "Build stats",
				Issue:  typesPtr("example/app#15"),
				Status: "Landed",
			},
			Ended:   "landed",
			EndedAt: endedAt,
			Plan: Plan{
				WorkItems:     typesPtr(7),
				LongestChain:  typesPtr(3),
				FirstBatch:    typesPtr(4),
				DeclaredItems: typesPtr(8),
				CodeLines:     typesPtr(1000),
				Files:         typesPtr(15),
			},
			Submitted: &Size{
				State:       ledger.SizeReady,
				Commits:     typesPtr(2),
				Base:        typesPtr("base-submit"),
				BaseDerived: typesPtr(true),
				Code:        &SizeLines{Files: 10, Added: 800, Deleted: 150},
				Test:        &SizeLines{Files: 3, Added: 200, Deleted: 10},
				Docs:        &SizeLines{Files: 1, Added: 20, Deleted: 2},
				Generated:   &SizeLines{Files: 1, Added: 10, Deleted: 0},
			},
			Landed: &Size{
				State:       ledger.SizeReady,
				Commits:     typesPtr(3),
				Base:        typesPtr("base-land"),
				BaseDerived: typesPtr(false),
				Code:        &SizeLines{Files: 10, Added: 820, Deleted: 160},
				Test:        &SizeLines{Files: 3, Added: 200, Deleted: 10},
				Docs:        &SizeLines{Files: 1, Added: 20, Deleted: 2},
				Generated:   &SizeLines{Files: 1, Added: 10, Deleted: 0},
			},
			Review: Review{Rounds: 2, ReturnedItems: 4, HandledItems: 5},
			Phases: []Phase{
				{Name: "started..submitted", Seconds: 14400, Count: 2},
				{Name: "submitted..returned", Seconds: 3600, Count: 1},
			},
			Waits: Waits{
				Answer:   Wait{Seconds: 2400, Count: 1},
				Load:     Wait{Seconds: 1500, Count: 1},
				Conflict: Wait{Seconds: 12.5, Count: 2},
				External: Wait{Seconds: 0, Count: 0},
			},
			Blocked: Blocked{Start: 7200, Board: 1800, Pending: 3600},
			Tokens: UnitTokens{
				Input:         900000,
				Output:        60000,
				CacheRead:     4000000,
				CacheCreation: 300000,
				Links:         2,
			},
		}},
		Summary: Summary{
			Counts: SummaryCounts{Landed: 3, Completed: 2, Withdrawn: 1},
			Plan: SummaryPlan{
				WorkItems:     Stat{Median: typesPtr(7.0), Total: typesPtr(21.0)},
				LongestChain:  Stat{Median: typesPtr(3.0), Total: typesPtr(9.0)},
				FirstBatch:    Stat{Median: typesPtr(4.0), Total: typesPtr(12.0)},
				DeclaredItems: Stat{Median: typesPtr(8.0), Total: typesPtr(24.0)},
				CodeLines:     Stat{Median: typesPtr(1000.5), Total: typesPtr(3000.0)},
				Files:         Stat{Median: typesPtr(15.0), Total: typesPtr(45.0)},
			},
			Submitted: SizeSummary{
				Commits: Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				Code: FileSummary{
					Files:   Stat{Median: typesPtr(10.0), Total: typesPtr(30.0)},
					Added:   Stat{Median: typesPtr(800.0), Total: typesPtr(2400.0)},
					Deleted: Stat{Median: typesPtr(150.0), Total: typesPtr(450.0)},
				},
				Test: FileSummary{
					Files:   Stat{Median: typesPtr(3.0), Total: typesPtr(9.0)},
					Added:   Stat{Median: typesPtr(200.0), Total: typesPtr(600.0)},
					Deleted: Stat{Median: typesPtr(10.0), Total: typesPtr(30.0)},
				},
				Docs: FileSummary{
					Files:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
					Added:   Stat{Median: typesPtr(20.0), Total: typesPtr(60.0)},
					Deleted: Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				},
				Generated: FileSummary{
					Files:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
					Added:   Stat{Median: typesPtr(10.0), Total: typesPtr(30.0)},
					Deleted: Stat{Median: typesPtr(0.0), Total: typesPtr(0.0)},
				},
			},
			Landed: SizeSummary{
				Commits: Stat{Median: typesPtr(3.0), Total: typesPtr(9.0)},
				Code: FileSummary{
					Files:   Stat{Median: typesPtr(12.5), Total: typesPtr(37.5)},
					Added:   Stat{Median: typesPtr(820.0), Total: typesPtr(2460.0)},
					Deleted: Stat{Median: typesPtr(160.0), Total: typesPtr(480.0)},
				},
				Test: FileSummary{
					Files:   Stat{Median: typesPtr(3.0), Total: typesPtr(9.0)},
					Added:   Stat{Median: typesPtr(200.0), Total: typesPtr(600.0)},
					Deleted: Stat{Median: typesPtr(10.0), Total: typesPtr(30.0)},
				},
				Docs: FileSummary{
					Files:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
					Added:   Stat{Median: typesPtr(20.0), Total: typesPtr(60.0)},
					Deleted: Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				},
				Generated: FileSummary{
					Files:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
					Added:   Stat{Median: typesPtr(10.0), Total: typesPtr(30.0)},
					Deleted: Stat{Median: typesPtr(0.0), Total: typesPtr(0.0)},
				},
			},
			Review: SummaryReview{
				Rounds:        Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				ReturnedItems: Stat{Median: typesPtr(4.0), Total: typesPtr(12.0)},
				HandledItems:  Stat{Median: typesPtr(5.0), Total: typesPtr(15.0)},
			},
			Phases: map[string]PhaseSummary{
				"started..submitted": {
					Seconds: Stat{Median: typesPtr(14400.0), Total: typesPtr(43200.0)},
					Count:   Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				},
			},
			Waits: SummaryWaits{
				Answer: WaitSummary{
					Seconds: Stat{Median: typesPtr(2400.0), Total: typesPtr(7200.0)},
					Count:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
				},
				Load: WaitSummary{
					Seconds: Stat{Median: typesPtr(1500.0), Total: typesPtr(4500.0)},
					Count:   Stat{Median: typesPtr(1.0), Total: typesPtr(3.0)},
				},
				Conflict: WaitSummary{
					Seconds: Stat{Median: typesPtr(12.5), Total: typesPtr(37.5)},
					Count:   Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
				},
				External: WaitSummary{
					Seconds: Stat{Median: typesPtr(0.0), Total: typesPtr(0.0)},
					Count:   Stat{Median: typesPtr(0.0), Total: typesPtr(0.0)},
				},
			},
			Blocked: SummaryBlocked{
				Start:   Stat{Median: typesPtr(7200.0), Total: typesPtr(21600.0)},
				Board:   Stat{Median: typesPtr(1800.0), Total: typesPtr(5400.0)},
				Pending: Stat{Median: typesPtr(3600.0), Total: typesPtr(10800.0)},
			},
			Tokens: SummaryTokens{
				Input:         Stat{Median: typesPtr(900000.0), Total: typesPtr(2700000.0)},
				Output:        Stat{Median: typesPtr(60000.0), Total: typesPtr(180000.0)},
				CacheRead:     Stat{Median: typesPtr(4000000.0), Total: typesPtr(12000000.0)},
				CacheCreation: Stat{Median: typesPtr(300000.0), Total: typesPtr(900000.0)},
				Links:         Stat{Median: typesPtr(2.0), Total: typesPtr(6.0)},
			},
		},
		Sessions: []SessionRow{{
			Session: "engineer-1",
			Retired: true,
			Tokens: SessionTokens{
				Total: TokenGroup{
					Input: 900000, Output: 60000, CacheRead: 4000000, CacheCreation: 300000, Total: 5260000,
				},
				Overhead: TokenGroup{
					Input: 100000, Output: 10000, CacheRead: 500000, CacheCreation: 50000, Total: 660000,
				},
				Attributed: TokenGroup{
					Input: 700000, Output: 45000, CacheRead: 3000000, CacheCreation: 200000, Total: 3945000,
				},
				Unattributed: TokenGroup{
					Input: 100000, Output: 5000, CacheRead: 500000, CacheCreation: 50000, Total: 655000,
				},
			},
			Requests: 42,
			Tools: []ToolUse{
				{Name: "Bash", Calls: 900, Failures: 40},
				{Name: "Read", Calls: 10, Failures: 0},
			},
		}},
	}

	data, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	root := typesDecodeMap(t, data)
	typesAssertKeys(t, root, "report", "project", "from", "to", "units", "summary", "sessions")
	if got := typesString(t, root["project"], "report.project"); got != "example/app" {
		t.Errorf("report.project = %q, want example/app", got)
	}
	if got := typesString(t, root["from"], "report.from"); got != "2026-12-01" {
		t.Errorf("report.from = %q, want 2026-12-01", got)
	}
	if got := typesString(t, root["to"], "report.to"); got != "2026-12-07" {
		t.Errorf("report.to = %q, want 2026-12-07", got)
	}

	units := typesArray(t, root["units"], "report.units")
	if len(units) != 1 {
		t.Fatalf("report.units length = %d, want 1", len(units))
	}
	unit := typesObject(t, units[0], "units[0]")
	typesAssertKeys(t, unit, "unit", "item", "ended", "ended_at", "plan", "submitted", "landed", "review", "phases", "waits", "blocked", "tokens")
	if got := typesString(t, unit["ended_at"], "unit.ended_at"); got != "2026-12-05T10:00:00+08:00" {
		t.Errorf("unit.ended_at = %q", got)
	}
	typesRequireString(t, unit, "ended", "unit", "landed")
	item := typesObject(t, unit["item"], "unit.item")
	typesAssertKeys(t, item, "unit.item", "id", "kind", "title", "issue", "status")
	typesRequireNumber(t, item, "id", "unit.item", "15")
	typesRequireString(t, item, "kind", "unit.item", "unit")
	typesRequireString(t, item, "title", "unit.item", "Build stats")
	typesRequireString(t, item, "issue", "unit.item", "example/app#15")
	typesRequireString(t, item, "status", "unit.item", "Landed")
	plan := typesObject(t, unit["plan"], "unit.plan")
	typesAssertKeys(t, plan, "unit.plan", "work_items", "longest_chain", "first_batch", "declared_items", "code_lines", "files")
	for key, want := range map[string]string{
		"work_items": "7", "longest_chain": "3", "first_batch": "4",
		"declared_items": "8", "code_lines": "1000", "files": "15",
	} {
		typesRequireNumber(t, plan, key, "unit.plan", want)
	}
	sizeWants := map[string]struct {
		commits string
		base    string
		derived bool
		lines   map[string][3]string
	}{
		"submitted": {
			commits: "2", base: "base-submit", derived: true,
			lines: map[string][3]string{
				"code": {"10", "800", "150"}, "test": {"3", "200", "10"},
				"docs": {"1", "20", "2"}, "generated": {"1", "10", "0"},
			},
		},
		"landed": {
			commits: "3", base: "base-land", derived: false,
			lines: map[string][3]string{
				"code": {"10", "820", "160"}, "test": {"3", "200", "10"},
				"docs": {"1", "20", "2"}, "generated": {"1", "10", "0"},
			},
		},
	}
	for _, sizeKey := range []string{"submitted", "landed"} {
		want := sizeWants[sizeKey]
		size := typesObject(t, unit[sizeKey], "unit."+sizeKey)
		typesAssertKeys(t, size, "unit."+sizeKey, "state", "commits", "base", "base_derived", "code", "test", "docs", "generated")
		typesRequireString(t, size, "state", "unit."+sizeKey, "ready")
		typesRequireNumber(t, size, "commits", "unit."+sizeKey, want.commits)
		typesRequireString(t, size, "base", "unit."+sizeKey, want.base)
		typesRequireBool(t, size, "base_derived", "unit."+sizeKey, want.derived)
		for _, category := range []string{"code", "test", "docs", "generated"} {
			lines := typesObject(t, size[category], "unit."+sizeKey+"."+category)
			typesAssertKeys(t, lines, "unit."+sizeKey+"."+category, "files", "added", "deleted")
			values := want.lines[category]
			typesRequireNumber(t, lines, "files", "unit."+sizeKey+"."+category, values[0])
			typesRequireNumber(t, lines, "added", "unit."+sizeKey+"."+category, values[1])
			typesRequireNumber(t, lines, "deleted", "unit."+sizeKey+"."+category, values[2])
		}
	}
	review := typesObject(t, unit["review"], "unit.review")
	typesAssertKeys(t, review, "unit.review", "rounds", "returned_items", "handled_items")
	typesRequireNumber(t, review, "rounds", "unit.review", "2")
	typesRequireNumber(t, review, "returned_items", "unit.review", "4")
	typesRequireNumber(t, review, "handled_items", "unit.review", "5")
	phases := typesArray(t, unit["phases"], "unit.phases")
	if len(phases) != 2 {
		t.Fatalf("unit.phases length = %d, want 2", len(phases))
	}
	phaseWants := []struct {
		name, seconds, count string
	}{
		{"started..submitted", "14400", "2"},
		{"submitted..returned", "3600", "1"},
	}
	phaseLabels := []string{"unit.phases[0]", "unit.phases[1]"}
	for i, want := range phaseWants {
		label := phaseLabels[i]
		phase := typesObject(t, phases[i], label)
		typesAssertKeys(t, phase, label, "name", "seconds", "count")
		typesRequireString(t, phase, "name", label, want.name)
		typesRequireNumber(t, phase, "seconds", label, want.seconds)
		typesRequireNumber(t, phase, "count", label, want.count)
	}
	waits := typesObject(t, unit["waits"], "unit.waits")
	typesAssertKeys(t, waits, "unit.waits", "answer", "load", "conflict", "external")
	waitWants := map[string][2]string{
		"answer": {"2400", "1"}, "load": {"1500", "1"},
		"conflict": {"12.5", "2"}, "external": {"0", "0"},
	}
	for _, kind := range []string{"answer", "load", "conflict", "external"} {
		wait := typesObject(t, waits[kind], "unit.waits."+kind)
		typesAssertKeys(t, wait, "unit.waits."+kind, "seconds", "count")
		typesRequireNumber(t, wait, "seconds", "unit.waits."+kind, waitWants[kind][0])
		typesRequireNumber(t, wait, "count", "unit.waits."+kind, waitWants[kind][1])
	}
	blocked := typesObject(t, unit["blocked"], "unit.blocked")
	typesAssertKeys(t, blocked, "unit.blocked", "start", "board", "pending")
	for key, want := range map[string]string{"start": "7200", "board": "1800", "pending": "3600"} {
		typesRequireNumber(t, blocked, key, "unit.blocked", want)
	}
	tokens := typesObject(t, unit["tokens"], "unit.tokens")
	typesAssertKeys(t, tokens, "unit.tokens", "input", "output", "cache_read", "cache_creation", "links")
	for key, want := range map[string]string{
		"input": "900000", "output": "60000", "cache_read": "4000000",
		"cache_creation": "300000", "links": "2",
	} {
		typesRequireNumber(t, tokens, key, "unit.tokens", want)
	}

	summary := typesObject(t, root["summary"], "report.summary")
	typesAssertKeys(t, summary, "report.summary", "counts", "plan", "submitted", "landed", "review", "phases", "waits", "blocked", "tokens")
	counts := typesObject(t, summary["counts"], "summary.counts")
	typesAssertKeys(t, counts, "summary.counts", "landed", "completed", "withdrawn")
	for key, want := range map[string]string{"landed": "3", "completed": "2", "withdrawn": "1"} {
		typesRequireNumber(t, counts, key, "summary.counts", want)
	}
	summaryPlan := typesObject(t, summary["plan"], "summary.plan")
	typesAssertKeys(t, summaryPlan, "summary.plan", "work_items", "longest_chain", "first_batch", "declared_items", "code_lines", "files")
	statKeys := []string{"median", "total"}
	for _, tc := range []struct {
		key, median, total string
	}{
		{"work_items", "7", "21"},
		{"longest_chain", "3", "9"},
		{"first_batch", "4", "12"},
		{"declared_items", "8", "24"},
		{"code_lines", "1000.5", "3000"},
		{"files", "15", "45"},
	} {
		obj := typesObject(t, summaryPlan[tc.key], "summary.plan."+tc.key)
		typesAssertKeys(t, obj, "summary.plan."+tc.key, statKeys...)
		typesRequireStat(t, obj, "summary.plan."+tc.key, tc.median, tc.total)
	}
	sizeSummaryWants := map[string]map[string][2]string{
		"submitted": {
			"commits": {"2", "6"}, "code.files": {"10", "30"}, "code.added": {"800", "2400"}, "code.deleted": {"150", "450"},
			"test.files": {"3", "9"}, "test.added": {"200", "600"}, "test.deleted": {"10", "30"},
			"docs.files": {"1", "3"}, "docs.added": {"20", "60"}, "docs.deleted": {"2", "6"},
			"generated.files": {"1", "3"}, "generated.added": {"10", "30"}, "generated.deleted": {"0", "0"},
		},
		"landed": {
			"commits": {"3", "9"}, "code.files": {"12.5", "37.5"}, "code.added": {"820", "2460"}, "code.deleted": {"160", "480"},
			"test.files": {"3", "9"}, "test.added": {"200", "600"}, "test.deleted": {"10", "30"},
			"docs.files": {"1", "3"}, "docs.added": {"20", "60"}, "docs.deleted": {"2", "6"},
			"generated.files": {"1", "3"}, "generated.added": {"10", "30"}, "generated.deleted": {"0", "0"},
		},
	}
	for _, sizeKey := range []string{"submitted", "landed"} {
		sizeSummary := typesObject(t, summary[sizeKey], "summary."+sizeKey)
		typesAssertKeys(t, sizeSummary, "summary."+sizeKey, "commits", "code", "test", "docs", "generated")
		commits := typesObject(t, sizeSummary["commits"], "summary."+sizeKey+".commits")
		typesAssertKeys(t, commits, "summary."+sizeKey+".commits", statKeys...)
		typesRequireStat(t, commits, "summary."+sizeKey+".commits", sizeSummaryWants[sizeKey]["commits"][0], sizeSummaryWants[sizeKey]["commits"][1])
		for _, category := range []string{"code", "test", "docs", "generated"} {
			files := typesObject(t, sizeSummary[category], "summary."+sizeKey+"."+category)
			typesAssertKeys(t, files, "summary."+sizeKey+"."+category, "files", "added", "deleted")
			for _, field := range []string{"files", "added", "deleted"} {
				label := "summary." + sizeKey + "." + category + "." + field
				obj := typesObject(t, files[field], label)
				typesAssertKeys(t, obj, label, statKeys...)
				want := sizeSummaryWants[sizeKey][category+"."+field]
				typesRequireStat(t, obj, label, want[0], want[1])
			}
		}
	}
	summaryReview := typesObject(t, summary["review"], "summary.review")
	typesAssertKeys(t, summaryReview, "summary.review", "rounds", "returned_items", "handled_items")
	for key, want := range map[string][2]string{
		"rounds": {"2", "6"}, "returned_items": {"4", "12"}, "handled_items": {"5", "15"},
	} {
		obj := typesObject(t, summaryReview[key], "summary.review."+key)
		typesAssertKeys(t, obj, "summary.review."+key, statKeys...)
		typesRequireStat(t, obj, "summary.review."+key, want[0], want[1])
	}
	summaryPhases := typesObject(t, summary["phases"], "summary.phases")
	typesAssertKeys(t, summaryPhases, "summary.phases", "started..submitted")
	phaseSummary := typesObject(t, summaryPhases["started..submitted"], "summary.phases.started..submitted")
	typesAssertKeys(t, phaseSummary, "summary.phases.started..submitted", "seconds", "count")
	phaseSeconds := typesObject(t, phaseSummary["seconds"], "phaseSummary.seconds")
	typesAssertKeys(t, phaseSeconds, "phaseSummary.seconds", statKeys...)
	typesRequireStat(t, phaseSeconds, "phaseSummary.seconds", "14400", "43200")
	phaseCount := typesObject(t, phaseSummary["count"], "phaseSummary.count")
	typesAssertKeys(t, phaseCount, "phaseSummary.count", statKeys...)
	typesRequireStat(t, phaseCount, "phaseSummary.count", "2", "6")
	summaryWaits := typesObject(t, summary["waits"], "summary.waits")
	typesAssertKeys(t, summaryWaits, "summary.waits", "answer", "load", "conflict", "external")
	waitSummaryWants := map[string]map[string][2]string{
		"answer":   {"seconds": {"2400", "7200"}, "count": {"1", "3"}},
		"load":     {"seconds": {"1500", "4500"}, "count": {"1", "3"}},
		"conflict": {"seconds": {"12.5", "37.5"}, "count": {"2", "6"}},
		"external": {"seconds": {"0", "0"}, "count": {"0", "0"}},
	}
	for _, kind := range []string{"answer", "load", "conflict", "external"} {
		waitSummary := typesObject(t, summaryWaits[kind], "summary.waits."+kind)
		typesAssertKeys(t, waitSummary, "summary.waits."+kind, "seconds", "count")
		for _, field := range []string{"seconds", "count"} {
			label := "summary.waits." + kind + "." + field
			obj := typesObject(t, waitSummary[field], label)
			typesAssertKeys(t, obj, label, statKeys...)
			want := waitSummaryWants[kind][field]
			typesRequireStat(t, obj, label, want[0], want[1])
		}
	}
	summaryBlocked := typesObject(t, summary["blocked"], "summary.blocked")
	typesAssertKeys(t, summaryBlocked, "summary.blocked", "start", "board", "pending")
	for key, want := range map[string][2]string{
		"start": {"7200", "21600"}, "board": {"1800", "5400"}, "pending": {"3600", "10800"},
	} {
		obj := typesObject(t, summaryBlocked[key], "summary.blocked."+key)
		typesAssertKeys(t, obj, "summary.blocked."+key, statKeys...)
		typesRequireStat(t, obj, "summary.blocked."+key, want[0], want[1])
	}
	summaryTokens := typesObject(t, summary["tokens"], "summary.tokens")
	typesAssertKeys(t, summaryTokens, "summary.tokens", "input", "output", "cache_read", "cache_creation", "links")
	for key, want := range map[string][2]string{
		"input": {"900000", "2700000"}, "output": {"60000", "180000"},
		"cache_read": {"4000000", "12000000"}, "cache_creation": {"300000", "900000"},
		"links": {"2", "6"},
	} {
		obj := typesObject(t, summaryTokens[key], "summary.tokens."+key)
		typesAssertKeys(t, obj, "summary.tokens."+key, statKeys...)
		typesRequireStat(t, obj, "summary.tokens."+key, want[0], want[1])
	}

	sessions := typesArray(t, root["sessions"], "report.sessions")
	if len(sessions) != 1 {
		t.Fatalf("report.sessions length = %d, want 1", len(sessions))
	}
	session := typesObject(t, sessions[0], "sessions[0]")
	typesAssertKeys(t, session, "sessions[0]", "session", "retired", "tokens", "requests", "tools")
	typesRequireString(t, session, "session", "sessions[0]", "engineer-1")
	typesRequireBool(t, session, "retired", "sessions[0]", true)
	typesRequireNumber(t, session, "requests", "sessions[0]", "42")
	sessionTokens := typesObject(t, session["tokens"], "sessions[0].tokens")
	typesAssertKeys(t, sessionTokens, "sessions[0].tokens", "total", "overhead", "attributed", "unattributed")
	tokenGroupWants := map[string]map[string]string{
		"total": {
			"input": "900000", "output": "60000", "cache_read": "4000000",
			"cache_creation": "300000", "total": "5260000",
		},
		"overhead": {
			"input": "100000", "output": "10000", "cache_read": "500000",
			"cache_creation": "50000", "total": "660000",
		},
		"attributed": {
			"input": "700000", "output": "45000", "cache_read": "3000000",
			"cache_creation": "200000", "total": "3945000",
		},
		"unattributed": {
			"input": "100000", "output": "5000", "cache_read": "500000",
			"cache_creation": "50000", "total": "655000",
		},
	}
	for _, group := range []string{"total", "overhead", "attributed", "unattributed"} {
		label := "sessions[0].tokens." + group
		groupObj := typesObject(t, sessionTokens[group], label)
		typesAssertKeys(t, groupObj, label, "input", "output", "cache_read", "cache_creation", "total")
		for field, want := range tokenGroupWants[group] {
			typesRequireNumber(t, groupObj, field, label, want)
		}
	}
	tools := typesArray(t, session["tools"], "sessions[0].tools")
	if len(tools) != 2 {
		t.Fatalf("sessions[0].tools length = %d, want 2", len(tools))
	}
	toolWants := []struct {
		name, calls, failures string
	}{{"Bash", "900", "40"}, {"Read", "10", "0"}}
	toolLabels := []string{"sessions[0].tools[0]", "sessions[0].tools[1]"}
	for i, want := range toolWants {
		label := toolLabels[i]
		tool := typesObject(t, tools[i], label)
		typesAssertKeys(t, tool, label, "name", "calls", "failures")
		typesRequireString(t, tool, "name", label, want.name)
		typesRequireNumber(t, tool, "calls", label, want.calls)
		typesRequireNumber(t, tool, "failures", label, want.failures)
	}

	var decoded Report
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal decoded report: %v", err)
	}
	if !bytes.Equal(again, data) {
		t.Errorf("report JSON changed across round trip\n first: %s\nsecond: %s", data, again)
	}
}

// TestTypesOriginsJSONRoundTrip checks the full defect-origins report JSON keys, values, and round trip.
func TestTypesOriginsJSONRoundTrip(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	issueAt := time.Date(2026, 11, 20, 9, 0, 0, 0, loc)
	landedAt := time.Date(2026, 12, 5, 12, 0, 0, 0, loc)
	tracedAt := time.Date(2026, 12, 5, 12, 5, 0, 0, loc)
	fixAt := time.Date(2026, 12, 5, 12, 4, 0, 0, loc)
	dismissedAt := time.Date(2026, 12, 5, 13, 0, 0, 0, loc)
	report := OriginsReport{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []OriginRow{{
			Item: ItemView{
				ID:     70,
				Kind:   ledger.KindUnit,
				Title:  "Fix login",
				Issue:  typesPtr("example/app#60"),
				Status: "Landed",
			},
			Issue:        IssueView{Number: 60, Title: "Login fails", CreatedAt: issueAt},
			LandedAt:     landedAt,
			IntroducedBy: IntroducedBy{State: "units", Items: []ItemView{{ID: 15, Kind: ledger.KindUnit, Title: "Build login", Issue: typesPtr("example/app#15"), Status: "Completed"}, {ID: 8, Kind: ledger.KindUnit, Title: "Token store", Issue: typesPtr("example/lib#8"), Status: "Completed"}}},
			Trace: Trace{
				State:    "ready",
				Detail:   "",
				TracedAt: typesPtr(tracedAt),
				Fixes: []TraceFix{
					{Commit: "9c1", State: "ready", Detail: "", TracedAt: typesPtr(fixAt)},
					{Commit: "abc", State: ledger.TraceFixUntried, Detail: "", TracedAt: nil},
				},
				Units: []TraceUnit{{
					Item:    ItemView{ID: 15, Kind: ledger.KindUnit, Title: "Build login", Issue: typesPtr("example/app#15"), Status: "Completed"},
					Lines:   10,
					Commits: []TraceLine{{Fix: "9c1", Commit: "d1", Lines: 10}},
				}},
				Unmatched: []TraceLine{{Fix: "9c1", Commit: "5e2", Lines: 2}},
			},
			Status:    "agree",
			Common:    []ItemView{{ID: 15, Kind: ledger.KindUnit, Title: "Build login", Issue: typesPtr("example/app#15"), Status: "Completed"}},
			Dismissal: &Dismissal{Dismissed: true, Reason: typesPtr("formatting commit only"), At: typesPtr(dismissedAt)},
		}},
	}

	data, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal origins report: %v", err)
	}
	root := typesDecodeMap(t, data)
	typesAssertKeys(t, root, "origins report", "project", "from", "to", "units")
	typesRequireString(t, root, "project", "origins report", "example/app")
	typesRequireString(t, root, "from", "origins report", "2026-12-01")
	typesRequireString(t, root, "to", "origins report", "2026-12-07")
	units := typesArray(t, root["units"], "origins report.units")
	if len(units) != 1 {
		t.Fatalf("origins report.units length = %d, want 1", len(units))
	}
	row := typesObject(t, units[0], "origins units[0]")
	typesAssertKeys(t, row, "origin", "item", "issue", "landed_at", "introduced_by", "trace", "status", "common", "dismissal")
	originItem := typesObject(t, row["item"], "origin.item")
	typesAssertKeys(t, originItem, "origin.item", "id", "kind", "title", "issue", "status")
	typesRequireNumber(t, originItem, "id", "origin.item", "70")
	typesRequireString(t, originItem, "kind", "origin.item", "unit")
	typesRequireString(t, originItem, "title", "origin.item", "Fix login")
	typesRequireString(t, originItem, "issue", "origin.item", "example/app#60")
	typesRequireString(t, originItem, "status", "origin.item", "Landed")
	typesRequireString(t, row, "status", "origin", "agree")
	typesRequireString(t, row, "landed_at", "origin", "2026-12-05T12:00:00+08:00")
	issue := typesObject(t, row["issue"], "origin.issue")
	typesAssertKeys(t, issue, "origin.issue", "number", "title", "created_at")
	typesRequireNumber(t, issue, "number", "origin.issue", "60")
	typesRequireString(t, issue, "title", "origin.issue", "Login fails")
	typesRequireString(t, issue, "created_at", "origin.issue", "2026-11-20T09:00:00+08:00")
	introducedBy := typesObject(t, row["introduced_by"], "origin.introduced_by")
	typesAssertKeys(t, introducedBy, "origin.introduced_by", "state", "items", "unknown")
	typesRequireString(t, introducedBy, "state", "origin.introduced_by", "units")
	typesRequireNull(t, introducedBy, "unknown", "origin.introduced_by")
	introducedItems := typesArray(t, introducedBy["items"], "origin.introduced_by.items")
	if len(introducedItems) != 2 {
		t.Fatalf("introduced_by.items length = %d, want 2", len(introducedItems))
	}
	introducedWants := []struct {
		id, title, issue string
	}{
		{"15", "Build login", "example/app#15"},
		{"8", "Token store", "example/lib#8"},
	}
	introducedLabels := []string{"origin.introduced_by.items[0]", "origin.introduced_by.items[1]"}
	for i, want := range introducedWants {
		label := introducedLabels[i]
		item := typesObject(t, introducedItems[i], label)
		typesAssertKeys(t, item, label, "id", "kind", "title", "issue", "status")
		typesRequireNumber(t, item, "id", label, want.id)
		typesRequireString(t, item, "kind", label, "unit")
		typesRequireString(t, item, "title", label, want.title)
		typesRequireString(t, item, "issue", label, want.issue)
		typesRequireString(t, item, "status", label, "Completed")
	}
	trace := typesObject(t, row["trace"], "origin.trace")
	typesAssertKeys(t, trace, "origin.trace", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	typesRequireString(t, trace, "state", "origin.trace", "ready")
	typesRequireString(t, trace, "detail", "origin.trace", "")
	typesRequireString(t, trace, "traced_at", "origin.trace", "2026-12-05T12:05:00+08:00")
	fixes := typesArray(t, trace["fixes"], "origin.trace.fixes")
	if len(fixes) != 2 {
		t.Fatalf("trace.fixes length = %d, want 2", len(fixes))
	}
	fix := typesObject(t, fixes[0], "origin.trace.fixes[0]")
	typesAssertKeys(t, fix, "origin.trace.fixes[0]", "commit", "state", "detail", "traced_at")
	typesRequireString(t, fix, "commit", "origin.trace.fixes[0]", "9c1")
	typesRequireString(t, fix, "state", "origin.trace.fixes[0]", "ready")
	typesRequireString(t, fix, "detail", "origin.trace.fixes[0]", "")
	typesRequireString(t, fix, "traced_at", "origin.trace.fixes[0]", "2026-12-05T12:04:00+08:00")
	untried := typesObject(t, fixes[1], "origin.trace.fixes[1]")
	typesAssertKeys(t, untried, "origin.trace.fixes[1]", "commit", "state", "detail", "traced_at")
	typesRequireString(t, untried, "commit", "origin.trace.fixes[1]", "abc")
	typesRequireString(t, untried, "state", "origin.trace.fixes[1]", ledger.TraceFixUntried)
	typesRequireString(t, untried, "detail", "origin.trace.fixes[1]", "")
	typesRequireNull(t, untried, "traced_at", "untried fix")
	traceUnits := typesArray(t, trace["units"], "origin.trace.units")
	if len(traceUnits) != 1 {
		t.Fatalf("trace.units length = %d, want 1", len(traceUnits))
	}
	traceUnit := typesObject(t, traceUnits[0], "origin.trace.units[0]")
	typesAssertKeys(t, traceUnit, "origin.trace.units[0]", "item", "lines", "commits")
	traceUnitItem := typesObject(t, traceUnit["item"], "origin.trace.units[0].item")
	typesAssertKeys(t, traceUnitItem, "origin.trace.units[0].item", "id", "kind", "title", "issue", "status")
	typesRequireNumber(t, traceUnitItem, "id", "origin.trace.units[0].item", "15")
	typesRequireString(t, traceUnitItem, "kind", "origin.trace.units[0].item", "unit")
	typesRequireString(t, traceUnitItem, "title", "origin.trace.units[0].item", "Build login")
	typesRequireString(t, traceUnitItem, "issue", "origin.trace.units[0].item", "example/app#15")
	typesRequireString(t, traceUnitItem, "status", "origin.trace.units[0].item", "Completed")
	typesRequireNumber(t, traceUnit, "lines", "origin.trace.units[0]", "10")
	commits := typesArray(t, traceUnit["commits"], "origin.trace.units[0].commits")
	if len(commits) != 1 {
		t.Fatalf("traceUnit.commits length = %d, want 1", len(commits))
	}
	commitLine := typesObject(t, commits[0], "traceLine")
	typesAssertKeys(t, commitLine, "traceLine", "fix", "commit", "lines")
	typesRequireString(t, commitLine, "fix", "traceLine", "9c1")
	typesRequireString(t, commitLine, "commit", "traceLine", "d1")
	typesRequireNumber(t, commitLine, "lines", "traceLine", "10")
	unmatched := typesArray(t, trace["unmatched"], "origin.trace.unmatched")
	if len(unmatched) != 1 {
		t.Fatalf("trace.unmatched length = %d, want 1", len(unmatched))
	}
	unmatchedLine := typesObject(t, unmatched[0], "unmatched line")
	typesAssertKeys(t, unmatchedLine, "unmatched line", "fix", "commit", "lines")
	typesRequireString(t, unmatchedLine, "fix", "unmatched line", "9c1")
	typesRequireString(t, unmatchedLine, "commit", "unmatched line", "5e2")
	typesRequireNumber(t, unmatchedLine, "lines", "unmatched line", "2")
	common := typesArray(t, row["common"], "origin.common")
	if len(common) != 1 {
		t.Fatalf("origin.common length = %d, want 1", len(common))
	}
	commonItem := typesObject(t, common[0], "origin.common[0]")
	typesAssertKeys(t, commonItem, "origin.common[0]", "id", "kind", "title", "issue", "status")
	typesRequireNumber(t, commonItem, "id", "origin.common[0]", "15")
	typesRequireString(t, commonItem, "kind", "origin.common[0]", "unit")
	typesRequireString(t, commonItem, "title", "origin.common[0]", "Build login")
	typesRequireString(t, commonItem, "issue", "origin.common[0]", "example/app#15")
	typesRequireString(t, commonItem, "status", "origin.common[0]", "Completed")
	dismissal := typesObject(t, row["dismissal"], "origin.dismissal")
	typesAssertKeys(t, dismissal, "origin.dismissal", "dismissed", "reason", "at")
	typesRequireBool(t, dismissal, "dismissed", "origin.dismissal", true)
	typesRequireString(t, dismissal, "reason", "origin.dismissal", "formatting commit only")
	typesRequireString(t, dismissal, "at", "origin.dismissal", "2026-12-05T13:00:00+08:00")

	var decoded OriginsReport
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal origins report: %v", err)
	}
	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal decoded origins report: %v", err)
	}
	if !bytes.Equal(again, data) {
		t.Errorf("origins report JSON changed across round trip\n first: %s\nsecond: %s", data, again)
	}
}

// TestJSONNullAndZeroDistinction checks that nullable fields encode null while zero values encode their zero.
func TestJSONNullAndZeroDistinction(t *testing.T) {
	planData, err := json.Marshal(Plan{LongestChain: typesPtr(0)})
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	plan := typesDecodeMap(t, planData)
	typesAssertKeys(t, plan, "plan", "work_items", "longest_chain", "first_batch", "declared_items", "code_lines", "files")
	for _, key := range []string{"work_items", "first_batch", "declared_items", "code_lines", "files"} {
		typesRequireNull(t, plan, key, "plan")
	}
	if got := typesNumber(t, plan["longest_chain"], "plan.longest_chain"); got != "0" {
		t.Errorf("plan.longest_chain = %s, want 0", got)
	}
	var decodedPlan Plan
	if err = json.Unmarshal(planData, &decodedPlan); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	if decodedPlan.WorkItems != nil || decodedPlan.LongestChain == nil || *decodedPlan.LongestChain != 0 {
		t.Errorf("decoded plan = %+v, want nil work items and zero longest chain", decodedPlan)
	}

	nullIssue, err := json.Marshal(ItemView{Issue: nil})
	if err != nil {
		t.Fatalf("marshal nil issue: %v", err)
	}
	emptyIssue, err := json.Marshal(ItemView{Issue: typesPtr("")})
	if err != nil {
		t.Fatalf("marshal empty issue: %v", err)
	}
	nullIssueObj := typesDecodeMap(t, nullIssue)
	typesRequireNull(t, nullIssueObj, "issue", "nil issue item")
	emptyIssueObj := typesDecodeMap(t, emptyIssue)
	if got, ok := emptyIssueObj["issue"].(string); !ok || got != "" {
		t.Errorf("empty issue = %#v, want empty string", emptyIssueObj["issue"])
	}

	pending, err := json.Marshal(Size{State: ledger.SizePending})
	if err != nil {
		t.Fatalf("marshal pending size: %v", err)
	}
	pendingObj := typesDecodeMap(t, pending)
	typesAssertKeys(t, pendingObj, "pending size", "state", "commits", "base", "base_derived", "code", "test", "docs", "generated")
	if got := typesString(t, pendingObj["state"], "pending size.state"); got != "pending" {
		t.Errorf("pending size.state = %q, want pending", got)
	}
	for _, key := range []string{"commits", "base", "base_derived", "code", "test", "docs", "generated"} {
		typesRequireNull(t, pendingObj, key, "pending size")
	}

	readyZero, err := json.Marshal(Size{
		State:       ledger.SizeReady,
		Commits:     typesPtr(0),
		Base:        typesPtr(""),
		BaseDerived: typesPtr(false),
		Code:        &SizeLines{},
		Test:        &SizeLines{},
		Docs:        &SizeLines{},
		Generated:   &SizeLines{},
	})
	if err != nil {
		t.Fatalf("marshal ready zero size: %v", err)
	}
	readyObj := typesDecodeMap(t, readyZero)
	if got := typesNumber(t, readyObj["commits"], "ready size.commits"); got != "0" {
		t.Errorf("ready size.commits = %s, want 0", got)
	}
	if got, ok := readyObj["base"].(string); !ok || got != "" {
		t.Errorf("ready size.base = %#v, want empty string", readyObj["base"])
	}
	if typesTruth(t, readyObj["base_derived"], "ready size.base_derived") {
		t.Error("ready size.base_derived = true, want false")
	}
	for _, category := range []string{"code", "test", "docs", "generated"} {
		lines := typesObject(t, readyObj[category], "ready size."+category)
		for _, field := range []string{"files", "added", "deleted"} {
			if got := typesNumber(t, lines[field], "ready size."+category+"."+field); got != "0" {
				t.Errorf("ready size.%s.%s = %s, want 0", category, field, got)
			}
		}
	}

	nullStat, err := json.Marshal(Stat{})
	if err != nil {
		t.Fatalf("marshal null stat: %v", err)
	}
	nullStatObj := typesDecodeMap(t, nullStat)
	typesAssertKeys(t, nullStatObj, "null stat", "median", "total")
	typesRequireNull(t, nullStatObj, "median", "null stat")
	typesRequireNull(t, nullStatObj, "total", "null stat")
	zeroStat, err := json.Marshal(Stat{Median: typesPtr(0.0), Total: typesPtr(0.0)})
	if err != nil {
		t.Fatalf("marshal zero stat: %v", err)
	}
	zeroStatObj := typesDecodeMap(t, zeroStat)
	if got := typesNumber(t, zeroStatObj["median"], "zero stat.median"); got != "0" {
		t.Errorf("zero stat.median = %s, want 0", got)
	}
	if got := typesNumber(t, zeroStatObj["total"], "zero stat.total"); got != "0" {
		t.Errorf("zero stat.total = %s, want 0", got)
	}

	unrecorded, err := json.Marshal(IntroducedBy{State: "unrecorded", Items: []ItemView{}})
	if err != nil {
		t.Fatalf("marshal unrecorded origin: %v", err)
	}
	unrecordedObj := typesDecodeMap(t, unrecorded)
	if arr := typesArray(t, unrecordedObj["items"], "unrecorded.items"); len(arr) != 0 {
		t.Errorf("unrecorded.items length = %d, want 0", len(arr))
	}
	typesRequireNull(t, unrecordedObj, "unknown", "unrecorded")
	emptyUnknown, err := json.Marshal(IntroducedBy{State: "unknown", Items: []ItemView{}, Unknown: typesPtr("")})
	if err != nil {
		t.Fatalf("marshal empty unknown reason: %v", err)
	}
	emptyUnknownObj := typesDecodeMap(t, emptyUnknown)
	if got, ok := emptyUnknownObj["unknown"].(string); !ok || got != "" {
		t.Errorf("empty unknown reason = %#v, want empty string", emptyUnknownObj["unknown"])
	}

	nullTrace, err := json.Marshal(Trace{Fixes: []TraceFix{{Commit: "abc", State: ledger.TraceFixUntried}}})
	if err != nil {
		t.Fatalf("marshal null traced_at: %v", err)
	}
	nullTraceObj := typesDecodeMap(t, nullTrace)
	typesRequireNull(t, nullTraceObj, "traced_at", "trace")
	fixes := typesArray(t, nullTraceObj["fixes"], "trace.fixes")
	typesRequireNull(t, typesObject(t, fixes[0], "trace.fixes[0]"), "traced_at", "trace.fixes[0]")

	unexplained, err := json.Marshal(Dismissal{Dismissed: false})
	if err != nil {
		t.Fatalf("marshal unexplained dismissal: %v", err)
	}
	unexplainedObj := typesDecodeMap(t, unexplained)
	if typesTruth(t, unexplainedObj["dismissed"], "unexplained.dismissed") {
		t.Error("unexplained.dismissed = true, want false")
	}
	typesRequireNull(t, unexplainedObj, "reason", "unexplained dismissal")
	typesRequireNull(t, unexplainedObj, "at", "unexplained dismissal")

	noDismissal, err := json.Marshal(OriginRow{})
	if err != nil {
		t.Fatalf("marshal origin without dismissal: %v", err)
	}
	noDismissalObj := typesDecodeMap(t, noDismissal)
	if _, ok := noDismissalObj["dismissal"]; ok {
		t.Error("origin without dismissal has dismissal key")
	}
	withDismissal, err := json.Marshal(OriginRow{Dismissal: &Dismissal{Dismissed: false}})
	if err != nil {
		t.Fatalf("marshal origin with dismissal: %v", err)
	}
	if _, ok := typesDecodeMap(t, withDismissal)["dismissal"]; !ok {
		t.Error("origin with dismissal lacks dismissal key")
	}
}

// TestJSONEmptyLists checks that zero-value reports and nested rows write empty arrays and objects instead of null.
func TestJSONEmptyLists(t *testing.T) {
	reportData, err := json.Marshal(Report{})
	if err != nil {
		t.Fatalf("marshal empty report: %v", err)
	}
	reportObj := typesDecodeMap(t, reportData)
	if arr := typesArray(t, reportObj["units"], "empty report.units"); len(arr) != 0 {
		t.Errorf("empty report.units length = %d, want 0", len(arr))
	}
	if arr := typesArray(t, reportObj["sessions"], "empty report.sessions"); len(arr) != 0 {
		t.Errorf("empty report.sessions length = %d, want 0", len(arr))
	}

	originsData, err := json.Marshal(OriginsReport{})
	if err != nil {
		t.Fatalf("marshal empty origins report: %v", err)
	}
	originsObj := typesDecodeMap(t, originsData)
	if arr := typesArray(t, originsObj["units"], "empty origins.units"); len(arr) != 0 {
		t.Errorf("empty origins.units length = %d, want 0", len(arr))
	}

	unitData, err := json.Marshal(UnitRow{})
	if err != nil {
		t.Fatalf("marshal empty unit row: %v", err)
	}
	if arr := typesArray(t, typesDecodeMap(t, unitData)["phases"], "empty unit.phases"); len(arr) != 0 {
		t.Errorf("empty unit.phases length = %d, want 0", len(arr))
	}

	summaryData, err := json.Marshal(Summary{})
	if err != nil {
		t.Fatalf("marshal empty summary: %v", err)
	}
	summaryPhases := typesDecodeMap(t, summaryData)["phases"]
	if phases, ok := summaryPhases.(map[string]any); !ok || len(phases) != 0 {
		t.Errorf("empty summary.phases = %#v, want empty object", summaryPhases)
	}

	sessionData, err := json.Marshal(SessionRow{})
	if err != nil {
		t.Fatalf("marshal empty session row: %v", err)
	}
	sessionObj := typesDecodeMap(t, sessionData)
	if arr := typesArray(t, sessionObj["tools"], "empty session.tools"); len(arr) != 0 {
		t.Errorf("empty session.tools length = %d, want 0", len(arr))
	}
	typesRequireBool(t, sessionObj, "retired", "empty session", false)

	originData, err := json.Marshal(OriginRow{})
	if err != nil {
		t.Fatalf("marshal empty origin row: %v", err)
	}
	originObj := typesDecodeMap(t, originData)
	if arr := typesArray(t, originObj["common"], "empty origin.common"); len(arr) != 0 {
		t.Errorf("empty origin.common length = %d, want 0", len(arr))
	}
	if _, ok := originObj["dismissal"]; ok {
		t.Error("empty origin row has dismissal key")
	}

	introducedData, err := json.Marshal(IntroducedBy{})
	if err != nil {
		t.Fatalf("marshal empty introduced_by: %v", err)
	}
	if arr := typesArray(t, typesDecodeMap(t, introducedData)["items"], "empty introduced_by.items"); len(arr) != 0 {
		t.Errorf("empty introduced_by.items length = %d, want 0", len(arr))
	}

	traceData, err := json.Marshal(Trace{})
	if err != nil {
		t.Fatalf("marshal empty trace: %v", err)
	}
	traceObj := typesDecodeMap(t, traceData)
	for _, key := range []string{"fixes", "units", "unmatched"} {
		if arr := typesArray(t, traceObj[key], "empty trace."+key); len(arr) != 0 {
			t.Errorf("empty trace.%s length = %d, want 0", key, len(arr))
		}
	}

	traceUnitData, err := json.Marshal(TraceUnit{})
	if err != nil {
		t.Fatalf("marshal empty trace unit: %v", err)
	}
	if arr := typesArray(t, typesDecodeMap(t, traceUnitData)["commits"], "empty trace_unit.commits"); len(arr) != 0 {
		t.Errorf("empty trace_unit.commits length = %d, want 0", len(arr))
	}

	nestedData, err := json.Marshal(Report{Units: []UnitRow{{}}, Sessions: []SessionRow{{}}})
	if err != nil {
		t.Fatalf("marshal report with empty rows: %v", err)
	}
	nestedObj := typesDecodeMap(t, nestedData)
	nestedUnit := typesObject(t, typesArray(t, nestedObj["units"], "nested units")[0], "nested unit")
	if arr := typesArray(t, nestedUnit["phases"], "nested unit.phases"); len(arr) != 0 {
		t.Errorf("nested unit.phases length = %d, want 0", len(arr))
	}
	nestedSession := typesObject(t, typesArray(t, nestedObj["sessions"], "nested sessions")[0], "nested session")
	if arr := typesArray(t, nestedSession["tools"], "nested session.tools"); len(arr) != 0 {
		t.Errorf("nested session.tools length = %d, want 0", len(arr))
	}
}

// TestJSONRFC3339Times checks that time fields encode as RFC 3339 in the local time zone.
func TestJSONRFC3339Times(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	at := time.Date(2026, 12, 5, 10, 30, 45, 0, loc)
	reportData, err := json.Marshal(Report{
		Units: []UnitRow{{EndedAt: at}},
		Sessions: []SessionRow{{
			Tokens: SessionTokens{},
		}},
	})
	if err != nil {
		t.Fatalf("marshal report with time: %v", err)
	}
	reportObj := typesDecodeMap(t, reportData)
	unit := typesObject(t, typesArray(t, reportObj["units"], "units")[0], "unit")
	if got := typesString(t, unit["ended_at"], "unit.ended_at"); got != "2026-12-05T10:30:45+08:00" {
		t.Errorf("unit.ended_at = %q, want RFC 3339 local time", got)
	}

	originsData, err := json.Marshal(OriginsReport{
		Units: []OriginRow{{
			Issue:    IssueView{CreatedAt: at},
			LandedAt: at,
			Trace:    Trace{TracedAt: typesPtr(at), Fixes: []TraceFix{{Commit: "abc", State: "ready", TracedAt: typesPtr(at)}}},
			Dismissal: &Dismissal{
				Dismissed: true,
				At:        typesPtr(at),
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal origins with times: %v", err)
	}
	originsObj := typesDecodeMap(t, originsData)
	origin := typesObject(t, typesArray(t, originsObj["units"], "units")[0], "origin")
	for _, tc := range []struct {
		label string
		value any
	}{
		{label: "landed_at", value: origin["landed_at"]},
		{label: "issue.created_at", value: typesObject(t, origin["issue"], "issue")["created_at"]},
		{label: "trace.traced_at", value: typesObject(t, origin["trace"], "trace")["traced_at"]},
		{label: "trace.fixes[0].traced_at", value: typesObject(t, typesArray(t, typesObject(t, origin["trace"], "trace")["fixes"], "fixes")[0], "fix")["traced_at"]},
		{label: "dismissal.at", value: typesObject(t, origin["dismissal"], "dismissal")["at"]},
	} {
		if got := typesString(t, tc.value, tc.label); got != "2026-12-05T10:30:45+08:00" {
			t.Errorf("%s = %q, want RFC 3339 local time", tc.label, got)
		}
	}
	if !strings.Contains(string(originsData), `"traced_at":"2026-12-05T10:30:45+08:00"`) {
		t.Errorf("origins JSON missing RFC 3339 time: %s", originsData)
	}
}
