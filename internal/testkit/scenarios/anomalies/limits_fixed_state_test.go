package anomalies

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"

	"gorm.io/gorm"
)

func startFixedLimitsStateHarness(t *testing.T, rulesPath string, reconcileEvery time.Duration) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithRules(rulesPath),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 48 * time.Hour
			c.Reconcile.Interval = reconcileEvery
			c.Reconcile.Grace = 10 * time.Minute
		}),
	)
	h.Start()
	h.Settle()
	return h
}

type limitsStateShownSize struct {
	State string `json:"state"`
	Code  *struct {
		Added   int `json:"added"`
		Deleted int `json:"deleted"`
	} `json:"code"`
}

type limitsStateShownEvent struct {
	ID      int64                 `json:"id"`
	Event   string                `json:"event"`
	Size    *limitsStateShownSize `json:"size"`
	Metrics map[string]float64    `json:"metrics"`
}

type limitsStateShowOutput struct {
	Item struct {
		ID int64 `json:"id"`
	} `json:"item"`
	Children []struct {
		ID int64 `json:"id"`
	} `json:"children"`
	Events []limitsStateShownEvent `json:"events"`
}

func limitsStateShow(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, item string) limitsStateShowOutput {
	t.Helper()
	var out limitsStateShowOutput
	callRaw(t, s, "ledger.show", map[string]any{"project": project, "item": item}, false, &out)
	return out
}

func limitsStateCount(t *testing.T, show limitsStateShowOutput, want int) {
	t.Helper()
	if len(show.Children) != want {
		t.Fatalf("unit %d has %d children, want %d", show.Item.ID, len(show.Children), want)
	}
}

func limitsStateLastEvent(t *testing.T, show limitsStateShowOutput, event string) limitsStateShownEvent {
	t.Helper()
	for i := len(show.Events) - 1; i >= 0; i-- {
		if show.Events[i].Event == event {
			return show.Events[i]
		}
	}
	t.Fatalf("ledger.show events %+v have no %s event", show.Events, event)
	return limitsStateShownEvent{}
}

func limitsStateEventByID(t *testing.T, show limitsStateShowOutput, id int64) limitsStateShownEvent {
	t.Helper()
	for _, e := range show.Events {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("ledger.show events %+v have no event %d", show.Events, id)
	return limitsStateShownEvent{}
}

func limitsStateRequireSize(t *testing.T, show limitsStateShowOutput, eventID int64, state string, lines int) {
	t.Helper()
	e := limitsStateEventByID(t, show, eventID)
	if e.Size == nil {
		t.Fatalf("event %d has no size, want %s", eventID, state)
	}
	if e.Size.State != state {
		t.Fatalf("event %d size state = %q, want %q", eventID, e.Size.State, state)
	}
	if lines < 0 {
		return
	}
	if e.Size.Code == nil {
		t.Fatalf("event %d ready size has no code lines", eventID)
	}
	if got := e.Size.Code.Added + e.Size.Code.Deleted; got != lines {
		t.Fatalf("event %d code lines = %d, want %d", eventID, got, lines)
	}
}

func limitsStateCreateItems(t *testing.T, h *testkit.Harness, project string, s *testkit.FakeSession, unit string, count int) []string {
	t.Helper()
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		ids = append(ids, createLedgerItem(t, h, project, s, map[string]any{
			"kind":   "work-item",
			"title":  fmt.Sprintf("Work item %d", i+1),
			"parent": unit,
		}))
	}
	return ids
}

func limitsStateMetrics(items int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": 0},
		{"name": "plan-files", "value": 0},
		{"name": "plan-review-lines", "value": 0},
	}
}

func limitsStateReplan(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, unit string, items int, note string) int64 {
	t.Helper()
	out := recordLedgerEvent(t, h, s, unit, map[string]any{
		"event":   "replanned",
		"note":    note,
		"reason":  note,
		"metrics": limitsStateMetrics(items),
	})
	if len(out.Records) != 1 || out.Records[0].EventID <= 0 {
		t.Fatalf("ledger.record replanned returned %+v, want one event", out)
	}
	return out.Records[0].EventID
}

func limitsStateOverLimits(list []scene.Anomaly, item string) []scene.Anomaly {
	out := make([]scene.Anomaly, 0, 1)
	for _, a := range list {
		if a.Kind == "over-limit" && a.Item == item {
			out = append(out, a)
		}
	}
	return out
}

