package content

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const baselineContentRules = `  - {event: created, kind: unit, require: [reason], tell: [owner]}
  - {event: submitted, require: [reason, base], tell: [assignee]}
`

// TestContentUpgradeBaseline covers REQ-reconcile-050: the first check with
// content rules records one baseline across projects, older events stay out of
// checks and quality, and removing, re-adding and restarting keep the baseline.
func TestContentUpgradeBaseline(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, "")
	h := startHarness(t, path)
	const projectA = "content/upgrade-a"
	const projectB = "content/upgrade-b"
	h.Register(projectA)
	h.Register(projectB)
	h.Settle()

	archA := h.Session(projectA, "arch-upgrade-a")
	engA := h.Session(projectA, "eng-upgrade-a")
	archB := h.Session(projectB, "arch-upgrade-b")
	engB := h.Session(projectB, "eng-upgrade-b")

	oldA := createUnit(t, archA, "old unit A", false)
	oldSubA := recordEvent(t, engA, "submitted", oldA, map[string]any{"note": "old submission"})
	oldB := createUnit(t, archB, "old unit B", false)
	oldSubB := recordEvent(t, engB, "submitted", oldB, map[string]any{"note": "old submission"})
	h.Settle()

	if _, ok := contentBaseline(t, h); ok {
		t.Fatal("content baseline exists before content rules are present")
	}
	oldMax := maxEventID(t, h)
	if oldMax <= 0 {
		t.Fatalf("max event ID = %d, want positive", oldMax)
	}

	writeRulesFile(t, path, baselineContentRules)
	h.Elapse(defaultStep)

	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("content baseline = %d (present %v), want %d", got, ok, oldMax)
	}
	if list := contentAnomalies(t, h, archA, projectA); len(list) != 0 {
		t.Fatalf("project A content anomalies after upgrade = %+v, want none", list)
	}
	if list := contentAnomalies(t, h, archB, projectB); len(list) != 0 {
		t.Fatalf("project B content anomalies after upgrade = %+v, want none", list)
	}
	for _, project := range []string{projectA, projectB} {
		if got := qualitySince(t, h, project, time.Time{}); got != (reconcile.Quality{}) {
			t.Errorf("quality for %s after upgrade = %+v, want zeros", project, got)
		}
	}

	freshB := createUnit(t, archB, "fresh unit B", true)
	freshSubB := recordEvent(t, engB, "submitted", freshB, map[string]any{"note": "new submission"})
	h.Elapse(defaultStep)
	listB := contentAnomalies(t, h, archB, projectB)
	if len(listB) != 1 {
		t.Fatalf("project B content anomalies after new event = %+v, want one", listB)
	}
	if want := fmt.Sprintf("submitted event %d", freshSubB); !strings.Contains(listB[0].Text, want) {
		t.Errorf("project B anomaly text = %q, want %q", listB[0].Text, want)
	}
	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("content baseline after new event = %d (present %v), want %d", got, ok, oldMax)
	}
	if list := contentAnomalies(t, h, archA, projectA); len(list) != 0 {
		t.Fatalf("project A content anomalies = %+v, want none", list)
	}
	if got := qualitySince(t, h, projectB, time.Time{}); got != (reconcile.Quality{Required: 2, Missing: 1}) {
		t.Errorf("project B quality after new event = %+v, want required 2, missing 1", got)
	}

	writeRulesFile(t, path, "")
	h.Elapse(defaultStep)
	if list := contentAnomalies(t, h, archB, projectB); len(list) != 0 {
		t.Fatalf("project B content anomalies after removing content = %+v, want none", list)
	}
	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("content baseline after removing content = %d (present %v), want %d", got, ok, oldMax)
	}

	writeRulesFile(t, path, baselineContentRules)
	h.Elapse(defaultStep)
	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("content baseline after re-adding content = %d (present %v), want %d", got, ok, oldMax)
	}
	freshA := createUnit(t, archA, "fresh unit A", true)
	freshSubA := recordEvent(t, engA, "submitted", freshA, map[string]any{"note": "new submission"})
	h.Elapse(defaultStep)

	assertOldExcluded := func(label string, list []scene.Anomaly) {
		t.Helper()
		for _, anomaly := range list {
			if anomaly.Item == strconv.FormatInt(oldA, 10) || anomaly.Item == strconv.FormatInt(oldB, 10) {
				t.Errorf("%s: old item anomaly appeared: %+v", label, anomaly)
			}
			for _, oldSub := range []int64{oldSubA, oldSubB} {
				if strings.Contains(anomaly.Text, fmt.Sprintf("submitted event %d", oldSub)) {
					t.Errorf("%s: old submission anomaly appeared: %+v", label, anomaly)
				}
			}
		}
	}

	aList := contentAnomalies(t, h, archA, projectA)
	if len(aList) != 1 {
		t.Fatalf("project A content anomalies after re-adding = %+v, want one", aList)
	}
	if want := fmt.Sprintf("submitted event %d", freshSubA); !strings.Contains(aList[0].Text, want) {
		t.Errorf("project A anomaly text = %q, want %q", aList[0].Text, want)
	}
	assertOldExcluded("after re-adding content (A)", aList)
	bList := contentAnomalies(t, h, archB, projectB)
	if len(bList) != 1 {
		t.Fatalf("project B content anomalies after re-adding = %+v, want one", bList)
	}
	if want := fmt.Sprintf("submitted event %d", freshSubB); !strings.Contains(bList[0].Text, want) {
		t.Errorf("project B anomaly text = %q, want %q", bList[0].Text, want)
	}
	assertOldExcluded("after re-adding content (B)", bList)

	h.Restart()
	h.Settle()
	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("content baseline after restart = %d (present %v), want %d", got, ok, oldMax)
	}
	afterRestart := createUnit(t, archA, "after restart unit", true)
	afterRestartSub := recordEvent(t, engA, "submitted", afterRestart, map[string]any{"note": "restart submission"})
	h.Elapse(defaultStep)
	aList = contentAnomalies(t, h, archA, projectA)
	if len(aList) != 2 {
		t.Fatalf("project A content anomalies after restart = %+v, want two", aList)
	}
	found := false
	for _, anomaly := range aList {
		if strings.Contains(anomaly.Text, fmt.Sprintf("submitted event %d", afterRestartSub)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("project A anomalies after restart = %+v, want submitted event %d", aList, afterRestartSub)
	}
	assertOldExcluded("after restart", aList)
	if got, ok := contentBaseline(t, h); !ok || got != oldMax {
		t.Fatalf("final content baseline = %d (present %v), want %d", got, ok, oldMax)
	}
}
