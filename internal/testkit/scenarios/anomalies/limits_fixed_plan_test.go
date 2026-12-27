package anomalies

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func startFixedLimitsPlanHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	h := newStartedHarness(t, longPollConfig(10*time.Minute), testkit.WithRules(relaxedDispatchRulesFile(t)))
	h.Settle()
	return h
}

type limitsPlanShowOutput struct {
	Item struct {
		ID int64 `json:"id"`
	} `json:"item"`
	Children []struct {
		ID int64 `json:"id"`
	} `json:"children"`
	Events []struct {
		ID      int64              `json:"id"`
		Event   string             `json:"event"`
		Metrics map[string]float64 `json:"metrics"`
	} `json:"events"`
}

func limitsPlanShow(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, item string) limitsPlanShowOutput {
	t.Helper()
	var out limitsPlanShowOutput
	callRaw(t, s, "ledger.show", map[string]any{"project": project, "item": item}, false, &out)
	return out
}

func limitsPlanFindEvent(t *testing.T, show limitsPlanShowOutput, event, metric string, value float64) int64 {
	t.Helper()
	var found int64
	for _, e := range show.Events {
		if e.Event != event {
			continue
		}
		if metric != "" {
			got, ok := e.Metrics[metric]
			if !ok || got != value {
				continue
			}
		}
		found = e.ID
	}
	if found == 0 {
		t.Fatalf("ledger.show events %+v have no %s event with %s=%v", show.Events, event, metric, value)
	}
	return found
}

func limitsPlanCount(t *testing.T, show limitsPlanShowOutput, want int) {
	t.Helper()
	if len(show.Children) != want {
		t.Fatalf("unit %d has %d children, want %d", show.Item.ID, len(show.Children), want)
	}
}

func limitsPlanCreateItems(t *testing.T, h *testkit.Harness, project string, s *testkit.FakeSession, unit string, first, count int) []string {
	t.Helper()
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		ids = append(ids, createLedgerItem(t, h, project, s, map[string]any{
			"kind":   "work-item",
			"title":  fmt.Sprintf("Work item %d", first+i),
			"parent": unit,
		}))
	}
	return ids
}

func limitsPlanMetrics(items int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": 0},
		{"name": "plan-files", "value": 0},
		{"name": "plan-review-lines", "value": 0},
	}
}

func limitsPlanReplan(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, unit string, items int, note string) int64 {
	t.Helper()
	out := recordLedgerEvent(t, h, s, unit, map[string]any{
		"event":   "replanned",
		"note":    note,
		"reason":  note,
		"metrics": limitsPlanMetrics(items),
	})
	if len(out.Records) != 1 || out.Records[0].EventID <= 0 {
		t.Fatalf("ledger.record replanned returned %+v, want one event", out)
	}
	return out.Records[0].EventID
}

func limitsPlanOverLimits(list []scene.Anomaly, item string) []scene.Anomaly {
	out := make([]scene.Anomaly, 0, 1)
	for _, a := range list {
		if a.Kind == "over-limit" && a.Item == item {
			out = append(out, a)
		}
	}
	return out
}

func limitsPlanCode(lines int) string {
	return strings.Repeat("value := 1\n", lines)
}

func limitsPlanUnitDesc(project string, issue int, _, title string) string {
	return fmt.Sprintf("Unit %s#%d (%s)", project, issue, title)
}

func limitsPlanWorkItemText(project string, issue int, unit, title string, count int, source string, eventID int64) string {
	return fmt.Sprintf("%s: plan has %d work items; limit 7 (%s, event %d)",
		limitsPlanUnitDesc(project, issue, unit, title), count, source, eventID)
}

func limitsPlanSubmittedText(project string, issue int, unit, title string, lines int, eventID int64) string {
	return fmt.Sprintf("%s: submission changed %d lines of code; limit 3000 (submitted, event %d)",
		limitsPlanUnitDesc(project, issue, unit, title), lines, eventID)
}

