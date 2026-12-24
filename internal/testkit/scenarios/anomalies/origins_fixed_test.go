package anomalies

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

type originsFixedUnit struct {
	ID     string
	ItemID int64
	Issue  int
	Title  string
}

type originsFixedShowEvent struct {
	Event string `json:"event"`
}

type originsFixedIntroducedBy struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
	Unknown string `json:"unknown"`
}

type originsFixedTraceFix struct {
	Commit string `json:"commit"`
}

type originsFixedTraceLine struct {
	Commit string `json:"commit"`
}

type originsFixedTraceUnit struct {
	Item struct {
		ID int64 `json:"id"`
	} `json:"item"`
	Lines   int                     `json:"lines"`
	Commits []originsFixedTraceLine `json:"commits"`
}

type originsFixedTrace struct {
	Current bool                    `json:"current"`
	State   string                  `json:"state"`
	Fixes   []originsFixedTraceFix  `json:"fixes"`
	Units   []originsFixedTraceUnit `json:"units"`
}

type originsFixedShowOutput struct {
	Events       []originsFixedShowEvent   `json:"events"`
	IntroducedBy *originsFixedIntroducedBy `json:"introduced_by"`
	OriginTraces []originsFixedTrace       `json:"origin_traces"`
}

func originsFixedSetIssue(t *testing.T, h *testkit.Harness, project string, number int, title, issueType string) {
	t.Helper()
	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    number,
		Title:     title,
		State:     "open",
		Type:      issueType,
		CreatedAt: now,
		UpdatedAt: now,
	})
}

func originsFixedCreateUnit(t *testing.T, h *testkit.Harness, project string, owner *testkit.FakeSession, title string, issue int, introducedBy map[string]any) *originsFixedUnit {
	t.Helper()
	item := map[string]any{
		"kind":  "unit",
		"title": title,
		"issue": issue,
	}
	if introducedBy != nil {
		item["introduced_by"] = introducedBy
	}
	var out createOutput
	callRaw(t, owner, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create unit " + title,
		"items":   []map[string]any{item},
	}, true, &out)
	if len(out.Items) == 0 {
		t.Fatalf("ledger.create returned no unit for %q", title)
	}
	return &originsFixedUnit{
		ID:     strconv.FormatInt(out.Items[0].ID, 10),
		ItemID: out.Items[0].ID,
		Issue:  issue,
		Title:  title,
	}
}

func originsFixedNewUnit(t *testing.T, h *testkit.Harness, project string, owner *testkit.FakeSession, title, issueType string, issue int, introducedBy map[string]any) *originsFixedUnit {
	t.Helper()
	originsFixedSetIssue(t, h, project, issue, title, issueType)
	return originsFixedCreateUnit(t, h, project, owner, title, issue, introducedBy)
}

func originsFixedSetOriginsFrom(t *testing.T, h *testkit.Harness, unitID int64) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE ledger_positions SET seq = ? WHERE name = ?`, unitID, "origins-from")
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("updated %d origins-from rows, want 1", res.RowsAffected)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("setting origins-from to %d: %v", unitID, err)
	}
}

func originsFixedShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func originsFixedInstallGitShim(t *testing.T) (holdPath, releasePath string) {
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
	holdPath = filepath.Join(dir, "hold")
	releasePath = filepath.Join(dir, "release")
	script := `#!/bin/sh
if [ -e ` + originsFixedShellQuote(holdPath) + ` ] && [ ! -e ` + originsFixedShellQuote(releasePath) + ` ]; then
  echo "git unavailable during outage" >&2
  exit 128
