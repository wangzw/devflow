package anomalies

import (
	"os"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestReqReconcile001NeverCorrects covers REQ-reconcile-001: raising every
// anomaly kind leaves issues, branches and the ledger unchanged.
func TestReqReconcile001NeverCorrects(t *testing.T) {
	rulesPath := copyRulesFile(t)
	originalRules, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("reading copied rules: %v", err)
	}
	h := newStartedHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
		c.Reconcile.Grace = 10 * time.Minute
	}), testkit.WithRules(rulesPath))

	const p = "req001/main"
	owner, _ := projectSessions(t, h, p, "architect-r1", "engineer-r1")
	repo := h.Repo(p)
	newUnit := func(title string, issue int) string {
		t.Helper()
		item := map[string]any{"kind": "unit", "title": title}
		if issue > 0 {
			item["issue"] = issue
		}
		return createLedgerItem(t, h, p, owner, item)
	}
	record := func(item string, fields map[string]any) {
		t.Helper()
		recordLedgerEvent(t, h, owner, item, fields)
	}
	recordComplete := func(item string) {
		t.Helper()
		record(item, map[string]any{"event": "submitted", "note": "submitted"})
		record(item, map[string]any{"event": "approved", "note": "approved"})
		record(item, map[string]any{"event": "completed"})
	}

	overdueUnit := newUnit("Overdue unit", 0)
	record(overdueUnit, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	advanceChunks(t, h, 20*time.Minute, 14*time.Minute)

	strayCommit := createWorkBranch(t, h, repo, "feature/stray", "stray.txt")
	_ = createWorkBranch(t, h, repo, "feature/left-behind", "left-behind.txt")
	divergedCommit := createWorkBranch(t, h, repo, "feature/diverged", "diverged.txt")

	openIssue(t, h, p, 901, "Closed early issue")
	closedEarly := newUnit("Closed early unit", 901)
	record(closedEarly, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(closedEarly, map[string]any{"event": "started"})
	setIssueClosed(t, h, p, 901)

	openIssue(t, h, p, 902, "Completed issue left open")
	leftOpen := newUnit("Completed issue left open", 902)
	record(leftOpen, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(leftOpen, map[string]any{"event": "started"})
	recordComplete(leftOpen)

	openIssue(t, h, p, 903, "Completed issue reopened")
	reopened := newUnit("Completed issue reopened", 903)
	record(reopened, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(reopened, map[string]any{"event": "started"})
	recordComplete(reopened)
	setIssueClosed(t, h, p, 903)

	openIssue(t, h, p, 904, "Withdrawn branch left")
	leftBehind := newUnit("Withdrawn branch left", 904)
	record(leftBehind, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(leftBehind, map[string]any{"event": "started", "branch": "feature/left-behind"})
	record(leftBehind, map[string]any{"event": "withdrawn", "note": "withdrawn"})
	setIssueClosed(t, h, p, 904)

	openIssue(t, h, p, 905, "Submitted then diverged")
	diverged := newUnit("Submitted then diverged", 905)
	record(diverged, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(diverged, map[string]any{"event": "started", "branch": "feature/diverged"})
	record(diverged, map[string]any{"event": "submitted", "commit": divergedCommit})
	h.Settle()
	if _, err := repo.Git(repo.Path(), "checkout", "-q", "feature/diverged"); err != nil {
		t.Fatalf("checking out diverged branch: %v", err)
	}
	_ = repo.Commit(repo.Path(), map[string]string{"diverged-after-submit.txt": "new\n"})

	openIssue(t, h, p, 906, "Branch missing issue")
	missing := newUnit("Branch missing unit", 906)
	record(missing, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(missing, map[string]any{"event": "started", "branch": "feature/ghost"})

	openIssue(t, h, p, 907, "Wrong label issue")
	wrongLabel := newUnit("Wrong label unit", 907)
	record(wrongLabel, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(wrongLabel, map[string]any{"event": "started"})

	openIssue(t, h, p, 908, "Dependency target withdrawn")
	withdrawn := newUnit("Dependency target withdrawn", 908)
	record(withdrawn, map[string]any{"event": "withdrawn", "note": "withdrawn"})
	setIssueClosed(t, h, p, 908)

	openIssue(t, h, p, 909, "Condition unmet waiter")
	unmet := createLedgerItem(t, h, p, owner, map[string]any{
		"kind":  "unit",
		"title": "Condition unmet waiter",
		"issue": 909,
		"depends_on": []map[string]any{{
			"on":     withdrawn,
			"until":  "landed",
			"blocks": "start",
			"reason": "depends on withdrawn unit",
		}},
	})
	record(unmet, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(unmet, map[string]any{"event": "started"})

	orderMismatch := newUnit("Approved without submit", 0)
	record(orderMismatch, map[string]any{"event": "approved"})

	commitMismatch := newUnit("Approved without matching commit", 0)
	record(commitMismatch, map[string]any{"event": "dispatched", "assignee": "engineer-r1"})
	record(commitMismatch, map[string]any{"event": "started"})
	record(commitMismatch, map[string]any{"event": "submitted", "commit": strayCommit})
	record(commitMismatch, map[string]any{"event": "approved"})

	openIssue(t, h, p, 900, "Unrecorded issue for read-only check")

	h.Settle()
	pusher := repo.Clone("target-pusher")
	h.Settle()
	_ = repo.Commit(pusher, map[string]string{"direct-target.txt": "direct\n"})
	repo.Push(pusher, "main")

	advanceChunks(t, h, time.Minute, 14*time.Minute)
	setIssueReopened(t, h, p, 903, false)
	refreshProject(t, h, p)

	baseline := snapshotWorld(t, h, p)
	if got := listAnomalies(t, owner, p); len(got) != 0 {
		t.Fatalf("anomalies before the first check = %+v, want none", got)
	}
	advanceChunks(t, h, 4*time.Minute, 14*time.Minute)
	if got := snapshotWorld(t, h, p); got != baseline {
		t.Fatalf("issues, branches or ledger changed after immediate flow anomalies:\nbefore %s\nafter  %s", baseline, got)
	}
	immediate := listAnomalies(t, owner, p)
	for _, kind := range []string{"dependency-never-met", "previous-mismatch", "commit-mismatch", "condition-unmet"} {
		requireAnomaly(t, immediate, kind, "", "")
	}
	advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
	if got := snapshotWorld(t, h, p); got != baseline {
		t.Fatalf("issues, branches or ledger changed at the intermediate check:\nbefore %s\nafter  %s", baseline, got)
	}
	advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
	if got := snapshotWorld(t, h, p); got != baseline {
		t.Fatalf("issues, branches or ledger changed after grace anomalies:\nbefore %s\nafter  %s", baseline, got)
	}
	final := listAnomalies(t, owner, p)
	kinds := make(map[string]bool, len(final))
	for _, a := range final {
		kinds[a.Kind] = true
	}
	for _, kind := range []string{
		"issue-unrecorded", "issue-closed-early", "issue-left-open", "issue-reopened",
		"ref-unrecorded", "ref-left-behind", "commits-after-submit", "branch-missing",
		"issue-state-mismatch", "target-commit-unrecorded", "dependency-never-met",
		"previous-mismatch", "commit-mismatch", "condition-unmet", "overdue",
	} {
		if !kinds[kind] {
			t.Fatalf("anomalies missing kind %q; got kinds %v", kind, anomalyKinds(final))
		}
	}
	requireAnomaly(t, final, "overdue", overdueUnit, "30 minutes")

	t.Run("landed commit missing", func(t *testing.T) {
		const cp = "req001/landed"
		cOwner, cAssignee := projectSessions(t, h, cp, "architect-r1c", "engineer-r1c")
		cRepo := h.Repo(cp)
		landed := scene.NewUnit(t, h, cp, cOwner, cAssignee, scene.Options{
			Title: "Force-updated landed unit",
			Until: ledger.EventLanded,
		})
		cRepo.ResetTarget(landed.Base)
		refreshProject(t, h, cp)
		before := snapshotWorld(t, h, cp)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := snapshotWorld(t, h, cp); got != before {
			t.Fatalf("issues, branches or ledger changed while watching landed commit:\nbefore %s\nafter  %s", before, got)
		}
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		if got := snapshotWorld(t, h, cp); got != before {
			t.Fatalf("issues, branches or ledger changed after raising landed commit missing:\nbefore %s\nafter  %s", before, got)
		}
		got := listAnomalies(t, cOwner, cp)
		requireAnomaly(t, got, "landed-commit-missing", landed.ID, "")
	})

	t.Run("rules invalid", func(t *testing.T) {
		const cp = "req001/rules"
		cOwner, _ := projectSessions(t, h, cp, "architect-r1r", "engineer-r1r")
		_, _ = scene.Task(t, h, cp, cOwner, "Owner task for rules")
		refreshProject(t, h, cp)
		before := snapshotWorld(t, h, cp)
		if err := os.WriteFile(rulesPath, []byte("invalid: [not: valid\n"), 0o600); err != nil {
			t.Fatalf("writing invalid rules: %v", err)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := snapshotWorld(t, h, cp); got != before {
			t.Fatalf("issues, branches or ledger changed on first invalid rules read:\nbefore %s\nafter  %s", before, got)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := snapshotWorld(t, h, cp); got != before {
			t.Fatalf("issues, branches or ledger changed after rules-invalid:\nbefore %s\nafter  %s", before, got)
		}
		got := listAnomalies(t, cOwner, cp)
		invalid := requireAnomaly(t, got, "rules-invalid", "", "")
		requireRecipients(t, invalid.Recipients, "architect-r1r")
		if err := os.WriteFile(rulesPath, originalRules, 0o600); err != nil {
			t.Fatalf("restoring rules: %v", err)
		}
	})

	t.Run("external unreadable", func(t *testing.T) {
		const cp = "req001/outage"
		cOwner, _ := projectSessions(t, h, cp, "architect-r1o", "engineer-r1o")
		_, _ = scene.Task(t, h, cp, cOwner, "Owner task for outage")
		refreshProject(t, h, cp)
		before := snapshotWorld(t, h, cp)
		h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
		for i := 0; i < 4; i++ {
			advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
			if got := snapshotWorld(t, h, cp); got != before {
				t.Fatalf("issues, branches or ledger changed during outage check %d:\nbefore %s\nafter  %s", i+1, before, got)
			}
		}
		got := listAnomalies(t, cOwner, cp)
		unreadable := requireAnomaly(t, got, "external-unreadable", "", "")
		requireRecipients(t, unreadable.Recipients, "architect-r1o")
		h.GitHub().Fail(fakegithub.Fault{})
	})
}