func limitsStateCode(lines int) string {
	return strings.Repeat("value := 1\n", lines)
}

func limitsStateUnitDesc(project string, issue int, _, title string) string {
	return fmt.Sprintf("Unit %s#%d (%s)", project, issue, title)
}

func limitsStatePlanText(project string, issue int, unit, title string, count int, source string, eventID int64) string {
	return fmt.Sprintf("%s: plan has %d work items; limit 7 (%s, event %d)",
		limitsStateUnitDesc(project, issue, unit, title), count, source, eventID)
}

func limitsStateSubmittedText(project string, issue int, unit, title string, lines int, eventID int64) string {
	return fmt.Sprintf("%s: submission changed %d lines of code; limit 3000 (submitted, event %d)",
		limitsStateUnitDesc(project, issue, unit, title), lines, eventID)
}

func limitsStateLand(t *testing.T, u *scene.Unit) {
	t.Helper()
	for _, event := range []ledger.Event{
		ledger.EventStarted,
		ledger.EventSubmitted,
		ledger.EventApproved,
		ledger.EventBoarded,
		ledger.EventLanded,
	} {
		u.To(event)
	}
}

func limitsStateFlowSeq(t *testing.T, h *testkit.Harness, project string) int64 {
	t.Helper()
	var seq int64
	pid := projectID(t, h, project)
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(`SELECT seq FROM reconcile_positions WHERE name = ? AND project_id = ?`, "flow", pid).Scan(&seq).Error
	})
	if err != nil {
		t.Fatalf("reading flow position for %q: %v", project, err)
	}
	return seq
}

func limitsStateNotifications(t *testing.T, s *testkit.FakeSession, after int64) []testkit.Notification {
	t.Helper()
	var out []testkit.Notification
	cursor := after
	for {
		args := map[string]any{}
		if cursor != 0 {
			args["after"] = cursor
		}
		var list testkit.NotificationList
		callRaw(t, s, "notify.events", args, false, &list)
		out = append(out, list.Notifications...)
		if !list.More {
			break
		}
		if list.Last <= cursor {
			t.Fatalf("notify.events reported more after %d but last is %d", cursor, list.Last)
		}
		cursor = list.Last
	}
	return out
}

func limitsStateFetchAnomalies(t *testing.T, s *testkit.FakeSession, after int64) ([]testkit.Notification, int64) {
	t.Helper()
	got := limitsStateNotifications(t, s, after)
	next := after
	out := make([]testkit.Notification, 0, len(got))
	for _, n := range got {
		if n.Number > next {
			next = n.Number
		}
		if n.Event == "anomaly" {
			out = append(out, n)
		}
	}
	return out, next
}

