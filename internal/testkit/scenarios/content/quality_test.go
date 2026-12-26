package content

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/reconcile"
)

const qualityRules = `  - {event: submitted, require: [reason, base], tell: [assignee]}
  - {event: approved, require: [reason], tell: [owner]}
`

type dashboardQualityStats struct {
	Project         string `json:"project"`
	ReportedContent struct {
		Required   *int `json:"required"`
		Missing    *int `json:"missing"`
		Mismatched *int `json:"mismatched"`
		Corrected  *int `json:"corrected"`
	} `json:"reported_content"`
}

func fetchDashboardQuality(t *testing.T, baseURL, project string) dashboardQualityStats {
	t.Helper()
	target := baseURL + "/api/v1/dashboard?project=" + url.QueryEscape(project)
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
		Stats []dashboardQualityStats `json:"stats"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding %s: %v", target, err)
	}
	if len(out.Stats) != 1 || out.Stats[0].Project != project {
		t.Fatalf("stats = %+v, want only %q", out.Stats, project)
	}
	stats := out.Stats[0]
	if stats.ReportedContent.Required == nil || stats.ReportedContent.Missing == nil ||
		stats.ReportedContent.Mismatched == nil || stats.ReportedContent.Corrected == nil {
		t.Fatalf("reported_content = %+v, want all four fields", stats.ReportedContent)
	}
	return stats
}

func qualityValues(t *testing.T, stats dashboardQualityStats) reconcile.Quality {
	t.Helper()
	return reconcile.Quality{
		Required:   *stats.ReportedContent.Required,
		Missing:    *stats.ReportedContent.Missing,
		Mismatched: *stats.ReportedContent.Mismatched,
		Corrected:  *stats.ReportedContent.Corrected,
	}
}

// TestContentQuality checks ContentQuality on a controlled flow with missing,
// mismatched, corrected and dismissed findings and an event 31 days old, and
// checks that the Dashboard reports the same values.
func TestContentQuality(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, qualityRules)
	h := startHarness(t, path)
	const project = "content/quality"
	h.Register(project)
	h.Settle()
	arch := h.Session(project, "arch-quality")
	eng := h.Session(project, "eng-quality")
	establishBaseline(t, h, defaultStep)

	oldUnit := createUnit(t, arch, "old quality unit", true)
	recordEvent(t, arch, "approved", oldUnit, map[string]any{})
	oldAt := h.Clock().Now()
	h.Settle()
	h.Clock().Advance(31 * 24 * time.Hour)
	h.Settle()

	newAt := h.Clock().Now()
	unit1 := createUnit(t, arch, "submitted quality unit", true)
	submitted1 := recordEvent(t, eng, "submitted", unit1, map[string]any{
		"note":   "no commits",
		"reason": "initial reason",
	})
	unit2 := createUnit(t, arch, "returned quality unit", true)
	recordEvent(t, arch, "returned", unit2, map[string]any{
		"note":    "tests missing",
		"metrics": recordMetrics("returned-items", 2),
	})
	recordEvent(t, eng, "submitted", unit2, map[string]any{
		"note":    "reworked",
		"reason":  "one of two fixed",
		"metrics": recordMetrics("handled-items", 1),
	})
	unit3 := createUnit(t, arch, "dismissed quality unit", true)
	dismissedApproval := recordEvent(t, arch, "approved", unit3, map[string]any{})
	h.Elapse(defaultStep)

	list := contentAnomalies(t, h, arch, project)
	var dismissedID int64
	for _, anomaly := range list {
		if anomaly.Item == strconv.FormatInt(unit3, 10) &&
			strings.Contains(anomaly.Text, "approved event "+strconv.FormatInt(dismissedApproval, 10)+" is missing reason") {
			dismissedID = anomaly.ID
		}
	}
	if dismissedID == 0 {
		t.Fatalf("content anomalies = %+v, want dismissed approved event %d", list, dismissedApproval)
	}
	dismissAnomaly(t, arch, dismissedID, "the author will correct it")

	correctEvent(t, eng, submitted1, map[string]any{"why": "first wording", "reason": "first corrected reason"})
	correctEvent(t, eng, submitted1, map[string]any{"why": "second wording", "reason": "final corrected reason"})
	h.Elapse(defaultStep)

	wantWindow := reconcile.Quality{Required: 4, Missing: 1, Mismatched: 1, Corrected: 2}
	gotWindow := qualitySince(t, h, project, newAt)
	if gotWindow != wantWindow {
		t.Errorf("quality since new events = %+v, want %+v", gotWindow, wantWindow)
	}
	wantOld := reconcile.Quality{Required: 5, Missing: 2, Mismatched: 1, Corrected: 2}
	gotOld := qualitySince(t, h, project, oldAt)
	if gotOld != wantOld {
		t.Errorf("quality including old event = %+v, want %+v", gotOld, wantOld)
	}
	if list := contentAnomalies(t, h, arch, project); len(list) != 2 {
		t.Fatalf("content anomalies = %+v, want old and dismissed anomalies", list)
	}

	now := h.Clock().Now()
	dashboard := fetchDashboardQuality(t, h.URL(), project)
	if got := qualityValues(t, dashboard); got != wantWindow {
		t.Errorf("dashboard reported_content = %+v, want %+v", got, wantWindow)
	}
	if got := qualitySince(t, h, project, now.Add(-30*24*time.Hour)); got != wantWindow {
		t.Errorf("quality in 30-day window = %+v, want %+v", got, wantWindow)
	}
}
