package notices

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func createItemWithIssue(t *testing.T, s *testkit.FakeSession, kind, title string, issue int) (string, int64) {
	t.Helper()
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	s.Do(t, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create " + kind + " " + title,
		"items": []map[string]any{{
			"kind":  kind,
			"title": title,
			"issue": issue,
		}},
	}, &out)
	if len(out.Items) == 0 {
		t.Fatalf("ledger.create returned no item")
	}
	id := out.Items[0].ID
	return strconv.FormatInt(id, 10), id
}

func setItemIssue(t *testing.T, s *testkit.FakeSession, itemID string, issue int) {
	t.Helper()
	s.Do(t, "ledger.update", map[string]any{
		"item":  itemID,
		"issue": issue,
	}, nil)
}

func requireOnlyIssueMark(t *testing.T, h *testkit.Harness, issue int, want int64) {
	t.Helper()
	marks := readIssueMarks(t, h)
	var got []int64
	for key, seq := range marks {
		if key.Issue == issue {
			got = append(got, seq)
		}
	}
	if want <= 0 {
		if len(got) != 0 {
			t.Fatalf("notify_issue_marks for issue %d = %v, want none (all marks %+v)", issue, got, marks)
		}
		return
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("notify_issue_marks for issue %d = %v, want [%d] (all marks %+v)", issue, got, want, marks)
	}
}

func expectedSummaryText(itemID int64, issue int, title string, count int, latest time.Time) string {
	noun := "comments"
	if count == 1 {
		noun = "comment"
	}
	return fmt.Sprintf("Unit %d (%s#%d %s) has earlier issue comments\n%d %s, latest at %s",
		itemID, project, issue, title, count, noun, clock.Local(latest).Format(time.RFC3339))
}

