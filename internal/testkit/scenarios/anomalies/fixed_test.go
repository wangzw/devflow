package anomalies

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func startFixedHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	rulesPath := copyRulesFile(t)
	original, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("reading copied rules: %v", err)
	}
	// Shorten the work-item limit so the scenario can pass it without waiting two hours.
	shortened := strings.Replace(string(original),
		"after: started, kind: work-item, expect: [completed], limit: 3x, at-least: 2h",
		"after: started, kind: work-item, expect: [completed], limit: 5m", 1)
	if shortened == string(original) {
		t.Fatalf("rules file does not contain the work-item started rule to change")
	}
	if err := os.WriteFile(rulesPath, []byte(shortened), 0o600); err != nil {
		t.Fatalf("writing shortened rules: %v", err)
	}
	return newStartedHarness(t, longPollConfig(5*time.Minute), testkit.WithRules(rulesPath))
}

// TestFixedSharedHarness covers the fixed L1 cases for boarded withdrawal and
// return both landing, work item branch cleanup after withdrawal, rewrite
// history before resubmit and pushing afterwards. Each subtest starts its own
// Harness on the same opening so accumulated projects do not make every later
// check walk them.
func TestFixedSharedHarness(t *testing.T) {
	t.Run("boarded withdraw and return both land", func(t *testing.T) {
		h := startFixedHarness(t)
		const p = "fixed1/app"
		owner, assignee := projectSessions(t, h, p, "architect-f1", "engineer-f1")
		ownerMail := newMailbox(owner)
		engMail := newMailbox(assignee)
		withdrawn := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Withdrawn from boarding",
			Until: ledger.EventBoarded,
		})
		finishUnitWorkItems(t, h, assignee, p, withdrawn.ID, ledger.EventCompleted)
		withdrawn.To(ledger.EventWithdrawn)
		withdrawn.To(ledger.EventLanded)
		if item := itemByID(t, h, withdrawn.ID); item.Status != ledger.EventLanded {
			t.Fatalf("withdrawn unit status = %s, want landed", item.Status)
		}
		if got := issueFor(t, h, p, withdrawn.Issue); got.State != "closed" {
			t.Fatalf("withdrawn unit issue state = %q, want closed", got.State)
		}
		returned := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Returned from boarding",
			Until: ledger.EventBoarded,
		})
		finishUnitWorkItems(t, h, assignee, p, returned.ID, ledger.EventCompleted)
		returned.To(ledger.EventReturned)
		returned.To(ledger.EventLanded)
		if item := itemByID(t, h, returned.ID); item.Status != ledger.EventLanded {
			t.Fatalf("returned unit status = %s, want landed", item.Status)
		}
		if got := issueFor(t, h, p, returned.Issue); got.State != "closed" {
			t.Fatalf("returned unit issue state = %q, want closed", got.State)
		}
		heads := h.Repo(p).RemoteHeads()
		if heads["main"] != returned.Tip {
			t.Fatalf("target head after both landings = %q, want %s", heads["main"], returned.Tip)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 3 {
			t.Fatalf("anomalies = %+v, want three previous-mismatch anomalies", got)
		}
		perItem := make(map[string]int)
		ids := anomalyIDs(got)
		distinctIDs := make(map[int64]bool, len(got))
		for _, a := range got {
			if a.Kind != "previous-mismatch" {
				t.Fatalf("anomaly kind = %s, want previous-mismatch", a.Kind)
			}
			perItem[a.Item]++
			distinctIDs[a.ID] = true
			requireRecipients(t, a.Recipients, "architect-f1", "engineer-f1")
		}
		if len(distinctIDs) != 3 {
			t.Fatalf("anomaly IDs = %v, want three distinct previous-mismatch anomalies", ids)
		}
		if perItem[withdrawn.ID] != 1 || perItem[returned.ID] != 2 {
			t.Fatalf("anomalies per item = %v, want one for %s and two for %s", perItem, withdrawn.ID, returned.ID)
		}
		ownerNotes := ownerMail.anomalies(t, h)
		engNotes := engMail.anomalies(t, h)
		if len(ownerNotes) != 1 || len(engNotes) != 1 || ownerNotes[0].Number != engNotes[0].Number || len(ownerNotes[0].Anomalies) != 3 {
			t.Fatalf("notices owner=%+v assignee=%+v, want one shared notice with three anomalies", ownerNotes, engNotes)
		}
		for _, id := range ids {
			if !containsID(ownerNotes[0].Anomalies, id) {
				t.Fatalf("notice %d does not list anomaly %d", ownerNotes[0].Number, id)
			}
		}
	})

	t.Run("withdrawn unit work items cleanup", func(t *testing.T) {
		h := startFixedHarness(t)
		const p = "fixed2/app"
		owner, assignee := projectSessions(t, h, p, "architect-f2", "engineer-f2")
		assigneeMail := newMailbox(assignee)
		repo := h.Repo(p)
		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             "Unit with started work items",
			Until:             ledger.EventStarted,
			DiscardUnlanded:   true,
			PlanDeclaredItems: 2,
		})
		w1 := createLedgerItem(t, h, p, owner, map[string]any{
			"kind":   "work-item",
			"title":  "Started work item one",
			"parent": u.ID,
		})
		w2 := createLedgerItem(t, h, p, owner, map[string]any{
			"kind":   "work-item",
			"title":  "Started work item two",
			"parent": u.ID,
		})
		branch1 := "feature/work-item-one"
		branch2 := "feature/work-item-two"
		createWorkBranch(t, h, repo, branch1, "work-item-one.txt")
		createWorkBranch(t, h, repo, branch2, "work-item-two.txt")
		recordLedgerEvent(t, h, assignee, w1, map[string]any{"event": "started", "branch": branch1})
		recordLedgerEvent(t, h, assignee, w2, map[string]any{"event": "started", "branch": branch2})
		finishUnitWorkItems(t, h, assignee, p, u.ID, ledger.EventCompleted)
		u.To(ledger.EventWithdrawn)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies in grace period = %+v, want none", got)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 2 {
			t.Fatalf("anomalies with work item branches left = %+v, want two ref-left-behind", got)
		}
		for _, a := range got {
			if a.Kind != "ref-left-behind" || a.Item != u.ID {
				t.Fatalf("anomaly = %+v, want ref-left-behind for unit %s", a, u.ID)
			}
			requireRecipients(t, a.Recipients, "engineer-f2")
		}
		notes := assigneeMail.anomalies(t, h)
		if len(notes) != 1 || len(notes[0].Anomalies) != 2 {
			t.Fatalf("assignee anomaly notices = %+v, want one notice with two anomalies", notes)
		}
		deleteBranch(t, h, repo, repo.Path(), branch1)
		deleteBranch(t, h, repo, repo.Path(), branch2)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies after branch cleanup = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, assigneeMail)
		u.To(ledger.EventReopened)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		if got := itemByID(t, h, w1); got.Status != ledger.EventCompleted {
			t.Fatalf("first work item status = %s, want completed", got.Status)
		}
		if got := itemByID(t, h, w2); got.Status != ledger.EventCompleted {
			t.Fatalf("second work item status = %s, want completed", got.Status)
		}
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies after work item time limits and reopening = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, assigneeMail)
	})

	t.Run("rewrite history resubmit then push", func(t *testing.T) {
		h := startFixedHarness(t)
		const p = "fixed4/app"
		owner, assignee := projectSessions(t, h, p, "architect-f4", "engineer-f4")
		ownerMail := newMailbox(owner)
		engMail := newMailbox(assignee)
		repo := h.Repo(p)
		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Rewrite history unit",
			Until: ledger.EventStarted,
		})
		finishUnitWorkItems(t, h, assignee, p, u.ID, ledger.EventCompleted)
		originalHead := u.Commit
		repo.Push(repo.Path(), u.Branch)
		u.To(ledger.EventSubmitted)
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies after initial submit = %+v, want none", got)
		}
		u.ToWithReported(ledger.EventReturned, map[string]any{
			"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
		})
		baseOut, err := repo.Git(repo.Path(), "rev-parse", originalHead+"^")
		if err != nil {
			t.Fatalf("reading parent of %s: %v", originalHead, err)
		}
		rewriteBase := strings.TrimSpace(baseOut)
		if _, err := repo.Git(repo.Path(), "reset", "--hard", rewriteBase); err != nil {
			t.Fatalf("rewriting work branch: %v", err)
		}
		rewrittenHead := repo.Commit(repo.Path(), map[string]string{"rewritten.txt": "rewrite\n"})
		if rewrittenHead == originalHead {
			t.Fatalf("rewritten commit equals original commit %s", originalHead)
		}
		u.To(ledger.EventStarted)
		u.ToWithReported(ledger.EventSubmitted, map[string]any{
			"reason":  "resubmitted after rewriting history",
			"base":    rewriteBase,
			"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
		})
		if u.Commit != rewrittenHead {
			t.Fatalf("resubmitted commit = %s, want rewritten head %s", u.Commit, rewrittenHead)
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 10*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("anomalies after unpushed rewrite resubmit = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
		h.Settle()
		pushedHead := repo.Commit(repo.Path(), map[string]string{"pushed-after-submit.txt": "new\n"})
		if _, err := repo.Git(repo.Path(), "push", "-q", "--force", "origin", u.Branch+":"+u.Branch); err != nil {
			t.Fatalf("pushing rewritten work branch: %v", err)
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, p); len(got) != 0 {
			t.Fatalf("commits-after-submit visible in grace period: %+v", got)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, p)
		if len(got) != 1 || got[0].Kind != "commits-after-submit" || got[0].Item != u.ID {
			t.Fatalf("anomalies after pushing a new commit = %+v, want one commits-after-submit", got)
		}
		if !strings.Contains(got[0].Text, pushedHead[:7]) {
			t.Fatalf("commits-after-submit anomaly text %q does not mention pushed commit %s", got[0].Text, pushedHead)
		}
		requireRecipients(t, got[0].Recipients, "architect-f4", "engineer-f4")
		ownerNotes := ownerMail.anomalies(t, h)
		engNotes := engMail.anomalies(t, h)
		if len(ownerNotes) != 1 || len(engNotes) != 1 || ownerNotes[0].Number != engNotes[0].Number {
			t.Fatalf("push anomaly notices owner=%+v assignee=%+v, want one shared notice", ownerNotes, engNotes)
		}
		if !containsID(ownerNotes[0].Anomalies, got[0].ID) {
			t.Fatalf("notice anomalies = %v, want %d", ownerNotes[0].Anomalies, got[0].ID)
		}
	})
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// installGitHoldShim puts a git wrapper first in PATH that holds cat-file and
// rev-list while the stop marker exists, and returns the stop and arrived
// marker paths.
func installGitHoldShim(t *testing.T) (stopPath, arrivedPath string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locating git: %v", err)
	}
	absGit, err := filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("resolving git path %s: %v", realGit, err)
	}
	dir := t.TempDir()
	stopPath = filepath.Join(dir, "hold")
	arrivedPath = filepath.Join(dir, "arrived")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    cat-file|rev-list)
      if [ -e ` + shellQuote(stopPath) + ` ]; then
        : > ` + shellQuote(arrivedPath) + `
        i=0
        while [ -e ` + shellQuote(stopPath) + ` ] && [ "$i" -lt 12000 ]; do
          sleep 0.05
          i=$((i + 1))
        done
      fi
      break
      ;;
  esac
