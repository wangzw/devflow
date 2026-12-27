package anomalies

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

type dismissOutput struct {
	Dismissed []int64 `json:"dismissed"`
	Gone      []int64 `json:"gone"`
}

type showDecisionsOutput struct {
	Decisions []struct {
		ID       int64    `json:"id"`
		Question string   `json:"question"`
		Options  []string `json:"options"`
		Reason   string   `json:"reason"`
		Choice   string   `json:"choice"`
		By       string   `json:"by"`
	} `json:"decisions"`
}

func refreshProjectIgnoringFailure(t *testing.T, h *testkit.Harness, project string) error {
	t.Helper()
	h.Settle()
	ext := testkit.Resolve[external.Service](h)
	return ext.Refresh(context.Background(), projectID(t, h, project))
}

// TestReconcileWalkthrough walks every row of the design-reconcile.md
// walkthrough table in one test, asserting the visible anomaly list and
// anomaly notifications at each row.
func TestReconcileWalkthrough(t *testing.T) {
	h := newStartedHarness(t, fiveMinuteConfig(20*time.Minute))
	h.Register(projectA)
	owner := sessionFor(h, projectA, ownerName)
	assignee := sessionFor(h, projectA, assigneeName)
	ownerMail := newMailbox(owner)
	engMail := newMailbox(assignee)

	u := scene.NewUnit(t, h, projectA, owner, assignee, scene.Options{
		Title: "Reconcile walkthrough unit",
		Until: ledger.EventBoarded,
	})
	finishUnitWorkItems(t, h, assignee, projectA, u.ID, ledger.EventCompleted)
	repo := h.Repo(projectA)
	landKeepingWorkBranch(t, h, projectA, u)
	if issue := issueFor(t, h, projectA, u.Issue); issue.State != "open" {
		t.Fatalf("unit issue state after landing = %q, want open", issue.State)
	}
	if out, err := repo.Git(repo.Path(), "branch", "--list", u.Branch); err != nil || out == "" {
		t.Fatalf("work branch %s missing after landing (out=%q, err=%v)", u.Branch, out, err)
	}
	if got := listAnomalies(t, owner, projectA); len(got) != 0 {
		t.Fatalf("anomalies right after landing = %+v, want none", got)
	}
	requireNoAnomalyNotices(t, h, ownerMail, engMail)

	t.Run("first check watches issue and branch", func(t *testing.T) {
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("anomalies in grace period = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
	})

	t.Run("branch removed before grace expires", func(t *testing.T) {
		deleteBranch(t, h, repo, repo.Path(), u.Branch)
		refreshProject(t, h, projectA)
		advanceChunks(t, h, 6*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("anomalies after branch removal = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
	})

	var (
		issueOpenID    int64
		issueOpenText  string
		issueOpenSince time.Time
	)
	t.Run("issue left open raised after grace", func(t *testing.T) {
		advanceChunks(t, h, 14*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, projectA)
		if len(got) != 1 || got[0].Kind != "issue-left-open" || got[0].Item != u.ID {
			t.Fatalf("anomalies after grace = %+v, want one issue-left-open for item %s", got, u.ID)
		}
		requireRecipients(t, got[0].Recipients, assigneeName)
		issueOpenID = got[0].ID
		issueOpenText = got[0].Text
		issueOpenSince = got[0].Since
		if notice := requireAnomalyNotice(t, engMail.anomalies(t, h), issueOpenID, []string{assigneeName}); notice.Item == nil || fmt.Sprint(notice.Item.ID) != u.ID {
			t.Fatalf("issue-left-open notice item = %+v, want item %s", notice.Item, u.ID)
		}
		if extra := ownerMail.anomalies(t, h); len(extra) != 0 {
			t.Fatalf("owner got unexpected anomaly notices: %+v", extra)
		}
	})

	var unreadableID int64
	t.Run("github outage and freeze", func(t *testing.T) {
		h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
		advanceChunks(t, h, time.Minute, 14*time.Minute)
		_ = refreshProjectIgnoringFailure(t, h, projectA)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 1 || got[0].ID != issueOpenID {
			t.Fatalf("anomalies after one failed read = %+v, want only issue-left-open %d", got, issueOpenID)
		}
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 1 || got[0].ID != issueOpenID {
			t.Fatalf("anomalies after two failed reads = %+v, want only issue-left-open %d", got, issueOpenID)
		}
		advanceChunks(t, h, time.Minute, 14*time.Minute)
		_ = refreshProjectIgnoringFailure(t, h, projectA)
		advanceChunks(t, h, 4*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 1 || got[0].ID != issueOpenID {
			t.Fatalf("anomalies while only two reads failed = %+v, want only issue-left-open %d", got, issueOpenID)
		}
		advanceChunks(t, h, time.Minute, 14*time.Minute)
		advanceChunks(t, h, 4*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, projectA)
		unreadable := requireAnomaly(t, got, "external-unreadable", "", "GitHub")
		unreadableID = unreadable.ID
		if unreadableID == issueOpenID {
			t.Fatalf("outage anomaly reused issue-left-open ID %d", issueOpenID)
		}
		requireRecipients(t, unreadable.Recipients, ownerName)
		frozen := requireAnomaly(t, got, "issue-left-open", u.ID, "")
		if frozen.ID != issueOpenID || frozen.Text != issueOpenText || !frozen.Since.Equal(issueOpenSince) {
			t.Fatalf("issue-left-open changed while frozen: got %+v, want ID %d text %q since %s", frozen, issueOpenID, issueOpenText, issueOpenSince)
		}
		requireAnomalyNotice(t, ownerMail.anomalies(t, h), unreadableID, []string{ownerName})
		if notices := engMail.anomalies(t, h); len(notices) != 0 {
			t.Fatalf("assignee got unexpected anomaly notices during outage: %+v", notices)
		}
	})

	t.Run("close unread and recover", func(t *testing.T) {
		setIssueClosed(t, h, projectA, u.Issue)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, projectA)
		frozen := requireAnomaly(t, got, "issue-left-open", u.ID, "")
		if frozen.ID != issueOpenID || frozen.Text != issueOpenText || !frozen.Since.Equal(issueOpenSince) {
			t.Fatalf("issue-left-open changed while issue closed unread: got %+v, want unchanged %d", frozen, issueOpenID)
		}
		if !containsID(anomalyIDs(got), unreadableID) {
			t.Fatalf("anomalies while github unreadable = %+v, want %d and %d", got, issueOpenID, unreadableID)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
		h.GitHub().Fail(fakegithub.Fault{})
		refreshProject(t, h, projectA)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("anomalies after recovery = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
	})

	var reopenedID int64
	t.Run("reopen watched then raised", func(t *testing.T) {
		setIssueReopened(t, h, projectA, u.Issue, false)
		refreshProject(t, h, projectA)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("issue-reopened visible in grace period: %+v", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
		advanceChunks(t, h, 14*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("issue-reopened visible before grace: %+v", got)
		}
		advanceChunks(t, h, 6*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, projectA)
		if len(got) != 1 || got[0].Kind != "issue-reopened" || got[0].Item != u.ID {
			t.Fatalf("anomalies after reopen grace = %+v, want one issue-reopened", got)
		}
		requireRecipients(t, got[0].Recipients, ownerName)
		reopenedID = got[0].ID
		requireAnomalyNotice(t, ownerMail.anomalies(t, h), reopenedID, []string{ownerName})
		if notices := engMail.anomalies(t, h); len(notices) != 0 {
			t.Fatalf("assignee got unexpected reopen notices: %+v", notices)
		}
	})

	t.Run("dismiss and stay dismissed", func(t *testing.T) {
		var out dismissOutput
		callRaw(t, owner, "reconcile.dismiss", map[string]any{
			"ids":    []int64{reopenedID},
			"reason": "the user only added information",
		}, true, &out)
		if len(out.Dismissed) != 1 || out.Dismissed[0] != reopenedID || len(out.Gone) != 0 {
			t.Fatalf("dismiss response = %+v, want dismissed [%d]", out, reopenedID)
		}
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("anomalies after dismiss = %+v, want none", got)
		}
		var show showDecisionsOutput
		callRaw(t, owner, "ledger.show", map[string]any{"project": projectA, "item": u.ID}, false, &show)
		if len(show.Decisions) != 1 || show.Decisions[0].Reason != "the user only added information" || show.Decisions[0].By != ownerName {
			t.Fatalf("decisions after dismiss = %+v, want one reason by %s", show.Decisions, ownerName)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("anomalies on later checks after dismiss = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
	})

	t.Run("reopen time changes creates a new row", func(t *testing.T) {
		setIssueReopened(t, h, projectA, u.Issue, true)
		refreshProject(t, h, projectA)
		advanceChunks(t, h, 5*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("new issue-reopened visible in grace period: %+v", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail, engMail)
		advanceChunks(t, h, 14*time.Minute, 14*time.Minute)
		if got := listAnomalies(t, owner, projectA); len(got) != 0 {
			t.Fatalf("new issue-reopened visible before grace: %+v", got)
		}
		advanceChunks(t, h, 6*time.Minute, 14*time.Minute)
		got := listAnomalies(t, owner, projectA)
		if len(got) != 1 || got[0].Kind != "issue-reopened" || got[0].Item != u.ID {
			t.Fatalf("anomalies after second reopen grace = %+v, want one issue-reopened", got)
		}
		if got[0].ID == reopenedID {
			t.Fatalf("new issue-reopened reused dismissed anomaly ID %d", reopenedID)
		}
		requireRecipients(t, got[0].Recipients, ownerName)
		requireAnomalyNotice(t, ownerMail.anomalies(t, h), got[0].ID, []string{ownerName})
		if notices := engMail.anomalies(t, h); len(notices) != 0 {
			t.Fatalf("assignee got unexpected second reopen notices: %+v", notices)
		}
	})
}

func requireNoAnomalyNotices(t *testing.T, h *testkit.Harness, boxes ...*mailbox) {
	t.Helper()
	for _, box := range boxes {
		if notes := box.anomalies(t, h); len(notes) != 0 {
			t.Fatalf("unexpected anomaly notifications: %+v", notes)
		}
	}
}
