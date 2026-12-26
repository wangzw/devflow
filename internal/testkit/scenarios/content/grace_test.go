package content

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestContentGrace covers REQ-reconcile-004 for content-incorrect: a finding
// stays unraised inside the grace time and is raised once the grace time has
// passed, while one corrected inside the grace time never appears.
func TestContentGrace(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, recipientsRules)
	h := startHarnessWithGrace(t, path, 2*time.Minute, defaultStep)
	const project = "content/grace"
	h.Register(project)
	h.Settle()
	arch := h.Session(project, "arch-grace")
	establishBaseline(t, h, defaultStep)

	unit := createUnit(t, arch, "grace unit", true)
	approved := recordEvent(t, arch, "approved", unit, map[string]any{})
	correctedUnit := createUnit(t, arch, "grace corrected unit", true)
	corrected := recordEvent(t, arch, "approved", correctedUnit, map[string]any{})

	h.Elapse(defaultStep)
	if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
		t.Fatalf("content anomalies after first watch = %+v, want none inside grace", got)
	}
	correctEvent(t, arch, corrected, map[string]any{"reason": "filled in time"})
	h.Elapse(defaultStep)
	if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
		t.Fatalf("content anomalies before grace elapsed = %+v, want none", got)
	}
	h.Elapse(defaultStep)

	list := contentAnomalies(t, h, arch, project)
	if len(list) != 1 {
		t.Fatalf("content anomalies after grace elapsed = %+v, want one", list)
	}
	want := "approved event " + strconv.FormatInt(approved, 10) + " is missing reason"
	if !strings.Contains(list[0].Text, want) {
		t.Errorf("anomaly text = %q, want %q", list[0].Text, want)
	}
	if list[0].Item != strconv.FormatInt(unit, 10) {
		t.Errorf("anomaly item = %q, want unit %d", list[0].Item, unit)
	}
	for _, anomaly := range list {
		if strings.Contains(anomaly.Text, "approved event "+strconv.FormatInt(corrected, 10)) {
			t.Errorf("corrected finding appeared: %+v", anomaly)
		}
	}
}
