package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const reportedContentRules = `  - {event: submitted, require: [reason, base], tell: [assignee]}
  - {event: approved, require: [reason], tell: [owner]}
`

func reportedWriteRules(t *testing.T, path, content string) {
	t.Helper()
	text := "status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"
	if content != "" {
		text += "content:\n" + content
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("writing rules file %s: %v", path, err)
	}
}

func reportedNewHarness(t *testing.T, rules string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithRules(rules),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = time.Minute
			c.Reconcile.Interval = time.Minute
			c.Reconcile.Grace = 0
		}),
	)
	h.Start()
	return h
}

func reportedRecord(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) int64 {
	t.Helper()
	args := map[string]any{"event": event}
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = fmt.Sprint(id)
	}
	args["items"] = refs
	for key, value := range extra {
		args[key] = value
	}
	var out struct {
		Records []struct {
			EventID int64 `json:"event_id"`
		} `json:"records"`
	}
	dataDoJSON(t, s, "ledger.record", args, &out)
	if len(out.Records) != 1 || out.Records[0].EventID == 0 {
		t.Fatalf("ledger.record %s returned %+v, want one event", event, out)
	}
	return out.Records[0].EventID
}

func reportedMetrics(pairs ...any) []map[string]any {
	out := make([]map[string]any, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"name": pairs[i], "value": pairs[i+1]})
	}
	return out
}

func reportedCorrect(t *testing.T, s *testkit.FakeSession, event int64, fields map[string]any) {
	t.Helper()
	args := map[string]any{
		"event": event,
		"why":   "correct reported content",
	}
	for key, value := range fields {
		args[key] = value
	}
	dataDoJSON(t, s, "ledger.correct", args, nil)
}

type reportedProjectStat struct {
	Project    string
	Quality    reconcile.Quality
	FieldsSeen map[string]bool
}

type reportedReply struct {
	Projects []string
	Stats    []reportedProjectStat
}