// TestFixedLimitsPlanChanges checks that a dismissed work-item limit stays dismissed
// after plan growth and a later submission, and that plan count changes update
// text, disappear below the limit, and raise a new row when crossing again.
func TestFixedLimitsPlanChanges(t *testing.T) {
	t.Run("dismissed work-item limit stays dismissed after plan growth and submission", func(t *testing.T) {
		h := startFixedLimitsPlanHarness(t)
		const p = "limits202/app"
		const title = "Large CSV plan"
		const ownerName, assigneeName = "architect-202", "engineer-202"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
		ownerMail := newMailbox(owner)

		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             title,
			PlanDeclaredItems: 10,
		})
		_ = limitsPlanCreateItems(t, h, p, owner, u.ID, 1, 10)
		u.To(ledger.EventDispatched)
		show := limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 10)
		dispatchID := limitsPlanFindEvent(t, show, "dispatched", "plan-declared-items", 10)

		h.Elapse(5 * time.Minute)
		overs := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after dispatch = %+v, want one", overs)
		}
		first := overs[0]
		if want := limitsPlanWorkItemText(p, u.Issue, u.ID, title, 10, "dispatched", dispatchID); first.Text != want {
			t.Fatalf("dispatch over-limit text = %q, want %q", first.Text, want)
		}
		requireRecipients(t, first.Recipients, ownerName)
		notes := ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, first.ID) {
			t.Fatalf("owner anomaly notices after dispatch = %+v, want one with %d", notes, first.ID)
		}
		requireRecipients(t, notes[0].Recipients, ownerName)

		var dismissed dismissOutput
		callRaw(t, owner, "reconcile.dismiss", map[string]any{
			"ids":    []int64{first.ID},
			"reason": "ten work items are needed for the shared format",
		}, true, &dismissed)
		if len(dismissed.Dismissed) != 1 || dismissed.Dismissed[0] != first.ID || len(dismissed.Gone) != 0 {
			t.Fatalf("dismiss response = %+v, want dismissed [%d]", dismissed, first.ID)
		}
		if got := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies after dismiss = %+v, want none", got)
		}

		_ = limitsPlanCreateItems(t, h, p, owner, u.ID, 11, 2)
		replanID := limitsPlanReplan(t, h, owner, u.ID, 12, "plan now has twelve work items")
		show = limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 12)
		if got := limitsPlanFindEvent(t, show, "replanned", "plan-declared-items", 12); got != replanID {
			t.Fatalf("replanned event ID = %d, want %d", got, replanID)
		}
		h.Elapse(5 * time.Minute)
		if got := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies after replanning beyond the dismissed limit = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail)

		finishUnitWorkItems(t, h, assignee, p, u.ID, ledger.EventCompleted)
		u.To(ledger.EventStarted)
		repo := h.Repo(p)
		if commit := repo.Commit(repo.Path(), map[string]string{"feature.go": limitsPlanCode(3500)}); commit == "" {
			t.Fatalf("creating the 3500-line code commit returned no commit")
		}
		u.To(ledger.EventSubmitted)
		show = limitsPlanShow(t, h, owner, p, u.ID)
		submitID := limitsPlanFindEvent(t, show, "submitted", "", 0)

		h.Elapse(5 * time.Minute)
		overs = limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after submission = %+v, want one", overs)
		}
		submitted := overs[0]
		if submitted.ID == first.ID {
			t.Fatalf("submitted over-limit reused dismissed work-item anomaly ID %d", first.ID)
		}
		if want := limitsPlanSubmittedText(p, u.Issue, u.ID, title, 3500, submitID); submitted.Text != want {
			t.Fatalf("submitted over-limit text = %q, want %q", submitted.Text, want)
		}
		requireRecipients(t, submitted.Recipients, ownerName)
		notes = ownerMail.anomalies(t, h)
		if len(notes) != 2 {
			t.Fatalf("owner anomaly notices after submission = %+v, want submitted over-limit and size-drift", notes)
		}
		sawSubmitted := false
		for _, note := range notes {
			if containsID(note.Anomalies, first.ID) {
				t.Fatalf("owner anomaly notices after submission = %+v, want no notice for dismissed %d", notes, first.ID)
			}
			if containsID(note.Anomalies, submitted.ID) {
				sawSubmitted = true
			}
			requireRecipients(t, note.Recipients, ownerName)
		}
		if !sawSubmitted {
			t.Fatalf("owner anomaly notices after submission = %+v, want one with %d", notes, submitted.ID)
		}

		h.Elapse(5 * time.Minute)
		after := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(after) != 1 || after[0].ID != submitted.ID || after[0].Text != submitted.Text {
			t.Fatalf("over-limit anomalies on the next check = %+v, want unchanged %+v", after, submitted)
		}
		requireNoAnomalyNotices(t, h, ownerMail)
	})

	t.Run("changed count updates text, returning below limit removes and crossing again raises", func(t *testing.T) {
		h := startFixedLimitsPlanHarness(t)
		const p = "limits203/app"
		const title = "Changing plan size"
		const ownerName, assigneeName = "architect-203", "engineer-203"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
		ownerMail := newMailbox(owner)

		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             title,
			PlanDeclaredItems: 9,
		})
		items := limitsPlanCreateItems(t, h, p, owner, u.ID, 1, 9)
		u.To(ledger.EventDispatched)
		show := limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 9)
		dispatchID := limitsPlanFindEvent(t, show, "dispatched", "plan-declared-items", 9)

		h.Elapse(5 * time.Minute)
		overs := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after dispatch = %+v, want one", overs)
		}
		first := overs[0]
		if want := limitsPlanWorkItemText(p, u.Issue, u.ID, title, 9, "dispatched", dispatchID); first.Text != want {
			t.Fatalf("dispatch over-limit text = %q, want %q", first.Text, want)
		}
		requireRecipients(t, first.Recipients, ownerName)
		notes := ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, first.ID) {
			t.Fatalf("owner anomaly notices after dispatch = %+v, want one with %d", notes, first.ID)
		}

		_ = limitsPlanCreateItems(t, h, p, owner, u.ID, 10, 2)
		replan11 := limitsPlanReplan(t, h, owner, u.ID, 11, "plan now has eleven work items")
		show = limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 11)
		if got := limitsPlanFindEvent(t, show, "replanned", "plan-declared-items", 11); got != replan11 {
			t.Fatalf("first replanned event ID = %d, want %d", got, replan11)
		}
		h.Elapse(5 * time.Minute)
		overs = limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 || overs[0].ID != first.ID {
			t.Fatalf("over-limit anomalies after replanning to 11 = %+v, want same anomaly %d", overs, first.ID)
		}
		if want := limitsPlanWorkItemText(p, u.Issue, u.ID, title, 11, "replanned", replan11); overs[0].Text != want {
			t.Fatalf("replanned to 11 over-limit text = %q, want %q", overs[0].Text, want)
		}
		if !overs[0].Since.Equal(first.Since) {
			t.Fatalf("replanned over-limit since = %s, want unchanged %s", overs[0].Since, first.Since)
		}
		requireRecipients(t, overs[0].Recipients, ownerName)
		requireNoAnomalyNotices(t, h, ownerMail)

		splitUnit := createLedgerItemWithReason(t, h, p, owner, map[string]any{
			"kind":  "unit",
			"title": "Split-out unit",
		})
		for _, id := range items[:5] {
			callRaw(t, owner, "ledger.update", map[string]any{"item": id, "parent": splitUnit}, true, nil)
		}
		replan6 := limitsPlanReplan(t, h, owner, u.ID, 6, "moved five work items to a new unit")
		show = limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 6)
		if got := limitsPlanFindEvent(t, show, "replanned", "plan-declared-items", 6); got != replan6 {
			t.Fatalf("second replanned event ID = %d, want %d", got, replan6)
		}
		h.Elapse(5 * time.Minute)
		if got := limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies after replanning to 6 = %+v, want none", got)
		}
		if got := limitsPlanOverLimits(listAnomalies(t, owner, p), splitUnit); len(got) != 0 {
			t.Fatalf("over-limit anomalies for the split-out unit = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail)

		_ = limitsPlanCreateItems(t, h, p, owner, u.ID, 12, 2)
		replan8 := limitsPlanReplan(t, h, owner, u.ID, 8, "plan now has eight work items")
		show = limitsPlanShow(t, h, owner, p, u.ID)
		limitsPlanCount(t, show, 8)
		if got := limitsPlanFindEvent(t, show, "replanned", "plan-declared-items", 8); got != replan8 {
			t.Fatalf("third replanned event ID = %d, want %d", got, replan8)
		}
		h.Elapse(5 * time.Minute)
		overs = limitsPlanOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after replanning to 8 = %+v, want one", overs)
		}
		second := overs[0]
		if second.ID == first.ID {
			t.Fatalf("over-limit after returning below the limit reused anomaly ID %d", first.ID)
		}
		if want := limitsPlanWorkItemText(p, u.Issue, u.ID, title, 8, "replanned", replan8); second.Text != want {
			t.Fatalf("replanned to 8 over-limit text = %q, want %q", second.Text, want)
		}
		requireRecipients(t, second.Recipients, ownerName)
		notes = ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, second.ID) || containsID(notes[0].Anomalies, first.ID) {
			t.Fatalf("owner anomaly notices after replanning to 8 = %+v, want one with %d only", notes, second.ID)
		}
		requireRecipients(t, notes[0].Recipients, ownerName)
	})
}
