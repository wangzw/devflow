package content

import (
	"fmt"
	"strings"
	"testing"
)

const recipientsRules = `  - {event: approved, require: [reason], tell: [owner, assignee]}
`

// TestContentRecipients covers REQ-reconcile-051: after the assignee changes,
// reconcile.list and anomaly notices reach the new assignee, the other role
// named by the rule, and the session that recorded the event.
func TestContentRecipients(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, recipientsRules)
	h := startHarness(t, path)
	const project = "content/recipients"
	h.Register(project)
	h.Settle()
	arch := h.Session(project, "arch-recipients")
	eng1 := h.Session(project, "eng-recipients-1")
	eng2 := h.Session(project, "eng-recipients-2")
	establishBaseline(t, h, defaultStep)

	unit := createUnit(t, arch, "recipient unit", true)
	recordEvent(t, arch, "dispatched", unit, map[string]any{"assignee": "eng-recipients-1"})
	first := recordEvent(t, eng1, "approved", unit, map[string]any{})
	h.Elapse(defaultStep)
	list := contentAnomalies(t, h, arch, project)
	if len(list) != 1 || !strings.Contains(list[0].Text, fmt.Sprintf("approved event %d is missing reason", first)) {
		t.Fatalf("content anomalies = %+v, want approved event %d missing reason", list, first)
	}
	requireRecipients(t, list[0].Recipients, []string{"arch-recipients", "eng-recipients-1"})
	firstNotice := anomalyNotice(t, h, arch, list[0].ID)
	requireRecipients(t, firstNotice.Recipients, []string{"arch-recipients", "eng-recipients-1"})

	recordEvent(t, arch, "dispatched", unit, map[string]any{"assignee": "eng-recipients-2"})
	h.Elapse(defaultStep)
	list = contentAnomalies(t, h, arch, project)
	if len(list) != 1 || list[0].ID != firstNotice.Anomalies[0] {
		t.Fatalf("content anomalies after assignee change = %+v, want existing anomaly", list)
	}
	requireRecipients(t, list[0].Recipients, []string{"arch-recipients", "eng-recipients-1", "eng-recipients-2"})

	secondUnit := createUnit(t, arch, "second recipient unit", true)
	recordEvent(t, arch, "dispatched", secondUnit, map[string]any{"assignee": "eng-recipients-2"})
	second := recordEvent(t, eng1, "approved", secondUnit, map[string]any{})
	h.Elapse(defaultStep)
	list = contentAnomalies(t, h, arch, project)
	if len(list) != 2 {
		t.Fatalf("content anomalies after second approval = %+v, want two", list)
	}
	var secondAnomalyID int64
	for _, anomaly := range list {
		if strings.Contains(anomaly.Text, fmt.Sprintf("approved event %d is missing reason", second)) {
			secondAnomalyID = anomaly.ID
		}
		requireRecipients(t, anomaly.Recipients, []string{"arch-recipients", "eng-recipients-1", "eng-recipients-2"})
	}
	if secondAnomalyID == 0 {
		t.Fatalf("content anomalies = %+v, want approved event %d anomaly", list, second)
	}
	notice := anomalyNotice(t, h, eng2, secondAnomalyID)
	requireRecipients(t, notice.Recipients, []string{"arch-recipients", "eng-recipients-1", "eng-recipients-2"})
}