// TestNotifyExternalCommentsHistory checks the end-to-end external history of
// issue comments: comments read before an item is bound are summarized once at
// registration, a comment written before registration but read later notifies
// individually, removing and writing back the issue does not summarize again,
// later comments notify individually, editing an old comment emits nothing,
// and a ten-day outage resumes comment positions without re-baselining or
// repeating notifications (REQ-notice-007, REQ-notice-051, REQ-notice-052).
func TestNotifyExternalCommentsHistory(t *testing.T) {
	h := startHarnessUpTo(t, notify.ModuleName)
	architect, engineer := newSessions(t, h)
	h.Settle()

	base := h.Clock().Now().UTC()
	issue := createIssueWithComments(t, h, "Comment history unit", base,
		issueComment("alice", "C1 before binding", base.Add(time.Minute)),
		issueComment("bob", "C2 before binding", base.Add(2*time.Minute)),
	)
	h.Elapse(3 * time.Minute)

	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s before the item existed, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s before the item existed, want none", describeNotifications(got))
	}
	requireOnlyIssueMark(t, h, issue, 0)
	if got := readNotifyPositions(t, h)["external"]; got != 2 {
		t.Fatalf("notify external position before binding = %d, want 2", got)
	}

	addIssueComment(t, h, issue, "carol", "C3 written before binding, read later")
	itemID, itemNum := createItemWithIssue(t, architect, "unit", "Comment history unit", issue)
	h.Settle()

	summary := scene.Received(t, h, architect, 0)
	if len(summary) != 1 {
		t.Fatalf("architect received %s at binding, want one summary", describeNotifications(summary))
	}
	first := summary[0]
	if first.Event != recipients.EventIssueCommentsBefore {
		t.Fatalf("binding event = %q, want %q", first.Event, recipients.EventIssueCommentsBefore)
	}
	assertItem(t, first, itemID)
	assertRecipients(t, first, "architect-a")
	assertDelayed(t, first, false)
	wantSummary := expectedSummaryText(itemNum, issue, "Comment history unit", 2, base.Add(2*time.Minute))
	if first.Text != wantSummary {
		t.Fatalf("binding summary text = %q, want %q", first.Text, wantSummary)
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s at binding, want none", describeNotifications(got))
	}
	requireOnlyIssueMark(t, h, issue, 2)
	positions := readNotifyPositions(t, h)
	if positions["ledger"] != 1 || positions["external"] != 2 {
		t.Fatalf("notify positions after binding = %+v, want ledger 1 external 2", positions)
	}

	h.Elapse(time.Minute)
	afterLateRead := scene.Received(t, h, architect, first.Number)
	if len(afterLateRead) != 1 {
		t.Fatalf("architect received %s after reading C3, want one individual notice", describeNotifications(afterLateRead))
	}
	lateNotice := afterLateRead[0]
	if lateNotice.Event != recipients.EventIssueComment {
		t.Fatalf("C3 event = %q, want %q", lateNotice.Event, recipients.EventIssueComment)
	}
	assertItem(t, lateNotice, itemID)
	assertRecipients(t, lateNotice, "architect-a")
	assertDelayed(t, lateNotice, false)
	assertTextContains(t, lateNotice, "has a new issue comment", "C3 written before binding, read later")
	if strings.Contains(lateNotice.Text, "earlier issue comments") {
		t.Fatalf("C3 notice text = %q, want an individual comment notice", lateNotice.Text)
	}
	requireOnlyIssueMark(t, h, issue, 3)
	positions = readNotifyPositions(t, h)
	if positions["ledger"] != 1 || positions["external"] != 3 {
		t.Fatalf("notify positions after C3 = %+v, want ledger 1 external 3", positions)
	}

	editIssueComment(t, h, issue, 1, "C1 edited")
	h.Elapse(time.Minute)
	if got := scene.Received(t, h, architect, lateNotice.Number); len(got) != 0 {
		t.Fatalf("architect received %s after editing an old comment, want none", describeNotifications(got))
	}
	positions = readNotifyPositions(t, h)
	if positions["ledger"] != 1 || positions["external"] != 3 {
		t.Fatalf("notify positions after editing an old comment = %+v, want ledger 1 external 3", positions)
	}

	setItemIssue(t, architect, itemID, 0)
	h.Settle()
	setItemIssue(t, architect, itemID, issue)
	h.Settle()
	if got := scene.Received(t, h, architect, lateNotice.Number); len(got) != 0 {
		t.Fatalf("architect received %s after removing and writing back the issue, want none", describeNotifications(got))
	}
	requireOnlyIssueMark(t, h, issue, 3)
	positions = readNotifyPositions(t, h)
	if positions["ledger"] != 3 || positions["external"] != 3 {
		t.Fatalf("notify positions after issue writeback = %+v, want ledger 3 external 3", positions)
	}

	addIssueComment(t, h, issue, "dave", "C4 after writeback")
	h.Elapse(time.Minute)
	afterWriteback := scene.Received(t, h, architect, lateNotice.Number)
	if len(afterWriteback) != 1 {
		t.Fatalf("architect received %s after C4, want one individual notice", describeNotifications(afterWriteback))
	}
	c4 := afterWriteback[0]
	if c4.Event != recipients.EventIssueComment {
		t.Fatalf("C4 event = %q, want %q", c4.Event, recipients.EventIssueComment)
	}
	assertItem(t, c4, itemID)
	assertRecipients(t, c4, "architect-a")
	assertTextContains(t, c4, "has a new issue comment", "C4 after writeback")
	requireOnlyIssueMark(t, h, issue, 4)

	all := scene.Received(t, h, architect, 0)
	assertEventsInOrder(t, all,
		recipients.EventIssueCommentsBefore,
		recipients.EventIssueComment,
		recipients.EventIssueComment,
	)
	assertUniqueAscendingNumbers(t, all)
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s, want none", describeNotifications(got))
	}

	beforeOutage := readExternalPositions(t, h, project)["github"]
	if beforeOutage.Positions["comments.baseline"] == "" {
		t.Fatalf("external positions before outage = %+v, want comments.baseline", beforeOutage.Positions)
	}
	if got := readNotifyPositions(t, h); got["ledger"] != 3 || got["external"] != 4 {
		t.Fatalf("notify positions before outage = %+v, want ledger 3 external 4", got)
	}

	h.Stop()
	h.Clock().Advance(10 * 24 * time.Hour)
	addIssueComment(t, h, issue, "erin", "C5 after ten-day outage")
	h.Restart(testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
	}))

	afterOutage := scene.Received(t, h, architect, c4.Number)
	if len(afterOutage) != 1 {
		t.Fatalf("architect received %s after the outage, want one notice for C5", describeNotifications(afterOutage))
	}
	c5 := afterOutage[0]
	if c5.Event != recipients.EventIssueComment {
		t.Fatalf("C5 event = %q, want %q", c5.Event, recipients.EventIssueComment)
	}
	assertItem(t, c5, itemID)
	assertRecipients(t, c5, "architect-a")
	assertDelayed(t, c5, false)
	assertTextContains(t, c5, "has a new issue comment", "C5 after ten-day outage")
	requireOnlyIssueMark(t, h, issue, 5)
	positions = readNotifyPositions(t, h)
	if positions["ledger"] != 3 || positions["external"] != 5 {
		t.Fatalf("notify positions after outage = %+v, want ledger 3 external 5", positions)
	}
	afterOutagePositions := readExternalPositions(t, h, project)["github"]
	if got, want := afterOutagePositions.Positions["comments.baseline"], beforeOutage.Positions["comments.baseline"]; got != want {
		t.Fatalf("comments.baseline after outage = %q, want unchanged %q", got, want)
	}
	all = scene.Received(t, h, architect, 0)
	assertEventsInOrder(t, all,
		recipients.EventIssueCommentsBefore,
		recipients.EventIssueComment,
		recipients.EventIssueComment,
		recipients.EventIssueComment,
	)
	assertUniqueAscendingNumbers(t, all)
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s after the outage, want none", describeNotifications(got))
	}
}

