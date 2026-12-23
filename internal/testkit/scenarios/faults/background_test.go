package faults

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

var faultClock = time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)

type observationResult struct {
	Issues     []external.Issue
	Branches   []external.Branch
	Worktrees  []external.Worktree
	Pulls      []external.PullRequest
	TargetHead string
	Changes    []string
}

func normalizedObservation(t *testing.T, h *testkit.Harness, project string, issueNumber int, afterSeq int64) observationResult {
	t.Helper()
	facts := factsOf(t, h, project)
	pid := projectID(t, h, project)
	kinds := changesSinceKinds(t, h, pid, afterSeq)
	issues := make([]external.Issue, 0, 1)
	for _, issue := range facts.Issues {
		if issue.Number == issueNumber {
			issue.Number = 1
			issues = append(issues, issue)
		}
	}
	branches := make([]external.Branch, len(facts.Branches))
	for i, b := range facts.Branches {
		places := make([]external.Place, len(b.Places))
		for j, pl := range b.Places {
			if pl.Clone != "" {
				pl.Clone = "<clone>"
			}
			places[j] = pl
		}
		b.Places = places
		branches[i] = b
	}
	worktrees := make([]external.Worktree, len(facts.Worktrees))
	for i, wt := range facts.Worktrees {
		if wt.Clone != "" {
			wt.Clone = "<clone>"
		}
		if wt.Path != "" {
			wt.Path = "<worktree>"
		}
		worktrees[i] = wt
	}
	return observationResult{
		Issues:     issues,
		Branches:   branches,
		Worktrees:  worktrees,
		Pulls:      facts.PullRequests,
		TargetHead: facts.TargetHead,
		Changes:    kinds,
	}
}

func changesSinceKinds(t *testing.T, h *testkit.Harness, pid external.ProjectID, afterSeq int64) []string {
	t.Helper()
	changes := externalChangesOfProject(t, h, pid)
	kinds := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.Seq > afterSeq {
			kinds = append(kinds, c.Kind)
		}
	}
	return kinds
}

func lastChangeSeq(t *testing.T, h *testkit.Harness, pid external.ProjectID) int64 {
	t.Helper()
	changes := externalChangesOfProject(t, h, pid)
	if len(changes) == 0 {
		return 0
	}
	return changes[len(changes)-1].Seq
}

// TestBackgroundObservationWriteFault covers the fixed L1 case "a single write
// completes only partly" for each new iteration of a background observation
// round using one reused Harness and sandbox (design-testing.md).
func TestBackgroundObservationWriteFault(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(48*time.Hour, 24*time.Hour, time.Hour),
		testkit.WithPlugins(fault.Plugin()),
	)
	project := "acme/observation"
	ext := testkit.Resolve[external.Service](h)
	h.Repo(project)
	h.Register(project)
	h.Settle()
	pid := projectID(t, h, project)

	var results []observationResult
	var golden observationResult
	for n := 1; n <= 100; n++ {
		issue := n
		h.Settle()
		h.GitHub().SetIssue(project, fakegithub.Issue{
			Number:    issue,
			Title:     "Before observation fault",
			State:     "open",
			CreatedAt: faultClock,
			UpdatedAt: faultClock,
		})
		_ = ext.Refresh(context.Background(), pid)
		h.Settle()
		afterSeq := lastChangeSeq(t, h, pid)
		h.GitHub().SetIssue(project, fakegithub.Issue{
			Number:    issue,
			Title:     "After observation fault",
			State:     "open",
			CreatedAt: faultClock,
			UpdatedAt: faultClock.Add(time.Minute),
		})
		drainTelemetryLedger(t, h)
		fault.Arm(n)
		_ = ext.Refresh(context.Background(), pid)
		h.Settle()
		fired := fault.Fired()
		if fired {
			_ = ext.Refresh(context.Background(), pid)
			h.Settle()
		}
		got := normalizedObservation(t, h, project, issue, afterSeq)
		fault.Arm(0)
		if !fired {
			golden = got
			break
		}
		results = append(results, got)
	}
	if len(golden.Issues) != 1 || golden.Issues[0].Title != "After observation fault" {
		t.Fatalf("baseline observation result = %+v", golden)
	}
	if len(golden.Changes) != 0 {
		t.Fatalf("baseline observation changes = %v, want none", golden.Changes)
	}
	if len(results) == 0 {
		t.Fatalf("no write failure fired, want at least one")
	}
	for i, got := range results {
		if !reflect.DeepEqual(got, golden) {
			t.Fatalf("result after failing write %d = %+v, want golden %+v", i+1, got, golden)
		}
	}
	h.Stop()
}