fi
exec ` + originsFixedShellQuote(absGit) + ` "$@"
`
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("writing git shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return holdPath, releasePath
}

func originsFixedShow(t testing.TB, s *testkit.FakeSession, project, item string) originsFixedShowOutput {
	t.Helper()
	var out originsFixedShowOutput
	callRaw(t, s, "ledger.show", map[string]any{"project": project, "item": item}, false, &out)
	return out
}

func originsFixedStartBranch(t *testing.T, h *testkit.Harness, project, branch string, files map[string]string) (commit, base string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	dir := repo.Path()
	const target = "main"
	if _, err := repo.Git(dir, "fetch", "--no-write-fetch-head", "-q", "origin",
		"+refs/heads/"+target+":refs/remotes/origin/"+target); err != nil {
		t.Fatalf("fetching target branch %s: %v", target, err)
	}
	out, err := repo.Git(dir, "rev-parse", "refs/remotes/origin/"+target)
	if err != nil {
		t.Fatalf("reading target head: %v", err)
	}
	base = strings.TrimSpace(out)
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("creating work branch %s: %v", branch, err)
	}
	commit = repo.Commit(dir, files)
	repo.Push(dir, branch)
	return commit, base
}

func originsFixedDispatch(t *testing.T, h *testkit.Harness, owner *testkit.FakeSession, assigneeName, unitID string) {
	t.Helper()
	recordLedgerEvent(t, h, owner, unitID, map[string]any{
		"event":    "dispatched",
		"assignee": assigneeName,
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 0},
			{"name": "plan-files", "value": 0},
			{"name": "plan-review-lines", "value": 0},
		},
	})
}

func originsFixedSubmit(t *testing.T, h *testkit.Harness, assignee *testkit.FakeSession, unitID, commit, base string) {
	t.Helper()
	recordLedgerEvent(t, h, assignee, unitID, map[string]any{
		"event":  "submitted",
		"commit": commit,
		"base":   base,
		"reason": "submitted by origins fixed test",
		"metrics": []map[string]any{
			{"name": "handled-items", "value": 1},
		},
	})
}

func originsFixedApprove(t *testing.T, h *testkit.Harness, owner *testkit.FakeSession, unitID, commit string) {
	t.Helper()
	recordLedgerEvent(t, h, owner, unitID, map[string]any{
		"event":  "approved",
		"commit": commit,
		"reason": "approved by origins fixed test",
	})
}

func originsFixedBoard(t *testing.T, h *testkit.Harness, project string, assignee *testkit.FakeSession, unitID, commit, base string) string {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	dir := repo.Path()
	segment := "train/main/fixed-" + unitID
	if _, err := repo.Git(dir, "branch", "-f", segment, commit); err != nil {
		t.Fatalf("creating segment branch %s: %v", segment, err)
	}
	repo.Push(dir, segment)
	recordLedgerEvent(t, h, assignee, unitID, map[string]any{
		"event":  "boarded",
		"branch": segment,
		"commit": commit,
		"base":   base,
	})
	return segment
}

func originsFixedLand(t *testing.T, h *testkit.Harness, project, segment string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	repo.Land(segment)
	refreshProject(t, h, project)
}

func originsFixedWaitLanded(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, unitID string) originsFixedShowOutput {
	t.Helper()
	var last originsFixedShowOutput
	for i := 0; i < 6; i++ {
		last = originsFixedShow(t, s, project, unitID)
		for _, ev := range last.Events {
			if ev.Event == "landed" {
				return last
			}
		}
		h.Clock().Advance(time.Minute)
		h.Settle()
	}
	t.Fatalf("unit %s did not record landed; events %+v", unitID, last.Events)
	return last
}

func originsFixedWaitTraceReady(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, unitID string) originsFixedShowOutput {
	t.Helper()
	var last originsFixedShowOutput
	for i := 0; i < 6; i++ {
		last = originsFixedShow(t, s, project, unitID)
		for _, tr := range last.OriginTraces {
			if tr.Current && tr.State == "ready" {
				return last
			}
		}
		h.Clock().Advance(time.Minute)
		h.Settle()
	}
	t.Fatalf("unit %s trace did not become ready; origin_traces %+v", unitID, last.OriginTraces)
	return last
}

func originsFixedCommitMatches(got, want string) bool {
	g := strings.ToLower(strings.TrimSpace(got))
	w := strings.ToLower(strings.TrimSpace(want))
	if len(g) < 7 || len(w) < 7 {
		return g == w
	}
	if len(g) > len(w) {
		g, w = w, g
	}
	return strings.HasPrefix(w, g)
}

func originsFixedShort(commit string) string {
	commit = strings.ToLower(commit)
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func originsFixedOriginAnomalies(list []scene.Anomaly, item string) []scene.Anomaly {
	out := make([]scene.Anomaly, 0)
	for _, a := range list {
		if strings.HasPrefix(a.Kind, "origin-") && (item == "" || a.Item == item) {
			out = append(out, a)
		}
	}
	return out
}

func originsFixedRequireNoOriginAnomalies(t *testing.T, list []scene.Anomaly, item, context string) {
	t.Helper()
	if got := originsFixedOriginAnomalies(list, item); len(got) != 0 {
		t.Fatalf("%s: origin anomalies for unit %q = %+v, want none", context, item, got)
	}
}

func originsFixedRequireOriginAnomaly(t *testing.T, list []scene.Anomaly, kind, item string, parts ...string) scene.Anomaly {
	t.Helper()
	a, ok := findAnomaly(list, kind, item)
	if !ok {
		t.Fatalf("anomalies %+v have no %s for unit %s", list, kind, item)
	}
	for _, part := range parts {
		if !strings.Contains(a.Text, part) {
			t.Fatalf("%s anomaly text %q does not contain %q", kind, a.Text, part)
		}
	}
	return a
}

func originsFixedRequireNoTrace(t *testing.T, show originsFixedShowOutput, label string) {
	t.Helper()
	if len(show.OriginTraces) != 0 {
		t.Fatalf("%s: origin_traces = %+v, want none", label, show.OriginTraces)
	}
}

func originsFixedContainsIntroducedItem(show originsFixedShowOutput, id int64) bool {
	if show.IntroducedBy == nil {
		return false
	}
	for _, it := range show.IntroducedBy.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}

// TestFixedOrigins covers the fixed L1 cases in rows 215 and 216 of design-testing.md.
func TestFixedOrigins(t *testing.T) {
	t.Run("row 215 upgrade task and unreadable sources", func(t *testing.T) {
		h := newStartedHarness(t, testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 5 * time.Minute
			c.Reconcile.Interval = 5 * time.Minute
			c.Reconcile.Grace = 10 * time.Minute
		}))
		const p = "origins215/app"
		const ownerName, assigneeName = "architect-215", "engineer-215"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)

		preUpgrade := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Pre-upgrade bug fix",
			Until: ledger.EventBoarded,
		})
		preUpgradeID, err := strconv.ParseInt(preUpgrade.ID, 10, 64)
		if err != nil {
			t.Fatalf("parsing pre-upgrade unit ID %q: %v", preUpgrade.ID, err)
		}
		originsFixedSetOriginsFrom(t, h, preUpgradeID)
		preUpgrade.To(ledger.EventLanded)
		if err := h.GitHub().ChangeIssue(p, preUpgrade.Issue, func(d *fakegithub.IssueDetail) {
			d.Type = "Bug"
		}); err != nil {
			t.Fatalf("setting pre-upgrade issue type: %v", err)
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 15*time.Minute, 5*time.Minute)
		showPre := originsFixedShow(t, owner, p, preUpgrade.ID)
		originsFixedRequireNoTrace(t, showPre, "pre-upgrade bug fix")
		list := listAnomalies(t, owner, p)
		originsFixedRequireNoOriginAnomalies(t, list, preUpgrade.ID, "pre-upgrade bug fix")

		taskUnit := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Task type unit",
			Until: ledger.EventBoarded,
		})
		taskUnit.To(ledger.EventLanded)
		if err := h.GitHub().ChangeIssue(p, taskUnit.Issue, func(d *fakegithub.IssueDetail) {
			d.Type = "Task"
		}); err != nil {
			t.Fatalf("setting task issue type: %v", err)
		}
		refreshProject(t, h, p)
		advanceChunks(t, h, 15*time.Minute, 5*time.Minute)
		showTask := originsFixedShow(t, owner, p, taskUnit.ID)
		originsFixedRequireNoTrace(t, showTask, "task unit")
		list = listAnomalies(t, owner, p)
		originsFixedRequireNoOriginAnomalies(t, list, taskUnit.ID, "task unit")

		const up = "origins215u/app"
		const outageOwnerName, outageAssigneeName = "architect-215u", "engineer-215u"
		outageOwner, _ := projectSessions(t, h, up, outageOwnerName, outageAssigneeName)
		originsFixedSetIssue(t, h, up, 91, "Origin writer for outage", "Task")
		originsFixedSetIssue(t, h, up, 92, "Outage bug fix with origin", "Bug")
		originsFixedSetIssue(t, h, up, 93, "Outage bug fix without origin", "Bug")
		refreshProject(t, h, up)

		holdPath, releasePath := originsFixedInstallGitShim(t)
		h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
		if err := os.WriteFile(holdPath, []byte("hold"), 0o600); err != nil {
			t.Fatalf("writing git outage marker: %v", err)
		}
		advanceChunks(t, h, 20*time.Minute, 5*time.Minute)
		if err := refreshProjectIgnoringFailure(t, h, up); err == nil {
			t.Fatalf("refreshing during the GitHub and git outage succeeded, want failure")
		} else {
			lower := strings.ToLower(err.Error())
			for _, source := range []string{"github", "remote", "clone"} {
				if !strings.Contains(lower, source) {
					t.Fatalf("outage refresh error %q does not mention %s", err, source)
				}
			}
		}

		origin := originsFixedCreateUnit(t, h, up, outageOwner, "Origin writer for outage", 91, nil)
		withOrigin := originsFixedCreateUnit(t, h, up, outageOwner, "Outage bug fix with origin", 92,
			map[string]any{"items": []string{origin.ID}})
		withoutOrigin := originsFixedCreateUnit(t, h, up, outageOwner, "Outage bug fix without origin", 93, nil)
		showWithOrigin := originsFixedShow(t, outageOwner, up, withOrigin.ID)
		if !originsFixedContainsIntroducedItem(showWithOrigin, origin.ItemID) {
			t.Fatalf("introduced_by after registration during outage = %+v, want unit %d", showWithOrigin.IntroducedBy, origin.ItemID)
		}
		originsFixedRequireNoTrace(t, showWithOrigin, "with-origin outage unit")

		advanceChunks(t, h, 20*time.Minute, 5*time.Minute)
		list = listAnomalies(t, outageOwner, up)
		originsFixedRequireNoOriginAnomalies(t, list, withoutOrigin.ID, "while GitHub is unreadable")
		originsFixedRequireNoOriginAnomalies(t, list, withOrigin.ID, "while GitHub is unreadable")

		h.GitHub().Fail(fakegithub.Fault{})
		if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
			t.Fatalf("writing git recovery marker: %v", err)
		}
		refreshProject(t, h, up)
		advanceChunks(t, h, 20*time.Minute, 5*time.Minute)
		list = listAnomalies(t, outageOwner, up)
		unrecorded := originsFixedRequireOriginAnomaly(t, list, "origin-unrecorded", withoutOrigin.ID,
			fmt.Sprintf("Unit %s (%s#%d %s)", withoutOrigin.ID, up, 93, "Outage bug fix without origin"),
			"bug-fix unit has no introduced-by record")
		requireRecipients(t, unrecorded.Recipients, outageOwnerName)
		originsFixedRequireNoOriginAnomalies(t, list, withOrigin.ID, "after GitHub recovers")
		showRecovered := originsFixedShow(t, outageOwner, up, withOrigin.ID)
		if !originsFixedContainsIntroducedItem(showRecovered, origin.ItemID) {
			t.Fatalf("introduced_by after recovery = %+v, want unit %d", showRecovered.IntroducedBy, origin.ItemID)
		}
	})

	t.Run("row 216 withdrawn origins and conflict", func(t *testing.T) {
		h := newStartedHarness(t, longPollConfig(10*time.Minute))

		t.Run("unrecorded is cleared when withdrawn", func(t *testing.T) {
			const p = "origins216a/app"
			const ownerName, assigneeName = "architect-216a", "engineer-216a"
			owner, _ := projectSessions(t, h, p, ownerName, assigneeName)
			unit := originsFixedNewUnit(t, h, p, owner, "Unrecorded bug fix", "Bug", 1, nil)
			refreshProject(t, h, p)

			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list := listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "origin grace first check")
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "origin grace before due")
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			raised := originsFixedRequireOriginAnomaly(t, list, "origin-unrecorded", unit.ID,
				fmt.Sprintf("Unit %s (%s#%d %s)", unit.ID, p, unit.Issue, unit.Title),
				"bug-fix unit has no introduced-by record")
			requireRecipients(t, raised.Recipients, ownerName)

			recordLedgerEvent(t, h, owner, unit.ID, map[string]any{
				"event": "withdrawn",
				"note":  "withdrawn before recording introduced_by",
			})
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "after withdrawal")
		})

		t.Run("unknown is cleared when withdrawn", func(t *testing.T) {
			const p = "origins216b/app"
			const ownerName, assigneeName = "architect-216b", "engineer-216b"
			owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
			const unknownReason = "logs incomplete"
			unit := originsFixedNewUnit(t, h, p, owner, "Unknown-origin bug fix", "Bug", 1,
				map[string]any{"unknown": unknownReason})
			showUnknown := originsFixedShow(t, owner, p, unit.ID)
			if showUnknown.IntroducedBy == nil || showUnknown.IntroducedBy.Unknown != unknownReason {
				t.Fatalf("introduced_by = %+v, want unknown %q", showUnknown.IntroducedBy, unknownReason)
			}
			originsFixedDispatch(t, h, owner, assigneeName, unit.ID)
			commit, base := originsFixedStartBranch(t, h, p, "feature/216-unknown", map[string]string{
				"unknown.txt": "unknown\n",
			})
			recordLedgerEvent(t, h, assignee, unit.ID, map[string]any{
				"event":  "started",
				"branch": "feature/216-unknown",
			})
			originsFixedSubmit(t, h, assignee, unit.ID, commit, base)
			refreshProject(t, h, p)

			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list := listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "unknown origin grace first check")
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			raised := originsFixedRequireOriginAnomaly(t, list, "origin-unknown", unit.ID,
				fmt.Sprintf("Unit %s (%s#%d %s)", unit.ID, p, unit.Issue, unit.Title),
				"submitted while introduced-by is unknown: "+unknownReason)
			requireRecipients(t, raised.Recipients, ownerName)

			recordLedgerEvent(t, h, owner, unit.ID, map[string]any{
				"event": "withdrawn",
				"note":  "withdrawn while introduced-by is unknown",
			})
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "after withdrawal")
		})

		t.Run("unrecorded withdrawn during grace is never raised", func(t *testing.T) {
			const p = "origins216d/app"
			const ownerName, assigneeName = "architect-216d", "engineer-216d"
			owner, _ := projectSessions(t, h, p, ownerName, assigneeName)
			unit := originsFixedNewUnit(t, h, p, owner, "Unrecorded bug fix withdrawn in grace", "Bug", 1, nil)
			refreshProject(t, h, p)

			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list := listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "origin grace before withdrawal")
			recordLedgerEvent(t, h, owner, unit.ID, map[string]any{
				"event": "withdrawn",
				"note":  "withdrawn during origin grace period",
			})
			advanceChunks(t, h, 20*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "after withdrawal during grace")
		})

		t.Run("unknown withdrawn during grace is never raised", func(t *testing.T) {
			const p = "origins216e/app"
			const ownerName, assigneeName = "architect-216e", "engineer-216e"
			owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
			const unknownReason = "logs incomplete"
			unit := originsFixedNewUnit(t, h, p, owner, "Unknown-origin bug fix withdrawn in grace", "Bug", 1,
				map[string]any{"unknown": unknownReason})
			originsFixedDispatch(t, h, owner, assigneeName, unit.ID)
			commit, base := originsFixedStartBranch(t, h, p, "feature/216-unknown-grace", map[string]string{
				"unknown.txt": "unknown\n",
			})
			recordLedgerEvent(t, h, assignee, unit.ID, map[string]any{
				"event":  "started",
				"branch": "feature/216-unknown-grace",
			})
			originsFixedSubmit(t, h, assignee, unit.ID, commit, base)
			refreshProject(t, h, p)

			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list := listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "unknown origin grace before withdrawal")
			recordLedgerEvent(t, h, owner, unit.ID, map[string]any{
				"event": "withdrawn",
				"note":  "withdrawn while introduced-by is unknown during grace",
			})
			advanceChunks(t, h, 20*time.Minute, 5*time.Minute)
			list = listAnomalies(t, owner, p)
			originsFixedRequireNoOriginAnomalies(t, list, unit.ID, "after withdrawal during grace")
		})

		t.Run("conflict remains after reopen and withdrawal", func(t *testing.T) {
			const p = "origins216c/app"
			const ownerName, assigneeName = "architect-216c", "engineer-216c"
			owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)

			writer := originsFixedNewUnit(t, h, p, owner, "Writer unit", "Task", 1, nil)
			originsFixedDispatch(t, h, owner, assigneeName, writer.ID)
			writerCommit, writerBase := originsFixedStartBranch(t, h, p, "feature/216-writer", map[string]string{
				"shared.txt": "one\ntwo\nthree\n",
			})
			recordLedgerEvent(t, h, assignee, writer.ID, map[string]any{
				"event":  "started",
				"branch": "feature/216-writer",
			})
			originsFixedSubmit(t, h, assignee, writer.ID, writerCommit, writerBase)
			originsFixedApprove(t, h, owner, writer.ID, writerCommit)
			writerSegment := originsFixedBoard(t, h, p, assignee, writer.ID, writerCommit, writerBase)
			originsFixedLand(t, h, p, writerSegment)
			originsFixedWaitLanded(t, h, owner, p, writer.ID)

			wrongOrigin := originsFixedNewUnit(t, h, p, owner, "Wrong origin unit", "Task", 2, nil)
			fixUnit := originsFixedNewUnit(t, h, p, owner, "Conflicting bug fix", "Bug", 3,
				map[string]any{"items": []string{wrongOrigin.ID}})
			refreshProject(t, h, p)

			originsFixedDispatch(t, h, owner, assigneeName, fixUnit.ID)
			fixCommit, fixBase := originsFixedStartBranch(t, h, p, "feature/216-conflict", map[string]string{
				"shared.txt": "one\nTWO\nthree\n",
			})
			if !originsFixedCommitMatches(fixBase, writerCommit) {
				t.Fatalf("fix branch base = %s, want writer commit %s", fixBase, writerCommit)
			}
			recordLedgerEvent(t, h, assignee, fixUnit.ID, map[string]any{
				"event":  "started",
				"branch": "feature/216-conflict",
			})
			originsFixedSubmit(t, h, assignee, fixUnit.ID, fixCommit, fixBase)
			originsFixedApprove(t, h, owner, fixUnit.ID, fixCommit)
			fixSegment := originsFixedBoard(t, h, p, assignee, fixUnit.ID, fixCommit, fixBase)
			originsFixedLand(t, h, p, fixSegment)
			originsFixedWaitLanded(t, h, owner, p, fixUnit.ID)
			show := originsFixedWaitTraceReady(t, h, owner, p, fixUnit.ID)

			if len(show.OriginTraces) != 1 {
				t.Fatalf("origin_traces = %+v, want one ready trace", show.OriginTraces)
			}
			trace := show.OriginTraces[0]
			if !trace.Current || trace.State != "ready" {
				t.Fatalf("trace = %+v, want current ready", trace)
			}
			if len(trace.Fixes) == 0 || !originsFixedCommitMatches(trace.Fixes[0].Commit, fixCommit) {
				t.Fatalf("trace fixes = %+v, want fix commit %s", trace.Fixes, fixCommit)
			}
			if len(trace.Units) != 1 || trace.Units[0].Item.ID != writer.ItemID || trace.Units[0].Lines == 0 {
				t.Fatalf("trace units = %+v, want writer unit %d with lines", trace.Units, writer.ItemID)
			}
			if len(trace.Units[0].Commits) == 0 || !originsFixedCommitMatches(trace.Units[0].Commits[0].Commit, writerCommit) {
				t.Fatalf("trace writer commits = %+v, want writer commit %s", trace.Units[0].Commits, writerCommit)
			}

			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			list := listAnomalies(t, owner, p)
			writerDesc := fmt.Sprintf("Unit %s (%s#%d %s)", writer.ID, p, writer.Issue, writer.Title)
			wrongDesc := fmt.Sprintf("Unit %s (%s#%d %s)", wrongOrigin.ID, p, wrongOrigin.Issue, wrongOrigin.Title)
			fixDesc := fmt.Sprintf("Unit %s (%s#%d %s)", fixUnit.ID, p, fixUnit.Issue, fixUnit.Title)
			conflict := originsFixedRequireOriginAnomaly(t, list, "origin-conflict", fixUnit.ID,
				fixDesc,
				"introduced by "+wrongDesc,
				"code trace of fix "+originsFixedShort(fixCommit),
				fmt.Sprintf("%d lines from %s of %s", trace.Units[0].Lines, originsFixedShort(writerCommit), writerDesc))
			requireRecipients(t, conflict.Recipients, ownerName)
			firstID := conflict.ID

			recordLedgerEvent(t, h, owner, fixUnit.ID, map[string]any{
				"event": "reopened",
				"note":  "reopened after landing",
			})
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			afterReopen := listAnomalies(t, owner, p)
			reopened, ok := findAnomaly(afterReopen, "origin-conflict", fixUnit.ID)
			if !ok || reopened.ID != firstID {
				t.Fatalf("origin-conflict after reopen = %+v (ok=%v), want id %d kept", reopened, ok, firstID)
			}

			recordLedgerEvent(t, h, owner, fixUnit.ID, map[string]any{
				"event": "withdrawn",
				"note":  "withdrawn after reopening",
			})
			advanceChunks(t, h, 5*time.Minute, 5*time.Minute)
			afterWithdraw := listAnomalies(t, owner, p)
			conflictAfterWithdraw := originsFixedRequireOriginAnomaly(t, afterWithdraw, "origin-conflict", fixUnit.ID,
				fixDesc,
				"introduced by "+wrongDesc,
				"code trace of fix "+originsFixedShort(fixCommit),
				fmt.Sprintf("%d lines from %s of %s", trace.Units[0].Lines, originsFixedShort(writerCommit), writerDesc))
			if conflictAfterWithdraw.ID != firstID {
				t.Fatalf("origin-conflict after withdrawal id = %d, want %d", conflictAfterWithdraw.ID, firstID)
			}
			showAfter := originsFixedShow(t, owner, p, fixUnit.ID)
			if len(showAfter.OriginTraces) != 1 || !showAfter.OriginTraces[0].Current || showAfter.OriginTraces[0].State != "ready" {
				t.Fatalf("origin_traces after withdrawal = %+v, want current ready trace", showAfter.OriginTraces)
			}
		})
	})
}