func reportedFetch(t *testing.T, baseURL, project string) reportedReply {
	t.Helper()
	target := baseURL + "/api/v1/dashboard"
	if project != "" {
		target += "?project=" + url.QueryEscape(project)
	}
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out struct {
		Projects []string `json:"projects"`
		Stats    []struct {
			Project         string                     `json:"project"`
			ReportedContent map[string]json.RawMessage `json:"reported_content"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding %s: %v", target, err)
	}
	reply := reportedReply{Projects: out.Projects}
	for _, stat := range out.Stats {
		if stat.ReportedContent == nil {
			t.Fatalf("stats[%s] is missing reported_content: %s", stat.Project, raw)
		}
		seen := make(map[string]bool)
		values := make(map[string]int)
		for _, field := range []string{"required", "missing", "mismatched", "corrected"} {
			value, ok := stat.ReportedContent[field]
			if !ok {
				t.Fatalf("stats[%s].reported_content is missing %q: %s", stat.Project, field, raw)
			}
			var number int
			if err := json.Unmarshal(value, &number); err != nil {
				t.Fatalf("stats[%s].reported_content.%s = %s: %v", stat.Project, field, value, err)
			}
			seen[field] = true
			values[field] = number
		}
		reply.Stats = append(reply.Stats, reportedProjectStat{
			Project: stat.Project,
			Quality: reconcile.Quality{
				Required:   values["required"],
				Missing:    values["missing"],
				Mismatched: values["mismatched"],
				Corrected:  values["corrected"],
			},
			FieldsSeen: seen,
		})
	}
	return reply
}

func reportedStatFor(t *testing.T, reply reportedReply, project string) reconcile.Quality {
	t.Helper()
	for _, stat := range reply.Stats {
		if stat.Project == project {
			for _, field := range []string{"required", "missing", "mismatched", "corrected"} {
				if !stat.FieldsSeen[field] {
					t.Fatalf("reported_content for %s missing %q", project, field)
				}
			}
			return stat.Quality
		}
	}
	t.Fatalf("stats = %+v, want project %q", reply.Stats, project)
	return reconcile.Quality{}
}

func reportedWaitSizeReady(t *testing.T, h *testkit.Harness, eventID int64) ledger.Size {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var last ledger.Size
	for attempt := 0; attempt < 6; attempt++ {
		err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
			last = svc.SizeOf(tx, ledger.EventID(eventID))
			return nil
		})
		if err != nil {
			t.Fatalf("reading size of event %d: %v", eventID, err)
		}
		if last.State == ledger.SizeReady {
			return last
		}
		if last.State == ledger.SizeNoCommits || last.State == ledger.SizeUnavailable {
			t.Fatalf("event %d size = %+v, want ready", eventID, last)
		}
		dataAdvance(t, h, time.Minute)
	}
	t.Fatalf("event %d size = %+v, want ready", eventID, last)
	return ledger.Size{}
}

func reportedLocalNoon(at time.Time, offsetDays int) time.Time {
	local := at.In(time.Local)
	return time.Date(local.Year(), local.Month(), local.Day()+offsetDays, 12, 0, 0, 0, time.Local)
}

func reportedAdvanceTo(t *testing.T, h *testkit.Harness, at time.Time) {
	t.Helper()
	delta := at.Sub(h.Clock().Now())
	if delta <= 0 {
		t.Fatalf("clock %s is not before %s", h.Clock().Now(), at)
	}
	dataAdvance(t, h, delta)
}

// TestReportedContentData covers REQ-dashboard-018 on the data API: zero values
// without content rules or a baseline, per-project figures with a ?project=
// filter, the 30-local-calendar-day boundary, corrections, exclusion of events
// before the window and landing size.
func TestReportedContentData(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, reportedContentRules)
	h := reportedNewHarness(t, rules)
	h.Settle()

	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()
	zero := reportedFetch(t, h.URL(), "")
	if got := reportedStatFor(t, zero, dataApp); got != (reconcile.Quality{}) {
		t.Errorf("reported_content without baseline for %s = %+v, want zeros", dataApp, got)
	}
	if got := reportedStatFor(t, zero, dataWeb); got != (reconcile.Quality{}) {
		t.Errorf("reported_content without baseline for %s = %+v, want zeros", dataWeb, got)
	}

	reportedWriteRules(t, rules, "")
	h.Elapse(time.Minute)
	noRules := reportedFetch(t, h.URL(), dataApp)
	if got := reportedStatFor(t, noRules, dataApp); got != (reconcile.Quality{}) {
		t.Errorf("reported_content without content rules = %+v, want zeros", got)
	}

	reportedWriteRules(t, rules, reportedContentRules)
	h.Elapse(time.Minute)
	base := reportedFetch(t, h.URL(), "")
	if got := reportedStatFor(t, base, dataApp); got != (reconcile.Quality{}) {
		t.Errorf("reported_content at baseline = %+v, want zeros", got)
	}

	archA := h.Session(dataApp, "arch-reported-a")
	engA := h.Session(dataApp, "eng-reported-a")
	archB := h.Session(dataWeb, "arch-reported-b")
	engB := h.Session(dataWeb, "eng-reported-b")

	oldUnit := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported old unit"})
	dataRecord(t, archA, "approved", []int64{oldUnit}, map[string]any{})
	boundaryAt := reportedLocalNoon(h.Clock().Now(), 1)
	reportedAdvanceTo(t, h, boundaryAt)
	boundaryUnit := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported boundary unit"})
	dataRecord(t, archA, "approved", []int64{boundaryUnit}, map[string]any{})
	reportedAdvanceTo(t, h, reportedLocalNoon(boundaryAt, 1))

	unit1 := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported submitted unit"})
	submitted1 := reportedRecord(t, engA, "submitted", []int64{unit1}, map[string]any{
		"note":   "no commits",
		"reason": "initial reason",
	})
	unit2 := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported return unit"})
	dataRecord(t, archA, "returned", []int64{unit2}, map[string]any{
		"note":    "tests missing",
		"metrics": reportedMetrics("returned-items", 2),
	})
	dataRecord(t, engA, "submitted", []int64{unit2}, map[string]any{
		"note":    "reworked",
		"reason":  "one fixed",
		"metrics": reportedMetrics("handled-items", 1),
	})
	unit3 := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported approved unit"})
	dataRecord(t, archA, "approved", []int64{unit3}, map[string]any{})

	unitWeb := dataCreateItem(t, archB, map[string]any{"kind": "unit", "title": "web submitted unit"})
	submittedWeb := reportedRecord(t, engB, "submitted", []int64{unitWeb}, map[string]any{
		"note":   "no commits",
		"reason": "web reason",
	})
	webApproved := dataCreateItem(t, archB, map[string]any{"kind": "unit", "title": "web approved unit"})
	dataRecord(t, archB, "approved", []int64{webApproved}, map[string]any{})

	reportedCorrect(t, engA, submitted1, map[string]any{"reason": "first corrected reason"})
	reportedCorrect(t, engA, submitted1, map[string]any{"reason": "final corrected reason"})
	reportedCorrect(t, engB, submittedWeb, map[string]any{"reason": "corrected web reason"})

	h.Settle()
	repo := h.Repo(dataApp)
	baseHead := repo.RemoteHeads()["main"]
	branch := "reported-content-data"
	wt := repo.Worktree(repo.Path(), branch)
	prior := repo.Commit(wt, map[string]string{"prior.go": strings.Repeat("var prior = 1\n", 220)})
	small := repo.Commit(wt, map[string]string{"small.go": strings.Repeat("var small = 1\n", 10)})
	landedUnit := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "reported landed unit"})
	dataRecord(t, archA, "dispatched", []int64{landedUnit}, map[string]any{"assignee": "eng-reported-a"})
	dataRecord(t, engA, "started", []int64{landedUnit}, map[string]any{"branch": branch})
	submittedLanded := reportedRecord(t, engA, "submitted", []int64{landedUnit}, map[string]any{
		"commit": small,
		"base":   prior,
		"reason": "small change",
	})
	big := repo.Commit(wt, map[string]string{"big.go": strings.Repeat("var big = 1\n", 10)})
	dataRecord(t, archA, "approved", []int64{landedUnit}, map[string]any{"commit": big, "reason": "approved"})
	dataRecord(t, engA, "boarded", []int64{landedUnit}, map[string]any{
		"branch": branch,
		"commit": big,
		"base":   baseHead,
	})
	repo.Land(branch)
	landedID := int64(0)
	for attempt := 0; attempt < 6 && landedID == 0; attempt++ {
		dataAdvance(t, h, time.Minute)
		show := dataShowItem(t, engA, landedUnit)
		if show.Item.Status != "Landed" {
			continue
		}
		for _, event := range show.Events {
			if event.Event == "landed" {
				landedID = event.ID
			}
		}
	}
	if landedID == 0 {
		t.Fatalf("unit %d did not land", landedUnit)
	}
	subSize := reportedWaitSizeReady(t, h, submittedLanded)
	landSize := reportedWaitSizeReady(t, h, landedID)
	if subSize.Code.Added+subSize.Code.Deleted != 10 || landSize.Code.Added+landSize.Code.Deleted != 240 {
		t.Fatalf("sizes submission=%+v landing=%+v, want 10 and 240 code lines", subSize, landSize)
	}

	boundaryLocal := boundaryAt.In(time.Local)
	finalDayStart := time.Date(boundaryLocal.Year(), boundaryLocal.Month(), boundaryLocal.Day()+30, 0, 0, 0, 0, time.Local)
	tFinal := finalDayStart.Add(-time.Second)
	reportedAdvanceTo(t, h, tFinal)

	wantA := reconcile.Quality{Required: 10, Missing: 2, Mismatched: 2, Corrected: 2}
	wantB := reconcile.Quality{Required: 2, Missing: 1, Mismatched: 0, Corrected: 1}
	all := reportedFetch(t, h.URL(), "")
	if !reflect.DeepEqual(all.Projects, []string{dataApp, dataWeb}) {
		t.Fatalf("projects = %v, want [%s %s]", all.Projects, dataApp, dataWeb)
	}
	if got := reportedStatFor(t, all, dataApp); got != wantA {
		t.Errorf("project A reported_content = %+v, want %+v", got, wantA)
	}
	if got := reportedStatFor(t, all, dataWeb); got != wantB {
		t.Errorf("project B reported_content = %+v, want %+v", got, wantB)
	}
	filtered := reportedFetch(t, h.URL(), dataApp)
	if !reflect.DeepEqual(filtered.Projects, []string{dataApp, dataWeb}) {
		t.Fatalf("filtered projects = %v, want both projects", filtered.Projects)
	}
	if len(filtered.Stats) != 1 || filtered.Stats[0].Project != dataApp {
		t.Fatalf("filtered stats = %+v, want only %s", filtered.Stats, dataApp)
	}
	if got := reportedStatFor(t, filtered, dataApp); got != wantA {
		t.Errorf("filtered project A reported_content = %+v, want %+v", got, wantA)
	}
	strict := dataGetDashboard(t, h.URL(), "")
	for _, stat := range strict.Stats {
		switch stat.Project {
		case dataApp:
			got := reconcile.Quality{
				Required: stat.ReportedContent.Required, Missing: stat.ReportedContent.Missing,
				Mismatched: stat.ReportedContent.Mismatched, Corrected: stat.ReportedContent.Corrected,
			}
			if got != wantA {
				t.Errorf("strict dashboard project A reported_content = %+v, want %+v", got, wantA)
			}
		case dataWeb:
			got := reconcile.Quality{
				Required: stat.ReportedContent.Required, Missing: stat.ReportedContent.Missing,
				Mismatched: stat.ReportedContent.Mismatched, Corrected: stat.ReportedContent.Corrected,
			}
			if got != wantB {
				t.Errorf("strict dashboard project B reported_content = %+v, want %+v", got, wantB)
			}
		}
	}

	dataAdvance(t, h, time.Second)
	if !h.Clock().Now().Equal(finalDayStart) {
		t.Fatalf("clock = %s, want local day start %s", h.Clock().Now(), finalDayStart)
	}
	afterBoundary := reportedFetch(t, h.URL(), "")
	if got := reportedStatFor(t, afterBoundary, dataApp); got != (reconcile.Quality{Required: 9, Missing: 1, Mismatched: 2, Corrected: 2}) {
		t.Errorf("project A after 30-day boundary = %+v, want required 9, missing 1, mismatched 2, corrected 2", got)
	}
	if got := reportedStatFor(t, afterBoundary, dataWeb); got != wantB {
		t.Errorf("project B after advance = %+v, want %+v", got, wantB)
	}

	h.Settle()
	if _, err := repo.Git(repo.Path(), "worktree", "remove", "--force", wt); err != nil {
		t.Fatalf("removing worktree %s: %v", wt, err)
	}
	if _, err := repo.Git(repo.Path(), "branch", "-D", branch); err != nil {
		t.Fatalf("deleting branch %s: %v", branch, err)
	}
}

// TestReportedContentZeroValues checks that reported_content is zero with all
// fields present while the ledger already holds events that would trigger
// findings, both without a content baseline and without content rules, and then
// counts those events against the rules and baseline once they are written.
func TestReportedContentZeroValues(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, reportedContentRules)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	archA := h.Session(dataApp, "arch-reported-zero-a")
	engA := h.Session(dataApp, "eng-reported-zero-a")
	archB := h.Session(dataWeb, "arch-reported-zero-b")

	// Startup records a zero baseline; remove it to exercise a missing baseline.
	if err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Exec("DELETE FROM reconcile_positions WHERE name = ? AND project_id = ?", "content", 0).Error
	}); err != nil {
		t.Fatalf("removing content baseline: %v", err)
	}
	unitA := dataCreateItem(t, archA, map[string]any{"kind": "unit", "title": "zero baseline unit a"})
	dataRecord(t, archA, "approved", []int64{unitA}, map[string]any{})
	unitB := dataCreateItem(t, archB, map[string]any{"kind": "unit", "title": "zero baseline unit b"})
	dataRecord(t, archB, "approved", []int64{unitB}, map[string]any{})
	h.Settle()
	withoutBaseline := reportedFetch(t, h.URL(), "")
	for _, project := range []string{dataApp, dataWeb} {
		if got := reportedStatFor(t, withoutBaseline, project); got != (reconcile.Quality{}) {
			t.Errorf("reported_content without baseline for %s = %+v, want zeros", project, got)
		}
	}

	h.Elapse(time.Minute)
	atBaseline := reportedFetch(t, h.URL(), "")
	for _, project := range []string{dataApp, dataWeb} {
		if got := reportedStatFor(t, atBaseline, project); got != (reconcile.Quality{}) {
			t.Errorf("reported_content at baseline for %s = %+v, want zeros", project, got)
		}
	}

	reportedWriteRules(t, rules, "")
	h.Elapse(time.Minute)
	dataRecord(t, archA, "returned", []int64{unitA}, map[string]any{
		"note":    "fix",
		"metrics": reportedMetrics("returned-items", 2),
	})
	dataRecord(t, engA, "submitted", []int64{unitA}, map[string]any{
		"note":    "reworked",
		"metrics": reportedMetrics("handled-items", 1),
	})
	h.Settle()
	withoutRules := reportedFetch(t, h.URL(), "")
	for _, project := range []string{dataApp, dataWeb} {
		if got := reportedStatFor(t, withoutRules, project); got != (reconcile.Quality{}) {
			t.Errorf("reported_content without content rules for %s = %+v, want zeros", project, got)
		}
	}

	reportedWriteRules(t, rules, reportedContentRules)
	h.Elapse(time.Minute)
	withRules := reportedFetch(t, h.URL(), "")
	wantA := reconcile.Quality{Required: 2, Missing: 1, Mismatched: 1}
	if got := reportedStatFor(t, withRules, dataApp); got != wantA {
		t.Errorf("reported_content after writing content rules for %s = %+v, want %+v", dataApp, got, wantA)
	}
	if got := reportedStatFor(t, withRules, dataWeb); got != (reconcile.Quality{}) {
		t.Errorf("reported_content after writing content rules for %s = %+v, want zeros", dataWeb, got)
	}
}

type reportedPageGroup struct {
	Heading string            `json:"heading"`
	Labels  []string          `json:"labels"`
	Values  map[string]string `json:"values"`
	Charts  int               `json:"charts"`
	Tiles   int               `json:"tiles"`
	InChart bool              `json:"inChart"`
}

func reportedPageGroupExpr(project string) string {
	return fmt.Sprintf(`(() => {
		const article = Array.from(document.querySelectorAll("#stats article.item.stats"))
			.find((node) => node.dataset.project === %s);
		if (!article) return null;
		const group = article.querySelector(".stat-group.reported-content");
		if (!group) return null;
		const heading = (group.querySelector("h4")?.textContent || "").trim();
		const labels = Array.from(group.querySelectorAll("dt")).map((node) => (node.textContent || "").trim());
		const values = {};
		for (const dd of group.querySelectorAll("dd.reported-content-value")) {
			values[dd.dataset.field] = (dd.textContent || "").trim();
		}
		const charts = group.querySelectorAll("svg, canvas, .stat-chart, .chart").length;
		const tiles = group.querySelectorAll("div.field.tile").length;
		const inChart = Boolean(group.closest(".stat-chart, .chart"));
		return { heading, labels, values, charts, tiles, inChart };
	})()`, pageJS(project))
}

func reportedMustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding %v: %v", value, err)
	}
	return string(raw)
}

func reportedPageWait(t *testing.T, ctx context.Context, timeout time.Duration, project string, want map[string]string) {
	t.Helper()
	wantLabels := []string{"Required", "Missing", "Mismatched", "Corrected"}
	expr := fmt.Sprintf(`(() => {
		const g = %s;
		if (g === null) return false;
		if (g.heading !== "Reported content") return false;
		const labels = %s;
		if (g.labels.length !== labels.length) return false;
		for (let i = 0; i < labels.length; i++) {
			if (g.labels[i] !== labels[i]) return false;
		}
		const want = %s;
		const keys = Object.keys(want);
		if (Object.keys(g.values).length !== keys.length) return false;
		for (const [key, value] of Object.entries(want)) {
			if (g.values[key] !== value) return false;
		}
		return g.charts === 0 && g.tiles === 4 && !g.inChart;
	})()`, reportedPageGroupExpr(project), reportedMustJSON(t, wantLabels), reportedMustJSON(t, want))
	pageWait(t, ctx, timeout, "reported content for "+project, expr)
}

func reportedPageRead(t *testing.T, ctx context.Context, project string) reportedPageGroup {
	t.Helper()
	value := pageEval[*reportedPageGroup](t, ctx, reportedPageGroupExpr(project))
	if value == nil {
		t.Fatalf("reported content group for %q not found", project)
	}
	return *value
}

// TestReportedContentPage covers REQ-dashboard-018 in a browser: the
// Statistics section shows Reported content with four labelled values and no
// chart, and refresh updates them when new data is recorded.
func TestReportedContentPage(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, reportedContentRules)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()
	h.Elapse(time.Minute)

	appArch := h.Session(dataApp, "arch-reported-page")
	appEng := h.Session(dataApp, "eng-reported-page")
	webArch := h.Session(dataWeb, "arch-reported-web")

	appUnit1 := dataCreateItem(t, appArch, map[string]any{"kind": "unit", "title": "page submitted unit"})
	appSubmitted := reportedRecord(t, appEng, "submitted", []int64{appUnit1}, map[string]any{
		"note":   "no commits",
		"reason": "initial reason",
	})
	appUnit2 := dataCreateItem(t, appArch, map[string]any{"kind": "unit", "title": "page return unit"})
	dataRecord(t, appArch, "returned", []int64{appUnit2}, map[string]any{
		"note":    "tests missing",
		"metrics": reportedMetrics("returned-items", 2),
	})
	dataRecord(t, appEng, "submitted", []int64{appUnit2}, map[string]any{
		"note":    "reworked",
		"reason":  "one fixed",
		"metrics": reportedMetrics("handled-items", 1),
	})
	appUnit3 := dataCreateItem(t, appArch, map[string]any{"kind": "unit", "title": "page approved unit"})
	dataRecord(t, appArch, "approved", []int64{appUnit3}, map[string]any{})

	webUnit1 := dataCreateItem(t, webArch, map[string]any{"kind": "unit", "title": "web approved unit"})
	dataRecord(t, webArch, "approved", []int64{webUnit1}, map[string]any{})
	h.Settle()
	apiDashboard := dataGetDashboard(t, h.URL(), dataApp)
	if len(apiDashboard.Stats) != 1 || len(apiDashboard.Stats[0].Outcomes.Trend) != 30 {
		t.Fatalf("dashboard statistics for %s = %+v, want one 30-day trend", dataApp, apiDashboard.Stats)
	}
	trend := apiDashboard.Stats[0].Outcomes.Trend
	wantWindow := fmt.Sprintf("Window: %s to %s (last 30 local calendar days)",
		trend[0].Date, trend[len(trend)-1].Date)

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	reportedPageWait(t, ctx, 10*time.Second, dataApp, map[string]string{
		"required": "4", "missing": "1", "mismatched": "1", "corrected": "0",
	})
	reportedPageWait(t, ctx, 10*time.Second, dataWeb, map[string]string{
		"required": "1", "missing": "1", "mismatched": "0", "corrected": "0",
	})
	for _, project := range []string{dataApp, dataWeb} {
		selector := fmt.Sprintf(`#stats article.item.stats[data-project=%s] .stats-window`, pageJS(project))
		if got := strings.TrimSpace(pageText(t, ctx, selector)); got != wantWindow {
			t.Errorf("reported content window for %s = %q, want %q", project, got, wantWindow)
		}
	}
	appGroup := reportedPageRead(t, ctx, dataApp)
	if appGroup.Charts != 0 || appGroup.Tiles != 4 || appGroup.InChart {
		t.Errorf("reported content group = %+v, want four tiles and no chart", appGroup)
	}
	if !slices.Equal(appGroup.Labels, []string{"Required", "Missing", "Mismatched", "Corrected"}) {
		t.Errorf("reported content labels = %v", appGroup.Labels)
	}
	if !reflect.DeepEqual(appGroup.Values, map[string]string{
		"required": "4", "missing": "1", "mismatched": "1", "corrected": "0",
	}) {
		t.Errorf("reported content values = %v", appGroup.Values)
	}

	reportedCorrect(t, appEng, appSubmitted, map[string]any{"reason": "first corrected reason"})
	reportedCorrect(t, appEng, appSubmitted, map[string]any{"reason": "final corrected reason"})
	appUnit4 := dataCreateItem(t, appArch, map[string]any{"kind": "unit", "title": "page second approved unit"})
	dataRecord(t, appArch, "approved", []int64{appUnit4}, map[string]any{})
	h.Settle()

	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advancing page timers: %v", err)
	}
	reportedPageWait(t, ctx, 10*time.Second, dataApp, map[string]string{
		"required": "5", "missing": "2", "mismatched": "1", "corrected": "2",
	})
	reportedPageWait(t, ctx, 10*time.Second, dataWeb, map[string]string{
		"required": "1", "missing": "1", "mismatched": "0", "corrected": "0",
	})
	updated := reportedPageRead(t, ctx, dataApp)
	if updated.Charts != 0 || updated.Tiles != 4 || updated.InChart {
		t.Errorf("reported content group after refresh = %+v, want four tiles and no chart", updated)
	}
	if !slices.Equal(updated.Labels, []string{"Required", "Missing", "Mismatched", "Corrected"}) {
		t.Errorf("reported content labels after refresh = %v", updated.Labels)
	}
	if !reflect.DeepEqual(updated.Values, map[string]string{
		"required": "5", "missing": "2", "mismatched": "1", "corrected": "2",
	}) {
		t.Errorf("reported content values after refresh = %v", updated.Values)
	}
}