type targetCommitSnapshot struct {
	Commit  string
	Subject string
	Author  string
}

type landingTargetSnapshot struct {
	Head       string
	NewCommits []targetCommitSnapshot
}

type landingResult struct {
	Status             ledger.Event
	LandedEvents       int
	Notifications      []testkit.Notification
	TargetMovedChanges int
	TargetSnapshot     landingTargetSnapshot
}

func normalizedLandingTarget(t *testing.T, targetCommit string, before, after []external.TargetCommit) landingTargetSnapshot {
	t.Helper()
	if len(after) < len(before) {
		t.Fatalf("target commits shrank from %d to %d", len(before), len(after))
	}
	added := after[len(before):]
	if len(added) != 1 {
		t.Fatalf("new target commits = %+v, want exactly one", added)
	}
	commit := added[0]
	if commit.Commit != targetCommit {
		t.Fatalf("new target commit = %q, want %q", commit.Commit, targetCommit)
	}
	if commit.Subject == "" || commit.Author == "" {
		t.Fatalf("incomplete target commit snapshot = %+v", commit)
	}
	if after[len(after)-1].Commit != targetCommit {
		t.Fatalf("target branch head snapshot = %q, want %q", after[len(after)-1].Commit, targetCommit)
	}
	return landingTargetSnapshot{
		Head: "<target>",
		NewCommits: []targetCommitSnapshot{{
			Commit:  "<target>",
			Subject: "<subject>",
			Author:  commit.Author,
		}},
	}
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func replaceStandaloneDigits(text, from, placeholder string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		c := text[i]
		if c < '0' || c > '9' {
			b.WriteByte(c)
			i++
			continue
		}
		j := i
		for j < len(text) && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		token := text[i:j]
		prevJoined := i > 0 && (text[i-1] == '#' || text[i-1] == '/' || text[i-1] == '-')
		prevLetter := i > 0 && isASCIILetter(text[i-1])
		nextLetter := j < len(text) && isASCIILetter(text[j])
		if token == from && !prevJoined && !prevLetter && !nextLetter {
			b.WriteString(placeholder)
		} else {
			b.WriteString(token)
		}
		i = j
	}
	return b.String()
}

