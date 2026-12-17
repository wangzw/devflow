package faults

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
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

// TestBackgroundObservationWriteFault covers the fixed L1 case "一次写入只完成
// 一部分" for a background observation round: each write statement from the
// first onward is failed once on a fresh opening, the round runs and the retry
// completes, the result matches a run with no failure and nothing is
// duplicated; the loop stops at the first n that fails no write.
//
// One Harness and sandbox serve every opening. Each opening adds a fresh issue
// and triggers the target project's observation round through external.Refresh,
// which runs the same background worker round as a poll without waking other
// accumulated work; the retry after a failed write uses Refresh again.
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

type landingResult struct {
	Status        ledger.Event
	LandedEvents  int
	Notifications []testkit.Notification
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

// TestBackgroundLandingRegistrationWriteFault covers the fixed L1 case
// "一次写入只完成一部分" for ledger landing registration: each write statement
// is failed once on a fresh opening, the landing loop runs and the retry
// finishes, the landed event and its notification match a run with no failure
// and appear once, and the loop stops when no write fails.
//
// One Harness and sandbox serve every opening. Each opening boards a fresh unit
// in the same project and advances the target branch by one commit; the target
// move is observed through external.Refresh, and a retry after a failed write
// uses Refresh for the external round or the clock for the ledger landing loop.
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
	var notificationCursor int64

	var results []landingResult
	var golden landingResult
	for n := 1; n <= 100; n++ {
		baseCommit := repo.RemoteHeads()["main"]
		targetCommit := repo.Commit(repo.Path(), map[string]string{"landing-target.txt": "target\n"})
		unitID := createItemREST(t, h, owner, project, map[string]any{
			"kind": "unit", "title": "Landing unit",
		})
		recordREST(t, h, owner, map[string]any{
			"items":  []string{unitID},
			"event":  "boarded",
			"branch": fmt.Sprintf("feature/landing-%d", n),
			"commit": targetCommit,
			"base":   baseCommit,
		})
		h.Settle()
		repo.Land(targetCommit)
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
		item := ledgerItem(t, h, unitID)
		events := ledgerEvents(t, h, unitID)
		landed := 0
		for _, ev := range events {
			if ev.Event == ledger.EventLanded {
				landed++
			}
		}
		norm := noticeNormalizer{
			project:     project,
			ownerName:   ownerName,
			commitShort: targetCommit[:7],
			roles:       map[string]string{unitID: "unit"},
			roleIDs:     map[string]int64{"unit": 1},
		}
		notifications, nextCursor := normalizedNotifications(t, owner, notificationCursor, norm)
		notificationCursor = nextCursor
		got := landingResult{
			Status:        item.Status,
			LandedEvents:  landed,
			Notifications: notifications,
		}
		fault.Arm(0)
		if !fired {
			golden = got
			break
		}
		results = append(results, got)
	}
	if golden.Status != ledger.EventLanded || golden.LandedEvents != 1 {
		t.Fatalf("baseline landing result = %+v", golden)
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

// TestBackgroundNotifyChangeWriteFault covers the fixed L1 case "一次写入只完成
// 一部分" for notify processing one external change: each write statement is
// failed once on a fresh opening, the comment change is observed and processed,
// the retry completes, the notification and change match a run with no failure
// and appear once, and the loop stops when no write fails.
//
// One Harness and sandbox serve every opening. Each opening adds a new comment
// to the task issue and triggers the observation through external.Refresh; a
// retry after an external failure uses Refresh again and a failed notify
// transaction retries after the processor's one-second backoff.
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
		fault.Arm(0)
		if !fired {
			golden = got
			break
		}
		results = append(results, got)
	}
	if len(golden.Notifications) != 1 || golden.Notifications[0].Event != "issue-comment" {
		t.Fatalf("baseline notify result = %+v", golden)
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

// TestBackgroundCheckApplicationWriteFault covers the fixed L1 case "一次写入只
// 完成一部分" for applying one scheduled reconcile check: each write statement
// is failed once on a fresh opening, the check runs and the retry completes,
// the anomaly and its notification match a run with no failure and appear
// once, and the loop stops when no write fails.
//
// One Harness and sandbox serve every opening. Each opening opens a fresh
// unrecorded issue in the same project; the scheduled check watches it on the
// first minute and raises and notifies it after the one-minute grace. The
// previous opening's anomaly is dismissed before the next opening so only the
// fresh issue's anomaly is under test.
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
		fault.Arm(n)
		advanceAndSettle(t, h, time.Minute) // grace elapsed, check raises and notifies
		fired := fault.Fired()
		if fired {
			advanceAndSettle(t, h, time.Minute)
		}
		all := listAnomaliesREST(t, owner, projectName)
		anomalies := make([]scene.Anomaly, 0, len(all))
		ids := make([]int64, 0, len(all))
		for _, a := range all {
			ids = append(ids, a.ID)
			if !a.Since.IsZero() {
				a.Since = time.Unix(0, 0).UTC().Add(a.Since.Sub(start))
			}
			a.Text = strings.ReplaceAll(a.Text, fmt.Sprintf("#%d（", n), "#<issue>（")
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
			text := strings.ReplaceAll(note.Text, fmt.Sprintf("#%d（", n), "#<issue>（")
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
		fault.Arm(0)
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