func installFixedLimitsNumstatHold(t *testing.T) (stopPath, releasePath, arrivedPath string) {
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
	releasePath = filepath.Join(dir, "release")
	arrivedPath = filepath.Join(dir, "arrived")
	script := `#!/bin/sh
is_numstat=0
for arg in "$@"; do
  if [ "$arg" = "--numstat" ]; then
    is_numstat=1
    break
  fi
done
if [ "$is_numstat" = 1 ] && [ -e ` + shellQuote(stopPath) + ` ] && [ ! -e ` + shellQuote(releasePath) + ` ]; then
  : > ` + shellQuote(arrivedPath) + `
  i=0
  while [ -e ` + shellQuote(stopPath) + ` ] && [ ! -e ` + shellQuote(releasePath) + ` ] && [ "$i" -lt 12000 ]; do
    sleep 0.05
    i=$((i + 1))
  done
fi
exec ` + shellQuote(absGit) + ` "$@"
`
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("writing git shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return stopPath, releasePath, arrivedPath
}

func limitsStateRulesWithoutLimits(t *testing.T) string {
	t.Helper()
	path := relaxedDispatchRulesFile(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading copied rules: %v", err)
	}
	text := string(data)
	const marker = "\n# Size limits for a unit"
	idx := strings.Index(text, marker)
	if idx < 0 {
		t.Fatalf("rules file does not contain the limits section marker")
	}
	if err := os.WriteFile(path, []byte(text[:idx+1]), 0o600); err != nil {
		t.Fatalf("writing rules without limits: %v", err)
	}
	return path
}

// TestFixedLimitsState checks that landing clears over-limit rows while a
// dismissed row stays dismissed on redispatch, that a pending submission size
// freezes the submitted limit until ready, and that the first limits check
// after an upgrade skips older events until a later plan change.
func TestFixedLimitsState(t *testing.T) {
	t.Run("landing clears over-limit and reopen raises only the unit without a dismissal", func(t *testing.T) {
		h := startFixedLimitsStateHarness(t, copyRulesFile(t), 5*time.Minute)
		const p = "limits204/app"
		const ownerName, assigneeName = "architect-204", "engineer-204"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
		ownerMail := newMailbox(owner)

		const titleA, titleB = "Unit A nine items", "Unit B ten items"
		uA := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             titleA,
			PlanDeclaredItems: 9,
		})
		_ = limitsStateCreateItems(t, h, p, owner, uA.ID, 9)
		finishUnitWorkItems(t, h, assignee, p, uA.ID, ledger.EventCompleted)
		uA.To(ledger.EventDispatched)
		showA := limitsStateShow(t, h, owner, p, uA.ID)
		limitsStateCount(t, showA, 9)
		dispatchA := limitsStateLastEvent(t, showA, "dispatched").ID

		uB := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             titleB,
			PlanDeclaredItems: 10,
		})
		_ = limitsStateCreateItems(t, h, p, owner, uB.ID, 10)
		finishUnitWorkItems(t, h, assignee, p, uB.ID, ledger.EventCompleted)
		uB.To(ledger.EventDispatched)
		showB := limitsStateShow(t, h, owner, p, uB.ID)
		limitsStateCount(t, showB, 10)
		dispatchB := limitsStateLastEvent(t, showB, "dispatched").ID

		h.Elapse(5 * time.Minute)
		list := listAnomalies(t, owner, p)
		overA := limitsStateOverLimits(list, uA.ID)
		overB := limitsStateOverLimits(list, uB.ID)
		if len(overA) != 1 || len(overB) != 1 {
			t.Fatalf("over-limit anomalies after dispatch = A:%+v B:%+v, want one for each", overA, overB)
		}
		wantA := limitsStatePlanText(p, uA.Issue, uA.ID, titleA, 9, "dispatched", dispatchA)
		wantB := limitsStatePlanText(p, uB.Issue, uB.ID, titleB, 10, "dispatched", dispatchB)
		if overA[0].Text != wantA || overB[0].Text != wantB {
			t.Fatalf("dispatch over-limit texts = A:%q B:%q, want %q and %q", overA[0].Text, overB[0].Text, wantA, wantB)
		}
		requireRecipients(t, overA[0].Recipients, ownerName)
		requireRecipients(t, overB[0].Recipients, ownerName)
		firstA, firstB := overA[0], overB[0]
		notes := ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, firstA.ID) || !containsID(notes[0].Anomalies, firstB.ID) {
			t.Fatalf("owner anomaly notices after dispatch = %+v, want one with both %d and %d", notes, firstA.ID, firstB.ID)
		}
		requireRecipients(t, notes[0].Recipients, ownerName)

		var dismissed dismissOutput
		callRaw(t, owner, "reconcile.dismiss", map[string]any{
			"ids":    []int64{firstB.ID},
			"reason": "ten work items are needed for the migration",
		}, true, &dismissed)
		if len(dismissed.Dismissed) != 1 || dismissed.Dismissed[0] != firstB.ID || len(dismissed.Gone) != 0 {
			t.Fatalf("dismiss response = %+v, want dismissed [%d]", dismissed, firstB.ID)
		}
		list = listAnomalies(t, owner, p)
		if got := limitsStateOverLimits(list, uA.ID); len(got) != 1 || got[0].ID != firstA.ID {
			t.Fatalf("over-limit anomalies for A after dismissing B = %+v, want %d", got, firstA.ID)
		}
		if got := limitsStateOverLimits(list, uB.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies for B after dismiss = %+v, want none", got)
		}

		limitsStateLand(t, uA)
		limitsStateLand(t, uB)
		h.Elapse(5 * time.Minute)
		list = listAnomalies(t, owner, p)
		if got := limitsStateOverLimits(list, uA.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies for A after landing = %+v, want none", got)
		}
		if got := limitsStateOverLimits(list, uB.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies for B after landing = %+v, want none", got)
		}
		requireNoAnomalyNotices(t, h, ownerMail)

		for _, u := range []*scene.Unit{uA, uB} {
			u.To(ledger.EventReopened)
			u.To(ledger.EventDispatched)
		}
		showA = limitsStateShow(t, h, owner, p, uA.ID)
		limitsStateCount(t, showA, 9)
		redispatchA := limitsStateLastEvent(t, showA, "dispatched")
		dispatchA2 := redispatchA.ID
		if dispatchA2 == dispatchA {
			t.Fatalf("A redispatch event ID = %d, want a new dispatch event", dispatchA2)
		}
		if got := redispatchA.Metrics["plan-declared-items"]; got != 9 {
			t.Fatalf("A redispatch plan-declared-items = %v, want 9", got)
		}
		showB = limitsStateShow(t, h, owner, p, uB.ID)
		limitsStateCount(t, showB, 10)
		redispatchB := limitsStateLastEvent(t, showB, "dispatched")
		dispatchB2 := redispatchB.ID
		if dispatchB2 == dispatchB {
			t.Fatalf("B redispatch event ID = %d, want a new dispatch event", dispatchB2)
		}
		if got := redispatchB.Metrics["plan-declared-items"]; got != 10 {
			t.Fatalf("B redispatch plan-declared-items = %v, want 10", got)
		}

		h.Elapse(5 * time.Minute)
		list = listAnomalies(t, owner, p)
		overA = limitsStateOverLimits(list, uA.ID)
		if len(overA) != 1 {
			t.Fatalf("over-limit anomalies for A after redispatch = %+v, want one", overA)
		}
		if overA[0].ID == firstA.ID {
			t.Fatalf("A over-limit after redispatch reused anomaly ID %d", firstA.ID)
		}
		wantA = limitsStatePlanText(p, uA.Issue, uA.ID, titleA, 9, "dispatched", dispatchA2)
		if overA[0].Text != wantA {
			t.Fatalf("A redispatch over-limit text = %q, want %q", overA[0].Text, wantA)
		}
		requireRecipients(t, overA[0].Recipients, ownerName)
		if got := limitsStateOverLimits(list, uB.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies for B after redispatch = %+v, want none", got)
		}
		notes = ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, overA[0].ID) || containsID(notes[0].Anomalies, firstB.ID) {
			t.Fatalf("owner anomaly notices after redispatch = %+v, want one with %d only", notes, overA[0].ID)
		}
		requireRecipients(t, notes[0].Recipients, ownerName)
	})

	t.Run("pending submission size freezes submitted limit until ready and no commits is not raised", func(t *testing.T) {
		h := startFixedLimitsStateHarness(t, copyRulesFile(t), 10*time.Second)
		const p = "limits205/app"
		const title = "Submission size changes"
		const ownerName, assigneeName = "architect-205", "engineer-205"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)
		repo := h.Repo(p)

		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: title,
			Until: ledger.EventStarted,
		})
		finishUnitWorkItems(t, h, assignee, p, u.ID, ledger.EventCompleted)
		firstCommit := repo.Commit(repo.Path(), map[string]string{"first.go": limitsStateCode(4000)})
		if firstCommit == "" {
			t.Fatalf("creating the 4000-line commit returned no commit")
		}
		u.To(ledger.EventSubmitted)
		show := limitsStateShow(t, h, owner, p, u.ID)
		firstSubmit := limitsStateLastEvent(t, show, "submitted")
		limitsStateRequireSize(t, show, firstSubmit.ID, "ready", 4000)

		h.Elapse(10 * time.Second)
		list := listAnomalies(t, owner, p)
		overs := limitsStateOverLimits(list, u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after first submission = %+v, want one", overs)
		}
		initial := overs[0]
		if want := limitsStateSubmittedText(p, u.Issue, u.ID, title, 4000, firstSubmit.ID); initial.Text != want {
			t.Fatalf("first submission over-limit text = %q, want %q", initial.Text, want)
		}
		requireRecipients(t, initial.Recipients, ownerName)
		notes, cursor := limitsStateFetchAnomalies(t, owner, 0)
		if len(notes) != 2 {
			t.Fatalf("owner anomaly notices after first submission = %+v, want submitted over-limit and size-drift", notes)
		}
		sawInitial := false
		for _, note := range notes {
			if containsID(note.Anomalies, initial.ID) {
				sawInitial = true
			}
			requireRecipients(t, note.Recipients, ownerName)
		}
		if !sawInitial {
			t.Fatalf("owner anomaly notices after first submission = %+v, want one with %d", notes, initial.ID)
		}

		u.To(ledger.EventReturned)
		secondCommit := repo.Commit(repo.Path(), map[string]string{"second.go": limitsStateCode(3500)})
		if secondCommit == "" || secondCommit == firstCommit {
			t.Fatalf("creating the second commit returned %q, want a new commit after %s", secondCommit, firstCommit)
		}
		u.To(ledger.EventStarted)

		stopPath, releasePath, arrivedPath := installFixedLimitsNumstatHold(t)
		if err := os.WriteFile(stopPath, []byte("hold"), 0o600); err != nil {
			t.Fatalf("writing stop marker: %v", err)
		}
		submitOut := recordLedgerEvent(t, h, assignee, u.ID, map[string]any{
			"event":   "submitted",
			"commit":  secondCommit,
			"base":    firstCommit,
			"reason":  "resubmitted after return",
			"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
		})
		if len(submitOut.Records) != 1 || submitOut.Records[0].EventID <= 0 {
			t.Fatalf("ledger.record second submission returned %+v, want one event", submitOut)
		}
		secondSubmitID := submitOut.Records[0].EventID
		u.SetLabel("needs-acceptance")
		h.WaitFor("size calculation to reach the git hold shim", func() bool {
			_, err := os.Stat(arrivedPath)
			return err == nil
		})
		show = limitsStateShow(t, h, owner, p, u.ID)
		limitsStateRequireSize(t, show, secondSubmitID, "pending", -1)

		beforeSeq := limitsStateFlowSeq(t, h, p)
		h.Clock().Advance(10 * time.Second)
		h.WaitFor("scheduled check to finish while the change size is pending", func() bool {
			return limitsStateFlowSeq(t, h, p) > beforeSeq
		})
		list = listAnomalies(t, owner, p)
		overs = limitsStateOverLimits(list, u.ID)
		if len(overs) != 1 || overs[0].ID != initial.ID || overs[0].Text != initial.Text {
			t.Fatalf("over-limit anomalies while size is pending = %+v, want unchanged %+v", overs, initial)
		}
		requireRecipients(t, overs[0].Recipients, ownerName)
		show = limitsStateShow(t, h, owner, p, u.ID)
		limitsStateRequireSize(t, show, secondSubmitID, "pending", -1)
		notes, cursor = limitsStateFetchAnomalies(t, owner, cursor)
		if len(notes) != 0 {
			t.Fatalf("owner anomaly notices while size is pending = %+v, want none", notes)
		}

		if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
			t.Fatalf("writing release marker: %v", err)
		}
		h.Settle()
		show = limitsStateShow(t, h, owner, p, u.ID)
		limitsStateRequireSize(t, show, secondSubmitID, "ready", 3500)
		overs = limitsStateOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 || overs[0].ID != initial.ID || overs[0].Text != initial.Text {
			t.Fatalf("over-limit anomalies right after size becomes ready = %+v, want unchanged %+v", overs, initial)
		}

		v := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title: "Submission without commits",
			Until: ledger.EventStarted,
		})
		finishUnitWorkItems(t, h, assignee, p, v.ID, ledger.EventCompleted)
		vOut := recordLedgerEvent(t, h, assignee, v.ID, map[string]any{
			"event":   "submitted",
			"note":    "no code changes to submit",
			"reason":  "submitted without a commit",
			"metrics": []map[string]any{{"name": "handled-items", "value": 0}},
		})
		if len(vOut.Records) != 1 || vOut.Records[0].EventID <= 0 {
			t.Fatalf("ledger.record no-commit submission returned %+v, want one event", vOut)
		}
		vSubmitID := vOut.Records[0].EventID
		v.SetLabel("needs-acceptance")
		h.Settle()
		showV := limitsStateShow(t, h, owner, p, v.ID)
		limitsStateRequireSize(t, showV, vSubmitID, "no-commits", -1)

		h.Elapse(10 * time.Second)
		list = listAnomalies(t, owner, p)
		overs = limitsStateOverLimits(list, u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after the new size is ready = %+v, want one", overs)
		}
		if overs[0].ID != initial.ID {
			t.Fatalf("over-limit anomaly ID after ready size = %d, want unchanged %d", overs[0].ID, initial.ID)
		}
		if want := limitsStateSubmittedText(p, u.Issue, u.ID, title, 3500, secondSubmitID); overs[0].Text != want {
			t.Fatalf("ready submission over-limit text = %q, want %q", overs[0].Text, want)
		}
		requireRecipients(t, overs[0].Recipients, ownerName)
		if got := limitsStateOverLimits(list, v.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies for the no-commit submission = %+v, want none", got)
		}
		notes, cursor = limitsStateFetchAnomalies(t, owner, cursor)
		if len(notes) != 0 {
			t.Fatalf("owner anomaly notices after ready size = %+v, want none", notes)
		}

		h.Elapse(10 * time.Second)
		overs = limitsStateOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 || overs[0].ID != initial.ID || overs[0].Text != limitsStateSubmittedText(p, u.Issue, u.ID, title, 3500, secondSubmitID) {
			t.Fatalf("over-limit anomalies on the next check = %+v, want unchanged update for %d", overs, initial.ID)
		}
		notes, _ = limitsStateFetchAnomalies(t, owner, cursor)
		if len(notes) != 0 {
			t.Fatalf("owner anomaly notices on the next check = %+v, want none", notes)
		}
	})

	t.Run("first limits check after upgrade skips old plans until a replan", func(t *testing.T) {
		limitsPath := relaxedDispatchRulesFile(t)
		h := startFixedLimitsStateHarness(t, limitsStateRulesWithoutLimits(t), 5*time.Minute)
		const p = "limits206/app"
		const title = "Plan from before limits"
		const ownerName, assigneeName = "architect-206", "engineer-206"
		owner, assignee := projectSessions(t, h, p, ownerName, assigneeName)

		u := scene.NewUnit(t, h, p, owner, assignee, scene.Options{
			Title:             title,
			PlanDeclaredItems: 9,
		})
		_ = limitsStateCreateItems(t, h, p, owner, u.ID, 9)
		u.To(ledger.EventDispatched)
		show := limitsStateShow(t, h, owner, p, u.ID)
		limitsStateCount(t, show, 9)
		if got := limitsStateLastEvent(t, show, "dispatched").ID; got == 0 {
			t.Fatalf("dispatch event ID = 0, want positive")
		}
		h.Elapse(5 * time.Minute)
		if got := limitsStateOverLimits(listAnomalies(t, owner, p), u.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies before limits rules are present = %+v, want none", got)
		}

		h.Restart(testkit.WithRules(limitsPath))
		h.Settle()
		if got := limitsStateOverLimits(listAnomalies(t, owner, p), u.ID); len(got) != 0 {
			t.Fatalf("over-limit anomalies on the first limits check after upgrade = %+v, want none", got)
		}
		ownerMail := newMailbox(owner)
		requireNoAnomalyNotices(t, h, ownerMail)

		replanID := limitsStateReplan(t, h, owner, u.ID, 9, "plan still has nine work items")
		show = limitsStateShow(t, h, owner, p, u.ID)
		limitsStateCount(t, show, 9)
		if got := limitsStateLastEvent(t, show, "replanned").ID; got != replanID {
			t.Fatalf("replanned event ID = %d, want %d", got, replanID)
		}
		h.Elapse(5 * time.Minute)
		overs := limitsStateOverLimits(listAnomalies(t, owner, p), u.ID)
		if len(overs) != 1 {
			t.Fatalf("over-limit anomalies after replanning = %+v, want one", overs)
		}
		want := limitsStatePlanText(p, u.Issue, u.ID, title, 9, "replanned", replanID)
		if overs[0].Text != want {
			t.Fatalf("replanned over-limit text = %q, want %q", overs[0].Text, want)
		}
		requireRecipients(t, overs[0].Recipients, ownerName)
		notes := ownerMail.anomalies(t, h)
		if len(notes) != 1 || !containsID(notes[0].Anomalies, overs[0].ID) {
			t.Fatalf("owner anomaly notices after replanning = %+v, want one with %d", notes, overs[0].ID)
		}
		requireRecipients(t, notes[0].Recipients, ownerName)
	})
}
