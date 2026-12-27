package anomalies

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func projectSessions(t *testing.T, h *testkit.Harness, project, owner, assignee string) (*testkit.FakeSession, *testkit.FakeSession) {
	t.Helper()
	h.Register(project)
	o := sessionFor(h, project, owner)
	var a *testkit.FakeSession
	if assignee != "" {
		a = sessionFor(h, project, assignee)
	}
	return o, a
}

func openIssue(t *testing.T, h *testkit.Harness, project string, number int, title string) {
	t.Helper()
	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    number,
		Title:     title,
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
}

func startCopiedRulesHarness(t *testing.T) (*testkit.Harness, string) {
	t.Helper()
	rulesPath := copyRulesFile(t)
	return newStartedHarness(t, longPollConfig(10*time.Minute), testkit.WithRules(rulesPath)), rulesPath
}

// TestRequirementsSharedHarness covers one representative for each required
// requirement, and the fixed L1 case "a unit waits for a work item to complete
// before starting while the work item never records completion and its unit
// lands" (REQ-notice-011, REQ-reconcile-002, 004, 016, 017, 018,
// 031, 032, 033, 035, 040). Each subtest starts its own Harness on the same
// opening so accumulated projects do not make every later check walk them.
func TestRequirementsSharedHarness(t *testing.T) {
	t.Run("REQ-reconcile-002 scheduled check interval", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req002/app"
		owner, _ := projectSessions(t, h, p, "architect-002", "engineer-002")
		_, _ = scene.Task(t, h, p, owner, "Owner task 002")
		openIssue(t, h, p, 500, "Unrecorded 002")
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies on first check = %+v, want none in grace", got)
		}
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 || got[0].Kind != "issue-unrecorded" {
			t.Fatalf("anomalies after grace = %+v, want one issue-unrecorded", got)
		}
		if !strings.Contains(got[0].Text, "500") {
			t.Fatalf("issue-unrecorded text = %q, want issue 500", got[0].Text)
		}
	})

	t.Run("REQ-reconcile-004 registered within grace", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req004/app"
		owner, _ := projectSessions(t, h, p, "architect-004", "engineer-004")
		_, _ = scene.Task(t, h, p, owner, "Owner task 004")
		openIssue(t, h, p, 501, "Issue 501")
		openIssue(t, h, p, 502, "Issue 502")
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies while both issues watch = %+v, want none", got)
		}
		createLedgerItemWithReason(t, h, p, owner, map[string]any{
			"kind":  "unit",
			"title": "Registered within grace",
			"issue": 501,
		})
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 || got[0].Kind != "issue-unrecorded" {
			t.Fatalf("anomalies after grace = %+v, want only issue-unrecorded for 502", got)
		}
		if !strings.Contains(got[0].Text, "502") || strings.Contains(got[0].Text, "501") {
			t.Fatalf("issue-unrecorded text = %q, want only issue 502", got[0].Text)
		}
	})

	t.Run("REQ-reconcile-031 notify once", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req031/app"
		owner, _ := projectSessions(t, h, p, "architect-031", "engineer-031")
		mail := newMailbox(owner)
		_, _ = scene.Task(t, h, p, owner, "Owner task 031")
		openIssue(t, h, p, 503, "Untouched issue")
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 {
			t.Fatalf("anomalies = %+v, want one", got)
		}
		id := got[0].ID
		since := got[0].Since
		notes := mail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, id) {
			t.Fatalf("notices = %+v, want one with anomaly %d", notes, id)
		}
		for i := 0; i < 2; i++ {
			advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		}
		after := listAnomalies(t, owner, p)
		if len(after) != 1 || after[0].ID != id || !after[0].Since.Equal(since) || after[0].Text != got[0].Text {
			t.Fatalf("anomalies on later checks = %+v, want unchanged %+v", after, got)
		}
		requireNoAnomalyNotices(t, h, mail)
	})

	t.Run("REQ-reconcile-033 one notice for 37 issues", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req033/app"
		owner, _ := projectSessions(t, h, p, "architect-033", "engineer-033")
		mail := newMailbox(owner)
		_, _ = scene.Task(t, h, p, owner, "Owner task 033")
		for n := 600; n < 637; n++ {
			openIssue(t, h, p, n, fmt.Sprintf("Unrecorded issue %d", n))
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 37 {
			t.Fatalf("anomalies = %d, want 37", len(got))
		}
		for _, a := range got {
			if a.Kind != "issue-unrecorded" {
				t.Fatalf("anomaly kind = %s, want issue-unrecorded", a.Kind)
			}
			requireRecipients(t, a.Recipients, "architect-033")
		}
		notes := mail.anomalies(t, h)
		if len(notes) != 1 {
			t.Fatalf("anomaly notices = %d, want one", len(notes))
		}
		if len(notes[0].Anomalies) != 37 {
			t.Fatalf("notice lists %d anomalies, want 37", len(notes[0].Anomalies))
		}
		requireRecipients(t, notes[0].Recipients, "architect-033")
		seenIssues := make(map[int]bool, 37)
		for _, a := range got {
			if !containsID(notes[0].Anomalies, a.ID) {
				t.Fatalf("notice omits anomaly %d", a.ID)
			}
			if a.Item != "" {
				t.Fatalf("anomaly %d item = %q, want empty for an unrecorded issue", a.ID, a.Item)
			}
			foundIssue := 0
			for n := 600; n < 637; n++ {
				if strings.Contains(a.Text, fmt.Sprintf("Unrecorded issue %d", n)) {
					foundIssue = n
					break
				}
			}
			if foundIssue == 0 {
				t.Fatalf("anomaly %d text %q mentions no issue 600..636", a.ID, a.Text)
			}
			seenIssues[foundIssue] = true
			if !strings.Contains(notes[0].Text, fmt.Sprintf("Unrecorded issue %d", foundIssue)) {
				t.Fatalf("notice text %q does not mention issue %d", notes[0].Text, foundIssue)
			}
		}
		if len(seenIssues) != 37 {
			t.Fatalf("anomalies cover %d distinct issues, want 37", len(seenIssues))
		}
	})

	t.Run("REQ-reconcile-035 dismiss three", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req035/app"
		owner, _ := projectSessions(t, h, p, "architect-035", "engineer-035")
		_, _ = scene.Task(t, h, p, owner, "Owner task 035")
		for n := 700; n < 703; n++ {
			openIssue(t, h, p, n, fmt.Sprintf("Dismiss issue %d", n))
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 3 {
			t.Fatalf("anomalies = %d, want 3", len(got))
		}
		ids := anomalyIDs(got)
		var out dismissOutput
		callRaw(t, owner, "reconcile.dismiss", map[string]any{
			"ids":    ids,
			"reason": "known test issue",
		}, true, &out)
		if len(out.Dismissed) != 3 || len(out.Gone) != 0 {
			t.Fatalf("dismiss response = %+v, want three dismissed", out)
		}
		for _, id := range ids {
			if !containsID(out.Dismissed, id) {
				t.Fatalf("dismissed = %v, missing %d", out.Dismissed, id)
			}
		}
		if after := listAnomalies(t, owner, p); len(after) != 0 {
			t.Fatalf("anomalies after dismiss = %+v, want none", after)
		}
		var show showDecisionsOutput
		callRaw(t, owner, "ledger.show", map[string]any{"project": p}, false, &show)
		if len(show.Decisions) != 1 {
			t.Fatalf("decisions = %+v, want one", show.Decisions)
		}
		d := show.Decisions[0]
		if d.Reason != "known test issue" || d.By != "architect-035" {
			t.Fatalf("decision = %+v, want reason and session architect-035", d)
		}
		if d.Choice == "" || len(d.Options) != 2 || !slices.Contains(d.Options, d.Choice) {
			t.Fatalf("decision options/choice = %v / %q, want a chosen option", d.Options, d.Choice)
		}
		for n := 700; n < 703; n++ {
			if !strings.Contains(d.Question, fmt.Sprint(n)) {
				t.Fatalf("decision question %q omits issue %d", d.Question, n)
			}
		}
	})

	t.Run("REQ-notice-011 anomaly recipients", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "notice011/app"
		ownerA, assignee := projectSessions(t, h, p, "architect-n1", "engineer-n1")
		ownerB := sessionFor(h, p, "architect-n2")
		mailA := newMailbox(ownerA)
		mailB := newMailbox(ownerB)
		mailAssignee := newMailbox(assignee)
		_, _ = scene.Task(t, h, p, ownerA, "Owner A task")
		_, _ = scene.Task(t, h, p, ownerB, "Owner B task")
		u := scene.NewUnit(t, h, p, ownerA, assignee, scene.Options{
			Title: "Landed with open issue",
			Until: ledger.EventBoarded,
		})
		finishUnitWorkItems(t, h, assignee, p, u.ID, ledger.EventCompleted)
		repo := h.Repo(p)
		h.Settle()
		repo.Land(u.Segment)
		deleteBranch(t, h, repo, repo.Path(), u.Segment)
		deleteBranch(t, h, repo, repo.Path(), u.Branch)
		refreshProject(t, h, p)
		if item := itemByID(t, h, u.ID); item.Status != ledger.EventLanded {
			t.Fatalf("unit status = %s, want landed", item.Status)
		}
		openIssue(t, h, p, 800, "Unrecorded for notice")
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, ownerA, p)
		if len(got) != 2 {
			t.Fatalf("anomalies = %+v, want issue-left-open and issue-unrecorded", got)
		}
		leftOpen := requireAnomaly(t, got, "issue-left-open", u.ID, "")
		unrecorded := requireAnomaly(t, got, "issue-unrecorded", "", "800")
		requireRecipients(t, leftOpen.Recipients, "engineer-n1")
		requireRecipients(t, unrecorded.Recipients, "architect-n1", "architect-n2")
		assigneeNotes := mailAssignee.anomalies(t, h)
		if len(assigneeNotes) != 1 || !containsID(assigneeNotes[0].Anomalies, leftOpen.ID) {
			t.Fatalf("assignee notices = %+v, want one for issue-left-open %d", assigneeNotes, leftOpen.ID)
		}
		requireRecipients(t, assigneeNotes[0].Recipients, "engineer-n1")
		aNotes := mailA.anomalies(t, h)
		if len(aNotes) != 1 || !containsID(aNotes[0].Anomalies, unrecorded.ID) {
			t.Fatalf("architect-n1 notices = %+v, want one for issue-unrecorded %d", aNotes, unrecorded.ID)
		}
		bNotes := mailB.anomalies(t, h)
		if len(bNotes) != 1 || bNotes[0].Number != aNotes[0].Number {
			t.Fatalf("architect-n2 notices = %+v, want shared notice %d", bNotes, aNotes[0].Number)
		}
		requireRecipients(t, aNotes[0].Recipients, "architect-n1", "architect-n2")
		if containsID(aNotes[0].Anomalies, leftOpen.ID) {
			t.Fatalf("issue-unrecorded notice includes issue-left-open %d", leftOpen.ID)
		}
	})

	t.Run("REQ-reconcile-018 shared rules two projects", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		ownerA, assigneeA := projectSessions(t, h, "req018/a", "architect-018a", "engineer-018a")
		ownerB, assigneeB := projectSessions(t, h, "req018/b", "architect-018b", "engineer-018b")
		mailA := newMailbox(ownerA)
		mailB := newMailbox(ownerB)
		uA := scene.NewUnit(t, h, "req018/a", ownerA, assigneeA, scene.Options{
			Title: "Project A dispatched unit",
			Until: ledger.EventDispatched,
		})
		uB := scene.NewUnit(t, h, "req018/b", ownerB, assigneeB, scene.Options{
			Title: "Project B dispatched unit",
			Until: ledger.EventDispatched,
		})
		refreshProject(t, h, "req018/a")
		refreshProject(t, h, "req018/b")
		advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
		if got := listAnomalies(t, ownerA, "req018/a"); len(got) != 0 {
			t.Fatalf("project A anomalies at exactly 5m = %+v, want none", got)
		}
		if got := listAnomalies(t, ownerB, "req018/b"); len(got) != 0 {
			t.Fatalf("project B anomalies at exactly 5m = %+v, want none", got)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		gotA := listAnomalies(t, ownerA, "req018/a")
		if len(gotA) != 1 || gotA[0].Kind != "overdue" || gotA[0].Item != uA.ID {
			t.Fatalf("project A anomalies = %+v, want one overdue for %s", gotA, uA.ID)
		}
		gotB := listAnomalies(t, ownerB, "req018/b")
		if len(gotB) != 1 || gotB[0].Kind != "overdue" || gotB[0].Item != uB.ID {
			t.Fatalf("project B anomalies = %+v, want one overdue for %s", gotB, uB.ID)
		}
		if !strings.Contains(gotA[0].Text, "5 minutes") || !strings.Contains(gotB[0].Text, "5 minutes") {
			t.Fatalf("overdue texts = %q / %q, want the shared 5 minute limit", gotA[0].Text, gotB[0].Text)
		}
		requireAnomalyNotice(t, mailA.anomalies(t, h), gotA[0].ID, []string{"architect-018a", "engineer-018a"})
		requireAnomalyNotice(t, mailB.anomalies(t, h), gotB[0].ID, []string{"architect-018b", "engineer-018b"})
	})

	t.Run("REQ-reconcile-032 clear on fix", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req032/app"
		owner, assignee := projectSessions(t, h, p, "architect-032", "engineer-032")
		repo := h.Repo(p)
		landed := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Landed unit for force reset",
			Until: ledger.EventBoarded,
		})
		finishUnitWorkItems(t, h, assignee, p, landed.ID, ledger.EventCompleted)
		landed.To(ledger.EventLanded)
		openIssue(t, h, p, 504, "Missing from ledger")
		repo.ResetTarget(landed.Base)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies in grace period = %+v, want none", got)
		}
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 2 {
			t.Fatalf("anomalies = %+v, want landed-commit-missing and issue-unrecorded", got)
		}
		requireAnomaly(t, got, "landed-commit-missing", landed.ID, "")
		requireAnomaly(t, got, "issue-unrecorded", "", "504")
		createLedgerItemWithReason(t, h, p, owner, map[string]any{
			"kind":  "unit",
			"title": "Backfilled issue",
			"issue": 504,
		})
		repo.ResetTarget(landed.Tip)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if after := listAnomalies(t, owner, p); len(after) != 0 {
			t.Fatalf("anomalies after fixes = %+v, want none", after)
		}
		var projectShow, itemShow showDecisionsOutput
		callRaw(t, owner, "ledger.show", map[string]any{"project": p}, false, &projectShow)
		callRaw(t, owner, "ledger.show", map[string]any{"project": p, "item": landed.ID}, false, &itemShow)
		if len(projectShow.Decisions) != 0 || len(itemShow.Decisions) != 0 {
			t.Fatalf("decisions after automatic clear = %+v / %+v, want none", projectShow.Decisions, itemShow.Decisions)
		}
	})

	t.Run("REQ-reconcile-017 rules reload", func(t *testing.T) {
		h, rulesPath := startCopiedRulesHarness(t)
		rulesOriginal, err := os.ReadFile(rulesPath)
		if err != nil {
			t.Fatalf("reading copied rules: %v", err)
		}
		const p = "req017/app"
		owner, assignee := projectSessions(t, h, p, "architect-017", "engineer-017")
		mail := newMailbox(owner)
		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Dispatched unit for rules reload",
			Until: ledger.EventDispatched,
		})
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies under original 5m limit = %+v, want none", got)
		}
		updated := strings.Replace(string(rulesOriginal), "after: dispatched, expect: [started], limit: 3x, at-least: 5m", "after: dispatched, expect: [started], limit: 1m", 1)
		if updated == string(rulesOriginal) {
			t.Fatalf("rules file does not contain the dispatched rule to change")
		}
		if err := os.WriteFile(rulesPath, []byte(updated), 0o600); err != nil {
			t.Fatalf("writing shortened rules: %v", err)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 || got[0].Kind != "overdue" || got[0].Item != u.ID {
			t.Fatalf("anomalies after shortening limit = %+v, want one overdue for %s", got, u.ID)
		}
		if !strings.Contains(got[0].Text, "1 minute") {
			t.Fatalf("overdue text = %q, want the new 1 minute limit", got[0].Text)
		}
		requireAnomalyNotice(t, mail.anomalies(t, h), got[0].ID, []string{"architect-017", "engineer-017"})
		if err := os.WriteFile(rulesPath, rulesOriginal, 0o600); err != nil {
			t.Fatalf("restoring rules: %v", err)
		}
	})

	t.Run("REQ-reconcile-016 and fixed work item never met", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		withdrawnProject := "req016/a"
		crossProject := "req016/b"
		ownerA, assigneeA := projectSessions(t, h, withdrawnProject, "architect-016a", "engineer-016a")
		ownerC := sessionFor(h, withdrawnProject, "architect-016c")
		ownerB, _ := projectSessions(t, h, crossProject, "architect-016b", "")
		mailA := newMailbox(ownerA)
		mailC := newMailbox(ownerC)
		mailB := newMailbox(ownerB)

		withdrawn := scene.NewUnit(t, h, withdrawnProject, ownerA, assigneeA, scene.Options{
			Title: "Unit that is withdrawn",
		})
		finishUnitWorkItems(t, h, assigneeA, withdrawnProject, withdrawn.ID, ledger.EventWithdrawn)
		withdrawn.To(ledger.EventWithdrawn)
		waiterSame := scene.NewUnit(t, h, withdrawnProject, ownerA, assigneeA, scene.Options{
			Title: "Waiter on withdrawn unit",
			DependsOn: []map[string]any{{
				"on":     withdrawn.ID,
				"until":  "landed",
				"blocks": "start",
				"reason": "waits for the withdrawn unit",
			}},
		})
		parent := scene.NewUnit(t, h, withdrawnProject, ownerA, assigneeA, scene.Options{
			Title:             "Unit owning the work item",
			Until:             ledger.EventBoarded,
			PlanDeclaredItems: 1,
		})
		workItem := createLedgerItem(t, h, withdrawnProject, ownerA, map[string]any{
			"kind":   "work-item",
			"title":  "Work item never completed",
			"parent": parent.ID,
		})
		recordLedgerEvent(t, h, assigneeA, workItem, map[string]any{"event": "started"})
		waiterWork := scene.NewUnit(t, h, withdrawnProject, ownerC, assigneeA, scene.Options{
			Title: "Waiter on work item",
			DependsOn: []map[string]any{{
				"on":     workItem,
				"until":  "completed",
				"blocks": "start",
				"reason": "waits for the work item",
			}},
		})
		parent.To(ledger.EventLanded)
		waiterCross := scene.NewUnit(t, h, crossProject, ownerB, nil, scene.Options{
			Title: "Cross-project waiter",
			DependsOn: []map[string]any{{
				"on":     withdrawn.ID,
				"until":  "landed",
				"blocks": "start",
				"reason": "waits on another project",
			}},
		})
		refreshProject(t, h, withdrawnProject)
		refreshProject(t, h, crossProject)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		gotA := listAnomalies(t, ownerA, withdrawnProject)
		if len(gotA) != 3 {
			t.Fatalf("project A anomalies = %+v, want dependency-never-met for both waiters and unit-work-items-open for the landed unit", gotA)
		}
		sameAnomaly := requireAnomaly(t, gotA, "dependency-never-met", waiterSame.ID, "")
		workAnomaly := requireAnomaly(t, gotA, "dependency-never-met", waiterWork.ID, "")
		parentOpen := requireAnomaly(t, gotA, "unit-work-items-open", parent.ID, "landed with 1 unfinished work item: "+workItem)
		if sameAnomaly.ID == workAnomaly.ID {
			t.Fatalf("both waiters share anomaly %d, want distinct anomalies", sameAnomaly.ID)
		}
		if !strings.Contains(sameAnomaly.Text, "Unit that is withdrawn") {
			t.Fatalf("anomaly %d text %q does not name the withdrawn cause unit", sameAnomaly.ID, sameAnomaly.Text)
		}
		if !strings.Contains(workAnomaly.Text, "Work item never completed") {
			t.Fatalf("anomaly %d text %q does not name the incomplete work item", workAnomaly.ID, workAnomaly.Text)
		}
		requireRecipients(t, sameAnomaly.Recipients, "architect-016a")
		requireRecipients(t, parentOpen.Recipients, "architect-016a", "engineer-016a")
		requireRecipients(t, workAnomaly.Recipients, "architect-016c")
		notesA := mailA.anomalies(t, h)
		requireAnomalyNotice(t, notesA, sameAnomaly.ID, []string{"architect-016a"})
		requireAnomalyNotice(t, notesA, parentOpen.ID, []string{"architect-016a", "engineer-016a"})
		requireAnomalyNotice(t, mailC.anomalies(t, h), workAnomaly.ID, []string{"architect-016c"})
		gotB := listAnomalies(t, ownerB, crossProject)
		if len(gotB) != 1 || gotB[0].Kind != "dependency-never-met" || gotB[0].Item != waiterCross.ID {
			t.Fatalf("project B anomalies = %+v, want dependency-never-met for waiter %s", gotB, waiterCross.ID)
		}
		requireRecipients(t, gotB[0].Recipients, "architect-016b")
		crossAnomalyID := gotB[0].ID
		requireAnomalyNotice(t, mailB.anomalies(t, h), crossAnomalyID, []string{"architect-016b"})

		recordLedgerEvent(t, h, assigneeA, workItem, map[string]any{"event": "completed"})
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		gotA = listAnomalies(t, ownerA, withdrawnProject)
		if len(gotA) != 1 || gotA[0].ID != sameAnomaly.ID {
			t.Fatalf("project A anomalies after completing work item = %+v, want only %d", gotA, sameAnomaly.ID)
		}
		gotB = listAnomalies(t, ownerB, crossProject)
		if len(gotB) != 1 || gotB[0].ID != crossAnomalyID {
			t.Fatalf("project B anomalies after completing work item = %+v, want unchanged", gotB)
		}
		requireNoAnomalyNotices(t, h, mailA, mailC, mailB)
	})

	t.Run("REQ-reconcile-040 kept for a day", func(t *testing.T) {
		h, _ := startCopiedRulesHarness(t)
		const p = "req040/app"
		owner, assignee := projectSessions(t, h, p, "architect-040", "engineer-040")
		openIssue(t, h, p, 910, "Unclosed issue for a day")
		u := createLedgerItemWithReason(t, h, p, owner, map[string]any{
			"kind":  "unit",
			"title": "Unclosed issue for a day",
			"issue": 910,
		})
		workItem := createLedgerItem(t, h, p, owner, map[string]any{
			"kind":   "work-item",
			"title":  "Work item for unclosed issue",
			"parent": u,
		})
		recordLedgerEvent(t, h, owner, workItem, map[string]any{"event": "completed"})
		recordLedgerEvent(t, h, owner, u, map[string]any{
			"event": "dispatched", "assignee": "engineer-040",
			"metrics": []map[string]any{
				{"name": "plan-declared-items", "value": 1},
				{"name": "plan-code-lines", "value": 0},
				{"name": "plan-files", "value": 0},
				{"name": "plan-review-lines", "value": 0},
			},
		})
		recordLedgerEvent(t, h, owner, u, map[string]any{"event": "started"})
		recordLedgerEvent(t, h, owner, u, map[string]any{"event": "submitted", "note": "submitted", "reason": "ready for review"})
		recordLedgerEvent(t, h, owner, u, map[string]any{"event": "approved", "note": "approved", "reason": "approved by owner"})
		recordLedgerEvent(t, h, owner, u, map[string]any{"event": "completed"})
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 || got[0].Kind != "issue-left-open" {
			t.Fatalf("anomalies = %+v, want one issue-left-open", got)
		}
		id := got[0].ID
		requireRecipients(t, got[0].Recipients, "engineer-040")
		assignee.Exit()
		h.Clock().Advance(24 * time.Hour)
		h.Settle()
		after := listAnomalies(t, owner, p)
		if len(after) != 1 || after[0].ID != id || after[0].Kind != "issue-left-open" {
			t.Fatalf("anomalies after a day = %+v, want still anomaly %d", after, id)
		}
		requireRecipients(t, after[0].Recipients, "engineer-040")
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		final := listAnomalies(t, owner, p)
		if len(final) != 1 || final[0].ID != id {
			t.Fatalf("anomalies on the next check = %+v, want still anomaly %d", final, id)
		}
	})
}