func normalizeCommentIDs(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		const prefix = "#issuecomment-"
		if strings.HasPrefix(text[i:], prefix) {
			b.WriteString(prefix)
			i += len(prefix)
			j := i
			for j < len(text) && text[j] >= '0' && text[j] <= '9' {
				j++
			}
			if j > i {
				b.WriteString("<id>")
				i = j
				continue
			}
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

type noticeNormalizer struct {
	project     string
	ownerName   string
	issueNumber int
	commitShort string
	title       string
	roles       map[string]string
	roleIDs     map[string]int64
}

func (n noticeNormalizer) normalize(note testkit.Notification) testkit.Notification {
	out := note
	out.At = time.Time{}
	out.Project = "<project>"
	text := note.Text
	if n.project != "" {
		text = strings.ReplaceAll(text, n.project, "<project>")
	}
	if n.issueNumber > 0 {
		text = strings.ReplaceAll(text, fmt.Sprintf("#%d", n.issueNumber), "#<issue>")
		text = strings.ReplaceAll(text, fmt.Sprintf("/issues/%d", n.issueNumber), "/issues/<issue>")
		text = normalizeCommentIDs(text)
	}
	if n.commitShort != "" {
		text = strings.ReplaceAll(text, n.commitShort, "<commit>")
	}
	if n.title != "" {
		text = strings.ReplaceAll(text, n.title, "<unit-title>")
	}
	for id, role := range n.roles {
		text = replaceStandaloneDigits(text, id, "<"+role+">")
	}
	out.Text = text
	if note.Item != nil {
		item := *note.Item
		if role, ok := n.roles[fmt.Sprint(item.ID)]; ok {
			item.ID = n.roleIDs[role]
		}
		item.Issue = strings.ReplaceAll(item.Issue, n.project+"#", "<project>#")
		if n.issueNumber > 0 {
			item.Issue = strings.ReplaceAll(item.Issue, fmt.Sprintf("#%d", n.issueNumber), "#<issue>")
		}
		if n.title != "" {
			item.Title = strings.ReplaceAll(item.Title, n.title, "<unit-title>")
		}
		out.Item = &item
	}
	recipients := make([]string, len(note.Recipients))
	for i, r := range note.Recipients {
		if r == n.ownerName {
			recipients[i] = "owner"
		} else {
			recipients[i] = r
		}
	}
	out.Recipients = recipients
	return out
}

func normalizedNotifications(t *testing.T, s *testkit.FakeSession, after int64, norm noticeNormalizer) ([]testkit.Notification, int64) {
	t.Helper()
	raw := listNotificationsREST(t, s, after)
	out := make([]testkit.Notification, len(raw))
	next := after
	for i, note := range raw {
		out[i] = norm.normalize(note)
		out[i].Number = int64(i + 1)
		if note.Number > next {
			next = note.Number
		}
	}
	return out, next
}

// TestBackgroundLandingRegistrationWriteFault covers the fixed L1 case "a
// single write completes only partly" for each new unit of a background landing
// registration using one reused Harness and sandbox (design-testing.md).
func TestBackgroundLandingRegistrationWriteFault(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(48*time.Hour, 24*time.Hour, time.Hour),
		testkit.WithPlugins(fault.Plugin()),
	)
	project := "acme/landing"
	ext := testkit.Resolve[external.Service](h)
	repo := h.Repo(project)
	h.Register(project)
	h.Settle()
	pid := projectID(t, h, project)
	ownerName := ownerA
	owner := fastSession(t, h, project, ownerName)
	assigneeName := "engineer-landing"
	assignee := fastSession(t, h, project, assigneeName)
	taskID := createItemREST(t, h, owner, project, map[string]any{
		"kind": "task", "title": "Landing task",
	})
	createItemREST(t, h, owner, project, map[string]any{
		"kind": "unit", "title": "Open sibling unit", "parent": taskID,
	})
	h.Settle()
	beforeTarget := targetCommitsOf(t, h, project)
	beforeSeq := lastChangeSeq(t, h, pid)
	var notificationCursor int64

	const unitBatch = 10
	var pendingUnits []string
	var results []landingResult
	var golden landingResult
	var goldenTargetCommit string
	for n := 1; n <= 100; n++ {
		if len(pendingUnits) == 0 {
			count := unitBatch
			if n+count-1 > 100 {
				count = 100 - n + 1
			}
			items := make([]map[string]any, count)
			for i := range items {
				items[i] = map[string]any{
					"kind": "unit", "title": fmt.Sprintf("Landing unit %d", n+i), "parent": taskID,
				}
			}
			var created struct {
				Items []struct {
					ID int64 `json:"id"`
				} `json:"items"`
			}
			owner.Do(t, "ledger.create", map[string]any{
				"project": project,
				"items":   items,
			}, &created)
			for _, item := range created.Items {
				pendingUnits = append(pendingUnits, strconv.FormatInt(item.ID, 10))
			}
			owner.Do(t, "ledger.record", map[string]any{
				"items":    append([]string(nil), pendingUnits...),
				"event":    "dispatched",
				"assignee": assigneeName,
			}, nil)
		}
		unitID := pendingUnits[0]
		pendingUnits = pendingUnits[1:]
		unitTitle := fmt.Sprintf("Landing unit %d", n)
		baseCommit := repo.RemoteHeads()["main"]
		targetCommit := repo.Commit(repo.Path(), map[string]string{"landing-target.txt": "target\n"})
		recordREST(t, h, owner, map[string]any{
			"items":  []string{unitID},
			"event":  "boarded",
			"branch": fmt.Sprintf("feature/landing-%d", n),
			"commit": targetCommit,
			"base":   baseCommit,
		})
		h.Settle()
		repo.Land(targetCommit)
		drainTelemetryLedger(t, h)
		fault.Arm(n)
		refreshErr := ext.Refresh(context.Background(), pid)
		h.Settle()
		fired := fault.Fired()
		if fired {
			if refreshErr != nil {
				_ = ext.Refresh(context.Background(), pid)
				h.Settle()
			} else {
				advanceAndSettle(t, h, time.Minute)
			}
		}
		fault.Arm(0)
		item, events, afterTarget, moved, latestSeq := landingIterationState(t, h, pid, unitID, beforeSeq)
		landed := 0
		for _, ev := range events {
			if ev.Event == ledger.EventLanded {
				landed++
			}
		}
		norm := noticeNormalizer{
			project:     project,
			ownerName:   assigneeName,
			commitShort: targetCommit[:7],
			title:       unitTitle,
			roles:       map[string]string{unitID: "unit"},
			roleIDs:     map[string]int64{"unit": 1},
		}
		notifications, nextCursor := normalizedNotifications(t, assignee, notificationCursor, norm)
		notificationCursor = nextCursor
		got := landingResult{
			Status:             item.Status,
			LandedEvents:       landed,
			Notifications:      notifications,
			TargetMovedChanges: moved,
			TargetSnapshot:     normalizedLandingTarget(t, targetCommit, beforeTarget, afterTarget),
		}
		beforeTarget = afterTarget
		beforeSeq = latestSeq
		if !fired {
			golden = got
			goldenTargetCommit = targetCommit
			break
		}
		results = append(results, got)
	}
	if golden.Status != ledger.EventLanded || golden.LandedEvents != 1 {
		t.Fatalf("baseline landing result = %+v", golden)
	}
	if facts := factsOf(t, h, project); facts.TargetHead != goldenTargetCommit {
		t.Fatalf("baseline target head snapshot = %q, want %q", facts.TargetHead, goldenTargetCommit)
	}
	if len(golden.Notifications) != 1 || golden.Notifications[0].Event != recipients.EventUnitLanded {
		t.Fatalf("baseline landing notifications = %+v, want one %s", golden.Notifications, recipients.EventUnitLanded)
	}
	if golden.Notifications[0].Item == nil || golden.Notifications[0].Item.ID != 1 {
		t.Fatalf("baseline landing notification item = %+v, want item 1", golden.Notifications[0].Item)
	}
	if !slices.Equal(golden.Notifications[0].Recipients, []string{"owner"}) {
		t.Fatalf("baseline landing notification recipients = %v, want [owner]", golden.Notifications[0].Recipients)
	}
	if golden.TargetMovedChanges != 1 {
		t.Fatalf("baseline target-moved changes = %d, want 1", golden.TargetMovedChanges)
	}
	if golden.TargetSnapshot.Head != "<target>" || len(golden.TargetSnapshot.NewCommits) != 1 {
		t.Fatalf("baseline target snapshot = %+v, want one new commit at the target head", golden.TargetSnapshot)
	}
	if len(results) == 0 {
		t.Fatalf("no write failure fired, want at least one")
	}
	for i, got := range results {
		if !reflect.DeepEqual(got, golden) {
			t.Fatalf("result after failing write %d = %+v, want golden %+v", i+1, got, golden)
		}
	}
	h.Stop()
}

type notifyResult struct {
	Notifications []testkit.Notification
	Changes       []string
}

// TestBackgroundNotifyChangeWriteFault covers the fixed L1 case "a single write
// completes only partly" for each new comment processed by notify using one
// reused Harness and sandbox (design-testing.md).
func TestBackgroundNotifyChangeWriteFault(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(48*time.Hour, 24*time.Hour, time.Hour),
		testkit.WithPlugins(fault.Plugin()),
	)
	project := "acme/notify"
	ext := testkit.Resolve[external.Service](h)
	h.Repo(project)
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    1,
		Title:     "Notify task",
		State:     "open",
		CreatedAt: faultClock,
		UpdatedAt: faultClock,
	})
	h.Register(project)
	h.Settle()
	pid := projectID(t, h, project)
	ownerName := ownerA
	owner := fastSession(t, h, project, ownerName)
	taskID := createItemREST(t, h, owner, project, map[string]any{
		"kind": "task", "title": "Notify task", "issue": 1,
	})
	h.Settle()
	var seenNotifications int64

	var results []notifyResult
	var golden notifyResult
	for n := 1; n <= 100; n++ {
		h.Settle()
		afterSeq := lastChangeSeq(t, h, pid)
		h.GitHub().AddComment(project, 1, "please check this")
		drainTelemetryLedger(t, h)
		fault.Arm(n)
		refreshErr := ext.Refresh(context.Background(), pid)
		h.Settle()
		fired := fault.Fired()
		if fired {
			if refreshErr != nil {
				_ = ext.Refresh(context.Background(), pid)
				h.Settle()
			} else {
				h.Clock().Advance(time.Second)
				h.Settle()
			}
		}
		fault.Arm(0)
		norm := noticeNormalizer{
			project:     project,
			ownerName:   ownerName,
			issueNumber: 1,
			roles:       map[string]string{taskID: "task"},
			roleIDs:     map[string]int64{"task": 1},
		}
		notifications, next := normalizedNotifications(t, owner, seenNotifications, norm)
		seenNotifications = next
		got := notifyResult{
			Notifications: notifications,
			Changes:       changesSinceKinds(t, h, pid, afterSeq),
		}
		if !fired {
			golden = got
			break
		}
		results = append(results, got)
	}
	if len(golden.Notifications) != 1 || golden.Notifications[0].Event != "issue-comment" {
		t.Fatalf("baseline notify result = %+v", golden)
	}
	if !slices.Equal(golden.Changes, []string{external.ChangeIssueComment}) {
		t.Fatalf("baseline notify changes = %v, want %v", golden.Changes, []string{external.ChangeIssueComment})
	}
	if len(results) == 0 {
		t.Fatalf("no write failure fired, want at least one")
	}
	for i, got := range results {
		if !reflect.DeepEqual(got, golden) {
			t.Fatalf("result after failing write %d = %+v, want golden %+v", i+1, got, golden)
		}
	}
	h.Stop()
}