// TestNotifyIssueCommentsBeforeShelving checks comment history across
// transaction faults and shelving: a registration change that keeps failing is
// shelved while new comments arrive without notices, then retries with a
// delayed summary including those comments; a shelved comment is excluded from
// summaries and retried according to the item's registration state; a
// summary notification insert fault rolls back the notification, issue mark,
// source position and shelved row together, and a successful retry produces
// one correct result (REQ-notice-050, REQ-notice-051, REQ-notice-052,
// REQ-notice-053, REQ-notice-058).
func TestNotifyIssueCommentsBeforeShelving(t *testing.T) {
	t.Run("registration shelves and delayed summary includes comments read meanwhile", func(t *testing.T) {
		blocker := newTableWriteBlocker("notify_issue_marks")
		h := startHarnessUpTo(t, notify.ModuleName, testkit.WithPlugins(blocker.Plugin()))
		architect, engineer := newSessions(t, h)
		h.Settle()

		base := h.Clock().Now().UTC()
		issue := createIssueWithComments(t, h, "Registration shelved unit", base,
			issueComment("alice", "C0 before binding", base.Add(time.Minute)))
		h.Elapse(2 * time.Minute)
		requireOnlyIssueMark(t, h, issue, 0)
		if got := readNotifyPositions(t, h)["external"]; got != 1 {
			t.Fatalf("notify external position = %d, want 1", got)
		}

		blocker.Arm()
		itemID, itemNum := createItemWithIssue(t, architect, "unit", "Registration shelved unit", issue)
		h.Settle()
		if !blocker.Fired() {
			t.Fatalf("issue-mark write blocker did not fire during binding")
		}
		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s after first binding failure, want none", describeNotifications(got))
		}
		requireOnlyIssueMark(t, h, issue, 0)
		if got := readNotifyPositions(t, h)["ledger"]; got != 0 {
			t.Fatalf("notify ledger position after first failure = %d, want 0", got)
		}
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after the first failure = %+v, want none", rows)
		}

		addIssueComment(t, h, issue, "bob", "C1 during shelving")
		h.Elapse(11 * time.Minute)

		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s while binding was shelved, want none", describeNotifications(got))
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s while binding was shelved, want none", describeNotifications(got))
		}
		requireOnlyIssueMark(t, h, issue, 0)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != "ledger" || rows[0].Seq != 1 ||
			!strings.Contains(rows[0].LastError, errBlockedWrite.Error()) {
			t.Fatalf("shelved rows = %+v, want one shelved ledger change 1 with %q", rows, errBlockedWrite)
		}
		positions := readNotifyPositions(t, h)
		if positions["ledger"] != 1 || positions["external"] != 2 {
			t.Fatalf("notify positions while shelved = %+v, want ledger 1 external 2", positions)
		}

		blocker.Disarm()
		h.Restart(testkit.WithPlugins())
		got := scene.Received(t, h, architect, 0)
		if len(got) != 1 {
			t.Fatalf("architect received %s after retrying the binding, want one summary", describeNotifications(got))
		}
		summary := got[0]
		if summary.Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("retried binding event = %q, want %q", summary.Event, recipients.EventIssueCommentsBefore)
		}
		assertItem(t, summary, itemID)
		assertRecipients(t, summary, "architect-a")
		assertDelayed(t, summary, true)
		want := expectedSummaryText(itemNum, issue, "Registration shelved unit", 2, base.Add(2*time.Minute))
		if summary.Text != want {
			t.Fatalf("delayed summary text = %q, want %q", summary.Text, want)
		}
		requireOnlyIssueMark(t, h, issue, 2)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
		}
		positions = readNotifyPositions(t, h)
		if positions["ledger"] != 1 || positions["external"] != 2 {
			t.Fatalf("notify positions after retry = %+v, want ledger 1 external 2", positions)
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after retry, want none", describeNotifications(got))
		}
	})

	t.Run("shelved comment is excluded and retried by registration state", func(t *testing.T) {
		blocker := newNotificationEventBlocker(recipients.EventIssueComment)
		h := startHarnessUpTo(t, notify.ModuleName, testkit.WithPlugins(blocker.Plugin()))
		architect, engineer := newSessions(t, h)
		h.Settle()

		base := h.Clock().Now().UTC()
		issue := createIssueWithComments(t, h, "Shelved comment unit", base,
			issueComment("alice", "C0 before item", base.Add(time.Minute)))
		h.Elapse(2 * time.Minute)
		requireOnlyIssueMark(t, h, issue, 0)
		if got := readNotifyPositions(t, h)["external"]; got != 1 {
			t.Fatalf("notify external position for C0 = %d, want 1", got)
		}

		itemID, itemNum := createItemWithIssue(t, architect, "unit", "Shelved comment unit", issue)
		h.Settle()
		initial := scene.Received(t, h, architect, 0)
		if len(initial) != 1 || initial[0].Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("notifications after binding = %s, want one summary for C0", describeNotifications(initial))
		}
		if got, want := initial[0].Text, expectedSummaryText(itemNum, issue, "Shelved comment unit", 1, base.Add(time.Minute)); got != want {
			t.Fatalf("initial summary text = %q, want %q", got, want)
		}
		requireOnlyIssueMark(t, h, issue, 1)

		addIssueComment(t, h, issue, "bob", "C1 shelved comment")
		blocker.Arm()
		h.Elapse(12 * time.Minute)
		if !blocker.Fired() {
			t.Fatalf("issue-comment notification blocker did not fire")
		}
		if got := scene.Received(t, h, architect, initial[0].Number); len(got) != 0 {
			t.Fatalf("architect received %s while C1 was failing, want none", describeNotifications(got))
		}
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != "external" || rows[0].Seq != 2 {
			t.Fatalf("shelved rows after C1 failure = %+v, want one external change 2", rows)
		}
		positions := readNotifyPositions(t, h)
		if positions["external"] != 2 || positions["ledger"] != 1 {
			t.Fatalf("notify positions with C1 shelved = %+v, want external 2 ledger 1", positions)
		}
		requireOnlyIssueMark(t, h, issue, 1)

		blocker.Disarm()
		setItemIssue(t, architect, itemID, 0)
		h.Settle()
		addIssueComment(t, h, issue, "carol", "C2 while removed")
		h.Elapse(time.Minute)
		requireOnlyIssueMark(t, h, issue, 1)
		if got := readNotifyPositions(t, h)["external"]; got != 3 {
			t.Fatalf("notify external position after C2 = %d, want 3", got)
		}

		setItemIssue(t, architect, itemID, issue)
		h.Settle()
		excluded := scene.Received(t, h, architect, initial[0].Number)
		if len(excluded) != 1 || excluded[0].Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("notifications after writeback with C1 shelved = %s, want one summary for C2", describeNotifications(excluded))
		}
		second := excluded[0]
		want := expectedSummaryText(itemNum, issue, "Shelved comment unit", 1, base.Add(14*time.Minute))
		if second.Text != want {
			t.Fatalf("summary excluding shelved C1 = %q, want %q", second.Text, want)
		}
		assertItem(t, second, itemID)
		assertRecipients(t, second, "architect-a")
		assertDelayed(t, second, false)
		requireOnlyIssueMark(t, h, issue, 1)

		h.Restart()
		retried := scene.Received(t, h, architect, second.Number)
		if len(retried) != 1 {
			t.Fatalf("architect received %s after retrying C1 while registered, want one notice", describeNotifications(retried))
		}
		comment := retried[0]
		if comment.Event != recipients.EventIssueComment {
			t.Fatalf("retried C1 event = %q, want %q", comment.Event, recipients.EventIssueComment)
		}
		assertItem(t, comment, itemID)
		assertRecipients(t, comment, "architect-a")
		assertDelayed(t, comment, true)
		assertTextContains(t, comment, "has a new issue comment", "C1 shelved comment")
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after C1 retry = %+v, want none", rows)
		}
		requireOnlyIssueMark(t, h, issue, 2)

		setItemIssue(t, architect, itemID, 0)
		h.Settle()
		setItemIssue(t, architect, itemID, issue)
		h.Settle()
		duplicate := scene.Received(t, h, architect, comment.Number)
		if len(duplicate) != 1 || duplicate[0].Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("notifications after final writeback = %s, want one accepted duplicate summary", describeNotifications(duplicate))
		}
		wantDuplicate := expectedSummaryText(itemNum, issue, "Shelved comment unit", 1, base.Add(14*time.Minute))
		if duplicate[0].Text != wantDuplicate {
			t.Fatalf("accepted duplicate summary = %q, want %q", duplicate[0].Text, wantDuplicate)
		}
		assertItem(t, duplicate[0], itemID)
		assertRecipients(t, duplicate[0], "architect-a")
		assertDelayed(t, duplicate[0], false)
		requireOnlyIssueMark(t, h, issue, 3)

		all := scene.Received(t, h, architect, 0)
		assertEventsInOrder(t, all,
			recipients.EventIssueCommentsBefore,
			recipients.EventIssueCommentsBefore,
			recipients.EventIssueComment,
			recipients.EventIssueCommentsBefore,
		)
		assertUniqueAscendingNumbers(t, all)
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s, want none", describeNotifications(got))
		}
	})

	t.Run("summary retry notification insert fault rolls back the whole transaction", func(t *testing.T) {
		blocker := newNotificationEventBlocker(recipients.EventIssueCommentsBefore)
		h := startHarnessUpTo(t, notify.ModuleName, testkit.WithPlugins(blocker.Plugin()))
		architect, _ := newSessions(t, h)
		h.Settle()

		base := h.Clock().Now().UTC()
		issue := createIssueWithComments(t, h, "Summary rollback unit", base,
			issueComment("alice", "C1 rollback", base.Add(time.Minute)),
			issueComment("bob", "C2 rollback", base.Add(2*time.Minute)),
		)
		h.Elapse(3 * time.Minute)
		if got := readNotifyPositions(t, h)["external"]; got != 2 {
			t.Fatalf("notify external position = %d, want 2", got)
		}
		requireOnlyIssueMark(t, h, issue, 0)

		blocker.Arm()
		itemID, itemNum := createItemWithIssue(t, architect, "unit", "Summary rollback unit", issue)
		h.Settle()
		if !blocker.Fired() {
			t.Fatalf("summary notification blocker did not fire on binding")
		}
		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s after failed summary insert, want none", describeNotifications(got))
		}
		requireOnlyIssueMark(t, h, issue, 0)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after first summary failure = %+v, want none", rows)
		}
		if got := readNotifyPositions(t, h)["ledger"]; got != 0 {
			t.Fatalf("notify ledger position after first summary failure = %d, want 0", got)
		}

		h.Elapse(11 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != "ledger" || rows[0].Seq != 1 {
			t.Fatalf("shelved rows after ten minutes = %+v, want one ledger change 1", rows)
		}
		if got := readNotifyPositions(t, h)["ledger"]; got != 1 {
			t.Fatalf("notify ledger position after shelving = %d, want 1", got)
		}
		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s while summary was shelved, want none", describeNotifications(got))
		}
		requireOnlyIssueMark(t, h, issue, 0)

		triggers := blocker.TriggerCount()
		h.Restart()
		h.Settle()
		if blocker.TriggerCount() <= triggers {
			t.Fatalf("summary blocker triggers = %d, want more than %d during shelved retry", blocker.TriggerCount(), triggers)
		}
		rows = readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != "ledger" || rows[0].Seq != 1 {
			t.Fatalf("shelved rows after failed retry = %+v, want the row kept", rows)
		}
		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s after failed shelved retry, want none", describeNotifications(got))
		}
		requireOnlyIssueMark(t, h, issue, 0)
		positions := readNotifyPositions(t, h)
		if positions["ledger"] != 1 || positions["external"] != 2 {
			t.Fatalf("notify positions after failed shelved retry = %+v, want ledger 1 external 2", positions)
		}

		blocker.Disarm()
		h.Restart()
		got := scene.Received(t, h, architect, 0)
		if len(got) != 1 {
			t.Fatalf("architect received %s after successful summary retry, want one notice", describeNotifications(got))
		}
		summary := got[0]
		if summary.Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("summary retry event = %q, want %q", summary.Event, recipients.EventIssueCommentsBefore)
		}
		assertItem(t, summary, itemID)
		assertRecipients(t, summary, "architect-a")
		assertDelayed(t, summary, true)
		want := expectedSummaryText(itemNum, issue, "Summary rollback unit", 2, base.Add(2*time.Minute))
		if summary.Text != want {
			t.Fatalf("retried summary text = %q, want %q", summary.Text, want)
		}
		requireOnlyIssueMark(t, h, issue, 2)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
		}
		positions = readNotifyPositions(t, h)
		if positions["ledger"] != 1 || positions["external"] != 2 {
			t.Fatalf("notify positions after successful retry = %+v, want ledger 1 external 2", positions)
		}

		h.Restart()
		if got := scene.Received(t, h, architect, summary.Number); len(got) != 0 {
			t.Fatalf("architect received %s after another restart, want none", describeNotifications(got))
		}
	})
}