done
exec ` + shellQuote(absGit) + ` "$@"
`
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("writing git shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return stopPath, arrivedPath
}

// TestFixedTimeJumpDuringGitQuery covers the fixed L1 case "a scheduled check
// querying git while the clock advances 8 hours": the query may time out on the injected clock, but
// the elapsed sleep is not counted and only an overdue anomaly is raised after
// 3 further minutes past the 5-minute limit.
func TestFixedTimeJumpDuringGitQuery(t *testing.T) {
	stopPath, arrivedPath := installGitHoldShim(t)
	h := newStartedHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 48 * time.Hour
		c.Reconcile.Interval = 30 * time.Second
	}))
	h.Register(projectA)
	owner := sessionFor(h, projectA, ownerName)
	assignee := sessionFor(h, projectA, assigneeName)
	ownerMail := newMailbox(owner)
	engMail := newMailbox(assignee)

	landed := scene.NewUnit(t, h, projectA, owner, assignee, scene.Options{
		Title: "Landed unit for commit queries",
		Until: ledger.EventBoarded,
	})
	finishUnitWorkItems(t, h, assignee, projectA, landed.ID, ledger.EventCompleted)
	landed.To(ledger.EventLanded)
	dispatched := scene.NewUnit(t, h, projectA, owner, assignee, scene.Options{
		Title: "Dispatched unit before sleep",
		Until: ledger.EventDispatched,
	})
	refreshProject(t, h, projectA)
	advanceChunks(t, h, time.Minute+30*time.Second, 80*time.Second)
	if got := listAnomalies(t, owner, projectA); len(got) != 0 {
		t.Fatalf("anomalies before the paused check = %+v, want none", got)
	}

	if err := os.WriteFile(stopPath, []byte("hold"), 0o600); err != nil {
		t.Fatalf("writing stop marker: %v", err)
	}
	h.Clock().Advance(30 * time.Second)
	h.WaitFor("git query to reach the hold shim", func() bool {
		_, err := os.Stat(arrivedPath)
		return err == nil
	})
	h.Clock().Advance(8 * time.Hour)
	if err := os.Remove(stopPath); err != nil && !os.IsNotExist(err) {
		t.Fatalf("releasing stop marker: %v", err)
	}
	h.Settle()
	if got := listAnomalies(t, owner, projectA); len(got) != 0 {
		t.Fatalf("anomalies after the time jump = %+v, want none", got)
	}
	requireNoAnomalyNotices(t, h, ownerMail, engMail)

	advanceChunks(t, h, 3*time.Minute, 80*time.Second)
	if got := listAnomalies(t, owner, projectA); len(got) != 0 {
		t.Fatalf("anomalies 3 further minutes after waking = %+v, want none", got)
	}
	advanceChunks(t, h, time.Minute, 80*time.Second)
	got := listAnomalies(t, owner, projectA)
	if len(got) != 1 || got[0].Kind != "overdue" || got[0].Item != dispatched.ID {
		t.Fatalf("anomalies past the 5 minute limit = %+v, want one overdue for %s", got, dispatched.ID)
	}
	if !strings.Contains(got[0].Text, "5 minutes") {
		t.Fatalf("overdue text = %q, want the 5 minute limit", got[0].Text)
	}
	requireRecipients(t, got[0].Recipients, ownerName, assigneeName)
	ownerNotes := ownerMail.anomalies(t, h)
	engNotes := engMail.anomalies(t, h)
	if len(ownerNotes) != 1 || len(engNotes) != 1 || ownerNotes[0].Number != engNotes[0].Number {
		t.Fatalf("overdue notices owner=%+v assignee=%+v, want one shared notice", ownerNotes, engNotes)
	}
	if !containsID(ownerNotes[0].Anomalies, got[0].ID) {
		t.Fatalf("notice anomalies = %v, want %d", ownerNotes[0].Anomalies, got[0].ID)
	}
}