type checkResult struct {
	Anomalies     []scene.Anomaly
	Notifications []testkit.Notification
}

// TestBackgroundCheckApplicationWriteFault covers the fixed L1 case "a single
// write completes only partly" for each new unrecorded issue applied by a
// scheduled reconcile check using one reused Harness and sandbox
// (design-testing.md).
func TestBackgroundCheckApplicationWriteFault(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(24*time.Hour, time.Minute, time.Minute),
		testkit.WithPlugins(fault.Plugin()),
	)
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	pid := projectID(t, h, projectName)
	ext := testkit.Resolve[external.Service](h)
	owner := fastSession(t, h, projectName, ownerA)
	createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Check task"})
	h.Settle()

	var notificationCursor int64
	var results []checkResult
	var golden checkResult
	for n := 1; n <= 100; n++ {
		h.Settle()
		start := h.Clock().Now().UTC()
		h.GitHub().SetIssue(projectName, fakegithub.Issue{
			Number:    n,
			Title:     "Unrecorded during check fault",
			State:     "open",
			CreatedAt: start,
			UpdatedAt: start,
		})
		_ = ext.Refresh(context.Background(), pid)
		h.Settle()
		advanceAndSettle(t, h, time.Minute) // first check starts watching the issue
		if got := listAnomaliesREST(t, owner, projectName); len(got) != 0 {
			t.Fatalf("after watching check anomalies = %+v, want none visible", got)
		}
		drainTelemetryLedger(t, h)
		fault.Arm(n)
		advanceAndSettle(t, h, time.Minute) // grace elapsed, check raises and notifies
		fired := fault.Fired()
		if fired {
			advanceAndSettle(t, h, time.Minute)
		}
		fault.Arm(0)
		all := listAnomaliesREST(t, owner, projectName)
		anomalies := make([]scene.Anomaly, 0, len(all))
		ids := make([]int64, 0, len(all))
		for _, a := range all {
			ids = append(ids, a.ID)
			if !a.Since.IsZero() {
				a.Since = time.Unix(0, 0).UTC().Add(a.Since.Sub(start))
			}
			a.Text = strings.ReplaceAll(a.Text, fmt.Sprintf("#%d (", n), "#<issue> (")
			a.ID = 1
			anomalies = append(anomalies, a)
		}
		raw := listNotificationsREST(t, owner, notificationCursor)
		notifications := make([]testkit.Notification, len(raw))
		for i, note := range raw {
			if note.Number > notificationCursor {
				notificationCursor = note.Number
			}
			note.At = time.Time{}
			note.Number = int64(i + 1)
			text := strings.ReplaceAll(note.Text, fmt.Sprintf("#%d (", n), "#<issue> (")
			for _, id := range note.Anomalies {
				text = replaceStandaloneDigits(text, fmt.Sprint(id), "<anomaly>")
			}
			note.Text = text
			if len(note.Anomalies) > 0 {
				nextIDs := make([]int64, len(note.Anomalies))
				for j := range nextIDs {
					nextIDs[j] = int64(j + 1)
				}
				note.Anomalies = nextIDs
			}
			notifications[i] = note
		}
		got := checkResult{Anomalies: anomalies, Notifications: notifications}
		if len(ids) > 0 {
			res := callTool(t, owner, "reconcile.dismiss", map[string]any{
				"ids": ids, "reason": "test cleanup",
			})
			if err := toolCallError("reconcile.dismiss", res); err != nil {
				t.Fatalf("dismissing anomalies %v: %v", ids, err)
			}
			h.Settle()
		}
		if !fired {
			golden = got
			break
		}
		results = append(results, got)
	}
	if len(golden.Anomalies) != 1 || golden.Anomalies[0].Kind != "issue-unrecorded" {
		t.Fatalf("baseline check result = %+v", golden)
	}
	if len(golden.Notifications) != 1 {
		t.Fatalf("baseline check notifications = %+v, want one anomaly notification", golden.Notifications)
	}
	notice := golden.Notifications[0]
	if notice.Event != recipients.EventAnomaly || !slices.Equal(notice.Anomalies, []int64{golden.Anomalies[0].ID}) {
		t.Fatalf("baseline check notification = %+v, want anomaly %d", notice, golden.Anomalies[0].ID)
	}
	if !slices.Equal(notice.Recipients, []string{ownerA}) {
		t.Fatalf("baseline check notification recipients = %v, want [%s]", notice.Recipients, ownerA)
	}
	if len(results) == 0 {
		t.Fatalf("no write failure fired, want at least one")
	}
	for i, got := range results {
		if !reflect.DeepEqual(got, golden) {
			t.Fatalf("result after failing write %d = %+v, want golden %+v", i+1, got, golden)
		}
	}
	h.Stop()
}
